package release

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
)

// GetStamped reads the body and what identifies this write of the object
// from one GetObject: the ETag, the version id and the last-modified
// time. On a versioned SSE-S3 bucket two writes of the same bytes share
// an ETag (the body's MD5) and differ in version id and time, which is
// what a reader bracketing its own work needs to see (member backups 2a,
// Astra's review of R1b).
func TestS3GetStampedCarriesTheVersion(t *testing.T) {
	t.Parallel()
	const etag = `"same-bytes-md5"`
	versions := []string{"v1", "v2"}
	times := []string{"Thu, 12 Nov 2026 03:00:00 GMT", "Thu, 12 Nov 2026 03:04:00 GMT"}
	var reqs atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(reqs.Add(1)) - 1
		if r.URL.Path == "/b/gone" {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`<Error><Code>NoSuchKey</Code></Error>`))
			return
		}
		w.Header().Set("ETag", etag)
		w.Header().Set("x-amz-version-id", versions[n%2])
		w.Header().Set("Last-Modified", times[n%2])
		_, _ = w.Write([]byte("body"))
	}))
	defer srv.Close()
	client := awss3.New(awss3.Options{
		Region:       "us-east-1",
		Credentials:  credentials.NewStaticCredentialsProvider("k", "s", ""),
		BaseEndpoint: aws.String(srv.URL),
		UsePathStyle: true,
		Retryer:      aws.NopRetryer{},
	})
	s := &S3Store{Client: client, Bucket: "b"}
	ctx := context.Background()

	body, first, err := GetStamped(ctx, s, "k")
	if err != nil || string(body) != "body" {
		t.Fatalf("first read: %q, %v", body, err)
	}
	_, second, err := GetStamped(ctx, s, "k")
	if err != nil {
		t.Fatal(err)
	}
	if n := reqs.Load(); n != 2 {
		t.Fatalf("%d requests for two reads, want one each", n)
	}
	if first.ETag != etag || first.VersionID != "v1" || !first.LastModified.Equal(time.Date(2026, 11, 12, 3, 0, 0, 0, time.UTC)) {
		t.Fatalf("first stamp %+v", first)
	}
	if first.Same(second) || second.VersionID != "v2" || second.ETag != first.ETag {
		t.Fatalf("two writes of the same bytes: stamps %+v and %+v must differ, by version and time only", first, second)
	}
	if !first.Same(first) {
		t.Fatal("a stamp is not the same as itself")
	}
	if _, _, err := GetStamped(ctx, s, "gone"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a missing key = %v, want os.ErrNotExist", err)
	}
}

// A store with no versions (DirStore) stamps a read with its ETag alone,
// from its ordinary Get.
func TestGetStampedFallsBackToTheETag(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	d := NewDirStore(t.TempDir())
	if _, err := d.Put(ctx, "a.json", []byte("one"), ""); err != nil {
		t.Fatal(err)
	}
	body, st, err := GetStamped(ctx, d, "a.json")
	_, etag, _ := d.Get(ctx, "a.json")
	if err != nil || string(body) != "one" || st != (ObjectStamp{ETag: etag}) {
		t.Fatalf("GetStamped = %q, %+v, %v; want the body and ETag %q only", body, st, err, etag)
	}
	if _, _, err := GetStamped(ctx, d, "absent.json"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a missing key = %v, want os.ErrNotExist", err)
	}
}
