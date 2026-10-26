package instancectl

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/controlsock"
)

// EgressDueDir is where root keeps what each host slice still owes the
// services running in it (#328, final review F1): one file per slice,
// named for the slice, holding "grant" or "revoke". It is written before
// the slice's allow is, and removed once the change has reached every
// running service (reach); the directory goes when it is empty. A control service that exits in between
// (a crash, a restart, an upgrade) leaves the file, and the next one
// finds it: the first sweep at its start, a start path's Assert, or any
// later sweep finishes the change, though the slice already reads back
// what is wanted. Without it that slice would read as done, and a running
// unit could keep the filter the slice no longer holds (the kernel
// findings at the top of egress.go).
//
// It is under /run, so it goes at reboot with the runtime allows it
// guards, in root's control directory beside the control socket: the
// directory the control service may write (carlos-instance-control.service
// ReadWritePaths), which the agent's group may list but not write, and
// which every instance unit has as InaccessiblePaths. The directory itself
// is root's alone (0700).
const EgressDueDir = controlsock.Dir + "/egress-due"

// The file's contents. Anything else, a torn write included, reads as a
// revoke: the stronger obligation.
const (
	dueGrantText  = "grant"
	dueRevokeText = "revoke"
)

// isHostSliceName is true for a per-host slice's unit name, the only names
// a file in DueDir may have.
func isHostSliceName(name string) bool {
	esc, ok := strings.CutPrefix(name, hostSlicePrefix)
	if !ok {
		return false
	}
	esc, ok = strings.CutSuffix(esc, ".slice")
	if !ok || esc == "" || strings.ContainsRune(name, '/') {
		return false
	}
	_, ok = Unescape(esc)
	return ok
}

// persistDueLocked writes slice's file for d, or removes it for dueNone.
// The caller holds e.mu. With no DueDir it does nothing (tests that keep
// what is owed in memory only).
func (e *EgressAsserter) persistDueLocked(slice string, d egressDue) error {
	if e.DueDir == "" {
		return nil
	}
	if !isHostSliceName(slice) {
		return fmt.Errorf("%q is not a host slice", slice)
	}
	path := filepath.Join(e.DueDir, slice)
	if d == dueNone {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if len(e.due) == 0 {
			// Nothing is owed: the directory goes too, so a box (and a
			// test's fixture root) holds none of it at rest. Anything
			// still in it (a file whose removal failed) keeps it.
			_ = os.Remove(e.DueDir)
		}
		return nil
	}
	if err := ensureDueDir(e.DueDir); err != nil {
		return err
	}
	text := dueRevokeText
	if d == dueGrant {
		text = dueGrantText
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.WriteString(text + "\n")
	return errors.Join(werr, f.Close())
}

// ensureDueDir makes dir (one level: its parent, root's control directory,
// must already be there, with the ownership the box gives it) private to
// root, and refuses anything there that is not a directory.
func ensureDueDir(dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	return nil
}

// loadDueLocked merges what DueDir says each slice owes into e.due: a
// revoke on disk outranks a grant in memory, and nothing in memory is
// dropped (a removal that failed leaves its file, and loading it again
// only makes the change be applied once more). The caller holds e.mu. A
// directory that is not there owes nothing.
func (e *EgressAsserter) loadDueLocked() error {
	e.dueLoaded = true
	if e.DueDir == "" {
		return nil
	}
	entries, err := os.ReadDir(e.DueDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, ent := range entries {
		name := ent.Name()
		if !ent.Type().IsRegular() || !isHostSliceName(name) {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(e.DueDir, name))
		if errors.Is(err, fs.ErrNotExist) {
			continue // discharged between the list and the read
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		d := dueRevoke
		if strings.TrimSpace(string(raw)) == dueGrantText {
			d = dueGrant
		}
		if e.due == nil {
			e.due = map[string]egressDue{}
		}
		if e.due[name] < d {
			e.due[name] = d
		}
	}
	return errors.Join(errs...)
}

// ensureDueLoadedLocked loads DueDir once, the first time anything asks
// what a slice owes, so a start path that comes before the first sweep of
// a fresh control service sees what the last one left. The caller holds
// e.mu.
func (e *EgressAsserter) ensureDueLoadedLocked() {
	if e.dueLoaded {
		return
	}
	if err := e.loadDueLocked(); err != nil {
		e.logf("egress: reading the changes owed in %s: %v", e.DueDir, err)
	}
}

// reloadDue reads DueDir again; every sweep does, so a file whose removal
// failed is taken up again, and so is one a fresh control service could
// not read at its start.
func (e *EgressAsserter) reloadDue() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.loadDueLocked(); err != nil {
		e.logf("egress: reading the changes owed in %s: %v", e.DueDir, err)
	}
}

// dueSlices is every slice that owes something, sorted.
func (e *EgressAsserter) dueSlices() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.ensureDueLoadedLocked()
	out := make([]string, 0, len(e.due))
	for s := range e.due {
		out = append(out, s)
	}
	slices.Sort(out)
	return out
}

// clearDue records that slice owes nothing more; a file that could not be
// removed is logged, and the next sweep applies the change again.
func (e *EgressAsserter) clearDue(slice string) {
	if err := e.setDue(slice, dueNone); err != nil {
		e.logf("egress: %s: removing the change it owed from %s: %v", slice, e.DueDir, err)
	}
}

// keepDueRevoke records that slice still owes a revoke; it is in memory
// whatever the disk says, and a failed write is logged.
func (e *EgressAsserter) keepDueRevoke(slice string) {
	if err := e.setDue(slice, dueRevoke); err != nil {
		e.logf("egress: %s: recording the revoke it owes in %s: %v", slice, e.DueDir, err)
	}
}
