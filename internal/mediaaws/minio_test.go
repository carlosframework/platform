package mediaaws

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"

	"github.com/carlosframework/platform/internal/media"
	"github.com/carlosframework/platform/internal/mediahandler"
)

// minioRegion is the region MinIO answers for when none is configured.
const minioRegion = "us-east-1"

// sendTransfer makes one presigned request by hand, on the URL rebuilt from
// the compact form, with the transfer's signed headers and any changed ones.
func sendTransfer(t *testing.T, tr media.Transfers, x media.Transfer, body []byte, change map[string]string) int {
	t.Helper()
	req, err := http.NewRequest(x.Method, tr.URL(x), bytes.NewReader(body))
	if err != nil {
		t.Fatal("the rebuilt URL does not parse")
	}
	for k, v := range x.Header {
		req.Header.Set(k, v)
	}
	for k, v := range change {
		req.Header.Set(k, v)
	}
	// A connection of its own. MinIO closes the connection after refusing a
	// PUT (412) and doesn't say so in the answer, and Go makes no PUT again:
	// a request that reused the connection could meet the close (#1939).
	req.Close = true
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		// A *url.Error quotes the whole presigned URL, signature included:
		// print only the error inside it.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		t.Fatalf("%s %q did not complete: %v", x.Method, x.Name, err)
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

// TestMediaTransfersMinio is the transfers' contract with a real
// S3-compatible server: temporary credentials from its STS (SplitPresigned
// requires a session token, as production always has one), the handler's own
// download and upload, and every URL rebuilt from the compact payload, never
// the SDK's originals. .amadan/checks/minio-contract stands the server up.
func TestMediaTransfersMinio(t *testing.T) {
	if os.Getenv("CARLOS_MINIO_TEST") != "1" {
		t.Skip("set CARLOS_MINIO_TEST=1 (with a running MinIO and the MINIO_* env vars) to run the media transfers against MinIO; see .amadan/checks/minio-contract")
	}
	env := map[string]string{}
	for _, name := range []string{"MINIO_ENDPOINT", "MEDIA_MINIO_KEY", "MEDIA_MINIO_SECRET", "MEDIA_MINIO_BUCKET", "MEDIA_MINIO_RESULTS", "MEDIA_MINIO_ABSENT_BUCKET"} {
		if env[name] = os.Getenv(name); env[name] == "" {
			t.Fatalf("%s is not set (required when CARLOS_MINIO_TEST=1)", name)
		}
	}
	ctx := context.Background()
	endpoint, bucket := env["MINIO_ENDPOINT"], env["MEDIA_MINIO_BUCKET"]
	user := credentials.NewStaticCredentialsProvider(env["MEDIA_MINIO_KEY"], env["MEDIA_MINIO_SECRET"], "")
	console := s3.New(s3.Options{Region: minioRegion, BaseEndpoint: aws.String(endpoint), UsePathStyle: true, Credentials: user})
	stsClient := sts.New(sts.Options{Region: minioRegion, BaseEndpoint: aws.String(endpoint), Credentials: user})

	c := testConfig()
	c.Region, c.ResultsBucket, c.StorePrefix = minioRegion, env["MEDIA_MINIO_RESULTS"], bucket
	g := NewGrants(c, assumeRole(stsClient, "arn:minio:iam:::role/media-conversion"), console, WithS3Endpoint(endpoint))

	execution, err := media.NewExecutionID()
	if err != nil {
		t.Fatal(err)
	}
	source := make([]byte, 256<<10)
	if _, err := rand.Read(source); err != nil {
		t.Fatal(err)
	}
	// A key that needs escaping in a path, under a prefix of this run's own.
	key := "uploads/" + execution + "/a clip+é.mov"
	put := func(k string, b []byte) {
		t.Helper()
		if _, err := console.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(bucket), Key: aws.String(k), Body: bytes.NewReader(b)}); err != nil {
			t.Fatalf("seed %s: %v", k, err)
		}
	}
	put(key, source)
	etag := md5Hex(source)
	prefix := media.OutputPrefix(key, etag, media.PresetVideo720p, execution)

	// Head: the console's listing and a narrowed session on the object.
	h, err := g.Head(ctx, bucket, key)
	if err != nil || h.ETag != etag || h.Size != int64(len(source)) {
		t.Fatalf("Head = %+v, %v", h, err)
	}
	if _, err := g.Head(ctx, bucket, key+".absent"); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("Head of an absent key: %v", err)
	}

	r := media.GrantRequest{Bucket: bucket, SourceKey: key, SourceETag: etag, OutputPrefix: prefix, Execution: execution}
	for _, n := range media.OutputNames(media.PresetVideo720p) {
		r.Outputs = append(r.Outputs, media.OutputFile{Name: n, ContentType: media.ContentType(n)})
	}
	tr, expiry, err := g.Grant(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	p := media.Payload{V: 1, Execution: execution, Preset: media.PresetVideo720p, Expiry: expiry.Unix(), Transfers: tr,
		Limits: media.JobLimits{SourceBytes: 1 << 30, OutputBytes: media.MaxPutBytes}}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cfg := mediahandler.Config{Scratch: dir, Logf: t.Logf}

	// The presigned GET downloads under the right If-Match.
	dst := filepath.Join(dir, "source")
	if err := mediahandler.Download(ctx, cfg, p, dst); err != nil {
		t.Fatalf("download: %v", err)
	}
	got, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(got, source) {
		t.Fatalf("downloaded %d bytes of %d: %v", len(got), len(source), err)
	}
	// If-Match is signed: another value is refused by the signature.
	if status := sendTransfer(t, tr, tr.Source, nil, map[string]string{"If-Match": `"` + strings.Repeat("0", 32) + `"`}); status != http.StatusForbidden {
		t.Fatalf("GET with another If-Match = %d, want 403", status)
	}
	// Rewritten, the same URL answers 412 and the handler names it.
	put(key, append([]byte("rewritten "), source...))
	if status := sendTransfer(t, tr, tr.Source, nil, nil); status != http.StatusPreconditionFailed {
		t.Fatalf("GET after a rewrite = %d, want 412", status)
	}
	err = mediahandler.Download(ctx, cfg, p, filepath.Join(dir, "again"))
	if code := mediahandler.TransferCode(err); code != media.CodeSourceChanged {
		t.Fatalf("download after a rewrite: %v (code %q)", err, code)
	}

	// Each output PUT succeeds once, and its ETag is the MD5 of its bytes,
	// which the console's Track requires of a single-part PUT.
	for _, o := range tr.Outputs {
		content := []byte("output " + o.Name + " " + execution)
		path := filepath.Join(dir, o.Name)
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
		// Content-Type is signed: a compromised codec cannot choose another.
		if status := sendTransfer(t, tr, o, content, map[string]string{"Content-Type": "text/html"}); status != http.StatusForbidden {
			t.Fatalf("PUT %s with another Content-Type = %d, want 403", o.Name, status)
		}
		sum, err := mediahandler.Upload(ctx, cfg, p, o, path)
		if err != nil {
			t.Fatalf("upload %s: %v", o.Name, err)
		}
		if sum != md5Hex(content) {
			t.Fatalf("upload %s answered %q", o.Name, sum)
		}
		h, err := g.Head(ctx, bucket, prefix+o.Name)
		if err != nil || h.ETag != sum || h.Size != int64(len(content)) {
			t.Fatalf("Head of %s = %+v, %v; want the MD5 %s", o.Name, h, err, sum)
		}
		head, err := console.HeadObject(ctx, &s3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String(prefix + o.Name)})
		if err != nil || aws.ToString(head.ContentType) != media.ContentType(o.Name) {
			t.Fatalf("%s is stored as %q: %v", o.Name, aws.ToString(head.ContentType), err)
		}
		if status := sendTransfer(t, tr, o, content, nil); status != http.StatusPreconditionFailed {
			t.Fatalf("a second PUT of %s = %d, want 412", o.Name, status)
		}
		if _, err := mediahandler.Upload(ctx, cfg, p, o, path); mediahandler.TransferCode(err) != media.CodeEngineFailed {
			t.Fatalf("a second upload of %s: %v", o.Name, err)
		}
	}

	// The result object: create-only, read back bounded, deleted once.
	if _, err := g.ReadResult(ctx, execution); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("ReadResult before the PUT: %v", err)
	}
	result := []byte(`{"v":1}`)
	if status := sendTransfer(t, tr, tr.Result, result, nil); status != http.StatusOK {
		t.Fatalf("result PUT = %d", status)
	}
	if status := sendTransfer(t, tr, tr.Result, result, nil); status != http.StatusPreconditionFailed {
		t.Fatalf("a second result PUT = %d, want 412", status)
	}
	b, err := g.ReadResult(ctx, execution)
	if err != nil || !bytes.Equal(b, result) {
		t.Fatalf("ReadResult = %q, %v", b, err)
	}

	// Drills F1 and F2 on a versioned results bucket, as the deployment
	// bucket is. The old cleanup, a plain delete, leaves the result as a
	// noncurrent version under a marker, and the same create-only transfer
	// then succeeds over the marker.
	results := c.ResultsBucket
	resultKey := media.ResultKey(execution)
	v, err := console.GetBucketVersioning(ctx, &s3.GetBucketVersioningInput{Bucket: aws.String(results)})
	if err != nil || v.Status != s3types.BucketVersioningStatusEnabled {
		t.Fatalf("the results bucket must be versioned, as the deployment bucket is (the minio-contract check enables it): %v, %v", v, err)
	}
	sibling := resultKey + ".kept"
	if _, err := console.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(results), Key: aws.String(sibling), Body: bytes.NewReader([]byte("x"))}); err != nil {
		t.Fatal(err)
	}
	if _, err := console.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(results), Key: aws.String(resultKey)}); err != nil {
		t.Fatalf("the old cleanup's delete: %v", err)
	}
	if _, err := g.ReadResult(ctx, execution); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("ReadResult under the delete marker: %v", err)
	}
	if status := sendTransfer(t, tr, tr.Result, []byte("leaked"), nil); status != http.StatusOK {
		t.Fatalf("a create-only result PUT over the delete marker = %d, want 200 (F1)", status)
	}
	versions := func(key string) (objects, markers int) {
		t.Helper()
		out, err := console.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: aws.String(results), Prefix: aws.String(key)})
		if err != nil {
			t.Fatalf("ListObjectVersions: %v", err)
		}
		for _, o := range out.Versions {
			if aws.ToString(o.Key) == key {
				objects++
			}
		}
		for _, m := range out.DeleteMarkers {
			if aws.ToString(m.Key) == key {
				markers++
			}
		}
		return objects, markers
	}
	if o, m := versions(resultKey); o != 2 || m != 1 {
		t.Fatalf("after the old cleanup and a leaked PUT: %d versions, %d markers; want 2 and 1", o, m)
	}

	// DeleteResult removes every version and marker of the one key, and
	// leaves a key it only prefixes. Absent is success the second time.
	for range 2 {
		if err := g.DeleteResult(ctx, execution); err != nil {
			t.Fatalf("DeleteResult: %v", err)
		}
	}
	if o, m := versions(resultKey); o != 0 || m != 0 {
		t.Fatalf("after DeleteResult: %d versions, %d markers", o, m)
	}
	if o, _ := versions(sibling); o != 1 {
		t.Fatalf("DeleteResult touched %s", sibling)
	}
	if _, err := g.ReadResult(ctx, execution); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("ReadResult after the delete: %v", err)
	}
	// A transfer still in date can create the key again: that is why the
	// job table cleans only once the grant has expired (spec §11 A8).
	if status := sendTransfer(t, tr, tr.Result, []byte("leaked"), nil); status != http.StatusOK {
		t.Fatalf("a create-only result PUT after every version went = %d, want 200", status)
	}
	if err := g.DeleteResult(ctx, execution); err != nil {
		t.Fatalf("DeleteResult: %v", err)
	}
	out, err := console.ListObjectVersions(ctx, &s3.ListObjectVersionsInput{Bucket: aws.String(results), Prefix: aws.String(sibling)})
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range out.Versions {
		if _, err := console.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(results), Key: o.Key, VersionId: o.VersionId}); err != nil {
			t.Fatalf("remove %s: %v", sibling, err)
		}
	}

	// Cleanup through the adapter: absent keys are success the second time.
	var keys []string
	for _, n := range media.OutputNames(media.PresetVideo720p) {
		keys = append(keys, prefix+n)
	}
	for range 2 {
		if err := g.DeleteOutputs(ctx, bucket, keys); err != nil {
			t.Fatalf("DeleteOutputs: %v", err)
		}
	}
	if _, err := g.Head(ctx, bucket, keys[0]); !errors.Is(err, media.ErrNotFound) {
		t.Fatalf("Head of a deleted output: %v", err)
	}
	// MinIO authorises before it looks for the bucket, so the user may delete
	// in this one absent bucket: the answer is NoSuchBucket, and a denial
	// stays fatal.
	if err := g.DeleteOutputs(ctx, env["MEDIA_MINIO_ABSENT_BUCKET"], keys); err != nil {
		t.Fatalf("DeleteOutputs on a missing bucket: %v", err)
	}
	if _, err := console.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)}); err != nil {
		t.Fatalf("remove the source: %v", err)
	}
}
