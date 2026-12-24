# XZ decoding in ZVM

Zig and ZLS downloads are already on disk by the time extraction starts.
`NewReader` uses the file and its size to read the XZ index first. It can
then stream the tar data in order even when an older archive omits sizes in
its block headers. The reader has no dependency on C or an installed `xz`.
`github.com/ulikunitz/xz` remains in the test suite as an encoder and baseline.

## Scope and tradeoffs

- Each [XZ block](https://tukaani.org/xz/xz-file-format.txt) must use one
  LZMA2 filter. Stored and compressed chunks, dictionary resets, multiple
  blocks, concatenated streams and stream padding are supported.
- The reader checks header and index CRCs, lengths, padding and block checks
  (none, CRC32, CRC64 or SHA-256). Read through EOF and call `Close` before
  closing the file. Tar end markers can precede the last XZ check.
- Each decoder uses up to 64 MiB of history and 2 MiB for a chunk that
  crosses the ring boundary. The reader rejects a block when both its
  declared dictionary and its output exceed 64 MiB. It accepts up to 65,536
  blocks and 65,536 streams, with an index limit of 2 MiB per stream.
- When `GOMAXPROCS > 1` and a second block is available, one goroutine
  starts that block in a second dictionary. It stops filling when that
  dictionary would need to wrap. This trades up to 66 MiB of additional
  buffers for overlap. Single-block releases only use one decoder.

## Measurements

Linux/amd64 VM, Intel Xeon Platinum 8573C, Go 1.27.5, `GOMAXPROCS=4`.
Each cell is median seconds per complete archive with the observed range
in parentheses. Runs used shuffled order and one timed iteration per
process. The VM showed substantial timing variation. Small differences
between the default and experimental builds are inconclusive.

| Workload | Rounds | ulikunitz v0.5.17 | ZVM | ZVM with SIMD |
| --- | ---: | ---: | ---: | ---: |
| Zig 0.15.2 decode | 5 | 10.03 (8.90–11.58) | 6.62 (4.25–8.47) | 5.40 (5.15–6.13) |
| Zig 0.17.1 decode | 3 | 13.03 (12.45–13.33) | 5.40 (5.33–6.85) | 5.78 (5.06–6.85) |
| ZLS 0.17.1 decode | 5 | 0.67 (0.61–0.88) | 0.49 (0.29–0.56) | 0.45 (0.31–0.75) |
| Zig 0.15.2 extraction | 3 | 13.60 (12.57–14.87) | 9.70 (5.54–10.09) | 9.29 (8.86–9.62) |

`BenchmarkDecode` starts with the compressed bytes in memory and reads
through EOF into `io.Discard`. Throughput uses uncompressed bytes. The
Zig 0.15.2 archive expands from 53,733,924 to 359,075,840 bytes. Its median
allocation count fell from 20,820,120 to 18 and total allocated bytes from
400.6 MB to 69.4 MB. These are cumulative allocations per operation.

`BenchmarkExtractXZ` includes opening the archive, decoding, parsing tar,
creating directories and writing files. Cleanup runs outside the timer.
Both decoders use the same tar code and shared 128 KiB buffer. With the
ZVM reader, reusing that buffer reduced total allocations from 701 MB to
108 MB per extraction. The three-round measurements used CPU affinity
restricted to four virtual CPUs. Compare columns within a row.

In a separate four-round comparison of Zig 0.17.1, block read-ahead took
4.99 s versus 5.56 s serially, with 138.8 MB versus 69.4 MB allocated.
Zig 0.15.2 and ZLS 0.17.1 each have just one block.

## SIMD findings

A CPU profile of the previous decoder on Zig 0.17.1 attributed about 46%
of samples cumulatively to range-bit decoding, 18% directly to memory
moves, and 3% directly to CRC64. Each range-coded bit selects the next
probability and updates the interval. The new loop keeps the interval in
local variables and lets Go use conditional moves. The Zig 0.15.2 stream
has 876 compressed chunks and only one probability reset.

With `GOEXPERIMENT=simd`, Go 1.27's [portable SIMD package](https://pkg.go.dev/simd)
can fold the CRC64 of several lanes with carry-less multiplication. The
code uses `hash/crc64` for short inputs and machines without hardware support.
For 256 KiB buffers, median CRC64 throughput over three runs was 19.40 GB/s
with SIMD and 1.25 GB/s with the standard library. The improvement in this
isolated checksum benchmark did not consistently translate to faster decoding.

The experiment remains opt-in. A separate amd64 trial using 16-byte SIMD
loads and stores for non-overlapping matches showed no consistent gain
over Go's `copy` in three runs each. The decoder uses `copy` and handles
overlapping matches by doubling the available prefix.

## Reproduce

Run from the repository root with a trusted archive. Use an absolute path
because Go runs tests in each package directory. Without `ZVM_XZ_BENCH`,
the decode benchmark generates a small offline fixture and the extraction
benchmark skips.

```sh
export GOMAXPROCS=4
export ZVM_XZ_BENCH="$PWD/zig-x86_64-linux-0.15.2.tar.xz"

go test ./internal/xz -run '^$' -bench '^BenchmarkDecode$' -benchtime=1x -count=5 -benchmem
go test ./cli -run '^$' -bench '^BenchmarkExtractXZ$' -benchtime=1x -count=3 -benchmem
GOEXPERIMENT=simd go test ./internal/xz -run '^$' -bench '^BenchmarkDecode$' -benchtime=1x -count=5 -benchmem
GOEXPERIMENT=simd go test ./cli -run '^$' -bench '^BenchmarkExtractXZ$' -benchtime=1x -count=3 -benchmem
GOEXPERIMENT=simd go test ./internal/xz -run '^TestCRC64$' -bench '^BenchmarkCRC64$' -count=3
```

The Linux x86_64 inputs came from the [Zig download index](https://ziglang.org/download/index.json)
and [ZLS release index](https://releases.zigtools.org/v1/zls/index.json).
Verify the compressed files against the published SHA-256 values before use.
The [Zig 0.15.2 archive](https://ziglang.org/download/0.15.2/zig-x86_64-linux-0.15.2.tar.xz)
used here had SHA-256 `02aa270f183da276e5b5920b1dac44a63f1a49e55050ebde3aecc9eb82f93239`.

For independent output checks, compare the complete decompressed byte
stream with `xz -dc`. Both builds matched XZ Utils 5.8.1 on those three
inputs, Linux x86_64 Zig 0.11.0 and macOS aarch64 Zig 0.17.1.

```sh
go test -race ./internal/xz ./cli
go test ./internal/xz -run '^$' -fuzz '^FuzzLZMA2$' -fuzztime=40s
go test ./internal/xz -run '^$' -fuzz '^FuzzReader$' -fuzztime=20s
```
