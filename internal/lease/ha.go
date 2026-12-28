package lease

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	lss3 "github.com/benbjohnson/litestream/s3"

	"github.com/carlosframework/platform/internal/hafresh"
)

// RefusedError is an HA acquire's refusal (hafresh.DecideAcquire's
// reasons, or "leftover data" for a first wake over a non-empty prefix).
// Nothing was written.
type RefusedError struct{ Reason string }

func (e *RefusedError) Error() string { return "lease: HA acquire refused: " + e.Reason }

// ReasonLeftoverData refuses the first wake of an HA host (no lock) whose
// prefix already holds something.
const ReasonLeftoverData = "leftover data"

// ErrNoSelf refuses an HA acquire until SetSelf has named the whole box
// (hafresh.Self.Complete): an HA lock's owner must name it, and a takeover
// proves it from its account and region.
var ErrNoSelf = errors.New("lease: this box's identity (reference, instance id, account, region) is not known yet; HA acquire refused")

// AcquireHA is the acquire for HA hosts, and the only one: it never falls
// back to litestream's AcquireLease or to the legacy path.
//
// Local pool eligibility is required before any client or obligation work.
//
//  0. A pending obligation for this key is retried first (one PUT). If it
//     fails, that *ObligationError is returned and nothing is read.
//  1. The lock is read with its ETag and classified (hafresh.DecideAcquire).
//  2. Absent: the prefix must be empty (PrefixEmpty), else *RefusedError
//     "leftover data"; then a create, If-None-Match: *.
//  3. A marker, this box's expired lock with Proofs.SameBoxEmpty, or
//     another box's expired lock with Proofs.OwnerTerminated: a take,
//     If-Match the ETag classified, generation+1, the HA owner. The log
//     names the rule that won. With Proofs.GenerationsFast and a
//     generations lock, an unsettled marker is taken at once and an
//     unexpired owner on the same live proofs (hafresh.DecideAcquire).
//  4. Held: *HeldError. Refused: *RefusedError. Nothing written.
//  5. A lost condition re-reads and reclassifies, at most three rounds.
//  6. A take whose answer is lost is read back (classifyAndTake). One that
//     may have landed when the acquire fails is owed its release in memory
//     (oweTakes), so this process's next wake is never refused by it.
//
// The renewer starts from the write's own send time. If the safe deadline
// has passed by the time the write is acknowledged, the lease is released
// at once through the unclean marker, never a DELETE. base (box, instance
// id, lifetime) is kept for the handle's unclean releases; an empty box or
// instance id is this box's own.
//
// The budget: a marker, same-box or takeover wake is 1 GET and 1 PUT (a
// takeover's describe is the caller's, not S3's); a first wake
// 1 GET, 1 LIST (max-keys 1) and 1 PUT.
func AcquireHA(ctx context.Context, bucket, prefix, region string, base hafresh.Marker, p hafresh.Proofs) (*Held, error) {
	return acquireHATTL(ctx, bucket, prefix, region, base, p, LeaseTTL)
}

// AcquireOptions are an HA acquire's switches.
//
// GenerationsOn is the box's storage-generations switch
// (CARLOS_HA_GENERATIONS on or fast): the take writes a generations lock
// (carlos_generation) over any lock. Off, the take still writes one over a
// generations lock: the mode is sticky (classifyAndTake), so off never
// turns a generations host back. Only a box whose proofs say it is
// eligible (hafresh.Proofs.GenerationsEligible, Option A) takes a
// generations lock at all: without that, DecideAcquire refuses every
// one, and both options are ignored, so an ineligible box never writes
// one either.
//
// GenerationsFirstWake is a fixed box's switch (CARLOS_HA_GENERATIONS
// single): the take writes a generations lock over an absent lock only. An
// ordinary lock or marker stays ordinary, so no instance changes layout
// by being woken there.
type AcquireOptions struct {
	GenerationsOn        bool
	GenerationsFirstWake bool
}

// generations reports whether a take over v writes a generations lock:
// v's own mode is sticky, and the options decide the rest.
func (o AcquireOptions) generations(v hafresh.View) bool {
	return v.Generations() || o.GenerationsOn || (o.GenerationsFirstWake && v.Absent)
}

// AcquireHAForDuty adds a refusal callback to each classified CAS round.
// A nil callback retains ordinary acquire authority. opts are the
// acquire's switches (AcquireOptions); none is every switch off.
func AcquireHAForDuty(ctx context.Context, bucket, prefix, region string, base hafresh.Marker, p hafresh.Proofs, allow func(hafresh.View) error, opts ...AcquireOptions) (*Held, error) {
	var o AcquireOptions
	for _, x := range opts {
		o.GenerationsOn = o.GenerationsOn || x.GenerationsOn
		o.GenerationsFirstWake = o.GenerationsFirstWake || x.GenerationsFirstWake
	}
	return acquireHARestricted(ctx, bucket, prefix, region, base, p, LeaseTTL, allow, o)
}

func acquireHATTL(ctx context.Context, bucket, prefix, region string, base hafresh.Marker, p hafresh.Proofs, ttl time.Duration) (*Held, error) {
	return acquireHARestricted(ctx, bucket, prefix, region, base, p, ttl, nil, AcquireOptions{})
}

func acquireHARestricted(ctx context.Context, bucket, prefix, region string, base hafresh.Marker, p hafresh.Proofs, ttl time.Duration, allow func(hafresh.View) error, opts AcquireOptions) (*Held, error) {
	if !p.GenerationsEligible {
		opts = AcquireOptions{} // Option A: an ineligible box writes no generations lock
	}
	if p.LocalEligible == nil || !p.LocalEligible() {
		return nil, &RefusedError{Reason: hafresh.ReasonPoolIneligible}
	}
	if !obligationStoreSet() {
		return nil, ErrNoObligationStore
	}
	s := self.Load()
	if s == nil || !s.Complete() {
		return nil, ErrNoSelf
	}
	me := *s
	key, err := lockKey(bucket, prefix)
	if err != nil {
		return nil, err
	}
	loc := strings.TrimSuffix(prefix, "/")
	began := time.Now()
	client, region, err := newLeaserClient(ctx, region)
	if err != nil {
		return nil, err
	}
	if e := pendingFor(bucket, key); e != nil {
		if err := settle(ctx, e); err != nil {
			return nil, fmt.Errorf("acquire HA lease: settle the owed release first: %w", err)
		}
	}

	leaser := lss3.NewLeaser()
	leaser.SetClient(client)
	leaser.Bucket = bucket
	leaser.Path = loc
	leaser.TTL = ttl
	leaser.Owner = hafresh.OwnerFor(me, os.Getpid(), true) // renewals keep it
	// won is the last round's decision: the one whose write landed.
	var won hafresh.Decision
	var acquired storeClock // the winning write's Date: the holder's store clock starts there
	lease, genName, view, started, err := classifyAndTake(ctx, client, bucket, key, leaser.Owner, ttl, opts, &acquired, func(open []sentTake) {
		oweTakes(bucket, region, key, base, me, open)
	}, func(v hafresh.View) error {
		if p.LocalEligible == nil || !p.LocalEligible() {
			return &RefusedError{Reason: hafresh.ReasonPoolIneligible}
		}
		if allow != nil {
			if err := allow(v); err != nil {
				return err
			}
		}
		proofs := bindTerminationProof(ctx, client, bucket, loc, region, base, me, v, p)
		d := hafresh.DecideAcquire(v, me, boxNow(), ttl, proofs)
		won = d
		if p.ObserveRefusal != nil && (d.Action == hafresh.ActRefuse || d.Action == hafresh.ActHeld) {
			p.ObserveRefusal(v, d)
		}
		switch d.Action {
		case hafresh.ActCreate:
			empty, err := prefixEmpty(ctx, client, bucket, loc)
			if err != nil {
				return err
			}
			if !empty {
				return &RefusedError{Reason: ReasonLeftoverData}
			}
			return nil
		case hafresh.ActTake:
			return nil
		case hafresh.ActHeld:
			// Until: the owner's expiry, or an unsettled marker's opening.
			return &HeldError{Owner: v.Lock.Owner, ExpiresAt: d.Until, Generation: v.Lock.Generation}
		default:
			return &RefusedError{Reason: d.Reason}
		}
	})
	if err != nil {
		return nil, fmt.Errorf("acquire HA lease: %w", err)
	}
	supersede(pendingFor(bucket, key))
	base = baseOf(base, me)
	rn := startRenewerGen(client, leaser, lease, genName, lockBound(view, genName), started, marginForTTL(ttl))
	rn.clock.adopt(&acquired)
	if err := rn.Err(); err != nil {
		// A late acknowledgement: the lock is ours, the deadline is not.
		// Let it go through the marker, on its own budget.
		cur := rn.stop()
		relCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return nil, errors.Join(fmt.Errorf("acquire HA lease: %w", err), releaseWithMarker(relCtx, rn, region, cur, unusedMarker(base, genName, view)))
	}
	log.Printf("lease: %s: HA lease acquired in %s (%s)", prefix, time.Since(began).Round(time.Millisecond), takeWord(won, view))
	return &Held{leaser: leaser, region: region, rn: rn, ha: true, view: view, base: base, lockGen: lease.Generation}, nil
}

// baseOf is base with this box's own reference and instance id where it
// names none.
func baseOf(base hafresh.Marker, me hafresh.Self) hafresh.Marker {
	if base.Box == "" {
		base.Box = me.Ref
	}
	if base.IID == "" {
		base.IID = me.IID
	}
	base.V = 1
	return base
}

// unusedMarker releases a take nothing ever ran under. Nothing replicated
// under it: the marker is settled. A generations lock's take never ran, so
// the bound it would have enforced is carried forward
// (hafresh.Marker.MinTXID).
func unusedMarker(base hafresh.Marker, genName string, view hafresh.View) hafresh.Marker {
	m := uncleanMarker(base, 0, true)
	if genName != "" {
		m.MinTXID, m.Gen = view.TakeBound(), true
	}
	return m
}

// takeWord names the rule that won the take, d, for the acquire's log:
// the winning round's decision over v, the view it classified.
func takeWord(d hafresh.Decision, v hafresh.View) string {
	switch d.Reason {
	case hafresh.ReasonAbsent:
		return "first wake"
	case hafresh.ReasonMarker:
		if v.Lock.Release != nil && v.Lock.Release.Clean {
			return "clean marker"
		}
		return "unclean marker"
	case hafresh.ReasonSameBox:
		return "same-box takeover"
	case hafresh.ReasonTerminated:
		return "holder terminated"
	}
	return d.Reason
}

// HA reports whether the handle holds an HA lease (AcquireHA).
func (h *Held) HA() bool { return h.ha }

// View is the lock exactly as AcquireHA classified it before its take:
// the release marker it took over, or Absent on a first wake. It is never
// re-read, and never the lock the take wrote. Zero for a legacy handle.
func (h *Held) View() hafresh.View { return h.view }

// ReadLock reads s3://bucket/<prefix>/lock.json with its ETag, through the
// client Acquire builds. Only S3's NoSuchKey is Absent.
type LockReader struct {
	client lss3.S3API
	lister lister
}

func NewLockReader(ctx context.Context, region string) (*LockReader, error) {
	client, _, err := newLeaserClient(ctx, region)
	if err != nil {
		return nil, err
	}
	return &LockReader{client: client, lister: client}, nil
}
func (r *LockReader) ReadLock(ctx context.Context, bucket, prefix string) (hafresh.View, error) {
	key, err := lockKey(bucket, prefix)
	if err != nil {
		return hafresh.View{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return readView(ctx, r.client, bucket, key)
}

// ListLocks returns host directories, including those with only non-lock objects.
// Any failed page discards the set; a partial list cannot prove absence.
func (r *LockReader) ListLocks(ctx context.Context, bucket, root string) (map[string]bool, error) {
	locks := map[string]bool{}
	pager := awss3.NewListObjectsV2Paginator(r.lister, &awss3.ListObjectsV2Input{Bucket: aws.String(bucket), Prefix: aws.String(root + "/"), Delimiter: aws.String("/")})
	for pager.HasMorePages() {
		page, err := pager.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, dir := range page.CommonPrefixes {
			locks[strings.TrimSuffix(aws.ToString(dir.Prefix), "/")] = true
		}
	}
	return locks, nil
}
func ReadLock(ctx context.Context, bucket, prefix, region string) (hafresh.View, error) {
	if _, err := lockKey(bucket, prefix); err != nil {
		return hafresh.View{}, err
	}
	r, err := NewLockReader(ctx, region)
	if err != nil {
		return hafresh.View{}, err
	}
	return r.ReadLock(ctx, bucket, prefix)
}

// PrefixEmpty reports whether nothing at all is stored under prefix/: one
// ListObjectsV2, max-keys 1.
func PrefixEmpty(ctx context.Context, bucket, prefix, region string) (bool, error) {
	if _, err := lockKey(bucket, prefix); err != nil {
		return false, err
	}
	client, _, err := newLeaserClient(ctx, region)
	if err != nil {
		return false, err
	}
	return prefixEmpty(ctx, client, bucket, strings.TrimSuffix(prefix, "/"))
}

type lister interface {
	ListObjectsV2(ctx context.Context, params *awss3.ListObjectsV2Input, optFns ...func(*awss3.Options)) (*awss3.ListObjectsV2Output, error)
}

func prefixEmpty(ctx context.Context, client lister, bucket, loc string) (bool, error) {
	out, err := client.ListObjectsV2(ctx, &awss3.ListObjectsV2Input{Bucket: aws.String(bucket), Prefix: aws.String(loc + "/"), MaxKeys: aws.Int32(1)})
	if err != nil {
		return false, fmt.Errorf("lease: list %s/: %w", loc, err)
	}
	return len(out.Contents) == 0 && aws.ToInt32(out.KeyCount) == 0 && !aws.ToBool(out.IsTruncated), nil
}
