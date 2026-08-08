// The box half of `carlos restart` (issue #113): watch each app's
// restart-generation object (release.RestartGenKey) and, when one MOVES,
// cycle that app's live processes on this box. Pull-based like everything
// else here — no push channel, no box access, no version or config change
// involved.
//
// The shape is config fast convergence's, one step sideways, and it is split
// across the same two processes for the same reason:
//
//   - the AGENT (carlos-edge.service, User=carlos, ProtectSystem=strict) can
//     read the bucket and see a request within seconds, and it owns the
//     EXEC-backed instances outright — so its half is the etag sweep, a bounce
//     of its own children, and one marker file for the rest.
//   - the ROOT pass (carlos adopt, out of carlos-restart.service via
//     carlos-restart.path, or the hourly timer) is the only one that can
//     restart a systemd unit — the carlos-app@ tenants and the bespoke units
//     addr-backed routes name (issue #110's consoles). Its half is the
//     comparison against a persisted high-water mark and the dispatch.
//
// The split is exactly config fast convergence's: systemctl cannot reach a
// child of another process, so a root-only dispatch would leave every warm
// exec instance — the commonest shape on the box, and the one a wedged
// instance usually is — serving on, unrestarted.
//
// SEED-DON'T-REPLAY governs both halves. A box that has never recorded a
// baseline records one and restarts NOTHING: the first sight of an object is
// never a request, or every upgrade would bounce the whole box.
package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"os"
	"path/filepath"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// restartApps lists the distinct (account, app) pairs with at least one
// restartable route on this box — the apps whose restart generation is worth
// one small GET per tick.
//
// The membership predicate is release.Adoptable, deliberately the SAME one the
// adopt pass moves and the fast sweep counts: a route a pass would not adopt
// is not one whose process this feature has any business cycling, and a second
// copy of that judgement here is exactly the drift that would let the two
// disagree. It admits addr-backed routes that name their own unit (issue
// #110's consoles) — which is half of why #113 exists — because Adoptable
// filters on lifecycle and app, never on backing.
func restartApps(routes []registry.Route) [][2]string {
	seen := map[[2]string]bool{}
	var out [][2]string
	for _, rt := range routes {
		if !release.Adoptable(rt) {
			continue
		}
		k := [2]string{release.RouteAccount(rt), rt.App}
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, k)
	}
	return out
}

// restartGenPass is one tick of restartGenLoop, split out for tests: read the
// restart-generation etag of every app this box serves and report WHICH of
// them moved. Same semantics — and the same reasons — as genPollPass:
//
//   - First sight of an app records silently and asks for nothing. A box
//     coming up must not restart everything it serves because it has never
//     seen these etags before; that is the seed-don't-replay rule, and it is
//     the whole safety property of this feature.
//   - An unchanged etag does nothing.
//   - Absent that stays absent does nothing, FOREVER: an app nobody has ever
//     restarted this way has no object and never will until someone asks.
//     That is the ordinary state of almost every app, not a fault.
//   - Any movement asks: the etag changed, or absent -> present (an app's
//     first ever restart request). present -> absent should not happen
//     (restart generations are only created and overwritten, never deleted),
//     but it counts as movement too — one extra root pass is cheap, and
//     pretending we did not see it would be a lie about the only thing this
//     function reports.
//   - The moved apps come back as a LIST, but the root request is one marker
//     touch however long that list is: the root pass re-reads every app's etag
//     itself and dispatches per app, so asking once per moved app would only
//     ask the same pass to run several times. The list is for the caller's own
//     half — which of ITS exec children to bounce.
//   - A read error that is not "not found" leaves that app's cache entry
//     exactly as it was and keeps evaluating the rest — the errors come back
//     for the caller to aggregate into ONE log line per pass. Clearing the
//     entry would turn a recovered blip into a bogus first sight or a bogus
//     restart.
//   - Apps that vanish from the route set lose their cache entries: a re-added
//     app is a first sight again, which is right, because a route that has
//     just been (re-)minted is starting its process fresh anyway.
//
// The cache is mutated in place — it lives across ticks in the loop, which is
// the whole point (there is nowhere else to remember what "changed" means).
func restartGenPass(ctx context.Context, routes []registry.Route, store release.Store, cache map[[2]string]string) (moved [][2]string, readErrs []error) {
	apps := restartApps(routes)
	live := make(map[[2]string]bool, len(apps))
	for _, k := range apps {
		live[k] = true
		_, etag, err := store.Get(ctx, release.RestartGenKey(k[0], k[1]))
		switch {
		case errors.Is(err, os.ErrNotExist):
			etag = genAbsent
		case err != nil:
			readErrs = append(readErrs, fmt.Errorf("%s/%s: %w", k[0], k[1], err))
			continue // cache entry untouched: this app is unknown this tick, not changed
		}
		prev, seen := cache[k]
		cache[k] = etag
		if seen && prev != etag {
			moved = append(moved, k)
		}
	}
	for k := range cache {
		if !live[k] {
			delete(cache, k)
		}
	}
	return moved, readErrs
}

// bounceExecRoutes cycles the agent's OWN children for the apps whose restart
// generation just moved, and returns how many it actually stopped. This is the
// half no root pass can perform: an exec instance is a child of THIS process,
// and systemctl has no name for it.
//
// The route filter is the complement of what rootRestartRoute can reach — no
// named unit, no unit backing — so the two halves cannot cycle the same
// process twice, and every restartable route is covered by exactly one of
// them.
//
// HIBERNATE-flagged routes are included, and that is not a contradiction of
// "never wake a sleeper": Bounce provably cannot start anything (it is a no-op
// unless the instance is AWAKE), so a sleeping instance is untouched and picks
// its next start up naturally, while a WARM hibernator — which is what a
// wedged instance usually is — gets exactly the cycle that was asked for. This
// is release.RestartHibernating's argument, in the one process that can act on
// it.
//
// A nil bounce (no activator armed on this box) is a working no-op: there are
// no children to cycle, and the unit half still runs.
func bounceExecRoutes(routes []registry.Route, moved [][2]string, bounce func(host string) bool) int {
	if bounce == nil || len(moved) == 0 {
		return 0
	}
	want := make(map[[2]string]bool, len(moved))
	for _, k := range moved {
		want[k] = true
	}
	n := 0
	for _, rt := range routes {
		if !release.Adoptable(rt) || rt.Unit != "" || rt.Backing == registry.BackingUnit {
			continue
		}
		if !want[[2]string{release.RouteAccount(rt), rt.App}] {
			continue
		}
		if bounce(rt.Host) {
			n++
			log.Printf("agent: restart requested: bounced exec instance %s", rt.Host)
		}
	}
	return n
}

// restartRequestMarker is the file restartGenLoop touches to ask a root pass
// to run now: carlos-restart.path watches it (PathChanged) and starts
// carlos-restart.service (`carlos adopt -restart-only`), which owns the half
// this unprivileged process cannot do — restarting units — and only that half.
//
// A sibling of configSyncMarker rather than a reuse of it, because the two
// relays land on different services: config's target is `carlos adopt
// -config-only`, which renders /etc/carlos/apps and restarts only the routes
// whose env file actually changed. A restart request changes no file, so that
// pass would find nothing to do and cycle nothing at all.
//
// It lives in the data dir, deliberately outside the *.config.env namespace
// reapConfigEnv sweeps — the reaper matches that suffix alone and must go on
// ignoring this.
const restartRequestMarker = "restart-requested"

// requestRootRestart touches the marker. The content is a timestamp only so an
// operator reading /data can see when the last request went out; systemd
// watches the path, not the bytes. Errors are the caller's to log and swallow:
// a request that cannot be written costs latency, not correctness, because
// carlos-adopt.timer's hourly pass runs the same comparison underneath it.
func requestRootRestart(dd string) error {
	return os.WriteFile(filepath.Join(dd, restartRequestMarker),
		[]byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o644)
}

// restartMarksFile is the ROOT pass's memory: the last restart generation it
// has already acted on, per app. It lives in the data dir beside the bake
// clock, in the same JSON + temp-file-rename shape and for the same
// cross-uid reason (see restartMarks.save).
const restartMarksFile = "restart-marks.json"

func restartMarksPath(dd string) string { return filepath.Join(dd, restartMarksFile) }

// restartMarks is that memory. Apps is keyed "<account>|<app>" — "|" is
// outside every character class a sqid or an app name allows, the same
// separator argument internal/release's bake clock makes for its own keys.
//
// Entries are never pruned when a route leaves the box. A vanished app's mark
// costs one map entry; DROPPING it would make the app's return look like a
// brand-new object and cycle it once for a request that was already served.
type restartMarks struct {
	Schema int               `json:"schema"` // 1
	Apps   map[string]string `json:"apps"`
}

func restartMarkKey(acct, app string) string { return acct + "|" + app }

// loadRestartMarks reads the marks file. `known` is the seed-don't-replay
// switch and the only subtle thing here: it is FALSE when the file is missing,
// unreadable, or does not parse — three different accidents with one correct
// response, which is to record what the bucket currently says and restart
// NOTHING this pass.
//
// That direction is the opposite of the bake clock's ("an unreadable clock
// fails toward baking"), and deliberately so: baking is the cautious act there,
// while restarting is the DISRUPTIVE act here. The cost of failing this way is
// that a box whose marks file was just wiped can drop ONE restart request —
// logged, and re-runnable by the person who typed it. The cost of failing the
// other way is a box that cycles every app it serves the moment its state file
// goes missing.
func loadRestartMarks(path string) (marks *restartMarks, known bool) {
	m := &restartMarks{Schema: 1, Apps: map[string]string{}}
	raw, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("adopt: restart marks %s unreadable (%v) — re-baselining, no restarts this pass", path, err)
		}
		return m, false
	}
	if err := json.Unmarshal(raw, m); err != nil {
		log.Printf("adopt: restart marks %s do not parse (%v) — re-baselining, no restarts this pass", path, err)
		return &restartMarks{Schema: 1, Apps: map[string]string{}}, false
	}
	if m.Apps == nil {
		m.Apps = map[string]string{}
	}
	m.Schema = 1
	return m, true
}

// save persists the marks via temp-file-in-the-same-dir + rename, the
// co-written-file pattern release.FirstSeen.Save documents at length: /data is
// written by BOTH uids on this box (carlos for the agent's seed below, root
// for this pass), and an in-place O_TRUNC write needs write permission on the
// existing file, so whichever uid created it would lock the other out forever.
// rename(2) only needs write permission on the directory, which both have. The
// temp name is minted fresh per attempt so a crash between write and rename
// can never leave cross-uid residue for the next save to trip over, and the
// 0600 CreateTemp mints is widened to 0644 BEFORE the rename so the other uid
// can still read it.
func (m *restartMarks) save(path string) error {
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	f, err := os.CreateTemp(filepath.Dir(path), "restart-marks-*.json")
	if err != nil {
		return err
	}
	tmp := f.Name()
	_, writeErr := f.Write(raw)
	closeErr := f.Close()
	if writeErr != nil {
		os.Remove(tmp)
		return writeErr
	}
	if closeErr != nil {
		os.Remove(tmp)
		return closeErr
	}
	if err := os.Chmod(tmp, 0o644); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp) // don't leave a stray temp file behind
		return err
	}
	return nil
}

// seedRestartMarks writes the baseline the ROOT pass compares against, ONCE,
// from the agent's first sweep — create-only (O_EXCL), so it can never
// overwrite a mark the root pass has already advanced.
//
// It exists to close a real hole in the handover between the two halves. The
// agent seeds its own baseline within seconds of starting; the root pass would
// otherwise not seed until it next ran, and a restart requested inside that
// window would arrive at a pass with no baseline — which, by the rule above,
// records and restarts nothing. The request would be silently dropped, having
// told its caller "requested". Creating the file here shrinks that window to
// the agent's first tick after boot, where the box has just restarted
// everything anyway.
//
// Absent objects are NOT recorded: an app with no restart generation has
// nothing to baseline, and its object's later appearance is a genuine request.
func seedRestartMarks(path string, cache map[[2]string]string) error {
	if _, err := os.Stat(path); err == nil {
		return nil // the root pass (or an earlier agent) already has a baseline
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	m := &restartMarks{Schema: 1, Apps: map[string]string{}}
	for k, etag := range cache {
		if etag == genAbsent {
			continue
		}
		m.Apps[restartMarkKey(k[0], k[1])] = etag
	}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return nil // lost the race to the root pass; its mark is the better one
		}
		return err
	}
	_, writeErr := f.Write(raw)
	if err := f.Close(); err != nil && writeErr == nil {
		writeErr = err
	}
	return writeErr
}

// restartPass is the ROOT half: for every app on this box whose restart
// generation has moved since the mark this box recorded, cycle that app's
// routes. Called from RunAdopt — on the marker-triggered `-restart-only` run
// (seconds after the request) and on the ordinary pass (the hourly floor
// underneath the relay, which can drop an event that lands while the service
// is mid-run).
//
// The rules, each a deliberate choice:
//
//   - An app with NO restart generation is skipped entirely and records
//     nothing: absent is legal forever.
//   - An unknown baseline (see loadRestartMarks) records and dispatches
//     nothing. Seed-don't-replay, at the only layer that could cycle a whole
//     box at once.
//   - A missing mark for ONE app under a known baseline IS movement: the
//     object exists, so somebody asked, and this box has never acted on it.
//   - HIBERNATING routes are skipped outright and not marked as a failure.
//     Restarting a process that is not running is meaningless, waking it to
//     restart it is worse (it would defeat hibernation for no gain), and it
//     will exec fresh on its next wake regardless — which is the restart. A
//     WARM hibernating exec instance is not left serving, though: the agent's
//     own bounce (bounceExecRoutes) reaches it, in the one process that can.
//   - A dispatch FAILURE still advances the mark, and logs. A restart request
//     is a point-in-time event, not a desired state: a named unit that exits
//     non-zero (a wrong unit name, a service that will not come back) would
//     otherwise be retried on every pass, forever, for a request somebody made
//     once. The journal line is the report; `carlos restart` again is the
//     retry.
//   - The mark is written only AFTER the dispatch, so a pass that dies
//     mid-cycle retries rather than swallowing the request.
//
// Holds, bake windows and the release ladder take no part in any of this:
// nothing about which version runs changes here, so there is nothing for them
// to gate.
func restartPass(ctx context.Context, routes []registry.Route, store release.Store, marksPath string, restart func(host string) error) {
	marks, known := loadRestartMarks(marksPath)
	changed := false
	for _, k := range restartApps(routes) {
		_, etag, err := store.Get(ctx, release.RestartGenKey(k[0], k[1]))
		if errors.Is(err, os.ErrNotExist) {
			continue // never asked for: nothing to record, nothing to do
		}
		if err != nil {
			log.Printf("adopt: restart generation %s/%s: %v (skipped this pass)", k[0], k[1], err)
			continue
		}
		key := restartMarkKey(k[0], k[1])
		prev, seen := marks.Apps[key]
		if !known {
			// Baseline only: this box has no memory it can trust, so it
			// records what the bucket says and cycles nothing.
			if !seen || prev != etag {
				marks.Apps[key] = etag
				changed = true
			}
			continue
		}
		if seen && prev == etag {
			continue
		}
		dispatched := 0
		for _, rt := range routes {
			if !release.Adoptable(rt) || rt.App != k[1] || release.RouteAccount(rt) != k[0] {
				continue
			}
			if rt.Hibernate {
				log.Printf("adopt: restart requested for %s/%s: %s is hibernating — left asleep (it execs fresh on its next wake)",
					k[0], k[1], rt.Host)
				continue
			}
			if err := restart(rt.Host); err != nil {
				log.Printf("adopt: restart requested for %s/%s: %s did not cycle: %v", k[0], k[1], rt.Host, err)
				continue
			}
			dispatched++
		}
		// One line per APP, not per route, and it says DISPATCHED rather than
		// cycled: an exec-backed route reaching rootRestartRoute lands on a
		// try-restart of a carlos-app@ unit that does not exist — a deliberate
		// no-op (the agent bounced that child itself) which this pass cannot
		// tell apart from a real one. Claiming "cycled" for it would be the
		// kind of lie issue #110 was made of.
		log.Printf("adopt: restart requested for %s/%s: dispatched to %d route(s)", k[0], k[1], dispatched)
		marks.Apps[key] = etag
		changed = true
	}
	// A first, unknown baseline is written even when nothing changed: that
	// write is what makes the NEXT pass a known one, and until it lands every
	// pass would re-baseline and drop whatever it was asked to do.
	if changed || !known {
		if err := marks.save(marksPath); err != nil {
			log.Printf("adopt: save restart marks %s: %v (the next pass may repeat a restart)", marksPath, err)
		}
	}
}

// restartGenLoop is the agent's half: every ~3s, read one small object per app
// this box serves and, when one moves, bounce that app's exec children here
// and touch the marker that asks a root pass to cycle everything else. The
// tick's whole decision lives in restartGenPass and bounceExecRoutes, which
// are tested; this is the thin plumbing around them, like adoptLoop and
// configGenLoop.
//
// Deliberately NOT folded into configGenLoop, though it is the same shape:
// that loop is gated on CARLOS_SECRETS_KEY (without the key it cannot render
// an app's environment at all, so it would poll to signal no one). Restarting
// needs no secrets key, no release key and no signature — so gating it on one
// would mean a box that happens to carry no secrets key silently has no
// restart verb, and the person typing `carlos restart` would be told
// "requested" by a console that was right, about a box that would never act.
//
// Deliberately NOT doing here:
//
//   - No fast first pass. The loop sleeps BEFORE its first tick and the first
//     sight of every app is silent (see restartGenPass): a box coming up must
//     not cycle everything it serves, and it has in any case just started all
//     of it.
//   - No unit restarting, and no marks bookkeeping. This process writes no
//     /etc and runs no systemctl: for anything unit-shaped it only touches
//     <dataDir>/restart-requested, which carlos-restart.path relays into a
//     root `carlos adopt -restart-only` run. That pass owns the marks file,
//     and this loop's in-memory cache is deliberately a SECOND, independent
//     memory — the two halves cycle disjoint sets of routes, so neither can
//     mark the other's work done.
func restartGenLoop(reg *registry.Registry, svc *activator.Service, dd string) {
	ctx := context.Background()
	store, err := openDeployStore(ctx)
	if err != nil {
		log.Printf("agent: restart request loop disabled: %v", err)
		return
	}
	bounce := bounceFn(svc)
	// One cache for the life of the process: what "changed" means is exactly
	// "differs from the last tick that could read it".
	cache := map[[2]string]string{}
	seeded := false
	log.Printf("agent: restart request loop armed (3s + jitter)")
	for {
		time.Sleep(3*time.Second + rand.N(time.Second))
		routes, err := reg.List()
		if err != nil {
			log.Printf("agent: restart poll: list routes: %v", err)
			continue
		}
		moved, readErrs := restartGenPass(ctx, routes, store, cache)
		if len(readErrs) > 0 {
			// ONE line per pass, never one per app: a bucket having a bad
			// minute would otherwise flood the journal at 20 lines a minute per
			// app. The count carries the scale, the first error the cause.
			log.Printf("agent: restart poll: %d apps unreadable: %v", len(readErrs), readErrs[0])
		}
		if !seeded && len(readErrs) == 0 {
			// After the first CLEAN pass, whose sightings are the baseline by
			// definition. A pass that could not read some app is not a
			// baseline: seeding from it would leave that app unrecorded, and
			// an unrecorded app under a known baseline reads as a request.
			// Create-only; see seedRestartMarks.
			if err := seedRestartMarks(restartMarksPath(dd), cache); err != nil {
				log.Printf("agent: seed restart marks: %v", err)
			}
			seeded = true
		}
		if len(moved) == 0 {
			continue
		}
		// This process's own children first — they are cycled here or nowhere,
		// and the write below can block on a busy /data.
		bounceExecRoutes(routes, moved, bounce)
		if err := requestRootRestart(dd); err != nil {
			log.Printf("agent: request root restart pass: %v", err)
			continue
		}
		log.Printf("agent: restart requested for %d app(s) on this box, asked for a root restart pass", len(moved))
	}
}
