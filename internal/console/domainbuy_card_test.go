package console

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/status"
	"golang.org/x/net/html"
)

func TestDomainPurchaseCardSteps(t *testing.T) {
	for _, tc := range []struct {
		state             PurchaseState
		domainState, kind string
		steps             [4]string
	}{
		{PurchaseAwaitingPayment, "", "awaiting", [4]string{}},
		{PurchaseAuthorised, "", "progress", [4]string{"done", "active", "pending", "pending"}},
		{PurchaseZoneReady, "", "progress", [4]string{"done", "active", "pending", "pending"}},
		{PurchaseRegistering, "", "progress", [4]string{"done", "active", "pending", "pending"}},
		{PurchaseRegistered, "", "progress", [4]string{"done", "done", "active", "pending"}},
		{PurchaseCaptured, "", "progress", [4]string{"done", "done", "active", "pending"}},
		{PurchaseDone, StateIssuingCert, "progress", [4]string{"done", "done", "done", "active"}},
		{PurchaseDone, StateUnknown, "progress", [4]string{"done", "done", "done", "active"}},
		{PurchaseDone, StateLive, "live", [4]string{"done", "done", "done", "done"}},
		{PurchaseCaptured, StateLive, "progress", [4]string{"done", "done", "active", "pending"}},
		{PurchaseFailed, "", "failed", [4]string{}},
		{PurchaseExpired, "", "expired", [4]string{}},
		{PurchaseUnpaid, StateLive, "unpaid", [4]string{}},
	} {
		t.Run(string(tc.state)+"/"+tc.domainState, func(t *testing.T) {
			got := purchaseCard(&DomainPurchase{App: "kass", State: tc.state}, tc.domainState).Stage
			if got.Kind != tc.kind || got.Steps != tc.steps {
				t.Fatalf("stage = %+v, want %s %v", got, tc.kind, tc.steps)
			}
		})
	}
}

func purchaseCardHTML(t *testing.T, f *purchaseFixture, p *DomainPurchase, domainState, checkout string) string {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	f.srv.renderPurchaseCard(w, r, "buyer@example.test", "csrf-test", f.acct, &domainBuyView{
		Purchase: p, DomainState: domainState, CheckoutURL: checkout,
		PollURL: domainPurchaseURL(f.acct.Sqid, p.ID) + "/status",
	})
	if w.Code != http.StatusOK {
		t.Fatalf("render: %d %s", w.Code, w.Body.String())
	}
	return w.Body.String()
}

func purchaseElement(t *testing.T, body, id string) *html.Node {
	t.Helper()
	doc, err := html.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	var find func(*html.Node) *html.Node
	find = func(n *html.Node) *html.Node {
		if purchaseAttr(n, "id") == id {
			return n
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if found := find(c); found != nil {
				return found
			}
		}
		return nil
	}
	n := find(doc)
	if n == nil {
		t.Fatalf("missing #%s", id)
	}
	return n
}

func purchaseAttr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func purchaseHidden(n *html.Node) bool {
	for _, a := range n.Attr {
		if a.Key == "hidden" {
			return true
		}
	}
	return false
}

func purchaseText(n *html.Node) string {
	if n.Type == html.TextNode {
		return n.Data
	}
	var s strings.Builder
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		s.WriteString(purchaseText(c))
	}
	return s.String()
}

func TestDomainPurchaseCardRender(t *testing.T) {
	f := newPurchaseFixture(t)
	for _, tc := range []struct {
		state             PurchaseState
		domainState, kind string
	}{
		{PurchaseAwaitingPayment, "", "awaiting"},
		{PurchaseAuthorised, "", "progress"},
		{PurchaseZoneReady, "", "progress"},
		{PurchaseRegistering, "", "progress"},
		{PurchaseRegistered, "", "progress"},
		{PurchaseCaptured, "", "progress"},
		{PurchaseDone, StateIssuingCert, "progress"},
		{PurchaseDone, StateLive, "live"},
		{PurchaseFailed, "", "failed"},
		{PurchaseExpired, "", "expired"},
		{PurchaseUnpaid, StateLive, "unpaid"},
	} {
		t.Run(string(tc.state)+"/"+tc.domainState, func(t *testing.T) {
			p := &DomainPurchase{ID: "dp_card", Domain: "shop.com", App: "kass", State: tc.state}
			checkout := ""
			if tc.state == PurchaseAwaitingPayment {
				checkout = "https://checkout.example.test/pay"
			}
			body := purchaseCardHTML(t, f, p, tc.domainState, checkout)
			fill := strings.NewReplacer("{domain}", p.Domain, "{app}", p.App)
			for id, want := range map[string]string{
				"purchase-title": fill.Replace(domainBuyCopy[tc.kind+"Title"]),
				"purchase-lede":  fill.Replace(domainBuyCopy[tc.kind+"Lede"]),
				"purchase-visit": "Visit shop.com",
			} {
				if got := purchaseText(purchaseElement(t, body, id)); got != want {
					t.Errorf("%s = %q, want %q", id, got, want)
				}
			}
			for id, visible := range map[string]bool{
				"purchase-steps": tc.kind == "progress", "purchase-mark": tc.kind == "live", "purchase-visit": tc.kind == "live", "purchase-error": false,
			} {
				if purchaseHidden(purchaseElement(t, body, id)) == visible {
					t.Errorf("%s visibility, want %v", id, visible)
				}
			}
			if checkout != "" {
				link := purchaseElement(t, body, "purchase-continue")
				if purchaseHidden(link) || purchaseAttr(link, "href") != checkout || purchaseText(link) != domainBuyCopy["continuePayment"] {
					t.Error("missing checkout action")
				}
			} else if strings.Contains(body, `id="purchase-continue"`) {
				t.Error("checkout action outside awaiting payment")
			}
			visit := purchaseElement(t, body, "purchase-visit")
			if purchaseAttr(visit, "href") != "https://shop.com" || purchaseAttr(visit, "target") != "_blank" || purchaseAttr(visit, "rel") != "noopener" {
				t.Error("incorrect visit action")
			}
			card := purchaseElement(t, body, "purchase-card")
			if strings.Count(purchaseText(card), domainBuyCopy["cardOwnership"]) != 1 || strings.Count(purchaseText(card), domainBuyCopy["back"]) != 1 {
				t.Error("card needs ownership and one back link")
			}
			if !strings.Contains(body, `<h1>Buy a domain</h1>`) {
				t.Error("page heading changed")
			}
			progress := purchaseElement(t, body, "purchase-progress")
			if purchaseAttr(progress, "role") != "" || purchaseAttr(progress, "aria-atomic") != "" {
				t.Error("large container must not announce the whole card")
			}
			announcement := purchaseElement(t, body, "purchase-status")
			if purchaseAttr(announcement, "role") != "status" || purchaseAttr(announcement, "aria-live") != "polite" || purchaseAttr(announcement, "class") != "visually-hidden" || purchaseHidden(announcement) {
				t.Error("missing visually hidden polite status")
			}
			wantStatus := fill.Replace(domainBuyCopy[tc.kind+"Title"])
			switch tc.state {
			case PurchaseAuthorised, PurchaseZoneReady, PurchaseRegistering:
				wantStatus = domainBuyCopy["stepRegister"]
			case PurchaseRegistered, PurchaseCaptured:
				wantStatus = domainBuyCopy["stepDNS"]
			case PurchaseDone:
				if tc.domainState != StateLive {
					wantStatus = domainBuyCopy["stepHTTPS"]
				}
			}
			if got := purchaseText(announcement); got != wantStatus {
				t.Errorf("status = %q, want %q", got, wantStatus)
			}
			if tc.kind == "progress" {
				steps := purchaseElement(t, body, "purchase-steps")
				i := 0
				for n := steps.FirstChild; n != nil; n = n.NextSibling {
					if n.Type != html.ElementNode {
						continue
					}
					want := purchaseCard(p, tc.domainState).Stage.Steps[i]
					if purchaseAttr(n, "data-state") != want || (purchaseAttr(n, "aria-current") == "step") != (want == "active") {
						t.Errorf("step %d rendered incorrectly", i)
					}
					i++
				}
				if i != 4 {
					t.Fatalf("got %d steps", i)
				}
			}
		})
	}
}

func TestDomainPurchaseCardEscapesPlaceholders(t *testing.T) {
	f := newPurchaseFixture(t)
	for _, state := range []PurchaseState{PurchaseAuthorised, PurchaseDone} {
		p := &DomainPurchase{Domain: `shop<>&".com`, App: `<img src=x onerror=alert(1)>{domain}</script>`, State: state}
		body := purchaseCardHTML(t, f, p, StateLive, "")
		if strings.Contains(body, p.Domain) || strings.Contains(body, p.App) || strings.Contains(body, "<img src=x") {
			t.Fatal("unescaped placeholder in HTML or script")
		}
		kind := "progress"
		if state == PurchaseDone {
			kind = "live"
		}
		want := strings.NewReplacer("{domain}", p.Domain, "{app}", p.App).Replace(domainBuyCopy[kind+"Lede"])
		if got := purchaseText(purchaseElement(t, body, "purchase-lede")); got != want {
			t.Fatalf("lede = %q, want %q", got, want)
		}
		if !strings.Contains(purchaseText(purchaseElement(t, body, "purchase-title")), p.Domain) {
			t.Fatal("domain placeholder was lost")
		}
	}
}

func TestDomainPurchasePageRendersLiveBeforePolling(t *testing.T) {
	f := newPurchaseFixture(t)
	p := f.start(t)
	f.authorise(t, p)
	f.until(t, p.ID, PurchaseDone)
	c := newBrowser(t)
	f.setUser("owner" + f.acct.Sqid + "@example.com")
	signUp(t, f.consoleFixture, c, "live-browser")
	path := f.ts.URL + domainPurchaseURL(f.acct.Sqid, p.ID)
	code, _, body := get(t, c, path)
	if code != http.StatusOK || purchaseText(purchaseElement(t, body, "purchase-title")) != "Setting up shop.com" {
		t.Fatal("done without live domain should still show setup")
	}
	now := time.Now()
	if err := status.WriteBox(context.Background(), f.rel, status.Box{
		GeneratedAt: now, Label: "card-test", Region: "eu-west-1",
		Metrics: &status.BoxMetrics{Aliases: map[string]status.AliasReading{
			p.Domain: {Route: "app.example.test", DNSStatus: "pointing", DNSCheckedAt: now.Unix(), CertExpiresAt: now.Add(time.Hour).Unix()},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	code, _, body = get(t, c, path)
	if code != http.StatusOK || purchaseText(purchaseElement(t, body, "purchase-title")) != "shop.com is live" || purchaseHidden(purchaseElement(t, body, "purchase-visit")) {
		t.Fatal("first render did not show live domain")
	}
	other := *f.acct
	other.Sqid = "other"
	if got := f.srv.purchaseDomainState(context.Background(), &other, p); got == StateLive {
		t.Fatal("another account's claim supplied live status")
	}
}

func TestDomainPurchaseCardPolling(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is needed to execute the purchase polling script")
	}
	f := newPurchaseFixture(t)
	fixtures := map[string]any{"copy": domainBuyCopy}
	// The last fixture is a freshly rendered no-app card, for the open
	// card that switches to no app to match.
	for _, state := range []PurchaseState{PurchaseRegistering, PurchaseAwaitingPayment, "live", PurchaseFailed, PurchaseExpired, PurchaseUnpaid, "noapp_captured"} {
		p := &DomainPurchase{ID: "dp_card", Domain: "shop.com", App: "kass", State: state}
		domainState := ""
		if state == "live" {
			p.State, domainState = PurchaseDone, StateLive
		}
		if state == "noapp_captured" {
			p.State, p.App = PurchaseCaptured, ""
		}
		body := purchaseCardHTML(t, f, p, domainState, "https://checkout.example.test/pay")
		start := strings.Index(body, "(function () {")
		end := strings.Index(body[start:], "</script>")
		elements := map[string]any{}
		for _, id := range []string{"purchase-card", "purchase-title", "purchase-lede", "purchase-steps", "purchase-mark", "purchase-error", "purchase-continue", "purchase-visit", "purchase-status"} {
			n := purchaseElement(t, body, id)
			elements[id] = map[string]any{"text": purchaseText(n), "hidden": purchaseHidden(n)}
		}
		fixtures[string(state)] = map[string]any{
			"script": body[start : start+end], "elements": elements,
			"rows":     purchaseStepRows(body),
			"response": map[string]string{"state": string(p.State), "domain_state": domainState},
		}
	}
	data, err := json.Marshal(fixtures)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "testdata/domainbuy_poll.cjs")
	cmd.Stdin = bytes.NewReader(data)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("polling regression: %v\n%s", err, out)
	}
}

// purchaseStepRows is how many steps the card's list renders.
func purchaseStepRows(body string) int {
	_, list, _ := strings.Cut(body, `id="purchase-steps"`)
	list, _, _ = strings.Cut(list, "</ol>")
	return strings.Count(list, "<li ")
}
