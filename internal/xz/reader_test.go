// Copyright 2026 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

package xz

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"hash/crc32"
	"io"
	"math/rand/v2"
	"testing"

	legacy "github.com/ulikunitz/xz"
	"github.com/ulikunitz/xz/lzma"
)

func encode(t testing.TB, c legacy.WriterConfig, p []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	w, err := c.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = w.Write(p); err != nil {
		t.Fatal(err)
	}
	if err = w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func decode(data []byte, parallel bool) ([]byte, error) {
	r, err := newReader(bytes.NewReader(data), int64(len(data)), parallel)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}

func TestDecode(t *testing.T) {
	text := bytes.Repeat([]byte("lib/std/zig/parse.zig\x00"), 2000)
	mixed := make([]byte, 150000)
	rng := rand.NewChaCha8([32]byte{})
	rng.Read(mixed)
	mixed = append(mixed, text...)
	for _, tc := range []struct {
		name   string
		data   []byte
		config legacy.WriterConfig
	}{
		{"empty", nil, legacy.WriterConfig{}},
		{"uncompressed", []byte("zig"), legacy.WriterConfig{NoCheckSum: true}},
		{"mixed", mixed, legacy.WriterConfig{CheckSum: legacy.CRC32}},
		{"properties", text, legacy.WriterConfig{Properties: &lzma.Properties{LC: 1, LP: 3, PB: 4}, CheckSum: legacy.SHA256}},
		{"many blocks", text, legacy.WriterConfig{BlockSize: 8192}},
		{"ring wrap", bytes.Repeat(text, 105), legacy.WriterConfig{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.config.DictCap = 1 << 16
			data := encode(t, tc.config, tc.data)
			for _, parallel := range []bool{false, true} {
				got, err := decode(data, parallel)
				if err != nil || !bytes.Equal(got, tc.data) {
					t.Fatalf("parallel=%t: read %d of %d bytes, err=%v", parallel, len(got), len(tc.data), err)
				}
			}
		})
	}
}

func TestConcatenationAndPadding(t *testing.T) {
	var data, want []byte
	for _, s := range []string{"zig", " language ", "server"} {
		data = append(data, encode(t, legacy.WriterConfig{DictCap: 4096, BlockSize: 4}, []byte(s))...)
		data = append(data, 0, 0, 0, 0)
		want = append(want, s...)
	}
	got, err := decode(data, true)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("got %q, %v", got, err)
	}
	r, err := NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.Read(make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	if err = r.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err = r.Read(make([]byte, 1)); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("read after close: %v", err)
	}
}

// Check the fast copy against a byte-at-a-time sliding window. Exercise
// wrapping the source, crossing the output boundary, and self-overlap together.
func TestCopyMatch(t *testing.T) {
	const ring = 512
	rng := rand.NewChaCha8([32]byte{})
	var history [ring]byte
	rng.Read(history[:])
	for _, i := range []int{0, 1, 17, 256, ring - 1, ring, ring + 9} {
		for dist := 1; dist <= ring; dist++ {
			for _, length := range []int{1, 2, 3, 7, 8, 15, 16, 31, 32, 64, 273} {
				var buf [2 * ring]byte
				copy(buf[:], history[:])
				copy(buf[ring:], history[:])
				copyMatch(buf[:], ring, i, length, dist)
				for k := 0; k < length; k++ {
					want := history[(i+ring-dist+k%dist)%ring]
					if buf[i+k] != want {
						t.Fatalf("start=%d dist=%d length=%d offset=%d: got %d, want %d", i, dist, length, k, buf[i+k], want)
					}
				}
			}
		}
	}
}

func TestRejectCorruption(t *testing.T) {
	plain := bytes.Repeat([]byte("zig"), 200)
	data := encode(t, legacy.WriterConfig{DictCap: 4096}, plain)
	for n := 0; n < len(data); n++ {
		if _, err := decode(data[:n], false); err == nil {
			t.Fatalf("accepted truncation at %d", n)
		}
	}
	for i := range data {
		altered := bytes.Clone(data)
		altered[i] ^= 1
		// Different literal contexts can encode the same short input.
		// A changed stream must either fail or produce the exact original.
		if got, err := decode(altered, false); err == nil && !bytes.Equal(got, plain) {
			t.Fatalf("accepted altered output at byte %d", i)
		}
	}
	// A valid first stream must not hide errors returned by read-ahead.
	joined := append(bytes.Clone(data), data...)
	joined[len(data)+25] ^= 1
	if _, err := decode(joined, true); err == nil {
		t.Fatal("accepted corrupt second stream")
	}
}

func TestBlockHeader(t *testing.T) {
	// Both optional sizes are present, as in multithreaded xz output.
	b := block{unpadded: 12 + 13 + 8, size: 100, check: 4}
	header := []byte{2, 0xc0, 13, 100, 0x21, 1, 0, 0, 0, 0, 0, 0}
	fixCRC := func(h []byte) { binary.LittleEndian.PutUint32(h[8:], crc32.ChecksumIEEE(h[:8])) }
	fixCRC(header)
	if n, dict, err := b.parseHeader(header); err != nil || n != 13 || dict != 100 {
		t.Fatalf("sizes: %d, %d, %v", n, dict, err)
	}
	for _, tc := range []struct {
		offset int
		value  byte
	}{
		{1, 0xc1}, {1, 0xc4}, {2, 12}, {3, 99}, {4, 3}, {5, 2}, {6, 41}, {7, 1},
	} {
		h := bytes.Clone(header)
		h[tc.offset] = tc.value
		fixCRC(h)
		if _, _, err := b.parseHeader(h); err == nil {
			t.Errorf("accepted %x", h)
		}
	}
	b.size = maxDict + 1
	copy(header, []byte{2, 0, 0x21, 1, 40, 0, 0, 0})
	fixCRC(header)
	if _, _, err := b.parseHeader(header); !errors.Is(err, errLimit) {
		t.Fatalf("dictionary limit: %v", err)
	}
}

func TestRejectInvalidVLI(t *testing.T) {
	for _, p := range []fields{nil, {0x80}, {0x80, 0}, {0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 1}} {
		if p.vli() >= 0 {
			t.Error("accepted invalid VLI")
		}
	}
}

// Generated with XZ Utils 5.8.1, xz -T2 --block-size=150 -9. Both
// blocks declare their sizes and a 64 MiB dictionary, like Zig 0.17.1.
func TestXZUtilsBlocks(t *testing.T) {
	data, err := hex.DecodeString(
		"fd377a585a000004e6d6b44603c011960121011c000000001d722d17e0009500" +
			"095d003d1a492b9986880000000000009c4940eeeb593fed03c011960121011c" +
			"000000001d722d17e0009500095d003d1a492b9986880000000000009c4940ee" +
			"eb593fed00022996012996010e4f6453b1c467fb020000000004595a")
	if err != nil {
		t.Fatal(err)
	}
	padded := append(bytes.Clone(data), make([]byte, 8192)...)
	got, err := decode(padded, true)
	if err != nil || !bytes.Equal(got, bytes.Repeat([]byte("zig"), 100)) {
		t.Fatalf("decoded %d bytes, %v", len(got), err)
	}
	for _, i := range []int{0, 9, 13, 29, len(data) - 17, len(data) - 12, len(data) - 1} {
		bad := bytes.Clone(data)
		bad[i] ^= 1
		if _, err := decode(bad, true); err == nil {
			t.Errorf("accepted corruption at %d", i)
		}
	}
}
