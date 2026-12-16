package console

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The touch and the password-gate precondition (#852, spec §4.2; plan
// Task 10). Every time here is the lifetimes clock, which fx.advance moves
// (pre-flight ruling F1).

const signinTestPassword = "correct horse battery staple"

// gateApp puts a password on the app's one record as a password door's
// write does, with no touch, and returns its hash.
func (fx *signinFx) gateApp(t *testing.T, password string) string {
	t.Helper()
	h, err := gate.Hash(password)
	if err != nil {
		t.Fatal(err)
	}
	fx.rewrite(t, func(r *provision.Record) { r.Gate = h })
	return h
}

// rewrite is an ordinary record write (UpdateRecord) of the app's record.
func (fx *signinFx) rewrite(t *testing.T, edit func(*provision.Record)) {
	t.Helper()
	ctx := onCtx(t, fx.srv)
	rec, etag, err := fx.srv.readRecord(ctx, fx.acct, fx.app, fx.host)
	if err != nil {
		t.Fatal(err)
	}
	edit(rec)
	if err := provision.UpdateRecord(ctx, fx.srv.cfg.Releases, *rec, etag); err != nil {
		t.Fatal(err)
	}
}

// stored is the app's record as the bucket holds it.
func (fx *signinFx) stored(t *testing.T) provision.Record {
	t.Helper()
	rec, err := provision.GetRecord(context.Background(), fx.srv.cfg.Releases, fx.acct, fx.app, fx.host)
	if err != nil {
		t.Fatal(err)
	}
	return *rec
}

// touch runs the touch on srv as a door does: under a shared hold of the
// shape lock and an admitted unit.
func (fx *signinFx) touchOn(t *testing.T, srv *Server) signinTouchResult {
	t.Helper()
	h, unhold := srv.holdSigninShape()
	defer unhold()
	return srv.signinTouch(onCtx(t, srv), h, fx.acct, fx.app, fx.host)
}

func (fx *signinFx) touch(t *testing.T) signinTouchResult { return fx.touchOn(t, fx.srv) }

// evidenceOn is set's step-1 judge on srv for the app's stored record.
func (fx *signinFx) evidenceOn(t *testing.T, srv *Server) *signinRefusal {
	t.Helper()
	return srv.signinEvidence(onCtx(t, srv), fx.stored(t))
}

func (fx *signinFx) evidence(t *testing.T) *signinRefusal { return fx.evidenceOn(t, fx.srv) }

// scopeGen is the app's scope in control/changes.json (0 when absent).
func (fx *signinFx) scopeGen(t *testing.T) uint64 {
	t.Helper()
	idx, _, err := release.ReadChangeIndex(context.Background(), fx.srv.cfg.Releases)
	if err != nil {
		t.Fatal(err)
	}
	return idx.Entries["apps/"+fx.acct+"/"+fx.app]
}

// useTouchHook installs signinTouchHook for the test.
func useTouchHook(t *testing.T, f func(step int)) {
	t.Helper()
	signinTouchHook = f
	t.Cleanup(func() { signinTouchHook = nil })
}

// stampedNow touches past onAt's window and wants a stamp.
func (fx *signinFx) stampedNow(t *testing.T) signinTouchResult {
	t.Helper()
	res := fx.touch(t)
	if !res.Stamped {
		t.Fatalf("the touch did not stamp: %+v", res)
	}
	rec := fx.stored(t)
	if rec.GateSince != res.Since || rec.GateIndexGen != res.Gen || res.Since != signinCeilSecond(fx.clock.Now()).Unix() {
		t.Fatalf("stamp: record (%d, %d), touch %+v, now %d", rec.GateSince, rec.GateIndexGen, res, fx.clock.Now().Unix())
	}
	return res
}

func wantUnproven(t *testing.T, rec provision.Record) {
	t.Helper()
	if rec.GateSince != 0 || rec.GateIndexGen != 0 {
		t.Fatalf("the record holds (%d, %d), want (0, 0)", rec.GateSince, rec.GateIndexGen)
	}
}

// signinTryAfter is the {time} a wait message names for a stamp at since.
func signinTryAfter(since int64) string {
	return signinWaitUntil(since).Format("15:04") + " UTC"
}

// TestSigninTouchOver30sNoStamp: a touch whose bump returns more than 30
// seconds after its first read stamps nothing; at exactly 30 it stamps.
func TestSigninTouchOver30sNoStamp(t *testing.T) {
	fx := newSigninFx(t, signinFxOpts{})
	fx.gateApp(t, signinTestPassword)
	fx.advance(t, time.Minute)
	floor := uint64(fx.clock.Now().UnixNano())
	useTouchHook(t, func(step int) {
		if step == 4 {
			fx.clock.Advance(31 * time.Second)
		}
	})
	res := fx.touch(t)
	if res.Stamped || !errors.Is(res.Err, errSigninTouchSlow) {
		t.Fatalf("a 31-second touch = %+v, want the slow stop", res)
	}
	wantUnproven(t, fx.stored(t))
	if g := fx.scopeGen(t); g < floor {
		t.Fatalf("the bump did not land past the clock: scope %d, floor %d", g, floor)
	}
	useTouchHook(t, func(step int) {
		if step == 4 {
			fx.clock.Advance(30 * time.Second)
		}
	})
	res = fx.stampedNow(t)
	if res.Gen > fx.scopeGen(t) || res.Gen < floor {
		t.Fatalf("stamped gen %d, scope %d, floor %d", res.Gen, fx.scopeGen(t), floor)
	}
}

// TestSigninInterruptedTouch: a reset that lands before a bump that
// fails, or a stamp that loses its CAS every time, leaves (0, 0), never the
// previous touch's pair.
func TestSigninInterruptedTouch(t *testing.T) {
	fx := newSigninFx(t, signinFxOpts{})
	ctx := context.Background()
	fx.gateApp(t, signinTestPassword)
	fx.advance(t, time.Minute)
	fx.stampedNow(t)

	// The reset lands, the bump fails (an index that does not parse).
	if err := fx.srv.cfg.Releases.Delete(ctx, release.ChangeIndexKey); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.srv.cfg.Releases.Put(ctx, release.ChangeIndexKey, []byte("not json"), ""); err != nil {
		t.Fatal(err)
	}
	fx.advance(t, time.Minute)
	res := fx.touch(t)
	if res.Stamped || res.Err == nil {
		t.Fatalf("a touch whose bump failed = %+v", res)
	}
	wantUnproven(t, fx.stored(t))
	if err := fx.srv.cfg.Releases.Delete(ctx, release.ChangeIndexKey); err != nil {
		t.Fatal(err)
	}
	fx.stampedNow(t)

	// The bump lands, and another write beats every stamp.
	channels := []string{"beta", "stable"}
	n := 0
	useTouchHook(t, func(step int) {
		if step == 5 {
			n++
			fx.rewrite(t, func(r *provision.Record) { r.Channel = channels[n%2] })
		}
	})
	fx.advance(t, time.Minute)
	res = fx.touch(t)
	if res.Stamped || !errors.Is(res.Err, errSigninTouchLost) || n != signinTouchAttempts {
		t.Fatalf("a touch that lost every stamp = %+v after %d stamps, want the lost stop after %d", res, n, signinTouchAttempts)
	}
	wantUnproven(t, fx.stored(t))
	// Set then touches again and refuses: gate_since is 0.
	signinTouchHook = nil
	ref := fx.evidence(t)
	if ref == nil || ref.Status != http.StatusConflict || !strings.HasPrefix(ref.Msg, "the app needs its password gate on for 65 minutes first.") {
		t.Fatalf("evidence after an interrupted touch = %+v", ref)
	}
}

// TestSigninRestoredHashRestarts: changing the password zeroes the pair,
// and putting the old hash back does not bring it back.
func TestSigninRestoredHashRestarts(t *testing.T) {
	fx := newSigninFx(t, signinFxOpts{})
	old := fx.gateApp(t, signinTestPassword)
	fx.advance(t, time.Minute)
	fx.stampedNow(t)
	fx.advance(t, 66*time.Minute)
	if ref := fx.evidence(t); ref != nil {
		t.Fatalf("evidence after 66 minutes = %+v, want none", ref)
	}
	fx.gateApp(t, "another long password here")
	wantUnproven(t, fx.stored(t))
	fx.rewrite(t, func(r *provision.Record) { r.Gate = old })
	rec := fx.stored(t)
	wantUnproven(t, rec)
	if rec.Gate != old {
		t.Fatal("the old hash was not restored")
	}
	ref := fx.evidence(t)
	want := "the app needs its password gate on for 65 minutes first. the wait starts now: try again after " + signinTryAfter(fx.clock.Now().Unix())
	if ref == nil || ref.Status != http.StatusConflict || ref.Msg != want {
		t.Fatalf("evidence after the hash came back = %+v, want %q", ref, want)
	}
	if fx.stored(t).GateSince != fx.clock.Now().Unix() {
		t.Fatal("set's refusal did not touch")
	}
}

// TestSigninEvidenceAt65Minutes: exactly 65 minutes after the stamp set
// is still refused, without a touch; a second later it passes.
func TestSigninEvidenceAt65Minutes(t *testing.T) {
	fx := newSigninFx(t, signinFxOpts{})
	fx.gateApp(t, signinTestPassword)
	fx.advance(t, time.Minute)
	res := fx.stampedNow(t)
	fx.advance(t, 65*time.Minute)
	ref := fx.evidence(t)
	want := "the app needs its password gate on for 65 minutes, with nothing else changing. try again after " + signinTryAfter(res.Since)
	if ref == nil || ref.Status != http.StatusConflict || ref.Msg != want || ref.RetryAfter != 0 {
		t.Fatalf("evidence at exactly 65 minutes = %+v, want %q", ref, want)
	}
	if rec := fx.stored(t); rec.GateSince != res.Since || rec.GateIndexGen != res.Gen {
		t.Fatalf("a refusal inside the wait touched: %+v", rec)
	}
	fx.advance(t, time.Second)
	if ref := fx.evidence(t); ref != nil {
		t.Fatalf("evidence at 65 minutes and a second = %+v, want none", ref)
	}
	// The {time} is rounded up to the minute, never before the wait ends.
	if at := signinWaitUntil(res.Since); at.Before(time.Unix(res.Since, 0).Add(65*time.Minute+time.Second)) || at.Second() != 0 {
		t.Fatalf("try again after %v for a stamp at %v", at, time.Unix(res.Since, 0))
	}
}

// TestSigninEvidenceRecreatedAfterTouch: an index recreated after the
// touch shows a scope below gate_index_gen; set touches again and says the
// wait restarted.
func TestSigninEvidenceRecreatedAfterTouch(t *testing.T) {
	fx := newSigninFx(t, signinFxOpts{})
	ctx := context.Background()
	fx.gateApp(t, signinTestPassword)
	fx.advance(t, time.Minute)
	res := fx.stampedNow(t)
	fx.advance(t, 66*time.Minute)
	if err := fx.srv.cfg.Releases.Delete(ctx, release.ChangeIndexKey); err != nil {
		t.Fatal(err)
	}
	if _, err := release.BumpChangeIndexPast(ctx, fx.srv.cfg.Releases, provision.RecordKey(fx.acct, fx.app, fx.host), 0); err != nil {
		t.Fatal(err) // an ordinary +1 write recreates it
	}
	if g := fx.scopeGen(t); g >= res.Gen {
		t.Fatalf("fixture: the recreated scope %d is not below %d", g, res.Gen)
	}
	ref := fx.evidence(t)
	want := "the boxes' change index was reset since the wait began, so the wait has started again. try again after " + signinTryAfter(fx.clock.Now().Unix())
	if ref == nil || ref.Status != http.StatusConflict || ref.Msg != want {
		t.Fatalf("evidence after a recreated index = %+v, want %q", ref, want)
	}
	if rec := fx.stored(t); rec.GateSince != fx.clock.Now().Unix() || rec.GateIndexGen <= res.Gen {
		t.Fatalf("set's refusal did not touch again: %+v", rec)
	}
}

// TestSigninEvidenceSecondRecordRetired: a second record created and
// retired after the touch (its settle and its deletion note) restarts the
// wait. Inside 31 seconds of the removal the touch stops as too recent and
// set answers a short Retry-After; after it, set touches and says why the
// wait restarted. A retirement row of another host alone (another console
// process, no note here) does the same; one of the record's own host does
// not.
func TestSigninEvidenceSecondRecordRetired(t *testing.T) {
	fx := newSigninFx(t, signinFxOpts{})
	fx.gateApp(t, signinTestPassword)
	fx.advance(t, time.Minute)
	res := fx.stampedNow(t)
	fx.advance(t, 66*time.Minute)

	ctx, h := onCtx(t, fx.srv), testSigninHold(fx.srv)
	life, err := fx.st.AppLife(fx.acctID, fx.app)
	if err != nil || life == nil {
		t.Fatal(life, err)
	}
	two := "two." + fx.acct + "." + fx.appsDomain
	rec := provision.Record{Schema: 1, Host: two, Slug: fx.app, App: fx.app, Account: fx.acct, Channel: "stable",
		Kind: "static", CreatedAt: fx.clock.Now(), CreatedBy: fx.owner}
	if _, err := fx.srv.createRecordWithLifetime(ctx, h, rec, life.Lifetime); err != nil {
		t.Fatal(err)
	}
	if err := fx.srv.retireRecordWithLifetime(ctx, h, fx.acct, fx.app, two, provision.RetireExpectation{}); err != nil {
		t.Fatal(err)
	}
	if at, err := signinLatestSettled(context.Background(), fx.st.db, fx.acct, fx.app, fx.host); err != nil || at != fx.clock.Now().Unix() {
		t.Fatalf("the retirement's settled_at as set reads it = %d, %v; want %d", at, err, fx.clock.Now().Unix())
	}
	ref := fx.evidence(t)
	if ref == nil || ref.Status != http.StatusConflict || ref.RetryAfter < 1 || ref.RetryAfter > 32 ||
		ref.Msg != "a record of this app was removed, or the console started, moments ago; try again in "+strconv.Itoa(ref.RetryAfter)+" seconds" {
		t.Fatalf("evidence right after a removal = %+v", ref)
	}
	if got := fx.stored(t); got.GateSince != res.Since || got.GateIndexGen != res.Gen {
		t.Fatalf("a too-recent touch wrote: %+v", got)
	}
	fx.advance(t, time.Duration(ref.RetryAfter)*time.Second)
	ref = fx.evidence(t)
	want := "a record of this app was removed since the wait began, so the wait has started again. try again after " + signinTryAfter(fx.clock.Now().Unix())
	if ref == nil || ref.Msg != want {
		t.Fatalf("evidence after the retry = %+v, want %q", ref, want)
	}

	// A settled row alone, from another process.
	fx.advance(t, 66*time.Minute)
	if ref := fx.evidence(t); ref != nil {
		t.Fatalf("evidence 66 minutes on = %+v", ref)
	}
	for _, host := range []string{fx.host, "three." + fx.acct + "." + fx.appsDomain} {
		if _, err := fx.st.db.ExecContext(context.Background(), `INSERT INTO record_retirements
(op_id, kind, account, app, host, incarnation, state, created_at, settled_at) VALUES (?, 'retire', ?, ?, ?, 1, 'done', ?, ?)`,
			"op-"+host, fx.acct, fx.app, host, fx.clock.Now().Unix(), fx.clock.Now().Unix()); err != nil {
			t.Fatal(err)
		}
		ref := fx.evidence(t)
		switch {
		case host == fx.host && ref != nil:
			t.Fatalf("a retirement of the record's own host refused: %+v", ref)
		case host != fx.host && (ref == nil || ref.RetryAfter == 0):
			t.Fatalf("a retirement of another host settled now = %+v, want too recent", ref)
		}
	}
}

// TestSigninEvidenceConsoleRestarted: a second console process over the
// same database and bucket refuses the first one's wait; its touch is too
// recent until 31 seconds after it turned lifetimes on, then it stamps.
func TestSigninEvidenceConsoleRestarted(t *testing.T) {
	fx := newSigninFx(t, signinFxOpts{})
	fx.gateApp(t, signinTestPassword)
	fx.advance(t, time.Minute)
	fx.stampedNow(t)
	fx.advance(t, 66*time.Minute)
	if ref := fx.evidence(t); ref != nil {
		t.Fatalf("evidence on the first console = %+v", ref)
	}
	cf := fx.reopen(t, false, func(c *Config) { c.Releases = fx.srv.cfg.Releases }) // the same S3 store
	turnLifetimesOn(t, cf.srv, fx.clock)
	ref := fx.evidenceOn(t, cf.srv)
	if ref == nil || ref.RetryAfter < 1 || ref.RetryAfter > 32 ||
		ref.Msg != "a record of this app was removed, or the console started, moments ago; try again in "+strconv.Itoa(ref.RetryAfter)+" seconds" {
		t.Fatalf("evidence on a console just started = %+v", ref)
	}
	fx.advance(t, time.Duration(ref.RetryAfter)*time.Second)
	ref = fx.evidenceOn(t, cf.srv)
	want := "the console restarted since the wait began, so the wait has started again. try again after " + signinTryAfter(fx.clock.Now().Unix())
	if ref == nil || ref.Msg != want {
		t.Fatalf("evidence on the restarted console = %+v, want %q", ref, want)
	}
	if fx.stored(t).GateSince != fx.clock.Now().Unix() {
		t.Fatal("the restarted console did not touch")
	}
}

// TestSigninEvidenceEveryFamily: the touch lists both record families
// live: another instance record, a sidecar record or a body it cannot read
// stops it; a tombstone counts as removed.
func TestSigninEvidenceEveryFamily(t *testing.T) {
	fx := newSigninFx(t, signinFxOpts{})
	ctx := context.Background()
	fx.gateApp(t, signinTestPassword)
	fx.advance(t, time.Minute)
	other := "two." + fx.acct + "." + fx.appsDomain
	body := func(retired bool) string {
		return `{"schema":1,"host":"` + other + `","app":"` + fx.app + `","account":"` + fx.acct + `","retired":` + strconv.FormatBool(retired) + `}`
	}
	for _, tc := range []struct {
		name, key, body string
	}{
		{"instance", provision.RecordKey(fx.acct, fx.app, other), body(false)},
		{"sidecar", provision.SidecarRecordKey(fx.acct, fx.app, "bot"), `{"schema":1,"name":"bot","app":"` + fx.app + `","account":"` + fx.acct + `"}`},
		{"unreadable sidecar", provision.SidecarRecordKey(fx.acct, fx.app, "bot"), `not json`},
	} {
		if _, err := fx.srv.cfg.Releases.Put(ctx, tc.key, []byte(tc.body), ""); err != nil {
			t.Fatal(err)
		}
		before := fx.scopeGen(t)
		res := fx.touch(t)
		if res.Stamped || !errors.Is(res.Err, errSigninTouchOther) {
			t.Errorf("%s: touch = %+v, want the other-record stop", tc.name, res)
		}
		if fx.scopeGen(t) != before {
			t.Errorf("%s: the stopped touch bumped the index", tc.name)
		}
		wantUnproven(t, fx.stored(t))
		if err := fx.srv.cfg.Releases.Delete(ctx, tc.key); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := fx.srv.cfg.Releases.Put(ctx, provision.RecordKey(fx.acct, fx.app, other), []byte(body(true)), ""); err != nil {
		t.Fatal(err)
	}
	fx.stampedNow(t)
}

// TestSigninTouchTooRecent: the console's activation, a deletion note or
// a settle at or after t - 31 s stops the touch before any write, with a
// Retry-After of at most 32 seconds; one noted during the touch stops it
// before the stamp.
func TestSigninTouchTooRecent(t *testing.T) {
	fx := newSigninFx(t, signinFxOpts{})
	fx.gateApp(t, signinTestPassword)
	floor := uint64(fx.clock.Now().UnixNano())
	res := fx.touch(t) // lifetimes turned on moments ago
	if res.Stamped || !res.TooRecent || res.RetryAfter < 1 || res.RetryAfter > 32 {
		t.Fatalf("a touch right after activation = %+v", res)
	}
	if fx.scopeGen(t) >= floor {
		t.Fatal("a too-recent touch bumped the index")
	}
	fx.advance(t, time.Minute)
	fx.srv.noteRecordDeletion(fx.acct, fx.app, time.Now())
	res = fx.touch(t)
	if res.Stamped || !res.TooRecent || res.RetryAfter != 32 {
		t.Fatalf("a touch right after a deletion note = %+v, want Retry-After 32", res)
	}
	fx.advance(t, 31*time.Second)
	if res := fx.touch(t); !res.TooRecent || res.RetryAfter != 1 {
		t.Fatalf("a touch 31 seconds after a note = %+v, want Retry-After 1", res)
	}
	fx.advance(t, time.Second)
	fx.stampedNow(t)

	// A removal noted while the touch runs.
	fx.advance(t, time.Minute)
	useTouchHook(t, func(step int) {
		if step == 4 {
			fx.srv.noteRecordDeletion(fx.acct, fx.app, time.Now())
		}
	})
	res = fx.touch(t)
	if res.Stamped || !res.TooRecent || res.RetryAfter != 32 {
		t.Fatalf("a touch with a removal during it = %+v", res)
	}
	wantUnproven(t, fx.stored(t))
}

// TestSigninItem9Rule is the one item-9 rule (pre-flight ruling F14) on
// its own: the 65-minute wait, the removal times and onAt against
// gate_since - 31.
func TestSigninItem9Rule(t *testing.T) {
	since := time.Unix(1_800_000_000, 0)
	s := since.Unix()
	before := since.Add(-32 * time.Second)
	edge := since.Add(-31 * time.Second)
	ok := since.Add(65*time.Minute + time.Second)
	for _, tc := range []struct {
		name    string
		now     time.Time
		since   int64
		settled int64
		note    time.Time
		onAt    time.Time
		want    signinWait
	}{
		{"passes", ok, s, before.Unix(), before, before, signinWaitNone},
		{"exactly 65 minutes", since.Add(65 * time.Minute), s, 0, time.Time{}, before, signinWaitPending},
		{"lifetimes off", ok, s, 0, time.Time{}, time.Time{}, signinWaitMode},
		{"never stamped", ok, 0, 0, time.Time{}, before, signinWaitFirst},
		{"console started at since - 31", ok, s, 0, time.Time{}, edge, signinWaitConsole},
		{"note at since - 31", ok, s, 0, edge, before, signinWaitRemoval},
		{"settled at since - 31", ok, s, edge.Unix(), time.Time{}, before, signinWaitRemoval},
		{"note after since", ok, s, 0, since.Add(time.Hour), before, signinWaitRemoval},
	} {
		if got := signinItem9(tc.now, tc.since, tc.settled, tc.note, tc.onAt); got != tc.want {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// patchGate is the instance PATCH's password write, as the owner.
func (fx *signinFx) patchGate(t *testing.T, token, password string) {
	t.Helper()
	u := fx.ts.URL + "/api/cli/apps/" + fx.acct + "/" + fx.app + "/instances/" + fx.host
	if code, _, body := rawReq(t, http.MethodPatch, u, token, `{"gate":"`+password+`"}`); code != http.StatusOK {
		t.Fatalf("PATCH gate = %d %s", code, body)
	}
}

// formGate is the Settings page's password form, as the owner.
func (fx *signinFx) formGate(t *testing.T, password string) {
	t.Helper()
	fx.setUser(fx.owner)
	c := signInPaul(t, fx.consoleFixture)
	csrf := sessionToken(t, fx.consoleFixture, c)
	code, loc, _ := postForm(t, c, fx.ts.URL+"/a/"+fx.acct+"/apps/"+fx.app+"/gate",
		url.Values{"csrf": {csrf}, "host": {fx.host}, "action": {"set"}, "password": {password}})
	if code != http.StatusSeeOther {
		t.Fatalf("the gate form = %d %s", code, loc)
	}
	if _, _, body := get(t, c, fx.ts.URL+loc); !strings.Contains(body, "Password set on "+fx.host+".") {
		t.Fatalf("the gate form's flash: %s", body)
	}
}

// TestSigninPasswordDoorTouchSkipsTooRecent: both password doors touch
// after their write; a too-recent touch is skipped and the write still
// succeeds.
func TestSigninPasswordDoorTouchSkipsTooRecent(t *testing.T) {
	fx := newSigninFx(t, signinFxOpts{})
	token := cliToken(t, fx.consoleFixture, fx.owner, "code-signin-touch-door")
	fx.advance(t, time.Minute)
	fx.srv.noteRecordDeletion(fx.acct, fx.app, time.Now())
	fx.patchGate(t, token, signinTestPassword)
	rec := fx.stored(t)
	if rec.Gate == "" {
		t.Fatal("the PATCH did not set the password")
	}
	wantUnproven(t, rec)
	fx.advance(t, 32*time.Second)
	fx.patchGate(t, token, "another long password here")
	if rec := fx.stored(t); rec.GateSince != fx.clock.Now().Unix() || rec.GateIndexGen == 0 {
		t.Fatalf("the PATCH's touch did not stamp: %+v", rec)
	}
	fx.advance(t, time.Minute)
	fx.srv.noteRecordDeletion(fx.acct, fx.app, time.Now())
	fx.formGate(t, signinTestPassword)
	wantUnproven(t, fx.stored(t))
	fx.advance(t, 32*time.Second)
	fx.formGate(t, "another long password here")
	if rec := fx.stored(t); rec.GateSince != fx.clock.Now().Unix() || rec.GateIndexGen == 0 {
		t.Fatalf("the form's touch did not stamp: %+v", rec)
	}
}

// TestSigninPasswordDoorOnDirStore: on a store with no atomic conditional
// write the doors still set the password, and the touch writes nothing:
// no stamp, no floored bump.
func TestSigninPasswordDoorOnDirStore(t *testing.T) {
	fx := newSigninFx(t, signinFxOpts{DirStore: true})
	if release.HasAtomicConditionalPut(fx.srv.cfg.Releases) {
		t.Fatal("fixture: the DirStore promises atomic writes")
	}
	token := cliToken(t, fx.consoleFixture, fx.owner, "code-signin-touch-dir")
	fx.advance(t, time.Minute)
	fx.patchGate(t, token, signinTestPassword)
	fx.formGate(t, "another long password here")
	rec := fx.stored(t)
	if rec.Gate == "" {
		t.Fatal("the doors did not set the password")
	}
	wantUnproven(t, rec)
	if g := fx.scopeGen(t); g >= 1<<40 {
		t.Fatalf("a floored bump landed on the DirStore: scope %d", g)
	}
	if res := fx.touch(t); res.Stamped || !errors.Is(res.Err, errSigninTouchStore) {
		t.Fatalf("a touch on the DirStore = %+v", res)
	}
}

// TestSigninStampAfterBumpSubSecond: with the clock half a second into a
// second, the stamp is the next whole second, never before the bump
// returned, and set passes only once the whole-second wait from it is
// over: at gate_since + 65 min + 0.5 s it is still refused.
func TestSigninStampAfterBumpSubSecond(t *testing.T) {
	fx := newSigninFx(t, signinFxOpts{})
	fx.gateApp(t, signinTestPassword)
	fx.advance(t, time.Minute+500*time.Millisecond)
	var bumped time.Time
	useTouchHook(t, func(step int) {
		if step == 4 {
			bumped = fx.clock.Now() // T_b: the bump has returned
		}
	})
	res := fx.stampedNow(t)
	if since := time.Unix(res.Since, 0); since.Before(bumped) {
		t.Fatalf("gate_since %v is before the bump returned at %v", since, bumped)
	}
	if res.Since != bumped.Unix()+1 {
		t.Fatalf("gate_since %d, want the next whole second after %v", res.Since, bumped)
	}
	signinTouchHook = nil
	// now = gate_since + 65 min + 0.5 s: refused.
	fx.advance(t, time.Unix(res.Since, 0).Add(65*time.Minute+500*time.Millisecond).Sub(fx.clock.Now()))
	if ref := fx.evidence(t); ref == nil || ref.Status != http.StatusConflict {
		t.Fatalf("evidence half a second past 65 minutes = %+v, want the wait", ref)
	}
	if ref := fx.evidence(t); ref == nil || fx.stored(t).GateSince != res.Since {
		t.Fatalf("the wait refusal touched: %+v", ref)
	}
	fx.advance(t, 500*time.Millisecond) // gate_since + 65 min + 1 s
	if ref := fx.evidence(t); ref != nil {
		t.Fatalf("evidence a second past 65 minutes = %+v, want none", ref)
	}
}
