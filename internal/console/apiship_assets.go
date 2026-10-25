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

// refuseBadAssets answers 400 and reports true when the meta part's assets
// block cannot be stored. The caller calls it only when the meta part carries
// an assets block, so on a static release any block is refused, even an empty
// one (validateManifest's rule). Otherwise the folders meet the grammar here,
// before any artifact part is read: the door does not trust the CLI to have
// checked them.
func refuseBadAssets(w http.ResponseWriter, paths []string, kind string) bool {
	if kind == "static" {
		jsonError(w, http.StatusBadRequest, apiShipAssetsStatic)
		return true
	}
	if err := release.ValidAssetPaths(paths); err != nil {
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
func refuseAssetsConflict(w http.ResponseWriter, stored, asked *release.Assets, ver string) bool {
	if !shipAssetsMatch(stored, asked) {
		jsonError(w, http.StatusConflict, fmt.Sprintf(apiShipAssetsConflict, ver))
		return true
	}
	return false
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
	if a == nil || len(a.Paths) == 0 {
		return true
	}
	minted, err := provision.MintMissingAssetGens(ctx, s.cfg.Releases, acct, app)
	if minted > 0 {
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
