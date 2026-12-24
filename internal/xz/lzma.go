// Copyright 2026 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

package xz

import (
	"encoding/binary"
	"errors"
)

var errCorrupt = errors.New("xz: compressed data is corrupt")

const (
	probBits = 11
	probInit = 1 << (probBits - 1)
	moveBits = 5
	topValue = 1 << 24

	numStates   = 12
	minMatchLen = 2

	// copyStep is the number of bytes copied at once for a match. The window
	// has this much space after the output.
	copyStep = 16
)

type lenModel struct {
	choice, choice2 uint16
	low, mid        [16][8]uint16
	high            [256]uint16
}

// model holds the adaptive probabilities. Everything is in fixed-size arrays
// so that masked indexes need no bounds checks.
type model struct {
	isMatch    [numStates][16]uint16
	isRep0Long [numStates][16]uint16
	isRep      [16]uint16
	isRepG0    [16]uint16
	isRepG1    [16]uint16
	isRepG2    [16]uint16
	matchLen   lenModel
	repLen     lenModel
	posSlot    [4][64]uint16
	posSpecial [16][32]uint16 // indexed by position slot; 4 to 13 are used
	posAlign   [16]uint16
	// LZMA2 limits lc+lp to 4.
	literal [16][0x300]uint16
}

func fill(p []uint16) {
	for i := range p {
		p[i] = probInit
	}
}

func (l *lenModel) reset() {
	l.choice, l.choice2 = probInit, probInit
	for i := range l.low {
		fill(l.low[i][:])
		fill(l.mid[i][:])
	}
	fill(l.high[:])
}

// lzmaDecoder decodes the LZMA chunks of an LZMA2 stream into window.
type lzmaDecoder struct {
	model model
	in    input

	state      uint32
	reps       [4]uint32
	lc, lp, pb uint32

	// window[start:pos] is the output since the last dictionary reset that is
	// still held; start is never 0. origin is the position in window, possibly negative, of the
	// byte that followed the reset.
	window   []byte
	pos      int
	start    int
	origin   int
	dictSize int
}

func (d *lzmaDecoder) resetState() {
	m := &d.model
	for i := range m.isMatch {
		fill(m.isMatch[i][:])
		fill(m.isRep0Long[i][:])
	}
	fill(m.isRep[:])
	fill(m.isRepG0[:])
	fill(m.isRepG1[:])
	fill(m.isRepG2[:])
	m.matchLen.reset()
	m.repLen.reset()
	for i := range m.posSlot {
		fill(m.posSlot[i][:])
	}
	for i := range m.posSpecial {
		fill(m.posSpecial[i][:])
	}
	fill(m.posAlign[:])
	for i := range m.literal[:1<<(d.lc+d.lp)] {
		fill(m.literal[i][:])
	}
	d.state = 0
	d.reps = [4]uint32{}
}

// setProperties decodes the LZMA properties byte.
func (d *lzmaDecoder) setProperties(b byte) error {
	if b >= 9*5*5 {
		return errCorrupt
	}
	lc, lp, pb := uint32(b%9), uint32(b/9%5), uint32(b/45)
	if lc+lp > 4 {
		return errCorrupt
	}
	d.lc, d.lp, d.pb = lc, lp, pb
	return nil
}

// bit decodes one bit with a branch, for bits that are mostly predictable. It
// must be followed by norm. Both are small enough to be inlined.
func bit(p *uint16, rng, code uint32) (r, c, b uint32) {
	v := uint32(*p)
	bound := rng >> probBits * v
	if code < bound {
		*p = uint16(v + (1<<probBits-v)>>moveBits)
		return bound, code, 0
	}
	*p = uint16(v - v>>moveBits)
	return rng - bound, code - bound, 1
}

// treeBit decodes one bit and appends it to sym. Literals, lengths and
// distances are close to random, so a branch would often be mispredicted. The
// compiler uses conditional moves here as long as the block has no computations
// and nothing it assigns is part of the address of a load. That is why the bit
// is added to sym afterwards.
func treeBit(p *uint16, rng, code, sym uint32) (r, c, s uint32) {
	v := uint32(*p)
	bound := rng >> probBits * v
	r, c = rng-bound, code-bound
	b, d, d0 := uint32(1), int32(v), int32(v)-ifZero
	if code < bound {
		r, c, b, d = bound, code, 0, d0
	}
	*p = uint16(v - uint32(d>>moveBits))
	return r, c, 2*sym + b
}

// ifZero makes v-(v-ifZero)>>moveBits the same as v+(1<<probBits-v)>>moveBits,
// so that both updates of a probability end with the same operations.
const ifZero = 1<<probBits - 1<<moveBits + 1

// treeBitAhead is treeBit with the probability v at p already loaded. v0 and v1
// are the next ones after a 0 and a 1 bit. Loading both while the bit is being
// decoded is faster than waiting for it to know the address.
func treeBitAhead(p *uint16, v, v0, v1, rng, code uint32) (r, c, b, next uint32) {
	bound := rng >> probBits * v
	r, c = rng-bound, code-bound
	d, d0 := int32(v), int32(v)-ifZero
	b, next = 1, v1
	if code < bound {
		r, c, b, d, next = bound, code, 0, d0, v0
	}
	*p = uint16(v - uint32(d>>moveBits))
	return r, c, b, next
}

// input holds a chunk. Indexing it with a uint16 needs no bounds check. Reading
// past the end of a corrupt chunk wraps around, which is detected later.
type input [maxChunkInput]byte

// norm reads the next byte into code when the range has become small.
func norm(rng, code uint32, in *input, i uint32) (r, c, n uint32) {
	if rng < topValue {
		return rng << 8, code<<8 | uint32(in[uint16(i)]), i + 1
	}
	return rng, code, i
}

func literal(probs *[0x300]uint16, rng, code uint32, in *input, i uint32) (r, c, n uint32, b byte) {
	return literalRest(probs, 1, rng, code, in, i)
}

// matchedLiteral decodes a literal that follows a match. The byte that would
// have continued the match selects the probabilities until the first bit that
// differs from it.
func matchedLiteral(probs *[0x300]uint16, match byte, rng, code uint32, in *input, i uint32) (r, c, n uint32, b byte) {
	sym, m := uint32(1), uint32(match)
	for sym < 0x100 {
		m <<= 1
		rng, code, sym = treeBit(&probs[0x100+m&0x100+sym&0xff], rng, code, sym)
		rng, code, i = norm(rng, code, in, i)
		if sym&1 != m>>8&1 {
			break
		}
	}
	return literalRest(probs, sym, rng, code, in, i)
}

// literalRest decodes the remaining bits of a literal that begins with sym.
func literalRest(probs *[0x300]uint16, sym, rng, code uint32, in *input, i uint32) (r, c, n uint32, b byte) {
	v, bit := uint32(probs[sym&0xff]), uint32(0)
	for sym < 0x80 {
		rng, code, bit, v = treeBitAhead(&probs[sym], v, uint32(probs[2*sym]), uint32(probs[2*sym+1]), rng, code)
		rng, code, i = norm(rng, code, in, i)
		sym = 2*sym + bit
	}
	if sym < 0x100 {
		rng, code, sym = treeBit(&probs[sym], rng, code, sym)
		rng, code, i = norm(rng, code, in, i)
	}
	return rng, code, i, byte(sym)
}

func (l *lenModel) decode(posState uint32, rng, code uint32, in *input, i uint32) (r, c, n uint32, length uint32) {
	var b uint32
	var tree *[8]uint16
	rng, code, b = bit(&l.choice, rng, code)
	rng, code, i = norm(rng, code, in, i)
	if b == 0 {
		tree = &l.low[posState&15]
	} else {
		rng, code, b = bit(&l.choice2, rng, code)
		rng, code, i = norm(rng, code, in, i)
		if b != 0 {
			sym := uint32(1)
			for sym < 0x100 {
				rng, code, sym = treeBit(&l.high[sym], rng, code, sym)
				rng, code, i = norm(rng, code, in, i)
			}
			return rng, code, i, sym - 0x100 + 16 + minMatchLen
		}
		tree = &l.mid[posState&15]
		length = 8
	}
	sym, v := uint32(1), uint32(tree[1])
	for sym < 4 {
		rng, code, b, v = treeBitAhead(&tree[sym], v, uint32(tree[2*sym]), uint32(tree[2*sym+1]), rng, code)
		rng, code, i = norm(rng, code, in, i)
		sym = 2*sym + b
	}
	rng, code, sym = treeBit(&tree[sym&7], rng, code, sym)
	rng, code, i = norm(rng, code, in, i)
	return rng, code, i, length + sym - 8 + minMatchLen
}

// distance decodes the distance, less one, of a match of the given length.
func (m *model) distance(length uint32, rng, code uint32, in *input, i uint32) (r, c, n uint32, dist uint32) {
	slots := &m.posSlot[min(length-minMatchLen, 3)]
	sym, v, b := uint32(1), uint32(slots[1]), uint32(0)
	for sym < 32 {
		rng, code, b, v = treeBitAhead(&slots[sym], v, uint32(slots[2*sym]), uint32(slots[2*sym+1]), rng, code)
		rng, code, i = norm(rng, code, in, i)
		sym = 2*sym + b
	}
	rng, code, sym = treeBit(&slots[sym&63], rng, code, sym)
	rng, code, i = norm(rng, code, in, i)
	slot := sym - 64
	if slot < 4 {
		return rng, code, i, slot
	}
	nbits := slot>>1 - 1
	dist = (2 | slot&1) << nbits
	if slot < 14 {
		tree := &m.posSpecial[slot]
		sym = 1
		for k := uint32(0); k < nbits; k++ {
			rng, code, sym = treeBit(&tree[sym&31], rng, code, sym)
			rng, code, i = norm(rng, code, in, i)
			dist += sym & 1 << k
		}
		return rng, code, i, dist
	}
	v = 0
	for k := nbits - 4; k > 0; k-- {
		rng >>= 1
		next, b := code-rng, uint32(1)
		if code < rng {
			next, b = code, 0
		}
		code = next
		v = 2*v + b
		rng, code, i = norm(rng, code, in, i)
	}
	dist += v << 4
	sym = 1
	for k := uint32(0); k < 4; k++ {
		rng, code, sym = treeBit(&m.posAlign[sym&15], rng, code, sym)
		rng, code, i = norm(rng, code, in, i)
		dist += sym & 1 << k
	}
	return rng, code, i, dist
}

// decodeChunk decodes the LZMA chunk in d.in[:inEnd] with size bytes of output to
// the window, which must have room for them and copyStep bytes more.
func (d *lzmaDecoder) decodeChunk(inEnd uint32, size int) error {
	in := &d.in
	if inEnd < 5 || in[0] != 0 {
		return errCorrupt
	}
	rng, code, i := uint32(0xffffffff), binary.BigEndian.Uint32(in[1:]), uint32(5)

	m := &d.model
	state := d.state
	rep0, rep1, rep2, rep3 := d.reps[0], d.reps[1], d.reps[2], d.reps[3]
	posMask, lpMask := uint32(1)<<d.pb-1, uint32(1)<<d.lp-1
	lc := d.lc & 15
	out := d.window[:d.pos+size]
	wide := d.window[:d.pos+size+copyStep]
	pos, origin := d.pos, d.origin
	prev := out[pos-1]
	var b uint32

	for pos < len(out) {
		if i > inEnd {
			return errCorrupt
		}
		p := uint32(pos - origin)
		posState := p & posMask & 15

		rng, code, b = bit(&m.isMatch[state][posState], rng, code)
		rng, code, i = norm(rng, code, in, i)
		if b == 0 {
			probs := &m.literal[((p&lpMask)<<lc|uint32(prev)>>(8-lc))&15]
			if state < 7 {
				rng, code, i, prev = literal(probs, rng, code, in, i)
				state = max(state, 3) - 3
			} else {
				// rep0 was checked by the match that set this state.
				rng, code, i, prev = matchedLiteral(probs, out[pos-int(rep0)-1], rng, code, in, i)
				if state < 10 {
					state -= 3
				} else {
					state -= 6
				}
			}
			out[pos] = prev
			pos++
			continue
		}

		var length uint32
		rng, code, b = bit(&m.isRep[state], rng, code)
		rng, code, i = norm(rng, code, in, i)
		if b == 0 {
			rep1, rep2, rep3 = rep0, rep1, rep2
			rng, code, i, length = m.matchLen.decode(posState, rng, code, in, i)
			rng, code, i, rep0 = m.distance(length, rng, code, in, i)
			if state < 7 {
				state = 7
			} else {
				state = 10
			}
		} else {
			rng, code, b = bit(&m.isRepG0[state], rng, code)
			rng, code, i = norm(rng, code, in, i)
			if b == 0 {
				rng, code, b = bit(&m.isRep0Long[state][posState], rng, code)
				rng, code, i = norm(rng, code, in, i)
				if b == 0 {
					length = 1
				}
			} else {
				rng, code, b = bit(&m.isRepG1[state], rng, code)
				rng, code, i = norm(rng, code, in, i)
				if b == 0 {
					rep0, rep1 = rep1, rep0
				} else {
					rng, code, b = bit(&m.isRepG2[state], rng, code)
					rng, code, i = norm(rng, code, in, i)
					if b == 0 {
						rep0, rep1, rep2 = rep2, rep0, rep1
					} else {
						rep0, rep1, rep2, rep3 = rep3, rep0, rep1, rep2
					}
				}
			}
			if length == 1 {
				if state < 7 {
					state = 9
				} else {
					state = 11
				}
			} else {
				rng, code, i, length = m.repLen.decode(posState, rng, code, in, i)
				if state < 7 {
					state = 8
				} else {
					state = 11
				}
			}
		}

		if uint64(rep0) >= uint64(pos-d.start) || uint64(rep0) >= uint64(d.dictSize) || int(length) > len(out)-pos {
			return errCorrupt
		}
		dist, end := int(rep0)+1, pos+int(length)
		src := pos - dist
		if dist >= copyStep {
			// Copying in steps may write up to copyStep-1 bytes too many,
			// which later output overwrites.
			for pos < end {
				*(*[copyStep]byte)(wide[pos:]) = *(*[copyStep]byte)(wide[src:])
				pos += copyStep
				src += copyStep
			}
			pos = end
		} else {
			// The match overlaps itself, repeating the last dist bytes.
			for pos < end {
				pos += copy(out[pos:end], out[src:pos])
			}
		}
		prev = out[pos-1]
	}

	// The encoder flushes so that exactly these conditions hold.
	if i != inEnd || code != 0 {
		return errCorrupt
	}
	d.pos = pos
	d.state = state
	d.reps = [4]uint32{rep0, rep1, rep2, rep3}
	return nil
}
