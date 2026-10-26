package billingstripe

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"testing"
	"time"
)

func sign(secret string, ts int64, payload []byte) string {
	signedPayload := fmt.Sprintf("%d.%s", ts, payload)
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(signedPayload))
	return hex.EncodeToString(mac.Sum(nil))
}

func header(ts int64, v1s ...string) string {
	h := fmt.Sprintf("t=%d", ts)
	for _, v1 := range v1s {
		h += ",v1=" + v1
	}
	return h
}

func testEventPayload(id, typ string, created int64, live bool) []byte {
	return []byte(fmt.Sprintf(
		`{"id":%q,"type":%q,"created":%d,"livemode":%v,"data":{"object":{"id":"sub_1","status":"active"}}}`,
		id, typ, created, live,
	))
}

func TestVerifyEvent_Valid(t *testing.T) {
	secret := "whsec_test"
	now := time.Unix(1700000100, 0)
	payload := testEventPayload("evt_1", "checkout.session.completed", 1700000100, false)
	sig := header(now.Unix(), sign(secret, now.Unix(), payload))

	ev, err := VerifyEvent(payload, sig, []string{secret}, now)
	if err != nil {
		t.Fatalf("VerifyEvent: %v", err)
	}
	if ev.ID != "evt_1" || ev.Type != "checkout.session.completed" || ev.LiveMode {
		t.Fatalf("unexpected event: %+v", ev)
	}
	if !ev.Created.Equal(time.Unix(1700000100, 0).UTC()) {
		t.Errorf("Created = %v", ev.Created)
	}
	if string(ev.Object) != `{"id":"sub_1","status":"active"}` {
		t.Errorf("Object = %s", ev.Object)
	}
}

func TestVerifyEvent_LiveModeParsing(t *testing.T) {
	secret := "whsec_test"
	now := time.Unix(1700000100, 0)
	for _, live := range []bool{true, false} {
		payload := testEventPayload("evt_1", "customer.subscription.updated", 1700000100, live)
		sig := header(now.Unix(), sign(secret, now.Unix(), payload))
		ev, err := VerifyEvent(payload, sig, []string{secret}, now)
		if err != nil {
			t.Fatalf("live=%v: VerifyEvent: %v", live, err)
		}
		if ev.LiveMode != live {
			t.Errorf("live=%v: LiveMode = %v", live, ev.LiveMode)
		}
	}
}

func TestVerifyEvent_SignatureAltered(t *testing.T) {
	secret := "whsec_test"
	now := time.Unix(1700000100, 0)
	payload := testEventPayload("evt_1", "invoice.paid", 1700000100, false)
	sig := header(now.Unix(), sign(secret, now.Unix(), payload))

	tampered := append([]byte{}, payload...)
	tampered[10] ^= 0xFF // flip a byte in the raw payload after it was signed

	_, err := VerifyEvent(tampered, sig, []string{secret}, now)
	e, ok := err.(*Error)
	if !ok || e.Code != CodeWebhookSignatureMismatch {
		t.Fatalf("err = %v, want CodeWebhookSignatureMismatch", err)
	}
}

func TestVerifyEvent_CorruptedHexSignature(t *testing.T) {
	secret := "whsec_test"
	now := time.Unix(1700000100, 0)
	payload := testEventPayload("evt_1", "invoice.paid", 1700000100, false)
	sig := header(now.Unix(), "not-hex-zz")

	_, err := VerifyEvent(payload, sig, []string{secret}, now)
	e, ok := err.(*Error)
	if !ok || e.Code != CodeWebhookSignatureMismatch {
		t.Fatalf("err = %v, want CodeWebhookSignatureMismatch", err)
	}
}

func TestVerifyEvent_Replay(t *testing.T) {
	// This package verifies authenticity, not novelty: replaying the exact
	// same signed delivery must succeed both times. Deduplication by event
	// ID is a caller responsibility (documented on Event / VerifyEvent).
	secret := "whsec_test"
	now := time.Unix(1700000100, 0)
	payload := testEventPayload("evt_1", "invoice.paid", 1700000100, false)
	sig := header(now.Unix(), sign(secret, now.Unix(), payload))

	for i := 0; i < 2; i++ {
		ev, err := VerifyEvent(payload, sig, []string{secret}, now)
		if err != nil {
			t.Fatalf("call %d: VerifyEvent: %v", i, err)
		}
		if ev.ID != "evt_1" {
			t.Fatalf("call %d: ID = %q", i, ev.ID)
		}
	}
}

func TestVerifyEvent_FutureTimestampOutsideTolerance(t *testing.T) {
	secret := "whsec_test"
	eventTs := int64(1700000100)
	now := time.Unix(eventTs-6*60, 0) // now is 6 minutes BEFORE the event's timestamp
	payload := testEventPayload("evt_1", "invoice.paid", eventTs, false)
	sig := header(eventTs, sign(secret, eventTs, payload))

	_, err := VerifyEvent(payload, sig, []string{secret}, now)
	e, ok := err.(*Error)
	if !ok || e.Code != CodeWebhookOutOfTolerance {
		t.Fatalf("err = %v, want CodeWebhookOutOfTolerance", err)
	}
}

func TestVerifyEvent_PastTimestampOutsideTolerance(t *testing.T) {
	secret := "whsec_test"
	eventTs := int64(1700000100)
	now := time.Unix(eventTs+6*60, 0)
	payload := testEventPayload("evt_1", "invoice.paid", eventTs, false)
	sig := header(eventTs, sign(secret, eventTs, payload))

	_, err := VerifyEvent(payload, sig, []string{secret}, now)
	e, ok := err.(*Error)
	if !ok || e.Code != CodeWebhookOutOfTolerance {
		t.Fatalf("err = %v, want CodeWebhookOutOfTolerance", err)
	}
}

func TestVerifyEvent_ToleranceBoundary(t *testing.T) {
	secret := "whsec_test"
	eventTs := int64(1700000100)
	payload := testEventPayload("evt_1", "invoice.paid", eventTs, false)
	sig := header(eventTs, sign(secret, eventTs, payload))

	within := time.Unix(eventTs+5*60, 0) // exactly at the 5-minute edge
	if _, err := VerifyEvent(payload, sig, []string{secret}, within); err != nil {
		t.Fatalf("within tolerance: VerifyEvent: %v", err)
	}
	outside := time.Unix(eventTs+5*60+1, 0) // one second past it
	_, err := VerifyEvent(payload, sig, []string{secret}, outside)
	e, ok := err.(*Error)
	if !ok || e.Code != CodeWebhookOutOfTolerance {
		t.Fatalf("err = %v, want CodeWebhookOutOfTolerance", err)
	}
}

func TestVerifyEvent_SecretRotation(t *testing.T) {
	oldSecret, newSecret := "whsec_old", "whsec_new"
	now := time.Unix(1700000100, 0)
	payload := testEventPayload("evt_1", "invoice.paid", 1700000100, false)
	// Signed with the NEW secret only, as Stripe would during a rotation
	// where the dashboard has already switched signing secrets.
	sig := header(now.Unix(), sign(newSecret, now.Unix(), payload))

	if _, err := VerifyEvent(payload, sig, []string{oldSecret, newSecret}, now); err != nil {
		t.Fatalf("VerifyEvent with both secrets: %v", err)
	}
	if _, err := VerifyEvent(payload, sig, []string{oldSecret}, now); err == nil {
		t.Fatal("expected failure verifying against only the old secret")
	}
}

func TestVerifyEvent_MultipleV1InHeader(t *testing.T) {
	secretA, secretB := "whsec_a", "whsec_b"
	now := time.Unix(1700000100, 0)
	payload := testEventPayload("evt_1", "invoice.paid", 1700000100, false)
	sig := header(now.Unix(), sign(secretA, now.Unix(), payload), sign(secretB, now.Unix(), payload))

	if _, err := VerifyEvent(payload, sig, []string{secretB}, now); err != nil {
		t.Fatalf("VerifyEvent against the second v1 in the header: %v", err)
	}
}

func TestVerifyEvent_MalformedSignatureHeader(t *testing.T) {
	secret := "whsec_test"
	now := time.Unix(1700000100, 0)
	payload := testEventPayload("evt_1", "invoice.paid", 1700000100, false)

	for _, sig := range []string{"", "garbage", "t=1700000100", "v1=abcdef"} {
		_, err := VerifyEvent(payload, sig, []string{secret}, now)
		e, ok := err.(*Error)
		if !ok || e.Code != CodeWebhookMalformedHeader {
			t.Errorf("sig %q: err = %v, want CodeWebhookMalformedHeader", sig, err)
		}
	}
}

func TestVerifyEvent_NoSecretsProvided(t *testing.T) {
	now := time.Unix(1700000100, 0)
	payload := testEventPayload("evt_1", "invoice.paid", 1700000100, false)
	sig := header(now.Unix(), sign("whsec_test", now.Unix(), payload))

	_, err := VerifyEvent(payload, sig, nil, now)
	e, ok := err.(*Error)
	if !ok || e.Code != CodeWebhookNoSecrets {
		t.Fatalf("err = %v, want CodeWebhookNoSecrets", err)
	}
}

func TestVerifyEvent_PayloadTooLarge(t *testing.T) {
	secret := "whsec_test"
	now := time.Unix(1700000100, 0)
	huge := make([]byte, maxWebhookPayloadBytes+1)
	sig := header(now.Unix(), sign(secret, now.Unix(), huge))

	_, err := VerifyEvent(huge, sig, []string{secret}, now)
	e, ok := err.(*Error)
	if !ok || e.Code != CodeWebhookPayloadTooLarge {
		t.Fatalf("err = %v, want CodeWebhookPayloadTooLarge", err)
	}
}

func TestVerifyEvent_MissingRequiredFields(t *testing.T) {
	secret := "whsec_test"
	now := time.Unix(1700000100, 0)
	cases := []string{
		`{"type":"invoice.paid","created":1700000100,"data":{"object":{"id":"x"}}}`,        // no id
		`{"id":"evt_1","created":1700000100,"data":{"object":{"id":"x"}}}`,                 // no type
		`{"id":"evt_1","type":"invoice.paid","data":{"object":{"id":"x"}}}`,                // no created
		`{"id":"evt_1","type":"invoice.paid","created":1700000100,"data":{}}`,              // no data.object
		`{"id":"evt_1","type":"invoice.paid","created":1700000100,"data":{"object":null}}`, // null object
	}
	for _, payload := range cases {
		raw := []byte(payload)
		sig := header(now.Unix(), sign(secret, now.Unix(), raw))
		_, err := VerifyEvent(raw, sig, []string{secret}, now)
		e, ok := err.(*Error)
		if !ok || e.Code != CodeWebhookInvalidEvent {
			t.Errorf("payload %s: err = %v, want CodeWebhookInvalidEvent", payload, err)
		}
	}
}

func TestVerifyEvent_UnknownSchema(t *testing.T) {
	secret := "whsec_test"
	now := time.Unix(1700000100, 0)
	raw := []byte(`not json at all`)
	sig := header(now.Unix(), sign(secret, now.Unix(), raw))

	_, err := VerifyEvent(raw, sig, []string{secret}, now)
	e, ok := err.(*Error)
	if !ok || e.Code != CodeWebhookInvalidEvent {
		t.Fatalf("err = %v, want CodeWebhookInvalidEvent", err)
	}
}
