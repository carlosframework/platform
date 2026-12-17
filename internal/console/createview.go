package console

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/regionlabel"
)

type createView struct {
	Name, Region, Suffix         string
	HA, Repeat, Fleet            bool
	Field, Error                 string
	Cap                          *planCapError
	Heading, Usage, Action, Help string
}

func (s *Server) renderCreate(w http.ResponseWriter, r *http.Request, addr, raw string, acct *Account, role string, draft createView) {
	frame := s.accountPage
	if r.Method == http.MethodPost {
		frame = s.accountFrame
	}
	p := frame(w, r, addr, raw, acct, role)
	p.Title = journeyCopy["title"]
	p.ActiveNav = "apps"
	p.mobileParentSection("apps")
	if draft.Cap != nil {
		s.createLimit(r, acct, role, &draft)
		p.Create = draft
		s.render(w, http.StatusConflict, "app_new", p)
		return
	}
	draft.Suffix = s.apexHost(acct.Sqid, "")
	if reg, err := openRegistry(s.cfg.Registry); err == nil {
		fleets, _ := reg.ListFleets()
		for _, f := range fleets {
			if f.Account == acct.Sqid {
				draft.Fleet = true
				break
			}
		}
	}
	p.RegionPicker = s.newAppPicker(r.Context(), s.personIP(r))
	if p.RegionPicker != nil && !slices.ContainsFunc(p.RegionPicker.Options, func(o regionOption) bool { return o.Value == draft.Region }) {
		draft.Region = autoRegion
	}
	p.NewAppAnalytics = s.newAppAnalytics(r.Context(), acct.Sqid)
	if p.NewAppAnalytics != nil && role == RoleOwner && draft.Error != "" {
		if count := r.FormValue("count"); validCount(count) {
			p.NewAppAnalytics.On = count == "edge"
		}
	}
	if s.haPoolListed(acct) {
		switch {
		case p.RegionPicker != nil:
			p.NewAppHA = slices.ContainsFunc(p.RegionPicker.Options, func(o regionOption) bool { return o.HA })
		case s.haPoolFor("") != "":
			p.NewAppHA, p.NewAppHAHomeRegion = true, s.homeRegionOut("")
		}
	}
	status := http.StatusOK
	if draft.Error != "" {
		status = http.StatusUnprocessableEntity
		if draft.Field == "form" {
			status = http.StatusServiceUnavailable
		}
	}
	p.Create = draft
	s.render(w, status, "app_new", p)
}

func (s *Server) createLimit(r *http.Request, acct *Account, role string, v *createView) {
	c := journeyCopy
	v.Heading = c["full"]
	if v.Cap.used < v.Cap.limit {
		v.Heading = c["adoption"]
	}
	v.Usage = fmt.Sprintf(c["usage"], v.Cap.used, v.Cap.limit)
	if v.Cap.limit == 1 {
		v.Usage = fmt.Sprintf(c["one"], v.Cap.used)
	}
	switch {
	case s.billing == nil:
		v.Help = c["operator"]
	case role != RoleOwner:
		v.Help = c["member"]
	default:
		v.Action = c["billing"]
		// Use the very offers the destination GET will show, including
		// pending payments, operator plans and pack-only subscriptions.
		if in, err := s.billingPageInputFor(acct, role, time.Now()); err == nil {
			view := s.billingViewFor(r, in, decideBillingPage(in))
			if view.Buy != nil && len(view.Buy.Plans) > 0 || view.Change != nil && len(view.Change.Upgrades) > 0 {
				v.Action = c["upgrade"]
			}
		}
	}
}

// handleNewAppForm is the create-app page; the claim itself stays on
// POST /a/{sqid}/apps/new (handleNewApp).
func (s *Server) handleNewAppForm(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, role, ok := s.account(w, r)
	if !ok {
		return
	}
	s.renderCreate(w, r, addr, raw, acct, role, createView{Repeat: r.URL.Query().Get("repeat") == "1"})
}

// handleNewApp is the browser door onto claimApp: the account page's New app
// form. Any member may claim a FREE name — creation grants nothing promotion
// doesn't already gate — and unlike the CLI door it carries no rate limit: a
// session behind CSRF is not the stolen-credential shape the API budget
// exists for, and this form is the escape hatch when that budget is honestly
// spent.
//
// An OWNER may additionally claim a name whose objects already exist under
// this account's own prefix (#79, claimApp's ownerClaim). A plain member
// cannot: adopting existing release history is an ownership act.
func (s *Server) handleNewApp(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, role, ok := s.account(w, r)
	if !ok {
		return
	}
	if !csrfFormOK(r, raw) {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	draft := createView{Name: r.FormValue("name"), Region: r.FormValue("region"), HA: r.FormValue("ha") != "", Repeat: r.FormValue("repeat") == "1"}
	fail := func(field, msg string) {
		draft.Field, draft.Error = field, msg
		s.renderCreate(w, r, addr, raw, acct, role, draft)
	}
	name := normalizeAppName(draft.Name)
	// The region is resolved inside claimApp, once it knows the claim is not
	// an adoption; the timezone and the address only ever feed that guess.
	// The high availability checkbox (G6) asks for HA with any value; an
	// older form never posts it. With no picker the form names the home in
	// ha_region, which counts only for an HA create: a plain create's
	// region (and its stored source) is what the form posted before G6.
	ha := draft.HA
	region := draft.Region
	if ha && strings.TrimSpace(region) == "" {
		region = r.FormValue("ha_region")
	}
	rq, regionOK := s.pickedRegion(r.Context(), r, region)
	if !regionOK {
		fail("region", regionCopy.Unavailable)
		return
	}
	// The HA choice is the API door's "ha", for the person this session
	// is, before anything is written.
	if ha {
		pool, haRegion, ref := s.haCreateChoice(r.Context(), Principal{Kind: PrincipalUser, Address: addr}, acct, name, region, "")
		if ref != nil {
			fail("ha", sentenceCase(ref.Msg))
			return
		}
		rq.haPool, rq.haRegion = pool, haRegion
	}
	// The analytics checkbox (the on-ramp): "count" is edge or off from an
	// owner's form, absent from a member's (whose checkbox is disabled) and
	// from any older form, which then follows the account. A member's
	// hand-written choice that differs from the account is refused here,
	// before the claim, rather than silently dropped.
	owner := role == RoleOwner
	choice := r.FormValue("count")
	if choice != "" && !validCount(choice) {
		fail("count", journeyCopy["countError"])
		return
	}
	if err := s.checkNewAppAnalytics(r.Context(), acct.Sqid, choice, owner); err != nil {
		if errors.Is(err, errAnalyticsNotOwner) {
			fail("count", newAppAnalyticsNotOwnerFlash)
			return
		}
		log.Printf("console: create %s/%s: read analytics default: %v", acct.Sqid, name, err)
		fail("form", journeyCopy["failed"])
		return
	}
	// Finish the locked count and write before rebuilding the form. Rendering
	// can itself read plan state and must never hold the account lock.
	outcome, msg, held, capErr := s.createFromForm(r, acct, name, addr, owner, rq)
	if capErr != nil {
		draft.Cap = capErr
		s.renderCreate(w, r, addr, raw, acct, role, draft)
		return
	}
	switch outcome {
	case claimInvalid:
		if name == "" {
			fail("name", journeyCopy["empty"])
		} else {
			fail("name", journeyCopy["invalid"])
		}
	case claimReserved:
		fail("name", journeyCopy["reserved"])
	case claimTemporaryReserved:
		fail("name", journeyCopy["temporary"])
	case claimTaken:
		if trashed, err := s.store.HasTrashedAppInContext(r.Context(), acct.ID, name); err == nil && trashed {
			fail("name", fmt.Sprintf(journeyCopy["trashed"], name))
		} else {
			fail("name", fmt.Sprintf(journeyCopy["taken"], name))
		}
	case claimApexHeld:
		guidance := apexHeldSentence(s.apexHost(acct.Sqid, name), held)
		fail("name", fmt.Sprintf(journeyCopy["held"], strings.ReplaceAll(guidance, " — ", ", ")))
	case claimCheckFailed:
		fail("form", journeyCopy["check"])
	case claimStoreFailed:
		fail("form", journeyCopy["store"])
	case claimPolicyClearFailed:
		fail("form", appCreatePolicyClearFlash)
	case claimRegionsPending:
		fail("form", sentenceCase(msgAppRegionsPending))
	case claimPolicyWriterRefused:
		fail("form", msg)
	case claimOK:
		if msg != "" {
			s.setFlash(w, "err", msg)
		}
		target := "/a/" + url.PathEscape(acct.Sqid) + "/apps/" + url.PathEscape(name)
		if draft.Repeat {
			target += "?manual=1"
		}
		http.Redirect(w, r, target, http.StatusSeeOther)
	default:
		fail("form", journeyCopy["failed"])
	}
}

func (s *Server) createFromForm(r *http.Request, acct *Account, name, addr string, owner bool, rq regionReq) (claimOutcome, string, *apexHold, *planCapError) {
	if s.cfg.Releases == nil {
		return claimStoreFailed, "", nil, nil
	}
	defer s.planLock(acct)()
	if err := s.checkCreateApp(r.Context(), acct, name); err != nil {
		var planCap *planCapError
		if errors.As(err, &planCap) {
			return claimCreateFailed, "", nil, planCap
		}
		log.Printf("console: create %s/%s: plan cap: %v", acct.Sqid, name, err)
		return claimCreateFailed, "", nil, nil
	}
	outcome, msg, held := s.claimApp(r.Context(), acct, name, addr, "", owner, rq)
	if outcome != claimOK {
		return outcome, msg, held, nil
	}

	detail := "created app " + name
	if s.appRegionsOn() {
		region, _, _ := s.store.AppRegion(acct.ID, name)
		detail = fmt.Sprintf(regionCopy.AuditCreated, name, regionlabel.ForCode(region, s.regionHome(), s.regionNames()).Text)
	}
	s.audit(acct, name, addr, "create", detail)
	// After the claim, like the CLI door's flags: a failed write leaves the
	// app created and following the account, and says so.
	var flash string
	if err := s.applyNewAppAnalytics(r.Context(), acct, name, addr, r.FormValue("count"), owner); err != nil {
		log.Printf("console: create %s/%s: analytics setting: %v", acct.Sqid, name, err)
		flash = newAppAnalyticsSaveFailedFlash(name)
	}
	// A born-HA app gets its instance manifest in the same request, so
	// it is ready to deploy. A refusal leaves the app created, its row
	// born HA and no manifest yet (the enable door writes it later), and
	// the app page says why; it outranks the analytics notice, since
	// the page shows one flash.
	if rq.haPool != "" {
		if ref := s.enableHAManifest(r.Context(), acct, name, addr); ref != nil {
			log.Printf("console: create %s/%s: enable high availability: %d %s", acct.Sqid, name, ref.Status, ref.Msg)
			flash = sentenceCase(ref.Msg)
		}
	}
	return claimOK, flash, nil, nil
}
