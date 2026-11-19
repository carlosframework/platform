// Package storecfg is the bucket-settings half of a store's provenance for
// media conversion and browser uploads (media conversion spec §5.2, §5.6):
// what a bucket's settings are, whether they are the ones conversion relies
// on, and the one CORS rule and one lifecycle rule the platform writes.
//
// It is provider-neutral and imports the standard library only, so it links
// no cloud SDK (TestStorecfgLinksNoCloudSDK). Buckets is the seam; the AWS
// adapter lives in internal/mediaaws (plan 3), and Fake serves the tests.
// The caller turns the store record's objstore.Uploads into Want's two
// hashes.
package storecfg

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Facts is what a bucket holds, as Buckets.Inspect reads it.
//
// Owner is the cloud account that owns the bucket, "" when it is not the
// account the adapter asked about. Region is where the bucket lives.
// Encryption is the default encryption rule's algorithm: "", "AES256"
// (SSE-S3) or "aws:kms" (any KMS variant). Versioning is "", "Enabled" or
// "Suspended" ("" only for a bucket that was never versioned). CORS and
// Lifecycle are the canonical JSON (CanonicalCORS, CanonicalLifecycle) of
// what the bucket holds, nil when it holds none.
type Facts struct {
	Owner, Region, Encryption, Versioning string
	HasPolicy                             bool
	CORS, Lifecycle                       []byte
}

// Buckets reads and writes the settings Verify and the uploads verbs need.
// No method may be called inside a SQLite transaction.
type Buckets interface {
	Inspect(ctx context.Context, bucket string) (Facts, error)
	// PutUploads writes UploadsCORS(origins) and UploadsLifecycle(),
	// replacing whatever CORS and lifecycle configuration the bucket held.
	// The caller has checked that what it replaces is the platform's own.
	PutUploads(ctx context.Context, bucket string, origins []string) error
	// DeleteUploads removes the bucket's CORS and lifecycle configuration.
	DeleteUploads(ctx context.Context, bucket string) error
	// BucketTags answers every tag on the bucket: an empty map when it has
	// none (S3's NoSuchTagSet is not an error). Any error means the tags
	// are unknown, and every caller fails closed on it. A backend that
	// cannot hold bucket tags answers ErrTagsUnsupported, so a store there
	// can never be verified.
	BucketTags(ctx context.Context, bucket string) (map[string]string, error)
	// PutBucketTags REPLACES every tag on the bucket with tags, as S3's
	// PutBucketTagging does. Call it through WriteIncarnation, which keeps
	// the tags the platform does not own.
	PutBucketTags(ctx context.Context, bucket string, tags map[string]string) error
}

// IncarnationTag is the bucket tag carrying a store's incarnation (media
// conversion spec amendment A3). It shares no name with any tag the
// platform already writes: managed fleet buckets carry carlos:deployment and
// carlos:fleet, the scanner's carlos-scan, carlos-scan-version and
// carlos-scan-at are OBJECT tags, and the aws: prefix is AWS's own.
// Tenants cannot write bucket tags at all; the store user's policy grants
// object actions only.
const IncarnationTag = "carlos-media-incarnation"

// MaxBucketTags is S3's limit on tags per bucket.
const MaxBucketTags = 50

// ErrTagsUnsupported is a storage backend with no bucket tags. Conversion
// needs the incarnation on the bucket, so a store there is never eligible.
var ErrTagsUnsupported = errors.New("storecfg: this storage backend cannot hold bucket tags, which media conversion needs")

// NewIncarnation is 32 hex characters from 16 bytes of crypto/rand.
func NewIncarnation() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("storecfg: incarnation: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// ValidIncarnation is the shape NewIncarnation makes.
func ValidIncarnation(s string) bool {
	if len(s) != 32 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil && strings.ToLower(s) == s
}

// ReadIncarnation is the incarnation tag on the bucket, "" when it has
// none. An error means it is unknown: the caller must treat the store as
// not eligible, never as untagged.
func ReadIncarnation(ctx context.Context, b Buckets, bucket string) (string, error) {
	tags, err := b.BucketTags(ctx, bucket)
	if err != nil {
		return "", fmt.Errorf("storecfg: read tags of %s: %w", bucket, err)
	}
	return tags[IncarnationTag], nil
}

// WriteIncarnation tags the bucket with inc, keeping every other tag it
// carries: PutBucketTagging replaces the whole set, so the set is read
// first, and a bucket whose tags cannot be read is not written. A bucket
// already at S3's tag limit without the platform's tag is refused rather
// than stripped of one of its own.
func WriteIncarnation(ctx context.Context, b Buckets, bucket, inc string) error {
	if !ValidIncarnation(inc) {
		return fmt.Errorf("storecfg: incarnation %q is not 32 lowercase hex characters", inc)
	}
	tags, err := b.BucketTags(ctx, bucket)
	if err != nil {
		return fmt.Errorf("storecfg: read tags of %s before tagging it: %w", bucket, err)
	}
	merged := make(map[string]string, len(tags)+1)
	for k, v := range tags {
		merged[k] = v
	}
	merged[IncarnationTag] = inc
	if len(merged) > MaxBucketTags {
		return fmt.Errorf("storecfg: %s already carries %d tags, S3's limit; it has no room for %s", bucket, len(tags), IncarnationTag)
	}
	if err := b.PutBucketTags(ctx, bucket, merged); err != nil {
		return fmt.Errorf("storecfg: tag %s: %w", bucket, err)
	}
	return nil
}

// CORSRule is one CORS rule in canonical form. It carries every field an S3
// CORS rule has, so an adapter can convert what a bucket holds losslessly.
type CORSRule struct {
	ID             string   `json:"id,omitempty"`
	AllowedHeaders []string `json:"allowed_headers"`
	AllowedMethods []string `json:"allowed_methods"`
	AllowedOrigins []string `json:"allowed_origins"`
	ExposeHeaders  []string `json:"expose_headers"`
	MaxAgeSeconds  int      `json:"max_age_seconds"`
}

// LifecycleRule is one lifecycle rule in canonical form. Prefix is the
// rule's prefix filter (the deprecated top-level prefix and the filter's
// prefix are the same thing). Other names every setting the rule carries
// beyond those modelled here (an expiration, a transition, a tag or size
// filter, a noncurrent-version action), one name each, so that a rule with
// any of them can never canonicalise to the platform's own rule. An adapter
// that meets a setting it cannot name must still add an entry for it.
type LifecycleRule struct {
	ID                                 string   `json:"id"`
	Prefix                             string   `json:"prefix"`
	Status                             string   `json:"status"`
	AbortIncompleteMultipartUploadDays int      `json:"abort_incomplete_multipart_upload_days,omitempty"`
	Other                              []string `json:"other,omitempty"`
}

// CanonicalCORS is the canonical JSON of a bucket's CORS rules: the rules in
// the order the bucket holds them, each list inside a rule sorted, so the
// order a backend reports values in cannot change the bytes. No rules is nil.
func CanonicalCORS(rules []CORSRule) []byte {
	if len(rules) == 0 {
		return nil
	}
	out := make([]CORSRule, len(rules))
	for i, r := range rules {
		out[i] = CORSRule{
			ID:             r.ID,
			AllowedHeaders: sortedCopy(r.AllowedHeaders),
			AllowedMethods: sortedCopy(r.AllowedMethods),
			AllowedOrigins: sortedCopy(r.AllowedOrigins),
			ExposeHeaders:  sortedCopy(r.ExposeHeaders),
			MaxAgeSeconds:  r.MaxAgeSeconds,
		}
	}
	return mustJSON(out)
}

// CanonicalLifecycle is the canonical JSON of a bucket's lifecycle rules, in
// the order the bucket holds them, each rule's Other sorted. No rules is nil.
func CanonicalLifecycle(rules []LifecycleRule) []byte {
	if len(rules) == 0 {
		return nil
	}
	out := make([]LifecycleRule, len(rules))
	for i, r := range rules {
		r.Other = sortedCopy(r.Other)
		if len(r.Other) == 0 {
			r.Other = nil
		}
		out[i] = r
	}
	return mustJSON(out)
}

// UploadsLifecycleID names the platform's one lifecycle rule.
const UploadsLifecycleID = "carlos-abort-multipart"

// UploadsCORSRules is the platform's one CORS rule for browser uploads
// (spec §5.6): GET, HEAD and PUT from the given origins, any request header,
// ETag exposed (a multipart upload reads each part's ETag back), cached for
// an hour.
func UploadsCORSRules(origins []string) []CORSRule {
	return []CORSRule{{
		AllowedHeaders: []string{"*"},
		AllowedMethods: []string{"GET", "HEAD", "PUT"},
		AllowedOrigins: sortedCopy(origins),
		ExposeHeaders:  []string{"ETag"},
		MaxAgeSeconds:  3600,
	}}
}

// UploadsLifecycleRules is the platform's one lifecycle rule: abort every
// incomplete multipart upload a day after it started, across the bucket.
func UploadsLifecycleRules() []LifecycleRule {
	return []LifecycleRule{{
		ID:                                 UploadsLifecycleID,
		Prefix:                             "",
		Status:                             "Enabled",
		AbortIncompleteMultipartUploadDays: 1,
	}}
}

// UploadsCORS is the canonical JSON of UploadsCORSRules(origins). The order
// of origins does not change the bytes.
func UploadsCORS(origins []string) []byte { return CanonicalCORS(UploadsCORSRules(origins)) }

// UploadsLifecycle is the canonical JSON of UploadsLifecycleRules().
func UploadsLifecycle() []byte { return CanonicalLifecycle(UploadsLifecycleRules()) }

// Hash is the hex SHA-256 of b, the form objstore.Uploads records.
func Hash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// The checks Verify runs, in its order. Each names a media.check.* row of
// the copy deck.
const (
	CheckName       = "name"
	CheckOwner      = "owner"
	CheckRegion     = "region"
	CheckEncryption = "encryption"
	CheckVersioning = "versioning"
	CheckPolicy     = "policy"
	CheckLifecycle  = "lifecycle"
	CheckCORS       = "cors"
)

// Checks lists every check in Verify's order.
var Checks = []string{CheckName, CheckOwner, CheckRegion, CheckEncryption,
	CheckVersioning, CheckPolicy, CheckLifecycle, CheckCORS}

// Want is what a store's bucket must be for conversion. Bucket is the
// bucket the store record names; MintedName the name this deployment would
// mint for the store; Account this deployment's cloud account; Region the
// store's region. LifecycleHash and CORSHash are the hashes the store
// record says the platform wrote (objstore.Uploads), "" when it wrote
// nothing.
type Want struct {
	Bucket, MintedName, Account, Region string
	LifecycleHash, CORSHash             string
}

// Verify answers "" when f is a bucket conversion may rely on, else the first
// failing check: the bucket has the name the platform would mint, belongs to
// the deployment's account, is in the store's region, uses SSE-S3 (not
// SSE-KMS, and not none), has never been versioned, has no bucket policy,
// and holds no lifecycle or CORS configuration the platform did not write.
//
// A Want field left empty fails its check rather than matching an empty
// fact: an unset account id must never let a bucket of unknown ownership
// through.
func Verify(f Facts, want Want) (check string) {
	switch {
	case want.MintedName == "" || want.Bucket != want.MintedName:
		return CheckName
	case want.Account == "" || f.Owner != want.Account:
		return CheckOwner
	case want.Region == "" || f.Region != want.Region:
		return CheckRegion
	case f.Encryption != "AES256":
		return CheckEncryption
	case f.Versioning != "":
		return CheckVersioning
	case f.HasPolicy:
		return CheckPolicy
	}
	if !recorded(f.Lifecycle, want.LifecycleHash) {
		return CheckLifecycle
	}
	if !recorded(f.CORS, want.CORSHash) {
		return CheckCORS
	}
	return ""
}

// recorded: the bucket holds no such configuration, or holds exactly what the
// platform recorded writing.
func recorded(held []byte, hash string) bool {
	if len(held) == 0 {
		return true
	}
	return hash != "" && Hash(held) == hash
}

func sortedCopy(v []string) []string {
	out := slices.Clone(v)
	if out == nil {
		out = []string{}
	}
	slices.Sort(out)
	return out
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic("storecfg: canonical json: " + err.Error()) // plain structs of strings and ints
	}
	return b
}
