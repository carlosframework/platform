package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/economics"
)

// TestBillPassPullsAndManualWins: billPass pulls current + previous month
// through the ceCosts seam and writes each SourceCostExplorer, then a
// manually-entered bill for the current month (written directly, the way
// the write doors this task adds do it) survives a second billPass run
// byte-identical — manual always wins over an automatic pull.
func TestBillPassPullsAndManualWins(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()
	now := time.Date(2026, 8, 11, 3, 0, 0, 0, time.UTC)

	fx.srv.ceCosts = func(ctx context.Context, start, end time.Time) (map[string]float64, error) {
		return map[string]float64{"AmazonEC2": 55.5}, nil
	}

	if err := fx.srv.billPass(ctx, now); err != nil {
		t.Fatal(err)
	}

	getBill := func(month string) economics.Bill {
		t.Helper()
		raw, _, err := fx.rel.Get(ctx, economics.BillKey(month))
		if err != nil {
			t.Fatalf("bill %s: %v", month, err)
		}
		var b economics.Bill
		if err := json.Unmarshal(raw, &b); err != nil {
			t.Fatal(err)
		}
		return b
	}

	for _, month := range []string{"2026-08", "2026-07"} {
		b := getBill(month)
		if b.Source != economics.SourceCostExplorer {
			t.Fatalf("%s source = %q, want %q", month, b.Source, economics.SourceCostExplorer)
		}
		if b.TotalUSD != 55.5 {
			t.Fatalf("%s total = %v, want 55.5", month, b.TotalUSD)
		}
		if b.Services["AmazonEC2"] != 55.5 {
			t.Fatalf("%s services = %v, want AmazonEC2=55.5", month, b.Services)
		}
	}

	// Write a manual bill for the current month straight to the bucket
	// (read-etag-then-put, since the object already exists from the pull
	// above), then confirm a second billPass run leaves it byte-identical.
	_, etag, err := fx.rel.Get(ctx, economics.BillKey("2026-08"))
	if err != nil {
		t.Fatal(err)
	}
	manual := economics.Bill{Schema: 1, Month: "2026-08", TotalUSD: 999, Source: economics.SourceManual}
	manualRaw, err := json.Marshal(manual)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(ctx, economics.BillKey("2026-08"), manualRaw, etag); err != nil {
		t.Fatal(err)
	}

	if err := fx.srv.billPass(ctx, now); err != nil {
		t.Fatal(err)
	}
	after, _, err := fx.rel.Get(ctx, economics.BillKey("2026-08"))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(manualRaw) {
		t.Fatalf("manual bill overwritten by billPass:\n got  %s\n want %s", after, manualRaw)
	}
}

// TestBillPassNoCEIsQuiet: a ceCosts failure (no IAM grant, network down,
// whatever) degrades billPass to a logged no-op — never a fatal error, and
// never a written bill for either month.
func TestBillPassNoCEIsQuiet(t *testing.T) {
	fx := newConsoleFixture(t)
	ctx := context.Background()
	now := time.Date(2026, 8, 11, 3, 0, 0, 0, time.UTC)

	fx.srv.ceCosts = func(ctx context.Context, start, end time.Time) (map[string]float64, error) {
		return nil, errors.New("AccessDeniedException: user is not authorized")
	}

	if err := fx.srv.billPass(ctx, now); err != nil {
		t.Fatal(err)
	}
	for _, month := range []string{"2026-08", "2026-07"} {
		if _, _, err := fx.rel.Get(ctx, economics.BillKey(month)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("bill %s written despite a ceCosts failure: err=%v", month, err)
		}
	}
}

// TestScenarioSaveGateAndValidation pins the gate order (session ->
// IsOperator -> byte-identical 404, matching TestFleetOperatorOnly's
// comparison shape) BEFORE csrf, then bad-JSON and happy-path behaviour.
func TestScenarioSaveGateAndValidation(t *testing.T) {
	fx := newConsoleFixture(t)

	out := newBrowser(t)
	_, _, bodyGhost := get(t, out, fx.ts.URL+"/this-route-does-not-exist")

	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)
	sc := economics.DefaultScenario()
	scRaw, err := json.Marshal(sc)
	if err != nil {
		t.Fatal(err)
	}

	// Signed in, owns kass, but is not an operator: the same 404 a missing
	// route gets.
	form := url.Values{"csrf": {csrf}, "name": {"launch"}, "scenario": {string(scRaw)}}
	if status, _, body := postForm(t, c, fx.ts.URL+"/fleet/economics/scenarios", form); status != http.StatusNotFound || body != bodyGhost {
		t.Fatalf("non-operator scenario save = %d %q, want the same 404 as a missing route (%q)", status, body, bodyGhost)
	}

	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}

	// Bad JSON: a 4xx, and nothing gets written.
	badForm := url.Values{"csrf": {csrf}, "name": {"launch"}, "scenario": {"{not valid json"}}
	if status, _, _ := postForm(t, c, fx.ts.URL+"/fleet/economics/scenarios", badForm); status < 400 || status >= 500 {
		t.Fatalf("bad scenario JSON = %d, want 4xx", status)
	}
	if _, _, err := fx.rel.Get(context.Background(), economics.ScenarioKey("launch")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a bad-JSON scenario save still wrote a scenario object")
	}

	// Valid scenario + activate=1: both objects land, Active.Name is right.
	okForm := url.Values{"csrf": {csrf}, "name": {"launch"}, "scenario": {string(scRaw)}, "activate": {"1"}}
	status, loc, _ := postForm(t, c, fx.ts.URL+"/fleet/economics/scenarios", okForm)
	if status != http.StatusSeeOther || loc != "/fleet/economics" {
		t.Fatalf("valid scenario save = %d -> %q, want 303 -> /fleet/economics", status, loc)
	}
	raw, _, err := fx.rel.Get(context.Background(), economics.ScenarioKey("launch"))
	if err != nil {
		t.Fatal(err)
	}
	var saved economics.Scenario
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Name != "launch" {
		t.Fatalf("saved scenario name = %q, want %q (form name must win over the JSON body's)", saved.Name, "launch")
	}
	activeRaw, _, err := fx.rel.Get(context.Background(), economics.ActiveKey)
	if err != nil {
		t.Fatal(err)
	}
	var active economics.Active
	if err := json.Unmarshal(activeRaw, &active); err != nil {
		t.Fatal(err)
	}
	if active.Name != "launch" {
		t.Fatalf("active.Name = %q, want %q", active.Name, "launch")
	}
}

// TestAPIBillDoor: the CLI's bearer door mirrors the console form's gate
// order (cliUser -> IsOperator -> byte-identical 404) and manual-write
// semantics.
func TestAPIBillDoor(t *testing.T) {
	fx := newConsoleFixture(t)
	token := cliToken(t, fx, "paul@keymail.dev", "code-apibill")

	body := `{"month":"2026-08","total_usd":123.45,"services":{"AmazonEC2":55.0}}`

	ghostStatus, ghostBody := postBody(t, fx.ts.URL+"/this-api-route-does-not-exist", token, body)
	status, out := postBody(t, fx.ts.URL+"/api/economics/bill", token, body)
	if status != http.StatusNotFound || status != ghostStatus || string(out) != string(ghostBody) {
		t.Fatalf("non-operator api bill = %d %q, want the same 404 as a missing route (%d %q)", status, out, ghostStatus, ghostBody)
	}

	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}

	status, out = postBody(t, fx.ts.URL+"/api/economics/bill", token, body)
	if status != http.StatusOK {
		t.Fatalf("operator api bill = %d %s, want 200", status, out)
	}
	var b economics.Bill
	if err := json.Unmarshal(out, &b); err != nil {
		t.Fatalf("bill response: %v (%s)", err, out)
	}
	if b.Month != "2026-08" || b.TotalUSD != 123.45 || b.Source != economics.SourceManual {
		t.Fatalf("bill response = %+v", b)
	}

	raw, _, err := fx.rel.Get(context.Background(), economics.BillKey("2026-08"))
	if err != nil {
		t.Fatal(err)
	}
	var stored economics.Bill
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	if stored.Source != economics.SourceManual || stored.TotalUSD != 123.45 || stored.Services["AmazonEC2"] != 55.0 {
		t.Fatalf("stored bill = %+v", stored)
	}
}
