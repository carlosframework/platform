// Package regionlabel names where an app or an instance runs, as a place
// and a code: "London (UK)" (region labels spec
// docs/superpowers/specs/2026-10-25-region-labels-design.md §3; Paul's
// rulings of 2026-10-25, and of 2026-10-26 for the upper-case code). It
// is pure: it reads nothing. The console builds a Names from one edges
// read and keeps it (internal/console/regionnames.go).
package regionlabel

import (
	"sort"
	"strings"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/geo"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// The label words (copy rows RC-1, RC-1b, RC-2, RC-4b).
const (
	fleetWord      = "fleet "
	poolWord       = "pool "
	homeText       = "the home region"
	everywhereText = "every region"
	placeSep       = " · "
)

// Names is what the edges files say about places: each display code's AWS
// region (a majority of the boxes publishing it), and each box label's
// placement code in the record vocabulary, where present-and-"" is the home
// (labels 4). The zero Names knows nothing, so every label is its code.
// A Names is never changed once built, so one may be shared freely.
type Names struct {
	aws map[string]string // display code -> AWS region
	box map[string]string // box label -> placement code ("" the home)
}

// NamesFrom folds every edges file, fresh or stale. A placement of "" or
// the home's name is the home; a fleet ("fleet/<name>") or a malformed
// code is skipped. Each file votes its AWS region for its display code;
// the majority wins and a tie goes to the lexically smaller region.
func NamesFrom(snap edgesfile.Snapshot, home string) Names {
	n := Names{aws: map[string]string{}, box: map[string]string{}}
	votes := map[string]map[string]int{}
	for _, f := range snap.Files {
		code := f.Placement
		if home != "" && code == home {
			code = ""
		}
		if code != "" && !provision.ValidRegion(code) {
			continue
		}
		if f.Box != "" {
			n.box[f.Box] = code
		}
		display := code
		if display == "" {
			display = home
		}
		if display == "" || f.Region == "" {
			continue
		}
		if votes[display] == nil {
			votes[display] = map[string]int{}
		}
		votes[display][f.Region]++
	}
	for display, regions := range votes {
		best, most := "", 0
		for r, c := range regions {
			if c > most || (c == most && r < best) {
				best, most = r, c
			}
		}
		n.aws[display] = best
	}
	return n
}

// Codes is every display code an edges file names with an AWS region,
// sorted: the places the map can label.
func (n Names) Codes() []string {
	out := make([]string, 0, len(n.aws))
	for c := range n.aws {
		out = append(out, c)
	}
	sort.Strings(out)
	return out
}

// BoxPlacement is a box's placement code in the record vocabulary. known
// is false for a box no edges file names; ("", true) is the home.
func (n Names) BoxPlacement(label string) (code string, known bool) {
	code, known = n.box[label]
	return code, known
}

// Label is one place as the surfaces show it. Text is what they print.
type Label struct {
	Code       string // the display code: the home's name for "", the fleet/<name> value for a fleet
	Place      string // the full C23 place, "" when unknown
	Fleet      string // the customer fleet's name
	Pool       string // the record's or row's pool
	Everywhere bool   // served by every platform box (the everywhere class)
	// Link is the linked deployment's ID for a row served from one
	// ("link/<id>"): no region of the platform's, so Text is "" and the
	// console names the deployment itself (linked deployments spec §5.4).
	Link string
	Text string
}

// City is a C23 place after its last " · ": "UK · London" is "London",
// "Bahrain" is "Bahrain".
func City(place string) string {
	if i := strings.LastIndex(place, placeSep); i >= 0 {
		return place[i+len(placeSep):]
	}
	return place
}

// ForCode labels a bare code: an app's stored region, a box's placement, a
// move's endpoint. "" is the home.
func ForCode(code, home string, n Names) Label {
	if name, ok := registry.FleetPlacement(code); ok {
		return Label{Code: code, Fleet: name, Text: fleetWord + name}
	}
	display := code
	if display == "" {
		display = home
	}
	if display == "" {
		return Label{Text: homeText}
	}
	l := Label{Code: display, Text: display}
	// The code in brackets is upper case, "London (UK)" (Paul, 2026-10-26).
	// Code keeps the stored lower-case value: flags and JSON code fields use it.
	if r, ok := geo.LookupAWSRegion(n.aws[display]); ok {
		l.Place = r.Place
		l.Text = City(r.Place) + " (" + strings.ToUpper(display) + ")"
	}
	return l
}

// ForRecord labels an instance record: fleet first, then a pool of the
// everywhere class, then the everywhere class, then its region.
func ForRecord(rec provision.Record, home string, n Names) Label {
	if _, ok := registry.FleetPlacement(rec.Region); ok {
		return ForCode(rec.Region, home, n)
	}
	if provision.ServedEverywhere(rec) {
		return everywhere(rec.Region, rec.Pool, home, n)
	}
	l := ForCode(rec.Region, home, n)
	l.Pool = rec.Pool
	return l
}

// ForRoute labels a registry row that has no record in hand, by the same
// table, with the row's half of the class rule. A row placed on a linked
// deployment is labelled as linked (Link), never as a region code.
func ForRoute(rt registry.Route, home string, n Names) Label {
	if id, ok := registry.LinkPlacement(rt.Region); ok {
		return Label{Code: rt.Region, Link: id}
	}
	if _, ok := registry.FleetPlacement(rt.Region); ok {
		return ForCode(rt.Region, home, n)
	}
	if provision.RouteServedEverywhere(rt) {
		return everywhere(rt.Region, rt.Pool, home, n)
	}
	l := ForCode(rt.Region, home, n)
	l.Pool = rt.Pool
	return l
}

// everywhere is the everywhere class's label: "pool <name>" for a named
// pool, else "every region". Code and Place still say where the record
// lives.
func everywhere(code, pool, home string, n Names) Label {
	l := ForCode(code, home, n)
	l.Everywhere, l.Pool = true, pool
	if pool != "" {
		l.Text = poolWord + pool
	} else {
		l.Text = everywhereText
	}
	return l
}
