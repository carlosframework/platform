package mediaaws

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"

	"github.com/carlosframework/platform/internal/media"
)

// versionedBucket is one bucket with versioning on, as S3 keeps it (drills
// F1, F2): every write is a new version; a delete with no version id puts
// a delete marker on top and removes nothing; a delete with a version id
// removes that version or marker for good; and a create-only PUT
// (If-None-Match: *) is refused only when the current version is an
// object, so over a delete marker, as over nothing, it succeeds.
// ListObjectVersions lists keys in order, each key's entries newest
// first, pageSize at a time. Any other operation panics on the nil
// embedded interface.
type versionedBucket struct {
	S3API
	name     string
	pageSize int // entries a listing answers; 0 is S3's 1000

	mu      sync.Mutex
	seq     int
	keys    map[string][]objectVersion // oldest first
	deletes []string                   // each DeleteObject: "key" or "key@id"
	owners  []string                   // each call's ExpectedBucketOwner
	// deleteErr, when set, answers a delete by version id instead.
	deleteErr func(key, id string) error
	// keepVersions makes deletes by version id succeed and remove nothing.
	keepVersions bool
}

type objectVersion struct {
	id     string
	marker bool
	body   string
}

func newVersionedBucket(name string) *versionedBucket {
	return &versionedBucket{name: name, keys: map[string][]objectVersion{}}
}

// put is a PUT of key; createOnly adds If-None-Match: *. It answers the
// HTTP status S3 would.
func (b *versionedBucket) put(key, body string, createOnly bool) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	vs := b.keys[key]
	if createOnly && len(vs) > 0 && !vs[len(vs)-1].marker {
		return http.StatusPreconditionFailed
	}
	b.seq++
	b.keys[key] = append(vs, objectVersion{id: "v" + strconv.Itoa(b.seq), body: body})
	return http.StatusOK
}

// current is key's current object: false when it has none or its current
// version is a delete marker.
func (b *versionedBucket) current(key string) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	vs := b.keys[key]
	if len(vs) == 0 || vs[len(vs)-1].marker {
		return "", false
	}
	return vs[len(vs)-1].body, true
}

// entries is how many versions and markers key has.
func (b *versionedBucket) entries(key string) (versions, markers int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, v := range b.keys[key] {
		if v.marker {
			markers++
		} else {
			versions++
		}
	}
	return versions, markers
}

func (b *versionedBucket) ListObjectVersions(_ context.Context, in *s3.ListObjectVersionsInput, _ ...func(*s3.Options)) (*s3.ListObjectVersionsOutput, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.owners = append(b.owners, aws.ToString(in.ExpectedBucketOwner))
	if aws.ToString(in.Bucket) != b.name {
		return nil, &s3types.NoSuchBucket{}
	}
	if in.KeyMarker != nil || in.VersionIdMarker != nil {
		return nil, errors.New("versionedBucket: DeleteResult relists from the start and never pages")
	}
	var names []string
	for k := range b.keys {
		if strings.HasPrefix(k, aws.ToString(in.Prefix)) {
			names = append(names, k)
		}
	}
	slices.Sort(names)
	size := b.pageSize
	if size == 0 {
		size = 1000
	}
	out := &s3.ListObjectVersionsOutput{}
	n := 0
	for _, k := range names {
		listed := k
		if in.EncodingType == s3types.EncodingTypeUrl {
			listed = url.QueryEscape(k)
		}
		vs := b.keys[k]
		for i := len(vs) - 1; i >= 0; i-- {
			if n == size {
				out.IsTruncated = aws.Bool(true)
				return out, nil
			}
			n++
			latest := aws.Bool(i == len(vs)-1)
			if vs[i].marker {
				out.DeleteMarkers = append(out.DeleteMarkers, s3types.DeleteMarkerEntry{Key: aws.String(listed), VersionId: aws.String(vs[i].id), IsLatest: latest})
			} else {
				out.Versions = append(out.Versions, s3types.ObjectVersion{Key: aws.String(listed), VersionId: aws.String(vs[i].id), IsLatest: latest})
			}
		}
	}
	return out, nil
}

func (b *versionedBucket) DeleteObject(_ context.Context, in *s3.DeleteObjectInput, _ ...func(*s3.Options)) (*s3.DeleteObjectOutput, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.owners = append(b.owners, aws.ToString(in.ExpectedBucketOwner))
	if aws.ToString(in.Bucket) != b.name {
		return nil, &s3types.NoSuchBucket{}
	}
	key := aws.ToString(in.Key)
	if in.VersionId == nil {
		b.deletes = append(b.deletes, key)
		b.seq++
		b.keys[key] = append(b.keys[key], objectVersion{id: "m" + strconv.Itoa(b.seq), marker: true})
		return &s3.DeleteObjectOutput{}, nil
	}
	id := aws.ToString(in.VersionId)
	b.deletes = append(b.deletes, key+"@"+id)
	if b.deleteErr != nil {
		if err := b.deleteErr(key, id); err != nil {
			return nil, err
		}
	}
	if b.keepVersions {
		return &s3.DeleteObjectOutput{}, nil
	}
	b.keys[key] = slices.DeleteFunc(b.keys[key], func(v objectVersion) bool { return v.id == id })
	if len(b.keys[key]) == 0 {
		delete(b.keys, key)
	}
	return &s3.DeleteObjectOutput{}, nil
}

// TestResultCleanupOnAVersionedBucket is drills F1 and F2 against a model
// of a versioned bucket. The old cleanup, a plain DeleteObject of the
// result key, leaves the result as a noncurrent version under a marker,
// and a create-only PUT then makes it current again. DeleteResult leaves
// the key with no version and no marker. Whether a PUT can then recreate
// it rests on its URL having expired, which is the job table's cleanup
// timing (TestCleanupWaitsForTheGrant in internal/mediajobs).
func TestResultCleanupOnAVersionedBucket(t *testing.T) {
	ctx := context.Background()
	key := media.ResultKey(testExec)

	t.Run("the old cleanup leaves the result recreatable", func(t *testing.T) {
		b := newVersionedBucket(testResults)
		if status := b.put(key, `{"v":1}`, true); status != http.StatusOK {
			t.Fatalf("the codec's result PUT = %d", status)
		}
		// What DeleteResult did before A8.
		if _, err := b.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(testResults), Key: aws.String(key)}); err != nil {
			t.Fatal(err)
		}
		if _, ok := b.current(key); ok {
			t.Fatal("the result is still current after the delete")
		}
		if v, m := b.entries(key); v != 1 || m != 1 {
			t.Fatalf("after the old cleanup: %d versions, %d markers; want the result kept under a marker (F2)", v, m)
		}
		if status := b.put(key, "anything at all", true); status != http.StatusOK {
			t.Fatalf("a create-only PUT over the marker = %d, want 200 (F1)", status)
		}
		if body, ok := b.current(key); !ok || body != "anything at all" {
			t.Fatalf("after the leaked PUT the key holds %q, %v", body, ok)
		}
	})

	t.Run("DeleteResult removes every version and marker of the one key", func(t *testing.T) {
		b := newVersionedBucket(testResults)
		other := media.ResultKey("fedcba9876543210fedcba9876543210")
		sibling := key + ".kept"
		b.put(key, `{"v":1}`, true)
		if _, err := b.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(testResults), Key: aws.String(key)}); err != nil {
			t.Fatal(err)
		}
		b.put(key, "recreated", true)
		b.put(sibling, "a key the prefix matches", false)
		b.put(other, "another execution's", true)
		g := NewGrants(testConfig(), staticAssume(time.Now()), b)
		if err := g.DeleteResult(ctx, testExec); err != nil {
			t.Fatal(err)
		}
		if v, m := b.entries(key); v != 0 || m != 0 {
			t.Fatalf("after DeleteResult the key has %d versions and %d markers", v, m)
		}
		for _, k := range []string{sibling, other} {
			if _, ok := b.current(k); !ok {
				t.Fatalf("DeleteResult touched %s", k)
			}
		}
		for _, d := range b.deletes[1:] { // [0] is the old-style delete above
			if !strings.HasPrefix(d, key+"@") {
				t.Fatalf("DeleteResult made a delete without a version id, or of another key: %s", d)
			}
		}
		for _, o := range b.owners[1:] { // [0] is the old-style delete above
			if o != testAccount {
				t.Fatalf("a call sent expected owner %q", o)
			}
		}
		// Absent is success, and costs one listing.
		before := len(b.owners)
		if err := g.DeleteResult(ctx, testExec); err != nil {
			t.Fatalf("DeleteResult of an absent result: %v", err)
		}
		if len(b.owners) != before+1 {
			t.Fatalf("DeleteResult of an absent result made %d calls, want one listing", len(b.owners)-before)
		}
	})

	t.Run("more versions than one listing answers", func(t *testing.T) {
		b := newVersionedBucket(testResults)
		b.pageSize = 2
		b.put(key, "one", false)
		b.put(key, "two", false)
		b.put(key, "three", false)
		b.put(key+"x", "after it in order", false)
		if err := NewGrants(testConfig(), staticAssume(time.Now()), b).DeleteResult(ctx, testExec); err != nil {
			t.Fatal(err)
		}
		if v, m := b.entries(key); v != 0 || m != 0 {
			t.Fatalf("left %d versions and %d markers", v, m)
		}
		if _, ok := b.current(key + "x"); !ok {
			t.Fatal("a longer key was deleted")
		}
	})

	t.Run("a listing that only names longer keys is no version", func(t *testing.T) {
		b := newVersionedBucket(testResults)
		b.pageSize = 1
		b.put(key+".a", "x", false)
		b.put(key+".b", "y", false)
		if err := NewGrants(testConfig(), staticAssume(time.Now()), b).DeleteResult(ctx, testExec); err != nil {
			t.Fatal(err)
		}
		if len(b.deletes) != 0 {
			t.Fatalf("deleted %v", b.deletes)
		}
	})

	t.Run("a version that never goes is an error", func(t *testing.T) {
		b := newVersionedBucket(testResults)
		b.keepVersions = true
		b.put(key, "stuck", false)
		if err := NewGrants(testConfig(), staticAssume(time.Now()), b).DeleteResult(ctx, testExec); err == nil {
			t.Fatal("DeleteResult passed with a version left")
		}
		if len(b.deletes) != resultDeleteRounds {
			t.Fatalf("made %d deletes, want one per round (%d)", len(b.deletes), resultDeleteRounds)
		}
	})

	t.Run("a version deleted meanwhile is success", func(t *testing.T) {
		for _, code := range []string{"NoSuchVersion", "NoSuchKey"} {
			b := newVersionedBucket(testResults)
			b.put(key, "x", false)
			b.deleteErr = func(key, id string) error {
				b.keys[key] = nil
				delete(b.keys, key)
				return &smithy.GenericAPIError{Code: code}
			}
			if err := NewGrants(testConfig(), staticAssume(time.Now()), b).DeleteResult(ctx, testExec); err != nil {
				t.Fatalf("%s: %v", code, err)
			}
		}
	})

	t.Run("a refused delete is an error", func(t *testing.T) {
		b := newVersionedBucket(testResults)
		b.put(key, "x", false)
		b.deleteErr = func(string, string) error { return &smithy.GenericAPIError{Code: "AccessDenied"} }
		if err := NewGrants(testConfig(), staticAssume(time.Now()), b).DeleteResult(ctx, testExec); err == nil {
			t.Fatal("a refused version delete passed")
		}
	})

	t.Run("a refused listing is an error", func(t *testing.T) {
		api := &stubS3{listVersions: func(*s3.ListObjectVersionsInput) (*s3.ListObjectVersionsOutput, error) {
			return nil, &smithy.GenericAPIError{Code: "AccessDenied"}
		}}
		if err := NewGrants(testConfig(), staticAssume(time.Now()), api).DeleteResult(ctx, testExec); err == nil {
			t.Fatal("a refused listing passed")
		}
	})

	t.Run("the listing asks for the exact key, URL encoded", func(t *testing.T) {
		var got *s3.ListObjectVersionsInput
		api := &stubS3{listVersions: func(in *s3.ListObjectVersionsInput) (*s3.ListObjectVersionsOutput, error) {
			got = in
			return &s3.ListObjectVersionsOutput{}, nil
		}}
		if err := NewGrants(testConfig(), staticAssume(time.Now()), api).DeleteResult(ctx, testExec); err != nil {
			t.Fatal(err)
		}
		if aws.ToString(got.Bucket) != testResults || aws.ToString(got.Prefix) != key || got.EncodingType != s3types.EncodingTypeUrl ||
			aws.ToString(got.ExpectedBucketOwner) != testAccount || got.Delimiter != nil || got.KeyMarker != nil {
			t.Fatalf("listed %+v", got)
		}
	})

	t.Run("an unversioned store's null version is deleted by id", func(t *testing.T) {
		var deleted []string
		api := &stubS3{
			listVersions: func(*s3.ListObjectVersionsInput) (*s3.ListObjectVersionsOutput, error) {
				if len(deleted) > 0 {
					return &s3.ListObjectVersionsOutput{}, nil
				}
				return &s3.ListObjectVersionsOutput{Versions: []s3types.ObjectVersion{{Key: aws.String(url.QueryEscape(key)), VersionId: aws.String("null")}}}, nil
			},
			deleteObject: func(in *s3.DeleteObjectInput) (*s3.DeleteObjectOutput, error) {
				deleted = append(deleted, aws.ToString(in.Key)+"@"+aws.ToString(in.VersionId))
				return &s3.DeleteObjectOutput{}, nil
			},
		}
		if err := NewGrants(testConfig(), staticAssume(time.Now()), api).DeleteResult(ctx, testExec); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(deleted, []string{key + "@null"}) {
			t.Fatalf("deleted %v", deleted)
		}
	})

	t.Run("an execution that is not one is refused before any call", func(t *testing.T) {
		api := &stubS3{} // any call panics
		for _, bad := range []string{"", "x", testExec + "/", "../" + testExec[3:], strings.ToUpper(testExec)} {
			if err := NewGrants(testConfig(), staticAssume(time.Now()), api).DeleteResult(ctx, bad); err == nil {
				t.Fatalf("DeleteResult(%q) passed", bad)
			}
		}
	})
}
