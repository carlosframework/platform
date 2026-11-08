package host

import (
	"testing"
	"time"
)

func TestAgentNoCensusShutdownBudget(t *testing.T) {
	startup, duties := make(chan struct{}), make(chan struct{})
	cancelled := make(chan struct{})
	go func() { <-cancelled; time.Sleep(200 * time.Millisecond); close(startup); close(duties) }()
	began := time.Now()
	ctx, cancel, err := joinAgentShutdown(time.Now().Add(90*time.Second), nil, nil, nil, func() { close(cancelled) }, startup, duties)
	defer cancel()
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(began) < 200*time.Millisecond {
		t.Fatal("did not join delayed duties")
	}
	deadline, ok := ctx.Deadline()
	if !ok || time.Until(deadline) < 59950*time.Millisecond || ctx.Err() != nil {
		t.Fatal("no-census shutdown lost its fresh 60 seconds", deadline, ctx.Err())
	}
}

func TestAgentShutdownDeadlineIncludesStartupJoin(t *testing.T) {
	startup, duties := make(chan struct{}), make(chan struct{})
	signalAt := time.Now().Add(-agentShutdownBudget + 100*time.Millisecond)
	deadline := signalAt.Add(agentShutdownBudget)
	cancelled := false
	ctx, cancel, err := joinAgentShutdown(deadline, nil, nil, nil, func() { cancelled = true }, startup, duties)
	defer cancel()
	if err != nil {
		t.Fatal(err)
	}
	got, ok := ctx.Deadline()
	if !cancelled || !ok || !got.Equal(deadline) {
		t.Fatalf("cancelled=%v deadline=%s want=%s", cancelled, got, deadline)
	}
	if ctx.Err() == nil {
		t.Fatal("startup join did not consume remaining shutdown time")
	}
	if time.Now().After(deadline.Add(500 * time.Millisecond)) {
		t.Fatal("startup join exceeded absolute deadline")
	}
}

func TestAgentShutdownExpiredDeadline(t *testing.T) {
	deadline := time.Now().Add(-time.Second)
	began := time.Now()
	ctx, cancel, err := joinAgentShutdown(deadline, nil, nil, nil, func() {}, make(chan struct{}), make(chan struct{}))
	defer cancel()
	if err != nil || ctx.Err() == nil {
		t.Fatalf("err=%v context error=%v", err, ctx.Err())
	}
	got, _ := ctx.Deadline()
	if !got.Equal(deadline) || time.Since(began) > 500*time.Millisecond {
		t.Fatalf("expired deadline extended: %s", got)
	}
}
