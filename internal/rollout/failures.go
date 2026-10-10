package rollout

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// FailureFile is the failure records' home in the agent's data dir (spec
// §8.4): on disk, so a record survives an agent restart.
const FailureFile = "swap-failures.json"

// FailureRecord holds one build off this box for instances that have not
// served it (spec §8.4). Its scope is (Account, App, Build) on this box;
// Host is the instance whose attempt failed, kept for status.
type FailureRecord struct {
	Account string `json:"account"`
	App     string `json:"app"`
	Build   string `json:"build"`
	Host    string `json:"host"`
	Cause   string `json:"cause"`
	Mode    string `json:"mode"`
	Reason  string `json:"reason"`
	// PromotedAt is the PromotedAt of the channel pointer the build failed
	// under (spec rev 14 §8.4). A pointer naming the same build with a newer
	// one, which only `carlos promote --retry` or a fresh promotion can sign,
	// clears the record: the refusal records' rule (internal/release/
	// refusal.go), so the two kinds of record behave alike.
	PromotedAt time.Time `json:"promoted_at"`
	At         time.Time `json:"at"`
	// HeldDown are instances where a hold build executed and failed (spec
	// §6.4, §8.3): nothing falls back automatically on them, so their wakes
	// are refused until a newer build or a retry.
	HeldDown []string `json:"held_down,omitempty"`
	// Retried are instances `carlos instances retry` cleared: the record no
	// longer holds them, and their next attempt is a canary.
	Retried []string `json:"retried,omitempty"`
	// MarkHoldRan asks Record to set Host's hold-ran marker onto this
	// record's build in the same save (final review wave 2, N2): an attempt
	// that failed in hold mode, ran its build, and was not held down. It is
	// an instruction to Record, never stored in the record.
	MarkHoldRan bool `json:"-"`
}

// HoldRan is an instance's "hold ran" marker (final review wave 2, N2): a
// build that executed on it in hold mode and neither passed nor was held
// down there (an attempt superseded or stopped after its exec, a first wake
// whose observation was cancelled). It may have migrated the instance's
// database, so nothing falls back on that instance automatically (spec
// §6.4): while the marker stands the planner never boots the good build in
// place of the installed one (decideWake, planCheck). It is a restriction on
// the instance, not a failure of the build: it blocks no sibling and halts
// no cohort. Its own good-build write (a pass) or `carlos instances retry`
// clears it.
type HoldRan struct {
	Account string `json:"account"`
	App     string `json:"app"`
	Build   string `json:"build"`
}

type failureFile struct {
	Schema  int             `json:"schema"`
	Records []FailureRecord `json:"records"`
	// HoldRan is the hold-ran markers by host. It is additive to schema 1: an
	// agent that predates it ignores the key (encoding/json skips unknown
	// fields), and a file without it has no markers.
	HoldRan map[string]HoldRan `json:"hold_ran,omitempty"`
}

// FailureBook is the box's failure records. An empty path keeps them in
// memory only, which is what tests and the simulation use.
//
// Records handed out (Lookup, ForApp, List) are copies, inner slices
// included, because a status reader holds them outside the lock while
// RetryHost and Record edit the book.
type FailureBook struct {
	path string
	mu   sync.Mutex
	recs []FailureRecord
	// held is the hold-ran markers by host (HoldRan), saved with the records.
	held map[string]HoldRan
	// dirty is set when a save failed. Memory is the truth meanwhile, and
	// every later mutating call and Prune retries the save until it lands,
	// so the record still survives an agent restart (spec §8.4).
	dirty bool
}

// cloneRec copies r's host lists so the copy shares no array with r.
func cloneRec(r FailureRecord) FailureRecord {
	r.HeldDown = slices.Clone(r.HeldDown)
	r.Retried = slices.Clone(r.Retried)
	return r
}

// OpenFailureBook loads the book from dataDir. A file that exists but cannot
// be read is an error, never an empty book: an empty book would move every
// held instance straight back onto the build that failed.
func OpenFailureBook(dataDir string) (*FailureBook, error) {
	b := &FailureBook{path: filepath.Join(dataDir, FailureFile)}
	raw, err := os.ReadFile(b.path)
	if errors.Is(err, os.ErrNotExist) {
		return b, nil
	}
	if err != nil {
		return nil, err
	}
	var f failureFile
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("%s: %w", b.path, err)
	}
	if f.Schema != 1 {
		return nil, fmt.Errorf("%s: unknown schema %d", b.path, f.Schema)
	}
	b.recs = f.Records
	b.held = f.HoldRan
	return b, nil
}

// saveLocked writes the book and records whether the file is now behind
// memory, so a failure is retried by retryLocked rather than forgotten.
func (b *FailureBook) saveLocked() error {
	if b.path == "" {
		return nil
	}
	raw, err := json.MarshalIndent(failureFile{Schema: 1, Records: b.recs, HoldRan: b.held}, "", "  ")
	if err == nil {
		err = release.WriteFileAtomic(b.path, raw, 0o644)
	}
	b.dirty = err != nil
	return err
}

// retryLocked is the save a call that changed nothing still owes when an
// earlier save failed.
func (b *FailureBook) retryLocked() error {
	if !b.dirty {
		return nil
	}
	return b.saveLocked()
}

func (b *FailureBook) find(acct, app, build string) int {
	return slices.IndexFunc(b.recs, func(r FailureRecord) bool {
		return r.Account == acct && r.App == app && r.Build == build
	})
}

// Record writes r unless a record for its build already stands, in which case
// the first failure stands and only r's host is merged in: it leaves Retried
// (its retry was spent), joins HeldDown if r holds it down, and the record
// keeps the newer of the two PromotedAt stamps, so only a pointer signed
// after the latest failure clears it. The in-memory record is kept even when
// the file write fails, so the caller's transition still blocks the build;
// the error is for the journal, and the next call on the book (this one
// again, if nothing new, or Prune) retries the save. r.MarkHoldRan sets r's
// host's hold-ran marker in the same save.
func (b *FailureBook) Record(r FailureRecord) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	marked := r.MarkHoldRan && b.markLocked(r.Host, HoldRan{Account: r.Account, App: r.App, Build: r.Build})
	r.MarkHoldRan = false
	i := b.find(r.Account, r.App, r.Build)
	if i < 0 {
		r.Retried = nil
		b.recs = append(b.recs, cloneRec(r))
		return true, b.saveLocked()
	}
	cur := &b.recs[i]
	changed := marked
	if j := slices.Index(cur.Retried, r.Host); j >= 0 {
		cur.Retried = slices.Delete(slices.Clone(cur.Retried), j, j+1)
		changed = true
	}
	if r.PromotedAt.After(cur.PromotedAt) {
		cur.PromotedAt = r.PromotedAt
		changed = true
	}
	for _, h := range r.HeldDown {
		if !slices.Contains(cur.HeldDown, h) {
			cur.HeldDown = append(slices.Clone(cur.HeldDown), h)
			changed = true
		}
	}
	if !changed {
		return false, b.retryLocked()
	}
	return false, b.saveLocked()
}

// markLocked sets host's hold-ran marker to h and reports whether that
// changed anything. The caller holds b.mu and saves.
func (b *FailureBook) markLocked(host string, h HoldRan) bool {
	if cur, ok := b.held[host]; ok && cur == h {
		return false
	}
	if b.held == nil {
		b.held = map[string]HoldRan{}
	}
	b.held[host] = h
	return true
}

// MarkHoldRan sets host's hold-ran marker (HoldRan) and saves it: the
// outcome that set it changed nothing else in the book. A marker already
// standing for another build is replaced: the newest hold build to run on
// the instance is the one its database may now need.
func (b *FailureBook) MarkHoldRan(host string, h HoldRan) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.markLocked(host, h) {
		return b.retryLocked()
	}
	return b.saveLocked()
}

// HoldRanOn returns host's hold-ran marker, if one stands.
func (b *FailureBook) HoldRanOn(host string) (HoldRan, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	h, ok := b.held[host]
	return h, ok
}

// ClearHoldRan drops host's hold-ran marker: the instance recorded a new
// good build, or `carlos instances retry` named it. It reports whether a
// marker stood.
func (b *FailureBook) ClearHoldRan(host string) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.held[host]; !ok {
		return false, b.retryLocked()
	}
	delete(b.held, host)
	return true, b.saveLocked()
}

// Lookup returns the record for (acct, app, build), if one stands.
func (b *FailureBook) Lookup(acct, app, build string) (FailureRecord, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if i := b.find(acct, app, build); i >= 0 {
		return cloneRec(b.recs[i]), true
	}
	return FailureRecord{}, false
}

// Blocks reports whether host may not be moved onto build (spec §8.4). An
// instance that has served the build (served) is never blocked, and neither
// is one a host retry cleared.
func (b *FailureBook) Blocks(acct, app, build, host string, served bool) bool {
	if served {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	i := b.find(acct, app, build)
	return i >= 0 && !slices.Contains(b.recs[i].Retried, host)
}

// HeldDown reports whether host's wakes are refused after a failed hold
// attempt onto build (spec §6.4).
func (b *FailureBook) HeldDown(acct, app, build, host string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	i := b.find(acct, app, build)
	return i >= 0 && slices.Contains(b.recs[i].HeldDown, host) && !slices.Contains(b.recs[i].Retried, host)
}

// RetryHost is `carlos instances retry <host>`: it clears the record for that
// host only (spec §8.4). How the request reaches the box is plan 6's.
func (b *FailureBook) RetryHost(acct, app, build, host string) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	i := b.find(acct, app, build)
	if i < 0 || slices.Contains(b.recs[i].Retried, host) {
		return false, b.retryLocked()
	}
	cur := &b.recs[i]
	cur.Retried = append(slices.Clone(cur.Retried), host)
	if j := slices.Index(cur.HeldDown, host); j >= 0 {
		cur.HeldDown = slices.Delete(slices.Clone(cur.HeldDown), j, j+1)
	}
	return true, b.saveLocked()
}

// ClearOnPointer is `carlos promote --retry` as this box sees it: a signed
// channel pointer naming build whose PromotedAt is newer than the record's
// clears the record (spec rev 14 §8.4). The pointer's signature is verified
// by the caller's read; nobody can forge a fresh one.
func (b *FailureBook) ClearOnPointer(acct, app, build string, promotedAt time.Time) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	i := b.find(acct, app, build)
	if i < 0 || !promotedAt.After(b.recs[i].PromotedAt) {
		return false, b.retryLocked()
	}
	b.recs = slices.Delete(b.recs, i, i+1)
	return true, b.saveLocked()
}

// ForApp returns the app's records.
func (b *FailureBook) ForApp(acct, app string) []FailureRecord {
	b.mu.Lock()
	defer b.mu.Unlock()
	var out []FailureRecord
	for _, r := range b.recs {
		if r.Account == acct && r.App == app {
			out = append(out, cloneRec(r))
		}
	}
	return out
}

// Prune drops the records for builds no route on this box still has
// installed. "The record stays for any instance still on the failed build"
// (spec §8.4), and only for those. installed is called under the book's lock
// and must take no lock of its own (nor call back into the book). The
// scheduler runs Prune every sweep, so it also retries a save that failed.
func (b *FailureBook) Prune(installed func(acct, app, build string) bool) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	kept := b.recs[:0]
	for _, r := range b.recs {
		if installed(r.Account, r.App, r.Build) {
			kept = append(kept, r)
		}
	}
	if len(kept) == len(b.recs) {
		return b.retryLocked()
	}
	b.recs = kept
	return b.saveLocked()
}

// List returns a copy of every record, for status.
func (b *FailureBook) List() []FailureRecord {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]FailureRecord, len(b.recs))
	for i, r := range b.recs {
		out[i] = cloneRec(r)
	}
	return out
}
