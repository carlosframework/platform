package reqrec

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestRefRoundTrip(t *testing.T) {
	key := bytes.Repeat([]byte{1}, 32)
	at := time.Date(2026, 10, 24, 21, 7, 31, 0, time.UTC)
	code := NewRef(at, TierProbe, "wp-login", "box-ie-1", key)
	if len(code) != 40 {
		t.Fatalf("len = %d", len(code))
	}
	r, err := ParseRef(code, key)
	if err != nil || !r.Sealed || !r.Verified || r.Tier != TierProbe ||
		r.RuleHash != RuleHash("wp-login") || r.BoxHash != BoxHash("box-ie-1") ||
		!r.At.Equal(at.Truncate(time.Minute)) {
		t.Fatalf("got %+v, %v", r, err)
	}
	if a, b := NewRef(at, TierProbe, "wp-login", "box-ie-1", key), NewRef(at, TierProbe, "wp-login", "box-ie-1", key); a == b {
		t.Error("two codes for the same block must differ (nonce)")
	}
}

func TestRefPastedBack(t *testing.T) {
	key := bytes.Repeat([]byte{1}, 32)
	code := NewRef(time.Now(), TierHard, "dotenv", "b", key)
	messy := "  " + strings.ToUpper(code[:8]+"-"+code[8:16]+"-"+code[16:]) + " "
	if _, err := ParseRef(messy, key); err != nil {
		t.Fatalf("pasted code rejected: %v", err)
	}
}

func TestRefSealing(t *testing.T) {
	key, other := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)
	code := NewRef(time.Now(), TierHard, "dotenv", "b", key)
	if _, err := ParseRef(code, other); !errors.Is(err, ErrForgedRef) {
		t.Errorf("wrong key: err = %v", err)
	}
	if r, err := ParseRef(code, other, key); err != nil || !r.Verified {
		t.Errorf("rotation (current, next): %+v %v", r, err)
	}
	if r, err := ParseRef(code); err != nil || !r.Sealed || r.Verified {
		t.Errorf("no keys: %+v %v", r, err)
	}
	unsealed := NewRef(time.Now(), TierHard, "dotenv", "b", nil)
	if r, err := ParseRef(unsealed, key); err != nil || r.Sealed || r.Verified {
		t.Errorf("unsealed: %+v %v", r, err)
	}
	if _, err := ParseRef("not-a-code"); !errors.Is(err, ErrBadRef) {
		t.Errorf("garbage: %v", err)
	}
}

func TestTierString(t *testing.T) {
	want := []string{"none", "hard", "probe", "attack", "tenant", "burst", "challenge"}
	for i, w := range want {
		if got := Tier(i).String(); got != w {
			t.Errorf("Tier(%d) = %q, want %q", i, got, w)
		}
	}
}

func TestRefBadTierAndVersion(t *testing.T) {
	key := bytes.Repeat([]byte{1}, 32)
	// Build raw bytes by hand so the bad field is the only fault.
	raw := func(b0, tier byte) string {
		var buf [refLen]byte
		buf[0], buf[5] = b0, tier
		return encodeRef(buf[:])
	}
	if _, err := ParseRef(raw(0x10, 7)); !errors.Is(err, ErrBadRef) {
		t.Errorf("tier 7: %v", err)
	}
	if _, err := ParseRef(raw(0x20, 1)); !errors.Is(err, ErrBadRef) {
		t.Errorf("version 2: %v", err)
	}
	if _, err := ParseRef(raw(0x10, 1)); err != nil {
		t.Errorf("valid unsealed: %v", err)
	}
	if _, err := ParseRef(NewRef(time.Now(), TierHard, "r", "b", key)[:39], key); !errors.Is(err, ErrBadRef) {
		t.Errorf("short code: %v", err)
	}
	// A tampered field on a sealed code fails the seal.
	code := NewRef(time.Now(), TierHard, "r", "b", key)
	tampered := []byte(code)
	if tampered[6] == '0' {
		tampered[6] = '1'
	} else {
		tampered[6] = '0'
	}
	if _, err := ParseRef(string(tampered), key); !errors.Is(err, ErrForgedRef) && !errors.Is(err, ErrBadRef) {
		t.Errorf("tampered: %v", err)
	}
}

// TestRefNonceIsEightBytes: the nonce is bytes 12-19 and the seal covers all
// of it, so two codes for one rule, tier, minute and box collide only by
// chance in 64 bits, and changing any nonce byte breaks the seal.
func TestRefNonceIsEightBytes(t *testing.T) {
	key := bytes.Repeat([]byte{1}, 32)
	at := time.Date(2026, 10, 24, 21, 7, 0, 0, time.UTC)
	raw := func(code string) []byte {
		b, err := refEncoding.DecodeString(code)
		if err != nil || len(b) != 25 {
			t.Fatalf("decode %q: %d bytes, %v", code, len(b), err)
		}
		return b
	}
	a, b := raw(NewRef(at, TierProbe, "r", "box", key)), raw(NewRef(at, TierProbe, "r", "box", key))
	if !bytes.Equal(a[:12], b[:12]) {
		t.Fatal("same rule, tier, minute and box gave different headers")
	}
	if bytes.Equal(a[12:20], b[12:20]) {
		t.Fatal("two codes share a nonce")
	}
	for i := 12; i < 20; i++ {
		c := append([]byte(nil), a...)
		c[i] ^= 0x01
		if _, err := ParseRef(encodeRef(c), key); !errors.Is(err, ErrForgedRef) {
			t.Errorf("nonce byte %d changed: err = %v, want ErrForgedRef", i, err)
		}
	}
}

// TestCanonicalRef: every spelling ParseRef accepts has one canonical form,
// the one the edge writes, so verification and record lookup agree on what
// was pasted.
func TestCanonicalRef(t *testing.T) {
	key := bytes.Repeat([]byte{1}, 32)
	code := codeWith(t, key, '0', '1')
	variants := map[string]string{
		"o for 0":     strings.ReplaceAll(code, "0", "o"),
		"O for 0":     strings.ReplaceAll(code, "0", "O"),
		"i for 1":     strings.ReplaceAll(code, "1", "i"),
		"I for 1":     strings.ReplaceAll(code, "1", "I"),
		"l for 1":     strings.ReplaceAll(code, "1", "l"),
		"L for 1":     strings.ReplaceAll(code, "1", "L"),
		"upper, dash": strings.ToUpper(code[:20] + "-" + code[20:]),
		"spaces":      " " + code[:10] + " " + code[10:] + " ",
	}
	for what, v := range variants {
		got, err := CanonicalRef(v)
		if err != nil || got != code {
			t.Errorf("%s: CanonicalRef(%q) = %q, %v; want %q", what, v, got, err, code)
		}
		if r, err := ParseRef(v, key); err != nil || !r.Verified {
			t.Errorf("%s: ParseRef: %+v %v", what, r, err)
		}
	}
	for _, bad := range []string{"", "not-a-code", code[:39], code + "0", strings.Replace(code, code[:1], "u", 1)} {
		if _, err := CanonicalRef(bad); !errors.Is(err, ErrBadRef) {
			t.Errorf("CanonicalRef(%q): err = %v, want ErrBadRef", bad, err)
		}
	}
}

// codeWith mints sealed codes until one contains every byte in want, so a
// look-alike substitution test has something to substitute.
func codeWith(t *testing.T, key []byte, want ...byte) string {
	t.Helper()
	for i := 0; i < 1000; i++ {
		code := NewRef(time.Now(), TierProbe, "probe-paths", "box1", key)
		ok := true
		for _, c := range want {
			ok = ok && strings.IndexByte(code, c) >= 0
		}
		if ok {
			return code
		}
	}
	t.Fatalf("no code containing %q in 1000 tries", want)
	return ""
}
