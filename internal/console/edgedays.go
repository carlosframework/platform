package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/usage"
)

// The console's one reader of usage edge days, for every page that counts
// an app's edge traffic: the rate-limit GET, the Protection tab and the
// operator's protection page. A root box writes its day at
// usage/edge/<box>/days/<date>.json; a fleet box writes the same object
// through a store rebased under its fleet's prefix (CARLOS_STATUS_PREFIX,
// internal/host/usage_loop.go), so at
// fleets/<fleet>/usage/edge/<box>/days/<date>.json.
//
// The two are not trusted alike. A root box is the platform's own, and its
// rows count for the account they name. A fleet box can write any bytes
// anywhere under fleets/<fleet>/ (the store door, internal/edge/storedoor.go),
// so its rows and tallies vouch only for the fleet's owner: rowCounts and
// tallyCounts are the rule every consumer applies, never a check of its own.

// edgeDaySource is one box's day as read, with where it came from: Fleet is
// "" for a root box, and FleetAccount the registry's owner of the fleet whose
// prefix held it, as the registry holds it ("" when it names none). Day.Box
// and Day.Date are the key's, never the body's.
type edgeDaySource struct {
	Day          usage.EdgeDay
	Fleet        string
	FleetAccount string
}

// readEdgeDays reads every box's edge day for each of dates through st: the
// root boxes, then the boxes of each fleet the registry knows. A missing day
// is a box that served nothing that day.
//
// acct names whose view this is. An account's view (acct != "") reads only
// the fleets acct owns; every other fleet is dropped before any store call,
// so a fleet's bytes cannot fail, slow or be seen by another account's page.
// Any read or parse error, on a root box or one of acct's own fleets, fails
// the call: a short total must never look complete. The operator's view
// (acct == "") reads every fleet, and a fleet it cannot read does not fail
// the call: that fleet's days are left out and its name returned, so the
// page can say which fleets it could not read. A root box's error fails it
// as it does an account's.
func (s *Server) readEdgeDays(ctx context.Context, st release.Store, dates []string, acct string) ([]edgeDaySource, []string, error) {
	fleets, err := s.edgeDayFleets(acct)
	if err != nil {
		return nil, nil, err
	}
	root, err := readEdgeDayBoxes(ctx, st, "", dates)
	if err != nil {
		return nil, nil, err
	}
	var out []edgeDaySource
	for _, d := range root {
		out = append(out, edgeDaySource{Day: d})
	}
	var unread []string
	for _, f := range fleets {
		days, err := readEdgeDayBoxes(ctx, st, "fleets/"+f.name+"/", dates)
		if err != nil {
			// A read cut off by the deadline is a failed read, never a
			// fleet that could not be read.
			if acct != "" || ctx.Err() != nil {
				return nil, nil, fmt.Errorf("fleet %s: %w", f.name, err)
			}
			s.logUnreadFleet(f.name, err)
			unread = append(unread, f.name)
			continue
		}
		for _, d := range days {
			out = append(out, edgeDaySource{Day: d, Fleet: f.name, FleetAccount: f.account})
		}
	}
	return out, unread, nil
}

// edgeDayLogEvery is how often one fleet's unreadable day is logged: the
// operator's page reads every fleet on every view, so a fleet that stays
// unreadable would otherwise log on each one.
const edgeDayLogEvery = time.Hour

// edgeDayLogState is the log's memory, kept on the Server: when each fleet's
// unreadable day was last logged.
type edgeDayLogState struct {
	edgeLogMu    sync.Mutex
	edgeLoggedAt map[string]time.Time
}

// logUnreadFleet logs that fleet was left out of an operator read, at most
// once per fleet per edgeDayLogEvery. The page names the fleet on every read
// whether or not this logs.
func (s *Server) logUnreadFleet(fleet string, err error) {
	now := s.now()
	s.edgeLogMu.Lock()
	if s.edgeLoggedAt == nil {
		s.edgeLoggedAt = map[string]time.Time{}
	}
	last, logged := s.edgeLoggedAt[fleet]
	due := !logged || now.Sub(last) >= edgeDayLogEvery
	if due {
		s.edgeLoggedAt[fleet] = now
	}
	s.edgeLogMu.Unlock()
	if due {
		log.Printf("console: edge days: fleet %s left out: %v", fleet, err)
	}
}

// edgeDayFleet is a fleet readEdgeDays reads: its name and its owner.
type edgeDayFleet struct{ name, account string }

// edgeDayFleets is the registry's fleets in name order, only acct's when
// acct is set. The owner is compared as the registry holds it: a fleet with
// no owner is nobody's, so no account's read lists it, the ops account's
// included. A console with no registry has no fleets. A registry that
// cannot be read fails the read: the fleets it holds are unknown, and
// leaving them out would be a short total.
func (s *Server) edgeDayFleets(acct string) ([]edgeDayFleet, error) {
	if s.cfg.Registry == "" {
		return nil, nil
	}
	reg, err := s.openPassRegistry()
	if err != nil {
		return nil, fmt.Errorf("console: edge days: %w", err)
	}
	fleets, err := reg.ListFleets()
	if err != nil {
		return nil, fmt.Errorf("console: edge days: list fleets: %w", err)
	}
	var out []edgeDayFleet
	for _, f := range fleets {
		if acct != "" && f.Account != acct {
			continue
		}
		out = append(out, edgeDayFleet{name: f.Name, account: f.Account})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out, nil
}

// readEdgeDayBoxes reads each box's day for each of dates under base ("" or
// a fleet's prefix), boxes in name order. A missing day is skipped; any
// other error, a day that does not decode included, is returned.
func readEdgeDayBoxes(ctx context.Context, st release.Store, base string, dates []string) ([]usage.EdgeDay, error) {
	dirs, err := st.ListDirs(ctx, base+usage.EdgeBoxesPrefix)
	if err != nil {
		return nil, err
	}
	sort.Strings(dirs)
	var out []usage.EdgeDay
	for _, dir := range dirs {
		box := strings.TrimSuffix(strings.TrimPrefix(dir, base+usage.EdgeBoxesPrefix), "/")
		if box == "" {
			continue
		}
		for _, date := range dates {
			key := base + usage.EdgeDayKey(box, date)
			raw, _, err := st.Get(ctx, key)
			if errors.Is(err, os.ErrNotExist) {
				continue // the box served nothing that day
			}
			if err != nil {
				return nil, err
			}
			var d usage.EdgeDay
			if err := json.Unmarshal(raw, &d); err != nil {
				return nil, fmt.Errorf("parse %s: %w", key, err)
			}
			d.Box, d.Date = box, date
			out = append(out, d)
		}
	}
	return out, nil
}

// rowCounts reports whether row is acct's app's traffic as src may vouch
// for it: the row names acct (an empty account is the ops account, as on a
// route) and app, and, read from a fleet's prefix, the registry names acct
// as that fleet's owner.
func rowCounts(src edgeDaySource, row usage.EdgeRow, acct, app string) bool {
	return row.App == app && edgeOwnerCounts(src, row.Account, acct)
}

// tallyCounts is rowCounts' rule for a guard tally.
func tallyCounts(src edgeDaySource, t usage.GuardTally, acct, app string) bool {
	return t.App == app && edgeOwnerCounts(src, t.Account, acct)
}

// edgeOwnerCounts is the account half of rowCounts: claimed (an empty one
// being the ops account, release.RouteAccount's rule for a route with none)
// is acct, and a fleet source vouches for no account but its registry
// owner. The owner is never defaulted: a fleet the registry names no owner
// for vouches for nobody.
func edgeOwnerCounts(src edgeDaySource, claimed, acct string) bool {
	if claimed == "" {
		claimed = release.OpsAccount
	}
	if claimed != acct {
		return false
	}
	return src.Fleet == "" || (src.FleetAccount != "" && claimed == src.FleetAccount)
}
