// Copyright 2026 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

// Package xz decodes seekable XZ archives containing the single LZMA2 filter
// used by Zig and ZLS. See https://tukaani.org/xz/xz-file-format.txt.
package xz

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"slices"
)

var (
	errFormat = errors.New("xz: invalid archive")
	errLimit  = errors.New("xz: archive exceeds decoder limits")
	errCheck  = errors.New("xz: checksum mismatch")
)

const (
	// Release archives typically have one to three blocks. Bound metadata
	// before allocating from untrusted index and dictionary lengths.
	maxBlocks = 1 << 16
	maxIndex  = 2 << 20
	maxDict   = 64 << 20
)

type block struct {
	offset, unpadded, size int64
	check                  byte
}

var checkSize = [16]int64{1: 4, 4: 8, 10: 32}

func validCRC(p []byte) bool {
	n := len(p) - 4
	return binary.LittleEndian.Uint32(p[n:]) == crc32.ChecksumIEEE(p[:n])
}

func zero(p []byte) bool {
	for _, b := range p {
		if b != 0 {
			return false
		}
	}
	return true
}

// XZ VLIs are canonical unsigned varints of at most 63 bits.
type fields []byte

func (p *fields) vli() int64 {
	n, k := binary.Uvarint(*p)
	if k <= 0 || k > 9 || k > 1 && (*p)[k-1] == 0 {
		return -1
	}
	*p = (*p)[k:]
	return int64(n)
}

// Read the index before exposing any payload. This lets us validate optional
// size fields, bound each block's input, and start independent blocks early.
func readIndex(src io.ReaderAt, end int64) ([]block, error) {
	if end <= 0 || end%4 != 0 {
		return nil, errFormat
	}
	var blocks []block
	var trailer [12]byte
	for streams := 0; end > 0; streams++ {
		if streams >= maxBlocks {
			return nil, errLimit
		}
		// Between streams and at EOF only groups of four zeroes are legal.
		for {
			if end < 32 {
				return nil, errFormat
			}
			if _, err := src.ReadAt(trailer[:], end-12); err != nil {
				return nil, err
			}
			if !zero(trailer[8:]) {
				break
			}
			// Avoid one ReadAt per four bytes on a long run of padding.
			var padding [4096]byte
			n := min(int64(len(padding)), end)
			if _, err := src.ReadAt(padding[:n], end-n); err != nil {
				return nil, err
			}
			for n >= 4 && zero(padding[n-4:n]) {
				end -= 4
				n -= 4
			}
		}
		footerCRC := binary.LittleEndian.Uint32(trailer[:4])
		if string(trailer[10:]) != "YZ" || trailer[8] != 0 || footerCRC != crc32.ChecksumIEEE(trailer[4:10]) {
			return nil, errFormat
		}
		check := trailer[9]
		switch check {
		case 0, 1, 4, 10:
		default:
			return nil, fmt.Errorf("xz: unsupported check %d", check)
		}

		n := (int64(binary.LittleEndian.Uint32(trailer[4:])) + 1) * 4
		if n < 8 || n > end-24 {
			return nil, errFormat
		}
		if n > maxIndex {
			return nil, errLimit
		}
		end -= 12 + n
		index := make([]byte, n)
		if _, err := src.ReadAt(index, end); err != nil {
			return nil, err
		}
		if index[0] != 0 || !validCRC(index) {
			return nil, errFormat
		}
		p := fields(index[1 : len(index)-4])
		count := p.vli()
		if count < 0 || count > int64(len(p)/2) {
			return nil, errFormat
		}
		if count > int64(maxBlocks-len(blocks)) {
			return nil, errLimit
		}
		first := len(blocks)
		for range count {
			unpadded, size := p.vli(), p.vli()
			if unpadded < 13+checkSize[check] || unpadded > end-12 || size < 0 {
				return nil, errFormat
			}
			end -= (unpadded + 3) &^ 3
			blocks = append(blocks, block{unpadded: unpadded, size: size, check: check})
		}
		if len(p) > 3 || !zero(p) {
			return nil, errFormat
		}
		var header [12]byte
		end -= 12
		if _, err := src.ReadAt(header[:], end); err != nil {
			return nil, err
		}
		if string(header[:6]) != "\xfd7zXZ\x00" || header[6] != 0 || header[7] != check || !validCRC(header[6:]) {
			return nil, errFormat
		}
		offset := end + 12
		for i := first; i < len(blocks); i++ {
			blocks[i].offset = offset
			offset += (blocks[i].unpadded + 3) &^ 3
		}
		// Streams are discovered backwards. Preserve forward block order
		// within each stream when reversing the full list below.
		slices.Reverse(blocks[first:])
	}
	slices.Reverse(blocks)
	return blocks, nil
}

// A single LZMA2 filter (ID 0x21) has one property, the dictionary size.
func (b block) parseHeader(header []byte) (compressed int64, dict int, err error) {
	compressed = b.unpadded - int64(len(header)) - checkSize[b.check]
	if compressed < 1 || len(header) < 12 || !validCRC(header) {
		return 0, 0, errFormat
	}
	flags := header[1]
	if flags&0x3f != 0 {
		return 0, 0, errors.New("xz: unsupported block flags or filter chain")
	}
	p := fields(header[2 : len(header)-4])
	if flags&0x40 != 0 && p.vli() != compressed {
		return 0, 0, errFormat
	}
	if flags&0x80 != 0 && p.vli() != b.size {
		return 0, 0, errFormat
	}
	if p.vli() != 0x21 || p.vli() != 1 || len(p) < 1 || p[0] > 40 || !zero(p[1:]) {
		return 0, 0, errors.New("xz: invalid or unsupported LZMA2 filter")
	}
	capacity := int64(2|(p[0]&1)) << (11 + p[0]/2)
	if p[0] == 40 {
		capacity-- // The largest XZ dictionary is 4 GiB minus one.
	}
	// A block can never reference more history than its own output.
	capacity = min(capacity, b.size)
	if capacity > maxDict {
		return 0, 0, errLimit
	}
	return compressed, int(capacity), nil
}
