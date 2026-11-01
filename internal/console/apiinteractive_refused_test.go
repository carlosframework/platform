package console

// Refused session attempts are audited (Paul's ruling, 2026-10-31): every
// refusal the session door gives a caller it has proved is a member of the
// account writes one interactive-refused row, before the upgrade (an HTTP
// answer) and after it (End refused). A caller the door cannot place in the
// account (unauthenticated, a service credential, a stranger) writes none.

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/runs"
	"github.com/carlosframework/platform/internal/seeds"
)

type ixRefusedDetail struct {
	Argv    []string `json:"argv"`
	Process string   `json:"process"`
	Status  int      `json:"status"`
	Refused string   `json:"refused"`
	Detail  string   `json:"detail"`
}

func TestEveryRefusalWritesOneRefusedRow(t *testing.T) {
	errRead := errors.New("the bucket is unreachable")
	const liveID = "tty_aaaaaaaaaaaaaaaaaaaaaaaaaa"
	argv := ixOpenArgv()
	console := interactive.Open{Schema: 1, Process: release.ProcessConsole, Term: "xterm-256color", Cols: 80, Rows: 24}
	rootfs := func(t *testing.T, fx *interactiveFx) {
		no := false
		ixPutRecord(t, fx, provision.Record{Host: ixHost, Channel: "stable", Runtime: provision.RuntimeRootfsV1, Hibernate: &no, Region: "uk"})
	}
	failGet := func(match func(fx *interactiveFx, key string) bool) func(*testing.T, *interactiveFx) {
		return func(t *testing.T, fx *interactiveFx) {
			fx.rel.(*deletableStore).setGetHook(func(_ context.Context, key string) error {
				if match(fx, key) {
					return errRead
				}
				return nil
			})
			t.Cleanup(func() { fx.rel.(*deletableStore).setGetHook(nil) })
		}
	}
	// afterChecks puts the record rec returns (none for nil) after the door's checks: it passes them, and
	// the admission's CAS reads rec.
	afterChecks := func(rec func(fx *interactiveFx) *provision.Record) func(*testing.T, *interactiveFx) {
		return func(t *testing.T, fx *interactiveFx) {
			fx.srv.interactive.afterChecks = func() {
				key := provision.RecordKey(fx.acct, "shop", ixHost)
				_, etag, err := fx.rel.Get(context.Background(), key)
				if err == nil {
					err = release.DeleteIfMatch(context.Background(), fx.rel, key, etag)
				}
				if err != nil {
					t.Error(err)
				}
				if r := rec(fx); r != nil {
					putAcctShopRecord(t, fx, *r)
				}
			}
		}
	}
	busy := func(fx *interactiveFx) *provision.Record {
		fx.srv.interactive.reserve(&hubSession{id: liveID, acct: fx.acct, app: "shop", host: ixHost})
		return &provision.Record{Host: ixHost, Channel: "stable", Region: "uk",
			Interactive: &provision.InteractiveState{ID: liveID, By: "bob@keymail.dev", Console: fx.srv.bootID, PickupBy: time.Now().Add(time.Minute)}}
	}

	for _, c := range []struct {
		name    string
		host    string
		setup   func(*testing.T, *interactiveFx)
		lt      bool              // on the lifetimes fixture
		noRow   bool              // a refusal that writes none
		open    *interactive.Open // nil: refused before the upgrade
		status  int               // before the upgrade
		refused string            // after it
		msg     string
		argv    []string
		process string
	}{
		// Before the upgrade: the door's JSON errors, in its order.
		// A host-claim console's refusal writes no row: its app SQL writes
		// go through the claim's bucket objects (TestClaimConsoleMutationInvariant).
		{name: "host claims", setup: func(_ *testing.T, fx *interactiveFx) { fx.srv.cfg.HostClaim = true },
			status: http.StatusConflict, msg: claimInteractiveUnsupportedMsg, noRow: true},
		// Nor does the rate's, a flood control: its journal line is
		// TestUnplacedCallersWriteNoRefusedRow's.
		{name: "rate", setup: func(_ *testing.T, fx *interactiveFx) {
			fx.srv.cli.instances = newRateLimiter(1, cliRateWindow)
			fx.srv.cli.instances.allow(hashToken(fx.alice), time.Now())
		}, status: http.StatusTooManyRequests, msg: runTooManyMsg, noRow: true},
		{name: "no bucket", setup: func(t *testing.T, fx *interactiveFx) {
			rel := fx.srv.cfg.Releases
			fx.srv.cfg.Releases = nil
			t.Cleanup(func() { fx.srv.cfg.Releases = rel })
		}, status: http.StatusServiceUnavailable, msg: interactiveFailedMsg},
		{name: "no key", setup: func(_ *testing.T, fx *interactiveFx) { fx.srv.cfg.Key = nil },
			status: http.StatusServiceUnavailable, msg: interactiveNoKeyMsg},
		{name: "host shape", host: "Not_A_Host", status: http.StatusNotFound, msg: "Not_A_Host is not an instance of shop"},
		{name: "no record", host: "other.example.com", status: http.StatusNotFound, msg: "other.example.com is not an instance of shop"},
		{name: "record unreadable", setup: failGet(func(fx *interactiveFx, k string) bool { return k == provision.RecordKey(fx.acct, "shop", ixHost) }),
			status: http.StatusBadGateway, msg: interactiveFailedMsg},
		{name: "class", setup: func(t *testing.T, fx *interactiveFx) {
			ixPutRecord(t, fx, provision.Record{Host: ixHost, Channel: "stable", Region: "uk", Pool: "shop"})
		}, status: http.StatusConflict, msg: ixHost + " is a pooled instance. carlos run works on instances with a process of their own"},
		{name: "moving", setup: func(t *testing.T, fx *interactiveFx) {
			ixPutRecord(t, fx, provision.Record{Host: ixHost, Channel: "stable", Region: "uk", Move: &provision.MoveState{ID: "mv_1", To: "ie"}})
		}, status: http.StatusConflict, msg: runMovingMsg(ixHost)},
		{name: "setting unreadable", setup: failGet(func(fx *interactiveFx, k string) bool { return k == appconfig.Key(fx.acct, "shop") }),
			status: http.StatusBadGateway, msg: interactiveFailedMsg},
		{name: "setting off", setup: func(t *testing.T, fx *interactiveFx) {
			if code, out := fx.put(t, fx.owner, `{"interactive":false}`); code != http.StatusOK {
				t.Fatalf("owner off = %d %s", code, out)
			}
		}, status: http.StatusConflict, msg: "interactive sessions are off for shop. an owner can turn them on with carlos apps set shop --interactive on"},
		{name: "uncommitted import", setup: func(t *testing.T, fx *interactiveFx) {
			ixPutRecord(t, fx, provision.Record{Host: ixHost, Channel: "stable", Region: "uk", Seed: &provision.SeedSource{Kind: seeds.KindImport, State: seeds.StatePlaced}})
		}, status: http.StatusConflict, msg: runImportMsg(ixHost)},
		{name: "a live marker", setup: func(t *testing.T, fx *interactiveFx) { ixPutRecord(t, fx, *busy(fx)) },
			status: http.StatusConflict, msg: ixHost + " already has an interactive session open, started by bob@keymail.dev"},

		// After the upgrade: End refused.
		{name: "malformed open", open: &interactive.Open{Schema: 2, Argv: []string{"sh"}}, msg: interactiveMalformedMsg},
		{name: "no console process", setup: func(t *testing.T, fx *interactiveFx) {
			rootfs(t, fx)
			shipShopRootfs(t, fx, "r1", nil)
		}, open: &console, process: release.ProcessConsole,
			msg: ixHost + " runs a release that declares no console process. add a console entry to processes in the app's manifest, or name the command: carlos run -it --app shop --instance " + ixHost + " -- <command>"},
		{name: "channel unreadable", setup: func(t *testing.T, fx *interactiveFx) {
			rootfs(t, fx)
			shipShopRootfs(t, fx, "r1", []string{"bin/rails", "console"})
			failGet(func(fx *interactiveFx, k string) bool { return k == release.ChannelKey(fx.acct, "shop", "stable") })(t, fx)
		}, open: &console, process: release.ProcessConsole, msg: interactiveFailedMsg},
		{name: "the gate drains", lt: true, setup: func(t *testing.T, fx *interactiveFx) {
			held, ok, _ := fx.srv.lifetimesAdmit(context.Background(), true)
			if !ok {
				t.Fatal("the test's legacy unit was not admitted")
			}
			t.Cleanup(held.done)
			ixCutover(t, fx)
		}, open: &argv, argv: argv.Argv, msg: interactiveFailedMsg},
		{name: "admission: busy", setup: afterChecks(busy), open: &argv, argv: argv.Argv, refused: interactive.RefusedBusy,
			msg: ixHost + " already has an interactive session open, started by bob@keymail.dev"},
		{name: "admission: moving", setup: afterChecks(func(*interactiveFx) *provision.Record {
			return &provision.Record{Host: ixHost, Channel: "stable", Region: "uk", Move: &provision.MoveState{ID: "mv_1", To: "ie"}}
		}), open: &argv, argv: argv.Argv, msg: runMovingMsg(ixHost)},
		{name: "admission: import", setup: afterChecks(func(*interactiveFx) *provision.Record {
			return &provision.Record{Host: ixHost, Channel: "stable", Region: "uk", Seed: &provision.SeedSource{Kind: seeds.KindImport, State: seeds.StatePlaced}}
		}), open: &argv, argv: argv.Argv, refused: runs.RefusedImport, msg: runImportMsg(ixHost)},
		{name: "admission: gone", setup: afterChecks(func(*interactiveFx) *provision.Record { return nil }),
			open: &argv, argv: argv.Argv, msg: ixHost + " is not an instance of shop"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var fx *interactiveFx
			if c.lt {
				fx, _ = newIxLtFx(t, "code-ix-refused")
			} else {
				fx = newIxFx(t, "code-ix-refused")
			}
			if c.setup != nil {
				c.setup(t, fx)
			}
			host := c.host
			if host == "" {
				host = ixHost
			}
			if c.open == nil {
				code, _, out := ixGet(t, fx, host, fx.alice)
				if code != c.status || interactiveError(t, out) != c.msg {
					t.Fatalf("%d %s, want %d %q", code, out, c.status, c.msg)
				}
			} else {
				ws, err := ixDial(t, fx.ts.URL, fx.ixURL(host), fx.alice)
				if err != nil {
					t.Fatalf("dial: %v", err)
				}
				ixSendOpen(t, ws, *c.open)
				if e := ixWantEnd(t, ws); e.Reason != interactive.EndRefused || e.Refused != c.refused || e.Detail != c.msg {
					t.Fatalf("end %+v, want refused %q %q", e, c.refused, c.msg)
				}
			}
			// One row, and only one: give a second one time to land.
			time.Sleep(50 * time.Millisecond)
			evs := ixEvents(t, fx, "interactive-refused")
			if c.noRow {
				if len(evs) != 0 {
					t.Fatalf("rows %+v, want none", evs)
				}
				return
			}
			if len(evs) != 1 {
				t.Fatalf("%d interactive-refused rows, want 1: %+v", len(evs), evs)
			}
			ev := evs[0]
			if ev.Address != "alice@keymail.dev" || ev.TargetType != "instance" || ev.Target != host {
				t.Fatalf("row %+v, want alice on instance %s", ev, host)
			}
			var d ixRefusedDetail
			if err := json.Unmarshal([]byte(ev.Detail), &d); err != nil {
				t.Fatalf("detail %q: %v", ev.Detail, err)
			}
			want := ixRefusedDetail{Argv: c.argv, Process: c.process, Status: c.status, Refused: c.refused, Detail: c.msg}
			if strings.Join(d.Argv, "\x00") != strings.Join(want.Argv, "\x00") || d.Process != want.Process ||
				d.Status != want.Status || d.Refused != want.Refused || d.Detail != want.Detail {
				t.Fatalf("detail %+v, want %+v", d, want)
			}
			if evs := append(ixEvents(t, fx, "interactive-start"), ixEvents(t, fx, "interactive-end")...); len(evs) != 0 {
				t.Fatalf("a refused attempt wrote %+v", evs)
			}
		})
	}
}

// TestUnplacedCallersWriteNoRefusedRow: the door audits only a caller it has
// placed in the account. No credential and a bad one get the auth layer's
// 401, before the door; a service credential the mux's closed door; a
// stranger the byte-identical 404; a throttled member the 429. None of them
// writes a row. The stranger, a principal that is not a person (the
// handler's own 404) and the throttled member each get one journal line
// per minute however often they try.
func TestUnplacedCallersWriteNoRefusedRow(t *testing.T) {
	fx := newIxFx(t, "code-ix-unplaced")
	logs := &lockedLog{}
	prev := log.Writer()
	log.SetOutput(logs)
	t.Cleanup(func() { log.SetOutput(prev) })
	stranger := cliToken(t, fx.consoleFixture, "mallory@keymail.dev", "code-ix-unplaced-stranger")
	svc := serviceToken(t, fx.st, fx.acctID, "ci-admin", "shop", "admin")
	// Another credential for the handler's own 404 below, so its line is
	// not the gate's line rate-limited away.
	svc2 := serviceToken(t, fx.st, fx.acctID, "ci-other", "shop", "admin")
	fx.srv.cli.instances = newRateLimiter(1, cliRateWindow)
	fx.srv.cli.instances.allow(hashToken(fx.alice), time.Now())
	for _, c := range []struct {
		name, token string
		status      int
	}{
		{"no credential", "", http.StatusUnauthorized},
		{"a bad credential", "not-a-token", http.StatusUnauthorized},
		{"a service credential", svc, http.StatusForbidden},
		{"a service credential again", svc, http.StatusForbidden},
		{"a stranger", stranger, http.StatusNotFound},
		{"a stranger again", stranger, http.StatusNotFound},
		{"throttled", fx.alice, http.StatusTooManyRequests},
		{"throttled again", fx.alice, http.StatusTooManyRequests},
	} {
		if code, _, out := ixGet(t, fx, ixHost, c.token); code != c.status {
			t.Errorf("%s: %d %s, want %d", c.name, code, out, c.status)
		}
	}
	// A principal that is not a person, past the mux: the handler's 404.
	gateP, ok := fx.st.CLIPrincipal(svc, time.Now())
	if !ok || gateP.Kind != PrincipalService {
		t.Fatalf("the service credential resolves to %+v", gateP)
	}
	svcP, ok := fx.st.CLIPrincipal(svc2, time.Now())
	if !ok || svcP.Kind != PrincipalService {
		t.Fatalf("the service credential resolves to %+v", svcP)
	}
	for range 2 {
		req := httptest.NewRequest(http.MethodGet, fx.ixURL(ixHost), nil)
		req.SetPathValue("account", fx.acct)
		req.SetPathValue("app", "shop")
		req.SetPathValue("host", ixHost)
		req = req.WithContext(context.WithValue(req.Context(), cliRouteKey{}, svcP))
		rec := httptest.NewRecorder()
		fx.srv.handleAPIInteractive(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("not a person: %d", rec.Code)
		}
	}
	evs, err := fx.st.Events(fx.acctID, "shop", 200)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		if strings.HasPrefix(e.Action, "interactive-") {
			t.Fatalf("an unplaced or throttled caller wrote %+v", e)
		}
	}
	where := fx.acct + "/shop/" + ixHost
	for _, want := range []string{
		"console: api interactive: refused mallory@keymail.dev on " + where + ": 404",
		// Through the registered route: the gate's 403, journaled once
		// for two tries (R1 P2).
		"console: api interactive: refused service ci-admin (credential " + gateP.CredentialID + ") on " + where + ": 403",
		"console: api interactive: refused service ci-other (credential " + svcP.CredentialID + ") on " + where + ": 404",
		"console: api interactive: throttled alice@keymail.dev on " + where + ": 429",
	} {
		if n := strings.Count(logs.String(), want); n != 1 {
			t.Errorf("%d journal lines %q, want 1:\n%s", n, want, logs.String())
		}
	}
	if strings.Contains(logs.String(), "unidentified") {
		t.Errorf("a 401 reached the door:\n%s", logs.String())
	}
}

func TestTheDoorsJournalSpeaksOncePerCallerPerMinute(t *testing.T) {
	var j journalOnce
	t0 := time.Now()
	for _, c := range []struct {
		key  string
		at   time.Duration
		want bool
	}{
		{"a", 0, true}, {"a", 59 * time.Second, false}, {"b", 59 * time.Second, true},
		{"a", time.Minute, true}, {"a", time.Minute + time.Second, false},
	} {
		if got := j.allow(c.key, t0.Add(c.at)); got != c.want {
			t.Fatalf("%s at %v: %v, want %v", c.key, c.at, got, c.want)
		}
	}
	if n := len(j.last); n != 2 {
		t.Fatalf("%d keys held, want 2", n)
	}
	j.allow("c", t0.Add(3*time.Minute))
	if n := len(j.last); n != 1 {
		t.Fatalf("%d keys held after the others went idle, want 1", n)
	}
}

// lockedLog is a journal a test reads while the server writes it.
type lockedLog struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// TestARefusedAttemptAddsNoStoreRequest: the interactive-refused row is the
// console's own database, never the bucket. A refused attempt makes the
// store requests its checks always made, counted at the production
// deployment store's wire as TestInteractiveRequestBudget counts a session
// (whose counts the row leaves as they were: it has no refusal): these are
// the counts from before refusals were audited.
func TestARefusedAttemptAddsNoStoreRequest(t *testing.T) {
	type counts map[string]int
	for _, c := range []struct {
		name  string
		open  bool // refused after the upgrade
		want  counts
		total int
	}{
		{"before the upgrade", false, counts{"GET record": 1, "GET config": 1}, 2},
		{"after the upgrade", true, counts{"GET record": 1, "GET config": 1, "GET channel": 1, "GET manifest": 1}, 4},
	} {
		t.Run(c.name, func(t *testing.T) {
			lat := &perfLatency{}
			fx := newInteractiveFxWith(t, 7, "code-ix-refused-budget", consoleFixtureOptions{WithKey: true, S3: lat})
			ixWorld(t, fx)
			no := false
			ixPutRecord(t, fx, provision.Record{Host: ixHost, Channel: "stable", Runtime: provision.RuntimeRootfsV1, Hibernate: &no, Region: "uk"})
			shipShopRootfs(t, fx, "r1", nil)
			if !c.open {
				if _, err := appconfig.SetInteractive(context.Background(), fx.rel, fx.acct, "shop", false); err != nil {
					t.Fatal(err)
				}
			}
			var mu sync.Mutex
			var log []string
			lat.Fake().OnRequest(func(r *http.Request) (int, <-chan struct{}) {
				mu.Lock()
				log = append(log, r.Method+" "+r.URL.Path)
				mu.Unlock()
				return 0, nil
			})
			if c.open {
				ws, err := ixDial(t, fx.ts.URL, fx.ixURL(ixHost), fx.alice)
				if err != nil {
					t.Fatal(err)
				}
				ixSendOpen(t, ws, interactive.Open{Schema: 1, Process: release.ProcessConsole})
				if e := ixWantEnd(t, ws); e.Reason != interactive.EndRefused {
					t.Fatalf("end %+v, want refused", e)
				}
			} else if code, _, out := ixGet(t, fx, ixHost, fx.alice); code != http.StatusConflict {
				t.Fatalf("%d %s, want 409", code, out)
			}
			time.Sleep(50 * time.Millisecond)
			lat.Fake().OnRequest(nil)
			mu.Lock()
			defer mu.Unlock()
			got := counts{}
			for _, l := range log {
				method, path, _ := strings.Cut(l, " ")
				got[method+" "+ixBudgetClass(path)]++
			}
			if len(log) != c.total || !equalCounts(got, c.want) {
				sort.Strings(log)
				t.Fatalf("%d store requests, want %d:\n got %v\nwant %v\n%s", len(log), c.total, got, c.want, strings.Join(log, "\n"))
			}
			if n := len(ixEvents(t, fx, "interactive-refused")); n > 1 {
				t.Fatalf("%d interactive-refused rows", n)
			}
		})
	}
}
