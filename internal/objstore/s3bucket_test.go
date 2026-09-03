package objstore

import (
	"context"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// A non-AWS store must NOT be sent an AWS LocationConstraint. Every
// S3-compatible provider CARLOS targets picks its region by hostname —
// Hetzner's nbg1 endpoint makes nbg1 buckets — and their zonegroup names are
// not AWS region names, so an AWS-shaped constraint is at best ignored and at
// worst an InvalidLocationConstraint on the deployment's very first grant.
func TestEnsureBucketSendsNoLocationConstraintToANonAWSStore(t *testing.T) {
	var gotConstraint bool
	b := &s3Buckets{
		cfg: S3Config{Region: "nbg1", Endpoint: "https://nbg1.your-objectstorage.com"},
		s3: &stubS3{t: t,
			createBucket: func(in *awss3.CreateBucketInput) (*awss3.CreateBucketOutput, error) {
				gotConstraint = in.CreateBucketConfiguration != nil
				return &awss3.CreateBucketOutput{}, nil
			},
		}}
	region, err := b.EnsureBucket(context.Background(), "b1")
	if err != nil {
		t.Fatalf("EnsureBucket: %v", err)
	}
	if gotConstraint {
		t.Fatal("a non-AWS endpoint must not be sent CreateBucketConfiguration")
	}
	// The region ANSWERED is still the configured one: it is the coordinate
	// the app is handed, whatever the store did or did not echo back.
	if region != "nbg1" {
		t.Fatalf("region = %q, want nbg1", region)
	}
}

// Real AWS still gets its constraint — the flagship path must not move.
func TestEnsureBucketStillSendsLocationConstraintToAWS(t *testing.T) {
	var got s3types.BucketLocationConstraint
	b := &s3Buckets{
		cfg: S3Config{Region: "eu-west-1"},
		s3: &stubS3{t: t,
			createBucket: func(in *awss3.CreateBucketInput) (*awss3.CreateBucketOutput, error) {
				if in.CreateBucketConfiguration != nil {
					got = in.CreateBucketConfiguration.LocationConstraint
				}
				return &awss3.CreateBucketOutput{}, nil
			},
		}}
	if _, err := b.EnsureBucket(context.Background(), "b1"); err != nil {
		t.Fatal(err)
	}
	if got != "eu-west-1" {
		t.Fatalf("LocationConstraint = %q, want eu-west-1", got)
	}
}

// A store that answers the plainer BucketAlreadyExists for the caller's OWN
// bucket — rather than AWS's BucketAlreadyOwnedByYou — must not break the
// grant walk's re-runnability. A HeadBucket that succeeds with this
// deployment's own credential settles that the bucket is reachable, which is
// the question the raw error code could not answer.
func TestEnsureBucketAlreadyExistsButReachableIsSuccess(t *testing.T) {
	var headed bool
	b := &s3Buckets{
		cfg: S3Config{Region: "nbg1", Endpoint: "https://nbg1.your-objectstorage.com"},
		s3: &stubS3{t: t,
			createBucket: func(*awss3.CreateBucketInput) (*awss3.CreateBucketOutput, error) {
				return nil, &smithyAPIErrorStub{code: "BucketAlreadyExists", msg: "bucket exists"}
			},
			headBucket: func(*awss3.HeadBucketInput) (*awss3.HeadBucketOutput, error) {
				headed = true
				return &awss3.HeadBucketOutput{}, nil
			},
		}}
	region, err := b.EnsureBucket(context.Background(), "b1")
	if err != nil {
		t.Fatalf("EnsureBucket on an already-owned bucket reporting the plain code: %v", err)
	}
	if !headed {
		t.Fatal("BucketAlreadyExists must be settled by a HeadBucket, not assumed")
	}
	if region != "nbg1" {
		t.Fatalf("region = %q, want nbg1", region)
	}
}

// The other half of the same rule: a name genuinely taken by someone else
// stays an error. Adopting it silently would put an app's data in a bucket
// nobody chose, and the record would then say that is where it lives.
func TestEnsureBucketAlreadyExistsAndUnreachableIsAnError(t *testing.T) {
	b := &s3Buckets{
		cfg: S3Config{Region: "nbg1", Endpoint: "https://nbg1.your-objectstorage.com"},
		s3: &stubS3{t: t,
			createBucket: func(*awss3.CreateBucketInput) (*awss3.CreateBucketOutput, error) {
				return nil, &smithyAPIErrorStub{code: "BucketAlreadyExists", msg: "bucket exists"}
			},
			headBucket: func(*awss3.HeadBucketInput) (*awss3.HeadBucketOutput, error) {
				return nil, &smithyAPIErrorStub{code: "AccessDenied", msg: "Access Denied"}
			},
		}}
	if _, err := b.EnsureBucket(context.Background(), "someone-elses-bucket"); err == nil {
		t.Fatal("a bucket name taken by another account was accepted")
	}
}

// S3ClientFor uses the deployment's own static credentials when it has them.
// This is what keeps a console whose control-plane bucket is on one provider
// from talking to a store on another AS that first provider — the ambient
// AWS_ACCESS_KEY_ID would be exactly the wrong identity there.
func TestS3ClientForUsesStaticCredentialsWhenGiven(t *testing.T) {
	client, err := S3ClientFor(context.Background(), S3Config{
		Region: "nbg1", Endpoint: "https://nbg1.your-objectstorage.com",
		AccessKeyID: "STOREKEY", SecretKey: "storesecret",
	})
	if err != nil {
		t.Fatalf("S3ClientFor: %v", err)
	}
	creds, err := client.Options().Credentials.Retrieve(context.Background())
	if err != nil {
		t.Fatalf("Retrieve: %v", err)
	}
	if creds.AccessKeyID != "STOREKEY" {
		t.Fatalf("access key = %q, want STOREKEY", creds.AccessKeyID)
	}
	// And the non-AWS option block is applied, since these coordinates are not
	// AWS: path-style addressing plus the base endpoint.
	if !client.Options().UsePathStyle {
		t.Fatal("a non-AWS endpoint must use path-style addressing")
	}
	if got := aws.ToString(client.Options().BaseEndpoint); got != "https://nbg1.your-objectstorage.com" {
		t.Fatalf("BaseEndpoint = %q", got)
	}
}
