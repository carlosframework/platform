package console

import (
	"bytes"
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

// Creates of an app with a process size (#1743, plan 2026-12-07 Task 14;
// spec §6.1): every process-capable record of a sized app is labelled or
// assigned from the moment it is written. The check runs inside the locked
// record writers, under the app lock (pre-flight ruling C14).

func pzC41(app string) string {
	return app + " has a process size, so its instances cannot be created from a seed or an import, which leave them on no box. create the instance without one, or clear the process size first"
}

// pzNewRecord is an unlabelled rootfs record of shop at host on fleet pi,
// not stored.
func pzNewRecord(fx *consoleFixture, host string) provision.Record {
	return provision.Record{Schema: 1, Host: host, Slug: host[:len(host)-len(".example.com")], App: "shop", Account: fx.sqid,
		Region: "fleet/pi", Channel: "edge", Runtime: provision.RuntimeRootfsV1, CreatedAt: time.Now().UTC().Truncate(time.Second)}
}

// pzCreateRefusal is err as a create door answers it.
func pzCreateRefusal(t *testing.T, host string, err error) *doorRefusal {
	t.Helper()
	if err == nil {
		return nil
	}
	ref, ok := lifetimeCreateRefusal(host, err, msgLifetimeCreatePending)
	if !ok {
		t.Fatalf("create of %s = %v; not a refusal a create door answers", host, err)
	}
	return ref
}

func pzBox(t *testing.T, reg *registry.Registry, label string) registry.FleetBox {
	t.Helper()
	boxes, err := reg.ListFleetBoxes("pi")
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range boxes {
		if b.Label == label {
			return b
		}
	}
	t.Fatalf("no box %s on pi", label)
	return registry.FleetBox{}
}

// pzAppLockWanted is closed when a request next waits for shop's app lock.
func pzAppLockWanted(t *testing.T, fx *consoleFixture) chan struct{} {
	t.Helper()
	wanted := make(chan struct{})
	var once sync.Once
	hook := func(kind, key, event string) {
		if kind == "app" && key == fx.sqid+"/shop" && event == lockWaiting {
			once.Do(func() { close(wanted) })
		}
	}
	lifetimeLockHook.Store(&hook)
	t.Cleanup(func() { lifetimeLockHook.Store(nil) })
	return wanted
}

// pzCreateWorld is a fleet pi of boxes at the process sizes floor with
// rootfs release r1 on edge, shop-a labelled to pi-1, and sidekiq=12g when
// sized.
func pzCreateWorld(t *testing.T, code string, sized bool, boxes ...string) (*consoleFixture, string, *registry.Registry) {
	t.Helper()
	fx, token, reg := fleetBoxWorld(t, code, boxes...)
	pzConsole(fx)
	for _, b := range boxes {
		pzBeat(t, fx, "pi", b, 32768, nil)
	}
	pzShip(t, fx, "edge", "r1", "sidekiq", "mail-jobs")
	pzRecord(t, fx, pzHost, "pi-1", nil)
	if sized {
		pzSet(t, fx, "sidekiq", "12g")
	}
	return fx, token, reg
}

// TestSizedCreateOnASingleBoxFleet: on a fleet with one active box, where
// an ordinary create is left unlabelled, a sized app's new record carries
// the box's label: through the instance create with lifetimes off
// (createRecordMarked) and on (lifetimes_create.go).
func TestSizedCreateOnASingleBoxFleet(t *testing.T) {
	check := func(t *testing.T, fx *consoleFixture, token string) {
		t.Helper()
		rec := createShopAt(t, fx, token, "shop-c.example.com")
		if rec.FleetBox != "pi-1" || rec.FleetBoxAt == "" || rec.Runtime != provision.RuntimeRootfsV1 {
			t.Fatalf("the sized create stored %+v; want a rootfs record labelled to pi-1", rec)
		}
	}
	t.Run("lifetimes off", func(t *testing.T) {
		fx, token, _ := pzCreateWorld(t, "code-pz-new-off", true, "pi-1")
		check(t, fx, token)
	})
	t.Run("lifetimes on", func(t *testing.T) {
		clock := useLifetimesClock(t)
		fx, token, _ := pzCreateWorld(t, "code-pz-new-on", true, "pi-1")
		turnLifetimesOn(t, fx.srv, clock)
		check(t, fx, token)
	})
}

// TestSizedCreateMarksTheBox: the one-box label is the ordinary create
// labeller's: the box is marked labelled in the registry and the record's
// label time is stamped; a box that fails the destination gate refuses the
// create with PZ-19; and sidecars on the fleet, or a deployment below the
// label floor, refuse it as fleetCreateLabel does.
func TestSizedCreateMarksTheBox(t *testing.T) {
	t.Run("marked", func(t *testing.T) {
		fx, token, reg := pzCreateWorld(t, "code-pz-mark", true, "pi-1")
		if at := pzBox(t, reg, "pi-1").LabelledAt; at != 0 {
			t.Fatalf("pi-1 is marked labelled before any create: %d", at)
		}
		rec := createShopAt(t, fx, token, "shop-c.example.com")
		at, err := time.Parse(time.RFC3339Nano, rec.FleetBoxAt)
		if err != nil || rec.FleetBox != "pi-1" {
			t.Fatalf("record label %q at %q: %v", rec.FleetBox, rec.FleetBoxAt, err)
		}
		if marked := pzBox(t, reg, "pi-1").LabelledAt; marked != at.UnixNano() {
			t.Fatalf("pi-1 marked labelled at %d; the record says %d", marked, at.UnixNano())
		}
	})
	t.Run("the destination gate", func(t *testing.T) {
		fx, token, reg := pzCreateWorld(t, "code-pz-mark-gate", true, "pi-1")
		pzBeat(t, fx, "pi", "pi-1", 8192, nil)
		code, out := createShop(t, fx, token, `{"host":"shop-c.example.com"}`)
		fsWant(t, "a sized create on an 8 GiB box", code, out, http.StatusConflict, pzC19("sidekiq", "12g"))
		noShopRecord(t, fx, "shop-c.example.com")
		// The writer's own check, with no handler in front of it.
		_, err := fx.srv.createRecordMarked(context.Background(), pzNewRecord(fx, "shop-d.example.com"))
		wantFleetRefusal(t, "the writer on an 8 GiB box", pzCreateRefusal(t, "shop-d.example.com", err), http.StatusConflict, pzC19("sidekiq", "12g"))
		noShopRecord(t, fx, "shop-d.example.com")
		if at := pzBox(t, reg, "pi-1").LabelledAt; at != 0 {
			t.Fatalf("a refused create marked pi-1 labelled: %d", at)
		}
	})
	t.Run("sidecars", func(t *testing.T) {
		fx, _, _ := pzCreateWorld(t, "code-pz-mark-sidecar", true, "pi-1")
		if err := provision.CreateSidecarRecord(context.Background(), fx.rel, provision.SidecarRecord{Schema: 1, Name: "bot",
			Host: provision.SidecarHost("bot", "shop", fx.sqid), App: "shop", Account: fx.sqid, Region: "fleet/pi", Channel: "edge", CreatedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
		_, err := fx.srv.createRecordMarked(context.Background(), pzNewRecord(fx, "shop-c.example.com"))
		wantFleetRefusal(t, "a sized create on a fleet with sidecars", pzCreateRefusal(t, "shop-c.example.com", err),
			http.StatusServiceUnavailable, msgFleetCreateUnavailable("pi"))
		noShopRecord(t, fx, "shop-c.example.com")
	})
	t.Run("below the label floor", func(t *testing.T) {
		fx, _, _ := pzCreateWorld(t, "code-pz-mark-floor", true, "pi-1")
		// A platform box below the record label floor: the deployment is
		// not current, so nothing is labelled.
		writeFleetBoxOn(t, fx, "", "old-1", "ie", true, time.Now(), "v0.20.0")
		_, err := fx.srv.createRecordMarked(context.Background(), pzNewRecord(fx, "shop-c.example.com"))
		wantFleetRefusal(t, "a sized create below the label floor", pzCreateRefusal(t, "shop-c.example.com", err),
			http.StatusServiceUnavailable, msgFleetCreateUnavailable("pi"))
		noShopRecord(t, fx, "shop-c.example.com")
	})
}

// pzSeedRecord is rec as a seed door of kind hands it to its writer.
func pzSeedRecord(rec provision.Record, kind string) provision.Record {
	rec.Seed = &provision.SeedSource{ID: "seed-1", Kind: kind, State: seeds.StateReserving, By: "paul@keymail.dev", At: time.Now().UTC().Truncate(time.Second)}
	return rec
}

// TestSizedSeedAndImportRefused: the seed doors' record write answers PZ-41
// for a sized app, on one box and on several, and writes nothing; for an
// unsized app it writes the record it always did. (The rootfs create door
// refuses a seeded create earlier, with RFS-4-C09; this is the check that
// binds, under the app lock.)
func TestSizedSeedAndImportRefused(t *testing.T) {
	for name, boxes := range map[string][]string{"one box": {"pi-1"}, "two boxes": {"pi-1", "pi-2"}} {
		t.Run(name, func(t *testing.T) {
			fx, _, _ := pzCreateWorld(t, "code-pz-seed-"+boxes[len(boxes)-1], true, boxes...)
			acct := pzAccount(t, fx)
			for i, kind := range []string{seeds.KindReplica, seeds.KindImport, seeds.KindFile} {
				host := []string{"shop-r", "shop-i", "shop-f"}[i] + ".example.com"
				rec := pzSeedRecord(pzNewRecord(fx, host), kind)
				err := fx.srv.createSeedRecord(context.Background(), testSigninHold(fx.srv), seedCreate{acct: acct, app: "shop", rec: rec}, rec)
				wantFleetRefusal(t, "a "+kind+" seed of a sized app", pzCreateRefusal(t, host, err), http.StatusConflict, pzC41("shop"))
				noShopRecord(t, fx, host)
			}
			// Unsized: as today.
			pzSet(t, fx, "sidekiq", "")
			rec := pzSeedRecord(pzNewRecord(fx, "shop-r.example.com"), seeds.KindReplica)
			if err := fx.srv.createSeedRecord(context.Background(), testSigninHold(fx.srv), seedCreate{acct: acct, app: "shop", rec: rec}, rec); err != nil {
				t.Fatalf("a seed of an unsized app: %v", err)
			}
			if got := shopRec(t, fx, "shop-r.example.com"); got.FleetBox != "" || got.Seed == nil {
				t.Fatalf("the unsized seed stored %+v; want it unlabelled, as today", got)
			}
		})
	}
}

// TestSizedCreateOnALargerFleet: on two or more boxes a sized app's create
// is labelled as every create there is, and a record that would persist
// unlabelled and unassigned is PZ-56: the instance does not exist yet, so
// the door's "label it first" (PZ-32) is not its answer.
func TestSizedCreateOnALargerFleet(t *testing.T) {
	fx, token, _ := pzCreateWorld(t, "code-pz-new-two", true, "pi-1", "pi-2")
	rec := createShopAt(t, fx, token, "shop-c.example.com")
	if rec.FleetBox == "" || rec.FleetBoxAt == "" {
		t.Fatalf("the create stored %+v; want it labelled (D1)", rec)
	}
	_, err := fx.srv.createRecordMarked(context.Background(), pzNewRecord(fx, "shop-d.example.com"))
	wantFleetRefusal(t, "an unlabelled record of a sized app", pzCreateRefusal(t, "shop-d.example.com", err), http.StatusConflict, pzC56("shop-d.example.com"))
	noShopRecord(t, fx, "shop-d.example.com")
	// Labelled, or assigned as copies, by its door: written as it stands.
	labelled := pzNewRecord(fx, "shop-e.example.com")
	labelled.FleetBox = "pi-2"
	if _, err := fx.srv.createRecordMarked(context.Background(), labelled); err != nil {
		t.Fatalf("a labelled record of a sized app: %v", err)
	}
	if got := shopRec(t, fx, "shop-e.example.com"); got.FleetBox != "pi-2" {
		t.Fatalf("the labelled record was stored on %q", got.FleetBox)
	}
}

// TestSizedCreateOwnLines (PZ-57, PZ-58): a sized create's own refusals.
// A fleet with no active box is PZ-57; a record the platform cannot place
// on the one box is PZ-58 with C46's reason, not C42's "more than one
// box", which is wrong on a one-box fleet. Neither writes a record.
func TestSizedCreateOwnLines(t *testing.T) {
	t.Run("no active box", func(t *testing.T) {
		fx, _, _ := pzCreateWorld(t, "code-pz-own-nobox", true)
		_, err := fx.srv.createRecordMarked(context.Background(), pzNewRecord(fx, "shop-c.example.com"))
		wantFleetRefusal(t, "a sized create on a fleet with no box", pzCreateRefusal(t, "shop-c.example.com", err),
			http.StatusConflict, pzC57("shop-c.example.com"))
		noShopRecord(t, fx, "shop-c.example.com")
	})
	t.Run("unplaceable", func(t *testing.T) {
		fx, _, _ := pzCreateWorld(t, "code-pz-own-unit", true, "pi-1")
		rec := pzNewRecord(fx, "shop-c.example.com")
		rec.Unit = "shop-c.service"
		_, err := fx.srv.createRecordMarked(context.Background(), rec)
		wantFleetRefusal(t, "a sized create of a system unit", pzCreateRefusal(t, "shop-c.example.com", err),
			http.StatusConflict, pzC58("shop-c.example.com", unmovableReasonText["unit"]))
		noShopRecord(t, fx, "shop-c.example.com")
	})
}

// TestStaticCreateIsUnaffected: a static record has no process, is never
// labelled, and a sized app creates one as any app does.
func TestStaticCreateIsUnaffected(t *testing.T) {
	for name, boxes := range map[string][]string{"one box": {"pi-1"}, "two boxes": {"pi-1", "pi-2"}} {
		t.Run(name, func(t *testing.T) {
			fx, _, reg := pzCreateWorld(t, "code-pz-static-"+boxes[len(boxes)-1], true, boxes...)
			rec := pzNewRecord(fx, "shop-s.example.com")
			rec.Kind, rec.Runtime = "static", ""
			if _, err := fx.srv.createRecordMarked(context.Background(), rec); err != nil {
				t.Fatalf("a static create of a sized app: %v", err)
			}
			if got := shopRec(t, fx, "shop-s.example.com"); got.FleetBox != "" || got.FleetBoxAt != "" {
				t.Fatalf("the static record was labelled: %+v", got)
			}
			if at := pzBox(t, reg, "pi-1").LabelledAt; at != 0 {
				t.Fatalf("a static create marked pi-1 labelled: %d", at)
			}
		})
	}
}

// TestUnsizedCreateIsByteIdentical: for an app with no process size every
// create door stores the record it stored before: the same bytes for the
// writers that add nothing of their own, an unlabelled record through the
// instance create on a one-box fleet, and nothing read beyond the table.
func TestUnsizedCreateIsByteIdentical(t *testing.T) {
	stored := func(t *testing.T, s release.Store, account, host string) []byte {
		t.Helper()
		raw, _, err := s.Get(context.Background(), provision.RecordKey(account, "shop", host))
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	// today is rec as provision.CreateRecord alone writes it.
	today := func(t *testing.T, rec provision.Record) []byte {
		t.Helper()
		dir := release.NewDirStore(t.TempDir())
		if err := provision.CreateRecord(context.Background(), dir, rec); err != nil {
			t.Fatal(err)
		}
		return stored(t, dir, rec.Account, rec.Host)
	}
	reads := func(fx *consoleFixture) *[]bool {
		var seen []bool
		fx.srv.processSizeHooks.createRead = func(_, _ string, sized bool) { seen = append(seen, sized) }
		return &seen
	}
	wantUnsizedRead := func(t *testing.T, seen *[]bool) {
		t.Helper()
		if len(*seen) != 1 || (*seen)[0] {
			t.Fatalf("the create read the table as %v; want one read, not sized", *seen)
		}
	}

	t.Run("the instance create", func(t *testing.T) {
		fx, token, reg := pzCreateWorld(t, "code-pz-plain-http", false, "pi-1")
		seen := reads(fx)
		rec := createShopAt(t, fx, token, "shop-c.example.com")
		if rec.FleetBox != "" || rec.FleetBoxAt != "" {
			t.Fatalf("an unsized create on one box was labelled: %+v", rec)
		}
		wantUnsizedRead(t, seen)
		if at := pzBox(t, reg, "pi-1").LabelledAt; at != 0 {
			t.Fatalf("an unsized create marked pi-1 labelled: %d", at)
		}
	})
	t.Run("the marked writer", func(t *testing.T) {
		fx, _, _ := pzCreateWorld(t, "code-pz-plain-marked", false, "pi-1")
		seen := reads(fx)
		rec := pzNewRecord(fx, "shop-c.example.com")
		if _, err := fx.srv.createRecordMarked(context.Background(), rec); err != nil {
			t.Fatal(err)
		}
		if got, want := stored(t, fx.rel, fx.sqid, rec.Host), today(t, rec); !bytes.Equal(got, want) {
			t.Fatalf("stored\n%s\nwant\n%s", got, want)
		}
		wantUnsizedRead(t, seen)
	})
	t.Run("the seed writer", func(t *testing.T) {
		fx, _, _ := pzCreateWorld(t, "code-pz-plain-seed", false, "pi-1")
		seen := reads(fx)
		rec := pzSeedRecord(pzNewRecord(fx, "shop-c.example.com"), seeds.KindImport)
		if err := fx.srv.createSeedRecord(context.Background(), testSigninHold(fx.srv), seedCreate{acct: pzAccount(t, fx), app: "shop", rec: rec}, rec); err != nil {
			t.Fatal(err)
		}
		if got, want := stored(t, fx.rel, fx.sqid, rec.Host), today(t, rec); !bytes.Equal(got, want) {
			t.Fatalf("stored\n%s\nwant\n%s", got, want)
		}
		wantUnsizedRead(t, seen)
	})
	t.Run("the lifetime writer", func(t *testing.T) {
		clock := useLifetimesClock(t)
		fx, _, _ := pzCreateWorld(t, "code-pz-plain-life", false, "pi-1")
		turnLifetimesOn(t, fx.srv, clock)
		seen := reads(fx)
		rec := pzNewRecord(fx, "shop-c.example.com")
		life := mustLife(t, fx.st, OpsAccountID, "shop").Lifetime
		out, err := fx.srv.createRecordWithLifetime(onCtx(t, fx.srv), testSigninHold(fx.srv), rec, life)
		if err != nil {
			t.Fatal(err)
		}
		// The lifetime create adds its own incarnation fields; the label is
		// what a process size could have changed.
		if out.FleetBox != "" || out.FleetBoxAt != "" || out.Host != rec.Host || out.Runtime != rec.Runtime {
			t.Fatalf("the lifetime create stored %+v", out)
		}
		wantUnsizedRead(t, seen)
	})
}

// TestCreateRacingTheDoor (Fable P2-2): a create and the door both hold
// the app lock for their decision, so neither decides on the other's old
// state.
func TestCreateRacingTheDoor(t *testing.T) {
	type result struct {
		code int
		out  string
	}
	// The create read "no size" and is parked under the app lock; the door
	// cannot pass lockApp; once the create has written its unlabelled
	// record, the door's records check sees it and answers PZ-32.
	t.Run("the create first", func(t *testing.T) {
		fx, token, _ := pzCreateWorld(t, "code-pz-race-create", false, "pi-1")
		s := fx.srv
		parked, resume := make(chan struct{}), make(chan struct{})
		s.processSizeHooks.createRead = func(_, _ string, sized bool) {
			if sized || !pzAppLockHeld(fx) {
				t.Errorf("the create read sized %v, app lock held %v", sized, pzAppLockHeld(fx))
			}
			close(parked)
			<-resume
		}
		created := make(chan result, 1)
		go func() {
			code, out := createShop(t, fx, token, `{"host":"shop-c.example.com"}`)
			created <- result{code, out}
		}()
		<-parked
		s.processSizeHooks.createRead = nil
		reached, locked := make(chan struct{}), make(chan struct{})
		s.processSizeHooks.doorBeforeLock = func(string, string) { close(reached) }
		s.processSizeHooks.doorAppLocked = func(string, string) { close(locked) }
		wanted := pzAppLockWanted(t, fx)
		doorDone := make(chan result, 1)
		go func() { code, out := pzDoor(t, fx, token, "sidekiq", "12g"); doorDone <- result{code, out} }()
		<-reached
		select {
		case <-locked:
			close(resume)
			t.Fatal("the door passed the app lock the create holds")
		case r := <-doorDone:
			close(resume)
			t.Fatalf("the door finished while the create held the app lock: %d %s", r.code, r.out)
		case <-wanted: // the door waits for the app lock the create holds
		}
		close(resume)
		if r := <-created; r.code != http.StatusCreated {
			t.Fatalf("the create = %d %s", r.code, r.out)
		}
		r := <-doorDone
		fsWant(t, "the door after the create", r.code, r.out, http.StatusConflict, pzC32("shop-c.example.com"))
		<-locked
		pzWantNothing(t, fx, "the refused door")
	})
	// The door commits first, holding the app lock through its write; the
	// create then reads the size and labels its record.
	t.Run("the door first", func(t *testing.T) {
		fx, token, _ := pzCreateWorld(t, "code-pz-race-door", false, "pi-1")
		s := fx.srv
		parked, resume := make(chan struct{}), make(chan struct{})
		s.processSizeHooks.doorBeforeRecord = func(string, string) { close(parked); <-resume }
		doorDone := make(chan result, 1)
		go func() { code, out := pzDoor(t, fx, token, "sidekiq", "12g"); doorDone <- result{code, out} }()
		<-parked
		read := make(chan bool, 1)
		s.processSizeHooks.createRead = func(_, _ string, sized bool) { read <- sized }
		wanted := pzAppLockWanted(t, fx)
		created := make(chan result, 1)
		go func() {
			code, out := createShop(t, fx, token, `{"host":"shop-c.example.com"}`)
			created <- result{code, out}
		}()
		select {
		case sized := <-read:
			close(resume)
			t.Fatalf("the create read the table (sized %v) while the door held the app lock", sized)
		case r := <-created:
			close(resume)
			t.Fatalf("the create finished while the door held the app lock: %d %s", r.code, r.out)
		case <-wanted: // the create waits for the app lock the door holds
		}
		close(resume)
		if r := <-doorDone; r.code != http.StatusOK {
			t.Fatalf("the door = %d %s", r.code, r.out)
		}
		if r := <-created; r.code != http.StatusCreated {
			t.Fatalf("the create = %d %s", r.code, r.out)
		}
		if sized := <-read; !sized {
			t.Fatal("the create after the door read no size")
		}
		if rec := shopRec(t, fx, "shop-c.example.com"); rec.FleetBox != "pi-1" || rec.FleetBoxAt == "" {
			t.Fatalf("the create after the door stored %+v; want it labelled to pi-1", rec)
		}
	})
}
