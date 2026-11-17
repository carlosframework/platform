package lease

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/benbjohnson/litestream"
	lss3 "github.com/benbjohnson/litestream/s3"

	"github.com/carlosframework/platform/internal/hafresh"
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
	lease, _, _, err := classifyAndTake(ctx, client, l.Bucket, key, l.Owner, l.TTL, func(v hafresh.View) error {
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
// The written lease is generation 1 on an absent lock and the classified
// generation plus one otherwise, owned by owner, expiring ttl after the
// write was sent. started is when the winning write was sent: the safe
// deadline counts from it, never from its acknowledgement.
func classifyAndTake(ctx context.Context, client lss3.S3API, bucket, key, owner string, ttl time.Duration, decide func(hafresh.View) error) (lease *litestream.Lease, view hafresh.View, started time.Time, err error) {
	for round := 0; round < takeRounds; round++ {
		view, err = readView(ctx, client, bucket, key)
		if err != nil {
			return nil, view, time.Time{}, err
		}
		if err := decide(view); err != nil {
			return nil, view, time.Time{}, err
		}
		next := &litestream.Lease{Generation: 1, Owner: owner}
		if !view.Absent {
			next.Generation = view.Lock.Generation + 1
		}
		started = time.Now()
		next.ExpiresAt = started.Add(ttl)
		etag, err := putLock(ctx, client, bucket, key, next, view)
		if err != nil {
			if preconditionFailed(err) || (!view.Absent && lockAbsent(err)) {
				continue
			}
			return nil, view, time.Time{}, err
		}
		next.ETag = etag
		return next, view, started, nil
	}
	return nil, view, time.Time{}, fmt.Errorf("%w (%d rounds)", errLockContended, takeRounds)
}

// readView reads key with the ETag it was read at. Only S3's explicit
// NoSuchKey is absence (lockAbsent); an unreadable or oversized body, a
// lock with no expiry, or an answer with no ETag is an error.
func readView(ctx context.Context, client lss3.S3API, bucket, key string) (hafresh.View, error) {
	out, err := client.GetObject(ctx, &awss3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String(key)})
	if err != nil {
		if lockAbsent(err) {
			return hafresh.View{Absent: true}, nil
		}
		return hafresh.View{}, fmt.Errorf("lease: read %s: %w", key, err)
	}
	defer out.Body.Close()
	body, err := io.ReadAll(io.LimitReader(out.Body, lockBodyLimit+1))
	if err != nil {
		return hafresh.View{}, fmt.Errorf("lease: read %s: %w", key, err)
	}
	if len(body) > lockBodyLimit {
		return hafresh.View{}, fmt.Errorf("lease: %s is larger than a lock", key)
	}
	if out.ETag == nil || *out.ETag == "" {
		return hafresh.View{}, fmt.Errorf("lease: %s came back without an ETag", key)
	}
	v, err := hafresh.DecodeLock(body, *out.ETag)
	if err != nil {
		return hafresh.View{}, fmt.Errorf("lease: %s: %w", key, err)
	}
	return v, nil
}

// putLock writes next at key, conditional on the view it was decided
// from, and returns the new ETag.
func putLock(ctx context.Context, client lss3.S3API, bucket, key string, next *litestream.Lease, v hafresh.View) (string, error) {
	data, err := json.Marshal(next)
	if err != nil {
		return "", fmt.Errorf("marshal lock file: %w", err)
	}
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
	return *out.ETag, nil
}
