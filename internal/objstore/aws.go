// The AWS provisioner (§3): S3 + IAM behind the Provisioner seam, path-scoped
// to exactly the bucket a store's user owns. Every idempotence mapping here is
// load-bearing — the grant, rotate and teardown walks in this package are
// re-runnable after a half-failure only because each verb below treats
// "already exists" and "already gone" as success rather than error.
package objstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

// policyName is the inline policy every store user carries. One name, one
// document per user — PutUserPolicy overwrites it wholesale, so there is
// nothing to merge or version.
const policyName = "carlos-store"

// s3API is the subset of *s3.Client awsProvisioner calls, narrowed so a test
// can stand a stub in for a live client without a network or credentials.
type s3API interface {
	CreateBucket(ctx context.Context, in *awss3.CreateBucketInput, optFns ...func(*awss3.Options)) (*awss3.CreateBucketOutput, error)
	DeleteBucket(ctx context.Context, in *awss3.DeleteBucketInput, optFns ...func(*awss3.Options)) (*awss3.DeleteBucketOutput, error)
	ListObjectsV2(ctx context.Context, in *awss3.ListObjectsV2Input, optFns ...func(*awss3.Options)) (*awss3.ListObjectsV2Output, error)
	DeleteObjects(ctx context.Context, in *awss3.DeleteObjectsInput, optFns ...func(*awss3.Options)) (*awss3.DeleteObjectsOutput, error)
	// The three hardening puts EnsureBucket applies after CreateBucket — each
	// a wholesale overwrite, so re-running the bucket step re-applies (and
	// repairs) them.
	PutPublicAccessBlock(ctx context.Context, in *awss3.PutPublicAccessBlockInput, optFns ...func(*awss3.Options)) (*awss3.PutPublicAccessBlockOutput, error)
	PutBucketVersioning(ctx context.Context, in *awss3.PutBucketVersioningInput, optFns ...func(*awss3.Options)) (*awss3.PutBucketVersioningOutput, error)
	PutBucketEncryption(ctx context.Context, in *awss3.PutBucketEncryptionInput, optFns ...func(*awss3.Options)) (*awss3.PutBucketEncryptionOutput, error)
}

// iamAPI is the subset of *iam.Client awsProvisioner calls.
type iamAPI interface {
	CreateUser(ctx context.Context, in *iam.CreateUserInput, optFns ...func(*iam.Options)) (*iam.CreateUserOutput, error)
	GetUser(ctx context.Context, in *iam.GetUserInput, optFns ...func(*iam.Options)) (*iam.GetUserOutput, error)
	PutUserPolicy(ctx context.Context, in *iam.PutUserPolicyInput, optFns ...func(*iam.Options)) (*iam.PutUserPolicyOutput, error)
	DeleteUserPolicy(ctx context.Context, in *iam.DeleteUserPolicyInput, optFns ...func(*iam.Options)) (*iam.DeleteUserPolicyOutput, error)
	DeleteUser(ctx context.Context, in *iam.DeleteUserInput, optFns ...func(*iam.Options)) (*iam.DeleteUserOutput, error)
	CreateAccessKey(ctx context.Context, in *iam.CreateAccessKeyInput, optFns ...func(*iam.Options)) (*iam.CreateAccessKeyOutput, error)
	DeleteAccessKey(ctx context.Context, in *iam.DeleteAccessKeyInput, optFns ...func(*iam.Options)) (*iam.DeleteAccessKeyOutput, error)
	ListAccessKeys(ctx context.Context, in *iam.ListAccessKeysInput, optFns ...func(*iam.Options)) (*iam.ListAccessKeysOutput, error)
}

// awsProvisioner implements Provisioner against real AWS S3 + IAM.
type awsProvisioner struct {
	s3     s3API
	iam    iamAPI
	region string
}

var _ Provisioner = (*awsProvisioner)(nil)

// NewAWSProvisioner builds a Provisioner against AWS S3 and IAM in region.
// The S3 client applies s3compat-style options when endpoint is non-empty
// (hand-rolled here rather than calling internal/s3compat.Options directly,
// so this package stays independent of CARLOS_S3_ENDPOINT — the
// deployment's Endpoint is threaded in explicitly instead). These four lines
// mirror s3compat.Options' universal (non-AWS) block line for line and MUST
// move in lockstep with it: BaseEndpoint + UsePathStyle are the addressing
// fix, and the checksum pair exists because default-on flexible checksums
// wrap bodies in aws-chunked framing some S3-compatibles reject — DeleteObjects
// (EmptyBucket's batch delete) is exactly a checksummed request, so dropping
// either checksum line silently breaks teardown against those stores. Not
// applied: s3compat's per-provider Quirks table (e.g. the Hetzner If-Match
// unquoting) — none of it is conditional writes, which this provisioner
// never issues.
//
// The IAM client never takes an endpoint override: IAM has no S3-compatible
// twin, so a non-AWS backend (endpoint set, "aws" backend) still means
// IAM-against-real-AWS in v1 — there is nothing else for it to point at.
func NewAWSProvisioner(ctx context.Context, region, endpoint string) (Provisioner, error) {
	s3Client, err := S3ClientFor(ctx, region, endpoint)
	if err != nil {
		return nil, err
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
	if err != nil {
		return nil, fmt.Errorf("objstore: load aws config: %w", err)
	}
	iamClient := iam.NewFromConfig(cfg)
	return &awsProvisioner{s3: s3Client, iam: iamClient, region: region}, nil
}

// S3ClientFor builds a bare *s3.Client the same way NewAWSProvisioner builds
// its own — region + the s3compat-style option layering (BaseEndpoint,
// UsePathStyle, the checksum pair) applied only when endpoint is non-empty —
// for callers that need the raw client rather than the Provisioner seam.
// The economics storage sweep (console.sizeProvisionedStore) is the first:
// it sizes a tenant's provisioned bucket directly, with no IAM involved.
func S3ClientFor(ctx context.Context, region, endpoint string) (*awss3.Client, error) {
	cfg, err := awsconfig.LoadDefaultConfig(ctx, awsconfig.WithRegion(region))
	if err != nil {
		return nil, fmt.Errorf("objstore: load aws config: %w", err)
	}
	return awss3.NewFromConfig(cfg, func(o *awss3.Options) {
		if endpoint != "" {
			o.BaseEndpoint = aws.String(endpoint)
			o.UsePathStyle = true
			o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
			o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
		}
	}), nil
}

// ---- policy document --------------------------------------------------

type policyStatement struct {
	Effect   string   `json:"Effect"`
	Action   []string `json:"Action"`
	Resource string   `json:"Resource"`
}

type policyDocument struct {
	Version   string            `json:"Version"`
	Statement []policyStatement `json:"Statement"`
}

// storePolicyJSON is the exact document every store user's inline policy
// carries: ListBucket on the bucket itself, object verbs scoped under it.
func storePolicyJSON(bucketARN string) string {
	doc := policyDocument{
		Version: "2012-10-17",
		Statement: []policyStatement{
			{Effect: "Allow", Action: []string{"s3:ListBucket"}, Resource: bucketARN},
			{Effect: "Allow", Action: []string{"s3:GetObject", "s3:PutObject", "s3:DeleteObject"}, Resource: bucketARN + "/*"},
		},
	}
	b, err := json.Marshal(doc)
	if err != nil {
		// doc is a static struct of strings/string-slices; Marshal cannot fail.
		panic(fmt.Sprintf("objstore: marshal store policy: %v", err))
	}
	return string(b)
}

// ---- error classification ----------------------------------------------

// isNoSuchEntity reports whether err is IAM's NoSuchEntityException — the
// "already gone" answer ListAccessKeys, DeleteAccessKey, DeleteUserPolicy and
// DeleteUser all use for their respective absent target.
func isNoSuchEntity(err error) bool {
	var nse *iamtypes.NoSuchEntityException
	return errors.As(err, &nse)
}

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

// ---- S3 -------------------------------------------------------------------

// EnsureBucket creates name if absent and answers the region it was
// provisioned in. AWS returns BucketAlreadyOwnedByYou (not us-east-1) or a
// bare success (us-east-1's historical quirk) when the caller's own prior
// CreateBucket already succeeded, so that shape is success too — this is what
// makes the grant walk's bucket step re-runnable. BucketAlreadyExists (a
// different account owns the global name) is a real conflict, not treated as
// idempotent: this provisioner has no way to tell "you already made this"
// from "someone else got the name first", and only the former is safe to
// swallow.
func (p *awsProvisioner) EnsureBucket(ctx context.Context, name string) (string, error) {
	in := &awss3.CreateBucketInput{Bucket: aws.String(name)}
	if p.region != "" && p.region != "us-east-1" {
		in.CreateBucketConfiguration = &s3types.CreateBucketConfiguration{
			LocationConstraint: s3types.BucketLocationConstraint(p.region),
		}
	}
	if _, err := p.s3.CreateBucket(ctx, in); err != nil {
		var owned *s3types.BucketAlreadyOwnedByYou
		if !errors.As(err, &owned) {
			return "", fmt.Errorf("objstore: create bucket %q: %w", name, err)
		}
	}
	if err := p.hardenBucket(ctx, name); err != nil {
		return "", err
	}
	return p.region, nil
}

// hardenBucket applies the three baseline protections every CARLOS-provisioned
// bucket must carry: block all four public-access vectors, enable object
// versioning (so an accidental or malicious overwrite/delete is recoverable),
// and default server-side encryption (SSE-S3/AES256). Each Put is a wholesale
// overwrite, so this is idempotent — re-running EnsureBucket re-applies and
// repairs a setting that drifted, exactly like PutUserPolicy does for a store
// user's inline policy. Split out so both the ordinary store bucket and the
// managed-fleet data bucket (private-instances, Task 10) inherit the identical
// posture through the one EnsureBucket seam.
func (p *awsProvisioner) hardenBucket(ctx context.Context, name string) error {
	if _, err := p.s3.PutPublicAccessBlock(ctx, &awss3.PutPublicAccessBlockInput{
		Bucket: aws.String(name),
		PublicAccessBlockConfiguration: &s3types.PublicAccessBlockConfiguration{
			BlockPublicAcls:       aws.Bool(true),
			IgnorePublicAcls:      aws.Bool(true),
			BlockPublicPolicy:     aws.Bool(true),
			RestrictPublicBuckets: aws.Bool(true),
		},
	}); err != nil {
		return fmt.Errorf("objstore: block public access on %q: %w", name, err)
	}
	if _, err := p.s3.PutBucketVersioning(ctx, &awss3.PutBucketVersioningInput{
		Bucket:                  aws.String(name),
		VersioningConfiguration: &s3types.VersioningConfiguration{Status: s3types.BucketVersioningStatusEnabled},
	}); err != nil {
		return fmt.Errorf("objstore: enable versioning on %q: %w", name, err)
	}
	if _, err := p.s3.PutBucketEncryption(ctx, &awss3.PutBucketEncryptionInput{
		Bucket: aws.String(name),
		ServerSideEncryptionConfiguration: &s3types.ServerSideEncryptionConfiguration{
			Rules: []s3types.ServerSideEncryptionRule{{
				ApplyServerSideEncryptionByDefault: &s3types.ServerSideEncryptionByDefault{
					SSEAlgorithm: s3types.ServerSideEncryptionAes256,
				},
			}},
		},
	}); err != nil {
		return fmt.Errorf("objstore: enable default encryption on %q: %w", name, err)
	}
	return nil
}

// EmptyBucket deletes every object in name, paginating ListObjectsV2 and
// batching DeleteObjects at <=1000 keys (the API's own ceiling) so a crash
// mid-empty resumes cleanly on the next page. An absent bucket — including
// discovering that only partway through, on a later ListObjectsV2 page — is
// success: teardown resumed after a crash between DeleteBucket and DeleteUser
// re-runs this against a bucket that is already gone.
func (p *awsProvisioner) EmptyBucket(ctx context.Context, name string) error {
	var token *string
	for {
		out, err := p.s3.ListObjectsV2(ctx, &awss3.ListObjectsV2Input{
			Bucket:            aws.String(name),
			ContinuationToken: token,
		})
		if err != nil {
			if isNoSuchBucket(err) {
				return nil
			}
			return fmt.Errorf("objstore: list objects in %q: %w", name, err)
		}
		if err := p.deleteObjectBatches(ctx, name, out.Contents); err != nil {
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
func (p *awsProvisioner) deleteObjectBatches(ctx context.Context, bucket string, objs []s3types.Object) error {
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
		out, err := p.s3.DeleteObjects(ctx, &awss3.DeleteObjectsInput{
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
func (p *awsProvisioner) DeleteBucket(ctx context.Context, name string) error {
	if _, err := p.s3.DeleteBucket(ctx, &awss3.DeleteBucketInput{Bucket: aws.String(name)}); err != nil {
		if isNoSuchBucket(err) {
			return nil
		}
		return fmt.Errorf("objstore: delete bucket %q: %w", name, err)
	}
	return nil
}

// ---- IAM --------------------------------------------------------------

// EnsureUser creates the principal at path if absent, scoped to bucketARN by
// an inline policy that is written unconditionally either way. A user that
// already exists (EntityAlreadyExistsException — the grant walk re-run after
// a crash between CreateUser and PutUserPolicy) is resolved to its ARN via
// GetUser rather than treated as an error; PutUserPolicy is an idempotent
// overwrite, so it always runs regardless of which branch produced the ARN.
func (p *awsProvisioner) EnsureUser(ctx context.Context, name, path, bucketARN string) (string, error) {
	var arn string
	out, err := p.iam.CreateUser(ctx, &iam.CreateUserInput{
		UserName: aws.String(name),
		Path:     aws.String(path),
	})
	if err != nil {
		var exists *iamtypes.EntityAlreadyExistsException
		if !errors.As(err, &exists) {
			return "", fmt.Errorf("objstore: create user %q: %w", name, err)
		}
		got, gerr := p.iam.GetUser(ctx, &iam.GetUserInput{UserName: aws.String(name)})
		if gerr != nil {
			return "", fmt.Errorf("objstore: get existing user %q: %w", name, gerr)
		}
		arn = aws.ToString(got.User.Arn)
	} else {
		arn = aws.ToString(out.User.Arn)
	}

	_, err = p.iam.PutUserPolicy(ctx, &iam.PutUserPolicyInput{
		UserName:       aws.String(name),
		PolicyName:     aws.String(policyName),
		PolicyDocument: aws.String(storePolicyJSON(bucketARN)),
	})
	if err != nil {
		return "", fmt.Errorf("objstore: put policy for user %q: %w", name, err)
	}
	return arn, nil
}

// MintKey creates a fresh access key for user.
func (p *awsProvisioner) MintKey(ctx context.Context, user string) (string, string, error) {
	out, err := p.iam.CreateAccessKey(ctx, &iam.CreateAccessKeyInput{UserName: aws.String(user)})
	if err != nil {
		return "", "", fmt.Errorf("objstore: create access key for %q: %w", user, err)
	}
	return aws.ToString(out.AccessKey.AccessKeyId), aws.ToString(out.AccessKey.SecretAccessKey), nil
}

// DeleteKey removes access key id from user. Absent is success: it is the
// shape Rotate step-1 and RotateFinish's PrevKeyID escape hatch both produce
// on a re-run after the key was already deleted.
func (p *awsProvisioner) DeleteKey(ctx context.Context, user, id string) error {
	_, err := p.iam.DeleteAccessKey(ctx, &iam.DeleteAccessKeyInput{
		UserName:    aws.String(user),
		AccessKeyId: aws.String(id),
	})
	if err != nil && !isNoSuchEntity(err) {
		return fmt.Errorf("objstore: delete access key %q for %q: %w", id, user, err)
	}
	return nil
}

// ReapKeys deletes every access key of user not named in keep. A user that no
// longer exists (NoSuchEntity from ListAccessKeys) is success with nothing to
// reap — the grant walk's crash-safety depends on this list-and-delete being
// safe to re-run against a user that got torn down out from under it.
func (p *awsProvisioner) ReapKeys(ctx context.Context, user string, keep []string) error {
	keepSet := make(map[string]bool, len(keep))
	for _, id := range keep {
		keepSet[id] = true
	}
	var marker *string
	for {
		out, err := p.iam.ListAccessKeys(ctx, &iam.ListAccessKeysInput{
			UserName: aws.String(user),
			Marker:   marker,
		})
		if err != nil {
			if isNoSuchEntity(err) {
				return nil
			}
			return fmt.Errorf("objstore: list access keys for %q: %w", user, err)
		}
		for _, k := range out.AccessKeyMetadata {
			id := aws.ToString(k.AccessKeyId)
			if keepSet[id] {
				continue
			}
			if err := p.DeleteKey(ctx, user, id); err != nil {
				return err
			}
		}
		if !out.IsTruncated {
			return nil
		}
		marker = out.Marker
	}
}

// DeleteUser removes user entirely: every access key, then the inline
// policy, then the user itself — IAM refuses to delete a user that still
// owns either. A pending-finish PrevKeyID (a key Rotate minted but no
// RotateFinish ever reaped) is caught here by ReapKeys(keep=nil) during
// teardown even if nothing else ever reaped it. Absent at any step
// (NoSuchEntity) is success throughout, including a bare re-run against a
// user already fully deleted.
func (p *awsProvisioner) DeleteUser(ctx context.Context, user string) error {
	if err := p.ReapKeys(ctx, user, nil); err != nil {
		return err
	}
	if _, err := p.iam.DeleteUserPolicy(ctx, &iam.DeleteUserPolicyInput{
		UserName:   aws.String(user),
		PolicyName: aws.String(policyName),
	}); err != nil && !isNoSuchEntity(err) {
		return fmt.Errorf("objstore: delete policy for user %q: %w", user, err)
	}
	if _, err := p.iam.DeleteUser(ctx, &iam.DeleteUserInput{UserName: aws.String(user)}); err != nil && !isNoSuchEntity(err) {
		return fmt.Errorf("objstore: delete user %q: %w", user, err)
	}
	return nil
}
