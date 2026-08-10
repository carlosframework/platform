// Version-candidate selection: which of an app's shipped versions are worth
// reading manifests for, decided from the listing alone. Shared by the
// console's app page and `carlos releases` direct mode, so the two surfaces
// agree about what "the latest releases" are.
package release

import (
	"context"
	"sort"
	"strings"
	"time"
)

// VersionCandidates lists the distinct versions under an app's releases
// prefix, in the order manifests should be read.
//
// With a ModLister (both real stores), the answer is RANKED: the newest max
// versions by each manifest.json object's own last-modified stamp, newest
// first. The stamp is written at ship time, so it is a best-effort stand-in
// for the manifest's built_at — best-effort meaning: S3 stamps are
// second-granularity (same-second ships tie, broken deterministically by
// version name descending, the final-sort tie-break every caller already
// uses), and `accounts migrate` re-stamps the whole pre-migration backlog at
// migration time. A caller then reads only the manifests it will render —
// fetch-then-sort read every manifest ever shipped, and a CI-shipped app
// (tito's titogo, 318 versions) took ~8s of sequential bucket GETs per page
// render that way.
//
// A version with no manifest.json ranks by its newest object instead — an
// in-flight ship (artifacts land before the manifest, Ship's write order)
// briefly occupies a slot as the error row its fetch produces, and a ship
// that died mid-write stays visible as one. Deliberate: the old sort-last
// behavior silently hid an aborted ship forever once an app had max readable
// versions, and an operator whose ship died wants the wreckage on the page,
// not vanished.
//
// With a plain Store (test fakes; no production caller — cmd/console and the
// CLI both hand over a bare *S3Store or *DirStore), the answer is every
// version, unranked and uncapped, in listing order: the caller keeps its
// fetch-everything path, byte-identical to the pre-ModLister behavior.
func VersionCandidates(ctx context.Context, s Store, acct, app string, max int) (versions []string, ranked bool, err error) {
	prefix := ReleasesPrefix(acct, app)
	type cand struct {
		version  string
		mod      time.Time // manifest.json's stamp once seen; else newest object's
		manifest bool
	}
	var cands []cand
	index := map[string]int{}
	note := func(key string, mod time.Time) {
		v, rest, ok := strings.Cut(strings.TrimPrefix(key, prefix), "/")
		if !ok || v == "" {
			return
		}
		isManifest := rest == "manifest.json"
		i, seen := index[v]
		if !seen {
			index[v] = len(cands)
			cands = append(cands, cand{version: v, mod: mod, manifest: isManifest})
			return
		}
		switch {
		case isManifest:
			cands[i].mod, cands[i].manifest = mod, true
		case !cands[i].manifest && mod.After(cands[i].mod):
			cands[i].mod = mod
		}
	}
	ml, ranked := s.(ModLister)
	if ranked {
		keys, err := ml.ListMod(ctx, prefix)
		if err != nil {
			return nil, false, err
		}
		for _, km := range keys {
			note(km.Key, km.Mod)
		}
		sort.SliceStable(cands, func(i, j int) bool {
			if !cands[i].mod.Equal(cands[j].mod) {
				return cands[i].mod.After(cands[j].mod)
			}
			return cands[i].version > cands[j].version
		})
		if len(cands) > max {
			cands = cands[:max]
		}
	} else {
		keys, err := s.List(ctx, prefix)
		if err != nil {
			return nil, false, err
		}
		for _, k := range keys {
			note(k, time.Time{})
		}
	}
	versions = make([]string, len(cands))
	for i, c := range cands {
		versions[i] = c.version
	}
	return versions, ranked, nil
}
