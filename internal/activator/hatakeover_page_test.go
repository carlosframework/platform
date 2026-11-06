package activator

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

func TestTakeoverPageHourlyPerHost(t *testing.T) {
	var state takeoverState
	now := time.Now()
	var claims atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if state.claimPage("shop.example.com", now) {
				claims.Add(1)
			}
		})
	}
	wg.Wait()
	if claims.Load() != 1 {
		t.Fatalf("concurrent pages=%d", claims.Load())
	}
	if state.claimPage("shop.example.com", now.Add(time.Hour-time.Nanosecond)) {
		t.Fatal("paged within the hour")
	}
	if !state.claimPage("shop.example.com", now.Add(time.Hour)) {
		t.Fatal("hourly retry suppressed")
	}
	if !state.claimPage("other.example.com", now) {
		t.Fatal("another host suppressed")
	}
}

// A finalizer refused because its scan context ran out still pages: the
// send gets a fresh, bounded context of its own.
func TestTakeoverPageSurvivesSpentScanContext(t *testing.T) {
	var got []string
	b := &ExecBackend{ServedPools: eligibleSharedPools, Page: func(ctx context.Context, level, subject, body string) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Error("page context has no deadline")
		}
		got = append(got, subject)
		return nil
	}}
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), adoptionCauseKey{}, "box-a"))
	cancel()
	b.reportTakeover(ctx, registry.Route{Host: "shop.example.com"}, "i-0123456789abcdef0", false, context.Canceled)
	if len(got) != 1 {
		t.Fatalf("pages=%d, want 1 despite the spent scan context", len(got))
	}
}
