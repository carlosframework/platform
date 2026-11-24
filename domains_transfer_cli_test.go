package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const transferTestCode = "Xy7-secret-CODE-9"

// transferTestServer is a console with the transfer check, the given start
// and the purchase status door for t1. A nil start answers t1's Checkout.
// Every start body is recorded.
type transferTestServer struct {
	*httptest.Server
	mu     sync.Mutex
	starts []map[string]any
	checks []map[string]any
}

func newTransferTestServer(t *testing.T, start, status http.HandlerFunc) *transferTestServer {
	t.Helper()
	ts := &transferTestServer{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+buyTestPath+"/transfers/check", func(w http.ResponseWriter, r *http.Request) {
		var in map[string]any
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in["name"] != "shop.com" {
			t.Errorf("check body: %+v, %v", in, err)
		}
		if _, ok := in["auth_code"]; ok {
			t.Error("the check was sent the transfer code")
		}
		ts.mu.Lock()
		ts.checks = append(ts.checks, in)
		ts.mu.Unlock()
		fmt.Fprint(w, `{"domain":"shop.com","price":1200,"currency":"usd","nameservers":["ns1.example-dns.test","ns2.example-dns.test"]}`)
	})
	mux.HandleFunc("POST "+buyTestPath+"/transfers", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery != "" && strings.Contains(r.URL.RawQuery, transferTestCode) {
			t.Error("the transfer code is in the URL")
		}
		var in map[string]any
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Errorf("start body: %v", err)
		}
		ts.mu.Lock()
		ts.starts = append(ts.starts, in)
		ts.mu.Unlock()
		if start != nil {
			start(w, r)
			return
		}
		fmt.Fprint(w, `{"id":"t1","checkout_url":"https://checkout.example/t1","state":"awaiting_payment"}`)
	})
	if status != nil {
		mux.HandleFunc("GET "+buyTestPath+"/purchases/t1", status)
	}
	ts.Server = httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

func (ts *transferTestServer) startBodies() []map[string]any {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	return append([]map[string]any(nil), ts.starts...)
}

// transferTestContact is a contact file the tests register to.
func transferTestContact(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "contact.json")
	writeTransferTestFile(t, path, `{"first_name":"Jane","last_name":"Buyer","email":"buyer@example.test","phone_country_code":"353","phone":"871234567","street":"Main Street","city":"Dublin","postal_code":"D01 A123","country":"IE"}`)
	return path
}

func writeTransferTestFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func transferTestOptions(t *testing.T, out *bytes.Buffer) domainTransferOptions {
	now := time.Unix(1700000000, 0)
	return domainTransferOptions{authCode: transferTestCode, yes: true, contactFile: transferTestContact(t),
		in: strings.NewReader(""), out: out,
		now:  func() time.Time { return now },
		wait: func(ctx context.Context, d time.Duration) error { now = now.Add(d); return ctx.Err() },
	}
}

// runTransferTestCommand runs the binary's domains transfer against base,
// with stdin.
func runTransferTestCommand(t *testing.T, base, stdin string, args ...string) (string, error) {
	t.Helper()
	bin := buildCarlos(t)
	scratch := t.TempDir()
	creds := filepath.Join(scratch, "credentials")
	writeTestCredential(t, creds, base)
	argv := append([]string{"domains", "transfer", "shop.com", "--account", "bab", "--console", base}, args...)
	cmd := exec.Command(bin, argv...)
	cmd.Dir = scratch
	cmd.Stdin = strings.NewReader(stdin)
	cmd.Env = carlosTestEnv(t, "CARLOS_CREDENTIALS="+creds, "CARLOS_DEPLOYMENT_BUCKET=", "CARLOS_DEPLOYMENT_DIR=", "CARLOS_CONFIG=")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// TestDomainsTransferPrintsNameserversAndCheckout: the price and the
// nameservers the domain keeps come before anything is started; the start
// sends the code, the contact and the confirmed price in its body; the
// Checkout link is printed.
func TestDomainsTransferPrintsNameserversAndCheckout(t *testing.T) {
	ts := newTransferTestServer(t, nil, nil)
	var out bytes.Buffer
	o := transferTestOptions(t, &out)
	o.noWait = true
	if err := domainsTransfer(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop.com", o); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{"shop.com", "12", "USD", "ns1.example-dns.test", "ns2.example-dns.test", "transfer id: t1", "https://checkout.example/t1"} {
		if !strings.Contains(got, want) {
			t.Fatalf("output lacks %q:\n%s", want, got)
		}
	}
	if strings.Index(got, "ns1.example-dns.test") > strings.Index(got, "https://checkout.example/t1") {
		t.Fatalf("the nameservers come after the Checkout link:\n%s", got)
	}
	starts := ts.startBodies()
	if len(starts) != 1 {
		t.Fatalf("%d starts", len(starts))
	}
	in := starts[0]
	contact, _ := in["contact"].(map[string]any)
	if in["name"] != "shop.com" || in["auth_code"] != transferTestCode || in["currency"] != "usd" || in["price"] != float64(1200) || contact["country"] != "IE" {
		t.Fatalf("start body %+v", in)
	}
	if ts.checks[0]["country"] != "IE" {
		t.Fatalf("the check priced for %v, not the contact's country", ts.checks[0]["country"])
	}

	// Without --yes on a terminal it asks first; no is no start.
	ts2 := newTransferTestServer(t, nil, nil)
	out.Reset()
	o = transferTestOptions(t, &out)
	o.yes, o.terminal, o.in = false, true, strings.NewReader("n\n")
	if err := domainsTransfer(context.Background(), newTestSession(ts2.URL), apiAcct{Seg: "bab"}, "shop.com", o); err != nil {
		t.Fatal(err)
	}
	if len(ts2.startBodies()) != 0 || !strings.Contains(out.String(), "ns1.example-dns.test") {
		t.Fatalf("declined: %d starts\n%s", len(ts2.startBodies()), &out)
	}
	// Not a terminal and no --yes: refused before any start.
	o = transferTestOptions(t, &out)
	o.yes = false
	if err := domainsTransfer(context.Background(), newTestSession(ts2.URL), apiAcct{Seg: "bab"}, "shop.com", o); err == nil || len(ts2.startBodies()) != 0 {
		t.Fatalf("non-terminal without --yes: %v, %d starts", err, len(ts2.startBodies()))
	}
}

// TestDomainsTransferReadsAuthCodeFromStdin: --auth-code - reads one line
// from stdin, and only that line is the code. An empty line starts
// nothing.
func TestDomainsTransferReadsAuthCodeFromStdin(t *testing.T) {
	ts := newTransferTestServer(t, nil, nil)
	contact := transferTestContact(t)
	out, err := runTransferTestCommand(t, ts.URL, transferTestCode+"\nsecond line\n", "--auth-code", "-", "--contact-file", contact, "--yes", "--no-wait")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	starts := ts.startBodies()
	if len(starts) != 1 || starts[0]["auth_code"] != transferTestCode {
		t.Fatalf("starts %+v\n%s", starts, out)
	}
	if strings.Contains(out, transferTestCode) || !strings.Contains(out, "https://checkout.example/t1") {
		t.Fatalf("output:\n%s", out)
	}
	for _, stdin := range []string{"", "\n", "   \n"} {
		out, err := runTransferTestCommand(t, ts.URL, stdin, "--auth-code", "-", "--contact-file", contact, "--yes", "--no-wait")
		if err == nil || len(ts.startBodies()) != 1 {
			t.Fatalf("stdin %q: %v, %d starts\n%s", stdin, err, len(ts.startBodies()), out)
		}
	}
	// No --auth-code at all is the usage.
	out, err = runTransferTestCommand(t, ts.URL, "", "--contact-file", contact, "--yes")
	if err == nil || !strings.Contains(out, "usage: carlos domains transfer") || len(ts.startBodies()) != 1 {
		t.Fatalf("no code: %v\n%s", err, out)
	}
}

// TestDomainsTransferWaitsToDoneOrFailed: after Checkout it polls the
// purchase status door, printing each new state and stage once, and ends
// at done (never waiting for the domain to go live: its DNS is elsewhere)
// or with an error at failed, expired or unpaid. While the current
// registrar has it, it polls less often.
func TestDomainsTransferWaitsToDoneOrFailed(t *testing.T) {
	type poll struct{ state, stage string }
	done := []poll{
		{"awaiting_payment", "awaiting"}, {"authorised", "sending"}, {"transfer_submitting", "waiting"},
		{"transfer_pending", "waiting"}, {"transfer_pending", "waiting"}, {"transfer_pending", "arrived"},
		{"captured", "arrived"}, {"done", "done"},
	}
	n := 0
	ts := newTransferTestServer(t, nil, func(w http.ResponseWriter, r *http.Request) {
		if n >= len(done) {
			t.Error("polled past done")
			http.Error(w, "too many polls", 500)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"id": "t1", "kind": "transfer", "domain": "shop.com", "state": done[n].state, "stage": done[n].stage, "pointed": false})
		n++
	})
	var out bytes.Buffer
	o := transferTestOptions(t, &out)
	var delays []time.Duration
	wait := o.wait
	o.wait = func(ctx context.Context, d time.Duration) error { delays = append(delays, d); return wait(ctx, d) }
	if err := domainsTransfer(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop.com", o); err != nil {
		t.Fatalf("%v\n%s", err, &out)
	}
	got := out.String()
	for _, want := range []string{"awaiting_payment (awaiting)", "authorised (sending)", "transfer_submitting (waiting)", "transfer_pending (waiting)", "transfer_pending (arrived)", "captured (arrived)", "done"} {
		if strings.Count(got, "transfer state: "+want+"\n") != 1 {
			t.Fatalf("want %q once:\n%s", want, got)
		}
	}
	if !strings.Contains(got, fmt.Sprintf(domainsTransferCopy["done"], "shop.com")) || strings.Contains(got, "domain: ") {
		t.Fatalf("done:\n%s", got)
	}
	if n != len(done) {
		t.Fatalf("%d polls, want %d", n, len(done))
	}
	if delays[0] != domainBuyPollInterval || delays[3] != domainTransferWaitPoll {
		t.Fatalf("delays %v: want %s while paying and %s while the current registrar has it", delays, domainBuyPollInterval, domainTransferWaitPoll)
	}
	if strings.Count(got, domainsTransferCopy["waitingNote"]) != 1 {
		t.Fatalf("the waiting note once:\n%s", got)
	}

	for _, tc := range []struct{ state, reason, want string }{
		{"failed", "auth_code", fmt.Sprintf(domainsTransferCopy["failed"], domainsTransferFailureReason["auth_code"])},
		{"failed", "", fmt.Sprintf(domainsTransferCopy["failed"], domainsTransferFailureReason[""])},
		{"failed", "something_new", fmt.Sprintf(domainsTransferCopy["failed"], domainsTransferFailureReason[""])},
		{"expired", "", domainsTransferCopy["expired"]},
		{"unpaid", "", domainsTransferCopy["unpaid"]},
	} {
		t.Run(tc.state+"/"+tc.reason, func(t *testing.T) {
			polls := 0
			ts := newTransferTestServer(t, nil, func(w http.ResponseWriter, r *http.Request) {
				polls++
				state, stage := "transfer_pending", "waiting"
				if polls > 1 {
					state, stage = tc.state, tc.state
				}
				json.NewEncoder(w).Encode(map[string]any{"id": "t1", "kind": "transfer", "state": state, "stage": stage, "reason": tc.reason})
			})
			var out bytes.Buffer
			err := domainsTransfer(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop.com", transferTestOptions(t, &out))
			if err == nil || err.Error() != tc.want || polls != 2 || strings.Contains(err.Error(), "%!") {
				t.Fatalf("err %v after %d polls, want %q\n%s", err, polls, tc.want, &out)
			}
		})
	}
}

// TestDomainsTransferNeverPrintsAuthCode: whatever the console answers, a
// refusal, a changed price, an error that (wrongly) repeats the code, the
// code is in no output and no error.
func TestDomainsTransferNeverPrintsAuthCode(t *testing.T) {
	refusal := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			fmt.Fprint(w, body)
		}
	}
	for _, tc := range []struct {
		name  string
		start http.HandlerFunc
	}{
		{"code refused", refusal(422, `{"error":"Enter the transfer code from the domain’s current registrar.","code":"auth_code"}`)},
		{"contact refused", refusal(422, `{"error":"check the contact details","code":"contact"}`)},
		{"price changed", refusal(409, `{"error":"the price changed","code":"price_changed","domain":"shop.com","currency":"usd","price":1500}`)},
		{"echoed", refusal(503, `{"error":"bad code `+transferTestCode+`"}`)},
		{"unreadable", refusal(200, `not json `+transferTestCode)},
		{"server error", refusal(500, ``)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts := newTransferTestServer(t, tc.start, nil)
			var out bytes.Buffer
			err := domainsTransfer(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop.com", transferTestOptions(t, &out))
			if err == nil {
				t.Fatalf("no error\n%s", &out)
			}
			if strings.Contains(out.String(), transferTestCode) || strings.Contains(err.Error(), transferTestCode) {
				t.Fatalf("the code is shown: %v\n%s", err, &out)
			}
			var priceErr *domainPriceChangedError
			if tc.name == "price changed" && !errors.As(err, &priceErr) {
				t.Fatalf("price changed: %v", err)
			}
		})
	}
	// Through the binary: a refused start, the code given on the command
	// line.
	ts := newTransferTestServer(t, refusal(503, `{"error":"unavailable `+transferTestCode+`"}`), nil)
	out, err := runTransferTestCommand(t, ts.URL, "", "--auth-code", transferTestCode, "--contact-file", transferTestContact(t), "--yes")
	if err == nil || strings.Contains(out, transferTestCode) {
		t.Fatalf("binary: %v\n%s", err, out)
	}
}

// TestDomainsTransferFailedSaysWhatHappenedToTheMoney: the failed line
// says what happened to the money as the card does, from the status
// reply's money: the hold released, refunded to the card (with the
// amount), or refunded in full with no destination. A console that does
// not say gets the general line.
func TestDomainsTransferFailedSaysWhatHappenedToTheMoney(t *testing.T) {
	reason := domainsTransferFailureReason["rejected"]
	for _, tc := range []struct{ money, want string }{
		{"not_charged", fmt.Sprintf(domainsTransferCopy["failedNotCharged"], reason)},
		{"refunded", fmt.Sprintf(domainsTransferCopy["failedRefunded"], reason, "$12")},
		{"refunded_outside", fmt.Sprintf(domainsTransferCopy["failedRefundedOutside"], reason, "$12")},
		{"", fmt.Sprintf(domainsTransferCopy["failed"], reason)},
		{"something_new", fmt.Sprintf(domainsTransferCopy["failed"], reason)},
	} {
		t.Run(tc.money, func(t *testing.T) {
			ts := newTransferTestServer(t, nil, func(w http.ResponseWriter, r *http.Request) {
				json.NewEncoder(w).Encode(map[string]any{"id": "t1", "kind": "transfer", "state": "failed", "stage": "failed", "reason": "rejected", "money": tc.money})
			})
			var out bytes.Buffer
			err := domainsTransfer(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop.com", transferTestOptions(t, &out))
			if err == nil || err.Error() != tc.want || strings.Contains(err.Error(), "%!") {
				t.Fatalf("err %v, want %q", err, tc.want)
			}
		})
	}
	if domainsTransferCopy["failedRefunded"] == domainsTransferCopy["failedRefundedOutside"] || strings.Contains(domainsTransferCopy["failedRefundedOutside"], "card") {
		t.Fatal("a refund made another way must not name the card")
	}
}

// TestDomainsTransferReadsCodeWithoutEcho: with --auth-code - on a
// terminal, the code is read through the no-echo reader (the
// readTransferCodeTerminal seam; the repo has no pseudo-terminal harness),
// never from the line reader, and never printed; the prompt is followed
// by a newline. A failed read is the empty-code refusal. Off a terminal,
// the line reader is used, as for a pipe.
func TestDomainsTransferReadsCodeWithoutEcho(t *testing.T) {
	ts := newTransferTestServer(t, nil, nil)
	var out bytes.Buffer
	o := transferTestOptions(t, &out)
	o.authCode, o.terminal, o.noWait = "-", true, true
	o.in = strings.NewReader("line-reader-must-not-be-used\n")
	reads := 0
	o.readSecret = func() (string, error) { reads++; return "  " + transferTestCode + "  ", nil }
	if err := domainsTransfer(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop.com", o); err != nil {
		t.Fatalf("%v\n%s", err, &out)
	}
	starts := ts.startBodies()
	if reads != 1 || len(starts) != 1 || starts[0]["auth_code"] != transferTestCode {
		t.Fatalf("reads %d, starts %+v", reads, starts)
	}
	if strings.Contains(out.String(), transferTestCode) || !strings.HasPrefix(out.String(), domainsTransferCopy["codePrompt"]+"\n") {
		t.Fatalf("output:\n%q", out.String())
	}

	out.Reset()
	o.readSecret = func() (string, error) { return "", errors.New("read interrupted") }
	if err := domainsTransfer(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop.com", o); err == nil || err.Error() != domainsTransferCopy["codeEmpty"] || len(ts.startBodies()) != 1 {
		t.Fatalf("a failed read: %v", err)
	}

	out.Reset()
	o.terminal, o.in = false, strings.NewReader(transferTestCode+"\n")
	o.readSecret = func() (string, error) { t.Fatal("the no-echo reader used off a terminal"); return "", nil }
	if err := domainsTransfer(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop.com", o); err != nil || len(ts.startBodies()) != 2 {
		t.Fatalf("a pipe: %v", err)
	}
}

// TestDomainsTransferWaitSurvivesFailedPolls: a poll that fails in
// transport, with a 5xx or with a 429 is tried again with backoff (a 429's
// Retry-After honoured) and the wait goes on to the end; half an hour of
// nothing but failures stops it, saying the move carries on and how to
// check; any other refusal ends it at once.
func TestDomainsTransferWaitSurvivesFailedPolls(t *testing.T) {
	t.Run("a blip, then the answer", func(t *testing.T) {
		polls := 0
		ts := newTransferTestServer(t, nil, func(w http.ResponseWriter, r *http.Request) {
			polls++
			switch polls {
			case 1:
				json.NewEncoder(w).Encode(map[string]any{"id": "t1", "kind": "transfer", "state": "transfer_pending", "stage": "waiting"})
			case 2:
				http.Error(w, `{"error":"down"}`, http.StatusBadGateway)
			case 3:
				w.Header().Set("Retry-After", "20")
				http.Error(w, `{"error":"slow down"}`, http.StatusTooManyRequests)
			default:
				json.NewEncoder(w).Encode(map[string]any{"id": "t1", "kind": "transfer", "state": "done", "stage": "done", "domain": "shop.com"})
			}
		})
		var out bytes.Buffer
		o := transferTestOptions(t, &out)
		var delays []time.Duration
		wait := o.wait
		o.wait = func(ctx context.Context, d time.Duration) error { delays = append(delays, d); return wait(ctx, d) }
		if err := domainsTransfer(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop.com", o); err != nil {
			t.Fatalf("%v\n%s", err, &out)
		}
		if polls != 4 || !strings.Contains(out.String(), fmt.Sprintf(domainsTransferCopy["done"], "shop.com")) {
			t.Fatalf("%d polls:\n%s", polls, &out)
		}
		// The waits before the first two polls, then the 502's backoff,
		// then the 429's Retry-After (longer than the next backoff, 10 s).
		if len(delays) < 4 || delays[2] != domainTransferRetryFirst || delays[3] != 20*time.Second {
			t.Fatalf("delays %v", delays)
		}
	})
	t.Run("a body cut short, then the answer", func(t *testing.T) {
		polls := 0
		ts := newTransferTestServer(t, nil, func(w http.ResponseWriter, r *http.Request) {
			polls++
			switch polls {
			case 1:
				json.NewEncoder(w).Encode(map[string]any{"id": "t1", "kind": "transfer", "state": "transfer_pending", "stage": "waiting"})
			case 2:
				// A 200 whose body stops short of its length: the read
				// fails after the headers.
				w.Header().Set("Content-Length", "500")
				w.WriteHeader(http.StatusOK)
				fmt.Fprint(w, `{"id":"t1","kind":"tra`)
			default:
				json.NewEncoder(w).Encode(map[string]any{"id": "t1", "kind": "transfer", "state": "done", "stage": "done", "domain": "shop.com"})
			}
		})
		var out bytes.Buffer
		if err := domainsTransfer(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop.com", transferTestOptions(t, &out)); err != nil {
			t.Fatalf("a truncated body ended the wait: %v\n%s", err, &out)
		}
		if polls != 3 || !strings.Contains(out.String(), fmt.Sprintf(domainsTransferCopy["done"], "shop.com")) {
			t.Fatalf("%d polls:\n%s", polls, &out)
		}
	})
	t.Run("Retry-After is a minimum, in either form", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			header func(now time.Time) string
			want   time.Duration
		}{
			{"seconds past the backoff cap", func(time.Time) string { return "600" }, 600 * time.Second},
			{"an HTTP date", func(now time.Time) string { return now.Add(90 * time.Second).UTC().Format(http.TimeFormat) }, 90 * time.Second},
			{"a date already past", func(now time.Time) string { return now.Add(-time.Hour).UTC().Format(http.TimeFormat) }, domainTransferRetryFirst},
			{"unreadable", func(time.Time) string { return "soon" }, domainTransferRetryFirst},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var out bytes.Buffer
				o := transferTestOptions(t, &out)
				polls := 0
				ts := newTransferTestServer(t, nil, func(w http.ResponseWriter, r *http.Request) {
					polls++
					if polls == 1 {
						w.Header().Set("Retry-After", tc.header(o.now()))
						http.Error(w, `{"error":"slow down"}`, http.StatusTooManyRequests)
						return
					}
					json.NewEncoder(w).Encode(map[string]any{"id": "t1", "kind": "transfer", "state": "done", "stage": "done", "domain": "shop.com"})
				})
				var delays []time.Duration
				wait := o.wait
				o.wait = func(ctx context.Context, d time.Duration) error { delays = append(delays, d); return wait(ctx, d) }
				if _, err := pollDomainTransfer(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "t1", o); err != nil {
					t.Fatal(err)
				}
				if len(delays) != 1 || delays[0] != tc.want {
					t.Fatalf("waited %v, want %s", delays, tc.want)
				}
			})
		}
		t.Run("kept when the body is cut short", func(t *testing.T) {
			var out bytes.Buffer
			o := transferTestOptions(t, &out)
			polls := 0
			ts := newTransferTestServer(t, nil, func(w http.ResponseWriter, r *http.Request) {
				polls++
				if polls == 1 {
					// A 503 asking for 600 s whose body stops short of its length.
					w.Header().Set("Retry-After", "600")
					w.Header().Set("Content-Length", "500")
					w.WriteHeader(http.StatusServiceUnavailable)
					fmt.Fprint(w, `{"error":"bus`)
					return
				}
				json.NewEncoder(w).Encode(map[string]any{"id": "t1", "kind": "transfer", "state": "done", "stage": "done", "domain": "shop.com"})
			})
			var delays []time.Duration
			wait := o.wait
			o.wait = func(ctx context.Context, d time.Duration) error { delays = append(delays, d); return wait(ctx, d) }
			if _, err := pollDomainTransfer(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "t1", o); err != nil {
				t.Fatal(err)
			}
			if len(delays) != 1 || delays[0] != 600*time.Second {
				t.Fatalf("waited %v, want 10m0s", delays)
			}
		})
		if got := parseRetryAfter("Sun, 06 Nov 1994 08:49:37 GMT").wait(time.Date(1994, 11, 6, 8, 49, 0, 0, time.UTC)); got != 37*time.Second {
			t.Fatalf("RFC 9110's example date: %s", got)
		}
	})
	t.Run("a Retry-After longer than the wait has left", func(t *testing.T) {
		polls := 0
		ts := newTransferTestServer(t, nil, func(w http.ResponseWriter, r *http.Request) {
			polls++
			w.Header().Set("Retry-After", "3600")
			http.Error(w, `{"error":"down for maintenance"}`, http.StatusServiceUnavailable)
		})
		var out bytes.Buffer
		o := transferTestOptions(t, &out)
		waited := 0
		o.wait = func(context.Context, time.Duration) error { waited++; return nil }
		_, err := pollDomainTransfer(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "t1", o)
		if err == nil || !strings.Contains(err.Error(), "the move carries on") || polls != 1 || waited != 0 {
			t.Fatalf("gave up with %v after %d polls and %d waits", err, polls, waited)
		}
	})
	t.Run("half an hour of failures", func(t *testing.T) {
		polls := 0
		ts := newTransferTestServer(t, nil, func(w http.ResponseWriter, r *http.Request) {
			polls++
			if polls == 1 {
				json.NewEncoder(w).Encode(map[string]any{"id": "t1", "kind": "transfer", "state": "transfer_pending", "stage": "waiting"})
				return
			}
			http.Error(w, "", http.StatusServiceUnavailable)
		})
		var out bytes.Buffer
		err := domainsTransfer(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop.com", transferTestOptions(t, &out))
		if err == nil || !strings.Contains(err.Error(), "the move carries on") || !strings.Contains(err.Error(), "carlos domains list --all") || strings.Contains(err.Error(), "%!") {
			t.Fatalf("gave up with %v after %d polls", err, polls)
		}
		// 5 s doubling to 5 min over 30 min: a bounded number of tries.
		if polls < 5 || polls > 15 {
			t.Fatalf("%d polls over half an hour", polls)
		}
	})
	t.Run("no console at all", func(t *testing.T) {
		ts := newTransferTestServer(t, nil, nil)
		session := newTestSession(ts.URL)
		var out bytes.Buffer
		o := transferTestOptions(t, &out)
		ts.Close() // every poll is a transport error
		_, err := pollDomainTransfer(context.Background(), session, apiAcct{Seg: "bab"}, "t1", o)
		if err == nil || !strings.Contains(err.Error(), "the move carries on") {
			t.Fatalf("transport errors: %v", err)
		}
	})
	t.Run("a refusal ends it at once", func(t *testing.T) {
		polls := 0
		ts := newTransferTestServer(t, nil, func(w http.ResponseWriter, r *http.Request) {
			polls++
			if polls == 1 {
				json.NewEncoder(w).Encode(map[string]any{"id": "t1", "kind": "transfer", "state": "transfer_pending", "stage": "waiting"})
				return
			}
			http.Error(w, `{"error":"not found"}`, http.StatusNotFound)
		})
		var out bytes.Buffer
		err := domainsTransfer(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop.com", transferTestOptions(t, &out))
		if err == nil || polls != 2 || strings.Contains(err.Error(), "carries on") {
			t.Fatalf("404: %v after %d polls", err, polls)
		}
	})
}

// TestDomainsTransferFailedStatePrintedOnce: an ended transfer's stage is
// its state, so "failed" is printed once, as the state alone.
func TestDomainsTransferFailedStatePrintedOnce(t *testing.T) {
	polls := 0
	ts := newTransferTestServer(t, nil, func(w http.ResponseWriter, r *http.Request) {
		polls++
		state, stage := "transfer_pending", "waiting"
		if polls > 1 {
			state, stage = "failed", "failed"
		}
		json.NewEncoder(w).Encode(map[string]any{"id": "t1", "kind": "transfer", "state": state, "stage": stage, "reason": "rejected", "money": "not_charged"})
	})
	var out bytes.Buffer
	if err := domainsTransfer(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop.com", transferTestOptions(t, &out)); err == nil {
		t.Fatal("no error at failed")
	}
	if got := out.String(); strings.Count(got, "transfer state: failed") != 1 || !strings.Contains(got, "transfer state: failed\n") || strings.Contains(got, "failed (failed)") {
		t.Fatalf("failed printed wrongly:\n%s", got)
	}
}

// TestDomainsTransferRefundStatesTheTotal: a console that says what the
// refund returned (tax included) is quoted, not the confirmed price.
func TestDomainsTransferRefundStatesTheTotal(t *testing.T) {
	ts := newTransferTestServer(t, nil, func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"id": "t1", "kind": "transfer", "state": "failed", "stage": "failed", "reason": "rejected", "money": "refunded", "refund": 1476, "currency": "usd"})
	})
	var out bytes.Buffer
	err := domainsTransfer(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop.com", transferTestOptions(t, &out))
	if want := fmt.Sprintf(domainsTransferCopy["failedRefunded"], domainsTransferFailureReason["rejected"], "$14.76"); err == nil || err.Error() != want {
		t.Fatalf("err %v, want %q", err, want)
	}
}
