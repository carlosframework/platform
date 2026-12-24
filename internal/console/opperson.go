package console

import (
	"context"
	"log"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// One person (/fleet/people/{address}): their address as the page's
// heading, when they joined and were last seen, how many accounts they are
// in and apps they made, each of those accounts with their role, and their
// latest activity. SQLite only: no bucket read, no remote call, and no
// write of its own (copy record 2026-10-27-operator-people-detail-copy.md).

// personFeedSize is the most activity rows the page shows; the rest are on
// Activity, filtered to the person.
const personFeedSize = 20

// The band's words: OPS-156, and the labels it shares with the dashboard
// and People (OPS-55, OPS-111, OPS-112, and OPS-113's "not yet").
const (
	personStatApps  = "Apps created"
	personJoined    = "Joined"
	personLastSeen  = "Last seen"
	personAccounts  = "Accounts"
	personNeverSeen = "not yet"
)

// opPersonPath is the person page of address: its path, the address
// escaped as one segment. The people lists link every row here.
func opPersonPath(address string) string {
	return "/fleet/people/" + url.PathEscape(address)
}

// opPersonHref is where an audit row's actor links: the person page when
// the actor is an address, "" when it names no person (a service, an app
// credential, the console itself). It is the template func opPersonHref.
func opPersonHref(actor string) string {
	if !ValidAddress(actor) {
		return ""
	}
	return opPersonPath(actor)
}

// opCanonicalAddress is address in the form users rows store a typed
// address (canonicalIdentity), or just trimmed when it cannot be one.
func opCanonicalAddress(address string) string {
	if c, ok := canonicalIdentity(address); ok {
		return c
	}
	return strings.TrimSpace(address)
}

// operatorPersonNamed is the person an operator's URL names: the users row
// with exactly that address when there is one (every link the pages build
// carries a row's stored address, so a row made before addresses were
// lower-cased is reached by its own link even beside a lower-cased twin),
// else the row with the address lower-cased, as canonicalAddress stores a
// typed one. nil when neither exists.
func (s *Server) operatorPersonNamed(ctx context.Context, address string) (*PersonDetail, error) {
	raw := strings.TrimSpace(address)
	if raw == "" {
		return nil, nil
	}
	p, err := s.store.OperatorPerson(ctx, raw)
	if err != nil || p != nil {
		return p, err
	}
	if canon := opCanonicalAddress(raw); canon != raw {
		return s.store.OperatorPerson(ctx, canon)
	}
	return nil, nil
}

// opAgo is a past instant as the ago template func writes it.
func opAgo(t time.Time) string { return humanAge(time.Since(t)) + " ago" }

// personView is the page's data (page.Person).
type personView struct {
	Person      *PersonDetail
	Stats       []opStat
	Feed        []activityRow
	ActivityRef string
}

// personStats is the band: joined, last seen, accounts, apps created.
func personStats(p *PersonDetail) []opStat {
	seen := opStat{Label: personLastSeen, Value: personNeverSeen}
	if !p.LastSeen.IsZero() {
		seen.Value, seen.Note = opAgo(p.LastSeen), p.LastSeen.Format("2006-01-02 15:04 UTC")
	}
	return []opStat{
		{Label: personJoined, Value: opAgo(p.Joined), Note: p.Joined.Format("2006-01-02 15:04 UTC")},
		seen,
		{Label: personAccounts, Value: opNumber(len(p.Accounts))},
		{Label: personStatApps, Value: opNumber(p.Apps)},
	}
}

// handlePerson serves one person, for signed-in operators only, behind
// operatorOnly's 404-to-everyone gate, which runs before anything is read.
// An address with no users row is the same plain 404, and the page writes
// nothing. A failed read is a 500, since a missing part would say the
// person has no accounts or did nothing.
func (s *Server) handlePerson(w http.ResponseWriter, r *http.Request) {
	addr, raw, ok := s.operatorOnly(w, r)
	if !ok {
		return
	}
	person, err := s.operatorPersonNamed(r.Context(), r.PathValue("address"))
	if err != nil {
		log.Printf("console: person %q: %v", r.PathValue("address"), err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	if person == nil {
		http.NotFound(w, r)
		return
	}
	feed, err := s.store.ActivityFeed(ActivityFilter{Actor: person.Address}, 0, personFeedSize)
	if err != nil {
		log.Printf("console: person %s activity: %v", person.Address, err)
		http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
		return
	}
	p := s.opPage(addr, raw, "people")
	p.Title = person.Address
	p.Op.Up = "/fleet/people"
	p.Person = &personView{
		Person:      person,
		Stats:       personStats(person),
		Feed:        mergeShipPromote(feed),
		ActivityRef: feedQuery{Who: person.Address}.href(),
	}
	s.render(w, http.StatusOK, "ops_person", p)
}
