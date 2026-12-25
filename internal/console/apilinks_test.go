package console

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/billing"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/telemetry"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

// Linked deployments, Task 5 (spec §5.2, §5.3, §6.0, §6.1, §6.7): the link
// doors, linked apps and the linked-app guard.

// linked is one link minted through the whole ceremony on fx.
type linked struct {
	token, id string
}

// mintLink runs the link ceremony for home on fx's account.
func mintLink(t *testing.T, fx *consoleFixture, browser *http.Client, home string) linked {
	t.Helper()
	poll := linkCeremony(t, fx, browser, home, fx.sqid)
	return linked{token: str(t, poll, "token"), id: str(t, poll, "link_id")}
}

// linkDoor sends one request to a link door with bearer token.
func linkDoor(t *testing.T, fx *consoleFixture, method, path, token, body string) (int, string) {
	t.Helper()
	status, _, out := rawReq(t, method, fx.ts.URL+path, token, body)
	return status, out
}

func publish(t *testing.T, fx *consoleFixture, token, app string) (int, map[string]any) {
	t.Helper()
	status, out := linkDoor(t, fx, http.MethodPost, "/api/link/publications", token, `{"app":"`+app+`"}`)
	var m map[string]any
	_ = json.Unmarshal([]byte(out), &m)
	return status, m
}

func linkJSONErr(body string) string {
	var m struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal([]byte(body), &m)
	return m.Error
}

func linkHost(fx *consoleFixture, app string) string {
	return app + "." + fx.sqid + ".apps.example.com"
}

func linkOpsAccount(t *testing.T, fx *consoleFixture) *Account {
	t.Helper()
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil || acct == nil {
		t.Fatal(acct, err)
	}
	return acct
}

func linkForwardHosts(t *testing.T, fx *consoleFixture, linkID string) []string {
	t.Helper()
	rows, err := linkRegistryOf(t, fx).LinkForwards(linkID)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, r := range rows {
		out = append(out, r.Host)
	}
	return out
}

func TestPublishCreatesLinkedAppAndRow(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	l := mintLink(t, fx, signInPaul(t, fx), "shop-home")

	status, out := publish(t, fx, l.token, "shop")
	wantURL := "https://" + linkHost(fx, "shop")
	if status != http.StatusCreated || out["app"] != "shop" || out["url"] != wantURL {
		t.Fatalf("publish = %d %v, want 201 shop at %s", status, out, wantURL)
	}
	acct := linkOpsAccount(t, fx)
	if id, err := fx.st.appLinkID(acct.ID, "shop"); err != nil || id != l.id {
		t.Fatalf("apps row linked_link_id = %q %v, want %s", id, err, l.id)
	}
	if has, _ := fx.st.HasAppIn(acct.ID, "shop"); !has {
		t.Fatal("the linked app is not a live app of the account")
	}
	rows, err := linkRegistryOf(t, fx).LinkForwards(l.id)
	if err != nil || len(rows) != 1 {
		t.Fatalf("LinkForwards = %v %v, want one row", rows, err)
	}
	r := rows[0]
	if r.Host != linkHost(fx, "shop") || r.Region != "link/"+l.id || r.App != "shop" || r.Account != fx.sqid || !r.IsForward() {
		t.Fatalf("forward row = %+v", r)
	}
	// GET /api/link lists it.
	code, body := linkDoor(t, fx, http.MethodGet, "/api/link", l.token, "")
	var got struct {
		LinkID       string `json:"link_id"`
		Account      string `json:"account"`
		Name         string `json:"name"`
		Publications []struct {
			App, URL  string
			CreatedAt time.Time `json:"created_at"`
		} `json:"publications"`
	}
	if err := json.Unmarshal([]byte(body), &got); code != http.StatusOK || err != nil {
		t.Fatalf("GET /api/link = %d %s %v", code, body, err)
	}
	if got.LinkID != l.id || got.Account != fx.sqid || got.Name != "shop-home" || len(got.Publications) != 1 ||
		got.Publications[0].App != "shop" || got.Publications[0].URL != wantURL || got.Publications[0].CreatedAt.IsZero() {
		t.Fatalf("GET /api/link = %+v", got)
	}
}

// TestPublishRefusalWords: the publish door's name refusals are its own
// words, read under carlos link publish, not app create's (which say
// "create the app" or point at carlos deploy --temporary, with em dashes).
func TestPublishRefusalWords(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	l := mintLink(t, fx, signInPaul(t, fx), "shop-home")
	for _, tc := range []struct {
		app    string
		status int
		want   string
	}{
		{"Not A Name!", http.StatusBadRequest, copyLinkPublishInvalidName},
		{"tmp-shop", http.StatusConflict, copyLinkPublishTemporaryReserved},
	} {
		status, body := linkDoor(t, fx, http.MethodPost, "/api/link/publications", l.token, `{"app":"`+tc.app+`"}`)
		if got := linkJSONErr(body); status != tc.status || got != tc.want {
			t.Errorf("publish %q = %d %q; want %d %q", tc.app, status, got, tc.status, tc.want)
		}
	}
	for _, msg := range []string{copyLinkPublishInvalidName, copyLinkPublishTemporaryReserved, copyLinkPublishFailed, copyLinkPublishStoreFailed} {
		if strings.Contains(msg, "\u2014") || strings.Contains(msg, "create the app") {
			t.Errorf("publish refusal %q has an em dash or app create's wording", msg)
		}
	}
}

func TestPublishRefusesTakenName(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	l := mintLink(t, fx, signInPaul(t, fx), "shop-home")
	acct := linkOpsAccount(t, fx)
	if _, err := fx.st.CreateAppIn(acct.ID, "blog", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, app := range []string{"blog", "kass"} {
		status, out := publish(t, fx, l.token, app)
		want := linkCopy(copyLD10, "app", app, "account", acct.Name)
		if status != http.StatusConflict || out["error"] != want {
			t.Fatalf("publish %s = %d %v, want 409 %q", app, status, out, want)
		}
		if id, _ := fx.st.appLinkID(acct.ID, app); id != "" {
			t.Fatalf("%s became linked", app)
		}
	}
	if hosts := linkForwardHosts(t, fx, l.id); len(hosts) != 0 {
		t.Fatalf("forward rows after refused publishes: %v", hosts)
	}
}

func TestPublishRespectsCap(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	l := mintLink(t, fx, signInPaul(t, fx), "shop-home")
	acct := atRunningCap(t, fx, 3)
	status, out := publish(t, fx, l.token, "shop")
	if status != http.StatusConflict || out["code"] != "cap" || out["error"] == nil {
		t.Fatalf("publish at the cap = %d %v, want 409 cap", status, out)
	}
	if has, _ := fx.st.HasAppIn(acct.ID, "shop"); has {
		t.Fatal("published past the cap")
	}
	if hosts := linkForwardHosts(t, fx, l.id); len(hosts) != 0 {
		t.Fatalf("forward rows past the cap: %v", hosts)
	}
	// A publication counts as an app: below the cap it fits, and then the
	// account is at the cap again.
	raiseRunningCap(t, fx, acct, 1)
	if status, out := publish(t, fx, l.token, "shop"); status != http.StatusCreated {
		t.Fatalf("publish below the cap = %d %v", status, out)
	}
	if status, out := publish(t, fx, l.token, "blog"); status != http.StatusConflict || out["code"] != "cap" {
		t.Fatalf("second publish = %d %v, want 409 cap: the first counted", status, out)
	}
}

// orderRegistry records whether the apps row was still there when the
// forward row was deleted.
type orderRegistry struct {
	consoleRegistry
	st          *Store
	acct        int64
	rowAtDelete []bool
}

func (o *orderRegistry) DeleteLinkForward(host, linkID string) (bool, error) {
	has, _ := o.st.HasAppIn(o.acct, strings.SplitN(host, ".", 2)[0])
	o.rowAtDelete = append(o.rowAtDelete, has)
	return o.consoleRegistry.DeleteLinkForward(host, linkID)
}

func TestUnpublishRemovesRowThenApp(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	browser := signInPaul(t, fx)
	l := mintLink(t, fx, browser, "shop-home")
	acct := linkOpsAccount(t, fx)
	order := &orderRegistry{consoleRegistry: linkRegistryOf(t, fx), st: fx.st, acct: acct.ID}
	fx.srv.linkRegistry = func() (consoleRegistry, error) { return order, nil }

	if status, out := publish(t, fx, l.token, "shop"); status != http.StatusCreated {
		t.Fatalf("publish = %d %v", status, out)
	}
	// Name-keyed state a later app of the name must not inherit.
	life, err := fx.st.AppLife(acct.ID, "shop")
	if err != nil || life == nil {
		t.Fatal(life, err)
	}
	if err := fx.st.SetAppStar(acct.ID, "paul@keymail.dev", life.Lifetime, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	if status, body := linkDoor(t, fx, http.MethodDelete, "/api/link/publications/shop", l.token, ""); status != http.StatusNoContent {
		t.Fatalf("unpublish = %d %s", status, body)
	}
	if len(order.rowAtDelete) != 1 || !order.rowAtDelete[0] {
		t.Fatalf("apps row present at the forward delete = %v, want [true]: the forward row goes first", order.rowAtDelete)
	}
	if hosts := linkForwardHosts(t, fx, l.id); len(hosts) != 0 {
		t.Fatalf("forward rows after unpublish: %v", hosts)
	}
	if has, _ := fx.st.HasAppIn(acct.ID, "shop"); has {
		t.Fatal("the apps row outlived unpublish")
	}
	var stars int
	if err := fx.st.db.QueryRow(`SELECT COUNT(*) FROM app_stars WHERE account_id = ?`, acct.ID).Scan(&stars); err != nil || stars != 0 {
		t.Fatalf("stars after unpublish = %d %v, want none", stars, err)
	}
	// A missing row on either side is not an error.
	if status, body := linkDoor(t, fx, http.MethodDelete, "/api/link/publications/shop", l.token, ""); status != http.StatusNoContent {
		t.Fatalf("second unpublish = %d %s", status, body)
	}
	// The name is free again, for a fresh publication.
	if status, out := publish(t, fx, l.token, "shop"); status != http.StatusCreated {
		t.Fatalf("publish again = %d %v", status, out)
	}
}

func TestUnlinkRemovesEverything(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	l := mintLink(t, fx, signInPaul(t, fx), "shop-home")
	acct := linkOpsAccount(t, fx)
	for _, app := range []string{"shop", "blog"} {
		if status, out := publish(t, fx, l.token, app); status != http.StatusCreated {
			t.Fatalf("publish %s = %d %v", app, status, out)
		}
	}
	if status, body := linkDoor(t, fx, http.MethodDelete, "/api/link", l.token, ""); status != http.StatusNoContent {
		t.Fatalf("unlink = %d %s", status, body)
	}
	if hosts := linkForwardHosts(t, fx, l.id); len(hosts) != 0 {
		t.Fatalf("forward rows after unlink: %v", hosts)
	}
	if apps, err := fx.st.LinkedApps(l.id); err != nil || len(apps) != 0 {
		t.Fatalf("linked apps after unlink = %v %v", apps, err)
	}
	for _, app := range []string{"shop", "blog"} {
		if has, _ := fx.st.HasAppIn(acct.ID, app); has {
			t.Fatalf("%s outlived unlink", app)
		}
	}
	if _, ok := fx.st.CLIPrincipal(l.token, time.Now()); ok {
		t.Fatal("the link token still resolves after unlink")
	}
	auth, err := linkRegistryOf(t, fx).LinkChannelAuth()
	if err != nil {
		t.Fatal(err)
	}
	if h, has := auth[registry.LinkChannelName(l.id)]; has {
		t.Fatalf("LinkChannelAuth still holds the link (%s)", h)
	}
	if status, _ := linkDoor(t, fx, http.MethodGet, "/api/link", l.token, ""); status != http.StatusUnauthorized {
		t.Fatalf("GET /api/link after unlink = %d, want 401", status)
	}
}

func TestRotateReplacesHash(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	l := mintLink(t, fx, signInPaul(t, fx), "shop-home")
	status, body := linkDoor(t, fx, http.MethodPost, "/api/link/rotate", l.token, "")
	var out map[string]string
	if err := json.Unmarshal([]byte(body), &out); status != http.StatusOK || err != nil || out["token"] == "" || out["token"] == l.token {
		t.Fatalf("rotate = %d %s", status, body)
	}
	tokenB := out["token"]
	if _, ok := fx.st.CLIPrincipal(l.token, time.Now()); ok {
		t.Fatal("the old token still resolves")
	}
	if status, _ := linkDoor(t, fx, http.MethodGet, "/api/link", l.token, ""); status != http.StatusUnauthorized {
		t.Fatalf("old token at GET /api/link = %d, want 401", status)
	}
	if status, body := linkDoor(t, fx, http.MethodGet, "/api/link", tokenB, ""); status != http.StatusOK {
		t.Fatalf("new token at GET /api/link = %d %s", status, body)
	}
	auth, err := linkRegistryOf(t, fx).LinkChannelAuth()
	if err != nil {
		t.Fatal(err)
	}
	if got := auth[registry.LinkChannelName(l.id)]; got != hashToken(tokenB) || got == hashToken(l.token) {
		t.Fatalf("registry hash = %q, want the new token's", got)
	}
}

// handDialHub registers name with token on the hub at hubURL by hand and
// serves the channel until the hub closes it; done closes then. status is
// the registration's answer.
func handDialHub(t *testing.T, hubURL, hubHost, name, token string) (status int, done chan struct{}) {
	t.Helper()
	u, err := url.Parse(hubURL)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("tcp", u.Host)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	req, err := http.NewRequest(http.MethodGet, "http://"+hubHost+"/register", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "carlos-tunnel/1")
	req.Header.Set("Carlos-Tunnel-Name", name)
	req.Header.Set("Authorization", "Bearer "+token)
	if err := req.Write(conn); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(conn)
	res, err := http.ReadResponse(br, req)
	if err != nil {
		t.Fatal(err)
	}
	done = make(chan struct{})
	if res.StatusCode != http.StatusSwitchingProtocols {
		conn.Close()
		close(done)
		return res.StatusCode, done
	}
	go func() {
		tunnelclient.Serve(&bufConn{Conn: conn, r: io.MultiReader(br, conn)}, http.NotFoundHandler())
		close(done)
	}()
	return res.StatusCode, done
}

type bufConn struct {
	net.Conn
	r io.Reader
}

func (b *bufConn) Read(p []byte) (int, error) { return b.r.Read(p) }

// TestRotateClosesTheLiveConnection: the hash the rotate door's sync writes
// is the one the hub reads, and the hub closes the connection that
// authenticated on the old one (Task 3's SetDynamicAuth). The hub here is
// the edge's own TunnelHub fed from the console's registry, as the edge's
// Reload feeds it.
func TestRotateClosesTheLiveConnection(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	l := mintLink(t, fx, signInPaul(t, fx), "shop-home")
	reg := linkRegistryOf(t, fx)
	hub := edge.NewTunnelHub("tunnel.example.com", nil)
	reload := func() {
		auth, err := reg.LinkChannelAuth()
		if err != nil {
			t.Fatal(err)
		}
		hub.SetDynamicAuth(auth)
	}
	reload()
	hts := httptest.NewServer(hub)
	t.Cleanup(hts.Close)
	name := registry.LinkChannelName(l.id)

	status, done := handDialHub(t, hts.URL, hub.Host(), name, l.token)
	if status != http.StatusSwitchingProtocols {
		t.Fatalf("dial with the link token = %d, want 101", status)
	}
	waitHubState(t, hub, name, "connected")

	code, body := linkDoor(t, fx, http.MethodPost, "/api/link/rotate", l.token, "")
	var out map[string]string
	if err := json.Unmarshal([]byte(body), &out); code != http.StatusOK || err != nil {
		t.Fatalf("rotate = %d %s", code, body)
	}
	reload()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the hub kept the connection on the rotated-away token")
	}
	if status, _ := handDialHub(t, hts.URL, hub.Host(), name, l.token); status != http.StatusUnauthorized {
		t.Fatalf("redial with the old token = %d, want 401", status)
	}
	if status, _ := handDialHub(t, hts.URL, hub.Host(), name, out["token"]); status != http.StatusSwitchingProtocols {
		t.Fatalf("dial with the new token = %d, want 101", status)
	}
}

func waitHubState(t *testing.T, hub *edge.TunnelHub, name, want string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if hub.State(name) == want {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("%s never became %s (is %s)", name, want, hub.State(name))
}

// TestLinkedPolicyCoversEveryAppRoute: every route declaration that names an
// {app}, browser and CLI alike, is classified by linkedAppPolicy's table,
// whichever helper its handler uses; and every entry is a declared route.
// The link's own doors are not app doors: they act only on the link's own
// linked apps and never consult the guard.
func TestLinkedPolicyCoversEveryAppRoute(t *testing.T) {
	declared := map[string]bool{}
	appRoutes := 0
	for _, d := range routeDecls {
		declared[d.Pattern] = true
		if d.Kind == kindLink || !strings.Contains(d.Pattern, "{app}") {
			continue
		}
		appRoutes++
		if _, ok := linkedPolicies[d.Pattern]; !ok {
			t.Errorf("%s names an {app} but linkedAppPolicy does not classify it: add it to linkedPolicies", d.Pattern)
		}
	}
	if appRoutes < 200 {
		t.Fatalf("saw %d {app} routes, want at least 200; is routeDecls being read?", appRoutes)
	}
	for pattern := range linkedPolicies {
		if !declared[pattern] {
			t.Errorf("linkedPolicies classifies %s, which is not a declared route", pattern)
		}
	}
	// Unknown patterns refuse.
	if linkedAppPolicy("GET /a/{sqid}/apps/{app}/brand-new") != linkedRefuse || linkedAppPolicy("") != linkedRefuse {
		t.Error("an unclassified pattern does not refuse")
	}
}

// linkedBodyAppDoors classifies every route without an {app} in its pattern
// whose handler reads an app name from its body, form or query (Fable final
// review, Important 1: the policy table sees only {app} routes, so such a
// door is invisible to it). Each entry says where the linked guard sits, or
// why the door cannot act on a linked app.
var linkedBodyAppDoors = map[string]string{
	// Guarded with linkedRefusalFor.
	"POST /api/cli/accounts/{account}/domains/purchases": "startDomainPurchase refuses a linked app with LD-C12 before any billing; the completion's attachDomain refuses it too",
	"POST /a/{sqid}/domains/buy":                         "startDomainPurchase refuses a linked app with LD-C12 before any billing; the completion's attachDomain refuses it too",
	// Cannot act on a linked app: the app only preselects step 2, whose
	// choices are domainActionApps (no linked app); the purchase door
	// above guards whatever is posted.
	"GET /a/{sqid}/domains/buy":           "the app only preselects step 2, which never offers a linked app; nothing is written",
	"POST /a/{sqid}/domains/buy/check":    "the app only travels on to step 2's preselection; the search writes nothing",
	"POST /a/{sqid}/fleets/{fleet}/place": "placeAppTarget refuses a linked app with LD-C11",
	// Cannot act on a linked app.
	"POST /a/{sqid}/trash/restore":     "acts only on a trashed row; linked rows are never trashed",
	"POST /a/{sqid}/trash/delete":      "acts only on a trashed row; linked rows are never trashed",
	"POST /a/{sqid}/services/new":      "mints a credential scoped to the app; every door the credential reaches is an {app} door the policy guards",
	"POST /api/cli/services/{account}": "mints a credential scoped to the app; every door the credential reaches is an {app} door the policy guards",
	"POST /api/cli/link/publications":  "the home console's own publish of a home app through its link; no serving-side app",
	// Operator-only alert settings: they store or remove an alert_app_rules
	// row keyed by the account's sqid and the app's name, and never act on
	// the app or its linked copy.
	"/fleet/alerts/rules/copy_unhealthy/apps":        "operator-only; stores the app's copy alert setting (an alert_app_rules row by sqid and name), never acts on the app or its linked copy",
	"/fleet/alerts/rules/copy_unhealthy/apps/delete": "operator-only; removes the app's copy alert setting (an alert_app_rules row by sqid and name), never acts on the app or its linked copy",
}

// TestLinkedPolicyCoversBodyAppDoors finds every declared non-link route
// without an {app} whose handler body declares a struct field tagged
// json:"app" or reads FormValue/PostFormValue/Query().Get("app"), and fails
// on any that linkedBodyAppDoors does not classify (and on an entry that no
// longer matches such a door). It reads the handler's own body, not the
// helpers it calls: a door that hands its whole request to a helper that
// reads the app is outside what it can see.
func TestLinkedPolicyCoversBodyAppDoors(t *testing.T) {
	fset := token.NewFileSet()
	methods := map[string]*ast.FuncDecl{}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		src, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fset, name, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv != nil && fd.Body != nil {
				methods[fd.Name.Name] = fd
			}
		}
	}
	readsApp := func(fd *ast.FuncDecl) bool {
		found := false
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.Field:
				if n.Tag != nil && (strings.Contains(n.Tag.Value, `json:"app"`) || strings.Contains(n.Tag.Value, `json:"app,`)) {
					found = true
				}
			case *ast.CallExpr:
				sel, ok := n.Fun.(*ast.SelectorExpr)
				if !ok || len(n.Args) == 0 {
					break
				}
				switch sel.Sel.Name {
				case "FormValue", "PostFormValue", "Get":
					if lit, ok := n.Args[0].(*ast.BasicLit); ok && lit.Value == `"app"` {
						found = true
					}
				}
			}
			return !found
		})
		return found
	}
	resolved, eligible := 0, 0
	var unresolved []string
	flagged := map[string]bool{}
	for _, d := range routeDecls {
		if d.Kind == kindLink || strings.Contains(d.Pattern, "{app}") || d.Handler == nil {
			continue
		}
		eligible++
		full := runtime.FuncForPC(reflect.ValueOf(d.Handler).Pointer()).Name()
		name := strings.TrimSuffix(full[strings.LastIndex(full, ".")+1:], "-fm")
		fd, ok := methods[name]
		if !ok {
			unresolved = append(unresolved, d.Pattern+" -> "+full)
			continue
		}
		resolved++
		if readsApp(fd) {
			flagged[d.Pattern] = true
			if _, ok := linkedBodyAppDoors[d.Pattern]; !ok {
				t.Errorf("%s (%s) reads an app from its request but linkedBodyAppDoors does not classify it: guard it with linkedRefusalFor or say why it cannot act on a linked app", d.Pattern, name)
			}
		}
	}
	if len(unresolved) != 0 || resolved < 150 {
		t.Fatalf("resolved %d of %d handlers; is the walk reading the package? unresolved:\n%s", resolved, eligible, strings.Join(unresolved, "\n"))
	}
	for pattern := range linkedBodyAppDoors {
		if !flagged[pattern] {
			t.Errorf("linkedBodyAppDoors classifies %s, which is not a door the walk finds reading an app", pattern)
		}
	}
}

// TestBodyAppDoorsRefuseLinkedApps: the doors linkedBodyAppDoors says are
// guarded refuse a linked app. A domain purchase answers LD-C12 before any
// billing and writes no purchase; an attach (what a purchase's completion
// runs) answers LD-C12 and writes no claim; a placement answers LD-C11.
func TestBodyAppDoorsRefuseLinkedApps(t *testing.T) {
	t.Run("domain purchase and attach", func(t *testing.T) {
		f := newPurchaseFixture(t)
		if _, err := f.st.CreateLinkedApp(f.acct.ID, "blog", "link:0123456789ab", "0123456789ab", time.Now()); err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(map[string]any{"name": "shop.com", "app": "blog", "contact": purchaseContact(), "currency": "usd", "price": 1500})
		status, out := buyRequest(t, f, "POST", buyAPIPath(f)+"/purchases", buyToken(t, f), string(body))
		if status != http.StatusConflict || linkJSONErr(out) != copyLD12 {
			t.Fatalf("purchase for a linked app = %d %s; want 409 %q", status, out, copyLD12)
		}
		if n := f.sent(billing.PreparedPaymentCheckout); n != 0 {
			t.Fatalf("a purchase for a linked app sent %d checkout(s)", n)
		}
		if p, err := f.srv.ownLiveDomainPurchase(context.Background(), f.acct.ID, "shop.com"); err != nil || p != nil {
			t.Fatalf("a purchase for a linked app was stored: %+v, %v", p, err)
		}
		// The ordinary app still buys.
		if status, out := buyRequest(t, f, "POST", buyAPIPath(f)+"/purchases", buyToken(t, f), buyBody()); status != http.StatusOK {
			t.Fatalf("purchase for an ordinary app = %d %s", status, out)
		}
		_, ref := f.srv.attachDomain(context.Background(), testSigninHold(f.srv), f.acct, "blog", "www.shop.com", "", "", "owner@example.com")
		if ref == nil || ref.Status != http.StatusConflict || ref.Msg != copyLD12 {
			t.Fatalf("attach to a linked app = %+v; want 409 %q", ref, copyLD12)
		}
		if c, err := domains.GetClaim(context.Background(), f.srv.cfg.Releases, "www.shop.com"); err == nil && c != nil {
			t.Fatalf("the refused attach wrote a claim: %+v", c)
		}
	})
	t.Run("placement", func(t *testing.T) {
		fx := newLinkFixture(t, "tunnel.example.com")
		l := mintLink(t, fx, signInPaul(t, fx), "shop-home")
		if status, out := publish(t, fx, l.token, "shop"); status != http.StatusCreated {
			t.Fatalf("publish = %d %v", status, out)
		}
		status, msg := fx.srv.placeAppTarget(context.Background(), linkOpsAccount(t, fx), "shop", registry.PlacementTarget("acme"))
		if want := linkCopy(copyLD11, "app", "shop", "home", "shop-home"); status != http.StatusConflict || msg != want {
			t.Fatalf("placing a linked app = %d %q; want 409 %q", status, msg, want)
		}
	})
}

// linkedWalkBoxDoors are the {app} routes no person or browser session can
// reach: box doors that resolve the app from a box-signed instance record
// in the bucket. A linked app has none (publish refuses a name with any
// object under its prefix, and every door that could write one refuses a
// linked app), so these are classified linkedRefuse and not walked.
// linkedWalkOpaqueDoors answer every refusal of their gate, the linked
// one included, with the same byte-identical 404 (app_source.go: the claimed
// source door is not an oracle). The walk holds them to that 404 and to
// changing nothing.
var linkedWalkOpaqueDoors = map[string]bool{
	"GET /a/{sqid}/apps/{app}/source":          true,
	"GET /api/cli/apps/{account}/{app}/source": true,
}

// linkedAllowAnswers is what each linkedAllow door answers a linked app
// with no bucket state: the page or the JSON (200), the star's redirect
// back, and the legacy URL's redirect to the overview.
var linkedAllowAnswers = map[string]int{
	"GET /a/{sqid}/apps/{app}":                    http.StatusOK,
	"GET /a/{sqid}/apps/{app}/index":              http.StatusOK,
	"GET /a/{sqid}/apps/{app}/analytics":          http.StatusOK,
	"GET /a/{sqid}/apps/{app}/analytics/live":     http.StatusOK,
	"GET /a/{sqid}/apps/{app}/protection":         http.StatusOK,
	"GET /a/{sqid}/apps/{app}/protection/data":    http.StatusOK,
	"POST /a/{sqid}/apps/{app}/star":              http.StatusSeeOther,
	"GET /apps/{app}":                             http.StatusFound,
	"GET /api/cli/apps/{account}/{app}/analytics": http.StatusOK,
	// The fixture deployment has no GeoIP database: the door's own answer.
	"GET /api/cli/apps/{account}/{app}/geo": http.StatusServiceUnavailable,
	// The usage read past its gates: the walk's console never ran the
	// start-up read of its hostname history, so the read answers the
	// history's pending 503 (instance usage design §8), not the linked
	// refusal. TestLinkedAppReachesTheUsageDoor holds its 200.
	"GET /api/cli/apps/{account}/{app}/usage": http.StatusServiceUnavailable,
	// Paul's ruling (2026-11-10): the hub applies these to a link's forward
	// row, so they stay editable; each redirects back with its flash.
	"POST /a/{sqid}/apps/{app}/analytics/setting":  http.StatusSeeOther,
	"POST /a/{sqid}/apps/{app}/protection/setting": http.StatusSeeOther,
	// The old app-scoped buy routes only redirect to the account's: the
	// buy page and its stale posts at once; a purchase URL after reading
	// the purchase, which the walk's placeholder ID is not.
	"GET /a/{sqid}/apps/{app}/domains/buy":                   http.StatusSeeOther,
	"POST /a/{sqid}/apps/{app}/domains/check":                http.StatusSeeOther,
	"POST /a/{sqid}/apps/{app}/domains/buy":                  http.StatusSeeOther,
	"GET /a/{sqid}/apps/{app}/domains/purchases/{id}":        http.StatusNotFound,
	"GET /a/{sqid}/apps/{app}/domains/purchases/{id}/status": http.StatusNotFound,
	// The walk gives no reason. TestTakedownReachesALinkedApp holds the takedown.
	"POST /api/cli/operator/accounts/{account}/apps/{app}/takedown": http.StatusBadRequest,
}

// linkedAllowForm and linkedAllowQuery are the fields an allowed door needs
// to answer rather than refuse a malformed request.
var linkedAllowForm = map[string]url.Values{
	"POST /a/{sqid}/apps/{app}/star":               {"starred": {"true"}},
	"POST /a/{sqid}/apps/{app}/analytics/setting":  {"count": {"edge"}},
	"POST /a/{sqid}/apps/{app}/protection/setting": {"mode": {"record"}},
}

var linkedAllowQuery = map[string]string{
	"GET /api/cli/apps/{account}/{app}/geo": "?ip=192.0.2.1",
}

var linkedWalkBoxDoors = map[string]bool{
	"POST /api/fleet/replicas/{account}/{app}/{host}/coordinator": true,
	"POST /api/fleet/replicas/{account}/{app}/{host}/release":     true,
	"POST /api/fleet/replicas/{account}/{app}/{host}/deploy":      true,
	"POST /api/fleet/seeds/{account}/{app}/{host}/placed":         true,
	"POST /api/fleet/seeds/{account}/{app}/{host}/failed":         true,
	"POST /api/fleet/seeds/{account}/{app}/{host}/rolledback":     true,
}

// worldSnapshot is what a refused request must not change: every console
// table but the sign-in bookkeeping, the bucket, and the registry.
func worldSnapshot(t *testing.T, fx *consoleFixture) map[string]string {
	t.Helper()
	out := map[string]string{}
	rows, err := fx.st.db.Query(`SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, n)
	}
	rows.Close()
	for _, table := range tables {
		if linkedWalkBookkeeping[table] {
			continue
		}
		r, err := fx.st.db.Query(`SELECT * FROM "` + table + `"`)
		if err != nil {
			t.Fatal(err)
		}
		cols, _ := r.Columns()
		var b strings.Builder
		for r.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := r.Scan(ptrs...); err != nil {
				t.Fatal(err)
			}
			for _, v := range vals {
				if bs, ok := v.([]byte); ok {
					v = string(bs)
				}
				b.WriteString(strings.ReplaceAll(strings.TrimSpace(fmtAny(v)), "\n", " "))
				b.WriteByte('|')
			}
			b.WriteByte('\n')
		}
		r.Close()
		out["table "+table] = b.String()
	}
	keys, err := fx.rel.List(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range keys {
		body, _, err := fx.rel.Get(context.Background(), k)
		if err != nil {
			t.Fatal(err)
		}
		out["object "+k] = string(body)
	}
	fp, err := linkRegistryOf(t, fx).Fingerprint()
	if err != nil {
		t.Fatal(err)
	}
	out["registry"] = fp
	return out
}

func fmtAny(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// linkedWalkBookkeeping are the tables a request's sign-in touches whatever
// door it reaches: a session's or a token's last use. Nothing a door acts on
// lives in them.
var linkedWalkBookkeeping = map[string]bool{
	"sessions": true, "users": true, "cli_tokens": true,
}

// TestLinkedAppRefusedOnAppRoutes walks every declared {app} route with a
// request for a linked app, by a person token at the CLI's doors and by a
// browser session (stepped up, CSRF token in the form) at the browser's:
// every linkedRefuse door answers 409 with LD-C11 (LD-C12 at the domains
// doors), GET and non-GET alike, with nothing changed in the console's
// tables, the bucket or the registry; no linkedAllow door gives the linked
// refusal.
func TestLinkedAppRefusedOnAppRoutes(t *testing.T) {
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true, Tweak: func(c *Config) {
		c.TunnelHost = "tunnel.example.com"
		c.AppsDomain = "apps.example.com"
		c.MovesEnabled = true
		c.InstanceUsage = true
		// The email pause door is an operator's; paul is one here so the
		// walk reaches its resolver.
		c.MailOperators = []string{"paul@keymail.dev"}
	}})
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	acct := linkOpsAccount(t, fx)
	linkToken := mintWalkLinkIn(t, fx.st, acct.ID)
	p, _ := fx.st.CLIPrincipal(linkToken, time.Now())
	if _, err := fx.st.CreateLinkedApp(acct.ID, "shop", "link:"+fx.sqid+"/"+p.LinkID, p.LinkID, time.Now()); err != nil {
		t.Fatal(err)
	}
	person := mintWalkPerson(t, fx.st)
	session, err := fx.st.CreateSession("paul@keymail.dev", "test", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err := fx.st.RecordStepUp(session, "paul@keymail.dev", time.Now(), time.Now()); err != nil {
		t.Fatal(err)
	}
	home := "walk-home"
	refusal := linkCopy(copyLD11, "app", "shop", "home", home)
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	refused, allowed := 0, 0
	for _, d := range routeDecls {
		if d.Kind == kindLink || !strings.Contains(d.Pattern, "{app}") || linkedWalkBoxDoors[d.Pattern] {
			continue
		}
		if d.Gate != nil && !d.Gate.holds(fx.srv.cfg) {
			t.Fatalf("%s: its gate does not hold in the walk's world", d.Pattern)
		}
		method, path := linkWalkRequest(t, d.Pattern)
		path = strings.ReplaceAll(path, linkWalkSqid, fx.sqid)
		browser := !strings.HasPrefix(path, "/api/")
		var body io.Reader
		var req *http.Request
		if browser {
			if method != http.MethodGet {
				form := url.Values{"csrf": {session}}
				for k, v := range linkedAllowForm[d.Pattern] {
					form[k] = v
				}
				body = strings.NewReader(form.Encode())
			}
			req, _ = http.NewRequest(method, fx.ts.URL+path, body)
			if body != nil {
				req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			}
			req.AddCookie(&http.Cookie{Name: sessionCookie, Value: session})
		} else {
			if method != http.MethodGet && method != http.MethodDelete {
				body = strings.NewReader(`{}`)
			}
			req, _ = http.NewRequest(method, fx.ts.URL+path+linkedAllowQuery[d.Pattern], body)
			if body != nil {
				req.Header.Set("Content-Type", "application/json")
			}
			req.Header.Set("Authorization", "Bearer "+person)
		}
		pol := linkedAppPolicy(d.Pattern)
		want := refusal
		if pol == linkedRefuseDomains {
			want = copyLD12
		}
		var before map[string]string
		if pol != linkedAllow {
			before = worldSnapshot(t, fx)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatalf("%s: %v", d.Pattern, err)
		}
		raw, _ := io.ReadAll(res.Body)
		res.Body.Close()
		got := string(raw)
		saysRefusal := strings.Contains(got, esc(want)) || linkJSONErr(got) == want
		if pol == linkedAllow {
			allowed++
			if res.StatusCode == http.StatusConflict && (strings.Contains(got, esc(refusal)) || linkJSONErr(got) == refusal) {
				t.Errorf("%s is linkedAllow but gave the linked refusal", d.Pattern)
			}
			// The reads the spec keeps work for a linked app with no bucket
			// state at all: an answer, not an error page or a refusal.
			if want, ok := linkedAllowAnswers[d.Pattern]; !ok || res.StatusCode != want {
				t.Errorf("%s %s = %d, want %d for a linked app:\n%.300s", method, path, res.StatusCode, want, got)
			}
			continue
		}
		refused++
		if linkedWalkOpaqueDoors[d.Pattern] {
			if res.StatusCode != http.StatusNotFound {
				t.Errorf("%s %s = %d, want the source door's 404", method, path, res.StatusCode)
			}
		} else if res.StatusCode != http.StatusConflict || !saysRefusal {
			t.Errorf("%s %s = %d, want 409 with %q:\n%.300s", method, path, res.StatusCode, want, got)
			continue
		}
		after := worldSnapshot(t, fx)
		for k, v := range after {
			if before[k] != v {
				t.Errorf("%s: the refused request changed %s", d.Pattern, k)
			}
		}
		for k := range before {
			if _, ok := after[k]; !ok {
				t.Errorf("%s: the refused request removed %s", d.Pattern, k)
			}
		}
	}
	if refused < 150 || allowed < 5 {
		t.Fatalf("walked %d refused and %d allowed doors; the walk proves nothing", refused, allowed)
	}
	// The ordinary app is untouched by the guard: the same walk's doors
	// answer a non-linked app as before (spot check, both families).
	if status, _, body := rawReq(t, http.MethodGet, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/kass/config", person, ""); status == http.StatusConflict {
		t.Fatalf("an ordinary app got %d %s", status, body)
	}
}

func TestPublishIsIdempotent(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	browser := signInPaul(t, fx)
	l1 := mintLink(t, fx, browser, "shop-home")
	l2 := mintLink(t, fx, browser, "blog-home")
	status, first := publish(t, fx, l1.token, "shop")
	if status != http.StatusCreated {
		t.Fatalf("publish = %d %v", status, first)
	}
	reg := linkRegistryOf(t, fx)
	if ok, err := reg.DeleteLinkForward(linkHost(fx, "shop"), l1.id); err != nil || !ok {
		t.Fatalf("delete the forward row behind the console's back: %v %v", ok, err)
	}
	status, again := publish(t, fx, l1.token, "shop")
	if status != http.StatusOK || again["app"] != first["app"] || again["url"] != first["url"] {
		t.Fatalf("publish again = %d %v, want 200 with %v", status, again, first)
	}
	if hosts := linkForwardHosts(t, fx, l1.id); len(hosts) != 1 || hosts[0] != linkHost(fx, "shop") {
		t.Fatalf("forward rows after the retry = %v", hosts)
	}
	status, other := publish(t, fx, l2.token, "shop")
	if want := linkCopy(copyLD10, "app", "shop", "account", linkOpsAccount(t, fx).Name); status != http.StatusConflict || other["error"] != want {
		t.Fatalf("another link publishing shop = %d %v, want 409 %q", status, other, want)
	}
}

func TestUnlinkUsesRegistryRows(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	l := mintLink(t, fx, signInPaul(t, fx), "shop-home")
	reg := linkRegistryOf(t, fx)
	orphan := linkHost(fx, "orphan")
	if err := reg.PutForward(registry.Route{Kind: registry.KindForward, Host: orphan, App: "orphan", Account: fx.sqid,
		Region: registry.LinkPlacementPrefix + l.id}); err != nil {
		t.Fatal(err)
	}
	if has, _ := fx.st.HasAppIn(linkOpsAccount(t, fx).ID, "orphan"); has {
		t.Fatal("the fixture has an apps row for the orphan")
	}
	if status, body := linkDoor(t, fx, http.MethodDelete, "/api/link", l.token, ""); status != http.StatusNoContent {
		t.Fatalf("unlink = %d %s", status, body)
	}
	if hosts := linkForwardHosts(t, fx, l.id); len(hosts) != 0 {
		t.Fatalf("forward rows after unlink: %v, want the orphan gone too", hosts)
	}
}

func TestPublishRacingUnlink(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	l := mintLink(t, fx, signInPaul(t, fx), "shop-home")
	paused, release := make(chan struct{}), make(chan struct{})
	fx.srv.linkPublishHook = func(id, stage string) {
		if id == l.id && stage == linkPublishAfterInsert {
			close(paused)
			<-release
		}
	}
	type answer struct {
		status int
		out    map[string]any
	}
	done := make(chan answer, 1)
	go func() {
		status, out := publish(t, fx, l.token, "shop")
		done <- answer{status, out}
	}()
	<-paused
	if has, _ := fx.st.HasAppIn(linkOpsAccount(t, fx).ID, "shop"); !has {
		t.Fatal("the barrier is not between the apps insert and the forward row")
	}
	// The unlink revokes the channel at once (which removes every forward
	// row of the link), then waits on the app lock the paused publish holds
	// before it drops the apps rows.
	unlinked := make(chan int, 1)
	go func() {
		status, _ := linkDoor(t, fx, http.MethodDelete, "/api/link", l.token, "")
		unlinked <- status
	}()
	deadline := time.Now().Add(5 * time.Second)
	for {
		auth, err := linkRegistryOf(t, fx).LinkChannelAuth()
		if err != nil {
			t.Fatal(err)
		}
		if _, has := auth[registry.LinkChannelName(l.id)]; !has {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the unlink never revoked the channel")
		}
		time.Sleep(5 * time.Millisecond)
	}
	close(release)
	if status := <-unlinked; status != http.StatusNoContent {
		t.Fatalf("unlink = %d", status)
	}
	a := <-done
	if a.status == http.StatusCreated || a.status == http.StatusOK {
		t.Fatalf("the publish racing the unlink succeeded: %d %v", a.status, a.out)
	}
	if hosts := linkForwardHosts(t, fx, l.id); len(hosts) != 0 {
		t.Fatalf("forward rows after the race: %v", hosts)
	}
	if has, _ := fx.st.HasAppIn(linkOpsAccount(t, fx).ID, "shop"); has {
		t.Fatal("the racing publish left its apps row")
	}
}

// TestEveryAppDeleteRespectsLinked: every statement in the package that
// deletes or trashes an apps row skips a linked one, except the one that
// exists to delete it (deleteLinkedAppRow); and the passes that act on the
// bucket's word leave a linked row alone.
func TestEveryAppDeleteRespectsLinked(t *testing.T) {
	t.Run("scan", func(t *testing.T) {
		del := regexp.MustCompile(`(?is)\bDELETE\s+FROM\s+apps\b`)
		trash := regexp.MustCompile(`(?is)\bUPDATE\s+apps\s+SET\s+deleted_at\s*=\s*\?`)
		guard := regexp.MustCompile(`linked_link_id\s*=\s*''`)
		allowed := map[string]bool{"links_store.go:deleteLinkedAppRow": true}
		files, err := filepath.Glob("*.go")
		if err != nil {
			t.Fatal(err)
		}
		seen := 0
		for _, name := range files {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			f, err := parser.ParseFile(token.NewFileSet(), name, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, decl := range f.Decls {
				unit := name + ":" + declUnit(decl)
				for _, lit := range sqlStringsIn(decl) {
					if !del.MatchString(lit) && !trash.MatchString(lit) {
						continue
					}
					seen++
					if allowed[unit] {
						if !strings.Contains(lit, "linked_link_id = ?") {
							t.Errorf("%s deletes apps rows without naming the link: %s", unit, lit)
						}
						continue
					}
					if !guard.MatchString(lit) {
						t.Errorf("%s deletes or trashes an apps row without skipping a linked one (linked_link_id = ''):\n%s", unit, lit)
					}
				}
			}
		}
		if seen < 8 {
			t.Fatalf("found %d apps deletes and trashes; is the scan reading the package?", seen)
		}
	})

	t.Run("tombstone", func(t *testing.T) {
		fx := newLinkFixture(t, "tunnel.example.com")
		l := mintLink(t, fx, signInPaul(t, fx), "shop-home")
		if status, out := publish(t, fx, l.token, "shop"); status != http.StatusCreated {
			t.Fatalf("publish = %d %v", status, out)
		}
		ctx := context.Background()
		now := time.Now()
		if err := release.TrashApp(ctx, fx.rel, fx.sqid, "shop", "someone", now.Add(-40*24*time.Hour)); err != nil {
			t.Fatal(err)
		}
		if err := MaterializeApps(ctx, fx.rel, fx.st); err != nil {
			t.Fatal(err)
		}
		if err := fx.srv.settleApp(ctx, testSigninHold(fx.srv), OpsAccountID, fx.sqid, "shop", now, always(true)); err != nil {
			t.Fatal(err)
		}
		fx.srv.sweepTrashedApp(ctx, release.TrashedApp{Account: fx.sqid, App: "shop"}, now)
		if life, err := fx.st.AppLife(OpsAccountID, "shop"); err != nil || life == nil || life.Trashed() || life.LinkID != l.id {
			t.Fatalf("after a tombstone the linked row = %+v %v, want live and linked", life, err)
		}
		if err := fx.st.claimRawTrashAppRow(context.Background(), OpsAccountID, "shop", now); err != nil {
			t.Fatal(err)
		}
		if err := fx.st.PurgeAppRow(OpsAccountID, "shop"); err != nil {
			t.Fatal(err)
		}
		if life, _ := fx.st.AppLife(OpsAccountID, "shop"); life == nil || life.Trashed() {
			t.Fatalf("TrashAppRow or PurgeAppRow touched the linked row: %+v", life)
		}
	})

	t.Run("expiry", func(t *testing.T) {
		fx := newLinkFixture(t, "tunnel.example.com")
		l := mintLink(t, fx, signInPaul(t, fx), "shop-home")
		if status, out := publish(t, fx, l.token, "shop"); status != http.StatusCreated {
			t.Fatalf("publish = %d %v", status, out)
		}
		now := time.Now().Truncate(time.Second)
		// A linked row that somehow carries an expiry: the pass still
		// leaves it.
		if _, err := fx.st.db.Exec(`UPDATE apps SET expires_at = ? WHERE app = 'shop'`, now.Add(-time.Minute).Unix()); err != nil {
			t.Fatal(err)
		}
		fx.srv.expiryPass(context.Background(), now)
		if markerOf(t, fx, "shop") != nil {
			t.Fatal("the expiry pass trashed a linked app in the bucket")
		}
		if life := lifeOf(t, fx, "shop"); life == nil || life.Trashed() {
			t.Fatalf("after the expiry pass the linked row = %+v", life)
		}
		if ok, err := fx.st.claimRawExpireAppRow(context.Background(), OpsAccountID, "shop", now); err != nil || ok {
			t.Fatalf("ExpireAppRow on a linked row = %v %v, want no change", ok, err)
		}
	})

	t.Run("reap unlinks first", func(t *testing.T) {
		fx := newLinkFixture(t, "tunnel.example.com")
		const id = 4242
		sqid := domains.Sqid(id)
		now := time.Now()
		if err := fx.st.CreateAccount(id, sqid, "reaped", "paul@keymail.dev", now); err != nil {
			t.Fatal(err)
		}
		tok := mintWalkLinkIn(t, fx.st, id)
		p, _ := fx.st.CLIPrincipal(tok, now)
		if err := fx.srv.syncLinkChannel(context.Background(), p.LinkID); err != nil {
			t.Fatal(err)
		}
		if status, out := publish(t, fx, tok, "shop"); status != http.StatusCreated {
			t.Fatalf("publish = %d %v", status, out)
		}
		body, err := json.Marshal(accountManifest{ID: id, Sqid: sqid, Name: "reaped", CreatedAt: now, DeletedAt: now})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fx.rel.Put(context.Background(), domains.AccountManifestKey(sqid), body, ""); err != nil {
			t.Fatal(err)
		}
		// The registry the unlink writes records what it saw: the app row
		// is still there when the channel is revoked, so the unlink ran
		// before the reap.
		real := linkRegistryOf(t, fx)
		spy := &revokeSpy{consoleRegistry: real, st: fx.st, acct: id}
		fx.srv.linkRegistry = func() (consoleRegistry, error) { return spy, nil }
		if _, err := materializeAccounts(context.Background(), fx.rel, fx.st, fx.srv.unlinkAccountLinks, fx.srv.media); err != nil {
			t.Fatal(err)
		}
		if len(spy.accountLive) != 1 || !spy.accountLive[0] {
			t.Fatalf("account live at the channel revoke = %v, want [true]: unlink runs before the reap", spy.accountLive)
		}
		rows, err := real.LinkForwards(p.LinkID)
		if err != nil || len(rows) != 0 {
			t.Fatalf("forward rows after the reap = %v %v", rows, err)
		}
		if apps, _ := fx.st.LinkedApps(p.LinkID); len(apps) != 0 {
			t.Fatalf("linked apps after the reap = %v", apps)
		}
		if a, deleted, _ := fx.st.AccountAnyBySqid(sqid); a == nil || !deleted {
			t.Fatalf("account after the reap = %+v deleted=%v", a, deleted)
		}
	})
}

// revokeSpy records, at each channel revoke, whether the account was still
// live (not yet reaped).
type revokeSpy struct {
	consoleRegistry
	st          *Store
	acct        int64
	accountLive []bool
}

func (r *revokeSpy) RevokeLinkChannel(linkID string) (bool, error) {
	a, err := r.st.AccountByID(r.acct)
	r.accountLive = append(r.accountLive, err == nil && a != nil)
	return r.consoleRegistry.RevokeLinkChannel(linkID)
}

func TestLinkCannotTouchAnotherLinksApps(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	browser := signInPaul(t, fx)
	l1 := mintLink(t, fx, browser, "shop-home")
	l2 := mintLink(t, fx, browser, "blog-home")
	if status, out := publish(t, fx, l2.token, "shop"); status != http.StatusCreated {
		t.Fatalf("L2 publish = %d %v", status, out)
	}
	if status, body := linkDoor(t, fx, http.MethodDelete, "/api/link/publications/shop", l1.token, ""); status != http.StatusNoContent {
		t.Fatalf("L1 unpublish of L2's app = %d %s", status, body)
	}
	acct := linkOpsAccount(t, fx)
	if id, _ := fx.st.appLinkID(acct.ID, "shop"); id != l2.id {
		t.Fatalf("L2's app row after L1's unpublish: linked to %q", id)
	}
	if hosts := linkForwardHosts(t, fx, l2.id); len(hosts) != 1 {
		t.Fatalf("L2's forward rows after L1's unpublish = %v", hosts)
	}
	// L1's unlink leaves L2's publication too.
	if status, body := linkDoor(t, fx, http.MethodDelete, "/api/link", l1.token, ""); status != http.StatusNoContent {
		t.Fatalf("L1 unlink = %d %s", status, body)
	}
	if id, _ := fx.st.appLinkID(acct.ID, "shop"); id != l2.id {
		t.Fatalf("L2's app row after L1's unlink: linked to %q", id)
	}
	if hosts := linkForwardHosts(t, fx, l2.id); len(hosts) != 1 {
		t.Fatalf("L2's forward rows after L1's unlink = %v", hosts)
	}
}

// ---- carried from Task 4's reviews ------------------------------------------

// linkGenFault fails PutLinkChannel at generation gen or above, and
// RevokeLinkChannel, while their counters are above zero, counting calls.
type linkGenFault struct {
	consoleRegistry
	mu                 sync.Mutex
	gen                uint64
	putFail, revFail   int
	putCalls, revCalls int
}

func (f *linkGenFault) PutLinkChannel(c registry.LinkChannel) (bool, error) {
	f.mu.Lock()
	if c.Generation >= f.gen {
		f.putCalls++
		if f.putFail > 0 {
			f.putFail--
			f.mu.Unlock()
			return false, errors.New("injected put failure")
		}
	}
	f.mu.Unlock()
	return f.consoleRegistry.PutLinkChannel(c)
}

func (f *linkGenFault) RevokeLinkChannel(id string) (bool, error) {
	f.mu.Lock()
	f.revCalls++
	if f.revFail > 0 {
		f.revFail--
		f.mu.Unlock()
		return false, errors.New("injected revoke failure")
	}
	f.mu.Unlock()
	return f.consoleRegistry.RevokeLinkChannel(id)
}

// TestRotatePendingCarriedToTheHome is the rotation's whole output contract
// while the serving console's registry still holds the old key (Astra final
// review, Important 3): a real home console rotating through a real serving
// console whose registry refuses the new hash. The serving door answers the
// new key with "revocation":"pending"; the home saves the key and answers
// pending with the serving console's address (the CLI prints its pending
// line from that, not LD-C64; link_cli_test.go); the home's status reports
// key_revocation pending while the serving console cannot be asked, and
// stops once a serving call shows the change applied. Throughout, the hub
// registry's channel holds the old key's hash: the old key still
// authenticates at the hub.
func TestRotatePendingCarriedToTheHome(t *testing.T) {
	serving := newLinkFixture(t, "tunnel.example.com")
	l := mintLink(t, serving, signInPaul(t, serving), "shop-home")
	fault := &linkGenFault{consoleRegistry: linkRegistryOf(t, serving), gen: 2, putFail: 1 << 20}
	serving.srv.linkRegistry = func() (consoleRegistry, error) { return fault, nil }
	hubHash := func() string {
		auth, err := linkRegistryOf(t, serving).LinkChannelAuth()
		if err != nil {
			t.Fatal(err)
		}
		return auth[registry.LinkChannelName(l.id)]
	}

	home := newHomeFixture(t)
	op := cliToken(t, home, "paul@keymail.dev", "code-home-rotate-pending")
	if err := homeRegistry(t, home).PutHomeLink(registry.HomeLink{ID: l.id, ServingURL: serving.ts.URL,
		TunnelURL: "https://tunnel.example.com/register", Token: l.token, Account: serving.sqid, AppsDomain: "apps.example.com"}); err != nil {
		t.Fatal(err)
	}

	status, body := homeReq(t, home, http.MethodPost, "/api/cli/link/rotate", op, "")
	var out map[string]any
	if err := json.Unmarshal([]byte(body), &out); status != http.StatusOK || err != nil ||
		out["rotated"] != true || out["revocation"] != "pending" || out["console"] != serving.ts.URL {
		t.Fatalf("home rotate = %d %s; want 200 rotated, revocation pending, console %s", status, body, serving.ts.URL)
	}
	stored, err := homeRegistry(t, home).HomeLink()
	if err != nil || stored == nil || stored.Token == l.token || !stored.RotatePending {
		t.Fatalf("after rotate the home holds %+v, %v; want the new key, rotation pending", stored, err)
	}
	if h := hubHash(); h != hashToken(l.token) {
		t.Fatalf("hub channel hash = %q, want the old key's: the test would prove nothing", h)
	}
	if st := homeStatus(t, home, op); st.KeyRevocation != "pending" || st.ServingError == "" {
		t.Fatalf("status while the sync fails = %+v; want key_revocation pending and the serving error", st)
	}
	if h := hubHash(); h != hashToken(l.token) {
		t.Fatalf("hub channel hash = %q after the status, want still the old key's", h)
	}

	// The registry takes the new hash: the next serving call syncs it, and
	// the status stops reporting the rotation.
	fault.mu.Lock()
	fault.putFail = 0
	fault.mu.Unlock()
	if st := homeStatus(t, home, op); st.KeyRevocation != "" || st.ServingError != "" {
		t.Fatalf("status once the sync applies = %+v; want no pending rotation", st)
	}
	if h := hubHash(); h != hashToken(stored.Token) {
		t.Fatalf("hub channel hash = %q, want the new key's", h)
	}
	if l, _ := homeRegistry(t, home).HomeLink(); l == nil || l.RotatePending {
		t.Fatalf("the home still records the rotation pending: %+v", l)
	}
	if st := homeStatus(t, home, op); st.KeyRevocation != "" {
		t.Fatalf("a later status = %+v", st)
	}
}

// rotatePendingSetup is TestRotatePendingCarriedToTheHome's fixture: a real
// serving console whose registry refuses the link's new hash while
// fault.putFail is above zero, and a real home console holding the link.
func rotatePendingSetup(t *testing.T, code string) (serving, home *consoleFixture, l linked, fault *linkGenFault, op string) {
	t.Helper()
	serving = newLinkFixture(t, "tunnel.example.com")
	l = mintLink(t, serving, signInPaul(t, serving), "shop-home")
	fault = &linkGenFault{consoleRegistry: linkRegistryOf(t, serving), gen: 2, putFail: 1 << 20}
	serving.srv.linkRegistry = func() (consoleRegistry, error) { return fault, nil }
	home = newHomeFixture(t)
	op = cliToken(t, home, "paul@keymail.dev", code)
	if err := homeRegistry(t, home).PutHomeLink(registry.HomeLink{ID: l.id, ServingURL: serving.ts.URL,
		TunnelURL: "https://tunnel.example.com/register", Token: l.token, Account: serving.sqid, AppsDomain: "apps.example.com"}); err != nil {
		t.Fatal(err)
	}
	return serving, home, l, fault, op
}

// setPutFail makes PutLinkChannel fail n times at generation gen or above.
func (f *linkGenFault) setPutFail(gen uint64, n int) {
	f.mu.Lock()
	f.gen, f.putFail = gen, n
	f.mu.Unlock()
}

// homeRotatePending rotates through the home and requires the pending
// answer.
func homeRotatePending(t *testing.T, home *consoleFixture, op string) {
	t.Helper()
	status, body := homeReq(t, home, http.MethodPost, "/api/cli/link/rotate", op, "")
	var out map[string]any
	if err := json.Unmarshal([]byte(body), &out); status != http.StatusOK || err != nil ||
		out["rotated"] != true || out["revocation"] != "pending" {
		t.Fatalf("home rotate = %d %s; want 200 rotated, revocation pending", status, body)
	}
}

// TestRotationClearIsBoundToItsRotation: a status whose serving call
// confirmed rotation 1 clears only rotation 1's flag (Astra final re-review,
// C). The status stops at a barrier after its serving call succeeded with
// rotation 1's key; rotation 2 runs and answers pending; the status
// resumes. Rotation 2's flag stays set, the next status reports it while
// the serving console still refuses the new hash, and a status that reaches
// it clears it.
func TestRotationClearIsBoundToItsRotation(t *testing.T) {
	_, home, _, fault, op := rotatePendingSetup(t, "code-home-rotate-race")
	homeRotatePending(t, home, op)
	one, err := homeRegistry(t, home).HomeLink()
	if err != nil || one == nil || !one.RotatePending || one.RotateGen != 1 {
		t.Fatalf("after rotation 1 the home holds %+v, %v", one, err)
	}

	// The serving registry takes rotation 1's hash: status A's serving call
	// succeeds, and A stops before its clear.
	fault.setPutFail(2, 0)
	reached, release := make(chan struct{}), make(chan struct{})
	var once, releaseOnce sync.Once
	letGo := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(letGo) // before the fixtures' own cleanups wait on the handler
	home.srv.homeLink.beforeRotateClear = func() {
		once.Do(func() {
			close(reached)
			<-release
		})
	}
	type answer struct {
		status int
		body   string
		err    error
	}
	done := make(chan answer, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodGet, home.ts.URL+"/api/cli/link", nil)
		req.Header.Set("Authorization", "Bearer "+op)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			done <- answer{err: err}
			return
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		done <- answer{res.StatusCode, string(b), err}
	}()
	select {
	case <-reached:
	case <-time.After(20 * time.Second):
		t.Fatal("status A never reached its clear")
	}

	// Rotation 2 (the link's generation 3) while A waits, its own sync
	// refused: pending.
	fault.setPutFail(3, 1<<20)
	homeRotatePending(t, home, op)
	if two, _ := homeRegistry(t, home).HomeLink(); two == nil || !two.RotatePending || two.RotateGen != 2 {
		t.Fatalf("after rotation 2 the home holds %+v", two)
	}
	letGo()
	var a answer
	select {
	case a = <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("status A never answered")
	}
	if a.err != nil || a.status != http.StatusOK {
		t.Fatalf("status A = %d %s %v", a.status, a.body, a.err)
	}
	if after, _ := homeRegistry(t, home).HomeLink(); after == nil || !after.RotatePending || after.RotateGen != 2 {
		t.Fatalf("status A, confirming rotation 1, cleared rotation 2's flag: %+v", after)
	}
	if st := homeStatus(t, home, op); st.KeyRevocation != "pending" || st.ServingError == "" {
		t.Fatalf("status while rotation 2's sync fails = %+v; want key_revocation pending", st)
	}

	// Rotation 2's hash applies: a status that reaches the serving console
	// clears it.
	fault.setPutFail(3, 0)
	if st := homeStatus(t, home, op); st.KeyRevocation != "" || st.ServingError != "" {
		t.Fatalf("status once rotation 2 applies = %+v; want nothing pending", st)
	}
	if l, _ := homeRegistry(t, home).HomeLink(); l == nil || l.RotatePending {
		t.Fatalf("rotation 2's flag not cleared: %+v", l)
	}
}

// TestRotateSaveFailureSavesNeither: when the home cannot save the rotated
// key, the door fails (never 200 rotated with the warning lost), it names
// the recovery, and the home holds neither the new key nor a pending flag:
// they are one write (Astra final re-review, C). The registry refuses the
// write because other users can read its file.
func TestRotateSaveFailureSavesNeither(t *testing.T) {
	serving, home, l, _, op := rotatePendingSetup(t, "code-home-rotate-save-fails")
	chmodHomeRegistry(t, home.regPath, 0o644)
	status, body := homeReq(t, home, http.MethodPost, "/api/cli/link/rotate", op, "")
	chmodHomeRegistry(t, home.regPath, 0o640)
	want := linkCopy(copyHomeLinkRotateNotSaved, "console", serving.ts.URL)
	if status != http.StatusInternalServerError || !strings.Contains(body, want) || strings.Contains(body, `"rotated"`) {
		t.Fatalf("rotate with the save refused = %d %s; want 500 %q", status, body, want)
	}
	stored, err := homeRegistry(t, home).HomeLink()
	if err != nil || stored == nil || stored.Token != l.token || stored.RotatePending || stored.RotateGen != 0 {
		t.Fatalf("after the refused save the home holds %+v, %v; want the old key, nothing pending", stored, err)
	}
}

// TestRotateAndUnlinkRetryTheirSync: the rotate and unlink doors retry their
// own sync three times before returning; past that the change stands and
// linkSyncPass finishes it.
func TestRotateAndUnlinkRetryTheirSync(t *testing.T) {
	setup := func(t *testing.T) (*consoleFixture, linked, *linkGenFault) {
		fx := newLinkFixture(t, "tunnel.example.com")
		l := mintLink(t, fx, signInPaul(t, fx), "shop-home")
		fault := &linkGenFault{consoleRegistry: linkRegistryOf(t, fx), gen: 2}
		fx.srv.linkRegistry = func() (consoleRegistry, error) { return fault, nil }
		return fx, l, fault
	}
	rotate := func(t *testing.T, fx *consoleFixture, l linked, wantRevocation string) string {
		status, body := linkDoor(t, fx, http.MethodPost, "/api/link/rotate", l.token, "")
		var out map[string]string
		if err := json.Unmarshal([]byte(body), &out); status != http.StatusOK || err != nil || out["token"] == "" {
			t.Fatalf("rotate = %d %s", status, body)
		}
		if out["revocation"] != wantRevocation {
			t.Fatalf("rotate answered revocation %q, want %q: %s", out["revocation"], wantRevocation, body)
		}
		return out["token"]
	}
	channel := func(t *testing.T, fx *consoleFixture, id string) (string, bool) {
		auth, err := linkRegistryOf(t, fx).LinkChannelAuth()
		if err != nil {
			t.Fatal(err)
		}
		h, ok := auth[registry.LinkChannelName(id)]
		return h, ok
	}
	t.Run("rotate heals within its retries", func(t *testing.T) {
		fx, l, fault := setup(t)
		fault.putFail = 3
		tokenB := rotate(t, fx, l, "")
		if h, _ := channel(t, fx, l.id); h != hashToken(tokenB) || fault.putCalls != 4 {
			t.Fatalf("after rotate the channel = %q after %d tries, want the new hash after 4", h, fault.putCalls)
		}
	})
	t.Run("rotate answers the token, revocation pending, when every try fails", func(t *testing.T) {
		fx, l, fault := setup(t)
		fault.putFail = 4
		// The answer must not claim the old key is dead: the hub registry
		// still holds its hash, so the hub still takes it.
		tokenB := rotate(t, fx, l, "pending")
		if fault.putCalls != 4 {
			t.Fatalf("rotate tried the sync %d times, want 4", fault.putCalls)
		}
		if h, _ := channel(t, fx, l.id); h != hashToken(l.token) {
			t.Fatalf("channel = %q, want still the old hash", h)
		}
		if err := fx.srv.linkSyncPass(context.Background()); err != nil {
			t.Fatal(err)
		}
		if h, _ := channel(t, fx, l.id); h != hashToken(tokenB) {
			t.Fatalf("after the pass the channel = %q, want the new hash", h)
		}
	})
	t.Run("unlink heals within its retries", func(t *testing.T) {
		fx, l, fault := setup(t)
		if status, out := publish(t, fx, l.token, "shop"); status != http.StatusCreated {
			t.Fatalf("publish = %d %v", status, out)
		}
		fault.revFail = 3
		if status, body := linkDoor(t, fx, http.MethodDelete, "/api/link", l.token, ""); status != http.StatusNoContent {
			t.Fatalf("unlink = %d %s", status, body)
		}
		if _, has := channel(t, fx, l.id); has || fault.revCalls != 4 {
			t.Fatalf("channel present=%v after %d tries, want revoked after 4", has, fault.revCalls)
		}
		if apps, _ := fx.st.LinkedApps(l.id); len(apps) != 0 {
			t.Fatalf("linked apps = %v", apps)
		}
	})
	t.Run("unlink stands when every try fails; the pass finishes it", func(t *testing.T) {
		fx, l, fault := setup(t)
		if status, out := publish(t, fx, l.token, "shop"); status != http.StatusCreated {
			t.Fatalf("publish = %d %v", status, out)
		}
		fault.revFail = 4
		if status, body := linkDoor(t, fx, http.MethodDelete, "/api/link", l.token, ""); status != http.StatusAccepted ||
			strings.TrimSpace(body) != `{"revocation":"pending"}` {
			t.Fatalf("unlink = %d %s, want 202 revocation pending", status, body)
		}
		if fault.revCalls != 4 {
			t.Fatalf("unlink tried the sync %d times, want 4", fault.revCalls)
		}
		if _, ok := fx.st.CLIPrincipal(l.token, time.Now()); ok {
			t.Fatal("the token resolves after an unlink whose sync failed")
		}
		if apps, _ := fx.st.LinkedApps(l.id); len(apps) != 1 {
			t.Fatalf("linked apps before the pass = %v, want the row kept until the registry is revoked", apps)
		}
		if err := fx.srv.linkSyncPass(context.Background()); err != nil {
			t.Fatal(err)
		}
		if _, has := channel(t, fx, l.id); has {
			t.Fatal("the pass did not revoke the channel")
		}
		if hosts := linkForwardHosts(t, fx, l.id); len(hosts) != 0 {
			t.Fatalf("forward rows after the pass = %v", hosts)
		}
		if apps, _ := fx.st.LinkedApps(l.id); len(apps) != 0 {
			t.Fatalf("linked apps after the pass = %v", apps)
		}
	})
}

// TestSyncCannotResurrectThroughTheDoors is TestSyncCannotResurrect with
// every step an HTTP request: a request on token A paused inside linkRoute's
// sync while a rotate or an unlink, through its own door, completes. The
// paused sync cannot move the channel back, and the paused request ends in
// the gate's 401.
func TestSyncCannotResurrectThroughTheDoors(t *testing.T) {
	for _, tc := range []struct {
		name   string
		stage  string
		unlink bool
	}{
		{"rotate/paused-before-read", linkSyncBeforeRead, false},
		{"rotate/paused-before-write", linkSyncBeforeWrite, false},
		{"unlink/paused-before-read", linkSyncBeforeRead, true},
		{"unlink/paused-before-write", linkSyncBeforeWrite, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newLinkFixture(t, "tunnel.example.com")
			l := mintLink(t, fx, signInPaul(t, fx), "shop-home")
			paused, release := make(chan struct{}), make(chan struct{})
			var once sync.Once
			fx.srv.linkSyncHook = func(id, stage string) {
				if id != l.id || stage != tc.stage {
					return
				}
				first := false
				once.Do(func() { first = true })
				if first {
					close(paused)
					<-release
				}
			}
			done := make(chan int, 1)
			go func() {
				status, _ := linkDoor(t, fx, http.MethodGet, "/api/link", l.token, "")
				done <- status
			}()
			<-paused
			var tokenB string
			if tc.unlink {
				if status, body := linkDoor(t, fx, http.MethodDelete, "/api/link", l.token, ""); status != http.StatusNoContent {
					t.Fatalf("unlink = %d %s", status, body)
				}
			} else {
				status, body := linkDoor(t, fx, http.MethodPost, "/api/link/rotate", l.token, "")
				var out map[string]string
				if err := json.Unmarshal([]byte(body), &out); status != http.StatusOK || err != nil {
					t.Fatalf("rotate = %d %s", status, body)
				}
				tokenB = out["token"]
			}
			close(release)
			if status := <-done; status != http.StatusUnauthorized {
				t.Fatalf("the paused request on token A = %d, want 401", status)
			}
			auth, err := linkRegistryOf(t, fx).LinkChannelAuth()
			if err != nil {
				t.Fatal(err)
			}
			got, has := auth[registry.LinkChannelName(l.id)]
			if tc.unlink {
				if has {
					t.Fatalf("the paused request resurrected the unlinked channel (%s)", got)
				}
				return
			}
			if got != hashToken(tokenB) {
				t.Fatalf("registry holds %q, want token B's hash", got)
			}
			if status, _ := linkDoor(t, fx, http.MethodGet, "/api/link", tokenB, ""); status != http.StatusOK {
				t.Fatalf("token B at GET /api/link = %d", status)
			}
		})
	}
}

// TestPollDeliversTokenWhenSyncFailsThroughTheDoors: the poll's first sync
// fails, the token is still delivered, and the first request to a link door
// heals the channel before its handler runs; while the registry keeps
// failing, the door answers LD-C13's 503.
func TestPollDeliversTokenWhenSyncFailsThroughTheDoors(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	real := linkRegistryOf(t, fx)
	fault := &linkFaultRegistry{consoleRegistry: real, fail: 2}
	fx.srv.linkRegistry = func() (consoleRegistry, error) { return fault, nil }
	l := mintLink(t, fx, signInPaul(t, fx), "shop-home")
	auth, err := real.LinkChannelAuth()
	if err != nil {
		t.Fatal(err)
	}
	if _, has := auth[registry.LinkChannelName(l.id)]; has {
		t.Fatal("the failed first sync wrote the channel")
	}
	status, body := linkDoor(t, fx, http.MethodGet, "/api/link", l.token, "")
	if status != http.StatusServiceUnavailable || linkJSONErr(body) != copyLD13 {
		t.Fatalf("GET /api/link while the sync fails = %d %s, want 503 LD-C13", status, body)
	}
	if status, body := linkDoor(t, fx, http.MethodGet, "/api/link", l.token, ""); status != http.StatusOK {
		t.Fatalf("GET /api/link once the registry answers = %d %s", status, body)
	}
	auth, err = real.LinkChannelAuth()
	if err != nil || auth[registry.LinkChannelName(l.id)] != hashToken(l.token) {
		t.Fatalf("after the door's sync LinkChannelAuth = %v %v, want the token's hash", auth, err)
	}
}

// ---- the claim invariant's link fixtures --------------------------------------

// claimMintLink mints a link for the claim case's ops account, approved by
// its owner, with its channel written; it returns the token and link ID.
func claimMintLink(t *testing.T, cx *claimCase) (token, id string) {
	t.Helper()
	now := time.Now()
	userCode, deviceCode, err := cx.st.NewLinkAuth("shop-home", "operator@home", "192.0.2.9", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := cx.st.ApproveLinkAuth(userCode, claimFxOwner, OpsAccountID, now); err != nil {
		t.Fatal(err)
	}
	res, err := cx.st.pollCLIAuth(deviceCode, now)
	if err != nil || res.LinkID == "" {
		t.Fatalf("mint the link: %+v %v", res, err)
	}
	if err := cx.srv.syncLinkChannel(context.Background(), res.LinkID); err != nil {
		t.Fatal(err)
	}
	return res.Token, res.LinkID
}

// claimLinkRefusedAPI is claimRefusedAPI with the link's own token.
func claimLinkRefusedAPI(method, path, body string) func(*testing.T, *claimCase) (int, string) {
	return func(t *testing.T, cx *claimCase) (int, string) {
		status, _, out := rawReq(t, method, cx.ts.URL+cx.expand(path), cx.vars["linktoken"], cx.expand(body))
		return status, out
	}
}

// claimLinkChannelIs reports "" when the case's link channel holds hash
// ("" for no channel at all).
func claimLinkChannelIs(t *testing.T, cx *claimCase, hash string) string {
	t.Helper()
	reg, err := cx.srv.linkReg()
	if err != nil {
		return err.Error()
	}
	auth, err := reg.LinkChannelAuth()
	if err != nil {
		return err.Error()
	}
	got, has := auth[registry.LinkChannelName(cx.vars["linkid"])]
	switch {
	case hash == "" && has:
		return "the link's channel is still in the registry"
	case hash != "" && got != hash:
		return "the registry does not hold the new token's hash"
	}
	return ""
}

// ---- fix round 1 -------------------------------------------------------------

// TestPublishRacingUnpublish: an unpublish of the name sent while a publish
// is between its apps row and its forward row waits for the publish, then
// removes both; nothing serves without its row.
func TestPublishRacingUnpublish(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	l := mintLink(t, fx, signInPaul(t, fx), "shop-home")
	paused, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	fx.srv.linkPublishHook = func(id, stage string) {
		if id == l.id && stage == linkPublishAfterInsert {
			once.Do(func() { close(paused); <-release })
		}
	}
	pub := make(chan int, 1)
	go func() { status, _ := publish(t, fx, l.token, "shop"); pub <- status }()
	<-paused
	unpub := make(chan int, 1)
	go func() {
		status, _ := linkDoor(t, fx, http.MethodDelete, "/api/link/publications/shop", l.token, "")
		unpub <- status
	}()
	select {
	case status := <-unpub:
		t.Fatalf("the unpublish landed (%d) while the publish was between its row and its forward row", status)
	case <-time.After(300 * time.Millisecond):
	}
	close(release)
	if status := <-pub; status != http.StatusCreated {
		t.Fatalf("publish = %d", status)
	}
	if status := <-unpub; status != http.StatusNoContent {
		t.Fatalf("unpublish = %d", status)
	}
	if hosts := linkForwardHosts(t, fx, l.id); len(hosts) != 0 {
		t.Fatalf("forward rows after the race = %v", hosts)
	}
	if has, _ := fx.st.HasAppIn(linkOpsAccount(t, fx).ID, "shop"); has {
		t.Fatal("the apps row outlived the unpublish")
	}
}

// TestConcurrentSamePublish: two publishes of one name by one link, the
// second sent while the first is between its row and its forward row: the
// second waits and answers the idempotent 200, with or without a plan
// catalog.
func TestConcurrentSamePublish(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	if fx.srv.cfg.PlanCatalog != nil {
		t.Fatal("the fixture has a plan catalog; this test is about a console without one")
	}
	l := mintLink(t, fx, signInPaul(t, fx), "shop-home")
	paused, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	fx.srv.linkPublishHook = func(id, stage string) {
		if id == l.id && stage == linkPublishAfterInsert {
			once.Do(func() { close(paused); <-release })
		}
	}
	first := make(chan int, 1)
	go func() { status, _ := publish(t, fx, l.token, "shop"); first <- status }()
	<-paused
	second := make(chan map[string]any, 1)
	secondStatus := make(chan int, 1)
	go func() { status, out := publish(t, fx, l.token, "shop"); secondStatus <- status; second <- out }()
	time.Sleep(200 * time.Millisecond)
	close(release)
	if status := <-first; status != http.StatusCreated {
		t.Fatalf("first publish = %d", status)
	}
	if status, out := <-secondStatus, <-second; status != http.StatusOK || out["url"] != "https://"+linkHost(fx, "shop") {
		t.Fatalf("second publish = %d %v, want the idempotent 200", status, out)
	}
	if hosts := linkForwardHosts(t, fx, l.id); len(hosts) != 1 {
		t.Fatalf("forward rows = %v, want one", hosts)
	}
}

// TestPublishRechecksTheRowAfterTheForward: when the apps row is gone by
// the time the forward row is written (here removed behind the console's
// back), the publish deletes the forward row and fails.
func TestPublishRechecksTheRowAfterTheForward(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	l := mintLink(t, fx, signInPaul(t, fx), "shop-home")
	acct := linkOpsAccount(t, fx)
	fx.srv.linkPublishHook = func(id, stage string) {
		if id == l.id && stage == linkPublishAfterForward {
			if _, err := fx.st.deleteLinkedAppRow(context.Background(), acct.ID, "shop", l.id); err != nil {
				t.Error(err)
			}
		}
	}
	status, out := publish(t, fx, l.token, "shop")
	if status != http.StatusServiceUnavailable || out["error"] != copyLD13 {
		t.Fatalf("publish = %d %v, want 503 LD-C13", status, out)
	}
	if hosts := linkForwardHosts(t, fx, l.id); len(hosts) != 0 {
		t.Fatalf("a forward row serves with no apps row: %v", hosts)
	}
}

// TestPublishRetrySpendsNoBudget: the create budget is charged for a new
// publication only, never for the idempotent retry of one.
func TestPublishRetrySpendsNoBudget(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	l := mintLink(t, fx, signInPaul(t, fx), "shop-home")
	if status, out := publish(t, fx, l.token, "shop"); status != http.StatusCreated {
		t.Fatalf("publish = %d %v", status, out)
	}
	p, _ := fx.st.CLIPrincipal(l.token, time.Now())
	for i := 0; fx.srv.allowAppCreate(p, time.Now()); i++ {
		if i > 10000 {
			t.Fatal("the create budget never runs out")
		}
	}
	if status, out := publish(t, fx, l.token, "shop"); status != http.StatusOK {
		t.Fatalf("retry with the budget spent = %d %v, want the idempotent 200", status, out)
	}
	if status, out := publish(t, fx, l.token, "blog"); status != http.StatusTooManyRequests || out["error"] != copyLinkPublishRateLimited {
		t.Fatalf("a new name with the budget spent = %d %v, want 429", status, out)
	}
	if status, out := publish(t, fx, l.token, "Not A Name"); status != http.StatusBadRequest {
		t.Fatalf("an invalid name = %d %v, want 400 whatever the budget", status, out)
	}
}

// TestUnlinkPendingUntilTheRegistryRevokes: with the registry refusing the
// revocation, unlink answers 202 pending and the hub still takes the old
// credential; once the registry answers, a sync pass revokes it, the hub
// refuses it, and the same unlink, sent again, answers 204.
func TestUnlinkPendingUntilTheRegistryRevokes(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	l := mintLink(t, fx, signInPaul(t, fx), "shop-home")
	if status, out := publish(t, fx, l.token, "shop"); status != http.StatusCreated {
		t.Fatalf("publish = %d %v", status, out)
	}
	real := linkRegistryOf(t, fx)
	fault := &linkGenFault{consoleRegistry: real, gen: 1 << 62, revFail: 1 << 30}
	fx.srv.linkRegistry = func() (consoleRegistry, error) { return fault, nil }
	hub := edge.NewTunnelHub("tunnel.example.com", nil)
	reload := func() {
		auth, err := real.LinkChannelAuth()
		if err != nil {
			t.Fatal(err)
		}
		hub.SetDynamicAuth(auth)
	}
	reload()
	hts := httptest.NewServer(hub)
	t.Cleanup(hts.Close)
	name := registry.LinkChannelName(l.id)

	status, body := linkDoor(t, fx, http.MethodDelete, "/api/link", l.token, "")
	if status != http.StatusAccepted || strings.TrimSpace(body) != `{"revocation":"pending"}` {
		t.Fatalf("unlink with the registry failing = %d %s, want 202 pending", status, body)
	}
	reload()
	if status, _ := handDialHub(t, hts.URL, hub.Host(), name, l.token); status != http.StatusSwitchingProtocols {
		t.Fatalf("hub with the revocation pending = %d, want it still to take the credential (101)", status)
	}
	if hosts := linkForwardHosts(t, fx, l.id); len(hosts) != 1 {
		t.Fatalf("forward rows while pending = %v", hosts)
	}
	// Still pending: the same unlink answers 202 again, and no other door
	// takes the revoked credential.
	if status, _ := linkDoor(t, fx, http.MethodDelete, "/api/link", l.token, ""); status != http.StatusAccepted {
		t.Fatalf("repeated unlink while pending = %d, want 202", status)
	}
	if status, _ := linkDoor(t, fx, http.MethodGet, "/api/link", l.token, ""); status != http.StatusUnauthorized {
		t.Fatalf("GET /api/link with the revoked credential = %d, want 401", status)
	}

	fault.mu.Lock()
	fault.revFail = 0
	fault.mu.Unlock()
	if err := fx.srv.linkSyncPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	reload()
	if status, _ := handDialHub(t, hts.URL, hub.Host(), name, l.token); status != http.StatusUnauthorized {
		t.Fatalf("hub after the pass = %d, want 401", status)
	}
	if hosts := linkForwardHosts(t, fx, l.id); len(hosts) != 0 {
		t.Fatalf("forward rows after the pass = %v", hosts)
	}
	if apps, _ := fx.st.LinkedApps(l.id); len(apps) != 0 {
		t.Fatalf("linked apps after the pass = %v", apps)
	}
	if status, body := linkDoor(t, fx, http.MethodDelete, "/api/link", l.token, ""); status != http.StatusNoContent {
		t.Fatalf("repeated unlink after the pass = %d %s, want 204", status, body)
	}
	// A rotated-away credential is not the link's last one: refused even at
	// the unlink door.
	fx2 := newLinkFixture(t, "tunnel.example.com")
	l2 := mintLink(t, fx2, signInPaul(t, fx2), "blog-home")
	if status, _ := linkDoor(t, fx2, http.MethodPost, "/api/link/rotate", l2.token, ""); status != http.StatusOK {
		t.Fatal("rotate")
	}
	if status, _ := linkDoor(t, fx2, http.MethodDelete, "/api/link", l2.token, ""); status != http.StatusUnauthorized {
		t.Fatalf("unlink with a rotated-away credential = %d, want 401", status)
	}
}

// TestReapUnlinksThroughNewServer: NewServer's materialization reaps a
// tombstoned account through the unlink path (its wiring, not a hook a test
// passes): right after NewServer, with no sync pass, the channel and the
// forward rows are gone and so are the linked apps.
func TestReapUnlinksThroughNewServer(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	id, sqid, tok, linkID := reapableLinkedAccount(t, fx)
	_ = tok
	tombstoneAccount(t, fx, id, sqid)
	if _, err := NewServer(fx.srv.cfg, fx.st); err != nil {
		t.Fatal(err)
	}
	reg := linkRegistryOf(t, fx)
	auth, err := reg.LinkChannelAuth()
	if err != nil {
		t.Fatal(err)
	}
	if _, has := auth[registry.LinkChannelName(linkID)]; has {
		t.Fatal("NewServer's reap left the link's channel: it did not unlink first")
	}
	if rows, _ := reg.LinkForwards(linkID); len(rows) != 0 {
		t.Fatalf("forward rows after NewServer's reap = %v", rows)
	}
	if apps, _ := fx.st.LinkedApps(linkID); len(apps) != 0 {
		t.Fatalf("linked apps after NewServer's reap = %v", apps)
	}
	if a, deleted, _ := fx.st.AccountAnyBySqid(sqid); a == nil || !deleted {
		t.Fatalf("account after the reap = %+v deleted=%v", a, deleted)
	}
}

// TestReapWithoutUnlinkIsFinishedByThePass: the box-side path
// (MaterializeAccounts, no unlink hook) revokes the link's rows in the reap;
// the channel, its forward rows and the linked apps stay until the console's
// sync pass, which removes them all.
func TestReapWithoutUnlinkIsFinishedByThePass(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	id, sqid, tok, linkID := reapableLinkedAccount(t, fx)
	tombstoneAccount(t, fx, id, sqid)
	if _, err := MaterializeAccounts(context.Background(), fx.rel, fx.st); err != nil {
		t.Fatal(err)
	}
	if _, ok := fx.st.CLIPrincipal(tok, time.Now()); ok {
		t.Fatal("the link token resolves after the reap")
	}
	if apps, _ := fx.st.LinkedApps(linkID); len(apps) != 1 {
		t.Fatalf("linked apps right after the reap = %v, want the row kept for the unlink path", apps)
	}
	if err := fx.srv.linkSyncPass(context.Background()); err != nil {
		t.Fatal(err)
	}
	reg := linkRegistryOf(t, fx)
	auth, _ := reg.LinkChannelAuth()
	if _, has := auth[registry.LinkChannelName(linkID)]; has {
		t.Fatal("the pass left the reaped account's channel")
	}
	if rows, _ := reg.LinkForwards(linkID); len(rows) != 0 {
		t.Fatalf("forward rows after the pass = %v", rows)
	}
	if apps, _ := fx.st.LinkedApps(linkID); len(apps) != 0 {
		t.Fatalf("linked apps after the pass = %v", apps)
	}
}

// reapableLinkedAccount makes account 4242 with a live link that has
// published shop.
func reapableLinkedAccount(t *testing.T, fx *consoleFixture) (id int64, sqid, token, linkID string) {
	t.Helper()
	id = 4242
	sqid = domains.Sqid(id)
	now := time.Now()
	if err := fx.st.CreateAccount(id, sqid, "reaped", "paul@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	token = mintWalkLinkIn(t, fx.st, id)
	p, _ := fx.st.CLIPrincipal(token, now)
	if err := fx.srv.syncLinkChannel(context.Background(), p.LinkID); err != nil {
		t.Fatal(err)
	}
	if status, out := publish(t, fx, token, "shop"); status != http.StatusCreated {
		t.Fatalf("publish = %d %v", status, out)
	}
	return id, sqid, token, p.LinkID
}

// tombstoneAccount writes account id's manifest marked deleted.
func tombstoneAccount(t *testing.T, fx *consoleFixture, id int64, sqid string) {
	t.Helper()
	now := time.Now()
	body, err := json.Marshal(accountManifest{ID: id, Sqid: sqid, Name: "reaped", CreatedAt: now, DeletedAt: now})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(context.Background(), domains.AccountManifestKey(sqid), body, ""); err != nil {
		t.Fatal(err)
	}
}

// TestLinkedAppEdgeSettingsLand: a linked app's protection and analytics
// switches (Paul's ruling, 2026-11-10: they live on Carloku's edge) are
// written by their browser doors to the app's telemetry object, the record
// the hub's telemetry pass reads for every route with an app
// (internal/host/telemetry_pass.go telemetrySettle: reg.List(), then
// telemetry.AppKey(RouteAccount(rt), rt.App)), and the link's forward row
// is such a route.
func TestLinkedAppEdgeSettingsLand(t *testing.T) {
	fx := newLinkFixture(t, "tunnel.example.com")
	browser := signInPaul(t, fx)
	l := mintLink(t, fx, browser, "shop-home")
	if status, out := publish(t, fx, l.token, "shop"); status != http.StatusCreated {
		t.Fatalf("publish = %d %v", status, out)
	}
	csrf := sessionToken(t, fx, browser)
	if status, loc, body := postForm(t, browser, fx.u("/apps/shop/protection/setting"), url.Values{"csrf": {csrf}, "mode": {"record"}}); status != http.StatusSeeOther {
		t.Fatalf("protection setting = %d %s %s", status, loc, body)
	}
	if status, loc, body := postForm(t, browser, fx.u("/apps/shop/analytics/setting"), url.Values{"csrf": {csrf}, "count": {"edge"}}); status != http.StatusSeeOther {
		t.Fatalf("analytics setting = %d %s %s", status, loc, body)
	}
	st, _, err := telemetry.Read(context.Background(), fx.rel, telemetry.AppKey(fx.sqid, "shop"))
	if err != nil {
		t.Fatal(err)
	}
	if !telemetry.RecordOnly(st) {
		t.Fatalf("the app's telemetry object = %+v, want protection record only", st)
	}
	if st.Analytics == nil || st.Analytics.Count != telemetry.CountEdge {
		t.Fatalf("the app's telemetry object = %+v, want analytics counted at the edge", st)
	}
	// The hub's pass keys those reads on the routes it lists: the forward
	// row names the account and the app.
	routes, err := linkRegistryOf(t, fx).List()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, rt := range routes {
		if rt.Host == linkHost(fx, "shop") && rt.IsForward() && release.RouteAccount(rt) == fx.sqid && rt.App == "shop" {
			found = true
		}
	}
	if !found {
		t.Fatal("the registry's route list has no forward row naming the linked app, so no pass would read its settings")
	}
	// The gate and rate-limit doors stay refused: they write an instance
	// record a linked app does not have, and the forward row carries no gate.
	for _, door := range []string{"/apps/shop/gate", "/apps/shop/ratelimit"} {
		status, _, body := postForm(t, browser, fx.u(door), url.Values{"csrf": {csrf}})
		if status != http.StatusConflict || !strings.Contains(body, esc(linkCopy(copyLD11, "app", "shop", "home", "shop-home"))) {
			t.Fatalf("%s = %d, want the linked refusal", door, status)
		}
	}
}

// TestSettingWriteDelayedPastUnpublish is the barrier for the settings and
// removal race (Astra final review, Important 4): a protection or analytics
// switch admitted for a linked app, held after admission until the app has
// been unpublished (and, in "replaced", published again as a new app of the
// same name), writes no telemetry.json and answers 404; the removed name can
// be published again.
func TestSettingWriteDelayedPastUnpublish(t *testing.T) {
	doors := []struct {
		name, path string
		form       url.Values
	}{
		{"protection", "/apps/shop/protection/setting", url.Values{"mode": {"record"}}},
		{"analytics", "/apps/shop/analytics/setting", url.Values{"count": {"edge"}}},
	}
	for _, door := range doors {
		for _, replaced := range []bool{false, true} {
			name := door.name + "/removed"
			if replaced {
				name = door.name + "/replaced"
			}
			t.Run(name, func(t *testing.T) {
				fx := newLinkFixture(t, "tunnel.example.com")
				browser := signInPaul(t, fx)
				l := mintLink(t, fx, browser, "shop-home")
				if status, out := publish(t, fx, l.token, "shop"); status != http.StatusCreated {
					t.Fatalf("publish = %d %v", status, out)
				}
				arrived, proceed := make(chan struct{}), make(chan struct{})
				var once sync.Once
				fx.srv.appSettingHook = func(sqid, app string) {
					if app == "shop" {
						once.Do(func() { close(arrived) })
						<-proceed
					}
				}
				form := url.Values{"csrf": {sessionToken(t, fx, browser)}}
				for k, v := range door.form {
					form[k] = v
				}
				done := make(chan int, 1)
				go func() {
					res, err := browser.PostForm(fx.u(door.path), form)
					if err != nil {
						done <- 0
						return
					}
					res.Body.Close()
					done <- res.StatusCode
				}()
				select {
				case <-arrived:
				case <-time.After(10 * time.Second):
					t.Fatal("the setting write never reached the barrier")
				}
				if status, body := linkDoor(t, fx, http.MethodDelete, "/api/link/publications/shop", l.token, ""); status != http.StatusNoContent {
					t.Fatalf("unpublish while the write waits = %d %s", status, body)
				}
				if replaced {
					if status, out := publish(t, fx, l.token, "shop"); status != http.StatusCreated {
						t.Fatalf("publish again while the write waits = %d %v", status, out)
					}
				}
				close(proceed)
				select {
				case status := <-done:
					if status != http.StatusNotFound {
						t.Fatalf("the delayed setting write answered %d, want 404", status)
					}
				case <-time.After(10 * time.Second):
					t.Fatal("the delayed setting write never answered")
				}
				if keys, err := fx.rel.List(context.Background(), release.AppPrefix(fx.sqid, "shop")); err != nil || len(keys) != 0 {
					t.Fatalf("objects under the prefix after the delayed write: %v, %v", keys, err)
				}
				if replaced {
					return
				}
				if status, out := publish(t, fx, l.token, "shop"); status != http.StatusCreated {
					t.Fatalf("publish the name again = %d %v, want 201", status, out)
				}
			})
		}
	}
}

// TestRepublishAfterAnEdgeSetting: removing a publication releases its name,
// even after an allowed edge setting wrote the app's telemetry.json under
// its prefix; a name whose prefix holds an object that was never a linked
// app's still refuses.
func TestRepublishAfterAnEdgeSetting(t *testing.T) {
	for _, how := range []string{"unpublish", "unlink"} {
		t.Run(how, func(t *testing.T) {
			fx := newLinkFixture(t, "tunnel.example.com")
			browser := signInPaul(t, fx)
			l := mintLink(t, fx, browser, "shop-home")
			if status, out := publish(t, fx, l.token, "shop"); status != http.StatusCreated {
				t.Fatalf("publish = %d %v", status, out)
			}
			csrf := sessionToken(t, fx, browser)
			if status, _, body := postForm(t, browser, fx.u("/apps/shop/protection/setting"), url.Values{"csrf": {csrf}, "mode": {"record"}}); status != http.StatusSeeOther {
				t.Fatalf("protection setting = %d %s", status, body)
			}
			if _, _, err := fx.rel.Get(context.Background(), telemetry.AppKey(fx.sqid, "shop")); err != nil {
				t.Fatalf("the setting wrote no telemetry.json: %v", err)
			}
			again := l
			if how == "unpublish" {
				if status, body := linkDoor(t, fx, http.MethodDelete, "/api/link/publications/shop", l.token, ""); status != http.StatusNoContent {
					t.Fatalf("unpublish = %d %s", status, body)
				}
			} else {
				if status, body := linkDoor(t, fx, http.MethodDelete, "/api/link", l.token, ""); status != http.StatusNoContent {
					t.Fatalf("unlink = %d %s", status, body)
				}
				again = mintLink(t, fx, browser, "shop-home-again")
			}
			if keys, _ := fx.rel.List(context.Background(), release.AppPrefix(fx.sqid, "shop")); len(keys) != 0 {
				t.Fatalf("objects left under the prefix after %s: %v", how, keys)
			}
			if status, out := publish(t, fx, again.token, "shop"); status != http.StatusCreated {
				t.Fatalf("publish the same name after %s = %d %v, want 201", how, status, out)
			}
		})
	}
	t.Run("a foreign object still refuses", func(t *testing.T) {
		fx := newLinkFixture(t, "tunnel.example.com")
		l := mintLink(t, fx, signInPaul(t, fx), "shop-home")
		if _, err := fx.rel.Put(context.Background(), telemetry.AppKey(fx.sqid, "blog"), []byte(`{}`), ""); err != nil {
			t.Fatal(err)
		}
		status, out := publish(t, fx, l.token, "blog")
		if want := linkCopy(copyLD10, "app", "blog", "account", linkOpsAccount(t, fx).Name); status != http.StatusConflict || out["error"] != want {
			t.Fatalf("publish over a foreign object = %d %v, want 409 LD-C10", status, out)
		}
		// Unpublishing a name the link never published deletes nothing.
		if status, _ := linkDoor(t, fx, http.MethodDelete, "/api/link/publications/blog", l.token, ""); status != http.StatusNoContent {
			t.Fatalf("unpublish of a name never published = %d", status)
		}
		if _, _, err := fx.rel.Get(context.Background(), telemetry.AppKey(fx.sqid, "blog")); err != nil {
			t.Fatalf("an unpublish removed a foreign object: %v", err)
		}
	})
}
