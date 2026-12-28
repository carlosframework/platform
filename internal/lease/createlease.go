package lease

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go"
	"github.com/benbjohnson/litestream"
	lss3 "github.com/benbjohnson/litestream/s3"
)

// errLockPresent is createLease's answer when a lock object exists, live or
// expired: takeLegacy (legacytake.go) classifies it.
var errLockPresent = errors.New("lease: a lock is present")

// createLease is litestream's AcquireLease for the common case, the lock
// absent (a release deletes it), in one round trip instead of two. It
// writes what AcquireLease writes for an absent lock: generation 1, the
// leaser's owner (currentOwner, which AcquireTTL set), now plus its TTL, the same JSON and content type, and the
// same create-only condition (If-None-Match: *). So the lock it leaves, and
// what a reader of it decides, are AcquireLease's. A 412 means a lock is
// there, and errLockPresent hands the decision to takeLegacy (the
// takeover of an expired lock, the refusal of a live or HA-format one).
// Any other error is the acquire's.
func createLease(ctx context.Context, client *awss3.Client, l *lss3.Leaser) (*litestream.Lease, error) {
	lease := &litestream.Lease{Generation: 1, ExpiresAt: time.Now().Add(l.TTL), Owner: l.Owner}
	data, err := marshalLock(lease, "", 0) // the legacy acquire: never a generations lock
	if err != nil {
		return nil, err
	}
	key := lss3.DefaultLeasePath
	if l.Path != "" {
		key = l.Path + "/" + lss3.DefaultLeasePath
	}
	out, err := client.PutObject(ctx, &awss3.PutObjectInput{
		Bucket:      aws.String(l.Bucket),
		Key:         aws.String(key),
		Body:        bytes.NewReader(data),
		ContentType: aws.String("application/json"),
		IfNoneMatch: aws.String("*"),
	})
	if err != nil {
		if preconditionFailed(err) {
			return nil, errLockPresent
		}
		return nil, fmt.Errorf("put lock file: %w", err)
	}
	if out.ETag != nil {
		lease.ETag = *out.ETag
	}
	return lease, nil
}

// renewLease is litestream's RenewLease with the expiry given rather than
// stamped at the moment of the write: the same JSON, owner, generation and
// If-Match on cur's ETag, and a lost condition is litestream.ErrLeaseNotHeld
// as there. genName is the held lock's carlos_generation (the take's,
// renewer.genName), written again so a renewal never drops it; "" writes
// litestream's own body. minTXID is its carlos_min_txid (renewer.minTXID:
// the take's bound until its switch, then 0), left out when 0. clock, when
// not nil, records the response's Date. The renewer passes its last liveness sample plus the TTL, so a
// pause anywhere between that sample and the PUT (or in an SDK retry, which
// resends this same body) cannot carry a post-resume expiry to S3. G2 drill
// 2 is the case: an overdue renewal resumed by SIGCONT must not move the
// lock's expiry past the moment the holder stopped running.
//
// A renewal can land and its answer be lost (#2178), so one that fails with
// ctx still running reads the lock back: exactly the bytes sent, and it
// landed. sent is those bytes, on an error too, when a request was made:
// the release compares them again (renewer.sent).
func renewLease(ctx context.Context, client lss3.S3API, l *lss3.Leaser, cur *litestream.Lease, genName string, minTXID uint64, expires time.Time, clock *storeClock) (renewed *litestream.Lease, sent []byte, err error) {
	if cur == nil {
		return nil, nil, lss3.ErrLeaseRequired
	}
	if cur.ETag == "" {
		return nil, nil, lss3.ErrLeaseETagRequired
	}
	next := &litestream.Lease{Generation: cur.Generation, ExpiresAt: expires, Owner: l.Owner}
	data, err := marshalLock(next, genName, minTXID)
	if err != nil {
		return nil, nil, err
	}
	key := lss3.DefaultLeasePath
	if l.Path != "" {
		key = l.Path + "/" + lss3.DefaultLeasePath
	}
	out, err := client.PutObject(ctx, &awss3.PutObjectInput{
		Bucket:      aws.String(l.Bucket),
		Key:         aws.String(key),
		Body:        bytes.NewReader(data),
		ContentType: aws.String("application/json"),
		IfMatch:     aws.String(cur.ETag),
	})
	if err != nil {
		if ctx.Err() == nil {
			v, body, rerr := readLockBody(ctx, client, l.Bucket, key, clock)
			if rerr == nil && bytes.Equal(body, data) {
				log.Printf("lease: %s: the answer to a renewal was lost; read back, the lock is the one it wrote", key)
				next.ETag = v.ETag
				return next, data, nil
			}
		}
		if preconditionFailed(err) {
			return nil, data, litestream.ErrLeaseNotHeld
		}
		return nil, data, fmt.Errorf("put lock file: %w", err)
	}
	if out.ETag != nil {
		next.ETag = *out.ETag
	}
	if clock != nil {
		clock.observeMetadata(out.ResultMetadata)
	}
	return next, data, nil
}

// preconditionFailed is litestream's isPreconditionFailed (unexported
// there), plus the 409 S3 answers when two conditional writes of one key
// race: either way a lock is, or is about to be, present.
func preconditionFailed(err error) bool {
	var apiErr smithy.APIError
	if errors.As(err, &apiErr) {
		switch apiErr.ErrorCode() {
		case "PreconditionFailed", "412", "ConditionalRequestConflict":
			return true
		}
	}
	var opErr *smithy.OperationError
	if errors.As(err, &opErr) {
		if h, ok := opErr.Err.(interface{ HTTPStatusCode() int }); ok {
			return h.HTTPStatusCode() == 412 || h.HTTPStatusCode() == 409
		}
	}
	return false
}
