package objstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"regexp"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"
	smithyhttp "github.com/aws/smithy-go/transport/http"
)

// TestWriteCredentialContractMinio is the write credential's scope on a real
// policy engine (store write credential spec §6, §11): a session from
// MinIO's STS, signed by a user carrying the writer policy's S3 statements
// (the CI fixture, which TestMinioFixtureTracksWriterPolicy keeps in step),
// narrowed by MinIO's rendering of the core's scope, minioWriteSessionPolicy
// (MinIO's STS refuses the AWS rendering's NotAction; the AWS rendering is
// proved by the evaluator in writecred_policy_test.go). MinIO's AssumeRole for a
// user grants the intersection of the user's policy and the session policy,
// as GetFederationToken does on AWS. .amadan/checks/minio-contract stands
// the server up.
func TestWriteCredentialContractMinio(t *testing.T) {
	if os.Getenv("CARLOS_MINIO_TEST") != "1" {
		t.Skip("set CARLOS_MINIO_TEST=1 (with a running MinIO and the MINIO_* env vars) to run the write credential contract; see .amadan/checks/minio-contract")
	}
	endpoint := requireEnv(t, "MINIO_ENDPOINT")
	bucket := requireEnv(t, "MINIO_WRITER_BUCKET")
	denied := requireEnv(t, "MINIO_DENIED_BUCKET")
	ctx := context.Background()
	s3client := func(p aws.CredentialsProvider) *awss3.Client {
		return awss3.New(awss3.Options{
			Region: "us-east-1", Credentials: p, BaseEndpoint: aws.String(endpoint), UsePathStyle: true,
			RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
			ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
		})
	}
	root := s3client(credentials.NewStaticCredentialsProvider(requireEnv(t, "MINIO_ROOT_KEY"), requireEnv(t, "MINIO_ROOT_SECRET"), ""))
	writer := credentials.NewStaticCredentialsProvider(requireEnv(t, "MINIO_WRITER_KEY"), requireEnv(t, "MINIO_WRITER_SECRET"), "")
	stsClient := sts.New(sts.Options{Region: "us-east-1", BaseEndpoint: aws.String(endpoint), Credentials: writer})
	out, err := stsClient.AssumeRole(ctx, &sts.AssumeRoleInput{
		RoleArn:         aws.String("arn:minio:iam:::role/carlos-write"),
		RoleSessionName: aws.String(FederatedNamePrefix + "contract"),
		DurationSeconds: aws.Int32(900),
		Policy:          aws.String(minioWriteSessionPolicy(WriteScope{Bucket: bucket, Prefix: "recordings/"})),
	})
	if err != nil {
		t.Fatalf("AssumeRole with the session policy: %v", err)
	}
	cr := out.Credentials
	wc := s3client(credentials.NewStaticCredentialsProvider(aws.ToString(cr.AccessKeyId), aws.ToString(cr.SecretAccessKey), aws.ToString(cr.SessionToken)))

	put := func(c *awss3.Client, b, key string, tagging *string) error {
		_, err := c.PutObject(ctx, &awss3.PutObjectInput{Bucket: aws.String(b), Key: aws.String(key), Body: bytes.NewReader([]byte("x")), Tagging: tagging})
		return err
	}
	if err := put(root, bucket, "private/secret.txt", nil); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if err := put(root, bucket, "recordings/existing.mp4", nil); err != nil {
		t.Fatalf("seed: %v", err)
	}

	t.Run("put under the prefix", func(t *testing.T) {
		if err := put(wc, bucket, "recordings/a.bin", nil); err != nil {
			t.Fatalf("PutObject: %v", err)
		}
		if _, err := root.HeadObject(ctx, &awss3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String("recordings/a.bin")}); err != nil {
			t.Fatalf("the upload is not in the store: %v", err)
		}
	})
	t.Run("multipart under the prefix", func(t *testing.T) {
		key := aws.String("recordings/big.bin")
		mu, err := wc.CreateMultipartUpload(ctx, &awss3.CreateMultipartUploadInput{Bucket: aws.String(bucket), Key: key})
		if err != nil {
			t.Fatalf("CreateMultipartUpload: %v", err)
		}
		part, err := wc.UploadPart(ctx, &awss3.UploadPartInput{Bucket: aws.String(bucket), Key: key, UploadId: mu.UploadId, PartNumber: aws.Int32(1), Body: bytes.NewReader(bytes.Repeat([]byte("p"), 1024))})
		if err != nil {
			t.Fatalf("UploadPart: %v", err)
		}
		if _, err := wc.ListParts(ctx, &awss3.ListPartsInput{Bucket: aws.String(bucket), Key: key, UploadId: mu.UploadId}); err != nil {
			t.Fatalf("ListParts: %v", err)
		}
		if _, err := wc.CompleteMultipartUpload(ctx, &awss3.CompleteMultipartUploadInput{Bucket: aws.String(bucket), Key: key, UploadId: mu.UploadId,
			MultipartUpload: &s3types.CompletedMultipartUpload{Parts: []s3types.CompletedPart{{ETag: part.ETag, PartNumber: aws.Int32(1)}}}}); err != nil {
			t.Fatalf("CompleteMultipartUpload: %v", err)
		}
		gone, err := wc.CreateMultipartUpload(ctx, &awss3.CreateMultipartUploadInput{Bucket: aws.String(bucket), Key: aws.String("recordings/abandoned.bin")})
		if err != nil {
			t.Fatalf("CreateMultipartUpload: %v", err)
		}
		if _, err := wc.AbortMultipartUpload(ctx, &awss3.AbortMultipartUploadInput{Bucket: aws.String(bucket), Key: aws.String("recordings/abandoned.bin"), UploadId: gone.UploadId}); err != nil {
			t.Fatalf("AbortMultipartUpload: %v", err)
		}
	})

	refused := map[string]func() error{
		"read under the prefix": func() error {
			_, err := wc.GetObject(ctx, &awss3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String("recordings/existing.mp4")})
			return err
		},
		"read elsewhere": func() error {
			_, err := wc.GetObject(ctx, &awss3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String("private/secret.txt")})
			return err
		},
		"head": func() error {
			_, err := wc.HeadObject(ctx, &awss3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String("recordings/existing.mp4")})
			return err
		},
		"list": func() error {
			_, err := wc.ListObjectsV2(ctx, &awss3.ListObjectsV2Input{Bucket: aws.String(bucket), Prefix: aws.String("recordings/")})
			return err
		},
		"list uploads": func() error {
			_, err := wc.ListMultipartUploads(ctx, &awss3.ListMultipartUploadsInput{Bucket: aws.String(bucket)})
			return err
		},
		"delete": func() error {
			_, err := wc.DeleteObject(ctx, &awss3.DeleteObjectInput{Bucket: aws.String(bucket), Key: aws.String("recordings/existing.mp4")})
			return err
		},
		"tag": func() error {
			_, err := wc.PutObjectTagging(ctx, &awss3.PutObjectTaggingInput{Bucket: aws.String(bucket), Key: aws.String("recordings/existing.mp4"),
				Tagging: &s3types.Tagging{TagSet: []s3types.Tag{{Key: aws.String("colour"), Value: aws.String("red")}}}})
			return err
		},
		"put tagged":              func() error { return put(wc, bucket, "recordings/tagged.bin", aws.String("colour=red")) },
		"put with a platform tag": func() error { return put(wc, bucket, "recordings/clean.bin", aws.String(TagVerdict+"=clean")) },
		"put outside the prefix":  func() error { return put(wc, bucket, "other/a.bin", nil) },
		"put beside the prefix":   func() error { return put(wc, bucket, "recordings-private/a.bin", nil) },
		"put to another bucket":   func() error { return put(wc, denied, "recordings/a.bin", nil) },
		"copy from the store": func() error {
			_, err := wc.CopyObject(ctx, &awss3.CopyObjectInput{Bucket: aws.String(bucket), Key: aws.String("recordings/copy.txt"), CopySource: aws.String(bucket + "/private/secret.txt")})
			return err
		},
		"bucket settings": func() error {
			_, err := wc.GetBucketPolicy(ctx, &awss3.GetBucketPolicyInput{Bucket: aws.String(bucket)})
			return err
		},
	}
	for name, call := range refused {
		t.Run("refused: "+name, func(t *testing.T) { requireRefused(t, call(), name) })
	}
	// Nothing a refused call aimed at reached the store.
	for _, key := range []string{"recordings/tagged.bin", "recordings/clean.bin", "other/a.bin", "recordings-private/a.bin", "recordings/copy.txt"} {
		if _, err := root.HeadObject(ctx, &awss3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)}); err == nil {
			t.Errorf("%s is in the store after a refused write", key)
		}
	}
	if _, err := root.HeadObject(ctx, &awss3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String("recordings/existing.mp4")}); err != nil {
		t.Errorf("the refused delete removed recordings/existing.mp4: %v", err)
	}
}

// requireRefused is a permission refusal: AccessDenied, or a bare 403 (HEAD
// answers have no body to carry a code).
func requireRefused(t *testing.T, err error, what string) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s SUCCEEDED with a write credential", what)
	}
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) && apiErr.ErrorCode() == "AccessDenied" {
		return
	}
	var resp *smithyhttp.ResponseError
	if errors.As(err, &resp) && resp.HTTPStatusCode() == http.StatusForbidden {
		return
	}
	t.Fatalf("%s: err = %v, want AccessDenied or 403", what, err)
}

// The CI fixture's writer policy is writerPolicyJSON's S3 statements, for
// its bucket: the STS statement aside (MinIO's user policies have no STS),
// statement for statement. A fixture that drifts from the code proves
// nothing about it.
func TestMinioFixtureTracksWriterPolicy(t *testing.T) {
	raw, err := os.ReadFile("../../.amadan/checks/minio-contract")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?s)cat >"\$rundir/writer\.json" <<'EOF'\n(.*?)\nEOF\n`).FindSubmatch(raw)
	if m == nil {
		t.Fatal("the minio-contract check has no writer.json policy")
	}
	norm := func(b []byte) []any {
		var doc struct{ Statement []map[string]any }
		if err := json.Unmarshal(b, &doc); err != nil {
			t.Fatalf("policy is not JSON: %v\n%s", err, b)
		}
		var out []any
		for _, st := range doc.Statement {
			if a, _ := st["Action"].([]any); len(a) == 1 && a[0] == "sts:GetFederationToken" {
				continue
			}
			// The fixture lists a Resource as a one-element array, as the
			// other fixtures do; the code writes a string.
			if r, ok := st["Resource"].([]any); ok && len(r) == 1 {
				st["Resource"] = r[0]
			}
			out = append(out, st)
		}
		return out
	}
	want, _ := json.Marshal(norm([]byte(writerPolicyJSON("arn:aws:s3:::wc-bucket", DenyNone, &WriteCredentials{}))))
	got, _ := json.Marshal(norm(m[1]))
	if !bytes.Equal(got, want) {
		t.Fatalf("the fixture's writer policy drifted from writerPolicyJSON:\n got %s\nwant %s", got, want)
	}
}
