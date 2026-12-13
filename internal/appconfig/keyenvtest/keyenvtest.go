// Package keyenvtest is the one place tests turn secrets keys into the
// environment appconfig.LoadKeys reads. Both test helpers use it: testKeys
// in package appconfig's own tests and appconfigtest.Keys for the rest. It
// does not import internal/appconfig, so appconfig's in-package tests can
// import it without a cycle; the caller hands it LoadKeys. Only test files
// may import it.
package keyenvtest

import (
	"crypto/ecdh"
	"encoding/base64"
	"testing"

	"github.com/carlosframework/platform/internal/secretseal"
)

// Getenv is a getenv holding the base64 of each non-nil key, under the
// variables a box reads them from: CARLOS_SECRETS_KEY for the P-256 key,
// CARLOS_SECRETS_KEM_KEY for the KEM seed. Any other name is unset.
func Getenv(p256 *ecdh.PrivateKey, kem *secretseal.PrivateKey) func(string) string {
	env := map[string]string{}
	if p256 != nil {
		env["CARLOS_SECRETS_KEY"] = base64.StdEncoding.EncodeToString(p256.Bytes())
	}
	if kem != nil {
		env["CARLOS_SECRETS_KEM_KEY"] = base64.StdEncoding.EncodeToString(kem.Seed())
	}
	return func(name string) string { return env[name] }
}

// Load calls loadKeys (appconfig.LoadKeys) on Getenv(p256, kem) and fails
// the test if it refuses.
func Load[K any](t testing.TB, loadKeys func(getenv func(string) string) (K, error), p256 *ecdh.PrivateKey, kem *secretseal.PrivateKey) K {
	t.Helper()
	k, err := loadKeys(Getenv(p256, kem))
	if err != nil {
		t.Fatal(err)
	}
	return k
}
