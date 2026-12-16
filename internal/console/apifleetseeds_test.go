package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/seeds"
)

// The fleet seeds door (plan Task 15): a customer-fleet box reports its
// file seed's placed, failed and rolledback here, because it cannot write
// records itself.

const fsHost = "seeded.shop.example.com"

// fleetSeedFx is the interactive world's fleets (home: b1 active, b2
// detached; away: a1), with no data bucket (a fleet file seed's finish
// needs none, review P3-2), and lifetimes on or off.
type fleetSeedFx struct {
	fx         *interactiveFx
	b1, b2, a1 string
	on         bool
}

func newFleetSeedFx(t *testing.T, lifetimesOn bool) fleetSeedFx {
	t.Helper()
	clock := useLifetimesClock(t)
	fx := newIxFx(t, "code-fleet-seeds")
	b1, b2, a1 := ixFleetWorld(t, fx, fx.acct)
	fx.srv.cfg.SeedData = nil
	if lifetimesOn {
		turnLifetimesOn(t, fx.srv, clock)
	}
	return fleetSeedFx{fx: fx, b1: b1, b2: b2, a1: a1, on: lifetimesOn}
}

// ctx is a record context as a request admitted now has it.
func (f fleetSeedFx) ctx(t *testing.T) context.Context {
	t.Helper()
	if f.on {
		return onCtx(t, f.fx.srv)
	}
	return context.Background()
}

// seed creates host's record through the seed doors' own create, on region,
// with a seed of kind in state, labelled box ("" for none), and puts its
// fleet snapshot. It answers the seed id.
func (f fleetSeedFx) seed(t *testing.T, host, region, box, kind, state string) string {
	t.Helper()
	id := newSeedID(t)
	now := time.Now().UTC()
	rec := provision.Record{Schema: 1, Host: host, Slug: strings.SplitN(host, ".", 2)[0], App: "shop", Account: f.fx.acct,
		Channel: "stable", Region: region, FleetBox: box, CreatedAt: now,
		Seed: &provision.SeedSource{ID: id, Kind: kind, State: state, SHA256: strings.Repeat("a", 64), Bytes: 4,
			By: "alice@keymail.dev", At: now}}
	life, err := f.fx.st.AppLife(f.fx.acctID, "shop")
	if err != nil || life == nil {
		t.Fatalf("app life: %v %v", life, err)
	}
	ctx := f.ctx(t)
	if err := f.fx.srv.createSeedRecord(ctx, testSigninHold(f.fx.srv), seedCreate{lifetime: life.Lifetime}, rec); err != nil {
		t.Fatal(err)
	}
	f.putSnapshot(t, host, id)
	return id
}

func (f fleetSeedFx) putSnapshot(t *testing.T, host, id string) {
	t.Helper()
	if _, err := f.fx.rel.Put(context.Background(), seeds.FleetSnapshotKey(f.fx.acct, "shop", host, id), []byte("snap"), ""); err != nil {
		t.Fatal(err)
	}
}

// serial is the serial object's etag: it moves with every bump.
func (f fleetSeedFx) serial(t *testing.T) string {
	t.Helper()
	_, etag, err := f.fx.rel.Get(context.Background(), release.SerialKey)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return etag
}

func (f fleetSeedFx) hasSnapshot(t *testing.T, host, id string) bool {
	t.Helper()
	_, _, err := f.fx.rel.Get(context.Background(), seeds.FleetSnapshotKey(f.fx.acct, "shop", host, id))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

// raw is host's record bytes, nil when there is none.
func (f fleetSeedFx) raw(t *testing.T, host string) []byte {
	t.Helper()
	raw, _, err := f.fx.rel.Get(context.Background(), provision.RecordKey(f.fx.acct, "shop", host))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func (f fleetSeedFx) record(t *testing.T, host string) *provision.Record {
	t.Helper()
	rec, _, err := f.fx.srv.readRecord(f.ctx(t), f.fx.acct, "shop", host)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

// post calls the door as the box name with token, bounded so a deadlock
// fails the test instead of hanging it.
func (f fleetSeedFx) post(t *testing.T, host, op, name, token string, body any) (int, []byte) {
	t.Helper()
	return f.postPath(t, "/api/fleet/seeds/"+f.fx.acct+"/shop/"+host+"/"+op, name, token, body)
}

func (f fleetSeedFx) postPath(t *testing.T, path, name, token string, body any) (int, []byte) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, f.fx.ts.URL+path, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Carlos-Tunnel-Name", name)
	res, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	out, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, out
}

type fsBody map[string]string

// opBody is a well-formed body for op.
func opBody(op, id string) fsBody {
	if op == provision.FleetSeedFailed {
		return fsBody{"id": id, "code": provision.SeedCodeMismatch}
	}
	return fsBody{"id": id}
}

var fleetSeedOps = []string{provision.FleetSeedPlaced, provision.FleetSeedFailed, provision.FleetSeedRolledBack}

func TestFleetSeedDoorRefusals(t *testing.T) {
	f := newFleetSeedFx(t, false)
	id := f.seed(t, fsHost, "fleet/home", "", seeds.KindFile, seeds.StateReady)
	region := f.seed(t, "region.shop.example.com", "uk", "", seeds.KindFile, seeds.StateReady)
	imp := f.seed(t, "imported.shop.example.com", "fleet/home", "", seeds.KindImport, seeds.StateReady)
	from := f.seed(t, "copied.shop.example.com", "fleet/home", "", seeds.KindReplica, seeds.StateReady)
	notFound := func(t *testing.T, what, path, name, token string, body fsBody, host string) {
		t.Helper()
		before := f.raw(t, host)
		code, raw := f.postPath(t, path, name, token, body)
		if code != http.StatusNotFound || string(raw) != "404 page not found\n" {
			t.Errorf("%s: %d %q, want the identical 404", what, code, raw)
		}
		if after := f.raw(t, host); !bytes.Equal(before, after) {
			t.Errorf("%s: the record changed:\n%s\n%s", what, before, after)
		}
	}
	base := func(host string) string { return "/api/fleet/seeds/" + f.fx.acct + "/shop/" + host + "/" }
	for _, op := range fleetSeedOps {
		for _, c := range []struct {
			what, host, id, name, token string
			path                        string
		}{
			{"another fleet's box", fsHost, id, "away/a1", f.a1, ""},
			{"another fleet's token", fsHost, id, "home/b1", f.a1, ""},
			{"a detached box", fsHost, id, "home/b2", f.b2, ""},
			{"no bearer", fsHost, id, "home/b1", "", ""},
			{"a region record", "region.shop.example.com", region, "home/b1", f.b1, ""},
			{"an import seed", "imported.shop.example.com", imp, "home/b1", f.b1, ""},
			{"a --from seed", "copied.shop.example.com", from, "home/b1", f.b1, ""},
			{"a malformed host", fsHost, id, "home/b1", f.b1, base("bad!host") + op},
			{"another account", fsHost, id, "home/b1", f.b1, strings.Replace(base(fsHost), f.fx.acct, "baj", 1) + op},
			{"no record", "absent.shop.example.com", id, "home/b1", f.b1, ""},
		} {
			path := c.path
			if path == "" {
				path = base(c.host) + op
			}
			notFound(t, op+": "+c.what, path, c.name, c.token, opBody(op, c.id), c.host)
		}
	}

	// Ownership: a labelled record answers only its box, and an unlabelled
	// one only the fleet's sole active box.
	reg, err := openRegistry(f.fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.SetFleetBoxStatus("home", "b2", "active"); err != nil {
		t.Fatal(err)
	}
	onB1 := f.seed(t, "one.shop.example.com", "fleet/home", "b1", seeds.KindFile, seeds.StateReady)
	onB2 := f.seed(t, "two.shop.example.com", "fleet/home", "b2", seeds.KindFile, seeds.StateReady)
	for _, op := range fleetSeedOps {
		notFound(t, op+": another box", base("one.shop.example.com")+op, "home/b2", f.b2, opBody(op, onB1), "one.shop.example.com")
		notFound(t, op+": a record labelled for another box", base("two.shop.example.com")+op, "home/b1", f.b1, opBody(op, onB2), "two.shop.example.com")
		notFound(t, op+": unlabelled, two active boxes", base(fsHost)+op, "home/b1", f.b1, opBody(op, id), fsHost)
	}
	if err := reg.SetFleetBoxStatus("home", "b2", "detached"); err != nil {
		t.Fatal(err)
	}

	// A stale seed id is the owner's, so it is told: 409, nothing changed.
	stale := newSeedID(t)
	for _, op := range fleetSeedOps {
		before := f.raw(t, fsHost)
		if code, raw := f.post(t, fsHost, op, "home/b1", f.b1, opBody(op, stale)); code != http.StatusConflict {
			t.Errorf("%s with a stale id: %d %s, want 409", op, code, raw)
		}
		if !bytes.Equal(before, f.raw(t, fsHost)) {
			t.Errorf("%s with a stale id changed the record", op)
		}
	}
	if !f.hasSnapshot(t, fsHost, id) {
		t.Fatal("a refused call deleted the snapshot")
	}
}

func TestFleetSeedDoorPlacedDeletesSnapshotOnce(t *testing.T) {
	f := newFleetSeedFx(t, false)
	id := f.seed(t, fsHost, "fleet/home", "", seeds.KindFile, seeds.StateReady)
	serial := f.serial(t)
	if code, raw := f.post(t, fsHost, "placed", "home/b1", f.b1, fsBody{"id": id}); code != http.StatusOK {
		t.Fatalf("placed: %d %s", code, raw)
	}
	if rec := f.record(t, fsHost); rec.Seed.State != seeds.StatePlaced {
		t.Fatalf("seed %+v, want placed", rec.Seed)
	}
	if f.hasSnapshot(t, fsHost, id) {
		t.Fatal("the snapshot of a placed seed is still there")
	}
	if f.serial(t) == serial {
		t.Fatal("placed did not bump the serial")
	}
	// A repeat (the box's answer was lost) is a no-op: the record, the
	// serial and anything at the snapshot's key stay as they are.
	f.putSnapshot(t, fsHost, id)
	before, serial := f.raw(t, fsHost), f.serial(t)
	if code, raw := f.post(t, fsHost, "placed", "home/b1", f.b1, fsBody{"id": id}); code != http.StatusOK {
		t.Fatalf("placed again: %d %s", code, raw)
	}
	if !bytes.Equal(before, f.raw(t, fsHost)) || !f.hasSnapshot(t, fsHost, id) || f.serial(t) != serial {
		t.Fatal("a repeated placed changed something")
	}
	// A labelled record answers its own box the same way.
	labelled := f.seed(t, "one.shop.example.com", "fleet/home", "b1", seeds.KindFile, seeds.StateReady)
	if code, raw := f.post(t, "one.shop.example.com", "placed", "home/b1", f.b1, fsBody{"id": labelled}); code != http.StatusOK {
		t.Fatalf("placed, labelled: %d %s", code, raw)
	}
	// placed from aborted is the record saying otherwise.
	aborted := f.seed(t, "two.shop.example.com", "fleet/home", "", seeds.KindFile, seeds.StateAborted)
	before = f.raw(t, "two.shop.example.com")
	if code, _ := f.post(t, "two.shop.example.com", "placed", "home/b1", f.b1, fsBody{"id": aborted}); code != http.StatusConflict {
		t.Fatalf("placed from aborted: %d, want 409", code)
	}
	if !bytes.Equal(before, f.raw(t, "two.shop.example.com")) || !f.hasSnapshot(t, "two.shop.example.com", aborted) {
		t.Fatal("a refused placed changed something")
	}
}

func TestFleetSeedDoorFailedMapsCodes(t *testing.T) {
	f := newFleetSeedFx(t, false)
	n := 0
	fresh := func(t *testing.T, state string) (string, string) {
		t.Helper()
		n++
		host := "s" + string(rune('a'+n)) + ".shop.example.com"
		return host, f.seed(t, host, "fleet/home", "", seeds.KindFile, state)
	}
	for _, c := range []struct{ code, held, reason string }{
		{provision.SeedCodeMismatch, "", "the seed file on the box did not match the upload"},
		{provision.SeedCodeNotADatabase, "", "the seed file on the box failed its integrity check"},
		{provision.SeedCodeCopyExists, "", "a copy of data already exists for this hostname"},
		{provision.SeedCodeCopyInStorage, provision.SeedHeldReplica, "a copy of its data is still in the fleet’s storage"},
		{provision.SeedCodeCopyInStorage, provision.SeedHeldStaging, "a copy of its data is still in the fleet’s storage"},
		{provision.SeedCodeCopyInStorage, provision.SeedHeldBoth, "a copy of its data is still in the fleet’s storage"},
	} {
		host, id := fresh(t, seeds.StateReady)
		body := fsBody{"id": id, "code": c.code}
		if c.held != "" {
			body["held"] = c.held
		}
		if code, raw := f.post(t, host, "failed", "home/b1", f.b1, body); code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", c.code, c.held, code, raw)
		}
		rec := f.record(t, host)
		if rec.Seed.State != seeds.StateAborted || rec.Seed.Reason != c.reason || rec.Seed.Held != c.held {
			t.Errorf("%s %s: seed %+v", c.code, c.held, rec.Seed)
		}
	}

	// The rollback's re-report while a copy is held: an aborted seed takes
	// the reason and held; the same report again writes nothing.
	host, id := fresh(t, seeds.StateAborted)
	held := fsBody{"id": id, "code": provision.SeedCodeCopyInStorage, "held": provision.SeedHeldBoth}
	if code, raw := f.post(t, host, "failed", "home/b1", f.b1, held); code != http.StatusOK {
		t.Fatalf("copy-in-storage on aborted: %d %s", code, raw)
	}
	if rec := f.record(t, host); rec.Seed.State != seeds.StateAborted || rec.Seed.Held != provision.SeedHeldBoth {
		t.Fatalf("seed %+v", rec.Seed)
	}
	before, serial := f.raw(t, host), f.serial(t)
	if code, raw := f.post(t, host, "failed", "home/b1", f.b1, held); code != http.StatusOK {
		t.Fatalf("the same report again: %d %s", code, raw)
	}
	if !bytes.Equal(before, f.raw(t, host)) || f.serial(t) != serial {
		t.Fatal("a repeated copy-in-storage report wrote something")
	}
	// A different place is recorded.
	held["held"] = provision.SeedHeldReplica
	if code, raw := f.post(t, host, "failed", "home/b1", f.b1, held); code != http.StatusOK {
		t.Fatalf("copy-in-storage, replica: %d %s", code, raw)
	}
	if rec := f.record(t, host); rec.Seed.Held != provision.SeedHeldReplica {
		t.Fatalf("seed %+v, want held replica", rec.Seed)
	}

	// Outside the door's vocabulary: 400, nothing changed.
	host, id = fresh(t, seeds.StateReady)
	for _, c := range []struct {
		what, op string
		body     any
	}{
		{"an unknown code", "failed", fsBody{"id": id, "code": "melted"}},
		{"no code", "failed", fsBody{"id": id}},
		{"copy-in-storage without held", "failed", fsBody{"id": id, "code": provision.SeedCodeCopyInStorage}},
		{"copy-in-storage held elsewhere", "failed", fsBody{"id": id, "code": provision.SeedCodeCopyInStorage, "held": "elsewhere"}},
		{"held with mismatch", "failed", fsBody{"id": id, "code": provision.SeedCodeMismatch, "held": provision.SeedHeldReplica}},
		{"held on placed", "placed", fsBody{"id": id, "held": provision.SeedHeldReplica}},
		{"held on rolledback", "rolledback", fsBody{"id": id, "held": provision.SeedHeldReplica}},
		{"a code on placed", "placed", fsBody{"id": id, "code": provision.SeedCodeMismatch}},
		{"a code on rolledback", "rolledback", fsBody{"id": id, "code": provision.SeedCodeMismatch}},
		{"text from the box", "failed", fsBody{"id": id, "code": provision.SeedCodeMismatch, "reason": "it broke"}},
		{"a malformed id", "failed", fsBody{"id": "../x", "code": provision.SeedCodeMismatch}},
		{"not an object", "failed", "failed"},
		{"two documents", "failed", nil},
	} {
		before := f.raw(t, host)
		var code int
		var raw []byte
		if c.body == nil {
			code, raw = f.postRaw(t, host, c.op, `{"id":"`+id+`","code":"mismatch"}{}`)
		} else {
			code, raw = f.post(t, host, c.op, "home/b1", f.b1, c.body)
		}
		if code != http.StatusBadRequest {
			t.Errorf("%s: %d %s, want 400", c.what, code, raw)
		}
		if !bytes.Equal(before, f.raw(t, host)) {
			t.Errorf("%s: the record changed", c.what)
		}
	}
}

// postRaw sends body verbatim as home/b1.
func (f fleetSeedFx) postRaw(t *testing.T, host, op, body string) (int, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, f.fx.ts.URL+"/api/fleet/seeds/"+f.fx.acct+"/shop/"+host+"/"+op, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+f.b1)
	req.Header.Set("Carlos-Tunnel-Name", "home/b1")
	res, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	out, _ := io.ReadAll(res.Body)
	return res.StatusCode, out
}

func TestFleetSeedDoorRolledBackFinishes(t *testing.T) {
	for _, on := range []bool{false, true} {
		name := "lifetimes off"
		if on {
			name = "lifetimes on"
		}
		t.Run(name, func(t *testing.T) {
			f := newFleetSeedFx(t, on)
			id := f.seed(t, fsHost, "fleet/home", "", seeds.KindFile, seeds.StateAborted)
			if code, raw := f.post(t, fsHost, "rolledback", "home/b1", f.b1, fsBody{"id": id}); code != http.StatusOK {
				t.Fatalf("rolledback: %d %s", code, raw)
			}
			if raw := f.raw(t, fsHost); raw != nil {
				t.Fatalf("the record is still there: %s", raw)
			}
			if f.hasSnapshot(t, fsHost, id) {
				t.Fatal("the snapshot is still there")
			}
			// The hostname is free: it can be created again.
			again := f.seed(t, fsHost, "fleet/home", "", seeds.KindFile, seeds.StateReady)
			if rec := f.record(t, fsHost); rec == nil || rec.Seed.ID != again {
				t.Fatalf("the hostname was not created again: %+v", rec)
			}
			// The app's lock was released: a second mutation does not block.
			done := make(chan error, 1)
			go func() {
				done <- f.fx.srv.withRecordLock(f.fx.acct, "shop", func() error { return nil })
			}()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the app lock is still held after the door answered")
			}
			// The door answers only for the record's own seed: the old id
			// is now stale against the new record.
			before := f.raw(t, fsHost)
			if code, _ := f.post(t, fsHost, "rolledback", "home/b1", f.b1, fsBody{"id": id}); code != http.StatusConflict {
				t.Fatalf("rolledback with the finished seed's id: %d, want 409", code)
			}
			if !bytes.Equal(before, f.raw(t, fsHost)) {
				t.Fatal("the new record changed")
			}
		})
	}
}

func TestFleetSeedDoorRolledBackOnlyFromAborted(t *testing.T) {
	f := newFleetSeedFx(t, false)
	for _, state := range []string{seeds.StateReserving, seeds.StateReady, seeds.StatePlaced} {
		host := state + ".shop.example.com"
		id := f.seed(t, host, "fleet/home", "", seeds.KindFile, state)
		before := f.raw(t, host)
		if code, raw := f.post(t, host, "rolledback", "home/b1", f.b1, fsBody{"id": id}); code != http.StatusConflict {
			t.Errorf("rolledback from %s: %d %s, want 409", state, code, raw)
		}
		if !bytes.Equal(before, f.raw(t, host)) || !f.hasSnapshot(t, host, id) {
			t.Errorf("rolledback from %s changed something", state)
		}
	}
}

// ---- review fixes ---------------------------------------------------------

// P2-1: ownership is checked again under the record lock, and the CAS is
// bound to it. reads counts Gets of the record's key: the first is the
// door's look before the lock, the second its look under it, the third
// the CAS's own read.
func TestFleetSeedDoorRechecksOwnershipUnderLock(t *testing.T) {
	for _, c := range []struct {
		name string
		at   int32
		code int
	}{
		{"a second active box before the locked look", 2, http.StatusNotFound},
		{"relabelled before the CAS", 3, http.StatusConflict},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newFleetSeedFx(t, false)
			id := f.seed(t, fsHost, "fleet/home", "", seeds.KindFile, seeds.StateReady)
			before := f.raw(t, fsHost)
			ds := f.fx.rel.(*deletableStore)
			key := provision.RecordKey(f.fx.acct, "shop", fsHost)
			reg, err := openRegistry(f.fx.regPath)
			if err != nil {
				t.Fatal(err)
			}
			var reads atomic.Int32
			var after []byte
			ds.setGetHook(func(ctx context.Context, k string) error {
				if k != key || reads.Add(1) != c.at {
					return nil
				}
				if c.at == 2 {
					return reg.SetFleetBoxStatus("home", "b2", "active")
				}
				raw, etag, err := ds.Store.Get(ctx, key)
				if err != nil {
					return err
				}
				var rec provision.Record
				if err := json.Unmarshal(raw, &rec); err != nil {
					return err
				}
				rec.FleetBox = "b2"
				if after, err = json.Marshal(rec); err != nil {
					return err
				}
				_, err = ds.Store.Put(ctx, key, after, etag)
				return err
			})
			t.Cleanup(func() { ds.setGetHook(nil) })
			code, raw := f.post(t, fsHost, "placed", "home/b1", f.b1, fsBody{"id": id})
			ds.setGetHook(nil)
			if code != c.code || reads.Load() < c.at {
				t.Fatalf("%d %q after %d reads, want %d", code, raw, reads.Load(), c.code)
			}
			if c.code == http.StatusNotFound && string(raw) != "404 page not found\n" {
				t.Fatalf("404 body %q", raw)
			}
			want := before
			if after != nil {
				want = after
			}
			if got := f.raw(t, fsHost); !bytes.Equal(got, want) {
				t.Fatalf("the record changed:\n%s\n%s", want, got)
			}
			if !f.hasSnapshot(t, fsHost, id) {
				t.Fatal("a refused placed deleted the snapshot")
			}
		})
	}
}

// P3-1 and round 2's P2-B: an aborted seed takes only copy-in-storage,
// over any reason. It records where the copy is held and keeps the reason
// the seed has (FS-30 only over none). Any other code is 409, nothing
// written, so nothing clears Held or FS-30.
func TestFleetSeedDoorFailedOnAbortedOnlyRefreshesStorage(t *testing.T) {
	f := newFleetSeedFx(t, false)
	n := 0
	aborted := func(t *testing.T, reason, held string) (string, string) {
		t.Helper()
		n++
		host := "ab" + string(rune('a'+n)) + ".shop.example.com"
		id := f.seed(t, host, "fleet/home", "", seeds.KindFile, seeds.StateReady)
		if _, err := provision.SetRecordSeed(context.Background(), f.fx.rel, f.fx.acct, "shop", host, provision.SeedFail(id, reason, held)); err != nil {
			t.Fatal(err)
		}
		return host, id
	}
	storage := func(held string) func(string) fsBody {
		return func(id string) fsBody { return fsBody{"id": id, "code": provision.SeedCodeCopyInStorage, "held": held} }
	}
	code := func(c string) func(string) fsBody {
		return func(id string) fsBody { return fsBody{"id": id, "code": c} }
	}
	for _, c := range []struct {
		what, reason, held   string
		body                 func(id string) fsBody
		code                 int
		wantReason, wantHeld string
		unchanged            bool
	}{
		{"copy-in-storage over a member's abort", "", "", storage(provision.SeedHeldBoth), http.StatusOK, fileSeedCopyInStorageCopy, provision.SeedHeldBoth, false},
		{"copy-in-storage refreshes FS-30", fileSeedCopyInStorageCopy, provision.SeedHeldReplica, storage(provision.SeedHeldStaging), http.StatusOK, fileSeedCopyInStorageCopy, provision.SeedHeldStaging, false},
		{"copy-in-storage over FS-17", fileSeedMismatchCopy, "", storage(provision.SeedHeldBoth), http.StatusOK, fileSeedMismatchCopy, provision.SeedHeldBoth, false},
		{"copy-in-storage over an upload failure", importNotADB, "", storage(provision.SeedHeldReplica), http.StatusOK, importNotADB, provision.SeedHeldReplica, false},
		{"copy-in-storage over a box's FS-29", fileSeedCopyExistsCopy, "", storage(provision.SeedHeldBoth), http.StatusOK, fileSeedCopyExistsCopy, provision.SeedHeldBoth, false},
		{"the same copy-in-storage again over FS-17", fileSeedMismatchCopy, provision.SeedHeldBoth, storage(provision.SeedHeldBoth), http.StatusOK, fileSeedMismatchCopy, provision.SeedHeldBoth, true},
		{"mismatch over FS-30", fileSeedCopyInStorageCopy, provision.SeedHeldReplica, code(provision.SeedCodeMismatch), http.StatusConflict, fileSeedCopyInStorageCopy, provision.SeedHeldReplica, true},
		{"copy-exists over a member's abort", "", "", code(provision.SeedCodeCopyExists), http.StatusConflict, "", "", true},
		{"mismatch over FS-17 with a held copy", fileSeedMismatchCopy, provision.SeedHeldReplica, code(provision.SeedCodeMismatch), http.StatusConflict, fileSeedMismatchCopy, provision.SeedHeldReplica, true},
		{"the same mismatch again", fileSeedBoxMismatchCopy, "", code(provision.SeedCodeMismatch), http.StatusOK, fileSeedBoxMismatchCopy, "", true},
	} {
		host, id := aborted(t, c.reason, c.held)
		before := f.raw(t, host)
		got, raw := f.post(t, host, "failed", "home/b1", f.b1, c.body(id))
		if got != c.code {
			t.Errorf("%s: %d %s, want %d", c.what, got, raw, c.code)
			continue
		}
		rec := f.record(t, host)
		if rec.Seed.State != seeds.StateAborted || rec.Seed.Reason != c.wantReason || rec.Seed.Held != c.wantHeld {
			t.Errorf("%s: seed %+v, want aborted with %q held %q", c.what, rec.Seed, c.wantReason, c.wantHeld)
		}
		if c.unchanged && !bytes.Equal(before, f.raw(t, host)) {
			t.Errorf("%s: the record changed", c.what)
		}
	}
}

// Round 2 P2-B, both orders: wherever the console's reason and the box's
// held copy come from first, the delete door names the location.
func TestFleetSeedHeldLocationSurvivesEitherOrder(t *testing.T) {
	f := newFleetSeedFx(t, false)
	ctx := context.Background()
	where := fmt.Sprintf(fileSeedHeldInStorageCopy, "%s", fmt.Sprintf(fileSeedHeldReplicaCopy, "%s"))
	// The console aborts first (FS-17), then the box's rollback finds a copy.
	first := "first.shop.example.com"
	id := f.seed(t, first, "fleet/home", "", seeds.KindFile, seeds.StateReserving)
	if _, err := provision.SetRecordSeed(ctx, f.fx.rel, f.fx.acct, "shop", first, provision.SeedAbortFileUploadBecause(id, fileSeedMismatchCopy)); err != nil {
		t.Fatal(err)
	}
	if code, raw := f.post(t, first, "failed", "home/b1", f.b1, fsBody{"id": id, "code": provision.SeedCodeCopyInStorage, "held": provision.SeedHeldReplica}); code != http.StatusOK {
		t.Fatalf("copy-in-storage after FS-17: %d %s", code, raw)
	}
	rec := f.record(t, first)
	if rec.Seed.Reason != fileSeedMismatchCopy || rec.Seed.Held != provision.SeedHeldReplica {
		t.Fatalf("after FS-17 then the copy: %+v", rec.Seed)
	}
	if got := fleetSeedHeldSentence(first, rec.Seed); got != fmt.Sprintf(where, first, first) {
		t.Fatalf("FS-17 then the copy: %q", got)
	}
	// The box reports the copy first, from ready; a console write after it
	// (a member's delete) aborts nothing more and changes neither.
	second := "second.shop.example.com"
	id = f.seed(t, second, "fleet/home", "", seeds.KindFile, seeds.StateReady)
	if code, raw := f.post(t, second, "failed", "home/b1", f.b1, fsBody{"id": id, "code": provision.SeedCodeCopyInStorage, "held": provision.SeedHeldReplica}); code != http.StatusOK {
		t.Fatalf("copy-in-storage from ready: %d %s", code, raw)
	}
	if _, err := provision.SetRecordSeed(ctx, f.fx.rel, f.fx.acct, "shop", second, provision.SeedAbortBecause(id, "")); err == nil {
		t.Fatal("a second abort of an aborted seed landed")
	}
	rec = f.record(t, second)
	if rec.Seed.Reason != fileSeedCopyInStorageCopy || rec.Seed.Held != provision.SeedHeldReplica {
		t.Fatalf("after the copy then a console abort: %+v", rec.Seed)
	}
	if got := fleetSeedHeldSentence(second, rec.Seed); got != fmt.Sprintf(where, second, second) {
		t.Fatalf("the copy then a console abort: %q", got)
	}
}

// P3-4: a fleet file seed's record with a replica assignment is not the
// door's to own: the identical 404, nothing changed.
func TestFleetSeedDoorRefusesReplicaAssignment(t *testing.T) {
	f := newFleetSeedFx(t, false)
	id := newSeedID(t)
	now := time.Now().UTC()
	rec := provision.Record{Schema: 1, Host: fsHost, Slug: "seeded", App: "shop", Account: f.fx.acct, Channel: "stable",
		Region: "fleet/home", CreatedAt: now, ReplicaAssignment: &replicas.Assignment{Revision: 1, Desired: 1, Boxes: []string{"b1"}},
		Seed: &provision.SeedSource{ID: id, Kind: seeds.KindFile, State: seeds.StateReady, SHA256: strings.Repeat("a", 64), Bytes: 4,
			By: "alice@keymail.dev", At: now}}
	// Written raw: no create path writes this shape (TestFileSeedBeginFleet
	// WritesDeploymentKey pins that), so only a hand-made record has it.
	ixPutRecord(t, f.fx, rec)
	before := f.raw(t, fsHost)
	for _, op := range fleetSeedOps {
		code, raw := f.post(t, fsHost, op, "home/b1", f.b1, opBody(op, id))
		if code != http.StatusNotFound || string(raw) != "404 page not found\n" {
			t.Errorf("%s: %d %q, want the identical 404", op, code, raw)
		}
	}
	if !bytes.Equal(before, f.raw(t, fsHost)) {
		t.Fatal("the record changed")
	}
}
