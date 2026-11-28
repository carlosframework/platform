package host

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/safefile"
)

// The on-box state of the platform self-update (spec §4, §6). Two homes:
//
//	<data>/system/router/          — written by the sandboxed agent: the
//	                                 request and the artifact cache. Root
//	                                 reads exactly one file here and trusts
//	                                 nothing in it beyond a version string.
//	<opt>/system/router/           — written by root: journal, floor and
//	                                 seen (replay floors), applied (the .prev
//	                                 authority), result (what the agent
//	                                 publishes). Root-owned, world-readable.
const (
	systemComponent     = "router"
	systemRequestMarker = "system-update-requested"
	systemRequestEvery  = time.Minute
	systemArtifactLimit = int64(96 << 20)

	systemOutcomeApplied        = "applied"
	systemOutcomeRolledBack     = "rolled-back"
	systemOutcomeRollbackFailed = "rollback-failed"
	systemOutcomeRefused        = "refused"
	systemOutcomeDeferred       = "deferred"
	systemOutcomeNoted          = "noted"

	systemPhaseBackingUp  = "backing-up"
	systemPhaseInstalling = "installing"
	systemPhaseInstalled  = "installed"
	systemPhaseUnits      = "units"
	systemPhaseRestarted  = "restarted"
	systemPhaseGated      = "gated"
)

// systemRequest is the agent's hint to root: which promote it saw. No
// channel (root's own host.env says), no key, no sha, no path (root derives
// the cache path from the version and takes key and sha from the pointer).
type systemRequest struct {
	Version    string    `json:"version"`
	PromotedAt time.Time `json:"promoted_at"`
	NoOp       bool      `json:"noop"`
	SeenAt     time.Time `json:"seen_at"`
}

// systemResult is root's answer to the last request, keyed by the REQUEST's
// tuple so a refusal of one promote never suppresses the next.
type systemResult struct {
	Channel    string    `json:"channel"`
	Version    string    `json:"version"`
	PromotedAt time.Time `json:"promoted_at"`
	Outcome    string    `json:"outcome"`
	Reason     string    `json:"reason,omitempty"`
	At         time.Time `json:"at"`
}

func (r *systemResult) matches(channel, version string, promotedAt time.Time) bool {
	return r != nil && r.Channel == channel && r.Version == version && r.PromotedAt.Equal(promotedAt)
}

// terminal: outcomes the leg must not retry for the same pointer.
func (r *systemResult) terminal() bool {
	if r == nil {
		return false
	}
	switch r.Outcome {
	case systemOutcomeApplied, systemOutcomeRolledBack, systemOutcomeRollbackFailed, systemOutcomeRefused:
		return true
	}
	return false
}

// systemApplied is the last build that PASSED A GATE on this box, forward or
// rollback. It is the only thing that may authorise refreshing carlos.prev.
type systemApplied struct {
	Version string    `json:"version"`
	Channel string    `json:"channel"`
	At      time.Time `json:"at"`
}

// systemSeen is seen.json: the newest PromotedAt root has verified, per
// channel. It is the floor every release before hunt H6-M11 kept, and this
// one still writes it, after systemFloor, for a box that rolls back to such
// a release (systemFloorAdvance). It carries no identity, so at its own
// stamp it admits nothing (readSystemFloor).
type systemSeen map[string]time.Time

// systemFloorEntry is one channel's replay floor (hunt H6-M11): the stamp
// and the identity (release.SystemPointerIdentity) of the pointer root
// admitted, kept together in one record, floor.json, written in one atomic
// replace. Two files written in turn could be cut off between them, and a
// stamp left beside the previous pointer's identity refused every retry of
// the pointer that had just been admitted (Astra round 2, finding 1).
type systemFloorEntry struct {
	PromotedAt time.Time `json:"promoted_at"`
	Pointer    string    `json:"pointer,omitempty"`
}

// systemFloor is floor.json, per channel.
type systemFloor map[string]systemFloorEntry

// systemSeenAdmits is the replay floor both halves of the box apply to a
// verified pointer: the agent before it schedules one (systemleg.go), root
// before it acts on one (systemapply.go, installchannel.go). It is the
// system-pointer twin of release's watermark.admits. A strictly later stamp
// is news. Every system signer stamps a new head strictly after the one it
// replaces (PrepareSystemPromotion and PrepareSystemRollback wait past it,
// and a cancellation fence takes its publication's later stamp), so at the
// floor's own stamp only the pointer already admitted passes, byte for
// byte, read again (a retry). A floor with no identity at its stamp (seen.json
// alone, from a release before floor.json) admits nothing there: it cannot
// tell that pointer from a saved one signed in the same second. Anything
// older is a replay. RollbackSystem pops History, so history could never
// tell a rollback from a replay; the stamp does.
func systemSeenAdmits(floor systemFloor, channel string, p *release.SystemPointer) bool {
	wm, ok := floor[channel]
	switch {
	case !ok || p.PromotedAt.After(wm.PromotedAt):
		return true
	case p.PromotedAt.Before(wm.PromotedAt):
		return false
	}
	return wm.Pointer != "" && release.SystemPointerIdentity(p) == wm.Pointer
}

// systemFloorAdvance records p as the newest pointer admitted on channel:
// floor.json in one durable replace, the stamp and the identity together,
// then seen.json's stamps for an older release to read. A cut anywhere
// leaves floor.json either as it was or with p in it, so the retry of p is
// admitted either way; seen.json is never read past floor.json
// (readSystemFloor), so a stale one changes nothing for this release.
func systemFloorAdvance(optDir string, floor systemFloor, channel string, p *release.SystemPointer) error {
	floor[channel] = systemFloorEntry{PromotedAt: p.PromotedAt, Pointer: release.SystemPointerIdentity(p)}
	if err := writeJSONDurable(filepath.Join(systemRootDir(optDir), "floor.json"), floor, 0o644); err != nil {
		return err
	}
	seen := systemSeen{}
	for ch, e := range floor {
		seen[ch] = e.PromotedAt
	}
	return writeJSONDurable(filepath.Join(systemRootDir(optDir), "seen.json"), seen, 0o644)
}

// readSystemFloor is the box's replay floor: floor.json, and seen.json
// beneath it. A seen.json stamp later than floor.json's for its channel
// (an older release advanced it after a rollback, or the box has never
// written floor.json) is the floor there, with no identity. Either file
// unreadable is an error, which every caller treats as a refusal.
func readSystemFloor(optDir string) (systemFloor, error) {
	floor := systemFloor{}
	err := readJSONFile(filepath.Join(systemRootDir(optDir), "floor.json"), &floor)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return systemFloor{}, err
	}
	if floor == nil {
		floor = systemFloor{} // a literal `null` on disk unmarshals to a nil map
	}
	seen, err := readSystemSeen(optDir)
	if err != nil {
		return systemFloor{}, err
	}
	for ch, at := range seen {
		if e, ok := floor[ch]; !ok || at.After(e.PromotedAt) {
			floor[ch] = systemFloorEntry{PromotedAt: at}
		}
	}
	return floor, nil
}

// systemJournal is the open transaction. Written before every box-changing
// step, removed last; a run that finds one recovers before anything else.
// Target and PromotedAt are the promote it belongs to: the same tuple the
// result is keyed by, so a recovery answers for the apply that was cut off
// and not for whatever the agent has asked for since.
type systemJournal struct {
	Phase        string    `json:"phase"`
	Target       string    `json:"target"`
	PromotedAt   time.Time `json:"promoted_at"`
	PrevBuild    string    `json:"prev_build"`
	UnitsAdded   []string  `json:"units_added,omitempty"`
	UnitsRemoved []string  `json:"units_removed,omitempty"`
	StartedAt    time.Time `json:"started_at"`
}

// promoted is the promote the journal is an apply of. A journal written by
// a build from before the field existed has only StartedAt to offer, which
// is what recovery keyed results by then.
func (j *systemJournal) promoted() time.Time {
	if j.PromotedAt.IsZero() {
		return j.StartedAt
	}
	return j.PromotedAt
}

var systemVersionRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// validSystemVersion is what makes the cache path derivable: no leading dot,
// no separator, nothing that could be a traversal.
func validSystemVersion(v string) bool { return systemVersionRe.MatchString(v) }

func systemDataDir(dd string) string { return filepath.Join(dd, "system", systemComponent) }
func systemRequestPath(dd string) string {
	return filepath.Join(systemDataDir(dd), "requested.json")
}

// systemCacheParts are the components of the agent's cache entry below the
// data dir. Root walks them one at a time (openBeneath) rather than opening
// the joined path, so the two must come from here and never drift apart.
func systemCacheParts(version string) []string {
	return []string{"system", systemComponent, version, "carlos"}
}

func systemCachePath(dd, version string) string {
	return filepath.Join(append([]string{dd}, systemCacheParts(version)...)...)
}
func systemRootDir(optDir string) string    { return filepath.Join(optDir, "system", systemComponent) }
func systemPrevPath(optDir string) string   { return filepath.Join(optDir, "carlos.prev") }
func systemBinaryPath(optDir string) string { return filepath.Join(optDir, "carlos") }

// writeDurable publishes a file only after its contents are synced, then
// syncs the parent directory. The shared writer pins directory descriptors
// and keeps the temporary file in a private directory, including under /data.
func writeDurable(path string, mode os.FileMode, fn func(io.Writer) error) (err error) {
	return safefile.Write(path, mode, fn)
}

func writeFileDurable(path string, data []byte, mode os.FileMode) error {
	return writeDurable(path, mode, func(w io.Writer) error {
		_, err := w.Write(data)
		return err
	})
}

// syncDir fsyncs a directory, so a rename into it is on disk. What a
// failure means is the caller's to decide: after a recorded apply it is a
// line in the log, before one it is a reason to stop.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func writeJSONDurable(path string, v any, mode os.FileMode) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeFileDurable(path, append(b, '\n'), mode)
}

// readJSONFile leaves os.ErrNotExist intact so callers can treat "no file"
// as a state, not a failure.
func readJSONFile(path string, v any) error {
	b, err := safefile.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

func readSystemResult(optDir string) (*systemResult, error) {
	var r systemResult
	err := readJSONFile(filepath.Join(systemRootDir(optDir), "result.json"), &r)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return &r, err
}

func readSystemSeen(optDir string) (systemSeen, error) {
	s := systemSeen{}
	err := readJSONFile(filepath.Join(systemRootDir(optDir), "seen.json"), &s)
	if errors.Is(err, os.ErrNotExist) {
		return systemSeen{}, nil
	}
	if s == nil {
		s = systemSeen{} // a literal `null` on disk unmarshals to a nil map
	}
	return s, err
}

func readSystemApplied(optDir string) (*systemApplied, error) {
	var a systemApplied
	err := readJSONFile(filepath.Join(systemRootDir(optDir), "applied.json"), &a)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return &a, err
}

func readSystemJournal(optDir string) (*systemJournal, error) {
	var j systemJournal
	err := readJSONFile(filepath.Join(systemRootDir(optDir), "journal.json"), &j)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return &j, err
}
