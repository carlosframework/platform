package billing

import (
	"context"
	"errors"
	"testing"
	"time"
)

// fakeMono is a monotonic source a test moves by hand.
type fakeMono struct{ d time.Duration }

func (m *fakeMono) read() time.Duration { return m.d }

func TestClockFreshObservation(t *testing.T) {
	mono := &fakeMono{d: 5 * time.Second}
	rec := &ClockRecorder{Monotonic: mono.read}
	ctx := WithClock(context.Background(), rec)
	date := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	ObserveDate(ctx, date)

	mono.d += 20 * time.Second
	got, err := rec.Now()
	if err != nil || !got.Equal(date.Add(20*time.Second)) {
		t.Fatalf("Now = %v, %v; want %v", got, err, date.Add(20*time.Second))
	}

	// Exactly 60 s old is still provider time.
	mono.d += 40 * time.Second
	if got, err := rec.Now(); err != nil || !got.Equal(date.Add(60*time.Second)) {
		t.Fatalf("at 60 s: Now = %v, %v", got, err)
	}

	// A later observation replaces the earlier one.
	later := date.Add(time.Hour)
	ObserveDate(ctx, later)
	if got, err := rec.Now(); err != nil || !got.Equal(later) {
		t.Fatalf("after a second observation: Now = %v, %v; want %v", got, err, later)
	}
}

func TestClockStaleObservation(t *testing.T) {
	mono := &fakeMono{}
	rec := &ClockRecorder{Monotonic: mono.read}
	ctx := WithClock(context.Background(), rec)
	ObserveDate(ctx, time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC))
	mono.d = 61 * time.Second
	if _, err := rec.Now(); !errors.Is(err, ErrNoProviderTime) {
		t.Fatalf("61 s stale: err = %v, want ErrNoProviderTime", err)
	}
}

func TestClockNoRecorder(t *testing.T) {
	// No recorder on the context: observing is a no-op and must not panic.
	ObserveDate(context.Background(), time.Now())

	// A recorder that never saw a response has no provider time.
	rec := &ClockRecorder{}
	if _, err := rec.Now(); !errors.Is(err, ErrNoProviderTime) {
		t.Fatalf("empty recorder: err = %v, want ErrNoProviderTime", err)
	}
	// A recorder on one context does not see another context's responses.
	ObserveDate(WithClock(context.Background(), &ClockRecorder{}), time.Now())
	if _, err := rec.Now(); !errors.Is(err, ErrNoProviderTime) {
		t.Fatalf("other context: err = %v", err)
	}
}

func TestClockHeaderless(t *testing.T) {
	// A response with no Date header gives the adapter a zero time: it is
	// not an observation, and it does not erase an earlier one.
	mono := &fakeMono{}
	rec := &ClockRecorder{Monotonic: mono.read}
	ctx := WithClock(context.Background(), rec)
	ObserveDate(ctx, time.Time{})
	if _, err := rec.Now(); !errors.Is(err, ErrNoProviderTime) {
		t.Fatalf("headerless only: err = %v, want ErrNoProviderTime", err)
	}
	date := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	ObserveDate(ctx, date)
	mono.d = 10 * time.Second
	ObserveDate(ctx, time.Time{})
	if got, err := rec.Now(); err != nil || !got.Equal(date.Add(10*time.Second)) {
		t.Fatalf("headerless after a date: Now = %v, %v", got, err)
	}
}

// The zero recorder uses the process's monotonic clock.
func TestClockDefaultMonotonic(t *testing.T) {
	rec := &ClockRecorder{}
	date := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	ObserveDate(WithClock(context.Background(), rec), date)
	got, err := rec.Now()
	if err != nil || got.Before(date) || got.After(date.Add(5*time.Second)) {
		t.Fatalf("Now = %v, %v", got, err)
	}
}
