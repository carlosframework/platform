package console

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// Reviews C and D, round 4 (#1743): the P1 Paul ruled on as "B" (a work
// list entry per enqueue, so a pass's cleanup never drops a newer PZ-59
// refusal's request), Review C's P2 (a failed marker lookup) and its P3
// (the instances list's log label), over the worlds of
// processsize_fixr2_test.go and processsize_fixr3_test.go.

// ---- Paul B: once the door returns PZ-59, a later pass adopts ----------------

// pzr4Refused is pzReadyWorld after a pass has listed the bucket in this
// writer holding, with shop's verified revision 1 then put in the bucket
// alone (no row) and refused at the door with PZ-59. It returns the
// object's bytes.
func pzr4Refused(t *testing.T, code string) (*consoleFixture, string, []byte) {
	t.Helper()
	fx, token := pzReadyWorld(t, code)
	pzrPass(t, fx, "the pass that lists")
	putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "standard"})
	_, wire, _ := przBucket(t, fx)
	pzr4DoorRefused(t, fx, token, "the door with a bucket-only object")
	if row := pzrRow(t, fx); row.Revision != 0 {
		t.Fatalf("the world: shop's row %+v; want none", row)
	}
	return fx, token, wire
}

// pzr4DoorRefused sends sidekiq=12g to the door, which must answer PZ-59.
func pzr4DoorRefused(t *testing.T, fx *consoleFixture, token, what string) {
	t.Helper()
	code, out := pzDoor(t, fx, token, "sidekiq", "12g")
	fsWant(t, what, code, out, http.StatusConflict, pzFill(processSizeMovedMsg, "{app}", "shop"))
}

// TestPassCleanupKeepsANewerRefusal (Review C R4 #1, Review D R4 #1, Paul's
// ruling B): shop is on the pass's work list (a PZ-59 refusal), and its
// object is gone when the pass reads it. The pass is paused after it
// processed shop and before its cleanup. The object comes back and the
// door refuses again with PZ-59, which queues shop again. The pass is
// released, and the next pass, which lists nothing in this holding,
// adopts the restored revision with no further request to the door.
func TestPassCleanupKeepsANewerRefusal(t *testing.T) {
	fx, token, wire := pzr4Refused(t, "code-pzr4-cleanup")
	if err := fx.rel.Delete(context.Background(), apppolicy.Key(fx.sqid, "shop")); err != nil {
		t.Fatal(err)
	}

	reached, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	fx.srv.policyBeforeForget = func(sqid, app string) {
		if sqid == fx.sqid && app == "shop" {
			once.Do(func() {
				close(reached)
				<-release
			})
		}
	}
	ctx, run := jobCtx()
	passed := make(chan struct{})
	go func() {
		defer close(passed)
		fx.srv.resignAppPolicies(ctx)
	}()
	<-reached // the pass found shop's object absent and is about to clean up
	if row := pzrRow(t, fx); row.Revision != 0 {
		t.Fatalf("the paused pass recorded a row: %+v", row)
	}
	putAtKey(t, fx.rel, fx.sqid, "shop", wire)
	pzr4DoorRefused(t, fx, token, "the door with the object restored")
	close(release)
	<-passed
	fx.srv.policyBeforeForget = nil
	if run.err != nil {
		t.Fatalf("the paused pass failed: %v", run.err)
	}

	// The decisive step: no request to the door between here and the
	// adoption.
	pzrPass(t, fx, "the pass after the second refusal")
	if row := pzrRow(t, fx); row.Revision != 1 {
		t.Fatalf("after the next pass: shop's row is at revision %d; want the restored 1 adopted without another request", row.Revision)
	}
	fx.srv.policyStateMu.Lock()
	left := len(fx.srv.policyDiscovered)
	fx.srv.policyStateMu.Unlock()
	if left != 0 {
		t.Fatalf("after the adoption the work list holds %d entries; want none", left)
	}
}

// TestWorkListEntryIsTheGenerationTaken (Paul's ruling B, Astra): every
// enqueue takes a fresh generation, even for an app already queued, and a
// cleanup removes the entry only while it is still the generation the pass
// took. Every cleanup path (a row that carries the app, an account that is
// gone, a processed candidate) goes through forgetDiscoveredPolicy.
func TestWorkListEntryIsTheGenerationTaken(t *testing.T) {
	s := &Server{}
	s.queueDiscoveredPolicy("bab", "shop")
	first := s.policyDiscovered[[2]string{"bab", "shop"}]
	s.queueDiscoveredPolicy("bab", "shop")
	second := s.policyDiscovered[[2]string{"bab", "shop"}]
	if first == 0 || second <= first {
		t.Fatalf("generations %d then %d; want a fresh one on every enqueue", first, second)
	}
	s.forgetDiscoveredPolicy("bab", "shop", first)
	if got, ok := s.policyDiscovered[[2]string{"bab", "shop"}]; !ok || got != second {
		t.Fatalf("a cleanup of generation %d removed generation %d (left %d, %v)", first, second, got, ok)
	}
	s.forgetDiscoveredPolicy("bab", "shop", second)
	if _, ok := s.policyDiscovered[[2]string{"bab", "shop"}]; ok {
		t.Fatal("a cleanup of the current generation left the entry")
	}
}

// TestRefusalIsAdoptedAfterARestart (Paul's ruling B, Astra item 4): the
// work list is in memory, so a console that restarts after a PZ-59 loses
// it. A new console process on the same database and bucket lists the
// bucket on its first pass (policyResignCandidates: policyListedN starts at
// 0, which is no holding), finds shop's object with no row and adopts it.
func TestRefusalIsAdoptedAfterARestart(t *testing.T) {
	fx, _, _ := pzr4Refused(t, "code-pzr4-restart")
	restarted, err := NewServer(fx.srv.cfg, fx.st)
	if err != nil {
		t.Fatal(err)
	}
	if len(restarted.policyDiscovered) != 0 || restarted.policyListedN != 0 {
		t.Fatalf("a new console carries work: %v, listed in %d", restarted.policyDiscovered, restarted.policyListedN)
	}
	ctx, run := jobCtx()
	restarted.resignAppPolicies(ctx)
	if run.err != nil {
		t.Fatalf("the restarted console's first pass failed: %v", run.err)
	}
	if row := pzrRow(t, fx); row.Revision != 1 {
		t.Fatalf("after the restarted console's first pass: shop's row is at revision %d; want 1 adopted", row.Revision)
	}
}

// ---- Review C R4 #2: a failed marker lookup is not an untracked app ---------

// TestGetRefusesAFailedMarkerLookup (Review C R4 #2): a tracked app with an
// owed clear. The marker lookup fails and the policy read that follows
// succeeds (the table is back by the time the GET reads the bucket). The
// GET answers the policy-read 503, not a 200 without the publication
// state, and stores nothing. An app with no lifetime, and an untracked
// app read successfully, still observe nothing and no error.
func TestGetRefusesAFailedMarkerLookup(t *testing.T) {
	fx, token := pzrClearOwed(t, "code-pzr4-marker")
	before := pzRead(t, fx)
	back := pzrTablesAway(t, fx, "app_process_sizes_tracked")
	ds := fx.rel.(*deletableStore)
	ds.setGetHook(func(context.Context, string) error { back(); return nil })
	code, _, out := policyReq(t, fx, http.MethodGet, "shop", token, "", nil)
	ds.setGetHook(nil)
	back()
	fsWant(t, "a GET whose marker lookup failed", code, out, http.StatusServiceUnavailable, policyReadFailedMsg)
	if after := pzRead(t, fx); !psSame(after.pub, before.pub) || after.revision != before.revision {
		t.Fatalf("the refused GET changed the state: %+v; was %+v", after, before)
	}
	if v := pzGet(t, fx, token); v.ProcessSizePublication == nil || v.ProcessSizePublication.State != string(psStateOwed) {
		t.Fatalf("the GET with the marker readable = %+v; want owed", v.ProcessSizePublication)
	}

	acct := pzAccount(t, fx)
	ctx := context.Background()
	if seen, err := fx.srv.processSizeSeenBefore(ctx, acct, "no-such-app"); err != nil || seen.tracked || seen.lifetime != "" {
		t.Fatalf("an app with no lifetime: %+v, %v; want nothing observed and no error", seen, err)
	}
	if _, err := fx.st.CreateAppIn(OpsAccountID, "plain", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	if seen, err := fx.srv.processSizeSeenBefore(ctx, acct, "plain"); err != nil || seen.tracked || seen.lifetime != "" {
		t.Fatalf("an untracked app: %+v, %v; want nothing observed and no error", seen, err)
	}
}

// ---- Review C R4 #3, Review D R4 #2: the instances list's 502 label ----------

// pzr4FailRecordList fails the listing of shop's instance records.
type pzr4FailRecordList struct {
	release.Store
	prefix string
}

func (s pzr4FailRecordList) List(ctx context.Context, prefix string) ([]string, error) {
	if prefix == s.prefix {
		return nil, errors.New("injected record listing failure")
	}
	return s.Store.List(ctx, prefix)
}

// TestInstanceListFailureIsLoggedAsTheList (Review C R4 #3): a failed
// record listing is the instances list's 502, logged under the list's own
// label, not as a process-size failure.
func TestInstanceListFailureIsLoggedAsTheList(t *testing.T) {
	fx, token := pzReadyWorld(t, "code-pzr4-list-label")
	rel := fx.srv.cfg.Releases
	fx.srv.cfg.Releases = pzr4FailRecordList{Store: rel, prefix: provision.RecordsPrefix(fx.sqid, "shop")}
	logs := captureLog(t)
	code, body := getBearer(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/shop/instances", token)
	fx.srv.cfg.Releases = rel
	if code != http.StatusBadGateway {
		t.Fatalf("the list with its records unlistable = %d %s; want 502", code, body)
	}
	want := "console: api instances list " + fx.sqid + "/shop: injected record listing failure"
	if got := logs.String(); !strings.Contains(got, want) || strings.Contains(got, "process sizes") {
		t.Fatalf("the list's log %q; want %q and no process-size label", got, want)
	}
}
