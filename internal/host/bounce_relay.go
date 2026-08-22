// The root→agent bounce relay: adoption's missing exec restart on a hardened
// box.
//
// On a box whose agent runs inside carlos-edge.service's sandbox
// (ProtectSystem=strict, ReadWritePaths=/data /run/carlos — no /opt write),
// EVERY staging relays to the root pass (OnStageBlocked → carlos-stage.path →
// carlos-stage.service), and it is that root pass that repoints live/<host>
// and stamps Version. But an exec-backed instance's process is a child of the
// AGENT, and another process's children are not root's to stop
// (rootRestartRoute's own rule) — and the agent cannot pick up the slack
// afterwards, because by its next look the symlink already names the new
// version, so adoptHost's cur == ver short-circuit returns before the restart
// callback holding the real Bounce is ever consulted. Net: a warm exec child
// kept serving the old binary while X-Carlos-Version (stamped from the route
// row) already claimed the new one, until the activator's drift sweep
// (ConvergeGrace + one sweep interval, ~90-120s) cycled it — long enough for
// `carlos deploy` to report "live" up to two minutes early.
//
// The relay closes the gap with a marker file in the OPPOSITE direction of
// stageRequester's: root, from its restart callback's exec arm, writes
// <dataDir>/<host>.bounce-requested (requestAgentBounce); the agent consumes
// every such marker on its existing 2-3s fast tick (bounceRequestPass,
// fastTick's bounceLeg) and offers each to activator.BounceIfStale, then
// removes it.
//
// THE MARKER IS A REQUEST TO LOOK, NEVER AN INSTRUCTION TO CYCLE — that one
// property is the whole stale-marker story. The agent re-derives the cycle
// decision from live truth at consumption time (awake AND execed build ≠
// current live symlink, BounceIfStale), so every way a marker can outlive its
// reason is safe by construction:
//
//   - orphaned by an agent crash or a box reboot: the children it meets
//     execed the current symlink — no drift, no cycle, marker cleared;
//   - written for a repoint that was rolled back: the child matches the
//     rolled-back symlink — no cycle;
//   - overtaken by a second repoint: the child is cycled onto the LATEST
//     build, which is the correct destination anyway;
//   - replayed after the cycle: the fresh child matches — no cycle.
//
// Because the marker carries no authority, its content is informational (a
// timestamp for an operator reading /data) and nothing parses it; there is no
// version recorded in it to go stale.
//
// NO THROTTLE, unlike stageRequester, and deliberately: OnStageBlocked
// re-fires on every tick of a 2-3s loop while a stage stays blocked, but the
// restart callback that writes this marker fires only when a version actually
// MOVES — adoptHost returns on cur == ver before consulting it — so the write
// rate is one file per host per version change (plus one per exec route per
// `carlos restart` request through restartPass's shared callback, which the
// agent adjudicates to a no-op: a restart request moves no symlink).
//
// MIXED-VERSION FLEETS degrade to exactly today's behaviour in both
// directions. Old agent under new root: the markers are never read (one file
// per host, overwritten in place — bounded), reapConfigEnv ignores them (it
// matches *.config.env alone), and the drift sweep still converges every
// child; an upgraded agent later clears them as the no-ops they have become.
// New agent under old root: no markers exist, and the pass finds nothing.
//
// PERMISSIONS: root writes the marker 0o644 so the carlos-uid agent can read
// it, and the agent's REMOVE needs write permission on the data DIRECTORY,
// not the file — /data is chown carlos:carlos (bootstrap's privilegedPlan),
// the same cross-uid directory contract restartMarks.save documents.
package host

import (
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/activator"
)

// bounceRequestSuffix names the per-host marker files, beside their fixed
// siblings (stage-requested, restart-requested) and in the per-host shape of
// <host>.config.env — but deliberately outside the *.config.env namespace
// reapConfigEnv sweeps, which matches that suffix alone and must go on
// ignoring these.
const bounceRequestSuffix = ".bounce-requested"

func bounceRequestPath(dd, host string) string {
	return filepath.Join(dd, host+bounceRequestSuffix)
}

// requestAgentBounce is the ROOT side: a bounce callback for
// makeRestartRoute's exec arm in a process that cannot cycle the child (it
// belongs to the agent), which writes the per-host marker asking the process
// that can.
//
// It ALWAYS returns false — "nothing was cycled here" — and that is the
// honest answer twice over. First, a request is not a bounce: the "bounced
// exec instance" line arm 3 prints on true would be issue #110's lie again, a
// claimed cycle that has not happened; the agent prints that line itself when
// it actually cycles (bounceRequestPass). Second, false keeps arm 3's
// fallthrough to try-restart byte-identical to the nil-bounce dispatch this
// replaces — which still matters, because an exec-backed route with an ACTIVE
// carlos-app@<host> unit (issue #14's unstamped unit tenant) is cycled by
// that try-restart and by nothing else.
//
// Write failures are logged and swallowed, like every marker relay's: a
// request that cannot be written costs latency, never correctness — the
// activator's drift sweep (ConvergeGrace) converges the child within ~two
// minutes regardless.
//
// The host lands in a root-privileged filepath.Join, so its shape is checked
// here even though registry hosts are validated at their own doors: a row
// that could steer a root write outside the data dir is refused twice.
func requestAgentBounce(dd string) func(host string) bool {
	return func(host string) bool {
		if host == "" || host != filepath.Base(host) || strings.HasPrefix(host, ".") {
			log.Printf("adopt: refusing to write a bounce marker for %q: not a plain host name", host)
			return false
		}
		if err := os.WriteFile(bounceRequestPath(dd, host),
			[]byte(time.Now().UTC().Format(time.RFC3339)+"\n"), 0o644); err != nil {
			log.Printf("adopt: cannot ask the agent to bounce %s: %v (its drift sweep still converges the child)", host, err)
			return false
		}
		log.Printf("adopt: %s has an exec child only the agent can cycle — asked it to (marker %s%s)", host, host, bounceRequestSuffix)
		return false
	}
}

// bounceRequestPass is the AGENT side, one leg of every fast tick: offer each
// *.bounce-requested marker in the data dir to bounce (BounceIfStale — cycles
// only an awake child whose execed build no longer matches the live symlink),
// then REMOVE it, acted on or refused alike.
//
// Removal is unconditional for the same reason restartPass advances its mark
// on a failed dispatch: the request is point-in-time, and a refusal means its
// reason is gone (the child is asleep, converged, or was never this
// activator's — every stale-marker outcome), so its answer cannot change
// until something writes a NEW marker; retrying it every tick would poll
// forever. The floor under a genuinely dropped one is the drift sweep, which
// re-derives the same decision from the same live state every ≤30s. bounce ==
// nil (no activator armed) is the same story: no children exist to cycle, so
// the markers are cleared as the no-ops they are, not hoarded.
//
// Cost when idle: one ReadDir of the local data dir per tick and nothing else
// — no store reads, so fastTick's "an idle box pays one serial GET per tick"
// budget is untouched.
func bounceRequestPass(dd string, bounce func(host string) bool) {
	ents, err := os.ReadDir(dd)
	if err != nil {
		log.Printf("agent: bounce relay: read %s: %v", dd, err)
		return
	}
	for _, ent := range ents {
		name := ent.Name()
		host, ok := strings.CutSuffix(name, bounceRequestSuffix)
		if !ok || ent.IsDir() {
			continue
		}
		switch {
		case host == "":
			// A bare ".bounce-requested" names no host; removed below.
		case bounce == nil:
			log.Printf("agent: adopt relay: no activator armed — cleared the bounce request for %s", host)
		case bounce(host):
			log.Printf("agent: adopt relay: bounced exec instance %s onto its new version", host)
		default:
			log.Printf("agent: adopt relay: %s needs no bounce (asleep, or already on the live build) — cleared the request", host)
		}
		if err := os.Remove(filepath.Join(dd, name)); err != nil {
			log.Printf("agent: bounce relay: remove %s: %v", name, err)
		}
	}
}

// bounceIfStaleFn adapts an activator to bounceRequestPass's bounce
// parameter, nil-safe for the same reason bounceFn (agent.go) is: a box with
// no activator armed hands the pass a nil, which it reads as "no children
// exist" rather than dereferencing anything.
func bounceIfStaleFn(svc *activator.Service) func(host string) bool {
	if svc == nil {
		return nil
	}
	return svc.BounceIfStale
}
