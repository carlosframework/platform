package console

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// The keep page (plans 4d, Call 2): an owner of a lapsed account chooses
// which apps, instances and workers stay; the rest are turned off, newest
// first. A save takes effect at once: the handler re-converges and
// publishes in the same request.

// planKeepView is the keep page's body.
type planKeepView struct {
	Title, Intro, Save, Nothing string
	Rows                        []planKeepRow
}

// planKeepRow is one thing on the keep page.
type planKeepRow struct {
	Value, Name, Created, State string
	Keep, Indent                bool
}

// planKeepOffered is whether an account's owners get the keep page link:
// plans on, the account on the lapse path, and its running things or
// workers over.
func (s *Server) planKeepOffered(ctx context.Context, acct *Account) bool {
	if s.cfg.PlanCatalog == nil {
		return false
	}
	row, err := s.store.AccountPlanContext(ctx, acct.ID)
	if err != nil || !s.store.lapseEligible(row) {
		return false
	}
	states, err := s.store.CapStatesContext(ctx, acct.ID)
	if err != nil {
		return false
	}
	for _, st := range states {
		if (st.Cap == capRunningThings || st.Cap == capSidecars) && st.Level.over() {
			return true
		}
	}
	return false
}

// planKeepGate is the keep page's door: plans on (404 otherwise, as if the
// page did not exist) and an owner (the owner gate's not-found otherwise).
func (s *Server) planKeepGate(w http.ResponseWriter, r *http.Request) (addr, raw string, acct *Account, ok bool) {
	if s.cfg.PlanCatalog == nil {
		http.NotFound(w, r)
		return "", "", nil, false
	}
	return s.owner(w, r)
}

func (s *Server) handlePlanKeep(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, ok := s.planKeepGate(w, r)
	if !ok {
		return
	}
	p := s.accountPage(w, r, addr, raw, acct, RoleOwner)
	p.Title = planKeepCopy["keep.title"]
	p.ActiveNav = "settings"
	p.mobileParentSection("settings")
	view := &planKeepView{Title: planKeepCopy["keep.title"], Save: planKeepCopy["keep.save"]}
	p.PlanKeep = view
	row, err := s.store.AccountPlan(acct.ID)
	if err != nil || !s.store.lapseEligible(row) {
		if err != nil {
			log.Printf("console: plan keep %s: %v", acct.Sqid, err)
		}
		view.Nothing = planKeepCopy["keep.nothing"]
		s.render(w, http.StatusOK, "plan_keep", p)
		return
	}
	l, err := s.EffectiveLimits(acct)
	if err != nil || l == nil {
		view.Nothing = planKeepCopy["keep.failed"]
		s.render(w, http.StatusOK, "plan_keep", p)
		return
	}
	inv, err := s.lapseInventory(r.Context(), acct)
	if err != nil {
		log.Printf("console: plan keep %s: inventory: %v", acct.Sqid, err)
		view.Nothing = planKeepCopy["keep.failed"]
		s.render(w, http.StatusOK, "plan_keep", p)
		return
	}
	items, err := s.store.LapseItems(acct.ID)
	if err != nil {
		log.Printf("console: plan keep %s: items: %v", acct.Sqid, err)
	}
	// What is off is the effective set (Astra finding 8): an item turned
	// off itself, or a host the account's turned-off list carries, which
	// includes every instance and worker of an app that is off.
	off := map[string]bool{}
	for _, it := range items {
		if !it.DisabledAt.IsZero() {
			off[lapseKey(it.Kind, it.Ref)] = true
		}
	}
	for _, h := range row.Disabled {
		off[lapseKey(lapseInstance, h)] = true
		off[lapseKey(lapseSidecar, h)] = true
	}
	view.Intro = fmt.Sprintf(planKeepCopy["keep.intro"], l.RunningThings, l.SidecarsPerApp)
	add := func(x lapseThing, indent bool) {
		state := planKeepCopy["keep.on"]
		if off[lapseKey(x.Kind, x.Ref)] {
			state = planKeepCopy["keep.off"]
		}
		created := ""
		if !x.CreatedAt.IsZero() {
			created = x.CreatedAt.UTC().Format("2 January 2006")
		}
		view.Rows = append(view.Rows, planKeepRow{Value: planKeepValue(x), Name: x.Ref, Created: created,
			State: state, Keep: x.Keep, Indent: indent})
	}
	for _, x := range inv.Things {
		if x.Kind != lapseApp {
			continue
		}
		add(x, false)
		for _, y := range inv.Things {
			if y.Kind == lapseInstance && y.App == x.App {
				add(y, true)
			}
		}
		for _, y := range inv.Sidecars {
			if y.App == x.App {
				add(y, true)
			}
		}
	}
	s.render(w, http.StatusOK, "plan_keep", p)
}

// planKeepValue is a keep checkbox's value: the thing's kind, name and the
// creation time of the incarnation the page showed (Astra finding 7).
func planKeepValue(x lapseThing) string {
	return x.Kind + ":" + x.Ref + "@" + strconv.FormatInt(unixOrZero(x.CreatedAt), 10)
}

// planKeepThing resolves a submitted keep value to the inventory thing it
// names, only when that thing is still the incarnation the form showed: a
// thing deleted and recreated under the same name since is not it.
func planKeepThing(v string, byKey map[string]lapseThing) (lapseThing, bool) {
	kind, rest, ok := strings.Cut(v, ":")
	at := strings.LastIndex(rest, "@")
	if !ok || at < 0 || (kind != lapseApp && kind != lapseInstance && kind != lapseSidecar) {
		return lapseThing{}, false
	}
	created, err := strconv.ParseInt(rest[at+1:], 10, 64)
	if err != nil {
		return lapseThing{}, false
	}
	x, ok := byKey[lapseKey(kind, rest[:at])]
	if !ok || unixOrZero(x.CreatedAt) != created {
		return lapseThing{}, false
	}
	return x, true
}

func (s *Server) handlePlanKeepSave(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, ok := s.planKeepGate(w, r)
	if !ok {
		return
	}
	if !csrfFormOK(r, raw) {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	back := "/a/" + url.PathEscape(acct.Sqid) + "/plan/keep"
	// Read, validate, write and re-converge under the account's lapse lock
	// (Astra finding 1).
	defer s.lapseLock(acct.ID)()
	fail := func(msg string) {
		s.setFlash(w, "err", msg)
		http.Redirect(w, r, back, http.StatusSeeOther)
	}
	row, err := s.store.AccountPlan(acct.ID)
	if err != nil || !s.store.lapseEligible(row) {
		fail(planKeepCopy["keep.nothing"])
		return
	}
	l, err := s.EffectiveLimits(acct)
	if err != nil || l == nil {
		fail(planKeepCopy["keep.failed"])
		return
	}
	inv, err := s.lapseInventory(r.Context(), acct)
	if err != nil {
		log.Printf("console: plan keep %s: inventory: %v", acct.Sqid, err)
		fail(planKeepCopy["keep.failed"])
		return
	}
	byKey := map[string]lapseThing{}
	for _, list := range [][]lapseThing{inv.Things, inv.Sidecars} {
		for _, x := range list {
			byKey[lapseKey(x.Kind, x.Ref)] = x
		}
	}
	keep := map[string]bool{}
	for _, v := range r.Form["keep"] {
		x, ok := planKeepThing(v, byKey)
		if !ok {
			fail(planKeepCopy["keep.stale"])
			return
		}
		keep[lapseKey(x.Kind, x.Ref)] = true
	}
	// Count what stays as the cap does: a kept instance keeps its app.
	var staying []lapseThing
	perApp := map[string]int{}
	for key := range keep {
		x := byKey[key]
		switch x.Kind {
		case lapseApp, lapseInstance:
			staying = append(staying, x)
		case lapseSidecar:
			perApp[x.App]++
		}
	}
	things := placesUsed(lapseApps(staying))
	if l.RunningThings > 0 && things > l.RunningThings {
		fail(fmt.Sprintf(planKeepCopy["keep.too_many"], things, l.RunningThings))
		return
	}
	for _, n := range perApp {
		if l.SidecarsPerApp > 0 && n > l.SidecarsPerApp {
			fail(fmt.Sprintf(planKeepCopy["keep.too_many"], n, l.SidecarsPerApp))
			return
		}
	}
	chosen := len(keep)
	for _, x := range staying {
		// An instance is saved with its app, so chooseOff ranks the app too.
		keep[lapseKey(lapseApp, x.App)] = true
	}
	items, err := s.store.LapseItems(acct.ID)
	if err != nil {
		fail(planKeepCopy["keep.failed"])
		return
	}
	itemOf := map[string]lapseItem{}
	for _, it := range items {
		itemOf[lapseKey(it.Kind, it.Ref)] = it
	}
	now := time.Now()
	for key, x := range byKey {
		it, has := itemOf[key]
		current := has && unixOrZero(it.ThingCreated) == unixOrZero(x.CreatedAt)
		var err error
		switch {
		case keep[key]:
			put := lapseItem{AccountID: acct.ID, App: x.App, Kind: x.Kind, Ref: x.Ref, ThingCreated: x.CreatedAt, Keep: true, UpdatedAt: now}
			if current {
				put.DisabledAt = it.DisabledAt
			}
			if !current || !it.Keep {
				err = s.store.PutLapseItem(r.Context(), put)
			}
		case current && it.Keep && !it.DisabledAt.IsZero():
			it.Keep, it.UpdatedAt = false, now
			err = s.store.PutLapseItem(r.Context(), it)
		case current && it.Keep:
			err = s.store.DeleteLapseItem(r.Context(), acct.ID, it.App, it.Kind, it.Ref)
		}
		if err != nil {
			log.Printf("console: plan keep %s: %v", acct.Sqid, err)
			fail(planKeepCopy["keep.failed"])
			return
		}
	}
	s.audit(acct, accountAuditSubject, addr, "plan.keep", fmt.Sprintf("chose %d things to keep", chosen))
	// Take effect at once: re-converge, then publish.
	if err := s.planGraceAccountLocked(r.Context(), acct, now); err != nil {
		log.Printf("console: plan keep %s: grace: %v", acct.Sqid, err)
	}
	if row, err := s.store.AccountPlan(acct.ID); err == nil && row != nil && s.cfg.Releases != nil {
		if err := s.publishAccountLimits(r.Context(), *row, now); err != nil {
			log.Printf("console: plan keep %s: publish: %v", acct.Sqid, err)
		}
	}
	s.setFlash(w, "ok", planKeepCopy["keep.saved"])
	http.Redirect(w, r, back, http.StatusSeeOther)
}
