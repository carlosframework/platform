package console

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostfloor"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// The fleet forward floor (fleet public routes spec §9, §8 test 11) mirrors
// the regional floor's tests (regionalfloor_test.go), with a fleet in the
// console's registry instead of a regional claim, and adds a channel's
// first publication, which this floor judges and the other two do not.
// Every channel here is above the rootfs and regional floors and holds no
// regional claim, so only the fleet judge can refuse unless a test says so.

// fpFloorWant is FPR-C02 for channel at from, moving to target.
func fpFloorWant(channel, from, target string) string {
	return fmt.Sprintf(consoleFleetFloorRefusal, channel, from, "v"+release.FleetForwardFloor.String(), target)
}

// fpFirstWant is FPR-C03 for channel's first publication of target.
func fpFirstWant(channel, target string) string {
	return fmt.Sprintf(consoleFleetFloorFirstRefusal, channel, "v"+release.FleetForwardFloor.String(), target)
}

// fpOverrideLog is the console's log line (FPR-C04) for moving channel to
// target below the floor on the override.
func fpOverrideLog(channel, target string) string {
	return "console: system: " + fmt.Sprintf(consoleFleetFloorOverride, target, "v"+release.FleetForwardFloor.String(), channel)
}

// fpRegistry gives s a route registry of its own, and returns its path.
func fpRegistry(t *testing.T, s *Server) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "routes.db")
	reg, err := registry.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	reg.Close()
	s.cfg.Registry = path
	return path
}

// fpCreateFleet creates fleet name for account bab in the registry at path,
// through its own handle, as the fleet-create door would.
func fpCreateFleet(t *testing.T, path, name string) {
	t.Helper()
	reg, err := registry.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	if created, err := reg.CreateFleet(registry.Fleet{Name: name, Account: "bab", Bucket: name + "-data"}); err != nil || !created {
		t.Fatalf("create fleet %s: %v, %v", name, created, err)
	}
}

// fpRelease is target renamed to version v (its artifact unchanged).
func fpRelease(target release.SystemRelease, v string) release.SystemRelease {
	r := target
	r.Version, r.ReleaseTag, r.Source = v, v, "release:"+v
	r.Artifacts = map[string]release.SystemArtifact{"linux-amd64": {Key: release.SystemArtifactKey(v, "linux-amd64"), SHA256: target.Artifacts["linux-amd64"].SHA256}}
	return r
}

// fpNoPointer fails the test if channel has a pointer.
func fpNoPointer(t *testing.T, s *Server, channel string) {
	t.Helper()
	if p, _, err := release.GetSystemPointer(t.Context(), s.cfg.Releases, release.RootSigner(s.cfg.Key).RootPublicKey(), "router", channel); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s has a pointer: %+v, %v", channel, p, err)
	}
}

// [§9] A channel at the floor is never promoted or rolled back below it,
// or to a release whose version does not parse, while a fleet exists,
// without the override; the refusal (FPR-C02) comes before any activation
// reservation exists, and the other two overrides do not stand in for it.
// With no fleet the same moves go through. With the override the move
// goes through, the pointer records it and the console logs FPR-C04.
func TestFleetFloorRefusesACrossingWhileAFleetExists(t *testing.T) {
	s, d, target := activationFixtureAt(t, "v0.32.0", "v0.31.0", "v0.28.0")
	fpCreateFleet(t, fpRegistry(t, s), "home")
	want := fpFloorWant("stable", "v0.32.0", "v0.31.0")
	for _, o := range []release.SystemPromoteOptions{{}, {AllowBelowRootfsFloor: true, AllowBelowRegionalFloor: true}} {
		if _, err := s.promoteHostUpdate(t.Context(), target, "router", "stable", o); !errors.Is(err, errFleetFloorPromotion) || err.Error() != want {
			t.Fatalf("promote below the floor (%+v) = %v\nwant %q", o, err, want)
		}
	}
	noActivations(t, d)
	for _, other := range []bool{false, true} {
		if _, err := s.rollbackHostUpdate(t.Context(), "router", "stable", "operator", other, other, false); !errors.Is(err, errFleetFloorPromotion) || err.Error() != want {
			t.Fatalf("rollback below the floor (other overrides %v) = %v\nwant %q", other, err, want)
		}
	}
	noActivations(t, d)
	if v := currentVersion(t, s, d); v != "v0.32.0" {
		t.Fatalf("the pointer moved to %s", v)
	}
	// An unparseable target meets the rootfs floor first; with the other
	// two overrides the fleet floor refuses it too.
	for target, refused := range map[string]bool{"4f3c2a1": true, "": true, "v0.31.9": true, "v0.32.0": false, "v0.33.1": false} {
		_, err := s.systemFloorGate(t.Context(), "router", "stable", target, true, true, false)
		if errors.Is(err, errFleetFloorPromotion) != refused {
			t.Errorf("systemFloorGate(%q) = %v, refused want %v", target, err, refused)
		}
	}

	// With the override the promotion reserves and publishes, the pointer
	// records it (and neither other override), and the console says what
	// it costs.
	logs := captureLog(t)
	p, err := s.promoteHostUpdate(t.Context(), target, "router", "stable", release.SystemPromoteOptions{AllowBelowFleetForwardFloor: true})
	if err != nil {
		t.Fatal(err)
	}
	if p.Current.Version != "v0.31.0" || !p.AllowBelowFleetForwardFloor || p.AllowBelowRegionalFloor || p.AllowBelowRootfsFloor {
		t.Fatalf("the override's promotion = %+v", p)
	}
	if !strings.Contains(logs.String(), fpOverrideLog("stable", "v0.31.0")) {
		t.Fatalf("the override was not logged as FPR-C04:\n%s", logs)
	}
}

// With no fleet, in a registry or without one, a channel at the floor
// moves below it as before, and the pointer carries no override.
func TestFleetFloorLeavesAChannelAloneWithoutAFleet(t *testing.T) {
	for _, withRegistry := range []bool{false, true} {
		for _, mode := range []string{"promote", "rollback"} {
			t.Run(fmt.Sprintf("%s/registry=%v", mode, withRegistry), func(t *testing.T) {
				s, _, target := activationFixtureAt(t, "v0.32.0", "v0.31.0", "v0.28.0")
				if withRegistry {
					fpRegistry(t, s)
				}
				var p *release.SystemPointer
				var err error
				if mode == "rollback" {
					p, err = s.rollbackHostUpdate(t.Context(), "router", "stable", "operator", false, false, false)
				} else {
					p, err = s.promoteHostUpdate(t.Context(), target, "router", "stable", release.SystemPromoteOptions{})
				}
				if err != nil || p.Current.Version != "v0.31.0" || p.AllowBelowFleetForwardFloor {
					t.Fatalf("%s below the floor with no fleet = %+v, %v", mode, p, err)
				}
			})
		}
	}
}

// [§9, R2-2] A channel with no pointer is judged: while a fleet exists its
// first release must parse at or above the floor (FPR-C03), at the
// up-front gate and again in fleetFloorPublish with a nil current pointer,
// where publish is never called. At or above the floor, with the override,
// or with no fleet, it publishes.
func TestFleetFloorJudgesAFirstPublication(t *testing.T) {
	s, d, target := activationFixtureAt(t, "v0.32.0", "v0.31.0", "v0.28.0")
	regPath := fpRegistry(t, s)
	fpNoPointer(t, s, "canary")
	// No fleet yet: a first publication below the floor passes the gate.
	if _, err := s.systemFloorGate(t.Context(), "router", "canary", "v0.31.0", false, false, false); err != nil {
		t.Fatalf("a first publication with no fleet = %v", err)
	}
	fpCreateFleet(t, regPath, "home")
	for v, refused := range map[string]bool{"v0.31.0": true, "v0.31.9": true, "4f3c2a1": true, "": true, "v0.32.0": false, "v0.33.1": false} {
		_, err := s.systemFloorGate(t.Context(), "router", "canary", v, false, false, false)
		if errors.Is(err, errFleetFloorPromotion) != refused {
			t.Errorf("systemFloorGate(canary, %q) = %v, refused want %v", v, err, refused)
		}
		if refused && (err == nil || err.Error() != fpFirstWant("canary", v)) {
			t.Errorf("systemFloorGate(canary, %q) = %v\nwant %q", v, err, fpFirstWant("canary", v))
		}
	}
	want := fpFirstWant("canary", "v0.31.0")
	if _, err := s.promoteHostUpdate(t.Context(), target, "router", "canary", release.SystemPromoteOptions{}); !errors.Is(err, errFleetFloorPromotion) || err.Error() != want {
		t.Fatalf("a first promotion below the floor = %v\nwant %q", err, want)
	}
	fpNoPointer(t, s, "canary")

	// The binding judgment, called directly with no pointer.
	none := func() (*release.SystemPointer, error) { return nil, nil }
	published := 0
	publish := func() (*release.SystemPointer, error) { published++; return &release.SystemPointer{}, nil }
	if _, err := s.fleetFloorPublish(t.Context(), "canary", none, "v0.31.0", false, publish); !errors.Is(err, errFleetFloorPromotion) || err.Error() != want {
		t.Fatalf("fleetFloorPublish of a first release below the floor = %v\nwant %q", err, want)
	}
	if published != 0 {
		t.Fatal("fleetFloorPublish published a refused first release")
	}
	if _, err := s.fleetFloorPublish(t.Context(), "canary", none, "v0.32.0", false, publish); err != nil || published != 1 {
		t.Fatalf("fleetFloorPublish of a first release at the floor = %v (published %d)", err, published)
	}
	unread := func() (*release.SystemPointer, error) {
		t.Error("the override read the pointer")
		return nil, nil
	}
	if _, err := s.fleetFloorPublish(t.Context(), "canary", unread, "v0.31.0", true, publish); err != nil || published != 2 {
		t.Fatalf("fleetFloorPublish with the override = %v (published %d)", err, published)
	}

	// At the floor the first promotion publishes (unreserved: v0.32.0 has
	// no release identity in the fixture).
	unreserved(t, d)
	if p, err := s.promoteHostUpdate(t.Context(), fpRelease(target, "v0.32.0"), "router", "canary", release.SystemPromoteOptions{}); err != nil || p.Current.Version != "v0.32.0" || p.AllowBelowFleetForwardFloor {
		t.Fatalf("a first promotion at the floor = %+v, %v", p, err)
	}
	// Below it with the override, on another channel with no pointer: it
	// publishes, signed with the override, and FPR-C04 is logged.
	s2, _, target2 := activationFixtureAt(t, "v0.32.0", "v0.31.0", "v0.28.0")
	s2.cfg.Registry = regPath
	logs := captureLog(t)
	p, err := s2.promoteHostUpdate(t.Context(), target2, "router", "canary", release.SystemPromoteOptions{AllowBelowFleetForwardFloor: true})
	if err != nil || p.Current.Version != "v0.31.0" || !p.AllowBelowFleetForwardFloor {
		t.Fatalf("a first promotion below the floor with the override = %+v, %v", p, err)
	}
	if !strings.Contains(logs.String(), fpOverrideLog("canary", "v0.31.0")) {
		t.Fatalf("the override was not logged as FPR-C04:\n%s", logs)
	}
	// With no fleet, below it and without the override: it publishes.
	s3, _, target3 := activationFixtureAt(t, "v0.32.0", "v0.31.0", "v0.28.0")
	fpRegistry(t, s3)
	if p, err := s3.promoteHostUpdate(t.Context(), target3, "router", "canary", release.SystemPromoteOptions{}); err != nil || p.Current.Version != "v0.31.0" || p.AllowBelowFleetForwardFloor {
		t.Fatalf("a first promotion below the floor with no fleet = %+v, %v", p, err)
	}
}

// fpReadHook runs between once, just before read number at of key: a read
// the promotion makes after its up-front floor judgment and before the
// binding one in fleetFloorPublish. Reserved, that is the preparation's
// second read of the channel's pointer (reserveHostUpdate); unreserved,
// reserveHostUpdate's read of the host floor, which finds none (the first
// such read on a promote, the second on a rollback, whose own read of it
// comes first).
type fpReadHook struct {
	release.Store
	key     string
	at      int
	reads   int
	between func()
}

func (s *fpReadHook) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == s.key {
		s.reads++
		if s.reads == s.at && s.between != nil {
			s.between()
		}
	}
	return s.Store.Get(ctx, key)
}

// [§8 test 11 (a)] The judgment that no fleet exists holds through the
// pointer write. A fleet created after the up-front judgment (and,
// reserved, after the reservation) and before the publication refuses the
// move: the floor is judged again under fleetFloorMu with the write. A
// first publication (no pointer) included, which is the case Task 9's
// fleet-create barrier lets through. No pointer is written.
func TestFleetFloorJudgesAgainAtPublication(t *testing.T) {
	pointer := func(channel string) string { return release.SystemPointerKey("router", channel) }
	cases := []struct {
		name, mode, channel string
		reserved            bool
		key                 string
		at                  int
	}{
		{"promote/reserved", "promote", "stable", true, pointer("stable"), 2},
		{"promote/unreserved", "promote", "stable", false, hostfloor.Key, 1},
		{"rollback/reserved", "rollback", "stable", true, pointer("stable"), 2},
		{"rollback/unreserved", "rollback", "stable", false, hostfloor.Key, 2},
		// No box follows canary, so its reservation finds nothing to
		// reserve and the publication goes unreserved, after the
		// preparation's read.
		{"first-publication", "promote", "canary", true, pointer("canary"), 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, d, target := activationFixtureAt(t, "v0.32.0", "v0.31.0", "v0.28.0")
			regPath := fpRegistry(t, s)
			if !c.reserved {
				unreserved(t, d)
			}
			ran := false
			s.cfg.Releases = &fpReadHook{Store: d.Store, key: c.key, at: c.at, between: func() {
				ran = true
				fpCreateFleet(t, regPath, "home")
			}}
			var err error
			if c.mode == "rollback" {
				_, err = s.rollbackHostUpdate(t.Context(), "router", c.channel, "operator", false, false, false)
			} else {
				_, err = s.promoteHostUpdate(t.Context(), target, "router", c.channel, release.SystemPromoteOptions{})
			}
			if !ran {
				t.Fatal("the hook never ran: nothing sat between the judgment and the publication")
			}
			want := fpFloorWant(c.channel, "v0.32.0", "v0.31.0")
			if c.channel == "canary" {
				want = fpFirstWant(c.channel, "v0.31.0")
			}
			if !errors.Is(err, errFleetFloorPromotion) || err.Error() != want {
				t.Fatalf("%s with a fleet created before the publication = %v\nwant %q", c.name, err, want)
			}
			if c.channel == "canary" {
				fpNoPointer(t, s, "canary")
			} else if v := currentVersion(t, s, d); v != "v0.32.0" {
				t.Fatalf("the downgrade published: the pointer is at %s", v)
			}
		})
	}
}

// fpHeld reports whether mu is held (by anyone).
func fpHeld(mu *sync.Mutex) bool {
	if mu.TryLock() {
		mu.Unlock()
		return false
	}
	return true
}

// [§9] The publication holds fleetFloorMu through the regional floor's
// critical section, and takes it before regionalMu: in regionalFloorPublish's
// beforeLock hook fleetFloorMu is held and regionalMu is not; in its locked
// hook both are.
func TestFleetFloorPublicationHoldsFleetFloorMuBeforeRegionalMu(t *testing.T) {
	for _, mode := range []string{"promote", "rollback"} {
		t.Run(mode, func(t *testing.T) {
			s, _, target := activationFixtureAt(t, "v0.32.0", "v0.31.0", "v0.28.0")
			var before, locked bool
			s.regionalFloorHooks.beforeLock = func() {
				before = true
				if !fpHeld(&s.fleetFloorMu) || fpHeld(&s.regionalMu) {
					t.Error("before regionalMu: fleetFloorMu is not held, or regionalMu already is")
				}
			}
			s.regionalFloorHooks.locked = func() {
				locked = true
				if !fpHeld(&s.fleetFloorMu) || !fpHeld(&s.regionalMu) {
					t.Error("at the publication: fleetFloorMu and regionalMu are not both held")
				}
			}
			var err error
			if mode == "rollback" {
				_, err = s.rollbackHostUpdate(t.Context(), "router", "stable", "operator", false, false, false)
			} else {
				_, err = s.promoteHostUpdate(t.Context(), target, "router", "stable", release.SystemPromoteOptions{})
			}
			if err != nil || !before || !locked {
				t.Fatalf("%s = %v (hooks ran: %v, %v)", mode, err, before, locked)
			}
			if !s.fleetFloorMu.TryLock() {
				t.Fatal("fleetFloorMu is still held after the publication")
			}
			s.fleetFloorMu.Unlock()
		})
	}
}

// [§9] A rollback below the floor is refused while a fleet exists; the
// override is part of the reservation's request, so a retry whose override
// differs from a held reservation is refused, never handed its pointer;
// a held rollback (or promote) reserved before a fleet existed is judged
// again when it is retried, while one that had landed keeps its idempotent
// answer; an unreserved rollback signs the override.
func TestFleetFloorRollback(t *testing.T) {
	for _, mode := range []string{"promote", "rollback"} {
		t.Run(mode+"/override-is-part-of-the-request", func(t *testing.T) {
			s, d, target := activationFixtureAt(t, "v0.32.0", "v0.31.0", "v0.28.0")
			fpCreateFleet(t, fpRegistry(t, s), "home")
			move := func(s *Server, allow bool) (*release.SystemPointer, error) {
				if mode == "rollback" {
					return s.rollbackHostUpdate(t.Context(), "router", "stable", "operator", false, false, allow)
				}
				return s.promoteHostUpdate(t.Context(), target, "router", "stable", release.SystemPromoteOptions{AllowBelowFleetForwardFloor: allow})
			}
			// With the override the first request reserves, and its
			// publication fails.
			s.cfg.Releases = &activationFaultStore{Store: d.Store, fail: true}
			if _, err := move(s, true); err == nil {
				t.Fatal("the failed publication succeeded")
			}
			o, err := d.Read(t.Context())
			if err != nil || len(o.Roster.Activations) != 1 {
				t.Fatalf("after the failed publication: %v, %v", o.Roster.Activations, err)
			}
			// A restarted console, without the override: refused, by the
			// held reservation (rollback) or the floor (promote, whose
			// up-front judgment comes first); never published.
			restarted := &Server{cfg: s.cfg}
			restarted.cfg.Releases = d.Store
			var heldErr activationHeldError
			_, err = move(restarted, false)
			if mode == "rollback" && !errors.As(err, &heldErr) {
				t.Fatalf("a retry without the override = %v, want the held reservation's refusal", err)
			}
			if mode == "promote" && !errors.Is(err, errFleetFloorPromotion) {
				t.Fatalf("a retry without the override = %v, want the floor's refusal", err)
			}
			if v := currentVersion(t, restarted, d); v != "v0.32.0" {
				t.Fatalf("the refused retry published: the pointer is at %s", v)
			}
			// The same override publishes the held reservation, as signed.
			p, err := move(restarted, true)
			if err != nil || p.Current.Version != "v0.31.0" || !p.AllowBelowFleetForwardFloor {
				t.Fatalf("the held reservation published %+v, %v; want v0.31.0 with the override", p, err)
			}
		})
	}
	// With no fleet a reservation made without the override is held; a
	// retry with it is another request.
	for _, mode := range []string{"promote", "rollback"} {
		t.Run(mode+"/a-different-override-meets-the-held-reservation", func(t *testing.T) {
			s, d, target := activationFixtureAt(t, "v0.32.0", "v0.31.0", "v0.28.0")
			fpRegistry(t, s)
			move := func(s *Server, allow bool) (*release.SystemPointer, error) {
				if mode == "rollback" {
					return s.rollbackHostUpdate(t.Context(), "router", "stable", "operator", false, false, allow)
				}
				return s.promoteHostUpdate(t.Context(), target, "router", "stable", release.SystemPromoteOptions{AllowBelowFleetForwardFloor: allow})
			}
			s.cfg.Releases = &activationFaultStore{Store: d.Store, fail: true}
			if _, err := move(s, false); err == nil {
				t.Fatal("the failed publication succeeded")
			}
			restarted := &Server{cfg: s.cfg}
			restarted.cfg.Releases = d.Store
			var heldErr activationHeldError
			if _, err := move(restarted, true); !errors.As(err, &heldErr) {
				t.Fatalf("a retry with the override after a held one without = %v, want the held reservation's refusal", err)
			}
			if v := currentVersion(t, restarted, d); v != "v0.32.0" {
				t.Fatalf("the refused retry published: the pointer is at %s", v)
			}
		})
	}
	for _, mode := range []string{"rollback", "promote"} {
		for _, landed := range []bool{false, true} {
			name := mode + "/held-then-a-fleet/unpublished"
			if landed {
				name = mode + "/held-then-a-fleet/landed"
			}
			t.Run(name, func(t *testing.T) {
				s, d, target := activationFixtureAt(t, "v0.32.0", "v0.31.0", "v0.28.0")
				regPath := fpRegistry(t, s)
				move := func(s *Server) (*release.SystemPointer, error) {
					if mode == "rollback" {
						return s.rollbackHostUpdate(t.Context(), "router", "stable", "operator", false, false, false)
					}
					return s.promoteHostUpdate(t.Context(), target, "router", "stable", release.SystemPromoteOptions{})
				}
				s.cfg.Releases = &activationFaultStore{Store: d.Store, fail: true, commit: landed, hide: landed}
				if _, err := move(s); err == nil {
					t.Fatal("the failed publication succeeded")
				}
				fpCreateFleet(t, regPath, "home")
				restarted := &Server{cfg: s.cfg}
				restarted.cfg.Releases = d.Store
				p, err := move(restarted)
				if landed {
					if err != nil || p.Current.Version != "v0.31.0" {
						t.Fatalf("the retry of a landed %s = %+v, %v; want its idempotent answer", mode, p, err)
					}
					return
				}
				if want := fpFloorWant("stable", "v0.32.0", "v0.31.0"); !errors.Is(err, errFleetFloorPromotion) || err.Error() != want {
					t.Fatalf("the retry of a held %s after a fleet = %v\nwant %q", mode, err, want)
				}
				if v := currentVersion(t, restarted, d); v != "v0.32.0" {
					t.Fatalf("the held %s published: the pointer is at %s", mode, v)
				}
			})
		}
	}
	t.Run("unreserved-rollback-keeps-the-override", func(t *testing.T) {
		s, d, _ := activationFixtureAt(t, "v0.32.0", "v0.31.0", "v0.28.0")
		fpCreateFleet(t, fpRegistry(t, s), "home")
		unreserved(t, d)
		if _, err := s.rollbackHostUpdate(t.Context(), "router", "stable", "operator", false, false, false); !errors.Is(err, errFleetFloorPromotion) {
			t.Fatalf("the unreserved rollback without the override = %v", err)
		}
		p, err := s.rollbackHostUpdate(t.Context(), "router", "stable", "operator", false, false, true)
		if err != nil || p.Current.Version != "v0.31.0" || !p.AllowBelowFleetForwardFloor {
			t.Fatalf("the unreserved rollback published %+v, %v; want v0.31.0 with the override", p, err)
		}
		signed, _, err := release.GetSystemPointer(t.Context(), d.Store, d.PublicKey, "router", "stable")
		if err != nil || !signed.AllowBelowFleetForwardFloor {
			t.Fatalf("the signed pointer lost the override: %+v, %v", signed, err)
		}
	})
}

// [§9] The fleets are listed only when the move does not pass on the
// version alone, and a listing that fails refuses, override or not, with
// the listing's error (not the floor's), before any reservation. A move
// that passes on the version alone never lists, so it goes through over a
// registry that cannot be read.
func TestFleetFloorListErrorRefuses(t *testing.T) {
	s, d, target := activationFixtureAt(t, "v0.32.0", "v0.31.0", "v0.28.0")
	// A registry path that exists and cannot be opened as one.
	s.cfg.Registry = t.TempDir()
	for _, allow := range []bool{false, true} {
		if _, err := s.promoteHostUpdate(t.Context(), target, "router", "stable", release.SystemPromoteOptions{AllowBelowFleetForwardFloor: allow}); err == nil || errors.Is(err, errFleetFloorPromotion) {
			t.Fatalf("promote (override %v) over a failed fleets listing = %v, want the listing's error", allow, err)
		}
		if _, err := s.rollbackHostUpdate(t.Context(), "router", "stable", "operator", false, false, allow); err == nil || errors.Is(err, errFleetFloorPromotion) {
			t.Fatalf("rollback (override %v) over a failed fleets listing = %v, want the listing's error", allow, err)
		}
		if _, err := s.systemFloorGate(t.Context(), "router", "canary", "v0.31.0", false, false, allow); err == nil || errors.Is(err, errFleetFloorPromotion) {
			t.Fatalf("a first publication (override %v) over a failed fleets listing = %v, want the listing's error", allow, err)
		}
	}
	noActivations(t, d)
	if v := currentVersion(t, s, d); v != "v0.32.0" {
		t.Fatalf("the pointer moved to %s", v)
	}
	// Moves that pass on the version alone read no fleets. Below the
	// stateless replicas floor or the fleet sizes floor that judge lists
	// them too (replicafloor.go), so these targets are at or above both.
	// They are below release.ProcessSizesFloor, which no app here uses: that
	// judgment reads the console's table first and lists nothing.
	if _, err := s.systemFloorGate(t.Context(), "router", "canary", release.FleetSizesFloor, false, false, false); err != nil {
		t.Fatalf("a first publication at the floor = %v", err)
	}
	unreserved(t, d)
	if p, err := s.promoteHostUpdate(t.Context(), fpRelease(target, "v0.43.1"), "router", "stable", release.SystemPromoteOptions{}); err != nil || p.Current.Version != "v0.43.1" {
		t.Fatalf("a promotion above the floor = %+v, %v", p, err)
	}
}

// The override leaves the activation request's identity alone when it is
// false: the digest is the one the request had before the field existed,
// so a reservation held across a console upgrade still meets its retry.
func TestFleetFloorOverrideLeavesTheActivationIdentityAlone(t *testing.T) {
	s, d, target := activationFixtureAt(t, "v0.32.0", "v0.33.0", "v0.28.0")
	id, err := s.reserveHostUpdate(t.Context(), &target, "stable", "promote", release.SystemPromoteOptions{Spread: time.Minute})
	if err != nil || id == "" {
		t.Fatal(id, err)
	}
	o, err := d.Read(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	rel := target
	rel.ReleasedAt = time.Time{}
	// The request's shape before this field (hostactivation.go).
	before, err := json.Marshal(struct {
		Channel                 string
		Mode                    string
		Release                 release.SystemRelease
		Spread                  time.Duration
		AllowBelowRootfsFloor   bool
		AllowBelowRegionalFloor bool `json:",omitempty"`
	}{"stable", "promote", rel, time.Minute, false, false})
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(before)
	if got, want := o.Roster.Activations[id].RequestSHA256, hex.EncodeToString(digest[:]); got != want {
		t.Fatalf("the request digest = %s, want %s (the pre-field shape %s)", got, want, before)
	}
}

// [§9] Through the HTTP doors: `carlos system update` and `rollback`
// refuse to move a channel at the floor below it while a fleet exists,
// without --allow-below-fleet-forward-floor: a named version at the door,
// the latest release inside the job, both before anything is reserved or
// written, 409 with FPR-C02; a first publication below the floor is 409
// with FPR-C03; the override goes through and is signed onto that pointer
// only.
func TestSystemDoorsRefuseBelowTheFleetForwardFloor(t *testing.T) {
	fx := newConsoleFixture(t)
	systemFeed(t, fx, map[string][]byte{"carlos-linux-arm64": []byte("ELF arm64")})
	seedBox(t, fx, "ie", "linux-arm64", "canary", "v0.32.0")
	owner := cliToken(t, fx, "paul@keymail.dev", "code-sys-fleet-floor")
	ctx := context.Background()
	sg := release.RootSigner(fx.priv)
	rel := func(v string) release.SystemRelease {
		return release.SystemRelease{Version: v, Artifacts: map[string]release.SystemArtifact{"linux-arm64": {Key: release.SystemArtifactKey(v, "linux-arm64"), SHA256: strings.Repeat("a", 64)}}}
	}
	for _, v := range []string{"v0.31.0", "v0.32.0"} {
		if _, err := release.PromoteSystem(ctx, fx.rel, sg, "router", "canary", rel(v), release.SystemPromoteOptions{}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(1100 * time.Millisecond)
	}
	sizeFleet(t, fx, "home", "bab")
	want := "canary runs v0.32.0. this deployment has a customer fleet, so it must run v0.32.0 or later. %s is not one. to move the channel there anyway, pass --allow-below-fleet-forward-floor"
	pointer := func(channel string) *release.SystemPointer {
		p, _, err := release.GetSystemPointer(ctx, fx.rel, fx.pub, "router", channel)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}

	st, out := postJSON(t, fx.ts.URL+"/api/cli/system/update", map[string]any{"channel": "canary", "version": "v0.31.0"}, owner)
	if st != http.StatusConflict || str(t, out, "error") != fmt.Sprintf(want, "v0.31.0") {
		t.Fatalf("update to a named v0.31.0 = %d %v", st, out)
	}
	for _, other := range []map[string]any{{"channel": "canary"}, {"channel": "canary", "allow_below_rootfs_floor": true, "allow_below_regional_floor": true}} {
		st, out = postJSON(t, fx.ts.URL+"/api/cli/system/rollback", other, owner)
		if st != http.StatusConflict || str(t, out, "error") != fmt.Sprintf(want, "v0.31.0") {
			t.Fatalf("rollback to v0.31.0 (%v) = %d %v", other, st, out)
		}
	}
	// The latest public release (v0.18.0) is below the rootfs floor too: the
	// rootfs override clears that floor and meets this one.
	st, out = postJSON(t, fx.ts.URL+"/api/cli/system/update", map[string]any{"channel": "canary", "spread": "0s", "allow_below_rootfs_floor": true}, owner)
	if st != http.StatusOK {
		t.Fatalf("update to the latest = %d %v", st, out)
	}
	// A resolved latest below the release the channel serves is refused
	// whatever the overrides say (hunt H6-M3): latest.txt is unsigned. A
	// step back is named with --version, below.
	if job := waitJob(t, fx, owner, str(t, out, "job")); job["error"] != fmt.Sprintf(latestSteerWant, "v0.18.0", "v0.32.0") {
		t.Fatalf("the latest (v0.18.0) job = %v", job)
	}
	if p := pointer("canary"); p.Current.Version != "v0.32.0" {
		t.Fatalf("a refused promotion moved the pointer to %s", p.Current.Version)
	}

	// A first publication below the floor, named, on a channel with no
	// pointer: FPR-C03 at the door.
	if _, _, err := release.GetSystemPointer(ctx, fx.rel, fx.pub, "router", "stable"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the fixture's stable channel has a pointer: %v", err)
	}
	st, out = postJSON(t, fx.ts.URL+"/api/cli/system/update", map[string]any{"channel": "stable", "version": "v0.31.0"}, owner)
	if st != http.StatusConflict || str(t, out, "error") != fpFirstWant("stable", "v0.31.0") {
		t.Fatalf("a first publication of a named v0.31.0 = %d %v", st, out)
	}

	// Named, a step back meets the layout gate too: the box reports flat.
	seedFlatBox(t, fx, "ie", "linux-arm64", "canary", "v0.32.0")
	st, out = postJSON(t, fx.ts.URL+"/api/cli/system/update", map[string]any{"channel": "canary", "version": "v0.18.0", "spread": "0s", "allow_below_rootfs_floor": true, "allow_below_fleet_forward_floor": true}, owner)
	if st != http.StatusOK {
		t.Fatalf("update with both overrides = %d %v", st, out)
	}
	if job := waitJob(t, fx, owner, str(t, out, "job")); job["error"] != "" {
		t.Fatalf("the overrides' job failed: %v", job)
	}
	if p := pointer("canary"); p.Current.Version != "v0.18.0" || !p.AllowBelowFleetForwardFloor || !p.AllowBelowRootfsFloor || p.AllowBelowRegionalFloor {
		t.Fatalf("the overrides' pointer = %+v", p)
	}
	time.Sleep(1100 * time.Millisecond)
	// Below the floor now: a rollback to v0.32.0 needs no override, and the
	// pointer it writes carries none.
	if st, out := postJSON(t, fx.ts.URL+"/api/cli/system/rollback", map[string]any{"channel": "canary"}, owner); st != http.StatusOK {
		t.Fatalf("rollback to v0.32.0 = %d %v", st, out)
	}
	if p := pointer("canary"); p.Current.Version != "v0.32.0" || p.AllowBelowFleetForwardFloor {
		t.Fatalf("the rollback's pointer = %+v", p)
	}
	time.Sleep(1100 * time.Millisecond)
	st, out = postJSON(t, fx.ts.URL+"/api/cli/system/rollback", map[string]any{"channel": "canary", "allow_below_fleet_forward_floor": true}, owner)
	if st != http.StatusOK || str(t, out, "version") != "v0.31.0" {
		t.Fatalf("rollback below the floor with the override = %d %v", st, out)
	}
	if p := pointer("canary"); !p.AllowBelowFleetForwardFloor {
		t.Fatalf("the override's rollback pointer = %+v", p)
	}
}

// The fleet-create barrier (spec §9, FPR-C06, FPR-C07): the other order of
// §8 test 11. A fleet create lists every published system channel pointer
// and reads each under fleetFloorMu, and writes its row under the same
// mutex. No heartbeat is read: the fixtures here have none unless a test
// says so.

// fcRelease is system release v for the console fixture's arm64 boxes.
func fcRelease(v string) release.SystemRelease {
	return release.SystemRelease{Version: v, Artifacts: map[string]release.SystemArtifact{"linux-arm64": {Key: release.SystemArtifactKey(v, "linux-arm64"), SHA256: strings.Repeat("a", 64)}}}
}

// fcListFault fails the listing of the router's system pointers while
// fail is set, and runs afterList (once) after such a listing succeeds.
type fcListFault struct {
	release.Store
	fail      atomic.Bool
	afterList atomic.Pointer[func()]
}

func (f *fcListFault) List(ctx context.Context, prefix string) ([]string, error) {
	pointers := strings.HasPrefix(release.SystemPointerKey("router", "stable"), prefix)
	if f.fail.Load() && pointers {
		return nil, errors.New("injected list failure")
	}
	keys, err := f.Store.List(ctx, prefix)
	if hook := f.afterList.Swap(nil); pointers && hook != nil {
		(*hook)()
	}
	return keys, err
}

// fcFixture is a console whose owner holds a CLI token, over a store whose
// pointer listing can be made to fail (the returned fault).
func fcFixture(t *testing.T, code string) (*consoleFixture, string, *fcListFault) {
	t.Helper()
	fault := &fcListFault{}
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true, WrapReleases: func(s release.Store) release.Store {
		fault.Store = s
		return fault
	}})
	return fx, cliToken(t, fx, "paul@keymail.dev", code), fault
}

// fcPublish publishes v as channel's system pointer, outside the console.
func fcPublish(t *testing.T, fx *consoleFixture, channel, v string) {
	t.Helper()
	fcPublishWith(t, fx, channel, v, release.SystemPromoteOptions{})
}

// fcPublishWith is fcPublish with the promotion's options.
func fcPublishWith(t *testing.T, fx *consoleFixture, channel, v string, o release.SystemPromoteOptions) {
	t.Helper()
	if _, err := release.PromoteSystem(t.Context(), fx.rel, release.RootSigner(fx.priv), "router", channel, fcRelease(v), o); err != nil {
		t.Fatal(err)
	}
}

// fcCreate is `carlos fleets create name` through the door, with the
// status and the error it answers. It reports failures as an error, so a
// goroutine can call it.
func fcCreate(fx *consoleFixture, token, name string) (int, string, error) {
	raw, err := json.Marshal(map[string]string{"name": name, "bucket": name + "-data"})
	if err != nil {
		return 0, "", err
	}
	req, err := http.NewRequest(http.MethodPost, fleetsURL(fx, fx.sqid)+"/new", strings.NewReader(string(raw)))
	if err != nil {
		return 0, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer res.Body.Close()
	var out struct {
		Error string `json:"error"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return res.StatusCode, "", err
	}
	return res.StatusCode, out.Error, nil
}

// fcFleets is the names of the fleets in fx's registry.
func fcFleets(t *testing.T, fx *consoleFixture) []string {
	t.Helper()
	reg := openTestReg(t, fx)
	defer reg.Close()
	fleets, err := reg.ListFleets()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range fleets {
		names = append(names, f.Name)
	}
	return names
}

// fcBelowWant is FPR-C06 for channel at v.
func fcBelowWant(channel, v string) string {
	floor := "v" + release.FleetForwardFloor.String()
	return fmt.Sprintf(consoleFleetCreateFloorRefusal, channel, v, floor, floor)
}

// fcHeartbeat writes box label's heartbeat following channel, generated at.
func fcHeartbeat(t *testing.T, fx *consoleFixture, label, channel string, at time.Time) {
	t.Helper()
	b := status.CollectBox(nil, status.Probes{Release: "v0.32.0", Platform: "linux-arm64", SystemChannel: channel}, at)
	b.Label = label
	if err := status.WriteBox(t.Context(), fx.rel, b); err != nil {
		t.Fatal(err)
	}
}

// [§9, FPR-C06, FPR-C07, R2-2, Task 9 R1 P1] A fleet is not created while
// any published system channel pointer names a release below the floor,
// or one whose version does not parse, unless it was published with the
// signed override (409, FPR-C06), nor while the pointers cannot be listed
// or one cannot be read (503, FPR-C07). No fleet row is written. A pointer
// at the floor, one published with the override, and no pointer at all
// let the create through. The heartbeats play no part: a below-floor
// pointer refuses with no heartbeat, with only a stale one following it,
// and with no box following it; an unreadable heartbeat refuses nothing.
func TestFleetCreateRefusedWhileAChannelIsBelowTheFloor(t *testing.T) {
	refused := func(t *testing.T, fx *consoleFixture, token string, status int, want string) {
		t.Helper()
		st, msg, err := fcCreate(fx, token, "home")
		if err != nil || st != status || msg != want {
			t.Fatalf("create = %d %q, %v\nwant %d %q", st, msg, err, status, want)
		}
		if names := fcFleets(t, fx); len(names) != 0 {
			t.Fatalf("a refused create wrote fleets %v", names)
		}
	}
	created := func(t *testing.T, fx *consoleFixture, token string) {
		t.Helper()
		if st, msg, err := fcCreate(fx, token, "home"); err != nil || st != http.StatusOK {
			t.Fatalf("create = %d %q, %v; want 200", st, msg, err)
		}
		if names := fcFleets(t, fx); len(names) != 1 || names[0] != "home" {
			t.Fatalf("fleets after the create = %v, want [home]", names)
		}
	}
	t.Run("below-the-floor/no-heartbeat", func(t *testing.T) {
		fx, token, _ := fcFixture(t, "code-fpr-c06-below")
		fcPublish(t, fx, "stable", "v0.31.0")
		refused(t, fx, token, http.StatusConflict, fcBelowWant("stable", "v0.31.0"))
	})
	t.Run("below-the-floor/every-heartbeat-stale", func(t *testing.T) {
		fx, token, _ := fcFixture(t, "code-fpr-c06-stale")
		fcPublish(t, fx, "stable", "v0.31.0")
		fcHeartbeat(t, fx, "box-1", "stable", time.Now().Add(-time.Hour))
		refused(t, fx, token, http.StatusConflict, fcBelowWant("stable", "v0.31.0"))
	})
	t.Run("below-the-floor/a-channel-no-box-follows", func(t *testing.T) {
		fx, token, _ := fcFixture(t, "code-fpr-c06-canary")
		fcPublish(t, fx, "stable", "v0.32.0")
		fcHeartbeat(t, fx, "box-1", "stable", time.Now())
		fcPublish(t, fx, "canary", "v0.31.0")
		refused(t, fx, token, http.StatusConflict, fcBelowWant("canary", "v0.31.0"))
	})
	t.Run("at-the-floor", func(t *testing.T) {
		fx, token, _ := fcFixture(t, "code-fpr-c06-at")
		fcPublish(t, fx, "stable", "v0.32.0")
		fcPublish(t, fx, "canary", "v0.33.1")
		created(t, fx, token)
	})
	t.Run("no-pointer", func(t *testing.T) {
		fx, token, _ := fcFixture(t, "code-fpr-c06-none")
		fpNoPointer(t, fx.srv, "stable")
		created(t, fx, token)
	})
	t.Run("below-the-floor-with-the-override", func(t *testing.T) {
		fx, token, _ := fcFixture(t, "code-fpr-c06-override")
		fcPublishWith(t, fx, "stable", "v0.31.0", release.SystemPromoteOptions{AllowBelowFleetForwardFloor: true})
		created(t, fx, token)
	})
	t.Run("unreadable-pointer", func(t *testing.T) {
		fx, token, _ := fcFixture(t, "code-fpr-c07-pointer")
		if _, err := fx.rel.Put(t.Context(), release.SystemPointerKey("router", "stable"), []byte("not a pointer"), ""); err != nil {
			t.Fatal(err)
		}
		refused(t, fx, token, http.StatusServiceUnavailable, consoleFleetCreateUnreadable)
	})
	t.Run("unlistable-pointers", func(t *testing.T) {
		fx, token, fault := fcFixture(t, "code-fpr-c07-list")
		fault.fail.Store(true)
		refused(t, fx, token, http.StatusServiceUnavailable, consoleFleetCreateUnreadable)
	})
	t.Run("a-pointer-gone-after-the-listing", func(t *testing.T) {
		fx, token, fault := fcFixture(t, "code-fpr-c06-gone")
		fcPublish(t, fx, "stable", "v0.31.0")
		gone := func() {
			if err := fx.rel.Delete(context.Background(), release.SystemPointerKey("router", "stable")); err != nil {
				t.Error(err)
			}
		}
		fault.afterList.Store(&gone)
		created(t, fx, token)
	})
	t.Run("unparseable-pointer", func(t *testing.T) {
		fx, token, _ := fcFixture(t, "code-fpr-c06-unparseable")
		fcPublish(t, fx, "stable", "4f3c2a1")
		refused(t, fx, token, http.StatusConflict, fcBelowWant("stable", "4f3c2a1"))
	})
	// A two-segment channel (release.ValidChannel's canary/<branch>) has a
	// pointer at control/system/router/canary/paul.json; it is judged as
	// every other channel's is (Task 9 R2 P1).
	t.Run("two-segment-channel/below-the-floor", func(t *testing.T) {
		fx, token, _ := fcFixture(t, "code-fpr-c06-sub-below")
		fcPublish(t, fx, "stable", "v0.32.0")
		fcPublish(t, fx, "canary/paul", "v0.31.0")
		refused(t, fx, token, http.StatusConflict, fcBelowWant("canary/paul", "v0.31.0"))
	})
	t.Run("two-segment-channel/unparseable", func(t *testing.T) {
		fx, token, _ := fcFixture(t, "code-fpr-c06-sub-unparseable")
		fcPublish(t, fx, "canary/paul", "4f3c2a1")
		refused(t, fx, token, http.StatusConflict, fcBelowWant("canary/paul", "4f3c2a1"))
	})
	t.Run("two-segment-channel/with-the-override", func(t *testing.T) {
		fx, token, _ := fcFixture(t, "code-fpr-c06-sub-override")
		fcPublishWith(t, fx, "canary/paul", "v0.31.0", release.SystemPromoteOptions{AllowBelowFleetForwardFloor: true})
		created(t, fx, token)
	})
	t.Run("two-segment-channel/unreadable", func(t *testing.T) {
		fx, token, _ := fcFixture(t, "code-fpr-c07-sub")
		if _, err := fx.rel.Put(t.Context(), release.SystemPointerKey("router", "canary/paul"), []byte("not a pointer"), ""); err != nil {
			t.Fatal(err)
		}
		refused(t, fx, token, http.StatusServiceUnavailable, consoleFleetCreateUnreadable)
	})
	// The listing also returns the release identities, one per release at
	// control/system/router/releases/<tag>.json (release.IdentityKey), each
	// a signed pointer for channel stable. They are not channel pointers,
	// below the floor or not. Nor is an object whose name is no channel
	// (release.ValidChannel refuses a third segment): no box can follow it.
	t.Run("a-release-identity-is-not-a-channel-pointer", func(t *testing.T) {
		fx, token, _ := fcFixture(t, "code-fpr-identity")
		fcPublish(t, fx, "stable", "v0.32.0")
		rel := fcRelease("v0.31.0")
		rel.Source, rel.ReleaseTag, rel.MovesProtocol = "release:v0.31.0", "v0.31.0", 1
		wire, err := release.SignSystemIdentity(release.RootSigner(fx.priv), rel)
		if err != nil {
			t.Fatal(err)
		}
		if err := release.PublishSystemIdentity(t.Context(), fx.rel, fx.pub, wire); err != nil {
			t.Fatal(err)
		}
		key, err := release.IdentityKey("v0.31.0")
		if err != nil || key != "control/system/router/releases/v0.31.0.json" {
			t.Fatalf("the identity's key = %q, %v", key, err)
		}
		if _, err := fx.rel.Put(t.Context(), "control/system/router/canary/paul/extra.json", []byte("not a channel"), ""); err != nil {
			t.Fatal(err)
		}
		listed, err := fx.rel.List(t.Context(), "control/system/router/")
		if err != nil || !slices.Contains(listed, key) || !slices.Contains(listed, release.SystemPointerKey("router", "stable")) {
			t.Fatalf("the listing = %v, %v; want the identity and the stable pointer", listed, err)
		}
		created(t, fx, token)
	})
	t.Run("an-unreadable-heartbeat-refuses-nothing", func(t *testing.T) {
		fx, token, _ := fcFixture(t, "code-fpr-c07-heartbeat")
		fcPublish(t, fx, "stable", "v0.32.0")
		if _, err := fx.rel.Put(t.Context(), "status/boxes/box-2.json", []byte("not a heartbeat"), ""); err != nil {
			t.Fatal(err)
		}
		created(t, fx, token)
	})
}

// [§9] createFleetAboveTheFloor runs createBeforeLock without fleetFloorMu,
// then holds fleetFloorMu from the barrier through the write, and never
// writes a refused create.
func TestFleetCreateHoldsFleetFloorMuThroughTheWrite(t *testing.T) {
	fx, _, _ := fcFixture(t, "code-fpr-create-mu")
	s := fx.srv
	hooked := false
	s.fleetFloorHooks.createBeforeLock = func() {
		hooked = true
		if fpHeld(&s.fleetFloorMu) {
			t.Error("createBeforeLock ran with fleetFloorMu held")
		}
	}
	wrote := 0
	create := func() (bool, error) {
		wrote++
		if !fpHeld(&s.fleetFloorMu) {
			t.Error("the fleet row was written without fleetFloorMu")
		}
		return true, nil
	}
	if ok, ref, err := s.createFleetAboveTheFloor(t.Context(), create); !ok || ref != nil || err != nil || wrote != 1 || !hooked {
		t.Fatalf("create with no pointer = %v %+v %v (wrote %d, hooked %v)", ok, ref, err, wrote, hooked)
	}
	if fpHeld(&s.fleetFloorMu) {
		t.Fatal("fleetFloorMu is still held after the create")
	}
	fcPublish(t, fx, "stable", "v0.31.0")
	if ok, ref, err := s.createFleetAboveTheFloor(t.Context(), create); ok || err != nil || wrote != 1 ||
		ref == nil || ref.Status != http.StatusConflict || ref.Msg != fcBelowWant("stable", "v0.31.0") {
		t.Fatalf("create below the floor = %v %+v %v (wrote %d)", ok, ref, err, wrote)
	}
	if fpHeld(&s.fleetFloorMu) {
		t.Fatal("fleetFloorMu is still held after the refusal")
	}
}

// fcResult is a fleet create's answer, from a goroutine.
type fcResult struct {
	status int
	msg    string
	err    error
}

// fcCreateAsync starts `carlos fleets create home` in a goroutine.
func fcCreateAsync(fx *consoleFixture, token string) <-chan fcResult {
	done := make(chan fcResult, 1)
	go func() {
		st, msg, err := fcCreate(fx, token, "home")
		done <- fcResult{st, msg, err}
	}()
	return done
}

// fcWait waits for a signal or fails the test.
func fcWait[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(20 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
		var zero T
		return zero
	}
}

// [§8 test 11, R2-2] The two orders of a fleet create and a first
// publication below the floor, through the real doors, are mutually
// exclusive through the write:
//
//   - (a) the fleet first: no pointer, so the barrier lets the create
//     through, between the publication's up-front judgment and fleetFloorMu;
//     the publication judges again under the mutex, sees the fleet and is
//     refused (FPR-C03), and no pointer is written;
//   - (b) the publication first: it holds fleetFloorMu while the create
//     starts; once it has published, the create reads that pointer and is
//     refused (FPR-C06), and no fleet row is written;
//   - (c) through the write: the create, started between the publication's
//     judgment and its write, is parked just before fleetFloorMu; in the
//     publication's last step before its write a TryLock fails, and with
//     the create parked only the publication can be holding the mutex, so
//     releasing it early fails here on every schedule; the create is then
//     let go, waits for fleetFloorMu and has written nothing 200 ms later;
//     then it is refused.
func TestFleetFloorInterleavings(t *testing.T) {
	t.Run("a/the-fleet-first", func(t *testing.T) {
		fx, token, _ := fcFixture(t, "code-fpr-order-a")
		s := fx.srv
		fpNoPointer(t, s, "stable")
		if _, err := s.systemFloorGate(t.Context(), "router", "stable", "v0.31.0", false, false, false); err != nil {
			t.Fatalf("the up-front gate with no fleet = %v", err)
		}
		ran := false
		s.fleetFloorHooks.beforeLock = func() {
			ran = true
			if fpHeld(&s.fleetFloorMu) {
				t.Error("beforeLock ran with fleetFloorMu held")
			}
			if st, msg, err := fcCreate(fx, token, "home"); err != nil || st != http.StatusOK {
				t.Errorf("the create with no pointer = %d %q, %v; want 200", st, msg, err)
			}
		}
		s.fleetFloorHooks.locked = func() { t.Error("the publication passed its judgment with a fleet") }
		_, err := s.promoteHostUpdate(t.Context(), fcRelease("v0.31.0"), "router", "stable", release.SystemPromoteOptions{})
		if !ran {
			t.Fatal("beforeLock never ran")
		}
		if want := fpFirstWant("stable", "v0.31.0"); !errors.Is(err, errFleetFloorPromotion) || err.Error() != want {
			t.Fatalf("the publication after the fleet = %v\nwant %q", err, want)
		}
		fpNoPointer(t, s, "stable")
		if names := fcFleets(t, fx); len(names) != 1 || names[0] != "home" {
			t.Fatalf("fleets = %v, want [home]", names)
		}
	})
	t.Run("b/the-publication-first", func(t *testing.T) {
		fx, token, _ := fcFixture(t, "code-fpr-order-b")
		s := fx.srv
		about := make(chan struct{}, 1)
		s.fleetFloorHooks.createBeforeLock = func() { about <- struct{}{} }
		var done <-chan fcResult
		s.fleetFloorHooks.locked = func() {
			if !fpHeld(&s.fleetFloorMu) {
				t.Error("locked ran without fleetFloorMu")
			}
			done = fcCreateAsync(fx, token)
			fcWait(t, about, "the create to reach fleetFloorMu")
		}
		p, err := s.promoteHostUpdate(t.Context(), fcRelease("v0.31.0"), "router", "stable", release.SystemPromoteOptions{})
		if err != nil || p.Current.Version != "v0.31.0" {
			t.Fatalf("the publication with no fleet = %+v, %v", p, err)
		}
		if done == nil {
			t.Fatal("the locked hook never ran")
		}
		r := fcWait(t, done, "the create")
		if want := fcBelowWant("stable", "v0.31.0"); r.err != nil || r.status != http.StatusConflict || r.msg != want {
			t.Fatalf("the create after the publication = %+v\nwant 409 %q", r, want)
		}
		if names := fcFleets(t, fx); len(names) != 0 {
			t.Fatalf("a refused create wrote fleets %v", names)
		}
	})
	t.Run("c/through-the-write", func(t *testing.T) {
		fx, token, _ := fcFixture(t, "code-fpr-order-c")
		s := fx.srv
		// The create stops just before fleetFloorMu until gate opens, so
		// the publication's TryLock below meets no other holder.
		about := make(chan struct{}, 1)
		gate := make(chan struct{})
		s.fleetFloorHooks.createBeforeLock = func() {
			about <- struct{}{}
			select {
			case <-gate:
			case <-time.After(20 * time.Second):
			}
		}
		var done <-chan fcResult
		s.fleetFloorHooks.locked = func() {
			done = fcCreateAsync(fx, token)
			fcWait(t, about, "the create to reach fleetFloorMu")
		}
		var early *fcResult
		writing := false
		s.regionalFloorHooks.locked = func() {
			writing = true
			// Uncontended: the create is parked before the lock, so only
			// the publication can hold fleetFloorMu here.
			if s.fleetFloorMu.TryLock() {
				s.fleetFloorMu.Unlock()
				t.Error("fleetFloorMu was free as the publication wrote its pointer")
			}
			close(gate)
			time.Sleep(200 * time.Millisecond)
			select {
			case r := <-done:
				early = &r
				t.Errorf("the create returned while the publication held fleetFloorMu: %+v", r)
			default:
			}
			if names := fcFleets(t, fx); len(names) != 0 {
				t.Errorf("a fleet row was written while the publication held fleetFloorMu: %v", names)
			}
		}
		p, err := s.promoteHostUpdate(t.Context(), fcRelease("v0.31.0"), "router", "stable", release.SystemPromoteOptions{})
		if err != nil || p.Current.Version != "v0.31.0" {
			t.Fatalf("the publication with no fleet = %+v, %v", p, err)
		}
		if done == nil || !writing {
			t.Fatalf("the hooks never ran (locked %v, publish %v)", done != nil, writing)
		}
		r := early
		if r == nil {
			got := fcWait(t, done, "the create")
			r = &got
		}
		if want := fcBelowWant("stable", "v0.31.0"); r.err != nil || r.status != http.StatusConflict || r.msg != want {
			t.Fatalf("the create held across the publication = %+v\nwant 409 %q", *r, want)
		}
		if names := fcFleets(t, fx); len(names) != 0 {
			t.Fatalf("a refused create wrote fleets %v", names)
		}
	})
}
