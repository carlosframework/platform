package console

import (
	"strings"
	"testing"
)

// A renamed deployment brands the chrome — title suffix, signed-out
// wordmark, home eyebrow — and credits CARLOS in the footer.
func TestSiteNameBrandsChrome(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.SiteName = "Carloku"
	_, _, body := get(t, newBrowser(t), fx.ts.URL+"/")
	for _, want := range []string{
		"· Carloku</title>",
		`<div class="brand"><a href="/">Carloku</a></div>`,
		"🤖 Carloku",
		`powered by <a href="https://carlosframework.com">CARLOS</a>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("renamed home page is missing %q", want)
		}
	}
	if strings.Contains(body, "CARLOS console") {
		t.Errorf("renamed home page still carries the stock wordmark:\n%s", body)
	}
}

// The stock deployment renders exactly today's chrome and no credit line.
func TestSiteNameDefaultChromeUnchanged(t *testing.T) {
	fx := newConsoleFixture(t)
	_, _, body := get(t, newBrowser(t), fx.ts.URL+"/")
	for _, want := range []string{
		"· CARLOS console</title>",
		`<div class="brand"><a href="/">CARLOS console</a></div>`,
		"🤖 CARLOS console",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("stock home page is missing %q", want)
		}
	}
	if strings.Contains(body, "powered by") {
		t.Errorf("stock deployment must not carry the powered-by credit:\n%s", body)
	}
}

// siteName/customName: "" and the literal default are stock; anything
// else is a rename.
func TestSiteNameHelpers(t *testing.T) {
	if got := (Config{}).siteName(); got != "CARLOS console" {
		t.Errorf("empty siteName() = %q", got)
	}
	if got := (Config{SiteName: "Carloku"}).siteName(); got != "Carloku" {
		t.Errorf("siteName() = %q", got)
	}
	if (Config{}).customName() {
		t.Error("empty Config claims a custom name")
	}
	if (Config{SiteName: "CARLOS console"}).customName() {
		t.Error("the literal default claims a custom name")
	}
	if !(Config{SiteName: "Tito platform"}).customName() {
		t.Error("a renamed Config denies its custom name")
	}
}
