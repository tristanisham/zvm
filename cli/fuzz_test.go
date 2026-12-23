// Copyright 2026 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

package cli

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/charmbracelet/log"
	"github.com/ulikunitz/xz"
	opts "github.com/urfave/cli/v3"
	"golang.org/x/mod/semver"
)

// Run one target with, for example:
//
//	go test ./cli -run '^$' -fuzz '^FuzzUnzipEntries$' -fuzztime 60s -fuzzminimizetime 20x
//
// The minimizer's default of 60s per input stalls the archive targets.
// Inputs that hit a bug already known to exist are skipped so the fuzzer can
// look past them. Set ZVM_FUZZ_STRICT=1 to report those too; when a bug is
// fixed, delete its knownBug call.
func knownBug(t *testing.T, description string) {
	t.Helper()
	if os.Getenv("ZVM_FUZZ_STRICT") == "" {
		t.Skip("known bug: " + description)
	}
}

func FuzzExtractInstall(f *testing.F) {
	for _, s := range []string{"", "@", ":", "zig@0.12.0", "github:a/b@main", "zpm:zl:s@te@st"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, input string) {
		at, colon := strings.Index(input, "@"), strings.Index(input, ":")
		if at != -1 && at < colon {
			knownBug(t, "ExtractInstall panics when '@' precedes ':'")
		}
		req := ExtractInstall(input)
		got := req.Package
		if colon != -1 {
			got = req.Site + ":" + got
		}
		if at != -1 {
			got += "@" + req.Version
		}
		if got != input {
			t.Errorf("ExtractInstall(%q) = %+v, which reassembles to %q", input, req, got)
		}
	})
}

func FuzzParseZvmLock(f *testing.F) {
	for _, s := range []string{"//! zvm-lock: 0.13.0\n", "  //! ZVM-LOCK: v0.13.0\r\n", "//! zvm-lock: a b\n//! zvm-lock: 1", "const std = 1;"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		ver, ok := parseZvmLock(data)
		if ok == (ver == "") {
			t.Fatalf("version %q, ok %v", ver, ok)
		}
		if strings.ContainsAny(ver, " \t:\n") {
			t.Errorf("version %q contains a separator", ver)
		}
	})
}

func FuzzParseMinimumZigVersion(f *testing.F) {
	for _, s := range []string{`.{ .minimum_zig_version = "0.13.0" }`, `.{ .name = .x, .paths = .{ "a", "b" }, .minimum_zig_version = "v1", }`,
		`.{ .minimum_zig_version = .a, .@"b c" = -1.5e3 }`, ".{ .a = \\\\x\n }", "// c\n.{}"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		if ver, ok := parseMinimumZigVersion(data); !ok && ver != "" {
			t.Errorf("version %q returned with ok=false", ver)
		}
	})
}

// FuzzSync drives `zvm use --sync` over arbitrary build.zig contents.
func FuzzSync(f *testing.F) {
	log.SetOutput(io.Discard)
	f.Cleanup(func() { log.SetOutput(os.Stderr) })
	for _, s := range []string{"//! zvm-lock: 0.0.1\n", "//! hello\n", "//!\n", "const x = 1;\n"} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		for line := range strings.Lines(string(data)) {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "//!") && len(line) >= 3 && strings.EqualFold(strings.TrimSpace(line[3:]), "zvm-lock") {
				knownBug(t, "Sync panics on a zvm-lock line without a colon")
			}
			if rest, ok := strings.CutPrefix(trimmed, "//!"); ok {
				key, _, hasValue := strings.Cut(rest, ":")
				if hasValue && strings.EqualFold(strings.TrimSpace(key), "zvm-lock") {
					t.Skip("would reach Use, which prompts to install")
				}
			}
		}
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "build.zig"), data, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Chdir(dir)
		_ = (&ZVM{baseDir: dir}).Sync()
	})
}

func FuzzParseSettingPath(f *testing.F) {
	for _, s := range []string{".", ".useColor", `."useColor"`, `.["useColor"]`, ".a.b", `.["a"`, "é"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		_, _ = ParseSettingPath(s) // must not panic on a raw path

		if !utf8.ValidString(s) {
			return
		}
		quoted, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		for _, path := range []string{"." + string(quoted), ".[" + string(quoted) + "]"} {
			if got, err := ParseSettingPath(path); err != nil || got != s {
				t.Errorf("ParseSettingPath(%q) = %q, %v; want %q", path, got, err, s)
			}
		}
	})
}

func FuzzDecodeSettings(f *testing.F) {
	for _, s := range []string{`{}`, `null`, `{"useColor":null}`, `{"useColor":true,"mirrorListUrl":"disabled","x":1}`,
		`{"versionMapUrl":"https://example.com/i.json"}`, "{\n\"useColor\": tru}", `[`} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		s := DefaultSettings
		decodeSettings(data, &s)

		// Whatever was accepted must survive a save and reload unchanged.
		saved, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		reloaded := DefaultSettings
		if problems := decodeSettings(saved, &reloaded); len(problems) != 0 {
			t.Fatalf("saved settings %s rejected on reload: %v", saved, problems)
		}
		again, _ := json.Marshal(reloaded)
		if !bytes.Equal(saved, again) {
			t.Errorf("settings changed on reload: %s -> %s", saved, again)
		}
	})
}

// FuzzSettingValue checks that a value `zvm settings` accepts is still valid,
// and the same, once written to settings.json and loaded again.
func FuzzSettingValue(f *testing.F) {
	for i, s := range []string{"disabled", "true", "https://example.com/a", `"https://example.com"`, "http://[::1]:80/", " true "} {
		f.Add(uint8(i), s)
	}
	fields := SettingFields()
	f.Fuzz(func(t *testing.T, n uint8, raw string) {
		if !utf8.ValidString(raw) {
			t.Skip("JSON cannot hold invalid UTF-8")
		}
		field := fields[int(n)%len(fields)]
		v, err := field.ParseValue(raw)
		if err != nil {
			return
		}
		s := DefaultSettings
		s.setField(field, v)
		data, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		reloaded := DefaultSettings
		if problems := decodeSettings(data, &reloaded); len(problems) != 0 {
			t.Fatalf("accepted .%s = %q but reload reports %v", field.Key, raw, problems)
		}
		if got, _ := reloaded.Get(field.Key); got != v {
			t.Errorf(".%s = %#v, reloaded as %#v", field.Key, v, got)
		}
	})
}

// FuzzSilence compares the hand-written pre-parser with urfave/cli, which
// CLAUDE.md requires to agree. Arguments are separated by newlines.
func FuzzSilence(f *testing.F) {
	for _, s := range []string{"--silent\nls", "--silent=auc\nls", "-silent", "--color\noff\n--silent\nls", "--color=off\nls\n--silent",
		"--\n--silent", "--skill\n--silent=", "-", "--silent=bogus"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, joined string) {
		args := strings.Split(joined, "\n")
		for _, arg := range args {
			if strings.TrimSpace(arg) != arg {
				knownBug(t, "urfave/cli trims whitespace around arguments, parseSilence does not")
			}
		}
		var got []string
		var sub string
		ran := false
		action := func(_ context.Context, cmd *opts.Command) error {
			ran = true
			got = cmd.Root().Value("silent").([]string)
			return nil
		}
		root := &opts.Command{
			Name: "zvm", Writer: io.Discard, ErrWriter: io.Discard,
			ExitErrHandler: func(context.Context, *opts.Command, error) {},
			Flags:          []opts.Flag{NewSilentFlag(), &opts.BoolFlag{Name: "skill", Local: true}, &opts.StringFlag{Name: "color"}},
			Action:         action,
			Commands: []*opts.Command{{Name: "ls", SkipFlagParsing: true, Action: func(ctx context.Context, cmd *opts.Command) error {
				sub = "ls"
				return action(ctx, cmd)
			}}},
		}
		if err := root.Run(t.Context(), append([]string{"zvm"}, args...)); err != nil || !ran {
			return // rejected or help: the pre-parse result is irrelevant
		}
		if sub == "" && slices.ContainsFunc(args, func(a string) bool { return !strings.HasPrefix(a, "--") }) {
			return // a word that is not a command only prints the root help
		}
		if want := parseSilence(args).list(); !slices.Equal(got, want) {
			t.Errorf("args %q: urfave/cli silent=%q, parseSilence=%q", args, got, want)
		}
		if sub == "ls" && Subcommand(args) != "ls" {
			t.Errorf("args %q: urfave/cli ran ls, Subcommand=%q", args, Subcommand(args))
		}
	})
}

func FuzzResolveVersionShorthand(f *testing.F) {
	f.Add("0.12", "0.12.0 0.12.1 0.13.0 master")
	f.Add("stable", "0.12.0 0.13.0-dev.1+abc master junk")
	f.Add(".15", "0.15.0-rc1 0.15.0")
	f.Fuzz(func(t *testing.T, input, list string) {
		available := strings.Fields(list)
		got, err := resolveVersionShorthand(input, available)
		if err != nil {
			return
		}
		normalized := input
		if strings.HasPrefix(input, ".") {
			normalized = "0" + input
		}
		if got != normalized && !slices.Contains(available, got) {
			t.Fatalf("resolve(%q, %q) = %q, which is neither the input nor available", input, available, got)
		}
		if got == normalized {
			return
		}
		for _, v := range available {
			if strings.HasPrefix(v, normalized+".") && semver.Compare("v"+v, "v"+got) > 0 {
				t.Errorf("resolve(%q, %q) = %q but %q is newer", input, available, got, v)
			}
		}
	})
}

func FuzzCleanURL(f *testing.F) {
	for _, s := range []string{"https://a.b//c", "http://a//b//c", "a//b", ""} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if strings.Contains(s, "///") {
			knownBug(t, "cleanURL leaves '//' behind for runs of three or more slashes")
		}
		got := cleanURL(s)
		rest := strings.TrimPrefix(strings.TrimPrefix(got, "https://"), "http://")
		if strings.Contains(rest, "//") {
			t.Errorf("cleanURL(%q) = %q still has consecutive slashes", s, got)
		}
	})
}

func FuzzSignedFilename(f *testing.F) {
	f.Add("trusted comment: timestamp:1\tfile:zig-x86_64-linux-0.15.2.tar.xz\thashed", "0.15.2")
	f.Add("trusted comment: file:a file:b", "")
	f.Fuzz(func(t *testing.T, comment, version string) {
		name, err := signedFilename(comment)
		if (err == nil) == (name == "") {
			t.Fatalf("name %q, err %v", name, err)
		}
		if err == nil && strings.Count(comment, "file:") == 0 {
			t.Errorf("name %q from a comment without a file field", name)
		}
		if tarballMatchesVersion(name, version) && (version == "" || !strings.Contains(name, version)) {
			t.Errorf("%q accepted as version %q", name, version)
		}
	})
}

// FuzzVersionMap feeds arbitrary JSON through the consumers of index.json.
func FuzzVersionMap(f *testing.F) {
	f.Add([]byte(`{"master":{"version":"1","x86_64-linux":{"tarball":"u","shasum":"s"}}}`), "master")
	f.Add([]byte(`{"1":{"x86_64-linux":3}}`), "1")
	f.Add([]byte(`{"master":null,"1":{"x86_64-linux":null}}`), "1")
	f.Fuzz(func(t *testing.T, data []byte, version string) {
		versions := make(zigVersionMap)
		if json.Unmarshal(data, &versions) != nil {
			return
		}
		LoadMasterVersion(&versions)
		_, _ = getTarPath(version, &versions)
		_, _ = getVersionShasum(version, &versions)
	})
}

func FuzzAliases(f *testing.F) {
	for _, s := range []string{``, `{}`, `{"a":"1.0.0"}`, `[]`, `{"a":1}`} {
		f.Add([]byte(s), "a")
	}
	f.Fuzz(func(t *testing.T, data []byte, key string) {
		if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
			knownBug(t, "Alias panics when aliases.json holds null")
		}
		if key == "" || !utf8.ValidString(key) {
			return
		}
		z := &ZVM{baseDir: t.TempDir()}
		if err := os.Mkdir(filepath.Join(z.baseDir, "1.0.0"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(z.aliasPath(), data, 0o644); err != nil {
			t.Fatal(err)
		}
		val := "1.0.0"
		if err := z.Alias(t.Context(), key, &val); err != nil {
			return
		}
		if got, ok, err := z.ResolveAlias(t.Context(), key); err != nil || !ok || got != val {
			t.Errorf("alias %q = %q, %v, %v", key, got, ok, err)
		}
	})
}

func FuzzKnownHashes(f *testing.F) {
	f.Add([]byte(`{}`), "zig.tar.xz", "aa")
	f.Add([]byte(`null`), "zig.tar.xz", "aa")
	f.Add([]byte(`{"zig.tar.xz":"bb"}`), "zig.tar.xz", "aa")
	f.Fuzz(func(t *testing.T, data []byte, name, sum string) {
		if !utf8.ValidString(name) || !utf8.ValidString(sum) {
			return
		}
		path := filepath.Join(t.TempDir(), knownHashesFile)
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
		if recordKnownHash(path, name, sum) != nil {
			return
		}
		if recorded, err := checkKnownHash(path, name, sum); !recorded || err != nil {
			t.Errorf("recorded hash not found: %v, %v", recorded, err)
		}
		if _, err := checkKnownHash(path, name, sum+"x"); !errors.Is(err, ErrKnownHashMismatch) {
			t.Errorf("a different hash was accepted: %v", err)
		}
	})
}

// FuzzPosixQuote checks quoting against a real shell: zvm env output is eval'd.
func FuzzPosixQuote(f *testing.F) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		f.Skip("bash not available")
	}
	for _, s := range []string{"", "/home/o'brien/x", "$(id)`id`", "a\nb", `\'`, "é"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if strings.ContainsRune(s, 0) {
			t.Skip("paths cannot contain NUL")
		}
		script := EnvScript(ShellBash, s, false) + "printf %s \"$" + MultishellEnv + "\""
		cmd := exec.Command(bash, "--norc", "--noprofile", "-c", script)
		cmd.Env = []string{"PATH=/usr/bin:/bin", "LC_ALL=C"}
		out, err := cmd.Output()
		if err != nil || string(out) != s {
			t.Errorf("bash read %q back as %q (%v)", s, out, err)
		}
	})
}

// FuzzPowerShellQuote models PowerShell's rule that ‘ ’ ‚ ‛ are
// interchangeable with ' when delimiting a single-quoted string.
func FuzzPowerShellQuote(f *testing.F) {
	for _, s := range []string{"", `C:\Users\O'Brien`, "''"} {
		f.Add(s)
	}
	const quotes = "'\u2018\u2019\u201a\u201b"
	f.Fuzz(func(t *testing.T, s string) {
		if strings.ContainsAny(s, quotes[1:]) {
			knownBug(t, "psQuote does not escape typographic single quotes")
		}
		if !utf8.ValidString(s) {
			return
		}
		quoted := []rune(psQuote(s))
		var got []rune
		for i := 1; i < len(quoted); i++ {
			if strings.ContainsRune(quotes, quoted[i]) {
				if i+1 == len(quoted) {
					break
				}
				if !strings.ContainsRune(quotes, quoted[i+1]) {
					t.Fatalf("psQuote(%q) ends the string early at rune %d", s, i)
				}
				i++
			}
			got = append(got, quoted[i])
		}
		if string(got) != s {
			t.Errorf("psQuote(%q) reads back as %q", s, string(got))
		}
	})
}

func FuzzFormatBytes(f *testing.F) {
	for _, n := range []int64{0, 1023, 1024, -1024, 1 << 40, -1 << 63, 1<<63 - 1} {
		f.Add(n)
	}
	f.Fuzz(func(t *testing.T, n int64) {
		s := FormatBytes(n)
		if strings.HasPrefix(strings.TrimPrefix(s, "-"), "1024.0 ") {
			knownBug(t, "FormatBytes rounds up to 1024.0 instead of the next unit")
			t.Errorf("FormatBytes(%d) = %q", n, s)
		}
	})
}

// newExtractionSandbox returns an extraction directory whose parent holds a
// canary, and a check that nothing outside the directory was touched.
func newExtractionSandbox(t *testing.T) (out string, check func()) {
	t.Helper()
	parent := t.TempDir()
	canary := filepath.Join(parent, "canary")
	if err := os.WriteFile(canary, []byte("canary"), 0o600); err != nil {
		t.Fatal(err)
	}
	out = filepath.Join(parent, "out")
	return out, func() {
		t.Helper()
		// Archives can create unreadable directories; let cleanup succeed.
		_ = filepath.WalkDir(out, func(p string, d fs.DirEntry, err error) error {
			if d != nil && d.IsDir() {
				_ = os.Chmod(p, 0o755)
			}
			return nil
		})
		entries, err := os.ReadDir(parent)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if e.Name() != "canary" && e.Name() != "out" && !strings.HasPrefix(e.Name(), "in.") {
				t.Errorf("extraction escaped: created %s", e.Name())
			}
		}
		info, err := os.Lstat(canary)
		data, readErr := os.ReadFile(canary)
		if err != nil || readErr != nil || string(data) != "canary" || info.Mode() != 0o600 {
			t.Errorf("extraction modified a file outside the output directory: %q %v %v", data, info, err)
		}
	}
}

func addArchiveSeeds(f *testing.F) {
	f.Add("zig/zig", "", uint8(0), uint32(0o755), "zig/lib/a", "", uint8(0), uint32(0o644), []byte("data"))
	f.Add("l", "..", uint8(2), uint32(0o777), "l/canary", "", uint8(0), uint32(0o644), []byte("x"))
	f.Add("../canary", "", uint8(0), uint32(0o644), "/canary", "", uint8(0), uint32(0), []byte("x"))
	f.Add("a", "../canary", uint8(2), uint32(0o777), "a", "", uint8(0), uint32(0o644), []byte("x"))
	f.Add("a", "../canary", uint8(3), uint32(0o777), "a", "", uint8(0), uint32(0o644), []byte("x"))
	f.Add("d", "", uint8(1), uint32(0o755), "d/../../canary", "", uint8(1), uint32(0o755), []byte(nil))
}

func buildTar(name1, link1 string, type1 uint8, mode1 uint32, name2, link2 string, type2 uint8, mode2 uint32, data []byte) ([]byte, error) {
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	types := []byte{tar.TypeReg, tar.TypeDir, tar.TypeSymlink, tar.TypeLink}
	for _, e := range []struct {
		name, link string
		kind       uint8
		mode       uint32
	}{{name1, link1, type1, mode1}, {name2, link2, type2, mode2}} {
		h := &tar.Header{Name: e.name, Linkname: e.link, Typeflag: types[e.kind%4], Mode: int64(e.mode & 0o7777)}
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(data))
			h.Linkname = ""
		}
		if err := tw.WriteHeader(h); err != nil {
			return nil, err
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := tw.Write(data); err != nil {
				return nil, err
			}
		}
	}
	return buf.Bytes(), tw.Close()
}

func xzCompress(data []byte) ([]byte, error) {
	var buf bytes.Buffer
	// A small dictionary keeps each iteration cheap.
	w, err := xz.WriterConfig{DictCap: 1 << 16}.NewWriter(&buf)
	if err != nil {
		return nil, err
	}
	if _, err := w.Write(data); err != nil {
		return nil, err
	}
	err = w.Close()
	return buf.Bytes(), err
}

func FuzzUntarXZEntries(f *testing.F) {
	addArchiveSeeds(f)
	f.Fuzz(func(t *testing.T, n1, l1 string, t1 uint8, m1 uint32, n2, l2 string, t2 uint8, m2 uint32, data []byte) {
		raw, err := buildTar(n1, l1, t1, m1, n2, l2, t2, m2, data)
		if err != nil {
			t.Skip("not representable as tar")
		}
		archive, err := xzCompress(raw)
		if err != nil {
			t.Fatal(err)
		}
		out, check := newExtractionSandbox(t)
		in := filepath.Join(filepath.Dir(out), "in.tar.xz")
		if err := os.WriteFile(in, archive, 0o644); err != nil {
			t.Fatal(err)
		}
		_ = ExtractBundle(in, out)
		check()
	})
}

func FuzzUnzipEntries(f *testing.F) {
	addArchiveSeeds(f)
	f.Fuzz(func(t *testing.T, n1, l1 string, t1 uint8, m1 uint32, n2, l2 string, t2 uint8, m2 uint32, data []byte) {
		out, check := newExtractionSandbox(t)
		in := filepath.Join(filepath.Dir(out), "in.zip")
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		for _, e := range []struct {
			name, link string
			kind       uint8
			mode       uint32
		}{{n1, l1, t1, m1}, {n2, l2, t2, m2}} {
			h := &zip.FileHeader{Name: e.name}
			mode, content := fs.FileMode(e.mode)&fs.ModePerm, data
			switch e.kind % 3 {
			case 1:
				mode, content = mode|fs.ModeDir, nil
			case 2:
				mode, content = mode|fs.ModeSymlink, []byte(e.link)
			}
			h.SetMode(mode)
			w, err := zw.CreateHeader(h)
			if err != nil {
				t.Skip("not representable as zip")
			}
			if _, err := w.Write(content); err != nil {
				t.Skip("not representable as zip")
			}
		}
		if err := zw.Close(); err != nil {
			t.Skip("not representable as zip")
		}
		if err := os.WriteFile(in, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		_ = ExtractBundle(in, out)
		check()
	})
}

// FuzzExtractRaw feeds arbitrary bytes to each archive reader. kind 0 is zip,
// 1 is xz, 2 is a tar stream wrapped in valid xz.
func FuzzExtractRaw(f *testing.F) {
	rawTar, err := buildTar("a/b", "", 0, 0o644, "c", "a", 2, 0o777, []byte("hello"))
	if err != nil {
		f.Fatal(err)
	}
	rawXZ, err := xzCompress(rawTar)
	if err != nil {
		f.Fatal(err)
	}
	var zipBuf bytes.Buffer
	zw := zip.NewWriter(&zipBuf)
	w, _ := zw.Create("a/b")
	_, _ = w.Write([]byte("hello"))
	_ = zw.Close()
	f.Add(uint8(0), zipBuf.Bytes())
	f.Add(uint8(1), rawXZ)
	f.Add(uint8(2), rawTar)

	f.Fuzz(func(t *testing.T, kind uint8, data []byte) {
		name := "in.zip"
		switch kind % 3 {
		case 1:
			name = "in.tar.xz"
		case 2:
			name = "in.tar.xz"
			var err error
			if data, err = xzCompress(data); err != nil {
				t.Fatal(err)
			}
		}
		out, check := newExtractionSandbox(t)
		in := filepath.Join(filepath.Dir(out), name)
		if err := os.WriteFile(in, data, 0o644); err != nil {
			t.Fatal(err)
		}
		_ = ExtractBundle(in, out)
		check()
	})
}
