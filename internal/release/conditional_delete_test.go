package release

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
)

type deleteTrap struct {
	Store
	called bool
}

func (s *deleteTrap) Delete(context.Context, string) error { s.called = true; return nil }
func TestConditionalDeleteUnsupportedAndInvalidTags(t *testing.T) {
	ctx := context.Background()
	trap := &deleteTrap{}
	for _, s := range []Store{trap, NewPrefixStore(trap, "scope"), NewPrefixStore(NewPrefixStore(trap, "outer"), "inner")} {
		if e := DeleteIfMatch(ctx, s, "key", "etag"); !errors.Is(e, ErrConditionalDeleteUnsupported) {
			t.Fatal(e)
		}
	}
	if trap.called {
		t.Fatal("unconditional fallback")
	}
	d := NewDirStore(t.TempDir())
	etag, e := d.Put(ctx, "key", []byte("keep"), "")
	if e != nil {
		t.Fatal(e)
	}
	for _, bad := range []string{"", " ", "*", `"*"`, `""`, `W/"etag"`, `"one", "two"`, "one,two", "etag\r\nX-Test: bad", " etag", "etag ", "\tetag", `"broken`, `broken"`} {
		for _, fn := range []func() error{func() error { return DeleteIfMatch(ctx, d, "key", bad) }, func() error { return d.DeleteIfMatch(ctx, "key", bad) }, func() error { return (&S3Store{}).DeleteIfMatch(ctx, "key", bad) }} {
			if e := fn(); !errors.Is(e, ErrInvalidETag) {
				t.Fatalf("invalid tag accepted: %q: %v", bad, e)
			}
		}
	}
	b, got, e := d.Get(ctx, "key")
	if e != nil || string(b) != "keep" || got != etag {
		t.Fatal("invalid tag changed object")
	}
}
func TestConditionalDeleteDirRevisionAndPrefix(t *testing.T) {
	ctx := context.Background()
	d := NewDirStore(t.TempDir())
	scoped := NewPrefixStore(NewPrefixStore(d, "outer"), "inner")
	old, e := scoped.Put(ctx, "key", []byte("old"), "")
	if e != nil {
		t.Fatal(e)
	}
	current, e := scoped.Put(ctx, "key", []byte("new"), old)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = d.Put(ctx, "key", []byte("outside"), ""); e != nil {
		t.Fatal(e)
	}
	if e = DeleteIfMatch(ctx, scoped, "key", old); !errors.Is(e, ErrCASConflict) {
		t.Fatal(e)
	}
	b, _, e := d.Get(ctx, "outer/inner/key")
	if e != nil || string(b) != "new" {
		t.Fatal("stale tag deleted current object")
	}
	if e = DeleteIfMatch(ctx, scoped, "key", current); e != nil {
		t.Fatal(e)
	}
	if _, _, e = d.Get(ctx, "outer/inner/key"); !errors.Is(e, os.ErrNotExist) {
		t.Fatal(e)
	}
	if b, _, e = d.Get(ctx, "key"); e != nil || string(b) != "outside" {
		t.Fatal("scope escaped")
	}
	if e = DeleteIfMatch(ctx, scoped, "key", current); e != nil {
		t.Fatal("absence not idempotent", e)
	}
	if e = DeleteIfMatch(ctx, d, "../escape", current); e == nil {
		t.Fatal("traversal accepted")
	}
}
func TestConditionalDeleteDirRacesPut(t *testing.T) {
	ctx := context.Background()
	d := NewDirStore(t.TempDir())
	for i := 0; i < 100; i++ {
		key := fmt.Sprint(i)
		old, e := d.Put(ctx, key, []byte("old"), "")
		if e != nil {
			t.Fatal(e)
		}
		start := make(chan struct{})
		results := make(chan error, 2)
		go func() { <-start; _, e := d.Put(ctx, key, []byte("new"), old); results <- e }()
		go func() { <-start; results <- d.DeleteIfMatch(ctx, key, old) }()
		close(start)
		a, b := <-results, <-results
		if (a == nil) == (b == nil) {
			t.Fatal("both operations won or lost", a, b)
		}
		if a != nil && !errors.Is(a, ErrCASConflict) || b != nil && !errors.Is(b, ErrCASConflict) {
			t.Fatal(a, b)
		}
		body, _, e := d.Get(ctx, key)
		if e != nil && !errors.Is(e, os.ErrNotExist) {
			t.Fatal(e)
		}
		if e == nil && string(body) != "new" {
			t.Fatal("unexpected surviving revision")
		}
	}
}

func TestConditionalDeleteS3ActualWire(t *testing.T) {
	for _, absentStatus := range []int{204, 404} {
		t.Run(fmt.Sprint(absentStatus), func(t *testing.T) {
			var mu sync.Mutex
			objects := map[string]string{"/bucket/scope/key": "current", "/bucket/key": "outside"}
			calls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				calls++
				if r.Method != "DELETE" {
					t.Error("unexpected pre-read or method", r.Method)
					w.WriteHeader(405)
					return
				}
				if len(r.Header.Values("If-Match")) != 1 || r.Header.Get("If-Match") == "" || r.Header.Get("If-None-Match") != "" {
					t.Error("missing exact condition")
					w.WriteHeader(400)
					return
				}
				etag, exists := objects[r.URL.Path]
				if !exists {
					if absentStatus == 404 {
						w.Header().Set("Content-Type", "application/xml")
						w.WriteHeader(404)
						fmt.Fprint(w, `<Error><Code>NoSuchKey</Code></Error>`)
					} else {
						w.WriteHeader(204)
					}
					return
				}
				if r.Header.Get("If-Match") != `"`+etag+`"` {
					w.Header().Set("Content-Type", "application/xml")
					w.WriteHeader(412)
					fmt.Fprint(w, `<Error><Code>PreconditionFailed</Code></Error>`)
					return
				}
				delete(objects, r.URL.Path)
				w.WriteHeader(204)
			}))
			defer srv.Close()
			s := &S3Store{Bucket: "bucket", Client: awss3.New(awss3.Options{Region: "us-east-1", Credentials: credentials.NewStaticCredentialsProvider("fixture", "fixture", ""), BaseEndpoint: aws.String(srv.URL), UsePathStyle: true, RetryMaxAttempts: 1})}
			ctx := context.Background()
			scoped := NewPrefixStore(s, "scope")
			if e := DeleteIfMatch(ctx, scoped, "key", `"stale"`); !errors.Is(e, ErrCASConflict) {
				t.Fatal(e)
			}
			mu.Lock()
			retained := objects["/bucket/scope/key"]
			mu.Unlock()
			if retained != "current" {
				t.Fatal("wrong tag deleted object")
			}
			if e := DeleteIfMatch(ctx, scoped, "key", `"current"`); e != nil {
				t.Fatal(e)
			}
			if e := DeleteIfMatch(ctx, scoped, "key", `"current"`); e != nil {
				t.Fatal("absence not accepted", e)
			}
			mu.Lock()
			defer mu.Unlock()
			if _, ok := objects["/bucket/scope/key"]; ok || objects["/bucket/key"] != "outside" || calls != 3 {
				t.Fatal("conditional scope or request count", objects, calls)
			}
		})
	}
}

func TestDepartureIndexedDeleteAcknowledgesBoth(t *testing.T) {
	ctx := t.Context()
	s := NewDirStore(t.TempDir())
	key := "control/edges/dead.json"
	tag, err := s.Put(ctx, key, []byte("old"), "")
	if err != nil {
		t.Fatal(err)
	}
	if err = DeleteIfMatchIndexed(ctx, s, key, tag); err != nil {
		t.Fatal(err)
	}
	idx, _, err := ReadChangeIndex(ctx, s)
	if err != nil || idx.Entries["control/edges"] != 1 {
		t.Fatal(idx, err)
	}
	if err = DeleteIfMatchIndexed(ctx, &deleteTrap{}, key, tag); !errors.Is(err, ErrConditionalDeleteUnsupported) {
		t.Fatal(err)
	}
}
func TestDepartureIndexedDeleteReturnsIndexFailure(t *testing.T) {
	ctx := t.Context()
	s := NewDirStore(t.TempDir())
	key := "control/edges/dead.json"
	tag, err := s.Put(ctx, key, []byte("old"), "")
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Put(ctx, ChangeIndexKey, []byte(`{"schema":99}`), "")
	if err != nil {
		t.Fatal(err)
	}
	if err = DeleteIfMatchIndexed(ctx, s, key, tag); !errors.Is(err, ErrChangeIndexSchema) {
		t.Fatal(err)
	}
	if _, _, err = s.Get(ctx, key); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestDepartureRequestBudgetIndexConflicts(t *testing.T) {
	for _, conflicts := range []int{0, 1, 2, 3, 4} {
		t.Run(fmt.Sprint(conflicts), func(t *testing.T) {
			var mu sync.Mutex
			gets, puts, deletes := 0, 0, 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch {
				case r.Method == http.MethodDelete && r.URL.Path == "/bucket/control/edges/dead.json":
					deletes++
					if r.Header.Get("If-Match") != "exact" {
						t.Error("retained ETag missing")
					}
					w.WriteHeader(204)
				case r.Method == http.MethodGet && r.URL.Path == "/bucket/"+ChangeIndexKey:
					gets++
					w.Header().Set("ETag", `"index"`)
					fmt.Fprint(w, `{"schema":1,"entries":{"control/edges":1}}`)
				case r.Method == http.MethodPut && r.URL.Path == "/bucket/"+ChangeIndexKey:
					puts++
					if puts <= conflicts {
						w.Header().Set("Content-Type", "application/xml")
						w.WriteHeader(412)
						fmt.Fprint(w, `<Error><Code>PreconditionFailed</Code></Error>`)
					} else {
						w.Header().Set("ETag", `"next"`)
						w.WriteHeader(200)
					}
				default:
					t.Error("unexpected request", r.Method, r.URL.Path)
					w.WriteHeader(500)
				}
			}))
			defer srv.Close()
			s := &S3Store{Bucket: "bucket", Client: awss3.New(awss3.Options{Region: "eu-west-1", Credentials: credentials.NewStaticCredentialsProvider("fixture", "fixture", ""), BaseEndpoint: aws.String(srv.URL), UsePathStyle: true, RetryMaxAttempts: 1})}
			err := DeleteIfMatchIndexed(t.Context(), s, "control/edges/dead.json", "exact")
			if (conflicts == 4) != errors.Is(err, ErrCASConflict) {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			want := min(conflicts+1, 4)
			if gets != want || puts != want || deletes != 1 {
				t.Fatalf("GET=%d PUT=%d DELETE=%d want=%d/%d/1", gets, puts, deletes, want, want)
			}
		})
	}
}
