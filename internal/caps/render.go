// Package caps: the deterministic drop-in renderer (spec §4a).
//
// RenderService and RenderSocket turn a manifest's Set, filtered through an
// operator's Grants, into the exact bytes of a systemd drop-in — nothing
// else touches disk here (that is Task 6's converge pass; this file is pure
// bytes-in-bytes-out). Directive order is FIXED and every list is sorted, so
// re-rendering an unchanged Set/Grants pair is byte-identical: the converge
// pass's "write only if it differs" check is what keeps an unchanged pass
// from triggering a daemon-reload or a restart.
package caps

import (
	"fmt"
	"sort"
	"strings"
)

// execStartPath is the literal ExecStart target, byte-identical to
// internal/host/units/carlos-app@.service's own `ExecStart=%s serve` line.
// The template is not parameterised by CARLOS_OPT_DIR either — a drop-in
// that disagreed with the template about the path would be a silent split
// brain (spec §4a).
const execStartPath = "/opt/carlos/live/%i"

// RenderService returns the [Service] drop-in body for the capabilities
// that are BOTH declared by s and (for the operator-consented ones)
// granted by g, or nil when the effective set writes no [Service]
// directive at all. Nil means "remove the generated file", not "write an
// empty stanza" — one generated file per unit, and removal semantics are
// the reason (spec §3c).
//
// Directive order is FIXED: command, then runtime_dir, then children, then
// host_role. `daemon` and `data` are self-service capabilities that emit no
// [Service] directive at all here — `daemon` is enable/start/restart
// behaviour (Task 6 owns it), and `data`'s path is already the template's
// own StateDirectory=carlos-app/%i. Ports are the socket unit's alone; see
// RenderSocket.
func RenderService(app string, s *Set, g Grants) []byte {
	if s == nil {
		return nil
	}

	var lines []string

	if s.Command != "" {
		// The empty ExecStart= reset FIRST — systemd's documented way to
		// reset a list-valued directive from a drop-in. Without it the
		// unit has two ExecStart lines and refuses to start.
		lines = append(lines,
			"ExecStart=",
			"ExecStart="+execStartPath+" "+s.Command,
		)
	}

	if s.RuntimeDir != "" {
		lines = append(lines,
			"RuntimeDirectory="+s.RuntimeDir,
			"RuntimeDirectoryMode=0700",
			"RuntimeDirectoryPreserve=restart",
		)
	}

	if s.Children {
		// A platform-chosen tier, not a manifest-chosen number: `infinity`
		// is unsayable and no number comes from a manifest.
		lines = append(lines,
			"KillMode=control-group",
			"TasksMax=1024",
			"MemoryMax=1G",
		)
	}

	if s.HostRole && g.HostRole {
		user := AppUser(app)
		lines = append(lines,
			"DynamicUser=no",
			"User="+user,
			"Group="+user,
		)
	}

	if len(lines) == 0 {
		return nil
	}
	return dropIn("[Service]", lines)
}

// RenderSocket returns the [Socket] drop-in body, or nil when no declared
// port is also granted. keymail with no `port:25` grant serves HTTP and
// does not bind the MX — it does not refuse to start (spec §2).
func RenderSocket(s *Set, g Grants) []byte {
	if s == nil {
		return nil
	}

	var ports []int
	for _, p := range s.Ports {
		if g.Ports[p.Port] {
			ports = append(ports, p.Port)
		}
	}
	if len(ports) == 0 {
		return nil
	}
	sort.Ints(ports)

	lines := make([]string, len(ports))
	for i, p := range ports {
		lines[i] = fmt.Sprintf("ListenStream=%d", p)
	}
	return dropIn("[Socket]", lines)
}

// dropIn assembles the marker line, the section header, and the directive
// lines, each newline-terminated — so the body ends with exactly one
// trailing newline and no blank line separates the marker from the header.
func dropIn(section string, lines []string) []byte {
	var b strings.Builder
	b.WriteString(Marker)
	b.WriteByte('\n')
	b.WriteString(section)
	b.WriteByte('\n')
	for _, l := range lines {
		b.WriteString(l)
		b.WriteByte('\n')
	}
	return []byte(b.String())
}
