//go:build goexperiment.simd

// Copyright 2026 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

package cli

import (
	"io"

	"github.com/tristanisham/zvm/internal/xz"
)

// newXZReader uses the experimental decoder in builds with GOEXPERIMENT=simd.
func newXZReader(r io.Reader) (io.Reader, error) { return xz.NewReader(r) }
