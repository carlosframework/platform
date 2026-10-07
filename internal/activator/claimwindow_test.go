package activator

import (
	"context"
	"errors"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"os/exec"
	"testing"
	"time"
)

func TestStartAdmittedPreparedInputsAndRestoreOutsideProbeWindow(t *testing.T) {
	manifest := &moves.InstallManifest{Op: "op", Host: "x.example", SnapshotVersion: "pinned"}
	inputs := &provision.MoveInputs{Release: "release", OverlayETag: "overlay"}
	policy := startPolicy{MaxStarts: 5, Window: time.Millisecond, Deadline: time.Now().Add(time.Minute), Probe: true, Prepared: manifest, Inputs: inputs}
	obs := hostclaim.Observed{Host: "x.example", ETag: "one", Claim: &hostclaim.Claim{Holder: &hostclaim.Holder{Location: "instances/x.example/inc", Session: 1, Generation: "one"}, Op: hostclaim.Op{Kind: "landing", ID: "op", Phase: "probing", Exec: "box"}}}
	work, _ := (hostwrite.Config{}).Select(t.Context(), obs.Host, "spawn")
	stop := errors.New("stop before kernel start")
	restored, materialized, journaled := false, false, false
	a := &Service{cfg: Config{HostWrites: hostwrite.Config{Enabled: true}, Claims: &ClaimRuntime{Box: "box", Read: func(context.Context, string) (hostclaim.Observed, error) { return obs, nil }, Prepare: func(ctx context.Context, rt registry.Route, got hostclaim.Observed, p startPolicy) (ClaimStart, error) {
		if p.Prepared != manifest || p.Inputs != inputs {
			t.Fatal("C1 inputs lost before preparation")
		}
		return ClaimStart{RoleLauncher: &RoleLaunch{}, CurrentAttempt: func() hostclaim.WakeRetryAttempt { return hostclaim.WakeRetryAttempt{} }, Host: obs.Host, Work: work, Identity: hostwrite.Identity{Config: "c", Release: "r"},
			OpenProbe: func(context.Context, time.Time) (time.Time, error) { journaled = true; return time.Now(), nil },
			Restore: func(ctx context.Context) error {
				restored = true
				deadline, ok := ctx.Deadline()
				if !ok || !deadline.Equal(policy.Deadline) {
					t.Fatal("restore consumed probe window")
				}
				time.Sleep(5 * policy.Window)
				return ctx.Err()
			},
			Materialize: func(context.Context) error { materialized = true; return stop }, Build: func() *exec.Cmd { return nil }, Ready: func(context.Context, *exec.Cmd) error { return nil },
			Reserve: func(context.Context, int) error { return nil }, Failed: func(context.Context, int) error { return nil }, Healthy: func(context.Context, int, *exec.Cmd) error { return nil }, Replicate: func(context.Context, string) (Rep, error) { return nil, nil }, Publish: func(context.Context, hostclaim.Observed) (hostclaim.Observed, error) { return obs, nil }, Retain: func(Proc, Rep, error) {},
		}, nil
	}}}}
	err := a.startAdmitted(t.Context(), &actEntry{host: obs.Host}, obs, policy)
	if !errors.Is(err, stop) || !restored || !materialized || journaled {
		t.Fatalf("err=%v restore=%v materialize=%v journal=%v", err, restored, materialized, journaled)
	}
	policy.Deadline = time.Now().Add(-time.Second)
	if err := a.startAdmitted(t.Context(), &actEntry{host: obs.Host}, obs, policy); !errors.Is(err, ErrAttemptOver) {
		t.Fatalf("cut deadline: %v", err)
	}
}

func TestClaimProbeWindowJournalsFirstStartAndSurvivesRetry(t *testing.T) {
	now := time.Unix(1000, 0)
	var saved time.Time
	policy := startPolicy{Probe: true, Window: 30 * time.Second, Deadline: now.Add(time.Minute)}
	journal := func(_ context.Context, proposed time.Time) (time.Time, error) {
		if saved.IsZero() {
			saved = proposed
		}
		return saved, nil
	}
	b := &probeWindow{policy: policy, now: func() time.Time { return now }}
	// Restore took longer than the window, but has not started the app.
	now = now.Add(40 * time.Second)
	if err := b.start(t.Context(), journal); err != nil {
		t.Fatal(err)
	}
	first := saved
	now = now.Add(time.Second)
	if err := b.start(t.Context(), journal); err != nil || saved != first {
		t.Fatal("retry reset", err, saved)
	}
	b = &probeWindow{policy: policy, now: func() time.Time { return now }}
	if err := b.start(t.Context(), journal); err != nil || b.opened != first {
		t.Fatal("restart reset", err, b.opened)
	}
	now = policy.Deadline
	if !errors.Is(b.result(nil), ErrAttemptOver) {
		t.Fatal("late readiness accepted after cut")
	}
	b.policy.Deadline = time.Time{}
	now = first.Add(policy.Window)
	if err := b.result(nil); !errors.Is(err, ErrAttemptOver) {
		t.Fatalf("late readiness ignored context: %v", err)
	}
	if err := b.start(t.Context(), journal); !errors.Is(err, ErrAttemptOver) {
		t.Fatalf("expired retry: %v", err)
	}
}
