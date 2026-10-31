package host

import (
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The engine_silent backstop (fleet alerts spec §8). The console's alert
// engine writes a beat file every pass; on the box that runs the console,
// the agent pages its own sinks when that beat is over 10 minutes old, or
// when no usable beat has turned up within 10 minutes of the agent starting.
// The agent's sinks do not run through the console, so this is the one
// alert that still reaches someone when the engine has stopped.
//
// A root-run agent does not watch the beat at all (Paul, 2026-10-31, after
// plan review R2 #1). The beat is a file the console writes, and a root
// process reading a console-written path crosses the root trust boundary,
// so engineBeatArmed refuses on euid 0 before the path is ever looked at,
// and the heartbeat says why. A non-root agent reads it with os.Lstat, so a
// symlink is not followed and reads as beatNotRegular.

const (
	// engineBeatEnv names the beat file the console writes
	// (Config.AlertEngineBeatPath on the console side).
	engineBeatEnv = "CARLOS_ALERT_ENGINE_BEAT"
	// engineBeatStale is how old a beat may be and still be fresh.
	engineBeatStale = 10 * time.Minute
	// engineBeatGrace is how long the armed agent waits for a fresh beat
	// before no beat at all counts as silence. It runs from arming (agent
	// start), or from the last fresh read, so a restart restarts it.
	engineBeatGrace = 10 * time.Minute
	// engineBeatSkew is how far ahead of the agent's tick time a beat's
	// mtime may be and still be read as written now: the engine can write
	// between the sample and the read. Further ahead is beatFuture.
	engineBeatSkew = time.Minute
)

// beatState is what one read of the beat file found.
type beatState int

const (
	beatFresh      beatState = iota // a regular file at most engineBeatStale old
	beatStale                       // a regular file older than engineBeatStale
	beatMissing                     // no file, or one the agent cannot stat
	beatNotRegular                  // a symlink, directory or anything not a plain file
	beatFuture                      // an mtime more than engineBeatSkew ahead of now
)

func (s beatState) String() string {
	switch s {
	case beatFresh:
		return "fresh"
	case beatStale:
		return "stale"
	case beatMissing:
		return "missing"
	case beatNotRegular:
		return "not regular"
	case beatFuture:
		return "future"
	}
	return "unknown"
}

// engineBeatLstat is the one filesystem call the backstop makes. A package
// var so a test can prove a root-run agent never makes it.
var engineBeatLstat = os.Lstat

// engineBeatArmed is whether this agent watches the engine beat, and the
// path it watches. Unset (or blank) is unarmed with no reason: the box does
// not run a console. euid 0 is refused before anything else is done with
// the path, with why "agent runs as root, so the backstop is off". A relative path is refused too:
// the agent's working directory is not where the console writes.
func engineBeatArmed(getenv func(string) string, euid int) (path string, armed bool, why string) {
	raw := strings.TrimSpace(getenv(engineBeatEnv))
	if raw == "" {
		return "", false, ""
	}
	if euid == 0 {
		return "", false, "agent runs as root, so the backstop is off"
	}
	if !filepath.IsAbs(raw) {
		return "", false, engineBeatEnv + " is not an absolute path"
	}
	return filepath.Clean(raw), true, ""
}

// readEngineBeat reads the beat at path as of now, with the age of its
// mtime for a fresh, stale or future beat. Only a non-root agent calls it
// (engineBeatArmed). Lstat, not Stat: a symlink in the beat's place is
// beatNotRegular, never followed. A stat error of any kind is beatMissing:
// a beat the agent cannot see is no evidence the engine is alive.
func readEngineBeat(path string, now time.Time) (beatState, time.Duration) {
	fi, err := engineBeatLstat(path)
	if err != nil {
		return beatMissing, 0
	}
	if !fi.Mode().IsRegular() {
		return beatNotRegular, 0
	}
	age := now.Sub(fi.ModTime())
	switch {
	case age < -engineBeatSkew:
		return beatFuture, age
	case age < 0:
		return beatFresh, 0
	case age > engineBeatStale:
		return beatStale, age
	}
	return beatFresh, age
}

// engineBeatWatch is one armed agent's watch on the beat: the path, when it
// was armed, and when it last read a fresh beat (zero for never). The
// metrics loop owns it; alertTick asks it for each tick's reading.
type engineBeatWatch struct {
	path      string
	armedAt   time.Time
	lastFresh time.Time
}

// newEngineBeatWatch arms a watch at now, the agent's start, or returns nil
// when engineBeatArmed says the agent does not watch: nil is the unarmed
// rule, which never reads the beat and never creates the rule's key.
func newEngineBeatWatch(getenv func(string) string, euid int, now time.Time) *engineBeatWatch {
	path, armed, _ := engineBeatArmed(getenv, euid)
	if !armed {
		return nil
	}
	return &engineBeatWatch{path: path, armedAt: now}
}

// silent is the tick's metrics.Observation.EngineSilent. A fresh beat is
// false and a stale one true. A missing, non-regular or future beat is true
// once engineBeatGrace has passed since arming or the last fresh read,
// whichever is later (plan R2 #3: whether or not a beat was ever seen), and
// nil before that: no evidence either way. alertTick holds the committed
// state on that nil, so a firing rule restored after a restart neither
// clears nor pages again. Safe on nil, which is nil.
func (w *engineBeatWatch) silent(now time.Time) *bool {
	if w == nil {
		return nil
	}
	yes, no := true, false
	switch st, _ := readEngineBeat(w.path, now); st {
	case beatFresh:
		w.lastFresh = now
		return &no
	case beatStale:
		return &yes
	}
	since := w.armedAt
	if w.lastFresh.After(since) {
		since = w.lastFresh
	}
	if now.Sub(since) >= engineBeatGrace {
		return &yes
	}
	return nil
}
