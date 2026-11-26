package domains

// THE INVARIANT (#1429, spec round 2, option A):
//
// control/certs/<host>+import holds only an entry whose binding matched the
// host's claim at the moment it was confirmed; an entry is withdrawn only by
// the revision that was read, so no writer or deleter acting on a stale view
// can replace or delete an entry bound to a newer acquisition; an unreadable
// claim is never read as a detached one.
//
// Authority is the binding's four fields: (Host, Account, App,
// ClaimCreated). The claim's acq field belongs to host-claim mode, and a
// host-claim console does not register the import door, so created_at is
// the acquisition stamp. It is second-granular: two acquisitions of one
// host that collide on all four fields within one second are, by
// definition, the same authority (same account, same app), and an import
// made for one serves the other.
//
// This file is the only implementation of each decision:
//
//   - WriteImport: the only writer (the console's import door).
//   - RemoveImport: the only operator delete (the console's remove door).
//   - ReconcileImport and StaleImport: the only cleanup delete and the only
//     cleanup decision (the issuer's reconcile).
//
// One ordering rule makes the CAS sufficient, and every function here
// follows it: read the entry's revision FIRST, then the claim, then act
// conditionally on that revision. Any entry bound to an acquisition newer
// than the claim that was read must have been written after that claim
// read, so after the entry read, so it carries a different revision and the
// conditional Put or delete refuses. Reading the claim first leaves a window
// in which a successor's import can be read, judged against the old claim,
// and replaced or deleted (certimport_sim_test.go's mutation shows it).

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// ImportKey is host's import entry in the deployment bucket.
func ImportKey(host string) string { return "control/certs/" + ImportName(host) }

// importAttempts bounds each loop here: a lost race re-reads everything
// and tries again, three times at most.
const importAttempts = 3

// ErrImportNoClaim is the refusal when host's claim is not a live exact
// claim held by the caller's account and app, or stopped being one before
// the write was confirmed.
var ErrImportNoClaim = errors.New("domains: no live claim for this import")

// ErrImportRace is three lost races in a row.
var ErrImportRace = errors.New("domains: import changed under three attempts")

// ErrImportStoreUnsupported is a store that cannot delete conditionally.
// WriteImport refuses it before writing anything: a write it could not
// withdraw would break the invariant.
var ErrImportStoreUnsupported = errors.New("domains: this store cannot delete conditionally, so it cannot hold imports")

// ErrImportWithdrawFailed is a write that could not be confirmed and then
// could not be withdrawn. The entry stays until the reconcile, which
// deletes it once it reads the claim that does not match. It never
// matches ErrImportNoClaim.
var ErrImportWithdrawFailed = errors.New("domains: import written but neither confirmed nor withdrawn")

// importConfirmReads is how many times the confirm step tries to read the
// claim before it gives up and withdraws; importConfirmBackoff is the wait
// before each retry (a test seam). importFinishTimeout bounds the confirm
// and the withdraw together, which run detached from the caller's context:
// once the Put has landed, a cancelled request must neither leave the write
// unconfirmed nor withdraw a good one.
const importConfirmReads = 3

var (
	importConfirmBackoff = 100 * time.Millisecond
	importFinishTimeout  = 10 * time.Second
)

// claimHoldsImports reports whether c is a claim an import may be bound
// to: an exact name, proven, not a catch-all, not quarantined, with an
// acquisition stamp. It is half of ImportBinding.Matches, and the whole of
// the writer's and remover's claim check.
func claimHoldsImports(c Claim) bool {
	return c.CreatedAt != "" && !c.Pending && !c.Instances && !strings.HasPrefix(c.Host, "*.") &&
		c.OwnershipState != "quarantined"
}

// readImportClaim reads host's claim for the functions below. absent is
// true only for a confirmed absence; any other failure is an error, never
// an absence.
func readImportClaim(ctx context.Context, s release.Store, host string) (c *Claim, absent bool, err error) {
	c, err = GetClaim(ctx, s, host)
	if errors.Is(err, os.ErrNotExist) {
		return nil, true, nil
	}
	if err != nil {
		return nil, false, err
	}
	return c, false, nil
}

// readImportEntry reads host's entry and its revision; etag "" means
// confirmed absent.
func readImportEntry(ctx context.Context, s release.Store, host string) (raw []byte, etag string, err error) {
	raw, etag, err = s.Get(ctx, ImportKey(host))
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	if etag == "" {
		return nil, "", fmt.Errorf("domains: import %s: read without a revision", host)
	}
	return raw, etag, nil
}

// WriteImport creates or replaces host's import for the claim account and
// app hold, and returns that claim. entry builds the bytes from the claim
// it is handed (EncodeImport with a binding of host, account, app and the
// claim's CreatedAt); it may be called once per attempt.
//
// A store that cannot delete conditionally is refused before anything is
// written (ErrImportStoreUnsupported). Each attempt reads afresh, in the
// file's order: the entry's revision, then the claim, then a Put
// conditional on the revision read (create-only when absent). A lost race
// starts a new attempt from new reads, never a retry with only a new
// revision. After the Put the claim is read again, up to three times on a
// read failure; the write is withdrawn, by the revision it created and
// nothing else, only on a confirmed mismatch or absence or when the reads
// run out. A withdraw that fails is ErrImportWithdrawFailed.
func WriteImport(ctx context.Context, s release.Store, host, account, app string, entry func(Claim) []byte) (Claim, error) {
	if !validHostShape(host) || account == "" || app == "" {
		return Claim{}, ErrImportNoClaim
	}
	if _, ok := s.(release.ConditionalDeleter); !ok {
		return Claim{}, ErrImportStoreUnsupported
	}
	key := ImportKey(host)
	for attempt := 0; attempt < importAttempts; attempt++ {
		_, etag, err := readImportEntry(ctx, s, host)
		if err != nil {
			return Claim{}, err
		}
		c, absent, err := readImportClaim(ctx, s, host)
		if err != nil {
			return Claim{}, err
		}
		if absent || c.Host != host || c.Account != account || c.App != app || !claimHoldsImports(*c) {
			return Claim{}, ErrImportNoClaim
		}
		binding := ImportBinding{Host: host, Account: account, App: app, ClaimCreated: c.CreatedAt}
		written, err := s.Put(ctx, key, entry(*c), etag)
		if errors.Is(err, release.ErrCASConflict) {
			continue
		}
		if err != nil {
			return Claim{}, err
		}
		return finishImport(ctx, s, host, key, written, binding, *c)
	}
	return Claim{}, ErrImportRace
}

// finishImport is WriteImport after its Put: confirm the claim still
// matches the binding, else withdraw the revision written. It runs on its
// own bounded context, detached from the caller's.
func finishImport(ctx context.Context, s release.Store, host, key, written string, binding ImportBinding, held Claim) (Claim, error) {
	fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), importFinishTimeout)
	defer cancel()
	var readErr error
	reason := "the claim changed"
	for read := 0; read < importConfirmReads; read++ {
		if read > 0 && !waitImportBackoff(fctx) {
			break
		}
		now, absent, err := readImportClaim(fctx, s, host)
		if err != nil {
			readErr, reason = err, "the claim could not be read"
			continue
		}
		if !absent && binding.Matches(*now) {
			return held, nil
		}
		readErr = nil
		if absent {
			reason = "the claim is gone"
		}
		break
	}
	if werr := withdrawImport(fctx, s, key, written); werr != nil {
		return Claim{}, fmt.Errorf("%w: %s, and the withdraw failed: %v", ErrImportWithdrawFailed, reason, werr)
	}
	if readErr != nil {
		return Claim{}, readErr
	}
	return Claim{}, ErrImportNoClaim
}

func waitImportBackoff(ctx context.Context) bool {
	if importConfirmBackoff <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(importConfirmBackoff)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}

// withdrawImport deletes the revision this process wrote. A conflict means
// someone has replaced it since, and theirs stays.
func withdrawImport(ctx context.Context, s release.Store, key, etag string) error {
	err := release.DeleteIfMatch(ctx, s, key, etag)
	if errors.Is(err, release.ErrCASConflict) {
		return nil
	}
	return err
}

// RemoveImport deletes host's import for the claim account and app hold.
// It reads the entry's revision, then the claim (which must still be a
// live claim of account and app, else ErrImportNoClaim), then deletes
// conditionally on that revision; a lost race starts again from new reads.
// removed is false when there was no entry. b and cert describe what was
// removed when it parsed (cert nil otherwise). A store that cannot delete
// conditionally deletes nothing and is an error.
func RemoveImport(ctx context.Context, s release.Store, host, account, app string) (removed bool, b ImportBinding, cert *tls.Certificate, err error) {
	if !validHostShape(host) || account == "" || app == "" {
		return false, ImportBinding{}, nil, ErrImportNoClaim
	}
	for attempt := 0; attempt < importAttempts; attempt++ {
		raw, etag, err := readImportEntry(ctx, s, host)
		if err != nil {
			return false, ImportBinding{}, nil, err
		}
		if etag == "" {
			return false, ImportBinding{}, nil, nil
		}
		c, absent, err := readImportClaim(ctx, s, host)
		if err != nil {
			return false, ImportBinding{}, nil, err
		}
		if absent || c.Account != account || c.App != app || !claimHoldsImports(*c) {
			return false, ImportBinding{}, nil, ErrImportNoClaim
		}
		err = release.DeleteIfMatch(ctx, s, ImportKey(host), etag)
		if errors.Is(err, release.ErrCASConflict) {
			continue
		}
		if err != nil {
			return false, ImportBinding{}, nil, err
		}
		if pb, pc, perr := ParseImport(raw); perr == nil {
			return true, pb, pc, nil
		}
		return true, ImportBinding{}, nil, nil
	}
	return false, ImportBinding{}, nil, ErrImportRace
}

// The reconcile's reasons. Fixed sentences: no entry or claim bytes.
const (
	ImportStaleUnreadable = "entry does not parse"
	ImportStaleOtherHost  = "entry is bound to another hostname"
	ImportStaleExpired    = "certificate expired"
	ImportStaleNoClaim    = "claim is gone"
	ImportStaleNotHeld    = "claim is pending, a catch-all or quarantined"
	ImportStaleOtherOwner = "claim is held by another account or app"
	ImportStaleReacquired = "claim was acquired again since the import"
)

// StaleImport is the reconcile's only delete decision for host's entry
// raw, judged against claim: nil with claimUnread false means confirmed
// absent; claimUnread means the claim could not be read, which keeps the
// entry (an unreadable claim is never read as a detached one). An entry
// whose leaf expired more than grace ago is stale whatever the claim says.
//
// The claim must have been read AFTER raw's revision was read, and a
// stale verdict acted on only with a delete conditional on that revision
// (ReconcileImport does both). A claim view older than the entry can
// misjudge a successor's import.
func StaleImport(host string, raw []byte, claim *Claim, claimUnread bool, now time.Time, grace time.Duration) (reason string, stale bool) {
	b, cert, err := ParseImport(raw)
	if err != nil {
		return ImportStaleUnreadable, true
	}
	if b.Host != host {
		return ImportStaleOtherHost, true
	}
	if now.After(cert.Leaf.NotAfter.Add(grace)) {
		return ImportStaleExpired, true
	}
	if claimUnread {
		return "", false
	}
	if claim == nil {
		return ImportStaleNoClaim, true
	}
	if b.Matches(*claim) {
		return "", false
	}
	switch {
	case claim.Account != b.Account || claim.App != b.App:
		return ImportStaleOtherOwner, true
	case !claimHoldsImports(*claim):
		return ImportStaleNotHeld, true
	default:
		return ImportStaleReacquired, true
	}
}

// ReconcileImport is one reconcile step for host: read the entry and its
// revision, then the claim, judge with StaleImport, and delete only that
// revision. A failed claim read keeps the entry. A lost delete race
// deletes nothing and reports deleted false: the next pass judges the new
// revision. reason is StaleImport's, for the one log line per delete.
func ReconcileImport(ctx context.Context, s release.Store, host string, now time.Time, grace time.Duration) (deleted bool, reason string, err error) {
	raw, etag, err := readImportEntry(ctx, s, host)
	if err != nil || etag == "" {
		return false, "", err
	}
	c, absent, cerr := readImportClaim(ctx, s, host)
	if !absent && cerr == nil && c == nil {
		cerr = fmt.Errorf("domains: claim %s: read nothing", host)
	}
	reason, stale := StaleImport(host, raw, c, cerr != nil, now, grace)
	if !stale {
		return false, "", cerr
	}
	err = release.DeleteIfMatch(ctx, s, ImportKey(host), etag)
	if errors.Is(err, release.ErrCASConflict) {
		return false, "", nil
	}
	if err != nil {
		return false, "", err
	}
	return true, reason, nil
}
