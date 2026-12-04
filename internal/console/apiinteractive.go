// The console's session door, the CLI leg (rootfs apps spec §5.10/C9, Plan
// 6 Task 10): GET /api/cli/apps/{account}/{app}/instances/{host}/interactive,
// a WebSocket. `carlos run -it` and `carlos console` dial it; the console
// admits the session on the instance's record, writes a signed grant that
// sends the owning box to the box door (Task 11), and holds the CLI's
// connection until the box attaches or the pickup window closes.
//
// GATE: a person only. The route's zero role set refuses every service
// credential at the mux, and the handler refuses any principal that is not
// a person with the byte-identical 404: a session is a live shell into
// production data. apiAccountApp proves membership; the app's own setting
// (apps set --interactive) must be on.
//
// LIFETIMES (PF-4): the request is admitted as a read by serveAdmitted, so
// the refusals before the upgrade read the record judged as any GET does.
// The upgrade ends the request's unit (endRequestUnit): a session open for
// hours never holds a cutover's drain. The admission's writes are one write
// step (lifetimesStep, mutating), and so is each end's; an end the draining
// gate refuses waits in the hub's endPending for the sweep.
package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"sync"
	"time"

	"golang.org/x/net/websocket"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/runs"
)

const (
	// RFS-6-C27: the app's setting is off. The app, then the app.
	interactiveOffMsg = "interactive sessions are off for %s. an owner can turn them on with carlos apps set %s --interactive on"
	// RFS-6-C32: a live session holds the instance. The host, then who
	// opened it.
	interactiveBusyMsg = "%s already has an interactive session open, started by %s"
	// interactiveBusySinceMsg is the refusal with when the session opened
	// (interactive.SinceText), for a session this console holds (#1678;
	// LUNA-COPY-RESULT-INTERACTIVE-BUSY-SINCE.md).
	interactiveBusySinceMsg = "%s already has an interactive session open, held by %s since %s"
	// RFS-6-C33: carlos console on a release with no console process. The
	// host, the app, the host.
	interactiveNoConsoleMsg = "%s runs a release that declares no console process. add a console entry to processes in the app's manifest, or name the command: carlos run -it --app %s --instance %s -- <command>"
	// RFS-6-C34: no key to sign the grant with.
	interactiveNoKeyMsg = "interactive sessions need this console to hold the release signing key"
	// RFS-6-C35: every session door on a host-claim console.
	claimInteractiveUnsupportedMsg = "interactive sessions are not available on this console yet. they need the host-claim launch protocol"
	// RFS-6-C36: the Open frame did not come, or did not pass Check.
	interactiveMalformedMsg = "the session request is malformed"
	// RFS-6-C37: the console could not open the session.
	interactiveFailedMsg = "could not open the session. try again"
)

const (
	// interactiveEndTimeout bounds one end step's writes.
	interactiveEndTimeout = 30 * time.Second
	// interactiveSendWait bounds one frame the console sends a CLI, so a
	// CLI that stops reading cannot hold the session past its window.
	interactiveSendWait = 10 * time.Second
)

// interactiveDoor is what the refusals before the upgrade established.
type interactiveDoor struct {
	acct      *Account
	app, host string
	by        string
	rec       *provision.Record
	// bearer is the caller's raw CLI token, in memory only, for the passkey
	// gate's re-check of the credential (its hash is the approval's
	// cli_token_hash); clientIP is the caller's address, for the approve
	// page.
	bearer, clientIP string
	// After the Open (serveInteractive): the app's lifetime, the policy in
	// force at the door, and whether the CLI can show an approval prompt.
	lifetime string
	policy   InteractivePolicy
	approve  bool
}

// handleAPIInteractive is the session door. Its refusals before the upgrade
// come as JSON errors, in this order, each with its own status: not a
// person (404), membership (apiAccountApp), a host-claim console (409), the
// rate (429), no bucket or no key (503), the host's shape or no record
// (404), the record's class, a move, the app's setting, an uncommitted
// import and a live session (409). Then the WebSocket.
//
// Every refusal after membership is proved writes one interactive-refused
// row (Paul's ruling, 2026-10-31), here before the upgrade and in
// refuseSession after it. The person and membership 404s write none: the
// door has not placed the caller in the account, and an unauthenticated
// request never reaches the door (the auth layer's 401). Nor does the
// host-claim console's refusal (see there), nor the rate's 429, a flood
// control rather than an access decision. The person and membership
// refusals and the 429 each write a journal line instead, at most one per
// caller per minute.
func (s *Server) handleAPIInteractive(w http.ResponseWriter, r *http.Request) {
	p, ok := principalFrom(r.Context())
	if !ok || p.Kind != PrincipalUser {
		s.journalUnplaced(r, p, http.StatusNotFound)
		http.NotFound(w, r)
		return
	}
	sw := &statusWriter{ResponseWriter: w}
	actor, acct, app, ok := s.apiAccountApp(sw, r)
	if !ok {
		s.journalUnplaced(r, p, sw.status)
		return
	}
	if ref := s.demoMutationRefusal(r.Context(), acct, app); ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	host := r.PathValue("host")
	door := interactiveDoor{acct: acct, app: app, host: host, by: actor, bearer: bearer(r), clientIP: s.clientIP(r)}
	refuse := func(status int, msg string) {
		s.auditInteractiveRefused(door, interactive.Open{}, status, "", msg)
		jsonError(w, status, msg)
	}
	if s.cfg.HostClaim {
		// No row: on a host-claim console an app's SQL write is admitted
		// through the claim's own bucket objects, and the ruling adds no
		// store request (the claim invariant: a refusal writes nothing).
		jsonError(w, http.StatusConflict, claimInteractiveUnsupportedMsg)
		return
	}
	if now := time.Now(); !s.cli.instances.allow(hashToken(bearer(r)), now) {
		// No row: a row per throttled request would turn the limiter into
		// database inserts.
		if s.interactive.journal.allow("throttled "+actor, now) {
			log.Printf("console: api interactive: throttled %s on %s/%s/%s: %d", actor, acct.Sqid, app, host, http.StatusTooManyRequests)
		}
		jsonError(w, http.StatusTooManyRequests, runTooManyMsg)
		return
	}
	if s.cfg.Releases == nil {
		refuse(http.StatusServiceUnavailable, interactiveFailedMsg)
		return
	}
	if s.cfg.Key == nil {
		refuse(http.StatusServiceUnavailable, interactiveNoKeyMsg)
		return
	}
	ctx := r.Context()
	notInstance := fmt.Sprintf("%s is not an instance of %s", host, app)
	if !provision.ValidHostShape(host) {
		refuse(http.StatusNotFound, notInstance)
		return
	}
	rec, _, err := s.readRecord(ctx, acct.Sqid, app, host)
	switch {
	case errors.Is(err, os.ErrNotExist):
		refuse(http.StatusNotFound, notInstance)
		return
	case err != nil:
		log.Printf("console: api interactive %s/%s/%s: read record: %v", acct.Sqid, app, host, err)
		refuse(http.StatusBadGateway, interactiveFailedMsg)
		return
	}
	if msg := instanceClassRefusal(*rec); msg != "" {
		refuse(http.StatusConflict, msg)
		return
	}
	if rec.Move != nil {
		refuse(http.StatusConflict, runMovingMsg(host))
		return
	}
	// The setting lives in the default bundle only (appconfig.GetInteractive).
	on, err := appconfig.GetInteractive(ctx, s.cfg.Releases, acct.Sqid, app)
	if err != nil {
		log.Printf("console: api interactive %s/%s: read the setting: %v", acct.Sqid, app, err)
		refuse(http.StatusBadGateway, interactiveFailedMsg)
		return
	}
	if !on {
		refuse(http.StatusConflict, fmt.Sprintf(interactiveOffMsg, app, app))
		return
	}
	if rec.ImportUncommitted() {
		refuse(http.StatusConflict, runImportMsg(host))
		return
	}
	if m := rec.Interactive; m != nil && s.interactive.live(*m, s.bootID) {
		refuse(http.StatusConflict, s.interactive.busyMsg(host, *m))
		return
	}
	if s.interactive.afterChecks != nil {
		s.interactive.afterChecks()
	}
	door.rec = rec
	interactive.NewServer(func(ws *websocket.Conn) {
		s.serveInteractive(ctx, ws, door)
	}).ServeHTTP(w, r)
}

// journalUnplaced writes the journal line of a refusal the audit table
// cannot hold (no account the caller is placed in): the caller, the
// account, app and host asked for, and the status. At most one per caller
// per minute.
func (s *Server) journalUnplaced(r *http.Request, p Principal, status int) {
	caller := "an unidentified caller"
	switch {
	case p.Kind == PrincipalUser && p.Address != "":
		caller = p.Address
	case p.Kind == PrincipalService:
		caller = fmt.Sprintf("service %s (credential %s)", p.Name, p.CredentialID)
	}
	if !s.interactive.journal.allow("unplaced "+caller, time.Now()) {
		return
	}
	log.Printf("console: api interactive: refused %s on %s/%s/%s: %d", caller, r.PathValue("account"), r.PathValue("app"), r.PathValue("host"), status)
}

// statusWriter keeps the status a refusal before the upgrade answered.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

// journalOnce lets one journal line through per key per minute. Keys idle
// for a minute are dropped, so it holds only the last minute's callers.
type journalOnce struct {
	mu   sync.Mutex
	last map[string]time.Time
}

const journalEvery = time.Minute

func (j *journalOnce) allow(key string, now time.Time) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if t, ok := j.last[key]; ok && now.Sub(t) < journalEvery {
		return false
	}
	if j.last == nil {
		j.last = map[string]time.Time{}
	}
	for k, t := range j.last {
		if now.Sub(t) >= journalEvery {
			delete(j.last, k)
		}
	}
	j.last[key] = now
	return true
}

// serveInteractive is the session after the upgrade, on the CLI's
// connection, until it ends.
func (s *Server) serveInteractive(rctx context.Context, ws *websocket.Conn, d interactiveDoor) {
	// The request's unit ends here (PF-4), and nothing below reads or
	// writes under the request's context: each write is a step of its own,
	// on a context that carries no unit and no judge.
	endRequestUnit(rctx)
	h := s.interactive
	h.sessions.Add(1)
	defer h.sessions.Done()
	defer ws.Close()
	// The hijacked connection keeps the deadlines the server's ReadTimeout
	// set on it; a session outlives them.
	_ = ws.SetDeadline(time.Time{})
	ctx := context.Background()

	open, ok := receiveOpen(ws, h.openWait())
	if !ok {
		// An Open that did not pass Check is not recorded: it is unbounded.
		s.refuseSession(ws, d, interactive.Open{}, interactive.End{Detail: interactiveMalformedMsg})
		return
	}
	// The box gets the Open without Approve (passkey gate spec §7.1).
	d.approve = open.Approve != 0
	boxOpen := open
	boxOpen.Approve = 0
	sess := &hubSession{acct: d.acct.Sqid, app: d.app, host: d.host, by: d.by, account: d.acct,
		open: boxOpen, argv: open.Argv, cli: ws, attach: make(chan *boxConn), over: make(chan struct{})}
	if open.Process == release.ProcessConsole {
		argv, version, refusal := s.resolveConsole(ctx, d)
		if refusal != nil {
			s.refuseSession(ws, d, open, *refusal)
			return
		}
		sess.argv, sess.version = argv, version
	}
	inc, err := provision.Incarnation(d.rec.Account, d.rec.App, d.rec.Host, d.rec.CreatedAt)
	if err != nil {
		log.Printf("console: api interactive %s/%s/%s: incarnation: %v", d.acct.Sqid, d.app, d.host, err)
		s.refuseSession(ws, d, open, interactive.End{Detail: interactiveFailedMsg})
		return
	}
	sess.incarnation = inc
	id, err := interactive.MintID()
	var token string
	if err == nil {
		token, sess.tokenHash, err = interactive.MintToken()
	}
	if err != nil {
		log.Printf("console: api interactive %s/%s/%s: mint: %v", d.acct.Sqid, d.app, d.host, err)
		s.refuseSession(ws, d, open, interactive.End{Detail: interactiveFailedMsg})
		return
	}
	sess.id = id
	// The passkey gate (spec §7.2 steps 2 to 7): the policy, and on a gated
	// app the approval wait, the re-check and the consume, which re-read the
	// record the admission below works from.
	var refusal *interactive.End
	if d.lifetime, d.policy, refusal = s.doorPolicy(ctx, d); refusal != nil {
		s.refuseSession(ws, d, open, *refusal)
		return
	}
	pol := d.policy
	var spent *SessionApproval // the approval the gate consumed, if any
	if !d.policy.PasskeyOff {
		stop := make(chan struct{})
		defer close(stop)
		var rec *provision.Record
		var end *interactive.End
		spent, rec, pol, end = s.gateSession(ctx, ws, d, sess, stop)
		switch {
		case end != nil && end.Reason == interactive.EndCancelled:
			return // the CLI has gone: there is nobody to tell
		case end != nil:
			s.refuseSession(ws, d, open, *end)
			return
		}
		d.rec = rec
	}
	// The app's session limit as admitted (spec §7.6): the session keeps
	// it whatever the policy says later.
	sess.limit = time.Duration(pol.LimitSeconds) * time.Second
	if legGone(sess.cliLeg) {
		// A gated session's CLI went after its approval was spent: nothing
		// is admitted (passkey gate spec §7.2 step 6), and the spent
		// approval's activity row says so.
		if spent != nil {
			s.auditGoneAfterApproval(d, spent)
		}
		return
	}
	if fleet, ok := registry.FleetPlacement(d.rec.Region); ok {
		sess.fleet = fleet
	}

	// Reserved before the grant and the CAS (finding 10), so every other
	// admission on this console that reads the marker, from the moment the
	// CAS lands, finds it live. Every failure from here to activate
	// releases it.
	h.reserve(sess)
	activated := false
	defer func() {
		if !activated {
			h.release(sess.id)
		}
	}()
	err = s.lifetimesStep(ctx, true, func(sctx context.Context) error {
		// The admission's whole bound: its writes and any cleanup of them
		// (fix round 1, P2 2). The reservation and the unit are released
		// when this returns. The bound is OpenWait plus the deployment
		// store's fixed per-mutation change-index tail (bumpAfterMutation's
		// detached 2 s, shared by every console write): a mutation that
		// lands near the deadline may still spend it before returning.
		// Nothing else in the step outlives OpenWait; the serial bump runs
		// after it (fix round 2).
		sctx, cancel := context.WithTimeout(sctx, h.openWait())
		defer cancel()
		refusal = s.admitSession(sctx, sess, token)
		activated = refusal == nil
		return nil
	})
	if err != nil {
		// The gate would not admit the write (it is draining): nothing was
		// written, and the reservation is released.
		log.Printf("console: api interactive %s/%s/%s: %v", d.acct.Sqid, d.app, d.host, err)
		s.refuseSession(ws, d, open, interactive.End{Detail: interactiveFailedMsg})
		return
	}
	if refusal != nil {
		s.refuseSession(ws, d, open, *refusal)
		return
	}
	// The box's prompt pickup, best effort, as the console's other
	// post-write bumps: after the admission step has returned, so it holds
	// neither the unit nor a reservation, and outside any lifetimes unit
	// (the serial is no record). A failure is logged; boxes fall back to
	// the hourly pass.
	s.bumpSerial(ctx)
	if err := sendSessionJSON(ws, interactive.KindStatus, interactive.Status{State: interactive.StateWaiting}); err != nil {
		s.endSession(ws, sess, interactive.End{Reason: interactive.EndCancelled})
		return
	}
	s.awaitBox(ws, sess)
}

// receiveOpen reads the CLI's first frame within wait (OpenWait): an Open
// whose normalized form passes Check, returned as the CLI sent it. The read
// deadline is cleared after it: a waiting session may be idle for its whole
// pickup window.
func receiveOpen(ws *websocket.Conn, wait time.Duration) (interactive.Open, bool) {
	_ = ws.SetReadDeadline(time.Now().Add(wait))
	kind, payload, err := interactive.Receive(ws)
	if err != nil || kind != interactive.KindOpen {
		return interactive.Open{}, false
	}
	var o interactive.Open
	if err := json.Unmarshal(payload, &o); err != nil || o.Normalized().Check() != nil {
		return interactive.Open{}, false
	}
	_ = ws.SetReadDeadline(time.Time{})
	return o, true
}

// resolveConsole is the console process's command: the processes entry of
// the manifest of the version the record's channel serves. It is used only
// for the audit row and this check; the box gets the Open as sent.
func (s *Server) resolveConsole(ctx context.Context, d interactiveDoor) ([]string, string, *interactive.End) {
	ctx, cancel := context.WithTimeout(ctx, s.interactive.openWait())
	defer cancel()
	none := &interactive.End{Detail: fmt.Sprintf(interactiveNoConsoleMsg, d.host, d.app, d.host)}
	failed := &interactive.End{Detail: interactiveFailedMsg}
	if d.rec.Channel == "" {
		return nil, "", none
	}
	ptr, err := release.Channel(ctx, s.cfg.Releases, s.cfg.ReleasePub, d.acct.Sqid, d.app, d.rec.Channel)
	switch {
	case errors.Is(err, os.ErrNotExist) || err == nil && ptr == nil:
		return nil, "", none
	case err != nil:
		log.Printf("console: api interactive %s/%s/%s: channel %s: %v", d.acct.Sqid, d.app, d.host, d.rec.Channel, err)
		return nil, "", failed
	}
	m, err := release.GetManifest(ctx, s.cfg.Releases, d.acct.Sqid, d.app, ptr.Version)
	if err != nil {
		log.Printf("console: api interactive %s/%s/%s: manifest %s: %v", d.acct.Sqid, d.app, d.host, ptr.Version, err)
		return nil, "", failed
	}
	p, ok := m.Processes[release.ProcessConsole]
	if !ok || len(p.Command) == 0 {
		return nil, "", none
	}
	return p.Command, ptr.Version, nil
}

// admitSession is the admission's write step (steps 4 to 6): the signed
// grant, the record CAS, activate and the interactive-start row. The serial
// bump comes after the step (serveInteractive). A refusal is the End to send, with the grant
// deleted and nothing else left behind.
func (s *Server) admitSession(ctx context.Context, sess *hubSession, token string) *interactive.End {
	h := s.interactive
	now := time.Now().UTC()
	sess.pickupBy = now.Add(h.window())
	g := interactive.Grant{V: 1, ID: sess.id, Account: sess.acct, App: sess.app, Host: sess.host,
		Incarnation: sess.incarnation, Attach: interactive.AttachURL(s.cfg.Origin, sess.id), Token: token,
		By: sess.by, IssuedAt: now, PickupBy: sess.pickupBy}
	failed := &interactive.End{Detail: interactiveFailedMsg}
	wire, err := interactive.SignGrant(s.cfg.Key, g)
	if err != nil {
		log.Printf("console: api interactive %s/%s/%s: sign the grant: %v", sess.acct, sess.app, sess.host, err)
		return failed
	}
	if err := s.putGrant(ctx, sess, wire); err != nil {
		log.Printf("console: api interactive %s/%s/%s: write the grant %s: %v", sess.acct, sess.app, sess.host, sess.id, err)
		s.cleanupGrant(ctx, sess) // the write may have landed
		return failed
	}
	admit := provision.InteractiveAdmit(provision.InteractiveAdmission{ID: sess.id, By: sess.by, Console: s.bootID, PickupBy: sess.pickupBy,
		Live: func(st provision.InteractiveState) bool { return h.live(st, s.bootID) }})
	// replaced is the dead marker the landing write replaced, if any: the
	// marker on the read the write was made from. A retry that finds this
	// admission's own marker (a lost response) keeps the first read's.
	var replaced *provision.InteractiveState
	_, err = provision.SetRecordInteractive(ctx, s.cfg.Releases, sess.acct, sess.app, sess.host, func(rec *provision.Record) error {
		switch m := rec.Interactive; {
		case m == nil:
			replaced = nil
		case m.ID != sess.id:
			old := *m
			replaced = &old
		}
		return admit(rec)
	})
	// updateRecord's retry after a lost response finds this admission's own
	// marker, live because the id is reserved: that is the admission.
	var open *provision.InteractiveOpenError
	if errors.As(err, &open) && open.State.ID == sess.id {
		err = nil
	}
	if err != nil {
		// A failure whose outcome is unknown may have landed the marker; with
		// the id released it is dead (not live), so the next admission
		// replaces it and the sweep clears it. The dead marker this write may
		// have replaced is then gone from every later read: its end row is
		// owed now (fix round 2), and waits for the sweep, which writes it
		// once whether or not this write landed.
		if m := replaced; m != nil {
			h.pendRow(replacedSession(sess, *m), interactive.End{Reason: interactive.EndLost, Ended: time.Now().UTC()})
		}
		s.cleanupGrant(ctx, sess)
		return admissionRefusal(err, sess, h.busyMsg)
	}
	if h.afterAdmit != nil {
		h.afterAdmit(sess.id)
	}
	if !h.activate(sess.id) {
		// Unreachable: only this goroutine releases or ends its id.
		log.Printf("console: api interactive %s/%s/%s: %s was not reserved at activation", sess.acct, sess.app, sess.host, sess.id)
	}
	if m := replaced; m != nil && !h.owns(m.ID) {
		// The replaced session's end row (fix round 1, P2 3): lost, unless
		// it has one. A session this hub still owns writes its own. A check
		// that fails leaves the row to the sweep (fix round 2).
		e := interactive.End{Reason: interactive.EndLost, Ended: time.Now().UTC()}
		if err := s.auditInteractiveEnd(sess.account, sess.app, sess.host, m.By, m.ID, e); err != nil {
			log.Printf("console: api interactive %s/%s/%s: the replaced session %s waits for the sweep: %v", sess.acct, sess.app, sess.host, m.ID, err)
			h.pendRow(replacedSession(sess, *m), e)
		}
	}
	s.auditActivity(sess.account, sess.app, sess.by, Activity{Action: "interactive-start", TargetType: "instance", Target: sess.host,
		Detail: interactiveStartDetail(sess)})
	return nil
}

// busyMsg is the refusal for an instance whose live marker m holds it: who
// opened it and, for a session this hub holds, when and how long ago
// (#1678). A marker the hub holds no since for keeps the shorter sentence.
func (h *interactiveHub) busyMsg(host string, m provision.InteractiveState) string {
	if since, ok := h.sinceOf(m.ID); ok {
		return fmt.Sprintf(interactiveBusySinceMsg, host, m.By, interactive.SinceText(since, h.now()))
	}
	return fmt.Sprintf(interactiveBusyMsg, host, m.By)
}

// replacedSession is the session the dead marker m names, on sess's
// instance: what its end row needs.
func replacedSession(sess *hubSession, m provision.InteractiveState) *hubSession {
	return &hubSession{id: m.ID, acct: sess.acct, app: sess.app, host: sess.host, by: m.By, account: sess.account, pickupBy: m.PickupBy}
}

// admissionRefusal is the End for a record CAS that did not admit.
func admissionRefusal(err error, sess *hubSession, busy func(host string, m provision.InteractiveState) string) *interactive.End {
	var open *provision.InteractiveOpenError
	switch {
	case errors.As(err, &open):
		return &interactive.End{Refused: interactive.RefusedBusy, Detail: busy(sess.host, open.State)}
	case errors.Is(err, provision.ErrRunMoving):
		return &interactive.End{Detail: runMovingMsg(sess.host)}
	case errors.Is(err, provision.ErrRunImport):
		return &interactive.End{Refused: runs.RefusedImport, Detail: runImportMsg(sess.host)}
	case errors.Is(err, os.ErrNotExist):
		return &interactive.End{Detail: fmt.Sprintf("%s is not an instance of %s", sess.host, sess.app)}
	}
	log.Printf("console: api interactive %s/%s/%s: admit %s: %v", sess.acct, sess.app, sess.host, sess.id, err)
	return &interactive.End{Detail: interactiveFailedMsg}
}

// awaitBox holds the waiting session until a box attaches, its pickup
// window closes or its CLI goes. Receive is the connection's only reader, on
// its own goroutine, for the whole session: the approval wait's on a gated
// app (passkey gate spec §7.2 step 6, its read deadline refreshed on every
// frame), else one started here with no read deadline until the splice sets
// one. When a box attaches, the splice takes its frames (sess.cliLeg), and
// no second reader ever runs. Any error from it ends the connection. Until
// a box attaches there is no terminal: the reader offers each keepalive,
// which is answered here, and drops any other frame (readCLI).
func (s *Server) awaitBox(ws *websocket.Conn, sess *hubSession) {
	stop := make(chan struct{})
	defer close(stop)
	if sess.cliLeg == nil {
		sess.cliLeg = readCLI(ws, 0, stop)
	}
	alive, gone := sess.cliLeg.alive, sess.cliLeg.gone
	pickup := time.NewTimer(time.Until(sess.pickupBy))
	defer pickup.Stop()
	for {
		select {
		case box := <-sess.attach:
			pickup.Stop()
			s.endSession(ws, sess, s.interactive.splice(context.Background(), sess, box))
			return
		case <-alive:
			if err := sendSession(ws, interactive.KindAlive, nil); err != nil {
				s.endSession(ws, sess, interactive.End{Reason: interactive.EndCancelled})
				return
			}
		case <-gone:
			s.endSession(ws, sess, interactive.End{Reason: interactive.EndCancelled})
			return
		case <-pickup.C:
			s.endSession(ws, sess, interactive.End{Reason: interactive.EndExpired})
			return
		}
	}
}

// endSession ends an admitted session: the CLI gets its End at once, the
// hub takes the id out of the live set, and the end's writes run as their
// own write step. If the gate refuses that step (draining), or its record
// write fails, the id waits in endPending and the sweep finishes it.
func (s *Server) endSession(ws *websocket.Conn, sess *hubSession, e interactive.End) {
	if e.Ended.IsZero() {
		e.Ended = time.Now().UTC()
	}
	_ = sendSessionJSON(ws, interactive.KindEnd, e)
	ws.Close()
	h := s.interactive
	h.end(sess.id)
	err := s.lifetimesStep(context.Background(), true, func(ctx context.Context) error {
		ctx, cancel := context.WithTimeout(ctx, interactiveEndTimeout)
		defer cancel()
		if h.beforeEndWrites != nil {
			h.beforeEndWrites(sess.id)
		}
		return s.endWrites(ctx, sess, e)
	})
	if err != nil {
		log.Printf("console: api interactive %s/%s/%s: end %s (%s) waits for the sweep: %v", sess.acct, sess.app, sess.host, sess.id, e.Reason, err)
		h.pend(sess, e)
		return
	}
	h.endDone(sess)
}

// endWrites are an end's writes: the marker cleared (InteractiveClear: a
// marker already gone, or replaced by a newer session, is left as it is),
// the grant deleted, then the interactive-end row. A failed write is
// returned before the row, so the end stays pending and a retry repeats
// what is left (an absent marker and an absent grant are each done): the
// row is written once, after every write has landed.
func (s *Server) endWrites(ctx context.Context, sess *hubSession, e interactive.End) error {
	_, err := provision.SetRecordInteractive(ctx, s.cfg.Releases, sess.acct, sess.app, sess.host, provision.InteractiveClear(sess.id))
	if err != nil && !errors.Is(err, provision.ErrInteractiveConflict) && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if err := s.deleteGrant(ctx, sess); err != nil {
		return err
	}
	return s.auditInteractiveEndAt(sess.account, sess.app, sess.host, sess.by, sess.id, e, sess.endAttached)
}

// auditInteractiveEnd writes session id's interactive-end row unless one
// exists already: one terminal row per session, whoever ends it (fix round
// 1, P2 3). The check reads the audit table itself, not the hub, and the
// check and the insert run under the hub's endRows lock, so the end step,
// the sweep and an admission replacing a dead marker never both write.
func (s *Server) auditInteractiveEnd(acct *Account, app, host, by, id string, e interactive.End) error {
	return s.auditInteractiveEndAt(acct, app, host, by, id, e, time.Time{})
}

// auditInteractiveEndAt is auditInteractiveEnd for a session whose end row
// records, apart from the End, when its box attached (interactiveEndDetailAt;
// zero for none).
func (s *Server) auditInteractiveEndAt(acct *Account, app, host, by, id string, e interactive.End, attached time.Time) error {
	h := s.interactive
	h.endRows.Lock()
	defer h.endRows.Unlock()
	var done bool
	var err error
	if h.endRowCheck != nil {
		err = h.endRowCheck(id)
	}
	if err == nil {
		done, err = s.store.InteractiveEndRecorded(acct.ID, app, id)
	}
	if err != nil {
		return fmt.Errorf("check the end row of %s: %w", id, err)
	}
	if !done {
		s.auditActivity(acct, app, by, Activity{Action: "interactive-end", TargetType: "instance", Target: host,
			Detail: interactiveEndDetailAt(id, e, attached)})
	}
	return nil
}

// finishPendingInteractiveEnds makes the writes of every end that did not
// finish, under the sweep pass's own unit and bound, ends each that lands,
// and prunes the ended ids whose pickup window passed by now.
func (s *Server) finishPendingInteractiveEnds(ctx context.Context, now time.Time) {
	if s.interactive == nil {
		return
	}
	for _, w := range s.interactive.pending() {
		var err error
		switch {
		case w.grantOnly:
			err = s.deleteGrant(ctx, w.sess)
		case w.rowOnly:
			err = s.auditInteractiveEnd(w.sess.account, w.sess.app, w.sess.host, w.sess.by, w.sess.id, w.end)
		default:
			err = s.endWrites(ctx, w.sess, w.end)
		}
		if err != nil {
			log.Printf("console: run sweep: interactive end %s/%s/%s %s: %v", w.sess.acct, w.sess.app, w.sess.host, w.sess.id, err)
			jobFailed(ctx, fmt.Errorf("run sweep: interactive end %s: %w", w.sess.id, err))
			continue
		}
		s.interactive.finished(w.sess.id)
	}
	s.interactive.prune(now)
}

// putGrant writes a session's signed grant to its GrantKey: an object
// under the app's interactive/ prefix, never a record.
func (s *Server) putGrant(ctx context.Context, sess *hubSession, wire []byte) error {
	_, err := s.cfg.Releases.Put(ctx, interactive.GrantKey(sess.acct, sess.app, sess.id), wire, "")
	return err
}

// cleanupGrant deletes a refused admission's grant within the admission's
// own deadline (ctx). One it cannot delete in time waits for the sweep, so
// the reservation and the unit are never held past OpenWait for it.
func (s *Server) cleanupGrant(ctx context.Context, sess *hubSession) {
	if err := s.deleteGrant(ctx, sess); err != nil {
		log.Printf("console: api interactive %s/%s/%s: the grant %s waits for the sweep: %v", sess.acct, sess.app, sess.host, sess.id, err)
		s.interactive.pendGrant(sess)
	}
}

// deleteGrant deletes a session's grant under ctx; an absent grant is
// deleted already.
func (s *Server) deleteGrant(ctx context.Context, sess *hubSession) error {
	err := s.cfg.Releases.Delete(ctx, interactive.GrantKey(sess.acct, sess.app, sess.id))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// refuseSession ends a session that was never admitted with End refused,
// and writes its interactive-refused row: o is the Open as the CLI sent it
// (zero when none passed Check).
func (s *Server) refuseSession(ws *websocket.Conn, d interactiveDoor, o interactive.Open, e interactive.End) {
	s.auditInteractiveRefused(d, o, 0, e.Refused, e.Detail)
	e.Reason, e.Ended = interactive.EndRefused, time.Now().UTC()
	_ = sendSessionJSON(ws, interactive.KindEnd, e)
}

// auditInteractiveRefused writes a refused attempt's one interactive-refused
// row (Paul's ruling, 2026-10-31), in the console's own database: no store
// request. Its detail is what was asked for (the Open's argv, or its process
// for carlos console; nothing before the upgrade, when no Open has come),
// the HTTP status of a refusal before the upgrade, the End's refusal code
// after it, and the sentence the CLI got.
func (s *Server) auditInteractiveRefused(d interactiveDoor, o interactive.Open, status int, refused, sentence string) {
	raw, _ := json.Marshal(struct {
		Argv    []string `json:"argv,omitempty"`
		Process string   `json:"process,omitempty"`
		Status  int      `json:"status,omitempty"`
		Refused string   `json:"refused,omitempty"`
		Detail  string   `json:"detail"`
	}{o.Argv, o.Process, status, refused, sentence})
	s.auditActivity(d.acct, d.app, d.by, Activity{Action: "interactive-refused", TargetType: "instance", Target: d.host, Detail: string(raw)})
}

func sendSession(ws *websocket.Conn, kind byte, payload []byte) error {
	_ = ws.SetWriteDeadline(time.Now().Add(interactiveSendWait))
	return interactive.Send(ws, kind, payload)
}

func sendSessionJSON(ws *websocket.Conn, kind byte, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return sendSession(ws, kind, b)
}

// interactiveStartDetail is the interactive-start row's detail: the session
// id, the command it runs, the process when it is the console, and the
// release that process resolved from.
//
// A session that spent a passkey approval adds it (passkey gate spec §8):
// the approval's id hash, who approved and their gestures' times, and the
// second owner's when there was one.
func interactiveStartDetail(sess *hubSession) string {
	var a SessionApproval
	if sess.approval != nil {
		a = *sess.approval
	}
	raw, _ := json.Marshal(struct {
		ID               string    `json:"id"`
		Argv             []string  `json:"argv"`
		Process          string    `json:"process,omitempty"`
		Version          string    `json:"version,omitempty"`
		Approval         string    `json:"approval,omitempty"`
		ApprovedBy       string    `json:"approved_by,omitempty"`
		ApprovedAuthTime time.Time `json:"approved_auth_time,omitzero"`
		OwnerBy          string    `json:"owner_by,omitempty"`
		OwnerAuthTime    time.Time `json:"owner_auth_time,omitzero"`
	}{sess.id, sess.argv, sess.open.Process, sess.version, a.IDHash, a.ApprovedBy, a.ApprovedAuthTime.UTC(), a.OwnerBy, a.OwnerAuthTime.UTC()})
	return string(raw)
}

// interactiveEndDetail is the interactive-end row's detail. Detail keeps
// the box's own words for an interrupted end ("the instance was
// restarted"), which the Activity sentence shows.
func interactiveEndDetail(id string, e interactive.End) string {
	return interactiveEndDetailAt(id, e, time.Time{})
}

// interactiveEndDetailAt is interactiveEndDetail with attached, when not
// zero: when the box attached, recorded for a session ended at its app's
// limit whose box sent no End in time, so Started stays unknown rather than
// standing in for a process start the console never observed (passkey gate
// spec §7.6).
func interactiveEndDetailAt(id string, e interactive.End, attached time.Time) string {
	raw, _ := json.Marshal(struct {
		ID       string    `json:"id"`
		Reason   string    `json:"reason"`
		Refused  string    `json:"refused,omitempty"`
		Detail   string    `json:"detail,omitempty"`
		Exit     int       `json:"exit"`
		Started  time.Time `json:"started,omitzero"`
		Ended    time.Time `json:"ended"`
		Box      string    `json:"box,omitempty"`
		Attached time.Time `json:"attached,omitzero"`
	}{id, e.Reason, e.Refused, e.Detail, e.Exit, e.Started, e.Ended, e.Box, attached})
	return string(raw)
}
