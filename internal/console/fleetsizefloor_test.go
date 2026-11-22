package console

import (
	"context"
	"crypto/ed25519"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// #892 S2 Task 3: the fleet-size floor (plan ruling P3). A fleet size
// needs release.FleetSizesFloor on the console and on every box that can
// host any instance of the app, judged as R16 judges replicas, and no
// system channel such a box follows may name a release below it. Apps
// shop and blog, fleets pi, big and small, hosts under example.com.

const (
	// fsBelow is a release below FleetSizesFloor, above every other floor.
	fsBelow = "v0.42.1"
	// fsC04 is PS-2-C04.
	fsC04 = "this size needs a complete memory report and a platform release that supports it on every box the app can run on and in the console. update the boxes and try again"
	// fsC15 is PS-2-C15 at FleetSizesFloor.
	fsC15 = "sizes from 4g up are in use, so the platform cannot move below v0.43.0. set those apps and instances to xlarge or smaller first"
	// fsUnread is the size door's unread answer (sizeUnreadMsg).
	fsUnread = "could not read every box's memory total, so only small and standard can be set. try again in a minute"
)

// fsBeat writes box's heartbeat on fleet: fresh, rootfs-ready, nested,
// with mib of memory, at release rel with its rollback binary at prev,
// following system channel ch ("" is stable). On fleet pi it reports the
// instance copiesWorld puts on the box (a on pi-1, b on pi-2), as the
// copies door asks.
func fsBeat(t *testing.T, fx *consoleFixture, fleet, box string, mib int64, rel, prev, ch string) {
	t.Helper()
	total, avail := mib<<20, (mib/2)<<20
	m := &status.BoxMetrics{Layout: &status.LayoutReport{Mode: "nested"}, RootfsReady: true, Release: rel, PrevRelease: prev,
		SystemChannel: ch, MemTotalBytes: &total, MemAvailBytes: &avail}
	if fleet == "pi" && (box == "pi-1" || box == "pi-2") {
		host, ver := "a.example.com", "v1"
		if box == "pi-2" {
			host, ver = "b.example.com", "v2"
		}
		m.Rollout = &status.RolloutReport{Hosts: map[string]status.HostRollout{host: {Account: fx.sqid, App: "shop", Serving: ver, Installed: ver, Awake: true}}}
	}
	b := status.Box{Label: box, GeneratedAt: time.Now(), Metrics: m}
	if err := status.WriteBox(context.Background(), release.NewPrefixStore(fx.rel, "fleets/"+fleet+"/"), b); err != nil {
		t.Fatal(err)
	}
}

// fsAtFloor beats every named pi box at the floor with 32 GiB, puts the
// console at the floor, and gives it the system signing key.
func fsAtFloor(t *testing.T, fx *consoleFixture, boxes ...string) {
	t.Helper()
	fx.srv.consoleBuild = release.FleetSizesFloor
	fx.srv.cfg.Key = fx.priv
	for _, b := range boxes {
		fsBeat(t, fx, "pi", b, 32768, release.FleetSizesFloor, "none", "")
	}
}

func fsPolicyPut(t *testing.T, fx *consoleFixture, token, body string) (int, string) {
	t.Helper()
	code, _, out := policyReq(t, fx, http.MethodPut, "shop", token, body, policyCreate)
	return code, out
}

func fsPlace(t *testing.T, fx *consoleFixture, token, target string) (int, string) {
	t.Helper()
	code, _, out := rawReq(t, http.MethodPost, placeURL(fx, "shop"), token, `{"target":"`+target+`"}`)
	return code, out
}

func fsWant(t *testing.T, what string, code int, out string, wantCode int, want string) {
	t.Helper()
	if code != wantCode || (want != "" && errorOf(t, out) != want) {
		t.Fatalf("%s = %d %s; want %d %q", what, code, out, wantCode, want)
	}
}

// TestFleetSizeFloorEveryReader: one box of the fleet below the floor, by
// its release or by its rollback binary, refuses a fleet size at the
// policy, create, copies and placement doors with PS-2-C04; the same fleet
// all at the floor takes it; xlarge is untouched by the floor.
func TestFleetSizeFloorEveryReader(t *testing.T) {
	belows := map[string]func(t *testing.T, fx *consoleFixture, fleet, box string){
		"release": func(t *testing.T, fx *consoleFixture, fleet, box string) {
			fsBeat(t, fx, fleet, box, 32768, fsBelow, "none", "")
		},
		"prev_release": func(t *testing.T, fx *consoleFixture, fleet, box string) {
			fsBeat(t, fx, fleet, box, 32768, release.FleetSizesFloor, fsBelow, "")
		},
	}
	for name, below := range belows {
		t.Run("policy "+name, func(t *testing.T) {
			fx, token, _ := fleetBoxWorld(t, "code-fsf-pol-"+name, "pi-1", "pi-2")
			fsAtFloor(t, fx, "pi-1")
			below(t, fx, "pi", "pi-2")
			putFleetRecord(t, fx, "shop", "a.example.com", func(r *provision.Record) { r.FleetBox = "pi-1" })
			code, out := fsPolicyPut(t, fx, token, `{"default_size":"12g"}`)
			fsWant(t, "12g with pi-2 below", code, out, http.StatusConflict, fsC04)
			fsAtFloor(t, fx, "pi-2")
			code, out = fsPolicyPut(t, fx, token, `{"default_size":"12g"}`)
			fsWant(t, "12g all at the floor", code, out, http.StatusOK, "")
		})
		t.Run("create "+name, func(t *testing.T) {
			fx, token, _ := fleetBoxWorld(t, "code-fsf-new-"+name, "pi-1", "pi-2")
			fsAtFloor(t, fx, "pi-1")
			below(t, fx, "pi", "pi-2")
			putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "12g"})
			code, out := createShop(t, fx, token, `{"host":"c.example.com"}`)
			fsWant(t, "create with pi-2 below", code, out, http.StatusConflict, fsC04)
			fsAtFloor(t, fx, "pi-2")
			createShopAt(t, fx, token, "c.example.com")
		})
		t.Run("copies "+name, func(t *testing.T) {
			fx, token := copiesWorld(t)
			fsAtFloor(t, fx, "pi-1")
			below(t, fx, "pi", "pi-2")
			putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "12g"})
			code, out := copiesPut(t, fx, token, `{"copies":2}`)
			fsWant(t, "copies 2 with pi-2 below", code, out, http.StatusConflict, fsC04)
			fsAtFloor(t, fx, "pi-2")
			code, out = copiesPut(t, fx, token, `{"copies":2}`)
			fsWant(t, "copies 2 all at the floor", code, out, http.StatusOK, "")
		})
		t.Run("place "+name, func(t *testing.T) {
			fx, token, _ := fleetBoxWorld(t, "code-fsf-place-"+name, "pi-1")
			fsAtFloor(t, fx, "pi-1")
			sizeFleet(t, fx, "big", fx.sqid, "bg-1", "bg-2")
			fsBeat(t, fx, "big", "bg-1", 32768, release.FleetSizesFloor, "none", "")
			below(t, fx, "big", "bg-2")
			putFleetRecord(t, fx, "shop", "a.example.com", nil)
			putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "12g"})
			code, out := fsPlace(t, fx, token, "fleet/big")
			fsWant(t, "place onto big with bg-2 below", code, out, http.StatusConflict, fsC04)
			if r := shopRec(t, fx, "a.example.com"); r.Region != "fleet/pi" {
				t.Fatalf("a refused move left the record at %q", r.Region)
			}
			fsBeat(t, fx, "big", "bg-2", 32768, release.FleetSizesFloor, "none", "")
			code, out = fsPlace(t, fx, token, "fleet/big")
			fsWant(t, "place onto big all at the floor", code, out, http.StatusOK, "")
		})
	}
	// R16's amendment, mirrored: a prev below the floor is harmless once
	// the box's last apply finished.
	t.Run("prev below, apply finished", func(t *testing.T) {
		fx, token, _ := fleetBoxWorld(t, "code-fsf-applied", "pi-1")
		fsAtFloor(t, fx, "pi-1")
		total := int64(32768) << 20
		b := status.Box{Label: "pi-1", GeneratedAt: time.Now(), Metrics: &status.BoxMetrics{Layout: &status.LayoutReport{Mode: "nested"},
			RootfsReady: true, Release: release.FleetSizesFloor, PrevRelease: fsBelow, ApplyFinished: true, MemTotalBytes: &total}}
		if err := status.WriteBox(context.Background(), release.NewPrefixStore(fx.rel, "fleets/pi/"), b); err != nil {
			t.Fatal(err)
		}
		code, out := fsPolicyPut(t, fx, token, `{"default_size":"12g"}`)
		fsWant(t, "12g, prev below with its apply finished", code, out, http.StatusOK, "")
	})
	// Existing sizes are unaffected: xlarge with a box and the console
	// below the floor goes through every door as today.
	t.Run("xlarge unaffected", func(t *testing.T) {
		fx, token := copiesWorld(t)
		fsAtFloor(t, fx, "pi-1")
		fsBeat(t, fx, "pi", "pi-2", 32768, fsBelow, fsBelow, "")
		fx.srv.consoleBuild = fsBelow
		code, out := fsPolicyPut(t, fx, token, `{"default_size":"xlarge"}`)
		fsWant(t, "xlarge below the floor", code, out, http.StatusOK, "")
		code, out = copiesPut(t, fx, token, `{"copies":2}`)
		fsWant(t, "copies 2 at xlarge below the floor", code, out, http.StatusOK, "")
	})
}

// TestFleetSizeFloorOtherInstance: every reader of the app's policy
// counts, so A's override is refused while B's box is below the floor.
func TestFleetSizeFloorOtherInstance(t *testing.T) {
	fx, token, _ := fleetBoxWorld(t, "code-fsf-other", "pi-1", "pi-2")
	fsAtFloor(t, fx, "pi-1")
	fsBeat(t, fx, "pi", "pi-2", 32768, fsBelow, "none", "")
	putFleetRecord(t, fx, "shop", "a.example.com", func(r *provision.Record) { r.FleetBox = "pi-1" })
	putFleetRecord(t, fx, "shop", "b.example.com", func(r *provision.Record) { r.FleetBox = "pi-2" })
	code, out := fsPolicyPut(t, fx, token, `{"size":{"host":"a.example.com","value":"4g"}}`)
	fsWant(t, "4g on A with B's box below", code, out, http.StatusConflict, fsC04)
}

// TestFleetSizeFloorRelabel: A at 4g and B at xlarge; a 32 GiB box below
// the floor joins the roster and holds nothing. B, relabelled off a lost
// box, goes to pi-1 and never to the new box.
func TestFleetSizeFloorRelabel(t *testing.T) {
	fx, _, reg := fleetBoxWorld(t, "code-fsf-relabel", "pi-1", "pi-2")
	registerFleetBox(t, reg, "pi", "pi-3")
	fsAtFloor(t, fx, "pi-1", "pi-2")
	fsBeat(t, fx, "pi", "pi-3", 32768, fsBelow, "none", "")
	placeBlog(t, fx)
	putFleetRecord(t, fx, "blog", "c.example.com", func(r *provision.Record) { r.FleetBox = "pi-1" })
	putFleetRecord(t, fx, "shop", "a.example.com", func(r *provision.Record) { r.FleetBox = "pi-1" })
	putFleetRecord(t, fx, "shop", "b.example.com", func(r *provision.Record) { r.FleetBox = "pi-2" })
	a := shopRec(t, fx, "a.example.com")
	putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "xlarge", Sizes: map[string]apppolicy.SizeOverride{a.Host: {Size: "4g", CreatedAt: a.CreatedAt}}})
	beat(t, fx, "pi-2", time.Now().Add(-2*time.Hour), nil) // lost
	relabelPass(t, fx)
	if b := shopRec(t, fx, "b.example.com"); b.FleetBox != "pi-1" {
		t.Fatalf("b relabelled to %q; want pi-1, never pi-3 below the floor", b.FleetBox)
	}
}

// TestFleetSizeFloorConsoleBuild: a console below the floor, or one whose
// build is not a release, refuses a fleet size.
func TestFleetSizeFloorConsoleBuild(t *testing.T) {
	for _, build := range []string{fsBelow, "ac9ee36"} {
		t.Run(build, func(t *testing.T) {
			fx, token, _ := fleetBoxWorld(t, "code-fsf-console-"+build, "pi-1")
			fsAtFloor(t, fx, "pi-1")
			putFleetRecord(t, fx, "shop", "a.example.com", nil)
			fx.srv.consoleBuild = build
			code, out := fsPolicyPut(t, fx, token, `{"default_size":"4g"}`)
			fsWant(t, "4g on a console at "+build, code, out, http.StatusConflict, fsC04)
			putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "4g"})
			code, out = createShop(t, fx, token, `{"host":"c.example.com"}`)
			fsWant(t, "create on a console at "+build, code, out, http.StatusConflict, fsC04)
		})
	}
}

// fsBreakPointer makes channel's router pointer unreadable.
func fsBreakPointer(t *testing.T, fx *consoleFixture, channel string) {
	t.Helper()
	rfPublish(t, fx, channel, release.FleetSizesFloor)
	key := release.SystemPointerKey("router", channel)
	_, tag, err := fx.rel.Get(context.Background(), key)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(context.Background(), key, []byte("broken"), tag); err != nil {
		t.Fatal(err)
	}
}

// TestFleetSizeFloorUnreadable: a followed channel whose pointer cannot be
// read refuses: the size doors with sizeUnreadMsg, the copies door with
// copiesUnread, as it does today. A followed pointer below the floor
// refuses with PS-2-C04; one no box follows is not read.
func TestFleetSizeFloorUnreadable(t *testing.T) {
	t.Run("policy", func(t *testing.T) {
		fx, token, _ := fleetBoxWorld(t, "code-fsf-unread", "pi-1")
		fsAtFloor(t, fx, "pi-1")
		putFleetRecord(t, fx, "shop", "a.example.com", nil)
		fsBreakPointer(t, fx, "stable")
		code, out := fsPolicyPut(t, fx, token, `{"default_size":"4g"}`)
		fsWant(t, "4g with stable unreadable", code, out, http.StatusServiceUnavailable, fsUnread)
	})
	t.Run("policy below", func(t *testing.T) {
		fx, token, _ := fleetBoxWorld(t, "code-fsf-chbelow", "pi-1")
		fsAtFloor(t, fx, "pi-1")
		putFleetRecord(t, fx, "shop", "a.example.com", nil)
		rfPublish(t, fx, "canary", fsBelow)
		code, h, out := policyReq(t, fx, http.MethodPut, "shop", token, `{"default_size":"4g"}`, policyCreate)
		fsWant(t, "4g with canary below and followed by nobody", code, out, http.StatusOK, "")
		fsBeat(t, fx, "pi", "pi-1", 32768, release.FleetSizesFloor, "none", "canary")
		code, _, out = policyReq(t, fx, http.MethodPut, "shop", token, `{"default_size":"6g"}`, policyIfMatch(h.Get("ETag")))
		fsWant(t, "6g with pi-1 on canary below", code, out, http.StatusConflict, fsC04)
	})
	t.Run("copies", func(t *testing.T) {
		fx, token := copiesWorld(t)
		fsAtFloor(t, fx, "pi-1", "pi-2")
		putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "12g"})
		fsBreakPointer(t, fx, "stable")
		code, out := copiesPut(t, fx, token, `{"copies":2}`)
		fsWant(t, "copies 2 at 12g with stable unreadable", code, out, http.StatusServiceUnavailable, copiesUnread)
	})
	t.Run("place", func(t *testing.T) {
		fx, token, _ := fleetBoxWorld(t, "code-fsf-unread-place", "pi-1")
		fsAtFloor(t, fx, "pi-1")
		sizeFleet(t, fx, "big", fx.sqid, "bg-1")
		fsBeat(t, fx, "big", "bg-1", 32768, release.FleetSizesFloor, "none", "canary")
		putFleetRecord(t, fx, "shop", "a.example.com", nil)
		putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "12g"})
		fsBreakPointer(t, fx, "canary")
		code, out := fsPlace(t, fx, token, "fleet/big")
		fsWant(t, "place onto big with canary unreadable", code, out, http.StatusServiceUnavailable, fsUnread)
	})
}

// TestFleetSizeFloorPlaceChannel: placement onto another fleet whose box
// follows a channel already below the floor is refused for an app with a
// fleet size, and allowed for one without (coordinator ruling, Task 3).
func TestFleetSizeFloorPlaceChannel(t *testing.T) {
	world := func(t *testing.T, code string, size string) (*consoleFixture, string) {
		fx, token, _ := fleetBoxWorld(t, code, "pi-1")
		fsAtFloor(t, fx, "pi-1")
		sizeFleet(t, fx, "big", fx.sqid, "bg-1")
		fsBeat(t, fx, "big", "bg-1", 32768, release.FleetSizesFloor, "none", "canary")
		rfPublish(t, fx, "canary", fsBelow)
		putFleetRecord(t, fx, "shop", "a.example.com", nil)
		putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: size})
		return fx, token
	}
	t.Run("12g", func(t *testing.T) {
		fx, token := world(t, "code-fsf-pch-12g", "12g")
		code, out := fsPlace(t, fx, token, "fleet/big")
		fsWant(t, "place 12g onto big following canary below", code, out, http.StatusConflict, fsC04)
		if r := shopRec(t, fx, "a.example.com"); r.Region != "fleet/pi" {
			t.Fatalf("a refused move left the record at %q", r.Region)
		}
		rfPublish(t, fx, "canary", release.FleetSizesFloor)
		code, out = fsPlace(t, fx, token, "fleet/big")
		fsWant(t, "place 12g onto big once canary is at the floor", code, out, http.StatusOK, "")
	})
	t.Run("xlarge", func(t *testing.T) {
		fx, token := world(t, "code-fsf-pch-xl", "xlarge")
		code, out := fsPlace(t, fx, token, "fleet/big")
		fsWant(t, "place xlarge onto big following canary below", code, out, http.StatusOK, "")
	})
}

// TestFleetSizeFloorJudge: a system publication below the floor to a
// channel a box of a fleet whose app uses a fleet size (default or
// override) follows is refused with PS-2-C15; with no fleet size in use,
// or on a channel no such box follows, it is not (R6 bullet 2).
func TestFleetSizeFloorJudge(t *testing.T) {
	world := func(t *testing.T, code string, p func(a provision.Record) apppolicy.Policy) *consoleFixture {
		fx, _, _ := fleetBoxWorld(t, code, "pi-1")
		fsAtFloor(t, fx, "pi-1")
		putFleetRecord(t, fx, "shop", "a.example.com", nil)
		putShopPolicy(t, fx, p(*shopRec(t, fx, "a.example.com")))
		return fx
	}
	publish := func(fx *consoleFixture, channel, v string) error {
		_, err := fx.srv.promoteHostUpdate(context.Background(), fcRelease(v), "router", channel, release.SystemPromoteOptions{})
		return err
	}
	for name, p := range map[string]func(a provision.Record) apppolicy.Policy{
		"default": func(provision.Record) apppolicy.Policy { return apppolicy.Policy{DefaultSize: "8g"} },
		"override": func(a provision.Record) apppolicy.Policy {
			return apppolicy.Policy{Sizes: map[string]apppolicy.SizeOverride{a.Host: {Size: "8g", CreatedAt: a.CreatedAt}}}
		},
		"stale": func(provision.Record) apppolicy.Policy {
			return apppolicy.Policy{Sizes: map[string]apppolicy.SizeOverride{"gone.example.com": {Size: "8g", CreatedAt: time.Unix(1, 0)}}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			fx := world(t, "code-fsf-judge-"+name, p)
			err := publish(fx, "stable", fsBelow)
			if !errors.Is(err, errReplicaFloorPromotion) || err.Error() != fsC15 {
				t.Fatalf("publish %s to stable with a fleet size in use = %v; want PS-2-C15", fsBelow, err)
			}
			if v := rfPointer(t, fx, "stable"); v != "" {
				t.Fatalf("stable = %q after a refused publication", v)
			}
			if err := publish(fx, "canary", fsBelow); err != nil {
				t.Fatalf("publish to canary, which no box follows = %v", err)
			}
			if err := publish(fx, "stable", release.FleetSizesFloor); err != nil {
				t.Fatalf("publish the floor = %v", err)
			}
		})
	}
	t.Run("no fleet size", func(t *testing.T) {
		fx := world(t, "code-fsf-judge-none", func(provision.Record) apppolicy.Policy { return apppolicy.Policy{DefaultSize: "xlarge"} })
		if err := publish(fx, "stable", fsBelow); err != nil {
			t.Fatalf("publish %s with no fleet size = %v", fsBelow, err)
		}
	})
}

// TestFleetSizeFloorBothOrders (R11): the policy door and a publication
// race under replicaFloorMu. Whichever takes it first, the run never ends
// with a fleet size in the policy and a below-floor pointer on a channel
// the app's box follows.
func TestFleetSizeFloorBothOrders(t *testing.T) {
	setup := func(t *testing.T, code string) (*consoleFixture, string) {
		fx, token, _ := fleetBoxWorld(t, code, "pi-1")
		fsAtFloor(t, fx, "pi-1")
		putFleetRecord(t, fx, "shop", "a.example.com", nil)
		return fx, token
	}
	publish := func(fx *consoleFixture) error {
		_, err := fx.srv.promoteHostUpdate(context.Background(), fcRelease(fsBelow), "router", "stable", release.SystemPromoteOptions{})
		return err
	}
	policySize := func(t *testing.T, fx *consoleFixture) string {
		p, _, err := apppolicy.Get(context.Background(), fx.rel, fx.pub, fx.sqid, "shop", time.Now())
		if err != nil {
			return ""
		}
		return p.DefaultSize
	}

	t.Run("policy first", func(t *testing.T) {
		fx, token := setup(t, "code-fsf-race-policy")
		s := fx.srv
		ran := false
		pubDone := make(chan error, 1)
		s.replicaFloorHooks.sizeLocked = func() {
			if ran {
				return
			}
			ran = true
			if !fpHeld(&s.replicaFloorMu) {
				t.Error("sizeLocked: replicaFloorMu is not held")
			}
			// The size door holds replicaFloorMu, its barrier passed: the
			// publication reaches the mutex and waits for the policy.
			reached := make(chan struct{})
			s.replicaFloorHooks.beforeLock = func() { close(reached) }
			go func() { pubDone <- publish(fx) }()
			<-reached
		}
		code, out := fsPolicyPut(t, fx, token, `{"default_size":"12g"}`)
		fsWant(t, "12g", code, out, http.StatusOK, "")
		if !ran {
			t.Fatal("the size door never took replicaFloorMu")
		}
		if err := <-pubDone; !errors.Is(err, errReplicaFloorPromotion) || err.Error() != fsC15 {
			t.Fatalf("publication after the 12g policy = %v; want PS-2-C15", err)
		}
		if v := rfPointer(t, fx, "stable"); v != "" || policySize(t, fx) != "12g" {
			t.Fatalf("pointer %q, size %q; want none and 12g", v, policySize(t, fx))
		}
	})
	t.Run("publication first", func(t *testing.T) {
		fx, token := setup(t, "code-fsf-race-pub")
		s := fx.srv
		ran := false
		type result struct {
			code int
			out  string
		}
		putDone := make(chan result, 1)
		s.replicaFloorHooks.locked = func() {
			if ran {
				return
			}
			ran = true
			// The publication holds replicaFloorMu, judged with no fleet
			// size: the size door reaches the mutex and waits.
			reached := make(chan struct{})
			s.replicaFloorHooks.sizeBeforeLock = func() {
				if fpHeld(&s.regionalMu) {
					t.Error("sizeBeforeLock: regionalMu held")
				}
				close(reached)
			}
			go func() {
				code, out := fsPolicyPut(t, fx, token, `{"default_size":"12g"}`)
				putDone <- result{code, out}
			}()
			<-reached
		}
		if err := publish(fx); err != nil {
			t.Fatalf("publication with no fleet size = %v", err)
		}
		if !ran {
			t.Fatal("the publication's locked hook never ran")
		}
		r := <-putDone
		fsWant(t, "12g after the publication", r.code, r.out, http.StatusConflict, fsC04)
		if v := rfPointer(t, fx, "stable"); v != fsBelow || policySize(t, fx) != "" {
			t.Fatalf("pointer %q, size %q; want %s and none", v, policySize(t, fx), fsBelow)
		}
	})
}

// TestFleetSizeFloorCreateChannel (review round 1, P1 1): create runs the
// FleetSizesFloor channel barrier for an app with a fleet size. A followed
// pointer below the floor refuses with PS-2-C04, an unreadable one with
// sizeUnreadMsg, and neither touches an app at xlarge.
func TestFleetSizeFloorCreateChannel(t *testing.T) {
	world := func(t *testing.T, code, size string) (*consoleFixture, string) {
		fx, token, _ := fleetBoxWorld(t, code, "pi-1")
		fsAtFloor(t, fx, "pi-1")
		putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: size})
		return fx, token
	}
	noRecord := func(t *testing.T, fx *consoleFixture) {
		t.Helper()
		if _, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, "shop", "c.example.com"); err == nil {
			t.Fatal("a refused create wrote its record")
		}
	}
	t.Run("below", func(t *testing.T) {
		fx, token := world(t, "code-fsf-new-below", "12g")
		rfPublish(t, fx, "stable", fsBelow)
		code, out := createShop(t, fx, token, `{"host":"c.example.com"}`)
		fsWant(t, "create with stable below", code, out, http.StatusConflict, fsC04)
		noRecord(t, fx)
		rfPublish(t, fx, "stable", release.FleetSizesFloor)
		createShopAt(t, fx, token, "c.example.com")
	})
	t.Run("unreadable", func(t *testing.T) {
		fx, token := world(t, "code-fsf-new-unread", "12g")
		fsBreakPointer(t, fx, "stable")
		code, out := createShop(t, fx, token, `{"host":"c.example.com"}`)
		fsWant(t, "create with stable unreadable", code, out, http.StatusServiceUnavailable, fsUnread)
		noRecord(t, fx)
	})
	t.Run("xlarge", func(t *testing.T) {
		fx, token := world(t, "code-fsf-new-xl", "xlarge")
		rfPublish(t, fx, "stable", fsBelow)
		createShopAt(t, fx, token, "c.example.com")
	})
	t.Run("holds the mutex through the write", func(t *testing.T) {
		fx, token := world(t, "code-fsf-new-hold", "12g")
		s := fx.srv
		held := false
		s.replicaFloorHooks.sizeLocked = func() { held = fpHeld(&s.replicaFloorMu) }
		createShopAt(t, fx, token, "c.example.com")
		if !held {
			t.Fatal("the create passed its barrier without replicaFloorMu")
		}
		if fpHeld(&s.replicaFloorMu) {
			t.Fatal("replicaFloorMu still held after the create")
		}
	})
}

// TestFleetSizeFloorJudgeStrictInventory (review round 1, P1 2): a fresh
// writer holding, a recorded 12g, and a bucket object that cannot be
// verified or read. The policy door would build on an empty base there;
// the downgrade inventory refuses the publication instead.
func TestFleetSizeFloorJudgeStrictInventory(t *testing.T) {
	for _, mode := range []string{"other key", "garbage"} {
		t.Run(mode, func(t *testing.T) {
			fx, token, _ := fleetBoxWorld(t, "code-fsf-strict-"+strings.ReplaceAll(mode, " ", "-"), "pi-1")
			fsAtFloor(t, fx, "pi-1")
			putFleetRecord(t, fx, "shop", "a.example.com", nil)
			code, out := fsPolicyPut(t, fx, token, `{"default_size":"12g"}`)
			fsWant(t, "12g", code, out, http.StatusOK, "")
			key := apppolicy.Key(fx.sqid, "shop")
			_, tag, err := fx.rel.Get(context.Background(), key)
			if err != nil {
				t.Fatal(err)
			}
			if mode == "garbage" {
				if _, err := fx.rel.Put(context.Background(), key, []byte("broken"), tag); err != nil {
					t.Fatal(err)
				}
			} else {
				_, other, err := ed25519.GenerateKey(nil)
				if err != nil {
					t.Fatal(err)
				}
				p := apppolicy.Policy{V: 1, Account: fx.sqid, App: "shop", Revision: 9, SignedAt: time.Now()}
				if _, err := apppolicy.PutIfMatchETag(context.Background(), fx.rel, other, p, tag); err != nil {
					t.Fatal(err)
				}
			}
			// A fresh holding: a deployment bucket and no lease held.
			fx.srv.cfg.Bucket = "deploy"
			_, err = fx.srv.promoteHostUpdate(context.Background(), fcRelease(fsBelow), "router", "stable", release.SystemPromoteOptions{})
			if err == nil {
				t.Fatal("a below-floor publication passed over an unverifiable policy")
			}
			if v := rfPointer(t, fx, "stable"); v != "" {
				t.Fatalf("stable = %q after a refused publication", v)
			}
		})
	}
}
