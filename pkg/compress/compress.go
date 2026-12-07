// Package compress stores chunks zstd-compressed when that saves at least 5%
// (spec: "Object storage layout"). The encoding name goes into the object's
// x-amz-meta-enc header and the upload/download RPCs.
package compress

import (
	"errors"
	"fmt"

	"github.com/klauspost/compress/zstd"

	"github.com/shreyaspachpor/syncvault/pkg/chunker"
)

// Encodings of a stored chunk.
const (
	Raw  = "raw"
	Zstd = "zstd"
)

// ErrTooLarge means a chunk is, or would decompress to, more than chunker.MaxSize bytes.
var ErrTooLarge = errors.New("compress: chunk larger than chunker.MaxSize")

// EncodeAll/DecodeAll are safe for concurrent use, so one of each is shared.
var (
	encoder, _ = zstd.NewWriter(nil, zstd.WithEncoderConcurrency(1))
	// WithDecoderMaxMemory bounds DecodeAll's output, so a small bomb cannot expand past MaxSize.
	decoder, _ = zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(chunker.MaxSize))
)

// The encoder sets up its internal pool on first use; do that now, outside any testing/synctest bubble,
// so the simulator's bubbles can share it.
func init() { encoder.EncodeAll(nil, nil) }

// Encode returns the bytes to store for chunk and their encoding: zstd when it is
// at least 5% smaller, otherwise chunk itself, unchanged, as raw.
func Encode(chunk []byte) (out []byte, enc string) {
	z := encoder.EncodeAll(chunk, nil)
	if len(z)*100 <= len(chunk)*95 {
		return z, Zstd
	}
	return chunk, Raw
}

// Decode reverses Encode. It rejects unknown encodings, corrupt data and
// anything longer than chunker.MaxSize once decoded.
func Decode(data []byte, enc string) ([]byte, error) {
	switch enc {
	case Raw:
		if len(data) > chunker.MaxSize {
			return nil, ErrTooLarge
		}
		return data, nil
	case Zstd:
		out, err := decoder.DecodeAll(data, nil)
		if err != nil {
			if errors.Is(err, zstd.ErrDecoderSizeExceeded) || errors.Is(err, zstd.ErrWindowSizeExceeded) {
				return nil, ErrTooLarge
			}
			return nil, fmt.Errorf("compress: %w", err)
		}
		if len(out) > chunker.MaxSize {
			return nil, ErrTooLarge
		}
		return out, nil
	default:
		return nil, fmt.Errorf("compress: unknown encoding %q", enc)
	}
}
