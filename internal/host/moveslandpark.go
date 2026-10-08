package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/park"
	"github.com/carlosframework/platform/internal/provision"
)

// The landing's park and lease adapters (moves spec §6.4, §7.6; ruling
// G17): the park engine over this box's own bucket for the residue parks,
// the stand-in view and authorizer the tests use until Plan 5's providers,
// the generation classifier they share, and the own-location lease the
// build holds. landingPass and the phases are in movesland.go.

// authorizeChore is park.Local.Authorize's stand-in until Plan 5: a chore is
// run only when it is this landing's own and the claim still names this
// landing with this box executing.
func (l *landingRun) authorizeChore(_ context.Context, c *hostclaim.Claim, o hostclaim.Obligation) error {
	if c == nil || o.Op != l.g.ID || c.Op.ID != l.g.ID || c.Op.Kind != hostclaim.KindLanding || c.Op.Exec != l.cfg().Box {
		return fmt.Errorf("%w: not this landing's chore", park.ErrUnsafe)
	}
	return nil
}

// authorizeObligation is park.Engine.Authorize's stand-in (ruling G17): the
// same rule over an observation.
func (l *landingRun) authorizeObligation(ctx context.Context, obs hostclaim.Observed, o hostclaim.Obligation) error {
	if obs.Absent {
		return park.ErrUnsafe
	}
	return l.authorizeChore(ctx, obs.Claim, o)
}

// landingView is park.Engine.View's stand-in (ruling G17): the location's
// objects classified by key, and the source's region authoritative, which
// §5.1's table says it is for a landing before the target's probe is
// admitted (every phase here). Plan 5's provider replaces it; a test may set
// cfg.ParkView to the view a later state has.
func (l *landingRun) landingView(_ context.Context, obs hostclaim.Observed) (park.View, error) {
	if obs.Absent || obs.Claim == nil || obs.Claim.Holder == nil {
		return park.View{}, park.ErrUnsafe
	}
	location := strings.TrimSuffix(obs.Claim.Holder.Location, "/")
	return park.View{ClaimETag: obs.ETag, Region: l.cfg().Region, AuthoritativeRegion: l.rec.Move.From,
		GenerationOf: func(r park.Ref) (string, bool) { return landingGenerationOf(location, r.Key) }}, nil
}

// landingMarkerGeneration is what landingGenerationOf answers for the
// location's generation.json. The marker is the one key every generation
// reuses (§5.1): the probe's admission supersedes an earlier stay's marker
// with If-Match rather than deleting it, and a park-generation chore whose
// deletion set named the marker key could never be acknowledged once a new
// marker stands there (the engine skips the marker key and then refuses a
// recorded delete at it). So the marker belongs to no generation's chore:
// parking never queues one for it and the engine passes it over. "@" keeps
// it apart from any generation name, as hostclaim.RootGeneration does.
const landingMarkerGeneration = "@marker"

// landingGenerationOf classifies an object under a holder location by
// generation, as the view does: `g-<gen>/...` and `files/g-<gen>/...` are
// gen's; a level directory (four hex digits) at the location is the
// origin, ""; generation.json is landingMarkerGeneration; anything else is
// unknown, and a caller fails closed on it. The naming rule is
// moves.GenerationPrefix's twin.
func landingGenerationOf(location, key string) (string, bool) {
	rel, ok := strings.CutPrefix(key, location+"/")
	if !ok || rel == "" {
		return "", false
	}
	for _, p := range []string{"g-", "files/g-"} {
		if rest, ok := strings.CutPrefix(rel, p); ok {
			if gen, _, ok := strings.Cut(rest, "/"); ok && gen != "" {
				return gen, true
			}
			return "", false
		}
	}
	if rel == "generation.json" {
		return landingMarkerGeneration, true
	}
	if first, _, ok := strings.Cut(rel, "/"); ok && len(first) == 4 && isHexString(first) {
		return "", true
	}
	return "", false
}

func isHexString(s string) bool {
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return s != ""
}

// engine is the park engine over this box's own bucket: the wired leases,
// and the view and authorizer Plan 5 supplies, or the stand-ins.
func (l *landingRun) engine(vs lease.VersionedStore) park.Engine {
	cfg := l.cfg()
	view, auth := cfg.ParkView, cfg.ParkAuthorize
	if view == nil {
		view = l.landingView
	}
	if auth == nil {
		auth = l.authorizeObligation
	}
	return park.Engine{Store: vs, Claims: l.s, Bucket: cfg.OwnBucket, Region: cfg.Region, Leases: cfg.ParkLeases,
		Now: cfg.Now, NewID: obligationID, View: view, Authorize: auth, After: cfg.parkFault}
}

// lease is the own-location lease the build holds (§7.6 checking: "hold it
// through published"), kept in the worker's per-host map across passes and
// re-acquired after a restart. waiting is true when another holder has it.
func (l *landingRun) lease(ctx context.Context, holder hostclaim.Holder) (held park.HeldLease, waiting bool, err error) {
	cfg := l.cfg()
	host := l.rec.Host
	l.w.mu.Lock()
	held = l.w.landLeases[host]
	l.w.mu.Unlock()
	if held != nil {
		if err := held.Check(ctx); err == nil {
			return held, false, nil
		}
		l.releaseLease()
	}
	held, err = cfg.OwnLease(ctx, cfg.OwnBucket, strings.TrimSuffix(holder.Location, "/"))
	if err != nil {
		var he *lease.HeldError
		if errors.As(err, &he) {
			log.Printf("moves: %s: another holder has the location's lease; the build waits", host)
			return nil, true, nil
		}
		return nil, false, fmt.Errorf("the location's lease: %w", err)
	}
	l.w.mu.Lock()
	if l.w.landLeases == nil {
		l.w.landLeases = map[string]park.HeldLease{}
	}
	l.w.landLeases[host] = held
	l.w.mu.Unlock()
	return held, false, nil
}

// releaseLease releases the host's own-location lease, if held.
func (l *landingRun) releaseLease() {
	host := l.rec.Host
	l.w.mu.Lock()
	held := l.w.landLeases[host]
	delete(l.w.landLeases, host)
	l.w.mu.Unlock()
	if held == nil {
		return
	}
	rctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := held.Release(rctx); err != nil {
		log.Printf("moves: %s: release the location's lease: %v", host, err)
	}
}

// settleLease releases the lease once the record is past published, marked
// for a rollback, or no longer landing: the lease is the build's alone.
func (l *landingRun) settleLease() {
	m := l.rec.Move
	if m == nil || m.State != provision.MoveLanding || m.Reason != "" || !landingBefore(m.LandingPhase, provision.LandLocal) {
		l.releaseLease()
	}
}

// leaseContext derives the context every generation request runs under from
// the lease's own (fix round 2): hostbox's renewingHeld, the production
// park.HeldLease, cancels it when the lease is lost or released, so a
// request in flight, and the S3 client's retries of it, stop with the lease
// rather than landing after it. A lease without a Context method (a plain
// fake) leaves ctx as it is; leasedStore's check before each request still
// stands.
func leaseContext(ctx context.Context, held park.HeldLease) context.Context {
	if bound, ok := held.(interface {
		Context(context.Context) context.Context
	}); ok {
		return bound.Context(ctx)
	}
	return ctx
}

// leasedStore is the own bucket by version under live lease authority: check
// (the held lease's Check) runs before every request, so a generation write
// after the lease was lost is refused before it is sent, as the cut's
// guarded staging writes are (fix round 1, item 3); the requests themselves
// run under leaseContext, so one already in flight when the lease is lost is
// cancelled with its retries (fix round 2). The build's reads run under both
// too: a holder that has lost the lease should not read ahead either.
type leasedStore struct {
	lease.VersionedStore
	check func(context.Context) error
}

func (s leasedStore) ListVersions(ctx context.Context, bucket, prefix string) ([]lease.ObjectVersion, error) {
	if err := s.check(ctx); err != nil {
		return nil, fmt.Errorf("the location's lease: %w", err)
	}
	return s.VersionedStore.ListVersions(ctx, bucket, prefix)
}

func (s leasedStore) OpenVersion(ctx context.Context, bucket, key, versionID string) (io.ReadCloser, error) {
	if err := s.check(ctx); err != nil {
		return nil, fmt.Errorf("the location's lease: %w", err)
	}
	return s.VersionedStore.OpenVersion(ctx, bucket, key, versionID)
}

func (s leasedStore) GetVersion(ctx context.Context, bucket, key, versionID string) ([]byte, error) {
	if err := s.check(ctx); err != nil {
		return nil, fmt.Errorf("the location's lease: %w", err)
	}
	return s.VersionedStore.GetVersion(ctx, bucket, key, versionID)
}

func (s leasedStore) CopyVersion(ctx context.Context, srcBucket, srcKey, srcVersionID, dstBucket, dstKey string, createOnly bool) (string, string, error) {
	if err := s.check(ctx); err != nil {
		return "", "", fmt.Errorf("the location's lease: %w", err)
	}
	return s.VersionedStore.CopyVersion(ctx, srcBucket, srcKey, srcVersionID, dstBucket, dstKey, createOnly)
}

func (s leasedStore) DeleteVersion(ctx context.Context, bucket, key, versionID string) error {
	if err := s.check(ctx); err != nil {
		return fmt.Errorf("the location's lease: %w", err)
	}
	return s.VersionedStore.DeleteVersion(ctx, bucket, key, versionID)
}

func (s leasedStore) PutIfAbsent(ctx context.Context, bucket, key string, body []byte) (string, error) {
	if err := s.check(ctx); err != nil {
		return "", fmt.Errorf("the location's lease: %w", err)
	}
	return s.VersionedStore.PutIfAbsent(ctx, bucket, key, body)
}
