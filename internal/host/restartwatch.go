package host

// A unit that cannot stay up looks healthy from every other angle the agent
// has. systemd restarts it, the sampler finds its cgroup on most ticks, and
// its memory and CPU read as modest because it never lives long enough to use
// either. Discussion #284 is that case: carlos-litestream was OOM-killed four
// seconds into every start for two hours, restarted over 900 times, and the
// only thing that noticed was a person asking whether backups were running.
//
// systemd counts those restarts itself (NRestarts), so the agent asks it once
// a tick and alerts, per unit, on how fast the number is moving.

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/systemd"
)

// restartWindow is how far back a unit's restarts are counted. A unit's
// restarts rule fires on a count inside it (metrics.Rules.RestartCount) and
// can clear only after the whole of it passes with none.
const restartWindow = 10 * time.Minute

// restartProbeTimeout bounds the one systemctl call a tick makes. The call
// shares a goroutine with every other alert rule, so a systemd that does not
// answer must cost a reading, not the disk alert.
const restartProbeTimeout = 5 * time.Second

// unitRestartState is one unit as systemd reports it.
type unitRestartState struct {
	restarts int64 // NRestarts
	down     bool  // ActiveState is failed, or activating between restarts
}

// restartWatch remembers each watched unit's restarts over restartWindow. It
// is saved after every tick (saveRestartWatch) and loaded at agent start, so
// the agent's own restarts are counted: carlos-edge.service is one of the
// units, and a watch held only in memory would die with each of them.
type restartWatch struct {
	// V is the saved shape's version; loadRestartWatch takes no other.
	V int `json:"v"`
	// At is the last tick that got an answer from systemd.
	At    time.Time                      `json:"at"`
	Units map[string]*unitRestartHistory `json:"units"`
}

// restartWatchVersion is the only saved shape this build reads.
const restartWatchVersion = 1

type unitRestartHistory struct {
	// Last is the counter at the last tick.
	Last int64 `json:"last"`
	// Bumps are the counter's rises inside the window, each dated by the
	// tick that saw it.
	Bumps []restartBump `json:"bumps,omitempty"`
	// QuietSince is when the watch first met this unit, or last saw it
	// restart or have its counter reset, whichever is later.
	QuietSince time.Time `json:"quiet_since"`
}

type restartBump struct {
	At time.Time `json:"at"`
	N  int64     `json:"n"`
}

// tick records units as of now and returns each unit's reading. nil units
// means systemd could not be asked: the reading is nil and the history is
// kept.
//
// A first sighting is a baseline, not a restart: a unit that had restarted
// 900 times before the watch met it has not restarted "now".
//
// systemd zeroes NRestarts when a unit is started by hand. Restarts already
// counted stay counted, and whatever the counter shows after the reset is
// added to them, so an operator's restart in the middle of a loop neither
// hides the loop nor reads as a negative number.
//
// A gap longer than the window between two answers leaves nothing to count:
// the watch knows how far each counter moved and not when, so it starts
// again from the present rather than date old restarts to this tick. A clock
// that has gone backwards is the same: what was saved is dated in a future
// the watch can no longer measure against.
func (w *restartWatch) tick(now time.Time, units map[string]unitRestartState) map[string]metrics.UnitRestarts {
	if units == nil {
		return nil
	}
	// Wall time only. A time from time.Now carries a monotonic reading that
	// a saved-and-loaded one does not, and comparing the two kinds measures a
	// clock step differently depending on which side of a restart each time
	// came from. Every time this watch holds is one it could have loaded.
	now = now.Round(0)
	if w.Units == nil || now.Before(w.At) || (!w.At.IsZero() && now.Sub(w.At) > restartWindow) {
		w.Units = map[string]*unitRestartHistory{}
	}
	w.V = restartWatchVersion
	for name := range w.Units {
		if _, ok := units[name]; !ok {
			delete(w.Units, name) // unloaded: nothing left to watch
		}
	}
	out := make(map[string]metrics.UnitRestarts, len(units))
	for name, u := range units {
		h := w.Units[name]
		if h == nil {
			h = &unitRestartHistory{Last: u.restarts, QuietSince: now}
			w.Units[name] = h
		}
		rose := u.restarts - h.Last
		if u.restarts < h.Last {
			rose = u.restarts // reset by a manual start; these came after it
			h.QuietSince = now
		}
		if rose > 0 {
			h.Bumps = append(h.Bumps, restartBump{At: now, N: rose})
			h.QuietSince = now
		}
		h.Last = u.restarts

		var count int64
		kept := h.Bumps[:0]
		for _, b := range h.Bumps {
			if now.Sub(b.At) < restartWindow {
				kept = append(kept, b)
				count += b.N
			}
		}
		h.Bumps = kept
		out[name] = metrics.UnitRestarts{
			Count:   float64(count),
			Settled: now.Sub(h.QuietSince) >= restartWindow,
			Down:    u.down,
		}
	}
	w.At = now
	return out
}

// restartWatchPath is where the watch is kept between agent runs, beside the
// alert state it feeds.
func restartWatchPath() string { return filepath.Join(dataDir(), "monitor", "restarts.json") }

// restartWatchFile is the saved watch an agent loads and saves, or none.
//
// The data directory belongs to the carlos user, so anything able to act as
// the agent can put a symlink where the file or its temp file goes. An agent
// running as carlos follows it with no more than its own rights. A root-run
// agent would read or truncate whatever it points at. So a root-run agent
// keeps its watch in memory and never touches the file: the decision is
// made before the path is even worked out (census ruling ls284, #280), as
// engineBeatArmed does for the beat. The cost is that such an agent does
// not count its own restarts across a restart of itself.
type restartWatchFile struct{ path string }

// newRestartWatchFile is the file for an agent running as euid. path is
// called only for a non-root agent.
func newRestartWatchFile(euid int, path func() string) restartWatchFile {
	if euid == 0 {
		return restartWatchFile{}
	}
	return restartWatchFile{path: path()}
}

// load is the saved watch, or an empty one with no file.
func (f restartWatchFile) load() restartWatch {
	if f.path == "" {
		return restartWatch{}
	}
	return loadRestartWatch(f.path)
}

// save saves w, or does nothing with no file.
func (f restartWatchFile) save(w restartWatch) error {
	if f.path == "" {
		return nil
	}
	return saveRestartWatch(f.path, w)
}

// loadRestartWatch reads a saved watch. Anything unreadable, of another
// version, or not exactly the shape tick leaves behind is an empty watch,
// which is always a safe place to start from: it can delay an alert by a few
// ticks and can never invent one. The file sits in the data directory, so it
// is checked as input, not trusted as this program's own output: a unit
// history with no baseline would read a healthy unit's lifetime counter as
// that many restarts just now.
func loadRestartWatch(path string) restartWatch {
	var w restartWatch
	b, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(b, &w) != nil || !w.wellFormed() {
		return restartWatch{}
	}
	// A missing or null "last" decodes as 0, which is a real counter value,
	// so presence is checked on its own.
	var present struct {
		Units map[string]struct {
			Last *int64 `json:"last"`
		} `json:"units"`
	}
	if json.Unmarshal(b, &present) != nil {
		return restartWatch{}
	}
	for name := range w.Units {
		if present.Units[name].Last == nil {
			return restartWatch{}
		}
	}
	return w
}

func (w restartWatch) wellFormed() bool {
	if w.V != restartWatchVersion || w.At.IsZero() {
		return false
	}
	for _, h := range w.Units {
		if h == nil || h.Last < 0 || h.QuietSince.IsZero() || h.QuietSince.After(w.At) {
			return false
		}
		for _, b := range h.Bumps {
			if b.N <= 0 || b.At.IsZero() || b.At.After(w.At) {
				return false
			}
		}
	}
	return true
}

// saveRestartWatch writes the watch by temp file and rename, like
// persistAlertState. Best effort: a failed save costs history across the
// next agent restart, nothing more.
func saveRestartWatch(path string, w restartWatch) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := json.Marshal(w)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// platformUnitRestarts asks systemd for the restart counter and state of
// every loaded platform service. nil when systemd cannot be asked in time.
//
// Template instances (carlos-app@<host>, carlos-instance@<id>) are left out:
// those are tenants' processes, and a tenant's crash loop is not the fleet
// operator's page.
func platformUnitRestarts() map[string]unitRestartState {
	ctx, cancel := context.WithTimeout(context.Background(), restartProbeTimeout)
	defer cancel()
	out, err := systemd.Command(systemd.Systemctl, "show",
		"--property=Id", "--property=NRestarts", "--property=ActiveState", "carlos-*.service").Output(ctx)
	if err != nil {
		return nil
	}
	return parseUnitRestarts(string(out))
}

// parseUnitRestarts reads `systemctl show --property=Id --property=NRestarts
// --property=ActiveState` output: one blank-line-separated block per unit,
// the properties in whatever order systemd prints them. A block with no Id
// or no counter is skipped. Never nil: no loaded units is an answer, an
// empty one.
func parseUnitRestarts(out string) map[string]unitRestartState {
	units := map[string]unitRestartState{}
	for _, block := range strings.Split(out, "\n\n") {
		var (
			id    string
			u     unitRestartState
			haveN bool
		)
		for _, line := range strings.Split(block, "\n") {
			k, v, ok := strings.Cut(strings.TrimSpace(line), "=")
			if !ok {
				continue
			}
			switch k {
			case "Id":
				id = v
			case "NRestarts":
				if n, err := strconv.ParseInt(v, 10, 64); err == nil {
					u.restarts, haveN = n, true
				}
			case "ActiveState":
				// "inactive" is a oneshot between runs or a unit an operator
				// stopped: not running, and not in trouble either.
				u.down = v == "failed" || v == "activating" || v == "deactivating"
			}
		}
		if id == "" || !haveN || strings.Contains(id, "@") {
			continue
		}
		units[id] = u
	}
	return units
}
