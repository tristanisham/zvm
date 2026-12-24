// Copyright 2026 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

//go:build !goexperiment.simd

package xz

import "hash/crc64"

func updateCRC64(crc uint64, p []byte) uint64 { return crc64.Update(crc, ecma, p) }
