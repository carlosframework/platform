package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"
)

// platformDoorReply is one canned answer of the fake console.
type platformDoorReply struct {
	status int
	body   any
}

// platformConsole is a fake console for the platform doors: replies by
// "METHOD /path?query", and every request it saw, in order, with its body.
type platformConsole struct {
	ts      *httptest.Server
	replies map[string]platformDoorReply
	reqs    []string
	bodies  []string
}

func newPlatformConsole(t *testing.T, replies map[string]platformDoorReply) *platformConsole {
	t.Helper()
	pc := &platformConsole{replies: replies}
	pc.ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Method + " " + r.URL.RequestURI()
		pc.reqs = append(pc.reqs, key)
		b, _ := io.ReadAll(r.Body)
		pc.bodies = append(pc.bodies, string(b))
		rep, ok := pc.replies[key]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(rep.status)
		json.NewEncoder(w).Encode(rep.body)
	}))
	t.Cleanup(pc.ts.Close)
	return pc
}

type platformVerb func(context.Context, *apiSession, []string, io.Writer) error

func (pc *platformConsole) run(t *testing.T, verb platformVerb, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := verb(context.Background(), newTestSession(pc.ts.URL), args, &out)
	return out.String(), err
}

func (pc *platformConsole) mustRun(t *testing.T, verb platformVerb, args ...string) string {
	t.Helper()
	out, err := pc.run(t, verb, args...)
	if err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	return out
}

const (
	gib = int64(1) << 30
	mib = int64(1) << 20
)

func platformCreated(day int) time.Time {
	return time.Date(2026, time.November, day, 9, 30, 0, 0, time.UTC)
}

// The Task 1 mocks' three customers of platform bcd.
func customerShop() platformCustomerView {
	return platformCustomerView{Account: "bdf", Name: "shop", Ref: "4812", Plan: "free", PlanSource: "platform",
		CreatedAt: platformCreated(19), Usage: []platformUsageView{
			{Cap: "running_things", Used: 1, Limit: 2, Level: "ok"},
			{Cap: "storage", Used: 40 * mib, Limit: gib, Level: "ok"},
		}}
}

func customerBakery() platformCustomerView {
	return platformCustomerView{Account: "bdg", Name: "bakery", Ref: "4813", Plan: "personal", PlanSource: "platform",
		CreatedAt: platformCreated(19), Usage: []platformUsageView{
			{Cap: "running_things", Used: 2, Limit: 10, Level: "ok"},
			{Cap: "storage", Used: gib * 82 / 10, Limit: 10 * gib, Level: "warn"},
		}}
}

func customerFlorist() platformCustomerView {
	grace := time.Date(2026, time.September, 30, 0, 0, 0, 0, time.UTC)
	return platformCustomerView{Account: "bdh", Name: "florist", Plan: "free", PlanSource: "platform",
		CreatedAt: platformCreated(19), Usage: []platformUsageView{
			{Cap: "running_things", Used: 3, Limit: 2, Level: "over", GraceEnds: &grace},
			{Cap: "storage", Used: 120 * mib, Limit: gib, Level: "ok"},
		}}
}

// noPlan is v as a console with no plan catalog shows it: no plan, no usage.
func noPlan(v platformCustomerView) platformCustomerView {
	v.Plan, v.PlanSource, v.Usage = "", "", []platformUsageView{}
	return v
}

func TestPlatformCustomersCreateSendsAndPrints(t *testing.T) {
	pc := newPlatformConsole(t, map[string]platformDoorReply{
		"POST /api/cli/platform/bcd/customers": {http.StatusCreated, platformCreateReply{Created: true, Customer: customerShop()}},
	})
	got := pc.mustRun(t, runPlatformCustomersCreateWithSession, "--platform", "bcd", "--name", "shop", "--ref", "4812")
	if want := "created shop (bdf) on the free plan\n"; got != want {
		t.Errorf("create printed %q, want the Task 1 mock %q", got, want)
	}
	if !reflect.DeepEqual(pc.reqs, []string{"POST /api/cli/platform/bcd/customers"}) {
		t.Fatalf("requests %v", pc.reqs)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(pc.bodies[0]), &body); err != nil {
		t.Fatal(err)
	}
	if want := map[string]any{"name": "shop", "ref": "4812"}; !reflect.DeepEqual(body, want) {
		t.Errorf("body %v, want %v", body, want)
	}

	// --plan goes with it; --json prints the door's reply.
	pc.reqs, pc.bodies = nil, nil
	got = pc.mustRun(t, runPlatformCustomersCreateWithSession, "--platform", "bcd", "--name", "shop", "--plan", "personal", "--json")
	if !strings.Contains(pc.bodies[0], `"plan":"personal"`) {
		t.Errorf("body %s lacks the plan", pc.bodies[0])
	}
	var reply platformCreateReply
	if err := json.Unmarshal([]byte(got), &reply); err != nil || !reply.Created || reply.Customer.Account != "bdf" {
		t.Errorf("--json printed %q (%v)", got, err)
	}
	if !strings.HasPrefix(got, "{\n  \"") {
		t.Errorf("--json is not indented: %q", got)
	}
}

// TestPlatformCustomersCreateWithoutAPlan: on a console with no plan
// catalog the new customer has no plan, so create says so with no plan
// words (pre-flight C17).
func TestPlatformCustomersCreateWithoutAPlan(t *testing.T) {
	pc := newPlatformConsole(t, map[string]platformDoorReply{
		"POST /api/cli/platform/bcd/customers": {http.StatusCreated, platformCreateReply{Created: true, Customer: noPlan(customerShop())}},
	})
	got := pc.mustRun(t, runPlatformCustomersCreateWithSession, "--platform", "bcd", "--name", "shop", "--ref", "4812")
	if want := fmt.Sprintf(cliPlatformCopyCreatedNoPlan+"\n", "shop", "bdf"); got != want || got != "created shop (bdf)\n" {
		t.Errorf("create printed %q, want the no-catalog mock %q", got, want)
	}
}

func TestPlatformCustomersCreateRefHitPrintsExisting(t *testing.T) {
	pc := newPlatformConsole(t, map[string]platformDoorReply{
		"POST /api/cli/platform/bcd/customers": {http.StatusOK, platformCreateReply{Created: false, Customer: customerShop()}},
	})
	got := pc.mustRun(t, runPlatformCustomersCreateWithSession, "--platform", "bcd", "--name", "shop", "--ref", "4812")
	if want := "shop (bdf) already exists for reference 4812\n"; got != want {
		t.Errorf("ref hit printed %q, want %q", got, want)
	}
}

func TestPlatformCustomersCreateRefusalIsTheConsoles(t *testing.T) {
	refusal := "this platform has 50 customer accounts, the most its grant allows. ask the operator for more"
	pc := newPlatformConsole(t, map[string]platformDoorReply{
		"POST /api/cli/platform/bcd/customers": {http.StatusConflict, map[string]string{"error": refusal}},
	})
	if _, err := pc.run(t, runPlatformCustomersCreateWithSession, "--platform", "bcd", "--name", "shop"); err == nil || err.Error() != refusal {
		t.Fatalf("err = %v, want the console's %q", err, refusal)
	}
}

func TestPlatformCustomersListTable(t *testing.T) {
	pc := newPlatformConsole(t, map[string]platformDoorReply{
		"GET /api/cli/platform/bcd/customers": {http.StatusOK, platformCustomerList{Platform: "bcd", MaxCustomers: 50, Count: 3,
			Customers: []platformCustomerView{customerShop(), customerBakery(), customerFlorist()}}},
	})
	got := pc.mustRun(t, runPlatformCustomersListWithSession, "--platform", "bcd")
	want := `3 of 50 customer accounts, 1 over a limit, 1 near a limit
ACCOUNT  NAME     REF   PLAN      CLAIMED  USAGE
bdf      shop     4812  free      no       ok
bdg      bakery   4813  personal  no       near: object storage
bdh      florist  -     free      no       over: apps and instances
`
	if got != want {
		t.Errorf("list:\n%s\nwant the Task 1 mock:\n%s", got, want)
	}

	// The heading names only the problems there are; the worst cap wins
	// the USAGE word, and a ceiling is over.
	shop, bakery := customerShop(), customerBakery()
	bakery.Usage[0].Level = "ceiling"
	bakery.Usage[0].Cap = "email"
	shop.Claimed = true
	pc.replies["GET /api/cli/platform/bcd/customers"] = platformDoorReply{http.StatusOK, platformCustomerList{
		Platform: "bcd", MaxCustomers: 50, Count: 2, Customers: []platformCustomerView{shop, bakery}}}
	got = pc.mustRun(t, runPlatformCustomersListWithSession, "--platform", "bcd")
	want = `2 of 50 customer accounts, 1 over a limit
ACCOUNT  NAME    REF   PLAN      CLAIMED  USAGE
bdf      shop    4812  free      yes      ok
bdg      bakery  4813  personal  no       over: emails a day
`
	if got != want {
		t.Errorf("list with one over:\n%s\nwant:\n%s", got, want)
	}

	bakery = customerBakery()
	pc.replies["GET /api/cli/platform/bcd/customers"] = platformDoorReply{http.StatusOK, platformCustomerList{
		Platform: "bcd", MaxCustomers: 50, Count: 2, Customers: []platformCustomerView{customerShop(), bakery}}}
	if got = pc.mustRun(t, runPlatformCustomersListWithSession, "--platform", "bcd"); !strings.HasPrefix(got, "2 of 50 customer accounts, 1 near a limit\n") {
		t.Errorf("list with one near starts %q", strings.SplitN(got, "\n", 2)[0])
	}
}

// TestPlatformCustomersListWithoutPlans: with no plan catalog no customer
// has a plan, so the list has no PLAN or USAGE column (the Task 1
// no-catalog mock).
func TestPlatformCustomersListWithoutPlans(t *testing.T) {
	pc := newPlatformConsole(t, map[string]platformDoorReply{
		"GET /api/cli/platform/bcd/customers": {http.StatusOK, platformCustomerList{Platform: "bcd", MaxCustomers: 50, Count: 3,
			Customers: []platformCustomerView{noPlan(customerShop()), noPlan(customerBakery()), noPlan(customerFlorist())}}},
	})
	got := pc.mustRun(t, runPlatformCustomersListWithSession, "--platform", "bcd")
	want := `3 of 50 customer accounts
ACCOUNT  NAME     REF   CLAIMED
bdf      shop     4812  no
bdg      bakery   4813  no
bdh      florist  -     no
`
	if got != want {
		t.Errorf("list without plans:\n%s\nwant the Task 1 no-catalog mock:\n%s", got, want)
	}
}

func TestPlatformCustomersListEmpty(t *testing.T) {
	pc := newPlatformConsole(t, map[string]platformDoorReply{
		"GET /api/cli/platform/bcd/customers": {http.StatusOK, platformCustomerList{Platform: "bcd", MaxCustomers: 50,
			Customers: []platformCustomerView{}}},
	})
	got := pc.mustRun(t, runPlatformCustomersListWithSession, "--platform", "bcd")
	if want := cliPlatformCopyListEmpty + "\n"; got != want {
		t.Errorf("empty list printed %q, want %q", got, want)
	}
	got = pc.mustRun(t, runPlatformCustomersListWithSession, "--platform", "bcd", "--json")
	var list platformCustomerList
	if err := json.Unmarshal([]byte(got), &list); err != nil || list.MaxCustomers != 50 {
		t.Errorf("--json printed %q (%v)", got, err)
	}
}

// TestPlatformCustomersShowHeadings: the heading is the worst state of the
// usage rows, and the rows put problems first (the Task 1 mocks).
func TestPlatformCustomersShowHeadings(t *testing.T) {
	pc := newPlatformConsole(t, map[string]platformDoorReply{
		"GET /api/cli/platform/bcd/customers/bdf": {http.StatusOK, customerShop()},
		"GET /api/cli/platform/bcd/customers/bdg": {http.StatusOK, customerBakery()},
		"GET /api/cli/platform/bcd/customers/bdh": {http.StatusOK, customerFlorist()},
	})
	for _, tc := range []struct{ customer, want string }{
		{"bdg", `bakery (bdg) is near a limit
  plan     personal
  ref      4813
  claimed  no
  created  19 November 2026
usage
  object storage      8.2 GB of 10 GB  near the limit
  apps and instances  2 of 10
`},
		{"bdh", `florist (bdh) is over a limit
  plan     free
  claimed  no
  created  19 November 2026
usage
  apps and instances  3 of 2          over, grace until 30 September 2026
  object storage      120 MB of 1 GB
`},
		{"bdf", `shop (bdf) is within its limits
  plan     free
  ref      4812
  claimed  no
  created  19 November 2026
usage
  apps and instances  1 of 2
  object storage      40 MB of 1 GB
`},
	} {
		got := pc.mustRun(t, runPlatformCustomersShowWithSession, "--platform", "bcd", "--customer", tc.customer)
		if got != tc.want {
			t.Errorf("show %s:\n%s\nwant the Task 1 mock:\n%s", tc.customer, got, tc.want)
		}
	}
}

// TestPlatformCustomersShowWithoutAPlan: a customer with no plan gets the
// bare heading, no plan line and no usage section (the Task 1 no-catalog
// mock).
func TestPlatformCustomersShowWithoutAPlan(t *testing.T) {
	pc := newPlatformConsole(t, map[string]platformDoorReply{
		"GET /api/cli/platform/bcd/customers/bdf": {http.StatusOK, noPlan(customerShop())},
	})
	got := pc.mustRun(t, runPlatformCustomersShowWithSession, "--platform", "bcd", "--customer", "bdf")
	want := `shop (bdf)
  ref      4812
  claimed  no
  created  19 November 2026
`
	if got != want {
		t.Errorf("show without a plan:\n%s\nwant the Task 1 no-catalog mock:\n%s", got, want)
	}
}

func TestPlatformCustomersRefLookup(t *testing.T) {
	pc := newPlatformConsole(t, map[string]platformDoorReply{
		"GET /api/cli/platform/bcd/customers?ref=4812": {http.StatusOK, platformCustomerList{Platform: "bcd", MaxCustomers: 50, Count: 3,
			Customers: []platformCustomerView{customerShop()}}},
		"GET /api/cli/platform/bcd/customers?ref=9999": {http.StatusOK, platformCustomerList{Platform: "bcd", MaxCustomers: 50, Count: 3,
			Customers: []platformCustomerView{}}},
		"GET /api/cli/platform/bcd/customers/bdf": {http.StatusOK, customerShop()},
	})
	got := pc.mustRun(t, runPlatformCustomersShowWithSession, "--platform", "bcd", "--ref", "4812")
	if !strings.HasPrefix(got, "shop (bdf) is within its limits\n") {
		t.Errorf("show --ref printed %q", got)
	}
	if want := []string{"GET /api/cli/platform/bcd/customers?ref=4812", "GET /api/cli/platform/bcd/customers/bdf"}; !reflect.DeepEqual(pc.reqs, want) {
		t.Fatalf("requests %v, want %v", pc.reqs, want)
	}

	pc.reqs = nil
	_, err := pc.run(t, runPlatformCustomersShowWithSession, "--platform", "bcd", "--ref", "9999")
	if want := fmt.Sprintf(cliPlatformCopyNoRef, "9999"); err == nil || err.Error() != want {
		t.Fatalf("unknown ref: err = %v, want %q", err, want)
	}
	if want := []string{"GET /api/cli/platform/bcd/customers?ref=9999"}; !reflect.DeepEqual(pc.reqs, want) {
		t.Fatalf("unknown ref: requests %v, want %v", pc.reqs, want)
	}

	// A ref is escaped into the query.
	pc.reqs = nil
	pc.replies["GET /api/cli/platform/bcd/customers?ref=a%3Ab"] = pc.replies["GET /api/cli/platform/bcd/customers?ref=9999"]
	pc.run(t, runPlatformCustomersShowWithSession, "--platform", "bcd", "--ref", "a:b")
	if want := []string{"GET /api/cli/platform/bcd/customers?ref=a%3Ab"}; !reflect.DeepEqual(pc.reqs, want) {
		t.Fatalf("escaped ref: requests %v, want %v", pc.reqs, want)
	}
}

func TestPlatformCustomerFlagsNeedExactlyOneHandle(t *testing.T) {
	pc := newPlatformConsole(t, nil)
	for name, verb := range map[string]platformVerb{
		"show":   runPlatformCustomersShowWithSession,
		"update": runPlatformCustomersUpdateWithSession,
		"mint":   runPlatformCredentialsMintWithSession,
	} {
		if _, err := pc.run(t, verb, "--platform", "bcd", "--customer", "bdf", "--ref", "4812"); err == nil || err.Error() != cliPlatformCopyOneHandle {
			t.Errorf("%s with both: err = %v, want %q", name, err, cliPlatformCopyOneHandle)
		}
		if _, err := pc.run(t, verb, "--platform", "bcd"); err == nil || err.Error() != cliPlatformCopyNoHandle {
			t.Errorf("%s with neither: err = %v, want %q", name, err, cliPlatformCopyNoHandle)
		}
		if _, err := pc.run(t, verb, "--platform", "bcd", "--customer", "BAD!"); err == nil ||
			err.Error() != fmt.Sprintf(cliPlatformCopySqidInvalid, "--customer", "BAD!") {
			t.Errorf("%s with a bad sqid: err = %v", name, err)
		}
	}
	// Every verb needs --platform.
	for name, verb := range map[string]platformVerb{
		"create": runPlatformCustomersCreateWithSession,
		"list":   runPlatformCustomersListWithSession,
		"show":   runPlatformCustomersShowWithSession,
		"update": runPlatformCustomersUpdateWithSession,
		"mint":   runPlatformCredentialsMintWithSession,
	} {
		if _, err := pc.run(t, verb); err == nil ||
			err.Error() != fmt.Sprintf(cliPlatformCopySqidRequired, "--platform") {
			t.Errorf("%s without --platform: err = %v", name, err)
		}
	}
	if len(pc.reqs) != 0 {
		t.Fatalf("a refused flag set sent %v", pc.reqs)
	}
}

func TestPlatformCustomersUpdateSendsAndPrints(t *testing.T) {
	renamed := customerShop()
	renamed.Name, renamed.Plan = "corner-shop", "personal"
	pc := newPlatformConsole(t, map[string]platformDoorReply{
		"GET /api/cli/platform/bcd/customers/bdf":   {http.StatusOK, customerShop()},
		"PATCH /api/cli/platform/bcd/customers/bdf": {http.StatusOK, renamed},
	})
	got := pc.mustRun(t, runPlatformCustomersUpdateWithSession, "--platform", "bcd", "--customer", "bdf",
		"--name", "corner-shop", "--plan", "personal", "--reason", "upgraded")
	want := "shop (bdf) is now called corner-shop\ncorner-shop (bdf) is now on the personal plan\n"
	if got != want {
		t.Errorf("update printed %q, want %q", got, want)
	}
	if want := []string{"GET /api/cli/platform/bcd/customers/bdf", "PATCH /api/cli/platform/bcd/customers/bdf"}; !reflect.DeepEqual(pc.reqs, want) {
		t.Fatalf("requests %v, want %v", pc.reqs, want)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(pc.bodies[1]), &body); err != nil {
		t.Fatal(err)
	}
	if want := map[string]any{"name": "corner-shop", "plan": "personal", "reason": "upgraded"}; !reflect.DeepEqual(body, want) {
		t.Errorf("body %v, want %v", body, want)
	}

	// --ref resolves through the lookup, which already names the customer.
	pc.reqs, pc.bodies = nil, nil
	pc.replies["GET /api/cli/platform/bcd/customers?ref=4812"] = platformDoorReply{http.StatusOK, platformCustomerList{
		Platform: "bcd", MaxCustomers: 50, Count: 1, Customers: []platformCustomerView{customerShop()}}}
	got = pc.mustRun(t, runPlatformCustomersUpdateWithSession, "--platform", "bcd", "--ref", "4812", "--plan", "personal")
	if want := "corner-shop (bdf) is now on the personal plan\n"; got != want {
		t.Errorf("update --plan printed %q, want %q", got, want)
	}
	if want := []string{"GET /api/cli/platform/bcd/customers?ref=4812", "PATCH /api/cli/platform/bcd/customers/bdf"}; !reflect.DeepEqual(pc.reqs, want) {
		t.Fatalf("requests %v, want %v", pc.reqs, want)
	}
	if want := `{"plan":"personal"}`; strings.TrimSpace(pc.bodies[1]) != want {
		t.Errorf("body %s, want %s", pc.bodies[1], want)
	}
}

// mintReply is the fake console's credential: the customer's account and
// name ride on the reply (pre-flight C5).
func mintReply() platformCredentialReply {
	return platformCredentialReply{Token: "test-token-not-a-secret", Account: "bdf", Name: "shop", Role: "publish",
		ExpiresAt: time.Date(2026, time.November, 19, 15, 4, 0, 0, time.UTC)}
}

func TestPlatformCredentialsMintJSON(t *testing.T) {
	pc := newPlatformConsole(t, map[string]platformDoorReply{
		"POST /api/cli/platform/bcd/customers/bdf/credentials": {http.StatusCreated, mintReply()},
	})
	got := pc.mustRun(t, runPlatformCredentialsMintWithSession, "--platform", "bcd", "--customer", "bdf", "--json")
	var reply platformCredentialReply
	if err := json.Unmarshal([]byte(got), &reply); err != nil {
		t.Fatalf("--json printed %q: %v", got, err)
	}
	if want := mintReply(); reply.Token != want.Token || reply.Name != "shop" || reply.Account != "bdf" || !reply.ExpiresAt.Equal(want.ExpiresAt) {
		t.Errorf("--json reply %+v, want the fake's %+v", reply, want)
	}
	if !strings.HasPrefix(got, "{\n  \"") {
		t.Errorf("--json is not indented: %q", got)
	}
}

func TestPlatformCredentialsMintPrints(t *testing.T) {
	pc := newPlatformConsole(t, map[string]platformDoorReply{
		"POST /api/cli/platform/bcd/customers/bdf/credentials": {http.StatusCreated, mintReply()},
	})
	got := pc.mustRun(t, runPlatformCredentialsMintWithSession, "--platform", "bcd", "--customer", "bdf")
	want := `minted a publish credential for shop (bdf)
  valid until  19 November 2026 15:04 UTC
  token        test-token-not-a-secret
use it as CARLOS_SERVICE_TOKEN with --account bdf
`
	if got != want {
		t.Errorf("mint:\n%s\nwant the Task 1 mock:\n%s", got, want)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(pc.bodies[0]), &body); err != nil {
		t.Fatal(err)
	}
	if want := map[string]any{"role": "publish", "ttl_seconds": float64(3600)}; !reflect.DeepEqual(body, want) {
		t.Errorf("default body %v, want %v", body, want)
	}
}

// TestPlatformCredentialsMintPrintsDeploy: a deploy credential's line names
// the app in the customer (Paul, 2026-11-19).
func TestPlatformCredentialsMintPrintsDeploy(t *testing.T) {
	reply := mintReply()
	reply.Role, reply.App, reply.Rungs = "deploy", "site", []string{"edge"}
	pc := newPlatformConsole(t, map[string]platformDoorReply{
		"POST /api/cli/platform/bcd/customers/bdf/credentials": {http.StatusCreated, reply},
	})
	got := pc.mustRun(t, runPlatformCredentialsMintWithSession, "--platform", "bcd", "--customer", "bdf",
		"--role", "deploy", "--app", "site", "--rungs", "edge")
	want := `minted a deploy credential for app site in shop (bdf)
  valid until  19 November 2026 15:04 UTC
  token        test-token-not-a-secret
use it as CARLOS_SERVICE_TOKEN with --account bdf
`
	if got != want {
		t.Errorf("deploy mint:\n%s\nwant:\n%s", got, want)
	}
}

func TestPlatformCredentialsMintSendsTTL(t *testing.T) {
	pc := newPlatformConsole(t, map[string]platformDoorReply{
		"GET /api/cli/platform/bcd/customers?ref=4812": {http.StatusOK, platformCustomerList{Platform: "bcd", MaxCustomers: 50, Count: 1,
			Customers: []platformCustomerView{customerShop()}}},
		"POST /api/cli/platform/bcd/customers/bdf/credentials": {http.StatusCreated, mintReply()},
	})
	pc.mustRun(t, runPlatformCredentialsMintWithSession, "--platform", "bcd", "--ref", "4812",
		"--role", "deploy", "--app", "site", "--rungs", "dev, prod", "--ttl", "2h")
	if want := []string{"GET /api/cli/platform/bcd/customers?ref=4812", "POST /api/cli/platform/bcd/customers/bdf/credentials"}; !reflect.DeepEqual(pc.reqs, want) {
		t.Fatalf("requests %v, want %v", pc.reqs, want)
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(pc.bodies[1]), &body); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"role": "deploy", "app": "site", "rungs": []any{"dev", "prod"}, "ttl_seconds": float64(7200)}
	if !reflect.DeepEqual(body, want) {
		t.Errorf("body %v, want %v", body, want)
	}
}

// TestPlatformCredentialsMintNeverSendsZeroTTL: the door reads 0 as its
// default hour, so a --ttl that is 0, negative or under a second must not
// arrive as 0.
func TestPlatformCredentialsMintNeverSendsZeroTTL(t *testing.T) {
	for _, tc := range []struct {
		ttl  string
		want int64
	}{{"0", -1}, {"-5m", -1}, {"500ms", 1}, {"90s", 90}, {"24h", 86400}} {
		if got := platformTTLSeconds(mustDuration(t, tc.ttl)); got != tc.want {
			t.Errorf("--ttl %s sends %d, want %d", tc.ttl, got, tc.want)
		}
	}
}

func mustDuration(t *testing.T, s string) time.Duration {
	t.Helper()
	d, err := time.ParseDuration(s)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// TestPlatformCommandsNeedAConsole: in direct bucket mode every verb is
// refused with the platform refusal naming it, and -h is not an error.
func TestPlatformCommandsNeedAConsole(t *testing.T) {
	t.Setenv("CARLOS_DEPLOYMENT_DIR", t.TempDir())
	t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "")
	t.Setenv("CARLOS_SERVICE_TOKEN", "")
	for _, tc := range []struct {
		command string
		verb    platformVerb
		run     func([]string) error
		args    []string
	}{
		{"platform customers create", runPlatformCustomersCreateWithSession, runPlatformCustomersCreate, []string{"--name", "shop"}},
		{"platform customers list", runPlatformCustomersListWithSession, runPlatformCustomersList, nil},
		{"platform customers show", runPlatformCustomersShowWithSession, runPlatformCustomersShow, []string{"--customer", "bdf"}},
		{"platform customers update", runPlatformCustomersUpdateWithSession, runPlatformCustomersUpdate, []string{"--ref", "4812", "--plan", "free"}},
		{"platform credentials mint", runPlatformCredentialsMintWithSession, runPlatformCredentialsMint, []string{"--customer", "bdf"}},
	} {
		err := tc.verb(context.Background(), nil, append([]string{"--platform", "bcd"}, tc.args...), io.Discard)
		if want := fmt.Sprintf(cliPlatformCopyNeedsConsole, tc.command); err == nil || err.Error() != want {
			t.Errorf("%s: err = %v, want %q", tc.command, err, want)
		}
		if err := tc.run([]string{"-h"}); err != nil {
			t.Errorf("%s -h = %v, want nil (usage is not an error)", tc.command, err)
		}
	}
}

// TestPlatformCommandsWorkWithAServiceToken: CARLOS_SERVICE_TOKEN with
// CARLOS_CONSOLE is a session with no login, the platform's own servers'
// way in.
func TestPlatformCommandsWorkWithAServiceToken(t *testing.T) {
	var auth string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth = r.Header.Get("Authorization")
		json.NewEncoder(w).Encode(platformCustomerList{Platform: "bcd", MaxCustomers: 50, Customers: []platformCustomerView{}})
	}))
	t.Cleanup(ts.Close)
	t.Setenv("CARLOS_DEPLOYMENT_DIR", "")
	t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "")
	t.Setenv("CARLOS_SERVICE_TOKEN", "test-platform-token-not-a-secret")
	t.Setenv("CARLOS_CONSOLE", ts.URL)
	var out bytes.Buffer
	if err := runPlatformCustomersListWithSession(context.Background(), nil, []string{"--platform", "bcd", "--json"}, &out); err != nil {
		t.Fatal(err)
	}
	if auth != "Bearer test-platform-token-not-a-secret" {
		t.Errorf("Authorization %q, want the service token", auth)
	}
	if !strings.HasPrefix(out.String(), "{") {
		t.Errorf("--json output starts %q: no banner goes before the JSON", out.String())
	}
}
