// Copyright 2026 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

package xz

import (
	"encoding/binary"
	"io"
)

const (
	maxChunkOutput = 1 << 21
	maxChunkInput  = 1 << 16
	minWindow      = 8 << 20
	// midWindow is the size of the window once minWindow is exceeded, unless
	// the dictionary needs less or more. It is enough for xz's highest preset.
	midWindow = 96<<20 + 4*maxChunkOutput
)

// lzma2Decoder decodes an LZMA2 stream chunk by chunk.
type lzma2Decoder struct {
	lzmaDecoder
	r              io.Reader
	decode         func(d *lzmaDecoder, in []byte, size int) error // replaced by tests
	compressed     int64                                           // bytes read from r
	in             []byte
	needDictReset  bool
	needProperties bool
}

func newLZMA2Decoder(r io.Reader, dictSize int) *lzma2Decoder {
	d := &lzma2Decoder{r: r, decode: (*lzmaDecoder).decodeChunk, in: make([]byte, maxChunkInput+maxOpInput)}
	d.reset(dictSize)
	return d
}

// reset prepares for another LZMA2 stream from the same reader.
func (d *lzma2Decoder) reset(dictSize int) {
	d.dictSize = dictSize
	d.compressed = 0
	d.needDictReset, d.needProperties = true, true
}

func (d *lzma2Decoder) readFull(p []byte) error {
	n, err := io.ReadFull(d.r, p)
	d.compressed += int64(n)
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return err
}

// next decodes one chunk and returns its output, which is valid until the
// next call. It returns io.EOF at the end of the LZMA2 stream.
func (d *lzma2Decoder) next() ([]byte, error) {
	var header [6]byte
	if err := d.readFull(header[:1]); err != nil {
		return nil, err
	}
	control := header[0]
	if control == 0 {
		return nil, io.EOF
	}

	if control >= 0xe0 || control == 1 {
		d.needProperties = true
		d.needDictReset = false
		// The byte before the output provides the context of the first
		// literal, which has to be zero.
		d.reserve(1)
		d.window[d.pos] = 0
		d.pos++
		d.start, d.origin = d.pos, d.pos
	} else if d.needDictReset {
		return nil, errCorrupt
	}

	if control < 0x80 {
		if control > 2 {
			return nil, errCorrupt
		}
		if err := d.readFull(header[1:3]); err != nil {
			return nil, err
		}
		size := int(binary.BigEndian.Uint16(header[1:])) + 1
		d.reserve(size)
		p := d.window[d.pos : d.pos+size]
		if err := d.readFull(p); err != nil {
			return nil, err
		}
		d.pos += size
		return p, nil
	}

	n := 5
	if control >= 0xc0 {
		n = 6
	} else if d.needProperties {
		return nil, errCorrupt
	}
	if err := d.readFull(header[1:n]); err != nil {
		return nil, err
	}
	size := int(control&0x1f)<<16 + int(binary.BigEndian.Uint16(header[1:])) + 1
	compressed := int(binary.BigEndian.Uint16(header[3:])) + 1
	if control >= 0xc0 {
		if err := d.setProperties(header[5]); err != nil {
			return nil, err
		}
		d.needProperties = false
	}
	if control >= 0xa0 {
		d.resetState()
	}
	if err := d.readFull(d.in[:compressed]); err != nil {
		return nil, err
	}
	d.reserve(size)
	begin := d.pos
	if err := d.decode(&d.lzmaDecoder, d.in[:compressed], size); err != nil {
		return nil, err
	}
	return d.window[begin:d.pos], nil
}

// hasRoom reports whether the next chunk fits without moving earlier output.
func (d *lzma2Decoder) hasRoom() bool {
	// One byte more is used at a dictionary reset.
	return len(d.window)-d.pos >= 1+maxChunkOutput+copyStep
}

// reserve makes room for n bytes in the window. The window only grows as
// output is produced, so a header that merely claims a huge dictionary does
// not cost any memory.
func (d *lzma2Decoder) reserve(n int) {
	n += copyStep
	if n <= len(d.window)-d.pos {
		return
	}
	// Keep the dictionary and the byte before it.
	keep := min(d.pos-d.start, d.dictSize) + 1
	if d.pos == 0 {
		keep = 0
	}
	window := d.window
	// Moving a full dictionary is only worth it for half its size of output.
	const chunk = maxChunkOutput + copyStep
	if need := keep + max(keep/2, chunk); need > len(window) {
		full := d.dictSize + d.dictSize/2 + 2*chunk
		size := minWindow
		if len(window) > 0 {
			size = max(min(full, midWindow), min(full, 2*len(window)))
		}
		window = make([]byte, max(size, need))
	}
	moved := d.pos - keep
	copy(window, d.window[moved:d.pos])
	d.window = window
	d.pos -= moved
	d.start = max(d.start-moved, 1)
	d.origin -= moved
}
