package console

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// An account that holds registered domains, or a purchase still under way,
// cannot be deleted (spec §4.3): a paid-for domain is the customer's, and
// deleting the account must not silently drop it.

func TestAccountDeletionRefusedWhileHoldingRegistrations(t *testing.T) {
	o := newDeleteFixture(t, nil, false)
	for _, d := range []string{"shop.example", "blog.example"} {
		if err := o.st.AddDomainRegistration(DomainRegistration{Domain: d, AccountID: o.acct.ID}); err != nil {
			t.Fatal(err)
		}
	}
	o.stepUp(t)
	r := o.deleteAccount(t)
	o.wantDeleteRefused(t, r, accountDomainsRefusal([]string{"blog.example", "shop.example"}))
	for _, d := range []string{"shop.example", "blog.example"} {
		if !strings.Contains(r.FlashMsg, d) {
			t.Fatalf("refusal %q does not name %s", r.FlashMsg, d)
		}
	}
	if m := readManifest(t, o.rel, o.acct.Sqid); m.Deleted() {
		t.Fatal("the account was tombstoned in the bucket though it still holds domains")
	}
}

// The refusal comes before the sign-in is asked for, as the app refusal
// does, and a purchase that has ended no longer blocks.
func TestAccountDeletionRefusedWithLivePurchase(t *testing.T) {
	o := newDeleteFixture(t, nil, false)
	p := DomainPurchase{ID: "dp_00000000000000a1", AccountID: o.acct.ID, Domain: "shop.example",
		State: PurchaseAwaitingPayment, CreatedAt: time.Now()}
	if err := o.st.CreateDomainPurchase(p); err != nil {
		t.Fatal(err)
	}
	status, loc, body := postForm(t, o.owner, o.ts.URL+"/a/"+o.acct.Sqid+"/delete",
		url.Values{"csrf": {o.csrf}, "confirm": {o.acct.Name}})
	if status != http.StatusSeeOther || loc != o.settingsPath() {
		t.Fatalf("delete = %d %q, want the settings tab before any sign-in\n%s", status, loc, body)
	}
	if kind, msg := o.jarFlash(t); kind != "err" || msg != accountDomainsRefusal([]string{"shop.example"}) {
		t.Fatalf("flash = %s:%q, want the domains refusal", kind, msg)
	}
	o.wantKept(t)
	if m := readManifest(t, o.rel, o.acct.Sqid); m.Deleted() {
		t.Fatal("the account was tombstoned in the bucket though a purchase is under way")
	}
	if err := o.st.AdvanceDomainPurchase(p.ID, PurchaseAwaitingPayment, PurchaseExpired, nil); err != nil {
		t.Fatal(err)
	}
	o.stepUp(t)
	r := o.deleteAccount(t)
	o.wantDeleted(t, r.Status, r.FlashMsg)
}

// The store re-checks inside its transaction: a deletion that got past the
// door's check while a registration was recorded is still refused, with
// nothing changed.
func TestStoreDeleteAccountRechecksObligations(t *testing.T) {
	s := openTestStore(t)
	now := time.Now()
	id := testAccountID()
	if err := s.CreateAccount(id, "test-del-dom", "Testco", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if err := s.AddDomainRegistration(DomainRegistration{Domain: "shop.example", AccountID: id}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateDomainPurchase(DomainPurchase{ID: "dp_00000000000000b1", AccountID: id, Domain: "blog.example",
		State: PurchaseAuthorised, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	err := s.DeleteAccount(id, now)
	if !errors.Is(err, errAccountHoldsDomains) || !strings.Contains(err.Error(), "2 domain") {
		t.Fatalf("DeleteAccount = %v, want the domains refusal naming 2", err)
	}
	if got := deletionAdvice(err); got != accountDomainsCopy.Count {
		t.Fatalf("deletionAdvice = %q, want the domains advice", got)
	}
	if a, err := s.AccountBySqid("test-del-dom"); err != nil || a == nil {
		t.Fatalf("account = %+v %v after a refused deletion, want it kept", a, err)
	}
	if got, err := s.DomainObligations(context.Background(), id); err != nil || len(got) != 2 {
		t.Fatalf("obligations = %v %v, want both kept", got, err)
	}
}

// Deleting an account removes its domain contacts, saved and legacy, in the
// same transaction: they are personal data, and nothing reads them once the
// account is gone. Another account's are kept.
func TestStoreDeleteAccountRemovesDomainContacts(t *testing.T) {
	ctx := context.Background()
	s := openTestStore(t)
	now := time.Now()
	id, other := testAccountID(), testAccountID()
	for i, acct := range []int64{id, other} {
		if err := s.CreateAccount(acct, "test-del-contacts-"+string(rune('a'+i)), "Testco", "paul@keymail.dev", now); err != nil {
			t.Fatal(err)
		}
		if _, err := s.AddSavedContact(ctx, acct, savedTestContact("jane"), now); err != nil {
			t.Fatal(err)
		}
		if err := s.SetDomainContact(acct, savedTestContact("legacy"), "contact-1"); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.DeleteAccount(id, now); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"domain_saved_contacts", "domain_contacts"} {
		if n := countWhere(t, s, table, "account_id = ?", id); n != 0 {
			t.Errorf("%s: %d row(s) of the deleted account kept", table, n)
		}
		if n := countWhere(t, s, table, "account_id = ?", other); n != 1 {
			t.Errorf("%s: %d row(s) of the other account, want 1", table, n)
		}
	}
}
