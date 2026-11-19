//go:build linux

package medialocal

import (
	"bytes"
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/sts"

	"github.com/carlosframework/platform/internal/media"
	"github.com/carlosframework/platform/internal/mediaaws"
)

// minioRegion is the region MinIO answers for when none is configured.
const minioRegion = "us-east-1"

// minioAssume is the grants' assume function on MinIO's STS: a session
// of the test's user narrowed by the grant's policy. Its credentials
// carry a session token, as production's always do (preflight F10).
func minioAssume(api *sts.Client) func(ctx context.Context, sessionName, policy string) (aws.Credentials, error) {
	return func(ctx context.Context, sessionName, policy string) (aws.Credentials, error) {
		out, err := api.AssumeRole(ctx, &sts.AssumeRoleInput{
			RoleArn:         aws.String("arn:minio:iam:::role/media-conversion"),
			RoleSessionName: aws.String(sessionName),
			DurationSeconds: aws.Int32(int32(media.GrantLifetime.Seconds())),
			Policy:          aws.String(policy),
		})
		if err != nil {
			return aws.Credentials{}, err
		}
		c := out.Credentials
		if c == nil || c.AccessKeyId == nil || c.SecretAccessKey == nil || c.SessionToken == nil || c.Expiration == nil {
			return aws.Credentials{}, errors.New("MinIO's AssumeRole answered no complete credentials")
		}
		return aws.Credentials{
			AccessKeyID: *c.AccessKeyId, SecretAccessKey: *c.SecretAccessKey, SessionToken: *c.SessionToken,
			CanExpire: true, Expires: *c.Expiration, Source: "medialocal-minio",
		}, nil
	}
}

// TestLocalEndToEndMinio is a whole job with no cloud API but the store:
// mediajobs with this runner as its engine, the real carlos-media built
// here on a fake ffmpeg (scenario ok-video), and mediaaws's grants on
// temporary credentials from MinIO's STS. The job goes to done, its three
// outputs are under its execution's prefix and the cleanup deletes its
// result object. .amadan/ci.d/30-minio-contract stands the server up.
func TestLocalEndToEndMinio(t *testing.T) {
	if os.Getenv("CARLOS_MINIO_TEST") != "1" {
		t.Skip("set CARLOS_MINIO_TEST=1 (with a running MinIO and the MINIO_* and MEDIA_LOCAL_* env vars) to run a local media job against MinIO; see .amadan/ci.d/30-minio-contract")
	}
	env := map[string]string{}
	for _, name := range []string{"MINIO_ENDPOINT", "MEDIA_LOCAL_KEY", "MEDIA_LOCAL_SECRET", "MEDIA_LOCAL_BUCKET", "MEDIA_LOCAL_RESULTS"} {
		if env[name] = os.Getenv(name); env[name] == "" {
			t.Fatalf("%s is not set (required when CARLOS_MINIO_TEST=1)", name)
		}
	}
	endpoint, bucket := env["MINIO_ENDPOINT"], env["MEDIA_LOCAL_BUCKET"]
	user := credentials.NewStaticCredentialsProvider(env["MEDIA_LOCAL_KEY"], env["MEDIA_LOCAL_SECRET"], "")
	console := s3.New(s3.Options{Region: minioRegion, BaseEndpoint: aws.String(endpoint), UsePathStyle: true, Credentials: user})
	stsClient := sts.New(sts.Options{Region: minioRegion, BaseEndpoint: aws.String(endpoint), Credentials: user})
	c := mediaaws.Config{V: 1, Region: minioRegion, ResultsBucket: env["MEDIA_LOCAL_RESULTS"], StorePrefix: bucket, AccountID: "123456789012"}
	g := mediaaws.NewGrants(c, minioAssume(stsClient), console, mediaaws.WithS3Endpoint(endpoint))

	runEndToEnd(t, e2eStore{
		grants: g,
		bucket: bucket,
		put: func(t *testing.T, key string, body []byte) {
			t.Helper()
			if _, err := console.PutObject(context.Background(), &s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String(key), Body: bytes.NewReader(body)}); err != nil {
				t.Fatalf("seed %s: %v", key, err)
			}
		},
		list: func(t *testing.T, prefix string) []string {
			t.Helper()
			out, err := console.ListObjectsV2(context.Background(), &s3.ListObjectsV2Input{Bucket: aws.String(bucket), Prefix: aws.String(prefix)})
			if err != nil {
				t.Fatalf("list %s: %v", prefix, err)
			}
			var names []string
			for _, o := range out.Contents {
				names = append(names, strings.TrimPrefix(aws.ToString(o.Key), prefix))
			}
			slices.Sort(names)
			return names
		},
		del: func(t *testing.T, keys ...string) {
			for _, k := range keys {
				if _, err := console.DeleteObject(context.Background(), &s3.DeleteObjectInput{Bucket: aws.String(bucket), Key: aws.String(k)}); err != nil {
					t.Errorf("remove %s: %v", k, err)
				}
			}
		},
	})
}
