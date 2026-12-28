package lease

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/benbjohnson/litestream"
	lss3 "github.com/benbjohnson/litestream/s3"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/replicagen"
)

// HALockError is the legacy acquire's answer for an HA-format lock (a
// release marker, or an owner with ;ha=1), or for any lock carrying a
// carlos_ field this binary does not know (View.Unknown, a later
// release's lock): nothing was written, whatever the caller believed about
// the host. The caller takes the HA acquire instead and treats the host as
// HA from then on; that acquire refuses an unknown field too
// (hafresh.ReasonUnknownField). View is the lock as it was classified.
type HALockError struct{ View hafresh.View }

func (e *HALockError) Error() string {
	if len(e.View.Unknown) > 0 {
		return fmt.Sprintf("lease: the lock carries fields this release does not know (%s; owner %q); the legacy acquire wrote nothing", strings.Join(e.View.Unknown, ", "), e.View.Lock.Owner)
	}
	return fmt.Sprintf("lease: the lock is HA-format (owner %q); the legacy acquire wrote nothing", e.View.Lock.Owner)
}

// errLockContended is classifyAndTake's answer when every round's
// conditional write lost to another writer.
var errLockContended = errors.New("lease: the lock changed under every conditional write")

// takeRounds bounds classifyAndTake: a read, a decision and a conditional
// write, again after each lost condition.
const takeRounds = 3

// takeLegacy is the legacy acquire's read of a lock createLease found
// present, in place of litestream's AcquireLease (which decodes an HA lock
// leniently and would take an expired one):
//
//   - an HA-format lock, or one carrying a carlos_ field this binary does
//     not know: *HALockError, nothing written;
//   - unexpired, written by this box under an earlier kernel boot
//     (hafresh.PreviousBoot): taken at once, as an expired one is (#451);
//   - unexpired otherwise (leaseFree is false): *HeldError, nothing written;
//   - expired, or gone again since createLease: the next generation under
//     this leaser's owner, conditional on the exact ETag classified
//     (If-None-Match: * when it was gone).
//
// A lost condition re-reads and reclassifies, at most takeRounds times.
//
// self is the box the take is for (AcquireAs; CurrentSelf in production):
// only a lock it wrote under an earlier boot is taken before its expiry.
func takeLegacy(ctx context.Context, client lss3.S3API, l *lss3.Leaser, self hafresh.Self) (*litestream.Lease, error) {
	key := lss3.DefaultLeasePath
	if l.Path != "" {
		key = l.Path + "/" + lss3.DefaultLeasePath
	}
	// The legacy acquire never switches generations on, and it refuses
	// every generations lock (HA-format) before a take could keep it.
	lease, _, _, _, err := classifyAndTake(ctx, client, l.Bucket, key, l.Owner, l.TTL, AcquireOptions{}, nil, nil, func(v hafresh.View) error {
		if v.Absent {
			return nil
		}
		if v.HAOn() || len(v.Unknown) > 0 {
			return &HALockError{View: v}
		}
		if !leaseFree(v.Lock.ExpiresAt, time.Now()) {
			if o, ok := hafresh.ParseOwner(v.Lock.Owner); ok && hafresh.PreviousBoot(o, self) {
				log.Printf("lease: taking %s from this box's previous boot (%s -> %s); the lock would have expired at %s",
					key, o.Boot, self.Boot, v.Lock.ExpiresAt.UTC().Format(time.RFC3339))
				return nil
			}
			return &HeldError{Owner: v.Lock.Owner, ExpiresAt: v.Lock.ExpiresAt}
		}
		return nil
	})
	return lease, err
}

// classifyAndTake is the one loop both acquires run (I1): read the lock
// with its ETag, let decide classify that exact view, and write the next
// lease conditional on it: If-None-Match: * on an absent lock, If-Match
// on the classified ETag otherwise. decide returns nil to take the lock,
// or the error to stop with (nothing is written then). A lost condition
// (412, 409, or the classified lock gone) goes back to the read, at most
// takeRounds times.
//
// A write can land and its answer be lost: the SDK then sends it again and
// is refused by the lock the first one wrote, or the attempt ends with no
// answer at all (#2178). So a lock read back after a write that failed is
// compared with exactly what that write sent, and one that is equal byte
// for byte is that write's: its owner names this process and its expiry is
// that send's own instant. It won, and its deadline still counts from its
// send. Every write over the lock last read stays known, since any of them
// can still arrive while that lock stands. When classifyAndTake returns an
// error with such writes, they are handed to doubt (nil: to nobody). A read
// that settles nothing never makes a lease.
//
// The written lease is generation 1 on an absent lock and the classified
// generation plus one otherwise, owned by owner, expiring ttl after the
// write was sent. started is when the winning write was sent: the safe
// deadline counts from it, never from its acknowledgement.
//
// Storage generations (spec §9) are sticky, and decided in each round from
// the view that round classified: the written lock carries
// carlos_generation, replicagen.Name of its own generation, when that view
// is a generations lock (View.Generations) or opts, the box's switch, asks
// for one over it (AcquireOptions). Otherwise the write is today's.
// genName is the winning write's carlos_generation, "" for none.
//
// A generations lock's write also carries its take's bound as
// carlos_min_txid (lockBound: the round's view's TakeBound), so the bound
// a clean release set survives a holder that dies at any point before its
// switch: the next take over that held lock reads it there. clock, when
// not nil, records the winning write's Date (the holder's store clock).
func classifyAndTake(ctx context.Context, client lss3.S3API, bucket, key, owner string, ttl time.Duration, opts AcquireOptions, clock *storeClock, doubt func([]sentTake), decide func(hafresh.View) error) (lease *litestream.Lease, genName string, view hafresh.View, started time.Time, err error) {
	var open []sentTake // the writes over the lock last read that failed and may land
	// wrote is the one of them that wrote body; it forgets them all when now,
	// the lock read, says that none can land any more.
	wrote := func(now hafresh.View, body []byte) (w sentTake, ok bool) {
		if len(open) == 0 {
			return w, false
		}
		if i := slices.IndexFunc(open, func(s sentTake) bool { return bytes.Equal(body, s.body) }); i >= 0 {
			w, ok = open[i], true
		}
		if !sameLock(now, open[0].view) {
			open = nil // their condition can never hold again
		}
		return w, ok
	}
	won := func(w sentTake, etag string, seen *storeClock) (*litestream.Lease, string, hafresh.View, time.Time, error) {
		w.lease.ETag = etag
		if clock != nil {
			clock.adopt(seen)
		}
		log.Printf("lease: %s: the answer to the take was lost; read back, the lock is the one it wrote", key)
		return w.lease, w.genName, w.view, w.started, nil
	}
	defer func() {
		if err != nil && len(open) > 0 && doubt != nil {
			doubt(open)
		}
	}()
	for round := 0; round < takeRounds; round++ {
		var seen storeClock
		var body []byte
		view, body, err = readLockBody(ctx, client, bucket, key, &seen)
		if err != nil {
			return nil, "", view, time.Time{}, err
		}
		if w, ok := wrote(view, body); ok {
			return won(w, view.ETag, &seen)
		}
		// A take of this process that landed after the acquire settled what
		// it owed: nothing runs under it, so no decision is made over it,
		// by decide or by the caller's own check in it. It is released, and
		// the lock read again.
		if e := pendingFor(bucket, key); e != nil && e.o.markerOver(body) != nil {
			if err := settle(ctx, e); err != nil {
				return nil, "", view, time.Time{}, fmt.Errorf("settle the owed release first: %w", err)
			}
			continue
		}
		if err := decide(view); err != nil {
			return nil, "", view, time.Time{}, err
		}
		next := &litestream.Lease{Generation: 1, Owner: owner}
		if !view.Absent {
			next.Generation = view.Lock.Generation + 1
		}
		genName = ""
		if opts.generations(view) {
			genName = replicagen.Name(next.Generation)
		}
		started = time.Now()
		next.ExpiresAt = started.Add(ttl)
		sent, err := marshalLock(next, genName, lockBound(view, genName))
		if err != nil {
			return nil, "", view, time.Time{}, err
		}
		etag, err := putLockBody(ctx, client, bucket, key, sent, view, clock)
		if err != nil {
			open = append(open, sentTake{lease: next, genName: genName, view: view, started: started, body: sent})
			if preconditionFailed(err) || (!view.Absent && lockAbsent(err)) {
				continue
			}
			if ctx.Err() == nil {
				var seen storeClock
				now, body, rerr := readLockBody(ctx, client, bucket, key, &seen)
				if rerr == nil {
					if w, ok := wrote(now, body); ok {
						return won(w, now.ETag, &seen)
					}
				}
			}
			return nil, "", view, time.Time{}, err
		}
		next.ETag = etag
		return next, genName, view, started, nil
	}
	return nil, "", view, time.Time{}, fmt.Errorf("%w (%d rounds)", errLockContended, takeRounds)
}

// sentTake is one conditional write of a take: what it wrote (body, and
// the lease and carlos_generation in it), over which view, and when it was
// sent.
type sentTake struct {
	lease   *litestream.Lease
	genName string
	view    hafresh.View
	started time.Time
	body    []byte
}

// sameLock reports whether a and b are the same lock object: both absent,
// or read at one ETag. A write conditional on one can land on the other.
func sameLock(a, b hafresh.View) bool {
	return a.Absent == b.Absent && a.ETag == b.ETag
}

// lockBody is every held lock.json this package writes (the takes,
// createLease, the renewals, Tombstone): litestream's lease fields in
// litestream's order and encoding, then carlos_generation and
// carlos_min_txid, each left out when unset. Without them the bytes are
// litestream.Lease's.
type lockBody struct {
	Generation int64     `json:"generation"`
	ExpiresAt  time.Time `json:"expires_at"`
	Owner      string    `json:"owner,omitempty"`
	GenName    string    `json:"carlos_generation,omitempty"`
	MinTXID    uint64    `json:"carlos_min_txid,omitempty"`
}

// lockBound is the carlos_min_txid a take over view writes: for a
// generations lock (genName set), the view's take bound
// (hafresh.View.TakeBound: a marker's, or the bound a held lock already
// carried); 0 for any other lock.
func lockBound(view hafresh.View, genName string) uint64 {
	if genName == "" {
		return 0
	}
	return view.TakeBound()
}

// marshalLock is l's lock.json body, carrying genName as carlos_generation
// when it is not "" and minTXID as carlos_min_txid when it is not 0.
func marshalLock(l *litestream.Lease, genName string, minTXID uint64) ([]byte, error) {
	data, err := json.Marshal(lockBody{Generation: l.Generation, ExpiresAt: l.ExpiresAt, Owner: l.Owner, GenName: genName, MinTXID: minTXID})
	if err != nil {
		return nil, fmt.Errorf("marshal lock file: %w", err)
	}
	return data, nil
}

// readView reads key with the ETag it was read at. Only S3's explicit
// NoSuchKey is absence (lockAbsent); an unreadable or oversized body, a
// lock with no expiry, or an answer with no ETag is an error.
func readView(ctx context.Context, client lss3.S3API, bucket, key string) (hafresh.View, error) {
	return readViewClock(ctx, client, bucket, key, nil)
}

// readViewClock is readView that, when clock is not nil, records the
// response's Date (the store's time of the read) in clock.
func readViewClock(ctx context.Context, client lss3.S3API, bucket, key string, clock *storeClock) (hafresh.View, error) {
	v, _, err := readLockBody(ctx, client, bucket, key, clock)
	return v, err
}

// readLockBody is readViewClock with the bytes the view was decoded from,
// nil for an absent lock.
func readLockBody(ctx context.Context, client lss3.S3API, bucket, key string, clock *storeClock, opts ...func(*awss3.Options)) (hafresh.View, []byte, error) {
	out, err := client.GetObject(ctx, &awss3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)}, opts...)
	if err != nil {
		if lockAbsent(err) {
			return hafresh.View{Absent: true}, nil, nil
		}
		return hafresh.View{}, nil, fmt.Errorf("lease: read %s: %w", key, err)
	}
	defer out.Body.Close()
	body, err := io.ReadAll(io.LimitReader(out.Body, lockBodyLimit+1))
	if err != nil {
		return hafresh.View{}, nil, fmt.Errorf("lease: read %s: %w", key, err)
	}
	if len(body) > lockBodyLimit {
		return hafresh.View{}, nil, fmt.Errorf("lease: %s is larger than a lock", key)
	}
	if out.ETag == nil || *out.ETag == "" {
		return hafresh.View{}, nil, fmt.Errorf("lease: %s came back without an ETag", key)
	}
	v, err := hafresh.DecodeLock(body, *out.ETag)
	if err != nil {
		return hafresh.View{}, nil, fmt.Errorf("lease: %s: %w", key, err)
	}
	if clock != nil {
		clock.observeMetadata(out.ResultMetadata)
	}
	return v, body, nil
}

// putLock writes next at key, carrying genName as carlos_generation and
// minTXID as carlos_min_txid (marshalLock), conditional on the view it was
// decided from, and returns the new ETag. clock, when not nil, records the
// response's Date.
func putLock(ctx context.Context, client lss3.S3API, bucket, key string, next *litestream.Lease, genName string, minTXID uint64, v hafresh.View, clock *storeClock) (string, error) {
	data, err := marshalLock(next, genName, minTXID)
	if err != nil {
		return "", err
	}
	return putLockBody(ctx, client, bucket, key, data, v, clock)
}

// putLockBody is putLock for a body already marshalled.
func putLockBody(ctx context.Context, client lss3.S3API, bucket, key string, data []byte, v hafresh.View, clock *storeClock) (string, error) {
	in := &awss3.PutObjectInput{
		Bucket:      aws.String(bucket),
		Key:         aws.String(key),
		Body:        bytes.NewReader(data),
		ContentType: aws.String("application/json"),
	}
	if v.Absent {
		in.IfNoneMatch = aws.String("*")
	} else {
		in.IfMatch = aws.String(v.ETag)
	}
	out, err := client.PutObject(ctx, in)
	if err != nil {
		return "", fmt.Errorf("put lock file: %w", err)
	}
	if out.ETag == nil || *out.ETag == "" {
		return "", fmt.Errorf("lease: the write of %s came back without an ETag", key)
	}
	if clock != nil {
		clock.observeMetadata(out.ResultMetadata)
	}
	return *out.ETag, nil
}
