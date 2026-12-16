package host

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// systemChannelEnv is the box's platform channel: canary or stable. Set in
// host.env, read through the getenv seam like every other CARLOS_* value;
// the ROOT apply reads it from its own unit environment, never from the
// agent's request (spec §6 step 2).
const systemChannelEnv = "CARLOS_SYSTEM_CHANNEL"

// A value that is not a channel at all — a typo, a shell that expanded to
// nothing useful, a name with a slash too many — falls back to stable
// rather than travelling into a bucket key and an on-box state file to ask
// for a pointer nobody publishes. It comes back as invalid so the caller
// can say so ONCE: this is read per tick, and a line per tick is a line
// nobody reads.
func systemChannel(getenv func(string) string) (channel, invalid string) {
	c := strings.TrimSpace(getenv(systemChannelEnv))
	switch {
	case c == "":
		return "stable", ""
	case !release.ValidChannel(c):
		return "stable", c
	}
	return c, ""
}

// boxSystemChannel is systemChannel for the caller that has nowhere to log:
// the status tick, which publishes this every five minutes.
func boxSystemChannel(getenv func(string) string) string {
	c, _ := systemChannel(getenv)
	return c
}

// systemStateProbe is root's result.json as the heartbeat carries it, or nil
// when this box has never been asked to update.
func systemStateProbe(optDir string) *status.SystemState {
	r, err := readSystemResult(optDir)
	if err != nil || r == nil {
		return nil
	}
	return &status.SystemState{Channel: r.Channel, Version: r.Version, PromotedAt: r.PromotedAt, Outcome: r.Outcome, Reason: r.Reason, At: r.At}
}

// RollbackFacts is what a box's heartbeat says about an automatic rollback:
// carlos.prev's release (prevReleaseOf: "none" for no carlos.prev, "" when
// unknown) and whether the last system apply has finished
// (systemApplyFinished), both read under optDir. The metrics loop publishes
// exactly these two (agent.go), and the console's floor tests build their
// heartbeats through it (the sign-in floor, #852 spec §8), so they judge
// what a box would report.
func RollbackFacts(optDir string) (prevRelease string, applyFinished bool) {
	return prevReleaseOf(optDir), systemApplyFinished(optDir)
}

// systemApplyFinished reports whether this box's last system apply has
// finished: root's apply journal (<opt>/system/router/journal.json, in the
// root-owned, world-readable state directory) is absent. While it exists
// an apply is open, and a failed one may still put carlos.prev back. Any
// error but its absence is unknown, which reads as not finished (#511 R16
// amendment).
func systemApplyFinished(optDir string) bool {
	_, err := os.Lstat(filepath.Join(systemRootDir(optDir), "journal.json"))
	return errors.Is(err, os.ErrNotExist)
}
