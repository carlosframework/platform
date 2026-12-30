package lease

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/benbjohnson/litestream"
	lss3 "github.com/benbjohnson/litestream/s3"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicagen"
)

// The take on a held HA lease (spec 2026-11-12 region HA storage
// generations, §4 steps 0-5) and its confined writer (§5.1). After the
// acquire wrote lock generation N, the holder reads head.json, copies its
// predecessor G into g-N (PlanStart, CopyStart), restores locally from
// g-N (RestoreTake), switches head.json to g-N with If-Match (Switch),
// and from then on replicates only into g-N (Held.Replicate). A request
// an earlier holder sent late lands in that holder's own generation,
// which the successor has copied from and nobody reads as current.

// ErrHeadMoved is a switch whose conditional write found head.json changed
// since the take read it (§4 step 5, 412): only a holder of an older lock
// generation can have written it, its own switch in flight when this take
// won the lock. The take abandons and deletes nothing: its g-N objects are
// unreferenced and retirement (§8) removes them. The wake releases
// (settled: it never replicated) and retries once from the acquire.
var ErrHeadMoved = errors.New("lease: head moved during the take")

// errNotGenerations is a take on a handle whose lock is not a
// storage-generations lock (no carlos_generation): an HA acquire with
// GenerationsOn, or over a generations lock, writes one.
var errNotGenerations = errors.New("lease: a generation take needs a held storage-generations HA lock")

// errTakeStarted is a second take on one handle, or a take on a handle
// that already built a store or bound a claim generation: the take comes
// first, once.
var errTakeStarted = errors.New("lease: a generation take must be the handle's first and only take")

// ErrGenerationNotSwitched refuses a replica store (Replicate,
// Checkpoint) on a handle whose lock is a storage-generations lock (it
// wrote carlos_generation) unless its take has switched head.json to its
// generation: such a handle never writes the root, nor a generation
// head.json does not name. It refuses before anything is built, so the
// handle's releases stay settled.
var ErrGenerationNotSwitched = errors.New("lease: a generations lock replicates only after its take has switched head.json to its generation")

// TakeOptions are a take's inputs.
type TakeOptions struct {
	// First is a first wake (§4 step 0): the acquire took an absent lock
	// over a proven-empty prefix. The take creates head.json for an empty
	// g-N, create-only, and copies nothing.
	First bool
	// CleanTXID is the TXID the predecessor's clean release marker records
	// (0: none). PlanStart refuses a G that ends below it.
	CleanTXID uint64
	// Self is the box head.json's created_by names; zero is CurrentSelf.
	Self hafresh.Self
	// Lifetime is the incarnation created_by names.
	Lifetime string
	// CleanTXID is raised to the bound of the marker the acquire took over
	// (hafresh.Marker.TakeBound) whatever the caller passes: a released
	// generations lock whose take never switched carries its bound in
	// MinTXID, and no take may drop it.
	//
	// HeadRead says Head, HeadETag and HeadFound are head.json as the
	// caller already read it (ReadHead), so the take does not read it
	// again. Otherwise the take reads it (one GET).
	HeadRead  bool
	Head      Head
	HeadETag  string
	HeadFound bool
}

// takeState is a take's progress. Only takeSwitched lets the handle build
// a replica store.
type takeState int

const (
	takeStarting  takeState = iota // the take's steps 1-4 are running
	takeCopied                     // g-N holds the start; Switch may run
	takeSwitching                  // Switch's PUT is in flight
	takeSwitched                   // head.json names g-N: replication writes only there
	takeMoved                      // Switch got 412 (ErrHeadMoved)
	takeFailed                     // a step failed; the handle never replicates
)

// Take is one take of a new generation on a held lease. Generation is
// g-N; Predecessor the generation head.json will record as copied from
// ("" for an empty start); StartTXID the TXID the copy ends at; Empty
// a start with nothing copied (a first wake, or an empty predecessor).
type Take struct {
	Generation  string
	Predecessor string
	StartTXID   uint64
	Empty       bool
	// Bound is the lowest TXID the take accepted as its start (PlanStart's
	// lower bound): until it switches, the handle's releases carry it
	// forward as the marker's MinTXID.
	Bound uint64
	// LeftOut is StartPlan.LeftOut: 0 when the start has everything the
	// predecessor held.
	LeftOut uint64

	startSnapshot bool // Head.StartSnapshot

	h       *Held
	st      release.Store
	loc     string
	reader  litestream.ReplicaClient
	created HeadCreator // At is set at the switch
	// prev is head.json as step 1 read it, with its ETag; prevFound false
	// is the root layout (the switch is create-only).
	prev      Head
	prevFound bool
	etag      string
	headRead  bool // prev and prevFound are set (start)

	mu    sync.Mutex
	state takeState
	// wrote is the head.json the take's switch wrote, and left the history
	// entries that switch dropped (past the restore window): retirement's
	// inputs (Held.Retire). Set once the take is switched.
	wrote Head
	left  []HeadHistory
	// at is the store's time of the switch's head.json PUT (its Date
	// header): retirement's now. Zero when the store gave none.
	at time.Time
}

// StartGeneration runs a take's steps 0-4 on h: on a first wake it creates
// head.json for an empty g-N (create-only) and the take is already
// switched; otherwise it reads head.json (unless opt carries it), plans
// the start at G's end (generationEnd) and copies it into g-N. st is the bucket as
// a release.Store (head.json, NewFilesStore); vs the same bucket by
// exact version (NewVersionedS3). h must be an HA handle on a generations
// lock, healthy, that has not built a store; it takes once. Whatever
// the outcome, from here on h replicates only after a successful Switch.
//
// A *StartRefusal (genstart.go) refuses the wake; ErrHeadMoved on a first
// wake is a head.json that appeared under a proven-empty prefix.
func (h *Held) StartGeneration(ctx context.Context, st release.Store, vs VersionedStore, opt TakeOptions) (*Take, error) {
	if h == nil || h.leaser == nil || st == nil || (vs == nil && !opt.First) {
		return nil, errors.New("lease: start generation: a held lease, head.json's store and the versioned store are required")
	}
	if !h.ha || h.rn.genName == "" {
		return nil, errNotGenerations
	}
	gen := replicagen.Name(h.lockGen)
	if gen != h.rn.genName {
		return nil, fmt.Errorf("lease: start generation: lock generation %d names %s, the lock carries %s", h.lockGen, gen, h.rn.genName)
	}
	loc := strings.TrimSuffix(h.leaser.Path, "/")
	bucket := h.leaser.Bucket
	self := opt.Self
	if self == (hafresh.Self{}) {
		self = CurrentSelf()
	}
	reader, err := readReplicaClient(bucket, loc, h.region, gen)
	if err != nil {
		return nil, err
	}
	if b := h.viewBound(); b > opt.CleanTXID {
		opt.CleanTXID = b
	}
	t := &Take{Generation: gen, Bound: opt.CleanTXID, h: h, st: st, loc: loc, reader: reader,
		created: HeadCreator{LockGeneration: h.lockGen, Box: self.Ref, IID: self.IID, Lifetime: opt.Lifetime, Writer: WriterOneMoment}}

	h.mu.Lock()
	switch {
	case h.spent:
		err = ErrSpent
	case h.busy:
		err = ErrBusy
	case h.take != nil || h.generationPrefix != "" || h.stored:
		err = errTakeStarted
	case h.poison != nil:
		err = h.poison
	default:
		err = h.rn.Err()
	}
	if err == nil {
		h.take = t // from here the handle writes only after Switch
	}
	h.mu.Unlock()
	if err != nil {
		return nil, err
	}

	if opt.First {
		err = t.startFirst(ctx)
	} else {
		err = t.start(ctx, vs, bucket, opt)
	}
	if err != nil {
		return nil, err
	}
	return t, nil
}

// startFirst is §4 step 0: head.json for an empty g-N, create-only. The
// take is switched once it lands; there is nothing to copy or restore.
func (t *Take) startFirst(ctx context.Context) error {
	if err := t.h.Err(); err != nil {
		t.setState(takeFailed)
		return err
	}
	t.Empty = true
	now, err := t.h.rn.clock.now() // the store's time, never the box's
	if err != nil {
		t.setState(takeFailed)
		return fmt.Errorf("lease: first wake %s: %w", t.Generation, err)
	}
	t.created.At = now
	head := Head{V: HeadVersion, Generation: t.Generation, CreatedBy: t.created, History: []HeadHistory{}}
	_, at, err := PutHeadAt(ctx, t.st, t.loc, head, "")
	if err != nil {
		t.setState(takeFailed)
		if errors.Is(err, release.ErrCASConflict) {
			return fmt.Errorf("%w: a first wake found %s/head.json: %w", ErrHeadMoved, t.loc, err)
		}
		return err
	}
	t.h.rn.clock.observe(at)
	t.setSwitched(head, nil, at)
	return nil
}

// start is §4 steps 1-4: read head.json (or take the caller's), plan at
// G's end (generationEnd) and copy the plan into g-N.
func (t *Take) start(ctx context.Context, vs VersionedStore, bucket string, opt TakeOptions) (err error) {
	defer func() {
		if err != nil {
			t.setState(takeFailed)
		}
	}()
	head, etag, found := opt.Head, opt.HeadETag, opt.HeadFound
	if !opt.HeadRead {
		if head, etag, found, err = ReadHead(ctx, t.st, t.loc); err != nil {
			return err
		}
	} else if found {
		if err := head.validate(); err != nil {
			return fmt.Errorf("lease: start generation: the head.json passed in: %w", err)
		}
	}
	if found && etag == "" {
		return errors.New("lease: start generation: head.json found without its ETag")
	}
	plan, err := PlanStart(ctx, vs, bucket, t.loc, head, found, opt.CleanTXID)
	if err != nil {
		return err
	}
	if err := CopyStart(ctx, vs, bucket, t.loc, plan, t.Generation); err != nil {
		return err
	}
	t.mu.Lock()
	t.prev, t.prevFound, t.etag, t.headRead = head, found, "", true
	if found {
		t.etag = etag
	}
	t.mu.Unlock()
	t.StartTXID, t.LeftOut, t.Empty, t.startSnapshot = plan.T, plan.LeftOut, plan.Empty, plan.fromSnapshot()
	if !plan.Empty {
		// An empty start copied nothing: it records no predecessor, so the
		// next take over it starts afresh too (§4 step 0).
		t.Predecessor = plan.From
	}
	t.setState(takeCopied)
	return nil
}

func (t *Take) setState(s takeState) {
	t.mu.Lock()
	t.state = s
	t.mu.Unlock()
}

// setSwitched records a landed switch: the head it wrote and the history
// entries it dropped.
func (t *Take) setSwitched(head Head, left []HeadHistory, at time.Time) {
	t.mu.Lock()
	t.state, t.wrote, t.left, t.at = takeSwitched, head, left, at
	t.mu.Unlock()
}

// switchedHead is the head.json the take's switch wrote, the history
// entries it dropped and the store's time of that write; ok false until
// the switch has landed.
func (t *Take) switchedHead() (head Head, left []HeadHistory, at time.Time, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.state != takeSwitched {
		return Head{}, nil, time.Time{}, false
	}
	return t.wrote, append([]HeadHistory(nil), t.left...), t.at, true
}

// SwitchedAt is the store's time of the take's switch (the Date header of
// its head.json PUT): the zero time before the switch, or when the store
// gave none.
func (t *Take) SwitchedAt() time.Time {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.at
}

// switched reports whether head.json names this take's generation.
func (t *Take) switched() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.state == takeSwitched
}

// HeadGeneration is the generation the take copied from as head.json
// named it when the take read it: head.json's generation, or
// replicagen.Root when there was no head.json; "" when the take read no
// head.json (a first wake, or a take that failed before its plan).
func (t *Take) HeadGeneration() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	switch {
	case !t.headRead:
		return ""
	case t.prevFound:
		return t.prev.Generation
	}
	return replicagen.Root
}

// Reader is the take's read-only replica client, bound to g-N: the local
// restore reads it (RestoreTake).
func (t *Take) Reader() litestream.ReplicaClient { return t.reader }

// Switch is §4 step 5. The caller must not Release (or ReleaseMarker)
// the handle while its Switch runs: Switch checks the lease before its
// PUT, not after, and is not serialized with the handle's releases. The
// wake orders them (the activator).
//
// Switch: with the lease healthy, write head.json for g-N
// (predecessor G, history G's entry prepended with ended_at now, trimmed
// to the restore window plus RetireGrace), If-Match the ETag step 1 read (create-only when
// there was none). A conflict is ErrHeadMoved and deletes nothing. After
// a nil return the handle's Replicate writes only to g-N. A first wake's
// take is switched already; a second Switch after success is nil.
func (t *Take) Switch(ctx context.Context) error {
	t.mu.Lock()
	state := t.state
	if state == takeCopied {
		t.state = takeSwitching
	}
	t.mu.Unlock()
	switch state {
	case takeSwitched:
		return nil
	case takeMoved:
		return fmt.Errorf("%w: %s", ErrHeadMoved, t.loc)
	case takeCopied:
	default:
		return fmt.Errorf("lease: switch %s: the take did not complete its start", t.Generation)
	}
	if err := t.h.Err(); err != nil {
		t.setState(takeFailed)
		return fmt.Errorf("lease: switch %s: %w", t.Generation, err)
	}
	// Every time head.json records, and the trim, is the store's (the
	// holder's store clock), never the box's: retirement compares them.
	now, err := t.h.rn.clock.now()
	if err != nil {
		t.setState(takeFailed)
		return fmt.Errorf("lease: switch %s: %w", t.Generation, err)
	}
	created := t.created
	created.At = now
	var history []HeadHistory
	if t.prevFound {
		history = append(history, t.prev.ended(now))
		history = append(history, t.prev.History...)
	} else {
		// The migration: the root layout was current until now.
		history = append(history, HeadHistory{Generation: replicagen.Root, EndedAt: now})
	}
	history[0].LeftOut = t.LeftOut
	head := Head{V: HeadVersion, Generation: t.Generation, CreatedBy: created, StartTXID: t.StartTXID, StartSnapshot: t.startSnapshot,
		Predecessor: t.Predecessor, History: TrimHistory(history, now, SnapshotRetention+RetireGrace)}
	_, at, err := PutHeadAt(ctx, t.st, t.loc, head, t.etag)
	switch {
	case err == nil:
		// Exactly what the trim dropped is retirement's to delete (§8),
		// and the PUT's own Date is retirement's now.
		t.h.rn.clock.observe(at)
		t.setSwitched(head, leftHistory(history, now, SnapshotRetention+RetireGrace), at)
		// g-N starts at or above the bound: the next renewal drops it.
		t.h.rn.clearMinTXID()
		return nil
	case errors.Is(err, release.ErrCASConflict):
		t.setState(takeMoved)
		return fmt.Errorf("%w: %s: %w", ErrHeadMoved, t.loc, err)
	default:
		// The PUT's outcome is unknown: never retried on this handle.
		t.setState(takeFailed)
		return err
	}
}

// RestoreTake restores t's generation into dbPath through its read-only
// client, as Restore does for a resolved replica: restored false and a
// nil error when g-N holds nothing (an empty start boots fresh).
func RestoreTake(ctx context.Context, dbPath string, t *Take) (bool, error) {
	if t == nil || t.reader == nil {
		return false, errors.New("lease: restore take: no take")
	}
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		return false, fmt.Errorf("create %s: %w", filepath.Dir(dbPath), err)
	}
	return restoreUnjudged(ctx, t.reader, dbPath, 0)
}

// viewBound is the take bound of the lock h's acquire took over
// (hafresh.View.TakeBound): a marker's, or the carlos_min_txid of a held
// lock whose holder died before its switch; 0 over an absent lock.
func (h *Held) viewBound() uint64 {
	return h.view.TakeBound()
}

// preSwitchBound is the MinTXID a release of h writes: for a generations
// lock whose take has not switched head.json (none started, refused,
// failed, or lost its race), the bound that take enforced or would have
// (the acquired marker's, raised by the take's own); 0 for any other
// handle, whose releases are as before.
func (h *Held) preSwitchBound() uint64 {
	if h.rn == nil || h.rn.genName == "" {
		return 0
	}
	h.mu.Lock()
	t := h.take
	h.mu.Unlock()
	if t != nil && t.switched() {
		return 0
	}
	b := h.viewBound()
	if t != nil && t.Bound > b {
		b = t.Bound
	}
	return b
}

// takeWriter is the replica client a handle replicates through
// (newStore): nil for a handle whose lock is not a generations lock (no
// take: the client newStore has always built); ErrGenerationNotSwitched
// for a generations lock without a take, or whose take has not switched;
// and otherwise the generation writer for g-N.
func (h *Held) takeWriter() (litestream.ReplicaClient, error) {
	h.mu.Lock()
	t, seam := h.take, h.replicaClient
	h.mu.Unlock()
	if t == nil {
		if h.rn != nil && h.rn.genName != "" {
			return nil, ErrGenerationNotSwitched
		}
		return nil, nil
	}
	if !t.switched() {
		return nil, ErrGenerationNotSwitched
	}
	if seam != nil {
		// The local-replica test seam (SetReplicaClientForTest): a
		// directory, not an S3 path, so there is no Path to check. Only
		// tests set it; production always builds the S3 client below.
		return &generationClient{client: seam, check: func(context.Context) error { return h.rn.Err() }, writer: true}, nil
	}
	c, err := newReplicaClient(h.leaser.Bucket, replicagen.ClientPath(t.loc, t.Generation), h.region)
	if err != nil {
		return nil, err
	}
	return newGenerationWriter(c, h.leaser.Bucket, t.loc, t.Generation, h.rn.Err)
}

// newGenerationWriter is §5.1's writer for generation gen of loc: inner
// must be Litestream's S3 client for that bucket at exactly
// replicagen.ClientPath(loc, gen), so every key it builds is under the
// generation's prefix; anything else is refused. Every request first
// checks healthy (the renewer the Replicator carries, Replicate having
// spent the Held), and retention's deletes are allowed: they stay inside
// the generation.
func newGenerationWriter(inner litestream.ReplicaClient, bucket, loc, gen string, healthy func() error) (*generationClient, error) {
	if gen == replicagen.Root || !replicagen.Valid(gen) || healthy == nil || loc == "" || strings.HasSuffix(loc, "/") {
		return nil, fmt.Errorf("%w: generation writer for %q at %q", ErrGenerationBinding, gen, loc)
	}
	c, ok := inner.(*lss3.ReplicaClient)
	if !ok || c == nil {
		return nil, fmt.Errorf("%w: generation writer: %T is not the S3 replica client", ErrGenerationBinding, inner)
	}
	if want := replicagen.ClientPath(loc, gen); c.Bucket != bucket || c.Path != want {
		return nil, fmt.Errorf("%w: generation writer: client at s3://%s/%s, want s3://%s/%s", ErrGenerationBinding, c.Bucket, c.Path, bucket, want)
	}
	return &generationClient{client: inner, check: func(context.Context) error { return healthy() }, writer: true}, nil
}
