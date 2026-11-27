package console

import (
	"context"
	"regexp"
	"testing"
	"time"
)

// contactAutocomplete is the autofill token (HTML's autocomplete
// attribute) each contact field carries, so a browser fills a saved
// address into the form: on the saved-contact forms, the buy form's
// Registered to and the transfer form's.
var contactAutocomplete = map[string]string{
	"FirstName": "given-name", "LastName": "family-name", "Company": "organization", "Email": "email",
	"PhoneCountryCode": "tel-country-code", "Phone": "tel-national", "Street": "address-line1",
	"HouseNumber": "address-line2", "City": "address-level2", "State": "address-level1",
	"PostalCode": "postal-code", "Country": "country",
}

// wantContactAutocomplete fails unless every contact field in body is drawn
// with its token, at least min times each.
func wantContactAutocomplete(t *testing.T, body string, min int) {
	t.Helper()
	for name, token := range contactAutocomplete {
		re := regexp.MustCompile(`<(?:input|select) [^>]*name="` + name + `"[^>]* autocomplete="` + regexp.QuoteMeta(token) + `"`)
		if n := len(re.FindAllString(body, -1)); n < min {
			t.Errorf("%s drawn with autocomplete=%q %d times, want at least %d", name, token, n, min)
		}
	}
}

// TestSavedContactFormsAutocomplete: the Domains page's saved-contact edit
// form and its add form both carry the autofill tokens.
func TestSavedContactFormsAutocomplete(t *testing.T) {
	f := newPurchaseFixture(t)
	if _, err := f.st.AddSavedContact(context.Background(), f.acct.ID, purchaseContact(), time.Now()); err != nil {
		t.Fatal(err)
	}
	c, _ := f.ownerBrowser(t)
	status, _, body := get(t, c, f.acctURL("/domains"))
	if status != 200 {
		t.Fatalf("GET domains: %d %s", status, body)
	}
	wantContactAutocomplete(t, body, 2)
}
