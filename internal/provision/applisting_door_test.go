package provision

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// doorShaped answers the way the fleet door does (internal/edge storedoor.go,
// aclListScope): ListDirs("apps/") is the app directories of the store's one
// account, and anything under apps/<acct>/ is listed as the bucket would. It
// says so (release.AccountListDirs), and records every listing asked of it.
// dirsAnswer, when set, replaces the door's answer to ListDirs("apps/").
type doorShaped struct {
	release.Store
	acct string

	mu    sync.Mutex
	lists []string
	dirs  []string

	failDirs, failList string
	dirsAnswer         []string
}

func (s *doorShaped) AccountScopedListDirs() bool { return true }

func (s *doorShaped) List(ctx context.Context, prefix string) ([]string, error) {
	s.mu.Lock()
	s.lists = append(s.lists, prefix)
	s.mu.Unlock()
	if prefix == s.failList {
		return nil, errors.New("list refused")
	}
	if prefix == "apps/" {
		prefix = "apps/" + s.acct + "/"
	}
	return s.Store.List(ctx, prefix)
}

func (s *doorShaped) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	s.mu.Lock()
	s.dirs = append(s.dirs, prefix)
	s.mu.Unlock()
	if prefix == s.failDirs {
		return nil, errors.New("listdirs refused")
	}
	if prefix == "apps/" {
		if s.dirsAnswer != nil {
			return s.dirsAnswer, nil
		}
		prefix = "apps/" + s.acct + "/"
	}
	return s.Store.ListDirs(ctx, prefix)
}

func (s *doorShaped) listedAllOfApps() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.lists {
		if p == "apps/" {
			return true
		}
	}
	return false
}

// The door's account, listed whole: what the old flat listing found.
func doorFlatListing(t *testing.T, s release.Store, acct string) []string {
	t.Helper()
	all, err := s.List(context.Background(), "apps/"+acct+"/")
	if err != nil {
		t.Fatal(err)
	}
	return all
}

// On the fleet door the walk is per app: it finds exactly the records the
// flat listing of the account found, for both record kinds, and lists only
// apps/<acct>/<app>/<sub> prefixes, never the account's logs (#1682: on Tito's
// fleet 98% of the account's 315,087 keys were logs, and listing them took
// ~25 s per walk).
func TestAppSubtreeWalksTheFleetDoorPerApp(t *testing.T) {
	inner := seedAppListingBucket(t)
	known := map[string]bool{"bab": true}
	all := doorFlatListing(t, inner, "bab")
	for _, c := range []struct {
		sub   string
		parse func(string) bool
	}{
		{"instances/", func(k string) bool { _, _, _, ok := ParseRecordKey(k, known); return ok }},
		{"sidecars/", func(k string) bool { _, _, _, ok := ParseSidecarKey(k, known); return ok }},
	} {
		s := &doorShaped{Store: inner, acct: "bab"}
		got, partial, err := listAppSubtree(context.Background(), s, known, c.sub)
		if err != nil || partial {
			t.Fatalf("%s: partial=%v err=%v", c.sub, partial, err)
		}
		if g, w := parsedRecords(got, c.parse), parsedRecords(all, c.parse); !reflect.DeepEqual(g, w) {
			t.Fatalf("%s: the walk found %v, the flat listing %v", c.sub, g, w)
		}
		if len(s.lists) == 0 {
			t.Fatalf("%s: listed nothing", c.sub)
		}
		for _, p := range s.lists {
			if !strings.HasPrefix(p, "apps/bab/") || !strings.HasSuffix(p, "/"+c.sub) {
				t.Fatalf("%s: listed %q; the door walk lists only apps/bab/<app>/%s", c.sub, p, c.sub)
			}
		}
	}
}

// The walk trusts the door's ListDirs("apps/") only in the shape it promises.
// An empty answer, or any directory that is not apps/<acct>/<app>/, is listed
// the old way, whole, so a door that answers differently can never make the
// records look absent (which reconcile would read as every route retired).
func TestAppSubtreeListsTheOldWayWhenTheDoorAnswersOffShape(t *testing.T) {
	known := map[string]bool{"bab": true}
	parse := func(k string) bool { _, _, _, ok := ParseRecordKey(k, known); return ok }
	want := []string{
		"apps/bab/blog/instances/c.example.com.json",
		"apps/bab/shop/instances/a.example.com.json",
		"apps/bab/shop/instances/b.example.com.json",
	}
	for _, c := range []struct {
		name   string
		answer []string
	}{
		{"empty", []string{}},
		{"account directories", []string{"apps/bab/"}},
		{"one too deep", []string{"apps/bab/shop/", "apps/bab/shop/instances/"}},
		{"outside apps/", []string{"apps/bab/shop/", "fleets/x/"}},
		{"no trailing slash", []string{"apps/bab/shop"}},
		{"empty segment", []string{"apps/bab//"}},
	} {
		s := &doorShaped{Store: seedAppListingBucket(t), acct: "bab", dirsAnswer: c.answer}
		got, partial, err := listAppSubtree(context.Background(), s, known, "instances/")
		if err != nil || partial {
			t.Fatalf("%s: partial=%v err=%v", c.name, partial, err)
		}
		if g := parsedRecords(got, parse); !reflect.DeepEqual(g, want) {
			t.Fatalf("%s: records = %v, want %v", c.name, g, want)
		}
		if !s.listedAllOfApps() {
			t.Fatalf("%s: an off-shape answer was walked, not listed whole: %v", c.name, s.lists)
		}
	}
}

// An app directory of an account the box does not know is not walked: the
// flat listing's parsers refuse its records too.
func TestAppSubtreeDoorSkipsUnknownAccounts(t *testing.T) {
	s := &doorShaped{Store: seedAppListingBucket(t), acct: "bab",
		dirsAnswer: []string{"apps/bab/shop/", "apps/bad/site/"}}
	known := map[string]bool{"bab": true}
	if _, _, err := listAppSubtree(context.Background(), s, known, "instances/"); err != nil {
		t.Fatal(err)
	}
	for _, p := range s.lists {
		if strings.HasPrefix(p, "apps/bad/") {
			t.Fatalf("listed %q under an account the box does not know", p)
		}
	}
}

// One app's listing failing through the door is partial, as on a bucket; the
// door's ListDirs("apps/") failing is an error, as the flat List failing was.
func TestAppSubtreeDoorFailures(t *testing.T) {
	known := map[string]bool{"bab": true}
	parse := func(k string) bool { _, _, _, ok := ParseRecordKey(k, known); return ok }
	s := &doorShaped{Store: seedAppListingBucket(t), acct: "bab", failList: "apps/bab/blog/instances/"}
	got, partial, err := listAppSubtree(context.Background(), s, known, "instances/")
	if err != nil {
		t.Fatalf("one failed app listing failed the walk: %v", err)
	}
	if !partial {
		t.Fatal("a failed app listing was not reported as partial")
	}
	want := []string{"apps/bab/shop/instances/a.example.com.json", "apps/bab/shop/instances/b.example.com.json"}
	if g := parsedRecords(got, parse); !reflect.DeepEqual(g, want) {
		t.Fatalf("records = %v, want %v", g, want)
	}

	s = &doorShaped{Store: seedAppListingBucket(t), acct: "bab", failDirs: "apps/"}
	if _, _, err := listAppSubtree(context.Background(), s, known, "instances/"); err == nil {
		t.Fatal("the door's ListDirs(apps/) failing came back without an error")
	}
}

// The record readers over the door: reconcile mints the same route it mints
// off a plain store, and no reader lists the whole of apps/.
func TestRecordReadersWalkTheFleetDoor(t *testing.T) {
	inner, sqid := setup(t)
	if err := CreateRecord(ctx, inner, acmeRecord(sqid)); err != nil {
		t.Fatal(err)
	}
	cfg := ReconcileConfig{Region: "ie", Pools: []string{"tito"}, DataDir: "/data"}
	plainReg := regWith(t)
	if err := Reconcile(ctx, inner, plainReg, cfg); err != nil {
		t.Fatal(err)
	}
	s := &doorShaped{Store: inner, acct: sqid}
	reg := regWith(t)
	if err := Reconcile(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	want, got := *mustGet(t, plainReg, "acme.go.tito.io"), *mustGet(t, reg, "acme.go.tito.io")
	want.CreatedAt, got.CreatedAt = 0, 0
	if got != want {
		t.Fatalf("minted over the door walk = %+v, over the full listing %+v", got, want)
	}
	recs, err := ListAllRecords(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].Host != "acme.go.tito.io" {
		t.Fatalf("ListAllRecords = %+v, want the one acme record", recs)
	}
	if err := ReconcileSidecars(ctx, s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	if s.listedAllOfApps() {
		t.Fatalf("a record reader listed the whole of apps/ through the door: %v", s.lists)
	}
}

// Through a WalkShare the door is listed per sub, like a bucket: a listing of
// instances/ is never handed back for sidecars/.
func TestWalkShareDoorIsPerSub(t *testing.T) {
	s := &doorShaped{Store: seedAppListingBucket(t), acct: "bab"}
	known := map[string]bool{"bab": true}
	w := NewWalkShare()
	w.known = map[string]bool{"bab": true}
	if _, _, err := w.subtree(ctx, s, known, "instances/"); err != nil {
		t.Fatal(err)
	}
	side, _, err := w.subtree(ctx, s, known, "sidecars/")
	if err != nil {
		t.Fatal(err)
	}
	want, _, _ := listAppSubtree(ctx, s, known, "sidecars/")
	if !reflect.DeepEqual(side, want) {
		t.Fatalf("sidecars/ through the share = %v, want its own listing %v", side, want)
	}
}

// The interface is optional and not inherited from the bucket shape.
func TestAccountListDirsIsOptIn(t *testing.T) {
	if release.HasAccountListDirs(release.NewDirStore(t.TempDir())) {
		t.Fatal("DirStore claims the door's shape")
	}
	if release.HasAccountListDirs(&bucketShaped{Store: release.NewDirStore(t.TempDir())}) {
		t.Fatal("a bucket-shaped store claims the door's shape")
	}
	if !release.HasAccountListDirs(&doorShaped{Store: release.NewDirStore(t.TempDir())}) {
		t.Fatal("the door-shaped fake does not")
	}
}
