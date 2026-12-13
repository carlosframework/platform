package main

import (
	"encoding/base64"
	"testing"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/appconfig/appconfigtest"
)

// sealSecretAPI binds to the account the console named, and seals the
// unbound shape only for a console that named none — an older door, which
// would refuse a bound envelope (discussion #220).
func TestSealSecretAPIBindsWhenTheConsoleNamesAnAccount(t *testing.T) {
	privB64, pubB64, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, _ := appconfig.ParsePrivateKey(privB64, "test")
	pub, _ := appconfig.ParsePublicKey(pubB64, "test")

	bound, err := sealSecretAPI(pub, "bab", "keymail", []byte("shh"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := appconfigtest.Open(t, priv, appconfig.Binding{Account: "bab", App: "keymail"}, bound); err != nil {
		t.Fatalf("bound envelope does not open for its own app: %v", err)
	}
	if _, err := appconfigtest.Open(t, priv, appconfig.Binding{Account: "zzz", App: "keymail"}, bound); err == nil {
		t.Fatal("envelope sealed with a named account opened under another account")
	}

	unbound, err := sealSecretAPI(pub, "", "keymail", []byte("shh"))
	if err != nil {
		t.Fatal(err)
	}
	if err := appconfig.CheckEnvelope(unbound); err != nil {
		t.Fatal(err)
	}
	raw, _ := base64.StdEncoding.DecodeString(unbound)
	if raw[0] != 0x04 {
		t.Fatalf("fallback envelope is not the v1 shape an older door accepts (first byte %#x)", raw[0])
	}
}
