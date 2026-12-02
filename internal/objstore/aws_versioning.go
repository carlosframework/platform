package objstore

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

// The AWS half of store versioning (store versioning spec §5, §6). Every
// call here is made with the console role's own credentials and is
// authorised by the switched host_store_versioning grant
// (infra/modules/region-host), action by action:
//
//	GetBucketVersioning              s3:GetBucketVersioning
//	PutBucketVersioning              s3:PutBucketVersioning
//	GetBucketLifecycleConfiguration  s3:GetLifecycleConfiguration
//	PutBucketLifecycleConfiguration  s3:PutLifecycleConfiguration
//	ListObjectVersions               s3:ListBucketVersions
//	DeleteObjects with VersionId     s3:DeleteObjectVersion (teardown only)
//	DeleteObject with VersionId      s3:DeleteObjectVersion (teardown, a key
//	                                 XML cannot carry; see xmlSafeKey)
//	HeadObject naming a VersionId    s3:GetObjectVersion (restore's lookup)
//	CopyObject from a version        s3:GetObjectVersion + s3:PutObject
//
// Add a call here and that table, and the module's, must move with it.

// s3VersionAPI is the subset of *s3.Client the Versioner calls, narrowed as
// s3API is so a test can stand a stub in.
type s3VersionAPI interface {
	GetBucketVersioning(ctx context.Context, in *awss3.GetBucketVersioningInput, optFns ...func(*awss3.Options)) (*awss3.GetBucketVersioningOutput, error)
	PutBucketVersioning(ctx context.Context, in *awss3.PutBucketVersioningInput, optFns ...func(*awss3.Options)) (*awss3.PutBucketVersioningOutput, error)
	GetBucketLifecycleConfiguration(ctx context.Context, in *awss3.GetBucketLifecycleConfigurationInput, optFns ...func(*awss3.Options)) (*awss3.GetBucketLifecycleConfigurationOutput, error)
	PutBucketLifecycleConfiguration(ctx context.Context, in *awss3.PutBucketLifecycleConfigurationInput, optFns ...func(*awss3.Options)) (*awss3.PutBucketLifecycleConfigurationOutput, error)
	ListObjectVersions(ctx context.Context, in *awss3.ListObjectVersionsInput, optFns ...func(*awss3.Options)) (*awss3.ListObjectVersionsOutput, error)
	DeleteObjects(ctx context.Context, in *awss3.DeleteObjectsInput, optFns ...func(*awss3.Options)) (*awss3.DeleteObjectsOutput, error)
	CopyObject(ctx context.Context, in *awss3.CopyObjectInput, optFns ...func(*awss3.Options)) (*awss3.CopyObjectOutput, error)
	HeadObject(ctx context.Context, in *awss3.HeadObjectInput, optFns ...func(*awss3.Options)) (*awss3.HeadObjectOutput, error)
	DeleteObject(ctx context.Context, in *awss3.DeleteObjectInput, optFns ...func(*awss3.Options)) (*awss3.DeleteObjectOutput, error)
}

var _ Versioner = (*awsProvisioner)(nil)

// versionAPI is the version client, or an error for a provisioner built
// without one (a test stub that never asked for it).
func (p *awsProvisioner) versionAPI() (s3VersionAPI, error) {
	if p.s3v == nil {
		return nil, ErrVersioningUnsupported
	}
	return p.s3v, nil
}

// versioningRule is the platform's one lifecycle rule for keepDays (spec
// §5.3): noncurrent versions expire keepDays after they stop being current,
// and a delete marker with nothing left under it is removed. There is no
// NewerNoncurrentVersions, so many overwrites cannot push the oldest version
// out early.
func versioningRule(keepDays int) s3types.LifecycleRule {
	return s3types.LifecycleRule{
		ID:                          aws.String(VersioningRuleID),
		Status:                      s3types.ExpirationStatusEnabled,
		Filter:                      &s3types.LifecycleRuleFilter{Prefix: aws.String("")},
		NoncurrentVersionExpiration: &s3types.NoncurrentVersionExpiration{NoncurrentDays: aws.Int32(int32(keepDays))},
		Expiration:                  &s3types.LifecycleExpiration{ExpiredObjectDeleteMarker: aws.Bool(true)},
	}
}

// ourRule reports whether r is exactly the platform's rule, and its
// retention. Anything set beyond the four settings versioningRule writes —
// including a field a later SDK adds, found by reflection — makes it not
// ours, so an operator's rule can never be mistaken for the platform's and
// replaced.
func ourRule(r s3types.LifecycleRule) (int, bool) {
	if aws.ToString(r.ID) != VersioningRuleID || r.Status != s3types.ExpirationStatusEnabled {
		return 0, false
	}
	//lint:ignore SA1019 S3 can still return a rule scoped by the legacy top-level Prefix, and a scoped rule is not ours
	if aws.ToString(r.Prefix) != "" {
		return 0, false
	}
	if f := r.Filter; f != nil && (aws.ToString(f.Prefix) != "" || anySet(reflect.ValueOf(*f), "Prefix")) {
		return 0, false
	}
	e := r.Expiration
	if e == nil || !aws.ToBool(e.ExpiredObjectDeleteMarker) || anySet(reflect.ValueOf(*e), "ExpiredObjectDeleteMarker") {
		return 0, false
	}
	n := r.NoncurrentVersionExpiration
	if n == nil || aws.ToInt32(n.NoncurrentDays) <= 0 || anySet(reflect.ValueOf(*n), "NoncurrentDays") {
		return 0, false
	}
	if anySet(reflect.ValueOf(r), "ID", "Status", "Prefix", "Filter", "Expiration", "NoncurrentVersionExpiration") {
		return 0, false
	}
	return int(aws.ToInt32(n.NoncurrentDays)), true
}

// anySet reports whether struct v has an exported field outside skip that
// holds a value.
func anySet(v reflect.Value, skip ...string) bool {
	for i := range v.NumField() {
		field := v.Type().Field(i)
		if !field.IsExported() || slices.Contains(skip, field.Name) {
			continue
		}
		value := v.Field(i)
		if value.IsZero() || (value.Kind() == reflect.Slice && value.Len() == 0) {
			continue
		}
		return true
	}
	return false
}

// readRule classifies the bucket's lifecycle configuration.
func (p *awsProvisioner) readRule(ctx context.Context, api s3VersionAPI, bucket string) (rule string, keepDays int, err error) {
	end := TraceFrom(ctx).Step("s3.lifecycleget")
	out, err := api.GetBucketLifecycleConfiguration(ctx, &awss3.GetBucketLifecycleConfigurationInput{Bucket: aws.String(bucket)})
	end()
	if hasCode(err, "NoSuchLifecycleConfiguration") {
		return RuleNone, 0, nil
	}
	if err != nil {
		return "", 0, fmt.Errorf("objstore: read lifecycle of %q: %w", bucket, err)
	}
	if len(out.Rules) == 0 {
		return RuleNone, 0, nil
	}
	if len(out.Rules) == 1 {
		if days, ok := ourRule(out.Rules[0]); ok {
			return RuleOurs, days, nil
		}
	}
	return RuleForeign, 0, nil
}

// hasCode reports whether err is an S3 API error with code.
func hasCode(err error, code string) bool {
	var apiErr smithy.APIError
	return err != nil && errors.As(err, &apiErr) && apiErr.ErrorCode() == code
}

// EnsureVersioning writes the platform's rule (refusing a configuration
// holding anything else) and then sets versioning (spec §5.4). Both writes
// are idempotent; the rule is skipped when it is already exactly right.
func (p *awsProvisioner) EnsureVersioning(ctx context.Context, bucket string, want VersioningWant) error {
	if !ValidKeepDays(want.KeepDays) {
		return fmt.Errorf("objstore: versioning keep_days %d is outside %d-%d", want.KeepDays, MinKeepDays, MaxKeepDays)
	}
	api, err := p.versionAPI()
	if err != nil {
		return err
	}
	rule, days, err := p.readRule(ctx, api, bucket)
	if err != nil {
		return err
	}
	if rule == RuleForeign {
		return ErrLifecycleInUse
	}
	if rule != RuleOurs || days != want.KeepDays {
		end := TraceFrom(ctx).Step("s3.lifecycleput")
		_, err := api.PutBucketLifecycleConfiguration(ctx, &awss3.PutBucketLifecycleConfigurationInput{
			Bucket:                 aws.String(bucket),
			LifecycleConfiguration: &s3types.BucketLifecycleConfiguration{Rules: []s3types.LifecycleRule{versioningRule(want.KeepDays)}},
		})
		end()
		if err != nil {
			return fmt.Errorf("objstore: write lifecycle of %q: %w", bucket, err)
		}
	}
	end := TraceFrom(ctx).Step("s3.putversioning")
	_, err = api.PutBucketVersioning(ctx, &awss3.PutBucketVersioningInput{
		Bucket:                  aws.String(bucket),
		VersioningConfiguration: &s3types.VersioningConfiguration{Status: s3types.BucketVersioningStatusEnabled},
	})
	end()
	if err != nil {
		return fmt.Errorf("objstore: set versioning of %q: %w", bucket, err)
	}
	return nil
}

// ReadVersioning reports the bucket's versioning status and rule.
func (p *awsProvisioner) ReadVersioning(ctx context.Context, bucket string) (BucketVersioning, error) {
	api, err := p.versionAPI()
	if err != nil {
		return BucketVersioning{}, err
	}
	out, err := api.GetBucketVersioning(ctx, &awss3.GetBucketVersioningInput{Bucket: aws.String(bucket)})
	if err != nil {
		return BucketVersioning{}, fmt.Errorf("objstore: read versioning of %q: %w", bucket, err)
	}
	rule, days, err := p.readRule(ctx, api, bucket)
	if err != nil {
		return BucketVersioning{}, err
	}
	return BucketVersioning{Status: string(out.Status), Rule: rule, KeepDays: days}, nil
}

// ListVersions lists one page of key's versions and delete markers, newest
// first. S3 lists by key and, within a key, newest first, with versions and
// delete markers in two arrays of one ordered page, so the page is merged by
// time. after resumes after that version of key (KeyMarker key,
// VersionIdMarker after); next is set only while the listing is still on
// key.
func (p *awsProvisioner) ListVersions(ctx context.Context, bucket, key, after string, max int) ([]ObjectVersion, string, error) {
	api, err := p.versionAPI()
	if err != nil {
		return nil, "", err
	}
	if max <= 0 || max > MaxListedVersions {
		max = MaxListedVersions
	}
	in := &awss3.ListObjectVersionsInput{Bucket: aws.String(bucket), Prefix: aws.String(key), MaxKeys: aws.Int32(int32(max))}
	if after != "" {
		in.KeyMarker, in.VersionIdMarker = aws.String(key), aws.String(after)
	}
	page, err := ListObjectVersionsPage(ctx, api, in)
	if err != nil {
		return nil, "", fmt.Errorf("objstore: list versions of %q in %q: %w", key, bucket, err)
	}
	var out []ObjectVersion
	for _, v := range page.Versions {
		if aws.ToString(v.Key) == key {
			out = append(out, ObjectVersion{VersionID: aws.ToString(v.VersionId), Current: aws.ToBool(v.IsLatest),
				Size: aws.ToInt64(v.Size), Modified: aws.ToTime(v.LastModified)})
		}
	}
	for _, m := range page.DeleteMarkers {
		if aws.ToString(m.Key) == key {
			out = append(out, ObjectVersion{VersionID: aws.ToString(m.VersionId), Current: aws.ToBool(m.IsLatest),
				DeleteMarker: true, Modified: aws.ToTime(m.LastModified)})
		}
	}
	sortVersions(out)
	if len(out) > max {
		out = out[:max]
	}
	next := ""
	if aws.ToBool(page.IsTruncated) && aws.ToString(page.NextKeyMarker) == key && aws.ToString(page.NextVersionIdMarker) != "" {
		next = aws.ToString(page.NextVersionIdMarker)
	}
	return out, next, nil
}

// StatVersion reports one version of key by its id (spec §6.4, Astra round
// 1 P1): a HEAD naming the version, so a version is found however many newer
// ones a writer has piled on top of it. A HEAD of a delete marker answers
// 405; an id that is not one of key's answers 404 (or 400 for one S3 cannot
// parse). Whether it is current comes from the first entry of a one-entry
// version listing of key: S3 lists key itself before any longer key it
// prefixes, newest first, and HeadObject without a version would need
// s3:GetObject, which the console role does not hold.
func (p *awsProvisioner) StatVersion(ctx context.Context, bucket, key, versionID string) (ObjectVersion, error) {
	api, err := p.versionAPI()
	if err != nil {
		return ObjectVersion{}, err
	}
	out := ObjectVersion{VersionID: versionID}
	head, err := api.HeadObject(ctx, &awss3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String(key), VersionId: aws.String(versionID)})
	switch status := httpStatus(err); {
	case err == nil:
		out.Size, out.Modified = aws.ToInt64(head.ContentLength), aws.ToTime(head.LastModified)
	case status == 405:
		out.DeleteMarker = true
	case status == 400 || status == 404:
		return ObjectVersion{}, ErrNoSuchVersion
	default:
		return ObjectVersion{}, fmt.Errorf("objstore: head %q version %q in %q: %w", key, versionID, bucket, err)
	}
	latest, err := ListObjectVersionsPage(ctx, api, &awss3.ListObjectVersionsInput{Bucket: aws.String(bucket), Prefix: aws.String(key), MaxKeys: aws.Int32(1)})
	if err != nil {
		return ObjectVersion{}, fmt.Errorf("objstore: find the current version of %q in %q: %w", key, bucket, err)
	}
	for _, v := range latest.Versions {
		out.Current = out.Current || aws.ToString(v.Key) == key && aws.ToBool(v.IsLatest) && aws.ToString(v.VersionId) == versionID
	}
	for _, m := range latest.DeleteMarkers {
		out.Current = out.Current || aws.ToString(m.Key) == key && aws.ToBool(m.IsLatest) && aws.ToString(m.VersionId) == versionID
	}
	return out, nil
}

// httpStatus is the HTTP status of an AWS response error, 0 for anything
// else.
func httpStatus(err error) int {
	var re *awshttp.ResponseError
	if errors.As(err, &re) {
		return re.HTTPStatusCode()
	}
	return 0
}

// sortVersions orders one key's versions newest first, the current one
// ahead of any other with the same time.
func sortVersions(vs []ObjectVersion) {
	sort.SliceStable(vs, func(i, j int) bool {
		if !vs[i].Modified.Equal(vs[j].Modified) {
			return vs[i].Modified.After(vs[j].Modified)
		}
		return vs[i].Current && !vs[j].Current
	})
}

// RestoreVersion copies versionID of key onto key (spec §6.4). The copy keeps
// the version's metadata and carries no tags (TaggingDirective REPLACE with
// none), so a scan verdict never rides along onto bytes the scanner has not
// judged under the new version id, and the console role needs no tagging
// permission for it.
func (p *awsProvisioner) RestoreVersion(ctx context.Context, bucket, key, versionID string) (string, error) {
	api, err := p.versionAPI()
	if err != nil {
		return "", err
	}
	out, err := api.CopyObject(ctx, &awss3.CopyObjectInput{
		Bucket:            aws.String(bucket),
		Key:               aws.String(key),
		CopySource:        aws.String(copySource(bucket, key, versionID)),
		MetadataDirective: s3types.MetadataDirectiveCopy,
		TaggingDirective:  s3types.TaggingDirectiveReplace,
	})
	if err != nil {
		return "", fmt.Errorf("objstore: restore %q version %q in %q: %w", key, versionID, bucket, err)
	}
	return aws.ToString(out.VersionId), nil
}

// copySource is CopyObject's source, bucket/key?versionId=id, with the key
// and id percent-encoded: everything but unreserved characters and the
// key's slashes, so a "+" or a space in a key cannot be read back as
// something else.
func copySource(bucket, key, versionID string) string {
	return bucket + "/" + percentEncode(key, true) + "?versionId=" + percentEncode(versionID, false)
}

func percentEncode(s string, keepSlash bool) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9',
			c == '-', c == '_', c == '.', c == '~', keepSlash && c == '/':
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&15])
		}
	}
	return b.String()
}

// EmptyVersions deletes every version and delete marker in bucket, a page at
// a time, so a crash resumes on the next run. An absent bucket is success,
// as in EmptyBucket, and a per-key failure is surfaced the same way.
func (p *awsProvisioner) EmptyVersions(ctx context.Context, bucket string) error {
	api, err := p.versionAPI()
	if err != nil {
		return err
	}
	for {
		// Every round lists from the top (below), so an app still writing
		// while its store is destroyed could keep this going: the walk's
		// context deadline is the bound, and the next run resumes.
		if err := ctx.Err(); err != nil {
			return err
		}
		page, err := ListObjectVersionsPage(ctx, api, &awss3.ListObjectVersionsInput{Bucket: aws.String(bucket)})
		if err != nil {
			if isNoSuchBucket(err) {
				return nil
			}
			return fmt.Errorf("objstore: list versions in %q: %w", bucket, err)
		}
		ids := make([]s3types.ObjectIdentifier, 0, len(page.Versions)+len(page.DeleteMarkers))
		for _, v := range page.Versions {
			ids = append(ids, s3types.ObjectIdentifier{Key: v.Key, VersionId: v.VersionId})
		}
		for _, m := range page.DeleteMarkers {
			ids = append(ids, s3types.ObjectIdentifier{Key: m.Key, VersionId: m.VersionId})
		}
		if len(ids) == 0 {
			return nil
		}
		if err := deleteIdentifierBatches(ctx, api, bucket, ids); err != nil {
			return err
		}
		// Deleting what this page listed changes what the next listing
		// starts from, so every round lists from the top again rather than
		// following a marker into entries that are already gone.
	}
}

// deleteIdentifierBatches is deleteObjectBatches for version identifiers. A
// key that DeleteObjects' XML body cannot carry is deleted on its own by URL
// instead, so such a key can never leave a destroyed store's bucket standing.
func deleteIdentifierBatches(ctx context.Context, api s3VersionAPI, bucket string, all []s3types.ObjectIdentifier) error {
	ids := all[:0:0]
	for _, id := range all {
		if xmlSafeKey(aws.ToString(id.Key)) {
			ids = append(ids, id)
			continue
		}
		if err := deleteVersionByURL(ctx, api, bucket, id); err != nil {
			return err
		}
	}
	const batchSize = 1000
	for start := 0; start < len(ids); start += batchSize {
		end := min(start+batchSize, len(ids))
		out, err := api.DeleteObjects(ctx, &awss3.DeleteObjectsInput{
			Bucket: aws.String(bucket),
			Delete: &s3types.Delete{Objects: ids[start:end]},
		})
		if err != nil {
			if isNoSuchBucket(err) {
				return nil
			}
			return fmt.Errorf("objstore: delete versions in %q: %w", bucket, err)
		}
		if len(out.Errors) > 0 {
			first := out.Errors[0]
			return fmt.Errorf("objstore: delete versions in %q: %d failed, first %s version %s: %s (%s)",
				bucket, len(out.Errors), aws.ToString(first.Key), aws.ToString(first.VersionId),
				aws.ToString(first.Code), aws.ToString(first.Message))
		}
	}
	return nil
}
