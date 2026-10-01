package lease

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// fakeMirror is an in-memory MirrorStore: buckets of key→object, plus an
// op log so ordering tests can assert the sequence.
type fakeMirror struct {
	buckets map[string]map[string]MirrorObject
	ops     []string
	failOn  string
}

func newFakeMirror() *fakeMirror { return &fakeMirror{buckets: map[string]map[string]MirrorObject{}} }

func (f *fakeMirror) put(bucket, key, etag string) { f.putSized(bucket, key, etag, 0) }

func (f *fakeMirror) putSized(bucket, key, etag string, size int64) {
	if f.buckets[bucket] == nil {
		f.buckets[bucket] = map[string]MirrorObject{}
	}
	f.buckets[bucket][key] = MirrorObject{ETag: etag, Size: size}
}

func (f *fakeMirror) List(_ context.Context, bucket, prefix string) (map[string]MirrorObject, error) {
	out := map[string]MirrorObject{}
	for k, v := range f.buckets[bucket] {
		if strings.HasPrefix(k, prefix) {
			out[k] = v
		}
	}
	return out, nil
}

func (f *fakeMirror) Copy(_ context.Context, srcBucket, srcKey, dstBucket, dstKey string) error {
	if f.failOn == srcKey {
		return fmt.Errorf("injected copy failure on %s", srcKey)
	}
	f.ops = append(f.ops, "copy "+srcKey+" -> "+dstBucket+"/"+dstKey)
	o := f.buckets[srcBucket][srcKey]
	f.putSized(dstBucket, dstKey, o.ETag, o.Size)
	return nil
}

func (f *fakeMirror) Delete(_ context.Context, bucket, key string) error {
	f.ops = append(f.ops, "delete "+bucket+"/"+key)
	delete(f.buckets[bucket], key)
	return nil
}

func TestMirrorPrefix(t *testing.T) {
	ctx := context.Background()
	f := newFakeMirror()
	f.put("src", "instances/h/generations/a/snapshot", "e1")
	f.put("src", "instances/h/generations/a/wal/000", "e2")

	// Initial round: full copy.
	r, err := MirrorPrefix(ctx, f, "src", "instances/h/", "dst", "moves/h/")
	if err != nil || r.Changed != 2 {
		t.Fatalf("initial round = %+v, %v; want 2 copies", r, err)
	}
	// Identical: zero.
	if r, err = MirrorPrefix(ctx, f, "src", "instances/h/", "dst", "moves/h/"); err != nil || r.Changed != 0 {
		t.Fatalf("caught-up round = %+v, %v; want 0", r, err)
	}
	// Delta: one changed etag, one new, one pruned at source.
	f.put("src", "instances/h/generations/a/wal/000", "e2b")
	f.put("src", "instances/h/generations/a/wal/001", "e3")
	delete(f.buckets["src"], "instances/h/generations/a/snapshot")
	r, err = MirrorPrefix(ctx, f, "src", "instances/h/", "dst", "moves/h/")
	if err != nil || r.Changed != 3 {
		t.Fatalf("delta round = %+v, %v; want 2 copies + 1 delete", r, err)
	}
	got, _ := f.List(ctx, "dst", "moves/h/")
	want := map[string]string{
		"moves/h/generations/a/wal/000": "e2b",
		"moves/h/generations/a/wal/001": "e3",
	}
	if len(got) != len(want) {
		t.Fatalf("staging = %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k].ETag != v {
			t.Fatalf("staging[%s] = %q, want %q", k, got[k].ETag, v)
		}
	}
	// A copy failure surfaces with the partial count.
	f.put("src", "instances/h/generations/a/wal/002", "e4")
	f.failOn = "instances/h/generations/a/wal/002"
	if _, err := MirrorPrefix(ctx, f, "src", "instances/h/", "dst", "moves/h/"); err == nil {
		t.Fatal("injected failure did not surface")
	}
}

// Prefix boundaries: a slashless prefix (activator.HibernatePrefix's shape)
// is normalized to a directory boundary — no fused keys, and a sibling host
// whose name extends this one's is never swept in.
func TestMirrorPrefixNormalizesBoundaries(t *testing.T) {
	ctx := context.Background()
	f := newFakeMirror()
	f.put("src", "instances/h/generations/a/snapshot", "e1")
	f.put("src", "instances/h2/generations/a/snapshot", "eX") // the sibling
	r, err := MirrorPrefix(ctx, f, "src", "instances/h", "dst", "moves/h")
	if err != nil || r.Changed != 1 {
		t.Fatalf("round = %+v, %v; want exactly the one h object", r, err)
	}
	got, _ := f.List(ctx, "dst", "")
	if _, ok := got["moves/h/generations/a/snapshot"]; !ok || len(got) != 1 {
		t.Fatalf("staging keys = %v, want the one properly-joined key", got)
	}
}

// lock.json is coordination state: never copied, never deleted, and its
// churn (the renewer rewrites it every TTL) must not keep changed above 0.
func TestMirrorPrefixSkipsTheLease(t *testing.T) {
	ctx := context.Background()
	f := newFakeMirror()
	f.put("src", "instances/h/lock.json", "renewal-1")
	f.put("src", "instances/h/generations/a/snapshot", "e1")
	f.put("dst", "moves/h/lock.json", "old-foreign-lease")
	if r, err := MirrorPrefix(ctx, f, "src", "instances/h/", "dst", "moves/h/"); err != nil || r.Changed != 1 {
		t.Fatalf("round = %+v, %v; want only the snapshot to move", r, err)
	}
	f.put("src", "instances/h/lock.json", "renewal-2") // the churn
	if r, err := MirrorPrefix(ctx, f, "src", "instances/h/", "dst", "moves/h/"); err != nil || r.Changed != 0 {
		t.Fatalf("churn round = %+v, %v; want caught-up despite the renewal", r, err)
	}
	got, _ := f.List(ctx, "dst", "moves/h/")
	if got["moves/h/lock.json"].ETag != "old-foreign-lease" || len(got) != 2 {
		t.Fatalf("staging = %v; the dst lease must be untouched", got)
	}
}

// A round reports the bytes it copied: the listed source size of every
// object it copied, and nothing for an object it skipped as unchanged, a
// delete, or the lease. The move worker's readiness bar is this number.
func TestMirrorPrefixCountsBytesCopied(t *testing.T) {
	ctx := context.Background()
	f := newFakeMirror()
	f.putSized("src", "instances/h/generations/a/snapshot", "e1", 1000)
	f.putSized("src", "instances/h/generations/a/wal/000", "e2", 30)
	f.putSized("src", "instances/h/lock.json", "renewal-1", 500)

	r, err := MirrorPrefix(ctx, f, "src", "instances/h/", "dst", "moves/h/")
	if err != nil || r.Changed != 2 || r.BytesCopied != 1030 {
		t.Fatalf("initial round = %+v, %v; want 2 changed, 1030 bytes", r, err)
	}

	// Unchanged objects are skipped and cost nothing; the lease's churn
	// costs nothing; a rewritten object costs its NEW size; a new one its
	// size; a pruned one is a change but no bytes.
	f.putSized("src", "instances/h/lock.json", "renewal-2", 500)
	f.putSized("src", "instances/h/generations/a/wal/000", "e2b", 70)
	f.putSized("src", "instances/h/generations/a/wal/001", "e3", 5)
	f.putSized("dst", "moves/h/generations/old/snapshot", "eOld", 9999)
	r, err = MirrorPrefix(ctx, f, "src", "instances/h/", "dst", "moves/h/")
	if err != nil || r.Changed != 3 || r.BytesCopied != 75 {
		t.Fatalf("delta round = %+v, %v; want 3 changed (2 copies + 1 delete), 75 bytes", r, err)
	}

	r, err = MirrorPrefix(ctx, f, "src", "instances/h/", "dst", "moves/h/")
	if err != nil || r.Changed != 0 || r.BytesCopied != 0 {
		t.Fatalf("caught-up round = %+v, %v; want nothing", r, err)
	}

	// A failed round still reports what it copied before the failure.
	f.putSized("src", "instances/h/generations/a/wal/002", "e4", 11)
	f.putSized("src", "instances/h/generations/a/wal/003", "e5", 13)
	f.failOn = "instances/h/generations/a/wal/003"
	r, err = MirrorPrefix(ctx, f, "src", "instances/h/", "dst", "moves/h/")
	if err == nil || r.Changed != 1 || r.BytesCopied != 11 {
		t.Fatalf("failed round = %+v, %v; want an error with the partial 1 change, 11 bytes", r, err)
	}
}
