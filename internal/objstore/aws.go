// The AWS backend (§3): the shared S3 bucket half (s3bucket.go) plus IAM as
// its credential half, path-scoped to exactly the bucket a store's user owns.
// Every idempotence mapping here is load-bearing — the grant, rotate and
// teardown walks in this package are re-runnable after a half-failure only
// because each verb below treats "already exists" and "already gone" as
// success rather than error.
package objstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
)

// policyName is the inline policy every store user carries. One name, one
// document per user — PutUserPolicy overwrites it wholesale, so there is
// nothing to merge or version.
const policyName = "carlos-store"

// UserPath is the IAM path every store principal lives under, so an operator
// (or a policy) can name the whole population in one place. AWS-only: it is
// an IAM concept, and the backends that have no IAM ignore it.
const UserPath = "/carlos-store/"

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
	s3Buckets
	iam iamAPI
}

var _ Provisioner = (*awsProvisioner)(nil)

// NewAWSProvisioner builds a Provisioner against AWS S3 and IAM.
//
// The IAM client never takes cfg.Endpoint: IAM has no S3-compatible twin, so
// an endpoint here would have nothing to point at. It DOES take cfg's static
// credentials when they are set, for the same reason the S3 client does — a
// console whose control-plane bucket lives on another provider is running
// with that provider's keys in the ambient chain, and IAM must not be handed
// those.
//
// A deployment whose S3 endpoint is non-AWS while its backend is still "aws"
// is a legal, if unusual, shape: S3-compatible storage with real AWS IAM in
// front of it. The backends that have no IAM at all are linode, b2 and s3.
func NewAWSProvisioner(ctx context.Context, cfg S3Config) (Provisioner, error) {
	s3Client, err := S3ClientFor(ctx, cfg)
	if err != nil {
		return nil, err
	}
	opts := []func(*awsconfig.LoadOptions) error{awsconfig.WithRegion(cfg.Region)}
	if cfg.AccessKeyID != "" && cfg.SecretKey != "" {
		opts = append(opts, awsconfig.WithCredentialsProvider(
			credentials.NewStaticCredentialsProvider(cfg.AccessKeyID, cfg.SecretKey, "")))
	}
	awsCfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("objstore: load aws config: %w", err)
	}
	return &awsProvisioner{
		s3Buckets: s3Buckets{s3: s3Client, cfg: cfg},
		iam:       iam.NewFromConfig(awsCfg),
	}, nil
}

// Capabilities: IAM is a credential API, and the confinement it writes lives
// on the credential's own principal.
func (p *awsProvisioner) Capabilities() Capabilities {
	return Capabilities{MintsKeys: true, Isolation: IsolationCredential}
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

// bucketARN is the ARN spelling of a bucket name. It lives HERE, not in the
// walk, because it is an AWS spelling: the seam passes bucket names, and a
// backend that needs an ARN builds its own.
func bucketARN(bucket string) string { return "arn:aws:s3:::" + bucket }

// ---- error classification ----------------------------------------------

// isNoSuchEntity reports whether err is IAM's NoSuchEntityException — the
// "already gone" answer ListAccessKeys, DeleteAccessKey, DeleteUserPolicy and
// DeleteUser all use for their respective absent target.
func isNoSuchEntity(err error) bool {
	var nse *iamtypes.NoSuchEntityException
	return errors.As(err, &nse)
}

// ---- IAM --------------------------------------------------------------

// EnsureUser creates the principal at UserPath if absent, scoped to the
// target's bucket by an inline policy written unconditionally either way. A user that
// already exists (EntityAlreadyExistsException — the grant walk re-run after
// a crash between CreateUser and PutUserPolicy) is resolved to its ARN via
// GetUser rather than treated as an error; PutUserPolicy is an idempotent
// overwrite, so it always runs regardless of which branch produced the ARN.
func (p *awsProvisioner) EnsureUser(ctx context.Context, t Target) (string, error) {
	name := t.Principal
	var arn string
	out, err := p.iam.CreateUser(ctx, &iam.CreateUserInput{
		UserName: aws.String(name),
		Path:     aws.String(UserPath),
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
		PolicyDocument: aws.String(storePolicyJSON(bucketARN(t.Bucket))),
	})
	if err != nil {
		return "", fmt.Errorf("objstore: put policy for user %q: %w", name, err)
	}
	return arn, nil
}

// MintKey creates a fresh access key for the target's principal. The bucket
// half of the target is ignored: on AWS the confinement is the user's inline
// policy, written by EnsureUser, so a key inherits it rather than carrying
// one of its own.
func (p *awsProvisioner) MintKey(ctx context.Context, t Target) (string, string, error) {
	user := t.Principal
	out, err := p.iam.CreateAccessKey(ctx, &iam.CreateAccessKeyInput{UserName: aws.String(user)})
	if err != nil {
		return "", "", fmt.Errorf("objstore: create access key for %q: %w", user, err)
	}
	return aws.ToString(out.AccessKey.AccessKeyId), aws.ToString(out.AccessKey.SecretAccessKey), nil
}

// DeleteKey removes access key id from user. Absent is success: it is the
// shape Rotate step-1 and RotateFinish's PrevKeyID escape hatch both produce
// on a re-run after the key was already deleted.
func (p *awsProvisioner) DeleteKey(ctx context.Context, t Target, id string) error {
	user := t.Principal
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
func (p *awsProvisioner) ReapKeys(ctx context.Context, t Target, keep []string) error {
	user := t.Principal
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
			if err := p.DeleteKey(ctx, t, id); err != nil {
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
func (p *awsProvisioner) DeleteUser(ctx context.Context, t Target) error {
	user := t.Principal
	if err := p.ReapKeys(ctx, t, nil); err != nil {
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
