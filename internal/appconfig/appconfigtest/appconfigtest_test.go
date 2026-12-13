package appconfigtest_test

import (
	"bytes"
	"crypto/ecdh"
	"encoding/base64"
	"testing"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/appconfig/appconfigtest"
	"github.com/carlosframework/platform/internal/secretseal"
)

// The helper's Keys open exactly what LoadKeys of the same base64 opens:
// it is LoadKeys behind a map, not a second constructor.
func TestKeysGoThroughLoadKeys(t *testing.T) {
	p, err := ecdh.P256().NewPrivateKey(bytes.Repeat([]byte{0x11}, 32))
	if err != nil {
		t.Fatal(err)
	}
	k, err := secretseal.NewPrivateKey(bytes.Repeat([]byte{0x22}, secretseal.SeedSize))
	if err != nil {
		t.Fatal(err)
	}
	b := appconfig.Binding{Account: "bab", App: "keymail"}
	v1, err := appconfig.SealUnbound(p.PublicKey(), []byte("one"))
	if err != nil {
		t.Fatal(err)
	}
	csb2, err := appconfig.SealBound(p.PublicKey(), b, []byte("two"))
	if err != nil {
		t.Fatal(err)
	}
	csb3, err := secretseal.Seal(k.PublicKey(), secretseal.Binding{Account: b.Account, App: b.App}, []byte("three"))
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"CARLOS_SECRETS_KEY":     base64.StdEncoding.EncodeToString(p.Bytes()),
		"CARLOS_SECRETS_KEM_KEY": base64.StdEncoding.EncodeToString(k.Seed()),
	}
	loaded, err := appconfig.LoadKeys(func(n string) string { return env[n] })
	if err != nil {
		t.Fatal(err)
	}
	helper := appconfigtest.Keys(t, p, k)
	for _, e := range []string{v1, csb2, csb3} {
		want, werr := appconfig.OpenKeys(loaded, b, e, "")
		got, gerr := appconfig.OpenKeys(helper, b, e, "")
		if werr != nil || gerr != nil || !bytes.Equal(got, want) {
			t.Errorf("%v: helper opened %q, %v; LoadKeys opened %q, %v", appconfig.EnvelopeVersionOf(e), got, gerr, want, werr)
		}
	}
	if got, err := appconfigtest.Open(t, p, b, csb2); err != nil || string(got) != "two" {
		t.Errorf("appconfigtest.Open(CSB2) = %q, %v; want two", got, err)
	}
}
