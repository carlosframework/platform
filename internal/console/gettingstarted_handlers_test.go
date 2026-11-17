package console

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"
)

func gsMarksOf(t *testing.T, fx *consoleFixture, address string) map[gsMark]bool {
	t.Helper()
	got, err := fx.st.GettingStartedMarks(context.Background(), OpsAccountID, address)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func gsPost(t *testing.T, fx *consoleFixture, c *http.Client, action string, form url.Values) (int, string) {
	t.Helper()
	status, loc, _ := postForm(t, c, fx.u("/getting-started/"+action), form)
	return status, loc
}

func TestGettingStartedHideShow(t *testing.T) {
	fx := newConsoleFixture(t)
	paul, csrf := signInAs(t, fx, "paul@keymail.dev", "code-gs-hide")

	if status, loc := gsPost(t, fx, paul, "hide", url.Values{"csrf": {csrf}}); status != http.StatusSeeOther || loc != fx.path("/") {
		t.Fatalf("hide = %d %q, want 303 to %q", status, loc, fx.path("/"))
	}
	if got := gsMarksOf(t, fx, "paul@keymail.dev"); !got[gsHidden] || len(got) != 1 {
		t.Fatalf("marks after hide = %v, want hidden", got)
	}
	if err := fx.st.SetGettingStartedMark(OpsAccountID, "paul@keymail.dev", gsSecretsSkip, time.Now()); err != nil {
		t.Fatal(err)
	}
	if status, loc := gsPost(t, fx, paul, "show", url.Values{"csrf": {csrf}}); status != http.StatusSeeOther || loc != fx.path("/") {
		t.Fatalf("show = %d %q, want 303 to %q", status, loc, fx.path("/"))
	}
	if got := gsMarksOf(t, fx, "paul@keymail.dev"); len(got) != 0 {
		t.Fatalf("marks after show = %v, want none", got)
	}
}

func TestGettingStartedSkipDone(t *testing.T) {
	fx := newConsoleFixture(t)
	paul, csrf := signInAs(t, fx, "paul@keymail.dev", "code-gs-skip")

	if status, loc := gsPost(t, fx, paul, "skip", url.Values{"csrf": {csrf}, "step": {"secrets"}}); status != http.StatusSeeOther || loc != fx.path("/") {
		t.Fatalf("skip secrets = %d %q", status, loc)
	}
	if status, loc := gsPost(t, fx, paul, "done", url.Values{"csrf": {csrf}, "step": {"domain"}}); status != http.StatusSeeOther || loc != fx.path("/") {
		t.Fatalf("done domain = %d %q", status, loc)
	}
	got := gsMarksOf(t, fx, "paul@keymail.dev")
	if !got[gsSecretsSkip] || !got[gsDomainDone] || len(got) != 2 {
		t.Fatalf("marks = %v, want secrets:skip and domain:done", got)
	}
	// Done after skip replaces it.
	if status, _ := gsPost(t, fx, paul, "done", url.Values{"csrf": {csrf}, "step": {"secrets"}}); status != http.StatusSeeOther {
		t.Fatalf("done secrets = %d", status)
	}
	got = gsMarksOf(t, fx, "paul@keymail.dev")
	if !got[gsSecretsDone] || got[gsSecretsSkip] || !got[gsDomainDone] || len(got) != 2 {
		t.Fatalf("marks = %v, want secrets:done and domain:done", got)
	}
}

func TestGettingStartedRefusesBadStep(t *testing.T) {
	fx := newConsoleFixture(t)
	paul, csrf := signInAs(t, fx, "paul@keymail.dev", "code-gs-step")
	for _, action := range []string{"skip", "done"} {
		for _, step := range []string{"connect", "deploy", "", "x"} {
			if status, _ := gsPost(t, fx, paul, action, url.Values{"csrf": {csrf}, "step": {step}}); status != http.StatusBadRequest {
				t.Errorf("%s step=%q = %d, want 400", action, step, status)
			}
		}
	}
	if got := gsMarksOf(t, fx, "paul@keymail.dev"); len(got) != 0 {
		t.Fatalf("refused steps wrote marks: %v", got)
	}
}

func TestGettingStartedRefusesCSRF(t *testing.T) {
	fx := newConsoleFixture(t)
	paul, _ := signInAs(t, fx, "paul@keymail.dev", "code-gs-csrf")
	for _, action := range []string{"hide", "show", "skip", "done"} {
		for name, form := range map[string]url.Values{
			"missing": {"step": {"secrets"}},
			"wrong":   {"csrf": {"wrong"}, "step": {"secrets"}},
		} {
			if status, _ := gsPost(t, fx, paul, action, form); status != http.StatusForbidden {
				t.Errorf("%s with %s csrf = %d, want 403", action, name, status)
			}
		}
	}
	if got := gsMarksOf(t, fx, "paul@keymail.dev"); len(got) != 0 {
		t.Fatalf("refused requests wrote marks: %v", got)
	}
}

func TestGettingStartedRefusesStranger(t *testing.T) {
	fx := newConsoleFixture(t)
	_, paulCSRF := signInAs(t, fx, "paul@keymail.dev", "code-gs-paul")
	eve, eveCSRF := signInAs(t, fx, "eve@keymail.dev", "code-gs-eve")
	anon := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, action := range []string{"hide", "show", "skip", "done"} {
		form := url.Values{"csrf": {eveCSRF}, "step": {"secrets"}}
		if status, _ := gsPost(t, fx, eve, action, form); status != http.StatusNotFound {
			t.Errorf("non-member %s = %d, want 404", action, status)
		}
		form = url.Values{"csrf": {paulCSRF}, "step": {"secrets"}}
		if status, loc := gsPost(t, fx, anon, action, form); status != http.StatusFound || loc != "/" {
			t.Errorf("signed-out %s = %d %q, want 302 to /", action, status, loc)
		}
	}
	for _, addr := range []string{"eve@keymail.dev", "paul@keymail.dev"} {
		if got := gsMarksOf(t, fx, addr); len(got) != 0 {
			t.Fatalf("%s has marks %v after refused requests", addr, got)
		}
	}
}

func TestGettingStartedIgnoresFormAddress(t *testing.T) {
	fx := newConsoleFixture(t)
	if err := fx.st.AddMember(OpsAccountID, "kim@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	paul, csrf := signInAs(t, fx, "paul@keymail.dev", "code-gs-addr")
	if err := fx.st.SetGettingStartedMark(OpsAccountID, "kim@keymail.dev", gsHidden, time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"skip", "show"} {
		form := url.Values{"csrf": {csrf}, "step": {"domain"}, "address": {"kim@keymail.dev"}}
		if status, _ := gsPost(t, fx, paul, action, form); status != http.StatusSeeOther {
			t.Fatalf("%s = %d", action, status)
		}
		if action == "skip" {
			if got := gsMarksOf(t, fx, "paul@keymail.dev"); !got[gsDomainSkip] || len(got) != 1 {
				t.Fatalf("paul's marks = %v, want domain:skip", got)
			}
		}
	}
	if got := gsMarksOf(t, fx, "kim@keymail.dev"); !got[gsHidden] || len(got) != 1 {
		t.Fatalf("kim's marks = %v, want only her own hidden mark", got)
	}
	if got := gsMarksOf(t, fx, "paul@keymail.dev"); len(got) != 0 {
		t.Fatalf("paul's marks after show = %v, want none", got)
	}
}
