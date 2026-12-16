package gc

import "testing"

func TestParseKey(t *testing.T) {
	const ns = "0198a1b2-c3d4-7e5f-8a9b-0c1d2e3f4a5b"
	for key, want := range map[string]bool{
		ns + "/ab/abcdef":    true,
		ns + "/ab/cdef":      false, // prefix does not match the hash
		ns + "/ab":           false,
		"readme.txt":         false,
		"nope/ab/abcdef":     false, // not a namespace id
		ns + "/ab/abcdef/xx": false,
	} {
		if _, _, ok := parseKey(key); ok != want {
			t.Errorf("parseKey(%q) = %v, want %v", key, ok, want)
		}
	}
}
