package objstore

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
)

// TestVersionedContractMinio is the history property (store versioning spec
// §4.1, §9.3) against a real server: a versioned bucket, and a scoped user
// whose policy is storePolicyJSON's shape for it, history Denys included.
// The scoped credential writes, overwrites and deletes as an app does, then
// every route that would destroy a version or change the bucket's
// versioning, lifecycle or policy is refused AccessDenied, and a root
// client confirms every version is still there.
//
// Skipped without CARLOS_MINIO_TEST; CI's minio-contract check stands the
// fixture up (the store-versioned bucket and user) and requires this test's
// PASS line, because a skipped test is a green test.
func TestVersionedContractMinio(t *testing.T) {
	if os.Getenv("CARLOS_MINIO_TEST") != "1" {
		t.Skip("set CARLOS_MINIO_TEST=1 (with a running Minio and the MINIO_* env vars) to run the versioned-store contract test; see .amadan/checks/minio-contract")
	}
	endpoint := requireEnv(t, "MINIO_ENDPOINT")
	bucket := requireEnv(t, "MINIO_VERSIONED_STORE_BUCKET")
	client := func(key, secret string) *awss3.Client {
		return awss3.New(awss3.Options{
			Region:                     "us-east-1",
			Credentials:                credentials.NewStaticCredentialsProvider(key, secret, ""),
			BaseEndpoint:               aws.String(endpoint),
			UsePathStyle:               true,
			RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
			ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
		})
	}
	app := client(requireEnv(t, "MINIO_VERSIONED_STORE_KEY"), requireEnv(t, "MINIO_VERSIONED_STORE_SECRET"))
	root := client(requireEnv(t, "MINIO_ROOT_KEY"), requireEnv(t, "MINIO_ROOT_SECRET"))
	ctx := context.Background()
	const key = "blobs/0f3a.sealed"

	if v, err := root.GetBucketVersioning(ctx, &awss3.GetBucketVersioningInput{Bucket: aws.String(bucket)}); err != nil || v.Status != s3types.BucketVersioningStatusEnabled {
		t.Fatalf("fixture: %s is not versioned: %+v, %v", bucket, v, err)
	}

	// What an app does with its own credential: write, overwrite, delete.
	var written []string
	for _, body := range []string{"ciphertext one", "ciphertext two"} {
		out, err := app.PutObject(ctx, &awss3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String(key), Body: bytes.NewReader([]byte(body))})
		if err != nil {
			t.Fatalf("PutObject: %v", err)
		}
		if aws.ToString(out.VersionId) == "" {
			t.Fatal("PutObject on a versioned bucket answered no version id")
		}
		written = append(written, aws.ToString(out.VersionId))
	}
	if _, err := app.DeleteObject(ctx, &awss3.DeleteObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)}); err != nil {
		t.Fatalf("DeleteObject (no version): %v", err)
	}

	// Every route to destroying history, refused.
	_, err := app.DeleteObject(ctx, &awss3.DeleteObjectInput{Bucket: aws.String(bucket), Key: aws.String(key), VersionId: aws.String(written[0])})
	requireDenied(t, err, "DeleteObject naming a version")

	multi, err := app.DeleteObjects(ctx, &awss3.DeleteObjectsInput{Bucket: aws.String(bucket), Delete: &s3types.Delete{Objects: []s3types.ObjectIdentifier{
		{Key: aws.String(key), VersionId: aws.String(written[0])}, {Key: aws.String(key), VersionId: aws.String(written[1])},
	}}})
	if err != nil {
		requireDenied(t, err, "DeleteObjects naming versions")
	} else {
		if len(multi.Deleted) != 0 {
			t.Fatalf("DeleteObjects naming versions deleted %d of them", len(multi.Deleted))
		}
		for _, e := range multi.Errors {
			if aws.ToString(e.Code) != "AccessDenied" {
				t.Fatalf("DeleteObjects naming versions: %s %s, want AccessDenied", aws.ToString(e.Code), aws.ToString(e.Message))
			}
		}
	}

	_, err = app.PutBucketVersioning(ctx, &awss3.PutBucketVersioningInput{Bucket: aws.String(bucket),
		VersioningConfiguration: &s3types.VersioningConfiguration{Status: s3types.BucketVersioningStatusSuspended}})
	requireDenied(t, err, "PutBucketVersioning (suspend)")

	_, err = app.PutBucketLifecycleConfiguration(ctx, &awss3.PutBucketLifecycleConfigurationInput{Bucket: aws.String(bucket),
		LifecycleConfiguration: &s3types.BucketLifecycleConfiguration{Rules: []s3types.LifecycleRule{{
			ID: aws.String("erase"), Status: s3types.ExpirationStatusEnabled, Filter: &s3types.LifecycleRuleFilter{Prefix: aws.String("")},
			NoncurrentVersionExpiration: &s3types.NoncurrentVersionExpiration{NoncurrentDays: aws.Int32(1)},
		}}}})
	requireDenied(t, err, "PutBucketLifecycleConfiguration")

	_, err = app.PutBucketPolicy(ctx, &awss3.PutBucketPolicyInput{Bucket: aws.String(bucket), Policy: aws.String(
		`{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"AWS":["*"]},"Action":["s3:DeleteObjectVersion"],"Resource":["arn:aws:s3:::` + bucket + `/*"]}]}`)})
	requireDenied(t, err, "PutBucketPolicy")

	_, err = app.DeleteBucket(ctx, &awss3.DeleteBucketInput{Bucket: aws.String(bucket)})
	requireDenied(t, err, "DeleteBucket")

	// And the history is all still there.
	out, err := root.ListObjectVersions(ctx, &awss3.ListObjectVersionsInput{Bucket: aws.String(bucket), Prefix: aws.String(key)})
	if err != nil {
		t.Fatalf("root ListObjectVersions: %v", err)
	}
	var have []string
	for _, v := range out.Versions {
		have = append(have, aws.ToString(v.VersionId))
	}
	for _, id := range written {
		if !slices.Contains(have, id) {
			t.Fatalf("version %s is gone; the bucket holds %v", id, have)
		}
	}
	if len(out.DeleteMarkers) != 1 {
		t.Fatalf("delete markers = %d, want the one the app's delete wrote", len(out.DeleteMarkers))
	}
	if v, err := root.GetBucketVersioning(ctx, &awss3.GetBucketVersioningInput{Bucket: aws.String(bucket)}); err != nil || v.Status != s3types.BucketVersioningStatusEnabled {
		t.Fatalf("versioning after the refusals: %+v, %v", v, err)
	}
}

// The CI fixture's policy for the versioned store is a hand-written copy of
// storePolicyJSON, and the test above is only worth what that copy is. So
// its history Denys must be exactly historyObjectDenies and
// historyBucketDenies, on the bucket's objects and the bucket.
func TestMinioFixtureTracksHistoryDenies(t *testing.T) {
	raw, err := os.ReadFile("../../.amadan/checks/minio-contract")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?s)cat >"\$rundir/store-versioned\.json" <<'EOF'\n(.*?)\nEOF\n`).FindSubmatch(raw)
	if m == nil {
		t.Fatal("the minio-contract check has no store-versioned.json policy")
	}
	var doc struct {
		Statement []struct {
			Effect   string
			Action   []string
			Resource []string
		}
	}
	if err := json.Unmarshal(m[1], &doc); err != nil {
		t.Fatalf("the fixture policy is not JSON: %v", err)
	}
	got := map[string][]string{}
	for _, st := range doc.Statement {
		if st.Effect == "Deny" {
			got[strings.Join(st.Resource, ",")] = append(got[strings.Join(st.Resource, ",")], st.Action...)
		}
	}
	for res, want := range map[string][]string{
		"arn:aws:s3:::store-versioned":   historyBucketDenies,
		"arn:aws:s3:::store-versioned/*": historyObjectDenies,
	} {
		for _, a := range want {
			if !slices.Contains(got[res], a) {
				t.Errorf("the fixture does not deny %s on %s, and storePolicyJSON does", a, res)
			}
		}
	}
}
