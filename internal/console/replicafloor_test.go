package console

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/status"
)

// The stateless replicas floor (#511 Plan 4 Task 5; D9, R4, R11, R13,
// R16). copiesWorld is a two-box fleet whose boxes and console are at the
// floor, with no rollback binary, and whose instances each hold a legacy
// released deploy; no system pointer is published unless a test says so.

const replicaBelow = "v0.34.46"

// rfWorld is copiesWorld with the console holding the system signing key,
// so a test can publish system pointers through the real doors.
func rfWorld(t *testing.T) (*consoleFixture, string) {
	t.Helper()
	fx, token := copiesWorld(t)
	fx.srv.cfg.Key = fx.priv
	return fx, token
}

// rfBeat rewrites box's heartbeat at the floor with its rollback binary at
// prev ("" unknown, "none" no carlos.prev).
func rfBeat(t *testing.T, fx *consoleFixture, box, prev string) {
	t.Helper()
	copiesBeatPrev(t, fx, box, release.StatelessReplicasFloor, prev, time.Now())
}

// rfBeatApply is rfBeat with the heartbeat's apply_finished.
func rfBeatApply(t *testing.T, fx *consoleFixture, box, prev string, finished bool) {
	t.Helper()
	writeCopiesBeat(t, fx, box, release.StatelessReplicasFloor, prev, time.Now(), finished)
}

// rfBeatChannel rewrites box's heartbeat at the floor, with no rollback
// binary, following system channel ch (CARLOS_SYSTEM_CHANNEL).
func rfBeatChannel(t *testing.T, fx *consoleFixture, box, ch string) {
	t.Helper()
	host, ver := "a.example.com", "v1"
	if box == "pi-2" {
		host, ver = "b.example.com", "v2"
	}
	hosts := map[string]status.HostRollout{host: {Account: fx.sqid, App: "shop", Serving: ver, Installed: ver, Awake: true}}
	b := status.Box{Label: box, GeneratedAt: time.Now(), Metrics: &status.BoxMetrics{Release: release.StatelessReplicasFloor, PrevRelease: "none", RootfsReady: true, SystemChannel: ch, Rollout: &status.RolloutReport{Hosts: hosts}}}
	if err := status.WriteBox(context.Background(), release.NewPrefixStore(fx.rel, "fleets/pi/"), b); err != nil {
		t.Fatal(err)
	}
}

// rfCopies is the app's configured copy count.
func rfCopies(t *testing.T, fx *consoleFixture) int {
	t.Helper()
	m, err := appconfig.Get(context.Background(), fx.rel, fx.sqid, "shop")
	if err != nil {
		return 1
	}
	return appconfig.CopiesOf(m)
}

// rfPublish publishes system release v on channel straight to the bucket.
func rfPublish(t *testing.T, fx *consoleFixture, channel, v string) {
	t.Helper()
	if _, err := release.PromoteSystem(t.Context(), fx.rel, release.RootSigner(fx.priv), "router", channel, fcRelease(v), release.SystemPromoteOptions{}); err != nil {
		t.Fatal(err)
	}
}

// rfPointer is channel's current release ("" when it has none).
func rfPointer(t *testing.T, fx *consoleFixture, channel string) string {
	t.Helper()
	p, _, err := release.GetSystemPointer(t.Context(), fx.rel, fx.pub, "router", channel)
	if err != nil {
		return ""
	}
	return p.Current.Version
}

// rfRecord rewrites host's record with mut applied (placementEdit).
func rfRecord(t *testing.T, fx *consoleFixture, host string, mut func(*provision.Record)) {
	t.Helper()
	placementEdit(t, fx, host, mut)
}

// rfFloorWant is SR-4-C23.
func rfFloorWant() string {
	return fmt.Sprintf(consoleReplicaFloorRefusal, release.StatelessReplicasFloor)
}

// TestReplicaFloorEnablesOnlyCompleteFleet: copies above 1 need the console
// and every box fresh at the floor, each box's rollback binary at the
// floor or none (R16), every published system pointer at the floor (R4)
// and every instance holding a last good build (R13). Anything below,
// missing, stale or unknown refuses and writes no count; every complete
// floor box allows 2. A count of 1 needs none of it.
func TestReplicaFloorEnablesOnlyCompleteFleet(t *testing.T) {
	floorMsg := "copies above 1 need every fleet box and the console"
	cases := []struct {
		name  string
		setup func(t *testing.T, fx *consoleFixture)
		code  int
		want  string
	}{
		{"complete", func(*testing.T, *consoleFixture) {}, 200, ""},
		{"prev-none-and-at-floor", func(t *testing.T, fx *consoleFixture) { rfBeat(t, fx, "pi-2", release.StatelessReplicasFloor) }, 200, ""},
		// R16 amendment: a prev below the floor is harmless once the last
		// apply finished; with the apply unfinished, or not reported
		// (apply_finished absent), it refuses.
		{"prev-below-apply-unfinished", func(t *testing.T, fx *consoleFixture) { rfBeat(t, fx, "pi-2", replicaBelow) }, 409, floorMsg},
		{"prev-below-apply-finished", func(t *testing.T, fx *consoleFixture) { rfBeatApply(t, fx, "pi-2", replicaBelow, true) }, 200, ""},
		{"prev-unknown-apply-unknown", func(t *testing.T, fx *consoleFixture) { rfBeat(t, fx, "pi-2", "") }, 409, floorMsg},
		{"prev-unknown-apply-finished", func(t *testing.T, fx *consoleFixture) { rfBeatApply(t, fx, "pi-2", "", true) }, 200, ""},
		{"old-box", func(t *testing.T, fx *consoleFixture) {
			copiesBeatPrev(t, fx, "pi-2", replicaBelow, "none", time.Now())
		}, 409, floorMsg},
		{"old-box-apply-finished", func(t *testing.T, fx *consoleFixture) {
			writeCopiesBeat(t, fx, "pi-2", replicaBelow, "none", time.Now(), true)
		}, 409, floorMsg},
		{"stale-box", func(t *testing.T, fx *consoleFixture) {
			copiesBeatPrev(t, fx, "pi-2", release.StatelessReplicasFloor, "none", time.Now().Add(-time.Hour))
		}, 409, floorMsg},
		{"missing-box", func(t *testing.T, fx *consoleFixture) {
			if err := fx.rel.Delete(context.Background(), "fleets/pi/status/boxes/pi-2.json"); err != nil {
				t.Fatal(err)
			}
		}, 0, ""},
		{"old-console", func(t *testing.T, fx *consoleFixture) { fx.srv.consoleBuild = replicaBelow }, 409, floorMsg},
		// #1060: a console build that is not a release stays below the
		// floor, and the refusal says why (SR-6-C03) instead of asking for
		// an update.
		{"non-release-console", func(t *testing.T, fx *consoleFixture) { fx.srv.consoleBuild = "ac9ee36" }, 409,
			fmt.Sprintf("copies above 1 need the console on release %s or later. this console runs ac9ee36, which is not a release version", release.StatelessReplicasFloor)},
		{"channel-at-floor", func(t *testing.T, fx *consoleFixture) {
			rfPublish(t, fx, "stable", replicaBelow)
			rfPublish(t, fx, "stable", release.StatelessReplicasFloor)
		}, 200, ""},
		{"channel-below", func(t *testing.T, fx *consoleFixture) {
			rfPublish(t, fx, "stable", release.StatelessReplicasFloor)
			rfPublish(t, fx, "canary", replicaBelow)
			rfBeatChannel(t, fx, "pi-2", "canary")
		}, 409, fmt.Sprintf(copiesChannelBelow, replicaBelow, "canary", release.StatelessReplicasFloor, release.StatelessReplicasFloor)},
		// B1 (#511 final wave, item 7): a channel no fleet box follows is
		// not this app's.
		{"channel-below-unfollowed", func(t *testing.T, fx *consoleFixture) {
			rfPublish(t, fx, "stable", release.StatelessReplicasFloor)
			rfPublish(t, fx, "canary", replicaBelow)
		}, 200, ""},
		{"channel-unreadable", func(t *testing.T, fx *consoleFixture) {
			rfPublish(t, fx, "stable", release.StatelessReplicasFloor)
			key := release.SystemPointerKey("router", "stable")
			_, tag, err := fx.rel.Get(context.Background(), key)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := fx.rel.Put(context.Background(), key, []byte("broken"), tag); err != nil {
				t.Fatal(err)
			}
		}, 503, copiesUnread},
		{"no-baseline", func(t *testing.T, fx *consoleFixture) {
			rfRecord(t, fx, "b.example.com", func(r *provision.Record) { r.ReplicaDeploy.Phase = "failed" })
		}, 409, copiesNoBaseline},
		// R13 closed up front: an app with no live instance has nothing
		// deployed (SR-4-C77).
		{"no-instances", func(t *testing.T, fx *consoleFixture) {
			for _, host := range []string{"a.example.com", "b.example.com"} {
				rfRecord(t, fx, host, func(r *provision.Record) { r.Retired = true })
			}
		}, 409, copiesNoInstances},
		{"failed-after-good", func(t *testing.T, fx *consoleFixture) {
			rfRecord(t, fx, "b.example.com", func(r *provision.Record) {
				r.ReplicaDeploy.LastGood = r.ReplicaDeploy.Target
				r.ReplicaDeploy.Phase = "failed"
			})
		}, 200, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fx, token := rfWorld(t)
			c.setup(t, fx)
			code, out := copiesPut(t, fx, token, `{"copies":2}`)
			if c.code == 0 {
				// A box with no heartbeat at all: the fleet is not read
				// whole, which refuses (409 or 503), never admits.
				if code == 200 {
					t.Fatalf("admitted with a box unheard: %s", out)
				}
			} else if code != c.code || !strings.Contains(out, c.want) {
				t.Fatalf("copies 2 = %d %s; want %d %q", code, out, c.code, c.want)
			}
			if want := map[bool]int{true: 2, false: 1}[code == 200]; rfCopies(t, fx) != want {
				t.Fatalf("copies config = %d, want %d", rfCopies(t, fx), want)
			}
		})
	}
	t.Run("count-1", func(t *testing.T) {
		fx, token := rfWorld(t)
		copiesBeatPrev(t, fx, "pi-2", replicaBelow, replicaBelow, time.Now())
		fx.srv.consoleBuild = replicaBelow
		rfPublish(t, fx, "canary", replicaBelow)
		rfRecord(t, fx, "b.example.com", func(r *provision.Record) { r.ReplicaDeploy.Phase = "failed" })
		if code, out := copiesPut(t, fx, token, `{"copies":1}`); code != 200 {
			t.Fatalf("copies 1 = %d %s", code, out)
		}
		for _, host := range []string{"a.example.com", "b.example.com"} {
			rec, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, "shop", host)
			if err != nil || rec.ReplicaAssignment != nil {
				t.Fatalf("%s after copies 1: %+v %v", host, rec, err)
			}
		}
		// A count of 1 everywhere leaves a downgrade alone.
		if _, err := fx.srv.systemFloorGate(t.Context(), "router", "stable", replicaBelow, false, false, false); err != nil {
			t.Fatalf("downgrade with one copy everywhere = %v", err)
		}
	})
}

// TestReplicaFloorCannotDowngradeActiveCopies (console half; the root half
// is dropped by R16): while copies above 1 are configured, or any instance
// still has more than one assigned box or a retiring one, no system
// target below the floor is published: a promote, a rollback, or a first
// publication. No override flag lets it through. An unreadable inventory
// refuses. A target at the floor still publishes.
func TestReplicaFloorCannotDowngradeActiveCopies(t *testing.T) {
	setCopies := func(t *testing.T, fx *consoleFixture, token string) {
		t.Helper()
		if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != 200 {
			t.Fatalf("copies 2 = %d %s", code, out)
		}
	}
	cases := []struct {
		name  string
		setup func(t *testing.T, fx *consoleFixture, token string)
	}{
		{"copies-configured", setCopies},
		{"one-copy-two-boxes", func(t *testing.T, fx *consoleFixture, token string) {
			setCopies(t, fx, token)
			if code, out := copiesPut(t, fx, token, `{"copies":1}`); code != 200 {
				t.Fatalf("copies 1 = %d %s", code, out)
			}
			rfRecord(t, fx, "a.example.com", func(r *provision.Record) {
				r.ReplicaAssignment = &replicas.Assignment{Revision: 2, Desired: 1, Boxes: []string{"pi-1", "pi-2"}}
			})
		}},
		{"one-copy-retiring", func(t *testing.T, fx *consoleFixture, token string) {
			setCopies(t, fx, token)
			if code, out := copiesPut(t, fx, token, `{"copies":1}`); code != 200 {
				t.Fatalf("copies 1 = %d %s", code, out)
			}
			rfRecord(t, fx, "a.example.com", func(r *provision.Record) {
				r.ReplicaAssignment = &replicas.Assignment{Revision: 3, Desired: 1, Boxes: []string{"pi-1"}, Retiring: []string{"pi-2"}}
			})
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fx, token := rfWorld(t)
			s := fx.srv
			// stable is at the floor with a below-floor release in its
			// history; canary has no pointer. pi-1 follows stable and pi-2
			// canary, so both channels reach copies (B1).
			rfBeatChannel(t, fx, "pi-2", "canary")
			rfPublish(t, fx, "stable", replicaBelow)
			rfPublish(t, fx, "stable", release.StatelessReplicasFloor)
			c.setup(t, fx, token)
			for _, allow := range []bool{false, true} {
				for _, ch := range []string{"stable", "canary"} {
					if _, err := s.systemFloorGate(t.Context(), "router", ch, replicaBelow, allow, allow, allow); !errors.Is(err, errReplicaFloorPromotion) || err.Error() != rfFloorWant() {
						t.Fatalf("gate %s below the floor (overrides %v) = %v", ch, allow, err)
					}
					o := release.SystemPromoteOptions{AllowBelowRootfsFloor: allow, AllowBelowRegionalFloor: allow, AllowBelowFleetForwardFloor: allow}
					if _, err := s.promoteHostUpdate(t.Context(), fcRelease(replicaBelow), "router", ch, o); !errors.Is(err, errReplicaFloorPromotion) {
						t.Fatalf("promote %s below the floor (overrides %v) = %v", ch, allow, err)
					}
				}
				if _, err := s.rollbackHostUpdate(t.Context(), "router", "stable", "operator", allow, allow, allow); !errors.Is(err, errReplicaFloorPromotion) {
					t.Fatalf("rollback below the floor (overrides %v) = %v", allow, err)
				}
			}
			if v := rfPointer(t, fx, "stable"); v != release.StatelessReplicasFloor {
				t.Fatalf("stable moved to %s", v)
			}
			if v := rfPointer(t, fx, "canary"); v != "" {
				t.Fatalf("canary was published at %s", v)
			}
			// A target at the floor, or one that does not move, is no
			// crossing.
			if _, err := s.promoteHostUpdate(t.Context(), fcRelease("v0.35.1"), "router", "canary", release.SystemPromoteOptions{}); err != nil {
				t.Fatalf("promote at the floor = %v", err)
			}
		})
	}
	t.Run("unreadable-inventory", func(t *testing.T) {
		fx, token := rfWorld(t)
		setCopies(t, fx, token)
		key := appconfig.Key(fx.sqid, "shop")
		_, tag, err := fx.rel.Get(context.Background(), key)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fx.rel.Put(context.Background(), key, []byte("broken"), tag); err != nil {
			t.Fatal(err)
		}
		_, err = fx.srv.promoteHostUpdate(t.Context(), fcRelease(replicaBelow), "router", "stable", release.SystemPromoteOptions{})
		if err == nil || !strings.Contains(err.Error(), "cannot read the copy inventory") {
			t.Fatalf("promote over an unreadable inventory = %v", err)
		}
		if v := rfPointer(t, fx, "stable"); v != "" {
			t.Fatalf("published %s over an unreadable inventory", v)
		}
	})
	t.Run("update-door-409", func(t *testing.T) {
		fx, token := rfWorld(t)
		setCopies(t, fx, token)
		code, _, out := rawReq(t, http.MethodPost, fx.ts.URL+"/api/cli/system/update", token, `{"channel":"stable","version":"`+replicaBelow+`"}`)
		if code != http.StatusConflict || !strings.Contains(out, rfFloorWant()) {
			t.Fatalf("update door = %d %s", code, out)
		}
	})
}

// TestReplicaFloorPublicationAndCopiesBothOrders: a first publication below
// the floor and a copies 2 request, through the real doors, with the
// heartbeats unchanged throughout (every box at the floor, prev none):
//
//   - copies first: the copies door runs between the publication's
//     up-front judgment and replicaFloorMu, and is admitted (no pointer
//     yet); the publication judges again under the mutex, sees the copies,
//     and is refused; no pointer is written;
//   - publication first: the publication runs just before the copies door
//     takes the mutex and lands; the door's barrier reads it and refuses
//     (409); the count stays 1.
func TestReplicaFloorPublicationAndCopiesBothOrders(t *testing.T) {
	t.Run("copies-first", func(t *testing.T) {
		fx, token := rfWorld(t)
		s := fx.srv
		ran := false
		s.replicaFloorHooks.beforeLock = func() {
			if ran {
				return
			}
			ran = true
			if fpHeld(&s.replicaFloorMu) || !fpHeld(&s.fleetFloorMu) {
				t.Error("beforeLock: replicaFloorMu held, or fleetFloorMu not held")
			}
			if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != 200 {
				t.Errorf("copies with no pointer = %d %s", code, out)
			}
		}
		s.replicaFloorHooks.locked = func() { t.Error("the publication passed its judgment with copies set") }
		_, err := s.promoteHostUpdate(t.Context(), fcRelease(replicaBelow), "router", "stable", release.SystemPromoteOptions{})
		if !ran {
			t.Fatal("beforeLock never ran")
		}
		if !errors.Is(err, errReplicaFloorPromotion) || err.Error() != rfFloorWant() {
			t.Fatalf("publication after the copies = %v", err)
		}
		if v := rfPointer(t, fx, "stable"); v != "" || rfCopies(t, fx) != 2 {
			t.Fatalf("pointer %q copies %d; want none and 2", v, rfCopies(t, fx))
		}
	})
	t.Run("publication-first", func(t *testing.T) {
		fx, token := rfWorld(t)
		s := fx.srv
		ran := false
		s.replicaFloorHooks.copiesBeforeLock = func() {
			ran = true
			if fpHeld(&s.replicaFloorMu) {
				t.Error("copiesBeforeLock ran with replicaFloorMu held")
			}
			if _, err := s.promoteHostUpdate(t.Context(), fcRelease(replicaBelow), "router", "stable", release.SystemPromoteOptions{}); err != nil {
				t.Errorf("publication with one copy = %v", err)
			}
		}
		code, out := copiesPut(t, fx, token, `{"copies":2}`)
		if !ran {
			t.Fatal("copiesBeforeLock never ran")
		}
		want := fmt.Sprintf(copiesChannelBelow, replicaBelow, "stable", release.StatelessReplicasFloor, release.StatelessReplicasFloor)
		if code != http.StatusConflict || !strings.Contains(out, want) {
			t.Fatalf("copies after the publication = %d %s", code, out)
		}
		if v := rfPointer(t, fx, "stable"); v != replicaBelow || rfCopies(t, fx) != 1 {
			t.Fatalf("pointer %q copies %d; want %s and 1", v, rfCopies(t, fx), replicaBelow)
		}
	})
}

// TestReplicaFloorPublicationLockOrder: the publication takes fleetFloorMu,
// then replicaFloorMu, then regionalMu, and holds all three at its write.
func TestReplicaFloorPublicationLockOrder(t *testing.T) {
	for _, mode := range []string{"promote", "rollback"} {
		t.Run(mode, func(t *testing.T) {
			s, _, target := activationFixtureAt(t, "v0.32.0", "v0.31.0", "v0.28.0")
			var before, locked bool
			s.regionalFloorHooks.beforeLock = func() {
				before = true
				if !fpHeld(&s.fleetFloorMu) || !fpHeld(&s.replicaFloorMu) || fpHeld(&s.regionalMu) {
					t.Error("before regionalMu: fleetFloorMu and replicaFloorMu are not both held, or regionalMu is")
				}
			}
			s.replicaFloorHooks.beforeLock = func() {
				if !fpHeld(&s.fleetFloorMu) || fpHeld(&s.replicaFloorMu) {
					t.Error("before replicaFloorMu: fleetFloorMu not held, or replicaFloorMu already is")
				}
			}
			s.regionalFloorHooks.locked = func() {
				locked = true
				if !fpHeld(&s.replicaFloorMu) {
					t.Error("at the publication: replicaFloorMu is not held")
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
			if fpHeld(&s.replicaFloorMu) {
				t.Fatal("replicaFloorMu is still held after the publication")
			}
		})
	}
}

// copiesBeatPrev is copiesBeat with the box's rollback binary at prev.
func copiesBeatPrev(t *testing.T, fx *consoleFixture, box, rel, prev string, at time.Time) {
	t.Helper()
	writeCopiesBeat(t, fx, box, rel, prev, at)
}

// TestReplicaFloorCreateRefusedAtCopies (R13 closed up front): a new
// instance in an app whose copies are above 1 is refused (SR-4-C78), with
// no record written, so no instance is born replicated without a
// successful deploy. At copies 1 the same create is not refused for that.
func TestReplicaFloorCreateRefusedAtCopies(t *testing.T) {
	fx, token := rfWorld(t)
	if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != 200 {
		t.Fatalf("copies 2 = %d %s", code, out)
	}
	code, out := createShop(t, fx, token, `{"host":"c.example.com","channel":"edge"}`)
	if code != http.StatusConflict || !strings.Contains(out, copiesCreateAtCopies) {
		t.Fatalf("create at copies 2 = %d %s", code, out)
	}
	if _, _, err := fx.rel.Get(context.Background(), provision.RecordKey(fx.sqid, "shop", "c.example.com")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused create wrote a record: %v", err)
	}
	if code, out := copiesPut(t, fx, token, `{"copies":1}`); code != 200 {
		t.Fatalf("copies 1 = %d %s", code, out)
	}
	if code, out := createShop(t, fx, token, `{"host":"c.example.com","channel":"edge"}`); strings.Contains(out, copiesCreateAtCopies) {
		t.Fatalf("create at copies 1 refused as replicated: %d %s", code, out)
	}
}

// TestReplicaFloorCreateFailsClosedOnUnreadableCount (R13, fix round 2): a
// create that cannot read the app's copies config might be one into copies
// above 1, so it is refused 503 with Retry-After, and writes no record.
func TestReplicaFloorCreateFailsClosedOnUnreadableCount(t *testing.T) {
	fx, token := rfWorld(t)
	if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != 200 {
		t.Fatalf("copies 2 = %d %s", code, out)
	}
	key := appconfig.Key(fx.sqid, "shop")
	_, tag, err := fx.rel.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(context.Background(), key, []byte("broken"), tag); err != nil {
		t.Fatal(err)
	}
	code, hdr, out := rawReq(t, http.MethodPost, instancesURL(fx, fx.sqid, "shop"), token, `{"host":"c.example.com","channel":"edge"}`)
	if code != http.StatusServiceUnavailable || !strings.Contains(out, copiesUnread) || hdr.Get("Retry-After") == "" {
		t.Fatalf("create over an unreadable count = %d %q %s", code, hdr.Get("Retry-After"), out)
	}
	if _, _, err := fx.rel.Get(context.Background(), provision.RecordKey(fx.sqid, "shop", "c.example.com")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused create wrote a record: %v", err)
	}
	// The case the old fallback admitted: an always-on record whose target
	// is a stateless, always-on release (edge's v1), exactly what a
	// replicated app runs. Every create door asks copiesCreateCheck.
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	fx.srv.captureCopiesAdmission(r, acct, "shop")
	rec := provision.Record{Schema: 1, Account: fx.sqid, App: "shop", Host: "d.example.com", Slug: "d", Region: "fleet/pi", Channel: "edge", Hibernate: new(bool)}
	_, err = fx.srv.copiesCreateCheck(withWriteMemo(r.Context()), &rec)
	var selection *statelessSelectionError
	if !errors.As(err, &selection) || selection.ref.Status != http.StatusServiceUnavailable {
		t.Fatalf("always-on create over an unreadable count = %v", err)
	}
}

// TestReplicaFloorIgnoresUnfollowedChannels (B1, #511 final wave item 7;
// 8a3d302's required test): the copies barrier and the publication judge
// consider only the channels the app's fleet boxes follow. A channel that
// no fleet box follows can neither satisfy nor block either check: a
// below-floor pointer on it does not refuse copies, an at-floor pointer on
// it does not admit copies while a followed channel is below, and a
// below-floor publication to it is not refused while copies are in use,
// whereas one to a followed channel is. A relevant box whose channel is
// unknown refuses.
func TestReplicaFloorIgnoresUnfollowedChannels(t *testing.T) {
	t.Run("cannot block the barrier", func(t *testing.T) {
		fx, token := rfWorld(t)
		rfPublish(t, fx, "stable", release.StatelessReplicasFloor)
		rfPublish(t, fx, "drill-other", replicaBelow)
		if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != 200 {
			t.Fatalf("an unfollowed channel blocked copies: %d %s", code, out)
		}
	})
	t.Run("cannot satisfy the barrier", func(t *testing.T) {
		fx, token := rfWorld(t)
		rfBeatChannel(t, fx, "pi-1", "drill-sr")
		rfBeatChannel(t, fx, "pi-2", "drill-sr")
		rfPublish(t, fx, "drill-sr", replicaBelow)
		rfPublish(t, fx, "stable", release.StatelessReplicasFloor)
		code, out := copiesPut(t, fx, token, `{"copies":2}`)
		if want := fmt.Sprintf(copiesChannelBelow, replicaBelow, "drill-sr", release.StatelessReplicasFloor, release.StatelessReplicasFloor); code != 409 || !strings.Contains(out, want) {
			t.Fatalf("an unfollowed at-floor channel satisfied copies: %d %s", code, out)
		}
		if rfCopies(t, fx) != 1 {
			t.Fatal("copies written")
		}
	})
	t.Run("judge", func(t *testing.T) {
		fx, token := rfWorld(t)
		rfBeatChannel(t, fx, "pi-1", "drill-sr")
		rfBeatChannel(t, fx, "pi-2", "drill-sr")
		rfPublish(t, fx, "drill-sr", release.StatelessReplicasFloor)
		if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != 200 {
			t.Fatalf("copies 2 = %d %s", code, out)
		}
		// stable is followed by no box of the fleet: neither refused nor
		// judged by these copies.
		if _, err := fx.srv.systemFloorGate(t.Context(), "router", "stable", replicaBelow, false, false, false); errors.Is(err, errReplicaFloorPromotion) {
			t.Fatalf("an unfollowed channel was refused: %v", err)
		}
		if _, err := fx.srv.systemFloorGate(t.Context(), "router", "drill-sr", replicaBelow, false, false, false); !errors.Is(err, errReplicaFloorPromotion) {
			t.Fatalf("the followed channel was not refused: %v", err)
		}
	})
	t.Run("unknown channel refuses", func(t *testing.T) {
		fx, token := rfWorld(t)
		if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != 200 {
			t.Fatalf("copies 2 = %d %s", code, out)
		}
		b := status.Box{Label: "pi-2", GeneratedAt: time.Now()}
		if err := status.WriteBox(context.Background(), release.NewPrefixStore(fx.rel, "fleets/pi/"), b); err != nil {
			t.Fatal(err)
		}
		if _, err := fx.srv.systemFloorGate(t.Context(), "router", "drill-other", replicaBelow, false, false, false); err == nil {
			t.Fatal("a box with no reported channel was passed over")
		}
	})
}

// TestReplicaFloorBindingBypassesRequestMemo (#511 final wave, item 6;
// Fable I1): on an app the copies door already marked, at copies 1, a
// publication's early judgment reads copies 1 into the request's write
// memo. A raise to 2 through the HTTP copies door lands before the binding
// judgment, which must read the copies config again, not the memo: the
// rollback door and the update door's job (which keeps the request's
// context) refuse. In the other order the copies door refuses after the
// publication. In the other order the copies door
// refuses after the publication.
func TestReplicaFloorBindingBypassesRequestMemo(t *testing.T) {
	marked := func(t *testing.T) (*consoleFixture, string) {
		t.Helper()
		fx, token := rfWorld(t)
		if err := fx.st.markReplicaApp(context.Background(), OpsAccountID, "shop", true); err != nil {
			t.Fatal(err)
		}
		rfPublish(t, fx, "stable", replicaBelow)
		rfPublish(t, fx, "stable", release.StatelessReplicasFloor)
		return fx, token
	}
	raise := func(t *testing.T, fx *consoleFixture, token string) func() {
		ran := false
		return func() {
			if ran {
				return
			}
			ran = true
			if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != 200 {
				t.Errorf("copies 2 before the binding judgment = %d %s", code, out)
			}
		}
	}
	t.Run("copies-first/rollback-door", func(t *testing.T) {
		fx, token := marked(t)
		fx.srv.replicaFloorHooks.beforeLock = raise(t, fx, token)
		fx.srv.replicaFloorHooks.locked = func() { t.Error("the rollback passed its binding judgment with copies 2") }
		code, _, out := rawReq(t, http.MethodPost, fx.ts.URL+"/api/cli/system/rollback", token, `{"channel":"stable"}`)
		if code != http.StatusConflict || !strings.Contains(out, rfFloorWant()) {
			t.Fatalf("rollback door = %d %s", code, out)
		}
		if v := rfPointer(t, fx, "stable"); v != release.StatelessReplicasFloor || rfCopies(t, fx) != 2 {
			t.Fatalf("pointer %q copies %d", v, rfCopies(t, fx))
		}
	})
	t.Run("copies-first/update-job-context", func(t *testing.T) {
		// The update door's job runs promoteHostUpdate on the request's
		// context (context.WithoutCancel), write memo included, after the
		// door's own early judgment read copies 1 into it.
		fx, token := marked(t)
		ctx := withWriteMemo(context.Background())
		if _, err := fx.srv.systemFloorGate(ctx, "router", "stable", replicaBelow, false, false, false); err != nil {
			t.Fatalf("early judgment with one copy = %v", err)
		}
		fx.srv.replicaFloorHooks.beforeLock = raise(t, fx, token)
		fx.srv.replicaFloorHooks.locked = func() { t.Error("the update passed its binding judgment with copies 2") }
		_, err := fx.srv.promoteHostUpdate(context.WithoutCancel(ctx), fcRelease(replicaBelow), "router", "stable", release.SystemPromoteOptions{})
		if !errors.Is(err, errReplicaFloorPromotion) {
			t.Fatalf("update job = %v", err)
		}
		if v := rfPointer(t, fx, "stable"); v != release.StatelessReplicasFloor || rfCopies(t, fx) != 2 {
			t.Fatalf("pointer %q copies %d", v, rfCopies(t, fx))
		}
	})
	t.Run("publication-first/rollback-door", func(t *testing.T) {
		fx, token := marked(t)
		ran := false
		fx.srv.replicaFloorHooks.copiesBeforeLock = func() {
			if ran {
				return
			}
			ran = true
			if code, _, out := rawReq(t, http.MethodPost, fx.ts.URL+"/api/cli/system/rollback", token, `{"channel":"stable"}`); code != http.StatusOK {
				t.Errorf("rollback with one copy = %d %s", code, out)
			}
		}
		code, out := copiesPut(t, fx, token, `{"copies":2}`)
		want := fmt.Sprintf(copiesChannelBelow, replicaBelow, "stable", release.StatelessReplicasFloor, release.StatelessReplicasFloor)
		if code != http.StatusConflict || !strings.Contains(out, want) {
			t.Fatalf("copies after the rollback = %d %s", code, out)
		}
		if v := rfPointer(t, fx, "stable"); v != replicaBelow || rfCopies(t, fx) != 1 {
			t.Fatalf("pointer %q copies %d", v, rfCopies(t, fx))
		}
	})
}

// TestReplicaFloorInventoryWithoutDatabaseMarkers (#511 final wave, item
// 5; Astra I7): a console database restored from before copies were
// enabled holds no marker for the app, while the bucket still says copies
// 2. The publication judge takes the count from the copies configs in the
// bucket of every fleet-owning account, so a below-floor publication is
// still refused; a bucket listing that fails refuses too.
func TestReplicaFloorInventoryWithoutDatabaseMarkers(t *testing.T) {
	fx, token := rfWorld(t)
	if code, out := copiesPut(t, fx, token, `{"copies":2}`); code != 200 {
		t.Fatalf("copies 2 = %d %s", code, out)
	}
	// The restore: no marker, no dirty mark.
	if _, err := fx.st.db.Exec(`UPDATE apps SET copies_configured=0, copies_dirty=0`); err != nil {
		t.Fatal(err)
	}
	if apps, err := fx.st.replicaAppsAll(context.Background()); err != nil || len(apps) != 0 {
		t.Fatalf("markers left: %v %v", apps, err)
	}
	if _, err := fx.srv.systemFloorGate(t.Context(), "router", "stable", replicaBelow, false, false, false); !errors.Is(err, errReplicaFloorPromotion) || err.Error() != rfFloorWant() {
		t.Fatalf("publication with copies only in the bucket = %v", err)
	}
	if _, err := fx.srv.promoteHostUpdate(t.Context(), fcRelease(replicaBelow), "router", "stable", release.SystemPromoteOptions{}); !errors.Is(err, errReplicaFloorPromotion) {
		t.Fatalf("promote = %v", err)
	}
	// A listing that fails refuses: the inventory cannot be shown complete.
	fx.srv.cfg.Releases = listDirsFails{fx.srv.cfg.Releases}
	if _, err := fx.srv.systemFloorGate(t.Context(), "router", "stable", replicaBelow, false, false, false); err == nil || !strings.Contains(err.Error(), "cannot read the copy inventory") {
		t.Fatalf("publication over an unlisted bucket = %v", err)
	}
}

// listDirsFails is a store whose delimiter listing fails.
type listDirsFails struct{ release.Store }

func (listDirsFails) ListDirs(context.Context, string) ([]string, error) {
	return nil, errors.New("listing failed")
}
