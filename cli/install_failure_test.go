// Copyright 2026 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// publish makes archive, correctly signed, the only build of 0.15.2.
func (f *installFixture) publish(t *testing.T, archive []byte) {
	t.Helper()
	arch, osName := zigStyleSysInfo()
	sig := f.signer.signFile(t, archive, f.name)
	f.goodMirr.files["/"+f.name], f.goodMirr.files["/"+f.name+".minisig"] = archive, sig
	index, err := json.Marshal(map[string]any{"0.15.2": map[string]any{arch + "-" + osName: map[string]any{
		"tarball": f.origin.URL + "/download/0.15.2/" + f.name,
		"shasum":  sha256Hex(archive),
	}}})
	if err != nil {
		t.Fatal(err)
	}
	f.origin.files["/index.json"] = index
}

// checkVersions checks that exactly want is installed, and that no archives or
// other directories are left in the base directory.
func checkVersions(t *testing.T, z *ZVM, want ...string) {
	t.Helper()
	got, err := z.GetInstalledVersions()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("installed versions = %q, want %q", got, want)
	}
	entries, err := os.ReadDir(z.baseDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() && !slices.Contains(want, e.Name()) || strings.HasSuffix(e.Name(), ".xz") {
			t.Errorf("%s was left behind", e.Name())
		}
	}
}

func TestInstallFailedExtractionLeavesNothing(t *testing.T) {
	stem := func(f *installFixture) string { return strings.TrimSuffix(f.name, ".tar.xz") }
	tests := []struct {
		name    string
		archive func(t *testing.T, f *installFixture) []byte
	}{
		{"last byte missing", func(_ *testing.T, f *installFixture) []byte { return f.good[:len(f.good)-1] }},
		{"cut in the middle", func(_ *testing.T, f *installFixture) []byte { return f.good[:len(f.good)/2] }},
		{"not an archive", func(*testing.T, *installFixture) []byte { return []byte("hello") }},
		{"escapes the directory", func(t *testing.T, f *installFixture) []byte { return zigTarball(t, stem(f)+"/../..", "zig") }},
	}
	for _, tt := range tests {
		for _, installed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/installed=%t", tt.name, installed), func(t *testing.T) {
				f := newInstallFixture(t, func(*installFixture) map[string][]byte { return map[string][]byte{} })
				var want []string
				if installed {
					want = []string{"0.15.2"}
					if err := os.Mkdir(filepath.Join(f.z.baseDir, "0.15.2"), 0755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(f.z.baseDir, "0.15.2", "zig"), []byte("old"), 0755); err != nil {
						t.Fatal(err)
					}
				}
				f.publish(t, tt.archive(t, f))
				options := InstallOptions{Force: true, Mirror: true, SkipUse: true}
				if _, err := f.z.Install("0.15.2", options); !errors.Is(err, ErrExtractFail) {
					t.Fatalf("Install() error = %v, want %v", err, ErrExtractFail)
				}
				checkVersions(t, f.z, want...)
				if installed {
					if zig, err := os.ReadFile(filepath.Join(f.z.baseDir, "0.15.2", "zig")); string(zig) != "old" {
						t.Errorf("installed zig = %q, %v; want it unchanged", zig, err)
					}
				}

				// The store lock must have been released. The bad archive's hash
				// was pinned because its signature is valid.
				if err := os.Remove(filepath.Join(f.z.baseDir, knownHashesFile)); err != nil {
					t.Fatal(err)
				}
				f.publish(t, f.good)
				if _, err := f.z.Install("0.15.2", options); err != nil {
					t.Fatal(err)
				}
				checkVersions(t, f.z, "0.15.2")
				if zig, err := os.ReadFile(filepath.Join(f.z.baseDir, "0.15.2", "zig")); string(zig) != "zig 0.15.2" {
					t.Errorf("installed zig = %q, %v", zig, err)
				}
			})
		}
	}
}

// TestInstallRemovesAbandonedExtraction covers a zvm that was killed.
func TestInstallRemovesAbandonedExtraction(t *testing.T) {
	f := newInstallFixture(t, func(*installFixture) map[string][]byte { return map[string][]byte{} })
	if err := os.MkdirAll(filepath.Join(f.z.baseDir, extractDirPrefix+"1", "new", "zig"), 0755); err != nil {
		t.Fatal(err)
	}
	if got, err := f.z.GetInstalledVersions(); err != nil || len(got) != 0 {
		t.Errorf("GetInstalledVersions() = %q, %v; want none", got, err)
	}
	if _, err := f.z.Install("0.15.2", InstallOptions{Mirror: true, SkipUse: true}); err != nil {
		t.Fatal(err)
	}
	checkVersions(t, f.z, "0.15.2")
}

func TestInstallZlsFailureLeavesNothing(t *testing.T) {
	arch, osName := zigStyleSysInfo()
	if zigArchiveExtension() != ".tar.xz" {
		t.Skip("fixture builds .tar.xz archives")
	}
	archive := zigTarball(t, "zls", "zls")
	archive = archive[:len(archive)-1]
	srv := newFileServer(t, map[string][]byte{"/zls.tar.xz": archive})
	srv.files["/v1/zls/select-version"], _ = json.Marshal(map[string]any{"version": "0.15.0", arch + "-" + osName: map[string]any{
		"tarball": srv.URL + "/zls.tar.xz", "shasum": sha256Hex(archive),
	}})
	srv.files["/v1/zls/index.json"] = []byte("{}")
	for _, installed := range []bool{false, true} {
		t.Run(fmt.Sprintf("installed=%t", installed), func(t *testing.T) {
			z := &ZVM{baseDir: t.TempDir(), Settings: DefaultSettings}
			z.Settings.ZlsVMU = srv.URL + "/"
			var want []string
			if installed {
				want = []string{"0.15.2"}
				if err := os.Mkdir(filepath.Join(z.baseDir, "0.15.2"), 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(z.baseDir, "0.15.2", "zig"), []byte("zig"), 0644); err != nil {
					t.Fatal(err)
				}
			}
			if err := z.InstallZls("0.15.2", "only-runtime", true, false, true); !errors.Is(err, ErrExtractFail) {
				t.Fatalf("InstallZls() error = %v, want %v", err, ErrExtractFail)
			}
			checkVersions(t, z, want...)
		})
	}
}

func TestArchiveRoot(t *testing.T) {
	tests := []struct {
		name  string
		paths []string // directories end in a slash
		want  string   // empty for an error
	}{
		{"named after the archive", []string{"zig-1/"}, "zig-1"},
		{"beside other files", []string{"zig-1/", "README"}, "zig-1"},
		{"other name", []string{"build/"}, "build"},
		{"ambiguous", []string{"a/", "b/"}, ""},
		{"no directory", []string{"zig"}, ""},
		{"file with the name", []string{"zig-1"}, ""},
		{"empty", nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			for _, p := range tt.paths {
				var err error
				if name, ok := strings.CutSuffix(p, "/"); ok {
					err = os.Mkdir(filepath.Join(dir, name), 0755)
				} else {
					err = os.WriteFile(filepath.Join(dir, p), nil, 0644)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			got, err := archiveRoot(dir, "zig-1")
			if tt.want == "" {
				if err == nil {
					t.Fatalf("archiveRoot() = %q, want an error", got)
				}
			} else if err != nil || got != filepath.Join(dir, tt.want) {
				t.Fatalf("archiveRoot() = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestReplaceDirRestoresTarget(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "0.15.2")
	if err := os.Mkdir(target, 0755); err != nil {
		t.Fatal(err)
	}
	if err := replaceDir(filepath.Join(dir, "missing"), target, filepath.Join(dir, "old")); err == nil {
		t.Fatal("no error")
	}
	if _, err := os.Stat(target); err != nil {
		t.Errorf("target was not restored: %v", err)
	}
}
