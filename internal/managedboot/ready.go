package managedboot

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"time"
)

// ReadyKind separates the ready record from every other payload the
// console's release key signs (channel pointers, production flags, door
// keys): strict decoding plus this kind refuses all of them.
const ReadyKind = "managed-ready"

// MaxReadyBytes bounds a signed ready object on every reader; the real
// object is about 300 bytes.
const MaxReadyBytes = 4096

// ReadyRecord is the console's signed statement that one box of one fleet,
// launched by one operation, passed its readiness checks at ReadyAt.
type ReadyRecord struct {
	Schema  int       `json:"schema"`
	Kind    string    `json:"kind"`
	Fleet   string    `json:"fleet"`
	Label   string    `json:"label"`
	Op      string    `json:"op"`
	ReadyAt time.Time `json:"ready_at"`
}

// readyWrapper is the release package's {payload, sig} wire convention:
// the signature covers the exact base64 payload string. A scoped key's
// wrapper carries a "grant" member, which the strict decode refuses.
type readyWrapper struct {
	Payload string `json:"payload"`
	Sig     string `json:"sig"`
}

var errReady = errors.New("managedboot: invalid ready record")

func (r ReadyRecord) valid() bool {
	return r.Schema == 1 && r.Kind == ReadyKind && nameRE.MatchString(r.Fleet) && nameRE.MatchString(r.Label) &&
		opRE.MatchString(r.Op) && !r.ReadyAt.IsZero()
}

// SignReady encodes r as the signed wrapper. Ed25519 and the JSON encoding
// are deterministic, so one record always yields the same bytes: a
// re-issued create-only PUT carries identical content.
func SignReady(priv ed25519.PrivateKey, r ReadyRecord) ([]byte, error) {
	if len(priv) != ed25519.PrivateKeySize {
		return nil, errors.New("managedboot: no usable signing key for the ready record")
	}
	r.ReadyAt = r.ReadyAt.UTC()
	if !r.valid() {
		return nil, errReady
	}
	payload, err := json.Marshal(r)
	if err != nil {
		return nil, errReady
	}
	b64 := base64.StdEncoding.EncodeToString(payload)
	return json.Marshal(readyWrapper{Payload: b64, Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(b64)))})
}

// VerifyReady checks wire against pub and the box's identity: a strict
// {payload, sig} wrapper (no grant, no other member, no trailing value), a
// signature by pub itself, then a strict payload of kind ReadyKind, schema
// 1, naming want's fleet, label and operation, with a nonzero UTC ReadyAt.
func VerifyReady(pub ed25519.PublicKey, wire []byte, want Identity) (ReadyRecord, error) {
	if len(pub) != ed25519.PublicKeySize || len(wire) > MaxReadyBytes {
		return ReadyRecord{}, errReady
	}
	var w readyWrapper
	if !strictDecode(wire, &w) {
		return ReadyRecord{}, errReady
	}
	sig, err := base64.StdEncoding.DecodeString(w.Sig)
	if err != nil || len(sig) != ed25519.SignatureSize || !ed25519.Verify(pub, []byte(w.Payload), sig) {
		return ReadyRecord{}, errors.New("managedboot: ready record signature does not verify")
	}
	payload, err := base64.StdEncoding.DecodeString(w.Payload)
	if err != nil {
		return ReadyRecord{}, errReady
	}
	var r ReadyRecord
	if !strictDecode(payload, &r) || !r.valid() || r.ReadyAt.Location() != time.UTC {
		return ReadyRecord{}, errReady
	}
	if r.Fleet != want.Fleet || r.Label != want.Label || r.Op != want.Op {
		return ReadyRecord{}, errors.New("managedboot: ready record names another box")
	}
	return r, nil
}

// strictDecode decodes exactly one JSON value with no unknown member and
// nothing after it.
func strictDecode(b []byte, v any) bool {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if dec.Decode(v) != nil {
		return false
	}
	var extra any
	return dec.Decode(&extra) == io.EOF
}
