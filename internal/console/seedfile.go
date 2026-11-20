// File seeds (#1139, fleet seeded create design §3): `carlos instances
// create --seed-file <db>` starts a new instance from an uploaded SQLite
// file. It rides the import door's two calls: begin is the create door
// with "import":{"kind":"file",...} in its body, and the upload is the
// import's streamed PUT. The seed has --from's states (reserving, ready,
// placed; aborted, rolled-back), not the import's swap, so a region file
// seed is --from-shaped everywhere except how its bytes arrive.
//
// This file holds the file seed's begin, its readiness rule and the
// helpers the import door calls when it meets a file seed. Fleet records
// are refused here until slice 3 of the plan.

package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/regionlabel"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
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
// and seedCommonRefusal among them. It refuses a pool (FS-20), a fleet
// (seedPlacementRefusal's sentence, until slice 3) and an HA region
// (FS-16); a region record must be in this console's region (FS-15), as
// the import's must, because the snapshot goes to this console's data
// bucket. Then seedFileReady, the size and sha256, and private storage as
// the import does. The record is written reserving, kind file, with the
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
	if c.rec.Region != s.cfg.Region {
		jsonError(w, http.StatusConflict, fmt.Sprintf(fileSeedRegionCopy, s.dbRegionName(s.cfg.Region), host))
		return
	}
	checks, cancel := context.WithTimeout(ctx, instanceStoreTimeout)
	defer cancel()
	if ref := s.seedFileReady(checks, c.rec.Region); ref != nil {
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
	err = s.createSeedRecord(writeCtx, c, rec)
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
				ref := seedStoreTakenRefusal(rec.Environment, app, storeRec)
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
	out.RegionName = s.placeOf(rec.Region, s.candsOrHome(viewCtx)) // never fleet-placed: refused above
	// The region's label (region labels §4), as every create answer has.
	out.RegionLabel = regionlabel.ForRecord(rec, s.regionHome(), s.regionNames()).Text
	writeJSON(w, http.StatusCreated, out)
}

// fileSeedPlacementRefusal is a file seed's placement rule. A pool has its
// own sentence (FS-20), since file seeds will reach a fleet but not a pool.
// A fleet keeps seedPlacementRefusal's sentence until slice 3 admits it.
func fileSeedPlacementRefusal(c seedCreate) *doorRefusal {
	if c.rec.Demo != nil || c.placed != "" {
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
// the two never disagree. placement is the record's Region column.
// kind and placement are unused until slice 3's fleet branch reads them. An
// import and a region file seed need this console's data bucket and the
// hibernation bucket its replicas live in; the refusal is the import's,
// byte for byte (seedNoDataRefusal). Slice 3 adds the fleet file seed's
// branch here, which needs the deployment bucket instead.
func (s *Server) seedStorageRefusal(kind, placement string) *doorRefusal {
	if s.cfg.SeedData == nil || s.cfg.HibernateBucket == "" {
		return seedNoDataRefusal()
	}
	return nil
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
// an import keeps its one-box rule, a file seed asks seedFileReady.
func (s *Server) seedUploadReady(ctx context.Context, rec *provision.Record) *doorRefusal {
	if rec.Seed != nil && rec.Seed.Kind == seeds.KindFile {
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
// outright: reserving (its upload not landed), aborted or rolled-back.
func fileSeedUnreadied(seed *provision.SeedSource) bool {
	if seed == nil || seed.Kind != seeds.KindFile {
		return false
	}
	switch seed.State {
	case seeds.StateReserving, seeds.StateAborted, seeds.StateRolledBack:
		return true
	}
	return false
}

// fileSeedDeleteRule is the delete door's answer to a file seed that never
// became ready (plan D9's region case, pulled forward at the slice 1
// review). The ordinary delete would drop the record without the box's
// rollback or the console's finish, stranding the private store the begin
// made, so the next --seed-file on the host would meet the store-taken
// refusal. So:
//
//   - reserving: aborted (SeedAbortFileUploadBecause, a CAS that acts only
//     while it is still reserving), the serial bumped, and 202 with FS-13.
//   - aborted (by this door, the sweep or a failed upload): 202 with FS-13
//     again, writing nothing; the box has its rollback still to do.
//   - rolled-back: the console's finish (store, snapshot, replica, then
//     the record), answered as a finished delete.
//
// The record holds the hostname until the finish deletes it. A ready or
// placed file seed is not here: it takes the ordinary delete, exactly as a
// --from seed in those states does.
//
// An abort CAS that finds the seed moved on (its upload landed, the sweep
// got there) decides once more from a fresh read when again allows, else
// answers SD-N60.
func (s *Server) fileSeedDeleteRule(w http.ResponseWriter, r *http.Request, acct *Account, app, host string, seed *provision.SeedSource, again bool) (answered, finished bool) {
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
		writeJSON(w, http.StatusAccepted, aborting)
		return true, false
	case seeds.StateRolledBack:
		if err := s.finishImport(r, acct.Sqid, app, host, seed.ID); err != nil {
			return s.deleteRefused(w, acct.Sqid, app, host, fmt.Errorf("finish file seed %s: %w", seed.ID, err))
		}
		return true, true
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), instanceStoreTimeout)
	defer cancel()
	_, err := provision.SetRecordSeed(ctx, s.cfg.Releases, acct.Sqid, app, host, provision.SeedAbortFileUploadBecause(seed.ID, ""))
	switch {
	case errors.Is(err, os.ErrNotExist):
		return true, true // gone already: the delete's idempotent answer
	case lostTransition(err) && again:
		return s.importDeleteRule(w, r, acct, app, host, false)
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
