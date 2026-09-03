package release

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDirStorePageListerOrdersAndBounds(t *testing.T) {
	ctx := context.Background()
	d := NewDirStore(t.TempDir())
	for _, k := range []string{"q/c", "q/a", "q/e", "q/b", "q/d", "other/z"} {
		if _, err := d.Put(ctx, k, []byte("x"), ""); err != nil {
			t.Fatal(err)
		}
	}

	// Sorted, bounded, and the prefix is respected.
	got, err := d.ListPage(ctx, "q/", "", 3)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"q/a", "q/b", "q/c"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("first page = %v, want %v", got, want)
	}

	// startAfter is EXCLUSIVE, so paging is "the last key I saw".
	got, err = d.ListPage(ctx, "q/", "q/c", 3)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"q/d", "q/e"}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("second page = %v, want %v", got, want)
	}

	// Paging to the end terminates rather than repeating.
	got, err = d.ListPage(ctx, "q/", "q/e", 3)
	if err != nil || len(got) != 0 {
		t.Fatalf("past the end = %v, %v", got, err)
	}

	// limit <= 0 means no bound.
	got, err = d.ListPage(ctx, "q/", "", 0)
	if err != nil || len(got) != 5 {
		t.Fatalf("unbounded = %v, %v", got, err)
	}
}

// The S3 half, against an in-process fake rather than a live bucket.
//
// The point of this test is that ListPage puts start-after and max-keys ON THE
// WIRE. Nothing else in the package does — the other listings paginate through
// everything — and a drain that silently enumerated a flooded app's whole
// queue every 30 seconds would still look correct from the outside.
func TestS3StorePageListerBoundsTheRequest(t *testing.T) {
	var gotStartAfter, gotMaxKeys, gotPrefix string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		gotStartAfter, gotMaxKeys, gotPrefix = q.Get("start-after"), q.Get("max-keys"), q.Get("prefix")
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?>
<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
  <Name>b</Name><KeyCount>2</KeyCount><IsTruncated>true</IsTruncated>
  <Contents><Key>q/d</Key><Size>1</Size></Contents>
  <Contents><Key>q/e</Key><Size>1</Size></Contents>
</ListBucketResult>`)
	}))
	defer srv.Close()

	rgwEnv(t, srv.URL)
	s, err := NewS3Store(context.Background(), "b")
	if err != nil {
		t.Fatal(err)
	}

	keys, err := s.ListPage(context.Background(), "q/", "q/c", 2)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(keys) != fmt.Sprint([]string{"q/d", "q/e"}) {
		t.Fatalf("keys = %v", keys)
	}
	if gotStartAfter != "q/c" {
		t.Fatalf("start-after = %q, want the caller's cursor on the wire", gotStartAfter)
	}
	if gotMaxKeys != "2" {
		t.Fatalf("max-keys = %q, want the bound on the wire — otherwise the cap is a lie", gotMaxKeys)
	}
	if gotPrefix != "q/" {
		t.Fatalf("prefix = %q", gotPrefix)
	}
}

// An empty cursor sends no start-after at all, rather than an empty one.
func TestS3StorePageListerOmitsEmptyCursor(t *testing.T) {
	var sawStartAfter bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, sawStartAfter = r.URL.Query()["start-after"]
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?>
<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/"><Name>b</Name><KeyCount>0</KeyCount></ListBucketResult>`)
	}))
	defer srv.Close()

	rgwEnv(t, srv.URL)
	s, err := NewS3Store(context.Background(), "b")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ListPage(context.Background(), "q/", "", 10); err != nil {
		t.Fatal(err)
	}
	if sawStartAfter {
		t.Fatal("an empty cursor was sent as start-after=")
	}
}

// "limit <= 0 means no bound" has to be true of BOTH stores, or a caller
// asking for everything gets everything from DirStore and the first thousand
// keys from S3 — with nothing to say there was more. One ListObjectsV2 is
// capped at a thousand and reports IsTruncated; the unbounded path has to
// follow it.
func TestS3StorePageListerUnboundedFollowsTruncation(t *testing.T) {
	var pages int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pages++
		w.Header().Set("Content-Type", "application/xml")
		if pages == 1 {
			// A truncated first page, exactly as S3 answers one.
			fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?>
<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
  <Name>b</Name><KeyCount>2</KeyCount><IsTruncated>true</IsTruncated>
  <NextContinuationToken>tok</NextContinuationToken>
  <Contents><Key>q/a</Key><Size>1</Size></Contents>
  <Contents><Key>q/b</Key><Size>1</Size></Contents>
</ListBucketResult>`)
			return
		}
		if got := r.URL.Query().Get("continuation-token"); got != "tok" {
			t.Errorf("second request carried continuation-token %q, want the token the first page gave", got)
		}
		fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?>
<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
  <Name>b</Name><KeyCount>1</KeyCount><IsTruncated>false</IsTruncated>
  <Contents><Key>q/c</Key><Size>1</Size></Contents>
</ListBucketResult>`)
	}))
	defer srv.Close()

	rgwEnv(t, srv.URL)
	s, err := NewS3Store(context.Background(), "b")
	if err != nil {
		t.Fatal(err)
	}
	keys, err := s.ListPage(context.Background(), "q/", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(keys) != fmt.Sprint([]string{"q/a", "q/b", "q/c"}) {
		t.Fatalf("unbounded listing = %v, want every key across both pages", keys)
	}
	if pages != 2 {
		t.Fatalf("made %d requests, want the truncation followed", pages)
	}
}

// And the BOUNDED case stays one request, which is the whole reason this
// interface exists: a drain that paged through a flooded app's entire queue
// every tick would be paying for the listing it deliberately declined to act
// on.
func TestS3StorePageListerBoundedStaysOneRequest(t *testing.T) {
	var requests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "application/xml")
		fmt.Fprint(w, `<?xml version="1.0" encoding="UTF-8"?>
<ListBucketResult xmlns="http://s3.amazonaws.com/doc/2006-03-01/">
  <Name>b</Name><KeyCount>1</KeyCount><IsTruncated>true</IsTruncated>
  <NextContinuationToken>tok</NextContinuationToken>
  <Contents><Key>q/a</Key><Size>1</Size></Contents>
</ListBucketResult>`)
	}))
	defer srv.Close()

	rgwEnv(t, srv.URL)
	s, err := NewS3Store(context.Background(), "b")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ListPage(context.Background(), "q/", "", 1); err != nil {
		t.Fatal(err)
	}
	if requests != 1 {
		t.Fatalf("a bounded listing made %d requests, want exactly one", requests)
	}
}
