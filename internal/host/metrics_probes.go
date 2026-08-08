// The box-side half of the metrics sampler: every function here reads local
// kernel/OS state (cgroup v2 and /proc files) and MUST fail toward nil, never
// a guessed zero. This file is thin OS glue — os.ReadFile and os.ReadDir
// wrapping the pure parsers in internal/metrics — and the readers are
// deliberately untested by the same convention as probes.go readers;
// internal/metrics tests exercise the parsers with fixtures instead. The one
// exceptions are the functions with decisions in them: listCarlosUnits is a
// directory WALK, not a single read, and which directories it walks has
// already been wrong once (see its doc comment), so it takes its root as an
// argument and is pinned by metrics_probes_test.go against a temp-dir
// fixture; execInstanceReadings/mergeUnitReadings are pure (keying and
// precedence for exec-child readings, issue #118) and are pinned there too.
package host

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/metrics"
)

// readProcStat reads /proc/stat's aggregate cpu line and parses its counters.
// Read failure or parse failure -> nil.
func readProcStat() *metrics.CPUCounters {
	b, err := os.ReadFile("/proc/stat")
	if err != nil {
		return nil
	}
	return metrics.ParseProcStat(string(b))
}

// readLoadAvg reads /proc/loadavg and parses the 1/5/15-minute load averages.
// Any read or parse failure (too few fields, non-numeric values) -> all three
// results nil, since a partial load average is not a value worth publishing
// on its own.
func readLoadAvg() (l1, l5, l15 *float64) {
	b, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return nil, nil, nil
	}
	return metrics.ParseLoadAvg(string(b))
}

// cgroupSliceDir is the cgroup v2 directory where CARLOS units report their
// resource usage. It is the default root for listCarlosUnits, which takes the
// root as an argument only so the discovery walk below can be tested against
// a temp-dir fixture instead of the live kernel.
const cgroupSliceDir = "/sys/fs/cgroup/system.slice"

// unitCgroup is one discovered CARLOS unit: its systemd unit name (the key
// everything downstream — sample maps, the console's activator.UnitName
// match — uses) and the cgroup directory that unit's files actually live in.
// The two are NOT interchangeable: only flat units sit at
// <root>/<name>, and rebuilding the path from the name would miss every
// tenant instance (see listCarlosUnits).
type unitCgroup struct {
	name string
	dir  string
}

// listCarlosUnits lists all active CARLOS systemd units under root by
// filtering directory names for the "carlos-" prefix and ".service" suffix.
// Read failure -> nil.
//
// Two levels are scanned, because systemd puts CARLOS's two kinds of unit in
// two different places:
//
//   - Flat, directly under root: the platform's fixed units
//     (carlos-edge.service, carlos-litestream, carlos-adopt,
//     carlos-restore-verify) — plain non-templated services land in
//     system.slice itself.
//   - Nested one level down, inside a "system-*.slice" child: INSTANTIATED
//     units. carlos-app@<host>.service sets no Slice= (see
//     internal/host/units/carlos-app@.service), so systemd places every
//     instance of the template in the implicit per-template slice
//     system.slice/system-carlos\x2dapp.slice/. Scanning only the top level
//     therefore finds every platform unit and not a single tenant — the exact
//     set the per-unit table and the owner app-metrics page exist to show.
//
// Only these two levels are walked: a unit's own cgroup directory has
// children of its own on some systems, and nothing of ours ever nests deeper
// than one slice.
func listCarlosUnits(root string) []unitCgroup {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}

	var units []unitCgroup
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		name := entry.Name()
		if isCarlosUnitName(name) {
			units = append(units, unitCgroup{name: name, dir: filepath.Join(root, name)})
			continue
		}
		if !strings.HasPrefix(name, "system-") || !strings.HasSuffix(name, ".slice") {
			continue
		}
		sliceDir := filepath.Join(root, name)
		nested, err := os.ReadDir(sliceDir)
		if err != nil {
			continue // an unreadable slice loses its units, never the whole scan
		}
		for _, child := range nested {
			if !child.IsDir() || !isCarlosUnitName(child.Name()) {
				continue
			}
			units = append(units, unitCgroup{name: child.Name(), dir: filepath.Join(sliceDir, child.Name())})
		}
	}
	return units
}

// isCarlosUnitName reports whether a cgroup directory name is one of ours:
// the "carlos-" prefix and the ".service" suffix, with at least one character
// between them.
func isCarlosUnitName(name string) bool {
	return len(name) > len("carlos-.service") &&
		strings.HasPrefix(name, "carlos-") &&
		strings.HasSuffix(name, ".service")
}

// unitRaw is a single reading of a systemd unit's resource usage from its
// cgroup v2 files. Each field represents a metric that may have failed to
// read independently.
type unitRaw struct {
	cpuUsec      *int64
	memBytes     *int64
	memPeakBytes *int64
	readBytes    *int64
	writeBytes   *int64
}

// readExecInstanceRaw reads one awake exec child's resource usage from
// /proc/<pid>/{stat,status,io} — the per-pid counterpart of readUnitRaw for
// instances that have no unit cgroup to read (issue #118: an exec-backed
// instance is a direct child of `carlos agent`, inside the agent's own
// cgroup, so the unit walk above can never see it). Same contract as
// readUnitRaw: each field reads and fails independently, toward nil — a pid
// that vanished mid-read (raced its own exit) contributes nils, never zeros.
// Known limit, documented in the design: a pid reading covers ONE process,
// not a subtree — an app that forks workers under-reports here where a
// cgroup would not.
func readExecInstanceRaw(pid int) unitRaw {
	dir := filepath.Join("/proc", strconv.Itoa(pid))
	raw := unitRaw{}
	if b, err := os.ReadFile(filepath.Join(dir, "stat")); err == nil {
		raw.cpuUsec = metrics.ParsePidStatCPUUsec(string(b))
	}
	if b, err := os.ReadFile(filepath.Join(dir, "status")); err == nil {
		raw.memBytes, raw.memPeakBytes = metrics.ParsePidStatusMem(string(b))
	}
	if b, err := os.ReadFile(filepath.Join(dir, "io")); err == nil {
		raw.readBytes, raw.writeBytes = metrics.ParsePidIO(string(b))
	}
	return raw
}

// execInstanceReadings turns the activator's awake host→pid map into unit
// readings keyed by the SAME carlos-app@<host>.service name the console's
// owner view matches (activator.UnitName) — which is what makes the whole
// fix additive: the wire shape (Sample.Units, a string-keyed map) and the
// console's allowlist both take the new entries as-is. An exec-backed host
// has no such unit by construction (units are for the edge; instances are
// the agent's children), so the key cannot collide with a real cgroup
// reading on this box; mergeUnitReadings still defines the winner in case
// that ever changes. read is a parameter (readExecInstanceRaw in
// production) so the keying is testable without /proc.
func execInstanceReadings(pids map[string]int, read func(pid int) unitRaw) map[string]unitRaw {
	if len(pids) == 0 {
		return nil
	}
	out := make(map[string]unitRaw, len(pids))
	for host, pid := range pids {
		out[activator.UnitName(host)] = read(pid)
	}
	return out
}

// mergeUnitReadings composes the units probe's two sources: the cgroup walk
// (every systemd-backed CARLOS unit) plus the per-pid readings for awake
// exec children. On a key collision the cgroup reading wins — it accounts a
// whole subtree where the pid reading covers one process, so it can only be
// more complete. Both-empty stays nil (no readings, not an empty set), and
// a nil cgroup map with live exec children still reports the children — a
// box whose cgroup walk failed has not stopped running instances.
func mergeUnitReadings(cgroup, exec map[string]unitRaw) map[string]unitRaw {
	if len(exec) == 0 {
		return cgroup
	}
	out := make(map[string]unitRaw, len(cgroup)+len(exec))
	for name, u := range exec {
		out[name] = u
	}
	for name, u := range cgroup {
		out[name] = u
	}
	return out
}

// readUnitRaw reads a unit's resource usage from the cgroup v2 files in
// unitPath — the directory listCarlosUnits reported for that unit, which for
// an instantiated unit is NOT <cgroupSliceDir>/<name>. Each file read failure
// sets only that field to nil; the others still read independently. Parse
// failures also yield nil for that field only.
func readUnitRaw(unitPath string) unitRaw {
	// Read cpu.stat for usage_usec
	raw := unitRaw{}
	if b, err := os.ReadFile(filepath.Join(unitPath, "cpu.stat")); err == nil {
		raw.cpuUsec = metrics.ParseCgroupCPUUsec(string(b))
	}

	// Read memory.current
	if b, err := os.ReadFile(filepath.Join(unitPath, "memory.current")); err == nil {
		raw.memBytes = metrics.ParseCgroupInt(string(b))
	}

	// Read memory.peak
	if b, err := os.ReadFile(filepath.Join(unitPath, "memory.peak")); err == nil {
		raw.memPeakBytes = metrics.ParseCgroupInt(string(b))
	}

	// Read io.stat for rbytes and wbytes
	if b, err := os.ReadFile(filepath.Join(unitPath, "io.stat")); err == nil {
		rbytes, wbytes := metrics.ParseCgroupIO(string(b))
		raw.readBytes = rbytes
		raw.writeBytes = wbytes
	}

	return raw
}
