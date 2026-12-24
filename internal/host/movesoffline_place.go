package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/layout"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Which copy of the database an instance starts from after an offline move.
//
// The landing restores the staged copy once, checks it, and keeps the file in
// the move's verify directory (restoreOnce). It writes nothing to the host's
// own location, so a move that goes back leaves an earlier stay's replica
// there as it was. Open, with the row still held, copies the staged replica
// to that location (promoteReplica), writes the promoted record, renames the
// checked file into place (placeDatabase) and only then releases the row.
//
// The promoted record (moves.OfflinePromoted) says which copy decides. Until
// it exists nothing has served from the location, and the staged copy does.
// Once it exists the app may have written more there, so the staged copy is
// never copied over the location again, and a file restored from it is never
// put in place: the first wake restores from the location instead. So the
// record is written before the row can be released, and a record that cannot
// be read, or that names any other place, stops the pass.
//
// The first wake finds nothing under activator.MovesPrefix, so its own checks
// of a staged copy (internal/activator/promote_guard.go) do not run. The
// landing's db item and promoteReplica keep the same rules instead.
//
// Two things hold from open on, and offlineHoldUnfilled, offlineTargetOpen and
// offlineHeldAgain rest on them:
//
//   - a row released for this move means the promoted record exists;
//   - once this box's marker says placed, the box never lands the move again.
//     The app may have written here what no other copy has, and landing would
//     park it. Once it says opened, the box never releases its row by itself
//     either.

// restoredName is the restored database's name in the verify directory.
const restoredName = "restored.db"

func (r *landRun) verifyDir() string {
	return moves.OfflineParkDir(r.cfg().DataDir, r.host, r.m.ID, moves.OfflineParkVerify)
}

// warmFile is the database the landing restored and checked, waiting to be
// put in place at open. "" when the move has no park directory.
func (r *landRun) warmFile() string {
	dir := r.verifyDir()
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, restoredName)
}

// restoreOnce restores the staged replica under stagedPrefix, checks it, and
// leaves it at warmFile. An error leaves nothing there, and says the replica
// itself is bad only when it is lease.ErrNoRestorableBackup: any other is a
// restore that did not finish, which a later pass may.
func (r *landRun) restoreOnce(ctx context.Context, stagedPrefix string) error {
	warm := r.warmFile()
	if warm == "" {
		return fmt.Errorf("no verify directory for %s under %q", r.host, r.cfg().DataDir)
	}
	dir := filepath.Dir(warm)
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	err := r.restoreTo(ctx, stagedPrefix, warm)
	if err == nil {
		return nil
	}
	if rerr := os.RemoveAll(dir); rerr != nil {
		log.Printf("moves: %s: offline move %s: %s could not be removed: %v", r.host, r.m.ID, dir, rerr)
	}
	return err
}

// restoreTo is restoreOnce's work: the file appears at warm only once it is
// checked and on disk.
func (r *landRun) restoreTo(ctx context.Context, stagedPrefix, warm string) error {
	cfg, partial := r.cfg(), warm+".partial"
	if err := os.MkdirAll(filepath.Dir(partial), 0o700); err != nil {
		return err
	}
	// Exactly the sealed transaction. db has judged the listing, so the
	// newest copy a cold wake would take is the same one.
	//
	// No lease is needed: nothing writes to the staged prefix once it is
	// sealed, its listing has just been compared with the seal's, and the
	// file stays in the move's own directory until open puts it in place,
	// under the row's hold, in the pass that promoted the same bytes.
	if err := lease.ProveRestoreAt(ctx, cfg.OwnBucket, strings.TrimSuffix(stagedPrefix, "/"), cfg.OwnBucketRegion, partial, r.seal.FinalTXID); err != nil {
		return err
	}
	// The check may leave a WAL and SHM of its own beside the file.
	for _, p := range []string{partial + "-wal", partial + "-shm"} {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	f, err := os.Open(partial)
	if err != nil {
		return err
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return err
	}
	if err := os.Rename(partial, warm); err != nil {
		return err
	}
	return syncDirBeneath(filepath.Dir(warm))
}

// promotedRecord is the promoted record this pass would write.
func (r *landRun) promotedRecord() moves.OfflinePromoted {
	cfg := r.cfg()
	p := cfg.promotion(r.host, r.m.ID)
	p.FinalTXID, p.At = r.seal.FinalTXID, cfg.now().UTC()
	return p
}

// promotion is the promoted record of a move into this box's location, but
// for its position and time.
func (c moveCfg) promotion(host, op string) moves.OfflinePromoted {
	return moves.OfflinePromoted{V: moves.OfflinePromotedVersion, Op: op, Host: host, Box: c.Box,
		Bucket: c.OwnBucket, Location: activator.HibernatePrefix(c.OwnPrefix, host)}
}

// readPromoted is the move's promoted record, nil when there is none. Any
// failure to read it is an error, never "none": see the file comment.
func readPromoted(ctx context.Context, s release.Store, host, op string) (*moves.OfflinePromoted, error) {
	key := moves.OfflinePromotedKey(host, op)
	if key == "" {
		return nil, fmt.Errorf("offline move: host %q or op %q is not usable", host, op)
	}
	raw, _, err := s.Get(ctx, key)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", key, err)
	}
	p, err := decodePromoted(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", key, err)
	}
	return p, nil
}

func decodePromoted(raw []byte) (*moves.OfflinePromoted, error) {
	var p moves.OfflinePromoted
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, fmt.Errorf("the promoted record does not decode: %w", err)
	}
	return &p, nil
}

// offlinePromoted reports whether want's promotion is on record. A record of
// another place or position is an error.
func offlinePromoted(ctx context.Context, s release.Store, want moves.OfflinePromoted) (bool, error) {
	p, err := readPromoted(ctx, s, want.Host, want.Op)
	if err != nil || p == nil {
		return false, err
	}
	if err := samePromotion(*p, want); err != nil {
		return false, err
	}
	return true, nil
}

// samePromotion is nil when p is a promoted record of want's place and
// position.
func samePromotion(p, want moves.OfflinePromoted) error {
	if !p.Fills(want) {
		return fmt.Errorf("the promoted record is not of this box's location: it is version %d, move %s of %s, TXID %d at %s/%s, and this box's is version %d, move %s of %s, TXID %d at %s/%s",
			p.V, p.Op, p.Host, p.FinalTXID, p.Bucket, p.Location, want.V, want.Op, want.Host, want.FinalTXID, want.Bucket, want.Location)
	}
	return nil
}

// placeAtOpen does everything open does between the last check of the items
// and the release of the row, on a disk not yet marked: fill the host's own
// location and put the database in place, unless an earlier pass or box
// filled it, then markPlacedHere.
func (r *landRun) placeAtOpen(ctx context.Context) error {
	w, id := r.w, r.m.ID
	mine, err := r.promote(ctx)
	if err != nil {
		return fmt.Errorf("offline move %s: %s: fill the instance's location: %w", id, r.host, err)
	}
	if mine {
		if err := w.placeDatabase(r.host, id, r.rt); err != nil {
			return fmt.Errorf("offline move %s: %s: put the database in place: %w", id, r.host, err)
		}
		if err := w.landCrash("placed"); err != nil {
			return err
		}
	}
	// Whatever is still here is a copy no pass will use.
	if err := os.RemoveAll(r.verifyDir()); err != nil {
		log.Printf("moves: %s: offline move %s: %s could not be removed: %v", r.host, id, r.verifyDir(), err)
	}
	return w.markPlacedHere(ctx, r.host, id)
}

// openPlaced is open up to the release on a disk marked placed: everything is
// in place, so nothing there is checked, parked or put in place again. The
// row still becomes ready only while the location that was filled is this
// box's own, which another hibernate bucket or prefix would change. Until
// then the report says so at the db item, as a landing's does.
//
// The report says OK for the timers, next due and replication, and nothing
// here compares them with the seal. What makes it true is
// syncRegistryForMarker: when a disk is marked placed, its registry has them
// on disk, so a power cut cannot lose them. A declared schedule the converger
// has changed since is no fault. It is not true of a registry put back by
// hand from before the landing wrote them: that row opens without them.
func (w *movesWorker) openPlaced(ctx context.Context, s release.Store, rec provision.Record) error {
	cfg, m, host := w.cfg, rec.Move, rec.Host
	filled, err := offlineFilled(ctx, s, cfg, host, m.ID)
	if filled {
		return w.markPlacedHere(ctx, host, m.ID)
	}
	if err == nil {
		err = errors.New("there is no promoted record")
	}
	items := landedItems()
	items["db"] = moves.Check{Reason: "the staged replica could not be verified this pass"}
	return errors.Join(fmt.Errorf("offline move %s: %s: not opening: %w", m.ID, host, err), writeOfflineReport(ctx, s, moves.OfflineReport{
		Op: m.ID, Host: host, Box: cfg.Box, Role: moves.OfflineRoleTarget, Phase: moves.OfflinePhaseLanded, At: cfg.now().UTC(),
		Items: items, Held: true, RowPresent: true, Files: isDir(filepath.Join(cfg.DataDir, host)), Env: lexists(filepath.Join(cfg.DataDir, host+".env")),
	}))
}

// databaseElsewhere reports whether a database of host may be on this box at
// another of its paths than row's: the layout pass moves a flat one into the
// instance directory. One that cannot be looked up counts.
func (c moveCfg) databaseElsewhere(host string, row *registry.Route) bool {
	others := []string{provision.DefaultDBPath(c.DataDir, host)}
	if !provision.NestedPaths(c.DataDir, *row) {
		others = append(others, filepath.Join(layout.RawInstanceDir(c.DataDir, host), host+".db"))
	}
	for _, p := range others {
		if _, err := os.Lstat(p); p != row.DBPath && !absentEntry(err) {
			return true
		}
	}
	return false
}

// syncRegistryForMarker puts on disk what the landing wrote to the registry:
// the hold, the timers, next due and the replication rung. The registry does
// not sync those commits (it runs at synchronous=NORMAL) and the marker is
// synced, so without this a power cut could keep the marker and lose them.
//
// One commit at synchronous=FULL syncs the whole write-ahead log, every
// earlier commit in it included, but only if it writes something: setting a
// row to what it already holds writes nothing and syncs nothing. A fence
// generation is always a new number, so taking one always writes. The number
// itself is not used.
func (w *movesWorker) syncRegistryForMarker(host, id string) error {
	if w.cfg.Registry == nil {
		return fmt.Errorf("offline move %s: %s: no registry on this box", id, host)
	}
	if _, err := w.cfg.Registry.NextFenceGeneration(w.cfg.now()); err != nil {
		return fmt.Errorf("offline move %s: %s: put the registry on disk: %w", id, host, err)
	}
	return nil
}

// markPlacedHere is the last of open before the release: put the registry on
// disk, mark this box as having everything in place, and read the build state
// again. Every opening pass does all of it, so a sync that failed is made
// again.
func (w *movesWorker) markPlacedHere(ctx context.Context, host, id string) error {
	if err := w.syncRegistryForMarker(host, id); err != nil {
		return err
	}
	if err := writePlacedMarker(w.cfg.DataDir, host, id, markPlaced); err != nil {
		return fmt.Errorf("offline move %s: %s: mark it placed on this box: %w", id, host, err)
	}
	if err := w.landCrash("marked"); err != nil {
		return err
	}
	// Root picks the ready row's build from the registry's copy of its build
	// state. That was last read while the location was empty or an earlier
	// stay's, and would have root install the newest build.
	if w.cfg.RefreshBuildState != nil {
		if err := w.cfg.RefreshBuildState(ctx, host); err != nil {
			return fmt.Errorf("offline move %s: %s: read its build state: %w", id, host, err)
		}
	}
	return nil
}

// acquirePromoteLease takes the lease promote holds. A variable so a test can
// lose the lease part way.
var acquirePromoteLease = lease.Acquire

// promoteReleaseWait is how long open tries to give the promotion's lease
// back in one pass. A variable so a test need not wait it out.
var promoteReleaseWait = 10 * time.Second

// settlePromoteLease gives the promotion's lease back, trying again until
// promoteReleaseWait is over. nil means nothing of it is left to block the
// first wake: it is deleted, already gone, someone else's, or expired. The
// lease goes back even when ctx has ended.
func settlePromoteLease(ctx context.Context, held *lease.Held) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), promoteReleaseWait)
	defer cancel()
	err := held.Release(ctx)
	for held.ReleaseOwed() {
		select {
		case <-ctx.Done():
			return err
		case <-time.After(promoteReleaseWait / 20):
		}
		// A lease that has expired is no longer owed, with an error that
		// says so.
		err = held.RetryRelease(ctx)
	}
	return nil
}

// promote copies the staged replica to the host's own location and writes
// the promoted record, under the location's ordinary lease, as a wake that
// restores there does. mine is true only when this call did both: when the
// record turns out to exist, the location is left alone. A lease lost on the
// way writes no record, and the next pass promotes again. nil also means the
// lease is given back: the first wake needs it, so a row must not be released
// while it may stand. When it cannot be, the promotion still counts, and a
// later pass goes on from the record.
func (r *landRun) promote(ctx context.Context) (mine bool, err error) {
	cfg := r.cfg()
	st, err := r.store(ctx)
	if err != nil {
		return false, err
	}
	held, err := acquirePromoteLease(ctx, cfg.OwnBucket, r.ownLocation(), cfg.OwnBucketRegion)
	if err != nil {
		return false, err
	}
	defer func() {
		if rerr := settlePromoteLease(ctx, held); rerr != nil {
			mine, err = false, errors.Join(err, fmt.Errorf("the lease of %s could not be released: %w", r.ownLocation(), rerr))
		}
	}()
	// The db item read the record earlier in this pass. The answer that
	// decides is this one, read under the lease.
	record := r.promotedRecord()
	if promoted, err := offlinePromoted(ctx, r.s, record); err != nil || promoted {
		return false, err
	}
	// Nothing more is copied once the lease is lost.
	pctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		select {
		case <-held.Lost():
			cancel()
		case <-pctx.Done():
		}
	}()
	if err := r.promoteReplica(pctx, st, moves.OfflineReplicaPrefix(r.host, r.m.ID)); err != nil {
		return false, errors.Join(err, held.Err())
	}
	if err := r.w.landCrash("promoting"); err != nil {
		return false, err
	}
	if err := held.Err(); err != nil {
		return false, fmt.Errorf("the lease was lost during the copy: %w", err)
	}
	body, err := json.Marshal(record)
	if err != nil {
		return false, err
	}
	stored, created, err := putOfflineCreateOnly(ctx, r.s, moves.OfflinePromotedKey(r.host, r.m.ID), body)
	if err != nil {
		return false, err
	}
	if !created {
		p, err := decodePromoted(stored)
		if err != nil {
			return false, err
		}
		return false, samePromotion(*p, record)
	}
	log.Printf("moves: %s: offline move %s: the instance's location holds the sealed replica (TXID %d)", r.host, r.m.ID, r.seal.FinalTXID)
	return true, r.w.landCrash("promoted")
}

// ownLocation is the host's own replica location in this box's bucket.
func (r *landRun) ownLocation() string {
	return activator.HibernatePrefix(r.cfg().OwnPrefix, r.host)
}

// sealedListing is the mirror store a promotion runs on. The staged prefix
// must list exactly what the seal staged, which is what the landing judged,
// restored and checked, or nothing is copied: a round lists both prefixes
// before its first copy, and copies an object only at the ETag it listed.
type sealedListing struct {
	lease.MirrorStore
	prefix string
	staged map[string]moves.StagedObject
}

func (m sealedListing) List(ctx context.Context, bucket, prefix string) (map[string]lease.MirrorObject, error) {
	objs, err := m.MirrorStore.List(ctx, bucket, prefix)
	if err != nil || prefix != m.prefix {
		return objs, err
	}
	if diff := stagedDiff(m.staged, stagedObjects(objs, prefix)); diff != "" {
		return nil, fmt.Errorf("the staged replica changed after it was checked: %s", diff)
	}
	return objs, nil
}

// promoteReplica makes the host's own location exactly the replica staged
// under stagedPrefix, and checks the result against the seal. An earlier
// stay's objects are deleted only once every copy has landed. The caller holds
// the location's lease and has read that there is no promoted record.
//
// The location then has the names and sizes the landing judged (db), so it
// holds one format, with a chain that reaches its newest file: a cold wake
// there restores the sealed transaction, whatever times the copies have.
func (r *landRun) promoteReplica(ctx context.Context, st lease.MirrorStore, stagedPrefix string) error {
	bucket, own := r.cfg().OwnBucket, r.ownLocation()+"/"
	if _, err := lease.MirrorPrefixPromote(ctx, sealedListing{st, stagedPrefix, r.seal.Staged}, bucket, stagedPrefix, bucket, own, lease.Receipts{}); err != nil {
		return err
	}
	objs, err := st.List(ctx, bucket, own)
	if err != nil {
		return err
	}
	if err := sameListing(objs, own, r.seal.Staged); err != nil {
		return fmt.Errorf("%s is not what the seal staged: %w", own, err)
	}
	if final := replicaPosition(objs, own); final != r.seal.FinalTXID {
		return fmt.Errorf("%s ends at TXID %d, the seal at %d", own, final, r.seal.FinalTXID)
	}
	return nil
}

// dbArtifacts are the files a box could trust as a warm cache of the
// database at db: the file, its WAL and SHM, both litestream meta
// directories and its seed marker.
func dbArtifacts(db string) []string {
	return []string{db, db + "-wal", db + "-shm", db + "-litestream", activatorMetaDir(db), db + activator.SeedMarkerSuffix}
}

// placeDatabase renames the restored database to the row's path, and syncs
// both directories. It refuses when the path or anything that would be read
// with it is taken, and never replaces a file. Only the pass that wrote the
// promoted record may call it.
func (w *movesWorker) placeDatabase(host, op string, rt *registry.Route) error {
	dir := moves.OfflineParkDir(w.cfg.DataDir, host, op, moves.OfflineParkVerify)
	if dir == "" {
		return fmt.Errorf("no verify directory for %s under %q", host, w.cfg.DataDir)
	}
	db := w.cfg.flatDBPath(host, rt)
	for _, p := range dbArtifacts(db) {
		if _, err := os.Lstat(p); err == nil {
			return fmt.Errorf("%s is already there", p)
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if err := instancefs.RenameBetweenNoReplace(dir, restoredName, filepath.Dir(db), filepath.Base(db)); err != nil {
		return err
	}
	return errors.Join(syncDirBeneath(filepath.Dir(db)), syncDirBeneath(dir))
}

// placedMarker is this box's own record, in its data directory, of how far it
// took the move's open. A box whose data directory was lost has none. It holds
// one of two words:
//
//   - markPlaced: every landing item was OK on this disk, the database
//     included, and the row could be released;
//   - markOpened: the row was released, so the app may have served from here.
//
// "" when the move has no park directory.
func placedMarker(dataDir, host, op string) string {
	dir := moves.OfflineParkDir(dataDir, host, op, moves.OfflineRoleTarget)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "placed")
}

const (
	markPlaced = "placed"
	markOpened = "opened"
)

// writePlacedMarker writes mark, and syncs the file and every directory above
// it up to the data directory.
func writePlacedMarker(dataDir, host, op, mark string) error {
	marker := placedMarker(dataDir, host, op)
	if marker == "" {
		return fmt.Errorf("no park directory for %s under %q", host, dataDir)
	}
	chain, err := ensureDirsBeneath(dataDir, filepath.Dir(marker))
	if err != nil {
		return err
	}
	if err := writeFileDurable(marker, []byte(mark+"\n"), 0o600); err != nil {
		return err
	}
	for _, d := range chain {
		if err := syncMarkerDir(d); err != nil {
			return err
		}
	}
	return nil
}

// syncMarkerDir is syncDirBeneath. A variable so a test can fail a sync.
var syncMarkerDir = syncDirBeneath

// markOpenedHere is written straight after the release, before anything is
// reported. Until it is, a registry that went back to before the release has
// the row released again, over the disk as it is (openPlaced).
func markOpenedHere(dataDir, host, op string) error {
	if err := writePlacedMarker(dataDir, host, op, markOpened); err != nil {
		return fmt.Errorf("offline move %s: %s: mark it opened on this box: %w", op, host, err)
	}
	return nil
}

// readPlacedMarker is the marker's word, "" with no marker. Anything else
// there, and a marker that cannot be read, is an error and never "none": this
// box may have opened the move.
func readPlacedMarker(dataDir, host, op string) (string, error) {
	marker := placedMarker(dataDir, host, op)
	if marker == "" {
		return "", fmt.Errorf("offline move %s: no park directory for %s under %q", op, host, dataDir)
	}
	raw, absent, err := instancefs.ReadBeneathLimitOrAbsent(filepath.Dir(marker), filepath.Base(marker), 64)
	if absent || errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("offline move %s: %s: read this box's own mark: %w", op, host, err)
	}
	switch mark := strings.TrimSuffix(string(raw), "\n"); mark {
	case markPlaced, markOpened:
		return mark, nil
	}
	return "", fmt.Errorf("offline move %s: %s: %s says neither %s nor %s", op, host, marker, markPlaced, markOpened)
}

// landedItems is every landing item OK: what either word of the marker means.
func landedItems() map[string]moves.Check {
	out := map[string]moves.Check{}
	for _, it := range moves.OfflineOwned(moves.OfflineOwnerLanding) {
		out[it.ID] = moves.Check{OK: true}
	}
	return out
}

// offlineHeldAgain is open on a row the move holds on a box that opened the
// move already, that has the database at another path than the row's, or that
// cannot tell (markErr). The registry went back to before the release: an
// older copy of it was put back, or somebody held the row. The disk may have
// writes no other copy has, and the layout pass may have moved them since, so
// nothing on it or in the registry is changed. The report says failed, so
// finish is refused. The box never leaves this state by itself: it is for an
// operator, with section 15.7 of the offline move runbook. Removing the row is
// not the way out. Reconcile would mint it ready, without the timers that only
// the old registry had, and perhaps on a path without the newest database.
func (w *movesWorker) offlineHeldAgain(ctx context.Context, s release.Store, rec provision.Record, markErr error) error {
	cfg, m, host := w.cfg, rec.Move, rec.Host
	err := markErr
	if err == nil {
		err = fmt.Errorf("offline move %s: %s: this box opened the move, and its row is held again: nothing is changed here", m.ID, host)
	}
	items := map[string]moves.Check{}
	if markErr == nil {
		items = landedItems()
	}
	items["warm-cache"] = moves.Check{Reason: pathStillThere}
	return errors.Join(err, writeOfflineReport(ctx, s, moves.OfflineReport{
		Op: m.ID, Host: host, Box: cfg.Box, Role: moves.OfflineRoleTarget, Phase: moves.OfflinePhaseFailed, At: cfg.now().UTC(),
		Items: items, Held: true, RowPresent: true, Files: isDir(filepath.Join(cfg.DataDir, host)), Env: lexists(filepath.Join(cfg.DataDir, host+".env")),
	}))
}

// notOpenedHere is the row item's reason, and the step's error, for a ready
// row on a box with no placed marker.
const notOpenedHere = "this box did not open the move. it may have been rebuilt since the landing"

// offlineReadyRow is open on a row that is already ready. nil means this box
// may report it opened: its marker says everything was put in place here.
// Until that report is written the marker is written again as opened, for an
// agent that stopped just after the release and for a write whose syncs
// failed. With no marker the app's files may not be here, so the report says
// so, the error is returned, and the archive stays where it is.
func (w *movesWorker) offlineReadyRow(ctx context.Context, s release.Store, rec provision.Record) error {
	cfg, m, host := w.cfg, rec.Move, rec.Host
	mark, err := readPlacedMarker(cfg.DataDir, host, m.ID)
	if err != nil {
		return err
	}
	prev, err := w.prevTargetReport(ctx, s, host, m.ID)
	if err != nil {
		return err
	}
	if mark != "" {
		if mark == markOpened && prev != nil && prev.Phase == moves.OfflinePhaseOpened {
			return nil
		}
		return markOpenedHere(cfg.DataDir, host, m.ID)
	}
	out := moves.OfflineReport{Op: m.ID, Host: host, Box: cfg.Box, Role: moves.OfflineRoleTarget, Phase: moves.OfflinePhaseLanded, At: cfg.now().UTC(),
		RowPresent: true, Files: isDir(filepath.Join(cfg.DataDir, host)), Env: lexists(filepath.Join(cfg.DataDir, host+".env"))}
	if prev != nil {
		out.Items, out.Admission = landingItemsOnly(prev.Items), prev.Admission
	}
	if out.Items == nil {
		out.Items = map[string]moves.Check{}
	}
	out.Items["row"] = moves.Check{Reason: notOpenedHere}
	return errors.Join(fmt.Errorf("offline move %s: %s: %s", m.ID, host, notOpenedHere), writeOfflineReport(ctx, s, out))
}
