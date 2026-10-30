package console

import (
	"context"
	"errors"
	"testing"

	"github.com/carlosframework/platform/internal/hostactors"
	"github.com/carlosframework/platform/internal/hostfloor"
	"github.com/carlosframework/platform/internal/release"
)

// noActivations fails the test if the roster holds any reservation.
func noActivations(t *testing.T, d hostactors.Directory) {
	t.Helper()
	o, err := d.Read(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Roster.Activations) != 0 {
		t.Fatalf("a reservation was made: %v", o.Roster.Activations)
	}
}

func currentVersion(t *testing.T, s *Server, d hostactors.Directory) string {
	t.Helper()
	p, _, err := release.GetSystemPointer(t.Context(), d.Store, d.PublicKey, "router", "stable")
	if err != nil {
		t.Fatal(err)
	}
	return p.Current.Version
}

// [Task 15 round 4] A channel at the rootfs floor is never promoted or
// rolled back below it, or to a release whose version does not parse,
// without the override, and the refusal comes before any activation
// reservation exists, so no box is handed a pointer and nothing is left
// to settle.
func TestRootfsFloorRefusesBeforeReservation(t *testing.T) {
	s, d, target := activationFixtureAt(t, "v0.29.0", "v0.28.25", "v0.28.0")
	want := "stable runs v0.29.0, so it takes only v0.29.0 or later, the releases that run rootfs instances. v0.28.25 is not one. to move it there anyway, pass --allow-below-rootfs-floor"
	if _, err := s.promoteHostUpdate(t.Context(), target, "router", "stable", release.SystemPromoteOptions{}); !errors.Is(err, errRootfsFloorPromotion) || err.Error() != want {
		t.Fatalf("promote below the floor = %v\nwant %q", err, want)
	}
	noActivations(t, d)
	if _, err := s.rollbackHostUpdate(t.Context(), "router", "stable", "operator", false, false, false); !errors.Is(err, errRootfsFloorPromotion) || err.Error() != want {
		t.Fatalf("rollback below the floor = %v\nwant %q", err, want)
	}
	noActivations(t, d)
	if v := currentVersion(t, s, d); v != "v0.29.0" {
		t.Fatalf("the pointer moved to %s", v)
	}
	for target, refused := range map[string]bool{"4f3c2a1": true, "": true, "v0.28.99": true, "v0.29.0": false, "v0.30.1": false} {
		_, err := s.systemFloorGate(t.Context(), "router", "stable", target, false, false, false)
		if errors.Is(err, errRootfsFloorPromotion) != refused {
			t.Errorf("systemFloorGate(%q) = %v, refused want %v", target, err, refused)
		}
	}
	// A channel with no pointer yet has nothing to protect.
	if _, err := s.systemFloorGate(t.Context(), "router", "canary", "v0.28.25", false, false, false); err != nil {
		t.Errorf("a channel with no pointer = %v", err)
	}

	// With the override the promotion reserves and publishes, and the
	// pointer records it.
	p, err := s.promoteHostUpdate(t.Context(), target, "router", "stable", release.SystemPromoteOptions{AllowBelowRootfsFloor: true})
	if err != nil {
		t.Fatal(err)
	}
	if p.Current.Version != "v0.28.25" || !p.AllowBelowRootfsFloor {
		t.Fatalf("the override's promotion = %+v", p)
	}
}

// A channel below the floor moves as before, with or without the override.
func TestRootfsFloorLeavesAChannelBelowItAlone(t *testing.T) {
	s, _, target := activationFixtureAt(t, "v0.28.20", "v0.28.25", "v0.28.0")
	if p, err := s.promoteHostUpdate(t.Context(), target, "router", "stable", release.SystemPromoteOptions{}); err != nil || p.Current.Version != "v0.28.25" {
		t.Fatalf("promote below the floor from below it = %+v, %v", p, err)
	}
}

// [Task 15 round 4] The override is part of the reservation's request:
// a retry whose override differs from a pending reservation is refused,
// never handed its signed pointer. Both transitions, for a promote and a
// rollback, each after a failed publication and a console restart. The
// channel is below the floor, so only the request identity tells the two
// requests apart.
func TestRootfsFloorOverrideIsPartOfTheRequest(t *testing.T) {
	for _, first := range []bool{true, false} {
		for _, mode := range []string{"promote", "rollback"} {
			t.Run(mode, func(t *testing.T) {
				s, d, target := activationFixtureAt(t, "v0.28.20", "v0.28.25", "v0.28.0")
				move := func(s *Server, allow bool) (*release.SystemPointer, error) {
					if mode == "rollback" {
						return s.rollbackHostUpdate(t.Context(), "router", "stable", "operator", allow, false, false)
					}
					return s.promoteHostUpdate(t.Context(), target, "router", "stable", release.SystemPromoteOptions{AllowBelowRootfsFloor: allow})
				}
				// The first request reserves, and its publication fails.
				s.cfg.Releases = &activationFaultStore{Store: d.Store, fail: true}
				if _, err := move(s, first); err == nil {
					t.Fatal("the failed publication succeeded")
				}
				o, err := d.Read(t.Context())
				if err != nil || len(o.Roster.Activations) != 1 {
					t.Fatalf("after the failed publication: %v, %v", o.Roster.Activations, err)
				}
				// A restarted console, the other override: refused.
				restarted := &Server{cfg: s.cfg}
				restarted.cfg.Releases = d.Store
				var held activationHeldError
				if _, err := move(restarted, !first); !errors.As(err, &held) {
					t.Fatalf("allow %v after a held allow %v = %v, want the held reservation's refusal", !first, first, err)
				}
				if v := currentVersion(t, restarted, d); v != "v0.28.20" {
					t.Fatalf("the refused retry published: the pointer is at %s", v)
				}
				// The same override publishes the held reservation, as signed.
				p, err := move(restarted, first)
				if err != nil {
					t.Fatal(err)
				}
				if p.Current.Version != "v0.28.25" || p.AllowBelowRootfsFloor != first {
					t.Fatalf("the held reservation published %+v, want v0.28.25 with override %v", p, first)
				}
			})
		}
	}
}

// interleavingStore runs between once, just before the second read of the
// stable pointer: after the console's floor check read it and before the
// preparation reads it again.
type interleavingStore struct {
	release.Store
	reads   int
	between func()
}

func (s *interleavingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == release.SystemPointerKey("router", "stable") {
		s.reads++
		if s.reads == 2 && s.between != nil {
			s.between()
		}
	}
	return s.Store.Get(ctx, key)
}

// unreserved removes the host floor and its authorization, the legacy mode
// in which promotions publish without an activation reservation.
func unreserved(t *testing.T, d hostactors.Directory) {
	t.Helper()
	for _, key := range []string{hostfloor.Key, hostfloor.AuthKey} {
		if err := d.Store.Delete(t.Context(), key); err != nil {
			t.Fatal(err)
		}
	}
}

// [Whole-branch review P1-3] The floor decision binds the pointer
// snapshot it judged. A below-floor request checks against v0.28.20 and
// passes; another console then moves the channel to v0.29.0; the request
// resumes and must not publish over the newer pointer. Promote and
// rollback, through an activation reservation and through the unreserved
// fallback.
func TestRootfsFloorBindsTheJudgedPointer(t *testing.T) {
	for _, mode := range []string{"promote", "rollback"} {
		for _, reserved := range []bool{true, false} {
			name := mode + "/unreserved"
			if reserved {
				name = mode + "/reserved"
			}
			t.Run(name, func(t *testing.T) {
				s, d, target := activationFixtureAt(t, "v0.28.20", "v0.28.25", "v0.28.0")
				if !reserved {
					unreserved(t, d)
				}
				floor := target
				floor.Version, floor.ReleaseTag, floor.Source = "v0.29.0", "v0.29.0", "release:v0.29.0"
				floor.Artifacts = map[string]release.SystemArtifact{"linux-amd64": {Key: release.SystemArtifactKey("v0.29.0", "linux-amd64"), SHA256: target.Artifacts["linux-amd64"].SHA256}}
				promoted := false
				s.cfg.Releases = &interleavingStore{Store: d.Store, between: func() {
					if _, err := release.PromoteSystem(context.Background(), d.Store, release.RootSigner(s.cfg.Key), "router", "stable", floor, release.SystemPromoteOptions{}); err != nil {
						t.Errorf("the other console's promotion: %v", err)
					}
					promoted = true
				}}
				var err error
				if mode == "rollback" {
					_, err = s.rollbackHostUpdate(t.Context(), "router", "stable", "operator", false, false, false)
				} else {
					_, err = s.promoteHostUpdate(t.Context(), target, "router", "stable", release.SystemPromoteOptions{})
				}
				if !promoted {
					t.Fatal("the interleaving never ran: the request read the pointer once")
				}
				if !errors.Is(err, release.ErrCASConflict) {
					t.Fatalf("the resumed request = %v, want a CAS conflict", err)
				}
				if v := currentVersion(t, s, d); v != "v0.29.0" {
					t.Fatalf("the resumed request published over v0.29.0: the pointer is at %s", v)
				}
				noActivations(t, d)
			})
		}
	}
}

// [Whole-branch review P2-4] An unreserved rollback carries the operator's
// override onto the signed pointer, as the reserved one does.
func TestRootfsFloorUnreservedRollbackKeepsTheOverride(t *testing.T) {
	s, d, _ := activationFixtureAt(t, "v0.29.0", "v0.28.25", "v0.28.0")
	unreserved(t, d)
	p, err := s.rollbackHostUpdate(t.Context(), "router", "stable", "operator", true, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if p.Current.Version != "v0.28.25" || !p.AllowBelowRootfsFloor {
		t.Fatalf("the unreserved rollback published %+v, want v0.28.25 with the override", p)
	}
	signed, _, err := release.GetSystemPointer(t.Context(), d.Store, d.PublicKey, "router", "stable")
	if err != nil || !signed.AllowBelowRootfsFloor {
		t.Fatalf("the signed pointer lost the override: %+v, %v", signed, err)
	}
}
