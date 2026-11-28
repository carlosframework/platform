package provision

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/release/requestwitness"
)

// bucketShapedDirStore is a DirStore that says its ListDirs answers in the
// bucket's shape, as the S3 store does, so the record view's walk lists per
// account and per app as it does in production. Embedding the concrete store
// keeps every optional interface DirStore implements (the walk's ETagLister
// and ConditionalGetter among them). Its witness reads the store's request
// counts and the ListDirs prefixes (requestwitness).
type bucketShapedDirStore struct {
	*release.DirStore
	wit *requestwitness.Witness
}

// newBucketShapedDirStore counts d's requests and wraps it.
func newBucketShapedDirStore(d *release.DirStore) *bucketShapedDirStore {
	d.Requests = &release.RequestCounter{}
	return &bucketShapedDirStore{DirStore: d, wit: requestwitness.New(d.Requests)}
}

func (s *bucketShapedDirStore) BucketShapedListDirs() bool { return true }

func (s *bucketShapedDirStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	s.wit.NoteDirs(prefix)
	return s.DirStore.ListDirs(ctx, prefix)
}

// TestRecordViewRebuildCost pins the backstop's own cost (S3 polling part 3
// spec §3.3, apart from the warm reader pins): one Rebuild of a built
// record view with nothing changed, on the witness fixture's shape (4
// accounts of 5 apps, 2 instance records per app). Unchanged records are
// not read again (their listed ETag is the one the view holds); each app's
// three objects outside its listings (its instances manifest, its sidecar
// manifest and its tombstone) are read conditionally, three GETs per app.
func TestRecordViewRebuildCost(t *testing.T) {
	ctx := context.Background()
	d := release.NewDirStore(t.TempDir())
	d.EnableChangeIndex()
	s := newBucketShapedDirStore(d)
	now := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	var accts []string
	apps := 0
	for i := range 4 {
		id := int64(i + 1)
		acct := domains.Sqid(id)
		accts = append(accts, acct)
		body, err := json.Marshal(domains.AccountManifest{ID: id, Sqid: acct, Name: "witness", CreatedAt: now})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.Put(ctx, domains.AccountManifestKey(acct), body, ""); err != nil {
			t.Fatal(err)
		}
		for j := range 5 {
			app := fmt.Sprintf("app%02d", i*5+j+1)
			apps++
			if err := PutManifest(ctx, s, acct, app, Manifest{Schema: 1, App: app, Domain: app + ".example.net"}); err != nil {
				t.Fatal(err)
			}
			for _, tld := range []string{"net", "org"} {
				host := "web." + app + ".example." + tld
				if err := CreateRecord(ctx, s, Record{Schema: 1, Host: host, Slug: "web", Account: acct, App: app,
					Channel: "stable", CreatedAt: now, Incarnation: 1}); err != nil {
					t.Fatal(err)
				}
				slot := HostIncarnation{Incarnation: 1, State: SlotLive, Account: acct, App: app}
				if _, err := WriteHostIncarnation(ctx, s, host, slot, ""); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	v := NewRecordView(s, release.NewChangeWatch(s))
	if err := v.Rebuild(ctx); err != nil {
		t.Fatal(err)
	}
	if recs, err := ListAllRecords(ctx, v.Snapshot().Store(s)); err != nil || len(recs) != 40 {
		t.Fatalf("fixture: the view holds %d records, %v; want 40", len(recs), err)
	}

	s.wit.Reset()
	if err := v.Rebuild(ctx); err != nil {
		t.Fatal(err)
	}
	s.wit.RequireBucketWalk(t, accts, 1)
	want := map[string]int{
		"GetObject control":      1,        // the change index poll
		"ListObjectsV2 accounts": 1,        // accounts/
		"GetObject accounts":     4,        // the account manifests
		"ListObjectsV2 apps":     5 + 2*20, // apps/, each account's app directories, each app's instances/ and sidecars/
		"GetObject apps":         3 * apps, // three record-view GETs per app
	}
	requestwitness.Require(t, "one backstop rebuild with nothing changed", s.wit.Counts(), want)
}
