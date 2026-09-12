package host

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// TestNestedGateRefusesOnAMissingMount pins the first half of the isolated
// wake gate (design §8.5): the three nosymfollow mounts are checked in
// order, and the first one that is missing (or errors) names itself in the
// refusal rather than the gate silently moving on to /ready.
func TestNestedGateRefusesOnAMissingMount(t *testing.T) {
	mounts := func(mountpoint string) (bool, error) {
		if mountpoint == "/run/carlos/instances" {
			return false, nil
		}
		return true, nil
	}
	readyCalled := false
	ready := func(context.Context) error { readyCalled = true; return nil }
	err := nestedGate(mounts, ready)()
	if err == nil || !strings.Contains(err.Error(), "/run/carlos/instances") {
		t.Fatalf("nestedGate() = %v, want an error naming /run/carlos/instances", err)
	}
	if readyCalled {
		t.Fatal("nestedGate called /ready after a mount already refused the wake")
	}
}

// TestNestedGateRefusesOnAMountCheckError pins the same refusal for a
// mounts func that itself errors (an unreadable /proc/self/mountinfo, in
// production), rather than nestedGate treating an error as "not mounted"
// silently or panicking on it.
func TestNestedGateRefusesOnAMountCheckError(t *testing.T) {
	wantErr := errors.New("read mountinfo: permission denied")
	mounts := func(string) (bool, error) { return false, wantErr }
	err := nestedGate(mounts, func(context.Context) error { return nil })()
	if err == nil || !strings.Contains(err.Error(), wantErr.Error()) {
		t.Fatalf("nestedGate() = %v, want it to carry %v", err, wantErr)
	}
}

// TestNestedGatePassesMountsThenChecksReady pins the second half: once
// every mount checks out, the gate's answer is exactly whatever /ready
// says — refused when the control service is not ready, allowed when it is.
func TestNestedGatePassesMountsThenChecksReady(t *testing.T) {
	mounts := func(string) (bool, error) { return true, nil }

	wantErr := errors.New("instance control: box not ready")
	gate := nestedGate(mounts, func(context.Context) error { return wantErr })
	if err := gate(); err != wantErr {
		t.Fatalf("nestedGate() = %v, want the /ready error %v", err, wantErr)
	}

	gate = nestedGate(mounts, func(context.Context) error { return nil })
	if err := gate(); err != nil {
		t.Fatalf("nestedGate() = %v, want nil once every mount and /ready both pass", err)
	}
}
