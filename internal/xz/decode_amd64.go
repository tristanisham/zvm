//go:build !purego

// Copyright 2026 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

package xz

import (
	"encoding/binary"
	"unsafe"
)

// loopState passes the decoder's state to and from decodeLoop.
type loopState struct {
	in, inEnd    unsafe.Pointer
	out, outEnd  unsafe.Pointer
	outStart     unsafe.Pointer // start of the dictionary
	origin       uintptr        // address of position 0; may be before the window
	dictSize     uint64
	model        *model
	rng, code    uint32
	state        uint32
	rep0, rep1   uint32
	rep2, rep3   uint32
	posMask      uint32
	lpMask, lc   uint32
	length, bits uint32 // scratch
}

// decodeLoop decodes operations until out reaches outEnd. It returns false if
// the data is corrupt. It reads up to maxOpInput bytes after inEnd and writes
// up to copyStep bytes after outEnd.
//
//go:noescape
func decodeLoop(s *loopState) bool

// decodeChunk does the same as decodeChunkGo, using assembly.
func (d *lzmaDecoder) decodeChunk(in []byte, size int) error {
	n := len(in)
	if n < 5 || in[0] != 0 {
		return errCorrupt
	}
	// These bounds make all accesses of decodeLoop valid.
	in = in[:n+maxOpInput]
	window := d.window[:d.pos+size+copyStep]
	base := unsafe.Pointer(&window[0])
	s := loopState{
		in:       unsafe.Pointer(&in[5]),
		inEnd:    unsafe.Pointer(&in[n]),
		out:      unsafe.Add(base, d.pos),
		outEnd:   unsafe.Add(base, d.pos+size),
		outStart: unsafe.Add(base, d.start),
		origin:   uintptr(base) + uintptr(d.origin),
		dictSize: uint64(d.dictSize),
		model:    &d.model,
		rng:      0xffffffff,
		code:     binary.BigEndian.Uint32(in[1:]),
		state:    d.state,
		rep0:     d.reps[0], rep1: d.reps[1], rep2: d.reps[2], rep3: d.reps[3],
		posMask: 1<<d.pb - 1, lpMask: 1<<d.lp - 1, lc: d.lc,
	}
	if !decodeLoop(&s) || s.in != s.inEnd || s.code != 0 {
		return errCorrupt
	}
	d.pos += size
	d.state = s.state
	d.reps = [4]uint32{s.rep0, s.rep1, s.rep2, s.rep3}
	return nil
}
