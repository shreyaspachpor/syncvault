package chunker

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"math/rand/v2"
	"os"
	"slices"
	"testing"
	"testing/quick"
)

var update = flag.Bool("update", false, "rewrite testdata/golden.json")

type goldenChunk struct {
	Offset int64  `json:"offset"`
	Length int    `json:"length"`
	Hash   string `json:"hash"`
}

type goldenCase struct {
	Name        string        `json:"name"`
	Seed        uint64        `json:"seed"` // kept below 2^53 so JavaScript reads it exactly
	Size        int           `json:"size"`
	Chunks      []goldenChunk `json:"chunks"`
	ContentHash string        `json:"content_hash"`
}

var goldenInputs = []goldenCase{
	{Name: "empty", Seed: 1, Size: 0},
	{Name: "one-byte", Seed: 1, Size: 1},
	{Name: "min-minus-1", Seed: 2, Size: MinSize - 1},
	{Name: "min", Seed: 3, Size: MinSize},
	{Name: "min-plus-1", Seed: 4, Size: MinSize + 1},
	{Name: "3MiB", Seed: 5, Size: 3 << 20},
	{Name: "20MiB", Seed: 6, Size: 20 << 20},
	{Name: "20MiB-structured", Seed: 0, Size: 20 << 20},
}

func computeGolden(c goldenCase) goldenCase {
	chunks := Split(GoldenInput(c.Seed, c.Size))
	c.Chunks = []goldenChunk{}
	for _, ch := range chunks {
		c.Chunks = append(c.Chunks, goldenChunk{ch.Offset, ch.Length, ch.Hash.String()})
	}
	c.ContentHash = ContentHash(chunks).String()
	return c
}

// The WASM build runs the same file; any boundary change must be deliberate.
func TestGolden(t *testing.T) {
	var got []goldenCase
	for _, c := range goldenInputs {
		got = append(got, computeGolden(c))
	}
	if *update {
		b, err := json.MarshalIndent(got, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile("testdata/golden.json", append(b, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile("testdata/golden.json")
	if err != nil {
		t.Fatal(err)
	}
	var want []goldenCase
	if err := json.Unmarshal(b, &want); err != nil {
		t.Fatal(err)
	}
	if len(want) != len(got) {
		t.Fatalf("golden.json has %d cases, want %d", len(want), len(got))
	}
	for i := range want {
		w, g := want[i], got[i]
		if w.Name != g.Name || w.ContentHash != g.ContentHash || !slices.Equal(w.Chunks, g.Chunks) {
			t.Errorf("case %s: chunks differ from golden.json (%d vs %d chunks)", w.Name, len(g.Chunks), len(w.Chunks))
		}
	}
	// Sanity: the structured case must actually exercise MaxSize cuts.
	var sawMax bool
	for _, c := range got[len(got)-1].Chunks {
		sawMax = sawMax || c.Length == MaxSize
	}
	if !sawMax {
		t.Error("structured golden case has no MaxSize chunk")
	}
}

func checkChunks(t *testing.T, data []byte, chunks []Chunk) {
	t.Helper()
	var off int64
	var joined []byte
	for i, c := range chunks {
		if c.Offset != off {
			t.Fatalf("chunk %d offset %d, want %d", i, c.Offset, off)
		}
		if c.Length > MaxSize || c.Length <= 0 || (c.Length < MinSize && i != len(chunks)-1) {
			t.Fatalf("chunk %d has length %d", i, c.Length)
		}
		joined = append(joined, data[off:off+int64(c.Length)]...)
		off += int64(c.Length)
	}
	if !bytes.Equal(joined, data) {
		t.Fatal("reassembled chunks differ from the input")
	}
}

func TestSplitDeterministicAndReassembles(t *testing.T) {
	data := GoldenInput(11, 9<<20)
	a, b := Split(data), Split(slices.Clone(data))
	if !slices.Equal(a, b) {
		t.Fatal("same input gave different chunks")
	}
	checkChunks(t, data, a)
	if len(a) < 3 {
		t.Fatalf("expected several chunks, got %d", len(a))
	}
}

func TestReassemblyProperty(t *testing.T) {
	prop := func(seed uint64, size uint32) bool {
		data := GoldenInput(seed|1, int(size%(6<<20)))
		var buf []byte
		for _, c := range Split(data) {
			buf = append(buf, data[c.Offset:c.Offset+int64(c.Length)]...)
		}
		return bytes.Equal(buf, data)
	}
	if err := quick.Check(prop, &quick.Config{MaxCount: 10}); err != nil {
		t.Fatal(err)
	}
}

// shortReader returns between 1 and max bytes per Read.
type shortReader struct {
	r   io.Reader
	rng *rand.Rand
	max int
}

func (s *shortReader) Read(p []byte) (int, error) {
	n := 1 + s.rng.IntN(s.max)
	if n < len(p) {
		p = p[:n]
	}
	return s.r.Read(p)
}

func streamChunks(t testing.TB, data []byte, maxRead int) []Chunk {
	c := New(&shortReader{r: bytes.NewReader(data), rng: rand.New(rand.NewPCG(1, 2)), max: maxRead}) //nolint:gosec // seeded on purpose: test runs must be reproducible
	var out []Chunk
	for {
		ch, b, err := c.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(b, data[ch.Offset:ch.Offset+int64(ch.Length)]) {
			t.Fatalf("chunk bytes at %d differ from input", ch.Offset)
		}
		out = append(out, ch)
	}
}

func TestStreamingMatchesSplit(t *testing.T) {
	for _, c := range goldenInputs {
		data := GoldenInput(c.Seed, c.Size)
		reads := []int{64 << 10}
		if c.Size <= 3<<20 {
			reads = []int{7, 64 << 10, MaxSize + 1}
		}
		for _, maxRead := range reads {
			if got, want := streamChunks(t, data, maxRead), Split(data); !slices.Equal(got, want) {
				t.Fatalf("%s/read%d: streaming gave %d chunks, Split %d", c.Name, maxRead, len(got), len(want))
			}
		}
	}
}

func TestStreamingReadError(t *testing.T) {
	boom := errors.New("boom")
	c := New(io.MultiReader(bytes.NewReader(make([]byte, 10)), errReader{boom}))
	if _, _, err := c.Next(); !errors.Is(err, boom) {
		t.Fatalf("got %v, want the reader's error", err)
	}
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

// cutEnds returns chunk boundaries without hashing (fast enough for 100 MiB under -race).
func cutEnds(data []byte) [][2]int {
	var out [][2]int
	for off := 0; off < len(data); {
		n := Cut(data[off:])
		out = append(out, [2]int{off, off + n})
		off += n
	}
	return out
}

// changedChunks counts chunks of edited that are not chunks of orig, where edited
// is orig with orig[pos:pos+oldLen] replaced by newLen bytes.
func changedChunks(orig, edited [][2]int, pos, oldLen, newLen int) int {
	have := make(map[[2]int]bool, len(orig))
	for _, c := range orig {
		have[c] = true
	}
	shift := oldLen - newLen
	changed := 0
	for _, c := range edited {
		switch {
		case c[1] <= pos && have[c]:
		case c[0] >= pos+newLen && have[[2]int{c[0] + shift, c[1] + shift}]:
		default:
			changed++
		}
	}
	return changed
}

func edit(data []byte, pos, oldLen int, insert []byte) []byte {
	return slices.Concat(data[:pos], insert, data[pos+oldLen:])
}

// recut re-cuts only the region an edit can affect: chunks ending before
// pos-MaxSize never see the edit, and once a new chunk starts on an old boundary
// past the edit, every later chunk is the old one shifted. It returns the new
// chunks in between, which are the only candidates for "changed".
func recut(orig [][2]int, edited []byte, pos, oldLen, newLen int) [][2]int {
	starts := make(map[int]bool, len(orig))
	k := -1
	for i, c := range orig {
		starts[c[0]] = true
		if k < 0 && c[0]+MaxSize > pos {
			k = i
		}
	}
	shift := oldLen - newLen
	var out [][2]int
	for off := orig[k][0]; off < len(edited); {
		if off >= pos+newLen && starts[off+shift] {
			break
		}
		n := Cut(edited[off:])
		out = append(out, [2]int{off, off + n})
		off += n
	}
	return out
}

// Spec: inserting bytes in the middle of a 100 MiB file changes at most 3 chunks.
func TestEditChangesFewChunks(t *testing.T) {
	size := 100 << 20
	data := GoldenInput(42, size)
	orig := cutEnds(data)
	rng := rand.New(rand.NewPCG(3, 4)) //nolint:gosec // seeded on purpose: test runs must be reproducible
	edits := []struct{ oldLen, newLen int }{
		{0, 1}, {0, 100}, {0, 64 << 10}, {0, 3 << 20}, // inserts
		{1, 0}, {1000, 0}, // deletes
		{50, 50}, // overwrite
	}
	for _, e := range edits {
		for range 2 {
			pos := size/4 + rng.IntN(size/2) // "in the middle"
			insert := GoldenInput(rng.Uint64()|1, e.newLen)
			n := changedChunks(orig, recut(orig, edit(data, pos, e.oldLen, insert), pos, e.oldLen, e.newLen), pos, e.oldLen, e.newLen)
			// A 3 MiB insert legitimately needs more chunks just to hold the new bytes.
			limit := 3 + e.newLen/AvgSize
			if n > limit {
				t.Errorf("edit -%d+%d at %d changed %d chunks, want <= %d", e.oldLen, e.newLen, pos, n, limit)
			}
		}
	}
}

func FuzzChunker(f *testing.F) {
	f.Add(uint64(1), uint32(MinSize+1), uint32(0), []byte("x"), uint16(4096))
	f.Add(uint64(0), uint32(9<<20), uint32(5<<20), []byte{}, uint16(1))
	f.Add(uint64(7), uint32(3<<20), uint32(1<<20), bytes.Repeat([]byte{0}, 300), uint16(65535))
	f.Fuzz(func(t *testing.T, seed uint64, size, pos uint32, insert []byte, maxRead uint16) {
		data := GoldenInput(seed%8, int(size%(9<<20)))
		chunks := Split(data)
		checkChunks(t, data, chunks)
		if got := streamChunks(t, data, int(maxRead)+1); !slices.Equal(got, chunks) {
			t.Fatal("streaming differs from Split")
		}
		if len(data) == 0 {
			return
		}
		p := int(pos) % len(data)
		edited := edit(data, p, 0, insert)
		checkChunks(t, edited, Split(edited))
		orig := cutEnds(data)
		n := changedChunks(orig, cutEnds(edited), p, 0, len(insert))
		if fast := changedChunks(orig, recut(orig, edited, p, 0, len(insert)), p, 0, len(insert)); fast != n {
			t.Fatalf("recut counted %d changed chunks, full re-cut %d", fast, n)
		}
		// Random content resyncs within a few chunks; structured seed 0 (zero runs) may not.
		if seed%8 != 0 && len(insert) <= 1024 && n > 3 {
			t.Fatalf("insert of %d bytes at %d changed %d chunks", len(insert), p, n)
		}
	})
}

func BenchmarkChunkAndHash(b *testing.B) {
	data := GoldenInput(9, 64<<20)
	b.SetBytes(int64(len(data)))
	for b.Loop() {
		Split(data)
	}
}

func BenchmarkCut(b *testing.B) {
	data := GoldenInput(9, 64<<20)
	b.SetBytes(int64(len(data)))
	for b.Loop() {
		cutEnds(data)
	}
}
