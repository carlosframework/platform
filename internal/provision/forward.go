package provision

// The forward phase of the hub's instance pass (fleet public routes spec
// §4.3, docs/superpowers/specs/2026-10-29-fleet-public-routes-design.md).
// On the hub it mints a forward row for each fleet-placed record whose
// account owns its fleet, keeps one it cannot judge, and retires one the
// bucket or the owner rule no longer vouches for. On any other box it
// retires every forward row it holds. A row placed on a link is never
// minted over or retired, on any box. It writes and deletes forward rows
// only, through registry.PutForward and registry.DeleteForward; every other
// row at a host is left exactly as it is and the host is reported.

import (
	"errors"
	"fmt"
	"log"
	"slices"

	"github.com/carlosframework/platform/internal/registry"
)

// forwardRowFor is the forward row a fleet-placed record describes: the
// declared columns of spec §4.2 and nothing else. CreatedAt is PutForward's
// (kept from the existing row, else now), and every forbidden column is
// zero, so the row is InertForward by construction. FleetLabel is the
// record's box label (managed fleets 1b, rule 3), and a labelled row's
// FleetBox is that label, which is what PutForward stores; an unlabelled
// row's FleetBox is the bindings pass's.
func forwardRowFor(rec Record) registry.Route {
	rt := registry.Route{
		Host:        rec.Host,
		Kind:        registry.KindForward,
		Slug:        rec.Slug,
		App:         rec.App,
		Account:     rec.Account,
		Region:      rec.Region,
		Channel:     rec.Channel,
		RateLimit:   rec.RateLimitColumn(),
		Status:      "ready",
		Provisioned: true,
		FleetLabel:  rec.FleetBox,
		FleetBox:    rec.FleetBox,
	}
	projectReplicaAssignment(&rt, rec)
	stampDemoRoute(&rt, rec)
	return rt
}

// forwardCurrent reports whether existing already is want: an inert forward
// row with want's declared columns, its label included. FleetBox counts only
// when want is labelled (it must then be the label); on an unlabelled row it
// is the binding's, which this pass does not undo. Such a row is not written
// again, so a pass with nothing changing writes nothing (and wakes no
// registry watcher).
func forwardCurrent(existing, want registry.Route) bool {
	return existing.DemoID == want.DemoID && existing.DemoHost == want.DemoHost && existing.DemoLifetime == want.DemoLifetime && existing.DemoExpiresAt == want.DemoExpiresAt && existing.InertForward() &&
		existing.FleetBoxes == want.FleetBoxes && existing.Copies == want.Copies && existing.ReplicaRevision == want.ReplicaRevision && existing.ReplicaIncarnation == want.ReplicaIncarnation && (want.FleetBoxes == "" || existing.Stateless == want.Stateless) &&
		(want.FleetBoxes == "" || existing.FleetBox == "") &&
		existing.Status == want.Status &&
		existing.Provisioned == want.Provisioned &&
		existing.Slug == want.Slug &&
		existing.App == want.App &&
		existing.Account == want.Account &&
		existing.Region == want.Region &&
		existing.Channel == want.Channel &&
		existing.RateLimit == want.RateLimit &&
		existing.FleetLabel == want.FleetLabel &&
		(want.FleetLabel == "" || existing.FleetBox == want.FleetBox)
}

// forwardDecision is step 3's answer for one fleet-placed record.
type forwardDecision int

const (
	// forwardMint: PutForward the record's row (step 4).
	forwardMint forwardDecision = iota + 1
	// forwardKeep: mint nothing, and leave an existing forward row at the
	// host as it is. The pass cannot judge the host: the app's trash marker
	// would not read, the app is trashed but flagged production, or another
	// record names the host too.
	forwardKeep
	// forwardRetire: the app is in the trash and removable (marker read,
	// production clear); an existing row goes on a whole pass (step 5).
	forwardRetire
	// forwardRefuse: the record gives no forward row (a replica, a pool, an
	// unknown fleet, an account that does not own the fleet). An existing
	// row goes on a whole pass, as if the record were gone.
	forwardRefuse
)

// decideForward is spec §4.3 step 3 for one record the scan kept (fleet
// placed, skipped only at the fleet boundary). owners maps each fleet in
// the hub's fleets table to its owning account. disputed holds the hosts
// the pass cannot give a forward row to: one another record also names (an
// in-scope record, the collision of step 3, or any other record in the
// listing), one whose record exists but could not be used (protect), or
// one a listed record names whose GET failed (it may be another account's).
// trash is the instance pass's own answer for the record's app (trashFor).
// The string is the reason, for the log line.
//
// The refusals come first and mirror edge.FleetServeEligible's forward arm
// on the hub: a fleet in owners, a non-empty raw Account equal to the
// owner. A row this decision mints is one the hub's edge serves
// (TestForwardPhaseMintsOnlyRowsTheHubEdgeServes).
func decideForward(rec Record, owners map[string]string, disputed map[string]bool, trash trashState) (forwardDecision, string) {
	fleet, placed := registry.FleetPlacement(rec.Region)
	switch {
	case rec.Seed.DemoClaim() && rec.Seed.BlocksRun():
		return forwardRefuse, "claim seeds cannot be forwarded"
	case !placed:
		return forwardRefuse, fmt.Sprintf("region %q is not a fleet placement", rec.Region)
	case rec.Role == "replica":
		return forwardRefuse, "a replica record is never forwarded"
	case rec.Pool != "":
		return forwardRefuse, fmt.Sprintf("the record names pool %q, which has no meaning on a fleet", rec.Pool)
	}
	owner, known := owners[fleet]
	switch {
	case !known:
		return forwardRefuse, fmt.Sprintf("fleet %q is not in this hub's fleets table", fleet)
	case rec.Account == "" || rec.Account != owner:
		return forwardRefuse, fmt.Sprintf("account %q does not own fleet %q", rec.Account, fleet)
	case disputed[rec.Host]:
		return forwardKeep, "another record names this host"
	case trash.removable:
		return forwardRetire, "app in the trash"
	case trash.declineMint:
		return forwardKeep, "the app's trash marker would not read, or the app is in the trash and flagged production"
	}
	return forwardMint, ""
}

// forwardView is what one record scan says to the forward phase: the kept
// records by host, the disputed hosts, and the trash lookup over the same
// store.
type forwardView struct {
	fleet    map[string]Record
	disputed map[string]bool
	// collide holds the disputed hosts an in-scope record names too: the
	// instance pass logs those collisions (once per host per pass), so the
	// phase does not log its keep line for them again.
	collide  map[string]bool
	trashFor func(acct, app string) trashState
	// skipped holds the hosts a filtered scan judged no key of (S3 polling
	// part 4). A forward row there was minted after the scan selected (every
	// row's host is selected), so the hub has no verdict for it this pass and
	// keeps it. Nil on a full scan.
	skipped map[string]bool
}

func (v forwardView) decide(rec Record, owners map[string]string) (forwardDecision, string) {
	return decideForward(rec, owners, v.disputed, v.trashFor(rec.Account, rec.App))
}

// retirements is step 5's list over rows: each forward row that goes, with
// its reason. On a box that is not the hub, every one. On the hub, a row
// whose host no kept record names (the record is gone, or no longer fleet
// placed), and a row whose record's decision is retire or refuse; never a
// disputed host's row, nor one whose decision is keep or mint. A row placed
// on a link (registry.LinkPlacement) is never listed, on the hub or off it:
// it is the serving console's, and only the link's own doors remove it
// (linked deployments spec §6.2).
func (v forwardView) retirements(rows []registry.Route, hub bool, owners map[string]string) map[string]string {
	out := map[string]string{}
	for _, rt := range rows {
		if !rt.IsForward() {
			continue
		}
		if _, link := registry.LinkPlacement(rt.Region); link {
			continue
		}
		if !hub {
			out[rt.Host] = "this box is not the hub"
			continue
		}
		if v.disputed[rt.Host] || v.skipped[rt.Host] {
			continue
		}
		rec, ok := v.fleet[rt.Host]
		if !ok {
			out[rt.Host] = "record gone, or no longer placed on a fleet"
			continue
		}
		switch d, why := v.decide(rec, owners); d {
		case forwardRetire, forwardRefuse:
			out[rt.Host] = why
		}
	}
	return out
}

// forwardPhase is one pass's forward phase (spec §4.3 steps 2 to 5).
type forwardPhase struct {
	cfg  ReconcileConfig
	reg  *registry.Registry
	view forwardView
	// whole: the scan was whole and nothing failed to read, so step 5 may
	// retire.
	whole bool
	// confirm, when the pass reads a record view snapshot, walks the bucket
	// itself and returns its view, trash lookup over the bucket included;
	// false when that walk could not be read cleanly. Nil over the bucket.
	confirm func() (forwardView, bool)
}

// run does steps 2 to 5. The hub is a box whose FleetOwners is set.
func (p *forwardPhase) run() {
	hub := p.cfg.FleetOwners != nil
	if p.cfg.ClaimEnabled {
		if hub {
			log.Printf("provision: forward phase off: host claims are on; no forward row is minted or retired")
		}
		return
	}
	var owners map[string]string
	if hub {
		o, err := p.cfg.FleetOwners()
		if err != nil {
			log.Printf("provision: forward phase skipped this pass: the hub's fleets could not be read: %v", err)
			return
		}
		owners = o
	}
	rows, err := p.reg.List()
	if err != nil {
		log.Printf("provision: forward phase skipped this pass: list routes: %v", err)
		return
	}
	byHost := make(map[string]registry.Route, len(rows))
	for _, rt := range rows {
		byHost[rt.Host] = rt
	}

	if hub {
		hosts := make([]string, 0, len(p.view.fleet))
		for h := range p.view.fleet {
			hosts = append(hosts, h)
		}
		slices.Sort(hosts)
		for _, h := range hosts {
			rec := p.view.fleet[h]
			switch d, why := p.view.decide(rec, owners); d {
			case forwardMint:
				p.mint(rec, byHost)
			case forwardKeep:
				if !p.view.collide[h] {
					log.Printf("provision: forward %s: kept as it is, nothing minted: %s", h, why)
				}
			case forwardRefuse:
				log.Printf("provision: forward %s: refused: %s", h, why)
			}
			// forwardRetire is step 5's, logged there.
		}
	}

	if !p.whole {
		return
	}
	gone := p.view.retirements(rows, hub, owners)
	if len(gone) == 0 {
		return
	}
	// Over a record view snapshot, a removal the snapshot decides is decided
	// again from the bucket's own walk and a fresh-store trash read (S3
	// change-index design §4.4): a snapshot's absence is not the bucket's.
	// Off the hub nothing here depends on a record, so nothing is re-read.
	if hub && p.confirm != nil {
		live, ok := p.confirm()
		if !ok {
			log.Printf("provision: not retiring any forward row this pass: the record view would retire one, and the bucket's own walk could not be read cleanly")
			return
		}
		gone = live.retirements(rows, hub, owners)
	}
	hosts := make([]string, 0, len(gone))
	for h := range gone {
		hosts = append(hosts, h)
	}
	slices.Sort(hosts)
	for _, h := range hosts {
		if p.cfg.DryRun {
			log.Printf("provision: dry-run: would retire forward row %s (%s)", h, gone[h])
			continue
		}
		deleted, err := p.reg.DeleteForward(h)
		switch {
		case err != nil:
			log.Printf("provision: retire forward row %s: %v", h, err)
		case deleted:
			log.Printf("provision: retired forward row %s (%s)", h, gone[h])
		}
	}
}

// mint is step 4 for one record: PutForward, unless the row is already
// current. A row of another kind at the host (a hand row, a legacy placed
// row, another app's row) is never converted, overwritten or deleted: it
// stays exactly as it is and the host is logged, once per host per pass
// (spec §4.3 step 4, §4.7; preflight 4.4: a plain line, no throttle). A
// forward row placed on a link is held the same way: the link's, never this
// pass's (PutForward's disjoint placement classes are the backstop).
func (p *forwardPhase) mint(rec Record, byHost map[string]registry.Route) {
	want := forwardRowFor(rec)
	existing, ok := byHost[rec.Host]
	linkID, linkHeld := registry.LinkPlacement(existing.Region)
	switch {
	case ok && !existing.IsForward():
		p.held(rec.Host, fmt.Sprintf("kind %q, app %q, account %q", existing.Kind, existing.App, existing.Account))
		return
	case ok && linkHeld:
		p.held(rec.Host, fmt.Sprintf("the forward row of link %s, app %q, account %q", linkID, existing.App, existing.Account))
		return
	case ok && forwardCurrent(existing, want):
		return
	}
	if p.cfg.DryRun {
		log.Printf("provision: dry-run: would write forward row %s (app %q acct %q region %q)", rec.Host, rec.App, rec.Account, rec.Region)
		return
	}
	err := p.reg.PutForward(want)
	switch {
	case errors.Is(err, registry.ErrHostHeld):
		p.held(rec.Host, "taken since this pass listed the routes")
	case err != nil:
		log.Printf("provision: forward %s: write: %v", rec.Host, err)
	case ok:
		log.Printf("provision: forward %s: rewritten (app %q acct %q region %q)", rec.Host, rec.App, rec.Account, rec.Region)
	default:
		log.Printf("provision: forward %s: minted (app %q acct %q region %q)", rec.Host, rec.App, rec.Account, rec.Region)
	}
}

func (p *forwardPhase) held(host, what string) {
	log.Printf("provision: forward %s: not minted: another row holds the host (%s); leaving it as it is", host, what)
}
