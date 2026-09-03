// The grant walk (§5): the provisioning sequence every other verb trusts.
// Each numbered step is check-then-create, so the walk is re-runnable after a
// failure at any point, and the secret's ONLY landing place is the app's
// sealed config (§7) — it is delivered before it is recorded, never after.
package objstore

import (
	"context"
	"crypto/ecdh"
	"errors"
	"fmt"
	"regexp"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/release"
)

// ErrNotDeclared is a grant for an app whose member never asked for a store.
// The operator's verb never invents the declaration: the env prefix is the
// member's choice, and a store nobody declared has nowhere to be delivered.
var ErrNotDeclared = errors.New("objstore: no store is declared for this app")

// ErrEnvPrefixLocked is a re-declaration that tries to move the env prefix of
// an already-provisioned store. Renaming the delivered set would leave the
// old names in config.json holding live credentials while the app reads
// nothing — so the prefix is fixed at first provision (the console door
// raises this; the grant walk itself never re-reads a prefix choice).
var ErrEnvPrefixLocked = errors.New("objstore: store already provisioned — env prefix is fixed")

// ErrNotProvisioned is a rotation verb aimed at a store that was never
// provisioned — declared-only, granted-but-half-walked, or absent entirely.
// Rotation edits an existing credential estate; it never creates one, because
// the coordinates it reseals (bucket, region, endpoint, IAM user) come from
// the record, and there is no defensible guess for them. The caller's repair
// for this state is Grant, not a rotate.
var ErrNotProvisioned = errors.New("objstore: store is not provisioned")

// ErrNoPendingFinish is a finish with nothing to finish. Finish is the one
// destructive step in the rotation state machine — it kills a key that may
// still be in use — so it refuses rather than succeeding vacuously: a member
// who believes they just retired the old key, when in truth an earlier finish
// already did, has a different picture of the estate than the estate does.
var ErrNoPendingFinish = errors.New("objstore: no pending key to finish")

// refuseUnwantedCredential rejects a supplied key pair aimed at a backend
// that mints its own. It runs FIRST in every walk that takes one, ahead of
// even reading whether there is any work to do, because it is a statement
// about the CALLER's request rather than about the store: the secret has
// already been typed and sent, so the answer must be the same whether or not
// the walk would otherwise have done anything.
func refuseUnwantedCredential(p Provisioner, cred *Credential) error {
	if p.Capabilities().MintsKeys && cred != nil {
		return ErrCredentialNotWanted
	}
	return nil
}

// requireCredential is the other half: a backend with no credential API needs
// the operator's pair, and this is where a walk that is actually going to
// provision something says so.
//
// It runs LATE enough to skip a walk with nothing to do — re-running a grant
// over a healthy store is a no-op, and demanding a key pair for a no-op would
// make the repair command unusable as the safe idempotent thing it is — and
// EARLY enough that a walk which will act has not yet acted. Between those
// two constraints there is exactly one place, and it is before EnsureBucket.
//
// The earliness matters more here than it would on a minting backend. There,
// a failed mint is repaired by re-running the command a second later. Here the
// repair is a person opening the provider's web console and creating a key —
// minutes, in another window, possibly somebody else entirely — and the store
// must be exactly as they left it when they get back. So a walk that stops
// here has spent nothing, moved nothing, and written nothing.
func requireCredential(p Provisioner, cred *Credential) error {
	if p.Capabilities().MintsKeys {
		return nil
	}
	if cred == nil || cred.AccessKeyID == "" || cred.SecretKey == "" {
		return ErrCredentialRequired
	}
	if _, ok := p.(CredentialAdopter); !ok {
		return ErrNotAdopter
	}
	return nil
}

// keyFor produces the credential a walk is about to deliver: minted by the
// backend, or adopted from the operator when the backend has no credential
// API. requireCredential has already settled which of those applies, so the
// fork here is a branch on the same capability rather than a second policy.
//
// The adopt path returns the operator's OWN pair as the delivered one. That
// is the honest thing for it to return — nothing was created, so nothing new
// exists to hand over — and it is why the record's KeyID on such a backend
// names a key this console cannot delete, which Teardown and RotateFinish
// both have to know (and do).
func keyFor(ctx context.Context, p Provisioner, t Target, cred *Credential) (id, secret string, err error) {
	if p.Capabilities().MintsKeys {
		id, secret, err = p.MintKey(ctx, t)
		if err != nil {
			return "", "", fmt.Errorf("objstore: mint key for %s: %w", t.Principal, err)
		}
		return id, secret, nil
	}
	adopter, ok := p.(CredentialAdopter)
	if !ok {
		return "", "", ErrNotAdopter
	}
	if err := adopter.AdoptKey(ctx, t, *cred); err != nil {
		return "", "", fmt.Errorf("objstore: adopt supplied credential for %s: %w", t.Bucket, err)
	}
	return cred.AccessKeyID, cred.SecretKey, nil
}

// Deployment is the per-deployment backend configuration the walks need: who
// provisions (Backend), where (Region), an optional non-AWS Endpoint
// delivered to the app, and the prefix minted bucket names carry.
type Deployment struct {
	Backend      string
	Region       string
	Endpoint     string
	BucketPrefix string
}

// MintedBucket is the name a store gets when the deployment mints one — the
// adopt case (an existing bucket named in the grant) never comes through here.
func MintedBucket(d Deployment, acct, app string) string {
	return d.BucketPrefix + acct + "-" + app
}

// UserName is the IAM principal that owns an app's store credentials. One
// user per app: a key can be reaped or rotated without touching any other
// app, and the user's inline policy names exactly one bucket.
func UserName(acct, app string) string { return "carlos-store-" + acct + "-" + app }

// EnvDelivered reports which of the delivered variables are NOT present in
// the app's config manifest AS THIS PACKAGE WRITES THEM — an empty result
// means fully delivered. _ENDPOINT counts only when wantEndpoint (a
// deployment with no endpoint never delivers one). A manifest that does not
// exist reads as every name missing, which is what an undelivered app is.
//
// Kind is part of "present": the coordinates must be plain "env" vars and
// BOTH key halves must be "secret". A name occupied by the wrong kind counts
// as missing, because that is what it is to the app — a key half stored as a
// plaintext "env" var is a credential the app cannot use as one (and a
// coordinate stored as a sealed "secret" renders from an envelope nobody
// sealed for it). Overwriting drift like that is exactly what §7 promises a
// grant or rotate does; reading it as healthy would leave the walk refusing
// to repair the one state it exists to repair. Values are deliberately NOT
// compared: this seam answers "is the set delivered", and the walk rewrites
// every value it owns whenever it runs anyway.
//
// The grant walk's idempotence short-circuit and the console's missing-vars
// report are the same question asked twice, so they ask it here: a member who
// unsets or clobbers a delivered var must see the same "not delivered" the
// walk acts on.
func EnvDelivered(ctx context.Context, s release.Store, acct, app, prefix string, wantEndpoint bool) (missing []string, err error) {
	m, err := appconfig.Get(ctx, s, acct, app)
	if err != nil {
		return nil, err
	}
	bucket, region, endpoint, accessKey, secretKey := EnvNames(prefix)
	type wantVar struct{ name, kind string }
	want := []wantVar{{bucket, "env"}, {region, "env"}}
	if wantEndpoint {
		want = append(want, wantVar{endpoint, "env"})
	}
	want = append(want, wantVar{accessKey, "secret"}, wantVar{secretKey, "secret"})
	for _, w := range want {
		if v, ok := m.Vars[w.name]; !ok || v.Kind != w.kind {
			missing = append(missing, w.name)
		}
	}
	return missing, nil
}

// bucketNameRe is the conservative intersection of S3 bucket naming rules:
// 3-63 characters of lowercase letters, digits, dots and hyphens, starting
// and ending alphanumeric. It deliberately refuses some names AWS would take
// (uppercase and underscores are legal in some legacy us-east-1 buckets)
// rather than admit any name that is not safely embeddable.
var bucketNameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$`)

// ValidBucketName gates every bucket name this package acts on — the minted
// one and, more importantly, an operator-supplied adopt name, which is
// interpolated straight into the IAM policy ARN the credential is scoped by.
// An unchecked name there is a scope the operator did not mean to grant, so
// the rail sits in front of the walk and in front of the console door (Task
// 9 reuses this function, so the API's refusal and the walk's cannot drift).
func ValidBucketName(name string) bool { return bucketNameRe.MatchString(name) }

// GrantOpts carries the two choices an operator can make at grant time. Both
// are absent in the ordinary grant, which is why they are a struct rather
// than two more positional arguments on an already long call.
type GrantOpts struct {
	// AdoptBucket names an existing bucket to adopt instead of minting one.
	// Honoured only on the FIRST grant, since the recorded bucket is what the
	// app's data is in.
	AdoptBucket string

	// Credential is the key pair an operator supplies for a backend that has
	// no credential API of its own (Capabilities.MintsKeys false — Hetzner).
	// Nil for every minting backend, where supplying one would be a secret
	// travelling for no reason; ErrCredentialRequired when it is nil and the
	// backend needed it.
	Credential *Credential
}

// Grant provisions the declared store and delivers its credentials, in spec
// §5 order. It is idempotent: a healthy provisioned store makes a re-run a
// no-op (no fresh key, no rewrite), and an unhealthy one — a crash anywhere
// in the sequence — is repaired by walking it again.
func Grant(ctx context.Context, s release.Store, p Provisioner, d Deployment,
	sealPub *ecdh.PublicKey, acct, app, actor string, opts GrantOpts, now time.Time) (*Record, error) {
	adoptBucket := opts.AdoptBucket
	// A key pair this backend never asked for is refused before anything at
	// all, including the read: it is the caller's mistake, and the answer must
	// not depend on what the store happens to look like.
	if err := refuseUnwantedCredential(p, opts.Credential); err != nil {
		return nil, err
	}
	// 1. resolve the bucket. The grant block that records it is written a few
	// steps down, once every refusal that costs nothing has had its say.
	rec, etag, err := Get(ctx, s, acct, app)
	if err != nil {
		return nil, err
	}
	if rec == nil || rec.Declared == nil {
		return nil, ErrNotDeclared
	}
	bucket := adoptBucket
	if rec.Grant != nil && rec.Grant.Bucket != "" {
		bucket = rec.Grant.Bucket // a re-run never re-chooses the bucket
	}
	if bucket == "" {
		bucket = MintedBucket(d, acct, app)
	}
	// Before anything is created or recorded: the name is about to become the
	// IAM policy's resource ARN, so it is checked whether it was minted from a
	// deployment prefix or handed over by an operator adopting a bucket.
	if !ValidBucketName(bucket) {
		return nil, fmt.Errorf("objstore: invalid bucket name %q", bucket)
	}
	// Idempotence short-circuit: "healthy" means the record says provisioned
	// with THIS deployment's endpoint AND every delivered var is present, of
	// the right kind, in config.json. Anything less and the walk runs, because
	// a missing var means the app cannot reach its store — and an endpoint the
	// deployment has since changed or dropped means it is reaching for the
	// wrong one, which only a re-walk (which rewrites the set, and unsets
	// _ENDPOINT when there is no longer an endpoint) can put right.
	if rec.Provisioned != nil && rec.Provisioned.Endpoint == d.Endpoint {
		missing, err := EnvDelivered(ctx, s, acct, app, rec.Declared.EnvPrefix, d.Endpoint != "")
		if err != nil {
			return nil, err
		}
		if len(missing) == 0 {
			return rec, nil
		}
	}
	// Past the short-circuit, this walk is going to provision. On a backend
	// with no credential API that needs the operator's key pair, and this is
	// the last moment at which refusing costs nothing — see requireCredential.
	if err := requireCredential(p, opts.Credential); err != nil {
		return nil, err
	}
	// The grant block is written HERE: after every refusal that costs nothing,
	// and before the first backend call that costs something. Both halves of
	// that are load-bearing.
	//
	// Before EnsureBucket, because §5's ordering rule is that nothing exists
	// in a cloud account which no record names — a crash anywhere below leaves
	// a record pointing at exactly the bucket this walk was building, which is
	// what makes Teardown's "grant but no provisioned" branch able to find it.
	//
	// After the refusals, because a grant block is not free: release.PurgeApp
	// reads one as "this app still has backend estate" and refuses the
	// box-side auto-purge on the strength of it. A walk that refused before
	// creating anything must not leave that mark behind.
	if rec.Grant == nil {
		rec.Grant = &GrantBlock{Backend: d.Backend, Bucket: bucket, At: now, By: actor}
		if etag, err = Put(ctx, s, acct, app, rec, etag); err != nil {
			return nil, err
		}
	}
	// 2–3. backend resources
	region, err := p.EnsureBucket(ctx, bucket)
	if err != nil {
		return nil, fmt.Errorf("objstore: ensure bucket %s: %w", bucket, err)
	}
	user := UserName(acct, app)
	target := Target{Principal: user, Bucket: bucket}
	ref, err := p.EnsureUser(ctx, target)
	if err != nil {
		return nil, fmt.Errorf("objstore: ensure user %s: %w", user, err)
	}
	// 4. key. Reap first: reaching here means delivery is missing, so any
	// existing CURRENT key is either undelivered (its secret died with a
	// failed config write — unrecoverable) or stranded by a crash between mint
	// and record, which no record can name. Only list-and-delete finds both; a
	// pending-finish key from an old rotation is kept for its explicit finish.
	//
	// On a non-minting backend the reap is a no-op by construction and the
	// mint becomes an adopt: there is nothing this console created to be
	// stranded, because every key on such a store was made by a human in the
	// provider's own console. keyFor holds that fork in one place, so the
	// steps around it read the same on every backend.
	keep := []string(nil)
	if rec.Provisioned != nil && rec.Provisioned.PrevKeyID != "" {
		keep = append(keep, rec.Provisioned.PrevKeyID)
	}
	if err := p.ReapKeys(ctx, target, keep); err != nil {
		return nil, fmt.Errorf("objstore: reap keys for %s: %w", user, err)
	}
	id, secret, err := keyFor(ctx, p, target, opts.Credential)
	if err != nil {
		return nil, err
	}
	// 5. deliver — the secret's ONLY landing place (§7)
	if err := writeEnv(ctx, s, sealPub, acct, app, rec.Declared.EnvPrefix, bucket, region, d.Endpoint, id, secret); err != nil {
		return nil, err
	}
	// 6. record success — after the secret is recorded, never before (§5).
	// PrevKeyID carries over untouched: the reap above already removed the
	// only stale current key, and a pending-finish key from an old rotation
	// still deserves its explicit finish.
	prev := ""
	if rec.Provisioned != nil {
		prev = rec.Provisioned.PrevKeyID
	}
	rec.Provisioned = &Provisioned{Bucket: bucket, Region: region, Endpoint: d.Endpoint,
		Principal: user, PrincipalRef: ref, KeyID: id, PrevKeyID: prev, At: now}
	if _, err := Put(ctx, s, acct, app, rec, etag); err != nil {
		return nil, err
	}
	return rec, nil
}

// Rotate mints a fresh key, delivers it, and leaves the OLD key active (§8).
// That overlap is the whole point: adoption swaps a symlink, it does not
// restart processes, so at the instant the new credentials land there are
// still hosts, in-flight requests and hibernating tenants holding the old
// pair. Killing it here would break them; RotateFinish is the member's
// explicit "nothing is using it any more".
//
// The overlap runs into AWS's hard ceiling of two access keys per user, so
// the estate is a two-state machine — one live key, or one live plus one
// pending — and every step below exists to keep it there:
//
// Step one deletes a pending key from an UNFINISHED earlier rotation.
// Rotating twice without finishing is ordinary member behaviour, and the
// second rotation is itself the statement that the oldest key is done.
//
// Step two reaps every key the record does not name. A crash between mint and
// reseal (step four failing after step three) leaves a key no record can name;
// without the reap the next mint wedges at the ceiling forever, and re-running
// the walk — the platform's whole repair story — would stop working.
//
// Steps three and four mint, then reseal into the app's config. Coordinates
// come from the record: a rotation changes credentials and nothing else, so
// the bucket an app's data is in is never re-derived from a deployment that
// may have moved on.
//
// Step five records, last, as in Grant. The invariant it buys is one-way: the
// record never names a key whose secret was never delivered. A record that
// claimed the new key after a FAILED delivery would point every reader at a
// key whose secret died with the write, and the next run would reap the ONE
// key still working. The reverse gap is survivable and deliberate — after a
// successful delivery whose Put then fails, the record names the old key
// while the app already holds the new one, and both are live, so the app
// keeps working and a re-run converges.
//
// The one shape of that gap which is NOT survivable is a lost CAS: the record
// would keep naming the old key permanently, and the next rotation's reap
// would delete the delivered key the app is actually running on. So the final
// Put retries once against a re-read record — but only when that re-read still
// names the key this walk started from, i.e. no other rotation landed in
// between. A blind retry would clobber a concurrent rotate and strand ITS
// delivered key, which is the exact failure the retry exists to prevent.
// cred is the operator-supplied replacement pair on a backend with no
// credential API (Hetzner): there, "rotate" means the operator made a fresh
// key in the provider's console and is handing it over, and the two-key
// overlap below is the SAME overlap — the old key stays live until finish —
// with only the minting step swapped for an adopt. Nil on every minting
// backend, where supplying one is refused outright (refuseUnwantedCredential).
func Rotate(ctx context.Context, s release.Store, p Provisioner, sealPub *ecdh.PublicKey,
	acct, app string, cred *Credential, now time.Time) (*Record, error) {
	// Both gates at the top, before the pending-key delete in step one, which
	// is destructive. There is no idempotence short-circuit in a rotation —
	// every rotation acts — so unlike Grant there is nothing here to skip
	// ahead of, and the two checks fall together.
	if err := refuseUnwantedCredential(p, cred); err != nil {
		return nil, err
	}
	if err := requireCredential(p, cred); err != nil {
		return nil, err
	}
	rec, etag, err := Get(ctx, s, acct, app)
	if err != nil {
		return nil, err
	}
	if rec == nil || rec.Provisioned == nil {
		return nil, ErrNotProvisioned
	}
	if rec.Declared == nil {
		return nil, ErrNotDeclared // no prefix to deliver into
	}
	pr := rec.Provisioned
	target := Target{Principal: pr.Principal, Bucket: pr.Bucket}
	startKeyID := pr.KeyID // the key the app is holding, and the retry guard
	// 1. finish the pending rotation late. The reap below would collect this
	// key too, but doing it by name first keeps the intent legible and means
	// a backend that refuses the delete stops the walk here, before a mint.
	if pr.PrevKeyID != "" {
		if err := p.DeleteKey(ctx, target, pr.PrevKeyID); err != nil {
			return nil, fmt.Errorf("objstore: delete pending key %s for %s: %w", pr.PrevKeyID, pr.Principal, err)
		}
	}
	// 2. collect anything no record names — only list-and-delete finds it.
	if err := p.ReapKeys(ctx, target, []string{pr.KeyID}); err != nil {
		return nil, fmt.Errorf("objstore: reap keys for %s: %w", pr.Principal, err)
	}
	// 3. mint into the now-guaranteed free slot
	id, secret, err := keyFor(ctx, p, target, cred)
	if err != nil {
		return nil, err
	}
	// A non-minting backend can be handed the key the app is ALREADY running
	// on — an operator who pastes the current pair by mistake. Recording that
	// as a rotation would make PrevKeyID and KeyID the same string, so the
	// next finish would delete the live key. Nothing was rotated, so say so.
	if id == pr.KeyID {
		return nil, ErrCredentialUnchanged
	}
	// 4. deliver — same names, same single CAS write, same validation of the
	// credential halves before sealing (writeEnv owns that rail).
	if err := writeEnv(ctx, s, sealPub, acct, app, rec.Declared.EnvPrefix,
		pr.Bucket, pr.Region, pr.Endpoint, id, secret); err != nil {
		return nil, err
	}
	// 5. record: the key just retired from live becomes the pending one.
	pr.PrevKeyID, pr.KeyID, pr.At = pr.KeyID, id, now
	if _, err := Put(ctx, s, acct, app, rec, etag); err != nil {
		if !errors.Is(err, release.ErrCASConflict) {
			return nil, err
		}
		// Someone else wrote this record between our Get and our Put — the
		// console's declare/grant doors write the same object. Re-read and
		// try once more, carrying THEIR blocks and only our Provisioned one,
		// but only if the record still names the key we started from. If it
		// names another key, a concurrent rotation delivered a credential of
		// its own; overwriting it would strand exactly what we are protecting
		// against, so the conflict is the caller's to see.
		fresh, freshEtag, gerr := Get(ctx, s, acct, app)
		if gerr != nil {
			return nil, err
		}
		if fresh == nil || fresh.Provisioned == nil || fresh.Provisioned.KeyID != startKeyID {
			return nil, err
		}
		fresh.Provisioned = pr
		if _, perr := Put(ctx, s, acct, app, fresh, freshEtag); perr != nil {
			return nil, perr
		}
		return fresh, nil
	}
	return rec, nil
}

// RotateFinish closes the two-key window: the pending key is deleted and the
// record stops naming it. Nothing is delivered — the app has been reading the
// current key since the rotation, so there is no config change to make, and
// making one would restart nothing and risk everything.
//
// This is the only walk that destroys a credential an app might still be
// using, which is why it is a separate verb a member asks for rather than a
// timer: only the member knows every host, worker and hibernating tenant has
// picked the new pair up.
func RotateFinish(ctx context.Context, s release.Store, p Provisioner, acct, app string) (*Record, error) {
	rec, etag, err := Get(ctx, s, acct, app)
	if err != nil {
		return nil, err
	}
	if rec == nil || rec.Provisioned == nil {
		return nil, ErrNotProvisioned
	}
	pr := rec.Provisioned
	if pr.PrevKeyID == "" {
		return nil, ErrNoPendingFinish
	}
	if err := p.DeleteKey(ctx, Target{Principal: pr.Principal, Bucket: pr.Bucket}, pr.PrevKeyID); err != nil {
		return nil, fmt.Errorf("objstore: delete pending key %s for %s: %w", pr.PrevKeyID, pr.Principal, err)
	}
	// Recorded after the delete: a record that forgot the key before the
	// backend did would strand a live credential nothing names, which is the
	// one thing the reap exists to clean up and the estate exists to avoid.
	pr.PrevKeyID = ""
	if _, err := Put(ctx, s, acct, app, rec, etag); err != nil {
		return nil, err
	}
	return rec, nil
}

// Teardown dismantles a store: bucket contents, bucket, IAM principal (keys
// and inline policy with it), the delivered config vars, and finally the
// record. It is the shared engine under the console's "Delete now" purge and
// its store-destroy door (§9), and it is idempotent at every step, so a
// half-failed run is repaired by running it again.
//
// The ordering rule §9 states once lives here: the record is READ FIRST and
// DELETED LAST. Everything this walk destroys is named only by the record —
// the bucket an app's data is in, the principal holding its keys — so a
// record deleted before the backend is a bucket nobody can find again, still
// billing, with a live credential attached. Any failure therefore returns with
// the record intact and provisioned; the caller (a purge) aborts on that error
// rather than sweeping the prefix over an estate that is still standing.
//
// An absent record is nil, not an error: "no store" is the state teardown is
// trying to reach, and both callers race other operators to it.
//
// What decides the path is the GRANT block, not the provisioned one. A record
// carrying a grant but no `provisioned` is not "nothing to tear down": Grant
// creates the bucket, the user and a key, and delivers the credentials, all
// BEFORE its step-6 Put — so a lost CAS (or any crash) at that last write
// leaves exactly this shape over a live, billing, credentialed estate. Reading
// it as trivially deletable would erase the only record naming that estate,
// which is precisely the failure §9's ordering rule exists to prevent. Only a
// record with NO grant at all — declared, never acted on — dies trivially.
func Teardown(ctx context.Context, s release.Store, p Provisioner, acct, app string) error {
	rec, _, err := Get(ctx, s, acct, app)
	if err != nil {
		return err
	}
	if rec == nil {
		return nil
	}
	// What this walk believes it is destroying — the guard on the final delete.
	startKeyID, startBucket := "", ""
	if rec.Provisioned != nil {
		startKeyID = rec.Provisioned.KeyID
	}
	if rec.Grant != nil {
		startBucket = rec.Grant.Bucket
	}
	if rec.Grant == nil && rec.Provisioned == nil {
		return deleteRecordIfUnchanged(ctx, s, acct, app, startKeyID, startBucket)
	}
	// Everything below spends backend authority, and a nil Provisioner is a
	// deployment that has none — an ordinary shape (console Config.
	// StoreProvisioner documents it), so this is a refusal, not an assertion.
	// The console's destroy door already refuses an estate it cannot tear down,
	// but it decides from a record it read a round trip earlier: a grant landing
	// in between turns a declaration-only teardown into an estate teardown, and
	// calling through a nil backend would panic the request rather than refuse
	// it. The record is left exactly as found, which is what a refusal owes.
	if p == nil {
		return fmt.Errorf("objstore: %s/%s has backend estate and this deployment has no storage backend configured", acct, app)
	}
	// Coordinates: the provisioned block when there is one, since the bucket
	// an app's data is in is whatever was recorded at provision time. Falling
	// back to the grant covers the crashed-grant shape above — and the user
	// name there is not a guess: EnsureUser is called with exactly
	// UserName(acct, app), so a principal created by a grant that never
	// recorded itself is still findable by name.
	bucket, user := "", UserName(acct, app)
	switch {
	case rec.Provisioned != nil:
		bucket, user = rec.Provisioned.Bucket, rec.Provisioned.Principal
	default:
		bucket = rec.Grant.Bucket
	}
	// A grant block with no bucket cannot come from the walk (Grant resolves
	// and validates a name before writing the block), so there is nothing
	// nameable to destroy — but the deterministic user might exist, and the
	// delivered vars might too, so only the bucket steps are skipped.
	if bucket != "" {
		// Empty before delete: a real backend refuses to delete a bucket with
		// objects in it, and EmptyBucket is paginated and resumable for exactly
		// the bucket too big to clear in one call.
		if err := p.EmptyBucket(ctx, bucket); err != nil {
			return fmt.Errorf("objstore: empty bucket %s: %w", bucket, err)
		}
		if err := p.DeleteBucket(ctx, bucket); err != nil {
			return fmt.Errorf("objstore: delete bucket %s: %w", bucket, err)
		}
	}
	// DeleteUser reaps the keys and the inline policy, so the credential dies
	// with the estate it was scoped to — no orphan principal keeps a key that
	// names a bucket that no longer exists.
	if err := p.DeleteUser(ctx, Target{Principal: user, Bucket: bucket}); err != nil {
		return fmt.Errorf("objstore: delete user %s: %w", user, err)
	}
	// The delivered set goes even though the credentials behind it are already
	// dead: leaving them would hand the app's next render a bucket name and a
	// key that authenticate against nothing, which is harder to debug than an
	// unset variable. The prefix is the member's, read back off the record;
	// Declared should never be nil on a provisioned store (Grant refuses
	// without it), but this is bucket data an operator can hand-edit, so the
	// fallback is the default set rather than a panic or a stranded estate.
	prefix := DefaultEnvPrefix
	if rec.Declared != nil {
		prefix = rec.Declared.EnvPrefix
	}
	bucketName, regionName, endpointName, accessKeyName, secretKeyName := EnvNames(prefix)
	unsets := []string{bucketName, regionName, endpointName, accessKeyName, secretKeyName}
	// _ENDPOINT is unset unconditionally: whether it was delivered depends on
	// what the deployment looked like at grant time, and unsetting a var that
	// is not there is a no-op.
	//
	// The guard is existence, not the unset itself: appconfig REFUSES an
	// unset-only apply against a config object that does not exist (creating
	// one would mint an empty manifest, which means "configured, then fully
	// unset" to Sync, which converges every route's env file to empty as
	// root). An app that was never configured has nothing of ours to remove
	// and must not have that refusal strand its backend teardown — so if none
	// of the names are present, this step is already converged.
	m, err := appconfig.Get(ctx, s, acct, app)
	if err != nil {
		return fmt.Errorf("objstore: read config for %s/%s: %w", acct, app, err)
	}
	present := false
	for _, name := range unsets {
		if _, ok := m.Vars[name]; ok {
			present = true
			break
		}
	}
	if present {
		if _, err := appconfig.Apply(ctx, s, acct, app, nil, unsets); err != nil {
			return fmt.Errorf("objstore: remove store config for %s/%s: %w", acct, app, err)
		}
	}
	// Last (§9). Everything it named is gone.
	return deleteRecordIfUnchanged(ctx, s, acct, app, startKeyID, startBucket)
}

// deleteRecordIfUnchanged is the final step of Teardown: delete the record,
// but only if it still describes the estate the walk just destroyed.
//
// Store.Delete has no compare-and-swap, so this is the same shape Rotate's
// retry uses — re-read, and act only on a record that still names what we
// started from. The race it closes is a Grant landing mid-teardown: the
// console's grant door writes this same object, and a grant that completes
// after our unset has minted a NEW bucket, user and key and recorded them. A
// blind delete there erases the record of a live estate — the §9 failure,
// arrived at from the other end.
//
// The refusal wraps release.ErrCASConflict so a caller can tell it apart from
// a backend failure: the estate the walk was aimed at IS gone, and the right
// response is to re-run against the record as it now stands, not to retry the
// same delete. A record that has vanished under us is success, not conflict —
// another teardown got there first, which is the state we wanted.
//
// This narrows the window; it does not close it. A grant landing between the
// re-read and the Delete still loses its record, and only a CAS delete in the
// Store interface could fix that. The console door serialises these verbs per
// app, so the remaining window is a fraction of one round trip.
func deleteRecordIfUnchanged(ctx context.Context, s release.Store, acct, app, startKeyID, startBucket string) error {
	fresh, _, err := Get(ctx, s, acct, app)
	if err != nil {
		return fmt.Errorf("objstore: re-read store record for %s/%s: %w", acct, app, err)
	}
	if fresh == nil {
		return nil
	}
	keyID, bucket := "", ""
	if fresh.Provisioned != nil {
		keyID = fresh.Provisioned.KeyID
	}
	if fresh.Grant != nil {
		bucket = fresh.Grant.Bucket
	}
	if keyID != startKeyID || bucket != startBucket {
		return fmt.Errorf("objstore: store record for %s/%s changed during teardown — re-run: %w", acct, app, release.ErrCASConflict)
	}
	if err := s.Delete(ctx, Key(acct, app)); err != nil {
		return fmt.Errorf("objstore: delete store record for %s/%s: %w", acct, app, err)
	}
	return nil
}

// writeEnv delivers the whole coordinate set in ONE appconfig.Apply — one CAS
// write, so an app never reads a bucket name paired with the previous key.
// Both key halves are sealed for the deployment's secrets key; the plaintext
// secret exists nowhere else, in no other object and no log line.
//
// A deployment with no endpoint UNSETS the endpoint variable rather than
// leaving whatever is there: dropping an endpoint override is a real change
// (the app must go back to the backend's own address), and a stale
// _ENDPOINT would keep pointing every host at an address the deployment no
// longer uses. The set half is always non-empty, so this never trips
// applyAt's refusal to create a bundle on an unset-only call.
func writeEnv(ctx context.Context, s release.Store, sealPub *ecdh.PublicKey,
	acct, app, prefix, bucket, region, endpoint, keyID, secret string) error {
	bucketName, regionName, endpointName, accessKeyName, secretKeyName := EnvNames(prefix)
	sets := map[string]appconfig.Var{
		bucketName: {Kind: "env", Value: bucket},
		regionName: {Kind: "env", Value: region},
	}
	var unsets []string
	if endpoint != "" {
		sets[endpointName] = appconfig.Var{Kind: "env", Value: endpoint}
	} else {
		unsets = append(unsets, endpointName)
	}
	// Validate the credential halves BEFORE sealing. appconfig checks "env"
	// values at set time for exactly this reason, but a sealed secret reaches
	// it as an opaque envelope, so an unrenderable byte would sail through
	// here and stall the app's WHOLE config render on every host, hours later
	// and out of sight. Refusing now costs one wasted key, which the next
	// walk's reap collects. The errors name the variable and NEVER the value:
	// one half is a live secret, and these strings reach logs and HTTP bodies.
	for _, half := range []struct{ name, plain string }{
		{accessKeyName, keyID}, {secretKeyName, secret},
	} {
		if err := appconfig.ValidVarValue(half.plain); err != nil {
			return fmt.Errorf("objstore: minted credential for %s is not EnvironmentFile-safe: %w", half.name, err)
		}
		env, err := appconfig.Seal(sealPub, []byte(half.plain))
		if err != nil {
			return fmt.Errorf("objstore: seal %s: %w", half.name, err)
		}
		sets[half.name] = appconfig.Var{Kind: "secret", Envelope: env}
	}
	if _, err := appconfig.Apply(ctx, s, acct, app, sets, unsets); err != nil {
		return fmt.Errorf("objstore: deliver store config for %s/%s: %w", acct, app, err)
	}
	return nil
}
