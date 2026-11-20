package console

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// adFixture is a console with the apps domain set and one fresh account.
func adFixture(t *testing.T, o consoleFixtureOptions) (*consoleFixture, *Account) {
	t.Helper()
	fx := newConsoleFixtureWith(t, o)
	fx.srv.cfg.AppsDomain = "oncarlos.test"
	return fx, planAccount(t, fx, 501)
}

func adApp(t *testing.T, fx *consoleFixture, acct *Account, app string) {
	t.Helper()
	if _, err := fx.st.CreateAppIn(acct.ID, app, "owner@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
}

func adClaim(t *testing.T, fx *consoleFixture, acct *Account, app, host string) {
	t.Helper()
	b, err := json.Marshal(domains.Claim{Schema: 1, Host: host, Account: acct.Sqid, App: app, Route: "r." + app,
		CreatedAt: time.Now().UTC().Format(time.RFC3339)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(context.Background(), domains.ClaimKey(host), b, ""); err != nil {
		t.Fatal(err)
	}
}

func adHosts(c domainCard) []string {
	var out []string
	for _, a := range c.Addresses {
		out = append(out, a.Host)
	}
	return out
}

func adDomains(cards []domainCard) []string {
	var out []string
	for _, c := range cards {
		out = append(out, c.Domain)
	}
	return out
}

// Review Focus 4: one card per registrable domain, from this account's
// custom-domain claims on its apps (live or in Trash), with each address's
// app, Trash flag and the state the app's own Domains tab shows.
func TestAccountDomainsGroupsByRegistrableDomain(t *testing.T) {
	fx, acct := adFixture(t, consoleFixtureOptions{})
	ctx := context.Background()
	adApp(t, fx, acct, "a")
	adApp(t, fx, acct, "b")
	other := planAccount(t, fx, 502)
	adApp(t, fx, other, "a")
	adClaim(t, fx, acct, "a", "shop.example")
	adClaim(t, fx, acct, "a", "www.shop.example")
	adClaim(t, fx, acct, "b", "docs.shop.example")
	adClaim(t, fx, acct, "a", "kass.oncarlos.test")
	adClaim(t, fx, acct, "a", "shop.example.co.uk")
	adClaim(t, fx, other, "a", "other.example")
	if err := fx.st.TrashAppRowContext(ctx, acct.ID, "b", time.Now()); err != nil {
		t.Fatal(err)
	}
	// A reading for one host, so the rows do not all share one state.
	now := time.Now()
	if err := status.WriteBox(ctx, fx.rel, status.Box{
		GeneratedAt: now, Label: "ada-reporting", Region: "eu-west-1",
		Metrics: &status.BoxMetrics{Aliases: map[string]status.AliasReading{
			"www.shop.example": {Route: "r.a", DNSStatus: "elsewhere", DNSCheckedAt: now.Unix()},
		}},
	}); err != nil {
		t.Fatal(err)
	}

	cards, err := fx.srv.accountDomains(ctx, acct)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := adDomains(cards), []string{"example.co.uk", "shop.example"}; !slices.Equal(got, want) {
		t.Fatalf("cards = %v, want %v", got, want)
	}
	uk, shop := cards[0], cards[1]
	if uk.Registration != nil || uk.Purchase != nil || shop.Registration != nil || shop.Purchase != nil {
		t.Fatalf("registered elsewhere cards carry a registration or purchase: %+v %+v", uk, shop)
	}
	if got, want := adHosts(shop), []string{"shop.example", "www.shop.example", "docs.shop.example"}; !slices.Equal(got, want) {
		t.Fatalf("shop.example rows = %v, want %v", got, want)
	}
	if got, want := adHosts(uk), []string{"shop.example.co.uk"}; !slices.Equal(got, want) {
		t.Fatalf("example.co.uk rows = %v, want %v", got, want)
	}
	wantApp := map[string]struct {
		app   string
		trash bool
	}{
		"shop.example": {"a", false}, "www.shop.example": {"a", false},
		"docs.shop.example": {"b", true}, "shop.example.co.uk": {"a", false},
	}
	states := map[string]string{}
	for _, app := range []string{"a", "b"} {
		for _, dv := range fx.srv.settingsDomains(ctx, acct, app, nil) {
			states[dv.Domain] = dv.State
		}
	}
	distinct := map[string]bool{}
	for _, c := range cards {
		for _, a := range c.Addresses {
			w := wantApp[a.Host]
			if a.App != w.app || a.AppInTrash != w.trash {
				t.Errorf("%s: app %q trash %v, want %q %v", a.Host, a.App, a.AppInTrash, w.app, w.trash)
			}
			if a.State == "" || a.State != states[a.Host] {
				t.Errorf("%s: state %q, want the Domains tab's %q", a.Host, a.State, states[a.Host])
			}
			distinct[a.State] = true
		}
	}
	if len(distinct) < 2 {
		t.Errorf("every row has one state %v; the reading for www.shop.example should differ", distinct)
	}
}

// A domain bought here with nothing attached still has its card.
func TestAccountDomainsBoughtWithoutAddresses(t *testing.T) {
	fx, acct := adFixture(t, consoleFixtureOptions{})
	ctx := context.Background()
	other := planAccount(t, fx, 502)
	if err := fx.st.AddDomainRegistration(DomainRegistration{Domain: "bought.example", AccountID: acct.ID, ZoneID: "z1"}); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.AddDomainRegistration(DomainRegistration{Domain: "theirs.example", AccountID: other.ID, ZoneID: "z2"}); err != nil {
		t.Fatal(err)
	}
	cards, err := fx.srv.accountDomains(ctx, acct)
	if err != nil {
		t.Fatal(err)
	}
	if len(cards) != 1 || cards[0].Domain != "bought.example" {
		t.Fatalf("cards = %v, want bought.example only", adDomains(cards))
	}
	if cards[0].Registration == nil || cards[0].Registration.ZoneID != "z1" || len(cards[0].Addresses) != 0 {
		t.Fatalf("card = %+v, want the registration and no addresses", cards[0])
	}
	got, err := fx.srv.accountDomain(ctx, acct, "bought.example")
	if err != nil || got == nil || got.Registration == nil {
		t.Fatalf("accountDomain = %+v, %v", got, err)
	}
}

// A purchase still in flight is a card, including one finishing unpointed;
// a finished or failed purchase is not.
func TestAccountDomainsShowsLivePurchase(t *testing.T) {
	fx, acct := adFixture(t, consoleFixtureOptions{})
	ctx := context.Background()
	adApp(t, fx, acct, "a")
	adClaim(t, fx, acct, "a", "www.paid.example")
	for _, p := range []DomainPurchase{
		{AccountID: acct.ID, Domain: "new.example", Currency: "eur", Amount: 1200},
		{AccountID: acct.ID, Domain: "paid.example", App: "a", Currency: "eur", Amount: 1200, State: PurchaseRegistering},
		{AccountID: acct.ID, Domain: "old.example", Currency: "eur", Amount: 1200, State: PurchaseDone},
		{AccountID: acct.ID, Domain: "lost.example", Currency: "eur", Amount: 1200, State: PurchaseFailed},
	} {
		if err := fx.st.CreateDomainPurchase(p); err != nil {
			t.Fatal(err)
		}
	}
	gone := DomainPurchase{AccountID: acct.ID, Domain: "gone.example", App: "z", Currency: "eur", Amount: 1200, State: PurchaseCaptured}
	gone.Unpointing = true
	if err := fx.st.CreateDomainPurchase(gone); err != nil {
		t.Fatal(err)
	}
	cards, err := fx.srv.accountDomains(ctx, acct)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := adDomains(cards), []string{"gone.example", "new.example", "paid.example"}; !slices.Equal(got, want) {
		t.Fatalf("cards = %v, want %v", got, want)
	}
	for _, c := range cards {
		if c.Purchase == nil || c.Purchase.Domain != c.Domain || c.Registration != nil {
			t.Errorf("%s: purchase %+v registration %+v", c.Domain, c.Purchase, c.Registration)
		}
	}
	if !cards[0].Purchase.Unpointing || len(cards[0].Addresses) != 0 {
		t.Errorf("gone.example = %+v, want the unpointing purchase and no addresses", cards[0])
	}
	if got := adHosts(cards[2]); !slices.Equal(got, []string{"www.paid.example"}) {
		t.Errorf("paid.example rows = %v", got)
	}
}

// An unreadable claim of this account (or of no known account) is not a
// missing address: the list fails rather than come back short.
func TestAccountDomainsUnreadClaimsIsError(t *testing.T) {
	fx, acct := adFixture(t, consoleFixtureOptions{})
	ctx := context.Background()
	adApp(t, fx, acct, "a")
	adClaim(t, fx, acct, "a", "shop.example")
	adClaim(t, fx, acct, "a", "docs.other.example")
	if _, err := fx.srv.accountDomains(ctx, acct); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	_, etag, err := fx.rel.Get(ctx, domains.ClaimKey("docs.other.example"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(ctx, domains.ClaimKey("docs.other.example"), []byte(`{not json`), etag); err != nil {
		t.Fatal(err)
	}
	if cards, err := fx.srv.accountDomains(ctx, acct); err == nil {
		t.Fatalf("an unreadable claim gave cards %v", adDomains(cards))
	}
	if card, err := fx.srv.accountDomain(ctx, acct, "other.example"); err == nil {
		t.Fatalf("an unreadable claim gave card %+v", card)
	}
	// A card the unreadable claim cannot belong to is still readable.
	if card, err := fx.srv.accountDomain(ctx, acct, "shop.example"); err != nil || card == nil {
		t.Fatalf("shop.example = %+v, %v", card, err)
	}
}

// Another account's domain, claimed or bought, is no card of this one.
func TestAccountDomainOtherAccountIsNil(t *testing.T) {
	fx, acct := adFixture(t, consoleFixtureOptions{})
	ctx := context.Background()
	other := planAccount(t, fx, 502)
	adApp(t, fx, other, "a")
	adApp(t, fx, acct, "a")
	adClaim(t, fx, other, "a", "other.example")
	if err := fx.st.AddDomainRegistration(DomainRegistration{Domain: "theirs.example", AccountID: other.ID}); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.CreateDomainPurchase(DomainPurchase{AccountID: other.ID, Domain: "buying.example", Currency: "eur", Amount: 1}); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"other.example", "theirs.example", "buying.example", "nothing.example"} {
		card, err := fx.srv.accountDomain(ctx, acct, d)
		if err != nil || card != nil {
			t.Errorf("accountDomain(%s) = %+v, %v; want nil, nil", d, card, err)
		}
	}
	// And the owner sees it.
	card, err := fx.srv.accountDomain(ctx, other, "other.example")
	if err != nil || card == nil || !slices.Equal(adHosts(*card), []string{"other.example"}) {
		t.Fatalf("owner's card = %+v, %v", card, err)
	}
}

// r2 5: one claims snapshot, plus one per settingsDomains call, which is
// one per app holding addresses, never one per address.
func TestAccountDomainsClaimsListBudget(t *testing.T) {
	var counter *claimListCounter
	fx, acct := adFixture(t, consoleFixtureOptions{WrapReleases: func(s release.Store) release.Store {
		counter = &claimListCounter{Store: s}
		return counter
	}})
	ctx := context.Background()
	for _, app := range []string{"a", "b", "c"} {
		adApp(t, fx, acct, app)
	}
	adClaim(t, fx, acct, "a", "shop.example")
	adClaim(t, fx, acct, "a", "www.shop.example")
	adClaim(t, fx, acct, "a", "docs.shop.example")
	adClaim(t, fx, acct, "b", "blog.example")
	adClaim(t, fx, acct, "b", "www.blog.example")
	// App c holds no address and costs nothing.

	counter.lists = 0
	if _, err := fx.srv.accountDomains(ctx, acct); err != nil {
		t.Fatal(err)
	}
	if counter.lists != 1+2 {
		t.Errorf("accountDomains listed claims %d times, want 1 + 2 apps", counter.lists)
	}
	counter.lists = 0
	if _, err := fx.srv.accountDomain(ctx, acct, "blog.example"); err != nil {
		t.Fatal(err)
	}
	if counter.lists != 1+1 {
		t.Errorf("accountDomain listed claims %d times, want 1 + 1 app", counter.lists)
	}
}
