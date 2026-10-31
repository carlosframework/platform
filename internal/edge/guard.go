package edge

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"

	"github.com/carlosframework/platform/internal/edgeguard"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/reqrec"
)

// guardMode is what the edge does with a request that matches a hard or
// probe rule (internal/edgeguard). It is read once, in New, from
// CARLOS_EDGE_PROTECT.
type guardMode uint8

const (
	// guardCatalogue, the default, does what each rule's own mode says. Every
	// rule in catalogue version 1 watches or counts toward a burst, so by
	// default nothing is blocked: a match is recorded with the app's answer.
	guardCatalogue guardMode = iota
	// guardOff runs no check at all.
	guardOff
	// guardWatch records every match and blocks none, whatever the catalogue
	// says.
	guardWatch
	// guardBlock blocks every match except a burst rule's, which is a page a
	// real visitor may ask for once. It is for dev boxes, to see the block
	// page and its code end to end.
	guardBlock
)

// guardModeFromEnv reads CARLOS_EDGE_PROTECT. An unknown value is logged and
// read as the default, so a typo never turns protection off.
func guardModeFromEnv(getenv func(string) string) guardMode {
	v := getenv("CARLOS_EDGE_PROTECT")
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "off":
		return guardOff
	case "watch":
		return guardWatch
	case "block":
		return guardBlock
	case "":
		return guardCatalogue
	}
	log.Printf("edge: CARLOS_EDGE_PROTECT=%q is not off, watch or block; using the catalogue's modes", v)
	return guardCatalogue
}

// blocks reports whether a match on rule is answered with the block page
// rather than forwarded.
func (m guardMode) blocks(rule *edgeguard.Rule) bool {
	switch m {
	case guardBlock:
		return rule.Mode != edgeguard.ModeBurst
	case guardCatalogue:
		return rule.Mode == edgeguard.ModeBlock
	}
	return false
}

// guardVerdict is what the guard decided about a request that matched a
// rule. frag has already passed through reqrec.Fragment, and is "" when it
// may not be kept; ref is the code on the block page, set only for a block.
type guardVerdict struct {
	rule  *edgeguard.Rule
	frag  string
	block bool
	ref   string
}

// guardState rides a request's outcome when the guard runs for it. ServeHTTP
// sets it, and the observer defer reads the verdict to file one Match in
// place of the plain Response. mint is the edge's mintRef, carried here so
// guardDecide needs no *Edge: the static handler, which has none, decides
// the probe tier for its own routes.
type guardState struct {
	mode    guardMode
	mint    func(reqrec.Tier, string) string
	verdict *guardVerdict
}

// newGuardState is the guard's state for one request. It costs the struct
// and nothing else: the mint function was bound in New. An Edge built
// without New has none bound and pays for the method value instead, so a
// block never calls a nil func.
func (e *Edge) newGuardState() *guardState {
	mint := e.guardMint
	if mint == nil {
		mint = e.mintRef
	}
	return &guardState{mode: e.guard, mint: mint}
}

// observeGuardCount counts one request the guard ran for into the usage
// meter, with its verdict's rule and block, or with no rule when nothing
// matched. It is called once per guard state, from the same place, and under
// the same "this box answered it" condition, as the observeRecords call that
// may file the request's Match, so the counts follow the records: the
// observer defer in ServeHTTP and serveAssetFar's defer. Unlike the records
// it does not depend on a recorder being enabled.
func (e *Edge) observeGuardCount(rt registry.Route, out *outcome) {
	m := e.usageMeter.Load()
	if m == nil || out == nil || out.guard == nil {
		return
	}
	var rule *edgeguard.Rule
	var blocked bool
	if v := out.guard.verdict; v != nil {
		rule, blocked = v.rule, v.block
	}
	m.RecordGuard(rt, rule, blocked)
}

// guardDecide notes hit as r's verdict and, when the mode blocks the rule,
// answers r with the block page and reports true: the caller must then stop
// serving. It does nothing when the guard is not running for r, or when a
// verdict is already noted, so a request is decided once however many
// places check it.
func guardDecide(w http.ResponseWriter, r *http.Request, hit edgeguard.Hit) (served bool) {
	out := outcomeFrom(r)
	if out == nil || out.guard == nil || out.guard.verdict != nil || hit.Rule == nil {
		return false
	}
	st := out.guard
	v := &guardVerdict{rule: hit.Rule}
	if hit.FromQuery {
		v.frag, _ = reqrec.Fragment(reqrec.SourceQuery, hit.QueryName, hit.Fragment)
	} else {
		v.frag, _ = reqrec.Fragment(reqrec.SourcePath, "", hit.Fragment)
	}
	st.verdict = v
	if !st.mode.blocks(hit.Rule) {
		return false
	}
	v.block = true
	v.ref = st.mint(hit.Rule.Tier, hit.Rule.ID)
	writeGuardBlock(w, v.ref)
	return true
}

// writeGuardBlock writes the block page: a plain 404 that says no more than
// a missing page would, with the reference code in a header and in the
// body, so the visitor can pass it to the site's owner. It is never cached:
// a code names one request.
func writeGuardBlock(w http.ResponseWriter, code string) {
	h := w.Header()
	h.Set("Content-Type", "text/plain; charset=utf-8")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Carlos-Ref", code)
	w.WriteHeader(http.StatusNotFound)
	fmt.Fprintf(w, "Not found.\n\nIf you expected a page here, send this reference to the site's owner: %s", code)
	io.WriteString(w, "\n")
}
