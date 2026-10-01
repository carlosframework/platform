package lease

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"sync"

	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
)

// The staging mirror (issue #331, instance-move spec): a residence move
// copies the instance's REPLICA prefix — the litestream generations the
// activator already maintains — never the database itself. MirrorPrefix is
// the one delta round; the move worker calls it repeatedly until a round
// copies little enough that the cut's own round is cheap, and once more
// after the child is down.
//
// The interface exists for the tests (an in-memory fake) and because the
// destination bucket lives in ANOTHER region: the implementation holds one
// client per side.

// MirrorStore is the three S3 actions a delta round needs. List answers
// key→object under a prefix (keys RELATIVE to the bucket root, not the
// prefix); Copy is a server-side CopyObject; Delete removes one key.
type MirrorStore interface {
	List(ctx context.Context, bucket, prefix string) (map[string]MirrorObject, error)
	Copy(ctx context.Context, srcBucket, srcKey, dstBucket, dstKey string) error
	Delete(ctx context.Context, bucket, key string) error
}

// MirrorObject is one listed object: the ETag the sameness test compares,
// and the size a round's byte accounting adds up.
type MirrorObject struct {
	ETag string
	Size int64
}

// MirrorRound is what one delta round did.
type MirrorRound struct {
	// Changed counts objects copied or deleted; 0 means the sides were
	// identical when listed.
	Changed int
	// BytesCopied sums the listed SOURCE size of every object copied. It
	// is what the move worker's readiness bar measures: an awake instance
	// never reaches Changed == 0 (litestream writes new files and
	// compaction rewrites old ones between any two listings), but the
	// bytes a round had to copy bound the work left for the cut's round.
	BytesCopied int64
}

// MirrorPrefix makes dstBucket/dstPrefix an exact mirror of
// srcBucket/srcPrefix: copy keys that are new or whose ETag differs, delete
// keys the source no longer has (litestream retention must hold in staging
// too — a restore that replays pruned WAL segments is a restore nobody
// tested). Returns what the round did; on error, what it did before the
// failure.
//
// ETag equality is a valid sameness test here even for multipart uploads:
// both sides of a server-side COPY carry the copy's own single-part ETag,
// and litestream's own objects are single PUTs.
func MirrorPrefix(ctx context.Context, m MirrorStore, srcBucket, srcPrefix, dstBucket, dstPrefix string) (MirrorRound, error) {
	// Both prefixes are DIRECTORY boundaries, normalized here to end in
	// "/": activator.HibernatePrefix carries none (path.Join), MovesPrefix
	// carries one, and relative-key math over a slashless prefix would both
	// mint fused keys (instances/hgenerations/…) and let a listing bleed
	// into a sibling host whose name merely extends this one's.
	if !strings.HasSuffix(srcPrefix, "/") {
		srcPrefix += "/"
	}
	if !strings.HasSuffix(dstPrefix, "/") {
		dstPrefix += "/"
	}
	src, err := m.List(ctx, srcBucket, srcPrefix)
	if err != nil {
		return MirrorRound{}, fmt.Errorf("mirror: list source %s/%s: %w", srcBucket, srcPrefix, err)
	}
	dst, err := m.List(ctx, dstBucket, dstPrefix)
	if err != nil {
		return MirrorRound{}, fmt.Errorf("mirror: list staging %s/%s: %w", dstBucket, dstPrefix, err)
	}
	// Deterministic order: a failed round resumes the same way everywhere.
	rel := make([]string, 0, len(src))
	for k := range src {
		rel = append(rel, k[len(srcPrefix):])
	}
	sort.Strings(rel)
	var round MirrorRound
	for _, r := range rel {
		// The lease's lock.json is COORDINATION state, not data (live
		// rehearsal catch, 2026-08-29): the renewer rewrites it on every
		// TTL renewal, so mirroring it would put a change in every round
		// for any awake instance — and promoting it would hand the target a
		// stale foreign lease. Skipped on both sides: never copied, and
		// the destination's own copy (if any) is never deleted.
		if r == leaseLockName {
			continue
		}
		sk, dk := srcPrefix+r, dstPrefix+r
		if d, ok := dst[dk]; ok && d.ETag == src[sk].ETag {
			continue
		}
		if err := m.Copy(ctx, srcBucket, sk, dstBucket, dk); err != nil {
			return round, fmt.Errorf("mirror: copy %s: %w", sk, err)
		}
		round.Changed++
		round.BytesCopied += src[sk].Size
	}
	for dk := range dst {
		r := dk[len(dstPrefix):]
		if r == leaseLockName {
			continue
		}
		if _, ok := src[srcPrefix+r]; !ok {
			if err := m.Delete(ctx, dstBucket, dk); err != nil {
				return round, fmt.Errorf("mirror: delete %s: %w", dk, err)
			}
			round.Changed++
		}
	}
	return round, nil
}

// leaseLockName is the coordination file this package's own leaser keeps
// beside every replica. MirrorPrefix's exclusion of it is lease POLICY, not
// generic mirroring — which is why the mirror lives in this package.
const leaseLockName = "lock.json"

// DeletePrefix removes every object under prefix (the lease lock included:
// a deleted staging area holds nothing back). The two callers are abort's
// box half (errors surface — the abort retries) and the activator's
// post-restore cleanup (best-effort at the call site).
func DeletePrefix(ctx context.Context, m MirrorStore, bucket, prefix string) error {
	objs, err := m.List(ctx, bucket, prefix)
	if err != nil {
		return err
	}
	for k := range objs {
		if err := m.Delete(ctx, bucket, k); err != nil {
			return err
		}
	}
	return nil
}

// s3Mirror implements MirrorStore over two regional clients: reads and the
// copy call go to the DESTINATION region's client (CopyObject executes in
// the destination bucket's region and pulls from the source), source
// listings to the source's.
type s3Mirror struct {
	src, dst *awss3.Client
	// byBucket memoizes which client answered for a bucket, so only the
	// FIRST List of each bucket pays the wrong-region probe — and a later
	// transient error on the right client is not retried against a region
	// that can only answer with a redirect.
	mu       sync.Mutex
	byBucket map[string]*awss3.Client
}

// NewS3Mirror builds the two-region pair with the same credential chain and
// endpoint compatibility every other S3 consumer here uses (endpoint.go's
// newLeaserClient).
func NewS3Mirror(ctx context.Context, srcRegion, dstRegion string) (MirrorStore, error) {
	src, _, err := newLeaserClient(ctx, srcRegion)
	if err != nil {
		return nil, err
	}
	dst, _, err := newLeaserClient(ctx, dstRegion)
	if err != nil {
		return nil, err
	}
	return &s3Mirror{src: src, dst: dst, byBucket: map[string]*awss3.Client{}}, nil
}

func (m *s3Mirror) list(ctx context.Context, c *awss3.Client, bucket, prefix string) (map[string]MirrorObject, error) {
	out := map[string]MirrorObject{}
	pager := awss3.NewListObjectsV2Paginator(c, &awss3.ListObjectsV2Input{Bucket: &bucket, Prefix: &prefix})
	for pager.HasMorePages() {
		resp, err := pager.NextPage(ctx)
		if err != nil {
			return nil, err
		}
		for _, o := range resp.Contents {
			if o.Key == nil {
				continue
			}
			var obj MirrorObject
			if o.ETag != nil {
				obj.ETag = *o.ETag
			}
			if o.Size != nil {
				obj.Size = *o.Size
			}
			out[*o.Key] = obj
		}
	}
	return out, nil
}

// List routes by memoized bucket→client binding: the interface's caller
// never says which region a bucket lives in, so the FIRST touch of a bucket
// probes source-then-destination (a wrong-region List is an error, so the
// probe is unambiguous) and the winner is remembered.
func (m *s3Mirror) List(ctx context.Context, bucket, prefix string) (map[string]MirrorObject, error) {
	m.mu.Lock()
	c := m.byBucket[bucket]
	m.mu.Unlock()
	if c != nil {
		return m.list(ctx, c, bucket, prefix)
	}
	out, err := m.list(ctx, m.src, bucket, prefix)
	c = m.src
	if err != nil {
		if out, err = m.list(ctx, m.dst, bucket, prefix); err != nil {
			return nil, err
		}
		c = m.dst
	}
	m.mu.Lock()
	m.byBucket[bucket] = c
	m.mu.Unlock()
	return out, nil
}

func (m *s3Mirror) Copy(ctx context.Context, srcBucket, srcKey, dstBucket, dstKey string) error {
	source := url.PathEscape(srcBucket + "/" + srcKey)
	_, err := m.dst.CopyObject(ctx, &awss3.CopyObjectInput{
		Bucket: &dstBucket, Key: &dstKey, CopySource: &source,
	})
	return err
}

func (m *s3Mirror) Delete(ctx context.Context, bucket, key string) error {
	_, err := m.dst.DeleteObject(ctx, &awss3.DeleteObjectInput{Bucket: &bucket, Key: &key})
	return err
}
