package pusher

import (
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"strings"
	"sync"
	"testing"
	"time"
)

func loadedKey(t *testing.T) (*Key, *ecdsa.PrivateKey) {
	t.Helper()
	dir, priv := armDir(t, equipoConf)
	conf, err := LoadConf(dir)
	if err != nil {
		t.Fatal(err)
	}
	return conf.Keys[0], priv
}

// verifyToken checks tok as Apple would: ES256 over the signing input,
// r||s, header and claims exact. It returns the claims' iat.
func verifyToken(t *testing.T, tok string, pub *ecdsa.PublicKey, kid, team string) int64 {
	t.Helper()
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		t.Fatalf("token has %d parts", len(parts))
	}
	dec := base64.RawURLEncoding
	h, err := dec.DecodeString(parts[0])
	if err != nil {
		t.Fatal(err)
	}
	if string(h) != `{"alg":"ES256","kid":"`+kid+`"}` {
		t.Fatalf("header %s", h)
	}
	c, err := dec.DecodeString(parts[1])
	if err != nil {
		t.Fatal(err)
	}
	var claims map[string]any
	if err := json.Unmarshal(c, &claims); err != nil || len(claims) != 2 || claims["iss"] != team {
		t.Fatalf("claims %s", c)
	}
	sig, err := dec.DecodeString(parts[2])
	if err != nil || len(sig) != 64 {
		t.Fatalf("signature is %d bytes, want r||s, 64", len(sig))
	}
	sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	r, s := new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])
	if !ecdsa.Verify(pub, sum[:], r, s) {
		t.Fatal("the signature does not verify against the key's public half")
	}
	return int64(claims["iat"].(float64))
}

func TestProviderTokenVerifies(t *testing.T) {
	k, priv := loadedKey(t)
	at := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	for i := 0; i < 20; i++ { // r and s with leading zeros come up
		tok, err := mint(k.ID, k.Team, k.priv, at)
		if err != nil {
			t.Fatal(err)
		}
		if iat := verifyToken(t, tok, &priv.PublicKey, testKeyID, testTeam); iat != at.Unix() {
			t.Fatalf("iat %d", iat)
		}
	}
}

// No path mints twice inside 20 minutes (Review Focus 6).
func TestProviderTokenMintBounds(t *testing.T) {
	k, _ := loadedKey(t)
	at := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

	tk := NewTokens(k)
	first, err := tk.Get(at)
	if err != nil {
		t.Fatal(err)
	}
	if again, _ := tk.Get(at.Add(39 * time.Minute)); again != first || tk.mints != 1 {
		t.Fatalf("a 39-minute token was re-minted (mints %d)", tk.mints)
	}
	second, _ := tk.Get(at.Add(40 * time.Minute))
	if second == first || tk.mints != 2 {
		t.Fatalf("a 40-minute token was not re-minted (mints %d)", tk.mints)
	}

	// Expired: re-mints at 25 minutes, refuses at 10, and a second Expired
	// with the old token does not re-mint again.
	tk = NewTokens(k)
	old, _ := tk.Get(at)
	if tok, ok := tk.Expired(at.Add(10*time.Minute), old); ok || tok != old || tk.mints != 1 {
		t.Fatalf("Expired at 10 minutes: ok %v, mints %d", ok, tk.mints)
	}
	fresh, ok := tk.Expired(at.Add(25*time.Minute), old)
	if !ok || fresh == old || tk.mints != 2 {
		t.Fatalf("Expired at 25 minutes: ok %v, mints %d", ok, tk.mints)
	}
	if tok, ok := tk.Expired(at.Add(26*time.Minute), old); !ok || tok != fresh || tk.mints != 2 {
		t.Fatalf("a second Expired with the old token: ok %v, same %v, mints %d", ok, tok == fresh, tk.mints)
	}
	if _, ok := tk.Expired(at.Add(27*time.Minute), fresh); ok || tk.mints != 2 {
		t.Fatalf("Expired of a 2-minute token re-minted (mints %d)", tk.mints)
	}

	// 50 concurrent first Gets mint once.
	tk = NewTokens(k)
	var wg sync.WaitGroup
	toks := make([]string, 50)
	for i := range toks {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			toks[i], _ = tk.Get(at)
		}(i)
	}
	wg.Wait()
	if tk.mints != 1 {
		t.Fatalf("50 concurrent first Gets minted %d times", tk.mints)
	}
	for _, tok := range toks {
		if tok != toks[0] {
			t.Fatal("concurrent first Gets got different tokens")
		}
	}
}
