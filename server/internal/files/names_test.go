package files

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"connectrpc.com/connect"
)

func TestCleanName(t *testing.T) {
	for _, tc := range []struct {
		in, want string
		ok       bool
	}{
		{"report.pdf", "report.pdf", true},
		{"Café", "Café", true}, // NFD in, NFC out
		{" spaced ", " spaced ", true},
		{strings.Repeat("a", 255), strings.Repeat("a", 255), true},
		{strings.Repeat("a", 256), "", false},
		{strings.Repeat("é", 128), "", false}, // 256 bytes
		{"", "", false}, {".", "", false}, {"..", "", false}, {"...", "...", true},
		{"a/b", "", false}, {"a\x00b", "", false}, {"bad\xffutf8", "", false},
	} {
		got, err := CleanName(tc.in)
		if (err == nil) != tc.ok || got != tc.want {
			t.Errorf("CleanName(%q) = %q, %v", tc.in, got, err)
		}
		if err != nil && connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Errorf("CleanName(%q) code %v", tc.in, connect.CodeOf(err))
		}
	}
}

func TestConflictName(t *testing.T) {
	at := time.Date(2026, 12, 7, 1, 30, 0, 0, time.FixedZone("IST", 5*3600+1800)) // rendered in UTC
	for _, tc := range []struct {
		name, device string
		n            int
		want         string
	}{
		{"report.pdf", "Asha's laptop", 1, "report (conflicted copy from Asha's laptop 2026-12-06 2000).pdf"},
		{"archive.tar.gz", "pc", 1, "archive.tar (conflicted copy from pc 2026-12-06 2000).gz"},
		{".bashrc", "pc", 1, ".bashrc (conflicted copy from pc 2026-12-06 2000)"},
		{"Makefile", "pc", 3, "Makefile (conflicted copy from pc 2026-12-06 2000 3)"},
		{"a.txt", "dev/1", 1, "a (conflicted copy from dev-1 2026-12-06 2000).txt"},
	} {
		if got := ConflictName(tc.name, tc.device, at, tc.n); got != tc.want {
			t.Errorf("ConflictName(%q) = %q, want %q", tc.name, got, tc.want)
		}
	}
	long := ConflictName(strings.Repeat("é", 127)+".txt", "pc", at, 1)
	if len(long) > MaxNameBytes || !utf8.ValidString(long) || !strings.HasSuffix(long, ").txt") {
		t.Errorf("long name: %d bytes, %q", len(long), long)
	}
	if _, err := CleanName(long); err != nil {
		t.Errorf("long conflict name is invalid: %v", err)
	}
	if got, want := RestoredName("notes.md", at, 2), "notes (restored 2026-12-06 2000 2).md"; got != want {
		t.Errorf("RestoredName = %q, want %q", got, want)
	}
}
