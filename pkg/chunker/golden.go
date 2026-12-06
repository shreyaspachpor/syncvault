package chunker

import "encoding/binary"

// splitmix64 is the generator behind both the gear table and GoldenInput:
// state += 0x9E3779B97F4A7C15, then the standard splitmix64 finaliser.
type splitmix64 uint64

func (s *splitmix64) next() uint64 {
	*s += 0x9E3779B97F4A7C15
	z := uint64(*s)
	z = (z ^ z>>30) * 0xBF58476D1CE4E5B9
	z = (z ^ z>>27) * 0x94D049BB133111EB
	return z ^ z>>31
}

// fillRandom writes the splitmix64(seed) stream into b as little-endian uint64s.
func fillRandom(b []byte, seed uint64) {
	s := splitmix64(seed)
	var w [8]byte
	for i := 0; i < len(b); i += 8 {
		binary.LittleEndian.PutUint64(w[:], s.next())
		copy(b[i:], w[:])
	}
}

// structuredPeriod is the repeat length of GoldenInput(0, …).
const structuredPeriod = 12 << 20

// GoldenInput returns size deterministic bytes for golden test vectors.
//
// A non-zero seed gives the splitmix64(seed) stream as little-endian uint64s,
// truncated to size. Seed 0 gives a structured input that exercises MaxSize cuts.
// It repeats every 12 MiB, and each period is:
// 6 MiB of zeros, 2 MiB of the seed-1 stream, then 4 copies of the first 1 MiB of the seed-2 stream.
func GoldenInput(seed uint64, size int) []byte {
	b := make([]byte, size)
	if seed != 0 {
		fillRandom(b, seed)
		return b
	}
	period := make([]byte, structuredPeriod)
	fillRandom(period[6<<20:8<<20], 1)
	block := period[8<<20 : 9<<20]
	fillRandom(block, 2)
	for i := 9 << 20; i < structuredPeriod; i += 1 << 20 {
		copy(period[i:], block)
	}
	for i := 0; i < size; i += structuredPeriod {
		copy(b[i:], period)
	}
	return b
}
