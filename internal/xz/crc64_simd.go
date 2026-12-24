//go:build goexperiment.simd && (amd64 || arm64) && !purego

// Copyright 2026 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

package xz

import (
	"hash/crc64"
	"simd/archsimd"

	"golang.org/x/sys/cpu"
)

// xpow returns x^n modulo the ECMA polynomial, with the bits in reverse order.
func xpow(n int) uint64 {
	v := uint64(1) << 63
	for ; n > 0; n-- {
		v = v>>1 ^ crc64.ECMA&-(v&1)
	}
	return v
}

// To fold a 128-bit block over n bits, its halves are multiplied by these. The
// exponents are one lower because the product of two reversed 64-bit values
// has 127 bits.
var (
	fold512  = [2]uint64{xpow(512 + 64 - 1), xpow(512 - 1)}
	fold128  = [2]uint64{xpow(128 + 64 - 1), xpow(128 - 1)}
	hasCLMUL = cpu.X86.HasAVX && cpu.X86.HasPCLMULQDQ || cpu.ARM64.HasPMULL
)

func updateCRC64(crc uint64, p []byte) uint64 {
	if len(p) < 128 || !hasCLMUL {
		return crc64.Update(crc, crc64Table, p)
	}
	load := func(i int) archsimd.Uint64x2 {
		return archsimd.LoadUint8x16Array((*[16]byte)(p[i:])).ReshapeToUint64s()
	}
	x0, x1, x2, x3 := load(0), load(16), load(32), load(48)
	x0 = x0.Xor(archsimd.LoadUint64x2Array(&[2]uint64{^crc, 0}))
	k := archsimd.LoadUint64x2Array(&fold512)
	p = p[64:]
	for len(p) >= 64 {
		x0 = x0.CarrylessMultiplyEven(k).Xor(x0.CarrylessMultiplyOdd(k)).Xor(load(0))
		x1 = x1.CarrylessMultiplyEven(k).Xor(x1.CarrylessMultiplyOdd(k)).Xor(load(16))
		x2 = x2.CarrylessMultiplyEven(k).Xor(x2.CarrylessMultiplyOdd(k)).Xor(load(32))
		x3 = x3.CarrylessMultiplyEven(k).Xor(x3.CarrylessMultiplyOdd(k)).Xor(load(48))
		p = p[64:]
	}
	k = archsimd.LoadUint64x2Array(&fold128)
	x1 = x0.CarrylessMultiplyEven(k).Xor(x0.CarrylessMultiplyOdd(k)).Xor(x1)
	x2 = x1.CarrylessMultiplyEven(k).Xor(x1.CarrylessMultiplyOdd(k)).Xor(x2)
	x3 = x2.CarrylessMultiplyEven(k).Xor(x2.CarrylessMultiplyOdd(k)).Xor(x3)
	var rest [16]byte
	x3.ReshapeToUint8s().StoreArray(&rest)
	// rest replaces all data so far for a CRC that starts at zero.
	return crc64.Update(crc64.Update(^uint64(0), crc64Table, rest[:]), crc64Table, p)
}
