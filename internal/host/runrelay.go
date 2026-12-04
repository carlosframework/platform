package host

// Where a run's writes go (rootfs apps Plan 6 Task 16, Paul's ruling R7).
// A platform or single-tenant box writes its runs' pickup, chunks, result
// and finish to the bucket itself, as it always has (bucketRunSink). A fleet
// box cannot: the store door refuses those writes (Plan 3 D4). It carries
// each run over the console's run door instead (relayRunSink): the console
// signs a grant per run, the box dials, and the console makes every bucket
// write on the box's behalf. The box still reads request.json, the inputs
// and the record through the door, as today; it writes nothing.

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
	"sync"
	"time"

	"golang.org/x/net/websocket"

	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/runs"
)

// runSink is where one run's writes go.
type runSink interface {
	// Pickup answers the record the run launches from, or an error when
	// this box must not run it. bucketRunSink's is SetRecordRun(RunPick)
	// with pickedAnyway's read-back, as before the relay; relayRunSink's is
	// the record read back after the console's RunPicked.
	Pickup(ctx context.Context, rec provision.Record, req runs.Request) (*provision.Record, error)
	// Chunk writes one output chunk (runs.ChunkPut).
	Chunk(ctx context.Context, seq int64, stream string, body []byte) error
	// Finish writes the run's result and then its done transition. nil
	// means the result landed.
	Finish(ctx context.Context, rec provision.Record, req runs.Request, res runs.Result) error
	// lost is closed when the sink can carry no more of the run (the relay
	// dropped); nil for a sink that cannot be lost.
	lost() <-chan struct{}
	// close lets go of whatever the sink holds. Safe to call twice.
	close()
}

// errRunNotPicked is a sink's Pickup answer for a run this box did not get.
var errRunNotPicked = errors.New("host: the run was not picked by this box")

// bucketRunSink is the box's own bucket writes: the runs worker's writes as
// they were before the relay, moved behind runSink unchanged.
type bucketRunSink struct {
	w   *runsWorker
	put runs.ChunkPut
}

func (w *runsWorker) bucketSink(req runs.Request) *bucketRunSink {
	return &bucketRunSink{w: w, put: runs.StorePut(w.store, req.Account, req.App, req.ID)}
}

// pickupCASBound bounds the pickup CAS (#1682 M2). A var so a test can
// shorten it.
var pickupCASBound = runReadBound

// Pickup takes the queued run with one CAS from queued to picked; a CAS
// that answered an error is read back (pickedAnyway).
func (b *bucketRunSink) Pickup(ctx context.Context, rec provision.Record, req runs.Request) (*provision.Record, error) {
	w, id := b.w, req.ID
	// Only the CAS is bounded: it runs inside consider, under the runs
	// worker's passMu, which every pass waits on (#1682 M2). The read-back
	// runs on the caller's context (each of its reads is bounded): it is
	// what recovers a CAS that landed but whose answer was lost or stalled
	// past the bound, so it must not start on the CAS's expired deadline.
	cctx, cancel := context.WithTimeout(ctx, pickupCASBound)
	got, err := provision.SetRecordRun(cctx, w.store, rec.Account, rec.App, rec.Host,
		provision.RunPick(id, w.box, w.boot, w.now().Add(req.Timeout())))
	cancel()
	if err != nil {
		if got = w.pickedAnyway(ctx, rec, id); got == nil {
			return nil, err
		}
		log.Printf("agent: runs: %s %s: pickup answered %v, but the record names the run as this box's", rec.Host, id, err)
	}
	return got, nil
}

func (b *bucketRunSink) Chunk(ctx context.Context, seq int64, stream string, body []byte) error {
	return b.put(ctx, seq, stream, body)
}

// Finish writes result.json, retried until it lands, then CASes the run to
// done only if the record names it as this box's under this boot.
func (b *bucketRunSink) Finish(ctx context.Context, rec provision.Record, req runs.Request, res runs.Result) error {
	w := b.w
	if err := untilLanded(ctx, func(ctx context.Context) error {
		return runs.WriteResult(ctx, w.store, rec.Account, rec.App, req.ID, res)
	}); err != nil {
		return err
	}
	if err := untilLanded(ctx, func(ctx context.Context) error {
		_, err := provision.SetRecordRun(ctx, w.store, rec.Account, rec.App, rec.Host, runFinishOurs(req.ID, w.box, w.boot))
		return err
	}); err != nil && !errors.Is(err, provision.ErrRunConflict) && !errors.Is(err, os.ErrNotExist) {
		log.Printf("agent: runs: %s %s: done: %v", rec.Host, req.ID, err)
	}
	return nil
}

func (b *bucketRunSink) lost() <-chan struct{} { return nil }
func (b *bucketRunSink) close()                {}

// runRelay is a fleet box's way to the console's run door; nil on every
// other box.
type runRelay struct {
	// pub verifies run grants (CARLOS_RELEASE_PUBKEY); nil verifies none.
	pub ed25519.PublicKey
	// fleet is the box's fleet credential (fleetCredential).
	fleet func() (name, token string, ok bool)
	// holds is svc.HoldsAwake, consulted only for an HA route (PF-15).
	holds func(host string) bool
	dial  func(ctx context.Context, url, origin string, h http.Header, maxFrame int) (*websocket.Conn, error)
	// openWait bounds the dial and the wait for RunPicked
	// (interactive.OpenWait); alive and lostAfter are KeepaliveEvery and
	// KeepaliveLost. Tests shorten them.
	openWait, alive, lostAfter time.Duration
}

func newRunRelay(pub ed25519.PublicKey, fleet func() (string, string, bool), holds func(string) bool) *runRelay {
	return &runRelay{pub: pub, fleet: fleet, holds: holds, dial: interactive.DialFrame,
		openWait: interactive.OpenWait, alive: interactive.KeepaliveEvery, lostAfter: interactive.KeepaliveLost}
}

// errRunSkipped is sinkFor's answer for a run this box leaves alone without
// a word: an HA route whose host it does not hold.
var errRunSkipped = errors.New("host: not this box's run to carry")

// sinkFor is where req's writes go. A box that is not a fleet box writes to
// the bucket. A fleet box carries the run over the console's run door:
// for an HA route only while it holds the host awake (PF-15); with a grant
// at RunGrantKey that verifies under the release key and names this run,
// account, app and host; then it dials. A grant that does not verify is
// ignored for good, logged once, and the run expires at its pickup window:
// the box never falls back to bucket writes.
func (w *runsWorker) sinkFor(ctx context.Context, rec provision.Record, req runs.Request, rt registry.Route) (runSink, error) {
	r := w.relay
	if r == nil {
		return w.bucketSink(req), nil
	}
	if rt.HA && (r.holds == nil || !r.holds(rec.Host)) {
		return nil, errRunSkipped
	}
	id := req.ID
	rctx, cancel := context.WithTimeout(ctx, runReadBound)
	wire, _, err := w.store.Get(rctx, interactive.RunGrantKey(rec.Account, rec.App, id))
	cancel()
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		// A read that failed is tried again on a later pass.
		return nil, fmt.Errorf("host: read the run's grant: %w", err)
	}
	var g interactive.Grant
	if err == nil {
		g, err = interactive.VerifyGrant(r.pub, wire, w.now())
	}
	if err == nil && (g.Kind != interactive.KindRun || g.ID != id || g.Account != rec.Account || g.App != rec.App || g.Host != rec.Host) {
		err = fmt.Errorf("the grant names %s/%s/%s %s", g.Account, g.App, g.Host, g.ID)
	}
	if err != nil {
		if w.firstUnfit(id) {
			log.Printf("agent: runs: %s %s: not picked: the run's grant did not verify (%v); ignored", rec.Host, id, err)
			w.runEvent(rec, runGrantUnverifiedLine(id))
		}
		return nil, errRunNotPicked
	}
	u, err := url.Parse(g.Attach)
	if err != nil {
		w.markUnfit(id)
		return nil, err
	}
	wsURL, err := interactive.WebSocketURL(g.Attach)
	if err != nil {
		w.markUnfit(id)
		return nil, err
	}
	h := http.Header{}
	h.Set(interactive.HeaderToken, g.Token)
	h.Set("X-Carlos-Box", w.box)
	if r.fleet != nil {
		if name, token, ok := r.fleet(); ok {
			h.Set("Authorization", "Bearer "+token)
			h.Set("Carlos-Tunnel-Name", name)
		}
	}
	dctx, cancel := context.WithTimeout(ctx, r.openWait)
	ws, err := r.dial(dctx, wsURL, u.Scheme+"://"+u.Host, h, interactive.RunMaxFrame)
	cancel()
	if err != nil {
		var refused *interactive.RefusedError
		if errors.As(err, &refused) {
			// The console knows no such run to carry (or another box took
			// it): asking again cannot change that.
			w.markUnfit(id)
		}
		return nil, fmt.Errorf("host: dial the run door: %w", err)
	}
	return newRelayRunSink(w, r, ws), nil
}

// relayRunSink is one dialed run door connection. It never touches the
// store: the console makes every write.
type relayRunSink struct {
	w  *runsWorker
	r  *runRelay
	ws *websocket.Conn

	sendMu sync.Mutex
	// picked carries the console's RunPicked, ack its End: each once.
	picked chan interactive.RunPicked
	ack    chan runs.Result
	// gone closes when the connection is done (the reader's Receive
	// failed, or close); stop ends the keepalive.
	gone      chan struct{}
	goneOnce  sync.Once
	closeOnce sync.Once
	stop      chan struct{}
}

func newRelayRunSink(w *runsWorker, r *runRelay, ws *websocket.Conn) *relayRunSink {
	s := &relayRunSink{w: w, r: r, ws: ws, picked: make(chan interactive.RunPicked, 1), ack: make(chan runs.Result, 1),
		gone: make(chan struct{}), stop: make(chan struct{})}
	go s.read()
	go s.keepalive()
	return s
}

// read is the connection's only reader (Task 2's rule): RunPicked and the
// console's End are handed over, keepalives refresh the deadline, and any
// error ends the connection.
func (s *relayRunSink) read() {
	defer s.drop()
	for {
		_ = s.ws.SetReadDeadline(time.Now().Add(s.r.lostAfter))
		kind, payload, err := interactive.Receive(s.ws)
		if err != nil {
			return
		}
		switch kind {
		case interactive.KindStatus:
			var p interactive.RunPicked
			if json.Unmarshal(payload, &p) != nil {
				return
			}
			select {
			case s.picked <- p:
			default:
				return // a second RunPicked: not the protocol
			}
		case interactive.KindEnd:
			var res runs.Result
			if json.Unmarshal(payload, &res) != nil {
				return
			}
			select {
			case s.ack <- res:
			default:
			}
		}
	}
}

func (s *relayRunSink) keepalive() {
	t := time.NewTicker(s.r.alive)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			if s.send(interactive.KindAlive, nil) != nil {
				return
			}
		case <-s.stop:
			return
		case <-s.gone:
			return
		}
	}
}

// drop marks the connection done and closes it.
func (s *relayRunSink) drop() {
	s.goneOnce.Do(func() {
		close(s.gone)
		s.ws.Close()
	})
}

// send writes one frame, bounded by the keepalive's loss; a failed write
// ends the connection.
func (s *relayRunSink) send(kind byte, payload []byte) error {
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	select {
	case <-s.gone:
		return errRelayGone
	default:
	}
	_ = s.ws.SetWriteDeadline(time.Now().Add(s.r.lostAfter))
	if err := interactive.SendFrame(s.ws, kind, payload, interactive.RunMaxFrame); err != nil {
		s.drop()
		return err
	}
	return nil
}

var errRelayGone = errors.New("host: the run's connection to the console is gone")

// Pickup is the relay's pickup (Task 16, finding 12): the hello with this
// worker's box and agent boot, the console's RunPicked within OpenWait
// naming them, then the record read through the door naming the run as
// this box's under this boot. Anything else starts nothing and writes no
// result: whoever holds the run ends it. A RunPicked that says the
// console's lifetimes gate is draining forgets the run for good.
func (s *relayRunSink) Pickup(ctx context.Context, rec provision.Record, req runs.Request) (*provision.Record, error) {
	w, id := s.w, req.ID
	hello, _ := json.Marshal(interactive.RunHello{Schema: 1, Run: id, Box: w.box, Boot: w.boot})
	if err := s.send(interactive.KindOpen, hello); err != nil {
		return nil, err
	}
	wait := time.NewTimer(s.r.openWait)
	defer wait.Stop()
	var p interactive.RunPicked
	select {
	case p = <-s.picked:
	case <-s.gone:
		return nil, errRelayGone
	case <-wait.C:
		return nil, errors.New("host: no answer to the run's hello")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if p.State != interactive.RunStatePicked {
		// Not picked (a cancel, an expiry, another box, a gate that is
		// draining): the console has let the run go, so it is never dialed
		// again.
		w.markUnfit(id)
		return nil, fmt.Errorf("%w (%s)", errRunNotPicked, p.Why)
	}
	if p.Box != w.box || p.Boot != w.boot {
		return nil, fmt.Errorf("%w: the console named %s/%s", errRunNotPicked, p.Box, p.Boot)
	}
	if got := w.pickedAnyway(ctx, rec, id); got != nil {
		return got, nil
	}
	return nil, fmt.Errorf("%w: the record does not name it as this box's", errRunNotPicked)
}

// Chunk sends one chunk as one frame; a send that fails ends the relay and
// the chunker with it.
func (s *relayRunSink) Chunk(_ context.Context, seq int64, stream string, body []byte) error {
	if stream != runs.StreamOut && stream != runs.StreamErr {
		return fmt.Errorf("%w: stream %q", runs.ErrChunkLost, stream)
	}
	if err := s.send(interactive.KindData, interactive.RunChunk(uint64(seq), stream[0], body)); err != nil {
		return fmt.Errorf("%w: %v", runs.ErrChunkLost, err)
	}
	return nil
}

// Finish sends the result as the box's End and waits for the console's End,
// which comes once result.json has landed. The console makes the done
// transition itself, under this box's label and boot.
func (s *relayRunSink) Finish(ctx context.Context, _ provision.Record, _ runs.Request, res runs.Result) error {
	raw, err := json.Marshal(res)
	if err != nil {
		return err
	}
	if err := s.send(interactive.KindEnd, raw); err != nil {
		return err
	}
	select {
	case <-s.ack:
		return nil
	case <-s.gone:
		// The ack may have come just before the close.
		select {
		case <-s.ack:
			return nil
		default:
		}
		return errRelayGone
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *relayRunSink) lost() <-chan struct{} { return s.gone }

func (s *relayRunSink) close() {
	s.closeOnce.Do(func() { close(s.stop) })
	s.drop()
}

// runGrantUnverifiedLine is RFS-6-C63: a fleet box's run whose grant did not
// verify.
func runGrantUnverifiedLine(id string) string {
	return fmt.Sprintf("run %s was not started on this box: its grant could not be verified", id)
}

// runRelayLostLine is RFS-6-C64: a fleet box stopped a run whose connection
// to the console dropped.
func runRelayLostLine(id string) string {
	return fmt.Sprintf("run %s lost its connection to the console, so it was stopped", id)
}
