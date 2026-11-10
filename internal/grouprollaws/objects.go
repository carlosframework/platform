package grouprollaws

import (
	"context"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/carlosframework/platform/internal/grouproll"
	"github.com/carlosframework/platform/internal/release"
)

var _ grouproll.Objects = (*Adapter)(nil)

// newS3 is the adapter's S3 client: the configured region's endpoint,
// never a configured one (spec §4), checksums only where required, as
// release.S3Store sets them.
func newS3(cfg aws.Config) *s3.Client {
	return s3.NewFromConfig(cfg, func(o *s3.Options) {
		o.BaseEndpoint = nil
		o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
		o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
	})
}

// Bucket is the read side of bucket (edges files, locks, release
// pointers), the script's s3api get-object and list-objects-v2: each read
// is bounded as every provider call is, every failure (a missing object
// too) is Uncertain(api), and the store has no write path.
func (a *Adapter) Bucket(name string) release.Store {
	return readStore{s: &release.S3Store{Client: a.s3, Bucket: name}}
}

type readStore struct{ s *release.S3Store }

type object struct {
	body []byte
	etag string
}

func (r readStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	out, err := call(ctx, func(ctx context.Context) (object, error) {
		b, etag, err := r.s.Get(ctx, key)
		return object{b, etag}, err
	})
	return out.body, out.etag, err
}

func (r readStore) List(ctx context.Context, prefix string) ([]string, error) {
	return call(ctx, func(ctx context.Context) ([]string, error) { return r.s.List(ctx, prefix) })
}

func (r readStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	return call(ctx, func(ctx context.Context) ([]string, error) { return r.s.ListDirs(ctx, prefix) })
}

func (readStore) Put(context.Context, string, []byte, string) (string, error) {
	return "", grouproll.Refusal{Key: "unsupported"}
}

func (readStore) Delete(context.Context, string) error { return grouproll.Refusal{Key: "unsupported"} }
