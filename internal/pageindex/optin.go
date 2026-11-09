package pageindex

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// An opt-in mark records, durably, that an instance has published a page.
// From then on its responses never go through the asset LRU, across
// restarts, until the mark is cleared. Each mark is one file in MarkDir,
// named by markName and holding the scope as JSON.

// markName is the file name of s's mark: the hex sha256 of its fields
// joined by NUL bytes.
func markName(s Scope) string {
	sum := sha256.Sum256([]byte(s.Account + "\x00" + s.App + "\x00" + s.Instance))
	return hex.EncodeToString(sum[:])
}

// MarkOptInFor makes the mark of t's scope durable for the render t began,
// unless a Reset has ended t's epoch since: then it writes nothing and
// returns false, since that render's page cannot be published either. The
// mark is written to a temporary, fsynced, renamed into place, and the
// directory fsynced; OptedIn reports true only once all of that has
// succeeded.
//
// The epoch is checked under the scope's lock, and the check and the write
// are serialized with ResetAndClearOptIn by the scope's mark lock. So a
// departure either comes after the mark and clears it, or comes before the
// check and the mark is never written: a render begun before a departure
// cannot bring the mark back. A scope retired since t was taken has no
// state, or a new one on another epoch, and is not marked either.
func (x *Index) MarkOptInFor(t Ticket) (bool, error) {
	st := x.lookupScope(t.Scope)
	if st == nil {
		return false, nil
	}
	if st.marked.Load() {
		// Already durable: nothing is written, so no lock is needed.
		return st.epochIs(t.Epoch), nil
	}
	st.markMu.Lock()
	defer st.markMu.Unlock()
	if !st.epochIs(t.Epoch) {
		return false, nil
	}
	if st.marked.Load() {
		return true, nil
	}
	if x.cfg.beforeMarkWrite != nil {
		x.cfg.beforeMarkWrite()
	}
	raw, err := json.Marshal(t.Scope)
	if err != nil {
		return false, fmt.Errorf("pageindex: %w", err)
	}
	dir := x.cfg.MarkDir
	name := filepath.Join(dir, markName(t.Scope))
	tmp := fmt.Sprintf("%s.tmp-%016x", name, random64())
	if err := writeSynced(tmp, raw); err != nil {
		os.Remove(tmp)
		return false, err
	}
	if err := os.Rename(tmp, name); err != nil {
		os.Remove(tmp)
		return false, fmt.Errorf("pageindex: %w", err)
	}
	if err := syncDir(dir); err != nil {
		return false, err
	}
	st.marked.Store(true)
	return true, nil
}

// epochIs reports whether st's epoch is still epoch.
func (st *scopeState) epochIs(epoch uint64) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.epoch == epoch
}

// ResetAndClearOptIn is Reset and then ClearOptIn as one step against
// MarkOptInFor: it holds the scope's mark lock across both, so no render
// begun before it can write the mark after it. It is the step for an
// instance that has left the box or switched pages off. When s holds no
// mark it does no I/O.
//
// Once the mark is gone the scope is retired: the index forgets its state,
// so departed instances cost no memory and no reload work however many
// come and go. A ticket taken before it still never publishes or marks:
// Finish and MarkOptInFor find no state, or a new one, whose epoch no
// earlier state of this process had (nextEpoch). A mark that cannot be
// removed keeps the scope, for the next call to try again.
func (x *Index) ResetAndClearOptIn(s Scope) error {
	st := x.lookupScope(s)
	if st == nil {
		return nil
	}
	st.markMu.Lock()
	defer st.markMu.Unlock()
	x.Reset(s)
	if st.marked.Load() {
		if err := x.clearMarkLocked(s, st); err != nil {
			return err
		}
	}
	x.retire(s, st)
	return nil
}

// ClearOptIn removes s's mark and fsyncs the directory. OptedIn reports
// false once the file is gone, even if the directory sync then fails.
func (x *Index) ClearOptIn(s Scope) error {
	st := x.scope(s)
	st.markMu.Lock()
	defer st.markMu.Unlock()
	return x.clearMarkLocked(s, st)
}

// clearMarkLocked is ClearOptIn under st.markMu.
func (x *Index) clearMarkLocked(s Scope, st *scopeState) error {
	dir := x.cfg.MarkDir
	if err := os.Remove(filepath.Join(dir, markName(s))); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("pageindex: %w", err)
	}
	st.marked.Store(false)
	return syncDir(dir)
}

// OptedIn reports whether s holds a durable mark.
func (x *Index) OptedIn(s Scope) bool {
	st := x.lookupScope(s)
	return st != nil && st.marked.Load()
}

// loadMarks creates MarkDir if needed, removes the temporaries a crash can
// leave in it, and marks every scope whose mark file it finds. A file that
// is not a mark it can read is left alone.
func (x *Index) loadMarks() error {
	dir := x.cfg.MarkDir
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("pageindex: %w", err)
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("pageindex: %w", err)
	}
	for _, de := range ents {
		name := de.Name()
		if !de.Type().IsRegular() {
			continue
		}
		if strings.Contains(name, ".tmp-") {
			if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("pageindex: %w", err)
			}
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return fmt.Errorf("pageindex: %w", err)
		}
		var s Scope
		if json.Unmarshal(raw, &s) != nil || markName(s) != name {
			continue
		}
		x.scope(s).marked.Store(true)
	}
	return nil
}

// writeSynced writes data to a new file at path and fsyncs it.
func writeSynced(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("pageindex: %w", err)
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("pageindex: %w", err)
	}
	return nil
}

// syncDir fsyncs dir, so the renames and removals in it are durable.
// Windows cannot sync a directory handle; the edge does not run there.
func syncDir(dir string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("pageindex: %w", err)
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("pageindex: %w", err)
	}
	return nil
}
