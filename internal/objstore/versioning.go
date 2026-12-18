package objstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// Store versioning (spec docs/superpowers/specs/2026-11-22-store-versioning-design.md):
// a store whose record carries a Versioning block has a versioned bucket,
// with one platform-owned lifecycle rule that expires noncurrent versions
// after KeepDays. The record says what is wanted; the bucket says what is
// true, and a status read compares the two (there is no "applied" field).

// Retention bounds (spec §5.2). The default is also the floor, so a store
// never keeps less history than the platform promises.
const (
	DefaultKeepDays = 30
	MinKeepDays     = 30
	MaxKeepDays     = 365
)

// VersioningRuleID names the platform's one lifecycle rule on a versioned
// store's bucket (spec §5.3).
const VersioningRuleID = "carlos-noncurrent-versions"

// MaxRestoreBytes is the largest version RestoreVersion copies:
// CopyObject's single-request limit, 5 GiB. A larger one needs a multipart
// copy, which this slice does not do.
const MaxRestoreBytes int64 = 5 << 30

// MaxListedVersions caps one ListVersions answer.
const MaxListedVersions = 100

// ErrVersioningUnsupported is a store backend with no Versioner. A walk
// that needs one stops before it mints or deletes anything.
var ErrVersioningUnsupported = errors.New("objstore: this storage backend cannot version buckets")

// ErrLifecycleInUse is a bucket whose lifecycle configuration holds a rule
// this platform did not write for versioning: an operator's own, or browser
// uploads' multipart rule. PutBucketLifecycleConfiguration replaces the whole
// configuration, so the walk refuses and writes nothing.
var ErrLifecycleInUse = errors.New("objstore: the bucket has a lifecycle rule this platform did not write for versioning")

// ValidKeepDays is a retention the walk will write.
func ValidKeepDays(n int) bool { return n >= MinKeepDays && n <= MaxKeepDays }

// VersioningWant is what EnsureVersioning converges a bucket to: versioning
// Enabled, with the platform's rule for KeepDays. There is no suspended
// state to ask for (store versioning spec decision 3, Astra round 1 P1): in
// a suspended bucket an ordinary PutObject or DeleteObject replaces the
// key's null version, so the app's own credential could destroy history
// written before versioning was first turned on. Once on, a store stays
// versioned until it is destroyed.
type VersioningWant struct {
	KeepDays int
}

// ErrVersioningPermanent is a request, or a hand-edited record, asking for
// versioning to be switched off. Nothing is written.
var ErrVersioningPermanent = errors.New("objstore: store versioning cannot be turned off once it is on")

// ErrNoSuchVersion is a version id that is not one of the key's versions.
var ErrNoSuchVersion = errors.New("objstore: no such version")

// The lifecycle states ReadVersioning reports (BucketVersioning.Rule).
const (
	// RuleNone: the bucket has no lifecycle configuration.
	RuleNone = "none"
	// RuleOurs: exactly the platform's one versioning rule, nothing else.
	RuleOurs = "ours"
	// RuleForeign: anything else.
	RuleForeign = "foreign"
)

// BucketVersioning is what a bucket holds. Status is "" (never versioned),
// "Enabled" or "Suspended". Rule is RuleNone, RuleOurs or RuleForeign, and
// KeepDays is the platform rule's retention when Rule is RuleOurs.
type BucketVersioning struct {
	Status   string
	Rule     string
	KeepDays int
}

// Matches reports whether the bucket is exactly what v asks for.
func (b BucketVersioning) Matches(v *Versioning) bool {
	return v != nil && v.Enabled && b.Status == "Enabled" && b.Rule == RuleOurs && b.KeepDays == v.KeepDays
}

// ObjectVersion is one version of one key, as ListVersions answers it.
// Size is zero for a delete marker.
type ObjectVersion struct {
	VersionID    string    `json:"version_id"`
	Current      bool      `json:"current"`
	DeleteMarker bool      `json:"delete_marker"`
	Size         int64     `json:"size"`
	Modified     time.Time `json:"modified"`
}

// Versioner is the optional half of a Provisioner that versions buckets. It
// is a separate interface so a backend without it is refused by name
// (ErrVersioningUnsupported) rather than failing deep inside a walk.
//
// Nothing here ever deletes a version except EmptyVersions, which only
// teardown calls.
type Versioner interface {
	// EnsureVersioning writes the platform's lifecycle rule for
	// want.KeepDays (refusing, with ErrLifecycleInUse and nothing written,
	// a configuration holding anything else) and THEN sets versioning
	// Enabled. Rule first: a versioned bucket with no rule keeps every
	// version forever.
	EnsureVersioning(ctx context.Context, bucket string, want VersioningWant) error
	// ReadVersioning reports the bucket's versioning status and rule.
	ReadVersioning(ctx context.Context, bucket string) (BucketVersioning, error)
	// ListVersions lists one page of key's versions and delete markers,
	// newest first, at most max of them, starting after version id after
	// ("" from the newest). next is the after for the following page, ""
	// when there is none. Only entries whose key is exactly key.
	ListVersions(ctx context.Context, bucket, key, after string, max int) (versions []ObjectVersion, next string, err error)
	// StatVersion reports one version of key, found by its id however many
	// newer versions there are: its size, whether it is a delete marker and
	// whether it is current. ErrNoSuchVersion when it is not one of key's.
	StatVersion(ctx context.Context, bucket, key, versionID string) (ObjectVersion, error)
	// RestoreVersion copies versionID of key onto key, making a new
	// current version, and answers its version id. It never deletes.
	RestoreVersion(ctx context.Context, bucket, key, versionID string) (string, error)
	// EmptyVersions deletes every version and delete marker in bucket;
	// paginated and resumable. Teardown's, and nothing else's.
	EmptyVersions(ctx context.Context, bucket string) error
}

// versionerFor is p's Versioner, or ErrVersioningUnsupported.
func versionerFor(p Provisioner) (Versioner, error) {
	if v, ok := p.(Versioner); ok {
		return v, nil
	}
	return nil, ErrVersioningUnsupported
}

// convergeVersioning applies a record's versioning block to bucket. A block
// whose retention is out of bounds is bucket data somebody hand-edited, and
// is refused rather than written.
func convergeVersioning(ctx context.Context, p Provisioner, bucket string, v *Versioning) error {
	vr, err := versionerFor(p)
	if err != nil {
		return err
	}
	if !v.Enabled {
		return ErrVersioningPermanent
	}
	if !ValidKeepDays(v.KeepDays) {
		return fmt.Errorf("objstore: versioning keep_days %d is outside %d-%d", v.KeepDays, MinKeepDays, MaxKeepDays)
	}
	if err := vr.EnsureVersioning(ctx, bucket, VersioningWant{KeepDays: v.KeepDays}); err != nil {
		return fmt.Errorf("objstore: version bucket %s: %w", bucket, err)
	}
	return nil
}

// claimRawConvergeVersioningIn converges a provisioned store's bucket to its
// record's versioning block and does nothing else: no key is minted or
// reaped, nothing is delivered, the record is not written. A store with no
// block is left alone (nil, no call). The bucket is the one the grant chose,
// checked against the provisioned block as ConvergePolicyIn checks it.
func claimRawConvergeVersioningIn(ctx context.Context, s release.Store, p Provisioner, acct, app, env string) (*Record, error) {
	rec, _, err := GetIn(ctx, s, acct, app, env)
	if err != nil {
		return nil, err
	}
	if rec == nil || rec.Grant == nil || rec.Provisioned == nil {
		return nil, ErrNotProvisioned
	}
	bucket := rec.Grant.Bucket
	if bucket == "" || bucket != rec.Provisioned.Bucket || !ValidBucketName(bucket) {
		return nil, fmt.Errorf("objstore: store %s/%s names bucket %q in its grant and %q as provisioned; run the grant to repair it",
			acct, app, rec.Grant.Bucket, rec.Provisioned.Bucket)
	}
	if rec.Versioning == nil {
		return rec, nil
	}
	// The bucket where it is (region.go).
	if p, err = storeProvisioner(p, rec, acct, app, env); err != nil {
		return nil, err
	}
	if err := convergeVersioning(ctx, p, bucket, rec.Versioning); err != nil {
		return nil, err
	}
	return rec, nil
}

// ConvergeVersioningIn is claimRawConvergeVersioningIn inside the app
// mutation, as every walk is.
func ConvergeVersioningIn(ctx context.Context, s release.Store, p Provisioner, acct, app, env string) (claimResult0 *Record, claimResult1 error) {
	claimResult1 = release.WithAppMutation(ctx, s, acct, app, "objstore.ConvergeVersioningIn", func(claimContext context.Context) error {
		claimResult0, claimResult1 = claimRawConvergeVersioningIn(claimContext, s, p, acct, app, env)
		return claimResult1
	})
	return
}
