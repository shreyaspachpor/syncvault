package hashing

import "testing"

func TestSumKnownVector(t *testing.T) {
	// BLAKE3 of the empty input, from the reference test vectors.
	const want = "af1349b9f5f9a1a6a0404dea36dcc9499bcb25c9adc112b7cc9a93cae41f3262"
	if got := Sum(nil).String(); got != want {
		t.Fatalf("Sum(nil) = %s, want %s", got, want)
	}
}

func TestKeyedDiffersFromPlainAndIsDeterministic(t *testing.T) {
	key := [32]byte{1, 2, 3}
	data := []byte("chunk")
	if Keyed(&key, data) == Sum(data) {
		t.Fatal("keyed hash equals plain hash")
	}
	first, second := Keyed(&key, data), Keyed(&key, data)
	if first != second {
		t.Fatal("keyed hash not deterministic")
	}
	other := [32]byte{9}
	if Keyed(&key, data) == Keyed(&other, data) {
		t.Fatal("different keys gave the same hash")
	}
}

func TestParseRoundTripAndRejects(t *testing.T) {
	h := Sum([]byte("x"))
	got, err := Parse(h.String())
	if err != nil || got != h {
		t.Fatalf("round trip: %v %v", got, err)
	}
	for _, bad := range []string{"", "zz", h.String()[:63], "AF1349B9F5F9A1A6A0404DEA36DCC9499BCB25C9ADC112B7CC9A93CAE41F3262"} {
		if _, err := Parse(bad); err == nil {
			t.Errorf("Parse(%q) succeeded", bad)
		}
	}
}
