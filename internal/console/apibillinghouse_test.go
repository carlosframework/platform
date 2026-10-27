package console

import (
	"bytes"
	"log"
	"net/http"
	"strings"
	"testing"
)

func billingHouseURL(fx *consoleFixture) string { return fx.ts.URL + "/api/cli/billing/house" }

func TestBillingHouseDoor(t *testing.T) {
	bf := newBillingFixture(t)
	url := billingHouseURL(bf.consoleFixture)
	on := map[string]any{"account": bf.acct.Sqid, "on": true, "note": "the founders' own account"}

	// A member is not an operator: the stdlib 404, and nothing is marked.
	owner := "owner" + bf.acct.Sqid + "@example.com"
	member := cliToken(t, bf.consoleFixture, owner, "code-house-owner")
	if status, body := postRaw(t, url, on, member); status != http.StatusNotFound || body != "404 page not found\n" {
		t.Fatalf("member: %d %q, want the stdlib 404", status, body)
	}
	if house, err := bf.st.BillingHouse(bf.acct.ID); err != nil || house {
		t.Fatalf("a member marked the house: %v %v", house, err)
	}

	op := planOperatorToken(t, bf.consoleFixture, "ops@keymail.dev", "code-house-op")

	// An empty note is 400 (blank too), an unknown account 404; neither marks.
	for _, note := range []string{"", "   "} {
		if status, out := postJSON(t, url, map[string]any{"account": bf.acct.Sqid, "on": true, "note": note}, op); status != http.StatusBadRequest || out["error"] != billingCopyHouseNote {
			t.Errorf("note %q: %d %v, want 400 %q", note, status, out, billingCopyHouseNote)
		}
	}
	if status, _ := postRaw(t, url, map[string]any{"account": "nope", "on": true, "note": "x"}, op); status != http.StatusNotFound {
		t.Errorf("unknown account: %d, want 404", status)
	}
	if house, _ := bf.st.BillingHouse(bf.acct.ID); house {
		t.Fatal("a refused request marked the house")
	}

	// On: marked, with an audit line naming the operator, account and note.
	var logs bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&logs)
	status, out := postJSON(t, url, on, op)
	log.SetOutput(prev)
	if status != http.StatusOK || out["account"] != bf.acct.Sqid || out["house"] != true {
		t.Fatalf("on: %d %v", status, out)
	}
	if house, err := bf.st.BillingHouse(bf.acct.ID); err != nil || !house {
		t.Fatalf("BillingHouse = %v %v, want true", house, err)
	}
	for _, want := range []string{"billing house", bf.acct.Sqid, "ops@keymail.dev", "on", "the founders' own account"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("audit line lacks %q:\n%s", want, logs.String())
		}
	}

	// Off: cleared, audited, and clearing twice is not an error.
	for i := 0; i < 2; i++ {
		logs.Reset()
		log.SetOutput(&logs)
		status, out = postJSON(t, url, map[string]any{"account": bf.acct.Sqid, "on": false, "note": "back to paying"}, op)
		log.SetOutput(prev)
		if status != http.StatusOK || out["house"] != false {
			t.Fatalf("off #%d: %d %v", i, status, out)
		}
		if house, _ := bf.st.BillingHouse(bf.acct.ID); house {
			t.Fatalf("off #%d left the house marked", i)
		}
		if !strings.Contains(logs.String(), "back to paying") {
			t.Errorf("off audit line lacks the note:\n%s", logs.String())
		}
	}

	// Billing off: 409, as the other billing doors answer.
	off := newConsoleFixture(t)
	opOff := planOperatorToken(t, off, "ops@keymail.dev", "code-house-off")
	if status, out := postJSON(t, billingHouseURL(off), on, opOff); status != http.StatusConflict || out["error"] != billingCopyOff {
		t.Fatalf("billing off: %d %v, want 409 %q", status, out, billingCopyOff)
	}
}
