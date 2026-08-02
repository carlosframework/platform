// internal/appconfig/materialize_test.go
package appconfig

import "testing"

func TestRenderEnvMergesPlainAndDecryptedSecrets(t *testing.T) {
	priv, pub, err := GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	privKey, err := ParsePrivateKey(priv, "test")
	if err != nil {
		t.Fatalf("ParsePrivateKey: %v", err)
	}
	pubKey, err := ParsePublicKey(pub, "test")
	if err != nil {
		t.Fatalf("ParsePublicKey: %v", err)
	}
	envelope, err := Seal(pubKey, []byte("s3cr3t"))
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	m := &Manifest{Schema: 1, App: "keymail", Vars: map[string]Var{
		"LOG_LEVEL":  {Kind: "env", Value: "debug"},
		"SES_SECRET": {Kind: "secret", Envelope: envelope},
	}}
	got, err := RenderEnv(m, privKey)
	if err != nil {
		t.Fatalf("RenderEnv: %v", err)
	}
	// Sorted by key, so the diff Sync computes against what's on disk is
	// deterministic — an unrelated key added or removed elsewhere in the
	// map must not reorder every line and force a spurious restart.
	want := "LOG_LEVEL=debug\nSES_SECRET=s3cr3t\n"
	if string(got) != want {
		t.Fatalf("RenderEnv = %q, want %q", got, want)
	}
}

func TestRenderEnvRejectsNewlineInValue(t *testing.T) {
	m := &Manifest{Schema: 1, App: "keymail", Vars: map[string]Var{
		"BAD": {Kind: "env", Value: "line1\nline2"},
	}}
	if _, err := RenderEnv(m, nil); err == nil {
		t.Fatal("RenderEnv accepted a newline in a value, want an error")
	}
}
