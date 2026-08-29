package lease

import (
	"context"
	"fmt"
	"strings"
	"testing"
)

// fakeMirror is an in-memory MirrorStore: buckets of key→etag, plus an op
// log so ordering tests can assert the sequence.
type fakeMirror struct {
	buckets map[string]map[string]string
	ops     []string
	failOn  string
}

func newFakeMirror() *fakeMirror { return &fakeMirror{buckets: map[string]map[string]string{}} }

func (f *fakeMirror) put(bucket, key, etag string) {
	if f.buckets[bucket] == nil {
		f.buckets[bucket] = map[string]string{}
	}
	f.buckets[bucket][key] = etag
}

func (f *fakeMirror) List(_ context.Context, bucket, prefix string) (map[string]string, error) {
	out := map[string]string{}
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
	f.put(dstBucket, dstKey, f.buckets[srcBucket][srcKey])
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
	n, err := MirrorPrefix(ctx, f, "src", "instances/h/", "dst", "moves/h/")
	if err != nil || n != 2 {
		t.Fatalf("initial round = %d, %v; want 2 copies", n, err)
	}
	// Identical: zero.
	if n, err = MirrorPrefix(ctx, f, "src", "instances/h/", "dst", "moves/h/"); err != nil || n != 0 {
		t.Fatalf("caught-up round = %d, %v; want 0", n, err)
	}
	// Delta: one changed etag, one new, one pruned at source.
	f.put("src", "instances/h/generations/a/wal/000", "e2b")
	f.put("src", "instances/h/generations/a/wal/001", "e3")
	delete(f.buckets["src"], "instances/h/generations/a/snapshot")
	n, err = MirrorPrefix(ctx, f, "src", "instances/h/", "dst", "moves/h/")
	if err != nil || n != 3 {
		t.Fatalf("delta round = %d, %v; want 2 copies + 1 delete", n, err)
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
		if got[k] != v {
			t.Fatalf("staging[%s] = %q, want %q", k, got[k], v)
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
	n, err := MirrorPrefix(ctx, f, "src", "instances/h", "dst", "moves/h")
	if err != nil || n != 1 {
		t.Fatalf("round = %d, %v; want exactly the one h object", n, err)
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
	if n, err := MirrorPrefix(ctx, f, "src", "instances/h/", "dst", "moves/h/"); err != nil || n != 1 {
		t.Fatalf("round = %d, %v; want only the snapshot to move", n, err)
	}
	f.put("src", "instances/h/lock.json", "renewal-2") // the churn
	if n, err := MirrorPrefix(ctx, f, "src", "instances/h/", "dst", "moves/h/"); err != nil || n != 0 {
		t.Fatalf("churn round = %d, %v; want caught-up despite the renewal", n, err)
	}
	got, _ := f.List(ctx, "dst", "moves/h/")
	if got["moves/h/lock.json"] != "old-foreign-lease" || len(got) != 2 {
		t.Fatalf("staging = %v; the dst lease must be untouched", got)
	}
}
