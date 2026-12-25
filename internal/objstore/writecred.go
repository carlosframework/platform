// Write credentials (spec 2026-11-25-store-write-credential-design.md): a
// temporary credential that can only upload objects under one key prefix of
// an app's own store, for an app to hand to a third party such as a LiveKit
// recorder. This file is the provider-neutral half: what a write credential
// may do (the session policy), which prefixes and lifetimes are allowed,
// the store's writer user and its policy, the state object behind it, and
// the walks. It imports no cloud SDK; aws_writecred.go is the AWS adapter
// behind Provisioner.EnsureWriter and Provisioner.MintSession.
//
// THE CEILING IS THE STORE'S WRITER. A write credential is a federation
// session of the writer, a second IAM user per store that may only write
// its store's one bucket and never holds a lasting key (spec §2, option B).
// Whatever the session policy says, the session can never do more than
// that. The app's own key is the store user's, which cannot call
// GetFederationToken at all, so no session outlives a rotation of it.
package objstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/release"
)

const (
	// WriteCredentialMinTTL is STS's floor for a federation session.
	WriteCredentialMinTTL = 15 * time.Minute
	// WriteCredentialMaxTTL covers LiveKit Cloud's longest egress (12 hours)
	// plus its upload at the end, below STS's own 36-hour cap so that a
	// leaked credential lives no longer than a recording needs (spec §4).
	WriteCredentialMaxTTL = 24 * time.Hour
	// FederatedNamePrefix starts the name of every federation session this
	// platform mints. The boundary allows GetFederationToken only for names
	// under it.
	FederatedNamePrefix = "carlos-write-"
	// writerNamePrefix replaces the store user's "carlos-store-" in its
	// writer's name (WriterName).
	writerNamePrefix = "carlos-w-"
	// writePrefixMax bounds the prefix, and with it the session policy,
	// which STS refuses past 2,048 characters.
	writePrefixMax = 200
	// clockBound is ε in spec §2.3: how far the console's clock is assumed
	// to be from AWS's. A revocation reaches ε past the console's clock, and
	// a mint waits ε past the revocation, so either sign of skew up to ε is
	// covered. MintSession's AWS-side issue time is the exact check on top.
	clockBound = time.Minute
	// writeCredentialsSchema is the state object's schema.
	writeCredentialsSchema = 1
)

var (
	// ErrBadWritePrefix is a prefix the write credential cannot be scoped
	// to (ValidWritePrefix says which rule).
	ErrBadWritePrefix = errors.New("objstore: write credential prefix")
	// ErrBadWriteTTL is a lifetime outside WriteCredentialMinTTL to
	// WriteCredentialMaxTTL, or not a whole number of seconds.
	ErrBadWriteTTL = errors.New("objstore: write credential lifetime")
	// ErrWriteCredentialsUnsupported is a store, or a backend, that cannot
	// mint a narrowed temporary credential. Nothing falls back to the
	// store's full credential.
	ErrWriteCredentialsUnsupported = errors.New("objstore: this store cannot issue write credentials")
	// errWriterUnsettled is a writer policy whose inputs kept changing
	// under three writes in a row (claimRawConvergeWriterIn).
	errWriterUnsettled = errors.New("objstore: the writer's policy inputs kept changing; retry")
	// ErrNoWriteCredentials is a revocation for a store that never issued a
	// write credential: there is nothing to revoke.
	ErrNoWriteCredentials = errors.New("objstore: this store has never issued a write credential")
	// ErrWriteCredentialsMismatch is a state object whose body disagrees
	// with the key it was read from.
	ErrWriteCredentialsMismatch = errors.New("objstore: write credentials state names another store")
)

// RevocationSettlingError is a mint refused while a revocation settles: a
// session minted now could be issued, by AWS's clock, before the revocation
// instant, and would be dead on arrival.
type RevocationSettlingError struct{ Until time.Time }

func (e *RevocationSettlingError) Error() string {
	return "objstore: write credentials were just revoked; mint again after " + e.Until.UTC().Format(time.RFC3339)
}

// Session is a temporary credential a backend minted (Provisioner.MintSession).
// Issued is the backend's own clock, not the console's: it is what a
// revocation's Deny compares.
type Session struct {
	AccessKeyID     string
	SecretAccessKey string
	SessionToken    string
	Issued          time.Time
	Expires         time.Time
}

// WriteCredential is a minted write credential and the coordinates it
// writes to.
type WriteCredential struct {
	Session
	Bucket string
	Region string
	Prefix string
}

// WriteCredentials is the state object, apps/<acct>/<app>/write-credentials.json
// (an environment store: write-credentials/<env>.json). Its presence says
// the store has a writer user. RevokedBefore, once set, denies the writer's
// every session issued before it: every write credential minted until then
// (spec §2.4).
//
// It is a separate object from store.json on purpose: an older console
// rewrites store.json through a struct that would drop it, and a revocation
// must outlive a console rollback.
type WriteCredentials struct {
	Schema        int        `json:"schema"`
	Account       string     `json:"account"`
	App           string     `json:"app"`
	Environment   string     `json:"environment,omitempty"`
	At            time.Time  `json:"at"`
	By            string     `json:"by"`
	RevokedBefore *time.Time `json:"revoked_before,omitempty"`
}

// WriteCredentialsKey is the state object's key for one store of an app.
// Not under StoresPrefix: StoreEnvironments reads every key there as an
// environment store.
func WriteCredentialsKey(acct, app, env string) string {
	if env == "" {
		return release.AppPrefix(acct, app) + "write-credentials.json"
	}
	return release.AppPrefix(acct, app) + "write-credentials/" + env + ".json"
}

// GetWriteCredentialsIn reads the state object. Absent is (nil, "", nil).
func GetWriteCredentialsIn(ctx context.Context, s release.Store, acct, app, env string) (*WriteCredentials, string, error) {
	if !release.ValidAccount(acct) || !release.ValidApp(app) {
		return nil, "", fmt.Errorf("objstore: invalid store %s/%s", acct, app)
	}
	if env != "" && !appconfig.ValidEnvironmentName(env) {
		return nil, "", fmt.Errorf("objstore: invalid environment %q", env)
	}
	key := WriteCredentialsKey(acct, app, env)
	raw, etag, err := s.Get(ctx, key)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, "", nil
		}
		return nil, "", err
	}
	var wc WriteCredentials
	if err := json.Unmarshal(raw, &wc); err != nil {
		return nil, "", fmt.Errorf("objstore: %s: %w", key, err)
	}
	if wc.Account != acct || wc.App != app || wc.Environment != env {
		return nil, "", fmt.Errorf("%w: %s", ErrWriteCredentialsMismatch, key)
	}
	return &wc, etag, nil
}

// claimRawPutWriteCredentialsIn writes the state object at etag ("" is
// create-only), stamping its identity from the key.
func claimRawPutWriteCredentialsIn(ctx context.Context, s release.Store, acct, app, env string, wc *WriteCredentials, etag string) (string, error) {
	wc.Schema = writeCredentialsSchema
	wc.Account, wc.App, wc.Environment = acct, app, env
	body, err := json.MarshalIndent(wc, "", "  ")
	if err != nil {
		return "", err
	}
	return s.Put(ctx, WriteCredentialsKey(acct, app, env), append(body, '\n'), etag)
}

// ValidWritePrefix reports whether prefix is one a write credential may be
// scoped to, wrapping ErrBadWritePrefix with the rule it breaks. The prefix
// goes into an IAM Resource ARN, so the alphabet keeps out IAM's wildcards
// (* and ?) and policy variables (${...}); the trailing slash stops
// "recordings" from also matching "recordings-private/".
func ValidWritePrefix(prefix string) error {
	switch {
	case prefix == "" || prefix == "/":
		return fmt.Errorf("%w: name a folder, such as recordings/; a write credential never covers the whole store", ErrBadWritePrefix)
	case len(prefix) > writePrefixMax:
		return fmt.Errorf("%w: at most %d bytes", ErrBadWritePrefix, writePrefixMax)
	case !strings.HasSuffix(prefix, "/"):
		return fmt.Errorf("%w: end it with /, such as recordings/", ErrBadWritePrefix)
	case strings.HasPrefix(prefix, derivedPrefix):
		return fmt.Errorf("%w: %s is where media conversion writes its outputs", ErrBadWritePrefix, derivedPrefix)
	}
	for _, seg := range strings.Split(strings.TrimSuffix(prefix, "/"), "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("%w: no empty, . or .. folder names", ErrBadWritePrefix)
		}
		for i := 0; i < len(seg); i++ {
			c := seg[i]
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-') {
				return fmt.Errorf("%w: letters, digits, dots, underscores, hyphens and / only", ErrBadWritePrefix)
			}
		}
	}
	return nil
}

// derivedPrefix is where media conversion writes a store's outputs
// (internal/media's output keys). A third party must not be able to plant
// files there that look platform-made.
const derivedPrefix = "derived/"

// ValidWriteTTL reports whether d is a lifetime a write credential may have.
func ValidWriteTTL(d time.Duration) error {
	if d < WriteCredentialMinTTL || d > WriteCredentialMaxTTL {
		return fmt.Errorf("%w: from %v to %v", ErrBadWriteTTL, WriteCredentialMinTTL, WriteCredentialMaxTTL)
	}
	if d%time.Second != 0 {
		return fmt.Errorf("%w: a whole number of seconds", ErrBadWriteTTL)
	}
	return nil
}

// sessionStatement is one statement of a write credential's session
// policy, as a backend renders it from a WriteScope. Unlike policyStatement
// it can say NotAction and NotResource, which the scope's Denies need.
type sessionStatement struct {
	Effect      string                    `json:"Effect"`
	Action      []string                  `json:"Action,omitempty"`
	NotAction   []string                  `json:"NotAction,omitempty"`
	Resource    string                    `json:"Resource,omitempty"`
	NotResource string                    `json:"NotResource,omitempty"`
	Condition   map[string]map[string]any `json:"Condition,omitempty"`
}

type sessionDocument struct {
	Version   string             `json:"Version"`
	Statement []sessionStatement `json:"Statement"`
}

func marshalSessionDocument(st ...sessionStatement) string {
	b, err := json.Marshal(sessionDocument{Version: "2012-10-17", Statement: st})
	if err != nil {
		// Static strings and string slices: Marshal cannot fail.
		panic(fmt.Sprintf("objstore: marshal policy: %v", err))
	}
	return string(b)
}

// writeActions are everything a write credential may do. PutObject also
// authorises CreateMultipartUpload, UploadPart and CompleteMultipartUpload;
// the other two let an uploader list and abandon its own parts.
var writeActions = []string{"s3:PutObject", "s3:AbortMultipartUpload", "s3:ListMultipartUploadParts"}

// WriteScope is what a write credential may do, and the core decides it
// (spec §3): writeActions on the objects under Prefix in Bucket, nothing
// else, and never an upload that carries tags. Prefix has passed
// ValidWritePrefix. A backend renders it into the session policy its own
// engine takes (Provisioner.MintSession): AWS as awsWriteSessionPolicy
// (aws_writecred.go), MinIO as minioWriteSessionPolicy
// (minio_writecred.go). Both start from scopeStatements, so the allowed
// writes, the resource and the tag rule cannot drift between them; they
// differ only in how they deny every other action, which is the engines'
// difference.
type WriteScope struct {
	Bucket string
	Prefix string
}

// objects is the scope's one resource: every key under Prefix.
func (w WriteScope) objects() string { return "arn:aws:s3:::" + w.Bucket + "/" + w.Prefix + "*" }

// valid refuses a scope the core did not build: no bucket, or a prefix
// ValidWritePrefix refuses. A backend asks before it renders.
func (w WriteScope) valid() error {
	if w.Bucket == "" || strings.ContainsAny(w.Bucket, "*?/$") {
		return fmt.Errorf("objstore: write credential scope names no bucket")
	}
	return ValidWritePrefix(w.Prefix)
}

// scopeStatements are the statements every rendering shares, around the
// backend's own denial of every action that is not a write (deny):
//
//   - Allow writeActions on the scope's objects;
//   - deny, which each backend writes for its engine;
//   - Deny every S3 action outside the scope's objects, the writes
//     included: bucket-level actions name a bucket ARN, which is outside;
//   - Deny any upload that carries tags at all. The store's writer already
//     denies the platform's tag keys, and AWS asks for s3:PutObjectTagging,
//     which nothing here allows, for any x-amz-tagging; this states the
//     same property where the credential is defined, for an engine that
//     reads the header differently (AGENTS.md: absence is not the
//     property).
//
// The Denies make the scope explicit rather than an absence: a resource
// policy naming the session could otherwise grant beyond it, and an
// explicit Deny wins over any Allow (astra 1.6).
func (w WriteScope) scopeStatements(deny sessionStatement) []sessionStatement {
	res := w.objects()
	return []sessionStatement{
		{Effect: "Allow", Action: writeActions, Resource: res},
		deny,
		{Effect: "Deny", Action: []string{"s3:*"}, NotResource: res},
		{Effect: "Deny", Action: []string{"s3:PutObject"}, Resource: "arn:aws:s3:::*", Condition: map[string]map[string]any{
			"Null": {"s3:RequestObjectTagKeys": "false"},
		}},
	}
}

// WriterName is the writer user of the store whose user is storeUser:
// carlos-w-<acct>-<app>[-<env>]. Shorter than the store user's name, so it
// always fits IAM's limit, and unique exactly when store user names are.
func WriterName(storeUser string) string {
	return writerNamePrefix + strings.TrimPrefix(storeUser, "carlos-store-")
}

// writerPolicyJSON is the writer's one inline policy (spec §2.2): the write
// actions on the store's bucket, leave to call GetFederationToken, the
// store policy's Denys that bear on a write (the same Go values), the
// storage-grace Deny while the record asks for it, and once revoked, a Deny
// on everything to any session issued before RevokedBefore.
// aws:TokenIssueTime is present only for temporary credentials. The STS
// Resource is "*" here; the boundary pins it to session names under
// FederatedNamePrefix in this account.
func writerPolicyJSON(bucketARN string, mode DenyMode, wc *WriteCredentials) string {
	objects := bucketARN + "/*"
	doc := policyDocument{Version: "2012-10-17", Statement: []policyStatement{
		{Effect: "Allow", Action: writeActions, Resource: objects},
		{Effect: "Allow", Action: []string{"sts:GetFederationToken"}, Resource: "*"},
		{Effect: "Deny", Action: []string{
			"s3:PutObjectTagging", "s3:DeleteObjectTagging",
			"s3:PutObjectVersionTagging", "s3:DeleteObjectVersionTagging",
		}, Resource: objects},
		{Effect: "Deny", Action: []string{"s3:PutObject"}, Resource: objects, Condition: map[string]map[string]any{
			"ForAnyValue:StringEquals": {"s3:RequestObjectTagKeys": []string{TagVerdict, TagVersion, TagAt}},
		}},
		{Effect: "Deny", Action: historyObjectDenies, Resource: objects},
	}}
	if mode == DenyAll {
		doc.Statement = append(doc.Statement, suspendDenies(bucketARN)...)
	}
	if mode == DenyWrites {
		doc.Statement = append(doc.Statement, policyStatement{Effect: "Deny", Action: []string{"s3:PutObject"}, Resource: objects})
	}
	if wc != nil && wc.RevokedBefore != nil {
		doc.Statement = append(doc.Statement, policyStatement{Effect: "Deny", Action: []string{"*"}, Resource: "*", Condition: map[string]map[string]any{
			"DateLessThan": {"aws:TokenIssueTime": wc.RevokedBefore.UTC().Format(time.RFC3339)},
		}})
	}
	b, err := json.Marshal(doc)
	if err != nil {
		panic(fmt.Sprintf("objstore: marshal writer policy: %v", err))
	}
	return string(b)
}

// writerPolicyNow is the writer's policy as the bucket's current record and
// state object ask for it, or "" when the store has no writer.
func writerPolicyNow(ctx context.Context, s release.Store, acct, app, env, bucket string) (string, error) {
	wc, _, err := GetWriteCredentialsIn(ctx, s, acct, app, env)
	if err != nil || wc == nil {
		return "", err
	}
	rec, _, err := GetIn(ctx, s, acct, app, env)
	if err != nil {
		return "", err
	}
	if rec == nil || rec.Provisioned == nil || rec.Provisioned.Bucket != bucket {
		// The store went away or moved under the walk: no writer policy
		// for this bucket is current any more.
		return "", ErrNotProvisioned
	}
	return writerPolicyJSON("arn:aws:s3:::"+bucket, rec.DenyMode(), wc), nil
}

// claimRawConvergeWriterIn makes the writer's policy match the store's
// record and state object, for a store that has a writer (nothing to do
// otherwise), and refuses with ErrStoreNameTaken a writer this store does
// not hold the claim for.
//
// THE SAFETY IS THE CALLERS' LOCKS, not this loop (spec §2.3). One console
// per deployment; the mint and revoke doors hold the account lock and then
// the store walk lock; every grant walk caller holds the account lock or
// the walk lock. revoked_before, the input a revocation's safety rests on,
// is written only under both, so no writer of this policy that could hold a
// stale copy of it runs at the same time. Write-then-validate is retry
// assistance on top: write the policy computed from what was read, read
// again, and write again if the answer changed, up to three times. A
// validation read that fails, a cancelled context or an exhausted retry
// returns an error, so the door or the next pass runs the walk again.
func claimRawConvergeWriterIn(ctx context.Context, s release.Store, p Provisioner, acct, app, env, bucket string) error {
	writer := WriterName(UserNameIn(acct, app, env))
	want, err := writerPolicyNow(ctx, s, acct, app, env, bucket)
	if err != nil || want == "" {
		return err
	}
	held, err := holdsWriterName(ctx, s, acct, app, env)
	if err != nil {
		return err
	}
	if !held {
		return fmt.Errorf("%w: %s", ErrStoreNameTaken, writer)
	}
	for attempt := 0; attempt < 3; attempt++ {
		if err := p.EnsureWriter(ctx, writer, UserPath, want); err != nil {
			return fmt.Errorf("objstore: ensure writer %s: %w", writer, err)
		}
		now, err := writerPolicyNow(ctx, s, acct, app, env, bucket)
		if err != nil {
			return err
		}
		if now == want {
			return nil
		}
		want = now
	}
	return errWriterUnsettled
}

// The writer's name is a store name like the store user's (nameclaim.go):
// carlos-w-<acct>-<app>[-<env>] collides exactly when the store user's name
// does, so a writer belongs to one store by a claim under the same users/
// namespace, taken before its state object or the user exists. A store that
// does not hold that claim never creates, rewrites or deletes the writer
// (Astra code round 1).

// claimWriterName takes this store's writer name, refusing it when a
// colliding store granted before claims existed could share it, or when
// another store already holds it.
func claimWriterName(ctx context.Context, s release.Store, acct, app, env string, now time.Time) error {
	others, err := grantedColliders(ctx, s, acct, app, env)
	if err != nil {
		return err
	}
	writer := WriterName(UserNameIn(acct, app, env))
	if len(others) > 0 {
		return fmt.Errorf("%w: %s could be the writer of %s/%s environment %q too", ErrStoreNameTaken, writer, acct, others[0].App, others[0].Environment)
	}
	return claimName(ctx, s, userClaimKey(writer), writer, acct, app, env, now)
}

// holdsWriterName reports whether this store holds its writer's claim.
func holdsWriterName(ctx context.Context, s release.Store, acct, app, env string) (bool, error) {
	c, err := getNameClaim(ctx, s, userClaimKey(WriterName(UserNameIn(acct, app, env))))
	return c != nil && c.heldBy(acct, app, env), err
}

// writeStore is the provisioned store a write-credential walk acts on: its
// record and the coordinates the record names, checked the way
// claimRawConvergePolicyIn checks them.
func writeStore(ctx context.Context, s release.Store, acct, app, env string) (*Record, string, error) {
	rec, _, err := GetIn(ctx, s, acct, app, env)
	if err != nil {
		return nil, "", err
	}
	if rec == nil || rec.Grant == nil || rec.Provisioned == nil {
		return nil, "", ErrNotProvisioned
	}
	bucket := rec.Grant.Bucket
	if bucket == "" || bucket != rec.Provisioned.Bucket || !ValidBucketName(bucket) {
		return nil, "", fmt.Errorf("objstore: store %s/%s names bucket %q in its grant and %q as provisioned; run the grant to repair it",
			acct, app, rec.Grant.Bucket, rec.Provisioned.Bucket)
	}
	user := UserNameIn(acct, app, env)
	if rec.Provisioned.IAMUser != user || !ValidUserName(user) {
		return nil, "", fmt.Errorf("objstore: store %s/%s names IAM user %q, not %q; run the grant to repair it",
			acct, app, rec.Provisioned.IAMUser, user)
	}
	return rec, user, nil
}

// claimRawMintWriteCredentialIn mints a write credential for one store
// (spec §5). It refuses, before anything is written, a bad prefix or
// lifetime, a store that is not provisioned, a store at an S3-compatible
// endpoint and a revocation still settling. Then it writes the state object
// if this is the store's first, converges the writer (created on the first
// mint), and mints as the writer. A rotation of the app's key is no reason
// to refuse: the writer is another user with its own key slots.
func claimRawMintWriteCredentialIn(ctx context.Context, s release.Store, p Provisioner,
	acct, app, env, by, prefix string, ttl time.Duration, now time.Time) (*WriteCredential, error) {
	if err := ValidWritePrefix(prefix); err != nil {
		return nil, err
	}
	if err := ValidWriteTTL(ttl); err != nil {
		return nil, err
	}
	rec, user, err := writeStore(ctx, s, acct, app, env)
	if err != nil {
		return nil, err
	}
	// The store's own region's provisioner (region.go), for the writer and
	// its session alike.
	if p, err = storeProvisioner(p, rec, acct, app, env); err != nil {
		return nil, err
	}
	if rec.Provisioned.Endpoint != "" {
		return nil, ErrWriteCredentialsUnsupported
	}
	wc, _, err := GetWriteCredentialsIn(ctx, s, acct, app, env)
	if err != nil {
		return nil, err
	}
	if wc != nil && wc.RevokedBefore != nil {
		if until := wc.RevokedBefore.Add(clockBound); now.Before(until) {
			return nil, &RevocationSettlingError{Until: until}
		}
	}
	if err := claimWriterName(ctx, s, acct, app, env, now); err != nil {
		return nil, err
	}
	if wc == nil {
		// The console floor first (release/consolefloor.go, spec §10): from
		// here on no box points a console route at a build that does not
		// know writers, so none can purge this store and leave its writer.
		if err := release.PutConsoleStoreWritersFloor(ctx, s, now); err != nil {
			return nil, err
		}
		wc = &WriteCredentials{At: now.UTC(), By: by}
		if _, err := claimRawPutWriteCredentialsIn(ctx, s, acct, app, env, wc, ""); err != nil {
			return nil, fmt.Errorf("objstore: record write credentials for %s/%s: %w", acct, app, err)
		}
	}
	bucket := rec.Provisioned.Bucket
	if err := claimRawConvergeWriterIn(ctx, s, p, acct, app, env, bucket); err != nil {
		return nil, err
	}
	sess, err := p.MintSession(ctx, WriterName(user), WriteScope{Bucket: bucket, Prefix: prefix}, ttl)
	if err != nil {
		return nil, err
	}
	// The exact check (spec §2.4): by AWS's own clock, was this session
	// issued after the revocation? The Deny compares to the second, so a
	// session less than a second clear of it is treated as caught.
	if rb := wc.RevokedBefore; rb != nil && sess.Issued.Before(rb.Add(time.Second)) {
		return nil, &RevocationSettlingError{Until: now.Add(rb.Add(time.Second).Sub(sess.Issued)).Add(clockBound)}
	}
	return &WriteCredential{Session: sess, Bucket: bucket, Region: rec.Provisioned.Region, Prefix: prefix}, nil
}

// revocationInstant is when a revocation made at now reaches: ε past the
// console's clock, rounded up to the whole second the policy carries, and
// never earlier than one already in force.
func revocationInstant(wc *WriteCredentials, now time.Time) time.Time {
	t := now.UTC().Add(clockBound).Truncate(time.Second).Add(time.Second)
	if wc.RevokedBefore != nil && wc.RevokedBefore.After(t) {
		t = wc.RevokedBefore.UTC()
	}
	return t
}

// claimRawRevokeWriteCredentialsIn is `carlos store credential --revoke`:
// every write credential of the store minted until now stops working once
// the writer's policy has propagated. The state object first, then the
// policy, which is the order write-then-validate relies on.
func claimRawRevokeWriteCredentialsIn(ctx context.Context, s release.Store, p Provisioner, acct, app, env string, now time.Time) (time.Time, error) {
	rec, _, err := writeStore(ctx, s, acct, app, env)
	if err != nil {
		return time.Time{}, err
	}
	if p, err = storeProvisioner(p, rec, acct, app, env); err != nil {
		return time.Time{}, err
	}
	wc, etag, err := GetWriteCredentialsIn(ctx, s, acct, app, env)
	if err != nil {
		return time.Time{}, err
	}
	if wc == nil {
		return time.Time{}, ErrNoWriteCredentials
	}
	t := revocationInstant(wc, now)
	wc.RevokedBefore = &t
	if _, err := claimRawPutWriteCredentialsIn(ctx, s, acct, app, env, wc, etag); err != nil {
		return time.Time{}, fmt.Errorf("objstore: record revocation for %s/%s: %w", acct, app, err)
	}
	if err := claimRawConvergeWriterIn(ctx, s, p, acct, app, env, rec.Provisioned.Bucket); err != nil {
		return time.Time{}, err
	}
	return t, nil
}

// MintWriteCredentialIn is claimRawMintWriteCredentialIn inside the app
// mutation, as every walk is.
func MintWriteCredentialIn(ctx context.Context, s release.Store, p Provisioner, acct, app, env, by, prefix string, ttl time.Duration, now time.Time) (claimResult0 *WriteCredential, claimResult1 error) {
	claimResult1 = release.WithAppMutation(ctx, s, acct, app, "objstore.MintWriteCredentialIn", func(claimContext context.Context) error {
		claimResult0, claimResult1 = claimRawMintWriteCredentialIn(claimContext, s, p, acct, app, env, by, prefix, ttl, now)
		return claimResult1
	})
	return
}

// RevokeWriteCredentialsIn is claimRawRevokeWriteCredentialsIn inside the
// app mutation.
func RevokeWriteCredentialsIn(ctx context.Context, s release.Store, p Provisioner, acct, app, env string, now time.Time) (claimResult0 time.Time, claimResult1 error) {
	claimResult1 = release.WithAppMutation(ctx, s, acct, app, "objstore.RevokeWriteCredentialsIn", func(claimContext context.Context) error {
		claimResult0, claimResult1 = claimRawRevokeWriteCredentialsIn(claimContext, s, p, acct, app, env, now)
		return claimResult1
	})
	return
}
