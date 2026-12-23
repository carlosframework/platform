package host

// The box's session worker (rootfs apps spec §5.10/C9, Plan 6 Task 12). The
// console admits a session by writing a marker on the instance's record and
// a signed grant under the app's subtree (Task 10). Reconcile hands this
// worker every in-scope record that carries a marker (InteractiveSeen, the
// same trigger as the runs worker: the change index and the reconcile pass
// the box already runs, nothing polled of its own). For a marker on a row
// this box owns, the worker reads and verifies the grant, dials the
// console's box door (Task 11), reads the session's Open, starts the tty
// unit through the activator (RunCmd with spec.TTY, Tasks 8 and 9) and
// relays frames between the door and the pty until the session ends.
//
// REQUESTS: one grant GET and one config.json GET (the app's setting) per
// session on the owning box, and nothing on any other box: it ignores the
// marker before reading anything. The worker reads no record of its own
// (the marker reached it on reconcile's judged read) and never writes the
// bucket: the console clears the marker and deletes the grant.
//
// REFUSALS start nothing and dial nothing: a row this box does not own; for
// an HA route, a host this box does not hold awake (PF-15: every region
// peer owns a born-HA row, and only the holder may take the session); a
// malformed id; a grant that is missing, forged, expired, or names another
// session, account, app or host. After the dial, a door refusal starts
// nothing; another incarnation, the setting off, an uncommitted import and
// the activator's refusals are an End refused over the connection.

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/websocket"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/runs"
)

const (
	// sessionReadMax bounds one read of the pty master, so one Data frame.
	sessionReadMax = 32 << 10
	// sessionDrain is how long a session whose command is done waits for
	// the master's EIO, which comes once its last output has been read,
	// before the unit is stopped and the master closed. A unit that never
	// took its terminal leaves the agent's copy of the slave open, so no
	// EIO comes before the stop.
	sessionDrain = 2 * time.Second
	// sessionInputQueue is how many Data and Resize frames wait for the
	// terminal while the unit starts; past it the reader waits too.
	sessionInputQueue = 64
)

// errSessionReplaced is the cause a newer session for the same host ends
// an older one with; errWorkerShutdown is the agent's shutdown's.
var (
	errSessionReplaced = errors.New("host: a newer session replaced this one")
	errWorkerShutdown  = errors.New("host: the agent is shutting down")
)

// interactiveWorker is the box's half of interactive sessions.
type interactiveWorker struct {
	store  release.Store
	routes func(host string) (*registry.Route, error)
	launch runLauncher
	pub    ed25519.PublicKey
	box    string
	// fleet is the box's fleet credential, the tunnel's name and token,
	// when both are set (fleetCredential): the box door wants it for an
	// instance placed on a fleet.
	fleet   func() (name, token string, ok bool)
	allowed func(ctx context.Context, acct, app string) (bool, error)
	dial    func(ctx context.Context, url, origin string, h http.Header) (*websocket.Conn, error)
	// events is where a session's lines reach `carlos logs`; nil on a box
	// with no log store.
	events activator.EventSink
	now    func() time.Time
	// idle, max and grace are interactive.IdleTimeout, MaxDuration and
	// HangupGrace; alive, lost and openWait are KeepaliveEvery,
	// KeepaliveLost and OpenWait; drain is sessionDrain. Tests shorten them.
	idle, max, grace      time.Duration
	alive, lost, openWait time.Duration
	drain                 time.Duration
	// stopBound is one Stop's budget, from the moment it is asked for
	// (runStopBound); a Stop that ends without the proof is asked again
	// each bound until the proof comes.
	stopBound time.Duration
	// holds is svc.HoldsAwake, consulted only for an HA route (PF-15).
	holds func(host string) bool
	// judge is the box's lifetime judge (newBoxJudge): every pass runs
	// under provision.WithLifetimes of it. The worker reads no record
	// itself; the records it acts on come from reconcile's judged read.
	// Nil on a claims-on box.
	judge *provision.LifetimeJudge
	// startFailed is activator.TTYStartFailed: a unit that ended without
	// ever taking its terminal. A test replaces it.
	startFailed func(activator.Terminal, instancectl.CmdStatus) bool
	// start runs a session on its own goroutine.
	start func(func())
	// afterOpen, when set, is called with the session once its Open has
	// arrived and its reader runs, before it serves. A test seam.
	afterOpen func(s *sessionRun)

	// life ends at shutdown (cancelled by shut): every session's context
	// ends with it. sessions joins them.
	life     context.Context
	shut     context.CancelFunc
	sessions sync.WaitGroup

	// passMu is held by pass from before it takes the notes until every
	// one is considered (#1682 M2). The pass set's and the instances
	// floor's passes run on different goroutines; reconciles are serialized
	// and all write the one noted map, so taking the notes and considering
	// them under one lock considers sessions in note order: two passes can
	// no longer take and consider notes out of that order (an older session
	// considered after a newer one would replace and cancel it). That is
	// processing order, not record freshness: a reconcile reading an older
	// snapshot can still note an older session later. And isSeen then
	// markSeen is check-then-act, so two considers of one session at once
	// could start it twice.
	passMu sync.Mutex

	mu     sync.Mutex
	noted  map[string]provision.Record // host -> the record reconcile read
	seen   map[string]time.Time        // session id -> when it may be forgotten
	logged map[string]bool             // ids whose grant read failed, logged once
	active map[string]*sessionRun      // host -> the session this worker runs
	closed bool                        // shutdown has begun: no new session
}

func newInteractiveWorker(store release.Store, routes func(string) (*registry.Route, error), launch runLauncher, pub ed25519.PublicKey, box string) *interactiveWorker {
	life, shut := context.WithCancel(context.Background())
	return &interactiveWorker{store: store, routes: routes, launch: launch, pub: pub, box: box, life: life, shut: shut,
		fleet: func() (string, string, bool) { return "", "", false },
		allowed: func(ctx context.Context, acct, app string) (bool, error) {
			// The default bundle's setting (carried from Task 4).
			return appconfig.GetInteractive(ctx, store, acct, app)
		},
		dial: interactive.Dial,
		now:  time.Now,
		idle: interactive.IdleTimeout, max: interactive.MaxDuration, grace: interactive.HangupGrace,
		alive: interactive.KeepaliveEvery, lost: interactive.KeepaliveLost, openWait: interactive.OpenWait,
		drain: sessionDrain, stopBound: runStopBound, startFailed: activator.TTYStartFailed,
		start: func(f func()) { go f() },
		noted: map[string]provision.Record{}, seen: map[string]time.Time{}, logged: map[string]bool{},
		active: map[string]*sessionRun{}}
}

// fleetCredential is the box's fleet credential from its environment:
// CARLOS_TUNNEL_NAME and CARLOS_TUNNEL_TOKEN, both set.
func fleetCredential(getenv func(string) string) func() (string, string, bool) {
	return func() (string, string, bool) {
		name, token := strings.TrimSpace(getenv("CARLOS_TUNNEL_NAME")), strings.TrimSpace(getenv("CARLOS_TUNNEL_TOKEN"))
		return name, token, name != "" && token != ""
	}
}

// armedInteractive is the worker the agent armed; nil until then.
var armedInteractive atomic.Pointer[interactiveWorker]

// note is ReconcileConfig.InteractiveSeen: remember, never act, never block.
func (w *interactiveWorker) note(rec provision.Record) {
	w.mu.Lock()
	w.noted[rec.Host] = rec
	w.mu.Unlock()
}

// pass acts on every record noted since the last pass.
func (w *interactiveWorker) pass(ctx context.Context) {
	w.passMu.Lock()
	defer w.passMu.Unlock()
	ctx = provision.WithLifetimes(ctx, w.judge)
	now := w.now()
	w.mu.Lock()
	noted := w.noted
	w.noted = map[string]provision.Record{}
	for id, until := range w.seen {
		if now.After(until) {
			delete(w.seen, id)
			delete(w.logged, id)
		}
	}
	w.mu.Unlock()
	for _, rec := range noted {
		w.consider(ctx, rec)
	}
}

// shutdown ends every session this worker runs, whatever its stage (a dial
// or an Open pending, a start, an attached session), and waits for each to
// finish, within ctx. No session starts after it. An attached session is
// hung up and stopped at once; its End says the box's agent stopped.
func (w *interactiveWorker) shutdown(ctx context.Context) {
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
	w.shut()
	done := make(chan struct{})
	go func() {
		w.sessions.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		log.Printf("agent: interactive: shutdown: sessions still ending: %v", ctx.Err())
	}
}

// seenFor is how long an id stays seen after its pickup: past it, a grant
// would be refused as expired anyway (VerifyGrant allows MaxGrantSkew).
const seenFor = 2 * interactive.MaxGrantSkew

func (w *interactiveWorker) isSeen(id string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, ok := w.seen[id]
	return ok
}

// markSeen records id as handled: it is never read or dialed again while
// remembered.
func (w *interactiveWorker) markSeen(id string, pickupBy time.Time) {
	w.mu.Lock()
	w.seen[id] = pickupBy.Add(seenFor)
	w.mu.Unlock()
}

// firstLog reports whether this is the first failure logged for id.
func (w *interactiveWorker) firstLog(id string) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.logged[id] {
		return false
	}
	w.logged[id] = true
	return true
}

// owned is the row this box runs the record's instance from, by the runs
// worker's rule: provisioned for the record's account and app, and one the
// activator manages.
func (w *interactiveWorker) owned(rec provision.Record) (registry.Route, bool) {
	rt, err := w.routes(rec.Host)
	if err != nil || rt == nil || !rt.Provisioned || rt.Account != rec.Account || rt.App != rec.App || !activator.ActivatorManaged(*rt) {
		return registry.Route{}, false
	}
	return *rt, true
}

// consider decides one record's session, in order: owned (and for an HA
// route, held awake), not seen, a well-formed id, a grant that verifies and
// names this record's session before its pickup. Then the session runs on
// its own goroutine.
func (w *interactiveWorker) consider(ctx context.Context, rec provision.Record) {
	m := rec.Interactive
	if m == nil {
		return
	}
	w.mu.Lock()
	closed := w.closed
	w.mu.Unlock()
	if closed {
		// Shutting down: nothing is read and nothing starts.
		return
	}
	rt, ok := w.owned(rec)
	if !ok {
		return
	}
	if rt.HA && (w.holds == nil || !w.holds(rec.Host)) {
		// A region peer that does not hold the host: not this box's
		// session. No request, no dial, no log line.
		return
	}
	id := m.ID
	if w.isSeen(id) {
		return
	}
	if !interactive.ValidID(id) {
		// Never a store key (carried from Task 3).
		w.markSeen(id, m.PickupBy)
		log.Printf("agent: interactive: %s: the record names a malformed session id %q; ignored", rec.Host, id)
		return
	}
	if !w.now().Before(m.PickupBy) {
		return
	}
	rctx, cancel := context.WithTimeout(ctx, runReadBound)
	wire, _, err := w.store.Get(rctx, interactive.GrantKey(rec.Account, rec.App, id))
	cancel()
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			w.markSeen(id, m.PickupBy)
			log.Printf("agent: interactive: %s %s: no grant; ignored", rec.Host, id)
		} else if w.firstLog(id) {
			// A read that failed is tried again on a later pass.
			log.Printf("agent: interactive: %s %s: read the grant: %v", rec.Host, id, err)
		}
		return
	}
	g, err := interactive.VerifyGrant(w.pub, wire, w.now())
	if err != nil {
		w.markSeen(id, m.PickupBy)
		log.Printf("agent: interactive: %s %s: the grant did not verify (%v); ignored", rec.Host, id, err)
		return
	}
	if g.ID != id || g.Account != rec.Account || g.App != rec.App || g.Host != rec.Host || !w.now().Before(g.PickupBy) {
		w.markSeen(id, m.PickupBy)
		log.Printf("agent: interactive: %s %s: the grant names %s/%s/%s %s, not this record's session; ignored", rec.Host, id, g.Account, g.App, g.Host, g.ID)
		return
	}
	w.markSeen(id, g.PickupBy)
	s := &sessionRun{w: w, rec: rec, rt: rt, g: g, done: make(chan struct{}),
		activity: make(chan struct{}, 1), in: make(chan sessionInput, sessionInputQueue),
		readDone: make(chan struct{}), over: make(chan struct{}), settled: make(chan struct{})}
	// The session's context keeps the pass's values, the lifetime judge
	// among them (PF-19), and none of its deadline: it ends when a newer
	// session replaces it or the worker shuts down.
	s.ctx, s.cancel = context.WithCancelCause(context.WithoutCancel(ctx))
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		s.cancel(errWorkerShutdown)
		return
	}
	old := w.active[rec.Host]
	w.active[rec.Host] = s
	w.sessions.Add(1)
	w.mu.Unlock()
	s.unwatch = context.AfterFunc(w.life, func() { s.cancel(errWorkerShutdown) })
	w.start(func() {
		defer w.sessions.Done()
		s.run(old)
	})
}

// forget drops s from the active set, unless a newer session took its host.
func (w *interactiveWorker) forget(s *sessionRun) {
	w.mu.Lock()
	if w.active[s.rec.Host] == s {
		delete(w.active, s.rec.Host)
	}
	w.mu.Unlock()
}

// event publishes one of a session's lines against the record's instance.
func (w *interactiveWorker) event(rec provision.Record, line string) {
	if w.events == nil {
		return
	}
	w.events.Event(rec.Account, rec.App, rec.Host, runEventLevel, line)
}

// sessionInput is one frame for the terminal: data, or a resize.
type sessionInput struct {
	data       []byte
	resize     bool
	cols, rows uint16
}

// sessionRun is one session on this box, from the dial to its End.
type sessionRun struct {
	w   *interactiveWorker
	rec provision.Record
	rt  registry.Route
	g   interactive.Grant
	// ctx is cancelled, with errSessionReplaced, by a newer session for
	// the host, or with errWorkerShutdown by the worker's shutdown
	// (unwatch stops that).
	ctx     context.Context
	cancel  context.CancelCauseFunc
	unwatch func() bool
	done    chan struct{}
	// settled closes when the activator has proven the unit gone
	// (CmdSpec.AfterSettled), however late after a Stop.
	settled     chan struct{}
	settledOnce sync.Once

	ws     *websocket.Conn
	sendMu sync.Mutex
	// ended is set, under sendMu, as the End is sent: nothing is sent
	// after it (a notice from the activator may come late, #2090).
	ended bool
	// notice places the "keeps its build" notice between the Started
	// frame and the End (#2090).
	notice supersedeGate

	// The reader's outputs. activity is a keystroke (idle reset); in is
	// the terminal's input; readDone closes when the reader stops, with
	// peerEnd set first if the console sent an End. over closes on every
	// exit of run once the reader runs, so a reader waiting on in gives up.
	activity chan struct{}
	in       chan sessionInput
	readDone chan struct{}
	peerEnd  *interactive.End
	over     chan struct{}
}

// run is the session's life. old, the session this worker still ran for
// the host, is ended first, as replaced.
func (s *sessionRun) run(old *sessionRun) {
	w := s.w
	defer close(s.done)
	defer w.forget(s)
	defer s.cancel(nil)
	defer s.unwatch()
	if old != nil {
		old.cancel(errSessionReplaced)
		<-old.done
	}
	if s.ctx.Err() != nil {
		return
	}
	ws, err := s.dial()
	if err != nil {
		log.Printf("agent: interactive: %s %s: the console did not take the session: %v", s.rec.Host, s.g.ID, err)
		return
	}
	s.ws = ws
	open, err := s.receiveOpen()
	if err != nil {
		ws.Close()
		log.Printf("agent: interactive: %s %s: no session to open: %v", s.rec.Host, s.g.ID, err)
		return
	}
	go s.read()
	if w.afterOpen != nil {
		w.afterOpen(s)
	}
	end, started := s.peerGone(), false
	if s.ctx.Err() == nil {
		// Not replaced, nor shut down, while it waited for the Open.
		end, started = s.serve(open)
	}
	// From here nothing takes the reader's frames: one waiting on a full
	// queue gives up, on every path.
	close(s.over)
	end.Box = w.box
	if end.Ended.IsZero() {
		end.Ended = w.now().UTC()
	}
	s.notice.end()
	_ = s.sendJSON(interactive.KindEnd, end)
	// The End is the last frame: the connection closes, and with it the
	// reader.
	ws.Close()
	<-s.readDone
	w.event(s.rec, sessionEndedLine(s.g.ID, end))
	log.Printf("agent: interactive: %s: session %s ended: %s (started %v)", s.rec.Host, s.g.ID, end.Reason, started)
}

// dial opens the box door the grant names, with the session's token, the
// box's label and, on a fleet box, the fleet credential.
func (s *sessionRun) dial() (*websocket.Conn, error) {
	w := s.w
	u, err := url.Parse(s.g.Attach)
	if err != nil {
		return nil, err
	}
	wsURL, err := interactive.WebSocketURL(s.g.Attach)
	if err != nil {
		return nil, err
	}
	h := http.Header{}
	h.Set(interactive.HeaderToken, s.g.Token)
	h.Set("X-Carlos-Box", w.box)
	if name, token, ok := w.fleet(); ok {
		h.Set("Authorization", "Bearer "+token)
		h.Set("Carlos-Tunnel-Name", name)
	}
	ctx, cancel := context.WithTimeout(s.ctx, w.openWait)
	defer cancel()
	return w.dial(ctx, wsURL, u.Scheme+"://"+u.Host, h)
}

// receiveOpen reads the console's first frame within OpenWait: the
// session's Open, normalized and checked.
func (s *sessionRun) receiveOpen() (interactive.Open, error) {
	_ = s.ws.SetReadDeadline(time.Now().Add(s.w.openWait))
	// A replacement or the shutdown ends the wait at once.
	stop := context.AfterFunc(s.ctx, func() { _ = s.ws.SetReadDeadline(time.Unix(1, 0)) })
	defer stop()
	kind, payload, err := interactive.Receive(s.ws)
	if err != nil {
		return interactive.Open{}, err
	}
	if kind != interactive.KindOpen {
		return interactive.Open{}, fmt.Errorf("first frame %q, not an open", kind)
	}
	var o interactive.Open
	if err := json.Unmarshal(payload, &o); err != nil {
		return interactive.Open{}, err
	}
	o = o.Normalized()
	if err := o.Check(); err != nil {
		return interactive.Open{}, err
	}
	return o, nil
}

// read is the connection's only reader (carried from Task 2) for the rest
// of the session: Data and Resize go to in, a keystroke to activity, a
// keepalive only refreshes the deadline, and an End from the console is
// kept in peerEnd. Any error ends the connection.
func (s *sessionRun) read() {
	defer close(s.readDone)
	for {
		_ = s.ws.SetReadDeadline(time.Now().Add(s.w.lost))
		kind, payload, err := interactive.Receive(s.ws)
		if err != nil {
			s.ws.Close()
			return
		}
		var in sessionInput
		switch kind {
		case interactive.KindData:
			select {
			case s.activity <- struct{}{}:
			default:
			}
			in = sessionInput{data: payload}
		case interactive.KindResize:
			cols, rows, ok := interactive.ParseResize(payload)
			if !ok {
				continue
			}
			in = sessionInput{resize: true, cols: cols, rows: rows}
		case interactive.KindEnd:
			var e interactive.End
			if json.Unmarshal(payload, &e) != nil || e.Reason == "" {
				e = interactive.End{Reason: interactive.EndHangup}
			}
			s.peerEnd = &e
			return
		default:
			continue
		}
		select {
		case s.in <- in:
		case <-s.over:
			return
		}
	}
}

// errSessionEnded is send's refusal of a frame after the End.
var errSessionEnded = errors.New("host: the session's End was sent")

// send writes one frame, one writer at a time, bounded by KeepaliveLost. A
// failed write ends the connection, so the reader stops too. The End is
// the last frame: anything after it is refused with errSessionEnded.
func (s *sessionRun) send(kind byte, payload []byte) error {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	if s.ended {
		return errSessionEnded
	}
	if kind == interactive.KindEnd {
		s.ended = true
	}
	_ = s.ws.SetWriteDeadline(time.Now().Add(s.w.lost))
	err := interactive.Send(s.ws, kind, payload)
	if err != nil {
		s.ws.Close()
	}
	return err
}

func (s *sessionRun) sendJSON(kind byte, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return s.send(kind, b)
}

// keepalive sends KindAlive every KeepaliveEvery until stop closes.
func (s *sessionRun) keepalive(stop <-chan struct{}, done chan<- struct{}) {
	defer close(done)
	t := time.NewTicker(s.w.alive)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
			if s.send(interactive.KindAlive, nil) != nil {
				return
			}
		}
	}
}

// peerGone is the End for a session whose console side went: the
// console's own End if it sent one, else lost. A newer session's
// replacement comes first.
func (s *sessionRun) peerGone() interactive.End {
	switch cause := context.Cause(s.ctx); {
	case errors.Is(cause, errSessionReplaced):
		return interactive.End{Reason: interactive.EndReplaced}
	case errors.Is(cause, errWorkerShutdown):
		return interactive.End{Reason: interactive.EndInterrupted, Detail: activator.StopShutdown}
	}
	select {
	case <-s.readDone:
		if e := s.peerEnd; e != nil {
			return interactive.End{Reason: e.Reason}
		}
	default:
	}
	return interactive.End{Reason: interactive.EndLost}
}

func refusedEnd(code, detail string) interactive.End {
	return interactive.End{Reason: interactive.EndRefused, Refused: code, Detail: detail}
}

// launchEnd maps RunCmd's refusals to the session's End: claim, flat, wake
// (with its member-safe reason), busy; a stop that beat the start is an
// interruption with its reason; anything else is the box failing to start
// the command.
func launchEnd(err error) interactive.End {
	var we *activator.CmdWakeError
	var se *activator.CmdStoppedError
	switch {
	case errors.Is(err, activator.ErrCmdClaim):
		return refusedEnd(runs.RefusedClaim, "")
	case errors.Is(err, activator.ErrCmdNotNested), errors.Is(err, activator.ErrCmdNotInstance):
		return refusedEnd(runs.RefusedFlat, "")
	case errors.As(err, &we):
		return refusedEnd(runs.RefusedWake, we.Reason)
	case errors.Is(err, activator.ErrTTYBusy):
		return refusedEnd(interactive.RefusedBusy, "")
	case errors.As(err, &se):
		return interactive.End{Reason: interactive.EndInterrupted, Detail: se.Reason}
	}
	return interactive.End{Reason: interactive.EndInterrupted, Detail: runs.InterruptedStartFailed}
}

// serve is the session after its Open: the refusals, the start, the bridge
// and the ending. It returns the End to send and whether the command
// started. Every frame it sends is sent before it returns, so the End
// follows the last output.
func (s *sessionRun) serve(open interactive.Open) (interactive.End, bool) {
	w := s.w
	stopAlive, aliveDone := make(chan struct{}), make(chan struct{})
	go s.keepalive(stopAlive, aliveDone)
	defer func() {
		close(stopAlive)
		<-aliveDone
	}()

	if s.g.Incarnation != recordIncarnation(s.rec) {
		return refusedEnd(runs.RefusedIncarnation, ""), false
	}
	actx, cancel := context.WithTimeout(s.ctx, runReadBound)
	on, err := w.allowed(actx, s.rec.Account, s.rec.App)
	cancel()
	if err != nil {
		if s.ctx.Err() != nil {
			return s.peerGone(), false
		}
		log.Printf("agent: interactive: %s %s: read the setting: %v", s.rec.Host, s.g.ID, err)
		return interactive.End{Reason: interactive.EndInterrupted, Detail: runs.InterruptedStartFailed}, false
	}
	if !on {
		return refusedEnd(interactive.RefusedOff, ""), false
	}
	if s.rec.ImportUncommitted() {
		return refusedEnd(runs.RefusedImport, ""), false
	}
	if s.sendJSON(interactive.KindStatus, interactive.Status{State: interactive.StateStarting}) != nil {
		return s.peerGone(), false
	}

	// The start ends early if the console hangs up, the connection goes or
	// a newer session replaces this one.
	lctx, lcancel := context.WithCancel(s.ctx)
	launched := make(chan struct{})
	go func() {
		select {
		case <-s.readDone:
			lcancel()
		case <-launched:
		}
	}()
	// The launch is bound to the lifetime the grant authorized (fix round
	// 1, P1): the row is read again (the agent's own registry), and the
	// activator refuses an awake entry of any other lifetime.
	rt, ok := w.owned(s.rec)
	if !ok || rt.Incarnation != s.rec.Incarnation {
		close(launched)
		lcancel()
		log.Printf("agent: interactive: %s %s: the row is not the authorized lifetime %d any more", s.rec.Host, s.g.ID, s.rec.Incarnation)
		return interactive.End{Reason: interactive.EndInterrupted, Detail: runs.InterruptedStartFailed}, false
	}
	spec := activator.CmdSpec{RunID: s.g.ID, Process: open.Process, Args: open.Argv,
		TTY:          &activator.TTYSpec{Term: open.Term, Cols: uint16(open.Cols), Rows: uint16(open.Rows)},
		Incarnation:  s.rec.Incarnation,
		AfterSettled: func() { s.settledOnce.Do(func() { close(s.settled) }) },
		OnSuperseded: s.superseded}
	handle, err := w.launch.RunCmd(lctx, rt, spec)
	close(launched)
	ended := lctx.Err() != nil
	lcancel()
	if err != nil {
		// RunCmd can fail after its start reached the control service, so
		// a unit may be running: the End and its verdict wait for the
		// proof that it is gone (AfterSettled, which RunCmd calls before it
		// returns when nothing started). Only the worker's shutdown gives
		// up on it; the activator's own shutdown settles the unit (fix
		// round 2, P2).
		if !s.awaitSettled() {
			log.Printf("agent: interactive: %s %s: start: %v; the unit was not proven gone before the agent stopped", s.rec.Host, s.g.ID, err)
			return interactive.End{Reason: interactive.EndInterrupted, Detail: activator.StopShutdown}, false
		}
		if ended {
			return s.peerGone(), false
		}
		if e := launchEnd(err); e.Detail == runs.InterruptedStartFailed {
			log.Printf("agent: interactive: %s %s: start: %v", s.rec.Host, s.g.ID, err)
		}
		return launchEnd(err), false
	}
	started := w.now().UTC()
	log.Printf("agent: interactive: %s: session %s started (%s)", s.rec.Host, s.g.ID, handle.Invocation())
	w.event(s.rec, sessionStartedLine(s.g.ID, s.g.By))
	_ = s.sendJSON(interactive.KindStatus, interactive.Status{State: interactive.StateStarted})
	s.notice.start(s.tellSuperseded)
	end := s.bridge(handle)
	end.Started = started
	return end, true
}

// superseded is the session's CmdSpec.OnSuperseded (#2090): a deploy or
// restart switched the instance to build live while the session keeps
// running build kept. The person is told once, after the Started frame
// and before the End (supersedeGate), by a Status frame their CLI prints,
// and `carlos logs` gets a line between the session's own two.
func (s *sessionRun) superseded(kept, live string) {
	s.notice.notify(kept, live, s.tellSuperseded)
}

// tellSuperseded logs the notice and sends it. The gate calls it. The log
// line does not depend on the frame: a connection that fails as the
// notice is sent still leaves the line in `carlos logs`.
func (s *sessionRun) tellSuperseded(kept, live string) {
	s.w.event(s.rec, sessionSupersededLine(s.g.ID, kept, live))
	_ = s.sendJSON(interactive.KindStatus, interactive.Status{State: interactive.StateSuperseded, Build: kept, Live: live})
}

// awaitSettled waits for the activator's proof that the session's unit is
// gone (s.settled). It answers false, the proof still pending, only when
// the worker shuts down first.
func (s *sessionRun) awaitSettled() bool {
	select {
	case <-s.settled:
		return true
	case <-s.w.life.Done():
		select {
		case <-s.settled:
			return true
		default:
			return false
		}
	}
}

// bridge relays between the connection and the session's terminal until
// the session ends, then stops the unit and releases it.
func (s *sessionRun) bridge(handle activator.CmdHandle) interactive.End {
	w := s.w
	term := handle.Terminal()
	// The pump: master to Data frames. It ends at the master's EIO, or
	// once the master is closed.
	pumpDone := make(chan struct{})
	go func() {
		defer close(pumpDone)
		if term == nil {
			return
		}
		buf := make([]byte, sessionReadMax)
		failed := false
		for {
			n, err := term.Read(buf)
			if n > 0 && !failed && s.send(interactive.KindData, buf[:n]) != nil {
				// The connection is gone; keep draining so the tenant's
				// command is not blocked on a full pty.
				failed = true
			}
			if err != nil {
				return
			}
		}
	}()
	// The feed: Data and Resize frames to the terminal.
	stopFeed, feedDone := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(feedDone)
		for {
			select {
			case <-stopFeed:
				return
			case in := <-s.in:
				if term == nil {
					continue
				}
				if in.resize {
					_ = term.Resize(in.cols, in.rows)
				} else if _, err := term.Write(in.data); err != nil {
					return
				}
			}
		}
	}()

	type polled struct {
		st instancectl.CmdStatus
		at time.Time
	}
	pctx, stopPolling := context.WithCancel(context.Background())
	defer stopPolling()
	statuses := make(chan polled, 1)
	go func() {
		for {
			st, err := handle.Poll(pctx)
			if pctx.Err() != nil {
				return
			}
			if err != nil {
				select {
				case <-pctx.Done():
					return
				case <-time.After(runPollRetry):
				}
				continue
			}
			if st.State != instancectl.CmdRunning {
				statuses <- polled{st, w.now()}
				return
			}
		}
	}()

	// proven: the activator has proven the unit gone: a Stop answered nil,
	// or the settle that proved it called AfterSettled (s.settled).
	proven := false
	// stopOnce asks for one stop, with its own budget from now (fix round
	// 1, P2): a session may run for hours before it stops.
	stopOnce := func() {
		sctx, cancel := context.WithTimeout(context.Background(), w.stopBound)
		defer cancel()
		if err := handle.Stop(sctx); err != nil {
			log.Printf("agent: interactive: %s %s: stop, not proven yet: %v", s.rec.Host, s.g.ID, err)
			return
		}
		proven = true
	}
	stopAsked := false
	stop := func() {
		if !stopAsked {
			stopAsked = true
			stopOnce()
		}
	}
	// settle waits for the proof: a Stop that ended without it keeps the
	// session's settlement pending, as a run's is, and the stop is asked
	// again each bound. Only the worker's shutdown gives up on it, false.
	settle := func() bool {
		stop()
		for !proven {
			retry := time.NewTimer(w.stopBound)
			select {
			case <-s.settled:
				proven = true
			case <-w.life.Done():
				retry.Stop()
				return false
			case <-retry.C:
				stopOnce()
			}
			retry.Stop()
		}
		return true
	}
	// finish stops the unit and waits for the proof, then closes the master
	// and joins the pump and the feed, so no frame follows the End. The
	// handoff listener is the settle's to close (Task 8), never the
	// worker's: Hangup closes the master alone.
	finish := func() bool {
		ok := settle()
		if term != nil {
			_ = term.Hangup()
		}
		close(stopFeed)
		<-pumpDone
		<-feedDone
		return ok
	}
	// Release, after the proof (or the shutdown) and the End's verdict.
	defer handle.Release()
	// unsettled is the End of a session whose unit was not proven gone
	// before the agent shut down: the activator's own shutdown settles it.
	unsettled := interactive.End{Reason: interactive.EndInterrupted, Detail: activator.StopShutdown}

	idle := time.NewTimer(w.idle)
	defer idle.Stop()
	limit := time.NewTimer(w.max)
	defer limit.Stop()
	interrupts := time.NewTicker(runInterruptEvery)
	defer interrupts.Stop()

	var hangup *interactive.End
	var done *polled
wait:
	for {
		select {
		case <-s.activity:
			if !idle.Stop() {
				select {
				case <-idle.C:
				default:
				}
			}
			idle.Reset(w.idle)
		case p := <-statuses:
			done = &p
			break wait
		case <-idle.C:
			hangup = &interactive.End{Reason: interactive.EndIdle}
			break wait
		case <-limit.C:
			hangup = &interactive.End{Reason: interactive.EndLimit}
			break wait
		case <-s.readDone:
			e := s.peerGone()
			hangup = &e
			break wait
		case <-s.ctx.Done():
			e := s.peerGone()
			hangup = &e
			break wait
		case <-interrupts.C:
			// An interruption: the activator is stopping the unit. Its done
			// status, if it comes within the grace, still decides.
			if reason, _ := handle.Interrupted(); reason != "" {
				grace := time.NewTimer(runInterruptGrace)
				select {
				case p := <-statuses:
					done = &p
				case <-grace.C:
				}
				grace.Stop()
				break wait
			}
		}
	}

	if hangup != nil {
		// Hang up: SIGHUP to the tenant's session. A unit not done within
		// the grace is stopped.
		if term != nil {
			_ = term.Hangup()
		}
		grace := time.NewTimer(w.grace)
		select {
		case <-statuses:
		case <-grace.C:
			stop()
		case <-w.life.Done():
			// Shutting down: no grace.
		}
		grace.Stop()
		if !finish() {
			return unsettled
		}
		return *hangup
	}

	if done != nil {
		// The command is done: its output drains to the master's EIO, then
		// the unit is stopped.
		drain := time.NewTimer(w.drain)
		select {
		case <-pumpDone:
		case <-drain.C:
		}
		drain.Stop()
	}
	if !finish() {
		return unsettled
	}
	// The settle is proven and has joined the handoff, so whether the unit
	// ever took its terminal is final.
	reason, askedAt := handle.Interrupted()
	if reason != "" && done != nil && done.st.State == instancectl.CmdDone && askedAt.After(done.at) {
		// Asked for after the command had finished: the exit stands.
		reason = ""
	}
	switch {
	case reason != "":
		return interactive.End{Reason: interactive.EndInterrupted, Detail: reason}
	case done == nil:
		return interactive.End{Reason: interactive.EndInterrupted, Detail: runs.InterruptedGone}
	case w.startFailed(term, done.st):
		return interactive.End{Reason: interactive.EndInterrupted, Detail: runs.InterruptedStartFailed}
	case done.st.State == instancectl.CmdGone:
		return interactive.End{Reason: interactive.EndInterrupted, Detail: runs.InterruptedGone}
	}
	exit, signal := exitOf(done.st)
	if signal != "" {
		// A command ended by a signal exits 128+n, as carlos run reports a
		// run's (run.go, runExit).
		var n int
		fmt.Sscanf(signal, "%d", &n)
		exit = 128 + n
	}
	return interactive.End{Reason: interactive.EndExited, Exit: exit}
}

// The session's lines in `carlos logs` (RFS-6-C48 to C57), info like a
// run's: who opened it, then how it ended. What was typed and printed is
// never written.

// sessionStartedLine is RFS-6-C48.
func sessionStartedLine(id, by string) string {
	return fmt.Sprintf("interactive session %s opened by %s", id, by)
}

// sessionSupersededLine is the line for a session that keeps its build
// after a deploy or restart switched its instance to another (#2090).
func sessionSupersededLine(id, kept, live string) string {
	if kept == live {
		// A restart or a config change: new processes, the same build.
		return fmt.Sprintf("interactive session %s keeps running as it started. the instance restarted", id)
	}
	return fmt.Sprintf("interactive session %s keeps running build %s. build %s is now live", id, kept, live)
}

// sessionEndedLine is how the session ended: RFS-6-C49 for an exit, C50
// with C51 to C54, C69 or the interruption's reason for an ending after the
// start, and C55 with C56, C57 or the run refusal's words for a session
// that did not start. An unknown reason renders as itself, as the CLI's
// does.
func sessionEndedLine(id string, e interactive.End) string {
	took := e.Ended.Sub(e.Started).Round(time.Second)
	switch {
	case e.Reason == interactive.EndRefused:
		return fmt.Sprintf("interactive session %s did not start: %s", id, sessionRefusedWords(e))
	case e.Reason == interactive.EndInterrupted && e.Started.IsZero():
		return fmt.Sprintf("interactive session %s did not start: %s", id, e.Detail)
	case e.Reason == interactive.EndExited:
		return fmt.Sprintf("interactive session %s ended with exit %d after %s", id, e.Exit, took)
	}
	if e.Started.IsZero() {
		took = 0
	}
	return fmt.Sprintf("interactive session %s ended after %s: %s", id, took, sessionEndWords(e))
}

// sessionEndWords is why a started session ended (RFS-6-C51 to C54, and
// RFS-6-C69 for a session a newer one replaced).
func sessionEndWords(e interactive.End) string {
	switch e.Reason {
	case interactive.EndReplaced:
		return "a newer session on the same instance replaced it"
	case interactive.EndIdle:
		return "30 minutes passed without a keystroke"
	case interactive.EndLimit:
		return "it reached its 6 hour limit"
	case interactive.EndHangup:
		return "the person's connection closed"
	case interactive.EndLost:
		return "the box lost its connection to the console"
	case interactive.EndInterrupted:
		return e.Detail
	}
	return e.Reason
}

// sessionRefusedWords is why the box did not start the session (RFS-6-C56,
// C57, and the run refusals' words).
func sessionRefusedWords(e interactive.End) string {
	switch e.Refused {
	case interactive.RefusedOff:
		return "interactive sessions are off for this app"
	case interactive.RefusedBusy:
		return "the box was still closing the last session"
	}
	return runRefusedWords(runs.Result{Refused: e.Refused, Detail: e.Detail})
}

// armInteractivePass arms the session worker on a box with an activator, a
// registry, a store and a parseable CARLOS_RELEASE_PUBKEY, beside the runs
// worker; otherwise it says why, once. events must be a genuinely nil
// interface when there is no log store, never a nil *applog.Sink. judge is
// the box's (newBoxJudge); nil on a claims-on box.
func armInteractivePass(svc *activator.Service, reg *registry.Registry, events activator.EventSink, judge *provision.LifetimeJudge) {
	disabled := func(why any) { log.Printf("agent: interactive sessions disabled: %v", why) }
	if svc == nil || reg == nil {
		disabled("no activator or no registry")
		return
	}
	store, err := openDeployStore(context.Background())
	if err != nil {
		disabled(err)
		return
	}
	pub, err := release.ParsePublicKey(os.Getenv("CARLOS_RELEASE_PUBKEY"), "CARLOS_RELEASE_PUBKEY")
	if err != nil {
		disabled(err)
		return
	}
	w := newInteractiveWorker(store, reg.Get, svc, pub, BoxLabel())
	w.holds = svc.HoldsAwake
	w.fleet = fleetCredential(os.Getenv)
	w.events = events
	w.judge = judge
	armedInteractive.Store(w)
	log.Printf("agent: interactive sessions armed (box %s)", w.box)
}

// withInteractiveHook gives reconcile the worker's note.
func withInteractiveHook(cfg provision.ReconcileConfig) provision.ReconcileConfig {
	if w := armedInteractive.Load(); w != nil && cfg.InteractiveSeen == nil {
		cfg.InteractiveSeen = w.note
	}
	return cfg
}

// shutdownInteractive ends and joins the armed worker's sessions, within
// ctx (the agent's shutdown).
func shutdownInteractive(ctx context.Context) {
	if w := armedInteractive.Load(); w != nil {
		w.shutdown(ctx)
	}
}

// runInteractivePass acts on what the last reconcile pass noted.
func runInteractivePass(ctx context.Context) {
	if w := armedInteractive.Load(); w != nil {
		w.pass(ctx)
	}
}
