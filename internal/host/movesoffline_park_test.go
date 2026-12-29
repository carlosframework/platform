package host

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/layout/pubclass"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/moves/archive"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// movedArtifacts lists the offline move's own entries left directly in the
// data directory (pubclass.IsMoveArtifact).
func movedArtifacts(t *testing.T, dd string) []string {
	t.Helper()
	ents, err := os.ReadDir(dd)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		if pubclass.IsMoveArtifact(e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out
}

// An entry parked aside that could not then be moved into target-before
// (here a link stood there) is moved by a later pass once it can be: by
// the files item's next park when the files are extracted again, and by
// filesOK when the files already match by then. Nothing of the move's is
// left in the data directory.
func TestOfflineLandRetriesTheMoveIntoTargetBefore(t *testing.T) {
	for _, matched := range []bool{false, true} {
		name := "the files are extracted"
		if matched {
			name = "the files already match"
		}
		t.Run(name, func(t *testing.T) {
			lw := newLandWorld(t)
			src := filepath.Join(lw.uk.dd, offHost+".env")
			writeFile(t, src, "CARLOS_INSTANCE_KEY=minted-on-the-target\n")
			dir := moves.OfflineParkDir(lw.uk.dd, offHost, offID, moves.OfflineParkTargetBefore)
			if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("nowhere", dir); err != nil {
				t.Fatal(err)
			}
			ps := watchParkSyncs(t, src)
			ps.fail = failFirst(lw.uk.dd)
			lw.flipAndLand(1)
			aside := filepath.Join(lw.uk.dd, parkedName(offHost+".env", 1))
			if !lexists(aside) || lw.state() != provision.OfflineLanding {
				t.Fatalf("fixture: the first pass did not leave the env file aside and wait: state %s", lw.state())
			}
			if err := os.Remove(dir); err != nil {
				t.Fatal(err)
			}
			if matched {
				copySourceExactly(t, lw)
			}
			ps.fail, ps.src = nil, filepath.Join(lw.uk.dd, "nothing-is-parked-here")
			lw.uk.tick()
			lw.requireLanded()
			lw.requireSourceBytes()
			if b, err := os.ReadFile(filepath.Join(dir, offHost+".env")); err != nil || !strings.Contains(string(b), "minted-on-the-target") {
				t.Fatalf("target-before's env file: %q %v", b, err)
			}
			if got := movedArtifacts(t, lw.uk.dd); len(got) != 0 {
				t.Fatalf("left in the data directory: %v", got)
			}
		})
	}
}

// An entry already at the parked name an entry would take (one an earlier
// pass left, or one planted) is never replaced: the new one takes the next
// name, and both reach target-before, each under its own name.
func TestOfflineLandNeverReplacesAnEntryParkedAsideEarlier(t *testing.T) {
	lw := newLandWorld(t)
	writeFile(t, filepath.Join(lw.uk.dd, parkedName(offHost+".env", 1)), "planted\n")
	writeFile(t, filepath.Join(lw.uk.dd, offHost+".env"), "CARLOS_INSTANCE_KEY=minted-on-the-target\n")
	lw.flipAndLand(1)
	lw.requireLanded()
	lw.requireSourceBytes()
	dir := moves.OfflineParkDir(lw.uk.dd, offHost, offID, moves.OfflineParkTargetBefore)
	got := keysOf(lw.parked(moves.OfflineParkTargetBefore))
	var bodies []string
	for _, n := range []string{offHost + ".env", offHost + ".env" + parkCopySep + "1"} {
		bodies = append(bodies, string(mustRead(t, filepath.Join(dir, n))))
	}
	slices.Sort(bodies)
	if len(got) != 3 || bodies[0] != "CARLOS_INSTANCE_KEY=minted-on-the-target\n" || bodies[1] != "planted\n" {
		t.Fatalf("target-before holds %v: %q", got, bodies)
	}
	if left := movedArtifacts(t, lw.uk.dd); len(left) != 0 {
		t.Fatalf("left in the data directory: %v", left)
	}
}

// A files directory that is the seal's, byte for byte, but whose own mode
// lacks its owner's rwx is never accepted as landed: with the env file
// matching too (filesMatch), and with only the files tree matching
// (filesTreeMatches, which would otherwise extract the env file alone).
// It is parked and the archive extracted, so the landed root is usable.
func TestOfflineLandNeverKeepsAMatchingTreeItsOwnerCannotUse(t *testing.T) {
	for _, envToo := range []bool{true, false} {
		name := "the env file matches too"
		if !envToo {
			name = "only the files match"
		}
		t.Run(name, func(t *testing.T) {
			lw := newLandWorld(t)
			if envToo {
				copySourceExactly(t, lw)
			} else {
				copySourceFilesExactly(t, lw)
				writeFile(t, filepath.Join(lw.uk.dd, offHost+".env"), "CARLOS_INSTANCE_KEY=minted-on-the-target\n")
			}
			files := filepath.Join(lw.uk.dd, offHost)
			if err := os.Chmod(files, 0o500); err != nil {
				t.Fatal(err)
			}
			aside := filepath.Join(lw.uk.dd, parkedName(offHost, 1))
			t.Cleanup(func() { os.Chmod(aside, 0o700); os.Chmod(files, 0o700) })
			lw.flipAndLand(1)
			lw.requireLanded()
			if st, err := os.Lstat(files); err != nil || st.Mode().Perm()&0o700 != 0o700 {
				t.Fatalf("the landed files directory: %v %v", st, err)
			}
			if st, err := os.Lstat(aside); err != nil || !st.IsDir() || st.Mode().Perm() != 0o500 {
				t.Fatalf("the old files directory is not kept aside: %v %v", st, err)
			}
		})
	}
}

// A pass that admitted the archive keeps the verdict: the next pass of the
// same agent, which finds the files already the seal's, does not fetch and
// verify the archive again to admit it.
func TestOfflineLandAdmitsASealOnce(t *testing.T) {
	lw := newLandWorld(t)
	src := filepath.Join(lw.uk.dd, offHost+".env")
	writeFile(t, src, "CARLOS_INSTANCE_KEY=minted-on-the-target\n")
	var verifies int
	prev := archiveVerifyInspect
	t.Cleanup(func() { archiveVerifyInspect = prev })
	archiveVerifyInspect = func(r io.Reader, m archive.Manifest, k appconfig.Keys, b appconfig.Binding) (archive.Inspection, error) {
		verifies++
		return prev(r, m, k, b)
	}
	ps := watchParkSyncs(t, src)
	ps.fail = failFirst(lw.uk.dd)
	lw.flipAndLand(1)
	if lw.state() != provision.OfflineLanding || verifies != 1 {
		t.Fatalf("fixture: state %s after %d verifies", lw.state(), verifies)
	}
	copySourceExactly(t, lw)
	ps.fail, ps.src = nil, filepath.Join(lw.uk.dd, "nothing-is-parked-here")
	lw.uk.tick()
	lw.requireLanded()
	if verifies != 1 {
		t.Fatalf("%d verifies, want the first pass's one", verifies)
	}
}

// A landed move never depends on its archive again: after an agent restart
// with the archive gone, a move landed before admission records, with no
// record, stays landed, admitted by this box's last report, and the pass
// writes its record.
func TestOfflineLandStaysLandedWithoutItsArchiveAfterARestart(t *testing.T) {
	lw := newLandWorld(t)
	lw.flipAndLand(1)
	lw.requireLanded()
	lw.landedBeforeRecords()
	lw.uk.tick()
	lw.requireLanded()
	if r := lw.report(); !r.Items["files"].OK {
		t.Fatalf("files %+v", r.Items["files"])
	}
	if !lw.admissionRecorded() {
		t.Fatal("the pass wrote no admission record")
	}
}

// landedBeforeRecords makes the landed move one a binary that wrote no
// admission record landed: the record is deleted, the report names no
// admission, the archive is deleted,
// and the agent restarts, so this box's last report, counting the files
// item OK, is the only evidence the archive was admitted.
func (lw *landWorld) landedBeforeRecords() {
	t := lw.t
	t.Helper()
	if !lw.admissionRecorded() {
		t.Fatal("fixture: the landing wrote no admission record")
	}
	if err := lw.wd.s.Delete(context.Background(), moves.OfflineAdmissionKey(offHost, offID, lw.uk.name)); err != nil {
		t.Fatal(err)
	}
	r := lw.report()
	r.Admission, r.Lands = "", nil // a pre-record agent names neither an admission nor its paths
	if err := moves.PutReplace(context.Background(), lw.wd.s, moves.OfflineReportKey(offHost, offID, moves.OfflineRoleTarget, lw.uk.name), mustJSON(t, r)); err != nil {
		t.Fatal(err)
	}
	prefix := moves.OfflineArchivePrefix(offHost, offID)
	for _, key := range archiveKeys(lw.s3.current(t, sealUK, prefix)) {
		lw.s3.f.BareDelete(sealUK, key)
	}
	if got := archiveKeys(lw.s3.current(t, sealUK, prefix)); len(got) != 0 {
		t.Fatalf("fixture: the archive is still there: %v", got)
	}
	if lw.admissionRecorded() || !lw.report().Items["files"].OK {
		t.Fatalf("fixture: not a landing before records: files %+v", lw.report().Items["files"])
	}
	lw.restart()
}

// admissionRecorded reports whether the target box's admission record for
// the move is in the store.
func (lw *landWorld) admissionRecorded() bool {
	lw.t.Helper()
	_, _, err := lw.wd.s.Get(context.Background(), moves.OfflineAdmissionKey(offHost, offID, lw.uk.name))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		lw.t.Fatal(err)
	}
	return err == nil
}

// landFaultStore fails the Gets and Puts its functions name, as a store
// erring for a while does.
type landFaultStore struct {
	release.Store
	getFails, putFails func(key string) bool
}

func (s *landFaultStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if s.getFails != nil && s.getFails(key) {
		return nil, "", errors.New("injected: the store did not answer")
	}
	return s.Store.Get(ctx, key)
}

func (s *landFaultStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if s.putFails != nil && s.putFails(key) {
		return "", errors.New("injected: the store did not answer")
	}
	return s.Store.Put(ctx, key, body, ifMatch)
}

// faultStore puts a landFaultStore in front of the world's store until the
// test ends.
func (lw *landWorld) faultStore() *landFaultStore {
	fs := &landFaultStore{Store: lw.wd.s}
	lw.wd.s = fs
	lw.t.Cleanup(func() { lw.wd.s = fs.Store })
	return fs
}

// A pass whose seal read fails does not lose a move landed before
// admission records: the record is written from this box's last report
// before the seal is read, so once the seal reads again the move is
// admitted by it, after a restart and without the archive, and lands.
func TestOfflineLandBeforeRecordsOutlivesASealReadFailure(t *testing.T) {
	lw := newLandWorld(t)
	lw.flipAndLand(1)
	lw.requireLanded()
	lw.landedBeforeRecords()
	sealKey := moves.OfflineSealKey(offHost, offID)
	fs := lw.faultStore()
	fs.getFails = func(key string) bool { return key == sealKey }
	lw.uk.tick()
	if r := lw.report(); r.Items["files"].OK {
		t.Fatalf("fixture: the files item is OK with the seal unreadable: %+v", r.Items["files"])
	}
	if !lw.admissionRecorded() {
		t.Fatal("the pass that could not read the seal wrote no admission record first")
	}
	fs.getFails = nil
	lw.restart()
	lw.uk.tick()
	lw.requireLanded()
}

// A move landed before admission records keeps its evidence until the
// record is written. While the record cannot be written, a pass stops
// before anything else, so this box's last report, the only evidence, is
// never rewritten: not by that pass, and not by one whose files item would
// fail (the data directory's sync failing too). Once the record is written,
// a pass with the sync still failing reports the files item not OK, and
// the next, after a restart, admits the move by the record and lands.
func TestOfflineLandBeforeRecordsOutlivesAFailedRecordWrite(t *testing.T) {
	lw := newLandWorld(t)
	lw.flipAndLand(1)
	lw.requireLanded()
	lw.landedBeforeRecords()
	admitted := moves.OfflineAdmissionKey(offHost, offID, lw.uk.name)
	fs := lw.faultStore()
	fs.putFails = func(key string) bool { return key == admitted }
	keep := func(when string) {
		t.Helper()
		if r := lw.report(); !r.Items["files"].OK {
			t.Fatalf("%s: the last report's files item was rewritten: %+v", when, r.Items["files"])
		}
		if lw.admissionRecorded() {
			t.Fatalf("%s: an admission record with its write failing", when)
		}
	}
	lw.uk.tick()
	keep("the first failed write")
	ps := watchParkSyncs(t, filepath.Join(lw.uk.dd, "nothing-is-parked-here"))
	ps.fail = func(_, d string) bool { return d == lw.uk.dd }
	lw.restart()
	lw.uk.tick()
	keep("a failed write with the data directory's sync failing")
	fs.putFails = nil
	lw.uk.tick()
	if !lw.admissionRecorded() {
		t.Fatal("no admission record once it could be written")
	}
	if r := lw.report(); r.Items["files"].OK {
		t.Fatalf("fixture: the files item is OK with the data directory's sync failing: %+v", r.Items["files"])
	}
	ps.fail = nil
	lw.restart()
	lw.uk.tick()
	lw.requireLanded()
}

// A report is evidence only of the box whose key it was read from: a body
// naming another box, at this box's key, admits nothing, so with the
// archive gone and no record the move does not land and no record is
// written.
func TestOfflineLandAdmitsNoReportOfAnotherBox(t *testing.T) {
	lw := newLandWorld(t)
	lw.flipAndLand(1)
	lw.requireLanded()
	lw.landedBeforeRecords()
	r := lw.report()
	r.Box = "ie-a"
	if err := moves.ValidateOfflineReport(r); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	if err := moves.PutReplace(context.Background(), lw.wd.s, moves.OfflineReportKey(offHost, offID, moves.OfflineRoleTarget, lw.uk.name), mustJSON(t, r)); err != nil {
		t.Fatal(err)
	}
	lw.uk.tick()
	if lw.admissionRecorded() {
		t.Fatal("another box's report wrote this box's admission record")
	}
	if r := lw.report(); r.Items["files"].OK {
		t.Fatalf("admitted by another box's report: files %+v", r.Items["files"])
	}
}

// Admission survives a report that is not OK. After the move landed, the
// agent restarts with the archive gone, and a pass fails the data
// directory's sync, so its report counts the files item not OK; after
// another restart, with the sync working again, the move is admitted by
// this box's admission record and lands, without the archive.
func TestOfflineLandAdmissionOutlivesAFailedReport(t *testing.T) {
	lw := newLandWorld(t)
	lw.flipAndLand(1)
	lw.requireLanded()
	prefix := moves.OfflineArchivePrefix(offHost, offID)
	for _, key := range archiveKeys(lw.s3.current(t, sealUK, prefix)) {
		lw.s3.f.BareDelete(sealUK, key)
	}
	lw.restart()
	ps := watchParkSyncs(t, filepath.Join(lw.uk.dd, "nothing-is-parked-here"))
	ps.fail = func(_, d string) bool { return d == lw.uk.dd }
	lw.uk.tick()
	if r := lw.report(); r.Items["files"].OK {
		t.Fatalf("fixture: the files item is OK with the data directory's sync failing: %+v", r.Items["files"])
	}
	ps.fail = nil
	lw.restart()
	lw.uk.tick()
	lw.requireLanded()
}

// A directory at the env path, one its owner may not write so it cannot
// change parents, is parked whole and kept, and the env file is published
// fresh beside it.
func TestOfflineLandParksADirectoryAtTheEnvPath(t *testing.T) {
	lw := newLandWorld(t)
	env := filepath.Join(lw.uk.dd, offHost+".env")
	writeFile(t, filepath.Join(env, "inside"), "kept\n")
	if err := os.Chmod(env, 0o500); err != nil {
		t.Fatal(err)
	}
	aside := filepath.Join(lw.uk.dd, parkedName(offHost+".env", 1))
	t.Cleanup(func() { os.Chmod(aside, 0o700); os.Chmod(env, 0o700) })
	lw.flipAndLand(1)
	lw.requireLanded()
	lw.requireSourceBytes()
	if b, err := os.ReadFile(filepath.Join(aside, "inside")); err != nil || string(b) != "kept\n" {
		t.Fatalf("the directory is not kept aside: %q %v", b, err)
	}
}

// With no env file at the source, an env path too long for the data
// directory (ENAMETOOLONG from its Lstat) holds nothing, so there is
// nothing to park: the landing lands.
func TestOfflineLandTakesANameTooLongAsAbsent(t *testing.T) {
	lw := newNoEnvLandWorld(t)
	env := filepath.Join(lw.uk.dd, offHost+".env")
	prev := envLstat
	t.Cleanup(func() { envLstat = prev })
	envLstat = func(p string) (os.FileInfo, error) {
		if p == env {
			return nil, &os.PathError{Op: "lstat", Path: p, Err: syscall.ENAMETOOLONG}
		}
		return prev(p)
	}
	lw.flipAndLand(1)
	lw.requireLanded()
}

// A files directory swapped for a FIFO after its Lstat saw a usable
// directory is never opened by its path or waited on: the landing parks
// it and lands.
func TestOfflineLandAFilesDirectorySwappedForAFIFONeverBlocks(t *testing.T) {
	lw := newLandWorld(t)
	files := filepath.Join(lw.uk.dd, offHost)
	if err := syscall.Mkfifo(files, 0o600); err != nil {
		t.Fatal(err)
	}
	usable := t.TempDir()
	prev := envLstat
	t.Cleanup(func() { envLstat = prev })
	envLstat = func(p string) (os.FileInfo, error) {
		if p == files {
			if st, err := os.Lstat(p); err == nil && st.Mode()&os.ModeNamedPipe != 0 {
				return os.Lstat(usable)
			}
		}
		return prev(p)
	}
	aside := filepath.Join(lw.uk.dd, parkedName(offHost, 1))
	before := moves.OfflineParkDir(lw.uk.dd, offHost, offID, moves.OfflineParkTargetBefore)
	unblock := func() {
		for _, p := range []string{files, aside, filepath.Join(before, offHost)} {
			unblockFIFO(p)()
		}
	}
	landWithin(t, 20*time.Second, unblock, func() { lw.flipAndLand(1) })
	lw.requireLanded()
	lw.requireSourceBytes()
	st, err := os.Lstat(filepath.Join(before, offHost))
	if err != nil || st.Mode()&os.ModeNamedPipe == 0 {
		t.Fatalf("the parked FIFO: %v %v", st, err)
	}
}

// moveIntoPark says where the entry is: nowhere new ("") when it was not
// moved, and its new path when the rename was done and only a sync after
// it failed.
func TestMoveIntoParkSaysWhereTheEntryIs(t *testing.T) {
	src := t.TempDir()
	dir := filepath.Join(src, ".offline-moves", "h", "op", "target-before")
	writeFile(t, filepath.Join(src, "aside"), "x")
	sf, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer sf.Close()
	injected := errors.New("injected sync failure")
	prev := envSync
	t.Cleanup(func() { envSync = prev })
	envSync = func(d string, f *os.File) error {
		if d == dir && lexists(filepath.Join(dir, "name")) {
			return injected
		}
		return prev(d, f)
	}
	moved, err := moveIntoPark(sf, src, "aside", "name", dir)
	if !errors.Is(err, injected) || moved != filepath.Join(dir, "name") || !lexists(moved) {
		t.Fatalf("a sync failing after the move: %q %v", moved, err)
	}
	writeFile(t, filepath.Join(src, "aside2"), "y")
	if err := os.Rename(dir, dir+".gone"); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("nowhere", dir); err != nil {
		t.Fatal(err)
	}
	moved, err = moveIntoPark(sf, src, "aside2", "name", dir)
	if err == nil || moved != "" || !lexists(filepath.Join(src, "aside2")) {
		t.Fatalf("a move that could not be done: %q %v", moved, err)
	}
}

// reportGetFails fails the Get of this box's target report for the move
// on the nth read from now (1 is the next), once.
func (lw *landWorld) reportGetFails(fs *landFaultStore, nth int) *int {
	key := moves.OfflineReportKey(offHost, offID, moves.OfflineRoleTarget, lw.uk.name)
	reads := new(int)
	fs.getFails = func(k string) bool {
		if k != key {
			return false
		}
		*reads++
		return *reads == nth
	}
	return reads
}

// A landing pass whose read of this box's last report fails (any error but
// the report being absent) stops before it writes anything: the read after
// it, the report's own replacement, would succeed and write over the only
// evidence a move landed before admission records has. The next pass
// reads the report, records the admission from it and lands.
func TestOfflineLandStopsWhenItsLastReportCannotBeRead(t *testing.T) {
	lw := newLandWorld(t)
	lw.flipAndLand(1)
	lw.requireLanded()
	lw.landedBeforeRecords()
	fs := lw.faultStore()
	reads := lw.reportGetFails(fs, 1)
	lw.uk.tick()
	if *reads == 0 {
		t.Fatal("fixture: the pass never read its last report")
	}
	if r := lw.report(); !r.Items["files"].OK || lw.admissionRecorded() {
		t.Fatalf("a pass that could not read its last report wrote over it: files %+v, record %v", r.Items["files"], lw.admissionRecorded())
	}
	fs.getFails = nil
	lw.uk.tick()
	lw.requireLanded()
	if !lw.admissionRecorded() {
		t.Fatal("no admission record")
	}
}

// The same at open, whose landing makes the pass's first read of the
// report. The pass stops, the row stays held and the report is not
// replaced; the next pass records the admission and opens.
func TestOfflineLandOpenStopsWhenItsLastReportCannotBeRead(t *testing.T) {
	lw := newLandWorld(t)
	lw.flipAndLand(1)
	lw.requireLanded()
	lw.landedBeforeRecords()
	lw.wd.open()
	fs := lw.faultStore()
	reads := lw.reportGetFails(fs, 1)
	lw.uk.tick()
	if *reads == 0 {
		t.Fatal("fixture: open never read its last report")
	}
	if rt := lw.uk.row(offHost); rt == nil || rt.HoldOp != offID || rt.Status != "landing" {
		t.Fatalf("released with the last report unread: %+v", rt)
	}
	if r := lw.report(); r.Phase != moves.OfflinePhaseLanded || !r.Items["files"].OK || lw.admissionRecorded() {
		t.Fatalf("the last report was written over: phase %s, files %+v, record %v", r.Phase, r.Items["files"], lw.admissionRecorded())
	}
	fs.getFails = nil
	lw.uk.tick()
	if rt := lw.uk.row(offHost); rt == nil || rt.Status != "ready" || rt.HoldOp != "" {
		t.Fatalf("not opened: %+v (%+v)", rt, lw.report().Items)
	}
	if r := lw.report(); r.Phase != moves.OfflinePhaseOpened || !lw.admissionRecorded() {
		t.Fatalf("phase %s, record %v", r.Phase, lw.admissionRecorded())
	}
}

// A new landing whose admission record cannot be written is not admitted:
// no report counts every item OK and the move does not reach landed. Once
// the record is written, it lands.
func TestOfflineLandIsNotAdmittedWithoutItsRecord(t *testing.T) {
	lw := newLandWorld(t)
	admitted := moves.OfflineAdmissionKey(offHost, offID, lw.uk.name)
	fs := lw.faultStore()
	fs.putFails = func(key string) bool { return key == admitted }
	lw.flipAndLand(2)
	if st := lw.state(); st != provision.OfflineLanding {
		t.Fatalf("state %s with the admission record unwritten", st)
	}
	r := lw.report()
	if ok, _ := r.ItemsOK(moves.OfflineOwnerLanding); ok || r.Items["files"].OK || lw.admissionRecorded() || r.Admission != "" {
		t.Fatalf("admitted without its record: files %+v, record %v, admission %q", r.Items["files"], lw.admissionRecorded(), r.Admission)
	}
	fs.putFails = nil
	lw.uk.tick()
	lw.requireLanded()
	if !lw.admissionRecorded() {
		t.Fatal("no admission record")
	}
}
