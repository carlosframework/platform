// The "s3" backend: any S3-compatible store whose credentials are created by
// a human rather than by an API. Hetzner Object Storage is the case that
// forced it — its S3 keys exist only in the Hetzner Console, there is no API
// to make one, and they are valid for every bucket in the project by default
// — and the same shape serves Wasabi, Scaleway, IDrive e2 and a self-hosted
// Minio nobody has given CARLOS admin credentials for.
//
// The bucket half is the shared one (s3bucket.go); everything below is the
// credential half, and it is built on the one primitive such a store does
// offer: the bucket policy. CARLOS cannot create the app's key, but it CAN
// decide which keys its own buckets answer to, so:
//
//	grant   the operator supplies a pair; this backend adds it to the app
//	        bucket's allow-list, having first PROVED the policy is enforced.
//	rotate  the operator supplies a fresh pair; it is added alongside the old
//	        one, which is exactly the two-key overlap §8 asks for.
//	finish  the old key is removed from the allow-list. It still EXISTS in the
//	        operator's project — nothing here can delete it — but it can no
//	        longer reach this app's data, which is what finish is for.
//	destroy the bucket and its policy go together.
//
// What this buys and what it does not: every bucket CARLOS provisions denies
// every principal but its own app's key and this console's, so app A's key
// cannot reach app B's bucket. A bucket in the same project that CARLOS did
// not create carries no policy of ours, and a delivered key still reaches it.
// That is the honest boundary, it is reported as Isolation, and `carlos store
// status` prints it rather than leaving an operator to assume AWS-grade
// per-credential scoping they do not have.
package objstore

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
)

// DefaultPrincipalTemplate is the plain principal spelling — the access key
// id as the user name — which Ceph RGW and Minio both accept.
//
// It is a TEMPLATE and not a constant because the spelling is genuinely
// per-provider: Hetzner scopes the user name by project, so its principals
// read arn:aws:iam:::user/p1234567:ACCESSKEY and this default would name
// nobody. Getting it wrong is not a silent failure here — buildPolicy's
// enforcement probe (AdoptKey step 2) refuses the grant when the policy it
// just wrote does not actually deny an unlisted key — but the operator still
// has to be able to say what their store expects.
const DefaultPrincipalTemplate = "arn:aws:iam:::user/{key}"

// policySid names the two statements this package owns, so a policy can be
// re-read and edited without disturbing anything an operator put there by
// hand alongside them.
const (
	allowSid = "carlos-store-allow"
	denySid  = "carlos-store-deny-others"
)

// ErrPolicyNotEnforced is a store that accepted our bucket policy and then
// ignored it: the enforcement probe reached the bucket with a key the policy
// does not list. It fails the grant rather than warning, because every
// isolation promise this backend makes rests on that policy — delivering the
// credential anyway would hand an app a key that reaches every other app's
// bucket while `store status` claimed otherwise.
var ErrPolicyNotEnforced = errors.New("objstore: this store did not enforce the bucket policy CARLOS just wrote — check CARLOS_STORE_PRINCIPAL_TEMPLATE names principals the way this provider spells them, or set CARLOS_STORE_BUCKET_POLICY=off to grant without per-bucket isolation")

// ErrSuppliedIsConsoleKey is an operator handing an app the console's own
// administrative credential. Refused on sight: that key is in every CARLOS
// bucket's allow-list by construction, so delivering it would give one app
// read/write on every other app's store, and no policy could take it back.
var ErrSuppliedIsConsoleKey = errors.New("objstore: that is this deployment's own store-admin key — an app must be given a key of its own")

// s3PolicyAPI is the bucket-policy subset of *s3.Client. Separate from s3API
// (s3bucket.go) because only this backend uses it.
type s3PolicyAPI interface {
	GetBucketPolicy(ctx context.Context, in *awss3.GetBucketPolicyInput, optFns ...func(*awss3.Options)) (*awss3.GetBucketPolicyOutput, error)
	PutBucketPolicy(ctx context.Context, in *awss3.PutBucketPolicyInput, optFns ...func(*awss3.Options)) (*awss3.PutBucketPolicyOutput, error)
}

// s3ProbeAPI is what a probe needs of a client built AS the supplied
// credential: write, read back and clean up one object.
type s3ProbeAPI interface {
	PutObject(ctx context.Context, in *awss3.PutObjectInput, optFns ...func(*awss3.Options)) (*awss3.PutObjectOutput, error)
	GetObject(ctx context.Context, in *awss3.GetObjectInput, optFns ...func(*awss3.Options)) (*awss3.GetObjectOutput, error)
	DeleteObject(ctx context.Context, in *awss3.DeleteObjectInput, optFns ...func(*awss3.Options)) (*awss3.DeleteObjectOutput, error)
}

// suppliedProvisioner implements Provisioner and CredentialAdopter for a
// store with no credential API.
type suppliedProvisioner struct {
	s3Buckets
	policy s3PolicyAPI

	// probeAs builds a client that talks to the store AS cred. A field rather
	// than a direct call so a test can exercise the two-probe sequence — the
	// part of this file most worth testing and least possible to test against
	// a live provider in CI — without a network.
	probeAs func(ctx context.Context, cred Credential) (s3ProbeAPI, error)

	// principalTemplate spells a principal for an access key id; {key} is
	// substituted.
	principalTemplate string
	// consoleKeyID is this deployment's own store-admin key, kept in every
	// allow-list so a wrong supplied key can never lock CARLOS out of a
	// bucket it has to be able to tear down.
	consoleKeyID string
	// enforcePolicy false is the operator's deliberate opt-out for a store
	// with no usable policy support: grant still works, Isolation drops to
	// none, and status says so.
	enforcePolicy bool
}

var (
	_ Provisioner       = (*suppliedProvisioner)(nil)
	_ CredentialAdopter = (*suppliedProvisioner)(nil)
)

// SuppliedConfig is the deployment configuration this backend needs beyond
// the S3 coordinates every backend takes.
type SuppliedConfig struct {
	// PrincipalTemplate spells a principal for an access key id ({key} is
	// substituted); empty takes DefaultPrincipalTemplate.
	PrincipalTemplate string
	// EnforcePolicy false grants without per-bucket isolation, deliberately.
	EnforcePolicy bool
}

// NewSuppliedProvisioner builds the "s3" backend.
//
// cfg.AccessKeyID and cfg.SecretKey are REQUIRED here, unlike every other
// backend where an empty pair means "use the ambient AWS chain". This backend
// writes a policy that denies every principal it does not name, so it has to
// know its own principal by id — a console that could not name itself would
// write a policy locking itself out of the bucket at the first grant, and the
// only repair would be a human in the provider's web console.
func NewSuppliedProvisioner(ctx context.Context, cfg S3Config, sup SuppliedConfig) (Provisioner, error) {
	if cfg.AccessKeyID == "" || cfg.SecretKey == "" {
		return nil, errors.New("objstore: the s3 backend needs this deployment's own store credentials (CARLOS_STORE_ACCESS_KEY/CARLOS_STORE_SECRET_KEY) — it writes bucket policies and must be able to name itself in them")
	}
	client, err := S3ClientFor(ctx, cfg)
	if err != nil {
		return nil, err
	}
	tmpl := sup.PrincipalTemplate
	if tmpl == "" {
		tmpl = DefaultPrincipalTemplate
	}
	if sup.EnforcePolicy && !strings.Contains(tmpl, "{key}") {
		return nil, fmt.Errorf("objstore: principal template %q has no {key} placeholder — every principal it spells would be the same one", tmpl)
	}
	return &suppliedProvisioner{
		s3Buckets: s3Buckets{s3: client, cfg: cfg},
		policy:    client,
		probeAs: func(ctx context.Context, cred Credential) (s3ProbeAPI, error) {
			return S3ClientFor(ctx, S3Config{
				Region: cfg.Region, Endpoint: cfg.Endpoint,
				AccessKeyID: cred.AccessKeyID, SecretKey: cred.SecretKey,
			})
		},
		principalTemplate: tmpl,
		consoleKeyID:      cfg.AccessKeyID,
		enforcePolicy:     sup.EnforcePolicy,
	}, nil
}

// Capabilities: no credential API, and confinement comes from the bucket
// rather than from the credential — unless the operator turned the policy off,
// in which case the delivered key is as broad as the operator made it and
// status must not pretend otherwise.
func (p *suppliedProvisioner) Capabilities() Capabilities {
	iso := IsolationNone
	if p.enforcePolicy {
		iso = IsolationBucketPolicy
	}
	return Capabilities{MintsKeys: false, Isolation: iso}
}

// EnsureUser has no principal to create: on this backend the keys already
// exist, made by a person in the provider's console. It answers a stable
// reference naming what actually confines the credential, which is the bucket
// policy — that string is what the record keeps and `store status` shows, so
// it should say where the authority lives rather than name an IAM user that
// was never created.
func (p *suppliedProvisioner) EnsureUser(ctx context.Context, t Target) (string, error) {
	if !p.enforcePolicy {
		return "operator-supplied credential (not confined to this bucket)", nil
	}
	return "bucket-policy:" + t.Bucket, nil
}

// MintKey is the method this backend exists to not have.
func (p *suppliedProvisioner) MintKey(ctx context.Context, t Target) (string, string, error) {
	return "", "", ErrCannotMint
}

// AdoptKey admits the operator's pair to bucket, in an order chosen so that
// no step can leave the estate worse than it found it:
//
//  1. The pair is refused outright if it is this console's own admin key.
//  2. The policy is written WITHOUT the new key, listing only this console
//     and whatever app keys the bucket already answers to. On a first grant
//     that is just the console; on a rotate it is the key the app is running
//     on right now, which is why a rotation never interrupts anything.
//  3. NEGATIVE PROBE: the supplied key must now be DENIED. This is the step
//     that makes the whole backend trustworthy — it proves the store actually
//     enforces what we wrote, in the one direction a wrong principal spelling
//     would silently break. A key that gets through here means the policy is
//     decorative, so the grant stops before delivering anything.
//  4. The key is added to the allow-list.
//  5. POSITIVE PROBE: the supplied key must now round-trip an object. This
//     catches the opposite spelling error — a principal form the store parses
//     but does not match — before an app is handed a credential that would
//     fail on its first upload.
//
// Steps 3 and 5 are skipped when the operator has turned the policy off; step
// 5's check then runs on its own, because "can this pair actually reach the
// bucket" is worth proving whatever the isolation story is.
//
// Idempotent: re-running over an already-admitted key rewrites the same
// allow-list (step 2 keeps existing keys, so the new key is already there and
// step 3 is skipped for it) and re-proves the round trip.
func (p *suppliedProvisioner) AdoptKey(ctx context.Context, t Target, cred Credential) error {
	bucket := t.Bucket
	if cred.AccessKeyID == p.consoleKeyID {
		return ErrSuppliedIsConsoleKey
	}
	if !p.enforcePolicy {
		return p.probeAllowed(ctx, bucket, cred)
	}
	existing, err := p.allowedKeys(ctx, bucket)
	if err != nil {
		return err
	}
	// Step 2/3 only when the key is not already admitted: re-running a grant
	// must not require the store to deny a key the app is currently using.
	if !contains(existing, cred.AccessKeyID) {
		if err := p.putAllowed(ctx, bucket, existing); err != nil {
			return err
		}
		if err := p.probeDenied(ctx, bucket, cred); err != nil {
			return err
		}
		existing = append(existing, cred.AccessKeyID)
	}
	if err := p.putAllowed(ctx, bucket, existing); err != nil {
		return err
	}
	return p.probeAllowed(ctx, bucket, cred)
}

// DeleteKey is what "retire this credential" means on a store CARLOS cannot
// delete keys in: the key is removed from the bucket's allow-list, so it can
// no longer read or write the app's data. The key itself survives in the
// operator's project — only a human in the provider's console can end that,
// and the console door says so when it answers a finish on this backend.
//
// Removing a key that is not listed is success, which is what makes
// RotateFinish's re-run and Teardown's sweep safe.
func (p *suppliedProvisioner) DeleteKey(ctx context.Context, t Target, id string) error {
	return p.reap(ctx, t, nil, id)
}

// ReapKeys is the same edit in bulk: every app key the bucket answers to,
// except those in keep, loses its access.
//
// This is the ONE place where "reap" means something different from what it
// means on a minting backend, and the difference is worth being precise
// about. On AWS a reap DELETES keys this console created, which is what makes
// a crashed grant safe to re-run. Here nothing was created, so nothing can be
// deleted — but the same call still does the thing the walks actually need
// from it, which is to make sure no key but the intended one can reach this
// app's data. A key dropped from the allow-list is as harmless to this bucket
// as a deleted one; it simply still exists elsewhere.
func (p *suppliedProvisioner) ReapKeys(ctx context.Context, t Target, keep []string) error {
	return p.reap(ctx, t, keep, "")
}

// reap rewrites the allow-list: with drop set, that one id goes (DeleteKey);
// otherwise everything not in keep goes (ReapKeys). A bucket with no policy
// of ours, or a deployment that turned policies off, has nothing to edit.
func (p *suppliedProvisioner) reap(ctx context.Context, t Target, keep []string, drop string) error {
	if !p.enforcePolicy || t.Bucket == "" {
		return nil
	}
	existing, err := p.allowedKeys(ctx, t.Bucket)
	if err != nil {
		if isNoSuchBucket(err) {
			return nil
		}
		return err
	}
	var next []string
	for _, id := range existing {
		if drop != "" {
			if id != drop {
				next = append(next, id)
			}
			continue
		}
		if contains(keep, id) {
			next = append(next, id)
		}
	}
	if len(next) == len(existing) {
		return nil
	}
	return p.putAllowed(ctx, t.Bucket, next)
}

// DeleteUser has nothing to delete: no principal was ever created, and the
// policy that did the confining dies with the bucket a step earlier in
// Teardown. The operator's key survives the store, which is correct — it is
// theirs, it predates the grant, and it may well be in use elsewhere.
func (p *suppliedProvisioner) DeleteUser(ctx context.Context, t Target) error { return nil }

// ---- policy plumbing ---------------------------------------------------

type policyPrincipal struct {
	AWS []string `json:"AWS"`
}

type bucketPolicyStatement struct {
	Sid          string           `json:"Sid,omitempty"`
	Effect       string           `json:"Effect"`
	Principal    *policyPrincipal `json:"Principal,omitempty"`
	NotPrincipal *policyPrincipal `json:"NotPrincipal,omitempty"`
	Action       []string         `json:"Action"`
	Resource     []string         `json:"Resource"`
}

type bucketPolicy struct {
	Version   string                  `json:"Version"`
	Statement []bucketPolicyStatement `json:"Statement"`
}

// principal spells one access key id the way this store names principals.
func (p *suppliedProvisioner) principal(keyID string) string {
	return strings.ReplaceAll(p.principalTemplate, "{key}", keyID)
}

// allowedKeys reads back the access key ids CARLOS's own allow statement
// lists, minus the console's own. An absent policy — or a bucket carrying
// only somebody else's statements — is an empty list, not an error: that is
// the first grant on a fresh bucket.
func (p *suppliedProvisioner) allowedKeys(ctx context.Context, bucket string) ([]string, error) {
	out, err := p.policy.GetBucketPolicy(ctx, &awss3.GetBucketPolicyInput{Bucket: aws.String(bucket)})
	if err != nil {
		// NoSuchBucketPolicy is the ordinary "nothing written yet" answer and
		// is not a typed error in the SDK.
		if errCode(err) == "NoSuchBucketPolicy" || isNoSuchBucket(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("objstore: read bucket policy for %q: %w", bucket, err)
	}
	var doc bucketPolicy
	if err := json.Unmarshal([]byte(aws.ToString(out.Policy)), &doc); err != nil {
		return nil, fmt.Errorf("objstore: parse bucket policy for %q: %w", bucket, err)
	}
	var ids []string
	for _, st := range doc.Statement {
		if st.Sid != allowSid || st.Principal == nil {
			continue
		}
		for _, arn := range st.Principal.AWS {
			if id := p.keyFromPrincipal(arn); id != "" && id != p.consoleKeyID {
				ids = append(ids, id)
			}
		}
	}
	sort.Strings(ids)
	return ids, nil
}

// keyFromPrincipal is principal() run backwards: it recovers the access key
// id from a principal ARN this console wrote, and answers "" for anything it
// did not write. Splitting on the template's own two halves means a changed
// template simply stops recognising the old form, which reads as "no keys
// listed" — a re-grant then rewrites the statement — rather than as a
// mangled id that would be put back into a policy.
func (p *suppliedProvisioner) keyFromPrincipal(arn string) string {
	pre, post, ok := strings.Cut(p.principalTemplate, "{key}")
	if !ok {
		return ""
	}
	rest, ok := strings.CutPrefix(arn, pre)
	if !ok {
		return ""
	}
	if post == "" {
		return rest
	}
	id, ok := strings.CutSuffix(rest, post)
	if !ok {
		return ""
	}
	return id
}

// putAllowed writes the two statements CARLOS owns: an Allow naming this
// console plus every app key given, and a Deny naming everyone else.
//
// The Deny is the half that does the work — an Allow alone adds nothing on a
// store where a project key already reaches every bucket — and the console's
// own key is in BOTH lists, always, so that no supplied key, however wrong,
// can produce a bucket CARLOS cannot later empty and delete.
func (p *suppliedProvisioner) putAllowed(ctx context.Context, bucket string, keyIDs []string) error {
	principals := []string{p.principal(p.consoleKeyID)}
	for _, id := range keyIDs {
		if id != p.consoleKeyID {
			principals = append(principals, p.principal(id))
		}
	}
	resources := []string{bucketARN(bucket), bucketARN(bucket) + "/*"}
	doc := bucketPolicy{
		Version: "2012-10-17",
		Statement: []bucketPolicyStatement{
			{
				Sid: allowSid, Effect: "Allow",
				Principal: &policyPrincipal{AWS: principals},
				Action:    []string{"s3:*"}, Resource: resources,
			},
			{
				Sid: denySid, Effect: "Deny",
				NotPrincipal: &policyPrincipal{AWS: principals},
				Action:       []string{"s3:*"}, Resource: resources,
			},
		},
	}
	body, err := json.Marshal(doc)
	if err != nil {
		return fmt.Errorf("objstore: marshal bucket policy for %q: %w", bucket, err)
	}
	if _, err := p.policy.PutBucketPolicy(ctx, &awss3.PutBucketPolicyInput{
		Bucket: aws.String(bucket),
		Policy: aws.String(string(body)),
	}); err != nil {
		return fmt.Errorf("objstore: write bucket policy for %q: %w", bucket, err)
	}
	return nil
}

// ---- probes ------------------------------------------------------------

// probeKey is the object a probe writes. The prefix is visibly CARLOS's so an
// operator who finds one after a crash knows what left it, and the random
// suffix keeps two concurrent grants from colliding on the same object.
func probeKey() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("objstore: probe key: %w", err)
	}
	return ".carlos-store-probe/" + hex.EncodeToString(b[:]), nil
}

// probeAllowed proves the supplied pair can actually read and write the
// bucket, by round-tripping one object and deleting it again. This is the
// check that keeps a mistyped secret from being sealed into an app's config
// and failing hours later on its first upload, where the error would surface
// as the app's bug rather than the grant's.
func (p *suppliedProvisioner) probeAllowed(ctx context.Context, bucket string, cred Credential) error {
	client, err := p.probeAs(ctx, cred)
	if err != nil {
		return err
	}
	key, err := probeKey()
	if err != nil {
		return err
	}
	const body = "carlos store probe"
	if _, err := client.PutObject(ctx, &awss3.PutObjectInput{
		Bucket: aws.String(bucket), Key: aws.String(key),
		Body: bytes.NewReader([]byte(body)),
	}); err != nil {
		return fmt.Errorf("objstore: the supplied credential could not write to %q: %w", bucket, err)
	}
	got, err := client.GetObject(ctx, &awss3.GetObjectInput{
		Bucket: aws.String(bucket), Key: aws.String(key),
	})
	if err != nil {
		return fmt.Errorf("objstore: the supplied credential could not read back from %q: %w", bucket, err)
	}
	defer got.Body.Close()
	raw, err := io.ReadAll(got.Body)
	if err != nil {
		return fmt.Errorf("objstore: reading the probe object back from %q: %w", bucket, err)
	}
	if string(raw) != body {
		return fmt.Errorf("objstore: the probe object read back from %q as %q, want %q", bucket, raw, body)
	}
	// Cleanup failing is not the grant failing: the object is 18 bytes under a
	// named prefix in the app's own bucket, and refusing a working store over
	// it would be the wrong trade.
	_, _ = client.DeleteObject(ctx, &awss3.DeleteObjectInput{
		Bucket: aws.String(bucket), Key: aws.String(key),
	})
	return nil
}

// probeDenied proves the policy CARLOS just wrote is actually enforced: a key
// the allow-list does not name must be refused. Anything other than a denial
// — a successful write, or an error that is not about access — fails the
// grant, because the isolation this backend promises is exactly this check.
func (p *suppliedProvisioner) probeDenied(ctx context.Context, bucket string, cred Credential) error {
	client, err := p.probeAs(ctx, cred)
	if err != nil {
		return err
	}
	key, err := probeKey()
	if err != nil {
		return err
	}
	_, err = client.PutObject(ctx, &awss3.PutObjectInput{
		Bucket: aws.String(bucket), Key: aws.String(key),
		Body: bytes.NewReader([]byte("carlos store enforcement probe")),
	})
	if err == nil {
		// It got through. Clean up after ourselves before refusing — the object
		// is in a bucket that is about to be handed to nobody.
		_, _ = client.DeleteObject(ctx, &awss3.DeleteObjectInput{
			Bucket: aws.String(bucket), Key: aws.String(key),
		})
		return ErrPolicyNotEnforced
	}
	switch errCode(err) {
	case "AccessDenied", "Forbidden", "AllAccessDisabled":
		return nil
	}
	return fmt.Errorf("objstore: probing whether %q denies an unlisted key gave an unexpected error (want AccessDenied): %w", bucket, err)
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}
