package edge

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

func TestReplicaProbeFailureWithoutTunnelLoss(t *testing.T) {
	clock := newReplicaTestClock()
	hub, rt := replicaHubFixture(t, 1)
	var unhealthy atomic.Bool
	p := newReplicaProber(hub, func(context.Context, string, string) (replicas.Copy, error) {
		c := replicaTestCopy(rt, "box-00")
		c.Healthy = !unhealthy.Load()
		return c, nil
	}, clock)
	t.Cleanup(p.Stop)
	p.Sync([]registry.Route{rt})
	replicaSettled(t, clock, 1)
	if len(p.Live(rt.Host)) != 0 {
		t.Fatal("copy started healthy")
	}
	clock.advance(time.Second)
	replicaSettled(t, clock, 2)
	if len(p.Live(rt.Host)) != 1 {
		t.Fatal("two passes did not admit")
	}
	unhealthy.Store(true)
	clock.advance(time.Second)
	replicaSettled(t, clock, 3)
	if len(p.Live(rt.Host)) != 1 {
		t.Fatal("one failure ejected")
	}
	clock.advance(time.Second)
	replicaSettled(t, clock, 4)
	healthyAfterTwoFailures := len(p.Live(rt.Host)) != 0
	unhealthy.Store(false)
	clock.advance(time.Second)
	replicaSettled(t, clock, 5)
	if len(p.Live(rt.Host)) != 0 {
		t.Fatal("one pass readmitted")
	}
	clock.advance(time.Second)
	replicaSettled(t, clock, 6)
	healthyAfterTwoPasses := len(p.Live(rt.Host)) == 1
	tunnelConnected := hub.State("pi/box-00") == "connected"
	// TestReplicaProbeFailureWithoutTunnelLoss
	if !tunnelConnected || healthyAfterTwoFailures || !healthyAfterTwoPasses {
		t.Fatal("probe state did not follow app health")
	}
}

type replicaTestTimer struct {
	at     time.Time
	cancel context.CancelCauseFunc
}
type replicaTestTicker struct {
	clock *replicaTestClock
	ch    chan time.Time
	every time.Duration
	next  time.Time
}

func (t *replicaTestTicker) C() <-chan time.Time { return t.ch }
func (t *replicaTestTicker) Stop() {
	t.clock.mu.Lock()
	delete(t.clock.tickers, t)
	t.clock.mu.Unlock()
}

type replicaTestClock struct {
	mu        sync.Mutex
	now       time.Time
	tickers   map[*replicaTestTicker]bool
	timers    map[*replicaTestTimer]bool
	completed int
	started   int
}

func newReplicaTestClock() *replicaTestClock {
	return &replicaTestClock{now: time.Unix(100, 0), tickers: make(map[*replicaTestTicker]bool), timers: make(map[*replicaTestTimer]bool)}
}
func (c *replicaTestClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *replicaTestClock) Ticker(d time.Duration) replicaProbeTicker {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &replicaTestTicker{c, make(chan time.Time, 1), d, c.now.Add(d)}
	c.tickers[t] = true
	return t
}
func (c *replicaTestClock) Timeout(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d != time.Second {
		panic("replica probe timeout changed")
	}
	ctx, cancel := context.WithCancelCause(parent)
	c.mu.Lock()
	timer := &replicaTestTimer{c.now.Add(d), cancel}
	c.timers[timer] = true
	c.started++
	c.mu.Unlock()
	var once sync.Once
	return ctx, func() {
		cancel(context.Canceled)
		once.Do(func() { c.mu.Lock(); delete(c.timers, timer); c.completed++; c.mu.Unlock() })
	}
}
func (c *replicaTestClock) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	for timer := range c.timers {
		if !timer.at.After(c.now) {
			timer.cancel(context.DeadlineExceeded)
		}
	}
	for tick := range c.tickers {
		if !tick.next.After(c.now) {
			select {
			case tick.ch <- c.now:
			default:
			}
			tick.next = c.now.Add(tick.every)
		}
	}
	c.mu.Unlock()
}
func replicaAwait(t *testing.T, what string, f func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !f() {
		if time.Now().After(deadline) {
			t.Fatal("timed out: " + what)
		}
		time.Sleep(time.Millisecond)
	}
}
func replicaSettled(t *testing.T, clock *replicaTestClock, n int) {
	t.Helper()
	replicaAwait(t, "completed probes", func() bool { clock.mu.Lock(); defer clock.mu.Unlock(); return clock.completed >= n })
}
func replicaHubFixture(t *testing.T, n int) (*TunnelHub, registry.Route) {
	t.Helper()
	h := NewTunnelHub("tunnel.example.com", nil)
	var boxes []string
	for i := 0; i < n; i++ {
		box := fmt.Sprintf("box-%02d", i)
		boxes = append(boxes, box)
		replicaConnect(h, "pi/"+box)
	}
	t.Cleanup(func() {
		for _, box := range boxes {
			h.CloseChannel("pi/" + box)
		}
	})
	raw, _ := json.Marshal(boxes)
	rt := registry.Route{Host: "shop.example.com", Account: "bab", App: "shop", Region: "fleet/pi", Kind: "instance", Stateless: true, FleetBoxes: string(raw), Copies: n, ReplicaIncarnation: "life", ReplicaRevision: 7}
	return h, rt
}
func replicaConnect(h *TunnelHub, channel string) *tunnelConn {
	h.mu.Lock()
	defer h.mu.Unlock()
	if old := h.conns[channel]; old != nil {
		old.raw.Close()
	}
	a, b := net.Pipe()
	b.Close()
	wire := &tunnelWire{Conn: a, closed: make(chan struct{})}
	h.nextGeneration++
	tc := &tunnelConn{raw: wire, generation: h.nextGeneration, closed: wire.closed}
	h.conns[channel] = tc
	return tc
}
func replicaTestCopy(rt registry.Route, box string) replicas.Copy {
	fleet, _ := registry.FleetPlacement(rt.Region)
	return replicas.Copy{Host: rt.Host, Account: rt.Account, App: rt.App, Fleet: fleet, Box: box, BootID: "boot", Incarnation: rt.ReplicaIncarnation, AssignmentRevision: rt.ReplicaRevision, Generation: 10, Version: "v1", Digest: strings.Repeat("a", 64), State: "running", Healthy: true}
}

func TestReplicaProbeRejectsOldIdentity(t *testing.T) {
	for _, field := range []string{"host", "account", "app", "fleet", "box", "lifetime", "boot", "version", "digest", "empty-digest", "generation", "state"} {
		t.Run(field, func(t *testing.T) {
			clock := newReplicaTestClock()
			hub, rt := replicaHubFixture(t, 1)
			var bad atomic.Bool
			p := newReplicaProber(hub, func(context.Context, string, string) (replicas.Copy, error) {
				c := replicaTestCopy(rt, "box-00")
				if bad.Load() {
					switch field {
					case "host":
						c.Host = "other.example.com"
					case "account":
						c.Account = "other"
					case "app":
						c.App = "other"
					case "fleet":
						c.Fleet = "other"
					case "box":
						c.Box = "other"
					case "lifetime":
						c.Incarnation = "old"
					case "boot":
						c.BootID = "old"
					case "version":
						c.Version = "v0"
					case "digest":
						c.Digest = strings.Repeat("b", 64)
					case "empty-digest":
						c.Digest = ""
					case "generation":
						c.Generation--
					case "state":
						c.State = "starting"
					}
				}
				return c, nil
			}, clock)
			t.Cleanup(p.Stop)
			p.Sync([]registry.Route{rt})
			replicaSettled(t, clock, 1)
			clock.advance(time.Second)
			replicaSettled(t, clock, 2)
			bad.Store(true)
			clock.advance(time.Second)
			replicaSettled(t, clock, 3)

			if len(p.Live(rt.Host)) != 0 || p.Snapshot(rt.Host).Copies[0].Reason != replicaStale {
				t.Fatal("old identity admitted")
			}
		})
	}
	t.Run("old tunnel generation", func(t *testing.T) {
		clock := newReplicaTestClock()
		hub, rt := replicaHubFixture(t, 1)
		entered, release := make(chan struct{}), make(chan struct{})
		var calls atomic.Int32
		p := newReplicaProber(hub, func(context.Context, string, string) (replicas.Copy, error) {
			if calls.Add(1) == 1 {
				close(entered)
				func() {
					select {
					case <-release:
					case <-time.After(5 * time.Second):
						t.Error("late callback was not released")
					}
				}()
			}
			return replicaTestCopy(rt, "box-00"), nil
		}, clock)
		t.Cleanup(p.Stop)
		p.Sync([]registry.Route{rt})
		replicaAwait(t, "old probe entered", func() bool {
			select {
			case <-entered:
				return true
			default:
				return false
			}
		})
		// Replace the map entry without closing the old notice to isolate the
		// generation acceptance gate from the close-notice cancellation gate.
		hub.mu.Lock()
		old := hub.conns["pi/box-00"]
		delete(hub.conns, "pi/box-00")
		hub.mu.Unlock()
		replicaConnect(hub, "pi/box-00")
		close(release)
		replicaSettled(t, clock, 1)
		p.mu.Lock()
		accepted := p.jobs[replicaSlot{rt.Host, "box-00"}].sample.Generation != 0
		p.mu.Unlock()
		if accepted {
			t.Fatal("old connection supplied evidence")
		}
		clock.advance(time.Second)
		replicaSettled(t, clock, 2)
		if len(p.Live(rt.Host)) != 0 {
			t.Fatal("reconnect did not start unknown")
		}
		clock.advance(time.Second)
		replicaSettled(t, clock, 3)
		if len(p.Live(rt.Host)) != 1 {
			t.Fatal("reconnect did not rise")
		}
		old.raw.Close()
	})
	t.Run("serving build changes", func(t *testing.T) {
		clock := newReplicaTestClock()
		hub, rt := replicaHubFixture(t, 1)
		var newer atomic.Bool
		p := newReplicaProber(hub, func(context.Context, string, string) (replicas.Copy, error) {
			c := replicaTestCopy(rt, "box-00")
			if newer.Load() {
				c.Generation++
				c.Version = "v2"
				c.Digest = strings.Repeat("b", 64)
			}
			return c, nil
		}, clock)
		t.Cleanup(p.Stop)
		p.Sync([]registry.Route{rt})
		replicaSettled(t, clock, 1)
		clock.advance(time.Second)
		replicaSettled(t, clock, 2)
		newer.Store(true)
		clock.advance(time.Second)
		replicaSettled(t, clock, 3)
		if len(p.Live(rt.Host)) != 0 {
			t.Fatal("new build inherited old health")
		}
		clock.advance(time.Second)
		replicaSettled(t, clock, 4)
		if len(p.Live(rt.Host)) != 1 || p.Live(rt.Host)[0].Version != "v2" {
			t.Fatal("new serving build never rose")
		}
	})
}

func TestReplicaProbeConcurrentBound(t *testing.T) {
	clock := newReplicaTestClock()
	hub, rt := replicaHubFixture(t, 64)
	var blocked atomic.Bool
	var active, maxActive [64]atomic.Int32
	var calls atomic.Int32
	p := newReplicaProber(hub, func(ctx context.Context, channel, host string) (replicas.Copy, error) {
		var i int
		fmt.Sscanf(channel, "pi/box-%d", &i)
		n := active[i].Add(1)
		defer active[i].Add(-1)
		if n > maxActive[i].Load() {
			maxActive[i].Store(n)
		}
		calls.Add(1)
		if blocked.Load() {
			<-ctx.Done()
			return replicas.Copy{}, ctx.Err()
		}
		return replicaTestCopy(rt, fmt.Sprintf("box-%02d", i)), nil
	}, clock)
	t.Cleanup(p.Stop)
	p.Sync([]registry.Route{rt})
	replicaSettled(t, clock, 64)
	if len(p.Live(rt.Host)) != 0 {
		t.Fatal("started healthy")
	}
	clock.advance(999 * time.Millisecond)
	if calls.Load() != 64 {
		t.Fatal("cadence faster than 1s")
	}
	clock.advance(time.Millisecond)
	replicaSettled(t, clock, 128)
	if len(p.Live(rt.Host)) != 64 {
		t.Fatal("rise exceeds 3s")
	}
	blocked.Store(true)
	for n := 0; n < 3; n++ {
		clock.advance(time.Second)
		want := int32(192 + 64*n)
		replicaAwait(t, "64 independent probes", func() bool { return calls.Load() >= want })
	}
	if len(p.Live(rt.Host)) != 0 {
		t.Fatal("ejection exceeds 3s with 64 blocked copies")
	}
	blocked.Store(false)
	clock.advance(time.Second)
	replicaSettled(t, clock, 384)
	clock.advance(time.Second)
	replicaSettled(t, clock, 448)
	if len(p.Live(rt.Host)) != 64 {
		t.Fatal("recovery exceeds 3s")
	}
	hub.CloseChannel("pi/box-00")
	if len(p.Live(rt.Host)) != 63 {
		t.Fatal("closed tunnel not removed immediately")
	}
	for i := range maxActive {
		if maxActive[i].Load() != 1 {
			t.Fatalf("box %d concurrency=%d", i, maxActive[i].Load())
		}
	}
}

func TestReplicaProbeCancellationAndReplacement(t *testing.T) {
	t.Run("client cancellation", func(t *testing.T) {
		clock := newReplicaTestClock()
		hub, rt := replicaHubFixture(t, 1)
		var canceled atomic.Bool
		p := newReplicaProber(hub, func(context.Context, string, string) (replicas.Copy, error) {
			if canceled.Load() {
				return replicas.Copy{}, context.Canceled
			}
			return replicaTestCopy(rt, "box-00"), nil
		}, clock)
		t.Cleanup(p.Stop)
		p.Sync([]registry.Route{rt})
		replicaSettled(t, clock, 1)
		clock.advance(time.Second)
		replicaSettled(t, clock, 2)
		before := p.Snapshot(rt.Host).Copies[0]
		canceled.Store(true)
		for n := 3; n <= 6; n++ {
			clock.advance(time.Second)
			replicaSettled(t, clock, n)
			if n <= 5 && len(p.Live(rt.Host)) != 1 {
				t.Fatal("client cancellation ejected a fresh healthy copy")
			}
		}
		if p.Snapshot(rt.Host).Copies[0] != before {
			t.Fatal("client cancellation changed the accepted sample")
		}
		if len(p.Live(rt.Host)) != 0 {
			t.Fatal("canceled probes kept an expired sample selectable")
		}
	})
	t.Run("late retired job", func(t *testing.T) {
		clock := newReplicaTestClock()
		hub, rt := replicaHubFixture(t, 1)
		entered, release := make(chan struct{}), make(chan struct{})
		var calls atomic.Int32
		oldRT := rt
		p := newReplicaProber(hub, func(context.Context, string, string) (replicas.Copy, error) {
			n := calls.Add(1)
			if n == 3 {
				close(entered)
				func() {
					select {
					case <-release:
					case <-time.After(5 * time.Second):
						t.Error("late callback was not released")
					}
				}()
				return replicaTestCopy(oldRT, "box-00"), nil
			}
			c := replicaTestCopy(oldRT, "box-00")
			if n >= 4 {
				c.AssignmentRevision++
				c.Incarnation = "life-next"
			}
			return c, nil
		}, clock)
		t.Cleanup(p.Stop)
		p.Sync([]registry.Route{rt})
		replicaSettled(t, clock, 1)
		clock.advance(time.Second)
		replicaSettled(t, clock, 2)
		p.mu.Lock()
		old := p.jobs[replicaSlot{rt.Host, "box-00"}]
		p.mu.Unlock()
		p.Sync([]registry.Route{rt})
		p.mu.Lock()
		same := p.jobs[replicaSlot{rt.Host, "box-00"}] == old
		p.mu.Unlock()
		if !same || len(p.Live(rt.Host)) != 1 {
			t.Fatal("unchanged Sync discarded healthy job")
		}
		clock.advance(time.Second)
		replicaAwait(t, "late request entered", func() bool {
			select {
			case <-entered:
				return true
			default:
				return false
			}
		})
		rt.ReplicaRevision++
		rt.ReplicaIncarnation = "life-next"
		p.Sync([]registry.Route{rt})
		replicaSettled(t, clock, 3)
		if len(p.Live(rt.Host)) != 0 {
			t.Fatal("replacement inherited health")
		}
		clock.advance(time.Second)
		replicaSettled(t, clock, 4)
		if len(p.Live(rt.Host)) != 1 {
			t.Fatal("replacement did not become healthy")
		}
		// Simulate a response that read its uncancelled cause just before
		// Sync retired the job, but only acquired the result lock afterward.
		p.record(old, hub.probeConnection("pi/box-00"), replicaTestCopy(oldRT, "box-00"), nil, nil)
		if p.Snapshot(rt.Host).Copies[0].AssignmentRevision != rt.ReplicaRevision {
			t.Fatal("stale job published late evidence")
		}
		close(release)
		replicaSettled(t, clock, 5)
		replicaAwait(t, "old job ended", func() bool {
			select {
			case <-old.done:
				return true
			default:
				return false
			}
		})
		live := p.Live(rt.Host)
		if len(live) != 1 || live[0].AssignmentRevision != rt.ReplicaRevision {
			t.Fatal("retired job changed or ejected its healthy replacement")
		}
	})
}

func TestReplicaProbeStartsUnknown(t *testing.T) {
	clock := newReplicaTestClock()
	hub, rt := replicaHubFixture(t, 1)
	var calls atomic.Int32
	p := newReplicaProber(hub, func(ctx context.Context, _, _ string) (replicas.Copy, error) {
		calls.Add(1)
		<-ctx.Done()
		return replicas.Copy{}, ctx.Err()
	}, clock)
	t.Cleanup(p.Stop)
	p.Sync([]registry.Route{rt})
	replicaAwait(t, "first probe in flight", func() bool { return calls.Load() == 1 })
	if len(p.Live(rt.Host)) != 0 || p.Snapshot(rt.Host).Copies[0].Healthy {
		t.Fatal("copy started healthy before any answer")
	}
}

func TestReplicaProbeSnapshotAndSync(t *testing.T) {
	clock := newReplicaTestClock()
	hub, rt := replicaHubFixture(t, 1)
	p := newReplicaProber(hub, func(context.Context, string, string) (replicas.Copy, error) {
		return replicaTestCopy(rt, "box-00"), nil
	}, clock)
	t.Cleanup(p.Stop)
	legacy := rt
	legacy.FleetBoxes = ""
	legacy.Copies = 0
	legacy.ReplicaRevision = 0
	legacy.ReplicaIncarnation = ""
	p.Sync([]registry.Route{legacy})
	if len(p.snapshots()) != 0 {
		t.Fatal("legacy row started probes")
	}
	p.Sync([]registry.Route{rt})
	replicaSettled(t, clock, 1)
	clock.advance(time.Second)
	replicaSettled(t, clock, 2)
	snapshots := p.snapshots()
	s := snapshots[rt.Host]
	s.Copies[0].Healthy = false
	s.Copies[0].BootID = "forged"
	delete(snapshots, rt.Host)
	if len(p.Live(rt.Host)) != 1 || p.Live(rt.Host)[0].BootID != "boot" {
		t.Fatal("caller mutated prober state")
	}
	p.Eject(rt.Host, "box-00")
	if len(p.Live(rt.Host)) != 0 {
		t.Fatal("Eject kept copy live")
	}
	clock.advance(time.Second)
	replicaSettled(t, clock, 3)
	if len(p.Live(rt.Host)) != 0 {
		t.Fatal("Eject readmitted after one pass")
	}
	clock.advance(time.Second)
	replicaSettled(t, clock, 4)
	if len(p.Live(rt.Host)) != 1 {
		t.Fatal("Eject never recovered")
	}
	p.Sync(nil)
	if len(p.snapshots()) != 0 {
		t.Fatal("removed assignment retained snapshot")
	}
	p.Stop()
	p.Sync([]registry.Route{rt})
	if len(p.snapshots()) != 0 {
		t.Fatal("Sync restarted a stopped prober")
	}
}

func replicaRealTunnel(t *testing.T, h http.Handler) (*TunnelHub, func()) {
	t.Helper()
	hub := NewTunnelHub("tunnel.example.com", nil)
	hub.SetDynamicAuth(map[string]string{"pi/box-00": sha256Hex("probe-token")})
	server := httptest.NewServer(hub)
	stop := startFakeRemoteHost(t, server.URL, "pi/box-00", "probe-token", h)
	t.Cleanup(func() { stop(); hub.CloseChannel("pi/box-00"); server.Close() })
	waitForTunnelState(t, hub, "pi/box-00", "connected", 5*time.Second)
	return hub, stop
}

func TestReplicaProbeStatusRangeHub(t *testing.T) {
	var status atomic.Int32
	status.Store(200)
	var hits atomic.Int32
	box, act := replicaLanding(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != "/" {
			t.Error("probe followed redirect")
		}
		w.Header().Set("Location", "/login")
		w.WriteHeader(int(status.Load()))
	}))
	// Match the tunnel label while retaining the 1a actual-serving-socket fixture.
	box.box = "box-00"
	act.copy.Box = "box-00"
	act.copy.Digest = strings.Repeat("a", 64)
	rt, _ := box.reg.Get("shop.example.com")
	rt.FleetBoxes = `["box-00"]`
	rt.Copies = 1
	if err := box.reg.Upsert(*rt); err != nil {
		t.Fatal(err)
	}
	if err := box.Reload(); err != nil {
		t.Fatal(err)
	}
	var boxMu sync.Mutex
	hub, _ := replicaRealTunnel(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { boxMu.Lock(); defer boxMu.Unlock(); box.ServeHTTP(w, r) }))
	for _, code := range []int{200, 302, 404, 499, 500, 503} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			status.Store(int32(code))
			before := hits.Load()
			c, err := hub.probeReplica(t.Context(), "pi/box-00", rt.Host)
			if err != nil || c.Healthy != replicas.HealthyStatus(code) || hits.Load() != before+1 {
				t.Fatalf("code=%d copy=%+v err=%v hits=%d", code, c, err, hits.Load()-before)
			}
		})
	}
	for _, bad := range []int{-1, 0, 99, 100, 199, 600} {
		if replicas.HealthyStatus(bad) {
			t.Fatalf("invalid status %d healthy", bad)
		}
	}
}

func TestReplicaProbeAdapterRefusesNonCopy(t *testing.T) {
	var mode atomic.Int32
	hub, _ := replicaRealTunnel(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != replicaProbePath || r.Header.Get(tunnelclient.ReplicaProbeHeader) != "1" {
			t.Error("bad private probe request")
		}
		switch mode.Load() {
		case 0:
			w.Header().Set("Location", "/login")
			w.WriteHeader(302)
		case 1:
			_, _ = w.Write([]byte("<html>login</html>"))
		case 2:
			_, _ = w.Write([]byte(strings.Repeat("x", 65537)))
		case 3:
			_, _ = w.Write([]byte(`{} {}`))
		}
	}))
	for m := int32(0); m < 4; m++ {
		mode.Store(m)
		if _, err := hub.probeReplica(t.Context(), "pi/box-00", "shop.example.com"); err == nil {
			t.Fatalf("mode %d accepted", m)
		}
	}
}

func TestReplicaProbeTunnelNoticeAndEdgeSnapshot(t *testing.T) {
	_, rt := replicaHubFixture(t, 1)
	hub, stopRemote := replicaRealTunnel(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(replicaTestCopy(rt, "box-00"))
	}))
	first := hub.probeConnection("pi/box-00")
	if first == nil || first.generation == 0 {
		t.Fatal("missing connection generation")
	}
	e, err := New(openReg(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	t.Cleanup(e.stopReplicaProbes)
	e.EnableTunnels(hub)
	if len(e.ReplicaSnapshots()) != 0 || e.replicaProbes != nil {
		t.Fatal("snapshot read started probing")
	}
	var calls atomic.Int32
	e.ReplicaProbe = func(ctx context.Context, channel, host string) (replicas.Copy, error) {
		calls.Add(1)
		return hub.probeReplica(ctx, channel, host)
	}
	e.syncReplicaProbes([]registry.Route{rt})
	replicaAwait(t, "edge snapshot became healthy", func() bool { s := e.ReplicaSnapshots()[rt.Host]; return len(s.Copies) == 1 && s.Copies[0].Healthy })
	if calls.Load() < 2 {
		t.Fatal("injectable probe not used")
	}
	hub.CloseChannel("pi/box-00")
	if e.ReplicaSnapshots()[rt.Host].Copies[0].Healthy {
		t.Fatal("closed tunnel still live")
	}
	replicaAwait(t, "real reconnect", func() bool { c := hub.probeConnection("pi/box-00"); return c != nil && c != first })
	next := hub.probeConnection("pi/box-00")
	if next.generation <= first.generation {
		t.Fatal("connection generation reused")
	}
	if e.ReplicaSnapshots()[rt.Host].Copies[0].Healthy {
		t.Fatal("reconnect retained health")
	}
	stopRemote()
	first = next
	replicaAwait(t, "peer EOF notice", func() bool {
		select {
		case <-first.closed:
			return true
		default:
			return false
		}
	})
	if e.ReplicaSnapshots()[rt.Host].Copies[0].Healthy {
		t.Fatal("closed peer kept healthy snapshot")
	}
}

func TestReplicaProbeBootPinSurvivesAssignment(t *testing.T) {
	clock := newReplicaTestClock()
	hub, rt := replicaHubFixture(t, 1)
	base := rt
	var changed atomic.Bool
	p := newReplicaProber(hub, func(context.Context, string, string) (replicas.Copy, error) {
		c := replicaTestCopy(base, "box-00")
		if changed.Load() {
			c.AssignmentRevision++
			c.BootID = "other-boot"
		}
		return c, nil
	}, clock)
	t.Cleanup(p.Stop)
	p.Sync([]registry.Route{rt})
	replicaSettled(t, clock, 1)
	clock.advance(time.Second)
	replicaSettled(t, clock, 2)
	changed.Store(true)
	rt.ReplicaRevision++
	p.Sync([]registry.Route{rt})
	clock.advance(time.Second)
	replicaSettled(t, clock, 3)
	clock.advance(time.Second)
	replicaSettled(t, clock, 4)
	if len(p.Live(rt.Host)) != 0 || p.Snapshot(rt.Host).Copies[0].Reason != replicaStale {
		t.Fatal("assignment change erased tunnel boot pin")
	}
}

func TestReplicaProbeMixedBuildsStayLive(t *testing.T) {
	clock := newReplicaTestClock()
	hub, rt := replicaHubFixture(t, 2)
	rt.ServingVersion = "v3"
	rt.GoodVersion = "v1"
	rt.GoodDigest = strings.Repeat("b", 64)
	p := newReplicaProber(hub, func(_ context.Context, channel, _ string) (replicas.Copy, error) {
		_, box, _ := strings.Cut(channel, "/")
		c := replicaTestCopy(rt, box)
		if box == "box-01" {
			c.Version = "v2"
			c.Digest = strings.Repeat("b", 64)
		}
		return c, nil
	}, clock)
	t.Cleanup(p.Stop)
	p.Sync([]registry.Route{rt})
	replicaSettled(t, clock, 2)
	clock.advance(time.Second)
	replicaSettled(t, clock, 4)
	live := p.Live(rt.Host)
	if len(live) != 2 || live[0].Version != "v1" || live[1].Version != "v2" {
		t.Fatalf("mixed rollout builds not live: %+v", live)
	}
}

func TestReplicaProbeAssignmentChangesPreserveSurvivors(t *testing.T) {
	clock := newReplicaTestClock()
	hub, rt := replicaHubFixture(t, 2)
	base := rt
	var revision atomic.Uint64
	revision.Store(rt.ReplicaRevision)
	p := newReplicaProber(hub, func(_ context.Context, channel, _ string) (replicas.Copy, error) {
		_, box, _ := strings.Cut(channel, "/")
		c := replicaTestCopy(base, box)
		c.AssignmentRevision = revision.Load()
		return c, nil
	}, clock)
	t.Cleanup(p.Stop)
	p.Sync([]registry.Route{rt})
	replicaSettled(t, clock, 2)
	clock.advance(time.Second)
	replicaSettled(t, clock, 4)
	p.mu.Lock()
	a, b := p.jobs[replicaSlot{rt.Host, "box-00"}], p.jobs[replicaSlot{rt.Host, "box-01"}]
	p.mu.Unlock()
	before := p.Live(rt.Host)
	if len(before) != 2 {
		t.Fatal("initial members not live")
	}
	// A revision-only change keeps both jobs and their accepted health intact.
	rt.ReplicaRevision++
	p.Sync([]registry.Route{rt})
	if got := p.Live(rt.Host); !reflect.DeepEqual(got, before) {
		t.Fatal("revision-only update changed live copies")
	}
	// Scaling adds an unknown job without dropping either existing member.
	replicaConnect(hub, "pi/box-02")
	t.Cleanup(func() { hub.CloseChannel("pi/box-02") })
	rt.Copies = 3
	rt.FleetBoxes = `["box-00","box-01","box-02"]`
	rt.ReplicaRevision++
	rt.ServingVersion = "v2"
	rt.GoodVersion = "v2"
	rt.GoodDigest = strings.Repeat("b", 64)
	p.Sync([]registry.Route{rt})
	replicaSettled(t, clock, 5)
	if got := p.Live(rt.Host); !reflect.DeepEqual(got, before) {
		t.Fatal("scale/deploy update interrupted survivors")
	}
	p.mu.Lock()
	same := p.jobs[replicaSlot{rt.Host, "box-00"}] == a && p.jobs[replicaSlot{rt.Host, "box-01"}] == b
	p.mu.Unlock()
	if !same {
		t.Fatal("surviving jobs replaced")
	}
	// Lagging local revisions refresh survivors and count toward the new
	// box's two passes.
	clock.advance(time.Second)
	replicaSettled(t, clock, 8)
	if got := p.Live(rt.Host); len(got) != 3 {
		t.Fatalf("lagging members did not stay live or rise: %+v", got)
	}
	revision.Store(rt.ReplicaRevision)
	clock.advance(time.Second)
	replicaSettled(t, clock, 11)
	if len(p.Live(rt.Host)) != 3 {
		t.Fatal("revision catch-up interrupted members")
	}
	clock.advance(time.Second)
	replicaSettled(t, clock, 14)
	if len(p.Live(rt.Host)) != 3 {
		t.Fatal("new member did not rise")
	}
	rt.FleetBoxes = `["box-00","box-02"]`
	rt.Copies = 2
	rt.ReplicaRevision++
	p.Sync([]registry.Route{rt})
	if b.ctx.Err() != context.Canceled {
		t.Fatal("removed member not cancelled")
	}
	replicaAwait(t, "removed member stopped", func() bool {
		select {
		case <-b.done:
			return true
		default:
			return false
		}
	})
	if len(p.Live(rt.Host)) != 2 {
		t.Fatal("removal interrupted survivors")
	}
}

func TestReplicaProbeRevisionSkewRefreshesHealth(t *testing.T) {
	for _, delta := range []int{-1, 1} {
		t.Run(fmt.Sprint(delta), func(t *testing.T) {
			clock := newReplicaTestClock()
			hub, rt := replicaHubFixture(t, 1)
			var status atomic.Int32
			status.Store(499)
			p := newReplicaProber(hub, func(context.Context, string, string) (replicas.Copy, error) {
				c := replicaTestCopy(rt, "box-00")
				c.AssignmentRevision = uint64(int(rt.ReplicaRevision) + delta)
				c.Healthy = replicas.HealthyStatus(int(status.Load()))
				return c, nil
			}, clock)
			t.Cleanup(p.Stop)
			p.Sync([]registry.Route{rt})
			replicaSettled(t, clock, 1)
			if len(p.Live(rt.Host)) != 0 {
				t.Fatal("one skewed pass admitted copy")
			}
			for n := 2; n <= 6; n++ {
				clock.advance(time.Second)
				replicaSettled(t, clock, n)
				live := p.Live(rt.Host)
				if len(live) != 1 || live[0].ObservedAt != clock.Now() || live[0].AssignmentRevision != rt.ReplicaRevision {
					t.Fatalf("skewed health not refreshed at pass %d: %+v", n, live)
				}
			}
			status.Store(500)
			for n := 7; n <= 8; n++ {
				clock.advance(time.Second)
				replicaSettled(t, clock, n)
				if got := len(p.Live(rt.Host)); got != 8-n {
					t.Fatalf("after %d skewed failures, live=%d", n-6, got)
				}
				c := p.Snapshot(rt.Host).Copies[0]
				if c.ObservedAt != clock.Now() || c.AssignmentRevision != rt.ReplicaRevision {
					t.Fatalf("skewed failure not recorded: %+v", c)
				}
			}
			status.Store(200)
			for n := 9; n <= 10; n++ {
				clock.advance(time.Second)
				replicaSettled(t, clock, n)
				if got := len(p.Live(rt.Host)); got != n-9 {
					t.Fatalf("after %d skewed recovery passes, live=%d", n-8, got)
				}
			}
		})
	}
	for _, bad := range []string{"lifetime", "box", "boot"} {
		t.Run(bad, func(t *testing.T) {
			clock := newReplicaTestClock()
			hub, rt := replicaHubFixture(t, 1)
			p := newReplicaProber(hub, func(context.Context, string, string) (replicas.Copy, error) {
				return replicaTestCopy(rt, "box-00"), nil
			}, clock)
			t.Cleanup(p.Stop)
			p.Sync([]registry.Route{rt})
			replicaSettled(t, clock, 1)
			clock.advance(time.Second)
			replicaSettled(t, clock, 2)
			if len(p.Live(rt.Host)) != 1 {
				t.Fatal("copy not admitted before mismatched sample")
			}
			p.mu.Lock()
			j := p.jobs[replicaSlot{rt.Host, "box-00"}]
			p.mu.Unlock()
			c := replicaTestCopy(rt, "box-00")
			c.AssignmentRevision--
			switch bad {
			case "lifetime":
				c.Incarnation = "old"
			case "box":
				c.Box = "other"
			case "boot":
				c.BootID = "other"
			}
			p.record(j, hub.probeConnection(j.channel), c, nil, nil)
			if len(p.Live(rt.Host)) != 0 || p.Snapshot(rt.Host).Copies[0].Reason != replicaStale {
				t.Fatalf("revision skew concealed %s mismatch", bad)
			}
		})
	}
}

func TestReplicaProbeRevisionChangeKeepsServing(t *testing.T) {
	var copies [2]replicas.Copy
	var revision atomic.Uint64
	var hits [2]atomic.Int32
	handler := func(i int) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == replicaProbePath {
				c := copies[i]
				c.AssignmentRevision = revision.Load()
				w.Header().Set("Content-Type", "application/json")
				if err := json.NewEncoder(w).Encode(c); err != nil {
					t.Error(err)
				}
				return
			}
			hits[i].Add(1)
			io.WriteString(w, copies[i].Box)
		}
	}
	hub, _, rt := replicaProxyFixture(t, handler(0), handler(1))
	for i := range copies {
		copies[i] = replicaTestCopy(rt, fmt.Sprintf("box-%02d", i))
	}
	revision.Store(rt.ReplicaRevision)
	clock := newReplicaTestClock()
	p := newReplicaProber(hub, nil, clock)
	t.Cleanup(p.Stop)
	p.Sync([]registry.Route{rt})
	replicaSettled(t, clock, 2)
	clock.advance(time.Second)
	replicaSettled(t, clock, 4)
	proxy := replicaProxy(rt.Host, "pi", p, hub)
	serve := func() {
		t.Helper()
		for range 2 {
			w := httptest.NewRecorder()
			proxy.ServeHTTP(w, replicaDispatchRequest(t, "GET", nil))
			if w.Code != http.StatusOK || (w.Body.String() != "box-00" && w.Body.String() != "box-01") {
				t.Fatalf("revision change interrupted serving at %v: status=%d body=%q", clock.Now(), w.Code, w.Body.String())
			}
		}
	}
	serve()
	rt.ReplicaRevision++
	p.Sync([]registry.Route{rt})
	serve()
	for n := 3; n <= 8; n++ {
		clock.advance(time.Second)
		replicaSettled(t, clock, 2*n)
		serve()
		if s := p.Snapshot(rt.Host); s.Revision != rt.ReplicaRevision || len(s.Copies) != 2 {
			t.Fatalf("hub assignment changed: %+v", s)
		}
	}
	for _, c := range p.Snapshot(rt.Host).Copies {
		if c.AssignmentRevision != rt.ReplicaRevision || c.ObservedAt != clock.Now() {
			t.Fatalf("lagging box replaced hub revision or failed to refresh: %+v", c)
		}
	}
	revision.Store(rt.ReplicaRevision)
	clock.advance(time.Second)
	replicaSettled(t, clock, 18)
	serve()
	if hits[0].Load() != 9 || hits[1].Load() != 9 {
		t.Fatalf("both copies must keep serving: %d, %d", hits[0].Load(), hits[1].Load())
	}
}

// A copy that has never passed its health check is starting, not failed
// (#1061): a join reads starting through its install and app boot. Once it
// has risen, two failures read failed as before, and a copy that has not
// risen within replicaStartingCap of its job's start reads failed too.
func TestReplicaProbeNeverRisenReadsStarting(t *testing.T) {
	probe := func(rt registry.Route, healthy *atomic.Bool) replicaProbeFunc {
		return func(context.Context, string, string) (replicas.Copy, error) {
			if !healthy.Load() {
				return replicas.Copy{}, fmt.Errorf("%s", replicaFailed)
			}
			return replicaTestCopy(rt, "box-00"), nil
		}
	}
	state := func(p *replicaProber, rt registry.Route) (string, string) {
		c := p.Snapshot(rt.Host).Copies[0]
		return c.State, c.Reason
	}
	t.Run("never risen", func(t *testing.T) {
		clock := newReplicaTestClock()
		hub, rt := replicaHubFixture(t, 1)
		var healthy atomic.Bool
		p := newReplicaProber(hub, probe(rt, &healthy), clock)
		t.Cleanup(p.Stop)
		p.Sync([]registry.Route{rt})
		replicaSettled(t, clock, 1)
		for n := 2; n <= 5; n++ {
			clock.advance(time.Second)
			replicaSettled(t, clock, n)
		}
		if s, r := state(p, rt); s != "starting" || r != replicaWaiting {
			t.Fatalf("never-risen copy after 5 failures = %q %q, want starting %q", s, r, replicaWaiting)
		}
		if len(p.Live(rt.Host)) != 0 {
			t.Fatal("a starting copy is live")
		}
	})
	t.Run("risen then failing", func(t *testing.T) {
		clock := newReplicaTestClock()
		hub, rt := replicaHubFixture(t, 1)
		var healthy atomic.Bool
		healthy.Store(true)
		p := newReplicaProber(hub, probe(rt, &healthy), clock)
		t.Cleanup(p.Stop)
		p.Sync([]registry.Route{rt})
		replicaSettled(t, clock, 1)
		clock.advance(time.Second)
		replicaSettled(t, clock, 2)
		if s, _ := state(p, rt); s != "running" {
			t.Fatalf("after two passes = %q, want running", s)
		}
		healthy.Store(false)
		clock.advance(time.Second)
		replicaSettled(t, clock, 3)
		clock.advance(time.Second)
		replicaSettled(t, clock, 4)
		if s, r := state(p, rt); s != "failed" || r != replicaFailed {
			t.Fatalf("risen copy after 2 failures = %q %q, want failed %q", s, r, replicaFailed)
		}
	})
	t.Run("past the cap", func(t *testing.T) {
		clock := newReplicaTestClock()
		hub, rt := replicaHubFixture(t, 1)
		var healthy atomic.Bool
		p := newReplicaProber(hub, probe(rt, &healthy), clock)
		t.Cleanup(p.Stop)
		p.Sync([]registry.Route{rt})
		replicaSettled(t, clock, 1)
		clock.advance(replicaStartingCap - time.Second)
		replicaSettled(t, clock, 2)
		if s, _ := state(p, rt); s != "starting" {
			t.Fatalf("inside the cap = %q, want starting", s)
		}
		clock.advance(time.Second)
		replicaSettled(t, clock, 3)
		if s, r := state(p, rt); s != "failed" || r != replicaFailed {
			t.Fatalf("never risen at the cap = %q %q, want failed %q", s, r, replicaFailed)
		}
	})
}
