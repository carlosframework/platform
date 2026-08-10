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

// EnvDelivered reports which of the delivered variable names are NOT present
// in the app's config manifest — an empty result means fully delivered.
// _ENDPOINT counts only when wantEndpoint (a deployment with no endpoint
// never delivers one). A manifest that does not exist reads as every name
// missing, which is what an undelivered app is.
//
// The grant walk's idempotence short-circuit and the console's missing-vars
// report are the same question asked twice, so they ask it here: a member who
// unsets a delivered var must see the same "not delivered" the walk acts on.
func EnvDelivered(ctx context.Context, s release.Store, acct, app, prefix string, wantEndpoint bool) (missing []string, err error) {
	m, err := appconfig.Get(ctx, s, acct, app)
	if err != nil {
		return nil, err
	}
	bucket, region, endpoint, accessKey, secretKey := EnvNames(prefix)
	want := []string{bucket, region}
	if wantEndpoint {
		want = append(want, endpoint)
	}
	want = append(want, accessKey, secretKey)
	for _, name := range want {
		if _, ok := m.Vars[name]; !ok {
			missing = append(missing, name)
		}
	}
	return missing, nil
}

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
	if rec.Grant == nil {
		rec.Grant = &GrantBlock{Backend: d.Backend, Bucket: bucket, At: now, By: actor}
		if etag, err = Put(ctx, s, acct, app, rec, etag); err != nil {
			return nil, err
		}
	}
	// Idempotence short-circuit: "healthy" means the record says provisioned
	// AND every delivered var is present in config.json. Anything less and the
	// walk runs, because a missing var means the app cannot reach its store.
	if rec.Provisioned != nil {
		missing, err := EnvDelivered(ctx, s, acct, app, rec.Declared.EnvPrefix, rec.Provisioned.Endpoint != "")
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
func writeEnv(ctx context.Context, s release.Store, sealPub *ecdh.PublicKey,
	acct, app, prefix, bucket, region, endpoint, keyID, secret string) error {
	bucketName, regionName, endpointName, accessKeyName, secretKeyName := EnvNames(prefix)
	sets := map[string]appconfig.Var{
		bucketName: {Kind: "env", Value: bucket},
		regionName: {Kind: "env", Value: region},
	}
	if endpoint != "" {
		sets[endpointName] = appconfig.Var{Kind: "env", Value: endpoint}
	}
	for name, plain := range map[string]string{accessKeyName: keyID, secretKeyName: secret} {
		env, err := appconfig.Seal(sealPub, []byte(plain))
		if err != nil {
			return fmt.Errorf("objstore: seal %s: %w", name, err)
		}
		sets[name] = appconfig.Var{Kind: "secret", Envelope: env}
	}
	if _, err := appconfig.Apply(ctx, s, acct, app, sets, nil); err != nil {
		return fmt.Errorf("objstore: deliver store config for %s/%s: %w", acct, app, err)
	}
	return nil
}
