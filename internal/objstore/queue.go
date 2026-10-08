// The scan queue: apps/<acct>/<app>/scan-queue/<id>.json, one object per item.
//
// ONE OBJECT PER ITEM, not one queue object. A shared queue object would put
// every enqueue in a compare-and-swap race with every other, and losing that
// race would be the normal case rather than the exception — the same problem
// the sidecar design avoided by having a single writer. Distinct keys never
// collide, so an enqueue needs no coordination at all.
//
// UNDER THE APP'S PREFIX, so PurgeApp removes the items with everything else
// and the name-claim gate can see them. A top-level scan-queue/<acct>/<app>/
// would be found by one listing instead of an index — but PurgeApp lists only
// the app prefix, and the claim gate never looks outside it, so items would
// survive app deletion invisibly. The index below is the price of keeping them
// where deletion can find them.
//
// The walk lives here and the goroutine lives in console, mirroring how
// RunSweep and scanPass already divide: objstore knows what to do to a bucket,
// console knows when.
package objstore

import (
	"context"
	"crypto/rand"
	"encoding/base32"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"sort"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// QueueSchema is pinned; an unknown schema refuses.
const QueueSchema = 1

// QueueTTL is how long an item may sit before it is dropped rather than
// scanned. One sweep cycle: after that the ordinary sweep has had its chance
// to reach the object, and a stale on-demand answer is worth less than none.
const QueueTTL = 24 * time.Hour

// QueueItem is one app's request that a named object be scanned soon.
type QueueItem struct {
	Schema int       `json:"schema"`
	Key    string    `json:"key"`
	At     time.Time `json:"at"`
	By     string    `json:"by"`
	// CallbackPath is the app's own path to POST the result to, validated at
	// the door. Never a host: the platform knows where the app lives, and a
	// caller-supplied host would be an SSRF against the console.
	CallbackPath string `json:"callback_path,omitempty"`
}

// AppRef names one app, for the index.
type AppRef struct{ Account, App string }

// queueIDEncoding is lowercase base32-HEX without padding.
//
// The hex alphabet, not the standard one, and the difference is the whole
// point: base32's usual alphabet puts the digits 2-7 at values 26-31, ABOVE
// the letters, while in ASCII digits sort BELOW them. Encoded ids would then
// not sort in the same order as the timestamps they encode, and a prefix
// listing would stop being the queue in order. base32-hex is monotonic —
// 0-9 then a-v, in both value and byte order.
var queueIDEncoding = base32.NewEncoding("0123456789abcdefghijklmnopqrstuv").WithPadding(base32.NoPadding)

// NewQueueID is a time-ordered id: milliseconds big-endian, then randomness.
//
// Hand-rolled because there is no ULID in this repo and adding a dependency is
// a decision, not a default. The properties that matter are that ids sort by
// time — so a prefix listing IS the queue in order — and that two enqueues in
// the same millisecond do not collide.
func NewQueueID(now time.Time) string {
	var b [16]byte
	binary.BigEndian.PutUint64(b[:8], uint64(now.UnixMilli()))
	if _, err := rand.Read(b[8:]); err != nil {
		// crypto/rand does not fail in practice; if it ever did, a
		// time-only id still sorts correctly and merely risks a collision
		// that the create-only write would catch.
		binary.BigEndian.PutUint64(b[8:], uint64(now.UnixNano()))
	}
	return queueIDEncoding.EncodeToString(b[:])
}

// QueuePrefix is where one app's items live.
func QueuePrefix(acct, app string) string {
	return release.AppPrefix(acct, app) + "scan-queue/"
}

// QueueKey is one item's object key.
func QueueKey(acct, app, id string) string { return QueuePrefix(acct, app) + id + ".json" }

// ---- the index --------------------------------------------------------------

// QueueIndex remembers which apps have work, so the drain lists only those
// prefixes instead of walking every app on the deployment every tick.
//
// SOFT STATE, deliberately. Losing it costs latency, never items: the boot
// rebuild finds anything stranded, and the ordinary sweep still reaches every
// object on its own cycle. What it must never do is claim an app is empty when
// it is not, which is what the generation counter below is for.
type QueueIndex struct {
	mu  sync.Mutex
	gen map[AppRef]uint64
}

func NewQueueIndex() *QueueIndex { return &QueueIndex{gen: map[AppRef]uint64{}} }

// Bump marks an app as having work. Called AFTER the item object is written:
// an index entry pointing at nothing is harmless, an item nothing points at is
// stranded until the next boot.
func (i *QueueIndex) Bump(ref AppRef) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.gen == nil {
		i.gen = map[AppRef]uint64{}
	}
	i.gen[ref]++
}

// Observe reads the generation a drain is about to work against.
func (i *QueueIndex) Observe(ref AppRef) uint64 {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.gen[ref]
}

// Release drops an app's entry, and reports whether it did.
//
// TWO CONDITIONS, and the second is the one an earlier draft of this design
// got wrong. The generation must be unchanged — no enqueue landed while we
// worked — AND the listing must have come back empty. Generation alone is not
// enough: the drain caps how many items it handles per tick, so on a flooded
// app it deliberately leaves items behind with no enqueue to bump anything,
// and releasing there would delete the entry pointing at them.
func (i *QueueIndex) Release(ref AppRef, observed uint64, listedEmpty bool) bool {
	if !listedEmpty {
		return false
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.gen[ref] != observed {
		return false
	}
	delete(i.gen, ref)
	return true
}

// Apps lists the apps with work, for the drain's round-robin.
func (i *QueueIndex) Apps() []AppRef {
	i.mu.Lock()
	defer i.mu.Unlock()
	out := make([]AppRef, 0, len(i.gen))
	for ref := range i.gen {
		out = append(out, ref)
	}
	sort.Slice(out, func(a, b int) bool {
		if out[a].Account != out[b].Account {
			return out[a].Account < out[b].Account
		}
		return out[a].App < out[b].App
	})
	return out
}

// Len is how many apps have work — the deployment-wide queue depth surface.
func (i *QueueIndex) Len() int {
	i.mu.Lock()
	defer i.mu.Unlock()
	return len(i.gen)
}

// ---- enqueue ----------------------------------------------------------------

// Enqueue writes one item and then marks the app.
//
// ORDER MATTERS: the object first, the index second. A crash between the two
// strands that item until the next boot rebuild, which is recoverable. The
// other order would mark an app whose item was never written, and a caller
// answered 202 in between would stop retrying an item nothing points at.
//
// ENQUEUE OWNS THE TIMESTAMP, which is why now is a parameter and At is not a
// field the caller fills in. The id is derived from At and the TTL is measured
// from it, so a door that forgot to stamp it would mint an id sorting at year
// one and an item the very next drain discards as expired — a 202 that means
// nothing. One writer, one clock.
func claimRawEnqueue(ctx context.Context, s release.Store, idx *QueueIndex, acct, app string, item *QueueItem, now time.Time) (string, error) {
	item.Schema = QueueSchema
	item.At = now.UTC()
	body, err := json.MarshalIndent(item, "", "  ")
	if err != nil {
		return "", err
	}
	id := NewQueueID(item.At)
	if _, err := s.Put(ctx, QueueKey(acct, app, id), append(body, '\n'), ""); err != nil {
		return "", fmt.Errorf("objstore: enqueue %s/%s: %w", acct, app, err)
	}
	idx.Bump(AppRef{Account: acct, App: app})
	return id, nil
}

// ---- draining ---------------------------------------------------------------

// Drained is one item's outcome, everything console needs and nothing it does
// not: the long-poll wake, the callback body, and the per-tick meter fold.
type Drained struct {
	Key, Version, ETag string
	Verdict            Verdict
	// Recorded is whether the verdict reached the object itself. When false
	// the caller has written a result object instead, and the app must be told
	// so — an infected object with Recorded false is NOT covered by the
	// enforcement deny, because the deny matches on a tag that is not there.
	Recorded bool
	// Scanned is whether the engine actually ran, as against the verdict being
	// read back from an existing tag. The meter counts on-demand work; an
	// answer the sweep already paid for is not the tenant's to be charged.
	Scanned   bool
	Size      int64
	Engine    string
	Signature string
	// CallbackPaths is EVERY path that asked about this key in this page, not
	// one. The drain dedupes by object key so the engine reads an object once,
	// and an earlier draft deleted the duplicate items along with their
	// callbacks: two requests for the same key with different paths returned
	// two 202s and delivered one callback. Deduplicate the WORK, never the
	// promises made about it.
	CallbackPaths []string
}

// ErrQueueNotPermitted is a queue that must not be drained: the record is
// gone, the app is in the trash, or the consent chain no longer holds. The
// caller deletes the items rather than retrying them.
var ErrQueueNotPermitted = errors.New("objstore: this store may not be scanned")

// ErrNoEngine is a drain asked to run with no scanner behind it.
var ErrNoEngine = errors.New("objstore: no scanning engine")

// DrainApp scans up to cap of one app's queued items.
//
// It owns Observe and Release. Console cannot: Observe must happen BEFORE the
// listing, and that ordering is exactly what the generation counter protects —
// a caller that could get it wrong would be a caller that eventually does.
func claimRawDrainApp(ctx context.Context, s release.Store, sc Scanner, idx *QueueIndex,
	acct, app string, cap int, now time.Time) (done []Drained, listedEmpty bool, err error) {

	// In words rather than as a nil dereference, the way RunSweep refuses
	// (sweep.go). The console gates its goroutine on a wired engine, but a
	// package that dereferences whatever it is handed is one call site away
	// from taking the control plane down.
	if sc == nil {
		return nil, false, ErrNoEngine
	}
	ref := AppRef{Account: acct, App: app}
	observed := idx.Observe(ref)

	keys, err := listQueue(ctx, s, acct, app, cap)
	if err != nil {
		return nil, false, err
	}
	listedEmpty = len(keys) == 0
	defer func() {
		if err == nil {
			idx.Release(ref, observed, listedEmpty)
		}
	}()
	if listedEmpty {
		return nil, true, nil
	}

	// The consent chain, re-checked here and not only at the door: the record
	// can change between enqueue and drain, and THIS is where bytes are read.
	rec, permitted, err := queuePermitted(ctx, s, acct, app)
	if err != nil {
		return nil, false, err
	}
	if !permitted {
		// Not a retry — none of these can change back in a way that makes the
		// items useful. Drop them and say so.
		for _, k := range keys {
			if derr := s.Delete(ctx, k); derr != nil && !errors.Is(derr, os.ErrNotExist) {
				return nil, false, derr
			}
		}
		// And the fallback results with them. A result object is a verdict no
		// door may answer from once the app may not be scanned, and it is the
		// worse orphan of the two: a stranded queue item is drained next tick,
		// while a stranded result is found by nothing, blocks the app-name
		// claim gate, and resurrects a deleted app on the next boot.
		if derr := DeleteScanResults(ctx, s, acct, app); derr != nil {
			return nil, false, derr
		}
		return nil, false, ErrQueueNotPermitted
	}

	engine, signature, err := sc.Provenance(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("%w (%s/%s): %v", ErrEngineUnreachable, acct, app, err)
	}
	if rec.Scanning.Enabled.Engine != engine {
		return nil, false, fmt.Errorf("%w (%s/%s): record says %q, configured engine is %q",
			ErrEngineDrift, acct, app, rec.Scanning.Enabled.Engine, engine)
	}

	bucket := rec.Provisioned.Bucket
	groups, err := groupQueue(ctx, s, keys, now)
	if err != nil {
		return nil, false, err
	}
	for _, g := range groups {
		out, derr := drainOne(ctx, s, sc, acct, app, bucket, engine, signature, g)
		if errors.Is(derr, ErrObjectGone) {
			if delErr := deleteQueueItems(ctx, s, g.queueKeys); delErr != nil {
				return done, false, delErr
			}
			continue
		}
		if derr != nil {
			// An engine failure is about the ENGINE, not this item. Keep the
			// item and the index entry, and let the next tick retry.
			return done, false, derr
		}
		if delErr := deleteQueueItems(ctx, s, g.queueKeys); delErr != nil {
			return done, false, delErr
		}
		done = append(done, out)
	}
	// A page that was fully consumed may still have more behind it.
	listedEmpty = false
	return done, listedEmpty, nil
}

// scanGroup is every queued request in this page that asks about ONE object
// key: the object is read once, and every request that asked gets its answer.
type scanGroup struct {
	key string
	// queueKeys is every item object standing for this key, all deleted
	// together once the group has an outcome.
	queueKeys []string
	// callbackPaths is one entry per DISTINCT path that asked. Empty when
	// every request was long-poll only.
	callbackPaths []string
}

// groupQueue reads a listed page into scan groups, deleting what can never be
// acted on and KEEPING what a later tick might still read.
//
// The distinction is §7.5's, and getting it wrong loses a tenant's request for
// good: deletion is driven by ABSENCE and by content that no tick will ever
// parse, never by a store error. An earlier draft deleted on any read failure,
// so one transient 500 on a GET discarded an accepted request silently.
func groupQueue(ctx context.Context, s release.Store, keys []string, now time.Time) ([]*scanGroup, error) {
	var groups []*scanGroup
	byKey := map[string]*scanGroup{}
	for _, qk := range keys {
		item, err := readQueueItem(ctx, s, qk)
		switch {
		case errors.Is(err, os.ErrNotExist):
			continue // already gone; nothing to delete and nothing to do
		case errors.Is(err, errQueueItemUnreadable):
			// Unparseable, or a schema this build does not know. No tick will
			// ever read it, and leaving it would hold the app's index entry
			// open forever.
			if derr := s.Delete(ctx, qk); derr != nil && !errors.Is(derr, os.ErrNotExist) {
				return nil, derr
			}
			continue
		case err != nil:
			// A STORE error. Reversible: keep the item, keep the entry, and
			// let the next tick have it. The rest of the page still drains —
			// one bad round trip is not a reason to stall an app's queue.
			log.Printf("objstore: scan queue: read %s: %v", qk, err)
			continue
		}
		if now.Sub(item.At) > QueueTTL {
			if derr := s.Delete(ctx, qk); derr != nil && !errors.Is(derr, os.ErrNotExist) {
				return nil, derr
			}
			continue
		}
		g := byKey[item.Key]
		if g == nil {
			g = &scanGroup{key: item.Key}
			byKey[item.Key] = g
			groups = append(groups, g)
		}
		g.queueKeys = append(g.queueKeys, qk)
		if item.CallbackPath != "" && !containsString(g.callbackPaths, item.CallbackPath) {
			g.callbackPaths = append(g.callbackPaths, item.CallbackPath)
		}
	}
	return groups, nil
}

func containsString(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func deleteQueueItems(ctx context.Context, s release.Store, keys []string) error {
	for _, k := range keys {
		if err := s.Delete(ctx, k); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

// drainOne scans a single object and records the outcome wherever it can go.
func drainOne(ctx context.Context, s release.Store, sc Scanner, acct, app, bucket, engine, signature string,
	g *scanGroup) (Drained, error) {

	verdict, obj, err := sc.Status(ctx, bucket, g.key)
	if err != nil {
		return Drained{}, err
	}
	out := Drained{
		Key: g.key, Version: obj.Version(), ETag: obj.ETag, Size: obj.Size,
		Engine: engine, Signature: signature, CallbackPaths: g.callbackPaths,
	}

	// The drain applies the re-issue rule ITSELF: denied and failed are
	// transient, and answering an on-demand request from such a tag forever
	// would make this path strictly less able than the hourly sweep it exists
	// to improve on.
	needsScan := verdict == VerdictUnknown || verdict == VerdictFailed || verdict == VerdictDenied
	if !needsScan {
		// The object carries this verdict, at this version, right now.
		out.Verdict, out.Recorded = verdict, true
		return out, nil
	}
	if obj == (ScanObject{}) {
		// HeadObject itself was denied, so there is no version and no size to
		// scan with — and NOTHING WAS RECORDED. Saying recorded here would put
		// "denied" in a callback beside a claim that the object carries it,
		// when the console never even saw a tag; the enforcement deny matches
		// on a tag that is not there, and the app would be told a durable
		// answer exists that no door can produce.
		out.Verdict, out.Recorded = verdict, false
		return out, nil
	}

	v, recorded, err := sc.Scan(ctx, bucket, g.key, obj.Version(), obj.Size)
	if err != nil {
		return Drained{}, err
	}
	out.Verdict, out.Recorded, out.Scanned = v, recorded, true

	if recorded {
		// A real verdict is on the object now, so any fallback must go.
		if err := DeleteScanResult(ctx, s, acct, app, g.key); err != nil {
			return Drained{}, err
		}
		return out, nil
	}

	// The verdict could not be written to the object. Re-read the record
	// first: the writeSidecar race applies, and a result object stranded under
	// a purged prefix is found by nothing and resurrects the app.
	if _, permitted, err := queuePermitted(ctx, s, acct, app); err != nil || !permitted {
		return out, err
	}
	if err := WriteScanResult(ctx, s, acct, app, &ScanResult{
		Key: g.key, Verdict: string(v), Version: obj.Version(),
		Engine: engine, Signature: signature, At: time.Now().UTC(),
	}); err != nil {
		return Drained{}, err
	}
	return out, nil
}

// queuePermitted is the consent chain, in one place so the door and the drain
// cannot answer it differently.
func queuePermitted(ctx context.Context, s release.Store, acct, app string) (*Record, bool, error) {
	rec, _, err := Get(ctx, s, acct, app)
	if err != nil {
		return nil, false, err
	}
	if rec == nil || rec.Provisioned == nil {
		return nil, false, nil
	}
	tomb, err := release.ReadAppTombstone(ctx, s, acct, app)
	if err != nil {
		return nil, false, err
	}
	if tomb != nil {
		return nil, false, nil
	}
	if rec.Scanning == nil || rec.Scanning.Requested == nil ||
		rec.Scanning.Requested.Encrypted || rec.Scanning.Enabled == nil {
		return nil, false, nil
	}
	on, err := release.AntivirusEnabled(ctx, s)
	if err != nil {
		return nil, false, err
	}
	if !on {
		// Reversible: the caller KEEPS the items. Distinguished from the
		// refusals above by the record still being intact.
		return rec, false, ErrScanningDisabled
	}
	return rec, true, nil
}

func listQueue(ctx context.Context, s release.Store, acct, app string, cap int) ([]string, error) {
	prefix := QueuePrefix(acct, app)
	if pl, ok := s.(release.PageLister); ok {
		return pl.ListPage(ctx, prefix, "", cap)
	}
	// A store that cannot page still works, just less cheaply — the same
	// degradation storagePass accepts for SizeLister.
	keys, err := s.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	sort.Strings(keys)
	if cap > 0 && len(keys) > cap {
		keys = keys[:cap]
	}
	return keys, nil
}

// errQueueItemUnreadable marks an item whose BYTES are the problem — bad JSON,
// or a schema this build does not know. It is the one read failure that is
// permanent, and the drain deletes on it; every other read failure is the
// store having a bad moment and the item stays. Wrapped rather than compared
// so the caller can tell the two apart with errors.Is and nothing else.
var errQueueItemUnreadable = errors.New("objstore: unreadable queue item")

func readQueueItem(ctx context.Context, s release.Store, key string) (*QueueItem, error) {
	raw, _, err := s.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	var item QueueItem
	if err := json.Unmarshal(raw, &item); err != nil {
		return nil, fmt.Errorf("%w %s: %v", errQueueItemUnreadable, key, err)
	}
	if item.Schema != QueueSchema {
		return nil, fmt.Errorf("%w %s: schema %d is not %d", errQueueItemUnreadable, key, item.Schema, QueueSchema)
	}
	return &item, nil
}
func DrainApp(ctx context.Context, s release.Store, sc Scanner, idx *QueueIndex, acct, app string, cap int, now time.Time) (claimResult0 []Drained, claimResult1 bool, claimResult2 error) {
	claimResult2 = release.WithAppMutation(ctx, s, acct, app, "objstore.DrainApp", func(claimContext context.Context) error {
		claimResult0, claimResult1, claimResult2 = claimRawDrainApp(claimContext, s, sc, idx, acct, app, cap, now)
		return claimResult2
	})
	return
}
func Enqueue(ctx context.Context, s release.Store, idx *QueueIndex, acct, app string, item *QueueItem, now time.Time) (claimResult0 string, claimResult1 error) {
	claimResult1 = release.WithAppMutation(ctx, s, acct, app, "objstore.Enqueue", func(claimContext context.Context) error {
		claimResult0, claimResult1 = claimRawEnqueue(claimContext, s, idx, acct, app, item, now)
		return claimResult1
	})
	return
}
