package console

import (
	"encoding/json"
	"net/http"
	"testing"
)

// TestAPIStatusInstancesGate: operator only, with the same posture every
// operator door here has — anyone else sees the byte-identical 404 an unknown
// route gets. It matters more than usual on this door: the answer names other
// people's accounts and what they are running, so "you are not an operator"
// must not be distinguishable from "there is no such route".
func TestAPIStatusInstancesGate(t *testing.T) {
	fx := newConsoleFixture(t)
	token := cliToken(t, fx, "paul@keymail.dev", "code-apistatusinstances")
	ghostStatus, ghostBody := getBearer(t, fx.ts.URL+"/this-api-route-does-not-exist", token)

	if status, _ := getBearer(t, fx.ts.URL+"/api/cli/status/instances", ""); status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated = %d; want the CLI door's 401", status)
	}
	if status, body := getBearer(t, fx.ts.URL+"/api/cli/status/instances", token); status != ghostStatus || string(body) != string(ghostBody) {
		t.Fatalf("non-operator = %d %q; want the ghost 404 (%d %q)", status, body, ghostStatus, ghostBody)
	}

	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	status, body := getBearer(t, fx.ts.URL+"/api/cli/status/instances", token)
	if status != http.StatusOK {
		t.Fatalf("operator = %d %q", status, body)
	}
	var out struct {
		Instances []apiStatusInstance `json:"instances"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("unreadable: %v: %s", err, body)
	}
	// Never null: a client that decodes null gets a nil slice and prints
	// nothing, which reads the same as "no instances" for the wrong reason.
	if out.Instances == nil {
		t.Error("instances decoded as null; want an empty array")
	}
}

// TestAPIStatusInstancesAccountFilterNarrows: --account is the "is THIS member
// hogging the box?" form of the question, which is the one that prompted the
// door (discussion #11). An unknown account narrows to nothing rather than
// falling back to everything — a filter that silently ignores itself is how
// an operator reads another account's rows as the one they asked about.
func TestAPIStatusInstancesAccountFilterNarrows(t *testing.T) {
	fx := newConsoleFixture(t)
	token := cliToken(t, fx, "paul@keymail.dev", "code-apistatusfilter")
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	status, body := getBearer(t, fx.ts.URL+"/api/cli/status/instances?account=nosuchacct", token)
	if status != http.StatusOK {
		t.Fatalf("operator with filter = %d %q", status, body)
	}
	var out struct {
		Instances []apiStatusInstance `json:"instances"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("unreadable: %v: %s", err, body)
	}
	for _, r := range out.Instances {
		if r.Account != "nosuchacct" {
			t.Errorf("row for account %q survived a filter for %q", r.Account, "nosuchacct")
		}
	}
}
