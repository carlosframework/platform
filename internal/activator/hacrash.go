package activator

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/crashcopy"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/replicagen"
)

// A storage generations wake after a crash starts from the store, so what
// the crashed run accepted and never uploaded is only in the local data
// (#2176). That is moved to names of its own, beside where it was, which
// nothing here ever touches again: only an operator removes such a copy.
//
// All of it is decided from one file per instance in the agent's own
// directory, out of the app's reach (crashcopy.State), and in this order:
//
//  1. keepCrashCopy, before anything of the last run's data is moved: is
//     that data a crash's? Then where it goes is noted first and moved
//     after; and the last run is noted as over, so that it is never asked
//     about again.
//  2. noteStart, before head.json is switched: the new run.
//  3. noteOver, when a stop has uploaded all of the run's database, or when
//     the wake failed before the instance served.
//
// Nothing here fails a wake but a rename, which setAside would have to make
// too, and a copy whose move may be half done and cannot be looked at.
//
// Over is about the database: a stop that uploaded all of it can still have
// left files that its last upload of them missed.

// maxCrashCopies is how many copies an instance can have on a box. A crash
// after that is only logged, and its data set aside as any other start's.
const maxCrashCopies = 3

// crashState is host's state, nil when there is none to go by: one that
// cannot be read is left as it is, and raises the alert.
func (b *ExecBackend) crashState(host string) *crashcopy.State {
	if b.CrashDir == "" {
		return nil
	}
	st, err := crashcopy.Load(b.CrashDir, host)
	if err != nil {
		log.Printf("activator: %s: what it noted of the last run here: %v", host, err)
		return nil
	}
	return &st
}

// saveCrashState answers whether st was saved.
func (b *ExecBackend) saveCrashState(st *crashcopy.State) bool {
	err := crashcopy.Save(b.CrashDir, *st)
	if err != nil {
		log.Printf("activator: %s: note its run: %v", st.Host, err)
	}
	return err == nil
}

// localDB is the database as it lies there, zero when there is none, and
// whether it has anything in its WAL.
func localDB(p instancePaths) (db crashcopy.File, wal bool, err error) {
	id, err := statFileID(p.dbPath)
	if gone(err) {
		return crashcopy.File{}, false, nil
	}
	if err != nil {
		return crashcopy.File{}, false, err
	}
	w, err := statFileID(p.dbPath + "-wal")
	if err != nil && !gone(err) {
		return crashcopy.File{}, false, err
	}
	return crashcopy.File{Inode: id.Inode, Size: id.Size, MtimeNs: id.MtimeNs}, w.Size > 0, nil
}

// crashed is whether the local database is one that run left in a crash: it
// is the last run of all (gen, the generation head.json names, is its own),
// it wrote, and no stop of it uploaded everything.
//
// It cannot say whether the database is ahead of the store: only the
// instance's own directory could, and the app can write there.
func crashed(run *crashcopy.LastRun, gen, lifetime string, v hafresh.View, db crashcopy.File, wal bool) bool {
	if run == nil || run.Over || lifetime == "" || run.Lifetime != lifetime || run.Gen != gen ||
		!replicagen.Valid(gen) || gen == replicagen.Root {
		return false
	}
	if m := v.Lock.Release; m != nil && (m.Clean || m.Finalized) {
		return false // its stop could not be noted
	}
	return db != crashcopy.File{} && (db != run.DB || wal)
}

// keepCrashCopy is called with the take made and the local data about to be
// set aside, and moves that data to its own names when it is a crash's, or
// when it was and the move was cut short.
func (b *ExecBackend) keepCrashCopy(p instancePaths, host string, v hafresh.View, take *lease.Take, lifetime string) error {
	st := b.crashState(host)
	if st == nil {
		return nil
	}
	db, wal, dbErr := localDB(p)
	kept, begun, missing := 0, -1, false
	for i, c := range st.Copies {
		// The old name is asked first: while the crash's database is still
		// there its move was cut short, whatever the new name answers.
		if dbErr == nil && db != (crashcopy.File{}) && db == c.DB {
			begun = i
			continue
		}
		there, err := c.There()
		if there || err != nil {
			kept++
		}
		missing = missing || !there
	}
	if dbErr != nil {
		if missing { // the data may be half of a copy
			return fmt.Errorf("finish the copy of a crash's data: %w", dbErr)
		}
		log.Printf("activator: %s: whether the last run here crashed: %v", host, dbErr)
		return nil
	}
	if begun < 0 && crashed(st.Last, take.HeadGeneration(), lifetime, v, db, wal) {
		if kept < maxCrashCopies {
			c, err := b.newCrashCopy(p, host, st.Last.Gen, db)
			if err != nil {
				return err
			}
			st.Copies, begun = append(st.Copies, c), len(st.Copies)
		} else {
			log.Printf("activator: %s: the last run here crashed, and %d crashes' copies are kept already: its own is only set aside", host, kept)
		}
	}
	if st.Last != nil && !st.Last.Over {
		st.Last.Over = true
		if !b.saveCrashState(st) {
			return nil // unnoted, a copy would never be found
		}
	}
	if begun < 0 {
		return nil
	}
	if err := moveCrashCopy(p, host, st.Copies[begun]); err != nil {
		return err
	}
	log.Printf("activator: %s: the last run here crashed: its data is kept at %s", host, st.Copies[begun].Copy)
	return nil
}

// newCrashCopy names where the data that the run on gen left goes: beside
// where it is, since a rename to another directory needs write permission on
// the files directory itself, which is the app's. The names end in a random
// part, so that nothing can be there already.
func (b *ExecBackend) newCrashCopy(p instancePaths, host, gen string, db crashcopy.File) (crashcopy.Copy, error) {
	var r [6]byte
	if _, err := rand.Read(r[:]); err != nil {
		return crashcopy.Copy{}, err
	}
	suffix := ".crash-" + strings.TrimLeft(strings.TrimPrefix(gen, "g-"), "0") + "-" + hex.EncodeToString(r[:])
	base, ext := filepath.Base(p.dbPath), filepath.Ext(p.dbPath)
	// By the raw directory: the instance's own mount may be gone while it
	// sleeps.
	return crashcopy.Copy{
		Copy:  filepath.Join(b.setAsideSource(host, filepath.Dir(p.dbPath)), crashName(strings.TrimSuffix(base, ext), ext+suffix)),
		Files: filepath.Join(b.setAsideSource(host, p.dataDir), crashName(host, suffix)),
		At:    time.Now().UTC(), Crashed: gen, DB: db,
	}, nil
}

// crashName is name with suffix, cut so that it fits in a directory entry
// (255 bytes) with "-wal" after it. The suffix alone tells one name from
// another: a database's has its extension in it, for the files directory
// beside it is named after the same host.
func crashName(name, suffix string) string {
	const most = 200
	if len(name) > most {
		name = name[:most]
	}
	return name + suffix
}

// crashMove is one of moveCrashCopy's renames, a seam for the test that cuts
// them short. What is gone was moved before the cut, or never there.
var crashMove = func(dir, from, to string) error {
	if err := instancefs.RenameBetweenNoReplace(dir, from, dir, to); !gone(err) {
		return err
	}
	return nil
}

// moveCrashCopy moves the data to c's names, the database last.
func moveCrashCopy(p instancePaths, host string, c crashcopy.Copy) error {
	dir, db, to := filepath.Dir(p.dbPath), filepath.Base(p.dbPath), filepath.Base(c.Copy)
	for _, step := range []func() error{
		func() error { return crashMove(dir, db+"-wal", to+"-wal") },
		func() error { return crashMove(p.dataDir, host, filepath.Base(c.Files)) },
		func() error { return syncDirIfThere(p.dataDir) },
		func() error { return syncDirIfThere(dir) },
		func() error { return crashMove(dir, db, to) },
		func() error { return syncDirIfThere(dir) },
	} {
		if err := step(); err != nil {
			return err
		}
	}
	return nil
}

// noteStart is called with the local database as the run will find it, just
// before the switch of head.json to take's generation.
func (b *ExecBackend) noteStart(p instancePaths, host, lifetime string, take *lease.Take) {
	st := b.crashState(host)
	if st == nil {
		return
	}
	// A copy that is not there was removed by an operator, or was never
	// moved and has been replaced since.
	st.Copies = slices.DeleteFunc(st.Copies, func(c crashcopy.Copy) bool {
		there, err := c.There()
		return !there && err == nil
	})
	for i, c := range st.Copies {
		if c.Crashed == take.HeadGeneration() { // no start since has switched head.json
			st.Copies[i].Started, st.Copies[i].TXID = take.Generation, take.StartTXID
		}
	}
	db, _, err := localDB(p)
	if err != nil {
		log.Printf("activator: %s: note its start: %v", host, err)
	}
	st.Last = &crashcopy.LastRun{Lifetime: lifetime, Gen: take.Generation, DB: db}
	b.saveCrashState(st)
}

// noteOver notes that the run which took gen left nothing to recover. A note
// of any other run is left as it is.
func (b *ExecBackend) noteOver(host, gen string) {
	if gen == "" {
		return
	}
	if st := b.crashState(host); st != nil && st.Last != nil && st.Last.Gen == gen && !st.Last.Over {
		st.Last.Over = true
		b.saveCrashState(st)
	}
}

// failedWakeNoter is the optional half of a Backend that is told of a wake
// that took lease and failed before the instance served.
type failedWakeNoter interface {
	noteFailedWake(host string, lease Lease)
}

// noteIfFailed is deferred by a wake as soon as it holds l, with the error it
// will return.
func (a *Service) noteIfFailed(host string, l Lease, err *error) {
	if n, ok := a.backend.(failedWakeNoter); ok && *err != nil {
		n.noteFailedWake(host, l)
	}
}

// noteFailedWake is failedWakeNoter: whatever is in the local database, no
// request was served from it.
func (b *ExecBackend) noteFailedWake(host string, l Lease) {
	if el, ok := l.(*execLease); ok && el.held != nil {
		b.noteOver(host, el.held.GenName())
	}
}
