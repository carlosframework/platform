package host

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/release"
)

// A managed box's answer to the console's readiness probe (managed fleets
// 2b-2 Task 5). The hub sends the probe down this box's own channel only
// (internal/edge's fleetprobe.go); the prober answers only a probe naming
// this box's fleet, label and op, as root recorded them in its identity.
//
// With storage asked, it proves the fleet bucket with the credentials the
// console delivered at enrolment: one create-only PUT of
// _carlos/probes/<label>/<nonce>, one GET compared byte for byte, one
// DELETE, and nothing else. It reports the access key ID of the credentials
// file (never the secret) and, whatever happened, the fingerprint of the
// secrets key the box has installed, for the console to check against what
// it delivered and registered. It runs as the carlos user, as the agent
// does, and reads /etc/carlos/credentials (root:carlos 0640), the file the
// hibernate lease uses. One probe at a time.
//
// Why static credentials, built from that file and nothing else: the
// reported key ID must be the key the requests were signed with. The SDK's
// default chain would let environment keys (including the AWS_ACCESS_KEY
// and AWS_SECRET_KEY aliases), a profile, web identity or instance metadata
// win over the file, and then storage would "pass" for a key the console
// never delivered. lease.NewStaticFilesStore signs with exactly the parsed
// pair, so no environment name needs checking, and makes one HTTP request
// per operation, so a probe is exactly three bucket requests.

// managedProbeTimeout bounds the storage challenge, inside the hub's 10 s.
const managedProbeTimeout = 8 * time.Second

// managedProbeCredentialsLimit bounds the read of the credentials file.
const managedProbeCredentialsLimit = 4 << 10

// managedProbeCleanup bounds the challenge object's DELETE, which runs even
// when the probe's own context has ended so the object is not left behind.
const managedProbeCleanup = 2 * time.Second

type managedProber struct {
	id        managedboot.Identity
	getenv    func(string) string
	open      func(context.Context, managedboot.EnrolCredentials) (release.Store, error)
	readCreds func() ([]byte, error)
	busy      sync.Mutex
	timeout   time.Duration
	// hold is the root door's hold half (2c-lite, rule 21): the join's
	// door when it has one, nil otherwise.
	hold managedHoldDoor
}

// managedProberFor is the prober for a managed box's join, or nil on a BYO
// box or one whose identity did not load: there is nobody to answer as.
func managedProberFor(j *managedJoin) *managedProber {
	if j == nil || j.id.Validate() != nil {
		return nil
	}
	p := &managedProber{id: j.id, getenv: os.Getenv, timeout: managedProbeTimeout}
	if d, ok := j.door.(managedHoldDoor); ok {
		p.hold = d
	}
	p.open = func(_ context.Context, c managedboot.EnrolCredentials) (release.Store, error) {
		bucket, region := p.getenv("CARLOS_HIBERNATE_BUCKET"), p.getenv("CARLOS_HIBERNATE_REGION")
		if bucket == "" || region == "" {
			return nil, errors.New("managed probe: host.env names no fleet bucket")
		}
		return lease.NewStaticFilesStore(bucket, region, c.ID, string(c.Secret))
	}
	p.readCreds = func() ([]byte, error) {
		f, err := os.Open(managedboot.CredentialsPath)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		return io.ReadAll(io.LimitReader(f, managedProbeCredentialsLimit))
	}
	return p
}

// managedProbeOption is the agent's edge option for the prober; nil when
// there is none.
func managedProbeOption(j *managedJoin) edge.RunOption {
	p := managedProberFor(j)
	if p == nil {
		return nil
	}
	return edge.WithManagedProbe(p)
}

// Respond implements edge.ManagedProbeResponder.
func (p *managedProber) Respond(ctx context.Context, req managedboot.ProbeRequest) (managedboot.ProbeReply, error) {
	if req.Fleet != p.id.Fleet || req.Label != p.id.Label || req.Op != p.id.Op {
		return managedboot.ProbeReply{}, edge.ErrManagedProbeNotMine
	}
	if !p.busy.TryLock() {
		return managedboot.ProbeReply{}, edge.ErrManagedProbeBusy
	}
	defer p.busy.Unlock()
	reply := managedboot.ProbeReply{Fleet: req.Fleet, Label: req.Label, Op: req.Op, Nonce: req.Nonce, SecretsKeyFP: p.installedKeyFP()}
	if req.Storage {
		reply.Storage = p.challenge(ctx, req)
	}
	return reply, nil
}

// Hold implements edge.ManagedProbeResponder's hold (managed fleets 2c-lite,
// rule 21): a hold that does not name this box's fleet, label and op is
// ErrManagedProbeNotMine and root is not asked; otherwise the unchanged
// wire goes to root's hold door, and the reply names this box and the hold
// id root committed (the first hold's). The agent never writes hold state.
func (p *managedProber) Hold(ctx context.Context, wire []byte) (managedboot.HoldReply, error) {
	h, err := managedboot.PeekHold(wire)
	if err != nil || h.Fleet != p.id.Fleet || h.Label != p.id.Label || h.Op != p.id.Op {
		return managedboot.HoldReply{}, edge.ErrManagedProbeNotMine
	}
	if p.hold == nil {
		return managedboot.HoldReply{}, errors.New("managed hold: no root door")
	}
	holdID, err := p.hold.ManagedHold(ctx, wire)
	if err != nil {
		return managedboot.HoldReply{}, err
	}
	return managedboot.HoldReply{Fleet: p.id.Fleet, Label: p.id.Label, Op: p.id.Op, HoldID: holdID}, nil
}

// installedKeyFP is the fingerprint of CARLOS_SECRETS_KEY, "" when the box
// has none or it does not parse.
func (p *managedProber) installedKeyFP() string {
	raw := strings.TrimSpace(p.getenv("CARLOS_SECRETS_KEY"))
	if raw == "" {
		return ""
	}
	priv, err := appconfig.ParsePrivateKey(raw, "CARLOS_SECRETS_KEY")
	if err != nil {
		return ""
	}
	return appconfig.KeyFingerprint(priv.PublicKey())
}

// credentials is the delivered key pair from the credentials file.
func (p *managedProber) credentials() (managedboot.EnrolCredentials, error) {
	raw, err := p.readCreds()
	if err != nil {
		return managedboot.EnrolCredentials{}, err
	}
	return managedboot.ParseCredentials(raw)
}

// challenge writes, reads back and deletes one object under the box's own
// probe prefix: three bucket calls, two when the write fails.
func (p *managedProber) challenge(ctx context.Context, req managedboot.ProbeRequest) managedboot.ProbeStorage {
	creds, err := p.credentials()
	if err != nil {
		return managedboot.ProbeStorage{Code: managedboot.ProbeNoCredentials}
	}
	id := creds.ID
	fail := func(code string) managedboot.ProbeStorage { return managedboot.ProbeStorage{KeyID: id, Code: code} }
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	s, err := p.open(ctx, creds)
	if err != nil {
		return fail(managedboot.ProbeNoBucket)
	}
	o, ok := s.(release.Opener)
	if !ok {
		return fail(managedboot.ProbeNoBucket)
	}
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return fail(managedboot.ProbePutFailed)
	}
	want := []byte(req.Nonce + ":" + hex.EncodeToString(buf))
	key := managedboot.ProbeObjectKey(p.id.Label, req.Nonce)
	if _, err := s.Put(ctx, key, want, ""); err != nil {
		return fail(managedboot.ProbePutFailed)
	}
	code := ""
	if body, _, err := o.Open(ctx, key); err != nil {
		code = managedboot.ProbeGetFailed
	} else {
		got, err := io.ReadAll(io.LimitReader(body, int64(len(want))+1))
		body.Close()
		switch {
		case err != nil:
			code = managedboot.ProbeGetFailed
		case !bytes.Equal(got, want):
			code = managedboot.ProbeMismatch
		}
	}
	// The cleanup outlives a cancelled or expired probe, on its own budget.
	cleanup, done := context.WithTimeout(context.WithoutCancel(ctx), managedProbeCleanup)
	defer done()
	if err := s.Delete(cleanup, key); err != nil && code == "" {
		code = managedboot.ProbeDeleteFailed
	}
	if code != "" {
		return fail(code)
	}
	return managedboot.ProbeStorage{OK: true, KeyID: id}
}
