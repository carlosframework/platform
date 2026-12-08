package edge

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

const (
	replicaProbeInterval = time.Second
	replicaProbeFail     = 2
	replicaProbeRise     = 2
	// replicaStartingCap bounds how long a copy that has never passed its
	// health check reads starting rather than failed, from when its job
	// began (#1061): an install and app boot fit well inside it.
	replicaStartingCap = 15 * time.Minute
	// copy SR-3-C03
	replicaFailed = "this copy did not pass its health check"
	// copy SR-3-C04
	replicaDisconnected = "this box's tunnel is disconnected"
	// copy SR-3-C05
	replicaWaiting = "waiting for this copy to pass its health check"
	// copy SR-3-C06 (provisional)
	replicaStale = "this health answer belongs to an earlier instance or assignment"
)

// replicaProbeClock controls cadence and deadlines together. Tests advance both
// without sleeping through 64 independent timeout windows.
type replicaProbeClock interface {
	Now() time.Time
	Since(time.Time) time.Duration
	Ticker(time.Duration) replicaProbeTicker
	Timeout(context.Context, time.Duration) (context.Context, context.CancelFunc)
}
type replicaProbeTicker interface {
	C() <-chan time.Time
	Stop()
}
type replicaRealClock struct{}

func (replicaRealClock) Now() time.Time                  { return time.Now() }
func (replicaRealClock) Since(t time.Time) time.Duration { return time.Since(t) }
func (replicaRealClock) Ticker(d time.Duration) replicaProbeTicker {
	return replicaRealTicker{time.NewTicker(d)}
}
func (replicaRealClock) Timeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, d)
}

type replicaRealTicker struct{ *time.Ticker }

func (t replicaRealTicker) C() <-chan time.Time { return t.Ticker.C }

type replicaProbeFunc func(context.Context, string, string) (replicas.Copy, error)
type replicaSlot struct{ host, box string }
type replicaJobKey struct {
	host, incarnation, box string
}
type replicaJob struct {
	key     replicaJobKey
	route   registry.Route // guarded by replicaProber.mu
	channel string
	ctx     context.Context
	cancel  context.CancelFunc
	done    chan struct{}
	// Everything below is guarded by replicaProber.mu.
	conn     *tunnelConn
	count    upstreamState
	sample   replicas.Copy
	evidence replicas.Copy
	// risen: this job's copy has passed its health check at least once
	// (count.up). It survives ejection and reconnection, and goes with
	// the job when Sync replaces it (Risen, R23).
	risen bool
	// started is when the prober began tracking this job, on its clock.
	// A copy that has not risen by started+replicaStartingCap reads
	// failed, not starting. Like risen, it survives reconnection.
	started time.Time
	// notRunningSince starts the copy's current run of not running: the
	// job's start, or when it last left running. Zero while it runs.
	// Changes between states that are not running leave it alone
	// (noteRunning). It lives here because record replaces the sample.
	notRunningSince time.Time
}
type replicaProber struct {
	mu      sync.Mutex
	hub     *TunnelHub
	probe   replicaProbeFunc
	clock   replicaProbeClock
	jobs    map[replicaSlot]*replicaJob
	routes  map[string]registry.Route
	stopped bool
	// synced: Sync has completed once. stopping: the edge's shutdown has
	// begun (markStopping). A sample is complete only when synced and
	// neither stopping nor stopped (ReplicaSampled).
	synced   bool
	stopping bool
	wg       sync.WaitGroup
	// warm, when set, is the edge's fleet warm-up (fleetwarm.go): a copy
	// whose channel registered inside its window rises on one passing
	// probe, and every rise wakes the requests it holds. Set before Sync.
	warm *fleetWarm
}

func newReplicaProber(hub *TunnelHub, probe replicaProbeFunc, clock replicaProbeClock) *replicaProber {
	if clock == nil {
		clock = replicaRealClock{}
	}
	if probe == nil {
		probe = hub.probeReplica
	}
	return &replicaProber{hub: hub, probe: probe, clock: clock, jobs: make(map[replicaSlot]*replicaJob), routes: make(map[string]registry.Route)}
}

// Sync receives the fleet verdict's validated sets. The second check keeps
// legacy rows inert if a caller supplies the complete route listing.
func (p *replicaProber) Sync(routes []registry.Route) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped {
		return
	}
	want := make(map[replicaSlot]registry.Route)
	hosts := make(map[string]registry.Route)
	duplicate := make(map[string]bool)
	for _, rt := range routes {
		if !rt.ValidReplicaProjection() || rt.FleetBoxes == "" || rt.Account == "" || rt.App == "" || rt.HA || rt.Hibernate || (rt.Kind != "instance" && !rt.IsForward()) {
			continue
		}
		if _, ok := hosts[rt.Host]; ok {
			duplicate[rt.Host] = true
		}
		hosts[rt.Host] = rt
	}
	for host, rt := range hosts {
		if duplicate[host] {
			delete(hosts, host)
			continue
		}
		var boxes []string
		_ = json.Unmarshal([]byte(rt.FleetBoxes), &boxes)
		for _, box := range boxes {
			want[replicaSlot{host, box}] = rt
		}
	}
	for slot, j := range p.jobs {
		rt, ok := want[slot]
		if !ok || !sameReplicaJob(j, rt) {
			j.cancel()
			delete(p.jobs, slot)
		} else {
			// Refresh the assignment view without replacing a surviving job
			// or rewriting its last accepted sample and health counters.
			j.route = rt
		}
	}
	p.routes = hosts
	for slot, rt := range want {
		if p.jobs[slot] != nil {
			continue
		}
		fleet, _ := registry.FleetPlacement(rt.Region)
		ctx, cancel := context.WithCancel(context.Background())
		now := p.clock.Now()
		j := &replicaJob{key: replicaJobKey{rt.Host, rt.ReplicaIncarnation, slot.box}, route: rt, channel: fleet + "/" + slot.box, ctx: ctx, cancel: cancel, done: make(chan struct{}), started: now, notRunningSince: now}
		p.reset(j, nil, replicaWaiting)
		p.jobs[slot] = j
		p.wg.Add(1)
		go p.run(j)
	}
	p.synced = true
}
func sameReplicaJob(j *replicaJob, rt registry.Route) bool {
	r := j.route
	return j.key.host == rt.Host && j.key.incarnation == rt.ReplicaIncarnation && r.Account == rt.Account && r.App == rt.App && r.Region == rt.Region
}
func (p *replicaProber) reset(j *replicaJob, conn *tunnelConn, reason string) {
	j.conn = conn
	j.count = upstreamState{}
	j.evidence = replicas.Copy{}
	fleet, _ := registry.FleetPlacement(j.route.Region)
	j.sample = replicas.Copy{Host: j.key.host, Account: j.route.Account, App: j.route.App, Fleet: fleet, Box: j.key.box, Incarnation: j.key.incarnation, AssignmentRevision: j.route.ReplicaRevision, State: "unknown", Reason: reason}
	if reason == replicaDisconnected {
		j.sample.State = "down"
	}
	p.noteRunning(j)
}

// noteRunning keeps j's run of not running in step with its sample, once
// the sample holds its final state: running and healthy clears the run;
// otherwise a run already under way keeps its start, and a new one starts
// now. p.mu is held.
func (p *replicaProber) noteRunning(j *replicaJob) {
	if j.sample.State == "running" && j.sample.Healthy {
		j.notRunningSince = time.Time{}
	} else if j.notRunningSince.IsZero() {
		j.notRunningSince = p.clock.Now()
	}
}
func (p *replicaProber) connection(j *replicaJob) *tunnelConn {
	c := p.hub.probeConnection(j.channel)
	if c != j.conn {
		reason := replicaWaiting
		if c == nil {
			reason = replicaDisconnected
		}
		p.reset(j, c, reason)
	} else if c == nil {
		j.sample.State, j.sample.Reason = "down", replicaDisconnected
	}
	p.noteRunning(j)
	return c
}
func (p *replicaProber) run(j *replicaJob) {
	defer p.wg.Done()
	defer close(j.done)
	tick := p.clock.Ticker(replicaProbeInterval)
	defer tick.Stop()
	for {
		if j.ctx.Err() != nil {
			return
		}
		p.mu.Lock()
		conn := p.connection(j)
		p.mu.Unlock()
		var closed <-chan struct{}
		if conn != nil {
			closed = conn.closed
			ctx, cancel := p.clock.Timeout(j.ctx, replicaProbeTimeout)
			watchDone := make(chan struct{})
			go func() {
				defer close(watchDone)
				select {
				case <-closed:
					cancel()
				case <-ctx.Done():
				}
			}()
			c, err := p.probe(ctx, j.channel, j.key.host)
			p.record(j, conn, c, err, context.Cause(ctx))
			cancel()
			<-watchDone
		}
		select {
		case <-j.ctx.Done():
			return
		case <-tick.C():
		case <-closed:
			p.mu.Lock()
			p.connection(j)
			p.mu.Unlock()
			// A closed notice stays closed. Wait for cadence before looking for
			// its successor; readers already exclude the closed connection.
			select {
			case <-j.ctx.Done():
				return
			case <-tick.C():
			}
		}
	}
}
func (p *replicaProber) record(j *replicaJob, conn *tunnelConn, c replicas.Copy, err, cause error) {
	rose := false
	p.mu.Lock()
	defer func() {
		// Every return leaves the sample in its final state; the run is
		// judged on that, never on the probe's own answer mid-record.
		p.noteRunning(j)
		p.mu.Unlock()
		// Requests held for a copy ask again, after the lock: their check
		// takes it (fleetwarm.go).
		if rose {
			p.warm.fire()
		}
	}()
	current := p.jobs[replicaSlot{j.key.host, j.key.box}]
	if current != j || j.ctx.Err() != nil {
		return
	}
	if p.hub.probeConnection(j.channel) != conn || conn.generation != j.conn.generation {
		p.connection(j) // notes the run; the deferred noteRunning is idempotent
		return
	}
	if errors.Is(cause, context.Canceled) || (cause == nil && errors.Is(err, context.Canceled)) {
		return
	}
	reason := ""
	if err != nil || cause != nil {
		reason = replicaFailed
	} else {
		identityOK := replicaIdentityMatches(j, c) && p.hub.matchReplicaBoot(conn, c.BootID, false)
		if !identityOK || !replicaEvidenceMatches(j, c) {
			current.count = upstreamState{}
			current.sample.Healthy = false
			current.sample.State, current.sample.Reason = "unknown", replicaStale
			return
		}
		p.hub.matchReplicaBoot(conn, c.BootID, true)
		old := current.evidence
		if old.Generation != c.Generation {
			current.count = upstreamState{}
		}
		current.evidence = c
		// Assignment propagation can lag in either direction. Sync owns
		// membership; this observation describes the same copy's health.
		c.AssignmentRevision = j.route.ReplicaRevision
		c.Socket = ""
		current.sample = c
		if !c.Healthy {
			reason = replicaFailed
		}
	}
	var failure error
	if reason != "" {
		failure = errors.New(reason)
	}
	// A copy whose channel registered inside the warm-up window rises on
	// its first passing probe (hub HA spec §3.4); otherwise on two.
	riseAt := replicaProbeRise
	if p.warm.freshChannel(conn.registeredAt) {
		riseAt = 1
	}
	transition, _ := current.count.recordProbe(failure, replicaProbeFail, riseAt, p.clock.Now())
	rose = transition == "up"
	current.risen = current.risen || current.count.up
	current.sample.Healthy = current.count.up
	current.sample.ObservedAt = p.clock.Now()
	if current.count.up {
		current.sample.State, current.sample.Reason = "running", reason
	} else {
		current.sample.State = "unknown"
		current.sample.Reason = replicaWaiting
		if current.count.fails >= replicaProbeFail {
			// A copy that has never passed is starting (an install or an
			// app boot), until the cap says it is not coming up (#1061).
			// Display only: Select and Live read Healthy, not State.
			if current.risen || p.clock.Now().Sub(current.started) >= replicaStartingCap {
				current.sample.State, current.sample.Reason = "failed", replicaFailed
			} else {
				current.sample.State = "starting"
			}
		}
	}
}
func replicaIdentityMatches(j *replicaJob, c replicas.Copy) bool {
	r := j.route
	fleet, _ := registry.FleetPlacement(r.Region)
	return c.Host == r.Host && c.Account == r.Account && c.App == r.App && c.Fleet == fleet && c.Box == j.key.box && c.Incarnation == j.key.incarnation && c.BootID != ""
}

func replicaEvidenceMatches(j *replicaJob, c replicas.Copy) bool {
	old := j.evidence
	digest, err := hex.DecodeString(c.Digest)
	if c.Generation == 0 || c.Version == "" || err != nil || len(digest) != 32 || c.State != "running" || c.WorkersRunning < 0 || c.WorkersDeclared < c.WorkersRunning {
		return false
	}
	// Each box reports its own serving build; per-host deployment stamps
	// cannot describe the mixed builds in a rolling deployment.
	if old.BootID != "" && (old.BootID != c.BootID || c.Generation < old.Generation || (c.Generation == old.Generation && (c.Version != old.Version || c.Digest != old.Digest))) {
		return false
	}
	return true
}

func (p *replicaProber) snapshotLocked(rt registry.Route) replicas.Snapshot {
	s := replicas.Snapshot{Host: rt.Host, Account: rt.Account, App: rt.App, Incarnation: rt.ReplicaIncarnation, Revision: rt.ReplicaRevision, Desired: rt.Copies}
	var boxes []string
	_ = json.Unmarshal([]byte(rt.FleetBoxes), &boxes)
	// FleetBoxes is already canonical and sorted. A single-host read visits
	// only its own assignments, regardless of the fleet's total app count.
	for _, box := range boxes {
		if j := p.jobs[replicaSlot{rt.Host, box}]; j != nil {
			p.connection(j)
			c := j.sample
			// Always written here: a sample can carry a box's own JSON.
			c.NotRunningFor, c.NotRunningSince = 0, nil
			if since := j.notRunningSince; !since.IsZero() {
				c.NotRunningFor = int64(p.clock.Since(since) / time.Second)
				c.NotRunningSince = &since
			}
			s.Copies = append(s.Copies, c)
		}
	}
	return s
}
func (p *replicaProber) snapshots() map[string]replicas.Snapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.snapshotsLocked()
}
func (p *replicaProber) snapshotsLocked() map[string]replicas.Snapshot {
	out := make(map[string]replicas.Snapshot, len(p.routes))
	for host, rt := range p.routes {
		out[host] = p.snapshotLocked(rt)
	}
	return out
}
func (p *replicaProber) Snapshot(host string) replicas.Snapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	rt, ok := p.routes[host]
	if !ok {
		return replicas.Snapshot{}
	}
	return p.snapshotLocked(rt)
}
func (p *replicaProber) Live(host string) []replicas.Copy {
	live, _ := p.Select(host, "")
	return live
}

// Select is Live and Risen(host, incarnation) from one snapshot, under one
// hold of the prober's lock (R25): record flips a copy's health and its
// risen latch in the same hold, so no first rise falls between them.
func (p *replicaProber) Select(host, incarnation string) (live []replicas.Copy, risen bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	rt, ok := p.routes[host]
	if !ok {
		return nil, false
	}
	now := p.clock.Now()
	for _, c := range p.snapshotLocked(rt).Copies {
		if c.Healthy && !c.ObservedAt.IsZero() && now.Sub(c.ObservedAt) <= replicaProbeFail*replicaProbeInterval+replicaProbeTimeout {
			live = append(live, c)
		}
	}
	return live, incarnation != "" && p.risenLocked(rt, incarnation)
}

// Risen reports whether any copy of host's current set, in incarnation, has
// passed its health check since its job began: the moment a replaced
// forward row stops being authoritative (replicaHandoff, R23).
func (p *replicaProber) Risen(host, incarnation string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	rt, ok := p.routes[host]
	if !ok {
		return false
	}
	return p.risenLocked(rt, incarnation)
}

func (p *replicaProber) risenLocked(rt registry.Route, incarnation string) bool {
	host := rt.Host
	var boxes []string
	_ = json.Unmarshal([]byte(rt.FleetBoxes), &boxes)
	for _, box := range boxes {
		if j := p.jobs[replicaSlot{host, box}]; j != nil && j.key.incarnation == incarnation && j.risen {
			return true
		}
	}
	return false
}

// Eject is for a copy whose connection is gone or refusing new streams
// (TunnelHub.replicaChannelLost), found on a request's failure (R22). An
// ordinary request error must be left to the health probes.
func (p *replicaProber) Eject(host, box string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if j := p.jobs[replicaSlot{host, box}]; j != nil {
		j.count = upstreamState{}
		j.sample.Healthy = false
		j.sample.State, j.sample.Reason = "down", replicaDisconnected
		p.noteRunning(j)
	}
}

// EjectConn is Eject for a copy that failed a liveness ping (#1777), held
// against the connection that was pinged: a copy that has since
// reconnected is left to its own health checks.
func (p *replicaProber) EjectConn(host, box string, generation uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if j := p.jobs[replicaSlot{host, box}]; j != nil && generation != 0 && j.conn != nil && j.conn.generation == generation {
		j.count = upstreamState{}
		j.sample.Healthy = false
		j.sample.State, j.sample.Reason = "down", replicaDisconnected
		p.noteRunning(j)
	}
}

// markStopping records that the edge's shutdown has begun: the prober
// keeps probing and serving, but its samples are no longer complete.
func (p *replicaProber) markStopping() {
	p.mu.Lock()
	p.stopping = true
	p.mu.Unlock()
}

func (p *replicaProber) Stop() {
	p.mu.Lock()
	p.stopped = true
	for _, j := range p.jobs {
		j.cancel()
	}
	p.jobs = make(map[replicaSlot]*replicaJob)
	p.routes = make(map[string]registry.Route)
	p.mu.Unlock()
	p.wg.Wait()
}

// probeReplica uses the existing h2 transport and never follows a redirect or
// mistakes an edge/login page for a Copy. The box probes GET / itself.
func (h *TunnelHub) probeReplica(ctx context.Context, channel, host string) (replicas.Copy, error) {
	ctx, cancel := context.WithTimeout(ctx, replicaProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+host+replicaProbePath, nil)
	if err != nil {
		return replicas.Copy{}, err
	}
	req.Header.Set(tunnelclient.ReplicaProbeHeader, "1")
	resp, err := h.transportFor(channel).RoundTrip(req)
	if err != nil {
		return replicas.Copy{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return replicas.Copy{}, errors.New(replicaFailed)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024+1))
	if err != nil || len(raw) > 64*1024 {
		return replicas.Copy{}, errors.New(replicaFailed)
	}
	var c replicas.Copy
	if err := json.Unmarshal(raw, &c); err != nil {
		return replicas.Copy{}, errors.New(replicaFailed)
	}
	return c, nil
}

// Creating the table starts no jobs; Reload syncs only after its reads succeed.
func (e *Edge) replicaProberForRouting() *replicaProber {
	e.replicaMu.Lock()
	defer e.replicaMu.Unlock()
	if e.replicaProbes == nil {
		e.replicaProbes = newReplicaProber(e.tunnels, e.ReplicaProbe, nil)
		e.replicaProbes.warm = e.warm
		// Stopping is sticky: a prober first made after the shutdown began
		// never answers complete.
		e.replicaProbes.stopping = e.replicaStopping
	}
	return e.replicaProbes
}
func (e *Edge) syncReplicaProbes(routes []registry.Route) {
	e.replicaMu.Lock()
	p := e.replicaProbes
	e.replicaMu.Unlock()
	if p == nil && len(routes) > 0 && e.tunnels != nil {
		p = e.replicaProberForRouting()
	}
	if p != nil {
		p.Sync(routes)
	}
	// Read only while no prober exists: the edge has synced, and its
	// replica set was empty. Replica routes with no prober were not
	// synced. Today that cannot happen (DispatchArm answers ArmReplica
	// only with tunnels), and the agent sees the edge only after ready(e),
	// which runs after the tunnel Reload; this keeps the flag honest if
	// either changes.
	e.replicaMu.Lock()
	e.replicaSyncSeen = p != nil || len(routes) == 0
	e.replicaMu.Unlock()
}

// ReplicaSnapshots is the copy table as the private health socket serves
// it: the projection it served before the heartbeat's copy fields, with no
// NotRunningFor or NotRunningSince, so a table the console's bounded reader
// took before still fits (Astra branch R1 P2-4). The heartbeat reads them
// through ReplicaSampled.
func (e *Edge) ReplicaSnapshots() map[string]replicas.Snapshot {
	out := e.ReplicaSampled().Snapshots
	for _, s := range out {
		// snapshotLocked builds each Copies slice afresh: nothing shared.
		for i := range s.Copies {
			s.Copies[i].NotRunningFor, s.Copies[i].NotRunningSince = 0, nil
		}
	}
	return out
}

// ReplicaSample is one read of the hub's copy table. Complete says the
// table can be trusted to be whole: the prober has synced in this process
// and the edge is not shutting down, so a copy missing from it is gone.
type ReplicaSample struct {
	Snapshots map[string]replicas.Snapshot
	SampledAt time.Time
	Complete  bool
}

// ReplicaSampled reads the table, its time and whether it is complete
// together. Lock order: e.replicaMu, then p.mu.
func (e *Edge) ReplicaSampled() ReplicaSample {
	e.replicaMu.Lock()
	defer e.replicaMu.Unlock()
	p := e.replicaProbes
	if p == nil {
		return ReplicaSample{Snapshots: map[string]replicas.Snapshot{}, SampledAt: time.Now(), Complete: e.replicaSyncSeen && !e.replicaStopping}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return ReplicaSample{Snapshots: p.snapshotsLocked(), SampledAt: p.clock.Now(), Complete: !e.replicaStopping && p.synced && !p.stopping && !p.stopped}
}
func (e *Edge) stopReplicaProbes() {
	e.replicaMu.Lock()
	p := e.replicaProbes
	e.replicaMu.Unlock()
	if p != nil {
		p.Stop()
	}
}
