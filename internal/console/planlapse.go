package console

import (
	"context"
	"fmt"
	"log"
	"slices"
	"time"

	"github.com/carlosframework/platform/internal/plans"
)

// lapseEligible reports whether an account is on the lapse path (plans 4d):
// its limits fell from a paid assignment and it is not sponsored. Sponsored
// accounts never are (spec §9.2).
func lapseEligible(row *AccountPlanRow) bool {
	return row != nil && !row.LapseSince.IsZero() && !planRowSponsored(row)
}

func planRowSponsored(row *AccountPlanRow) bool {
	return row.Sponsored != nil || row.Source == PlanSourceSponsored
}

// lapseStarted reports whether moving from old to the new assignment starts
// a lapse: plans are on, the new assignment is not sponsored, the old one
// was paid (a paid plan or any pack, and not sponsored), and a limit the
// lapse lifecycle governs fell. An old assignment the catalog can no longer
// price starts nothing.
func (s *Server) lapseStarted(old *AccountPlanRow, plan string, packs map[string]int, sponsored *plans.Limits) bool {
	cat := s.cfg.PlanCatalog
	if cat == nil || sponsored != nil {
		return false
	}
	oldPlan, oldPacks := cat.DefaultPlan, map[string]int(nil)
	if old != nil {
		if planRowSponsored(old) {
			return false
		}
		oldPlan, oldPacks = old.Plan, old.Packs
	}
	p, ok := cat.Plans[oldPlan]
	if !ok {
		return false
	}
	paid := p.Paid
	for _, q := range oldPacks {
		if q > 0 {
			paid = true
		}
	}
	if !paid {
		return false
	}
	was, err := cat.Effective(oldPlan, oldPacks, nil)
	if err != nil {
		return false
	}
	next, err := cat.Effective(plan, packs, nil)
	if err != nil {
		return false
	}
	return plans.LimitsFell(was, next)
}

// applyAccountPlan is the one way an account's plan changes. The operator
// door uses it, and billing (Plan 6, Checkout) calls it for every
// subscription change, so a paid account whose limits fall always starts a
// lapse (plans 4d). It writes the plan, marks the lapse when one starts
// (restarting the lapse caps' grace), runs the account's grace pass at once
// so a raise turns things back on in the same call, and publishes the
// account's limits record best-effort (the publish pass retries anything
// this misses). ErrAccountGone comes back unchanged. With
// no catalog it writes exactly what Store.SetAccountPlan writes.
func (s *Server) applyAccountPlan(ctx context.Context, acct *Account, plan string, packs map[string]int, source string,
	sponsored *plans.Limits, reason, by string, now time.Time) error {
	// The plan write, the lapse mark, the grace reset and the re-converge
	// happen under the account's lapse lock, so a grace pass that read the
	// old plan cannot converge after them (Astra finding 1).
	defer s.lapseLock(acct.ID)()
	old, err := s.store.AccountPlan(acct.ID)
	if err != nil {
		return err
	}
	if _, err := s.store.SetAccountPlan(acct.ID, plan, packs, source, sponsored, reason, by, now); err != nil {
		return err
	}
	if s.lapseStarted(old, plan, packs, sponsored) {
		if err := s.store.MarkLapse(acct.ID, now); err != nil {
			return err
		}
		// Each fall gets its own grace: the lapse caps' clocks start afresh.
		for _, c := range lapseCaps {
			if err := s.store.DeleteCapState(acct.ID, c); err != nil {
				return err
			}
		}
	}
	if s.cfg.Releases == nil || s.cfg.PlanCatalog == nil {
		return nil
	}
	// Re-converge now, so paying again turns things back on in this call.
	if err := s.planGraceAccountLocked(ctx, acct, now); err != nil {
		log.Printf("console: plan %s: grace: %v", acct.Sqid, err)
	}
	row, err := s.store.AccountPlan(acct.ID)
	if err != nil {
		log.Printf("console: plan %s: reread: %v", acct.Sqid, err)
		return nil
	}
	if row != nil {
		if err := s.publishAccountLimits(ctx, *row, now); err != nil {
			log.Printf("console: plan %s: publish: %v", acct.Sqid, err)
		}
	}
	return nil
}

// lapseKey identifies a thing, or its item row, within one account.
func lapseKey(kind, ref string) string { return kind + "\x00" + ref }

// lapseCaps are the caps whose leftovers a lapse turns off.
var lapseCaps = []capID{capRunningThings, capSidecars, capCustomDomains}

// convergeLapse turns off what an eligible account no longer pays for, and
// back on what it does (plans 4d). Each kind is decided on its own cap:
// once that cap is past grace and notice (afterGraceDue) its whole
// selection is off; before then only things already off stay off, and
// only while they are still beyond the limits. So a raise turns things
// back on at once, and a further fall waits for its own grace. It records
// the result in plan_lapse_items and the account's disabled host list, and
// ends the lapse when nothing is off and nothing is over.
func (s *Server) convergeLapse(ctx context.Context, acct *Account, row *AccountPlanRow, l *plans.Limits,
	states map[capID]capState, inv *lapseInventory, now time.Time) error {
	items, err := s.store.LapseItems(acct.ID)
	if err != nil {
		return err
	}
	byKey := map[string]lapseItem{}
	for _, it := range items {
		byKey[lapseKey(it.Kind, it.Ref)] = it
	}
	// isOff: the item is this incarnation's and is off.
	isOff := func(x lapseThing) bool {
		it, ok := byKey[lapseKey(x.Kind, x.Ref)]
		return ok && !it.DisabledAt.IsZero() && unixOrZero(it.ThingCreated) == unixOrZero(x.CreatedAt)
	}
	reasons := map[string]string{}
	next := func(c capID, selected []lapseThing, reason string) []lapseThing {
		due := afterGraceDue(states[c], now)
		var out []lapseThing
		for _, x := range selected {
			if due || isOff(x) {
				out = append(out, x)
				reasons[lapseKey(x.Kind, x.Ref)] = reason
			}
		}
		return out
	}
	var off []lapseThing
	off = append(off, next(capRunningThings, chooseOff(inv.Things, l.RunningThings),
		fmt.Sprintf(planNoticeCopy["audit.reason.running_things"], l.RunningThings))...)
	off = append(off, next(capSidecars, sidecarsOff(inv.Sidecars, l.SidecarsPerApp),
		fmt.Sprintf(planNoticeCopy["audit.reason.sidecars"], l.SidecarsPerApp))...)
	if !l.CustomDomains {
		off = append(off, next(capCustomDomains, inv.Domains, planNoticeCopy["audit.reason.custom_domains"])...)
	}
	offKeys := map[string]bool{}
	for _, x := range off {
		offKeys[lapseKey(x.Kind, x.Ref)] = true
	}
	seen := map[string]bool{}
	for _, list := range [][]lapseThing{inv.Things, inv.Sidecars, inv.Domains} {
		for _, x := range list {
			key := lapseKey(x.Kind, x.Ref)
			seen[key] = true
			it, has := byKey[key]
			current := has && unixOrZero(it.ThingCreated) == unixOrZero(x.CreatedAt)
			switch {
			case offKeys[key] && current && !it.DisabledAt.IsZero():
				// Already off: keeps its DisabledAt.
			case offKeys[key]:
				put := lapseItem{AccountID: acct.ID, App: x.App, Kind: x.Kind, Ref: x.Ref, ThingCreated: x.CreatedAt,
					Keep: current && it.Keep, DisabledAt: now, UpdatedAt: now}
				if err := s.store.PutLapseItem(ctx, put); err != nil {
					return err
				}
				s.audit(acct, x.App, "plan", "plan.turned_off", fmt.Sprintf(planNoticeCopy["audit.turned_off"], x.Ref, reasons[key]))
			case current && !it.DisabledAt.IsZero():
				if err := s.lapseItemOn(ctx, acct, it, now); err != nil {
					return err
				}
			case has && !current:
				// A row for an earlier thing of the same name.
				s.dropStaleLapseItem(ctx, acct, it)
			}
		}
	}
	for key, it := range byKey {
		if !seen[key] {
			s.dropStaleLapseItem(ctx, acct, it)
		}
	}
	if _, err := s.store.SetAccountDisabled(acct.ID, lapseHosts(off, inv), now); err != nil {
		return err
	}
	if len(off) == 0 {
		for _, c := range lapseCaps {
			if st, ok := states[c]; ok && st.Level.over() {
				return nil
			}
		}
		return s.store.ClearLapse(acct.ID)
	}
	return nil
}

// dropStaleLapseItem deletes an item for a thing that is gone. A delete
// that cannot be admitted (its app no longer exists, Astra finding 6) is
// logged and skipped: stale bookkeeping never stops the account's
// convergence.
func (s *Server) dropStaleLapseItem(ctx context.Context, acct *Account, it lapseItem) {
	if err := s.store.DeleteLapseItem(ctx, acct.ID, it.App, it.Kind, it.Ref); err != nil {
		log.Printf("console: plan lapse %s: stale item %s %s of %s left: %v", acct.Sqid, it.Kind, it.Ref, it.App, err)
	}
}

// lapseItemOn turns one item back on: a kept item keeps its row with
// DisabledAt cleared, any other row goes.
func (s *Server) lapseItemOn(ctx context.Context, acct *Account, it lapseItem, now time.Time) error {
	var err error
	if it.Keep {
		it.DisabledAt, it.UpdatedAt = time.Time{}, now
		err = s.store.PutLapseItem(ctx, it)
	} else {
		err = s.store.DeleteLapseItem(ctx, acct.ID, it.App, it.Kind, it.Ref)
	}
	if err != nil {
		return err
	}
	s.audit(acct, it.App, "plan", "plan.turned_on", fmt.Sprintf(planNoticeCopy["audit.turned_on"], it.Ref))
	return nil
}

// clearLapseOff turns everything a lapse turned off back on, without an
// inventory: the account is no longer on the lapse path (sponsored, its
// lapse cleared, or plans that no longer govern it). Sponsorship ends a
// lapse for good (Astra finding 3): its mark and its caps' grace clocks
// go, so losing the sponsorship later never resumes the old lapse.
func (s *Server) clearLapseOff(ctx context.Context, acct *Account, row *AccountPlanRow, now time.Time) error {
	if row != nil && planRowSponsored(row) && !row.LapseSince.IsZero() {
		if err := s.store.ClearLapse(acct.ID); err != nil {
			return err
		}
		for _, c := range lapseCaps {
			if err := s.store.DeleteCapState(acct.ID, c); err != nil {
				return err
			}
		}
	}
	items, err := s.store.LapseItems(acct.ID)
	if err != nil {
		return err
	}
	for _, it := range items {
		if it.DisabledAt.IsZero() {
			continue
		}
		if err := s.lapseItemOn(ctx, acct, it, now); err != nil {
			return err
		}
	}
	_, err = s.store.SetAccountDisabled(acct.ID, nil, now)
	return err
}

// lapseCapOf is the lapse cap an item kind is turned off under.
func lapseCapOf(kind string) capID {
	switch kind {
	case lapseSidecar:
		return capSidecars
	case lapseDomain:
		return capCustomDomains
	}
	return capRunningThings
}

// lapseStages answers planStage's lapse question for acct, reading the plan
// row and the lapse items once. A store error, or an account not on the
// lapse path, answers "" for every row.
func (s *Server) lapseStages(acct *Account) func(capState) string {
	none := func(capState) string { return "" }
	row, err := s.store.AccountPlan(acct.ID)
	if err != nil || !lapseEligible(row) {
		return none
	}
	items, err := s.store.LapseItems(acct.ID)
	if err != nil {
		return none
	}
	off := map[capID]bool{}
	for _, it := range items {
		if !it.DisabledAt.IsZero() {
			off[lapseCapOf(it.Kind)] = true
		}
	}
	return func(st capState) string {
		if !slices.Contains(lapseCaps, st.Cap) {
			return ""
		}
		switch {
		case off[st.Cap]:
			return "lapse_off"
		case st.Level.over():
			return "lapse_grace"
		}
		return ""
	}
}

// lapseLastOff is, per lapse cap, when the newest thing of its kind was
// turned off. A store error is no times: reminders fall back to weekly.
func (s *Server) lapseLastOff(acct *Account) map[capID]time.Time {
	out := map[capID]time.Time{}
	items, err := s.store.LapseItems(acct.ID)
	if err != nil {
		return out
	}
	for _, it := range items {
		if c := lapseCapOf(it.Kind); it.DisabledAt.After(out[c]) {
			out[c] = it.DisabledAt
		}
	}
	return out
}

// lapseOffNames is what a lapse has turned off, as owners know it: app
// names and hosts, sorted.
func (s *Server) lapseOffNames(acct *Account) []string {
	items, err := s.store.LapseItems(acct.ID)
	if err != nil {
		return nil
	}
	var out []string
	for _, it := range items {
		if !it.DisabledAt.IsZero() {
			out = append(out, it.Ref)
		}
	}
	slices.Sort(out)
	return out
}
