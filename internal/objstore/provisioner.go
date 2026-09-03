package objstore

import (
	"context"
	"errors"
)

// Provisioner is the backend seam (§3): everything the console needs a
// backend to do, and nothing an app ever calls. Every method is idempotent —
// "already exists" and "already gone" are successes — because every walk
// that drives one must be re-runnable after a half-failure (§5).
//
// It falls in two halves, and the split is the whole reason CARLOS can grant
// stores outside AWS. The BUCKET half is plain S3 and identical everywhere: a
// bucket is created, emptied and deleted the same way on AWS, Hetzner, Linode
// and Backblaze, so every backend in this package shares one implementation
// (s3Buckets, s3bucket.go). The CREDENTIAL half is where the providers
// actually differ — IAM users on AWS, account-level scoped keys on Linode and
// B2, and on Hetzner no credential API at all — so it is the only half a new
// backend has to write.
//
// Capabilities is what makes the second half's variation legible instead of
// silent: a backend that cannot mint says so, and the walks branch on that
// answer rather than discovering it as a failure deep inside a grant.
type Provisioner interface {
	// Capabilities reports what this backend can do for itself. Constant for
	// the life of the Provisioner — it describes the provider, not the state
	// of any one store — so a caller may read it before deciding to act.
	Capabilities() Capabilities

	// ---- bucket half: plain S3, the same on every backend --------------

	// EnsureBucket creates the bucket if absent and answers its region.
	EnsureBucket(ctx context.Context, name string) (region string, err error)
	// EmptyBucket deletes every object; paginated and resumable.
	EmptyBucket(ctx context.Context, name string) error
	DeleteBucket(ctx context.Context, name string) error

	// ---- credential half: where the providers differ -------------------

	// EnsureUser creates the credential principal if absent, confined to
	// exactly the target's bucket (list on it; get/put/delete under it). A
	// backend with no principal to create — Linode and B2 scope the key
	// rather than an owner, and the s3 backend scopes the bucket rather than
	// either — answers a stable reference naming what it will scope instead,
	// since the record keeps that string and `store status` shows it.
	EnsureUser(ctx context.Context, t Target) (ref string, err error)
	// MintKey creates a fresh credential for the target.
	//
	// A backend whose Capabilities().MintsKeys is false must return
	// ErrCannotMint here; the walks check the capability first and never
	// reach this call, so a return of anything else is a backend lying about
	// itself.
	MintKey(ctx context.Context, t Target) (id, secret string, err error)
	DeleteKey(ctx context.Context, t Target, id string) error
	// ReapKeys deletes every access key of the target NOT named in keep. The
	// grant walk's crash-safety depends on it: a key minted before a failed
	// delivery is recorded nowhere, so only list-and-delete can find it.
	ReapKeys(ctx context.Context, t Target, keep []string) error
	// DeleteUser removes the target's keys and inline policy first.
	DeleteUser(ctx context.Context, t Target) error
}

// Target names the one store a credential-half call acts on. The two halves
// travel together because different backends key on different ones: AWS acts
// on the IAM principal and ignores the bucket (its confinement is written on
// the user), Linode and B2 need the bucket because their scope is a property
// of the KEY, and the s3 backend needs the bucket because the bucket policy
// IS the confinement. Passing both, always, is what lets one seam serve all
// four without a walk knowing which is which.
type Target struct {
	// Principal is the per-app credential owner: UserName(acct, app). Real on
	// AWS; on the backends with no user concept it is still the stable name
	// their keys are labelled with, so a key can be found again.
	Principal string
	// Bucket is the store's bucket, and is never empty on a call the walks
	// make: every one of them happens after the bucket name is resolved.
	Bucket string
}

// Capabilities reports what a backend can do for itself, so that a door can
// refuse before it spends anything and `carlos store status` can describe the
// estate a member actually has rather than the AWS-shaped one this package
// used to assume everybody had.
type Capabilities struct {
	// MintsKeys is true when the backend has a credential API this console
	// can drive — AWS IAM, Linode's object-storage keys, B2's application
	// keys. False for a store whose keys are created by a human in a web
	// console (Hetzner): there, grant and rotate need the operator to supply
	// a key pair, and the backend adopts it (CredentialAdopter) instead of
	// minting one.
	MintsKeys bool

	// Isolation names HOW a delivered credential is confined to the app's own
	// bucket. Both values are real confinement; they differ in what enforces
	// it, and therefore in what an operator has to be told.
	Isolation Isolation
}

// Isolation is the mechanism confining a store's delivered credential.
type Isolation string

const (
	// IsolationCredential: the credential itself only reaches this app's
	// bucket, because that is what it was issued for — an IAM user with an
	// inline policy naming one bucket (AWS), a key created with bucket_access
	// for one bucket (Linode), an application key created against one bucket
	// id (B2). Nothing outside the credential enforces anything, so nothing
	// outside it can be misconfigured away.
	IsolationCredential Isolation = "credential"

	// IsolationBucketPolicy: the credential is broader than the app's bucket
	// — on Hetzner an operator-created key reaches every bucket in the
	// project — and confinement comes from the OTHER direction: every bucket
	// CARLOS provisions carries a policy denying every principal but its own
	// app's key. App A's key cannot reach app B's bucket because B's bucket
	// says so.
	//
	// The honest limit, which storeIsolationNote spells out to the operator:
	// this confines CARLOS-managed buckets to each other. A bucket in the
	// same project that CARLOS did not create carries no such policy, and a
	// delivered key can still reach it. An operator putting CARLOS stores in
	// a project that holds other data should know that before they grant.
	IsolationBucketPolicy Isolation = "bucket-policy"

	// IsolationNone: nothing confines the delivered credential to this app's
	// bucket — it reaches whatever the operator's own key reaches. Only the
	// s3 backend can report it, and only when an operator has deliberately
	// set CARLOS_STORE_BUCKET_POLICY=off because their store has no usable
	// policy support. It exists so that choice is VISIBLE in `store status`
	// rather than indistinguishable from the confined case.
	IsolationNone Isolation = "none"
)

// Credential is a key pair an operator supplies at grant or rotate time for a
// backend that cannot mint its own (Capabilities.MintsKeys false). It is the
// only path by which a secret enters this package from outside; everywhere
// else the secret is something MintKey just produced.
type Credential struct {
	AccessKeyID string
	SecretKey   string
}

// CredentialAdopter is the credential half of a backend with no credential
// API. Every Provisioner whose Capabilities().MintsKeys is false MUST also
// implement it — that pairing is what the walks rely on when they branch —
// and no minting backend should.
type CredentialAdopter interface {
	// AdoptKey takes the pair an operator supplied, PROVES it can actually
	// reach bucket, and confines it there as far as the backend allows
	// (Isolation says how far that is). It replaces MintKey in the walk, and
	// it is the only step standing between "the operator pasted something"
	// and "the app is given it as its store credentials", so a pair that
	// cannot read and write the bucket must fail here rather than be
	// delivered and fail inside the app hours later.
	//
	// Idempotent like every other backend verb: adopting the same pair twice
	// is the grant walk's ordinary re-run.
	AdoptKey(ctx context.Context, t Target, cred Credential) error
}

// ErrCredentialUnchanged is a rotation handed the key the app is already
// running on. Recording it would make the record's current and pending key
// the same string, and the next finish would then revoke the live one — so a
// rotation that rotates nothing is refused rather than performed.
var ErrCredentialUnchanged = errors.New("objstore: that is the key this app is already using — a rotation needs a different one")

// ErrCannotMint is MintKey on a backend with no credential API. The walks
// check Capabilities().MintsKeys and take the adopt path instead, so this is
// the answer to a caller that reached the method anyway.
var ErrCannotMint = errors.New("objstore: this backend has no credential API — it cannot mint keys")

// ErrCredentialRequired is a grant or rotate against a non-minting backend
// with no supplied key pair. It is a REFUSAL BEFORE ANY KEY MOVES, not a
// failure partway: the walk checks it before reaping or delivering anything,
// because the repair is for a human to go and create a key in the provider's
// console, which can take minutes, and the store must be exactly as it was
// when they get back.
var ErrCredentialRequired = errors.New("objstore: this backend cannot mint keys — supply one with --access-key and --secret-key")

// ErrCredentialNotWanted is a supplied key pair aimed at a backend that mints
// its own. It is refused rather than ignored: a secret that was typed on a
// command line and sent over the wire has already been exposed, and answering
// "fine" would teach an operator a habit that is only ever a leak.
var ErrCredentialNotWanted = errors.New("objstore: this backend mints its own keys — it takes no supplied credential")

// ErrNotAdopter is a backend that reports MintsKeys false without
// implementing CredentialAdopter — a wiring bug in this package, never
// anything an operator did. It is returned rather than panicked because the
// walks it reaches are serving a live request.
var ErrNotAdopter = errors.New("objstore: backend reports it cannot mint but supplies no way to adopt a credential (bug)")
