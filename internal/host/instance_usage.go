package host

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/usage"
)

// instanceHorizon is the drop horizon (spec §5 point 4): no write or retry
// is started for a bucket whose hour began more than this long before the
// tick. A bucket whose hour began exactly this long before is still written.
const instanceHorizon = 24 * time.Hour

// instanceBatch is one drain's per-instance counts, grouped by the object
// they go to. owes shrinks as each object's part is written or dropped.
type instanceBatch struct {
	id   string
	owes map[string]map[usage.InstanceBucket]usage.InstanceCount // object key -> buckets
}

// instanceFlusher writes the per-instance meter's drains into their dated
// objects (usage/instances/<box>/<date>/<account>/<app>.json), each batch
// into each object at most once and, while it is queued, at least once
// (spec §5). It keeps the batches not yet fully written in drain order; a
// later batch is never written to an object while an earlier one still owes
// it, so the object's applied[writer] always names the newest batch this
// writer merged there. Add and Flush run on the usage loop's goroutine only;
// DroppedBytes may be read from any goroutine.
type instanceFlusher struct {
	box     string
	writer  string // this process's writer id, 16 hex characters
	now     func() time.Time
	rnd     io.Reader
	queue   []*instanceBatch
	dropped atomic.Int64

	// Test seams, nil in production: onAttempt sees each part before its
	// write starts; onDrop sees each bucket the horizon drops.
	onAttempt func(key string, buckets map[usage.InstanceBucket]usage.InstanceCount)
	onDrop    func(key string, b usage.InstanceBucket, c usage.InstanceCount)
}

// newInstanceFlusher draws the writer id from rnd (crypto/rand in
// production).
func newInstanceFlusher(box string, now func() time.Time, rnd io.Reader) *instanceFlusher {
	f := &instanceFlusher{box: box, now: now, rnd: rnd}
	f.writer = f.newID()
	return f
}

// newID is 16 hex characters from rnd. Should rnd fail, the clock's
// nanoseconds stand in: still distinct between this process's batches and
// between processes in practice, which is all an id is for.
func (f *instanceFlusher) newID() string {
	var b [8]byte
	if _, err := io.ReadFull(f.rnd, b[:]); err != nil {
		log.Printf("agent: instance usage: random id: %v (using the clock)", err)
		return fmt.Sprintf("%016x", uint64(f.now().UnixNano()))
	}
	return hex.EncodeToString(b[:])
}

// Add queues counts as one new batch, grouped by object key. Buckets whose
// account or app cannot make a safe key are dropped here, logged and
// counted in DroppedBytes: no retry could ever write them. Empty counts
// queue nothing.
func (f *instanceFlusher) Add(counts map[usage.InstanceBucket]usage.InstanceCount) {
	if len(counts) == 0 {
		return
	}
	owes := map[string]map[usage.InstanceBucket]usage.InstanceCount{}
	for b, c := range counts {
		key, err := usage.InstanceDayKey(f.box, usage.HourDate(b.Hour), b.Account, b.App)
		if err != nil {
			f.dropped.Add(c.BytesOut)
			unsafeInstanceKey(b.Account, b.App, err)
			continue
		}
		if owes[key] == nil {
			owes[key] = map[usage.InstanceBucket]usage.InstanceCount{}
		}
		owes[key][b] = c
	}
	if len(owes) == 0 {
		return
	}
	f.queue = append(f.queue, &instanceBatch{id: f.newID(), owes: owes})
}

// Flush works the queue once, oldest batch first (spec §5). A part past the
// horizon is dropped; a part whose write fails stays owed and blocks every
// later batch's part for the same object until the next tick. Batches that
// owe nothing leave the queue.
func (f *instanceFlusher) Flush(ctx context.Context, s release.Store) {
	cutoff := f.now().Add(-instanceHorizon)
	blocked := map[string]bool{}
	for _, batch := range f.queue {
		keys := make([]string, 0, len(batch.owes))
		for k := range batch.owes {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, key := range keys {
			buckets := batch.owes[key]
			f.dropPastHorizon(key, buckets, cutoff)
			if len(buckets) == 0 {
				delete(batch.owes, key)
				continue
			}
			if blocked[key] {
				continue
			}
			if err := f.writePart(ctx, s, key, batch.id, buckets); err != nil {
				blocked[key] = true
				log.Printf("agent: instance usage: %s batch %s: %v (kept for the next tick)", key, batch.id, err)
				continue
			}
			delete(batch.owes, key)
		}
	}
	f.queue = slices.DeleteFunc(f.queue, func(b *instanceBatch) bool { return len(b.owes) == 0 })
}

// dropPastHorizon removes, from one part, every bucket whose hour began
// before cutoff, logging and counting its bytes. The comparison is at the
// clock's full precision: a bucket 24 h and 1 ns old is dropped.
func (f *instanceFlusher) dropPastHorizon(key string, buckets map[usage.InstanceBucket]usage.InstanceCount, cutoff time.Time) {
	var n int64
	for b, c := range buckets {
		if !instanceHourStart(b.Hour).Before(cutoff) {
			continue
		}
		n += c.BytesOut
		delete(buckets, b)
		if f.onDrop != nil {
			f.onDrop(key, b, c)
		}
	}
	if n > 0 {
		f.dropped.Add(n)
		log.Printf("agent: instance usage: dropped %d bytes for %s, past the 24h horizon", n, key)
	}
}

// writePart merges one batch's part into its object: read, skip when this
// writer's marker already names the batch (a write that landed but whose
// answer was lost), otherwise merge and Put conditional on the etag read,
// create-only when absent. Up to three attempts on a lost race; any other
// error is returned and the part stays owed.
func (f *instanceFlusher) writePart(ctx context.Context, s release.Store, key, batch string, buckets map[usage.InstanceBucket]usage.InstanceCount) error {
	if f.onAttempt != nil {
		f.onAttempt(key, buckets)
	}
	counts := map[string]usage.InstanceCount{}
	for b, c := range buckets {
		cur := counts[b.Instance]
		cur.Add(c)
		counts[b.Instance] = cur
	}
	for attempt := 0; attempt < 3; attempt++ {
		raw, etag, err := s.Get(ctx, key)
		var day usage.InstanceDay
		switch {
		case err == nil:
			if day, err = usage.DecodeInstanceDay(key, raw); err != nil {
				return err
			}
		case errors.Is(err, os.ErrNotExist):
			box, date, account, app, ok := usage.ParseInstanceDayKey(key)
			if !ok {
				return fmt.Errorf("%w: %s", usage.ErrInstanceKey, key)
			}
			day = usage.InstanceDay{V: 1, Box: box, Date: date, Account: account, App: app}
			etag = "" // create-only Put
		default:
			return err
		}
		if day.Applied[f.writer] == batch {
			return nil
		}
		day.Merge(f.writer, batch, counts)
		out, err := json.Marshal(day)
		if err != nil {
			return err
		}
		if _, err := s.Put(ctx, key, out, etag); err == nil {
			return nil
		} else if !errors.Is(err, release.ErrCASConflict) {
			return err
		}
	}
	return errors.New("lost the write race three times")
}

// DroppedBytes is the bytes dropped since start: buckets past the horizon
// and buckets with no safe key.
func (f *instanceFlusher) DroppedBytes() int64 { return f.dropped.Load() }

// Pending is how many batches are queued.
func (f *instanceFlusher) Pending() int { return len(f.queue) }

// instanceHourStart is when a Unix hour began.
func instanceHourStart(hour int64) time.Time { return time.Unix(hour*3600, 0) }

// unsafeInstanceSeen holds the (account, app) pairs unsafeInstanceKey has
// logged, so a bad name shared by thousands of instances logs once per
// process, not once per bucket per drain (the unshippable precedent).
var unsafeInstanceSeen sync.Map // [2]string{account, app} -> true

// unsafeInstanceKey logs, once per process for each (account, app), that its
// buckets have no safe object key and are dropped. Their bytes are counted
// by the caller on every drain.
func unsafeInstanceKey(account, app string, err error) {
	if _, dup := unsafeInstanceSeen.LoadOrStore([2]string{account, app}, true); dup {
		return
	}
	log.Printf("agent: instance usage: dropping counts for account %q app %q, counted in instance_usage_dropped_bytes (logged once): %v", account, app, err)
}

// instanceUsageOff is the box switch: CARLOS_INSTANCE_USAGE=off stops the
// per-instance family on this box.
func instanceUsageOff(getenv func(string) string) bool {
	return getenv("CARLOS_INSTANCE_USAGE") == "off"
}

// newUsageMeter is the box's usage meter with the box switch applied: off,
// the meter keeps no per-instance counts and the usage loop arms no
// flusher. It reports whether the family is off.
func newUsageMeter(getenv func(string) string) (*edge.UsageMeter, bool) {
	m := edge.NewUsageMeter()
	off := instanceUsageOff(getenv)
	if off {
		m.DisableInstances()
		log.Printf("agent: instance usage off (CARLOS_INSTANCE_USAGE=off)")
	}
	return m, off
}

// activeInstanceFlusher is the usage loop's flusher, for the status tick's
// dropped-bytes count. nil until the loop arms one, and while switched off.
var activeInstanceFlusher atomic.Pointer[instanceFlusher]

// instanceUsageDroppedBytes is the running flusher's DroppedBytes, or 0.
func instanceUsageDroppedBytes() int64 {
	if fl := activeInstanceFlusher.Load(); fl != nil {
		return fl.DroppedBytes()
	}
	return 0
}
