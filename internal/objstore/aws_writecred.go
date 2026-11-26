// The AWS half of write credentials (writecred.go, spec
// 2026-11-25-store-write-credential-design.md §2, §5): the store's writer
// user, and GetFederationToken called as the writer.
//
// GetFederationToken takes an IAM user's long-term keys and nothing else,
// and the writer never holds one. So each mint makes a single-use key for
// the writer, calls STS with it, and deletes it. The
// key's secret lives in this process for those seconds and goes nowhere
// else: not into a log line, an error, the record or the answer.
package objstore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	iamtypes "github.com/aws/aws-sdk-go-v2/service/iam/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"
	"github.com/carlosframework/platform/internal/rootaws"
)

// stsAPI is the one STS call a mint makes.
type stsAPI interface {
	GetFederationToken(ctx context.Context, in *sts.GetFederationTokenInput, optFns ...func(*sts.Options)) (*sts.GetFederationTokenOutput, error)
}

// singleUseKeyDeleteTimeout bounds the delete of a mint's single-use key.
const singleUseKeyDeleteTimeout = 15 * time.Second

// federationBackoff is the wait before each retry of GetFederationToken
// while a new key or a just-written policy propagates (spec §5): about 30
// seconds in all.
var federationBackoff = []time.Duration{
	500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second,
	4 * time.Second, 4 * time.Second, 4 * time.Second, 4 * time.Second, 4 * time.Second, 4 * time.Second,
}

// EnsureWriter creates the writer under the store boundary if absent and
// writes its one inline policy, under the store policy's name so DeleteUser
// removes it as it removes a store user's. It is EnsureUser with the
// writer's document: the console role's iam:CreateUser and
// iam:PutUserPolicy are conditioned on this same boundary and scoped to
// this same path, so the writer needs no new grant.
func (p *awsProvisioner) EnsureWriter(ctx context.Context, name, path, policy string) error {
	in := &iam.CreateUserInput{UserName: aws.String(name), Path: aws.String(path)}
	if p.boundary != "" {
		in.PermissionsBoundary = aws.String(p.boundary)
	}
	if _, err := p.iam.CreateUser(ctx, in); err != nil {
		var exists *iamtypes.EntityAlreadyExistsException
		if !errors.As(err, &exists) {
			return fmt.Errorf("objstore: create writer %q: %w", name, err)
		}
	}
	if _, err := p.iam.PutUserPolicy(ctx, &iam.PutUserPolicyInput{
		UserName:       aws.String(name),
		PolicyName:     aws.String(policyName),
		PolicyDocument: aws.String(policy),
	}); err != nil {
		return fmt.Errorf("objstore: put policy for writer %q: %w", name, err)
	}
	return nil
}

// awsWriteSessionPolicy is AWS's rendering of a write credential's scope
// (spec §3, Paul's option 1 of 2026-11-25): scopeStatements, with every
// action that is not one of writeActions denied by NotAction, everywhere.
//
// NotAction is the point. A Deny that names what it denies covers only the
// actions it names, and S3 keeps adding object actions
// (s3:PutObjectAnnotation, s3:ListObjectAnnotations and
// s3:UpdateObjectEncryption came after the action families phase 1 named,
// Astra code round 3). A Deny of everything but the three writes covers
// them all, and any action added later, with no change here. Resource "*"
// takes in every service, so the session can do nothing outside S3 either.
// MinIO's STS refuses NotAction, so MinIO has its own rendering
// (minioWriteSessionPolicy).
func awsWriteSessionPolicy(w WriteScope) string {
	return marshalSessionDocument(w.scopeStatements(
		sessionStatement{Effect: "Deny", NotAction: writeActions, Resource: "*"},
	)...)
}

// MintSession is GetFederationToken as user (the store's writer), through
// a single-use key, narrowed by awsWriteSessionPolicy(scope).
//
// A provisioner whose S3 is at a custom endpoint refuses: its IAM is AWS's,
// and an AWS STS session means nothing to another store.
func (p *awsProvisioner) MintSession(ctx context.Context, user string, scope WriteScope, ttl time.Duration) (Session, error) {
	if p.endpoint != "" {
		return Session{}, ErrWriteCredentialsUnsupported
	}
	if err := ValidWriteTTL(ttl); err != nil {
		return Session{}, err
	}
	if err := scope.valid(); err != nil {
		return Session{}, err
	}
	policy := awsWriteSessionPolicy(scope)
	// The writer is never given a key and mints never overlap (the caller
	// holds the store's walk lock), so any key it has is one a crashed mint
	// left behind, whose secret died with that process. Reaping them all
	// keeps a free slot for this mint's key.
	if err := p.ReapKeys(ctx, user, nil); err != nil {
		return Session{}, err
	}
	made, err := p.iam.CreateAccessKey(ctx, &iam.CreateAccessKeyInput{UserName: aws.String(user)})
	if err != nil {
		return Session{}, fmt.Errorf("objstore: create single-use key for %q: %w", user, err)
	}
	id, secret := aws.ToString(made.AccessKey.AccessKeyId), aws.ToString(made.AccessKey.SecretAccessKey)
	defer func() {
		// Detached from the request's cancellation: the key must die even
		// when the caller has gone away, or it holds one of the user's two
		// slots until a rotation reaps it. Bounded on its own instead.
		dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), singleUseKeyDeleteTimeout)
		defer cancel()
		if err := p.DeleteKey(dctx, user, id); err != nil {
			log.Printf("objstore: single-use key %s of %s was not deleted (the next mint reaps it): %v", id, user, err)
		}
	}()
	client, err := p.stsClient(ctx, id, secret)
	if err != nil {
		return Session{}, fmt.Errorf("objstore: sts client: %w", err)
	}
	name, err := federatedName()
	if err != nil {
		return Session{}, err
	}
	in := &sts.GetFederationTokenInput{
		Name:            aws.String(name),
		Policy:          aws.String(policy),
		DurationSeconds: aws.Int32(int32(ttl / time.Second)),
	}
	var out *sts.GetFederationTokenOutput
	for attempt := 0; ; attempt++ {
		out, err = client.GetFederationToken(ctx, in)
		if err == nil || !federationRetryable(err) || attempt >= len(federationBackoff) {
			break
		}
		if serr := p.sleep(ctx, federationBackoff[attempt]); serr != nil {
			return Session{}, serr
		}
	}
	if err != nil {
		return Session{}, fmt.Errorf("objstore: get federation token as %q: %w", user, err)
	}
	cr := out.Credentials
	if cr == nil || cr.AccessKeyId == nil || cr.SecretAccessKey == nil || cr.SessionToken == nil || cr.Expiration == nil {
		return Session{}, errors.New("objstore: get federation token: the answer holds no complete credentials")
	}
	return Session{
		AccessKeyID:     *cr.AccessKeyId,
		SecretAccessKey: *cr.SecretAccessKey,
		SessionToken:    *cr.SessionToken,
		// AWS's clock: Expiration is the issue time plus the duration
		// asked for.
		Issued:  cr.Expiration.Add(-ttl),
		Expires: *cr.Expiration,
	}, nil
}

// federationRetryable is an STS answer that a few seconds can change: a key
// made a moment ago is not yet known everywhere (InvalidClientTokenId), and
// a policy written a moment ago is not yet in force (AccessDenied).
func federationRetryable(err error) bool {
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) {
		return false
	}
	switch apiErr.ErrorCode() {
	case "InvalidClientTokenId", "AccessDenied", "AccessDeniedException":
		return true
	}
	return false
}

// federatedName is a fresh session name under FederatedNamePrefix: 29
// characters, inside STS's 32.
func federatedName() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("objstore: session name: %w", err)
	}
	return FederatedNamePrefix + hex.EncodeToString(b[:]), nil
}

// stsClient is an STS client signing as the single-use key, through
// rootaws's bounded transport, or the test's stub.
func (p *awsProvisioner) stsClient(ctx context.Context, id, secret string) (stsAPI, error) {
	if p.newSTS != nil {
		return p.newSTS(id, secret), nil
	}
	cfg, err := rootaws.LoadStaticConfig(ctx, id, secret, awsconfig.WithRegion(p.region))
	if err != nil {
		return nil, err
	}
	return sts.NewFromConfig(cfg), nil
}

// sleep waits d or until ctx ends; a test replaces it.
func (p *awsProvisioner) sleep(ctx context.Context, d time.Duration) error {
	if p.sleepFn != nil {
		return p.sleepFn(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
