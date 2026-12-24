package xz

import (
	"bytes"
	"encoding/hex"
	"io"
	"math/rand/v2"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"testing"

	ref "github.com/ulikunitz/xz"
	"github.com/ulikunitz/xz/lzma"
)

// sample returns data with matches of all lengths and distances.
func sample(seed uint64, n, alphabet, matches int) []byte {
	r := rand.New(rand.NewPCG(seed, 7))
	b := make([]byte, 0, n+400)
	for len(b) < n {
		if len(b) == 0 || r.IntN(100) >= matches {
			b = append(b, byte(r.IntN(alphabet)))
			continue
		}
		dist := 1 + r.IntN(min(len(b), 1<<r.IntN(23)))
		for l := 1 + r.IntN(400); l > 0; l-- {
			b = append(b, b[len(b)-dist])
		}
	}
	return b[:n]
}

// decodeLZMA2 decodes a raw LZMA2 stream with the given chunk decoder.
func decodeLZMA2(in []byte, dict int, chunk func(*lzmaDecoder, []byte, int) error) ([]byte, error) {
	d := newLZMA2Decoder(bytes.NewReader(in), dict)
	d.decode = chunk
	var out []byte
	for {
		p, err := d.next()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		out = append(out, p...)
	}
}

// compare checks that the default and the Go decoder agree with each other, and
// with the reference unless that accepts data that these reject.
func compare(t *testing.T, in []byte, dict int) {
	t.Helper()
	got, err := decodeLZMA2(in, dict, (*lzmaDecoder).decodeChunk)
	got2, err2 := decodeLZMA2(in, dict, (*lzmaDecoder).decodeChunkGo)
	if !bytes.Equal(got, got2) || (err == nil) != (err2 == nil) {
		t.Fatalf("decoders differ: %d bytes, %v; Go: %d bytes, %v", len(got), err, len(got2), err2)
	}
	r, refErr := lzma.Reader2Config{DictCap: dict}.NewReader2(bytes.NewReader(in))
	if refErr != nil {
		t.Fatal(refErr)
	}
	want, refErr := io.ReadAll(io.LimitReader(r, int64(len(got))+1))
	if err == nil && (refErr != nil || !bytes.Equal(got, want)) {
		t.Fatalf("accepted %d bytes, reference: %d bytes, %v", len(got), len(want), refErr)
	}
	if err != nil && len(want) >= len(got) && !bytes.Equal(got, want[:len(got)]) {
		t.Fatal("output before the error differs from the reference")
	}
}

func encodeLZMA2(t testing.TB, data []byte, p lzma.Properties, dict int) []byte {
	var buf bytes.Buffer
	w, err := lzma.Writer2Config{Properties: &p, DictCap: dict}.NewWriter2(&buf)
	if err != nil {
		t.Fatal(err)
	}
	_, err = w.Write(data)
	if err == nil {
		err = w.Flush()
	}
	if err != nil {
		t.Skip("reference encoder failed: ", err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func FuzzLZMA2Valid(f *testing.F) {
	f.Add(uint64(1), uint32(70000), uint8(4), uint8(20), uint8(3), uint8(0), uint8(2), uint8(0))
	f.Add(uint64(2), uint32(300000), uint8(255), uint8(1), uint8(0), uint8(4), uint8(4), uint8(5))
	f.Fuzz(func(t *testing.T, seed uint64, n uint32, alphabet, matches, lc, lp, pb, dict uint8) {
		data := sample(seed, int(n%400000), int(alphabet)+1, int(matches)%60)
		p := lzma.Properties{LC: int(lc) % 5, LP: int(lp) % 5, PB: int(pb) % 5}
		p.LP = min(p.LP, 4-p.LC)
		size := 4096 << (dict % 8)
		in := encodeLZMA2(t, data, p, size)
		got, err := decodeLZMA2(in, size, (*lzmaDecoder).decodeChunk)
		if err != nil || !bytes.Equal(got, data) {
			t.Fatalf("got %d of %d bytes, %v", len(got), len(data), err)
		}
		compare(t, in, size)
	})
}

func FuzzLZMA2Corrupt(f *testing.F) {
	f.Add(uint64(1), uint32(9000), uint8(4), []byte{1, 2, 3, 4, 5, 6})
	f.Add(uint64(3), uint32(90000), uint8(250), []byte{0, 9, 0, 40, 90, 200, 255, 0, 1})
	f.Fuzz(func(t *testing.T, seed uint64, n uint32, alphabet uint8, edits []byte) {
		data := sample(seed, int(n%100000), int(alphabet)+1, 20)
		in := encodeLZMA2(t, data, lzma.Properties{LC: int(seed % 4), PB: int(seed % 5)}, 4096)
		for ; len(edits) >= 4; edits = edits[4:] {
			in[(int(edits[0])|int(edits[1])<<8|int(edits[2])<<16)%len(in)] = edits[3]
		}
		if len(edits) > 1 {
			in = in[:(int(edits[0])|int(edits[1])<<8)%len(in)]
		}
		compare(t, in, 4096)
	})
}

// FuzzReader covers the container format. Whatever is accepted must be what the
// reference returns.
func FuzzReader(f *testing.F) {
	for _, check := range []byte{ref.CRC32, ref.CRC64, ref.SHA256} {
		var buf bytes.Buffer
		w, err := ref.WriterConfig{CheckSum: check}.NewWriter(&buf)
		if err != nil {
			f.Fatal(err)
		}
		w.Write([]byte("hello hello hello hello"))
		w.Close()
		f.Add(buf.Bytes())
		f.Add(append(append(bytes.Clone(buf.Bytes()), 0, 0, 0, 0), buf.Bytes()...))
	}
	f.Fuzz(func(t *testing.T, in []byte) {
		const limit = 1 << 22
		r, err := NewReader(bytes.NewReader(in))
		if err != nil {
			return
		}
		got, err := io.ReadAll(io.LimitReader(r, limit))
		if err != nil || len(got) == limit || r.lzma2 != nil && r.lzma2.dictSize > 1<<26 {
			return
		}
		rr, err := ref.NewReader(bytes.NewReader(in))
		if err != nil {
			t.Fatal("reference rejects the header: ", err)
		}
		want, err := io.ReadAll(rr)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("accepted %d bytes, reference: %d bytes, %v", len(got), len(want), err)
		}
	})
}

// TestTruncated cuts a file with two streams at every position.
func TestTruncated(t *testing.T) {
	var buf bytes.Buffer
	var ends []int
	// The sizes vary the amount of padding in the index.
	for _, size := range []int{20, 0, 200, 1 << 14, 1 << 21} {
		w, err := ref.NewWriter(&buf)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(make([]byte, size)); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		ends = append(ends, buf.Len())
	}
	for n := range buf.Len() + 1 {
		r, err := NewReader(bytes.NewReader(buf.Bytes()[:n]))
		if err == nil {
			_, err = io.ReadAll(r)
		}
		if complete := slices.Contains(ends, n); complete != (err == nil) {
			t.Errorf("%d of %d bytes: %v", n, buf.Len(), err)
		}
	}
}

// TestSystemXZ decodes what liblzma writes, with settings the reference encoder
// does not use, and checks that damaged files are rejected.
func TestSystemXZ(t *testing.T) {
	path, err := exec.LookPath("xz")
	if err != nil {
		t.Skip(err)
	}
	// Longer than the window, so that it has to be moved.
	data := sample(5, 10<<20, 200, 40)
	for _, args := range [][]string{
		{"--lzma2=lc=0,lp=0,pb=0"},
		{"--lzma2=lc=4,lp=0,pb=4", "--check=none"},
		{"--lzma2=lc=0,lp=4,pb=0", "--check=crc32"},
		{"--lzma2=lc=1,lp=3,pb=1", "--check=sha256"},
		{"--lzma2=dict=4KiB"},
		{"--lzma2=dict=64KiB,nice=273"},
		{"--lzma2=preset=0", "-T2", "--block-size=1MiB"},
		{"-6"},
	} {
		t.Run(args[0], func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command(path, append([]string{"-c"}, args...)...)
			cmd.Stdin = bytes.NewReader(data)
			in, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			read := func(in []byte) ([]byte, error) {
				r, err := NewReader(bytes.NewReader(in))
				if err != nil {
					return nil, err
				}
				return io.ReadAll(r)
			}
			if got, err := read(in); err != nil || !bytes.Equal(got, data) {
				t.Fatalf("got %d of %d bytes, %v", len(got), len(data), err)
			}
			if _, err := read(in[:len(in)-1]); err == nil {
				t.Error("truncated file accepted")
			}
			if len(args) > 1 && args[1] == "--check=none" {
				return
			}
			bad := bytes.Clone(in)
			bad[len(bad)/2] ^= 1
			if _, err := read(bad); err == nil {
				t.Error("damaged file accepted")
			}
		})
	}
}

func benchmarkReader(b *testing.B, open func(io.Reader) (io.Reader, error)) {
	raw, err := os.ReadFile(os.Getenv("ZVM_BENCH_ARCHIVE"))
	if err != nil {
		b.Skip("ZVM_BENCH_ARCHIVE is not a readable .xz file")
	}
	b.ReportAllocs()
	for b.Loop() {
		r, err := open(bytes.NewReader(raw))
		if err != nil {
			b.Fatal(err)
		}
		n, err := io.Copy(io.Discard, r)
		if err != nil {
			b.Fatal(err)
		}
		b.SetBytes(n)
	}
}

func BenchmarkReader(b *testing.B) {
	benchmarkReader(b, func(r io.Reader) (io.Reader, error) { return NewReader(r) })
}

func BenchmarkReference(b *testing.B) {
	benchmarkReader(b, func(r io.Reader) (io.Reader, error) { return ref.NewReader(r) })
}

// countingSource counts the bytes read from it. It is not synchronized, so
// the race detector notices reads in the background.
type countingSource struct {
	r io.Reader
	n int
}

func (c *countingSource) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += n
	return n, err
}

// TestNoReadAfterError checks that the background goroutine has ended when Read
// returns an error. The block is longer than its header says.
func TestNoReadAfterError(t *testing.T) {
	in, err := hex.DecodeString("fd377a585a000000ff12d94102800121010000009280502001000361626364020003656667680000000000001cdf4421a3a1c2b1")
	if err != nil {
		t.Fatal(err)
	}
	for range 200 {
		src := &countingSource{r: bytes.NewReader(append(bytes.Clone(in), make([]byte, 64)...))}
		r, err := NewReader(src)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.ReadAll(r); err == nil {
			t.Fatal("no error")
		}
		n := src.n
		runtime.Gosched()
		if src.n != n {
			t.Fatal("source read after an error")
		}
	}
}

func TestInvalidPropertiesNotStored(t *testing.T) {
	var d lzmaDecoder
	if err := d.setProperties(4 + 4*9); err == nil { // lc=4, lp=4
		t.Fatal("no error")
	}
	d.resetState() // used to panic
}
