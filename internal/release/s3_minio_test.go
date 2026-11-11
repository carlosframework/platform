package release_test

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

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

// TestS3StoreMinioVersions runs ListVersionsPage, ListVersionDirsWithCount
// and DeleteVersions against a real VERSIONED bucket: every rewrite of a key
// is a noncurrent version, a plain Delete adds a delete marker on top, and
// only a delete naming the version ID removes data. It needs a versioned
// bucket and a user allowed s3:ListBucketVersions, s3:PutObject, s3:DeleteObject
// and s3:DeleteObjectVersion on it (MINIO_VERSIONED_BUCKET, _KEY, _SECRET),
// so it skips unless those are set as well as CARLOS_MINIO_TEST=1.
// .amadan/ci.d/30-minio-contract provisions that bucket and user, and requires
// this test to PASS rather than silently accepting a skip.
func TestS3StoreMinioVersions(t *testing.T) {
	if os.Getenv("CARLOS_MINIO_TEST") != "1" {
		t.Skip("set CARLOS_MINIO_TEST=1 and the MINIO_VERSIONED_* env vars to run the versioned S3Store test")
	}
	bucket := os.Getenv("MINIO_VERSIONED_BUCKET")
	if bucket == "" {
		t.Skip("MINIO_VERSIONED_BUCKET is not set: no versioned bucket provisioned for this run")
	}
	endpoint := minioEnv(t, "MINIO_ENDPOINT")
	key := minioEnv(t, "MINIO_VERSIONED_KEY")
	secret := minioEnv(t, "MINIO_VERSIONED_SECRET")
	client := awss3.New(awss3.Options{
		Region:                     "us-east-1",
		Credentials:                credentials.NewStaticCredentialsProvider(key, secret, ""),
		BaseEndpoint:               aws.String(endpoint),
		UsePathStyle:               true,
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	})
	s := &release.S3Store{Client: client, Bucket: bucket}
	ctx := context.Background()

	run := fmt.Sprintf("vtest-%d/", time.Now().UnixNano())
	live := run + "apps/a/x/analytics/box1/days/2020-01-01.json"
	gone := run + "apps/a/x/analytics/box2/days/2020-01-02.json" // ends under a delete marker
	other := run + "apps/a/x/logs/keep.json"
	t.Cleanup(func() { // leave nothing behind, whatever the test did
		all := listAllVersions(t, s, run, 1000)
		_ = s.DeleteVersions(ctx, all)
	})
	etags := map[string]string{} // create-only first, then replace-only
	for i := 0; i < 3; i++ {
		for _, k := range []string{live, gone, other} {
			etag, err := s.Put(ctx, k, []byte(fmt.Sprintf("v%d", i)), etags[k])
			if err != nil {
				t.Fatal(err)
			}
			etags[k] = etag
		}
	}
	if err := s.Delete(ctx, gone); err != nil { // current version becomes a delete marker
		t.Fatal(err)
	}

	// Marker-only trees are invisible to ListDirs but found by version dirs.
	dirs, n, err := s.ListVersionDirsWithCount(ctx, run+"apps/a/x/analytics")
	if err != nil || n < 1 || strings.Join(dirs, ",") != run+"apps/a/x/analytics/box1/,"+run+"apps/a/x/analytics/box2/" {
		t.Fatalf("version dirs = %v (%d requests), err %v", dirs, n, err)
	}
	// Plain ListDirs on a marker-only tree differs by backend: AWS S3 hides
	// box2, MinIO still returns it. The prune does not rely on either answer
	// (it discovers trees by version dirs), so only the live box is required.
	live0, err := s.ListDirs(ctx, run+"apps/a/x/analytics")
	if err != nil || len(live0) < 1 || live0[0] != run+"apps/a/x/analytics/box1/" {
		t.Fatalf("plain ListDirs = %v, err %v: expected the live box first", live0, err)
	}

	// Page by 2 so a page boundary falls inside one key's versions.
	small := listAllVersions(t, s, run, 2)
	big := listAllVersions(t, s, run, 1000)
	if len(small) != 10 || len(big) != 10 { // 3+3+3 versions + 1 marker
		t.Fatalf("small=%d big=%d, want 10 each: %v", len(small), len(big), big)
	}
	seen := map[release.ObjectVersion]bool{}
	for _, v := range small {
		if seen[v] {
			t.Fatalf("version repeated across pages: %+v", v)
		}
		seen[v] = true
	}
	for _, v := range big {
		if !seen[v] {
			t.Fatalf("version missing from small pages: %+v", v)
		}
	}
	markers := 0
	for _, v := range big {
		if v.IsDeleteMarker {
			markers++
		}
		if v.VersionID == "" {
			t.Fatalf("empty version id: %v", v)
		}
	}
	if markers != 1 {
		t.Fatalf("delete markers = %d, want 1", markers)
	}

	// Delete every version under analytics/ only.
	var doomed []release.ObjectVersion
	for _, v := range big {
		if strings.Contains(v.Key, "/analytics/") {
			doomed = append(doomed, v)
		}
	}
	if len(doomed) != 7 {
		t.Fatalf("doomed = %d, want 7", len(doomed))
	}
	// Delete each page before following its continuation, as the prune does.
	// The next request must still work when its marker version is now gone.
	km, vm := "", ""
	deleted := 0
	for i := 0; i < 20; i++ {
		page, nk, nv, err := s.ListVersionsPage(ctx, run+"apps/a/x/analytics/", km, vm, 2)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.DeleteVersions(ctx, page); err != nil {
			t.Fatal(err)
		}
		deleted += len(page)
		if nk == "" {
			break
		}
		km, vm = nk, nv
	}
	if deleted != len(doomed) {
		t.Fatalf("deleted %d versions, want %d", deleted, len(doomed))
	}
	after := listAllVersions(t, s, run, 1000)
	if len(after) != 3 {
		t.Fatalf("after delete %v, want only the three logs versions", after)
	}
	for _, v := range after {
		if !strings.Contains(v.Key, "/logs/") {
			t.Fatalf("an analytics version survived: %v", v)
		}
	}
	if err := s.DeleteVersions(ctx, doomed); err != nil {
		t.Fatalf("deleting already-gone versions should succeed: %v", err)
	}
	if err := s.DeleteVersions(ctx, []release.ObjectVersion{{Key: live}}); err == nil {
		t.Fatal("a key-only delete must be refused")
	}
}

func listAllVersions(t *testing.T, s *release.S3Store, prefix string, limit int) []release.ObjectVersion {
	t.Helper()
	var all []release.ObjectVersion
	km, vm := "", ""
	for i := 0; i < 1000; i++ {
		page, nk, nv, err := s.ListVersionsPage(context.Background(), prefix, km, vm, limit)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, page...)
		if nk == "" && nv == "" {
			return all
		}
		km, vm = nk, nv
	}
	t.Fatal("version listing did not finish")
	return nil
}
