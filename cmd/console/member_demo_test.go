package main_test

import (
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/registry"
)

func TestMemberDemoHoldingLastOwner(t *testing.T) {
	bin := buildConsole(t)
	for _, tc := range []struct {
		name, enabled, domain, fleetOwner, target, address, want string
		extraMember, extraOwner, liveTokens, ownToken            bool
	}{
		{name: "prepare before admission", fleetOwner: "shop", want: "has no members"},
		{name: "admission enabled", enabled: "1", fleetOwner: "shop", want: "has no members"},
		{name: "invalid switch", enabled: "yes", fleetOwner: "shop", want: "CARLOS_DEMO_APPS"},
		{name: "invalid disabled config", domain: "bad", fleetOwner: "shop", want: "CARLOS_DEMO_DOMAIN"},
		{name: "missing fleet", want: "does not own demo fleet"},
		{name: "another accounts fleet", fleetOwner: "other", want: "does not own demo fleet"},
		{name: "different account", fleetOwner: "shop", target: "other", want: "last owner"},
		{name: "different account invalid config", enabled: "bad", target: "other", want: "last owner"},
		{name: "not a member", fleetOwner: "shop", address: "absent@keymail.dev", want: "not a member"},
		{name: "members remain", fleetOwner: "shop", extraMember: true, want: "removed"},
		{name: "live tokens", fleetOwner: "shop", liveTokens: true, want: "console: cannot remove the last owner while CLI or service tokens remain unrevoked. revoke them first through the account's service pages (including expired tokens):"},
		{name: "live tokens with member remaining", fleetOwner: "shop", extraMember: true, liveTokens: true, want: "console: cannot remove the last owner while CLI or service tokens remain unrevoked. revoke them first through the account's service pages (including expired tokens):"},
		{name: "another owner can revoke", fleetOwner: "shop", extraOwner: true, liveTokens: true, want: "removed"},
		// The removed member's own credentials end with the membership
		// (security hunt H4-M1, review round 2), as on any other account.
		{name: "removed owner's credentials end", fleetOwner: "shop", extraOwner: true, ownToken: true, want: "removed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			dbPath, regPath := filepath.Join(dir, "console.db"), filepath.Join(dir, "registry.db")
			st, err := console.Open(dbPath)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			now := time.Now()
			for id, sqid := range map[int64]string{42: "shop", 43: "other"} {
				if err := st.CreateAccount(id, sqid, sqid, "owner@keymail.dev", now); err != nil {
					t.Fatal(err)
				}
			}
			if tc.extraMember {
				if err := st.AddMember(42, "member@keymail.dev", console.RoleMember, now); err != nil {
					t.Fatal(err)
				}
			}
			if tc.extraOwner {
				if err := st.AddMember(42, "second@keymail.dev", console.RoleOwner, now); err != nil {
					t.Fatal(err)
				}
			}
			// Tokens minted by someone else must be reported too. No implicit revocation.
			// A mint re-reads its minter's membership (security hunt H4-M1), so the
			// minter is a member for the mint only.
			if err := st.AddMember(42, "another@keymail.dev", console.RoleMember, now); err != nil {
				t.Fatal(err)
			}
			secret, err := st.NewAppToken(42, "example", "another@keymail.dev", "demo credential", now)
			if err != nil {
				t.Fatal(err)
			}
			// The membership row goes by hand: RemoveMember would revoke the
			// token, and this case is about tokens that outlive their minter.
			raw, err := sql.Open("sqlite", dbPath)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := raw.Exec(`DELETE FROM memberships WHERE account_id = 42 AND address = 'another@keymail.dev'`); err != nil {
				t.Fatal(err)
			}
			raw.Close()
			toks, err := st.CLITokens("another@keymail.dev")
			if err != nil || len(toks) != 1 {
				t.Fatalf("tokens: %v %v", toks, err)
			}
			if !tc.liveTokens {
				if err := st.RevokeAccountToken(42, toks[0].ID, now); err != nil {
					t.Fatal(err)
				}
			}
			var own string
			if tc.ownToken {
				if own, err = st.NewAppToken(42, "example", "owner@keymail.dev", "owner's credential", now); err != nil {
					t.Fatal(err)
				}
			}
			reg, err := registry.Open(regPath)
			if err != nil {
				t.Fatal(err)
			}
			if tc.fleetOwner != "" {
				if err := reg.UpsertFleet(registry.Fleet{Name: "demo", Account: tc.fleetOwner, Bucket: "local"}); err != nil {
					t.Fatal(err)
				}
			}
			reg.Close()
			domain := tc.domain
			if domain == "" {
				domain = "demo.example.com"
			}
			target := tc.target
			if target == "" {
				target = "shop"
			}
			address := tc.address
			if address == "" {
				address = "owner@keymail.dev"
			}
			run := runner(t, bin, "CONSOLE_DB="+dbPath, "CARLOS_REGISTRY="+regPath,
				"CARLOS_DEPLOYMENT_BUCKET=", "CARLOS_DEPLOYMENT_DIR=", "CARLOS_HOST_CLAIM=",
				"CARLOS_PLAN_CATALOG=", "CARLOS_DEMO_ACCOUNT=shop", "CARLOS_DEMO_FLEET=demo",
				"CARLOS_DEMO_DOMAIN="+domain, "CARLOS_DEMO_APPS="+tc.enabled,
				"CARLOS_DEMO_BUILD_WORKER=", "CARLOS_DEMO_BUILD_CONCURRENCY=",
				"CARLOS_DEMO_CREATE_PER_IP_DAY=", "CARLOS_DEMO_CREATE_GLOBAL_DAY=", "CARLOS_DEMO_MAX_LIVE=")
			out, err := run("member", "-remove", address, target)
			success := tc.want == "has no members" || tc.want == "removed"
			if (err == nil) != success || !strings.Contains(out, tc.want) {
				t.Fatalf("remove: %v\n%s\nwant success=%v and %q", err, out, success, tc.want)
			}
			id := int64(42)
			if target == "other" {
				id = 43
			}
			role, err := st.Role(id, "owner@keymail.dev")
			if err != nil || (role == "") != success {
				t.Fatalf("owner role=%q err=%v", role, err)
			}
			if !success && tc.liveTokens {
				for _, want := range []string{toks[0].ID, "demo credential", "another@keymail.dev", "revoke"} {
					if !strings.Contains(out, want) {
						t.Errorf("output missing %q: %s", want, out)
					}
				}
				if strings.Contains(out, secret) {
					t.Fatal("printed token secret")
				}
			}
			if (tc.extraMember || tc.extraOwner || !success) && strings.Contains(out, "has no members") {
				t.Fatalf("false empty report: %s", out)
			}
			if tc.ownToken {
				if _, ok := st.CLIPrincipal(own, time.Now()); ok {
					t.Fatal("the removed owner's instance token still resolves")
				}
			}
			after, err := st.CLITokens("another@keymail.dev")
			if err != nil || (tc.liveTokens && (len(after) != 1 || after[0].ID != toks[0].ID)) || (!tc.liveTokens && len(after) != 0) {
				t.Fatalf("tokens changed: %v %v", after, err)
			}
		})
	}
}
