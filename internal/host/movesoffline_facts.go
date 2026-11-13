package host

import (
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"

	"github.com/carlosframework/platform/internal/controlname"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// What a box tells an offline move's stage and start doors about its own
// disk while the instance still serves (#339): the hosts it keeps a live
// link for with no row here. A box the instance once left keeps the link,
// root-owned, naming the build it ran then (retirePaths leaves it), and the
// landing fails its release item over any link that does not name the
// sealed build (liveNotSealed), at flip, with the instance offline. The box
// reports the names in its status report and the doors refuse first. The
// landing keeps its own check.
//
// The probe reads one directory's names and nothing else: <opt>/live is
// root's (bootstrap makes it 0755, root alone writes it, and every name in
// it is one root gave PointLive for a host its registry held). It never
// stats, follows or opens an entry, and changes nothing.

// offlineLiveScanMax bounds how many names one probe reads from <opt>/live.
// Past it the probe stops and says so (StaleLiveLinksOverflow).
const offlineLiveScanMax = 4096

// offlineMoveFactsProbe is the armed worker's facts over routes, for the
// status loop; nil when no worker is armed, the box cannot take part in an
// offline move, or the agent runs as root.
func offlineMoveFactsProbe(routes []registry.Route) *status.OfflineMoveFacts {
	return armedMovesWorker.Load().offlineMoveFacts(routes, os.Geteuid())
}

// offlineMoveFacts is this box's report, from routes (every row on the
// box, as the status loop lists them): every name in <opt>/live that is a
// hostname with no row here, sorted. At most status.MaxStaleLiveLinks names
// and status.MaxStaleLiveLinkBytes bytes of them are reported, and at most
// offlineLiveScanMax names are read; past any of these the list is partial
// and StaleLiveLinksOverflow says so, so the report stays small enough for
// every reader whatever the box holds.
//
// nil, before any filesystem access, under euid 0: the census accepts this
// read as the agent's (user carlos) and never root's, the rule the metrics
// loop's root-run probes follow (engineBeatArmed, newRestartWatchFile).
// nil too when the box cannot take part in an offline move, or when the
// listing fails: a box that cannot say reports nothing, rather than a
// partial answer a door would read as complete.
func (w *movesWorker) offlineMoveFacts(routes []registry.Route, euid int) *status.OfflineMoveFacts {
	if euid == 0 || w == nil || !w.cfg.OfflineCapable || w.cfg.Offline == nil {
		return nil
	}
	routed := map[string]bool{}
	for _, rt := range routes {
		routed[rt.Host] = true
	}
	optDir := w.cfg.OptDir
	if optDir == "" {
		optDir = release.OptDir()
	}
	liveDir := filepath.Dir(release.LiveLink(optDir, "host"))
	names, more, err := readNamesBounded(liveDir, offlineLiveScanMax)
	if err != nil {
		log.Printf("moves: offline move facts: list %s: %v", liveDir, err)
		return nil
	}
	facts := &status.OfflineMoveFacts{StaleLiveLinksOverflow: more}
	var stale []string
	for _, name := range names {
		if controlname.ValidHostShape(name) && !routed[name] {
			stale = append(stale, name)
		}
	}
	sort.Strings(stale)
	size := 0
	for _, name := range stale {
		if len(facts.StaleLiveLinks) == status.MaxStaleLiveLinks || size+len(name) > status.MaxStaleLiveLinkBytes {
			facts.StaleLiveLinksOverflow = true
			break
		}
		facts.StaleLiveLinks = append(facts.StaleLiveLinks, name)
		size += len(name)
	}
	return facts
}

// readNamesBounded reads at most max entry names of dir (getdents only: no
// entry is stat'd or followed). more says the directory holds more. A
// directory that does not exist has no names.
func readNamesBounded(dir string, max int) (names []string, more bool, err error) {
	f, err := os.Open(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	} else if err != nil {
		return nil, false, err
	}
	defer f.Close()
	for len(names) < max {
		batch, err := f.Readdirnames(min(256, max-len(names)))
		names = append(names, batch...)
		if errors.Is(err, io.EOF) {
			return names, false, nil
		} else if err != nil {
			return nil, false, err
		}
	}
	extra, err := f.Readdirnames(1)
	if errors.Is(err, io.EOF) {
		return names, false, nil
	} else if err != nil {
		return nil, false, err
	}
	return names, len(extra) > 0, nil
}
