package registrar_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registrar"
	"github.com/carlosframework/platform/internal/registrar/registrartest"
)

func fullContact() registrar.Contact {
	return registrar.Contact{
		FirstName: "Alex", LastName: "Example", Email: "alex@example.com",
		PhoneCountryCode: "44", Phone: "2079460000", Street: "1 Example Street", City: "London",
		PostalCode: "SW1A 1AA", Country: "GB",
	}
}

func TestContactValidateRequiresFields(t *testing.T) {
	if err := (registrar.Contact{}).Validate(); err == nil || !strings.Contains(err.Error(), "FirstName") {
		t.Fatalf("empty contact: got %v, want error naming FirstName", err)
	}
	if err := fullContact().Validate(); err != nil {
		t.Fatalf("full contact: %v", err)
	}
	for _, field := range []string{"FirstName", "LastName", "Email", "PhoneCountryCode", "Phone", "Street", "City", "PostalCode", "Country"} {
		t.Run(field, func(t *testing.T) {
			for _, blank := range []string{"", " \t\n"} {
				c := fullContact()
				reflect.ValueOf(&c).Elem().FieldByName(field).SetString(blank)
				if err := c.Validate(); err == nil || !strings.Contains(err.Error(), field) {
					t.Errorf("%s=%q: got %v, want error naming %s", field, blank, err, field)
				}
			}
		})
	}
	for _, country := range []string{"gb", "GBR", "G1", " G", "Gé"} {
		t.Run(country, func(t *testing.T) {
			c := fullContact()
			c.Country = country
			if err := c.Validate(); err == nil || !strings.Contains(err.Error(), "Country") {
				t.Errorf("Country=%q: got %v, want error naming Country", country, err)
			}
		})
	}
}

func TestFakeRegisterIsIdempotentByKey(t *testing.T) {
	f := registrartest.New()
	var provider registrar.Registrar = f
	r := registrar.Registration{
		Domain: "shop.example", Years: 1, Key: "purchase-1", OwnerHandle: "contact-1",
		Nameservers: []string{"ns1.example", "ns2.example"},
	}
	first, err := provider.Register(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	second, err := provider.Register(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("replayed registration = %+v, want %+v", second, first)
	}
	if !reflect.DeepEqual(f.Calls, []string{"register:shop.example"}) {
		t.Fatalf("Calls = %v, want one register:shop.example", f.Calls)
	}
	if first.Domain != r.Domain || first.RegistrarID == "" || first.Expires.IsZero() || !reflect.DeepEqual(first.Nameservers, r.Nameservers) {
		t.Fatalf("registration = %+v, request = %+v", first, r)
	}
}

func TestFakeRegisterErrorIsOneShot(t *testing.T) {
	ctx := context.Background()
	for _, injected := range []error{registrar.ErrUnavailable, registrar.ErrRefused, registrar.ErrIndeterminate} {
		t.Run(injected.Error(), func(t *testing.T) {
			f := registrartest.New()
			f.RegisterErr = injected
			r := registrar.Registration{Domain: "shop.example", Years: 1, Key: "purchase-1"}
			if _, err := f.Register(ctx, r); !errors.Is(err, injected) {
				t.Fatalf("Register error = %v, want %v", err, injected)
			}
			if f.RegisterErr != nil || len(f.Domains) != 0 {
				t.Fatalf("failed registration: RegisterErr=%v, Domains=%v", f.RegisterErr, f.Domains)
			}
			first, err := f.Register(ctx, r)
			if err != nil {
				t.Fatalf("retry: %v", err)
			}
			f.RegisterErr = registrar.ErrRefused
			replayed, err := f.Register(ctx, r)
			if err != nil || !reflect.DeepEqual(replayed, first) || f.RegisterErr != registrar.ErrRefused {
				t.Fatalf("replay: result=%+v, err=%v, pending error=%v", replayed, err, f.RegisterErr)
			}
			if !reflect.DeepEqual(f.Calls, []string{"register:shop.example", "register:shop.example"}) {
				t.Fatalf("Calls = %v", f.Calls)
			}
		})
	}
}

func TestFakeStoredRegistrationsAreIndependent(t *testing.T) {
	f := registrartest.New()
	ctx := context.Background()
	r := registrar.Registration{Domain: "shop.example", Years: 1, Key: "purchase-1", Nameservers: []string{"ns1.example"}}
	first, err := f.Register(ctx, r)
	if err != nil {
		t.Fatal(err)
	}
	r.Nameservers[0] = "changed-input.example"
	first.Nameservers[0] = "changed-output.example"
	lookedUp, found, err := f.Lookup(ctx, r.Domain)
	if err != nil || !found || lookedUp.Nameservers[0] != "ns1.example" {
		t.Fatalf("Lookup = %+v, %v, %v", lookedUp, found, err)
	}
	lookedUp.Nameservers[0] = "changed-lookup.example"
	f.Domains[r.Domain] = registrar.Registered{Domain: r.Domain}
	replayed, err := f.Register(ctx, r)
	if err != nil || replayed.Nameservers[0] != "ns1.example" {
		t.Fatalf("replay = %+v, %v", replayed, err)
	}
	r.Domain, r.Key = "other.example", "purchase-2"
	other, err := f.Register(ctx, r)
	if err != nil || other.Domain != r.Domain || other.RegistrarID == replayed.RegistrarID {
		t.Fatalf("second key = %+v, %v", other, err)
	}
}

func TestFakeCheckContactLookupAndBalance(t *testing.T) {
	f := registrartest.New()
	ctx := context.Background()
	a := registrar.Availability{Domain: "shop.example", Available: true, Premium: true, Cost: registrar.Money{Currency: "eur", Minor: 899}}
	f.Available[a.Domain] = a
	if got, err := f.Check(ctx, a.Domain); err != nil || got != a {
		t.Fatalf("Check = %+v, %v; want %+v", got, err, a)
	}
	if got, err := f.Check(ctx, "unknown.example"); err != nil || got.Available || got.Domain != "unknown.example" {
		t.Fatalf("unknown Check = %+v, %v", got, err)
	}
	handle, err := f.EnsureContact(ctx, "", fullContact())
	if err != nil || handle == "" {
		t.Fatalf("EnsureContact = %q, %v", handle, err)
	}
	if updated, err := f.EnsureContact(ctx, handle, fullContact()); err != nil || updated != handle {
		t.Fatalf("update contact = %q, %v; want %q", updated, err, handle)
	}
	if _, err := f.EnsureContact(ctx, "", registrar.Contact{}); err == nil {
		t.Fatal("empty contact accepted")
	}
	if _, found, err := f.Lookup(ctx, a.Domain); err != nil || found {
		t.Fatalf("unregistered Lookup = %v, %v", found, err)
	}
	f.Domains[a.Domain] = registrar.Registered{Domain: a.Domain, RegistrarID: "seeded"}
	if got, found, err := f.Lookup(ctx, a.Domain); err != nil || !found || got.RegistrarID != "seeded" {
		t.Fatalf("seeded Lookup = %+v, %v, %v", got, found, err)
	}
	if got, err := f.Check(ctx, a.Domain); err != nil || got.Available {
		t.Fatalf("registered Check = %+v, %v", got, err)
	}
	f.BalanceMoney = registrar.Money{Currency: "eur", Minor: 10000}
	if got, err := f.Balance(ctx); err != nil || got != f.BalanceMoney {
		t.Fatalf("Balance = %+v, %v", got, err)
	}
	wantCalls := []string{"check:shop.example", "check:unknown.example", "contact:", "contact:" + handle, "contact:", "lookup:shop.example", "lookup:shop.example", "check:shop.example", "balance"}
	if !reflect.DeepEqual(f.Calls, wantCalls) {
		t.Fatalf("Calls = %v, want %v", f.Calls, wantCalls)
	}
}

func TestContactStructuredPhone(t *testing.T) {
	for _, tc := range []struct{ field, value string }{
		{"PhoneCountryCode", "+44"}, {"PhoneCountryCode", "1234"},
		{"PhoneCountryCode", "４４"}, {"PhoneCountryCode", "4x"},
		{"Phone", "+442079460000"}, {"Phone", "207 9460000"},
		{"Phone", "２０７９４６００００"}, {"Phone", "123-4567"},
	} {
		c := fullContact()
		reflect.ValueOf(&c).Elem().FieldByName(tc.field).SetString(tc.value)
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), tc.field) {
			t.Errorf("%s=%q: got %v", tc.field, tc.value, err)
		}
		if _, err := registrartest.New().EnsureContact(context.Background(), "", c); err == nil {
			t.Errorf("fake accepted %s=%q", tc.field, tc.value)
		}
	}
	for _, cc := range []string{"1", "44", "353"} {
		c := fullContact()
		c.PhoneCountryCode, c.HouseNumber = cc, "12A"
		if err := c.Validate(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFakeContactIdentity(t *testing.T) {
	f := registrartest.New()
	ctx := context.Background()
	c := fullContact()
	h, err := f.EnsureContact(ctx, "", c)
	if err != nil {
		t.Fatal(err)
	}
	c.Phone, c.HouseNumber = "123456789", "12"
	if got, err := f.EnsureContact(ctx, h, c); err != nil || got != h {
		t.Fatalf("mutable contact = %q, %v", got, err)
	}
	c.LastName = "Changed"
	if got, err := f.EnsureContact(ctx, h, c); err != nil || got == h || got == "" {
		t.Fatalf("new identity = %q, %v", got, err)
	}
}

func TestContactJSONSnakeCase(t *testing.T) {
	wire := `{"first_name":"Alex","last_name":"Example","company":"Shop","email":"alex@example.com","phone_country_code":"44","phone":"2079460000","street":"Example Street","house_number":"1","city":"London","state":"London","postal_code":"SW1A 1AA","country":"GB"}`
	want := fullContact()
	want.Company = "Shop"
	want.Street = "Example Street"
	want.HouseNumber = "1"
	want.State = "London"
	var got registrar.Contact
	if err := json.Unmarshal([]byte(wire), &got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("decoded %+v want %+v", got, want)
	}
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var gotMap, wantMap map[string]string
	if err := json.Unmarshal(raw, &gotMap); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(wire), &wantMap); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotMap, wantMap) {
		t.Errorf("wire %s", raw)
	}
}

const transferAuthCode = "gX38tslFG2#%F%%1"

func transferRequest() registrar.TransferRequest {
	return registrar.TransferRequest{
		Domain: "shop.example", AuthCode: transferAuthCode, OwnerHandle: "contact-1", Key: "purchase-1",
		Nameservers: []string{"ns1.dns.example", "ns2.dns.example"},
	}
}

func TestTransferRequestStringRedactsAuthCode(t *testing.T) {
	r := transferRequest()
	for _, got := range []string{
		fmt.Sprintf("%v %#v %+v", r, r, r),
		fmt.Sprintf("%s %q %x %d", r, r, r, r),
		fmt.Sprintf("%v %+v %#v", &r, []registrar.TransferRequest{r}, []registrar.TransferRequest{r}),
		fmt.Sprintf("%+v %#v", struct{ R registrar.TransferRequest }{r}, struct{ R registrar.TransferRequest }{r}),
		r.String() + r.GoString(),
	} {
		if strings.Contains(got, transferAuthCode) || strings.Contains(got, "gX38") {
			t.Fatalf("auth code in %q", got)
		}
	}
	if !strings.Contains(r.String(), "shop.example") || !strings.Contains(r.String(), "[redacted]") || r.String() != r.GoString() {
		t.Fatalf("String=%q GoString=%q", r.String(), r.GoString())
	}
	var logs bytes.Buffer
	slog.New(slog.NewJSONHandler(&logs, nil)).Info("transfer", "request", r)
	slog.New(slog.NewTextHandler(&logs, nil)).Info("transfer", "request", r)
	if raw, _ := json.Marshal(r); strings.Contains(string(raw), "gX38") || strings.Contains(logs.String(), "gX38") {
		t.Fatalf("auth code in JSON or logs: %s %s", raw, logs.String())
	}
	if (registrar.TransferRequest{}).String() == r.String() {
		t.Fatal("empty and set auth codes print the same; redaction hides presence")
	}
}

func TestFakeTransferLifecycle(t *testing.T) {
	ctx := context.Background()
	f := registrartest.New()
	clock := time.Date(2026, 11, 22, 10, 0, 0, 0, time.UTC)
	f.Now = func() time.Time { return clock }
	var provider registrar.Registrar = f
	check := registrar.TransferCheck{Transferable: true, Cost: registrar.Money{Currency: "eur", Minor: 899}}
	f.TransferChecks["shop.example"] = check
	got, err := provider.CheckTransfer(ctx, "shop.example")
	check.Domain = "shop.example"
	if err != nil || got != check {
		t.Fatalf("CheckTransfer = %+v, %v; want %+v", got, err, check)
	}
	if got, err := provider.CheckTransfer(ctx, "unscripted.example"); err != nil || got.Transferable || got.Domain != "unscripted.example" || got.Reason == "" {
		t.Fatalf("unscripted CheckTransfer = %+v, %v", got, err)
	}
	if s, err := provider.TransferStatus(ctx, "shop.example", ""); err != nil || s.State != registrar.TransferNone {
		t.Fatalf("status before request = %+v, %v", s, err)
	}

	empty := transferRequest()
	empty.Nameservers = nil
	if _, err := provider.RequestTransfer(ctx, empty); !errors.Is(err, registrar.ErrRefused) {
		t.Fatalf("empty nameservers = %v, want ErrRefused", err)
	}
	if s, _ := provider.TransferStatus(ctx, "shop.example", ""); s.State != registrar.TransferNone {
		t.Fatalf("refused request left %+v", s)
	}

	req := transferRequest()
	s, err := provider.RequestTransfer(ctx, req)
	if err != nil || s.State != registrar.TransferPending || s.Ref == "" || !s.Created.Equal(clock) {
		t.Fatalf("RequestTransfer = %+v, %v", s, err)
	}
	ref := s.Ref
	if f.LastTransfer.AuthCode != transferAuthCode || f.LastTransfer.Key != req.Key {
		t.Fatalf("fake did not record the request: %v", f.LastTransfer)
	}
	req.Nameservers[0] = "changed.example"
	if f.LastTransfer.Nameservers[0] != "ns1.dns.example" {
		t.Fatal("recorded request shares the caller's nameservers")
	}
	if s, err := provider.TransferStatus(ctx, "shop.example", ""); err != nil || s.State != registrar.TransferPending {
		t.Fatalf("pending status = %+v, %v", s, err)
	}
	expires := time.Date(2027, 12, 2, 0, 0, 0, 0, time.UTC)
	done := registrar.TransferStatus{State: registrar.TransferCompleted, Registered: registrar.Registered{
		Domain: "shop.example", RegistrarID: "transfer-1", Expires: expires, Nameservers: []string{"ns1.dns.example", "ns2.dns.example"},
	}}
	f.Advance("shop.example", done)
	done.Ref, done.Created = ref, clock // the same record, moved on
	if s, err := provider.TransferStatus(ctx, "shop.example", ref); err != nil || !reflect.DeepEqual(s, done) {
		t.Fatalf("completed status = %+v, %v; want %+v", s, err, done)
	}
	if r, found, err := provider.Lookup(ctx, "shop.example"); err != nil || !found || !r.Expires.Equal(expires) {
		t.Fatalf("completed transfer not in the account: %+v %v %v", r, found, err)
	}

	// A failed transfer stays failed with its reason.
	other := transferRequest()
	other.Domain = "other.example"
	if _, err := provider.RequestTransfer(ctx, other); err != nil {
		t.Fatal(err)
	}
	f.Advance("other.example", registrar.TransferStatus{State: registrar.TransferFailed, Reason: "auth_code"})
	if s, _ := provider.TransferStatus(ctx, "other.example", ""); s.State != registrar.TransferFailed || s.Reason != "auth_code" {
		t.Fatalf("failed status = %+v", s)
	}

	// A scripted refusal: definite, nothing pending, the reason returned.
	f.Transfers["locked.example"] = registrar.TransferStatus{State: registrar.TransferFailed, Reason: "locked"}
	locked := transferRequest()
	locked.Domain = "locked.example"
	if s, err := provider.RequestTransfer(ctx, locked); !errors.Is(err, registrar.ErrRefused) || s.State != registrar.TransferFailed || s.Reason != "locked" {
		t.Fatalf("scripted refusal = %+v, %v", s, err)
	}
	if s, _ := provider.TransferStatus(ctx, "locked.example", ""); s.State != registrar.TransferNone {
		t.Fatalf("refusal left %+v", s)
	}
	// A retry after a failed transfer is a new record; the old one stays
	// readable by its ref, the newest answers without one, and a ref of
	// neither is none.
	clock = clock.Add(time.Hour)
	retry := transferRequest()
	retry.Domain = "other.example"
	first, _ := provider.TransferStatus(ctx, "other.example", "")
	again, err := provider.RequestTransfer(ctx, retry)
	if err != nil || again.Ref == "" || again.Ref == first.Ref || !again.Created.After(first.Created) {
		t.Fatalf("retry record = %+v, %v (first %+v)", again, err, first)
	}
	if s, _ := provider.TransferStatus(ctx, "other.example", ""); s.Ref != again.Ref || s.State != registrar.TransferPending {
		t.Fatalf("newest = %+v", s)
	}
	if s, _ := provider.TransferStatus(ctx, "other.example", first.Ref); s.Ref != first.Ref || s.State != registrar.TransferFailed {
		t.Fatalf("earlier by ref = %+v", s)
	}
	if s, _ := provider.TransferStatus(ctx, "other.example", "no-such-record"); s.State != registrar.TransferNone {
		t.Fatalf("unknown ref = %+v", s)
	}

	if strings.Contains(fmt.Sprintf("%v %+v %#v", f, f, f), "gX38") {
		t.Fatal("fake prints the recorded auth code")
	}

	// Lost responses: the error is one-shot; RequestApplies says whether the
	// request still took effect at the registrar.
	for _, applies := range []bool{false, true} {
		t.Run(fmt.Sprint("applies=", applies), func(t *testing.T) {
			f := registrartest.New()
			f.RequestErr, f.RequestApplies = registrar.ErrIndeterminate, applies
			if _, err := f.RequestTransfer(ctx, transferRequest()); !errors.Is(err, registrar.ErrIndeterminate) {
				t.Fatalf("RequestTransfer error = %v", err)
			}
			if f.RequestErr != nil {
				t.Fatal("RequestErr is not one-shot")
			}
			want := registrar.TransferNone
			if applies {
				want = registrar.TransferPending
			}
			if s, err := f.TransferStatus(ctx, "shop.example", ""); err != nil || s.State != want {
				t.Fatalf("status after lost response = %+v, %v; want %s", s, err, want)
			}
			wantCalls := []string{"request-transfer:shop.example", "transfer-status:shop.example"}
			if !reflect.DeepEqual(f.Calls, wantCalls) {
				t.Fatalf("Calls = %v, want %v", f.Calls, wantCalls)
			}
		})
	}
}
