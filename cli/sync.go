// Copyright 2025 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

package cli

import (
	"fmt"
	"os"
	"path/filepath"
)

// Sync parses the build.zig file in the current directory to find a "zvm-lock" configuration
// and switches to the specified Zig version.
func (z *ZVM) Sync() error {
	cwd, err := os.Getwd()
	if err != nil {
		cwd = "."
	}

	buildZigPath := filepath.Join(cwd, "build.zig")
	if _, err := os.Stat(buildZigPath); err != nil {
		return fmt.Errorf("build.zig not found in %q", buildZigPath)
	}

	data, err := os.ReadFile(buildZigPath)
	if err != nil {
		return fmt.Errorf("error opening build.zig: %w", err)
	}

	version, malformed := scanZvmLock(data)
	if malformed != "" {
		return fmt.Errorf("%w: improper zvm-lock line %q in build.zig: should be `//! zvm-lock: <version>`", ErrInvalidInput, malformed)
	}
	if version == "" {
		return nil
	}
	_, err = z.Use(version)
	return err
}
