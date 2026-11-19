package mediaaws

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"unicode"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/carlosframework/platform/internal/storecfg"
)

// buckets is storecfg.Buckets over S3. Every call names the account expected
// to own the bucket, writes included, so no read or write ever lands on a
// bucket another account has taken the name of.
type buckets struct {
	account string
	api     S3API
}

// NewBuckets is the bucket settings adapter for buckets in accountID. With no
// account there is no owner to expect, and S3 would skip the check, so every
// call is refused and none reaches S3.
func NewBuckets(accountID string, api S3API) storecfg.Buckets {
	if accountID == "" {
		return noAccountBuckets{}
	}
	return &buckets{account: accountID, api: api}
}

// noAccountBuckets refuses every call: see NewBuckets.
type noAccountBuckets struct{}

var errNoAccount = &adapterError{op: "bucket settings", what: "no account to expect as the bucket's owner"}

func (noAccountBuckets) Inspect(context.Context, string) (storecfg.Facts, error) {
	return storecfg.Facts{}, errNoAccount
}

func (noAccountBuckets) PutUploads(context.Context, string, []string) error { return errNoAccount }

func (noAccountBuckets) DeleteUploads(context.Context, string) error { return errNoAccount }

func (noAccountBuckets) BucketTags(context.Context, string) (map[string]string, error) {
	return nil, errNoAccount
}

func (noAccountBuckets) PutBucketTags(context.Context, string, map[string]string) error {
	return errNoAccount
}

func (b *buckets) owner() *string { return aws.String(b.account) }

// Inspect reads what the bucket holds. A bucket of another account or in
// another region is an answer, not an error: Inspect stops there with the
// facts read so far, and Verify names the check that failed. Any other failed
// read is an error, because a setting that could not be read is not absent.
func (b *buckets) Inspect(ctx context.Context, bucket string) (storecfg.Facts, error) {
	var f storecfg.Facts
	if _, err := b.api.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(bucket), ExpectedBucketOwner: b.owner()}); err != nil {
		if isForbidden(err) {
			return f, nil
		}
		if region := redirectedRegion(err); region != "" {
			f.Region = region
			return f, nil
		}
		return f, opError("s3 HeadBucket", err)
	}
	f.Owner = b.account

	loc, err := b.api.GetBucketLocation(ctx, &s3.GetBucketLocationInput{Bucket: aws.String(bucket), ExpectedBucketOwner: b.owner()})
	if err != nil {
		return f, opError("s3 GetBucketLocation", err)
	}
	f.Region = regionOf(loc.LocationConstraint)
	if want := b.api.Options().Region; want != "" && f.Region != want {
		return f, nil
	}

	if f.Encryption, err = b.encryption(ctx, bucket); err != nil {
		return f, err
	}
	versioning, err := b.api.GetBucketVersioning(ctx, &s3.GetBucketVersioningInput{Bucket: aws.String(bucket), ExpectedBucketOwner: b.owner()})
	if err != nil {
		return f, opError("s3 GetBucketVersioning", err)
	}
	f.Versioning = string(versioning.Status)
	_, err = b.api.GetBucketPolicy(ctx, &s3.GetBucketPolicyInput{Bucket: aws.String(bucket), ExpectedBucketOwner: b.owner()})
	switch {
	case err == nil:
		f.HasPolicy = true
	case !isCode(err, "NoSuchBucketPolicy"):
		return f, opError("s3 GetBucketPolicy", err)
	}
	if f.Lifecycle, err = b.lifecycle(ctx, bucket); err != nil {
		return f, err
	}
	if f.CORS, err = b.cors(ctx, bucket); err != nil {
		return f, err
	}
	return f, nil
}

// redirectedRegion is the region S3 names when a bucket is not in the
// client's: HeadBucket answers 301 with no body and this header.
func redirectedRegion(err error) string {
	var re *smithyhttp.ResponseError
	if !errors.As(err, &re) || re.Response == nil || re.HTTPStatusCode() != http.StatusMovedPermanently {
		return ""
	}
	return re.Response.Header.Get("X-Amz-Bucket-Region")
}

// regionOf reads GetBucketLocation's answer: us-east-1 is the empty location
// and the legacy "EU" is eu-west-1.
func regionOf(c s3types.BucketLocationConstraint) string {
	switch c {
	case "":
		return "us-east-1"
	case s3types.BucketLocationConstraintEu:
		return "eu-west-1"
	}
	return string(c)
}

// encryption is the default encryption's algorithm, every KMS variant being
// "aws:kms".
func (b *buckets) encryption(ctx context.Context, bucket string) (string, error) {
	out, err := b.api.GetBucketEncryption(ctx, &s3.GetBucketEncryptionInput{Bucket: aws.String(bucket), ExpectedBucketOwner: b.owner()})
	if isCode(err, "ServerSideEncryptionConfigurationNotFoundError") {
		return "", nil
	}
	if err != nil {
		return "", opError("s3 GetBucketEncryption", err)
	}
	if out.ServerSideEncryptionConfiguration == nil {
		return "", nil
	}
	algorithm := ""
	for _, r := range out.ServerSideEncryptionConfiguration.Rules {
		if r.ApplyServerSideEncryptionByDefault == nil {
			continue
		}
		a := string(r.ApplyServerSideEncryptionByDefault.SSEAlgorithm)
		if strings.HasPrefix(a, "aws:kms") {
			return "aws:kms", nil
		}
		if algorithm == "" {
			algorithm = a
		}
	}
	return algorithm, nil
}

func (b *buckets) lifecycle(ctx context.Context, bucket string) ([]byte, error) {
	out, err := b.api.GetBucketLifecycleConfiguration(ctx, &s3.GetBucketLifecycleConfigurationInput{Bucket: aws.String(bucket), ExpectedBucketOwner: b.owner()})
	if isCode(err, "NoSuchLifecycleConfiguration") {
		return nil, nil
	}
	if err != nil {
		return nil, opError("s3 GetBucketLifecycleConfiguration", err)
	}
	rules := make([]storecfg.LifecycleRule, 0, len(out.Rules))
	for _, r := range out.Rules {
		rules = append(rules, canonicalRule(r))
	}
	return storecfg.CanonicalLifecycle(rules), nil
}

// canonicalRule is one lifecycle rule in storecfg's canonical form.
func canonicalRule(r s3types.LifecycleRule) storecfg.LifecycleRule {
	//lint:ignore SA1019 S3 can still return a rule scoped by the legacy top-level Prefix, and the canonical form has to see it
	out := storecfg.LifecycleRule{ID: aws.ToString(r.ID), Status: string(r.Status), Prefix: aws.ToString(r.Prefix), Other: unmodelled(r)}
	if r.Filter != nil && aws.ToString(r.Filter.Prefix) != "" {
		if out.Prefix != "" && out.Prefix != aws.ToString(r.Filter.Prefix) {
			out.Other = append(out.Other, "prefix")
		}
		out.Prefix = aws.ToString(r.Filter.Prefix)
	}
	if abort := r.AbortIncompleteMultipartUpload; abort != nil {
		if abort.DaysAfterInitiation == nil {
			out.Other = append(out.Other, "abort_incomplete_multipart_upload")
		}
		out.AbortIncompleteMultipartUploadDays = int(aws.ToInt32(abort.DaysAfterInitiation))
	}
	return out
}

// modelledRuleFields are the LifecycleRule settings the canonical form holds.
var modelledRuleFields = map[string]bool{"ID": true, "Status": true, "Prefix": true, "Filter": true, "AbortIncompleteMultipartUpload": true}

// unmodelled names every setting the canonical form does not hold, so a rule
// carrying one can never canonicalise to the platform's own. It reads the
// SDK's structs by reflection rather than listing today's fields: a setting
// an SDK upgrade adds is named without anyone remembering to add it here.
func unmodelled(r s3types.LifecycleRule) []string {
	other := setFields(reflect.ValueOf(r), "", modelledRuleFields)
	if r.Filter != nil {
		other = append(other, setFields(reflect.ValueOf(*r.Filter), "filter.", map[string]bool{"Prefix": true})...)
	}
	return other
}

// setFields names the exported fields of struct v that hold a value.
func setFields(v reflect.Value, prefix string, skip map[string]bool) []string {
	var names []string
	for i := range v.NumField() {
		field := v.Type().Field(i)
		if !field.IsExported() || skip[field.Name] {
			continue
		}
		value := v.Field(i)
		if value.IsZero() || (value.Kind() == reflect.Slice && value.Len() == 0) {
			continue
		}
		names = append(names, prefix+snakeCase(field.Name))
	}
	return names
}

// snakeCase is NoncurrentVersionExpiration as noncurrent_version_expiration.
func snakeCase(s string) string {
	var b strings.Builder
	for i, r := range s {
		if unicode.IsUpper(r) && i > 0 {
			b.WriteByte('_')
		}
		b.WriteRune(unicode.ToLower(r))
	}
	return b.String()
}

func (b *buckets) cors(ctx context.Context, bucket string) ([]byte, error) {
	out, err := b.api.GetBucketCors(ctx, &s3.GetBucketCorsInput{Bucket: aws.String(bucket), ExpectedBucketOwner: b.owner()})
	if isCode(err, "NoSuchCORSConfiguration") {
		return nil, nil
	}
	if err != nil {
		return nil, opError("s3 GetBucketCors", err)
	}
	rules := make([]storecfg.CORSRule, 0, len(out.CORSRules))
	for _, r := range out.CORSRules {
		rules = append(rules, canonicalCORSRule(r))
	}
	return storecfg.CanonicalCORS(rules), nil
}

// canonicalCORSRule is one CORS rule in storecfg's canonical form, which holds
// every field S3 has (TestCORSCoversEverySDKField).
func canonicalCORSRule(r s3types.CORSRule) storecfg.CORSRule {
	return storecfg.CORSRule{
		ID:             aws.ToString(r.ID),
		AllowedHeaders: r.AllowedHeaders,
		AllowedMethods: r.AllowedMethods,
		AllowedOrigins: r.AllowedOrigins,
		ExposeHeaders:  r.ExposeHeaders,
		MaxAgeSeconds:  int(aws.ToInt32(r.MaxAgeSeconds)),
	}
}

// PutUploads writes the platform's CORS and lifecycle rules, built from the
// same canonical JSON Verify later compares against.
func (b *buckets) PutUploads(ctx context.Context, bucket string, origins []string) error {
	var corsRules []storecfg.CORSRule
	if err := json.Unmarshal(storecfg.UploadsCORS(origins), &corsRules); err != nil {
		return &adapterError{op: "s3 PutBucketCors", what: "the canonical rule cannot be read"}
	}
	var lifecycleRules []storecfg.LifecycleRule
	if err := json.Unmarshal(storecfg.UploadsLifecycle(), &lifecycleRules); err != nil {
		return &adapterError{op: "s3 PutBucketLifecycleConfiguration", what: "the canonical rule cannot be read"}
	}
	cors := make([]s3types.CORSRule, 0, len(corsRules))
	for _, r := range corsRules {
		rule := s3types.CORSRule{
			AllowedHeaders: r.AllowedHeaders,
			AllowedMethods: r.AllowedMethods,
			AllowedOrigins: r.AllowedOrigins,
			ExposeHeaders:  r.ExposeHeaders,
			MaxAgeSeconds:  aws.Int32(int32(r.MaxAgeSeconds)),
		}
		if r.ID != "" {
			rule.ID = aws.String(r.ID)
		}
		cors = append(cors, rule)
	}
	lifecycle := make([]s3types.LifecycleRule, 0, len(lifecycleRules))
	for _, r := range lifecycleRules {
		lifecycle = append(lifecycle, s3types.LifecycleRule{
			ID:                             aws.String(r.ID),
			Status:                         s3types.ExpirationStatus(r.Status),
			Filter:                         &s3types.LifecycleRuleFilter{Prefix: aws.String(r.Prefix)},
			AbortIncompleteMultipartUpload: &s3types.AbortIncompleteMultipartUpload{DaysAfterInitiation: aws.Int32(int32(r.AbortIncompleteMultipartUploadDays))},
		})
	}
	if _, err := b.api.PutBucketCors(ctx, &s3.PutBucketCorsInput{
		Bucket:              aws.String(bucket),
		ExpectedBucketOwner: b.owner(),
		CORSConfiguration:   &s3types.CORSConfiguration{CORSRules: cors},
	}); err != nil {
		return opError("s3 PutBucketCors", err)
	}
	if _, err := b.api.PutBucketLifecycleConfiguration(ctx, &s3.PutBucketLifecycleConfigurationInput{
		Bucket:                 aws.String(bucket),
		ExpectedBucketOwner:    b.owner(),
		LifecycleConfiguration: &s3types.BucketLifecycleConfiguration{Rules: lifecycle},
	}); err != nil {
		return opError("s3 PutBucketLifecycleConfiguration", err)
	}
	return nil
}

// DeleteUploads removes the bucket's CORS and lifecycle configuration.
func (b *buckets) DeleteUploads(ctx context.Context, bucket string) error {
	if _, err := b.api.DeleteBucketCors(ctx, &s3.DeleteBucketCorsInput{Bucket: aws.String(bucket), ExpectedBucketOwner: b.owner()}); err != nil {
		return opError("s3 DeleteBucketCors", err)
	}
	if _, err := b.api.DeleteBucketLifecycle(ctx, &s3.DeleteBucketLifecycleInput{Bucket: aws.String(bucket), ExpectedBucketOwner: b.owner()}); err != nil {
		return opError("s3 DeleteBucketLifecycle", err)
	}
	return nil
}

// BucketTags answers every tag on the bucket; none is an empty map.
func (b *buckets) BucketTags(ctx context.Context, bucket string) (map[string]string, error) {
	out, err := b.api.GetBucketTagging(ctx, &s3.GetBucketTaggingInput{Bucket: aws.String(bucket), ExpectedBucketOwner: b.owner()})
	if isCode(err, "NoSuchTagSet") {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, opError("s3 GetBucketTagging", err)
	}
	tags := make(map[string]string, len(out.TagSet))
	for _, t := range out.TagSet {
		tags[aws.ToString(t.Key)] = aws.ToString(t.Value)
	}
	return tags, nil
}

// PutBucketTags replaces the bucket's whole tag set with tags.
func (b *buckets) PutBucketTags(ctx context.Context, bucket string, tags map[string]string) error {
	keys := make([]string, 0, len(tags))
	for k := range tags {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	set := make([]s3types.Tag, 0, len(keys))
	for _, k := range keys {
		set = append(set, s3types.Tag{Key: aws.String(k), Value: aws.String(tags[k])})
	}
	if _, err := b.api.PutBucketTagging(ctx, &s3.PutBucketTaggingInput{
		Bucket:              aws.String(bucket),
		ExpectedBucketOwner: b.owner(),
		Tagging:             &s3types.Tagging{TagSet: set},
	}); err != nil {
		return opError("s3 PutBucketTagging", err)
	}
	return nil
}
