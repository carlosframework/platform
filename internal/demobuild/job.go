package demobuild

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/registry"
)

const (
	QueueLimit   = 16
	PickupWindow = 30 * time.Second
	BuildWindow  = 180 * time.Second
	ClockSkew    = 5 * time.Second
	ResultGrace  = 15 * time.Second
	MaxJobWire   = 8192
	jobDomain    = "carlos demo-build v1\n"
)

var ErrJob = errors.New("demo-build: invalid or expired job")

type Job struct {
	ID           string    `json:"id"`
	DemoID       string    `json:"demo_id"`
	Account      string    `json:"account"`
	App          string    `json:"app"`
	Host         string    `json:"host"`
	Lifetime     string    `json:"lifetime"`
	Fleet        string    `json:"fleet"`
	Box          string    `json:"box"`
	SourceSHA256 string    `json:"source_sha256"`
	BundleSHA256 string    `json:"bundle_sha256"`
	Generation   uint64    `json:"generation"`
	Attempt      uint32    `json:"attempt"`
	Deadline     time.Time `json:"deadline"`
}

type Result struct {
	JobID                string       `json:"job_id"`
	Attempt              uint32       `json:"attempt"`
	SourceSHA256         string       `json:"source_sha256"`
	BundleSHA256         string       `json:"bundle_sha256"`
	BinaryPath           string       `json:"-"`
	BinarySHA256         string       `json:"binary_sha256"`
	BinarySize           int64        `json:"binary_size"`
	Diagnostics          []Diagnostic `json:"diagnostics"`
	DiagnosticsTruncated bool         `json:"diagnostics_truncated,omitempty"`
}

func NewJobID() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

func ValidJobID(id string) bool {
	b, err := base64.RawURLEncoding.Strict().DecodeString(id)
	return err == nil && len(b) == 32 && base64.RawURLEncoding.EncodeToString(b) == id
}

func ValidDigest(s string) bool {
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == 32 && hex.EncodeToString(b) == s
}

func (j Job) validate() error {
	d := demo.Descriptor{ID: j.DemoID, Host: j.Host, Lifetime: j.Lifetime, ExpiresAt: j.Deadline.Unix()}
	if !ValidJobID(j.ID) || demo.ValidateBinding(d, j.Account, j.App, j.Host, j.Lifetime, j.Fleet) != nil ||
		!registry.ValidTunnelName(j.Box) || !ValidDigest(j.SourceSHA256) || !ValidDigest(j.BundleSHA256) ||
		j.Generation == 0 || j.Attempt == 0 || j.Deadline.IsZero() || len(j.Lifetime) > 128 || strings.ContainsAny(j.Lifetime, "/\\\x00") {
		return ErrJob
	}
	return nil
}

type signedJob struct {
	Payload string `json:"payload"`
	Sig     string `json:"sig"`
}

func SignJob(priv ed25519.PrivateKey, j Job) ([]byte, error) {
	if len(priv) != ed25519.PrivateKeySize || j.validate() != nil {
		return nil, ErrJob
	}
	b, err := json.Marshal(j)
	if err != nil {
		return nil, err
	}
	p := base64.StdEncoding.EncodeToString(b)
	return json.Marshal(signedJob{Payload: p, Sig: base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(jobDomain+p)))})
}

func VerifyJob(pub ed25519.PublicKey, wire []byte, now time.Time) (Job, error) {
	var envelope signedJob
	if len(pub) != ed25519.PublicKeySize || len(wire) > MaxJobWire || strictJobJSON(wire, &envelope) != nil {
		return Job{}, ErrJob
	}
	sig, err := base64.StdEncoding.Strict().DecodeString(envelope.Sig)
	if err != nil || !ed25519.Verify(pub, []byte(jobDomain+envelope.Payload), sig) {
		return Job{}, ErrJob
	}
	payload, err := base64.StdEncoding.Strict().DecodeString(envelope.Payload)
	if err != nil {
		return Job{}, ErrJob
	}
	var j Job
	if strictJobJSON(payload, &j) != nil || j.validate() != nil || !now.Before(j.Deadline) {
		return Job{}, ErrJob
	}
	return j, nil
}

func strictJobJSON(b []byte, v any) error {
	if !uniqueJSONKeys(json.NewDecoder(bytes.NewReader(b))) {
		return ErrJob
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if d.Decode(v) != nil || d.Decode(new(any)) != io.EOF {
		return ErrJob
	}
	return nil
}

// WorkerReady is reported over an authenticated box stream only after root
// verifies its bundle and isolation contract. Slots is the root build budget.
type WorkerReady struct {
	MovedCapability string `json:"movedCapability,omitempty"`
	ClaimCapability string `json:"claimCapability,omitempty"`
	ServingProbe    uint64 `json:"servingProbe,omitempty"`
	ServingAck      int64  `json:"servingAck,omitempty"`
	Capability      string `json:"capability"`
	GOARCH          string `json:"goarch"`
	BundleSHA256    string `json:"bundle_sha256"`
	Slots           int    `json:"slots"`
}

func (r WorkerReady) Valid() bool {
	return r.Capability == "anonymous-demo-v1" && r.GOARCH == "arm64" && ValidDigest(r.BundleSHA256) && r.Slots >= 1 && r.Slots <= 4
}

// BuildOutput is the bounded root builder response. The worker never executes it.
type BuildOutput struct {
	Binary               []byte       `json:"binary"`
	SHA256               string       `json:"sha256"`
	Diagnostics          []Diagnostic `json:"diagnostics"`
	DiagnosticsTruncated bool         `json:"diagnostics_truncated,omitempty"`
	// hold is this output's turn in the one-at-a-time transfer (transfer.go).
	hold *outputHold
}

// StreamMessage carries signed work or a reconciliation hint. Hints grant no
// authority: the existing pass verifies the policies and records it reads.
type StreamMessage struct {
	Moved      []byte               `json:"moved,omitempty"`
	Claim      []byte               `json:"claim,omitempty"`
	Serving    *demo.ServingControl `json:"serving,omitempty"`
	Retirement []byte               `json:"retirement,omitempty"`
	Job        []byte               `json:"job,omitempty"`
	Reconcile  bool                 `json:"reconcile,omitempty"`
}

// DecodeMessage bounds and strictly decodes transport metadata, rejecting
// duplicate keys and paths or execution options absent from the schema.
func DecodeMessage(b []byte, v any) error {
	return DecodeMessageLimit(b, v, 64*1024)
}

// DecodeMessageLimit retains strict JSON decoding for a separately bounded
// signed snapshot. Ordinary work metadata keeps DecodeMessage's smaller cap.
func DecodeMessageLimit(b []byte, v any, limit int) error {
	if limit <= 0 || len(b) > limit {
		return ErrJob
	}
	return strictJobJSON(b, v)
}

//go:embed toolchain.lock.json
var demoLockJSON string

func DefaultLock() (Lock, error) { return ReadLock(strings.NewReader(demoLockJSON)) }

func (r WorkerReady) EmptyBuild() bool {
	r.MovedCapability = ""
	r.ClaimCapability = ""
	r.ServingProbe = 0
	r.ServingAck = 0
	return r == (WorkerReady{})
}
