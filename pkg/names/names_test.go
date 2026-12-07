package names

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestConflict(t *testing.T) {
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
		{"a.txt", `dev\1`, 1, "a (conflicted copy from dev-1 2026-12-06 2000).txt"},
	} {
		got := Conflict(tc.name, tc.device, at, tc.n)
		if got != tc.want {
			t.Errorf("Conflict(%q) = %q, want %q", tc.name, got, tc.want)
		}
		if !IsConflict(got) {
			t.Errorf("IsConflict(%q) = false", got)
		}
	}
	long := Conflict(strings.Repeat("é", 127)+".txt", "pc", at, 1)
	if len(long) > MaxBytes || !utf8.ValidString(long) || !strings.HasSuffix(long, ").txt") {
		t.Errorf("long name: %d bytes, %q", len(long), long)
	}
	if got, want := Restored("notes.md", at, 2), "notes (restored 2026-12-06 2000 2).md"; got != want {
		t.Errorf("Restored = %q, want %q", got, want)
	}
}
