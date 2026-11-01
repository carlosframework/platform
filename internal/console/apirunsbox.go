// The console's run door (rootfs apps Plan 6 Task 16, Paul's ruling R7): GET
// /api/box/runs/{id}, a WebSocket. A fleet box cannot make a run's bucket
// writes (the store door refuses them, Plan 3 D4), so a run on an instance
// placed on a fleet is carried over this door instead: the run's admission
// signs a grant (interactive.KindRun, at RunGrantKey) and registers the run
// here; the box that owns the instance verifies the grant and dials; and
// the console makes every write the box would have made, through the same
// record transitions: the pickup, each output chunk, result.json and the
// finish. The CLI, request.json, the record's ActiveRun and the output the
// CLI polls are unchanged.
//
// GATE: Task 11's box door rules. The run's own token from its grant
// (X-Carlos-Session-Token, checked against the hash the console keeps, in
// constant time) and a fleet identity of the run's fleet, in a fleet the
// run's account owns (fleetIdentityOK); every refusal is the same
// http.NotFound, a second box is 409, a host-claim console 409 RFS-6-C35.
//
// LIFETIMES (PF-4): the door is in lifetimesExempt, so the connection, open
// as long as the run, holds no unit. Each record step is its own
// lifetimesStep: the pickup CAS with its read-back, and the finish CAS (the
// box's, or rule 5's lost-run finish). Chunks and result.json are runs/
// objects, not record work: they take no unit and go on while the gate
// drains. A pickup the draining gate refuses is answered RunPicked
// {not-picked, cutover}: the run cannot be picked before its pickup
// deadline, so the box forgets it and the run expires.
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
	"time"

	"golang.org/x/net/websocket"

	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/runs"
)

// runRelayGrace is how long past a picked run's deadline the console keeps
// its relay: the box's stop (runStopBound, 3 minutes) and its output grace
// fit inside it. Past it the run ends as lost.
const runRelayGrace = 10 * time.Minute

// runRelayWriteBound bounds the retries of one chunk's Put and of
// result.json; a write that will not land ends the relay as lost.
const runRelayWriteBound = 2 * time.Minute

// runRelayHub is this console process's fleet runs: each admitted one that
// waits for its box, or is carried by it. Nothing here is persisted: a run
// whose console restarted before its box dialed is refused at the door
// (404) and expires, as a session does.
type runRelayHub struct {
	mu   sync.Mutex
	byID map[string]*runRelay
	// relays counts the relay goroutines running, so a test can wait for
	// every relay's writes.
	relays sync.WaitGroup

	// Test seams, nil or zero in production. boxRegistry replaces the
	// door's openRegistry; openWait, alive and lostAfter replace
	// interactive.OpenWait, KeepaliveEvery and KeepaliveLost; grace
	// replaces runRelayGrace; afterHello runs once a hello passed its
	// checks, before the pickup; now replaces time.Now for the grant's
	// pickup window (the door's claim and the pickup's own check).
	now         func() time.Time
	boxRegistry func() (consoleRegistry, error)
	openWait    time.Duration
	alive       time.Duration
	lostAfter   time.Duration
	grace       time.Duration
	afterHello  func(id string)
}

// runRelay is one fleet run this console admitted.
type runRelay struct {
	id, acct, app, host, fleet string
	tokenHash                  [32]byte
	pickupBy                   time.Time
	// attached is set, under the hub's lock, once a box door has passed
	// every check for this run: a second box is 409.
	attached bool
}

func newRunRelayHub() *runRelayHub { return &runRelayHub{byID: map[string]*runRelay{}} }

func (h *runRelayHub) clock() time.Time {
	if h.now != nil {
		return h.now()
	}
	return time.Now()
}

func (h *runRelayHub) add(rel *runRelay) {
	h.mu.Lock()
	h.byID[rel.id] = rel
	h.mu.Unlock()
}

// drop forgets id.
func (h *runRelayHub) drop(id string) {
	h.mu.Lock()
	delete(h.byID, id)
	h.mu.Unlock()
}

func (h *runRelayHub) lookup(id string) *runRelay {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.byID[id]
}

// claim takes an unattached run for a box within its grant's pickup window
// (R1 P1): false for any other id, and for one whose window has passed by
// now.
func (h *runRelayHub) claim(id string, now time.Time) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	rel, ok := h.byID[id]
	if !ok || rel.attached || now.After(rel.pickupBy) {
		return false
	}
	rel.attached = true
	return true
}

// unclaim gives up a claim whose upgrade failed.
func (h *runRelayHub) unclaim(id string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if rel, ok := h.byID[id]; ok {
		rel.attached = false
	}
}

// prune forgets every run no box attached to by its pickup deadline: the
// sweep expires it (runsweep.go), and the door refuses it from now on.
func (h *runRelayHub) prune(now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for id, rel := range h.byID {
		if !rel.attached && now.After(rel.pickupBy) {
			delete(h.byID, id)
		}
	}
}

func (h *runRelayHub) registry(path string) (consoleRegistry, error) {
	if h.boxRegistry != nil {
		return h.boxRegistry()
	}
	return openRegistry(path)
}

func pick(seam, def time.Duration) time.Duration {
	if seam > 0 {
		return seam
	}
	return def
}

// issueRunGrant signs and writes the grant of a fleet run req, after its
// request.json and before the record names it (so a box that sees the run
// sees its grant), and registers the run for its box. It needs the
// release signing key: without it no box could verify a grant.
func (s *Server) issueRunGrant(ctx context.Context, req runs.Request, fleet string) error {
	if s.cfg.Key == nil {
		return errors.New("no release signing key: a fleet run's grant cannot be signed")
	}
	token, hash, err := interactive.MintToken()
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	g := interactive.Grant{V: 1, Kind: interactive.KindRun, ID: req.ID, Account: req.Account, App: req.App, Host: req.Host,
		Incarnation: req.Incarnation, Attach: interactive.RunAttachURL(s.cfg.Origin, req.ID), Token: token,
		By: req.By, IssuedAt: now, PickupBy: now.Add(runs.PickupWindow)}
	wire, err := interactive.SignGrant(s.cfg.Key, g)
	if err != nil {
		return err
	}
	s.runRelays.add(&runRelay{id: req.ID, acct: req.Account, app: req.App, host: req.Host, fleet: fleet,
		tokenHash: hash, pickupBy: g.PickupBy})
	if err := s.putRunGrant(ctx, req, wire); err != nil {
		s.runRelays.drop(req.ID)
		return err
	}
	return nil
}

// putRunGrant writes a fleet run's signed grant, create-only, into the run's
// own directory: runs/ is a data prefix, so it bumps no index, and the run
// sweep's delete of the run takes it with the rest.
func (s *Server) putRunGrant(ctx context.Context, req runs.Request, wire []byte) error {
	_, err := s.cfg.Releases.Put(ctx, interactive.RunGrantKey(req.Account, req.App, req.ID), wire, "")
	return err
}

// handleBoxRun is the run door. Before the upgrade, in order: a host-claim
// console (409 RFS-6-C35); an id that is not a run id, not a fleet run this
// console is waiting on, a run past its grant's pickup window (an expired
// token replayed gets nothing), a wrong run token, or a box without its
// fleet's identity (404, all the same); a run a box already took (409). Then the
// WebSocket, at RunMaxFrame, carried by relayRun until the run ends.
func (s *Server) handleBoxRun(w http.ResponseWriter, r *http.Request) {
	if s.cfg.HostClaim {
		jsonError(w, http.StatusConflict, claimInteractiveUnsupportedMsg)
		return
	}
	h := s.runRelays
	id := r.PathValue("id")
	if !runs.ValidID(id) {
		http.NotFound(w, r)
		return
	}
	rel := h.lookup(id)
	now := h.clock()
	if rel == nil || now.After(rel.pickupBy) || !interactive.TokenMatches(r.Header.Get(interactive.HeaderToken), rel.tokenHash) {
		http.NotFound(w, r)
		return
	}
	name := r.Header.Get("Carlos-Tunnel-Name")
	token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	reg, err := h.registry(s.cfg.Registry)
	if !bearer || err != nil || !fleetIdentityOK(reg, name, token, rel.fleet, rel.acct) {
		http.NotFound(w, r)
		return
	}
	_, label, _ := strings.Cut(name, "/")
	if !h.claim(id, now) {
		if rel := h.lookup(id); rel == nil || now.After(rel.pickupBy) {
			http.NotFound(w, r)
			return
		}
		http.Error(w, http.StatusText(http.StatusConflict), http.StatusConflict)
		return
	}
	upgraded := false
	h.relays.Add(1)
	defer h.relays.Done()
	interactive.NewServer(func(ws *websocket.Conn) {
		upgraded = true
		// A run's chunk is one frame (finding 11); the hijacked connection
		// keeps the server's ReadTimeout deadlines until cleared.
		ws.MaxPayloadBytes = interactive.RunMaxFrame
		_ = ws.SetDeadline(time.Time{})
		box := &boxConn{ws: ws, box: label, done: make(chan struct{})}
		defer h.drop(id)
		// The relay's own context: no unit and no judge (each record step
		// is a lifetimesStep of its own), and no deadline from the request.
		s.relayRun(context.Background(), rel, box)
	}).ServeHTTP(w, r)
	if !upgraded {
		h.unclaim(id)
	}
}

// relayConn is the console's end of one run connection: one writer at a
// time, each send bounded by the keepalive's loss.
type relayConn struct {
	ws   *websocket.Conn
	lost time.Duration
	mu   sync.Mutex
}

func (c *relayConn) send(kind byte, v any) error {
	var raw []byte
	if v != nil {
		var err error
		if raw, err = json.Marshal(v); err != nil {
			return err
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	_ = c.ws.SetWriteDeadline(time.Now().Add(c.lost))
	return interactive.SendFrame(c.ws, kind, raw, interactive.RunMaxFrame)
}

// relayRun carries one run for its box (Task 16 rules, finding 12): the
// hello, the pickup as the box would make it, then each chunk and the
// result, and the finish transition under the hello's box and boot. A box
// connection that drops after a landed pickup and before its End ends the
// run here as lost (rule 5), so it does not wait for runs.LostAfter.
func (s *Server) relayRun(ctx context.Context, rel *runRelay, box *boxConn) {
	h := s.runRelays
	defer close(box.done)
	defer box.ws.Close()
	lost := pick(h.lostAfter, interactive.KeepaliveLost)
	conn := &relayConn{ws: box.ws, lost: lost}
	hello, ok := receiveRunHello(box.ws, rel.id, pick(h.openWait, interactive.OpenWait))
	if !ok {
		log.Printf("console: run door %s/%s/%s %s: the box's hello was not this run's; closed", rel.acct, rel.app, rel.host, rel.id)
		return
	}
	if h.afterHello != nil {
		h.afterHello(rel.id)
	}
	deadline, why, err := s.relayPickup(ctx, rel, hello)
	if err != nil {
		log.Printf("console: run door %s/%s/%s %s: not picked for %s/%s: %v", rel.acct, rel.app, rel.host, rel.id, hello.Box, box.box, err)
		_ = conn.send(interactive.KindStatus, interactive.RunPicked{State: interactive.RunStateNotPicked, Why: why})
		return
	}
	if err := conn.send(interactive.KindStatus, interactive.RunPicked{State: interactive.RunStatePicked, Box: hello.Box, Boot: hello.Boot, Deadline: deadline}); err != nil {
		s.relayLost(ctx, rel, hello, 0)
		return
	}
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		t := time.NewTicker(pick(h.alive, interactive.KeepaliveEvery))
		defer t.Stop()
		for {
			select {
			case <-t.C:
				if conn.send(interactive.KindAlive, nil) != nil {
					return
				}
			case <-stop:
				return
			}
		}
	}()
	limit := deadline.Add(pick(h.grace, runRelayGrace))
	var last int64
	for {
		readBy := time.Now().Add(lost)
		if limit.Before(readBy) {
			readBy = limit
		}
		_ = box.ws.SetReadDeadline(readBy)
		kind, payload, err := interactive.Receive(box.ws)
		if err != nil {
			s.relayLost(ctx, rel, hello, last)
			return
		}
		switch kind {
		case interactive.KindData:
			seq, stream, body, perr := interactive.ParseRunChunk(payload)
			if perr != nil || int64(seq) != last+1 {
				log.Printf("console: run door %s %s: a chunk out of shape or order (seq %d after %d); the run is lost", rel.host, rel.id, seq, last)
				s.relayLost(ctx, rel, hello, last)
				return
			}
			if err := s.relayChunk(ctx, rel, int64(seq), stream, body); err != nil {
				log.Printf("console: run door %s %s: chunk %d: %v; the run is lost", rel.host, rel.id, seq, err)
				s.relayLost(ctx, rel, hello, last)
				return
			}
			last = int64(seq)
		case interactive.KindEnd:
			var res runs.Result
			if json.Unmarshal(payload, &res) != nil {
				s.relayLost(ctx, rel, hello, last)
				return
			}
			s.relayEnd(ctx, rel, hello, conn, res, last)
			return
		}
	}
}

// receiveRunHello reads the box's first frame within wait: a RunHello for
// run id, with a box and a boot of 1 to 128 bytes.
func receiveRunHello(ws *websocket.Conn, id string, wait time.Duration) (interactive.RunHello, bool) {
	_ = ws.SetReadDeadline(time.Now().Add(wait))
	kind, payload, err := interactive.Receive(ws)
	var hello interactive.RunHello
	if err != nil || kind != interactive.KindOpen || json.Unmarshal(payload, &hello) != nil {
		return hello, false
	}
	short := func(v string) bool { return v != "" && len(v) <= interactive.MaxRunHelloField }
	if hello.Schema != 1 || hello.Run != id || !short(hello.Box) || !short(hello.Boot) {
		return hello, false
	}
	return hello, true
}

// relayPickup is the pickup the box would make: request.json read for the
// run's timeout, then, as one write step, RunPick under the hello's box and
// agent boot, and on an error the record read back with pickedAnyway's rule
// (a CAS that landed can answer an error). why is RunNotPickedCutover when
// the draining gate refused the step. The pick refuses a run past its
// pickup deadline, the record's or the grant's, inside the mutation (R1
// P1): a box that attached in time but whose pickup lands late picks
// nothing, and the run expires as any queued run does.
func (s *Server) relayPickup(ctx context.Context, rel *runRelay, hello interactive.RunHello) (time.Time, string, error) {
	rctx, cancel := runWriteCtx(ctx)
	defer cancel()
	req, err := runs.ReadRequest(rctx, s.cfg.Releases, rel.acct, rel.app, rel.id)
	if err != nil {
		return time.Time{}, "", fmt.Errorf("read request.json: %w", err)
	}
	if err := runs.CheckTimeout(req.Timeout()); err != nil {
		return time.Time{}, "", err
	}
	h := s.runRelays
	deadline := h.clock().UTC().Add(req.Timeout())
	err = s.lifetimesStep(rctx, true, func(sctx context.Context) error {
		_, err := provision.SetRecordRun(sctx, s.cfg.Releases, rel.acct, rel.app, rel.host, provision.RunPickBefore(rel.id, hello.Box, hello.Boot, deadline, rel.pickupBy, h.clock))
		if err == nil {
			return nil
		}
		cur, _, rerr := s.readRecord(sctx, rel.acct, rel.app, rel.host)
		if rerr == nil && relayPicked(cur, rel.id, hello) {
			deadline = cur.ActiveRun.Deadline
			return nil
		}
		return err
	})
	if errors.Is(err, errLifetimesRefused) && s.cutover.current() == cutoverDraining {
		return time.Time{}, interactive.RunNotPickedCutover, err
	}
	return deadline, "", err
}

// relayPicked is pickedAnyway's rule: the record names run id as picked (or
// cancelling) by the hello's box under its boot.
func relayPicked(rec *provision.Record, id string, hello interactive.RunHello) bool {
	r := rec.ActiveRun
	return r != nil && r.ID == id && r.Box == hello.Box && r.BootID == hello.Boot &&
		(r.State == provision.RunPicked || r.State == provision.RunCancel)
}

// relayChunk stores one chunk as the box's chunker would: a create-only Put
// of its ChunkKey, retried until it lands (an earlier attempt that landed
// answers a conflict) or runRelayWriteBound passes. Not record work: no
// unit.
func (s *Server) relayChunk(ctx context.Context, rel *runRelay, seq int64, stream string, body []byte) error {
	return relayUntilLanded(ctx, func(ctx context.Context) error {
		_, err := s.cfg.Releases.Put(ctx, runs.ChunkKey(rel.acct, rel.app, rel.id, seq, stream), body, "")
		if errors.Is(err, release.ErrCASConflict) {
			return nil
		}
		return err
	})
}

// relayEnd is the box's End: result.json as the box sent it, with the box
// the hello named and the last seq the console stored, then the console's
// End to the box (the result landed), then the finish.
func (s *Server) relayEnd(ctx context.Context, rel *runRelay, hello interactive.RunHello, conn *relayConn, res runs.Result, last int64) {
	if res.LastSeq != last {
		log.Printf("console: run door %s %s: the box's result names chunk %d, the console stored %d; the stored count stands", rel.host, rel.id, res.LastSeq, last)
	}
	res.Box, res.LastSeq = hello.Box, last
	if res.Ended.IsZero() {
		res.Ended = time.Now().UTC()
	}
	if err := relayUntilLanded(ctx, func(ctx context.Context) error {
		return runs.WriteResult(ctx, s.cfg.Releases, rel.acct, rel.app, rel.id, res)
	}); err != nil {
		// The run stays picked: the sweep ends it as lost with a result of
		// its own, so it is never done without one.
		log.Printf("console: run door %s %s: result: %v", rel.host, rel.id, err)
		return
	}
	_ = conn.send(interactive.KindEnd, res)
	s.relayFinish(ctx, rel, hello)
}

// relayLost is rule 5: a picked run whose box connection dropped before its
// End. The result says lost, with the last chunk the console stored, and
// the finish is the hello's. result.json is create-only, so a result
// already there stands.
func (s *Server) relayLost(ctx context.Context, rel *runRelay, hello interactive.RunHello, last int64) {
	res := runs.Result{Interrupted: runs.InterruptedLost, Box: hello.Box, LastSeq: last, Ended: time.Now().UTC()}
	if err := relayUntilLanded(ctx, func(ctx context.Context) error {
		return runs.WriteResult(ctx, s.cfg.Releases, rel.acct, rel.app, rel.id, res)
	}); err != nil {
		log.Printf("console: run door %s %s: lost result: %v", rel.host, rel.id, err)
		return
	}
	log.Printf("console: run door %s %s: the box's connection dropped; the run ended as lost after chunk %d", rel.host, rel.id, last)
	s.relayFinish(ctx, rel, hello)
}

// relayFinish is the done transition under the hello's box and boot
// (runFinishOurs's rule), each attempt its own write step. A step the
// draining gate refuses, or a write that fails, is tried again, backing off
// from 250 ms to 5 s, until it lands, until the record no longer names the
// run as the hello's (ErrRunConflict), or until ctx ends.
func (s *Server) relayFinish(ctx context.Context, rel *runRelay, hello interactive.RunHello) {
	backoff := 250 * time.Millisecond
	for {
		err := s.lifetimesStep(ctx, true, func(sctx context.Context) error {
			wctx, cancel := runWriteCtx(sctx)
			defer cancel()
			_, err := provision.SetRecordRun(wctx, s.cfg.Releases, rel.acct, rel.app, rel.host, provision.RunFinishBy(rel.id, hello.Box, hello.Boot))
			return err
		})
		switch {
		case err == nil:
			return
		case errors.Is(err, provision.ErrRunConflict), errors.Is(err, os.ErrNotExist):
			log.Printf("console: run door %s %s: finish: %v", rel.host, rel.id, err)
			return
		case !errors.Is(err, errLifetimesRefused):
			log.Printf("console: run door %s %s: finish: %v; trying again", rel.host, rel.id, err)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 5*time.Second)
	}
}

// relayUntilLanded retries f until it answers nil or runRelayWriteBound
// passes, backing off from 250 ms to 5 s.
func relayUntilLanded(ctx context.Context, f func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, runRelayWriteBound)
	defer cancel()
	backoff := 250 * time.Millisecond
	for {
		err := f(ctx)
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, 5*time.Second)
	}
}
