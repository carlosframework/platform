package host

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/instancekey"
	"github.com/carlosframework/platform/internal/layout/pubclass"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/moves/archive"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The target box's part of an offline move
// (docs/superpowers/plans/2026-10-20-offline-operator-move.md, Task 5): the
// landing, open on the target, and the target's revert. offlineRound calls
// offlineTargetStep on a box whose placement equals rec.Move.To, in every
// offline state, after the source and sealer steps.
//
// The landing is a list of ensures (Fable's B2). Every item is judged from
// what is on disk, in the registry and in the bucket, compared with the
// immutable seal (seal.json, moves.OfflineSealKey), never with the sealer's
// living report: an item that matches is OK and left alone, an item that is
// absent is landed, and an item that is present and different is renamed into
// the move's target-before park directory and landed again. So a pass may run
// at any point, after any item, after the CAS or after an agent restart, and
// it neither parks a correct item nor fails on its own earlier extraction.
//
// Nothing here starts the instance. The row stays held "landing" until open;
// open re-verifies every item against the seal and only then releases the
// hold, and the build arrives the way every new instance's does, through
// ordinary adoption and root's existing stage pass. The database is restored
// and checked at the landing and put in place at open
// (movesoffline_place.go), so the first request finds it there. Only open
// takes the instance's lease, while it fills the instance's own location
// (promote).
//
// An item's reason is what `carlos move offline status` shows beside it, so
// each is a recorded sentence (copy rows MV-O110 on). An error behind a reason
// is logged on the box, never put in the reason.

// offlineTargetStep is the target step of one offline state. Every step is an
// ensure: an error is logged by the pass, throttled per host, and the next
// pass runs the step again.
func (w *movesWorker) offlineTargetStep(ctx context.Context, s release.Store, rec provision.Record) error {
	if w.cfg.Box == "" {
		return errors.New("offline move: this box has no label to report under")
	}
	switch rec.Move.State {
	case provision.OfflineLanding, provision.OfflineLanded:
		return w.offlineLand(ctx, s, rec)
	case provision.OfflineOpen:
		return w.offlineTargetOpen(ctx, s, rec)
	case provision.OfflineReverting:
		return w.offlineTargetRevert(ctx, s, rec)
	}
	return nil
}

// offlineLand is the landing pass in offline-landing and offline-landed:
// ensure every item, rewrite the target report, and, once every item is OK
// in offline-landing, move the record to offline-landed.
func (w *movesWorker) offlineLand(ctx context.Context, s release.Store, rec provision.Record) error {
	m := rec.Move
	if rec.Region != m.To {
		return nil // the flip has not reached this record yet
	}
	run, r, ok, err := w.landReport(ctx, s, rec)
	if err != nil || run == nil {
		return err // nil: the move went back before anything landed
	}
	if err := writeOfflineReport(ctx, s, r); err != nil {
		return err
	}
	if err := w.landCrash("report"); err != nil {
		return err
	}
	if !ok {
		_, bad := r.ItemsOK(moves.OfflineOwnerLanding)
		w.notice(rec.Host+"#offline-land", "moves: %s: offline move %s: landing, not yet OK: %s", rec.Host, m.ID, strings.Join(bad, ", "))
		return nil
	}
	if m.State != provision.OfflineLanding {
		return nil
	}
	if _, err := provision.SetRecordMove(ctx, s, rec.Account, rec.App, rec.Host, provision.OfflineLandedBy(m.ID, m.To)); err != nil {
		if errors.Is(err, provision.ErrMoveConflict) {
			log.Printf("moves: %s: offline move %s: not marked landed: %v", rec.Host, m.ID, err)
			return nil
		}
		return err
	}
	log.Printf("moves: %s: offline move %s: landed; every item is OK", rec.Host, m.ID)
	return w.landCrash("landed")
}

// landCrash is the landing's test seam (moveCfg.landFault, the landing's
// crash points): an error stands for a crash at point, after the item of
// that name was ensured ("restored" inside db, once the checked file is
// kept; "report" after the report is written; "landed" after the CAS; at open
// "promoting" before the promoted record, "promoted" after it, then "placed",
// "marked" and "released"). Nil in production.
func (w *movesWorker) landCrash(point string) error {
	if w.cfg.landFault == nil {
		return nil
	}
	return w.cfg.landFault("offline-" + point)
}

// offlineTargetOpen is the target step at offline-open. While the row is
// still held by the move, every landing item is ensured and verified against
// the seal once more, and the verified report is written. Only when every
// item is OK is the replica copied to the host's own location and the
// restored database put in place (placeAtOpen), and only then is the hold
// released (under reconcileMu and the host's hold lock, as the source's
// revert releases its own): under a judge with open's lifetime pair from the
// record observed there, claims on through today's ReleaseHold
// (offlineRelease). The row then reads ready, ordinary adoption stages the
// channel's build, and the box marks itself opened and reports it. A pass
// after the release finds the row ready and does not verify again
// (offlineReadyRow).
//
// A disk marked placed is never landed on again: its row was about to be
// released, or has been and came back from before that, and the app may have
// written there since. What is left of open is done (openPlaced). A row that
// is held again on a box marked opened is left for a person, and so is one
// whose database is at another path than the row's (offlineHeldAgain).
//
// Nothing in the bucket is deleted here. The sealer deletes the move's
// objects at finish.
func (w *movesWorker) offlineTargetOpen(ctx context.Context, s release.Store, rec provision.Record) error {
	cfg := w.cfg
	m, host := rec.Move, rec.Host
	rt, err := w.offlineRow(host)
	if err != nil {
		return err
	}
	switch {
	case rt == nil:
		w.notice(host+"#offline-land", "moves: %s: offline move %s: open waits for reconcile to mint the row", host, m.ID)
		return nil
	case rt.HoldOp == m.ID && registry.IsHold(rt.Status):
		mark, err := readPlacedMarker(cfg.DataDir, host, m.ID)
		if err != nil || mark == markOpened || (mark == markPlaced && cfg.databaseElsewhere(host, rt)) {
			return w.offlineHeldAgain(ctx, s, rec, err)
		}
		if mark == markPlaced {
			err = w.openPlaced(ctx, s, rec)
		} else {
			err = w.openLanded(ctx, s, rec)
		}
		if err != nil {
			return err
		}
		// Under a judge the release names open's pair, from the record
		// observed under the locks: a record no longer open for this move
		// releases nothing this pass. Claims on, today's release
		// (offlineRelease).
		var released bool
		var relErr error
		reconcileMu.Lock()
		provision.WithHostHoldLock(host, func() {
			released, relErr = w.offlineRelease(ctx, s, rec, provision.OfflineOpen)
		})
		reconcileMu.Unlock()
		if relErr != nil {
			return relErr
		}
		if !released {
			return nil
		}
		if rt, err = w.offlineRow(host); err != nil {
			return err
		}
		if rt == nil || registry.IsHold(rt.Status) {
			return fmt.Errorf("offline move %s: %s: the hold was not released", m.ID, host)
		}
		log.Printf("moves: %s: offline move %s: opened; the row is ready and adoption stages its build", host, m.ID)
		if err := w.landCrash("released"); err != nil {
			return err
		}
		if err := markOpenedHere(cfg.DataDir, host, m.ID); err != nil {
			return err
		}
	case rt.HoldOp != "" || registry.IsHold(rt.Status):
		return fmt.Errorf("offline move %s: %s is held %s by %q, not by this move", m.ID, host, rt.Status, rt.HoldOp)
	default:
		if err := w.offlineReadyRow(ctx, s, rec); err != nil {
			return err
		}
	}
	return writeOfflineReport(ctx, s, moves.OfflineReport{
		Op: m.ID, Host: host, Box: cfg.Box, Role: moves.OfflineRoleTarget, Phase: moves.OfflinePhaseOpened, At: cfg.now().UTC(),
		Items: landedItems(), RowPresent: true, Files: isDir(filepath.Join(cfg.DataDir, host)), Env: lexists(filepath.Join(cfg.DataDir, host+".env")),
	})
}

// openLanded is open up to the release on a disk with no marker: nothing here
// says that the move was put in place on this disk. That is not proof that
// nothing has served from it.
func (w *movesWorker) openLanded(ctx context.Context, s release.Store, rec provision.Record) error {
	run, r, ok, err := w.landReport(ctx, s, rec)
	if err != nil || run == nil {
		return err
	}
	// The verified report goes first, so a crash after the release leaves
	// the items this pass verified, not an older pass's.
	if err := writeOfflineReport(ctx, s, r); err != nil {
		return err
	}
	if !ok {
		_, bad := r.ItemsOK(moves.OfflineOwnerLanding)
		return fmt.Errorf("offline move %s: %s: not opening: %s not OK on this box", rec.Move.ID, rec.Host, strings.Join(bad, ", "))
	}
	return run.placeAtOpen(ctx)
}

// offlineTargetRevert is the target step at offline-reverting. When this box
// holds the row for the move, or has reported for the move at all, it first
// renames what the landing may have extracted and rendered (the files
// directory, <host>.env and <host>.config.env) into the move's target park
// directory, with any staging name an interrupted extraction left
// (parkStagingLeftovers), and only then deletes the held row (DeleteIfHold,
// which takes its timers with it) under reconcileMu and the hold lock, so a reconcile
// pass that listed the record at landing cannot mint it held again after
// the delete. Parking first means a crash anywhere leaves nothing of the
// move's in the data directory without a row to say why; a first pass that
// extracted and crashed before it could report is parked all the same,
// since its row is still held. The restored database in the verify directory
// is deleted: the source still has everything in it. Then it reports
// reverted. The source is untouched, so the revert loses nothing. A box that
// never had the row held for the move and never reported does nothing, and
// one that reported but never held it only says so.
func (w *movesWorker) offlineTargetRevert(ctx context.Context, s release.Store, rec provision.Record) error {
	cfg := w.cfg
	m, host := rec.Move, rec.Host
	rt, err := w.offlineRow(host)
	if err != nil {
		return err
	}
	prev, err := w.prevTargetReport(ctx, s, host, m.ID)
	if err != nil {
		return err
	}
	held := rt != nil && rt.HoldOp == m.ID && registry.IsHold(rt.Status)
	if rt != nil && !held && prev != nil && !prev.Held && len(prev.Lands) == 0 {
		// The move never held the row here, so it landed nothing (the
		// landing reports the row held before it writes): the row is an
		// earlier move's or the box's own, and there is nothing to undo.
		log.Printf("moves: %s: offline move %s: the row is %q held by %q, and the move landed nothing here", host, m.ID, rt.Status, rt.HoldOp)
		return writeOfflineReport(ctx, s, moves.OfflineReport{
			Op: m.ID, Host: host, Box: cfg.Box, Role: moves.OfflineRoleTarget, Phase: moves.OfflinePhaseReverted, At: cfg.now().UTC(), RowPresent: true,
		})
	}
	if rt != nil && !held {
		// Not this move's row (the move holds its row until open, and an
		// open move is never aborted): leave it and what it serves.
		return fmt.Errorf("offline move %s: %s is %q held by %q on this box, not by the move; the revert leaves it", m.ID, host, rt.Status, rt.HoldOp)
	}
	if !held && prev == nil {
		return nil
	}
	parkDir := moves.OfflineParkDir(cfg.DataDir, host, m.ID, moves.OfflineRoleTarget)
	if parkDir == "" {
		return fmt.Errorf("offline move %s: no park directory for %s under %q", m.ID, host, cfg.DataDir)
	}
	for _, n := range []string{host, host + ".env", host + ".config.env", host + ".config.env" + renderTmpSuffix} {
		p := filepath.Join(cfg.DataDir, n)
		if err := parkHeld(w.notice, p, parkDir); err != nil {
			return fmt.Errorf("offline move %s: park %s: %w", m.ID, p, err)
		}
	}
	if err := parkStagingLeftovers(w.notice, cfg.DataDir, host, parkDir); err != nil {
		return fmt.Errorf("offline move %s: %w", m.ID, err)
	}
	if err := os.RemoveAll(moves.OfflineParkDir(cfg.DataDir, host, m.ID, moves.OfflineParkVerify)); err != nil {
		return fmt.Errorf("offline move %s: delete the restored database: %w", m.ID, err)
	}
	if held {
		if cfg.DeleteIfHold == nil {
			return errors.New("offline move: no registry to delete the held row through")
		}
		var delErr error
		reconcileMu.Lock()
		provision.WithHostHoldLock(host, func() {
			_, delErr = cfg.DeleteIfHold(host, m.ID)
		})
		reconcileMu.Unlock()
		if delErr != nil {
			return delErr
		}
		if rt, err = w.offlineRow(host); err != nil {
			return err
		}
		if rt != nil && rt.HoldOp == m.ID {
			return fmt.Errorf("offline move %s: %s is still held by the move", m.ID, host)
		}
		log.Printf("moves: %s: offline move %s: the target's held row is deleted", host, m.ID)
	}
	return writeOfflineReport(ctx, s, moves.OfflineReport{
		Op: m.ID, Host: host, Box: cfg.Box, Role: moves.OfflineRoleTarget, Phase: moves.OfflinePhaseReverted, At: cfg.now().UTC(),
		RowPresent: rt != nil, Files: isDir(filepath.Join(cfg.DataDir, host)), Env: lexists(filepath.Join(cfg.DataDir, host+".env")),
	})
}

// renderTmpSuffix is what a config render cut off part way leaves beside the
// file it was writing (appconfig.RenderHeld).
const renderTmpSuffix = ".tmp"

// parkStagingLeftovers parks what an extraction for host may have left in
// dataDir when it was interrupted: env staging names (archive.EnvStagingPrefix)
// and files staging directories (archive.FilesStagingPrefix), each only by the
// exact name archive.IsStagingName allows, with parkHeld. A failure is the
// error, with the rest still parked: the box has not gone back while one is
// left, and the next pass tries again. Nothing is unlinked or replaced.
func parkStagingLeftovers(note noticeFunc, dataDir, host, parkDir string) error {
	ents, err := os.ReadDir(dataDir)
	if err != nil {
		return fmt.Errorf("list the staging names in %s: %w", dataDir, err)
	}
	envPrefix := archive.EnvStagingPrefix(filepath.Join(dataDir, host+".env"))
	filesPrefix := archive.FilesStagingPrefix(filepath.Join(dataDir, host))
	var failed []error
	for _, e := range ents {
		if !archive.IsStagingName(e.Name(), envPrefix) && !archive.IsStagingName(e.Name(), filesPrefix) {
			continue
		}
		p := filepath.Join(dataDir, e.Name())
		if err := parkHeld(note, p, parkDir); err != nil {
			failed = append(failed, fmt.Errorf("park %s: %w", p, err))
		}
	}
	return errors.Join(failed...)
}

// parkInto renames p into dir under its own name (parkName numbers it when
// the name is taken). An absent p is nothing to do.
func parkInto(p, dir string) error {
	if !lexists(p) {
		return nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	dst := parkName(dir, filepath.Base(p))
	if err := os.Rename(p, dst); err != nil {
		return err
	}
	log.Printf("moves: parked %s at %s", p, dst)
	return nil
}

// envLstat and envSync are the env park's test seams. envSync syncs a
// directory through the descriptor the caller opened (dir names it).
var (
	envLstat = os.Lstat
	envSync  = func(_ string, f *os.File) error { return f.Sync() }
)

// archiveVerifyInspect (the landing's) and archiveInspect (the sealer's)
// are the archive's own, as variables so a test can stand in an archive
// with an entry its owner could not read: a test runs as the owner of its
// files, so it cannot build one.
var (
	archiveVerifyInspect = archive.VerifyInspect
	archiveInspect       = archive.Inspect
)

// noticeFunc is movesWorker.notice: a line logged at most once a minute
// for its key. A park line a later pass would repeat goes through it.
type noticeFunc func(key, format string, args ...any)

// parkAsideTries bounds parkAside's numbered names (and moveIntoPark's
// copy names): after that many are taken, as many random ones are tried,
// as treeRemover.hoist does, so names planted ahead of the park cannot
// make it count for ever. It is pubclass.MoveParkNumbered, so every name
// the park gives is one the layout knows as the move's.
const parkAsideTries = pubclass.MoveParkNumbered

// parkHeld moves the entry at p, a name in the data directory (the env
// file, the files directory, the rendered configuration, a staging
// leftover), out of the app's way and keeps it, as whatever it is: a link
// moves as a link, a directory with everything in it, and nothing is read.
// It is the one park the landing and the target's revert use for these
// names. The data directory a flat host's entries sit in is writable by
// every flat tenant as the agent's own uid (backend_exec.go, hunt H2-M5),
// so every rename goes through descriptors of directories opened without
// following a link, with RENAME_NOREPLACE: nothing already there, parked
// earlier or planted, is ever replaced. In two steps:
//
//  1. Aside, within the data directory (parkAside): p is renamed to a
//     parked name, .mvpark-<hash of its name>-<n>. Both names are in the
//     one directory, so the entry's own permissions do not matter (a
//     directory without its owner's write bit moves too), and the name is
//     short whatever the host. Then the data directory is synced. This is
//     the park; its failure is parkHeld's error.
//  2. Into dir (target-before, or the revert's park directory), best
//     effort (retryParked): every entry parked aside under p's name, this
//     one and any an earlier pass left, is moved into dir. A failure there
//     is logged and the entry stays in the data directory under its parked
//     name, for the next park of the same name to try again: a link or a
//     FIFO at dir, a directory that cannot change parents, a name too long
//     for dir. The layout's walks never read a parked name's children as
//     hosts (pubclass.IsMoveArtifact).
//
// Only a definite absence is nothing to park (absentEntry); any other
// failed lookup comes back as an error, as a file that may be there must
// not be extracted over. On absence step 2 is retried, and the data
// directory is synced, with the park directory best effort (syncPark): an
// earlier pass may have renamed and then crashed or failed its sync.
func parkHeld(note noticeFunc, p, dir string) error {
	src, name := filepath.Dir(p), filepath.Base(p)
	if _, err := envLstat(p); absentEntry(err) {
		retryParked(note, src, name, dir)
		return syncPark(note, dir, src)
	} else if err != nil {
		return err
	}
	sf, err := instancefs.OpenDirBeneath(src, ".")
	if err != nil {
		return err
	}
	defer sf.Close()
	aside, err := parkAside(sf, name)
	if err != nil {
		return err
	}
	log.Printf("moves: parked %s at %s", p, filepath.Join(src, aside))
	serr := envSync(src, sf)
	retryParked(note, src, name, dir)
	return serr
}

// absentEntry reports a lookup that found nothing there: ENOENT, or a name
// too long for the directory, under which nothing can be.
func absentEntry(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ENAMETOOLONG)
}

// parkedPrefix begins every name parkHeld parks an entry called name under
// in its own directory: the move-artifact prefix pubclass.MoveParkPrefix
// and the first 16 hex digits of the sha256 of name. parkedName is the
// n-th; the name is at most 50 bytes whatever the name.
func parkedPrefix(name string) string {
	sum := sha256.Sum256([]byte(name))
	return pubclass.MoveParkPrefix + hex.EncodeToString(sum[:8]) + "-"
}

func parkedName(name string, n int) string { return parkedPrefix(name) + strconv.Itoa(n) }

// isParkedName reports whether entry is one of parkedName's (or
// parkAside's random) names for name: exactly the names
// pubclass.IsMoveArtifact counts as the move's (pubclass.MoveParkSuffix).
func isParkedName(entry, name string) bool {
	rest, ok := strings.CutPrefix(entry, parkedPrefix(name))
	return ok && pubclass.MoveParkSuffix(rest)
}

// parkAside is parkHeld's first step: name, in the directory sf holds, is
// renamed with RENAME_NOREPLACE to the first free parkedName, and after
// parkAsideTries taken ones to a random parked name (rand.Text).
func parkAside(sf *os.File, name string) (string, error) {
	var err error
	for n := 1; n <= 2*parkAsideTries; n++ {
		aside := parkedName(name, n)
		if n > parkAsideTries {
			aside = parkedPrefix(name) + rand.Text()
		}
		if err = instancefs.RenameAtNoReplace(sf, name, sf, aside); err == nil {
			return aside, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return "", err
		}
	}
	return "", err
}

// retryParked is parkHeld's second step, best effort: every entry in src
// (listed through a descriptor opened without following a link) parked
// aside under name is moved into dir (moveIntoPark). Where each one ends
// up is logged, through note for a failure a later pass would repeat;
// nothing fails the caller.
func retryParked(note noticeFunc, src, name, dir string) {
	sf, err := instancefs.OpenDirBeneath(src, ".")
	if err != nil {
		note(src+"#park-list", "moves: %s could not be listed for entries parked aside: %v", src, err)
		return
	}
	defer sf.Close()
	ents, err := sf.ReadDir(-1)
	if err != nil {
		note(src+"#park-list", "moves: %s could not be listed for entries parked aside: %v", src, err)
		return
	}
	for _, e := range ents {
		if !isParkedName(e.Name(), name) {
			continue
		}
		aside := filepath.Join(src, e.Name())
		moved, err := moveIntoPark(sf, src, e.Name(), name, dir)
		switch {
		case err != nil && moved == "":
			note(aside+"#park-move", "moves: %s (parked from %s) stays where it is: it could not be moved into %s: %v", aside, filepath.Join(src, name), dir, err)
		case err != nil:
			note(aside+"#park-move", "moves: %s (parked from %s) is now %s, but a sync after the move failed: %v", aside, filepath.Join(src, name), moved, err)
		}
	}
}

// moveIntoPark moves aside, in src (open as sf), into dir under name, or
// name.parked-<n> when that is taken (a random copy name after
// parkAsideTries). Every directory from src down to dir is made with
// mkdirat and opened without following a link, and synced before the
// rename; the rename is RENAME_NOREPLACE between the two descriptors, and
// both are synced after it. It returns where the entry now is when the
// rename was done, even if a sync after it then failed, and "" when it
// was not: the entry is still at aside.
func moveIntoPark(sf *os.File, src, aside, name, dir string) (string, error) {
	chain, err := ensureDirsBeneath(src, dir)
	if err != nil {
		return "", err
	}
	df, err := instancefs.OpenDirBeneath(dir, ".")
	if err != nil {
		return "", err
	}
	defer df.Close()
	for _, d := range chain {
		switch d {
		case dir:
			err = envSync(d, df)
		case src:
			err = envSync(d, sf)
		default:
			err = syncDirBeneath(d)
		}
		if err != nil {
			return "", err
		}
	}
	to := name
	for n := 1; ; n++ {
		err = instancefs.RenameAtNoReplace(sf, aside, df, to)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrExist) || n > 2*parkAsideTries {
			return "", err
		}
		to = name + parkCopySep + strconv.Itoa(n)
		if n > parkAsideTries {
			to = name + parkCopySep + rand.Text()
		}
	}
	moved := filepath.Join(dir, to)
	log.Printf("moves: moved %s into %s", filepath.Join(src, aside), moved)
	if err := envSync(dir, df); err != nil {
		return moved, err
	}
	return moved, envSync(src, sf)
}

// parkTerminal reports a park or extraction error a later pass would meet
// again (renameTerminal: a permission refusal, EXDEV, EBUSY, a read-only
// filesystem; or a name too long): the item fails, with the entry left
// where it was, so an abort can act, rather than wait on it for ever.
func parkTerminal(err error) bool {
	return renameTerminal(err) || errors.Is(err, syscall.ENAMETOOLONG)
}

// parkFailed records a park or extraction error: failed when it is
// terminal (parkTerminal), otherwise waiting for a later pass.
func (r *landRun) parkFailed(id, reason string, err error) {
	if parkTerminal(err) {
		r.landFailErr(id, reason, err)
		return
	}
	r.landWaitErr(id, reason, err)
}

// ensureDirsBeneath makes every directory from root down to dir, each with
// mkdirat beneath its parent and refusing a link or anything else that is
// not a directory, and returns them from dir up to root.
func ensureDirsBeneath(root, dir string) ([]string, error) {
	rel, err := filepath.Rel(root, dir)
	if err != nil || !filepath.IsLocal(rel) {
		return nil, fmt.Errorf("moves: the park directory %s is not beneath %s", dir, root)
	}
	chain := []string{root}
	cur := root
	for _, c := range strings.Split(rel, string(filepath.Separator)) {
		if _, err := instancefs.EnsureDirBeneath(cur, c, 0o700); err != nil {
			return nil, err
		}
		cur = filepath.Join(cur, c)
		chain = append(chain, cur)
	}
	slices.Reverse(chain)
	return chain, nil
}

// syncDirBeneath syncs d, opened as a directory without following a link
// at any component: a link or a FIFO there is an error, never a wait on it
// or a sync of some other directory.
func syncDirBeneath(d string) error {
	f, err := instancefs.OpenDirBeneath(d, ".")
	if err != nil {
		return err
	}
	defer f.Close()
	return envSync(d, f)
}

// syncPark syncs src, the directory a parked entry left (the data
// directory), opened as syncDirBeneath opens it, and returns its error: that
// sync is what makes a park durable, since parkHeld's first step renames
// the entry within src. The park directory is synced first, best effort,
// as moving an entry into it is: a failure there goes to note, and the
// directory is skipped when there is none, or when a link or something
// that is not a directory is on its path, which is never followed or
// waited on.
func syncPark(note noticeFunc, dir, src string) error {
	f, err := instancefs.OpenDirBeneath(dir, ".")
	switch {
	case errors.Is(err, os.ErrNotExist):
	case errors.Is(err, instancefs.ErrSymlink) || errors.Is(err, instancefs.ErrNotDir) || errors.Is(err, syscall.ENOTDIR):
		note(dir+"#park-sync", "moves: %s is not a directory; nothing was parked there to sync: %v", dir, err)
	case err != nil:
		note(dir+"#park-sync", "moves: %s could not be opened to sync it: %v", dir, err)
	default:
		if err := envSync(dir, f); err != nil {
			note(dir+"#park-sync", "moves: %s could not be synced: %v", dir, err)
		}
		f.Close()
	}
	return syncDirBeneath(src)
}

// parkEnvAndTwins parks the env file at envPath into dir (parkHeld) and
// then, best effort, any staging name that is a second name of the very
// inode it parked (archive.EnvStagingTwins): what a crash between
// ExtractKeepEnv's link and its removal of the staged name leaves. The
// landing does not need them gone, since the env file it publishes next is
// a fresh inode with one name; they are parked only so a copy of the env
// file is not left in the data directory under a hidden name. Looking for
// them, or parking one, never fails the pass: it is logged. Nothing is
// unlinked.
func parkEnvAndTwins(note noticeFunc, envPath, dir string) error {
	twins, terr := archive.EnvStagingTwins(envPath)
	if terr != nil {
		log.Printf("moves: the staging names beside %s could not be looked for: %v", envPath, terr)
	}
	if err := parkHeld(note, envPath, dir); err != nil {
		return err
	}
	for _, t := range twins {
		if err := parkHeld(note, t, dir); err != nil {
			log.Printf("moves: the staging name %s could not be parked: %v", t, err)
		}
	}
	return nil
}

// landingItemsOnly keeps the items a target report may carry.
func landingItemsOnly(in map[string]moves.Check) map[string]moves.Check {
	if len(in) == 0 {
		return nil
	}
	out := map[string]moves.Check{}
	for id, c := range in {
		if owner, ok := moves.OfflineItemOwner(id); ok && owner == moves.OfflineOwnerLanding {
			out[id] = c
		}
	}
	return out
}

// prevTargetReport is this box's last target report for the move: nil when
// there is none, and one that names everything a landing writes when what is
// there cannot be trusted (it does not parse or validate, or its host, move,
// role and box are not the key it was read from). A read that fails for any
// other reason than the report being absent is the error, never "no report":
// the report may be the only evidence that the move was admitted
// (admitLegacy), so a caller must not go on to write over it.
func (w *movesWorker) prevTargetReport(ctx context.Context, s release.Store, host, op string) (*moves.OfflineReport, error) {
	key := moves.OfflineReportKey(host, op, moves.OfflineRoleTarget, w.cfg.Box)
	if key == "" {
		return nil, nil
	}
	body, _, err := s.Get(ctx, key)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("offline move %s: %s: read this box's last report: %w", op, host, err)
	}
	var r moves.OfflineReport
	if json.Unmarshal(body, &r) != nil || moves.ValidateOfflineReport(r) != nil ||
		r.Host != host || r.Op != op || r.Role != moves.OfflineRoleTarget || moves.OfflineReportKey(r.Host, r.Op, r.Role, r.Box) != key {
		// This box wrote something and what it said is lost, so it stands
		// for a landing that wrote all it writes: the revert undoes that,
		// and replaces the report the finish door cannot read.
		return &moves.OfflineReport{Op: op, Host: host, Box: w.cfg.Box, Role: moves.OfflineRoleTarget, Phase: moves.OfflinePhaseLanded,
			Held: true, Lands: landingPaths(w.cfg.DataDir, host, op)}, nil
	}
	return &r, nil
}

// landStore is this box's own data bucket (moveCfg.Mirror for its own
// region): the staged replica, the archive, the timers snapshot and the
// source's env report.
func (w *movesWorker) landStore(ctx context.Context) (lease.MirrorStore, error) {
	if w.cfg.Mirror == nil || w.cfg.OwnBucket == "" {
		return nil, errors.New("offline move: no data bucket on this box")
	}
	return w.mirror(ctx, w.cfg.OwnBucketRegion)
}

// landRun is one landing pass's state.
type landRun struct {
	w    *movesWorker
	s    release.Store
	rec  provision.Record
	m    *provision.MoveState
	host string
	seal moves.OfflineReport
	rt   *registry.Route
	prev *moves.OfflineReport
	// announced is what this pass told the finish door it lands (announce).
	announced []string

	items map[string]moves.Check
	hard  bool // an item failed in a way the next pass will not clear by itself
	// staged is the staged replica's listing as verified this pass (the
	// report's Staged): the db item restores once per listing.
	staged map[string]moves.StagedObject
	// crashed is the test seam's crash inside an item (landCrash).
	crashed error

	st       lease.MirrorStore
	arch     *offlineArchive
	archErr  error
	archHard bool
	// ins is arch's inspection once VerifyInspect has passed this pass.
	ins *archive.Inspection
}

// offlineArchive is the move's archive in this box's bucket, read once per
// pass and only when an item needs it.
type offlineArchive struct {
	manifest archive.Manifest
	sealed   []byte
}

func (r *landRun) cfg() moveCfg { return r.w.cfg }

func (r *landRun) ok(id string) { r.items[id] = moves.Check{OK: true} }

// landWait records an item not yet OK that a later pass may make OK. reason is
// a recorded sentence.
func (r *landRun) landWait(id, reason string) { r.items[id] = moves.Check{Reason: reason} }

// landWaitErr is landWait for an item an error stopped this pass: the error is the
// box's log line, never the reason.
func (r *landRun) landWaitErr(id, reason string, err error) {
	r.w.notice(r.host+"#offline-land-"+id, "moves: %s: offline move %s: %s: %s: %v", r.host, r.m.ID, id, reason, err)
	r.items[id] = moves.Check{Reason: reason}
}

// landFail records a mismatch with the seal: the report's phase becomes failed.
func (r *landRun) landFail(id, reason string) {
	r.items[id] = moves.Check{Reason: reason}
	r.hard = true
}

// generationsAtTarget is the db item's reason when the target keeps the
// instance's own location in the storage-generations layout.
const generationsAtTarget = "the target region already has region HA data for this instance. moves do not support that yet"

// failKey is the notice key of a refusal of item id. It is never a wait's,
// which would hide the refusal for a minute. cause tells the item's refusals
// apart, and is fixed text so the keys stay few.
func (r *landRun) failKey(id, cause string) string {
	return r.host + "#offline-land-failed-" + id + "-" + cause
}

// landFailErr is landFail with the error behind it logged on the box.
func (r *landRun) landFailErr(id, reason string, err error) {
	r.w.notice(r.failKey(id, reason+backupCause(err)), "moves: %s: offline move %s: %s: %s: %v", r.host, r.m.ID, id, reason, err)
	r.landFail(id, reason)
}

func (r *landRun) isOK(id string) bool { return r.items[id].OK }

func (r *landRun) filesDir() string   { return filepath.Join(r.cfg().DataDir, r.host) }
func (r *landRun) envPath() string    { return filepath.Join(r.cfg().DataDir, r.host+".env") }
func (r *landRun) configPath() string { return filepath.Join(r.cfg().DataDir, r.host+".config.env") }
func (r *landRun) beforeDir() string {
	return moves.OfflineParkDir(r.cfg().DataDir, r.host, r.m.ID, moves.OfflineParkTargetBefore)
}

// landReport ensures every landing item and returns the pass (what open goes
// on from), the target report with its phase (landed, or failed on a
// mismatch), and whether every item is OK.
// Items wait, never fail, for what a later pass can mend (an S3 error, a row
// not minted yet, a render that could not run); they fail on a mismatch with
// the seal.
func (w *movesWorker) landReport(ctx context.Context, s release.Store, rec provision.Record) (*landRun, moves.OfflineReport, bool, error) {
	cfg := w.cfg
	r := &landRun{w: w, s: s, rec: rec, m: rec.Move, host: rec.Host, items: map[string]moves.Check{}}
	prev, err := w.prevTargetReport(ctx, s, r.host, r.m.ID)
	if err != nil {
		return nil, moves.OfflineReport{}, false, err
	}
	r.prev = prev
	if err := r.admitLegacy(ctx); err != nil {
		return nil, moves.OfflineReport{}, false, err
	}
	rt, err := w.offlineRow(r.host)
	if err != nil {
		return nil, moves.OfflineReport{}, false, err
	}
	r.rt = rt
	r.row()
	if r.isOK("row") && (prev == nil || len(prev.Lands) == 0) {
		if stays, err := r.announce(ctx); err != nil || !stays {
			return nil, moves.OfflineReport{}, false, err
		}
	}
	// admitted: this pass admitted the move from its admission record
	// (confirmed this pass, or by this agent on an earlier one and kept in
	// memory) and then ran every landing item, so its report names that
	// admission (OfflineReport.Admission), which the open door wants.
	admitted := r.isOK("row") && r.readSeal(ctx) && r.admit(ctx)
	if admitted {
		// In this order: files before config and the env check (the key is
		// read from both files), config before the env pin.
		for _, step := range []struct {
			id  string
			run func()
		}{
			{"warm-cache", r.warmCache},
			{"key-adoption", r.keyAdoption},
			{"lease", func() { r.lease(ctx) }},
			{"db", func() { r.db(ctx) }},
			{"files", func() { r.files(ctx) }},
			{"config", func() { r.config(ctx) }},
			{"env", r.env},
			{"env-pin", func() { r.envPin(ctx) }},
			{"timers", func() { r.timers(ctx) }},
			{"next-due", r.nextDue},
			{"replication", r.replication},
			{"release", func() { r.release(ctx) }},
		} {
			step.run()
			if err := errors.Join(r.crashed, w.landCrash(step.id)); err != nil {
				return nil, moves.OfflineReport{}, false, err
			}
		}
	}
	for _, it := range moves.OfflineOwned(moves.OfflineOwnerLanding) {
		if _, done := r.items[it.ID]; done {
			continue
		}
		if r.isOK("row") {
			r.landWait(it.ID, "not checked: the seal could not be used")
		} else {
			r.landWait(it.ID, "not checked: the row is not held for this move")
		}
	}
	phase := moves.OfflinePhaseLanded
	if r.hard {
		phase = moves.OfflinePhaseFailed
	}
	out := moves.OfflineReport{
		Op: r.m.ID, Host: r.host, Box: cfg.Box, Role: moves.OfflineRoleTarget, Phase: phase, At: cfg.now().UTC(), Items: r.items,
		Held: r.rt != nil && r.rt.HoldOp == r.m.ID && registry.IsHold(r.rt.Status), RowPresent: r.rt != nil,
		LocalDB: r.anyWarm(), Files: isDir(r.filesDir()), Env: lexists(r.envPath()), Staged: r.staged,
	}
	if r.rt != nil {
		out.NextDue, out.Replication = r.rt.NextDue, r.rt.Replication
	}
	switch {
	case out.Held:
		out.Lands = r.lands()
	case r.announced != nil:
		// The row went to another operation after this pass said what it
		// lands, and it may have landed some of it.
		out.Lands = r.announced
	case prev != nil && prev.Held && len(prev.Lands) == 0:
		// A move an older agent landed: its report names no paths.
		out.Lands = r.lands()
	case prev != nil:
		// What an earlier pass may have written is still this box's to
		// undo, whatever became of the row.
		out.Lands = prev.Lands
	}
	if admitted {
		out.Admission = r.admission().Seal
	}
	ok, _ := out.ItemsOK(moves.OfflineOwnerLanding)
	return r, out, ok, nil
}

// landingPaths is what the landing of host by move op may write on a box with
// this data directory: the files directory, the env and config files, the
// names an interrupted extraction or render leaves beside them
// (parkStagingLeftovers, renderTmpSuffix), and the move's own work directory.
func landingPaths(dataDir, host, op string) []string {
	files := filepath.Join(dataDir, host)
	env, config := files+".env", files+".config.env"
	return []string{files, env, config, config + renderTmpSuffix,
		filepath.Join(dataDir, archive.FilesStagingPrefix(files)+"*"), filepath.Join(dataDir, archive.EnvStagingPrefix(env)+"*"),
		filepath.Dir(moves.OfflineParkDir(dataDir, host, op, moves.OfflineParkTargetBefore))}
}

func (r *landRun) lands() []string { return landingPaths(r.cfg().DataDir, r.host, r.m.ID) }

// announce writes this box's report of what it is about to land before any of
// it is written, and only then reads the record again: false means the move
// went back meanwhile, and nothing is landed. So a landing that wrote anything
// has a report the finish door sees, whenever the abort came: an abort after
// the read finds the report there, and one before it stops the landing here
// (amadan #2197). An error (the report or the record) also lands nothing, and
// the next pass tries again. A later pass needs neither: its report is there,
// and an aborted move does not end while this box is up and has not gone back.
func (r *landRun) announce(ctx context.Context) (stays bool, err error) {
	r.announced = r.lands()
	if err := writeOfflineReport(ctx, r.s, moves.OfflineReport{
		Op: r.m.ID, Host: r.host, Box: r.cfg().Box, Role: moves.OfflineRoleTarget, Phase: moves.OfflinePhaseLanded, At: r.cfg().now().UTC(),
		Items: maps.Clone(r.items), Held: true, RowPresent: true, Lands: r.announced,
	}); err != nil {
		return false, err
	}
	rec, err := judgedRecord(ctx, r.s, r.cfg().Judge, r.rec.Account, r.rec.App, r.host)
	if err != nil {
		return false, fmt.Errorf("offline move %s: %s: read the record before landing: %w", r.m.ID, r.host, err)
	}
	return rec.Move != nil && rec.Move.ID == r.m.ID && rec.Move.State == r.m.State && rec.Region == r.rec.Region, nil
}

// row: the reconciled row exists, held "landing" by this move, at flat paths.
func (r *landRun) row() {
	rt := r.rt
	switch {
	case rt == nil:
		r.landWait("row", "no row yet: reconcile mints it held")
	case rt.HoldOp != "" && rt.HoldOp != r.m.ID:
		r.landFail("row", "the row is held by another operation")
	case rt.HoldOp != r.m.ID || rt.Status != "landing":
		r.landWait("row", "the row is not held landing by this move yet")
	case provision.NestedPaths(r.cfg().DataDir, *rt):
		r.landFail("row", "the row's paths are nested, and an offline move lands flat rows only")
	default:
		r.ok("row")
	}
}

// readSeal reads seal.json and checks it against the record's evidence:
// the key and the sha256 of the exact bytes the sealer wrote, once.
func (r *landRun) readSeal(ctx context.Context) bool {
	src := r.m.Source
	if src == nil || src.Evidence == "" {
		r.landFailAll("the record carries no seal evidence")
		return false
	}
	key := moves.OfflineSealKey(r.host, r.m.ID)
	raw, _, err := r.s.Get(ctx, key)
	if errors.Is(err, os.ErrNotExist) {
		r.landFailAll("the seal is missing")
		return false
	}
	if err != nil {
		r.w.notice(r.host+"#offline-land-seal", "moves: %s: offline move %s: read %s: %v", r.host, r.m.ID, key, err)
		r.landWaitAll("the seal could not be read")
		return false
	}
	if moves.OfflineSealEvidence(r.host, r.m.ID, raw) != src.Evidence {
		r.landFailAll("the seal is not the one the record names")
		return false
	}
	var seal moves.OfflineReport
	if err := json.Unmarshal(raw, &seal); err != nil {
		r.landFailAll("the seal does not decode")
		return false
	}
	if err := moves.ValidateOfflineSeal(seal, r.host, r.m.ID); err != nil {
		r.w.notice(r.failKey("seal", "invalid"), "moves: %s: offline move %s: the seal: %v", r.host, r.m.ID, err)
		r.landFailAll("the seal is not a valid seal of this move")
		return false
	}
	r.seal = seal
	return true
}

// landFailAll fails every item but row for a seal that cannot be used.
func (r *landRun) landFailAll(reason string) {
	for _, it := range moves.OfflineOwned(moves.OfflineOwnerLanding) {
		if it.ID != "row" {
			r.landFail(it.ID, reason)
		}
	}
}

func (r *landRun) landWaitAll(reason string) {
	for _, it := range moves.OfflineOwned(moves.OfflineOwnerLanding) {
		if it.ID != "row" {
			r.landWait(it.ID, reason)
		}
	}
}

// warmPaths are the local database artifacts a box could trust as a warm
// cache for the host: dbArtifacts of the default flat database and of the
// row's.
func (r *landRun) warmPaths() []string {
	dbs := []string{provision.DefaultDBPath(r.cfg().DataDir, r.host)}
	if r.rt != nil && r.rt.DBPath != "" && r.rt.DBPath != dbs[0] {
		dbs = append(dbs, r.rt.DBPath)
	}
	var out []string
	for _, db := range dbs {
		out = append(out, dbArtifacts(db)...)
	}
	return out
}

func (r *landRun) anyWarm() bool {
	for _, p := range r.warmPaths() {
		if lexists(p) {
			return true
		}
	}
	return false
}

// pathStillThere is an item's reason when the box still holds something of the
// host's that the landing does not move out of the way.
const pathStillThere = "a path the target held for the host is still there"

// ensureAbsent renames every present path into target-before and reports
// the item from what is left.
func (r *landRun) ensureAbsent(id string, paths []string) {
	dir := r.beforeDir()
	for _, p := range paths {
		if !lexists(p) {
			continue
		}
		if err := parkInto(p, dir); err != nil {
			r.landWaitErr(id, "a path the target held for the host could not be parked", err)
			return
		}
	}
	for _, p := range paths {
		if lexists(p) {
			r.landWait(id, pathStillThere)
			return
		}
	}
	r.ok(id)
}

// warmCache: no local database or meta directory for the host. The row is
// held, so what is here either predates the move, and would win over the
// moved copy on the first wake, or was put here by an open that stopped
// before its marker, and the wake restores from the location instead.
func (r *landRun) warmCache() { r.ensureAbsent("warm-cache", r.warmPaths()) }

// keyAdoption: no instance-key adoption record (written only for claim
// launches; never carried).
func (r *landRun) keyAdoption() {
	r.ensureAbsent("key-adoption", []string{filepath.Join(r.cfg().DataDir, r.host+instancekey.AdoptionSuffix)})
}

// lease: the target bucket's lock for the host is absent, a lifted
// tombstone, or an ordinary lease that has expired. A tombstone of another
// move is lifted. Nothing here ever takes the lease. Expiry is read on the
// wall clock, as the lease package reads it.
func (r *landRun) lease(ctx context.Context) {
	cfg := r.cfg()
	loc := activator.HibernatePrefix(cfg.OwnPrefix, r.host)
	_, owner, expires, err := lease.LockState(ctx, cfg.OwnBucket, loc, cfg.OwnBucketRegion)
	if err != nil {
		r.landWaitErr("lease", "the target's lock could not be read", err)
		return
	}
	switch {
	case owner == "" && expires.IsZero():
		r.ok("lease")
		return
	case lease.IsLiftedTombstone(owner, expires):
		r.ok("lease")
		return
	case owner == moves.TombstoneOwner(r.m.ID):
		r.landFail("lease", "the target's lock is this move's own tombstone")
		return
	case !strings.HasPrefix(owner, lease.TombstonePrefix):
		if time.Now().After(expires) {
			r.ok("lease")
			return
		}
		r.w.notice(r.host+"#offline-land-lease", "moves: %s: offline move %s: the target's lock is held by %s until %s", r.host, r.m.ID, owner, expires.UTC().Format(time.RFC3339))
		r.landWait("lease", "a writer holds the target's lock")
		return
	}
	stale := owner
	if _, err := lease.LiftTombstone(ctx, cfg.OwnBucket, loc, cfg.OwnBucketRegion, func(o string) bool { return o == stale }); err != nil {
		r.landWaitErr("lease", "a stale tombstone in the target's bucket could not be lifted", err)
		return
	}
	_, owner, expires, err = lease.LockState(ctx, cfg.OwnBucket, loc, cfg.OwnBucketRegion)
	if err != nil {
		r.landWaitErr("lease", "the target's lock could not be read", err)
		return
	}
	if (owner == "" && expires.IsZero()) || lease.IsLiftedTombstone(owner, expires) {
		log.Printf("moves: %s: offline move %s: lifted the stale tombstone %s in the target's bucket", r.host, r.m.ID, stale)
		r.ok("lease")
		return
	}
	r.landWait("lease", "the target's lock is still held after the lift")
}

func (r *landRun) store(ctx context.Context) (lease.MirrorStore, error) {
	if r.st != nil {
		return r.st, nil
	}
	st, err := r.w.landStore(ctx)
	if err != nil {
		return nil, err
	}
	r.st = st
	return st, nil
}

// stagedObjects is a listing of prefix in the form the seal records.
func stagedObjects(objs map[string]lease.MirrorObject, prefix string) map[string]moves.StagedObject {
	out := make(map[string]moves.StagedObject, len(objs))
	for k, o := range objs {
		out[strings.TrimPrefix(k, prefix)] = moves.StagedObject{Size: o.Size, ETag: o.ETag}
	}
	return out
}

// stagedDiff describes how got differs from want, "" when equal: a log line.
func stagedDiff(want, got map[string]moves.StagedObject) string {
	var missing, extra, changed []string
	for k, w := range want {
		g, ok := got[k]
		switch {
		case !ok:
			missing = append(missing, k)
		case g.Size != w.Size || g.ETag != w.ETag:
			changed = append(changed, k)
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			extra = append(extra, k)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	sort.Strings(changed)
	if len(missing)+len(extra)+len(changed) == 0 {
		return ""
	}
	return fmt.Sprintf("missing %v, extra %v, changed %v", missing, extra, changed)
}

// db: the staged replica (moves.OfflineReplicaPrefix) is exactly what the
// seal staged, its newest TXID (replicaPosition, the sealer's own rule) is
// the seal's FinalTXID, its listing is one a restore can start from and
// finish (lease.ListedCopy.Restorable), this box may fill the host's own
// location, and the replica restores clean (restoreOnce, which keeps the
// checked file for open). The restore runs once per listing: the verified
// listing is the report's Staged, and a pass whose listing equals the last
// report's, with db OK there and the file still here, does not restore again.
// The report is this move's, so the seal it was verified against is the same
// immutable one.
//
// Once the location is promoted it is the instance's, and the staged copy is
// neither checked nor restored.
func (r *landRun) db(ctx context.Context) {
	cfg := r.cfg()
	promoted, err := offlinePromoted(ctx, r.s, r.promotedRecord())
	if err != nil {
		r.landWaitErr("db", "the staged replica could not be verified this pass", err)
		return
	}
	if promoted {
		r.ok("db")
		return
	}
	st, err := r.store(ctx)
	if err != nil {
		r.landWaitErr("db", "the staged replica could not be listed", err)
		return
	}
	prefix := moves.OfflineReplicaPrefix(r.host, r.m.ID)
	objs, err := st.List(ctx, cfg.OwnBucket, prefix)
	if err != nil {
		r.landWaitErr("db", "the staged replica could not be listed", err)
		return
	}
	got := stagedObjects(objs, prefix)
	if len(r.seal.Staged) == 0 {
		r.landFail("db", "the seal staged nothing")
		return
	}
	if diff := stagedDiff(r.seal.Staged, got); diff != "" {
		r.w.notice(r.failKey("db", "differs"), "moves: %s: offline move %s: the staged replica differs from the seal's: %s", r.host, r.m.ID, diff)
		r.landFail("db", "the staged replica is not the one the seal staged")
		return
	}
	if final := replicaPosition(objs, prefix); final != r.seal.FinalTXID {
		r.w.notice(r.failKey("db", "position"), "moves: %s: offline move %s: the staged replica ends at TXID %d, the seal at %d", r.host, r.m.ID, final, r.seal.FinalTXID)
		r.landFail("db", "the staged replica does not end at the sealed position")
		return
	}
	// What the first wake would refuse, asked while the move can still go
	// back: a chain no restore can start from or finish, a file too short to
	// be one, or two formats side by side, where the one a cold wake takes
	// depends on their times.
	switch err := lease.ClassifyListing(prefix, objs).Restorable(ctx); {
	case errors.Is(err, lease.ErrNoRestorableBackup):
		r.landFailErr("db", "the staged replica does not restore clean", err)
		return
	case err != nil:
		r.landWaitErr("db", "the staged replica could not be verified this pass", err)
		return
	}
	// Asked here, while the move can still go back: open fills the location.
	switch err := cfg.refuseGenerationsMove(ctx, cfg.OwnBucket, r.ownLocation(), cfg.OwnBucketRegion); {
	case errors.Is(err, lease.ErrGenerationsMove):
		r.landFailErr("db", generationsAtTarget, err)
		return
	case err != nil:
		r.landWaitErr("db", "the staged replica could not be verified this pass", err)
		return
	}
	if p := r.prev; p != nil && p.Items["db"].OK && reflect.DeepEqual(p.Staged, got) && lexists(r.warmFile()) {
		r.staged = got
		r.ok("db")
		return
	}
	switch err := r.restoreOnce(ctx, prefix); {
	case errors.Is(err, lease.ErrNoRestorableBackup):
		r.landFailErr("db", "the staged replica does not restore clean", err)
		return
	case err != nil:
		r.landWaitErr("db", "the staged replica could not be verified this pass", err)
		return
	}
	r.crashed = r.w.landCrash("restored")
	r.staged = got
	r.ok("db")
}

// readArchive fetches the move's archive and its manifest from this box's
// bucket (the sealer's offlineArchiveSealed and offlineArchiveManifest
// under the move's archive prefix), once per pass and only when an item
// needs it. hard is a manifest that is not the seal's.
func (r *landRun) readArchive(ctx context.Context) (*offlineArchive, bool, error) {
	if r.arch != nil || r.archErr != nil {
		return r.arch, r.archHard, r.archErr
	}
	r.arch, r.archHard, r.archErr = r.fetchArchive(ctx)
	return r.arch, r.archHard, r.archErr
}

func (r *landRun) fetchArchive(ctx context.Context) (*offlineArchive, bool, error) {
	body, err := r.object(ctx, offlineArchiveManifest)
	if err != nil {
		return nil, false, err
	}
	out := &offlineArchive{}
	if err := json.Unmarshal(body, &out.manifest); err != nil {
		return nil, true, fmt.Errorf("the archive manifest: %w", err)
	}
	am := out.manifest
	if am.Op != r.m.ID || am.Plain != r.seal.FilesPlain || (r.seal.FilesSealed != "" && am.Sealed != r.seal.FilesSealed) {
		return nil, true, fmt.Errorf("the archive manifest names op %s, plain %s, sealed %s", am.Op, am.Plain, am.Sealed)
	}
	if out.sealed, err = r.object(ctx, offlineArchiveSealed); err != nil {
		return nil, false, err
	}
	return out, false, nil
}

// object reads one of the sealer's objects under the move's archive prefix
// in this box's bucket.
func (r *landRun) object(ctx context.Context, name string) ([]byte, error) {
	st, err := r.store(ctx)
	if err != nil {
		return nil, err
	}
	return st.Get(ctx, r.cfg().OwnBucket, moves.OfflineArchivePrefix(r.host, r.m.ID)+name)
}

// filesMatch reports whether the flat files directory and <host>.env are
// the seal's, by the archive's own plaintext digest over the pair. A seal
// of a host with no files directory carries no files/ entry at all and
// requires no file; extraction then leaves an empty directory, whose digest
// with the env file is the seal's. A seal with no env file is matched
// without the env path, so nothing here reads what the target holds there:
// files parks it, and the env item waits while anything is there. A files
// directory its owner may not read, write and search (filesRootUsable) is
// never the seal's.
func (r *landRun) filesMatch() bool {
	if !filesRootUsable(r.filesDir()) {
		return false
	}
	envPath := r.envPath()
	if r.seal.EnvSHA256 == "" {
		envPath = ""
	}
	plain, err := r.plainDigest(envPath)
	return err == nil && plain == r.seal.FilesPlain
}

// plainDigest is archive.PlainDigest of the files directory (and the env
// file at envPath, when it is not ""), with the files directory opened as
// a root without following a link at any component and without blocking
// on what is there (instancefs.OpenRootBeneath): a FIFO or a link swapped
// in after filesRootUsable's Lstat is an error, never waited on or
// followed.
func (r *landRun) plainDigest(envPath string) (string, error) {
	root, err := instancefs.OpenRootBeneath(r.cfg().DataDir, r.host)
	if err != nil {
		return "", err
	}
	defer root.Close()
	return archive.PlainDigestRoot(root, envPath)
}

// filesTreeMatches reports whether the files directory alone, without the
// env file, is the archive's files tree (archive.Inspection.FilesPlain).
func (r *landRun) filesTreeMatches(want string) bool {
	if !filesRootUsable(r.filesDir()) {
		return false
	}
	plain, err := r.plainDigest("")
	return err == nil && plain == want
}

// filesRootUsable reports whether p is a directory (not a link to one)
// whose owner may read, write and search it. The archive does not carry
// the files directory's own mode: extraction publishes a fresh one 0755,
// or gives an existing empty one's mode to the tree it publishes, so an
// existing directory without its owner's rwx is parked rather than kept
// (nonEmptyOrNotDir) or extracted into.
func filesRootUsable(p string) bool {
	st, err := envLstat(p)
	return err == nil && st.IsDir() && st.Mode().Perm()&0o700 == 0o700
}

// verified is the move's archive, fetched (readArchive) and verified with
// its inspection (archive.VerifyInspect) once per pass. When it cannot be,
// the files item's reason is recorded and ok is false.
func (r *landRun) verified(ctx context.Context) (a *offlineArchive, ins archive.Inspection, ok bool) {
	if r.ins != nil {
		return r.arch, *r.ins, true
	}
	cfg := r.cfg()
	if cfg.ConfigKeys.P256() == nil {
		r.landWait("files", "this box holds no CARLOS_SECRETS_KEY to open the archive with")
		return nil, ins, false
	}
	a, hard, err := r.readArchive(ctx)
	switch {
	case err != nil && hard:
		r.landFailErr("files", "the archive is not the one the seal names", err)
		return nil, ins, false
	case err != nil:
		r.landWaitErr("files", "the archive could not be read", err)
		return nil, ins, false
	}
	bind := appconfig.Binding{Account: r.rec.Account, App: r.rec.App}
	ins, err = archiveVerifyInspect(bytes.NewReader(a.sealed), a.manifest, cfg.ConfigKeys, bind)
	if err != nil {
		r.landFailErr("files", "the archive does not verify", err)
		return nil, ins, false
	}
	r.ins = &ins
	return a, ins, true
}

// admit is the landing's admission, run once a seal is read and before any
// item: the move's archive verifies, and holds no entry its owner could not
// read once it lands (archive.Inspection.Unreadable, a seal from a source
// that did not refuse it). Until it is admitted no item runs, so nothing
// the target holds is parked by any of them (warm-cache, key-adoption,
// files) and no seal is accepted, by the files item's matching shortcut
// included; an archive that is refused fails the files item.
//
// The verdict is durable: once the archive is admitted, this box writes
// an admission record (moves.OfflineAdmission, at moves.OfflineAdmissionKey,
// create-only, bound to the host, the move, this box and the seal's
// evidence, which pins the seal and so the archive), and a later pass,
// after an agent restart included, admits the move from that record
// without the archive, whatever any report since then said. The files
// themselves are still checked on every pass. A move landed by a binary
// that wrote no record already has one by now (admitLegacy). Until the
// record is written the move is not admitted: a record that cannot be
// written leaves the files item waiting ("not checked: the seal could not
// be used", with the error in the box's log) and is tried again on the
// next pass, so no report counts every item OK and the console's open door,
// which also wants the record, refuses. A record that cannot be read
// leaves the archive to admit the move. The verdict is also kept in memory,
// one entry per host (movesWorker.landAdmitted), so a pass does not read
// the record again.
func (r *landRun) admit(ctx context.Context) bool {
	want := r.admission()
	if got, ok := r.w.landAdmitted.Load(r.host); ok && got == want {
		return true
	}
	if r.readAdmission(ctx, want) {
		r.w.landAdmitted.Store(r.host, want)
		return true
	}
	_, ins, ok := r.verified(ctx)
	if !ok {
		return false
	}
	if ins.Unreadable != nil {
		// Extracting it would land entries the digest cannot read back,
		// and every pass after would park them and extract them again.
		r.landFailErr("files", "the archive could not be extracted", ins.Unreadable)
		return false
	}
	if err := r.writeAdmission(ctx, want); err != nil {
		r.w.notice(r.host+"#offline-land-admitted", "moves: %s: offline move %s: the admission record could not be written, so the move is not admitted; the next pass tries again: %v", r.host, r.m.ID, err)
		return false
	}
	r.w.landAdmitted.Store(r.host, want)
	return true
}

// admitLegacy runs first in every landing pass, before the row and the
// seal are read. A move landed by a binary that wrote no admission record
// has one piece of evidence that its archive was admitted: this box's last
// report (prev) counting the files item OK. Every pass rewrites that
// report, so before anything else can, the evidence becomes the record.
// Until the record is confirmed (in memory, read, or written now) the pass
// stops with an error, so no report is written over the evidence: the
// caller writes one only from landReport's result.
func (r *landRun) admitLegacy(ctx context.Context) error {
	if r.prev == nil || !r.prev.Items["files"].OK || r.m.Source == nil || r.m.Source.Evidence == "" {
		return nil
	}
	want := r.admission()
	if got, ok := r.w.landAdmitted.Load(r.host); ok && got == want {
		return nil
	}
	if r.readAdmission(ctx, want) {
		r.w.landAdmitted.Store(r.host, want)
		return nil
	}
	if err := r.writeAdmission(ctx, want); err != nil {
		return fmt.Errorf("offline move %s: %s: this box's last report is the only evidence the move was admitted, and its admission record could not be written: %w", r.m.ID, r.host, err)
	}
	r.w.landAdmitted.Store(r.host, want)
	return nil
}

// admission is this pass's admission record: the seal's evidence is the
// record's, so a record admits only a pass that read that seal.
func (r *landRun) admission() moves.OfflineAdmission {
	a := moves.OfflineAdmission{V: moves.OfflineAdmissionVersion, Host: r.host, Op: r.m.ID, Box: r.cfg().Box}
	if r.m.Source != nil {
		a.Seal = r.m.Source.Evidence
	}
	return a
}

// readAdmission reports whether this box's admission record for the move
// is there and is want. Absent, unreadable or another record: false; admit
// then admits by the archive, and admitLegacy by a create-only write that
// compares any record already there.
func (r *landRun) readAdmission(ctx context.Context, want moves.OfflineAdmission) bool {
	key := moves.OfflineAdmissionKey(want.Host, want.Op, want.Box)
	if key == "" {
		return false
	}
	raw, _, err := r.s.Get(ctx, key)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			r.w.notice(r.host+"#offline-land-admitted", "moves: %s: offline move %s: read %s: %v", r.host, r.m.ID, key, err)
		}
		return false
	}
	if !moves.OfflineAdmits(raw, want) {
		r.w.notice(r.host+"#offline-land-admitted", "moves: %s: offline move %s: %s is not this seal's admission, so it admits nothing", r.host, r.m.ID, key)
		return false
	}
	return true
}

// writeAdmission writes want at its key, create-only: a record already
// there is compared, never replaced.
func (r *landRun) writeAdmission(ctx context.Context, want moves.OfflineAdmission) error {
	key := moves.OfflineAdmissionKey(want.Host, want.Op, want.Box)
	if key == "" {
		return fmt.Errorf("no admission key for host %q, op %q, box %q", want.Host, want.Op, want.Box)
	}
	body, err := json.Marshal(want)
	if err != nil {
		return err
	}
	stored, created, err := putOfflineCreateOnly(ctx, r.s, key, body)
	if err != nil {
		return err
	}
	if !created && !bytes.Equal(stored, body) {
		return fmt.Errorf("%s holds another admission", key)
	}
	return nil
}

// files: <DataDir>/<host>/ and <host>.env carry the seal's plaintext digest.
// The archive was admitted before any item ran (admit). OK: left alone,
// after parking whatever is at the env path when the seal carries no env
// file. Otherwise whatever is at the env path is parked, unread, always: an
// env file is never kept, only published fresh, without replacing anything
// (ExtractKeepEnv). When the files directory alone is already the
// archive's files tree, only the env file is extracted (ExtractEnvOnly),
// so recovering the env file never parks and writes the files again;
// otherwise the files directory (when it is not an empty directory its
// owner may use) is parked too and the whole archive is extracted. Every
// park is parkHeld. An entry that appears at the env path after the park
// makes the pass wait, and the next one parks it. A park or extraction
// error a later pass would meet again fails the item (parkFailed). The item
// is OK only after the data directory has been synced on this pass, with
// target-before best effort (filesOK).
func (r *landRun) files(ctx context.Context) {
	noEnv := r.seal.EnvSHA256 == ""
	if r.filesMatch() {
		if noEnv {
			if err := parkHeld(r.w.notice, r.envPath(), r.beforeDir()); err != nil {
				r.parkFailed("files", "the env file the target held could not be parked", err)
				return
			}
		}
		r.filesOK()
		return
	}
	a, ins, ok := r.verified(ctx)
	if !ok {
		return
	}
	cfg := r.cfg()
	bind := appconfig.Binding{Account: r.rec.Account, App: r.rec.App}
	envOnly := !noEnv && r.filesTreeMatches(ins.FilesPlain)
	if !envOnly && nonEmptyOrNotDir(r.filesDir()) {
		if err := parkHeld(r.w.notice, r.filesDir(), r.beforeDir()); err != nil {
			r.parkFailed("files", "the files directory the target held could not be parked", err)
			return
		}
	}
	// A seal with no env file gives the extraction no env path: given one,
	// Extract removes whatever is there when the archive carries none.
	envPath := r.envPath()
	park := parkEnvAndTwins
	if noEnv {
		envPath, park = "", parkHeld
	}
	if err := park(r.w.notice, r.envPath(), r.beforeDir()); err != nil {
		r.parkFailed("files", "the env file the target held could not be parked", err)
		return
	}
	var err error
	if envOnly {
		err = extractSealedEnv(a, cfg, bind, envPath)
	} else {
		err = extractSealed(a, cfg, bind, r.filesDir(), envPath)
	}
	if errors.Is(err, archive.ErrEnvOccupied) {
		r.landWaitErr("files", "the env file the target held could not be parked", err)
		return
	} else if err != nil {
		r.parkFailed("files", "the archive could not be extracted", err)
		return
	}
	if envOnly {
		log.Printf("moves: %s: offline move %s: the files directory is the archive's; extracted the env", r.host, r.m.ID)
	} else {
		log.Printf("moves: %s: offline move %s: extracted the files and env", r.host, r.m.ID)
	}
	if !r.filesMatch() {
		r.landFail("files", "after extraction the files are not the seal's")
		return
	}
	r.filesOK()
}

// filesOK makes the files item OK once the data directory has been synced
// (syncPark, which syncs target-before too, best effort): whatever an
// earlier pass parked and then crashed before syncing is out of the
// host's names on disk before the landing counts it. First it retries,
// best effort, moving into target-before what an earlier pass parked
// aside under the files directory's or the env file's name
// (retryParked), so nothing it parked stays in the data directory while
// it can be moved.
func (r *landRun) filesOK() {
	dd := r.cfg().DataDir
	for _, name := range []string{r.host, r.host + ".env"} {
		retryParked(r.w.notice, dd, name, r.beforeDir())
	}
	if err := syncPark(r.w.notice, r.beforeDir(), dd); err != nil {
		r.landWaitErr("files", "a path the target held for the host could not be parked", err)
		return
	}
	r.ok("files")
}

// extractSealed opens the sealed archive and extracts it, as the Phase 1
// install does (openAndExtract): Extract admits nothing it did not read
// whole.
func extractSealed(a *offlineArchive, cfg moveCfg, bind appconfig.Binding, filesDir, envPath string) error {
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := archive.Open(bytes.NewReader(a.sealed), a.manifest.SealedDataKey, cfg.ConfigKeys, bind, pw)
		pw.CloseWithError(err)
		done <- err
	}()
	xerr := archive.ExtractKeepEnv(pr, filesDir, envPath)
	pr.CloseWithError(errors.New("extract stopped reading"))
	if oerr := <-done; oerr != nil && xerr == nil {
		xerr = oerr
	}
	return xerr
}

// extractSealedEnv is extractSealed for the env file alone
// (archive.ExtractEnvOnly), when the files directory is already the
// archive's.
func extractSealedEnv(a *offlineArchive, cfg moveCfg, bind appconfig.Binding, envPath string) error {
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := archive.Open(bytes.NewReader(a.sealed), a.manifest.SealedDataKey, cfg.ConfigKeys, bind, pw)
		pw.CloseWithError(err)
		done <- err
	}()
	xerr := archive.ExtractEnvOnly(pr, envPath)
	pr.CloseWithError(errors.New("extract stopped reading"))
	if oerr := <-done; oerr != nil && xerr == nil {
		xerr = oerr
	}
	return xerr
}

// nonEmptyOrNotDir reports a path the landing parks before Extract: one
// Extract would refuse as its files directory (present and not an empty
// directory), or an empty directory whose mode the published tree would
// take but whose owner may not read, write and search it
// (filesRootUsable). The directory is listed through a descriptor opened
// without following a link and refusing anything but a directory
// (instancefs.OpenDirBeneath), never by its path: what was swapped in
// after the Lstat (a FIFO, a link) is never waited on or followed, and is
// parked as not an empty directory.
func nonEmptyOrNotDir(p string) bool {
	st, err := envLstat(p)
	if err != nil {
		return false
	}
	if !st.IsDir() || !filesRootUsable(p) {
		return true
	}
	f, err := instancefs.OpenDirBeneath(filepath.Dir(p), filepath.Base(p))
	if err != nil {
		return true
	}
	defer f.Close()
	names, err := f.Readdirnames(1)
	return len(names) > 0 || err != nil && err != io.EOF
}

// hexFileSHA256 is the hex sha256 of a file's bytes, "" when it cannot be
// read.
func hexFileSHA256(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// sameSHA reports whether a sealed sha256 names gotHex, the bare hex form a
// box computes. The seal may carry it bare or as "sha256:<hex>"; "" names
// "" only (nothing there).
func sameSHA(want, gotHex string) bool {
	if gotHex == "" {
		return want == ""
	}
	return want == gotHex || want == "sha256:"+gotHex
}

// config: the held row's <host>.config.env rendered from the bucket bundle
// (RenderHeld, which admits the row held by this move and writes a
// move-bound ack). OK when the file holds the rendered bytes and this box's
// ack names this move and those bytes. Rendered every pass, so a bundle
// changed since the seal reaches the file and fails the env pin.
func (r *landRun) config(ctx context.Context) {
	cfg := r.cfg()
	if cfg.RenderHeld == nil {
		r.landWait("config", "this box has no held render")
		return
	}
	hr, err := cfg.RenderHeld(ctx, r.s, *r.rt, r.m.ID, nil, func(string) error { return nil })
	if err != nil {
		r.landWaitErr("config", "the config could not be rendered", err)
		return
	}
	if hr.Path != r.configPath() {
		r.landFail("config", "the config was rendered at another path")
		return
	}
	if hexFileSHA256(hr.Path) != hr.SHA256 {
		r.landWait("config", "the config file does not hold the rendered bytes")
		return
	}
	// Root ack key: a door box writes under fleets/<fleet>/ (configAckStore, #966); moves refuse fleet routes.
	body, _, err := r.s.Get(ctx, appconfig.ConfigAckKey(cfg.Box, r.host))
	if err != nil {
		r.landWaitErr("config", "the config ack could not be read", err)
		return
	}
	var ack appconfig.ConfigAck
	if err := json.Unmarshal(body, &ack); err != nil || ack.MoveOp != r.m.ID || ack.FileSHA256 != hr.SHA256 {
		r.landWait("config", "the config ack does not name this move and the rendered file")
		return
	}
	r.ok("config")
}

// env: <host>.env is the source's byte for byte (the seal's sha256), and
// the instance key the app would be handed, from the env file and the
// rendered config as the activator merges them (instancekey.Effective), is
// the source's (the seal's key sha256). Both travel in the archive, so the
// files item lands them; this is the check.
func (r *landRun) env() {
	if !r.isOK("files") {
		r.landWait("env", "waits for the files item")
		return
	}
	// With no env file at the source, absence is decided by Lstat, and
	// nothing there is read: an entry that is there waits for the files
	// item's next pass to park it.
	var own []byte
	if r.seal.EnvSHA256 == "" {
		_, err := envLstat(r.envPath())
		switch {
		case absentEntry(err):
		case err != nil:
			r.landWaitErr("env", "the env file could not be read", err)
			return
		default:
			r.landWait("env", "the env file is not the source's")
			return
		}
	} else {
		var err error
		own, err = instancefs.ReadBeneathLimit(r.cfg().DataDir, r.host+".env", instancekey.EnvReadLimit)
		switch {
		case errors.Is(err, os.ErrNotExist):
			r.landFail("env", "the env file is missing")
			return
		case err != nil:
			r.landWaitErr("env", "the env file could not be read", err)
			return
		default:
			if sum := sha256.Sum256(own); !sameSHA(r.seal.EnvSHA256, hex.EncodeToString(sum[:])) {
				r.landFail("env", "the env file is not the source's")
				return
			}
		}
	}
	if !r.isOK("config") {
		r.landWait("env", "waits for the config item: the instance key is read from both files")
		return
	}
	cfgEnv, err := os.ReadFile(r.configPath())
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		r.landWaitErr("env", "the config file could not be read", err)
		return
	}
	key, _ := instancekey.Effective(instancekey.ParseEnv(cfgEnv), instancekey.ParseEnv(own))
	got := ""
	if key != "" {
		got = instancekey.Digest(key)
	}
	if !sameSHA(r.seal.KeySHA256, got) {
		r.landFail("env", "the instance key is not the source's")
		return
	}
	r.ok("env")
}

// pinNames is the variable names a failed env pin reports. It is not a
// string, so a reason that prints it carries names, never values.
type pinNames []string

func (n pinNames) String() string { return strings.Join(n, ", ") }

// envPin: the composed launch environment of the held row
// (ExecBackend.LaunchLayers) has the source's portable digest. App settings
// must be equal; box settings are left out (moves.Pinned). On a mismatch the
// reason names the variables that differ (moves.CompareEnv against the
// source's report the sealer wrote beside the archive), never their values.
func (r *landRun) envPin(ctx context.Context) {
	cfg := r.cfg()
	if !r.isOK("files") || !r.isOK("config") {
		r.landWait("env-pin", "waits for the files and config items")
		return
	}
	// The launch environment is composed only from an env file the env
	// item verified: one awaiting a park must not fail the pin.
	if !r.isOK("env") {
		r.landWait("env-pin", "the launch environment could not be composed")
		return
	}
	if r.m.Source.EnvDigest != "" && r.m.Source.EnvDigest != r.seal.EnvDigest {
		r.landFail("env-pin", "the record and the seal disagree on this item")
		return
	}
	if cfg.LaunchLayers == nil {
		r.landWait("env-pin", "this box has no exec backend to compose the launch environment")
		return
	}
	key, err := moves.ReportKeyFromSecrets(cfg.SecretsKey)
	if err != nil {
		r.landWaitErr("env-pin", "this box holds no CARLOS_SECRETS_KEY to key the env report", err)
		return
	}
	env, inst, _, err := cfg.LaunchLayers(*r.rt)
	if err != nil {
		r.landWaitErr("env-pin", "the launch environment could not be composed", err)
		return
	}
	target := moves.ReportLaunch(key, env, inst)
	if target.Digest == r.seal.EnvDigest {
		r.ok("env-pin")
		return
	}
	names := r.envDiff(ctx, target)
	if len(names) == 0 {
		r.landFail("env-pin", "the launch environment differs from the source's")
		return
	}
	r.landFail("env-pin", fmt.Sprintf("the launch environment differs from the source's in %v", names))
}

// envDiff is the names CompareEnv finds between the source's env report
// (the sealer's offlineEnvReportObject, used only when its digest is the
// seal's EnvDigest) and the target's, notes left out. None when the report
// cannot be read or trusted.
func (r *landRun) envDiff(ctx context.Context, target moves.EnvReport) pinNames {
	body, err := r.object(ctx, offlineEnvReportObject)
	if err != nil {
		r.w.notice(r.host+"#offline-land-envreport", "moves: %s: offline move %s: the source's env report: %v", r.host, r.m.ID, err)
		return nil
	}
	var src moves.EnvReport
	if json.Unmarshal(body, &src) != nil || !moves.CurrentEnvReport(src) || src.Digest != r.seal.EnvDigest {
		return nil
	}
	var out pinNames
	for _, d := range moves.CompareEnv(src, target, true, r.m.To == "") {
		if !d.Note() {
			out = append(out, d.Name+" ("+d.Kind+")")
		}
	}
	return out
}

// timers: the row's timer rows digest to the seal's. Otherwise they are
// replaced from the snapshot beside the archive (its digest checked first)
// and read back.
func (r *landRun) timers(ctx context.Context) {
	reg := r.cfg().Registry
	if reg == nil {
		r.landWait("timers", "no registry on this box")
		return
	}
	if r.m.Source.TimersSHA256 != "" && r.m.Source.TimersSHA256 != r.seal.TimersDigest {
		r.landFail("timers", "the record and the seal disagree on this item")
		return
	}
	rows, err := reg.TimersFor(r.host)
	if err != nil {
		r.landWaitErr("timers", "the timers could not be read", err)
		return
	}
	if moves.TimersDigest(rows) == r.seal.TimersDigest {
		r.ok("timers")
		return
	}
	body, err := r.object(ctx, offlineTimersObject)
	if err != nil {
		r.landWaitErr("timers", "the timers snapshot could not be read", err)
		return
	}
	snap, err := moves.DecodeTimers(body)
	if err != nil || snap.Host != r.host || moves.TimersDigest(snap.Rows) != r.seal.TimersDigest {
		r.landFail("timers", "the timers snapshot is not the one the seal names")
		return
	}
	if err := reg.ReplaceTimers(r.host, snap.Rows); err != nil {
		r.landWaitErr("timers", "the timers could not be replaced", err)
		return
	}
	if rows, err = reg.TimersFor(r.host); err != nil {
		r.landWaitErr("timers", "the timers could not be read", err)
		return
	}
	if moves.TimersDigest(rows) != r.seal.TimersDigest {
		r.landFail("timers", "the timers read back differently from the seal's")
		return
	}
	r.ok("timers")
}

// reread refreshes the row after a column write.
func (r *landRun) reread(id string) bool {
	rt, err := r.w.offlineRow(r.host)
	if err == nil && rt == nil {
		err = errors.New("the row is gone")
	}
	if err != nil {
		r.landWaitErr(id, "the row could not be read back", err)
		return false
	}
	r.rt = rt
	return true
}

// nextDue: the row's NextDue is the seal's; else set and read back. A write
// error waits; only a read-back that differs fails.
func (r *landRun) nextDue() {
	if r.rt.NextDue == r.seal.NextDue {
		r.ok("next-due")
		return
	}
	reg := r.cfg().Registry
	if reg == nil {
		r.landWait("next-due", "no registry on this box")
		return
	}
	if err := reg.SetNextDue(r.host, r.seal.NextDue); err != nil {
		r.landWaitErr("next-due", "next due could not be set", err)
		return
	}
	if !r.reread("next-due") {
		return
	}
	if r.rt.NextDue != r.seal.NextDue {
		r.landFail("next-due", "next due reads back differently from the seal's")
		return
	}
	r.ok("next-due")
}

// replication: the row's replication rung is the seal's; else set and read
// back. A write error waits; only a read-back that differs fails.
func (r *landRun) replication() {
	if r.rt.Replication == r.seal.Replication {
		r.ok("replication")
		return
	}
	reg := r.cfg().Registry
	if reg == nil {
		r.landWait("replication", "no registry on this box")
		return
	}
	if err := reg.SetReplication(r.host, r.seal.Replication); err != nil {
		r.landWaitErr("replication", "the replication rung could not be set", err)
		return
	}
	if !r.reread("replication") {
		return
	}
	if r.rt.Replication != r.seal.Replication {
		r.landFail("replication", "the replication rung reads back differently from the seal's")
		return
	}
	r.ok("replication")
}

// release: the app's channel resolves to the build the seal recorded, and
// the target holds no live link to another build of the host
// (liveNotSealed). A promote during the move fails it; the build itself
// arrives after open through ordinary adoption.
func (r *landRun) release(ctx context.Context) {
	cfg := r.cfg()
	if r.m.Source.Release != "" && r.m.Source.Release != r.seal.Release {
		r.landFail("release", "the record and the seal disagree on this item")
		return
	}
	if cfg.ChannelVersion == nil {
		r.landWait("release", "this box cannot resolve channels")
		return
	}
	v, err := cfg.ChannelVersion(ctx, r.s, *r.rt)
	if err != nil {
		r.landWaitErr("release", "the channel could not be resolved", err)
		return
	}
	if v != r.seal.Release {
		r.w.notice(r.failKey("release", "channel"), "moves: %s: offline move %s: the channel points at %q, the seal recorded %q", r.host, r.m.ID, v, r.seal.Release)
		r.landFail("release", "the channel points at another build than the sealed one")
		return
	}
	if err := r.liveNotSealed(); err != nil {
		r.landFailErr("release", "the target box still holds an older build of this instance. see the offline move runbook", err)
		return
	}
	r.ok("release")
}

// liveNotSealed is the release item's second half: nil when the target has
// no live link for the host, or when the link names the sealed build. The
// link (<opt>/live/<host>) is the one file ExecBackend.ensureLiveLink and
// the activator exec. A box the instance once left keeps it, root-owned and
// still naming the build it ran then (retirePaths leaves it); a wake before
// ordinary adoption execs whatever it names, since ensureLiveLink accepts
// any executable and default update settings gate no version. So on a
// return move after an upgrade the old build could open the sealed
// database. Any other link fails the item, and open, which verifies every
// item again, never releases the hold over it. No link is fine: nothing can
// run until adoption stages the sealed build. The link is only read here,
// never changed. The error is the box's log line.
//
// The check reads the link itself and nothing beyond it (the census ruling
// on this unit): Lstat, then Readlink, then a string comparison of the
// target with the sealed build's path, exactly as PointLive writes it. It
// never follows the link to stat or open what it names, so a target that
// reaches the sealed build only through another link or a relative
// spelling fails, and so does a live path that is not a symlink.
func (r *landRun) liveNotSealed() error {
	optDir := r.cfg().OptDir
	if optDir == "" {
		optDir = release.OptDir()
	}
	link := release.LiveLink(optDir, r.host)
	fi, err := os.Lstat(link)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		return fmt.Errorf("%s is not a symlink (%s)", link, fi.Mode().Type())
	}
	target, err := os.Readlink(link)
	if err != nil {
		return err
	}
	want := release.VersionPath(optDir, release.RouteAccount(*r.rt), r.seal.Release, r.rt.App)
	if target != want {
		return fmt.Errorf("%s names %s, the seal recorded %q at %s", link, target, r.seal.Release, want)
	}
	return nil
}
