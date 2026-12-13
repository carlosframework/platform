package console

import (
	"encoding/json"
	"fmt"
	"html"
	"math"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// economicsGet signs the operator in over the golden world and returns the
// /fleet/economics body.
func economicsGet(t *testing.T) string {
	t.Helper()
	fx := newConsoleFixture(t)
	seedEconomicsGolden(t, fx)
	c := signInPaul(t, fx)
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	status, _, body := get(t, c, fx.ts.URL+"/fleet/economics")
	if status != 200 {
		t.Fatalf("/fleet/economics = %d, want 200:\n%s", status, body)
	}
	return body
}

// modelCell returns the text of the Model vs. bill value cell with id.
func modelCell(t *testing.T, body, id string) string {
	t.Helper()
	m := regexp.MustCompile(`id="` + id + `"[^>]*>([^<]*)<`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("no cell id=%q in the page", id)
	}
	return html.UnescapeString(m[1])
}

// TestEconomicsModelS3RequestsNotMeasured: O1.10 option A. The S3 requests
// row says it is not measured, edge HTTP requests are a count and not a
// price, the requests knob is gone, and the model total is the sum of the
// priced rows only.
func TestEconomicsModelS3RequestsNotMeasured(t *testing.T) {
	body := economicsGet(t)

	// econ.model.s3requests.value
	if got := modelCell(t, body, "model-s3-requests"); got != "Not measured" {
		t.Errorf("model-s3-requests = %q, want %q", got, "Not measured")
	}

	raw := regexp.MustCompile(`id="econ-data">([^<]*)<`).FindStringSubmatch(body)
	if raw == nil {
		t.Fatal("no econ-data payload")
	}
	var payload struct {
		Meters map[string]map[string]float64 `json:"meters"`
	}
	if err := json.Unmarshal([]byte(html.UnescapeString(raw[1])), &payload); err != nil {
		t.Fatal(err)
	}
	var k float64
	for _, mm := range payload.Meters {
		k += mm["requests_1k"]
	}
	if k <= 0 {
		t.Fatalf("golden world has requests_1k %v, want some", k)
	}
	// econ.model.http.value, in the row labelled econ.model.http.label
	want := fmt.Sprintf("%.1f thousand, not priced", k)
	if got := modelCell(t, body, "model-http"); got != want {
		t.Errorf("model-http = %q, want %q", got, want)
	}
	if !strings.Contains(body, ">HTTP requests at the edge<") {
		t.Error("the HTTP row's label is missing")
	}
	if strings.Contains(body, "knob-requests-per-1k-usd") {
		t.Error("the page still has the requests knob")
	}

	cash := func(id string) float64 {
		s := modelCell(t, body, id)
		v, err := strconv.ParseFloat(strings.NewReplacer("$", "", ",", "").Replace(s), 64)
		if err != nil {
			t.Fatalf("%s = %q: %v", id, s, err)
		}
		return v
	}
	var sum float64
	for _, id := range []string{"model-ec2", "model-ebs", "model-s3-storage", "model-egress", "model-backhaul", "model-overheads"} {
		sum += cash(id)
	}
	if got := cash("model-total"); math.Abs(got-sum) > 0.0151 {
		t.Errorf("model total %.2f, the other rows sum to %.2f", got, sum)
	}
}

// TestEconomicsJSHasNoRequestPricing: neither the page's JS twin nor its
// knobs price HTTP requests. RateCard.RequestsPer1kUSD survives only in the
// saved-scenario JSON, which the page does not read back into a knob.
func TestEconomicsJSHasNoRequestPricing(t *testing.T) {
	body := economicsGet(t)
	i := strings.Index(body, `id="econ-data"`)
	js := body[i:]
	// The payload's scenario still carries the saved rate (it must decode);
	// the script after it must never touch it.
	j := strings.Index(js, "<script>")
	if j < 0 {
		t.Fatal("no inline script after the payload")
	}
	js = js[j:]
	for _, bad := range []string{"requests_per_1k_usd", "s3requests", "RequestsPer1k", "knob-requests"} {
		if strings.Contains(js, bad) {
			t.Errorf("the page's JS contains %q", bad)
		}
	}
}
