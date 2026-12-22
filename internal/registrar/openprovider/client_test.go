package openprovider_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registrar"
	"github.com/carlosframework/platform/internal/registrar/openprovider"
)

const password = "test-password-secret"
const token = "20d65561c9636d262e59aec8582c20c7"

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name + ".json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func reply(t *testing.T, w http.ResponseWriter, name string) {
	t.Helper()
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(fixture(t, name))
}

func body(t *testing.T, r *http.Request) map[string]any {
	t.Helper()
	var b map[string]any
	if err := json.NewDecoder(r.Body).Decode(&b); err != nil {
		t.Error(err)
	}
	return b
}

func newClient(t *testing.T, h http.HandlerFunc, timeout time.Duration) *openprovider.Client {
	t.Helper()
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/auth/login" {
			b := body(t, r)
			if r.Method != "POST" || b["username"] != "test-user" || b["password"] != password {
				t.Errorf("login request: %s %v", r.Method, b)
			}
			reply(t, w, "login")
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+token {
			t.Error("missing bearer token")
		}
		h(w, r)
	}))
	t.Cleanup(s.Close)
	c, err := openprovider.New(openprovider.Config{BaseURL: s.URL + "/v1", Username: "test-user", Password: password, HTTP: &http.Client{Timeout: timeout}})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func registration() registrar.Registration {
	return registrar.Registration{Domain: "shop.example", Years: 2, OwnerHandle: "XX123456-XX", Key: "purchase-id", Nameservers: []string{"ns1.example", "ns2.example", "ns3.example", "ns4.example"}}
}

func TestNewRequiresFields(t *testing.T) {
	for _, field := range []string{"BaseURL", "Username", "Password"} {
		cfg := openprovider.Config{BaseURL: "https://api.openprovider.eu/v1", Username: "user", Password: password}
		reflect.ValueOf(&cfg).Elem().FieldByName(field).SetString("")
		if _, err := openprovider.New(cfg); err == nil || !strings.Contains(err.Error(), field) {
			t.Errorf("%s: %v", field, err)
		}
	}
}

func TestCheckParsesAvailabilityAndCost(t *testing.T) {
	for _, premium := range []bool{false, true} {
		t.Run(fmt.Sprint(premium), func(t *testing.T) {
			c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				b := body(t, r)
				if r.Method != "POST" || r.URL.Path != "/v1/domains/check" || b["with_price"] != true {
					t.Errorf("check: %s %s %v", r.Method, r.URL, b)
				}
				want := []any{map[string]any{"name": "shop", "extension": "example"}}
				if !reflect.DeepEqual(b["domains"], want) {
					t.Errorf("domains=%v", b["domains"])
				}
				raw := fixture(t, "check")
				if premium {
					raw = []byte(strings.Replace(string(raw), `"is_premium": false`, `"is_premium": true`, 1))
				}
				_, _ = w.Write(raw)
			}, time.Second)
			a, err := c.Check(context.Background(), "shop.example")
			want := registrar.Availability{Domain: "shop.example", Available: true, Premium: premium, Cost: registrar.Money{Currency: "eur", Minor: 899}}
			if err != nil || a != want {
				t.Fatalf("Check=%+v, %v; want %+v", a, err, want)
			}
		})
	}
}

func TestRegisterSendsAutorenewOffAndNameservers(t *testing.T) {
	req := registration()
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		b := body(t, r)
		if r.Method != "POST" || r.URL.Path != "/v1/domains" {
			t.Errorf("register: %s %s", r.Method, r.URL)
		}
		if b["autorenew"] != "off" || b["period"] != float64(req.Years) || b["is_private_whois_enabled"] != true {
			t.Errorf("body=%v", b)
		}
		if !reflect.DeepEqual(b["domain"], map[string]any{"name": "shop", "extension": "example"}) {
			t.Errorf("domain=%v", b["domain"])
		}
		for _, k := range []string{"owner_handle", "admin_handle", "tech_handle", "billing_handle"} {
			if b[k] != req.OwnerHandle {
				t.Errorf("%s=%v", k, b[k])
			}
		}
		var want []any
		for _, n := range req.Nameservers {
			want = append(want, map[string]any{"name": n})
		}
		if !reflect.DeepEqual(b["name_servers"], want) {
			t.Errorf("nameservers=%v", b["name_servers"])
		}
		if r.Header.Get("Idempotency-Key") != "" || strings.Contains(fmt.Sprint(b), req.Key) {
			t.Error("invented provider idempotency")
		}
		reply(t, w, "register")
	}, time.Second)
	got, err := c.Register(context.Background(), req)
	expires := time.Date(2020, 4, 29, 17, 15, 19, 0, time.UTC)
	if err != nil || got.Domain != req.Domain || got.RegistrarID != "123456789" || !got.Expires.Equal(expires) || !reflect.DeepEqual(got.Nameservers, req.Nameservers) {
		t.Fatalf("Register=%+v, %v", got, err)
	}
}

func TestRegisterTimeoutIsIndeterminate(t *testing.T) {
	var calls atomic.Int32
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		time.Sleep(100 * time.Millisecond)
		reply(t, w, "register")
	}, 50*time.Millisecond)
	_, err := c.Register(context.Background(), registration())
	if !errors.Is(err, registrar.ErrIndeterminate) || calls.Load() != 1 {
		t.Fatalf("error=%v calls=%d", err, calls.Load())
	}
}

func TestRegisterTakenIsUnavailable(t *testing.T) {
	for _, status := range []int{200, 400, 409} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			c := newClient(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(status); reply(t, w, "taken") }, time.Second)
			if _, err := c.Register(context.Background(), registration()); !errors.Is(err, registrar.ErrUnavailable) {
				t.Fatalf("error=%v", err)
			}
		})
	}
}

func TestReloginOnce401(t *testing.T) {
	for _, always := range []bool{false, true} {
		t.Run(fmt.Sprint(always), func(t *testing.T) {
			var logins, calls atomic.Int32
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/auth/login" {
					n := logins.Add(1)
					fmt.Fprintf(w, `{"code":0,"data":{"token":"token-%d"}}`, n)
					return
				}
				n := calls.Add(1)
				if r.Header.Get("Authorization") != fmt.Sprintf("Bearer token-%d", n) {
					t.Error("retry did not use refreshed token")
				}
				if b := body(t, r); b["autorenew"] != "off" {
					t.Error("retry lost request body")
				}
				if always || n == 1 {
					w.WriteHeader(401)
					return
				}
				reply(t, w, "register")
			}))
			defer s.Close()
			c, err := openprovider.New(openprovider.Config{BaseURL: s.URL, Username: "user", Password: password})
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.Register(context.Background(), registration())
			if (err != nil) != always || logins.Load() != 2 || calls.Load() != 2 {
				t.Fatalf("err=%v logins=%d calls=%d", err, logins.Load(), calls.Load())
			}
			if always && !errors.Is(err, registrar.ErrRefused) {
				t.Fatalf("second 401=%v", err)
			}
		})
	}
}

func TestStringRedactsSecrets(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) { reply(t, w, "balance") }, time.Second)
	if _, err := c.Balance(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := fmt.Sprintf("%v %#v", c, c)
	if strings.Contains(got, password) || strings.Contains(got, token) || !strings.HasPrefix(got, "openprovider(") || c.String() != c.GoString() {
		t.Fatalf("format=%s", got)
	}
}

func TestPrivacyRefusalNeverRetriesWithoutPrivacy(t *testing.T) {
	for _, code := range []int{19006, 19007} {
		for _, status := range []int{200, 400} {
			t.Run(fmt.Sprintf("%d/%d", code, status), func(t *testing.T) {
				var calls atomic.Int32
				c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					if body(t, r)["is_private_whois_enabled"] != true {
						t.Error("registration disabled privacy")
					}
					w.WriteHeader(status)
					fmt.Fprintf(w, `{"code":%d,"desc":"privacy not supported"}`, code)
				}, time.Second)
				_, err := c.Register(context.Background(), registration())
				if !errors.Is(err, registrar.ErrRefused) || calls.Load() != 1 {
					t.Fatalf("error=%v calls=%d", err, calls.Load())
				}
			})
		}
	}
}

func TestRegisterFailures(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		response string
		want     error
	}{
		{"server", 503, `{"code":19006,"desc":"privacy"}`, registrar.ErrIndeterminate},
		{"malformed", 200, `{"code":0,"data":`, registrar.ErrIndeterminate},
		{"empty", 200, `{}`, registrar.ErrIndeterminate},
		{"missing-data", 200, `{"code":0,"data":{}}`, registrar.ErrIndeterminate},
		{"pending", 200, `{"code":0,"data":{"id":123,"status":"REQ"}}`, registrar.ErrIndeterminate},
		{"refused", 422, `{"code":112,"desc":"address number required"}`, registrar.ErrRefused},
		{"non-json-refusal", 403, `Forbidden`, registrar.ErrRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.response)
			}, time.Second)
			_, err := c.Register(context.Background(), registration())
			if !errors.Is(err, tc.want) || calls.Load() != 1 {
				t.Fatalf("error=%v calls=%d", err, calls.Load())
			}
			if tc.name == "refused" && !strings.Contains(err.Error(), "address number required") {
				t.Fatal(err)
			}
		})
	}
}

func contact() registrar.Contact {
	return registrar.Contact{FirstName: "Test", LastName: "Person", Company: "Example company", Email: "alex@example.com", PhoneCountryCode: "44", Phone: "2079460000", Street: "Example Street", HouseNumber: "12A", City: "London", PostalCode: "SW1A 1AA", Country: "GB"}
}

func TestEnsureContact(t *testing.T) {
	for _, change := range []string{"new", "mutable", "FirstName", "LastName", "Company"} {
		t.Run(change, func(t *testing.T) {
			in := contact()
			existing := "XX123456-XX"
			if change == "new" {
				existing = ""
			} else if change != "mutable" {
				reflect.ValueOf(&in).Elem().FieldByName(change).SetString("Changed")
			}
			var calls []string
			c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls = append(calls, r.Method+" "+r.URL.Path)
				if r.Method == "GET" {
					reply(t, w, "contact-get")
					return
				}
				b := body(t, r)
				if b["email"] != in.Email {
					t.Errorf("email=%v", b["email"])
				}
				wantPhone := map[string]any{"country_code": "+44", "area_code": "207", "subscriber_number": "9460000"}
				if !reflect.DeepEqual(b["phone"], wantPhone) {
					t.Errorf("phone=%v", b["phone"])
				}
				wantAddress := map[string]any{"street": "Example Street", "number": "12A", "city": "London", "zipcode": "SW1A 1AA", "country": "GB"}
				if !reflect.DeepEqual(b["address"], wantAddress) {
					t.Errorf("address=%v", b["address"])
				}
				if r.Method == "PUT" {
					if _, ok := b["name"]; ok {
						t.Error("PUT contains immutable name")
					}
					if _, ok := b["company_name"]; ok {
						t.Error("PUT contains immutable company")
					}
					reply(t, w, "contact-update")
				} else {
					if !reflect.DeepEqual(b["name"], map[string]any{"first_name": in.FirstName, "last_name": in.LastName}) || b["company_name"] != in.Company {
						t.Errorf("identity=%v", b)
					}
					fmt.Fprint(w, `{"code":0,"data":{"handle":"NEW-HANDLE"}}`)
				}
			}, time.Second)
			got, err := c.EnsureContact(context.Background(), existing, in)
			want := []string{"POST /v1/customers"}
			wantHandle := "NEW-HANDLE"
			if change == "mutable" {
				want = []string{"GET /v1/customers/XX123456-XX", "PUT /v1/customers/XX123456-XX"}
				wantHandle = existing
			} else if change != "new" {
				want = append([]string{"GET /v1/customers/XX123456-XX"}, want...)
			}
			if err != nil || got != wantHandle || !reflect.DeepEqual(calls, want) {
				t.Fatalf("handle=%q err=%v calls=%v", got, err, calls)
			}
		})
	}
}

func TestContactAddressAndShortPhone(t *testing.T) {
	for _, tc := range []struct{ street, number, wantStreet, wantNumber, phone, area, subscriber string }{
		{"12 Example Street", "", "Example Street", "12", "12345", "1", "2345"},
		{"Example Street 12", "", "Example Street", "12", "123456", "12", "3456"},
		{"Example Street", "", "Example Street", "", "1234", "", "1234"},
		{"Example Street", "7B", "Example Street", "7B", "123", "", "123"},
	} {
		t.Run(tc.street+tc.phone, func(t *testing.T) {
			c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				b := body(t, r)
				a := b["address"].(map[string]any)
				p := b["phone"].(map[string]any)
				if a["street"] != tc.wantStreet || (tc.wantNumber != "" && a["number"] != tc.wantNumber) {
					t.Errorf("address=%v", a)
				}
				if tc.wantNumber == "" {
					if _, ok := a["number"]; ok {
						t.Error("number must be omitted")
					}
				}
				if p["area_code"] != tc.area || p["subscriber_number"] != tc.subscriber {
					t.Errorf("phone=%v", p)
				}
				reply(t, w, "contact-create")
			}, time.Second)
			in := contact()
			in.Street, in.HouseNumber, in.Phone = tc.street, tc.number, tc.phone
			if _, err := c.EnsureContact(context.Background(), "", in); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestLookupAndBalance(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" {
			t.Errorf("method=%s", r.Method)
		}
		switch r.URL.Path {
		case "/v1/domains":
			if r.URL.Query().Get("full_name") == "shop.example" {
				reply(t, w, "lookup")
			} else {
				fmt.Fprint(w, `{"code":0,"data":{"results":[],"total":0}}`)
			}
		case "/v1/resellers":
			if r.URL.Query().Get("with_settings") != "true" {
				t.Error("missing settings")
			}
			reply(t, w, "balance")
		default:
			t.Errorf("path=%s", r.URL.Path)
		}
	}, time.Second)
	got, found, err := c.Lookup(context.Background(), "shop.example")
	if err != nil || !found || got.Domain != "shop.example" || got.RegistrarID != "123456789" || got.Expires.IsZero() || !reflect.DeepEqual(got.Nameservers, []string{"ns1.example.com"}) {
		t.Fatalf("lookup=%+v %v %v", got, found, err)
	}
	if _, found, err := c.Lookup(context.Background(), "missing.example"); err != nil || found {
		t.Fatalf("missing=%v %v", found, err)
	}
	balance, err := c.Balance(context.Background())
	if err != nil || balance != (registrar.Money{Currency: "eur", Minor: 9999900}) {
		t.Fatalf("balance=%+v %v", balance, err)
	}
}

func TestLookupCannotConfirmPendingOrDeleted(t *testing.T) {
	for _, tc := range []struct {
		name, old, new string
		wantErr        bool
	}{
		{"pending", `"status": "ACT"`, `"status": "REQ"`, true},
		{"deleted", `"is_deleted": false`, `"is_deleted": true`, false},
		{"wrong-name", `"name": "shop"`, `"name": "other"`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, strings.Replace(string(fixture(t, "lookup")), tc.old, tc.new, 1))
			}, time.Second)
			_, found, err := c.Lookup(context.Background(), "shop.example")
			if found || (err != nil) != tc.wantErr {
				t.Fatalf("found=%v err=%v", found, err)
			}
		})
	}
}

func TestMoneyConversionAndInvalidResponses(t *testing.T) {
	for _, tc := range []struct {
		currency, amount string
		minor            int64
		bad              bool
	}{
		{"EUR", "8.99", 899, false}, {"USD", "1.005", 101, false}, {"JPY", "899", 899, false},
		{"KWD", "1.234", 1234, false}, {"EUR", "-2.50", -250, false},
		{"EUR", "92233720368547758.07", 9223372036854775807, false},
		{"EUR", "92233720368547758.08", 0, true}, {"EUR", "null", 0, true},
		{"ZZZ", "8.99", 0, true}, {"", "8.99", 0, true},
	} {
		t.Run(tc.currency+tc.amount, func(t *testing.T) {
			c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"code":0,"data":{"balance":%s,"settings":{"currency":%q}}}`, tc.amount, tc.currency)
			}, time.Second)
			got, err := c.Balance(context.Background())
			if (err != nil) != tc.bad || (!tc.bad && (got.Minor != tc.minor || got.Currency != strings.ToLower(tc.currency))) {
				t.Fatalf("money=%+v err=%v", got, err)
			}
		})
	}
}

func TestContactRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, handle, response string
		status                 int
	}{
		{"missing-identity", "XX123456-XX", `{"code":0,"data":{}}`, 200},
		{"missing-handle", "", `{"code":0,"data":{}}`, 200},
		{"missing-number", "", `{"code":112,"desc":"address number required"}`, 400},
		{"update-failed", "XX123456-XX", `{"code":0,"data":{"success":false}}`, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method == "GET" && tc.name == "update-failed" {
					reply(t, w, "contact-get")
					return
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.response)
			}, time.Second)
			if handle, err := c.EnsureContact(context.Background(), tc.handle, contact()); err == nil || handle != "" {
				t.Fatalf("handle=%q err=%v", handle, err)
			}
			if tc.name == "missing-identity" && calls.Load() != 1 {
				t.Fatalf("wrote after invalid identity: calls=%d", calls.Load())
			}
		})
	}
}

func TestRedirectDoesNotReplay(t *testing.T) {
	var calls atomic.Int32
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		http.Redirect(w, r, "/v1/replayed", http.StatusTemporaryRedirect)
	}, time.Second)
	if _, err := c.Register(context.Background(), registration()); !errors.Is(err, registrar.ErrIndeterminate) || calls.Load() != 1 {
		t.Fatalf("error=%v calls=%d", err, calls.Load())
	}
}

func TestErrorsRedactCredentials(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 112, "desc": password + " " + token + " test-user address number required"})
	}, time.Second)
	_, err := c.Register(context.Background(), registration())
	if err == nil || !errors.Is(err, registrar.ErrRefused) {
		t.Fatalf("error=%v", err)
	}
	for _, secret := range []string{password, token, "test-user"} {
		if strings.Contains(err.Error(), secret) {
			t.Error("credential in error")
		}
	}
	if !strings.Contains(err.Error(), "address number required") {
		t.Fatal("lost provider message")
	}
}

func TestCheckTakenAndMultiLabelExtension(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		b := body(t, r)
		if !reflect.DeepEqual(b["domains"], []any{map[string]any{"name": "shop", "extension": "co.uk"}}) {
			t.Errorf("domain=%v", b["domains"])
		}
		fmt.Fprint(w, `{"code":0,"data":{"results":[{"domain":"shop.co.uk","status":"active","is_premium":false}]}}`)
	}, time.Second)
	a, err := c.Check(context.Background(), "shop.co.uk")
	if err != nil || a.Available {
		t.Fatalf("Check=%+v %v", a, err)
	}
}

func TestRegisterUnknownProviderOutcomeIsIndeterminate(t *testing.T) {
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"code":199,"desc":"An unknown error has occurred"}`)
	}, time.Second)
	if _, err := c.Register(context.Background(), registration()); !errors.Is(err, registrar.ErrIndeterminate) {
		t.Fatal(err)
	}
}

func TestRegistryErrorMessagesAndSetupCodes(t *testing.T) {
	for _, status := range []int{200, 400, 500} {
		for _, code := range []int{399, 309, 19010} {
			t.Run(fmt.Sprintf("%d/%d", status, code), func(t *testing.T) {
				const message = "Nameserver creation or update failed: Parent domain does not exist for host"
				c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(status)
					fmt.Fprintf(w, `{"code":%d,"desc":%q}`, code, message+" "+password+" "+token)
				}, time.Second)
				_, err := c.Register(context.Background(), registration())
				if err == nil || !strings.Contains(err.Error(), message) {
					t.Fatalf("missing registry message: %v", err)
				}
				if strings.Contains(err.Error(), password) || strings.Contains(err.Error(), token) {
					t.Fatal("credentials leaked")
				}
				if status < 500 && (code == 309 || code == 19010) && (!errors.Is(err, registrar.ErrSetup) || !errors.Is(err, registrar.ErrRefused)) {
					t.Fatalf("setup not refused: %v", err)
				}
				if status == 500 && !errors.Is(err, registrar.ErrIndeterminate) {
					t.Fatalf("ambiguous register was made definite: %v", err)
				}
			})
		}
	}
}

// authCode is the request example's code from the transfer guide; it has
// characters that change under URL and HTML escaping.
const authCode = "gX38tslFG2#%F%%1"

func transferRequest() registrar.TransferRequest {
	return registrar.TransferRequest{Domain: "shop.example", AuthCode: authCode, OwnerHandle: "XX123456-XX", Key: "purchase-id", Nameservers: []string{"ns1.dns.example", "ns2.dns.example"}}
}

func TestRequestTransferSendsAutorenewOffNameserversHandles(t *testing.T) {
	req := transferRequest()
	var calls atomic.Int32
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		b := body(t, r)
		if r.Method != "POST" || r.URL.Path != "/v1/domains/transfer" || r.URL.RawQuery != "" {
			t.Errorf("transfer: %s %s", r.Method, r.URL)
		}
		if b["auth_code"] != authCode || b["autorenew"] != "off" || b["period"] != float64(1) || b["is_private_whois_enabled"] != true {
			t.Errorf("auth_code/autorenew/period/privacy: %v %v %v", b["autorenew"], b["period"], b["is_private_whois_enabled"])
		}
		if !reflect.DeepEqual(b["domain"], map[string]any{"name": "shop", "extension": "example"}) {
			t.Errorf("domain=%v", b["domain"])
		}
		for _, k := range []string{"owner_handle", "admin_handle", "tech_handle", "billing_handle"} {
			if b[k] != req.OwnerHandle {
				t.Errorf("%s=%v", k, b[k])
			}
		}
		want := []any{map[string]any{"name": "ns1.dns.example"}, map[string]any{"name": "ns2.dns.example"}}
		if !reflect.DeepEqual(b["name_servers"], want) {
			t.Errorf("nameservers=%v", b["name_servers"])
		}
		// Registration only: nothing may swap the domain's nameservers for a
		// provider group, template or the registry's copy.
		for _, k := range []string{"ns_group", "ns_template_id", "ns_template_name", "import_nameservers_from_registry", "import_contacts_from_registry", "is_dnssec_enabled", "dnssec_keys"} {
			if _, ok := b[k]; ok {
				t.Errorf("sent %s=%v", k, b[k])
			}
		}
		if r.Header.Get("Idempotency-Key") != "" || strings.Contains(fmt.Sprint(b), req.Key) {
			t.Error("invented provider idempotency")
		}
		reply(t, w, "transfer_request")
	}, time.Second)
	got, err := c.RequestTransfer(context.Background(), req)
	if err != nil || !reflect.DeepEqual(got, registrar.TransferStatus{State: registrar.TransferPending}) || calls.Load() != 1 {
		t.Fatalf("RequestTransfer=%+v, %v, calls=%d", got, err, calls.Load())
	}
}

func TestRequestTransferReplyStates(t *testing.T) {
	expires := time.Date(2020, 3, 31, 23, 59, 59, 0, time.UTC)
	for _, tc := range []struct {
		name, data string
		want       registrar.TransferState
		wantErr    error
	}{
		{"requested", `{"status":"REQ"}`, registrar.TransferPending, nil},
		{"requested-with-id", `{"id":123456789,"status":"REQ"}`, registrar.TransferPending, nil},
		{"realtime", `{"id":123456789,"status":"ACT","expiration_date":"2020-03-31 23:59:59"}`, registrar.TransferCompleted, nil},
		{"realtime-without-id", `{"status":"ACT","expiration_date":"2020-03-31 23:59:59"}`, registrar.TransferPending, nil},
		{"failed-reply", `{"status":"FAI"}`, "", registrar.ErrIndeterminate},
		{"unknown-status", `{"status":"PRE"}`, "", registrar.ErrIndeterminate},
		{"empty", `{}`, "", registrar.ErrIndeterminate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"code":0,"data":%s,"desc":""}`, tc.data)
			}, time.Second)
			got, err := c.RequestTransfer(context.Background(), transferRequest())
			if !errors.Is(err, tc.wantErr) || (tc.wantErr == nil && err != nil) || got.State != tc.want {
				t.Fatalf("RequestTransfer=%+v, %v", got, err)
			}
			if strings.Contains(tc.data, `"id"`) != (got.Ref == "123456789") {
				t.Fatalf("Ref=%q from %s", got.Ref, tc.data)
			}
			if tc.want == registrar.TransferCompleted {
				r := got.Registered
				if r.Domain != "shop.example" || r.RegistrarID != "123456789" || !r.Expires.Equal(expires) || !reflect.DeepEqual(r.Nameservers, transferRequest().Nameservers) {
					t.Fatalf("Registered=%+v", r)
				}
			}
		})
	}
}

func TestRequestTransferRefusesEmptyNameservers(t *testing.T) {
	var calls atomic.Int32
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1) }))
	defer s.Close()
	c, err := openprovider.New(openprovider.Config{BaseURL: s.URL, Username: "test-user", Password: password})
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*registrar.TransferRequest){
		func(r *registrar.TransferRequest) { r.Nameservers = nil },
		func(r *registrar.TransferRequest) { r.Nameservers = []string{} },
		func(r *registrar.TransferRequest) { r.Nameservers = []string{"ns1.dns.example", " "} },
		func(r *registrar.TransferRequest) { r.AuthCode = "" },
		func(r *registrar.TransferRequest) { r.OwnerHandle = "" },
		func(r *registrar.TransferRequest) { r.Domain = "example" },
	} {
		req := transferRequest()
		change(&req)
		if _, err := c.RequestTransfer(context.Background(), req); !errors.Is(err, registrar.ErrRefused) || errors.Is(err, registrar.ErrIndeterminate) {
			t.Errorf("%v: error=%v, want ErrRefused", req, err)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("refused request made %d HTTP calls", calls.Load())
	}
}

func TestRequestTransferTimeoutIsIndeterminate(t *testing.T) {
	var calls atomic.Int32
	release := make(chan struct{})
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.Copy(io.Discard, r.Body) // so the server notices the client hang up
		select {                           // the client gives up first
		case <-r.Context().Done():
		case <-release:
		}
	}, 50*time.Millisecond)
	t.Cleanup(func() { close(release) }) // runs before the server closes
	got, err := c.RequestTransfer(context.Background(), transferRequest())
	if !errors.Is(err, registrar.ErrIndeterminate) || errors.Is(err, registrar.ErrRefused) || got.State != "" || calls.Load() != 1 {
		t.Fatalf("status=%+v error=%v calls=%d", got, err, calls.Load())
	}
	for _, tc := range []struct {
		name     string
		status   int
		response string
	}{
		{"server", 503, `{"code":358,"desc":"Provided authorization code is incorrect"}`},
		{"redirect", 307, ``},
		{"malformed", 200, `{"code":0,"data":`},
		{"unknown-code-in-200", 200, `{"code":199,"desc":"An unknown error has occurred"}`},
		{"already-being-transferred", 400, `{"code":514,"desc":"The domain is already being transferred"}`},
		{"already-in-account", 400, `{"code":326,"desc":"This domain is already in your account"}`},
		// Only a documented refusal in a fully read answer is definite.
		{"unknown-error-in-4xx", 400, `{"code":199,"desc":"An unknown error has occurred"}`},
		{"undocumented-code-in-4xx", 422, `{"code":112,"desc":"address number required"}`},
		{"code-0-in-4xx", 400, `{"code":0,"desc":"bad request"}`},
		{"truncated-4xx", 400, `{"code":358,"desc":`},
		{"undecodable-4xx", 400, `{"code":358,"desc":{}}`},
		{"non-json-4xx", 403, `Forbidden`},
		{"empty-4xx", 400, ``},
		{"undecodable-setup-code", 400, `{"code":309,"desc":{}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if tc.status == 307 {
					http.Redirect(w, r, "/v1/replayed", tc.status)
					return
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.response)
			}, time.Second)
			if _, err := c.RequestTransfer(context.Background(), transferRequest()); !errors.Is(err, registrar.ErrIndeterminate) || errors.Is(err, registrar.ErrRefused) || calls.Load() != 1 {
				t.Fatalf("error=%v calls=%d", err, calls.Load())
			}
		})
	}
}

func TestRequestTransferBadAuthCodeIsRefused(t *testing.T) {
	// Codes from the API error catalogue: 317 empty, 318 incorrect or
	// missing, 352 validity expired, 358 provided code incorrect.
	for _, code := range []int{317, 318, 352, 358} {
		for _, status := range []int{200, 400} {
			t.Run(fmt.Sprintf("%d/%d", code, status), func(t *testing.T) {
				var calls atomic.Int32
				c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
					calls.Add(1)
					w.WriteHeader(status)
					raw := fixture(t, "transfer_refused")
					_, _ = w.Write([]byte(strings.Replace(string(raw), `"code": 358`, fmt.Sprintf(`"code": %d`, code), 1)))
				}, time.Second)
				got, err := c.RequestTransfer(context.Background(), transferRequest())
				if !errors.Is(err, registrar.ErrRefused) || errors.Is(err, registrar.ErrIndeterminate) || calls.Load() != 1 {
					t.Fatalf("error=%v calls=%d", err, calls.Load())
				}
				if !reflect.DeepEqual(got, registrar.TransferStatus{State: registrar.TransferFailed, Reason: "auth_code"}) {
					t.Fatalf("status=%+v", got)
				}
			})
		}
	}
}

func TestRequestTransferRefusalReasons(t *testing.T) {
	for _, tc := range []struct {
		code   int
		reason string
		setup  bool
	}{
		{328, "locked", false}, {369, "locked", false}, {19004, "recent", false},
		{313, "not_registered", false}, {322, "unsupported", false}, {547, "unsupported", false},
		{327, "expired", false}, {542, "expired", false},
		{19006, "rejected", false}, {19007, "rejected", false},
		{309, "rejected", true}, {19010, "rejected", true},
	} {
		t.Run(fmt.Sprint(tc.code), func(t *testing.T) {
			c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprintf(w, `{"code":%d,"desc":"refused"}`, tc.code)
			}, time.Second)
			got, err := c.RequestTransfer(context.Background(), transferRequest())
			if !errors.Is(err, registrar.ErrRefused) || errors.Is(err, registrar.ErrSetup) != tc.setup {
				t.Fatalf("error=%v", err)
			}
			if !reflect.DeepEqual(got, registrar.TransferStatus{State: registrar.TransferFailed, Reason: tc.reason}) {
				t.Fatalf("status=%+v", got)
			}
		})
	}
}

func TestTransferStatusMapsPendingCompletedFailedNone(t *testing.T) {
	expires := time.Date(2014, 7, 4, 17, 14, 44, 0, time.UTC)
	created := time.Date(2013, 7, 4, 17, 14, 44, 0, time.UTC) // the record's creation_date
	ref := "123456789"
	for _, tc := range []struct {
		name, old, new string
		want           registrar.TransferStatus
		wantErr        bool
	}{
		{"requested", "", "", registrar.TransferStatus{State: registrar.TransferPending, Ref: ref, Created: created}, false},
		{"pending", `"status": "REQ"`, `"status": "PEN"`, registrar.TransferStatus{State: registrar.TransferPending, Ref: ref, Created: created}, false},
		{"active", `"status": "REQ"`, `"status": "ACT"`, registrar.TransferStatus{State: registrar.TransferCompleted, Ref: ref, Created: created, Registered: registrar.Registered{Domain: "shop.example", RegistrarID: "123456789", Expires: expires, Nameservers: []string{"ns1.dns.example", "ns2.dns.example"}}}, false},
		{"failed", `"status": "REQ"`, `"status": "FAI"`, registrar.TransferStatus{State: registrar.TransferFailed, Ref: ref, Created: created}, false},
		{"rejected", `"status": "REQ"`, `"status": "REJ"`, registrar.TransferStatus{State: registrar.TransferFailed, Reason: "rejected", Ref: ref, Created: created}, false},
		{"no-creation-date", `"creation_date": "2013-07-04 17:14:44"`, `"creation_date": ""`, registrar.TransferStatus{State: registrar.TransferPending, Ref: ref}, false},
		{"deleted", `"is_deleted": false`, `"is_deleted": true`, registrar.TransferStatus{State: registrar.TransferNone}, false},
		{"unknown-status", `"status": "REQ"`, `"status": "PRE"`, registrar.TransferStatus{}, true},
		{"active-without-expiry", `"status": "REQ"`, `"status": "ACT", "expiration_date": ""`, registrar.TransferStatus{}, true},
		{"wrong-name", `"name": "shop"`, `"name": "other"`, registrar.TransferStatus{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/v1/domains" || r.URL.Query().Get("full_name") != "shop.example" {
					t.Errorf("status read: %s %s", r.Method, r.URL)
				}
				raw := string(fixture(t, "transfer_status"))
				if tc.old != "" {
					raw = strings.Replace(raw, tc.old, tc.new, 1)
				}
				fmt.Fprint(w, raw)
			}, time.Second)
			got, err := c.TransferStatus(context.Background(), "shop.example", "")
			if (err != nil) != tc.wantErr || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("TransferStatus=%+v, %v; want %+v", got, err, tc.want)
			}
		})
	}
	t.Run("not-in-account", func(t *testing.T) {
		c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, `{"code":0,"data":{"results":[],"total":0}}`)
		}, time.Second)
		if got, err := c.TransferStatus(context.Background(), "shop.example", ""); err != nil || !reflect.DeepEqual(got, registrar.TransferStatus{State: registrar.TransferNone}) {
			t.Fatalf("TransferStatus=%+v, %v", got, err)
		}
	})
	for _, response := range []string{`{"code":0,"data":{}}`, `{"code":0,"data":`, `{"code":399,"desc":"registry"}`} {
		t.Run("unreadable/"+response, func(t *testing.T) {
			for _, status := range []int{200, 500} {
				c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(status)
					fmt.Fprint(w, response)
				}, time.Second)
				got, err := c.TransferStatus(context.Background(), "shop.example", "")
				if err == nil || got.State != "" || !errors.Is(err, registrar.ErrIndeterminate) || errors.Is(err, registrar.ErrRefused) {
					t.Fatalf("%d: an unreadable answer became %+v, %v", status, got, err)
				}
			}
		})
	}
	// Documented "not ours" codes: 320 not in your account, 500 not
	// registered with the provider.
	for _, code := range []int{320, 500} {
		t.Run(fmt.Sprint("code-", code), func(t *testing.T) {
			c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(400)
				fmt.Fprintf(w, `{"code":%d,"desc":"not here"}`, code)
			}, time.Second)
			if got, err := c.TransferStatus(context.Background(), "shop.example", ""); err != nil || !reflect.DeepEqual(got, registrar.TransferStatus{State: registrar.TransferNone}) {
				t.Fatalf("TransferStatus=%+v, %v", got, err)
			}
		})
	}
	// Absence needs a complete, decoded, non-redirect answer.
	for _, tc := range []struct {
		name     string
		status   int
		response string
	}{
		{"redirect", 302, `{"code":320,"desc":"not here"}`},
		{"server", 503, `{"code":320,"desc":"not here"}`},
		{"undecodable", 400, `{"code":320,"desc":{}}`},
		{"truncated", 400, `{"code":320,"desc":`},
	} {
		t.Run("absence-unreadable/"+tc.name, func(t *testing.T) {
			c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				if tc.status == 302 {
					w.Header().Set("Location", "/v1/elsewhere")
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.response)
			}, time.Second)
			got, err := c.TransferStatus(context.Background(), "shop.example", "")
			if !errors.Is(err, registrar.ErrIndeterminate) || errors.Is(err, registrar.ErrRefused) || got.State != "" {
				t.Fatalf("TransferStatus=%+v, %v", got, err)
			}
		})
	}
}

// transferRecords is a list answer holding one record per (id, status,
// creation date), each the transfer_status fixture's record with those
// three changed: an earlier failed transfer of the domain and a retry.
func transferRecords(t *testing.T, records ...[3]string) string {
	t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(fixture(t, "transfer_status"), &doc); err != nil {
		t.Fatal(err)
	}
	data := doc["data"].(map[string]any)
	base := data["results"].([]any)[0].(map[string]any)
	var results []any
	for _, r := range records {
		rec := map[string]any{}
		for k, v := range base {
			rec[k] = v
		}
		id, _ := strconv.ParseInt(r[0], 10, 64)
		rec["id"], rec["status"], rec["creation_date"] = id, r[1], r[2]
		results = append(results, rec)
	}
	data["results"], data["total"] = results, len(results)
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestTransferStatusPicksItsOwnRecord: a domain whose first transfer failed
// has two records once it is retried. A ref reads exactly its record (one
// not there is none); with no ref the newest by creation date answers, with
// its Ref and Created so the caller can tell whose it is.
func TestTransferStatusPicksItsOwnRecord(t *testing.T) {
	answer := transferRecords(t, [3]string{"111", "FAI", "2026-11-20 09:00:00"}, [3]string{"222", "REQ", "2026-11-21 10:30:00"})
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, answer) }, time.Second)
	ctx := context.Background()
	for _, tc := range []struct {
		ref  string
		want registrar.TransferStatus
	}{
		{"", registrar.TransferStatus{State: registrar.TransferPending, Ref: "222", Created: time.Date(2026, 11, 21, 10, 30, 0, 0, time.UTC)}},
		{"222", registrar.TransferStatus{State: registrar.TransferPending, Ref: "222", Created: time.Date(2026, 11, 21, 10, 30, 0, 0, time.UTC)}},
		{"111", registrar.TransferStatus{State: registrar.TransferFailed, Ref: "111", Created: time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)}},
		{"333", registrar.TransferStatus{State: registrar.TransferNone}},
	} {
		got, err := c.TransferStatus(ctx, "shop.example", tc.ref)
		if err != nil || !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("ref %q: TransferStatus=%+v, %v; want %+v", tc.ref, got, err, tc.want)
		}
	}
	// Order in the answer does not matter.
	answer = transferRecords(t, [3]string{"222", "REQ", "2026-11-21 10:30:00"}, [3]string{"111", "FAI", "2026-11-20 09:00:00"})
	if got, err := c.TransferStatus(ctx, "shop.example", ""); err != nil || got.Ref != "222" {
		t.Fatalf("newest first: %+v, %v", got, err)
	}
	// A list that says there are more records than it holds is unreadable.
	answer = strings.Replace(transferRecords(t, [3]string{"222", "REQ", "2026-11-21 10:30:00"}), `"total":1`, `"total":2`, 1)
	if got, err := c.TransferStatus(ctx, "shop.example", "222"); !errors.Is(err, registrar.ErrIndeterminate) {
		t.Fatalf("partial list: %+v, %v", got, err)
	}
	// With no ref and no creation dates, nothing says which is newest.
	answer = transferRecords(t, [3]string{"111", "FAI", ""}, [3]string{"222", "REQ", ""})
	if got, err := c.TransferStatus(ctx, "shop.example", ""); !errors.Is(err, registrar.ErrIndeterminate) {
		t.Fatalf("undated records: %+v, %v", got, err)
	}
}

// TestTransferRecordsListsEveryRecord: each live record of the name, read
// with its Ref and Created; deleted ones left out; a partial or unreadable
// list is indeterminate; not in our account is an empty list.
func TestTransferRecordsListsEveryRecord(t *testing.T) {
	answer := transferRecords(t, [3]string{"111", "FAI", "2026-11-20 09:00:00"}, [3]string{"222", "ACT", "2026-11-21 10:30:00"})
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, answer) }, time.Second)
	ctx := context.Background()
	got, err := c.TransferRecords(ctx, "shop.example")
	if err != nil || len(got) != 2 {
		t.Fatalf("TransferRecords=%+v, %v", got, err)
	}
	byRef := map[string]registrar.TransferStatus{}
	for _, r := range got {
		byRef[r.Ref] = r
	}
	if byRef["111"].State != registrar.TransferFailed || !byRef["111"].Created.Equal(time.Date(2026, 11, 20, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("earlier record: %+v", byRef["111"])
	}
	if act := byRef["222"]; act.State != registrar.TransferCompleted || act.Registered.RegistrarID != "222" || act.Registered.Expires.IsZero() {
		t.Fatalf("active record: %+v", act)
	}
	answer = strings.Replace(transferRecords(t, [3]string{"111", "FAI", "2026-11-20 09:00:00"}, [3]string{"222", "REQ", "2026-11-21 10:30:00"}), `"is_deleted":false`, `"is_deleted":true`, 1)
	if got, err := c.TransferRecords(ctx, "shop.example"); err != nil || len(got) != 1 || got[0].Ref != "222" {
		t.Fatalf("deleted record listed: %+v, %v", got, err)
	}
	for name, a := range map[string]string{
		"partial":        strings.Replace(transferRecords(t, [3]string{"222", "REQ", "2026-11-21 10:30:00"}), `"total":1`, `"total":2`, 1),
		"unknown status": transferRecords(t, [3]string{"222", "PRE", "2026-11-21 10:30:00"}),
	} {
		answer = a
		if got, err := c.TransferRecords(ctx, "shop.example"); !errors.Is(err, registrar.ErrIndeterminate) {
			t.Fatalf("%s: %+v, %v", name, got, err)
		}
	}
	answer = `{"code":0,"data":{"results":[],"total":0}}`
	if got, err := c.TransferRecords(ctx, "shop.example"); err != nil || len(got) != 0 {
		t.Fatalf("none: %+v, %v", got, err)
	}
}

func TestCheckTransferParsesCostAndLock(t *testing.T) {
	cost := registrar.Money{Currency: "eur", Minor: 899}
	for _, tc := range []struct {
		name, old, new string
		want           registrar.TransferCheck
		priced         bool
	}{
		{"locked", "", "", registrar.TransferCheck{Domain: "shop.example", Reason: "locked", Cost: cost}, true},
		{"server-locked", "Domain Status: clientTransferProhibited", "Domain Status: serverTransferProhibited", registrar.TransferCheck{Domain: "shop.example", Reason: "locked", Cost: cost}, true},
		{"unlocked", "Domain Status: clientTransferProhibited https://icann.org/epp#clientTransferProhibited", "Domain Status: ok https://icann.org/epp#ok", registrar.TransferCheck{Domain: "shop.example", Transferable: true, Cost: cost}, true},
		{"lock-named-outside-status", "Domain Status: clientTransferProhibited https://icann.org/epp#clientTransferProhibited", "Domain Status: ok\\nRemarks: see clientTransferProhibited", registrar.TransferCheck{Domain: "shop.example", Transferable: true, Cost: cost}, true},
		{"redemption", "clientTransferProhibited https://icann.org/epp#clientTransferProhibited", "redemptionPeriod https://icann.org/epp#redemptionPeriod", registrar.TransferCheck{Domain: "shop.example", Reason: "expired", Cost: cost}, true},
		{"no-whois", `"whois": "Domain Name`, `"whois": "", "unused": "`, registrar.TransferCheck{Domain: "shop.example", Transferable: true, Cost: cost}, true},
		{"premium", `"is_premium": false`, `"is_premium": true`, registrar.TransferCheck{Domain: "shop.example", Reason: "locked", Cost: cost, Premium: true}, true},
		{"free", `"status": "active"`, `"status": "free"`, registrar.TransferCheck{Domain: "shop.example", Reason: "not_registered"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var priced atomic.Bool
			c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "POST /v1/domains/check":
					b := body(t, r)
					if !reflect.DeepEqual(b["domains"], []any{map[string]any{"name": "shop", "extension": "example"}}) || b["with_whois"] != true {
						t.Errorf("check body=%v", b)
					}
					raw := string(fixture(t, "transfer_check"))
					if tc.old != "" {
						raw = strings.Replace(raw, tc.old, tc.new, 1)
					}
					fmt.Fprint(w, raw)
				case "GET /v1/domains/prices":
					priced.Store(true)
					q := r.URL.Query()
					if q.Get("domain.name") != "shop" || q.Get("domain.extension") != "example" || q.Get("operation") != "transfer" {
						t.Errorf("price query=%v", q)
					}
					reply(t, w, "transfer_price")
				default:
					t.Errorf("unexpected %s %s", r.Method, r.URL)
				}
			}, time.Second)
			got, err := c.CheckTransfer(context.Background(), "shop.example")
			if err != nil || got != tc.want || priced.Load() != tc.priced {
				t.Fatalf("CheckTransfer=%+v, %v (priced %v); want %+v", got, err, priced.Load(), tc.want)
			}
		})
	}
	t.Run("premium-price", func(t *testing.T) {
		c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/domains/check" {
				reply(t, w, "transfer_check")
				return
			}
			fmt.Fprint(w, strings.Replace(string(fixture(t, "transfer_price")), `"is_premium": false`, `"is_premium": true`, 1))
		}, time.Second)
		if got, err := c.CheckTransfer(context.Background(), "shop.example"); err != nil || !got.Premium {
			t.Fatalf("CheckTransfer=%+v, %v", got, err)
		}
	})
	t.Run("price-unreadable", func(t *testing.T) {
		c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/domains/check" {
				reply(t, w, "transfer_check")
				return
			}
			fmt.Fprint(w, `{"code":0,"data":{"price":{}}}`)
		}, time.Second)
		if got, err := c.CheckTransfer(context.Background(), "shop.example"); err == nil || got.Transferable {
			t.Fatalf("CheckTransfer=%+v, %v", got, err)
		}
	})
	t.Run("unsupported-extension", func(t *testing.T) {
		c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/domains/check" {
				reply(t, w, "transfer_check")
				return
			}
			w.WriteHeader(400)
			fmt.Fprint(w, `{"code":322,"desc":"Domains with this extension cannot be transferred"}`)
		}, time.Second)
		if got, err := c.CheckTransfer(context.Background(), "shop.example"); err != nil || got != (registrar.TransferCheck{Domain: "shop.example", Reason: "unsupported"}) {
			t.Fatalf("CheckTransfer=%+v, %v", got, err)
		}
	})
	t.Run("unsupported-extension-unreadable", func(t *testing.T) {
		c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/domains/check" {
				reply(t, w, "transfer_check")
				return
			}
			w.WriteHeader(400)
			fmt.Fprint(w, `{"code":322,"desc":{}}`)
		}, time.Second)
		if got, err := c.CheckTransfer(context.Background(), "shop.example"); err == nil || got.Reason != "" {
			t.Fatalf("CheckTransfer=%+v, %v", got, err)
		}
	})
}

func TestAuthCodeNeverInErrorText(t *testing.T) {
	echoes := []string{authCode, strings.ToUpper(authCode), url.QueryEscape(authCode), url.PathEscape(authCode), html.EscapeString(authCode)}
	for _, status := range []int{200, 400, 500} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
				_ = json.NewEncoder(w).Encode(map[string]any{
					"code": 358,
					"desc": "Provided authorization code is incorrect: " + strings.Join(echoes, " ") + " " + password + " " + token,
					"data": map[string]any{"auth_code": authCode},
				})
			}, time.Second)
			got, err := c.RequestTransfer(context.Background(), transferRequest())
			if err == nil {
				t.Fatal("echoing refusal accepted")
			}
			text := strings.ToLower(fmt.Sprintf("%v %+v %#v %s %v", err, err, err, err.Error(), got))
			for _, secret := range []string{"gx38tslfg2", password, token} {
				if strings.Contains(text, secret) {
					t.Fatalf("secret %q in error text: %s", secret, text)
				}
			}
			// Transfer errors carry only our classification and the numeric
			// codes, never provider text.
			if strings.Contains(text, "provided authorization code") || !strings.Contains(err.Error(), "code 358") {
				t.Fatalf("error text: %v", err)
			}
		})
	}
	// A status read has no auth code to scrub with: provider text must not
	// reach the error at all.
	for _, status := range []int{200, 400, 422, 500} {
		t.Run(fmt.Sprint("status-read/", status), func(t *testing.T) {
			c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
				reply(t, w, "transfer_status_echo")
			}, time.Second)
			got, err := c.TransferStatus(context.Background(), "shop.example", "")
			if err == nil || !errors.Is(err, registrar.ErrIndeterminate) {
				t.Fatalf("TransferStatus=%+v, %v", got, err)
			}
			text := strings.ToLower(fmt.Sprintf("%v %+v %#v %v", err, err, err, got))
			if strings.Contains(text, "gx38tslfg2") || strings.Contains(text, "registry refused") || !strings.Contains(text, "code 399") {
				t.Fatalf("error text: %s", text)
			}
		})
	}
}

func TestRegisterWithoutWhoisPrivacy(t *testing.T) {
	req := registration()
	req.PublicWhois = true
	var sent any
	c := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		sent = body(t, r)["is_private_whois_enabled"]
		_, _ = w.Write(fixture(t, "register"))
	}, time.Second)
	if _, err := c.Register(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	if sent != false {
		t.Fatalf("is_private_whois_enabled=%v; want false", sent)
	}
}
