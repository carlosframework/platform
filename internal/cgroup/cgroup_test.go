package cgroup

import "testing"

func TestExecNameAndIsExecName(t *testing.T) {
	if got := ExecName("keymail.dev"); got != "carlos-exec@keymail.dev" {
		t.Fatalf("ExecName = %q, want %q", got, "carlos-exec@keymail.dev")
	}
	for name, want := range map[string]bool{
		"carlos-exec@keymail.dev": true,
		"carlos-exec@":            false, // no host — not one of ours
		"supervise":               false, // the agent's own leaf
		"carlos-app@x.service":    false,
		"cgroup.procs":            false,
	} {
		if got := IsExecName(name); got != want {
			t.Errorf("IsExecName(%q) = %v, want %v", name, got, want)
		}
	}
}

// TestParseSelfCgroup pins the /proc/self/cgroup v2 line format: the "0::"
// line carries the unified-hierarchy path. v1-only content (no 0:: line)
// and the root cgroup ("0::/") both report not-ok — neither is a subtree
// systemd could have delegated to us.
func TestParseSelfCgroup(t *testing.T) {
	cases := []struct {
		name, data, want string
		ok               bool
	}{
		{"systemd service", "0::/system.slice/carlos-edge.service\n", "system.slice/carlos-edge.service", true},
		{"hybrid box, v2 line among v1", "12:pids:/system.slice\n0::/system.slice/carlos-edge.service\n", "system.slice/carlos-edge.service", true},
		{"v1 only", "12:pids:/system.slice\n11:cpu:/system.slice\n", "", false},
		{"root cgroup", "0::/\n", "", false},
		{"empty", "", "", false},
	}
	for _, c := range cases {
		got, ok := ParseSelfCgroup(c.data)
		if got != c.want || ok != c.ok {
			t.Errorf("%s: ParseSelfCgroup = (%q, %v), want (%q, %v)", c.name, got, ok, c.want, c.ok)
		}
	}
}
