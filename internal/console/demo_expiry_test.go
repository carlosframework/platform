package console

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/release"
)

func TestDemoExpiryRaces(t *testing.T) {
	s, d, j, out := demoPublishFixture(t)
	life, _ := s.store.AppLife(d.AccountID, d.App)
	if life.ExpiresAt != d.CreatedAt+86400 {
		t.Fatal("expiry drift")
	}
	now := time.Unix(life.ExpiresAt, 0)
	if err := s.store.SpendDemoUpdate(t.Context(), d.ID, now); !errors.Is(err, ErrDemoToken) {
		t.Fatalf("update at expiry: %v", err)
	}
	s.cfg.Demo.Enabled = false
	s.expiryPass(t.Context(), now)
	got, err := s.store.demoByID(t.Context(), d.ID)
	if err != nil || got.State != "retiring" || got.Generation != d.Generation+1 {
		t.Fatalf("retirement: %+v %v", got, err)
	}
	life, _ = s.store.AppLife(d.AccountID, d.App)
	if life.PurgeAfter != life.DeletedAt || life.DeletedAt != now.Unix() {
		t.Fatalf("prompt purge: %+v", life)
	}
	var hash []byte
	if err = s.store.db.QueryRow(`SELECT claim_token_hash FROM demo_apps WHERE demo_id=?`, d.ID).Scan(&hash); err != nil || len(hash) != 0 {
		t.Fatalf("token not wiped: %v", err)
	}
	if err = s.publishDemo(t.Context(), testSigninHold(s), d, j, out); err == nil {
		t.Fatal("late result published")
	}
	if ok, err := s.store.KeepApp(d.AccountID, d.App); err != nil || ok {
		t.Fatalf("keep: %v %v", ok, err)
	}
	if ok, err := s.store.SetRestoring(d.AccountID, d.App, true); err != nil || ok {
		t.Fatalf("restore: %v %v", ok, err)
	}
	req := httptest.NewRequest("GET", "/api/demo/jobs/"+j.ID, nil)
	req.RemoteAddr = "192.0.2.1:1234"
	req.SetPathValue("jobID", j.ID)
	w := httptest.NewRecorder()
	s.handleDemoStatus(w, req)
	if w.Code != 410 {
		t.Fatalf("status=%d %s", w.Code, w.Body.String())
	}
	if _, err = s.store.CreateTemporaryAppIn(d.AccountID, "tmp-shop", "test", now, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err = s.store.ExpireAppRow(d.AccountID, "tmp-shop", now); err != nil {
		t.Fatal(err)
	}
	ordinary, _ := s.store.AppLife(d.AccountID, "tmp-shop")
	if ordinary.PurgeAfter-ordinary.DeletedAt != 3*86400 {
		t.Fatalf("ordinary grace: %+v", ordinary)
	}
}

func TestDemoPurgeRecovery(t *testing.T) {
	s, d, _, _ := demoPublishFixture(t)
	life, _ := s.store.AppLife(d.AccountID, d.App)
	now := time.Unix(life.ExpiresAt, 0)
	s.expiryPass(t.Context(), now)
	r, err := s.demoRetirement(t.Context(), d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.ackDemoRetirement(t.Context(), d.Fleet+"/wrong", r.Wire); err == nil {
		t.Fatal("wrong box ack")
	}
	if err = s.ackDemoRetirement(t.Context(), d.Fleet+"/"+d.AssignedBox, r.Wire); err != nil {
		t.Fatal(err)
	}
	// A local acknowledgment alone retains the slot and initialization proof.
	s.expiryPass(t.Context(), now.Add(time.Second))
	held, _ := s.store.demoByID(t.Context(), d.ID)
	if held.PurgedAt != 0 {
		t.Fatal("slot released before initialization cleanup")
	}
	if err = s.completeDemoRetirement(t.Context(), d.Fleet+"/"+d.AssignedBox, r.Wire); err != nil {
		t.Fatal(err)
	}
	// A different marker must never authorize deletion.
	if err = s.cfg.Releases.Delete(t.Context(), release.AppTombstoneKey(d.AccountSqid, d.App)); err != nil {
		t.Fatal(err)
	}
	if err = release.TrashApp(t.Context(), s.cfg.Releases, d.AccountSqid, d.App, "test", now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	s.expiryPass(t.Context(), now.Add(time.Minute))
	after, _ := s.store.demoByID(t.Context(), d.ID)
	if after.PurgedAt != 0 {
		t.Fatal("wrong marker purged")
	}
	if err = s.cfg.Releases.Delete(t.Context(), release.AppTombstoneKey(d.AccountSqid, d.App)); err != nil {
		t.Fatal(err)
	}
	if err = release.TrashApp(t.Context(), s.cfg.Releases, d.AccountSqid, d.App, "test", now); err != nil {
		t.Fatal(err)
	}
	s.expiryPass(t.Context(), now.Add(2*time.Minute))
	after, _ = s.store.demoByID(t.Context(), d.ID)
	if after.PurgedAt == 0 {
		t.Fatal("matching purge did not finish")
	}
	var host, id string
	var at int64
	if err = s.store.db.QueryRow(`SELECT host,demo_id,purged_at FROM demo_host_tombstones WHERE host=?`, d.Host).Scan(&host, &id, &at); err != nil || id != d.ID || at == 0 {
		t.Fatalf("permanent tombstone: %v", err)
	}
	keys, err := s.cfg.Releases.List(t.Context(), release.AppPrefix(d.AccountSqid, d.App))
	if err != nil || len(keys) != 0 {
		t.Fatalf("objects remain: %v %v", keys, err)
	}
	if err = s.store.WipeDemoAbuse(t.Context(), now.Add(8*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err = s.store.demoByID(t.Context(), d.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("history retained: %v", err)
	}
	in := demoTestAdmission(t, s.cfg.Demo)
	in.AccountSqid = d.AccountSqid
	in.Identity.Name = d.Name
	in.Identity.App = d.App
	in.Host = d.Host
	if _, err = s.store.ReserveDemo(t.Context(), in); !errors.Is(err, ErrDemoNameTaken) {
		t.Fatalf("purged host handed out again: %v", err)
	}

}

func TestDemoPurgedHostNeverReused(t *testing.T) {
	st, _ := demoTestStore(t)
	cfg := demoTestConfig(t)
	in := demoTestAdmission(t, cfg)
	if _, err := st.db.Exec(`INSERT INTO demo_host_tombstones(host,demo_id,purged_at) VALUES(?,?,?)`, in.Host, "previous", time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ReserveDemo(t.Context(), in); !errors.Is(err, ErrDemoNameTaken) {
		t.Fatalf("purged host reused: %v", err)
	}
}

func TestDemoDenseTombstoneRetries(t *testing.T) {
	s, _ := demoJobServer(t)
	cfg := s.cfg.Demo
	candidates := make([]demo.Identity, 16)
	for i := range candidates {
		candidates[i] = demoTestAdmission(t, cfg).Identity
		if _, err := s.store.db.Exec(`INSERT INTO demo_host_tombstones(host,demo_id,purged_at) VALUES(?,?,1)`, candidates[i].Name+"."+cfg.Domain, candidates[i].ID); err != nil {
			t.Fatal(err)
		}
	}
	fresh := demoTestAdmission(t, cfg).Identity
	for _, exhaust := range []bool{false, true} {
		calls := 0
		gen := func() (demo.Identity, error) {
			i := calls
			calls++
			if !exhaust && i == 15 {
				return fresh, nil
			}
			return candidates[i], nil
		}
		in := demoTestAdmission(t, cfg)
		_, id, err := s.reserveFreshDemoWith(t.Context(), in, gen)
		if calls != 16 {
			t.Fatalf("tries=%d", calls)
		}
		if exhaust {
			if !errors.Is(err, ErrDemoLiveLimit) {
				t.Fatalf("exhaustion: %v", err)
			}
		} else if err != nil || id.ID != fresh.ID {
			t.Fatalf("retry: %v", err)
		}
	}
}

type demoExpiryFault struct {
	release.Store
	put, deleteKey string
	hits           int
	after          bool
	reads          bool
}

func (f *demoExpiryFault) Put(ctx context.Context, k string, b []byte, e string) (string, error) {
	if strings.HasSuffix(k, f.put) && f.put != "" {
		f.hits++
		if f.after {
			_, _ = f.Store.Put(ctx, k, b, e)
		}
		return "", errors.New("injected put")
	}
	return f.Store.Put(ctx, k, b, e)
}
func (f *demoExpiryFault) Delete(ctx context.Context, k string) error {
	if k == f.deleteKey {
		if f.after {
			_ = f.Store.Delete(ctx, k)
		}
		return errors.New("injected delete")
	}
	return f.Store.Delete(ctx, k)
}
func (f *demoExpiryFault) Get(ctx context.Context, k string) ([]byte, string, error) {
	if f.reads {
		return nil, "", errors.New("injected read")
	}
	return f.Store.Get(ctx, k)
}

func TestDemoPurgeRecoveryInterruptedWrites(t *testing.T) {
	for _, fault := range []string{"marker before", "marker after", "row", "receipt", "purge marker after", "purge marker after analytics", "purge marker after logs", "purge marker after errors", "final row"} {
		t.Run(fault, func(t *testing.T) {
			s, d, _, _ := demoPublishFixture(t)
			life, _ := s.store.AppLife(d.AccountID, d.App)
			now := time.Unix(life.ExpiresAt, 0)
			original := s.cfg.Releases
			f := &demoExpiryFault{Store: original}
			s.cfg.Releases = f
			switch fault {
			case "marker before", "marker after":
				f.put = "deleted.json"
				f.after = fault == "marker after"
			case "receipt":
				f.put = "demo-retire.json"
			case "row":
				_, err := s.store.db.Exec(`CREATE TRIGGER fail_demo_expiry BEFORE UPDATE OF deleted_at ON apps BEGIN SELECT RAISE(FAIL,'injected row'); END`)
				if err != nil {
					t.Fatal(err)
				}
			}
			s.expiryPass(t.Context(), now)
			if f.put != "" && f.hits == 0 {
				t.Fatal("injected PUT failure was not reached")
			}
			before, err := s.demoRetirement(t.Context(), d.ID)
			if err != nil {
				t.Fatal(err)
			}
			f.put = ""
			if fault == "row" {
				if _, err = s.store.db.Exec(`DROP TRIGGER fail_demo_expiry`); err != nil {
					t.Fatal(err)
				}
			}
			s.expiryPass(t.Context(), now.Add(time.Minute))
			after, err := s.demoRetirement(t.Context(), d.ID)
			if err != nil || !bytes.Equal(before.Wire, after.Wire) {
				t.Fatalf("retry changed lifetime: %v", err)
			}
			if err = s.completeDemoRetirement(t.Context(), d.Fleet+"/"+d.AssignedBox, after.Wire); err != nil {
				t.Fatal(err)
			}
			switch fault {
			case "purge marker after", "purge marker after analytics", "purge marker after logs", "purge marker after errors":
				f.deleteKey = release.AppTombstoneKey(d.AccountSqid, d.App)
				f.after = true
			case "final row":
				if _, err = s.store.db.Exec(`CREATE TRIGGER fail_demo_finish BEFORE DELETE ON apps BEGIN SELECT RAISE(FAIL,'injected row'); END`); err != nil {
					t.Fatal(err)
				}
			}
			s.expiryPass(t.Context(), now.Add(2*time.Minute))
			f.deleteKey = ""
			for _, path := range demoStrayTestPaths {
				family, _, _ := strings.Cut(path, "/")
				if fault != "purge marker after "+family {
					continue
				}
				key := release.AppPrefix(d.AccountSqid, d.App) + path
				if _, err := original.Put(t.Context(), key, []byte("{}"), ""); err != nil {
					t.Fatal(err)
				}
			}
			if fault == "final row" {
				if _, err = s.store.db.Exec(`DROP TRIGGER fail_demo_finish`); err != nil {
					t.Fatal(err)
				}
			}
			s.expiryPass(t.Context(), now.Add(3*time.Minute))
			got, err := s.store.demoByID(t.Context(), d.ID)
			if err != nil || got.PurgedAt == 0 {
				t.Fatalf("retry incomplete: %+v %v", got, err)
			}
			if keys, err := original.List(t.Context(), release.AppPrefix(d.AccountSqid, d.App)); err != nil || len(keys) != 0 {
				t.Fatalf("purge left objects: %v %v", keys, err)
			}
		})
	}
}

func TestDemoPurgeRecoveryNoEvidence(t *testing.T) {
	for _, fault := range []string{"empty", "read error"} {
		t.Run(fault, func(t *testing.T) {
			s, d, _, _ := demoPublishFixture(t)
			life, _ := s.store.AppLife(d.AccountID, d.App)
			now := time.Unix(life.ExpiresAt, 0)
			s.expiryPass(t.Context(), now)
			r, err := s.demoRetirement(t.Context(), d.ID)
			if err != nil {
				t.Fatal(err)
			}
			if err = s.completeDemoRetirement(t.Context(), d.Fleet+"/"+d.AssignedBox, r.Wire); err != nil {
				t.Fatal(err)
			}
			if fault == "empty" {
				s.cfg.Releases = release.NewDirStore(t.TempDir())
			} else {
				s.cfg.Releases = &demoExpiryFault{Store: s.cfg.Releases, reads: true}
			}
			s.expiryPass(t.Context(), now.Add(time.Minute))
			got, _ := s.store.demoByID(t.Context(), d.ID)
			if got.PurgedAt != 0 {
				t.Fatal("unproved purge completed")
			}
		})
	}
}

// TestDemoPurgeWaitsForARestore: a demo app that an operator took down is
// not purged when its lifetime ends, and is once it is restored.
func TestDemoPurgeWaitsForARestore(t *testing.T) {
	s, d, _, _ := demoPublishFixture(t)
	life, err := s.store.AppLife(d.AccountID, d.App)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(life.ExpiresAt, 0)
	id := openAct(t, s.store, OperatorAction{Kind: actionApp, AccountID: d.AccountID, Account: d.AccountSqid, App: d.App, Reason: "r", By: modOwner}, now)
	s.expiryPass(t.Context(), now)
	r, err := s.demoRetirement(t.Context(), d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.completeDemoRetirement(t.Context(), d.Fleet+"/"+d.AssignedBox, r.Wire); err != nil {
		t.Fatal(err)
	}
	purged := func(at time.Time) bool {
		t.Helper()
		s.expiryPass(t.Context(), at)
		got, err := s.store.demoByID(t.Context(), d.ID)
		if err != nil {
			t.Fatal(err)
		}
		return got.PurgedAt != 0
	}
	if purged(now.Add(time.Hour)) {
		t.Fatal("purged while taken down")
	}
	if err := s.store.UndoAction(t.Context(), id, modOwner, "r", now); err != nil {
		t.Fatal(err)
	}
	if !purged(now.Add(2 * time.Hour)) {
		t.Error("not purged after the restore")
	}
}

func TestDemoExpiryTrashRowHasNoGrace(t *testing.T) {
	st, _ := demoTestStore(t)
	in := demoTestAdmission(t, demoTestConfig(t))
	d, err := st.ReserveDemo(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	now := in.Now.Add(24 * time.Hour)
	if err = st.TrashAppRow(d.AccountID, d.App, now); err != nil {
		t.Fatal(err)
	}
	life, _ := st.AppLife(d.AccountID, d.App)
	if life.PurgeAfter != life.DeletedAt {
		t.Fatalf("demo grace=%d", life.PurgeAfter-life.DeletedAt)
	}
}

type demoSerialStore struct {
	release.Store
	serials int
}

func (s *demoSerialStore) Put(ctx context.Context, key string, body []byte, tag string) (string, error) {
	if key == "control/serial" {
		s.serials++
	}
	return s.Store.Put(ctx, key, body, tag)
}
func TestDemoWaitingRetirementSerial(t *testing.T) {
	s, d, _, _ := demoPublishFixture(t)
	counted := &demoSerialStore{Store: s.cfg.Releases}
	s.cfg.Releases = counted
	life, _ := s.store.AppLife(d.AccountID, d.App)
	now := time.Unix(life.ExpiresAt, 0)
	for i := range 5 {
		s.expiryPass(t.Context(), now.Add(time.Duration(i)*5*time.Minute))
	}
	if counted.serials != 1 {
		t.Fatalf("offline box: serial writes=%d, want 1", counted.serials)
	}
	r, err := s.demoRetirement(t.Context(), d.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ackDemoRetirement(t.Context(), d.Fleet+"/"+d.AssignedBox, r.Wire); err != nil {
		t.Fatal(err)
	}
	if err := s.completeDemoRetirement(t.Context(), d.Fleet+"/"+d.AssignedBox, r.Wire); err != nil {
		t.Fatal(err)
	}
	s.expiryPass(t.Context(), now.Add(time.Hour))
	got, err := s.store.demoByID(t.Context(), d.ID)
	if err != nil || got.PurgedAt == 0 {
		t.Fatalf("not purged: %+v %v", got, err)
	}
	if counted.serials != 2 {
		t.Fatalf("after purge: serial writes=%d, want 2", counted.serials)
	}
	s.expiryPass(t.Context(), now.Add(2*time.Hour))
	if counted.serials != 2 {
		t.Fatal("purged demo bumped again")
	}
}
