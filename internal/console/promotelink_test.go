package console

// A passkey-gated promotion has to be finishable (promotelink.go). The
// properties, in the order they would hurt if lost:
//
//  1. The CLI's passkey refusal names the page that can finish it: the
//     Releases tab, deep-linked to the version and the channel.
//  2. That page has the control, on a one-channel app too, and the control
//     goes through the promote door's whole gate: nothing moves until the
//     person has confirmed and passed the passkey step-up.
//  3. A one-channel app still shows none of the channel vocabulary, and an
//     ungated one-channel app still has no promote control at all.
//  4. The card draws only for a promotion the page can finish.

import (
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

// gatedSolo is the tito-billing shape: a one-channel pipeline whose one
// channel carries a passkey rule, v1 on it and v2 shipped and waiting.
func gatedSolo(t *testing.T, fx *consoleFixture, app string) {
	t.Helper()
	pipelinedApp(t, fx, app, "v1",
		release.PipelineChannel{Name: "edge", Rules: release.ChannelRules{Passkey: true}})
	shipVersion(t, fx, app, "v2")
}

// formFields reads the name/value pairs of the first <form> in markup, so a
// test submits what the page renders rather than what it assumes.
func formFields(t *testing.T, markup string) (action string, form url.Values) {
	t.Helper()
	start := strings.Index(markup, "<form")
	end := strings.Index(markup, "</form>")
	if start < 0 || end < start {
		t.Fatalf("no form in:\n%s", markup)
	}
	f := markup[start:end]
	if m := regexp.MustCompile(`action="([^"]*)"`).FindStringSubmatch(f); m != nil {
		action = m[1]
	}
	form = url.Values{}
	for _, m := range regexp.MustCompile(`<input type="hidden" name="([^"]+)" value="([^"]*)">`).FindAllStringSubmatch(f, -1) {
		form.Set(m[1], m[2])
	}
	// The button a person presses can carry a value of its own.
	if m := regexp.MustCompile(`<button type="submit"[^>]* name="([^"]+)" value="([^"]*)"`).FindStringSubmatch(f); m != nil {
		form.Set(m[1], m[2])
	}
	return action, form
}

func TestPasskeyPromoteRefusalLinksToItsReleasesCard(t *testing.T) {
	fx := newConsoleFixture(t)
	gatedSolo(t, fx, "billing")
	token := cliToken(t, fx, "paul@keymail.dev", "code-passkey-link")

	status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/billing/promote",
		map[string]any{"version": "v2", "channel": "edge"}, token)
	if status != http.StatusForbidden {
		t.Fatalf("CLI promote onto a passkey channel = %d %v, want 403", status, out)
	}
	if got := str(t, out, "error"); got != "edge needs a passkey — finish in the console" {
		t.Fatalf("refusal = %q, want the shipped wording unchanged", got)
	}
	want := fx.ts.URL + "/a/bab/apps/billing/releases?channel=edge&promote=v2#promote"
	if got := str(t, out, "console_url"); got != want {
		t.Fatalf("console_url = %q, want the Releases card for this version and channel, %q", got, want)
	}
	if p := fx.channelVersion(t, "billing", "edge"); p.Version != "v1" {
		t.Fatalf("edge = %s after a refused promote, want v1", p.Version)
	}

	// The link opens on the card, for exactly that promotion.
	c := signInPaul(t, fx)
	link, _ := url.Parse(want)
	status, _, body := get(t, c, fx.ts.URL+link.RequestURI())
	if status != http.StatusOK {
		t.Fatalf("deep link = %d:\n%s", status, body)
	}
	card := section(t, body, `<section class="banner" id="promote">`, "</section>")
	if !strings.Contains(card, "Make v2 live") {
		t.Fatalf("card does not name the version:\n%s", card)
	}
	action, form := formFields(t, card)
	if action != fx.path("/apps/billing/promote") || form.Get("version") != "v2" || form.Get("channel") != "edge" {
		t.Fatalf("card posts %q %v, want the promote door with v2 onto edge", action, form)
	}
	// A one-channel app's card hides the channel, like the rest of its page.
	assertNoChannelVocabulary(t, body)
}

func TestOneChannelPasskeyAppIsPromotableFromReleases(t *testing.T) {
	fx := newConsoleFixture(t)
	gatedSolo(t, fx, "billing")
	c := signInPaul(t, fx)

	_, _, body := get(t, c, fx.u("/apps/billing/releases"))
	row := section(t, body, `<li id="version-v2">`, "</li>")
	if !strings.Contains(row, ">Make live</button>") {
		t.Fatalf("v2's row has no control to make it live — a passkey-gated one-channel app cannot be finished anywhere:\n%s", row)
	}
	assertNoChannelVocabulary(t, body)
	if strings.Contains(body, "ships straight to it") {
		t.Fatalf("page says deploy lands straight on the channel, which a passkey rule stops:\n%s", body)
	}

	// Submit the row's own form: the confirm card first, nothing moved.
	action, form := formFields(t, row)
	if form.Get("channel") != "edge" || form.Get("version") != "v2" {
		t.Fatalf("row's form = %v, want v2 onto edge", form)
	}
	status, _, cardBody := postForm(t, c, fx.ts.URL+action, form)
	confirmCard(t, status, cardBody, "Promote v2 to edge?", sessionToken(t, fx, c))
	if p := fx.channelVersion(t, "billing", "edge"); p.Version != "v1" {
		t.Fatalf("edge = %s before confirming, want v1", p.Version)
	}

	// Confirmed, but the passkey not yet given: a redirect into Keymail, and
	// still nothing moved.
	form.Set("confirmed", "1")
	status, loc, _ := postForm(t, c, fx.ts.URL+action, form)
	if status != http.StatusSeeOther || !strings.HasPrefix(loc, fx.fk.srv.URL) {
		t.Fatalf("confirmed promote = %d -> %q, want the passkey step-up", status, loc)
	}
	if p := fx.channelVersion(t, "billing", "edge"); p.Version != "v1" {
		t.Fatalf("edge = %s before the passkey, want v1", p.Version)
	}

	// With the passkey, it lands.
	if status, _, body := postGated(t, fx, c, fx.ts.URL+action, form); status != http.StatusSeeOther {
		t.Fatalf("promote with the passkey = %d:\n%s", status, body)
	}
	if p := fx.channelVersion(t, "billing", "edge"); p.Version != "v2" {
		t.Fatalf("edge = %s after the passkey, want v2", p.Version)
	}
}

func TestOneChannelUngatedAppStillHasNoPromoteControl(t *testing.T) {
	fx := newConsoleFixture(t)
	pipelinedApp(t, fx, "solo", "v1", release.PipelineChannel{Name: "edge"})
	shipVersion(t, fx, "solo", "v2")
	c := signInPaul(t, fx)

	_, _, body := get(t, c, fx.u("/apps/solo/releases?promote=v2&channel=edge"))
	if strings.Contains(body, `/apps/solo/promote"`) {
		t.Fatalf("an ungated one-channel app offers a promote control; deploy lands on its channel directly:\n%s", body)
	}
	if !strings.Contains(body, "ships straight to it") {
		t.Fatalf("ungated one-channel note is gone:\n%s", body)
	}
	assertNoChannelVocabulary(t, body)
}

func TestPromoteCardDrawsOnlyWhatItCanFinish(t *testing.T) {
	fx := newConsoleFixture(t)
	pipelinedApp(t, fx, "widget", "v1",
		release.PipelineChannel{Name: "edge"},
		release.PipelineChannel{Name: "production", Rules: release.ChannelRules{Passkey: true}})
	shipVersion(t, fx, "widget", "v2")
	c := signInPaul(t, fx)

	// The case it is for, on a multi-channel app: named in full.
	_, _, body := get(t, c, fx.u("/apps/widget/releases?promote=v2&channel=production"))
	card := section(t, body, `<section class="banner" id="promote">`, "</section>")
	if !strings.Contains(card, "Promote v2 to production") {
		t.Fatalf("multi-channel card does not name the version and channel:\n%s", card)
	}

	for _, q := range []string{
		"?promote=v2&channel=edge",          // declared, but no gate
		"?promote=v2&channel=stable",        // not in the pipeline
		"?promote=v2",                       // no channel
		"?promote=../x&channel=production",  // not a version
		"?promote=v2&channel=canary%2Fnope", // outside the pipeline
	} {
		status, _, body := get(t, c, fx.u("/apps/widget/releases"+q))
		if status != http.StatusOK {
			t.Errorf("%s = %d, want the page without a card", q, status)
		}
		if strings.Contains(body, `id="promote"`) {
			t.Errorf("%s drew a promote card:\n%s", q, body)
		}
	}

	// An unshipped version draws no card and says why.
	status, _, body := get(t, c, fx.u("/apps/widget/releases?promote=v9&channel=production"))
	if status != http.StatusOK {
		t.Fatalf("unshipped version's link = %d, want the page", status)
	}
	if strings.Contains(body, `id="promote"`) {
		t.Fatalf("an unshipped version drew a promote card:\n%s", body)
	}
	if !strings.Contains(body, "Version v9 is not a shipped release of widget.") {
		t.Fatalf("an unshipped version's link failed silently:\n%s", body)
	}

	// An app with no pipeline: the legacy ladder keeps its own controls, and
	// the card is never drawn.
	shipVersion(t, fx, "kass", "v9")
	status, _, body = get(t, c, fx.u("/apps/kass/releases?promote=v9&channel=stable"))
	if status != http.StatusOK || strings.Contains(body, `id="promote"`) {
		t.Fatalf("a legacy app's link = %d, want the page with no promote card:\n%s", status, body)
	}
}

// A non-member following someone else's link meets the same 404 as any
// other path into an account they are not in: the query is read only after
// membership is proved.
func TestPromoteLinkIsANotFoundToNonMembers(t *testing.T) {
	fx := newConsoleFixture(t)
	gatedSolo(t, fx, "billing")
	fx.setUser("zoe@keymail.dev") // signs up into an account of her own
	c := newBrowser(t)
	signUp(t, fx, c, "code-zoe-promote-link")
	for _, u := range []string{
		fx.u("/apps/billing/releases?promote=v2&channel=edge"),
		fx.u("/apps/nosuchapp/releases?promote=v2&channel=edge"),
	} {
		status, _, body := get(t, c, u)
		if status != http.StatusNotFound || body != "404 page not found\n" {
			t.Fatalf("non-member GET %s = %d %q, want the stdlib 404", u, status, body)
		}
	}
}

// An approvals-only one-channel app is gated too: promoting onto it from the
// console proposes, behind the same step-up, so the tab offers the control.
func TestOneChannelApprovalsAppIsPromotableFromReleases(t *testing.T) {
	fx := newConsoleFixture(t)
	pipelinedApp(t, fx, "quorum", "v1",
		release.PipelineChannel{Name: "edge", Rules: release.ChannelRules{PromoteApprovals: 1}})
	shipVersion(t, fx, "quorum", "v2")
	c := signInPaul(t, fx)
	_, _, body := get(t, c, fx.u("/apps/quorum/releases"))
	if row := section(t, body, `<li id="version-v2">`, "</li>"); !strings.Contains(row, ">Make live</button>") {
		t.Fatalf("approvals-gated one-channel app offers no control:\n%s", row)
	}
	assertNoChannelVocabulary(t, body)
}
