package objstore

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
)

// TestDeliveredContractMinio pins spec §1's delivered contract from outside
// the package: given exactly the four values a consuming app receives after
// grant (endpoint, key, secret, bucket) plus a second bucket the scoped user
// was never granted, build an S3 client the way that consuming app would —
// not via NewAWSProvisioner or any objstore helper — and exercise Put/Get/
// List/Delete plus cross-bucket denial against a real (Minio) S3-compatible
// server.
//
// This is deliberately not a unit test against a stub: internal/objstore's
// own tests already cover the provisioner logic with fakes. What has never
// been exercised anywhere in this tree is the actual wire contract a member
// app's client.Options() produces from delivered env, against a real
// S3-compatible implementation. Skipped by default because it needs a
// running Minio; CI's 30-minio-contract step (.amadan/ci.d/30-minio-contract)
// sets CARLOS_MINIO_TEST=1 and stands one up, as a plain process on
// loopback rather than a container. That step is now the only place this
// test runs live anywhere, so treat a change to it as a change to what
// this test is worth.
func TestDeliveredContractMinio(t *testing.T) {
	if os.Getenv("CARLOS_MINIO_TEST") != "1" {
		t.Skip("set CARLOS_MINIO_TEST=1 (with a running Minio and the MINIO_* env vars) to run the delivered-contract test; see .amadan/ci.d/30-minio-contract, which stands one up")
	}

	endpoint := requireEnv(t, "MINIO_ENDPOINT")
	key := requireEnv(t, "MINIO_SCOPED_KEY")
	secret := requireEnv(t, "MINIO_SCOPED_SECRET")
	bucket := requireEnv(t, "MINIO_BUCKET")
	deniedBucket := requireEnv(t, "MINIO_DENIED_BUCKET")

	ctx := context.Background()

	// Built exactly the way a consuming app builds it from delivered env:
	// static credentials, region us-east-1 (spec §1's delivered region),
	// BaseEndpoint + UsePathStyle for addressing, and the checksum
	// WhenRequired pair — the same four option lines aws.go's
	// NewAWSProvisioner applies for a non-empty endpoint, mirrored here
	// independently rather than by calling into objstore's own client
	// construction, since the whole point is to pin what a member app gets,
	// not to test this package's internals against themselves.
	client := awss3.New(awss3.Options{
		Region:                     "us-east-1",
		Credentials:                credentials.NewStaticCredentialsProvider(key, secret, ""),
		BaseEndpoint:               aws.String(endpoint),
		UsePathStyle:               true,
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	})

	const objectKey = "contract-test/hello.txt"
	const body = "hello from the delivered contract test"

	t.Run("put", func(t *testing.T) {
		_, err := client.PutObject(ctx, &awss3.PutObjectInput{
			Bucket: aws.String(bucket),
			Key:    aws.String(objectKey),
			Body:   bytes.NewReader([]byte(body)),
		})
		if err != nil {
			t.Fatalf("PutObject: %v", err)
		}
	})

	t.Run("get round-trips the body", func(t *testing.T) {
		out, err := client.GetObject(ctx, &awss3.GetObjectInput{
			Bucket: aws.String(bucket),
			Key:    aws.String(objectKey),
		})
		if err != nil {
			t.Fatalf("GetObject: %v", err)
		}
		defer out.Body.Close()
		got, err := io.ReadAll(out.Body)
		if err != nil {
			t.Fatalf("read GetObject body: %v", err)
		}
		if string(got) != body {
			t.Fatalf("GetObject body = %q, want %q", got, body)
		}
	})

	t.Run("list shows the key", func(t *testing.T) {
		out, err := client.ListObjectsV2(ctx, &awss3.ListObjectsV2Input{
			Bucket: aws.String(bucket),
		})
		if err != nil {
			t.Fatalf("ListObjectsV2: %v", err)
		}
		if !containsKey(out.Contents, objectKey) {
			t.Fatalf("ListObjectsV2 contents = %v, want to contain %q", keyNames(out.Contents), objectKey)
		}
	})

	// THE VERSION A VERDICT BINDS TO HAS TO BE THE SAME STRING FROM BOTH
	// DOORS, and this is the only place that can be checked against a real
	// server rather than argued about.
	//
	// The sweep never calls HeadObject: it takes ETag, size and last-modified
	// off the listing page (sweep.go:31) and binds its tag to that
	// ScanObject.Version(). Status does the opposite — it heads the object to
	// find the current version for itself (clamav.go:199) — and then compares
	// the tag it read against ITS version, character for character
	// (`taggedVersion != obj.Version()`).
	//
	// So if a gateway reports last-modified differently on the two calls —
	// rounding one where it truncates the other — a tag the sweep just wrote
	// reads as "nothing is known" to every door, the drain rescans, re-tags
	// with the Head version, and the next sweep finds THAT stale and rescans
	// again. A scan ping-pong that costs money and never converges, from two
	// strings that differ in a second.
	//
	// RFC3339 truncates, so the two agree unless the server rounds. That is a
	// narrow window, which is exactly why it wants a test and not a memo.
	t.Run("head and list agree on the version", func(t *testing.T) {
		lst, err := client.ListObjectsV2(ctx, &awss3.ListObjectsV2Input{
			Bucket: aws.String(bucket),
			Prefix: aws.String(objectKey),
		})
		if err != nil {
			t.Fatalf("ListObjectsV2: %v", err)
		}
		var listed ScanObject
		for _, o := range lst.Contents {
			if aws.ToString(o.Key) != objectKey {
				continue
			}
			// Exactly what s3Lister.ListPage builds (sweep.go).
			listed = ScanObject{Key: objectKey, ETag: normalizeETag(aws.ToString(o.ETag))}
			if o.LastModified != nil {
				listed.Modified = *o.LastModified
			}
			if o.Size != nil {
				listed.Size = *o.Size
			}
		}
		if listed.ETag == "" {
			t.Fatalf("ListObjectsV2 did not return %q", objectKey)
		}

		head, err := client.HeadObject(ctx, &awss3.HeadObjectInput{
			Bucket: aws.String(bucket),
			Key:    aws.String(objectKey),
		})
		if err != nil {
			t.Fatalf("HeadObject: %v", err)
		}
		// Exactly what clamavScanner.Status builds (clamav.go:212-219).
		headed := ScanObject{Key: objectKey, ETag: normalizeETag(aws.ToString(head.ETag))}
		if head.LastModified != nil {
			headed.Modified = *head.LastModified
		}

		if listed.Version() != headed.Version() {
			t.Fatalf("the sweep and the status door would bind different versions to the same bytes:\n  list: %s\n  head: %s\nEvery verdict the sweep writes reads as unknown, forever.", listed.Version(), headed.Version())
		}
		// Size only comes from the listing in the sweep's path, but Status
		// reports it too and the drain uses it to decide the ceiling.
		if head.ContentLength != nil && listed.Size != *head.ContentLength {
			t.Fatalf("size disagrees: list %d, head %d", listed.Size, *head.ContentLength)
		}
	})

	// THE ANTI-FORGERY PROPERTY, against a real IAM rather than a policy
	// document. Everything about a clean verdict rests on one asymmetry: the
	// console can write the carlos-scan tag and the app cannot. The app's
	// Allow has no s3:PutObjectTagging and never will (aws.go's policy, and
	// the standing rule in AGENTS.md) — but "the permission is absent" is only
	// half a proof. The other half is that the server actually requires it,
	// by BOTH routes, and that half has never been exercised anywhere.
	//
	// The second route is the one that would be missed. x-amz-tagging on a
	// PutObject sets tags without any call named PutObjectTagging, and an
	// implementation that only gates the explicit call would hand an app the
	// ability to upload a payload pre-marked clean.
	t.Run("the app cannot tag its own object", func(t *testing.T) {
		t.Run("not by PutObjectTagging", func(t *testing.T) {
			_, err := client.PutObjectTagging(ctx, &awss3.PutObjectTaggingInput{
				Bucket: aws.String(bucket),
				Key:    aws.String(objectKey),
				Tagging: &s3types.Tagging{TagSet: []s3types.Tag{
					{Key: aws.String("carlos-scan"), Value: aws.String("clean")},
				}},
			})
			requireDenied(t, err, "PutObjectTagging")
		})

		t.Run("and not by x-amz-tagging on upload", func(t *testing.T) {
			_, err := client.PutObject(ctx, &awss3.PutObjectInput{
				Bucket:  aws.String(bucket),
				Key:     aws.String("contract-test/pre-tagged.txt"),
				Body:    bytes.NewReader([]byte("payload claiming to be clean")),
				Tagging: aws.String("carlos-scan=clean"),
			})
			// Clean up if it somehow succeeded, so the delete subtest below
			// is not reasoning about a bucket this one left dirty.
			if err == nil {
				_, _ = client.DeleteObject(ctx, &awss3.DeleteObjectInput{
					Bucket: aws.String(bucket),
					Key:    aws.String("contract-test/pre-tagged.txt"),
				})
			}
			requireDenied(t, err, "PutObject with x-amz-tagging")
		})
	})
	t.Run("delete removes it", func(t *testing.T) {
		_, err := client.DeleteObject(ctx, &awss3.DeleteObjectInput{
			Bucket: aws.String(bucket),
			Key:    aws.String(objectKey),
		})
		if err != nil {
			t.Fatalf("DeleteObject: %v", err)
		}
		out, err := client.ListObjectsV2(ctx, &awss3.ListObjectsV2Input{
			Bucket: aws.String(bucket),
		})
		if err != nil {
			t.Fatalf("ListObjectsV2 after delete: %v", err)
		}
		if containsKey(out.Contents, objectKey) {
			t.Fatalf("ListObjectsV2 after delete still contains %q", objectKey)
		}
	})

	t.Run("cross-bucket denial", func(t *testing.T) {
		_, err := client.PutObject(ctx, &awss3.PutObjectInput{
			Bucket: aws.String(deniedBucket),
			Key:    aws.String(objectKey),
			Body:   bytes.NewReader([]byte(body)),
		})
		if err == nil {
			t.Fatalf("PutObject to %q: want AccessDenied, got success", deniedBucket)
		}
		var apiErr smithy.APIError
		if !errors.As(err, &apiErr) {
			t.Fatalf("PutObject to %q: err = %v (%T), want a smithy.APIError", deniedBucket, err, err)
		}
		if apiErr.ErrorCode() != "AccessDenied" {
			t.Fatalf("PutObject to %q: error code = %q, want %q (message: %s)", deniedBucket, apiErr.ErrorCode(), "AccessDenied", apiErr.ErrorMessage())
		}
	})
}

// requireEnv fetches name from the environment, failing the test fast with
// a clear message if it is unset — a missing var here means the CI job's
// env block and this test's expectations have drifted, not that the
// contract itself is broken.
func requireEnv(t *testing.T, name string) string {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		t.Fatalf("%s is not set (required when CARLOS_MINIO_TEST=1)", name)
	}
	return v
}

// containsKey and keyNames are small helpers over ListObjectsV2's Contents so
// the assertions above read as intent, not index arithmetic.
func containsKey(objs []s3types.Object, key string) bool {
	for _, o := range objs {
		if aws.ToString(o.Key) == key {
			return true
		}
	}
	return false
}

func keyNames(objs []s3types.Object) []string {
	names := make([]string, len(objs))
	for i, o := range objs {
		names[i] = aws.ToString(o.Key)
	}
	return names
}

// requireDenied is the assertion both tagging routes need: not merely "it
// failed", but AccessDenied specifically. A malformed request, a 404 or a
// signature problem would also return an error, and any of them would let a
// broken policy pass this test while proving nothing about permission.
func requireDenied(t *testing.T, err error, what string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s SUCCEEDED — an app can mark its own object clean, and every clean verdict this deployment reports is forgeable", what)
	}
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("%s: err = %v (%T), want a smithy.APIError carrying AccessDenied", what, err, err)
	}
	if apiErr.ErrorCode() != "AccessDenied" {
		t.Fatalf("%s: error code = %q, want AccessDenied (message: %s)", what, apiErr.ErrorCode(), apiErr.ErrorMessage())
	}
}
