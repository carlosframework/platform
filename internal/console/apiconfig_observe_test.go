package console

// Config versions, digests and the effective view (#522 plan 1, spec §4.4,
// §4.8): what the GET door adds, and the config/effective door's answer and
// gate.

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// storedVersion is the version of the bytes stored at key, read straight out
// of the bucket the way the console must not: the independent answer.
func storedVersion(t *testing.T, fx *consoleFixture, key string) string {
	t.Helper()
	raw, _, err := fx.rel.Get(context.Background(), key)
	if err != nil {
		t.Fatalf("stored %s: %v", key, err)
	}
	return appconfig.Version(raw, true)
}

// effectiveURL is the effective view of host for one app in the fixture's
// account.
func effectiveURL(fx *consoleFixture, app, host string) string {
	return fx.ts.URL + "/api/cli/apps/bab/" + app + "/config/effective?host=" + url.QueryEscape(host)
}

// putInstanceRecord writes an instance record for host straight into the bucket,
// bound to envName, as newTeamWorld does.
func putInstanceRecord(t *testing.T, fx *consoleFixture, app, host, envName string) {
	t.Helper()
	rec := provision.Record{Schema: 1, Host: host, Slug: strings.SplitN(host, ".", 2)[0], App: app, Account: "bab",
		Pool: "tito", Region: "ie", Channel: "stable", Environment: envName,
		CreatedAt: time.Now().UTC(), CreatedBy: "alice@keymail.dev"}
	if err := provision.CreateRecord(context.Background(), fx.rel, rec); err != nil {
		t.Fatal(err)
	}
}

func TestAPIConfigGetVersionAndDigests(t *testing.T) {
	fx, token := configFixture(t, "code-config-version")
	_, _, envelope := sealedFor(t, "never-relayed")
	if status, out := putJSON(t, configURL(fx, "titogo"), map[string]any{
		"set": map[string]any{
			"PORT":     map[string]any{"kind": "env", "value": "8080"},
			"BANK_KEY": map[string]any{"kind": "secret", "envelope": envelope},
		},
	}, token); status != http.StatusOK {
		t.Fatalf("PUT = %d %v", status, out)
	}
	status, out := getJSON(t, configURL(fx, "titogo"), token)
	if status != http.StatusOK {
		t.Fatalf("GET = %d %v", status, out)
	}
	if got, want := str(t, out, "version"), storedVersion(t, fx, appconfig.Key(release.OpsAccount, "titogo")); got != want {
		t.Fatalf("version = %q, want %q (the stored bytes')", got, want)
	}
	stored, _ := storedManifest(t, fx, "titogo")
	byKey := varsByKey(t, out)
	for k, v := range stored.Vars {
		if got := str(t, byKey[k], "digest"); got != appconfig.Digest(v) {
			t.Errorf("%s digest = %q, want %q", k, got, appconfig.Digest(v))
		}
	}
	bank := byKey["BANK_KEY"]
	for _, field := range []string{"value", "envelope"} {
		if _, ok := bank[field]; ok {
			t.Errorf("secret row carries %q: %v", field, bank)
		}
	}
	if str(t, byKey["PORT"], "value") != "8080" {
		t.Errorf("PORT = %v, want its value kept", byKey["PORT"])
	}
}

func TestAPIConfigGetVersionNone(t *testing.T) {
	fx, token := configFixture(t, "code-config-version-none")
	for _, q := range []string{"", "?environment=prod"} {
		status, out := getJSON(t, configURL(fx, "titogo")+q, token)
		if status != http.StatusOK || str(t, out, "version") != "none" {
			t.Errorf("GET%s = %d version %v, want 200 and none", q, status, out["version"])
		}
	}
}

// effectiveWorld is configFixture with the default bundle setting A and the
// secret S, the environment prod setting A and B, and the overlay of
// effectiveHost setting B, bound to prod by its record.
const effectiveHost = "a.titogo.example.com"

func effectiveWorld(t *testing.T, code string) (*consoleFixture, string) {
	t.Helper()
	fx, token := configFixture(t, code)
	_, _, envelope := sealedFor(t, "never-relayed")
	if status, out := putJSON(t, configURL(fx, "titogo"), map[string]any{
		"set": map[string]any{
			"A": map[string]any{"kind": "env", "value": "def-a"},
			"S": map[string]any{"kind": "secret", "envelope": envelope},
		},
	}, token); status != http.StatusOK {
		t.Fatalf("PUT default = %d %v", status, out)
	}
	if status, out := putJSON(t, configURL(fx, "titogo"), map[string]any{
		"environment": "prod",
		"set": map[string]any{
			"A": map[string]any{"kind": "env", "value": "env-a"},
			"B": map[string]any{"kind": "env", "value": "env-b"},
		},
	}, token); status != http.StatusOK {
		t.Fatalf("PUT prod = %d %v", status, out)
	}
	if _, _, err := appconfig.ApplyInstance(context.Background(), fx.rel, release.OpsAccount, "titogo", effectiveHost,
		map[string]appconfig.Var{"B": {Kind: "env", Value: "platform-b"}}, nil); err != nil {
		t.Fatal(err)
	}
	putInstanceRecord(t, fx, "titogo", effectiveHost, "prod")
	return fx, token
}

func TestAPIConfigEffective(t *testing.T) {
	fx, token := effectiveWorld(t, "code-config-effective")
	status, out := getJSON(t, effectiveURL(fx, "titogo", effectiveHost), token)
	if status != http.StatusOK {
		t.Fatalf("GET effective = %d %v", status, out)
	}
	if str(t, out, "host") != effectiveHost || str(t, out, "environment") != "prod" || out["owned"] != false {
		t.Fatalf("head = %v", out)
	}
	layers, _ := out["layers"].(map[string]any)
	def, _ := layers["default"].(map[string]any)
	env, _ := layers["environment"].(map[string]any)
	ov, _ := layers["overlay"].(map[string]any)
	if str(t, def, "version") != storedVersion(t, fx, appconfig.Key(release.OpsAccount, "titogo")) {
		t.Errorf("layers.default = %v", def)
	}
	if str(t, env, "name") != "prod" || str(t, env, "version") != storedVersion(t, fx, appconfig.EnvironmentKey(release.OpsAccount, "titogo", "prod")) {
		t.Errorf("layers.environment = %v", env)
	}
	if str(t, ov, "version") != storedVersion(t, fx, appconfig.InstanceConfigKey(release.OpsAccount, "titogo", effectiveHost)) {
		t.Errorf("layers.overlay = %v", ov)
	}
	byKey := varsByKey(t, out)
	if len(byKey) != 3 {
		t.Fatalf("vars = %v, want A, B, S", out["vars"])
	}
	shadows := func(row map[string]any) string {
		list, ok := row["shadows"].([]any)
		if !ok {
			t.Fatalf("row %v has no shadows list", row)
		}
		parts := make([]string, 0, len(list))
		for _, s := range list {
			parts = append(parts, s.(string))
		}
		return strings.Join(parts, ",")
	}
	a, b, s := byKey["A"], byKey["B"], byKey["S"]
	if str(t, a, "from") != "environment" || shadows(a) != "default" || str(t, a, "value") != "env-a" {
		t.Errorf("A = %v", a)
	}
	if str(t, b, "from") != "overlay" || shadows(b) != "environment" {
		t.Errorf("B = %v", b)
	}
	if _, ok := b["value"]; ok || str(t, b, "digest") != appconfig.Digest(appconfig.Var{Kind: "env", Value: "platform-b"}) {
		t.Errorf("overlay var B = %v, want its digest and no value", b)
	}
	stored, _ := storedManifest(t, fx, "titogo")
	if str(t, s, "from") != "default" || str(t, s, "kind") != "secret" || str(t, s, "digest") != appconfig.Digest(stored.Vars["S"]) {
		t.Errorf("S = %v", s)
	}
	for _, field := range []string{"value", "envelope"} {
		if _, ok := s[field]; ok {
			t.Errorf("secret row carries %q: %v", field, s)
		}
	}
}

// An owned environment's view has no default layer and no var from or
// shadowing it; an unbound route's has no environment layer.
func TestAPIConfigEffectiveOwnedAndUnbound(t *testing.T) {
	w := newTeamWorld(t, "code-config-effective-owned")
	status, out := getJSON(t, w.url("/config/effective?host=mine.go.tito.io"), w.member)
	if status != http.StatusOK {
		t.Fatalf("owned = %d %v", status, out)
	}
	layers, _ := out["layers"].(map[string]any)
	if out["owned"] != true || str(t, out, "environment") != "team" {
		t.Errorf("owned head = %v", out)
	}
	if _, ok := layers["default"]; ok {
		t.Errorf("owned layers = %v, want no default", layers)
	}
	byKey := varsByKey(t, out)
	if _, ok := byKey["OWNER_CANARY"]; ok || str(t, byKey["TEAM_ONLY"], "from") != "environment" {
		t.Errorf("owned vars = %v", out["vars"])
	}
	if raw := mustGetRaw(t, w.url("/config/effective?host=mine.go.tito.io"), w.member); strings.Contains(raw, `"default"`) {
		t.Errorf("owned view names the default layer: %s", raw)
	}

	status, out = getJSON(t, w.url("/config/effective?host=def.go.tito.io"), w.member)
	if status != http.StatusOK {
		t.Fatalf("unbound = %d %v", status, out)
	}
	layers, _ = out["layers"].(map[string]any)
	if _, ok := layers["environment"]; ok || str(t, out, "environment") != "" || out["owned"] != false {
		t.Errorf("unbound = %v, want no environment layer", out)
	}
	if str(t, varsByKey(t, out)["OWNER_CANARY"], "from") != "default" {
		t.Errorf("unbound vars = %v", out["vars"])
	}
}

func mustGetRaw(t *testing.T, u, bearer string) string {
	t.Helper()
	_, body := getRaw(t, u, bearer)
	return body
}

func TestAPIConfigEffectiveGate(t *testing.T) {
	fx, token := effectiveWorld(t, "code-config-effective-gate")
	eve := cliToken(t, fx, "eve@keymail.dev", "code-config-effective-gate-eve")
	if _, err := fx.st.CreateAppIn(OpsAccountID, "other", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	putInstanceRecord(t, fx, "other", "x.other.example.com", "")
	want := canonicalNotFound(t)
	for _, c := range []struct {
		what, u, bearer string
	}{
		{"unknown host", effectiveURL(fx, "titogo", "nobody.titogo.example.com"), token},
		{"bad host shape", effectiveURL(fx, "titogo", "../config"), token},
		{"another app's host", effectiveURL(fx, "titogo", "x.other.example.com"), token},
		{"a member of nothing", effectiveURL(fx, "titogo", effectiveHost), eve},
		{"another account", fx.ts.URL + "/api/cli/apps/zzzz/titogo/config/effective?host=" + effectiveHost, token},
		{"an unknown app", effectiveURL(fx, "ghost-app", effectiveHost), token},
	} {
		status, h, body := rawReq(t, http.MethodGet, c.u, c.bearer, "")
		assertNotFound(t, c.what, want, status, h, body)
	}
	status, out := getJSON(t, fx.ts.URL+"/api/cli/apps/bab/titogo/config/effective", token)
	if status != http.StatusBadRequest || str(t, out, "error") != "host is required" {
		t.Errorf("missing host = %d %v, want 400", status, out)
	}
}

// A team credential never reaches the effective view: it gets exactly what
// it gets on the sync door, another plain cliRoute.
func TestAPIConfigEffectiveTeamRefused(t *testing.T) {
	w := newTeamWorld(t, "code-config-effective-team")
	wantStatus, wantH, wantBody := rawReq(t, http.MethodPost, w.url("/config/sync"), w.team, `{}`)
	status, h, body := rawReq(t, http.MethodGet, w.url("/config/effective?host=mine.go.tito.io"), w.team, "")
	if status != wantStatus || body != wantBody || h.Get("Content-Type") != wantH.Get("Content-Type") {
		t.Fatalf("team effective = %d %q, want sync's %d %q", status, body, wantStatus, wantBody)
	}
	if status == http.StatusOK {
		t.Fatal("a team credential read the effective view")
	}
}

// A team's GET of its owned environment carries that bundle's version and
// digests, and nothing of the default bundle: not its vars, not its version.
func TestAPIConfigTeamGetOwnedVersion(t *testing.T) {
	w := newTeamWorld(t, "code-config-team-version")
	status, body := getRaw(t, w.url("/config?environment=team"), w.team)
	if status != http.StatusOK {
		t.Fatalf("team GET = %d %s", status, body)
	}
	_, out := getJSON(t, w.url("/config?environment=team"), w.team)
	if got, want := str(t, out, "version"), storedVersion(t, w.fx, appconfig.EnvironmentKey(release.OpsAccount, "titogo", "team")); got != want {
		t.Fatalf("version = %q, want %q", got, want)
	}
	m, _, _, err := appconfig.GetEnvironment(context.Background(), w.fx.rel, "bab", "titogo", "team")
	if err != nil {
		t.Fatal(err)
	}
	if got := str(t, varsByKey(t, out)["TEAM_ONLY"], "digest"); got != appconfig.Digest(m.Vars["TEAM_ONLY"]) {
		t.Errorf("TEAM_ONLY digest = %q", got)
	}
	defVersion := storedVersion(t, w.fx, appconfig.Key(release.OpsAccount, "titogo"))
	for _, leak := range []string{defVersion, "OWNER_CANARY", `"layers"`, `"default"`} {
		if strings.Contains(body, leak) {
			t.Errorf("team GET carries %q: %s", leak, body)
		}
	}
}
