package console

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/release"
)

// The re-sign pass, the policy GET and the status reply over the process
// sizes' publication states (#1743, plan 2026-12-07 Task 15; spec
// 2026-12-06-process-formation-design.md §6.2, §6.8). App shop on fleet pi,
// workers sidekiq and mail-jobs. Each test drives the real pass, door and
// GET over a bucket fake and reads the stored state after every step.

var przSidekiq = map[string]string{"sidekiq": "12g"}

// przC28 is PZ-28 and przC38 is PZ-38, the repair's audit rows.
func przC28(sizes string, rev uint64) string {
	return fmt.Sprintf("republished process sizes %s at revision %d: an older console had written the policy without them", sizes, rev)
}

func przC38(removed string, rev uint64) string {
	return fmt.Sprintf("removed process sizes %s at revision %d: the published policy had them, and this console's settings did not", removed, rev)
}

// przWorld is pzReadyWorld over the bucket fake.
func przWorld(t *testing.T, code string) (*consoleFixture, string, *pzStore) {
	t.Helper()
	fx, token := pzReadyWorld(t, code)
	return fx, token, pzFailing(fx)
}

// przPublished is przWorld with sidekiq=12g set through the door and
// published at revision 1.
func przPublished(t *testing.T, code string) (*consoleFixture, string, *pzStore) {
	t.Helper()
	fx, token, bucket := przWorld(t, code)
	pzDoorOK(t, fx, token, "sidekiq", "12g")
	if st := pzRead(t, fx); st.pub.State != psStatePublished || st.pub.Revision != 1 || !maps.Equal(st.published, przSidekiq) {
		t.Fatalf("the world's first set: %+v", st)
	}
	return fx, token, bucket
}

// przClock makes the console's clock read at until the test ends, and
// returns at as the store keeps it: whole seconds.
func przClock(fx *consoleFixture, at time.Time) time.Time {
	at = at.Truncate(time.Second)
	fx.srv.opNow = func() time.Time { return at }
	return at
}

func przPass(fx *consoleFixture) { fx.srv.resignAppPolicies(context.Background()) }

// przBucket is shop's policy object as the bucket holds it.
func przBucket(t *testing.T, fx *consoleFixture) (apppolicy.Policy, []byte, string) {
	t.Helper()
	p, wire, etag, err := apppolicy.GetForUpdate(context.Background(), fx.rel, fx.pub, fx.sqid, "shop")
	if err != nil {
		t.Fatalf("shop's policy object: %v", err)
	}
	return *p, wire, etag
}

// przOlderWrite is a write by an older console on the same database: the
// next revision of shop's policy without the process sizes field (plus
// mut), recorded, published and marked synced.
func przOlderWrite(t *testing.T, fx *consoleFixture, mut func(*apppolicy.Policy)) apppolicy.Policy {
	t.Helper()
	ctx := context.Background()
	p, _, etag := przBucket(t, fx)
	p.ProcessSizes, p.SignedAt = nil, time.Now().UTC()
	p.Revision++
	if mut != nil {
		mut(&p)
	}
	wire := signPolicy(t, fx, p)
	if err := fx.st.RecordAppPolicyContext(ctx, OpsAccountID, "shop", p.Revision, wire); err != nil {
		t.Fatal(err)
	}
	newETag, err := fx.rel.Put(ctx, apppolicy.Key(fx.sqid, "shop"), wire, etag)
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.st.SyncedAppPolicyContext(ctx, OpsAccountID, "shop", p.Revision, newETag); err != nil {
		t.Fatal(err)
	}
	return p
}

// przBucketOnlyDrop puts shop's policy back at its revision without the
// process sizes field, in the bucket alone: a writer that published without
// recording here.
func przBucketOnlyDrop(t *testing.T, fx *consoleFixture) {
	t.Helper()
	p, _, _ := przBucket(t, fx)
	p.ProcessSizes, p.SignedAt = nil, time.Now().UTC()
	putAtKey(t, fx.rel, fx.sqid, "shop", signPolicy(t, fx, p))
}

// przAudits is shop's policy audit details that are not the door's own
// (PZ-44), oldest first: the repairs' and the removals'.
func przAudits(t *testing.T, fx *consoleFixture) []string {
	t.Helper()
	events, err := fx.st.Events(OpsAccountID, "shop", 200)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range events {
		if e.Action == policyAuditAction && (strings.HasPrefix(e.Detail, "republished process sizes ") || strings.HasPrefix(e.Detail, "removed process sizes ")) {
			out = append(out, e.Detail)
		}
	}
	slices.Reverse(out)
	return out
}

// przTrigger makes every statement that fires it fail until the returned
// function drops it: a console database that refuses one write.
func przTrigger(t *testing.T, fx *consoleFixture, name, when string) func() {
	t.Helper()
	if _, err := fx.st.db.Exec(`CREATE TRIGGER ` + name + ` ` + when + ` BEGIN SELECT RAISE(ABORT, 'prz: the database refused the write'); END`); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	drop := func() {
		once.Do(func() {
			if _, err := fx.st.db.Exec(`DROP TRIGGER ` + name); err != nil {
				t.Error(err)
			}
		})
	}
	t.Cleanup(drop)
	return drop
}

// przWant fails unless the stored state is state at rev, detected at
// detected (the zero time for none) and confirmed or not.
func przWant(t *testing.T, what string, st pzState, state psState, rev uint64, detected time.Time, confirmed bool) {
	t.Helper()
	p := st.pub
	if p.State != state || p.Revision != rev || !p.DetectedAt.Equal(detected) || p.ConfirmedAt.IsZero() == confirmed {
		t.Fatalf("%s: publication %+v; want %s at revision %d, detected %s, confirmed %v", what, p, state, rev, detected, confirmed)
	}
}

// TestProcessSizeObservation: the five kinds by their precedence (absent,
// extra, recorded missing, bucket differs, match), nil and empty maps
// equal, and no event at all for an object that exists and does not verify
// (ruling C10).
func TestProcessSizeObservation(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	pol := func(sizes map[string]string) *apppolicy.Policy {
		return &apppolicy.Policy{V: 1, Revision: 3, ProcessSizes: sizes}
	}
	both := map[string]string{"sidekiq": "12g", "mail-jobs": "8g"}
	for _, c := range []struct {
		name             string
		wanted           map[string]string
		recorded, bucket *apppolicy.Policy
		present          bool
		want             psEvent
	}{
		{"absent", przSidekiq, pol(przSidekiq), nil, false, psEvent{Kind: psSeenAbsent, Now: now}},
		{"absent with nothing wanted", nil, nil, nil, false, psEvent{Kind: psSeenAbsent, WantedEmpty: true, Now: now}},
		{"absent wins over an extra", nil, pol(przSidekiq), pol(przSidekiq), false, psEvent{Kind: psSeenAbsent, WantedEmpty: true, Now: now}},
		{"an object that does not verify", przSidekiq, pol(nil), nil, true, psEvent{}},
		{"nothing recorded", przSidekiq, nil, pol(nil), true, psEvent{}},
		{"extra", nil, pol(przSidekiq), pol(przSidekiq), true, psEvent{Kind: psSeenRecordedExtra, Extra: []string{"sidekiq=12g"}, Now: now}},
		{"extra wins over missing", map[string]string{"mail-jobs": "8g"}, pol(przSidekiq), pol(nil), true,
			psEvent{Kind: psSeenRecordedExtra, Missing: []string{"mail-jobs"}, Extra: []string{"sidekiq=12g"}, Now: now}},
		{"another size is both", przSidekiq, pol(map[string]string{"sidekiq": "8g"}), pol(przSidekiq), true,
			psEvent{Kind: psSeenRecordedExtra, Missing: []string{"sidekiq"}, Extra: []string{"sidekiq=8g"}, Now: now}},
		{"recorded missing", both, pol(przSidekiq), pol(both), true, psEvent{Kind: psSeenRecordedMissing, Missing: []string{"mail-jobs"}, Now: now}},
		{"recorded missing wins over the bucket", both, pol(nil), pol(nil), true,
			psEvent{Kind: psSeenRecordedMissing, Missing: []string{"mail-jobs", "sidekiq"}, Now: now}},
		{"bucket differs", przSidekiq, pol(przSidekiq), pol(nil), true, psEvent{Kind: psSeenBucketDiffers, Missing: []string{"sidekiq"}, Now: now}},
		{"bucket carries more", przSidekiq, pol(przSidekiq), pol(both), true, psEvent{Kind: psSeenBucketDiffers, Extra: []string{"mail-jobs=8g"}, Now: now}},
		{"match", przSidekiq, pol(przSidekiq), pol(przSidekiq), true, psEvent{Kind: psSeenMatch, Now: now}},
		{"nil and empty match", nil, pol(map[string]string{}), pol(nil), true, psEvent{Kind: psSeenMatch, Now: now}},
	} {
		got := processSizeObservation(c.wanted, c.recorded, c.bucket, c.present, true, now)
		if got.Kind != c.want.Kind || got.WantedEmpty != c.want.WantedEmpty || !got.Now.Equal(c.want.Now) ||
			!slices.Equal(got.Missing, c.want.Missing) || !slices.Equal(got.Extra, c.want.Extra) {
			t.Errorf("%s: %+v; want %+v", c.name, got, c.want)
		}
		// No event leaves every state as it is and asks for nothing.
		// Sizes that agree in a bucket without the recorded revision are no
		// event (Review C P1-2); every other kind is the same.
		unlanded := processSizeObservation(c.wanted, c.recorded, c.bucket, c.present, false, now)
		if c.want.Kind == psSeenMatch && unlanded.Kind != "" || c.want.Kind != psSeenMatch && unlanded.Kind != got.Kind {
			t.Errorf("%s, not landed: %+v", c.name, unlanded)
		}
		if c.want.Kind == "" {
			for _, state := range psStates {
				st := psPublication{State: state, Revision: 3}
				if next, actions := nextProcessSizePublication(st, got); !psSame(next, st) || len(actions) != 0 {
					t.Errorf("%s on %q: %+v, %v", c.name, state, next, actions)
				}
			}
		}
	}
}

// TestResignEnsuresTheFloorFirst (Astra P1-1, ruling C11): the pass meets
// the first-use obligation before its candidate listing and its lease, with
// or without a signing key; once confirmed, ten passes put nothing.
func TestResignEnsuresTheFloorFirst(t *testing.T) {
	owe := func(t *testing.T, fx *consoleFixture) {
		t.Helper()
		if err := psInTx(t, fx.st, func(tx *sql.Tx) error { return ensureFloorObligationTx(context.Background(), tx, time.Now()) }); err != nil {
			t.Fatal(err)
		}
	}
	// want fails unless the obligation is confirmed, by one floor put
	// since before.
	want := func(t *testing.T, fx *consoleFixture, bucket *pzStore, before int, what string) {
		t.Helper()
		if st := pzRead(t, fx); st.obligation != [2]bool{true, true} || !st.floorKey || bucket.floorPuts != before+1 {
			t.Fatalf("%s: obligation %v, floor key %v, floor puts %d -> %d; want it confirmed by one put", what, st.obligation, st.floorKey, before, bucket.floorPuts)
		}
	}
	t.Run("no candidates and no lease", func(t *testing.T) {
		fx, _, bucket := przWorld(t, "code-prz-floor-none")
		leaser := &fakePolicyLeaser{}
		fx.srv.cfg.Bucket, fx.srv.cfg.PolicyLease = "deploy", leaser.leaser
		owe(t, fx)
		if cands, err := fx.srv.policyResignCandidates(context.Background()); err != nil || len(cands) != 0 {
			t.Fatalf("candidates = %v, %v; want none", cands, err)
		}
		przPass(fx)
		want(t, fx, bucket, 0, "the first pass")
		if n := leaser.callCount(); n != 0 {
			t.Fatalf("the pass asked for the lease %d times with no candidate", n)
		}
		puts := bucket.puts
		for range 10 {
			przPass(fx)
		}
		if bucket.puts != puts || bucket.floorPuts != 1 {
			t.Fatalf("ten passes after the confirmation made %d puts (%d of the floor key)", bucket.puts-puts, bucket.floorPuts-1)
		}
	})
	t.Run("another console holds the lease", func(t *testing.T) {
		fx, token, bucket := przWorld(t, "code-prz-floor-held")
		bucket.set(false, true)
		code, out := pzDoor(t, fx, token, "sidekiq", "12g")
		fsWant(t, "the set", code, out, http.StatusServiceUnavailable, pzC40)
		bucket.set(false, false)
		leaser := &fakePolicyLeaser{err: fmt.Errorf("acquire lease: %w", &lease.HeldError{Owner: "console-b:4242", ExpiresAt: time.Now().Add(10 * time.Minute)})}
		fx.srv.cfg.Bucket, fx.srv.cfg.PolicyLease = "deploy", leaser.leaser
		policyPuts, floorPuts := bucket.policyPuts, bucket.floorPuts
		przPass(fx)
		want(t, fx, bucket, floorPuts, "a pass that got no lease")
		if leaser.callCount() == 0 || bucket.policyPuts != policyPuts {
			t.Fatalf("lease calls %d, policy puts %d -> %d; want the lease asked and refused", leaser.callCount(), policyPuts, bucket.policyPuts)
		}
	})
	t.Run("no signing key", func(t *testing.T) {
		fx, _, bucket := przWorld(t, "code-prz-floor-key")
		owe(t, fx)
		fx.srv.cfg.Key = nil
		przPass(fx)
		want(t, fx, bucket, 0, "a pass with no signing key")
	})
	t.Run("the put fails", func(t *testing.T) {
		fx, _, bucket := przWorld(t, "code-prz-floor-fails")
		owe(t, fx)
		bucket.set(false, true)
		przPass(fx)
		if st := pzRead(t, fx); st.obligation != [2]bool{true, false} || st.floorKey {
			t.Fatalf("after a failed put: %+v", st)
		}
		bucket.set(false, false)
		przPass(fx)
		if st := pzRead(t, fx); st.obligation != [2]bool{true, true} || !st.floorKey {
			t.Fatalf("after the next pass: %+v", st)
		}
	})
}

// TestResignAfterAFailedFloorPutAndARestart is the re-sign's half of
// TestFailedPutThenClearThenRestart (ruling C13): the floor put fails, the
// size is cleared or the app purged, and the console restarts. The new
// Server's first pass on the same database puts the key and confirms the
// obligation though it gets no lease; its next pass puts nothing.
func TestResignAfterAFailedFloorPutAndARestart(t *testing.T) {
	for _, variant := range []string{"clear", "purge"} {
		t.Run(variant, func(t *testing.T) {
			fx, token, bucket := przWorld(t, "code-prz-restart-"+variant)
			bucket.set(false, true)
			code, out := pzDoor(t, fx, token, "sidekiq", "12g")
			fsWant(t, "the set", code, out, http.StatusServiceUnavailable, pzC40)
			if variant == "clear" {
				code, out = pzDoor(t, fx, token, "sidekiq", "")
				fsWant(t, "the clear", code, out, http.StatusServiceUnavailable, pzC40)
			} else {
				if err := fx.st.TrashAppRow(OpsAccountID, "shop", time.Now()); err != nil {
					t.Fatal(err)
				}
				if err := fx.st.PurgeAppRow(OpsAccountID, "shop"); err != nil {
					t.Fatal(err)
				}
			}
			bucket.set(false, false)

			cfg := fx.srv.cfg
			leaser := &fakePolicyLeaser{err: errors.New("prz: no lease")}
			cfg.Bucket, cfg.PolicyLease = "deploy", leaser.leaser
			restarted, err := NewServer(cfg, fx.st)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(restarted.replicaKicks.Wait)
			floorPuts, policyPuts := bucket.floorPuts, bucket.policyPuts
			restarted.resignAppPolicies(context.Background())
			exists, confirmed, err := fx.st.FloorObligation(context.Background())
			if err != nil || !exists || !confirmed || bucket.floorPuts != floorPuts+1 || bucket.policyPuts != policyPuts {
				t.Fatalf("the restarted console's first pass: obligation %v, %v, %v; floor puts %d -> %d, policy puts %d -> %d",
					exists, confirmed, err, floorPuts, bucket.floorPuts, policyPuts, bucket.policyPuts)
			}
			if _, _, err := fx.rel.Get(context.Background(), release.ConsoleProcessSizesFloorKey); err != nil {
				t.Fatalf("the floor key: %v", err)
			}
			puts := bucket.puts
			restarted.resignAppPolicies(context.Background())
			if bucket.puts != puts {
				t.Fatalf("the next pass made %d puts", bucket.puts-puts)
			}
		})
	}
}

// TestResignNeverDeletesTheFloor is the re-sign's leg of
// TestConsoleFloorIsNeverDeleted (ruling C12): through a set, passes, a
// clear and more passes nothing tries a delete under
// control/console-floors/, and the key is put once.
func TestResignNeverDeletesTheFloor(t *testing.T) {
	fx, token, bucket := przPublished(t, "code-prz-floor-delete")
	przPass(fx)
	pzDoorOK(t, fx, token, "sidekiq", "")
	przPass(fx)
	przPass(fx)
	if st := pzRead(t, fx); len(bucket.floorDeletes) != 0 || bucket.floorPuts != 1 || !st.floorKey || st.obligation != [2]bool{true, true} {
		t.Fatalf("deletes under %s: %v; floor puts %d; %+v", psfFloors, bucket.floorDeletes, bucket.floorPuts, st)
	}
}

// TestResignRepairsADifferentSize (PZ-60, PZ-61): the published policy
// carries sidekiq at another size than the table's. The repair removes the
// published entry and puts the wanted one back in one revision, so its one
// audit row says both, under the pass's own name.
func TestResignRepairsADifferentSize(t *testing.T) {
	fx, _, _ := przPublished(t, "code-prz-resize")
	przOlderWrite(t, fx, func(p *apppolicy.Policy) { p.ProcessSizes = map[string]string{"sidekiq": "8g"} })
	przClock(fx, time.Now())
	przPass(fx)
	got, _, _ := przBucket(t, fx)
	if got.Revision != 3 || !maps.Equal(got.ProcessSizes, przSidekiq) {
		t.Fatalf("after the pass: bucket revision %d, sizes %v", got.Revision, got.ProcessSizes)
	}
	want := "removed process sizes sidekiq 8g and republished sidekiq 12g at revision 3: the published policy differed from this console's settings"
	if audits := przAudits(t, fx); !slices.Equal(audits, []string{want}) {
		t.Fatalf("repair audit rows = %q; want %q", audits, want)
	}
	events, err := fx.st.Events(OpsAccountID, "shop", 200)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if e.Detail == want && e.Address != "console" {
			t.Fatalf("the repair row's actor = %q; want console", e.Address)
		}
	}
	// The rendering itself, for each mix of what the repair does.
	ev := psEvent{Extra: []string{"sidekiq=8g"}, Missing: []string{"sidekiq"}}
	if got := processSizeRepairDetail(ev, przSidekiq, 3); got != want {
		t.Fatalf("both = %q", got)
	}
	if got := processSizeRepairDetail(psEvent{Extra: []string{"sidekiq=8g"}}, nil, 3); got != przC38("sidekiq 8g", 3) {
		t.Fatalf("a removal alone = %q", got)
	}
	if got := processSizeRepairDetail(psEvent{Missing: []string{"sidekiq"}}, przSidekiq, 3); got != przC28("sidekiq 12g", 3) {
		t.Fatalf("a republish alone = %q", got)
	}
}

// TestProcessSizeRecordRefusal (PZ-59): a recording whose publication
// state moved under both attempts is PZ-59, not the policy PUT's "read it
// again"; any other failure is the door's own.
func TestProcessSizeRecordRefusal(t *testing.T) {
	failed := &doorRefusal{Status: http.StatusServiceUnavailable, Msg: policyRecordFailedMsg}
	ref := processSizeRecordRefusal("shop", fmt.Errorf("record: %w", errProcessSizePublicationMoved), failed)
	if ref == nil || ref.Status != http.StatusConflict || ref.Msg != pzC59 {
		t.Fatalf("a moved state = %+v; want 409 %q", ref, pzC59)
	}
	if ref := processSizeRecordRefusal("shop", errors.New("disk full"), failed); ref != failed {
		t.Fatalf("another failure = %+v; want the door's own", ref)
	}
}

// TestResignRepublishesDroppedProcessSizes: an older console recorded and
// published the policy without the field. One pass puts the table's set
// back at the next revision, with one audit row (PZ-28), and ends repaired.
func TestResignRepublishesDroppedProcessSizes(t *testing.T) {
	fx, _, _ := przPublished(t, "code-prz-dropped")
	old := przOlderWrite(t, fx, func(p *apppolicy.Policy) { p.DefaultSize = "standard" })
	t0 := przClock(fx, time.Now())
	przPass(fx)
	st := pzRead(t, fx)
	przWant(t, "one pass", st, psStateRepaired, 3, t0, true)
	got, _, _ := przBucket(t, fx)
	if old.Revision != 2 || got.Revision != 3 || st.revision != 3 || !maps.Equal(got.ProcessSizes, przSidekiq) || got.DefaultSize != "standard" ||
		!slices.Equal(st.pub.Missing, []string{"sidekiq"}) {
		t.Fatalf("after the pass: bucket %+v, %+v", got, st)
	}
	if audits := przAudits(t, fx); !slices.Equal(audits, []string{przC28("sidekiq 12g", 3)}) {
		t.Fatalf("repair audit rows = %q", audits)
	}
	// Repaired stays: later passes keep the revision and add no row.
	przClock(fx, t0.Add(time.Hour))
	przPass(fx)
	przPass(fx)
	st = pzRead(t, fx)
	przWant(t, "later passes", st, psStateRepaired, 3, t0, true)
	if got, _, _ = przBucket(t, fx); got.Revision != 3 || st.revision != 3 || len(przAudits(t, fx)) != 1 || !maps.Equal(got.ProcessSizes, przSidekiq) {
		t.Fatalf("later passes: bucket %+v, %+v, audits %q", got, st, przAudits(t, fx))
	}
}

// TestResignRepairsABucketOnlyDrop (Astra P1-2): the recorded policy
// carries the set and the bucket's does not. The pass stores
// repair-pending at the recorded revision before it publishes, publishes
// that revision again, and ends repaired at it with the detection time and
// no audit row.
func TestResignRepairsABucketOnlyDrop(t *testing.T) {
	fx, _, bucket := przPublished(t, "code-prz-bucket-only")
	przBucketOnlyDrop(t, fx)
	t0 := przClock(fx, time.Now())
	var before []psPublication
	bucket.beforePolicyPut = func() { before = append(before, pzRead(t, fx).pub) }
	przPass(fx)
	if len(before) != 1 || before[0].State != psStateRepairPending || before[0].Revision != 1 || !before[0].DetectedAt.Equal(t0) ||
		!slices.Equal(before[0].Missing, []string{"sidekiq"}) {
		t.Fatalf("the state at the publish = %+v; want one publish with repair-pending at 1", before)
	}
	st := pzRead(t, fx)
	przWant(t, "one pass", st, psStateRepaired, 1, t0, true)
	if got, _, _ := przBucket(t, fx); got.Revision != 1 || st.revision != 1 || !maps.Equal(got.ProcessSizes, przSidekiq) || len(przAudits(t, fx)) != 0 {
		t.Fatalf("after the pass: bucket %+v, %+v, audits %q", got, st, przAudits(t, fx))
	}
}

// TestResignOverAnUnverifiableObjectConfirmsNoRepair (branch review R1,
// Fable P2-1): an older console wrote revision 2 without the process
// sizes, a GET found the drop, and then the object in the bucket stops
// verifying. With nothing verified to compare the observation is no
// event, and the pass publishes the recorded revision again as for any
// app. That revision lacks sidekiq, so it is not published in the
// state's sense: the state stays dropped and unconfirmed, and no
// "republished" is shown while workers run shared. The next pass reads an
// object that verifies and repairs it at the next revision.
func TestResignOverAnUnverifiableObjectConfirmsNoRepair(t *testing.T) {
	fx, token, _ := przPublished(t, "code-prz-unverifiable")
	przOlderWrite(t, fx, nil)
	t0 := przClock(fx, time.Now())
	if v := pzGet(t, fx, token).ProcessSizePublication; v == nil || v.State != string(psStateDropped) {
		t.Fatalf("GET publication = %+v; want dropped", v)
	}
	found := pzRead(t, fx).pub
	putAtKey(t, fx.rel, fx.sqid, "shop", []byte(`{`))
	przPass(fx)
	st := pzRead(t, fx)
	if !psSame(st.pub, found) || !st.pub.ConfirmedAt.IsZero() {
		t.Fatalf("after a pass over the unverifiable object: publication %+v; want it as the GET left it, %+v", st.pub, found)
	}
	if got, _, _ := przBucket(t, fx); got.Revision != 2 || len(got.ProcessSizes) != 0 || st.revision != 2 || len(przAudits(t, fx)) != 0 {
		t.Fatalf("after the pass: bucket %+v, %+v, audits %q; want revision 2 published again, no repair", got, st, przAudits(t, fx))
	}
	przClock(fx, t0.Add(time.Hour))
	przPass(fx)
	st = pzRead(t, fx)
	przWant(t, "the next pass", st, psStateRepaired, 3, t0, true)
	if got, _, _ := przBucket(t, fx); got.Revision != 3 || !maps.Equal(got.ProcessSizes, przSidekiq) {
		t.Fatalf("after the next pass: bucket %+v", got)
	}
}

// TestProcessSizeRepublishesBumpTheSerial (branch review R1, Fable P3;
// #1357): the door's ordinary write, its owed republish and the pass's
// repair publish changed policy content, so each bumps the serial with a
// fresh app-policy token, and fleet boxes list the policies within seconds
// rather than at the backstop, as after a policy PUT.
func TestProcessSizeRepublishesBumpTheSerial(t *testing.T) {
	serial := func(t *testing.T, fx *consoleFixture) release.SerialDoc {
		t.Helper()
		doc, _, err := release.ReadSerial(context.Background(), fx.rel)
		if err != nil {
			t.Fatal(err)
		}
		return doc
	}
	moved := func(t *testing.T, what string, before, after release.SerialDoc) {
		t.Helper()
		if after.Serial <= before.Serial {
			t.Fatalf("serial %d after %s, was %d: it did not move", after.Serial, what, before.Serial)
		}
		if after.AppPolicyRev == "" || after.AppPolicyRev == before.AppPolicyRev {
			t.Fatalf("app-policy token %q after %s, was %q: it did not move", after.AppPolicyRev, what, before.AppPolicyRev)
		}
	}
	t.Run("the door's ordinary write", func(t *testing.T) {
		fx, token := pzReadyWorld(t, "code-prz-serial-write")
		putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "standard"})
		przPass(fx)
		before := serial(t, fx)
		pzDoorOK(t, fx, token, "sidekiq", "12g")
		moved(t, "the set", before, serial(t, fx))
	})
	t.Run("the door's owed republish", func(t *testing.T) {
		fx, token := pzReadyWorld(t, "code-prz-serial-owed")
		putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "standard"})
		przPass(fx)
		bucket := pzFailing(fx)
		bucket.set(true, false)
		code, out := pzDoor(t, fx, token, "sidekiq", "12g")
		fsWant(t, "a set whose publish fails", code, out, http.StatusBadGateway, policyUnpublishedMsg)
		if st := pzRead(t, fx); st.pub.State != psStateOwed || st.pub.Revision != 2 {
			t.Fatalf("after the failed publish: %+v", st)
		}
		bucket.set(false, false)
		before := serial(t, fx)
		pzDoorOK(t, fx, token, "sidekiq", "12g")
		if st := pzRead(t, fx); st.pub.State != psStatePublished || st.pub.Revision != 2 || st.revision != 2 {
			t.Fatalf("after the owed republish: %+v", st)
		}
		moved(t, "the owed republish", before, serial(t, fx))
	})
	t.Run("the pass's repair", func(t *testing.T) {
		fx, _, _ := przPublished(t, "code-prz-serial-repair")
		przOlderWrite(t, fx, nil)
		t0 := przClock(fx, time.Now())
		before := serial(t, fx)
		przPass(fx)
		przWant(t, "the repair", pzRead(t, fx), psStateRepaired, 3, t0, true)
		moved(t, "the repair", before, serial(t, fx))
	})
}

// TestBucketOnlyRepairLosesItsSwap: the same repair loses its
// compare-and-swap and stays repair-pending at the recorded revision; the
// second pass ends repaired with the first detection time.
func TestBucketOnlyRepairLosesItsSwap(t *testing.T) {
	fx, _, bucket := przPublished(t, "code-prz-bucket-cas")
	przBucketOnlyDrop(t, fx)
	t0 := przClock(fx, time.Now())
	bucket.casPolicy = true
	przPass(fx)
	st := pzRead(t, fx)
	przWant(t, "a pass that lost its swap", st, psStateRepairPending, 1, t0, false)
	if len(st.published) != 0 || st.revision != 1 {
		t.Fatalf("after the lost swap: %+v", st)
	}
	bucket.casPolicy = false
	przClock(fx, t0.Add(time.Hour))
	przPass(fx)
	st = pzRead(t, fx)
	przWant(t, "the second pass", st, psStateRepaired, 1, t0, true)
	if !maps.Equal(st.published, przSidekiq) || st.revision != 1 || len(przAudits(t, fx)) != 0 {
		t.Fatalf("after the second pass: %+v, audits %q", st, przAudits(t, fx))
	}
}

// TestOwedPublicationIsNotADrop is also the re-sign's half of
// TestProcessSizePublishFailureIsOwed (ruling C13): a publish that failed
// over a verified object is owed. One pass publishes the recorded revision
// and ends published; no GET on the way shows a drop, and nothing is dated
// or audited as one.
func TestOwedPublicationIsNotADrop(t *testing.T) {
	fx, token, bucket := przWorld(t, "code-prz-owed")
	putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "standard"})
	// The console adopts the object first: the door adopts none (ruling F3).
	przPass(fx)
	bucket.set(true, false)
	code, out := pzDoor(t, fx, token, "sidekiq", "12g")
	fsWant(t, "a set whose publish fails", code, out, http.StatusBadGateway, policyUnpublishedMsg)
	owed := func(what string) {
		t.Helper()
		v := pzGet(t, fx, token).ProcessSizePublication
		if v == nil || v.State != string(psStateOwed) || v.Revision != 2 || !v.DetectedAt.IsZero() || v.Absent {
			t.Fatalf("%s: GET publication = %+v; want owed at 2", what, v)
		}
		przWant(t, what, pzRead(t, fx), psStateOwed, 2, time.Time{}, false)
	}
	owed("after the failed publish")
	// A pass while the bucket still refuses leaves it owed.
	przPass(fx)
	owed("after a pass that could not publish")
	bucket.set(false, false)
	przPass(fx)
	st := pzRead(t, fx)
	przWant(t, "one pass", st, psStatePublished, 2, time.Time{}, true)
	if !maps.Equal(st.published, przSidekiq) || st.revision != 2 || len(st.audits) != 1 || len(przAudits(t, fx)) != 0 {
		t.Fatalf("after the pass: %+v, audits %q", st, przAudits(t, fx))
	}
	if v := pzGet(t, fx, token).ProcessSizePublication; v != nil {
		t.Fatalf("GET publication after the pass = %+v; want none", v)
	}
}

// TestMatchingObservationSettlesAnOpenState: the publish landed and the
// write after it failed. The next pass finds everything matching and
// settles the state: owed to published (the re-sign's half of
// TestSyncMarkFailureIsNotPublished, ruling C13), repair-pending to
// repaired with the detection time.
func TestMatchingObservationSettlesAnOpenState(t *testing.T) {
	t.Run("owed", func(t *testing.T) {
		fx, token, bucket := przWorld(t, "code-prz-settle-owed")
		var drop func()
		bucket.afterPolicyPut = func() {
			drop = przTrigger(t, fx, "prz_no_sync", "BEFORE UPDATE OF synced_etag ON app_policy_revisions")
		}
		pzDoorOK(t, fx, token, "sidekiq", "12g")
		bucket.afterPolicyPut = nil
		drop()
		st := pzRead(t, fx)
		przWant(t, "after the failed mark", st, psStateOwed, 1, time.Time{}, false)
		if !maps.Equal(st.published, przSidekiq) {
			t.Fatalf("after the failed mark: %+v; want the policy in the bucket", st)
		}
		var seen []psPublication
		bucket.beforePolicyPut = func() { seen = append(seen, pzRead(t, fx).pub) }
		przPass(fx)
		// The observation settled it, before the pass's own publication.
		if len(seen) != 1 || seen[0].State != psStatePublished {
			t.Fatalf("the state at the pass's publish = %+v; want published", seen)
		}
		st = pzRead(t, fx)
		przWant(t, "the next pass", st, psStatePublished, 1, time.Time{}, true)
		if row, err := fx.st.AppPolicyRecordContext(context.Background(), OpsAccountID, "shop"); err != nil || row.Pending || row.Revision != 1 {
			t.Fatalf("the row after the pass = %+v, %v; want revision 1, synced", row, err)
		}
	})
	t.Run("repair-pending", func(t *testing.T) {
		fx, _, bucket := przPublished(t, "code-prz-settle-repair")
		przBucketOnlyDrop(t, fx)
		t0 := przClock(fx, time.Now())
		var drop func()
		bucket.afterPolicyPut = func() {
			drop = przTrigger(t, fx, "prz_no_state", "BEFORE UPDATE ON app_process_size_publication")
		}
		przPass(fx)
		bucket.afterPolicyPut = nil
		drop()
		st := pzRead(t, fx)
		przWant(t, "after the failed state write", st, psStateRepairPending, 1, t0, false)
		if !maps.Equal(st.published, przSidekiq) {
			t.Fatalf("after the failed state write: %+v; want the repair in the bucket", st)
		}
		przClock(fx, t0.Add(time.Hour))
		przPass(fx)
		przWant(t, "the next pass", pzRead(t, fx), psStateRepaired, 1, t0, true)
		if len(przAudits(t, fx)) != 0 {
			t.Fatalf("audits %q", przAudits(t, fx))
		}
	})
}

// TestLostCompareAndSwapThenAnOrdinaryPut: a repair records revision 3 and
// loses its swap: repair-pending at 3. An egress PUT then records and
// publishes 4: repaired at 4 with the original detection time, and one
// repair audit row in total.
func TestLostCompareAndSwapThenAnOrdinaryPut(t *testing.T) {
	fx, token, bucket := przPublished(t, "code-prz-cas-put")
	przOlderWrite(t, fx, nil)
	t0 := przClock(fx, time.Now())
	bucket.casPolicy = true
	przPass(fx)
	st := pzRead(t, fx)
	przWant(t, "a repair that lost its swap", st, psStateRepairPending, 3, t0, false)
	if st.revision != 3 || len(st.published) != 0 || len(przAudits(t, fx)) != 1 {
		t.Fatalf("after the lost swap: %+v, audits %q", st, przAudits(t, fx))
	}
	bucket.casPolicy = false
	przClock(fx, t0.Add(time.Hour))
	_, _, etag := przBucket(t, fx)
	code, _, out := policyReq(t, fx, http.MethodPut, "shop", token, `{"egress_allow":["10.0.5.20"]}`, policyIfMatch(etag))
	if code != http.StatusOK {
		t.Fatalf("the egress PUT = %d %s", code, out)
	}
	st = pzRead(t, fx)
	przWant(t, "the ordinary PUT", st, psStateRepaired, 4, t0, true)
	got, _, _ := przBucket(t, fx)
	if got.Revision != 4 || !maps.Equal(got.ProcessSizes, przSidekiq) || !slices.Equal(got.EgressAllow, []string{"10.0.5.20"}) ||
		!slices.Equal(przAudits(t, fx), []string{przC28("sidekiq 12g", 3)}) {
		t.Fatalf("after the PUT: bucket %+v, audits %q", got, przAudits(t, fx))
	}
}

// TestRepairRecordFailureLeavesNoAudit (Astra P2): the repair's
// transaction fails: no audit row, the recorded revision unchanged, the
// state still dropped. The next pass repairs it with the first detection
// time and one row.
func TestRepairRecordFailureLeavesNoAudit(t *testing.T) {
	fx, _, bucket := przPublished(t, "code-prz-record")
	przOlderWrite(t, fx, nil)
	t0 := przClock(fx, time.Now())
	drop := przTrigger(t, fx, "prz_no_revision", "BEFORE UPDATE OF revision ON app_policy_revisions")
	policyPuts := bucket.policyPuts
	przPass(fx)
	drop()
	st := pzRead(t, fx)
	przWant(t, "a repair whose record fails", st, psStateDropped, 1, t0, false)
	if st.revision != 2 || len(przAudits(t, fx)) != 0 || len(st.published) != 0 || bucket.policyPuts != policyPuts ||
		!slices.Equal(st.pub.Missing, []string{"sidekiq"}) {
		t.Fatalf("after the failed record: %+v, audits %q, policy puts %d -> %d", st, przAudits(t, fx), policyPuts, bucket.policyPuts)
	}
	przClock(fx, t0.Add(time.Hour))
	przPass(fx)
	st = pzRead(t, fx)
	przWant(t, "the next pass", st, psStateRepaired, 3, t0, true)
	if !slices.Equal(przAudits(t, fx), []string{przC28("sidekiq 12g", 3)}) || !maps.Equal(st.published, przSidekiq) {
		t.Fatalf("after the next pass: %+v, audits %q", st, przAudits(t, fx))
	}
}

// przLayoutPublications is the status layout reply's publication rows, and
// whether the reply has the key at all.
func przLayoutPublications(t *testing.T, fx *consoleFixture, token string) ([]processSizePublicationRow, bool) {
	t.Helper()
	code, body := getBearer(t, fx.ts.URL+"/api/cli/status/layout", token)
	if code != http.StatusOK {
		t.Fatalf("GET /api/cli/status/layout = %d %s", code, body)
	}
	var reply struct {
		Rows []processSizePublicationRow `json:"process_size_publications"`
	}
	if err := json.Unmarshal(body, &reply); err != nil {
		t.Fatal(err)
	}
	return reply.Rows, bytes.Contains(body, []byte("process_size_publications"))
}

// TestRestoredConsoleDatabaseRecordsRemovals: the console's database is
// from before the set: an empty table, no publication row and no recorded
// policy, while the bucket holds revision 1 with sidekiq=12g. The pass
// adopts it, publishes revision 2 without the entry, writes one audit row
// naming it (PZ-38) and ends removed; the GET and the status reply say so.
func TestRestoredConsoleDatabaseRecordsRemovals(t *testing.T) {
	fx, token, _ := przWorld(t, "code-prz-restored")
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "standard", ProcessSizes: maps.Clone(przSidekiq)})
	t0 := przClock(fx, time.Now())
	przPass(fx)
	st := pzRead(t, fx)
	przWant(t, "one pass", st, psStateRemoved, 2, t0, true)
	got, _, _ := przBucket(t, fx)
	if got.Revision != 2 || len(got.ProcessSizes) != 0 || got.DefaultSize != "standard" || st.revision != 2 || len(st.table) != 0 ||
		!slices.Equal(st.pub.Removed, []string{"sidekiq=12g"}) {
		t.Fatalf("after the pass: bucket %+v, %+v", got, st)
	}
	if audits := przAudits(t, fx); !slices.Equal(audits, []string{przC38("sidekiq 12g", 2)}) {
		t.Fatalf("audit rows = %q", audits)
	}
	v := pzGet(t, fx, token).ProcessSizePublication
	if v == nil || v.State != string(psStateRemoved) || !v.Confirmed || v.Revision != 2 || !slices.Equal(v.Removed, []string{"sidekiq=12g"}) || !v.DetectedAt.Equal(t0) {
		t.Fatalf("GET publication = %+v; want removed at 2, confirmed, naming sidekiq=12g", v)
	}
	rows, _ := przLayoutPublications(t, fx, token)
	if len(rows) != 1 || rows[0].Account != fx.sqid || rows[0].App != "shop" || rows[0].State != string(psStateRemoved) || !rows[0].Confirmed ||
		!slices.Equal(rows[0].Removed, []string{"sidekiq=12g"}) {
		t.Fatalf("status publications = %+v", rows)
	}
	// Removed stays through later passes: no new revision and no new row.
	przPass(fx)
	if st = pzRead(t, fx); st.revision != 2 || len(przAudits(t, fx)) != 1 || st.pub.State != psStateRemoved {
		t.Fatalf("a later pass: %+v, audits %q", st, przAudits(t, fx))
	}
}

// TestPolicyPutRecordsRemovedProcessSizes (Task 14 review): the table was
// cleared while the published policy still carries sidekiq=12g, and an
// egress PUT gets there before the re-sign. The PUT publishes the table's
// set, ends removed naming the entry, and its audit names it (PZ-38).
func TestPolicyPutRecordsRemovedProcessSizes(t *testing.T) {
	fx, token, _ := przPublished(t, "code-prz-put-removed")
	pzSet(t, fx, "sidekiq", "")
	t0 := przClock(fx, time.Now())
	_, _, etag := przBucket(t, fx)
	code, _, out := policyReq(t, fx, http.MethodPut, "shop", token, `{"egress_allow":["10.0.5.20"]}`, policyIfMatch(etag))
	if code != http.StatusOK {
		t.Fatalf("the egress PUT = %d %s", code, out)
	}
	st := pzRead(t, fx)
	przWant(t, "the PUT", st, psStateRemoved, 2, t0, true)
	got, _, _ := przBucket(t, fx)
	if got.Revision != 2 || len(got.ProcessSizes) != 0 || !slices.Equal(st.pub.Removed, []string{"sidekiq=12g"}) {
		t.Fatalf("after the PUT: bucket %+v, %+v", got, st)
	}
	if audits := przAudits(t, fx); !slices.Equal(audits, []string{przC38("sidekiq 12g", 2)}) {
		t.Fatalf("removal audit rows = %q", audits)
	}
	var r policyReply
	if err := json.Unmarshal([]byte(out), &r); err != nil || len(r.Policy.ProcessSizes) != 0 {
		t.Fatalf("the PUT's reply = %s (%v)", out, err)
	}
	// A pass after it changes nothing.
	przPass(fx)
	if st = pzRead(t, fx); st.revision != 2 || st.pub.State != psStateRemoved || len(przAudits(t, fx)) != 1 {
		t.Fatalf("a pass after the PUT: %+v", st)
	}
}

// przParkedGet starts a real policy GET that parks between computing its
// state and writing it. It returns once the GET is parked; release lets it
// finish and returns its reply.
func przParkedGet(t *testing.T, fx *consoleFixture, token string) (release func() policyReply) {
	t.Helper()
	parked, resume := make(chan struct{}), make(chan struct{})
	var once sync.Once
	fx.srv.psBeforePersist = func() {
		once.Do(func() {
			close(parked)
			<-resume
		})
	}
	type result struct {
		code int
		out  string
	}
	done := make(chan result, 1)
	go func() {
		code, _, out := policyReq(t, fx, http.MethodGet, "shop", token, "", nil)
		done <- result{code, out}
	}()
	select {
	case <-parked:
	case r := <-done:
		t.Fatalf("the GET finished without a state to write: %d %s", r.code, r.out)
	}
	return func() policyReply {
		t.Helper()
		close(resume)
		r := <-done
		if r.code != http.StatusOK {
			t.Fatalf("the parked GET = %d %s", r.code, r.out)
		}
		var reply policyReply
		if err := json.Unmarshal([]byte(r.out), &reply); err != nil {
			t.Fatal(err)
		}
		return reply
	}
}

// TestGetDoesNotOverwriteAConfirmedRepair (Astra P1-3): a GET sees the
// drop at revision 2 and is parked before its write; a pass repairs and
// confirms at 3; the released GET loses its compare-and-set, the stored
// state is still repaired at 3, and the GET answers that.
func TestGetDoesNotOverwriteAConfirmedRepair(t *testing.T) {
	fx, token, _ := przPublished(t, "code-prz-get-repair")
	przOlderWrite(t, fx, nil)
	t0 := przClock(fx, time.Now())
	release := przParkedGet(t, fx, token)
	przWant(t, "while the GET is parked", pzRead(t, fx), psStatePublished, 1, time.Time{}, true)
	przPass(fx)
	przWant(t, "the pass", pzRead(t, fx), psStateRepaired, 3, t0, true)
	przClock(fx, t0.Add(time.Hour))
	reply := release()
	przWant(t, "after the GET's write", pzRead(t, fx), psStateRepaired, 3, t0, true)
	if v := reply.ProcessSizePublication; v == nil || v.State != string(psStateRepaired) || v.Revision != 3 || !v.Confirmed {
		t.Fatalf("the GET's publication = %+v; want repaired at 3", v)
	}
}

// TestGetDoesNotTurnPublishedIntoOwed: a GET reads the bucket while the
// object is gone, so it has owed in hand; the door then publishes revision
// 2 and ends published; the GET's write changes nothing. The door lands
// either while the GET is parked before its write, or right after the
// GET's bucket read, which the GET makes only after it read the state.
func TestGetDoesNotTurnPublishedIntoOwed(t *testing.T) {
	check := func(t *testing.T, fx *consoleFixture, reply policyReply) {
		t.Helper()
		st := pzRead(t, fx)
		przWant(t, "after the GET's write", st, psStatePublished, 2, time.Time{}, true)
		if st.pub.Absent || reply.ProcessSizePublication != nil {
			t.Fatalf("after the GET: %+v, reply publication %+v", st, reply.ProcessSizePublication)
		}
	}
	t.Run("parked before its write", func(t *testing.T) {
		fx, token, _ := przPublished(t, "code-prz-get-owed")
		if err := fx.rel.Delete(context.Background(), apppolicy.Key(fx.sqid, "shop")); err != nil {
			t.Fatal(err)
		}
		release := przParkedGet(t, fx, token)
		pzDoorOK(t, fx, token, "mail-jobs", "8g")
		przWant(t, "the door", pzRead(t, fx), psStatePublished, 2, time.Time{}, true)
		check(t, fx, release())
	})
	t.Run("overtaken after its bucket read", func(t *testing.T) {
		fx, token, bucket := przPublished(t, "code-prz-get-overtaken")
		if err := fx.rel.Delete(context.Background(), apppolicy.Key(fx.sqid, "shop")); err != nil {
			t.Fatal(err)
		}
		var ran atomic.Bool
		var doorCode int
		var doorOut string
		bucket.mu.Lock()
		bucket.afterPolicyGet = func() {
			// The GET's read found no object; the door runs to its reply
			// before the GET gets that answer. The door's own reads come
			// through here too, and pass.
			if ran.CompareAndSwap(false, true) {
				doorCode, doorOut = pzDoor(t, fx, token, "mail-jobs", "8g")
			}
		}
		bucket.mu.Unlock()
		reply := pzGet(t, fx, token)
		if doorCode != http.StatusOK {
			t.Fatalf("the door during the GET = %d %s", doorCode, doorOut)
		}
		check(t, fx, reply)
	})
}

// TestResignWithMatchingSetsKeepsTheRevision: with the table, the record
// and the bucket agreeing, passes re-sign the same revision and write no
// state and no audit row.
func TestResignWithMatchingSetsKeepsTheRevision(t *testing.T) {
	fx, _, _ := przPublished(t, "code-prz-match")
	first, _, _ := przBucket(t, fx)
	before := pzRead(t, fx)
	for range 3 {
		przPass(fx)
	}
	st := pzRead(t, fx)
	got, _, _ := przBucket(t, fx)
	if got.Revision != 1 || st.revision != 1 || !maps.Equal(got.ProcessSizes, przSidekiq) || got.SignedAt.Before(first.SignedAt) ||
		!psSame(st.pub, before.pub) || len(przAudits(t, fx)) != 0 || len(st.audits) != 1 {
		t.Fatalf("after three passes: bucket %+v, %+v", got, st)
	}
}

// przOps records every call the console makes on the bucket.
type przOps struct {
	release.Store
	mu  sync.Mutex
	ops []string
}

func (s *przOps) note(op, key string) {
	s.mu.Lock()
	s.ops = append(s.ops, op+" "+key)
	s.mu.Unlock()
}

func (s *przOps) take() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.ops
	s.ops = nil
	return out
}

func (s *przOps) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.note("get", key)
	return s.Store.Get(ctx, key)
}

func (s *przOps) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	s.note("put", key)
	return s.Store.Put(ctx, key, body, ifMatch)
}

func (s *przOps) List(ctx context.Context, prefix string) ([]string, error) {
	s.note("list", prefix)
	return s.Store.List(ctx, prefix)
}

func (s *przOps) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	s.note("listdirs", prefix)
	return s.Store.ListDirs(ctx, prefix)
}

func (s *przOps) Delete(ctx context.Context, key string) error {
	s.note("delete", key)
	return s.Store.Delete(ctx, key)
}

// TestResignOfAnAppWithNoProcessSizesIsUntouched: an app with no process
// size is re-signed exactly as before: one read and one write of its
// object per pass, the same content at the same revision, no publication
// row and no audit row; and its GET and the status reply carry no new key.
func TestResignOfAnAppWithNoProcessSizesIsUntouched(t *testing.T) {
	fx, token := pzReadyWorld(t, "code-prz-plain")
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	ops := &przOps{Store: fx.rel}
	fx.srv.cfg.Releases = ops
	code, _, out := policyReq(t, fx, http.MethodPut, "shop", token, `{"default_size":"standard"}`, policyCreate)
	if code != http.StatusOK {
		t.Fatalf("the PUT = %d %s", code, out)
	}
	przPass(fx) // the start pass, which lists
	first, _, _ := przBucket(t, fx)
	ops.take()
	przPass(fx)
	key := apppolicy.Key(fx.sqid, "shop")
	if got := ops.take(); !slices.Equal(got, []string{"get " + key, "put " + key}) {
		t.Fatalf("a pass over a plain app made the calls %q; want one get and one put of its object", got)
	}
	got, wire, _ := przBucket(t, fx)
	want := first
	want.SignedAt = got.SignedAt
	if a, _ := json.Marshal(got); !bytes.Equal(a, mustJSON(t, want)) || got.Revision != 1 || bytes.Contains(a, []byte("process_sizes")) {
		t.Fatalf("the re-signed policy = %s; want %s", a, mustJSON(t, want))
	}
	if row, err := fx.st.AppPolicyRecordContext(context.Background(), OpsAccountID, "shop"); err != nil || !bytes.Equal(row.Wire, wire) || row.Pending {
		t.Fatalf("the row = %+v, %v", row, err)
	}
	var states, audits int
	if err := fx.st.db.QueryRow(`SELECT (SELECT COUNT(*) FROM app_process_size_publication), (SELECT COUNT(*) FROM audit WHERE action = ?)`,
		policyAuditAction).Scan(&states, &audits); err != nil || states != 0 || audits != 1 {
		t.Fatalf("publication rows %d, policy audit rows %d (%v); want none and the PUT's one", states, audits, err)
	}

	// The GET makes the same bucket calls as before and adds no key.
	ops.take()
	code, _, out = policyReq(t, fx, http.MethodGet, "shop", token, "", nil)
	if code != http.StatusOK {
		t.Fatalf("GET = %d %s", code, out)
	}
	if got := ops.take(); !slices.Equal(got, []string{"get " + key}) {
		t.Fatalf("the GET made the calls %q", got)
	}
	var keys map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out), &keys); err != nil {
		t.Fatal(err)
	}
	if names := slices.Sorted(maps.Keys(keys)); !slices.Equal(names, []string{"etag", "not_checked", "policy"}) {
		t.Fatalf("the plain GET reply has the keys %v: %s", names, out)
	}
	if err := fx.st.db.QueryRow(`SELECT COUNT(*) FROM app_process_size_publication`).Scan(&states); err != nil || states != 0 {
		t.Fatalf("the GET wrote %d publication rows (%v)", states, err)
	}
	if rows, has := przLayoutPublications(t, fx, token); has || len(rows) != 0 {
		t.Fatalf("the status reply of a deployment with no process size carries publications: %+v", rows)
	}
}

// TestReadDetectsADrop: a GET of a published app whose bucket policy lost
// the entry stores dropped, dated then, and writes no policy. A later GET
// keeps the first detection time.
func TestReadDetectsADrop(t *testing.T) {
	fx, token, bucket := przPublished(t, "code-prz-read")
	przBucketOnlyDrop(t, fx)
	_, wire, _ := przBucket(t, fx)
	puts := bucket.puts
	t0 := przClock(fx, time.Now())
	v := pzGet(t, fx, token).ProcessSizePublication
	if v == nil || v.State != string(psStateDropped) || !v.DetectedAt.Equal(t0) || !slices.Equal(v.Missing, []string{"sidekiq"}) || v.Confirmed {
		t.Fatalf("GET publication = %+v; want dropped at %s without sidekiq", v, t0)
	}
	st := pzRead(t, fx)
	przWant(t, "the GET", st, psStateDropped, 1, t0, false)
	if _, now, _ := przBucket(t, fx); !bytes.Equal(now, wire) || bucket.puts != puts || st.revision != 1 || len(przAudits(t, fx)) != 0 {
		t.Fatalf("the GET wrote: puts %d -> %d, %+v", puts, bucket.puts, st)
	}
	przClock(fx, t0.Add(time.Hour))
	if v = pzGet(t, fx, token).ProcessSizePublication; v == nil || v.State != string(psStateDropped) || !v.DetectedAt.Equal(t0) {
		t.Fatalf("a later GET = %+v; want the first detection time", v)
	}
	// The pass then repairs it, dated by the GET that found it.
	przPass(fx)
	przWant(t, "the pass", pzRead(t, fx), psStateRepaired, 1, t0, true)
}

// TestRecreatedAppDoesNotInheritSizes: shop is purged and created again
// while its old policy object is still in the bucket. The new app has no
// process size, and the pass removes the old one from the policy and
// records it as a removal, not as the new app's size.
func TestRecreatedAppDoesNotInheritSizes(t *testing.T) {
	fx, _, _ := przPublished(t, "code-prz-recreated")
	if err := fx.st.TrashAppRow(OpsAccountID, "shop", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.PurgeAppRow(OpsAccountID, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	przPass(fx)
	st := pzRead(t, fx)
	if len(st.table) != 0 || len(st.published) != 0 || !st.object || st.pub.State != psStateRemoved || !slices.Equal(st.pub.Removed, []string{"sidekiq=12g"}) {
		t.Fatalf("the recreated app after a pass: %+v; want no size, in the table or the policy", st)
	}
}

// TestRenamedAppKeepsItsSizes: the store's rename keeps the lifetime, so
// the app's sizes follow it: a policy write under the new name publishes
// them, and the pass keeps them.
func TestRenamedAppKeepsItsSizes(t *testing.T) {
	fx, token, _ := przPublished(t, "code-prz-renamed")
	if _, err := fx.st.db.Exec(`UPDATE apps SET claimed_source = '' WHERE account_id = ? AND app = 'shop'`, OpsAccountID); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.RenameAppIn(OpsAccountID, "shop", "store"); err != nil {
		t.Fatal(err)
	}
	code, _, out := policyReq(t, fx, http.MethodPut, "store", token, `{"egress_allow":["10.0.5.20"]}`, policyCreate)
	if code != http.StatusOK {
		t.Fatalf("the PUT under the new name = %d %s", code, out)
	}
	stored := func() apppolicy.Policy {
		t.Helper()
		p, _, _, err := apppolicy.GetForUpdate(context.Background(), fx.rel, fx.pub, fx.sqid, "store")
		if err != nil {
			t.Fatal(err)
		}
		return *p
	}
	if got := stored(); !maps.Equal(got.ProcessSizes, przSidekiq) {
		t.Fatalf("the renamed app's policy = %+v; want its sizes", got)
	}
	przPass(fx)
	przPass(fx)
	life, sizes, err := fx.st.AppProcessSizes(context.Background(), OpsAccountID, "store")
	if err != nil || !maps.Equal(sizes, przSidekiq) {
		t.Fatalf("the renamed app's table = %v, %v", sizes, err)
	}
	pub, err := fx.st.ProcessSizePublication(context.Background(), life)
	if got := stored(); err != nil || !maps.Equal(got.ProcessSizes, przSidekiq) || got.Revision != 1 || pub.State != psStatePublished {
		t.Fatalf("after two passes: policy %+v, publication %+v (%v)", got, pub, err)
	}
}

// TestOlderWriterLeaseDefersRepair: while another console holds the policy
// writer lease the pass repairs nothing; a GET finds the drop and stores
// it; once this console holds the lease the pass repairs it, dated by the
// GET.
func TestOlderWriterLeaseDefersRepair(t *testing.T) {
	fx, token, bucket := przPublished(t, "code-prz-lease")
	przOlderWrite(t, fx, nil)
	leaser := &fakePolicyLeaser{err: fmt.Errorf("acquire lease: %w", &lease.HeldError{Owner: "console-b:4242", ExpiresAt: time.Now().Add(10 * time.Minute)})}
	fx.srv.cfg.Bucket, fx.srv.cfg.PolicyLease = "deploy", leaser.leaser
	t0 := przClock(fx, time.Now())
	puts := bucket.puts
	przPass(fx)
	st := pzRead(t, fx)
	przWant(t, "a pass without the lease", st, psStatePublished, 1, time.Time{}, true)
	if bucket.puts != puts || st.revision != 2 || len(st.published) != 0 {
		t.Fatalf("a pass without the lease wrote: puts %d -> %d, %+v", puts, bucket.puts, st)
	}
	if v := pzGet(t, fx, token).ProcessSizePublication; v == nil || v.State != string(psStateDropped) || !v.DetectedAt.Equal(t0) {
		t.Fatalf("GET publication = %+v; want dropped at %s", v, t0)
	}
	przPass(fx)
	if st = pzRead(t, fx); bucket.puts != puts || st.pub.State != psStateDropped || len(przAudits(t, fx)) != 0 {
		t.Fatalf("a second pass without the lease: puts %d -> %d, %+v", puts, bucket.puts, st)
	}
	leaser.mu.Lock()
	leaser.err = nil
	leaser.mu.Unlock()
	przClock(fx, t0.Add(time.Hour))
	przPass(fx)
	st = pzRead(t, fx)
	przWant(t, "a pass with the lease", st, psStateRepaired, 3, t0, true)
	if !maps.Equal(st.published, przSidekiq) || !slices.Equal(przAudits(t, fx), []string{przC28("sidekiq 12g", 3)}) {
		t.Fatalf("after the pass with the lease: %+v, audits %q", st, przAudits(t, fx))
	}
}

// TestStatusReportsEachPublicationState: the status layout reply carries
// the app's view in owed, dropped, repair-pending, repaired and removed,
// and nothing for published.
func TestStatusReportsEachPublicationState(t *testing.T) {
	fx, token := pzReadyWorld(t, "code-prz-status")
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	life := mustLife(t, fx.st, OpsAccountID, "shop").Lifetime
	detected, confirmed := time.Unix(1_800_000_000, 0), time.Unix(1_800_000_600, 0)
	for _, pub := range []psPublication{
		{State: psStateOwed, Revision: 4, Absent: true},
		{State: psStatePublished, Revision: 4, ConfirmedAt: confirmed},
		{State: psStateDropped, Revision: 4, DetectedAt: detected, Missing: []string{"sidekiq"}},
		{State: psStateRepairPending, Revision: 5, DetectedAt: detected, Missing: []string{"sidekiq"}},
		{State: psStateRepaired, Revision: 5, DetectedAt: detected, ConfirmedAt: confirmed, Missing: []string{"sidekiq"}},
		{State: psStateRemoved, Revision: 6, DetectedAt: detected, Removed: []string{"sidekiq=12g"}},
		{State: psStateRemoved, Revision: 6, DetectedAt: detected, ConfirmedAt: confirmed, Removed: []string{"sidekiq=12g"}},
	} {
		was, err := fx.st.ProcessSizePublication(ctx, life)
		if err != nil {
			t.Fatal(err)
		}
		if swapped, err := fx.st.CompareAndSetProcessSizePublication(ctx, life, was, pub); err != nil || !swapped {
			t.Fatalf("store %s: %v, %v", pub.State, swapped, err)
		}
		rows, has := przLayoutPublications(t, fx, token)
		if pub.State == psStatePublished {
			if has || len(rows) != 0 {
				t.Fatalf("published: the status reply carries %+v", rows)
			}
			continue
		}
		want := processSizePublicationRow{Account: fx.sqid, App: "shop", processSizePublicationView: *pub.view()}
		if len(rows) != 1 || !bytes.Equal(mustJSON(t, rows[0]), mustJSON(t, want)) {
			t.Fatalf("%s: the status reply carries %s; want %s", pub.State, mustJSON(t, rows), mustJSON(t, want))
		}
	}
	// A trashed app's state is not shown.
	if err := fx.st.TrashAppRow(OpsAccountID, "shop", time.Now()); err != nil {
		t.Fatal(err)
	}
	if rows, has := przLayoutPublications(t, fx, token); has || len(rows) != 0 {
		t.Fatalf("a trashed app: the status reply carries %+v", rows)
	}
}

// TestResignAfterAFailedSetPublishesNoEntry is the re-sign's half of
// TestProcessSizeSignFailureLeavesNothing and
// TestProcessSizeRecordFailureLeavesNothing (ruling C13): after a set that
// failed at its signature or in its transaction, a pass publishes the
// policy without the entry.
func TestResignAfterAFailedSetPublishesNoEntry(t *testing.T) {
	t.Run("sign", func(t *testing.T) {
		fx, token, _ := przWorld(t, "code-prz-sign")
		stale := map[string]string{"old-a": "4g", "old-b": "4g"}
		for w, size := range stale {
			pzSet(t, fx, w, size)
		}
		code, _, out := policyReq(t, fx, http.MethodPut, "shop", token, `{"default_size":"standard"}`, policyCreate)
		if code != http.StatusOK {
			t.Fatalf("the PUT = %d %s", code, out)
		}
		// An entry under a reserved name validates in no policy, so the
		// set cannot be signed. It is taken out again before the pass.
		pzSet(t, fx, "seed", "4g")
		code, out = pzDoor(t, fx, token, "sidekiq", "12g")
		fsWant(t, "a set that cannot be signed", code, out, http.StatusServiceUnavailable, policyRecordFailedMsg)
		pzSet(t, fx, "seed", "")
		przPass(fx)
		st := pzRead(t, fx)
		if !maps.Equal(st.published, stale) || !maps.Equal(st.table, stale) || st.revision != 1 || st.pub.State != psStatePublished || len(st.audits) != 0 || len(przAudits(t, fx)) != 0 {
			t.Fatalf("after the pass: %+v; want the policy as it was, without sidekiq", st)
		}
	})
	t.Run("record", func(t *testing.T) {
		fx, token, _ := przWorld(t, "code-prz-record-set")
		code, _, out := policyReq(t, fx, http.MethodPut, "shop", token, `{"default_size":"standard"}`, policyCreate)
		if code != http.StatusOK {
			t.Fatalf("the PUT = %d %s", code, out)
		}
		drop := przTrigger(t, fx, "prz_no_revision", "BEFORE UPDATE OF revision ON app_policy_revisions")
		code, out = pzDoor(t, fx, token, "sidekiq", "12g")
		drop()
		fsWant(t, "a set whose transaction fails", code, out, http.StatusServiceUnavailable, policyRecordFailedMsg)
		przPass(fx)
		st := pzRead(t, fx)
		got, _, _ := przBucket(t, fx)
		if len(st.published) != 0 || len(st.table) != 0 || st.revision != 1 || got.Revision != 1 || got.DefaultSize != "standard" ||
			st.pub.State != psStateNone || len(st.audits) != 0 || st.obligation[0] || st.floorKey {
			t.Fatalf("after the pass: bucket %+v, %+v; want the policy as it was, without sidekiq", got, st)
		}
	})
}

// TestResignNeverCreatesAnOwedObject is the re-sign's half of
// TestFirstPublicationFailsWithNoObject (ruling C13, call 14): a first
// publication that failed with no object stays owed and absent through
// every pass, which creates nothing; the operator's command publishes it.
func TestResignNeverCreatesAnOwedObject(t *testing.T) {
	fx, token, bucket := przWorld(t, "code-prz-absent")
	bucket.set(true, false)
	code, out := pzDoor(t, fx, token, "sidekiq", "12g")
	fsWant(t, "a first publication that fails", code, out, http.StatusBadGateway, policyUnpublishedMsg)
	bucket.set(false, false)
	policyPuts := bucket.policyPuts
	for range 2 {
		przPass(fx)
		st := pzRead(t, fx)
		przWant(t, "a pass over no object", st, psStateOwed, 1, time.Time{}, false)
		if !st.pub.Absent || st.object || bucket.policyPuts != policyPuts {
			t.Fatalf("a pass over no object: %+v, policy puts %d -> %d; want owed, absent and nothing created", st, policyPuts, bucket.policyPuts)
		}
	}
	if _, _, err := fx.rel.Get(context.Background(), apppolicy.Key(fx.sqid, "shop")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the policy object after the passes: %v; want none", err)
	}
	if v := pzGet(t, fx, token).ProcessSizePublication; v == nil || v.State != string(psStateOwed) || !v.Absent {
		t.Fatalf("GET publication = %+v; want owed and absent", v)
	}
	pzDoorOK(t, fx, token, "sidekiq", "12g")
	st := pzRead(t, fx)
	przWant(t, "the same command again", st, psStatePublished, 1, time.Time{}, true)
	if !maps.Equal(st.published, przSidekiq) || st.pub.Absent {
		t.Fatalf("after the same command again: %+v", st)
	}
}

// TestFirstProcessSizeIsAnnouncedOnce (Task 14 review): first_process_size
// is on the first 200 after the floor obligation is confirmed, whichever
// call confirmed it, and on no reply after that.
func TestFirstProcessSizeIsAnnouncedOnce(t *testing.T) {
	// The first set confirms the obligation and then fails to publish; the
	// retry takes the owed branch and still carries the notice.
	t.Run("confirmed by a call that failed", func(t *testing.T) {
		fx, token, bucket := przWorld(t, "code-prz-first-door")
		bucket.set(true, false)
		code, out := pzDoor(t, fx, token, "sidekiq", "12g")
		fsWant(t, "a first set whose publish fails", code, out, http.StatusBadGateway, policyUnpublishedMsg)
		if st := pzRead(t, fx); st.obligation != [2]bool{true, true} || !st.floorKey {
			t.Fatalf("after the failed publish: %+v; want the obligation confirmed", st)
		}
		bucket.set(false, false)
		if r := pzDoorOK(t, fx, token, "sidekiq", "12g"); !r.FirstProcessSize {
			t.Fatal("the retry's 200 does not carry first_process_size")
		}
		if r := pzDoorOK(t, fx, token, "sidekiq", "12g"); r.FirstProcessSize {
			t.Fatal("a third call carries first_process_size again")
		}
		if r := pzDoorOK(t, fx, token, "mail-jobs", "8g"); r.FirstProcessSize {
			t.Fatal("a later set carries first_process_size again")
		}
	})
	t.Run("confirmed by the re-sign", func(t *testing.T) {
		fx, token, bucket := przWorld(t, "code-prz-first-pass")
		bucket.set(false, true)
		code, out := pzDoor(t, fx, token, "sidekiq", "12g")
		fsWant(t, "a first set whose floor put fails", code, out, http.StatusServiceUnavailable, pzC40)
		bucket.set(false, false)
		przPass(fx)
		if st := pzRead(t, fx); st.obligation != [2]bool{true, true} {
			t.Fatalf("after the pass: %+v; want the obligation confirmed", st)
		}
		if r := pzDoorOK(t, fx, token, "sidekiq", "12g"); !r.FirstProcessSize {
			t.Fatal("the door's first 200 after the re-sign confirmed does not carry first_process_size")
		}
		if r := pzDoorOK(t, fx, token, "sidekiq", "12g"); r.FirstProcessSize {
			t.Fatal("the next call carries first_process_size again")
		}
	})
	// The marker is the store's, so a restart does not announce again.
	t.Run("the store keeps it", func(t *testing.T) {
		st := openTestStore(t)
		ctx := context.Background()
		now := time.Now()
		if first, err := st.AnnounceFloorObligation(ctx, now); err != nil || first {
			t.Fatalf("announce with no obligation = %v, %v", first, err)
		}
		if err := psInTx(t, st, func(tx *sql.Tx) error { return ensureFloorObligationTx(ctx, tx, now) }); err != nil {
			t.Fatal(err)
		}
		if first, err := st.AnnounceFloorObligation(ctx, now); err != nil || first {
			t.Fatalf("announce before the confirmation = %v, %v", first, err)
		}
		if _, err := st.ConfirmFloorObligation(ctx, now); err != nil {
			t.Fatal(err)
		}
		for i, want := range []bool{true, false, false} {
			if first, err := st.AnnounceFloorObligation(ctx, now); err != nil || first != want {
				t.Fatalf("announce %d = %v, %v; want %v", i, first, err, want)
			}
		}
		// The migration is additive and safe to run again.
		if err := st.migrateProcessSizes(); err != nil {
			t.Fatal(err)
		}
		if first, err := st.AnnounceFloorObligation(ctx, now); err != nil || first {
			t.Fatalf("announce after a second migration = %v, %v", first, err)
		}
	})
}

// TestGatedConsoleLeavesProcessSizeRowsAlone (controller ruling 6): a
// console under host claims does not act on process-size rows left from
// before claims were armed. Its pass and its GET do not repair, republish
// at a new revision or change the state.
func TestGatedConsoleLeavesProcessSizeRowsAlone(t *testing.T) {
	t.Run("host claims", func(t *testing.T) {
		fx, token, _ := przPublished(t, "code-prz-claims")
		przBucketOnlyDrop(t, fx)
		ctx := context.Background()
		acct := pzAccount(t, fx)
		// What any other console's GET and pass would act on: a drop.
		read, err := fx.srv.readPolicyBase(ctx, acct, "shop", fx.srv.policyReadHolding(), false)
		if err != nil {
			t.Fatal(err)
		}
		if ev := processSizeObservation(przSidekiq, policyRecorded(read), read.bucket, read.etag != "", policyLanded(read), time.Now()); ev.Kind != psSeenBucketDiffers {
			t.Fatalf("the read's observation = %+v; want a bucket that differs", ev)
		}
		before := pzRead(t, fx)

		fx.srv.cfg.HostClaim = true
		if seen, _ := fx.srv.processSizeSeenBefore(ctx, acct, "shop"); seen.lifetime != "" {
			t.Fatalf("a host-claim console's GET read the rows: %+v", seen)
		}
		seenAgain, _ := fx.srv.processSizeSeenBefore(ctx, acct, "shop")
		fx.srv.processSizeObserveRead(ctx, acct, "shop", seenAgain, read)
		if obs, err := fx.srv.resignProcessSizeObservation(ctx, acct, "shop", read); err != nil || obs.tracked || len(obs.actions) != 0 {
			t.Fatalf("a host-claim console's pass tracks the app: %+v, %v", obs, err)
		}
		przPass(fx)
		fx.srv.cfg.HostClaim = false

		after := pzRead(t, fx)
		if !psSame(after.pub, before.pub) || after.pub.State != psStatePublished || after.revision != 1 || !maps.Equal(after.table, before.table) ||
			len(przAudits(t, fx)) != 0 {
			t.Fatalf("a host-claim console changed the rows: %+v -> %+v, audits %q", before, after, przAudits(t, fx))
		}
		// With claims off again the same read is a drop.
		if v := pzGet(t, fx, token).ProcessSizePublication; v == nil || v.State != string(psStateDropped) {
			t.Fatalf("GET publication with claims off = %+v; want dropped", v)
		}
	})
	t.Run("the gated store", func(t *testing.T) {
		st := openGatedStore(t)
		s := &Server{store: st, cfg: Config{Releases: release.NewDirStore(t.TempDir())}}
		if !s.processSizesIgnored() {
			t.Fatal("a console on a gated store does not ignore process sizes")
		}
		boot := st.bootDB()
		for _, stmt := range []string{
			`INSERT INTO app_process_sizes (lifetime, process, size, set_at, set_by) VALUES ('life-1', 'sidekiq', '12g', 1, 'op@example.com')`,
			`INSERT INTO app_process_size_publication (lifetime, state, revision, confirmed_at) VALUES ('life-1', 'published', 4, 1)`,
		} {
			if _, err := boot.Exec(stmt); err != nil {
				t.Fatal(err)
			}
		}
		rows := func() string {
			var sizes, states int
			var state string
			var rev int64
			if err := boot.QueryRow(`SELECT (SELECT COUNT(*) FROM app_process_sizes), (SELECT COUNT(*) FROM app_process_size_publication),
state, revision FROM app_process_size_publication WHERE lifetime = 'life-1'`).Scan(&sizes, &states, &state, &rev); err != nil {
				t.Fatal(err)
			}
			return fmt.Sprintf("%d sizes, %d states, %s at %d", sizes, states, state, rev)
		}
		before := rows()
		ctx := context.Background()
		acct := &Account{ID: OpsAccountID, Sqid: "bab"}
		// A read that would be a drop on any other console.
		recorded := apppolicy.Policy{V: 1, Account: "bab", App: "shop", Revision: 4, ProcessSizes: maps.Clone(przSidekiq)}
		bucket := recorded
		bucket.ProcessSizes = nil
		read := policyBaseRead{base: recorded, etag: `"e1"`, next: 5, row: AppPolicyRow{AccountID: OpsAccountID, App: "shop", Revision: 4}, bucket: &bucket}
		if sizes, lifetime, err := s.policyProcessSizes(ctx, acct, "shop"); err != nil || sizes != nil || lifetime != "" {
			t.Fatalf("the sizes a gated console publishes = %v, %q, %v; want none", sizes, lifetime, err)
		}
		if seen, _ := s.processSizeSeenBefore(ctx, acct, "shop"); seen.lifetime != "" {
			t.Fatalf("a gated console's GET read the rows: %+v", seen)
		}
		seenAgain, _ := s.processSizeSeenBefore(ctx, acct, "shop")
		s.processSizeObserveRead(ctx, acct, "shop", seenAgain, read)
		if obs, err := s.resignProcessSizeObservation(ctx, acct, "shop", read); err != nil || obs.tracked {
			t.Fatalf("a gated console's pass tracks the app: %+v", obs)
		}
		if after := rows(); after != before {
			t.Fatalf("a gated console changed the rows: %s -> %s", before, after)
		}
	})
}

// ---- fix round 1 (Review D) -------------------------------------------------

// TestGetReadsTheStateBeforeTheTable (I-1): the GET reads the publication
// state and then the table. A door clear that commits between the two
// reads moves the state, so the GET, whichever wanted set it then holds,
// stores nothing and answers the stored state: never a drop of a size the
// operator cleared.
func TestGetReadsTheStateBeforeTheTable(t *testing.T) {
	fx, token, _ := przPublished(t, "code-prz-get-order")
	var ran atomic.Bool
	var doorCode int
	var doorOut string
	fx.srv.processSizeHooks.getStateRead = func(string, string) {
		if ran.CompareAndSwap(false, true) {
			doorCode, doorOut = pzDoor(t, fx, token, "sidekiq", "")
		}
	}
	reply := pzGet(t, fx, token)
	fx.srv.processSizeHooks.getStateRead = nil
	if doorCode != http.StatusOK {
		t.Fatalf("the clear between the GET's reads = %d %s", doorCode, doorOut)
	}
	st := pzRead(t, fx)
	przWant(t, "after the GET", st, psStatePublished, 2, time.Time{}, true)
	if len(st.pub.Missing) != 0 || len(st.table) != 0 || len(st.published) != 0 || reply.ProcessSizePublication != nil {
		t.Fatalf("after the GET: %+v, reply publication %+v; want the door's published state", st, reply.ProcessSizePublication)
	}
	// A pass after it has nothing to repair.
	przPass(fx)
	if st = pzRead(t, fx); st.pub.State != psStatePublished || st.revision != 2 || len(przAudits(t, fx)) != 0 {
		t.Fatalf("a pass after the GET: %+v, audits %q", st, przAudits(t, fx))
	}
}

// TestDoorRecordsRemovedProcessSizes (I-2): the console's database is from
// before the set, and a re-sign has adopted the bucket's record with
// sidekiq=12g (the door itself never adopts one, ruling F3) while its
// table is empty, and has not yet repaired it. Setting mail-jobs builds on
// that record, publishes the table's set, ends removed naming sidekiq, and
// writes PZ-38 beside the door's own row, both in the door's transaction.
func TestDoorRecordsRemovedProcessSizes(t *testing.T) {
	restored := func(t *testing.T, code string) (*consoleFixture, string) {
		t.Helper()
		fx, token, _ := przWorld(t, code)
		putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "standard", ProcessSizes: maps.Clone(przSidekiq)})
		_, wire, etag := przBucket(t, fx)
		if err := fx.st.AdoptAppPolicyContext(context.Background(), OpsAccountID, "shop", 1, wire, etag); err != nil {
			t.Fatal(err)
		}
		return fx, token
	}
	t.Run("another worker is set", func(t *testing.T) {
		fx, token := restored(t, "code-prz-door-removed")
		t0 := przClock(fx, time.Now())
		pzDoorOK(t, fx, token, "mail-jobs", "8g")
		st := pzRead(t, fx)
		przWant(t, "the set", st, psStateRemoved, 2, t0, true)
		want := map[string]string{"mail-jobs": "8g"}
		if !maps.Equal(st.table, want) || !maps.Equal(st.published, want) || st.revision != 2 || !slices.Equal(st.pub.Removed, []string{"sidekiq=12g"}) {
			t.Fatalf("after the set: %+v", st)
		}
		if !slices.Equal(przAudits(t, fx), []string{przC38("sidekiq 12g", 2)}) || !slices.Equal(st.audits, []string{pzC44("mail-jobs", "none", "8g")}) {
			t.Fatalf("audit rows: removal %q, door %q", przAudits(t, fx), st.audits)
		}
	})
	t.Run("the transaction fails", func(t *testing.T) {
		fx, token := restored(t, "code-prz-door-removed-tx")
		var drop func()
		fx.srv.processSizeHooks.doorBeforeRecord = func(string, string) {
			drop = przTrigger(t, fx, "prz_no_revision", "BEFORE UPDATE OF revision ON app_policy_revisions")
		}
		code, out := pzDoor(t, fx, token, "mail-jobs", "8g")
		fx.srv.processSizeHooks.doorBeforeRecord = nil
		drop()
		fsWant(t, "a set whose transaction fails", code, out, http.StatusServiceUnavailable, policyRecordFailedMsg)
		st := pzRead(t, fx)
		// Nothing recorded: the adopted revision stands as it was.
		if len(przAudits(t, fx)) != 0 || len(st.audits) != 0 || len(st.table) != 0 || st.pub.State != psStateNone || st.revision != 1 ||
			!maps.Equal(st.published, przSidekiq) {
			t.Fatalf("the failed set left something behind: %+v, removal audits %q", st, przAudits(t, fx))
		}
	})
	// The entry the base carries is the one being set: nothing is removed.
	t.Run("the same worker is set", func(t *testing.T) {
		fx, token := restored(t, "code-prz-door-same")
		pzDoorOK(t, fx, token, "sidekiq", "12g")
		st := pzRead(t, fx)
		przWant(t, "the set", st, psStatePublished, 2, time.Time{}, true)
		if len(przAudits(t, fx)) != 0 || !maps.Equal(st.published, przSidekiq) || len(st.audits) != 1 {
			t.Fatalf("after the set: %+v, removal audits %q", st, przAudits(t, fx))
		}
	})
}

// TestAClearDoesNotUseUpTheFirstUseNotice (M-1): first_process_size goes
// with a set. A clear that is the first 200 after the confirmation does
// not carry it and leaves the marker for the next set.
func TestAClearDoesNotUseUpTheFirstUseNotice(t *testing.T) {
	fx, token, bucket := przWorld(t, "code-prz-first-clear")
	announced := func() int64 {
		t.Helper()
		var at int64
		if err := fx.st.db.QueryRow(`SELECT announced_at FROM console_obligations WHERE name = ?`, processSizesFloorObligation).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	bucket.set(true, false)
	code, out := pzDoor(t, fx, token, "sidekiq", "12g")
	fsWant(t, "a first set whose publish fails", code, out, http.StatusBadGateway, policyUnpublishedMsg)
	bucket.set(false, false)
	if st := pzRead(t, fx); st.obligation != [2]bool{true, true} || announced() != 0 {
		t.Fatalf("after the failed publish: %+v, announced %d", st, announced())
	}
	for _, what := range []string{"a clear", "a clear of nothing"} {
		if r := pzDoorOK(t, fx, token, "sidekiq", ""); r.FirstProcessSize || announced() != 0 {
			t.Fatalf("%s: first %v, announced %d; want neither", what, r.FirstProcessSize, announced())
		}
	}
	if r := pzDoorOK(t, fx, token, "sidekiq", "12g"); !r.FirstProcessSize || announced() == 0 {
		t.Fatalf("the next set: first %v, announced %d", r.FirstProcessSize, announced())
	}
	if r := pzDoorOK(t, fx, token, "mail-jobs", "8g"); r.FirstProcessSize {
		t.Fatal("a later set carries first_process_size again")
	}
}

// TestResignReturnsAFailedSyncedMark (review item 6): a synced mark that
// fails is the app's re-sign failure, for an app with a process size as
// for one without, so the pass reports both as failed jobs.
func TestResignReturnsAFailedSyncedMark(t *testing.T) {
	fx, token, _ := przPublished(t, "code-prz-mark")
	if _, err := fx.st.CreateAppIn(OpsAccountID, "blog", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	code, _, out := policyReq(t, fx, http.MethodPut, "blog", token, `{"default_size":"standard"}`, policyCreate)
	if code != http.StatusOK {
		t.Fatalf("blog's PUT = %d %s", code, out)
	}
	ctx := context.Background()
	acct := pzAccount(t, fx)
	hold, ref := fx.srv.policyWriter(ctx)
	if ref != nil {
		t.Fatal(ref.Msg)
	}
	drop := przTrigger(t, fx, "prz_no_sync", "BEFORE UPDATE OF synced_etag ON app_policy_revisions")
	sized := fx.srv.resignAppPolicy(ctx, acct, "shop", hold)
	plain := fx.srv.resignAppPolicy(ctx, acct, "blog", hold)
	drop()
	const want = "mark re-signed revision 1 published: "
	if sized == nil || plain == nil || !strings.HasPrefix(sized.Error(), want) || !strings.HasPrefix(plain.Error(), want) {
		t.Fatalf("re-sign with a failing mark: sized %v, plain %v; want both to fail with %q", sized, plain, want)
	}
	// The state did not move, and the next pass marks it.
	przWant(t, "after the failed mark", pzRead(t, fx), psStatePublished, 1, time.Time{}, true)
	if err := fx.srv.resignAppPolicy(ctx, acct, "shop", hold); err != nil {
		t.Fatalf("the next re-sign: %v", err)
	}
	if row, err := fx.st.AppPolicyRecordContext(ctx, OpsAccountID, "shop"); err != nil || row.Pending {
		t.Fatalf("the row after the next re-sign = %+v, %v", row, err)
	}
}

// TestGatedConsolePutCarriesTheRecordedSizes (M-2): a policy write on a
// console that ignores process sizes carries the sizes the recorded policy
// has, unchanged, as its re-sign does. It does not read the table, strips
// nothing, and writes no state and no removal audit.
func TestGatedConsolePutCarriesTheRecordedSizes(t *testing.T) {
	t.Run("host claims", func(t *testing.T) {
		fx, _, _ := przPublished(t, "code-prz-claims-put")
		// The table no longer holds the size the recorded policy carries.
		pzSet(t, fx, "sidekiq", "")
		ctx := context.Background()
		acct := pzAccount(t, fx)
		hold, ref := fx.srv.policyWriter(ctx)
		if ref != nil {
			t.Fatal(ref.Msg)
		}
		p, _, etag := przBucket(t, fx)
		p.EgressAllow = []string{"10.0.5.20"}
		before := pzRead(t, fx)

		fx.srv.cfg.HostClaim = true
		_, _, ref = fx.srv.writePolicy(ctx, acct, "shop", "paul@keymail.dev", hold, p, 2, etag, "egress allow: none -> 10.0.5.20 (cli)", true)
		fx.srv.cfg.HostClaim = false
		if ref != nil {
			t.Fatalf("the write under host claims = %d %s", ref.Status, ref.Msg)
		}
		after := pzRead(t, fx)
		got, _, _ := przBucket(t, fx)
		if got.Revision != 2 || !maps.Equal(got.ProcessSizes, przSidekiq) || !slices.Equal(got.EgressAllow, []string{"10.0.5.20"}) ||
			!psSame(after.pub, before.pub) || len(przAudits(t, fx)) != 0 || len(after.table) != 0 {
			t.Fatalf("after the write: bucket %+v, state %+v -> %+v, removal audits %q", got, before.pub, after.pub, przAudits(t, fx))
		}
	})
	t.Run("the gated store", func(t *testing.T) {
		st := openGatedStore(t)
		s := &Server{store: st, cfg: Config{Releases: release.NewDirStore(t.TempDir())}}
		boot := st.bootDB()
		if _, err := boot.Exec(`INSERT INTO app_process_size_publication (lifetime, state, revision, confirmed_at) VALUES ('life-1', 'published', 4, 1)`); err != nil {
			t.Fatal(err)
		}
		acct := &Account{ID: OpsAccountID, Sqid: "bab"}
		sizes, lifetime, tracked, err := s.writePolicyProcessSizes(context.Background(), acct, "shop", przSidekiq, true)
		if err != nil || !maps.Equal(sizes, przSidekiq) || lifetime != "" || tracked {
			t.Fatalf("a gated console's write publishes %v (lifetime %q, tracked %v, %v); want the recorded sizes, untracked", sizes, lifetime, tracked, err)
		}
		if sizes, _, tracked, err = s.writePolicyProcessSizes(context.Background(), acct, "shop", nil, true); err != nil || sizes != nil || tracked {
			t.Fatalf("a gated console's write of a plain policy publishes %v (tracked %v, %v)", sizes, tracked, err)
		}
		var state string
		var rev, n int64
		if err := boot.QueryRow(`SELECT state, revision, (SELECT COUNT(*) FROM app_process_size_publication) FROM app_process_size_publication WHERE lifetime = 'life-1'`).Scan(&state, &rev, &n); err != nil ||
			state != "published" || rev != 4 || n != 1 {
			t.Fatalf("the gated store's rows changed: %s at %d, %d rows (%v)", state, rev, n, err)
		}
	})
}
