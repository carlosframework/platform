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
// granted by g, or (nil, nil) when the effective set writes no [Service]
// directive at all — that is the "remove the generated file" signal Task 6
// acts on, not "write an empty stanza": one generated file per unit.
//
// A nil s ALSO returns (nil, nil), but for an entirely different reason:
// there is nothing to render because no manifest resolved. That is NOT a
// removal signal — the converge pass (Task 6) must branch on p.Set == nil
// BEFORE calling this function and leave every drop-in exactly as it is,
// never treating this function's (nil, nil) as license to delete anything.
// The two states look identical from this function's return value on
// purpose; only the caller, which still has the original *Set, can tell
// them apart.
//
// A non-nil s is run through ValidCapabilities before anything is
// rendered, and that error is returned unchanged. This closes the
// direct-injection path: a *Set built by hand — never having passed
// through UnmarshalJSON's strict decode — could otherwise carry a Command
// like "relay\nUser=root", or an empty app that would render
// "User=carlos-". Ship and adopt already share this gate (spec §3b); the
// renderer is a third caller of the same one, not a second copy of the
// rules.
//
// Directive order is FIXED: command, then runtime_dir, then children, then
// host_role. `daemon` and `data` are self-service capabilities that emit no
// [Service] directive at all here — `daemon` is enable/start/restart
// behaviour (Task 6 owns it), and `data`'s path is already the template's
// own StateDirectory=carlos-app/%i. Ports are the socket unit's alone; see
// RenderSocket.
func RenderService(app string, s *Set, g Grants) ([]byte, error) {
	if s == nil {
		return nil, nil
	}
	if err := ValidCapabilities(app, s); err != nil {
		return nil, err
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
		// RuntimeDirectory is list-valued exactly like ExecStart, but no
		// reset line is needed here because the template itself sets no
		// RuntimeDirectory= directive to override. A future template
		// revision that adds one would need to revisit this.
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
			// Throttle-and-reclaim before the kill, like the exec path's
			// memory.high (internal/cgroup applyLimit): the same declared
			// capability behaves the same on both backings.
			"MemoryHigh=920M",
		)
	}

	if s.HostRole && g.HostRole {
		user := AppUser(app)
		lines = append(lines,
			"DynamicUser=no",
			// DynamicUser=yes implies RestrictSUIDSGID=yes; dropping
			// DynamicUser silently drops that hardening along with it, so
			// this drop-in restores it explicitly — a host_role app has
			// no business persisting setuid/setgid files in its own
			// state or runtime directory (spec §4a, §4b).
			"RestrictSUIDSGID=yes",
			"User="+user,
			"Group="+user,
			// The template denies IMDS unit-wide (issue #351); a matching
			// IPAddressAllow re-opens it for exactly the tenant that holds
			// the grant — in systemd's BPF firewall an allow-list match
			// wins over the deny list. The nftables skuid gate stays the
			// operator-owned authority on which uids reach the role
			// (spec §4b); this only lifts the unit-level fence the
			// template put in everyone's way.
			"IPAddressAllow=169.254.169.254/32 fd00:ec2::254/128",
		)
	}

	if len(lines) == 0 {
		return nil, nil
	}
	return dropIn("[Service]", lines), nil
}

// RenderSocket returns the [Socket] drop-in body, or (nil, nil) when no
// declared port is also granted. keymail with no `port:25` grant serves
// HTTP and does not bind the MX — it does not refuse to start (spec §2).
//
// The same nil-vs-nil-input caveat RenderService documents applies here: a
// nil s returns (nil, nil) meaning "nothing to render" (leave-alone), and a
// non-nil s rendering (nil, nil) means "remove the generated file" — the
// converge pass must branch on p.Set == nil before calling, never after.
//
// A non-nil s has its ports validated through validPorts — the same
// function ValidCapabilities uses — before anything is rendered, closing
// the same direct-injection path RenderService closes (a hand-built Set
// naming a non-privileged or reserved port). This intentionally does not
// call the full ValidCapabilities, which needs an app name for the
// host_role check that has nothing to do with sockets; validPorts is
// already the one place that rule lives, and reusing it keeps a single
// source of truth instead of a second copy of the ports rules.
func RenderSocket(s *Set, g Grants) ([]byte, error) {
	if s == nil {
		return nil, nil
	}
	if err := validPorts(s.Ports); err != nil {
		return nil, err
	}

	var ports []int
	for _, p := range s.Ports {
		if g.Ports[p.Port] {
			ports = append(ports, p.Port)
		}
	}
	if len(ports) == 0 {
		return nil, nil
	}
	sort.Ints(ports)

	// Belt-and-braces de-dup: validPorts above already refuses a
	// duplicate declared port, so two adjacent-equal entries can't reach
	// here from a validated Set — kept anyway so this function does not
	// quietly assume validation happened somewhere else.
	out := ports[:1]
	for _, p := range ports[1:] {
		if p != out[len(out)-1] {
			out = append(out, p)
		}
	}
	ports = out

	lines := make([]string, len(ports))
	for i, p := range ports {
		lines[i] = fmt.Sprintf("ListenStream=%d", p)
	}
	return dropIn("[Socket]", lines), nil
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
