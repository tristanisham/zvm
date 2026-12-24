// Copyright 2026 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

package cli

import (
	"bufio"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	legacy "github.com/ulikunitz/xz"
)

func TestExtractXZVerifiesFinalCheck(t *testing.T) {
	data := zigTarball(t, "zig-test", "test executable")
	path := filepath.Join(t.TempDir(), "zig-test.tar.xz")
	// Flip a byte of the last block's CRC64, just before the index. All
	// tar members and both tar end markers are still intact.
	footer := data[len(data)-12:]
	indexSize := (int(binary.LittleEndian.Uint32(footer[4:])) + 1) * 4
	data[len(data)-12-indexSize-1] ^= 1
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := ExtractBundle(path, t.TempDir()); err == nil {
		t.Fatal("accepted a corrupt final block")
	}
}

// BenchmarkExtractXZ compares the same filesystem and tar operations.
// Only run it on trusted local release archives.
func BenchmarkExtractXZ(b *testing.B) {
	path := os.Getenv("ZVM_XZ_BENCH")
	if path == "" {
		b.Skip("set ZVM_XZ_BENCH to a Zig or ZLS .tar.xz")
	}
	old := func(in, out string) error {
		f, err := os.Open(in)
		if err != nil {
			return err
		}
		defer f.Close()
		r, err := legacy.NewReader(bufio.NewReaderSize(f, 256<<10))
		if err != nil {
			return err
		}
		return extractTar(r, out)
	}
	for _, tc := range []struct {
		name    string
		extract func(string, string) error
	}{
		{"ulikunitz", old}, {"zvm", untarXZ},
	} {
		b.Run(tc.name, func(b *testing.B) {
			out := filepath.Join(b.TempDir(), "out")
			b.ReportAllocs()
			for b.Loop() {
				if err := tc.extract(path, out); err != nil {
					b.Fatal(err)
				}
				b.StopTimer()
				if err := os.RemoveAll(out); err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
			}
		})
	}
}
