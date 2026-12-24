// Copyright 2026 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

package xz

import (
	"io"
	"runtime"
	"sync"
	"sync/atomic"
)

// NewReader reads the archive in src[0:size]. Read through EOF to verify all
// checks. Close stops any read-ahead before the caller closes src.
func NewReader(src io.ReaderAt, size int64) (*Reader, error) {
	return newReader(src, size, runtime.GOMAXPROCS(0) > 1)
}

// Reader streams decompressed bytes in block order.
type Reader struct {
	src           io.ReaderAt
	blocks        []block
	current, next *decoder
	wg            sync.WaitGroup
	closed        atomic.Bool
	parallel      bool
	err           error
}

func newReader(src io.ReaderAt, size int64, parallel bool) (*Reader, error) {
	blocks, err := readIndex(src, size)
	if err != nil {
		return nil, err
	}
	return &Reader{src: src, blocks: blocks, parallel: parallel}, nil
}

func (r *Reader) Close() error {
	r.closed.Store(true)
	r.wg.Wait()
	r.err = io.ErrClosedPipe
	return nil
}

// A second decoder can prepare the next block in its own dictionary, with
// no queue of output buffers. Reuse both dictionaries for longer streams.
func (r *Reader) advance() {
	spare := r.current
	if r.next != nil {
		r.wg.Wait()
		r.current, r.next = r.next, nil
	} else {
		if len(r.blocks) == 0 {
			r.err = io.EOF
			return
		}
		if r.current == nil {
			r.current = new(decoder)
		}
		r.current.err = r.current.start(r.src, r.blocks[0])
		r.blocks = r.blocks[1:]
		spare = nil
	}
	if r.parallel && len(r.blocks) > 0 && r.current.err == nil {
		b := r.blocks[0]
		r.blocks = r.blocks[1:]
		if spare == nil {
			spare = new(decoder)
		}
		r.next = spare
		r.wg.Go(func() {
			spare.err = spare.start(r.src, b)
			for spare.err == nil && !spare.done && spare.pos < spare.ring && !r.closed.Load() {
				spare.err = spare.chunk()
			}
			spare.pending = spare.buf[:spare.pos]
		})
	}
}

func (r *Reader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, r.err
	}
	for r.err == nil {
		if r.current == nil || (r.current.done && len(r.current.pending) == 0) {
			r.advance()
			continue
		}
		d := r.current
		if d.err != nil {
			r.err = d.err
			if r.err == io.EOF {
				r.err = io.ErrUnexpectedEOF
			}
			break
		}
		if len(d.pending) != 0 {
			n := copy(p, d.pending)
			d.pending = d.pending[n:]
			return n, nil
		}
		// Wrap the overhang once the previous chunk has been consumed.
		if d.pos >= d.ring {
			d.pos -= d.ring
			copy(d.buf[:d.pos], d.buf[d.ring:])
		}
		start := d.pos
		d.err = d.chunk()
		d.pending = d.buf[start:d.pos]
	}
	return 0, r.err
}
