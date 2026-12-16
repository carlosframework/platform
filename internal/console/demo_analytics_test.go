package console

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

var demoStrayTestPaths = []string{
	"analytics/box-1/days/2026-11-05.json",
	"logs/box-1/2026-11-05-10/0001793872800000-257.jsonl.gz",
	"errors/box-1/2026-11-05-10/0001793872800000-257.jsonl.gz",
}

func demoStrayFixture(t *testing.T, path string) (*Server, DemoRow, string) {
	t.Helper()
	s, _ := demoJobServer(t)
	in := demoTestAdmission(t, s.cfg.Demo)
	in.Identity.Name = "plucky-coral-60"
	in.Identity.App = "tmp-demo-plucky-coral-60"
	in.Host = in.Identity.Name + "." + s.cfg.Demo.Domain
	d, err := s.store.ReserveDemo(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	return s, d, release.AppPrefix(d.AccountSqid, d.App) + path
}

func TestDemoAdmissionPurgedStrays(t *testing.T) {
	for _, path := range demoStrayTestPaths {
		t.Run(strings.SplitN(path, "/", 2)[0], func(t *testing.T) {
			for _, state := range []string{"purged", "tombstoned", "history wiped", "no history", "unpurged", "other account", "other domain", "ordinary row"} {
				t.Run(state, func(t *testing.T) {
					s, d, key := demoStrayFixture(t, path)
					if _, err := s.store.db.Exec(`DELETE FROM apps WHERE demo_id=?`, d.ID); err != nil {
						t.Fatal(err)
					}
					now := time.Now()
					if state != "unpurged" {
						if _, err := s.store.db.Exec(`UPDATE demo_apps SET state='retired',purged_at=? WHERE demo_id=?`, now.Unix(), d.ID); err != nil {
							t.Fatal(err)
						}
					}
					if state == "tombstoned" || state == "history wiped" || state == "other domain" || state == "ordinary row" {
						host := d.Host
						if state == "other domain" {
							host = d.Name + ".elsewhere.example.com"
						}
						if _, err := s.store.db.Exec(`INSERT INTO demo_host_tombstones(host,demo_id,purged_at) VALUES(?,?,?)`, host, d.ID, now.Unix()); err != nil {
							t.Fatal(err)
						}
					}
					if state == "history wiped" {
						if err := s.store.WipeDemoAbuse(t.Context(), now.Add(8*24*time.Hour)); err != nil {
							t.Fatal(err)
						}
					}
					if state == "tombstoned" || state == "no history" || state == "other domain" {
						if _, err := s.store.db.Exec(`DELETE FROM demo_apps WHERE demo_id=?`, d.ID); err != nil {
							t.Fatal(err)
						}
					}
					if state == "other account" {
						if _, err := s.store.db.Exec(`UPDATE demo_apps SET account_sqid='elsewhere' WHERE demo_id=?`, d.ID); err != nil {
							t.Fatal(err)
						}
					}
					if state == "ordinary row" {
						if _, err := s.store.CreateTemporaryAppIn(d.AccountID, d.App, "test", now, now.Add(time.Hour)); err != nil {
							t.Fatal(err)
						}
					}
					if _, err := s.cfg.Releases.Put(t.Context(), key, []byte("{}"), ""); err != nil {
						t.Fatal(err)
					}
					err := validateDemoAdmissionState(t.Context(), s.cfg, s.store)
					wantPass := state == "purged" || state == "tombstoned" || state == "history wiped" || state == "other domain"
					if wantPass && err != nil || !wantPass && (err == nil || !strings.Contains(err.Error(), "orphan objects")) {
						t.Fatalf("admission: %v, want pass=%v", err, wantPass)
					}
					if !wantPass {
						return
					}
					for _, path := range []string{"manifest.json", "analytics-other/box-1/days/2026-11-05.json", "logs-other/box-1/chunk.jsonl.gz", "errors-other/box-1/chunk.jsonl.gz"} {
						other := release.AppPrefix(d.AccountSqid, d.App) + path
						if _, err := s.cfg.Releases.Put(t.Context(), other, []byte("{}"), ""); err != nil {
							t.Fatal(err)
						}
						if err := validateDemoAdmissionState(t.Context(), s.cfg, s.store); err == nil || !strings.Contains(err.Error(), "orphan objects") {
							t.Fatalf("accepted %s: %v", path, err)
						}
						if err := s.cfg.Releases.Delete(t.Context(), other); err != nil {
							t.Fatal(err)
						}
					}
				})
			}
		})
	}
}

func TestDemoPurgeStraysAndLateFlush(t *testing.T) {
	for _, path := range demoStrayTestPaths {
		t.Run(strings.SplitN(path, "/", 2)[0], func(t *testing.T) {
			s, d, key := demoStrayFixture(t, path)
			now := time.Unix(d.CreatedAt+86400, 0)
			if _, err := s.cfg.Releases.Put(t.Context(), key, []byte("{}"), ""); err != nil {
				t.Fatal(err)
			}
			if err := s.expireDemoLocked(t.Context(), testSigninHold(s), d, now); err != nil {
				t.Fatal(err)
			}
			if _, _, err := s.cfg.Releases.Get(t.Context(), key); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("main purge left %s: %v", key, err)
			}
			if err := s.store.WipeDemoAbuse(t.Context(), now.Add(8*24*time.Hour)); err != nil {
				t.Fatal(err)
			}
			otherKeys := []string{
				release.AppPrefix(d.AccountSqid, d.App) + "manifest.json",
				"apps/" + d.AccountSqid + "/tmp-demo-bright-otter-42/" + path,
				"apps/" + d.AccountSqid + "/shop/" + path,
			}
			for _, k := range append(otherKeys, key) {
				if _, err := s.cfg.Releases.Put(t.Context(), k, []byte("{}"), ""); err != nil {
					t.Fatal(err)
				}
			}
			counted := &demoCountingListStore{Store: s.cfg.Releases}
			s.cfg.Releases = counted
			s.cfg.Demo.Enabled = false
			s.expiryPass(t.Context(), now.Add(8*24*time.Hour))
			if _, _, err := s.cfg.Releases.Get(t.Context(), key); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("late flush survived expiry sweep: %v", err)
			}
			for _, k := range otherKeys {
				if _, _, err := s.cfg.Releases.Get(t.Context(), k); err != nil {
					t.Fatalf("sweep removed unrelated key %s: %v", k, err)
				}
			}
			if n := counted.calls.Load(); n != 2 {
				t.Fatalf("hourly pass made %d LISTs; want stray scan plus existing trash scan", n)
			}
			if _, err := s.cfg.Releases.Put(t.Context(), key, []byte("{}"), ""); err != nil {
				t.Fatal(err)
			}
			s.expiryPass(t.Context(), now.Add(8*24*time.Hour+5*time.Minute))
			if counted.calls.Load() != 2 {
				t.Fatal("stray cleanup polled before the hourly sweep")
			}
			s.expiryPass(t.Context(), now.Add(8*24*time.Hour+time.Hour))
			if _, _, err := s.cfg.Releases.Get(t.Context(), key); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("next hourly sweep left %s: %v", key, err)
			}
		})
	}
}

func TestPurgedDemoAppTombstoneName(t *testing.T) {
	for _, tc := range []struct {
		host     string
		purgedAt int64
		want     bool
	}{
		{"plucky-coral-60.old.example.com", 1, true},
		{"plucky-coral-60.old.example.com", 0, false},
		{"plucky-coral-600.old.example.com", 1, false},
		{"xplucky-coral-60.old.example.com", 1, false},
		{"other.plucky-coral-60.old.example.com", 1, false},
		{"plucky-coral-60", 1, false},
	} {
		t.Run(tc.host+"/"+time.Unix(tc.purgedAt, 0).Format(time.RFC3339), func(t *testing.T) {
			s, d, _ := demoStrayFixture(t, demoStrayTestPaths[0])
			if _, err := s.store.db.Exec(`DELETE FROM demo_apps WHERE demo_id=?`, d.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := s.store.db.Exec(`INSERT INTO demo_host_tombstones(host,demo_id,purged_at) VALUES(?,?,?)`, tc.host, d.ID, tc.purgedAt); err != nil {
				t.Fatal(err)
			}
			got, err := s.store.purgedDemoApp(t.Context(), s.cfg.Demo, d.App)
			if err != nil || got != tc.want {
				t.Fatalf("purged = %v, err %v; want %v", got, err, tc.want)
			}
		})
	}
}
