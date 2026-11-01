package interactive

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/doorkey"
)

func testKey(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return pub, priv
}

var grantNow = time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)

func testGrant() Grant {
	id := "tty_aaaaaaaaaaaaaaaaaaaaaaaaab"
	return Grant{
		V: 1, ID: id, Account: "bah", App: "shop", Host: "shop-1.example.com",
		Incarnation: "inc-1", Attach: AttachURL("https://console.example.com", id),
		Token: "tok", By: "owner@example.com",
		IssuedAt: grantNow, PickupBy: grantNow.Add(PickupWindow),
	}
}

func TestGrantVerifies(t *testing.T) {
	pub, priv := testKey(t)
	g := testGrant()
	wire, err := SignGrant(priv, g)
	if err != nil {
		t.Fatal(err)
	}
	got, err := VerifyGrant(pub, wire, grantNow.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if got != g {
		t.Fatalf("VerifyGrant = %+v, want %+v", got, g)
	}
	// Exactly at PickupBy is still in time; a box clock up to the skew
	// behind the console's still verifies.
	if _, err := VerifyGrant(pub, wire, g.PickupBy); err != nil {
		t.Errorf("at PickupBy: %v", err)
	}
	if _, err := VerifyGrant(pub, wire, grantNow.Add(-MaxGrantSkew)); err != nil {
		t.Errorf("issued %s ahead: %v", MaxGrantSkew, err)
	}
	// The wire form is doorkey's: payload is base64 JSON of the grant.
	var w struct{ Payload, Sig string }
	if err := json.Unmarshal(wire, &w); err != nil || w.Payload == "" || w.Sig == "" {
		t.Fatalf("wire = %s", wire)
	}
}

func TestGrantRefusesTamperWrongKeyAndExpiry(t *testing.T) {
	pub, priv := testKey(t)
	g := testGrant()
	wire, err := SignGrant(priv, g)
	if err != nil {
		t.Fatal(err)
	}
	var w struct {
		Payload string `json:"payload"`
		Sig     string `json:"sig"`
	}
	if err := json.Unmarshal(wire, &w); err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(w.Payload)
	if err != nil {
		t.Fatal(err)
	}
	for i := range raw {
		flipped := append([]byte(nil), raw...)
		flipped[i] ^= 0x01
		tw, _ := json.Marshal(struct {
			Payload string `json:"payload"`
			Sig     string `json:"sig"`
		}{base64.StdEncoding.EncodeToString(flipped), w.Sig})
		if _, err := VerifyGrant(pub, tw, grantNow); !errors.Is(err, ErrGrantSignature) {
			t.Fatalf("payload byte %d flipped: %v, want ErrGrantSignature", i, err)
		}
	}

	otherPub, _ := testKey(t)
	if _, err := VerifyGrant(otherPub, wire, grantNow); !errors.Is(err, ErrGrantSignature) {
		t.Errorf("other key: %v, want ErrGrantSignature", err)
	}
	if _, err := VerifyGrant(nil, wire, grantNow); !errors.Is(err, ErrGrantSignature) {
		t.Errorf("no key: %v, want ErrGrantSignature", err)
	}
	if _, err := VerifyGrant(pub, []byte("not json"), grantNow); !errors.Is(err, ErrGrantSignature) {
		t.Errorf("garbage: %v, want ErrGrantSignature", err)
	}

	if _, err := VerifyGrant(pub, wire, g.PickupBy.Add(time.Nanosecond)); !errors.Is(err, ErrGrantExpired) {
		t.Errorf("past PickupBy: %v, want ErrGrantExpired", err)
	}
	if _, err := VerifyGrant(pub, wire, grantNow.Add(-MaxGrantSkew-time.Second)); !errors.Is(err, ErrGrantShape) {
		t.Errorf("issued in the future: %v, want ErrGrantShape", err)
	}

	// Shapes the signer itself refuses, and that VerifyGrant refuses even
	// when signed (signed here past SignGrant's check).
	bad := map[string]func(*Grant){
		"evil attach":     func(g *Grant) { g.Attach = "https://evil.example.com/x" },
		"attach other id": func(g *Grant) { g.Attach = AttachURL("https://console.example.com", "tty_aaaaaaaaaaaaaaaaaaaaaaaaac") },
		"attach ftp":      func(g *Grant) { g.Attach = "ftp://console.example.com" + AttachPathPrefix + g.ID },
		"attach no host":  func(g *Grant) { g.Attach = "https://" + AttachPathPrefix + g.ID },
		"attach query":    func(g *Grant) { g.Attach = "https://evil.example.com/?u=" + AttachPathPrefix + g.ID },
		"attach userinfo": func(g *Grant) { g.Attach = "https://console.example.com@evil.example.com" + AttachPathPrefix + g.ID },
		"run id": func(g *Grant) {
			g.ID = "run_aaaaaaaaaaaaaaaaaaaaaaaaab"
			g.Attach = AttachURL("https://c.example.com", g.ID)
		},
		"traversal id":        func(g *Grant) { g.ID = "tty_../x"; g.Attach = AttachURL("https://c.example.com", g.ID) },
		"bad host":            func(g *Grant) { g.Host = "../etc" },
		"empty host":          func(g *Grant) { g.Host = "" },
		"bad account":         func(g *Grant) { g.Account = "../x" },
		"bad app":             func(g *Grant) { g.App = "" },
		"v2":                  func(g *Grant) { g.V = 2 },
		"no token":            func(g *Grant) { g.Token = "" },
		"pickup before issue": func(g *Grant) { g.PickupBy = g.IssuedAt },
		"no issued":           func(g *Grant) { g.IssuedAt = time.Time{} },
	}
	for name, mut := range bad {
		bg := testGrant()
		mut(&bg)
		if _, err := SignGrant(priv, bg); !errors.Is(err, ErrGrantShape) {
			t.Errorf("%s: SignGrant = %v, want ErrGrantShape", name, err)
		}
		if _, err := VerifyGrant(pub, signUnchecked(t, priv, bg), grantNow); !errors.Is(err, ErrGrantShape) {
			t.Errorf("%s: VerifyGrant = %v, want ErrGrantShape", name, err)
		}
	}
}

// signUnchecked signs g as SignGrant does, without its shape check, so a
// test can hand VerifyGrant a validly signed grant of a bad shape.
func signUnchecked(t *testing.T, priv ed25519.PrivateKey, g Grant) []byte {
	t.Helper()
	payload, err := json.Marshal(g)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.StdEncoding.EncodeToString(payload)
	wire, err := json.Marshal(signedGrant{Payload: b64,
		Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(grantDomain+b64)))})
	if err != nil {
		t.Fatal(err)
	}
	return wire
}

func TestADoorKeySignatureIsNotAGrant(t *testing.T) {
	pub, priv := testKey(t)
	_, entry, err := doorkey.NewToken("bah", "shop")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	wire, err := doorkey.Sign(priv, doorkey.Record{V: 1, Account: "bah", App: "shop", Revision: 1,
		Keys: []doorkey.Entry{entry}, SignedAt: now, ExpiresAt: now.Add(doorkey.Lifetime)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyGrant(pub, wire, now); !errors.Is(err, ErrGrantSignature) {
		t.Fatalf("a door-key record under the same key: %v, want ErrGrantSignature", err)
	}

	// Nor does a grant's signature verify as a door-key record.
	gw, err := SignGrant(priv, testGrant())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := doorkey.Verify(pub, gw, grantNow); err == nil {
		t.Fatal("a grant verified as a door-key record")
	}
}

func TestTokenMatches(t *testing.T) {
	plain, hash, err := MintToken()
	if err != nil {
		t.Fatal(err)
	}
	if len(plain) != 43 {
		t.Errorf("token is %d characters, want 43 (32 bytes, base64url)", len(plain))
	}
	if b, err := base64.RawURLEncoding.DecodeString(plain); err != nil || len(b) != 32 {
		t.Errorf("token %q is not 32 bytes of base64url: %v", plain, err)
	}
	if !TokenMatches(plain, hash) {
		t.Fatal("the minted token does not match its hash")
	}
	other, otherHash, err := MintToken()
	if err != nil {
		t.Fatal(err)
	}
	if other == plain || otherHash == hash {
		t.Fatal("two mints agree")
	}
	for _, bad := range []string{other, "", plain[:42], plain + "A"} {
		if TokenMatches(bad, hash) {
			t.Errorf("TokenMatches(%q) = true", bad)
		}
	}
	if TokenMatches(plain, [32]byte{}) {
		t.Error("matched the zero hash")
	}
}
