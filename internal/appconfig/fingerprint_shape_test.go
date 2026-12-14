package appconfig

import (
	"crypto/ecdh"
	"crypto/rand"
	"strings"
	"testing"
)

// TestIsKeyFingerprint: what KeyFingerprint renders has the shape; near
// misses do not.
func TestIsKeyFingerprint(t *testing.T) {
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	good := KeyFingerprint(priv.PublicKey())
	if !IsKeyFingerprint(good) {
		t.Errorf("%q is refused", good)
	}
	digest := strings.TrimPrefix(good, "sha256:")
	for _, bad := range []string{
		"", "x", "sha256:", digest, "sha512:" + digest, good + "0", good[:len(good)-1],
		"sha256:" + strings.Repeat("A", 64), "sha256:" + strings.Repeat("a", 31) + "gg" + strings.Repeat("a", 31),
	} {
		if IsKeyFingerprint(bad) {
			t.Errorf("%q is accepted", bad)
		}
	}
}
