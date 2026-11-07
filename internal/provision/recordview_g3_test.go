package provision

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

type g3RetryStore struct {
	*viewCountingStore
	key             string
	failures, reads int
	lastFailed      bool
	cancel          context.CancelFunc
	beforeRetry     func()
}

func (s *g3RetryStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == s.key && s.lastFailed {
		return nil, "", errors.New("transient record read (Get fallback)")
	}
	return s.viewCountingStore.Get(ctx, key)
}

func (s *g3RetryStore) GetIfChanged(ctx context.Context, key, etag string) ([]byte, string, bool, error) {
	if key == s.key {
		s.reads++
		s.lastFailed = s.failures > 0
		if s.reads == 2 && s.beforeRetry != nil {
			s.beforeRetry()
		}
		if s.failures > 0 {
			s.failures--
			if s.cancel != nil {
				s.cancel()
			}
			return nil, "", false, errors.New("transient record read")
		}
	}
	return s.viewCountingStore.GetIfChanged(ctx, key, etag)
}

func TestG3ViewRetryBoundAndCancellation(t *testing.T) {
	for _, mode := range []string{"once", "persistent", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			f := newViewFixture(t, true, true)
			s := &g3RetryStore{viewCountingStore: f.live}
			v := NewRecordView(s, release.NewChangeWatch(s))
			previous := mustRebuild(t, v)
			a := f.acct[0]
			scope := "apps/" + a + "/shop"
			generation := v.applied[scope]
			f.record(t, f.live, a, "shop", "three")
			s.key = RecordKey(a, "shop", "three.shop.example.com")
			s.failures = 1
			rctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if mode == "persistent" {
				s.failures = 100
			}
			if mode == "cancelled" {
				s.cancel = cancel
			}
			err := v.Refresh(rctx)
			sn := v.Snapshot()
			if mode == "cancelled" {
				if !errors.Is(err, context.Canceled) || s.reads != 1 {
					t.Fatalf("cancelled refresh: %v, reads %d", err, s.reads)
				}
			} else if err != nil || s.reads != 2 {
				t.Fatalf("refresh: %v, reads %d", err, s.reads)
			}
			if mode == "once" {
				if !sn.Complete || v.pending[scope] || v.applied[scope] <= generation {
					t.Fatal("successful retry not applied")
				}
				if !slices.Contains(viewHosts(t, sn.Store(s)), "three.shop.example.com") {
					t.Fatal("retry omitted new record")
				}
			} else {
				if sn.Complete || !v.pending[scope] || v.applied[scope] != generation {
					t.Fatal("failed scope was applied or lost")
				}
				if _, _, err := ListAllRecordsStrict(t.Context(), sn.Store(s)); err == nil {
					t.Fatal("strict consumer accepted failed scope")
				}
				s.failures, s.cancel = 0, nil
				if !mustRefresh(t, v).Complete {
					t.Fatal("pending scope did not recover on unchanged index")
				}
			}
			if !previous.Complete || slices.Contains(viewHosts(t, previous.Store(s)), "three.shop.example.com") {
				t.Fatal("retry mutated prior snapshot")
			}
		})
	}
}

func TestG3ViewRetryKeepsObservedGeneration(t *testing.T) {
	f := newViewFixture(t, true, true)
	s := &g3RetryStore{viewCountingStore: f.live}
	v := NewRecordView(s, release.NewChangeWatch(s))
	mustRebuild(t, v)
	a := f.acct[0]
	f.record(t, f.live, a, "shop", "three")
	s.key, s.failures = RecordKey(a, "shop", "three.shop.example.com"), 1
	s.beforeRetry = func() {
		f.record(t, f.live, a, "shop", "four")
		if _, err := v.Watch().Poll(t.Context()); err != nil {
			t.Error(err)
		}
	}
	sn := mustRefresh(t, v)
	observed, _ := v.Watch().Observed()
	scope := "apps/" + a + "/shop"
	if !sn.Complete || v.applied[scope] >= observed[scope] {
		t.Fatal("retry skipped a generation observed during the read")
	}
	if !slices.Contains(viewHosts(t, mustRefresh(t, v).Store(s)), "four.shop.example.com") {
		t.Fatal("next refresh lost concurrent write")
	}
}
