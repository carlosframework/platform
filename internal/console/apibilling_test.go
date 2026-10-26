package console

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
)

func billingProblemsURL(fx *consoleFixture) string { return fx.ts.URL + "/api/cli/billing/problems" }

func billingCloseURL(fx *consoleFixture, id int64) string {
	return fx.ts.URL + "/api/cli/billing/problems/" + strconv.FormatInt(id, 10) + "/close"
}

func TestBillingProblemsDoorIsOperatorOnly(t *testing.T) {
	bf := newBillingFixture(t)
	if _, err := bf.st.OpenBillingProblem(bf.acct.ID, "sub_1", problemUnrecognised, "price x is not in the price map", billingNow); err != nil {
		t.Fatal(err)
	}
	owner := "owner" + bf.acct.Sqid + "@example.com"
	member := cliToken(t, bf.consoleFixture, owner, "code-billing-owner")
	if status, body := getRaw(t, billingProblemsURL(bf.consoleFixture), member); status != http.StatusNotFound || body != "404 page not found\n" {
		t.Fatalf("member: %d %q, want the stdlib 404", status, body)
	}
	op := planOperatorToken(t, bf.consoleFixture, "ops@keymail.dev", "code-billing-op")
	status, body := getRaw(t, billingProblemsURL(bf.consoleFixture), op)
	if status != http.StatusOK {
		t.Fatalf("operator: %d %s", status, body)
	}
	var got []billingProblemReply
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("decode %q: %v", body, err)
	}
	if len(got) != 1 || got[0].Account != bf.acct.Sqid || got[0].Reason != problemUnrecognised || got[0].Subscription != "sub_1" || got[0].ClosedAt != nil {
		t.Fatalf("problems = %+v", got)
	}

	off := newConsoleFixture(t)
	opOff := planOperatorToken(t, off, "ops@keymail.dev", "code-billing-off")
	if status, out := getJSON(t, billingProblemsURL(off), opOff); status != http.StatusConflict || out["error"] != billingCopyOff {
		t.Fatalf("billing off: %d %v, want 409 %q", status, out, billingCopyOff)
	}
}

func TestCloseRefusedWhileLive(t *testing.T) {
	bf := newBillingFixture(t)
	bf.put(bf.personalSub("sub_1", "active", nil))
	if _, err := bf.st.OpenBillingProblem(bf.acct.ID, "sub_1", problemSecondSubscription, "", billingNow); err != nil {
		t.Fatal(err)
	}
	open, _ := bf.st.BillingProblems(false)
	id := open[0].ID
	op := planOperatorToken(t, bf.consoleFixture, "ops@keymail.dev", "code-billing-close")
	note := map[string]any{"note": "refunded and cancelled in the dashboard"}
	if status, out := postJSON(t, billingCloseURL(bf.consoleFixture, id), note, op); status != http.StatusConflict || out["error"] != billingCopyStillLive {
		t.Fatalf("live: %d %v", status, out)
	}
	bf.put(bf.personalSub("sub_1", "canceled", nil))
	status, out := postJSON(t, billingCloseURL(bf.consoleFixture, id), note, op)
	if status != http.StatusOK || out["closed_by"] != "ops@keymail.dev" || out["note"] != note["note"] || out["closed_at"] == nil {
		t.Fatalf("ended: %d %v", status, out)
	}
	if status, _ := postJSON(t, billingCloseURL(bf.consoleFixture, id), note, op); status != http.StatusConflict {
		t.Fatalf("closed twice: %d, want 409", status)
	}
	if status, _ := postRaw(t, billingCloseURL(bf.consoleFixture, 99999), note, op); status != http.StatusNotFound {
		t.Fatalf("unknown: %d, want 404", status)
	}
	// A subscription the provider does not know any more can be closed.
	if _, err := bf.st.OpenBillingProblem(bf.acct.ID, "sub_gone", problemUnrecognised, "", billingNow); err != nil {
		t.Fatal(err)
	}
	open, _ = bf.st.BillingProblems(false)
	if status, out := postJSON(t, billingCloseURL(bf.consoleFixture, open[0].ID), note, op); status != http.StatusOK {
		t.Fatalf("not found at the provider: %d %v", status, out)
	}
	// A transient provider error is 503 and closes nothing.
	if _, err := bf.st.OpenBillingProblem(bf.acct.ID, "sub_1", problemUnrecognised, "", billingNow); err != nil {
		t.Fatal(err)
	}
	open, _ = bf.st.BillingProblems(false)
	bf.fake.Err = http.ErrHandlerTimeout
	if status, _ := postJSON(t, billingCloseURL(bf.consoleFixture, open[0].ID), note, op); status != http.StatusServiceUnavailable {
		t.Fatalf("transient: %d, want 503", status)
	}
	if p, _ := bf.st.BillingProblem(open[0].ID); !p.ClosedAt.IsZero() {
		t.Fatal("closed on a transient error")
	}
}

func TestCloseNeedsANote(t *testing.T) {
	bf := newBillingFixture(t)
	if _, err := bf.st.OpenBillingProblem(bf.acct.ID, "sub_1", problemUnrecognised, "", billingNow); err != nil {
		t.Fatal(err)
	}
	open, _ := bf.st.BillingProblems(false)
	op := planOperatorToken(t, bf.consoleFixture, "ops@keymail.dev", "code-billing-note")
	for _, note := range []string{"", "   "} {
		if status, _ := postJSON(t, billingCloseURL(bf.consoleFixture, open[0].ID), map[string]any{"note": note}, op); status != http.StatusBadRequest {
			t.Errorf("note %q: %d, want 400", note, status)
		}
	}
}

// Call 2: unpaid has lost paid limits (Call 12) but Stripe can still collect
// on it, so its problem cannot be closed until it is cancelled there.
func TestCloseRefusedWhileUnpaid(t *testing.T) {
	bf := newBillingFixture(t)
	bf.put(bf.personalSub("sub_1", "unpaid", nil))
	if err := bf.srv.syncSubscription(context.Background(), "sub_1", billingNow); err != nil {
		t.Fatal(err)
	}
	if p := bf.plan(t); p != "free" {
		t.Fatalf("unpaid kept paid limits: plan %q", p)
	}
	if _, err := bf.st.OpenBillingProblem(bf.acct.ID, "sub_1", problemUnrecognised, "", billingNow); err != nil {
		t.Fatal(err)
	}
	open, _ := bf.st.BillingProblems(false)
	op := planOperatorToken(t, bf.consoleFixture, "ops@keymail.dev", "code-billing-unpaid")
	if status, out := postJSON(t, billingCloseURL(bf.consoleFixture, open[0].ID), map[string]any{"note": "x"}, op); status != http.StatusConflict || out["error"] != billingCopyStillLive {
		t.Fatalf("unpaid: %d %v, want 409", status, out)
	}
}
