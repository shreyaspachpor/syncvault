package files

import (
	"strings"
	"testing"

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
