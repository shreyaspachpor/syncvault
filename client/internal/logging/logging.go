// Package logging writes the client's JSON logs to a size-rotated file.
package logging

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
)

// MaxBytes is the spec's rotation size; Backups older files are kept.
const (
	MaxBytes = 10 << 20
	Backups  = 3
)

// Rotator is an io.Writer that starts a new file once the current one would exceed Max bytes,
// keeping Keep rotated copies as name.1 (newest) … name.Keep.
type Rotator struct {
	Path string
	Max  int64
	Keep int

	mu   sync.Mutex
	f    *os.File
	size int64
}

func (r *Rotator) Write(p []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		if err := r.open(); err != nil {
			return 0, err
		}
	}
	if r.size > 0 && r.size+int64(len(p)) > r.Max {
		if err := r.rotate(); err != nil {
			return 0, err
		}
	}
	n, err := r.f.Write(p)
	r.size += int64(n)
	return n, err
}

// Close closes the current file.
func (r *Rotator) Close() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.f == nil {
		return nil
	}
	err := r.f.Close()
	r.f = nil
	return err
}

func (r *Rotator) open() error {
	if err := os.MkdirAll(filepath.Dir(r.Path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(r.Path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	st, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return err
	}
	r.f, r.size = f, st.Size()
	return nil
}

func (r *Rotator) rotate() error {
	if err := r.f.Close(); err != nil {
		return err
	}
	r.f = nil
	_ = os.Remove(fmt.Sprintf("%s.%d", r.Path, r.Keep))
	for i := r.Keep - 1; i >= 1; i-- {
		_ = os.Rename(fmt.Sprintf("%s.%d", r.Path, i), fmt.Sprintf("%s.%d", r.Path, i+1))
	}
	if r.Keep > 0 {
		if err := os.Rename(r.Path, r.Path+".1"); err != nil {
			return err
		}
	} else if err := os.Remove(r.Path); err != nil {
		return err
	}
	return r.open()
}

// New returns a JSON logger writing to dir/syncvault.log, rotated at MaxBytes. Close the Rotator on exit.
func New(dir string, level slog.Level) (*slog.Logger, *Rotator) {
	r := &Rotator{Path: filepath.Join(dir, "syncvault.log"), Max: MaxBytes, Keep: Backups}
	return slog.New(slog.NewJSONHandler(r, &slog.HandlerOptions{Level: level})), r
}
