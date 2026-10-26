package s3fake

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/carlosframework/platform/internal/release"
)

// fakeStore is an S3Store talking to a fresh fake over a fresh DirStore,
// with the SDK's retries off so one store call is one request.
func fakeStore(t *testing.T) (*release.S3Store, *Server, *release.DirStore, string) {
	t.Helper()
	root := t.TempDir()
	dir := release.NewDirStore(root)
	fake := New(dir)
	ts := httptest.NewServer(fake)
	t.Cleanup(ts.Close)
	client := awss3.New(awss3.Options{
		Region:                     "us-east-1",
		Credentials:                credentials.NewStaticCredentialsProvider("x", "y", ""),
		BaseEndpoint:               aws.String(ts.URL),
		UsePathStyle:               true,
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
		RetryMaxAttempts:           1,
	})
	return &release.S3Store{Client: client, Bucket: "b"}, fake, dir, root
}

func seed(t *testing.T, d *release.DirStore, keys ...string) {
	t.Helper()
	for _, k := range keys {
		if _, err := d.Put(context.Background(), k, []byte("body of "+k), ""); err != nil {
			t.Fatal(err)
		}
	}
}

// seedFiles writes keys straight into the DirStore's root: the store's
// own Put syncs every file, which costs seconds over thousands of keys.
func seedFiles(t *testing.T, root string, keys ...string) {
	t.Helper()
	for _, k := range keys {
		p := filepath.Join(root, filepath.FromSlash(k))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("body of "+k), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// requestsFor is how many requests f answered while do ran.
func requestsFor(t *testing.T, f *Server, do func() error) int64 {
	t.Helper()
	before := f.Requests()
	if err := do(); err != nil {
		t.Fatal(err)
	}
	return f.Requests() - before
}

// A listing costs what it costs on S3: a page holds 1,000 entries, and a
// delimiter page spends them on objects at the level as well as on the
// prefixes it returns.
func TestS3FakePagesLikeS3(t *testing.T) {
	s, fake, _, root := fakeStore(t)
	ctx := context.Background()

	var many []string
	for i := range 1001 {
		many = append(many, fmt.Sprintf("big/k%04d", i))
	}
	seedFiles(t, root, many...)
	var listed []string
	if n := requestsFor(t, fake, func() (err error) { listed, err = s.List(ctx, "big/"); return }); n != 2 {
		t.Errorf("List of 1,001 objects took %d requests, want 2", n)
	}
	if !slices.Equal(listed, many) {
		t.Errorf("List returned %d keys, want the 1,001 seeded in order", len(listed))
	}
	var mods []release.KeyMod
	if n := requestsFor(t, fake, func() (err error) { mods, err = s.ListMod(ctx, "big/"); return }); n != 2 {
		t.Errorf("ListMod of 1,001 objects took %d requests, want 2", n)
	}
	if len(mods) != 1001 {
		t.Errorf("ListMod returned %d entries, want 1,001", len(mods))
	} else if mods[0].Mod.IsZero() {
		t.Errorf("ListMod's first entry %+v has no stamp", mods[0])
	}

	var level []string
	for i := range 1500 {
		level = append(level, fmt.Sprintf("lvl/o%04d.json", i))
	}
	level = append(level, "lvl/a/x.json", "lvl/a/y.json", "lvl/zz/deep/z.json")
	seedFiles(t, root, level...)
	var dirs []string
	if n := requestsFor(t, fake, func() (err error) { dirs, err = s.ListDirs(ctx, "lvl/"); return }); n != 2 {
		t.Errorf("ListDirs over 1,500 objects and 2 prefixes took %d requests, want 2", n)
	}
	if want := []string{"lvl/a/", "lvl/zz/"}; !slices.Equal(dirs, want) {
		t.Errorf("ListDirs = %q, want %q", dirs, want)
	}
	// start-after inside a common prefix: S3 returns no common prefix that
	// sorts at or before it, though a key under it (sa/a/y.json) is past it.
	seedFiles(t, root, "sa/a/x.json", "sa/a/y.json", "sa/b.json", "sa/zz/z.json")
	out, err := s.Client.ListObjectsV2(ctx, &awss3.ListObjectsV2Input{
		Bucket: aws.String("b"), Prefix: aws.String("sa/"), Delimiter: aws.String("/"),
		StartAfter: aws.String("sa/a/x.json"),
	})
	if err != nil {
		t.Fatal(err)
	}
	var cps, objs []string
	for _, cp := range out.CommonPrefixes {
		cps = append(cps, aws.ToString(cp.Prefix))
	}
	for _, o := range out.Contents {
		objs = append(objs, aws.ToString(o.Key))
	}
	if want := []string{"sa/zz/"}; !slices.Equal(cps, want) {
		t.Errorf("common prefixes after sa/a/x.json = %q, want %q", cps, want)
	}
	if want := []string{"sa/b.json"}; !slices.Equal(objs, want) {
		t.Errorf("contents after sa/a/x.json = %q, want %q", objs, want)
	}

	if n := requestsFor(t, fake, func() (err error) { listed, err = s.List(ctx, "empty/"); return }); n != 1 || len(listed) != 0 {
		t.Errorf("List of an empty prefix took %d requests and returned %q, want 1 and nothing", n, listed)
	}
	if n := requestsFor(t, fake, func() (err error) { dirs, err = s.ListDirs(ctx, "empty/"); return }); n != 1 || len(dirs) != 0 {
		t.Errorf("ListDirs of an empty prefix took %d requests and returned %q, want 1 and nothing", n, dirs)
	}

	// A bounded page is one request, starting after the given key.
	var page []string
	if n := requestsFor(t, fake, func() (err error) { page, err = s.ListPage(ctx, "big/", "big/k0997", 2); return }); n != 1 {
		t.Errorf("ListPage took %d requests, want 1", n)
	}
	if want := []string{"big/k0998", "big/k0999"}; !slices.Equal(page, want) {
		t.Errorf("ListPage = %q, want %q", page, want)
	}
	// Unbounded with a start: the paginator sends start-after on every page.
	if n := requestsFor(t, fake, func() (err error) { page, err = s.ListPage(ctx, "big/", "big/k0000", 0); return }); n != 1 {
		t.Errorf("unbounded ListPage after the first key took %d requests, want 1 (1,000 keys left)", n)
	}
	if len(page) != 1000 {
		t.Errorf("unbounded ListPage returned %d keys, want 1,000", len(page))
	} else if page[0] != "big/k0001" || page[999] != "big/k1000" {
		t.Errorf("unbounded ListPage ran %q to %q, want big/k0001 to big/k1000", page[0], page[999])
	}
}

// The change index rides on every mutation of a scoped key: the write,
// then the index's read and its write. The fake counts all three.
func TestS3FakeCountsChangeIndexRequests(t *testing.T) {
	dir := release.NewDirStore(t.TempDir())
	fake := New(dir)
	ts := httptest.NewServer(fake)
	t.Cleanup(ts.Close)
	t.Setenv("CARLOS_S3_ENDPOINT", ts.URL)
	t.Setenv("AWS_ACCESS_KEY_ID", "x")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "y")
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	ctx := context.Background()
	s, err := release.NewDeploymentS3Store(ctx, "b")
	if err != nil {
		t.Fatal(err)
	}
	if n := requestsFor(t, fake, func() error {
		_, err := s.Put(ctx, "apps/shop/web/state.json", []byte("{}"), "")
		return err
	}); n != 3 {
		t.Errorf("one scoped Put took %d requests, want 3 (write, index read, index write)", n)
	}
	idx, _, err := release.ReadChangeIndex(ctx, dir)
	if err != nil || idx.Entries["apps/shop/web"] != 1 {
		t.Fatalf("change index after one Put = %+v (%v), want apps/shop/web at 1", idx, err)
	}
}

func TestS3FakeDelayAndHook(t *testing.T) {
	s, fake, dir, _ := fakeStore(t)
	ctx := context.Background()
	seed(t, dir, "k/one", "k/broken", "k/held")

	// A prefix is not an object, though the DirStore holds it as a
	// directory.
	if _, _, err := s.Get(ctx, "k"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Get of a prefix = %v, want not-exist", err)
	}

	fake.SetDelay(25 * time.Millisecond)
	start := time.Now()
	if _, _, err := s.Get(ctx, "k/one"); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took < 25*time.Millisecond {
		t.Errorf("a Get with a 25 ms delay took %v", took)
	}
	fake.SetDelay(0)

	hold := make(chan struct{})
	fake.OnRequest(func(r *http.Request) (int, <-chan struct{}) {
		switch r.URL.Path {
		case "/b/k/broken":
			return http.StatusInternalServerError, nil
		case "/b/k/held":
			return 0, hold
		}
		return 0, nil
	})
	if _, _, err := s.Get(ctx, "k/broken"); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Errorf("Get of the failed key = %v, want a server error", err)
	}
	if body, _, err := s.Get(ctx, "k/one"); err != nil || string(body) != "body of k/one" {
		t.Errorf("Get of another key = %q, %v; the hook failed it", body, err)
	}

	holding := make(chan struct{})
	fake.hookMu.Lock()
	fake.holding = func(*http.Request) { close(holding) }
	fake.hookMu.Unlock()
	type got struct {
		body []byte
		err  error
	}
	// Whatever fails below, the held request is released and its client
	// cancelled before the test server closes, so cleanup never hangs.
	var releaseOnce sync.Once
	releaseHold := func() { releaseOnce.Do(func() { close(hold) }) }
	getCtx, cancelGet := context.WithCancel(ctx)
	t.Cleanup(func() { releaseHold(); cancelGet() })
	done := make(chan got, 1)
	go func() {
		b, _, err := s.Get(getCtx, "k/held")
		done <- got{b, err}
	}()
	select {
	case <-holding:
	case <-time.After(5 * time.Second):
		t.Fatal("the held request never reached its hold")
	}
	// The object was read before the hold: deleting it now does not
	// change the answer the held request gives.
	if err := dir.Delete(ctx, "k/held"); err != nil {
		t.Fatal(err)
	}
	select {
	case g := <-done:
		t.Fatalf("the held Get answered before its hold closed: %q %v", g.body, g.err)
	case <-time.After(50 * time.Millisecond):
	}
	releaseHold()
	var g got
	select {
	case g = <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the held Get did not answer after its hold closed")
	}
	if g.err != nil || string(g.body) != "body of k/held" {
		t.Errorf("held Get = %q, %v; want the body read before the hold", g.body, g.err)
	}
}
