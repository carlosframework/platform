package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestVerifyUsesReleasePointerValidation(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	keyPath, pointerPath := filepath.Join(dir, "pub"), filepath.Join(dir, "pointer")
	if err := os.WriteFile(keyPath, []byte(base64.StdEncoding.EncodeToString(pub)+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	payload := `{"schema":1,"component":"router","channel":"stable","current":{"version":"v0.34.2","artifacts":{"linux-arm64":{"key":"bootstrap/router/v0.34.2/carlos-linux-arm64","sha256":"f837b3763457825d469c89cde80fb85fd45f50fd1872a8d53147d53fdebfdc01"}}},"spread":"0s","promoted_at":"2026-11-04T17:34:03Z"}`
	encoded := base64.StdEncoding.EncodeToString([]byte(payload))
	sig := base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(encoded)))
	for _, tc := range []struct {
		name, body, signature string
		grant                 any
		ok                    bool
	}{
		{"valid", encoded, sig, nil, true},
		{"tampered payload", encoded + "A", sig, nil, false},
		{"bad signature", encoded, "AA==", nil, false},
		{"scoped signer", encoded, sig, map[string]string{"key": "x"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wrapper := map[string]any{"payload": tc.body, "sig": tc.signature}
			if tc.grant != nil {
				wrapper["grant"] = tc.grant
			}
			raw, err := json.Marshal(wrapper)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(pointerPath, raw, 0600); err != nil {
				t.Fatal(err)
			}
			_, err = verify(pointerPath, keyPath)
			if (err == nil) != tc.ok {
				t.Fatalf("verify error = %v; want success %v", err, tc.ok)
			}
		})
	}
}
