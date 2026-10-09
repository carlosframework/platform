package activator

import (
	"log"
	"path/filepath"
	"sort"

	"github.com/carlosframework/platform/internal/release"
)

// Worker pin publication (zero-downtime deploys spec §4.2, §8.5; rulings
// R17, R19).
//
// A worker recycles onto the build it was exec'd from, its captured serving
// identity, long after live/<host> and the registry row have moved on. Root's
// staging and root's version sweep must never overwrite or remove that staged
// copy, and root is a separate process that cannot see this one's memory, so
// the activator publishes it: the generations file (release.WriteGenerations,
// read by root through release.GenerationPins and release.GenerationVersions)
// lists, for every worker entry it holds with a captured serving build and
// for every build a spawn is about to exec, that build under the worker's
// host, by version (when it is a valid version name) and by its staged path
// (when it has one). It does so whatever CARLOS_SWAP says; this
// flag-independent writer is the one plan 5 extends.
//
// The file is written before the first worker spawn (so it exists, even
// empty, before any worker runs), before every staged spawn's exec, naming
// the build about to run (startWorker's before-exec hook, ruling R19 item 3),
// after every spawn or respawn installs its captured identity in place of
// that pending one, and after every worker stop removes one. A write that
// fails is logged and marks the publication dirty, and the sweep retries it.
// A failed write before an exec refuses that spawn; elsewhere it blocks
// nothing, because root reads a publication that did not finish as an
// incomplete pin set (release.ReadGenerations) and then neither restages nor
// sweeps.

// pendingGeneration names one build a spawn is about to exec, recorded by
// startWorker's before-exec hook until the spawn installs or fails. 0 is
// none.
type pendingGeneration uint64

type pendingBuild struct {
	host string
	id   release.StagedIdentity
}

// addPendingGeneration records id as a build host's spawn is about to exec,
// and returns its name. Never call it with a.mu held.
func (a *Service) addPendingGeneration(host string, id release.StagedIdentity) pendingGeneration {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.genPending == nil {
		a.genPending = map[pendingGeneration]pendingBuild{}
	}
	a.genPendingSeq++
	k := pendingGeneration(a.genPendingSeq)
	a.genPending[k] = pendingBuild{host: host, id: id}
	return k
}

// dropPendingGenerationLocked forgets a pending build: its spawn failed, its
// child was shed, or its captured identity has been installed on the entry.
// 0 is a no-op. The caller holds a.mu.
func (a *Service) dropPendingGenerationLocked(k pendingGeneration) {
	if k != 0 {
		delete(a.genPending, k)
	}
}

// generationsSnapshotLocked is what the generations file should say now: for
// every worker entry (waking, awake, mid-respawn or stopping, since its child
// may still run) its captured serving build and the build of any shed child
// its operation set (or, with generations off, the entry) retains, the build
// of every retained failed worker wake (unprovenWakes), and every pending
// build, each
// listed under its host by version when the version is a valid version name,
// and by staged path (made absolute) when it has one. A build with neither
// names nothing root could restage or sweep. Each host's lists are sorted and
// hold each entry once. The caller holds a.mu.
func (a *Service) generationsSnapshotLocked() release.Generations {
	hosts, paths := map[string]map[string]bool{}, map[string]map[string]bool{}
	add := func(host string, id release.StagedIdentity) {
		if v := id.Version; v != "" && release.ValidVersion(v) {
			if hosts[host] == nil {
				hosts[host] = map[string]bool{}
			}
			hosts[host][v] = true
		}
		if p := id.StagedPath; p != "" {
			// A relative path is published as the exec resolved it, from
			// this process's working directory; if even that fails, the
			// relative path stays and WriteGenerations refuses it, so the
			// spawn does not happen.
			if abs, err := filepath.Abs(p); err == nil {
				p = abs
			}
			if paths[host] == nil {
				paths[host] = map[string]bool{}
			}
			paths[host][p] = true
		}
	}
	for host, e := range a.entries {
		if e.worker {
			add(host, e.workerServing)
		}
		// A shed respawn child retained in the operation set until its
		// termination is proven (final review F12).
		for _, m := range e.ops.members {
			add(host, m.build)
		}
		// With generations off, the entry keeps such a child itself
		// (final review R2-1).
		if e.shed != nil {
			add(host, e.shed.build)
		}
	}
	// A failed worker wake retained until its termination is proven: its
	// entry is gone, but its process may still run the build (F12).
	for host, u := range a.unprovenWakes {
		add(host, u.build)
	}
	for _, pb := range a.genPending {
		add(pb.host, pb.id)
	}
	return release.Generations{Hosts: sortedLists(hosts), Paths: sortedLists(paths)}
}

func sortedLists(m map[string]map[string]bool) map[string][]string {
	out := make(map[string][]string, len(m))
	for k, set := range m {
		l := make([]string, 0, len(set))
		for v := range set {
			l = append(l, v)
		}
		sort.Strings(l)
		out[k] = l
	}
	return out
}

// persistGenerations writes the generations file from a snapshot of the
// entries. Never call it with a.mu held: it takes genMu first, then a.mu only
// for the snapshot, and does the file I/O off a.mu. genMu serialises the
// writers, and each one snapshots after taking it, so an older snapshot can
// never land over a newer one. A no-op when GenerationsFile is empty.
func (a *Service) persistGenerations() error {
	if a.GenerationsFile == "" {
		return nil
	}
	a.genMu.Lock()
	defer a.genMu.Unlock()
	return a.persistGenerationsGenLocked()
}

// persistGenerationsGenLocked is persistGenerations' body. The caller holds
// genMu and not a.mu.
func (a *Service) persistGenerationsGenLocked() error {
	a.mu.Lock()
	g := a.generationsSnapshotLocked()
	a.mu.Unlock()
	if err := release.WriteGenerations(a.GenerationsFile, g); err != nil {
		a.genDirty = true
		log.Printf("activator: publish worker generations to %s: %v; the sweep retries", a.GenerationsFile, err)
		return err
	}
	a.genWritten = true
	a.genDirty = false
	return nil
}

// publishGenerationsBeforeSpawn makes sure the generations file has been
// written once before a worker is spawned. A failure is logged and left to
// the sweep; this write does not decide the spawn, the staged spawn's own
// before-exec publication does (startWorker). Never call it with a.mu held.
func (a *Service) publishGenerationsBeforeSpawn() {
	if a.GenerationsFile == "" {
		return
	}
	a.genMu.Lock()
	defer a.genMu.Unlock()
	if a.genWritten {
		return
	}
	_ = a.persistGenerationsGenLocked()
}

// retryGenerations rewrites the generations file if the last write failed.
// The sweep calls it after releasing a.mu.
func (a *Service) retryGenerations() {
	if a.GenerationsFile == "" {
		return
	}
	a.genMu.Lock()
	defer a.genMu.Unlock()
	if !a.genDirty {
		return
	}
	_ = a.persistGenerationsGenLocked()
}
