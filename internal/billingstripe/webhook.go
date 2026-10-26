package billingstripe

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"
)

const (
	maxWebhookPayloadBytes = 1 << 20 // 1 MiB
	webhookTolerance       = 5 * time.Minute
)

const (
	CodeWebhookPayloadTooLarge   = "webhook_payload_too_large"
	CodeWebhookNoSecrets         = "webhook_no_secrets"
	CodeWebhookMalformedHeader   = "webhook_malformed_signature_header"
	CodeWebhookSignatureMismatch = "webhook_signature_mismatch"
	CodeWebhookOutOfTolerance    = "webhook_timestamp_out_of_tolerance"
	CodeWebhookInvalidEvent      = "webhook_invalid_event"
)

// Event is the minimal envelope this package trusts. Object is left
// undecoded: this package does not interpret event payloads, persist them,
// or grant entitlement — it only proves the delivery is authentic. Stripe
// does not guarantee delivery order, so a caller must never treat Created
// as a sequence number; reconcile state by calling GetSubscription for the
// event's subscription, not by trusting whichever event arrived last.
type Event struct {
	ID       string
	Type     string
	Created  time.Time
	LiveMode bool
	Object   json.RawMessage
}

// VerifyEvent authenticates a Stripe webhook delivery against the
// Stripe-Signature header and decodes its envelope. It tries every secret
// in secrets against every v1 signature present in the header, so a secret
// rotation window (old and new secret both valid) and a header carrying
// more than one v1 both work without the caller branching on which secret
// is "current". now is passed in, not read from time.Now, so tolerance
// checks are deterministic in tests.
//
// This function has no side effects: it does not write raw anywhere, does
// not cache, does not dedupe a replay. A caller that must not process the
// same event twice needs its own idempotency store keyed on Event.ID; that
// is a policy decision this package does not make for it.
func VerifyEvent(raw []byte, signature string, secrets []string, now time.Time) (Event, error) {
	if len(raw) > maxWebhookPayloadBytes {
		return Event{}, &Error{Code: CodeWebhookPayloadTooLarge}
	}
	hasSecret := false
	for _, s := range secrets {
		if s != "" {
			hasSecret = true
			break
		}
	}
	if !hasSecret {
		return Event{}, &Error{Code: CodeWebhookNoSecrets}
	}

	ts, v1s, err := parseSignatureHeader(signature)
	if err != nil {
		return Event{}, err
	}

	if !signatureMatches(ts, raw, v1s, secrets) {
		return Event{}, &Error{Code: CodeWebhookSignatureMismatch}
	}

	tsUnix, err := strconv.ParseInt(ts, 10, 64)
	if err != nil {
		return Event{}, &Error{Code: CodeWebhookMalformedHeader}
	}
	eventTime := time.Unix(tsUnix, 0)
	if eventTime.Before(now.Add(-webhookTolerance)) || eventTime.After(now.Add(webhookTolerance)) {
		return Event{}, &Error{Code: CodeWebhookOutOfTolerance}
	}

	var env struct {
		ID       string `json:"id"`
		Type     string `json:"type"`
		Created  int64  `json:"created"`
		LiveMode *bool  `json:"livemode"`
		Data     struct {
			Object json.RawMessage `json:"object"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return Event{}, &Error{Code: CodeWebhookInvalidEvent}
	}
	if !validID(env.ID) || env.Type == "" || env.Created <= 0 || env.LiveMode == nil || len(env.Data.Object) < 2 || env.Data.Object[0] != '{' {
		return Event{}, &Error{Code: CodeWebhookInvalidEvent}
	}

	return Event{
		ID:       env.ID,
		Type:     env.Type,
		Created:  time.Unix(env.Created, 0).UTC(),
		LiveMode: *env.LiveMode,
		Object:   env.Data.Object,
	}, nil
}

// signatureMatches tries every (secret, v1) pair with a constant-time
// comparison per pair. Which pair matched is not reported back — only
// whether one did — so a caller (or a timing attacker probing this
// function) learns nothing about which of several rotating secrets is live.
func signatureMatches(ts string, raw []byte, v1s, secrets []string) bool {
	signedPayload := ts + "." + string(raw)
	matched := false
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(signedPayload))
		expected := mac.Sum(nil)
		for _, v1 := range v1s {
			got, err := hex.DecodeString(v1)
			if err != nil {
				continue
			}
			if hmac.Equal(expected, got) {
				matched = true
			}
		}
	}
	return matched
}

// parseSignatureHeader reads Stripe's "t=<unix>,v1=<hex>[,v1=<hex>...]"
// form. Extra or unknown key=value pairs (e.g. a deprecated "v0") are
// ignored rather than rejected, since Stripe controls that format and may
// add fields; a missing timestamp or v1 signature is refused.
func parseSignatureHeader(signature string) (ts string, v1s []string, err error) {
	for _, part := range strings.Split(signature, ",") {
		kv := strings.SplitN(strings.TrimSpace(part), "=", 2)
		if len(kv) != 2 {
			continue
		}
		switch kv[0] {
		case "t":
			if ts != "" {
				return "", nil, &Error{Code: CodeWebhookMalformedHeader}
			}
			ts = kv[1]
		case "v1":
			v1s = append(v1s, kv[1])
		}
	}
	if ts == "" || len(v1s) == 0 {
		return "", nil, &Error{Code: CodeWebhookMalformedHeader}
	}
	return ts, v1s, nil
}
