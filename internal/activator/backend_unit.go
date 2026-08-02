// Unit-backed tenants: hibernation for whole-app instances whose process
// manager stays systemd (carlos-app@<host>.service — DynamicUser,
// StateDirectory) rather than the agent. The activator still owns WHEN the
// process runs — stopped after the idle window, started when a request
// arrives, the edge holding that request while the unit boots and its
// upstream turns healthy — but the HOW is systemctl, behind the Systemctl
// seam so the state-machine tests need no systemd.
//
// The lease/replication seams are satisfied by inert implementations, on
// purpose — this is a deliberate division of labor, not a shortcut:
//
//   - A unit tenant's data lives in its DynamicUser-owned state dir
//     (/var/lib/carlos-app/<host>, 0700) which the agent, as user carlos,
//     cannot read — so the agent can neither restore it nor run litestream
//     over it. Its replication belongs to the box-wide carlos-litestream
//     unit (root), which streams changes continuously whether the tenant is
//     awake or asleep. That IS the snapshot-on-sleep story here: a stop only
//     happens after a full idle window, so streaming replication shipped the
//     final writes long before the unit goes down.
//
//     WHAT THIS ACTUALLY REQUIRES from the operator: box-wide litestream
//     (ops.FleetDBs) has no platform-wide convention for a unit tenant's
//     database filename inside its state dir — that filename is the APP's
//     own choice, unlike the dataDir/<host>.db convention exec children
//     get for free — so it can only replicate a unit tenant whose route
//     was added with an explicit `carlos add -backing unit -db <path>`.
//     `-hibernate` unit routes REQUIRE -db (cli.go's runAdd enforces it:
//     going unreplicated there is a genuine data-loss risk, the moment the
//     unit is ever stopped for idleness, not just a missed nicety).
//     Non-hibernating unit routes do NOT enforce it — -db is strongly
//     recommended but stays the operator's unchecked call, and a route
//     added without it is silently replicated by nobody. See
//     ops.FleetDBs's own doc comment for the mechanics.
//
//   - There is no lease to trade: the unit exists on exactly one box (its
//     state dir is that box's disk) and the box replicator never hands
//     ownership off, so wake/sleep is not a writer handoff. When unit
//     tenants go multi-box, a real lease slots in through this same seam.
//
// Pairing with carlos-app@.socket (see internal/host/units): with the
// tenant's socket unit enabled, systemd holds the listener bound across
// stops, so the edge's unix dial never hits the socket-absent window — and a
// connection while the service is stopped starts it (wake-on-connect). The
// activator's wake path here remains the primary one because it is
// health-gated: a broken boot becomes a clean 503, not a connect that hangs
// in the listen backlog.
package activator

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// UnitName is the systemd unit backing a unit-backed tenant's route —
// carlos-app@<host>.service, the same instance name the adopt pass
// try-restarts for non-hibernating tenants.
func UnitName(host string) string { return "carlos-app@" + host + ".service" }

// UnitBackend is the Backend for routes with Backing == registry.BackingUnit.
type UnitBackend struct {
	// Systemctl runs one systemctl verb against a unit — the Proc-style seam
	// wrapping systemctl that keeps hibernation tests systemd-free. Nil = the
	// real systemctl binary.
	Systemctl func(ctx context.Context, verb, unit string) error
	// OptDir is the on-box install root (the live/<host> symlinks) — same
	// layout as ExecBackend's, read for spawnVersion so build convergence
	// cycles awake unit tenants exactly like exec children.
	OptDir string
	// WaitHealthy blocks until the tenant answers HTTP on its upstream
	// (rt.Socket, else rt.Addr). Nil = the package's socket/TCP prober with
	// the standard spawnHealthTimeout. A seam so unit tests need no listener.
	WaitHealthy func(ctx context.Context, rt registry.Route) error
	// Cache, when non-nil, gets a purge listener started for each started
	// unit tenant (at rt.Socket + ".control", same convention
	// ExecBackend.Start uses) so it can invalidate its own cached responses
	// right after a write. Nil disables this — no purge listener, no error —
	// matching ExecBackend.Cache's convention exactly. Only wired when the
	// route also carries a Socket: an Addr-only tenant has no socket-adjacent
	// path to hang a control socket off of.
	Cache *edge.Cache
	// ControlEnvDir is where writeControlEnv stages a started unit tenant's
	// control-socket env snippet — /run/carlos/apps in production (see
	// writeControlEnv's doc comment for why that directory and not
	// /etc/carlos/apps), a temp dir in tests. Required whenever Cache is
	// non-nil; unused otherwise.
	ControlEnvDir string
}

var _ Backend = (*UnitBackend)(nil)

func (b *UnitBackend) systemctl(ctx context.Context, verb, unit string) error {
	if b.Systemctl != nil {
		return b.Systemctl(ctx, verb, unit)
	}
	out, err := exec.CommandContext(ctx, "systemctl", verb, unit).CombinedOutput()
	if err != nil {
		return fmt.Errorf("systemctl %s %s: %v: %s", verb, unit, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// LiveVersion mirrors ExecBackend.LiveVersion — the unit's ExecStart is the
// same live/<host> symlink the adopt pass repoints, so convergence reads the
// same layout, through the same one definition of which path segment is the
// version (see ExecBackend.LiveVersion for why that matters now).
func (b *UnitBackend) LiveVersion(host string) (string, error) {
	return release.LiveVersion(b.OptDir, host)
}

// Acquire returns the inert lease (see the package comment: replication
// ownership stays with the root carlos-litestream unit, and a single box's
// unit has no writer handoff to guard).
func (b *UnitBackend) Acquire(context.Context, registry.Route) (Lease, error) {
	return unitLease{}, nil
}

// Restore is a no-op: the tenant's state dir persists on the box, and
// disaster recovery is a litestream restore run by the operator as root —
// the agent can't touch a DynamicUser's 0700 state dir either way.
func (b *UnitBackend) Restore(context.Context, registry.Route) error { return nil }

// Start brings the unit up and holds until its upstream answers — the
// health gate that makes the edge-mediated wake strictly better than bare
// socket activation (a broken boot becomes a clean 503, not a connect
// parked in the listen backlog). A start against an already-running unit is
// systemd's no-op, which is what lets a fresh agent re-adopt tenants left
// awake by its previous incarnation. No live-symlink precheck: if the
// binary is missing the unit's exec fails, the health wait times out, and
// the stop below puts the unit back down.
func (b *UnitBackend) Start(ctx context.Context, rt registry.Route) (Proc, string, error) {
	unit := UnitName(rt.Host)
	// Read the symlink before the start, same fail-safe direction as
	// ExecBackend: a concurrent repoint at worst records the older version
	// (one extra convergence cycle), never the newer (a stale child the
	// sweep would think converged).
	spawnVer, _ := b.LiveVersion(rt.Host)

	// Wire the purge channel BEFORE systemctl start: systemd reads a unit's
	// EnvironmentFile directives at start time, so the control env snippet
	// must already be on disk, and the listener must already be bound, before
	// the tenant can possibly try to dial it. See writeControlEnv's doc
	// comment for why this exists as a second, agent-writable file rather
	// than going through appconfig.
	var pl *edge.PurgeListener
	if b.Cache != nil && rt.Socket != "" {
		// A unit coming up is the same kind of moment ExecBackend.Start's
		// spawn is: the code behind the host may have changed while it was
		// stopped, so whatever's cached for it is suspect. Drop it before the
		// unit serves anything.
		if n := b.Cache.PurgeHost(rt.Host); n > 0 {
			log.Printf("activator: purged %d cached response(s) for %s on unit start", n, rt.Host)
		}
		controlSocket := rt.Socket + ".control"
		if err := b.writeControlEnv(rt.Host, controlSocket); err != nil {
			// Not fatal to the start — the unit still starts and serves
			// requests via its ordinary appconfig env, it just won't learn
			// the control socket until a start that manages to write this
			// file. A cache that never hears a purge still self-heals via
			// the TTL ceiling, same fallback ExecBackend.Start leans on for a
			// failed ListenPurge.
			log.Printf("activator: control env for %s: %v (continuing without purge wiring)", rt.Host, err)
		} else if p, err := edge.ListenPurge(controlSocket, rt.Host, b.Cache); err != nil {
			log.Printf("activator: purge listener for %s: %v (continuing without it)", rt.Host, err)
		} else {
			pl = p
		}
	}

	if err := b.systemctl(ctx, "start", unit); err != nil {
		if pl != nil {
			pl.Close()
		}
		return nil, "", err
	}
	if err := b.waitHealthy(ctx, rt); err != nil {
		stopCtx, cancel := context.WithTimeout(context.Background(), actStopTimeout)
		defer cancel()
		_ = b.systemctl(stopCtx, "stop", unit)
		if pl != nil {
			pl.Close()
		}
		return nil, "", err
	}
	return &unitProc{b: b, unit: unit, purge: pl}, spawnVer, nil
}

// writeControlEnv stages host's control-socket env snippet at
// <ControlEnvDir>/<host>.env — the single line CARLOS_CONTROL_SOCKET=
// controlSocket. It exists because a unit tenant, unlike an ExecBackend
// child, is never exec'd by this process: there is no cmd.Env to hand the
// variable through directly, only whatever systemd reads out of the unit's
// EnvironmentFile directives at start time.
//
// This deliberately does NOT go through the appconfig/adopt machinery
// (internal/appconfig) that owns /etc/carlos/apps/<host>.env: that path is
// root-run (see RunAdopt's doc comment — "the ONLY place config sync may
// run, because it writes /etc/carlos/apps and restarts units"), and
// entangling this platform-internal wiring with the operator-facing secrets
// system would mean either running the agent as root too or teaching adopt
// about a concern that isn't app configuration at all. Instead this writes a
// SECOND, independent file under ControlEnvDir (/run/carlos/apps in
// production), which bootstrap.go's tmpfilesConf already makes carlos-owned
// (0750) — the same directory the carlos-app@.socket unit binds each
// tenant's public socket under, so the agent (running as that same carlos
// user) can already write there with no privilege change.
//
// For this to actually reach the unit, carlos-app@.service needs a second,
// LATER EnvironmentFile=-/run/carlos/apps/%i.env line (after the existing
// appconfig one, so this platform-owned value always wins if an app's own
// env ever collided on the same key — it has no legitimate reason to). The
// leading "-" on both EnvironmentFile lines means a missing file is not a
// unit failure, so this is a harmless no-op on any box whose installed unit
// predates that line (Cache would also be nil there in that case, since
// nothing exists yet to hand a working control socket to).
func (b *UnitBackend) writeControlEnv(host, controlSocket string) error {
	if err := os.MkdirAll(b.ControlEnvDir, 0o750); err != nil {
		return err
	}
	path := filepath.Join(b.ControlEnvDir, host+".env")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte("CARLOS_CONTROL_SOCKET="+controlSocket+"\n"), 0o640); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (b *UnitBackend) waitHealthy(ctx context.Context, rt registry.Route) error {
	if b.WaitHealthy != nil {
		return b.WaitHealthy(ctx, rt)
	}
	switch {
	case rt.Socket != "":
		return waitHealthyCtx(ctx, rt.Socket, spawnHealthTimeout)
	case rt.Addr != "":
		return waitHealthyAddrCtx(ctx, rt.Addr, spawnHealthTimeout)
	}
	return fmt.Errorf("route %s has neither socket nor addr to health-check", rt.Host)
}

// NextDue reports "nothing scheduled": the due-time probe is admin-gated by
// the instance's CARLOS_ADMIN_TOKEN, and a unit tenant's env file
// (/etc/carlos/apps/<host>.env) is root-0600 — unreadable to the agent by
// design. Unit tenants therefore sleep until a request; the due-time index
// stays exec-only until the contract grows an agent-readable channel.
func (b *UnitBackend) NextDue(context.Context, registry.Route) (int64, error) { return 0, nil }

// HasSidecar: sidecar co-spawn is exec-child machinery (the sidecar is the
// agent's own child, CARLOS_*-scrubbed); a unit tenant that wants a sidecar
// runs it inside its own unit.
func (b *UnitBackend) HasSidecar(registry.Route) bool { return false }

func (b *UnitBackend) StartSidecar(context.Context, registry.Route) (Proc, error) {
	return nil, errors.New("unit-backed tenants have no agent-managed sidecars")
}

// unitProc adapts the unit to the Proc seam.
type unitProc struct {
	b     *UnitBackend
	unit  string
	purge *edge.PurgeListener // nil if b.Cache was nil, rt.Socket was empty, or ListenPurge failed

	mu      sync.Mutex
	stopped bool
}

// Stop is `systemctl stop` — systemd runs the unit's own SIGTERM drain and
// the ctx bounds how long we wait for the job — plus closing the purge
// listener, mirroring childProc.Stop's purge.Close() for exec children, so a
// stopped unit tenant leaves no stray listening socket behind.
func (p *unitProc) Stop(ctx context.Context) error {
	if p.purge != nil {
		p.purge.Close()
	}
	err := p.b.systemctl(ctx, "stop", p.unit)
	p.mu.Lock()
	p.stopped = true
	p.mu.Unlock()
	return err
}

// Exited reports false until Stop: crash supervision belongs to systemd
// (Restart=always on the unit), so a crashed tenant restarts under its unit
// without the activator noticing — deliberately, because Exited is polled
// under a.mu on every request and sweep tick, and an exec'd `systemctl
// is-active` there would put a fork on the hot path. The trade-off: a unit
// wedged past its start rate limit looks awake until its idle window stops
// it (the edge's dials 502 meanwhile) — operator territory, exactly as it
// is for a non-hibernating unit today.
func (p *unitProc) Exited() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stopped
}

// unitLease / unitRep: the inert lease (rationale in the package comment).
type unitLease struct{}

func (unitLease) Replicate(context.Context, string, time.Duration) (Rep, error) {
	return unitRep{}, nil
}
func (unitLease) Release(context.Context) error { return nil }

type unitRep struct{}

func (unitRep) Err() error                  { return nil }
func (unitRep) Close(context.Context) error { return nil }

// waitHealthyAddr is waitHealthy for TCP upstreams (rt.Addr — unit tenants
// that can't accept a unix listener yet; see the carlos-app@.socket unit's
// fallback note).
func waitHealthyAddr(addr string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	client := &http.Client{Timeout: 3 * time.Second}
	var last error
	for time.Now().Before(deadline) {
		resp, err := client.Get("http://" + addr + "/")
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode < 500 {
				return nil
			}
			last = fmt.Errorf("unhealthy: HTTP %d", resp.StatusCode)
		} else {
			last = err
		}
		time.Sleep(150 * time.Millisecond)
	}
	return fmt.Errorf("instance not healthy within %s: %v", timeout, last)
}

func waitHealthyAddrCtx(ctx context.Context, addr string, timeout time.Duration) error {
	done := make(chan error, 1)
	go func() { done <- waitHealthyAddr(addr, timeout) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// SplitBackend composes the two production backends behind the one Backend
// seam the state machine sees: each call dispatches on the route's Backing,
// so exec children and unit tenants share the singleflight wakes, idle
// clock, due index, and convergence sweep without forking any of it.
type SplitBackend struct {
	Exec Backend // rt.Backing == "" — agent-spawned children (ExecBackend)
	Unit Backend // rt.Backing == registry.BackingUnit (UnitBackend)
}

var _ Backend = (*SplitBackend)(nil)

func (b *SplitBackend) pick(rt registry.Route) Backend {
	if rt.Backing == registry.BackingUnit {
		return b.Unit
	}
	return b.Exec
}

func (b *SplitBackend) Acquire(ctx context.Context, rt registry.Route) (Lease, error) {
	return b.pick(rt).Acquire(ctx, rt)
}
func (b *SplitBackend) Restore(ctx context.Context, rt registry.Route) error {
	return b.pick(rt).Restore(ctx, rt)
}
func (b *SplitBackend) Start(ctx context.Context, rt registry.Route) (Proc, string, error) {
	return b.pick(rt).Start(ctx, rt)
}
func (b *SplitBackend) NextDue(ctx context.Context, rt registry.Route) (int64, error) {
	return b.pick(rt).NextDue(ctx, rt)
}
func (b *SplitBackend) HasSidecar(rt registry.Route) bool { return b.pick(rt).HasSidecar(rt) }
func (b *SplitBackend) StartSidecar(ctx context.Context, rt registry.Route) (Proc, error) {
	return b.pick(rt).StartSidecar(ctx, rt)
}

// LiveVersion forwards to the exec side's reader when it has one — both
// backings share the live/<host> symlink layout, so one reader serves the
// convergence sweep for every host. (New picks this up via the optional
// interface, exactly as it does for a bare ExecBackend.)
func (b *SplitBackend) LiveVersion(host string) (string, error) {
	if lv, ok := b.Exec.(interface {
		LiveVersion(host string) (string, error)
	}); ok {
		return lv.LiveVersion(host)
	}
	return "", nil
}
