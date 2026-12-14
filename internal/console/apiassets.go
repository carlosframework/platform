package console

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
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
// folders its home publishes, the opt-out, the generation in the record,
// and the generation and at its home published in its edges file. A purge
// is complete at the home when PublishedGen matches Gen.
//
// PublishedUnknown says the console cannot tell what the instance's home
// publishes: the edges files could not all be read or decoded, or edges
// in different places would elect different homes for it. The CLI prints
// EAC-26 in place of the folders and published columns.
// It is not "publishes nothing": that is a readable winner with no block,
// and leaves PublishedUnknown false and the columns empty. A console that
// predates the field leaves it out, and a CLI that predates it prints the
// empty columns it always printed.
type assetStatusView struct {
	Host             string   `json:"host"`
	Paths            []string `json:"paths"`
	Assets           string   `json:"assets"`
	Gen              string   `json:"gen"`
	PublishedGen     string   `json:"published_gen,omitempty"`
	PublishedAt      string   `json:"published_at,omitempty"`
	PublishedUnknown bool     `json:"published_unknown,omitempty"`

	// Sizes is what the instance's builds declare as image sizes
	// (instanceImageSizes), null when the console cannot tell; ImageKids are
	// the key ids its record holds, current first. A console that predates
	// image resizing leaves both out, and the CLI reads that as unknown.
	Sizes     []int    `json:"sizes"`
	ImageKids []string `json:"image_kids"`
}

// handleAPIAssetsStatus answers per instance what `carlos assets status`
// prints. Reads only: the records (the instance list's capped read) and the
// edges files through readEdgesSnapshot. Every published column comes from
// one place, the assets block of the host's WINNING home entry, elected the
// way an edge's home map elects it (homeAssets): the
// folders, generation and at an edge would use, or none when that entry
// publishes no block. The channel head's declaration is not consulted: it
// says what a release asks for, not what the home is serving (design §6).
//
// When the edges files cannot all be read or decoded, nobody can say which
// entry wins for any host: an unread file may hold a higher stamp. Every
// instance's published columns are then unknown (PublishedUnknown), never
// "none". A host whose winner depends on where the edge stands (a box with
// only a private address, which only its own region's edges can dial) is
// unknown on its own.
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
	published, split, known := s.homeAssets(ctx, acct.Sqid, app)
	sizes := s.instanceImageSizes(ctx, acct.Sqid, app, recs)
	out := make([]assetStatusView, 0, len(recs))
	for _, rec := range recs {
		v := assetStatusView{Host: rec.Host, Paths: []string{}, Assets: "on", Gen: rec.AssetGen,
			PublishedUnknown: !known || split[rec.Host], Sizes: sizes[rec.Host], ImageKids: []string{}}
		for _, k := range rec.ImageKeys {
			v.ImageKids = append(v.ImageKids, k.Kid)
		}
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

// reportedBuilds is every build the boxes report for host, installed and
// serving, or none when no box reports one. A platform box reports them for
// each route it has; a customer's fleet box only in its rollout report.
func (j boxJoin) reportedBuilds(host, acct, app string) []string {
	if v := j.versions[host]; v != "" {
		return []string{v, j.serving[host]}
	}
	if ro := j.rollout(host, acct, app); ro != nil && ro.Installed != "" {
		return []string{ro.Installed, ro.Serving}
	}
	return nil
}

// instanceImageSizes answers host -> the image sizes a page may ask the
// instance for unsigned: the sorted union over its reported builds, as the
// box's own policy takes it (assetPolicy.decide). No edges file holds the
// sizes, so this reads the box reports and the builds' manifests. A host no
// box reports, or with a build whose manifest cannot be read, is left out:
// unknown, never "none".
func (s *Server) instanceImageSizes(ctx context.Context, acct, app string, recs []provision.Record) map[string][]int {
	out := map[string][]int{}
	if len(recs) == 0 {
		return out
	}
	join, _ := s.loadRolloutJoin(ctx, acct, time.Now(), recordFleets(recs))
	type declaration struct {
		sizes []int
		known bool
	}
	read := map[string]declaration{"": {known: true}} // build -> what it declares
	for _, rec := range recs {
		builds := join.reportedBuilds(rec.Host, acct, app)
		known, union := len(builds) > 0, []int{}
		for _, build := range builds {
			d, ok := read[build]
			if !ok {
				m, err := release.GetManifest(ctx, s.cfg.Releases, acct, app, build)
				if err != nil {
					log.Printf("console: api assets status %s/%s: build %s: %v, so its image sizes are unknown", acct, app, build, err)
				} else if d.known = true; m.Assets != nil {
					d.sizes = m.Assets.Sizes
				}
				read[build] = d
			}
			known = known && d.known
			union = append(union, d.sizes...)
		}
		if known {
			slices.Sort(union)
			out[rec.Host] = slices.Compact(union)
		}
	}
	return out
}

// homeAssets reads the edges files and answers host -> the assets block of
// the entry an edge dials for it, nil when that entry publishes none. The
// election is edgesfile.ElectHomesForEveryReader: the edge's own election
// (its HomeBeats and its Reader.Dial), made for an edge that dials public
// addresses only and for an edge on each region network the files publish,
// with region HA on. The console is no edge and has no reader context of
// its own, so a host those readers disagree on is split: it has no single
// home to report, and its published columns are unknown. A box no edge can
// dial never wins, however high its stamp (#396). The winner's block is
// taken whole, its absence included, so a losing box's newer block is
// never reported as the home's.
//
// known is false when the answer cannot be trusted for any host: no store,
// a listing that failed, a file under the prefix that could not be read or
// parsed (the snapshot is not Complete), or a host entry that does not
// decode. An edge decodes each file whole, so one bad entry costs it the
// whole file, whose previous parse it carries forward; the console has
// none to carry, and the unread file may hold the winning entry for any
// host.
func (s *Server) homeAssets(ctx context.Context, acct, app string) (blocks map[string]*edgesfile.HostAssets, split map[string]bool, known bool) {
	if s.cfg.Releases == nil {
		return nil, nil, false
	}
	snap, err := readEdgesSnapshot(ctx, s.cfg.Releases)
	if err != nil {
		log.Printf("console: api assets status %s/%s: could not list %s: %v", acct, app, edgesfile.Prefix, err)
		return nil, nil, false
	}
	if !snap.Complete {
		log.Printf("console: api assets status %s/%s: an edges file under %s could not be read, so every published column is unknown", acct, app, edgesfile.Prefix)
		return nil, nil, false
	}
	won, split, err := edgesfile.ElectHomesForEveryReader(snap.Files)
	if err != nil {
		log.Printf("console: api assets status %s/%s: %v, so every published column is unknown", acct, app, err)
		return nil, nil, false
	}
	blocks = make(map[string]*edgesfile.HostAssets, len(won))
	for host, e := range won {
		blocks[host] = e.Assets
	}
	return blocks, split, true
}
