package console

// Offline activation and invalidation (nearest-region never-reuse; Paul's
// cut on #404): HostsActivation, the core of `console hosts-used activate`
// and `invalidate`, over a console stopped for it: its database read
// directly, one box (b1, placement ie, data bucket data-ie) in its edges
// files.

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
	"github.com/carlosframework/platform/internal/version"
)

// putHostsEdges publishes one box's edges file.
func putHostsEdges(t *testing.T, st release.Store, box, placement, bucket string) {
	t.Helper()
	body := `{"v":1,"box":"` + box + `","eip":"192.0.2.1","region":"eu-west-1","placement":"` + placement + `","data_bucket":"` + bucket + `","hosts":{}}`
	key := "control/edges/" + box + ".json"
	_, etag, _ := st.Get(context.Background(), key)
	if _, err := st.Put(context.Background(), key, []byte(body), etag); err != nil {
		t.Fatal(err)
	}
}

func invFx(t *testing.T) lifetimesFx {
	t.Helper()
	l := newLifetimesFx(t)
	putHostsEdges(t, l.fx.rel, "b1", "ie", "data-ie")
	return l
}

// testFloor is the build the activation tests complete the history as.
var testFloor = provision.HostsFloor{Version: "v0.0.0-test", Commit: "0123456789abcdef0123456789abcdef01234567"}

func activation(l lifetimesFx) HostsActivation {
	return HostsActivation{DB: l.fx.st, Releases: l.fx.rel, Registry: l.fx.srv.cfg.Registry, Floor: testFloor}
}

func rosterOf(t *testing.T, l lifetimesFx) HostsRoster {
	t.Helper()
	r, err := activation(l).Roster(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// clean is a good listing of b1 and data-ie with these entries.
func clean(box, bucket []string) []provision.TargetListing {
	return []provision.TargetListing{
		{Target: "b1", Kind: "box", OK: true, Entries: box},
		{Target: "data-ie", Kind: "bucket", Prefix: "instances", OK: true, Entries: bucket},
	}
}

func activate(t *testing.T, l lifetimesFx, listings []provision.TargetListing, closeFleets ...string) (int, error) {
	t.Helper()
	return activation(l).Activate(context.Background(), rosterOf(t, l), listings, closeFleets)
}

func mustActivate(t *testing.T, l lifetimesFx, listings []provision.TargetListing, closeFleets ...string) int {
	t.Helper()
	n, err := activate(t, l, listings, closeFleets...)
	if err != nil {
		t.Fatalf("activate: %v", err)
	}
	// The console starts again: the mode is read and checked.
	l.fx.srv.hosts.reset()
	l.fx.srv.LoadHostsMode(context.Background())
	return n
}

func marked(t *testing.T, st release.Store, host string) bool {
	t.Helper()
	used, err := provision.HostIsUsed(context.Background(), st, host)
	if err != nil {
		t.Fatal(err)
	}
	return used
}

func refusedWith(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || err.Error() != want {
		t.Fatalf("activate = %v, want %q", err, want)
	}
}

func TestActivateHistoricalOnlyNameAllowed(t *testing.T) {
	l := invFx(t)
	if n := mustActivate(t, l, clean([]string{"registry.db"}, nil)); n != 0 {
		t.Fatalf("marks = %d, want none", n)
	}
	if code, body := createAs(t, l, `{"host":"fresh.shop.example.com"}`); code != http.StatusCreated {
		t.Fatalf("a name with no data anywhere = %d %s, want 201", code, body)
	}
	st, _, err := provision.ReadHostsState(context.Background(), l.fx.rel)
	if err != nil || st.Mode != provision.HostsModeActive || !contains(st.Examined, "region:ie") {
		t.Fatalf("state = %+v %v, want active with region:ie examined", st, err)
	}
	if f, _, err := provision.ReadHostsFloor(context.Background(), l.fx.rel); err != nil || f == nil || *f != testFloor {
		t.Fatalf("floor = %+v %v, want %+v", f, err, testFloor)
	}
	if _, err := activate(t, l, clean(nil, nil)); err == nil || err.Error() != msgHostsAlreadyComplete {
		t.Fatalf("activate again = %v, want C1", err)
	}
}

func TestActivateLocalOnlyLeftoverRefused(t *testing.T) {
	l := invFx(t)
	mustActivate(t, l, clean([]string{"local.shop.example.com.db", "instances/nested.shop.example.com/nested.shop.example.com.db"}, nil))
	for _, host := range []string{"local.shop.example.com", "nested.shop.example.com"} {
		if code, body := createAs(t, l, `{"host":"`+host+`"}`); code != http.StatusConflict || ltErr(body) != msgHostUsed(host) {
			t.Fatalf("create of %s with box data = %d %s, want 409 S1", host, code, body)
		}
	}
}

// TestActivateMarksAnAuxiliaryLeftover (Astra branch r1, P1 5): with the
// record and primary database gone, a leftover shop.example.com.backup.db
// still marks shop.example.com, so it is never created again.
func TestActivateMarksAnAuxiliaryLeftover(t *testing.T) {
	l := invFx(t)
	mustActivate(t, l, clean([]string{"left.shop.example.com.backup.db"}, nil))
	if code, body := createAs(t, l, `{"host":"left.shop.example.com"}`); code != http.StatusConflict || ltErr(body) != msgHostUsed("left.shop.example.com") {
		t.Fatalf("create of left.shop.example.com with its backup left = %d %s, want 409 S1", code, body)
	}
}

func TestActivateMarksOrphanSeedSnapshot(t *testing.T) {
	l := invFx(t)
	mustActivate(t, l, clean(nil, []string{"seeds/orphan.shop.example.com/sd_1/snapshot.db", "instances/bucket.shop.example.com/0000/x.ltx", "moves/@lanes/uk/x"}))
	for _, host := range []string{"orphan.shop.example.com", "bucket.shop.example.com"} {
		if !marked(t, l.fx.rel, host) {
			t.Fatalf("%s is not marked", host)
		}
	}
}

// TestActivateMarksRawRecordKeys: source 1 reads raw record keys, whatever
// their app, account or body; only a body that decodes to an exempt kind is
// skipped.
func TestActivateMarksRawRecordKeys(t *testing.T) {
	l := invFx(t)
	ctx := context.Background()
	put := func(key, body string) {
		t.Helper()
		if _, err := l.fx.rel.Put(ctx, key, []byte(body), ""); err != nil {
			t.Fatal(err)
		}
	}
	rec := func(acct, app, host, kind string) string {
		b, _ := json.Marshal(provision.Record{Schema: 1, Host: host, App: app, Account: acct, Channel: "stable", Kind: kind, CreatedAt: time.Now().UTC()})
		return string(b)
	}
	put(provision.RecordKey("bab", "trashed", "t.example.com"), rec("bab", "trashed", "t.example.com", ""))
	put(provision.RecordKey("zzz", "gone", "o.example.com"), rec("zzz", "gone", "o.example.com", ""))
	put(provision.RecordKey("bab", ltApp, "m.shop.example.com"), "{not json")
	put(provision.RecordKey("bab", ltApp, "s.shop.example.com"), rec("bab", ltApp, "s.shop.example.com", "static"))
	put(provision.RecordKey("bab", ltApp, "v.shop.example.com"), rec("bab", ltApp, "v.shop.example.com", "service"))
	sc, _ := json.Marshal(provision.SidecarRecord{Schema: 1, Name: "bot", Host: "bot.shop.bab.sidecar.internal", App: ltApp, Account: "bab", Channel: "stable", CreatedAt: time.Now().UTC()})
	put(provision.SidecarRecordKey("bab", ltApp, "bot"), string(sc))
	mustActivate(t, l, clean(nil, nil))
	for host, want := range map[string]bool{
		"t.example.com": true, "o.example.com": true, "m.shop.example.com": true, "bot.shop.bab.sidecar.internal": true,
		"s.shop.example.com": false, "v.shop.example.com": false,
	} {
		if got := marked(t, l.fx.rel, host); got != want {
			t.Errorf("%s marked = %v, want %v", host, got, want)
		}
	}
}

func TestActivateRefusals(t *testing.T) {
	for name, c := range map[string]struct {
		prep     func(t *testing.T, l lifetimesFx)
		listings func() []provision.TargetListing
		want     string
	}{
		"undecodable sidecar": {
			prep: func(t *testing.T, l lifetimesFx) {
				l.fx.rel.Put(context.Background(), provision.SidecarRecordKey("bab", ltApp, "bot"), []byte("{not json"), "")
			},
			listings: func() []provision.TargetListing { return clean(nil, nil) },
			want:     "The listing of records has entries with no hostname, such as apps/bab/shop/sidecars/bot.json.",
		},
		"missing listing": {
			listings: func() []provision.TargetListing { return clean(nil, nil)[:1] },
			want:     "No listing has been imported for bucket:data-ie.",
		},
		"failed listing": {
			listings: func() []provision.TargetListing {
				ls := clean(nil, nil)
				ls[0].OK, ls[0].Error = false, "ssm: timed out"
				return ls
			},
			want: "The listing of box:b1 failed. Scan it again and import it.",
		},
		"unmapped nested": {
			listings: func() []provision.TargetListing { return clean([]string{".offline-moves/Bad.Host/x"}, nil) },
			want:     "The listing of box:b1 has entries with no hostname, such as .offline-moves/Bad.Host.",
		},
		"unmapped flat": {
			listings: func() []provision.TargetListing { return clean([]string{"Shop.example.com.db"}, nil) },
			want:     "The listing of box:b1 has entries with no hostname, such as Shop.example.com.db.",
		},
		"off the roster": {
			listings: func() []provision.TargetListing {
				return append(clean(nil, nil), provision.TargetListing{Target: "b9", Kind: "box", OK: true})
			},
			want: msgHostsNotOnRoster("box:b9"),
		},
	} {
		t.Run(name, func(t *testing.T) {
			l := invFx(t)
			if c.prep != nil {
				c.prep(t, l)
			}
			_, err := activate(t, l, c.listings())
			refusedWith(t, err, c.want)
			if st, _, _ := provision.ReadHostsState(context.Background(), l.fx.rel); st.Mode != provision.HostsModeIncomplete {
				t.Fatalf("a refused activation left mode %s", st.Mode)
			}
		})
	}
}

func TestActivateRefusesClaimsOrPhase1(t *testing.T) {
	l := invFx(t)
	a := activation(l)
	a.MovesEnabled = true
	_, err := a.Activate(context.Background(), rosterOf(t, l), clean(nil, nil), nil)
	refusedWith(t, err, msgHostsClaimsOn)
	a.MovesEnabled, a.HostClaim = false, true
	_, err = a.Activate(context.Background(), rosterOf(t, l), clean(nil, nil), nil)
	refusedWith(t, err, msgHostsClaimsOn)
}

// TestActivateRefusesRosterChange: a roster that changed since the scan,
// including a box moved to another bucket with the set of target names
// unchanged (Astra Task 6 r2), refuses.
func TestActivateRefusesRosterChange(t *testing.T) {
	t.Run("a new box", func(t *testing.T) {
		l := invFx(t)
		scanned := rosterOf(t, l)
		putHostsEdges(t, l.fx.rel, "b2", "uk", "data-uk")
		_, err := activation(l).Activate(context.Background(), scanned, clean(nil, nil), nil)
		refusedWith(t, err, msgHostsRosterChanged)
	})
	t.Run("consumers remapped", func(t *testing.T) {
		l := invFx(t)
		putHostsEdges(t, l.fx.rel, "b2", "uk", "data-ie")
		reg := openTestReg(t, l.fx)
		if _, err := reg.CreateFleet(registry.Fleet{Name: "fx", Account: "bab", Bucket: "data-b"}); err != nil {
			t.Fatal(err)
		}
		scanned := rosterOf(t, l)
		putHostsEdges(t, l.fx.rel, "b2", "uk", "data-b") // same names, uk now uses fx's bucket
		_, err := activation(l).Activate(context.Background(), scanned, nil, []string{"fx"})
		refusedWith(t, err, msgHostsRosterChanged)
	})
}

// TestActivateRefusesPendingWork: a pending lifetime row in the console's
// database, or a record whose move or seed has not ended, refuses until it
// has settled.
func TestActivateRefusesPendingWork(t *testing.T) {
	t.Run("allocation", func(t *testing.T) {
		lt := newLtOn(t)
		putHostsEdges(t, lt.fx.rel, "b1", "ie", "data-ie")
		lt.pendingCreate(t, "pending.shop.example.com", "record")
		_, err := activate(t, lt.lifetimesFx, clean(nil, nil))
		refusedWith(t, err, msgHostsStillSettling(1))
		recoverOn(t, lt.fx.srv)
		mustActivate(t, lt.lifetimesFx, clean(nil, nil))
	})
	for name, rec := range map[string]provision.Record{
		"move": {Move: &provision.MoveState{ID: "mv_abcdefghijklmnopqrstuvwxyz", To: "uk", State: "requested", RequestedAt: time.Now().UTC()}},
		"seed": {Seed: &provision.SeedSource{ID: "sd_abcdefghijklmnopqrstuvwxyz", Kind: seeds.KindImport, State: seeds.StateAwaitingUpload}},
	} {
		t.Run(name, func(t *testing.T) {
			l := invFx(t)
			rec.Schema, rec.Host, rec.Slug, rec.App, rec.Account, rec.Channel, rec.CreatedAt = 1, "w.shop.example.com", "w", ltApp, "bab", "stable", time.Now().UTC()
			if err := provision.CreateRecord(context.Background(), l.fx.rel, rec); err != nil {
				t.Fatal(err)
			}
			_, err := activate(t, l, clean(nil, nil))
			refusedWith(t, err, msgHostsWorkUnfinished(1))
		})
	}
}

// TestActivateClosesAFleet: a closed fleet's own targets need no listing; a
// bucket a region also uses still does, and the fleet takes no instance.
func TestActivateClosesAFleet(t *testing.T) {
	l := invFx(t)
	reg := openTestReg(t, l.fx)
	if _, err := reg.CreateFleet(registry.Fleet{Name: "fx", Account: "bab", Bucket: "data-ie"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.AddFleetBox(registry.FleetBox{Fleet: "fx", Label: "bx1", TokenHash: strings.Repeat("a", 64)}); err != nil {
		t.Fatal(err)
	}
	_, err := activate(t, l, clean(nil, nil)[:1], "fx")
	refusedWith(t, err, "No listing has been imported for bucket:data-ie.")
	_, err = activate(t, l, clean(nil, nil), "ie")
	refusedWith(t, err, msgHostsNotAFleet("ie"))
	mustActivate(t, l, clean(nil, nil), "fx")
	st, _, err := provision.ReadHostsState(context.Background(), l.fx.rel)
	if err != nil || !contains(st.Closed, "fleet:fx") || contains(st.Examined, "fleet:fx") {
		t.Fatalf("state = %+v %v, want fx closed and not examined", st, err)
	}
	if ref := l.fx.srv.hostsTargetRefusal(context.Background(), "fleet/fx"); ref == nil || ref.Msg != msgHostsTargetUnexamined("fleet fx") {
		t.Fatalf("a create on the closed fleet = %+v, want S4", ref)
	}
}

// TestReactivateFromInvalidated: an invalidated history becomes active
// again only through a fresh activation.
func TestReactivateFromInvalidated(t *testing.T) {
	l := invFx(t)
	mustActivate(t, l, clean(nil, nil))
	if err := activation(l).Invalidate(context.Background()); err != nil {
		t.Fatal(err)
	}
	l.fx.srv.hosts.reset()
	l.fx.srv.LoadHostsMode(context.Background())
	if code, out := createAs(t, l, `{"host":"x.shop.example.com"}`); code != http.StatusServiceUnavailable || ltErr(out) != msgHostsInvalidated {
		t.Fatalf("create once invalidated = %d %s, want 503 S5", code, out)
	}
	mustActivate(t, l, clean(nil, nil))
	if code, out := createAs(t, l, `{"host":"y.shop.example.com"}`); code != http.StatusCreated {
		t.Fatalf("create once active again = %d %s", code, out)
	}
}

func TestInvalidateOffline(t *testing.T) {
	l := invFx(t)
	if err := activation(l).Invalidate(context.Background()); err == nil || err.Error() != msgHostsNotActive {
		t.Fatalf("invalidate when incomplete = %v, want C12", err)
	}
	mustActivate(t, l, clean(nil, nil))
	if err := activation(l).Invalidate(context.Background()); err != nil {
		t.Fatal(err)
	}
	st, _, err := provision.ReadHostsState(context.Background(), l.fx.rel)
	if err != nil || st.Mode != provision.HostsModeInvalidated || st.Reason != msgHostsPageOperator {
		t.Fatalf("state = %+v %v, want invalidated with D4", st, err)
	}
}

// TestActivateRefusesABuildThatNamesNoCommit (#442): the floor must name
// the commit this console was built from, because roll-console.sh checks
// commits only and refuses a floor that names just a release. A build that
// does not name a full commit is refused before anything is written: no
// mark, no floor, and the mode stays as it was.
func TestActivateRefusesABuildThatNamesNoCommit(t *testing.T) {
	for _, commit := range []string{"", "0123abc", "HEAD", "0123456789ABCDEF0123456789ABCDEF01234567", "v0.28.28"} {
		t.Run("commit "+commit, func(t *testing.T) {
			l := invFx(t)
			a := activation(l)
			a.Floor = provision.HostsFloor{Version: "v0.28.28", Commit: commit}
			_, err := a.Activate(context.Background(), rosterOf(t, l), clean([]string{"kept.shop.example.com.db"}, nil), nil)
			refusedWith(t, err, msgHostsFloorNoCommit)
			if marked(t, l.fx.rel, "kept.shop.example.com") {
				t.Fatal("the refused activation marked a hostname")
			}
			if f, _, err := provision.ReadHostsFloor(context.Background(), l.fx.rel); err != nil || f != nil {
				t.Fatalf("floor = %+v %v, want none", f, err)
			}
			if st, _, err := provision.ReadHostsState(context.Background(), l.fx.rel); err != nil || st.Mode == provision.HostsModeActive {
				t.Fatalf("state = %+v %v, want not active", st, err)
			}
		})
	}
}

// TestFloorNowNamesTheStampedCommit (#442): the floor this build writes
// carries the commit the release recipe stamps with -ldflags, which is all
// a -buildvcs=false build has.
func TestFloorNowNamesTheStampedCommit(t *testing.T) {
	old := version.Commit
	t.Cleanup(func() { version.Commit = old })
	version.Commit = "89abcdef0123456789abcdef0123456789abcdef"
	if f := HostsFloorNow(); f.Version != version.Build || f.Commit != version.Commit {
		t.Fatalf("HostsFloorNow = %+v, want version %q commit %q", f, version.Build, version.Commit)
	}
}

func createAs(t *testing.T, l lifetimesFx, body string) (int, string) {
	t.Helper()
	code, _, out := rawReq(t, http.MethodPost, instancesURL(l.fx, "bab", ltApp), l.member, body)
	return code, out
}
