package console

// The console's session door, the CLI leg (rootfs apps Plan 6 Task 10):
// admission and the refusals before the upgrade, the grant, the record CAS
// and activation, and the end of a session nobody picked up. Every test
// goes through the real console (newConsoleFixture's NewServer, its mux,
// serveAdmitted and the lifetimes gate) and a WebSocket client from
// interactive.Dial. Account bah, app shop, host shop.example.com.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

const ixHost = "shop.example.com"

// newIxFx is the session world: bah's shop with interactive sessions on and
// a hibernating exec instance at shop.example.com on a platform box,
// channel stable. Every session a test leaves open is closed, and its end
// written, before the fixture's store closes.
func newIxFx(t *testing.T, code string) *interactiveFx {
	t.Helper()
	fx := newInteractiveFx(t, 7, code)
	ixWorld(t, fx)
	return fx
}

// ixWorld is newIxFx's world. Its shop has passkey approval off (an
// owner's approved loosening, written straight to the policy table): these
// are the door's tests from before the passkey gate, whose frames and rows
// it must leave exactly as they were (passkey gate spec §11). The gate's
// own tests start from newIxGatedFx.
func ixWorld(t *testing.T, fx *interactiveFx) {
	t.Helper()
	ixPutRecord(t, fx, provision.Record{Host: ixHost, Channel: "stable", Region: "uk"})
	if _, err := appconfig.SetInteractive(context.Background(), fx.rel, fx.acct, "shop", true); err != nil {
		t.Fatal(err)
	}
	ixPasskeyOff(t, fx)
	// Registered after the fixture, so it runs before the store closes and
	// after every test connection's own cleanup has closed it.
	t.Cleanup(func() { fx.srv.interactive.sessions.Wait() })
}

// ixPasskeyOff turns shop's passkey approval off, as an owner's approved
// loosening does, straight in the policy table.
func ixPasskeyOff(t *testing.T, fx *interactiveFx) {
	t.Helper()
	if err := fx.st.PutInteractivePolicy(context.Background(), fx.lifetime(t), InteractivePolicy{PasskeyOff: true}, "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
}

// ixPutRecord writes (or overwrites) an instance record of bah's shop, as
// putAcctShopRecord shapes it.
func ixPutRecord(t *testing.T, fx *interactiveFx, rec provision.Record) {
	t.Helper()
	key := provision.RecordKey(fx.acct, "shop", rec.Host)
	if _, etag, err := fx.rel.Get(context.Background(), key); err == nil {
		if err := release.DeleteIfMatch(context.Background(), fx.rel, key, etag); err != nil {
			t.Fatal(err)
		}
	}
	putAcctShopRecord(t, fx, rec)
}

func (fx *interactiveFx) ixURL(host string) string {
	return fx.ts.URL + "/api/cli/apps/" + fx.acct + "/shop/instances/" + host + "/interactive"
}

// ixDial opens the session door at u as token. The connection is closed
// when the test ends.
func ixDial(t *testing.T, origin, u, token string) (*websocket.Conn, error) {
	t.Helper()
	wsURL, err := interactive.WebSocketURL(u)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ws, err := interactive.Dial(ctx, wsURL, origin, http.Header{"Authorization": {"Bearer " + token}})
	if err == nil {
		t.Cleanup(func() { ws.Close() })
	}
	return ws, err
}

func ixOpenArgv() interactive.Open {
	return interactive.Open{Schema: 1, Argv: []string{"bin/rails", "db:migrate:status"}, Term: "xterm-256color", Cols: 80, Rows: 24}
}

func ixSendOpen(t *testing.T, ws *websocket.Conn, o interactive.Open) {
	t.Helper()
	if err := interactive.SendJSON(ws, interactive.KindOpen, o); err != nil {
		t.Fatalf("send open: %v", err)
	}
}

// ixRecv is the next frame, within 10 seconds.
func ixRecv(ws *websocket.Conn) (byte, []byte, error) {
	_ = ws.SetReadDeadline(time.Now().Add(10 * time.Second))
	return interactive.Receive(ws)
}

// ixNext reads the next frame: a Status's state, or the End.
func ixNext(ws *websocket.Conn) (state string, end *interactive.End, err error) {
	kind, payload, err := ixRecv(ws)
	if err != nil {
		return "", nil, err
	}
	switch kind {
	case interactive.KindStatus:
		var st interactive.Status
		if err := json.Unmarshal(payload, &st); err != nil {
			return "", nil, err
		}
		return st.State, nil, nil
	case interactive.KindEnd:
		var e interactive.End
		if err := json.Unmarshal(payload, &e); err != nil {
			return "", nil, err
		}
		return "", &e, nil
	}
	return "", nil, fmt.Errorf("frame kind %q", kind)
}

func ixWantWaiting(t *testing.T, ws *websocket.Conn) {
	t.Helper()
	state, end, err := ixNext(ws)
	if err != nil || end != nil || state != interactive.StateWaiting {
		t.Fatalf("first frame: state %q, end %+v, %v; want Status waiting", state, end, err)
	}
}

func ixWantEnd(t *testing.T, ws *websocket.Conn) interactive.End {
	t.Helper()
	state, end, err := ixNext(ws)
	if err != nil || end == nil {
		t.Fatalf("frame: state %q, %v; want an End", state, err)
	}
	return *end
}

// ixStart opens a waiting session as token and returns its connection.
func ixStart(t *testing.T, fx *interactiveFx, token string, o interactive.Open) *websocket.Conn {
	t.Helper()
	ws, err := ixDial(t, fx.ts.URL, fx.ixURL(ixHost), token)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	ixSendOpen(t, ws, o)
	ixWantWaiting(t, ws)
	return ws
}

// ixRecord is the stored record of host, read raw.
func ixRecord(t *testing.T, fx *interactiveFx, host string) (provision.Record, []byte) {
	t.Helper()
	raw, _, err := fx.rel.Get(context.Background(), provision.RecordKey(fx.acct, "shop", host))
	if err != nil {
		t.Fatal(err)
	}
	var rec provision.Record
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	return rec, raw
}

func ixGrants(t *testing.T, fx *interactiveFx) []string {
	t.Helper()
	keys, err := fx.rel.List(context.Background(), interactive.Prefix(fx.acct, "shop"))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return keys
}

func ixEvents(t *testing.T, fx *interactiveFx, action string) []Event {
	t.Helper()
	evs, err := fx.st.Events(fx.acctID, "shop", 200)
	if err != nil {
		t.Fatal(err)
	}
	var out []Event
	for _, e := range evs {
		if e.Action == action {
			out = append(out, e)
		}
	}
	return out
}

// ixWaitEvents waits up to 10 seconds for n rows of action.
func ixWaitEvents(t *testing.T, fx *interactiveFx, action string, n int) []Event {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		evs := ixEvents(t, fx, action)
		if len(evs) >= n || time.Now().After(deadline) {
			if len(evs) != n {
				t.Fatalf("%d %s rows, want %d: %+v", len(evs), action, n, evs)
			}
			return evs
		}
		time.Sleep(10 * time.Millisecond)
	}
}

type ixEndDetail struct {
	ID      string    `json:"id"`
	Reason  string    `json:"reason"`
	Refused string    `json:"refused"`
	Exit    int       `json:"exit"`
	Started time.Time `json:"started"`
	Ended   time.Time `json:"ended"`
	Box     string    `json:"box"`
}

func ixEndRow(t *testing.T, e Event) ixEndDetail {
	t.Helper()
	var d ixEndDetail
	if err := json.Unmarshal([]byte(e.Detail), &d); err != nil {
		t.Fatalf("interactive-end detail %q: %v", e.Detail, err)
	}
	return d
}

// hubState is what the hub holds for id: "" (nothing), "reserved",
// "active", "ending" (its end's writes in flight), "pending" or "ended".
func hubState(h *interactiveHub, id string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if s, ok := h.byID[id]; ok {
		if s.active {
			return "active"
		}
		return "reserved"
	}
	if _, ok := h.ending[id]; ok {
		return "ending"
	}
	if _, ok := h.endPending[id]; ok {
		return "pending"
	}
	if _, ok := h.ended[id]; ok {
		return "ended"
	}
	return ""
}

// hubCount is how many sessions the hub holds reserved or active.
func hubCount(h *interactiveHub) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.byID)
}

func hubSessionOf(h *interactiveHub, id string) *hubSession {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.byID[id]
}

// ixUnchanged is what a refused request must leave as it was.
type ixUnchanged struct {
	record []byte
	serial int64
}

func ixSnapshot(t *testing.T, fx *interactiveFx, host string) ixUnchanged {
	t.Helper()
	snap := ixUnchanged{serial: serial(t, fx.consoleFixture)}
	if raw, _, err := fx.rel.Get(context.Background(), provision.RecordKey(fx.acct, "shop", host)); err == nil {
		snap.record = raw
	}
	return snap
}

func ixNothingWritten(t *testing.T, fx *interactiveFx, host string, snap ixUnchanged) {
	t.Helper()
	raw, _, _ := fx.rel.Get(context.Background(), provision.RecordKey(fx.acct, "shop", host))
	if string(raw) != string(snap.record) {
		t.Errorf("the record changed:\n%s\nwas\n%s", raw, snap.record)
	}
	if g := ixGrants(t, fx); len(g) != 0 {
		t.Errorf("grant objects %v", g)
	}
	if evs := append(ixEvents(t, fx, "interactive-start"), ixEvents(t, fx, "interactive-end")...); len(evs) != 0 {
		t.Errorf("audit rows %+v", evs)
	}
	if got := serial(t, fx.consoleFixture); got != snap.serial {
		t.Errorf("serial %d, want %d", got, snap.serial)
	}
}

func ixGet(t *testing.T, fx *interactiveFx, host, token string) (int, http.Header, string) {
	t.Helper()
	return rawReq(t, http.MethodGet, fx.ixURL(host), token, "")
}

// TestInteractiveRefusalsInOrder walks the door's refusals 1 to 11 with every
// later one also failing, so each answer proves it comes before the rest;
// then fixes it and goes on. Nothing is written by any of them but its
// interactive-refused row (TestEveryRefusalWritesOneRefusedRow).
func TestInteractiveRefusalsInOrder(t *testing.T) {
	fx := newInteractiveFx(t, 7, "code-ix-order")
	ixPasskeyOff(t, fx)
	t.Cleanup(func() { fx.srv.interactive.sessions.Wait() })
	ctx := context.Background()
	s := fx.srv
	no := false
	// The record, broken for refusals 7 to 11: pooled (7), moving (8), an
	// uncommitted import (10) and a live marker (11); the setting is off (9).
	const liveID = "tty_aaaaaaaaaaaaaaaaaaaaaaaaaa"
	broken := provision.Record{Host: ixHost, Channel: "stable", Region: "uk", Pool: "shop",
		Move:        &provision.MoveState{ID: "mv_1", To: "ie"},
		Seed:        &provision.SeedSource{Kind: seeds.KindImport, State: seeds.StatePlaced},
		Interactive: &provision.InteractiveState{ID: liveID, By: "bob@keymail.dev", Console: s.bootID, PickupBy: time.Now().Add(time.Minute)},
	}
	s.interactive.reserve(&hubSession{id: liveID, acct: fx.acct, app: "shop", host: ixHost})
	_ = no

	type step struct {
		name   string
		token  string
		host   string
		status int
		msg    string
		fix    func()
	}
	stranger := cliToken(t, fx.consoleFixture, "mallory@keymail.dev", "code-ix-order-stranger")
	realRel, realKey := s.cfg.Releases, s.cfg.Key

	// 1. Not a person. The mux's gate refuses a service credential first
	// (the route's zero role set); the handler's own check answers 404 for
	// any principal that is not a person.
	svc := serviceToken(t, fx.st, fx.acctID, "ci-admin", "shop", "admin")
	if code, _, out := ixGet(t, fx, ixHost, svc); code != http.StatusForbidden || !strings.Contains(out, "closed to service credentials") {
		t.Fatalf("a service credential: %d %s, want the closed-door 403", code, out)
	}
	req := httptest.NewRequest(http.MethodGet, fx.ixURL(ixHost), nil)
	req.SetPathValue("account", fx.acct)
	req.SetPathValue("app", "shop")
	req.SetPathValue("host", ixHost)
	// The credential's own principal, a member of bah bound to shop: only
	// the handler's person check stands between it and the door.
	svcP, ok := fx.st.CLIPrincipal(svc, time.Now())
	if !ok || svcP.Kind != PrincipalService {
		t.Fatalf("the service credential resolves to %+v", svcP)
	}
	req = req.WithContext(context.WithValue(req.Context(), cliRouteKey{}, svcP))
	rec := httptest.NewRecorder()
	s.handleAPIInteractive(rec, req)
	assertNotFound(t, "1 not a person", canonicalNotFound(t), rec.Code, rec.Header(), rec.Body.String())

	// From here the record exists, broken for 7 to 11, and the bucket and
	// key are taken away for 5.
	ixPutRecord(t, fx, broken)
	snap := ixSnapshot(t, fx, ixHost)

	// 2. Membership: a stranger gets the byte-identical 404.
	s.cfg.HostClaim = true
	s.cli.instances = newRateLimiter(1, cliRateWindow)
	s.cli.instances.allow(hashToken(fx.alice), time.Now())
	code, h, out := ixGet(t, fx, ixHost, stranger)
	assertNotFound(t, "2 a stranger", canonicalNotFound(t), code, h, out)
	ixNothingWritten(t, fx, ixHost, snap)

	steps := []step{
		{"3 host claims", fx.alice, ixHost, http.StatusConflict, claimInteractiveUnsupportedMsg, func() { s.cfg.HostClaim = false }},
		{"4 rate", fx.alice, ixHost, http.StatusTooManyRequests, runTooManyMsg, func() {
			s.cli.instances = newRateLimiter(1000, cliRateWindow)
			s.cfg.Releases = nil
		}},
		{"5 no bucket", fx.alice, ixHost, http.StatusServiceUnavailable, "could not open the session. try again", func() {
			s.cfg.Releases = realRel
			s.cfg.Key = nil
		}},
		{"5 no key", fx.alice, ixHost, http.StatusServiceUnavailable, "interactive sessions need this console to hold the release signing key", func() { s.cfg.Key = realKey }},
		{"6 host shape", fx.alice, "Not_A_Host", http.StatusNotFound, "Not_A_Host is not an instance of shop", nil},
		{"6 no record", fx.alice, "other.example.com", http.StatusNotFound, "other.example.com is not an instance of shop", nil},
		{"7 class", fx.alice, ixHost, http.StatusConflict, ixHost + " is a pooled instance. carlos run works on instances with a process of their own", func() {
			broken.Pool = ""
			ixPutRecord(t, fx, broken)
		}},
		{"8 moving", fx.alice, ixHost, http.StatusConflict, runMovingMsg(ixHost), func() {
			broken.Move = nil
			ixPutRecord(t, fx, broken)
		}},
		{"9 setting off", fx.alice, ixHost, http.StatusConflict, "interactive sessions are off for shop. an owner can turn them on with carlos apps set shop --interactive on", func() {
			if _, err := appconfig.SetInteractive(ctx, fx.rel, fx.acct, "shop", true); err != nil {
				t.Fatal(err)
			}
		}},
		{"10 uncommitted import", fx.alice, ixHost, http.StatusConflict, runImportMsg(ixHost), func() {
			broken.Seed = nil
			ixPutRecord(t, fx, broken)
		}},
		{"11 a live marker", fx.alice, ixHost, http.StatusConflict, ixHost + " already has an interactive session open, started by bob@keymail.dev", nil},
	}
	// The host's shape is checked before the bucket is read at all.
	var gets atomic.Int64
	ds := fx.rel.(*deletableStore)
	for _, st := range steps {
		snap = ixSnapshot(t, fx, ixHost)
		gets.Store(0)
		ds.setGetHook(func(context.Context, string) error { gets.Add(1); return nil })
		code, _, out := ixGet(t, fx, st.host, st.token)
		ds.setGetHook(nil)
		if st.host == "Not_A_Host" && gets.Load() != 0 {
			t.Errorf("%s: the bucket was read %d times before the refusal", st.name, gets.Load())
		}
		if code != st.status || interactiveError(t, out) != st.msg {
			t.Errorf("%s: %d %s, want %d %q", st.name, code, out, st.status, st.msg)
		}
		ixNothingWritten(t, fx, ixHost, snap)
		if st.fix != nil {
			st.fix()
		}
	}
	// With the live marker's session gone from the hub, the same request is
	// admitted: the walk's world was otherwise whole. release only dropped
	// the hub's copy, so the admission's write still finds Bob's marker in
	// the record and owes it an end row of its own: lost, alongside Alice's
	// new session ending cancelled.
	s.interactive.release(liveID)
	ws := ixStart(t, fx, fx.alice, ixOpenArgv())
	defer ws.Close()
	after, _ := ixRecord(t, fx, ixHost)
	if after.Interactive == nil || after.Interactive.ID == liveID {
		t.Fatalf("the admitted session's marker: %+v, want a fresh id replacing %s", after.Interactive, liveID)
	}
	newID := after.Interactive.ID
	ws.Close()

	// Exactly one end row for each of the two known ids, and nothing else:
	// Bob's old marker lost, Alice's new session cancelled.
	want := map[string]struct{ reason, by string }{
		liveID: {interactive.EndLost, "bob@keymail.dev"},
		newID:  {interactive.EndCancelled, "alice@keymail.dev"},
	}
	seen := map[string]bool{}
	for _, e := range ixWaitEvents(t, fx, "interactive-end", 2) {
		d := ixEndRow(t, e)
		if seen[d.ID] {
			t.Fatalf("interactive-end: a second row for %s: %+v", d.ID, e)
		}
		seen[d.ID] = true
		w, ok := want[d.ID]
		if !ok {
			t.Fatalf("interactive-end: unknown id %s: %+v", d.ID, e)
		}
		if d.Reason != w.reason || e.Address != w.by {
			t.Errorf("interactive-end %s: reason %q by %q, want %q by %q", d.ID, d.Reason, e.Address, w.reason, w.by)
		}
	}
	for id := range want {
		if !seen[id] {
			t.Errorf("interactive-end: no row for %s", id)
		}
	}
}

func TestInteractiveOnAHostClaimConsole(t *testing.T) {
	fx := newIxFx(t, "code-ix-claim")
	fx.srv.cfg.HostClaim = true
	var gets atomic.Int64
	fx.rel.(*deletableStore).setGetHook(func(context.Context, string) error { gets.Add(1); return nil })
	code, _, out := ixGet(t, fx, ixHost, fx.alice)
	if code != http.StatusConflict || interactiveError(t, out) != claimInteractiveUnsupportedMsg {
		t.Fatalf("%d %s, want 409 %q", code, out, claimInteractiveUnsupportedMsg)
	}
	if n := gets.Load(); n != 0 {
		t.Fatalf("the host-claim refusal read the bucket %d times, want none", n)
	}
}

func TestInteractiveAdmitsAndWaits(t *testing.T) {
	fx := newIxFx(t, "code-ix-admit")
	before := serial(t, fx.consoleFixture)
	start := time.Now()
	ws := ixStart(t, fx, fx.alice, ixOpenArgv())
	rec, _ := ixRecord(t, fx, ixHost)
	m := rec.Interactive
	if m == nil || !interactive.ValidID(m.ID) || m.Console != fx.srv.bootID || m.By != "alice@keymail.dev" {
		t.Fatalf("marker %+v, want this console's boot %q and alice", m, fx.srv.bootID)
	}
	if d := m.PickupBy.Sub(start); d < 59*time.Second || d > 61*time.Second+5*time.Second {
		t.Errorf("PickupBy is %v after the request, want about 60 s", d)
	}
	wire, _, err := fx.rel.Get(context.Background(), interactive.GrantKey(fx.acct, "shop", m.ID))
	if err != nil {
		t.Fatalf("the grant: %v", err)
	}
	g, err := interactive.VerifyGrant(fx.pub, wire, time.Now())
	if err != nil {
		t.Fatalf("the grant does not verify under the release key: %v", err)
	}
	inc, _ := provision.Incarnation(fx.acct, "shop", ixHost, rec.CreatedAt)
	if g.ID != m.ID || g.Account != fx.acct || g.App != "shop" || g.Host != ixHost || g.Incarnation != inc ||
		g.Attach != fx.ts.URL+"/api/box/interactive/"+m.ID || g.By != "alice@keymail.dev" || !g.PickupBy.Equal(m.PickupBy) {
		t.Fatalf("grant %+v, marker %+v", g, m)
	}
	sess := hubSessionOf(fx.srv.interactive, m.ID)
	if sess == nil || !sess.active || !interactive.TokenMatches(g.Token, sess.tokenHash) || sess.incarnation != inc || sess.fleet != "" {
		t.Fatalf("hub session %+v", sess)
	}
	evs := ixEvents(t, fx, "interactive-start")
	if len(evs) != 1 || evs[0].Target != ixHost || evs[0].Address != "alice@keymail.dev" {
		t.Fatalf("interactive-start rows %+v", evs)
	}
	var d struct {
		ID      string   `json:"id"`
		Argv    []string `json:"argv"`
		Process string   `json:"process"`
		Version string   `json:"version"`
	}
	if err := json.Unmarshal([]byte(evs[0].Detail), &d); err != nil || d.ID != m.ID || strings.Join(d.Argv, " ") != "bin/rails db:migrate:status" || d.Process != "" {
		t.Fatalf("interactive-start detail %q: %v", evs[0].Detail, err)
	}
	if got := serial(t, fx.consoleFixture); got != before+1 {
		t.Fatalf("serial %d, want %d", got, before+1)
	}
	ws.Close()
	ixWaitEvents(t, fx, "interactive-end", 1)
}

func TestInteractiveAdmitsARootfsResident(t *testing.T) {
	fx := newIxFx(t, "code-ix-rootfs")
	no := false
	ixPutRecord(t, fx, provision.Record{Host: ixHost, Channel: "stable", Runtime: provision.RuntimeRootfsV1, Hibernate: &no, Region: "uk"})
	ws := ixStart(t, fx, fx.alice, ixOpenArgv())
	ws.Close()
	ixWaitEvents(t, fx, "interactive-end", 1)
}

func TestInteractiveAdmitsAFleetInstance(t *testing.T) {
	fx := newIxFx(t, "code-ix-fleet")
	no := false
	ixPutRecord(t, fx, provision.Record{Host: ixHost, Channel: "stable", Runtime: provision.RuntimeRootfsV1, Hibernate: &no, Region: "fleet/home"})
	ws := ixStart(t, fx, fx.alice, ixOpenArgv())
	rec, _ := ixRecord(t, fx, ixHost)
	if sess := hubSessionOf(fx.srv.interactive, rec.Interactive.ID); sess == nil || sess.fleet != "home" {
		t.Fatalf("hub session %+v, want fleet home", sess)
	}
	// A run on the same record is admitted beside the session (Task 16:
	// runs reach fleet boxes over the run door).
	status, body := postRun(t, fx.runsURL(ixHost), fx.alice, okMeta(), nil)
	if status != http.StatusAccepted {
		t.Fatalf("a run on the fleet record: %d %s, want 202", status, body)
	}
	ws.Close()
	ixWaitEvents(t, fx, "interactive-end", 1)
}

func TestInteractiveRefusedWhenTheAppDisallows(t *testing.T) {
	fx := newIxFx(t, "code-ix-off")
	if _, err := appconfig.SetInteractive(context.Background(), fx.rel, fx.acct, "shop", false); err != nil {
		t.Fatal(err)
	}
	snap := ixSnapshot(t, fx, ixHost)
	code, _, out := ixGet(t, fx, ixHost, fx.alice)
	if want := "interactive sessions are off for shop. an owner can turn them on with carlos apps set shop --interactive on"; code != http.StatusConflict || interactiveError(t, out) != want {
		t.Fatalf("%d %s, want 409 %q", code, out, want)
	}
	ixNothingWritten(t, fx, ixHost, snap)
	if code, out := fx.put(t, fx.owner, `{"interactive":true}`); code != http.StatusOK {
		t.Fatalf("owner on = %d %s", code, out)
	}
	// Turning interactive on starts gated (passkey gate spec §6.2); this
	// test is about the setting, so the owner's loosening lands again.
	ixPasskeyOff(t, fx)
	ws := ixStart(t, fx, fx.alice, ixOpenArgv())
	ws.Close()
	ixWaitEvents(t, fx, "interactive-end", 1)
}

// shipShopRootfs ships and promotes to stable a rootfs release of bah's
// shop, with a console process when console is not nil.
func shipShopRootfs(t *testing.T, fx *interactiveFx, version string, console []string) {
	t.Helper()
	ctx := context.Background()
	procs := map[string]release.Process{release.ProcessWeb: {Command: []string{"/rails/bin/web"}}}
	if console != nil {
		procs[release.ProcessConsole] = release.Process{Command: console, WorkingDir: "/rails"}
	}
	m := release.Manifest{Schema: 1, App: "shop", Version: version, Kind: release.KindRootfs, BuiltAt: "2026-10-24T10:00:00Z",
		Artifacts: map[string]release.Artifact{release.RootfsArtifactKey: {File: release.RootfsArtifactFile}},
		Processes: procs}
	if err := release.Ship(ctx, fx.rel, fx.acct, m, map[string][]byte{release.RootfsArtifactKey: []byte("hsqs" + version)}); err != nil {
		t.Fatal(err)
	}
	if err := release.Promote(ctx, fx.rel, fx.priv, fx.acct, "shop", "stable", version); err != nil {
		t.Fatal(err)
	}
}

func TestConsoleProcessResolvesFromTheManifest(t *testing.T) {
	fx := newIxFx(t, "code-ix-console")
	no := false
	ixPutRecord(t, fx, provision.Record{Host: ixHost, Channel: "stable", Runtime: provision.RuntimeRootfsV1, Hibernate: &no, Region: "uk"})
	console := interactive.Open{Schema: 1, Process: release.ProcessConsole, Term: "xterm-256color", Cols: 120, Rows: 40}

	// A release with no console process: refused, with nothing left behind.
	shipShopRootfs(t, fx, "r1", nil)
	snap := ixSnapshot(t, fx, ixHost)
	ws, err := ixDial(t, fx.ts.URL, fx.ixURL(ixHost), fx.alice)
	if err != nil {
		t.Fatal(err)
	}
	ixSendOpen(t, ws, console)
	want := ixHost + " runs a release that declares no console process. add a console entry to processes in the app's manifest, or name the command: carlos run -it --app shop --instance " + ixHost + " -- <command>"
	if e := ixWantEnd(t, ws); e.Reason != interactive.EndRefused || e.Detail != want {
		t.Fatalf("end %+v, want refused %q", e, want)
	}
	ixNothingWritten(t, fx, ixHost, snap)
	if n := hubCount(fx.srv.interactive); n != 0 {
		t.Fatalf("the hub holds %d sessions", n)
	}

	shipShopRootfs(t, fx, "r2", []string{"bin/rails", "console"})
	ws = ixStart(t, fx, fx.alice, console)
	rec, _ := ixRecord(t, fx, ixHost)
	sess := hubSessionOf(fx.srv.interactive, rec.Interactive.ID)
	if sess == nil || strings.Join(sess.argv, " ") != "bin/rails console" {
		t.Fatalf("hub session %+v, want argv bin/rails console", sess)
	}
	// The Open is kept as the CLI sent it: the box runs the declared
	// process with its own env and working directory.
	if sess.open.Process != release.ProcessConsole || sess.open.Argv != nil || sess.open.Cols != 120 || sess.open.Rows != 40 {
		t.Fatalf("hub session open %+v, want Process console and no argv", sess.open)
	}
	var d struct {
		Argv    []string `json:"argv"`
		Process string   `json:"process"`
		Version string   `json:"version"`
	}
	evs := ixEvents(t, fx, "interactive-start")
	if len(evs) != 1 || json.Unmarshal([]byte(evs[0].Detail), &d) != nil || strings.Join(d.Argv, " ") != "bin/rails console" || d.Process != "console" || d.Version != "r2" {
		t.Fatalf("interactive-start rows %+v", evs)
	}
	ws.Close()
	ixWaitEvents(t, fx, "interactive-end", 1)
}

func TestInteractiveMalformedOpenEndsRefused(t *testing.T) {
	fx := newIxFx(t, "code-ix-malformed")
	for name, o := range map[string]interactive.Open{
		"schema":       {Schema: 2, Argv: []string{"sh"}},
		"no command":   {Schema: 1},
		"both":         {Schema: 1, Argv: []string{"sh"}, Process: release.ProcessConsole},
		"bad process":  {Schema: 1, Process: "web"},
		"bad terminal": {Schema: 1, Argv: []string{"sh"}, Term: "x y"},
		"too wide":     {Schema: 1, Argv: []string{"sh"}, Cols: 1001, Rows: 24},
	} {
		snap := ixSnapshot(t, fx, ixHost)
		ws, err := ixDial(t, fx.ts.URL, fx.ixURL(ixHost), fx.alice)
		if err != nil {
			t.Fatal(err)
		}
		ixSendOpen(t, ws, o)
		if e := ixWantEnd(t, ws); e.Reason != interactive.EndRefused || e.Detail != "the session request is malformed" {
			t.Errorf("%s: end %+v, want refused with RFS-6-C36", name, e)
		}
		ixNothingWritten(t, fx, ixHost, snap)
	}
	// A frame that is not an Open is refused the same way.
	ws, err := ixDial(t, fx.ts.URL, fx.ixURL(ixHost), fx.alice)
	if err != nil {
		t.Fatal(err)
	}
	if err := interactive.Send(ws, interactive.KindData, []byte("ls\n")); err != nil {
		t.Fatal(err)
	}
	if e := ixWantEnd(t, ws); e.Reason != interactive.EndRefused || e.Detail != "the session request is malformed" {
		t.Fatalf("data first: end %+v", e)
	}
}

func TestPickupWindowExpiresTheSession(t *testing.T) {
	fx := newIxFx(t, "code-ix-expire")
	fx.srv.interactive.pickupWindow = 300 * time.Millisecond
	ws := ixStart(t, fx, fx.alice, ixOpenArgv())
	rec, _ := ixRecord(t, fx, ixHost)
	id := rec.Interactive.ID
	e := ixWantEnd(t, ws)
	if e.Reason != interactive.EndExpired || e.Ended.IsZero() {
		t.Fatalf("end %+v, want expired", e)
	}
	evs := ixWaitEvents(t, fx, "interactive-end", 1)
	if d := ixEndRow(t, evs[0]); d.ID != id || d.Reason != interactive.EndExpired {
		t.Fatalf("interactive-end %+v", d)
	}
	if rec, _ := ixRecord(t, fx, ixHost); rec.Interactive != nil {
		t.Fatalf("marker %+v left after expiry", rec.Interactive)
	}
	if g := ixGrants(t, fx); len(g) != 0 {
		t.Fatalf("grants %v left after expiry", g)
	}
	ixWaitHub(t, fx.srv.interactive, id, "ended")
	fx.srv.interactive.pickupWindow = 0
	ws = ixStart(t, fx, fx.alice, ixOpenArgv())
	ws.Close()
	ixWaitEvents(t, fx, "interactive-end", 2)
}

func TestCancelledBeforePickup(t *testing.T) {
	fx := newIxFx(t, "code-ix-cancel")
	ws := ixStart(t, fx, fx.alice, ixOpenArgv())
	rec, _ := ixRecord(t, fx, ixHost)
	id := rec.Interactive.ID
	ws.Close()
	evs := ixWaitEvents(t, fx, "interactive-end", 1)
	if d := ixEndRow(t, evs[0]); d.ID != id || d.Reason != interactive.EndCancelled {
		t.Fatalf("interactive-end %+v", d)
	}
	if rec, _ := ixRecord(t, fx, ixHost); rec.Interactive != nil {
		t.Fatalf("marker %+v left after the cancel", rec.Interactive)
	}
	if g := ixGrants(t, fx); len(g) != 0 {
		t.Fatalf("grants %v left after the cancel", g)
	}
	ixWaitHub(t, fx.srv.interactive, id, "ended")
}

func TestAdmissionReplacesAMarkerFromAnotherConsoleBoot(t *testing.T) {
	fx := newIxFx(t, "code-ix-oldboot")
	const old = "tty_bbbbbbbbbbbbbbbbbbbbbbbbbb"
	ixPutRecord(t, fx, provision.Record{Host: ixHost, Channel: "stable", Region: "uk",
		Interactive: &provision.InteractiveState{ID: old, By: "bob@keymail.dev", Console: "old", PickupBy: time.Now().Add(time.Minute)}})
	ws := ixStart(t, fx, fx.alice, ixOpenArgv())
	rec, _ := ixRecord(t, fx, ixHost)
	if rec.Interactive == nil || rec.Interactive.ID == old || rec.Interactive.Console != fx.srv.bootID || rec.Interactive.By != "alice@keymail.dev" {
		t.Fatalf("marker %+v, want this boot's session replacing %s", rec.Interactive, old)
	}
	// Fix round 1, P2 3: the replaced session's end row, lost, as bob's.
	evs := ixEvents(t, fx, "interactive-end")
	if len(evs) != 1 || evs[0].Address != "bob@keymail.dev" || evs[0].Target != ixHost {
		t.Fatalf("end rows %+v, want one for bob's replaced session", evs)
	}
	if d := ixEndRow(t, evs[0]); d.ID != old || d.Reason != interactive.EndLost || d.Ended.IsZero() {
		t.Fatalf("end row %+v, want %s lost", d, old)
	}
	ws.Close()
	ixWaitEvents(t, fx, "interactive-end", 2)

	// A replaced session whose end row exists already gets no second one.
	const ended = "tty_dddddddddddddddddddddddddd"
	ixWaitHub(t, fx.srv.interactive, rec.Interactive.ID, "ended")
	ixPutRecord(t, fx, provision.Record{Host: ixHost, Channel: "stable", Region: "uk",
		Interactive: &provision.InteractiveState{ID: ended, By: "bob@keymail.dev", Console: "old", PickupBy: time.Now().Add(time.Minute)}})
	if err := fx.st.RecordActivity(fx.acctID, "shop", "bob@keymail.dev", Activity{Action: "interactive-end", TargetType: "instance", Target: ixHost,
		Detail: interactiveEndDetail(ended, interactive.End{Reason: interactive.EndExited, Ended: time.Now().UTC()})}, time.Now()); err != nil {
		t.Fatal(err)
	}
	ws = ixStart(t, fx, fx.alice, ixOpenArgv())
	n := 0
	for _, e := range ixEvents(t, fx, "interactive-end") {
		if ixEndRow(t, e).ID == ended {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("%d end rows for %s, want its one", n, ended)
	}
	ws.Close()
	ixWaitEvents(t, fx, "interactive-end", 4)
}

// A pending end's marker is not live, so an admission replaces it; the
// replaced session's row is its own end step's, written once by the sweep
// with its own reason, never lost.
func TestAdmissionLeavesAPendingEndsRowToItsOwner(t *testing.T) {
	fx := newIxFx(t, "code-ix-pendrow")
	h := fx.srv.interactive
	const id = "tty_ffffffffffffffffffffffffff"
	m := &provision.InteractiveState{ID: id, By: "bob@keymail.dev", Console: fx.srv.bootID, PickupBy: time.Now().Add(time.Minute)}
	ixPutRecord(t, fx, provision.Record{Host: ixHost, Channel: "stable", Region: "uk", Interactive: m})
	acct, err := fx.st.AccountBySqid(fx.acct)
	if err != nil || acct == nil {
		t.Fatal(acct, err)
	}
	h.pend(&hubSession{id: id, acct: fx.acct, app: "shop", host: ixHost, by: "bob@keymail.dev", account: acct, pickupBy: m.PickupBy},
		interactive.End{Reason: interactive.EndExited, Ended: time.Now().UTC()})
	ws := ixStart(t, fx, fx.alice, ixOpenArgv())
	if evs := ixEvents(t, fx, "interactive-end"); len(evs) != 0 {
		t.Fatalf("the admission wrote %+v for a pending end", evs)
	}
	ixSweepAt(fx, time.Now())
	evs := ixEvents(t, fx, "interactive-end")
	if len(evs) != 1 || ixEndRow(t, evs[0]).ID != id || ixEndRow(t, evs[0]).Reason != interactive.EndExited {
		t.Fatalf("end rows %+v, want %s's own exited", evs, id)
	}
	ws.Close()
	ixWaitEvents(t, fx, "interactive-end", 2)
}

// ixAttempt is one client's go at a session, run on its own goroutine.
type ixAttempt struct {
	status  int // the 409 before the upgrade, 0 once upgraded
	msg     string
	waiting bool
	end     *interactive.End
	ws      *websocket.Conn
	err     error
}

func ixTry(t *testing.T, fx *interactiveFx, token string) ixAttempt {
	ws, err := ixDial(t, fx.ts.URL, fx.ixURL(ixHost), token)
	if err != nil {
		// Refused before the upgrade: ask again for the body.
		code, _, out := rawReq(t, http.MethodGet, fx.ixURL(ixHost), token, "")
		var e struct{ Error string }
		_ = json.Unmarshal([]byte(out), &e)
		return ixAttempt{status: code, msg: e.Error}
	}
	if err := interactive.SendJSON(ws, interactive.KindOpen, ixOpenArgv()); err != nil {
		return ixAttempt{err: err}
	}
	state, end, err := ixNext(ws)
	return ixAttempt{waiting: state == interactive.StateWaiting, end: end, ws: ws, err: err}
}

func TestTwoSessionsRaceOneAdmission(t *testing.T) {
	busy := func(by string) string { return ixHost + " already has an interactive session open, started by " + by }
	who := map[int]string{0: "alice@keymail.dev", 1: "paul@keymail.dev"}
	check := func(t *testing.T, res [2]ixAttempt) {
		t.Helper()
		won := -1
		for i, r := range res {
			if r.err != nil {
				t.Fatalf("client %d: %v", i, r.err)
			}
			if r.waiting {
				if won >= 0 {
					t.Fatalf("both clients are waiting")
				}
				won = i
			}
		}
		if won < 0 {
			t.Fatalf("no client is waiting: %+v", res)
		}
		lost := res[1-won]
		switch {
		case lost.status == http.StatusConflict && lost.msg == busy(who[won]):
		case lost.end != nil && lost.end.Reason == interactive.EndRefused && lost.end.Refused == interactive.RefusedBusy && lost.end.Detail == busy(who[won]):
		default:
			t.Fatalf("the loser got %+v, want 409 or End refused %q", lost, busy(who[won]))
		}
	}
	run := func(t *testing.T, fx *interactiveFx) [2]ixAttempt {
		var res [2]ixAttempt
		var wg sync.WaitGroup
		for i, tok := range []string{fx.alice, fx.owner} {
			wg.Add(1)
			go func() { defer wg.Done(); res[i] = ixTry(t, fx, tok) }()
		}
		wg.Wait()
		return res
	}
	t.Run("at once", func(t *testing.T) {
		fx := newIxFx(t, "code-ix-race")
		check(t, run(t, fx))
		if evs := ixEvents(t, fx, "interactive-start"); len(evs) != 1 {
			t.Fatalf("%d interactive-start rows, want 1", len(evs))
		}
	})
	t.Run("both past the door", func(t *testing.T) {
		// Both pass the checks before either CAS: the CAS decides.
		fx := newIxFx(t, "code-ix-race-cas")
		var arrived sync.WaitGroup
		arrived.Add(2)
		fx.srv.interactive.afterChecks = func() { arrived.Done(); arrived.Wait() }
		res := run(t, fx)
		check(t, res)
		if res[0].status != 0 || res[1].status != 0 {
			t.Fatalf("a client was refused before the upgrade: %+v", res)
		}
		if g := ixGrants(t, fx); len(g) != 1 {
			t.Fatalf("grants %v, want the winner's only", g)
		}
		// The loser's CAS read the winner's live marker: it owes the winner
		// no row (fix round 2), so a sweep writes none and the winner's own
		// end writes its one row.
		h := fx.srv.interactive
		h.mu.Lock()
		pending := len(h.endPending)
		h.mu.Unlock()
		if pending != 0 {
			t.Fatalf("the hub has %d pending ends, want none", pending)
		}
		fx.srv.runSweepPass(context.Background(), time.Now(), false)
		if evs := ixEvents(t, fx, "interactive-end"); len(evs) != 0 {
			t.Fatalf("rows %+v while the winner waits", evs)
		}
		for _, r := range res {
			if r.waiting {
				r.ws.Close()
			}
		}
		evs := ixWaitEvents(t, fx, "interactive-end", 1)
		if d := ixEndRow(t, evs[0]); d.Reason != interactive.EndCancelled {
			t.Fatalf("the winner's row %+v, want its own cancelled", d)
		}
	})
}

// TestAdmissionHoldsItsReservationUntilRegistered is finding 10: A's id is
// reserved in the hub before its record CAS, so from the moment the CAS
// lands every other admission on this console finds the marker live.
func TestAdmissionHoldsItsReservationUntilRegistered(t *testing.T) {
	fx := newIxFx(t, "code-ix-reserve")
	h := fx.srv.interactive
	// B arrives first and is held just past its door checks, which see no
	// marker.
	var checks atomic.Int32
	bChecked, bGo := make(chan struct{}), make(chan struct{})
	h.afterChecks = func() {
		if checks.Add(1) == 1 {
			close(bChecked)
			<-bGo
		}
	}
	aAdmitted, aGo := make(chan struct{}), make(chan struct{})
	h.afterAdmit = func(string) {
		close(aAdmitted)
		<-aGo
	}
	var b ixAttempt
	bDone := make(chan struct{})
	go func() { defer close(bDone); b = ixTry(t, fx, fx.owner) }()
	waitForSignal(t, bChecked, "B's door checks")

	// A passes the door and lands its CAS, then is held before activate.
	var a ixAttempt
	aDone := make(chan struct{})
	go func() { defer close(aDone); a = ixTry(t, fx, fx.alice) }()
	waitForSignal(t, aAdmitted, "A's record CAS")
	rec, _ := ixRecord(t, fx, ixHost)
	if rec.Interactive == nil || hubState(h, rec.Interactive.ID) != "reserved" {
		t.Fatalf("marker %+v, hub %q: want A's id reserved", rec.Interactive, hubState(h, rec.Interactive.ID))
	}
	aID := rec.Interactive.ID

	// (a) C, a fresh request now: refused at the door, naming A's caller.
	busy := ixHost + " already has an interactive session open, started by alice@keymail.dev"
	snap := ixSnapshot(t, fx, ixHost)
	code, _, out := ixGet(t, fx, ixHost, fx.owner)
	if code != http.StatusConflict || interactiveError(t, out) != busy {
		t.Fatalf("(a) %d %s, want 409 %q", code, out, busy)
	}
	if raw, _, _ := fx.rel.Get(context.Background(), provision.RecordKey(fx.acct, "shop", ixHost)); string(raw) != string(snap.record) {
		t.Fatal("(a) the refused request changed the record")
	}

	// (b) B goes on: its own CAS finds A's marker live.
	close(bGo)
	<-bDone
	if b.err != nil || b.end == nil || b.end.Reason != interactive.EndRefused || b.end.Detail != busy {
		t.Fatalf("(b) B got %+v, want End refused %q", b, busy)
	}

	close(aGo)
	<-aDone
	if a.err != nil || !a.waiting {
		t.Fatalf("A got %+v, want waiting", a)
	}
	rec, _ = ixRecord(t, fx, ixHost)
	if rec.Interactive == nil || rec.Interactive.ID != aID {
		t.Fatalf("marker %+v, want A's %s", rec.Interactive, aID)
	}
	if evs := ixEvents(t, fx, "interactive-start"); len(evs) != 1 {
		t.Fatalf("%d interactive-start rows, want 1", len(evs))
	}
	if g := ixGrants(t, fx); len(g) != 1 || g[0] != interactive.GrantKey(fx.acct, "shop", aID) {
		t.Fatalf("grants %v, want A's only", g)
	}
	// B's reservation is released as B's goroutine returns, after its End:
	// wait for that change, not a read at once.
	ixWaitHubUntil(t, h, "B's reservation released and A active", func() bool {
		return hubCount(h) == 1 && hubState(h, aID) == "active"
	})
	a.ws.Close()
	ixWaitEvents(t, fx, "interactive-end", 1)
}

// ixReservation watches one admission's reservation through the hub's
// seams: the id reserved, and an event when that id is released. A refused
// admission releases its reservation as serveInteractive returns, just after
// the CLI has its End, so a test reads the hub only after the event.
type ixReservation struct {
	id       atomic.Value
	released chan struct{}
}

func ixWatchReservation(h *interactiveHub) *ixReservation {
	r := &ixReservation{released: make(chan struct{})}
	var once sync.Once
	h.afterReserve = func(id string) { r.id.Store(id) }
	h.afterRelease = func(id string) {
		if got, _ := r.id.Load().(string); got == id {
			once.Do(func() { close(r.released) })
		}
	}
	return r
}

// waitReleased waits for the release (failing after waitForSignal's bound,
// which a reservation that is never released, a leak, hits) and returns
// the id.
func (r *ixReservation) waitReleased(t *testing.T) string {
	t.Helper()
	waitForSignal(t, r.released, "the reservation's release")
	id, _ := r.id.Load().(string)
	return id
}

func TestAFailedAdmissionReleasesItsReservation(t *testing.T) {
	fx := newIxFx(t, "code-ix-failed")
	ws, err := ixDial(t, fx.ts.URL, fx.ixURL(ixHost), fx.alice)
	if err != nil {
		t.Fatal(err)
	}
	// The door's checks passed; a move begins before the admission.
	ixPutRecord(t, fx, provision.Record{Host: ixHost, Channel: "stable", Region: "uk", Move: &provision.MoveState{ID: "mv_1", To: "ie"}})
	watch := ixWatchReservation(fx.srv.interactive)
	snap := ixSnapshot(t, fx, ixHost)
	ixSendOpen(t, ws, ixOpenArgv())
	if e := ixWantEnd(t, ws); e.Reason != interactive.EndRefused || e.Detail != runMovingMsg(ixHost) {
		t.Fatalf("end %+v, want refused %q", e, runMovingMsg(ixHost))
	}
	ixNothingWritten(t, fx, ixHost, snap)
	reserved := watch.waitReleased(t)
	if reserved == "" || hubState(fx.srv.interactive, reserved) != "" || hubCount(fx.srv.interactive) != 0 {
		t.Fatalf("the hub still holds %q (%q)", reserved, hubState(fx.srv.interactive, reserved))
	}
	ixPutRecord(t, fx, provision.Record{Host: ixHost, Channel: "stable", Region: "uk"})
	ws = ixStart(t, fx, fx.alice, ixOpenArgv())
	ws.Close()
	ixWaitEvents(t, fx, "interactive-end", 1)
}

func TestTheSessionOutlivesTheServersReadTimeout(t *testing.T) {
	fx := newIxFx(t, "code-ix-readtimeout")
	// The Open is awaited for 400 ms, and the session then idles past both
	// that and the server's ReadTimeout.
	fx.srv.interactive.openWaitFor = 400 * time.Millisecond
	hs := NewHTTPServer(fx.srv)
	hs.ReadTimeout = 200 * time.Millisecond
	ts := httptest.NewUnstartedServer(fx.srv)
	ts.Config = hs
	ts.Start()
	t.Cleanup(ts.Close)
	u := ts.URL + "/api/cli/apps/" + fx.acct + "/shop/instances/" + ixHost + "/interactive"
	ws, err := ixDial(t, ts.URL, u, fx.alice)
	if err != nil {
		t.Fatal(err)
	}
	// The Open comes after the server's read deadline would have passed.
	time.Sleep(300 * time.Millisecond)
	ixSendOpen(t, ws, ixOpenArgv())
	ixWantWaiting(t, ws)
	time.Sleep(600 * time.Millisecond)
	if err := interactive.Send(ws, interactive.KindAlive, nil); err != nil {
		t.Fatal(err)
	}
	kind, _, err := ixRecv(ws)
	if err != nil || kind != interactive.KindAlive {
		t.Fatalf("after 600 ms idle: %q %v, want a keepalive back", kind, err)
	}
	if evs := ixEvents(t, fx, "interactive-end"); len(evs) != 0 {
		t.Fatalf("the session ended: %+v", evs)
	}
	ws.Close()
	ixWaitEvents(t, fx, "interactive-end", 1)
}

func TestPerfRingSkipsTheSessionDoor(t *testing.T) {
	for _, c := range []struct {
		method, path string
		skip         bool
	}{
		{http.MethodGet, "/api/cli/apps/bah/shop/instances/shop.example.com/interactive", true},
		{http.MethodGet, "/api/box/interactive/tty_aaaaaaaaaaaaaaaaaaaaaaaaaa", true},
		{http.MethodPut, "/api/cli/apps/bah/shop/interactive", false},
		{http.MethodPut, "/api/cli/apps/bah/shop/instances/shop.example.com/interactive", false},
		{http.MethodGet, "/api/cli/apps/bah/shop/instances/shop.example.com/runs", false},
		{http.MethodGet, "/healthz", true},
	} {
		if got := consolePerfSkip(httptest.NewRequest(c.method, c.path, nil)); got != c.skip {
			t.Errorf("%s %s: skip %v, want %v", c.method, c.path, got, c.skip)
		}
	}
}

// lostRecordPut lands the first conditional Put of a record carrying an
// interactive marker, then answers it as a lost race: S3's answer to a PUT
// the SDK retried after its first attempt had landed.
type lostRecordPut struct {
	release.Store
	key  string
	lost atomic.Bool
}

func (l *lostRecordPut) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	etag, err := l.Store.Put(ctx, key, body, ifMatch)
	if err == nil && key == l.key && ifMatch != "" && strings.Contains(string(body), `"interactive"`) && l.lost.CompareAndSwap(false, true) {
		return "", fmt.Errorf("the response was lost: %w", release.ErrCASConflict)
	}
	return etag, err
}

// TestAdmissionLandsThroughALostResponse: updateRecord's retry reads the
// marker this admission already wrote. Its id is reserved, so the marker is
// live, and the refusal names the admission's own id: that is the
// admission, not a busy instance.
func TestAdmissionLandsThroughALostResponse(t *testing.T) {
	var lost *lostRecordPut
	fx := newInteractiveFxWith(t, 7, "code-ix-lost", consoleFixtureOptions{WithKey: true, WrapReleases: func(s release.Store) release.Store {
		lost = &lostRecordPut{Store: s, key: provision.RecordKey("bah", "shop", ixHost)}
		return lost
	}})
	ixWorld(t, fx)
	ws := ixStart(t, fx, fx.alice, ixOpenArgv())
	if !lost.lost.Load() {
		t.Fatal("the record write's response was never lost: the test proves nothing")
	}
	rec, _ := ixRecord(t, fx, ixHost)
	if rec.Interactive == nil || hubState(fx.srv.interactive, rec.Interactive.ID) != "active" {
		t.Fatalf("marker %+v is not the active session", rec.Interactive)
	}
	if g := ixGrants(t, fx); len(g) != 1 || g[0] != interactive.GrantKey(fx.acct, "shop", rec.Interactive.ID) {
		t.Fatalf("grants %v", g)
	}
	if evs := ixEvents(t, fx, "interactive-start"); len(evs) != 1 {
		t.Fatalf("%d interactive-start rows", len(evs))
	}
	ws.Close()
	ixWaitEvents(t, fx, "interactive-end", 1)
}

// ixSweepAt is one run-sweep pass at now, as its worker runs it: a mutating
// lifetimes iteration. It reports whether the pass was admitted.
func ixSweepAt(fx *interactiveFx, now time.Time) bool {
	return fx.srv.lifetimesIteration(context.Background(), "run sweep", true, false, func(ctx context.Context) {
		fx.srv.runSweepPass(ctx, now, false)
	})
}

// ixWaitHub waits up to 10 seconds for id to reach state in the hub.
func ixWaitHub(t *testing.T, h *interactiveHub, id, state string) {
	t.Helper()
	ixWaitHubUntil(t, h, fmt.Sprintf("%s to be %q (it is %q)", id, state, hubState(h, id)), func() bool { return hubState(h, id) == state })
}

// hubWatch turns the hub's onChange seam into a broadcast: ch is closed,
// and replaced, on every change.
type hubWatch struct {
	mu sync.Mutex
	ch chan struct{}
}

// watchHub installs the test's change broadcast on h, once per test.
func watchHub(t *testing.T, h *interactiveHub) *hubWatch {
	h.mu.Lock()
	defer h.mu.Unlock()
	if w, ok := hubWatches.Load(h); ok {
		return w.(*hubWatch)
	}
	w := &hubWatch{ch: make(chan struct{})}
	hubWatches.Store(h, w)
	h.onChange = func() {
		w.mu.Lock()
		close(w.ch)
		w.ch = make(chan struct{})
		w.mu.Unlock()
	}
	t.Cleanup(func() { hubWatches.Delete(h) })
	return w
}

var hubWatches sync.Map // *interactiveHub -> *hubWatch

// ixWaitHubUntil waits until cond holds, re-checking it on each of the
// hub's change events (never on a timer). It fails after 10 seconds with
// no change that satisfies cond: the event never came.
func ixWaitHubUntil(t *testing.T, h *interactiveHub, what string, cond func() bool) {
	t.Helper()
	w := watchHub(t, h)
	timeout := time.NewTimer(10 * time.Second)
	defer timeout.Stop()
	for {
		w.mu.Lock()
		changed := w.ch
		w.mu.Unlock()
		if cond() {
			return
		}
		select {
		case <-changed:
		case <-timeout.C:
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// TestAFailedGrantDeleteKeepsTheEndPending (fix round 1, P2 1): an end's
// cleanup stays pending until every write it needs has landed. The bucket
// refuses the grant's DELETE once (an s3:DeleteObject Deny, through the
// fixture's real store): the end waits in endPending with no row; the next
// sweep pass deletes the grant and writes the one interactive-end row.
func TestAFailedGrantDeleteKeepsTheEndPending(t *testing.T) {
	fx := newIxFx(t, "code-ix-delete")
	h := fx.srv.interactive
	ws := ixStart(t, fx, fx.alice, ixOpenArgv())
	rec, _ := ixRecord(t, fx, ixHost)
	id := rec.Interactive.ID
	grant := interactive.GrantKey(fx.acct, "shop", id)
	var refusals atomic.Int32
	refusals.Store(1)
	fx.rel.(*deletableStore).setDeleteHook(func(_ context.Context, key string) error {
		if key == grant && refusals.Add(-1) >= 0 {
			return errors.New("AccessDenied: s3:DeleteObject")
		}
		return nil
	})
	ws.Close()
	ixWaitHub(t, h, id, "pending")
	if _, _, err := fx.rel.Get(context.Background(), grant); err != nil {
		t.Fatalf("the grant whose DELETE failed: %v", err)
	}
	if evs := ixEvents(t, fx, "interactive-end"); len(evs) != 0 {
		t.Fatalf("an end row before its cleanup finished: %+v", evs)
	}
	if !ixSweepAt(fx, time.Now()) {
		t.Fatal("the sweep pass was not admitted")
	}
	if _, _, err := fx.rel.Get(context.Background(), grant); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the grant after the sweep: %v", err)
	}
	evs := ixEvents(t, fx, "interactive-end")
	if len(evs) != 1 || ixEndRow(t, evs[0]).Reason != interactive.EndCancelled || ixEndRow(t, evs[0]).ID != id {
		t.Fatalf("end rows %+v, want one cancelled", evs)
	}
	if rec, _ := ixRecord(t, fx, ixHost); rec.Interactive != nil {
		t.Fatalf("marker %+v", rec.Interactive)
	}
	if st := hubState(h, id); st != "ended" {
		t.Fatalf("hub: %q, want ended until its pickup window passes", st)
	}
	ixSweepAt(fx, time.Now())
	if evs := ixEvents(t, fx, "interactive-end"); len(evs) != 1 {
		t.Fatalf("a second pass wrote again: %+v", evs)
	}
}

// hungGrantStore lands the grant's PUT and then never answers it, and holds
// the first grant DELETE until its context ends: a bucket that stops
// answering mid-admission. Later DELETEs answer.
type hungGrantStore struct {
	release.Store
	deletes atomic.Int32
}

func (h *hungGrantStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	etag, err := h.Store.Put(ctx, key, body, ifMatch)
	if err != nil || !strings.Contains(key, "/interactive/") {
		return etag, err
	}
	<-ctx.Done()
	return "", ctx.Err()
}

func (h *hungGrantStore) Delete(ctx context.Context, key string) error {
	if strings.Contains(key, "/interactive/") && h.deletes.Add(1) == 1 {
		<-ctx.Done()
		return ctx.Err()
	}
	return h.Store.Delete(ctx, key)
}

// TestAFailedGrantPutReleasesWithinOpenWait (fix round 1, P2 2): the
// admission's reservation, its unit and its cleanup stay within OpenWait.
// The grant PUT lands but its answer never comes, and the cleanup DELETE
// hangs too: the CLI gets End refused C37 within the bound, the hub and the
// gate hold nothing, and the sweep deletes the grant later, writing no row.
func TestAFailedGrantPutReleasesWithinOpenWait(t *testing.T) {
	var hung *hungGrantStore
	fx := newInteractiveFxWith(t, 7, "code-ix-hung", consoleFixtureOptions{WithKey: true, WrapReleases: func(s release.Store) release.Store {
		hung = &hungGrantStore{Store: s}
		return hung
	}})
	ixWorld(t, fx)
	h := fx.srv.interactive
	const wait = 500 * time.Millisecond
	h.openWaitFor = wait
	watch := ixWatchReservation(h)
	ws, err := ixDial(t, fx.ts.URL, fx.ixURL(ixHost), fx.alice)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	ixSendOpen(t, ws, ixOpenArgv())
	e := ixWantEnd(t, ws)
	if took := time.Since(start); took > wait+time.Second {
		t.Fatalf("the refusal took %v, past OpenWait %v", took, wait)
	}
	if e.Reason != interactive.EndRefused || e.Detail != "could not open the session. try again" {
		t.Fatalf("end %+v, want refused with RFS-6-C37", e)
	}
	// The unit ended before the End was sent; the reservation is released
	// as the session's goroutine returns.
	id := watch.waitReleased(t)
	if hubCount(h) != 0 || fx.srv.cutover.status().Pending != 0 {
		t.Fatalf("after the refusal the hub holds %d and the gate counts %d units", hubCount(h), fx.srv.cutover.status().Pending)
	}
	grant := interactive.GrantKey(fx.acct, "shop", id)
	if _, _, err := fx.rel.Get(context.Background(), grant); err != nil {
		t.Fatalf("the landed grant: %v", err)
	}
	if st := hubState(h, id); st != "pending" {
		t.Fatalf("hub: %q, want its cleanup pending for the sweep", st)
	}
	if !ixSweepAt(fx, time.Now()) {
		t.Fatal("the sweep pass was not admitted")
	}
	if _, _, err := fx.rel.Get(context.Background(), grant); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the grant after the sweep: %v", err)
	}
	if st := hubState(h, id); st != "" {
		t.Fatalf("hub: %q, want nothing: no session started", st)
	}
	if evs := append(ixEvents(t, fx, "interactive-start"), ixEvents(t, fx, "interactive-end")...); len(evs) != 0 {
		t.Fatalf("audit rows for a session that never started: %+v", evs)
	}
}

// TestEndedSessionsArePruned (fix round 1, P2 3): an ended id is kept only
// until its pickup window has passed, then forgotten. The box door's lookup
// (door rule 2) finds only an active session, so an ended id, a pruned one
// and an unknown one all get the same answer.
func TestEndedSessionsArePruned(t *testing.T) {
	fx := newIxFx(t, "code-ix-prune")
	h := fx.srv.interactive
	const unknown = "tty_cccccccccccccccccccccccccc"
	var ids []string
	for i := 0; i < 3; i++ {
		ws := ixStart(t, fx, fx.alice, ixOpenArgv())
		rec, _ := ixRecord(t, fx, ixHost)
		id := rec.Interactive.ID
		if h.activeSession(id) == nil {
			t.Fatalf("the waiting session %s is not found active", id)
		}
		ws.Close()
		ixWaitEvents(t, fx, "interactive-end", i+1)
		ixWaitHub(t, h, id, "ended")
		ids = append(ids, id)
	}
	for _, id := range append(ids, unknown) {
		if h.activeSession(id) != nil {
			t.Fatalf("%s is found active", id)
		}
	}
	// Within the window the ids are kept.
	ixSweepAt(fx, time.Now())
	if st := hubState(h, ids[0]); st != "ended" {
		t.Fatalf("hub: %q before the window passed, want ended", st)
	}
	ixSweepAt(fx, time.Now().Add(interactive.PickupWindow+time.Minute))
	h.mu.Lock()
	n, p := len(h.ended), len(h.endPending)
	h.mu.Unlock()
	if n != 0 || p != 0 {
		t.Fatalf("after the windows passed the hub keeps %d ended and %d pending ids, want none", n, p)
	}
	for _, id := range ids {
		if st := hubState(h, id); st != "" || h.activeSession(id) != nil {
			t.Fatalf("%s is still %q", id, st)
		}
	}
}

// hungSerialStore holds the serial's PUT, whatever its context says, until
// the test lets it go: a bucket that stops answering the serial bump.
type hungSerialStore struct {
	release.Store
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (h *hungSerialStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if key == release.SerialKey {
		h.once.Do(func() { close(h.entered) })
		<-h.release
	}
	return h.Store.Put(ctx, key, body, ifMatch)
}

// TestTheSerialBumpHoldsNoAdmission (fix round 2, P2 2): the serial bump runs
// after the admission step has returned, outside any lifetimes unit. With
// the bump hanging, the admission's unit is released and its id is active
// (no longer a reservation) within OpenWait plus the store's 2 s
// change-index tail, and the bump still lands afterwards.
func TestTheSerialBumpHoldsNoAdmission(t *testing.T) {
	var hung *hungSerialStore
	fx := newInteractiveFxWith(t, 7, "code-ix-serial", consoleFixtureOptions{WithKey: true, WrapReleases: func(s release.Store) release.Store {
		hung = &hungSerialStore{Store: s, entered: make(chan struct{}), release: make(chan struct{})}
		return hung
	}})
	ixWorld(t, fx)
	t.Cleanup(func() {
		select {
		case <-hung.release:
		default:
			close(hung.release)
		}
	})
	h := fx.srv.interactive
	const wait = 500 * time.Millisecond
	h.openWaitFor = wait
	before := serial(t, fx.consoleFixture)
	ws, err := ixDial(t, fx.ts.URL, fx.ixURL(ixHost), fx.alice)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	ixSendOpen(t, ws, ixOpenArgv())
	waitForSignal(t, hung.entered, "the serial bump")
	rec, _ := ixRecord(t, fx, ixHost)
	if rec.Interactive == nil {
		t.Fatal("no marker while the bump hangs")
	}
	id := rec.Interactive.ID
	// The bump's PUT (entered) follows the admission step's return in the
	// session's goroutine, so the unit's end and the activation have
	// happened by the event: read them now, and the time it took.
	bound := wait + 2*time.Second
	if p, st := fx.srv.cutover.status().Pending, hubState(h, id); p != 0 || st != "active" || time.Since(start) > bound {
		t.Fatalf("with the bump hanging %v after the Open: the gate counts %d units, the id is %q; want 0 and active within %v", time.Since(start), p, st, bound)
	}
	if got := serial(t, fx.consoleFixture); got != before {
		t.Fatalf("serial %d before the bump landed", got)
	}
	close(hung.release)
	ixWantWaiting(t, ws)
	if got := serial(t, fx.consoleFixture); got != before+1 {
		t.Fatalf("serial %d, want %d: the bump still happens", got, before+1)
	}
	ws.Close()
	ixWaitEvents(t, fx, "interactive-end", 1)
}
