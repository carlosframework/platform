package host

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
)

// The drain driver against a fake activator and edge: each fake records
// the calls in order (events), so the tests can check the sequence §25.4
// fixes. The real activator hooks are tested in internal/activator
// (hadrainmove_test.go) over the lease fixture.

// recorder is the one ordered event log the three fakes share.
type recorder struct {
	mu sync.Mutex
	ev []string
}

func (r *recorder) add(s string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ev = append(r.ev, s)
}

func (r *recorder) events() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.ev...)
}

// fakeDrainAct is the activator. Every field after mu is read and written
// under mu; the funcs are set before the drain starts.
type fakeDrainAct struct {
	rec   *recorder
	quiet func() activator.DrainQuiet
	named func() activator.DrainQuietHosts
	stop  func(ctx context.Context, host string) (activator.DrainRelease, error)
	owner func(rt registry.Route) (string, int64, bool)

	mu        sync.Mutex
	hosts     []activator.DrainHost
	awake     map[string]bool
	stats     activator.DrainHoldStats
	left      map[string]string
	taken     map[string]string
	begun     []string
	resets    int
	ended     int
	inQuiet   int
	releases  []activator.DrainOutcome
	logOn     bool
	logEnds   int
	notMoving map[string]bool
	// streams are hosts with a stream open here: the in-flight wait
	// holds to its bound until the move ends it (EndMoveStreams).
	streams map[string]bool
	// streamEnded is closed when EndMoveStreams ends a stream.
	streamEnded chan struct{}

	onBeginMove func(string)
}

func (f *fakeDrainAct) DrainQuietNow() activator.DrainQuiet {
	f.mu.Lock()
	f.inQuiet++
	f.mu.Unlock()
	if f.quiet == nil {
		return activator.DrainQuiet{}
	}
	return f.quiet()
}
func (f *fakeDrainAct) DrainQuietNamed() (activator.DrainQuiet, activator.DrainQuietHosts) {
	q := f.DrainQuietNow()
	if f.named == nil {
		return q, activator.DrainQuietHosts{}
	}
	return q, f.named()
}
func (f *fakeDrainAct) quietCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.inQuiet
}
func (f *fakeDrainAct) DrainHosts() []activator.DrainHost {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []activator.DrainHost
	for _, h := range f.hosts {
		if f.awake[h.Route.Host] {
			out = append(out, h)
		}
	}
	// As the activator does: busiest first.
	slices.SortStableFunc(out, func(a, b activator.DrainHost) int { return b.Inflight - a.Inflight })
	return out
}
func (f *fakeDrainAct) DrainHeld() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for h, up := range f.awake {
		if up {
			out = append(out, h)
		}
	}
	slices.Sort(out)
	return out
}
func (f *fakeDrainAct) BeginMove(host string) error {
	f.rec.add("begin " + host)
	f.mu.Lock()
	f.begun = append(f.begun, host)
	cb, gone := f.onBeginMove, f.notMoving[host]
	f.mu.Unlock()
	if cb != nil {
		cb(host)
	}
	if gone {
		return activator.ErrMoveNotHeld
	}
	return nil
}
func (f *fakeDrainAct) WaitMoveTickets(context.Context, string) error { return nil }
func (f *fakeDrainAct) EndMoveStreams(host string) int {
	f.rec.add("end-streams " + host)
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.streams[host] {
		return 0
	}
	f.streams[host] = false
	close(f.streamEnded)
	f.streamEnded = make(chan struct{})
	return 1
}
func (f *fakeDrainAct) WaitDrainInflight(ctx context.Context, host string) error {
	for {
		f.mu.Lock()
		open, ended := f.streams[host], f.streamEnded
		f.mu.Unlock()
		if !open {
			return nil
		}
		select {
		case <-ended:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
func (f *fakeDrainAct) SetMoveReleasing(host string) error {
	f.rec.add("releasing " + host)
	return nil
}
func (f *fakeDrainAct) DrainStop(ctx context.Context, host string) (activator.DrainRelease, error) {
	f.rec.add("stop " + host)
	rel, err := activator.DrainRelease{HA: true, Marker: true, Clean: true}, error(nil)
	if f.stop != nil {
		rel, err = f.stop(ctx, host)
	}
	if err == nil {
		f.finish(host, rel)
	}
	return rel, err
}

// finish is a stop that finished: the entry goes, and its outcome is in
// the release log, as finishStop records it.
func (f *fakeDrainAct) finish(host string, rel activator.DrainRelease) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.awake[host] = false
	if f.logOn {
		f.releases = append(f.releases, activator.DrainOutcome{Host: host, HA: rel.HA, Marker: rel.Marker, Clean: rel.Clean})
	}
}
func (f *fakeDrainAct) SetMoveTaken(host, ref string, gen int64) error {
	f.rec.add(fmt.Sprintf("taken %s %s %d", host, ref, gen))
	f.mu.Lock()
	defer f.mu.Unlock()
	f.taken[host] = ref
	return nil
}
func (f *fakeDrainAct) takenBy(host string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.taken[host]
}
func (f *fakeDrainAct) leftWhy(host string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.left[host]
}
func (f *fakeDrainAct) SetMoveLeft(host, reason string) {
	f.rec.add("left " + host)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.left[host] = reason
}
func (f *fakeDrainAct) EndDrainMoves() {
	f.rec.add("end-moves")
	f.mu.Lock()
	f.ended++
	f.mu.Unlock()
}
func (f *fakeDrainAct) endedMoves() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.ended
}
func (f *fakeDrainAct) DrainTakeOwner(_ context.Context, rt registry.Route) (string, int64, bool) {
	f.rec.add("owner " + rt.Host)
	if f.owner == nil {
		return "", 0, false
	}
	return f.owner(rt)
}
func (f *fakeDrainAct) ResetDrainHoldStats() {
	f.mu.Lock()
	f.resets++
	f.mu.Unlock()
}
func (f *fakeDrainAct) DrainHoldStatsNow() activator.DrainHoldStats {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.stats
}
func (f *fakeDrainAct) setStats(st activator.DrainHoldStats) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stats = st
}
func (f *fakeDrainAct) BeginDrainReleases() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.logOn = true
}
func (f *fakeDrainAct) DrainReleases() []activator.DrainOutcome {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]activator.DrainOutcome(nil), f.releases...)
}
func (f *fakeDrainAct) EndDrainReleases() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.logOn, f.releases = false, nil
	f.logEnds++
}

// fakeDrainEdge is the edge. Every field after mu is read and written
// under mu; the funcs are set before the drain starts.
type fakeDrainEdge struct {
	rec         *recorder
	ack         func(peer string) (bool, error)
	take        func(ctx context.Context, peer, host string) (string, int64, error)
	connections func() (int, error)

	mu       sync.Mutex
	peers    []string
	asks     map[string]int
	nottake  map[string]bool
	refuses  map[string]bool // boxes that publish refuses-generations-lock-1
	draining map[string]bool
	takeErr  error
	takes    []string
	closed   int
	ends     int
	heldShut []string
}

func (f *fakeDrainEdge) DrainAckPeers() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.peers...)
}
func (f *fakeDrainEdge) AskDrainSeen(_ context.Context, peer, txn, phase string, id uint64) (bool, error) {
	f.mu.Lock()
	if f.asks == nil {
		f.asks = map[string]int{}
	}
	f.asks[peer+" "+phase]++
	f.mu.Unlock()
	f.rec.add("ask " + phase + " " + peer)
	if f.ack != nil {
		return f.ack(peer)
	}
	return true, nil
}
func (f *fakeDrainEdge) askCount(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.asks[key]
}
func (f *fakeDrainEdge) PeerTakes(ref string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.nottake[ref]
}
func (f *fakeDrainEdge) PeerDraining(ref string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.draining[ref]
}
func (f *fakeDrainEdge) setDraining(ref string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.draining == nil {
		f.draining = map[string]bool{}
	}
	f.draining[ref] = true
}
func (f *fakeDrainEdge) DrainSnapshot(rt registry.Route) boxchoice.WakeSnapshot {
	now := time.Now().UTC().Format(time.RFC3339)
	f.mu.Lock()
	defer f.mu.Unlock()
	var serving []boxchoice.Candidate
	for _, c := range []boxchoice.Candidate{
		{BoxID: "b", Generation: now, MemFreeMiB: 900, MemTotalMiB: 1000, DiskFreeMiB: 900, DiskTotalMiB: 1000},
		{BoxID: "c", Generation: now, MemFreeMiB: 500, MemTotalMiB: 1000, DiskFreeMiB: 900, DiskTotalMiB: 1000},
	} {
		// As the edge's snapshot does: a draining peer is local-denied
		// there, so it is not serving.
		if f.draining[c.BoxID] {
			continue
		}
		c.RefusesGenerationsLock = f.refuses[c.BoxID]
		serving = append(serving, c)
	}
	return boxchoice.WakeSnapshot{Self: "a", Usable: true, LocalDenied: true, Serving: serving,
		Peers: map[string]bool{"a": true, "b": true, "c": true}}
}
func (f *fakeDrainEdge) Take(ctx context.Context, peer, host, lifetime string, gen int64, txn string) (string, int64, error) {
	f.rec.add("take " + host + " " + peer)
	f.mu.Lock()
	f.takes = append(f.takes, host+"@"+peer)
	takeErr := f.takeErr
	f.mu.Unlock()
	if f.take != nil {
		return f.take(ctx, peer, host)
	}
	if takeErr != nil {
		return "", 0, takeErr
	}
	if lifetime == "" || gen <= 0 || txn == "" {
		return "", 0, errors.New("take without lifetime, generation or transaction")
	}
	return peer, gen + 1, nil
}
func (f *fakeDrainEdge) takeLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.takes...)
}
func (f *fakeDrainEdge) DrainConnections(context.Context, time.Duration) (int, error) {
	f.rec.add("connections")
	if f.connections != nil {
		return f.connections()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed, nil
}
func (f *fakeDrainEdge) EndConnectionDrain() {
	f.mu.Lock()
	f.ends++
	f.mu.Unlock()
}
func (f *fakeDrainEdge) CloseHeldHost(host string) {
	f.rec.add("close-held " + host)
	f.mu.Lock()
	f.heldShut = append(f.heldShut, host)
	f.mu.Unlock()
}

// fakeMarks is the drain state.
type fakeMarks struct {
	rec                     *recorder
	mu                      sync.Mutex
	id                      uint64
	begun, drained, cleared int
	stuck, closed           bool
}

func (f *fakeMarks) begin(string) error {
	f.mu.Lock()
	f.begun++
	f.id++
	f.mu.Unlock()
	f.rec.add("draining")
	return nil
}
func (f *fakeMarks) setDrained() error {
	f.mu.Lock()
	f.drained++
	f.id++
	f.mu.Unlock()
	f.rec.add("drained")
	return nil
}
func (f *fakeMarks) clear() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cleared++
	f.closed = false
}
func (f *fakeMarks) closeStarts() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
}
func (f *fakeMarks) startsClosed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closed
}
func (f *fakeMarks) counts() (begun, drained, cleared int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.begun, f.drained, f.cleared
}
func (f *fakeMarks) waitPublished(ctx context.Context) (haDrainMark, error) {
	f.mu.Lock()
	stuck, id := f.stuck, f.id
	f.mu.Unlock()
	if stuck {
		<-ctx.Done()
		return haDrainMark{}, ctx.Err()
	}
	return haDrainMark{Txn: "t", ID: id}, nil
}

func drainHost(host string, inflight int) activator.DrainHost {
	return activator.DrainHost{Route: registry.Route{Host: host, App: "app"}, Movable: true, Inflight: inflight, Lifetime: "life-" + host, Gen: 5}
}

// healthyDrain is a box with two awake HA hosts, an always-on worker and
// a host that is not HA; two peers that acknowledge and take.
func healthyDrain() (*fakeDrainAct, *fakeDrainEdge, *fakeMarks) {
	rec := &recorder{}
	act := &fakeDrainAct{rec: rec, left: map[string]string{}, taken: map[string]string{},
		hosts: []activator.DrainHost{
			drainHost("quiet.example.com", 1),
			drainHost("busy.example.com", 5),
			{Route: registry.Route{Host: "worker.example.com"}, Worker: true},
			{Route: registry.Route{Host: "plain.example.com"}},
		},
		awake: map[string]bool{"quiet.example.com": true, "busy.example.com": true, "worker.example.com": true, "plain.example.com": true},
		stats: activator.DrainHoldStats{Longest: 1500 * time.Millisecond, Todays: 0, RefusedAtOnce: 2}}
	ed := &fakeDrainEdge{rec: rec, peers: []string{"b", "c"}, closed: 3}
	return act, ed, &fakeMarks{rec: rec}
}

func fenceOf(txn string) func() fenceState {
	return func() fenceState { return fenceState{Present: true, Transaction: txn} }
}

func shorten(v *time.Duration, d time.Duration) func() {
	prev := *v
	*v = d
	return func() { *v = prev }
}

func (d *drainDriver) startWithdrawForTest(txn string) error {
	done, err := d.start(txn, "withdraw", []string{})
	if err != nil {
		return err
	}
	<-done
	return nil
}

// runDrain runs both steps as the verb does, the fence installed between.
func runDrain(t *testing.T, d *drainDriver, txn string) *drainReport {
	t.Helper()
	return runDrainListed(t, d, txn, []string{})
}

// runDrainListed is runDrain with the verb's population.
func runDrainListed(t *testing.T, d *drainDriver, txn string, listed []string) *drainReport {
	t.Helper()
	done, err := d.start(txn, "withdraw", listed)
	if err != nil {
		t.Fatal(err)
	}
	<-done
	if r := d.snapshot(); r.Result != "ok" {
		return r
	}
	done, err = d.start(txn, "move", listed)
	if err != nil {
		t.Fatal(err)
	}
	<-done
	return d.snapshot()
}

func indexOf(events []string, prefix string) int {
	for i, e := range events {
		if strings.HasPrefix(e, prefix) {
			return i
		}
	}
	return -1
}

// The whole sequence of §25.4 on the fakes: withdraw acknowledged, the
// moves busiest first with the worker and the non-HA host released, not
// taken; each taken host's held streams closed; drained acknowledged;
// redirects dropped only then; the connections drained; the report.
func TestDrainDriverWholeSequence(t *testing.T) {
	act, ed, marks := healthyDrain()
	d := newDrainDriver(act, ed, marks, fenceOf("t1"))
	rep := runDrain(t, d, "t1")
	if rep.Result != "ok" || len(rep.Reasons) != 0 {
		t.Fatalf("report %+v", rep)
	}
	if rep.Incarnation != agentIncarnation || rep.Transaction != "t1" || rep.Fence != "t1" || rep.Step != "move" || rep.FinishedAt == nil {
		t.Fatalf("report header %+v", rep)
	}
	if len(rep.Moved) != 2 {
		t.Fatalf("moved %+v", rep.Moved)
	}
	for _, m := range rep.Moved {
		// ChooseRoomiest: b has the most free memory.
		if m.Holder != "b" || m.Gen != 6 || m.Confirmed != "take" {
			t.Fatalf("moved %+v", m)
		}
	}
	if len(rep.Released) != 2 || rep.Released[0].Kind == rep.Released[1].Kind {
		t.Fatalf("released %+v", rep.Released)
	}
	for _, r := range rep.Released {
		if !r.Marker || !r.Clean || r.Kind == "idle" {
			t.Fatalf("released %+v", r)
		}
	}
	for _, take := range ed.takeLog() {
		if strings.HasPrefix(take, "worker.") || strings.HasPrefix(take, "plain.") {
			t.Fatalf("a %s was taken", take)
		}
	}
	if act.begun[0] != "busy.example.com" {
		t.Fatalf("moves began %v, want the busiest first", act.begun)
	}
	if rep.Closed != 3 || rep.Holds.LongestMS != 1500 || rep.Holds.RefusedAtOnce != 2 || !slices.Equal(rep.Acked, []string{"b", "c"}) || act.resets != 1 {
		t.Fatalf("report counts %+v", rep)
	}
	ev := act.rec.events()
	order := []string{"draining", "ask draining b", "begin busy.example.com", "end-streams busy.example.com", "close-held busy.example.com", "releasing busy.example.com", "stop busy.example.com", "take busy.example.com b", "taken busy.example.com b", "drained", "ask drained b", "end-moves", "connections"}
	last := -1
	for _, step := range order {
		i := indexOf(ev, step)
		if i < 0 || i < last {
			t.Fatalf("%q out of order in %v", step, ev)
		}
		last = i
	}
	// Every move and release finished before drained was published.
	drained := indexOf(ev, "drained")
	for i, e := range ev {
		if (strings.HasPrefix(e, "stop ") || strings.HasPrefix(e, "taken ")) && i > drained {
			t.Fatalf("%q after drained: %v", e, ev)
		}
	}
	if _, _, cleared := marks.counts(); cleared != 0 {
		t.Fatal("a successful drain cleared the drain state")
	}
	// The move step is answered again as it was.
	done, err := d.start("t1", "move", []string{})
	if err != nil {
		t.Fatal(err)
	}
	<-done
	if again := d.snapshot(); again.StartedAt != rep.StartedAt {
		t.Fatal("a finished move ran again")
	}
}

// A host with a stream open at the move's start (an SSE stream or an
// upgraded connection, which never ends on its own) is not held to the
// in-flight bound: the move ends its streams and its edge-held streams
// right after BeginMove, before the wait, and reaches the release at once
// (§25.4 step 3.1, §25.8). The bound itself is unchanged.
func TestMoveEndsStreamsBeforeTheInflightWait(t *testing.T) {
	if drainInflightBound != 10*time.Second {
		t.Fatalf("drainInflightBound = %v, want today's 10 s", drainInflightBound)
	}
	act, ed, marks := healthyDrain()
	act.streams = map[string]bool{"busy.example.com": true, "quiet.example.com": true}
	act.streamEnded = make(chan struct{})
	d := newDrainDriver(act, ed, marks, fenceOf("t1"))
	start := time.Now()
	rep := runDrain(t, d, "t1")
	if took := time.Since(start); took > time.Second {
		t.Fatalf("the drain took %v: open streams held the moves to the in-flight bound", took)
	}
	if rep.Result != "ok" || len(rep.Moved) != 2 {
		t.Fatalf("report %+v", rep)
	}
	ev := act.rec.events()
	for _, host := range []string{"busy.example.com", "quiet.example.com"} {
		begin, streams, held, releasing := indexOf(ev, "begin "+host), indexOf(ev, "end-streams "+host), indexOf(ev, "close-held "+host), indexOf(ev, "releasing "+host)
		if begin < 0 || streams < begin || held < begin || releasing < streams || releasing < held {
			t.Fatalf("%s: streams not ended between BeginMove and the release: %v", host, ev)
		}
	}
}

// A wake still restoring, or an acquire paused before its PUT, when the
// drain starts: nothing moves until the box is quiet.
func TestDrainWaitsForQuiescence(t *testing.T) {
	act, ed, marks := healthyDrain()
	release := make(chan struct{})
	act.quiet = func() activator.DrainQuiet {
		select {
		case <-release:
			return activator.DrainQuiet{}
		default:
			return activator.DrainQuiet{Waking: 1}
		}
	}
	d := newDrainDriver(act, ed, marks, fenceOf("t1"))
	if err := d.startWithdrawForTest("t1"); err != nil {
		t.Fatal(err)
	}
	done, err := d.start("t1", "move", []string{})
	if err != nil {
		t.Fatal(err)
	}
	// The driver has looked at the box several times and seen it settling.
	for act.quietCalls() < 3 {
		time.Sleep(time.Millisecond)
	}
	act.mu.Lock()
	begun := len(act.begun)
	act.mu.Unlock()
	if begun != 0 || indexOf(act.rec.events(), "stop ") >= 0 {
		t.Fatal("a move or release began while a wake was settling")
	}
	close(release)
	<-done
	if rep := d.snapshot(); rep.Result != "ok" || len(rep.Moved) != 2 {
		t.Fatalf("report %+v", rep)
	}
}

// The deadline: a box that never settles fails the drain at 15 minutes
// plus a minute per 20 awake hosts, here shortened.
func TestDrainDeadline(t *testing.T) {
	if got := drainDeadline(0); got != 15*time.Minute {
		t.Fatalf("deadline(0) = %s", got)
	}
	if got := drainDeadline(45); got != 17*time.Minute {
		t.Fatalf("deadline(45) = %s", got)
	}
	defer shorten(&drainDeadlineBase, 200*time.Millisecond)()
	act, ed, marks := healthyDrain()
	act.quiet = func() activator.DrainQuiet { return activator.DrainQuiet{Recovering: 1} }
	d := newDrainDriver(act, ed, marks, fenceOf("t1"))
	rep := runDrain(t, d, "t1")
	if rep.Result != "failed" || !strings.Contains(strings.Join(rep.Reasons, ";"), "the drain deadline passed") {
		t.Fatalf("report %+v", rep)
	}
	if _, drained, cleared := marks.counts(); cleared != 0 || drained != 0 {
		t.Fatal("a failed drain left the drain state or published drained")
	}
}

// A stop that is unproven and still renewing: the release does not finish
// by the deadline, the move is left (its holds get today's answer), and
// the drain fails with the drain state kept.
func TestDrainUnprovenStopFails(t *testing.T) {
	defer shorten(&drainDeadlineBase, 300*time.Millisecond)()
	act, ed, marks := healthyDrain()
	act.stop = func(ctx context.Context, host string) (activator.DrainRelease, error) {
		if host == "busy.example.com" {
			<-ctx.Done()
			return activator.DrainRelease{HA: true}, ctx.Err()
		}
		return activator.DrainRelease{HA: true, Marker: true, Clean: true}, nil
	}
	d := newDrainDriver(act, ed, marks, fenceOf("t1"))
	rep := runDrain(t, d, "t1")
	if rep.Result != "failed" || act.leftWhy("busy.example.com") == "" || act.takenBy("busy.example.com") != "" {
		t.Fatalf("report %+v", rep)
	}
	if _, drained, cleared := marks.counts(); drained != 0 || cleared != 0 || act.endedMoves() != 0 {
		t.Fatal("a failed drain went on to drained, or dropped the drain state")
	}
}

// An unclean release (Finish failed or files Final incomplete while the
// marker succeeded) fails the drain; the host is not taken.
func TestDrainUncleanReleaseFails(t *testing.T) {
	act, ed, marks := healthyDrain()
	act.stop = func(_ context.Context, host string) (activator.DrainRelease, error) {
		return activator.DrainRelease{HA: true, Marker: true, Clean: host != "quiet.example.com"}, nil
	}
	d := newDrainDriver(act, ed, marks, fenceOf("t1"))
	rep := runDrain(t, d, "t1")
	if rep.Result != "failed" || !slices.Equal(rep.Unclean, []string{"quiet.example.com"}) || act.takenBy("quiet.example.com") != "" || act.leftWhy("quiet.example.com") == "" {
		t.Fatalf("report %+v", rep)
	}
	if act.takenBy("busy.example.com") != "b" {
		t.Fatal("the clean host was not moved")
	}
	// A released worker's unclean marker fails it too.
	act, ed, marks = healthyDrain()
	act.stop = func(_ context.Context, host string) (activator.DrainRelease, error) {
		return activator.DrainRelease{HA: true, Marker: true, Clean: host != "worker.example.com"}, nil
	}
	rep = runDrain(t, newDrainDriver(act, ed, marks, fenceOf("t1")), "t1")
	if rep.Result != "failed" || !slices.Equal(rep.Unclean, []string{"worker.example.com"}) {
		t.Fatalf("report %+v", rep)
	}
}

// R2.11 through the release log: a stop already running when the drain
// began finishes unclean while quiescence waits, and an idle stop between
// the host list and BeginMove (ErrMoveNotHeld) writes an unclean marker.
// Neither is one of the drain's own stops; both fail it. A clean idle
// stop is listed as released, kind idle.
func TestDrainReleaseLogCatchesEveryUncleanStop(t *testing.T) {
	act, ed, marks := healthyDrain()
	act.awake["early.example.com"] = true
	release := make(chan struct{})
	act.quiet = func() activator.DrainQuiet {
		select {
		case <-release:
			return activator.DrainQuiet{}
		default:
			return activator.DrainQuiet{Stopping: 1}
		}
	}
	d := newDrainDriver(act, ed, marks, fenceOf("t1"))
	if err := d.startWithdrawForTest("t1"); err != nil {
		t.Fatal(err)
	}
	done, err := d.start("t1", "move", []string{})
	if err != nil {
		t.Fatal(err)
	}
	for act.quietCalls() < 2 {
		time.Sleep(time.Millisecond)
	}
	// The pre-existing stop finishes, unclean, while quiescence waits.
	act.finish("early.example.com", activator.DrainRelease{HA: true, Marker: true, Clean: false})
	close(release)
	<-done
	rep := d.snapshot()
	if rep.Result != "failed" || !slices.Contains(rep.Unclean, "early.example.com") || !strings.Contains(strings.Join(rep.Reasons, ";"), "early.example.com") {
		t.Fatalf("report %+v", rep)
	}

	act, ed, marks = healthyDrain()
	act.notMoving = map[string]bool{"quiet.example.com": true, "busy.example.com": true}
	act.onBeginMove = func(host string) {
		// It went to sleep on its own just before its move began.
		clean := host == "busy.example.com"
		act.finish(host, activator.DrainRelease{HA: true, Marker: true, Clean: clean})
	}
	rep = runDrain(t, newDrainDriver(act, ed, marks, fenceOf("t1")), "t1")
	if rep.Result != "failed" || !slices.Equal(rep.Unclean, []string{"quiet.example.com"}) {
		t.Fatalf("report %+v", rep)
	}
	var idle []string
	for _, r := range rep.Released {
		if r.Kind == "idle" {
			idle = append(idle, r.Host)
		}
	}
	if !slices.Equal(idle, []string{"busy.example.com"}) {
		t.Fatalf("released %+v, want busy as idle", rep.Released)
	}
	// A cancel forgets the log.
	if err := newDrainDriver(act, ed, marks, fenceOf("t1")).cancel(context.Background(), "t1"); err != nil || act.logEnds != 1 {
		t.Fatalf("cancel: %v, log ended %d", err, act.logEnds)
	}
}

// No marker (S3 down: an owed marker) fails the drain.
func TestDrainNoMarkerFails(t *testing.T) {
	act, ed, marks := healthyDrain()
	act.stop = func(context.Context, string) (activator.DrainRelease, error) {
		return activator.DrainRelease{HA: true}, nil
	}
	rep := runDrain(t, newDrainDriver(act, ed, marks, fenceOf("t1")), "t1")
	if rep.Result != "failed" || len(rep.Moved) != 0 {
		t.Fatalf("report %+v", rep)
	}
}

// A take that fails fails the drain; the other host still moves.
func TestDrainTakeFails(t *testing.T) {
	act, ed, marks := healthyDrain()
	ed.take = func(_ context.Context, peer, host string) (string, int64, error) {
		if host == "quiet.example.com" {
			return "", 0, fmt.Errorf("ha-take: %w", edge.ErrTakeNoHolder)
		}
		return peer, 9, nil
	}
	rep := runDrain(t, newDrainDriver(act, ed, marks, fenceOf("t1")), "t1")
	if rep.Result != "failed" || len(rep.Moved) != 1 || rep.Moved[0].Host != "busy.example.com" || act.leftWhy("quiet.example.com") == "" {
		t.Fatalf("report %+v", rep)
	}
	if indexOf(act.rec.events(), "owner ") >= 0 {
		t.Fatal("a take that answered was re-read")
	}
}

// A take refused before any acquire tries the next roomiest successor.
func TestDrainTakeRefusedTriesNext(t *testing.T) {
	act, ed, marks := healthyDrain()
	ed.take = func(_ context.Context, peer, host string) (string, int64, error) {
		if peer == "b" {
			return "", 0, &edge.TakeRefusedError{Peer: "b", Reason: edge.TakeRefusedPool}
		}
		return peer, 9, nil
	}
	rep := runDrain(t, newDrainDriver(act, ed, marks, fenceOf("t1")), "t1")
	if rep.Result != "ok" || rep.Moved[0].Holder != "c" {
		t.Fatalf("report %+v", rep)
	}
	// A peer that does not answer takes, or is draining, is never asked.
	act, ed, marks = healthyDrain()
	ed.nottake = map[string]bool{"b": true}
	ed.setDraining("c")
	rep = runDrain(t, newDrainDriver(act, ed, marks, fenceOf("t1")), "t1")
	if rep.Result != "failed" || len(ed.takeLog()) != 0 {
		t.Fatalf("report %+v takes %v", rep, ed.takeLog())
	}
}

// A take that times out while the lock shows the successor counts as
// taken, with the lock's holder and generation. An owner that is draining,
// or out of view, does not. The timeout is this driver's own bound, or the
// receiver's wake wait answered on the wire (edge.ErrTakeWakeTimeout,
// Astra B1.1), which comes back well before the driver's bound.
func TestDrainTakeTimeoutConfirmedByTheLock(t *testing.T) {
	defer shorten(&drainTakeBound, 50*time.Millisecond)()
	for _, receiver := range []bool{false, true} {
		t.Run(fmt.Sprintf("receiver timeout %v", receiver), func(t *testing.T) { drainTakeTimeoutCases(t, receiver) })
	}
}

func drainTakeTimeoutCases(t *testing.T, receiver bool) {
	for _, tc := range []struct {
		owner string
		ok    bool
		drain bool
		want  string
	}{
		{"b", true, false, "ok"},
		{"b", true, true, "failed"},
		{"z", true, false, "failed"},
		{"", false, false, "failed"},
	} {
		act, ed, marks := healthyDrain()
		ed.take = func(ctx context.Context, peer, host string) (string, int64, error) {
			if receiver {
				return "", 0, fmt.Errorf("%w (%w): %s: the wake failed", edge.ErrTakeNoHolder, edge.ErrTakeWakeTimeout, peer)
			}
			<-ctx.Done()
			return "", 0, ctx.Err()
		}
		if tc.drain {
			act.onBeginMove = func(string) { ed.setDraining("b") }
		}
		act.owner = func(registry.Route) (string, int64, bool) { return tc.owner, 12, tc.ok }
		rep := runDrain(t, newDrainDriver(act, ed, marks, fenceOf("t1")), "t1")
		if rep.Result != tc.want {
			t.Fatalf("%+v: report %+v", tc, rep)
		}
		if tc.want == "ok" && (rep.Moved[0].Holder != "b" || rep.Moved[0].Gen != 12 || rep.Moved[0].Confirmed != "lock") {
			t.Fatalf("moved %+v", rep.Moved)
		}
	}
}

// A missing acknowledgement: re-asked every 5 s (shortened), failing at 2
// minutes (shortened), naming the box and why. No fence is wanted then.
func TestDrainMissingAcknowledgement(t *testing.T) {
	defer shorten(&drainAckBound, 120*time.Millisecond)()
	defer shorten(&drainAckEvery, 20*time.Millisecond)()
	act, ed, marks := healthyDrain()
	ed.ack = func(peer string) (bool, error) {
		if peer == "c" {
			return false, errors.New("dial refused")
		}
		return true, nil
	}
	d := newDrainDriver(act, ed, marks, fenceOf("t1"))
	rep := runDrain(t, d, "t1")
	if rep.Result != "failed" || rep.Step != "withdraw" || !strings.Contains(rep.Reasons[0], "c (dial refused)") {
		t.Fatalf("report %+v", rep)
	}
	if ed.askCount("c draining") < 3 || ed.askCount("b draining") != 1 {
		t.Fatalf("asks: c %d (want re-asked), b %d (want once)", ed.askCount("c draining"), ed.askCount("b draining"))
	}
	if _, err := d.start("t1", "move", []string{}); !errors.Is(err, errDrainStep) {
		t.Fatalf("move after a failed withdraw: %v", err)
	}
	// A drained acknowledgement missing fails the move step too, with
	// every redirect kept.
	act, ed, marks = healthyDrain()
	ed.ack = func(peer string) (bool, error) {
		_, drained, _ := marks.counts()
		return !(peer == "c" && drained > 0), nil
	}
	rep = runDrain(t, newDrainDriver(act, ed, marks, fenceOf("t1")), "t1")
	if rep.Result != "failed" || act.endedMoves() != 0 || indexOf(act.rec.events(), "connections") >= 0 {
		t.Fatalf("report %+v ended %d", rep, act.endedMoves())
	}
}

// The drain fails before any move when a filed box cannot answer: a box
// rolled back to an older binary (its capable file left in place) and a
// dead box's leftover file are named; a quiet box that answers is not.
func TestDrainFailsNamingFiledBoxesThatCannotAnswer(t *testing.T) {
	defer shorten(&drainAckBound, 120*time.Millisecond)()
	defer shorten(&drainAckEvery, 20*time.Millisecond)()
	act, ed, marks := healthyDrain()
	ed.peers = []string{"gone", "olden", "quiet"}
	ed.ack = func(peer string) (bool, error) {
		switch peer {
		case "olden":
			return false, errors.New("ha-drain: olden answered 404")
		case "gone":
			return false, errors.New("ha-drain: ask gone (127.0.0.14:443): connection refused")
		}
		return true, nil
	}
	rep := runDrain(t, newDrainDriver(act, ed, marks, fenceOf("t1")), "t1")
	why := strings.Join(rep.Reasons, ";")
	if rep.Result != "failed" || rep.Step != "withdraw" || !strings.Contains(why, "olden (ha-drain: olden answered 404)") ||
		!strings.Contains(why, "gone (") || strings.Contains(why, "quiet") {
		t.Fatalf("report %+v", rep)
	}
	if len(rep.Moved) != 0 || act.endedMoves() != 0 {
		t.Fatalf("moved before the acknowledgement: %+v", rep.Moved)
	}
}

// Astra r2 F2.1: the verb's list is the population, whatever the fold
// says. olden is on the list and not in the fold (a failed LIST, every GET
// failing, or no poll since it published, as the edge witnesses show), so
// it is asked, cannot answer, and the drain fails naming it before any
// move. The fold's own boxes are asked too: a box the list omits but the
// fold has is not dropped.
func TestDrainAsksTheVerbsListWhateverTheFoldSays(t *testing.T) {
	defer shorten(&drainAckBound, 120*time.Millisecond)()
	defer shorten(&drainAckEvery, 20*time.Millisecond)()
	act, ed, marks := healthyDrain()
	ed.peers = []string{} // the stale fold holds no other box
	ed.ack = func(peer string) (bool, error) {
		if peer == "olden" {
			return false, errors.New("ha-drain: no edges file for olden (fold read: list failed)")
		}
		return true, nil
	}
	rep := runDrainListed(t, newDrainDriver(act, ed, marks, fenceOf("t1")), "t1", []string{"olden"})
	if rep.Result != "failed" || rep.Step != "withdraw" || !strings.Contains(strings.Join(rep.Reasons, ";"), "olden (") {
		t.Fatalf("report %+v", rep)
	}
	if ed.askCount("olden draining") == 0 || len(rep.Moved) != 0 || act.endedMoves() != 0 {
		t.Fatalf("olden asked %d times, moved %+v", ed.askCount("olden draining"), rep.Moved)
	}
	// The list omits b and c, which the fold has: both are asked, and both
	// phases ask the listed box too.
	act, ed, marks = healthyDrain()
	rep = runDrainListed(t, newDrainDriver(act, ed, marks, fenceOf("t1")), "t1", []string{"adi"})
	if rep.Result != "ok" || !slices.Equal(rep.Acked, []string{"adi", "b", "c"}) {
		t.Fatalf("report %+v", rep)
	}
	for _, k := range []string{"adi draining", "b draining", "c draining", "adi drained", "b drained", "c drained"} {
		if ed.askCount(k) == 0 {
			t.Fatalf("%s was not asked", k)
		}
	}
}

// Recovery within the bound: olden cannot be asked for two rounds (its file
// not yet readable), then answers; the drain goes on.
func TestDrainListedBoxRecoversWithinTheBound(t *testing.T) {
	defer shorten(&drainAckBound, 2*time.Second)()
	defer shorten(&drainAckEvery, 20*time.Millisecond)()
	act, ed, marks := healthyDrain()
	ed.peers = []string{}
	var n atomic.Int32
	ed.ack = func(peer string) (bool, error) {
		if peer == "olden" && n.Add(1) <= 2 {
			return false, errors.New("ha-drain: no edges file for olden")
		}
		return true, nil
	}
	rep := runDrainListed(t, newDrainDriver(act, ed, marks, fenceOf("t1")), "t1", []string{"olden"})
	if rep.Result != "ok" || !slices.Equal(rep.Acked, []string{"olden"}) {
		t.Fatalf("report %+v", rep)
	}
}

// No list from the verb (an older tool): nothing runs, no move, no state.
func TestDrainWithoutTheVerbsListRefuses(t *testing.T) {
	act, ed, marks := healthyDrain()
	d := newDrainDriver(act, ed, marks, fenceOf("t1"))
	for _, step := range []string{"withdraw", "move"} {
		if _, err := d.start("t1", step, nil); !errors.Is(err, errDrainNoPeers) {
			t.Fatalf("%s without a list: %v", step, err)
		}
	}
	if _, err := d.start("t1", "withdraw", []string{"a", "a"}); !errors.Is(err, errDrainNoPeers) {
		t.Fatalf("a duplicate: %v", err)
	}
	if begun, _, _ := marks.counts(); len(ed.rec.events()) != 0 || begun != 0 {
		t.Fatalf("a refused drain did something: %v", ed.rec.events())
	}
}

// Many peers answering at once (the acknowledgement map is the
// coordinator's alone): run under -race.
func TestDrainAcknowledgementsConcurrently(t *testing.T) {
	act, ed, marks := healthyDrain()
	for i := 0; i < 32; i++ {
		ed.peers = append(ed.peers, fmt.Sprintf("p%02d", i))
	}
	var n atomic.Int32
	ed.ack = func(string) (bool, error) {
		// The first answers arrive while the rest are still being asked.
		return n.Add(1)%3 != 0, nil
	}
	defer shorten(&drainAckEvery, 5*time.Millisecond)()
	rep := runDrain(t, newDrainDriver(act, ed, marks, fenceOf("t1")), "t1")
	if rep.Result != "ok" || len(rep.Acked) != 34 {
		t.Fatalf("report %+v", rep)
	}
}

// The connection drain fails the drain when zero cannot be established.
func TestDrainConnectionsNotIdleFails(t *testing.T) {
	act, ed, marks := healthyDrain()
	ed.connections = func() (int, error) { return 2, edge.ErrDrainNotIdle }
	rep := runDrain(t, newDrainDriver(act, ed, marks, fenceOf("t1")), "t1")
	if rep.Result != "failed" || rep.Closed != 2 || !strings.Contains(strings.Join(rep.Reasons, ";"), "connections") {
		t.Fatalf("report %+v", rep)
	}
}

// The hold statistics are read after the connection barrier: a held
// request that ends after SetMoveTaken (here, during the connection
// drain) is counted.
func TestDrainStatsAfterTheBarrier(t *testing.T) {
	act, ed, marks := healthyDrain()
	ed.connections = func() (int, error) {
		act.setStats(activator.DrainHoldStats{Longest: 4 * time.Second, Todays: 1, RefusedAtOnce: 2})
		return 0, nil
	}
	rep := runDrain(t, newDrainDriver(act, ed, marks, fenceOf("t1")), "t1")
	if rep.Holds.LongestMS != 4000 || rep.Holds.Todays != 1 {
		t.Fatalf("holds %+v, want the waiter that ended at the barrier", rep.Holds)
	}
}

// The move step needs this transaction's fence, at its start and at its
// report.
func TestDrainMoveNeedsTheFence(t *testing.T) {
	act, ed, marks := healthyDrain()
	var mu sync.Mutex
	f := fenceState{}
	d := newDrainDriver(act, ed, marks, func() fenceState { mu.Lock(); defer mu.Unlock(); return f })
	if err := d.startWithdrawForTest("t1"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.start("t1", "move", []string{}); !errors.Is(err, errDrainNoFence) {
		t.Fatalf("no fence: %v", err)
	}
	mu.Lock()
	f = fenceState{Present: true, Transaction: "other"}
	mu.Unlock()
	if _, err := d.start("t1", "move", []string{}); !errors.Is(err, errDrainNoFence) {
		t.Fatalf("another fence: %v", err)
	}
	mu.Lock()
	f = fenceState{Present: true, Transaction: "t1"}
	mu.Unlock()
	// The fence goes during the moves: the report fails.
	act.onBeginMove = func(string) { mu.Lock(); f = fenceState{}; mu.Unlock() }
	done, err := d.start("t1", "move", []string{})
	if err != nil {
		t.Fatal(err)
	}
	<-done
	if rep := d.snapshot(); rep.Result != "failed" || !strings.Contains(strings.Join(rep.Reasons, ";"), "fence") {
		t.Fatalf("report %+v", rep)
	}
}

// One transaction at a time; cancel of another transaction refuses; no
// step starts while a cancel runs.
func TestDrainOneTransaction(t *testing.T) {
	act, ed, marks := healthyDrain()
	d := newDrainDriver(act, ed, marks, fenceOf("t1"))
	if err := d.startWithdrawForTest("t1"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.start("t2", "withdraw", []string{}); !errors.Is(err, errDrainOtherTxn) {
		t.Fatalf("t2: %v", err)
	}
	if err := d.cancel(context.Background(), "t2"); !errors.Is(err, errDrainOtherTxn) {
		t.Fatalf("cancel t2: %v", err)
	}
	d.mu.Lock()
	d.cancelling = true
	d.mu.Unlock()
	if _, err := d.start("t1", "withdraw", []string{}); !errors.Is(err, errDrainCancel) {
		t.Fatalf("start during a cancel: %v", err)
	}
	d.mu.Lock()
	d.cancelling = false
	d.mu.Unlock()
	if err := d.cancel(context.Background(), "t1"); err != nil {
		t.Fatal(err)
	}
	ed.mu.Lock()
	ends := ed.ends
	ed.mu.Unlock()
	if _, _, cleared := marks.counts(); cleared != 1 || act.endedMoves() != 1 || ends != 1 || act.logEnds != 1 || d.status().Transaction != "" || d.snapshot() != nil {
		t.Fatalf("after cancel: cleared %d ended %d conns %d status %+v", cleared, act.endedMoves(), ends, d.status())
	}
	if err := d.startWithdrawForTest("t2"); err != nil {
		t.Fatalf("t2 after cancel: %v", err)
	}
}

// Hosts still held after the moves (a lease may name the box) fail it at
// the deadline.
func TestDrainHeldAfterMovesFails(t *testing.T) {
	defer shorten(&drainDeadlineBase, 300*time.Millisecond)()
	act, ed, marks := healthyDrain()
	act.stop = func(ctx context.Context, host string) (activator.DrainRelease, error) {
		if host == "busy.example.com" {
			// A second entry appeared (it should have been fenced).
			act.mu.Lock()
			act.awake["late.example.com"] = true
			act.mu.Unlock()
		}
		return activator.DrainRelease{HA: true, Marker: true, Clean: true}, nil
	}
	rep := runDrain(t, newDrainDriver(act, ed, marks, fenceOf("t1")), "t1")
	if _, drained, _ := marks.counts(); rep.Result != "failed" || drained != 0 || !strings.Contains(strings.Join(rep.Reasons, ";"), "late.example.com") {
		t.Fatalf("report %+v", rep)
	}
}

// An agent restart between the report and the provider action: the
// incarnation changes, the drain state and the report are gone, and a
// move needs a new withdraw. (The fence on disk still blocks starts:
// TestStartFenceRefusesStartsAcrossRestart.)
func TestDrainAgentRestartVoidsTheReport(t *testing.T) {
	act, ed, marks := healthyDrain()
	d := newDrainDriver(act, ed, marks, fenceOf("t1"))
	rep := runDrain(t, d, "t1")
	if rep.Result != "ok" {
		t.Fatalf("report %+v", rep)
	}
	before := agentIncarnation
	defer func() { agentIncarnation = before }()
	agentIncarnation = newIncarnation() // the process restarted
	restarted := newDrainDriver(act, ed, &fakeMarks{}, fenceOf("t1"))
	s := restarted.status()
	if s.Incarnation == rep.Incarnation || s.Transaction != "" || s.Result != "none" || restarted.snapshot() != nil {
		t.Fatalf("after a restart: %+v (report incarnation %s)", s, rep.Incarnation)
	}
	if _, err := restarted.start("t1", "move", []string{}); !errors.Is(err, errDrainStep) {
		t.Fatalf("move on a restarted agent: %v", err)
	}
}

// #1767: a host whose lease is a storage-generations lock is never taken
// by a box that publishes refuses-generations-lock-1 (a fixed box, or a
// member with the switch off). In the dev drill the roomiest pool box was a
// fixed box, which refused the lock at its acquire, and the replace failed.
func TestDrainNeverHandsGenerationsHostToARefusingBox(t *testing.T) {
	gens := func(act *fakeDrainAct) {
		for i := range act.hosts {
			if act.hosts[i].Movable {
				act.hosts[i].Generations = true
			}
		}
	}
	act, ed, marks := healthyDrain()
	gens(act)
	ed.refuses = map[string]bool{"b": true} // b, the roomiest, is a fixed box
	rep := runDrain(t, newDrainDriver(act, ed, marks, fenceOf("t1")), "t1")
	if rep.Result != "ok" || len(rep.Moved) != 2 || rep.Moved[0].Holder != "c" || rep.Moved[1].Holder != "c" {
		t.Fatalf("report %+v", rep)
	}
	for _, take := range ed.takeLog() {
		if strings.HasSuffix(take, "@b") {
			t.Fatalf("the fixed box was asked to take: %v", ed.takeLog())
		}
	}
	// An ordinary HA host still goes to the roomiest box.
	act, ed, marks = healthyDrain()
	ed.refuses = map[string]bool{"b": true}
	rep = runDrain(t, newDrainDriver(act, ed, marks, fenceOf("t1")), "t1")
	if rep.Result != "ok" || rep.Moved[0].Holder != "b" {
		t.Fatalf("ordinary hosts: report %+v", rep)
	}
	// Peers that publish nothing either way (an older release) are asked
	// as before: the roomiest.
	act, ed, marks = healthyDrain()
	gens(act)
	rep = runDrain(t, newDrainDriver(act, ed, marks, fenceOf("t1")), "t1")
	if rep.Result != "ok" || rep.Moved[0].Holder != "b" {
		t.Fatalf("older peers: report %+v", rep)
	}
}

// Round 2 (Astra): the one member that takes it is draining, so the edge's
// snapshot leaves only the fixed box b, which refuses generations locks.
// The generations hosts are left awake: the drain fails before it cuts
// their streams or stops them, and nobody is asked to take them.
func TestDrainLeavesGenerationsHostAwakeWithNoSuccessor(t *testing.T) {
	act, ed, marks := healthyDrain()
	for i := range act.hosts {
		if act.hosts[i].Movable {
			act.hosts[i].Generations = true
		}
	}
	ed.refuses = map[string]bool{"b": true}
	ed.setDraining("c")
	rep := runDrain(t, newDrainDriver(act, ed, marks, fenceOf("t1")), "t1")
	if rep.Result != "failed" || len(ed.takeLog()) != 0 {
		t.Fatalf("report %+v takes %v", rep, ed.takeLog())
	}
	for _, e := range act.rec.events() {
		for _, host := range []string{"busy.example.com", "quiet.example.com"} {
			if e == "stop "+host || e == "releasing "+host || e == "close-held "+host || e == "end-streams "+host {
				t.Fatalf("a generations host was cut or stopped with no successor: %v", act.rec.events())
			}
		}
	}
	if act.leftWhy("busy.example.com") == "" || act.leftWhy("quiet.example.com") == "" {
		t.Fatal("the hosts were not reported left")
	}
}

// Mid-roll, an older fixed box publishes no refusal, so the drain may ask
// it; an upgraded receiver answers Refused "generations", and the drain
// asks the next peer (Fable round 3).
func TestDrainGenerationsHostSkipsARefusedTake(t *testing.T) {
	act, ed, marks := healthyDrain()
	for i := range act.hosts {
		if act.hosts[i].Movable {
			act.hosts[i].Generations = true
		}
	}
	ed.take = func(_ context.Context, peer, host string) (string, int64, error) {
		if peer == "b" {
			return "", 0, &edge.TakeRefusedError{Peer: "b", Reason: edge.TakeRefusedGenerations}
		}
		return peer, 9, nil
	}
	rep := runDrain(t, newDrainDriver(act, ed, marks, fenceOf("t1")), "t1")
	if rep.Result != "ok" || len(rep.Moved) != 2 || rep.Moved[0].Holder != "c" {
		t.Fatalf("report %+v takes %v", rep, ed.takeLog())
	}
}
