package console

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"testing"

	"github.com/carlosframework/platform/internal/plans"
)

// deploy/billing/sponsored-unlimited.json is the limits file the plans 6c
// runbook gives an operator for one-off sponsoring with `carlos accounts
// plan --sponsored`. It must be exactly the launch sponsorship's own
// limits, and the plan door must accept it.
func TestSponsoredUnlimitedFileIsTheLaunchSponsorship(t *testing.T) {
	b, err := os.ReadFile("../../deploy/billing/sponsored-unlimited.json")
	if err != nil {
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var got plans.Limits
	if err := dec.Decode(&got); err != nil {
		t.Fatal(err)
	}
	if want := sponsorUnlimited(); !reflect.DeepEqual(got, want) {
		t.Fatalf("the file holds %+v, the launch sponsorship %+v", got, want)
	}
	cat, err := plans.LoadCatalog("../plans/testdata/example-catalog.json")
	if err != nil {
		t.Fatal(err)
	}
	if msg := planRequestProblem(cat, setAccountPlanRequest{Plan: cat.DefaultPlan, Sponsored: &got}); msg != "" {
		t.Fatal(msg)
	}
	if _, err := cat.Effective(cat.DefaultPlan, nil, &got, 1); err != nil {
		t.Fatalf("the plan door would refuse it: %v", err)
	}
}
