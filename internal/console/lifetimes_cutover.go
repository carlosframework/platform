package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/alerting"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The lifetimes cutover (self-serve moves plan 1, Task 0; the Global
// Constraint "Cutover (the late legacy delete)"). A claims-off console turns
// instance lifetimes on once, for good, behind an admission gate:
//
//   - every claims-off unit of record work (a request, a detached
//     continuation, one worker iteration) is admitted before it starts and
//     ended when it is over, and runs in the mode it was admitted in;
//   - the marker control/lifetimes-cutover.json, written create-only by the
//     operator door, closes admission to legacy work at once;
//   - lifetimes turn on only after a validated marker, no legacy unit still
//     running, and lifetimeSettle past the latest of the marker's time, this
//     process's start and the end of the last legacy unit, so a legacy write
//     that storage had fully received lands before lifetimes start;
//   - on is latched for the life of the process.
//
// The console's cutover is the only one: boxes perform no slot mutation of
// their own and a claims-off box purges nothing from this release on.

const (
	lifetimesCutoverKey  = "control/lifetimes-cutover.json"
	lifetimesCutoverPath = "/api/cli/system/lifetimes/cutover"
	// lifetimeSettle is how long after the last legacy work a fully received
	// storage request is assumed to have completed.
	lifetimeSettle = 60 * time.Second
	// lifetimesWatchInterval is how often the watcher reads the marker: a
	// marker written by hand closes admission within this long.
	lifetimesWatchInterval = 10 * time.Second
	// lifetimesPageEvery bounds the unreadable-marker page while the console
	// is still starting.
	lifetimesPageEvery = time.Hour

	msgLifetimesDraining         = "the console is switching on instance lifetimes. try again in a minute"
	msgLifetimesStarting         = "the console is starting. try again in a minute"
	msgLifetimesClaimsOn         = "this console runs host claims; lifetimes are not for it"
	msgLifetimesMarkerUnreadable = "the cutover marker exists but cannot be read. repair control/lifetimes-cutover.json by hand"
	msgLifetimesMarkerUnwritten  = "could not write the cutover marker. try again"
	pageLifetimesMarkerUnread    = "the console cannot read control/lifetimes-cutover.json"
)

// lifetimesNow is the gate's clock. A TEST SEAM: NewServer captures it, so a
// test sets it before it builds the server.
var lifetimesNow = time.Now

// lifetimesIterationHook, when set, sees every admitted worker iteration
// before it runs, with the context it runs under. A TEST SEAM.
var lifetimesIterationHook func(name string, ctx context.Context, u *admittedUnit)

// cutoverMarker is the body of control/lifetimes-cutover.json.
type cutoverMarker struct {
	At time.Time `json:"at"`
	By string    `json:"by"`
}

type cutoverState int

const (
	cutoverUnknown  cutoverState = iota // the marker not yet read successfully
	cutoverBefore                       // the marker read and absent: legacy, as main
	cutoverDraining                     // the marker exists (or may): no new legacy unit
	cutoverOn                           // lifetimes on; latched
)

func (c cutoverState) String() string {
	switch c {
	case cutoverBefore:
		return "before"
	case cutoverDraining:
		return "draining"
	case cutoverOn:
		return "on"
	}
	return "unknown"
}

// cutoverStatus is what the door answers and the CLI prints. At is the
// marker's time while draining and the activation's once on; Pending is the
// legacy units still running.
type cutoverStatus struct {
	State   string    `json:"state"`
	At      time.Time `json:"at"`
	Pending int       `json:"pending"`
}

// cutoverGate is the process's admission gate. The zero gate is not usable;
// newCutoverGate starts it in unknown.
type cutoverGate struct {
	mu         sync.Mutex
	state      cutoverState
	markerSeen bool      // a marker was read and decoded (or written by the door)
	at         time.Time // that marker's time
	started    time.Time // this process's start
	lastDone   time.Time // when the last before unit ended
	admitted   int       // before units still running
	drained    chan struct{}
	pageAt     time.Time // the last unreadable-marker page
	onAt       time.Time // when lifetimes turned on
	readFailed bool      // the last marker read failed
	clock      func() time.Time
}

func newCutoverGate(clock func() time.Time) *cutoverGate {
	drained := make(chan struct{})
	close(drained)
	return &cutoverGate{clock: clock, started: clock(), drained: drained}
}

// admittedUnit is one unit of record work. mode is cutoverBefore (legacy, no
// judge) or cutoverOn (judged). A unit admitted on a console the gate does
// not govern (host claims, no bucket) is a legacy unit no one counts.
type admittedUnit struct {
	g        *cutoverGate
	mode     cutoverState
	counted  bool
	once     sync.Once
	detached atomic.Bool
}

// admit admits one unit at now, or refuses it with the sentence to answer.
func (g *cutoverGate) admit(now time.Time, mutating bool) (*admittedUnit, bool, string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	switch g.state {
	case cutoverBefore:
		if g.admitted == 0 {
			g.drained = make(chan struct{})
		}
		g.admitted++
		return &admittedUnit{g: g, mode: cutoverBefore, counted: true}, true, ""
	case cutoverDraining:
		if mutating {
			return nil, false, msgLifetimesDraining
		}
		// A plain read lands no write: it is admitted judged.
		return &admittedUnit{g: g, mode: cutoverOn}, true, ""
	case cutoverOn:
		return &admittedUnit{g: g, mode: cutoverOn}, true, ""
	}
	return nil, false, msgLifetimesStarting
}

// done ends the unit, exactly once however often it is called. The last
// before unit to end records when, which the settle counts from.
func (u *admittedUnit) done() {
	if u == nil {
		return
	}
	u.once.Do(func() {
		if !u.counted {
			return
		}
		g := u.g
		now := g.clock()
		g.mu.Lock()
		defer g.mu.Unlock()
		g.admitted--
		if now.After(g.lastDone) {
			g.lastDone = now
		}
		if g.admitted == 0 {
			close(g.drained)
		}
	})
}

// observe applies one marker read: m is the decoded marker (nil when absent)
// and readErr a failed read or decode. on is never left.
func (g *cutoverGate) observe(m *cutoverMarker, readErr error, now time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.state == cutoverOn {
		return
	}
	g.readFailed = readErr != nil
	switch {
	case readErr != nil:
		// Uncertainty closes admission but can never activate: markerSeen
		// stays as it was, and is false unless a marker was validated.
		// A marker validated once stays validated: by rule it is never deleted.
		if g.state != cutoverUnknown {
			g.state = cutoverDraining
		}
	case m != nil:
		g.state, g.markerSeen, g.at = cutoverDraining, true, m.At
	case g.state == cutoverUnknown, g.state == cutoverDraining && !g.markerSeen:
		g.state = cutoverBefore
	}
}

// activateWhenDrained turns lifetimes on when they may be, and reports
// whether they are on.
func (g *cutoverGate) activateWhenDrained(now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.state == cutoverOn {
		return true
	}
	if g.state != cutoverDraining || !g.markerSeen || g.admitted != 0 {
		return false
	}
	from := g.at
	for _, t := range []time.Time{g.started, g.lastDone} {
		if t.After(from) {
			from = t
		}
	}
	if now.Before(from.Add(lifetimeSettle)) {
		return false
	}
	g.state, g.onAt = cutoverOn, now
	return true
}

// pageDue reports whether an unreadable marker should page now: only while
// the console is still starting, and at most once an hour.
func (g *cutoverGate) pageDue(now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.state != cutoverUnknown || !g.readFailed {
		return false
	}
	if !g.pageAt.IsZero() && now.Sub(g.pageAt) < lifetimesPageEvery {
		return false
	}
	g.pageAt = now
	return true
}

func (g *cutoverGate) status() cutoverStatus {
	g.mu.Lock()
	defer g.mu.Unlock()
	st := cutoverStatus{State: g.state.String(), Pending: g.admitted}
	switch {
	case g.state == cutoverOn:
		st.At = g.onAt
	case g.markerSeen:
		st.At = g.at
	}
	return st
}

// markerValidated reports whether a marker body was read and validated (or
// written by the door). It is the only evidence that lets the door skip the
// box floor: draining by a failed read is not.
func (g *cutoverGate) markerValidated() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.markerSeen
}

func (g *cutoverGate) current() cutoverState {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.state
}

// drainedCh is closed while no before unit is running.
func (g *cutoverGate) drainedCh() <-chan struct{} {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.drained
}

// lifetimesGoverned reports whether the gate governs this console: a
// claims-off console with a deployment bucket.
func (s *Server) lifetimesGoverned() bool {
	return !s.cfg.HostClaim && s.cfg.Releases != nil && s.cutover != nil
}

// lifetimesAdmit admits one unit of record work. A console the gate does not
// govern admits every unit as legacy work no one counts.
func (s *Server) lifetimesAdmit(ctx context.Context, mutating bool) (*admittedUnit, bool, string) {
	if !s.lifetimesGoverned() {
		return &admittedUnit{mode: cutoverBefore}, true, ""
	}
	return s.cutover.admit(s.cutover.clock(), mutating)
}

// recordCtx is the context a unit's record work runs under: the judge and
// the record sequence for a unit admitted on, ctx unchanged otherwise.
func (s *Server) recordCtx(ctx context.Context, u *admittedUnit) context.Context {
	if u == nil || u.mode != cutoverOn {
		return ctx
	}
	return provision.WithLifetimes(ctx, s.judge)
}

// lifetimesOn reports whether this console has turned lifetimes on.
func (s *Server) lifetimesOn() bool {
	return s.lifetimesGoverned() && s.cutover.current() == cutoverOn
}

type admittedUnitKey struct{}

// unitFrom is the unit a request was admitted as, or nil.
func unitFrom(ctx context.Context) *admittedUnit {
	u, _ := ctx.Value(admittedUnitKey{}).(*admittedUnit)
	return u
}

// detachUnit hands the request's unit to a detached continuation: the
// request's end no longer ends it, and the continuation calls done() exactly
// once, after its last write. Called before the goroutine starts.
func detachUnit(ctx context.Context) *admittedUnit {
	u := unitFrom(ctx)
	if u != nil {
		u.detached.Store(true)
	}
	return u
}

// lifetimesExempt are the paths that never read or write an instance record:
// health, sign-in, SES ingest, and the cutover door itself, which must answer
// while admission is closed.
func lifetimesExempt(path string) bool {
	switch {
	case path == "/healthz", path == "/api/ses/events", path == lifetimesCutoverPath:
		return true
	case strings.HasPrefix(path, "/auth/"), strings.HasPrefix(path, "/static/"):
		return true
	}
	return false
}

// lifetimesMutating is whether a request may write: every method but a read.
func lifetimesMutating(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	return true
}

// serveAdmitted runs the mux, through the perf middleware (s.handler),
// under the request's admitted unit: refused with a 503 when the gate is
// closed to it, ended when the handler returns unless a detached
// continuation took it over.
func (s *Server) serveAdmitted(w http.ResponseWriter, r *http.Request) {
	if !s.lifetimesGoverned() || lifetimesExempt(r.URL.Path) {
		s.handler.ServeHTTP(w, r)
		return
	}
	u, ok, why := s.lifetimesAdmit(r.Context(), lifetimesMutating(r.Method))
	if !ok {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			jsonError(w, http.StatusServiceUnavailable, why)
		} else {
			http.Error(w, why, http.StatusServiceUnavailable)
		}
		return
	}
	defer func() {
		if !u.detached.Load() {
			u.done()
		}
	}()
	ctx := context.WithValue(s.recordCtx(r.Context(), u), admittedUnitKey{}, u)
	s.handler.ServeHTTP(w, r.WithContext(ctx))
}

// lifetimesIteration is one worker iteration as a unit: admitted (mutating
// for a pass that writes), skipped when refused or when it needs on and was
// admitted otherwise, and ended when it returns. It reports whether run ran.
func (s *Server) lifetimesIteration(ctx context.Context, name string, mutating, onlyOn bool, run func(context.Context)) bool {
	u, ok, _ := s.lifetimesAdmit(ctx, mutating)
	if !ok {
		return false
	}
	defer u.done()
	if onlyOn && u.mode != cutoverOn {
		return false
	}
	// The unit rides in the context as a request's does, so the work an
	// iteration reaches dispatches by it (lifetimesUnit).
	rctx := context.WithValue(s.recordCtx(ctx, u), admittedUnitKey{}, u)
	if lifetimesIterationHook != nil {
		lifetimesIterationHook(name, rctx, u)
	}
	run(rctx)
	return true
}

// lifetimesWorker runs iterate now and then every interval until ctx is done.
// The worker lifecycle rule: it never returns because of the gate's state;
// each iteration admits for itself.
func lifetimesWorker(ctx context.Context, every time.Duration, iterate func(context.Context)) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		iterate(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// readCutoverMarker reads the marker: nil with no error when it is absent; a
// body that does not decode, or carries no time, is an error.
func readCutoverMarker(ctx context.Context, st release.Store) (*cutoverMarker, error) {
	body, _, err := st.Get(ctx, lifetimesCutoverKey)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var m cutoverMarker
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", lifetimesCutoverKey, err)
	}
	if m.At.IsZero() {
		return nil, fmt.Errorf("%s: no time", lifetimesCutoverKey)
	}
	return &m, nil
}

// readCutoverAtStart is the first marker read, made by NewServer: a console
// that can read its bucket starts in before or draining rather than refusing
// every door until the watcher's first tick. A failed read leaves unknown.
func (s *Server) readCutoverAtStart(ctx context.Context) {
	rctx, cancel := context.WithTimeout(ctx, instanceStoreTimeout)
	m, err := readCutoverMarker(rctx, s.cfg.Releases)
	cancel()
	s.cutover.observe(m, err, s.cutover.clock())
	if err != nil {
		log.Printf("console: lifetimes: the cutover marker could not be read at start, so every instance door refuses until it can: %v", err)
	}
}

// lifetimesWatchOnce is one read of the marker, applied, and the activation
// check. It also runs the claims-off app materialisation once, as the first
// admitted iteration (Task 4's startup rule): never before the gate has a
// state.
func (s *Server) lifetimesWatchOnce(ctx context.Context) {
	if !s.lifetimesGoverned() {
		return
	}
	g := s.cutover
	rctx, cancel := context.WithTimeout(ctx, instanceStoreTimeout)
	m, err := readCutoverMarker(rctx, s.cfg.Releases)
	cancel()
	now := g.clock()
	was := g.current()
	g.observe(m, err, now)
	if err != nil {
		// Every watch that cannot read the marker is a failed run; the log
		// line and the page below are rate-limited, the job status is not.
		jobFailed(ctx, fmt.Errorf("%s: %w", pageLifetimesMarkerUnread, err))
	}
	if err != nil && g.pageDue(now) {
		log.Printf("console: lifetimes: %s: %v", pageLifetimesMarkerUnread, err)
		jobFailed(ctx, fmt.Errorf("%s: %w", pageLifetimesMarkerUnread, err))
		if perr := alerting.Page(ctx, alerting.LevelIncident, pageLifetimesMarkerUnread, err.Error()); perr != nil {
			log.Printf("console: lifetimes: page: %v", perr)
			jobFailed(ctx, fmt.Errorf("lifetimes: page: %w", perr))
		}
	}
	g.activateWhenDrained(now)
	if is := g.current(); is != was {
		if err != nil {
			log.Printf("console: lifetimes: %s -> %s (the marker could not be read: %v)", was, is, err)
			jobFailed(ctx, fmt.Errorf("lifetimes: %s -> %s (the marker could not be read: %w)", was, is, err))
		} else {
			log.Printf("console: lifetimes: %s -> %s", was, is)
		}
	}
	if g.current() == cutoverOn {
		s.lifetimesFloorWatch(ctx, now)
	}
	s.materializeAppsOnce(ctx)
}

// materializeAppsOnce converges app rows onto the bucket in the first
// admitted iteration, as NewServer did before the gate (once, logged on
// failure). It waits while the gate is unknown or draining.
func (s *Server) materializeAppsOnce(ctx context.Context) {
	if s.appsMaterialized.Load() {
		return
	}
	s.lifetimesIteration(ctx, "materialize apps", true, false, func(ctx context.Context) {
		s.appsMaterialized.Store(true)
		// Admitted on, each candidate is settled under its own app lock
		// with the judged restore evidence (lifetimes_purge.go).
		var err error
		if lifetimesUnit(ctx) {
			err = s.materializeAppsJudged(ctx)
		} else {
			err = MaterializeApps(ctx, s.cfg.Releases, s.store)
		}
		if err != nil {
			log.Printf("console: could not converge app rows with the bucket: %v", err)
			jobFailed(ctx, fmt.Errorf("could not converge app rows with the bucket: %w", err))
		}
	})
}

// StartLifetimesCutoverWatch reads the marker now and every 10 seconds for
// the life of the process. A host-claim console has no lifetimes: it logs
// that and returns.
func (s *Server) StartLifetimesCutoverWatch(ctx context.Context) {
	if s.cfg.HostClaim {
		log.Printf("console: lifetimes cutover watch: off on a host-claim console, where lifetimes are not for it")
		return
	}
	if !s.lifetimesGoverned() {
		return
	}
	lifetimesWorker(ctx, lifetimesWatchInterval, func(ctx context.Context) {
		_ = s.jobs.Run(ctx, "StartLifetimesCutoverWatch", func(ctx context.Context) error { s.lifetimesWatchOnce(ctx); return nil })
	})
}

// handleAPILifetimesCutover is `carlos system lifetimes cutover`: an
// operator's own CLI token (else the move family's 404). It writes the marker
// create-only and closes admission before it answers; run again, it answers
// the status, so the CLI polls it until on.
func (s *Server) handleAPILifetimesCutover(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.moveOperator(r)
	if !ok || s.cfg.Releases == nil {
		http.NotFound(w, r)
		return
	}
	if s.cfg.HostClaim {
		jsonError(w, http.StatusConflict, msgLifetimesClaimsOn)
		return
	}
	g := s.cutover
	now := g.clock()
	// The box floor (lifetimes_floor.go), until a validated marker body has
	// been read (or written by this door); then the door answers the status.
	// The state alone is no evidence: a failed marker read drains admission
	// without proving a marker exists, so draining still runs the floor.
	if !g.markerValidated() {
		fctx, fcancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
		ref := s.lifetimesBoxFloor(fctx)
		fcancel()
		if ref != nil {
			jsonError(w, ref.Status, ref.Msg)
			return
		}
	}
	m := cutoverMarker{At: now.UTC(), By: addr}
	body, err := json.Marshal(m)
	if err != nil {
		jsonError(w, http.StatusInternalServerError, msgLifetimesMarkerUnwritten)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
	defer cancel()
	_, err = s.cfg.Releases.Put(ctx, lifetimesCutoverKey, body, "")
	switch {
	case err == nil:
		g.observe(&m, nil, now)
		log.Printf("console: lifetimes: the cutover marker is written (by %s); admission is closed to legacy work", addr)
		s.auditSystem(addr, "lifetimes-cutover", "switched instance lifetimes on (cli)")
	case errors.Is(err, release.ErrCASConflict):
		existing, rerr := readCutoverMarker(ctx, s.cfg.Releases)
		if rerr != nil || existing == nil {
			if rerr != nil {
				g.observe(nil, rerr, now)
			}
			log.Printf("console: lifetimes: the cutover marker exists but cannot be read: %v", rerr)
			jsonError(w, http.StatusBadGateway, msgLifetimesMarkerUnreadable)
			return
		}
		g.observe(existing, nil, now)
	default:
		// The write may have landed: admission closes on the uncertainty,
		// and only a validated read of the marker can activate.
		g.observe(nil, err, now)
		log.Printf("console: lifetimes: write the cutover marker: %v", err)
		jsonError(w, http.StatusBadGateway, msgLifetimesMarkerUnwritten)
		return
	}
	g.activateWhenDrained(now)
	writeJSON(w, http.StatusOK, g.status())
}
