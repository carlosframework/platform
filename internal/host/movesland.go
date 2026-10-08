package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostguard"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/moves/archive"
	"github.com/carlosframework/platform/internal/park"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The landing on the target (moves spec §5.1, §7.5, §7.6), behind
// CARLOS_MOVES_PHASE1. After the flip the record's region is the target's
// and reconcile has minted the held row, so the target's pass visits the
// record (OwnsRoute) and phase1MoveRound dispatches it here (ruling G34).
// One pass drives one landing record as far as it can, as the cut does:
// each phase does its work, then advances landing_phase by one guarded CAS,
// then mirrors the step into the claim's op.phase (§7.5: the record is the
// decision, the claim follows it). Nothing is carried in memory between
// passes but the own-location lease (building through published): every
// phase resumes from the record, the claim, this box's own bucket and the
// op journal (moves.Journal, <DataDir>/.moves/<host>/<op>/).
//
// Phase names (ruling G8, the cut's convention). A record at X means every
// phase before X is complete and X's own work may have begun; a replay of X
// redoes X's work from durable state, and each phase's comment says what it
// finds. The one name read the other way is `restored`: it is written by
// the CAS that ends `configured`, after the database is installed and its
// markers written, stamping landing.installed_db_sha256, so Plan 3's probe
// reads `restored` as "the install is complete". Every later phase is the
// probe's (Plan 3).
//
// The claim never leads the record. Every phase starts with syncClaimPhase:
// equal is the common case; a claim behind the record (a crash between the
// record CAS and the claim CAS) is walked forward along LandingOrder in one
// claim CAS; a claim ahead is left alone and logged, and the phase's own
// RequireMoveOp then refuses, so nothing is written over it.
//
// Nothing here ever serves from moves/: the lane is read by exact version
// into the generation the build writes and into the files directory the
// archive is extracted into (M14, M15). A failure that is permanent for this
// landing is a rollback (§7.8), which Plan 4 builds: until then the record
// carries the reason (provision.MoveMarkRollback) and this pass leaves a
// marked record alone. The landing's deadline passing before `restored`
// marks it too: the earlier of the cut's absolute cut_deadline and the
// flip's landing_deadline (spec §7.4; landingDeadlineOf).
//
// Local installation (final review, findings 1 and 2). Every destructive
// local mutation (the files and env install, .files-gen, the database
// rename and <dbPath>.gen) runs inside the host guard at the installation
// stamp captured from the record (landingRun.guarded, the pattern of
// hostbox ColdRestore.Install): the claim and the record are read fresh
// there and must still be this landing at this phase, and the destination
// is checked again there. Retirement (park.Local) takes the guard itself
// and runs outside those blocks. The landing never deletes at the live
// paths: the archive is extracted into the op's own staging and moved into
// place only when nothing it did not write is there.
//
// Arming (ruling G17). armPhase1 wires the hooks that exist on main (the
// guard, park.Local, the own-location lease, RenderHeld, the registry
// setters, the restore-verification record, the marker writer), and leaves
// ParkLeases, ParkView and ParkAuthorize nil: the production park engine
// needs claim Plan 6b's regional runner for the acknowledgement half and
// Plan 5's view and authorizer. landingArmed therefore answers false in
// production and the pass logs a standing notice instead of landing; the
// tests arm everything with fakes and the stand-ins below. Under
// CARLOS_HOST_CLAIM the landing refuses at checking with a recorded reason
// (ruling G16). The policy its held writes need, hostbox.Policy.Moves, is
// MovesClaimPolicy (movespolicy.go) and the timers import already selects
// its Work as held-timers; the refusal stands because the production claim
// registration (RegisterProductionClaimOwners) requires every owner and the
// Plan 3 (Inputs, PublicationEvidence, AdmissionEvidence) and Plan 5 (View,
// Authorize, Evidence, LeaseSet) owners do not exist yet. It lifts when
// those owners are registered.

// landingStepsPerPass bounds the phases one pass runs.
const landingStepsPerPass = 8

// landingRequestLimit is the residue parks' request limit: the longest a
// request against the location runs (hostbox.RequestLimit, the cut's too).
const landingRequestLimit = cutRequestLimit

// Op journal steps the landing writes (moves.Journal). Each sub-step of
// `local` is a step, so a replay skips what is durable and finishes the
// rest; `.files-gen` is written last and vouches for them all (§7.6).
const (
	landStepPrevious      = "previous"       // the earlier stay's stamp S' (decimal), noted before Activate
	landStepResidue       = "residue"        // the generations whose residue parks were queued (JSON list)
	landStepInstall       = "install"        // the completed install manifest (JSON)
	landStepPublished     = "published"      // the build is complete and recorded (R10-3: no generation.json)
	landStepRetired       = "retired"        // the earlier stay's artifacts are parked, or there were none
	landStepStaged        = "staged"         // the archive is extracted into <JournalDir>/extract/ (JSON stagedFiles)
	landStepFilesPlaced   = "files_placed"   // the install receipt: the staged tree is at the live paths (JSON stagedFiles)
	landStepExtracted     = "extracted"      // the archive is in the files directory and <host>.env
	landStepInventory     = "inventory"      // the new paths are registered under F
	landStepTimers        = "timers"         // the timers table is the sealed snapshot
	landStepColumns       = "columns"        // replication and next_due carried over
	landStepVerify        = "verify"         // the restore-verification entry is gone
	landStepFilesManifest = "files_manifest" // the prepared files manifest (C8; skipped until it exists)
	landStepFilesGen      = "files_gen"      // .files-gen written
)

// landingFilesManifestSkipped is what the files_manifest step records while
// C8 (the prepared-manifest build, region HA spec 1 §5.8) is not on main.
const landingFilesManifestSkipped = "skipped: the prepared files manifest needs C8 (files.BuildPrepared)"

// landingRun is one pass's state for one landing record.
type landingRun struct {
	w     *movesWorker
	s     release.Store
	rec   provision.Record
	g     provision.MoveGuard
	guard hostguard.Guard
	local park.Local
}

// landingArmed reports whether this box can run the landing: every hook
// the phases call is wired. In production ParkLeases, ParkView and
// ParkAuthorize are not (ruling G17), so this answers false there.
func landingArmed(cfg moveCfg) bool {
	return cfg.Box != "" && cfg.Guard.DataDir != "" && cfg.Local.DataDir != "" && cfg.ParkLeases != nil &&
		cfg.OwnLease != nil && cfg.RenderHeld != nil && cfg.ReplaceTimers != nil && cfg.SetReplication != nil &&
		cfg.SetNextDue != nil && cfg.RemoveVerifyEntry != nil && cfg.WriteGen != nil && cfg.Route != nil &&
		cfg.FilesDir != nil && cfg.Versioned != nil && cfg.ReleaseReady != nil && cfg.SecretsPriv != nil
}

// landingPass is the MoveLanding arm of phase1MoveRound.
func (w *movesWorker) landingPass(ctx context.Context, s release.Store, rec provision.Record) error {
	cfg := w.cfg
	if !landingArmed(cfg) {
		w.notice(rec.Host+"#landing", "moves: %s: the landing of %s waits: this box's landing is not armed (claim Plan 6b's regional runner and Plan 5's park view are needed)", rec.Host, rec.Move.ID)
		return nil
	}
	l := &landingRun{w: w, s: s, rec: rec, g: provision.MoveGuard{ID: rec.Move.ID, Incarnation: rec.Move.Incarnation}}
	l.guard = cfg.Guard
	if l.guard.Claims == nil {
		l.guard.Claims = hostguard.StoreReader{Store: s}
	}
	l.local = cfg.Local
	l.local.Guard, l.local.Claims = l.guard, s
	if l.local.Box == "" {
		l.local.Box = cfg.Box
	}
	if l.local.Authorize == nil {
		l.local.Authorize = l.authorizeChore
	}
	defer l.settleLease()
	for i := 0; i < landingStepsPerPass; i++ {
		advanced, err := l.step(ctx)
		if err != nil || !advanced {
			return err
		}
		fresh, err := provision.GetRecord(ctx, s, rec.Account, rec.App, rec.Host)
		if err != nil {
			return fmt.Errorf("re-read the record: %w", err)
		}
		if fresh.Move == nil || fresh.Move.ID != l.g.ID || fresh.Move.Incarnation != l.g.Incarnation || fresh.Move.State != provision.MoveLanding {
			return nil
		}
		l.rec = *fresh
	}
	return nil
}

func (l *landingRun) cfg() moveCfg { return l.w.cfg }

// fault is the test seam after a side effect.
func (l *landingRun) fault(point string) error {
	if f := l.w.cfg.landFault; f != nil {
		return f(point)
	}
	return nil
}

// step runs the record's current phase once. advanced is true when it
// wrote the record (a phase or the rollback marker).
func (l *landingRun) step(ctx context.Context) (bool, error) {
	m := l.rec.Move
	if m.State != provision.MoveLanding {
		return false, nil
	}
	if m.Reason != "" {
		l.w.notice(l.rec.Host+"#rollback", "moves: %s: landing %s is marked for rollback (%s); the rollback is Plan 4's", l.rec.Host, l.g.ID, m.Reason)
		return false, nil
	}
	if landingBefore(m.LandingPhase, provision.LandRestored) && l.pastDeadline() {
		return l.markRollback(ctx, provision.RollbackLandingDeadline)
	}
	switch m.LandingPhase {
	case provision.LandChecking:
		return l.checking(ctx)
	case provision.LandParking:
		return l.parking(ctx)
	case provision.LandBuilding:
		return l.building(ctx)
	case provision.LandPublished:
		return l.published(ctx)
	case provision.LandLocal:
		return l.local_(ctx)
	case provision.LandConfigured:
		return l.configured(ctx)
	case provision.LandRestored:
		// The install is complete and the probe's (Plan 3). The one thing
		// still this pass's is the claim half of the last CAS: a crash after
		// the record's restored, or a mirror that failed, leaves the claim
		// behind, and nothing later would walk it (fix round 1, item 1).
		_, err := l.syncClaimPhase(ctx)
		return false, err
	}
	return false, nil // probing and later: the probe's (Plan 3)
}

// landingDeadlineOf is the deadline a landing before restored works to:
// the earlier of the cut's absolute deadline and landing_deadline. Spec
// §7.4 has every pre-commit phase on both participants check the absolute
// deadline; the flip's landing_deadline is a second, separate bound, never
// an extension of it (final review, finding 3). which names the one that
// applies, for the log.
func landingDeadlineOf(m *provision.MoveState) (d *time.Time, which string) {
	if m.CutDeadline != nil {
		d, which = m.CutDeadline, "cut_deadline"
	}
	if m.LandingDeadline != nil && (d == nil || m.LandingDeadline.Before(*d)) {
		d, which = m.LandingDeadline, "landing_deadline"
	}
	return d, which
}

// pastDeadline reports whether the landing's deadline (landingDeadlineOf)
// has passed now. It is checked at every phase's entry (step), and in
// configured again before the install and before the transition that
// names it complete.
func (l *landingRun) pastDeadline() bool {
	d, which := landingDeadlineOf(l.rec.Move)
	if d == nil || !l.cfg().Now().After(*d) {
		return false
	}
	log.Printf("moves: %s: landing %s is past its %s (%s)", l.rec.Host, l.g.ID, which, d.UTC().Format(time.RFC3339))
	return true
}

// landingBefore reports whether phase comes before other in LandingOrder.
func landingBefore(phase, other string) bool {
	order := provision.LandingOrder()
	return landingIndex(order, phase) >= 0 && landingIndex(order, phase) < landingIndex(order, other)
}

func landingIndex(order []string, phase string) int {
	for i, p := range order {
		if p == phase {
			return i
		}
	}
	return -1
}

// transition writes one guarded record transition. A conflict is someone
// else's decision (a rollback, a console write): logged, and the pass ends
// without error.
func (l *landingRun) transition(ctx context.Context, what string, mut func(*provision.Record) error) (bool, error) {
	if _, err := provision.SetRecordMove(ctx, l.s, l.rec.Account, l.rec.App, l.rec.Host, mut); err != nil {
		if errors.Is(err, provision.ErrMoveConflict) {
			log.Printf("moves: %s: %s of %s refused (%v); the record moved on", l.rec.Host, what, l.g.ID, err)
			return false, nil
		}
		return false, fmt.Errorf("%s: %w", what, err)
	}
	return true, nil
}

// advance writes the record's step and then mirrors it into the claim. A
// mirror that fails is logged: the next pass's syncClaimPhase writes it.
func (l *landingRun) advance(ctx context.Context, from, to string, stamp func(*provision.MoveState)) (bool, error) {
	ok, err := l.transition(ctx, "the landing "+from+" to "+to, provision.MoveLandingPhase(l.g, from, to, stamp))
	if !ok {
		return ok, err
	}
	log.Printf("moves: %s: landing %s is %s", l.rec.Host, l.g.ID, to)
	if err := l.fault("after-record-" + to); err != nil {
		return true, err
	}
	if err := l.mirrorPhase(ctx, from, to); err != nil {
		log.Printf("moves: %s: the claim half of landing %s waits for the next pass: %v", l.rec.Host, to, err)
	}
	return true, nil
}

// mirrorPhase is the claim CAS that follows a record step (§7.5).
func (l *landingRun) mirrorPhase(ctx context.Context, from, to string) error {
	obs, err := l.claim(ctx)
	if err != nil {
		return err
	}
	_, err = hostclaim.Update(ctx, l.s, obs, hostclaim.SetMovePhase(l.g.ID, hostclaim.KindLanding, from, to))
	return err
}

// markRollback records why the landing stopped (§7.6; Plan 4's rollback
// transition replaces this one call site).
func (l *landingRun) markRollback(ctx context.Context, reason string) (bool, error) {
	ok, err := l.transition(ctx, "the rollback marker", provision.MoveMarkRollback(l.g, reason))
	if ok {
		log.Printf("moves: %s: landing %s stops for a rollback: %s", l.rec.Host, l.g.ID, reason)
		nudgeSerial(ctx, l.s)
	}
	return ok, err
}

// claim reads the host claim and checks it is this move's op for the
// record's incarnation.
func (l *landingRun) claim(ctx context.Context) (hostclaim.Observed, error) {
	obs, err := hostclaim.Read(ctx, l.s, l.rec.Host)
	if err != nil {
		return obs, fmt.Errorf("read the host claim: %w", err)
	}
	if obs.Absent {
		return obs, fmt.Errorf("move %s has no host claim", l.g.ID)
	}
	if err := hostclaim.RequireOp(l.g.ID)(obs.Claim); err != nil {
		return obs, fmt.Errorf("move %s: %w", l.g.ID, err)
	}
	if h := obs.Claim.Holder; h == nil || h.Incarnation != l.rec.Move.Incarnation {
		return obs, fmt.Errorf("move %s: the host claim names another incarnation", l.g.ID)
	}
	return obs, nil
}

// syncClaimPhase is every phase's first step (§7.5): the claim's op.phase
// follows the record's landing_phase. Behind, it is walked forward one step
// at a time in one CAS; ahead, it is left alone and logged (the phase's own
// RequireMoveOp then refuses); equal is the common case. The observation
// returned is the one the phase works from, and names this box as the
// executor.
func (l *landingRun) syncClaimPhase(ctx context.Context) (hostclaim.Observed, error) {
	cfg := l.cfg()
	obs, err := l.claim(ctx)
	if err != nil {
		return obs, err
	}
	op := obs.Claim.Op
	if op.Kind != hostclaim.KindLanding {
		return obs, fmt.Errorf("move %s: the claim is %s/%q, not landing", l.g.ID, op.Kind, op.Phase)
	}
	if cfg.Box == "" || op.Exec != cfg.Box {
		return obs, fmt.Errorf("move %s: the claim's executor is %q, not this box", l.g.ID, op.Exec)
	}
	order := provision.LandingOrder()
	ci, ri := landingIndex(order, op.Phase), landingIndex(order, l.rec.Move.LandingPhase)
	switch {
	case ci < 0 || ri < 0:
		return obs, fmt.Errorf("move %s: landing phases %q (claim) and %q (record) are not both known", l.g.ID, op.Phase, l.rec.Move.LandingPhase)
	case ci == ri:
		return obs, nil
	case ci > ri:
		log.Printf("moves: %s: the claim's landing phase %q is ahead of the record's %q; left alone", l.rec.Host, op.Phase, l.rec.Move.LandingPhase)
		return obs, nil
	}
	obs, err = hostclaim.Update(ctx, l.s, obs, func(c *hostclaim.Claim) error {
		for i := ci; i < ri; i++ {
			if err := hostclaim.SetMovePhase(l.g.ID, hostclaim.KindLanding, order[i], order[i+1])(c); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return obs, fmt.Errorf("catch the claim up to %s: %w", l.rec.Move.LandingPhase, err)
	}
	log.Printf("moves: %s: the claim's landing phase caught up from %q to %q", l.rec.Host, op.Phase, l.rec.Move.LandingPhase)
	return obs, nil
}

// requirePhase is the phase's K5 revalidation on the synced observation.
func (l *landingRun) requirePhase(obs hostclaim.Observed, phase string) error {
	if err := hostclaim.RequireMoveOp(l.g.ID, hostclaim.KindLanding, phase)(obs.Claim); err != nil {
		return fmt.Errorf("move %s: %w", l.g.ID, err)
	}
	return nil
}

// landingCheck is the claim check the guard runs before a local write of
// phase: this landing's op, at that phase, with this box executing.
func (l *landingRun) landingCheck(phase string) func(*hostclaim.Claim) error {
	return func(c *hostclaim.Claim) error {
		if err := hostclaim.RequireMoveOp(l.g.ID, hostclaim.KindLanding, phase)(c); err != nil {
			return err
		}
		if c.Op.Exec != l.cfg().Box {
			return fmt.Errorf("%w: the executor is %q, not this box", hostclaim.ErrWrongState, c.Op.Exec)
		}
		return nil
	}
}

// route is the host's registry row on this box.
func (l *landingRun) route() (registry.Route, error) {
	rt, err := l.cfg().Route(l.rec.Host)
	if err != nil {
		return registry.Route{}, fmt.Errorf("read the registry row: %w", err)
	}
	if rt == nil {
		return registry.Route{}, fmt.Errorf("%s has no registry row on this box", l.rec.Host)
	}
	return *rt, nil
}

func (l *landingRun) dbPath() string { return provision.DefaultDBPath(l.cfg().DataDir, l.rec.Host) }

func (l *landingRun) journal() (*moves.Journal, error) {
	return moves.ReadJournal(l.cfg().DataDir, l.rec.Host, l.g.ID)
}

func (l *landingRun) journalDir() string {
	return moves.JournalDir(l.cfg().DataDir, l.rec.Host, l.g.ID)
}

// buildDir is BuildGeneration's scratch, <JournalDir>/build/ (ruling G34),
// on the data disk so the result renames into DBPath.
func (l *landingRun) buildDir() string { return filepath.Join(l.journalDir(), "build") }

// versioned is this box's own bucket by exact version.
func (l *landingRun) versioned(ctx context.Context) (lease.VersionedStore, error) {
	cfg := l.cfg()
	if cfg.Versioned == nil {
		return nil, errors.New("no versioned store on this box")
	}
	return cfg.Versioned(ctx, cfg.OwnBucket, cfg.OwnBucketRegion)
}

// ensureLocalDirs creates the two directories the host guard and park.Local
// require under the data directory (hostguard/ for the installation record,
// .parked/ for retired artifacts). On a box with claims on they exist
// already; a Phase 1 landing on a box without them creates them.
func (l *landingRun) ensureLocalDirs() error {
	for _, d := range []string{"hostguard", ".parked"} {
		if err := os.MkdirAll(filepath.Join(l.cfg().DataDir, d), 0o770); err != nil {
			return err
		}
	}
	return nil
}

// checking (§7.6): the refusals this box can know (G16, G11), the flip's
// claim half if the source crashed before it (G12), then the claim's word:
// landing/checking for this move with this box executing and a root-layout
// holder; the source's complete stop evidence; this box in touched.boxes
// (K12, before any local write); move.json's incarnation; the earlier
// stay's stamp S' noted in the journal before the installation record is
// activated at F (holder.stamp, the flip's); and a park-local queued only
// when the inventory has paths tagged S' (ruling G5). No lease is taken
// here: the residue parks take the location's lease themselves.
//
// A replay finds checking and runs it all again: every write is
// idempotent (the flip, Touch and the park queue under the same op, the
// journal step written once, Activate at the same stamp), and Capture after
// Activate reads F, which is never noted as a previous stay.
func (l *landingRun) checking(ctx context.Context) (bool, error) {
	cfg := l.cfg()
	host, id := l.rec.Host, l.g.ID
	// Ruling G16: with host claims on, this box's held writes would need
	// the claim's selection, and the production registration does not
	// carry the Plan 3 and Plan 5 owners yet, so no selector exists here.
	// MovesClaimPolicy (movespolicy.go) is the Policy.Moves half, ready;
	// this refusal lifts when RegisterProductionClaimOwners has every owner.
	if hostwrite.Enabled(os.Getenv) {
		return l.markRollback(ctx, provision.RollbackClaimWired)
	}
	rt, err := l.route()
	if err != nil {
		return false, err
	}
	if rt.DBPath != l.dbPath() {
		log.Printf("moves: %s: the held row's database is at %s, not the flat %s", host, rt.DBPath, l.dbPath())
		return l.markRollback(ctx, provision.RollbackLandingLayout)
	}
	if !registry.IsHold(rt.Status) || rt.HoldOp != id {
		return false, fmt.Errorf("the registry row is %q held by %q, not held by landing %s", rt.Status, rt.HoldOp, id)
	}
	obs, err := l.claim(ctx)
	if err != nil {
		return false, err
	}
	if op := obs.Claim.Op; op.Kind == hostclaim.KindMoving && op.Phase == hostclaim.PhaseSealed && op.Exec == "" && op.Journal[hostclaim.JournalEvidenceSource] != "" {
		// The record flipped and the source died before the claim half
		// (ruling G12): the target writes it, with the same preconditions
		// the source would have met.
		h := obs.Claim.Holder
		if obs, err = hostclaim.Update(ctx, l.s, obs, hostclaim.Flip(id, cfg.Box, h.Stamp, h.Generation)); err != nil {
			return false, fmt.Errorf("the claim half of the flip: %w", err)
		}
		log.Printf("moves: %s: the claim half of the flip was written by the target", host)
		if err := l.fault("after-target-flip"); err != nil {
			return false, err
		}
	}
	if err := l.requirePhase(obs, provision.LandChecking); err != nil {
		return false, err
	}
	if cfg.Box == "" || obs.Claim.Op.Exec != cfg.Box {
		return false, fmt.Errorf("move %s: the claim's executor is %q, not this box", id, obs.Claim.Op.Exec)
	}
	holder := *obs.Claim.Holder
	if _, err := writerLease(cfg.OwnPrefix, host, holder); err != nil {
		return false, fmt.Errorf("move %s: %w", id, err)
	}
	src := l.rec.Move.Source
	if src == nil || src.Evidence == "" {
		return false, fmt.Errorf("move %s: the record has no source baselines", id)
	}
	if obs.Claim.Op.Journal[hostclaim.JournalEvidenceSource] != src.Evidence {
		return false, fmt.Errorf("move %s: the claim cites %q, the record %q", id, obs.Claim.Op.Journal[hostclaim.JournalEvidenceSource], src.Evidence)
	}
	report, err := readStoppedReport(ctx, l.s, src.Evidence)
	if err != nil {
		return false, err
	}
	if report.Host != host || report.OpID != id || report.Role != "source" || report.FinalTXID != src.FinalTXID {
		return false, fmt.Errorf("move %s: %s is %s %s %s at TXID %d, not this move's source at %d", id, src.Evidence, report.Host, report.OpID, report.Role, report.FinalTXID, src.FinalTXID)
	}
	if !containsString(obs.Claim.Touched.Boxes, cfg.Box) {
		if obs, err = hostclaim.Update(ctx, l.s, obs, hostclaim.Touch(id, nil, []string{cfg.Box})); err != nil {
			return false, fmt.Errorf("touch the claim: %w", err)
		}
	}
	own, err := l.w.mirror(ctx, cfg.OwnBucketRegion)
	if err != nil {
		return false, err
	}
	body, err := own.Get(ctx, cfg.OwnBucket, moves.MoveJSONKey(host, id))
	if err != nil {
		return false, fmt.Errorf("read move.json: %w", err)
	}
	var mj moves.MoveJSON
	if err := json.Unmarshal(body, &mj); err != nil {
		return false, fmt.Errorf("move.json: %w", err)
	}
	if mj.Incarnation != l.rec.Move.Incarnation || holder.Incarnation != l.rec.Move.Incarnation {
		return false, fmt.Errorf("move %s: move.json names incarnation %q, the record %q", id, mj.Incarnation, l.rec.Move.Incarnation)
	}
	if err := l.ensureLocalDirs(); err != nil {
		return false, err
	}
	j, err := l.journal()
	if err != nil {
		return false, err
	}
	captured, err := hostguard.Capture(cfg.DataDir, host)
	switch {
	case errors.Is(err, hostguard.ErrNoRecord):
		// No earlier stay on this box.
	case err != nil:
		return false, fmt.Errorf("read the installation record: %w", err)
	case !j.Done(landStepPrevious) && captured.Stamp != 0 && captured.Stamp != holder.Stamp && hostclaim.InventoryHasStamp(obs.Claim, cfg.Box, captured.Stamp):
		j.Phase = provision.LandChecking
		j.Mark(landStepPrevious, strconv.FormatUint(captured.Stamp, 10))
		if err := j.Write(cfg.DataDir); err != nil {
			return false, err
		}
		log.Printf("moves: %s: an earlier stay at stamp %d will be retired by local", host, captured.Stamp)
	}
	if err := l.fault("after-previous"); err != nil {
		return false, err
	}
	if err := l.guard.Activate(ctx, host, cfg.Box, nil); err != nil {
		return false, fmt.Errorf("activate the installation record: %w", err)
	}
	if err := l.fault("after-activate"); err != nil {
		return false, err
	}
	if j.Done(landStepPrevious) {
		if obs, err = l.claim(ctx); err != nil {
			return false, err
		}
		if _, err := hostclaim.Update(ctx, l.s, obs, hostclaim.QueueLocalPark(id, cfg.Box, obligationID)); err != nil {
			return false, fmt.Errorf("queue the local park: %w", err)
		}
	}
	return l.advance(ctx, provision.LandChecking, provision.LandParking, nil)
}

// parking (§7.6, D6): whatever an earlier stay of this incarnation left at
// holder.location in this box's own bucket is parked before the build
// writes beside it, one park-generation chore per generation (the origin as
// @root), scoped to the location with the flip's time as the evidence
// horizon. Each chore is run once per pass through the park engine, which
// takes the location's lease itself (ErrPending is the expected answer: the
// acknowledgement waits for the horizon, and is C4's runner's); the phase
// advances once every chore's manifest exists and its deletion set is gone
// (Engine.Parked). Per-generation chores are what let the acknowledgement
// finish after the probe makes the new generation live here.
//
// A replay finds parking and continues from the claim: the residue list is
// journalled so the chores are the same ones, the queue is idempotent per
// generation, and Engine.Run resumes a chore from its manifest.
func (l *landingRun) parking(ctx context.Context) (bool, error) {
	cfg := l.cfg()
	host, id := l.rec.Host, l.g.ID
	obs, err := l.syncClaimPhase(ctx)
	if err != nil {
		return false, err
	}
	if err := l.requirePhase(obs, provision.LandParking); err != nil {
		return false, err
	}
	holder := *obs.Claim.Holder
	location := strings.TrimSuffix(holder.Location, "/")
	vs, err := l.versioned(ctx)
	if err != nil {
		return false, err
	}
	j, err := l.journal()
	if err != nil {
		return false, err
	}
	var gens []string
	if raw, ok := j.Steps[landStepResidue]; ok {
		if err := json.Unmarshal([]byte(raw), &gens); err != nil {
			return false, fmt.Errorf("the journal's residue list: %w", err)
		}
	} else {
		objs, err := vs.ListVersions(ctx, cfg.OwnBucket, location+"/")
		if err != nil {
			return false, fmt.Errorf("list %s: %w", location, err)
		}
		seen := map[string]bool{}
		for _, o := range objs {
			if o.Key == location+"/lock.json" {
				continue
			}
			g, ok := landingGenerationOf(location, o.Key)
			if !ok {
				return false, fmt.Errorf("%s is not an object of a generation this landing can classify", o.Key)
			}
			if g == id || g == landingMarkerGeneration {
				// The landing's own generation is never residue, and the
				// marker is superseded by the probe, never parked.
				continue
			}
			if g == "" {
				g = hostclaim.RootGeneration
			}
			seen[g] = true
		}
		for g := range seen {
			gens = append(gens, g)
		}
		sort.Strings(gens)
		body, err := json.Marshal(gens)
		if err != nil {
			return false, err
		}
		j.Phase = provision.LandParking
		j.Mark(landStepResidue, string(body))
		if err := j.Write(cfg.DataDir); err != nil {
			return false, err
		}
	}
	if len(gens) == 0 {
		return l.advance(ctx, provision.LandParking, provision.LandBuilding, nil)
	}
	if l.rec.Move.FlippedAt == nil {
		return false, fmt.Errorf("move %s: the record has no flip time", id)
	}
	scope := hostclaim.ParkScope{Location: location, Incarnation: holder.Incarnation, EvidenceAt: l.rec.Move.FlippedAt.UTC(), RequestLimit: landingRequestLimit}
	if obs, err = hostclaim.Update(ctx, l.s, obs, hostclaim.QueueResidueParks(id, cfg.Region, scope, gens, obligationID)); err != nil {
		return false, fmt.Errorf("queue the residue parks: %w", err)
	}
	if err := l.fault("after-residue-queued"); err != nil {
		return false, err
	}
	eng := l.engine(vs)
	pending := 0
	for _, o := range obs.Claim.Obligations {
		if o.Op != id || o.Kind != "park-generation" || o.Region != cfg.Region {
			continue
		}
		w := park.Work{Host: host, ID: o.ID, Op: id}
		if err := eng.Run(ctx, w); err != nil && !errors.Is(err, park.ErrPending) {
			return false, fmt.Errorf("park generation %s: %w", o.Generation, err)
		}
		parked, err := eng.Parked(ctx, w)
		if errors.Is(err, park.ErrChanged) {
			continue // acknowledged already
		}
		if err != nil {
			return false, fmt.Errorf("park generation %s: %w", o.Generation, err)
		}
		if !parked {
			pending++
		}
	}
	if pending > 0 {
		l.w.notice(host+"#parking", "moves: %s: %d residue park(s) are not complete yet", host, pending)
		return false, nil
	}
	return l.advance(ctx, provision.LandParking, provision.LandBuilding, nil)
}

// building (§7.6, §5.1 step 2): the generation built from the seal's pinned
// replica versions under the location's lease (moves.BuildGeneration: the
// intent, the snapshot, the anchor, the completed install manifest, every
// one create-only), with the result left at <JournalDir>/build/<host>.db
// for the restore. The manifest goes into the journal.
//
// A replay finds building and builds again: BuildGeneration reuses what it
// finds under the generation's keys and refuses anything it did not make.
func (l *landingRun) building(ctx context.Context) (bool, error) {
	cfg := l.cfg()
	host, id := l.rec.Host, l.g.ID
	obs, err := l.syncClaimPhase(ctx)
	if err != nil {
		return false, err
	}
	if err := l.requirePhase(obs, provision.LandBuilding); err != nil {
		return false, err
	}
	holder := *obs.Claim.Holder
	held, waiting, err := l.lease(ctx, holder)
	if waiting || err != nil {
		return false, err
	}
	seal, err := journalledSeal(obs.Claim)
	if err != nil {
		return false, err
	}
	src := l.rec.Move.Source
	if src == nil || seal.N != src.FinalTXID {
		return false, fmt.Errorf("move %s: the seal is at TXID %d and the record at %d", id, seal.N, srcTXID(src))
	}
	vs, err := l.versioned(ctx)
	if err != nil {
		return false, err
	}
	if err := held.Check(ctx); err != nil {
		return false, fmt.Errorf("the location's lease: %w", err)
	}
	// Every generation request runs under live lease authority (fix round
	// 1, item 3): the store checks the lease before each call, as the cut's
	// guarded writes check theirs, the requests run under a context the
	// lease's loss cancels (leaseContext, fix round 2), and the lease is
	// checked again before the build's completion is recorded.
	m, err := moves.BuildGeneration(leaseContext(ctx, held), moves.BuildInputs{Store: leasedStore{VersionedStore: vs, check: held.Check}, Bucket: cfg.OwnBucket, Source: seal.Replica, N: seal.N,
		GenerationPrefix: moves.GenerationPrefix(holder.Location, id), Op: id, Host: host, WorkDir: l.buildDir(), Now: cfg.Now})
	if err != nil {
		return false, fmt.Errorf("build the generation: %w", err)
	}
	if err := held.Check(ctx); err != nil {
		return false, fmt.Errorf("the location's lease after the build: %w", err)
	}
	body, err := json.Marshal(m)
	if err != nil {
		return false, err
	}
	j, err := l.journal()
	if err != nil {
		return false, err
	}
	j.Phase = provision.LandBuilding
	j.Mark(landStepInstall, string(body))
	if err := j.Write(cfg.DataDir); err != nil {
		return false, err
	}
	if err := l.fault("after-build"); err != nil {
		return false, err
	}
	log.Printf("moves: %s: generation %s built at TXID %d", host, id, m.N)
	return l.advance(ctx, provision.LandBuilding, provision.LandPublished, nil)
}

func srcTXID(src *provision.MoveSource) uint64 {
	if src == nil {
		return 0
	}
	return src.FinalTXID
}

// published (§7.6): the build is complete and recorded; generation.json is
// not written here (R10-3: the probe's cold admission publishes it). The
// journal records the phase, the record advances to local and the location's
// lease is released: the build was the only writer that needed it.
func (l *landingRun) published(ctx context.Context) (bool, error) {
	obs, err := l.syncClaimPhase(ctx)
	if err != nil {
		return false, err
	}
	if err := l.requirePhase(obs, provision.LandPublished); err != nil {
		return false, err
	}
	j, err := l.journal()
	if err != nil {
		return false, err
	}
	if !j.Done(landStepInstall) {
		return false, fmt.Errorf("move %s: published without an install manifest in the journal", l.g.ID)
	}
	j.Phase = provision.LandPublished
	j.Mark(landStepPublished, l.cfg().Now().UTC().Format(time.RFC3339Nano))
	if err := j.Write(l.cfg().DataDir); err != nil {
		return false, err
	}
	ok, err := l.advance(ctx, provision.LandPublished, provision.LandLocal, nil)
	if ok {
		l.releaseLease()
	}
	return ok, err
}

// local (§7.6), each sub-step journalled and skipped on a replay once done,
// in this order (round-2 finding 8): (1) the installation record must be at
// F; (2) an earlier stay's artifacts tagged S' are parked into .parked/
// through park.Local (which refuses a path tagged with another stamp), or a
// park-local left with nothing to retire is completed; (3) the sealed
// archive, read by exact version and verified, is extracted into this op's
// own staging, <JournalDir>/extract/, and then, inside the host guard, moved
// to the files directory and <host>.env when nothing this landing did not
// write is there (installFiles: the landing never deletes at the live
// paths, final review finding 1; a retry clears only its staging); (4) the
// new paths are registered under F; (5) the timers
// table is the sealed snapshot with its registrations, the carried columns
// are set and the restore-verification entry removed; (6) the prepared
// files manifest, skipped with a log line until C8 exists; (7) the files
// directory is synced and .files-gen written last, so its presence vouches
// for every step before it.
//
// A replay finds local and finishes what the journal does not record;
// nothing here is read by the probe before .files-gen exists.
func (l *landingRun) local_(ctx context.Context) (bool, error) {
	cfg := l.cfg()
	host, id := l.rec.Host, l.g.ID
	obs, err := l.syncClaimPhase(ctx)
	if err != nil {
		return false, err
	}
	if err := l.requirePhase(obs, provision.LandLocal); err != nil {
		return false, err
	}
	holder := *obs.Claim.Holder
	src := l.rec.Move.Source
	if src == nil || src.Files == nil {
		return false, fmt.Errorf("move %s: the record has no source baselines", id)
	}
	seal, err := journalledSeal(obs.Claim)
	if err != nil {
		return false, err
	}
	j, err := l.journal()
	if err != nil {
		return false, err
	}
	j.Phase = provision.LandLocal
	mark := func(step, value string) error {
		j.Mark(step, value)
		if err := j.Write(cfg.DataDir); err != nil {
			return err
		}
		return l.fault("after-" + step)
	}
	captured, err := l.capture(holder)
	if err != nil {
		return false, err
	}
	if !j.Done(landStepRetired) {
		if raw, ok := j.Steps[landStepPrevious]; ok {
			earlier, err := strconv.ParseUint(raw, 10, 64)
			if err != nil || earlier == 0 {
				return false, fmt.Errorf("the journal's previous stamp %q", raw)
			}
			var chore *hostclaim.Obligation
			for i := range obs.Claim.Obligations {
				if o := &obs.Claim.Obligations[i]; o.Op == id && o.Kind == "park-local" && o.Box == cfg.Box {
					chore = o
				}
			}
			switch {
			case chore != nil && hostclaim.InventoryHasStamp(obs.Claim, cfg.Box, earlier):
				if err := l.local.RetireArtifacts(ctx, host, captured, chore.ID, id, earlier); err != nil {
					return false, fmt.Errorf("retire the earlier stay's artifacts: %w", err)
				}
				log.Printf("moves: %s: the earlier stay's artifacts (stamp %d) are parked", host, earlier)
			case chore != nil:
				if _, err := hostclaim.Update(ctx, l.s, obs, hostclaim.CompleteLocalPark(id, cfg.Box, earlier)); err != nil {
					return false, fmt.Errorf("complete the local park: %w", err)
				}
			}
		}
		if err := mark(landStepRetired, ""); err != nil {
			return false, err
		}
	}
	dir, envPath := cfg.FilesDir(host)
	if !j.Done(landStepExtracted) {
		outcome, err := l.installFiles(ctx, j, mark, captured, seal, *src.Files, dir, envPath)
		switch {
		case err != nil:
			return false, err
		case outcome == restoreMarked:
			return true, nil // the record changed: the rollback marker
		case outcome == restoreWaiting:
			return false, nil
		}
	}
	if !j.Done(landStepInventory) {
		paths := []string{host + ".db", host + ".db.gen", host, host + ".env"}
		if err := l.local.RecordInventory(ctx, host, captured, "flat", paths, l.landingCheck(provision.LandLocal)); err != nil {
			return false, fmt.Errorf("record the inventory: %w", err)
		}
		if err := mark(landStepInventory, ""); err != nil {
			return false, err
		}
	}
	if !j.Done(landStepTimers) {
		rows, err := l.sealedTimers(ctx, seal, src.TimersSHA256)
		if err != nil {
			return false, err
		}
		if err := cfg.ReplaceTimers(ctx, host, rows); err != nil {
			return false, fmt.Errorf("replace the timers: %w", err)
		}
		if err := mark(landStepTimers, strconv.Itoa(len(rows))); err != nil {
			return false, err
		}
	}
	if !j.Done(landStepColumns) {
		if err := cfg.SetReplication(host, src.Replication); err != nil {
			return false, fmt.Errorf("set replication: %w", err)
		}
		if err := cfg.SetNextDue(host, src.NextDue); err != nil {
			return false, fmt.Errorf("set next_due: %w", err)
		}
		if err := mark(landStepColumns, ""); err != nil {
			return false, err
		}
	}
	if !j.Done(landStepVerify) {
		if err := cfg.RemoveVerifyEntry(ctx, l.s, host); err != nil {
			return false, fmt.Errorf("remove the restore-verification entry: %w", err)
		}
		if err := mark(landStepVerify, ""); err != nil {
			return false, err
		}
	}
	if !j.Done(landStepFilesManifest) {
		// Spec rev 7.22 §7.6 (L17, R19-1): the prepared files manifest under
		// files/g-<move id>/ in the location, bound to {location, g-<op>, op,
		// F}. Its build (C8, files.BuildPrepared) is not on main; until it
		// is, the step is recorded as skipped and the probe's admission
		// establishes the files baseline (Plan 3).
		log.Printf("moves: %s: %s", host, landingFilesManifestSkipped)
		if err := mark(landStepFilesManifest, landingFilesManifestSkipped); err != nil {
			return false, err
		}
	}
	if err := l.fault("before-files-gen"); err != nil {
		return false, err
	}
	marker, err := json.Marshal(filesGenMarker{Op: id, Incarnation: holder.Incarnation})
	if err != nil {
		return false, err
	}
	placed, err := journalledStaged(j, landStepFilesPlaced)
	if err != nil {
		return false, err
	}
	// The marker goes into the files directory this landing placed, and
	// only while the installation is still this landing's (final review,
	// finding 2): inside the guard, the directory is the receipt's.
	if err := l.guarded(ctx, captured, provision.LandLocal, func() error {
		if ok, err := sameIdentity(dir, placed.Files); err != nil || !ok {
			return fmt.Errorf("%w: %s is not the files directory this landing placed (%v)", errLandingChanged, dir, err)
		}
		if err := syncPath(dir); err != nil {
			return err
		}
		return writeFileAtomic(filepath.Join(dir, archive.MarkerName), marker, 0o644)
	}); err != nil {
		return false, fmt.Errorf("write %s: %w", archive.MarkerName, err)
	}
	if err := mark(landStepFilesGen, ""); err != nil {
		return false, err
	}
	log.Printf("moves: %s: files, environment, timers and columns installed; %s written", host, archive.MarkerName)
	return l.advance(ctx, provision.LandLocal, provision.LandConfigured, nil)
}

// configured (§7.6, §9.1, §9.2): the held row rendered (RenderHeld, the
// move-bound ack), its bundle and overlay etags required to be the ones
// pinned at readiness (else the rollback marker, "configuration changed
// during the move"); the pinned release live and proven for the held row
// through Plan 1's T7 hook (ruling G4: "waiting for the root stage pass"
// waits, anything else waits until the landing's deadline marks the
// rollback);
// then the install the brief lists under `restored`: the built database's
// sha256 against the manifest, lease.CheckDB, the rename into DBPath (G34),
// <dbPath>.gen through hostbox's marker writer naming the prepared
// generation (ruling G2), and the CAS to restored stamping
// landing.installed_db_sha256.
//
// A replay finds configured and does it all again: the render and the
// release check are idempotent reads and writes of the same bytes; a
// database already at DBPath with the manifest's sha256 is this landing's
// own install, so only the marker is written again.
func (l *landingRun) configured(ctx context.Context) (bool, error) {
	cfg := l.cfg()
	host, id := l.rec.Host, l.g.ID
	obs, err := l.syncClaimPhase(ctx)
	if err != nil {
		return false, err
	}
	if err := l.requirePhase(obs, provision.LandConfigured); err != nil {
		return false, err
	}
	in := l.rec.Move.Inputs
	if in == nil {
		return false, fmt.Errorf("move %s: the record has no pinned inputs", id)
	}
	rt, err := l.route()
	if err != nil {
		return false, err
	}
	hr, err := cfg.RenderHeld(ctx, l.s, rt, id)
	if err != nil {
		return false, fmt.Errorf("render the held row: %w", err)
	}
	if !sameBundle(hr.BundleETags, in.BundleETags) || hr.OverlayETag != in.OverlayETag {
		log.Printf("moves: %s: the render's etags (%v, overlay %q) are not the pinned ones (%v, overlay %q)", host, hr.BundleETags, hr.OverlayETag, in.BundleETags, in.OverlayETag)
		return l.markRollback(ctx, provision.RollbackConfigChanged)
	}
	if c := cfg.ReleaseReady(ctx, l.s, l.rec, in.Release); !c.OK {
		l.w.notice(host+"#release", "moves: %s: release %s is not live and proven for the held row yet (%s); retrying until the landing's deadline", host, in.Release, c.Reason)
		return false, nil
	}
	if err := l.fault("after-release-ready"); err != nil {
		return false, err
	}
	// The render, the release gate and the install can outlast the deadline
	// (fix round 1, item 4): it is checked again before the install and
	// right before the transition that names it complete.
	if l.pastDeadline() {
		return l.markRollback(ctx, provision.RollbackLandingDeadline)
	}
	sha, outcome, err := l.restore(ctx, obs)
	if err != nil {
		return false, err
	}
	switch outcome {
	case restoreWaiting:
		return false, nil
	case restoreMarked:
		return true, nil // the record changed: the rollback marker, not an install
	}
	if l.pastDeadline() {
		return l.markRollback(ctx, provision.RollbackLandingDeadline)
	}
	return l.advance(ctx, provision.LandConfigured, provision.LandRestored, func(m *provision.MoveState) {
		if m.Landing == nil {
			m.Landing = &provision.MoveLandingJournal{}
		}
		m.Landing.InstalledDBSHA256 = sha
	})
}
