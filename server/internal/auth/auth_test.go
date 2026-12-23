package auth

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	v1 "github.com/shreyaspachpor/syncvault/pkg/proto/gen/syncvault/v1"
)

func TestPasswordHashVerify(t *testing.T) {
	h, err := HashPassword("correct horse battery")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$v=19$m=19456,t=2,p=1$") {
		t.Fatalf("unexpected PHC string %q", h)
	}
	if !VerifyPassword(h, "correct horse battery") {
		t.Fatal("right password rejected")
	}
	if VerifyPassword(h, "correct horse batterY") {
		t.Fatal("wrong password accepted")
	}
	h2, _ := HashPassword("correct horse battery")
	if h == h2 {
		t.Fatal("salt not random")
	}
	for _, bad := range []string{"", "$argon2i$v=19$m=1,t=1,p=1$AA$AA", "$argon2id$v=19$garbage$AA$AA", h[:len(h)-4] + "!!!!"} {
		if VerifyPassword(bad, "x") {
			t.Fatalf("malformed hash %q accepted", bad)
		}
	}
}

const uid, did = "0193b6a0-0000-7000-8000-000000000001", "0193b6a0-0000-7000-8000-000000000002"

func TestAccessTokenRoundTrip(t *testing.T) {
	tk := NewTokens([]byte(strings.Repeat("s", 32)))
	s, exp, err := tk.Access(uid, did)
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Until(exp); d < 14*time.Minute || d > 15*time.Minute {
		t.Fatalf("expiry %v, want 15 min", d)
	}
	u, d, _, err := tk.Verify(s)
	if err != nil || u != uid || d != did {
		t.Fatalf("got %q %q %v", u, d, err)
	}
	// The device claim is named "did" (ADR 0004).
	payload, _ := base64.RawURLEncoding.DecodeString(strings.Split(s, ".")[1])
	if !strings.Contains(string(payload), `"did":"`+did+`"`) {
		t.Fatalf("payload %s lacks did claim", payload)
	}
}

func TestAccessTokenRejected(t *testing.T) {
	secret := []byte(strings.Repeat("s", 32))
	tk := NewTokens(secret)
	good, _, _ := tk.Access(uid, did)

	parts := strings.Split(good, ".")
	tampered := parts[0] + "." + base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"someone-else","did":"x","exp":9999999999}`)) + "." + parts[2]

	none, _ := jwt.NewWithClaims(jwt.SigningMethodNone, claims{
		RegisteredClaims: jwt.RegisteredClaims{Subject: uid, ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour))}, DeviceID: did,
	}).SignedString(jwt.UnsafeAllowNoneSignatureType)

	other, _, _ := NewTokens([]byte(strings.Repeat("o", 32))).Access(uid, did)

	past := NewTokens(secret)
	past.now = func() time.Time { return time.Now().Add(-16 * time.Minute) }
	expired, _, _ := past.Access(uid, did)

	noExp, _ := jwt.NewWithClaims(jwt.SigningMethodHS256, claims{RegisteredClaims: jwt.RegisteredClaims{Subject: uid}, DeviceID: did}).SignedString(secret)

	for name, tok := range map[string]string{"tampered": tampered, "alg none": none, "other secret": other, "expired": expired, "no exp": noExp, "garbage": "a.b.c"} {
		if _, _, _, err := tk.Verify(tok); err == nil {
			t.Errorf("%s token accepted", name)
		}
	}
}

func TestValidation(t *testing.T) {
	for in, ok := range map[string]bool{
		"a@example.com": true, "  A@Example.com ": true, "no-at": false, "Bob <b@example.com>": false,
		strings.Repeat("a", 250) + "@x.io": false, "": false,
	} {
		if _, err := normalizeEmail(in); (err == nil) != ok {
			t.Errorf("email %q: ok=%v, err=%v", in, ok, err)
		}
	}
	for in, ok := range map[string]bool{"12345678": true, "1234567": false, strings.Repeat("p", 128): true, strings.Repeat("p", 129): false} {
		if err := validPassword(in); (err == nil) != ok {
			t.Errorf("password len %d: ok=%v", len(in), ok)
		}
	}
	for in, ok := range map[string]bool{"Asha": true, "  ": false, strings.Repeat("é", 100): true, strings.Repeat("é", 101): false, "bad\x00name": false, "\xff": false} {
		if _, err := CleanName(in, "name"); (err == nil) != ok {
			t.Errorf("name %q: ok=%v, err=%v", in, ok, err)
		}
	}
	devs := []struct {
		d  *v1.DeviceInfo
		ok bool
	}{
		{&v1.DeviceInfo{Name: "Laptop", Platform: "linux"}, true},
		{&v1.DeviceInfo{Name: "Laptop", Platform: "beos"}, false},
		{&v1.DeviceInfo{Name: "", Platform: "web"}, false},
		{&v1.DeviceInfo{Name: "Phone", Platform: "ios", ClientVersion: strings.Repeat("1", 51)}, false},
		{nil, false},
	}
	for _, c := range devs {
		if _, err := ValidateDevice(c.d); (err == nil) != c.ok {
			t.Errorf("device %v: ok=%v, err=%v", c.d, c.ok, err)
		}
	}
}
