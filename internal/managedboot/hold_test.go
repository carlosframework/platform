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

func holdFixture(t *testing.T) (ed25519.PrivateKey, Identity, HoldRecord) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(bytes.NewReader(bytes.Repeat([]byte{7}, 64)))
	if err != nil {
		t.Fatal(err)
	}
	id := Identity{Fleet: "shop", Label: "box-2", Op: strings.Repeat("a", 32), ReleasePubkey: base64.StdEncoding.EncodeToString(pub)}
	r := HoldRecord{Schema: 1, Kind: HoldKind, Fleet: id.Fleet, Label: id.Label, Op: id.Op, HoldID: strings.Repeat("b", 64),
		DrainStart: 1700000000000000000, IssuedAt: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)}
	return priv, id, r
}

// signRaw wraps any payload value the way SignHold does, with extra
// wrapper members, so a test can sign what SignHold would refuse.
func signRaw(t *testing.T, priv ed25519.PrivateKey, payload any, extra map[string]any) []byte {
	t.Helper()
	p, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	b64 := base64.StdEncoding.EncodeToString(p)
	w := map[string]any{"payload": b64, "sig": base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(b64)))}
	for k, v := range extra {
		w[k] = v
	}
	out, err := json.Marshal(w)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestHoldRecord (managed fleets 2c-lite Task 1, rule 21): the hold wire.
func TestHoldRecord(t *testing.T) {
	priv, id, rec := holdFixture(t)
	pub := priv.Public().(ed25519.PublicKey)
	wire, err := SignHold(priv, rec)
	if err != nil {
		t.Fatal(err)
	}
	if len(wire) > MaxHoldBytes {
		t.Fatalf("a real hold is %d bytes, over MaxHoldBytes", len(wire))
	}
	got, err := VerifyHold(pub, wire, id)
	if err != nil || got != rec {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	if got.Channel() != "shop/box-2" {
		t.Fatalf("Channel() = %q", got.Channel())
	}
	if peek, err := PeekHold(wire); err != nil || peek != rec {
		t.Fatalf("PeekHold: %+v %v", peek, err)
	}

	_, foreign, _ := ed25519.GenerateKey(nil)
	edit := func(f func(r *HoldRecord)) HoldRecord { r := rec; f(&r); return r }
	var wrapper map[string]string
	_ = json.Unmarshal(wire, &wrapper)
	garbled := func(sig string) []byte {
		b, _ := json.Marshal(map[string]string{"payload": wrapper["payload"], "sig": sig})
		return b
	}
	nonUTC := map[string]any{"schema": 1, "kind": HoldKind, "fleet": "shop", "label": "box-2", "op": rec.Op, "hold_id": rec.HoldID,
		"drain_start": rec.DrainStart, "issued_at": "2026-11-29T13:00:00+01:00"}
	refused := map[string][]byte{
		"another key":       signRaw(t, foreign, rec, nil),
		"garbled sig":       garbled("AAAA"),
		"missing sig":       []byte(`{"payload":"` + wrapper["payload"] + `"}`),
		"grant member":      signRaw(t, priv, rec, map[string]any{"grant": map[string]string{"pub": "x", "sig": "y"}}),
		"unknown wrapper":   signRaw(t, priv, rec, map[string]any{"x": 1}),
		"trailing":          append(append([]byte(nil), wire...), []byte(`{}`)...),
		"unknown member":    signRaw(t, priv, map[string]any{"schema": 1, "kind": HoldKind, "fleet": "shop", "label": "box-2", "op": rec.Op, "hold_id": rec.HoldID, "drain_start": rec.DrainStart, "issued_at": rec.IssuedAt, "x": 1}, nil),
		"missing member":    signRaw(t, priv, map[string]any{"schema": 1, "kind": HoldKind, "fleet": "shop", "label": "box-2", "op": rec.Op, "hold_id": rec.HoldID, "issued_at": rec.IssuedAt}, nil),
		"another fleet":     signRaw(t, priv, edit(func(r *HoldRecord) { r.Fleet = "other" }), nil),
		"another label":     signRaw(t, priv, edit(func(r *HoldRecord) { r.Label = "box-3" }), nil),
		"another op":        signRaw(t, priv, edit(func(r *HoldRecord) { r.Op = strings.Repeat("c", 32) }), nil),
		"bad hold id":       signRaw(t, priv, edit(func(r *HoldRecord) { r.HoldID = "short" }), nil),
		"drain start 0":     signRaw(t, priv, edit(func(r *HoldRecord) { r.DrainStart = 0 }), nil),
		"zero issued_at":    signRaw(t, priv, edit(func(r *HoldRecord) { r.IssuedAt = time.Time{} }), nil),
		"non-UTC issued":    signRaw(t, priv, nonUTC, nil),
		"another kind":      signRaw(t, priv, edit(func(r *HoldRecord) { r.Kind = ReadyKind }), nil),
		"schema 2":          signRaw(t, priv, edit(func(r *HoldRecord) { r.Schema = 2 }), nil),
		"over MaxHoldBytes": append(append([]byte(nil), wire...), bytes.Repeat([]byte(" "), MaxHoldBytes)...),
	}
	for name, w := range refused {
		if _, err := VerifyHold(pub, w, id); err == nil {
			t.Errorf("%s: verified", name)
		}
	}
	// The two kinds never cross.
	ready, err := SignReady(priv, ReadyRecord{Schema: 1, Kind: ReadyKind, Fleet: id.Fleet, Label: id.Label, Op: id.Op, ReadyAt: rec.IssuedAt})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := VerifyHold(pub, ready, id); err == nil {
		t.Error("a signed ready object verified as a hold")
	}
	if _, err := PeekHold(ready); err == nil {
		t.Error("a signed ready object peeked as a hold")
	}
	if _, err := VerifyReady(pub, wire, id); err == nil {
		t.Error("a hold verified as a ready object")
	}

	// The reply.
	reply := HoldReply{Fleet: "shop", Label: "box-2", Op: rec.Op, HoldID: rec.HoldID}
	raw, err := EncodeHoldReply(reply)
	if err != nil {
		t.Fatal(err)
	}
	if back, err := ParseHoldReply(raw); err != nil || back != reply {
		t.Fatalf("reply round trip: %+v %v", back, err)
	}
	for name, b := range map[string]string{
		"unknown":  `{"fleet":"shop","label":"box-2","op":"` + rec.Op + `","hold_id":"` + rec.HoldID + `","x":1}`,
		"missing":  `{"fleet":"shop","label":"box-2","op":"` + rec.Op + `"}`,
		"trailing": string(raw) + `{}`,
		"null":     `{"fleet":"shop","label":"box-2","op":"` + rec.Op + `","hold_id":null}`,
		"bad id":   `{"fleet":"shop","label":"box-2","op":"` + rec.Op + `","hold_id":"x"}`,
		"oversize": string(raw) + strings.Repeat(" ", MaxProbeReply),
	} {
		if _, err := ParseHoldReply([]byte(b)); err == nil {
			t.Errorf("reply %s: parsed", name)
		}
	}
	if !reply.Answers(rec) {
		t.Fatal("the reply does not answer its hold")
	}
	earlier := reply
	earlier.HoldID = strings.Repeat("d", 64)
	if !earlier.Answers(rec) {
		t.Fatal("a reply carrying an earlier hold's id must still answer (one-way)")
	}
	for name, f := range map[string]func(r *HoldReply){
		"fleet": func(r *HoldReply) { r.Fleet = "other" },
		"label": func(r *HoldReply) { r.Label = "box-3" },
		"op":    func(r *HoldReply) { r.Op = strings.Repeat("c", 32) },
	} {
		r := reply
		f(&r)
		if r.Answers(rec) {
			t.Errorf("a reply naming another %s answers", name)
		}
	}
	if id1, err := NewHoldID(); err != nil || !nonceRE.MatchString(id1) {
		t.Fatalf("NewHoldID: %q %v", id1, err)
	}
}
