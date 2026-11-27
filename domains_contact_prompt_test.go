package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/registrar"
)

func TestDomainsContactPhoneParse(t *testing.T) {
	for _, tc := range []struct {
		in, country, code, number, err string
	}{
		{in: "+353 87 123 4567", code: "353", number: "871234567"},
		{in: "087 123 4567", country: "IE", code: "353", number: "871234567"},
		{in: "087-123-4567", country: "ie", code: "353", number: "871234567"},
		{in: "+353 (0)87 123-4567", code: "353", number: "871234567"},
		{in: "+3538712345 67", code: "353", number: "871234567"},
		{in: "+353871234567", code: "353", number: "871234567"},
		{in: "0035387 1234567", code: "353", number: "871234567"},
		{in: "+1 (555) 010-0123", code: "1", number: "5550100123"},
		{in: "+15550100123", code: "1", number: "5550100123"},
		{in: "(555) 010.0123", country: "US", code: "1", number: "5550100123"},
		{in: "020 7123 4567", country: "GB", code: "44", number: "2071234567"},
		{in: "+44 (0)20 7123 4567", country: "IE", code: "44", number: "2071234567"},
		{in: "06 1234 5678", country: "IT", code: "39", number: "0612345678"},
		{in: "+39 06 1234 5678", code: "39", number: "0612345678"},
		{in: "+81 3 1234 5678", code: "81", number: "312345678"},
		{in: "", country: "IE", err: "contactPhoneRequired"},
		{in: "   ", country: "IE", err: "contactPhoneRequired"},
		{in: "3 1234 5678", country: "JP", code: "81", number: "312345678"},
		{in: "87 123 4567", err: "contactPhoneCode"},
		// The code is found by its digits, however they are spaced.
		{in: "+81312345678", code: "81", number: "312345678"},
		{in: "+120 2555 0123", code: "1", number: "2025550123"},
		{in: "+1 202 555 0123", country: "IE", code: "1", number: "2025550123"},
		{in: "+44 7700 900123", code: "44", number: "7700900123"},
		{in: "+7 495 123 45 67", code: "7", number: "4951234567"},
		{in: "+380 44 123 4567", code: "380", number: "441234567"},
		{in: "044 123 4567", country: "UA", code: "380", number: "441234567"},
		{in: "+999 123", err: "contactPhoneCode"},
		{in: "+999123456789", err: "contactPhoneCode"},
		{in: "+0 87 123 4567", err: "contactPhoneCode"},
		{in: "87 123 4567", country: "AQ", err: "contactPhoneCode"},
		// The whole number, code included, is 7 to 15 digits; the
		// smallest plans pass.
		{in: "+290 2345", code: "290", number: "2345"},
		{in: "+683 4002", code: "683", number: "4002"},
		{in: "+353 87 1", err: "contactPhoneLength"},
		{in: "+353 87 123 4567 8901", err: "contactPhoneLength"},
		{in: "+353 871 234 567 890", code: "353", number: "871234567890"},
		{in: "0871", country: "IE", err: "contactPhoneLength"},
		{in: "087 ABC 4567", country: "IE", err: "contactPhoneChars"},
		{in: "+353 87 123 4567 ext 2", err: "contactPhoneChars"},
		{in: "+353", err: "contactPhoneNumber"},
		{in: "+353 0", err: "contactPhoneNumber"},
		{in: "+", err: "contactPhoneNumber"},
	} {
		t.Run(tc.in+"/"+tc.country, func(t *testing.T) {
			code, number, err := parseContactPhone(tc.in, tc.country)
			if tc.err != "" {
				if err == nil || err.Error() != domainsBuyCopy[tc.err] {
					t.Fatalf("err=%v want %q", err, domainsBuyCopy[tc.err])
				}
				return
			}
			if err != nil || code != tc.code || number != tc.number {
				t.Fatalf("got %q %q %v, want %q %q", code, number, err, tc.code, tc.number)
			}
			// What the parse gives, the server takes.
			c := serverValidContact
			c.PhoneCountryCode, c.Phone = code, number
			if err := c.Validate(); err != nil {
				t.Fatalf("server refuses the parsed phone: %v", err)
			}
		})
	}
}

func TestDomainsContactFieldChecks(t *testing.T) {
	field := func(key string) contactField {
		for _, f := range contactFields {
			if f.key == key {
				return f
			}
		}
		t.Fatalf("no field %s", key)
		return contactField{}
	}
	required := func(key string) string {
		return fmt.Sprintf(domainsBuyCopy["contactRequired"], strings.ToLower(domainsBuyCopy[key]))
	}
	for _, tc := range []struct {
		key, in, want, err string
	}{
		{key: "firstName", in: " Paul ", want: "Paul"},
		{key: "firstName", in: "", err: required("firstName")},
		{key: "lastName", in: "", err: required("lastName")},
		{key: "company", in: "", want: ""},
		{key: "houseNumber", in: "", want: ""},
		{key: "state", in: "", want: ""},
		{key: "street", in: "", err: required("street")},
		{key: "city", in: "", err: required("city")},
		{key: "postalCode", in: "", err: required("postalCode")},
		{key: "postalCode", in: "D01 A123", want: "D01 A123"},
		{key: "email", in: "paul@example.com", want: "paul@example.com"},
		{key: "email", in: "p.c+domains@mail.example.ie", want: "p.c+domains@mail.example.ie"},
		{key: "email", in: "", err: required("email")},
		{key: "email", in: "paul", err: domainsBuyCopy["contactEmailInvalid"]},
		{key: "email", in: "paul@example", err: domainsBuyCopy["contactEmailInvalid"]},
		{key: "email", in: "@example.com", err: domainsBuyCopy["contactEmailInvalid"]},
		{key: "email", in: "paul@@example.com", err: domainsBuyCopy["contactEmailInvalid"]},
		// Quoted local parts, which the server takes, may hold @ and spaces;
		// the address splits at its last @.
		{key: "email", in: `"a@b"@example.com`, want: `"a@b"@example.com`},
		{key: "email", in: `"a b"@example.com`, want: `"a b"@example.com`},
		{key: "email", in: `"a b"@example .com`, err: domainsBuyCopy["contactEmailInvalid"]},
		{key: "email", in: `a b"@example.com`, err: domainsBuyCopy["contactEmailInvalid"]},
		{key: "email", in: "paul @example.com", err: domainsBuyCopy["contactEmailInvalid"]},
		{key: "email", in: "paul@example.com.", err: domainsBuyCopy["contactEmailInvalid"]},
		{key: "email", in: "paul@.example.com", err: domainsBuyCopy["contactEmailInvalid"]},
		{key: "country", in: "ie", want: "IE"},
		{key: "country", in: " Gb ", want: "GB"},
		{key: "country", in: "", err: required("country")},
		{key: "country", in: "IRL", err: domainsBuyCopy["contactCountryInvalid"]},
		{key: "country", in: "I3", err: domainsBuyCopy["contactCountryInvalid"]},
	} {
		t.Run(tc.key+"/"+tc.in, func(t *testing.T) {
			var c registrar.Contact
			err := field(tc.key).apply(&c, tc.in)
			if tc.err != "" {
				if err == nil || err.Error() != tc.err {
					t.Fatalf("err=%v want %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := field(tc.key).shown(c); got != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
		})
	}
}

// TestDomainsContactFormAsksWhatTheServerRequires: a blank answer is refused
// exactly for the fields registrar.Contact.Validate requires, and a contact
// every check passes is one the server takes.
func TestDomainsContactFormAsksWhatTheServerRequires(t *testing.T) {
	if err := serverValidContact.Validate(); err != nil {
		t.Fatalf("the sample contact is not valid: %v", err)
	}
	for _, f := range contactFields {
		blank := serverValidContact
		var probe registrar.Contact
		probe.Country = "IE"
		blankErr := f.apply(&probe, "")
		switch f.key {
		case "phone":
			blank.Phone, blank.PhoneCountryCode = "", ""
		default:
			plainSet := map[string]*string{"firstName": &blank.FirstName, "lastName": &blank.LastName, "company": &blank.Company,
				"email": &blank.Email, "street": &blank.Street, "houseNumber": &blank.HouseNumber, "city": &blank.City,
				"state": &blank.State, "postalCode": &blank.PostalCode, "country": &blank.Country}
			*plainSet[f.key] = ""
		}
		if serverRequires := blank.Validate() != nil; serverRequires != (blankErr != nil) {
			t.Errorf("%s: server requires=%v, form refuses blank=%v", f.key, serverRequires, blankErr != nil)
		}
	}
	ok, c := checkedContact(registrar.Contact{FirstName: "Jane", LastName: "Buyer", Email: "jane@example.com",
		PhoneCountryCode: "353", Phone: "0871234567", Street: "Main Street", City: "Dublin", PostalCode: "D01 A123", Country: "ie"})
	if !ok {
		t.Fatal("a good contact failed the checks")
	}
	if err := c.Validate(); err != nil || c.Country != "IE" || c.Phone != "871234567" {
		t.Fatalf("checked contact %+v: %v", c, err)
	}
}

// contactFlowServer is a console for the contact flow tests: a check, a
// purchase door, the saved contacts and the contact save, recording each
// purchase and save body.
type contactFlowServer struct {
	*httptest.Server
	mu        sync.Mutex
	purchases []map[string]json.RawMessage
	saves     []registrar.Contact
}

func newContactFlowServer(t *testing.T, quoteCurrency, contacts string, purchase func(n int, w http.ResponseWriter)) *contactFlowServer {
	t.Helper()
	cs := &contactFlowServer{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+buyTestPath+"/check", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"domain":"shop.com","available":true,"price":1299,"currency":%q}`, quoteCurrency)
	})
	mux.HandleFunc("GET "+buyTestPath+"/contacts", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, contacts) })
	mux.HandleFunc("POST "+buyTestPath+"/contacts", func(w http.ResponseWriter, r *http.Request) {
		var c registrar.Contact
		if err := json.NewDecoder(r.Body).Decode(&c); err != nil {
			t.Error(err)
		}
		cs.mu.Lock()
		cs.saves = append(cs.saves, c)
		cs.mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"id": "dc_new", "contact": c})
	})
	mux.HandleFunc("POST "+buyTestPath+"/purchases", func(w http.ResponseWriter, r *http.Request) {
		var in map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
		}
		cs.mu.Lock()
		cs.purchases = append(cs.purchases, in)
		n := len(cs.purchases)
		cs.mu.Unlock()
		purchase(n, w)
	})
	cs.Server = httptest.NewServer(mux)
	t.Cleanup(cs.Close)
	return cs
}

// recorded is the purchase and save bodies so far, read under the lock the
// handlers write them under.
func (cs *contactFlowServer) recorded() ([]map[string]json.RawMessage, []registrar.Contact) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	return append([]map[string]json.RawMessage(nil), cs.purchases...), append([]registrar.Contact(nil), cs.saves...)
}

func contactRefused(w http.ResponseWriter) {
	w.WriteHeader(422)
	fmt.Fprint(w, `{"code":"contact","error":"check the contact details"}`)
}

// TestDomainsBuyContactFormFlow: with no saved contact, the form offers the
// signed-in address and the country the account's billing currency names
// (GBP, so GB), and Enter keeps
// them; a blank phone says why and asks again; the number takes the
// country's calling code; and when the console still refuses the contact,
// the details are offered for saving and saved through the contacts door.
func TestDomainsBuyContactFormFlow(t *testing.T) {
	cs := newContactFlowServer(t, "gbp", `{"contacts":[],"billing_currency":"gbp"}`, func(n int, w http.ResponseWriter) { contactRefused(w) })
	var out bytes.Buffer
	o := buyTestOptions(&out)
	o.yes, o.terminal, o.noWait = false, true, true
	o.in = strings.NewReader(strings.Join([]string{
		"y",                 // buy this domain?
		"Jane", "Buyer", "", // names, no company
		"",                          // Email: keep the signed-in address
		"Main Street", "4", "Leeds", // street, house number, city
		"", "LS1 1AA", // no state, postal code
		"",              // Country: keep GB, from the billing currency
		"",              // Phone left blank: asked again
		"0113 496 0000", // a national number: GB's code, trunk 0 dropped
		"",              // save these details? Enter is yes
	}, "\n") + "\n")
	err := domainsBuy(context.Background(), newTestSession(cs.URL), apiAcct{Seg: "bab"}, "shop.com", "shop", o)
	if err == nil || !strings.Contains(err.Error(), "check the contact details") {
		t.Fatalf("err=%v, want the console's refusal; output:\n%s", err, &out)
	}
	text := out.String()
	for _, want := range []string{
		"First Name: ", "Company (optional): ",
		"Email [a@keymail.dev]: ",
		"Country [GB]: ",
		domainsBuyCopy["contactPhoneRequired"] + "\n",
		domainsBuyCopy["contactSaveOffer"],
		"saved as contact dc_new. use it next time with --contact dc_new\n",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("output lacks %q:\n%s", want, text)
		}
	}
	if n := strings.Count(text, "Phone: "); n != 2 {
		t.Errorf("Phone asked %d times, want 2 (blank, then again):\n%s", n, text)
	}
	if !strings.Contains(text, "Postal Code: ") || strings.Index(text, "Country [GB]: ") > strings.Index(text, "Phone: ") {
		t.Errorf("country must be asked before the phone:\n%s", text)
	}
	want := registrar.Contact{FirstName: "Jane", LastName: "Buyer", Email: "a@keymail.dev", PhoneCountryCode: "44", Phone: "1134960000",
		Street: "Main Street", HouseNumber: "4", City: "Leeds", PostalCode: "LS1 1AA", Country: "GB"}
	purchases, saves := cs.recorded()
	if len(purchases) != 2 || len(saves) != 1 || saves[0] != want {
		t.Fatalf("purchases=%d saves=%+v, want one save of %+v", len(purchases), saves, want)
	}
	var sent registrar.Contact
	if err := json.Unmarshal(purchases[1]["contact"], &sent); err != nil || sent != want {
		t.Fatalf("second purchase sent %+v (%v), want %+v", sent, err, want)
	}
}

// TestDomainsBuyContactFormPicksSavedFirst: with saved contacts, the first
// question picks one, Enter taking the most recent. One the console
// refused walks the form with its values as defaults, Enter keeping each;
// only what it lacks (here the phone) needs typing. A purchase that then
// starts offers no save: the start saved the contact.
func TestDomainsBuyContactFormPicksSavedFirst(t *testing.T) {
	const contacts = `{"contacts":[
 {"id":"dc_recent","contact":{"first_name":"Ada","last_name":"Lovelace","email":"ada@example.com","street":"Example Road","city":"London","postal_code":"N1 1AA","country":"GB"}},
 {"id":"dc_older","contact":{"first_name":"Jane","last_name":"Buyer","email":"buyer@example.test","phone_country_code":"353","phone":"871234567","street":"Main Street","city":"Dublin","postal_code":"D01 A123","country":"IE"}}]}`
	cs := newContactFlowServer(t, "gbp", contacts, func(n int, w http.ResponseWriter) {
		if n == 1 {
			contactRefused(w)
			return
		}
		fmt.Fprint(w, `{"id":"p1","state":"awaiting_payment","checkout_url":"https://checkout.example/p1"}`)
	})
	var out bytes.Buffer
	o := buyTestOptions(&out)
	o.yes, o.terminal, o.noWait = false, true, true
	// confirm, Enter picks 1, Enter keeps ten fields, a blank phone, then one.
	o.in = strings.NewReader("y\n" + "\n" + strings.Repeat("\n", 10) + "\n" + "+44 20 7123 4567\n")
	if err := domainsBuy(context.Background(), newTestSession(cs.URL), apiAcct{Seg: "bab"}, "shop.com", "shop", o); err != nil {
		t.Fatalf("err=%v output:\n%s", err, &out)
	}
	text := out.String()
	for _, want := range []string{
		domainsBuyCopy["contactPickHeader"] + "\n  1  Ada Lovelace (ada@example.com)\n  2  Jane Buyer (buyer@example.test)\n",
		domainsBuyCopy["contactPickPrompt"],
		"First Name [Ada]: ", "Last Name [Lovelace]: ", "Email [ada@example.com]: ", "Postal Code [N1 1AA]: ", "Country [GB]: ",
		"Phone: ", domainsBuyCopy["contactPhoneRequired"],
	} {
		if !strings.Contains(text, want) {
			t.Errorf("output lacks %q:\n%s", want, text)
		}
	}
	if strings.Index(text, domainsBuyCopy["contactPickPrompt"]) > strings.Index(text, "First Name") {
		t.Errorf("picking a saved contact must be the first question:\n%s", text)
	}
	purchases, saves := cs.recorded()
	if strings.Contains(text, domainsBuyCopy["contactSaveOffer"]) || len(saves) != 0 {
		t.Errorf("a started purchase offered a save:\n%s", text)
	}
	var sent registrar.Contact
	json.Unmarshal(purchases[1]["contact"], &sent)
	want := registrar.Contact{FirstName: "Ada", LastName: "Lovelace", Email: "ada@example.com", PhoneCountryCode: "44", Phone: "2071234567",
		Street: "Example Road", City: "London", PostalCode: "N1 1AA", Country: "GB"}
	if sent != want {
		t.Fatalf("sent %+v want %+v", sent, want)
	}
}

// TestDomainsContactPickUsesAValidSavedContactAsIs: a saved contact every
// check passes is used without walking the form, and is not typed.
func TestDomainsContactPickUsesAValidSavedContactAsIs(t *testing.T) {
	saved := []apiSavedContact{
		{ID: "dc_a", Contact: registrar.Contact{FirstName: "Ada"}},
		{ID: "dc_b", Contact: registrar.Contact{FirstName: "Jane", LastName: "Buyer", Email: "buyer@example.test", PhoneCountryCode: "353",
			Phone: "871234567", Street: "Main Street", City: "Dublin", PostalCode: "D01 A123", Country: "IE"}},
	}
	var out bytes.Buffer
	c, typed, err := promptDomainContact(bufio.NewScanner(strings.NewReader("7\n2\n")), &out, contactKnown{saved: saved})
	if err != nil || typed || c == nil || *c != saved[1].Contact {
		t.Fatalf("c=%+v typed=%v err=%v\n%s", c, typed, err, &out)
	}
	if !strings.Contains(out.String(), fmt.Sprintf(domainsBuyCopy["contactPickInvalid"], 2)) || strings.Contains(out.String(), "First Name") {
		t.Fatalf("output:\n%s", &out)
	}
}

// TestDomainsTransferOffersToSaveTypedContact: a transfer that fails to
// start after the form keeps the details: they are offered for saving.
func TestDomainsTransferOffersToSaveTypedContact(t *testing.T) {
	var mu sync.Mutex
	var saves []registrar.Contact
	starts := 0
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+buyTestPath+"/transfers/check", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"domain":"shop.com","price":1200,"currency":"eur","nameservers":["ns1.example-dns.test"]}`)
	})
	mux.HandleFunc("GET "+buyTestPath+"/contacts", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"contacts":[]}`) })
	mux.HandleFunc("POST "+buyTestPath+"/contacts", func(w http.ResponseWriter, r *http.Request) {
		var c registrar.Contact
		json.NewDecoder(r.Body).Decode(&c)
		mu.Lock()
		saves = append(saves, c)
		mu.Unlock()
		json.NewEncoder(w).Encode(map[string]any{"id": "dc_new", "contact": c})
	})
	mux.HandleFunc("POST "+buyTestPath+"/transfers", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		starts++
		n := starts
		mu.Unlock()
		if n == 1 {
			contactRefused(w)
			return
		}
		w.WriteHeader(409)
		fmt.Fprint(w, `{"error":"the domain is locked at its current registrar"}`)
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	var out bytes.Buffer
	o := transferTestOptions(t, &out)
	o.contactFile, o.yes, o.terminal, o.noWait = "", false, true, true
	o.in = strings.NewReader(strings.Join([]string{"y", "Jane", "Buyer", "", "jane@example.ie", "Main Street", "", "Dublin", "", "D01 A123",
		"ie", "+353 87 123 4567", "y"}, "\n") + "\n")
	err := domainsTransfer(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop.com", o)
	if err == nil || !strings.Contains(err.Error(), "locked") {
		t.Fatalf("err=%v\n%s", err, &out)
	}
	if strings.Contains(out.String(), "Country [") {
		t.Errorf("the euro names no one country, so none is offered:\n%s", &out)
	}
	want := registrar.Contact{FirstName: "Jane", LastName: "Buyer", Email: "jane@example.ie", PhoneCountryCode: "353", Phone: "871234567",
		Street: "Main Street", City: "Dublin", PostalCode: "D01 A123", Country: "IE"}
	mu.Lock()
	got := append([]registrar.Contact(nil), saves...)
	mu.Unlock()
	if len(got) != 1 || got[0] != want || !strings.Contains(out.String(), "saved as contact dc_new") {
		t.Fatalf("saves=%+v\n%s", got, &out)
	}
}

// TestDomainsBuyNoBillingCurrencyNoCountryDefault: an account with no
// billing currency of its own is quoted in the price book's default (USD
// here, or any other), and that names no country: the form offers no
// Country default, from a console that says "" and from one that predates
// the field alike.
func TestDomainsBuyNoBillingCurrencyNoCountryDefault(t *testing.T) {
	for _, tc := range []struct{ name, quote, contacts string }{
		{"usd default, none set", "usd", `{"contacts":[],"billing_currency":""}`},
		{"gbp quote, none set", "gbp", `{"contacts":[],"billing_currency":""}`},
		{"console without the field", "usd", `{"contacts":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cs := newContactFlowServer(t, tc.quote, tc.contacts, func(n int, w http.ResponseWriter) {
				if n == 1 {
					contactRefused(w)
					return
				}
				fmt.Fprint(w, `{"id":"p1","state":"awaiting_payment"}`)
			})
			var out bytes.Buffer
			o := buyTestOptions(&out)
			o.yes, o.terminal, o.noWait = false, true, true
			o.in = strings.NewReader(strings.Join([]string{"y", "Jane", "Buyer", "", "", "Main Street", "", "Austin", "TX", "78701",
				"",                   // Country: no default, so Enter is refused and it is asked again
				"us", "512 555 0100", // then a national number takes the country's code
			}, "\n") + "\n")
			if err := domainsBuy(context.Background(), newTestSession(cs.URL), apiAcct{Seg: "bab"}, "shop.com", "shop", o); err != nil {
				t.Fatalf("err=%v\n%s", err, &out)
			}
			text := out.String()
			if strings.Contains(text, "Country [") {
				t.Fatalf("a Country default with no billing currency set:\n%s", text)
			}
			if n := strings.Count(text, "Country: "); n != 2 {
				t.Fatalf("Country asked %d times, want 2:\n%s", n, text)
			}
			var sent registrar.Contact
			purchases, _ := cs.recorded()
			json.Unmarshal(purchases[1]["contact"], &sent)
			if sent.Country != "US" || sent.PhoneCountryCode != "1" || sent.Phone != "5125550100" {
				t.Fatalf("sent %+v", sent)
			}
		})
	}
}

// TestCallingCodesArePrefixFree: every code is one to three digits and none
// is the start of another, so the longest-prefix match is the only one;
// each country the price book names by currency, and US, has its code.
func TestCallingCodesArePrefixFree(t *testing.T) {
	if len(callingCodes) < 230 {
		t.Fatalf("%d countries, want the whole E.164 table", len(callingCodes))
	}
	for country, code := range callingCodes {
		if len(country) != 2 || len(code) < 1 || len(code) > 3 || strings.Trim(code, "0123456789") != "" || code[0] == '0' {
			t.Errorf("%s: code %q", country, code)
		}
		for other := range knownCallingCodes {
			if other != code && strings.HasPrefix(other, code) {
				t.Errorf("%s's code %s is a prefix of %s", country, code, other)
			}
		}
	}
	for country, code := range map[string]string{"IE": "353", "GB": "44", "US": "1", "AT": "43", "BE": "32", "BG": "359", "HR": "385",
		"CY": "357", "CZ": "420", "DK": "45", "EE": "372", "FI": "358", "FR": "33", "DE": "49", "GR": "30", "HU": "36", "IT": "39",
		"LV": "371", "LT": "370", "LU": "352", "MT": "356", "NL": "31", "PL": "48", "PT": "351", "RO": "40", "SK": "421", "SI": "386",
		"ES": "34", "SE": "46"} {
		if callingCodes[country] != code {
			t.Errorf("%s: %q, want %q", country, callingCodes[country], code)
		}
	}
	// Every assigned geographic code (ITU-T E.164 list) is known, Ascension's
	// 247 included, so no reachable number is refused for its code.
	for _, code := range strings.Fields(`1 7 20 27 30 31 32 33 34 36 39 40 41 43 44 45 46 47 48 49 51 52 53 54 55 56 57 58
		60 61 62 63 64 65 66 81 82 84 86 90 91 92 93 94 95 98 211 212 213 216 218 220 221 222 223 224 225 226 227 228 229
		230 231 232 233 234 235 236 237 238 239 240 241 242 243 244 245 246 247 248 249 250 251 252 253 254 255 256 257 258
		260 261 262 263 264 265 266 267 268 269 290 291 297 298 299 350 351 352 353 354 355 356 357 358 359 370 371 372 373
		374 375 376 377 378 380 381 382 383 385 386 387 389 420 421 423 500 501 502 503 504 505 506 507 508 509 590 591 592
		593 594 595 596 597 598 599 670 672 673 674 675 676 677 678 679 680 681 682 683 685 686 687 688 689 690 691 692 850
		852 853 855 856 880 886 960 961 962 963 964 965 966 967 968 970 971 972 973 974 975 976 977 992 993 994 995 996 998`) {
		if !knownCallingCodes[code] {
			t.Errorf("assigned code %s is not known", code)
		}
	}
	if got := callingCodeOf("2476666"); got != "247" {
		t.Errorf("Ascension: %q, want 247", got)
	}
}

// TestDomainsBuyNoSaveOfferWhenTheStartIsUncertain: after the form, a start
// whose outcome is not known (the answer lost, a 5xx, an unreadable 200)
// may have started and saved the contact itself, so nothing is offered:
// the error is printed as it is, and no contact is added.
func TestDomainsBuyNoSaveOfferWhenTheStartIsUncertain(t *testing.T) {
	for _, tc := range []struct {
		name   string
		answer func(w http.ResponseWriter)
	}{
		{"response lost", func(w http.ResponseWriter) {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close()
		}},
		{"5xx", func(w http.ResponseWriter) {
			w.WriteHeader(502)
			fmt.Fprint(w, `{"error":"bad gateway"}`)
		}},
		{"unreadable 200", func(w http.ResponseWriter) { fmt.Fprint(w, `{"id":`) }},
		{"4xx without words", func(w http.ResponseWriter) { w.WriteHeader(400); fmt.Fprint(w, `<html>`) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cs := newContactFlowServer(t, "gbp", `{"contacts":[],"billing_currency":"gbp"}`, func(n int, w http.ResponseWriter) {
				if n == 1 {
					contactRefused(w)
					return
				}
				tc.answer(w)
			})
			var out bytes.Buffer
			o := buyTestOptions(&out)
			o.yes, o.terminal, o.noWait = false, true, true
			o.in = strings.NewReader(strings.Join([]string{"y", "Jane", "Buyer", "", "jane@example.com", "Main Street", "", "Leeds", "", "LS1 1AA",
				"", "0113 496 0000", "y"}, "\n") + "\n")
			err := domainsBuy(context.Background(), newTestSession(cs.URL), apiAcct{Seg: "bab"}, "shop.com", "shop", o)
			if err == nil {
				t.Fatalf("no error\n%s", &out)
			}
			purchases, saves := cs.recorded()
			if strings.Contains(out.String(), domainsBuyCopy["contactSaveOffer"]) || len(saves) != 0 || len(purchases) != 2 {
				t.Fatalf("uncertain start offered a save (saves=%d purchases=%d):\n%s", len(saves), len(purchases), &out)
			}
		})
	}
}

// TestDomainsBuyContactFileDefaultsMergeFieldByField: a refused contact
// file without an email or a country gets them from the account: the
// signed-in address and the billing currency's country, read from the
// contacts list on this path too. What the file has wins.
func TestDomainsBuyContactFileDefaultsMergeFieldByField(t *testing.T) {
	cs := newContactFlowServer(t, "gbp", `{"contacts":[],"billing_currency":"gbp"}`, func(n int, w http.ResponseWriter) {
		if n == 1 {
			contactRefused(w)
			return
		}
		fmt.Fprint(w, `{"id":"p1","state":"awaiting_payment"}`)
	})
	var out bytes.Buffer
	o := buyTestOptions(&out)
	o.yes, o.terminal, o.noWait = false, true, true
	o.contactFile = filepath.Join(t.TempDir(), "contact.json")
	writeTransferTestFile(t, o.contactFile, `{"first_name":"Jane","last_name":"Buyer","phone_country_code":"44","phone":"1134960000","street":"Main Street","city":"Leeds","postal_code":"LS1 1AA"}`)
	o.in = strings.NewReader("y\n" + strings.Repeat("\n", 11))
	if err := domainsBuy(context.Background(), newTestSession(cs.URL), apiAcct{Seg: "bab"}, "shop.com", "shop", o); err != nil {
		t.Fatalf("err=%v\n%s", err, &out)
	}
	text := out.String()
	for _, want := range []string{"First Name [Jane]: ", "Email [a@keymail.dev]: ", "Country [GB]: ", "Phone [+44 1134960000]: "} {
		if !strings.Contains(text, want) {
			t.Errorf("output lacks %q:\n%s", want, text)
		}
	}
	var sent registrar.Contact
	purchases, _ := cs.recorded()
	json.Unmarshal(purchases[1]["contact"], &sent)
	want := registrar.Contact{FirstName: "Jane", LastName: "Buyer", Email: "a@keymail.dev", PhoneCountryCode: "44", Phone: "1134960000",
		Street: "Main Street", City: "Leeds", PostalCode: "LS1 1AA", Country: "GB"}
	if sent != want {
		t.Fatalf("sent %+v want %+v", sent, want)
	}
}

func TestMergeContactDefaultsOrder(t *testing.T) {
	file := registrar.Contact{FirstName: "File", Phone: "871234567"} // a phone without its code is no phone
	saved := registrar.Contact{FirstName: "Saved", LastName: "Contact", Email: "saved@example.com", PhoneCountryCode: "44", Phone: "2071234567", Country: "GB"}
	account := registrar.Contact{Email: "login@example.com", Country: "US"}
	got := mergeContactDefaults(file, saved, account)
	want := registrar.Contact{FirstName: "File", LastName: "Contact", Email: "saved@example.com", PhoneCountryCode: "44", Phone: "2071234567", Country: "GB"}
	if got != want {
		t.Fatalf("got %+v want %+v", got, want)
	}
	if got := mergeContactDefaults(file, account); got.Email != "login@example.com" || got.Country != "US" || got.Phone != "" {
		t.Fatalf("got %+v", got)
	}
}

// TestDomainsBuyContactFileNeverTakesSavedDetails: a refused contact file
// is filled in from the account only, never from a saved contact, which
// may be someone else: a field the file lacks and the account does not
// know is asked with no default, though a saved contact has a value.
func TestDomainsBuyContactFileNeverTakesSavedDetails(t *testing.T) {
	const contacts = `{"billing_currency":"gbp","contacts":[
 {"id":"dc_other","contact":{"first_name":"Ada","last_name":"Lovelace","company":"Engines Ltd","email":"ada@example.com","phone_country_code":"44","phone":"2071234567","street":"Example Road","house_number":"12","city":"London","state":"Greater London","postal_code":"N1 1AA","country":"GB"}}]}`
	cs := newContactFlowServer(t, "gbp", contacts, func(n int, w http.ResponseWriter) {
		if n == 1 {
			contactRefused(w)
			return
		}
		fmt.Fprint(w, `{"id":"p1","state":"awaiting_payment"}`)
	})
	var out bytes.Buffer
	o := buyTestOptions(&out)
	o.yes, o.terminal, o.noWait = false, true, true
	o.contactFile = filepath.Join(t.TempDir(), "contact.json")
	writeTransferTestFile(t, o.contactFile, `{"first_name":"Jane","last_name":"Buyer"}`)
	// Enter keeps each default; the fields with none are typed.
	o.in = strings.NewReader(strings.Join([]string{"y", "", "", "", "", "Main Street", "", "Leeds", "", "LS1 1AA", "", "0113 496 0000"}, "\n") + "\n")
	if err := domainsBuy(context.Background(), newTestSession(cs.URL), apiAcct{Seg: "bab"}, "shop.com", "shop", o); err != nil {
		t.Fatalf("err=%v\n%s", err, &out)
	}
	text := out.String()
	for _, want := range []string{"First Name [Jane]: ", "Company (optional): ", "Email [a@keymail.dev]: ", "Street: ", "House Number (optional): ",
		"City: ", "State or Province (optional): ", "Postal Code: ", "Country [GB]: ", "Phone: "} {
		if !strings.Contains(text, want) {
			t.Errorf("output lacks %q:\n%s", want, text)
		}
	}
	for _, leaked := range []string{"Ada", "Lovelace", "Engines", "ada@example.com", "Example Road", "London", "N1 1AA", "2071234567"} {
		if strings.Contains(text, leaked) {
			t.Errorf("a saved contact's %q was offered on the contact-file path:\n%s", leaked, text)
		}
	}
	if strings.Contains(text, domainsBuyCopy["contactPickHeader"]) {
		t.Errorf("the contact-file path asked to pick a saved contact:\n%s", text)
	}
	purchases, _ := cs.recorded()
	var sent registrar.Contact
	json.Unmarshal(purchases[1]["contact"], &sent)
	want := registrar.Contact{FirstName: "Jane", LastName: "Buyer", Email: "a@keymail.dev", PhoneCountryCode: "44", Phone: "1134960000",
		Street: "Main Street", City: "Leeds", PostalCode: "LS1 1AA", Country: "GB"}
	if sent != want {
		t.Fatalf("sent %+v want %+v", sent, want)
	}
}
