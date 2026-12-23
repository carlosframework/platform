package activator

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"strings"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/safefile"
)

// The promotion invariant (#2053, review rounds 1 to 7). The legacy
// staging fallback mirrors moves/<host>/ over the instance's own prefix,
// deleting what staging lacks, so it may only run once the staged copy is
// proven restorable, and only the copy that was proven is mirrored:
//
//   - a cheap early refusal first, from the listing alone: a chain no
//     restore can start from, a file listed too short to be a backup file,
//     two formats side by side (lease.ListedCopy.Restorable). It carries
//     no safety claim; it spares the trial restore a copy the listing
//     already condemns;
//   - a promotion that would replace nothing needs no proof (round 6,
//     Fable P2): when the own prefix already holds exactly the staged
//     files, by key and ETag, lock.json aside (lease.MirrorIsNoOp), as a
//     promotion that landed leaves it, and neither side holds a v0.3 file
//     (holdsV3, round 7), nothing is destroyed, so the trial restore is
//     skipped. Without this, staging that outlived the wake
//     that promoted it would cost every later wake a second restore, and
//     a database whose restore and check fill most of the wake's ceiling
//     would time out on every wake. The mirror's own listing of the own
//     prefix must still be a no-op, or the wake fails;
//   - otherwise the proof: a trial restore of the staged copy into a private
//     file under the agent's own PromoteProofDir, checked with
//     lease.CheckDB (lease.ProveRestore). Only a copy that restores and
//     passes is promoted. A restore that fails on the copy's own bytes or
//     chain, or a database that fails its check, is an unusable copy; a
//     storage, transport or local-disk failure is an ordinary failed wake,
//     which retries and pages nobody;
//   - a staged copy with no backup file at all is promoted only over an
//     own prefix with none either (nothing on either side boots fresh, as
//     before); over an own prefix that holds a backup it serves neither
//     lineage, so it is refused;
//   - what was proven is what is mirrored: the listing the copy was judged
//     from is taken before the trial restore, and the mirror's own listing
//     of staging, taken after it, must be exactly that one (judgedSource),
//     or it stops before its first copy; and when staging held no backup
//     file, the mirror's listing of the own prefix must still hold none.
//     A change to staging that outlasts the trial restore therefore fails
//     the wake; only one made and undone again entirely between the two
//     listings is beyond them;
//   - the mirror runs in promotion mode (lease.MirrorPrefixPromote): it
//     deletes nothing from the own prefix unless every copy landed.
//
// A refusal changes nothing in either prefix. Restore fails the wake, the
// start is reported as unusable_copy and the operator is paged, naming the
// staged copy, not the instance's own replica (unusableCopy). A staged
// chain that is proven still wins over the own prefix (the boomerang rule).
//
// The cost: a landing move's first wake restores the copy twice, once to
// prove it and once from the promoted own prefix, so its download and its
// integrity check are paid twice, on that one wake only.

// PromoteProofDir is the agent's own directory, under the data directory,
// where a staged copy's trial restore is written and removed again: one
// file per host while it is proven, named by a hash of the host so nothing
// that reads the data directory takes it for the host's own file
// (internal/layout lists it as a platform name). Like the page stamps, it
// is out of every instance's reach only where instances do not run as the
// agent's own uid.
const PromoteProofDir = ".promote-proof"

// proveStaged is the trial restore, behind a var so tests need no S3.
var proveStaged = lease.ProveRestore

// unusableCopy is a refusal to restore from the copy at where, which is
// not the instance's own replica: the page and the log name where.
type unusableCopy struct {
	where string // s3://bucket/prefix/
	err   error  // wraps lease.ErrNoRestorableBackup
}

func (e *unusableCopy) Error() string { return e.where + ": " + e.err.Error() }
func (e *unusableCopy) Unwrap() error { return e.err }

// errStagedNoBackup is staging with objects but no backup file, over an
// own prefix that holds one.
var errStagedNoBackup = fmt.Errorf("%w: the staged copy holds no backup file, while the instance's own replica does", lease.ErrNoRestorableBackup)

// errStagedCopyChanged is the mirror finding staging other than the copy
// that was judged. Not an unusable backup: the wake fails, nothing was
// changed, and the next wake judges staging again.
var errStagedCopyChanged = errors.New("activator: the staged copy changed after it was judged; nothing was promoted, and the next wake judges it again")

// errOwnCopyChanged is the mirror finding the own prefix other than the
// listing that let a staged copy with no backup file through. Like
// errStagedCopyChanged, not an unusable backup.
var errOwnCopyChanged = errors.New("activator: the instance's own replica changed after the staged copy was judged; nothing was promoted, and the next wake judges it again")

// judgeStagedCopy is the invariant's judgement of staged, host's staging
// listing, before anything is written. First the listing's early refusal;
// then one listing of the own prefix. For a copy that holds a backup: when
// the own prefix already holds exactly the staged LTX files (the no-op
// shortcut, lease.MirrorIsNoOp, lock.json aside, and no v0.3 file on
// either side, holdsV3), nothing would be replaced, so there is no trial
// restore and the own listing is pinned to stay a no-op (ownNoOp);
// otherwise the trial restore (proveStagedCopy). For a copy with no
// backup file: refused over an own prefix that holds one, else the own
// prefix is pinned to hold none (pinOwn). It returns the mirror store the
// promotion must run on, pinned to the listings it judged.
func (b *ExecBackend) judgeStagedCopy(ctx context.Context, host string, staged map[string]lease.MirrorObject) (judgedSource, error) {
	where := fmt.Sprintf("s3://%s/%s", b.Cfg.Bucket, MovesPrefix(host))
	pinned := judgedSource{MirrorStore: b.Mirror, bucket: b.Cfg.Bucket, prefix: MovesPrefix(host), judged: staged}
	c := lease.ClassifyListing(MovesPrefix(host), staged)
	if err := c.Restorable(ctx); err != nil {
		if errors.Is(err, lease.ErrNoRestorableBackup) {
			return judgedSource{}, &unusableCopy{where: where, err: err}
		}
		return judgedSource{}, fmt.Errorf("judge the staged copy %s: %w", where, err)
	}
	own := b.Cfg.hibernatePrefix(host) + "/"
	listed, err := b.Mirror.List(ctx, b.Cfg.Bucket, own)
	if err != nil {
		return judgedSource{}, fmt.Errorf("list s3://%s/%s to judge the staged copy %s: %w", b.Cfg.Bucket, own, where, err)
	}
	if c.HasBackup() {
		if lease.MirrorIsNoOp(MovesPrefix(host), staged, own, listed) && !holdsV3(MovesPrefix(host), staged) && !holdsV3(own, listed) {
			// Nothing would be replaced, so nothing needs proving
			// (round 6): the mirror must find the own prefix so still.
			pinned.ownPrefix, pinned.ownNoOp = own, true
			return pinned, nil
		}
		return pinned, b.proveStagedCopy(ctx, host, where)
	}
	if lease.ClassifyListing(own, listed).HasBackup() {
		return judgedSource{}, &unusableCopy{where: where, err: errStagedNoBackup}
	}
	pinned.ownPrefix, pinned.pinOwn = own, true
	return pinned, nil
}

// holdsV3 reports whether objs holds any key under prefix's generations/,
// where litestream v0.3 keeps its files. v0.3 is never a no-op (round 7,
// Astra P1-1): its restore picks a snapshot by the objects' LastModified,
// which a listing's keys and ETags do not carry, so two prefixes that
// match object for object can still restore different generations, and
// the real restore could take an older healthy one where staging's own
// selection is broken. Such a copy is proven like any other.
func holdsV3(prefix string, objs map[string]lease.MirrorObject) bool {
	for k := range objs {
		if strings.HasPrefix(strings.TrimPrefix(k, prefix), "generations/") {
			return true
		}
	}
	return false
}

// proveStagedCopy is the trial restore of host's staged copy at where:
// nil once it restored and passed its check; an unusableCopy when the
// copy itself cannot be restored; any other error as it is, for the wake
// to fail and retry.
func (b *ExecBackend) proveStagedCopy(ctx context.Context, host, where string) error {
	if b.DataDir == "" {
		return fmt.Errorf("prove the staged copy %s: no data directory for a trial restore", where)
	}
	dir := filepath.Join(b.DataDir, PromoteProofDir)
	if err := safefile.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("prove the staged copy %s: %w", where, err)
	}
	sum := sha256.Sum256([]byte(host))
	err := proveStaged(ctx, b.Cfg.Bucket, strings.TrimSuffix(MovesPrefix(host), "/"), b.Cfg.Region, dir, hex.EncodeToString(sum[:16]))
	switch {
	case err == nil:
		return nil
	case errors.Is(err, lease.ErrNoRestorableBackup):
		return &unusableCopy{where: where, err: err}
	}
	return fmt.Errorf("prove the staged copy %s: %w", where, err)
}

// judgedSource is the mirror store the promotion runs on. Its listing of
// the staging prefix must be exactly the judged one, or it answers
// errStagedCopyChanged; when staging held no backup file, its listing of
// the own prefix must still hold none, or it answers errOwnCopyChanged
// (the lease's own lock.json, renewed meanwhile, is no backup file:
// Fable round 4, P3); and when the promotion was judged to replace
// nothing and so went unproven, its listing of the own prefix must still
// make the mirror a no-op (lease.MirrorIsNoOp, lock.json aside), or it
// answers errOwnCopyChanged too (round 6). MirrorPrefix lists both before
// it copies or deletes anything. Every other call passes through.
type judgedSource struct {
	lease.MirrorStore
	bucket, prefix string
	judged         map[string]lease.MirrorObject

	pinOwn    bool // staging held no backup: the own prefix must hold none
	ownNoOp   bool // the promotion was judged to replace nothing, unproven
	ownPrefix string
}

func (m judgedSource) List(ctx context.Context, bucket, prefix string) (map[string]lease.MirrorObject, error) {
	got, err := m.MirrorStore.List(ctx, bucket, prefix)
	if err != nil || bucket != m.bucket {
		return got, err
	}
	switch {
	case prefix == m.prefix && !maps.Equal(got, m.judged):
		return nil, errStagedCopyChanged
	case m.pinOwn && prefix == m.ownPrefix && lease.ClassifyListing(prefix, got).HasBackup():
		return nil, errOwnCopyChanged
	case m.ownNoOp && prefix == m.ownPrefix && !lease.MirrorIsNoOp(m.prefix, m.judged, prefix, got):
		return nil, errOwnCopyChanged
	}
	return got, nil
}
