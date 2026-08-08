// Package cgroup gives each exec-backed child its own cgroup under the
// subtree systemd delegates to carlos-edge.service (Delegate= in the unit
// file), so the metrics sampler can report per-instance figures for routes
// that run as exec children of the agent — today those live inside the
// agent's own cgroup and can never show readings. Design:
// docs/superpowers/specs/2026-08-07-exec-child-accounting-design.md.
//
// The agent is NOT root: everything here works through ownership of the
// delegated subtree, never privilege. When delegation is absent (old unit
// file, a test, darwin) Setup returns a nil *Manager and every method on it
// degrades to today's behavior — fail toward absent readings, never toward
// a broken spawn path.
package cgroup

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
)

// execPrefix is the ONE definition of the per-host exec cgroup naming —
// activator.ExecName and the sampler's directory match both come through
// this package.
const execPrefix = "carlos-exec@"

// ExecName is the cgroup directory name — and therefore the metrics sample
// key — for an exec-backed host's children. Deliberately NOT dressed up as
// a fake ".service": an operator who takes a dashboard row to `systemctl
// status` must not be told a unit exists that doesn't.
func ExecName(host string) string { return execPrefix + host }

// IsExecName reports whether a cgroup directory name is one of our per-host
// exec cgroups: the carlos-exec@ prefix with a non-empty host after it.
func IsExecName(name string) bool {
	return strings.HasPrefix(name, execPrefix) && len(name) > len(execPrefix)
}

// ParseSelfCgroup extracts the cgroup v2 path from /proc/self/cgroup
// content — the "0::" unified-hierarchy line — relative (no leading slash),
// ready to join under /sys/fs/cgroup. Not-ok when there is no v2 line (a
// v1-only box) or the process sits in the root cgroup: neither is a subtree
// systemd could have delegated to us.
func ParseSelfCgroup(data string) (string, bool) {
	for _, line := range strings.Split(data, "\n") {
		rest, found := strings.CutPrefix(line, "0::")
		if !found {
			continue
		}
		p := strings.TrimPrefix(rest, "/")
		if p == "" {
			return "", false
		}
		return p, true
	}
	return "", false
}

// Manager owns the delegated subtree. A nil *Manager is the documented
// "no delegation" state: every method is nil-safe and degrades to today's
// behavior.
type Manager struct {
	root string
	logf func(string, ...any)
	// fallback, once latched, means clone3-into-cgroup is refused here (a
	// seccomp filter older than the syscall, an old kernel) and children are
	// started normally then moved by PID. A filter is static for the life of
	// the process, so retrying the syscall on every spawn buys nothing.
	fallback atomic.Bool
}

// Root is the delegated subtree's path — the sampler's third scan root.
// "" for a nil manager (no delegation): the sampler skips an empty root.
func (m *Manager) Root() string {
	if m == nil {
		return ""
	}
	return m.root
}

// Setup arms exec-child accounting for the running agent: resolve our own
// cgroup from /proc/self/cgroup and run the delegation dance there. Any
// failure — v1-only box, old unit file without Delegate=, a test, darwin —
// returns nil with one logged line, and every spawn behaves exactly as
// today. Fail toward absent readings, never toward a broken spawn path.
func Setup(logf func(string, ...any)) *Manager {
	b, err := os.ReadFile("/proc/self/cgroup")
	if err != nil {
		logf("agent: exec-child accounting disabled: %v", err)
		return nil
	}
	rel, ok := ParseSelfCgroup(string(b))
	if !ok {
		logf("agent: exec-child accounting disabled: no cgroup v2 path in /proc/self/cgroup")
		return nil
	}
	m, err := SetupAt(filepath.Join("/sys/fs/cgroup", rel), logf)
	if err != nil {
		logf("agent: exec-child accounting disabled (no delegated subtree — unit file without Delegate=?): %v", err)
		return nil
	}
	logf("agent: exec-child accounting armed (delegated subtree %s)", m.Root())
	return m
}

// SetupAt is the delegation dance against an explicit subtree root — the
// testable core Setup wraps, and the constructor activator tests use over a
// temp-dir fixture. Order matters: probe, move self to a leaf, THEN enable
// controllers — cgroup v2 refuses subtree_control writes while the cgroup
// itself still has member processes ("no internal processes").
func SetupAt(root string, logf func(string, ...any)) (*Manager, error) {
	// 1. Probe live delegation: both control files must be writable by us.
	// systemd chowns exactly these to User= when Delegate= is set; without
	// it this open is the cheap, side-effect-free "no" that keeps an
	// undelegated box on today's path.
	for _, name := range []string{"cgroup.procs", "cgroup.subtree_control"} {
		f, err := os.OpenFile(filepath.Join(root, name), os.O_WRONLY, 0)
		if err != nil {
			return nil, fmt.Errorf("probe delegation: %w", err)
		}
		f.Close()
	}
	// 2. Move ourselves into a supervise/ leaf, making step 3 legal.
	sup := filepath.Join(root, "supervise")
	if err := os.MkdirAll(sup, 0o755); err != nil {
		return nil, fmt.Errorf("create supervise leaf: %w", err)
	}
	if err := os.WriteFile(filepath.Join(sup, "cgroup.procs"), []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
		return nil, fmt.Errorf("move self into supervise leaf: %w", err)
	}
	// 3. Enable the controllers per-child cgroups need for memory.current,
	// io.stat and pids accounting (cpu.stat exists regardless, but +cpu
	// keeps utilization attributable). One write, all four: the kernel
	// applies subtree_control writes atomically.
	if err := os.WriteFile(filepath.Join(root, "cgroup.subtree_control"), []byte("+cpu +memory +io +pids"), 0o644); err != nil {
		return nil, fmt.Errorf("enable controllers: %w", err)
	}
	m := &Manager{root: root, logf: logf}
	// 4. Sweep per-host dirs a previous agent left behind — empty after a
	// restart killed their members. rmdir refuses a non-empty dir, which is
	// exactly the tolerance we want.
	m.sweepStale()
	return m, nil
}

// sweepStale removes leftover carlos-exec@* dirs under the root. Failures
// are logged and tolerated: a dir that won't rmdir has something alive in
// it, and killing is the service manager's job, not ours.
func (m *Manager) sweepStale() {
	entries, err := os.ReadDir(m.root)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || !IsExecName(e.Name()) {
			continue
		}
		if err := os.Remove(filepath.Join(m.root, e.Name())); err != nil {
			m.logf("cgroup: stale %s not removed: %v", e.Name(), err)
		}
	}
}
