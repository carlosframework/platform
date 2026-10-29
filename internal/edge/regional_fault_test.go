package edge

import (
	"database/sql"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// TestRegionalStarWriteFailureLeavesNoHalfClaim is ruling 7's witness
// (#447, T4+T5 R1 P1-1). A uk box serves the claim's uk target from a
// socket and holds a hand route at "*.shop.example.com" whose TCP backend
// on 127.0.0.1 counts every connection it accepts. The claim is a regional
// catch-all. Its first derivation on this box fails the star's INSERT,
// injected as a trigger on the registry's own SQLite file (no fake
// registry), then the box restarts from the same file, reads the claim as
// unreadable, reads it again with the fault still in place, and finally
// writes once the fault clears.
//
// What it pins, at every stage: the box holds the claim's apex and star
// rows both or neither, and while it holds them alice.shop.example.com
// never reaches the hand route's backend. A failed set write changes
// nothing, so while the write keeps failing the box answers exactly as it
// did before it read the claim (the hand route still answers the star
// match there: spec §10.5's class of a box that has not derived the claim,
// which ends at its first successful derivation, stage 4). Against the old
// per-row writes stage 1 leaves the apex alone and the hand route answers
// alice on a box that holds the claim's apex.
func TestRegionalStarWriteFailureLeavesNoHalfClaim(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.db")
	reg, err := registry.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	tuk := rgSocketBackend(t, shortSockDir(t), "tuk")
	if err := reg.Upsert(rgInstance(rgTuk, tuk.sock, rgApp, "uk")); err != nil {
		t.Fatal(err)
	}
	addr, accepts := rgTCPCounter(t)
	if err := reg.Upsert(registry.Route{Host: rgStar, Kind: "service", Addr: addr, Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	store := release.NewDirStore(t.TempDir())
	rgWriteClaim(t, store, rgClaim())
	unreadable := rgUnreadableStore{store, domains.ClaimKey(rgApex)}

	var e *Edge
	var srv *httptest.Server
	up := false
	boot := func() {
		t.Helper()
		var err error
		if e, err = New(reg, nil); err != nil {
			t.Fatal(err)
		}
		srv = httptest.NewServer(e)
		up = true
	}
	shutdown := func() {
		if !up {
			return
		}
		up = false
		srv.Close()
		e.probers.Stop()
		reg.Close()
	}
	t.Cleanup(func() { shutdown() })
	restart := func() {
		t.Helper()
		shutdown()
		var err error
		if reg, err = registry.Open(path); err != nil {
			t.Fatal(err)
		}
		boot()
	}
	boot()

	// The pre-read answer for alice: the hand route (a 502, its backend
	// closes every connection it accepts).
	baseline, _ := rgGet(t, srv, rgUnder)
	if accepts.Load() != 1 {
		t.Fatalf("precondition: the hand route's backend accepted %d, want 1", accepts.Load())
	}

	// check asserts the pair rule and answers for alice (and the apex) as
	// the rows say; it returns whether the box holds the claim.
	check := func(stage string) bool {
		t.Helper()
		rows := rgRows(t, reg)
		_, apex := rows[rgApex]
		_, star := rows[rgStar]
		if apex != star {
			t.Errorf("%s: the box holds apex=%v star=%v: half a claim (rows %+v)", stage, apex, star, rows)
		}
		before := accepts.Load()
		code, _ := rgGet(t, srv, rgUnder)
		reached := accepts.Load() - before
		if apex || star {
			if code != http.StatusServiceUnavailable || reached != 0 {
				t.Errorf("%s: the box holds the claim's rows and %s answered %d, the hand route's backend accepted %d, want 503 and none",
					stage, rgUnder, code, reached)
			}
			if code, body := rgGet(t, srv, rgApex); code != http.StatusOK || body != "tuk" {
				t.Errorf("%s: %s = %d %q, want 200 tuk", stage, rgApex, code, body)
			}
			return true
		}
		if code != baseline {
			t.Errorf("%s: the box holds no row and %s answered %d, want %d as before it read the claim", stage, rgUnder, code, baseline)
		}
		return false
	}
	reload := func() {
		t.Helper()
		if err := e.Reload(); err != nil {
			t.Fatal(err)
		}
	}

	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, q := range []string{
		"PRAGMA busy_timeout=5000",
		"CREATE TRIGGER inject_star BEFORE INSERT ON regional_domains WHEN NEW.host = '" + rgStar +
			"' BEGIN SELECT RAISE(FAIL, 'injected'); END",
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}

	// 1. The first derivation reads the claim and its star write fails.
	if rep := rgPass(t, store, reg, "uk"); rep.Complete {
		t.Error("1: a pass whose star write failed reported complete")
	}
	reload()
	if check("1 star write failed") {
		t.Error("1: rows landed although the star write failed")
	}

	// 2. A restart from the same registry, and a pass that cannot read the
	// claim: the same rows (none), the same answers.
	restart()
	if rep := rgPass(t, unreadable, reg, "uk"); rep.Complete {
		t.Error("2: a pass that could not read the claim reported complete")
	}
	reload()
	check("2 restarted, claim unreadable")

	// 3. The claim readable again, the fault still there.
	if rep := rgPass(t, store, reg, "uk"); rep.Complete {
		t.Error("3: a pass whose star write failed reported complete")
	}
	reload()
	check("3 claim readable, fault still there")

	// 4. The fault clears: the first successful derivation writes both
	// rows, and from here the hand route never answers alice.
	if _, err := db.Exec("DROP TRIGGER inject_star"); err != nil {
		t.Fatal(err)
	}
	if rep := rgPass(t, store, reg, "uk"); !rep.Complete {
		t.Error("4: a clean pass reported incomplete")
	}
	reload()
	if !check("4 fault cleared") {
		t.Fatal("4: a clean pass wrote no row")
	}
	held := accepts.Load()

	// 5. Restart again and lose the claim's body: the pair is kept and
	// still denies the hand route.
	restart()
	if !check("5 restarted") {
		t.Error("5: the restarted box lost the rows")
	}
	if rep := rgPass(t, unreadable, reg, "uk"); rep.Complete {
		t.Error("5: a pass that kept unread rows reported complete")
	}
	reload()
	if !check("5 restarted, claim unreadable") {
		t.Error("5: an unreadable pass dropped the kept rows")
	}
	if n := accepts.Load(); n != held {
		t.Errorf("the hand route's backend accepted %d connection(s) after the box first held the claim, want none", n-held)
	}
}
