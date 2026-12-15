package instancectl

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/carlosframework/platform/internal/controlsock"
)

// Start marks (#1981): the instance templates are bound to the edge
// (BindsTo=carlos-edge.service), and systemd carries a restart of the edge
// to every unit bound to it, as a stop and then a start. That start is
// nobody's request: the new agent's startup sweep then stopped every one,
// one at a time, before it served anything (the 2026-12-14 hub restart
// held its sites about two minutes, and a sweep that runs past its
// deadline marks nothing swept).
//
// So a bound unit starts only when this service asked for it. Before each
// start verb, guardStarts writes a mark named after each instance unit it
// names, in StartMarksDir; the templates carry
//
//	ConditionPathExists=|/run/carlos-control/started/%n
//	ConditionPathExists=|!/run/carlos-control/started
//
// and the edge's own start empties the directory (ExecStartPre= of
// carlos-edge.service, a find -delete as root), before any start job
// bound to it can run. A start systemd carries over from an edge restart finds no mark,
// and the unit stays inactive with a skipped condition: not failed, and the
// edge's restart job still succeeds. A start this service asks for finds
// its mark. The directory itself is the switch: without it (after a boot,
// before this service first runs, or under a release that writes no marks)
// every start passes, as before.
//
// A stop leaves its mark: the next edge start removes it, and nothing but
// this service and that restart ever starts these units. A generation's
// mark goes with its files (removeGenFiles, removeRootfsGenFiles), so
// generations, whose numbers are never reused, do not pile marks up.
// The release apply removes the whole directory before it installs units
// (sysOps.clearStartMarks): a control service of the previous release,
// which writes no marks, never meets the check, and the new one creates
// the directory again when the apply restarts it. The directory is
// root's, 0700, under /run/carlos-control, which no instance can see.

// StartMarksDir is where this service marks the starts it asked for.
var StartMarksDir = filepath.Join(controlsock.Dir, "started")

// startMarkPrefix names the units that are marked: the instance templates,
// the only units bound to the edge that this service starts.
const startMarkPrefix = "carlos-instance"

// EnsureStartMarks creates the marks directory: from now on a bound
// instance unit starts only when it is marked. It runs before this service
// serves its first request.
func EnsureStartMarks(dir string) error {
	if dir == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("start marks: %w", err)
	}
	return os.Chmod(dir, 0o700)
}

// markStarts marks every instance unit a start verb's arguments name. A
// mark that cannot be written refuses the start: the unit would be
// skipped, and systemctl reports a skipped start as a success.
func markStarts(dir string, args []string) error {
	if dir == "" || len(args) == 0 || !startVerbs[args[0]] {
		return nil
	}
	if _, err := os.Stat(dir); errors.Is(err, fs.ErrNotExist) {
		// Nothing checks the marks (see EnsureStartMarks): starting
		// anyway is the old behaviour, and the right one.
		return nil
	}
	for _, unit := range args[1:] {
		if !strings.HasPrefix(unit, startMarkPrefix) || !strings.HasSuffix(unit, ".service") {
			continue
		}
		if strings.ContainsRune(unit, '/') || unit == "." || unit == ".." {
			return fmt.Errorf("start marks: unit name %q", unit)
		}
		f, err := os.OpenFile(filepath.Join(dir, unit), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
		if err != nil {
			return fmt.Errorf("start marks: %w", err)
		}
		if err := f.Close(); err != nil {
			return fmt.Errorf("start marks: %w", err)
		}
	}
	return nil
}

// MarkingSystemctl is raw with every start verb's instance units marked
// first (markStarts): for a systemctl of its own outside guardStarts, the
// claim launch's (internal/host) and the egress asserter's.
func MarkingSystemctl(dir string, raw func(context.Context, ...string) (string, error)) func(context.Context, ...string) (string, error) {
	return func(ctx context.Context, args ...string) (string, error) {
		if err := markStarts(dir, args); err != nil {
			return "", err
		}
		return raw(ctx, args...)
	}
}
