package release_test

import (
	"os"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/carlosframework/platform/internal/release"
)

// TestS3StoreMinioContract runs release.S3Store against a real S3-compatible
// server: the conditional GET (a 304 for the current ETag), the ETag listing
// agreeing with Get, and the change index bump through every S3Store
// mutation path. A fake client cannot show any of these: the 304 and the
// ETag forms are the server's. Skipped unless CARLOS_MINIO_TEST=1;
// .amadan/ci.d/30-minio-contract stands the server up and requires this
// test's PASS line, so a skip cannot pass for coverage there.
func TestS3StoreMinioContract(t *testing.T) {
	if os.Getenv("CARLOS_MINIO_TEST") != "1" {
		t.Skip("set CARLOS_MINIO_TEST=1 (with a running Minio and the MINIO_* env vars) to run the S3Store contract test; see .amadan/ci.d/30-minio-contract, which stands one up")
	}
	endpoint := minioEnv(t, "MINIO_ENDPOINT")
	key := minioEnv(t, "MINIO_SCOPED_KEY")
	secret := minioEnv(t, "MINIO_SCOPED_SECRET")
	bucket := minioEnv(t, "MINIO_BUCKET")

	client := awss3.New(awss3.Options{
		Region:                     "us-east-1",
		Credentials:                credentials.NewStaticCredentialsProvider(key, secret, ""),
		BaseEndpoint:               aws.String(endpoint),
		UsePathStyle:               true,
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	})
	s := &release.S3Store{Client: client, Bucket: bucket}
	s.EnableChangeIndex()
	s3StoreContract(t, s)
}

func minioEnv(t *testing.T, name string) string {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		t.Fatalf("%s is not set (required when CARLOS_MINIO_TEST=1)", name)
	}
	return v
}
