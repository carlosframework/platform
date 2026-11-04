package console

import (
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/registry"
)

func TestDemoHoldingLastOwnerHTTPStillRefused(t *testing.T) {
	fx, c, csrf := memberFixture(t)
	if err := fx.st.CreateAccount(42, "shop", "Demo", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	cfg := demoTestConfig(t)
	cfg.Enabled = false
	fx.srv.cfg.Demo = cfg
	t.Setenv("CARLOS_DEMO_ACCOUNT", cfg.Account)
	t.Setenv("CARLOS_DEMO_FLEET", cfg.Fleet)
	t.Setenv("CARLOS_DEMO_DOMAIN", cfg.Domain)
	reg, err := registry.Open(fx.srv.cfg.Registry)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.UpsertFleet(registry.Fleet{Name: cfg.Fleet, Account: cfg.Account, Bucket: "local"}); err != nil {
		t.Fatal(err)
	}
	reg.Close()
	status, loc, _ := postGated(t, fx, c, fx.ts.URL+"/a/shop/members/remove", url.Values{"csrf": {csrf}, "address": {"paul@keymail.dev"}})
	if status != http.StatusSeeOther {
		t.Fatalf("status=%d", status)
	}
	_, _, body := get(t, c, fx.ts.URL+loc)
	if !strings.Contains(body, "last owner") {
		t.Fatalf("missing last-owner refusal: %s", body)
	}
	if role, err := fx.st.Role(42, "paul@keymail.dev"); err != nil || role != RoleOwner {
		t.Fatalf("role=%q err=%v", role, err)
	}
}

func TestDemoHoldingMemberWriteRechecksAndRollsBack(t *testing.T) {
	for _, tc := range []struct {
		name                string
		edit                func(*demo.Config)
		moveFleet, rollback bool
		want                string
	}{
		{name: "different account", edit: func(c *demo.Config) { c.Account = "other" }, want: "not the configured"},
		{name: "invalid config", edit: func(c *demo.Config) { c.Domain = "bad" }, want: "CARLOS_DEMO_DOMAIN"},
		{name: "fleet changed after write constructed", moveFleet: true, want: "does not own demo fleet"},
		{name: "later transaction failure", rollback: true, want: "later failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, _ := demoTestStore(t)
			if err := st.AddMember(42, "owner@keymail.dev", RoleOwner, time.Now()); err != nil {
				t.Fatal(err)
			}
			cfg := demoTestConfig(t)
			cfg.Enabled = false
			path := filepath.Join(t.TempDir(), "registry.db")
			reg, err := registry.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer reg.Close()
			fleet := registry.Fleet{Name: cfg.Fleet, Account: cfg.Account, Bucket: "local"}
			if err := reg.UpsertFleet(fleet); err != nil {
				t.Fatal(err)
			}
			if _, err := st.db.Exec(`ATTACH DATABASE ? AS demo_holding_registry`, path); err != nil {
				t.Fatal(err)
			}
			if tc.edit != nil {
				tc.edit(&cfg)
			}
			write := removeDemoHoldingMemberWrite(42, "owner@keymail.dev", cfg)
			if tc.moveFleet {
				fleet.Account = "other"
				if err := reg.UpsertFleet(fleet); err != nil {
					t.Fatal(err)
				}
			}
			_, err = st.MembershipTransition(42, nil, nil, func(tx *sql.Tx) error {
				if err := write(tx); err != nil {
					return err
				}
				if tc.rollback {
					return errors.New("later failure")
				}
				return nil
			}, time.Now())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err=%v want %q", err, tc.want)
			}
			if role, err := st.Role(42, "owner@keymail.dev"); err != nil || role != RoleOwner {
				t.Fatalf("role=%q err=%v", role, err)
			}
		})
	}
}

func TestDemoHoldingMemberRemovalDetachesRegistry(t *testing.T) {
	st, _ := demoTestStore(t)
	cfg := demoTestConfig(t)
	cfg.Enabled = false
	path := filepath.Join(t.TempDir(), "registry.db")
	reg, err := registry.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.UpsertFleet(registry.Fleet{Name: cfg.Fleet, Account: cfg.Account, Bucket: "local"}); err != nil {
		t.Fatal(err)
	}
	reg.Close()
	for _, address := range []string{"first@keymail.dev", "second@keymail.dev"} {
		if err := st.AddMember(42, address, RoleOwner, time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := st.RemoveDemoHoldingMember(42, address, cfg, path, nil, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	// Refusal detaches too, and a missing registry is never created.
	missing := filepath.Join(t.TempDir(), "missing.db")
	if err := st.RemoveDemoHoldingMember(42, "absent@keymail.dev", cfg, missing, nil, time.Now()); err == nil {
		t.Fatal("missing registry accepted")
	}
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("missing registry was created: %v", err)
	}
	for i := 0; i < 2; i++ {
		err := st.RemoveDemoHoldingMember(42, "absent@keymail.dev", cfg, path, nil, time.Now())
		if err == nil || !strings.Contains(err.Error(), "not a member") {
			t.Fatalf("repeat refusal: %v", err)
		}
	}
}

func TestDemoHoldingAccountCLITokensMatchAdmission(t *testing.T) {
	st, _ := demoTestStore(t)
	// Include expired and unknown-kind rows: admission counts every unrevoked
	// credential on the account. Neither the minter nor kind narrows that set.
	for _, tok := range []struct {
		id      string
		account int
		revoked int
	}{
		{"live", 42, 0}, {"revoked", 42, 1}, {"other-account", 43, 0},
	} {
		_, err := st.db.Exec(`INSERT INTO cli_tokens(token_hash,address,label,created_at,expires_at,account_id,kind,revoked_at) VALUES(?, 'another@keymail.dev','test',1,2,?,'future-kind',?)`, tok.id, tok.account, tok.revoked)
		if err != nil {
			t.Fatal(err)
		}
	}
	tokens, err := st.AccountCLITokens(42)
	if err != nil || len(tokens) != 1 || tokens[0].ID != "live" {
		t.Fatalf("tokens=%v err=%v", tokens, err)
	}
}

func TestDemoHoldingOpsAccountRefused(t *testing.T) {
	for _, entry := range []string{"public method", "transaction callback"} {
		t.Run(entry, func(t *testing.T) {
			st, _ := demoTestStore(t)
			now := time.Now()
			if err := st.CreateAccount(OpsAccountID, "ops", "Operators", "owner@keymail.dev", now); err != nil {
				t.Fatal(err)
			}
			cfg := demoTestConfig(t)
			cfg.Account = "ops"
			path := filepath.Join(t.TempDir(), "registry.db")
			reg, err := registry.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := reg.UpsertFleet(registry.Fleet{Name: cfg.Fleet, Account: cfg.Account, Bucket: "local"}); err != nil {
				t.Fatal(err)
			}
			reg.Close()
			want := "the ops account cannot be a demo holding account"
			if entry == "public method" {
				// An unreadable registry distinguishes the early check from the
				// callback check. Removing the early check must fail this case.
				err = st.RemoveDemoHoldingMember(OpsAccountID, "owner@keymail.dev", cfg, filepath.Join(path, "missing.db"), nil, now)
			} else {
				if _, err := st.db.Exec(`ATTACH DATABASE ? AS demo_holding_registry`, path); err != nil {
					t.Fatal(err)
				}
				_, err = st.MembershipTransition(OpsAccountID, nil, nil, removeDemoHoldingMemberWrite(OpsAccountID, "owner@keymail.dev", cfg), now)
				want = "not the configured demo holding account"
			}
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("err=%v want %q", err, want)
			}
			if role, err := st.Role(OpsAccountID, "owner@keymail.dev"); err != nil || role != RoleOwner {
				t.Fatalf("role=%q err=%v", role, err)
			}
		})
	}
}

func TestDemoHoldingLastOwnerTokens(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		account    int64
		expired    bool
		revoked    bool
		wantRefuse bool
	}{
		{name: "app token", kind: "app", account: 42, wantRefuse: true},
		{name: "service token", kind: "service", account: 42, wantRefuse: true},
		{name: "expired token", kind: "service", account: 42, expired: true, wantRefuse: true},
		{name: "unknown kind", kind: "future-kind", account: 42, wantRefuse: true},
		{name: "revoked token", kind: "service", account: 42, revoked: true},
		{name: "another account", kind: "service", account: 43},
		{name: "personal token", kind: "terminal", account: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, _ := demoTestStore(t)
			now := time.Now()
			if err := st.AddMember(42, "owner@keymail.dev", RoleOwner, now); err != nil {
				t.Fatal(err)
			}
			cfg := demoTestConfig(t)
			path := filepath.Join(t.TempDir(), "registry.db")
			reg, err := registry.Open(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := reg.UpsertFleet(registry.Fleet{Name: cfg.Fleet, Account: cfg.Account, Bucket: "local"}); err != nil {
				t.Fatal(err)
			}
			reg.Close()
			expires, revoked := now.Add(time.Hour).Unix(), int64(0)
			if tc.expired {
				expires = now.Add(-time.Hour).Unix()
			}
			if tc.revoked {
				revoked = now.Unix()
			}
			// Construct the write before minting credentials to catch a check
			// that moves outside the membership transaction.
			write := removeDemoHoldingMemberWrite(42, "owner@keymail.dev", cfg)
			for _, id := range []string{"first-token-id", "second-token-id"} {
				_, err := st.db.Exec(`INSERT INTO cli_tokens(token_hash,address,label,name,created_at,expires_at,account_id,kind,revoked_at)
VALUES(?, 'another@keymail.dev', 'deploy label', ?, ?, ?, ?, ?, ?)`, id, "deploy name "+id, now.Unix(), expires, tc.account, tc.kind, revoked)
				if err != nil {
					t.Fatal(err)
				}
			}
			if _, err := st.db.Exec(`ATTACH DATABASE ? AS demo_holding_registry`, path); err != nil {
				t.Fatal(err)
			}
			_, err = st.MembershipTransition(42, nil, nil, write, now)
			if (err != nil) != tc.wantRefuse {
				t.Fatalf("err=%v want refusal=%v", err, tc.wantRefuse)
			}
			if tc.wantRefuse {
				for _, want := range []string{"first-token-id", "second-token-id", "deploy label", "deploy name", "another@keymail.dev", "console: cannot remove the last owner while CLI or service tokens remain unrevoked. revoke them first through the account's service pages (including expired tokens):"} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("refusal missing %q: %v", want, err)
					}
				}
			}
			role, err := st.Role(42, "owner@keymail.dev")
			if err != nil || (role == RoleOwner) != tc.wantRefuse {
				t.Fatalf("owner role=%q err=%v", role, err)
			}
			var count int
			if err := st.db.QueryRow(`SELECT COUNT(*) FROM cli_tokens WHERE revoked_at = ?`, revoked).Scan(&count); err != nil || count != 2 {
				t.Fatalf("tokens changed: count=%d err=%v", count, err)
			}
			if _, err := st.db.Exec(`DETACH DATABASE demo_holding_registry`); err != nil {
				t.Fatal(err)
			}
			if tc.wantRefuse {
				for _, id := range []string{"first-token-id", "second-token-id"} {
					if err := st.RevokeAccountToken(42, id, now); err != nil {
						t.Fatal(err)
					}
				}
				if err := st.RemoveDemoHoldingMember(42, "owner@keymail.dev", cfg, path, nil, now); err != nil {
					t.Fatalf("remove after revocation: %v", err)
				}
				if role, err := st.Role(42, "owner@keymail.dev"); err != nil || role != "" {
					t.Fatalf("owner remains after revocation: role=%q err=%v", role, err)
				}
			}
		})
	}
}
