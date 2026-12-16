package release_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/s3fake"
)

// TestGetLimitedStores: on both real stores an object exactly at the limit
// is read whole, one byte over is ErrTooLarge, and a missing key is
// os.ErrNotExist.
func TestGetLimitedStores(t *testing.T) {
	dir := release.NewDirStore(t.TempDir())
	fake := s3fake.New(release.NewDirStore(t.TempDir()))
	ts := httptest.NewServer(fake)
	t.Cleanup(ts.Close)
	s3 := &release.S3Store{Client: awss3.New(awss3.Options{
		Region:                     "us-east-1",
		Credentials:                credentials.NewStaticCredentialsProvider("x", "y", ""),
		BaseEndpoint:               aws.String(ts.URL),
		UsePathStyle:               true,
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	}), Bucket: "carlos-getlimited"}
	const limit = 64
	ctx := context.Background()
	for name, s := range map[string]release.Store{"dirstore": dir, "s3": s3} {
		at := bytes.Repeat([]byte("a"), limit)
		over := bytes.Repeat([]byte("b"), limit+1)
		for key, body := range map[string][]byte{"k/at": at, "k/over": over} {
			if _, err := s.Put(ctx, key, body, ""); err != nil {
				t.Fatalf("%s: put %s: %v", name, key, err)
			}
		}
		if b, err := release.GetLimited(ctx, s, "k/at", limit); err != nil || !bytes.Equal(b, at) {
			t.Errorf("%s: at the limit: %d bytes, %v", name, len(b), err)
		}
		if b, err := release.GetLimited(ctx, s, "k/over", limit); !errors.Is(err, release.ErrTooLarge) || b != nil {
			t.Errorf("%s: over the limit: %d bytes, %v; want ErrTooLarge", name, len(b), err)
		}
		if _, err := release.GetLimited(ctx, s, "k/missing", limit); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: missing: %v, want os.ErrNotExist", name, err)
		}
	}
}

// endless is a body with no end that counts what was read from it.
type endless struct{ n int64 }

func (e *endless) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = 'x'
	}
	e.n += int64(len(p))
	return len(p), nil
}

// openerStore streams body from Open; its Get must never be used.
type openerStore struct {
	release.Store
	body   *endless
	etag   string
	closed bool
	gets   int
}

func (s *openerStore) Get(context.Context, string) ([]byte, string, error) {
	s.gets++
	return nil, "", errors.New("Get buffers the whole object")
}

func (s *openerStore) Open(context.Context, string) (io.ReadCloser, string, error) {
	return struct {
		io.Reader
		io.Closer
	}{s.body, closerFunc(func() error { s.closed = true; return nil })}, s.etag, nil
}

type closerFunc func() error

func (f closerFunc) Close() error { return f() }

// getOnlyStore can only Get; body is what it answers.
type getOnlyStore struct {
	release.Store
	body []byte
}

func (s *getOnlyStore) Get(context.Context, string) ([]byte, string, error) {
	return s.body, "", nil
}

// TestGetLimitedReadsNoFurther: on a store that streams, an object with no
// end is refused having read at most limit+1 bytes of it, and closed, with
// no Get. A store that can only Get (a test fake) is judged by the same
// limit after its Get.
func TestGetLimitedReadsNoFurther(t *testing.T) {
	const limit = 1 << 20
	ctx := context.Background()
	s := &openerStore{body: &endless{}}
	if _, err := release.GetLimited(ctx, s, "control/x.json", limit); !errors.Is(err, release.ErrTooLarge) {
		t.Fatalf("endless object: %v, want ErrTooLarge", err)
	}
	if s.body.n > limit+1 || s.gets != 0 || !s.closed {
		t.Fatalf("read %d bytes (limit %d), %d Gets, closed %v", s.body.n, limit, s.gets, s.closed)
	}
	if b, err := release.GetLimited(ctx, &getOnlyStore{body: []byte("ok")}, "k", 2); err != nil || string(b) != "ok" {
		t.Fatalf("get-only store at the limit: %q, %v", b, err)
	}
	if _, err := release.GetLimited(ctx, &getOnlyStore{body: []byte("big")}, "k", 2); !errors.Is(err, release.ErrTooLarge) {
		t.Fatalf("get-only store over the limit: %v, want ErrTooLarge", err)
	}
}

// TestGetLimitedETag: on both real stores the ETag comes back with the body,
// and with ErrTooLarge for an object over the limit, and it is the one a
// conditional Put replaces against (the sign-in publisher's step 1 and 3).
func TestGetLimitedETag(t *testing.T) {
	fake := s3fake.New(release.NewDirStore(t.TempDir()))
	ts := httptest.NewServer(fake)
	t.Cleanup(ts.Close)
	s3 := &release.S3Store{Client: awss3.New(awss3.Options{
		Region:                     "us-east-1",
		Credentials:                credentials.NewStaticCredentialsProvider("x", "y", ""),
		BaseEndpoint:               aws.String(ts.URL),
		UsePathStyle:               true,
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	}), Bucket: "carlos-getlimited-etag"}
	const limit = 64
	ctx := context.Background()
	for name, s := range map[string]release.Store{"dirstore": release.NewDirStore(t.TempDir()), "s3": s3} {
		for key, n := range map[string]int{"k/at": limit, "k/over": 3 * limit} {
			body := bytes.Repeat([]byte("z"), n)
			put, err := s.Put(ctx, key, body, "")
			if err != nil {
				t.Fatalf("%s: put %s: %v", name, key, err)
			}
			b, etag, err := release.GetLimitedETag(ctx, s, key, limit)
			if n <= limit && (err != nil || !bytes.Equal(b, body)) {
				t.Fatalf("%s: %s: %d bytes, %v", name, key, len(b), err)
			}
			if n > limit && (!errors.Is(err, release.ErrTooLarge) || b != nil) {
				t.Fatalf("%s: %s: %d bytes, %v; want ErrTooLarge", name, key, len(b), err)
			}
			if etag == "" || etag != put {
				t.Fatalf("%s: %s: etag %q, want the Put's %q", name, key, etag, put)
			}
			if _, err := s.Put(ctx, key, []byte("replaced"), etag); err != nil {
				t.Fatalf("%s: %s: replace against the etag: %v", name, key, err)
			}
		}
	}
	// On a store that streams, the etag of an endless object comes back with
	// ErrTooLarge having read at most limit+1 bytes.
	s := &openerStore{body: &endless{}, etag: "E"}
	if _, etag, err := release.GetLimitedETag(ctx, s, "control/x.json", limit); !errors.Is(err, release.ErrTooLarge) || etag != "E" || s.body.n > limit+1 {
		t.Fatalf("endless: etag %q, %v, read %d", etag, err, s.body.n)
	}
}

// A plain DirStore read keeps its old cost: Open, OpenObject and GetLimited
// never hash the file (Open's etag stays ""), Get hashes only the body it
// already holds, and only GetLimitedETag pays for the content hash.
func TestDirStorePlainReadsDoNotHash(t *testing.T) {
	ctx := context.Background()
	d := release.NewDirStore(t.TempDir())
	body := bytes.Repeat([]byte("p"), 1<<20)
	put, err := d.Put(ctx, "k/plain", body, "")
	if err != nil {
		t.Fatal(err)
	}
	before := release.ContentHashedReads()
	rc, etag, err := d.Open(ctx, "k/plain")
	if err != nil {
		t.Fatal(err)
	}
	rc.Close()
	if etag != "" {
		t.Fatalf("Open etag %q: Open hashed the file", etag)
	}
	if rc, etag, err := release.OpenObject(ctx, d, "k/plain"); err != nil || etag != "" {
		t.Fatalf("OpenObject: etag %q, %v", etag, err)
	} else {
		rc.Close()
	}
	if _, err := release.GetLimited(ctx, d, "k/plain", 2<<20); err != nil {
		t.Fatal(err)
	}
	if _, etag, err := d.Get(ctx, "k/plain"); err != nil || etag != put {
		t.Fatalf("Get: etag %q, %v", etag, err)
	}
	if n := release.ContentHashedReads() - before; n != 0 {
		t.Fatalf("plain reads hashed %d times", n)
	}
	if _, etag, err := release.GetLimitedETag(ctx, d, "k/plain", 2<<20); err != nil || etag != put {
		t.Fatalf("GetLimitedETag: etag %q, %v", etag, err)
	}
	if n := release.ContentHashedReads() - before; n != 1 {
		t.Fatalf("GetLimitedETag hashed %d times, want 1", n)
	}
}
