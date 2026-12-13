package appconfig

import (
	"crypto/ecdh"
	"testing"

	"github.com/carlosframework/platform/internal/appconfig/keyenvtest"
	"github.com/carlosframework/platform/internal/secretseal"
)

// testKeys builds Keys the only way production does, through LoadKeys:
// each non-nil key goes into a map-backed getenv as base64 (keyenvtest).
func testKeys(t testing.TB, p256 *ecdh.PrivateKey, kem *secretseal.PrivateKey) Keys {
	t.Helper()
	return keyenvtest.Load(t, LoadKeys, p256, kem)
}

// openP256ForTest opens env with a P-256 key alone, through OpenKeys.
func openP256ForTest(t testing.TB, priv *ecdh.PrivateKey, b Binding, env string) ([]byte, error) {
	t.Helper()
	return OpenKeys(testKeys(t, priv, nil), b, env, "")
}
