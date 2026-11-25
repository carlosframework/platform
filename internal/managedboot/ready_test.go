package managedboot

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func readyFixture(t *testing.T) (ed25519.PrivateKey, Identity, ReadyRecord) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(bytes.NewReader(bytes.Repeat([]byte{7}, 64)))
	if err != nil {
		t.Fatal(err)
	}
	id := Identity{Fleet: "shop", Label: "box-1", Op: "0123456789abcdef0123456789abcdef", ReleasePubkey: base64.StdEncoding.EncodeToString(pub)}
	rec := ReadyRecord{Schema: 1, Kind: ReadyKind, Fleet: id.Fleet, Label: id.Label, Op: id.Op, ReadyAt: time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)}
	return priv, id, rec
}

// signPayload wraps an arbitrary payload the way SignReady does, so the
// refusals below are about the payload, not the signature.
func signPayload(priv ed25519.PrivateKey, payload []byte, extra map[string]any) []byte {
	b64 := base64.StdEncoding.EncodeToString(payload)
	w := map[string]any{"payload": b64, "sig": base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(b64)))}
	for k, v := range extra {
		w[k] = v
	}
	out, _ := json.Marshal(w)
	return out
}

func TestManagedReadySignVerify(t *testing.T) {
	priv, id, rec := readyFixture(t)
	pub := priv.Public().(ed25519.PublicKey)
	wire, err := SignReady(priv, rec)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := SignReady(priv, ReadyRecord{Schema: 1, Kind: ReadyKind, Fleet: id.Fleet, Label: id.Label, Op: id.Op, ReadyAt: rec.ReadyAt.In(time.FixedZone("x", 3600))})
	if !bytes.Equal(wire, again) {
		t.Fatalf("signing is not deterministic:\n%s\n%s", wire, again)
	}
	got, err := VerifyReady(pub, wire, id)
	if err != nil || got != rec {
		t.Fatalf("valid record: %+v %v", got, err)
	}
	payload, _ := json.Marshal(rec)
	_, otherPriv, _ := ed25519.GenerateKey(bytes.NewReader(bytes.Repeat([]byte{9}, 64)))
	mutate := func(f func(*ReadyRecord)) []byte {
		r := rec
		f(&r)
		b, _ := json.Marshal(r)
		return signPayload(priv, b, nil)
	}
	refused := map[string][]byte{
		"unsigned":      []byte(`{"payload":"` + base64.StdEncoding.EncodeToString(payload) + `","sig":""}`),
		"wrong key":     signPayload(otherPriv, payload, nil),
		"scoped grant":  signPayload(priv, payload, map[string]any{"grant": map[string]string{"pub": "x", "sig": "y"}}),
		"trailing json": append(append([]byte(nil), wire...), []byte(` {}`)...),
		"plain record":  payload,
		"other kind":    mutate(func(r *ReadyRecord) { r.Kind = "channel-pointer" }),
		"schema 2":      mutate(func(r *ReadyRecord) { r.Schema = 2 }),
		"other fleet":   mutate(func(r *ReadyRecord) { r.Fleet = "other" }),
		"other label":   mutate(func(r *ReadyRecord) { r.Label = "box-2" }),
		"other op":      mutate(func(r *ReadyRecord) { r.Op = strings.Repeat("f", 32) }),
		"zero time":     mutate(func(r *ReadyRecord) { r.ReadyAt = time.Time{} }),
		"non-utc time":  signPayload(priv, bytes.Replace(payload, []byte(`Z"`), []byte(`+01:00"`), 1), nil),
		"unknown field": signPayload(priv, bytes.Replace(payload, []byte(`{`), []byte(`{"admitted":true,`), 1), nil),
		"pointer":       signPayload(priv, []byte(`{"schema":1,"account":"a","app":"shop","channel":"stable","version":"v1"}`), nil),
		"oversize":      signPayload(priv, append(bytes.TrimSuffix(payload, []byte("}")), []byte(`,"pad":"`+strings.Repeat("x", MaxReadyBytes)+`"}`)...), nil),
	}
	for name, w := range refused {
		if _, err := VerifyReady(pub, w, id); err == nil {
			t.Errorf("%s: verified", name)
		}
	}
	if _, err := VerifyReady(nil, wire, id); err == nil {
		t.Error("no key: verified")
	}
	if _, err := SignReady(nil, rec); err == nil {
		t.Error("nil key signed")
	}
	if _, err := SignReady(priv, ReadyRecord{Schema: 1, Kind: "other", Fleet: id.Fleet, Label: id.Label, Op: id.Op, ReadyAt: rec.ReadyAt}); err == nil {
		t.Error("other kind signed")
	}
}
