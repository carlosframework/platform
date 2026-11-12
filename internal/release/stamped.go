package release

import (
	"context"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
)

// ObjectStamp is what identifies one write of an object, as a read saw it.
// ETag is a content hash on the stores in use (S3 SSE-S3: the body's MD5;
// DirStore: its sha256), so two writes of the same bytes share it.
// VersionID (a versioned bucket's id for this write, "" where the store
// has none) and LastModified (S3's, to the second; zero where the store
// gives none) tell them apart. A reader that must know whether anything
// wrote the object between two reads compares stamps, not bodies.
type ObjectStamp struct {
	ETag         string
	VersionID    string
	LastModified time.Time
}

// Same reports whether two stamps name the same write.
func (a ObjectStamp) Same(b ObjectStamp) bool {
	return a.ETag == b.ETag && a.VersionID == b.VersionID && a.LastModified.Equal(b.LastModified)
}

// StampedGetter is the optional half of Store whose read also returns the
// object's stamp, from the same request. Type-asserted like PageLister;
// GetStamped falls back to Get where it is missing.
type StampedGetter interface {
	GetStamped(ctx context.Context, key string) ([]byte, ObjectStamp, error)
}

var _ StampedGetter = (*S3Store)(nil)

// GetStamped reads key from s with its stamp: the store's own stamped
// read when it has one, else Get's body and ETag. A missing key is
// os.ErrNotExist, as Get reports it.
func GetStamped(ctx context.Context, s Store, key string) ([]byte, ObjectStamp, error) {
	if sg, ok := s.(StampedGetter); ok {
		return sg.GetStamped(ctx, key)
	}
	body, etag, err := s.Get(ctx, key)
	if err != nil {
		return nil, ObjectStamp{}, err
	}
	return body, ObjectStamp{ETag: etag}, nil
}

// GetStamped is Get with the version id and last-modified time the same
// GetObject response carries: no extra request.
func (s *S3Store) GetStamped(ctx context.Context, key string) ([]byte, ObjectStamp, error) {
	out, err := s.Client.GetObject(ctx, &awss3.GetObjectInput{Bucket: &s.Bucket, Key: &key})
	if err != nil {
		if s3NotFound(err) {
			return nil, ObjectStamp{}, fmt.Errorf("s3store: %s: %w", key, os.ErrNotExist)
		}
		return nil, ObjectStamp{}, err
	}
	defer out.Body.Close()
	b, err := io.ReadAll(out.Body)
	if err != nil {
		return nil, ObjectStamp{}, err
	}
	st := ObjectStamp{ETag: aws.ToString(out.ETag), VersionID: aws.ToString(out.VersionId)}
	if out.LastModified != nil {
		st.LastModified = out.LastModified.UTC()
	}
	return b, st, nil
}
