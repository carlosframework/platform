package host

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestReplicaHealthRetryLogsOnceAndBacksOff(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	calls, logs := 0, 0
	var delays []time.Duration
	retryReplicaHealth(ctx, func() error { calls++; return os.ErrPermission }, func(error) { logs++ }, func(ctx context.Context, d time.Duration) bool {
		delays = append(delays, d)
		if len(delays) == 15 {
			cancel()
			return false
		}
		return true
	})
	if calls != 15 || logs != 1 {
		t.Fatalf("calls=%d logs=%d", calls, logs)
	}
	want := time.Second
	for _, delay := range delays {
		if delay != want {
			t.Fatalf("backoff=%v want %v", delay, want)
		}
		want = min(want*2, 30*time.Second)
	}
	if delays[len(delays)-1] != 30*time.Second {
		t.Fatal("retry cap not reached")
	}
}

func TestReplicaHealthRetryStopsOnCleanReturn(t *testing.T) {
	calls := 0
	retryReplicaHealth(t.Context(), func() error { calls++; return nil }, func(error) { t.Fatal("clean return logged") }, func(context.Context, time.Duration) bool { t.Fatal("clean return retried"); return false })
	if calls != 1 {
		t.Fatalf("calls=%d", calls)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	retryReplicaHealth(ctx, func() error { t.Fatal("cancelled service started"); return nil }, func(error) { t.Fatal("cancelled service logged") }, func(context.Context, time.Duration) bool { t.Fatal("cancelled service retried"); return false })
}
