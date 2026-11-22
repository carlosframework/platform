package console

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
)

func demoTestConfig(t *testing.T) demo.Config {
	t.Helper()
	env := map[string]string{"CARLOS_DEMO_EDGE_PROTECTIONS": "1", "CARLOS_DEMO_APPS": "1", "CARLOS_DEMO_ACCOUNT": "shop", "CARLOS_DEMO_FLEET": "demo", "CARLOS_DEMO_DOMAIN": "demo.example.com"}
	cfg, err := demo.LoadConfig(func(k string) string { return env[k] })
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}
func demoTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "demo.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if _, err := st.db.Exec(`UPDATE demo_serving SET enabled=1`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.EnsureAccount(42, "shop", "shop", time.Now()); err != nil {
		t.Fatal(err)
	}
	return st, path
}
func demoTestAdmission(t *testing.T, cfg demo.Config) DemoAdmission {
	t.Helper()
	id, err := demo.NewIdentity(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	code, err := randomToken()
	if err != nil {
		t.Fatal(err)
	}
	return DemoAdmission{Identity: id, ClaimCode: code, AccountID: 42, AccountSqid: "shop", Host: id.Name + "." + cfg.Domain, Fleet: cfg.Fleet, IP: "192.0.2.1", Now: time.Now(), Config: cfg, SourceSHA256: sha256.Sum256([]byte("archive")), Client: strings.Repeat("x", 120)}
}
func TestDemoAdmissionDurableAndAtomic(t *testing.T) {
	t.Run("ceiling", func(t *testing.T) {
		st, path := demoTestStore(t)
		other, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer other.Close()
		cfg := demoTestConfig(t)
		var accepted atomic.Int32
		var wg sync.WaitGroup
		for i := 0; i < 40; i++ {
			in := demoTestAdmission(t, cfg)
			db := st
			if i%2 != 0 {
				db = other
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := db.ReserveDemo(t.Context(), in)
				if err == nil {
					accepted.Add(1)
				} else if !errors.Is(err, ErrDemoLiveLimit) {
					t.Errorf("reserve: %v", err)
				}
			}()
		}
		wg.Wait()
		if accepted.Load() != 20 {
			t.Fatalf("acceptedConcurrentCreates=%d", accepted.Load())
		}
		var apps, demos int
		st.db.QueryRow(`SELECT count(*) FROM apps WHERE demo_id != ''`).Scan(&apps)
		st.db.QueryRow(`SELECT count(*) FROM demo_apps`).Scan(&demos)
		if apps != 20 || demos != 20 {
			t.Fatalf("ceiling evicted/leaked rows: apps=%d demos=%d", apps, demos)
		}
	})
	t.Run("rolling durable attempts", func(t *testing.T) {
		st, path := demoTestStore(t)
		cfg := demoTestConfig(t)
		now := time.Now()
		for i := 0; i < 30; i++ {
			if err := st.SpendDemoCreate(t.Context(), "::ffff:192.0.2.1", now, cfg); err != nil {
				t.Fatal(err)
			}
		}
		if err := st.SpendDemoCreate(t.Context(), "192.0.2.1", now, cfg); !errors.Is(err, ErrDemoCreateLimit) {
			t.Fatalf("IP31: %v", err)
		}
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
		st, err := Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		if err := st.SpendDemoCreate(t.Context(), "192.0.2.1", now, cfg); !errors.Is(err, ErrDemoCreateLimit) {
			t.Fatalf("restart reset IP budget: %v", err)
		}
		for i := 0; i < 70; i++ {
			if err := st.SpendDemoCreate(t.Context(), fmt.Sprintf("198.51.100.%d", i+1), now, cfg); err != nil {
				t.Fatal(err)
			}
		}
		if err := st.SpendDemoCreate(t.Context(), "203.0.113.1", now, cfg); !errors.Is(err, ErrDemoCreateLimit) {
			t.Fatalf("global101: %v", err)
		}
		var count int
		st.db.QueryRow(`SELECT count(*) FROM demo_admissions`).Scan(&count)
		if count != 100 {
			t.Fatalf("refusal spent row: %d", count)
		}
		if err := st.SpendDemoCreate(t.Context(), "192.0.2.1", now.Add(24*time.Hour), cfg); err != nil {
			t.Fatal(err)
		}
		st.db.QueryRow(`SELECT count(*) FROM demo_admissions`).Scan(&count)
		if count != 1 {
			t.Fatalf("prune: %d", count)
		}
	})
	t.Run("rollback", func(t *testing.T) {
		st, _ := demoTestStore(t)
		in := demoTestAdmission(t, demoTestConfig(t))
		if _, err := st.db.Exec(`CREATE TRIGGER refuse_demo BEFORE INSERT ON demo_apps BEGIN SELECT RAISE(ABORT, 'injected'); END`); err != nil {
			t.Fatal(err)
		}
		if _, err := st.ReserveDemo(t.Context(), in); err == nil {
			t.Fatal("injected failure accepted")
		}
		life, err := st.AppLife(in.AccountID, in.Identity.App)
		if err != nil || life != nil {
			t.Fatalf("partial app: %+v %v", life, err)
		}
	})
}
func TestDemoIdentityStored(t *testing.T) {
	st, _ := demoTestStore(t)
	in := demoTestAdmission(t, demoTestConfig(t))
	row, err := st.ReserveDemo(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := base64.RawURLEncoding.DecodeString(in.Identity.Token)
	hash := sha256.Sum256(raw)
	var stored []byte
	st.db.QueryRow(`SELECT claim_token_hash FROM demo_apps WHERE demo_id=?`, row.ID).Scan(&stored)
	if string(stored) != string(hash[:]) || string(stored) == in.Identity.Token {
		t.Fatal("persistedToken != SHA256(rawToken)")
	}
	got, err := st.LookupDemoUpdate(t.Context(), in.Identity.Token)
	if err != nil || got.ID != row.ID {
		t.Fatalf("lookup: %+v %v", got, err)
	}
	life, err := st.AppLife(42, row.App)
	if err != nil || life == nil || life.DemoID != row.ID || life.Lifetime == "" || life.ExpiresAt != in.Now.Add(24*time.Hour).Unix() {
		t.Fatalf("life: %+v %v", life, err)
	}
	if row.CreatingIP != "192.0.2.1" || len(row.Client) != 100 || row.SourceSHA256 != in.SourceSHA256 {
		t.Fatalf("abuse metadata: %+v", row)
	}
	if temporaryAppCap != 20 || cliTemporaryCreateBurst != 50 {
		t.Fatal("ordinary temporary bounds changed")
	}
}
func TestDemoUpdateAuthorityStore(t *testing.T) {
	st, _ := demoTestStore(t)
	in := demoTestAdmission(t, demoTestConfig(t))
	row, err := st.ReserveDemo(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 60; i++ {
		if err := st.SpendDemoUpdate(t.Context(), row.ID, in.Now); err != nil {
			t.Fatalf("update %d: %v", i, err)
		}
	}
	if err := st.SpendDemoUpdate(t.Context(), row.ID, in.Now); !errors.Is(err, ErrDemoUpdateLimit) {
		t.Fatalf("update61: %v", err)
	}
	life, _ := st.AppLife(42, row.App)
	if life.ExpiresAt != in.Now.Add(24*time.Hour).Unix() {
		t.Fatal("update extended expiry")
	}
	if _, err := st.LookupDemoUpdate(t.Context(), "bad"); !errors.Is(err, ErrDemoToken) {
		t.Fatalf("invalid token: %v", err)
	}
	if _, err := st.db.Exec(`UPDATE demo_apps SET update_attempts=0, active_job_id='job' WHERE demo_id=?`, row.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.SpendDemoUpdate(t.Context(), row.ID, in.Now); !errors.Is(err, ErrDemoBusy) {
		t.Fatalf("active job: %v", err)
	}
	srv := &Server{store: st, cfg: Config{Demo: in.Config}}
	called := false
	if err := srv.withDemoLocked(context.Background(), row.ID, func(got DemoRow, l AppLife) error {
		called = true
		if got.ID != row.ID || l.DemoID != row.ID {
			t.Fatal("wrong identity")
		}
		return nil
	}); err != nil || !called {
		t.Fatalf("lock callback: %v", err)
	}
	st.db.Exec(`UPDATE apps SET expires_at=? WHERE demo_id=?`, time.Now().Add(-time.Second).Unix(), row.ID)
	if _, err := st.LookupDemoUpdate(t.Context(), in.Identity.Token); !errors.Is(err, ErrDemoToken) {
		t.Fatalf("expired token: %v", err)
	}
}

func TestDemoAdmissionRetention(t *testing.T) {
	st, _ := demoTestStore(t)
	in := demoTestAdmission(t, demoTestConfig(t))
	row, err := st.ReserveDemo(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Truncate(time.Second)
	if err := st.WipeDemoAbuse(t.Context(), now.Add(30*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	got, _ := st.demoByID(t.Context(), row.ID)
	if got.CreatingIP == "" {
		t.Fatal("metadata removed before purge")
	}
	if _, err := st.db.Exec(`UPDATE demo_apps SET state='retired',purged_at=?,host=NULL WHERE demo_id=?`, now.Unix(), row.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.db.Exec(`DELETE FROM apps WHERE demo_id=?`, row.ID); err != nil {
		t.Fatal(err)
	}
	if err := st.WipeDemoAbuse(t.Context(), now.Add(7*24*time.Hour-time.Second)); err != nil {
		t.Fatal(err)
	}
	got, _ = st.demoByID(t.Context(), row.ID)
	if got.CreatingIP == "" {
		t.Fatal("metadata removed too soon")
	}
	// Cleanup must run even with demo admission disabled and no app rows left.
	srv := &Server{store: st}
	srv.expiryPass(t.Context(), now.Add(7*24*time.Hour))
	got, err = st.demoByID(t.Context(), row.ID)
	if err != nil || got.CreatingIP != "" || got.Client != "" || got.SourceSHA256 != ([32]byte{}) {
		t.Fatalf("retention: %+v %v", got, err)
	}
}

func TestDemoCreateIPv6SubnetBudget(t *testing.T) {
	st, path := demoTestStore(t)
	cfg := demoTestConfig(t)
	now := time.Now()
	for i := range cfg.CreatePerIPDay {
		if err := st.SpendDemoCreate(t.Context(), fmt.Sprintf("2001:db8::%x", i), now, cfg); err != nil {
			t.Fatal(err)
		}
	}
	other, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := other.SpendDemoCreate(t.Context(), "2001:db8::ffff", now, cfg); !errors.Is(err, ErrDemoCreateLimit) {
		t.Errorf("same /64 after reopen: %v", err)
	}
	for _, ip := range []string{"2001:db8:0:1::1", "192.0.2.1", "192.0.2.2"} {
		if err := other.SpendDemoCreate(t.Context(), ip, now, cfg); err != nil {
			t.Fatalf("independent address %s: %v", ip, err)
		}
	}
	var n int
	if err := st.db.QueryRow(`SELECT count(*) FROM demo_admissions`).Scan(&n); err != nil || n != cfg.CreatePerIPDay+3 {
		t.Fatalf("refused attempt spent budget: %d %v", n, err)
	}
	in := demoTestAdmission(t, cfg)
	in.IP = "2001:db8::abcd"
	row, err := st.ReserveDemo(t.Context(), in)
	if err != nil || row.CreatingIP != in.IP {
		t.Fatalf("raw abuse IP lost: %q %v", row.CreatingIP, err)
	}
}

func TestDemoLockedDeletedWhileWaiting(t *testing.T) {
	st, _ := demoTestStore(t)
	in := demoTestAdmission(t, demoTestConfig(t))
	row, err := st.ReserveDemo(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	srv := &Server{store: st}
	// The existing lock observer runs after the first lookup and before acquiring
	// the mutex. Delete there to deterministically exercise the second lookup.
	hook := func(kind, key, event string) {
		if kind == "app" && key == row.AccountSqid+"/"+row.App && event == lockWaiting {
			if _, err := st.db.Exec(`DELETE FROM demo_apps WHERE demo_id=?`, row.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	lifetimeLockHook.Store(&hook)
	defer lifetimeLockHook.Store(nil)
	called := false
	err = srv.withDemoLocked(t.Context(), row.ID, func(DemoRow, AppLife) error { called = true; return nil })
	if !errors.Is(err, ErrDemoToken) || called {
		t.Fatalf("deleted credential: err=%v callback=%v", err, called)
	}
	w := newDemoRecorder()
	demoError(w, err)
	if w.Code != 401 {
		t.Fatalf("deleted credential status=%d", w.Code)
	}
}

func TestDemoCreateBudgetPrecheckReadOnly(t *testing.T) {
	st, _ := demoTestStore(t)
	cfg := demoTestConfig(t)
	cfg.CreatePerIPDay = 1
	now := time.Now()
	if err := st.SpendDemoCreate(t.Context(), "::ffff:192.0.2.1", now, cfg); err != nil {
		t.Fatal(err)
	}
	if err := st.CheckDemoCreateBudget(t.Context(), "192.0.2.1", now.Add(24*time.Hour-time.Nanosecond), cfg); !errors.Is(err, ErrDemoCreateLimit) {
		t.Fatalf("before rolling cutoff: %v", err)
	}
	if err := st.CheckDemoCreateBudget(t.Context(), "192.0.2.1", now.Add(24*time.Hour), cfg); err != nil {
		t.Fatalf("at rolling cutoff: %v", err)
	}
	var count int
	if err := st.db.QueryRow(`SELECT count(*) FROM demo_admissions`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("precheck changed rows: count=%d err=%v", count, err)
	}
	if _, err := st.db.Exec(`DELETE FROM demo_settings`); err != nil {
		t.Fatal(err)
	}
	if err := st.CheckDemoCreateBudget(t.Context(), "192.0.2.1", now.Add(24*time.Hour), cfg); err == nil {
		t.Fatal("missing salt admitted")
	}
}
