//go:build !amd64 || purego

// Copyright 2026 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

package xz

func (d *lzmaDecoder) decodeChunk(in []byte, size int) error { return d.decodeChunkGo(in, size) }
