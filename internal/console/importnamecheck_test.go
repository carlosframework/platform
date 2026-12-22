package console

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// listings notes every listing its store is asked for, as "List <prefix>"
// or "ListDirs <prefix>", and fails the one named in fail.
type listings struct {
	release.Store
	fail string

	mu    sync.Mutex
	asked []string
}

func (s *listings) note(call string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked = append(s.asked, call)
	if call == s.fail {
		return errors.New("injected listing failure")
	}
	return nil
}

func (s *listings) List(ctx context.Context, prefix string) ([]string, error) {
	if err := s.note("List " + prefix); err != nil {
		return nil, err
	}
	return s.Store.List(ctx, prefix)
}

func (s *listings) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	if err := s.note("ListDirs " + prefix); err != nil {
		return nil, err
	}
	return s.Store.ListDirs(ctx, prefix)
}

// bucketListings promises the deployment bucket's ListDirs shape.
type bucketListings struct{ listings }

func (s *bucketListings) BucketShapedListDirs() bool { return true }

// otherShapeListings promises no shape, and answers ListDirs with nothing: a
// name check that walked it as a bucket would find no records.
type otherShapeListings struct{ listings }

func (s *otherShapeListings) ListDirs(context.Context, string) ([]string, error) { return nil, nil }

// releasableImport is an active console whose history already holds
// importHost, so only an operator's release can import it.
func releasableImport(t *testing.T) fromFixture {
	t.Helper()
	f := activeImport(t)
	f.fx.srv.cfg.SystemOperators = []string{"alice@keymail.dev"}
	recordLegacyName(t, f, provision.HostUse{Kind: "inventory", Source: "box:one"})
	return f
}

// A release import lists nothing of another app but the records that could
// hold the name, and never apps/ whole: on a busy deployment that is
// hundreds of thousands of log chunks (#2084).
func TestImportNameCheckSkipsOtherAppData(t *testing.T) {
	f := releasableImport(t)
	for _, k := range []string{"apps/other/shop/logs/box/2026-12-22-05/a-1.jsonl.gz", "apps/other/shop/releases/v1/binary"} {
		if _, err := f.fx.rel.Put(t.Context(), k, []byte("x"), ""); err != nil {
			t.Fatal(err)
		}
	}
	store := &bucketListings{listings{Store: f.fx.rel}}
	f.fx.srv.cfg.Releases = store
	code, out := f.create(t, releaseBody())
	f.requireBegun(t, code, out, importHost)
	var got []string
	for _, call := range store.asked {
		if call == "List apps/" || strings.Contains(call, " apps/other/") {
			got = append(got, call)
		}
	}
	slices.Sort(got)
	want := []string{"List apps/other/shop/instances/" + importHost + ".json", "List apps/other/shop/sidecars/", "ListDirs apps/other/"}
	if !slices.Equal(got, want) {
		t.Fatalf("listed %v, want %v", got, want)
	}
}

// A check whose time is up refuses, even on a store that answers anyway.
func TestImportNameCheckRefusesOnceCancelled(t *testing.T) {
	f := releasableImport(t)
	rec := provision.Record{Host: importHost, Account: "bab", App: fromApp}
	if check, err := f.fx.srv.importNameBlock(t.Context(), rec); check != "" || err != nil {
		t.Fatalf("free name: %q %v", check, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if check, err := f.fx.srv.importNameBlock(ctx, rec); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled check: %q %v", check, err)
	}
}

// Every record that could hold the name refuses the release, whoever owns
// it, on a bucket-shaped store and on one that is listed whole. "other" has
// no account: a record nobody owns still counts. Records that only look
// like the name do not.
func TestImportNameCheckFindsEveryRecord(t *testing.T) {
	const instances, sidecars = "apps/other/shop/instances/", "apps/other/shop/sidecars/"
	for _, shape := range []string{"bucket", "whole"} {
		t.Run(shape, func(t *testing.T) {
			f := releasableImport(t)
			f.fx.srv.cfg.Releases = &otherShapeListings{listings{Store: f.fx.rel}}
			if shape == "bucket" {
				f.fx.srv.cfg.Releases = &bucketListings{listings{Store: f.fx.rel}}
			}
			put := func(key, body string) {
				t.Helper()
				if _, err := f.fx.rel.Put(t.Context(), key, []byte(body), ""); err != nil {
					t.Fatal(err)
				}
			}
			for _, c := range []struct {
				name, key, body string
				want            int
			}{
				{"instance", instances + importHost + ".json", "not json", http.StatusConflict},
				{"sidecar", sidecars + "worker.json", `{"Host":"` + importHost + `"}`, http.StatusConflict},
				{"sidecar with no host", sidecars + "worker.json", `{}`, http.StatusConflict},
				{"unreadable sidecar", sidecars + "worker.json", "not json", http.StatusServiceUnavailable},
			} {
				put(c.key, c.body)
				if code, out := f.create(t, releaseBody()); code != c.want {
					t.Fatalf("%s: got %d %v, want %d", c.name, code, out, c.want)
				}
				if u := importMark(t, f); u.Import != nil {
					t.Fatalf("%s: history changed: %+v", c.name, u.Import)
				}
				if err := f.fx.rel.Delete(t.Context(), c.key); err != nil {
					t.Fatal(err)
				}
			}
			put(sidecars+"worker.json", `{"Host":"else.example.com"}`)
			put(instances+"x"+importHost+".json", "{}")
			put(instances+importHost+".json.d/x.json", "{}")
			code, out := f.create(t, releaseBody())
			f.requireBegun(t, code, out, importHost)
		})
	}
}

// One listing that fails leaves the name unchecked: a short list never
// reads as a free name, and the history is untouched.
func TestImportNameCheckRefusesAShortList(t *testing.T) {
	f := releasableImport(t)
	if _, err := f.fx.rel.Put(t.Context(), "apps/other/shop/app.json", []byte("{}"), ""); err != nil {
		t.Fatal(err)
	}
	for _, fail := range []string{"ListDirs apps/", "ListDirs apps/other/", "List apps/other/shop/instances/" + importHost + ".json", "List apps/other/shop/sidecars/"} {
		f.fx.srv.cfg.Releases = &bucketListings{listings{Store: f.fx.rel, fail: fail}}
		if code, out := f.create(t, releaseBody()); code != http.StatusServiceUnavailable {
			t.Fatalf("%s: got %d %v", fail, code, out)
		}
		if u := importMark(t, f); u.Import != nil {
			t.Fatalf("%s: history changed: %+v", fail, u.Import)
		}
		f.requireRecordGone(t, importHost)
	}
	f.fx.srv.cfg.Releases = &bucketListings{listings{Store: f.fx.rel}}
	code, out := f.create(t, releaseBody())
	f.requireBegun(t, code, out, importHost)
}
