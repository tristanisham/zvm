// Copyright 2026 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

package xz

import (
	"bufio"
	"bytes"
	"io"
	"testing"

	legacy "github.com/ulikunitz/xz"
	"github.com/ulikunitz/xz/lzma"
)

func FuzzReader(f *testing.F) {
	f.Add(encode(f, legacy.WriterConfig{DictCap: 4096, BlockSize: 512}, bytes.Repeat([]byte("zig"), 300)))
	f.Add(encode(f, legacy.WriterConfig{DictCap: 4096}, nil))
	f.Fuzz(func(t *testing.T, data []byte) {
		r, err := newReader(bytes.NewReader(data), int64(len(data)), false)
		if err != nil {
			return
		}
		defer r.Close()
		var total int64
		for _, b := range r.blocks {
			if b.size > 1<<20-total {
				return
			}
			total += b.size
		}
		if n, err := io.Copy(io.Discard, r); err == nil && n != total {
			t.Fatalf("decoded %d bytes, expected %d", n, total)
		}
	})
}

// Fuzz the raw chunk stream separately so the fuzzer can exercise range
// decoding and dictionary references without first synthesizing XZ CRCs.
func FuzzLZMA2(f *testing.F) {
	const dict = 4096
	for _, plain := range [][]byte{[]byte("zig"), bytes.Repeat([]byte("aababcd"), 100), bytes.Repeat([]byte("lib/std/zig/parse.zig\x00"), 500)} {
		var buf bytes.Buffer
		w, err := (lzma.Writer2Config{DictCap: dict}).NewWriter2(&buf)
		if err != nil {
			f.Fatal(err)
		}
		if _, err = w.Write(plain); err != nil {
			f.Fatal(err)
		}
		if err = w.Close(); err != nil {
			f.Fatal(err)
		}
		f.Add(buf.Bytes(), uint16(len(plain)))
	}
	f.Fuzz(func(t *testing.T, data []byte, size uint16) {
		if len(data) > 1<<16 {
			return
		}
		d := decoder{
			in:   bufio.NewReaderSize(bytes.NewReader(data), 1<<16),
			dict: dict, ring: maxChunk, buf: make([]byte, size),
			remaining: int64(size), compressed: int64(len(data)),
		}
		for !d.done {
			if err := d.chunk(); err != nil {
				return
			}
		}
		ref, err := (lzma.Reader2Config{DictCap: dict}).NewReader2(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		want, err := io.ReadAll(io.LimitReader(ref, int64(size)+1))
		if err != nil || !bytes.Equal(d.buf, want) {
			t.Fatalf("reference returned %d bytes, %v; decoder accepted %d", len(want), err, size)
		}
	})
}
