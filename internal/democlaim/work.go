package democlaim

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/registry"
)

const (
	Capability          = "anonymous-demo-claim-v1"
	workDomain          = "carlos demo claim work v1\n"
	AbortDeliveryWindow = 30 * time.Second
	MaxWorkWire         = 8192
)

var ErrWork = errors.New("DEMO-CLAIM-WORK")

type Work struct {
	ID         string          `json:"id"`
	Demo       demo.Descriptor `json:"demo"`
	Account    string          `json:"account"`
	App        string          `json:"app"`
	Fleet      string          `json:"fleet"`
	Box        string          `json:"box"`
	Generation uint64          `json:"generation"`
	Action     string          `json:"action"`
	Deadline   time.Time       `json:"deadline"`
}

// Hold has no expiry. Only a current console decision may release it.
type Hold struct {
	ID         string `json:"id"`
	Generation uint64 `json:"generation"`
}

func (w Work) valid() bool {
	if !demobuild.ValidJobID(w.ID) || demo.ValidateBinding(w.Demo, w.Account, w.App, w.Demo.Host, w.Demo.Lifetime, w.Fleet) != nil || !registry.ValidTunnelName(w.Box) || w.Generation == 0 || w.Deadline.IsZero() || w.Deadline.Unix() <= 0 || len(w.Demo.Lifetime) > 128 || strings.ContainsAny(w.Demo.Lifetime, "/\\\x00") {
		return false
	}
	switch w.Action {
	case "freeze", "export":
		return !w.Deadline.After(time.Unix(w.Demo.ExpiresAt, 0))
	case "abort":
		return true
	default:
		return false
	}
}

type signedWork struct {
	Payload string `json:"payload"`
	Sig     string `json:"sig"`
}

func SignWork(priv ed25519.PrivateKey, w Work) ([]byte, error) {
	if len(priv) != ed25519.PrivateKeySize || !w.valid() {
		return nil, ErrWork
	}
	b, err := json.Marshal(w)
	if err != nil {
		return nil, err
	}
	p := base64.StdEncoding.EncodeToString(b)
	wire, err := json.Marshal(signedWork{Payload: p, Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(workDomain+p)))})
	if len(wire) > MaxWorkWire {
		return nil, ErrWork
	}
	return wire, err
}

func VerifyWork(pub ed25519.PublicKey, wire []byte, now time.Time) (Work, error) {
	var envelope signedWork
	if len(pub) != ed25519.PublicKeySize || len(wire) > MaxWorkWire || demobuild.DecodeMessage(wire, &envelope) != nil {
		return Work{}, ErrWork
	}
	sig, err := base64.StdEncoding.Strict().DecodeString(envelope.Sig)
	if err != nil || !ed25519.Verify(pub, []byte(workDomain+envelope.Payload), sig) {
		return Work{}, ErrWork
	}
	b, err := base64.StdEncoding.Strict().DecodeString(envelope.Payload)
	var w Work
	if err != nil || demobuild.DecodeMessage(b, &w) != nil || !w.valid() || !now.Before(w.Deadline) {
		return Work{}, ErrWork
	}
	if w.Action == "abort" && w.Deadline.After(now.Add(AbortDeliveryWindow)) {
		return Work{}, ErrWork
	}
	return w, nil
}

// MatchCurrent compares the signed delivery with the console's current work.
// It is not a substitute for authenticated pickup or a local route check.
func (w Work) MatchCurrent(current Work) error {
	if !w.valid() || !current.valid() || !w.Deadline.Equal(current.Deadline) {
		return ErrWork
	}
	w.Deadline = time.Time{}
	current.Deadline = time.Time{}
	if w != current {
		return ErrWork
	}
	return nil
}
