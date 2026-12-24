//go:build !goexperiment.simd && !purego

// Copyright 2026 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

package xz

import (
	"hash/crc64"

	"golang.org/x/sys/cpu"
)

var hasCLMUL = cpu.X86.HasAVX && cpu.X86.HasPCLMULQDQ

// foldCRC64 folds p, whose length must be a multiple of 64 and at least 64, to
// 16 bytes with the same CRC, given an inverted initial value.
//
//go:noescape
func foldCRC64(state uint64, p []byte, rest *[16]byte)

func updateCRC64(crc uint64, p []byte) uint64 {
	if len(p) < 128 || !hasCLMUL {
		return crc64.Update(crc, crc64Table, p)
	}
	n := len(p) &^ 63
	var rest [16]byte
	foldCRC64(^crc, p[:n], &rest)
	// rest replaces all data so far for a CRC that starts at zero.
	return crc64.Update(crc64.Update(^uint64(0), crc64Table, rest[:]), crc64Table, p[n:])
}
