package compress

import (
	"bytes"
	"errors"
	"testing"

	"github.com/shreyaspachpor/syncvault/pkg/chunker"
)

func roundTrip(t *testing.T, in []byte, wantEnc string) {
	t.Helper()
	out, enc := Encode(in)
	if enc != wantEnc {
		t.Fatalf("encoding = %s, want %s", enc, wantEnc)
	}
	got, err := Decode(out, enc)
	if err != nil || !bytes.Equal(got, in) {
		t.Fatalf("round trip failed: err=%v equal=%v", err, bytes.Equal(got, in))
	}
}

func TestCompressibleUsesZstd(t *testing.T) {
	in := bytes.Repeat([]byte("syncvault "), 100_000)
	roundTrip(t, in, Zstd)
	if out, _ := Encode(in); len(out) >= len(in)/2 {
		t.Fatalf("zstd barely compressed: %d -> %d", len(in), len(out))
	}
}

func TestIncompressibleStaysRaw(t *testing.T) {
	roundTrip(t, chunker.GoldenInput(7, 1<<20), Raw)
	roundTrip(t, nil, Raw)
}

func TestCorruptDataFails(t *testing.T) {
	out, enc := Encode(bytes.Repeat([]byte("abc"), 50_000))
	bad := bytes.Clone(out)
	bad[len(bad)/2] ^= 0xff
	if _, err := Decode(bad, enc); err == nil {
		t.Fatal("corrupt zstd decoded without error")
	}
	if _, err := Decode(out[:len(out)/2], enc); err == nil {
		t.Fatal("truncated zstd decoded without error")
	}
	if _, err := Decode(out, "gzip"); err == nil {
		t.Fatal("unknown encoding accepted")
	}
}

func TestDecompressionBombRejected(t *testing.T) {
	bomb := encoder.EncodeAll(make([]byte, chunker.MaxSize+1), nil) // a few hundred bytes
	if _, err := Decode(bomb, Zstd); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("bomb: err = %v, want ErrTooLarge", err)
	}
	if _, err := Decode(make([]byte, chunker.MaxSize+1), Raw); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("oversize raw: err = %v, want ErrTooLarge", err)
	}
	// Exactly MaxSize is a legal chunk.
	if _, err := Decode(encoder.EncodeAll(make([]byte, chunker.MaxSize), nil), Zstd); err != nil {
		t.Fatalf("MaxSize chunk rejected: %v", err)
	}
}
