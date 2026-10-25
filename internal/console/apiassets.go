package console

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/provision"
)

// The edge asset cache's console doors (design §3.2, §6): the PATCH door's
// on/off opt-out sentence, the purge door and the status door. The sentence
// lives here, not in apiinstances.go: the moves copy gate pins the jsonError
// text of that file. It is the approved copy row EAC-15
// (docs/superpowers/plans/2026-10-24-edge-asset-cache-copy.md).
const apiAssetsOnOff = "assets must be on or off."

// assetsSwitch reads the PATCH body's assets value as the record's field:
// "on" is nil (follow the release), "off" is false. Absent (v nil) is ok and
// the caller leaves the record alone. Anything else answers EAC-15 and
// reports ok false; the caller runs this before reading the record, so
// nothing is written.
func assetsSwitch(w http.ResponseWriter, v *string) (assets *bool, ok bool) {
	if v == nil || *v == "on" {
		return nil, true
	}
	if *v == "off" {
		off := false
		return &off, true
	}
	jsonError(w, http.StatusBadRequest, apiAssetsOnOff)
	return nil, false
}

// assetPurgeResult is one instance's line in the purge reply. Gen is the new
// generation when the write landed; Error is a diagnostic when it did not.
type assetPurgeResult struct {
	Host  string `json:"host"`
	Gen   string `json:"gen,omitempty"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// assetPurgeWriteFailed is the per-instance diagnostic of a write that did
// not land. The CLI's sentence (EAC-13) names the hosts; this says only what
// went wrong.
const assetPurgeWriteFailed = "could not update the instance record"

// handleAPIAssetsPurge draws a fresh asset generation for every instance
// record of the app (design §6), each its own random token, so every key an
// edge holds under an old one stops matching at once. Each record is written
// separately and the walk continues past a failed write: the reply names
// each instance and whether its write landed, and complete is true only when
// every one did, so a partly applied purge says so and running it again
// finishes the job (every record draws again, which is still a purge). A
// record retired between the listing and its write is not an instance any
// more and is left out of the reply, placeAppTarget's rule.
//
// One audit row names the instances changed and any not changed, with the
// caller's message; the serial is bumped once, after the writes, when any
// landed.
func (s *Server) handleAPIAssetsPurge(w http.ResponseWriter, r *http.Request) {
	principal, acct, app, ok := s.instanceGate(w, r)
	if !ok {
		return
	}
	// The body is optional (the door took none before): a client that sends
	// one carries its reason as message, validated before any record is
	// written.
	var req struct {
		Message string `json:"message"`
	}
	if r.ContentLength != 0 && !readJSON(w, r, &req) {
		return
	}
	message, ok := checkedActivityMessage(w, req.Message)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
	defer cancel()
	hosts, err := provision.RecordHosts(ctx, s.cfg.Releases, acct.Sqid, app)
	if err != nil {
		log.Printf("console: api assets purge %s/%s: list instances: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, "could not list instances")
		return
	}
	results := make([]assetPurgeResult, 0, len(hosts))
	var done, failed []string
	for _, host := range hosts {
		gen, err := provision.NewAssetGen()
		if err == nil {
			err = provision.SetRecordAssetGen(ctx, s.cfg.Releases, acct.Sqid, app, host, gen)
		}
		if errors.Is(err, os.ErrNotExist) {
			log.Printf("console: api assets purge %s/%s: instance %s vanished mid-walk, skipping", acct.Sqid, app, host)
			continue
		}
		if err != nil {
			log.Printf("console: api assets purge %s/%s: instance %s: %v", acct.Sqid, app, host, err)
			results = append(results, assetPurgeResult{Host: host, Error: assetPurgeWriteFailed})
			failed = append(failed, host)
			continue
		}
		results = append(results, assetPurgeResult{Host: host, Gen: gen, OK: true})
		done = append(done, host)
	}
	if len(results) > 0 {
		detail := "purged asset generations on " + listOrNone(done)
		if len(failed) > 0 {
			detail += "; not changed: " + strings.Join(failed, ", ")
		}
		s.auditActivity(acct, app, principal, Activity{
			Action: "assets-purge", TargetType: "app", Target: app, Message: message,
			Detail: detail + " (cli)",
		})
	}
	if len(done) > 0 {
		s.bumpSerial(ctx)
	}
	writeJSON(w, http.StatusOK, map[string]any{"instances": results, "complete": len(failed) == 0})
}

func listOrNone(hosts []string) string {
	if len(hosts) == 0 {
		return "none"
	}
	return strings.Join(hosts, ", ")
}

// assetStatusView is one instance in the status reply (design §6): the
// folders its channel's build declares, the opt-out, the generation in the
// record, and the generation and at its home published in its edges file.
// A purge is complete at the home when PublishedGen matches Gen.
type assetStatusView struct {
	Host         string   `json:"host"`
	Paths        []string `json:"paths"`
	Assets       string   `json:"assets"`
	Gen          string   `json:"gen"`
	PublishedGen string   `json:"published_gen,omitempty"`
	PublishedAt  string   `json:"published_at,omitempty"`
}

// handleAPIAssetsStatus answers per instance what `carlos assets status`
// prints. Reads only: the records (the instance list's capped read) and the
// edges files through readEdgesFiles. Every published column comes from one
// place, the assets block of the host's WINNING home entry, chosen the way
// an edge's home map chooses it (homeAssets): the folders, generation and at
// an edge would use, or none when that entry publishes no block. The channel
// head's declaration is not consulted: it says what a release asks for, not
// what the home is serving (design §6).
//
// truncated is set when the listing stopped at the cap and also when it
// skipped a record it could not read: either way an instance is missing
// whose generation nobody checked, so the answer is not the whole app.
func (s *Server) handleAPIAssetsStatus(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.instanceGate(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
	defer cancel()
	recs, truncated, skipped, err := s.listRecordsComplete(ctx, acct.Sqid, app, instanceListMax)
	if err != nil {
		log.Printf("console: api assets status %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, "could not list instances")
		return
	}
	if len(skipped) > 0 {
		log.Printf("console: api assets status %s/%s: %d record(s) unreadable %v", acct.Sqid, app, len(skipped), skipped)
		truncated = true
	}
	published := homeAssets(readEdgesFiles(ctx, s.cfg.Releases))
	out := make([]assetStatusView, 0, len(recs))
	for _, rec := range recs {
		v := assetStatusView{Host: rec.Host, Paths: []string{}, Assets: "on", Gen: rec.AssetGen}
		if !rec.AssetsOn() {
			v.Assets = "off"
		}
		if p := published[rec.Host]; p != nil {
			if p.Paths != nil {
				v.Paths = p.Paths
			}
			v.PublishedGen = p.Gen
			v.PublishedAt = time.Unix(p.At, 0).UTC().Format(time.RFC3339)
		}
		out = append(out, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"instances": out, "truncated": truncated})
}

// homeAssetsEntry is one host entry as the status door elects it: the
// reader's Host plus what the edge's home map orders claims by
// (internal/edge homemap.go's edgesHostView): the installation stamp, and
// the lifetime pair and target a claims-off box publishes.
type homeAssetsEntry struct {
	edgesfile.Host
	Stamp       int64  `json:"stamp"`
	Incarnation uint64 `json:"incarnation"`
	ServingSeq  uint64 `json:"serving_seq"`
	TargetHost  string `json:"target_host"`
}

// homeAssets folds the edges files into host -> the assets block of the
// entry an edge dials for it, nil when that entry publishes none. The
// election is the edge's own (internal/edge homemap.go foldHomes and
// dialBeats), rule for rule: only a home-role entry is a candidate; files
// are taken in object-key order; a later entry takes the host when
// edgesfile.DialBeats says so, the precedence the edge itself calls (a
// route over an alias, then the stamp, then between unstamped entries the
// lifetime pair, aliases only for one target); otherwise the first keeps
// it. The winner's block is taken
// whole, its absence included, so a losing box's newer block is never
// reported as the home's. Left out on purpose are the parts of the fold
// that depend on which edge is reading (its own box, and whether it has an
// address to dial). A host entry that does not decode is skipped, as
// readEdgesFiles skips a file.
func homeAssets(files []edgesFilePlacementView) map[string]*edgesfile.HostAssets {
	sorted := slices.Clone(files)
	slices.SortStableFunc(sorted, func(a, b edgesFilePlacementView) int {
		return strings.Compare(edgesfile.Key(a.Box), edgesfile.Key(b.Box))
	})
	won := map[string]homeAssetsEntry{}
	for _, f := range sorted {
		for host, raw := range f.Hosts {
			var in homeAssetsEntry
			if host == "" || json.Unmarshal(raw, &in) != nil || in.Role != edgesfile.RoleHome {
				continue
			}
			prev, held := won[host]
			if held && !homeAssetsBeats(in, prev) {
				continue
			}
			won[host] = in
		}
	}
	out := make(map[string]*edgesfile.HostAssets, len(won))
	for host, e := range won {
		out[host] = e.Assets
	}
	return out
}

// homeAssetsBeats is the edge's dialBeats over two home-role entries:
// edgesfile.DialBeats, the edge's own precedence.
func homeAssetsBeats(in, prev homeAssetsEntry) bool {
	return edgesfile.DialBeats(in.dialOrder(), prev.dialOrder())
}

func (e homeAssetsEntry) dialOrder() edgesfile.DialOrder {
	return edgesfile.DialOrder{Alias: e.Alias, Stamp: e.Stamp, Incarnation: e.Incarnation, ServingSeq: e.ServingSeq, TargetHost: e.TargetHost}
}
