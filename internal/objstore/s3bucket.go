// The bucket half of every backend (§3). Creating, emptying and deleting a
// bucket is plain S3 and identical on AWS, Hetzner, Linode and Backblaze, so
// it is written once here and embedded by each provider rather than copied
// into each one. Only the CREDENTIAL half varies by provider; see
// provisioner.go for why that split is the thing that lets CARLOS grant
// stores outside AWS at all.
package objstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

// s3API is the subset of *s3.Client the bucket half calls, narrowed so a test
// can stand a stub in for a live client without a network or credentials.
type s3API interface {
	CreateBucket(ctx context.Context, in *awss3.CreateBucketInput, optFns ...func(*awss3.Options)) (*awss3.CreateBucketOutput, error)
	HeadBucket(ctx context.Context, in *awss3.HeadBucketInput, optFns ...func(*awss3.Options)) (*awss3.HeadBucketOutput, error)
	DeleteBucket(ctx context.Context, in *awss3.DeleteBucketInput, optFns ...func(*awss3.Options)) (*awss3.DeleteBucketOutput, error)
	ListObjectsV2(ctx context.Context, in *awss3.ListObjectsV2Input, optFns ...func(*awss3.Options)) (*awss3.ListObjectsV2Output, error)
	DeleteObjects(ctx context.Context, in *awss3.DeleteObjectsInput, optFns ...func(*awss3.Options)) (*awss3.DeleteObjectsOutput, error)
}

// S3Config is where a deployment's object storage lives and who this console
// talks to it as: the coordinates every backend's bucket half needs.
//
// AccessKeyID/SecretKey are the CONSOLE's own administrative credential, not
// anything an app ever sees. They exist because the ambient AWS credential
// chain is the wrong default the moment the store backend is not the same
// provider as the control-plane bucket: a console whose own bucket is on
// Hetzner runs with Hetzner keys in AWS_ACCESS_KEY_ID, and if its store
// backend is AWS those keys would be exactly what it must not use. Leave them
// empty to keep the historical behaviour — the ambient chain — which is right
// whenever the two are the same provider.
type S3Config struct {
	// Region is where buckets are created, and the value delivered to the app
	// as <PREFIX>_REGION.
	Region string
	// Endpoint is "" for real AWS S3, or the S3-compatible base endpoint
	// otherwise (e.g. https://nbg1.your-objectstorage.com).
	Endpoint string
	// AccessKeyID and SecretKey, when both set, replace the ambient chain.
	AccessKeyID string
	SecretKey   string
}

// AWS reports whether these coordinates point at real AWS S3, which is what
// an empty endpoint means. Several behaviours below turn on it, and reading
// them as `cfg.AWS()` rather than `endpoint == ""` keeps the reason legible.
func (c S3Config) AWS() bool { return c.Endpoint == "" }

// S3ClientFor builds the S3 client every backend's bucket half runs on.
//
// The four non-AWS option lines mirror s3compat.Options' universal block line
// for line and MUST move in lockstep with it: BaseEndpoint + UsePathStyle are
// the addressing fix, and the checksum pair exists because default-on
// flexible checksums wrap bodies in aws-chunked framing some S3-compatibles
// reject — DeleteObjects (EmptyBucket's batch delete) is exactly a
// checksummed request, so dropping either checksum line silently breaks
// teardown against those stores. They are hand-rolled here rather than
// calling internal/s3compat.Options so that this package stays independent of
// CARLOS_S3_ENDPOINT: the control-plane bucket and an app's store need not be
// on the same provider, and s3compat's global answers only for the former.
//
// Not applied: s3compat's per-provider Quirks table (e.g. the Hetzner
// If-Match unquoting). Nothing in the bucket half issues a conditional write.
func S3ClientFor(ctx context.Context, cfg S3Config) (*awss3.Client, error) {
	opts := []func(*awsconfig.LoadOptions) error{awsconfig.WithRegion(cfg.Region)}
	if cfg.AccessKeyID != "" && cfg.SecretKey != "" {
		opts = append(opts, awsconfig.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(cfg.AccessKeyID, cfg.SecretKey, "")))
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("objstore: load aws config: %w", err)
	}
	return awss3.NewFromConfig(awsCfg, func(o *awss3.Options) {
		if !cfg.AWS() {
			o.BaseEndpoint = aws.String(cfg.Endpoint)
			o.UsePathStyle = true
			o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
			o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
		}
	}), nil
}

// s3Buckets is the bucket half itself, embedded by every backend in this
// package.
type s3Buckets struct {
	s3  s3API
	cfg S3Config
}

// ---- error classification ----------------------------------------------

// isNoSuchBucket reports whether err is S3's "bucket does not exist" answer.
// DeleteBucket and DeleteObjects surface the typed s3types.NoSuchBucket, but
// ListObjectsV2 has been observed to surface it only as a generic smithy
// APIError with code "NoSuchBucket" — so both forms are checked.
func isNoSuchBucket(err error) bool {
	var nsb *s3types.NoSuchBucket
	if errors.As(err, &nsb) {
		return true
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) && apiErr.ErrorCode() == "NoSuchBucket" {
		return true
	}
	return false
}

// errCode is the wire error code of err, or "" if it is not an API error.
func errCode(err error) string {
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		return apiErr.ErrorCode()
	}
	return ""
}

// ---- S3 -------------------------------------------------------------------

// EnsureBucket creates name if absent and answers the region it lives in.
//
// LocationConstraint is sent ONLY against real AWS. Every S3-compatible store
// CARLOS targets selects its region by hostname instead — Hetzner's nbg1
// endpoint makes nbg1 buckets, Linode's and Backblaze's the same — and their
// zonegroup names are not AWS region names, so sending an AWS-shaped
// constraint to them is at best ignored and at worst an InvalidLocation­Constraint
// on the very first grant. The region ANSWERED is the configured one either
// way, since that is the coordinate the app is handed.
//
// Two "already there" answers are success, which is what makes the grant
// walk's bucket step re-runnable:
//
//   - BucketAlreadyOwnedByYou, or a bare success (us-east-1's historical
//     quirk), is AWS and RGW saying the caller's own prior CreateBucket
//     already landed.
//   - BucketAlreadyExists followed by a HeadBucket this console's credential
//     can complete. The name is globally unique on every provider here, so
//     the raw error cannot distinguish "you already made this" from "someone
//     else got the name first" — but a HeadBucket that SUCCEEDS with our own
//     key settles it, because a foreign bucket answers 403 or 404 instead.
//     This costs AWS nothing (it returns OwnedByYou and never reaches here)
//     and is what keeps a re-run working on a store that reports the plainer
//     code.
//
// A BucketAlreadyExists whose HeadBucket also fails stays an error, with both
// halves named: that is a genuine collision with someone else's bucket, and
// silently adopting it would put an app's data somewhere nobody chose.
func (b *s3Buckets) EnsureBucket(ctx context.Context, name string) (string, error) {
	in := &awss3.CreateBucketInput{Bucket: aws.String(name)}
	if b.cfg.AWS() && b.cfg.Region != "" && b.cfg.Region != "us-east-1" {
		in.CreateBucketConfiguration = &s3types.CreateBucketConfiguration{
			LocationConstraint: s3types.BucketLocationConstraint(b.cfg.Region),
		}
	}
	if _, err := b.s3.CreateBucket(ctx, in); err != nil {
		var owned *s3types.BucketAlreadyOwnedByYou
		switch {
		case errors.As(err, &owned) || errCode(err) == "BucketAlreadyOwnedByYou":
		case errCode(err) == "BucketAlreadyExists":
			if _, herr := b.s3.HeadBucket(ctx, &awss3.HeadBucketInput{Bucket: aws.String(name)}); herr != nil {
				return "", fmt.Errorf("objstore: create bucket %q: %w (and it is not reachable with this deployment's own credentials: %v)", name, err, herr)
			}
		default:
			return "", fmt.Errorf("objstore: create bucket %q: %w", name, err)
		}
	}
	return b.cfg.Region, nil
}

// EmptyBucket deletes every object in name, paginating ListObjectsV2 and
// batching DeleteObjects at <=1000 keys (the API's own ceiling) so a crash
// mid-empty resumes cleanly on the next page. An absent bucket — including
// discovering that only partway through, on a later ListObjectsV2 page — is
// success: teardown resumed after a crash between DeleteBucket and DeleteUser
// re-runs this against a bucket that is already gone.
func (b *s3Buckets) EmptyBucket(ctx context.Context, name string) error {
	var token *string
	for {
		out, err := b.s3.ListObjectsV2(ctx, &awss3.ListObjectsV2Input{
			Bucket:            aws.String(name),
			ContinuationToken: token,
		})
		if err != nil {
			if isNoSuchBucket(err) {
				return nil
			}
			return fmt.Errorf("objstore: list objects in %q: %w", name, err)
		}
		if err := b.deleteObjectBatches(ctx, name, out.Contents); err != nil {
			return err
		}
		if !aws.ToBool(out.IsTruncated) {
			return nil
		}
		token = out.NextContinuationToken
	}
}

// deleteObjectBatches issues DeleteObjects in chunks of <=1000 keys, the
// API's own limit per call.
func (b *s3Buckets) deleteObjectBatches(ctx context.Context, bucket string, objs []s3types.Object) error {
	const batchSize = 1000
	for start := 0; start < len(objs); start += batchSize {
		end := start + batchSize
		if end > len(objs) {
			end = len(objs)
		}
		ids := make([]s3types.ObjectIdentifier, end-start)
		for i, obj := range objs[start:end] {
			ids[i] = s3types.ObjectIdentifier{Key: obj.Key}
		}
		out, err := b.s3.DeleteObjects(ctx, &awss3.DeleteObjectsInput{
			Bucket: aws.String(bucket),
			Delete: &s3types.Delete{Objects: ids},
		})
		if err != nil {
			if isNoSuchBucket(err) {
				return nil
			}
			return fmt.Errorf("objstore: delete objects in %q: %w", bucket, err)
		}
		// DeleteObjects is a 200-with-body API: a per-key failure (AccessDenied,
		// object-lock, ...) never surfaces as err — it lands in out.Errors while
		// the call itself reports success. Left unchecked, EmptyBucket returns
		// nil with objects still in the bucket, and Teardown then dies later at
		// DeleteBucket's BucketNotEmpty with no key and no reason, retrying
		// forever without ever naming the object that's actually stuck.
		if len(out.Errors) > 0 {
			first := out.Errors[0]
			return fmt.Errorf("objstore: delete objects in %q: %d failed, first %s: %s (%s)",
				bucket, len(out.Errors), aws.ToString(first.Key), aws.ToString(first.Code), aws.ToString(first.Message))
		}
	}
	return nil
}

// DeleteBucket removes name. Absent is success: it is the re-run shape after
// a crash right after a prior DeleteBucket succeeded but before that was
// recorded.
func (b *s3Buckets) DeleteBucket(ctx context.Context, name string) error {
	if _, err := b.s3.DeleteBucket(ctx, &awss3.DeleteBucketInput{Bucket: aws.String(name)}); err != nil {
		if isNoSuchBucket(err) {
			return nil
		}
		return fmt.Errorf("objstore: delete bucket %q: %w", name, err)
	}
	return nil
}
