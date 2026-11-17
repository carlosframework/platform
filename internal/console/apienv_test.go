package console

// The owner's environment ownership doors (apienv.go; team-scoped
// credentials §5, §8.11): owner-gated, refused while bound, adopt strips
// the platform-managed keys and marks schema 2, release writes schema 1
// back and reaps, fork copies the source's own keys only and obeys the
// capture rules, every row audited with the scope and the names.

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/svcrole"
)

func envDoorURL(fx *consoleFixture, tail string) string {
	return fx.ts.URL + "/api/cli/apps/bab/titogo/environments" + tail
}

func TestEnvironmentOwnershipDoorsAreOwnerGated(t *testing.T) {
	fx, member := instanceFixture(t, "code-env-owner-gate")
	svc := serviceToken(t, fx.st, OpsAccountID, "ops", "titogo", svcrole.Admin)
	for _, c := range []struct{ what, path, body string }{
		{"adopt", "/plain/adopt", `{"scope":"alta"}`},
		{"release", "/plain/release", `{}`},
		{"fork", "/fork", `{"from":"plain","to":"x","scope":"alta"}`},
	} {
		if status, _, out := rawReq(t, http.MethodPost, envDoorURL(fx, c.path), member, c.body); status != http.StatusForbidden || !strings.Contains(out, "only an account owner") {
			t.Errorf("member %s = %d %s, want the owner's 403", c.what, status, out)
		}
		if status, _, out := rawReq(t, http.MethodPost, envDoorURL(fx, c.path), svc, c.body); status != http.StatusForbidden || !strings.Contains(out, "closed to service credentials") {
			t.Errorf("admin service %s = %d %s, want the closed-door 403", c.what, status, out)
		}
	}
}

func TestEnvironmentAdoptAndRelease(t *testing.T) {
	fx, _ := instanceFixture(t, "code-env-adopt")
	owner := cliToken(t, fx, "paul@keymail.dev", "code-env-adopt-owner")
	ctx := context.Background()
	if _, err := mail.Declare(ctx, fx.rel, "bab", "titogo", "TITO_SMTP", "noreply@x.com", "owner", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := appconfig.SaveEnvironment(ctx, fx.rel, "bab", "titogo", "lagged", map[string]appconfig.Var{
		"OWN":            {Kind: "env", Value: "1"},
		"TITO_SMTP_PASS": {Kind: "secret", Envelope: "x"},
		"TITO_SMTP_HOST": {Kind: "env", Value: "h"},
		"TITO_MAIL_FROM": {Kind: "env", Value: "someone@example.com"},
		"CARLOS_MAIL":    {Kind: "env", Value: "submit"},
		relayVar:         {Kind: "secret", Envelope: "y"},
	}, nil); err != nil {
		t.Fatal(err)
	}
	enableInstances(t, fx, "titogo", titoManifest())
	bind := provision.Record{Schema: 1, Host: "l.go.tito.io", Slug: "l", App: "titogo", Account: "bab", Pool: "tito",
		Region: "ie", Channel: "stable", Environment: "lagged", CreatedAt: time.Now().UTC(), CreatedBy: "paul@keymail.dev"}
	if err := provision.CreateRecord(ctx, fx.rel, bind); err != nil {
		t.Fatal(err)
	}
	// Bound: refused, naming the host.
	if status, _, out := rawReq(t, http.MethodPost, envDoorURL(fx, "/lagged/adopt"), owner, `{"scope":"alta"}`); status != http.StatusConflict || !strings.Contains(out, "l.go.tito.io") {
		t.Fatalf("adopt a bound environment = %d %s, want 409 naming the host", status, out)
	}
	if status, _, out := rawReq(t, http.MethodPost, envDoorURL(fx, "/nope/adopt"), owner, `{"scope":"alta"}`); status != http.StatusNotFound {
		t.Fatalf("adopt a missing environment = %d %s, want 404", status, out)
	}
	if status, _, out := rawReq(t, http.MethodPost, envDoorURL(fx, "/lagged/adopt"), owner, `{"scope":"Alta"}`); status != http.StatusBadRequest {
		t.Fatalf("adopt with a bad scope = %d %s, want 400", status, out)
	}
	if err := provision.DeleteRecord(ctx, fx.rel, "bab", "titogo", "l.go.tito.io"); err != nil {
		t.Fatal(err)
	}
	status, _, out := rawReq(t, http.MethodPost, envDoorURL(fx, "/lagged/adopt"), owner, `{"scope":"alta"}`)
	if status != http.StatusOK {
		t.Fatalf("adopt = %d %s", status, out)
	}
	var res struct {
		Scope    string   `json:"scope"`
		Stripped []string `json:"stripped"`
	}
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatal(err)
	}
	if res.Scope != "alta" || strings.Join(res.Stripped, ",") != "CARLOS_MAIL,CARLOS_RELAY,TITO_MAIL_FROM,TITO_SMTP_HOST,TITO_SMTP_PASS" {
		t.Fatalf("adopt answer = %+v", res)
	}
	m, _, _, err := appconfig.GetEnvironment(ctx, fx.rel, "bab", "titogo", "lagged")
	if err != nil || m.OwnerScope != "alta" || m.Schema != 2 || len(m.Vars) != 1 || m.Vars["OWN"].Value != "1" {
		t.Fatalf("after adopt: %+v, %v", m, err)
	}
	if d := lastDetailOf(t, fx, "env-adopt"); !strings.Contains(d, "lagged") || !strings.Contains(d, "scope alta") || !strings.Contains(d, "TITO_SMTP_PASS") {
		t.Errorf("adopt audit = %q", d)
	}
	// Owned by another scope: refused.
	if status, _, out := rawReq(t, http.MethodPost, envDoorURL(fx, "/lagged/adopt"), owner, `{"scope":"beta"}`); status != http.StatusConflict {
		t.Fatalf("adopt another scope's environment = %d %s, want 409", status, out)
	}
	// Release refuses while bound (a person binds with the scope), then
	// writes schema 1 back.
	if status, _, out := rawReq(t, http.MethodPost, instancesURL(fx, "bab", "titogo"), owner, `{"host":"m.go.tito.io","region":"ie","environment":"lagged","scope":"alta"}`); status != http.StatusCreated {
		t.Fatalf("bind into the adopted environment = %d %s", status, out)
	}
	if status, _, out := rawReq(t, http.MethodPost, envDoorURL(fx, "/lagged/release"), owner, ""); status != http.StatusConflict || !strings.Contains(out, "m.go.tito.io") {
		t.Fatalf("release a bound environment = %d %s, want 409 naming the host", status, out)
	}
	if status, _, out := rawReq(t, http.MethodDelete, updateURL(fx, "bab", "titogo", "m.go.tito.io"), owner, ""); status != http.StatusOK {
		t.Fatalf("delete = %d %s", status, out)
	}
	if status, _, out := rawReq(t, http.MethodPost, envDoorURL(fx, "/plain/release"), owner, ""); status != http.StatusNotFound {
		t.Fatalf("release a missing environment = %d %s, want 404", status, out)
	}
	if status, _, out := rawReq(t, http.MethodPost, envDoorURL(fx, "/lagged/release"), owner, ""); status != http.StatusOK {
		t.Fatalf("release = %d %s", status, out)
	}
	m, _, _, err = appconfig.GetEnvironment(ctx, fx.rel, "bab", "titogo", "lagged")
	if err != nil || m.OwnerScope != "" || m.Schema != 1 {
		t.Fatalf("after release: %+v, %v", m, err)
	}
	if d := lastDetailOf(t, fx, "env-release"); !strings.Contains(d, "lagged") || !strings.Contains(d, "scope alta") {
		t.Errorf("release audit = %q", d)
	}
	if status, _, out := rawReq(t, http.MethodPost, envDoorURL(fx, "/lagged/release"), owner, ""); status != http.StatusConflict {
		t.Fatalf("release an unowned environment = %d %s, want 409", status, out)
	}
}

func TestEnvironmentFork(t *testing.T) {
	fx, _ := instanceFixture(t, "code-env-fork")
	owner := cliToken(t, fx, "paul@keymail.dev", "code-env-fork-owner")
	ctx := context.Background()
	enableInstances(t, fx, "titogo", titoManifest())
	if err := appconfig.SetEnv(ctx, fx.rel, "bab", "titogo", map[string]string{"OWNER_CANARY": "1"}); err != nil {
		t.Fatal(err)
	}
	_, _, envelope := sealedFor(t, "s")
	if err := appconfig.SaveEnvironment(ctx, fx.rel, "bab", "titogo", "lagged", map[string]appconfig.Var{
		"OWN": {Kind: "env", Value: "1"}, "S": {Kind: "secret", Envelope: envelope}, relayVar: {Kind: "secret", Envelope: "y"},
		mailTransportVar: {Kind: "env", Value: "submit"},
	}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := appconfig.ApplyEnvironmentOwned(ctx, fx.rel, "bab", "titogo", "theirs", "beta", map[string]appconfig.Var{"B": {Kind: "env", Value: "1"}}, nil); err != nil {
		t.Fatal(err)
	}
	jammed := provision.Record{Schema: 1, Host: "j.go.tito.io", Slug: "j", App: "titogo", Account: "bab", Pool: "tito",
		Region: "ie", Channel: "stable", Environment: "jam", CreatedAt: time.Now().UTC(), CreatedBy: "paul@keymail.dev"}
	if err := provision.CreateRecord(ctx, fx.rel, jammed); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		body   string
		status int
		want   string
	}{
		{`{"from":"","to":"x","scope":"alta"}`, http.StatusBadRequest, "default bundle"},
		{`{"from":"lagged","to":"","scope":"alta"}`, http.StatusBadRequest, "--to"},
		{`{"from":"lagged","to":"x","scope":"Alta"}`, http.StatusBadRequest, "invalid scope"},
		{`{"from":"nope","to":"x","scope":"alta"}`, http.StatusNotFound, "no such environment"},
		{`{"from":"theirs","to":"x","scope":"alta"}`, http.StatusConflict, "another team scope"},
		{`{"from":"lagged","to":"jam","scope":"alta"}`, http.StatusConflict, "j.go.tito.io"},
		{`{"from":"lagged","to":"theirs","scope":"alta"}`, http.StatusConflict, "already exists"},
	} {
		if status, _, out := rawReq(t, http.MethodPost, envDoorURL(fx, "/fork"), owner, c.body); status != c.status || !strings.Contains(out, c.want) {
			t.Errorf("fork %s = %d %s, want %d %q", c.body, status, out, c.status, c.want)
		}
	}
	status, _, out := rawReq(t, http.MethodPost, envDoorURL(fx, "/fork"), owner, `{"from":"lagged","to":"lagged-team","scope":"alta"}`)
	if status != http.StatusOK {
		t.Fatalf("fork = %d %s", status, out)
	}
	m, _, _, err := appconfig.GetEnvironment(ctx, fx.rel, "bab", "titogo", "lagged-team")
	if err != nil || m.OwnerScope != "alta" || m.Schema != 2 {
		t.Fatalf("forked = %+v, %v", m, err)
	}
	for _, k := range []string{relayVar, mailTransportVar} {
		if _, ok := m.Vars[k]; ok {
			t.Errorf("fork carried %s", k)
		}
	}
	if _, ok := m.Vars["OWNER_CANARY"]; ok {
		t.Error("fork carried a default-bundle key")
	}
	if m.Vars["S"].Envelope != envelope || m.Vars["OWN"].Value != "1" {
		t.Errorf("forked vars = %v", m.Vars)
	}
	if d := lastDetailOf(t, fx, "env-fork"); !strings.Contains(d, "lagged into lagged-team") || !strings.Contains(d, "scope alta") || !strings.Contains(d, relayVar) {
		t.Errorf("fork audit = %q", d)
	}
	// The source is untouched, and a team credential now reaches the fork.
	src, _, _, _ := appconfig.GetEnvironment(ctx, fx.rel, "bab", "titogo", "lagged")
	if src.OwnerScope != "" || len(src.Vars) != 4 {
		t.Errorf("source after fork = %+v", src)
	}
	team := teamToken(t, fx.st, OpsAccountID, "alta-titogo", "titogo", "alta")
	if status, res := getJSON(t, fx.ts.URL+"/api/cli/apps/bab/titogo/config?environment=lagged-team", team); status != http.StatusOK || len(res["vars"].([]any)) != 2 {
		t.Fatalf("team reads the fork = %d %v", status, res)
	}
}

// lastDetailOf is lastEventDetail for any action.
func lastDetailOf(t *testing.T, fx *consoleFixture, action string) string {
	t.Helper()
	events, err := fx.st.Events(OpsAccountID, "titogo", 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if e.Action == action {
			return e.Detail
		}
	}
	t.Fatalf("no %s row in %v", action, events)
	return ""
}
