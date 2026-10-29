// The base layer of a stamped unit's environment (console config design,
// docs/superpowers/specs/2026-10-28-console-config-design.md §4.1): a file
// root writes at provisioning and carlos never writes, loaded by the unit
// before the rendered bundle. It holds what a process needs before it can
// serve or read the bucket. Two rails keep the two layers apart: the pass
// never resets a file away silently (unmanagedEnvFiles), and no variable
// name may be stated by both layers (overlappingNames). Names only, here
// and in every log line: a value in the base file is never read for
// anything but its name. The file is read through rootRead (invariant C)
// and must satisfy baseFileNames' grammar (invariant B).
package appconfig

import (
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// DefaultUnitBaseDir is where a stamped unit's base file lives in
// production: /etc/carlos/units/<unit>.base.env.
const DefaultUnitBaseDir = "/etc/carlos/units"

// baseEnvPath is the base file the drop-in lists for unit.
func baseEnvPath(baseDir, unit string) string {
	return filepath.Join(baseDir, unit+".base.env")
}

// unmanagedEnvFiles is the unmanaged-file guard (§4.1): the paths in got
// that are neither the base file nor the bundle, in got's order. A unit
// loading any such file before carlos writes its first drop-in would have
// that file reset away by the drop-in's empty assignment; the operator
// moves those values into the base file or the bundle first, so the pass
// refuses and names them.
func unmanagedEnvFiles(got []string, base, bundle string) []string {
	var out []string
	for _, p := range got {
		if p != base && p != bundle {
			out = append(out, p)
		}
	}
	return out
}

// Invariant B (#114 spec §12, Paul's ruling): the base file must be a
// strict subset systemd and this guard cannot read differently, or delivery
// for the unit is blocked with the reason. No systemd grammar is modelled
// here on purpose; whatever is not plainly NAME=value is refused up front.
const (
	baseFileLimit     = 64 << 10
	baseFileLineLimit = 4096
)

var baseNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// envFileNames reads the base file at path (under baseDir) through rootRead
// (invariant C) and returns its variable NAMES, or the reason the file is
// not one this pass may deliver beside. A missing file has no names.
func envFileNames(ops *UnitOps, path string) ([]string, error) {
	raw, err := rootRead(ops, path)
	if err != nil {
		if err == errNoFile {
			return nil, nil
		}
		return nil, err
	}
	return baseFileNames(raw)
}

// baseFileNames is the grammar: printable ASCII only, every byte 0x20 to
// 0x7E or LF as the line terminator (no tab, no CR, no NUL, nothing above
// 0x7E, so no Unicode at all; round 3 P1-4: systemd rejects a whole file
// over a noncharacter and the unit would start without its base file), at
// most baseFileLimit bytes and baseFileLineLimit bytes per line; each line
// empty, a comment starting with '#' holding no backslash, or NAME=value
// with NAME matching baseNameRe and nothing before it, and a value holding
// no backslash, single quote or double quote. The error names the line,
// never its content.
func baseFileNames(raw []byte) ([]string, error) {
	if len(raw) > baseFileLimit {
		return nil, fmt.Errorf("larger than %d bytes", baseFileLimit)
	}
	line := 1
	for _, c := range raw {
		if c == '\n' {
			line++
			continue
		}
		if c < 0x20 || c > 0x7e {
			return nil, fmt.Errorf("line %d holds a byte that is not printable ASCII (0x%02x); the base file is printable ASCII and LF only", line, c)
		}
	}
	var names []string
	for i, line := range strings.Split(string(raw), "\n") {
		n := i + 1
		switch {
		case len(line) > baseFileLineLimit:
			return nil, fmt.Errorf("line %d is longer than %d bytes", n, baseFileLineLimit)
		case line == "":
			continue
		case line[0] == '#':
			if strings.IndexByte(line, '\\') >= 0 {
				return nil, fmt.Errorf("line %d: a comment may not hold a backslash", n)
			}
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		if !ok || !baseNameRe.MatchString(name) {
			return nil, fmt.Errorf("line %d is not NAME=value (NAME of [A-Za-z0-9_], not starting with a digit, nothing before it)", n)
		}
		if strings.ContainsAny(value, "\\'\"") {
			return nil, fmt.Errorf("line %d: the value of %s holds a backslash or a quote", n, name)
		}
		names = append(names, name)
	}
	return names, nil
}

// carriageReturnVar is the carriage-return rail for a stamped route
// (console config design §4.1, review round 1 P1-2): the first variable of
// the rendered bundle whose line holds a '\r', or "". systemd reads '\r' as
// a line break, so a value carrying one is a second assignment the
// overlap rail would never see as a name. ValidVarValue admits '\r' for
// every tenant and is left alone; for a stamped route the value is refused
// at render, by name, never by value. Rendered lines are KEY=value with no
// '\n' in a value (ValidVarValue), so a line is one variable.
func carriageReturnVar(rendered []byte) string {
	for _, line := range strings.Split(string(rendered), "\n") {
		if strings.IndexByte(line, '\r') < 0 {
			continue
		}
		name, _, _ := strings.Cut(line, "=")
		return name
	}
	return ""
}

// overlappingNames is the overlap rail (§4.1, Paul's "one owner per
// variable"): the names in both base and rendered, sorted. rendered is the
// bundle as RenderEnv writes it, KEY=value per line with no backslash,
// quote, newline or NUL in a value (ValidVarValue) and, for a stamped
// route, no carriage return (carriageReturnVar, checked first), so a line
// is one assignment and the name is what precedes '='; agent-owned names
// are included.
func overlappingNames(base []string, rendered []byte) []string {
	inBase := make(map[string]bool, len(base))
	for _, n := range base {
		inBase[n] = true
	}
	seen := map[string]bool{}
	var out []string
	for _, line := range strings.Split(string(rendered), "\n") {
		name, _, ok := strings.Cut(line, "=")
		if !ok || !inBase[name] || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}
