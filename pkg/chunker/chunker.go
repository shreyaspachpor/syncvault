// Package chunker splits content into content-defined chunks with FastCDC
// (Xia et al., 2016) using normalised chunking level 2, and names each chunk by
// its BLAKE3 hash. Desktop, server and the WASM build cut identical boundaries
// because the gear table is a committed constant (see gear.go).
package chunker

import (
	"errors"
	"io"

	"github.com/shreyaspachpor/syncvault/pkg/hashing"
)

// Chunk size bounds. Inputs of at most MinSize bytes are a single chunk.
const (
	MinSize = 256 << 10
	AvgSize = 1 << 20
	MaxSize = 4 << 20
)

// Normalised chunking level 2 around AvgSize = 2^20: a mask with 2 more bits
// (harder to match) before AvgSize and 2 fewer bits (easier) after it. The masks
// use the top bits of the gear hash, which depend on the last ~64 bytes read.
const (
	maskS uint64 = (1<<22 - 1) << (64 - 22)
	maskL uint64 = (1<<18 - 1) << (64 - 18)
)

// Chunk describes one chunk of an input.
type Chunk struct {
	Offset int64
	Length int
	Hash   hashing.Hash
}

// Cut returns the length of the first chunk of data. It only looks at the first
// MaxSize bytes, so a caller streaming input must pass MaxSize bytes (or all
// that remain) to get the same boundaries as Split.
func Cut(data []byte) int {
	n := len(data)
	if n <= MinSize {
		return n
	}
	if n > MaxSize {
		n = MaxSize
	}
	normal := AvgSize
	if n < normal {
		normal = n
	}
	fp, i := scan(data, 0, MinSize, normal, maskS)
	if i < normal {
		return i + 1
	}
	if _, i = scan(data, fp, normal, n, maskL); i < n {
		return i + 1
	}
	return n
}

// scan rolls the gear hash over data[from:to] and returns the index of the first
// byte after which fp&mask == 0, or to if there is none. It is unrolled 4x
// because loop overhead otherwise dominates the two-instruction hash update.
func scan(data []byte, fp uint64, from, to int, mask uint64) (uint64, int) {
	i := from
	for ; i+4 <= to; i += 4 {
		d := data[i : i+4 : i+4]
		if fp = fp<<1 + gear[d[0]]; fp&mask == 0 {
			return fp, i
		}
		if fp = fp<<1 + gear[d[1]]; fp&mask == 0 {
			return fp, i + 1
		}
		if fp = fp<<1 + gear[d[2]]; fp&mask == 0 {
			return fp, i + 2
		}
		if fp = fp<<1 + gear[d[3]]; fp&mask == 0 {
			return fp, i + 3
		}
	}
	for ; i < to; i++ {
		if fp = fp<<1 + gear[data[i]]; fp&mask == 0 {
			return fp, i
		}
	}
	return fp, to
}

// Split cuts data into chunks and hashes each one. Empty input has no chunks.
func Split(data []byte) []Chunk {
	var chunks []Chunk
	var off int64
	for len(data) > 0 {
		n := Cut(data)
		chunks = append(chunks, Chunk{Offset: off, Length: n, Hash: hashing.Sum(data[:n])})
		off += int64(n)
		data = data[n:]
	}
	return chunks
}

// ContentHash is a file version's content_hash: BLAKE3 of the ordered raw chunk hashes.
func ContentHash(chunks []Chunk) hashing.Hash {
	buf := make([]byte, 0, len(chunks)*hashing.Size)
	for _, c := range chunks {
		buf = append(buf, c.Hash[:]...)
	}
	return hashing.Sum(buf)
}

// Chunker cuts a stream into chunks using one MaxSize buffer.
type Chunker struct {
	r          io.Reader
	buf        []byte
	start, end int // unconsumed data is buf[start:end]
	off        int64
	eof        bool
}

// New returns a Chunker reading from r.
func New(r io.Reader) *Chunker {
	return &Chunker{r: r, buf: make([]byte, MaxSize)}
}

// Next returns the next chunk and its bytes, or io.EOF after the last one.
// The returned slice is only valid until the next call.
func (c *Chunker) Next() (Chunk, []byte, error) {
	if err := c.fill(); err != nil {
		return Chunk{}, nil, err
	}
	if c.start == c.end {
		return Chunk{}, nil, io.EOF
	}
	data := c.buf[c.start:c.end]
	n := Cut(data)
	ch := Chunk{Offset: c.off, Length: n, Hash: hashing.Sum(data[:n])}
	c.start += n
	c.off += int64(n)
	return ch, data[:n], nil
}

// fill tops the buffer up to MaxSize unconsumed bytes, or to the end of the stream.
func (c *Chunker) fill() error {
	if c.eof || c.end-c.start == MaxSize {
		return nil
	}
	c.end = copy(c.buf, c.buf[c.start:c.end])
	c.start = 0
	for c.end < MaxSize {
		n, err := c.r.Read(c.buf[c.end:])
		c.end += n
		if errors.Is(err, io.EOF) {
			c.eof = true
			return nil
		}
		if err != nil {
			return err
		}
	}
	return nil
}
