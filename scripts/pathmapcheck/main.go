// Command pathmapcheck is the read-only pre-roll check for path routes
// across boxes (#186, spec 2026-11-19 §8 step 1). It lists every published
// path map in a deployment's control bucket and flags each target that is
// missing from any box serving its front (that box would hop to it after the
// roll), or that no box serves. Exit 0: no map names such a target. Exit 1: one does, or something it had to read could
// not be read.
//
//	AWS_PROFILE=kass go run ./scripts/pathmapcheck -bucket <control bucket> -region <region>
//
// It reads published claims, not derived route_paths rows: until the roll,
// no box derives a row for a target homed elsewhere, so the rows cannot
// show the maps this check exists to find. It fails closed: a listing
// error, a claim or edges file it cannot read, or one it cannot decode is
// named and fails the verdict (domains.ListClaims skips those, which is why
// it is not used here). It only lists and gets; it never writes.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/release"
)

// examples is how many flagged prefixes one map's line shows.
const examples = 3

// flagged is one prefix whose target is not on every box of its front.
type flagged struct {
	prefix, target string
	homes          []string // the boxes that serve target; none means no box does
}

// pathMap is one published map as the check sees it.
type pathMap struct {
	front    string
	homes    []string // the boxes that serve the front; none means no box does
	prefixes int
	cross    []flagged // sorted by prefix
}

// report is the check's whole answer.
type report struct {
	maps []pathMap // sorted by front
	// unread names every claim or edges file that could not be read or
	// decoded, with why.
	unread []string
}

// ok is the verdict: every map readable, every target on every box that
// serves its front.
func (r report) ok() bool {
	if len(r.unread) > 0 {
		return false
	}
	for _, m := range r.maps {
		if len(m.cross) > 0 {
			return false
		}
	}
	return true
}

func homeLabel(boxes []string) string {
	if len(boxes) == 0 {
		return "no home"
	}
	return strings.Join(boxes, ", ")
}

func (r report) write(w io.Writer) {
	crossMaps := 0
	for _, m := range r.maps {
		fmt.Fprintf(w, "%s (%s): %d prefixes, %d cross-box", m.front, homeLabel(m.homes), m.prefixes, len(m.cross))
		if len(m.cross) > 0 {
			crossMaps++
			var eg []string
			for _, c := range m.cross[:min(examples, len(m.cross))] {
				eg = append(eg, fmt.Sprintf("/%s -> %s (%s)", c.prefix, c.target, homeLabel(c.homes)))
			}
			fmt.Fprintf(w, ", e.g. %s", strings.Join(eg, ", "))
		}
		fmt.Fprintln(w)
	}
	for _, u := range r.unread {
		fmt.Fprintf(w, "unreadable: %s\n", u)
	}
	if r.ok() {
		fmt.Fprintf(w, "OK: %d path map(s), every target served on every box that serves its front\n", len(r.maps))
		return
	}
	fmt.Fprintf(w, "FAIL: %d of %d path map(s) name a target missing from a box that serves the front; %d object(s) unreadable\n", crossMaps, len(r.maps), len(r.unread))
}

// check reads every claim and every edges file in s and reports each path
// map. A listing error is returned; a single unreadable object is recorded
// in the report and fails its verdict.
func check(ctx context.Context, s release.Store) (report, error) {
	var r report
	claims, err := readClaims(ctx, s, &r)
	if err != nil {
		return report{}, err
	}
	bodies, err := readEdges(ctx, s, &r)
	if err != nil {
		return report{}, err
	}
	homes := map[string][]string{}
	homesOf := func(host string) ([]string, error) {
		if boxes, seen := homes[host]; seen {
			return boxes, nil
		}
		boxes, err := servingBoxes(bodies, host)
		if err != nil {
			return nil, err
		}
		homes[host] = boxes
		return boxes, nil
	}
	for _, c := range claims {
		front, err := homesOf(c.Host)
		if err != nil {
			return report{}, err
		}
		m := pathMap{front: c.Host, homes: front, prefixes: len(c.Paths)}
		for prefix, target := range c.Paths {
			th, err := homesOf(target)
			if err != nil {
				return report{}, err
			}
			if !coversAll(th, front) {
				m.cross = append(m.cross, flagged{prefix: prefix, target: target, homes: th})
			}
		}
		sort.Slice(m.cross, func(i, j int) bool { return m.cross[i].prefix < m.cross[j].prefix })
		r.maps = append(r.maps, m)
	}
	sort.Slice(r.maps, func(i, j int) bool { return r.maps[i].front < r.maps[j].front })
	sort.Strings(r.unread)
	return r, nil
}

// servingBoxes is every box whose own edges file gives host a dial target,
// sorted. It asks each file alone rather than electing one box across all
// of them: statics and public address routes are published as home by every
// box, and a region HA route by two, and each of those boxes takes the
// front's traffic, so each must hold the target locally (spec §5.3, case 1)
// or it hops after the roll.
func servingBoxes(bodies map[string][]byte, host string) ([]string, error) {
	var boxes []string
	for key, body := range bodies {
		box, ok, err := edge.FoldedHome(map[string][]byte{key: body}, "", host)
		if err != nil {
			return nil, err
		}
		if ok && !slices.Contains(boxes, box) {
			boxes = append(boxes, box)
		}
	}
	slices.Sort(boxes)
	return boxes, nil
}

// coversAll reports whether target is served on every box in front. A front
// or a target no box serves is never covered: nothing shows it is local
// anywhere. A box serving the target but not the front changes nothing.
func coversAll(target, front []string) bool {
	if len(front) == 0 || len(target) == 0 {
		return false
	}
	for _, box := range front {
		if !slices.Contains(target, box) {
			return false
		}
	}
	return true
}

// readClaims returns every readable claim with a path map, recording each
// key it could not read or decode.
func readClaims(ctx context.Context, s release.Store, r *report) ([]domains.Claim, error) {
	keys, err := s.List(ctx, domains.ClaimsPrefix)
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", domains.ClaimsPrefix, err)
	}
	var out []domains.Claim
	for _, key := range keys {
		name, _ := strings.CutPrefix(key, domains.ClaimsPrefix)
		host, isClaim := strings.CutSuffix(name, ".json")
		if !isClaim || host == "" || strings.Contains(host, "/") {
			r.unread = append(r.unread, key+": not a claim key")
			continue
		}
		c, err := domains.GetClaim(ctx, s, host)
		// Not-found fails too, on purpose: a claim detached between the
		// listing and this read is rare, and a re-run settles it.
		if err != nil {
			r.unread = append(r.unread, fmt.Sprintf("%s: %v", key, err))
			continue
		}
		if len(c.Paths) > 0 {
			out = append(out, *c)
		}
	}
	return out, nil
}

// readEdges returns every edges file that reads and parses, keyed by bucket
// key, recording each one that does not. Keys are filtered as the edge's
// home map filters them: flat, <box>.json.
func readEdges(ctx context.Context, s release.Store, r *report) (map[string][]byte, error) {
	keys, err := s.List(ctx, edgesfile.Prefix)
	if err != nil {
		return nil, fmt.Errorf("list %s: %w", edgesfile.Prefix, err)
	}
	bodies := map[string][]byte{}
	for _, key := range keys {
		name, _ := strings.CutPrefix(key, edgesfile.Prefix)
		if !strings.HasSuffix(name, ".json") || strings.Contains(name, "/") {
			continue
		}
		body, _, err := s.Get(ctx, key)
		if err == nil {
			// FoldedHome parses before it folds, so one file alone is the
			// parse check, and the error names the key.
			_, _, err = edge.FoldedHome(map[string][]byte{key: body}, "", "")
		}
		if err != nil {
			r.unread = append(r.unread, fmt.Sprintf("%s: %v", key, err))
			continue
		}
		bodies[key] = body
	}
	return bodies, nil
}

// run checks s, writes the report to w and answers the exit status.
func run(ctx context.Context, s release.Store, w io.Writer) int {
	r, err := check(ctx, s)
	if err != nil {
		fmt.Fprintf(w, "FAIL: %v\n", err)
		return 1
	}
	r.write(w)
	if !r.ok() {
		return 1
	}
	return 0
}

func main() {
	bucket := flag.String("bucket", "", "the deployment's control bucket")
	region := flag.String("region", "", "the bucket's AWS region (default: the profile's)")
	flag.Parse()
	if *bucket == "" || flag.NArg() > 0 {
		fmt.Fprintln(os.Stderr, "usage: pathmapcheck -bucket <control bucket> [-region <region>]")
		os.Exit(2)
	}
	ctx := context.Background()
	// The deployment bucket's opener: its change index only bumps after a
	// mutation, and this tool only lists and gets, so it never fires.
	s, err := release.NewDeploymentS3StoreIn(ctx, *bucket, *region)
	if err != nil {
		fmt.Fprintf(os.Stderr, "pathmapcheck: open %s: %v\n", *bucket, err)
		os.Exit(1)
	}
	os.Exit(run(ctx, s, os.Stdout))
}
