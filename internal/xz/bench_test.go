// Copyright 2026 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

package xz

import (
	"bufio"
	"bytes"
	"io"
	"math/rand/v2"
	"os"
	"testing"

	legacy "github.com/ulikunitz/xz"
)

// Set ZVM_XZ_BENCH to an existing .tar.xz for release measurements.
// The default fixture is small enough for offline development.
func benchmarkData(b *testing.B) []byte {
	b.Helper()
	if path := os.Getenv("ZVM_XZ_BENCH"); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			b.Fatal(err)
		}
		return data
	}
	data := make([]byte, 1<<20)
	rng := rand.NewChaCha8([32]byte{})
	for i := 0; i < len(data); i += 64 {
		rng.Read(data[i : i+16])
		copy(data[i+16:i+64], "lib/std/zig/parse.zig\x00")
	}
	return encode(b, legacy.WriterConfig{DictCap: 1 << 20, BlockSize: 512 << 10}, data)
}

// BenchmarkDecode measures reading through the XZ footer, excluding downloads,
// disk access and tar extraction. Report throughput in decompressed bytes.
func BenchmarkDecode(b *testing.B) {
	data := benchmarkData(b)
	b.Run("ulikunitz", func(b *testing.B) {
		b.ReportAllocs()
		var n int64
		for b.Loop() {
			r, err := legacy.NewReader(bufio.NewReaderSize(bytes.NewReader(data), 256<<10))
			if err != nil {
				b.Fatal(err)
			}
			n, err = io.Copy(io.Discard, r)
			if err != nil {
				b.Fatal(err)
			}
		}
		b.SetBytes(n)
	})

	for _, tc := range []struct {
		name     string
		parallel bool
	}{{"serial", false}, {"parallel", true}} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			var n int64
			for b.Loop() {
				r, err := newReader(bytes.NewReader(data), int64(len(data)), tc.parallel)
				if err != nil {
					b.Fatal(err)
				}
				n, err = io.Copy(io.Discard, r)
				r.Close()
				if err != nil {
					b.Fatal(err)
				}
			}
			b.SetBytes(n)
		})
	}
}
