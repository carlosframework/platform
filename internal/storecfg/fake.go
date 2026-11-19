package storecfg

import (
	"context"
	"fmt"
	"sync"
)

// Fake is an in-memory Buckets for tests. Facts maps a bucket name to what
// Inspect answers; a bucket not in it is an error, as a missing bucket is.
// PutUploads and DeleteUploads change the bucket's CORS and Lifecycle the
// way a real backend would. Fail, keyed by method name, fails the next call
// to that method once. Calls records every call as "Method bucket".
//
// Tags maps a bucket name to its tag set; a bucket in Facts with no entry has
// none. PutBucketTags replaces the set, as S3 does.
type Fake struct {
	mu    sync.Mutex
	Facts map[string]Facts
	Tags  map[string]map[string]string
	Fail  map[string]error
	Calls []string
}

var _ Buckets = (*Fake)(nil)

// NewFake answers with no buckets.
func NewFake() *Fake {
	return &Fake{Facts: map[string]Facts{}, Tags: map[string]map[string]string{}, Fail: map[string]error{}}
}

// CallCount is how many calls to method the fake has seen.
func (f *Fake) CallCount(method string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.Calls {
		if len(c) > len(method) && c[:len(method)] == method && c[len(method)] == ' ' {
			n++
		}
	}
	return n
}

func (f *Fake) begin(method, bucket string) (Facts, error) {
	f.Calls = append(f.Calls, method+" "+bucket)
	if err, ok := f.Fail[method]; ok {
		delete(f.Fail, method)
		return Facts{}, err
	}
	facts, ok := f.Facts[bucket]
	if !ok {
		return Facts{}, fmt.Errorf("storecfg: fake: no bucket %q", bucket)
	}
	return facts, nil
}

func (f *Fake) Inspect(ctx context.Context, bucket string) (Facts, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.begin("Inspect", bucket)
}

func (f *Fake) PutUploads(ctx context.Context, bucket string, origins []string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	facts, err := f.begin("PutUploads", bucket)
	if err != nil {
		return err
	}
	facts.CORS, facts.Lifecycle = UploadsCORS(origins), UploadsLifecycle()
	f.Facts[bucket] = facts
	return nil
}

func (f *Fake) DeleteUploads(ctx context.Context, bucket string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	facts, err := f.begin("DeleteUploads", bucket)
	if err != nil {
		return err
	}
	facts.CORS, facts.Lifecycle = nil, nil
	f.Facts[bucket] = facts
	return nil
}

func (f *Fake) BucketTags(ctx context.Context, bucket string) (map[string]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, err := f.begin("BucketTags", bucket); err != nil {
		return nil, err
	}
	out := map[string]string{}
	for k, v := range f.Tags[bucket] {
		out[k] = v
	}
	return out, nil
}

func (f *Fake) PutBucketTags(ctx context.Context, bucket string, tags map[string]string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, err := f.begin("PutBucketTags", bucket); err != nil {
		return err
	}
	set := make(map[string]string, len(tags))
	for k, v := range tags {
		set[k] = v
	}
	if f.Tags == nil {
		f.Tags = map[string]map[string]string{}
	}
	f.Tags[bucket] = set
	return nil
}

// DropBucket forgets the bucket, its facts and its tags: a bucket deleted
// out from under a standing store record.
func (f *Fake) DropBucket(bucket string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.Facts, bucket)
	delete(f.Tags, bucket)
}
