// Copyright 2026 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

package cli

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSync(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script as zig")
	}
	tests := []struct {
		name, build string
		wantErr     error
		wantUse     bool
	}{
		{"lock", "//! zvm-lock: 0.1.0\n", nil, true},
		{"indented lock", "\n  //! zvm-lock: v0.1.0\n", nil, true},
		{"lock after a very long line", "// " + strings.Repeat("x", 100_000) + "\n//! zvm-lock: 0.1.0", nil, true},
		{"unrelated comment with colons", "//! See: https://example.com:80\n//! zvm-lock: 0.1.0\n", nil, true},
		{"no colon", "//! zvm-lock\n", ErrInvalidInput, false},
		{"no value", "//! zvm-lock:\n", ErrInvalidInput, false},
		{"no lock", "//! hello\n", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(MultishellEnv, "")
			z := newStoreTestZVM(t, []storeTestFile{{path: "0.1.0/zig", content: "#!/bin/sh\necho 0.1.0\n", mode: 0o755}})
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "build.zig"), []byte(tt.build), 0o644); err != nil {
				t.Fatal(err)
			}
			t.Chdir(dir)
			if err := z.Sync(); !errors.Is(err, tt.wantErr) {
				t.Fatalf("Sync() = %v, want %v", err, tt.wantErr)
			}
			_, err := os.Stat(filepath.Join(z.baseDir, "bin", "zig"))
			if used := err == nil; used != tt.wantUse {
				t.Errorf("version in use: %v, want %v", used, tt.wantUse)
			}
		})
	}
}
