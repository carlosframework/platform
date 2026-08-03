// Ported from lchat activator.go (the s3Backend half) and the exec/env/health
// helpers it leaned on from lchat control.go and versions.go.
package activator

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// spawnHealthTimeout bounds how long a spawned instance may take to bind its
// socket and answer. A var so tests can shrink the failure path.
var spawnHealthTimeout = 30 * time.Second

// ExecBackend is the production Backend: leases + restore via the lease
// package's litestream primitives, processes via exec of the same versioned
// binary a systemd unit would run — `<OptDir>/live/<host>` with the
// `<DataDir>/<host>.env` EnvironmentFile.
type ExecBackend struct {
	Cfg Config
	// OptDir is the on-box install root: the version store and the
	// per-instance "live" symlinks live under it (/opt/carlos in production;
	// a struct field, never hardcoded, so tests point it at a temp dir).
	OptDir string
	// DataDir holds each instance's DB and env files (<host>.db, <host>.env,
	// <host>-sidecar.env) — /data in production.
	DataDir string
	// Materialize, when non-nil, stages a binary and points the host's live
	// symlink at it via an external mechanism instead of the backend doing
	// filesystem work itself — Eleven needed this because its router ran
	// sandboxed (ProtectSystem=strict) and couldn't write to /opt itself.
	// With it nil, a missing live symlink is an error: Eleven fell back to
	// staging its OWN binary (instance and control binary were one program),
	// but a carlos app is a separate binary from the release store — there is
	// nothing sensible to invent here, and the adopt pass owns the symlinks.
	Materialize func(ctx context.Context, host string) error
	// Cache, when non-nil, gets a purge listener started for each spawned
	// instance so it can invalidate its own cached responses right after a
	// write. Nil disables this — no purge listener, no error.
	Cache *edge.Cache
}

var _ Backend = (*ExecBackend)(nil)

func (b *ExecBackend) liveDir() string             { return filepath.Join(b.OptDir, "live") }
func (b *ExecBackend) liveLink(host string) string { return filepath.Join(b.liveDir(), host) }
func (b *ExecBackend) defaultDBPath(host string) string {
	return filepath.Join(b.DataDir, host+".db")
}

// LiveVersion reports the version host's live symlink currently points at, or
// "" (no error) if the host hasn't been put under version management yet. It
// doubles as the Service's convergence-sweep seam — New picks it up via an
// optional interface.
//
// Delegated to release.LiveVersion rather than reading the parent directory,
// because the version store gained an account level: a migrated tenant's link
// is <opt>/versions/<ver>/<acct>/<app>, and "the parent dir" there is the
// account SQID. ConvergeDecision compares this against the route's version,
// so returning a sqid would convince it that every migrated tenant was
// converged forever — a tenant that silently stops taking deploys. One
// definition of "which segment is the version", in one place.
func (b *ExecBackend) LiveVersion(host string) (string, error) {
	return release.LiveVersion(b.OptDir, host)
}

// Acquire claims the per-host single-writer lease. A contested lease is
// re-surfaced as errLeaseHeld (never a litestream type — the lease package's
// *HeldError is this package's only view of it) so the edge can 503 with a
// Retry-After that tracks the holder's expiry.
func (b *ExecBackend) Acquire(ctx context.Context, rt registry.Route) (Lease, error) {
	host := rt.Host
	held, err := lease.Acquire(ctx, b.Cfg.Bucket, b.Cfg.hibernatePrefix(host), b.Cfg.Region)
	if err != nil {
		var he *lease.HeldError
		if errors.As(err, &he) {
			retry := time.Until(he.ExpiresAt)
			if retry < time.Second {
				retry = time.Second
			}
			return nil, &errLeaseHeld{holder: he.Owner, retryAfter: retry}
		}
		return nil, err
	}
	return &execLease{held: held, defaultDB: b.defaultDBPath(host)}, nil
}

// execLease adapts *lease.Held to the Lease seam.
type execLease struct {
	held      *lease.Held
	defaultDB string // used when the route carries no DBPath
}

func (l *execLease) Replicate(ctx context.Context, dbPath string, syncInterval time.Duration) (Rep, error) {
	if dbPath == "" {
		dbPath = l.defaultDB
	}
	rep, err := l.held.Replicate(ctx, dbPath, syncInterval)
	if err != nil {
		return nil, err
	}
	return rep, nil
}

func (l *execLease) Release(ctx context.Context) error { return l.held.Release(ctx) }

func (b *ExecBackend) Restore(ctx context.Context, rt registry.Route) error {
	host, dbPath := rt.Host, rt.DBPath
	if dbPath == "" {
		dbPath = b.defaultDBPath(host)
	}
	if _, err := os.Stat(dbPath); err == nil {
		return nil // warm cache — see doWake
	} else if !os.IsNotExist(err) {
		return err
	}
	// The DB is gone, so any leftover litestream sidecar state (meta dirs,
	// WAL/SHM) describes a database that no longer exists — litestream's own
	// recovery guidance is to delete it. Clear it so the restored copy starts
	// a clean lineage. Two meta dirs: litestream's default suffix ("-litestream",
	// its MetaDirSuffix — spelled out because this package never imports
	// litestream) as any box-wide backup replicator would use, and the lease
	// package's activator-scoped ".activator-<db>-litestream".
	for _, p := range []string{dbPath + "-wal", dbPath + "-shm"} {
		_ = os.Remove(p)
	}
	_ = os.RemoveAll(dbPath + "-litestream")
	_ = os.RemoveAll(filepath.Join(filepath.Dir(dbPath), ".activator-"+filepath.Base(dbPath)+"-litestream"))

	restored, err := lease.Restore(ctx, dbPath, b.Cfg.Bucket, b.Cfg.hibernatePrefix(host), b.Cfg.Region)
	if err != nil {
		return err
	}
	if restored {
		log.Printf("activator: restored %s from s3://%s/%s", host, b.Cfg.Bucket, b.Cfg.hibernatePrefix(host))
	} else {
		// Never replicated: a brand-new instance boots fresh and creates its
		// own DB — the register-only create path (provisioning as a metadata
		// write) landing on its first wake.
		log.Printf("activator: no replica for %s in s3://%s/%s — booting fresh", host, b.Cfg.Bucket, b.Cfg.hibernatePrefix(host))
	}
	return nil
}

// NextDue asks the (still-running) instance for its earliest pending scheduled
// delivery over its socket. The endpoint is admin-gated like every instance
// data endpoint, so present the instance's own admin token — read from the
// same env file the spawn path hands the child (the activator holds it either
// way).
func (b *ExecBackend) NextDue(ctx context.Context, rt registry.Route) (int64, error) {
	fileEnv, err := readEnvFile(filepath.Join(b.DataDir, rt.Host+".env"))
	if err != nil {
		return 0, fmt.Errorf("read env file: %w", err)
	}
	token := fileEnv["CARLOS_ADMIN_TOKEN"]
	if token == "" {
		return 0, errors.New("no CARLOS_ADMIN_TOKEN in env file")
	}
	req, err := http.NewRequestWithContext(ctx, "GET", "http://carlos/api/next-due", nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := socketClient(rt.Socket).Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("GET /api/next-due: HTTP %d", resp.StatusCode)
	}
	var body struct {
		Due int64 `json:"due"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<12)).Decode(&body); err != nil {
		return 0, fmt.Errorf("decode /api/next-due: %w", err)
	}
	return body.Due, nil
}

// ensureLiveLink verifies host's live symlink (<OptDir>/live/<host> → a staged
// version) exists before the exec, routing a missing one through the
// Materialize hook when configured. A materialize failure (e.g. the staging
// mechanism unreachable) must propagate — the exact live symptom found
// 2026-07-13 in Eleven (a 503 "instance failed to wake"), never silently
// swallowed into "looks fine, wakes anyway."
func (b *ExecBackend) ensureLiveLink(ctx context.Context, host string) error {
	bin := b.liveLink(host)
	if _, err := os.Stat(bin); err == nil {
		return nil
	}
	if b.Materialize != nil {
		if err := b.Materialize(ctx, host); err != nil {
			return fmt.Errorf("materialize live symlink for %s: %w", host, err)
		}
		return nil
	}
	return fmt.Errorf("no live binary for %s (%s missing and no Materialize hook)", host, bin)
}

func (b *ExecBackend) Start(ctx context.Context, rt registry.Route) (Proc, string, error) {
	host := rt.Host
	dbPath := rt.DBPath
	if dbPath == "" {
		dbPath = b.defaultDBPath(host)
	}

	// Exec exactly what a systemd unit would: the per-instance live symlink
	// (<OptDir>/live/<host> → a staged version), same --socket/--db flags,
	// same EnvironmentFile.
	bin := b.liveLink(host)
	if err := b.ensureLiveLink(ctx, host); err != nil {
		return nil, "", err
	}

	// Two env layers, both optional like the unit's "-" prefix: the
	// sync-owned bucket config underneath, the instance's own file on
	// top (it wins conflicts — see mergeEnv).
	cfgEnv, err := readEnvFile(filepath.Join(b.DataDir, host+".config.env"))
	if err != nil && !os.IsNotExist(err) {
		return nil, "", fmt.Errorf("read config env file: %w", err)
	}
	ownEnv, err := readEnvFile(filepath.Join(b.DataDir, host+".env"))
	if err != nil && !os.IsNotExist(err) {
		return nil, "", fmt.Errorf("read env file: %w", err)
	}
	fileEnv := mergeEnv(cfgEnv, ownEnv)

	// The control socket reaches the child through its ENVIRONMENT, never as a
	// CLI flag: every app binary built before this feature existed parses its
	// flags with flag.ExitOnError, which exits 2 on an unrecognized flag — so
	// passing --control-socket would refuse to start every app that hasn't
	// also shipped support for it, a fleet-wide outage on agent upgrade. An
	// environment variable a binary doesn't know about is simply ignored.
	// Only set when there's actually a purge listener to talk to, so the
	// child's environment stays honest about what exists.
	controlSocket := rt.Socket + ".control"
	// Both purge-channel vars are AGENT-OWNED in BOTH directions: set when the
	// channel exists, and REMOVED when it does not. The removal half is not
	// decoration. fileEnv is tenant-supplied — <host>.config.env comes from the
	// bucket via `carlos env`, <host>.env is the instance's own file — so
	// without the else branch a tenant could put CARLOS_PURGE=header (or worse,
	// CARLOS_CONTROL_SOCKET=/some/path) in its own config and have it survive
	// into the child on a box with NO cache. The app would then be told a purge
	// channel exists when none does: an app that trusts the var skips its own
	// invalidation and serves stale content forever, and a socket path a tenant
	// chose is a name the agent never vouched for.
	//
	// "A variable naming a channel must not be set where that channel does
	// nothing" only holds if the agent is the sole author of those names.
	//
	// CARLOS_PURGE is ADVISORY: it tells the app that this box's edge reads the
	// Carlos-Purge response header (internal/edge/purge_header.go), so the app
	// can log or branch on it — but the channel works whether or not the app
	// ever reads the variable, because a header the edge understands is inert
	// when the app never emits it and honoured when it does. That is what makes
	// the rollout ordering harmless. It does not replace the socket channel;
	// both are live for exec-backed instances, and converging them is deferred
	// (spec §10.3).
	childVars := fileEnv
	if b.Cache != nil {
		childVars = withVar(childVars, "CARLOS_CONTROL_SOCKET", controlSocket)
		childVars = withVar(childVars, "CARLOS_PURGE", "header")
	} else {
		childVars = withoutVars(childVars, "CARLOS_CONTROL_SOCKET", "CARLOS_PURGE")
	}
	cmd := exec.Command(bin, "--socket", rt.Socket, "--db", dbPath)
	cmd.Env = childEnv(childVars)
	// The child logs through the agent's own stderr/stdout (journald under
	// systemd); there's no per-instance unit to own a log stream anymore.
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	// Record the build we're about to exec — read the symlink immediately before
	// Start() so it names the version the kernel will resolve. Reading it here,
	// rather than back in wake() after the health wait, closes a real window: a
	// concurrent ship's repoint during the up-to-30s wait would otherwise make
	// us record the NEW target while this child runs the OLD binary, and the
	// sweep would then think it's already converged and never cycle it. The
	// residual sub-exec race (a repoint between this read and Start) is in the
	// safe direction — we'd record the older version, so the sweep cycles once
	// too often rather than never. Empty on a read error: the sweep won't cycle.
	spawnVer, _ := b.LiveVersion(host)
	if err := cmd.Start(); err != nil {
		return nil, "", err
	}

	p := &childProc{cmd: cmd, done: make(chan struct{})}
	if b.Cache != nil {
		// A fresh process for this host is exactly the moment its cached
		// content becomes suspect: a deploy/redeploy means new code and
		// potentially new pages, and nothing else would invalidate them until
		// their TTL ran out. Drop the whole host's entries before the new
		// process serves its first request.
		if n := b.Cache.PurgeHost(rt.Host); n > 0 {
			log.Printf("activator: purged %d cached response(s) for %s on spawn", n, rt.Host)
		}
		pl, err := edge.ListenPurge(controlSocket, rt.Host, b.Cache)
		if err != nil {
			// Not fatal to the wake — the instance still serves requests, it
			// just can't purge its own cache until the next restart. A
			// stuck-stale cache self-heals via the safety-net TTL anyway.
			log.Printf("activator: purge listener for %s: %v (continuing without it)", rt.Host, err)
		} else {
			p.purge = pl
		}
	}
	go func() {
		p.err = cmd.Wait()
		close(p.done)
	}()

	if err := waitHealthyCtx(ctx, rt.Socket, spawnHealthTimeout); err != nil {
		stopCtx, cancel := context.WithTimeout(context.Background(), actStopTimeout)
		defer cancel()
		_ = p.Stop(stopCtx)
		return nil, "", err
	}
	return p, spawnVer, nil
}

// childEnv approximates a systemd unit's environment from inside the agent:
// inherit the process env but strip every CARLOS_* var first, so the agent's
// own config (hibernation, registry, tokens) can never leak into a child;
// then layer the child's EnvironmentFile on top. A nil fileEnv (no env file,
// like the unit's "-" prefix) yields just the cleaned inherit.
func childEnv(fileEnv map[string]string) []string {
	env := make([]string, 0, 32)
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "CARLOS_") {
			continue
		}
		env = append(env, kv)
	}
	for k, v := range fileEnv {
		env = append(env, k+"="+v)
	}
	return env
}

// withVar returns a copy of env with key=value added — a copy, so the
// caller's map (an EnvironmentFile's parsed contents) is never mutated.
func withVar(env map[string]string, key, value string) map[string]string {
	out := make(map[string]string, len(env)+1)
	for k, v := range env {
		out[k] = v
	}
	out[key] = value
	return out
}

// withoutVars returns a copy of env with keys removed — the mirror of withVar,
// and the half that makes an agent-owned variable actually agent-owned. Absent
// it, "the agent decides whether this var is set" is only true when the agent
// sets it; a tenant supplying the same name in its own env file wins by
// default. Same copy discipline as withVar: the caller's map is never mutated.
//
// This package keeps its own agent-owned list inline (the two names above,
// at the b.Cache != nil branch) rather than sharing one with
// internal/appconfig's agentOwned (agentvars.go), which the unit-tenant sync
// path uses for the same purpose — the two lists must not drift apart.
func withoutVars(env map[string]string, keys ...string) map[string]string {
	out := make(map[string]string, len(env))
	for k, v := range env {
		out[k] = v
	}
	for _, k := range keys {
		delete(out, k)
	}
	return out
}

// mergeEnv composes the child's env-file layers: base (the sync-owned
// <host>.config.env, bucket-derived) under overlay (the instance's own
// <host>.env). The overlay wins every conflict — CARLOS_ADMIN_TOKEN
// lives only in the instance file and must never be clobberable from
// the bucket, and a box-local override deliberately beats central
// config. Returns a fresh map; inputs are never mutated.
func mergeEnv(base, overlay map[string]string) map[string]string {
	out := make(map[string]string, len(base)+len(overlay))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range overlay {
		out[k] = v
	}
	return out
}

// sidecarEnvPath: the host's sidecar EnvironmentFile,
// <DataDir>/<host>-sidecar.env (Eleven's <host>-bot.env, renamed).
func (b *ExecBackend) sidecarEnvPath(host string) string {
	return filepath.Join(b.DataDir, host+"-sidecar.env")
}

// HasSidecar: a host has a sidecar iff its sidecar EnvironmentFile exists.
// Derived from the filesystem on purpose, the way systemd units would do it:
// no registry column to drift from what's actually staged.
func (b *ExecBackend) HasSidecar(rt registry.Route) bool {
	_, err := os.Stat(b.sidecarEnvPath(rt.Host))
	return err == nil
}

// StartSidecar execs the host's live symlink with `sidecar run` under the
// sidecar's EnvironmentFile, CARLOS_*-clean like the instance spawn. No
// health wait — the sidecar is a pure outbound client with no socket to
// probe; its own connect/backoff loop absorbs a slow instance. The live
// symlink exists by now: the instance spawn checked it. The ctx is unused (an
// exec doesn't block); it's here for the backend seam's symmetry.
func (b *ExecBackend) StartSidecar(_ context.Context, rt registry.Route) (Proc, error) {
	fileEnv, err := readEnvFile(b.sidecarEnvPath(rt.Host))
	if err != nil {
		return nil, fmt.Errorf("read sidecar env: %w", err)
	}
	cmd := exec.Command(b.liveLink(rt.Host), "sidecar", "run")
	cmd.Env = childEnv(fileEnv)
	// Like the instance child: logs through the agent's own streams (journald
	// under systemd) — no per-host unit owns a log stream anymore.
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	p := &childProc{cmd: cmd, done: make(chan struct{})}
	go func() {
		p.err = cmd.Wait()
		close(p.done)
	}()
	return p, nil
}

// socketClient returns an HTTP client that dials an instance's unix socket
// (request URLs use the placeholder host http://carlos).
func socketClient(socket string) *http.Client {
	return &http.Client{
		Timeout: 3 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", socket)
			},
		},
	}
}

// waitHealthy blocks until the instance answers an HTTP request on its socket,
// or the timeout elapses. It retries, so it's robust to the restart window
// (socket briefly absent, or a stale socket left by an abruptly-killed old
// process) — and a broken binary that never becomes healthy fails the wake.
func waitHealthy(socket string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	client := socketClient(socket)
	var last error
	for time.Now().Before(deadline) {
		resp, err := client.Get("http://carlos/")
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

// waitHealthyCtx is waitHealthy bounded by ctx as well as its own timeout, so
// an aborted wake doesn't keep probing a socket nobody wants anymore.
func waitHealthyCtx(ctx context.Context, socket string, timeout time.Duration) error {
	done := make(chan error, 1)
	go func() { done <- waitHealthy(socket, timeout) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// readEnvFile parses a KEY=value EnvironmentFile (blank lines and #comments
// ignored).
func readEnvFile(path string) (map[string]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	m := map[string]string{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if k, v, ok := strings.Cut(line, "="); ok {
			m[strings.TrimSpace(k)] = strings.TrimSpace(v)
		}
	}
	return m, sc.Err()
}

// childProc is a spawned child: SIGTERM starts the instance's own graceful
// drain; SIGKILL only if it overstays.
type childProc struct {
	cmd   *exec.Cmd
	done  chan struct{}
	err   error
	purge *edge.PurgeListener // nil if b.Cache was nil or ListenPurge failed
}

func (p *childProc) Exited() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

func (p *childProc) Stop(ctx context.Context) error {
	if p.purge != nil {
		p.purge.Close()
	}
	if p.Exited() {
		return nil
	}
	if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil {
		if errors.Is(err, os.ErrProcessDone) { // lost the race with its own exit
			<-p.done
			return nil
		}
		return err
	}
	select {
	case <-p.done:
		return nil
	case <-ctx.Done():
		_ = p.cmd.Process.Kill()
		<-p.done
		return fmt.Errorf("instance did not exit on SIGTERM; killed")
	}
}
