// boxes.go: managed private instances (2026-08-12-private-instances-design.md,
// Task 10) — the console-side heart that spends the operator's money to rent
// dedicated cloud boxes on a member's behalf. Everything here is a SYNC,
// idempotent walk repaired by RE-RUN, never by a background reconciler
// (objstore §5 pattern): every step tolerates its own prior partial success,
// so a walk that died halfway completes cleanly on the next identical request.
//
// Two provisioners: the fleet's cloud instances + IAM ride s.cfg.Compute
// (compute.Provisioner), and the fleet's DATA bucket rides s.cfg.StoreProvisioner
// (the same objstore seam a tenant store uses — a managed fleet's bucket is
// created, hardened and reaped through it). The catalog (release.ReadCatalog)
// is the priced menu a member must choose from; its row's rate is captured
// onto the box record at provision time so a later catalog edit never silently
// reprices a running box (spec §4).
package console

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// maxBoxesPerRequest bounds one create call regardless of quota — a belt to the
// quota gate's braces, so an absurd count can never spin the per-box loop into
// a denial of service against the cloud API.
const maxBoxesPerRequest = 16

// boxParkTTL is how long a fleet's data bucket is PARKED after its last box is
// removed before the retention reap may delete it (spec: rm parks, never
// deletes). 720h = 30 days: a window for a member to notice, and to pull data
// back off, before it is gone.
const boxParkTTL = 720 * time.Hour

// fleetRetire is the park marker written to fleets/<fleet>/retire.json on box
// rm: the moment the fleet was parked, the moment the reap may take it, and the
// cloud region the reap's defensive ListBoxes sweep must check (a fleet's data
// bucket and IAM role are region-agnostic, but its instances are not — the
// region is recorded from the box being removed).
type fleetRetire struct {
	ParkedAt  time.Time `json:"parked_at"`
	ReapAfter time.Time `json:"reap_after"`
	Region    string    `json:"region,omitempty"`
}

// boxMirror is the additive, token-FREE info object mirrored to
// fleets/<fleet>/boxes/<label>.json in the DEPLOYMENT bucket (s.cfg.Releases) —
// NOT the fleet's own data bucket. The box reaches its own copy through the
// tunnel-fronted, prefix-scoped store the same way it writes its heartbeats
// under fleets/<fleet>/ (CARLOS_STATUS_PREFIX). Never the token, and never the
// price — this is the box looking at itself, not the ledger.
type boxMirror struct {
	Provider      string    `json:"provider"`
	Region        string    `json:"region"`
	InstanceType  string    `json:"instance_type"`
	ProvisionedAt time.Time `json:"provisioned_at"`
}

func fleetRetireKey(fleet string) string { return "fleets/" + fleet + "/retire.json" }
func boxMirrorKey(fleet, label string) string {
	return "fleets/" + fleet + "/boxes/" + label + ".json"
}

// boxDataBucket is the deterministic data-bucket name for a fleet:
// <CARLOS_COMPUTE_BUCKET_PREFIX>-<fleet>. Deterministic (no state file) so the
// create walk, the reap and any re-run all name the same bucket.
func (s *Server) boxDataBucket(fleet string) string {
	return s.cfg.ComputeBucketPrefix + "-" + fleet
}

// boxView is one row of the `carlos boxes ls` / create response — never a
// token, never a hash.
type boxView struct {
	Fleet         string  `json:"fleet"`
	Label         string  `json:"label"`
	Provider      string  `json:"provider"`
	Region        string  `json:"region"`
	InstanceType  string  `json:"instance_type"`
	CloudID       string  `json:"cloud_id"`
	HourlyUSD     float64 `json:"hourly_usd"`
	ProvisionedAt string  `json:"provisioned_at"`
	// Terminated and TerminatedAt are set only for a box that has been removed
	// (ls shows history); Age is the heartbeat freshness for a live box, "" when
	// no heartbeat has joined.
	Terminated   bool   `json:"terminated,omitempty"`
	TerminatedAt string `json:"terminated_at,omitempty"`
	HeartbeatAge string `json:"heartbeat_age,omitempty"`
}

func rentedBoxView(b RentedBox) boxView {
	v := boxView{
		Fleet:         b.Fleet,
		Label:         b.Label,
		Provider:      b.Provider,
		Region:        b.Region,
		InstanceType:  b.InstanceType,
		CloudID:       b.CloudID,
		HourlyUSD:     b.HourlyUSD,
		ProvisionedAt: b.ProvisionedAt.UTC().Format(time.RFC3339),
	}
	if b.TerminatedAt != nil {
		v.Terminated = true
		v.TerminatedAt = b.TerminatedAt.UTC().Format(time.RFC3339)
	}
	return v
}

// findCatalogRow answers the priced row for (provider, region, instanceType),
// provider defaulting to "aws" (v1's only provider). The (provider, region,
// instance_type) triple is unique across the catalog (ValidateCatalogRows), so
// the first match is THE match.
func findCatalogRow(cat *release.Catalog, region, instanceType string) (release.CatalogRow, bool) {
	for _, row := range cat.Rows {
		if row.Provider == "aws" && row.Region == region && row.InstanceType == instanceType {
			return row, true
		}
	}
	return release.CatalogRow{}, false
}

// boxCreateOutcome is what a create walk produced — the boxes now live,
// whether freshly launched this call or completed from a prior half-run.
type boxCreateOutcome struct {
	Provisioned []RentedBox
}

// provisionBoxes is THE managed-box create walk — the single implementation
// both the CLI API door (handleAPIBoxCreate) and Task 12's console rent flow
// call, so the ordering discipline lives in exactly one place. The caller owns
// authentication, the write limiter and how the outcome is rendered; this owns
// the walk, its audit lines and the serial bump.
//
// Return is a translation contract like placeAppTarget's: (outcome, 0, "")
// landed; a non-zero status with a MESSAGE is an ordinary refusal the caller
// renders in its own idiom; a non-zero status with an EMPTY message is exactly
// http.StatusNotFound, the cross-account fleet refusal — the caller answers a
// byte-identical http.NotFound so this door never becomes an oracle for which
// managed fleet names exist in another account.
//
// Walk order (each step idempotent): catalog lookup → quota gate →
// CreateManagedFleet → EnsureBucket(+hardening) → EnsureProfile → per box
// {mint token + AddFleetBox → buildBoxUserData → EnsureBox → CreateRentedBox →
// bucket mirror} → serial bump. Any error returns with the step named.
func (s *Server) provisionBoxes(ctx context.Context, acct *Account, addr, fleetName, region, instanceType string, count int) (*boxCreateOutcome, int, string) {
	if s.cfg.Compute == nil || s.cfg.StoreProvisioner == nil || s.cfg.Releases == nil {
		return nil, http.StatusServiceUnavailable, "this deployment cannot rent managed boxes — no compute backend is configured"
	}
	if len(s.cfg.ReleasePub) == 0 {
		return nil, http.StatusServiceUnavailable, "this deployment has no release public key — a managed box cannot verify its own binary"
	}
	if !registry.ValidTunnelName(fleetName) {
		return nil, http.StatusBadRequest, "invalid fleet name — 1-32 characters of a-z, 0-9 and hyphen"
	}
	if count <= 0 {
		count = 1
	}
	if count > maxBoxesPerRequest {
		return nil, http.StatusBadRequest, fmt.Sprintf("at most %d boxes per request", maxBoxesPerRequest)
	}

	// Serialize the WHOLE walk per account: the quota gate, the label choice
	// and the launches must be atomic against a concurrent second walk, or two
	// walks both spend against a stale active=0 read (see lockAccountBoxes).
	unlock := s.lockAccountBoxes(acct.Sqid)
	defer unlock()

	// --- catalog lookup -----------------------------------------------------
	cat, err := release.ReadCatalog(ctx, s.cfg.Releases, s.cfg.ReleasePub)
	if err != nil {
		log.Printf("console: boxes create %s: read catalog: %v", acct.Sqid, err)
		return nil, http.StatusBadGateway, "could not read the instance catalog — try again"
	}
	if cat == nil {
		return nil, http.StatusNotFound, "no instance catalog is configured for this deployment"
	}
	row, ok := findCatalogRow(cat, region, instanceType)
	if !ok {
		return nil, http.StatusNotFound, fmt.Sprintf("no catalog entry for %s/%s — pick a region and instance type from the catalog", region, instanceType)
	}

	// --- quota gate ---------------------------------------------------------
	active, err := s.store.ActiveBoxCount(acct.Sqid)
	if err != nil {
		log.Printf("console: boxes create %s: active count: %v", acct.Sqid, err)
		return nil, http.StatusInternalServerError, "could not check your box quota — try again"
	}
	quota := s.store.BoxQuota(acct.Sqid)
	if active+count > quota {
		return nil, http.StatusRequestEntityTooLarge, fmt.Sprintf(
			"box quota reached: %d of %d in use, %d requested — remove a box or ask an operator to raise your quota",
			active, quota, count)
	}

	// --- managed fleet (idempotent) ----------------------------------------
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		log.Printf("console: boxes create %s: open registry: %v", acct.Sqid, err)
		return nil, http.StatusInternalServerError, "could not reach the fleet registry"
	}
	bucket := s.boxDataBucket(fleetName)
	if err := reg.CreateManagedFleet(fleetName, acct.Sqid, bucket); err != nil {
		if !errors.Is(err, registry.ErrFleetExists) {
			log.Printf("console: boxes create %s: create fleet %s: %v", acct.Sqid, fleetName, err)
			return nil, http.StatusInternalServerError, "could not create the managed fleet — try again"
		}
		// The name exists. A re-run of THIS account's own managed fleet is
		// fine; anything else refuses.
		f, gerr := reg.GetFleet(fleetName)
		if gerr != nil || f == nil {
			log.Printf("console: boxes create %s: get fleet %s after conflict: %v", acct.Sqid, fleetName, gerr)
			return nil, http.StatusInternalServerError, "could not read the fleet — try again"
		}
		switch {
		case !f.Managed:
			// A bring-your-own fleet already holds the name. The fleets
			// namespace is a flat global oracle already (handleAPIFleetNew's
			// 409), so this honest refusal reveals nothing new.
			return nil, http.StatusConflict, "that fleet name is already a bring-your-own fleet — pick another name"
		case f.Account != acct.Sqid:
			// A managed fleet owned by someone else: byte-identical 404, never
			// a message that would confirm it exists in another account.
			return nil, http.StatusNotFound, ""
		}
		// Managed + same account: our own earlier run. Trust the recorded
		// bucket over the derived one in case an operator ever renamed a prefix.
		bucket = f.Bucket
	}

	// --- data bucket (+ hardening) -----------------------------------------
	bucketRegion, err := s.cfg.StoreProvisioner.EnsureBucket(ctx, bucket)
	if err != nil {
		log.Printf("console: boxes create %s/%s: ensure bucket: %v", acct.Sqid, fleetName, err)
		return nil, http.StatusBadGateway, "could not create the fleet's data bucket — try again"
	}

	// --- instance profile ---------------------------------------------------
	profile, err := s.cfg.Compute.EnsureProfile(ctx, fleetName, "arn:aws:s3:::"+bucket)
	if err != nil {
		log.Printf("console: boxes create %s/%s: ensure profile: %v", acct.Sqid, fleetName, err)
		return nil, http.StatusBadGateway, "could not create the fleet's instance profile — try again"
	}

	releasePub := base64.StdEncoding.EncodeToString(s.cfg.ReleasePub)
	// The tunnel URL a managed box dials is this deployment's public origin:
	// the edge fronts the console and dispatches the store door by path prefix
	// regardless of Host, so the origin is the one address the box needs and
	// the same value the BYO page tells a customer to use by hand.
	tunnelURL := s.cfg.Origin

	labels, err := s.chooseBoxLabels(reg, acct.Sqid, fleetName, count)
	if err != nil {
		log.Printf("console: boxes create %s/%s: choose labels: %v", acct.Sqid, fleetName, err)
		return nil, http.StatusInternalServerError, "could not allocate box labels — try again"
	}

	out := &boxCreateOutcome{}
	for _, label := range labels {
		// mint token + register the channel (idempotent: a detached row is
		// reactivated in place by AddFleetBox; an already-active row from a
		// prior half-run has its token rotated to this fresh one).
		plaintext, hash, err := mintFleetToken()
		if err != nil {
			log.Printf("console: boxes create %s/%s/%s: mint token: %v", acct.Sqid, fleetName, label, err)
			return out, http.StatusInternalServerError, "could not mint a box token — try again"
		}
		if err := reg.AddFleetBox(registry.FleetBox{Fleet: fleetName, Label: label, TokenHash: hash, Status: "active"}); err != nil {
			if !errors.Is(err, registry.ErrFleetBoxActive) {
				log.Printf("console: boxes create %s/%s/%s: add box: %v", acct.Sqid, fleetName, label, err)
				return out, http.StatusInternalServerError, "could not register the box — try again"
			}
			// Already active with no live product row (chooseBoxLabels only
			// targets labels without one) — a prior run's half-finish. Rotate
			// the stored hash to this run's fresh token and carry on.
			if err := reg.SetFleetBoxToken(fleetName, label, hash); err != nil {
				log.Printf("console: boxes create %s/%s/%s: rotate box token: %v", acct.Sqid, fleetName, label, err)
				return out, http.StatusInternalServerError, "could not register the box — try again"
			}
		}

		userData, err := buildBoxUserData(boxUserDataParams{
			Fleet:         fleetName,
			Label:         label,
			Token:         plaintext,
			TunnelURL:     tunnelURL,
			Bucket:        bucket,
			BucketRegion:  bucketRegion,
			ReleasePubKey: releasePub,
			StatusRegion:  row.Region,
		})
		if err != nil {
			// A rejected param is a wiring bug, not the member's — but it must
			// fail the call rather than launch a box with broken first-boot.
			log.Printf("console: boxes create %s/%s/%s: build user-data: %v", acct.Sqid, fleetName, label, err)
			return out, http.StatusInternalServerError, "could not build the box's first-boot script — check the deployment's compute configuration"
		}

		cloudID, err := s.cfg.Compute.EnsureBox(ctx, compute.BoxRequest{
			Fleet:        fleetName,
			Label:        label,
			Region:       row.Region,
			InstanceType: row.InstanceType,
			AMI:          row.AMI,
			RootGB:       row.RootGB,
			Profile:      profile,
			UserData:     userData,
		})
		if err != nil {
			log.Printf("console: boxes create %s/%s/%s: launch box: %v", acct.Sqid, fleetName, label, err)
			return out, http.StatusBadGateway, "could not launch the box — try again (re-running completes a partial launch)"
		}

		rb := RentedBox{
			Account:       acct.Sqid,
			Fleet:         fleetName,
			Label:         label,
			Provider:      row.Provider,
			Region:        row.Region,
			InstanceType:  row.InstanceType,
			CloudID:       cloudID,
			HourlyUSD:     row.HourlyUSD,
			ProvisionedAt: time.Now().UTC(),
		}
		if err := s.store.CreateRentedBox(rb); err != nil {
			log.Printf("console: boxes create %s/%s/%s: record box: %v", acct.Sqid, fleetName, label, err)
			return out, http.StatusInternalServerError, "could not record the box — try again"
		}
		// The bucket mirror and the serial bump are AFTER the commit point
		// (CreateRentedBox): they are advisory, so a failure here logs and the
		// box still counts as provisioned — never re-targeted on a re-run
		// (which would double-launch), since the live product row now exists.
		s.writeBoxMirror(ctx, fleetName, label, rb)
		s.audit(acct, fleetName, addr, "box-create",
			fmt.Sprintf("provisioned managed box %s/%s (%s in %s, $%.4f/hr) (cli)",
				fleetName, label, row.InstanceType, row.Region, row.HourlyUSD))
		out.Provisioned = append(out.Provisioned, rb)
	}
	s.bumpSerial(ctx)
	return out, 0, ""
}

// chooseBoxLabels picks `count` box labels for this request: the lowest-numbered
// b1, b2, … whose slot is not already held by a LIVE product row. A live row is
// the ONLY occupancy signal — a label with an active fleet_box but no live
// rented_box is a prior half-run this walk deliberately re-targets to complete
// (see provisionBoxes' AddFleetBox handling), and EnsureBox is idempotent, so
// re-hitting such a label launches nothing new.
func (s *Server) chooseBoxLabels(_ *registry.Registry, account, fleet string, count int) ([]string, error) {
	boxes, err := s.store.ListRentedBoxes(account)
	if err != nil {
		return nil, err
	}
	occupied := map[string]bool{}
	for _, b := range boxes {
		if b.Fleet == fleet && b.TerminatedAt == nil {
			occupied[b.Label] = true
		}
	}
	var labels []string
	for n := 1; len(labels) < count; n++ {
		l := "b" + strconv.Itoa(n)
		if !occupied[l] {
			labels = append(labels, l)
		}
	}
	return labels, nil
}

// writeBoxMirror writes the token-free info object for a box. Advisory: a
// failure logs and does not fail the walk (the box is already provisioned and
// recorded; the mirror is only the box's own view of itself).
func (s *Server) writeBoxMirror(ctx context.Context, fleet, label string, b RentedBox) {
	body, err := json.Marshal(boxMirror{
		Provider:      b.Provider,
		Region:        b.Region,
		InstanceType:  b.InstanceType,
		ProvisionedAt: b.ProvisionedAt.UTC(),
	})
	if err != nil {
		log.Printf("console: box mirror %s/%s: marshal: %v", fleet, label, err)
		return
	}
	key := boxMirrorKey(fleet, label)
	_, etag, err := s.cfg.Releases.Get(ctx, key)
	if err != nil {
		etag = "" // absent (or unreadable — a create-only write then just fails, logged)
	}
	if _, err := s.cfg.Releases.Put(ctx, key, body, etag); err != nil {
		log.Printf("console: box mirror %s/%s: write: %v", fleet, label, err)
	}
}

// writeRetireMarker parks the fleet's data bucket: records parked_at (now),
// reap_after (now + boxParkTTL) and the region the reap sweep must check.
// Create-or-replace so a later rm resets the clock; advisory (soft on failure)
// — the box is already terminated, and a failed marker only means the reap does
// not run yet, never a live box left billing.
func (s *Server) writeRetireMarker(ctx context.Context, fleet, region string, now time.Time) {
	body, err := json.Marshal(fleetRetire{ParkedAt: now.UTC(), ReapAfter: now.UTC().Add(boxParkTTL), Region: region})
	if err != nil {
		log.Printf("console: retire marker %s: marshal: %v", fleet, err)
		return
	}
	key := fleetRetireKey(fleet)
	_, etag, err := s.cfg.Releases.Get(ctx, key)
	if err != nil {
		etag = ""
	}
	if _, err := s.cfg.Releases.Put(ctx, key, body, etag); err != nil {
		log.Printf("console: retire marker %s: write: %v", fleet, err)
	}
}

// readRetireMarker reads a fleet's park marker, or (nil, nil) when the fleet is
// not parked at all.
func (s *Server) readRetireMarker(ctx context.Context, fleet string) (*fleetRetire, error) {
	raw, _, err := s.cfg.Releases.Get(ctx, fleetRetireKey(fleet))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var fr fleetRetire
	if jerr := json.Unmarshal(raw, &fr); jerr != nil {
		return nil, jerr
	}
	return &fr, nil
}

// deleteFleetPrefix best-effort removes every object under fleets/<fleet>/ in
// the deployment bucket (the marker, box mirrors, heartbeats). Soft throughout:
// each failure logs and the sweep continues, since the fleet's role and data
// bucket are already gone by the time this runs.
func (s *Server) deleteFleetPrefix(ctx context.Context, fleet string) {
	prefix := "fleets/" + fleet + "/"
	keys, err := s.cfg.Releases.List(ctx, prefix)
	if err != nil {
		log.Printf("console: reap fleets: list %s: %v", prefix, err)
		return
	}
	for _, key := range keys {
		if err := s.cfg.Releases.Delete(ctx, key); err != nil {
			log.Printf("console: reap fleets: delete %s: %v", key, err)
		}
	}
}

// ---- doors ------------------------------------------------------------------

// handleAPIBoxCreate answers `carlos boxes create`: the bearer-authenticated
// door onto provisionBoxes. Gate is the fleet family's exactly — apiAccount's
// byte-identical account 404, then the write budget — with the walk's own
// (status, message) translated onto this API's refusal shapes.
func (s *Server) handleAPIBoxCreate(w http.ResponseWriter, r *http.Request) {
	addr, acct, ok := s.apiAccount(w, r)
	if !ok {
		return
	}
	if !s.cli.write.allow(addr, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests — wait a minute and try again")
		return
	}
	var req struct {
		Fleet        string `json:"fleet"`
		Region       string `json:"region"`
		InstanceType string `json:"instance_type"`
		Count        int    `json:"count"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	out, statusCode, msg := s.provisionBoxes(r.Context(), acct, addr,
		strings.TrimSpace(req.Fleet), strings.TrimSpace(req.Region), strings.TrimSpace(req.InstanceType), req.Count)
	switch {
	case statusCode == http.StatusNotFound && msg == "":
		http.NotFound(w, r)
		return
	case statusCode != 0:
		jsonError(w, statusCode, msg)
		return
	}
	views := make([]boxView, 0, len(out.Provisioned))
	for _, b := range out.Provisioned {
		views = append(views, rentedBoxView(b))
	}
	writeJSON(w, http.StatusOK, map[string]any{"boxes": views})
}

// handleAPIBoxList answers `carlos boxes ls`: every box the caller's account
// holds (live and terminated), each with its heartbeat age when a fresh one has
// joined — never a token.
func (s *Server) handleAPIBoxList(w http.ResponseWriter, r *http.Request) {
	_, acct, ok := s.apiAccount(w, r)
	if !ok {
		return
	}
	boxes, err := s.store.ListRentedBoxes(acct.Sqid)
	if err != nil {
		log.Printf("console: boxes ls %s: %v", acct.Sqid, err)
		jsonError(w, http.StatusInternalServerError, "could not list your boxes")
		return
	}
	ages := s.boxHeartbeatAges(r.Context(), boxes)
	views := make([]boxView, 0, len(boxes))
	for _, b := range boxes {
		v := rentedBoxView(b)
		if b.TerminatedAt == nil {
			v.HeartbeatAge = ages[b.Fleet+"/"+b.Label]
		}
		views = append(views, v)
	}
	writeJSON(w, http.StatusOK, map[string]any{"boxes": views})
}

// boxHeartbeatAges reads each involved fleet's heartbeats once (through the
// same fleets/<fleet>/ prefix a real box writes under) and answers a
// "fleet/label" -> human age map for the FRESH ones. Best-effort: a read
// failure or a console with no bucket simply yields no ages, never an error —
// ls degrades to rows without freshness, exactly the fleet page's posture.
func (s *Server) boxHeartbeatAges(ctx context.Context, boxes []RentedBox) map[string]string {
	out := map[string]string{}
	if s.cfg.Releases == nil {
		return out
	}
	now := time.Now()
	seen := map[string]bool{}
	for _, b := range boxes {
		if b.TerminatedAt != nil || seen[b.Fleet] {
			continue
		}
		seen[b.Fleet] = true
		hbs, err := status.LoadBoxes(ctx, release.NewPrefixStore(s.cfg.Releases, "fleets/"+b.Fleet+"/"))
		if err != nil {
			log.Printf("console: boxes ls: heartbeats for %s: %v", b.Fleet, err)
			continue
		}
		for _, hb := range hbs {
			if hb.GeneratedAt.IsZero() {
				continue
			}
			out[b.Fleet+"/"+hb.Label] = humanAge(now.Sub(hb.GeneratedAt))
		}
	}
	return out
}

// handleAPIBoxRm answers `carlos boxes rm`: terminate one managed box and park
// its fleet's data bucket. Placement first — the box is refused while any of
// the account's routes still place an app on this fleet, and the refusal names
// the blocking hosts so the member knows exactly what to move first.
func (s *Server) handleAPIBoxRm(w http.ResponseWriter, r *http.Request) {
	addr, acct, fleet, reg, ok := s.apiFleet(w, r)
	if !ok {
		return
	}
	// This door is managed boxes only. A BYO fleet's boxes are the customer's
	// own metal (fleets.go's detach is theirs); refusal is byte-identical to
	// apiFleet's own unknown/foreign 404, so a managed fleet is
	// indistinguishable from one that does not exist to a non-owner.
	if !fleet.Managed {
		http.NotFound(w, r)
		return
	}
	if s.cfg.Compute == nil {
		jsonError(w, http.StatusServiceUnavailable, "this deployment cannot manage boxes — no compute backend is configured")
		return
	}
	if !s.cli.write.allow(addr, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests — wait a minute and try again")
		return
	}
	label := r.PathValue("label")
	if !registry.ValidTunnelName(label) {
		jsonError(w, http.StatusNotFound, "no such box")
		return
	}

	// Placement gate FIRST: never terminate the metal an app is still placed on.
	routes, err := reg.List()
	if err != nil {
		log.Printf("console: boxes rm %s/%s: list routes: %v", acct.Sqid, fleet.Name, err)
		jsonError(w, http.StatusBadGateway, "could not check placement — try again")
		return
	}
	target := registry.PlacementTarget(fleet.Name)
	var blocking []string
	for _, rt := range routes {
		if rt.Account == acct.Sqid && rt.Region == target {
			blocking = append(blocking, rt.Host)
		}
	}
	if len(blocking) > 0 {
		sort.Strings(blocking)
		jsonError(w, http.StatusConflict,
			"apps are still placed on this fleet ("+strings.Join(blocking, ", ")+") — move them off it first with carlos apps place")
		return
	}

	fb, err := findFleetBox(reg, fleet.Name, label)
	if err != nil {
		log.Printf("console: boxes rm %s/%s/%s: read box: %v", acct.Sqid, fleet.Name, label, err)
		jsonError(w, http.StatusInternalServerError, "could not read the box")
		return
	}
	boxes, err := s.store.ListRentedBoxes(acct.Sqid)
	if err != nil {
		log.Printf("console: boxes rm %s/%s: list rented: %v", acct.Sqid, fleet.Name, err)
		jsonError(w, http.StatusInternalServerError, "could not read the box")
		return
	}
	var live *RentedBox
	// region is what the retire marker records for the reap's defensive sweep:
	// the live box's region, or — if the box is already terminated — the last
	// recorded region for this (fleet, label).
	var region string
	for i := range boxes {
		if boxes[i].Fleet != fleet.Name || boxes[i].Label != label {
			continue
		}
		if region == "" {
			region = boxes[i].Region
		}
		if boxes[i].TerminatedAt == nil {
			live = &boxes[i]
			region = boxes[i].Region
			break
		}
	}
	if fb == nil && live == nil {
		jsonError(w, http.StatusNotFound, "no such box")
		return
	}

	// Terminate with the region AND fleet from the RECORD — the destructive
	// verb must be as sure of what it addresses as the launch was (compute's
	// TerminateBox identity check), and the fake never enforces an empty arg.
	if live != nil {
		if err := s.cfg.Compute.TerminateBox(r.Context(), fleet.Name, live.Region, live.CloudID); err != nil {
			log.Printf("console: boxes rm %s/%s/%s: terminate: %v", acct.Sqid, fleet.Name, label, err)
			jsonError(w, http.StatusBadGateway, "could not terminate the box — nothing was changed; try again")
			return
		}
		if err := s.store.MarkRentedBoxTerminated(fleet.Name, label, time.Now()); err != nil {
			log.Printf("console: boxes rm %s/%s/%s: mark terminated: %v", acct.Sqid, fleet.Name, label, err)
			jsonError(w, http.StatusInternalServerError, "the box was terminated but could not be recorded — re-run to reconcile")
			return
		}
	}
	if fb != nil {
		if err := reg.SetFleetBoxStatus(fleet.Name, label, "detached"); err != nil {
			log.Printf("console: boxes rm %s/%s/%s: detach: %v", acct.Sqid, fleet.Name, label, err)
			jsonError(w, http.StatusInternalServerError, "the box was terminated but its channel could not be detached — re-run to reconcile")
			return
		}
	}
	// Park the data bucket (advisory clock; soft on failure). now is captured
	// once so the marker's reap_after and the response's parked_until are the
	// same instant, not two clock reads that could straddle a second.
	now := time.Now()
	s.writeRetireMarker(r.Context(), fleet.Name, region, now)
	s.audit(acct, fleet.Name, addr, "box-rm", "removed managed box "+fleet.Name+"/"+label+" (cli)")
	s.bumpSerial(r.Context())
	// parked_until is `carlos boxes rm`'s SECOND fact (CLAUDE.md: the command
	// alone must complete the job) — terminate-now alone would leave a member
	// guessing when the data bucket actually goes away.
	writeJSON(w, http.StatusOK, map[string]any{
		"fleet":        fleet.Name,
		"label":        label,
		"terminated":   live != nil,
		"parked_until": now.Add(boxParkTTL).UTC().Format(time.RFC3339),
	})
}

// handleAPIBoxQuota answers the operator-only quota override door: set (or
// clear-to-default) one account's managed-box quota. Gate is the economics
// doors' exact shape — cliUser -> IsOperator -> a bare http.NotFound
// byte-identical with an unknown API route (role existence must never be
// probeable) — not apiAccount, because an operator raises quotas for accounts
// they are not themselves a member of. The account is resolved by SQID.
func (s *Server) handleAPIBoxQuota(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.cliUser(w, r)
	if !ok {
		return
	}
	isOp, err := s.store.IsOperator(addr)
	if err != nil {
		log.Printf("console: boxes quota: is-operator: %v", err)
		http.NotFound(w, r)
		return
	}
	if !isOp {
		http.NotFound(w, r)
		return
	}
	acct, err := s.store.AccountBySqid(r.PathValue("account"))
	if err != nil {
		log.Printf("console: boxes quota: resolve account: %v", err)
		http.NotFound(w, r)
		return
	}
	if acct == nil {
		http.NotFound(w, r)
		return
	}
	if !s.cli.write.allow(addr, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests — wait a minute and try again")
		return
	}
	var req struct {
		Quota int `json:"quota"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Quota < 0 {
		jsonError(w, http.StatusBadRequest, "quota must be zero or more")
		return
	}
	if err := s.store.SetBoxQuota(acct.Sqid, req.Quota); err != nil {
		log.Printf("console: boxes quota %s: %v", acct.Sqid, err)
		jsonError(w, http.StatusInternalServerError, "could not set the quota — try again")
		return
	}
	s.audit(acct, "", addr, "box-quota", fmt.Sprintf("set box quota to %d (cli)", req.Quota))
	writeJSON(w, http.StatusOK, map[string]any{"account": acct.Sqid, "quota": req.Quota})
}

// ---- retention reap ---------------------------------------------------------

// reapRetiredFleets deletes the data bucket and instance profile of every
// managed fleet that is parked, expired AND fully terminated — called from the
// hourly economics loop (StartEconomicsPass). "Fully terminated" is the load-
// bearing guard: a fleet with even one live box is NEVER reaped, whatever its
// marker says. After a successful reap the marker is deleted so the fleet is
// not re-processed every hour (the bucket delete is idempotent, but the profile
// delete and the log line are not free). Every fleet is independent — one
// fleet's reap failure logs and the loop moves on.
func (s *Server) reapRetiredFleets(ctx context.Context, now time.Time) error {
	if s.cfg.Releases == nil || s.cfg.Compute == nil || s.cfg.StoreProvisioner == nil {
		return nil // not a box-renting deployment
	}
	reg, err := s.openPassRegistry()
	if err != nil {
		return fmt.Errorf("console: reap fleets: %w", err)
	}
	fleets, err := reg.ListFleets()
	if err != nil {
		return fmt.Errorf("console: reap fleets: %w", err)
	}
	// Which fleets still hold a live box — one whole-fleet read, not one per
	// fleet.
	allBoxes, err := s.store.ListRentedBoxes("")
	if err != nil {
		return fmt.Errorf("console: reap fleets: %w", err)
	}
	liveByFleet := map[string]bool{}
	// regionByFleet is a fallback for a marker written before the region field
	// existed: any rented_box row for the fleet gives the region the defensive
	// sweep needs, terminated or not.
	regionByFleet := map[string]string{}
	for _, b := range allBoxes {
		if b.TerminatedAt == nil {
			liveByFleet[b.Fleet] = true
		}
		if regionByFleet[b.Fleet] == "" {
			regionByFleet[b.Fleet] = b.Region
		}
	}
	for _, f := range fleets {
		if !f.Managed {
			continue
		}
		marker, err := s.readRetireMarker(ctx, f.Name)
		if err != nil {
			log.Printf("console: reap fleets: read marker %s: %v", f.Name, err)
			continue
		}
		if marker == nil || now.Before(marker.ReapAfter) {
			continue // not parked, or not yet expired
		}
		if liveByFleet[f.Name] {
			continue // a live box we know about: never reaped
		}
		// Defensive sweep: a box that was launched but never recorded (a
		// CreateRentedBox that failed and was never re-run-repaired) is
		// invisible to liveByFleet above. Before deleting the fleet's role and
		// bucket, ask the cloud directly — and REFUSE the reap (leave the
		// marker for the next pass) if anything is still running there, rather
		// than stripping the role off a live, billing instance.
		region := marker.Region
		if region == "" {
			region = regionByFleet[f.Name]
		}
		if region == "" {
			log.Printf("console: reap fleets: %s has no known region for the safety sweep; leaving it parked", f.Name)
			continue
		}
		ids, err := s.cfg.Compute.ListBoxes(ctx, region, f.Name)
		if err != nil {
			log.Printf("console: reap fleets: %s: list boxes in %s: %v", f.Name, region, err)
			continue
		}
		if len(ids) > 0 {
			log.Printf("console: reap fleets: %s still has %d live instance(s) in %s (%v) unknown to the ledger — leaving it parked, terminating none", f.Name, len(ids), region, ids)
			continue
		}
		if err := s.cfg.StoreProvisioner.EmptyBucket(ctx, f.Bucket); err != nil {
			log.Printf("console: reap fleets: empty bucket %s (fleet %s): %v", f.Bucket, f.Name, err)
			continue
		}
		if err := s.cfg.StoreProvisioner.DeleteBucket(ctx, f.Bucket); err != nil {
			log.Printf("console: reap fleets: delete bucket %s (fleet %s): %v", f.Bucket, f.Name, err)
			continue
		}
		if err := s.cfg.Compute.DeleteProfile(ctx, f.Name); err != nil {
			log.Printf("console: reap fleets: delete profile %s: %v", f.Name, err)
			continue
		}
		// Best-effort: sweep the fleet's own objects out of the DEPLOYMENT
		// bucket — the box mirrors (fleets/<fleet>/boxes/<label>.json), the
		// heartbeats, and the marker itself. EmptyBucket above only cleared the
		// separate DATA bucket; these live under s.cfg.Releases. A failure here
		// logs and does not block the reap — the fleet's authority (role) and
		// data (bucket) are already gone, which is the part that matters.
		s.deleteFleetPrefix(ctx, f.Name)
		log.Printf("console: reaped retired fleet %s (bucket %s)", f.Name, f.Bucket)
	}
	return nil
}
