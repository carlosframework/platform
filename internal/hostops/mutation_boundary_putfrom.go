package hostops

import (
	"context"
	"fmt"
	"io"

	"github.com/carlosframework/platform/internal/geoip"
	"github.com/carlosframework/platform/internal/release"
)

var _ release.PutStreamer = (*mutationBoundary)(nil)

// PutFrom is release.PutStreamer, written out so the boundary is never
// bypassed by a streaming write and a 130 MB GeoIP database is never buffered
// through it. Only a create-only put of an exact GeoIP blob key streams: it is
// classified by key (its bytes were hashed by the publisher while staging, and
// a create-only put cannot replace an object), then handed to the raw store.
// Every other key does what release.PutObjectFrom does for a store with no
// PutFrom: a bounded buffer and the ordinary checked Put.
func (s *mutationBoundary) PutFrom(ctx context.Context, key string, body io.ReadSeeker, size int64, ifMatch string) (string, error) {
	if !IsGeoipBlobKey(key) || ifMatch != "" {
		if size > release.PutFromFallbackMax {
			return "", fmt.Errorf("%s: %w", key, release.ErrTooLargeForPut)
		}
		b, err := io.ReadAll(io.LimitReader(body, size+1))
		if err != nil {
			return "", err
		}
		if int64(len(b)) != size {
			return "", fmt.Errorf("%s: body is %d bytes, want %d", key, len(b), size)
		}
		return s.Put(ctx, key, b, ifMatch)
	}
	if size <= 0 || size > geoip.MaxBlobBytes {
		err := fmt.Errorf("%w: %s: size %d out of range", ErrUnclassified, key, size)
		s.report(MutationTarget{Surface: "bucket", Method: "Put", Key: key}, err)
		return "", err
	}
	if err := s.decide(ctx, MutationTarget{Surface: "bucket", Method: "Put", Key: key}); err != nil {
		return "", err
	}
	MarkAppMutationIssued(ctx)
	return release.PutObjectFrom(ctx, s.raw, key, body, size, "")
}

// PutFrom preserves the streaming seam beneath the admission boundary. Only
// immutable deployment GeoIP blobs bypass record-body parsing; app writes
// still use the conditional record checks and the outer mutation boundary.
func (s conditionalRecordStore) PutFrom(ctx context.Context, key string, body io.ReadSeeker, size int64, ifMatch string) (string, error) {
	if IsGeoipBlobKey(key) && ifMatch == "" {
		return release.PutObjectFrom(ctx, s.raw, key, body, size, ifMatch)
	}
	if size < 0 || size > release.PutFromFallbackMax {
		return "", release.ErrTooLargeForPut
	}
	b, err := io.ReadAll(io.LimitReader(body, size+1))
	if err != nil {
		return "", err
	}
	if int64(len(b)) != size {
		return "", ErrIdentity
	}
	return s.Put(ctx, key, b, ifMatch)
}
