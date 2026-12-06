package compress

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"testing"

	"github.com/shreyaspachpor/syncvault/pkg/chunker"
	"github.com/shreyaspachpor/syncvault/pkg/hashing"
)

var update = flag.Bool("update", false, "rewrite testdata/vectors.json")

// vector pins Encode's output for an input that Node can regenerate through the
// chunker WASM (golden_input). web/src/chunker/zstd.test.mjs checks the TinyGo
// zstd module produces the same bytes (so Go decodes web output) and decodes them.
type vector struct {
	Name string `json:"name"`
	// Input: GoldenInput(seed, size) with every byte ANDed with mask; or, when text
	// is set, text repeated to size bytes.
	Text     string `json:"text,omitempty"`
	Seed     uint64 `json:"seed"`
	Size     int    `json:"size"`
	Mask     byte   `json:"mask"`
	Encoding string `json:"encoding"`
	// Stored size and BLAKE3 of the stored bytes (keeps megabytes of zstd out of git).
	StoredSize int    `json:"stored_size"`
	StoredHash string `json:"stored_hash"`
}

func (v vector) input() []byte {
	if v.Text != "" {
		return bytes.Repeat([]byte(v.Text), v.Size/len(v.Text)+1)[:v.Size]
	}
	in := chunker.GoldenInput(v.Seed, v.Size)
	for i := range in {
		in[i] &= v.Mask
	}
	return in
}

func TestVectors(t *testing.T) {
	cases := []vector{
		{Name: "text", Text: "syncvault ", Size: 1_000_000},
		{Name: "random", Seed: 1, Size: 1 << 20, Mask: 0xFF},
		{Name: "low-entropy", Seed: 2, Size: 256 << 10, Mask: 0x0F},
		{Name: "max-size", Seed: 3, Size: chunker.MaxSize, Mask: 0x07},
		{Name: "empty", Seed: 4, Size: 0, Mask: 0xFF},
	}
	for i := range cases {
		out, enc := Encode(cases[i].input())
		cases[i].Encoding, cases[i].StoredSize, cases[i].StoredHash = enc, len(out), hashing.Sum(out).String()
	}
	const path = "testdata/vectors.json"
	if *update {
		b, _ := json.MarshalIndent(cases, "", "  ")
		if err := os.MkdirAll("testdata", 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(b, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var want []vector
	if err := json.Unmarshal(b, &want); err != nil {
		t.Fatal(err)
	}
	if len(want) != len(cases) {
		t.Fatalf("%d vectors in %s, want %d (rerun with -update)", len(want), path, len(cases))
	}
	for i, w := range want {
		if w != cases[i] {
			t.Errorf("vector %s: got %+v, want %+v (rerun with -update if the encoder changed on purpose)", w.Name, cases[i], w)
		}
	}
	if want[0].Encoding != Zstd || want[1].Encoding != Raw || want[3].Encoding != Zstd {
		t.Fatalf("vectors don't cover both encodings: %+v", want)
	}
}
