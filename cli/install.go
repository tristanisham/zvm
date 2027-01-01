// Copyright 2025 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

package cli

import (
	"archive/tar"
	"archive/zip"
	"bufio"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jedisct1/go-minisign"
	"github.com/schollz/progressbar/v3"
	"github.com/tristanisham/zvm/cli/meta"
	"github.com/tristanisham/zvm/internal/xz"

	"github.com/charmbracelet/log"

	"github.com/tristanisham/clr"
)

const (
	httpDefaultTimeout = (60 * 3) * time.Second
	zigBuildsBaseURL   = "https://ziglang.org/builds/"
)

var devVersionRegex = regexp.MustCompile(`^\d+\.\d+\.\d+-dev\.\d+\+[0-9a-f]+$`)

// IsDevelopmentVersion reports whether version names a specific Zig development build.
func IsDevelopmentVersion(version string) bool {
	return devVersionRegex.MatchString(version)
}

func zigArchiveExtension() string {
	_, osName := zigStyleSysInfo()
	if osName == "windows" {
		return ".zip"
	}
	return ".tar.xz"
}

func developmentVersionDownloadURL(version string) string {
	arch, osName := zigStyleSysInfo()
	return fmt.Sprintf("%szig-%s-%s-%s%s", zigBuildsBaseURL, arch, osName, version, zigArchiveExtension())
}

func requiresUnverifiedDownloadConfirmation(shasum string, skipShasum bool) bool {
	return shasum == "" && !skipShasum
}

func confirmUnverifiedDownload(artifact string) error {
	fmt.Printf("%s has no SHA-256 checksum. Continue with this unverified download? [y/N]\n", artifact)
	if !getConfirmation() {
		return fmt.Errorf("installation of unverified %s cancelled", artifact)
	}
	return nil
}

// InstallOptions controls how a Zig version is downloaded and activated.
type InstallOptions struct {
	Force      bool
	SkipShasum bool
	Mirror     bool
	SkipUse    bool
}

// Install downloads and installs the specified Zig version.
// It handles checking for existing installations, verifying checksums,
// and extracting the downloaded bundle.
func (z *ZVM) Install(version string, options InstallOptions) (string, error) {
	return z.InstallKeepingMaster(version, "", options)
}

// InstallKeepingMaster is Install, except that when keepAs is set and a new
// master build replaces an installed one, the old build is moved to a
// directory named after its version and keepAs is saved as an alias for it.
// keepAs is ignored for any version other than master, and when master is not
// installed or is already the remote build.
func (z *ZVM) InstallKeepingMaster(version string, keepAs string, options InstallOptions) (string, error) {
	if isReservedName(version) {
		return version, fmt.Errorf("%w: %q", ErrReservedName, version)
	}

	if err := os.MkdirAll(z.baseDir, 0755); err != nil {
		return version, err
	}

	isDevelopmentVersion := IsDevelopmentVersion(version)
	var rawVersionStructure zigVersionMap
	var shasum string
	var err error

	if !isDevelopmentVersion {
		rawVersionStructure, err = z.fetchVersionMap()
		if err != nil {
			return version, err
		}

		// Resolve version shorthand (e.g. "0.12" -> "0.12.0", "stable" -> latest release)
		availableVersions := make([]string, 0, len(rawVersionStructure))
		for k := range rawVersionStructure {
			availableVersions = append(availableVersions, k)
		}
		if resolved, err := resolveVersionShorthand(version, availableVersions); err == nil && resolved != version {
			log.Debug("resolved version shorthand", "input", version, "resolved", resolved)
			fmt.Printf("Resolved %q to %s\n", version, resolved)
			version = resolved
		}
	}

	var kept *keptMaster
	if keepAs != "" {
		if version != "master" {
			fmt.Printf("--keep-and-rename only applies when installing master; ignoring it for %s.\n", version)
		} else {
			remoteVersion, _ := rawVersionStructure["master"]["version"].(string)
			kept, err = z.planKeepMaster(keepAs, remoteVersion)
			if err != nil {
				return version, err
			}
		}
	}

	if !options.Force {
		installedVersions, err := z.GetInstalledVersions()
		if err != nil {
			return version, err
		}
		if slices.Contains(installedVersions, version) {
			alreadyInstalled := true
			installedVersion := version
			if version == "master" {
				targetZig := strings.TrimSpace(filepath.Join(z.baseDir, "master", "zig"))
				cmd := exec.Command(targetZig, "version")
				var zigVersion strings.Builder
				cmd.Stdout = &zigVersion
				err := cmd.Run()
				if err != nil {
					log.Warn(err)
				}

				installedVersion = strings.TrimSpace(zigVersion.String())
				if master, ok := rawVersionStructure["master"]; ok {
					if remoteVersion, ok := master["version"].(string); ok {
						if installedVersion != remoteVersion {
							alreadyInstalled = false
						}
					}
				}
			}
			if alreadyInstalled {
				fmt.Printf("Zig version %s is already installed\nRerun with the `--force` flag to install anyway\n", installedVersion)
				return version, nil
			}
		}
	}

	var tarPath string
	if isDevelopmentVersion {
		tarPath = developmentVersionDownloadURL(version)
		log.Debug("development version detected", "version", version, "url", tarPath)
	} else {
		tarPath, err = getTarPath(version, &rawVersionStructure)
		if err != nil {
			if errors.Is(err, ErrUnsupportedVersion) {
				return version, fmt.Errorf("%s: %q", err, version)
			}
			return version, err
		}

		shasum, err = getVersionShasum(version, &rawVersionStructure)
		if err != nil {
			return version, err
		}
	}

	if requiresUnverifiedDownloadConfirmation(shasum, options.SkipShasum) {
		if err := confirmUnverifiedDownload(fmt.Sprintf("Zig version %s", version)); err != nil {
			return version, err
		}
	}

	log.Debug("tarPath", "url", tarPath)

	resultUrl, err := url.Parse(tarPath)
	if err != nil {
		return version, fmt.Errorf("%w: %w", ErrDownloadFail, err)
	}
	tarFileName := path.Base(resultUrl.Path)

	var clrOptVerStr string
	if z.Settings.UseColor {
		clrOptVerStr = clr.Green(version)
	} else {
		clrOptVerStr = version
	}

	chk := tarballCheck{name: tarFileName, label: clrOptVerStr}
	if options.SkipShasum {
		fmt.Println("Skipping shasum check (user requested)")
	} else {
		chk.shasum = shasum
	}

	// Official Zig sources serve builds signed with the pinned minisign key;
	// custom version maps distribute their own builds, so signature verification
	// (and filename-keyed hash pinning, which assumes one publisher) cannot
	// apply to them.
	isOfficialSource := isDevelopmentVersion || z.Settings.VersionMapUrl == DefaultSettings.VersionMapUrl
	if isOfficialSource {
		pubkey, err := minisign.NewPublicKey(z.Settings.MinisignPubKey)
		if err != nil {
			return version, fmt.Errorf("minisign public key decoding failed: %w", err)
		}
		chk.pubkey = &pubkey
		chk.knownHashes = filepath.Join(z.baseDir, knownHashesFile)

		// index.json is not signed, so make sure it points the requested
		// version at that version's tarball; the signature's file: field is
		// then checked against this name.
		if !isDevelopmentVersion {
			expected := version
			if version == "master" {
				expected, _ = rawVersionStructure["master"]["version"].(string)
			}
			if !tarballMatchesVersion(tarFileName, expected) {
				return version, fmt.Errorf("%w: %q -> %s", ErrTarballVersionMismatch, version, tarFileName)
			}
		}
	}

	candidates := []string{tarPath}
	if !isDevelopmentVersion && options.Mirror && z.Settings.UseMirrorList() && isOfficialSource {
		candidates = mirrorCandidates(z.Settings.MirrorListUrl, tarPath)
	}

	tempPath, err := downloadFirstVerified(z.baseDir, candidates, chk)
	if err != nil {
		if isDevelopmentVersion && strings.Contains(err.Error(), "404") {
			fmt.Println("This version of Zig may be no longer available.")
		}
		return version, err
	}
	defer os.Remove(tempPath)

	// The base directory where all Zig files for the appropriate version are installed
	// installedVersionPath := filepath.Join(z.zvmBaseDir, version)
	fmt.Println("Extracting bundle...")
	unlock, err := z.lockStore()
	if err != nil {
		return version, err
	}
	defer unlock()

	staging, err := z.newExtractDir()
	if err != nil {
		return version, err
	}
	defer os.RemoveAll(staging)

	unpacked := filepath.Join(staging, "new")
	if err := ExtractBundle(tempPath, unpacked); err != nil {
		return version, fmt.Errorf("%w: %w", ErrExtractFail, err)
	}
	tarName := strings.TrimSuffix(tarFileName, ".tar.xz")
	tarName = strings.TrimSuffix(tarName, ".zip")
	source, err := archiveRoot(unpacked, tarName)
	if err != nil {
		return version, fmt.Errorf("%w: %w", ErrExtractFail, err)
	}

	if kept != nil {
		if err := z.keepMaster(kept); err != nil {
			return version, err
		}
	}

	if err := replaceDir(source, filepath.Join(z.baseDir, version), filepath.Join(staging, "old")); err != nil {
		return version, err
	}

	if !options.SkipUse {
		if err := z.createSymlink(version); err != nil {
			return version, err
		}
	}

	fmt.Println("Successfully installed Zig!")

	// I figure nobody wants crap just sitting around taking up valuable bytes.
	_ = z.Clean()
	unlock()

	if z.Settings.AutoDedupe {
		z.autoDedupe(version)
	}

	return version, nil
}

// attemptMinisigDownload downloads the minisign signature for a given tarball URL.
func attemptMinisigDownload(tarURL string, client *http.Client) (minisign.Signature, error) {
	minisigResp, err := attemptDownload(tarURL+".minisig", client)
	if err != nil {
		return minisign.Signature{}, err
	}
	defer minisigResp.Body.Close()

	// Real .minisig files are a few hundred bytes; cap what a mirror can make us buffer.
	minisigBytes, err := io.ReadAll(io.LimitReader(minisigResp.Body, 64<<10))
	if err != nil {
		return minisign.Signature{}, err
	}

	return minisign.DecodeSignature(string(minisigBytes))
}

// skipTLSDangerOnce prints the ZVM_SKIP_TLS_VERIFY explanation once per run,
// although every download repeats the short warning.
var skipTLSDangerOnce sync.Once

// downloadTimeout reads ZVM_HTTP_TIMEOUT in seconds. Zero disables the timeout;
// negative, invalid, or overflowing values fall back to httpDefaultTimeout.
func downloadTimeout() time.Duration {
	seconds, err := strconv.Atoi(os.Getenv("ZVM_HTTP_TIMEOUT"))
	if err != nil || seconds < 0 || int64(seconds) > math.MaxInt64/int64(time.Second) {
		return httpDefaultTimeout
	}
	return time.Duration(seconds) * time.Second
}

// attemptDownload creates a generic http request for ZVM.
func attemptDownload(url string, client *http.Client) (*http.Response, error) {
	req, err := createDownloadReq(url)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrDownloadFail, err)
	}

	if client == nil {
		client = &http.Client{}
	}

	client.Timeout = downloadTimeout()

	log.Debug("using client", "timeout", client.Timeout.String())

	// Checks the ZVM_SKIP_TLS_VERIFY environment variable and
	// toggles verifying a secure connection.
	if kind, is := os.LookupEnv("ZVM_SKIP_TLS_VERIFY"); is {

		if kind != "no-warn" {
			log.Warnf("ZVM_SKIP_TLS_VERIFY enabled")
			skipTLSDangerOnce.Do(func() {
				log.Warn("TLS certificates are not checked for Zig, ZLS and mirror downloads, so anyone on the network path can replace them. " +
					"Official Zig tarballs are still checked against Zig's minisign signature; ZLS is not signed and is protected only by its SHA-256 checksum, which --skip-shasum turns off.")
			})
		}

		log.Debug("ZVM_SKIP_TLS_VERIFY", "enabled", true)
		client.Transport = &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true},
		}
	} else {
		// Yeah, yeah. Just an easy way to do the call.
		log.Debug("ZVM_SKIP_TLS_VERIFY", "enabled", false)
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrDownloadFail, err)
	}

	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("%w: %s", ErrDownloadFail, resp.Status)
	}

	return resp, nil
}

// createDownloadReq creates a new HTTP GET request for downloading Zig or ZLS,
// setting appropriate User-Agent and client headers.
func createDownloadReq(tarURL string) (*http.Request, error) {
	zigArch, zigOS := zigStyleSysInfo()

	zigDownloadReq, err := http.NewRequest("GET", tarURL+"?source=zvm", nil)
	if err != nil {
		return nil, err
	}

	zigDownloadReq.Header.Set("User-Agent", "zvm "+meta.VERSION)
	zigDownloadReq.Header.Set("X-Client-Os", zigOS)
	zigDownloadReq.Header.Set("X-Client-Arch", zigArch)

	return zigDownloadReq, nil
}

// SelectZlsVersion determines the appropriate ZLS version for a given Zig version.
// It checks tagged releases first, then falls back to compatibility mode logic.
func (z *ZVM) SelectZlsVersion(version string, compatMode string) (string, string, string, error) {
	rawVersionStructure, err := z.fetchZlsTaggedVersionMap()
	if err != nil {
		return "", "", "", err
	}

	// tagged releases.
	tarPath, err := getTarPath(version, &rawVersionStructure)
	if err == nil {
		shasum, err := getVersionShasum(version, &rawVersionStructure)
		if err != nil {
			return "", "", "", err
		}
		return version, tarPath, shasum, nil
	}

	// master/nightly releases.
	if err == ErrUnsupportedVersion {
		info, err := z.fetchZlsVersionByZigVersion(version, compatMode)
		if err != nil {
			return "", "", "", err
		}

		zlsVersion, ok := info["version"].(string)
		if !ok {
			return "", "", "", ErrMissingVersionInfo
		}

		arch, ops := zigStyleSysInfo()
		var systemInfo map[string]any
		for _, key := range zigSystemKeys(arch, ops) {
			if entry, ok := info[key].(map[string]any); ok {
				systemInfo = entry
				break
			}
		}
		if systemInfo == nil {
			return "", "", "", ErrUnsupportedSystem
		}

		tar, ok := systemInfo["tarball"].(string)
		if !ok {
			return "", "", "", ErrMissingBundlePath
		}

		shasum, ok := systemInfo["shasum"].(string)
		if !ok {
			return "", "", "", ErrMissingShasum
		}

		return zlsVersion, tar, shasum, nil
	}

	return "", "", "", err
}

// InstallZls downloads and installs the Zig Language Server (ZLS) for the specified Zig version.
func (z *ZVM) InstallZls(requestedVersion string, compatMode string, force bool, skipShasum bool, skipUse bool) error {
	if isReservedName(requestedVersion) {
		return fmt.Errorf("%w: %q", ErrReservedName, requestedVersion)
	}

	fmt.Println("Determining installed Zig version...")

	// make sure dir exists
	installDir := filepath.Join(z.baseDir, requestedVersion)
	if _, err := os.Stat(installDir); errors.Is(err, fs.ErrNotExist) {
		// An empty directory would be listed as a version. Remove does nothing
		// to one that holds ZLS.
		defer os.Remove(installDir)
	}
	err := os.MkdirAll(installDir, 0755)
	if err != nil {
		return err
	}

	targetZig := strings.TrimSpace(filepath.Join(z.baseDir, requestedVersion, "zig"))
	cmd := exec.Command(targetZig, "version")
	var builder strings.Builder
	cmd.Stdout = &builder
	err = cmd.Run()
	if err != nil {
		log.Warn(err)
	}
	zigVersion := strings.TrimSpace(builder.String())
	log.Debug("installed zig version", "version", zigVersion)

	fmt.Println("Selecting ZLS version...")

	zlsVersion, tarPath, shasum, err := z.SelectZlsVersion(zigVersion, compatMode)
	if err != nil {
		if errors.Is(err, ErrUnsupportedVersion) {
			return fmt.Errorf("%s: %q", err, zigVersion)
		} else {
			return err
		}
	}
	log.Debug("selected zls version", "zigVersion", zigVersion, "zlsVersion", zlsVersion)
	if requiresUnverifiedDownloadConfirmation(shasum, skipShasum) {
		if err := confirmUnverifiedDownload(fmt.Sprintf("ZLS version %s", zlsVersion)); err != nil {
			return err
		}
	}

	_, osType := zigStyleSysInfo()
	filename := "zls"
	if osType == "windows" {
		filename += ".exe"
	}

	if !force {
		installedVersion := ""
		targetZls := strings.TrimSpace(filepath.Join(installDir, filename))
		if _, err := os.Stat(targetZls); err == nil {
			cmd := exec.Command(targetZls, "--version")
			var builder strings.Builder
			cmd.Stdout = &builder
			err := cmd.Run()
			if err != nil {
				log.Warn(err)
			}

			installedVersion = strings.TrimSpace(builder.String())
		}
		if installedVersion == zlsVersion {
			fmt.Printf("ZLS version %s is already installed\n", installedVersion)
			return nil
		}
	}

	log.Debug("tarPath", "url", tarPath)

	tarResp, err := attemptDownload(tarPath, nil)
	if err != nil {
		return err
	}
	defer tarResp.Body.Close()

	_, zlsTargetOS := zigStyleSysInfo()
	var pathEnding string
	if zlsTargetOS == "windows" {
		pathEnding = "*.zip"
	} else {
		pathEnding = "*.tar.xz"
	}

	tempDir, err := os.CreateTemp(z.baseDir, pathEnding)
	if err != nil {
		return err
	}

	defer tempDir.Close()
	defer os.RemoveAll(tempDir.Name())

	var clr_opt_ver_str string
	if z.Settings.UseColor {
		clr_opt_ver_str = clr.Green(zlsVersion)
	} else {
		clr_opt_ver_str = zlsVersion
	}

	pbar := progressbar.DefaultBytes(
		int64(tarResp.ContentLength),
		fmt.Sprintf("Downloading ZLS %s:", clr_opt_ver_str),
	)

	hash := sha256.New()
	_, err = io.Copy(io.MultiWriter(tempDir, pbar, hash), tarResp.Body)
	stopProgressBar(pbar, err == nil)
	if err != nil {
		return err
	}

	if skipShasum {
		fmt.Println("Skipping ZLS shasum check (user requested)")
	} else if len(shasum) > 0 {
		fmt.Println("Checking ZLS shasum...")
		ourHexHash := hex.EncodeToString(hash.Sum(nil))
		log.Debug("shasum check:", "theirs", shasum, "ours", ourHexHash)
		if ourHexHash != shasum {
			// TODO (tristan)
			// Why is my sha256 identical on the server and sha256sum,
			// but not when I download it in ZVM? Oh shit.
			// It's because it's a compressed download.
			return fmt.Errorf("shasum for zls-%v does not match expected value", zlsVersion)
		}
		fmt.Println("Shasums for ZLS match! 🎉")
	}

	fmt.Println("Extracting ZLS bundle...")
	unlock, err := z.lockStore()
	if err != nil {
		return err
	}
	defer unlock()

	zlsTempDir, err := z.newExtractDir()
	if err != nil {
		return err
	}
	defer os.RemoveAll(zlsTempDir)

	if err := ExtractBundle(tempDir.Name(), zlsTempDir); err != nil {
		return fmt.Errorf("%w: %w", ErrExtractFail, err)
	}

	zlsPath, err := findZlsExecutable(zlsTempDir)
	if err != nil {
		return err
	}

	if err := os.Rename(zlsPath, filepath.Join(installDir, filename)); err != nil {
		return err
	}

	if zlsPath == "" {
		return fmt.Errorf("could not find ZLS in %q", zlsTempDir)
	}

	if err := os.Chmod(filepath.Join(installDir, filename), 0755); err != nil {
		return err
	}

	if !skipUse {
		if err := z.createSymlink(requestedVersion); err != nil {
			return err
		}
	}
	fmt.Println("Done! 🎉")
	return nil
}

// findZlsExecutable searches the given directory for the ZLS executable.
func findZlsExecutable(dir string) (string, error) {
	var result string

	filename := "zls"
	if runtime.GOOS == "windows" {
		filename += ".exe"
	}

	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if d.IsDir() || d.Type().Type() == os.ModeSymlink {
			return nil
		}

		if filepath.Base(path) != filename {
			return nil
		}

		result = path

		return fs.SkipAll
	})
	if err != nil {
		return "", err
	}

	return result, nil
}

// createSymlink creates a symbolic link for the installed version
// pointing to the 'bin' directory in the ZVM base path.
func (z *ZVM) createSymlink(version string) error {
	if err := z.setBin(version); err != nil {
		return err
	}
	if _, ok, _ := ActiveMultishellLink(); ok {
		fmt.Printf("Set Zig %s as the global default. This shell has its own Zig link; run `zvm use %s` to switch it too.\n", version, version)
	}
	return nil
}

// getTarPath determines the download URL for the Zig binary based on the version and system architecture.
func getTarPath(version string, data *map[string]map[string]any) (string, error) {
	arch, ops := zigStyleSysInfo()

	if info, ok := (*data)[version]; ok {
		for _, key := range zigSystemKeys(arch, ops) {
			systemInfo, ok := info[key]
			if !ok {
				continue
			}
			if base, ok := systemInfo.(map[string]any); ok {
				if tar, ok := base["tarball"].(string); ok {
					return tar, nil
				}
			} else {
				return "", ErrMissingBundlePath
			}
		}
		return "", ErrUnsupportedSystem
	}

	return "", ErrUnsupportedVersion
}

// getVersionShasum retrieves the expected SHA256 checksum for the Zig binary of the given version.
func getVersionShasum(version string, data *map[string]map[string]any) (string, error) {
	if info, ok := (*data)[version]; ok {
		arch, ops := zigStyleSysInfo()
		for _, key := range zigSystemKeys(arch, ops) {
			systemInfo, ok := info[key]
			if !ok {
				continue
			}
			if base, ok := systemInfo.(map[string]any); ok {
				if shasum, ok := base["shasum"].(string); ok {
					return shasum, nil
				}
			} else {
				return "", fmt.Errorf("unable to find necessary download path")
			}
		}
		return "", fmt.Errorf("invalid/unsupported system: ARCH: %s OS: %s", arch, ops)
	}
	verMap := []string{"  "}
	for key := range *data {
		verMap = append(verMap, key)
	}

	return "", fmt.Errorf("invalid Zig version: %s\nAllowed versions:%s", version, strings.Join(verMap, "\n  "))
}

// zigStyleSysInfo returns the architecture and operating system strings
// formatted as expected by Zig's download servers (e.g., "x86_64", "macos").
// It checks ZVM_TARGET_ARCH and ZVM_TARGET_OS environment variables first,
// falling back to the runtime-detected values.
func zigStyleSysInfo() (arch string, osName string) {
	arch = runtime.GOARCH
	if envArch := os.Getenv("ZVM_TARGET_ARCH"); envArch != "" {
		arch = strings.ToLower(envArch)
	}

	osName = runtime.GOOS
	if envOS := os.Getenv("ZVM_TARGET_OS"); envOS != "" {
		osName = strings.ToLower(envOS)
	}

	switch arch {
	case "386":
		arch = "x86"
	case "amd64":
		arch = "x86_64"
	case "arm64":
		arch = "aarch64"
	case "loong64":
		arch = "loongarch64"
	case "ppc64le":
		arch = "powerpc64le"
	}

	switch osName {
	case "darwin":
		osName = "macos"
	}

	return arch, osName
}

// zigSystemKeys returns the version-map keys to try for a system in order of
// preference. Zig named its 32-bit x86 builds "i386-<os>" before 0.11.0 and
// "x86-<os>" afterwards, so a 386 build of ZVM must accept both to install
// older releases.
func zigSystemKeys(arch string, osName string) []string {
	keys := []string{arch + "-" + osName}
	if arch == "x86" {
		keys = append(keys, "i386-"+osName)
	}
	return keys
}

// extractDirPrefix names the directories archives are extracted into before
// their contents are moved into place. See isReservedName.
const extractDirPrefix = ".zvm-extract-"

// newExtractDir creates a directory to extract an archive into. It is on the
// same filesystem as the installed versions, so what it holds can be renamed
// into place. The caller must hold the store lock and remove the directory.
// Those left behind by a killed zvm are removed here.
func (z *ZVM) newExtractDir() (string, error) {
	entries, err := os.ReadDir(z.baseDir)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), extractDirPrefix) {
			if err := os.RemoveAll(filepath.Join(z.baseDir, entry.Name())); err != nil {
				log.Debug("could not remove an old extraction", "name", entry.Name(), "err", err)
			}
		}
	}
	return os.MkdirTemp(z.baseDir, extractDirPrefix+"*")
}

// archiveRoot returns the top-level directory of the archive extracted to dir.
// It is normally called name, after the archive. Other names are accepted when
// there is nothing else in dir.
func archiveRoot(dir, name string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		if entry.IsDir() && (entry.Name() == name || len(entries) == 1) {
			return filepath.Join(dir, entry.Name()), nil
		}
	}
	return "", fmt.Errorf("archive has no top-level directory %q", name)
}

// replaceDir renames source to target. An existing target is first moved to
// backup, and back if source cannot be renamed.
func replaceDir(source, target, backup string) error {
	err := os.Rename(target, backup)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	hadTarget := err == nil
	if err := os.Rename(source, target); err != nil {
		if hadTarget {
			err = errors.Join(err, os.Rename(backup, target))
		}
		return err
	}
	return nil
}

// ExtractBundle extracts a compressed bundle (zip, tar.xz) to the specified output directory.
func ExtractBundle(bundle, out string) error {
	// This is how I extracted an extension from a path in a cross-platform manner before
	// I realized filepath existed.
	// -----------------------------------------------------------------------------------
	// get extension
	// replacedBundle := strings.ReplaceAll(bundle, "\\", "/")
	// splitPath := strings.Split(replacedBundle, "/")
	// _, extension, _ := strings.Cut(splitPath[len(splitPath)-1], ".")
	extension := filepath.Ext(bundle)

	// For some reason, this broke inexplicably in v0.6.6. Added check for ".xz" extension
	// to fix, but would love to know how this became an issue.
	if strings.Contains(extension, "tar") || extension == ".xz" {
		return untarXZ(bundle, out)
	} else if extension == ".zip" {
		return unzipSource(bundle, out)
	}

	return fmt.Errorf("unknown format %v", extension)
}

// untarXZ extracts a .tar.xz file to the specified output directory. It runs no
// external programs.
func untarXZ(in, out string) error {
	var timer time.Time
	if meta.Debug {
		timer = time.Now()
	}

	file, err := os.Open(in)
	if err != nil {
		return fmt.Errorf("failed to open archive %w", err)
	}
	defer file.Close()

	bufferedReader := bufio.NewReaderSize(file, 256*1024)

	xzReader, err := xz.NewReader(bufferedReader)
	if err != nil {
		return fmt.Errorf("failed to initalize xz reader %w", err)
	}

	tarReader := tar.NewReader(xzReader)

	if err := os.MkdirAll(out, 0755); err != nil {
		return fmt.Errorf("failed to create output directory: %w", err)
	}

	root, err := os.OpenRoot(out)
	if err != nil {
		return fmt.Errorf("failed to open root: %w", err)
	}
	defer root.Close()

	for {
		header, err := tarReader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("failed to read tar header %w", err)
		}

		target := filepath.Clean(header.Name)

		switch header.Typeflag {
		case tar.TypeDir:
			if err := root.MkdirAll(target, header.FileInfo().Mode().Perm()); err != nil {
				return fmt.Errorf("failed to create directory: %w", err)
			}

		case tar.TypeReg:
			// Should the mode just be 0755?
			if err := root.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return fmt.Errorf("failed to create parent directory: %w", err)
			}

			if err := unlinkExisting(root, target); err != nil {
				return err
			}

			outFile, err := root.OpenFile(target, os.O_CREATE|os.O_RDWR|os.O_TRUNC, header.FileInfo().Mode().Perm())
			if err != nil {
				return fmt.Errorf("failed to create file: %w", err)
			}

			// Copy contents streaming from the tar reader
			if _, err := io.Copy(outFile, tarReader); err != nil {
				outFile.Close()
				return fmt.Errorf("failed to write file content: %w", err)
			}
			outFile.Close()

		case tar.TypeLink:
			// Linkname is the path of an earlier entry in the archive.
			source := filepath.Clean(header.Linkname)
			if source == target {
				continue
			}
			if err := root.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return fmt.Errorf("failed to create parent directory: %w", err)
			}
			if err := unlinkExisting(root, target); err != nil {
				return err
			}
			if err := root.Link(source, target); err != nil {
				return fmt.Errorf("failed to create hard link: %w", err)
			}

		case tar.TypeSymlink:
			if err := root.MkdirAll(filepath.Dir(target), 0755); err != nil {
				return fmt.Errorf("failed to create parent directory: %w", err)
			}

			if err := root.Symlink(header.Linkname, target); err != nil {
				return fmt.Errorf("failed to create symlink: %w", err)
			}
		}
	}

	// The tar reader stops at its end marker, before the last checksum and the
	// footer. Read on, so that a damaged or truncated archive is an error.
	if _, err := io.Copy(io.Discard, xzReader); err != nil {
		return fmt.Errorf("failed to verify archive: %w", err)
	}

	if meta.Debug {
		log.Debugf("untarXZ took %s", time.Since(timer))
	}
	return nil
}

// unzipSource extracts a .zip file to the specified destination directory.
func unzipSource(source, destination string) error {
	var timer time.Time
	if meta.Debug {
		timer = time.Now()
	}

	reader, err := zip.OpenReader(source)
	if err != nil {
		return err
	}
	defer reader.Close()

	destination, err = filepath.Abs(destination)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(destination, 0755); err != nil {
		return fmt.Errorf("failed to create destination directory: %w", err)
	}

	root, err := os.OpenRoot(destination)
	if err != nil {
		return fmt.Errorf("failed to open root %w", err)
	}
	defer root.Close()

	for _, f := range reader.File {
		name := filepath.Clean(f.Name)
		mode := f.Mode()
		perm := mode.Perm()

		if mode.IsDir() {
			if perm == 0 {
				perm = 0755
			}

			if err := root.MkdirAll(name, perm); err != nil {
				return fmt.Errorf("failed to create directory %q: %w", f.Name, err)
			}
			continue
		}

		if err := root.MkdirAll(filepath.Dir(name), 0755); err != nil {
			return fmt.Errorf("failed to create parent directory for %q: %w", f.Name, err)
		}

		if mode&os.ModeSymlink != 0 {
			src, err := f.Open()
			if err != nil {
				return fmt.Errorf("failed to open symlink %q: %w", f.Name, err)
			}

			targetBytes, readErr := io.ReadAll(src)
			closeErr := src.Close()
			if readErr != nil {
				return fmt.Errorf("failed to read symlink %q: %w", f.Name, readErr)
			}
			if closeErr != nil {
				return fmt.Errorf("failed to close symlink %q: %w", f.Name, closeErr)
			}

			if err := root.Symlink(string(targetBytes), name); err != nil {
				return fmt.Errorf("failed to create symlink %q: %w", f.Name, err)
			}
			continue
		}

		if perm == 0 {
			perm = 0644
		}

		src, err := f.Open()
		if err != nil {
			return fmt.Errorf("failed to open file %q: %w", f.Name, err)
		}

		if err := unlinkExisting(root, name); err != nil {
			src.Close()
			return err
		}

		outFile, err := root.OpenFile(name, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
		if err != nil {
			src.Close()
			return fmt.Errorf("failed to create file %q: %w", f.Name, err)
		}

		_, copyErr := io.Copy(outFile, src)
		closeOutErr := outFile.Close()
		closeSrcErr := src.Close()
		if copyErr != nil {
			return fmt.Errorf("failed to write file %q: %w", f.Name, copyErr)
		}
		if closeOutErr != nil {
			return fmt.Errorf("failed to close file %q: %w", f.Name, closeOutErr)
		}
		if closeSrcErr != nil {
			return fmt.Errorf("failed to close zip entry %q: %w", f.Name, closeSrcErr)
		}
	}

	if meta.Debug {
		log.Debug("unzipSource", "duration", time.Since(timer))
	}

	return nil
}

// unlinkExisting removes a regular file about to be overwritten during
// extraction. Opening it with O_TRUNC instead would write through a hard
// link — into the dedupe store and every other version sharing that file.
func unlinkExisting(root *os.Root, name string) error {
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	if err := root.Remove(name); err != nil {
		return fmt.Errorf("failed to replace existing file %q: %w", name, err)
	}
	return nil
}

type installRequest struct {
	Site, Package, Version string
}

// ExtractInstall parses a simplified installation string (e.g., "site:package@version")
// into an installRequest structure.
func ExtractInstall(input string) installRequest {
	log.Debug("ExtractInstall", "input", input)
	var req installRequest
	// Only a ":" before the "@" separates a site; the version may hold one too.
	req.Package, req.Version, _ = strings.Cut(input, "@")
	if site, pkg, ok := strings.Cut(req.Package, ":"); ok {
		req.Site, req.Package = site, pkg
	}
	return req
}

// stopProgressBar stops a download progress bar so nothing is drawn over the
// output that follows it. When a server doesn't send Content-Length
// progressbar falls back to a spinner that redraws on a background ticker.
// That ticker only stops once the bar is finished, so the spinner would
// otherwise keep rewriting the current line and prefix every later log line
// Exit() does not stop the ticker, so spinners are always finished.
func stopProgressBar(pbar *progressbar.ProgressBar, completed bool) {
	// GetMax64 reports the spinner width for unknown lengths; State preserves -1.
	if completed || pbar.State().Max == -1 {
		_ = pbar.Finish()
		return
	}
	_ = pbar.Exit()
}
