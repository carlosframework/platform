package provision

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// kindMarkerStore is a DirStore that counts the reads of apps' kind
// markers and can fail them.
type kindMarkerStore struct {
	*release.DirStore
	mu   sync.Mutex
	gets int
	err  error
}

func (s *kindMarkerStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if strings.HasSuffix(key, "/kind.json") {
		s.mu.Lock()
		s.gets++
		err := s.err
		s.mu.Unlock()
		if err != nil {
			return nil, "", err
		}
	}
	return s.DirStore.Get(ctx, key)
}

func (s *kindMarkerStore) markerGets() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := s.gets
	s.gets = 0
	return n
}

func putKindMarker(t *testing.T, s release.Store, sqid, kind string) {
	t.Helper()
	body, err := json.Marshal(release.AppKindMarker{Schema: 1, Account: sqid, App: "shop", Kind: kind, Version: "v1", CreatedAt: time.Now().UTC()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, release.AppKindMarkerKey(sqid, "shop"), body, ""); err != nil {
		t.Fatal(err)
	}
}

// strippedRecord is a record of shop with no runtime: what an older
// console writes for a rootfs app, or leaves after a typed rewrite.
func strippedRecord(sqid, host string) Record {
	return Record{Schema: 1, Host: host, Slug: strings.SplitN(host, ".", 2)[0], App: "shop",
		Account: sqid, Region: "ie", Channel: "stable", CreatedAt: time.Now()}
}

// [Whole-branch review P1-2] The box's backstop: a record with no runtime
// for an app whose kind marker says rootfs is never minted as a binary row.
// It is left unmaterialized and logged, pass after pass, while the app's
// static and upstream-backed records mint as before. A binary app's
// record, or one of an app with no marker, mints as before. The marker is
// read once per app per pass and only for a record with no row yet; a
// read that fails defers the mint.
func TestReconcileRefusesABinaryRowForARootfsApp(t *testing.T) {
	const a, b, c = "bab.shop.example.com", "cab.shop.example.com", "dab.shop.example.com"
	t.Run("rootfs app", func(t *testing.T) {
		d, sqid := rootfsSetup(t)
		s := &kindMarkerStore{DirStore: d}
		putKindMarker(t, s, sqid, release.KindRootfs)
		static := strippedRecord(sqid, "static.shop.example.com")
		static.Kind = "static"
		upstream := strippedRecord(sqid, "api.shop.example.com")
		upstream.Addrs = []string{"127.0.0.1:9000"}
		for _, rec := range []Record{strippedRecord(sqid, a), strippedRecord(sqid, b), rootfsRecord(sqid, c, false), static, upstream} {
			if err := CreateRecord(ctx, s, rec); err != nil {
				t.Fatal(err)
			}
		}
		reg := regWith(t)
		for pass := 1; pass <= 2; pass++ {
			logged := captureLog(t)
			reconcileOnce(t, s, reg, rootfsCfg(nil))
			for _, host := range []string{a, b} {
				if got, err := reg.Get(host); err != nil || got != nil {
					t.Fatalf("pass %d: %s minted %+v, %v; want no row", pass, host, got, err)
				}
				line := "provision: " + host + `: not minting a binary row: app "shop" (acct "` + sqid + `") is a rootfs app and this record carries no runtime`
				if !strings.Contains(logged.String(), line) {
					t.Fatalf("pass %d: no refusal line for %s:\n%s", pass, host, logged)
				}
			}
			if got := mustGet(t, reg, c); got.Runtime != registry.RuntimeRootfsV1 {
				t.Fatalf("pass %d: the rootfs record's row = %+v", pass, got)
			}
			// A static or upstream-backed record of a rootfs app starts no
			// process and carries no runtime by design: minted as before.
			for _, host := range []string{static.Host, upstream.Host} {
				if got := mustGet(t, reg, host); got.Runtime != "" {
					t.Fatalf("pass %d: %s minted %+v, want a plain row", pass, host, got)
				}
			}
			if n := s.markerGets(); n != 1 {
				t.Fatalf("pass %d: %d marker reads, want 1 (once per app per pass)", pass, n)
			}
		}
	})
	for _, kind := range []string{"binary", ""} {
		t.Run("app kind "+kind, func(t *testing.T) {
			d, sqid := rootfsSetup(t)
			s := &kindMarkerStore{DirStore: d}
			if kind != "" {
				putKindMarker(t, s, sqid, kind)
			}
			if err := CreateRecord(ctx, s, strippedRecord(sqid, a)); err != nil {
				t.Fatal(err)
			}
			reg := regWith(t)
			reconcileOnce(t, s, reg, rootfsCfg(nil))
			if got := mustGet(t, reg, a); got.Runtime != "" {
				t.Fatalf("minted %+v, want a binary row", got)
			}
			if n := s.markerGets(); n != 1 {
				t.Fatalf("%d marker reads at mint, want 1", n)
			}
			// The row exists: no later pass reads the marker.
			reconcileOnce(t, s, reg, rootfsCfg(nil))
			if n := s.markerGets(); n != 0 {
				t.Fatalf("%d marker reads with the row minted, want 0", n)
			}
		})
	}
	t.Run("unreadable marker", func(t *testing.T) {
		d, sqid := rootfsSetup(t)
		s := &kindMarkerStore{DirStore: d, err: errors.New("SlowDown: please reduce your request rate")}
		if err := CreateRecord(ctx, s, strippedRecord(sqid, a)); err != nil {
			t.Fatal(err)
		}
		reg := regWith(t)
		logged := captureLog(t)
		reconcileOnce(t, s, reg, rootfsCfg(nil))
		if got, err := reg.Get(a); err != nil || got != nil {
			t.Fatalf("minted %+v, %v with the marker unreadable; want the mint deferred", got, err)
		}
		if !strings.Contains(logged.String(), "provision: "+a+": not minted this pass: the app's kind could not be read") {
			t.Fatalf("no deferral line:\n%s", logged)
		}
		s.mu.Lock()
		s.err = nil
		s.mu.Unlock()
		reconcileOnce(t, s, reg, rootfsCfg(nil))
		if got := mustGet(t, reg, a); got.Runtime != "" {
			t.Fatalf("after the read recovered: %+v, want a binary row", got)
		}
	})
}
