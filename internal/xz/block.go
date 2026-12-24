// Copyright 2026 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

package xz

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"hash"
	"hash/crc32"
	"hash/crc64"
	"io"
)

const maxChunk = 2 << 20 // LZMA2 encodes the output length in 21 bits.

type decoder struct {
	in                    *bufio.Reader
	block                 block
	compressed, remaining int64
	history               int64 // output since the last dictionary reset
	dict, ring, pos       int
	buf, pending          []byte
	haveProps, done       bool
	model                 model
	crc                   uint64
	sha                   hash.Hash
	err                   error
}

func (d *decoder) start(src io.ReaderAt, b block) error {
	*d = decoder{block: b, remaining: b.size, buf: d.buf, in: d.in}
	section := io.NewSectionReader(src, b.offset, (b.unpadded+3)&^3)
	if d.in == nil {
		d.in = bufio.NewReaderSize(section, 128<<10)
	} else {
		d.in.Reset(section)
	}
	first, err := d.in.Peek(1)
	if err != nil {
		return err
	}
	h, err := d.in.Peek((int(first[0]) + 1) * 4)
	if err != nil {
		return err
	}
	d.compressed, d.dict, err = b.parseHeader(h)
	if err != nil {
		return err
	}
	d.in.Discard(len(h))
	if b.check == 10 {
		d.sha = sha256.New()
	}

	// Leave room for the last chunk to cross the ring boundary. Wrap only
	// after the caller has consumed that chunk, keeping every match contiguous.
	d.ring = max(d.dict, maxChunk)
	n := int(min(int64(d.ring+maxChunk), b.size))
	if cap(d.buf) < n {
		d.buf = make([]byte, n)
	}
	d.buf = d.buf[:n]
	return nil
}

// chunk reads the control byte, sizes, optional properties, and one complete
// LZMA2 payload. It never consumes the following block or the index.
func (d *decoder) chunk() error {
	ctrl, err := d.in.ReadByte()
	if err != nil {
		return err
	}
	d.compressed--
	if ctrl == 0 {
		return d.finish()
	}
	if ctrl > 2 && ctrl < 0x80 {
		return errFormat
	}
	if ctrl == 1 || ctrl >= 0xe0 {
		d.history = 0
		d.haveProps = false
	} else if d.history == 0 {
		return errFormat
	}

	header := 2
	if ctrl >= 0x80 {
		header = 4
	}
	if ctrl >= 0xc0 {
		header = 5
	}
	h, err := d.in.Peek(header)
	if err != nil {
		return err
	}
	size := int(binary.BigEndian.Uint16(h)) + 1
	packed := size
	if ctrl >= 0x80 {
		size += int(ctrl&0x1f) << 16
		packed = int(binary.BigEndian.Uint16(h[2:])) + 1
		if ctrl >= 0xc0 {
			if err := d.model.properties(h[4]); err != nil {
				return err
			}
			d.haveProps = true
		}
		if !d.haveProps {
			return errFormat
		}
		if ctrl >= 0xa0 {
			d.model.reset()
		}
	}
	d.compressed -= int64(header + packed)
	if d.compressed < 1 || int64(size) > d.remaining {
		return errFormat
	}
	d.in.Discard(header)
	data, err := d.in.Peek(packed)
	if err != nil {
		return err
	}
	end := d.pos + size
	out := d.buf[d.pos:end]
	if ctrl < 0x80 {
		copy(out, data)
	} else if err := d.model.decode(data, d.buf, d.ring, d.pos, end, d.dict, d.history); err != nil {
		return err
	}
	d.in.Discard(packed)
	switch d.block.check {
	case 1:
		d.crc = uint64(crc32.Update(uint32(d.crc), crc32.IEEETable, out))
	case 4:
		d.crc = updateCRC64(d.crc, out)
	case 10:
		d.sha.Write(out)
	}
	d.pos = end
	d.history += int64(size)
	d.remaining -= int64(size)
	return nil
}

var ecma = crc64.MakeTable(crc64.ECMA)

func (d *decoder) finish() error {
	if d.compressed != 0 || d.remaining != 0 {
		return errFormat
	}
	pad := int(-d.block.unpadded & 3)
	p, err := d.in.Peek(pad + int(checkSize[d.block.check]))
	if err != nil {
		return err
	}
	if !zero(p[:pad]) {
		return errFormat
	}
	check := p[pad:]
	switch d.block.check {
	case 1:
		if binary.LittleEndian.Uint32(check) != uint32(d.crc) {
			return errCheck
		}
	case 4:
		if binary.LittleEndian.Uint64(check) != d.crc {
			return errCheck
		}
	case 10:
		if !bytes.Equal(check, d.sha.Sum(nil)) {
			return errCheck
		}
	}
	d.done = true
	return nil
}
