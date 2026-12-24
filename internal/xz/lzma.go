// Copyright 2026 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

package xz

import (
	"encoding/binary"
	"errors"
	"math/bits"
)

var errLZMA = errors.New("xz: invalid LZMA data")

// Each LZMA2 chunk has its own range coder. Probabilities, repeat distances
// and dictionary history can persist across chunks.
type rangeDecoder struct {
	data       []byte
	pos        int
	code, span uint32
}

func (r *rangeDecoder) normalize(code, span uint32) (uint32, uint32) {
	if span < 1<<24 {
		span <<= 8
		// An overread makes the final byte count fail. Never borrow bytes
		// from the next chunk, even for a truncated range-coded symbol.
		if r.pos < len(r.data) {
			code = code<<8 | uint32(r.data[r.pos])
		}
		r.pos++
	}
	return code, span
}

// split partitions the current interval using an 11-bit probability of zero,
// then adapts that probability by 1/32 of the remaining distance.
// Keep the two alternatives independent so Go can select with conditional
// moves even when the bit stream is hard to predict.
func split(c, s uint32, p *uint16) (uint32, uint32, int) {
	prob := uint32(*p)
	bound := (s >> 11) * prob
	code, span, bit := c-bound, s-bound, 1
	next, zero := prob-(prob>>5), prob+((2048-prob)>>5)
	if c < bound {
		code, span, bit = c, bound, 0
		next = zero
	}
	*p = uint16(next)
	return code, span, bit
}

func (r *rangeDecoder) bit(p *uint16) int {
	code, span, b := split(r.code, r.span, p)
	r.code, r.span = r.normalize(code, span)
	return b
}

// A binary probability tree has its root at index 1. Keep code and span
// local in the inner loops so the compiler can hold them in registers.
func (r *rangeDecoder) tree(p []uint16, depth int) int {
	code, span := r.code, r.span
	symbol := 1
	for range depth {
		var b int
		code, span, b = split(code, span, &p[symbol])
		symbol = symbol*2 + b
		code, span = r.normalize(code, span)
	}
	r.code, r.span = code, span
	return symbol - (1 << depth)
}

type lengthModel struct {
	choice   [2]uint16
	low, mid [16 * 8]uint16
	high     [256]uint16
}

func (r *rangeDecoder) length(m *lengthModel, pos int) int {
	if r.bit(&m.choice[0]) == 0 {
		return 2 + r.tree(m.low[pos*8:], 3)
	}
	if r.bit(&m.choice[1]) == 0 {
		return 10 + r.tree(m.mid[pos*8:], 3)
	}
	return 18 + r.tree(m.high[:], 8)
}

// There are 12 LZMA states, 16 possible position states and at most
// 16 literal contexts (lc + lp <= 4 in LZMA2).
type model struct {
	isMatch, isShort        [12 * 16]uint16
	isRep, rep0, rep1, rep2 [12]uint16
	matchLen, repLen        lengthModel
	slot                    [4 * 64]uint16
	special                 [115]uint16
	align                   [16]uint16
	literal                 [16 * 0x300]uint16

	state              int
	rep                [4]int // One-based distances, most recent first.
	lc, lpMask, pbMask int
}

func (m *model) properties(prop byte) error {
	lc, lp, pb := int(prop%9), int(prop/9%5), int(prop/45)
	if lc+lp > 4 || pb > 4 {
		return errLZMA
	}
	m.lc, m.lpMask, m.pbMask = lc, (1<<lp)-1, (1<<pb)-1
	return nil
}

func initial(p []uint16) {
	for i := range p {
		p[i] = 1024
	}
}

func (m *model) reset() {
	m.state = 0
	m.rep = [4]int{1, 1, 1, 1}
	initial(m.isMatch[:])
	initial(m.isShort[:])
	initial(m.isRep[:])
	initial(m.rep0[:])
	initial(m.rep1[:])
	initial(m.rep2[:])
	for _, l := range []*lengthModel{&m.matchLen, &m.repLen} {
		initial(l.choice[:])
		initial(l.low[:])
		initial(l.mid[:])
		initial(l.high[:])
	}
	initial(m.slot[:])
	initial(m.special[:])
	initial(m.align[:])
	initial(m.literal[:0x300*((m.lpMask+1)<<m.lc)])
}

func (r *rangeDecoder) distance(m *model, length int) uint32 {
	slot := r.tree(m.slot[min(length-2, 3)*64:], 6)
	if slot < 4 {
		return uint32(slot + 1)
	}
	extra := (slot >> 1) - 1
	d := uint32(2 | slot&1)
	if slot < 14 {
		// Pack the ten short-distance trees by overlapping each
		// unused index zero with the last probability of its predecessor.
		d <<= extra
		base := int(d) - slot
		v := r.tree(m.special[base:], extra)
		return d + (bits.Reverse32(uint32(v)) >> (32 - extra)) + 1
	}
	// Long distances have unmodeled high bits and a reversed 4-bit suffix.
	c, span := r.code, r.span
	for range extra - 4 {
		span >>= 1
		code, bit := c-span, uint32(1)
		if c < span {
			code, bit = c, 0
		}
		if code >= span {
			return 0
		}
		d = d<<1 | bit
		c, span = r.normalize(code, span)
	}
	r.code, r.span = c, span
	tail := r.tree(m.align[:], 4)
	return (d << 4) + (bits.Reverse32(uint32(tail)) >> 28) + 1
}

func (r *rangeDecoder) match(m *model, pos int) (length, dist int) {
	s := m.state
	if r.bit(&m.isRep[s]) == 0 {
		length = r.length(&m.matchLen, pos)
		dist = int(r.distance(m, length))
		m.rep = [4]int{dist, m.rep[0], m.rep[1], m.rep[2]}
		m.state = 7
		if s >= 7 {
			m.state = 10
		}
		return
	}

	// A repeated match promotes its distance to the front of the list.
	if r.bit(&m.rep0[s]) == 0 {
		if r.bit(&m.isShort[s*16+pos]) == 0 {
			m.state = 9
			if s >= 7 {
				m.state = 11
			}
			return 1, m.rep[0]
		}
	} else {
		if r.bit(&m.rep1[s]) == 0 {
			dist = m.rep[1]
		} else {
			if r.bit(&m.rep2[s]) == 0 {
				dist = m.rep[2]
			} else {
				dist = m.rep[3]
				m.rep[3] = m.rep[2]
			}
			m.rep[2] = m.rep[1]
		}
		m.rep[1], m.rep[0] = m.rep[0], dist
	}
	m.state = 8
	if s >= 7 {
		m.state = 11
	}
	return r.length(&m.repLen, pos), m.rep[0]
}

var afterLiteral = [12]int{0, 0, 0, 0, 1, 2, 3, 4, 5, 6, 4, 5}

func (r *rangeDecoder) readLiteral(m *model, buf []byte, ring, i int, pos int64) byte {
	var prev byte
	if pos != 0 {
		j := i - 1
		if j < 0 {
			j += ring
		}
		prev = buf[j]
	}
	ctx := (int(pos)&m.lpMask)<<m.lc | int(prev)>>(8-m.lc)
	p := m.literal[ctx*0x300:]
	code, span := r.code, r.span
	symbol := 1
	if m.state >= 7 {
		// After a match, use the corresponding history byte to predict
		// each bit until the first disagreement.
		j := i - m.rep[0]
		if j < 0 {
			j += ring
		}
		predictor := buf[j]
		for symbol < 256 {
			prediction := int(predictor >> 7)
			predictor <<= 1
			var bit int
			code, span, bit = split(code, span, &p[256+prediction*256+symbol])
			code, span = r.normalize(code, span)
			symbol = symbol*2 + bit
			if prediction != bit {
				break
			}
		}
	}
	for symbol < 256 {
		var b int
		code, span, b = split(code, span, &p[symbol])
		symbol = symbol*2 + b
		code, span = r.normalize(code, span)
	}
	r.code, r.span = code, span
	m.state = afterLiteral[m.state]
	return byte(symbol)
}

// Copy from history, including references that wrap or repeat a short
// pattern. Go's copy has memmove semantics, so generate overlaps in stages.
func copyMatch(buf []byte, ring, i, length, dist int) {
	dst := buf[i : i+length]
	src := i - dist
	if src < 0 {
		n := copy(dst, buf[ring+src:ring])
		dst = dst[n:]
		src = 0
	}
	for len(dst) > 0 {
		n := copy(dst, buf[src:src+dist])
		dst = dst[n:]
		dist += n
	}
}

// decode expands one complete range-coded chunk into a contiguous part of
// the history buffer. The extra space after the ring holds a crossing chunk.
func (m *model) decode(data, buf []byte, ring, start, end, dict int, history int64) error {
	if len(data) < 5 || data[0] != 0 {
		return errLZMA
	}
	r := rangeDecoder{data: data, pos: 5, code: binary.BigEndian.Uint32(data[1:]), span: ^uint32(0)}
	if r.code == r.span {
		return errLZMA
	}
	for i := start; i < end; {
		pos := history + int64(i-start)
		ps := int(pos) & m.pbMask
		if r.bit(&m.isMatch[m.state*16+ps]) == 0 {
			buf[i] = r.readLiteral(m, buf, ring, i, pos)
			i++
			continue
		}
		length, dist := r.match(m, ps)
		if dist <= 0 || dist > dict || int64(dist) > pos || length > end-i {
			return errLZMA
		}
		copyMatch(buf, ring, i, length, dist)
		i += length
	}
	if r.pos != len(data) || r.code != 0 {
		return errLZMA
	}
	return nil
}
