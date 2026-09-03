package objstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
)

// fakePolicyStore is a store that actually ENFORCES the policies written to
// it. That is the whole point of the fake: the supplied backend's promise is
// not "a policy was written" but "an unlisted key is refused", and a stub
// that merely recorded PutBucketPolicy calls would pass every test in this
// file while the real thing granted the world.
//
// So the probe client it hands out consults the stored policy exactly the way
// a real store would — allow-list membership decides — and the tests below
// read as statements about behaviour rather than about call counts.
type fakePolicyStore struct {
	t *testing.T
	// policies maps bucket -> the JSON last written to it.
	policies map[string]string
	// puts counts PutBucketPolicy calls, for the one test that cares about
	// the ORDER of the two-step admit rather than only its outcome.
	puts int
	// ignorePolicy makes the fake behave like a store that accepts a policy
	// and does not enforce it — the failure ErrPolicyNotEnforced exists for.
	ignorePolicy bool
	// putErr, when set, is what PutBucketPolicy answers.
	putErr error
}

func newFakePolicyStore(t *testing.T) *fakePolicyStore {
	return &fakePolicyStore{t: t, policies: map[string]string{}}
}

func (f *fakePolicyStore) GetBucketPolicy(_ context.Context, in *awss3.GetBucketPolicyInput, _ ...func(*awss3.Options)) (*awss3.GetBucketPolicyOutput, error) {
	doc, ok := f.policies[aws.ToString(in.Bucket)]
	if !ok {
		return nil, &smithyAPIErrorStub{code: "NoSuchBucketPolicy", msg: "The bucket policy does not exist"}
	}
	return &awss3.GetBucketPolicyOutput{Policy: aws.String(doc)}, nil
}

func (f *fakePolicyStore) PutBucketPolicy(_ context.Context, in *awss3.PutBucketPolicyInput, _ ...func(*awss3.Options)) (*awss3.PutBucketPolicyOutput, error) {
	if f.putErr != nil {
		return nil, f.putErr
	}
	f.puts++
	f.policies[aws.ToString(in.Bucket)] = aws.ToString(in.Policy)
	return &awss3.PutBucketPolicyOutput{}, nil
}

// allows reports whether the policy currently on bucket would let principal
// through — the fake's enforcement, and a direct reading of the Allow
// statement this package writes.
func (f *fakePolicyStore) allows(bucket, principal string) bool {
	doc, ok := f.policies[bucket]
	if !ok {
		return true // no policy at all: a fresh bucket refuses nobody
	}
	var parsed bucketPolicy
	if err := json.Unmarshal([]byte(doc), &parsed); err != nil {
		f.t.Fatalf("fake store: policy on %q is not JSON: %v", bucket, err)
	}
	for _, st := range parsed.Statement {
		if st.Sid != allowSid || st.Principal == nil {
			continue
		}
		for _, p := range st.Principal.AWS {
			if p == principal {
				return true
			}
		}
	}
	return false
}

// fakeProbeClient is one credential's view of the fake store: every object
// call succeeds if the policy lets this key through, and answers AccessDenied
// if it does not.
type fakeProbeClient struct {
	store     *fakePolicyStore
	principal string
	objects   map[string][]byte
}

func (c *fakeProbeClient) denied(bucket string) error {
	if c.store.ignorePolicy || c.store.allows(bucket, c.principal) {
		return nil
	}
	return &smithyAPIErrorStub{code: "AccessDenied", msg: "Access Denied"}
}

func (c *fakeProbeClient) PutObject(_ context.Context, in *awss3.PutObjectInput, _ ...func(*awss3.Options)) (*awss3.PutObjectOutput, error) {
	if err := c.denied(aws.ToString(in.Bucket)); err != nil {
		return nil, err
	}
	body, err := io.ReadAll(in.Body)
	if err != nil {
		return nil, err
	}
	c.objects[aws.ToString(in.Key)] = body
	return &awss3.PutObjectOutput{}, nil
}

func (c *fakeProbeClient) GetObject(_ context.Context, in *awss3.GetObjectInput, _ ...func(*awss3.Options)) (*awss3.GetObjectOutput, error) {
	if err := c.denied(aws.ToString(in.Bucket)); err != nil {
		return nil, err
	}
	body, ok := c.objects[aws.ToString(in.Key)]
	if !ok {
		return nil, &smithyAPIErrorStub{code: "NoSuchKey", msg: "no such key"}
	}
	return &awss3.GetObjectOutput{Body: io.NopCloser(bytes.NewReader(body))}, nil
}

func (c *fakeProbeClient) DeleteObject(_ context.Context, in *awss3.DeleteObjectInput, _ ...func(*awss3.Options)) (*awss3.DeleteObjectOutput, error) {
	if err := c.denied(aws.ToString(in.Bucket)); err != nil {
		return nil, err
	}
	delete(c.objects, aws.ToString(in.Key))
	return &awss3.DeleteObjectOutput{}, nil
}

const testConsoleKey = "CONSOLEKEY"

// newTestSupplied wires a suppliedProvisioner onto the fake store. Objects
// are shared across every probe client so a write by one key is visible to
// another, which is what a single bucket is.
func newTestSupplied(t *testing.T, store *fakePolicyStore, enforce bool) *suppliedProvisioner {
	t.Helper()
	objects := map[string][]byte{}
	p := &suppliedProvisioner{
		policy:            store,
		principalTemplate: DefaultPrincipalTemplate,
		consoleKeyID:      testConsoleKey,
		enforcePolicy:     enforce,
	}
	p.probeAs = func(_ context.Context, cred Credential) (s3ProbeAPI, error) {
		return &fakeProbeClient{store: store, principal: p.principal(cred.AccessKeyID), objects: objects}, nil
	}
	return p
}

func supTarget(bucket string) Target {
	return Target{Principal: "bucket-policy:" + bucket, Bucket: bucket}
}

// AdoptKey admits the operator's pair: after it, the bucket's policy lets
// that key through and the key round-tripped an object to prove it.
func TestAdoptKeyAdmitsTheSuppliedPair(t *testing.T) {
	store := newFakePolicyStore(t)
	p := newTestSupplied(t, store, true)
	if err := p.AdoptKey(context.Background(), supTarget("b1"), Credential{"APPKEY", "s"}); err != nil {
		t.Fatalf("AdoptKey: %v", err)
	}
	if !store.allows("b1", p.principal("APPKEY")) {
		t.Fatalf("policy on b1 does not allow the adopted key: %s", store.policies["b1"])
	}
	if !store.allows("b1", p.principal(testConsoleKey)) {
		t.Fatal("policy on b1 must always allow this console's own key")
	}
}

// The bucket denies every principal it does not list. This is the property
// the whole backend rests on: app A's key must not reach app B's bucket.
func TestAdoptedKeyIsDeniedOnAnotherAppsBucket(t *testing.T) {
	store := newFakePolicyStore(t)
	p := newTestSupplied(t, store, true)
	ctx := context.Background()
	if err := p.AdoptKey(ctx, supTarget("b1"), Credential{"AKEY", "s"}); err != nil {
		t.Fatalf("AdoptKey b1: %v", err)
	}
	if err := p.AdoptKey(ctx, supTarget("b2"), Credential{"BKEY", "s"}); err != nil {
		t.Fatalf("AdoptKey b2: %v", err)
	}
	if store.allows("b2", p.principal("AKEY")) {
		t.Fatalf("app A's key reaches app B's bucket: %s", store.policies["b2"])
	}
	if store.allows("b1", p.principal("BKEY")) {
		t.Fatalf("app B's key reaches app A's bucket: %s", store.policies["b1"])
	}
}

// A store that accepts the policy and ignores it fails the grant. Without
// this check the backend would deliver a project-wide key while `store
// status` reported per-bucket isolation — the exact lie the enforcement probe
// exists to prevent.
func TestAdoptKeyRefusesAStoreThatIgnoresThePolicy(t *testing.T) {
	store := newFakePolicyStore(t)
	store.ignorePolicy = true
	p := newTestSupplied(t, store, true)
	err := p.AdoptKey(context.Background(), supTarget("b1"), Credential{"APPKEY", "s"})
	if !errors.Is(err, ErrPolicyNotEnforced) {
		t.Fatalf("AdoptKey against an unenforcing store = %v, want ErrPolicyNotEnforced", err)
	}
}

// The console's own admin key is refused as an app credential. It is in every
// CARLOS bucket's allow-list by construction, so delivering it would hand one
// app read/write on every other app's store and no policy could take it back.
func TestAdoptKeyRefusesTheConsolesOwnKey(t *testing.T) {
	store := newFakePolicyStore(t)
	p := newTestSupplied(t, store, true)
	err := p.AdoptKey(context.Background(), supTarget("b1"), Credential{testConsoleKey, "s"})
	if !errors.Is(err, ErrSuppliedIsConsoleKey) {
		t.Fatalf("AdoptKey with the console's key = %v, want ErrSuppliedIsConsoleKey", err)
	}
	if len(store.policies) != 0 {
		t.Fatal("a refused pair must not have written a policy")
	}
}

// Re-adopting a key the bucket already answers to is the grant walk's
// ordinary re-run, and must not fail — the enforcement probe would deny the
// live key, so the walk skips it for an already-admitted one.
func TestAdoptKeyIsIdempotent(t *testing.T) {
	store := newFakePolicyStore(t)
	p := newTestSupplied(t, store, true)
	ctx := context.Background()
	cred := Credential{"APPKEY", "s"}
	if err := p.AdoptKey(ctx, supTarget("b1"), cred); err != nil {
		t.Fatalf("first AdoptKey: %v", err)
	}
	if err := p.AdoptKey(ctx, supTarget("b1"), cred); err != nil {
		t.Fatalf("second AdoptKey (the walk's re-run): %v", err)
	}
	if !store.allows("b1", p.principal("APPKEY")) {
		t.Fatal("the key lost its access across a re-run")
	}
}

// A rotation admits the new key ALONGSIDE the old one — the two-key overlap
// §8 requires, so nothing running loses access at the moment of the rotate.
func TestAdoptKeyKeepsTheRunningKeyDuringARotation(t *testing.T) {
	store := newFakePolicyStore(t)
	p := newTestSupplied(t, store, true)
	ctx := context.Background()
	if err := p.AdoptKey(ctx, supTarget("b1"), Credential{"OLD", "s"}); err != nil {
		t.Fatalf("AdoptKey old: %v", err)
	}
	if err := p.AdoptKey(ctx, supTarget("b1"), Credential{"NEW", "s"}); err != nil {
		t.Fatalf("AdoptKey new: %v", err)
	}
	if !store.allows("b1", p.principal("OLD")) {
		t.Fatal("the running key lost access the moment a rotation started")
	}
	if !store.allows("b1", p.principal("NEW")) {
		t.Fatal("the rotated-to key was not admitted")
	}
}

// DeleteKey is what "finish" means here: the retired key stops reaching the
// bucket, and the live one is untouched.
func TestDeleteKeyRevokesOnlyTheNamedKey(t *testing.T) {
	store := newFakePolicyStore(t)
	p := newTestSupplied(t, store, true)
	ctx := context.Background()
	for _, id := range []string{"OLD", "NEW"} {
		if err := p.AdoptKey(ctx, supTarget("b1"), Credential{id, "s"}); err != nil {
			t.Fatalf("AdoptKey %s: %v", id, err)
		}
	}
	if err := p.DeleteKey(ctx, supTarget("b1"), "OLD"); err != nil {
		t.Fatalf("DeleteKey: %v", err)
	}
	if store.allows("b1", p.principal("OLD")) {
		t.Fatal("the retired key still reaches the bucket")
	}
	if !store.allows("b1", p.principal("NEW")) {
		t.Fatal("finishing a rotation revoked the live key")
	}
}

// Revoking a key the bucket does not list is success, which is what makes
// RotateFinish's re-run and Teardown's sweep safe.
func TestDeleteKeyAbsentIsSuccess(t *testing.T) {
	store := newFakePolicyStore(t)
	p := newTestSupplied(t, store, true)
	if err := p.DeleteKey(context.Background(), supTarget("b1"), "NEVERTHERE"); err != nil {
		t.Fatalf("DeleteKey on an unlisted key: %v", err)
	}
}

// ReapKeys keeps exactly what it is told to keep.
func TestReapKeysKeepsOnlyTheNamedKeys(t *testing.T) {
	store := newFakePolicyStore(t)
	p := newTestSupplied(t, store, true)
	ctx := context.Background()
	for _, id := range []string{"K1", "K2", "K3"} {
		if err := p.AdoptKey(ctx, supTarget("b1"), Credential{id, "s"}); err != nil {
			t.Fatalf("AdoptKey %s: %v", id, err)
		}
	}
	if err := p.ReapKeys(ctx, supTarget("b1"), []string{"K2"}); err != nil {
		t.Fatalf("ReapKeys: %v", err)
	}
	if !store.allows("b1", p.principal("K2")) {
		t.Fatal("ReapKeys dropped a key it was told to keep")
	}
	for _, gone := range []string{"K1", "K3"} {
		if store.allows("b1", p.principal(gone)) {
			t.Fatalf("%s survived the reap", gone)
		}
	}
	// The console's own key is never reapable: it is not an app key, and
	// losing it would leave a bucket this console could not tear down.
	if !store.allows("b1", p.principal(testConsoleKey)) {
		t.Fatal("ReapKeys revoked this console's own key")
	}
}

// MintKey is the method this backend exists to not have, and it says so
// rather than returning an empty pair the walk would then deliver.
func TestSuppliedMintKeyRefuses(t *testing.T) {
	p := newTestSupplied(t, newFakePolicyStore(t), true)
	if _, _, err := p.MintKey(context.Background(), supTarget("b1")); !errors.Is(err, ErrCannotMint) {
		t.Fatalf("MintKey = %v, want ErrCannotMint", err)
	}
}

// With the policy turned off the backend still PROVES the pair reaches the
// bucket — a mistyped secret must not be sealed into an app's config — but it
// writes no policy and reports the weaker isolation out loud.
func TestPolicyOffStillProvesTheCredentialWorks(t *testing.T) {
	store := newFakePolicyStore(t)
	p := newTestSupplied(t, store, false)
	if got := p.Capabilities().Isolation; got != IsolationNone {
		t.Fatalf("Isolation with the policy off = %q, want %q", got, IsolationNone)
	}
	if err := p.AdoptKey(context.Background(), supTarget("b1"), Credential{"APPKEY", "s"}); err != nil {
		t.Fatalf("AdoptKey with the policy off: %v", err)
	}
	if len(store.policies) != 0 {
		t.Fatal("the policy is off — nothing should have been written")
	}
}

// A credential that cannot reach the bucket fails the grant here rather than
// being sealed into the app's config and failing on its first upload, where
// the error would look like the app's bug.
func TestAdoptKeyRefusesACredentialThatCannotReachTheBucket(t *testing.T) {
	store := newFakePolicyStore(t)
	p := newTestSupplied(t, store, false)
	p.probeAs = func(context.Context, Credential) (s3ProbeAPI, error) {
		return &fakeProbeClient{store: store, principal: "someone-else", objects: map[string][]byte{}}, nil
	}
	// With the policy off the fake allows everything, so deny it explicitly:
	// a store that answers AccessDenied to a wrong secret is the real shape.
	store.policies["b1"] = `{"Version":"2012-10-17","Statement":[{"Sid":"carlos-store-allow","Effect":"Allow","Principal":{"AWS":["nobody"]},"Action":["s3:*"],"Resource":["arn:aws:s3:::b1"]}]}`
	err := p.AdoptKey(context.Background(), supTarget("b1"), Credential{"WRONG", "bad"})
	if err == nil || !strings.Contains(err.Error(), "could not write") {
		t.Fatalf("AdoptKey with an unusable pair = %v, want a write failure", err)
	}
}

// The principal template round-trips: a key id spelled into a principal must
// be recoverable from it, or the allow-list read back would lose members and
// every rotation would silently revoke the running key.
func TestPrincipalTemplateRoundTrips(t *testing.T) {
	for _, tmpl := range []string{
		DefaultPrincipalTemplate,
		"arn:aws:iam:::user/p1234567:{key}", // Hetzner's project-scoped form
		"{key}",
	} {
		p := &suppliedProvisioner{principalTemplate: tmpl, consoleKeyID: testConsoleKey}
		if got := p.keyFromPrincipal(p.principal("SOMEKEY")); got != "SOMEKEY" {
			t.Fatalf("template %q: round-tripped %q, want SOMEKEY", tmpl, got)
		}
	}
}

// A principal written under a DIFFERENT template reads as unrecognised rather
// than as a mangled key id: an operator who changes the template gets a
// rewritten statement on the next grant, never a policy naming a principal
// this package invented.
func TestPrincipalFromAForeignTemplateIsNotRecovered(t *testing.T) {
	p := &suppliedProvisioner{principalTemplate: "arn:aws:iam:::user/p1:{key}", consoleKeyID: testConsoleKey}
	if got := p.keyFromPrincipal("arn:aws:iam:::user/SOMEKEY"); got != "" {
		t.Fatalf("keyFromPrincipal on a foreign spelling = %q, want \"\"", got)
	}
}

// The constructor refuses a deployment that gave it no identity of its own:
// this backend writes deny-others policies, and a console that could not name
// itself would lock itself out of the first bucket it made.
func TestNewSuppliedProvisionerNeedsItsOwnCredential(t *testing.T) {
	_, err := NewSuppliedProvisioner(context.Background(), S3Config{Region: "nbg1", Endpoint: "https://x.example"}, SuppliedConfig{EnforcePolicy: true})
	if err == nil {
		t.Fatal("NewSuppliedProvisioner with no store-admin credential returned success")
	}
}

// A principal template with no {key} would spell every key as the same
// principal, which is an allow-list of one that admits everybody.
func TestNewSuppliedProvisionerRefusesATemplateWithNoPlaceholder(t *testing.T) {
	_, err := NewSuppliedProvisioner(context.Background(),
		S3Config{Region: "nbg1", Endpoint: "https://x.example", AccessKeyID: "a", SecretKey: "b"},
		SuppliedConfig{EnforcePolicy: true, PrincipalTemplate: "arn:aws:iam:::user/fixed"})
	if err == nil {
		t.Fatal("a principal template with no {key} was accepted")
	}
}
