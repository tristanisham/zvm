// Copyright 2026 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

package cli

import (
	"archive/tar"
	"bytes"
	"encoding/binary"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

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

// TestUntarXZMatchesSystemTar compares the extracted files with those of the
// system's tar, which is only used here.
func TestUntarXZMatchesSystemTar(t *testing.T) {
	for _, name := range []string{"tar", "xz"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skipf("%s not available", name)
		}
	}
	archive := zigLikeArchive(t)
	system, zvm := t.TempDir(), t.TempDir()
	if out, err := exec.Command("tar", "-xJf", archive, "-C", system, "--no-same-owner").CombinedOutput(); err != nil {
		t.Fatalf("tar: %v: %s", err, out)
	}
	if err := untarXZ(archive, zvm); err != nil {
		t.Fatal(err)
	}
	got, want := describeTree(t, zvm), describeTree(t, system)
	if got != want {
		t.Errorf("extracted:\n%s\nsystem tar:\n%s", got, want)
	}
	if !strings.Contains(got, `hard -rwxr-xr-x "zig-1/zig"`) && runtime.GOOS != "windows" {
		t.Errorf("hard link missing:\n%s", got)
	}
}

// TestUntarXZRunsNoPrograms puts a tar and an xz on PATH that leave a mark.
func TestUntarXZRunsNoPrograms(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-ins are shell scripts")
	}
	bin := t.TempDir()
	mark := filepath.Join(bin, "ran")
	for _, name := range []string{"tar", "xz"} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n: >'"+mark+"'\nexit 1\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	out := t.TempDir()
	if err := untarXZ(zigLikeArchive(t), out); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(out, "zig-1", "zig")); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(mark); !os.IsNotExist(err) {
		t.Errorf("an external program was run: %v", err)
	}
}

func TestUntarXZDropsSpecialModeBits(t *testing.T) {
	archive := writeTestTarXZ(t,
		tar.Header{Name: "d/", Typeflag: tar.TypeDir, Mode: 0o1755},
		tar.Header{Name: "d/f", Typeflag: tar.TypeReg, Mode: 0o4755},
	)
	out := t.TempDir()
	if err := untarXZ(archive, out); err != nil {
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

// TestUntarXZDamagedEnd damages what follows the tar end marker: the padding,
// the checksum, the index and the footer.
func TestUntarXZDamagedEnd(t *testing.T) {
	raw, err := buildTar("zig/zig", "", 0, 0o755, "zig/lib", "", 1, 0o755, []byte("hello"))
	if err != nil {
		t.Fatal(err)
	}
	// GNU tar pads with zeros. With enough of them, the tar reader stops well
	// before the end of the compressed data.
	good, err := xzCompress(append(raw, make([]byte, 64<<10)...))
	if err != nil {
		t.Fatal(err)
	}
	// Index size field, footer and an 8-byte CRC64 before the index.
	indexSize := (int(binary.LittleEndian.Uint32(good[len(good)-8:])) + 1) * 4
	checksum := len(good) - 12 - indexSize - 8
	flip := func(i int) []byte {
		b := bytes.Clone(good)
		b[i] ^= 1
		return b
	}
	tests := []struct {
		name    string
		data    []byte
		wantErr bool
	}{
		{"intact", good, false},
		{"wrong checksum", flip(checksum), true},
		{"wrong index", flip(checksum + 9), true},
		{"wrong footer", flip(len(good) - 1), true},
		{"no checksum", good[:checksum], true},
		{"no index", good[:checksum+8], true},
		{"no footer", good[:len(good)-12], true},
		{"last byte missing", good[:len(good)-1], true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			archive := filepath.Join(dir, "a.tar.xz")
			if err := os.WriteFile(archive, tt.data, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := untarXZ(archive, filepath.Join(dir, "out")); (err != nil) != tt.wantErr {
				t.Errorf("untarXZ: %v", err)
			}
		})
	}
}
