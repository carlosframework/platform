package termfence

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	"github.com/carlosframework/platform/internal/boxid"
)

const MaxTerminationProofBytes = 2048

// ErrProofUnbound means the identity registry has no binding for either owner identifier.
var ErrProofUnbound = errors.New("ha_termination_proof_unbound")

var ErrTerminationProof = errors.New("ha_termination_proof_invalid")
var ErrOwnerNotTerminated = errors.New("ha_owner_not_terminated")

type OwnerNotTerminatedError struct {
	IID   string
	State string
}

func (e *OwnerNotTerminatedError) Error() string {
	if e.State == "running" {
		return fmt.Sprintf("%s: EC2 says %s is still running", ErrOwnerNotTerminated, e.IID)
	}
	return fmt.Sprintf("%s: EC2 says %s is %q", ErrOwnerNotTerminated, e.IID, e.State)
}

func (e *OwnerNotTerminatedError) Unwrap() error { return ErrOwnerNotTerminated }

var proofIID = regexp.MustCompile(`^i-([0-9a-f]{8}|[0-9a-f]{17})$`)
var proofAccount = regexp.MustCompile(`^[0-9]{12}$`)
var proofRegion = regexp.MustCompile(`^[a-z]{2}(-[a-z]+)+-[0-9]+$`)

// ProofIdentity can only be constructed by verifying immutable identity bytes
// and an independently supplied iid. A cache reload must verify them again.
type ProofIdentity struct {
	evidence boxid.Evidence
	bucket   string
}

func VerifyProofIdentity(v boxid.Verifier, raw []byte, expect boxid.Expect, bucket string) (ProofIdentity, error) {
	if expect.TofuInstanceID == "" || bucket == "" || strings.ContainsAny(bucket, "/\\\x00") {
		return ProofIdentity{}, ErrTerminationProof
	}
	e, err := v.Enroll(raw, expect)
	if err != nil {
		return ProofIdentity{}, err
	}
	if !proofIID.MatchString(e.Cloud.InstanceID) || !proofAccount.MatchString(e.Cloud.Account) || !proofRegion.MatchString(e.Cloud.Region) {
		return ProofIdentity{}, ErrTerminationProof
	}
	return ProofIdentity{evidence: e, bucket: bucket}, nil
}
func (b ProofIdentity) Evidence() boxid.Evidence { return b.evidence }
func (b ProofIdentity) Bucket() string           { return b.bucket }
func (b ProofIdentity) Key() string {
	return "control/terminations/v1/" + b.evidence.Cloud.Account + "/" + b.evidence.Cloud.Region + "/" + b.evidence.Cloud.InstanceID + "/" + b.evidence.RecordSHA256 + ".json"
}
func (b ProofIdentity) valid() bool {
	return b.bucket != "" && b.evidence.Cloud.Complete() && b.evidence.RecordSHA256 != ""
}
func (b ProofIdentity) cacheKey() string { return b.bucket + "/" + b.Key() }

type TerminationProof struct {
	V              int       `json:"v"`
	Account        string    `json:"account"`
	Region         string    `json:"region"`
	IID            string    `json:"iid"`
	BoxRef         string    `json:"box_ref"`
	BoxLifetime    string    `json:"box_lifetime"`
	IdentitySHA256 string    `json:"identity_sha256"`
	State          string    `json:"state"`
	Source         string    `json:"source"`
	ConfirmedAt    time.Time `json:"confirmed_at"`
	ConfirmingRef  string    `json:"confirming_box_ref"`
	ConfirmingIID  string    `json:"confirming_box_iid"`
}

type ProofStore interface {
	GetObject(context.Context, *s3.GetObjectInput, ...func(*s3.Options)) (*s3.GetObjectOutput, error)
	PutObject(context.Context, *s3.PutObjectInput, ...func(*s3.Options)) (*s3.PutObjectOutput, error)
}

// NewProofStore retains only the two S3 method values needed by proofs.
func NewProofStore(client *s3.Client) ProofStore {
	return proofStoreMethods{get: client.GetObject, put: client.PutObject}
}

type proofStoreMethods struct {
	get func(context.Context, *s3.GetObjectInput, ...func(*s3.Options)) (*s3.GetObjectOutput, error)
	put func(context.Context, *s3.PutObjectInput, ...func(*s3.Options)) (*s3.PutObjectOutput, error)
}

func (s proofStoreMethods) GetObject(ctx context.Context, in *s3.GetObjectInput, opts ...func(*s3.Options)) (*s3.GetObjectOutput, error) {
	return s.get(ctx, in, opts...)
}
func (s proofStoreMethods) PutObject(ctx context.Context, in *s3.PutObjectInput, opts ...func(*s3.Options)) (*s3.PutObjectOutput, error) {
	return s.put(ctx, in, opts...)
}

type proofResult struct {
	proof TerminationProof
	found bool
	err   error
	until time.Time
}
type proofFlight struct {
	done   chan struct{}
	result proofResult
}
type ProofCache struct {
	Now         func() time.Time
	mu          sync.Mutex
	entries     map[string]proofResult
	reads       map[string]*proofFlight
	writes      map[string]*proofFlight
	writeErrors map[string]proofResult
}

func (c *ProofCache) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}
func (c *ProofCache) cached(key string) (proofResult, bool) {
	r, ok := c.entries[key]
	return r, ok && (r.found || c.now().Before(r.until))
}

// Load validates provenance for discovery or acquire. Its result alone does not
// grant import, completion or start authority. All callers share one cache.
func (c *ProofCache) Load(ctx context.Context, api ProofStore, b ProofIdentity) (TerminationProof, bool, error) {
	if c == nil || api == nil || !b.valid() {
		return TerminationProof{}, false, ErrTerminationProof
	}
	key := b.cacheKey()
	c.mu.Lock()
	if r, ok := c.cached(key); ok {
		c.mu.Unlock()
		if r.found && r.proof.BoxRef != b.evidence.Box {
			return TerminationProof{}, false, ErrTerminationProof
		}
		return r.proof, r.found, r.err
	}
	if f := c.reads[key]; f != nil {
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return TerminationProof{}, false, ctx.Err()
		case <-f.done:
			return f.result.proof, f.result.found, f.result.err
		}
	}
	f := &proofFlight{done: make(chan struct{})}
	if c.reads == nil {
		c.reads = map[string]*proofFlight{}
	}
	c.reads[key] = f
	c.mu.Unlock()
	p, found, err := readTerminationProof(ctx, api, b)
	c.mu.Lock()
	r := proofResult{proof: p, found: found, err: err, until: c.now().Add(ConfirmNegativeTTL)}
	if old, ok := c.entries[key]; ok && old.found {
		r = old
	}
	if c.entries == nil {
		c.entries = map[string]proofResult{}
	}
	if ctx.Err() == nil {
		c.entries[key] = r
	}
	f.result = r
	delete(c.reads, key)
	close(f.done)
	c.mu.Unlock()
	return r.proof, r.found, r.err
}
func proofRequest(o *s3.Options) { o.RetryMaxAttempts = 1 }
func readTerminationProof(ctx context.Context, api ProofStore, b ProofIdentity) (TerminationProof, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := api.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(b.bucket), Key: aws.String(b.Key())}, proofRequest)
	if err != nil {
		var ae smithy.APIError
		if errors.As(err, &ae) && ae.ErrorCode() == "NoSuchKey" {
			return TerminationProof{}, false, nil
		}
		return TerminationProof{}, false, err
	}
	if out == nil || out.Body == nil {
		return TerminationProof{}, false, ErrTerminationProof
	}
	defer out.Body.Close()
	if aws.ToInt64(out.ContentLength) > MaxTerminationProofBytes {
		return TerminationProof{}, false, ErrTerminationProof
	}
	raw, err := io.ReadAll(io.LimitReader(out.Body, MaxTerminationProofBytes+1))
	if err != nil {
		return TerminationProof{}, false, err
	}
	p, err := decodeTerminationProof(raw, b)
	return p, err == nil, err
}
func decodeTerminationProof(raw []byte, b ProofIdentity) (TerminationProof, error) {
	if len(raw) > MaxTerminationProofBytes {
		return TerminationProof{}, ErrTerminationProof
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	token, err := d.Token()
	if err != nil || token != json.Delim('{') {
		return TerminationProof{}, ErrTerminationProof
	}
	seen := map[string]bool{}
	for d.More() {
		token, err = d.Token()
		if err != nil {
			return TerminationProof{}, ErrTerminationProof
		}
		name, ok := token.(string)
		if !ok || seen[name] {
			return TerminationProof{}, ErrTerminationProof
		}
		seen[name] = true
		var value json.RawMessage
		if d.Decode(&value) != nil || bytes.Equal(value, []byte("null")) {
			return TerminationProof{}, ErrTerminationProof
		}
	}
	if len(seen) != 12 {
		return TerminationProof{}, ErrTerminationProof
	}
	for _, field := range []string{"v", "account", "region", "iid", "box_ref", "box_lifetime", "identity_sha256", "state", "source", "confirmed_at", "confirming_box_ref", "confirming_box_iid"} {
		if !seen[field] {
			return TerminationProof{}, ErrTerminationProof
		}
	}
	d = json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	var p TerminationProof
	if err = d.Decode(&p); err != nil {
		return TerminationProof{}, ErrTerminationProof
	}
	if _, err = d.Token(); err != io.EOF {
		return TerminationProof{}, ErrTerminationProof
	}
	e := b.evidence
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	var stamp string
	_ = json.Unmarshal(fields["confirmed_at"], &stamp)
	if p.V != 1 || p.Account != e.Cloud.Account || p.Region != e.Cloud.Region || p.IID != e.Cloud.InstanceID || p.BoxRef != e.Box || p.BoxLifetime != e.RecordSHA256 || p.IdentitySHA256 != e.RecordSHA256 || p.State != "terminated" || p.Source != "ec2-describe" || p.ConfirmedAt.IsZero() || !strings.HasSuffix(stamp, "Z") || !boxid.ValidBox(p.ConfirmingRef) || !proofIID.MatchString(p.ConfirmingIID) || p.ConfirmingIID == p.IID {
		return TerminationProof{}, ErrTerminationProof
	}
	return p, nil
}

// PersistTermination is the sole writer. It uses the confirmer's retained
// Describe observation, including its original time, never a caller's boolean.
func (c *Confirmer) PersistTermination(ctx context.Context, api ProofStore, b ProofIdentity, selfRef string, cache *ProofCache) (TerminationProof, error) {
	if cache == nil || api == nil || !b.valid() || !boxid.ValidBox(selfRef) || c.Self == nil {
		return TerminationProof{}, ErrTerminationProof
	}
	self := c.Self()
	e := b.evidence
	if !self.Complete() || !proofIID.MatchString(self.InstanceID) || self.Account != e.Cloud.Account || self.Region != e.Cloud.Region || self.InstanceID == e.Cloud.InstanceID {
		return TerminationProof{}, ErrTerminationProof
	}
	key := b.cacheKey()
	cache.mu.Lock()
	if r, ok := cache.cached(key); ok && r.found {
		cache.mu.Unlock()
		if r.proof.BoxRef != e.Box {
			return TerminationProof{}, ErrTerminationProof
		}
		return r.proof, nil
	}
	if failure, ok := cache.writeErrors[key]; ok && cache.now().Before(failure.until) {
		cache.mu.Unlock()
		return TerminationProof{}, failure.err
	}
	if f := cache.writes[key]; f != nil {
		cache.mu.Unlock()
		select {
		case <-ctx.Done():
			return TerminationProof{}, ctx.Err()
		case <-f.done:
			return f.result.proof, f.result.err
		}
	}
	f := &proofFlight{done: make(chan struct{})}
	if cache.writes == nil {
		cache.writes = map[string]*proofFlight{}
	}
	cache.writes[key] = f
	cache.mu.Unlock()
	p, err := c.persistTermination(ctx, api, b, selfRef, self)
	cache.mu.Lock()
	r := proofResult{proof: p, found: err == nil, err: err}
	if err == nil {
		if cache.entries == nil {
			cache.entries = map[string]proofResult{}
		}
		cache.entries[key] = r
		delete(cache.writeErrors, key)
	} else if ctx.Err() == nil {
		if cache.writeErrors == nil {
			cache.writeErrors = map[string]proofResult{}
		}
		r.until = cache.now().Add(ConfirmNegativeTTL)
		cache.writeErrors[key] = r
	}
	f.result = r
	delete(cache.writes, key)
	close(f.done)
	cache.mu.Unlock()
	return p, err
}
func (c *Confirmer) persistTermination(ctx context.Context, api ProofStore, b ProofIdentity, selfRef string, self boxid.Cloud) (TerminationProof, error) {
	e := b.evidence
	yes, err := c.terminated(ctx, e.Cloud.InstanceID)
	if err != nil {
		return TerminationProof{}, err
	}
	c.mu.Lock()
	observation := c.cache[e.Cloud.InstanceID]
	c.mu.Unlock()
	if !yes {
		o := observation.observation
		if !observation.observedAt.IsZero() && o.Via == ViaDescribe && o.Found && o.InstanceID == e.Cloud.InstanceID && o.Account == self.Account && o.Region == self.Region && o.State != "" && o.State != stateTerminated {
			return TerminationProof{}, &OwnerNotTerminatedError{IID: o.InstanceID, State: o.State}
		}
		return TerminationProof{}, ErrTerminationProof
	}
	if !observation.yes || observation.observedAt.IsZero() || SameAccountTerminated(self, e.Cloud.InstanceID, observation.observation) != nil {
		return TerminationProof{}, ErrTerminationProof
	}
	p := TerminationProof{V: 1, Account: e.Cloud.Account, Region: e.Cloud.Region, IID: e.Cloud.InstanceID, BoxRef: e.Box, BoxLifetime: e.RecordSHA256, IdentitySHA256: e.RecordSHA256, State: "terminated", Source: "ec2-describe", ConfirmedAt: observation.observedAt.UTC(), ConfirmingRef: selfRef, ConfirmingIID: self.InstanceID}
	raw, err := json.Marshal(p)
	if err != nil {
		return TerminationProof{}, err
	}
	if _, err = decodeTerminationProof(raw, b); err != nil {
		return TerminationProof{}, err
	}
	putCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	_, err = api.PutObject(putCtx, &s3.PutObjectInput{Bucket: aws.String(b.bucket), Key: aws.String(b.Key()), Body: bytes.NewReader(raw), IfNoneMatch: aws.String("*"), ContentType: aws.String("application/json")}, proofRequest)
	cancel()
	if err == nil {
		return p, nil
	}
	// A conflict or ambiguous failed response may have stored another receiver's
	// exact incarnation. It must be read and validated, never overwritten.
	existing, found, readErr := readTerminationProof(ctx, api, b)
	if readErr == nil && found {
		return existing, nil
	}
	return TerminationProof{}, errors.Join(err, readErr)
}
