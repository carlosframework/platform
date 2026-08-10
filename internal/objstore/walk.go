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

// UserPath is the IAM path every store principal lives under, so an operator
// (or a policy) can name the whole population in one place.
const UserPath = "/carlos-store/"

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

// Grant provisions the declared store and delivers its credentials, in spec
// §5 order. It is idempotent: a healthy provisioned store makes a re-run a
// no-op (no fresh key, no rewrite), and an unhealthy one — a crash anywhere
// in the sequence — is repaired by walking it again. adoptBucket names an
// existing bucket to adopt instead of minting one; it is honoured only on the
// FIRST grant, since the recorded bucket is what the app's data is in.
func Grant(ctx context.Context, s release.Store, p Provisioner, d Deployment,
	sealPub *ecdh.PublicKey, acct, app, actor, adoptBucket string, now time.Time) (*Record, error) {
	// 1. resolve + write the grant block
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
	if rec.Grant == nil {
		rec.Grant = &GrantBlock{Backend: d.Backend, Bucket: bucket, At: now, By: actor}
		if etag, err = Put(ctx, s, acct, app, rec, etag); err != nil {
			return nil, err
		}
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
	// 2–3. backend resources
	region, err := p.EnsureBucket(ctx, bucket)
	if err != nil {
		return nil, fmt.Errorf("objstore: ensure bucket %s: %w", bucket, err)
	}
	user := UserName(acct, app)
	arn, err := p.EnsureUser(ctx, user, UserPath, "arn:aws:s3:::"+bucket)
	if err != nil {
		return nil, fmt.Errorf("objstore: ensure user %s: %w", user, err)
	}
	// 4. key. Reap first: reaching here means delivery is missing, so any
	// existing CURRENT key is either undelivered (its secret died with a
	// failed config write — unrecoverable) or stranded by a crash between mint
	// and record, which no record can name. Only list-and-delete finds both; a
	// pending-finish key from an old rotation is kept for its explicit finish.
	keep := []string(nil)
	if rec.Provisioned != nil && rec.Provisioned.PrevKeyID != "" {
		keep = append(keep, rec.Provisioned.PrevKeyID)
	}
	if err := p.ReapKeys(ctx, user, keep); err != nil {
		return nil, fmt.Errorf("objstore: reap keys for %s: %w", user, err)
	}
	id, secret, err := p.MintKey(ctx, user)
	if err != nil {
		return nil, fmt.Errorf("objstore: mint key for %s: %w", user, err)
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
		IAMUser: user, UserARN: arn, KeyID: id, PrevKeyID: prev, At: now}
	if _, err := Put(ctx, s, acct, app, rec, etag); err != nil {
		return nil, err
	}
	return rec, nil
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
