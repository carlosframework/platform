package provision

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

// The reconcile pass under a lifetime judge (self-serve moves plan 1, Task
// 6): the decode loop judges every listed record through ObserveWith, and
// the removal loop observes a row's own record key when the pass holds no
// record for it under that key.

// lifeHost is the one hostname these scenes are about.
const lifeHost = "a.shop.example.com"

// lifeScene is a claims-off box: a bucket with the shop account and app (and
// a second app, cart, for the cross-owner scenes), a registry, and a pass
// configuration with the box's judge.
type lifeScene struct {
	s    *release.DirStore
	sqid string
	reg  *registry.Registry
	path string // the registry's file
	cfg  ReconcileConfig
	// dryDeleted is set by a test's DeleteIfHold that a dry run must not call.
	dryDeleted bool
}

func newLifeScene(t *testing.T) *lifeScene {
	t.Helper()
	s, sqid := shopSetup(t)
	if err := PutManifest(ctx, s, sqid, "cart", Manifest{Schema: 1, App: "cart", Domain: "shop.example.com"}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "registry.db")
	reg, err := registry.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return &lifeScene{s: s, sqid: sqid, reg: reg, path: path,
		cfg: ReconcileConfig{Region: "ie", DataDir: "/data", Judge: NewLifetimeJudge()}}
}

// record is the shop (or another app's) record for lifeHost at incarnation
// inc; 0 is a fieldless legacy record.
func (x *lifeScene) record(app string, inc uint64) Record {
	rec := shopRecord(x.sqid)
	rec.App, rec.Incarnation = app, inc
	return rec
}

// put writes value under key whatever is there, and returns the etag.
func (x *lifeScene) put(t *testing.T, key string, value any) string {
	t.Helper()
	_, tag := judgePut(t, x.s, key, value)
	return tag
}

func (x *lifeScene) putRecord(t *testing.T, rec Record) string {
	t.Helper()
	return x.put(t, RecordKey(rec.Account, rec.App, rec.Host), rec)
}

func (x *lifeScene) putSlot(t *testing.T, app string, inc uint64, state string) {
	t.Helper()
	x.put(t, HostIncarnationKey(lifeHost), HostIncarnation{Account: x.sqid, App: app, Incarnation: inc, State: state})
}

func (x *lifeScene) deleteRecord(t *testing.T, app string) {
	t.Helper()
	if err := x.s.Delete(ctx, RecordKey(x.sqid, app, lifeHost)); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func (x *lifeScene) pass(t *testing.T) {
	t.Helper()
	if err := Reconcile(ctx, x.s, x.reg, x.cfg); err != nil {
		t.Fatal(err)
	}
}

func (x *lifeScene) row(t *testing.T) *registry.Route {
	t.Helper()
	rt, err := x.reg.Get(lifeHost)
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

// minted runs a pass that must mint the row for app and returns it.
func (x *lifeScene) minted(t *testing.T, app string) registry.Route {
	t.Helper()
	x.pass(t)
	rt := x.row(t)
	if rt == nil || rt.App != app || !rt.Provisioned {
		t.Fatalf("row after the minting pass = %+v, want %s's", rt, app)
	}
	return *rt
}

func TestReconcileRemovesARecordBehindItsSlot(t *testing.T) {
	for _, c := range []struct {
		name  string
		inc   uint64 // the record's incarnation; 0 is fieldless
		after func(t *testing.T, x *lifeScene)
	}{
		{name: "fieldless record beside a retired slot", inc: 0, after: func(t *testing.T, x *lifeScene) {
			x.putSlot(t, "shop", 1, SlotRetired)
		}},
		{name: "incarnation 1 behind a retired slot", inc: 1, after: func(t *testing.T, x *lifeScene) {
			x.putSlot(t, "shop", 1, SlotRetired)
		}},
		{name: "incarnation 1 behind incarnation 2", inc: 1, after: func(t *testing.T, x *lifeScene) {
			x.putSlot(t, "shop", 2, SlotLive)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := newLifeScene(t)
			x.putRecord(t, x.record("shop", c.inc))
			if c.inc > 0 {
				x.putSlot(t, "shop", c.inc, SlotLive)
			}
			x.minted(t, "shop")
			c.after(t, x)

			// Claims on, the judge is nil and the pass reads no slot: the
			// row stays, exactly as today.
			claimsOn := x.cfg
			claimsOn.Judge = nil
			if err := Reconcile(ctx, x.s, x.reg, claimsOn); err != nil {
				t.Fatal(err)
			}
			if x.row(t) == nil {
				t.Fatal("a nil judge removed the row")
			}

			x.pass(t)
			if rt := x.row(t); rt != nil {
				t.Fatalf("the row of a record behind its slot survived: %+v", rt)
			}
			// And nothing is minted back on the next pass.
			x.pass(t)
			if rt := x.row(t); rt != nil {
				t.Fatalf("a stale record was minted: %+v", rt)
			}
		})
	}
}

func TestReconcileRemovesATombstone(t *testing.T) {
	x := newLifeScene(t)
	tag := x.putRecord(t, x.record("shop", 1))
	x.putSlot(t, "shop", 1, SlotLive)
	x.minted(t, "shop")
	key := RecordKey(x.sqid, "shop", lifeHost)
	raw, _, err := x.s.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	tomb, err := TombstoneBody(raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := x.s.Put(ctx, key, tomb, tag); err != nil {
		t.Fatal(err)
	}
	x.putSlot(t, "shop", 1, SlotRetired)

	// Today a tombstone is a body this pass cannot use, so it protects the
	// row. A nil judge keeps that.
	claimsOn := x.cfg
	claimsOn.Judge = nil
	if err := Reconcile(ctx, x.s, x.reg, claimsOn); err != nil {
		t.Fatal(err)
	}
	if x.row(t) == nil {
		t.Fatal("a nil judge removed the row of a tombstone")
	}
	x.pass(t)
	if rt := x.row(t); rt != nil {
		t.Fatalf("the row of a tombstone survived: %+v", rt)
	}
}

func TestReconcileKeepsALegacyRecordWithNoSlot(t *testing.T) {
	x := newLifeScene(t)
	x.putRecord(t, x.record("shop", 0))
	x.minted(t, "shop")
	x.pass(t)
	if rt := x.row(t); rt == nil || rt.App != "shop" {
		t.Fatalf("a legacy record with no slot lost its row: %+v", rt)
	}
}

func TestReconcileKeepsAMarkedRecordUnderItsMigrationSlot(t *testing.T) {
	x := newLifeScene(t)
	rec := x.record("shop", 0)
	rec.IncarnationMigrating = "mig_1"
	tag := x.putRecord(t, rec)
	x.put(t, HostIncarnationKey(lifeHost), HostIncarnation{Account: x.sqid, App: "shop", Incarnation: 1, State: SlotLive,
		Intent: "migration mig_1", RecordETag: tag})
	x.minted(t, "shop")
	x.pass(t)
	if rt := x.row(t); rt == nil {
		t.Fatal("a marked record under its migration slot lost its row")
	}
}

// slotFailStore fails every Get of the host's slot once armed.
type slotFailStore struct {
	release.Store
	mu    sync.Mutex
	reads int
	after int // the slot reads that succeed before the failures start
	fail  bool
}

func (s *slotFailStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if strings.HasPrefix(key, "control/host-incarnations/") {
		s.mu.Lock()
		s.reads++
		failing := s.fail && s.reads > s.after
		s.mu.Unlock()
		if failing {
			return nil, "", errors.New("slot read failed")
		}
	}
	return s.Store.Get(ctx, key)
}

func TestReconcileProtectsWhenTheSlotIsUnreadable(t *testing.T) {
	t.Run("the decode loop", func(t *testing.T) {
		x := newLifeScene(t)
		x.putRecord(t, x.record("shop", 1))
		x.putSlot(t, "shop", 1, SlotLive)
		x.minted(t, "shop")
		// The record is now behind its slot, but the slot cannot be read:
		// the row is protected, not removed.
		x.putSlot(t, "shop", 2, SlotLive)
		failing := &slotFailStore{Store: x.s, fail: true}
		if err := Reconcile(ctx, failing, x.reg, x.cfg); err != nil {
			t.Fatal(err)
		}
		if x.row(t) == nil {
			t.Fatal("an unreadable slot removed the row")
		}
	})
	t.Run("a malformed slot", func(t *testing.T) {
		x := newLifeScene(t)
		x.putRecord(t, x.record("shop", 1))
		x.putSlot(t, "shop", 1, SlotLive)
		x.minted(t, "shop")
		x.put(t, HostIncarnationKey(lifeHost), map[string]any{"incarnation": 0})
		x.pass(t)
		if x.row(t) == nil {
			t.Fatal("a malformed slot removed the row")
		}
	})
	t.Run("the removal loop's own observation", func(t *testing.T) {
		// The row is shop's, shop's record is gone and cart holds the
		// hostname: the removal loop observes shop's key itself, and when
		// that observation cannot read the slot the row is protected.
		x := newLifeScene(t)
		x.putRecord(t, x.record("shop", 0))
		x.minted(t, "shop")
		x.deleteRecord(t, "shop")
		x.putRecord(t, x.record("cart", 0))
		failing := &slotFailStore{Store: x.s, fail: true, after: 1} // the decode loop's read of cart's slot
		if err := Reconcile(ctx, failing, x.reg, x.cfg); err != nil {
			t.Fatal(err)
		}
		if rt := x.row(t); rt == nil || rt.App != "shop" {
			t.Fatalf("an unreadable observation removed the row: %+v", rt)
		}
		// Readable, the same evidence retires it.
		x.pass(t)
		if rt := x.row(t); rt != nil && rt.App == "shop" {
			t.Fatalf("shop's row survived its record: %+v", rt)
		}
	})
}

// swapOnFirstRead replaces the record and slot right after the first read of
// the record key: the prefetched body is the predecessor, the slot read
// after it already names the successor.
type swapOnFirstRead struct {
	release.Store
	key  string
	once sync.Once
	swap func()
}

func (s *swapOnFirstRead) Get(ctx context.Context, key string) ([]byte, string, error) {
	raw, tag, err := s.Store.Get(ctx, key)
	if key == s.key {
		s.once.Do(s.swap)
	}
	return raw, tag, err
}

func TestReconcileUsesTheObservation(t *testing.T) {
	x := newLifeScene(t)
	old := x.record("shop", 1)
	old.Channel = "stable"
	x.putRecord(t, old)
	x.putSlot(t, "shop", 1, SlotLive)
	next := x.record("shop", 2)
	next.Channel = "beta"
	s := &swapOnFirstRead{Store: x.s, key: RecordKey(x.sqid, "shop", lifeHost), swap: func() {
		x.putSlot(t, "shop", 2, SlotLive)
		x.putRecord(t, next)
	}}
	if err := Reconcile(ctx, s, x.reg, x.cfg); err != nil {
		t.Fatal(err)
	}
	rt := x.row(t)
	if rt == nil || rt.Channel != "beta" {
		t.Fatalf("row = %+v, want the observation's record (channel beta), not the prefetched one", rt)
	}
}

func TestStaleOverridesAPopulatedKeepView(t *testing.T) {
	for _, held := range []bool{false, true} {
		name := "unheld"
		if held {
			name = "held"
		}
		t.Run(name, func(t *testing.T) {
			x := newLifeScene(t)
			x.putRecord(t, x.record("shop", 0))
			x.minted(t, "shop")
			if held {
				if ok, err := x.reg.SetHoldIf(lifeHost, "moving", "mv_1", ""); err != nil || !ok {
					t.Fatalf("hold = %v, %v", ok, err)
				}
			}
			x.putSlot(t, "shop", 1, SlotRetired)
			var deleted []string
			x.cfg.KeepParticipant = func(string) bool { return true }
			x.cfg.DeleteIfHold = func(host, op string) (bool, error) {
				deleted = append(deleted, host+" "+op)
				return x.reg.DeleteIfHoldWithTimers(host, op)
			}
			x.pass(t)
			if rt := x.row(t); rt != nil {
				t.Fatalf("a keep view kept the row of a stale record: %+v", rt)
			}
			if held && (len(deleted) != 1 || deleted[0] != lifeHost+" mv_1") {
				t.Fatalf("held row deletes = %q, want one DeleteIfHold by its op", deleted)
			}
			if !held && len(deleted) != 0 {
				t.Fatalf("an unheld row went through DeleteIfHold: %q", deleted)
			}
		})
	}
	t.Run("a nil judge keeps today's keep", func(t *testing.T) {
		x := newLifeScene(t)
		x.putRecord(t, x.record("shop", 0))
		x.minted(t, "shop")
		x.putSlot(t, "shop", 1, SlotRetired)
		x.deleteRecord(t, "shop")
		x.cfg.Judge = nil
		x.cfg.KeepParticipant = func(string) bool { return true }
		x.pass(t)
		if x.row(t) == nil {
			t.Fatal("a nil judge bypassed KeepParticipant")
		}
	})
}

func TestCrossOwnerRecreationWithdrawsThePredecessorRow(t *testing.T) {
	type variant struct {
		name    string
		absent  bool // shop's record physically gone (else present behind the slot)
		held    bool
		keepAll bool
	}
	var variants []variant
	for _, absent := range []bool{true, false} {
		for _, held := range []bool{false, true} {
			for _, keep := range []bool{false, true} {
				n := "stale"
				if absent {
					n = "absent"
				}
				if held {
					n += ", held"
				}
				if keep {
					n += ", kept by the view"
				}
				variants = append(variants, variant{n, absent, held, keep})
			}
		}
	}
	for _, v := range variants {
		t.Run(v.name, func(t *testing.T) {
			// Box B minted shop's row at incarnation 1 and missed its
			// retirement; cart has since recreated the hostname at 2.
			x := newLifeScene(t)
			x.putRecord(t, x.record("shop", 1))
			x.putSlot(t, "shop", 1, SlotLive)
			x.minted(t, "shop")
			if v.held {
				if ok, err := x.reg.SetHoldIf(lifeHost, "moving", "mv_1", ""); err != nil || !ok {
					t.Fatalf("hold = %v, %v", ok, err)
				}
			}
			if v.absent {
				x.deleteRecord(t, "shop")
			}
			x.putSlot(t, "cart", 2, SlotLive)
			x.putRecord(t, x.record("cart", 2))
			x.cfg.DeleteIfHold = x.reg.DeleteIfHoldWithTimers
			if v.keepAll {
				x.cfg.KeepParticipant = func(string) bool { return true }
			}

			x.pass(t)
			if rt := x.row(t); rt != nil {
				t.Fatalf("pass 1 left %+v, want the predecessor's row retired", rt)
			}
			x.pass(t)
			if rt := x.row(t); rt == nil || rt.App != "cart" {
				t.Fatalf("pass 2 row = %+v, want cart's minted", rt)
			}
		})
	}
	t.Run("two valid legacy owners: the non-selected key's row is kept", func(t *testing.T) {
		x := newLifeScene(t)
		x.putRecord(t, x.record("shop", 0))
		x.minted(t, "shop")
		// cart sorts first, so the pass selects cart's record for the host.
		x.putRecord(t, x.record("cart", 0))
		x.pass(t)
		x.pass(t)
		if rt := x.row(t); rt == nil || rt.App != "shop" {
			t.Fatalf("row = %+v, want shop's kept as today", rt)
		}
	})
	t.Run("a journaled host is untouched", func(t *testing.T) {
		// An import this box swapped, on a box that cannot act on imports:
		// the journal owns the row, whatever the judge says of its record.
		j := journaledImport(t, seeds.StateSwapped)
		j.cfg.Seeds = nil
		j.cfg.Judge = NewLifetimeJudge()
		if err := PutManifest(ctx, j.s, j.rec.Account, "cart", Manifest{Schema: 1, App: "cart", Domain: "shop.example.com"}); err != nil {
			t.Fatal(err)
		}
		if err := j.s.Delete(ctx, RecordKey(j.rec.Account, j.rec.App, j.rec.Host)); err != nil {
			t.Fatal(err)
		}
		cart := shopRecord(j.rec.Account)
		cart.App, cart.Incarnation = "cart", 2
		judgePut(t, j.s, RecordKey(cart.Account, cart.App, cart.Host), cart)
		judgePut(t, j.s, HostIncarnationKey(cart.Host), HostIncarnation{Account: cart.Account, App: "cart", Incarnation: 2, State: SlotLive})
		for range 2 {
			if err := Reconcile(ctx, j.s, j.reg, j.cfg); err != nil {
				t.Fatal(err)
			}
		}
		j.untouched(t)
	})
	t.Run("a hand-managed row is untouched", func(t *testing.T) {
		x := newLifeScene(t)
		hand := RouteFor(x.record("shop", 0), "/data", "", false, nil)
		hand.Provisioned = false
		if err := x.reg.Upsert(hand); err != nil {
			t.Fatal(err)
		}
		x.putSlot(t, "cart", 2, SlotLive)
		x.putRecord(t, x.record("cart", 2))
		x.pass(t)
		x.pass(t)
		if rt := x.row(t); rt == nil || rt.App != "shop" || rt.Provisioned {
			t.Fatalf("a hand-managed row was touched: %+v", rt)
		}
	})
}

func TestTrashedOwnerCollisionIsRemoved(t *testing.T) {
	x := newLifeScene(t)
	x.putRecord(t, x.record("shop", 0))
	x.minted(t, "shop")
	x.putRecord(t, x.record("cart", 0)) // cart sorts first: recs selects it
	if err := release.TrashApp(ctx, x.s, x.sqid, "shop", "op@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	x.pass(t)
	if rt := x.row(t); rt != nil && rt.App == "shop" {
		t.Fatalf("a trashed owner's colliding row survived: %+v", rt)
	}
}

func TestOutOfScopeValidRecordFollowsTodaysRemoval(t *testing.T) {
	for _, c := range []struct {
		name  string
		move  func(*Record)
		keep  bool
		trash bool
		kept  bool
	}{
		{name: "another region", move: func(r *Record) { r.Region = "uk" }},
		{name: "another pool", move: func(r *Record) { r.Pool = "other" }},
		{name: "another region, kept by the view", move: func(r *Record) { r.Region = "uk" }, keep: true, kept: true},
		{name: "another pool, kept by the view", move: func(r *Record) { r.Pool = "other" }, keep: true, kept: true},
		{name: "another region, the app trashed", move: func(r *Record) { r.Region = "uk" }, trash: true},
		// Today an out-of-scope record is not in the pass's set, so its
		// row's reason is record gone and the trash marker is never asked:
		// the keep view keeps it, trashed or not. Judged, the same.
		{name: "another region, the app trashed, kept by the view", move: func(r *Record) { r.Region = "uk" }, keep: true, trash: true, kept: true},
	} {
		for _, judged := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, judged %v", c.name, judged), func(t *testing.T) {
				x := newLifeScene(t)
				rec := x.record("shop", 1)
				x.putRecord(t, rec)
				x.putSlot(t, "shop", 1, SlotLive)
				x.minted(t, "shop")
				c.move(&rec)
				x.putRecord(t, rec)
				if !judged {
					x.cfg.Judge = nil
				}
				if c.keep {
					x.cfg.KeepParticipant = func(string) bool { return true }
				}
				if c.trash {
					if err := release.TrashApp(ctx, x.s, x.sqid, "shop", "op@example.com", time.Now()); err != nil {
						t.Fatal(err)
					}
				}
				x.pass(t)
				if got := x.row(t) != nil; got != c.kept {
					t.Fatalf("row kept = %v, want %v", got, c.kept)
				}
			})
		}
	}
}

// Managed fleets 1b, rule 9: a fleet box's row whose record is now labelled
// for another box is removed, as a record moved to another region is, with
// the lifetime judge on and off. The judge's observation finds the record
// valid and in this box's region: the label alone must decide. A record left
// on this box, or unlabelled, keeps its row; a running operation's
// participant keeps it too, today's rule for an out-of-scope record.
func TestRelabelledRowIsRemovedNotKept(t *testing.T) {
	for _, c := range []struct {
		name  string
		label string
		keep  bool
		kept  bool
	}{
		{name: "relabelled to another box", label: "pi-2"},
		{name: "relabelled to another box, kept by the view", label: "pi-2", keep: true, kept: true},
		{name: "still this box's", label: "pi-1", kept: true},
		{name: "unlabelled", label: "", kept: true},
	} {
		for _, judged := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, judged %v", c.name, judged), func(t *testing.T) {
				x := newLifeScene(t)
				x.cfg.Region, x.cfg.FleetBox = "fleet/pi", "pi-1"
				rec := x.record("shop", 1)
				rec.Region, rec.FleetBox, rec.FleetBoxAt = "fleet/pi", "pi-1", "2026-10-30T09:00:00Z"
				x.putRecord(t, rec)
				x.putSlot(t, "shop", 1, SlotLive)
				x.minted(t, "shop")
				rec.FleetBox, rec.FleetBoxAt = c.label, "2026-10-30T10:00:00Z"
				rec.FleetBoxMoved = c.label == "pi-2"
				x.putRecord(t, rec)
				if !judged {
					x.cfg.Judge = nil
				}
				if c.keep {
					x.cfg.KeepParticipant = func(string) bool { return true }
				}
				x.pass(t)
				if got := x.row(t) != nil; got != c.kept {
					t.Fatalf("row kept = %v, want %v", got, c.kept)
				}
			})
		}
	}
}

// A record under a retired account is never in the pass's set (the listing
// trusts only known accounts), so its row has always been removed as record
// gone. A judge observing the row's own key must not bring it back.
func TestRetiredAccountRowIsRemovedUnderAJudge(t *testing.T) {
	for _, judged := range []bool{false, true} {
		t.Run(fmt.Sprintf("judged %v", judged), func(t *testing.T) {
			x := newLifeScene(t)
			x.putRecord(t, x.record("shop", 0))
			x.minted(t, "shop")
			// The account is retired: its manifest is tombstoned. The record
			// beside the row is valid (no slot) and in scope.
			putReplace(t, x.s, "accounts/"+x.sqid+"/account.json",
				[]byte(`{"id":`+fmt.Sprint(acctID)+`,"sqid":"`+x.sqid+`","name":"Shop","created_at":"2026-08-02T09:00:00Z","deleted_at":"2026-10-01T09:00:00Z"}`))
			if !judged {
				x.cfg.Judge = nil
			}
			x.pass(t)
			if rt := x.row(t); rt != nil {
				t.Fatalf("a retired account's row survived: %+v", rt)
			}
		})
	}
}

// The removal phase's own observation finds the row's record corrupt: the
// row is protected, where a readable record would let the trash rule
// remove it.
func TestRemovalProtectsACorruptObservation(t *testing.T) {
	x := newLifeScene(t)
	x.putRecord(t, x.record("shop", 0))
	x.minted(t, "shop")
	x.putRecord(t, x.record("cart", 0)) // cart sorts first: the pass selects it
	if err := release.TrashApp(ctx, x.s, x.sqid, "shop", "op@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	// The listing reads shop's body cleanly; the removal phase's read of it
	// (the second) finds it corrupt.
	s := &corruptOnSecondRead{Store: x.s, key: RecordKey(x.sqid, "shop", lifeHost)}
	if err := Reconcile(ctx, s, x.reg, x.cfg); err != nil {
		t.Fatal(err)
	}
	if rt := x.row(t); rt == nil || rt.App != "shop" {
		t.Fatalf("a corrupt observation removed the row: %+v", rt)
	}
	x.pass(t)
	if rt := x.row(t); rt != nil && rt.App == "shop" {
		t.Fatalf("fixture: readable, the trashed owner's row survived: %+v", rt)
	}
}

// corruptOnSecondRead answers key's second and later reads with a body that
// does not decode.
type corruptOnSecondRead struct {
	release.Store
	key   string
	mu    sync.Mutex
	reads int
}

func (s *corruptOnSecondRead) Get(ctx context.Context, key string) ([]byte, string, error) {
	raw, tag, err := s.Store.Get(ctx, key)
	if key == s.key {
		s.mu.Lock()
		s.reads++
		n := s.reads
		s.mu.Unlock()
		if n > 1 && err == nil {
			return []byte("{not json"), tag, nil
		}
	}
	return raw, tag, err
}

// A held row whose record is gone is deleted only while its op still holds
// it. When the hold changed since the listing the row stays this pass, and
// the next pass, listing the new hold, removes it.
func TestDeleteIfHoldRefusalLeavesTheRowForTheNextPass(t *testing.T) {
	x := newLifeScene(t)
	x.putRecord(t, x.record("shop", 0))
	x.minted(t, "shop")
	if ok, err := x.reg.SetHoldIf(lifeHost, "moving", "mv_1", ""); err != nil || !ok {
		t.Fatalf("hold = %v, %v", ok, err)
	}
	x.putSlot(t, "shop", 1, SlotRetired)
	var calls []string
	first := true
	x.cfg.DeleteIfHold = func(host, op string) (bool, error) {
		calls = append(calls, op)
		if first {
			// Another op takes the row between the listing and the delete.
			first = false
			if err := x.reg.SetHold(host, "moving", "mv_2"); err != nil {
				t.Fatal(err)
			}
		}
		return x.reg.DeleteIfHoldWithTimers(host, op)
	}
	x.pass(t)
	if rt := x.row(t); rt == nil || rt.HoldOp != "mv_2" {
		t.Fatalf("after the refused delete: %+v, want the row held by mv_2", rt)
	}
	x.pass(t)
	if rt := x.row(t); rt != nil {
		t.Fatalf("the next pass left %+v", rt)
	}
	if len(calls) != 2 || calls[0] != "mv_1" || calls[1] != "mv_2" {
		t.Fatalf("DeleteIfHold calls %q, want mv_1 then mv_2", calls)
	}
}

// --- the lifetime pair on rows (self-serve moves plan 1 Task 7) -------------

const (
	pairMove  = "mv_abcdefghijklmnopqrstuvwxyz" // X: the predecessor's move
	pairMove2 = "mv_zyxwvutsrqponmlkjihgfedcba" // Y: the successor's own move
)

// offlineHoldAt is the offline hold as a box in region here asks it
// (internal/host's offlineHold, over plain region codes): the source holds
// moving from stopping through sealed, the target holds landing once the
// record names it.
func offlineHoldAt(here string) func(Record) (string, string, bool) {
	return func(r Record) (string, string, bool) {
		m := r.Move
		if !m.Offline() {
			return "", "", false
		}
		switch m.State {
		case OfflineStopping, OfflineSealing, OfflineSealed:
			if m.From == here {
				return "moving", m.ID, true
			}
		case OfflineLanding, OfflineLanded:
			if r.Region == m.To && m.To == here {
				return "landing", m.ID, true
			}
		}
		return "", "", false
	}
}

// movePair is the pair a hold or a release names: the record's lifetime and
// the move's sequence (internal/host's PairOf).
func movePair(r Record) registry.Pair {
	p := registry.Pair{Incarnation: r.Incarnation}
	if r.Move != nil {
		p.ServingSeq = r.Move.Seq
	}
	return p
}

// offline arms the scene's pass with the offline hold and the pair, as a
// claims-off box's reconcileSerializedWith does.
func (x *lifeScene) offline() {
	x.cfg.Hold, x.cfg.PairOf = offlineHoldAt(x.cfg.Region), movePair
	x.cfg.DeleteIfHold = x.reg.DeleteIfHoldWithTimers
}

// lifetime writes host's slot at inc, live, and the shop record at inc with
// move_seq seq (inc 0: a fieldless record and no slot).
func (x *lifeScene) lifetime(t *testing.T, inc, seq uint64) {
	t.Helper()
	rec := x.record("shop", inc)
	rec.MoveSeq = seq
	if inc > 0 {
		x.putSlot(t, "shop", inc, SlotLive)
	}
	x.putRecord(t, rec)
}

// migrate is the lazy migration's end state for the record as it stands,
// its move included: the slot at 1, live, and the record at incarnation 1.
func (x *lifeScene) migrate(t *testing.T) {
	t.Helper()
	rec := x.current(t)
	rec.Incarnation = 1
	x.putSlot(t, "shop", 1, SlotLive)
	x.putRecord(t, rec)
}

func (x *lifeScene) current(t *testing.T) Record {
	t.Helper()
	rec, err := GetRecord(ctx, x.s, x.sqid, "shop", lifeHost)
	if err != nil {
		t.Fatal(err)
	}
	return *rec
}

// move applies offline transitions to the shop record through the writer.
func (x *lifeScene) move(t *testing.T, muts ...func(*Record) error) Record {
	t.Helper()
	var rec *Record
	for _, mut := range muts {
		var err error
		if rec, err = SetRecordMove(ctx, x.s, x.sqid, "shop", lifeHost, mut); err != nil {
			t.Fatal(err)
		}
	}
	return *rec
}

// The move's steps from rest, for a host in ie moving to uk.
var pairNow = time.Date(2026, 10, 21, 9, 0, 0, 0, time.UTC)

func startAs(id string) func(*Record) error {
	return OfflineStart(id, "ie", "uk", "ops@example.com", pairNow)
}
func throughLanded(id string) []func(*Record) error {
	return []func(*Record) error{OfflineSeal(id, "box-a", []string{"box-a"}),
		OfflineSealedBy(id, "box-a", MoveSource{Release: "v1"}), OfflineFlip(id), OfflineLandedBy(id, "uk")}
}

func (x *lifeScene) pairIs(t *testing.T, want registry.Pair, status, op string) {
	t.Helper()
	rt := x.row(t)
	if rt == nil {
		t.Fatalf("no row, want %s %q at %+v", status, op, want)
	}
	if got := (registry.Pair{Incarnation: rt.Incarnation, ServingSeq: rt.ServingSeq}); got != want || rt.Status != status || rt.HoldOp != op {
		t.Fatalf("row %s %q at %+v, want %s %q at %+v", rt.Status, rt.HoldOp, got, status, op, want)
	}
}

// rowWrite is one insert or update of the host's row, as a trigger on the
// registry's own table saw it.
type rowWrite struct {
	Status, Op string
	Pair       registry.Pair
}

// writes arms a hook after every registry write of a routes row (a trigger
// in the registry's file) and returns the reader of the writes since the
// last read.
func (x *lifeScene) writes(t *testing.T) func() []rowWrite {
	t.Helper()
	db, err := sql.Open("sqlite", x.path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, stmt := range []string{
		`CREATE TABLE IF NOT EXISTS t7_writes (n INTEGER PRIMARY KEY AUTOINCREMENT, host TEXT, status TEXT, hold_op TEXT, incarnation INTEGER, serving_seq INTEGER)`,
		`CREATE TRIGGER IF NOT EXISTS t7_u AFTER UPDATE ON routes BEGIN INSERT INTO t7_writes (host, status, hold_op, incarnation, serving_seq) VALUES (new.host, new.status, new.hold_op, new.incarnation, new.serving_seq); END`,
		`CREATE TRIGGER IF NOT EXISTS t7_i AFTER INSERT ON routes BEGIN INSERT INTO t7_writes (host, status, hold_op, incarnation, serving_seq) VALUES (new.host, new.status, new.hold_op, new.incarnation, new.serving_seq); END`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	return func() []rowWrite {
		t.Helper()
		rows, err := db.Query(`SELECT status, hold_op, incarnation, serving_seq FROM t7_writes WHERE host = ? ORDER BY n`, lifeHost)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []rowWrite
		for rows.Next() {
			var w rowWrite
			if err := rows.Scan(&w.Status, &w.Op, &w.Pair.Incarnation, &w.Pair.ServingSeq); err != nil {
				t.Fatal(err)
			}
			out = append(out, w)
		}
		if _, err := db.Exec(`DELETE FROM t7_writes`); err != nil {
			t.Fatal(err)
		}
		return out
	}
}

// pairChanges is the writes that moved the row's pair, from before.
func pairChanges(before registry.Pair, ws []rowWrite) []rowWrite {
	var out []rowWrite
	for _, w := range ws {
		if w.Pair != before {
			out = append(out, w)
			before = w.Pair
		}
	}
	return out
}

func TestRouteForCopiesThePair(t *testing.T) {
	rec := shopRecord("bab")
	if rt := RouteFor(rec, "/data", "", false, nil); rt.Incarnation != 0 || rt.ServingSeq != 0 {
		t.Fatalf("a fieldless record minted (%d, %d)", rt.Incarnation, rt.ServingSeq)
	}
	rec.Incarnation, rec.MoveSeq = 2, 3
	rec.Move = &MoveState{Kind: MoveKindOffline, ID: pairMove, To: "uk", State: OfflineOpen, Seq: 7}
	if rt := RouteFor(rec, "/data", "", true, nil); rt.Incarnation != 2 || rt.ServingSeq != 3 {
		t.Fatalf("RouteFor minted (%d, %d), want the record's (2, 3)", rt.Incarnation, rt.ServingSeq)
	}
}

// A row minted outside a move (a rebuilt registry) takes the record's pair:
// the lifetime and the last finished or aborted move's move_seq.
func TestReconcileInstallsTheRecordsPairOnAMintedRow(t *testing.T) {
	for _, c := range []struct {
		name, region string
		muts         []func(*Record) error
	}{
		{"after finish", "uk", append(append([]func(*Record) error{startAs(pairMove)}, throughLanded(pairMove)...),
			OfflineOpenTransition(pairMove, pairNow.Add(time.Hour)), OfflineFinishingTransition(pairMove, nil), OfflineFinish(pairMove, pairNow.Add(2*time.Hour)))},
		{"after abort then finish", "ie", []func(*Record) error{startAs(pairMove), OfflineAbort(pairMove), OfflineFinish(pairMove, pairNow.Add(time.Hour))}},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := newLifeScene(t)
			x.cfg.Region = c.region
			x.offline()
			x.lifetime(t, 1, 0)
			if rec := x.move(t, c.muts...); rec.Move != nil || rec.MoveSeq != 3 || rec.Region != c.region {
				t.Fatalf("fixture: record %+v move_seq %d region %q", rec.Move, rec.MoveSeq, rec.Region)
			}
			x.pass(t)
			x.pairIs(t, registry.Pair{Incarnation: 1, ServingSeq: 3}, "ready", "")
		})
	}
}

// The target's row is held at the hold's pair, opened at open's, and keeps
// open's through finishing and finish: observing a newer record does not move
// a row's sequence.
func TestAnExistingRowKeepsOpenSequenceThroughFinish(t *testing.T) {
	x := newLifeScene(t)
	x.cfg.Region = "uk"
	x.offline()
	x.lifetime(t, 1, 0)
	x.move(t, startAs(pairMove))
	x.move(t, throughLanded(pairMove)[:3]...) // landing: the target holds
	x.pass(t)
	x.pairIs(t, registry.Pair{Incarnation: 1, ServingSeq: 1}, "landing", pairMove)
	x.move(t, OfflineLandedBy(pairMove, "uk"))
	rec := x.move(t, OfflineOpenTransition(pairMove, pairNow.Add(time.Hour)))
	// The target's open releases with the pair of the record it observed.
	if ok, err := x.reg.ReleaseHoldSeq(lifeHost, pairMove, movePair(rec)); err != nil || !ok {
		t.Fatalf("open's release: %v %v", ok, err)
	}
	x.pairIs(t, registry.Pair{Incarnation: 1, ServingSeq: 2}, "ready", "")
	for _, mut := range []func(*Record) error{OfflineFinishingTransition(pairMove, nil), OfflineFinish(pairMove, pairNow.Add(2*time.Hour))} {
		x.pass(t)
		x.move(t, mut)
		x.pass(t)
		x.pairIs(t, registry.Pair{Incarnation: 1, ServingSeq: 2}, "ready", "")
	}
	if rec := x.current(t); rec.MoveSeq != 3 {
		t.Fatalf("fixture: move_seq %d after finish", rec.MoveSeq)
	}
}

// A row missing at open is minted held at open's pair, in the insert itself:
// it is never ready, not even between two statements. A missing row HoldByRow
// does not answer for is minted ready.
func TestReconcileHoldByRowHoldsOnlyAMint(t *testing.T) {
	x := newLifeScene(t)
	x.cfg.Region = "uk"
	x.offline()
	x.cfg.HoldByRow = func(_ context.Context, r Record, row *registry.Route) (string, string, bool, error) {
		if row == nil && r.Move != nil && r.Move.State == OfflineOpen {
			return "landing", r.Move.ID, true, nil
		}
		return "", "", false, nil
	}
	x.lifetime(t, 1, 0)
	x.move(t, startAs(pairMove))
	x.move(t, throughLanded(pairMove)...)
	rec := x.move(t, OfflineOpenTransition(pairMove, pairNow.Add(time.Hour)))
	written := x.writes(t)
	for range 2 {
		x.pass(t)
		x.pairIs(t, registry.Pair{Incarnation: 1, ServingSeq: 2}, "landing", pairMove)
	}
	for i, w := range written() {
		if w.Status != "landing" || w.Op != pairMove || w.Pair != movePair(rec) {
			t.Fatalf("write %d of the row: %+v", i, w)
		}
	}
	if ok, err := x.reg.ReleaseHoldSeq(lifeHost, pairMove, movePair(rec)); err != nil || !ok {
		t.Fatalf("open's release: %v %v", ok, err)
	}
	x.pass(t)
	x.pairIs(t, registry.Pair{Incarnation: 1, ServingSeq: 2}, "ready", "")
	x.move(t, OfflineFinishingTransition(pairMove, nil))
	if err := x.reg.Delete(lifeHost); err != nil {
		t.Fatal(err)
	}
	x.pass(t)
	if rt := x.row(t); rt == nil || rt.Status != "ready" || rt.HoldOp != "" {
		t.Fatalf("a missing row HoldByRow does not answer for: %+v", rt)
	}
}

// A question HoldByRow cannot answer mints nothing, held or ready, and the
// app is not reported as applied. The next pass asks again.
func TestReconcileMintsNothingWhenHoldByRowCannotAnswer(t *testing.T) {
	x := newLifeScene(t)
	x.cfg.Region = "uk"
	x.offline()
	x.lifetime(t, 1, 0)
	x.move(t, startAs(pairMove))
	x.move(t, throughLanded(pairMove)...)
	x.move(t, OfflineOpenTransition(pairMove, pairNow.Add(time.Hour)))
	var unread error = errors.New("injected")
	x.cfg.HoldByRow = func(context.Context, Record, *registry.Route) (string, string, bool, error) {
		return "landing", pairMove, unread == nil, unread
	}
	var rep ReconcileReport
	x.cfg.Report = &rep
	x.pass(t)
	if rt := x.row(t); rt != nil {
		t.Fatalf("minted %+v", rt)
	}
	for app, done := range rep.Complete {
		if done {
			t.Errorf("%v is reported as applied", app)
		}
	}
	unread = nil
	x.pass(t)
	if rt := x.row(t); rt == nil || rt.Status != "landing" || rt.HoldOp != pairMove {
		t.Fatalf("the next pass minted %+v", rt)
	}
}

// HoldByRow is asked about a row that is there too, with that row, and again
// of the record read just before the write. Its hold lands on the row in
// place with the hold's pair, and an answer it cannot give changes nothing.
func TestReconcileHoldByRowHoldsARowThatIsThere(t *testing.T) {
	x := newLifeScene(t)
	x.cfg.Region = "uk"
	x.offline()
	x.lifetime(t, 1, 0)
	x.move(t, startAs(pairMove))
	x.move(t, throughLanded(pairMove)...)
	rec := x.move(t, OfflineOpenTransition(pairMove, pairNow.Add(time.Hour)))
	x.pass(t)
	before := x.row(t)
	if before == nil || before.Status != "ready" {
		t.Fatalf("fixture: %+v", before)
	}

	var rows []registry.Route
	answer := func(int) (string, string, bool, error) { return "", "", false, errors.New("injected") }
	x.cfg.HoldByRow = func(_ context.Context, _ Record, row *registry.Route) (string, string, bool, error) {
		if row == nil {
			t.Fatal("asked about a missing row")
		}
		rows = append(rows, *row)
		return answer(len(rows))
	}
	var rep ReconcileReport
	x.cfg.Report = &rep
	same := func(when string, asked int) {
		t.Helper()
		rows = nil
		x.pass(t)
		if got := x.row(t); got == nil || !reflect.DeepEqual(*got, *before) || len(rows) != asked {
			t.Fatalf("%s: %+v, was %+v, asked %d times", when, got, before, len(rows))
		}
	}
	same("no answer", 1)
	for app, done := range rep.Complete {
		if done {
			t.Errorf("%v is reported as applied", app)
		}
	}
	answer = func(n int) (string, string, bool, error) { return "landing", pairMove, n == 1, nil }
	same("no longer asked for by the time of the write", 2)
	answer = func(n int) (string, string, bool, error) {
		if n == 1 {
			return "landing", pairMove, true, nil
		}
		return "", "", false, errors.New("injected")
	}
	same("no answer by the time of the write", 2)

	answer = func(int) (string, string, bool, error) { return "landing", pairMove, true, nil }
	x.pass(t)
	x.pairIs(t, movePair(rec), "landing", pairMove)
	if got := x.row(t); got.DBPath != before.DBPath || got.Host != before.Host {
		t.Fatalf("held as %+v, was %+v", got, before)
	}
}

func TestExistingRowsAcrossLifetimes(t *testing.T) {
	t.Run("ready legacy row, migrated record", func(t *testing.T) {
		x := newLifeScene(t)
		x.lifetime(t, 0, 0)
		x.minted(t, "shop")
		x.pairIs(t, registry.Pair{}, "ready", "")
		log := x.writes(t)
		x.lifetime(t, 1, 0)
		x.pass(t)
		x.pairIs(t, registry.Pair{Incarnation: 1, ServingSeq: 0}, "ready", "")
		if ch := pairChanges(registry.Pair{}, log()); len(ch) != 1 {
			t.Fatalf("pair writes %+v, want one install", ch)
		}
		// Same lifetime: a later move_seq does not move the row.
		x.lifetime(t, 1, 5)
		x.pass(t)
		x.pairIs(t, registry.Pair{Incarnation: 1, ServingSeq: 0}, "ready", "")
		if ch := pairChanges(registry.Pair{Incarnation: 1}, log()); len(ch) != 0 {
			t.Fatalf("same lifetime wrote %+v", ch)
		}
	})

	t.Run("ready legacy row keeps its own sequence through the migration", func(t *testing.T) {
		x := newLifeScene(t)
		x.lifetime(t, 0, 4)
		x.minted(t, "shop")
		x.pairIs(t, registry.Pair{Incarnation: 0, ServingSeq: 4}, "ready", "")
		x.lifetime(t, 1, 6)
		x.pass(t)
		x.pairIs(t, registry.Pair{Incarnation: 1, ServingSeq: 4}, "ready", "")
	})

	t.Run("ready row, recreation, no move", func(t *testing.T) {
		x := newLifeScene(t)
		x.lifetime(t, 1, 9)
		x.minted(t, "shop")
		x.pairIs(t, registry.Pair{Incarnation: 1, ServingSeq: 9}, "ready", "")
		x.lifetime(t, 2, 0)
		x.pass(t)
		x.pairIs(t, registry.Pair{Incarnation: 2, ServingSeq: 0}, "ready", "")
	})

	t.Run("ready predecessor row, recreation with a started move", func(t *testing.T) {
		x := newLifeScene(t)
		x.offline()
		x.lifetime(t, 1, 9)
		x.minted(t, "shop")
		log := x.writes(t)
		x.lifetime(t, 2, 0)
		if rec := x.move(t, startAs(pairMove2)); movePair(rec) != (registry.Pair{Incarnation: 2, ServingSeq: 1}) {
			t.Fatalf("fixture: the successor's hold names %+v", movePair(rec))
		}
		x.pass(t)
		x.pairIs(t, registry.Pair{Incarnation: 2, ServingSeq: 1}, "moving", pairMove2)
		ws := log()
		ch := pairChanges(registry.Pair{Incarnation: 1, ServingSeq: 9}, ws)
		if len(ch) != 1 || ch[0].Status != "moving" || ch[0].Op != pairMove2 {
			t.Fatalf("pair writes %+v, want one held write", ch)
		}
		for _, w := range ws {
			if w.Op == "" && w.Pair.Incarnation == 2 {
				t.Fatalf("a ready row carried the successor's pair: %+v (writes %+v)", w, ws)
			}
		}
	})

	t.Run("held legacy row, migration during a move", func(t *testing.T) {
		for _, end := range []string{"open", "abort"} {
			t.Run(end, func(t *testing.T) {
				x := newLifeScene(t)
				x.offline()
				x.lifetime(t, 0, 0)
				x.minted(t, "shop")
				x.move(t, startAs(pairMove))
				x.pass(t)
				x.pairIs(t, registry.Pair{Incarnation: 0, ServingSeq: 1}, "moving", pairMove)
				log := x.writes(t)
				x.migrate(t)
				x.pass(t)
				x.pairIs(t, registry.Pair{Incarnation: 0, ServingSeq: 1}, "moving", pairMove)
				if ws := log(); len(ws) != 0 {
					t.Fatalf("the installer wrote a row held by the record's own move: %+v", ws)
				}
				var rec Record
				if end == "open" {
					x.move(t, throughLanded(pairMove)...)
					rec = x.move(t, OfflineOpenTransition(pairMove, pairNow.Add(time.Hour)))
				} else {
					rec = x.move(t, OfflineAbort(pairMove))
				}
				if ok, err := x.reg.ReleaseHoldSeq(lifeHost, pairMove, movePair(rec)); err != nil || !ok {
					t.Fatalf("%s's release: %v %v", end, ok, err)
				}
				x.pairIs(t, registry.Pair{Incarnation: 1, ServingSeq: 2}, "ready", "")
			})
		}
	})

	t.Run("hold across migration", func(t *testing.T) {
		x := newLifeScene(t)
		x.offline()
		x.lifetime(t, 0, 0)
		x.minted(t, "shop")
		log := x.writes(t)
		x.lifetime(t, 1, 0)
		x.move(t, startAs(pairMove))
		x.pass(t)
		x.pairIs(t, registry.Pair{Incarnation: 1, ServingSeq: 1}, "moving", pairMove)
		if ch := pairChanges(registry.Pair{}, log()); len(ch) != 1 || ch[0].Op != pairMove {
			t.Fatalf("pair writes %+v, want one held write", ch)
		}
	})

	// The predecessor's row held by a move its record no longer carries.
	held := func(t *testing.T) *lifeScene {
		x := newLifeScene(t)
		x.offline()
		x.lifetime(t, 1, 0)
		x.minted(t, "shop")
		x.move(t, startAs(pairMove))
		x.pass(t)
		x.pairIs(t, registry.Pair{Incarnation: 1, ServingSeq: 1}, "moving", pairMove)
		return x
	}

	t.Run("held predecessor by a vanished op", func(t *testing.T) {
		x := held(t)
		var calls []string
		x.cfg.DeleteIfHold = func(host, op string) (bool, error) {
			calls = append(calls, op)
			return x.reg.DeleteIfHoldWithTimers(host, op)
		}
		x.lifetime(t, 2, 0)
		x.pass(t)
		x.pairIs(t, registry.Pair{Incarnation: 2, ServingSeq: 0}, "ready", "")
		if len(calls) != 1 || calls[0] != pairMove {
			t.Fatalf("DeleteIfHold calls %q, want the vanished op's", calls)
		}
	})

	for _, c := range []struct {
		name   string
		delete func(x *lifeScene) func(string, string) (bool, error)
		dry    bool
	}{
		{"held predecessor by a vanished op, no callback", func(*lifeScene) func(string, string) (bool, error) { return nil }, false},
		{"held predecessor by a vanished op, refused", func(*lifeScene) func(string, string) (bool, error) {
			return func(string, string) (bool, error) { return false, nil }
		}, false},
		{"held predecessor by a vanished op, failed", func(*lifeScene) func(string, string) (bool, error) {
			return func(string, string) (bool, error) { return false, errors.New("registry busy") }
		}, false},
		{"held predecessor by a vanished op, dry run", func(x *lifeScene) func(string, string) (bool, error) {
			return func(host, op string) (bool, error) {
				x.dryDeleted = true
				return x.reg.DeleteIfHoldWithTimers(host, op)
			}
		}, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			x := held(t)
			x.cfg.DeleteIfHold, x.cfg.DryRun = c.delete(x), c.dry
			x.lifetime(t, 2, 0)
			x.pass(t)
			x.pairIs(t, registry.Pair{Incarnation: 1, ServingSeq: 1}, "moving", pairMove)
			if x.dryDeleted {
				t.Fatal("a dry run called DeleteIfHold")
			}
		})
	}

	t.Run("held predecessor, successor with its own move", func(t *testing.T) {
		x := held(t)
		var calls []string
		x.cfg.DeleteIfHold = func(host, op string) (bool, error) {
			calls = append(calls, op)
			return x.reg.DeleteIfHoldWithTimers(host, op)
		}
		log := x.writes(t)
		x.lifetime(t, 2, 0)
		x.move(t, startAs(pairMove2))
		x.pass(t)
		x.pairIs(t, registry.Pair{Incarnation: 2, ServingSeq: 1}, "moving", pairMove2)
		if len(calls) != 1 || calls[0] != pairMove {
			t.Fatalf("DeleteIfHold calls %q, want the vanished op's", calls)
		}
		ws := log()
		if len(ws) == 0 || ws[0] != (rowWrite{"moving", pairMove2, registry.Pair{Incarnation: 2, ServingSeq: 1}}) {
			t.Fatalf("writes %+v, want the held mint first", ws)
		}
		for _, w := range ws {
			if w.Op == "" {
				t.Fatalf("a ready row was written: %+v", ws)
			}
		}

		// A stale setter: the predecessor's release, or a release naming
		// lifetime 1 by the successor's own op, moves nothing.
		for _, op := range []string{pairMove, pairMove2} {
			if ok, err := x.reg.ReleaseHoldSeq(lifeHost, op, registry.Pair{Incarnation: 1, ServingSeq: 2}); err != nil || ok {
				t.Fatalf("a release for lifetime 1 by %s: %v %v", op, ok, err)
			}
		}
		x.pairIs(t, registry.Pair{Incarnation: 2, ServingSeq: 1}, "moving", pairMove2)
	})

	t.Run("a stale setter", func(t *testing.T) {
		x := newLifeScene(t)
		x.offline()
		x.lifetime(t, 2, 0)
		x.minted(t, "shop")
		x.pairIs(t, registry.Pair{Incarnation: 2, ServingSeq: 0}, "ready", "")
		if ok, err := x.reg.ReleaseHoldSeq(lifeHost, pairMove, registry.Pair{Incarnation: 1, ServingSeq: 2}); err != nil || ok {
			t.Fatalf("a release for lifetime 1: %v %v", ok, err)
		}
		if ok, err := x.reg.SetHoldIfSeq(lifeHost, "moving", pairMove, "", registry.Pair{Incarnation: 1, ServingSeq: 1}); err != nil || ok {
			t.Fatalf("a hold for lifetime 1: %v %v", ok, err)
		}
		x.pairIs(t, registry.Pair{Incarnation: 2, ServingSeq: 0}, "ready", "")
	})

	t.Run("Phase 1 unchanged", func(t *testing.T) {
		x := newLifeScene(t)
		x.offline()
		x.cfg.PairOf = nil
		x.lifetime(t, 1, 3)
		x.minted(t, "shop")
		x.pairIs(t, registry.Pair{Incarnation: 1, ServingSeq: 3}, "ready", "")
		x.move(t, startAs(pairMove))
		x.pass(t)
		x.pairIs(t, registry.Pair{Incarnation: 1, ServingSeq: 3}, "moving", pairMove)
		if ok, err := x.reg.ReleaseHold(lifeHost, pairMove); err != nil || !ok {
			t.Fatalf("release: %v %v", ok, err)
		}
		x.pairIs(t, registry.Pair{Incarnation: 1, ServingSeq: 3}, "ready", "")
	})
}
