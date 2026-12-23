//go:build !noAutoUpgrades

// Copyright 2026 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

package cli

import (
	"os"
	"path/filepath"
	"testing"
)

// FuzzUpgradeUntar covers the self-upgrade extractor, which does not use
// os.Root like the Zig one does.
func FuzzUpgradeUntar(f *testing.F) {
	addArchiveSeeds(f)
	f.Fuzz(func(t *testing.T, n1, l1 string, t1 uint8, m1 uint32, n2, l2 string, t2 uint8, m2 uint32, data []byte) {
		raw, err := buildTar(n1, l1, t1, m1, n2, l2, t2, m2, data)
		if err != nil {
			t.Skip("not representable as tar")
		}
		out, check := newExtractionSandbox(t)
		in := filepath.Join(filepath.Dir(out), "in.tar")
		if err := os.WriteFile(in, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		_ = untar(in, out)
		check()
	})
}
