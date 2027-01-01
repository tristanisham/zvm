// Copyright 2026 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

// Package xz decompresses .xz files. It supports what Zig and ZLS archives
// use, the LZMA2 filter with any of the standard integrity checks, but no
// BCJ or delta filters.
package xz

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"hash/crc32"
	"hash/crc64"
	"io"
	"math"
)

var (
	errFormat   = errors.New("xz: not an xz file")
	errChecksum = errors.New("xz: checksum mismatch")
	errFilter   = errors.New("xz: unsupported filter")
	errDict     = errors.New("xz: dictionary too large for this platform")
)

const (
	headerSize = 12 // also the size of the footer
	// maxDictSize keeps window arithmetic from overflowing an int.
	maxDictSize = min(math.MaxUint32, math.MaxInt/4)
)

var (
	headerMagic = []byte{0xfd, '7', 'z', 'X', 'Z', 0}
	crc64Table  = crc64.MakeTable(crc64.ECMA)
)

// crc64Hash is crc64.New(crc64Table), but uses updateCRC64.
type crc64Hash uint64

func (c *crc64Hash) Write(p []byte) (int, error) {
	*c = crc64Hash(updateCRC64(uint64(*c), p))
	return len(p), nil
}
func (c *crc64Hash) Sum(b []byte) []byte { return binary.BigEndian.AppendUint64(b, uint64(*c)) }
func (c *crc64Hash) Reset()              { *c = 0 }
func (c *crc64Hash) Size() int           { return 8 }
func (c *crc64Hash) BlockSize() int      { return 64 }

// blockSize holds the sizes the index at the end of a stream repeats.
type blockSize struct{ unpadded, uncompressed uint64 }

// Reader decompresses a sequence of xz streams.
type Reader struct {
	r   io.Reader
	err error
	out []byte // decoded but not yet returned

	flags  [2]byte // of the current stream
	check  hash.Hash
	blocks []blockSize

	inBlock     bool
	lzma2       *lzma2Decoder // not to be used while ahead is not nil
	ahead       chan chunk    // delivers the chunk decoded in the background
	header      blockSize     // sizes from the block header; MaxUint64 if absent
	headerBytes uint64
	size        uint64 // uncompressed bytes of the block so far
}

// NewReader reads the header of the first stream and returns a Reader for its
// contents. Input is read in small pieces, so r should be buffered. The Reader
// may read from r in the background until Read has returned an error.
func NewReader(r io.Reader) (*Reader, error) {
	z := &Reader{r: r}
	var h [headerSize]byte
	if err := z.readFull(h[:]); err != nil {
		return nil, err
	}
	if err := z.streamHeader(&h); err != nil {
		return nil, err
	}
	return z, nil
}

// Read implements io.Reader. Data is returned before the integrity check of its
// block has been verified; only io.EOF means that everything was intact.
func (z *Reader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	for len(z.out) == 0 {
		if z.err != nil {
			return 0, z.err
		}
		z.err = z.advance()
		if z.err != nil && z.ahead != nil {
			// Do not read from the source after returning an error.
			<-z.ahead
			z.ahead = nil
		}
	}
	n := copy(p, z.out)
	z.out = z.out[n:]
	return n, nil
}

func (z *Reader) readFull(p []byte) error {
	_, err := io.ReadFull(z.r, p)
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	return err
}

// advance decodes the next chunk or processes the next piece of metadata.
func (z *Reader) advance() error {
	if z.inBlock {
		p, err := z.nextChunk()
		if err == io.EOF {
			return z.endBlock()
		}
		if err != nil {
			return err
		}
		z.size += uint64(len(p))
		if z.size > z.header.uncompressed {
			return errCorrupt
		}
		if z.check != nil {
			z.check.Write(p)
		}
		z.out = p
		return nil
	}

	var b [1]byte
	if err := z.readFull(b[:]); err != nil {
		return err
	}
	if b[0] != 0 {
		return z.blockHeader(b[0])
	}
	if err := z.index(); err != nil {
		return err
	}
	return z.nextStream()
}

type chunk struct {
	out []byte
	err error
}

// nextChunk returns the next chunk of the block and starts to decode the one
// after it in the background, so that the caller's work overlaps with that.
func (z *Reader) nextChunk() ([]byte, error) {
	var c chunk
	if z.ahead != nil {
		c = <-z.ahead
		z.ahead = nil
	} else {
		c.out, c.err = z.lzma2.next()
	}
	// The output just returned must stay in place while the next chunk is
	// decoded. The goroutine never waits for the caller, so it ends even if
	// the Reader is abandoned.
	if c.err == nil && z.lzma2.hasRoom() {
		ahead := make(chan chunk, 1)
		z.ahead = ahead
		go func() {
			var c chunk
			c.out, c.err = z.lzma2.next()
			ahead <- c
		}()
	}
	return c.out, c.err
}

func (z *Reader) streamHeader(h *[headerSize]byte) error {
	if !bytes.Equal(h[:6], headerMagic) {
		return errFormat
	}
	if crc32.ChecksumIEEE(h[6:8]) != binary.LittleEndian.Uint32(h[8:]) {
		return errChecksum
	}
	z.flags = [2]byte(h[6:8])
	if h[6] != 0 {
		return fmt.Errorf("xz: unsupported stream flags %#x", h[6:8])
	}
	switch h[7] {
	case 0:
		z.check = nil
	case 1:
		z.check = crc32.NewIEEE()
	case 4:
		z.check = new(crc64Hash)
	case 10:
		z.check = sha256.New()
	default:
		return fmt.Errorf("xz: unsupported integrity check %#x", h[7])
	}
	z.blocks = z.blocks[:0]
	return nil
}

// nextStream skips padding after a stream and reads the header of the next one.
// It returns io.EOF if there is none.
func (z *Reader) nextStream() error {
	for {
		var h [headerSize]byte
		n, err := io.ReadFull(z.r, h[:4])
		if n == 0 && err == io.EOF {
			return io.EOF
		}
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		if err != nil {
			return err
		}
		if [4]byte(h[:4]) == [4]byte{} {
			continue
		}
		if err := z.readFull(h[4:]); err != nil {
			return err
		}
		return z.streamHeader(&h)
	}
}

func (z *Reader) blockHeader(sizeByte byte) error {
	h := make([]byte, (int(sizeByte)+1)*4)
	h[0] = sizeByte
	if err := z.readFull(h[1:]); err != nil {
		return err
	}
	body := h[:len(h)-4]
	if crc32.ChecksumIEEE(body) != binary.LittleEndian.Uint32(h[len(body):]) {
		return errChecksum
	}
	flags := body[1]
	if flags&0x3f != 0 { // more than one filter, or reserved bits
		return errFilter
	}
	r := bytes.NewReader(body[2:])
	z.header = blockSize{math.MaxUint64, math.MaxUint64}
	var err error
	if flags&0x40 != 0 {
		if z.header.unpadded, err = readVarint(r); err != nil {
			return err
		}
		if z.header.unpadded == 0 {
			return errCorrupt
		}
	}
	if flags&0x80 != 0 {
		if z.header.uncompressed, err = readVarint(r); err != nil {
			return err
		}
	}
	// The LZMA2 filter with its one byte of properties, the dictionary size.
	var filter [3]byte
	if _, err := io.ReadFull(r, filter[:]); err != nil {
		return errCorrupt
	}
	if filter[0] != 0x21 {
		return errFilter
	}
	if filter[1] != 1 || filter[2] > 40 {
		return errCorrupt
	}
	for r.Len() > 0 {
		if b, _ := r.ReadByte(); b != 0 {
			return errCorrupt
		}
	}
	dict := uint64(math.MaxUint32)
	if b := filter[2]; b < 40 {
		dict = uint64(2|b&1) << (b/2 + 11)
	}
	if dict > maxDictSize {
		return errDict
	}

	if z.check != nil {
		z.check.Reset()
	}
	if z.lzma2 == nil {
		z.lzma2 = newLZMA2Decoder(z.r, int(dict))
	} else {
		z.lzma2.reset(int(dict))
	}
	z.headerBytes = uint64(len(h))
	z.size = 0
	z.inBlock = true
	return nil
}

func (z *Reader) endBlock() error {
	z.inBlock = false
	compressed := uint64(z.lzma2.compressed)
	if z.header.unpadded != math.MaxUint64 && z.header.unpadded != compressed ||
		z.header.uncompressed != math.MaxUint64 && z.header.uncompressed != z.size {
		return errCorrupt
	}
	if err := z.padding(compressed); err != nil {
		return err
	}
	block := blockSize{z.headerBytes + compressed, z.size}
	if z.check != nil {
		sum := z.check.Sum(nil)
		if z.flags[1] != 10 {
			reverse(sum) // CRCs are stored in little endian
		}
		stored := make([]byte, len(sum))
		if err := z.readFull(stored); err != nil {
			return err
		}
		if !bytes.Equal(sum, stored) {
			return errChecksum
		}
		block.unpadded += uint64(len(sum))
	}
	z.blocks = append(z.blocks, block)
	return nil
}

func reverse(b []byte) {
	for i, j := 0, len(b)-1; i < j; i, j = i+1, j-1 {
		b[i], b[j] = b[j], b[i]
	}
}

// padding reads the zero bytes that align n to a multiple of four.
func (z *Reader) padding(n uint64) error {
	var b [4]byte
	p := b[:-n&3]
	if err := z.readFull(p); err != nil {
		return err
	}
	if b != [4]byte{} {
		return errCorrupt
	}
	return nil
}

// index checks the index, whose first byte has been read, and the footer.
func (z *Reader) index() error {
	crc := crc32.NewIEEE()
	crc.Write([]byte{0})
	r := &countingReader{r: io.TeeReader(z.r, crc), n: 1}
	count, err := readVarint(r)
	if err != nil {
		return err
	}
	if count != uint64(len(z.blocks)) {
		return errCorrupt
	}
	for _, b := range z.blocks {
		unpadded, err := readVarint(r)
		if err != nil {
			return err
		}
		uncompressed, err := readVarint(r)
		if err != nil {
			return err
		}
		if (blockSize{unpadded, uncompressed}) != b {
			return errCorrupt
		}
	}
	for r.n%4 != 0 {
		b, err := r.ReadByte()
		if err != nil {
			return err
		}
		if b != 0 {
			return errCorrupt
		}
	}

	var f [4 + headerSize]byte
	if err := z.readFull(f[:]); err != nil {
		return err
	}
	footer := f[4:]
	if crc.Sum32() != binary.LittleEndian.Uint32(f[:]) ||
		crc32.ChecksumIEEE(footer[4:10]) != binary.LittleEndian.Uint32(footer) {
		return errChecksum
	}
	if (uint64(binary.LittleEndian.Uint32(footer[4:]))+1)*4 != r.n+4 ||
		[2]byte(footer[8:10]) != z.flags || footer[10] != 'Y' || footer[11] != 'Z' {
		return errCorrupt
	}
	return nil
}

type countingReader struct {
	r io.Reader
	n uint64
	b [1]byte
}

func (c *countingReader) ReadByte() (byte, error) {
	_, err := io.ReadFull(c.r, c.b[:])
	if err == io.EOF {
		err = io.ErrUnexpectedEOF
	}
	c.n++
	return c.b[0], err
}

// readVarint reads an integer of at most 63 bits. The encoding must be the
// shortest one.
func readVarint(r io.ByteReader) (uint64, error) {
	var v uint64
	for i := 0; i < 9; i++ {
		b, err := r.ReadByte()
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		if err != nil {
			return 0, err
		}
		v |= uint64(b&0x7f) << (7 * i)
		if b < 0x80 {
			if b == 0 && i > 0 {
				return 0, errCorrupt
			}
			return v, nil
		}
	}
	return 0, errCorrupt
}
