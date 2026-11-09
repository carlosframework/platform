package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
)

func TestBillingCLIProblemsAndClose(t *testing.T) {
	var paths []string
	var closeBody map[string]string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.RequestURI())
		switch {
		case r.Method == http.MethodGet:
			io.WriteString(w, `[{"id":7,"account":"bab","subscription":"sub_1","reason":"unrecognised","detail":"price x is not in the price map","opened_at":"2026-10-25T12:00:00Z"}]`)
		case r.Method == http.MethodPost:
			_ = json.NewDecoder(r.Body).Decode(&closeBody)
			io.WriteString(w, `{"id":7,"account":"bab","subscription":"sub_1","reason":"unrecognised","detail":"","opened_at":"2026-10-25T12:00:00Z","closed_at":"2026-10-25T13:00:00Z","closed_by":"ops@example.com","note":"refunded"}`)
		}
	}))
	defer ts.Close()
	s := newTestSession(ts.URL)

	var out bytes.Buffer
	if err := runBillingWithSession(context.Background(), s, []string{"problems"}, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"7", "bab", "unrecognised", "sub_1", "2026-10-25 12:00", "price x is not in the price map"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("problems output lacks %q:\n%s", want, out.String())
		}
	}
	if err := runBillingWithSession(context.Background(), s, []string{"problems", "-all"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := runBillingWithSession(context.Background(), s, []string{"close", "-id", "7", "-note", "refunded"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	want := []string{"GET /api/cli/billing/problems", "GET /api/cli/billing/problems?all=1", "POST /api/cli/billing/problems/7/close"}
	if strings.Join(paths, "|") != strings.Join(want, "|") {
		t.Fatalf("paths %v, want %v", paths, want)
	}
	if closeBody["note"] != "refunded" {
		t.Fatalf("close body %v", closeBody)
	}

	hits := len(paths)
	err := runBillingWithSession(context.Background(), s, []string{"close", "-id", "7"}, io.Discard)
	if err == nil || err.Error() != cliBillingCopyNoteRequired {
		t.Fatalf("missing -note: %v, want %q", err, cliBillingCopyNoteRequired)
	}
	if err := runBillingWithSession(context.Background(), s, []string{"close", "-note", "x"}, io.Discard); err == nil {
		t.Fatal("missing -id accepted")
	}
	if len(paths) != hits {
		t.Fatal("a refused command reached the console")
	}
}

func TestBillingCLINoProblems(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `[]`) }))
	defer ts.Close()
	var out bytes.Buffer
	if err := runBillingWithSession(context.Background(), newTestSession(ts.URL), []string{"problems"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), cliBillingCopyNoProblems) {
		t.Fatalf("output %q", out.String())
	}
}

func TestBillingCLIHouse(t *testing.T) {
	var paths []string
	var bodies []map[string]any
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.RequestURI())
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		bodies = append(bodies, b)
		io.WriteString(w, `{"account":"bab","house":`+map[bool]string{true: "true", false: "false"}[b["on"] == true]+`}`)
	}))
	defer ts.Close()
	s := newTestSession(ts.URL)

	var out bytes.Buffer
	if err := runBillingWithSession(context.Background(), s, []string{"house", "-account", "bab", "-on", "-note", "founders"}, &out); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf(cliBillingCopyHouseOn, "bab"); !strings.Contains(out.String(), want) {
		t.Fatalf("on output %q lacks %q", out.String(), want)
	}
	out.Reset()
	if err := runBillingWithSession(context.Background(), s, []string{"house", "-account", "bab", "-off", "-note", "paying now"}, &out); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf(cliBillingCopyHouseOff, "bab"); !strings.Contains(out.String(), want) {
		t.Fatalf("off output %q lacks %q", out.String(), want)
	}
	if strings.Join(paths, "|") != "POST /api/cli/billing/house|POST /api/cli/billing/house" {
		t.Fatalf("paths %v", paths)
	}
	if bodies[0]["on"] != true || bodies[0]["account"] != "bab" || bodies[0]["note"] != "founders" || bodies[1]["on"] != false {
		t.Fatalf("bodies %v", bodies)
	}

	// Neither flag, both flags, no account and no note are usage errors that
	// never reach the console.
	hits := len(paths)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"house", "-account", "bab", "-note", "x"}, cliBillingCopyHouseOnOff},
		{[]string{"house", "-account", "bab", "-on", "-off", "-note", "x"}, cliBillingCopyHouseOnOff},
		{[]string{"house", "-on", "-note", "x"}, cliBillingCopyHouseAccount},
		{[]string{"house", "-account", "bab", "-on"}, cliBillingCopyHouseNoteRequired},
	} {
		err := runBillingWithSession(context.Background(), s, c.args, io.Discard)
		if err == nil || err.Error() != c.want {
			t.Errorf("%v: %v, want %q", c.args, err, c.want)
		}
	}
	if len(paths) != hits {
		t.Fatal("a refused command reached the console")
	}
}

func TestBillingRevenueCLI(t *testing.T) {
	var paths []string
	reply := `{"arr":{"available":true,"by_currency":{"eur":240000,"usd":280000},"eur":490000,"rate_day":"2026-11-06"},` +
		`"mrr":{"available":true,"eur":40833},"paying":{"available":true,"count":2},"attention":{"available":true,"count":1},` +
		`"groups":{"available":true,"counts":{"free":30,"house":2,"ours":1,"paying":2,"sponsored":3}},"accounts":38,"test_mode":false}`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.RequestURI())
		io.WriteString(w, reply)
	}))
	defer ts.Close()
	s := newTestSession(ts.URL)

	var out bytes.Buffer
	if err := runBillingWithSession(context.Background(), s, []string{"revenue"}, &out); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"arr  " + fmt.Sprintf(cliBillingCopyARR, "€4,900.00", "€2,400.00 + $2,800.00") + fmt.Sprintf(cliBillingCopyRateDay, "2026-11-06"),
		"mrr  " + fmt.Sprintf(cliBillingCopyMRR, "€408.33") + fmt.Sprintf(cliBillingCopyRateDay, "2026-11-06"),
		"paying  " + fmt.Sprintf(cliBillingCopyPaying, 2, 38),
		"needs attention  " + fmt.Sprintf(cliBillingCopyAttention, 1),
		"groups  " + fmt.Sprintf(cliBillingCopyGroups, 2, 30, 3, 2, 1),
	}
	if got := strings.Split(strings.TrimRight(out.String(), "\n"), "\n"); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("revenue:\n%s\nwant\n%s", out.String(), strings.Join(want, "\n"))
	}
	if strings.Join(paths, "|") != "GET /api/cli/billing/revenue" {
		t.Fatalf("paths %v", paths)
	}

	// Every figure refused, one per reason, in test mode.
	reply = `{"arr":{"available":false,"why":"facts"},"mrr":{"available":false,"why":"payments"},` +
		`"paying":{"available":false,"why":"rates"},"attention":{"available":false,"why":"amounts"},` +
		`"groups":{"available":false,"why":"facts"},"accounts":38,"test_mode":true}`
	out.Reset()
	if err := runBillingWithSession(context.Background(), s, []string{"revenue"}, &out); err != nil {
		t.Fatal(err)
	}
	na := func(why string) string { return fmt.Sprintf(cliBillingCopyNotAvailable, why) }
	want = []string{
		cliBillingCopyTestMode,
		"arr  " + na(cliBillingCopyWhyFacts),
		"mrr  " + na(cliBillingCopyWhyPayments),
		"paying  " + na(cliBillingCopyWhyRates),
		"needs attention  " + na(cliBillingCopyWhyAmounts),
		"groups  " + na(cliBillingCopyWhyFacts),
	}
	if got := strings.TrimRight(out.String(), "\n"); got != strings.Join(want, "\n") {
		t.Fatalf("refused:\n%s\nwant\n%s", got, strings.Join(want, "\n"))
	}
	// An all-euro total converts nothing: no rate clause on ARR or MRR.
	reply = `{"arr":{"available":true,"by_currency":{"eur":240000},"eur":240000,"rate_day":"2026-11-06"},` +
		`"mrr":{"available":true,"eur":20000},"paying":{"available":true,"count":1},"attention":{"available":true,"count":0},` +
		`"groups":{"available":true,"counts":{"free":36,"house":0,"ours":1,"paying":1,"sponsored":0}},"accounts":38,"test_mode":false}`
	out.Reset()
	if err := runBillingWithSession(context.Background(), s, []string{"revenue"}, &out); err != nil {
		t.Fatal(err)
	}
	got := strings.Split(out.String(), "\n")
	if want := "arr  " + fmt.Sprintf(cliBillingCopyARR, "€2,400.00", "€2,400.00"); got[0] != want {
		t.Errorf("all-euro arr = %q, want %q", got[0], want)
	}
	if want := "mrr  " + fmt.Sprintf(cliBillingCopyMRR, "€200.00"); got[1] != want {
		t.Errorf("all-euro mrr = %q, want %q", got[1], want)
	}
	// No paying amounts yet: the breakdown is the euro zero, never "()".
	reply = `{"arr":{"available":true,"by_currency":{},"eur":0,"rate_day":"2026-11-06"},` +
		`"mrr":{"available":true,"eur":0},"paying":{"available":true,"count":0},"attention":{"available":true,"count":0},` +
		`"groups":{"available":true,"counts":{"free":37,"house":0,"ours":1,"paying":0,"sponsored":0}},"accounts":38,"test_mode":false}`
	for _, r := range []string{reply, strings.Replace(reply, `"by_currency":{},`, ``, 1)} {
		reply = r
		out.Reset()
		if err := runBillingWithSession(context.Background(), s, []string{"revenue"}, &out); err != nil {
			t.Fatal(err)
		}
		got = strings.Split(out.String(), "\n")
		if want := "arr  " + fmt.Sprintf(cliBillingCopyARR, "€0.00", "€0.00"); got[0] != want {
			t.Errorf("no amounts: arr = %q, want %q", got[0], want)
		}
	}
	if err := runBillingWithSession(context.Background(), s, []string{"revenue", "extra"}, io.Discard); err == nil {
		t.Fatal("an extra argument was accepted")
	}
}

// billingFeeRowJSON is a fee movement's row as the payments door sends
// it: built from billing.FeePayment, the shape the reconcile records.
func billingFeeRowJSON(t *testing.T, m billing.Movement) string {
	t.Helper()
	p := billing.FeePayment(m, true)
	b, err := json.Marshal(billingPaymentReply{Movement: p.Movement, Source: p.Source, At: p.At, Kind: string(p.Kind),
		Reason: p.Reason, Amount: p.Amount, Tax: p.Tax, Currency: p.Currency, Settled: p.Settled, Fee: p.Fee,
		SettledCurrency: p.SettledCurrency})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestBillingPaymentsCLI(t *testing.T) {
	var paths []string
	reply := `{"available":true,"test_mode":false,"payments":[{"movement":"mv_2","source":"re_1","at":"2026-11-06T09:30:00Z","account":"bab","kind":"refund","reason":"renewal","detail":"","amount":-1200,"tax":-200,"currency":"usd","settled":-1071,"fee":0,"settled_currency":"eur"},` +
		`{"movement":"mv_1","source":"ch_1","at":"2026-11-02T08:00:00Z","account":"","kind":"once_off","reason":"domain","detail":"shop.example.com","amount":240000,"tax":0,"currency":"eur","settled":240000,"fee":3500,"settled_currency":"eur"},` +
		billingFeeRowJSON(t, billing.Movement{ID: "mv_0", Kind: billing.MovementFee, Amount: -500, Currency: "eur",
			At: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)}) + `,` +
		`{"movement":"mv_s","source":"ch_s","at":"2026-11-01T00:00:00Z","account":"shop","kind":"subscription","reason":"first","detail":"","amount":1200,"tax":200,"currency":"gbp","settled":1150,"fee":40,"settled_currency":"eur"}]}`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.Method+" "+r.URL.RequestURI())
		io.WriteString(w, reply)
	}))
	defer ts.Close()
	s := newTestSession(ts.URL)

	var out bytes.Buffer
	if err := runBillingWithSession(context.Background(), s, []string{"payments"}, &out); err != nil {
		t.Fatal(err)
	}
	want := []string{
		cliBillingCopyPaymentsHeader,
		"2026-11-06 09:30  bab  " + cliBillingCopyKindRefund + "  renewal  -$12.00  -$2.00  -€10.71  €0.00",
		"2026-11-02 08:00  " + cliBillingCopyUnmatched + "  " + cliBillingCopyKindOnceOff + "  domain  €2,400.00  €0.00  €2,400.00  €35.00  shop.example.com",
		"2026-11-01 00:00  " + cliBillingCopyUnmatched + "  " + cliBillingCopyKindFee + "  other  -€5.00  €0.00  -€5.00  €0.00",
		"2026-11-01 00:00  shop  " + cliBillingCopyKindSubscription + "  first  £12.00  £2.00  €11.50  €0.40",
	}
	if got := strings.TrimRight(out.String(), "\n"); got != strings.Join(want, "\n") {
		t.Fatalf("payments:\n%s\nwant\n%s", got, strings.Join(want, "\n"))
	}

	if err := runBillingWithSession(context.Background(), s, []string{"payments", "-month", "2026-11", "-kind", "once-off"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := runBillingWithSession(context.Background(), s, []string{"payments", "-kind", "unmatched"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	wantPaths := []string{"GET /api/cli/billing/payments", "GET /api/cli/billing/payments?kind=once_off&month=2026-11",
		"GET /api/cli/billing/payments?kind=unmatched"}
	if strings.Join(paths, "|") != strings.Join(wantPaths, "|") {
		t.Fatalf("paths %v, want %v", paths, wantPaths)
	}

	reply = `{"available":true,"test_mode":false,"payments":[]}`
	out.Reset()
	if err := runBillingWithSession(context.Background(), s, []string{"payments"}, &out); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimRight(out.String(), "\n"); got != cliBillingCopyNoPayments {
		t.Fatalf("empty: %q, want %q", got, cliBillingCopyNoPayments)
	}

	// Test mode says so first. A record that has not caught up lists
	// nothing and says why, never "no payments to show".
	reply = `{"available":true,"test_mode":true,"payments":[]}`
	out.Reset()
	if err := runBillingWithSession(context.Background(), s, []string{"payments"}, &out); err != nil {
		t.Fatal(err)
	}
	if got, want := strings.TrimRight(out.String(), "\n"), cliBillingCopyTestMode+"\n"+cliBillingCopyNoPayments; got != want {
		t.Fatalf("test mode: %q, want %q", got, want)
	}
	reply = `{"available":false,"why":"payments","test_mode":true}`
	out.Reset()
	if err := runBillingWithSession(context.Background(), s, []string{"payments"}, &out); err != nil {
		t.Fatal(err)
	}
	if got, want := strings.TrimRight(out.String(), "\n"),
		cliBillingCopyTestMode+"\n"+fmt.Sprintf(cliBillingCopyNotAvailable, cliBillingCopyWhyPayments); got != want {
		t.Fatalf("not caught up: %q, want %q", got, want)
	}
	reply = `{"available":false,"why":"payments","test_mode":false}`
	out.Reset()
	if err := runBillingWithSession(context.Background(), s, []string{"payments"}, &out); err != nil {
		t.Fatal(err)
	}
	if got, want := strings.TrimRight(out.String(), "\n"), fmt.Sprintf(cliBillingCopyNotAvailable, cliBillingCopyWhyPayments); got != want {
		t.Fatalf("not caught up, live: %q, want %q", got, want)
	}

	// A bad -month or -kind never reaches the console.
	hits := len(paths)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"payments", "-month", "2026-13"}, cliBillingCopyMonthFormat},
		{[]string{"payments", "-month", "2026-1"}, cliBillingCopyMonthFormat},
		{[]string{"payments", "-kind", "once_off"}, cliBillingCopyKindFormat},
		{[]string{"payments", "-kind", "all"}, cliBillingCopyKindFormat},
	} {
		err := runBillingWithSession(context.Background(), s, c.args, io.Discard)
		if err == nil || err.Error() != c.want {
			t.Errorf("%v: %v, want %q", c.args, err, c.want)
		}
	}
	if len(paths) != hits {
		t.Fatal("a refused command reached the console")
	}
}

func TestFormatMinor(t *testing.T) {
	for _, c := range []struct {
		minor    int64
		currency string
		want     string
	}{
		{0, "eur", "€0.00"},
		{5, "eur", "€0.05"},
		{240000, "eur", "€2,400.00"},
		{123456789, "usd", "$1,234,567.89"},
		{-1071, "eur", "-€10.71"},
		{1200, "gbp", "£12.00"},
		{1200, "chf", "CHF 12.00"},
		{1200, "jpy", "JPY 1,200"},
		{-1234567, "krw", "-KRW 1,234,567"},
		{5, "xof", "XOF 5"},
		{0, "clp", "CLP 0"},
	} {
		if got := formatMinor(c.minor, c.currency); got != c.want {
			t.Errorf("formatMinor(%d, %s) = %q, want %q", c.minor, c.currency, got, c.want)
		}
	}
}
