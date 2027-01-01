package xz

import (
	"hash/crc64"
	"math/rand/v2"
	"testing"
)

func TestCRC64(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	p := make([]byte, 5000)
	for i := range p {
		p[i] = byte(r.Uint32())
	}
	for n := 0; n < 700; n++ {
		off := r.IntN(100)
		for _, init := range []uint64{0, ^uint64(0), r.Uint64()} {
			if got, want := updateCRC64(init, p[off:off+n]), crc64.Update(init, crc64Table, p[off:off+n]); got != want {
				t.Fatalf("%d bytes: got %#x, want %#x", n, got, want)
			}
		}
	}
	if updateCRC64(7, p) != crc64.Update(7, crc64Table, p) {
		t.Fatal("mismatch for 5000 bytes")
	}
}

func BenchmarkCRC64(b *testing.B) {
	p := make([]byte, 1<<18)
	b.SetBytes(int64(len(p)))
	for b.Loop() {
		updateCRC64(0, p)
	}
}
