package host

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/registry"
)

type demoServingState struct {
	mu                      sync.Mutex
	gate                    sync.RWMutex
	connected               bool
	revision, ack, deadline int64
	lastWall                int64
	until                   time.Time
	probes                  map[uint64]time.Time
	demos                   map[demo.TrafficIdentity]demo.ServingDemo
	retired                 map[demo.TrafficIdentity]bool
	claimHeld               map[demo.TrafficIdentity]string
	enabled                 bool
	cancel                  func(...demo.TrafficIdentity)
	wallNow                 func() time.Time
	sessionHealthy          bool
}

func (w *demoWorker) beginDemoServing() {
	w.closeDemoServing()
	s := &w.serving
	s.mu.Lock()
	defer s.mu.Unlock()
	s.probes = make(map[uint64]time.Time)
	s.deadline = 0
	s.lastWall = 0
	s.ack = 0
	s.sessionHealthy = false
	if w.traffic == nil {
		return
	}
	var revision int64
	err := w.traffic.db.QueryRow(`SELECT revision FROM demo_control WHERE id=1`).Scan(&revision)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return
	}
	s.revision = max(s.revision, revision)
	s.connected = true
}

func (w *demoWorker) closeDemoServing() {
	s := &w.serving
	w.demoServingGate().Lock()
	defer w.demoServingGate().Unlock()
	s.mu.Lock()
	s.connected = false
	s.enabled = false
	s.ack = 0
	s.probes = nil
	s.mu.Unlock()
	if s.cancel != nil {
		s.cancel()
	}
}

func (w *demoWorker) demoHeartbeat(now time.Time) demobuild.WorkerReady {
	ready := w.buildReady()
	if w.reg != nil && len(w.pub) == ed25519.PublicKeySize {
		ready.MovedCapability = democlaim.MovedCapability
	}
	ready.ClaimCapability = w.demoClaimCapability()
	s := &w.serving
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.connected {
		return ready
	}
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		s.enabled = false
		return ready
	}
	probe := binary.BigEndian.Uint64(b[:])
	if probe == 0 {
		return ready
	}
	if len(s.probes) >= 4 {
		var oldest uint64
		var at time.Time
		for p, t := range s.probes {
			if oldest == 0 || t.Before(at) {
				oldest, at = p, t
			}
		}
		delete(s.probes, oldest)
	}
	s.probes[probe] = now
	ready.ServingProbe = probe
	ready.ServingAck = s.ack
	return ready
}

// The gate is also held around edge dispatch admission and each output write.
// Installation drains writes and cancels responses whose lifetimes lost
// authority before acknowledging the new revision.
func (w *demoWorker) applyDemoServing(c demo.ServingControl, now time.Time) error {
	entered, observed := time.Now(), now
	s := &w.serving
	w.demoServingGate().Lock()
	defer w.demoServingGate().Unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	fail := func() error {
		s.enabled = false
		s.ack = 0
		if s.cancel != nil {
			s.cancel()
		}
		return demo.ErrTrafficUnavailable
	}
	now = observed.Add(time.Since(entered))
	sent, ok := s.probes[c.Probe]
	if !s.connected || !ok || c.Probe == 0 || c.Revision <= 0 || c.Revision < s.revision || c.ValidUntil <= now.Unix() || (c.Revision == s.revision && c.ValidUntil <= s.deadline) || !s.observeClock() || now.Before(sent) || !now.Before(sent.Add(30*time.Second)) || w.traffic == nil {
		return fail()
	}
	s.enabled = false
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	demos := make(map[demo.TrafficIdentity]demo.ServingDemo)
	installed := true
	hosts := make(map[string]int)
	identities := make(map[demo.TrafficIdentity]int)
	for _, d := range c.Demos {
		hosts[d.Identity.Host]++
		identities[d.Identity]++
	}
	for _, d := range c.Demos {
		id := d.Identity
		if !validTrafficIdentity(id) || !d.Caps.Valid() || d.ExpiresAt <= now.Unix() || !strings.HasSuffix(id.Host, "."+w.cfg.Domain) || strings.Contains(strings.TrimSuffix(id.Host, "."+w.cfg.Domain), ".") || identities[id] != 1 || hosts[id.Host] != 1 || s.retired[id] {
			continue
		}
		if w.reg != nil {
			rt, err := w.reg.Get(id.Host)
			if err != nil {
				installed = false
				continue
			}
			if rt != nil && (rt.FleetBox != w.box || rt.DemoID != id.ID || rt.DemoLifetime != id.Lifetime || rt.DemoExpiresAt != d.ExpiresAt) {
				continue
			}
		}
		if d.Initialize {
			if err := w.traffic.Initialize(ctx, id, d.Caps); err != nil {
				if !errors.Is(err, demo.ErrTrafficUnavailable) && !errors.Is(err, sql.ErrNoRows) {
					installed = false
				}
				continue
			}
		} else if err := w.traffic.checkAssignment(ctx, id, d.Caps); err != nil {
			if !errors.Is(err, demo.ErrTrafficUnavailable) && !errors.Is(err, sql.ErrNoRows) {
				installed = false
			}
			continue
		}
		demos[id] = d
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return fail()
	}
	err = w.traffic.transaction(ctx, func(conn *sql.Conn) error {
		var previous int64
		err := conn.QueryRowContext(ctx, `SELECT revision FROM demo_control WHERE id=1`).Scan(&previous)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if previous > c.Revision {
			return demo.ErrTrafficUnavailable
		}
		_, err = conn.ExecContext(ctx, `INSERT INTO demo_control(id,revision,state) VALUES(1,?,?) ON CONFLICT(id) DO UPDATE SET revision=excluded.revision,state=excluded.state`, c.Revision, raw)
		return err
	})
	if err != nil {
		return fail()
	}
	now = observed.Add(time.Since(entered))
	if now.Unix() >= c.ValidUntil || !now.Before(sent.Add(30*time.Second)) || !s.observeClock() {
		return fail()
	}
	until := sent.Add(30 * time.Second)
	// Use the supplied wall reading, retaining its monotonic component.
	if absolute := now.Add(time.Unix(c.ValidUntil, 0).Sub(now)); absolute.Before(until) {
		until = absolute
	}
	if s.cancel != nil {
		if !c.Enabled || !w.cfg.EdgeProtections {
			s.cancel()
		} else {
			for id, old := range s.demos {
				if _, ok := demos[id]; !ok || old.ExpiresAt <= now.Unix() {
					s.cancel(id)
				}
			}
		}
	}
	s.demos = demos
	s.revision, s.ack, s.deadline = c.Revision, 0, c.ValidUntil
	// Storage failures must leave Initialize pending at the console. Clear
	// even an earlier ack of this revision until a later control succeeds.
	if installed {
		s.ack = c.Revision
	}
	s.until = until
	s.sessionHealthy = true
	s.enabled = c.Enabled && w.cfg.EdgeProtections
	return nil
}

func (w *demoWorker) demoServingAllowed(rt registry.Route, now time.Time) bool {
	entered := time.Now()
	s := &w.serving
	s.mu.Lock()
	defer s.mu.Unlock()
	now = now.Add(time.Since(entered))
	if !s.connected || !s.enabled {
		return false
	}
	if !s.observeClock() {
		return false
	}
	id := demo.TrafficIdentity{ID: rt.DemoID, Lifetime: rt.DemoLifetime, Host: rt.Host}
	d, ok := s.demos[id]
	return s.connected && s.enabled && now.Before(s.until) && now.Unix() < s.deadline && ok && !s.retired[id] && s.claimHeld[id] == "" && d.ExpiresAt == rt.DemoExpiresAt && now.Unix() < d.ExpiresAt && rt.FleetBox == w.box && rt.FleetBox != "" && rt.Region == "fleet/"+w.cfg.Fleet && rt.Account == w.cfg.Account && rt.HoldOp == "" && !registry.IsHold(rt.Status)
}

func (w *demoWorker) fenceDemoServing(ctx context.Context, id demo.TrafficIdentity) error {
	s := &w.serving
	w.demoServingGate().Lock()
	defer w.demoServingGate().Unlock()
	s.mu.Lock()
	if s.retired == nil {
		s.retired = make(map[demo.TrafficIdentity]bool)
	}
	s.retired[id] = true
	delete(s.demos, id)
	s.mu.Unlock()
	if s.cancel != nil {
		s.cancel(id)
	}
	if w.traffic == nil {
		return demo.ErrTrafficUnavailable
	}
	return w.traffic.Fence(ctx, id)
}

func (w *demoWorker) demoControlInstalled() bool {
	w.serving.mu.Lock()
	defer w.serving.mu.Unlock()
	return w.serving.connected && w.serving.ack > 0
}

func (w *demoWorker) demoServingGate() *sync.RWMutex {
	if w.trafficGate != nil {
		return w.trafficGate
	}
	return &w.serving.gate
}

func (w *demoWorker) demoJobAllowed(j demobuild.Job, now time.Time) bool {
	if w.reg != nil {
		rt, err := w.reg.Get(j.Host)
		if err != nil || (rt != nil && (rt.HoldOp != "" || registry.IsHold(rt.Status))) {
			return false
		}
	}
	entered := time.Now()
	s := &w.serving
	s.mu.Lock()
	defer s.mu.Unlock()
	now = now.Add(time.Since(entered))
	id := demo.TrafficIdentity{ID: j.DemoID, Lifetime: j.Lifetime, Host: j.Host}
	d, ok := s.demos[id]
	if !s.observeClock() {
		return false
	}
	return s.connected && s.enabled && s.ack > 0 && now.Before(s.until) && now.Unix() < s.deadline && ok && !s.retired[id] && s.claimHeld[id] == "" && now.Unix() < d.ExpiresAt
}

// Sample the wall clock under mu, so scheduling cannot reorder observations.
// Request timestamps are used for expiry only, never as rollback evidence.
func (s *demoServingState) observeClock() bool {
	now := time.Now()
	if s.wallNow != nil {
		now = s.wallNow()
	}
	wall := now.UnixNano()
	if wall < s.lastWall {
		s.enabled = false
		s.ack = 0
		return false
	}
	s.lastWall = wall
	return true
}

func (w *demoWorker) demoReconnectDelay(previous time.Duration) time.Duration {
	w.serving.mu.Lock()
	defer w.serving.mu.Unlock()
	if w.serving.sessionHealthy || previous == 0 {
		return time.Second
	}
	return min(previous*2, 15*time.Second)
}
