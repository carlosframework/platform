package console

// Console UI for release pipelines v2 (pipelinepage.go, ladder.go's
// pipeline-aware assembleLadder, app_overview.html's pending card,
// app_releases.html's hidden-vocabulary wrap): the three properties the
// brief pins, in the order they'd hurt if lost — a one-channel app shows
// none of the ladder's vocabulary, a multi-channel pipeline draws its own
// channels (in order, with their own gate sentence) and the settings page
// offers the two starter templates on a still-default pipeline, and the
// pending-changes card shows real quorum progress with working controls.

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestOneChannelAppHidesChannelVocabulary(t *testing.T) {
	fx := newConsoleFixture(t)
	token := cliToken(t, fx, "paul@keymail.dev", "code-hide-vocab")
	if status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/new",
		map[string]string{"name": "solo"}, token); status != http.StatusOK {
		t.Fatalf("create app = %d %v", status, out)
	}

	c := signInPaul(t, fx)
	status, _, body := get(t, c, fx.u("/apps/solo/releases"))
	if status != http.StatusOK {
		t.Fatalf("app page = %d", status)
	}
	assertNoChannelVocabulary(t, body)
	// The releases list and the live marker are still there — hidden means
	// no CHANNEL vocabulary, not no page.
	if !strings.Contains(body, "Nothing shipped yet") {
		t.Errorf("one-channel app page does not show the releases list:\n%s", body)
	}
	if !strings.Contains(body, "Nothing is live yet.") {
		t.Errorf("one-channel app page does not show the live marker:\n%s", body)
	}

	// Ship a build and land it on the entry channel — still no vocabulary,
	// now that there's actually something to promote.
	shipVersion(t, fx, "solo", "v1")
	seedChannel(t, fx, "solo", "edge", "v1")
	_, _, body2 := get(t, c, fx.u("/apps/solo/releases"))
	assertNoChannelVocabulary(t, body2)
}

// assertNoChannelVocabulary checks the RENDERED CONTENT — <main>...</main>,
// not the shared chrome above it — for the ladder's hidden words. The page's
// one shared stylesheet (layout.html's `<style>`, included on every page via
// "top") names a `.ladder` CSS class and a code comment describing it, on
// EVERY page regardless of this app's pipeline; that is chrome, not content,
// and is not what spec §5's "hide the vocabulary entirely" is about.
func assertNoChannelVocabulary(t *testing.T, body string) {
	t.Helper()
	_, main, ok := strings.Cut(body, "<main>")
	if !ok {
		t.Fatalf("page has no <main> to scope the check to:\n%s", body)
	}
	for _, forbidden := range []string{"Promote", "edge", "ladder"} {
		if strings.Contains(main, forbidden) {
			t.Errorf("one-channel app page contains %q, want the vocabulary hidden entirely:\n%s", forbidden, main)
		}
	}
}

func TestPipelineCardAndSettingsTemplates(t *testing.T) {
	fx := newConsoleFixture(t)
	token := cliToken(t, fx, "paul@keymail.dev", "code-pipeline-card")
	if status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/new",
		map[string]string{"name": "multi"}, token); status != http.StatusOK {
		t.Fatalf("create app = %d %v", status, out)
	}
	c := signInPaul(t, fx)

	// Still the one-channel default: the settings page shows the form, with
	// the single "edge" row, and offers the two starter templates.
	_, _, sbody := get(t, c, fx.u("/apps/multi/pipeline"))
	for _, want := range []string{
		`action="/a/bab/apps/multi/pipeline"`,
		`name="ch.0.name" value="edge"`,
		`value="template-edge-production"`,
		`value="template-full-ladder"`,
	} {
		if !strings.Contains(sbody, want) {
			t.Errorf("settings page missing %q:\n%s", want, sbody)
		}
	}

	// PUT a two-channel pipeline: edge, then production behind a passkey.
	status, out := putJSON(t, fx.ts.URL+"/api/cli/apps/bab/multi/pipeline",
		map[string]any{"channels": []map[string]any{
			{"name": "edge"},
			{"name": "production", "bake": "24h", "rules": map[string]any{"passkey": true}},
		}}, token)
	if status != http.StatusOK {
		t.Fatalf("pipeline put = %d %v", status, out)
	}

	_, _, body := get(t, c, fx.u("/apps/multi/releases"))
	if !strings.Contains(body, `id="rung-edge"`) || !strings.Contains(body, `id="rung-production"`) {
		t.Fatalf("pipeline card does not show both channels:\n%s", body)
	}
	if i, j := strings.Index(body, `id="rung-edge"`), strings.Index(body, `id="rung-production"`); i < 0 || j < 0 || i > j {
		t.Fatalf("channels are not rendered in pipeline order (edge before production):\n%s", body)
	}
	prodBlock := rungBlock(t, body, "production")
	if !strings.Contains(prodBlock, "Needs a passkey.") {
		t.Errorf("production rung does not carry its own gate sentence:\n%s", prodBlock)
	}
	edgeBlock := rungBlock(t, body, "edge")
	if !strings.Contains(edgeBlock, "Anyone on the team promotes here.") {
		t.Errorf("edge rung (no rules) does not say anyone promotes there:\n%s", edgeBlock)
	}

	// The settings page reflects the write, and — no longer the untouched
	// default — stops offering the starter templates.
	_, _, sbody2 := get(t, c, fx.u("/apps/multi/pipeline"))
	if !strings.Contains(sbody2, `name="ch.1.name" value="production"`) {
		t.Errorf("settings page does not show the saved production row:\n%s", sbody2)
	}
	if strings.Contains(sbody2, `value="template-edge-production"`) {
		t.Error("settings page still offers the starter templates once the pipeline is no longer the default")
	}
}

func TestPendingCardShowsQuorumProgress(t *testing.T) {
	fx := newConsoleFixture(t)
	if err := fx.st.AddMember(OpsAccountID, "sam@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "paul@keymail.dev", "code-pending-card")
	if status, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/new",
		map[string]string{"name": "queue"}, token); status != http.StatusOK {
		t.Fatalf("create app = %d %v", status, out)
	}
	if status, out := putJSON(t, fx.ts.URL+"/api/cli/apps/bab/queue/pipeline",
		map[string]any{"channels": []map[string]any{
			{"name": "edge"},
			{"name": "prod", "rules": map[string]any{"promote_approvals": 2}},
		}}, token); status != http.StatusOK {
		t.Fatalf("pipeline put = %d %v", status, out)
	}
	shipVersion(t, fx, "queue", "v1")
	seedChannel(t, fx, "queue", "edge", "v1")

	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)
	// The proposer's own step-up earns them the first of the two
	// confirmations (spec §4) — postGated walks that round trip.
	status, _, _ := postGated(t, fx, c, fx.u("/apps/queue/promote"),
		url.Values{"csrf": {csrf}, "channel": {"prod"}, "version": {"v1"}, "confirmed": {"1"}})
	if status != http.StatusSeeOther {
		t.Fatalf("propose promote = %d", status)
	}

	_, _, body := get(t, c, fx.u("/apps/queue"))
	if !strings.Contains(body, "promote v1 to prod") {
		t.Fatalf("pending card does not name the proposed change:\n%s", body)
	}
	if !strings.Contains(body, "1/2 confirmed") {
		t.Fatalf("pending card does not show quorum progress:\n%s", body)
	}
	if !strings.Contains(body, "/confirm") {
		t.Fatalf("pending card has no Confirm control:\n%s", body)
	}
	if !strings.Contains(body, "/reject") {
		t.Fatalf("pending card has no Reject control:\n%s", body)
	}

	// Confirming as the second member carries it out.
	fx.setUser("sam@keymail.dev")
	cm := newBrowser(t)
	signUp(t, fx, cm, "code-sam-confirm")
	_, _, mbody := get(t, cm, fx.u("/apps/queue"))
	id := pendingIDFromBody(t, mbody)
	status2, _, _ := postGated(t, fx, cm, fx.u("/apps/queue/pending/"+id+"/confirm"),
		url.Values{"csrf": {sessionToken(t, fx, cm)}})
	if status2 != http.StatusSeeOther {
		t.Fatalf("member confirm = %d", status2)
	}
	if p := fx.channelVersion(t, "queue", "prod"); p.Version != "v1" {
		t.Fatalf("prod = %s after quorum was met, want v1", p.Version)
	}
	_, _, doneBody := get(t, c, fx.u("/apps/queue"))
	if strings.Contains(doneBody, "1/2 confirmed") || strings.Contains(doneBody, "0/2 confirmed") {
		t.Fatalf("pending card still shows the change after it was carried out:\n%s", doneBody)
	}
}

// pendingIDFromBody pulls the id out of a pending change's confirm-form
// action, so the second member can act on the exact row the first created —
// the card renders the id in the URL and nowhere else structured enough to
// read back.
func pendingIDFromBody(t *testing.T, body string) string {
	t.Helper()
	marker := "/pending/"
	i := strings.Index(body, marker)
	if i < 0 {
		t.Fatalf("no pending id in body:\n%s", body)
	}
	rest := body[i+len(marker):]
	j := strings.Index(rest, "/")
	if j < 0 {
		t.Fatalf("malformed pending action url in body:\n%s", body)
	}
	return rest[:j]
}
