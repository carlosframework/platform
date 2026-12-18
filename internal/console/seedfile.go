// File seeds (#1139, fleet seeded create design §3): `carlos instances
// create --seed-file <db>` starts a new instance from an uploaded SQLite
// file. It rides the import door's two calls: begin is the create door
// with "import":{"kind":"file",...} in its body, and the upload is the
// import's streamed PUT. The seed has --from's states (reserving, ready,
// placed; aborted, rolled-back), not the import's swap, so a region file
// seed is --from-shaped everywhere except how its bytes arrive.
//
// This file holds the file seed's begin, its readiness rules (a region's,
// and a customer fleet's, slice 3) and the helpers the import door calls
// when it meets a file seed.

package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/regionlabel"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
	"github.com/carlosframework/platform/internal/status"
)

// seedFileReserveTTL is how long a file seed may stay reserving before the
// seeds sweep abandons it. It is the upload door's whole budget, derived
// from the deadlines themselves so the two cannot drift: an hour to read
// the body (importUploadReadDeadline), 30 minutes to check it
// (importCheckBudget) and 20 minutes to put it (seedUploadDeadline), plus a
// margin for the gap between begin, which stamps the seed's At, and the
// upload's start, the record reads and writes around them, and clock skew
// between consoles. A sweep inside it would abort an upload still in
// progress, and its put would then land as an orphan (plan G7).
//
// It does not bound the gap between begin and the upload's start: At is
// stamped at begin and never re-stamped, so a CLI that waits long before
// its PUT eats into the budget. That is fail-safe. The worst case is an
// upload the sweep aborts mid-flight: its publish CAS then finds the seed
// aborted and writes nothing, the put lands as an orphan the sweep
// deletes, and the member retries. No seed is ever placed from it.
const seedFileReserveTTL = importUploadReadDeadline + importCheckBudget + seedUploadDeadline + seedFileReserveMargin

// seedFileReserveMargin is seedFileReserveTTL's margin over the budget.
const seedFileReserveMargin = 20 * time.Minute

// createFileSeed is the file seed's begin, held like the import's so that
// every refusal reaches the caller after anything the door wrote has been
// put on its way out.
func (s *Server) createFileSeed(w http.ResponseWriter, r *http.Request, c seedCreate, imp seedImportReq) {
	held := &heldResponse{header: w.Header()}
	s.beginFileSeed(held, r, c, imp)
	held.flush(w, importFailed)
}

// beginFileSeed runs after the create door's own checks, seedOneDoorRefusal
// and seedCommonRefusal among them. It refuses a pool (FS-20) and an HA
// region (FS-16); a region record must be in this console's region
// (FS-15), as the import's must, because the snapshot goes to this
// console's data bucket. A fleet-placed record skips the region and
// data-bucket checks: its snapshot goes to the deployment bucket, which the
// fleet's box reads through the store door (fleet seeded create design
// §3.3), and its readiness is seedFleetReady's. Then the size and sha256,
// and private storage as the import does. The record is written reserving, kind file, with the
// sha256 and length the upload must match and no Replaces or VerifyHash,
// before any byte of the snapshot is stored (design §3.2). It answers 201
// with the record view.
//
// A failure after the record is written aborts the seed with the refusal
// as its reason, as --from's copy does. The box's rollback and the
// console's finish then free the hostname; nothing here deletes the record,
// because a box may already have minted a row for it.
func (s *Server) beginFileSeed(w http.ResponseWriter, r *http.Request, c seedCreate, imp seedImportReq) {
	ctx := r.Context()
	acct, app, host := c.acct, c.app, c.rec.Host
	fleet, onFleet := registry.FleetPlacement(c.rec.Region)
	if ref := fileSeedPlacementRefusal(c); ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	if s.refuseHASeed(w, &c.rec, seeds.KindFile) {
		return
	}
	if ref := s.seedStorageRefusal(seeds.KindFile, c.rec.Region); ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	if !onFleet && c.rec.Region != s.cfg.Region {
		jsonError(w, http.StatusConflict, fmt.Sprintf(fileSeedRegionCopy, s.dbRegionName(s.cfg.Region), host))
		return
	}
	checks, cancel := context.WithTimeout(ctx, instanceStoreTimeout)
	defer cancel()
	ready := func() *doorRefusal { return s.seedFileReady(checks, c.rec.Region) }
	if onFleet {
		ready = func() *doorRefusal { return s.seedFleetReady(checks, fleet) }
	}
	if ref := ready(); ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	// Replaces is the import's; a file seed swaps nothing, so it is not
	// read, and nothing of it is kept.
	if ref := seedSizeHashRefusal(imp); ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return
	}
	id, err := seeds.NewID()
	if err != nil {
		log.Printf("console: seed file %s: seed id: %v", host, err)
		jsonError(w, http.StatusBadGateway, importFailed)
		return
	}
	if c.m.PrivateStorage {
		// The store gates that write nothing, before the record (ruling
		// R3): their refusals leave nothing holding the host.
		if _, ok := s.instanceStorePreflight(ctx, w, acct, app); !ok {
			return
		}
		storeCtx, storeCancel := context.WithTimeout(ctx, instanceStoreTimeout)
		ref := s.seedStoreRefusal(storeCtx, c, id, importFailed)
		storeCancel()
		if ref != nil {
			jsonError(w, ref.Status, ref.Msg)
			return
		}
	}

	rec := c.rec
	rec.Seed = &provision.SeedSource{ID: id, Kind: seeds.KindFile, SHA256: imp.SHA256, Bytes: imp.Bytes,
		State: seeds.StateReserving, By: c.principal, At: time.Now().UTC()}
	if err := provision.EnsureAssetGen(&rec); err != nil {
		log.Printf("console: seed file %s: asset generation: %v", host, err)
		jsonError(w, http.StatusBadGateway, importFailed)
		return
	}
	// Not the request's cancellation: a client leaving now must not turn a
	// write that landed into an error.
	writeCtx, writeCancel := context.WithTimeout(context.WithoutCancel(ctx), instanceStoreTimeout)
	err = s.createSeedRecord(writeCtx, c.hold, c, rec)
	writeCancel()
	if err != nil {
		// A pending lifetime create's record, once recovery writes it, is a
		// reserving file seed, which the seeds sweep abandons.
		if ref, ok := lifetimeCreateRefusal(host, err, msgLifetimeUploadPending); ok {
			log.Printf("console: seed file %s: write the record: %v", host, err)
			writeDoorRefusalJSON(w, r, ref)
			return
		}
		if errors.Is(err, release.ErrCASConflict) {
			jsonError(w, http.StatusConflict, "instance "+host+" already exists")
			return
		}
		// The write may have landed all the same: abort it by its seed id,
		// which touches nothing if it did not.
		log.Printf("console: seed file %s: write the record: %v", host, err)
		s.abortFileSeed(ctx, acct.Sqid, app, host, id, importFailed, "a failed record write")
		jsonError(w, http.StatusBadGateway, importFailed)
		return
	}

	// From here every failure aborts the seed before the answer goes out.
	privateBucket := ""
	if c.m.PrivateStorage {
		// The refusal is held on its own, so that its sentence can be the
		// seed's reason too.
		inner := &heldResponse{header: w.Header()}
		storeRec, ok, err := s.instanceStoreProvisionFor(ctx, inner, acct, app, rec.Environment, c.principal, id)
		if !ok {
			switch {
			case errors.Is(err, errSeedStoreTaken):
				ref := seedStoreTakenRefusal(rec.Environment, app, storeRec, s.cfg.StoreDeployment)
				jsonError(inner, ref.Status, ref.Msg)
			case errors.Is(err, errSeedEnvironmentUnread):
				jsonError(inner, http.StatusBadGateway, importFailed)
			}
			s.abortFileSeed(ctx, acct.Sqid, app, host, id, inner.message(importFailed), "store provisioning")
			inner.flush(w, importFailed)
			return
		}
		privateBucket = storeBucketName(storeRec)
	}
	// The create door's re-check after its write (apiinstances.go): an app
	// created under the host's label since the door asked owns its apex.
	if c.siblingLabel != "" {
		if live, trashed, err := s.store.AppNameState(acct.ID, c.siblingLabel); err == nil && (live || trashed) {
			reason := seedSiblingApexReason(host, c.siblingLabel)
			s.abortFileSeed(ctx, acct.Sqid, app, host, id, reason, "a sibling app took the label")
			jsonError(w, http.StatusConflict, reason)
			return
		}
	}

	s.auditActivity(acct, app, c.principal, Activity{
		Action: "instance-seed", TargetType: "instance", Target: host, Message: c.message,
		Detail: fmt.Sprintf(fileSeedBeganAudit, host, imp.SHA256[:12], imp.Bytes),
	})
	viewCtx, viewCancel := context.WithTimeout(context.WithoutCancel(ctx), instanceStoreTimeout)
	defer viewCancel()
	out := s.publicRecordView(ctx, rec)
	out.PrivateStoreBucket = privateBucket
	out.RegionFrom = c.regionFrom
	// A fleet-placed record's Region is the fleet itself, as the ordinary
	// create answers it.
	if !onFleet {
		out.RegionName = s.placeOf(rec.Region, s.candsOrHome(viewCtx))
	}
	// The region's label (region labels §4), as every create answer has.
	out.RegionLabel = regionlabel.ForRecord(rec, s.regionHome(), s.regionNames()).Text
	writeJSON(w, http.StatusCreated, out)
}

// fileSeedPlacementRefusal is a file seed's placement rule. A customer
// fleet is admitted (slice 3; its readiness is seedFleetReady's). A pool has
// its own sentence (FS-20), since file seeds reach a fleet but not a pool.
// A demo, or a placement that is not a fleet, keeps seedPlacementRefusal's.
func fileSeedPlacementRefusal(c seedCreate) *doorRefusal {
	if _, fleet := registry.FleetPlacement(c.placed); c.rec.Demo != nil || c.placed != "" && !fleet {
		return seedPlacementRefusal(c)
	}
	if c.m.Pool != "" {
		return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(fileSeedPoolCopy, c.app)}
	}
	return nil
}

// seedDoorPlacementRefusal is the create door's early placement check for
// a seeded create in an HA region: imp is the body's import object, nil
// for --from.
func seedDoorPlacementRefusal(c seedCreate, imp *seedImportReq) *doorRefusal {
	if imp != nil && imp.Kind == seeds.KindFile {
		return fileSeedPlacementRefusal(c)
	}
	return seedPlacementRefusal(c)
}

// refuseHASeed is refuseHAImport for either seed the import door begins:
// a file seed's sentence is FS-16, an import's stays RHA-P1a-C2.
func (s *Server) refuseHASeed(w http.ResponseWriter, rec *provision.Record, kind string) bool {
	if kind != seeds.KindFile {
		return s.refuseHAImport(w, rec)
	}
	if rec.HA || s.haRegion(rec.Region) {
		jsonError(w, http.StatusConflict, fmt.Sprintf(fileSeedHACopy, s.offlineName(rec.Region)))
		return true
	}
	return false
}

// seedStorageRefusal is the one answer to "can this console store this
// seed's snapshot" (plan R2-2), asked by begin and by the upload alike so
// the two never disagree, and nothing else checks storage. placement is
// the record's Region column. An import and a region file seed need this
// console's data bucket and the hibernation bucket its replicas live in;
// the refusal is the import's, byte for byte (seedNoDataRefusal). A fleet
// file seed needs the deployment bucket and nothing regional: its snapshot
// goes there (seedSnapshotTarget), and its replica is the fleet's own.
func (s *Server) seedStorageRefusal(kind, placement string) *doorRefusal {
	if _, fleet := registry.FleetPlacement(placement); fleet && kind == seeds.KindFile {
		// Defensive only, and unreachable today: every door that reaches
		// here has passed instanceGate, which already refuses a console
		// with no deployment bucket (apiinstances.go). The import's
		// sentence stands in rather than new copy.
		if s.cfg.Releases == nil {
			return seedNoDataRefusal()
		}
		return nil
	}
	if s.cfg.SeedData == nil || s.cfg.HibernateBucket == "" {
		return seedNoDataRefusal()
	}
	return nil
}

// seedSnapshotTarget is where rec's seed snapshot lives: a fleet file
// seed's in the deployment bucket at seeds.FleetSnapshotKey, which the
// fleet's box reads through the store door (fleet seeded create design
// §3.3); every other seed's in this console's data bucket at
// seeds.SnapshotKey. The key is built from the record's own values, never
// from a request (seeds.Check has passed on them).
func (s *Server) seedSnapshotTarget(rec *provision.Record) (release.Store, string) {
	if seedOnFleet(rec) {
		return s.cfg.Releases, seeds.FleetSnapshotKey(rec.Account, rec.App, rec.Host, rec.Seed.ID)
	}
	return s.cfg.SeedData, seeds.SnapshotKey(rec.Host, rec.Seed.ID)
}

// seedOnFleet reports a fleet file seed: a file seed whose record is
// placed on a customer fleet.
func seedOnFleet(rec *provision.Record) bool {
	_, fleet := registry.FleetPlacement(rec.Region)
	return fleet && rec.Seed != nil && rec.Seed.Kind == seeds.KindFile
}

// seedFileReady is seedRegionReady with the file protocol: the published
// floor's Min must be at least seeds.FileSeedProtocol (FS-25), and every
// box in the region must report at least max(FileSeedProtocol, floor.Min).
// There is no one-box rule: a region file seed is --from-shaped, placed by
// whichever box wakes it, with no swap and no journal (plan R1-3).
func (s *Server) seedFileReady(ctx context.Context, region string) *doorRefusal {
	return s.seedRegionReadyForEdges(ctx, region, false, &seedProtocolRule{min: seeds.FileSeedProtocol, belowFloor: fileSeedFloorCopy}, nil)
}

// seedUploadReady is the upload's readiness re-check, by the seed's kind:
// an import keeps its one-box rule, a file seed asks seedFileReady, or on a
// fleet seedFleetReady, as its begin did.
func (s *Server) seedUploadReady(ctx context.Context, rec *provision.Record) *doorRefusal {
	if rec.Seed != nil && rec.Seed.Kind == seeds.KindFile {
		if fleet, ok := registry.FleetPlacement(rec.Region); ok {
			return s.seedFleetReady(ctx, fleet)
		}
		return s.seedFileReady(ctx, rec.Region)
	}
	return s.seedRegionReady(ctx, rec.Region, true)
}

// seedTakesUpload reports a seed the import door's PUT is for: an import,
// or a file seed.
func seedTakesUpload(seed *provision.SeedSource) bool {
	return seed.Import() || (seed != nil && seed.Kind == seeds.KindFile)
}

// seedSizeHashRefusal is the size and hash half of importShapeRefusal: the
// whole of a file seed's shape.
func seedSizeHashRefusal(imp seedImportReq) *doorRefusal {
	switch {
	case imp.Bytes <= 0:
		return &doorRefusal{Status: http.StatusBadRequest, Msg: importSizeRule}
	case imp.Bytes > seedMaxBytes:
		return &doorRefusal{Status: http.StatusRequestEntityTooLarge, Msg: importSizeRule}
	case !sha256Hex.MatchString(imp.SHA256):
		return &doorRefusal{Status: http.StatusBadRequest, Msg: "sha256 must be 64 lowercase hex characters"}
	}
	return nil
}

// abortFileSeed moves file seed id to aborted with reason, but only while
// it is still reserving (provision.SeedAbortFileUploadBecause): a seed
// that has moved on, by its upload landing, the sweep, or a delete, is
// never touched. The record CAS is the guard; the import door takes no
// record lock. A write that lands bumps the serial, so the box rolls back
// its part and the console's finish frees the hostname. A failure is
// logged, never answered: the caller's answer does not change.
func (s *Server) abortFileSeed(ctx context.Context, sqid, app, host, id, reason, why string) {
	actx, cancel := context.WithTimeout(context.WithoutCancel(ctx), instanceStoreTimeout)
	defer cancel()
	_, err := provision.SetRecordSeed(actx, s.cfg.Releases, sqid, app, host, provision.SeedAbortFileUploadBecause(id, reason))
	switch {
	case errors.Is(err, provision.ErrSeedConflict), errors.Is(err, os.ErrNotExist):
		log.Printf("console: seed file %s: seed %s moved on before its %s was recorded; not aborted: %v", host, id, why, err)
		return
	case err != nil:
		log.Printf("console: seed file %s: abort seed %s after %s: %v", host, id, why, err)
		return
	}
	s.bumpSerial(actx)
}

// fileSeedUnreadied reports a file seed the delete door must not drop
// outright: reserving (its upload not landed), aborted or rolled-back; and
// on a customer fleet, ready too (plan D9): a fleet file seed's hostname is
// released only after its box proves nothing of it is left (design §3.6),
// so nothing before placement may take the ordinary delete.
func fileSeedUnreadied(rec *provision.Record) bool {
	seed := rec.Seed
	if seed == nil || seed.Kind != seeds.KindFile {
		return false
	}
	switch seed.State {
	case seeds.StateReserving, seeds.StateAborted, seeds.StateRolledBack:
		return true
	case seeds.StateReady:
		return seedOnFleet(rec)
	}
	return false
}

// fileSeedDeleteRule is the delete door's answer to a file seed that never
// became ready (plan D9's region case, pulled forward at the slice 1
// review), or on a customer fleet never placed (slice 3). The ordinary
// delete would drop the record without the box's rollback or the
// console's finish, stranding the private store the begin made, so the
// next --seed-file on the host would meet the store-taken refusal; and on
// a fleet it would release a hostname nothing has proved free. So:
//
//   - reserving (and on a fleet, ready): aborted, the serial bumped, and
//     202 with FS-13. A region seed's abort acts only while it is still
//     reserving (SeedAbortFileUploadBecause); a fleet seed's from either
//     state (SeedAbort).
//   - aborted, on a region (by this door, the sweep or a failed upload):
//     202 with FS-13 again, writing nothing; the box has its rollback still
//     to do.
//   - aborted, on a fleet, whatever its reason (plan R1-5): 409, writing
//     nothing. Only the fleet's box can release the hostname, by reporting
//     rolledback to the seeds door once it has proved the seed gone; until
//     then the answer says why it is held (fleetSeedHeldSentence).
//   - rolled-back: the console's finish (store, snapshot, replica, then
//     the record), answered as a finished delete.
//
// The record holds the hostname until the finish deletes it. A region
// ready or a placed file seed is not here: it takes the ordinary delete,
// exactly as a --from seed in those states does.
//
// An abort CAS that finds the seed moved on (its upload landed, the sweep
// got there) decides once more from a fresh read when again allows, else
// answers SD-N60.
func (s *Server) fileSeedDeleteRule(w http.ResponseWriter, r *http.Request, h signinHold, acct *Account, app, host string, rec *provision.Record, again bool) (answered, finished bool) {
	seed, onFleet := rec.Seed, seedOnFleet(rec)
	if s.cfg.HostClaim {
		// No finish runs on a claim console, so nothing there may abort a
		// seed whose finish frees the host; no seed door begins one there.
		ref := seedClaimConsoleRefusal()
		jsonError(w, ref.Status, ref.Msg)
		return true, false
	}
	aborting := map[string]string{"state": "aborting", "message": fmt.Sprintf(fileSeedDeletingCopy, host)}
	switch seed.State {
	case seeds.StateAborted:
		if onFleet {
			jsonError(w, http.StatusConflict, fleetSeedHeldSentence(host, seed))
			return true, false
		}
		writeJSON(w, http.StatusAccepted, aborting)
		return true, false
	case seeds.StateRolledBack:
		if err := s.finishImport(r, h, acct.Sqid, app, host, seed.ID); err != nil {
			return s.deleteRefused(w, acct.Sqid, app, host, fmt.Errorf("finish file seed %s: %w", seed.ID, err))
		}
		return true, true
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), instanceStoreTimeout)
	defer cancel()
	abort := provision.SeedAbortFileUploadBecause(seed.ID, "")
	if onFleet {
		abort = provision.SeedAbort(seed.ID)
	}
	_, err := provision.SetRecordSeed(ctx, s.cfg.Releases, acct.Sqid, app, host, abort)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return true, true // gone already: the delete's idempotent answer
	case lostTransition(err) && again:
		return s.importDeleteRule(w, r, h, acct, app, host, false)
	case lostTransition(err):
		s.importTransitionFailure(w, app, host, err) // SD-N60
		return true, false
	case err != nil:
		return s.deleteRefused(w, acct.Sqid, app, host, fmt.Errorf("abort file seed %s: %w", seed.ID, err))
	}
	s.bumpSerial(ctx)
	if p, ok := principalFrom(r.Context()); ok {
		s.auditActivity(acct, app, auditActor(p, acct), Activity{
			Action: "instance-delete", TargetType: "instance", Target: host,
			// Already checked by the delete door (checkedActivityMessage).
			Message: strings.TrimSpace(r.Header.Get(activityMessageHeader)),
			Detail:  "delete of instance " + host + " accepted, its seed file aborted (cli)" + teamAuditSuffix(teamOf(r)),
		})
	}
	writeJSON(w, http.StatusAccepted, aborting)
	return true, false
}

// seedFleetReady is the fleet file seed's readiness (fleet seeded create
// design §3.4), asked by begin and by the upload's re-check alike. nil
// means go ahead. In order:
//
//   - a claim-enabled console refuses first (plan R3-1), before any fleet
//     check, as seedRegionReadyForEdges does: such a console neither sweeps
//     nor finishes a seed, so it must never admit one;
//   - the seeds floor is published and usable, with Min at least
//     seeds.FleetFileSeedProtocol (FS-25);
//   - the fleet has exactly one active box (decision D8): a file seed's
//     record is created unlabelled, before fleet labelling, so one box must
//     be its owner (FS-21); none is unconfirmed (FS-22);
//   - the fleet's heartbeats read whole, and the box's is fresh and carries
//     Metrics, Layout and SeedsFloor, once (FS-22, a 503, the box logged);
//   - the box's seeds floor is the region check's rule (seedfloor.go):
//     protocol at least max(FleetFileSeedProtocol, floor.Min), the floor's
//     min_release armed, carlos.prev none or vouched for it, and the root
//     floor guard not refusing (FS-23);
//   - no claim control on the box (FS-24);
//   - the box runs nested (FS-26; a flat box is refused, decision D13).
//
// Every missing, zero or unreadable fact is not ready. A box with an old
// heartbeat (no seeds_floor) never reads as ready.
func (s *Server) seedFleetReady(ctx context.Context, fleet string) *doorRefusal {
	if s.cfg.HostClaim {
		return seedClaimConsoleRefusal()
	}
	floor, ref := s.publishedSeedsFloor(ctx)
	if ref != nil {
		return ref
	}
	if floor.Min < seeds.FleetFileSeedProtocol {
		return &doorRefusal{Status: http.StatusConflict, Msg: fileSeedFloorCopy}
	}
	unconfirmed := &doorRefusal{Status: http.StatusServiceUnavailable, Msg: fmt.Sprintf(fileSeedFleetUnconfirmedCopy, fleet)}
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		log.Printf("console: seed file readiness: fleet %s: registry: %v", fleet, err)
		return unconfirmed
	}
	regBoxes, err := reg.ListFleetBoxes(fleet)
	if err != nil {
		log.Printf("console: seed file readiness: fleet %s: list its boxes: %v", fleet, err)
		return unconfirmed
	}
	var active []string
	for _, b := range regBoxes {
		if b.Status == "active" {
			active = append(active, b.Label)
		}
	}
	switch {
	case len(active) == 0:
		log.Printf("console: seed file readiness: fleet %s has no active box", fleet)
		return unconfirmed
	case len(active) > 1:
		return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(fileSeedFleetBoxesCopy, fleet)}
	}
	label := active[0]
	beats, complete, err := status.LoadBoxesComplete(ctx, release.NewPrefixStore(s.cfg.Releases, "fleets/"+fleet+"/"))
	if err != nil || !complete {
		log.Printf("console: seed file readiness: fleet %s: heartbeats complete %v: %v", fleet, complete, err)
		return unconfirmed
	}
	var b status.Box
	seen := 0
	for _, hb := range beats {
		if hb.Label == label {
			b, seen = hb, seen+1
		}
	}
	why := ""
	switch {
	case seen == 0:
		why = "no heartbeat"
	case seen > 1:
		why = "more than one heartbeat with this label"
	case status.BoxStale(b, time.Now(), status.SnapshotPeriod):
		why = "stale heartbeat, generated " + b.GeneratedAt.UTC().Format(time.RFC3339)
	case b.Metrics == nil || b.Metrics.Layout == nil:
		why = "no layout report"
	case b.Metrics.SeedsFloor == nil:
		why = "no seeds floor report"
	}
	if why != "" {
		log.Printf("console: seed file readiness: box %q in fleet %s is unconfirmed: %s", label, fleet, why)
		return unconfirmed
	}
	f := b.Metrics.SeedsFloor
	prevOK := b.Metrics.PrevRelease == "none" || f.PrevAllowedFor == floor.MinRelease
	rootRefused := (f.MovesFloorState != "" || f.MovesFloorGeneration != 0 || f.FloorState != "" || f.FloorGeneration != 0) &&
		(f.FloorState != "accepted" || f.FloorGeneration == 0)
	switch {
	case f.Protocol < max(seeds.FleetFileSeedProtocol, floor.Min) || rootRefused || f.MinRelease != floor.MinRelease || !prevOK:
		return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(fileSeedFleetBelowFloorCopy, label, fleet)}
	case b.Metrics.HostClaimEnabled:
		return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(fileSeedFleetClaimCopy, label, fleet)}
	case b.Metrics.Layout.Mode != "nested":
		return &doorRefusal{Status: http.StatusConflict, Msg: fmt.Sprintf(fileSeedFleetLayoutCopy, label, fleet)}
	}
	return nil
}

// fleetSeedHeldSentence is the delete door's 409 for an aborted fleet file
// seed (plan R1-5). A seed with a held place gets FS-34, whose location the
// console builds from the host and the held enum alone (decision D12;
// FS-36, FS-37, FS-38): a box never supplies text a member reads. It keys
// on Held, not on the reason, because a held copy is recorded whatever the
// abort's reason (review round 2). Every other gets FS-33.
func fleetSeedHeldSentence(host string, seed *provision.SeedSource) string {
	replica := fmt.Sprintf(fileSeedHeldReplicaCopy, host)
	staging := fmt.Sprintf(fileSeedHeldStagingCopy, host)
	where := ""
	switch seed.Held {
	case provision.SeedHeldReplica:
		where = replica
	case provision.SeedHeldStaging:
		where = staging
	case provision.SeedHeldBoth:
		where = fmt.Sprintf(fileSeedHeldBothCopy, replica, staging)
	}
	if where == "" {
		return fmt.Sprintf(fileSeedHeldCopy, host)
	}
	return fmt.Sprintf(fileSeedHeldInStorageCopy, host, where)
}

// fleetSeedHoldError is a record retirement refused because the record is
// a fleet file seed whose box has not proved it gone: the hold (fleet
// seeded create design §3.6, Task 16 review P1-1). Msg is the delete
// door's sentence for it (fleetSeedHeldSentence: FS-33, or FS-34 naming
// where the copy is); each door answers it as its own 409, and the purge
// as FS-35.
type fleetSeedHoldError struct {
	Host, Msg string
}

func (e *fleetSeedHoldError) Error() string {
	return "console: " + e.Host + " is held by a fleet file seed: " + e.Msg
}

// fleetSeedHold is the hold's one predicate: nil unless rec is a fleet file
// seed in any state but placed or rolled-back. Rolled-back is reached only
// by the fleet seeds door's rolledback, after the box's proof, so the
// finish (finishSeedOnce) passes and nothing before that proof does.
//
// It is enforced in the record retirement primitives every entrance funnels
// through (retireRecordWithLifetimeLocked, with lifetimes on, and
// retireHostRecord's legacy branch with them off), so an entrance nobody
// listed still cannot release a held hostname. The app purges also ask it
// first, through unfinishedFleetFileSeeds, so they refuse before any
// teardown rather than midway.
func fleetSeedHold(rec *provision.Record) error {
	if rec == nil {
		return nil
	}
	return fleetSeedHoldOf(rec.Host, rec.Region, rec.Seed)
}

// fleetSeedHoldRaw is fleetSeedHold asked of a record's body as stored,
// for the retirement primitives (retireRecordWithLifetimeLocked,
// retireLegacyInstanceRecord), which must hold even a body the record's
// own decode rejects (slice 3 review P3-1). It decodes only the two fields
// the hold reads, so a body that is otherwise stale or corrupt is still
// classified. One that will not decode even that far is refused
// (errFleetSeedUnclassified, fail closed) unless it plainly carries no
// seed: every record with a seed is written with a "seed" member (its json
// tag), so a body with no such text is no seed's, and the lifetimes'
// cleanup of a corrupt body (lifetimes_retire.go, cases (d) and (g)) goes
// on as before.
func fleetSeedHoldRaw(host string, raw []byte) error {
	var body struct {
		Region string                `json:"region"`
		Seed   *provision.SeedSource `json:"seed"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		if !bytes.Contains(raw, []byte(`"seed"`)) {
			return nil
		}
		return fmt.Errorf("%w: %s: %v", errFleetSeedUnclassified, host, err)
	}
	return fleetSeedHoldOf(host, body.Region, body.Seed)
}

// errFleetSeedUnclassified is a retirement refused because the record's
// body could not be read far enough to tell whether a fleet file seed holds
// the hostname. Each door answers it as its ordinary failure.
var errFleetSeedUnclassified = errors.New("console: the record could not be read to check for a fleet file seed")

// fleetSeedHoldOf is fleetSeedHold asked of a record's three fields.
func fleetSeedHoldOf(host, region string, seed *provision.SeedSource) error {
	if _, fleet := registry.FleetPlacement(region); !fleet || seed == nil || seed.Kind != seeds.KindFile ||
		seed.State == seeds.StatePlaced || seed.State == seeds.StateRolledBack {
		return nil
	}
	return &fleetSeedHoldError{Host: host, Msg: fleetSeedHeldSentence(host, seed)}
}

// unfinishedFleetFileSeeds names, sorted, the hosts of sqid/app whose record
// is a fleet file seed in any state but placed or rolled-back (plan R1-1):
// a hostname its box has not yet proved free (design §3.6). Every entrance
// that retires the app's records or deletes its keys (the Trash page's
// purge, the expiry pass's early purge, the trash sweep) asks it before any
// destructive work, and refuses while it names any host, with FS-35
// (fleetSeedPurgeRefusal). It reads strictly: a record that will not decode,
// a listing it cannot finish or one past instanceListMax is an error, and
// the caller refuses on it too (fail closed). Once the box reports
// rolledback and the record is finished, the host is no longer named.
func (s *Server) unfinishedFleetFileSeeds(ctx context.Context, sqid, app string) ([]string, error) {
	recs, unreadable, err := s.listRecordsStrict(ctx, sqid, app, instanceListMax)
	if err != nil {
		return nil, fmt.Errorf("list the instances of %s/%s: %w", sqid, app, err)
	}
	if len(unreadable) > 0 {
		return nil, fmt.Errorf("list the instances of %s/%s: %d records could not be read", sqid, app, len(unreadable))
	}
	var hosts []string
	for i := range recs {
		rec := &recs[i]
		if fleetSeedHold(rec) != nil {
			hosts = append(hosts, rec.Host)
		}
	}
	sort.Strings(hosts)
	return hosts, nil
}

// fleetSeedPurgeRefusal is the purge entrances' check, before any
// destructive work: "" to go ahead, else the sentence that refuses (FS-35,
// naming the held hosts). An error reading the records refuses too, with
// err set for the caller to log or answer in its own words.
func (s *Server) fleetSeedPurgeRefusal(ctx context.Context, sqid, app string) (string, error) {
	hosts, err := s.unfinishedFleetFileSeeds(ctx, sqid, app)
	if err != nil {
		return "", err
	}
	if len(hosts) == 0 {
		return "", nil
	}
	return fmt.Sprintf(fileSeedPurgeHeldCopy, app, strings.Join(hosts, ", ")), nil
}

// fleetSeedHoldRefusal is a door's answer to the hold: a 409 with the held
// sentence, and ok, when err is a fleetSeedHoldError.
func fleetSeedHoldRefusal(err error) (*doorRefusal, bool) {
	var held *fleetSeedHoldError
	if !errors.As(err, &held) {
		return nil, false
	}
	return &doorRefusal{Status: http.StatusConflict, Msg: held.Msg}, true
}

// fleetSeedTrashRefusal is the trash entrances' check (slice 3 review
// P2-1), under the app lock and before anything is written: "" to go
// ahead, else FS-39 naming the hosts whose fleet file seed is unfinished.
// A box skips every record of a trashed app (provision reconcile), so a
// seed trashed before its box proved it gone would never be rolled back,
// and the app's purge would refuse it (FS-35) for ever. The member deletes
// the instance first: that aborts it, the box rolls it back, the finish
// frees it, and then the trash goes through. An error reading the records
// refuses too, with err set.
//
// A trashed app that already holds one cannot exist: fleet file seeds
// first ship with this check (#1139 slice 3), so no app was trashed
// holding one before it.
func (s *Server) fleetSeedTrashRefusal(ctx context.Context, sqid, app string) (string, error) {
	hosts, err := s.unfinishedFleetFileSeeds(ctx, sqid, app)
	if err != nil {
		return "", err
	}
	if len(hosts) == 0 {
		return "", nil
	}
	return fmt.Sprintf(fileSeedTrashHeldCopy, app, strings.Join(hosts, ", ")), nil
}
