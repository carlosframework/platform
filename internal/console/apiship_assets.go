package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"slices"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The ship door's asset-folder sentences live here, not in apicli.go: the
// moves copy gate pins the jsonError text of that file. Both are approved
// copy rows (docs/superpowers/plans/2026-10-24-edge-asset-cache-copy.md):
// EAC-8 for a static release, EAC-21 for a re-ship with other folders. The
// grammar's own refusals (EAC-3 to EAC-7) are release.ValidAssetPaths'.
const (
	apiShipAssetsStatic   = "a static site is already served from every region, so it has no asset folders to declare. leave --assets off."
	apiShipAssetsConflict = "version %s was already shipped with different asset folders. ship a new version to change them."
)

// The ship door's image-size re-ship refusal, approved copy row IMG-10
// (docs/superpowers/plans/2026-11-10-edge-image-resize-copy.md). The size
// grammar's own refusals are release.ValidImageSizes'.
const apiShipImageSizesConflict = "version %s was already shipped with different image sizes. ship a new version to change them."

// refuseBadAssets answers 400 and reports true when the meta part's assets
// block cannot be stored. The caller calls it only when the meta part carries
// an assets block, so on a static release any block is refused, even an empty
// one (validateManifest's rule). Otherwise the folders and the declared image
// sizes meet their grammars here, before any artifact part is read: the door
// does not trust the CLI to have checked them.
func refuseBadAssets(w http.ResponseWriter, a *release.Assets, kind string) bool {
	if kind == "static" {
		jsonError(w, http.StatusBadRequest, apiShipAssetsStatic)
		return true
	}
	err := release.ValidAssetPaths(a.Paths)
	if err == nil {
		err = release.ValidImageSizes(a.Sizes, a.Paths)
	}
	if err != nil {
		jsonError(w, http.StatusBadRequest, err.Error())
		return true
	}
	return false
}

// shipAssetsMatch reports whether a re-ship asks for the asset folders the
// stored version declares. Absent and an empty list both declare nothing, and
// the order of the folders does not change what they declare (the grammar
// refuses duplicates, so a sorted compare is exact).
func shipAssetsMatch(stored, asked *release.Assets) bool {
	var s, a []string
	if stored != nil {
		s = slices.Clone(stored.Paths)
	}
	if asked != nil {
		a = slices.Clone(asked.Paths)
	}
	slices.Sort(s)
	slices.Sort(a)
	return slices.Equal(s, a)
}

// refuseAssetsConflict answers 409 and reports true when a re-ship of an
// existing version adds, drops or changes its asset folders. The folders
// decide what an edge may keep, so such a re-ship is a different release:
// the capability block's rule.
//
// The declared image sizes follow the same rule (IMG-10): they decide what a
// page may ask for unsigned, so a re-ship that changes them is a different
// release too.
func refuseAssetsConflict(w http.ResponseWriter, stored, asked *release.Assets, ver string) bool {
	if !shipAssetsMatch(stored, asked) {
		jsonError(w, http.StatusConflict, fmt.Sprintf(apiShipAssetsConflict, ver))
		return true
	}
	if !shipImageSizesMatch(stored, asked) {
		jsonError(w, http.StatusConflict, fmt.Sprintf(apiShipImageSizesConflict, ver))
		return true
	}
	return false
}

// shipImageSizesMatch is shipAssetsMatch for the declared image sizes:
// absent and empty both declare none, and order does not matter.
func shipImageSizesMatch(stored, asked *release.Assets) bool {
	var s, a []int
	if stored != nil {
		s = slices.Clone(stored.Sizes)
	}
	if asked != nil {
		a = slices.Clone(asked.Sizes)
	}
	slices.Sort(s)
	slices.Sort(a)
	return slices.Equal(s, a)
}

// addAssetsEcho adds the release's stored asset folders to a ship response,
// closing the gap addSwapEcho closes: a console from before the field ignores
// it and stores a release that declares none, and a client that sent folders
// refuses an answer without their echo (checkAssetsEcho, apimode.go).
func addAssetsEcho(resp map[string]any, a *release.Assets) {
	if a != nil {
		resp["assets"] = a
	}
}

// mintShippedAssets runs the backfill (provision.MintMissingAssetGens) for a
// ship whose stored manifest, the one that will be served, declares asset
// folders, and reports false after answering 502 when it did not finish. It
// runs after the manifest is stored, on both the new-version path and the
// re-ship short-circuit of the binary and the rootfs doors, so a
// partly failed backfill is retried by shipping the same version again. The
// serial is bumped when any record was given a generation, so a version
// already being served picks the new tokens up in seconds.
func (s *Server) mintShippedAssets(ctx context.Context, w http.ResponseWriter, acct, app string, a *release.Assets) bool {
	// Image keys converge on every ship, whatever it declares (spec §5).
	keysChanged := s.shipConvergesImageKeys(ctx, acct, app)
	if a == nil || len(a.Paths) == 0 {
		if keysChanged {
			s.bumpSerial(ctx)
		}
		return true
	}
	minted, err := provision.MintMissingAssetGens(ctx, s.cfg.Releases, acct, app)
	if keysChanged || minted > 0 {
		s.bumpSerial(ctx)
	}
	if err == nil {
		return true
	}
	log.Printf("console: api ship %s/%s: %v", acct, app, err)
	body := map[string]any{"error": err.Error()}
	var nm *provision.AssetGensNotMinted
	if errors.As(err, &nm) {
		body["unminted"] = nm.Hosts
	} else {
		body["error"] = "could not list instances"
	}
	writeJSON(w, http.StatusBadGateway, body)
	return false
}

// shipConvergesImageKeys is the ship's retry of an image key fan-out (spec
// §5): the app's key state is applied again to every instance record under
// the app lock, so a record whose key write failed (a mint's or a
// rotation's) takes the state at the next ship. A record already holding it
// is read, not written. An app with no key state costs the ship one read:
// a partial delete is finished by the delete door, whose reply says so,
// rather than by every ship of every app reading every record. It never
// fails the ship:
// a record it could not write is logged and left for the next key change
// or ship. A host-claim console has no image keys (its doors refuse) and
// skips it. true when a record changed.
func (s *Server) shipConvergesImageKeys(ctx context.Context, acct, app string) bool {
	if s.cfg.HostClaim {
		return false
	}
	st, _, err := readImageKeyState(ctx, s.cfg.Releases, acct, app)
	if err != nil {
		log.Printf("console: api ship %s/%s: image keys: %v", acct, app, err)
		return false
	}
	if st == nil {
		return false
	}
	if held, ok := ctx.Value(copiesHeldKey{}).(copiesHeld); !ok || held.app != app {
		defer s.lockApp(acct, app)()
	}
	results, complete, changed := s.imageKeysFanOut(ctx, acct, app)
	if !complete {
		log.Printf("console: api ship %s/%s: image keys reached %d of the instances; the next key change or ship retries", acct, app, countImageKeyOK(results))
	}
	return changed > 0
}

func countImageKeyOK(results []imageKeyResult) int {
	n := 0
	for _, r := range results {
		if r.OK {
			n++
		}
	}
	return n
}
