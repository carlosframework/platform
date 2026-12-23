package host

// The box's session worker (rootfs apps Plan 6 Task 12): which records it
// acts on, the grant, the dial, the refusals over the connection, the
// bridge and every ending. The console's box door is a fake here (ixDoor)
// except in TestARestartedWorkerCannotRelaunchAnEndedSession and the linux
// end-to-end test, which run a real console.Server. Account bah, app shop.

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/runs"
	"github.com/carlosframework/platform/internal/s3fake"
	"github.com/carlosframework/platform/internal/seeds"
)

const ixHost = "shop.example.com"

var ixAcct = domains.Sqid(7) // bah

// ixRecord is bah's shop instance with a session marker for id.
func ixRecord(id string, pickupBy time.Time) provision.Record {
	return provision.Record{Schema: 1, Host: ixHost, Slug: "shop", App: "shop", Account: ixAcct, Region: "uk", Channel: "stable",
		CreatedAt:   time.Date(2026, 10, 20, 9, 0, 0, 0, time.UTC),
		Interactive: &provision.InteractiveState{ID: id, By: "alice@keymail.dev", Console: "boot-1", PickupBy: pickupBy.UTC()}}
}

func ixRoute(host string) *registry.Route {
	return &registry.Route{Host: host, Kind: "instance", Hibernate: true, Socket: "/run/x.sock", Provisioned: true, App: "shop", Account: ixAcct}
}

func ixRoutes(rt *registry.Route) func(string) (*registry.Route, error) {
	return func(h string) (*registry.Route, error) {
		if rt == nil || h != rt.Host {
			return nil, nil
		}
		c := *rt
		return &c, nil
	}
}

func ixID(t *testing.T) string {
	t.Helper()
	id, err := interactive.MintID()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// ixStore counts every request the worker makes, by verb, and can refuse
// every write.
type ixStore struct {
	release.Store
	mu         sync.Mutex
	gets, puts int
	deletes    int
	lists      int
	keys       []string
	failWrites bool
}

func (s *ixStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.mu.Lock()
	s.gets++
	s.keys = append(s.keys, key)
	s.mu.Unlock()
	return s.Store.Get(ctx, key)
}

func (s *ixStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	s.mu.Lock()
	s.puts++
	fail := s.failWrites
	s.mu.Unlock()
	if fail {
		return "", errors.New("ixStore: writes refused")
	}
	return s.Store.Put(ctx, key, body, ifMatch)
}

func (s *ixStore) Delete(ctx context.Context, key string) error {
	s.mu.Lock()
	s.deletes++
	fail := s.failWrites
	s.mu.Unlock()
	if fail {
		return errors.New("ixStore: writes refused")
	}
	return s.Store.Delete(ctx, key)
}

func (s *ixStore) List(ctx context.Context, prefix string) ([]string, error) {
	s.mu.Lock()
	s.lists++
	s.mu.Unlock()
	return s.Store.List(ctx, prefix)
}

func (s *ixStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	s.mu.Lock()
	s.lists++
	s.mu.Unlock()
	return s.Store.ListDirs(ctx, prefix)
}

func (s *ixStore) counts() (gets, writes, lists int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.gets, s.puts + s.deletes, s.lists
}

func (s *ixStore) reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.gets, s.puts, s.deletes, s.lists, s.keys = 0, 0, 0, 0, nil
}

// ixTerm is a session's terminal: out is what the tenant's command prints
// (the test writes it), in is what reaches the command. It models the
// activator's ptyTerminal: Hangup closes the master alone, and the handoff
// listener stays until the settle (settleClose, the handle's proven Stop).
type ixTerm struct {
	outR    *io.PipeReader
	outW    *io.PipeWriter
	mu      sync.Mutex
	in      bytes.Buffer
	resizes [][2]uint16
	hangups int
	closed  bool
	// listening is the handoff listener, open until the settle.
	listening bool
}

func newIxTerm() *ixTerm {
	r, w := io.Pipe()
	return &ixTerm{outR: r, outW: w, listening: true}
}

// settleClose is the settle's close: the listener, then the master.
func (t *ixTerm) settleClose() {
	t.mu.Lock()
	t.listening = false
	t.mu.Unlock()
	t.close()
}

func (t *ixTerm) listenerOpen() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.listening
}

func (t *ixTerm) Read(p []byte) (int, error) { return t.outR.Read(p) }
func (t *ixTerm) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.closed {
		return 0, io.ErrClosedPipe
	}
	return t.in.Write(p)
}
func (t *ixTerm) Resize(c, r uint16) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.resizes = append(t.resizes, [2]uint16{c, r})
	return nil
}
func (t *ixTerm) Hangup() error {
	t.mu.Lock()
	t.hangups++
	t.mu.Unlock()
	t.close()
	return nil
}
func (t *ixTerm) close() {
	t.mu.Lock()
	t.closed = true
	t.mu.Unlock()
	t.outR.CloseWithError(io.EOF)
}
func (t *ixTerm) input() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.in.String()
}
func (t *ixTerm) hungUp() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.hangups
}

// ixHandle is a started session. Poll answers once done is closed. Stop
// closes the terminal and, unless stopLeavesRunning, ends the unit (killed).
type ixHandle struct {
	term     activator.Terminal
	done     chan struct{}
	doneOnce sync.Once
	mu       sync.Mutex
	status   instancectl.CmdStatus
	reason   string
	askedAt  time.Time
	stops    []time.Time
	releases int
	// afterSettled is the session's CmdSpec.AfterSettled. slowStop makes a
	// Stop wait for its context and return without the proof; prove then
	// settles the unit. budgets are each Stop's context budget at the call.
	afterSettled func()
	slowStop     bool
	budgets      []time.Duration
	listenAtStop []bool
	// events is the order of Stop and Release against the session's other
	// calls, for the tests that check it.
	events []string
}

func newIxHandle(term activator.Terminal) *ixHandle {
	return &ixHandle{term: term, done: make(chan struct{})}
}

func (h *ixHandle) finish(st instancectl.CmdStatus) {
	h.doneOnce.Do(func() {
		h.mu.Lock()
		h.status = st
		h.mu.Unlock()
		close(h.done)
	})
}

func (h *ixHandle) note(e string) { h.mu.Lock(); h.events = append(h.events, e); h.mu.Unlock() }

func (h *ixHandle) Invocation() string { return "inv-tty" }
func (h *ixHandle) Poll(ctx context.Context) (instancectl.CmdStatus, error) {
	select {
	case <-h.done:
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.status, nil
	case <-ctx.Done():
		return instancectl.CmdStatus{}, ctx.Err()
	case <-time.After(200 * time.Millisecond):
		return instancectl.CmdStatus{State: instancectl.CmdRunning}, nil
	}
}
func (h *ixHandle) Interrupted() (string, time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.reason, h.askedAt
}
func (h *ixHandle) interrupt(reason string, at time.Time) {
	h.mu.Lock()
	h.reason, h.askedAt = reason, at
	h.mu.Unlock()
}
func (h *ixHandle) Stop(ctx context.Context) error {
	h.mu.Lock()
	h.stops = append(h.stops, time.Now())
	h.events = append(h.events, "stop")
	if dl, ok := ctx.Deadline(); ok {
		h.budgets = append(h.budgets, time.Until(dl))
	}
	if t, ok := h.term.(*ixTerm); ok {
		h.listenAtStop = append(h.listenAtStop, t.listenerOpen())
	}
	slow := h.slowStop
	h.mu.Unlock()
	if slow {
		// The settle outlives this caller's budget: no proof yet.
		<-ctx.Done()
		return ctx.Err()
	}
	h.prove()
	return nil
}

// prove is the settle's proof: the terminal closed, the unit done, then
// AfterSettled, as the activator calls it.
func (h *ixHandle) prove() {
	if t, ok := h.term.(*ixTerm); ok {
		t.settleClose()
	}
	h.finish(instancectl.CmdStatus{State: instancectl.CmdDone, Code: "killed", Status: "15"})
	h.mu.Lock()
	h.events = append(h.events, "proven")
	cb := h.afterSettled
	h.afterSettled = nil
	h.mu.Unlock()
	if cb != nil {
		cb()
	}
}
func (h *ixHandle) Release() {
	h.mu.Lock()
	h.releases++
	h.events = append(h.events, "release")
	h.mu.Unlock()
}
func (h *ixHandle) Terminal() activator.Terminal { return h.term }

func (h *ixHandle) stopped() ([]time.Time, int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]time.Time(nil), h.stops...), h.releases
}

// ixLaunch is the activator: it records each CmdSpec and answers err or
// handle.
type ixLaunch struct {
	mu     sync.Mutex
	specs  []activator.CmdSpec
	routes []registry.Route
	err    error
	handle *ixHandle
	// block, when set, holds RunCmd until ctx ends.
	block bool
	// settleLater, when set, models a start that failed after reaching the
	// control service: RunCmd returns err at once and AfterSettled runs
	// only once settleLater closes. Otherwise a failed RunCmd calls
	// AfterSettled before it returns, as the activator does when nothing
	// started.
	settleLater chan struct{}
}

func (l *ixLaunch) RunCmd(ctx context.Context, rt registry.Route, spec activator.CmdSpec) (activator.CmdHandle, error) {
	l.mu.Lock()
	l.specs = append(l.specs, spec)
	l.routes = append(l.routes, rt)
	err, h, block, later := l.err, l.handle, l.block, l.settleLater
	l.mu.Unlock()
	if block {
		<-ctx.Done()
		err = ctx.Err()
	}
	if err != nil {
		if spec.AfterSettled != nil {
			if later != nil {
				go func() { <-later; spec.AfterSettled() }()
			} else {
				spec.AfterSettled()
			}
		}
		return nil, err
	}
	h.mu.Lock()
	h.afterSettled = spec.AfterSettled
	h.mu.Unlock()
	return h, nil
}

func (l *ixLaunch) calls() []activator.CmdSpec {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]activator.CmdSpec(nil), l.specs...)
}

// ixDoor is the console's box door, faked: it records each dial's headers,
// sends open, and hands the connection to script, if any. Frames the box
// sends are on frames until script returns or the connection ends.
type ixDoor struct {
	t       *testing.T
	ts      *httptest.Server
	mu      sync.Mutex
	headers []http.Header
	refuse  int // when set, the door answers this status before the upgrade
	// hold, when set, keeps the Open back until it closes.
	hold   chan struct{}
	open   interactive.Open
	script func(ws *websocket.Conn)
	frames chan ixFrame
}

type ixFrame struct {
	kind    byte
	payload []byte
}

func newIxDoor(t *testing.T, open interactive.Open) *ixDoor {
	t.Helper()
	d := &ixDoor{t: t, open: open, frames: make(chan ixFrame, 256)}
	srv := interactive.NewServer(func(ws *websocket.Conn) {
		d.mu.Lock()
		hold := d.hold
		d.mu.Unlock()
		if hold != nil {
			<-hold
		}
		if err := interactive.SendJSON(ws, interactive.KindOpen, d.open); err != nil {
			return
		}
		d.mu.Lock()
		script := d.script
		d.mu.Unlock()
		if script != nil {
			script(ws)
			return
		}
		d.collect(ws)
	})
	d.ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		d.headers = append(d.headers, r.Header.Clone())
		refuse := d.refuse
		d.mu.Unlock()
		if refuse != 0 {
			http.Error(w, http.StatusText(refuse), refuse)
			return
		}
		if !strings.HasPrefix(r.URL.Path, interactive.AttachPathPrefix) {
			http.NotFound(w, r)
			return
		}
		srv.ServeHTTP(w, r)
	}))
	t.Cleanup(d.ts.Close)
	return d
}

// collect puts the box's frames on d.frames until an End or an error.
func (d *ixDoor) collect(ws *websocket.Conn) {
	for {
		_ = ws.SetReadDeadline(time.Now().Add(10 * time.Second))
		kind, p, err := interactive.Receive(ws)
		if err != nil {
			return
		}
		d.frames <- ixFrame{kind, p}
		if kind == interactive.KindEnd {
			return
		}
	}
}

func (d *ixDoor) dials() []http.Header {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]http.Header(nil), d.headers...)
}

// next is the box's next frame other than a keepalive.
func (d *ixDoor) next(t *testing.T) ixFrame {
	t.Helper()
	for {
		select {
		case f := <-d.frames:
			if f.kind == interactive.KindAlive {
				continue
			}
			return f
		case <-time.After(10 * time.Second):
			t.Fatal("no frame from the box")
		}
	}
}

func (d *ixDoor) wantStatus(t *testing.T, state string) {
	t.Helper()
	f := d.next(t)
	var st interactive.Status
	if f.kind != interactive.KindStatus || json.Unmarshal(f.payload, &st) != nil || st.State != state {
		t.Fatalf("frame %q %s, want Status %s", f.kind, f.payload, state)
	}
}

// wantEndAfterStatus is wantEnd where another connection's Status frames
// may come first on the shared channel; it skips those, nothing else.
func (d *ixDoor) wantEndAfterStatus(t *testing.T) interactive.End {
	t.Helper()
	for {
		f := d.next(t)
		if f.kind == interactive.KindStatus {
			continue
		}
		var e interactive.End
		if f.kind != interactive.KindEnd || json.Unmarshal(f.payload, &e) != nil {
			t.Fatalf("frame %q %s, want an End", f.kind, f.payload)
		}
		return e
	}
}

func (d *ixDoor) wantEnd(t *testing.T) interactive.End {
	t.Helper()
	f := d.next(t)
	var e interactive.End
	if f.kind != interactive.KindEnd || json.Unmarshal(f.payload, &e) != nil {
		t.Fatalf("frame %q %s, want an End", f.kind, f.payload)
	}
	return e
}

// ixWorld is one box: the store holding bah's shop config and the grant,
// the door, the launcher and a worker wired to them.
type ixWorld struct {
	t      *testing.T
	store  *ixStore
	priv   ed25519.PrivateKey
	pub    ed25519.PublicKey
	door   *ixDoor
	launch *ixLaunch
	w      *interactiveWorker
	events *eventLog
	dialed atomic.Int32
}

func ixArgvOpen() interactive.Open {
	return interactive.Open{Schema: 1, Argv: []string{"bin/rails", "console"}, Term: "xterm-256color", Cols: 80, Rows: 24}
}

func newIxWorld(t *testing.T) *ixWorld {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	s := &ixStore{Store: release.NewDirStore(t.TempDir())}
	if _, err := appconfig.SetInteractive(context.Background(), s.Store, ixAcct, "shop", true); err != nil {
		t.Fatal(err)
	}
	wd := &ixWorld{t: t, store: s, priv: priv, pub: pub, door: newIxDoor(t, ixArgvOpen()), events: &eventLog{}}
	wd.launch = &ixLaunch{handle: newIxHandle(newIxTerm())}
	wd.w = newInteractiveWorker(s, ixRoutes(ixRoute(ixHost)), wd.launch, pub, "box-a")
	wd.w.events = wd.events
	dial := wd.w.dial
	wd.w.dial = func(ctx context.Context, url, origin string, h http.Header) (*websocket.Conn, error) {
		wd.dialed.Add(1)
		return dial(ctx, url, origin, h)
	}
	endSessionsWith(t, func() *interactiveWorker { return wd.w })
	return wd
}

// endSessionsWith ends the sessions t leaves open on its worker when t ends.
// Left alone, a session ends itself seconds later and logs into whichever
// test is capturing the log then. The worker is read at the end: a test may
// replace it.
func endSessionsWith(t *testing.T, worker func() *interactiveWorker) {
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		worker().shutdown(ctx)
		if ctx.Err() != nil {
			t.Error("a session outlived its test")
		}
	})
}

// grant writes id's grant for rec, signed by key (the world's own when
// nil), with mutate applied before signing.
func (wd *ixWorld) grant(rec provision.Record, key ed25519.PrivateKey, mutate func(*interactive.Grant)) interactive.Grant {
	wd.t.Helper()
	if key == nil {
		key = wd.priv
	}
	now := time.Now().UTC()
	g := interactive.Grant{V: 1, ID: rec.Interactive.ID, Account: rec.Account, App: rec.App, Host: rec.Host,
		Incarnation: recordIncarnation(rec), Attach: interactive.AttachURL(wd.door.ts.URL, rec.Interactive.ID),
		Token: "tok-" + rec.Interactive.ID, By: "alice@keymail.dev", IssuedAt: now, PickupBy: now.Add(time.Minute)}
	if mutate != nil {
		mutate(&g)
	}
	wire, err := interactive.SignGrant(key, g)
	if err != nil {
		wd.t.Fatal(err)
	}
	if _, err := wd.store.Store.Put(context.Background(), interactive.GrantKey(g.Account, g.App, g.ID), wire, ""); err != nil {
		wd.t.Fatal(err)
	}
	return g
}

// session notes a fresh marked record with a valid grant and runs a pass.
func (wd *ixWorld) session() (provision.Record, interactive.Grant) {
	wd.t.Helper()
	rec := ixRecord(ixID(wd.t), time.Now().Add(time.Minute))
	g := wd.grant(rec, nil, nil)
	wd.store.reset()
	wd.w.note(rec)
	wd.w.pass(context.Background())
	return rec, g
}

// wait is the worker's sessions all ended.
func (wd *ixWorld) wait() {
	wd.t.Helper()
	waitFor(wd.t, "the worker's sessions to end", func() bool {
		wd.w.mu.Lock()
		defer wd.w.mu.Unlock()
		return len(wd.w.active) == 0
	})
}

// eventMsgs is the session lines the worker published.
func (wd *ixWorld) eventMsgs() []string {
	var out []string
	for _, e := range wd.events.all() {
		out = append(out, e.msg)
	}
	return out
}

func TestInteractiveWorkerIgnoresAForgedGrant(t *testing.T) {
	wd := newIxWorld(t)
	logs := captureLog(t)
	_, other, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rec := ixRecord(ixID(t), time.Now().Add(time.Minute))
	wd.grant(rec, other, nil)
	wd.store.reset()
	for range 2 {
		wd.w.note(rec)
		wd.w.pass(context.Background())
	}
	wd.wait()
	if wd.dialed.Load() != 0 || len(wd.door.dials()) != 0 || len(wd.launch.calls()) != 0 {
		t.Fatalf("a forged grant: %d dials, %d launches", wd.dialed.Load(), len(wd.launch.calls()))
	}
	if gets, writes, lists := wd.store.counts(); gets != 1 || writes != 0 || lists != 0 {
		t.Fatalf("requests: %d GETs, %d writes, %d lists; want the one grant GET, once", gets, writes, lists)
	}
	if n := strings.Count(logs(), rec.Interactive.ID); n != 1 {
		t.Fatalf("the forged grant was logged %d times, want once:\n%s", n, logs())
	}
	if len(wd.events.all()) != 0 {
		t.Fatalf("a forged grant published %v", wd.eventMsgs())
	}
}

// A grant that verifies but is not this record's session, or is past its
// pickup, is ignored: no dial.
func TestInteractiveWorkerIgnoresAGrantThatIsNotTheRecords(t *testing.T) {
	cases := map[string]func(*interactive.Grant){
		"another host":    func(g *interactive.Grant) { g.Host = "other.example.com" },
		"another app":     func(g *interactive.Grant) { g.App = "blog" },
		"another account": func(g *interactive.Grant) { g.Account = domains.Sqid(8) },
		"past its pickup": func(g *interactive.Grant) {
			g.IssuedAt, g.PickupBy = time.Now().Add(-2*time.Minute), time.Now().Add(-time.Second)
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			wd := newIxWorld(t)
			rec := ixRecord(ixID(t), time.Now().Add(time.Minute))
			g := wd.grant(rec, nil, mutate)
			if g.Account != rec.Account || g.App != rec.App {
				// The grant lives at the record's key all the same.
				wire, _, err := wd.store.Store.Get(context.Background(), interactive.GrantKey(g.Account, g.App, g.ID))
				if err != nil {
					t.Fatal(err)
				}
				if _, err := wd.store.Store.Put(context.Background(), interactive.GrantKey(rec.Account, rec.App, g.ID), wire, ""); err != nil {
					t.Fatal(err)
				}
			}
			wd.w.note(rec)
			wd.w.pass(context.Background())
			wd.wait()
			if wd.dialed.Load() != 0 || len(wd.launch.calls()) != 0 {
				t.Fatalf("%s: %d dials, %d launches", name, wd.dialed.Load(), len(wd.launch.calls()))
			}
		})
	}
}

// A malformed id never becomes a store key (carried from Task 3).
func TestInteractiveWorkerChecksTheIDBeforeTheGrantKey(t *testing.T) {
	wd := newIxWorld(t)
	for _, id := range []string{"../../../control/serial", "tty_short", ""} {
		rec := ixRecord(id, time.Now().Add(time.Minute))
		wd.w.note(rec)
		wd.w.pass(context.Background())
	}
	if gets, _, _ := wd.store.counts(); gets != 0 || wd.dialed.Load() != 0 {
		t.Fatalf("malformed ids: %d GETs (%v), %d dials", gets, wd.store.keys, wd.dialed.Load())
	}
}

// A dial the door refuses is logged once, starts nothing and is not tried
// again.
func TestInteractiveWorkerLogsADoorRefusalOnce(t *testing.T) {
	wd := newIxWorld(t)
	logs := captureLog(t)
	wd.door.refuse = http.StatusNotFound
	rec, _ := wd.session()
	wd.wait()
	wd.w.note(rec)
	wd.w.pass(context.Background())
	wd.wait()
	if len(wd.door.dials()) != 1 || len(wd.launch.calls()) != 0 {
		t.Fatalf("a refused door: %d dials, %d launches", len(wd.door.dials()), len(wd.launch.calls()))
	}
	if n := strings.Count(logs(), rec.Interactive.ID); n != 1 {
		t.Fatalf("the refusal was logged %d times:\n%s", n, logs())
	}
}

func TestInteractiveWorkerPassesTheProcessThrough(t *testing.T) {
	for _, c := range []struct {
		name    string
		open    interactive.Open
		process string
		args    []string
	}{
		{"console", interactive.Open{Schema: 1, Process: release.ProcessConsole, Term: "screen", Cols: 120, Rows: 40}, release.ProcessConsole, nil},
		{"argv", interactive.Open{Schema: 1, Argv: []string{"bin/rails", "c"}}, "", []string{"bin/rails", "c"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			wd := newIxWorld(t)
			wd.door.open = c.open
			rec, _ := wd.session()
			wd.door.wantStatus(t, interactive.StateStarting)
			wd.door.wantStatus(t, interactive.StateStarted)
			calls := wd.launch.calls()
			if len(calls) != 1 {
				t.Fatalf("%d launches", len(calls))
			}
			sp := calls[0]
			want := c.open.Normalized()
			if sp.RunID != rec.Interactive.ID || sp.Process != c.process || fmt.Sprint(sp.Args) != fmt.Sprint(c.args) ||
				(c.args == nil) != (sp.Args == nil) || sp.TTY == nil ||
				sp.TTY.Term != want.Term || int(sp.TTY.Cols) != want.Cols || int(sp.TTY.Rows) != want.Rows ||
				sp.RunDir != "" || sp.Stdout != nil || sp.Stderr != nil {
				t.Fatalf("spec %+v (tty %+v), want process %q args %q tty %s %dx%d", sp, sp.TTY, c.process, c.args, want.Term, want.Cols, want.Rows)
			}
			if rt := wd.launch.routes[0]; rt.Host != ixHost {
				t.Fatalf("launched on %+v", rt)
			}
			wd.launch.handle.finish(instancectl.CmdStatus{State: instancectl.CmdDone, Code: "exited", Status: "0"})
			wd.launch.handle.term.(*ixTerm).outW.Close()
			if e := wd.door.wantEnd(t); e.Reason != interactive.EndExited {
				t.Fatalf("end %+v", e)
			}
			wd.wait()
		})
	}
}

// A refusal over the connection is an End refused, and nothing starts.
func ixRefusal(t *testing.T, wd *ixWorld, rec provision.Record, want string) {
	t.Helper()
	wd.w.note(rec)
	wd.w.pass(context.Background())
	e := wd.door.wantEnd(t)
	if e.Reason != interactive.EndRefused || e.Refused != want {
		t.Fatalf("end %+v, want refused %q", e, want)
	}
	wd.wait()
	if n := len(wd.launch.calls()); n != 0 {
		t.Fatalf("a refused session launched %d times", n)
	}
}

func TestInteractiveWorkerRefusesWhenTheAppDisallows(t *testing.T) {
	wd := newIxWorld(t)
	if _, err := appconfig.SetInteractive(context.Background(), wd.store.Store, ixAcct, "shop", false); err != nil {
		t.Fatal(err)
	}
	rec := ixRecord(ixID(t), time.Now().Add(time.Minute))
	wd.grant(rec, nil, nil)
	ixRefusal(t, wd, rec, interactive.RefusedOff)
	if got := wd.eventMsgs(); len(got) != 1 || got[0] != "interactive session "+rec.Interactive.ID+" did not start: interactive sessions are off for this app" {
		t.Fatalf("events %q", got)
	}
}

// The setting is read from the default bundle (carried from Task 4): an
// environment's bundle that says on does not allow a session.
func TestInteractiveWorkerReadsTheDefaultBundle(t *testing.T) {
	wd := newIxWorld(t)
	if _, err := appconfig.SetInteractive(context.Background(), wd.store.Store, ixAcct, "shop", false); err != nil {
		t.Fatal(err)
	}
	env := appconfig.Manifest{Schema: 1, App: "shop", Interactive: true, Vars: map[string]appconfig.Var{}}
	body, _ := json.Marshal(env)
	if _, err := wd.store.Store.Put(context.Background(), release.AppPrefix(ixAcct, "shop")+"environments/production/config.json", body, ""); err != nil {
		t.Fatal(err)
	}
	rec := ixRecord(ixID(t), time.Now().Add(time.Minute))
	rec.Environment = "production"
	wd.grant(rec, nil, nil)
	ixRefusal(t, wd, rec, interactive.RefusedOff)
}

func TestInteractiveWorkerRefusesAnotherIncarnation(t *testing.T) {
	wd := newIxWorld(t)
	rec := ixRecord(ixID(t), time.Now().Add(time.Minute))
	wd.grant(rec, nil, func(g *interactive.Grant) { g.Incarnation = "inc-of-an-older-instance" })
	ixRefusal(t, wd, rec, runs.RefusedIncarnation)
}

func TestInteractiveWorkerRefusesAnUncommittedImport(t *testing.T) {
	wd := newIxWorld(t)
	rec := ixRecord(ixID(t), time.Now().Add(time.Minute))
	rec.Seed = &provision.SeedSource{ID: "seed_1", Kind: seeds.KindImport, State: seeds.StateSwapped, By: "t", At: time.Now().UTC()}
	if !rec.ImportUncommitted() {
		t.Fatal("fixture: the record is not an uncommitted import")
	}
	wd.grant(rec, nil, nil)
	ixRefusal(t, wd, rec, runs.RefusedImport)
}

func TestInteractiveWorkerMapsLaunchRefusals(t *testing.T) {
	for _, c := range []struct {
		err             error
		refused, detail string
		words           string
	}{
		{activator.ErrCmdClaim, runs.RefusedClaim, "", "the box has host claims armed"},
		{activator.ErrCmdNotNested, runs.RefusedFlat, "", "the box is not on the nested layout yet"},
		{&activator.CmdWakeError{Reason: "its database could not be restored", Err: errors.New("s3")}, runs.RefusedWake,
			"its database could not be restored", "the instance did not wake. its database could not be restored"},
		{activator.ErrTTYBusy, interactive.RefusedBusy, "", "the box was still closing the last session"},
	} {
		t.Run(c.refused, func(t *testing.T) {
			wd := newIxWorld(t)
			wd.launch.err = fmt.Errorf("activator: %w", c.err)
			rec := ixRecord(ixID(t), time.Now().Add(time.Minute))
			wd.grant(rec, nil, nil)
			wd.w.note(rec)
			wd.w.pass(context.Background())
			wd.door.wantStatus(t, interactive.StateStarting)
			e := wd.door.wantEnd(t)
			if e.Reason != interactive.EndRefused || e.Refused != c.refused || e.Detail != c.detail || !e.Started.IsZero() {
				t.Fatalf("end %+v, want refused %q detail %q", e, c.refused, c.detail)
			}
			wd.wait()
			if got := wd.eventMsgs(); len(got) != 1 || got[0] != "interactive session "+rec.Interactive.ID+" did not start: "+c.words {
				t.Fatalf("events %q", got)
			}
		})
	}
}

// Any other launch error, and a stop that beat the start, are interruptions
// before the start.
func TestInteractiveWorkerReportsAFailedStart(t *testing.T) {
	for _, c := range []struct {
		err    error
		detail string
	}{
		{errors.New("control: connection refused"), runs.InterruptedStartFailed},
		{&activator.CmdStoppedError{Reason: activator.StopRestart}, activator.StopRestart},
		{fmt.Errorf("activator: %w", activator.ErrCmdIncarnation), runs.InterruptedStartFailed},
	} {
		wd := newIxWorld(t)
		wd.launch.err = c.err
		rec, _ := wd.session()
		wd.door.wantStatus(t, interactive.StateStarting)
		e := wd.door.wantEnd(t)
		if e.Reason != interactive.EndInterrupted || e.Detail != c.detail || !e.Started.IsZero() {
			t.Fatalf("end %+v, want interrupted %q", e, c.detail)
		}
		wd.wait()
		if got := wd.eventMsgs(); len(got) != 1 || got[0] != "interactive session "+rec.Interactive.ID+" did not start: "+c.detail {
			t.Fatalf("events %q", got)
		}
	}
}

func TestInteractiveWorkerOnlyActsOnOwnedRows(t *testing.T) {
	notManaged := ixRoute(ixHost)
	notManaged.Socket = ""
	otherAcct := ixRoute(ixHost)
	otherAcct.Account = domains.Sqid(8)
	unprovisioned := ixRoute(ixHost)
	unprovisioned.Provisioned = false
	for name, rt := range map[string]*registry.Route{"no row": nil, "not the activator's": notManaged,
		"another account's": otherAcct, "not provisioned": unprovisioned} {
		t.Run(name, func(t *testing.T) {
			wd := newIxWorld(t)
			wd.w.routes = ixRoutes(rt)
			wd.session()
			wd.wait()
			if gets, _, _ := wd.store.counts(); gets != 0 || wd.dialed.Load() != 0 || len(wd.launch.calls()) != 0 {
				t.Fatalf("%s: %d GETs, %d dials, %d launches", name, gets, wd.dialed.Load(), len(wd.launch.calls()))
			}
		})
	}
	// Control: the owned row dials.
	wd := newIxWorld(t)
	wd.session()
	wd.door.wantStatus(t, interactive.StateStarting)
	if wd.dialed.Load() != 1 {
		t.Fatal("an owned row did not dial")
	}
}

func TestInteractiveWorkerOnAnHARouteOnlyWhenItHoldsTheHost(t *testing.T) {
	ha := ixRoute(ixHost)
	ha.HA = true
	t.Run("not held", func(t *testing.T) {
		wd := newIxWorld(t)
		wd.w.routes = ixRoutes(ha)
		var asked []string
		wd.w.holds = func(h string) bool { asked = append(asked, h); return false }
		logs := captureLog(t)
		rec := ixRecord(ixID(t), time.Now().Add(time.Minute))
		wd.grant(rec, nil, nil)
		wd.store.reset()
		wd.w.note(rec)
		wd.w.pass(context.Background())
		wd.wait()
		if gets, _, _ := wd.store.counts(); gets != 0 || wd.dialed.Load() != 0 || fmt.Sprint(asked) != "["+ixHost+"]" {
			t.Fatalf("a non-holder: %d GETs, %d dials, asked %q", gets, wd.dialed.Load(), asked)
		}
		if strings.Contains(logs(), rec.Interactive.ID) {
			t.Fatalf("a non-holder logged the session:\n%s", logs())
		}
	})
	t.Run("held", func(t *testing.T) {
		wd := newIxWorld(t)
		wd.w.routes = ixRoutes(ha)
		wd.w.holds = func(string) bool { return true }
		wd.session()
		wd.door.wantStatus(t, interactive.StateStarting)
	})
	t.Run("not HA", func(t *testing.T) {
		wd := newIxWorld(t)
		wd.w.holds = func(string) bool { t.Error("holds consulted for a route that is not HA"); return false }
		wd.session()
		wd.door.wantStatus(t, interactive.StateStarting)
	})
}

// The worker acts only on records reconcile's judged pass hands it: a
// record whose host incarnation slot no longer vouches for it never reaches
// the worker, so nothing is read for it and nothing dials. The control's
// slot vouches.
func TestInteractiveWorkerReadsRecordsJudged(t *testing.T) {
	for _, vouched := range []bool{false, true} {
		t.Run(fmt.Sprintf("vouched=%v", vouched), func(t *testing.T) {
			wd := newIxWorld(t)
			ctx := context.Background()
			judge := provision.NewLifetimeJudge()
			wd.w.judge = judge
			rec := ixRecord(ixID(t), time.Now().Add(time.Minute))
			rec.Pool, rec.Incarnation = "shared", 1
			if err := console.WriteAccountManifest(ctx, wd.store.Store, 7, ixAcct, "Shop", time.Now()); err != nil {
				t.Fatal(err)
			}
			if err := provision.PutManifest(ctx, wd.store.Store, ixAcct, "shop", provision.Manifest{Schema: 1, App: "shop", Domain: "example.com"}); err != nil {
				t.Fatal(err)
			}
			if err := provision.CreateRecord(ctx, wd.store.Store, rec); err != nil {
				t.Fatal(err)
			}
			state := provision.SlotLive
			if !vouched {
				state = provision.SlotRetired
			}
			if _, err := provision.WriteHostIncarnation(ctx, wd.store.Store, ixHost,
				provision.HostIncarnation{Account: rec.Account, App: rec.App, Incarnation: 1, State: state}, ""); err != nil {
				t.Fatal(err)
			}
			wd.grant(rec, nil, nil)
			armedInteractive.Store(wd.w)
			t.Cleanup(func() { armedInteractive.Store(nil) })
			reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { reg.Close() })
			cfg := withInteractiveHook(provision.ReconcileConfig{Region: "uk", Pools: []string{"shared"}, DataDir: t.TempDir(), Judge: judge, DryRun: true})
			if err := provision.Reconcile(ctx, wd.store.Store, reg, cfg); err != nil {
				t.Fatal(err)
			}
			wd.store.reset()
			runInteractivePass(ctx)
			gets, _, _ := wd.store.counts()
			if !vouched {
				wd.wait()
				if gets != 0 || wd.dialed.Load() != 0 {
					t.Fatalf("a stale record: %d GETs (%q), %d dials", gets, wd.store.keys, wd.dialed.Load())
				}
				return
			}
			wd.door.wantStatus(t, interactive.StateStarting)
			if wd.dialed.Load() != 1 {
				t.Fatal("control: a vouched record did not dial")
			}
		})
	}
}

func TestInteractiveWorkerPresentsTheFleetCredential(t *testing.T) {
	wd := newIxWorld(t)
	wd.w.fleet = func() (string, string, bool) { return "f/box-a", "tok", true }
	_, g := wd.session()
	wd.door.wantStatus(t, interactive.StateStarting)
	h := wd.door.dials()[0]
	if h.Get("Authorization") != "Bearer tok" || h.Get("Carlos-Tunnel-Name") != "f/box-a" ||
		h.Get(interactive.HeaderToken) != g.Token || h.Get("X-Carlos-Box") != "box-a" {
		t.Fatalf("dial headers %v", h)
	}
	// Control: a platform box sends neither fleet header.
	wd2 := newIxWorld(t)
	wd2.session()
	wd2.door.wantStatus(t, interactive.StateStarting)
	h = wd2.door.dials()[0]
	if h.Get("Authorization") != "" || h.Get("Carlos-Tunnel-Name") != "" || h.Get("X-Carlos-Box") != "box-a" {
		t.Fatalf("platform dial headers %v", h)
	}
}

// The bridge: output to Data frames, Data to the terminal, Resize to the
// terminal; the command's exit ends the session after its last output.
func TestInteractiveWorkerBridgesAndEndsAfterTheLastOutput(t *testing.T) {
	wd := newIxWorld(t)
	inbound := make(chan ixFrame, 4)
	wd.door.script = func(ws *websocket.Conn) {
		go func() {
			for f := range inbound {
				_ = interactive.Send(ws, f.kind, f.payload)
			}
		}()
		wd.door.collect(ws)
	}
	rec, _ := wd.session()
	defer close(inbound)
	wd.door.wantStatus(t, interactive.StateStarting)
	wd.door.wantStatus(t, interactive.StateStarted)
	inbound <- ixFrame{interactive.KindData, []byte("puts 1\r")}
	inbound <- ixFrame{interactive.KindResize, interactive.ResizePayload(132, 50)}
	term := wd.launch.handle.term.(*ixTerm)
	waitFor(t, "the input and the resize", func() bool {
		term.mu.Lock()
		defer term.mu.Unlock()
		return term.in.String() == "puts 1\r" && len(term.resizes) == 1 && term.resizes[0] == [2]uint16{132, 50}
	})
	big := bytes.Repeat([]byte("x"), 100<<10)
	go func() {
		term.outW.Write(big)
		wd.launch.handle.finish(instancectl.CmdStatus{State: instancectl.CmdDone, Code: "exited", Status: "3"})
		time.Sleep(50 * time.Millisecond)
		term.outW.Write([]byte("bye"))
		term.outW.CloseWithError(errors.New("read /dev/ptmx: input/output error"))
	}()
	var got []byte
	for {
		f := wd.door.next(t)
		if f.kind == interactive.KindEnd {
			var e interactive.End
			if err := json.Unmarshal(f.payload, &e); err != nil || e.Reason != interactive.EndExited || e.Exit != 3 || e.Started.IsZero() || e.Box != "box-a" {
				t.Fatalf("end %s", f.payload)
			}
			break
		}
		if f.kind != interactive.KindData || len(f.payload) > 32<<10 {
			t.Fatalf("frame %q of %d bytes", f.kind, len(f.payload))
		}
		got = append(got, f.payload...)
	}
	if want := append(append([]byte{}, big...), "bye"...); !bytes.Equal(got, want) {
		t.Fatalf("output: %d bytes, want %d, End before the last output", len(got), len(want))
	}
	wd.wait()
	if stops, releases := wd.launch.handle.stopped(); len(stops) != 1 || releases != 1 {
		t.Fatalf("after the exit: %d stops, %d releases", len(stops), releases)
	}
	msgs := wd.eventMsgs()
	if len(msgs) != 2 || msgs[0] != "interactive session "+rec.Interactive.ID+" opened by alice@keymail.dev" ||
		!strings.HasPrefix(msgs[1], "interactive session "+rec.Interactive.ID+" ended with exit 3 after ") {
		t.Fatalf("events %q", msgs)
	}
}

func TestInteractiveWorkerEndsAnIdleSession(t *testing.T) {
	wd := newIxWorld(t)
	wd.w.idle = 50 * time.Millisecond
	wd.w.grace = 20 * time.Millisecond
	rec, _ := wd.session()
	wd.door.wantStatus(t, interactive.StateStarting)
	wd.door.wantStatus(t, interactive.StateStarted)
	e := wd.door.wantEnd(t)
	if e.Reason != interactive.EndIdle {
		t.Fatalf("end %+v, want idle", e)
	}
	wd.wait()
	if wd.launch.handle.term.(*ixTerm).hungUp() == 0 {
		t.Fatal("an idle session was not hung up")
	}
	if stops, releases := wd.launch.handle.stopped(); len(stops) == 0 || releases != 1 {
		t.Fatalf("%d stops, %d releases", len(stops), releases)
	}
	msgs := wd.eventMsgs()
	if len(msgs) != 2 || !strings.HasSuffix(msgs[1], ": 30 minutes passed without a keystroke") ||
		!strings.HasPrefix(msgs[1], "interactive session "+rec.Interactive.ID+" ended after ") {
		t.Fatalf("events %q", msgs)
	}
}

// Keystrokes hold the idle timer off.
func TestInteractiveWorkerKeystrokesResetTheIdleTimer(t *testing.T) {
	wd := newIxWorld(t)
	wd.w.idle = 300 * time.Millisecond
	wd.w.grace = 20 * time.Millisecond
	typed := make(chan struct{})
	wd.door.script = func(ws *websocket.Conn) {
		go func() {
			for range 8 {
				time.Sleep(100 * time.Millisecond)
				_ = interactive.Send(ws, interactive.KindData, []byte("a"))
			}
			close(typed)
		}()
		wd.door.collect(ws)
	}
	wd.session()
	wd.door.wantStatus(t, interactive.StateStarting)
	wd.door.wantStatus(t, interactive.StateStarted)
	start := time.Now()
	e := wd.door.wantEnd(t)
	<-typed
	if e.Reason != interactive.EndIdle || time.Since(start) < 800*time.Millisecond {
		t.Fatalf("end %+v after %s: keystrokes did not hold the idle timer", e, time.Since(start))
	}
	wd.wait()
}

func TestInteractiveWorkerEndsAtItsLimit(t *testing.T) {
	wd := newIxWorld(t)
	wd.w.max = 80 * time.Millisecond
	wd.w.grace = 20 * time.Millisecond
	wd.session()
	wd.door.wantStatus(t, interactive.StateStarting)
	wd.door.wantStatus(t, interactive.StateStarted)
	if e := wd.door.wantEnd(t); e.Reason != interactive.EndLimit {
		t.Fatalf("end %+v, want limit", e)
	}
	wd.wait()
	if !strings.HasSuffix(wd.eventMsgs()[1], ": it reached its 6 hour limit") {
		t.Fatalf("events %q", wd.eventMsgs())
	}
}

func TestInteractiveWorkerHangsUpThenStops(t *testing.T) {
	for _, exits := range []bool{false, true} {
		t.Run(fmt.Sprintf("exits within grace=%v", exits), func(t *testing.T) {
			wd := newIxWorld(t)
			wd.w.grace = 150 * time.Millisecond
			var hungAt atomic.Int64
			wd.door.script = func(ws *websocket.Conn) {
				go func() {
					time.Sleep(50 * time.Millisecond)
					raw, _ := json.Marshal(interactive.End{Reason: interactive.EndHangup, Ended: time.Now().UTC()})
					hungAt.Store(time.Now().UnixNano())
					_ = interactive.Send(ws, interactive.KindEnd, raw)
				}()
				wd.door.collect(ws)
			}
			h := wd.launch.handle
			term := h.term.(*ixTerm)
			go func() {
				waitFor(t, "the hangup", func() bool { return term.hungUp() > 0 })
				if exits {
					h.finish(instancectl.CmdStatus{State: instancectl.CmdDone, Code: "exited", Status: "129"})
				}
			}()
			wd.session()
			wd.door.wantStatus(t, interactive.StateStarting)
			wd.door.wantStatus(t, interactive.StateStarted)
			if e := wd.door.wantEnd(t); e.Reason != interactive.EndHangup {
				t.Fatalf("end %+v, want hangup", e)
			}
			wd.wait()
			stops, releases := h.stopped()
			if term.hungUp() == 0 || len(stops) == 0 || releases != 1 {
				t.Fatalf("hangups %d, stops %d, releases %d", term.hungUp(), len(stops), releases)
			}
			h.mu.Lock()
			listened := h.listenAtStop
			h.mu.Unlock()
			if len(listened) == 0 || !listened[0] {
				t.Fatal("the handoff listener was closed before the stop: the tty unit's ExecStopPost could not open its stdin")
			}
			after := stops[0].Sub(time.Unix(0, hungAt.Load()))
			if !exits && after < 150*time.Millisecond {
				t.Fatalf("stopped %s after the hangup, before the grace", after)
			}
			if exits && after >= 150*time.Millisecond {
				t.Fatalf("a unit that ended within the grace was stopped only after %s", after)
			}
			if !strings.HasSuffix(wd.eventMsgs()[1], ": the person's connection closed") {
				t.Fatalf("events %q", wd.eventMsgs())
			}
		})
	}
}

// The connection lost is a hangup, ended as lost.
func TestInteractiveWorkerHangsUpWhenTheConnectionIsLost(t *testing.T) {
	wd := newIxWorld(t)
	wd.w.grace = 20 * time.Millisecond
	wd.door.script = func(ws *websocket.Conn) {
		interactive.Receive(ws) // starting
		interactive.Receive(ws) // started
		ws.Close()
	}
	wd.session()
	wd.wait()
	h := wd.launch.handle
	if stops, releases := h.stopped(); h.term.(*ixTerm).hungUp() == 0 || len(stops) == 0 || releases != 1 {
		t.Fatalf("stops %d, releases %d", len(stops), releases)
	}
	if msgs := wd.eventMsgs(); len(msgs) != 2 || !strings.HasSuffix(msgs[1], ": the box lost its connection to the console") {
		t.Fatalf("events %q", msgs)
	}
}

// A console that goes silent is lost after KeepaliveLost; the box sends
// its own keepalive every KeepaliveEvery.
func TestInteractiveWorkerKeepsAliveAndLosesASilentConsole(t *testing.T) {
	wd := newIxWorld(t)
	wd.w.alive, wd.w.lost, wd.w.grace = 30*time.Millisecond, 250*time.Millisecond, 20*time.Millisecond
	alive := make(chan int, 1)
	wd.door.script = func(ws *websocket.Conn) {
		n := 0
		_ = ws.SetReadDeadline(time.Now().Add(5 * time.Second))
		for {
			kind, _, err := interactive.Receive(ws)
			if err != nil {
				break
			}
			if kind == interactive.KindAlive {
				n++
			}
		}
		alive <- n
	}
	wd.session()
	wd.wait()
	if n := <-alive; n < 3 {
		t.Fatalf("%d keepalives in the session", n)
	}
	if msgs := wd.eventMsgs(); len(msgs) != 2 || !strings.HasSuffix(msgs[1], ": the box lost its connection to the console") {
		t.Fatalf("events %q", msgs)
	}
}

func TestInteractiveWorkerReportsAnInterruption(t *testing.T) {
	wd := newIxWorld(t)
	h := wd.launch.handle
	rec, _ := wd.session()
	wd.door.wantStatus(t, interactive.StateStarting)
	wd.door.wantStatus(t, interactive.StateStarted)
	h.interrupt(activator.StopRestart, time.Now())
	h.term.(*ixTerm).close()
	h.finish(instancectl.CmdStatus{State: instancectl.CmdDone, Code: "killed", Status: "15"})
	e := wd.door.wantEnd(t)
	if e.Reason != interactive.EndInterrupted || e.Detail != activator.StopRestart {
		t.Fatalf("end %+v, want interrupted %q", e, activator.StopRestart)
	}
	wd.wait()
	if msgs := wd.eventMsgs(); len(msgs) != 2 || !strings.HasPrefix(msgs[1], "interactive session "+rec.Interactive.ID+" ended after ") ||
		!strings.HasSuffix(msgs[1], ": "+activator.StopRestart) {
		t.Fatalf("events %q", msgs)
	}
	if _, releases := h.stopped(); releases != 1 {
		t.Fatalf("%d releases", releases)
	}
}

// A stop asked for after the command had finished does not turn its exit
// into an interruption.
func TestInteractiveWorkerKeepsAnExitThatCameFirst(t *testing.T) {
	wd := newIxWorld(t)
	h := wd.launch.handle
	wd.session()
	wd.door.wantStatus(t, interactive.StateStarting)
	wd.door.wantStatus(t, interactive.StateStarted)
	h.finish(instancectl.CmdStatus{State: instancectl.CmdDone, Code: "exited", Status: "0"})
	time.Sleep(20 * time.Millisecond)
	h.interrupt(activator.StopIdle, time.Now().Add(time.Second))
	h.term.(*ixTerm).outW.Close()
	if e := wd.door.wantEnd(t); e.Reason != interactive.EndExited || e.Exit != 0 {
		t.Fatalf("end %+v, want exited 0", e)
	}
	wd.wait()
}

// A unit that ended without taking its terminal (activator.TTYStartFailed,
// decided after the stop has joined the handoff) is the box failing to
// start the command.
func TestInteractiveWorkerReportsAStartThatNeverTookItsTerminal(t *testing.T) {
	wd := newIxWorld(t)
	wd.w.drain = 50 * time.Millisecond
	h := wd.launch.handle
	wd.w.startFailed = func(term activator.Terminal, st instancectl.CmdStatus) bool {
		h.note("startFailed")
		return term == h.term && st.State == instancectl.CmdDone
	}
	wd.session()
	wd.door.wantStatus(t, interactive.StateStarting)
	wd.door.wantStatus(t, interactive.StateStarted)
	h.finish(instancectl.CmdStatus{State: instancectl.CmdDone, Code: "exited", Status: "1"})
	e := wd.door.wantEnd(t)
	if e.Reason != interactive.EndInterrupted || e.Detail != runs.InterruptedStartFailed {
		t.Fatalf("end %+v, want interrupted %q", e, runs.InterruptedStartFailed)
	}
	wd.wait()
	h.mu.Lock()
	order := strings.Join(h.events, ",")
	h.mu.Unlock()
	if !strings.HasPrefix(order, "stop,proven,startFailed") || !strings.HasSuffix(order, "release") {
		t.Fatalf("order %s: the start's verdict must follow the stop's proof", order)
	}
}

func TestInteractiveWorkerWritesNothingToTheBucket(t *testing.T) {
	wd := newIxWorld(t)
	rec := ixRecord(ixID(t), time.Now().Add(time.Minute))
	wd.grant(rec, nil, nil)
	wd.store.reset()
	wd.store.failWrites = true
	wd.w.note(rec)
	wd.w.pass(context.Background())
	wd.door.wantStatus(t, interactive.StateStarting)
	wd.door.wantStatus(t, interactive.StateStarted)
	wd.launch.handle.finish(instancectl.CmdStatus{State: instancectl.CmdDone, Code: "exited", Status: "0"})
	wd.launch.handle.term.(*ixTerm).outW.Close()
	if e := wd.door.wantEnd(t); e.Reason != interactive.EndExited {
		t.Fatalf("end %+v", e)
	}
	wd.wait()
	if _, writes, _ := wd.store.counts(); writes != 0 {
		t.Fatalf("the worker made %d writes", writes)
	}
}

// A newer session for the instance ends the one this worker still runs
// first, as replaced, and then starts.
func TestInteractiveWorkerReplacesAnOlderSession(t *testing.T) {
	wd := newIxWorld(t)
	wd.w.grace = 20 * time.Millisecond
	first := wd.launch.handle
	wd.session()
	wd.door.wantStatus(t, interactive.StateStarting)
	wd.door.wantStatus(t, interactive.StateStarted)

	// The second session's connection reports on frames2, with its own
	// handle; the first's still reports on the door's frames.
	second := newIxHandle(newIxTerm())
	wd.launch.mu.Lock()
	wd.launch.handle = second
	wd.launch.mu.Unlock()
	frames2 := make(chan ixFrame, 256)
	wd.door.mu.Lock()
	wd.door.script = func(ws *websocket.Conn) {
		for {
			_ = ws.SetReadDeadline(time.Now().Add(10 * time.Second))
			kind, p, err := interactive.Receive(ws)
			if err != nil {
				return
			}
			frames2 <- ixFrame{kind, p}
		}
	}
	wd.door.mu.Unlock()
	rec2 := ixRecord(ixID(t), time.Now().Add(time.Minute))
	wd.grant(rec2, nil, nil)
	wd.w.note(rec2)
	wd.w.pass(context.Background())
	if e := wd.door.wantEnd(t); e.Reason != interactive.EndReplaced {
		t.Fatalf("the old session's end %+v, want replaced", e)
	}
	waitFor(t, "the new session to start", func() bool { return len(wd.launch.calls()) == 2 })
	if stops, releases := first.stopped(); len(stops) == 0 || releases != 1 {
		t.Fatalf("the old session: %d stops, %d releases", len(stops), releases)
	}
	if calls := wd.launch.calls(); calls[1].RunID != rec2.Interactive.ID {
		t.Fatalf("second launch %+v", calls[1])
	}
	second.finish(instancectl.CmdStatus{State: instancectl.CmdDone, Code: "exited", Status: "0"})
	second.term.(*ixTerm).outW.Close()
	wd.wait()
}

func TestInteractiveSessionLines(t *testing.T) {
	start := time.Date(2026, 10, 30, 12, 0, 0, 0, time.UTC)
	end := start.Add(5*time.Minute + 3*time.Second + 400*time.Millisecond)
	if got := sessionStartedLine("tty_a", "alice@keymail.dev"); got != "interactive session tty_a opened by alice@keymail.dev" {
		t.Fatal(got)
	}
	ran := func(e interactive.End) interactive.End { e.Started, e.Ended = start, end; return e }
	for _, c := range []struct {
		e    interactive.End
		want string
	}{
		{ran(interactive.End{Reason: interactive.EndExited, Exit: 2}), "interactive session tty_a ended with exit 2 after 5m3s"},
		{ran(interactive.End{Reason: interactive.EndIdle}), "interactive session tty_a ended after 5m3s: 30 minutes passed without a keystroke"},
		{ran(interactive.End{Reason: interactive.EndLimit}), "interactive session tty_a ended after 5m3s: it reached its 6 hour limit"},
		{ran(interactive.End{Reason: interactive.EndHangup}), "interactive session tty_a ended after 5m3s: the person's connection closed"},
		{ran(interactive.End{Reason: interactive.EndLost}), "interactive session tty_a ended after 5m3s: the box lost its connection to the console"},
		{ran(interactive.End{Reason: interactive.EndReplaced}), "interactive session tty_a ended after 5m3s: a newer session on the same instance replaced it"},
		{ran(interactive.End{Reason: interactive.EndInterrupted, Detail: activator.StopRelease}), "interactive session tty_a ended after 5m3s: the instance moved to a new release"},
		{interactive.End{Reason: interactive.EndInterrupted, Detail: runs.InterruptedStartFailed, Ended: end}, "interactive session tty_a did not start: the box could not start the command"},
		{interactive.End{Reason: interactive.EndRefused, Refused: interactive.RefusedOff, Ended: end}, "interactive session tty_a did not start: interactive sessions are off for this app"},
		{interactive.End{Reason: interactive.EndRefused, Refused: interactive.RefusedBusy, Ended: end}, "interactive session tty_a did not start: the box was still closing the last session"},
		{interactive.End{Reason: interactive.EndRefused, Refused: runs.RefusedImport, Ended: end}, "interactive session tty_a did not start: the instance is an import that is not committed yet"},
	} {
		if got := sessionEndedLine("tty_a", c.e); got != c.want {
			t.Errorf("%+v: %q, want %q", c.e, got, c.want)
		}
	}
}

func TestInteractiveHookIsOnlyThereWhenArmed(t *testing.T) {
	armedInteractive.Store(nil)
	if cfg := withInteractiveHook(provision.ReconcileConfig{}); cfg.InteractiveSeen != nil {
		t.Fatal("an unarmed box must not hook reconcile")
	}
	runInteractivePass(context.Background()) // no-op, no panic
	wd := newIxWorld(t)
	armedInteractive.Store(wd.w)
	t.Cleanup(func() { armedInteractive.Store(nil) })
	cfg := withInteractiveHook(provision.ReconcileConfig{})
	if cfg.InteractiveSeen == nil {
		t.Fatal("an armed box hooks reconcile")
	}
	cfg.InteractiveSeen(ixRecord(ixID(t), time.Now().Add(time.Minute)))
	if len(wd.w.noted) != 1 {
		t.Fatal("the hook does not reach the worker")
	}
}

// The fleet credential is the tunnel's name and token, both set.
func TestInteractiveFleetCredential(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if name, tok, ok := fleetCredential(env(map[string]string{"CARLOS_TUNNEL_NAME": "f/box-a", "CARLOS_TUNNEL_TOKEN": "tok"}))(); !ok || name != "f/box-a" || tok != "tok" {
		t.Fatalf("%q %q %v", name, tok, ok)
	}
	for _, m := range []map[string]string{{}, {"CARLOS_TUNNEL_NAME": "f/box-a"}, {"CARLOS_TUNNEL_TOKEN": "tok"}} {
		if _, _, ok := fleetCredential(env(m))(); ok {
			t.Fatalf("%v gave a credential", m)
		}
	}
}

// armInteractivePass arms only with an activator, a registry, a store and a
// parseable CARLOS_RELEASE_PUBKEY, and otherwise says why once.
func TestArmInteractivePassNeedsItsInputs(t *testing.T) {
	armedInteractive.Store(nil)
	t.Cleanup(func() { armedInteractive.Store(nil) })
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	svc := activator.New(activator.Config{Bucket: "test-bucket", Idle: time.Minute}, &activator.ExecBackend{ServedPools: testSharedPoolEvidence, DataDir: t.TempDir()}, reg)
	t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "")
	t.Setenv("CARLOS_FLEET", "")
	t.Setenv("CARLOS_DEPLOYMENT_DIR", t.TempDir())
	keyB64 := base64.StdEncoding.EncodeToString(pub)
	for _, c := range []struct {
		name string
		svc  *activator.Service
		reg  *registry.Registry
		key  string
	}{
		{"no activator", nil, reg, keyB64},
		{"no registry", svc, nil, keyB64},
		{"no release key", svc, reg, ""},
		{"a bad release key", svc, reg, "bm90IGEga2V5"},
	} {
		t.Setenv("CARLOS_RELEASE_PUBKEY", c.key)
		logs := captureLog(t)
		armInteractivePass(c.svc, c.reg, nil, nil)
		if armedInteractive.Load() != nil || strings.Count(logs(), "agent: interactive sessions disabled: ") != 1 {
			t.Fatalf("%s: armed %v, log:\n%s", c.name, armedInteractive.Load() != nil, logs())
		}
	}
	t.Setenv("CARLOS_RELEASE_PUBKEY", keyB64)
	t.Setenv("CARLOS_TUNNEL_NAME", "f/box-a")
	t.Setenv("CARLOS_TUNNEL_TOKEN", "tok")
	judge := provision.NewLifetimeJudge()
	armInteractivePass(svc, reg, nil, judge)
	w := armedInteractive.Load()
	if w == nil || !w.pub.Equal(pub) || w.holds == nil || w.judge != judge || w.events != nil {
		t.Fatalf("all inputs: armed %+v", w)
	}
	if name, tok, ok := w.fleet(); !ok || name != "f/box-a" || tok != "tok" {
		t.Fatalf("fleet credential %q %q %v", name, tok, ok)
	}
}

// ixConsole is a real console (console.NewServer over the deployment
// store, its mux and box door) with bah's shop, interactive sessions on, a
// hibernating instance at ixHost, and a CLI token for its owner.
type ixConsole struct {
	ts    *httptest.Server
	store release.Store
	cst   *console.Store
	pub   ed25519.PublicKey
	token string
}

func newIxConsole(t *testing.T) *ixConsole {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rs := release.NewDirStore(t.TempDir())
	dir := t.TempDir()
	cst, err := console.Open(filepath.Join(dir, "console.db"))
	if err != nil {
		t.Fatal(err)
	}
	var srv *console.Server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { srv.ServeHTTP(w, r) }))
	t.Cleanup(func() {
		ts.Close()
		cst.Close()
	})
	if srv, err = console.NewServer(console.Config{Origin: ts.URL, Keymail: "http://keymail.invalid",
		Registry: filepath.Join(dir, "registry.db"), Releases: rs, ReleasePub: pub, Key: priv, AppScheme: "http",
		HomeRegion: "uk"}, cst); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	owner := "paul@keymail.dev"
	if err := cst.CreateAccount(7, ixAcct, "Shop", owner, now); err != nil {
		t.Fatal(err)
	}
	if _, err := cst.CreateAppIn(7, "shop", owner, now); err != nil {
		t.Fatal(err)
	}
	if err := console.WriteAccountManifest(context.Background(), rs, 7, ixAcct, "Shop", now); err != nil {
		t.Fatal(err)
	}
	userCode, deviceCode, err := cst.NewCLIAuth("paul@laptop", "127.0.0.1", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := cst.ApproveCLIAuth(userCode, owner, now); err != nil {
		t.Fatal(err)
	}
	_, token, _, err := cst.PollCLIAuth(deviceCode, now)
	if err != nil || token == "" {
		t.Fatalf("no CLI token: %v", err)
	}
	yes := true
	rec := provision.Record{Schema: 1, Host: ixHost, Slug: "shop", App: "shop", Account: ixAcct, Region: "uk", Channel: "stable",
		CreatedAt: time.Now().UTC(), Hibernate: &yes}
	if err := provision.CreateRecord(context.Background(), rs, rec); err != nil {
		t.Fatal(err)
	}
	if _, err := appconfig.SetInteractive(context.Background(), rs, ixAcct, "shop", true); err != nil {
		t.Fatal(err)
	}
	// Passkey approval off for shop, as an owner's approved loosening does,
	// straight in the policy table (the console tests' ixPasskeyOff): these
	// tests are of the box's half of a session, from before the passkey
	// gate, and an approval needs a browser and a passkey they do not have.
	life, _, err := cst.AppLifetime(context.Background(), 7, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if err := cst.PutInteractivePolicy(context.Background(), life, console.InteractivePolicy{PasskeyOff: true}, owner, now); err != nil {
		t.Fatal(err)
	}
	return &ixConsole{ts: ts, store: rs, cst: cst, pub: pub, token: token}
}

// open dials the session door as the owner, sends o and waits for the
// Status waiting that says the session is admitted.
func (c *ixConsole) open(t *testing.T, o interactive.Open) *websocket.Conn {
	t.Helper()
	u, err := interactive.WebSocketURL(c.ts.URL + "/api/cli/apps/" + ixAcct + "/shop/instances/" + ixHost + "/interactive")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ws, err := interactive.Dial(ctx, u, c.ts.URL, http.Header{"Authorization": {"Bearer " + c.token}})
	if err != nil {
		t.Fatalf("dial the session door: %v", err)
	}
	t.Cleanup(func() { ws.Close() })
	if err := interactive.SendJSON(ws, interactive.KindOpen, o); err != nil {
		t.Fatal(err)
	}
	if st := cliStatus(t, ws); st != interactive.StateWaiting {
		t.Fatalf("first status %q, want waiting", st)
	}
	return ws
}

// record is the stored record of ixHost.
func (c *ixConsole) record(t *testing.T) provision.Record {
	t.Helper()
	rec, err := provision.GetRecord(context.Background(), c.store, ixAcct, "shop", ixHost)
	if err != nil {
		t.Fatal(err)
	}
	return *rec
}

func (c *ixConsole) audit(t *testing.T) []string {
	t.Helper()
	evs, err := c.cst.Events(7, "shop", 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range evs {
		out = append(out, e.Action)
	}
	return out
}

// cliNext is the CLI's next frame other than a keepalive.
func cliNext(t *testing.T, ws *websocket.Conn) (byte, []byte) {
	t.Helper()
	for {
		_ = ws.SetReadDeadline(time.Now().Add(10 * time.Second))
		kind, p, err := interactive.Receive(ws)
		if err != nil {
			t.Fatalf("the CLI's connection: %v", err)
		}
		if kind != interactive.KindAlive {
			return kind, p
		}
	}
}

func cliStatus(t *testing.T, ws *websocket.Conn) string {
	t.Helper()
	kind, p := cliNext(t, ws)
	var st interactive.Status
	if kind != interactive.KindStatus || json.Unmarshal(p, &st) != nil {
		t.Fatalf("frame %q %s, want a Status", kind, p)
	}
	return st.State
}

func cliEnd(t *testing.T, ws *websocket.Conn) interactive.End {
	t.Helper()
	for {
		kind, p := cliNext(t, ws)
		if kind == interactive.KindData {
			continue
		}
		var e interactive.End
		if kind != interactive.KindEnd || json.Unmarshal(p, &e) != nil {
			t.Fatalf("frame %q %s, want an End", kind, p)
		}
		return e
	}
}

// grantStore serves one saved grant at its key, whatever the store under
// it holds now: worker B reads the grant A read, as if the console had not
// yet deleted it.
type grantStore struct {
	release.Store
	key  string
	wire []byte
}

func (s *grantStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == s.key {
		return s.wire, "etag", nil
	}
	return s.Store.Get(ctx, key)
}

func TestARestartedWorkerCannotRelaunchAnEndedSession(t *testing.T) {
	c := newIxConsole(t)
	cli := c.open(t, interactive.Open{Schema: 1, Argv: []string{"sh"}, Term: "xterm", Cols: 80, Rows: 24})
	rec := c.record(t)
	if rec.Interactive == nil {
		t.Fatal("the console wrote no marker")
	}
	id := rec.Interactive.ID
	key := interactive.GrantKey(ixAcct, "shop", id)
	wire, _, err := c.store.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}

	// Worker A runs the session, which ends early: the command exits.
	launchA := &ixLaunch{handle: newIxHandle(newIxTerm())}
	a := newInteractiveWorker(c.store, ixRoutes(ixRoute(ixHost)), launchA, c.pub, "box-a")
	endSessionsWith(t, func() *interactiveWorker { return a })
	a.note(rec)
	a.pass(context.Background())
	if st := cliStatus(t, cli); st != interactive.StateStarting {
		t.Fatalf("status %q", st)
	}
	if st := cliStatus(t, cli); st != interactive.StateStarted {
		t.Fatalf("status %q", st)
	}
	launchA.handle.finish(instancectl.CmdStatus{State: instancectl.CmdDone, Code: "exited", Status: "0"})
	launchA.handle.term.(*ixTerm).outW.Close()
	if e := cliEnd(t, cli); e.Reason != interactive.EndExited {
		t.Fatalf("A's end %+v", e)
	}
	waitFor(t, "A's session to end", func() bool { a.mu.Lock(); defer a.mu.Unlock(); return len(a.active) == 0 })

	// Worker B, as after an agent restart: nothing seen. Its grant is valid
	// and before its pickup, but the door has ended the session.
	logs := captureLog(t)
	launchB := &ixLaunch{handle: newIxHandle(newIxTerm())}
	b := newInteractiveWorker(&grantStore{Store: c.store, key: key, wire: wire}, ixRoutes(ixRoute(ixHost)), launchB, c.pub, "box-a")
	endSessionsWith(t, func() *interactiveWorker { return b })
	var dials atomic.Int32
	dial := b.dial
	b.dial = func(ctx context.Context, url, origin string, h http.Header) (*websocket.Conn, error) {
		dials.Add(1)
		return dial(ctx, url, origin, h)
	}
	for range 2 {
		b.note(rec)
		b.pass(context.Background())
		waitFor(t, "B's attempt to end", func() bool { b.mu.Lock(); defer b.mu.Unlock(); return len(b.active) == 0 })
	}
	if dials.Load() != 1 || len(launchB.calls()) != 0 {
		t.Fatalf("B: %d dials, %d launches; want one dial the door refuses, no launch", dials.Load(), len(launchB.calls()))
	}
	if n := strings.Count(logs(), id); n != 1 {
		t.Fatalf("B logged the refusal %d times:\n%s", n, logs())
	}
	if !b.isSeen(id) {
		t.Fatal("B did not mark the id seen")
	}
}

// The session worker rides the runs worker's triggers (the request budget:
// nothing polled of its own): every production function that arms the runs
// worker, hooks its note into reconcile or runs its pass does the same for
// the session worker.
func TestInteractiveWorkerIsWiredBesideTheRunsWorker(t *testing.T) {
	// The function that arms the session worker also joins it at shutdown
	// (fix round 1, P2).
	pairs := map[string]string{"armRunsPass": "armInteractivePass", "withRunsHook": "withInteractiveHook", "runRunsPass": "runInteractivePass",
		"armInteractivePass": "shutdownInteractive"}
	found := map[string]int{}
	// reconcileSerializedAuth (withRunsHook, withInteractiveHook) moved from
	// agent.go to reconcile_filter.go (S3 polling part 4, Task 3).
	for _, name := range []string{"agent.go", "changeindex.go", "reconcile_filter.go"} {
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			calls := map[string]bool{}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if c, ok := n.(*ast.CallExpr); ok {
					if id, ok := c.Fun.(*ast.Ident); ok {
						calls[id.Name] = true
					}
				}
				return true
			})
			for runs, sessions := range pairs {
				if calls[runs] {
					found[runs]++
					if !calls[sessions] {
						t.Errorf("%s: %s calls %s but not %s", name, fd.Name.Name, runs, sessions)
					}
				}
			}
		}
	}
	for runs := range pairs {
		if found[runs] == 0 {
			t.Errorf("no production call of %s found", runs)
		}
	}
}

// The launch is bound to the lifetime the grant authorized (fix round 1,
// P1): a row that is another lifetime by the launch starts nothing and ends
// the session as a start failure, within the same two GETs; the launch
// names the authorized lifetime to the activator, which refuses an awake
// entry of any other (TestRunCmdBindsASessionToItsIncarnation).
func TestInteractiveWorkerBindsTheLaunchToTheAuthorizedIncarnation(t *testing.T) {
	t.Run("replaced between pickup and launch", func(t *testing.T) {
		wd := newIxWorld(t)
		var reads atomic.Int32
		wd.w.routes = func(h string) (*registry.Route, error) {
			rt := ixRoute(ixHost)
			rt.Incarnation = 1
			if reads.Add(1) > 1 {
				rt.Incarnation = 2 // deleted and created again since the pickup
			}
			return rt, nil
		}
		rec := ixRecord(ixID(t), time.Now().Add(time.Minute))
		rec.Incarnation = 1
		wd.grant(rec, nil, nil)
		wd.store.reset()
		wd.w.note(rec)
		wd.w.pass(context.Background())
		wd.door.wantStatus(t, interactive.StateStarting)
		e := wd.door.wantEnd(t)
		if e.Reason != interactive.EndInterrupted || e.Detail != runs.InterruptedStartFailed {
			t.Fatalf("end %+v, want a start failure", e)
		}
		wd.wait()
		if n := len(wd.launch.calls()); n != 0 {
			t.Fatalf("%d launches against another lifetime", n)
		}
		if gets, writes, lists := wd.store.counts(); gets != 2 || writes != 0 || lists != 0 {
			t.Fatalf("requests: %d GETs, %d writes, %d lists; want the same two GETs", gets, writes, lists)
		}
	})
	t.Run("the activator is told the lifetime", func(t *testing.T) {
		wd := newIxWorld(t)
		rt := ixRoute(ixHost)
		rt.Incarnation = 4
		wd.w.routes = ixRoutes(rt)
		rec := ixRecord(ixID(t), time.Now().Add(time.Minute))
		rec.Incarnation = 4
		wd.grant(rec, nil, nil)
		wd.w.note(rec)
		wd.w.pass(context.Background())
		wd.door.wantStatus(t, interactive.StateStarting)
		wd.door.wantStatus(t, interactive.StateStarted)
		if calls := wd.launch.calls(); len(calls) != 1 || calls[0].Incarnation != 4 || wd.launch.routes[0].Incarnation != 4 {
			t.Fatalf("launch %+v on %+v, want lifetime 4", calls, wd.launch.routes)
		}
		wd.launch.handle.finish(instancectl.CmdStatus{State: instancectl.CmdDone, Code: "exited", Status: "0"})
		wd.launch.handle.term.(*ixTerm).outW.Close()
		wd.door.wantEnd(t)
		wd.wait()
	})
	// Lifetime 0 is a value (fix round 2 ruling): a record and a row with
	// no lifetime fields match, and the launch names 0; a record of 0 on a
	// row of lifetime 1 does not.
	t.Run("a record and a row with no lifetime", func(t *testing.T) {
		wd := newIxWorld(t) // ixRecord and ixRoute carry no lifetime
		wd.session()
		wd.door.wantStatus(t, interactive.StateStarting)
		wd.door.wantStatus(t, interactive.StateStarted)
		if calls := wd.launch.calls(); len(calls) != 1 || calls[0].Incarnation != 0 || wd.launch.routes[0].Incarnation != 0 {
			t.Fatalf("launch %+v on %+v, want lifetime 0", calls, wd.launch.routes)
		}
		wd.launch.handle.finish(instancectl.CmdStatus{State: instancectl.CmdDone, Code: "exited", Status: "0"})
		wd.launch.handle.term.(*ixTerm).outW.Close()
		wd.door.wantEnd(t)
		wd.wait()
	})
	t.Run("a record with no lifetime on a row of lifetime 1", func(t *testing.T) {
		wd := newIxWorld(t)
		rt := ixRoute(ixHost)
		rt.Incarnation = 1
		wd.w.routes = ixRoutes(rt)
		wd.session()
		wd.door.wantStatus(t, interactive.StateStarting)
		if e := wd.door.wantEnd(t); e.Reason != interactive.EndInterrupted || e.Detail != runs.InterruptedStartFailed {
			t.Fatalf("end %+v, want a start failure", e)
		}
		wd.wait()
		if n := len(wd.launch.calls()); n != 0 {
			t.Fatalf("%d launches against another lifetime", n)
		}
	})
}

// The End, the start-failure verdict and Release wait for the activator's
// proof that the unit is gone (fix round 1, P2). A Stop that runs out of its
// budget without the proof keeps the settlement pending, and each Stop's
// budget starts when it is asked for, not when the session started.
func TestInteractiveWorkerEndWaitsForTheSettlement(t *testing.T) {
	wd := newIxWorld(t)
	wd.w.stopBound = 120 * time.Millisecond
	wd.w.drain = 20 * time.Millisecond
	h := wd.launch.handle
	h.slowStop = true
	var verdicts atomic.Int32
	wd.w.startFailed = func(activator.Terminal, instancectl.CmdStatus) bool { verdicts.Add(1); return false }
	wd.session()
	wd.door.wantStatus(t, interactive.StateStarting)
	wd.door.wantStatus(t, interactive.StateStarted)
	time.Sleep(300 * time.Millisecond) // longer than one stop budget
	h.finish(instancectl.CmdStatus{State: instancectl.CmdDone, Code: "exited", Status: "0"})
	waitFor(t, "two stops without proof", func() bool { stops, _ := h.stopped(); return len(stops) >= 2 })
	select {
	case f := <-wd.door.frames:
		if f.kind != interactive.KindAlive {
			t.Fatalf("frame %q before the proof", f.kind)
		}
	default:
	}
	if _, releases := h.stopped(); releases != 0 || verdicts.Load() != 0 {
		t.Fatalf("before the proof: %d releases, %d verdicts", releases, verdicts.Load())
	}
	h.mu.Lock()
	budgets := append([]time.Duration(nil), h.budgets...)
	h.slowStop = false
	h.mu.Unlock()
	for _, b := range budgets {
		if b < 100*time.Millisecond {
			t.Fatalf("a stop was asked with %s of budget left: the budget must start at the stop", b)
		}
	}
	h.prove()
	if e := wd.door.wantEnd(t); e.Reason != interactive.EndExited {
		t.Fatalf("end %+v", e)
	}
	wd.wait()
	if _, releases := h.stopped(); releases != 1 || verdicts.Load() != 1 {
		t.Fatalf("after the proof: %d releases, %d verdicts", releases, verdicts.Load())
	}
}

// A launch that fails after its start reached the control service may have
// left a unit running: nothing is ended, logged or classified before the
// activator's proof that the unit is gone, however late (fix round 2, P2).
// Only the worker's shutdown gives up on the proof.
func TestInteractiveWorkerLaunchErrorWaitsForTheSettlement(t *testing.T) {
	launchFails := func(t *testing.T) (*ixWorld, provision.Record, chan struct{}) {
		t.Helper()
		wd := newIxWorld(t)
		later := make(chan struct{})
		wd.launch.err = errors.New("control: start: context deadline exceeded")
		wd.launch.settleLater = later
		rec, _ := wd.session()
		wd.door.wantStatus(t, interactive.StateStarting)
		waitFor(t, "the launch", func() bool { return len(wd.launch.calls()) == 1 })
		return wd, rec, later
	}
	t.Run("the proof comes later", func(t *testing.T) {
		logs := captureLog(t)
		wd, rec, later := launchFails(t)
		time.Sleep(200 * time.Millisecond)
		for drained := false; !drained; {
			select {
			case f := <-wd.door.frames:
				if f.kind != interactive.KindAlive {
					t.Fatalf("frame %q %s before the proof", f.kind, f.payload)
				}
			default:
				drained = true
			}
		}
		wd.w.mu.Lock()
		active := len(wd.w.active)
		wd.w.mu.Unlock()
		if got := wd.eventMsgs(); len(got) != 0 || active != 1 || strings.Contains(logs(), "start: control") {
			t.Fatalf("before the proof: events %q, %d active, log %q", got, active, logs())
		}
		close(later)
		if e := wd.door.wantEnd(t); e.Reason != interactive.EndInterrupted || e.Detail != runs.InterruptedStartFailed {
			t.Fatalf("end %+v, want a start failure", e)
		}
		wd.wait()
		if got := wd.eventMsgs(); len(got) != 1 || got[0] != "interactive session "+rec.Interactive.ID+" did not start: "+runs.InterruptedStartFailed {
			t.Fatalf("events %q", got)
		}
	})
	t.Run("the console hangs up during the start", func(t *testing.T) {
		wd := newIxWorld(t)
		later := make(chan struct{})
		wd.launch.block = true
		wd.launch.settleLater = later
		wd.door.script = func(ws *websocket.Conn) {
			go func() {
				waitFor(t, "the launch", func() bool { return len(wd.launch.calls()) == 1 })
				raw, _ := json.Marshal(interactive.End{Reason: interactive.EndHangup, Ended: time.Now().UTC()})
				_ = interactive.Send(ws, interactive.KindEnd, raw)
			}()
			wd.door.collect(ws)
		}
		wd.session()
		wd.door.wantStatus(t, interactive.StateStarting)
		waitFor(t, "the launch", func() bool { return len(wd.launch.calls()) == 1 })
		time.Sleep(200 * time.Millisecond)
		for drained := false; !drained; {
			select {
			case f := <-wd.door.frames:
				if f.kind != interactive.KindAlive {
					t.Fatalf("frame %q %s before the proof", f.kind, f.payload)
				}
			default:
				drained = true
			}
		}
		if got := wd.eventMsgs(); len(got) != 0 {
			t.Fatalf("before the proof: events %q", got)
		}
		close(later)
		if e := wd.door.wantEnd(t); e.Reason != interactive.EndHangup {
			t.Fatalf("end %+v, want hangup", e)
		}
		wd.wait()
	})
	t.Run("the worker shuts down first", func(t *testing.T) {
		wd, _, later := launchFails(t)
		defer close(later)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		wd.w.shutdown(ctx)
		if e := wd.door.wantEnd(t); e.Reason != interactive.EndInterrupted || e.Detail != activator.StopShutdown {
			t.Fatalf("end %+v, want interrupted by the shutdown", e)
		}
		wd.w.mu.Lock()
		active := len(wd.w.active)
		wd.w.mu.Unlock()
		if active != 0 {
			t.Fatalf("%d sessions still active after the shutdown", active)
		}
	})
}

// The worker's shutdown ends and joins every session, whatever its stage,
// and starts none after it (fix round 1, P2).
func TestInteractiveWorkerShutdownJoinsEverySession(t *testing.T) {
	shutdown := func(t *testing.T, wd *ixWorld) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		start := time.Now()
		wd.w.shutdown(ctx)
		if took := time.Since(start); took > 3*time.Second {
			t.Fatalf("shutdown took %s", took)
		}
		wd.w.mu.Lock()
		n := len(wd.w.active)
		wd.w.mu.Unlock()
		if n != 0 {
			t.Fatalf("%d sessions still active after the shutdown", n)
		}
	}
	t.Run("an Open pending", func(t *testing.T) {
		wd := newIxWorld(t)
		hold := make(chan struct{})
		defer close(hold)
		wd.door.hold = hold
		wd.session()
		waitFor(t, "the dial", func() bool { return len(wd.door.dials()) == 1 })
		shutdown(t, wd)
		if len(wd.launch.calls()) != 0 {
			t.Fatal("a session pending its Open launched")
		}
	})
	t.Run("starting", func(t *testing.T) {
		wd := newIxWorld(t)
		wd.launch.block = true
		wd.session()
		wd.door.wantStatus(t, interactive.StateStarting)
		waitFor(t, "the launch", func() bool { return len(wd.launch.calls()) == 1 })
		shutdown(t, wd)
		if e := wd.door.wantEnd(t); e.Reason != interactive.EndInterrupted || e.Detail != activator.StopShutdown {
			t.Fatalf("end %+v", e)
		}
	})
	t.Run("attached", func(t *testing.T) {
		wd := newIxWorld(t)
		wd.session()
		wd.door.wantStatus(t, interactive.StateStarting)
		wd.door.wantStatus(t, interactive.StateStarted)
		shutdown(t, wd)
		if e := wd.door.wantEnd(t); e.Reason != interactive.EndInterrupted || e.Detail != activator.StopShutdown {
			t.Fatalf("end %+v", e)
		}
		if stops, releases := wd.launch.handle.stopped(); len(stops) == 0 || releases != 1 {
			t.Fatalf("%d stops, %d releases", len(stops), releases)
		}
		// None starts after it, and nothing is read for it.
		wd.session()
		if gets, _, _ := wd.store.counts(); wd.dialed.Load() != 1 || gets != 0 {
			t.Fatalf("after the shutdown: %d dials, %d GETs; want no new dial and no read", wd.dialed.Load(), gets)
		}
	})
}

// A replacement while the reader waits on a full queue of keystrokes (the
// Open arrived, then the session was replaced before it served) does not
// strand the reader: the old session ends and the new one starts (fix round
// 1, P2).
func TestInteractiveWorkerReaderGivesUpWhenReplacedDuringOpen(t *testing.T) {
	wd := newIxWorld(t)
	wd.w.grace = 20 * time.Millisecond
	first := true
	wd.door.script = func(ws *websocket.Conn) {
		for range 3 * sessionInputQueue {
			if interactive.Send(ws, interactive.KindData, []byte("x")) != nil {
				return
			}
		}
		wd.door.collect(ws)
	}
	rec2 := ixRecord(ixID(t), time.Now().Add(time.Minute))
	wd.w.afterOpen = func(s *sessionRun) {
		if !first {
			return
		}
		first = false
		waitFor(t, "the reader's queue to fill", func() bool { return len(s.in) == cap(s.in) })
		wd.grant(rec2, nil, nil)
		wd.w.note(rec2)
		go wd.w.pass(context.Background())
		waitFor(t, "the replacement", func() bool { return s.ctx.Err() != nil })
	}
	wd.session()
	// The door's frames come from both connections on one channel. The old
	// session sends its End before the new one dials, but each connection
	// is read on its own goroutine, so the new session's Status can be
	// queued first (#897: frame 's' {"state":"starting"}, want an End).
	if e := wd.door.wantEndAfterStatus(t); e.Reason != interactive.EndReplaced {
		t.Fatalf("the old session's end %+v, want replaced", e)
	}
	waitFor(t, "the new session to start", func() bool { return len(wd.launch.calls()) == 1 })
	if calls := wd.launch.calls(); calls[0].RunID != rec2.Interactive.ID {
		t.Fatalf("launched %+v", calls[0])
	}
	wd.launch.handle.finish(instancectl.CmdStatus{State: instancectl.CmdDone, Code: "exited", Status: "0"})
	wd.launch.handle.term.(*ixTerm).outW.Close()
	wd.wait()
}

// PF-19: a session's reads carry the pass's lifetime judge.
func TestInteractiveWorkerSessionReadsCarryTheJudge(t *testing.T) {
	wd := newIxWorld(t)
	judge := provision.NewLifetimeJudge()
	wd.w.judge = judge
	got := make(chan *provision.LifetimeJudge, 1)
	wd.w.allowed = func(ctx context.Context, acct, app string) (bool, error) {
		got <- provision.JudgeFrom(ctx)
		return false, nil
	}
	rec := ixRecord(ixID(t), time.Now().Add(time.Minute))
	wd.grant(rec, nil, nil)
	ixRefusal(t, wd, rec, interactive.RefusedOff)
	if j := <-got; j != judge {
		t.Fatalf("the setting read's context carries judge %p, want the pass's %p", j, judge)
	}
}

// A command ended by a signal is reported as carlos run reports a run's:
// exit 128+n (run.go, runExit).
func TestInteractiveWorkerReportsASignalAs128PlusN(t *testing.T) {
	wd := newIxWorld(t)
	rec, _ := wd.session()
	wd.door.wantStatus(t, interactive.StateStarting)
	wd.door.wantStatus(t, interactive.StateStarted)
	wd.launch.handle.finish(instancectl.CmdStatus{State: instancectl.CmdDone, Code: "killed", Status: "9"})
	wd.launch.handle.term.(*ixTerm).outW.Close()
	if e := wd.door.wantEnd(t); e.Reason != interactive.EndExited || e.Exit != 137 {
		t.Fatalf("end %+v, want exited 137", e)
	}
	wd.wait()
	if msgs := wd.eventMsgs(); len(msgs) != 2 || !strings.HasPrefix(msgs[1], "interactive session "+rec.Interactive.ID+" ended with exit 137 after ") {
		t.Fatalf("events %q", msgs)
	}
}

// ixS3 is the requests the production deployment store made of a fake S3.
type ixS3 struct {
	mu   sync.Mutex
	reqs []string
}

func (c *ixS3) add(r *http.Request) {
	c.mu.Lock()
	defer c.mu.Unlock()
	kind := r.Method
	if r.URL.Query().Has("list-type") || r.URL.Query().Has("delimiter") {
		kind = "LIST"
	}
	c.reqs = append(c.reqs, kind+" "+r.URL.Path)
}

func (c *ixS3) take() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.reqs
	c.reqs = nil
	return out
}

// The request budget at the wire (plan Task 10, "Owning box"): the worker
// over the production deployment store (NewDeploymentS3Store) and a counting
// fake S3. One session: two GETs, the grant then config.json. An idle pass,
// the same record again, and a box that does not own the row: none. No
// writes and no LISTs.
func TestInteractiveWorkerRequestBudget(t *testing.T) {
	dir := release.NewDirStore(t.TempDir())
	count := &ixS3{}
	fake := s3fake.New(dir)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count.add(r)
		fake.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("CARLOS_S3_ENDPOINT", srv.URL)
	t.Setenv("AWS_ACCESS_KEY_ID", "fixture")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "fixture")
	t.Setenv("AWS_REGION", "us-east-1")
	t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
	s3, err := release.NewDeploymentS3Store(context.Background(), "carlos-fixture")
	if err != nil {
		t.Fatal(err)
	}

	wd := newIxWorld(t)
	if _, err := appconfig.SetInteractive(context.Background(), dir, ixAcct, "shop", true); err != nil {
		t.Fatal(err)
	}
	wd.store = &ixStore{Store: dir} // where the test writes the grant
	w := newInteractiveWorker(s3, ixRoutes(ixRoute(ixHost)), wd.launch, wd.pub, "box-a")
	wd.w = w
	count.take()

	w.pass(context.Background())
	if got := count.take(); len(got) != 0 {
		t.Fatalf("an idle pass: %q", got)
	}
	rec := ixRecord(ixID(t), time.Now().Add(time.Minute))
	wd.grant(rec, nil, nil)
	count.take()
	w.note(rec)
	w.pass(context.Background())
	wd.door.wantStatus(t, interactive.StateStarting)
	wd.door.wantStatus(t, interactive.StateStarted)
	wd.launch.handle.finish(instancectl.CmdStatus{State: instancectl.CmdDone, Code: "exited", Status: "0"})
	wd.launch.handle.term.(*ixTerm).outW.Close()
	wd.door.wantEnd(t)
	wd.wait()
	want := []string{"GET /carlos-fixture/" + interactive.GrantKey(ixAcct, "shop", rec.Interactive.ID), "GET /carlos-fixture/" + appconfig.Key(ixAcct, "shop")}
	if got := count.take(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("one session: %q, want %q", got, want)
	}
	w.note(rec)
	w.pass(context.Background())
	if got := count.take(); len(got) != 0 {
		t.Fatalf("a seen session: %q", got)
	}
	other := newInteractiveWorker(s3, noRoutes, wd.launch, wd.pub, "box-b")
	rec2 := ixRecord(ixID(t), time.Now().Add(time.Minute))
	wd.grant(rec2, nil, nil)
	count.take()
	other.note(rec2)
	other.pass(context.Background())
	if got := count.take(); len(got) != 0 {
		t.Fatalf("a box that does not own the row: %q", got)
	}
}

// A session whose generation a swap retires keeps running (#2090), and the
// worker tells the person on the other end: one Status frame naming the
// build the session keeps and the build now live, and one line in
// `carlos logs`. The session then ends as it would have.
// A session whose connection fails as the notice is sent still gets its
// line in `carlos logs` (#2090), once, between its own two.
func TestInteractiveWorkerLogsTheNoticeWhenItsFrameFails(t *testing.T) {
	wd := newIxWorld(t)
	var live atomic.Pointer[sessionRun]
	wd.w.afterOpen = func(s *sessionRun) { live.Store(s) }
	rec, _ := wd.session()
	wd.door.wantStatus(t, interactive.StateStarting)
	wd.door.wantStatus(t, interactive.StateStarted)
	calls := wd.launch.calls()
	if len(calls) != 1 || calls[0].OnSuperseded == nil {
		t.Fatalf("the launch carries no OnSuperseded: %d launches", len(calls))
	}
	s := live.Load()
	s.sendMu.Lock()
	s.ws.Close()
	s.sendMu.Unlock()
	calls[0].OnSuperseded("v1", "v2")
	wd.launch.handle.finish(instancectl.CmdStatus{State: instancectl.CmdDone, Code: "exited", Status: "0"})
	wd.launch.handle.term.(*ixTerm).outW.Close()
	wd.wait()
	want := "interactive session " + rec.Interactive.ID + " keeps running build v1. build v2 is now live"
	msgs := wd.eventMsgs()
	at := slices.Index(msgs, want)
	if at <= 0 || at == len(msgs)-1 || slices.Index(msgs[at+1:], want) >= 0 {
		t.Fatalf("events %q, want %q once between the session's own lines", msgs, want)
	}
}

func TestInteractiveWorkerTellsASessionANewerBuildIsLive(t *testing.T) {
	wd := newIxWorld(t)
	rec, _ := wd.session()
	wd.door.wantStatus(t, interactive.StateStarting)
	wd.door.wantStatus(t, interactive.StateStarted)
	calls := wd.launch.calls()
	if len(calls) != 1 || calls[0].OnSuperseded == nil {
		t.Fatalf("the launch carries no OnSuperseded: %d launches", len(calls))
	}
	calls[0].OnSuperseded("v1", "v2")
	f := wd.door.next(t)
	var st interactive.Status
	if f.kind != interactive.KindStatus || json.Unmarshal(f.payload, &st) != nil ||
		st.State != interactive.StateSuperseded || st.Build != "v1" || st.Live != "v2" {
		t.Fatalf("frame %q %s, want Status superseded v1 -> v2", f.kind, f.payload)
	}
	wd.launch.handle.finish(instancectl.CmdStatus{State: instancectl.CmdDone, Code: "exited", Status: "0"})
	wd.launch.handle.term.(*ixTerm).outW.Close()
	if e := wd.door.wantEnd(t); e.Reason != interactive.EndExited {
		t.Fatalf("end %+v", e)
	}
	wd.wait()
	msgs := wd.eventMsgs()
	want := "interactive session " + rec.Interactive.ID + " keeps running build v1. build v2 is now live"
	if len(msgs) != 3 || msgs[1] != want {
		t.Fatalf("events %q, want %q second", msgs, want)
	}
	// Told after its End, the session sends nothing more.
	calls[0].OnSuperseded("v1", "v3")
	select {
	case f := <-wd.door.frames:
		if f.kind != interactive.KindAlive {
			t.Fatalf("a frame after the End: %q %s", f.kind, f.payload)
		}
	case <-time.After(100 * time.Millisecond):
	}
	if n := len(wd.eventMsgs()); n != 3 {
		t.Fatalf("%d events after a notice past the End, want 3", n)
	}
}
