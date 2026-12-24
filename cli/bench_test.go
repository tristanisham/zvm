// Copyright 2026 Tristan Isham. All rights reserved.
// Use of this source code is governed by the MIT
// license that can be found in the LICENSE file.

package cli

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/charmbracelet/log"
)

// Run with:
//
//	go test ./cli -run '^$' -bench . -benchmem -count 6
//
// Set ZVM_BENCH_ARCHIVE to a Zig .tar.xz to include real extraction.

// benchBytes returns reproducible, moderately compressible data.
func benchBytes(n int, seed uint64) []byte {
	r := rand.New(rand.NewPCG(seed, 1))
	words := strings.Fields("const std = @import(\"std\"); pub fn main() !void { return error.Unexpected; } // comment usize")
	var b bytes.Buffer
	for b.Len() < n {
		fmt.Fprintf(&b, "%s %x ", words[r.IntN(len(words))], r.Uint32())
	}
	return b.Bytes()[:n]
}

func quietLogs(b *testing.B) {
	b.Helper()
	level := log.GetLevel()
	log.SetLevel(log.FatalLevel)
	b.Cleanup(func() { log.SetLevel(level) })
}

func BenchmarkHashFile(b *testing.B) {
	for _, size := range []int{4 << 10, 64 << 20} {
		b.Run(FormatBytes(int64(size)), func(b *testing.B) {
			path := filepath.Join(b.TempDir(), "f")
			if err := os.WriteFile(path, benchBytes(size, 1), 0o644); err != nil {
				b.Fatal(err)
			}
			b.SetBytes(int64(size))
			b.ReportAllocs()
			for b.Loop() {
				if _, err := hashFile(path); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func benchExtract(b *testing.B, extract func(in, out string) error, archive string, size int64) {
	b.Helper()
	b.SetBytes(size)
	b.ReportAllocs()
	parent := b.TempDir()
	for i := 0; b.Loop(); i++ {
		out := filepath.Join(parent, fmt.Sprint(i))
		if err := extract(archive, out); err != nil {
			b.Fatal(err)
		}
		b.StopTimer()
		if err := os.RemoveAll(out); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
	}
}

// BenchmarkExtract reports throughput in uncompressed bytes, except for the
// real archive, where it is archive bytes.
func BenchmarkExtract(b *testing.B) {
	data := benchBytes(8<<20, 2)
	b.Run("tar.xz-8MiB", func(b *testing.B) {
		raw, err := buildTar("zig/zig", "", 0, 0o755, "zig/lib", "", 1, 0o755, data)
		if err != nil {
			b.Fatal(err)
		}
		packed, err := xzCompress(raw)
		if err != nil {
			b.Fatal(err)
		}
		path := filepath.Join(b.TempDir(), "a.tar.xz")
		if err := os.WriteFile(path, packed, 0o644); err != nil {
			b.Fatal(err)
		}
		b.Run("builtin", func(b *testing.B) { benchExtract(b, untarXZBuiltin, path, int64(len(data))) })
		b.Run("system", func(b *testing.B) {
			skipWithoutSystemTar(b)
			benchExtract(b, systemUntarXZ, path, int64(len(data)))
		})
	})
	b.Run("zip-8MiB", func(b *testing.B) {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		w, err := zw.Create("zig/zig")
		if err != nil {
			b.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			b.Fatal(err)
		}
		if err := zw.Close(); err != nil {
			b.Fatal(err)
		}
		path := filepath.Join(b.TempDir(), "a.zip")
		if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
			b.Fatal(err)
		}
		benchExtract(b, unzipSource, path, int64(len(data)))
	})
	if path := os.Getenv("ZVM_BENCH_ARCHIVE"); path != "" {
		b.Run("real", func(b *testing.B) {
			info, err := os.Stat(path)
			if err != nil {
				b.Fatal(err)
			}
			b.Run("builtin", func(b *testing.B) { benchExtract(b, untarXZBuiltin, path, info.Size()) })
			b.Run("system", func(b *testing.B) {
				skipWithoutSystemTar(b)
				benchExtract(b, systemUntarXZ, path, info.Size())
			})
		})
	}
}

// BenchmarkDedupe links two identical 500-file versions. "relink" repeats the
// run when everything is already linked.
func BenchmarkDedupe(b *testing.B) {
	quietLogs(b)
	// The progress bar draws on stderr.
	stderr := os.Stderr
	devNull, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		b.Fatal(err)
	}
	os.Stderr = devNull
	b.Cleanup(func() { os.Stderr = stderr; devNull.Close() })

	const files, size = 500, 8 << 10
	content := benchBytes(files*size, 3)
	populate := func(base string) *ZVM {
		z := &ZVM{baseDir: base}
		for _, v := range []string{"0.14.0", "0.15.0"} {
			for i := range files {
				dir := filepath.Join(base, v, "lib", fmt.Sprint(i%20))
				if err := os.MkdirAll(dir, 0o755); err != nil {
					b.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, fmt.Sprint(i)), content[i*size:(i+1)*size], 0o644); err != nil {
					b.Fatal(err)
				}
			}
		}
		return z
	}
	b.Run("first", func(b *testing.B) {
		b.SetBytes(2 * files * size)
		b.ReportAllocs()
		parent := b.TempDir()
		for i := 0; b.Loop(); i++ {
			b.StopTimer()
			base := filepath.Join(parent, fmt.Sprint(i))
			z := populate(base)
			b.StartTimer()
			report, err := z.Dedupe(nil)
			if err != nil {
				b.Fatal(err)
			}
			b.StopTimer()
			if report.Linked != files {
				b.Fatalf("linked %d files, want %d", report.Linked, files)
			}
			os.RemoveAll(base)
			b.StartTimer()
		}
	})
	b.Run("relink", func(b *testing.B) {
		z := populate(b.TempDir())
		if _, err := z.Dedupe(nil); err != nil {
			b.Fatal(err)
		}
		b.SetBytes(2 * files * size)
		b.ReportAllocs()
		for b.Loop() {
			if _, err := z.Dedupe(nil); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkGetInstalledVersions(b *testing.B) {
	for _, n := range []int{5, 100} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			z := &ZVM{baseDir: b.TempDir()}
			for i := range n {
				if err := os.Mkdir(filepath.Join(z.baseDir, fmt.Sprintf("0.%d.0", i)), 0o755); err != nil {
					b.Fatal(err)
				}
			}
			b.ReportAllocs()
			for b.Loop() {
				if _, err := z.GetInstalledVersions(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkFindVersionSource measures the work the --use-on-cd hook does on
// every directory change, from ten directories below the project root.
func BenchmarkFindVersionSource(b *testing.B) {
	root := b.TempDir()
	deep := filepath.Join(root, "a/b/c/d/e/f/g/h/i/j")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		b.Fatal(err)
	}
	zon := `.{ .name = .app, .version = "0.0.1", .minimum_zig_version = "0.15.1", .paths = .{ "src", "build.zig" } }`
	if err := os.WriteFile(filepath.Join(root, "build.zig.zon"), []byte(zon), 0o644); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, ok, err := FindVersionSource(deep); err != nil || !ok {
			b.Fatal(ok, err)
		}
	}
}

func BenchmarkParseMinimumZigVersion(b *testing.B) {
	for _, deps := range []int{2, 1000} {
		b.Run(fmt.Sprintf("%ddeps", deps), func(b *testing.B) {
			var zon strings.Builder
			zon.WriteString(".{ .name = .app, .minimum_zig_version = \"0.15.1\", .dependencies = .{\n")
			for i := range deps {
				fmt.Fprintf(&zon, ".dep%d = .{ .url = \"https://example.com/%d.tar.gz\", .hash = \"dep-0.1.0-abcdefghijklmnop\" },\n", i, i)
			}
			zon.WriteString("} }")
			data := []byte(zon.String())
			b.SetBytes(int64(len(data)))
			b.ReportAllocs()
			for b.Loop() {
				if _, ok := parseMinimumZigVersion(data); !ok {
					b.Fatal("not parsed")
				}
			}
		})
	}
}

func BenchmarkParseZvmLock(b *testing.B) {
	data := append(bytes.Repeat([]byte("const x = 1; // filler\n"), 1000), "//! zvm-lock: 0.15.1\n"...)
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for b.Loop() {
		if _, ok := parseZvmLock(data); !ok {
			b.Fatal("not parsed")
		}
	}
}

func BenchmarkResolveVersionShorthand(b *testing.B) {
	available := []string{"master"}
	for i := range 50 {
		available = append(available, fmt.Sprintf("0.%d.%d", i/4, i%4))
	}
	for _, input := range []string{"0.12.0", "0.12", "stable"} {
		b.Run(input, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := resolveVersionShorthand(input, available); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkDecodeSettings(b *testing.B) {
	data, err := json.Marshal(DefaultSettings)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		var s Settings
		if problems := decodeSettings(data, &s); len(problems) != 0 {
			b.Fatal(problems)
		}
	}
}
