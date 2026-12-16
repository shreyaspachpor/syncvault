//go:build tinygo

// Command wasm exposes pkg/chunker to browsers as a TinyGo WebAssembly module
// (wasm-unknown: no imports). The host must call _initialize once, then works on
// buffers in linear memory obtained from alloc. Pointers and sizes are uint32.
//
// Build: make wasm (see TINYGO_FLAGS in the Makefile).
package main

import (
	"unsafe"

	"github.com/shreyaspachpor/syncvault/pkg/chunker"
	"github.com/shreyaspachpor/syncvault/pkg/hashing"
)

func main() {}

func bytesAt(ptr, n uint32) []byte {
	return unsafe.Slice((*byte)(unsafe.Pointer(uintptr(ptr))), n)
}

// buf is reused across alloc calls so streaming a file allocates one window, not one per chunk.
var buf []byte

// alloc returns a buffer of at least size bytes. It invalidates the previous one.
//
//go:wasmexport alloc
func alloc(size uint32) uint32 {
	if uint32(len(buf)) < size {
		buf = make([]byte, size)
	}
	return uint32(uintptr(unsafe.Pointer(unsafe.SliceData(buf))))
}

//go:wasmexport min_size
func minSize() uint32 { return chunker.MinSize }

//go:wasmexport max_size
func maxSize() uint32 { return chunker.MaxSize }

// cut returns the length of the first chunk of the n bytes at ptr (see chunker.Cut).
//
//go:wasmexport cut
func cut(ptr, n uint32) uint32 { return uint32(chunker.Cut(bytesAt(ptr, n))) }

// hash writes the 32-byte BLAKE3 hash of the n bytes at ptr to out.
//
//go:wasmexport hash
func hash(ptr, n, out uint32) {
	h := hashing.Sum(bytesAt(ptr, n))
	copy(bytesAt(out, hashing.Size), h[:])
}

// hash_keyed writes the 32-byte BLAKE3 hash of the n bytes at ptr, keyed with the 32 bytes at key, to out. Vault
// chunk IDs and chunk nonces use it (ADR 0010).
//
//go:wasmexport hash_keyed
func hashKeyed(key, ptr, n, out uint32) {
	k := [hashing.Size]byte(bytesAt(key, hashing.Size))
	h := hashing.Keyed(&k, bytesAt(ptr, n))
	copy(bytesAt(out, hashing.Size), h[:])
}

// content_hash writes chunker.ContentHash of count raw 32-byte chunk hashes at ptr to out.
//
//go:wasmexport content_hash
func contentHash(ptr, count, out uint32) {
	raw := bytesAt(ptr, count*hashing.Size)
	chunks := make([]chunker.Chunk, count)
	for i := range chunks {
		copy(chunks[i].Hash[:], raw[i*hashing.Size:])
	}
	h := chunker.ContentHash(chunks)
	copy(bytesAt(out, hashing.Size), h[:])
}

// golden_input writes chunker.GoldenInput(seed, size) to out; for tests only.
//
//go:wasmexport golden_input
func goldenInput(seedLo, seedHi, size, out uint32) {
	copy(bytesAt(out, size), chunker.GoldenInput(uint64(seedHi)<<32|uint64(seedLo), int(size)))
}
