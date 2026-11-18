package registry

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func adoptRegistry(t *testing.T) (*Registry, string) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "registry.db")
	r, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	if err = r.Upsert(Route{Host: "shop.example.com", Kind: "instance", Status: "ready", Provisioned: true, HA: true}); err != nil {
		t.Fatal(err)
	}
	return r, p
}
func adoptState(t *testing.T, r *Registry) HAWakeImport {
	t.Helper()
	d, err := r.LoadDuty(context.Background(), "shop.example.com", "life")
	if err != nil {
		t.Fatal(err)
	}
	return HAWakeImport{DepartureRef: "b", DepartureIID: "i-b", Lifetime: "life", Revision: d.Revision, Receipt: "departure-1", LockETag: "dead-lock", LockGeneration: 5, WakeDigest: "digest", Sequence: 1, NextDue: 123, Replication: ReplicationStream, Timers: []Timer{{Host: "shop.example.com", Name: "reminder", Kind: "once", Spec: "at 123", Path: "/remind", NextAt: 123, DueAt: 123, Registration: "original"}}}
}
func TestHAAdoptReplay(t *testing.T) {
	r, p := adoptRegistry(t)
	ctx := context.Background()
	s := adoptState(t, r)
	got, err := r.ImportHAWake(ctx, "shop.example.com", Pair{}, s)
	if err != nil || got != Imported {
		t.Fatalf("import %v %v", got, err)
	}
	d, ok, err := r.HADuty("shop.example.com", "life")
	if err != nil || !ok || d.Basis != "" {
		t.Fatalf("pending authority %+v %v %v", d, ok, err)
	}
	if _, err = r.MarkTimerFired("shop.example.com", "reminder", "original", 123, "ok", 0, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	if err = r.ClearNextDueIf("shop.example.com", 123); err != nil {
		t.Fatal(err)
	}
	r.Close()
	r, err = Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	got, err = r.ImportHAWake(ctx, "shop.example.com", Pair{}, s)
	if err != nil || got != ImportReplayed {
		t.Fatalf("replay %v %v", got, err)
	}
	row, _ := r.GetTimer("shop.example.com", "reminder")
	rt, _ := r.Get("shop.example.com")
	if row.NextAt != 0 || rt.NextDue != 0 {
		t.Fatalf("resurrected %+v %+v", row, rt)
	}
}
func TestHAAdoptRaces(t *testing.T) {
	for _, kind := range []string{"registration", "next_due", "advance", "lifetime", "retirement", "acquire"} {
		t.Run(kind, func(t *testing.T) {
			r, _ := adoptRegistry(t)
			s := adoptState(t, r)
			switch kind {
			case "registration":
				_ = r.UpsertTimer(Timer{Host: "shop.example.com", Name: "reminder", Kind: "once", Spec: "at 999", NextAt: 999})
			case "next_due":
				_ = r.SetNextDue("shop.example.com", 999)
			case "advance":
				_ = r.UpsertTimer(Timer{Host: "shop.example.com", Name: "tick", Kind: "schedule", Spec: "every 1m", NextAt: 1})
			case "lifetime":
				_, _ = r.InstallLifetimeIf("shop.example.com", Pair{}, Pair{Incarnation: 2})
			case "retirement":
				_ = r.Delete("shop.example.com")
				_ = r.Upsert(Route{Host: "shop.example.com", Kind: "instance", Status: "ready"})
			case "acquire":
				if err := r.AdvanceHADuty(context.Background(), "shop.example.com"); err != nil {
					t.Fatal(err)
				}
			}
			got, err := r.ImportHAWake(context.Background(), "shop.example.com", Pair{}, s)
			if err != nil || got != ImportDeferred {
				t.Fatalf("stale import %v %v", got, err)
			}
		})
	}
}
func TestHAAdoptThenOrdinaryRestore(t *testing.T) {
	r, _ := adoptRegistry(t)
	s := adoptState(t, r)
	ctx := context.Background()
	if _, err := r.ImportHAWake(ctx, "shop.example.com", Pair{}, s); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		_ = r.SetNextDue("shop.example.com", 456)
	}
	s.Timers[0].Registration = "interim"
	s.Timers[0].NextAt = 999
	s.NextDue = 999
	if err := r.ReplaceHAWake(ctx, "shop.example.com", s); err != nil {
		t.Fatal(err)
	}
	row, _ := r.GetTimer("shop.example.com", "reminder")
	if row.Registration != "interim" || row.NextAt != 999 {
		t.Fatalf("restore %+v", row)
	}
}
func TestHAAdoptRemoteParity(t *testing.T) {
	r, _ := remoteTestRegistry(t)
	if err := r.Upsert(Route{Host: "shop.example.com", Kind: "instance", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	host := "shop.example.com"
	d, ok, err := r.HADuty(host, "life")
	if err != nil || ok {
		t.Fatalf("unbound %+v %v %v", d, ok, err)
	}
	if ok, err = r.BindHADuty(ctx, host, Pair{}, "life", d.Revision); err != nil || !ok {
		t.Fatalf("bind %v %v", ok, err)
	}
	if _, err = r.LoadDuty(ctx, host, "wrong-life"); !errors.Is(err, ErrHAChanged) {
		t.Fatalf("changed mapping %v", err)
	}
	d, err = r.LoadDuty(ctx, host, "life")
	if err != nil {
		t.Fatal(err)
	}
	next := DutyState{Basis: "local-release", HolderRef: "b", HolderIID: "i-b", ViewKey: "v", HolderEpoch: 3, NotBefore: time.Now().UTC().Truncate(time.Second)}
	if ok, err = r.CompareDuty(ctx, host, "life", d.Revision, next); err != nil || !ok {
		t.Fatalf("compare %v %v", ok, err)
	}
	if ok, err = r.CompareDuty(ctx, host, "life", d.Revision, next); err != nil || ok {
		t.Fatalf("stale compare %v %v", ok, err)
	}
	d, ok, err = r.HADuty(host, "life")
	if err != nil || !ok || d.Basis != next.Basis || d.HolderRef != next.HolderRef || d.HolderIID != next.HolderIID || d.ViewKey != next.ViewKey || d.HolderEpoch != next.HolderEpoch || !d.NotBefore.Equal(next.NotBefore) {
		t.Fatalf("duty %+v %v %v", d, ok, err)
	}
	if err = r.AdvanceHADuty(ctx, host); err != nil {
		t.Fatal(err)
	}
	advanced, ok, err := r.HADuty(host, "life")
	if err != nil || !ok || advanced.Revision != d.Revision+1 || advanced.Basis != d.Basis {
		t.Fatalf("advance %+v -> %+v %v %v", d, advanced, ok, err)
	}
	s := adoptState(t, r)
	got, err := r.ImportHAWake(context.Background(), "shop.example.com", Pair{}, s)
	if err != nil || got != Imported {
		t.Fatalf("import %v %v", got, err)
	}
	got, err = r.ImportHAWake(context.Background(), "shop.example.com", Pair{}, s)
	if err != nil || got != ImportReplayed {
		t.Fatalf("replay %v %v", got, err)
	}
	p, ok, err := r.HAAdoption(ctx, host, "life", s.Receipt)
	if err != nil || !ok || p.Phase != "imported_pending_authority" {
		t.Fatalf("receipt %+v %v %v", p, ok, err)
	}
	for _, phase := range []string{"acquiring", "acquired", "marker_pending", "adopted"} {
		d, err = r.LoadDuty(ctx, host, "life")
		if err != nil {
			t.Fatal(err)
		}
		old := p.Phase
		p.Phase = phase
		p.AcquiredGeneration = 6
		if ok, err = r.CompareHAAdoption(ctx, host, Pair{}, d.Revision+99, old, p); err != nil || ok {
			t.Fatalf("stale phase %v %v", ok, err)
		}
		if ok, err = r.CompareHAAdoption(ctx, host, Pair{}, d.Revision, old, p); err != nil || !ok {
			t.Fatalf("phase %s %v %v", phase, ok, err)
		}
		read, found, e := r.HAAdoption(ctx, host, "life", s.Receipt)
		if e != nil || !found || read != p {
			t.Fatalf("phase roundtrip %+v want %+v %v %v", read, p, found, e)
		}
	}
	d, ok, err = r.HADuty(host, "life")
	if err != nil || !ok || d.Basis != "adopted" {
		t.Fatalf("adopted %+v %v %v", d, ok, err)
	}
	if ok, err = r.CompareHAAdoption(ctx, host, Pair{}, d.Revision, "adopted", p); !errors.Is(err, ErrHAChanged) || ok {
		t.Fatalf("invalid phase mapping %v %v", ok, err)
	}
	if _, ok, err = r.HAAdoption(ctx, host, "other", s.Receipt); err != nil || ok {
		t.Fatalf("missing mapping %v %v", ok, err)
	}
	s.Timers[0].Registration = "interim"
	if err = r.ReplaceHAWake(ctx, host, s); err != nil {
		t.Fatal(err)
	}
	rows, err := r.TimersFor(host)
	if err != nil || len(rows) != 1 || rows[0].Registration != "interim" {
		t.Fatalf("replace %+v %v", rows, err)
	}
	s.Replication = "bad"
	if err = r.ReplaceHAWake(context.Background(), "shop.example.com", s); !errors.Is(err, ErrHAWake) {
		t.Fatalf("error parity %v", err)
	}
}

func TestHAAdoptAtomic(t *testing.T) {
	for _, point := range []string{"delete", "insert", "route", "receipt", "duty", "commit"} {
		t.Run(point, func(t *testing.T) {
			r, p := adoptRegistry(t)
			ctx := context.Background()
			s := adoptState(t, r)
			old := s
			old.Timers = append([]Timer(nil), s.Timers...)
			old.Timers[0].Name = "old"
			old.NextDue = 99
			if err := r.ReplaceHAWake(ctx, "shop.example.com", old); err != nil {
				t.Fatal(err)
			}
			s = adoptState(t, r)
			targets := map[string]string{"delete": "BEFORE DELETE ON timers", "insert": "BEFORE INSERT ON timers", "route": "BEFORE UPDATE ON routes", "receipt": "BEFORE INSERT ON ha_departure_hosts", "duty": "BEFORE UPDATE ON ha_duties"}
			stmt := ""
			if point == "commit" {
				stmt = `PRAGMA foreign_keys=ON; CREATE TABLE crash_parent(id INTEGER PRIMARY KEY); CREATE TABLE crash_child(id INTEGER REFERENCES crash_parent(id) DEFERRABLE INITIALLY DEFERRED); CREATE TRIGGER crash BEFORE INSERT ON ha_departure_hosts BEGIN INSERT INTO crash_child VALUES(1); END;`
			} else {
				stmt = "CREATE TRIGGER crash " + targets[point] + " BEGIN SELECT RAISE(ABORT,'crash'); END;"
			}
			if _, err := r.sql.Exec(stmt); err != nil {
				t.Fatal(err)
			}
			if _, err := r.ImportHAWake(ctx, "shop.example.com", Pair{}, s); err == nil {
				t.Fatal("failure not injected")
			}
			r.Close()
			var err error
			r, err = Open(p)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			rows, _ := r.TimersFor("shop.example.com")
			rt, _ := r.Get("shop.example.com")
			if len(rows) != 1 || rows[0].Name != "old" || rt.NextDue != 99 {
				t.Fatalf("partial transaction %+v %+v", rows, rt)
			}
			_, ok, err := r.HAAdoption(ctx, "shop.example.com", "life", s.Receipt)
			if err != nil || ok {
				t.Fatalf("receipt survived rollback %v %v", ok, err)
			}
		})
	}
}
func TestHAAdoptDutyPersistence(t *testing.T) {
	r, p := adoptRegistry(t)
	ctx := context.Background()
	s := adoptState(t, r)
	ok, err := r.CompareDuty(ctx, "shop.example.com", "life", s.Revision, DutyState{Basis: "adopted"})
	if ok || err != nil {
		t.Fatalf("adoption without a receipt = %v %v, want a refusal that is not an error", ok, err)
	}
	ok, err = r.CompareDuty(ctx, "shop.example.com", "life", s.Revision, DutyState{Basis: "local-release", HolderRef: "peer", HolderIID: "i-peer"})
	if err != nil || !ok {
		t.Fatalf("save %v %v", ok, err)
	}
	r.Close()
	r, err = Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	d, ok, err := r.HADuty("shop.example.com", "life")
	if err != nil || !ok || d.Basis != "local-release" || d.HolderRef != "peer" {
		t.Fatalf("persisted %+v %v %v", d, ok, err)
	}
	_ = r.Delete("shop.example.com")
	_ = r.Upsert(Route{Host: "shop.example.com", Kind: "instance"})
	ok, err = r.CompareDuty(ctx, "shop.example.com", "life", d.Revision, d)
	if err != nil || ok {
		t.Fatalf("retired CAS %v %v", ok, err)
	}
}

func TestHAAdoptReceiptCannotCrossRouteRecreation(t *testing.T) {
	r, _ := adoptRegistry(t)
	ctx := context.Background()
	s := adoptState(t, r)
	if _, err := r.ImportHAWake(ctx, "shop.example.com", Pair{}, s); err != nil {
		t.Fatal(err)
	}
	old, ok, err := r.HAAdoption(ctx, "shop.example.com", "life", s.Receipt)
	if err != nil || !ok {
		t.Fatalf("old receipt %v %v", ok, err)
	}
	for _, phase := range []string{"acquiring", "acquired", "marker_pending"} {
		d, _, err := r.HADuty("shop.example.com", "life")
		if err != nil {
			t.Fatal(err)
		}
		before := old.Phase
		old.Phase = phase
		old.AcquiredGeneration = 6
		if ok, err := r.CompareHAAdoption(ctx, "shop.example.com", Pair{}, d.Revision, before, old); err != nil || !ok {
			t.Fatalf("old phase %v %v", ok, err)
		}
	}
	if err := r.Delete("shop.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := r.Upsert(Route{Host: "shop.example.com", Kind: "instance", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	d, err := r.LoadDuty(ctx, "shop.example.com", "life")
	if err != nil {
		t.Fatal(err)
	}
	s.Revision = d.Revision
	got, err := r.ImportHAWake(ctx, "shop.example.com", Pair{}, s)
	if err != nil || got != Imported {
		t.Fatalf("recreated receipt %v %v", got, err)
	}
	_, ok, err = r.HAAdoption(ctx, "shop.example.com", "life", s.Receipt)
	if err != nil || !ok {
		t.Fatalf("fresh receipt missing %v %v", ok, err)
	}
	fresh, _, err := r.HAAdoption(ctx, "shop.example.com", "life", s.Receipt)
	if err != nil {
		t.Fatal(err)
	}
	for _, phase := range []string{"acquiring", "acquired", "marker_pending"} {
		d, _, err := r.HADuty("shop.example.com", "life")
		if err != nil {
			t.Fatal(err)
		}
		before := fresh.Phase
		fresh.Phase = phase
		fresh.AcquiredGeneration = 6
		if ok, err := r.CompareHAAdoption(ctx, "shop.example.com", Pair{}, d.Revision, before, fresh); err != nil || !ok {
			t.Fatalf("fresh phase %v %v", ok, err)
		}
	}
	d, _, err = r.HADuty("shop.example.com", "life")
	if err != nil {
		t.Fatal(err)
	}
	old.Phase = "adopted"
	old.AcquiredGeneration = 6
	if changed, err := r.CompareHAAdoption(ctx, "shop.example.com", Pair{}, d.Revision, "marker_pending", old); err != nil || changed {
		t.Fatalf("old receipt crossed binding %v %v", changed, err)
	}
	var count int
	if err := r.sql.QueryRow(`SELECT COUNT(*) FROM ha_departure_hosts WHERE host='shop.example.com'`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("history count=%d err=%v", count, err)
	}

}

func TestHAAdoptReceiptMigration(t *testing.T) {
	r, path := adoptRegistry(t)
	s := adoptState(t, r)
	if _, err := r.ImportHAWake(context.Background(), "shop.example.com", Pair{}, s); err != nil {
		t.Fatal(err)
	}
	if _, err := r.sql.Exec(`ALTER TABLE ha_departure_hosts RENAME TO original_receipts;
 CREATE TABLE ha_departure_hosts (
 departure_id TEXT NOT NULL,host TEXT NOT NULL,lifetime TEXT NOT NULL,
 departure_ref TEXT NOT NULL,departure_iid TEXT NOT NULL,lock_etag TEXT NOT NULL,lock_generation INTEGER NOT NULL,wake_digest TEXT NOT NULL,sequence INTEGER NOT NULL,
 binding INTEGER NOT NULL,phase TEXT NOT NULL,acquired_generation INTEGER NOT NULL DEFAULT 0,
 PRIMARY KEY(departure_id,host,lifetime));
 INSERT INTO ha_departure_hosts SELECT * FROM original_receipts; DROP TABLE original_receipts;`); err != nil {
		t.Fatal(err)
	}
	r.Close()
	for range 2 {
		var err error
		r, err = Open(path)
		if err != nil {
			t.Fatal(err)
		}
		p, ok, err := r.HAAdoption(context.Background(), "shop.example.com", "life", s.Receipt)
		if err != nil || !ok || p.WakeDigest != s.WakeDigest || p.Phase != "imported_pending_authority" {
			t.Fatalf("migration %+v %v %v", p, ok, err)
		}
		var pk int
		if err := r.sql.QueryRow(`SELECT pk FROM pragma_table_info('ha_departure_hosts') WHERE name='binding'`).Scan(&pk); err != nil || pk == 0 {
			t.Fatalf("binding key=%d err=%v", pk, err)
		}
		r.Close()
	}
}
