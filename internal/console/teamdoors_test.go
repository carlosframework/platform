package console

// The team credential's doors (implementation/team-scoped-credentials.md
// §4; tests §8.2, §8.5 to §8.10, §8.15, §8.16, §8.20). What is pinned, in
// the order it would hurt if lost: the door table is exactly §4's and
// nothing else admits the role (default-deny); every out-of-scope target
// answers the same bytes as an unknown one; the default bundle and the
// instances on it are never reached; a name a record references or a
// bundle holds cannot be captured; a person binding into an owned
// environment says so; the floor barrier refuses an old box; a team never
// writes a platform-managed key.

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/token"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/svcrole"
)

// teamDoors is §4's table: every door a team credential reaches, and the
// only ones. TestTeamRoleReach pins it exactly, as
// TestInstanceRoleMatchesTodaysAppTokenReach pins the instance role.
var teamDoors = []string{
	"GET /api/cli/apps/{account}/{app}/instances",
	"POST /api/cli/apps/{account}/{app}/instances",
	"GET /api/cli/apps/{account}/{app}/instances/{host}",
	"PATCH /api/cli/apps/{account}/{app}/instances/{host}",
	"DELETE /api/cli/apps/{account}/{app}/instances/{host}",
	"POST /api/cli/apps/{account}/{app}/instances/{host}/retry",
	"GET /api/cli/apps/{account}/{app}/config",
	"PUT /api/cli/apps/{account}/{app}/config",
	"POST /api/cli/apps/{account}/{app}/restart/scope",
	"GET /api/cli/apps/{account}/{app}/domains",
	"GET /api/cli/apps/{account}/{app}/domains/{host}",
	// The placements read (#447) is the per-host read's twin: same roles,
	// same team scope.
	"GET /api/cli/apps/{account}/{app}/domains/{host}/placements",
	"POST /api/cli/apps/{account}/{app}/domains",
	"DELETE /api/cli/apps/{account}/{app}/domains/{host}",
}

// teamClosed is §4's "closed" row, spelled out so a door moving onto the
// scoped registration has to argue with the words next to it.
var teamClosed = []string{
	"POST /api/cli/apps/{account}/{app}/config/sync",
	// The effective view (#522) shows the default bundle and overlays.
	"GET /api/cli/apps/{account}/{app}/config/effective",
	"POST /api/cli/apps/{account}/{app}/restart",
	"GET /api/cli/apps",
	"GET /api/cli/apps/{account}/{app}/regions",
	"POST /api/cli/apps/{account}/{app}/regions/guess",
	"GET /api/cli/apps/{account}/{app}/assets",
	"GET /api/cli/apps/{account}/{app}/edge-refs/{code}",
	"GET /api/cli/apps/{account}/{app}/availability",
	"GET /api/cli/apps/{account}/{app}/geo",
	"PUT /api/cli/apps/{account}/{app}/telemetry",
	"GET /api/cli/apps/{account}/{app}/schedules",
	"POST /api/cli/apps/{account}/{app}/schedules",
	"POST /api/cli/apps/{account}/{app}/schedules/{name}/run",
	"POST /api/cli/apps/{account}/{app}/schedules/{name}/delete",
	"PUT /api/cli/apps/{account}/{app}/domains/{host}/paths",
	"POST /api/cli/apps/{account}/{app}/instances/{host}/gate-pass",
	"GET /api/cli/apps/{account}/{app}/instances/{host}/rate-limit",
	"GET /api/cli/apps/{account}/{app}/instances/{host}/backups",
	"GET /api/cli/apps/{account}/{app}/logs",
	"GET /api/cli/apps/{account}/{app}/errors",
	"GET /api/cli/apps/{account}/{app}/analytics",
	"POST /api/cli/apps/{account}/{app}/instances/{host}/move",
	"PUT /api/cli/apps/{account}/{app}/instances/{host}/import",
	"GET /api/cli/apps/{account}/{app}/sidecars",
	"POST /api/cli/apps/{account}/{app}/instances/{host}/runs",
	"POST /api/cli/apps/{account}/{app}/instances/{host}/channel",
	"GET /api/cli/apps/{account}/{app}/instances/{host}/updates",
	"GET /api/cli/apps/{account}/{app}/releases",
	"GET /api/cli/apps/{account}/{app}/channels",
	"GET /api/cli/apps/{account}/list",
	"GET /api/cli/services/{account}",
	"GET /api/cli/apps/{account}/{app}/store",
	"GET /api/cli/apps/{account}/{app}/policy",
	"PUT /api/cli/apps/{account}/{app}/instances-manifest",
	"GET /api/cli/apps/{account}/{app}/routes",
	"GET /api/cli/apps/{account}/{app}/db/{host}/ltx/{level}",
}

// TestTeamRoleReach pins §4's door table exactly, from the same map the
// gate consults, and that doorsFor lists the same set (§8.2).
func TestTeamRoleReach(t *testing.T) {
	s := newConsoleFixture(t).srv
	want := map[string]bool{}
	for _, d := range teamDoors {
		want[d] = true
	}
	for pattern, set := range s.cliRoles {
		if set.Permits(svcrole.Team) && !want[pattern] {
			t.Errorf("%s admits the team role; it is not in §4's table", pattern)
		}
		if want[pattern] && !set.Permits(svcrole.Team) {
			t.Errorf("%s is in §4's table but does not admit the team role", pattern)
		}
		if want[pattern] && !set.Permits(svcrole.Admin) && pattern != "" {
			// Every scoped door's non-team Set is an Allow set, so Admin
			// still reaches it as it always did.
			t.Errorf("%s lost Admin on becoming a scoped door", pattern)
		}
	}
	for _, d := range teamDoors {
		if _, ok := s.cliRoles[d]; !ok {
			t.Errorf("%s is not registered", d)
		}
	}
	for _, d := range teamClosed {
		set, ok := s.cliRoles[d]
		if !ok {
			t.Errorf("closed door %s is not registered at all; the table is stale", d)
			continue
		}
		if set.Permits(svcrole.Team) {
			t.Errorf("%s is closed to the team role in §4 but admits it", d)
		}
	}
	got := s.doorsFor(svcrole.Team)
	sorted := append([]string(nil), teamDoors...)
	sort.Strings(sorted)
	if strings.Join(got, "\n") != strings.Join(sorted, "\n") {
		t.Errorf("doorsFor(team) =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(sorted, "\n"))
	}
}

// TestCLIRouteRefusesATeamSet: the plain registration panics on a Set that
// admits Team, and the scoped one panics when handed a Set that already
// does, so there is exactly one way to admit the role (§8.2).
func TestCLIRouteRefusesATeamSet(t *testing.T) {
	s := newConsoleFixture(t).srv
	for _, c := range []struct {
		name string
		f    func()
	}{
		{"cliRoute", func() {
			s.cliRoute(routeDecl{Pattern: "GET /api/cli/probe-team", Kind: kindCLI, Allow: svcrole.Scoped(svcrole.Allow(svcrole.Operate))}, func(http.ResponseWriter, *http.Request) {})
		}},
		{"cliScopedRoute", func() {
			s.cliScopedRoute(routeDecl{Pattern: "GET /api/cli/probe-team-2", Kind: kindCLIScoped, Allow: svcrole.Scoped(svcrole.Allow(svcrole.Operate)), Target: scopeList}, func(http.ResponseWriter, *http.Request) {})
		}},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s accepted a Set that admits team", c.name)
				}
			}()
			c.f()
		}()
	}
}

// teamWorld is an app titogo in the ops account with: environment `team`
// owned by scope alta, `other` owned by scope beta, `plain` unowned, and
// `jam` referenced by a record but never created; records mine (team),
// theirs (other), plain (plain), def (no environment) and jammed (jam);
// a team token for alta over titogo, and a member token.
type teamWorld struct {
	fx     *consoleFixture
	team   string // alta's bearer
	member string
}

func newTeamWorld(t *testing.T, code string) *teamWorld {
	t.Helper()
	fx, member := instanceFixture(t, code)
	enableInstances(t, fx, "titogo", titoManifest())
	ctx := context.Background()
	if _, err := appconfig.ApplyEnvironmentOwned(ctx, fx.rel, "bab", "titogo", "team", "alta",
		map[string]appconfig.Var{"TEAM_ONLY": {Kind: "env", Value: "1"}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := appconfig.ApplyEnvironmentOwned(ctx, fx.rel, "bab", "titogo", "other", "beta",
		map[string]appconfig.Var{"BETA_ONLY": {Kind: "env", Value: "1"}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := appconfig.SaveEnvironment(ctx, fx.rel, "bab", "titogo", "plain",
		map[string]appconfig.Var{"PLAIN": {Kind: "env", Value: "1"}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := appconfig.SetEnv(ctx, fx.rel, "bab", "titogo", map[string]string{"OWNER_CANARY": "1"}); err != nil {
		t.Fatal(err)
	}
	for host, env := range map[string]string{"mine": "team", "theirs": "other", "plain": "plain", "def": "", "jammed": "jam"} {
		rec := provision.Record{Schema: 1, Host: host + ".go.tito.io", Slug: host, App: "titogo", Account: "bab",
			Pool: "tito", Region: "ie", Channel: "stable", Environment: env,
			CreatedAt: time.Now().UTC(), CreatedBy: "alice@keymail.dev"}
		if err := provision.CreateRecord(ctx, fx.rel, rec); err != nil {
			t.Fatal(err)
		}
	}
	return &teamWorld{fx: fx, team: teamToken(t, fx.st, OpsAccountID, "alta-titogo", "titogo", "alta"), member: member}
}

func (w *teamWorld) url(path string) string {
	return w.fx.ts.URL + "/api/cli/apps/bab/titogo" + path
}

// sameAs404 asserts a team request answers the byte-identical http.NotFound.
func (w *teamWorld) notFound(t *testing.T, what, method, path, body string) {
	t.Helper()
	status, h, out := rawReq(t, method, w.url(path), w.team, body)
	assertNotFound(t, what, canonicalNotFound(t), status, h, out)
}

func (w *teamWorld) lastDetail(t *testing.T, action string) string {
	t.Helper()
	events, err := w.fx.st.Events(OpsAccountID, "titogo", 50)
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

// TestTeamInstanceDoors is §8.7 and §8.9 for the instance family: the list
// is filtered before its counts, the in-scope instance answers, every
// out-of-scope one and the default-bundle one answer the unknown target's
// bytes, and the PATCH fields are §4's (§8.10).
func TestTeamInstanceDoors(t *testing.T) {
	w := newTeamWorld(t, "code-team-instances")
	status, out := getJSON(t, w.url("/instances"), w.team)
	if status != http.StatusOK {
		t.Fatalf("list = %d %v", status, out)
	}
	rows, _ := out["instances"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["host"] != "mine.go.tito.io" {
		t.Fatalf("team list = %v, want mine.go.tito.io alone", rows)
	}
	if total, _ := out["total"].(float64); total != 1 {
		t.Errorf("total = %v, want 1: counted after the filter", out["total"])
	}
	counts, _ := out["counts"].(map[string]any)
	n := 0.0
	for _, c := range counts {
		n += c.(float64)
	}
	if n != 1 {
		t.Errorf("counts = %v, want them to sum to the one in-scope row", counts)
	}
	// The member still sees all five.
	if _, all := getJSON(t, w.url("/instances"), w.member); len(all["instances"].([]any)) != 5 {
		t.Fatalf("member list = %v, want five rows", all["instances"])
	}
	if status, out := getJSON(t, w.url("/instances/mine.go.tito.io"), w.team); status != http.StatusOK || out["host"] != "mine.go.tito.io" {
		t.Fatalf("GET mine = %d %v", status, out)
	}
	for _, host := range []string{"theirs", "plain", "def", "jammed", "nope"} {
		w.notFound(t, "GET "+host, http.MethodGet, "/instances/"+host+".go.tito.io", "")
		w.notFound(t, "PATCH "+host, http.MethodPatch, "/instances/"+host+".go.tito.io", `{"probe":{"path":"/up"}}`)
		w.notFound(t, "DELETE "+host, http.MethodDelete, "/instances/"+host+".go.tito.io", "")
		w.notFound(t, "retry "+host, http.MethodPost, "/instances/"+host+".go.tito.io/retry", `{}`)
	}
	// PATCH fields (§4): environment to "" or to an environment the scope
	// does not own is the not-found; addrs and steering are refused on
	// shape; probe, gate, rate_limit and assets land, audited with the
	// scope.
	for _, body := range []string{`{"environment":""}`, `{"environment":"plain"}`, `{"environment":"other"}`, `{"environment":"nope"}`} {
		w.notFound(t, "PATCH mine "+body, http.MethodPatch, "/instances/mine.go.tito.io", body)
	}
	for _, body := range []string{`{"addrs":["10.0.0.1:8090"]}`, `{"steering":"latency"}`} {
		if status, _, out := rawReq(t, http.MethodPatch, w.url("/instances/mine.go.tito.io"), w.team, body); status != http.StatusBadRequest || !strings.Contains(out, "a team credential") {
			t.Errorf("PATCH mine %s = %d %s, want the team's 400", body, status, out)
		}
	}
	if status, _, out := rawReq(t, http.MethodPatch, w.url("/instances/mine.go.tito.io"), w.team, `{"probe":{"path":"/up"},"gate":"s3cret-pass","assets":"off"}`); status != http.StatusOK {
		t.Fatalf("PATCH mine probe = %d %s", status, out)
	}
	if d := w.lastDetail(t, "instance-update"); !strings.HasSuffix(d, " role=team scope=alta") {
		t.Errorf("update audit = %q, want the team suffix", d)
	}
	// A second owned environment of the same scope is a legal rebind.
	if _, err := appconfig.ApplyEnvironmentOwned(context.Background(), w.fx.rel, "bab", "titogo", "team-2", "alta",
		map[string]appconfig.Var{"X": {Kind: "env", Value: "1"}}, nil); err != nil {
		t.Fatal(err)
	}
	if status, _, out := rawReq(t, http.MethodPatch, w.url("/instances/mine.go.tito.io"), w.team, `{"environment":"team-2"}`); status != http.StatusOK {
		t.Fatalf("PATCH mine into team-2 = %d %s", status, out)
	}
	// DELETE in scope: gone, and audited with the scope.
	if status, _, out := rawReq(t, http.MethodDelete, w.url("/instances/mine.go.tito.io"), w.team, ""); status != http.StatusOK {
		t.Fatalf("DELETE mine = %d %s", status, out)
	}
	if d := w.lastDetail(t, "instance-delete"); !strings.HasSuffix(d, " role=team scope=alta") {
		t.Errorf("delete audit = %q, want the team suffix", d)
	}
	w.notFound(t, "DELETE mine again", http.MethodDelete, "/instances/mine.go.tito.io", "")
	// The others are untouched.
	for _, host := range []string{"theirs", "plain", "def", "jammed"} {
		if _, err := provision.GetRecord(context.Background(), w.fx.rel, "bab", "titogo", host+".go.tito.io"); err != nil {
			t.Errorf("%s: %v", host, err)
		}
	}
}

// TestTeamCreateDoor: a team creates socket-backed instances in its own
// environments only (§4, §8.7, §8.10), and the record it mints is in scope.
func TestTeamCreateDoor(t *testing.T) {
	w := newTeamWorld(t, "code-team-create")
	for _, body := range []string{
		`{"host":"a.go.tito.io","region":"ie"}`,
		`{"host":"a.go.tito.io","region":"ie","environment":""}`,
		`{"host":"a.go.tito.io","region":"ie","environment":"plain"}`,
		`{"host":"a.go.tito.io","region":"ie","environment":"other"}`,
		`{"host":"a.go.tito.io","region":"ie","environment":"nope"}`,
	} {
		w.notFound(t, "create "+body, http.MethodPost, "/instances", body)
	}
	for _, body := range []string{
		`{"host":"a.go.tito.io","region":"ie","environment":"team","kind":"static"}`,
		`{"host":"a.go.tito.io","region":"ie","environment":"team","addrs":["10.0.0.1:8090"]}`,
		`{"host":"a.go.tito.io","region":"ie","environment":"team","kind":"service","addrs":["10.0.0.1:8090"]}`,
		`{"host":"a.go.tito.io","region":"ie","environment":"team","role":"replica"}`,
		`{"host":"a.go.tito.io","region":"ie","environment":"team","from":{"host":"mine.go.tito.io"}}`,
	} {
		if status, _, out := rawReq(t, http.MethodPost, w.url("/instances"), w.team, body); status != http.StatusBadRequest || !strings.Contains(out, "a team credential") {
			t.Errorf("create %s = %d %s, want the team's 400", body, status, out)
		}
	}
	status, _, out := rawReq(t, http.MethodPost, w.url("/instances"), w.team, `{"host":"a.go.tito.io","region":"ie","environment":"team"}`)
	if status != http.StatusCreated {
		t.Fatalf("create in the owned environment = %d %s", status, out)
	}
	if d := w.lastDetail(t, "instance-create"); !strings.HasSuffix(d, " role=team scope=alta") {
		t.Errorf("create audit = %q, want the team suffix", d)
	}
	if status, out := getJSON(t, w.url("/instances/a.go.tito.io"), w.team); status != http.StatusOK || out["environment"] != "team" {
		t.Fatalf("GET the new instance = %d %v", status, out)
	}
	if _, err := provision.GetRecord(context.Background(), w.fx.rel, "bab", "titogo", "a.go.tito.io"); err != nil {
		t.Fatal(err)
	}
}

// TestTeamConfigDoors is §8.7 and §8.8 for config: no default bundle, only
// owned environments listed, every out-of-scope environment the unknown
// one's bytes, a write into the scope's own bundle, and exec_delivery
// refused.
func TestTeamConfigDoors(t *testing.T) {
	w := newTeamWorld(t, "code-team-config")
	w.notFound(t, "GET default bundle", http.MethodGet, "/config", "")
	for _, env := range []string{"plain", "other", "nope", "jam"} {
		w.notFound(t, "GET "+env, http.MethodGet, "/config?environment="+env, "")
	}
	status, out := getJSON(t, w.url("/config?environment=team"), w.team)
	if status != http.StatusOK {
		t.Fatalf("GET team = %d %v", status, out)
	}
	vars := varsByKey(t, out)
	if _, ok := vars["OWNER_CANARY"]; ok || vars["TEAM_ONLY"] == nil {
		t.Fatalf("team vars = %v, want the owned bundle alone", out["vars"])
	}
	if envs, _ := out["environments"].([]any); len(envs) != 1 || envs[0] != "team" {
		t.Fatalf("environments = %v, want [team]: the scope's own, no other name", out["environments"])
	}
	if _, ok := out["secrets_pubkey"]; !ok && w.fx.srv.cfg.SecretsPub != "" {
		t.Error("secrets_pubkey missing for an owned environment")
	}
	// The member's own GET still lists everything.
	if _, all := getJSON(t, w.url("/config"), w.member); len(all["environments"].([]any)) != 3 {
		t.Fatalf("member environments = %v, want three", all["environments"])
	}
	set := map[string]any{"set": map[string]any{"K": map[string]any{"kind": "env", "value": "v"}}}
	for _, env := range []string{"", "plain", "other", "jam"} {
		body := map[string]any{"environment": env}
		for k, v := range set {
			body[k] = v
		}
		raw, _ := json.Marshal(body)
		w.notFound(t, "PUT "+env, http.MethodPut, "/config", string(raw))
	}
	status, _, out2 := rawReq(t, http.MethodPut, w.url("/config"), w.team, `{"environment":"team","exec_delivery":"file"}`)
	if status != http.StatusBadRequest || !strings.Contains(out2, "exec_delivery") {
		t.Errorf("PUT exec_delivery = %d %s, want the team's 400", status, out2)
	}
	status, res := putJSON(t, w.url("/config"), map[string]any{"environment": "team", "set": set["set"], "unset": []string{"TEAM_ONLY"}}, w.team)
	if status != http.StatusOK || res["removed"] != 1.0 {
		t.Fatalf("PUT team = %d %v", status, res)
	}
	if d := w.lastDetail(t, "config"); !strings.HasSuffix(d, " role=team scope=alta") {
		t.Errorf("config audit = %q, want the team suffix", d)
	}
	m, _, _, err := appconfig.GetEnvironment(context.Background(), w.fx.rel, "bab", "titogo", "team")
	if err != nil || m.OwnerScope != "alta" || m.Schema != 2 || m.Vars["K"].Value != "v" {
		t.Fatalf("after PUT: %+v, %v", m, err)
	}
	if _, ok := m.Vars["TEAM_ONLY"]; ok {
		t.Error("unset did not land")
	}
	// Nothing landed anywhere else.
	def, _ := storedManifest(t, w.fx, "titogo")
	if _, ok := def.Vars["K"]; ok {
		t.Error("a team write reached the default bundle")
	}
}

// TestTeamCaptureRules is §8.6: a team's PUT /config cannot take a name a
// record references (bound but never created included) or a bundle holds,
// and two scopes racing to create one name leave exactly one owner.
func TestTeamCaptureRules(t *testing.T) {
	w := newTeamWorld(t, "code-team-capture")
	set := `"set":{"K":{"kind":"env","value":"v"}}`
	// jam is referenced by jammed.go.tito.io and was never created.
	w.notFound(t, "capture a referenced name", http.MethodPut, "/config", `{"environment":"jam",`+set+`}`)
	if _, _, found, _ := appconfig.GetEnvironment(context.Background(), w.fx.rel, "bab", "titogo", "jam"); found {
		t.Fatal("the referenced name was created")
	}
	// plain is a bundle another writer holds.
	w.notFound(t, "capture a held name", http.MethodPut, "/config", `{"environment":"plain",`+set+`}`)
	// A fresh name is the scope's.
	if status, _, out := rawReq(t, http.MethodPut, w.url("/config"), w.team, `{"environment":"fresh",`+set+`}`); status != http.StatusOK {
		t.Fatalf("create fresh = %d %s", status, out)
	}
	m, _, _, err := appconfig.GetEnvironment(context.Background(), w.fx.rel, "bab", "titogo", "fresh")
	if err != nil || m.OwnerScope != "alta" {
		t.Fatalf("fresh = %+v, %v", m, err)
	}
	// Two scopes racing: exactly one wins, under the record lock and the
	// conditional create.
	beta := teamToken(t, w.fx.st, OpsAccountID, "beta-titogo", "titogo", "beta")
	var wg sync.WaitGroup
	wins := make(chan string, 20)
	for i := 0; i < 10; i++ {
		for _, c := range []struct{ tok, scope string }{{w.team, "alta"}, {beta, "beta"}} {
			wg.Add(1)
			go func(tok, scope string) {
				defer wg.Done()
				if status, _, _ := rawReq(t, http.MethodPut, w.url("/config"), tok, `{"environment":"raced",`+set+`}`); status == http.StatusOK {
					wins <- scope
				}
			}(c.tok, c.scope)
		}
	}
	wg.Wait()
	close(wins)
	winners := map[string]bool{}
	for scope := range wins {
		winners[scope] = true
	}
	if len(winners) != 1 {
		t.Fatalf("scopes that wrote raced: %v, want exactly one", winners)
	}
	m, _, _, err = appconfig.GetEnvironment(context.Background(), w.fx.rel, "bab", "titogo", "raced")
	if err != nil || !winners[m.OwnerScope] {
		t.Fatalf("raced = %+v, %v; winners %v", m, err, winners)
	}
}

// TestPersonBindsIntoAnOwnedEnvironmentExplicitly is §8.6's person half: a
// member's create or rebind into an owned environment is refused without
// the owner's scope and lands with it, a private-storage derived name
// included.
func TestPersonBindsIntoAnOwnedEnvironmentExplicitly(t *testing.T) {
	w := newTeamWorld(t, "code-team-person-scope")
	status, _, out := rawReq(t, http.MethodPost, w.url("/instances"), w.member, `{"host":"p.go.tito.io","region":"ie","environment":"team"}`)
	if status != http.StatusConflict || !strings.Contains(out, "owned by team scope alta") || !strings.Contains(out, "--scope alta") {
		t.Fatalf("member create into an owned environment = %d %s, want the explicit-scope refusal", status, out)
	}
	if status, _, out := rawReq(t, http.MethodPost, w.url("/instances"), w.member, `{"host":"p.go.tito.io","region":"ie","environment":"team","scope":"beta"}`); status != http.StatusConflict {
		t.Fatalf("member create with the wrong scope = %d %s", status, out)
	}
	if status, _, out := rawReq(t, http.MethodPost, w.url("/instances"), w.member, `{"host":"p.go.tito.io","region":"ie","environment":"team","scope":"alta"}`); status != http.StatusCreated {
		t.Fatalf("member create with the scope = %d %s", status, out)
	}
	// Rebind: def is on the default bundle; moving it into team is explicit.
	if status, _, out := rawReq(t, http.MethodPatch, w.url("/instances/def.go.tito.io"), w.member, `{"environment":"team"}`); status != http.StatusConflict {
		t.Fatalf("member rebind into an owned environment = %d %s, want 409", status, out)
	}
	if status, _, out := rawReq(t, http.MethodPatch, w.url("/instances/def.go.tito.io"), w.member, `{"environment":"team","scope":"alta"}`); status != http.StatusOK {
		t.Fatalf("member rebind with the scope = %d %s", status, out)
	}
	// Rebinding OUT of scope needs no scope: it takes the instance away
	// from the team, which is the owner's to do.
	if status, _, out := rawReq(t, http.MethodPatch, w.url("/instances/def.go.tito.io"), w.member, `{"environment":""}`); status != http.StatusOK {
		t.Fatalf("member rebind out = %d %s", status, out)
	}
	// An unowned environment binds as it always did.
	if status, _, out := rawReq(t, http.MethodPatch, w.url("/instances/def.go.tito.io"), w.member, `{"environment":"plain"}`); status != http.StatusOK {
		t.Fatalf("member rebind into an unowned environment = %d %s", status, out)
	}
	// The private-storage policy derives the environment from the host's
	// label: a host whose label is an owned environment's name meets the
	// same rule, before any store is minted.
	m := titoManifest()
	m.PrivateStorage = true
	enableInstances(t, w.fx, "titogo", m)
	status, _, out = rawReq(t, http.MethodPost, w.url("/instances"), w.member, `{"host":"team.go.tito.io","region":"ie"}`)
	if status != http.StatusConflict || !strings.Contains(out, "owned by team scope alta") {
		t.Fatalf("derived name on an owned environment = %d %s, want the explicit-scope refusal", status, out)
	}
	if _, err := provision.GetRecord(context.Background(), w.fx.rel, "bab", "titogo", "team.go.tito.io"); err == nil {
		t.Fatal("the refused create wrote a record")
	}
}

// TestTeamRestartScopeDoor is §8.7 and §8.8 for the narrowed restart: an
// out-of-scope host or environment, and the whole app, answer the unknown
// target's bytes, and the dry run of an in-scope selector lists in-scope
// routes only.
func TestTeamRestartScopeDoor(t *testing.T) {
	w := newTeamWorld(t, "code-team-restart")
	reg, err := registry.Open(w.fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	for _, rt := range []registry.Route{
		{Host: "mine.go.tito.io", Kind: "instance", Status: "ready", App: "titogo", Account: "bab", Addr: "127.0.0.1:9001", Environment: "team"},
		{Host: "mine2.go.tito.io", Kind: "instance", Status: "ready", App: "titogo", Account: "bab", Addr: "127.0.0.1:9002", Environment: "team"},
		{Host: "theirs.go.tito.io", Kind: "instance", Status: "ready", App: "titogo", Account: "bab", Addr: "127.0.0.1:9003", Environment: "other"},
		{Host: "def.go.tito.io", Kind: "instance", Status: "ready", App: "titogo", Account: "bab", Addr: "127.0.0.1:9004"},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	for _, body := range []string{`{"host":"theirs.go.tito.io"}`, `{"host":"def.go.tito.io"}`, `{"host":"nope.go.tito.io"}`,
		`{"environment":"other"}`, `{"environment":"plain"}`, `{"environment":""}`, `{}`, `{"dry_run":true}`} {
		w.notFound(t, "restart "+body, http.MethodPost, "/restart/scope", body)
	}
	// mine2 has a route but no record: not in scope either (the record is
	// what carries the binding), and the dry run of the environment names
	// only routes whose environment the scope owns.
	status, out := postJSON(t, w.url("/restart/scope"), map[string]any{"environment": "team", "dry_run": true}, w.team)
	if status != http.StatusOK {
		t.Fatalf("dry run = %d %v", status, out)
	}
	routes, _ := out["routes"].([]any)
	var hosts []string
	for _, r := range routes {
		hosts = append(hosts, r.(map[string]any)["host"].(string))
	}
	sort.Strings(hosts)
	if strings.Join(hosts, ",") != "mine.go.tito.io,mine2.go.tito.io" {
		t.Fatalf("dry run routes = %v, want the team environment's routes only", hosts)
	}
	for _, h := range hosts {
		for _, outOf := range []string{"theirs", "def"} {
			if strings.Contains(h, outOf) {
				t.Errorf("dry run named an out-of-scope route %s", h)
			}
		}
	}
	status, out = postJSON(t, w.url("/restart/scope"), map[string]any{"host": "mine.go.tito.io"}, w.team)
	if status != http.StatusOK || out["requested"] != true {
		t.Fatalf("restart mine = %d %v", status, out)
	}
	if d := w.lastDetail(t, "restart"); !strings.HasSuffix(d, " role=team scope=alta") {
		t.Errorf("restart audit = %q, want the team suffix", d)
	}
}

// TestTeamDomainDoors is §8.7 and §8.9 for hostnames: attach only to an
// in-scope route, the list and the per-host read show in-scope claims
// alone, a hostname held for an out-of-scope route is taken, and a claim
// with Route "" is out of scope at every door.
func TestTeamDomainDoors(t *testing.T) {
	w := newTeamWorld(t, "code-team-domains")
	ownerMintsServices(t, w.fx)
	ctx := context.Background()
	// A member's claims: one on theirs, one first-route claim (Route "").
	owner := cliToken(t, w.fx, "paul@keymail.dev", "code-team-domains-owner") // attach is owner-only (H4-M7)
	attachDomain(t, w.fx, owner, "theirs.example.com", "theirs.go.tito.io")
	if _, _, err := domains.AttachClaim(ctx, w.fx.rel, domains.Claim{Host: "first.example.com", Account: "bab", App: "titogo"}); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{
		attachBody("t.example.com", ""),
		attachBody("t.example.com", "theirs.go.tito.io"),
		attachBody("t.example.com", "def.go.tito.io"),
		attachBody("t.example.com", "nope.go.tito.io"),
	} {
		w.notFound(t, "attach "+body, http.MethodPost, "/domains", body)
	}
	for _, body := range []string{
		`{"host":"t.example.com","route":"mine.go.tito.io","wildcard":true}`,
		`{"host":"t.example.com","route":"mine.go.tito.io","catchall":true}`,
		`{"host":"t.example.com","route":"mine.go.tito.io","platform":true}`,
		`{"host":"t.example.com","route":"mine.go.tito.io","kind":"static"}`,
		`{"host":"*.example.com","route":"mine.go.tito.io"}`,
	} {
		if status, _, out := rawReq(t, http.MethodPost, w.url("/domains"), w.team, body); status != http.StatusBadRequest || !strings.Contains(out, "a team credential") {
			t.Errorf("attach %s = %d %s, want the team's 400", body, status, out)
		}
	}
	// A hostname this app holds for an out-of-scope route is taken: the
	// same bytes as a stranger's hostname.
	if status, _, out := rawReq(t, http.MethodPost, w.url("/domains"), w.team, attachBody("theirs.example.com", "mine.go.tito.io")); status != http.StatusConflict || !strings.Contains(out, hostUnavailableMsg) {
		t.Errorf("attach over an out-of-scope claim = %d %s, want 409 %q", status, out, hostUnavailableMsg)
	}
	if c := claimOf(t, w.fx, "theirs.example.com"); c.Route != "theirs.go.tito.io" {
		t.Fatalf("the out-of-scope claim was repointed: %+v", c)
	}
	got := attachDomain(t, w.fx, w.team, "mine.example.com", "mine.go.tito.io")
	if !got.Created || got.Route != "mine.go.tito.io" {
		t.Fatalf("attach = %+v", got)
	}
	if d := w.lastDetail(t, "domain-attach"); !strings.HasSuffix(d, " role=team scope=alta") {
		t.Errorf("attach audit = %q, want the team suffix", d)
	}
	status, out := getJSON(t, w.url("/domains"), w.team)
	if status != http.StatusOK {
		t.Fatalf("list = %d %v", status, out)
	}
	rows, _ := out["domains"].([]any)
	if len(rows) != 1 || rows[0].(map[string]any)["host"] != "mine.example.com" {
		t.Fatalf("team domains = %v, want mine.example.com alone", rows)
	}
	if status, out := getJSON(t, w.url("/domains/mine.example.com"), w.team); status != http.StatusOK {
		t.Fatalf("GET mine.example.com = %d %v", status, out)
	}
	unknownStatus, _, unknown := rawReq(t, http.MethodGet, w.url("/domains/nope.example.com"), w.team, "")
	if unknownStatus != http.StatusNotFound {
		t.Fatalf("GET an unknown hostname = %d %s", unknownStatus, unknown)
	}
	for _, host := range []string{"theirs.example.com", "first.example.com"} {
		if status, _, out := rawReq(t, http.MethodGet, w.url("/domains/"+host), w.team, ""); status != unknownStatus || out != unknown {
			t.Errorf("GET %s = %d %s, want the unknown hostname's %d %s", host, status, out, unknownStatus, unknown)
		}
		if status, _, out := rawReq(t, http.MethodDelete, w.url("/domains/"+host), w.team, ""); status != unknownStatus || out != unknown {
			t.Errorf("DELETE %s = %d %s, want the unknown hostname's %d %s", host, status, out, unknownStatus, unknown)
		}
		claimOf(t, w.fx, host)
	}
	if status, _, out := rawReq(t, http.MethodDelete, w.url("/domains/mine.example.com"), w.team, ""); status != http.StatusOK {
		t.Fatalf("DELETE mine.example.com = %d %s", status, out)
	}
	claimAbsent(t, w.fx, "mine.example.com")
	if d := w.lastDetail(t, "domain-detach"); !strings.HasSuffix(d, " role=team scope=alta") {
		t.Errorf("detach audit = %q, want the team suffix", d)
	}
	// The first-route record survives every door: the alias door cannot
	// retire a record.
	claimOf(t, w.fx, "first.example.com")
}

// TestTeamFloorBarrier is §8.5 and §8.15: a create into an owned
// environment, by the team or by a person with the scope, is refused while
// any fresh box of the placement is below the floor, names no release or
// an unparseable one; a stale box does not count; unreadable evidence is
// 503; and a rebind is refused naming the box hosting the instance even
// when the placement's candidates are at the floor.
func TestTeamFloorBarrier(t *testing.T) {
	w := newTeamWorld(t, "code-team-floor")
	ctx := context.Background()
	now := time.Now()
	floor := "v" + release.TeamEnvironmentFloor.String()
	write := func(label, rel string, at time.Time) {
		t.Helper()
		writeFleetBoxOn(t, w.fx, "", label, "ie", true, at, rel)
	}
	create := func(tok, body string) (int, string) {
		t.Helper()
		status, _, out := rawReq(t, http.MethodPost, w.url("/instances"), tok, body)
		return status, out
	}
	teamBody := `{"host":"f.go.tito.io","region":"ie","environment":"team"}`
	personBody := `{"host":"f.go.tito.io","region":"ie","environment":"team","scope":"alta"}`
	write("pi-1", floor, now)
	write("pi-2", "v9.0.0", now)
	for _, rel := range []string{"v0.28.30", "v0.29.9", "", "deadbeef", "dev"} {
		write("pi-3", rel, now)
		want := fmt.Sprintf(teamRegionBelowFloorMsg, "ie", release.TeamEnvironmentFloor, "pi-3", rel, "ie", release.TeamEnvironmentFloor)
		if rel == "" {
			want = fmt.Sprintf(teamRegionBelowFloorMsg, "ie", release.TeamEnvironmentFloor, "pi-3", teamFloorNoReleaseWord, "ie", release.TeamEnvironmentFloor)
		}
		for _, c := range []struct{ who, tok, body string }{{"team", w.team, teamBody}, {"person", w.member, personBody}} {
			status, out := create(c.tok, c.body)
			if status != http.StatusConflict || !strings.Contains(out, want) {
				t.Errorf("%s create with pi-3 on %q = %d %s, want 409 %q", c.who, rel, status, out, want)
			}
		}
	}
	// The default bundle and an unowned environment never meet the floor.
	if status, out := create(w.member, `{"host":"u.go.tito.io","region":"ie","environment":"plain"}`); status != http.StatusCreated {
		t.Fatalf("create into an unowned environment with an old box = %d %s", status, out)
	}
	// A stale old box is not a candidate.
	write("pi-3", "v0.28.30", now.Add(-2*time.Hour))
	if status, out := create(w.team, teamBody); status != http.StatusCreated {
		t.Fatalf("create with a stale old box = %d %s", status, out)
	}
	// The hosting box (§8.15): f.go.tito.io is served by annie, below the
	// floor, while the placement's fresh candidates are above it.
	if _, err := w.fx.rel.Put(ctx, edgesfile.Key("annie"),
		[]byte(`{"v":1,"box":"annie","eip":"198.51.100.9","region":"ie","hosts":{"f.go.tito.io":{"role":"home"}}}`), ""); err != nil {
		t.Fatal(err)
	}
	write("annie", "v0.29.0", now)
	if _, err := appconfig.ApplyEnvironmentOwned(ctx, w.fx.rel, "bab", "titogo", "team-2", "alta",
		map[string]appconfig.Var{"X": {Kind: "env", Value: "1"}}, nil); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf(teamHostBelowFloorMsg, "f.go.tito.io", "annie", release.TeamEnvironmentFloor, "v0.29.0", release.TeamEnvironmentFloor, "f.go.tito.io")
	status, _, out := rawReq(t, http.MethodPatch, w.url("/instances/f.go.tito.io"), w.team, `{"environment":"team-2"}`)
	if status != http.StatusConflict || !strings.Contains(out, want) {
		t.Errorf("rebind with the hosting box below the floor = %d %s, want 409 %q", status, out, want)
	}
	write("annie", floor, now)
	if status, _, out := rawReq(t, http.MethodPatch, w.url("/instances/f.go.tito.io"), w.team, `{"environment":"team-2"}`); status != http.StatusOK {
		t.Errorf("rebind with every box at the floor = %d %s", status, out)
	}
	// Unreadable evidence: a heartbeat that does not parse is incomplete
	// evidence, neither at nor below the floor.
	if _, err := w.fx.rel.Put(ctx, "status/boxes/broken.json", []byte("{"), ""); err != nil {
		t.Fatal(err)
	}
	if status, out := create(w.team, `{"host":"g.go.tito.io","region":"ie","environment":"team"}`); status != http.StatusServiceUnavailable || !strings.Contains(out, teamFloorUnreadableMsg) {
		t.Errorf("create with unreadable evidence = %d %s, want 503", status, out)
	}
	_ = status
}

// TestTeamPlatformManagedKeysRefused is §8.20: a team's PUT /config cannot
// set or unset a key the delivery walks own, computed from the app's mail
// and store records (the prefixes are the member's), nor the three fixed
// names. The mail record's keys include the submit transport's From
// (<stem>_MAIL_FROM), and the fixed names CARLOS_MAIL, which the box
// composes at every spawn (mail submission follow-ups).
func TestTeamPlatformManagedKeysRefused(t *testing.T) {
	w := newTeamWorld(t, "code-team-managed")
	ctx := context.Background()
	if _, err := mail.Declare(ctx, w.fx.rel, "bab", "titogo", "TITO_SMTP", "noreply@x.com", "owner", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := objstore.PutIn(ctx, w.fx.rel, "bab", "titogo", "", &objstore.Record{Declared: &objstore.Declared{EnvPrefix: "TITO_S3", At: time.Now(), By: "m"}}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := objstore.PutIn(ctx, w.fx.rel, "bab", "titogo", "team", &objstore.Record{Declared: &objstore.Declared{EnvPrefix: "TEAM_S3", At: time.Now(), By: "m"}}, ""); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"TITO_SMTP_PASS", "TITO_SMTP_HOST", "TITO_SMTP_FROM", MailEventsKeyEnv, relayVar,
		"TITO_MAIL_FROM", "CARLOS_MAIL",
		"TITO_S3_ACCESS_KEY", "TITO_S3_SCAN_CALLBACK_SECRET", "TEAM_S3_BUCKET", "TEAM_S3_SCAN_CALLBACK_SECRET"} {
		set := fmt.Sprintf(`{"environment":"team","set":{%q:{"kind":"env","value":"x"}}}`, k)
		if status, _, out := rawReq(t, http.MethodPut, w.url("/config"), w.team, set); status != http.StatusBadRequest || !strings.Contains(out, k) {
			t.Errorf("set %s = %d %s, want the platform-managed 400 naming it", k, status, out)
		}
		unset := fmt.Sprintf(`{"environment":"team","unset":[%q]}`, k)
		if status, _, out := rawReq(t, http.MethodPut, w.url("/config"), w.team, unset); status != http.StatusBadRequest || !strings.Contains(out, k) {
			t.Errorf("unset %s = %d %s, want the platform-managed 400 naming it", k, status, out)
		}
	}
	// A key with the prefix's shape but not one of the five is the
	// team's own, and so is a From named with the _SMTP kept: the submit
	// transport's From is mail.MailFromName's, the stem plus _MAIL_FROM.
	for _, k := range []string{"TITO_SMTP_REPLY_TO", "TITO_SMTP_MAIL_FROM"} {
		set := fmt.Sprintf(`{"environment":"team","set":{%q:{"kind":"env","value":"x"}}}`, k)
		if status, _, out := rawReq(t, http.MethodPut, w.url("/config"), w.team, set); status != http.StatusOK {
			t.Errorf("set a team's own key %s = %d %s", k, status, out)
		}
	}
	// A person is not bound by this: the walks overwrite what they own.
	if status, _, out := rawReq(t, http.MethodPut, w.url("/config"), w.member, `{"environment":"plain","set":{"TITO_SMTP_PASS":{"kind":"env","value":"x"}}}`); status != http.StatusOK {
		t.Errorf("member set = %d %s", status, out)
	}
}

// TestCanaryTwinNamesNoEnvironment is §8.16: the browser's canary door
// (handleNewCanary) binds no environment, so the person-side scope rule
// has no second door there; `carlos canary` binds through POST /instances
// and PATCH, which carry it (TestPersonBindsIntoAnOwnedEnvironmentExplicitly).
// Pinned by reading the handler: it never names an "environment" field.
func TestCanaryTwinNamesNoEnvironment(t *testing.T) {
	src := scanCLISource(t)
	fd, ok := src.funcs["handleNewCanary"]
	if !ok {
		t.Fatal("handleNewCanary not found")
	}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING && strings.Contains(strings.ToLower(lit.Value), "environment") {
			t.Errorf("handleNewCanary names %s at %s: a browser canary that binds an environment needs the owned-name refusal of POST /instances", lit.Value, src.fset.Position(lit.Pos()))
		}
		return true
	})
	// And the browser form with an environment field smuggled in creates
	// no record and binds nothing.
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)
	if _, err := appconfig.ApplyEnvironmentOwned(context.Background(), fx.rel, fx.sqid, "kass", "team", "alta",
		map[string]appconfig.Var{"X": {Kind: "env", Value: "1"}}, nil); err != nil {
		t.Fatal(err)
	}
	postForm(t, c, fx.u("/apps/kass/canary"), url.Values{"csrf": {csrf}, "name": {"twin"}, "version": {"v1"}, "environment": {"team"}})
	recs, _, err := provision.ListRecords(context.Background(), fx.rel, fx.sqid, "kass", 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range recs {
		if rec.Environment == "team" {
			t.Errorf("the browser canary bound %s into the owned environment", rec.Host)
		}
	}
}

// TestOwnedBindingIsRecheckedUnderTheLock is the whole-branch review's
// P2-1: the door's ownership check runs before the record write takes the
// app lock, and a team's PUT /config creates a name under that lock, so a
// person's create or rebind into a name that became owned in between is
// refused from under the lock with the door's own words, and lands only
// when the request named the scope.
func TestOwnedBindingIsRecheckedUnderTheLock(t *testing.T) {
	w := newTeamWorld(t, "code-team-lock-race")
	ctx := context.Background()
	race := func(method, path, body, env string) (int, string) {
		t.Helper()
		unlock := w.fx.srv.lockApp("bab", "titogo")
		type answer struct {
			status int
			out    string
		}
		done := make(chan answer, 1)
		go func() {
			status, _, out := rawReq(t, method, w.url(path), w.member, body)
			done <- answer{status, out}
		}()
		// The request has passed the door's check and is waiting on the
		// lock; now the name becomes owned.
		time.Sleep(400 * time.Millisecond)
		if _, err := appconfig.ApplyEnvironmentOwned(ctx, w.fx.rel, "bab", "titogo", env, "alta",
			map[string]appconfig.Var{"X": {Kind: "env", Value: "1"}}, nil); err != nil {
			t.Fatal(err)
		}
		unlock()
		a := <-done
		return a.status, a.out
	}
	status, out := race(http.MethodPost, "/instances", `{"host":"r.go.tito.io","region":"ie","environment":"fresh"}`, "fresh")
	if status != http.StatusConflict || !strings.Contains(out, ownedBindingMsg("fresh", "alta", "r.go.tito.io")) {
		t.Fatalf("create racing an owned create = %d %s, want 409 with the door's words", status, out)
	}
	if _, err := provision.GetRecord(ctx, w.fx.rel, "bab", "titogo", "r.go.tito.io"); err == nil {
		t.Fatal("the raced create wrote a record bound to the now-owned environment")
	}
	status, out = race(http.MethodPatch, "/instances/def.go.tito.io", `{"environment":"fresh2"}`, "fresh2")
	if status != http.StatusConflict || !strings.Contains(out, ownedBindingMsg("fresh2", "alta", "def.go.tito.io")) {
		t.Fatalf("rebind racing an owned create = %d %s, want 409 with the door's words", status, out)
	}
	if rec, _ := provision.GetRecord(ctx, w.fx.rel, "bab", "titogo", "def.go.tito.io"); rec.Environment != "" {
		t.Fatalf("the raced rebind landed: %+v", rec)
	}
	// With the scope named, the same race lands: the person's act was
	// explicit.
	status, out = race(http.MethodPatch, "/instances/def.go.tito.io", `{"environment":"fresh3","scope":"alta"}`, "fresh3")
	if status != http.StatusOK {
		t.Fatalf("rebind with the scope racing an owned create = %d %s", status, out)
	}
}
