package console

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/svcrole"
)

func platformGrantURL(fx *consoleFixture, sqid string) string {
	return fx.ts.URL + "/api/cli/accounts/" + sqid + "/platform"
}

// platformPut is the grant door's PUT, its reply decoded.
func platformPut(t *testing.T, fx *consoleFixture, sqid string, body any, bearer string) (int, map[string]any) {
	t.Helper()
	status, raw := putRaw(t, platformGrantURL(fx, sqid), body, bearer)
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("PUT %s = %d %q: %v", sqid, status, raw, err)
	}
	return status, out
}

func platformRevoke(t *testing.T, fx *consoleFixture, sqid string, body any, bearer string) (int, map[string]any) {
	t.Helper()
	return postJSON(t, platformGrantURL(fx, sqid)+"/revoke", body, bearer)
}

// wantPlatformError fails unless the reply is status with the copy row's
// text as its error.
func wantPlatformError(t *testing.T, what string, status int, out map[string]any, wantStatus int, id string) {
	t.Helper()
	if status != wantStatus || out["error"] != platformCopy[id] {
		t.Errorf("%s = %d %v, want %d %q", what, status, out, wantStatus, platformCopy[id])
	}
}

// platformAudit is the account's audit rows for action, newest first.
func platformAudit(t *testing.T, fx *consoleFixture, accountID int64, action string) []Event {
	t.Helper()
	events, err := fx.st.Events(accountID, accountAuditSubject, 50)
	if err != nil {
		t.Fatal(err)
	}
	var out []Event
	for _, e := range events {
		if e.Action == action {
			out = append(out, e)
		}
	}
	return out
}

func wantNoGrant(t *testing.T, fx *consoleFixture, accountID int64) {
	t.Helper()
	if g, err := fx.st.PlatformGrant(context.Background(), accountID); err != nil || g != nil {
		t.Fatalf("grant %+v %v, want none", g, err)
	}
}

func TestPlatformGrantDoorIsOperatorOnly(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	acct := planAccount(t, fx, 501)
	token := cliToken(t, fx, "owner"+acct.Sqid+"@example.com", "code-platform-owner")
	grant := map[string]any{"max_customers": 50, "plans": []string{"free"}, "default_plan": "free", "reason": "r"}
	for _, try := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "", nil},
		{http.MethodPut, "", grant},
		{http.MethodPost, "/revoke", map[string]any{"reason": "r"}},
	} {
		var status int
		var out string
		u := platformGrantURL(fx, acct.Sqid) + try.path
		switch try.method {
		case http.MethodGet:
			status, out = getRaw(t, u, token)
		case http.MethodPut:
			status, out = putRaw(t, u, try.body, token)
		default:
			status, out = postRaw(t, u, try.body, token)
		}
		if status != http.StatusNotFound || out != "404 page not found\n" {
			t.Errorf("%s %s by the account's owner = %d %q, want the stdlib 404", try.method, try.path, status, out)
		}
	}
	wantNoGrant(t, fx, acct.ID)
	if rows := platformAudit(t, fx, acct.ID, auditPlatformGrant); len(rows) != 0 {
		t.Fatalf("refused PUT audited %+v", rows)
	}

	// An active grant the owner tries to revoke stays as it is.
	op := planOperatorToken(t, fx, "ops@keymail.dev", "code-platform-op")
	if status, out := platformPut(t, fx, acct.Sqid, grant, op); status != http.StatusOK {
		t.Fatalf("operator PUT = %d %v", status, out)
	}
	if status, out := postRaw(t, platformGrantURL(fx, acct.Sqid)+"/revoke", map[string]any{"reason": "r"}, token); status != http.StatusNotFound || out != "404 page not found\n" {
		t.Fatalf("owner revoke = %d %q, want the stdlib 404", status, out)
	}
	if g, _ := fx.st.PlatformGrant(context.Background(), acct.ID); g == nil || g.State != PlatformGrantActive || g.Generation != 1 {
		t.Fatalf("grant after the owner's revoke %+v, want active at generation 1", g)
	}

	// An operator naming an account that is not there gets the same 404.
	if status, out := getRaw(t, platformGrantURL(fx, domains.Sqid(777)), op); status != http.StatusNotFound || out != "404 page not found\n" {
		t.Fatalf("unknown account = %d %q, want the stdlib 404", status, out)
	}
}

func TestPlatformGrantDoorRefusesOpsAndCustomerAccounts(t *testing.T) {
	fx := newConsoleFixture(t)
	op := planOperatorToken(t, fx, "ops@keymail.dev", "code-platform-ops")
	grant := map[string]any{"max_customers": 5, "reason": "r"}

	status, out := platformPut(t, fx, fx.sqid, grant, op)
	wantPlatformError(t, "PUT on the ops account", status, out, http.StatusConflict, "grant.ops")
	wantNoGrant(t, fx, OpsAccountID)

	platform := planAccount(t, fx, 501)
	ctx := context.Background()
	if err := fx.st.PutPlatformGrant(ctx, PlatformGrant{AccountID: platform.ID, MaxCustomers: 5, Reason: "r",
		GrantedBy: "ops@keymail.dev"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	const mint = "0123456789abcdef0123456789abcdef"
	if err := fx.st.ReservePlatformMint(ctx, PendingMint{MintID: mint, Platform: platform.Sqid, Ref: "4812",
		Name: "shop", By: "service:" + platform.Sqid + "/cms", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	customer := NewLinkedAccount{ID: 502, Sqid: domains.Sqid(502), Name: "shop", Platform: platform.Sqid, Ref: "4812",
		MintID: mint, By: "service:" + platform.Sqid + "/cms"}
	if err := fx.st.CreateLinkedAccount(ctx, customer, time.Now()); err != nil {
		t.Fatal(err)
	}
	status, out = platformPut(t, fx, customer.Sqid, grant, op)
	wantPlatformError(t, "PUT on a customer account", status, out, http.StatusConflict, "grant.linked")
	wantNoGrant(t, fx, customer.ID)
	for _, id := range []int64{OpsAccountID, customer.ID} {
		if rows := platformAudit(t, fx, id, auditPlatformGrant); len(rows) != 0 {
			t.Errorf("refused PUT audited %+v on account %d", rows, id)
		}
	}
}

func TestPlatformGrantValidatesPlansAgainstTheCatalog(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	acct := planAccount(t, fx, 501)
	op := planOperatorToken(t, fx, "ops@keymail.dev", "code-platform-plans")
	for _, c := range []struct {
		name string
		body map[string]any
		id   string
	}{
		{"no reason", map[string]any{"max_customers": 50, "plans": []string{"free"}, "default_plan": "free", "reason": "  "}, "grant.reason"},
		{"max 0", map[string]any{"max_customers": 0, "plans": []string{"free"}, "default_plan": "free", "reason": "r"}, "grant.max"},
		{"max 10001", map[string]any{"max_customers": 10001, "plans": []string{"free"}, "default_plan": "free", "reason": "r"}, "grant.max"},
		{"unknown plan", map[string]any{"max_customers": 50, "plans": []string{"free", "gold"}, "default_plan": "free", "reason": "r"}, "grant.plans"},
		{"default not in plans", map[string]any{"max_customers": 50, "plans": []string{"free"}, "default_plan": "personal", "reason": "r"}, "grant.plans"},
		{"no plans", map[string]any{"max_customers": 50, "default_plan": "free", "reason": "r"}, "grant.plans"},
		{"no default", map[string]any{"max_customers": 50, "plans": []string{"free"}, "reason": "r"}, "grant.plans"},
	} {
		status, out := platformPut(t, fx, acct.Sqid, c.body, op)
		want := http.StatusBadRequest
		wantPlatformError(t, c.name, status, out, want, c.id)
	}
	wantNoGrant(t, fx, acct.ID)

	status, out := platformPut(t, fx, acct.Sqid, map[string]any{"max_customers": 50,
		"plans": []string{"personal", "free", "free"}, "default_plan": "free", "reason": "agreed by email"}, op)
	if status != http.StatusOK {
		t.Fatalf("PUT = %d %v", status, out)
	}
	if out["account"] != acct.Sqid || out["platform"] != true || out["state"] != PlatformGrantActive ||
		out["generation"] != float64(1) || out["max_customers"] != float64(50) || out["customers"] != float64(0) ||
		fmt.Sprint(out["plans"]) != "[free personal]" || out["default_plan"] != "free" ||
		out["reason"] != "agreed by email" || out["granted_by"] != "ops@keymail.dev" || out["granted_at"] == nil {
		t.Fatalf("reply %v", out)
	}
	for _, key := range []string{"revoked_at", "revoked_by", "revoke_reason"} {
		if _, ok := out[key]; ok {
			t.Errorf("an active grant's reply carries %s: %v", key, out)
		}
	}
	rows := platformAudit(t, fx, acct.ID, auditPlatformGrant)
	want := fmt.Sprintf(platformCopy["audit.grant"], 50, "free, personal", "free", "agreed by email")
	if len(rows) != 1 || rows[0].Detail != want || rows[0].Address != "ops@keymail.dev" {
		t.Fatalf("audit %+v, want one row %q", rows, want)
	}
}

func TestPlatformGrantWithoutACatalog(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	op := planOperatorToken(t, fx, "ops@keymail.dev", "code-platform-nocat")
	for _, body := range []map[string]any{
		{"max_customers": 50, "plans": []string{"free"}, "reason": "r"},
		{"max_customers": 50, "default_plan": "free", "reason": "r"},
	} {
		status, out := platformPut(t, fx, acct.Sqid, body, op)
		wantPlatformError(t, fmt.Sprint(body), status, out, http.StatusBadRequest, "grant.no_catalog")
	}
	wantNoGrant(t, fx, acct.ID)

	status, out := platformPut(t, fx, acct.Sqid, map[string]any{"max_customers": 50, "reason": "agreed by email"}, op)
	if status != http.StatusOK || out["state"] != PlatformGrantActive || out["max_customers"] != float64(50) {
		t.Fatalf("PUT = %d %v", status, out)
	}
	if _, ok := out["plans"]; ok {
		t.Errorf("a grant with no plans replies plans: %v", out)
	}
	if _, ok := out["default_plan"]; ok {
		t.Errorf("a grant with no plans replies a default plan: %v", out)
	}
	rows := platformAudit(t, fx, acct.ID, auditPlatformGrant)
	want := fmt.Sprintf(platformCopy["audit.grant_no_plans"], 50, "agreed by email")
	if len(rows) != 1 || rows[0].Detail != want {
		t.Fatalf("audit %+v, want one row %q", rows, want)
	}
}

func TestPlatformRevokeAndRegrant(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	acct := planAccount(t, fx, 501)
	op := planOperatorToken(t, fx, "ops@keymail.dev", "code-platform-revoke")

	status, out := platformRevoke(t, fx, acct.Sqid, map[string]any{"reason": "r"}, op)
	wantPlatformError(t, "revoke with no grant", status, out, http.StatusConflict, "grant.not_platform")

	grant := map[string]any{"max_customers": 50, "plans": []string{"free", "personal"}, "default_plan": "free", "reason": "agreed by email"}
	if status, out := platformPut(t, fx, acct.Sqid, grant, op); status != http.StatusOK || out["generation"] != float64(1) {
		t.Fatalf("grant = %d %v", status, out)
	}
	// Two credentials that work, one that has expired: the revoke ends all
	// three and counts the two.
	insertToken(t, fx.st, "platform-role", cliKindService, string(svcrole.Platform), acct.ID, 0, time.Time{})
	insertToken(t, fx.st, "customer-live", "platform", string(svcrole.Publish), 502, acct.ID, time.Now().Add(time.Hour))
	insertToken(t, fx.st, "customer-expired", "platform", string(svcrole.Publish), 502, acct.ID, time.Now().Add(-time.Hour))

	status, out = platformRevoke(t, fx, acct.Sqid, map[string]any{"reason": " "}, op)
	wantPlatformError(t, "revoke with no reason", status, out, http.StatusBadRequest, "grant.reason")

	status, out = platformRevoke(t, fx, acct.Sqid, map[string]any{"reason": "contract ended"}, op)
	if status != http.StatusOK {
		t.Fatalf("revoke = %d %v", status, out)
	}
	if out["platform"] != true || out["state"] != PlatformGrantRevoked || out["generation"] != float64(2) ||
		out["credentials_ended"] != float64(2) || out["revoked_by"] != "ops@keymail.dev" ||
		out["revoke_reason"] != "contract ended" || out["revoked_at"] == nil {
		t.Fatalf("revoke reply %v", out)
	}
	for _, hash := range []string{"platform-role", "customer-live", "customer-expired"} {
		if tokenRevokedAt(t, fx.st, hash) == 0 {
			t.Errorf("credential %s is not revoked", hash)
		}
	}
	rows := platformAudit(t, fx, acct.ID, auditPlatformRevoke)
	if want := fmt.Sprintf(platformCopy["audit.revoke"], 2, "contract ended"); len(rows) != 1 || rows[0].Detail != want {
		t.Fatalf("revoke audit %+v, want one row %q", rows, want)
	}

	status, out = getJSON(t, platformGrantURL(fx, acct.Sqid), op)
	if status != http.StatusOK || out["state"] != PlatformGrantRevoked || out["revoke_reason"] != "contract ended" ||
		out["reason"] != "agreed by email" || out["generation"] != float64(2) {
		t.Fatalf("GET after revoke = %d %v", status, out)
	}
	if _, ok := out["credentials_ended"]; ok {
		t.Errorf("GET carries credentials_ended: %v", out)
	}

	status, out = platformRevoke(t, fx, acct.Sqid, map[string]any{"reason": "again"}, op)
	wantPlatformError(t, "second revoke", status, out, http.StatusConflict, "grant.not_platform")

	grant["reason"] = "renewed"
	status, out = platformPut(t, fx, acct.Sqid, grant, op)
	if status != http.StatusOK || out["state"] != PlatformGrantActive || out["generation"] != float64(2) ||
		out["reason"] != "renewed" {
		t.Fatalf("re-grant = %d %v, want active at the revoke's generation 2", status, out)
	}
	for _, key := range []string{"revoked_at", "revoked_by", "revoke_reason"} {
		if _, ok := out[key]; ok {
			t.Errorf("a re-grant's reply carries %s: %v", key, out)
		}
	}
	if rows := platformAudit(t, fx, acct.ID, auditPlatformGrant); len(rows) != 2 {
		t.Fatalf("grant audit rows %+v, want 2", rows)
	}
}

func TestPlatformGrantGetWithNoGrant(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	op := planOperatorToken(t, fx, "ops@keymail.dev", "code-platform-get")
	status, out := getRaw(t, platformGrantURL(fx, acct.Sqid), op)
	if status != http.StatusOK || out != `{"platform":false}`+"\n" {
		t.Fatalf("GET = %d %q, want 200 {\"platform\":false}", status, out)
	}
}

// TestPlatformGrantDoorsAreClosedToEveryRole: granting platform status is an
// operator's act, so no credential reaches the three doors, the platform
// account's own platform credential and Admin included.
func TestPlatformGrantDoorsAreClosedToEveryRole(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	if err := fx.st.PutPlatformGrant(context.Background(), PlatformGrant{AccountID: acct.ID, MaxCustomers: 5,
		Reason: "r", GrantedBy: "ops@keymail.dev"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	first := ""
	for _, role := range svcrole.All() {
		var tok string
		if role == svcrole.Platform {
			tok = serviceToken(t, fx.st, acct.ID, "cms", "", role)
		} else {
			tok = backupsToken(t, fx.st, OpsAccountID, "svc-"+string(role), "kass", role)
		}
		for _, door := range []struct{ method, path, body string }{
			{http.MethodGet, "", ""},
			{http.MethodPut, "", `{"max_customers":10000,"reason":"r"}`},
			{http.MethodPost, "/revoke", `{"reason":"r"}`},
		} {
			status, _, body := rawReq(t, door.method, platformGrantURL(fx, acct.Sqid)+door.path, tok, door.body)
			if first == "" {
				first = body
			}
			if status != http.StatusForbidden || !strings.Contains(body, "closed to service credentials") || body != first {
				t.Errorf("%s at %s %s = %d %q, want the closed-door 403", role, door.method, door.path, status, body)
			}
		}
	}
	if g, _ := fx.st.PlatformGrant(context.Background(), acct.ID); g == nil || g.State != PlatformGrantActive ||
		g.MaxCustomers != 5 || g.Generation != 1 {
		t.Fatalf("grant after refused credentials %+v, want it untouched", g)
	}
}

// TestPlatformGrantAuditSurvivesAFailedReadBack: the grant commits, then the
// read-back for the reply fails. The answer is 500 grant.failed, and the
// audit row is already there with this request's own values.
func TestPlatformGrantAuditSurvivesAFailedReadBack(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	acct := planAccount(t, fx, 501)
	op := planOperatorToken(t, fx, "ops@keymail.dev", "code-platform-readback")
	// The reply's customer count reads the pending mints; without the table
	// that read fails after the grant has been written.
	if _, err := fx.st.db.ExecContext(context.Background(), `DROP TABLE platform_pending_mints`); err != nil {
		t.Fatal(err)
	}
	status, out := platformPut(t, fx, acct.Sqid, map[string]any{"max_customers": 7,
		"plans": []string{"personal", "free"}, "default_plan": "free", "reason": "agreed by email"}, op)
	wantPlatformError(t, "PUT with a failing read-back", status, out, http.StatusInternalServerError, "grant.failed")
	if g, err := fx.st.PlatformGrant(context.Background(), acct.ID); err != nil || g == nil || g.MaxCustomers != 7 {
		t.Fatalf("grant %+v %v, want the write committed", g, err)
	}
	rows := platformAudit(t, fx, acct.ID, auditPlatformGrant)
	want := fmt.Sprintf(platformCopy["audit.grant"], 7, "free, personal", "free", "agreed by email")
	if len(rows) != 1 || rows[0].Detail != want || rows[0].Address != "ops@keymail.dev" {
		t.Fatalf("audit %+v, want one row %q by ops@keymail.dev", rows, want)
	}
}

// TestPlatformGrantOverlappingUpdatesAuditTheirOwnValues: operators grant
// the same account at once, each with its own limit and reason. Every audit
// row pairs its actor with that actor's own request, whichever write the
// account ends on.
func TestPlatformGrantOverlappingUpdatesAuditTheirOwnValues(t *testing.T) {
	fx := newConsoleFixture(t)
	acct := planAccount(t, fx, 501)
	const operators, each = 4, 6
	tokens := make([]string, operators)
	for i := range tokens {
		tokens[i] = planOperatorToken(t, fx, fmt.Sprintf("ops%d@keymail.dev", i), fmt.Sprintf("code-platform-overlap-%d", i))
	}
	want := map[string]string{} // detail -> actor
	type put struct {
		token, actor string
		max          int
		reason       string
	}
	var puts []put
	for i := 0; i < operators; i++ {
		for j := 0; j < each; j++ {
			p := put{tokens[i], fmt.Sprintf("ops%d@keymail.dev", i), 1 + i*each + j, fmt.Sprintf("round %d of ops%d", j, i)}
			puts = append(puts, p)
			want[fmt.Sprintf(platformCopy["audit.grant_no_plans"], p.max, p.reason)] = p.actor
		}
	}
	var wg sync.WaitGroup
	for _, p := range puts {
		wg.Add(1)
		go func() {
			defer wg.Done()
			status, raw := putRaw(t, platformGrantURL(fx, acct.Sqid), map[string]any{"max_customers": p.max, "reason": p.reason}, p.token)
			if status != http.StatusOK {
				t.Errorf("PUT %d by %s = %d %s", p.max, p.actor, status, raw)
			}
		}()
	}
	wg.Wait()
	rows := platformAudit(t, fx, acct.ID, auditPlatformGrant)
	if len(rows) != len(puts) {
		t.Fatalf("%d audit rows, want %d", len(rows), len(puts))
	}
	for _, r := range rows {
		if actor, ok := want[r.Detail]; !ok || actor != r.Address {
			t.Errorf("audit row %q by %s: no request by that actor had those values", r.Detail, r.Address)
		}
		delete(want, r.Detail)
	}
}
