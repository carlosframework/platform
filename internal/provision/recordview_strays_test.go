package provision

import (
	"context"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// strayKeyStore lists keys an S3 bucket can hold and a directory cannot: an
// apps/ key with an empty segment. ListDirs answers as S3 does with a "/"
// delimiter, so apps/<a>//x yields the common prefix apps/<a>//, and apps//b/x
// yields apps// under apps/. Reading a stray answers not-found.
type strayKeyStore struct {
	*viewCountingStore
	strays []string
}

func (s *strayKeyStore) under(prefix string) []string {
	var out []string
	for _, k := range s.strays {
		if strings.HasPrefix(k, prefix) {
			out = append(out, k)
		}
	}
	return out
}

func (s *strayKeyStore) List(ctx context.Context, prefix string) ([]string, error) {
	keys, err := s.viewCountingStore.List(ctx, prefix)
	if err != nil {
		return nil, err
	}
	keys = append(keys, s.under(prefix)...)
	slices.Sort(keys)
	return keys, nil
}

func (s *strayKeyStore) ListETags(ctx context.Context, prefix string) ([]release.KeyETag, error) {
	kes, err := s.viewCountingStore.ListETags(ctx, prefix)
	if err != nil {
		return nil, err
	}
	for _, k := range s.under(prefix) {
		kes = append(kes, release.KeyETag{Key: k, ETag: "stray"})
	}
	slices.SortFunc(kes, func(x, y release.KeyETag) int { return strings.Compare(x.Key, y.Key) })
	return kes, nil
}

func (s *strayKeyStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	dirs, err := s.viewCountingStore.ListDirs(ctx, prefix)
	if err != nil {
		return nil, err
	}
	for _, k := range s.under(prefix) {
		if i := strings.Index(k[len(prefix):], "/"); i >= 0 {
			if d := k[:len(prefix)+i+1]; !slices.Contains(dirs, d) {
				dirs = append(dirs, d)
			}
		}
	}
	slices.Sort(dirs)
	return dirs, nil
}

func (s *strayKeyStore) isStray(key string) bool { return slices.Contains(s.strays, key) }

func (s *strayKeyStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if s.isStray(key) {
		return nil, "", os.ErrNotExist
	}
	return s.viewCountingStore.Get(ctx, key)
}

func (s *strayKeyStore) GetIfChanged(ctx context.Context, key, etag string) ([]byte, string, bool, error) {
	if s.isStray(key) {
		return nil, "", false, os.ErrNotExist
	}
	return s.viewCountingStore.GetIfChanged(ctx, key, etag)
}

// An apps/ key the walk cannot parse (an empty account or app segment, as an
// S3 bucket can hold and a 2026-12-02 production roll met) is a stray: the
// walk skips and counts it, the snapshot is complete and answers what the
// bucket does, and nothing panics. Before the fix the bucket-shaped walk
// dereferenced a nil listing for the scope apps/<a>/ and took the process
// down.
func TestViewWalkSkipsStrayAppKeys(t *testing.T) {
	t.Parallel()
	for _, bucket := range []bool{false, true} {
		t.Run(fmt.Sprintf("bucket=%v", bucket), func(t *testing.T) {
			t.Parallel()
			f := newViewFixture(t, bucket, true)
			a := f.acct[0]
			strays := []string{
				"apps/" + a + "//errors/box-1/2026-09-22-01/0001-219.jsonl.gz",
				"apps//shop/errors/box-1/2026-09-22-01/0001-219.jsonl.gz",
			}
			s := &strayKeyStore{viewCountingStore: f.live, strays: strays}
			v := NewRecordView(s, release.NewChangeWatch(s))

			sn := mustRebuild(t, v)
			if !sn.Complete {
				t.Fatal("a stray key made the walk incomplete")
			}
			if len(sn.appStrays) != 2 {
				t.Fatalf("strays counted %v, want the two stray prefixes", sn.appStrays)
			}
			if got, want := readWalk(t, sn.Store(s), f), readWalk(t, s, f); !reflect.DeepEqual(got.Records, want.Records) {
				t.Fatalf("records over the snapshot %v, over the bucket %v", got.Records, want.Records)
			}
			// A later change still refreshes.
			f.record(t, s, f.acct[1], "docs", "two")
			sn2 := mustRefresh(t, v)
			if !sn2.Complete || len(viewHosts(t, sn2.Store(s))) != 6 {
				t.Fatalf("refresh after a stray: complete %v hosts %v", sn2.Complete, viewHosts(t, sn2.Store(s)))
			}
		})
	}
}

// panickyStore panics on reading one key, as a bug below the view would.
type panickyStore struct {
	*viewCountingStore
	mu  sync.Mutex
	key string
}

func (s *panickyStore) set(k string) { s.mu.Lock(); s.key = k; s.mu.Unlock() }

func (s *panickyStore) check(key string) {
	s.mu.Lock()
	k := s.key
	s.mu.Unlock()
	if key == k {
		panic("read of " + key)
	}
}

func (s *panickyStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.check(key)
	return s.viewCountingStore.Get(ctx, key)
}

func (s *panickyStore) GetIfChanged(ctx context.Context, key, etag string) ([]byte, string, bool, error) {
	s.check(key)
	return s.viewCountingStore.GetIfChanged(ctx, key, etag)
}

// A panic on a walk or refresh worker never leaves the view's goroutines: a
// panic reading one app fails that scope, a panic anywhere else fails the
// call, and either way the snapshot stops vouching (not Complete), so every
// caller reads the bucket as an unarmed binary does. Once the panic stops,
// the next Refresh serves again.
func TestViewPanicFailsTheScopeNotTheProcess(t *testing.T) {
	t.Parallel()
	for _, bucket := range []bool{false, true} {
		t.Run(fmt.Sprintf("bucket=%v", bucket), func(t *testing.T) {
			t.Parallel()
			f := newViewFixture(t, bucket, true)
			s := &panickyStore{viewCountingStore: f.live}
			v := NewRecordView(s, release.NewChangeWatch(s))
			a := f.acct[0]

			// One app's record: that scope fails, the walk does not.
			s.set(RecordKey(a, "shop", viewRecord(a, "shop", "one").Host))
			if err := v.Rebuild(ctx); err != nil {
				t.Fatalf("a panic in one app failed the walk: %v", err)
			}
			if sn := v.Snapshot(); sn == nil || sn.Complete {
				t.Fatal("a scope that panicked was published as complete")
			}
			assertPanickedAppUnknown(t, v.Snapshot().Store(s), a, "shop")

			// An account manifest, read outside any app scope: the call fails.
			s.set(accountManifestKey(f.acct[1]))
			if err := v.Rebuild(ctx); err == nil || !strings.Contains(err.Error(), "panicked") {
				t.Fatalf("Rebuild over a panicking read: %v", err)
			}
			if sn := v.Snapshot(); sn == nil || sn.Complete {
				t.Fatal("a walk that panicked left a complete snapshot published")
			}
			if err := v.Refresh(ctx); err == nil {
				t.Fatal("Refresh walked over the panicking read without an error")
			}

			s.set("")
			if sn := mustRefresh(t, v); !sn.Complete {
				t.Fatal("the view did not recover once the panic stopped")
			}
			assertMatchesWalk(t, f, v.Snapshot())

			// A panic re-reading one moved scope on Refresh fails that scope
			// only: the refresh returns, the snapshot is not Complete, and the
			// app answers a failure rather than absent.
			f.record(t, s, f.acct[1], "docs", "two")
			s.set(RecordKey(f.acct[1], "docs", viewRecord(f.acct[1], "docs", "two").Host))
			if err := v.Refresh(ctx); err != nil {
				t.Fatalf("a panic in one scope failed the refresh: %v", err)
			}
			sn := v.Snapshot()
			if sn.Complete {
				t.Fatal("a scope that panicked on refresh was published as complete")
			}
			assertPanickedAppUnknown(t, sn.Store(s), f.acct[1], "docs")
			s.set("")
			if sn := mustRefresh(t, v); !sn.Complete {
				t.Fatal("the scope was not re-read once the panic stopped")
			}
			assertMatchesWalk(t, f, v.Snapshot())
		})
	}
}

// forEach raises a worker's panic again on the caller's goroutine, after
// every worker has finished, so the caller can recover it.
func TestForEachRaisesWorkerPanicOnCaller(t *testing.T) {
	t.Parallel()
	var done sync.Map
	got := func() (r any) {
		defer func() { r = recover() }()
		forEach([]string{"a", "b", "c", "d"}, func(it string) {
			defer done.Store(it, true)
			if it == "c" {
				panic("boom")
			}
		})
		return nil
	}()
	p, ok := got.(*forEachPanic)
	if !ok || p.Item != "c" || p.Value != "boom" || len(p.Stack) == 0 {
		t.Fatalf("recovered %#v, want the worker's panic over c", got)
	}
	for _, it := range []string{"a", "b", "c", "d"} {
		if _, ok := done.Load(it); !ok {
			t.Fatalf("forEach raised before %s finished", it)
		}
	}
}

// assertPanickedAppUnknown checks that an app whose read panicked is held as
// unknown over the snapshot, never as absent: a strict reader fails, a
// tolerant one reports incomplete, and its manifests and records answer an
// error rather than not-found.
func assertPanickedAppUnknown(t *testing.T, s release.Store, acct, app string) {
	t.Helper()
	if _, _, err := ListAllRecordsStrict(ctx, s); err == nil {
		t.Fatal("a strict read over the panicked app succeeded")
	}
	if _, complete, err := ListAllRecordsTolerant(ctx, s); err == nil && complete {
		t.Fatal("a tolerant read over the panicked app reported complete")
	}
	if _, err := GetManifest(ctx, s, acct, app); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the panicked app's manifest answered %v, want a read failure", err)
	}
	if _, _, err := s.Get(ctx, RecordKey(acct, app, viewRecord(acct, app, "one").Host)); err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a record of the panicked app answered %v, want a read failure", err)
	}
}
