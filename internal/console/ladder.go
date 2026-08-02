package console

// The app page's ladder section — the console half of the pipelines spec
// (§3 the ladder, §5 guard rails, §7 console surface).
//
// One screen that answers "what is on each rung, who put it there, and which
// hosts are serving it", plus the only promotions the ladder permits: the
// step from one rung to the next. It is assembled from what the page already
// reads — the app's channel pointers and its registry routes — so it can
// disagree with neither.
//
// Two things it deliberately is not. It is not a second promote path: the
// controls post to the app's one promote endpoint, which enforces the ladder
// and the passkey gate for everybody, so a hand-written POST meets the same
// doors as a button. And it is not an environment view — environments do not
// exist yet (spec §4, deferred), which is why the one place this file guesses
// at "production" is quarantined in prodWiredCanaryHosts below.

import (
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// LadderRung is one rung of the app's ladder, with everything sitting on it.
type LadderRung struct {
	// Rung is the rung's name: canary, edge, beta or stable.
	Rung string
	// Gate is what it takes to get here, in one line (spec §3's gate table).
	Gate string
	// Channels are the channels belonging to this rung — one for edge, beta
	// and stable; any number for canary, which is the rung with names.
	Channels []LadderChannel
	// Up describes the step to the next rung: the promote control, or the
	// reason there is not one. nil on stable, which is the top.
	Up *LadderStep
}

// LadderChannel is one channel on a rung: what it holds and who is serving it.
type LadderChannel struct {
	Channel, Version string
	PromotedAt       time.Time
	// Actor is who promoted the version this channel holds, read from the
	// pointer's signed audit trail. "" is the ordinary case for now, not an
	// error: the trail is new and every pointer written before it has none.
	Actor string
	// Hotfix records that this promotion bypassed the ladder.
	Hotfix bool
	// Err carries a pointer that would not read or verify, and a channel that
	// hosts follow but that nothing has ever been published to. Both are one
	// line of bad news on one rung, never a failed page.
	Err string
	// Routes are the hosts subscribed to this channel.
	Routes []LadderRoute
}

// LadderRoute is one host under the channel it follows.
type LadderRoute struct {
	Host string
	// Canary is whether this host follows a canary channel at all.
	Canary bool
	// ProdWired is the conspicuous case: a canary in front of everybody. See
	// prodWiredCanaryHosts for exactly how much this claim is worth.
	ProdWired bool
}

// LadderStep is the move from one rung to the one above it.
type LadderStep struct {
	// To is the rung above.
	To string
	// Version is what the rung below currently holds — the version the
	// control would promote. "" when the rung below holds nothing, or holds
	// it on a pointer that will not read, and so there is nothing to offer.
	Version string
	// Note is shown instead of a control: why this step is not a promotion,
	// or why it cannot be offered right now.
	Note string
	// StepUp warns that taking this step will ask for a passkey. Display
	// only — the gate itself is server-side, in the promote handler.
	StepUp bool
}

// gates are spec §3's gate table, in the words a person reading the page
// needs rather than the words the table uses.
var gates = map[string]string{
	release.RungCanary: "No gate — a canary is proven before it is a candidate, and may be wired to anything, including production.",
	release.RungEdge:   "Merged to main. Nothing is promoted onto edge.",
	release.RungBeta:   "Sign-off by an account member, recorded.",
	release.RungStable: "Sign-off by an account owner with a passkey, recorded, after the bake window.",
}

// assembleLadder folds an app's channels and routes into the four rungs.
//
// A channel outside the ladder's vocabulary (and any host following one) is
// not on the ladder and does not appear here — the Channels table below still
// lists it. A host following a rung channel that has no pointer DOES appear,
// as an error line: a host serving nothing is exactly the kind of thing this
// section exists to stop being invisible.
func assembleLadder(channels []ChannelView, routes []RouteView) []LadderRung {
	prod := prodWiredCanaryHosts(routes)
	byChannel := map[string][]LadderRoute{}
	for _, rt := range routes {
		rung, ok := release.Rung(rt.Channel)
		byChannel[rt.Channel] = append(byChannel[rt.Channel], LadderRoute{
			Host:      rt.Host,
			Canary:    ok && rung == release.RungCanary,
			ProdWired: prod[rt.Host],
		})
	}
	entries := map[string][]LadderChannel{}
	for _, cv := range channels {
		rung, ok := release.Rung(cv.Name)
		if !ok {
			continue
		}
		entries[rung] = append(entries[rung], LadderChannel{
			Channel: cv.Name, Version: cv.Version, PromotedAt: cv.PromotedAt,
			Actor: cv.Actor, Hotfix: cv.Hotfix, Err: cv.Err,
			Routes: byChannel[cv.Name],
		})
		delete(byChannel, cv.Name)
	}
	// Whatever is left is a host following a channel with no pointer behind
	// it. Only rung channels are shown, for the reason in the doc comment.
	for ch, rts := range byChannel {
		rung, ok := release.Rung(ch)
		if !ok {
			continue
		}
		entries[rung] = append(entries[rung], LadderChannel{
			Channel: ch, Routes: rts,
			Err: "nothing is published on this channel — these hosts are following a pointer that does not exist",
		})
	}
	out := make([]LadderRung, 0, 4)
	ladder := []string{release.RungCanary, release.RungEdge, release.RungBeta, release.RungStable}
	for i, rung := range ladder {
		chans := entries[rung]
		// Map iteration ordered nothing above; canary is the rung that can
		// hold several, and a list that reshuffles per request is unreadable.
		sort.Slice(chans, func(a, b int) bool { return chans[a].Channel < chans[b].Channel })
		lr := LadderRung{Rung: rung, Gate: gates[rung], Channels: chans}
		if i+1 < len(ladder) {
			lr.Up = stepUp(rung, ladder[i+1], chans)
		}
		out = append(out, lr)
	}
	return out
}

// stepUp describes the move from one rung to the next: a control when the
// ladder permits one and there is something to promote, otherwise the reason.
// The rule it encodes is release.PromotionAllowed's, in the direction the page
// draws — nothing is promoted onto edge, and the two real steps are edge→beta
// and beta→stable.
func stepUp(from, to string, chans []LadderChannel) *LadderStep {
	s := &LadderStep{To: to, StepUp: to == release.RungStable}
	if to == release.RungEdge {
		s.Note = "Nothing is promoted onto edge — merging to main is what puts a build there."
		return s
	}
	// edge and beta hold exactly one channel, named for the rung.
	for _, c := range chans {
		if c.Err == "" && c.Version != "" {
			s.Version = c.Version
			break
		}
	}
	if s.Version == "" {
		s.Note = "Nothing on " + from + " to promote."
	}
	return s
}

// prodWiredCanaryHosts is THE INFERENCE, and it is alone in this file on
// purpose.
//
// Spec §5 wants a canary wired to a production environment flagged
// conspicuously, because an unreviewed build serving everybody must not be
// discoverable only by reading the registry. But environments (spec §4) do
// not exist yet — they are a subsystem with their own plan — so there is
// nothing on a route that says "production" today.
//
// Until there is, production is inferred from the route being the app's
// PRIMARY host: the apex it is reached at, picked as fewest labels, then
// shortest, then alphabetical. A canary on `keymail.dev` is in front of
// everybody; a canary on `rc.keymail.dev` is a side door somebody opened on
// purpose. It is a heuristic and it is allowed to be wrong in both directions
// — it flags, it never restricts.
//
// WHEN ENVIRONMENTS LAND: delete the heuristic and answer from the route's
// environment instead. This function is the whole of what has to change; its
// callers only ever ask "is this host a prod-wired canary".
func prodWiredCanaryHosts(routes []RouteView) map[string]bool {
	primary := ""
	better := func(a, b string) bool {
		la, lb := strings.Count(a, "."), strings.Count(b, ".")
		if la != lb {
			return la < lb
		}
		if len(a) != len(b) {
			return len(a) < len(b)
		}
		return a < b
	}
	for _, rt := range routes {
		if rt.Host == "" {
			continue
		}
		if primary == "" || better(rt.Host, primary) {
			primary = rt.Host
		}
	}
	out := map[string]bool{}
	for _, rt := range routes {
		if rt.Host != primary {
			continue
		}
		if rung, ok := release.Rung(rt.Channel); ok && rung == release.RungCanary {
			out[rt.Host] = true
		}
	}
	return out
}
