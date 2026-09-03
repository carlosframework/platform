package objstore

import (
	"context"
	"fmt"
	"sync"
)

// MemUser is the in-memory fake's view of an IAM principal: its ARN and its
// live access keys (id -> secret). Exported so tests in this package can
// assert on p.Users["u1"].Keys directly.
type MemUser struct {
	ARN  string
	Keys map[string]string
}

// MemProvisioner is an in-memory Provisioner for walk tests: no AWS, no
// network, deterministic key ids. It stays in this package (internal) —
// nothing outside objstore needs to reach into its state.
type MemProvisioner struct {
	mu      sync.Mutex
	region  string
	nextKey int

	// Buckets maps bucket name -> object key -> body.
	Buckets map[string]map[string][]byte
	// Users maps user name -> MemUser.
	Users map[string]MemUser
	// FailNext, keyed by method name, is consumed one-shot: the next call
	// to that method fails with the given error, then the map entry is
	// gone and subsequent calls succeed normally.
	FailNext map[string]error
	// MintSecret, when non-empty, is the secret every MintKey hands back
	// instead of a generated one — the seam for testing what a walk does
	// with a secret it cannot deliver (a real backend picks the bytes, so
	// a walk must not assume they are renderable).
	MintSecret string
}

// NewMemProvisioner returns an empty fake that answers region for every
// EnsureBucket call.
func NewMemProvisioner(region string) *MemProvisioner {
	return &MemProvisioner{
		region:   region,
		Buckets:  map[string]map[string][]byte{},
		Users:    map[string]MemUser{},
		FailNext: map[string]error{},
	}
}

// takeFailure consumes and returns FailNext[method], if any, under the
// caller's lock. Consumption happens before any state change so a failed
// call leaves state untouched.
func (p *MemProvisioner) takeFailure(method string) error {
	if err, ok := p.FailNext[method]; ok {
		delete(p.FailNext, method)
		return err
	}
	return nil
}

func (p *MemProvisioner) EnsureBucket(ctx context.Context, name string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.takeFailure("EnsureBucket"); err != nil {
		return "", err
	}
	if p.Buckets[name] == nil {
		p.Buckets[name] = map[string][]byte{}
	}
	return p.region, nil
}

// Capabilities: the fake stands in for a minting backend, because that is
// what the walk tests exercise. The adopt path has its own fake
// (MemAdoptProvisioner) rather than a mode switch here, so neither fake has
// to carry the other's behaviour.
func (p *MemProvisioner) Capabilities() Capabilities {
	return Capabilities{MintsKeys: true, Isolation: IsolationCredential}
}

func (p *MemProvisioner) EnsureUser(ctx context.Context, t Target) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.takeFailure("EnsureUser"); err != nil {
		return "", err
	}
	name := t.Principal
	if u, ok := p.Users[name]; ok {
		return u.ARN, nil
	}
	arn := "arn:mem:iam::user" + UserPath + name
	p.Users[name] = MemUser{ARN: arn, Keys: map[string]string{}}
	return arn, nil
}

func (p *MemProvisioner) MintKey(ctx context.Context, t Target) (string, string, error) {
	user := t.Principal
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.takeFailure("MintKey"); err != nil {
		return "", "", err
	}
	u, ok := p.Users[user]
	if !ok {
		return "", "", fmt.Errorf("objstore: mem: no such user %q", user)
	}
	p.nextKey++
	id := fmt.Sprintf("MEMKEY%d", p.nextKey)
	secret := fmt.Sprintf("MEMSEC%d", p.nextKey)
	if p.MintSecret != "" {
		secret = p.MintSecret
	}
	u.Keys[id] = secret
	return id, secret, nil
}

func (p *MemProvisioner) DeleteKey(ctx context.Context, t Target, id string) error {
	user := t.Principal
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.takeFailure("DeleteKey"); err != nil {
		return err
	}
	if u, ok := p.Users[user]; ok {
		delete(u.Keys, id)
	}
	return nil
}

func (p *MemProvisioner) ReapKeys(ctx context.Context, t Target, keep []string) error {
	user := t.Principal
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.takeFailure("ReapKeys"); err != nil {
		return err
	}
	u, ok := p.Users[user]
	if !ok {
		return nil
	}
	keepSet := make(map[string]bool, len(keep))
	for _, id := range keep {
		keepSet[id] = true
	}
	for id := range u.Keys {
		if !keepSet[id] {
			delete(u.Keys, id)
		}
	}
	return nil
}

func (p *MemProvisioner) EmptyBucket(ctx context.Context, name string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.takeFailure("EmptyBucket"); err != nil {
		return err
	}
	if b, ok := p.Buckets[name]; ok {
		for k := range b {
			delete(b, k)
		}
	}
	return nil
}

func (p *MemProvisioner) DeleteBucket(ctx context.Context, name string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.takeFailure("DeleteBucket"); err != nil {
		return err
	}
	delete(p.Buckets, name)
	return nil
}

func (p *MemProvisioner) DeleteUser(ctx context.Context, t Target) error {
	user := t.Principal
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.takeFailure("DeleteUser"); err != nil {
		return err
	}
	delete(p.Users, user)
	return nil
}

// MemAdoptProvisioner is the in-memory fake for the OTHER kind of backend:
// one with no credential API, where a grant adopts the operator's pair. It is
// a separate type rather than a flag on MemProvisioner so that a walk test
// gets a fake whose every method behaves like the backend it stands for,
// including the ones that must do nothing.
type MemAdoptProvisioner struct {
	*MemProvisioner
	// Allowed records, per bucket, the key ids that bucket answers to — the
	// in-memory stand-in for a bucket policy, and what a test asserts on to
	// see that a finish really did revoke the old key.
	Allowed map[string][]string
	// Reject, when non-nil, is what AdoptKey answers instead of admitting the
	// pair: the seam for testing a credential that cannot reach the bucket.
	Reject error
}

func NewMemAdoptProvisioner(region string) *MemAdoptProvisioner {
	return &MemAdoptProvisioner{
		MemProvisioner: NewMemProvisioner(region),
		Allowed:        map[string][]string{},
	}
}

var (
	_ Provisioner       = (*MemAdoptProvisioner)(nil)
	_ CredentialAdopter = (*MemAdoptProvisioner)(nil)
)

func (p *MemAdoptProvisioner) Capabilities() Capabilities {
	return Capabilities{MintsKeys: false, Isolation: IsolationBucketPolicy}
}

func (p *MemAdoptProvisioner) EnsureUser(ctx context.Context, t Target) (string, error) {
	if err := p.takeFailureLocked("EnsureUser"); err != nil {
		return "", err
	}
	return "bucket-policy:" + t.Bucket, nil
}

func (p *MemAdoptProvisioner) MintKey(ctx context.Context, t Target) (string, string, error) {
	return "", "", ErrCannotMint
}

func (p *MemAdoptProvisioner) AdoptKey(ctx context.Context, t Target, cred Credential) error {
	if err := p.takeFailureLocked("AdoptKey"); err != nil {
		return err
	}
	if p.Reject != nil {
		return p.Reject
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, id := range p.Allowed[t.Bucket] {
		if id == cred.AccessKeyID {
			return nil
		}
	}
	p.Allowed[t.Bucket] = append(p.Allowed[t.Bucket], cred.AccessKeyID)
	return nil
}

// DeleteKey and ReapKeys edit the allow-list rather than deleting anything:
// the real backend cannot delete a key it did not create either.
func (p *MemAdoptProvisioner) DeleteKey(ctx context.Context, t Target, id string) error {
	if err := p.takeFailureLocked("DeleteKey"); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var next []string
	for _, k := range p.Allowed[t.Bucket] {
		if k != id {
			next = append(next, k)
		}
	}
	p.Allowed[t.Bucket] = next
	return nil
}

func (p *MemAdoptProvisioner) ReapKeys(ctx context.Context, t Target, keep []string) error {
	if err := p.takeFailureLocked("ReapKeys"); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	var next []string
	for _, k := range p.Allowed[t.Bucket] {
		for _, keeper := range keep {
			if k == keeper {
				next = append(next, k)
				break
			}
		}
	}
	p.Allowed[t.Bucket] = next
	return nil
}

func (p *MemAdoptProvisioner) DeleteUser(ctx context.Context, t Target) error {
	if err := p.takeFailureLocked("DeleteUser"); err != nil {
		return err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.Allowed, t.Bucket)
	return nil
}

// takeFailureLocked is takeFailure with the lock taken around it, for the
// adopt fake's methods, which take the lock later than MemProvisioner's do.
func (p *MemProvisioner) takeFailureLocked(method string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.takeFailure(method)
}
