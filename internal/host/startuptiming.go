package host

// Startup timing (fleet first reconcile, Task 1). A fleet box's first
// reconcile landed about 17 s after its agent started, and nothing in the
// journal said where the time went. These helpers print one line per step
// from agent start to the end of the first full pass:
//
//	agent: startup: <step> took <d> at +<since start> (store: get N/<t>, list N/<t>, dirs N/<t>)
//
// "at" is the step's END, as an offset from agent start, so the lines read
// as a timeline in journal order. The store part counts only the deployment
// store operations made through an opCountingStore during that step, and is
// left off when there were none or the store could not be counted.
//
// Steady state prints nothing new: every caller below builds its lines for
// the first pass after start only.

import (
	"context"
	"fmt"
	"io"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/release"
)

// processStart is when this package was initialised, the fallback agent
// start for a process that never ran RunAgent (tests, the CLI).
var processStart = time.Now()

// agentStartAt is the agent's start instant, set once at the top of
// RunAgent. A pointer to a time.Time so the monotonic reading survives.
var agentStartAt atomic.Pointer[time.Time]

// markAgentStart records t as the agent's start.
func markAgentStart(t time.Time) { agentStartAt.Store(&t) }

// agentStart is the agent's start instant, or the process's when RunAgent
// has not marked one.
func agentStart() time.Time {
	if t := agentStartAt.Load(); t != nil {
		return *t
	}
	return processStart
}

// ---- store op counts --------------------------------------------------------

type storeOp int

const (
	opGet storeOp = iota
	opList
	opDirs
	opPut
	opDelete
	numStoreOps
)

var storeOpNames = [numStoreOps]string{"get", "list", "dirs", "put", "delete"}

// storeOps is a snapshot of a storeCounter: per op, how many calls and their
// summed wall time.
type storeOps struct {
	n [numStoreOps]int64
	t [numStoreOps]time.Duration
}

// minus is o less an earlier snapshot p: the ops made between the two.
func (o storeOps) minus(p storeOps) storeOps {
	var d storeOps
	for i := range d.n {
		d.n[i] = o.n[i] - p.n[i]
		d.t[i] = o.t[i] - p.t[i]
	}
	return d
}

// String is "get N/<t>, list N/<t>, ..." over the ops with any calls, or ""
// when there were none.
func (o storeOps) String() string {
	var parts []string
	for i, name := range storeOpNames {
		if o.n[i] > 0 {
			parts = append(parts, fmt.Sprintf("%s %d/%s", name, o.n[i], o.t[i].Round(time.Millisecond)))
		}
	}
	return strings.Join(parts, ", ")
}

// storeCounter is the live counts an opCountingStore adds to. Safe for
// concurrent use; a nil counter counts nothing and snapshots as zero.
type storeCounter struct {
	n [numStoreOps]atomic.Int64
	t [numStoreOps]atomic.Int64 // nanoseconds
}

func (c *storeCounter) record(op storeOp, start time.Time) { c.add(op, time.Since(start)) }

// add counts one op of op that took d.
func (c *storeCounter) add(op storeOp, d time.Duration) {
	c.n[op].Add(1)
	c.t[op].Add(int64(d))
}

func (c *storeCounter) snapshot() storeOps {
	var o storeOps
	if c == nil {
		return o
	}
	for i := range o.n {
		o.n[i] = c.n[i].Load()
		o.t[i] = time.Duration(c.t[i].Load())
	}
	return o
}

// ---- the counting wrapper ---------------------------------------------------

// opCountingStore is a release.Store that counts and times every call it
// passes to the store it wraps. Only the five Store methods: it is the
// wrapper for a store with none of release's optional interfaces.
// countStore picks the shape that matches the wrapped store exactly.
type opCountingStore struct {
	inner release.Store
	c     *storeCounter
}

func (s *opCountingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	defer s.c.record(opGet, time.Now())
	return s.inner.Get(ctx, key)
}

func (s *opCountingStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	defer s.c.record(opPut, time.Now())
	return s.inner.Put(ctx, key, body, ifMatch)
}

func (s *opCountingStore) List(ctx context.Context, prefix string) ([]string, error) {
	defer s.c.record(opList, time.Now())
	return s.inner.List(ctx, prefix)
}

func (s *opCountingStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	defer s.c.record(opDirs, time.Now())
	return s.inner.ListDirs(ctx, prefix)
}

func (s *opCountingStore) Delete(ctx context.Context, key string) error {
	defer s.c.record(opDelete, time.Now())
	return s.inner.Delete(ctx, key)
}

// open counts an Open as a get. The time is to the reader's return, not
// to the end of the body.
func (s *opCountingStore) open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	defer s.c.record(opGet, time.Now())
	return s.inner.(release.Opener).Open(ctx, key)
}

func (s *opCountingStore) listETags(ctx context.Context, prefix string) ([]release.KeyETag, error) {
	defer s.c.record(opList, time.Now())
	return s.inner.(release.ETagLister).ListETags(ctx, prefix)
}

// doorCountingStore is the shape of the fleet store door (fleetapi): Store,
// Opener, ETagLister, AccountListDirs and edgeRulesDoorMarks.
type doorCountingStore struct{ *opCountingStore }

// AccountScopedListDirs answers as the door does: hiding it would send the
// boot walk and the first full pass back to listing the whole account (#1682).
func (s doorCountingStore) AccountScopedListDirs() bool { return release.HasAccountListDirs(s.inner) }

// StoreMarksEdgeRules answers as the door's client does: hiding it would
// make the first pass read a current hub's refusal as an old hub's
// (edgerules_pass.go, edgeRulesDoorMarks).
func (s doorCountingStore) StoreMarksEdgeRules() bool { return storeMarksEdgeRules(s.inner) }

func (s doorCountingStore) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	return s.open(ctx, key)
}

func (s doorCountingStore) ListETags(ctx context.Context, prefix string) ([]release.KeyETag, error) {
	return s.listETags(ctx, prefix)
}

// dirCountingStore is the shape of release.DirStore, the single-box and test
// store: every optional interface DirStore implements, forwarded.
type dirCountingStore struct{ *opCountingStore }

func (s dirCountingStore) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	return s.open(ctx, key)
}

func (s dirCountingStore) ListETags(ctx context.Context, prefix string) ([]release.KeyETag, error) {
	return s.listETags(ctx, prefix)
}

func (s dirCountingStore) PutFrom(ctx context.Context, key string, body io.ReadSeeker, size int64, ifMatch string) (string, error) {
	defer s.c.record(opPut, time.Now())
	return s.inner.(release.PutStreamer).PutFrom(ctx, key, body, size, ifMatch)
}

func (s dirCountingStore) ListPage(ctx context.Context, prefix, startAfter string, limit int) ([]string, error) {
	defer s.c.record(opList, time.Now())
	return s.inner.(release.PageLister).ListPage(ctx, prefix, startAfter, limit)
}

func (s dirCountingStore) ListMod(ctx context.Context, prefix string) ([]release.KeyMod, error) {
	defer s.c.record(opList, time.Now())
	return s.inner.(release.ModLister).ListMod(ctx, prefix)
}

func (s dirCountingStore) ListSizes(ctx context.Context, prefix string) ([]release.KeySize, error) {
	defer s.c.record(opList, time.Now())
	return s.inner.(release.SizeLister).ListSizes(ctx, prefix)
}

func (s dirCountingStore) GetIfChanged(ctx context.Context, key, etag string) ([]byte, string, bool, error) {
	defer s.c.record(opGet, time.Now())
	return s.inner.(release.ConditionalGetter).GetIfChanged(ctx, key, etag)
}

func (s dirCountingStore) DeleteIfMatch(ctx context.Context, key, etag string) error {
	defer s.c.record(opDelete, time.Now())
	return s.inner.(release.ConditionalDeleter).DeleteIfMatch(ctx, key, etag)
}

func (s dirCountingStore) DeleteRevision(ctx context.Context, key, etag string) error {
	defer s.c.record(opDelete, time.Now())
	return s.inner.(release.IndexedDeleter).DeleteRevision(ctx, key, etag)
}

// IndexDeletion bumps the change index: a read and a write, counted as a put.
func (s dirCountingStore) IndexDeletion(ctx context.Context, key string) error {
	defer s.c.record(opPut, time.Now())
	return s.inner.(release.IndexedDeleter).IndexDeletion(ctx, key)
}

func (s dirCountingStore) DeleteKeys(ctx context.Context, keys []string) error {
	defer s.c.record(opDelete, time.Now())
	return s.inner.(release.BatchDeleter).DeleteKeys(ctx, keys)
}

// The optional interfaces callers type-assert a Store on. A wrapper must
// answer each assertion as the wrapped store would: a wrapper that has an
// extension the store lacks, or lacks one it has, changes what its caller
// does. So countStore wraps only a store whose set is exactly one of the
// shapes above, and returns any other store as it is, uncounted.
const (
	extOpener storeExt = 1 << iota
	extPutStreamer
	extPageLister
	extModLister
	extSizeLister
	extConditionalGetter
	extETagLister
	extConditionalDeleter
	extIndexedDeleter
	extBatchDeleter
	extStampedGetter
	extCountedDirLister
	extVersionPager
	extVersionDeleter
	extVersionDirLister
	extBucketListDirs
	extAppMutationRunner
	extAccountListDirs
	extEdgeRulesMarks
)

type storeExt uint32

const (
	plainShape = storeExt(0)
	doorShape  = extOpener | extETagLister | extAccountListDirs | extEdgeRulesMarks
	dirShape   = extOpener | extPutStreamer | extPageLister | extModLister | extSizeLister |
		extConditionalGetter | extETagLister | extConditionalDeleter | extIndexedDeleter | extBatchDeleter
)

func storeExts(s release.Store) storeExt {
	var e storeExt
	has := func(bit storeExt, ok bool) {
		if ok {
			e |= bit
		}
	}
	_, ok := s.(release.Opener)
	has(extOpener, ok)
	_, ok = s.(release.PutStreamer)
	has(extPutStreamer, ok)
	_, ok = s.(release.PageLister)
	has(extPageLister, ok)
	_, ok = s.(release.ModLister)
	has(extModLister, ok)
	_, ok = s.(release.SizeLister)
	has(extSizeLister, ok)
	_, ok = s.(release.ConditionalGetter)
	has(extConditionalGetter, ok)
	_, ok = s.(release.ETagLister)
	has(extETagLister, ok)
	_, ok = s.(release.ConditionalDeleter)
	has(extConditionalDeleter, ok)
	_, ok = s.(release.IndexedDeleter)
	has(extIndexedDeleter, ok)
	_, ok = s.(release.BatchDeleter)
	has(extBatchDeleter, ok)
	_, ok = s.(release.StampedGetter)
	has(extStampedGetter, ok)
	_, ok = s.(release.CountedDirLister)
	has(extCountedDirLister, ok)
	_, ok = s.(release.VersionPager)
	has(extVersionPager, ok)
	_, ok = s.(release.VersionDeleter)
	has(extVersionDeleter, ok)
	_, ok = s.(release.VersionDirLister)
	has(extVersionDirLister, ok)
	_, ok = s.(release.BucketListDirs)
	has(extBucketListDirs, ok)
	_, ok = s.(release.AppMutationRunner)
	has(extAppMutationRunner, ok)
	_, ok = s.(release.AccountListDirs)
	has(extAccountListDirs, ok)
	_, ok = s.(edgeRulesDoorMarks)
	has(extEdgeRulesMarks, ok)
	return e
}

// countStore wraps s so its operations are counted, returning the wrapper
// and its counter. A store whose optional interfaces match no wrapper shape
// (the S3 store, a prefix store) comes back unwrapped with a nil counter:
// its steps are timed but not counted. A nil s is returned as it is.
func countStore(s release.Store) (release.Store, *storeCounter) {
	if s == nil {
		return nil, nil
	}
	c := &storeCounter{}
	base := &opCountingStore{inner: s, c: c}
	switch storeExts(s) {
	case plainShape:
		return base, c
	case doorShape:
		return doorCountingStore{base}, c
	case dirShape:
		return dirCountingStore{base}, c
	}
	return s, nil
}

// ---- the step logger --------------------------------------------------------

// startupLog writes the startup timing lines, as offsets from start.
type startupLog struct {
	start time.Time
	now   func() time.Time
	logf  func(format string, args ...any)
}

// newStartupLog is the agent's startup log: offsets from agent start, to
// the journal.
func newStartupLog() *startupLog {
	return &startupLog{start: agentStart(), now: time.Now, logf: log.Printf}
}

func (l *startupLog) offset(t time.Time) time.Duration { return t.Sub(l.start).Round(time.Millisecond) }

// at logs that what happened now. Nil-safe.
func (l *startupLog) at(what string) {
	if l == nil {
		return
	}
	l.logf("agent: startup: %s at +%s", what, l.offset(l.now()))
}

// steps starts a sequence of steps, each timed from the end of the one
// before (the first from now), every name given prefix. ops is the counter
// of the store the steps read through, or nil. Nil-safe: a nil log gives a
// nil sequence, whose methods do nothing.
func (l *startupLog) steps(prefix string, ops *storeCounter) *startupSteps {
	if l == nil {
		return nil
	}
	now := l.now()
	o := ops.snapshot()
	return &startupSteps{log: l, prefix: prefix, ops: ops, first: now, firstOps: o, last: now, lastOps: o}
}

// startupSteps is one sequence of timed steps. Not safe for concurrent use:
// each sequence belongs to one goroutine.
type startupSteps struct {
	log         *startupLog
	prefix      string
	ops         *storeCounter
	first, last time.Time
	firstOps    storeOps
	lastOps     storeOps
}

// count switches the sequence to counting ops from now on.
func (s *startupSteps) count(ops *storeCounter) {
	if s == nil {
		return
	}
	s.ops = ops
	s.lastOps = ops.snapshot()
	s.firstOps = s.lastOps
}

// done logs the step that just ended: its time since the previous step
// ended and the store ops made in between.
func (s *startupSteps) done(step string) {
	if s == nil {
		return
	}
	now := s.log.now()
	o := s.ops.snapshot()
	s.line(step, now.Sub(s.last), now, o.minus(s.lastOps))
	s.last, s.lastOps = now, o
}

// total logs the whole sequence so far as one step.
func (s *startupSteps) total(step string) {
	if s == nil {
		return
	}
	now := s.log.now()
	s.line(step, now.Sub(s.first), now, s.ops.snapshot().minus(s.firstOps))
}

// nested starts a sub-sequence from now, on the same counter, its names
// under this one's prefix.
func (s *startupSteps) nested(prefix string) *startupSteps {
	if s == nil {
		return nil
	}
	return s.log.steps(s.prefix+prefix, s.ops)
}

func (s *startupSteps) line(step string, took time.Duration, now time.Time, ops storeOps) {
	msg := fmt.Sprintf("agent: startup: %s%s took %s at +%s", s.prefix, step, took.Round(time.Millisecond), s.log.offset(now))
	if o := ops.String(); o != "" {
		msg += " (store: " + o + ")"
	}
	s.log.logf("%s", msg)
}

// ---- the steps before the edge ----------------------------------------------

// preEdgeClock times the agent's own steps between its start and the edge's
// (#1734, D7): the admission query, the group reference and lease identity
// waits, the restore drill's staging and the placement check. The edge's
// listeners line names each of a second or more beside its own steps
// (edge.WithPreBindSteps), and the time between them as one more step, so
// every slow second before the bind has a name. A nil clock times nothing.
type preEdgeClock struct {
	now  func() time.Time
	mu   sync.Mutex
	done []edge.PreBindStep
}

// agentPreEdge is the agent process's clock.
var agentPreEdge = &preEdgeClock{}

func (c *preEdgeClock) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// step starts timing the step name and returns the func that ends it.
func (c *preEdgeClock) step(name string) func() {
	if c == nil {
		return func() {}
	}
	began := c.clock()
	return func() {
		took := c.clock().Sub(began)
		c.mu.Lock()
		c.done = append(c.done, edge.PreBindStep{Name: "agent " + name, Took: took})
		c.mu.Unlock()
	}
}

// steps is every ended step, then "agent other setup": the rest of the time
// from start (the agent's start) to now (the edge's), when there is any.
func (c *preEdgeClock) steps(start, now time.Time) []edge.PreBindStep {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	out := append([]edge.PreBindStep(nil), c.done...)
	c.mu.Unlock()
	rest := now.Sub(start)
	for _, s := range out {
		rest -= s.Took
	}
	if rest > 0 {
		out = append(out, edge.PreBindStep{Name: "agent other setup", Took: rest})
	}
	return out
}
