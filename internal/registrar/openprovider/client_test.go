package openprovider_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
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
