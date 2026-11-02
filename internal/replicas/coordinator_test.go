package replicas

import (
	"testing"
	"time"
)

func TestCoordinatorTermFencesLateResults(t *testing.T) {
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	old := Coordinator{Term: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Box: "box-a", BootID: "boot-a", ExpiresAt: now}
	next, err := ChangeCoordinator(&old, CoordinatorChange{Op: "acquire", Box: old.Box, BootID: old.BootID}, now)
	if err != nil {
		t.Fatal(err)
	}
	_, lateRenewErr := ChangeCoordinator(&next, CoordinatorChange{Op: "renew", Term: old.Term, Box: old.Box, BootID: old.BootID}, now)
	lateSuccessErr := CheckAuthority(&next, old.Term, old.Box, old.BootID, now)
	if old.Term == next.Term || lateSuccessErr == nil || lateRenewErr == nil {
		t.Fatal("expired term remained authoritative")
	}
}

func TestCoordinatorTimingAndBootFence(t *testing.T) {
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	lease, err := ChangeCoordinator(nil, CoordinatorChange{Op: "acquire", Box: "box-a", BootID: "boot-a"}, now)
	if err != nil || lease.ExpiresAt != now.Add(15*time.Minute) {
		t.Fatalf("lease: %+v %v", lease, err)
	}
	for _, change := range []CoordinatorChange{
		{Op: "acquire", Box: "box-a", BootID: "boot-b"},
		{Op: "renew", Term: lease.Term, Box: lease.Box, BootID: "boot-b"},
		{Op: "release", Term: lease.Term, Box: lease.Box, BootID: "boot-b"},
	} {
		if _, err := ChangeCoordinator(&lease, change, now); err == nil {
			t.Fatalf("accepted %+v", change)
		}
	}
	for _, op := range []string{"renew", "release"} {
		if _, err := ChangeCoordinator(&lease, CoordinatorChange{Op: op, Term: lease.Term, Box: lease.Box, BootID: lease.BootID}, lease.ExpiresAt); err == nil {
			t.Fatal("expired authority accepted")
		}
	}
}
