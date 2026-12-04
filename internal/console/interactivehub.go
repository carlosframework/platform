package console

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/websocket"

	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/provision"
)

// The console's interactive sessions (rootfs apps spec §5.10, Plan 6 Tasks
// 10 and 11): what this console process holds of each session it admitted.
// Nothing here is persisted. A session lives on its CLI's WebSocket and, once
// a box attaches, on the box's (Task 11); the record's marker names the
// console process that admitted it (InteractiveState.Console, this process's
// bootID), so a marker of another boot is dead by that field alone, and a
// marker of this boot is live only while the hub holds its id.

// interactiveHub is the hub. Its id lifecycle:
//
//	reserve -> (record CAS) -> activate -> end
//	        \-> release (the admission failed: no session started)
//
// end moves an id to ending while its end step's writes are in flight;
// they land (ended) or did not finish (the gate refused the step while
// draining, or a write failed: endPending, which the sweep finishes, then
// it is ended). Pruning touches only ended ids. An admission whose grant cleanup did not
// finish within OpenWait is pending too, for the grant alone. An id is
// live, for another admission's CAS, while it is reserved or active; never
// once ended or pending.
//
// Memory is bounded (fix round 1, P2 3): an ended id is kept only until its
// pickup window has passed, then pruned (on each end and each sweep pass).
// No tombstone is needed past that: the box door finds only an active
// session (activeSession), so an ended id and an unknown one get the same
// 404.
type interactiveHub struct {
	// journal limits the door's unaudited journal lines (apiinteractive.go).
	journal journalOnce
	// wake wakes a door waiting on a session approval when the approve
	// page moves it (approvalWake).
	wake          approvalWake
	mu            sync.Mutex
	byID          map[string]*hubSession // reserved or active
	sessionByHost map[string]string      // host -> its active session's id
	// ended is each ended id and when it may be pruned: its PickupBy.
	ended map[string]time.Time
	// ending is every ended id whose end step's writes are in flight.
	ending map[string]bool
	// endPending is every ended session whose end step did not finish: the
	// sweep makes its writes with this End, then ends it.
	endPending map[string]interactive.End
	// pendingSess is the session of each endPending id, for those writes.
	pendingSess map[string]*hubSession
	// grantOnly marks an endPending id that never became a session: only
	// its grant is left to delete, and it writes no row.
	grantOnly map[string]bool
	// rowOnly marks an endPending id whose only work left is its end row:
	// a dead session whose marker was cleared or replaced, but whose row
	// could not be checked, or was not known to be needed until now.
	rowOnly map[string]bool

	// sessions counts the session goroutines running, so a test (or a
	// shutdown) can wait for every end's writes.
	sessions sync.WaitGroup

	// Test seams, nil or zero in production.
	//
	// afterChecks runs once a request has passed every refusal before the
	// upgrade, just before it upgrades. afterReserve runs once an id is
	// reserved; afterRelease once a reserved id is released. afterAdmit runs after the record CAS lands, just before
	// activate. pickupWindow and openWait, when not 0, replace
	// interactive.PickupWindow and interactive.OpenWait.
	afterChecks  func()
	afterReserve func(id string)
	afterRelease func(id string)
	afterAdmit   func(id string)
	pickupWindow time.Duration
	openWaitFor  time.Duration

	//
	// keepaliveEvery, keepaliveLost, maxDuration and hangupWait, when not
	// 0, replace the splice's interactive.KeepaliveEvery, KeepaliveLost,
	// MaxDuration + 1 minute and HangupGrace + 30 s. boxRegistry, when set,
	// replaces the box door's openRegistry. beforeHandoff runs in the box
	// door once its connection is upgraded, before it is handed over.
	keepaliveEvery time.Duration
	keepaliveLost  time.Duration
	maxDuration    time.Duration
	hangupWait     time.Duration
	boxRegistry    func() (consoleRegistry, error)
	beforeHandoff  func(id string)
	// beforeEndWrites runs in a session's end step, before its writes.
	beforeEndWrites func(id string)
	// approvalPollFor, when not 0, replaces approvalPollEvery, the door's
	// backstop re-read of a waiting approval. beforeRecheck runs in a gated
	// door once its wait has ended with the approval ready (or moot), just
	// before step 7's re-check, with the approval's id hash and the CLI's
	// leg.
	// afterConsume runs once step 7's consume has committed, and afterGate
	// as a gated door hands an admitted session on to the admission, each
	// with the approval's id hash and the CLI's leg.
	approvalPollFor time.Duration
	beforeRecheck   func(hash string, leg *cliLeg)
	afterConsume    func(hash string, leg *cliLeg)
	afterGate       func(hash string, leg *cliLeg)
	// appLimit, when not 0, replaces the app limit of every session that
	// has one (hubSession.limit); a session with none keeps limit().
	// attachClock, when set, replaces time.Now for the splice's attach
	// stamp, so a test can stand an Open write to the box that took longer
	// than the app limit in for a slow one.
	appLimit    time.Duration
	attachClock func() time.Time
	// endRowCheck, when set, runs before each end-row lookup; an error it
	// returns fails the lookup there.
	endRowCheck func(id string) error
	// clock, when set, replaces time.Now for a session's since (reserve)
	// and for how long ago that was (busyMsg).
	clock func() time.Time

	// onChange, when set, runs under h.mu after every call that may change
	// what the hub holds of an id (reserve, activate, release, an attach
	// claim or release, end, endDone, the pend calls, finished, prune), so
	// a test can wait on the change rather than on a timer. It must neither
	// block nor take h.mu. Set it under h.mu. A TEST SEAM.
	onChange func()

	// endRows serializes every interactive-end row's check and insert, so
	// a session gets one terminal row (auditInteractiveEnd).
	endRows sync.Mutex
}

// hubSession is one session this console admitted.
type hubSession struct {
	id, acct, app, host, incarnation, fleet, by string
	// account is the session's account, for its audit rows.
	account   *Account
	tokenHash [32]byte
	// open is the Open as the CLI sent it (rev 2: never rewritten, Process
	// kept), which is what the box gets, with Approve stripped (it is the
	// console's business, not the box's: passkey gate spec §7.1).
	open interactive.Open
	// approval is the passkey approval this session spent, for its
	// interactive-start row; nil when the app's policy needed none.
	approval *SessionApproval
	// limit is the app's session limit as the session was admitted with it
	// (passkey gate spec §7.6), timed from the box's attach; 0 is none, and
	// the splice keeps the hub's limit().
	limit time.Duration
	// endAttached is when the box attached, set only when the session ended
	// at its app limit and the box sent no End in time: the end row records
	// it, and Started stays unknown.
	endAttached time.Time
	// argv is the resolved command, for the audit row only: open.Argv, or
	// for the console process the command its manifest declares.
	argv    []string
	version string // the release a console process resolved from, for the audit row
	cli     *websocket.Conn
	// attach is where the box door hands the box's connection (Task 11).
	attach chan *boxConn
	// over is closed when the hub ends the session (end), so a box door
	// waiting to hand its connection over gives up.
	over     chan struct{}
	pickupBy time.Time
	// active is false while the id is only reserved (finding 10): the box
	// door attaches only to an active session.
	active bool
	// attached is set, under the hub's lock, once a box door has passed
	// every check for this session: a second attach is 409 (door rule 3).
	attached bool
	// cliLeg is the CLI connection's single reader, which the waiting
	// session hands to the splice.
	cliLeg *cliLeg
	// since is when the hub reserved the id: when the session opened, as
	// the busy refusal and `carlos apps interactive` say it (#1678).
	since time.Time
}

// boxConn is a box's attached connection: the box door builds it and waits
// on done, which the splice closes when the session is over with the box.
type boxConn struct {
	ws   *websocket.Conn
	box  string // the box's label, for the End and the audit row only
	done chan struct{}
}

func newInteractiveHub() *interactiveHub {
	return &interactiveHub{
		byID:          map[string]*hubSession{},
		sessionByHost: map[string]string{},
		ended:         map[string]time.Time{},
		ending:        map[string]bool{},
		endPending:    map[string]interactive.End{},
		pendingSess:   map[string]*hubSession{},
		grantOnly:     map[string]bool{},
		rowOnly:       map[string]bool{},
	}
}

// newConsoleBootID mints this process's boot id: 16 random bytes, hex.
func newConsoleBootID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("console: no random source for the boot id: " + err.Error())
	}
	return hex.EncodeToString(b[:])
}

// startBoot mints this console process's boot id and cancels every live
// session approval an earlier process holds: its door went with that
// process (passkey gate spec §7.2 step 5), so it can never be approved, and
// it never counts against this process's cap. Best effort: the cap counts
// this boot's rows only, and the approve page shows another boot's row as a
// terminal that has gone.
func startBoot(st *Store) string {
	boot := newConsoleBootID()
	// At start, before any request: there is no caller's context to pass on.
	if err := st.CancelOtherBootApprovals(context.Background(), boot, time.Now()); err != nil {
		log.Printf("console: could not cancel the session approvals of earlier console processes: %v", err)
	}
	return boot
}

// window is the pickup window this hub gives a session.
func (h *interactiveHub) window() time.Duration {
	if h.pickupWindow > 0 {
		return h.pickupWindow
	}
	return interactive.PickupWindow
}

// openWait is how long this hub waits for a CLI's Open frame.
func (h *interactiveHub) openWait() time.Duration {
	if h.openWaitFor > 0 {
		return h.openWaitFor
	}
	return interactive.OpenWait
}

// live reports whether st is a session this console process still holds:
// admitted by this boot, and its id reserved or active here (finding 10).
// An id the hub has ended, or holds in endPending, is not live.
func (h *interactiveHub) live(st provision.InteractiveState, boot string) bool {
	if st.Console != boot {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	_, ok := h.byID[st.ID]
	return ok
}

// changedLocked runs the onChange seam. h.mu is held.
func (h *interactiveHub) changedLocked() {
	if h.onChange != nil {
		h.onChange()
	}
}

// reserve holds sess's id, not yet active: before the grant and the
// admission, so the marker is live from the moment its CAS lands.
func (h *interactiveHub) reserve(sess *hubSession) {
	now := h.now()
	h.mu.Lock()
	sess.active = false
	if sess.since.IsZero() {
		sess.since = now
	}
	h.byID[sess.id] = sess
	h.changedLocked()
	h.mu.Unlock()
	if h.afterReserve != nil {
		h.afterReserve(sess.id)
	}
}

// now is the hub's clock: time.Now, or the clock seam.
func (h *interactiveHub) now() time.Time {
	if h.clock != nil {
		return h.clock()
	}
	return time.Now()
}

// sinceOf is when the session id held here (reserved or active) opened.
// It is false for an id the hub does not hold, or holds with no since.
func (h *interactiveHub) sinceOf(id string) (time.Time, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	sess, ok := h.byID[id]
	if !ok || sess.since.IsZero() {
		return time.Time{}, false
	}
	return sess.since, true
}

// openSession is one session open on an app, as `carlos apps interactive`
// lists it.
type openSession struct {
	Host, By string
	Since    time.Time
}

// openSessions is every active session this hub holds on account acct's
// app, by instance and then by since: the app's live sessions, since a
// marker is live only while the console that admitted it holds its id
// (live). A reserved id is left out: its admission may still be refused,
// and listing it would show two sessions on one instance (Fable R1 P2-1).
// The cost is the moment between the record CAS and activate, when a
// session is live but not yet listed.
func (h *interactiveHub) openSessions(acct, app string) []openSession {
	h.mu.Lock()
	out := []openSession{}
	for _, sess := range h.byID {
		if sess.active && sess.acct == acct && sess.app == app {
			out = append(out, openSession{Host: sess.host, By: sess.by, Since: sess.since})
		}
	}
	h.mu.Unlock()
	slices.SortFunc(out, func(a, b openSession) int {
		if c := strings.Compare(a.Host, b.Host); c != 0 {
			return c
		}
		return a.Since.Compare(b.Since)
	})
	return out
}

// activate makes a reserved id active. It is false for an id that was never
// reserved (or was released or ended since).
func (h *interactiveHub) activate(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	defer h.changedLocked()
	sess, ok := h.byID[id]
	if !ok {
		return false
	}
	sess.active = true
	h.sessionByHost[sess.host] = id
	return true
}

// release drops a reserved id that never became active. No session
// started, so nothing is marked ended.
func (h *interactiveHub) release(id string) {
	h.mu.Lock()
	sess, ok := h.byID[id]
	released := ok && !sess.active
	if released {
		delete(h.byID, id)
	}
	h.changedLocked()
	h.mu.Unlock()
	if released && h.afterRelease != nil {
		h.afterRelease(id)
	}
}

// activeSession is the session id names when it is active, else nil: the
// box door's lookup (Task 11, door rule 2). A reserved id, an ended or
// pending one, a pruned one and an unknown one are all nil, so they all get
// the same 404.
func (h *interactiveHub) activeSession(id string) *hubSession {
	h.mu.Lock()
	defer h.mu.Unlock()
	if sess, ok := h.byID[id]; ok && sess.active {
		return sess
	}
	return nil
}

// claimAttach takes an active, unattached session id for a box: false for
// any other id (door rules 2 and 3 tell them apart by activeSession).
func (h *interactiveHub) claimAttach(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	defer h.changedLocked()
	sess, ok := h.byID[id]
	if !ok || !sess.active || sess.attached {
		return false
	}
	sess.attached = true
	return true
}

// releaseAttach gives up a claim whose upgrade failed: no box is attached.
func (h *interactiveHub) releaseAttach(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	defer h.changedLocked()
	if sess, ok := h.byID[id]; ok {
		sess.attached = false
	}
}

// registry is the registry the box door checks a fleet box against.
func (h *interactiveHub) registry(path string) (consoleRegistry, error) {
	if h.boxRegistry != nil {
		return h.boxRegistry()
	}
	return openRegistry(path)
}

// end takes id out of the live set. A session's id is ending until its end
// step's writes land (endDone) or wait for the sweep (pend); any other id is
// marked ended until now.
// Called as a session ends, before its end step's writes: from then on no
// admission finds it live and the box door finds nothing to attach to.
func (h *interactiveHub) end(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	defer h.changedLocked()
	now := time.Now()
	h.pruneLocked(now)
	until := now
	if sess, ok := h.byID[id]; ok {
		if h.sessionByHost[sess.host] == id {
			delete(h.sessionByHost, sess.host)
		}
		delete(h.byID, id)
		if sess.over != nil {
			close(sess.over)
		}
		// Its end step's writes are in flight: owned until they land
		// (endDone) or wait for the sweep (pend). Never pruned meanwhile.
		h.ending[id] = true
		return
	}
	h.ended[id] = until
}

// endDone records that an ending session's writes landed: it is ended
// until its PickupBy.
func (h *interactiveHub) endDone(sess *hubSession) {
	h.mu.Lock()
	defer h.mu.Unlock()
	defer h.changedLocked()
	delete(h.ending, sess.id)
	h.ended[sess.id] = sess.pickupBy
}

// pend records that sess's end step did not finish: the sweep finishes it
// with e.
func (h *interactiveHub) pend(sess *hubSession, e interactive.End) {
	h.mu.Lock()
	defer h.mu.Unlock()
	defer h.changedLocked()
	delete(h.ended, sess.id)
	delete(h.ending, sess.id)
	h.endPending[sess.id] = e
	h.pendingSess[sess.id] = sess
}

// pendGrant records that a refused admission's grant was not deleted within
// OpenWait: the sweep deletes it. No session started, so it is never ended
// and writes no row.
func (h *interactiveHub) pendGrant(sess *hubSession) {
	h.mu.Lock()
	defer h.mu.Unlock()
	defer h.changedLocked()
	h.endPending[sess.id] = interactive.End{Reason: interactive.EndRefused}
	h.pendingSess[sess.id] = sess
	h.grantOnly[sess.id] = true
}

// pendRow records that a dead session's end row is still owed (fix round
// 2): the sweep writes it through auditInteractiveEnd, once. An id the hub
// already owns is left to its owner.
func (h *interactiveHub) pendRow(sess *hubSession, e interactive.End) {
	h.mu.Lock()
	defer h.mu.Unlock()
	defer h.changedLocked()
	if _, held := h.byID[sess.id]; held || h.ending[sess.id] {
		return
	}
	if _, pending := h.endPending[sess.id]; pending {
		return
	}
	h.endPending[sess.id] = e
	h.pendingSess[sess.id] = sess
	h.rowOnly[sess.id] = true
}

// pendingWork is one endPending entry for the sweep.
type pendingWork struct {
	sess      *hubSession
	end       interactive.End
	grantOnly bool
	rowOnly   bool
}

// pending is a snapshot of the endPending work.
func (h *interactiveHub) pending() []pendingWork {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]pendingWork, 0, len(h.endPending))
	for id, e := range h.endPending {
		out = append(out, pendingWork{sess: h.pendingSess[id], end: e, grantOnly: h.grantOnly[id], rowOnly: h.rowOnly[id]})
	}
	return out
}

// finished drops an endPending id once the sweep made its writes. A session
// is then ended until its PickupBy; a grant-only or row-only entry is
// simply gone.
func (h *interactiveHub) finished(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	defer h.changedLocked()
	sess, only := h.pendingSess[id], h.grantOnly[id] || h.rowOnly[id]
	delete(h.endPending, id)
	delete(h.pendingSess, id)
	delete(h.grantOnly, id)
	delete(h.rowOnly, id)
	if !only && sess != nil {
		h.ended[id] = sess.pickupBy
	}
}

// What the hub holds of an id, for the sweep.
const (
	hubUnknown = iota // never held here, released, or pruned
	hubHeld           // reserved or active
	hubEnding         // ended, its end step's writes in flight
	hubPending        // ended, its end's writes waiting in endPending
	hubEnded          // ended, its writes done
)

// stateOf is what the hub holds of id.
func (h *interactiveHub) stateOf(id string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.byID[id]; ok {
		return hubHeld
	}
	if h.ending[id] {
		return hubEnding
	}
	if _, ok := h.endPending[id]; ok {
		return hubPending
	}
	if _, ok := h.ended[id]; ok {
		return hubEnded
	}
	return hubUnknown
}

// owns reports whether this hub owns id's end row: the session is held, or
// its end's writes are in flight or pending. Only its own end step writes
// that row; nobody else may write one for it.
func (h *interactiveHub) owns(id string) bool {
	switch h.stateOf(id) {
	case hubHeld, hubEnding, hubPending:
		return true
	}
	return false
}

// prune forgets every ended id whose pickup window has passed by now.
func (h *interactiveHub) prune(now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	defer h.changedLocked()
	h.pruneLocked(now)
}

func (h *interactiveHub) pruneLocked(now time.Time) {
	for id, until := range h.ended {
		if !until.After(now) {
			delete(h.ended, id)
		}
	}
}

// ---- the splice (Task 11) ----------------------------------------------------

// ixFrame is one session frame on its way from a reader to a writer.
type ixFrame struct {
	kind    byte
	payload []byte
	// written, when not nil, gets the Send's outcome.
	written chan error
}

// cliLeg is the CLI connection's single reader (readCLI), started by the
// approval wait on a gated app and otherwise by awaitBox. Until spliced is
// set, alive carries keepalives (at most one waiting) and every other frame
// is dropped, so the reader never blocks; once it is set, in carries each
// frame. gone closes when Receive fails (the connection is done), and lost,
// once not 0, is the read deadline the reader sets after every frame.
type cliLeg struct {
	in      <-chan ixFrame
	alive   <-chan struct{}
	gone    <-chan struct{}
	lost    *atomic.Int64
	spliced *atomic.Bool
}

// legWriter is one leg's only writer: one goroutine, one frame at a time,
// each Send synchronous and bounded by the leg's write deadline. Its input
// is unbuffered, so a slow reader on the leg stalls whoever forwards to it,
// back to the other leg's socket, and nothing queues in the console.
type legWriter struct {
	in   chan ixFrame
	dead chan struct{} // closed when a Send failed: the leg is gone
	// gone is closed (shut) once the splice knows the leg's peer has gone:
	// frames for it are dropped rather than waiting on a dead socket.
	gone     chan struct{}
	shutOnce sync.Once
	stop     <-chan struct{}
	// exited is closed when the writer's goroutine has returned: every
	// frame it accepted is written (or its leg failed) by then.
	exited chan struct{}
}

func startLegWriter(ws *websocket.Conn, wait time.Duration, stop <-chan struct{}) *legWriter {
	w := &legWriter{in: make(chan ixFrame), dead: make(chan struct{}), gone: make(chan struct{}), stop: stop, exited: make(chan struct{})}
	go func() {
		defer close(w.exited)
		for {
			select {
			case f := <-w.in:
				_ = ws.SetWriteDeadline(time.Now().Add(wait))
				err := interactive.Send(ws, f.kind, f.payload)
				if f.written != nil {
					f.written <- err
				}
				if err != nil {
					close(w.dead)
					return
				}
			case <-stop:
				return
			}
		}
	}()
	return w
}

// send hands one frame to the writer, waiting while it writes the one
// before. It is false once the leg is gone or the splice is over.
func (w *legWriter) send(kind byte, payload []byte) bool {
	select {
	case w.in <- ixFrame{kind: kind, payload: payload}:
		return true
	case <-w.dead:
	case <-w.gone:
	case <-w.stop:
	}
	return false
}

// shut drops every later frame for the leg.
func (w *legWriter) shut() { w.shutOnce.Do(func() { close(w.gone) }) }

// sendWait sends one frame and waits until it is written.
func (w *legWriter) sendWait(kind byte, payload []byte) bool {
	done := make(chan error, 1)
	select {
	case w.in <- ixFrame{kind: kind, payload: payload, written: done}:
		return <-done == nil
	case <-w.dead:
	case <-w.stop:
	}
	return false
}

// offer sends a keepalive only if the writer is idle: a leg busy writing is
// talking already, and one stalled is bounded by its write deadline.
func (w *legWriter) offer() {
	select {
	case w.in <- ixFrame{kind: interactive.KindAlive}:
	default:
	}
}

func (h *interactiveHub) aliveEvery() time.Duration {
	if h.keepaliveEvery > 0 {
		return h.keepaliveEvery
	}
	return interactive.KeepaliveEvery
}

func (h *interactiveHub) aliveLost() time.Duration {
	if h.keepaliveLost > 0 {
		return h.keepaliveLost
	}
	return interactive.KeepaliveLost
}

// limit is how long a spliced session with no app limit may run: the run
// design's maximum duration and a minute, after which the console ends it.
func (h *interactiveHub) limit() time.Duration {
	if h.maxDuration > 0 {
		return h.maxDuration
	}
	return interactive.MaxDuration + time.Minute
}

// sessionLimit is how long sess may run spliced, and whether that is its
// app's limit: the app's when it has one, else limit(), exactly as before
// app limits (passkey gate spec §7.6).
func (h *interactiveHub) sessionLimit(sess *hubSession) (time.Duration, bool) {
	if sess.limit <= 0 {
		return h.limit(), false
	}
	if h.appLimit > 0 {
		return h.appLimit, true
	}
	return sess.limit, true
}

// appLimitDetail is the End Detail of a session ended at its app's limit:
// the app's limit in words, for the CLI's sentence.
func appLimitDetail(app string, limit time.Duration) string {
	words := fmt.Sprintf("%d-minute", int(limit/time.Minute))
	if limit%time.Hour == 0 {
		words = fmt.Sprintf("%d-hour", int(limit/time.Hour))
	}
	return fmt.Sprintf(copyIxAppLimit, app, words)
}

// hangupWaitFor is how long a hung-up box has to send its End.
func (h *interactiveHub) hangupWaitFor() time.Duration {
	if h.hangupWait > 0 {
		return h.hangupWait
	}
	return interactive.HangupGrace + 30*time.Second
}

// splice joins the waiting session's CLI to the box that attached, until
// one end goes, and returns the session's End for the caller's end step
// (endSession, which sends it to the CLI). Before it returns, the box's
// connection is closed and box.done released.
//
//   - The box gets the Open the CLI sent (sess.open: Process kept, never the
//     resolved argv).
//   - Box to CLI: Status, Data and the box's End. CLI to box: Data and a
//     well-formed Resize. A keepalive is answered on its own leg and never
//     forwarded; any other frame is dropped.
//   - Each leg has one reader (the CLI's is the waiting session's, handed
//     over through sess.cliLeg) and one writer (legWriter). Each read
//     deadline is KeepaliveLost, refreshed on every frame; the console sends
//     a keepalive to each leg every KeepaliveEvery.
//   - Endings: the CLI gone (or silent) sends End hangup to the box and
//     waits up to HangupGrace + 30 s for the box's End, which is then the
//     session's, else hangup; the box gone (or silent) is End lost; past
//     MaxDuration + 1 minute, End limit goes to the box and is the
//     session's; otherwise the box's End is the session's. ctx ending
//     (production passes none that does) hangs up the box as interrupted.
//
// Every End carries the box's label from the door.
func (h *interactiveHub) splice(ctx context.Context, sess *hubSession, box *boxConn) interactive.End {
	every, lost := h.aliveEvery(), h.aliveLost()
	stop := make(chan struct{})
	var toCLI, toBox *legWriter
	defer func() {
		close(stop)
		// End follows every accepted output frame (fix round 1, P1): both
		// writers finish what they accepted and return before the caller
		// writes the End, so one goroutine at a time writes each socket.
		<-toCLI.exited
		<-toBox.exited
		box.ws.Close()
		close(box.done)
	}()
	stamp := func(e interactive.End) interactive.End {
		if e.Ended.IsZero() {
			e.Ended = time.Now().UTC()
		}
		if box.box != "" {
			e.Box = box.box
		}
		return e
	}
	attached := time.Now().UTC()
	if h.attachClock != nil {
		attached = h.attachClock().UTC()
	}
	// From here the CLI's reader hands every frame to the splice, which
	// takes them below; until now it dropped all but keepalives (readCLI).
	sess.cliLeg.spliced.Store(true)
	toCLI = startLegWriter(sess.cli, lost, stop)
	toBox = startLegWriter(box.ws, lost, stop)
	open, _ := json.Marshal(sess.open)
	if !toBox.sendWait(interactive.KindOpen, open) {
		return stamp(interactive.End{Reason: interactive.EndLost})
	}
	// The CLI's reader refreshes its deadline from here on.
	leg := sess.cliLeg
	leg.lost.Store(int64(lost))
	_ = sess.cli.SetReadDeadline(time.Now().Add(lost))

	// The box's reader, its only one. It forwards synchronously, so a CLI
	// that stops reading stops it reading the box.
	boxEnd := make(chan interactive.End, 1)
	boxGone := make(chan struct{})
	go func() {
		for {
			_ = box.ws.SetReadDeadline(time.Now().Add(lost))
			kind, payload, err := interactive.Receive(box.ws)
			if err != nil {
				close(boxGone)
				return
			}
			switch kind {
			case interactive.KindStatus, interactive.KindData:
				toCLI.send(kind, payload)
			case interactive.KindAlive:
				toBox.send(interactive.KindAlive, nil)
			case interactive.KindEnd:
				var e interactive.End
				if json.Unmarshal(payload, &e) != nil || e.Reason == "" {
					e = interactive.End{Reason: interactive.EndLost}
				}
				boxEnd <- e
				return
			}
		}
	}()
	// The CLI's frames, from its reader.
	go func() {
		for {
			select {
			case f := <-leg.in:
				switch f.kind {
				case interactive.KindData:
					toBox.send(f.kind, f.payload)
				case interactive.KindResize:
					if _, _, ok := interactive.ParseResize(f.payload); ok {
						toBox.send(f.kind, f.payload)
					}
				case interactive.KindAlive:
					toCLI.send(interactive.KindAlive, nil)
				}
			case <-stop:
				return
			}
		}
	}()

	// hangUpFrom ends the session from the console's side: End e to the
	// box, then its End within the wait, if it sends one (fromBox).
	hangUpFrom := func(e interactive.End) (_ interactive.End, fromBox bool) {
		e.Ended = time.Now().UTC()
		raw, _ := json.Marshal(e)
		if toBox.sendWait(interactive.KindEnd, raw) {
			wait := time.NewTimer(h.hangupWaitFor())
			defer wait.Stop()
			select {
			case got := <-boxEnd:
				return stamp(got), true
			case <-boxGone:
			case <-toBox.dead:
			case <-wait.C:
			}
		}
		return stamp(e), false
	}
	hangUp := func(e interactive.End) interactive.End {
		got, _ := hangUpFrom(e)
		return got
	}
	// boxLost settles a box leg that failed: its End, if its reader had one.
	boxLost := func() interactive.End {
		select {
		case e := <-boxEnd:
			return stamp(e)
		default:
		}
		return stamp(interactive.End{Reason: interactive.EndLost})
	}
	limitAfter, appLimit := h.sessionLimit(sess)
	if appLimit {
		// The app's limit runs from the attach (spec §7.6), not from after
		// the Open write to the box: what that write took comes off it.
		limitAfter = time.Until(attached.Add(limitAfter))
	}
	limit := time.NewTimer(limitAfter)
	defer limit.Stop()
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case e := <-boxEnd:
			return stamp(e)
		case <-boxGone:
			return boxLost()
		case <-toBox.dead:
			// The write failed: the reader errors at once or within lost.
			select {
			case e := <-boxEnd:
				return stamp(e)
			case <-boxGone:
			case <-time.After(lost):
			}
			return boxLost()
		case <-leg.gone:
			toCLI.shut()
			return hangUp(interactive.End{Reason: interactive.EndHangup})
		case <-toCLI.dead:
			toCLI.shut()
			return hangUp(interactive.End{Reason: interactive.EndHangup})
		case <-limit.C:
			if appLimit {
				// The app's limit (spec §7.6) ends through the hangup path:
				// the box's End, with its Started, is the session's; with
				// none in time, Started stays unknown and the end row
				// records the attach instead. The CLI's End names the limit.
				e, fromBox := hangUpFrom(interactive.End{Reason: interactive.EndLimit})
				if !fromBox {
					e.Started, sess.endAttached = time.Time{}, attached
				}
				if e.Reason == interactive.EndLimit {
					e.Detail = appLimitDetail(sess.app, sess.limit)
				}
				return e
			}
			e := interactive.End{Reason: interactive.EndLimit, Ended: time.Now().UTC()}
			raw, _ := json.Marshal(e)
			toBox.sendWait(interactive.KindEnd, raw)
			return stamp(e)
		case <-ctx.Done():
			return hangUp(interactive.End{Reason: interactive.EndInterrupted})
		case <-tick.C:
			toCLI.offer()
			toBox.offer()
		}
	}
}

// approvalWake is the in-process wake-up of a door waiting on a session
// approval (interactive passkey gate spec §7.2 step 6). The door registers
// the approval's id hash when it makes the row and drops it when its wait
// ends, on any exit; the approve page notifies the hash after a transition
// lands (approve, owner approve, deny). Each registration has a channel
// with room for one signal, so a notify never blocks and a burst of them
// wakes the door once; a notify with nobody registered is dropped, and the
// door's periodic re-read is the backstop. The zero value is ready to use.
type approvalWake struct {
	mu sync.Mutex
	ch map[string]chan struct{}
}

// register returns the channel a notify of hash signals, making it if it
// is not registered yet.
func (a *approvalWake) register(hash string) <-chan struct{} {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ch == nil {
		a.ch = map[string]chan struct{}{}
	}
	c, ok := a.ch[hash]
	if !ok {
		c = make(chan struct{}, 1)
		a.ch[hash] = c
	}
	return c
}

// notify signals hash's waiter, if one is registered.
func (a *approvalWake) notify(hash string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if c, ok := a.ch[hash]; ok {
		select {
		case c <- struct{}{}:
		default:
		}
	}
}

// drop forgets hash's registration.
func (a *approvalWake) drop(hash string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.ch, hash)
}
