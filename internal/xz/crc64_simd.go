// Copyright 2026 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

//go:build goexperiment.simd

package xz

import (
	"encoding/binary"
	"hash/crc64"
	"simd"
)

// Fold parallel 128-bit lanes into the next vector. For a reflected CRC,
// advancing the low word by width bytes and the high word by width-8 bytes
// puts both at the same offset. Derive the multipliers by advancing a raw
// remainder of one through zeroes, undoing crc64.Update's complements.
func updateCRC64(crc uint64, p []byte) uint64 {
	width := simd.VectorBitSize() / 8
	var buf [64]byte
	if len(p) < 512 || !simd.HasHardwareCarrylessMultiply() || width > len(buf) {
		return crc64.Update(crc, ecma, p)
	}
	lo := simd.BroadcastUint64s(^crc64.Update(^uint64(1), ecma, buf[:width]))
	hi := simd.BroadcastUint64s(^crc64.Update(^uint64(1), ecma, buf[:width-8]))
	binary.LittleEndian.PutUint64(buf[:], ^crc)
	x := simd.LoadUint8s(buf[:]).Xor(simd.LoadUint8s(p)).ReshapeToUint64s()
	p = p[width:]
	for len(p) >= width {
		y := simd.LoadUint8s(p).ReshapeToUint64s()
		x = x.CarrylessMultiplyEven(lo).Xor(x.CarrylessMultiplyOdd(hi)).Xor(y)
		p = p[width:]
	}
	x.ReshapeToUint8s().Store(buf[:])
	crc = crc64.Update(^uint64(0), ecma, buf[:width])
	return crc64.Update(crc, ecma, p)
}
