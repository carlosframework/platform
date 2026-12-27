package lease_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	leasetest "github.com/carlosframework/platform/internal/lease/locktest"
	"github.com/carlosframework/platform/internal/replicagen"
)

// Storage generations, Task 1 (spec §9): the lock and release-marker
// formats of a generations host, sticky across every lock write.

var genOn = lease.AcquireOptions{GenerationsOn: true}

func eligibleProofs() hafresh.Proofs {
	return hafresh.Proofs{GenerationsEligible: true, LocalEligible: func() bool { return true }, SameBoxEmpty: func() (bool, error) { return true, nil }}
}

func genHeld(t *testing.T, fx *leasetest.LockFixture, prefix string, ttl time.Duration, opts lease.AcquireOptions) *lease.Held {
	t.Helper()
	h, err := lease.AcquireHAOptsForTest(ctx, fx.Bucket, prefix, "", hafresh.Marker{V: 1, Box: "a", IID: "i-a", Lifetime: "L1"}, eligibleProofs(), ttl, opts)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// lockFields is the stored lock body's top-level keys.
func lockFields(t *testing.T, fx *leasetest.LockFixture, prefix string) map[string]json.RawMessage {
	t.Helper()
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(fx.LockBody(prefix), &raw); err != nil {
		t.Fatalf("%s: %v", prefix, err)
	}
	return raw
}

// requireGenMarker checks the stored lock is a generations release marker
// at generation gen: owner suffix ;gen=1, record in carlos_release_g, no
// carlos_release, no carlos_generation. It returns the record.
func requireGenMarker(t *testing.T, fx *leasetest.LockFixture, prefix string, gen int64) hafresh.Marker {
	t.Helper()
	raw := lockFields(t, fx, prefix)
	if _, ok := raw["carlos_release"]; ok {
		t.Fatalf("%s: generations marker carries carlos_release: %s", prefix, fx.LockBody(prefix))
	}
	if _, ok := raw["carlos_generation"]; ok {
		t.Fatalf("%s: marker carries carlos_generation: %s", prefix, fx.LockBody(prefix))
	}
	if _, ok := raw["carlos_release_g"]; !ok {
		t.Fatalf("%s: no carlos_release_g: %s", prefix, fx.LockBody(prefix))
	}
	v := lockView(t, fx, prefix)
	if v.Lock.Release == nil || !v.Lock.Release.Gen || !strings.HasSuffix(v.Lock.Owner, ";gen=1") || v.Lock.Owner != hafresh.MarkerOwner(*v.Lock.Release) || v.Lock.Generation != gen {
		t.Fatalf("%s: not a generations marker at %d: %+v", prefix, gen, v)
	}
	return *v.Lock.Release
}

// waitRenewal waits until h has renewed its lock. SafeUntil moves on only
// once a renewal's answer has reached h, with the lock's new ETag, so a
// release after this is made over the renewed lock and never races the
// renewal's answer. The renewal comes on h's own ticker; this looks every
// 5ms.
func waitRenewal(t *testing.T, h *lease.Held) {
	t.Helper()
	from, err := h.SafeUntil()
	if err != nil {
		t.Fatal(err)
	}
	tick := time.NewTicker(5 * time.Millisecond)
	defer tick.Stop()
	timeout := time.After(5 * time.Second)
	for {
		until, err := h.SafeUntil()
		if err != nil {
			t.Fatal(err)
		}
		if until.After(from) {
			return
		}
		select {
		case <-tick.C:
		case <-timeout:
			t.Fatal("no renewal")
		}
	}
}

// A renewal keeps carlos_generation, and the owner and generation.
func TestRenewKeepsCarlosGeneration(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	h := genHeld(t, fx, "instances/h", 3*time.Second, genOn)
	defer h.Release(ctx)
	want := replicagen.Name(1)
	if h.LockGeneration() != 1 || h.GenName() != want {
		t.Fatalf("held generation %d %q, want 1 %q", h.LockGeneration(), h.GenName(), want)
	}
	taken := lockView(t, fx, "instances/h")
	if taken.Lock.GenName != want {
		t.Fatalf("take wrote %+v", taken.Lock)
	}
	waitRenewal(t, h)
	renewed := lockView(t, fx, "instances/h")
	if renewed.Lock.GenName != want || renewed.Lock.Owner != taken.Lock.Owner || renewed.Lock.Generation != 1 || !renewed.Lock.ExpiresAt.After(taken.Lock.ExpiresAt) {
		t.Fatalf("renewal wrote %+v over %+v", renewed.Lock, taken.Lock)
	}
}

// With the switch off and an ordinary lock, every write is today's bytes:
// the take, a renewal and the release marker.
func TestGenerationsOffWritesTodaysLock(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	h := genHeld(t, fx, "instances/h", 3*time.Second, lease.AcquireOptions{})
	if h.GenName() != "" || h.LockGeneration() != 1 {
		t.Fatalf("held %q %d", h.GenName(), h.LockGeneration())
	}
	today := func(what string) {
		t.Helper()
		v := lockView(t, fx, "instances/h")
		want, _ := json.Marshal(litestream.Lease{Generation: v.Lock.Generation, ExpiresAt: v.Lock.ExpiresAt, Owner: v.Lock.Owner})
		if got := fx.LockBody("instances/h"); !bytes.Equal(got, want) {
			t.Fatalf("%s\n got %s\nwant %s", what, got, want)
		}
	}
	today("take")
	waitRenewal(t, h)
	today("renewal")
	if err := h.Release(ctx); err != nil {
		t.Fatal(err)
	}
	raw := lockFields(t, fx, "instances/h")
	if _, ok := raw["carlos_release"]; !ok || len(raw) != 4 {
		t.Fatalf("release marker %s", fx.LockBody("instances/h"))
	}
	v := lockView(t, fx, "instances/h")
	want, _ := hafresh.MarkerBody(1, *v.Lock.Release)
	if !bytes.Equal(fx.LockBody("instances/h"), want) || strings.Contains(v.Lock.Owner, "gen=") {
		t.Fatalf("release marker %s, want %s", fx.LockBody("instances/h"), want)
	}
}

// Generations mode is sticky on an eligible box (Option A: a group
// member): every take of a generations lock writes carlos_generation, the
// switch off or on; the switch adds it over an ordinary lock; off over an
// ordinary lock, nothing. TestIneligibleBoxRefusesGenerationsLocks is the
// other side.
func TestGenerationsStickyAcrossTakes(t *testing.T) {
	now := time.Now()
	mine := hafresh.OwnerFor(hafresh.Self{Ref: "a", IID: "i-a"}, 9, true)
	ordinary, _ := hafresh.MarkerBody(3, hafresh.Marker{V: 1, Box: "b", IID: "i-b", Clean: true, At: now})
	genMarker, _ := hafresh.MarkerBody(3, hafresh.Marker{V: 1, Box: "b", IID: "i-b", Clean: true, At: now, Gen: true})
	// A crash right after a generations take, before any head read: this
	// box's own expired generations lock, recovered with the emptiness
	// proof.
	crashed, _ := json.Marshal(hafresh.Lock{Generation: 3, ExpiresAt: now.Add(-time.Minute), Owner: mine, GenName: replicagen.Name(3)})
	for _, c := range []struct {
		name string
		body []byte
		opts lease.AcquireOptions
		want string
	}{
		{"generations marker, switch off", genMarker, lease.AcquireOptions{}, replicagen.Name(4)},
		{"generations marker, switch on", genMarker, genOn, replicagen.Name(4)},
		{"crash after a generations take, switch off", crashed, lease.AcquireOptions{}, replicagen.Name(4)},
		{"ordinary marker, switch on", ordinary, genOn, replicagen.Name(4)},
		{"ordinary marker, switch off", ordinary, lease.AcquireOptions{}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			haBox(t)
			fx := leasetest.NewLockFixture(t)
			fx.PutLock("instances/h", c.body)
			h := genHeld(t, fx, "instances/h", lease.LeaseTTL, c.opts)
			v := lockView(t, fx, "instances/h")
			if v.Lock.Generation != 4 || v.Lock.GenName != c.want || h.LockGeneration() != 4 || h.GenName() != c.want {
				t.Fatalf("took %+v (held %d %q), want generation 4 %q", v.Lock, h.LockGeneration(), h.GenName(), c.want)
			}
			if err := h.Release(ctx); err != nil {
				t.Fatal(err)
			}
			if c.want != "" {
				requireGenMarker(t, fx, "instances/h", 4)
			} else if m := lockView(t, fx, "instances/h").Lock.Release; m == nil || m.Gen {
				t.Fatalf("ordinary release %s", fx.LockBody("instances/h"))
			}
		})
	}
}

// GenerationsFirstWake (a fixed box on single) starts an instance with no
// lock in generations, and leaves every other lock's format as it is.
func TestGenerationsFirstWakeOnlyOverAnAbsentLock(t *testing.T) {
	now := time.Now()
	first := lease.AcquireOptions{GenerationsFirstWake: true}
	ordinary, _ := hafresh.MarkerBody(3, hafresh.Marker{V: 1, Box: "a", IID: "i-a", Clean: true, At: now})
	genMarker, _ := hafresh.MarkerBody(3, hafresh.Marker{V: 1, Box: "a", IID: "i-a", Clean: true, At: now, Gen: true})
	expired, _ := json.Marshal(hafresh.Lock{Generation: 3, ExpiresAt: now.Add(-time.Minute), Owner: hafresh.OwnerFor(hafresh.Self{Ref: "a", IID: "i-a"}, 9, true)})
	ineligible := eligibleProofs()
	ineligible.GenerationsEligible = false
	duty := func(fx *leasetest.LockFixture, p hafresh.Proofs, opts ...lease.AcquireOptions) (*lease.Held, error) {
		return lease.AcquireHAForDuty(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1, Box: "a", IID: "i-a", Lifetime: "L1"}, p, nil, opts...)
	}
	for _, c := range []struct {
		name   string
		body   []byte
		proofs hafresh.Proofs
		opts   []lease.AcquireOptions
		gen    int64
		want   string
	}{
		{"absent", nil, eligibleProofs(), []lease.AcquireOptions{first}, 1, replicagen.Name(1)},
		{"absent, merged with another option", nil, eligibleProofs(), []lease.AcquireOptions{first, {}}, 1, replicagen.Name(1)},
		{"absent, a box that takes none", nil, ineligible, []lease.AcquireOptions{first}, 1, ""},
		{"ordinary marker", ordinary, eligibleProofs(), []lease.AcquireOptions{first}, 4, ""},
		{"ordinary expired lock", expired, eligibleProofs(), []lease.AcquireOptions{first}, 4, ""},
		{"generations marker", genMarker, eligibleProofs(), []lease.AcquireOptions{first}, 4, replicagen.Name(4)},
	} {
		t.Run(c.name, func(t *testing.T) {
			haBox(t)
			fx := leasetest.NewLockFixture(t)
			if c.body != nil {
				fx.PutLock("instances/h", c.body)
			}
			h, err := duty(fx, c.proofs, c.opts...)
			if err != nil {
				t.Fatal(err)
			}
			defer h.Release(ctx)
			if v := lockView(t, fx, "instances/h"); v.Lock.Generation != c.gen || v.Lock.GenName != c.want || h.GenName() != c.want {
				t.Fatalf("took %+v (held %q), want generation %d %q", v.Lock, h.GenName(), c.gen, c.want)
			}
		})
	}
	// The format follows the round that won: a first wake that loses its
	// write to an ordinary marker takes an ordinary lock.
	t.Run("absent, then an ordinary marker", func(t *testing.T) {
		haBox(t)
		fx := leasetest.NewLockFixture(t)
		var once sync.Once
		fx.BeforeWrite(func(string, string) { once.Do(func() { fx.PutLock("instances/h", ordinary) }) })
		h, err := duty(fx, eligibleProofs(), first)
		if err != nil {
			t.Fatal(err)
		}
		defer h.Release(ctx)
		if v := lockView(t, fx, "instances/h"); v.Lock.Generation != 4 || v.Generations() || h.GenName() != "" {
			t.Fatalf("took %+v, want an ordinary lock at generation 4", v.Lock)
		}
	})
}

// The mode is derived inside each CAS round: a round that loses to a
// generations marker written after its read reclassifies it, and its take
// writes carlos_generation, the switch off.
func TestGenerationsStickyInsideEachRound(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	ordinary, _ := hafresh.MarkerBody(3, hafresh.Marker{V: 1, Box: "b", IID: "i-b", Clean: true})
	genMarker, _ := hafresh.MarkerBody(5, hafresh.Marker{V: 1, Box: "c", IID: "i-c", Clean: true, Gen: true})
	fx.PutLock("instances/h", ordinary)
	var once sync.Once
	fx.BeforeWrite(func(string, string) { once.Do(func() { fx.PutLock("instances/h", genMarker) }) })
	h := genHeld(t, fx, "instances/h", lease.LeaseTTL, lease.AcquireOptions{})
	defer h.Release(ctx)
	if r := fx.Requests(); !slices.Equal(r, []string{"GET instances/h/lock.json", "PUT instances/h/lock.json", "GET instances/h/lock.json", "PUT instances/h/lock.json"}) {
		t.Fatalf("%v", r)
	}
	if v := lockView(t, fx, "instances/h"); v.Lock.Generation != 6 || v.Lock.GenName != replicagen.Name(6) || h.GenName() != replicagen.Name(6) {
		t.Fatalf("took %+v", v.Lock)
	}
	if v := h.View(); !v.Generations() || v.Lock.Generation != 5 {
		t.Fatalf("View is not the generations marker the winning round classified: %+v", v)
	}
}

// Every release of a generations lock writes the generations marker:
// before replication (Release, ReleaseMarker: settled), the clean release,
// Close (unclean), and an acquire's late-acknowledgement cleanup.
func TestGenerationsReleaseUsesGenMarker(t *testing.T) {
	type release func(t *testing.T, fx *leasetest.LockFixture, prefix string) (gen int64)
	for name, c := range map[string]struct {
		do      release
		clean   bool
		settled bool
	}{
		"release before replication": {func(t *testing.T, fx *leasetest.LockFixture, p string) int64 {
			h := genHeld(t, fx, p, lease.LeaseTTL, genOn)
			if err := h.Release(ctx); err != nil {
				t.Fatal(err)
			}
			return h.LockGeneration()
		}, false, true},
		"settled marker": {func(t *testing.T, fx *leasetest.LockFixture, p string) int64 {
			h := genHeld(t, fx, p, lease.LeaseTTL, genOn)
			if err := h.ReleaseMarker(ctx, hafresh.Marker{V: 1}); err != nil {
				t.Fatal(err)
			}
			return h.LockGeneration()
		}, false, true},
		"clean release": {func(t *testing.T, fx *leasetest.LockFixture, p string) int64 {
			h := genHeld(t, fx, p, lease.LeaseTTL, genOn)
			lease.SetReplicaClientForTest(h, lsfile.NewReplicaClient(t.TempDir()))
			lease.SwitchedTakeForTest(h) // a generations lock replicates only after its switch
			r, err := h.Replicate(ctx, tempDB(t), 0)
			if err != nil {
				t.Fatal(err)
			}
			txid, err := r.Finish(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := r.ReleaseMarker(ctx, hafresh.Marker{V: 1, TXID: txid, FilesGen: "3:ab", Clean: true}); err != nil {
				t.Fatal(err)
			}
			return h.LockGeneration()
		}, true, false},
		"close": {func(t *testing.T, fx *leasetest.LockFixture, p string) int64 {
			h := genHeld(t, fx, p, lease.LeaseTTL, genOn)
			lease.SetReplicaClientForTest(h, lsfile.NewReplicaClient(t.TempDir()))
			lease.SwitchedTakeForTest(h) // a generations lock replicates only after its switch
			r, err := h.Replicate(ctx, tempDB(t), 0)
			if err != nil {
				t.Fatal(err)
			}
			if err := r.Close(ctx); err != nil {
				t.Fatal(err)
			}
			return h.LockGeneration()
		}, false, false},
		"late acknowledgement": {func(t *testing.T, fx *leasetest.LockFixture, p string) int64 {
			delayPutAck(t, fx, 4*time.Second)
			if _, err := lease.AcquireHAOptsForTest(ctx, fx.Bucket, p, "", hafresh.Marker{V: 1, Box: "a", IID: "i-a", Lifetime: "L1"}, eligibleProofs(), 3*time.Second, genOn); err == nil {
				t.Fatal("late ack accepted")
			}
			return 1
		}, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			haBox(t)
			fx := leasetest.NewLockFixture(t)
			gen := c.do(t, fx, "instances/h")
			m := requireGenMarker(t, fx, "instances/h", gen)
			if m.Clean != c.clean || m.Settled != c.settled || m.Box != "a" || m.IID != "i-a" || m.Lifetime != "L1" {
				t.Fatalf("marker %+v, want clean %v settled %v", m, c.clean, c.settled)
			}
		})
	}
}

// The legacy acquire refuses every generations lock (HA-format), even one
// under a legacy owner, and writes nothing but its refused create.
func TestLegacyAcquireRefusesGenerationsLocks(t *testing.T) {
	now := time.Now()
	genMarker, _ := hafresh.MarkerBody(3, hafresh.Marker{V: 1, Box: "b", IID: "i-b", Clean: true, Gen: true})
	heldHA, _ := json.Marshal(hafresh.Lock{Generation: 3, ExpiresAt: now.Add(-time.Hour), Owner: hafresh.OwnerFor(hafresh.Self{Ref: "b", IID: "i-b"}, 9, true), GenName: replicagen.Name(3)})
	legacyOwner, _ := json.Marshal(hafresh.Lock{Generation: 3, ExpiresAt: now.Add(-time.Hour), Owner: "ip-10-0-0-1:77", GenName: replicagen.Name(3)})
	for name, body := range map[string][]byte{"generations marker": genMarker, "expired generations lock": heldHA, "legacy owner": legacyOwner} {
		fx := leasetest.NewLockFixture(t)
		fx.PutLock("instances/h", body)
		_, err := lease.Acquire(ctx, fx.Bucket, "instances/h", "")
		var ha *lease.HALockError
		if !errors.As(err, &ha) || !bytes.Equal(fx.LockBody("instances/h"), body) {
			t.Fatalf("%s: legacy path took a generations lock: %v", name, err)
		}
		if w := writes(fx); !slices.Equal(w, []string{"PUT instances/h/lock.json"}) {
			t.Fatalf("%s: writes %v", name, w)
		}
	}
}

// The HA acquire's budget is unchanged by the mode: a take over a
// generations marker is one GET and one PUT.
func TestGenerationsTakeCostsOneGetOnePut(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	genMarker, _ := hafresh.MarkerBody(3, hafresh.Marker{V: 1, Box: "b", IID: "i-b", Clean: true, Gen: true})
	fx.PutLock("instances/h", genMarker)
	h := genHeld(t, fx, "instances/h", lease.LeaseTTL, lease.AcquireOptions{})
	defer h.Release(ctx)
	if r := fx.Requests(); !slices.Equal(r, []string{"GET instances/h/lock.json", "PUT instances/h/lock.json"}) {
		t.Fatalf("%v", r)
	}
}

// A failed generations release is owed as the generations marker it built,
// and its retry writes that marker.
func TestGenerationsObligationRetriesGenMarker(t *testing.T) {
	haBox(t)
	fx := leasetest.NewLockFixture(t)
	h := genHeld(t, fx, "instances/h", lease.LeaseTTL, genOn)
	fx.FailNextMatching(http.MethodPut, http.StatusForbidden, isMarkerBody)
	var oe *lease.ObligationError
	if err := h.Release(ctx); !errors.As(err, &oe) {
		t.Fatalf("want an ObligationError: %v", err)
	}
	if !bytes.Contains(oe.Obligation.Body, []byte(`"carlos_release_g"`)) || !bytes.Contains(oe.Obligation.Body, []byte(`;gen=1"`)) {
		t.Fatalf("owed body %s", oe.Obligation.Body)
	}
	if err := lease.RetryObligation(ctx, oe.Obligation); err != nil {
		t.Fatal(err)
	}
	requireGenMarker(t, fx, "instances/h", h.LockGeneration())
}

// Option A (8a3d302 for Paul, 2026-11-19): a box that is not eligible for
// generations (a fixed box, or a group member with the switch off) refuses
// every generations lock, whatever its state, before writing anything, the
// switch on or off; over an ordinary lock it takes today's lock, never a
// generations one, even with the switch on.
func TestIneligibleBoxRefusesGenerationsLocks(t *testing.T) {
	now := time.Now()
	mine := hafresh.OwnerFor(hafresh.Self{Ref: "a", IID: "i-a"}, 9, true)
	other := hafresh.OwnerFor(hafresh.Self{Ref: "b", IID: "i-b"}, 9, true)
	genMarker, _ := hafresh.MarkerBody(3, hafresh.Marker{V: 1, Box: "b", IID: "i-b", Clean: true, At: now, Gen: true})
	expiredOwn, _ := json.Marshal(hafresh.Lock{Generation: 3, ExpiresAt: now.Add(-time.Minute), Owner: mine, GenName: replicagen.Name(3)})
	expiredOther, _ := json.Marshal(hafresh.Lock{Generation: 3, ExpiresAt: now.Add(-time.Minute), Owner: other, GenName: replicagen.Name(3)})
	held, _ := json.Marshal(hafresh.Lock{Generation: 3, ExpiresAt: now.Add(time.Minute), Owner: other, GenName: replicagen.Name(3)})
	ineligible := hafresh.Proofs{
		LocalEligible:   func() bool { return true },
		SameBoxEmpty:    func() (bool, error) { return true, nil },
		OwnerTerminated: func(string) (bool, error) { return true, nil },
		GenerationsFast: true,
	}
	for _, c := range []struct {
		name string
		body []byte
	}{
		{"generations marker", genMarker},
		{"this box's expired generations lock", expiredOwn},
		{"another box's expired generations lock", expiredOther},
		{"a held generations lock", held},
	} {
		for _, opts := range []lease.AcquireOptions{{}, genOn} {
			t.Run(fmt.Sprintf("%s, switch on %v", c.name, opts.GenerationsOn), func(t *testing.T) {
				haBox(t)
				fx := leasetest.NewLockFixture(t)
				fx.PutLock("instances/h", c.body)
				_, err := lease.AcquireHAOptsForTest(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1, Box: "a", IID: "i-a", Lifetime: "L1"}, ineligible, lease.LeaseTTL, opts)
				var re *lease.RefusedError
				if !errors.As(err, &re) || re.Reason != hafresh.ReasonGenerationsIneligible {
					t.Fatalf("acquire = %v, want the ineligible refusal", err)
				}
				if r := fx.Requests(); !slices.Equal(r, []string{"GET instances/h/lock.json"}) {
					t.Fatalf("requests %v, want the one read", r)
				}
				if !bytes.Equal(fx.LockBody("instances/h"), c.body) {
					t.Fatalf("the lock changed: %s", fx.LockBody("instances/h"))
				}
			})
		}
	}
	t.Run("ordinary marker, switch on", func(t *testing.T) {
		haBox(t)
		fx := leasetest.NewLockFixture(t)
		ordinary, _ := hafresh.MarkerBody(3, hafresh.Marker{V: 1, Box: "b", IID: "i-b", Clean: true, At: now})
		fx.PutLock("instances/h", ordinary)
		h, err := lease.AcquireHAOptsForTest(ctx, fx.Bucket, "instances/h", "", hafresh.Marker{V: 1, Box: "a", IID: "i-a", Lifetime: "L1"}, ineligible, lease.LeaseTTL, genOn)
		if err != nil {
			t.Fatal(err)
		}
		defer h.Release(ctx)
		if v := lockView(t, fx, "instances/h"); v.Lock.Generation != 4 || v.Generations() || h.GenName() != "" {
			t.Fatalf("took %+v, want today's lock at generation 4", v.Lock)
		}
	})
}
