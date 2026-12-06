//go:build tinygo

// Command zstd exposes pkg/compress to browsers as a TinyGo WebAssembly module
// (wasm-unknown: no imports), so web uploads and downloads use the same zstd
// rules as the Go clients. Kept separate from the chunker module so pages that
// never touch zstd don't download it. Pointers and sizes are uint32.
//
// Build: make wasm (see TINYGO_FLAGS in the Makefile).
package main

import (
	"unsafe"

	"github.com/shreyaspachpor/syncvault/pkg/compress"
)

func main() {}

func bytesAt(ptr, n uint32) []byte {
	return unsafe.Slice((*byte)(unsafe.Pointer(uintptr(ptr))), n)
}

var in, out []byte

func ptrOf(b []byte) uint32 { return uint32(uintptr(unsafe.Pointer(unsafe.SliceData(b)))) }

// alloc returns an input buffer of at least size bytes. It invalidates the previous one.
//
//go:wasmexport alloc
func alloc(size uint32) uint32 {
	if uint32(len(in)) < size {
		in = make([]byte, size)
	}
	return ptrOf(in)
}

// out_ptr returns where the last encode/decode result starts.
//
//go:wasmexport out_ptr
func outPtr() uint32 { return ptrOf(out) }

// encode compresses the n bytes at ptr. It returns the zstd length when that saves
// at least 5% (result at out_ptr), or 0 when the chunk should be stored raw.
//
//go:wasmexport encode
func encode(ptr, n uint32) uint32 {
	z, enc := compress.Encode(bytesAt(ptr, n))
	if enc != compress.Zstd {
		return 0
	}
	out = z
	return uint32(len(z))
}

// decode decompresses the n zstd bytes at ptr into out_ptr and returns the length,
// or 0xFFFFFFFF if the data is corrupt or would exceed chunker.MaxSize.
//
//go:wasmexport decode
func decode(ptr, n uint32) uint32 {
	d, err := compress.Decode(bytesAt(ptr, n), compress.Zstd)
	if err != nil {
		return 0xFFFFFFFF
	}
	out = d
	return uint32(len(d))
}
