// Copyright 2026 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/charmbracelet/log"
)

// extractStagingPrefix names the directories systemUntarXZ extracts into.
// GetInstalledVersions ignores them, so one left behind by a killed install
// is never mistaken for a Zig version.
const extractStagingPrefix = ".zvm-extract-"

// systemUntarXZ extracts the .tar.xz file in to out with the system's xz and
// tar, which are about twice as fast as the Go decoder. Any error means out
// holds nothing from the archive and the caller should use the built-in
// extractor.
//
// Files are staged in a directory inside out and only moved into place once
// both programs succeed. Callers must hold the store lock when out is shared,
// because staging directories abandoned by earlier runs are removed.
func systemUntarXZ(in, out string) (err error) {
	xzPath, err := exec.LookPath("xz")
	if err != nil {
		return err
	}
	tarPath, err := exec.LookPath("tar")
	if err != nil {
		return err
	}

	if in, err = filepath.Abs(in); err != nil {
		return err
	}
	if err := os.MkdirAll(out, 0755); err != nil {
		return err
	}
	entries, err := os.ReadDir(out)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), extractStagingPrefix) {
			_ = os.RemoveAll(filepath.Join(out, entry.Name()))
		}
	}
	staging, err := os.MkdirTemp(out, extractStagingPrefix+"*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)

	if err := runSystemUntar(xzPath, tarPath, in, staging); err != nil {
		return err
	}
	if err := checkStagedTree(staging); err != nil {
		return err
	}
	return moveStagedEntries(staging, out)
}

// runSystemUntar runs the equivalent of `xz -dc in | tar -xf -` in dir.
func runSystemUntar(xzPath, tarPath, in, dir string) error {
	// Options the user set for their own archives must not change ours.
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool {
		key, _, _ := strings.Cut(kv, "=")
		return key == "TAR_OPTIONS" || key == "XZ_OPT" || key == "XZ_DEFAULTS"
	})

	var xzErr, tarErr bytes.Buffer
	xzCmd := exec.Command(xzPath, "-dc", "--", in)
	xzCmd.Env, xzCmd.Stderr = env, &xzErr
	// Running as root, tar would otherwise restore the archive's owners and
	// ignore the umask.
	tarCmd := exec.Command(tarPath, "-xf", "-", "--no-same-owner", "--no-same-permissions")
	tarCmd.Dir, tarCmd.Env, tarCmd.Stderr = dir, env, &tarErr

	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	xzCmd.Stdout, tarCmd.Stdin = w, r

	if err := tarCmd.Start(); err != nil {
		r.Close()
		w.Close()
		return err
	}
	xzRunErr := xzCmd.Start()
	// The children hold their own copies. Closing ours lets tar see the end
	// of input, and xz a broken pipe if tar stops early.
	r.Close()
	w.Close()
	if xzRunErr == nil {
		xzRunErr = xzCmd.Wait()
	}
	tarRunErr := tarCmd.Wait()

	if xzRunErr != nil {
		xzRunErr = fmt.Errorf("xz: %w: %s", xzRunErr, bytes.TrimSpace(xzErr.Bytes()))
	}
	if tarRunErr != nil {
		tarRunErr = fmt.Errorf("tar: %w: %s", tarRunErr, bytes.TrimSpace(tarErr.Bytes()))
	}
	return errors.Join(xzRunErr, tarRunErr)
}

// checkStagedTree rejects anything the built-in extractor would not create:
// devices, pipes, sockets, and setuid or setgid files.
func checkStagedTree(staging string) error {
	return filepath.WalkDir(staging, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		switch d.Type() {
		case fs.ModeDir, fs.ModeSymlink:
			return nil
		case 0:
			info, err := d.Info()
			if err != nil {
				return err
			}
			if info.Mode()&(fs.ModeSetuid|fs.ModeSetgid) == 0 {
				return nil
			}
		}
		return fmt.Errorf("unexpected file type %s: %s", d.Type(), path)
	})
}

// moveStagedEntries moves the contents of staging into out, or leaves out as
// it was. Merging into existing entries is left to the built-in extractor.
func moveStagedEntries(staging, out string) error {
	entries, err := os.ReadDir(staging)
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		return errors.New("archive produced no files")
	}
	for _, entry := range entries {
		if _, err := os.Lstat(filepath.Join(out, entry.Name())); !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%s already exists in %s", entry.Name(), out)
		}
	}

	var moved []string
	for _, entry := range entries {
		target := filepath.Join(out, entry.Name())
		if err := os.Rename(filepath.Join(staging, entry.Name()), target); err != nil {
			for _, path := range moved {
				if rmErr := os.RemoveAll(path); rmErr != nil {
					log.Debug("could not undo system extraction", "path", path, "err", rmErr)
				}
			}
			return err
		}
		moved = append(moved, target)
	}
	return nil
}
