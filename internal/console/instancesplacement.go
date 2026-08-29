package console

import (
	"context"
	"encoding/json"
	"log"
	"sort"
	"strings"

	"github.com/carlosframework/platform/internal/release"
)

// edgesFilePrefix is where every box publishes what it serves — one object
// per box, control/edges/<box>.json, written by internal/host's edges-file
// pass and read by every edge's home map. This is the third reader of that
// prefix (internal/edge, internal/steering) and, like them, declares its own
// view of the wire shape rather than sharing a type: the writer's schema
// grows additively and each reader names only the fields it needs.
const edgesFilePrefix = "control/edges/"

// servedBy is one box that serves a host, as the instances API reports it
// (issue #337). Region is the box's AWS region as the edges file carries it
// (e.g. "eu-west-1") — the vocabulary a consumer fleet surface already shows
// from its own IMDS read — and omitted when the file predates the field.
type servedBy struct {
	Box    string `json:"box"`
	Region string `json:"region,omitempty"`
}

// edgesFilePlacementView is the reader's half of the edges-file schema this
// join needs: version, box, region, and the host set. Roles are not
// consulted — a host a box names under ANY role is served there in some
// capacity, and "where is this instance" is the question, not "who is its
// write home" (that is the home map's question, internal/edge).
type edgesFilePlacementView struct {
	V                int                        `json:"v"`
	Box              string                     `json:"box"`
	EIP              string                     `json:"eip"`
	Region           string                     `json:"region"`
	Placement        string                     `json:"placement"`
	DataBucket       string                     `json:"data_bucket"`
	DataBucketRegion string                     `json:"data_bucket_region"`
	Hosts            map[string]json.RawMessage `json:"hosts"`
}

// loadEdgesJoin folds every readable edges file into host → the boxes that
// serve it, box-sorted so two consoles answer identically. Best-effort in
// the same spirit as loadBoxJoin: a failed list, an unreadable object, a
// parse failure or an unversioned file each cost only the answer that object
// would have contributed — the instances themselves are the record store's
// story and must never fail to list because a placement hint is missing.
// Keys that are not <box>.json directly under the prefix are not read at
// all, the same shape filter the other readers apply.
func loadEdgesJoin(ctx context.Context, s release.Store) map[string][]servedBy {
	out := map[string][]servedBy{}
	for _, f := range readEdgesFiles(ctx, s) {
		for host := range f.Hosts {
			out[host] = append(out[host], servedBy{Box: f.Box, Region: f.Region})
		}
	}
	for host := range out {
		sort.Slice(out[host], func(i, j int) bool { return out[host][i].Box < out[host][j].Box })
	}
	return out
}

// readEdgesFiles is the shared best-effort read under both consumers:
// list, shape-filter, parse, skip anything unreadable or unversioned. A
// failed list is an empty answer, logged — the callers each degrade to
// their pre-#337/#329 behaviour rather than failing the request.
func readEdgesFiles(ctx context.Context, s release.Store) []edgesFilePlacementView {
	if s == nil {
		return nil
	}
	keys, err := s.List(ctx, edgesFilePrefix)
	if err != nil {
		log.Printf("console: api instances: could not list %s for the placement join: %v", edgesFilePrefix, err)
		return nil
	}
	var out []edgesFilePlacementView
	for _, key := range keys {
		name, ok := strings.CutPrefix(key, edgesFilePrefix)
		if !ok || !strings.HasSuffix(name, ".json") || strings.Contains(name, "/") {
			continue
		}
		body, _, err := s.Get(ctx, key)
		if err != nil {
			log.Printf("console: api instances: could not read %s for the placement join: %v", key, err)
			continue
		}
		var f edgesFilePlacementView
		if err := json.Unmarshal(body, &f); err != nil || f.V < 1 || f.Box == "" {
			log.Printf("console: api instances: skipping %s in the placement join: not a versioned edges file", key)
			continue
		}
		out = append(out, f)
	}
	return out
}

// armedPlacements folds the fleet's edges files into every published
// placement code and whether it can take an instance today (issue #329):
// armed means some box publishing the code also has a dial address (an
// EIP — a box nothing can reach is not a landing target), so set[code]
// false is a region that EXISTS but cannot land one, which the regions
// endpoint (#346) shows and the create door refuses alike. The second
// return reports whether ANY file carried a placement code at all: false
// means the fleet predates the field (or the read failed) and the create
// gate stays DORMANT — the door then accepts what it always accepted, so
// rolling boxes and console in either order is safe.
func armedPlacements(ctx context.Context, s release.Store) (set map[string]bool, published bool) {
	set = map[string]bool{}
	for _, f := range readEdgesFiles(ctx, s) {
		if f.Placement == "" {
			continue
		}
		published = true
		set[f.Placement] = set[f.Placement] || f.EIP != ""
	}
	return set, published
}
