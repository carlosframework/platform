package mediajobs

import (
	"context"
	"time"

	"github.com/carlosframework/platform/internal/media"
)

// Each external call the job table makes runs under its own deadline, a
// child of the caller's context cancelled when the call returns, so one
// stalled call costs one row its turn and never the pass: the next row,
// the next phase and the next pass go on under the caller's context
// (Task 8 fix round 1). A whole-pass deadline would not do, as a row whose
// call stalls every time would spend every pass's budget.
//
// A call that times out answers the context's error, which every caller
// already treats as a failed call: a Describe leaves its rows as they are,
// a Run is ambiguous and the row goes to recovery, a Grant is a retryable
// launch rejection, a CheckRevision keeps the class's rows queued, a store
// check keeps the row queued, a result read or output HEAD leaves the row
// for the next pass, a Stop is logged and retried on the next pass, and a
// cleanup delete keeps cleanup_due.
//
// Allowance and AccountGone are not bounded here: in the console they read
// its own SQLite database, which takes no context, and no network.
const (
	// EngineCallTimeout bounds one engine request: RunTask, DescribeTasks
	// (up to describeBatch ARNs), StopTask or the revision check. ECS
	// answers in well under a second; 30 s leaves room for the SDK's own
	// retries with backoff and still frees the pass within a few ticks.
	EngineCallTimeout = 30 * time.Second
	// EngineListTimeout bounds ListByStartedBy, which is several ECS
	// requests in one call: two paginated ListTasks (RUNNING and STOPPED)
	// and their DescribeTasks. Twice the single-request bound.
	EngineListTimeout = 60 * time.Second
	// GrantsCallTimeout bounds one object call: a HEAD, a presign of six
	// transfers (which may first refresh the conversion role's credentials
	// through STS), a result read of at most media.MaxResultBytes, or a
	// delete of at most three keys. Each is one or two small S3 or STS
	// requests; 30 s is the same allowance for retries as the engine's.
	GrantsCallTimeout = 30 * time.Second
	// StoreCheckTimeout bounds dispatch's re-check of an app's store: the
	// store record's GET and the bucket's tag and configuration reads, a
	// handful of S3 requests made under the app's store walk lock, which a
	// stalled read would otherwise hold against every teardown of that
	// app.
	StoreCheckTimeout = 30 * time.Second
	// ReleaseTimeout bounds the write that releases a launch's row when
	// its grant failed or its Run was never made or was refused (release).
	// That write runs on a context detached from the pass's, so a shutdown
	// mid-launch cannot leave the row holding its place with no task until
	// its engine_lost bound.
	ReleaseTimeout = 10 * time.Second
)

// callTimeouts are the bounds one Jobs applies.
type callTimeouts struct{ engine, list, grants, store time.Duration }

func timeoutsFor(d Deps) callTimeouts {
	if d.CallTimeout > 0 {
		return callTimeouts{d.CallTimeout, d.CallTimeout, d.CallTimeout, d.CallTimeout}
	}
	return callTimeouts{EngineCallTimeout, EngineListTimeout, GrantsCallTimeout, StoreCheckTimeout}
}

// bound wraps d's engine, grants and store guard so every call carries its
// deadline. A nil collaborator stays nil: the job table reads nil as "not
// configured".
func bound(d Deps) Deps {
	t := timeoutsFor(d)
	if d.Engine != nil {
		d.Engine = boundedEngine{d.Engine, t}
	}
	if d.Grants != nil {
		d.Grants = boundedGrants{d.Grants, t.grants}
	}
	if d.Stores != nil {
		d.Stores = boundedStores{d.Stores, t.store}
	}
	return d
}

type boundedEngine struct {
	e media.Engine
	t callTimeouts
}

func (b boundedEngine) Run(ctx context.Context, req media.RunRequest) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, b.t.engine)
	defer cancel()
	return b.e.Run(ctx, req)
}

func (b boundedEngine) Describe(ctx context.Context, arns []string) ([]media.Task, []string, error) {
	ctx, cancel := context.WithTimeout(ctx, b.t.engine)
	defer cancel()
	return b.e.Describe(ctx, arns)
}

func (b boundedEngine) ListByStartedBy(ctx context.Context, execution string) (media.Task, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, b.t.list)
	defer cancel()
	return b.e.ListByStartedBy(ctx, execution)
}

func (b boundedEngine) Stop(ctx context.Context, arn, reason string) error {
	ctx, cancel := context.WithTimeout(ctx, b.t.engine)
	defer cancel()
	return b.e.Stop(ctx, arn, reason)
}

func (b boundedEngine) CheckRevision(ctx context.Context, class media.ClassKey) error {
	ctx, cancel := context.WithTimeout(ctx, b.t.engine)
	defer cancel()
	return b.e.CheckRevision(ctx, class)
}

type boundedGrants struct {
	g media.Grants
	d time.Duration
}

func (b boundedGrants) Head(ctx context.Context, bucket, key string) (media.ObjectHead, error) {
	ctx, cancel := context.WithTimeout(ctx, b.d)
	defer cancel()
	return b.g.Head(ctx, bucket, key)
}

func (b boundedGrants) Grant(ctx context.Context, r media.GrantRequest) (media.Transfers, time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, b.d)
	defer cancel()
	return b.g.Grant(ctx, r)
}

func (b boundedGrants) ReadResult(ctx context.Context, execution string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, b.d)
	defer cancel()
	return b.g.ReadResult(ctx, execution)
}

func (b boundedGrants) ReadProgress(ctx context.Context, execution string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, b.d)
	defer cancel()
	return b.g.ReadProgress(ctx, execution)
}

func (b boundedGrants) DeleteResult(ctx context.Context, execution string) error {
	ctx, cancel := context.WithTimeout(ctx, b.d)
	defer cancel()
	return b.g.DeleteResult(ctx, execution)
}

func (b boundedGrants) DeleteOutputs(ctx context.Context, bucket string, keys []string) error {
	ctx, cancel := context.WithTimeout(ctx, b.d)
	defer cancel()
	return b.g.DeleteOutputs(ctx, bucket, keys)
}

// boundedStores bounds Current only: Lock is the console's in-process walk
// lock, not a call out.
type boundedStores struct {
	s StoreGuard
	d time.Duration
}

func (b boundedStores) Lock(account, app string) func() { return b.s.Lock(account, app) }

func (b boundedStores) Current(ctx context.Context, account, app string) (StoreFacts, error) {
	ctx, cancel := context.WithTimeout(ctx, b.d)
	defer cancel()
	return b.s.Current(ctx, account, app)
}
