package cgroup

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/carlosframework/platform/internal/controlname"
)

// The generation layout (zero-downtime deploys spec §7.3). A host's
// carlos-exec@<host> becomes a PARENT that holds no processes. Each
// instance spawn lands in its own generation child g<n>, which carries the
// tier's full limits and memory.oom.group=1, so a successor that overruns
// dies alone and the incumbent is untouched. The legacy co-spawned sidecar
// and the seed land in role- children with no limit of their own. The
// parent carries the tier with memory.oom.group=0: a backstop for the
// instance as a whole, raised to OverlapLimit while two generations run.
// Nothing here runs unless the exec backend's GenContainment is set
// (plan 5's CARLOS_SWAP).

// GenChild is generation n's child cgroup: "g<n>".
func GenChild(n uint64) string { return "g" + strconv.FormatUint(n, 10) }

// RoleChild is the child cgroup a non-generation spawn of a host lands in
// under the generation layout: "role-<role>", the name PrepareRoleChild
// pins.
func RoleChild(role string) string { return "role-" + role }

// isChildName reports whether name is one of the layout's child names:
// g<n> with n canonical and above zero, or role-<label>. Only these are
// ever created, removed or swept.
func isChildName(name string) bool {
	if rest, ok := strings.CutPrefix(name, "role-"); ok {
		return controlname.ValidLabel(rest)
	}
	rest, ok := strings.CutPrefix(name, "g")
	if !ok || rest == "" {
		return false
	}
	n, err := strconv.ParseUint(rest, 10, 64)
	return err == nil && n > 0 && strconv.FormatUint(n, 10) == rest
}

// isGenName reports whether name is a generation child's name.
func isGenName(name string) bool { return strings.HasPrefix(name, "g") && isChildName(name) }

// OverlapLimit is the parent's limit while two generations overlap: the two
// tiers summed. With equal tiers that is the spec's "twice the tier". When
// a release changes tier it still has room for both (plan 2, D3).
func OverlapLimit(incumbent, successor Limit) Limit {
	return Limit{MemoryMax: incumbent.MemoryMax + successor.MemoryMax}
}

// ValidParentLimit reports whether l is a limit a generation parent may
// carry: one tier, or the sum of two. Strict containment and the root
// control service accept nothing else.
func ValidParentLimit(l Limit) bool {
	tiers := []int64{TierDefault.MemoryMax, TierChildren.MemoryMax}
	for _, a := range tiers {
		if l.MemoryMax == a {
			return true
		}
		for _, b := range tiers {
			if l.MemoryMax == a+b {
				return true
			}
		}
	}
	return false
}

// delegatedControllers is the subtree_control write that hands a parent's
// children every controller of cpu, memory, io and pids that the parent
// itself has (its cgroup.controllers). A user manager delegates no io, for
// one, and a write naming a controller the parent lacks fails as a whole.
func delegatedControllers(have string) string {
	fields := strings.Fields(have)
	var want []string
	for _, c := range []string{"cpu", "memory", "io", "pids"} {
		if slices.Contains(fields, c) {
			want = append(want, "+"+c)
		}
	}
	return strings.Join(want, " ")
}

// enableChildren delegates dir's controllers to its children. Memory must
// be among them, or a generation's limits could not exist.
func enableChildren(dir string) error {
	have, err := os.ReadFile(filepath.Join(dir, "cgroup.controllers"))
	if err != nil {
		return err
	}
	want := delegatedControllers(string(have))
	if !strings.Contains(want, "+memory") {
		return errors.New("no memory controller to delegate")
	}
	return os.WriteFile(filepath.Join(dir, "cgroup.subtree_control"), []byte(want), 0o644)
}

// parentPopulated reads dir's cgroup.events. An absent file means nothing
// has ever run there: not populated. A file that cannot be read counts as
// populated, so a raised limit is never lowered on a guess.
func parentPopulated(dir string) bool {
	b, err := os.ReadFile(filepath.Join(dir, "cgroup.events"))
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		return true
	}
	return !strings.Contains(string(b), "populated 0")
}

// ensureParent makes carlos-exec@<host> a generation parent. When nothing
// is alive under it (a cold wake), it delegates the controllers and writes
// the tier with memory.oom.group=0. With a live generation under it, the
// parent is left as it is, because a swap raised it on purpose. Best-effort,
// like the rest of the accounting path: a failure is one logged line and
// children that run without their limits, never a refused spawn.
func (m *Manager) ensureParent(host string, tier Limit) {
	dir := m.hostDir(host)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		m.logf("cgroup: %s: create parent cgroup: %v (children run unaccounted)", host, err)
		return
	}
	if parentPopulated(dir) {
		return
	}
	if err := enableChildren(dir); err != nil {
		m.logf("cgroup: %s: delegate controllers to generations: %v (children run uncapped)", host, err)
		return
	}
	if tier.MemoryMax > 0 {
		if err := m.SetParentLimit(host, tier); err != nil {
			m.logf("cgroup: %s: parent limit: %v", host, err)
		}
	}
}

// StartChild is Start for the generation layout: the child lands in
// carlos-exec@<host>/<child>. own is the child's own limit: the tier for a
// generation, zero for a role child, which then lives under the parent's
// limit alone. parent is the tier the parent takes when this spawn finds
// nothing alive under it. Nil-safe and best-effort like Start.
func (m *Manager) StartChild(host, child string, parent, own Limit, build func() *exec.Cmd) (*exec.Cmd, error) {
	return m.StartChildGated(host, child, parent, own, build, nil)
}

// StartChildGated is StartChild with StartGated's before-start hook: asked
// immediately before each start attempt, after the parent and the child
// are prepared. A refusal starts nothing, leaves the child removed (if
// empty) and the parent as a failed start leaves it, and comes back as
// before's own error. A nil before is StartChild exactly.
func (m *Manager) StartChildGated(host, child string, parent, own Limit, build func() *exec.Cmd, before func() error) (*exec.Cmd, error) {
	if !isChildName(child) {
		return nil, fmt.Errorf("cgroup: %s: %q is not a child cgroup name", host, child)
	}
	if m == nil {
		return startPlain(build, before)
	}
	m.ensureParent(host, parent)
	return m.startIn(host, filepath.Join(m.hostDir(host), child), own, build, before)
}

// SetParentLimit writes l onto host's parent: memory.max, memory.high
// (HighOf), memory.swap.max, and memory.oom.group=0 (spec §7.3). The swap
// raises it to OverlapLimit before the successor spawns and restores the
// tier once the retiring child is empty. Unlike applyLimit it reports the
// first failure, because a raise that did not land must stop the overlap.
// A nil manager has no parent to set and answers nil.
func (m *Manager) SetParentLimit(host string, l Limit) error {
	if m == nil {
		return nil
	}
	if l.MemoryMax <= 0 {
		return fmt.Errorf("cgroup: %s: parent limit %d is not a limit", host, l.MemoryMax)
	}
	dir := m.hostDir(host)
	for _, w := range []struct{ name, value string }{
		{"memory.max", strconv.FormatInt(l.MemoryMax, 10)},
		{"memory.high", strconv.FormatInt(HighOf(l.MemoryMax), 10)},
		{"memory.swap.max", strconv.FormatInt(l.MemoryMax, 10)},
		{"memory.oom.group", "0"},
	} {
		if err := os.WriteFile(filepath.Join(dir, w.name), []byte(w.value), 0o644); err != nil {
			return fmt.Errorf("cgroup: %s: parent %s: %w", host, w.name, err)
		}
	}
	m.logf("cgroup: %s: parent memory.max=%dM", host, l.MemoryMax>>20)
	return nil
}

// RemoveChild removes host's child cgroup once it is empty. Nil-safe and
// rmdir-tolerant like CleanupHost, and it touches only the layout's own
// child names. The parent is CleanupHost's to remove.
func (m *Manager) RemoveChild(host, child string) {
	if m == nil || !isChildName(child) {
		return
	}
	_ = os.Remove(filepath.Join(m.hostDir(host), child))
}
