package grouprollaws

import (
	"context"
	"errors"
	"net"
	"net/http"
	"regexp"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go/middleware"
	smithyhttp "github.com/aws/smithy-go/transport/http"

	"github.com/carlosframework/platform/internal/grouproll"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/s3meter"
)

var _ grouproll.Objects = (*Adapter)(nil)

// newS3 is the adapter's S3 client: the configured region's endpoint,
// never a configured one (spec §4), checksums only where required, as
// release.S3Store sets them.
func newS3(cfg aws.Config) *s3.Client {
	return s3.NewFromConfig(cfg, s3meter.Option(), func(o *s3.Options) {
		o.BaseEndpoint = nil
		o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
		o.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
	})
}

// Bucket is the read side of bucket (edges files, locks, release
// pointers), the script's s3api get-object and list-objects-v2: each read
// is bounded as every provider call is, every failure (a missing object
// too) is Uncertain(api), and the store has no write path.
//
// A bucket may live in another region than the group: the flagship's
// deployment bucket is in eu-west-1 and its US group in us-east-1. S3
// answers a request sent to the wrong region's endpoint with a 301 that the
// SDK does not follow (the script's aws CLI did). So each bucket is read
// through a client on its own region's endpoint, the region resolved once
// per process from HeadBucket's x-amz-bucket-region header. A region that
// cannot be resolved, and a 301 after resolution, are Uncertain(bucket_region)
// naming the bucket, never the generic api answer.
func (a *Adapter) Bucket(name string) release.Store {
	return readStore{a: a, bucket: name}
}

// bucketRegionHeader is S3's own region answer, on a 200, a 301 and a 403
// alike.
const bucketRegionHeader = "X-Amz-Bucket-Region"

// awsRegion is the config's region shape (grouproll configRegion).
var awsRegion = regexp.MustCompile(`^[a-z]{2}(?:-[a-z]+)+-[0-9]$`)

// bucketClient is the client for bucket's region, resolving the region on
// the first read of that bucket.
func (a *Adapter) bucketClient(ctx context.Context, bucket string) (*s3.Client, error) {
	a.bucketsMu.Lock()
	defer a.bucketsMu.Unlock()
	region, ok := a.bucketRegion[bucket]
	if !ok {
		got, err := readCall(ctx, func(ctx context.Context) (string, error) { return headBucketRegion(ctx, a.s3, bucket) })
		if err != nil {
			var u grouproll.Uncertain
			if ctx.Err() != nil || (errors.As(err, &u) && (u.Timeout || u.OutputTooLarge)) {
				return nil, err
			}
			return nil, grouproll.Uncertain{Key: "bucket_region", Bucket: bucket}
		}
		if !awsRegion.MatchString(got) {
			return nil, grouproll.Uncertain{Key: "bucket_region", Bucket: bucket}
		}
		if a.bucketRegion == nil {
			a.bucketRegion = map[string]string{}
		}
		region = got
		a.bucketRegion[bucket] = region
	}
	if region == a.cfg.Region {
		return a.s3, nil
	}
	if c, ok := a.regionS3[region]; ok {
		return c, nil
	}
	cfg := a.cfg.Copy()
	cfg.Region = region
	c := newS3(cfg)
	if a.regionS3 == nil {
		a.regionS3 = map[string]*s3.Client{}
	}
	a.regionS3[region] = c
	return c, nil
}

// headBucketRegion is the feature/s3/manager GetBucketRegion recipe: an
// unsigned HeadBucket (no IAM grant is needed, and a signature for the
// wrong region could not be checked) whose answer, whatever its status,
// carries the bucket's region in a header.
func headBucketRegion(ctx context.Context, client *s3.Client, bucket string) (string, error) {
	var region string
	capture := middleware.DeserializeMiddlewareFunc("CarlosBucketRegion", func(ctx context.Context,
		in middleware.DeserializeInput, next middleware.DeserializeHandler) (middleware.DeserializeOutput, middleware.Metadata, error) {
		out, md, err := next.HandleDeserialize(ctx, in)
		if r, ok := out.RawResponse.(*smithyhttp.Response); ok && r != nil && r.Response != nil {
			region = r.Header.Get(bucketRegionHeader)
		}
		return out, md, err
	})
	_, err := client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(bucket)}, func(o *s3.Options) {
		o.Credentials = nil
		o.APIOptions = append(o.APIOptions, func(st *middleware.Stack) error {
			return st.Deserialize.Add(capture, middleware.After)
		})
	})
	if region != "" {
		return region, nil
	}
	if err == nil {
		err = errNoBucketRegion
	}
	return "", err
}

var errNoBucketRegion = errors.New("grouprollaws: no bucket region in the answer")

// movedBucket reports S3's wrong-region answer: a 301 (PermanentRedirect).
func movedBucket(err error) bool {
	var status interface{ HTTPStatusCode() int }
	return errors.As(err, &status) && status.HTTPStatusCode() == http.StatusMovedPermanently
}

type readStore struct {
	a      *Adapter
	bucket string
}

type object struct {
	body []byte
	etag string
}

// read runs fn on bucket's regional store, as one bounded provider read
// (retried while S3 throttles it, readCall).
func read[T any](ctx context.Context, r readStore, fn func(context.Context, *release.S3Store) (T, error)) (T, error) {
	var zero T
	c, err := r.a.bucketClient(ctx, r.bucket)
	if err != nil {
		return zero, err
	}
	store := &release.S3Store{Client: c, Bucket: r.bucket}
	return readCall(ctx, func(ctx context.Context) (T, error) {
		out, err := fn(ctx, store)
		// A 301 whose body stalled or overran the cap keeps call's
		// timeout or cap answer: only a whole 301 is a wrong region.
		var netErr net.Error
		if err != nil && movedBucket(err) && !errors.Is(err, errOutputTooLarge) &&
			!errors.Is(err, context.DeadlineExceeded) && !(errors.As(err, &netErr) && netErr.Timeout()) {
			return out, grouproll.Uncertain{Key: "bucket_region", Bucket: r.bucket}
		}
		return out, err
	})
}

func (r readStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	out, err := read(ctx, r, func(ctx context.Context, s *release.S3Store) (object, error) {
		b, etag, err := s.Get(ctx, key)
		return object{b, etag}, err
	})
	return out.body, out.etag, err
}

func (r readStore) List(ctx context.Context, prefix string) ([]string, error) {
	return read(ctx, r, func(ctx context.Context, s *release.S3Store) ([]string, error) { return s.List(ctx, prefix) })
}

func (r readStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	return read(ctx, r, func(ctx context.Context, s *release.S3Store) ([]string, error) { return s.ListDirs(ctx, prefix) })
}

func (readStore) Put(context.Context, string, []byte, string) (string, error) {
	return "", grouproll.Refusal{Key: "unsupported"}
}

func (readStore) Delete(context.Context, string) error { return grouproll.Refusal{Key: "unsupported"} }
