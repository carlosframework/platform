package console

// The fleet owner record (rootfs apps Plan 4 D7, Task 5a): the console
// writes accounts/<acct>/fleets/<fleet>.json, naming the fleet row's
// account, and a fleet box refuses every rootfs start until it can read
// that record. The properties that matter: the record names exactly the
// row's account, it is never overwritten, a failed write is repaired by
// the retry the 500 asks for, and a stranger's create of a taken name
// touches no owner record at all.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// fleetOwnerSpy records every Get and Put of a fleet owner key, and fails
// the next failPuts Puts of one.
type fleetOwnerSpy struct {
	release.Store
	mu       sync.Mutex
	failPuts int
	gets     map[string]int
	puts     map[string]int
}

func isFleetOwnerKeyShape(key string) bool {
	return strings.HasPrefix(key, "accounts/") && strings.Contains(key, "/fleets/")
}

func (s *fleetOwnerSpy) Get(ctx context.Context, key string) ([]byte, string, error) {
	if isFleetOwnerKeyShape(key) {
		s.mu.Lock()
		s.gets[key]++
		s.mu.Unlock()
	}
	return s.Store.Get(ctx, key)
}

// DeleteIfMatch passes the conditional delete through, as every production
// store offers it (the image key state's delete, apiimages.go).
func (s *fleetOwnerSpy) DeleteIfMatch(ctx context.Context, key, etag string) error {
	return release.DeleteIfMatch(ctx, s.Store, key, etag)
}

func (s *fleetOwnerSpy) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if isFleetOwnerKeyShape(key) {
		s.mu.Lock()
		s.puts[key]++
		fail := s.failPuts > 0
		if fail {
			s.failPuts--
		}
		s.mu.Unlock()
		if fail {
			return "", errors.New("spy: injected put failure")
		}
	}
	return s.Store.Put(ctx, key, body, ifMatch)
}

func (s *fleetOwnerSpy) counts() (gets, puts int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, n := range s.gets {
		gets += n
	}
	for _, n := range s.puts {
		puts += n
	}
	return gets, puts
}

func (s *fleetOwnerSpy) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gets, s.puts = map[string]int{}, map[string]int{}
}

// fleetOwnerFixture is fleetFixture over a spied deployment store.
func fleetOwnerFixture(t *testing.T, code string) (*consoleFixture, string, *fleetOwnerSpy) {
	t.Helper()
	spy := &fleetOwnerSpy{gets: map[string]int{}, puts: map[string]int{}}
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true, WrapReleases: func(s release.Store) release.Store {
		spy.Store = s
		return spy
	}})
	return fx, cliToken(t, fx, "paul@keymail.dev", code), spy
}

// readFleetOwner decodes the record at FleetOwnerKey(acct, fleet).
func readFleetOwner(t *testing.T, st release.Store, acct, fleet string) (release.FleetOwner, error) {
	t.Helper()
	body, _, err := st.Get(context.Background(), release.FleetOwnerKey(acct, fleet))
	if err != nil {
		return release.FleetOwner{}, err
	}
	var rec release.FleetOwner
	if err := json.Unmarshal(body, &rec); err != nil {
		t.Fatalf("owner record %s/%s: %v", acct, fleet, err)
	}
	return rec, nil
}

// boxOwns is the fleet box's verdict on the record, decoded exactly as
// internal/host's fleetOwnerCheck reads it (rootfsplacement.go): Get the
// key, a missing key is (false, nil), json.Unmarshal into
// release.FleetOwner, and only a record naming both this fleet and this
// account is (true, nil). fleetOwnerCheck is unexported in internal/host,
// so this witness repeats its read rather than calling it (Plan 4
// amendment 5a.1).
func boxOwns(st release.Store, fleet, acct string) (bool, error) {
	key := release.FleetOwnerKey(acct, fleet)
	body, _, err := st.Get(context.Background(), key)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	var rec release.FleetOwner
	if err := json.Unmarshal(body, &rec); err != nil {
		return false, err
	}
	return rec.Fleet == fleet && rec.Account == acct, nil
}

func TestFleetCreateWritesTheOwnerRecord(t *testing.T) {
	fx, token, _ := fleetOwnerFixture(t, "code-owner-create")
	if status, body := postJSON(t, fleetsURL(fx, fx.sqid)+"/new", map[string]string{"name": "home", "bucket": "home-data"}, token); status != http.StatusOK {
		t.Fatalf("create = %d %v, want 200", status, body)
	}
	rec, err := readFleetOwner(t, fx.rel, fx.sqid, "home")
	if err != nil {
		t.Fatalf("owner record: %v", err)
	}
	if rec.Fleet != "home" || rec.Account != fx.sqid || rec.CreatedAt == 0 {
		t.Fatalf("owner record = %+v, want fleet home, account %s and a creation time", rec, fx.sqid)
	}
	// The record names exactly the fleet row's account.
	reg, err := openRegistry(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	row, err := reg.GetFleet("home")
	if err != nil || row == nil || row.Account != rec.Account {
		t.Fatalf("fleet row = %+v, %v; want the record's account %s", row, err, rec.Account)
	}
	// The bytes the console wrote pass the root binary's classifier, so the
	// same write goes through the claim boundary unchanged.
	stored, _, err := fx.rel.Get(context.Background(), release.FleetOwnerKey(fx.sqid, "home"))
	if err != nil {
		t.Fatal(err)
	}
	c, err := hostops.ClassifyMutation(context.Background(), nil, nil, hostops.MutationTarget{Surface: "bucket", Method: "Put", Key: release.FleetOwnerKey(fx.sqid, "home"), After: stored})
	if err != nil || c.Family != "fleet-owner" {
		t.Fatalf("classifier on the stored record = %+v, %v; want the fleet-owner family", c, err)
	}
}

func TestTheBoxReadsWhatTheConsoleWrote(t *testing.T) {
	fx, token, _ := fleetOwnerFixture(t, "code-owner-witness")
	if status, body := postJSON(t, fleetsURL(fx, fx.sqid)+"/new", map[string]string{"name": "home", "bucket": "home-data"}, token); status != http.StatusOK {
		t.Fatalf("create = %d %v, want 200", status, body)
	}
	if ok, err := boxOwns(fx.rel, "home", fx.sqid); !ok || err != nil {
		t.Fatalf("box verdict for %s = (%v, %v), want (true, nil)", fx.sqid, ok, err)
	}
	if ok, err := boxOwns(fx.rel, "home", "other"); ok || err != nil {
		t.Fatalf("box verdict for another account = (%v, %v), want (false, nil)", ok, err)
	}
	if ok, err := boxOwns(fx.rel, "away", fx.sqid); ok || err != nil {
		t.Fatalf("box verdict on another fleet = (%v, %v), want (false, nil)", ok, err)
	}
}

func TestFleetOwnerRecordIsNeverOverwritten(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct{ name, body string }{
		{"another account", `{"fleet":"home","account":"cdef"}`},
		{"another fleet", `{"fleet":"away","account":"` + "%s" + `"}`},
		{"not a record", `nope`},
	} {
		t.Run(c.name, func(t *testing.T) {
			fx, token, _ := fleetOwnerFixture(t, "code-owner-overwrite")
			key := release.FleetOwnerKey(fx.sqid, "home")
			planted := []byte(strings.ReplaceAll(c.body, "%s", fx.sqid))
			if _, err := fx.rel.Put(ctx, key, planted, ""); err != nil {
				t.Fatal(err)
			}
			if err := fx.srv.writeFleetOwner(ctx, registry.Fleet{Name: "home", Account: fx.sqid, Bucket: "home-data"}); err == nil {
				t.Fatal("writeFleetOwner over a record naming something else = nil, want an error")
			}
			// The door refuses too, with its failed-create sentence, and the
			// row it inserted stays.
			status, body := postJSON(t, fleetsURL(fx, fx.sqid)+"/new", map[string]string{"name": "home", "bucket": "home-data"}, token)
			if status != http.StatusInternalServerError || body["error"] != "could not create the fleet — try again" {
				t.Fatalf("create over a foreign record = %d %v, want 500 with the failed-create sentence", status, body)
			}
			got, _, err := fx.rel.Get(ctx, key)
			if err != nil || string(got) != string(planted) {
				t.Fatalf("stored record = %q, %v; want the planted bytes unchanged", got, err)
			}
			if ok, _ := boxOwns(fx.rel, "home", fx.sqid); ok {
				t.Fatal("the box reads ownership from a record the console refused to accept")
			}
		})
	}
}

// seedFleets inserts fleet rows straight into the fixture's registry.
func seedFleets(t *testing.T, fx *consoleFixture, fleets ...registry.Fleet) {
	t.Helper()
	reg, err := openRegistry(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fleets {
		if created, err := reg.CreateFleet(f); err != nil || !created {
			t.Fatalf("seed fleet %s: created %v, %v", f.Name, created, err)
		}
	}
}

func TestBackfillWritesEveryFleetOnce(t *testing.T) {
	ctx := context.Background()
	fx, _, spy := fleetOwnerFixture(t, "code-owner-backfill")
	seedFleets(t, fx,
		registry.Fleet{Name: "home", Account: fx.sqid, Bucket: "home-data"},
		registry.Fleet{Name: "away", Account: "cdef", Bucket: "away-data", CreatedAt: 1761000000})
	if err := fx.srv.writeFleetOwner(ctx, registry.Fleet{Name: "home", Account: fx.sqid}); err != nil {
		t.Fatal(err)
	}
	spy.reset()
	if err := fx.srv.backfillFleetOwners(ctx); err != nil {
		t.Fatalf("backfill: %v", err)
	}
	for _, f := range []struct{ fleet, acct string }{{"home", fx.sqid}, {"away", "cdef"}} {
		if ok, err := boxOwns(fx.rel, f.fleet, f.acct); !ok || err != nil {
			t.Fatalf("after the backfill the box reads %s/%s as (%v, %v), want (true, nil)", f.acct, f.fleet, ok, err)
		}
	}
	if rec, _ := readFleetOwner(t, fx.rel, "cdef", "away"); rec.CreatedAt != 1761000000 {
		t.Fatalf("backfilled record = %+v, want the row's creation time", rec)
	}
	if _, puts := spy.counts(); puts != 1 {
		t.Fatalf("first backfill made %d owner puts, want 1 (home already had its record)", puts)
	}
	spy.reset()
	if err := fx.srv.backfillFleetOwners(ctx); err != nil {
		t.Fatalf("second backfill: %v", err)
	}
	if _, puts := spy.counts(); puts != 0 {
		t.Fatalf("second backfill made %d owner puts, want none", puts)
	}
}

// One fleet's failure is logged and reported, and the backfill still
// writes every other fleet's record.
func TestBackfillContinuesPastOneFleet(t *testing.T) {
	ctx := context.Background()
	fx, _, _ := fleetOwnerFixture(t, "code-owner-backfill-err")
	seedFleets(t, fx,
		registry.Fleet{Name: "alpha", Account: fx.sqid, Bucket: "alpha-data"},
		registry.Fleet{Name: "beta", Account: fx.sqid, Bucket: "beta-data"},
		registry.Fleet{Name: "gamma", Account: fx.sqid, Bucket: "gamma-data"})
	planted := []byte(`{"fleet":"beta","account":"cdef"}`)
	if _, err := fx.rel.Put(ctx, release.FleetOwnerKey(fx.sqid, "beta"), planted, ""); err != nil {
		t.Fatal(err)
	}
	if err := fx.srv.backfillFleetOwners(ctx); err == nil || !strings.Contains(err.Error(), "beta") {
		t.Fatalf("backfill = %v, want an error naming beta", err)
	}
	for _, f := range []string{"alpha", "gamma"} {
		if ok, err := boxOwns(fx.rel, f, fx.sqid); !ok || err != nil {
			t.Fatalf("fleet %s after the backfill = (%v, %v), want its record", f, ok, err)
		}
	}
	if got, _, _ := fx.rel.Get(ctx, release.FleetOwnerKey(fx.sqid, "beta")); string(got) != string(planted) {
		t.Fatalf("beta's record = %q, want it untouched", got)
	}
}

// Amendment 5a.4: no deployment store or no registry is a no-op.
func TestBackfillWithoutAStoreOrRegistryDoesNothing(t *testing.T) {
	ctx := context.Background()
	spy := &fleetOwnerSpy{Store: release.NewDirStore(t.TempDir()), gets: map[string]int{}, puts: map[string]int{}}
	if err := (&Server{cfg: Config{Releases: spy}}).backfillFleetOwners(ctx); err != nil {
		t.Fatalf("backfill with no registry = %v, want nil", err)
	}
	if gets, puts := spy.counts(); gets+puts != 0 {
		t.Fatalf("backfill with no registry touched the store (%d gets, %d puts)", gets, puts)
	}
	fx, _, _ := fleetOwnerFixture(t, "code-owner-backfill-nil")
	seedFleets(t, fx, registry.Fleet{Name: "home", Account: fx.sqid, Bucket: "home-data"})
	if err := (&Server{cfg: Config{Registry: fx.regPath}}).backfillFleetOwners(ctx); err != nil {
		t.Fatalf("backfill with no store = %v, want nil", err)
	}
}

// Astra R1 finding 13: the retry the 500 asks for repairs the record.
//
// The repair creates no fleet, so the fleet-create barrier (fleetfloor.go)
// does not stand in its way (fleet public routes Task 9 R1 P2): with a
// system channel below the fleet forward floor, or a pointer that cannot
// be read, the retry still repairs.
func TestFleetCreateRetryRepairsAFailedOwnerRecord(t *testing.T) {
	for _, barrier := range []string{"none", "below-the-floor", "unreadable-pointer"} {
		t.Run(barrier, func(t *testing.T) { fleetCreateRetryRepairs(t, barrier) })
	}
}

func fleetCreateRetryRepairs(t *testing.T, barrier string) {
	fx, token, spy := fleetOwnerFixture(t, "code-owner-retry-"+barrier)
	key := release.FleetOwnerKey(fx.sqid, "home")
	spy.failPuts = 1
	u := fleetsURL(fx, fx.sqid) + "/new"
	req := map[string]string{"name": "home", "bucket": "home-data"}
	status, body := postJSON(t, u, req, token)
	if status != http.StatusInternalServerError || body["error"] != "could not create the fleet — try again" {
		t.Fatalf("create with a failing record write = %d %v, want 500 with the failed-create sentence", status, body)
	}
	// After the row is written, a condition that refuses a new fleet.
	switch barrier {
	case "below-the-floor":
		fcPublish(t, fx, "stable", "v0.31.0")
	case "unreadable-pointer":
		if _, err := fx.rel.Put(t.Context(), release.SystemPointerKey("router", "stable"), []byte("not a pointer"), ""); err != nil {
			t.Fatal(err)
		}
	}
	if barrier != "none" {
		if st, _, err := fcCreate(fx, token, "away"); err != nil || st == http.StatusOK {
			t.Fatalf("a new fleet under barrier %s = %d, %v; want it refused", barrier, st, err)
		}
	}
	reg, err := openRegistry(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if row, err := reg.GetFleet("home"); err != nil || row == nil || row.Account != fx.sqid {
		t.Fatalf("fleet row after the failed write = %+v, %v; want it to stay", row, err)
	}
	if _, err := readFleetOwner(t, fx.rel, fx.sqid, "home"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("owner record after the failed write: %v, want none", err)
	}
	// A box joins before the retry (amendment 5a.5): the repaired answer
	// shows the fleet as it is now.
	if err := reg.AddFleetBox(registry.FleetBox{Fleet: "home", Label: "pi-1", TokenHash: strings.Repeat("a", 64), Status: "active"}); err != nil {
		t.Fatal(err)
	}

	status, body = postJSON(t, u, req, token)
	if status != http.StatusOK {
		t.Fatalf("retry = %d %v, want 200", status, body)
	}
	f, _ := body["fleet"].(map[string]any)
	boxes, _ := f["boxes"].([]any)
	if f["name"] != "home" || f["bucket"] != "home-data" || len(boxes) != 1 {
		t.Fatalf("retry's fleet = %v, want home, home-data and its one box", body["fleet"])
	}
	if b, _ := boxes[0].(map[string]any); b["label"] != "pi-1" || b["status"] != "active" {
		t.Fatalf("retry's box = %v, want pi-1 active", boxes[0])
	}
	rec, err := readFleetOwner(t, fx.rel, fx.sqid, "home")
	if err != nil || rec.Fleet != "home" || rec.Account != fx.sqid {
		t.Fatalf("owner record after the retry = %+v, %v; want fleet home, account %s", rec, err, fx.sqid)
	}
	if ok, err := boxOwns(fx.rel, "home", fx.sqid); !ok || err != nil {
		t.Fatalf("box verdict after the retry = (%v, %v), want (true, nil)", ok, err)
	}
	evs, err := fx.st.Events(OpsAccountID, "home", 10)
	if err != nil || len(evs) != 1 || evs[0].Action != "fleet-create" || evs[0].Detail != "created fleet home (cli)" {
		t.Fatalf("audit = %+v, %v; want one fleet-create row for the completed create", evs, err)
	}

	spy.mu.Lock()
	before := spy.puts[key]
	spy.mu.Unlock()
	if status, body := postJSON(t, u, req, token); status != http.StatusOK {
		t.Fatalf("third create = %d %v, want 200", status, body)
	}
	spy.mu.Lock()
	after := spy.puts[key]
	spy.mu.Unlock()
	if before != 2 || after != before {
		t.Fatalf("owner puts = %d then %d, want 2 (the failed one and the repair) and no more", before, after)
	}
}

// A name with no row when the door reads it, taken by another account
// before the door's insert (in the barrier's createBeforeLock seam): the
// door's read only routes the request, CreateFleet's atomic insert
// decides, and the loser gets "that name is taken" with no owner record
// written for it (fleet public routes Task 9 R1 P2).
func TestFleetCreateLosesANameTakenAfterItsRead(t *testing.T) {
	fx, token, _ := fleetOwnerFixture(t, "code-owner-race")
	fx.srv.fleetFloorHooks.createBeforeLock = func() {
		reg, err := openRegistry(fx.regPath)
		if err != nil {
			t.Error(err)
			return
		}
		if ok, err := reg.CreateFleet(registry.Fleet{Name: "home", Account: "k3x", Bucket: "home-data"}); !ok || err != nil {
			t.Errorf("the rival create = %v, %v", ok, err)
		}
	}
	status, body := postJSON(t, fleetsURL(fx, fx.sqid)+"/new", map[string]string{"name": "home", "bucket": "home-data"}, token)
	if status != http.StatusConflict || body["error"] != "that name is taken" {
		t.Fatalf("create that lost the name = %d %v, want 409 that name is taken", status, body)
	}
	if _, err := readFleetOwner(t, fx.rel, fx.sqid, "home"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("owner record for the loser: %v, want none", err)
	}
}

func TestFleetCreateRetryWithAnotherBucketRepairsAndStillRefuses(t *testing.T) {
	fx, token, spy := fleetOwnerFixture(t, "code-owner-retry-bucket")
	spy.failPuts = 1
	u := fleetsURL(fx, fx.sqid) + "/new"
	if status, body := postJSON(t, u, map[string]string{"name": "home", "bucket": "home-data"}, token); status != http.StatusInternalServerError {
		t.Fatalf("create with a failing record write = %d %v, want 500", status, body)
	}
	status, body := postJSON(t, u, map[string]string{"name": "home", "bucket": "other-data"}, token)
	if status != http.StatusConflict || body["error"] != "that name is taken" {
		t.Fatalf("retry with another bucket = %d %v, want 409 that name is taken", status, body)
	}
	if ok, err := boxOwns(fx.rel, "home", fx.sqid); !ok || err != nil {
		t.Fatalf("box verdict after the retry = (%v, %v), want (true, nil): the row is the caller's, so the record is repaired", ok, err)
	}
	reg, err := openRegistry(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if row, _ := reg.GetFleet("home"); row == nil || row.Bucket != "home-data" {
		t.Fatalf("fleet row = %+v, want the first bucket kept", row)
	}
}

func TestFleetCreateByAnotherAccountTouchesNoRecord(t *testing.T) {
	fx, token, spy := fleetOwnerFixture(t, "code-owner-stranger")
	spy.failPuts = 1
	if status, body := postJSON(t, fleetsURL(fx, fx.sqid)+"/new", map[string]string{"name": "home", "bucket": "home-data"}, token); status != http.StatusInternalServerError {
		t.Fatalf("create with a failing record write = %d %v, want 500", status, body)
	}
	if err := fx.st.CreateAccount(42, "cdef", "widgets", "bob@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	bobToken := cliToken(t, fx, "bob@keymail.dev", "code-owner-stranger-bob")
	spy.reset()
	for _, bucket := range []string{"home-data", "bob-data"} {
		status, body := postJSON(t, fleetsURL(fx, "cdef")+"/new", map[string]string{"name": "home", "bucket": bucket}, bobToken)
		if status != http.StatusConflict || body["error"] != "that name is taken" {
			t.Fatalf("another account's create of a taken name (bucket %s) = %d %v, want 409 that name is taken", bucket, status, body)
		}
	}
	if gets, puts := spy.counts(); gets+puts != 0 {
		t.Fatalf("another account's create touched owner records: %d gets, %d puts; want none", gets, puts)
	}
	for _, acct := range []string{fx.sqid, "cdef"} {
		if _, err := readFleetOwner(t, fx.rel, acct, "home"); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("owner record for %s: %v, want none", acct, err)
		}
	}
}

// A row whose account or name is not a key segment never builds a key, so
// no write can land outside accounts/<acct>/fleets/.
func TestWriteFleetOwnerRefusesARowThatIsNotAKey(t *testing.T) {
	fx, _, spy := fleetOwnerFixture(t, "code-owner-badrow")
	for _, f := range []registry.Fleet{
		{Name: "home", Account: "BAB"},
		{Name: "home", Account: ""},
		{Name: "a/b", Account: fx.sqid},
		{Name: "", Account: fx.sqid},
		{Name: "Home", Account: fx.sqid},
	} {
		if err := fx.srv.writeFleetOwner(context.Background(), f); err == nil {
			t.Errorf("writeFleetOwner(%+v) = nil, want a refusal", f)
		}
	}
	if gets, puts := spy.counts(); gets+puts != 0 {
		t.Fatalf("refused rows touched the store: %d gets, %d puts", gets, puts)
	}
}

// racingOwnerStore answers its first Get of key as missing and plants
// planted there first, the shape of a second writer (another console's
// backfill, a concurrent retry) landing between the read and the Put.
type racingOwnerStore struct {
	release.Store
	key     string
	planted []byte
	raced   bool
}

func (s *racingOwnerStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == s.key && !s.raced {
		s.raced = true
		if _, err := s.Store.Put(ctx, key, s.planted, ""); err != nil {
			return nil, "", err
		}
		return nil, "", os.ErrNotExist
	}
	return s.Store.Get(ctx, key)
}

func TestWriteFleetOwnerJudgesARacingWriter(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name    string
		planted string
		wantErr bool
	}{
		{"the same record", `{"fleet":"home","account":"bab","created_at":1}`, false},
		{"another account's record", `{"fleet":"home","account":"cdef"}`, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := release.NewDirStore(t.TempDir())
			key := release.FleetOwnerKey("bab", "home")
			st := &racingOwnerStore{Store: dir, key: key, planted: []byte(c.planted)}
			err := (&Server{cfg: Config{Releases: st}}).writeFleetOwner(ctx, registry.Fleet{Name: "home", Account: "bab"})
			if (err != nil) != c.wantErr {
				t.Fatalf("writeFleetOwner after a racing write = %v, want error %v", err, c.wantErr)
			}
			if got, _, _ := dir.Get(ctx, key); string(got) != c.planted {
				t.Fatalf("stored record = %q, want the racing writer's bytes untouched", got)
			}
		})
	}
}
