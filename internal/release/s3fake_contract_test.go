package release_test

import (
	"net/http/httptest"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/s3fake"
)

// TestS3StoreFakeContract holds internal/s3fake to the contract the MinIO
// job holds a real server to, so the console's perf tests stand on a fake
// whose answers S3Store accepts. It runs in every go test. Only this
// external test package imports s3fake, so the import graph stays acyclic.
func TestS3StoreFakeContract(t *testing.T) {
	fake := s3fake.New(release.NewDirStore(t.TempDir()))
	ts := httptest.NewServer(fake)
	t.Cleanup(ts.Close)
	client := awss3.New(awss3.Options{
		Region:                     "us-east-1",
		Credentials:                credentials.NewStaticCredentialsProvider("x", "y", ""),
		BaseEndpoint:               aws.String(ts.URL),
		UsePathStyle:               true,
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	})
	s := &release.S3Store{Client: client, Bucket: "carlos-contract"}
	s.EnableChangeIndex()
	s3StoreContract(t, s)
}
