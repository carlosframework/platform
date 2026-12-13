// Package appconfigtest builds appconfig.Keys for tests outside package
// appconfig. It goes through appconfig.LoadKeys, the only constructor, with
// a map-backed getenv (keyenvtest), so a test never needs a key in the
// process environment or on disk. Only test files may import it.
package appconfigtest

import (
	"crypto/ecdh"
	"testing"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/appconfig/keyenvtest"
	"github.com/carlosframework/platform/internal/secretseal"
)

// Keys is appconfig.LoadKeys of the base64 of each non-nil key.
func Keys(t testing.TB, p256 *ecdh.PrivateKey, kem *secretseal.PrivateKey) appconfig.Keys {
	t.Helper()
	return keyenvtest.Load(t, appconfig.LoadKeys, p256, kem)
}

// Open opens env with a P-256 key alone, through appconfig.OpenKeys.
func Open(t testing.TB, priv *ecdh.PrivateKey, b appconfig.Binding, env string) ([]byte, error) {
	t.Helper()
	return appconfig.OpenKeys(Keys(t, priv, nil), b, env, "")
}
