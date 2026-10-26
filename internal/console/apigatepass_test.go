package console

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/svcrole"
)

// gatedInstance creates one instance and sets a password on it, returning
// the gate-pass URL for it.
func gatedInstance(t *testing.T, fx *consoleFixture, token, host string) string {
	t.Helper()
	return gatedInstanceOn(t, fx, token, host, "")
}

// gatedInstanceOn is gatedInstance with the record's channel named ("" for
// the manifest's default).
func gatedInstanceOn(t *testing.T, fx *consoleFixture, token, host, channel string) string {
	t.Helper()
	enableInstances(t, fx, "titogo", sharedPoolManifest())
	body := `{"host":"` + host + `","region":"ie"`
	if channel != "" {
		body += `,"channel":"` + channel + `"`
	}
	if status, _, out := rawReq(t, http.MethodPost, instancesURL(fx, "bab", "titogo"), token,
		body+`}`); status != http.StatusCreated {
		t.Fatalf("create = %d %s", status, out)
	}
	if status, _, out := rawReq(t, http.MethodPatch, updateURL(fx, "bab", "titogo", host), token,
		`{"gate":"correct horse"}`); status != http.StatusOK {
		t.Fatalf("patch gate = %d %s", status, out)
	}
	return updateURL(fx, "bab", "titogo", host) + "/gate-pass"
}

// TestAPIInstanceGatePassMintsAVerifyingCookie: the pass is a real gate
// cookie for the record's host under the record's hash — the edge's own
// gate.Verify accepts it — and it stops verifying after gatePassLifetime.
// The hash itself never appears in the answer, and each pass is audited.
func TestAPIInstanceGatePassMintsAVerifyingCookie(t *testing.T) {
	fx, token := instanceFixture(t, "code-inst-gate-pass")
	const host = "pass.go.tito.io"
	pu := gatedInstance(t, fx, token, host)

	before := time.Now()
	status, _, out := rawReq(t, http.MethodPost, pu, token, "")
	if status != http.StatusOK {
		t.Fatalf("gate pass = %d %s, want 200", status, out)
	}
	var pass struct {
		Name, Value, Expires string
	}
	if err := json.Unmarshal([]byte(out), &pass); err != nil {
		t.Fatalf("gate pass body %s: %v", out, err)
	}
	if pass.Name != gate.CookieName {
		t.Fatalf("name = %q, want %q", pass.Name, gate.CookieName)
	}
	stored, err := provision.GetRecord(context.Background(), fx.rel, "bab", "titogo", host)
	if err != nil {
		t.Fatal(err)
	}
	if !gate.Verify(pass.Value, host, stored.Gate, before) {
		t.Fatal("the pass does not verify against the record's gate")
	}
	if gate.Verify(pass.Value, host, stored.Gate, before.Add(gatePassLifetime+time.Minute)) {
		t.Fatal("the pass still verifies after its lifetime")
	}
	if gate.Verify(pass.Value, "other.go.tito.io", stored.Gate, before) {
		t.Fatal("the pass verifies for a different host")
	}
	exp, err := time.Parse(time.RFC3339, pass.Expires)
	if err != nil || exp.Before(before.Add(gatePassLifetime-time.Minute)) {
		t.Fatalf("expires = %q (%v), want about %v from now", pass.Expires, err, gatePassLifetime)
	}
	events, err := fx.st.Events(OpsAccountID, "titogo", 20)
	if err != nil {
		t.Fatal(err)
	}
	var detail string
	for _, e := range events {
		if e.Action == "gate-pass" {
			detail = e.Detail
			break
		}
	}
	if want := "issued a 15-minute gate pass for " + host + " to watch a deploy (cli)"; detail != want {
		t.Fatalf("audit detail = %q, want %q", detail, want)
	}
}

// TestAPIInstanceGatePassRefusals: an ungated host is a 409 naming it, and a
// host that names no record is the family's 404.
func TestAPIInstanceGatePassRefusals(t *testing.T) {
	fx, token := instanceFixture(t, "code-inst-gate-pass-refuse")
	gatedInstance(t, fx, token, "gp.go.tito.io")
	if status, _, out := rawReq(t, http.MethodPost, instancesURL(fx, "bab", "titogo"), token,
		`{"host":"open.go.tito.io","region":"ie"}`); status != http.StatusCreated {
		t.Fatalf("create = %d %s", status, out)
	}
	status, _, out := rawReq(t, http.MethodPost, updateURL(fx, "bab", "titogo", "open.go.tito.io")+"/gate-pass", token, "")
	if status != http.StatusConflict {
		t.Fatalf("ungated host = %d %s, want 409", status, out)
	}
	status, _, out = rawReq(t, http.MethodPost, updateURL(fx, "bab", "titogo", "nobody.go.tito.io")+"/gate-pass", token, "")
	if status != http.StatusNotFound {
		t.Fatalf("unknown host = %d %s, want 404", status, out)
	}
}

// TestAPIInstanceGatePassRoles pins who holds a pass: Instance, which can
// clear the gate through PATCH anyway. Publish cannot always change what a
// host serves (a passkey rung makes its promote a proposal), so a pass would
// be new access for it; Operate can do neither. Both are refused.
func TestAPIInstanceGatePassRoles(t *testing.T) {
	fx, member := instanceFixture(t, "code-inst-gate-pass-roles")
	pu := gatedInstance(t, fx, member, "roles.go.tito.io")
	for _, c := range []struct {
		name string
		role svcrole.Role
		want int
	}{
		{"hub", svcrole.Publish, http.StatusForbidden},
		{"router", svcrole.Instance, http.StatusOK},
		{"ops", svcrole.Operate, http.StatusForbidden},
	} {
		tok := serviceToken(t, fx.st, OpsAccountID, c.name, "titogo", c.role)
		if status, _, out := rawReq(t, http.MethodPost, pu, tok, ""); status != c.want {
			t.Errorf("%s: gate pass = %d %s, want %d", c.role, status, out, c.want)
		}
	}
}

// TestAPIInstanceGatePassDeployScope: a deploy credential gets a pass only
// for a host on a channel it could promote to itself (discussion #164,
// option b). Edge is in its rungs; beta is too, but it cannot put its own
// build there; stable never is; and once the app has a pipeline, its
// promote is limited to canary/<name>, so edge is refused too.
// A refusal mints nothing and writes no audit row.
func TestAPIInstanceGatePassDeployScope(t *testing.T) {
	fx, member := instanceFixture(t, "code-inst-gate-pass-deploy")
	edge := gatedInstanceOn(t, fx, member, "edge.go.tito.io", "edge")
	beta := gatedInstanceOn(t, fx, member, "beta.go.tito.io", "beta")
	stable := gatedInstanceOn(t, fx, member, "stable.go.tito.io", "stable")
	tok, err := fx.st.NewServicePrincipalScoped(OpsAccountID, "ci", "titogo", svcrole.Deploy,
		[]string{"edge", "beta"}, nil, "paul@keymail.dev", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	passes := func() int {
		events, err := fx.st.Events(OpsAccountID, "titogo", 50)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, e := range events {
			if e.Action == "gate-pass" {
				n++
			}
		}
		return n
	}

	if status, _, out := rawReq(t, http.MethodPost, edge, tok, ""); status != http.StatusOK {
		t.Fatalf("deploy credential, host on edge = %d %s, want 200", status, out)
	}
	before := passes()
	status, _, out := rawReq(t, http.MethodPost, stable, tok, "")
	if status != http.StatusForbidden || !strings.Contains(out, "stable.go.tito.io") || !strings.Contains(out, "follows stable") {
		t.Fatalf("deploy credential, host on stable = %d %s, want 403 naming the host and its channel", status, out)
	}
	if passes() != before {
		t.Fatal("a refused pass was audited as issued")
	}
	// beta is in this credential's rungs, but it can only move a build that
	// someone else put on edge, and beta bakes: no pass.
	if status, _, out := rawReq(t, http.MethodPost, beta, tok, ""); status != http.StatusForbidden || !strings.Contains(out, "follows beta") {
		t.Fatalf("deploy credential, host on beta = %d %s, want 403", status, out)
	}

	if _, err := release.SetPipeline(context.Background(), fx.rel, fx.priv, "bab", "titogo",
		[]release.PipelineChannel{{Name: "edge"}, {Name: "stable"}}, "paul@keymail.dev"); err != nil {
		t.Fatal(err)
	}
	fx.forgetFrame("titogo")
	if status, _, out := rawReq(t, http.MethodPost, edge, tok, ""); status != http.StatusForbidden {
		t.Fatalf("deploy credential, edge host on a pipelined app = %d %s, want 403", status, out)
	}
	// A person is not scoped by rungs: the member still gets one.
	if status, _, out := rawReq(t, http.MethodPost, stable, member, ""); status != http.StatusOK {
		t.Fatalf("member, host on stable = %d %s, want 200", status, out)
	}
}
