package apppolicy

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"
)

// testNow is a fixed clock for the signing tests.
var testNow = time.Date(2026, 10, 21, 12, 0, 0, 0, time.UTC)

// The brief's fixture account is "ab12", which release.ValidAccount refuses
// (sqids are 3-16 lower-case letters), so every test uses "abc".
func p1(now time.Time) Policy {
	return Policy{V: 1, Account: "abc", App: "shop", Revision: 1, SignedAt: now, EgressAllow: []string{"10.0.5.20"}}
}

func newKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

func mustSign(t *testing.T, priv ed25519.PrivateKey, p Policy) []byte {
	t.Helper()
	wire, err := Sign(priv, p)
	if err != nil {
		t.Fatal(err)
	}
	return wire
}

// wireWith builds a wire object whose sig is priv's signature over msg(b64),
// so a test can sign the payload in a form Sign never uses.
func wireWith(t *testing.T, priv ed25519.PrivateKey, p Policy, msg func(b64 string) string) []byte {
	t.Helper()
	payload, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.StdEncoding.EncodeToString(payload)
	wire, err := json.Marshal(signedWrapper{Payload: b64,
		Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(msg(b64))))})
	if err != nil {
		t.Fatal(err)
	}
	return wire
}

func samePolicy(t *testing.T, got, want Policy) {
	t.Helper()
	if !got.SignedAt.Equal(want.SignedAt) {
		t.Fatalf("SignedAt %v, want %v", got.SignedAt, want.SignedAt)
	}
	got.SignedAt, want.SignedAt = time.Time{}, time.Time{}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("policy %+v, want %+v", got, want)
	}
}

func TestSignVerifyRoundTrip(t *testing.T) {
	pub, priv := newKey(t)
	p := p1(testNow)
	wire := mustSign(t, priv, p)

	got, err := Verify(pub, wire, testNow)
	if err != nil {
		t.Fatal(err)
	}
	samePolicy(t, got, p)

	var w map[string]string
	if err := json.Unmarshal(wire, &w); err != nil {
		t.Fatal(err)
	}
	if len(w) != 2 || w["payload"] == "" || w["sig"] == "" {
		t.Fatalf("wire fields %v, want payload and sig", w)
	}
	payload, err := base64.StdEncoding.DecodeString(w["payload"])
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(payload, &fields); err != nil {
		t.Fatal(err)
	}
	if fields["revision"] != float64(1) {
		t.Fatalf("payload revision %v, want 1", fields["revision"])
	}
	if _, ok := fields["signed_at"]; !ok {
		t.Fatalf("payload %s carries no signed_at", payload)
	}

	rev, err := VerifyRevision(pub, wire)
	if err != nil || rev != 1 {
		t.Fatalf("VerifyRevision = %d, %v; want 1", rev, err)
	}
}

func TestVerifyRefuses(t *testing.T) {
	pub, priv := newKey(t)
	p := p1(testNow)
	wire := mustSign(t, priv, p)

	otherPub, _ := newKey(t)
	if _, err := Verify(otherPub, wire, testNow); !errors.Is(err, ErrUnverifiable) {
		t.Fatalf("another key: %v, want ErrUnverifiable", err)
	}

	// The payload changed under the old signature.
	var w signedWrapper
	if err := json.Unmarshal(wire, &w); err != nil {
		t.Fatal(err)
	}
	tampered := p
	tampered.EgressAllow = []string{"10.0.5.21"}
	payload, _ := json.Marshal(tampered)
	w.Payload = base64.StdEncoding.EncodeToString(payload)
	tamperedWire, _ := json.Marshal(w)
	if _, err := Verify(pub, tamperedWire, testNow); !errors.Is(err, ErrUnverifiable) {
		t.Fatalf("tampered payload: %v, want ErrUnverifiable", err)
	}

	// Signed under door-keys' domain, and over the bare payload as the
	// release key signs pointers: the same key, another record.
	doorKeyWire := wireWith(t, priv, p, func(b64 string) string { return "carlos door-keys v1\n" + b64 })
	if _, err := Verify(pub, doorKeyWire, testNow); !errors.Is(err, ErrUnverifiable) {
		t.Fatalf("door-key domain: %v, want ErrUnverifiable", err)
	}
	bareWire := wireWith(t, priv, p, func(b64 string) string { return b64 })
	if _, err := Verify(pub, bareWire, testNow); !errors.Is(err, ErrUnverifiable) {
		t.Fatalf("bare payload signature: %v, want ErrUnverifiable", err)
	}

	for _, raw := range []string{
		`{"v":1,"account":"abc","app":"shop","egress_allow":["10.0.5.20"]}`,
		`{`,
	} {
		if _, err := Verify(pub, []byte(raw), testNow); !errors.Is(err, ErrUnverifiable) {
			t.Fatalf("Verify(%s): %v, want ErrUnverifiable", raw, err)
		}
	}

	if _, err := Verify(pub, wire, testNow.Add(Lifetime)); !errors.Is(err, ErrExpired) {
		t.Fatalf("at SignedAt+Lifetime: %v, want ErrExpired", err)
	}
	if _, err := Verify(pub, wire, testNow.Add(Lifetime-time.Nanosecond)); err != nil {
		t.Fatalf("just inside Lifetime: %v", err)
	}

	future := mustSign(t, priv, p1(testNow.Add(6*time.Minute)))
	if _, err := Verify(pub, future, testNow); !errors.Is(err, ErrUnverifiable) {
		t.Fatalf("signed 6 minutes ahead: %v, want ErrUnverifiable", err)
	}
	nearFuture := mustSign(t, priv, p1(testNow.Add(4*time.Minute)))
	if _, err := Verify(pub, nearFuture, testNow); err != nil {
		t.Fatalf("signed 4 minutes ahead: %v", err)
	}
}

func TestSignRefusesAnUnsignableRecord(t *testing.T) {
	_, priv := newKey(t)
	cases := map[string]func(*Policy){
		"revision 0":      func(p *Policy) { p.Revision = 0 },
		"zero signed_at":  func(p *Policy) { p.SignedAt = time.Time{} },
		"bad account":     func(p *Policy) { p.Account = "AB!" },
		"empty app":       func(p *Policy) { p.App = "" },
		"unknown default": func(p *Policy) { p.DefaultSize = "huge" },
	}
	for name, mutate := range cases {
		p := p1(testNow)
		mutate(&p)
		if wire, err := Sign(priv, p); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: Sign = %q, %v; want ErrInvalid", name, wire, err)
		}
	}
	if wire, err := Sign(priv[:10], p1(testNow)); !errors.Is(err, ErrInvalid) {
		t.Errorf("short key: Sign = %q, %v; want ErrInvalid", wire, err)
	}
}

func TestVerifyRevisionIgnoresExpiry(t *testing.T) {
	pub, priv := newKey(t)
	p := p1(testNow.Add(-73 * time.Hour))
	p.Revision = 7
	wire := mustSign(t, priv, p)
	if _, err := Verify(pub, wire, testNow); !errors.Is(err, ErrExpired) {
		t.Fatalf("Verify: %v, want ErrExpired", err)
	}
	rev, err := VerifyRevision(pub, wire)
	if err != nil || rev != 7 {
		t.Fatalf("VerifyRevision = %d, %v; want 7", rev, err)
	}

	tampered := append([]byte(nil), wire...)
	tampered[len(tampered)/2] ^= 1
	if rev, err := VerifyRevision(pub, tampered); err == nil {
		t.Fatalf("VerifyRevision of a tampered wire = %d, want an error", rev)
	}
}

func TestVerifyKeyBindsTheRecordToItsKey(t *testing.T) {
	pub, priv := newKey(t)
	wire := mustSign(t, priv, p1(testNow))
	if _, err := VerifyKey(pub, wire, testNow, "abc", "shop"); err != nil {
		t.Fatalf("its own key: %v", err)
	}
	for _, k := range [][2]string{{"abc", "other"}, {"zzz", "shop"}} {
		if _, err := VerifyKey(pub, wire, testNow, k[0], k[1]); !errors.Is(err, ErrUnverifiable) {
			t.Fatalf("VerifyKey for %s/%s: %v, want ErrUnverifiable", k[0], k[1], err)
		}
	}

	old := mustSign(t, priv, p1(testNow.Add(-73*time.Hour)))
	if _, err := OpenKey(pub, old, "abc", "shop"); err != nil {
		t.Fatalf("OpenKey of an expired record: %v", err)
	}
	if _, err := OpenKey(pub, old, "abc", "other"); !errors.Is(err, ErrUnverifiable) {
		t.Fatalf("OpenKey for abc/other: %v, want ErrUnverifiable", err)
	}
	tampered := append([]byte(nil), old...)
	tampered[len(tampered)/2] ^= 1
	if _, err := OpenKey(pub, tampered, "abc", "shop"); !errors.Is(err, ErrUnverifiable) {
		t.Fatalf("OpenKey of a tampered wire: %v, want ErrUnverifiable", err)
	}
}

// signedRaw is a wire object whose payload is raw, correctly signed under the
// policy domain, so a test can sign what Sign would refuse to produce.
func signedRaw(t *testing.T, priv ed25519.PrivateKey, raw []byte) []byte {
	t.Helper()
	b64 := base64.StdEncoding.EncodeToString(raw)
	wire, err := json.Marshal(signedWrapper{Payload: b64,
		Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(domain+b64)))})
	if err != nil {
		t.Fatal(err)
	}
	return wire
}

// Deferred T3 minor: a record signed by the right key whose shape is invalid
// is unverifiable to every reader, so a signing bug or a key misuse can never
// hand a box a policy Validate or the signing fields refuse.
func TestVerifyRefusesACorrectlySignedInvalidRecord(t *testing.T) {
	pub, priv := newKey(t)
	many := make([]string, 9)
	for i := range many {
		many[i] = fmt.Sprintf("10.0.5.%d", 20+i)
	}
	cases := map[string]func(*Policy){
		"version 2":            func(p *Policy) { p.V = 2 },
		"unknown default size": func(p *Policy) { p.DefaultSize = "huge" },
		"unknown override size": func(p *Policy) {
			p.Sizes = map[string]SizeOverride{"shop-a.example.com": {Size: "huge", CreatedAt: testNow}}
		},
		"override without creation": func(p *Policy) { p.Sizes = map[string]SizeOverride{"shop-a.example.com": {Size: "large"}} },
		"upper-case override host": func(p *Policy) {
			p.Sizes = map[string]SizeOverride{"Shop-a.example.com": {Size: "large", CreatedAt: testNow}}
		},
		"allow out of order":   func(p *Policy) { p.EgressAllow = []string{"10.0.5.21", "10.0.5.20"} },
		"allow repeated":       func(p *Policy) { p.EgressAllow = []string{"10.0.5.20", "10.0.5.20"} },
		"allow not canonical":  func(p *Policy) { p.EgressAllow = []string{"fd00:5:0::20"} },
		"allow not an address": func(p *Policy) { p.EgressAllow = []string{"shop-a.example.com"} },
		"too many allows":      func(p *Policy) { p.EgressAllow = many },
		"revision 0":           func(p *Policy) { p.Revision = 0 },
		"no signed_at":         func(p *Policy) { p.SignedAt = time.Time{} },
		"invalid account":      func(p *Policy) { p.Account = "AB!" },
		"invalid app":          func(p *Policy) { p.App = "Shop!" },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			p := p1(testNow)
			mutate(&p)
			raw, err := json.Marshal(p)
			if err != nil {
				t.Fatal(err)
			}
			wire := signedRaw(t, priv, raw)
			if _, err := Verify(pub, wire, testNow); !errors.Is(err, ErrUnverifiable) {
				t.Errorf("Verify: %v, want ErrUnverifiable", err)
			}
			if rev, err := VerifyRevision(pub, wire); !errors.Is(err, ErrUnverifiable) {
				t.Errorf("VerifyRevision = %d, %v; want ErrUnverifiable", rev, err)
			}
			if _, err := OpenKey(pub, wire, p.Account, p.App); !errors.Is(err, ErrUnverifiable) {
				t.Errorf("OpenKey: %v, want ErrUnverifiable", err)
			}
		})
	}
}

// Deferred T3 minor: a field this build does not know is accepted and
// ignored, so a later plan can add one without older boxes refusing every
// record (additive compatibility).
func TestVerifyAcceptsAnUnknownField(t *testing.T) {
	pub, priv := newKey(t)
	p := p1(testNow)
	p.DefaultSize = "large"
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatal(err)
	}
	fields["future_field"] = map[string]any{"cpu_weight": 200}
	raw, err = json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	wire := signedRaw(t, priv, raw)
	got, err := VerifyKey(pub, wire, testNow, "abc", "shop")
	if err != nil {
		t.Fatalf("VerifyKey: %v", err)
	}
	samePolicy(t, got, p)
	if rev, err := VerifyRevision(pub, wire); err != nil || rev != 1 {
		t.Fatalf("VerifyRevision = %d, %v; want 1", rev, err)
	}
}
