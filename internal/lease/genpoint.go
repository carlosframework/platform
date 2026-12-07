package lease

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/benbjohnson/litestream"
	lss3 "github.com/benbjohnson/litestream/s3"
	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicagen"
)

// The by-hand restore of a storage-generations host whose wake was
// refused (ha_generation_refused; Task 14, `carlos ops ha-generations`).
// ListGenerations and VerifyGeneration only read. PointGeneration is the
// one operator path that accepts data loss, and the only code outside a
// take or a release that writes head.json or lock.json: it repoints
// head.json at a complete generation g-N and lowers the lock's take bound
// to g-N's newest L0 TXID, so the next take starts from g-N and keeps
// exactly the transactions up to that TXID.
//
// Every request is per operator invocation: nothing here polls.

// PointCreator is the box a head.json written by PointGeneration names in
// created_by: an operator's point, not a take.
const PointCreator = "carlos-ops-point"

// GenerationInfo is one generation under a location: its name and the
// highest MaxTXID among its current L0 files (0: none), the position a
// take would start its successor at.
type GenerationInfo struct {
	Name     string
	NewestL0 uint64
}

// HostGenerations is one read of a host's storage-generations state: its
// head.json, every generation under its location (replicagen.Root first
// when the root layout holds LTX files, then each g-* prefix in name
// order) and its lock with the store's time of that read (the zero time
// when the store gave none, or the lock is absent).
type HostGenerations struct {
	Head        Head
	HeadFound   bool
	Generations []GenerationInfo
	Lock        hafresh.View
	At          time.Time
}

// pointStores are the clients the operator verbs read and write through,
// built as the take's are.
type pointStores struct {
	st     release.Store
	vs     VersionedStore
	client lss3.S3API
	region string
}

func openPointStores(ctx context.Context, bucket, region string) (pointStores, error) {
	region, err := resolveRegion(ctx, region)
	if err != nil {
		return pointStores{}, err
	}
	client, region, err := newLeaserClient(ctx, region)
	if err != nil {
		return pointStores{}, err
	}
	st, err := NewFilesStore(ctx, bucket, region)
	if err != nil {
		return pointStores{}, err
	}
	vs, err := NewVersionedS3(ctx, map[string]string{bucket: region})
	if err != nil {
		return pointStores{}, err
	}
	return pointStores{st: st, vs: vs, client: client, region: region}, nil
}

// ListGenerations reads s3://bucket/loc's head.json and lock.json, lists
// the location's directories once, and lists each generation's L0
// directory once (the root's too, when the root layout holds LTX files).
// It writes nothing.
func ListGenerations(ctx context.Context, bucket, loc, region string) (HostGenerations, error) {
	key, err := lockKey(bucket, loc)
	if err != nil {
		return HostGenerations{}, err
	}
	s, err := openPointStores(ctx, bucket, region)
	if err != nil {
		return HostGenerations{}, err
	}
	var out HostGenerations
	var clock storeClock
	if out.Lock, err = readViewClock(ctx, s.client, bucket, key, &clock); err != nil {
		return HostGenerations{}, err
	}
	out.At = clock.last()
	if out.Head, _, out.HeadFound, err = ReadHead(ctx, s.st, loc); err != nil {
		return HostGenerations{}, err
	}
	base := loc + "/"
	dirs, err := s.st.ListDirs(ctx, base)
	if err != nil {
		return HostGenerations{}, fmt.Errorf("lease: list %s: %w", base, err)
	}
	var gens []string
	rootLevels := false
	for _, d := range dirs {
		name, ok := strings.CutPrefix(d, base)
		if !ok {
			continue
		}
		name = strings.TrimSuffix(name, "/")
		switch {
		case isLevelDir(name):
			rootLevels = true
		case name != replicagen.Root && replicagen.Valid(name):
			gens = append(gens, name)
		}
	}
	sort.Strings(gens)
	if rootLevels {
		// The root layout holds LTX files: only its L0 directory says
		// where it reached.
		n, err := newestL0(ctx, s.vs, bucket, base, base+"0000/")
		if err != nil {
			return HostGenerations{}, err
		}
		out.Generations = append(out.Generations, GenerationInfo{Name: replicagen.Root, NewestL0: n})
	}
	for _, g := range gens {
		p := replicagen.Prefix(loc, g)
		n, err := newestL0(ctx, s.vs, bucket, p, p+"0000/")
		if err != nil {
			return HostGenerations{}, err
		}
		out.Generations = append(out.Generations, GenerationInfo{Name: g, NewestL0: n})
	}
	return out, nil
}

// newestL0 lists prefix (one ListVersions, the L0 directory of the
// generation whose prefix is gen) and returns the highest MaxTXID among
// its current L0 files, 0 when there is none.
func newestL0(ctx context.Context, vs VersionedStore, bucket, gen, prefix string) (uint64, error) {
	listed, err := vs.ListVersions(ctx, bucket, prefix)
	if err != nil {
		return 0, fmt.Errorf("lease: list %s: %w", prefix, err)
	}
	var newest uint64
	for _, v := range listed {
		if !v.IsLatest || v.DeleteMarker {
			continue
		}
		if pos, ok := parseLTXKey(gen, v.Key); ok && pos.level == 0 {
			newest = max(newest, pos.max)
		}
	}
	return newest, nil
}

// ErrGenerationNoL0 is verify's answer for a generation that holds no L0
// file: damage to the folder itself, as a failed check or an unreachable
// transaction is (GenerationDamaged).
var ErrGenerationNoL0 = errors.New("it holds no L0 file")

// GenerationDamaged reports whether VerifyGeneration's err says the
// folder itself cannot be restored (no L0, no plan reaching its newest
// L0, or a restored copy that fails its check), as opposed to a storage,
// local or cancelled failure that says nothing about the folder (#1764).
func GenerationDamaged(err error) bool {
	return errors.Is(err, ErrGenerationNoL0) || errors.Is(err, litestream.ErrTxNotAvailable) || errors.Is(err, ErrCheckFailed)
}

// VerifyGeneration restores generation gen of s3://bucket/loc through its
// read-only client (BindReplica), pinned at its newest L0 TXID (the
// position a take would start from), into a throwaway file under dir,
// runs the integrity check (VerifyClientAt: CheckDB) and removes the
// file. It returns the TXID it restored to. A generation with no current
// L0 file is an error: there is nothing a take could start from.
func VerifyGeneration(ctx context.Context, bucket, loc, region, gen, dir string) (uint64, error) {
	if gen == replicagen.Root || !replicagen.Valid(gen) {
		return 0, fmt.Errorf("lease: verify: %q is not a generation name", gen)
	}
	r, err := BindReplica(ctx, bucket, loc, region, gen)
	if err != nil {
		return 0, err
	}
	itr, err := r.Client.LTXFiles(ctx, 0, 0, false)
	if err != nil {
		return 0, fmt.Errorf("lease: verify %s: list L0: %w", gen, err)
	}
	var T ltx.TXID
	for itr.Next() {
		T = max(T, itr.Item().MaxTXID)
	}
	if err := errors.Join(itr.Err(), itr.Close()); err != nil {
		return 0, fmt.Errorf("lease: verify %s: list L0: %w", gen, err)
	}
	if T == 0 {
		return 0, fmt.Errorf("lease: verify %s: %w", gen, ErrGenerationNoL0)
	}
	if _, err := VerifyClientAt(ctx, r.Client, replicagen.ClientPath(loc, gen), dir, uint64(T)); err != nil {
		return 0, err
	}
	return uint64(T), nil
}

// PointRequest is one point: repoint s3://Bucket/Loc at Generation,
// accepting the loss of every transaction after TXID, which must be
// exactly Generation's newest L0 TXID. Without Write it reads, checks
// and verifies, and returns the documents it would write. Verify is the
// integrity check (VerifyGeneration, into a throwaway directory): it
// returns the TXID it restored to.
type PointRequest struct {
	Bucket, Loc, Region string
	Generation          string
	TXID                uint64
	Write               bool
	Verify              func(ctx context.Context, gen string) (uint64, error)
}

// PointResult is what a point changed, or would change.
//
// HeadBody is the exact head.json the point writes, conditional on
// HeadETag, and LockBody the exact lock.json, conditional on LockETag: a
// point always writes both, head.json first (PointGeneration). HeadWritten
// and LockWritten say which writes landed.
type PointResult struct {
	Generation string
	NewestL0   uint64
	// OldHead is head.json as the point read it; Generation is its
	// generation or one of its history entries.
	OldHead Head
	// OldReached is the newest L0 TXID of the generation OldHead named.
	OldReached uint64
	// OldBound is the lock's take bound before the point
	// (hafresh.View.TakeBound); after it, the bound is exactly the
	// accepted TXID.
	OldBound    uint64
	Lock        hafresh.View
	HeadBody    []byte
	HeadETag    string
	LockBody    []byte
	LockETag    string
	HeadWritten bool
	LockWritten bool
}

// Point refusal reasons. Each refuses before any write.
const (
	PointLockAbsent    = "lock_absent"         // no lock.json: there is no lease to take
	PointLockUnknown   = "lock_unknown_fields" // lock.json has carlos_ fields a later release wrote
	PointLockHeld      = "lock_held"           // a box holds the lock and it has not expired
	PointNoStoreTime   = "no_store_time"       // the store sent no Date: head.json's times would have none
	PointNoHead        = "no_head"             // there is no head.json: no generation is retained (head_missing)
	PointNotRetained   = "not_retained"        // Generation is neither head.json's generation nor a history entry
	PointNoGeneration  = "no_generation"       // Generation holds no current object
	PointNotPlannable  = "not_plannable"       // a take could not start from Generation (Err: its *StartRefusal)
	PointTXIDAbove     = "txid_above_l0"       // TXID is above Generation's newest L0
	PointTXIDMismatch  = "txid_not_l0"         // TXID is below Generation's newest L0
	PointVerifyFailed  = "verify_failed"       // the restore or the integrity check failed
	PointLockChanged   = "lock_changed"        // lock.json changed while the point verified
	PointHeadChanged   = "head_changed"        // head.json changed while the point verified
	PointBadGeneration = "bad_generation"      // Generation is not a g-<N> name
)

// PointRefusal is a point refused before any write: Reason, with what the
// operator needs to see (the holder and its expiry, the newest L0, the
// unknown fields) and the cause in Err.
type PointRefusal struct {
	Reason   string
	Owner    string
	Until    time.Time
	NewestL0 uint64
	Fields   []string
	Err      error
}

func (r *PointRefusal) Error() string {
	s := "lease: point refused: " + r.Reason
	if r.Err != nil {
		s += ": " + r.Err.Error()
	}
	return s
}

func (r *PointRefusal) Unwrap() error { return r.Err }

// PointWriteError is a write of a point that did not land, or whose
// outcome is unknown. Doc is "head.json" or "lock.json"; Conflict says the
// write's condition failed (412: the document changed since the point
// read it, so it was not written); otherwise the outcome is unknown.
// HeadWritten says head.json was rewritten before it: a lock.json failure
// leaves head.json naming the generation with the lock's bound as it was.
type PointWriteError struct {
	Doc         string
	Conflict    bool
	HeadWritten bool
	Err         error
}

func (e *PointWriteError) Error() string {
	what := "outcome unknown"
	if e.Conflict {
		what = "it changed since it was read"
	}
	s := fmt.Sprintf("lease: point: write %s: %s", e.Doc, what)
	if e.HeadWritten {
		s += " (head.json was written)"
	}
	return s + ": " + e.Err.Error()
}

func (e *PointWriteError) Unwrap() error { return e.Err }

// PointGeneration repoints s3://Bucket/Loc at Generation. It is the one
// function that writes head.json and lock.json for an operator, and it
// writes only with Write:
//
//  1. Read lock.json (with the store's Date) and refuse an absent lock,
//     one with carlos_ fields this binary does not know, and a held lock
//     that has not expired by the store's time (lockHeld: expiry plus the
//     renewal margin). Read head.json, and refuse a Generation that is not
//     its generation or one of its history entries (not_retained; with no
//     head.json at all, no_head): retirement never deletes those, while
//     an abandoned prefix may still have an earlier holder's deletes in
//     flight (Task 14 R1, cut for this slice).
//  2. Refuse a Generation that holds no current object, one a take could
//     not start from (PlanStart's own refusals), and a TXID that is not
//     exactly its newest L0. Verify it (Verify), which must restore to
//     that same TXID.
//  3. Read lock.json and head.json again: either changed since step 1
//     refuses (lock_changed, head_changed). The lock read's Date is the
//     time head.json records (the store's, never this box's).
//  4. Build both documents, always. head.json: Generation current from
//     now, created_by PointCreator with the lock's own generation, the
//     previous head prepended to history as ended now (even when it names
//     Generation: the rewrite is the fence below), trimmed as a take trims
//     it; predecessor the generation it replaced, or the previous head's
//     own predecessor when that was Generation. lock.json: the same lock
//     with its effective take bound (hafresh.View.TakeBound) exactly TXID,
//     raised or lowered: a marker's min_txid set to TXID and a clean
//     marker's TXID lowered to it when above; a held lock's
//     carlos_min_txid set to TXID. Its format (carlos_release_g or
//     carlos_release), owner, generation and expiry are unchanged. An
//     exact bound makes the next take refuse any plan that ends below the
//     TXID the operator accepted.
//  5. With Write: head.json first, If-Match the ETag step 1 read, then
//     lock.json, If-Match the ETag step 1 read (which step 3 proved still
//     current: its re-read found the same ETag, so step 1's is the one the
//     lock has now); one PUT each, the SDK's retries off. head.json goes first so that a bound is never set while
//     head.json still names a generation the operator did not choose, and
//     its write always changes head.json's ETag, so a switch an expired
//     holder already sent (conditional on the old ETag) can no longer
//     land. A failed head.json write stops there, nothing written. A
//     failed lock.json write after it leaves head.json naming Generation
//     and the lock's bound as it was (a *PointWriteError with
//     HeadWritten): the next take over a higher bound is refused again,
//     and the recovery is to read the state again (list) and point again.
//     Neither write is undone.
//
// Refusals are *PointRefusal; a write that did not land, or whose outcome
// is unknown, is *PointWriteError. The result describes what was written,
// or would be, on every return after step 4.
func PointGeneration(ctx context.Context, req PointRequest) (PointResult, error) {
	res := PointResult{Generation: req.Generation}
	gen := req.Generation
	if gen == replicagen.Root || !replicagen.Valid(gen) {
		return res, &PointRefusal{Reason: PointBadGeneration, Err: fmt.Errorf("%q is not a generation name", gen)}
	}
	if req.Verify == nil {
		return res, errors.New("lease: point: a verify is required")
	}
	key, err := lockKey(req.Bucket, req.Loc)
	if err != nil {
		return res, err
	}
	loc := strings.TrimSuffix(req.Loc, "/")
	s, err := openPointStores(ctx, req.Bucket, req.Region)
	if err != nil {
		return res, err
	}

	// 1. The lock, then head.json.
	var first storeClock
	v, err := readViewClock(ctx, s.client, req.Bucket, key, &first)
	if err != nil {
		return res, err
	}
	res.Lock, res.OldBound = v, v.TakeBound()
	switch {
	case v.Absent:
		return res, &PointRefusal{Reason: PointLockAbsent}
	case len(v.Unknown) > 0:
		return res, &PointRefusal{Reason: PointLockUnknown, Fields: v.Unknown}
	}
	readAt := first.last()
	if readAt.IsZero() {
		return res, &PointRefusal{Reason: PointNoStoreTime, Err: ErrNoStoreTime}
	}
	if v.Lock.Release == nil && !strings.HasPrefix(v.Lock.Owner, hafresh.MarkerOwnerPrefix) && lockHeld(v.Lock.ExpiresAt, readAt) {
		return res, &PointRefusal{Reason: PointLockHeld, Owner: v.Lock.Owner, Until: v.Lock.ExpiresAt}
	}
	oldHead, headETag, headFound, err := ReadHead(ctx, s.st, loc)
	if err != nil {
		return res, err
	}
	if !headFound {
		return res, &PointRefusal{Reason: PointNoHead, Err: fmt.Errorf("%s has no head.json", loc)}
	}
	res.OldHead, res.HeadETag, res.LockETag = oldHead, headETag, v.ETag
	if !retained(oldHead, gen) {
		return res, &PointRefusal{Reason: PointNotRetained, Err: fmt.Errorf("head.json names %s and keeps %d history entries; %s is none of them", oldHead.Generation, len(oldHead.History), gen)}
	}

	// 2. The generation: it exists, a take can start from it, TXID is its
	// newest L0, and it verifies.
	prefix := replicagen.Prefix(loc, gen)
	listed, err := s.vs.ListVersions(ctx, req.Bucket, prefix)
	if err != nil {
		return res, fmt.Errorf("lease: point: list %s: %w", prefix, err)
	}
	if !hasCurrent(listed) {
		return res, &PointRefusal{Reason: PointNoGeneration, Err: fmt.Errorf("%s holds no object", prefix)}
	}
	predecessor := oldHead.Generation
	if gen == oldHead.Generation {
		predecessor = oldHead.Predecessor
	}
	// The head the next take reads, as far as PlanStart looks at it.
	plan, err := PlanStart(ctx, s.vs, req.Bucket, loc, Head{V: HeadVersion, Generation: gen, Predecessor: replicagen.Root}, true, 0)
	if err != nil {
		var sr *StartRefusal
		if errors.As(err, &sr) {
			return res, &PointRefusal{Reason: PointNotPlannable, Err: err}
		}
		return res, err
	}
	res.NewestL0 = plan.T
	switch {
	case plan.Empty || plan.T == 0:
		return res, &PointRefusal{Reason: PointNotPlannable, Err: fmt.Errorf("%s holds no L0 file", gen)}
	case req.TXID > plan.T:
		return res, &PointRefusal{Reason: PointTXIDAbove, NewestL0: plan.T}
	case req.TXID < plan.T:
		return res, &PointRefusal{Reason: PointTXIDMismatch, NewestL0: plan.T}
	}
	oldPrefix := replicagen.Prefix(loc, oldHead.Generation)
	if res.OldReached, err = newestL0(ctx, s.vs, req.Bucket, oldPrefix, oldPrefix+"0000/"); err != nil {
		return res, err
	}
	restored, err := req.Verify(ctx, gen)
	if err != nil {
		return res, &PointRefusal{Reason: PointVerifyFailed, NewestL0: plan.T, Err: err}
	}
	if restored != plan.T {
		return res, &PointRefusal{Reason: PointVerifyFailed, NewestL0: plan.T,
			Err: fmt.Errorf("verify restored %s to transaction %d, its newest L0 is %d", gen, restored, plan.T)}
	}

	// 3. The lock and head.json again: unchanged since step 1, and the
	// store's time now.
	var second storeClock
	again, err := readViewClock(ctx, s.client, req.Bucket, key, &second)
	if err != nil {
		return res, err
	}
	if again.Absent || again.ETag != v.ETag {
		return res, &PointRefusal{Reason: PointLockChanged}
	}
	if _, etag, found, err := ReadHead(ctx, s.st, loc); err != nil {
		return res, err
	} else if !found || etag != headETag {
		return res, &PointRefusal{Reason: PointHeadChanged}
	}
	now := second.last()
	if now.IsZero() {
		return res, &PointRefusal{Reason: PointNoStoreTime, Err: ErrNoStoreTime}
	}
	// A Date has whole seconds; a take's times are a Date plus the local
	// monotonic time since it. Never end the old head before it began:
	// history stays ordered, and every time in it is still the store's.
	if now.Before(oldHead.CreatedBy.At) {
		now = oldHead.CreatedBy.At
	}

	// 4. The documents.
	history := append([]HeadHistory{{Generation: oldHead.Generation, StartTXID: oldHead.StartTXID, CreatedAt: oldHead.CreatedBy.At, EndedAt: now}}, oldHead.History...)
	head := Head{V: HeadVersion, Generation: gen, CreatedBy: HeadCreator{LockGeneration: v.Lock.Generation, Box: PointCreator, At: now},
		StartTXID: recordedStart(oldHead, gen), Predecessor: predecessor,
		History: TrimHistory(history, now, SnapshotRetention+RetireGrace)}
	if res.HeadBody, err = headBody(head); err != nil {
		return res, err
	}
	if res.LockBody, err = json.Marshal(exactBound(v.Lock, req.TXID)); err != nil {
		return res, fmt.Errorf("lease: point: encode lock: %w", err)
	}
	if !req.Write {
		return res, nil
	}

	// 5. The writes: head.json, then lock.json.
	hk, err := headKey(loc)
	if err != nil {
		return res, err
	}
	if err := putIfMatch(ctx, s.client, req.Bucket, hk, res.HeadBody, res.HeadETag); err != nil {
		return res, &PointWriteError{Doc: headName, Conflict: conditionFailed(err) || lockAbsent(err), Err: err}
	}
	res.HeadWritten = true
	if err := putIfMatch(ctx, s.client, req.Bucket, key, res.LockBody, res.LockETag); err != nil {
		return res, &PointWriteError{Doc: "lock.json", Conflict: conditionFailed(err) || lockAbsent(err), HeadWritten: true, Err: err}
	}
	res.LockWritten = true
	return res, nil
}

// retained reports whether h names gen as its generation or keeps it in
// its history.
func retained(h Head, gen string) bool {
	if h.Generation == gen {
		return true
	}
	for _, e := range h.History {
		if e.Generation == gen {
			return true
		}
	}
	return false
}

// hasCurrent reports whether listed holds a current object.
func hasCurrent(listed []ObjectVersion) bool {
	for _, v := range listed {
		if v.IsLatest && !v.DeleteMarker {
			return true
		}
	}
	return false
}

// recordedStart is the start_txid head.json recorded for gen, as its
// current generation or in its history (the newest entry).
func recordedStart(h Head, gen string) uint64 {
	if h.Generation == gen {
		return h.StartTXID
	}
	for _, e := range h.History {
		if e.Generation == gen {
			return e.StartTXID
		}
	}
	return 0
}

// exactBound is l with its effective take bound (hafresh.View.TakeBound)
// exactly txid, raised or lowered as the format carries it: a marker's
// min_txid set to txid and a clean marker's TXID lowered to txid when
// above it (a lock-level carlos_min_txid on a marker lowered too); a held
// lock's carlos_min_txid set to txid. Nothing else changes.
func exactBound(l hafresh.Lock, txid uint64) hafresh.Lock {
	if l.Release == nil {
		l.MinTXID = txid
		return l
	}
	m := *l.Release
	m.MinTXID = txid
	if m.Clean {
		m.TXID = min(m.TXID, txid)
	}
	l.Release = &m
	l.MinTXID = min(l.MinTXID, txid)
	return l
}

// putIfMatch writes body at key, If-Match etag: one PUT, the SDK's own
// retries off, so a lost condition, or a response that never came, is the
// operator's to read again (a retried PUT could otherwise report a 412
// for a write that landed).
func putIfMatch(ctx context.Context, client lss3.S3API, bucket, key string, body []byte, etag string) error {
	_, err := client.PutObject(ctx, &awss3.PutObjectInput{
		Bucket:      aws.String(bucket),
		Key:         aws.String(key),
		Body:        bytes.NewReader(body),
		ContentType: aws.String("application/json"),
		IfMatch:     aws.String(etag),
	}, noRetries)
	if err != nil {
		return fmt.Errorf("lease: write %s: %w", key, err)
	}
	return nil
}
