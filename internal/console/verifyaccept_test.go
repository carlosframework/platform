package console

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/dbreads"
	"github.com/carlosframework/platform/internal/dbverify"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The acceptance rule's tests (member backups slice 2b, Task 3).

const (
	vaAccount = "bab"
	vaApp     = "shop"
	vaHost    = "shop.example.com"
	vaPrefix  = "instances/shop.example.com"
)

var (
	vaNow     = time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC)
	vaCreated = time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
)

// vaRecord is a sleeping instance in region, created at vaCreated.
func vaRecord(region string) provision.Record {
	yes := true
	return provision.Record{Schema: 1, Account: vaAccount, App: vaApp, Host: vaHost, Region: region,
		CreatedAt: vaCreated, Hibernate: &yes}
}

// vaIdentity is rec's identity computed here, not by verifyIdentityOf.
func vaIdentity(t *testing.T, rec provision.Record) dbverify.Identity {
	t.Helper()
	inc, err := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	return dbverify.Identity{Account: rec.Account, App: rec.App, Host: rec.Host, Region: rec.Region, Incarnation: inc}
}

// vaBox is a verdict for rec's current identity from box, bracket opened
// at bracket and reached a minute later, the box seen an hour before now.
func vaBox(t *testing.T, rec provision.Record, box, result string, bracket time.Time) boxVerdict {
	t.Helper()
	return boxVerdict{Box: box, LastSeen: vaNow.Add(-time.Hour), V: dbverify.Verdict{
		Result: result, Identity: vaIdentity(t, rec), Prefix: vaPrefix,
		BracketOpenedAt: bracket, VerifiedAt: bracket.Add(time.Minute)}}
}

// TestVerifyIdentityMatchesBracket: the console's identity of a record is
// the drill's bracket's, field for field, in a named region and in the home
// region, whose records keep region "" (R2-1).
func TestVerifyIdentityMatchesBracket(t *testing.T) {
	ctx := context.Background()
	for _, region := range []string{"ie", ""} {
		st := release.NewDirStore(t.TempDir())
		body, err := json.Marshal(vaRecord(region))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.Put(ctx, provision.RecordKey(vaAccount, vaApp, vaHost), body, ""); err != nil {
			t.Fatal(err)
		}
		rec, err := provision.GetRecord(ctx, st, vaAccount, vaApp, vaHost)
		if err != nil {
			t.Fatal(err)
		}
		bracket, _, code, err := dbreads.CaptureIdentity(ctx, st, rec.Region, vaAccount, vaApp, vaHost)
		if err != nil || code != "" {
			t.Fatalf("region %q: CaptureIdentity = %q %v", region, code, err)
		}
		got, ok := verifyIdentityOf(*rec)
		if !ok || got != dbverify.Identity(bracket) {
			t.Fatalf("region %q: verifyIdentityOf = %+v %v, want the bracket's %+v", region, got, ok, bracket)
		}
		if got.Region != region || got.Incarnation == "" {
			t.Fatalf("region %q: identity %+v", region, got)
		}
	}
}

func TestVerifyIdentityRefusesIncompleteRecords(t *testing.T) {
	for name, change := range map[string]func(*provision.Record){
		"no account":         func(r *provision.Record) { r.Account = "" },
		"no app":             func(r *provision.Record) { r.App = "" },
		"no host":            func(r *provision.Record) { r.Host = "" },
		"incarnation error":  func(r *provision.Record) { r.Host = "bad_host.example.com" },
		"legacy bad account": func(r *provision.Record) { r.CreatedAt = time.Time{}; r.Account = "Not An Account" },
	} {
		rec := vaRecord("ie")
		change(&rec)
		if id, ok := verifyIdentityOf(rec); ok {
			t.Errorf("%s: verifyIdentityOf = %+v, true; want false", name, id)
		}
	}
	legacy := vaRecord("ie")
	legacy.CreatedAt = time.Time{}
	if id, ok := verifyIdentityOf(legacy); !ok || id.Incarnation == "" {
		t.Fatalf("legacy record: %+v %v, want its legacy incarnation", id, ok)
	}
}

func TestAcceptVerdictTable(t *testing.T) {
	moved := vaNow.Add(-48 * time.Hour)
	recreated := vaRecord("ie")
	recreated.CreatedAt = vaCreated.Add(time.Hour)
	otherAccount := vaRecord("ie")
	otherAccount.Account = "zed"
	type row struct {
		name           string
		rec            func(*provision.Record)
		bv             func(*boxVerdict)
		ownRegion      string
		ownPrefix      string
		ok, prefixOnly bool
	}
	keep := func(*provision.Record) {}
	same := func(*boxVerdict) {}
	rows := []row{
		{"passed", keep, same, "ie", vaPrefix, true, false},
		{"failed", keep, func(b *boxVerdict) { b.V.Result = dbverify.ResultFailed }, "ie", vaPrefix, true, false},
		{"unverified", keep, func(b *boxVerdict) { b.V.Result = dbverify.ResultUnverified }, "ie", vaPrefix, false, false},
		{"no result", keep, func(b *boxVerdict) { b.V.Result = "" }, "ie", vaPrefix, false, false},

		{"recreated, same account", func(r *provision.Record) { *r = recreated }, same, "ie", vaPrefix, false, false},
		{"recreated, other account", func(r *provision.Record) { *r = otherAccount }, same, "ie", vaPrefix, false, false},
		{"verdict names another account", keep, func(b *boxVerdict) {
			b.V.Identity = vaIdentity(t, otherAccount)
		}, "ie", vaPrefix, false, false},
		{"another region", keep, func(b *boxVerdict) { b.V.Identity.Region = "uk" }, "ie", vaPrefix, false, false},

		{"home verdict, home record", func(r *provision.Record) { r.Region = "" }, func(b *boxVerdict) {
			b.V.Identity.Region = ""
		}, "", vaPrefix, true, false},
		{"home verdict, named record", keep, func(b *boxVerdict) { b.V.Identity.Region = "" }, "ie", vaPrefix, false, false},
		{"named verdict, home record", func(r *provision.Record) { r.Region = "" }, same, "", vaPrefix, false, false},

		{"no account", func(r *provision.Record) { r.Account = "" }, func(b *boxVerdict) { b.V.Identity.Account = "" }, "ie", vaPrefix, false, false},
		{"no app", func(r *provision.Record) { r.App = "" }, func(b *boxVerdict) { b.V.Identity.App = "" }, "ie", vaPrefix, false, false},
		{"no host", func(r *provision.Record) { r.Host = "" }, func(b *boxVerdict) { b.V.Identity.Host = "" }, "ie", vaPrefix, false, false},
		{"record has no incarnation", func(r *provision.Record) { r.Host = "bad_host.example.com" }, func(b *boxVerdict) {
			b.V.Identity.Host, b.V.Identity.Incarnation = "bad_host.example.com", ""
		}, "ie", vaPrefix, false, false},
		{"verdict has no incarnation", keep, func(b *boxVerdict) { b.V.Identity.Incarnation = "" }, "ie", vaPrefix, false, false},

		{"bracket at the move's close", func(r *provision.Record) {
			r.LastMove = &provision.MoveOutcome{ID: "mv_1", Outcome: "done", At: moved}
		}, func(b *boxVerdict) { b.V.BracketOpenedAt = moved }, "ie", vaPrefix, false, false},
		{"bracket a second after the move's close", func(r *provision.Record) {
			r.LastMove = &provision.MoveOutcome{ID: "mv_1", Outcome: "done", At: moved}
		}, func(b *boxVerdict) { b.V.BracketOpenedAt = moved.Add(time.Second) }, "ie", vaPrefix, true, false},
		{"no bracket", keep, func(b *boxVerdict) { b.V.BracketOpenedAt = time.Time{} }, "ie", vaPrefix, false, false},
		{"moving", func(r *provision.Record) {
			r.Move = &provision.MoveState{ID: "mv_2", From: "ie", To: "uk"}
		}, same, "ie", vaPrefix, false, false},

		{"retired", func(r *provision.Record) { r.Retired = true }, same, "ie", vaPrefix, false, false},

		{"own region, another prefix", keep, func(b *boxVerdict) { b.V.Prefix = "elsewhere/shop.example.com" }, "ie", vaPrefix, false, true},
		{"own region, another prefix, and unverified", keep, func(b *boxVerdict) {
			b.V.Prefix, b.V.Result = "elsewhere/shop.example.com", dbverify.ResultUnverified
		}, "ie", vaPrefix, false, false},
		{"other region's prefix ignored", func(r *provision.Record) { r.Region = "uk" }, func(b *boxVerdict) {
			b.V.Identity.Region, b.V.Prefix = "uk", "elsewhere/shop.example.com"
		}, "ie", "", true, false},
		{"other region, a prefix passed anyway", func(r *provision.Record) { r.Region = "uk" }, func(b *boxVerdict) {
			b.V.Identity.Region, b.V.Prefix = "uk", "elsewhere/shop.example.com"
		}, "ie", vaPrefix, true, false},
		{"no data bucket, no prefix check", keep, func(b *boxVerdict) { b.V.Prefix = "elsewhere/shop.example.com" }, "ie", "", true, false},

		{"box seen 7 days ago", keep, func(b *boxVerdict) { b.LastSeen = vaNow.Add(-verifyRosterGone) }, "ie", vaPrefix, true, false},
		{"box seen 7 days and a second ago", keep, func(b *boxVerdict) {
			b.LastSeen = vaNow.Add(-verifyRosterGone - time.Second)
		}, "ie", vaPrefix, false, false},
		{"box never seen", keep, func(b *boxVerdict) { b.LastSeen = time.Time{} }, "ie", vaPrefix, false, false},
		{"verified 5 minutes ahead", keep, func(b *boxVerdict) { b.V.VerifiedAt = vaNow.Add(5 * time.Minute) }, "ie", vaPrefix, true, false},
		{"verified 6 minutes ahead", keep, func(b *boxVerdict) { b.V.VerifiedAt = vaNow.Add(6 * time.Minute) }, "ie", vaPrefix, false, false},
		{"never verified", keep, func(b *boxVerdict) { b.V.VerifiedAt = time.Time{} }, "ie", vaPrefix, false, false},
	}
	for _, c := range rows {
		rec := vaRecord("ie")
		bv := vaBox(t, rec, "box-a", dbverify.ResultPassed, vaNow.Add(-time.Hour))
		c.rec(&rec)
		c.bv(&bv)
		ok, prefixOnly := acceptVerdict(rec, c.ownRegion, c.ownPrefix, bv, vaNow)
		if ok != c.ok || prefixOnly != c.prefixOnly {
			t.Errorf("%s: acceptVerdict = %v, prefix only %v; want %v, %v", c.name, ok, prefixOnly, c.ok, c.prefixOnly)
		}
	}
}

// TestCopySinceEveryMoveOutcome: every move close, done, rolled back or
// aborted, starts a new copy at LastMove.At.
func TestCopySinceEveryMoveOutcome(t *testing.T) {
	if got := copySince(vaRecord("ie")); !got.IsZero() {
		t.Fatalf("copySince with no move = %v, want zero", got)
	}
	closed := vaNow.Add(-24 * time.Hour)
	for _, outcome := range []string{"done", "rolled_back", "aborted"} {
		rec := vaRecord("ie")
		rec.LastMove = &provision.MoveOutcome{ID: "mv_1", Outcome: outcome, At: closed}
		if got := copySince(rec); !got.Equal(closed) {
			t.Fatalf("%s: copySince = %v, want %v", outcome, got, closed)
		}
		before := vaBox(t, rec, "box-a", dbverify.ResultPassed, closed.Add(-time.Minute))
		if ok, _ := acceptVerdict(rec, "ie", vaPrefix, before, vaNow); ok {
			t.Errorf("%s: a verdict bracketed before the close was accepted", outcome)
		}
		after := vaBox(t, rec, "box-a", dbverify.ResultPassed, closed.Add(time.Minute))
		if ok, _ := acceptVerdict(rec, "ie", vaPrefix, after, vaNow); !ok {
			t.Errorf("%s: a verdict bracketed after the close was refused", outcome)
		}
	}
}

// TestMoveThereAndBackHidesOldVerdict (Review Focus 4): A to B to A. The
// verdict from before the first move has the same identity again and stays
// hidden; B's verdict is another region's; the first verdict after the
// second move's close shows.
func TestMoveThereAndBackHidesOldVerdict(t *testing.T) {
	t0 := vaNow.Add(-72 * time.Hour)
	rec := vaRecord("ie")
	before := vaBox(t, rec, "box-ie", dbverify.ResultPassed, t0)
	if ok, _ := acceptVerdict(rec, "ie", vaPrefix, before, vaNow); !ok {
		t.Fatal("the verdict before any move was refused")
	}

	t1 := t0.Add(6 * time.Hour)
	rec.Region = "uk"
	rec.LastMove = &provision.MoveOutcome{ID: "mv_1", Outcome: "done", At: t1}
	inUK := vaBox(t, rec, "box-uk", dbverify.ResultPassed, t1.Add(time.Hour))
	inUK.V.Prefix = "uk-instances/shop.example.com"
	if ok, _ := acceptVerdict(rec, "ie", "", before, vaNow); ok {
		t.Fatal("in uk: the verdict from ie was accepted")
	}
	if ok, _ := acceptVerdict(rec, "ie", "", inUK, vaNow); !ok {
		t.Fatal("in uk: uk's verdict was refused")
	}

	t2 := t1.Add(24 * time.Hour)
	rec.Region = "ie"
	rec.LastMove = &provision.MoveOutcome{ID: "mv_2", Outcome: "done", At: t2}
	if id, _ := verifyIdentityOf(rec); id != before.V.Identity {
		t.Fatalf("back in ie: identity %+v, want the first verdict's %+v (the case under test)", id, before.V.Identity)
	}
	after := vaBox(t, rec, "box-ie", dbverify.ResultFailed, t2.Add(time.Second))
	for name, bv := range map[string]boxVerdict{"ie's verdict before the moves": before, "uk's verdict": inUK} {
		if ok, _ := acceptVerdict(rec, "ie", vaPrefix, bv, vaNow); ok {
			t.Errorf("back in ie: %s was accepted", name)
		}
	}
	if ok, _ := acceptVerdict(rec, "ie", vaPrefix, after, vaNow); !ok {
		t.Fatal("back in ie: the first verdict after the second close was refused")
	}
	v, box, ok, _ := pickTest(rec, "ie", vaPrefix, []boxVerdict{before, inUK, after}, vaNow)
	if !ok || box != "box-ie" || v.Result != dbverify.ResultFailed || !v.BracketOpenedAt.Equal(t2.Add(time.Second)) {
		t.Fatalf("pickTest = %+v %s %v, want the verdict after the second close", v, box, ok)
	}
	if _, _, ok, _ := pickTest(rec, "ie", vaPrefix, []boxVerdict{before, inUK}, vaNow); ok {
		t.Fatal("pickTest accepted a verdict from before the second close")
	}
}

// TestRestoreIsNewIdentity (R3-5): a restore through the real create door
// writes a record with a new incarnation, so a verdict bound to the deleted
// instance never shows for the restored one.
func TestRestoreIsNewIdentity(t *testing.T) {
	d := newDoorFx(t)
	orig := decodeRec(t, d.recBefore) // read when the fixture created it, before the delete
	origID, ok := verifyIdentityOf(orig)
	if !ok {
		t.Fatalf("the original record has no identity: %+v", orig)
	}
	d.leaveReplica(t)
	code, out := d.restore(t, "")
	restored := d.requireRestored(t, code, out, 2)
	newID, ok := verifyIdentityOf(restored)
	if !ok || newID == origID {
		t.Fatalf("restored identity %+v %v, want one other than the original's %+v", newID, ok, origID)
	}

	srv := d.fx.srv
	ownPrefix := activator.HibernatePrefix(srv.cfg.HibernatePrefix, restored.Host)
	now := time.Now().UTC()
	verdict := func(id dbverify.Identity) boxVerdict {
		return boxVerdict{Box: "box-a", LastSeen: now, V: dbverify.Verdict{
			Result: dbverify.ResultPassed, Identity: id, Prefix: ownPrefix,
			BracketOpenedAt: now.Add(-time.Minute), VerifiedAt: now}}
	}
	if ok, _ := acceptVerdict(restored, srv.cfg.Region, ownPrefix, verdict(origID), now); ok {
		t.Fatal("a verdict bound to the deleted instance was accepted for the restored one")
	}
	if ok, _ := acceptVerdict(restored, srv.cfg.Region, ownPrefix, verdict(newID), now); !ok {
		t.Fatal("a verdict bound to the restored instance was refused")
	}
}

// TestPickTestNewestWins (Review Focus 3): two boxes with verdicts for one
// host; the newest accepted verdict shows, a failure on a tie.
func TestPickTestNewestWins(t *testing.T) {
	rec := vaRecord("ie")
	t1, t2 := vaNow.Add(-3*time.Hour), vaNow.Add(-2*time.Hour)
	failA := vaBox(t, rec, "box-a", dbverify.ResultFailed, t1)
	passB := vaBox(t, rec, "box-b", dbverify.ResultPassed, t2)
	for _, cands := range [][]boxVerdict{{failA, passB}, {passB, failA}} {
		v, box, ok, _ := pickTest(rec, "ie", vaPrefix, cands, vaNow)
		if !ok || box != "box-b" || v.Result != dbverify.ResultPassed {
			t.Fatalf("a later pass: pickTest = %s %s %v, want box-b's pass", v.Result, box, ok)
		}
	}
	passA := vaBox(t, rec, "box-a", dbverify.ResultPassed, t1)
	failB := vaBox(t, rec, "box-b", dbverify.ResultFailed, t2)
	if v, box, ok, _ := pickTest(rec, "ie", vaPrefix, []boxVerdict{passA, failB}, vaNow); !ok || box != "box-b" || v.Result != dbverify.ResultFailed {
		t.Fatalf("a later fail: pickTest = %s %s %v, want box-b's fail", v.Result, box, ok)
	}
	tieFail := vaBox(t, rec, "box-a", dbverify.ResultFailed, t2)
	for _, cands := range [][]boxVerdict{{tieFail, passB}, {passB, tieFail}} {
		if v, box, ok, _ := pickTest(rec, "ie", vaPrefix, cands, vaNow); !ok || box != "box-a" || v.Result != dbverify.ResultFailed {
			t.Fatalf("a tie: pickTest = %s %s %v, want the fail", v.Result, box, ok)
		}
	}
	// A newer verdict the rule refuses does not hide an older accepted one.
	unverified := vaBox(t, rec, "box-b", dbverify.ResultUnverified, vaNow.Add(-time.Hour))
	if v, box, ok, _ := pickTest(rec, "ie", vaPrefix, []boxVerdict{passA, unverified}, vaNow); !ok || box != "box-a" || v.Result != dbverify.ResultPassed {
		t.Fatalf("a newer refused verdict: pickTest = %s %s %v, want box-a's pass", v.Result, box, ok)
	}
	if _, _, ok, _ := pickTest(rec, "ie", vaPrefix, nil, vaNow); ok {
		t.Fatal("pickTest with no candidates accepted one")
	}

	// Through the reader: box-a passed the host at t1 and then dropped
	// it (a reassignment), so only the reader's memory holds that pass;
	// box-b's record fails it at t2. The newer record verdict wins.
	f := newVRFx(t, false)
	f.clk = &vrClock{t: vaNow}
	r := f.reader()
	f.publish("box-a", vaNow, passA.V)
	f.start(r)
	f.publish("box-a", vaNow)
	f.publish("box-b", vaNow, failB.V)
	r.relist(f.ctx, vaNow)
	if got := vrBoxesOf(r.For(vaHost)); strings.Join(got, ",") != "box-a,box-b" {
		t.Fatalf("candidates from boxes %v, want box-a's memory and box-b's record", got)
	}
	if v, box, ok, _ := pickTest(rec, "ie", vaPrefix, r.For(vaHost), vaNow); !ok || box != "box-b" || v.Result != dbverify.ResultFailed {
		t.Fatalf("memory against a newer record verdict: pickTest = %s %s %v, want box-b's fail", v.Result, box, ok)
	}
	// With box-b's verdict for another incarnation, the remembered pass
	// is the instance's test.
	other := failB.V
	other.Identity.Incarnation = "another"
	f.publish("box-b", vaNow, other)
	r.relist(f.ctx, vaNow)
	if v, box, ok, _ := pickTest(rec, "ie", vaPrefix, r.For(vaHost), vaNow); !ok || box != "box-a" || v.Result != dbverify.ResultPassed {
		t.Fatalf("memory alone accepted: pickTest = %s %s %v, want box-a's remembered pass", v.Result, box, ok)
	}
}

func TestPickTestPrefixRefused(t *testing.T) {
	rec := vaRecord("ie")
	wrong := vaBox(t, rec, "box-a", dbverify.ResultPassed, vaNow.Add(-time.Hour))
	wrong.V.Prefix = "elsewhere/shop.example.com"
	if _, _, ok, refused := pickTest(rec, "ie", vaPrefix, []boxVerdict{wrong}, vaNow); ok || !refused {
		t.Fatalf("only a wrong prefix: ok %v, prefix refused %v; want false, true", ok, refused)
	}
	good := vaBox(t, rec, "box-b", dbverify.ResultPassed, vaNow.Add(-2*time.Hour))
	if _, box, ok, refused := pickTest(rec, "ie", vaPrefix, []boxVerdict{wrong, good}, vaNow); !ok || refused || box != "box-b" {
		t.Fatalf("a wrong prefix beside an accepted verdict: %s ok %v, prefix refused %v; want box-b, true, false", box, ok, refused)
	}
	unverified := wrong
	unverified.V.Result = dbverify.ResultUnverified
	if _, _, ok, refused := pickTest(rec, "ie", vaPrefix, []boxVerdict{unverified}, vaNow); ok || refused {
		t.Fatalf("a wrong prefix on a refused verdict: ok %v, prefix refused %v; want false, false", ok, refused)
	}
}

// vaRefSeq numbers the box refs vaUniqueRef hands out.
var vaRefSeq atomic.Uint64

// vaUniqueRef is a box ref no other test execution in this process uses,
// dropped from verifyPrefixLogged when the test ends.
func vaUniqueRef(t *testing.T) string {
	ref := fmt.Sprintf("box-acc-%d", vaRefSeq.Add(1))
	t.Cleanup(func() { verifyPrefixLogged.Delete(ref) })
	return ref
}

// TestAcceptedTest: the Server's one way to pick an instance's test. No
// reader or an unloaded one shows nothing; the own-region prefix comes from
// the data bucket's config, and its refusal is logged once per box ref.
func TestAcceptedTest(t *testing.T) {
	srv, err := NewServer(Config{Releases: release.NewDirStore(t.TempDir())}, openTestStore(t))
	if err != nil {
		t.Fatal(err)
	}
	srv.cfg.Region, srv.cfg.HibernateBucket, srv.cfg.HibernatePrefix = "ie", "data-test", "instances"
	rec := vaRecord("ie")
	// verifyPrefixLogged keeps refs for the process: fresh ones per run
	// (go test -count=N), forgotten afterwards.
	good, bad := vaUniqueRef(t), vaUniqueRef(t)
	if _, ok, _ := srv.acceptedTest(rec, vaNow); ok {
		t.Fatal("accepted a test with no reader")
	}

	f := newVRFx(t, false)
	f.clk = &vrClock{t: vaNow}
	r := f.reader()
	srv.verify.Store(r)
	pass := vaBox(t, rec, good, dbverify.ResultPassed, vaNow.Add(-2*time.Hour))
	f.publish(good, vaNow, pass.V)
	if _, ok, _ := srv.acceptedTest(rec, vaNow); ok {
		t.Fatal("accepted a test before the reader loaded")
	}
	f.start(r)
	if v, ok, refused := srv.acceptedTest(rec, vaNow); !ok || refused || v.Result != dbverify.ResultPassed {
		t.Fatalf("acceptedTest = %+v %v %v, want the good box's pass", v, ok, refused)
	}

	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prev) })
	wrong := vaBox(t, rec, bad, dbverify.ResultPassed, vaNow.Add(-time.Hour))
	wrong.V.Prefix = "elsewhere/shop.example.com"
	f.publish(bad, vaNow, wrong.V)
	r.relist(f.ctx, vaNow)
	for range 3 {
		if v, ok, refused := srv.acceptedTest(rec, vaNow); !ok || refused || v.Result != dbverify.ResultPassed {
			t.Fatalf("beside a wrong prefix: acceptedTest = %+v %v %v, want the good box's pass", v, ok, refused)
		}
	}
	if n := strings.Count(logs.String(), bad+" "); n != 1 {
		t.Fatalf("prefix refusal logged %d times, want once:\n%s", n, logs.String())
	}
	if strings.Contains(logs.String(), good+" ") {
		t.Fatalf("an accepted box was logged:\n%s", logs.String())
	}

	// Only the wrong prefix: refused, and said so.
	g := newVRFx(t, false)
	g.clk = &vrClock{t: vaNow}
	only := g.reader()
	g.publish(bad, vaNow, wrong.V)
	g.start(only)
	srv.verify.Store(only)
	if _, ok, refused := srv.acceptedTest(rec, vaNow); ok || !refused {
		t.Fatalf("only a wrong prefix: ok %v, prefix refused %v; want false, true", ok, refused)
	}

	// No data bucket: no prefix check.
	srv.cfg.HibernateBucket = ""
	if _, ok, refused := srv.acceptedTest(rec, vaNow); !ok || refused {
		t.Fatalf("no data bucket: ok %v, prefix refused %v; want true, false", ok, refused)
	}
	// Another region's instance: no prefix check.
	srv.cfg.HibernateBucket = "data-test"
	uk := vaRecord("uk")
	ukV := wrong.V
	ukV.Identity.Region = "uk"
	g.publish(bad, vaNow, ukV)
	only.relist(g.ctx, vaNow)
	if _, ok, refused := srv.acceptedTest(uk, vaNow); !ok || refused {
		t.Fatalf("another region: ok %v, prefix refused %v; want true, false", ok, refused)
	}
}

// TestCopySinceTakesTheLaterBoundary: copySince is the later of the last
// move's close and the last re-home outside a guarded move; a record with
// neither field set behaves as before (zero), and one with only LastMove as
// before (LastMove.At).
func TestCopySinceTakesTheLaterBoundary(t *testing.T) {
	early, late := vaNow.Add(-48*time.Hour), vaNow.Add(-24*time.Hour)
	for name, c := range map[string]struct {
		lastMove, regionChanged time.Time
		want                    time.Time
	}{
		"neither":                 {want: time.Time{}},
		"last move only":          {lastMove: late, want: late},
		"re-home only":            {regionChanged: late, want: late},
		"last move after re-home": {lastMove: late, regionChanged: early, want: late},
		"re-home after last move": {lastMove: early, regionChanged: late, want: late},
	} {
		rec := vaRecord("ie")
		if !c.lastMove.IsZero() {
			rec.LastMove = &provision.MoveOutcome{ID: "mv_1", Outcome: "done", At: c.lastMove}
		}
		rec.RegionChangedAt = c.regionChanged
		if got := copySince(rec); !got.Equal(c.want) {
			t.Errorf("%s: copySince = %v, want %v", name, got, c.want)
		}
	}
}

// TestRegionRoundTripThroughLegacyPaths (fix round 1, P1): A to B to A
// through each write that re-homes a record without a guarded move, the
// legacy move's cut (MoveComplete) and placement (SetRecordRegion), run
// against a real record. The identity is A's again and LastMove is unset,
// so only RegionChangedAt hides A's old verdict; a verdict bracketed after
// the return shows.
func TestRegionRoundTripThroughLegacyPaths(t *testing.T) {
	legacyMove := func(ctx context.Context, st release.Store, to string) error {
		now := time.Now()
		for _, mut := range []func(*provision.Record) error{
			provision.MoveRequest(to, now), provision.MovePromoteReady(now), provision.MoveMarkCutting(), provision.MoveComplete(),
		} {
			if _, err := provision.SetRecordMove(ctx, st, vaAccount, vaApp, vaHost, mut); err != nil {
				return err
			}
		}
		return nil
	}
	place := func(ctx context.Context, st release.Store, to string) error {
		return provision.SetRecordRegion(ctx, st, vaAccount, vaApp, vaHost, to)
	}
	for name, rehome := range map[string]func(context.Context, release.Store, string) error{
		"legacy move": legacyMove, "placement": place,
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			st := release.NewDirStore(t.TempDir())
			start := vaRecord("ie")
			start.CreatedAt = time.Now().UTC().Add(-72 * time.Hour)
			start.Slug, start.Channel = "shop", "stable"
			if err := provision.CreateRecord(ctx, st, start); err != nil {
				t.Fatal(err)
			}
			read := func() provision.Record {
				t.Helper()
				rec, err := provision.GetRecord(ctx, st, vaAccount, vaApp, vaHost)
				if err != nil {
					t.Fatal(err)
				}
				return *rec
			}
			now := time.Now().UTC()
			verdict := func(rec provision.Record, bracket time.Time) boxVerdict {
				return boxVerdict{Box: "box-ie", LastSeen: now, V: dbverify.Verdict{
					Result: dbverify.ResultPassed, Identity: vaIdentity(t, rec), Prefix: vaPrefix,
					BracketOpenedAt: bracket, VerifiedAt: bracket.Add(time.Second)}}
			}
			old := verdict(read(), now.Add(-time.Hour))
			if ok, _ := acceptVerdict(read(), "ie", vaPrefix, old, now); !ok {
				t.Fatal("the verdict before any re-home was refused")
			}
			if err := rehome(ctx, st, "uk"); err != nil {
				t.Fatal(err)
			}
			if err := rehome(ctx, st, "ie"); err != nil {
				t.Fatal(err)
			}
			back := read()
			if back.Region != "ie" || back.Move != nil || back.LastMove != nil || back.RegionChangedAt.IsZero() {
				t.Fatalf("back in ie: region %q move %+v last move %+v re-homed at %v", back.Region, back.Move, back.LastMove, back.RegionChangedAt)
			}
			if id, _ := verifyIdentityOf(back); id != old.V.Identity {
				t.Fatalf("back in ie: identity %+v, want the old verdict's %+v (the case under test)", id, old.V.Identity)
			}
			now = time.Now().UTC()
			old.LastSeen = now
			if ok, _ := acceptVerdict(back, "ie", vaPrefix, old, now); ok {
				t.Fatal("back in ie: the verdict from before the round trip was accepted")
			}
			newer := verdict(back, back.RegionChangedAt.Add(time.Millisecond))
			if ok, _ := acceptVerdict(back, "ie", vaPrefix, newer, now.Add(time.Second)); !ok {
				t.Fatal("back in ie: a verdict bracketed after the return was refused")
			}
			if _, _, ok, _ := pickTest(back, "ie", vaPrefix, []boxVerdict{old}, now); ok {
				t.Fatal("pickTest showed the verdict from before the round trip")
			}
		})
	}
}
