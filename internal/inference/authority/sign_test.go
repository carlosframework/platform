package authority

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/doorkey"
)

func TestVerifyExpiryBoundary(t *testing.T) {
	pub, priv := testKey(1)
	o := fixture()
	wire, err := Sign(priv, o)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(pub, wire, o.ExpiresAt.Add(-time.Nanosecond)); err != nil {
		t.Errorf("1 ns before expires_at: %v, want serving", err)
	}
	if _, err := Verify(pub, wire, o.ExpiresAt); !errors.Is(err, ErrExpired) {
		t.Errorf("at expires_at: %v, want ErrExpired", err)
	}
	if _, err := Verify(pub, wire, o.ExpiresAt.Add(time.Hour)); !errors.Is(err, ErrExpired) {
		t.Errorf("an hour after expires_at: %v, want ErrExpired", err)
	}
}

func TestVerifyLifetimeCap(t *testing.T) {
	pub, priv := testKey(1)
	o := fixture()
	wire, err := Sign(priv, o)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(pub, wire, now); err != nil {
		t.Errorf("1h lifetime: %v, want verified", err)
	}
	for _, life := range []time.Duration{Lifetime + time.Second, 0, -time.Second} {
		o := fixture()
		o.ExpiresAt = o.SignedAt.Add(life)
		if _, err := Sign(priv, o); !errors.Is(err, ErrInvalid) {
			t.Errorf("lifetime %v: Sign = %v, want ErrInvalid", life, err)
		}
		if _, err := Verify(pub, signUnchecked(t, priv, o), o.SignedAt); !errors.Is(err, ErrUnverifiable) {
			t.Errorf("lifetime %v: Verify = %v, want ErrUnverifiable", life, err)
		}
	}
}

func TestVerifyFutureSigned(t *testing.T) {
	pub, priv := testKey(1)
	for _, tc := range []struct {
		ahead time.Duration
		want  error
	}{
		{MaxClockSkew, nil},
		{MaxClockSkew + time.Second, ErrUnverifiable},
	} {
		o := fixture()
		o.SignedAt = now.Add(tc.ahead)
		o.ExpiresAt = o.SignedAt.Add(Lifetime)
		wire, err := Sign(priv, o)
		if err != nil {
			t.Fatal(err)
		}
		_, err = Verify(pub, wire, now)
		if (tc.want == nil && err != nil) || (tc.want != nil && !errors.Is(err, tc.want)) {
			t.Errorf("signed %v ahead: Verify = %v, want %v", tc.ahead, err, tc.want)
		}
	}
}

func TestVerifyRefusesOtherKey(t *testing.T) {
	pub, _ := testKey(1)
	_, scoped := testKey(2) // stands in for a scoped key grant (§7)
	wire, err := Sign(scoped, fixture())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(pub, wire, now); !errors.Is(err, ErrUnverifiable) {
		t.Errorf("Verify = %v, want ErrUnverifiable", err)
	}
	if _, err := Open(pub, wire); !errors.Is(err, ErrUnverifiable) {
		t.Errorf("Open = %v, want ErrUnverifiable", err)
	}
	if _, err := Verify(nil, wire, now); !errors.Is(err, ErrUnverifiable) {
		t.Errorf("nil public key: Verify = %v, want ErrUnverifiable", err)
	}
}

func TestVerifyRefusesOtherDomains(t *testing.T) {
	pub, priv := testKey(1)
	payload, err := encodePayload(fixture())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(pub, sealUnder(t, priv, Domain, payload), now); err != nil {
		t.Fatalf("baseline under Domain: %v", err)
	}
	for _, domain := range []string{"", "carlos door-keys v1\n", "carlos app-policy v1\n"} {
		if _, err := Verify(pub, sealUnder(t, priv, domain, payload), now); !errors.Is(err, ErrUnverifiable) {
			t.Errorf("signed under %q: Verify = %v, want ErrUnverifiable", domain, err)
		}
	}
	// The other direction: a valid inference object is no door-key record
	// and no app policy.
	wire, err := Sign(priv, fixture())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := doorkey.Verify(pub, wire, now); err == nil {
		t.Error("doorkey.Verify accepted an inference authority object")
	}
	if _, err := apppolicy.Verify(pub, wire, now); !errors.Is(err, apppolicy.ErrUnverifiable) {
		t.Errorf("apppolicy.Verify = %v, want apppolicy.ErrUnverifiable", err)
	}
}

func TestVerifyRefusesOversize(t *testing.T) {
	pub, priv := testKey(1)
	wire, err := Sign(priv, fixture())
	if err != nil {
		t.Fatal(err)
	}
	// Trailing whitespace is valid JSON after the wrapper, so a padded
	// wire parses and verifies unless the size check stops it first.
	pad := func(n int) []byte {
		return append(bytes.Clone(wire), bytes.Repeat([]byte{' '}, n-len(wire))...)
	}
	if _, err := Verify(pub, pad(MaxWireBytes), now); err != nil {
		t.Fatalf("exactly MaxWireBytes: %v, want verified", err)
	}
	_, err = Verify(pub, pad(MaxWireBytes+1), now)
	if !errors.Is(err, ErrUnverifiable) || !strings.Contains(err.Error(), "MaxWireBytes") {
		t.Errorf("MaxWireBytes+1: Verify = %v, want ErrUnverifiable naming the size", err)
	}
	if _, err := Open(pub, pad(MaxWireBytes+1)); !errors.Is(err, ErrUnverifiable) {
		t.Errorf("MaxWireBytes+1: Open = %v, want ErrUnverifiable", err)
	}
}

func TestSignRefusesOversize(t *testing.T) {
	pub, priv := testKey(1)
	const most = MaxWireBytes / 50 // a credit is well over 50 wire bytes
	credits := make([]Credit, most+1)
	for i := range credits {
		credits[i] = Credit{ID: fmt.Sprintf("%032x", i), Account: "shopacct", Currency: "eur",
			Amount: 1_000_000, At: t0.Add(-time.Hour)}
	}
	objectOf := func(n int) Object {
		return Object{V: 1, Revision: 1, SignedAt: t0, ExpiresAt: t0.Add(Lifetime),
			Accounts: map[string]AccountState{"shopacct": {Currency: "eur"}},
			Credits:  credits[:n]}
	}
	fits := func(n int) bool { return len(signUnchecked(t, priv, objectOf(n))) <= MaxWireBytes }
	if !fits(1) || fits(most) {
		t.Fatalf("search bounds wrong: fits(1)=%v fits(%d)=%v", fits(1), most, fits(most))
	}
	lo, hi := 1, most // fits(lo), !fits(hi)
	for hi-lo > 1 {
		mid := (lo + hi) / 2
		if fits(mid) {
			lo = mid
		} else {
			hi = mid
		}
	}
	n := lo

	o := objectOf(n)
	if err := valid(o); err != nil {
		t.Fatalf("valid(o) = %v", err)
	}
	wire, err := Sign(priv, o)
	if err != nil {
		t.Fatalf("at n=%d: Sign = %v", n, err)
	}
	if len(wire) > MaxWireBytes {
		t.Fatalf("at n=%d: Sign returned %d bytes", n, len(wire))
	}
	if _, err := Verify(pub, wire, now); err != nil {
		t.Errorf("at n=%d: Verify = %v", n, err)
	}

	o = objectOf(n + 1)
	if err := valid(o); err != nil {
		t.Fatalf("valid(o) = %v", err)
	}
	if got := len(signUnchecked(t, priv, o)); got <= MaxWireBytes {
		t.Fatalf("at n+1=%d the wrapper is %d bytes, not over MaxWireBytes", n+1, got)
	}
	wire, err = Sign(priv, o)
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "MaxWireBytes") {
		t.Errorf("at n+1=%d: Sign = %v, want ErrInvalid naming the size", n+1, err)
	}
	if wire != nil {
		t.Errorf("at n+1=%d: Sign returned %d bytes with its error", n+1, len(wire))
	}
}

func TestOpenIgnoresExpiry(t *testing.T) {
	pub, priv := testKey(1)
	o := fixture()
	wire, err := Sign(priv, o)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(pub, wire, o.ExpiresAt.Add(24*time.Hour)); !errors.Is(err, ErrExpired) {
		t.Fatalf("Verify a day later = %v, want ErrExpired", err)
	}
	got, err := Open(pub, wire)
	if err != nil {
		t.Fatalf("Open = %v", err)
	}
	if got.Revision != o.Revision || len(got.Credits) != len(o.Credits) || got.Credits[2] != o.Credits[2] {
		t.Errorf("Open = revision %d, credits %v; want %d, %v", got.Revision, got.Credits, o.Revision, o.Credits)
	}
}

func TestSignRefusesNoKey(t *testing.T) {
	_, priv := testKey(1)
	for _, tc := range []struct {
		name string
		key  ed25519.PrivateKey
	}{
		{"nil", nil},
		{"short", priv[:ed25519.PrivateKeySize-1]},
		{"seed only", priv.Seed()},
	} {
		wire, err := Sign(tc.key, fixture())
		if !errors.Is(err, ErrInvalid) || wire != nil {
			t.Errorf("%s key: Sign = %d bytes, %v; want nil, ErrInvalid", tc.name, len(wire), err)
		}
	}
}
