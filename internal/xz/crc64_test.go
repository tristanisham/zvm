// Copyright 2026 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

package xz

import (
	"hash/crc64"
	"math/rand/v2"
	"testing"
)

func TestCRC64(t *testing.T) {
	data := make([]byte, maxChunk+1)
	rng := rand.NewChaCha8([32]byte{})
	rng.Read(data)
	for n := 0; n < 1100; n++ {
		seed := rng.Uint64()
		p := data[1 : 1+n]
		if got, want := updateCRC64(seed, p), crc64.Update(seed, ecma, p); got != want {
			t.Fatalf("length %d: got %x, want %x", n, got, want)
		}
	}
	if got, want := updateCRC64(updateCRC64(0, data[:4099]), data[4099:]), crc64.Checksum(data, ecma); got != want {
		t.Fatalf("split input: got %x, want %x", got, want)
	}
}

func BenchmarkCRC64(b *testing.B) {
	data := make([]byte, 256<<10)
	for _, tc := range []struct {
		name   string
		update func(uint64, []byte) uint64
	}{
		{"stdlib", func(crc uint64, p []byte) uint64 { return crc64.Update(crc, ecma, p) }},
		{"decoder", updateCRC64},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.SetBytes(int64(len(data)))
			var crc uint64
			for b.Loop() {
				crc = tc.update(crc, data)
			}
		})
	}
}
