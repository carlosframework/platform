package console

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/status"
)

// #1761: every other readiness test hands the console a heartbeat with
// RootfsReady set by hand, which is how no managed box could ever become
// ready without a test noticing. These read heartbeats the box's own code
// produced (internal/host managedoverlap_linux_test.go: the host.env managed
// boot installs, swapArming, armRollout over the fleet door, the rootfs
// probe and one status tick; UPDATE_MANAGED_HEARTBEAT=1 there rewrites
// them). Only fields these tests are not about are set here: the tick's
// clock, the label this fixture's box enrolled under, and the release the
// version check compares (the box test publishes none).
func realManagedBeat(t *testing.T, name string, b managedBox, now time.Time) status.Box {
	t.Helper()
	raw, err := os.ReadFile("../host/testdata/managed-heartbeat/" + name)
	if err != nil {
		t.Fatal(err)
	}
	var beat status.Box
	if err := json.Unmarshal(raw, &beat); err != nil {
		t.Fatal(err)
	}
	if beat.Metrics == nil {
		t.Fatalf("%s carries no metrics", name)
	}
	beat.GeneratedAt, beat.Label, beat.Metrics.Release = now, b.Label, "v0.34.0"
	return beat
}

// The heartbeat of a box booted from today's managed host.env passes
// rootfs_ready, and with it all six checks: the box becomes ready.
func TestManagedReadinessFromRealHeartbeat(t *testing.T) {
	s, b, now := readyFixture(t)
	readyBeat(t, s, b, realManagedBeat(t, "overlap.json", b, now))
	c, err := s.managedReadiness(context.Background(), b, now)
	if err != nil {
		t.Fatal(err)
	}
	if c["rootfs_ready"].State != "pass" {
		t.Fatalf("rootfs_ready %+v: a managed box booted from its own host.env never becomes ready", c["rootfs_ready"])
	}
	if !managedChecksPass(c) {
		t.Fatalf("checks %+v", c)
	}
	if b = workerStep(t, s, now.Add(time.Minute)); b.State != "ready" {
		t.Fatalf("state %q, checks %+v", b.State, b.Checks)
	}
}

// The heartbeat of a box whose host.env lacks CARLOS_SWAP (managed boot
// before #1761) names its blocked rule, and `carlos fleets show` prints it
// as rootfs_ready's pending reason (fleets_managed.go prints Reason).
func TestManagedReadinessRootfsBlockedReason(t *testing.T) {
	s, b, now := readyFixture(t)
	readyBeat(t, s, b, realManagedBeat(t, "no-swap.json", b, now))
	want := managedCheck{State: "pending", Reason: "box reports rootfs blocked: overlap-swaps"}
	c, err := s.managedReadiness(context.Background(), b, now)
	if err != nil || c["rootfs_ready"] != want {
		t.Fatalf("rootfs_ready %+v (%v), want %+v", c["rootfs_ready"], err, want)
	}
	b = workerStep(t, s, now.Add(time.Minute))
	if b.State == "ready" || b.Checks["rootfs_ready"] != want {
		t.Fatalf("persisted %q %+v", b.State, b.Checks["rootfs_ready"])
	}
	view, err := s.managedFleetView(context.Background(), b.Account, b.Fleet, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := showBox(t, view, b.Label).Checks["rootfs_ready"]; got != want {
		t.Fatalf("fleets show rootfs_ready %+v, want %+v", got, want)
	}
}

// Astra #1761 R1 P1-1: a box whose placement passed but whose scheduler
// refused to arm (its failure book could not be saved) refuses managed
// starts; its own heartbeat keeps it pending, with the refusal as reason.
func TestManagedReadinessRefusedArming(t *testing.T) {
	s, b, now := readyFixture(t)
	readyBeat(t, s, b, realManagedBeat(t, "book-unreadable.json", b, now))
	want := managedCheck{State: "pending", Reason: "box reports rootfs blocked: failure-book-unreadable"}
	c, err := s.managedReadiness(context.Background(), b, now)
	if err != nil || c["rootfs_ready"] != want {
		t.Fatalf("rootfs_ready %+v (%v), want %+v", c["rootfs_ready"], err, want)
	}
	if b = workerStep(t, s, now.Add(time.Minute)); b.State == "ready" || b.Checks["rootfs_ready"] != want {
		t.Fatalf("persisted %q %+v", b.State, b.Checks["rootfs_ready"])
	}
}

// The box writes rootfs_blocked, so only a check word reaches the reason.
func TestManagedRootfsPendingWord(t *testing.T) {
	for word, ok := range map[string]bool{
		"overlap-swaps": true, "claim-control": true, "nested": true, "rootfs-probe": true, "mountpoint-data": true,
		"overlap-unarmed": true, "startup-sweep": true, "failure-book-unreadable": true, "no-deploy-store": true, "no-release-key": true,
		"": false, "Overlap": false, "a b": false, "x\nfleet ready": false, "-x": false, "x-": false, "a--b": false,
		"a/b": false, strings.Repeat("a", 65): false,
	} {
		got := managedRootfsPending(word)
		if got.State != "pending" || (got.Reason != "") != ok {
			t.Errorf("%q: %+v", word, got)
		}
		if ok && got.Reason != "box reports rootfs blocked: "+word {
			t.Errorf("%q: reason %q", word, got.Reason)
		}
	}
}
