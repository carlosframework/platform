package signin_test

// External tests against other packages' formats, kept outside package
// signin so a later import of signin by those packages cannot make a
// cycle.

import (
	"bytes"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/appconfig/appconfigtest"
	"github.com/carlosframework/platform/internal/doorkey"
	"github.com/carlosframework/platform/internal/signin"
)

// A door-key record signed by the same root does not open as a list.
func TestSigninDoorKeyRecordIsNotAList(t *testing.T) {
	root := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{7}, 32))
	now := time.Unix(1_800_000_000, 0)
	wire, err := doorkey.Sign(root, doorkey.Record{V: 1, Account: "kqzvbmt", App: "notes", Revision: 1,
		SignedAt: now, ExpiresAt: now.Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := signin.OpenList(root.Public().(ed25519.PublicKey), wire, "kqzvbmt"); err == nil {
		t.Fatal("a door-key record opened as a list")
	}
}

// signin's gcmFor is appconfig's restated: sealed under appconfig's info
// with no AAD, our layout opens with appconfig (OpenKeys), so the two derive the
// same cipher for the same inputs.
func TestSigninSealDerivationMatchesAppconfig(t *testing.T) {
	sk, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	eph, _ := ecdh.P256().GenerateKey(rand.Reader)
	nonce := bytes.Repeat([]byte{3}, 12)
	pt := []byte("derivation check")
	s, err := signin.SealWithInfo(eph, nonce, sk.PublicKey(), "carlos-secrets-v1", nil, pt)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	got, err := appconfigtest.Open(t, sk, appconfig.Binding{}, base64.StdEncoding.EncodeToString(raw))
	if err != nil || !bytes.Equal(got, pt) {
		t.Fatalf("appconfig.OpenKeys: %q %v", got, err)
	}
}
