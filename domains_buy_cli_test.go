package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const buyTestPath = "/api/cli/accounts/bab/domains"

func buyTestServer(t *testing.T, purchase http.HandlerFunc, status http.HandlerFunc) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+buyTestPath+"/check", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Name string `json:"name"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Name != "shop.com" {
			t.Errorf("check body: %+v, %v", in, err)
		}
		fmt.Fprint(w, `{"domain":"shop.com","available":true,"price":1299,"currency":"eur"}`)
	})
	if purchase != nil {
		mux.HandleFunc("POST "+buyTestPath+"/purchases", purchase)
	}
	if status != nil {
		mux.HandleFunc("GET "+buyTestPath+"/purchases/p1", status)
	}
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

func buyTestOptions(out *bytes.Buffer) domainBuyOptions {
	now := time.Unix(1700000000, 0)
	return domainBuyOptions{yes: true, in: strings.NewReader(""), out: out,
		now:  func() time.Time { return now },
		wait: func(ctx context.Context, d time.Duration) error { now = now.Add(d); return ctx.Err() },
	}
}

func TestDomainsCheckPrintsPrice(t *testing.T) {
	ts := buyTestServer(t, nil, nil)
	var out bytes.Buffer
	if err := domainsCheck(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop.com", "", &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"shop.com", "available", "12.99", "EUR"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("output %q missing %q", out.String(), want)
		}
	}
}

func TestDomainsBuyPrintsCheckoutAndWaitsToLive(t *testing.T) {
	states := []string{"awaiting_payment", "authorised", "authorised", "registered", "captured", "done", "done", "done"}
	n := 0
	ts := buyTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Name, App string }
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Name != "shop.com" || in.App != "shop" {
			t.Errorf("purchase: %+v, %v", in, err)
		}
		fmt.Fprint(w, `{"id":"p1","checkout_url":"https://checkout.example/p1","state":"awaiting_payment"}`)
	}, func(w http.ResponseWriter, r *http.Request) {
		if n >= len(states) {
			t.Error("polled past live")
			http.Error(w, "too many polls", 500)
			return
		}
		ds := ""
		if n >= 5 {
			ds = "issuing-cert"
		}
		if n == 7 {
			ds = "live"
		}
		json.NewEncoder(w).Encode(map[string]string{"id": "p1", "state": states[n], "domain_state": ds})
		n++
	})
	var out bytes.Buffer
	o := buyTestOptions(&out)
	if err := domainsBuy(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop.com", "shop", o); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"purchase: p1", "https://checkout.example/p1", "awaiting_payment", "authorised", "registered", "captured", "done", "issuing-cert", "live"} {
		if strings.Count(out.String(), want) != 1 {
			t.Fatalf("expected %q once: %s", want, &out)
		}
	}
	if n != len(states) {
		t.Fatalf("poll count %d", n)
	}
}

func runBuyTestCommand(t *testing.T, base string, args ...string) (string, error) {
	t.Helper()
	bin := buildCarlos(t)
	scratch := t.TempDir()
	creds := filepath.Join(scratch, "credentials")
	writeTestCredential(t, creds, base)
	argv := append([]string{"domains", "buy", "shop.com", "--app", "shop", "--account", "bab", "--console", base, "--yes"}, args...)
	cmd := exec.Command(bin, argv...)
	cmd.Dir = scratch
	cmd.Env = carlosTestEnv(t, "CARLOS_CREDENTIALS="+creds, "CARLOS_DEPLOYMENT_BUCKET=", "CARLOS_DEPLOYMENT_DIR=", "CARLOS_CONFIG=")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestDomainsBuyFailedExitsNonZeroWithReason(t *testing.T) {
	for _, tc := range []struct{ name, state, reason, want string }{
		{"failed", "failed", "payment not completed", "purchase failed: payment not completed. nothing was charged"},
		{"empty reason", "failed", "", "purchase failed. nothing was charged"},
		{"taken", "failed", "taken", "purchase failed: taken. nothing was charged"},
		{"expired", "expired", "payment not completed", "checkout was not completed. nothing was charged"},
		{"unpaid", "unpaid", "", "the domain is registered but the payment did not go through. we will contact you about paying"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts := buyTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, `{"id":"p1","state":"awaiting_payment"}`)
			}, func(w http.ResponseWriter, r *http.Request) {
				json.NewEncoder(w).Encode(map[string]string{"id": "p1", "state": tc.state, "reason": tc.reason})
			})
			out, err := runBuyTestCommand(t, ts.URL)
			if err == nil || !strings.Contains(out, tc.want) || strings.Contains(out, "%!") {
				t.Fatalf("err=%v output=%s, want %q", err, out, tc.want)
			}
		})
	}
}

func TestDomainsBuyContactMissingNonTTYNamesFlag(t *testing.T) {
	ts := buyTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(422)
		fmt.Fprint(w, `{"code":"contact","error":"contact details required"}`)
	}, nil)
	out, err := runBuyTestCommand(t, ts.URL)
	if err == nil || !strings.Contains(out, "--contact-file") || !strings.Contains(out, "contact details required") {
		t.Fatalf("err=%v output=%s", err, out)
	}
}

func TestDomainsBuyConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name, input                        string
		terminal, yes, purchase, wantError bool
	}{
		{name: "decline", input: "n\n", terminal: true},
		{name: "default decline", input: "\n", terminal: true},
		{name: "confirm", input: "yes\n", terminal: true, purchase: true},
		{name: "non terminal", input: "yes\n", wantError: true},
		{name: "yes flag", yes: true, purchase: true},
		{name: "end of input", terminal: true, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			purchased := false
			ts := buyTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				purchased = true
				fmt.Fprint(w, `{"id":"p1","state":"awaiting_payment","checkout_url":"https://checkout.example/p1"}`)
			}, nil)
			var out bytes.Buffer
			o := buyTestOptions(&out)
			o.yes, o.noWait, o.terminal, o.in = tc.yes, true, tc.terminal, strings.NewReader(tc.input)
			err := domainsBuy(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop.com", "shop", o)
			if (err != nil) != tc.wantError || purchased != tc.purchase {
				t.Fatalf("purchased=%v err=%v output=%s", purchased, err, &out)
			}
			if !strings.Contains(out.String(), "12.99") {
				t.Fatalf("missing quote: %s", &out)
			}
		})
	}
}

func TestDomainsBuyContactInputs(t *testing.T) {
	const contactJSON = `{"first_name":"Ada","last_name":"Lovelace","company":"","email":"ada@example.com","phone_country_code":"44","phone":"2071234567","street":"Example Road","house_number":"12","city":"London","state":"","postal_code":"N1 1AA","country":"GB"}`
	for _, interactive := range []bool{false, true} {
		t.Run(fmt.Sprint(interactive), func(t *testing.T) {
			calls := 0
			ts := buyTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				var in map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
					t.Error(err)
				}
				if interactive && calls == 1 {
					if _, ok := in["contact"]; ok {
						t.Error("first purchase should reuse saved contact")
					}
					w.WriteHeader(422)
					fmt.Fprint(w, `{"code":"contact","error":"contact details required"}`)
					return
				}
				var got, want map[string]string
				if err := json.Unmarshal(in["contact"], &got); err != nil {
					t.Error(err)
				}
				json.Unmarshal([]byte(contactJSON), &want)
				if !reflect.DeepEqual(got, want) {
					t.Errorf("contact=%v want=%v", got, want)
				}
				fmt.Fprint(w, `{"id":"p1","state":"awaiting_payment","checkout_url":"https://checkout.example/p1"}`)
			}, func(w http.ResponseWriter, r *http.Request) { t.Error("--no-wait polled"); w.WriteHeader(500) })
			var out bytes.Buffer
			o := buyTestOptions(&out)
			o.noWait = true
			if interactive {
				o.yes, o.terminal = false, true
				o.in = strings.NewReader("yes\nAda\nLovelace\n\nada@example.com\nExample Road\n12\nLondon\n\nN1 1AA\nGB\n+44 20 7123 4567\n")
			} else {
				o.contactFile = filepath.Join(t.TempDir(), "contact.json")
				if err := os.WriteFile(o.contactFile, []byte(contactJSON), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := domainsBuy(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop.com", "shop", o); err != nil {
				t.Fatal(err)
			}
			wantCalls := 1
			if interactive {
				wantCalls = 2
			}
			if calls != wantCalls {
				t.Fatalf("purchase calls=%d want=%d", calls, wantCalls)
			}
			if !strings.Contains(out.String(), "https://checkout.example/p1") || !strings.Contains(out.String(), "purchase: p1") {
				t.Fatalf("missing checkout: %s", &out)
			}
		})
	}
}

func TestDomainsBuyInvalidContactFile(t *testing.T) {
	for _, data := range []string{"null", "[]", `{"unknown":"x"}`, `{} {}`, strings.Repeat(" ", 16385)} {
		path := filepath.Join(t.TempDir(), "contact.json")
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		o := buyTestOptions(&out)
		o.contactFile = path
		if err := domainsBuy(context.Background(), nil, apiAcct{}, "shop.com", "shop", o); err == nil || !strings.Contains(err.Error(), "--contact-file") {
			t.Fatalf("expected file error, got %v", err)
		}
	}
}

func TestDomainsBuyLiveTimeout(t *testing.T) {
	polls := 0
	ts := buyTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"id":"p1","state":"awaiting_payment"}`)
	}, func(w http.ResponseWriter, r *http.Request) {
		polls++
		// The deadline starts at done, even if payment took more than ten minutes.
		state, ds := "awaiting_payment", ""
		if polls >= 210 {
			state, ds = "done", "issuing-cert"
		}
		json.NewEncoder(w).Encode(map[string]string{"id": "p1", "state": state, "domain_state": ds})
	})
	var out bytes.Buffer
	o := buyTestOptions(&out)
	start := o.now()
	wait := o.wait
	o.wait = func(ctx context.Context, d time.Duration) error {
		if d != 3*time.Second {
			t.Errorf("poll interval=%v want 3s", d)
		}
		return wait(ctx, d)
	}
	if err := domainsBuy(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop.com", "shop", o); err != nil {
		t.Fatal(err)
	}
	if elapsed := o.now().Sub(start); elapsed != 1230*time.Second {
		t.Fatalf("waited %v want 20m30s", elapsed)
	}
	if strings.Count(out.String(), "done") != 1 || strings.Count(out.String(), "issuing-cert") != 1 || !strings.Contains(out.String(), "background") {
		t.Fatalf("output=%s", &out)
	}
}

func TestDomainsBuyCancellation(t *testing.T) {
	ts := buyTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"id":"p1","state":"awaiting_payment"}`)
	}, func(w http.ResponseWriter, r *http.Request) { t.Error("polled after cancellation") })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var out bytes.Buffer
	o := buyTestOptions(&out)
	o.wait = func(ctx context.Context, _ time.Duration) error { cancel(); return waitDomainBuy(ctx, time.Hour) }
	if err := domainsBuy(ctx, newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop.com", "shop", o); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
}

func TestDomainsBuyDoorErrors(t *testing.T) {
	for _, status := range []int{409, 422, 429} {
		for _, door := range []string{"check", "purchase", "status"} {
			t.Run(fmt.Sprintf("%s/%d", door, status), func(t *testing.T) {
				ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(status)
					fmt.Fprint(w, `{"error":"hostname unavailable"}`)
				}))
				defer ts.Close()
				s := newTestSession(ts.URL)
				var err error
				switch door {
				case "check":
					_, err = s.postDomainCheck(context.Background(), apiAcct{Seg: "bab"}, "shop.com", "")
				case "purchase":
					_, err = s.postDomainPurchase(context.Background(), apiAcct{Seg: "bab"}, domainPurchaseReq{Name: "shop.com", App: "shop"}, domainQuoteResp{Currency: "eur", Price: 1299})
				case "status":
					_, err = s.getDomainPurchase(context.Background(), apiAcct{Seg: "bab"}, "p1")
				}
				if err == nil || err.Error() != "hostname unavailable" {
					t.Fatalf("error=%v", err)
				}
				var ce *domainContactError
				if errors.As(err, &ce) {
					t.Fatal("ordinary refusal treated as contact error")
				}
			})
		}
	}
}

func TestDomainsBuyAPIExactAccountAndEscapedID(t *testing.T) {
	for _, door := range []string{"check", "purchase", "status"} {
		t.Run(door, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path, method := "/api/cli/accounts/a%2Fb/domains/", "POST"
				switch door {
				case "check":
					path += "check"
				case "purchase":
					path += "purchases"
				case "status":
					path += "purchases/p%2F1"
					method = "GET"
				}
				if r.URL.EscapedPath() != path || r.URL.Query().Get("exact") != "sqid" || r.Method != method {
					t.Errorf("request %s %s", r.Method, r.URL)
				}
				fmt.Fprint(w, `{}`)
			}))
			defer ts.Close()
			s, a := newTestSession(ts.URL), apiAcct{Seg: "a/b", Exact: true}
			var err error
			switch door {
			case "check":
				_, err = s.postDomainCheck(context.Background(), a, "shop.com", "")
			case "purchase":
				_, err = s.postDomainPurchase(context.Background(), a, domainPurchaseReq{Name: "shop.com", App: "shop"}, domainQuoteResp{Currency: "eur", Price: 1299})
			case "status":
				_, err = s.getDomainPurchase(context.Background(), a, "p/1")
			}
			if err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestDomainsBuyCommandNoWait(t *testing.T) {
	ts := buyTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"id":"p1","state":"awaiting_payment","checkout_url":"https://checkout.example/p1"}`)
	}, func(w http.ResponseWriter, r *http.Request) { t.Error("--no-wait polled") })
	out, err := runBuyTestCommand(t, ts.URL, "--no-wait")
	if err != nil || !strings.Contains(out, "12.99") || !strings.Contains(out, "https://checkout.example/p1") {
		t.Fatalf("error=%v output=%s", err, out)
	}
}

func TestDomainsCheckCommand(t *testing.T) {
	ts := buyTestServer(t, nil, nil)
	bin := buildCarlos(t)
	scratch := t.TempDir()
	creds := filepath.Join(scratch, "credentials")
	writeTestCredential(t, creds, ts.URL)
	cmd := exec.Command(bin, "domains", "check", "shop.com", "--account", "bab", "--console", ts.URL)
	cmd.Dir = scratch
	cmd.Env = carlosTestEnv(t, "CARLOS_CREDENTIALS="+creds, "CARLOS_DEPLOYMENT_BUCKET=", "CARLOS_DEPLOYMENT_DIR=", "CARLOS_CONFIG=")
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "12.99") || !strings.Contains(string(out), "EUR") {
		t.Fatalf("error=%v output=%s", err, out)
	}
}

func runCheckTestCommand(t *testing.T, base string, args ...string) (string, error) {
	t.Helper()
	scratch := t.TempDir()
	creds := filepath.Join(scratch, "credentials")
	writeTestCredential(t, creds, base)
	argv := append([]string{"domains", "check", "shop.com", "--account", "bab", "--console", base}, args...)
	cmd := exec.Command(buildCarlos(t), argv...)
	cmd.Dir = scratch
	cmd.Env = carlosTestEnv(t, "CARLOS_CREDENTIALS="+creds, "CARLOS_DEPLOYMENT_BUCKET=", "CARLOS_DEPLOYMENT_DIR=", "CARLOS_CONFIG=")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestDomainsCheckCountryFlag(t *testing.T) {
	for _, country := range []string{"IE", "ie", "iE"} {
		t.Run(country, func(t *testing.T) {
			var checks atomic.Int32
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				checks.Add(1)
				var in struct{ Name, Country string }
				if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
					t.Error(err)
				}
				if r.Method != "POST" || r.URL.Path != buyTestPath+"/check" || in.Name != "shop.com" || in.Country != "IE" {
					t.Errorf("unexpected request: %s %s %+v", r.Method, r.URL.Path, in)
				}
				fmt.Fprint(w, `{"domain":"shop.com","available":true,"price":1299,"currency":"eur"}`)
			}))
			defer ts.Close()
			out, err := runCheckTestCommand(t, ts.URL, "--country", country)
			if err != nil || checks.Load() != 1 || !strings.Contains(out, "EUR") {
				t.Fatalf("checks=%d err=%v output=%s", checks.Load(), err, out)
			}
		})
	}
}

func TestDomainsCountryFlagInvalidBeforeRequest(t *testing.T) {
	for _, country := range []string{"", "I", "IRL", "I1", "1E", "I-", " IE", "IE ", "É", "ıe"} {
		t.Run(country, func(t *testing.T) {
			var requests atomic.Int32
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				http.Error(w, "unexpected request", http.StatusInternalServerError)
			}))
			defer ts.Close()
			out, err := runCheckTestCommand(t, ts.URL, "--country", country)
			if err == nil || requests.Load() != 0 || !strings.Contains(out, "--country must be two letters a-z") {
				t.Fatalf("requests=%d err=%v output=%s", requests.Load(), err, out)
			}
		})
	}
}

func TestDomainsBuyRejectsCountryFlagBeforeRequest(t *testing.T) {
	var requests atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		http.Error(w, "unexpected request", http.StatusInternalServerError)
	}))
	defer ts.Close()
	out, err := runBuyTestCommand(t, ts.URL, "--country", "IE")
	if err == nil || requests.Load() != 0 || !strings.Contains(out, "flag provided but not defined") {
		t.Fatalf("requests=%d err=%v output=%s", requests.Load(), err, out)
	}
}

type domainBuyRoundTrip func(*http.Request) (*http.Response, error)

func (f domainBuyRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDomainsBuyLivePollHasRemainingDeadline(t *testing.T) {
	s := newTestSession("http://127.0.0.1")
	s.c.httpc.Transport = domainBuyRoundTrip(func(r *http.Request) (*http.Response, error) {
		deadline, ok := r.Context().Deadline()
		remaining := time.Until(deadline)
		if !ok || remaining > 597*time.Second || remaining < 596*time.Second {
			t.Errorf("live poll deadline: present=%v remaining=%v", ok, remaining)
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"id":"p1","state":"done","domain_state":"live"}`))}, nil
	})
	// Remove the normal HTTP client's 30-second cap to observe the caller's deadline.
	s.c.httpc.Timeout = 0
	var out bytes.Buffer
	o := buyTestOptions(&out)
	err := waitDomainPurchase(context.Background(), s, apiAcct{Seg: "bab"}, domainPurchaseResp{ID: "p1", State: "done", DomainState: "issuing-cert"}, o)
	if err != nil {
		t.Fatal(err)
	}
}

func TestDomainsBuyConfirmedPriceRetry(t *testing.T) {
	for _, mode := range []string{"accept", "decline", "yes", "twice", "unchanged"} {
		t.Run(mode, func(t *testing.T) {
			calls := 0
			ts := buyTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				var in struct {
					Currency string
					Price    int64
				}
				if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
					t.Error(err)
				}
				expected := int64(1299)
				if calls > 1 && mode != "unchanged" {
					expected = 1699
				}
				if in.Currency != "eur" || in.Price != expected {
					t.Errorf("confirmed price missing/wrong: %+v", in)
				}
				if calls == 1 || mode == "twice" {
					price := 1699
					if mode == "unchanged" {
						price = 1299
					}
					if calls > 1 {
						price = 1799
					}
					w.WriteHeader(409)
					fmt.Fprintf(w, `{"code":"price_changed","error":"price changed","domain":"shop.com","available":true,"currency":"eur","price":%d}`, price)
					return
				}
				fmt.Fprint(w, `{"id":"p1","state":"awaiting_payment"}`)
			}, nil)
			var out bytes.Buffer
			o := buyTestOptions(&out)
			o.noWait = true
			o.terminal = true
			o.yes = mode == "yes" || mode == "unchanged"
			o.in = strings.NewReader("y\ny\n")
			if mode == "decline" {
				o.in = strings.NewReader("y\nn\n")
			}
			err := domainsBuy(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop.com", "shop", o)
			wantErr := mode == "yes" || mode == "twice"
			wantCalls := 2
			if mode == "yes" || mode == "decline" {
				wantCalls = 1
			}
			if (err != nil) != wantErr || calls != wantCalls {
				t.Fatalf("calls=%d err=%v output=%s", calls, err, &out)
			}
			if mode != "unchanged" && !strings.Contains(out.String(), "16.99") {
				t.Fatalf("new price missing: %s", &out)
			}
			if mode == "twice" && !strings.Contains(out.String(), "17.99") {
				t.Fatalf("second change missing: %s", &out)
			}
		})
	}
}

func TestDomainsBuyChangedPriceExitsNonZero(t *testing.T) {
	calls := 0
	ts := buyTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(409)
		fmt.Fprint(w, `{"code":"price_changed","error":"price changed","domain":"shop.com","available":true,"currency":"gbp","price":1700}`)
	}, nil)
	out, err := runBuyTestCommand(t, ts.URL, "--no-wait")
	if err == nil || calls != 1 || !strings.Contains(out, "£17 GBP") {
		t.Fatalf("calls=%d err=%v output=%s", calls, err, out)
	}
}

func TestDomainsBuyChangedPriceAfterContact(t *testing.T) {
	calls := 0
	ts := buyTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		var in struct {
			Price    int64
			Currency string
			Contact  json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
		}
		want := int64(1299)
		if calls == 3 {
			want = 1699
		}
		if in.Price != want || in.Currency != "eur" {
			t.Errorf("request %d: %+v", calls, in)
		}
		if calls == 1 {
			w.WriteHeader(422)
			fmt.Fprint(w, `{"code":"contact","error":"contact required"}`)
			return
		}
		if len(in.Contact) == 0 {
			t.Error("lost collected contact")
		}
		if calls == 2 {
			w.WriteHeader(409)
			fmt.Fprint(w, `{"code":"price_changed","error":"price changed","domain":"shop.com","available":true,"currency":"eur","price":1699}`)
			return
		}
		fmt.Fprint(w, `{"id":"p1","state":"awaiting_payment"}`)
	}, nil)
	var out bytes.Buffer
	o := buyTestOptions(&out)
	o.yes = false
	o.noWait = true
	o.terminal = true
	o.in = strings.NewReader("y\nJane\nBuyer\n\nbuyer@example.test\nMain Street\n\nDublin\n\nD01 A123\nIE\n087 123 4567\ny\n")
	if err := domainsBuy(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop.com", "shop", o); err != nil || calls != 3 {
		t.Fatalf("calls=%d err=%v output=%s", calls, err, &out)
	}
}

func TestDomainsBuyContactFileCountryWithYes(t *testing.T) {
	for _, country := range []string{"IE", "GB"} {
		t.Run(country, func(t *testing.T) {
			currency := "eur"
			if country == "GB" {
				currency = "gbp"
			}
			checks, purchases := 0, 0
			mux := http.NewServeMux()
			mux.HandleFunc("POST "+buyTestPath+"/check", func(w http.ResponseWriter, r *http.Request) {
				checks++
				var in struct{ Name, Country string }
				if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
					t.Error(err)
				}
				quoted := "usd"
				if in.Country == country {
					quoted = currency
				}
				json.NewEncoder(w).Encode(map[string]any{"domain": "shop.com", "available": true, "currency": quoted, "price": 1600})
			})
			mux.HandleFunc("POST "+buyTestPath+"/purchases", func(w http.ResponseWriter, r *http.Request) {
				purchases++
				var in struct {
					Currency string
					Price    int64
					Contact  struct{ Country string }
				}
				if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
					t.Error(err)
				}
				if in.Currency != currency || in.Price != 1600 || in.Contact.Country != country {
					w.WriteHeader(http.StatusConflict)
					json.NewEncoder(w).Encode(map[string]any{"error": "price differs", "code": "price_changed", "domain": "shop.com", "available": true, "currency": currency, "price": 1600})
					return
				}
				fmt.Fprint(w, `{"id":"p1","checkout_url":"https://checkout.example/p1","state":"awaiting_payment"}`)
			})
			mux.HandleFunc("GET "+buyTestPath+"/purchases/p1", func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, `{"id":"p1","state":"done","domain_state":"live"}`)
			})
			ts := httptest.NewServer(mux)
			defer ts.Close()
			contactFile := filepath.Join(t.TempDir(), "contact.json")
			if err := os.WriteFile(contactFile, []byte(fmt.Sprintf(`{"first_name":"Jane","last_name":"Buyer","email":"buyer@example.test","phone_country_code":"353","phone":"871234567","street":"Main Street","city":"Dublin","postal_code":"D01 A123","country":%q}`, country)), 0600); err != nil {
				t.Fatal(err)
			}
			out, err := runBuyTestCommand(t, ts.URL, "--contact-file", contactFile)
			if err != nil {
				t.Fatalf("first purchase --yes: %v\n%s", err, out)
			}
			if checks != 1 || purchases != 1 || !strings.Contains(out, strings.ToUpper(currency)) || !strings.Contains(out, "live") {
				t.Fatalf("checks=%d purchases=%d output=%s", checks, purchases, out)
			}
		})
	}
}

// ---- Plan 2a Task 10: --app or --not-yet, saved contacts, ending at done ----

const savedContactsJSON = `{"contacts":[
 {"id":"dc_recent","contact":{"first_name":"Ada","last_name":"Lovelace","email":"ada@example.com","phone_country_code":"44","phone":"2071234567","street":"Example Road","city":"London","postal_code":"N1 1AA","country":"GB"}},
 {"id":"dc_older","contact":{"first_name":"Jane","last_name":"Buyer","email":"buyer@example.test","phone_country_code":"353","phone":"871234567","street":"Main Street","city":"Dublin","postal_code":"D01 A123","country":"IE"}}]}`

func TestDomainsBuyNeedsAppOrNotYet(t *testing.T) {
	for name, args := range map[string][]string{
		"neither":       {},
		"both":          {"--app", "shop", "--not-yet"},
		"contacts both": {"--app", "shop", "--contact", "dc_recent", "--contact-file", "contact.json"},
	} {
		t.Run(name, func(t *testing.T) {
			var requests atomic.Int32
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				http.Error(w, "unexpected request", http.StatusInternalServerError)
			}))
			defer ts.Close()
			scratch := t.TempDir()
			creds := filepath.Join(scratch, "credentials")
			writeTestCredential(t, creds, ts.URL)
			argv := append([]string{"domains", "buy", "shop.com", "--account", "bab", "--console", ts.URL, "--yes"}, args...)
			cmd := exec.Command(buildCarlos(t), argv...)
			cmd.Dir = scratch
			cmd.Env = carlosTestEnv(t, "CARLOS_CREDENTIALS="+creds, "CARLOS_DEPLOYMENT_BUCKET=", "CARLOS_DEPLOYMENT_DIR=", "CARLOS_CONFIG=")
			out, err := cmd.CombinedOutput()
			if err == nil || requests.Load() != 0 || !strings.Contains(string(out), "buy needs --app or --not-yet") {
				t.Fatalf("requests=%d err=%v output=%s", requests.Load(), err, out)
			}
		})
	}
}

// contactsBuyServer serves the saved contacts, the check (recording its
// country) and the purchase (recording its body).
func contactsBuyServer(t *testing.T, country *string, purchase *map[string]json.RawMessage) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+buyTestPath+"/contacts", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, savedContactsJSON)
	})
	mux.HandleFunc("POST "+buyTestPath+"/check", func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Name, Country string }
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
		}
		*country = in.Country
		fmt.Fprint(w, `{"domain":"shop.com","available":true,"price":1299,"currency":"eur"}`)
	})
	mux.HandleFunc("POST "+buyTestPath+"/purchases", func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(purchase); err != nil {
			t.Error(err)
		}
		fmt.Fprint(w, `{"id":"p1","state":"awaiting_payment","checkout_url":"https://checkout.example/p1"}`)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	return ts
}

// TestDomainsBuyUsesLastContactAndNamesIt: with no contact flag the most
// recently used saved contact is bought with, named in the confirm line
// and sent by id; --contact picks another; an unknown id buys nothing.
func TestDomainsBuyUsesLastContactAndNamesIt(t *testing.T) {
	for _, tc := range []struct{ name, flag, wantID, wantName, wantCountry string }{
		{"last used", "", "dc_recent", "Ada Lovelace", "GB"},
		{"--contact", "dc_older", "dc_older", "Jane Buyer", "IE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var country string
			var purchase map[string]json.RawMessage
			ts := contactsBuyServer(t, &country, &purchase)
			var out bytes.Buffer
			o := buyTestOptions(&out)
			o.yes, o.terminal, o.noWait, o.contactID = false, true, true, tc.flag
			o.in = strings.NewReader("y\n")
			if err := domainsBuy(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop.com", "shop", o); err != nil {
				t.Fatalf("%v\n%s", err, &out)
			}
			confirm := ""
			for _, line := range strings.Split(out.String(), "\n") {
				if strings.Contains(line, "[y/N]") {
					confirm = line
				}
			}
			if !strings.Contains(confirm, tc.wantName) {
				t.Fatalf("confirm line %q does not name %s:\n%s", confirm, tc.wantName, &out)
			}
			if country != tc.wantCountry {
				t.Fatalf("check country %q, want %q", country, tc.wantCountry)
			}
			var id string
			json.Unmarshal(purchase["contact_id"], &id)
			if _, sent := purchase["contact"]; sent || id != tc.wantID {
				t.Fatalf("purchase body %v", purchase)
			}
		})
	}
	t.Run("unknown id", func(t *testing.T) {
		var country string
		var purchase map[string]json.RawMessage
		ts := contactsBuyServer(t, &country, &purchase)
		var out bytes.Buffer
		o := buyTestOptions(&out)
		o.contactID = "dc_nope"
		err := domainsBuy(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop.com", "shop", o)
		if err == nil || !strings.Contains(err.Error(), "dc_nope") || purchase != nil {
			t.Fatalf("err=%v purchase=%v", err, purchase)
		}
	})
	t.Run("with --yes", func(t *testing.T) {
		var country string
		var purchase map[string]json.RawMessage
		ts := contactsBuyServer(t, &country, &purchase)
		var out bytes.Buffer
		o := buyTestOptions(&out)
		o.noWait = true
		if err := domainsBuy(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop.com", "shop", o); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "Ada Lovelace") {
			t.Fatalf("--yes does not name the contact:\n%s", &out)
		}
	})
}

// notPointedServer buys with no contacts saved and answers every status
// poll with done, pointed false.
func notPointedServer(t *testing.T, reason string, purchase *map[string]json.RawMessage, polls *int) *httptest.Server {
	t.Helper()
	return buyTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(purchase); err != nil {
			t.Error(err)
		}
		fmt.Fprint(w, `{"id":"p1","state":"awaiting_payment","checkout_url":"https://checkout.example/p1"}`)
	}, func(w http.ResponseWriter, r *http.Request) {
		*polls++
		json.NewEncoder(w).Encode(map[string]any{"id": "p1", "domain": "shop.com", "app": "", "state": "done", "reason": reason, "domain_state": "", "pointed": false})
	})
}

func TestDomainsBuyNotYetEndsAtDone(t *testing.T) {
	var purchase map[string]json.RawMessage
	polls := 0
	ts := notPointedServer(t, "", &purchase, &polls)
	var out bytes.Buffer
	o := buyTestOptions(&out)
	o.notYet = true
	start := o.now()
	if err := domainsBuy(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop.com", "", o); err != nil {
		t.Fatalf("%v\n%s", err, &out)
	}
	var app string
	var notYet bool
	json.Unmarshal(purchase["app"], &app)
	json.Unmarshal(purchase["not_yet"], &notYet)
	if app != "" || !notYet {
		t.Fatalf("purchase body %v", purchase)
	}
	if polls != 1 || o.now().Sub(start) != domainBuyPollInterval {
		t.Fatalf("polls=%d waited=%v: done with pointed false must end at once", polls, o.now().Sub(start))
	}
	got := out.String()
	for _, want := range []string{"done", "not pointed at an app", "carlos domains point shop.com --app"} {
		if !strings.Contains(got, want) {
			t.Fatalf("output missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "domain: ") || strings.Contains(got, "background") {
		t.Fatalf("waited for a domain state:\n%s", got)
	}
}

func TestDomainsBuyAppGoneEndsAtDoneAndSaysSo(t *testing.T) {
	var purchase map[string]json.RawMessage
	polls := 0
	ts := notPointedServer(t, "app_gone", &purchase, &polls)
	var out bytes.Buffer
	o := buyTestOptions(&out)
	if err := domainsBuy(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop.com", "shop", o); err != nil {
		t.Fatalf("%v\n%s", err, &out)
	}
	if polls != 1 {
		t.Fatalf("polls=%d", polls)
	}
	got := out.String()
	for _, want := range []string{"shop went away", "not pointed at an app", "carlos domains point shop.com --app"} {
		if !strings.Contains(got, want) {
			t.Fatalf("output missing %q:\n%s", want, got)
		}
	}
}
