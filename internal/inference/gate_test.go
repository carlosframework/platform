package inference

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference/creds"
	"github.com/carlosframework/platform/internal/inference/store"
	"github.com/carlosframework/platform/internal/inference/wire"
)

func TestTokenExpired401(t *testing.T) {
	ts, key := newGrantServer(t)
	g := ts.mint(key, `{"cap":"1","token_ttl":60}`)
	ts.clock.Advance(60*time.Second - time.Nanosecond)
	if w := ts.authStatus(g.Token); w.Code != http.StatusOK {
		t.Fatalf("1 ns before expiry: %d %s", w.Code, w.Body)
	}
	ts.clock.Advance(time.Nanosecond)
	wantError(t, ts.authStatus(g.Token), wire.MsgTokenExpired.Err(""))
	// A flight authenticated just before expiry is refused at register.
	ts2, key2 := newGrantServer(t)
	g2 := ts2.mint(key2, `{"cap":"1","token_ttl":60}`)
	c, e := ts2.tokenCaller(g2.Token)
	if e != nil {
		t.Fatal(e.Message)
	}
	ts2.clock.Advance(60 * time.Second)
	f := ts2.s.newFlight("req-x", c, httptest.NewRecorder())
	if e := ts2.s.register(f, "fast"); e == nil || e.Code != "token_expired" {
		t.Fatalf("register at expiry: %+v", e)
	}
	if ts2.registered() != 0 || ts2.s.slots.count("acme") != 0 {
		t.Fatal("a refused registration kept a slot")
	}
}

func TestRevokedToken401(t *testing.T) {
	ts, key := newGrantServer(t)
	g := ts.mint(key, `{"cap":"1"}`)
	r := ts.renew(key, g.Grant)
	c, e := ts.tokenCaller(g.Token)
	if e != nil {
		t.Fatal(e.Message)
	}
	if w := ts.do(http.MethodDelete, "/carlos/v1/grants/"+g.Grant, key); w.Code != http.StatusOK {
		t.Fatalf("DELETE: %d %s", w.Code, w.Body)
	}
	for _, tok := range []string{g.Token, r.Token} {
		wantError(t, ts.authStatus(tok), wire.MsgKeyInvalid.Err(""))
	}
	f := ts.s.newFlight("req-x", c, httptest.NewRecorder())
	if e := ts.s.register(f, "fast"); e == nil || e.Code != "invalid_api_key" {
		t.Fatalf("register after revoke: %+v", e)
	}
	// A token for a grant id the server does not hold is the same 401.
	tok, _, err := creds.NewTaskToken(testGrant)
	if err != nil {
		t.Fatal(err)
	}
	wantError(t, ts.authStatus(tok), wire.MsgKeyInvalid.Err(""))
	wantError(t, ts.authStatus("cit1.nope"), wire.MsgKeyInvalid.Err(""))
}

func TestParentGone401(t *testing.T) {
	ts, key := newGrantServer(t)
	g := ts.mint(key, `{"cap":"1"}`)
	c, e := ts.tokenCaller(g.Token)
	if e != nil {
		t.Fatal(e.Message)
	}
	ts.auth.RemoveApp("acme", "shop")
	wantError(t, ts.authStatus(g.Token), wire.MsgKeyInvalid.Err(""))
	f := ts.s.newFlight("req-x", c, httptest.NewRecorder())
	if e := ts.s.register(f, "fast"); e == nil || e.Code != "invalid_api_key" {
		t.Fatalf("register with the parent gone: %+v", e)
	}

	// A new incarnation of the app does not revive the old grant, and its
	// key cannot renew it.
	tok, k, hash, err := creds.NewAppKey("acme", "shop")
	if err != nil {
		t.Fatal(err)
	}
	ts.auth.AddApp(AppCredential{Parent: Parent{"acme", "shop", "inc-2"}, Generation: k.Generation, HashHex: hash})
	wantError(t, ts.authStatus(g.Token), wire.MsgKeyInvalid.Err(""))
	wantError(t, ts.renewW(tok, g.Grant, ""), wire.MsgGrantClosed.Err(""))
	// It can still read and revoke what the app minted.
	if v := ts.grantView(tok, g.Grant); v["state"] != "open" {
		t.Fatalf("GET: %v", v)
	}
	if w := ts.do(http.MethodDelete, "/carlos/v1/grants/"+g.Grant, tok); w.Code != http.StatusOK {
		t.Fatalf("DELETE: %d", w.Code)
	}
}

// eventWriter records "200 written" (or the status) when the handler
// writes its header.
type eventWriter struct {
	*httptest.ResponseRecorder
	rec func(string)
}

func (w eventWriter) WriteHeader(code int) {
	w.rec(fmt.Sprintf("%d written", code))
	w.ResponseRecorder.WriteHeader(code)
}

func TestRevokeSteps(t *testing.T) {
	h := &hooks{}
	ts, key := newGrantServer(t, withHooks(h))
	g := ts.mint(key, `{"cap":"1"}`)
	fs := []*flight{ts.mustFlight(g.Token, "fast"), ts.mustFlight(g.Token, "fast")}
	gt := ts.s.gateFor(g.Grant)

	var mu sync.Mutex
	var events []string
	rec := func(s string) {
		mu.Lock()
		events = append(events, s)
		mu.Unlock()
	}
	h.afterRevokeClose = func() {
		gt.mu.Lock()
		st := gt.state
		gt.mu.Unlock()
		gr, _, _, _ := ts.st.Grant(t.Context(), g.Grant)
		rec(fmt.Sprintf("closing state=%d revoked=%v", st, !gr.Grant.RevokedAt.IsZero()))
	}
	h.afterRevokeCommit = func() {
		gr, _, _, _ := ts.st.Grant(t.Context(), g.Grant)
		rec(fmt.Sprintf("commit revoked=%v", !gr.Grant.RevokedAt.IsZero()))
	}
	// Each writer is busy, so each cut must wait for the test to let go.
	var wg sync.WaitGroup
	for _, f := range fs {
		f.dw.mu.Lock()
		wg.Go(func() {
			<-f.cutCh
			rec("cut")
			f.dw.mu.Unlock()
		})
	}
	w := eventWriter{httptest.NewRecorder(), rec}
	r := httptest.NewRequest(http.MethodDelete, "/carlos/v1/grants/"+g.Grant, nil)
	r.Header.Set("Authorization", "Bearer "+key)
	ts.s.Handler().ServeHTTP(w, r)
	wg.Wait()

	want := []string{fmt.Sprintf("closing state=%d revoked=false", gateClosing), "commit revoked=true", "cut", "cut", "200 written"}
	if !slices.Equal(events, want) {
		t.Fatalf("events %q, want %q", events, want)
	}
	var body map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["cut"] != 2.0 || body["settling"] != 0.0 || body["revoked_at"] != stamp(ts.clock.Now()) || len(body) != 3 {
		t.Fatalf("body %s", w.Body)
	}
	for _, f := range fs {
		if f.cutReason != "revoke" {
			t.Fatalf("cut reason %q", f.cutReason)
		}
		if err := f.dw.Respond(http.StatusOK, nil, []byte("x")); !errors.Is(err, errCut) {
			t.Fatalf("a revoked flight's writer: %v, want errCut", err)
		}
	}
	if v := ts.grantView(key, g.Grant); v["state"] != "revoked" {
		t.Fatalf("GET state %v", v["state"])
	}
}

func TestRevokeIdempotent(t *testing.T) {
	ts, key := newGrantServer(t)
	g := ts.mint(key, `{"cap":"1"}`)
	del := func() revokeResponse {
		t.Helper()
		w := ts.do(http.MethodDelete, "/carlos/v1/grants/"+g.Grant, key)
		var r revokeResponse
		if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil || w.Code != http.StatusOK {
			t.Fatalf("DELETE: %d %s", w.Code, w.Body)
		}
		return r
	}
	first := del()
	if first.RevokedAt != stamp(ts.clock.Now()) {
		t.Fatalf("revoked_at %s", first.RevokedAt)
	}
	ts.clock.Advance(time.Minute)
	ts.ledger.reset()
	if again := del(); again.RevokedAt != first.RevokedAt || again.Cut != 0 {
		t.Fatalf("second DELETE %+v, want revoked_at %s", again, first.RevokedAt)
	}
	if n := ts.ledger.count("RevokeGrant"); n != 0 {
		t.Fatalf("%d RevokeGrant calls for an already revoked gate", n)
	}
	ts.evict(g.Grant)
	if again := del(); again.RevokedAt != first.RevokedAt {
		t.Fatalf("DELETE with no gate %+v, want revoked_at %s", again, first.RevokedAt)
	}
}

func TestRevokeCommitFails(t *testing.T) {
	ts, key := newGrantServer(t)
	g := ts.mint(key, `{"cap":"1"}`)
	r := ts.renew(key, g.Grant)
	f := ts.mustFlight(g.Token, "fast")
	ts.ledger.fail("RevokeGrant", errors.New("disk full"))

	wantError(t, ts.do(http.MethodDelete, "/carlos/v1/grants/"+g.Grant, key), refusal(wire.MsgRevokeNotSaved, 5*time.Second))
	if !cutNow(f) {
		t.Fatal("a failed commit did not cut (reading 8)")
	}
	// GET answers from the store alone (rereview 2 ruling): the revoke is
	// not durable, so the grant reads open; the in-memory tombstone still
	// refuses everything, as the checks below show.
	if v := ts.grantView(key, g.Grant); v["state"] != "open" || v["revoked_at"] != nil {
		t.Fatalf("GET after the failed commit: %v", v)
	}
	for _, tok := range []string{g.Token, r.Token} {
		wantError(t, ts.authStatus(tok), wire.MsgKeyInvalid.Err(""))
		if _, e := ts.tokenFlight(tok, "fast"); e == nil {
			t.Fatal("a closing grant registered a flight")
		}
	}
	wantError(t, ts.renewW(key, g.Grant, ""), wire.MsgGrantClosed.Err(""))
	// The tombstone outlives a second failure too.
	wantError(t, ts.do(http.MethodDelete, "/carlos/v1/grants/"+g.Grant, key), refusal(wire.MsgRevokeNotSaved, 5*time.Second))
	if v := ts.grantView(key, g.Grant); v["state"] != "open" || v["revoked_at"] != nil {
		t.Fatalf("GET after a second failure: %v", v)
	}

	ts.ledger.fail("RevokeGrant", nil)
	ts.clock.Advance(time.Second)
	w := ts.do(http.MethodDelete, "/carlos/v1/grants/"+g.Grant, key)
	var rr revokeResponse
	if err := json.Unmarshal(w.Body.Bytes(), &rr); err != nil || w.Code != http.StatusOK || rr.RevokedAt != stamp(ts.clock.Now()) {
		t.Fatalf("retry: %d %s", w.Code, w.Body)
	}
	if v := ts.grantView(key, g.Grant); v["state"] != "revoked" {
		t.Fatalf("GET after the retry: %v", v)
	}
	if ts.logs.has("revoke", g.Grant, "not saved") == false {
		t.Fatal("the failed commit was not logged")
	}
}

func TestRevokeRenewRace(t *testing.T) {
	// No token of the grant authenticates once DELETE has answered 200.
	noneWork := func(t *testing.T, ts *testServer, toks ...string) {
		t.Helper()
		for _, tok := range toks {
			wantError(t, ts.authStatus(tok), wire.MsgKeyInvalid.Err(""))
		}
	}
	t.Run("renewal first", func(t *testing.T) {
		h := &hooks{}
		ts, key := newGrantServer(t, withHooks(h))
		g := ts.mint(key, `{"cap":"1"}`)
		gt := ts.s.gateFor(g.Grant)
		atCommit, release := make(chan struct{}), make(chan struct{})
		atGate, closed := make(chan struct{}), make(chan struct{})
		gateHeld := false
		var once sync.Once
		h.beforeRenewCommit = func() {
			once.Do(func() {
				if gt.mu.TryLock() {
					gt.mu.Unlock()
				} else {
					gateHeld = true
				}
				close(atCommit)
				<-release
			})
		}
		h.beforeRevokeClose = func() { close(atGate) }
		h.afterRevokeClose = func() { close(closed) }

		renewDone := make(chan *httptest.ResponseRecorder, 1)
		go func() { renewDone <- ts.renewW(key, g.Grant, "") }()
		<-atCommit
		if !gateHeld {
			t.Fatal("the renewal does not hold the gate's mutex at its commit")
		}
		delDone := make(chan *httptest.ResponseRecorder, 1)
		go func() { delDone <- ts.do(http.MethodDelete, "/carlos/v1/grants/"+g.Grant, key) }()
		// The DELETE reaches the gate's mutex and waits for the commit.
		<-atGate
		select {
		case <-closed:
			t.Fatal("DELETE closed the gate during the renewal's commit")
		case <-time.After(100 * time.Millisecond):
		}
		close(release)
		rw, dw := <-renewDone, <-delDone
		if dw.Code != http.StatusOK || rw.Code != http.StatusCreated {
			t.Fatalf("renewal %d %s, DELETE %d %s; want 201 then 200", rw.Code, rw.Body, dw.Code, dw.Body)
		}
		var r renewed
		_ = json.Unmarshal(rw.Body.Bytes(), &r)
		noneWork(t, ts, g.Token, r.Token)
	})
	t.Run("revoke first", func(t *testing.T) {
		h := &hooks{}
		ts, key := newGrantServer(t, withHooks(h))
		g := ts.mint(key, `{"cap":"1"}`)
		closing, release := make(chan struct{}), make(chan struct{})
		h.afterRevokeClose = func() {
			close(closing)
			<-release
		}
		delDone := make(chan *httptest.ResponseRecorder)
		go func() { delDone <- ts.do(http.MethodDelete, "/carlos/v1/grants/"+g.Grant, key) }()
		<-closing
		wantError(t, ts.renewW(key, g.Grant, ""), wire.MsgGrantClosed.Err(""))
		close(release)
		if dw := <-delDone; dw.Code != http.StatusOK {
			t.Fatalf("DELETE: %d %s", dw.Code, dw.Body)
		}
		noneWork(t, ts, g.Token)
		if n := ts.ledger.count("AddToken"); n != 0 {
			t.Fatalf("%d AddToken calls after closing", n)
		}
	})
}

// Recovery installs a gate for each live grant: its tokens authenticate
// on the new server, and a grant revoked before is not loaded.
func TestRecoverLoadsGrantGates(t *testing.T) {
	ts := newTestServer(t, withoutRecover())
	ts.setCurrency("acme", "eur")
	ts.addApp("acme", "shop")
	now := ts.clock.Now()
	mk := func() (string, string) {
		id, err := creds.NewGrantID()
		if err != nil {
			t.Fatal(err)
		}
		tok, hash, err := creds.NewTaskToken(id)
		if err != nil {
			t.Fatal(err)
		}
		g := store.Grant{ID: id, Account: "acme", App: "shop", Incarnation: "inc-1", Box: "box-1", Cap: 1_000_000,
			MaxInflight: 2, Deadline: now.Add(time.Hour), CreatedAt: now}
		first := store.Token{Grant: id, Hash: hash, CreatedAt: now, ExpiresAt: now.Add(10 * time.Minute)}
		if err := ts.st.CreateGrant(t.Context(), g, first, 10); err != nil {
			t.Fatal(err)
		}
		return id, tok
	}
	_, live := mk()
	gone, revoked := mk()
	if _, err := ts.st.RevokeGrant(t.Context(), gone, now); err != nil {
		t.Fatal(err)
	}
	if err := ts.s.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if w := ts.authStatus(live); w.Code != http.StatusOK {
		t.Fatalf("a live grant's token after Recover: %d %s", w.Code, w.Body)
	}
	wantError(t, ts.authStatus(revoked), wire.MsgKeyInvalid.Err(""))
}

// Fable r1 I1: a revoke signals every flight before it waits for any
// writer. Each writer here is held by the test, so a revoke that cuts one
// flight after another never signals the second.
func TestRevokeSignalsEveryFlightFirst(t *testing.T) {
	ts, key := newGrantServer(t)
	g := ts.mint(key, `{"cap":"1","max_inflight":3}`)
	fs := []*flight{ts.mustFlight(g.Token, "fast"), ts.mustFlight(g.Token, "fast"), ts.mustFlight(g.Token, "fast")}
	for _, f := range fs {
		f.dw.mu.Lock() // a write in progress
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- ts.do(http.MethodDelete, "/carlos/v1/grants/"+g.Grant, key) }()
	guard := time.After(5 * time.Second)
	for i, f := range fs {
		select {
		case <-f.cutCh:
		case <-guard:
			t.Fatalf("flight %d not signalled while another flight's writer is busy", i)
		}
	}
	select {
	case w := <-done:
		t.Fatalf("DELETE answered %d before the writers were free", w.Code)
	default:
	}
	for _, f := range fs {
		f.dw.mu.Unlock()
	}
	w := <-done
	var r revokeResponse
	if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil || w.Code != http.StatusOK || r.Cut != 3 {
		t.Fatalf("DELETE: %d %s", w.Code, w.Body)
	}
}

// Fable r1 I1, reading 7: a revocation's 200 waits for at most one
// writeTimeout, however many flights are mid-write. Each flight's writer
// here stands in for Task 12's stream: it holds the writer's lock for a
// write that blocks until its write deadline, then starts the next write
// unless the flight was cut. Cut one after another, each flight keeps
// writing until its turn, so n flights take about n writeTimeouts.
func TestRevokeAnswersWithinOneWriteTimeout(t *testing.T) {
	old := writeTimeout
	writeTimeout = 250 * time.Millisecond // F10
	t.Cleanup(func() { writeTimeout = old })
	wt := writeTimeout

	ts, key := newGrantServer(t)
	g := ts.mint(key, `{"cap":"1","max_inflight":12}`)
	var wg sync.WaitGroup
	for range 12 {
		f := ts.mustFlight(g.Token, "fast")
		entered := make(chan struct{})
		wg.Go(func() {
			first := true
			for !cutNow(f) {
				f.dw.mu.Lock()
				if first {
					close(entered)
					first = false
				}
				<-time.NewTimer(wt).C // a write blocked until its deadline
				f.dw.mu.Unlock()
			}
		})
		<-entered
	}
	start := time.Now()
	w := ts.do(http.MethodDelete, "/carlos/v1/grants/"+g.Grant, key)
	took := time.Since(start)
	wg.Wait()
	if w.Code != http.StatusOK {
		t.Fatalf("DELETE: %d %s", w.Code, w.Body)
	}
	if took > 2*wt {
		t.Fatalf("the 200 took %v with 12 flights mid-write; want about one writeTimeout (%v)", took, wt)
	}
}
