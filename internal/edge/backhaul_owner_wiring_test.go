package edge_test

import (
	"testing"

	"github.com/carlosframework/platform/internal/edge"
)

func TestDoorBackhaulHolderOwner(t *testing.T) {
	for _, tc := range []struct {
		field string
		value any
	}{
		{"account", "other"},
		{"app", "other"},
		{"alias", true},
		{"target_host", "other.forward.test"},
		{"name", "*.forward.test"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			svc, rt, bucket, _ := backhaulHeldService(t, "betty")
			s := edge.NewBackhaulHolderScene(t, bucket, svc, rt)
			s.SetBackhaulRouteOwner(t, true, rt.Account, rt.App)
			if status, _, _ := s.Request(t, "GET", "/", ""); status != 200 {
				t.Fatalf("learn holder: %d", status)
			}
			s.FirstApp(t)
			s.SetBackhaulOwner(t, "annie", tc.field, tc.value)
			s.HolderFile(t, "hosts", map[string]any{})
			account, app := rt.Account, rt.App
			if tc.field == "account" {
				account = "other"
			} else if tc.field == "app" {
				app = "other"
			}
			s.SetBackhaulRouteOwner(t, false, account, app)
			beforeA, beforeB := s.Counts()
			status, body := s.DoorRequest(t, account, app)
			a, b := s.Counts()
			if status != 200 || body != "first|"+rt.Host+"|/" || a != beforeA+1 || b != beforeB {
				t.Fatalf("door reached old owner's holder: status=%d body=%q requests=%d/%d, want first only", status, body, a-beforeA, b-beforeB)
			}
		})
	}
}

func TestDoorBackhaulAlternativeOwnerRefresh(t *testing.T) {
	for _, suspect := range []bool{true, false} {
		for _, tc := range []struct {
			field string
			value any
		}{
			{"account", "other"},
			{"app", "other"},
			{"alias", true},
			{"target_host", "other.forward.test"},
			{"name", "*.forward.test"},
		} {
			name := "connect/" + tc.field
			if suspect {
				name = "suspect/" + tc.field
			}
			t.Run(name, func(t *testing.T) {
				svc, rt, bucket, _ := backhaulHeldService(t, "betty")
				s := edge.NewBackhaulHolderScene(t, bucket, svc, rt)
				s.FirstApp(t)
				wantStatus := 200
				if !suspect {
					// No alternative of the old owner: the sender hold is
					// off, for today's 502 at once.
					edge.SetBackhaulHoldFor(t, 0)
					s.FailBackhaulDial(t, false)
					wantStatus = 502
				}
				status, body := s.DoorAfterOwnerRefresh(t, rt.Account, rt.App, tc.field, tc.value, suspect)
				a, b := s.Counts()
				if status != wantStatus || b != 0 || (suspect && (a != 1 || body != "first|"+rt.Host+"|/")) {
					t.Fatalf("owner refresh changed door destination: status=%d body=%q requests=%d/%d, want status %d and no holder request", status, body, a, b, wantStatus)
				}
			})
		}
	}
}

func TestDoorBackhaulSameOwnerSubstitutions(t *testing.T) {
	for _, mode := range []string{"holder", "connect"} {
		t.Run(mode, func(t *testing.T) {
			svc, rt, bucket, _ := backhaulHeldService(t, "betty")
			s := edge.NewBackhaulHolderScene(t, bucket, svc, rt)
			if mode == "holder" {
				if status, _, _ := s.Request(t, "GET", "/", ""); status != 200 {
					t.Fatalf("learn holder: %d", status)
				}
			} else {
				s.FailBackhaulDial(t, false)
			}
			beforeA, beforeB := s.Counts()
			// The second connect case uses the suspect preference learned by the first.
			for i := int64(1); i <= 2; i++ {
				status, body := s.DoorRequest(t, rt.Account, rt.App)
				a, b := s.Counts()
				if status != 200 || body != "holder|"+rt.Host+"|/" || a != beforeA || b != beforeB+i {
					t.Fatalf("same owner substitution: status=%d body=%q requests=%d/%d", status, body, a-beforeA, b-beforeB)
				}
			}
		})
	}
}

func TestBackhaulAssetBypassOwnerRefresh(t *testing.T) {
	svc, rt, bucket, _ := backhaulHeldService(t, "betty")
	s := edge.NewBackhaulHolderScene(t, bucket, svc, rt)
	status, body := s.FarForwardAfterOwnerRefresh(t)
	a, b := s.Counts()
	if status != 200 || body != "holder|"+rt.Host+"|/" || a != 0 || b != 1 {
		t.Fatalf("asset bypass mixed old destination with new owner: status=%d body=%q requests=%d/%d", status, body, a, b)
	}
}
