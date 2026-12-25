// Copyright 2025 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

package cli

import (
	"errors"
)

var (
	// ErrMissingBundlePath is returned when the download path for a version's bundle cannot be found.
	ErrMissingBundlePath = errors.New("bundle download path not found")
	// ErrUnsupportedSystem is returned when the current operating system or architecture is not supported by Zig.
	ErrUnsupportedSystem = errors.New("unsupported system for Zig")
	// ErrUnsupportedVersion is returned when the requested Zig version is not available.
	ErrUnsupportedVersion = errors.New("unsupported Zig version")
	// ErrMissingInstallPathEnv is returned when the ZVM_INSTALL environment variable is missing.
	ErrMissingInstallPathEnv = errors.New("env 'ZVM_INSTALL' is not set")
	// ErrFailedUpgrade is returned when the self-upgrade process fails.
	ErrFailedUpgrade = errors.New("failed to self-upgrade zvm")
	// ErrInvalidVersionMap is returned when the fetched version map JSON is invalid or corrupted.
	ErrInvalidVersionMap = errors.New("invalid version map format")
	// ErrInvalidInput is returned when the user provides invalid input arguments.
	ErrInvalidInput = errors.New("invalid input")
	// ErrDownloadFail is returned when fetching Zig, or constructing a target URL to fetch Zig, fails.
	ErrDownloadFail = errors.New("failed to download Zig")
	// ErrExtractFail is returned when a downloaded archive cannot be unpacked.
	ErrExtractFail = errors.New("failed to extract archive")
	// ErrNoZlsVersion is returned when the ZLS release worker returns an error or no version is found.
	ErrNoZlsVersion = errors.New("zls release worker returned error")
	// ErrMissingVersionInfo is returned when version information is missing from the API response.
	ErrMissingVersionInfo = errors.New("version info not found")
	// ErrMissingShasum is returned when the SHA256 checksum is missing for a download.
	ErrMissingShasum = errors.New("shasum not found")
	// ErrShasumMismatch is returned when a download's SHA-256 does not match the version map.
	ErrShasumMismatch = errors.New("shasum does not match expected value")
	// ErrMinisignVerify is returned when a download's minisign signature cannot be fetched or verified.
	ErrMinisignVerify = errors.New("minisign verification failed")
	// ErrMissingSignedFilename is returned when a minisign trusted comment has no usable `file:` field.
	ErrMissingSignedFilename = errors.New("minisign trusted comment does not name a file")
	// ErrSignedFilenameMismatch is returned when a minisign signature was made for a different tarball
	// than the one requested, e.g. an older release served under a newer name (downgrade attack).
	ErrSignedFilenameMismatch = errors.New("minisign signature is for a different file")
	// ErrTarballVersionMismatch is returned when the version map points a version at a tarball
	// whose filename names a different version.
	ErrTarballVersionMismatch = errors.New("version map tarball does not match requested version")
	// ErrKnownHashMismatch is returned when a tarball's SHA-256 differs from the one recorded
	// the first time that tarball was installed.
	ErrKnownHashMismatch = errors.New("tarball hash differs from previously recorded hash")
	// ErrBadKnownHashes is returned when the known hashes file cannot be read or parsed.
	ErrBadKnownHashes = errors.New("bad known hashes store")
	// ErrZigNotInstalled is returned when the `zig` executable cannot be found in the PATH.
	ErrZigNotInstalled = errors.New("exec `zig` not found on $PATH")

	// ErrMissingArgument is returned when a required command argument is not provided.
	ErrMissingArgument = errors.New("missing argument")
	// ErrInvalidAlias is returned when a requested version alias does not exist.
	ErrInvalidAlias = errors.New("invalid version alias")
	// ErrInvalidAliasValue is returned when an alias value does not match an installed Zig version.
	ErrInvalidAliasValue = errors.New("invalid value for alias")
	// ErrUnknownSetting is returned when a settings key does not exist.
	ErrUnknownSetting = errors.New("unknown setting")
	// ErrInvalidSetting is returned when a value is not valid for a setting.
	ErrInvalidSetting = errors.New("invalid value")
	// ErrInvalidSettingPath is returned when a jq-style settings path cannot be parsed.
	ErrInvalidSettingPath = errors.New("invalid settings path")
	// ErrSettingsProblems is returned by `zvm settings --check` when settings.json has invalid entries.
	ErrSettingsProblems = errors.New("settings.json has invalid entries")
	// ErrInvalidSettingsFile is returned when settings.json is not a valid JSON object.
	ErrInvalidSettingsFile = errors.New("settings.json is not valid JSON")
	// ErrFailedAliasSave is returned when a version alias cannot be saved.
	ErrFailedAliasSave = errors.New("failed to save alias")
	// ErrFailedAliasClear is returned when a version alias cannot be deleted.
	ErrFailedAliasClear = errors.New("failed to clear alias")
	// ErrBadDatabase is returned when the alias file cannot be read or parsed.
	ErrBadDatabase = errors.New("bad alias store")

	// ErrReservedName is returned when a command is given one of the names ZVM
	// keeps for its own directories (bin, self, store) in place of a Zig version.
	ErrReservedName = errors.New("name is reserved by zvm and is not a Zig version")
	// ErrVersionNotInstalled is returned when a command needs a locally installed
	// Zig version that does not exist.
	ErrVersionNotInstalled = errors.New("zig version not installed")
	// ErrDedupeFailed is returned when the dedupe store cannot be set up or walked.
	// Per-file problems (unsupported hard links, cross-device links, permission
	// errors) never produce it: those files are left untouched and reported.
	ErrDedupeFailed = errors.New("dedupe failed")
	// ErrUnknownShell is returned when `zvm env` cannot tell which shell to emit code for.
	ErrUnknownShell = errors.New("unknown shell")
	// ErrNotMultishellLink is returned when ZVM_MULTISHELL_PATH is set but does not name a per-shell link created by `zvm env`.
	ErrNotMultishellLink = errors.New("not a zvm per-shell link")
	// ErrNoMultishellDir is returned when no directory for per-shell links can be determined.
	ErrNoMultishellDir = errors.New("cannot determine per-shell link directory")
)

// Handler-directive errors.
//
// Unlike the sentinels above, these errors do not describe *what* went wrong;
// they instruct the universal error handler in main() on *how* to exit. Wrap
// one of them into an error (with errors.Join or fmt.Errorf's %w) when a
// command has already surfaced whatever the user needs to see and only wants
// to control the process's shutdown behavior.
//
// The wrapped message is never printed to the user on its own — it is only
// emitted via debug logging (ZVM_DEBUG). Callers that also want user-facing
// output must print it themselves before returning.
var (
	// ErrFailQuietly instructs the handler to debug-print the error and exit
	// without any user-facing output. Use it when the command has already
	// communicated everything the user needs (or deliberately nothing).
	ErrFailQuietly = errors.New("fail quietly")

	// ErrFailClean instructs the handler to exit like a normal failure, but
	// to debug-print the error (rather than showing it) and run Clean to
	// remove leftover download archives before exiting.
	ErrFailClean = errors.New("fail clean")
)
