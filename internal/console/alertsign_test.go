package console

import (
	"crypto/ed25519"
	"crypto/x509"
	"encoding/base64"
	"strconv"
	"strings"
	"testing"
	"time"
)

// verifyAlertHeader is a receiver's check, done by hand from the spec's
// definition (§5.1) rather than with the code under test.
func verifyAlertHeader(t *testing.T, pubB64, header string, body []byte) bool {
	t.Helper()
	pub, err := base64.StdEncoding.DecodeString(pubB64)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		t.Fatalf("public key %q is not 32 raw bytes in standard base64", pubB64)
	}
	ts, sig, ok := strings.Cut(header, ",ed25519=")
	if !ok || !strings.HasPrefix(ts, "t=") {
		t.Fatalf("header %q is not t=<unix>,ed25519=<sig>", header)
	}
	raw, err := base64.StdEncoding.DecodeString(sig)
	if err != nil {
		t.Fatalf("signature in %q is not standard base64", header)
	}
	msg := "carlos-alert\n" + strings.TrimPrefix(ts, "t=") + "\n" + string(body)
	return ed25519.Verify(pub, []byte(msg), raw)
}

func TestSignAlertVerifies(t *testing.T) {
	st := openTestStore(t)
	key, err := st.AlertSigningKey()
	if err != nil {
		t.Fatal(err)
	}
	again, err := st.AlertSigningKey()
	if err != nil {
		t.Fatal(err)
	}
	if alertPublicKey(again) != alertPublicKey(key) {
		t.Fatal("the alert key changed between reads; every receiver's copy would stop verifying")
	}
	mailKey, err := st.MailEventsSigningKey()
	if err != nil {
		t.Fatal(err)
	}
	if mailEventsPublicKey(mailKey) == alertPublicKey(key) {
		t.Fatal("alerts are signed with the mail-events key")
	}

	now := time.Date(2026, 10, 30, 9, 0, 0, 0, time.UTC)
	body := []byte(`{"v":1,"delivery_id":"d1","rule":"disk_eta"}`)
	header := signAlert(key, now, body)
	if !strings.HasPrefix(header, "t="+strconv.FormatInt(now.Unix(), 10)+",ed25519=") {
		t.Fatalf("header = %q", header)
	}
	pub := alertPublicKey(key)
	if !verifyAlertHeader(t, pub, header, body) {
		t.Fatal("a genuine alert did not verify")
	}
	if verifyAlertHeader(t, pub, header, []byte(strings.Replace(string(body), "d1", "d2", 1))) {
		t.Fatal("a changed body verified")
	}

	// The same key and bytes under the mail-event label is not an alert, and
	// an alert is not a mail event: the labels keep the two apart.
	if verifyAlertHeader(t, pub, signMailEvent(key, now, body), body) {
		t.Fatal("a mail-event signature verified as an alert")
	}
	if err := VerifyMailEvent(pub, header, body, now, 5*time.Minute); err == nil {
		t.Fatal("an alert signature verified as a mail event")
	}
}

// The shared helpers keep each scheme's bytes exactly as they were: a
// signature is the label's own definition, reconstructed here by hand, and
// each key lives in its own keys row.
func TestSignLabelledKeepsEachScheme(t *testing.T) {
	st := openTestStore(t)
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	now := time.Date(2026, 10, 30, 9, 0, 0, 0, time.UTC)
	body := []byte(`{"v":1}`)
	ts := strconv.FormatInt(now.Unix(), 10)
	for label, got := range map[string]string{
		"carlos-mail-event": signMailEvent(key, now, body),
		"carlos-alert":      signAlert(key, now, body),
	} {
		want := "t=" + ts + ",ed25519=" + base64.StdEncoding.EncodeToString(
			ed25519.Sign(key, []byte(label+"\n"+ts+"\n"+string(body))))
		if got != want {
			t.Errorf("%s: header = %q, want %q", label, got, want)
		}
	}

	mailKey, err := st.MailEventsSigningKey()
	if err != nil {
		t.Fatal(err)
	}
	alertKey, err := st.AlertSigningKey()
	if err != nil {
		t.Fatal(err)
	}
	for name, k := range map[string]ed25519.PrivateKey{"mail-events-sign": mailKey, "alert-sign": alertKey} {
		var b64 string
		if err := st.db.QueryRow(`SELECT pkcs8 FROM keys WHERE name = ?`, name).Scan(&b64); err != nil {
			t.Fatalf("keys row %s: %v", name, err)
		}
		der, _ := base64.StdEncoding.DecodeString(b64)
		stored, err := x509.ParsePKCS8PrivateKey(der)
		if err != nil || !k.Equal(stored) {
			t.Fatalf("keys row %s does not hold the key returned for it", name)
		}
	}
}
