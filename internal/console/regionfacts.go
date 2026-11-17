package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"

	"github.com/carlosframework/platform/internal/regionlabel"
	"github.com/carlosframework/platform/internal/registry"
)

// regionLabelCopy is every console string the region labels add (copy rows
// RC-14, RC-15, RC-18 (a, c, d, e), RC-19, RC-20, RL-S1; the labels themselves, RC-1 to
// RC-4b, live in internal/regionlabel). Change none without a copy review.
type regionLabelCopyStrings struct {
	StoredIs      string // RC-18a: label
	OnFleet       string // RC-18d: fleet name (the Running tab's existing sentence)
	PooledStart   string // RC-18c: label
	PooledCant    string // RC-18e: label
	SourceChosen  string // RC-19
	SourceTZ      string // RC-19
	SourceIP      string // RC-19
	SourceDefault string // RC-19
	ElsewhereOne  string // RC-15: label, count
	ElsewhereMany string // RC-15: label, count
	CountIn       string // RC-20: count, label
	CountJoin     string // RC-20's joiner
	ChangeFleet   string // RC-14
	SeeRunning    string // RL-S1
}

var regionLabelCopy = regionLabelCopyStrings{
	StoredIs:      "This app's region is %s.",
	OnFleet:       "This app runs on your fleet %s.",
	PooledStart:   "New pooled instances start in %s.",
	PooledCant:    "New pooled instances can't start in %s right now. Pass a region to place one elsewhere.",
	SourceChosen:  "Chosen when the app was created.",
	SourceTZ:      "From your timezone when the app was created.",
	SourceIP:      "From your network location when the app was created.",
	SourceDefault: "The platform default.",
	ElsewhereOne:  "also in %s: %d instance",
	ElsewhereMany: "also in %s: %d instances",
	CountIn:       "%d in %s",
	CountJoin:     ", ",
	ChangeFleet:   "Change fleet",
	SeeRunning:    "See Running to find where new instances start.",
}

func (c regionLabelCopyStrings) all() []string {
	return []string{c.StoredIs, c.OnFleet, c.PooledStart, c.PooledCant, c.SourceChosen, c.SourceTZ, c.SourceIP,
		c.SourceDefault, c.ElsewhereOne, c.ElsewhereMany, c.CountIn, c.CountJoin, c.ChangeFleet, c.SeeRunning}
}

func (p page) RegionLabelCopy() regionLabelCopyStrings { return regionLabelCopy }

// appRegionFacts is an app's stored region or fleet as the pages, /list and
// the account app list show it (spec §3.4, labels 2 and R3-3): SQLite and
// the registry rows a request already listed. Never appDefault, never a
// store request.
type appRegionFacts struct {
	Known  bool
	Fleet  string            // the fleet's name; Label is then the fleet's ("fleet <name>")
	Label  regionlabel.Label // the stored region's label, or the fleet's
	Source string
}

func (f appRegionFacts) Text() string {
	if !f.Known {
		return ""
	}
	return f.Label.Text
}

func (f appRegionFacts) Code() string {
	if !f.Known {
		return ""
	}
	return f.Label.Code
}

func (f appRegionFacts) Sentence() string {
	switch {
	case !f.Known:
		return ""
	case f.Fleet != "":
		return fmt.Sprintf(regionLabelCopy.OnFleet, f.Fleet)
	}
	return fmt.Sprintf(regionLabelCopy.StoredIs, f.Label.Text)
}

func (f appRegionFacts) SourceSentence() string {
	if !f.Known || f.Fleet != "" {
		return ""
	}
	switch f.Source {
	case "chosen":
		return regionLabelCopy.SourceChosen
	case "timezone":
		return regionLabelCopy.SourceTZ
	case "ip":
		return regionLabelCopy.SourceIP
	case "default":
		return regionLabelCopy.SourceDefault
	case "changed":
		return appRegionSetCopy.SourceChanged
	}
	return ""
}

// errRoutesUnread is a route fold's answer when the caller's registry
// listing failed: the placement is unknown.
var errRoutesUnread = errors.New("the registry's routes could not be read")

// legacyFleetFromRoutes is the placement an app placed by an older build
// carries only in its rows: the first fleet placement among sqid/app's rows
// that can carry one. A forward row is skipped (fleet public routes,
// controller ruling 1): the hub mints it from a record already placed, and
// retires it only on its next pass after the record leaves the fleet, so it
// is never a legacy placement, and reading it after an unplace would hand
// the app its old fleet back. appPlacement, the startup backfill and
// fleetPlacedApps read this; the display readers keep fleetFromRoutes.
func legacyFleetFromRoutes(routes []registry.Route, sqid, app string) string {
	return firstFleetPlacement(routes, sqid, app, true)
}

// fleetFromRoutes is the display readers' fold over rows already listed
// (the app view, the temporary-apps list, region facts): the first fleet
// placement among sqid/app's rows, a forward row's included. appPlacement's
// own fallback is legacyFleetFromRoutes, which skips forward rows.
func fleetFromRoutes(routes []registry.Route, sqid, app string) string {
	return firstFleetPlacement(routes, sqid, app, false)
}

// firstFleetPlacement is the one loop behind both folds: the first fleet
// placement among sqid/app's rows, compared on the raw account column
// exactly as appPlacement always has (fleets.go), forward rows skipped when
// skipForward is set.
func firstFleetPlacement(routes []registry.Route, sqid, app string, skipForward bool) string {
	for _, rt := range routes {
		if (skipForward && rt.IsForward()) || rt.Account != sqid || rt.App != app {
			continue
		}
		if _, ok := registry.FleetPlacement(rt.Region); ok {
			return rt.Region
		}
	}
	return ""
}

// registryRoutes lists the console box's registry once for a request that
// folds many apps (/list, the platform fleet page). ok is false when it
// cannot be read, or when this console serves no registry (opening "" would
// make a throwaway database and answer "no routes").
func (s *Server) registryRoutes() ([]registry.Route, bool) {
	if s.listRoutes != nil {
		routes, err := s.listRoutes()
		if err != nil {
			log.Printf("console: region labels: registry: %v", err)
		}
		return routes, err == nil
	}
	if s.cfg.Registry == "" {
		return nil, false
	}
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		log.Printf("console: region labels: open registry: %v", err)
		return nil, false
	}
	routes, err := reg.List()
	if err != nil {
		log.Printf("console: region labels: list registry: %v", err)
		return nil, false
	}
	return routes, true
}

// regionFactsFor is appPlacement's answer and the stored region, from the
// store's columns and a route fleet the caller already folded from rows it
// listed (routeFleet, with routesOK false when that listing failed). An
// unread fact is unknown: never the home by default.
func (s *Server) regionFactsFor(ctx context.Context, acct *Account, app, routeFleet string, routesOK bool) appRegionFacts {
	stored, haPool, err := s.store.appPlacementRow(ctx, acct.ID, app)
	if err != nil {
		log.Printf("console: region labels %s/%s: placement: %v", acct.Sqid, app, err)
		return appRegionFacts{}
	}
	placed, err := effectivePlacement(stored, haPool, func() (string, error) {
		if !routesOK {
			return "", errRoutesUnread
		}
		return routeFleet, nil
	})
	if err != nil {
		return appRegionFacts{}
	}
	if name, ok := registry.FleetPlacement(placed); ok {
		return appRegionFacts{Known: true, Fleet: name, Label: regionlabel.ForCode(placed, s.regionHome(), s.regionNames())}
	}
	region, source, err := s.appRegion(ctx, acct.ID, app)
	if err != nil {
		log.Printf("console: region labels %s/%s: region: %v", acct.Sqid, app, err)
		return appRegionFacts{}
	}
	return appRegionFacts{Known: true, Label: regionlabel.ForCode(region, s.regionHome(), s.regionNames()), Source: source}
}

// boxRegion is a box's placement as the status doors send it: its display
// code and label, both "" for a box the name map does not know.
func (s *Server) boxRegion(label string) (code, name string) {
	n := s.regionNames()
	c, known := n.BoxPlacement(label)
	if !known {
		return "", ""
	}
	l := regionlabel.ForCode(c, s.regionHome(), n)
	return l.Code, l.Text
}

// regionCount is how many of an app's instances one label covers.
type regionCount struct {
	Text string
	N    int
}

// Line is RC-15.
func (c regionCount) Line() string {
	if c.N == 1 {
		return fmt.Sprintf(regionLabelCopy.ElsewhereOne, c.Text, c.N)
	}
	return fmt.Sprintf(regionLabelCopy.ElsewhereMany, c.Text, c.N)
}

// InLine is one element of RC-20.
func (c regionCount) InLine() string { return fmt.Sprintf(regionLabelCopy.CountIn, c.N, c.Text) }

// elsewhereCounts is RC-15's counts (spec §3.4, labels 3): the viewed
// account's non-platform rows whose label is not the stored region's,
// grouped by label, in label order. A row served everywhere is not
// elsewhere. Nothing is said when the stored region is unknown.
func elsewhereCounts(routes []RouteView, sqid string, stored appRegionFacts) []regionCount {
	if !stored.Known {
		return nil
	}
	home := stored.Text()
	by := map[string]int{}
	for _, rt := range routes {
		if rt.Account != sqid || rt.Platform || rt.Region.Everywhere || rt.Region.Text == "" || rt.Region.Text == home {
			continue
		}
		by[rt.Region.Text]++
	}
	return sortedCounts(by)
}

// sortedCounts orders label counts by label.
func sortedCounts(by map[string]int) []regionCount {
	if len(by) == 0 {
		return nil
	}
	out := make([]regionCount, 0, len(by))
	for text, n := range by {
		out = append(out, regionCount{Text: text, N: n})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Text < out[j].Text })
	return out
}

// boxRegionWord is a box's region for a page: its label when the name map
// knows the box, else the box's own STATUS_BOX_REGION word.
func (s *Server) boxRegionWord(label, word string) string {
	if _, name := s.boxRegion(label); name != "" {
		return name
	}
	return word
}

// fleetAppRegions labels the platform fleet page's apps. status/fleet.json
// names an app but not its account, and names are unique per account only,
// so a name every holder of which agrees on one label gets it, and a name
// whose holders disagree, or whose facts could not be read, gets none (a
// dash). SQLite and one registry listing; no store request.
func (s *Server) fleetAppRegions(names []string) map[string]string {
	rows, err := s.store.LivePlacesNamed(names)
	if err != nil {
		log.Printf("console: region labels: fleet apps: %v", err)
		return nil
	}
	routes, routesOK := s.registryRoutes()
	home, n := s.regionHome(), s.regionNames()
	seen := map[string]map[string]bool{}
	for _, r := range rows {
		placed, err := effectivePlacement(r.Placement, r.HAPool, func() (string, error) {
			if !routesOK {
				return "", errRoutesUnread
			}
			return fleetFromRoutes(routes, r.Sqid, r.App), nil
		})
		if err != nil {
			seen[r.App] = map[string]bool{"": true, "?": true} // unknown: ambiguous by construction
			continue
		}
		text := regionlabel.ForCode(r.Region, home, n).Text
		if _, ok := registry.FleetPlacement(placed); ok {
			text = regionlabel.ForCode(placed, home, n).Text
		}
		if seen[r.App] == nil {
			seen[r.App] = map[string]bool{}
		}
		seen[r.App][text] = true
	}
	out := map[string]string{}
	for app, texts := range seen {
		if len(texts) == 1 {
			for t := range texts {
				out[app] = t
			}
		}
	}
	return out
}
