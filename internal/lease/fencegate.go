package lease

import (
	"context"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"

	"github.com/benbjohnson/litestream"
	"github.com/superfly/ltx"
)

// finalizationKey tags the context of the replicator's one finalization.
type finalizationKey struct{}

// withFinalization tags ctx as the finalization's: the fence gate lets
// its replica calls through after the write fence has closed it.
func withFinalization(ctx context.Context) context.Context {
	return context.WithValue(ctx, finalizationKey{}, true)
}

// finalizing reports whether ctx is the finalization's.
func finalizing(ctx context.Context) bool {
	v, _ := ctx.Value(finalizationKey{}).(bool)
	return v
}

// fenceGate wraps an armed replicator's replica client. While open, each
// call runs under a child of its own context that the gate cancels when
// it closes. Once closed, every call is refused with ErrReplicaStale
// before it reaches the client, except the finalization's (finalizing),
// which passes: the release still makes its final sync, and the marker it
// writes is unclean if that sync fails.
//
// It replaces stopping litestream's replica from outside (MonitorEnabled
// and Replica.Stop are not safe to touch from the fence goroutine; plan
// spec correction 4). It is stricter than a stopped monitor: compaction,
// snapshot and retention calls after the event are refused too.
type fenceGate struct {
	inner litestream.ReplicaClient
	ctx   context.Context // done once the gate is closed
	shut  context.CancelFunc
	live  atomic.Int64 // admitted calls (and open readers/iterators) not yet released
}

var _ litestream.ReplicaClient = (*fenceGate)(nil)

func newFenceGate(inner litestream.ReplicaClient) *fenceGate {
	ctx, shut := context.WithCancel(context.Background())
	return &fenceGate{inner: inner, ctx: ctx, shut: shut}
}

// close cancels every admitted call in flight and refuses later ones. It
// is idempotent.
func (g *fenceGate) close() { g.shut() }

// admit returns the context a call runs under and its release, or
// ErrReplicaStale once the gate is closed. A finalization's context
// passes as it is, with nothing to release.
func (g *fenceGate) admit(ctx context.Context) (context.Context, func(), error) {
	if finalizing(ctx) {
		return ctx, func() {}, nil
	}
	if g.ctx.Err() != nil {
		return nil, nil, ErrReplicaStale
	}
	cctx, cancel := context.WithCancelCause(ctx)
	stop := context.AfterFunc(g.ctx, func() { cancel(ErrReplicaStale) })
	g.live.Add(1)
	var once sync.Once
	return cctx, func() {
		once.Do(func() {
			stop()
			cancel(nil)
			g.live.Add(-1)
		})
	}, nil
}

func (g *fenceGate) Type() string { return g.inner.Type() }

func (g *fenceGate) SetLogger(logger *slog.Logger) { g.inner.SetLogger(logger) }

func (g *fenceGate) Init(ctx context.Context) error {
	ctx, release, err := g.admit(ctx)
	if err != nil {
		return err
	}
	defer release()
	return g.inner.Init(ctx)
}

func (g *fenceGate) LTXFiles(ctx context.Context, level int, seek ltx.TXID, useMetadata bool) (ltx.FileIterator, error) {
	ctx, release, err := g.admit(ctx)
	if err != nil {
		return nil, err
	}
	itr, err := g.inner.LTXFiles(ctx, level, seek, useMetadata)
	if err != nil {
		release()
		return nil, err
	}
	return &gatedIterator{FileIterator: itr, release: release}, nil
}

func (g *fenceGate) OpenLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, offset, size int64) (io.ReadCloser, error) {
	ctx, release, err := g.admit(ctx)
	if err != nil {
		return nil, err
	}
	rd, err := g.inner.OpenLTXFile(ctx, level, minTXID, maxTXID, offset, size)
	if err != nil {
		release()
		return nil, err
	}
	return &gatedReader{ReadCloser: rd, release: release}, nil
}

// WriteLTXFile closes a pipe body on every outcome, as litestream's
// compactor and generationClient do. litestream's DB.Snapshot never
// closes its reader when the write fails (#811): a store monitor's
// snapshot refused here, after the release or the fence closed the gate,
// would leave its encoder blocked on the pipe, holding the WAL open for
// the life of the process (#1193).
func (g *fenceGate) WriteLTXFile(ctx context.Context, level int, minTXID, maxTXID ltx.TXID, r io.Reader) (*ltx.FileInfo, error) {
	if pipe, ok := r.(*io.PipeReader); ok {
		defer pipe.Close()
	}
	ctx, release, err := g.admit(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	return g.inner.WriteLTXFile(ctx, level, minTXID, maxTXID, r)
}

func (g *fenceGate) DeleteLTXFiles(ctx context.Context, a []*ltx.FileInfo) error {
	ctx, release, err := g.admit(ctx)
	if err != nil {
		return err
	}
	defer release()
	return g.inner.DeleteLTXFiles(ctx, a)
}

func (g *fenceGate) DeleteAll(ctx context.Context) error {
	ctx, release, err := g.admit(ctx)
	if err != nil {
		return err
	}
	defer release()
	return g.inner.DeleteAll(ctx)
}

// gatedReader keeps its call's registration (and context) until Close: a
// store's reader can stream under the context it was opened with.
type gatedReader struct {
	io.ReadCloser
	release func()
}

func (r *gatedReader) Close() error {
	defer r.release()
	return r.ReadCloser.Close()
}

// gatedIterator is gatedReader for LTXFiles.
type gatedIterator struct {
	ltx.FileIterator
	release func()
}

func (i *gatedIterator) Close() error {
	defer i.release()
	return i.FileIterator.Close()
}
