// Copyright 2026 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

package cli

import (
	"archive/tar"
	"bytes"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func skipWithoutSystemTar(tb testing.TB) {
	tb.Helper()
	for _, name := range []string{"tar", "xz"} {
		if _, err := exec.LookPath(name); err != nil {
			tb.Skipf("%s not available", name)
		}
	}
}

// writeTestTarXZ writes headers to a .tar.xz file. Regular files contain
// their own name.
func writeTestTarXZ(t *testing.T, headers ...tar.Header) string {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, h := range headers {
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(h.Name))
		}
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatal(err)
		}
		if h.Typeflag == tar.TypeReg {
			if _, err := tw.Write([]byte(h.Name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	packed, err := xzCompress(buf.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "in.tar.xz")
	if err := os.WriteFile(path, packed, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func zigLikeArchive(t *testing.T) string {
	return writeTestTarXZ(t,
		tar.Header{Name: "zig-1/", Typeflag: tar.TypeDir, Mode: 0o755},
		tar.Header{Name: "zig-1/zig", Typeflag: tar.TypeReg, Mode: 0o755, Uid: 12345, Gid: 12345},
		tar.Header{Name: "zig-1/lib/std.zig", Typeflag: tar.TypeReg, Mode: 0o644},
		tar.Header{Name: "zig-1/hard", Linkname: "zig-1/zig", Typeflag: tar.TypeLink},
		tar.Header{Name: "zig-1/sym", Linkname: "zig", Typeflag: tar.TypeSymlink, Mode: 0o777},
	)
}

// describeTree lists every path in dir with its mode and content.
func describeTree(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == dir {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		var content string
		switch {
		case info.Mode().IsRegular():
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			content = string(data)
		case info.Mode()&fs.ModeSymlink != 0:
			if content, err = os.Readlink(path); err != nil {
				return err
			}
		}
		fmt.Fprintf(&b, "%s %s %q\n", rel, info.Mode(), content)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestSystemAndBuiltinExtractorsAgree(t *testing.T) {
	skipWithoutSystemTar(t)
	archive := zigLikeArchive(t)
	system, builtin := filepath.Join(t.TempDir(), "s"), filepath.Join(t.TempDir(), "b")
	if err := systemUntarXZ(archive, system); err != nil {
		t.Fatal(err)
	}
	if err := untarXZBuiltin(archive, builtin); err != nil {
		t.Fatal(err)
	}
	got, want := describeTree(t, system), describeTree(t, builtin)
	if got != want {
		t.Errorf("system tar extracted:\n%s\nbuilt-in extracted:\n%s", got, want)
	}
	if !strings.Contains(want, `hard -rwxr-xr-x "zig-1/zig"`) && runtime.GOOS != "windows" {
		t.Errorf("hard link missing:\n%s", want)
	}
}

// TestUntarXZFallsBack replaces tar and xz with programs that are missing or
// misbehave, and expects the built-in extractor's result every time.
func TestUntarXZFallsBack(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-ins are shell scripts")
	}
	const drain, junk = "cat >/dev/null\n", "echo junk > junk\n"
	tests := []struct {
		name, tar, xz string // script bodies; empty means not installed
	}{
		{"neither installed", "", ""},
		{"no tar", "", "exit 0"},
		{"no xz", "exit 0", ""},
		{"tar fails after writing", drain + junk + "exit 2", "echo x"},
		{"tar exits early", "exit 1", "while echo xxxxxxxxxxxxxxxx; do :; done"},
		{"xz fails", drain + junk, "exit 1"},
		{"nothing extracted", drain, "echo x"},
		{"pipe extracted", drain + "mkfifo p", "echo x"},
		{"setuid extracted", drain + junk + "chmod 4755 junk", "echo x"},
		{"name collision", drain + "mkdir existing; echo bad > existing/bad", "echo x"},
	}
	archive := zigLikeArchive(t)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bin := t.TempDir()
			for _, tool := range []string{"cat", "mkfifo", "chmod", "mkdir"} {
				if path, err := exec.LookPath(tool); err == nil {
					if err := os.Symlink(path, filepath.Join(bin, tool)); err != nil {
						t.Fatal(err)
					}
				}
			}
			for name, body := range map[string]string{"tar": tt.tar, "xz": tt.xz} {
				if body == "" {
					continue
				}
				if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", bin)

			got, want := t.TempDir(), t.TempDir()
			for _, dir := range []string{got, want} {
				if err := os.Mkdir(filepath.Join(dir, "existing"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := systemUntarXZ(archive, got); err == nil {
				t.Fatal("systemUntarXZ succeeded; the fallback is not being tested")
			}
			if err := untarXZ(archive, got); err != nil {
				t.Fatal(err)
			}
			if err := untarXZBuiltin(archive, want); err != nil {
				t.Fatal(err)
			}
			if g, w := describeTree(t, got), describeTree(t, want); g != w {
				t.Errorf("got:\n%s\nwant:\n%s", g, w)
			}
		})
	}
}

func TestSystemUntarXZIgnoresUserOptions(t *testing.T) {
	skipWithoutSystemTar(t)
	t.Setenv("TAR_OPTIONS", "--strip-components=1")
	t.Setenv("XZ_OPT", "--bogus-option")
	out := t.TempDir()
	if err := systemUntarXZ(zigLikeArchive(t), out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(out, "zig-1", "zig")); err != nil {
		t.Error(err)
	}
}

func TestStaleStagingDirectory(t *testing.T) {
	skipWithoutSystemTar(t)
	z := &ZVM{baseDir: t.TempDir()}
	stale := filepath.Join(z.baseDir, extractStagingPrefix+"old")
	if err := os.Mkdir(stale, 0o755); err != nil {
		t.Fatal(err)
	}
	if versions, err := z.GetInstalledVersions(); err != nil || len(versions) != 0 {
		t.Errorf("GetInstalledVersions() = %q, %v; want none", versions, err)
	}
	if err := systemUntarXZ(zigLikeArchive(t), z.baseDir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(stale); !os.IsNotExist(err) {
		t.Errorf("stale staging directory was kept: %v", err)
	}
}

func TestBuiltinExtractorDropsSpecialModeBits(t *testing.T) {
	archive := writeTestTarXZ(t,
		tar.Header{Name: "d/", Typeflag: tar.TypeDir, Mode: 0o1755},
		tar.Header{Name: "d/f", Typeflag: tar.TypeReg, Mode: 0o4755},
	)
	out := t.TempDir()
	if err := untarXZBuiltin(archive, out); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(out, "d", "f"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&fs.ModeSetuid != 0 {
		t.Errorf("setuid bit kept: %s", info.Mode())
	}
}
