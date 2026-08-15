package console

// The account-level Fleet tab: GET /a/{sqid}/fleet, the page that answers
// "where does this account's work actually run?".
//
// It is a DIFFERENT page from the two that already carry the word fleet:
// handleFleet (/fleet) is the operator's global platform status page, and
// handleFleetPage (/a/{sqid}/fleets/{fleet}) is one of this account's own
// fleets in detail. This one sits between them — member-readable, account
// scoped, and the only place the shared platform fleet and the account's own
// boxes are shown as two halves of one question.
//
// Two rules shape everything below:
//
// D2 — the shared fleet is a PRESENTATION, not a registry object. There is
// no "shared fleet" row anywhere; the card is assembled from
// status/fleet.json, the same PUBLIC aggregate the status page renders. The
// raw status/boxes/* snapshots are deliberately NOT read here: they carry
// per-box operational detail (release ids, load, memory) that the operator
// page is gated to show and a tenant's page is not.
//
// Soft-fail everywhere — the overview.go/loadFleetPage posture. This page
// makes three independent reads (the aggregate, the account's routes, its
// fleets); any one of them having a bad moment costs that section and a
// flash, never the page.

import (
	"context"
	"crypto/subtle"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// sharedFleetCard is the platform's own fleet as this account sees it:
// how many boxes are reporting, where they are, and whether any of THIS
// account's apps are running on them.
//
// Boxes/Regions come from the public aggregate and are the same for every
// viewer; Active/PlatformApps are this account's own placement split and are
// not. Nothing here is per-box: a tenant learns that the shared fleet exists
// and roughly where it is, never which machine is which.
type sharedFleetCard struct {
	Title        string
	Active       bool     // at least one of this account's apps runs here
	Regions      []string // distinct, sorted; a box with no region is simply absent
	Boxes        int
	PlatformApps int // this account's distinct apps NOT placed on a fleet
	// PlacementKnown is false when the read that decides Active/PlatformApps
	// failed. Both fields then hold their zero values, which read as the
	// POSITIVE claim "none of your apps run on the shared fleet" — a claim
	// this account's routes were never actually consulted for. The card
	// renders neither verdict when this is false: "we could not check" and
	// "we checked, and no" are different sentences, and only one of them is
	// true after a registry outage.
	PlacementKnown bool
}

// accountFleetCard is one of the account's own fleets as the index row it
// links through to the detail page with. Counts come from loadFleetPage —
// the same function the detail page itself uses — so a row and the page it
// clicks through to can never disagree about how many boxes a fleet has.
type accountFleetCard struct {
	Name      string
	Boxes     int
	Reachable int
	Apps      int
}

// assembleAccountFleet builds the tab's two halves: the shared platform
// fleet from status/fleet.json, and the account's own fleets from the
// registry. warn carries the FIRST read that failed, for a flash banner —
// every failure degrades its own section to empty and nothing else.
//
// fleetsKnown is the fleets index's twin of sharedFleetCard.PlacementKnown,
// and exists for the identical reason: a nil slice is the SAME value for
// "this account has no fleets" and "the read that would have listed them
// failed", and the first of those is a positive claim ("No fleets of your
// own yet") that a failed registry read has not earned. False means the
// section renders "unknown", never "none".
func (s *Server) assembleAccountFleet(ctx context.Context, acct *Account) (card *sharedFleetCard, fleets []accountFleetCard, fleetsKnown bool, warn string) {
	card = &sharedFleetCard{Title: "Shared fleet"}

	// A console with no deployment bucket configured has no aggregate to
	// read at all — that is the empty card, not an error.
	if s.cfg.Releases != nil {
		f, err := FleetView(ctx, s.cfg.Releases)
		switch {
		case err != nil:
			// A read that FAILED is not the same claim as "no box is
			// reporting" — the card stays empty either way, but only this
			// branch admits the difference, rather than telling a tenant the
			// platform has no boxes because S3 was slow. (FleetView already
			// folds a not-yet-published object into (nil, nil), so reaching
			// here means a real failure.)
			log.Printf("console: account fleet %s: fleet view: %v", acct.Sqid, err)
			warn = "Could not read the shared fleet's status."
		case f != nil:
			card.Boxes = len(f.Boxes)
			seen := map[string]bool{}
			for _, b := range f.Boxes {
				if b.Region != "" && !seen[b.Region] {
					seen[b.Region] = true
					card.Regions = append(card.Regions, b.Region)
				}
			}
			sort.Strings(card.Regions)
		}
	}

	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		log.Printf("console: account fleet %s: open registry: %v", acct.Sqid, err)
		if warn == "" {
			warn = "Could not reach the fleet registry."
		}
		return card, nil, false, warn
	}

	// The placement split. A route whose Region parses as a fleet placement
	// runs on that fleet; everything else — "" and any future residency code
	// FleetPlacement declines — runs on the shared fleet, which is exactly
	// the fallback the platform itself applies. Counted by distinct APP, not
	// by route, because "3 of your apps run here" is the sentence a tenant
	// can act on; a host count is noise on this page.
	//
	// rt.Account is compared strictly, the same test loadFleetPage and
	// overview.go make: an unstamped row is not this account's to claim on a
	// page that goes on to say "of YOUR apps".
	routes, err := reg.List()
	if err != nil {
		log.Printf("console: account fleet %s: list routes: %v", acct.Sqid, err)
		if warn == "" {
			warn = "Could not read where your apps are running."
		}
	} else {
		platformApps := map[string]bool{}
		for _, rt := range routes {
			if rt.Account != acct.Sqid {
				continue
			}
			if _, placed := registry.FleetPlacement(rt.Region); !placed {
				platformApps[rt.App] = true
			}
		}
		card.PlatformApps = len(platformApps)
		card.Active = card.PlatformApps > 0
		card.PlacementKnown = true
	}

	rows, err := reg.ListFleets()
	if err != nil {
		log.Printf("console: account fleet %s: list fleets: %v", acct.Sqid, err)
		if warn == "" {
			warn = "Could not list your fleets."
		}
		return card, nil, false, warn
	}
	for i := range rows {
		// Fleet names are one flat, cross-account namespace (fleets.go's
		// package doc comment), so this filter is the ONLY thing standing
		// between this index and another account's fleet names. &fleets[i]
		// rather than a ranged copy's address: loadFleetPage takes a pointer,
		// and one that outlived a loop variable would be a bug waiting for
		// the day this function keeps it.
		f := &rows[i]
		if f.Account != acct.Sqid {
			continue
		}
		boxes, apps, fleetWarn := s.loadFleetPage(ctx, reg, acct, f)
		if fleetWarn != "" && warn == "" {
			// loadFleetPage's own wording says "this fleet", which has no
			// referent on an index of several; say what it costs HERE.
			warn = "Some fleet details could not be read — the counts below may be incomplete."
		}
		c := accountFleetCard{Name: f.Name, Boxes: len(boxes), Apps: len(apps)}
		for _, b := range boxes {
			if b.Reachable {
				c.Reachable++
			}
		}
		fleets = append(fleets, c)
	}
	return card, fleets, true, warn
}

// handleAccountFleetTab serves GET /a/{sqid}/fleet. Membership in the
// account is the whole gate: the page is a read, so a member sees exactly
// what an owner does (there is no mutation on it to withhold).
func (s *Server) handleAccountFleetTab(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, role, ok := s.account(w, r)
	if !ok {
		return
	}
	p := s.accountPage(w, r, addr, raw, acct, role)
	p.Title = "Fleet"
	p.ActiveNav = "fleet"
	shared, own, ownKnown, warn := s.assembleAccountFleet(r.Context(), acct)
	p.SharedFleet = shared
	p.AccountFleets = own
	p.FleetsKnown = ownKnown
	if warn != "" && p.FlashErr == "" {
		p.FlashErr = warn
	}
	s.render(w, http.StatusOK, "account_fleet", p)
}

// handleFleetBYO serves GET /a/{sqid}/fleet/byo: the "how to add and harden
// a box" page the Fleet tab's button links to. It is static, per-deployment
// content — the account only personalizes the eyebrow and header, same as
// every other account page — so the handler is handleAccountFleetTab minus
// the shared-fleet/own-fleets assembly: gate, page scaffold, render.
func (s *Server) handleFleetBYO(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, role, ok := s.account(w, r)
	if !ok {
		return
	}
	p := s.accountPage(w, r, addr, raw, acct, role)
	p.Title = "Bring your own fleet"
	p.ActiveNav = "fleet"
	s.render(w, http.StatusOK, "fleet_byo", p)
}

// ---- Rent boxes (Task 12: 2026-08-13-private-instances-design.md §5) -------
//
// The console door onto provisionBoxes (boxes.go) — the SAME walk
// handleAPIBoxCreate drives, not a copy: one implementation, two doors. This
// file only assembles what the page needs to show and translates the walk's
// (status, message) into either a redirect-with-flash (ordinary success) or
// an inline re-render (an ordinary refusal — quota, unknown catalog row,
// name conflict — none of which are the member's fault to chase through a
// flash banner on a page that has forgotten what they typed).

// rentRow is one catalog row as the rent page presents it to a member
// choosing a box: the four facts a purchase decision needs, never the AMI or
// root_gb (a provisioning detail, not something to pick between).
type rentRow struct {
	Provider     string
	Region       string
	InstanceType string
	HourlyUSD    float64
}

// assembleFleetRent reads the priced catalog and this account's quota
// headroom — the two facts both the GET page and a refused POST re-render
// need. Soft-fail like the rest of this file: a catalog or quota read that
// cannot complete costs its own section, never the page. A missing catalog
// (release.ReadCatalog's own (nil, nil) contract) is empty rows, not a warn
// — "no catalog configured yet" is not a fault.
func (s *Server) assembleFleetRent(ctx context.Context, acct *Account) (rows []rentRow, quota, active int, warn string) {
	quota = s.store.BoxQuota(acct.Sqid)
	active, err := s.store.ActiveBoxCount(acct.Sqid)
	if err != nil {
		log.Printf("console: fleet rent %s: active count: %v", acct.Sqid, err)
		warn = "Could not check your box quota."
	}
	if s.cfg.Releases == nil || len(s.cfg.ReleasePub) == 0 {
		return nil, quota, active, warn
	}
	cat, err := release.ReadCatalog(ctx, s.cfg.Releases, s.cfg.ReleasePub)
	if err != nil {
		log.Printf("console: fleet rent %s: read catalog: %v", acct.Sqid, err)
		if warn == "" {
			warn = "Could not read the instance catalog."
		}
		return nil, quota, active, warn
	}
	if cat == nil {
		return nil, quota, active, warn
	}
	rows = make([]rentRow, 0, len(cat.Rows))
	for _, row := range cat.Rows {
		rows = append(rows, rentRow{
			Provider: row.Provider, Region: row.Region,
			InstanceType: row.InstanceType, HourlyUSD: row.HourlyUSD,
		})
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Region != rows[j].Region {
			return rows[i].Region < rows[j].Region
		}
		return rows[i].InstanceType < rows[j].InstanceType
	})
	return rows, quota, active, warn
}

// fillRentPage fills the chrome + the assembled catalog/quota section — the
// GET render and the POST's own-page refusal re-render share every field
// down to this, so a refusal never shows a stale or half-built page.
func (s *Server) fillRentPage(w http.ResponseWriter, r *http.Request, addr, raw string, acct *Account, role string) page {
	p := s.accountPage(w, r, addr, raw, acct, role)
	p.Title = "Rent boxes"
	p.ActiveNav = "fleet"
	rows, quota, active, warn := s.assembleFleetRent(r.Context(), acct)
	p.RentRows = rows
	p.RentQuota = quota
	p.RentActive = active
	p.RentRemaining = quota - active
	if p.RentRemaining < 0 {
		p.RentRemaining = 0
	}
	if warn != "" && p.FlashErr == "" {
		p.FlashErr = warn
	}
	return p
}

// handleFleetRentForm serves GET /a/{sqid}/fleet/rent: the priced catalog to
// choose from and this account's quota headroom. Gate is handleFleetBYO's —
// a read, so a member sees exactly what an owner does.
func (s *Server) handleFleetRentForm(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, role, ok := s.account(w, r)
	if !ok {
		return
	}
	p := s.fillRentPage(w, r, addr, raw, acct, role)
	s.render(w, http.StatusOK, "fleet_rent", p)
}

// handleFleetRentSubmit answers the rent form's POST: drive provisionBoxes,
// the SAME walk both doors call (boxes.go's package doc comment). Gate
// matches every other account-scoped write in this package — membership,
// then CSRF — with no owner check on top: renting is a member action, the
// same posture `carlos boxes create` takes for any bearer on the account
// (apiAccount has no role gate either).
//
// provisionBoxes' translation contract (boxes.go): (out, 0, "") landed —
// flash + redirect to the fleet this fleet's new boxes belong to, the same
// "go look at the thing you just changed" fleets.go's own mutation POSTs
// use (fleetPageURL). A non-zero status with an EMPTY message is the
// cross-account fleet-name refusal, answered as a byte-identical 404 exactly
// as handleAPIBoxCreate answers it — never a message that would confirm a
// managed fleet by that name exists in another account. Any OTHER non-zero
// status (quota, unknown catalog row, name conflict, a cloud call that
// failed) is an ORDINARY refusal: re-render this same page, catalog and
// quota headroom and all, with the walk's own message inline — never a bare
// redirect-to-flash that leaves the member re-typing what they just chose,
// and never a 500 for a refusal the walk itself already classified.
func (s *Server) handleFleetRentSubmit(w http.ResponseWriter, r *http.Request) {
	addr, raw, acct, role, ok := s.account(w, r)
	if !ok {
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.FormValue("csrf")), []byte(raw)) != 1 {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	fleet := strings.TrimSpace(r.FormValue("fleet"))
	region := strings.TrimSpace(r.FormValue("region"))
	instanceType := strings.TrimSpace(r.FormValue("instance_type"))
	count, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("count")))

	out, status, msg := s.provisionBoxes(r.Context(), acct, addr, fleet, region, instanceType, count)
	switch {
	case status == http.StatusNotFound && msg == "":
		http.NotFound(w, r)
		return
	case status != 0:
		p := s.fillRentPage(w, r, addr, raw, acct, role)
		p.RentFleet, p.RentRegion, p.RentInstanceType = fleet, region, instanceType
		if count > 0 {
			p.RentCount = strconv.Itoa(count)
		}
		p.FlashErr = msg
		s.render(w, status, "fleet_rent", p)
		return
	}
	// provisionBoxes already audits one line per box provisioned (boxes.go) —
	// this door adds no second entry, only the flash the browser needs.
	n := len(out.Provisioned)
	noun := "box"
	if n != 1 {
		noun = "boxes"
	}
	s.setFlash(w, "ok", fmt.Sprintf("Provisioned %d %s on %s.", n, noun, fleet))
	http.Redirect(w, r, fleetPageURL(acct.Sqid, fleet), http.StatusSeeOther)
}
