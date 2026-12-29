package lease

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/benbjohnson/litestream"
	lss3 "github.com/benbjohnson/litestream/s3"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicagen"
)

// The by-hand restore of a storage-generations host whose wake was
// refused (ha_generation_refused; Task 14, `carlos ops ha-generations`).
// ListGenerations and VerifyGeneration only read. PointGeneration is the
// one operator path that accepts data loss, and the only code outside a
// take or a release that writes head.json or lock.json: it copies a
// complete generation g-N, as it is now, into a new generation, points
// head.json at the copy and sets the lock's take bound to where g-N
// ends, so the next take starts from the copy and keeps exactly the
// transactions up to that TXID. An upload a dead holder already sent can
// still land in g-N; nothing reads it from there any more (#2192).
//
// Every request is per operator invocation: nothing here polls.

// PointCreator is the box a head.json written by PointGeneration names in
// created_by: an operator's point, not a take.
const PointCreator = "carlos-ops-point"

// GenerationInfo is one generation under a location: its name and where it
// ends (generationEnd; 0: it holds no upload or snapshot to end at), the
// position a take would start its successor at.
type GenerationInfo struct {
	Name string
	End  uint64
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
// directory once (the root's too, when the root layout holds LTX files), and
// its snapshots' when they can be its end. It writes nothing.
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
		// The root layout holds LTX files.
		n, err := endOf(ctx, s.vs, bucket, loc, replicagen.Root, HeadHistory{})
		if err != nil {
			return HostGenerations{}, err
		}
		out.Generations = append(out.Generations, GenerationInfo{Name: replicagen.Root, End: n})
	}
	for _, g := range gens {
		n, err := endOf(ctx, s.vs, bucket, loc, g, out.Head.record(g))
		if err != nil {
			return HostGenerations{}, err
		}
		out.Generations = append(out.Generations, GenerationInfo{Name: g, End: n})
	}
	return out, nil
}

// endOf lists generation gen of loc and returns its end (generationEnd), 0
// when it has none: its L0 directory, and its snapshots' when rec, head.json's
// record of it, says they can count.
func endOf(ctx context.Context, vs VersionedStore, bucket, loc, gen string, rec HeadHistory) (uint64, error) {
	levels := []int{0}
	if rec.Writer >= WriterOneMoment {
		levels = append(levels, litestream.SnapshotLevel)
	}
	prefix := replicagen.Prefix(loc, gen)
	files := map[ltxPos]struct{}{}
	for _, level := range levels {
		dir := fmt.Sprintf("%s%04x/", prefix, level)
		listed, err := vs.ListVersions(ctx, bucket, dir)
		if err != nil {
			return 0, fmt.Errorf("lease: list %s: %w", dir, err)
		}
		for _, v := range listed {
			if !v.IsLatest || v.DeleteMarker {
				continue
			}
			if pos, ok := parseLTXKey(prefix, v.Key); ok {
				files[pos] = struct{}{}
			}
		}
	}
	end, _ := generationEnd(files, rec)
	return end, nil
}

// ErrGenerationNoL0 is verify's answer for a generation with no end
// (generationEnd): damage to the folder itself, as a failed check or an
// unreachable transaction is (GenerationDamaged).
var ErrGenerationNoL0 = errors.New("it holds no upload or snapshot a start could use")

// GenerationDamaged reports whether VerifyGeneration's err says the
// folder itself cannot be restored (no end, no plan reaching
// it, or a restored copy that fails its check), as opposed to a storage,
// local or cancelled failure that says nothing about the folder (#1764).
func GenerationDamaged(err error) bool {
	return errors.Is(err, ErrGenerationNoL0) || errors.Is(err, litestream.ErrTxNotAvailable) || errors.Is(err, ErrCheckFailed)
}

// VerifyGeneration restores generation gen of s3://bucket/loc through its
// read-only client (BindReplica), pinned where it ends (generationEnd, the
// position a take would start from; head.json says who wrote it), into a
// throwaway file under dir, runs the integrity check (VerifyClientAt:
// CheckDB) and removes the file. It returns the TXID it restored to. A
// generation with no end is an error: there is nothing a take could start
// from.
func VerifyGeneration(ctx context.Context, bucket, loc, region, gen, dir string) (uint64, error) {
	if gen == replicagen.Root || !replicagen.Valid(gen) {
		return 0, fmt.Errorf("lease: verify: %q is not a generation name", gen)
	}
	s, err := openPointStores(ctx, bucket, region)
	if err != nil {
		return 0, err
	}
	head, _, _, err := ReadHead(ctx, s.st, loc) // absent: no writer is known
	if err != nil {
		return 0, err
	}
	end, err := endOf(ctx, s.vs, bucket, loc, gen, head.record(gen))
	if err != nil {
		return 0, fmt.Errorf("lease: verify %s: %w", gen, err)
	}
	if end == 0 {
		return 0, fmt.Errorf("lease: verify %s: %w", gen, ErrGenerationNoL0)
	}
	r, err := BindReplica(ctx, bucket, loc, s.region, gen)
	if err != nil {
		return 0, err
	}
	if _, err := VerifyClientAt(ctx, r.Client, replicagen.ClientPath(loc, gen), dir, end); err != nil {
		return 0, err
	}
	return end, nil
}

// PointRequest is one point: restart s3://Bucket/Loc from Generation,
// accepting the loss of every transaction after TXID, which must be
// exactly where Generation ends. Without Write it reads, checks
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
// A point always makes the same three writes and one copy, in this order
// (PointGeneration): FenceBody, the lock.json that reserves NewGeneration,
// conditional on LockETag; the copy of Generation into NewGeneration;
// HeadBody, the exact head.json, conditional on HeadETag; LockBody, the
// exact final lock.json, conditional on the ETag the first write got.
// FenceWritten, Copied, HeadWritten and LockWritten say which landed.
type PointResult struct {
	Generation string
	// NewGeneration is the copy head.json names after the point.
	NewGeneration string
	// CopyFiles and CopyBytes are what the copy holds.
	CopyFiles int
	CopyBytes int64
	End       uint64 // where Generation ends (generationEnd)
	// OldHead is head.json as the point read it; Generation is its
	// generation or one of its history entries.
	OldHead Head
	// OldReached is where the generation OldHead named ends.
	OldReached uint64
	// OldBound is the lock's take bound before the point
	// (hafresh.View.TakeBound); after it, the bound is exactly the
	// accepted TXID.
	OldBound     uint64
	Lock         hafresh.View
	FenceBody    []byte
	HeadBody     []byte
	HeadETag     string
	LockBody     []byte
	LockETag     string
	FenceWritten bool
	Copied       bool
	HeadWritten  bool
	LockWritten  bool
}

// Point refusal reasons. Each refuses before any write.
const (
	PointLockAbsent    = "lock_absent"         // no lock.json: there is no lease to take
	PointLockUnknown   = "lock_unknown_fields" // lock.json has carlos_ fields a later release wrote
	PointLockHeld      = "lock_held"           // a box holds the lock and it has not expired
	PointNotReleased   = "not_released"        // the lock expired without a release: its holder may still owe one
	PointNoStoreTime   = "no_store_time"       // the store sent no Date: head.json's times would have none
	PointNoHead        = "no_head"             // there is no head.json: no generation is retained (head_missing)
	PointNotRetained   = "not_retained"        // Generation is neither head.json's generation nor a history entry
	PointNoGeneration  = "no_generation"       // Generation holds no current object
	PointNotPlannable  = "not_plannable"       // a take could not start from Generation (Err: its *StartRefusal)
	PointTXIDAbove     = "txid_above_l0"       // TXID is above Generation's end
	PointTXIDMismatch  = "txid_not_l0"         // TXID is below Generation's end
	PointVerifyFailed  = "verify_failed"       // the restore or the integrity check failed
	PointLockChanged   = "lock_changed"        // lock.json changed while the point verified
	PointHeadChanged   = "head_changed"        // head.json changed while the point verified
	PointGenChanged    = "generation_changed"  // Generation's files changed while the point verified
	PointBadGeneration = "bad_generation"      // Generation is not a g-<N> name
)

// PointRefusal is a point refused before any write: Reason, with what the
// operator needs to see (the holder and its expiry, the generation's end, the
// unknown fields) and the cause in Err.
type PointRefusal struct {
	Reason string
	Owner  string
	Until  time.Time
	End    uint64
	Fields []string
	Err    error
}

func (r *PointRefusal) Error() string {
	s := "lease: point refused: " + r.Reason
	if r.Err != nil {
		s += ": " + r.Err.Error()
	}
	return s
}

func (r *PointRefusal) Unwrap() error { return r.Err }

// pointCopyMargin is how long a point waits after its copy before it reads
// the time it publishes the copy at. S3 dates an object in whole seconds, and
// a read at a time before now leaves out what is not older than it: the copy
// must be a whole second older than the generation it makes current.
const pointCopyMargin = time.Second

// PointWriteError is a write of a point that did not land, or whose
// outcome is unknown. Doc is "head.json", "lock.json" or, for the copy,
// PointCopy; Conflict says the write's condition failed (412: the document
// changed since the point read it, so it was not written); otherwise the
// outcome is unknown. HeadWritten says head.json was rewritten before it: a
// lock.json failure then leaves head.json naming the new generation with
// the lock's bound as it was. Before that, nothing a wake or a reader
// starts from has changed.
type PointWriteError struct {
	Doc         string
	Conflict    bool
	HeadWritten bool
	Err         error
}

// PointCopy is PointWriteError.Doc for the copy.
const PointCopy = "copy"

func (e *PointWriteError) Error() string {
	what := "outcome unknown"
	switch {
	case e.Conflict:
		what = "it changed since it was read"
	case e.Doc == PointCopy:
		what = "not completed"
	}
	s := fmt.Sprintf("lease: point: write %s: %s", e.Doc, what)
	if e.HeadWritten {
		s += " (head.json was written)"
	}
	return s + ": " + e.Err.Error()
}

func (e *PointWriteError) Unwrap() error { return e.Err }

// PointGeneration restarts s3://Bucket/Loc from Generation. It is the one
// function that writes head.json and lock.json for an operator, and it
// writes only with Write:
//
//  1. Read lock.json (with the store's Date) and refuse an absent lock,
//     one with carlos_ fields this binary does not know, and one that is
//     not a release marker, expired or not: its holder may still owe the
//     marker that frees the host, which can no longer land once this has
//     written the lock. A refused wake releases, so a host that needs a
//     point has a marker, or gets one at its next wake. Read head.json, and refuse a Generation that is not
//     its generation or one of its history entries (not_retained; with no
//     head.json at all, no_head): retirement never deletes those, while
//     an abandoned prefix may still have an earlier holder's deletes in
//     flight (Task 14 R1, cut for this slice).
//  2. Refuse a Generation that holds no current object, one a take could
//     not start from (PlanStart's own refusals), and a TXID that is not
//     exactly its end. Verify it (Verify), which must restore to
//     that same TXID.
//  3. Plan Generation again: the same files at the same versions, so what
//     Verify read is what the copy copies (generation_changed). Then read
//     lock.json and head.json again: either changed since step 1 refuses
//     (lock_changed, head_changed). The lock read's Date is the time
//     head.json records (the store's, never this box's).
//  4. Build the three documents, always. Lock generation L+1 is reserved
//     for the point, so NewGeneration, its name, is no other writer's:
//     a take names its generation by the lock generation it wrote.
//     The first lock.json (fenceLock): the same lock at L+1 with the same
//     take bound; a marker is no longer clean, because what a box kept
//     locally is not what the host restarts from. head.json: NewGeneration
//     current from now, created_by PointCreator, start_txid TXID,
//     predecessor Generation, the previous head prepended to history as
//     ended now, trimmed as a take trims it. The last lock.json: the first
//     with its bound exactly TXID, raised or lowered (exactBound), which
//     makes the next take refuse any plan that ends below the TXID the
//     operator accepted. The format (carlos_release_g or carlos_release)
//     and owner are unchanged throughout.
//  5. With Write, each a single PUT with the SDK's retries off, except the
//     copy: the first lock.json, If-Match the ETag step 1 read; the copy
//     (CopyStart: exact versions, create-only), into a prefix that holds
//     nothing; head.json, If-Match the ETag step 1 read, built again with
//     the store's time once the copy is done, so that a read at a time
//     before that still finds the generation that was current; the last
//     lock.json, If-Match the first one's ETag.
//     A failure stops there, and nothing is undone. Until head.json is
//     written the host stands where it stood: the wake it was refused is
//     refused again, and a later point takes a later generation, so it
//     never meets what this one copied. The bound changes last, so that it
//     is never lowered while head.json names a generation the operator did
//     not choose; a failed last write leaves the bound as it was, and the
//     recovery is to read the state again (list) and, unless a box has
//     taken the host since, point at the copy.
//     head.json's new ETag also stops a switch an expired holder already
//     sent.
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
	if v.Lock.Release == nil {
		reason := PointNotReleased
		if !strings.HasPrefix(v.Lock.Owner, hafresh.MarkerOwnerPrefix) && lockHeld(v.Lock.ExpiresAt, readAt) {
			reason = PointLockHeld
		}
		return res, &PointRefusal{Reason: reason, Owner: v.Lock.Owner, Until: v.Lock.ExpiresAt}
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
	// end, and it verifies.
	prefix := replicagen.Prefix(loc, gen)
	listed, err := s.vs.ListVersions(ctx, req.Bucket, prefix)
	if err != nil {
		return res, fmt.Errorf("lease: point: list %s: %w", prefix, err)
	}
	if !hasCurrent(listed) {
		return res, &PointRefusal{Reason: PointNoGeneration, Err: fmt.Errorf("%s holds no object", prefix)}
	}
	// The head a take from gen would read, as far as PlanStart looks at it.
	rec := oldHead.record(gen)
	from := Head{V: HeadVersion, Generation: gen, StartTXID: rec.StartTXID, StartSnapshot: rec.StartSnapshot, Predecessor: replicagen.Root, CreatedBy: HeadCreator{Writer: rec.Writer}}
	plan, err := PlanStart(ctx, s.vs, req.Bucket, loc, from, true, 0)
	if err != nil {
		var sr *StartRefusal
		if errors.As(err, &sr) {
			return res, &PointRefusal{Reason: PointNotPlannable, Err: err}
		}
		return res, err
	}
	res.End = plan.T
	switch {
	case plan.Empty || plan.T == 0:
		return res, &PointRefusal{Reason: PointNotPlannable, Err: fmt.Errorf("%s: %w", gen, ErrGenerationNoL0)}
	case req.TXID > plan.T:
		return res, &PointRefusal{Reason: PointTXIDAbove, End: plan.T}
	case req.TXID < plan.T:
		return res, &PointRefusal{Reason: PointTXIDMismatch, End: plan.T}
	}
	if res.OldReached, err = endOf(ctx, s.vs, req.Bucket, loc, oldHead.Generation, oldHead.record(oldHead.Generation)); err != nil {
		return res, err
	}
	restored, err := req.Verify(ctx, gen)
	if err != nil {
		return res, &PointRefusal{Reason: PointVerifyFailed, End: plan.T, Err: err}
	}
	if restored != plan.T {
		return res, &PointRefusal{Reason: PointVerifyFailed, End: plan.T,
			Err: fmt.Errorf("verify restored %s to transaction %d, it ends at %d", gen, restored, plan.T)}
	}

	// 3. The generation's plan, the lock and head.json again: unchanged,
	// and the store's time now.
	if same, err := PlanStart(ctx, s.vs, req.Bucket, loc, from, true, 0); err != nil {
		var sr *StartRefusal
		if errors.As(err, &sr) {
			return res, &PointRefusal{Reason: PointGenChanged, Err: err}
		}
		return res, err
	} else if same.T != plan.T || !slices.Equal(same.Files, plan.Files) {
		return res, &PointRefusal{Reason: PointGenChanged, End: same.T}
	}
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

	// 4. The documents.
	fence := fenceLock(v)
	res.NewGeneration = replicagen.Name(fence.Generation)
	res.CopyFiles = len(plan.Files)
	for _, f := range plan.Files {
		res.CopyBytes += f.Size
	}
	// headAt is head.json published at at, the store's time.
	headAt := func(at time.Time) ([]byte, error) {
		// A Date has whole seconds; a take's times are a Date plus the
		// local monotonic time since it. Never end the old head before it
		// began: history stays ordered, and every time in it is still the
		// store's.
		if at.Before(oldHead.CreatedBy.At) {
			at = oldHead.CreatedBy.At
		}
		history := append([]HeadHistory{oldHead.ended(at)}, oldHead.History...)
		return headBody(Head{V: HeadVersion, Generation: res.NewGeneration, CreatedBy: HeadCreator{LockGeneration: fence.Generation, Box: PointCreator, At: at, Writer: WriterOneMoment},
			StartTXID: req.TXID, StartSnapshot: plan.fromSnapshot(), Predecessor: gen,
			History: TrimHistory(history, at, SnapshotRetention+RetireGrace)})
	}
	if res.HeadBody, err = headAt(now); err != nil {
		return res, err
	}
	if res.FenceBody, err = json.Marshal(fence); err != nil {
		return res, fmt.Errorf("lease: point: encode lock: %w", err)
	}
	if res.LockBody, err = json.Marshal(exactBound(fence, req.TXID)); err != nil {
		return res, fmt.Errorf("lease: point: encode lock: %w", err)
	}
	if !req.Write {
		return res, nil
	}

	// 5. The writes: the lock's generation, the copy, head.json, the bound.
	hk, err := headKey(loc)
	if err != nil {
		return res, err
	}
	fenced, err := putIfMatch(ctx, s.client, req.Bucket, key, res.FenceBody, res.LockETag)
	if err != nil {
		return res, &PointWriteError{Doc: "lock.json", Conflict: conditionFailed(err) || lockAbsent(err), Err: err}
	}
	res.FenceWritten = true
	// The next take starts from every file it finds there, not only from
	// what this copies.
	to := replicagen.Prefix(loc, res.NewGeneration)
	if there, err := s.vs.ListVersions(ctx, req.Bucket, to); err != nil {
		return res, &PointWriteError{Doc: PointCopy, Err: fmt.Errorf("lease: point: list %s: %w", to, err)}
	} else if hasCurrent(there) {
		return res, &PointWriteError{Doc: PointCopy, Err: fmt.Errorf("lease: point: %s already holds files", res.NewGeneration)}
	}
	if err := CopyStart(ctx, s.vs, req.Bucket, loc, plan, res.NewGeneration); err != nil {
		return res, &PointWriteError{Doc: PointCopy, Err: err}
	}
	res.Copied = true
	select {
	case <-time.After(pointCopyMargin):
	case <-ctx.Done():
		return res, &PointWriteError{Doc: PointCopy, Err: ctx.Err()}
	}
	var published storeClock
	if held, err := readViewClock(ctx, s.client, req.Bucket, key, &published); err != nil {
		return res, &PointWriteError{Doc: PointCopy, Err: err}
	} else if held.Absent || held.ETag != fenced {
		return res, &PointWriteError{Doc: "lock.json", Conflict: true, Err: errors.New("lease: point: another writer took the lock during the copy")}
	}
	if now = published.last(); now.IsZero() {
		return res, &PointWriteError{Doc: PointCopy, Err: ErrNoStoreTime}
	}
	if res.HeadBody, err = headAt(now); err != nil {
		return res, err
	}
	if _, err := putIfMatch(ctx, s.client, req.Bucket, hk, res.HeadBody, res.HeadETag); err != nil {
		return res, &PointWriteError{Doc: headName, Conflict: conditionFailed(err) || lockAbsent(err), Err: err}
	}
	res.HeadWritten = true
	if _, err := putIfMatch(ctx, s.client, req.Bucket, key, res.LockBody, fenced); err != nil {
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

// fenceLock is v's lock, a release marker, one generation on, which reserves
// that generation's name for a point and leaves what a wake decides by as it
// was, except that the marker is unclean: settled if it was clean or settled,
// so any box may still take it at once, and with the bound its clean TXID
// gave in min_txid.
func fenceLock(v hafresh.View) hafresh.Lock {
	l, m := v.Lock, *v.Lock.Release
	l.Generation++
	m.Settled = m.Settled || m.Clean
	m.Clean, m.TXID, m.MinTXID = false, 0, v.TakeBound()
	l.Release = &m
	return l
}

// exactBound is l, fenceLock's, with its effective take bound
// (hafresh.View.TakeBound) exactly txid, raised or lowered: the marker's
// min_txid, and a lock-level carlos_min_txid lowered to it.
func exactBound(l hafresh.Lock, txid uint64) hafresh.Lock {
	m := *l.Release
	m.MinTXID = txid
	l.Release = &m
	l.MinTXID = min(l.MinTXID, txid)
	return l
}

// putIfMatch writes body at key, If-Match etag: one PUT, the SDK's own
// retries off, so a lost condition, or a response that never came, is the
// operator's to read again (a retried PUT could otherwise report a 412
// for a write that landed). It returns the ETag the write got.
func putIfMatch(ctx context.Context, client lss3.S3API, bucket, key string, body []byte, etag string) (string, error) {
	out, err := client.PutObject(ctx, &awss3.PutObjectInput{
		Bucket:      aws.String(bucket),
		Key:         aws.String(key),
		Body:        bytes.NewReader(body),
		ContentType: aws.String("application/json"),
		IfMatch:     aws.String(etag),
	}, noRetries)
	if err != nil {
		return "", fmt.Errorf("lease: write %s: %w", key, err)
	}
	return aws.ToString(out.ETag), nil
}
