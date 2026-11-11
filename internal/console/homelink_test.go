package console

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// Linked deployments, Task 7 (spec §5.1-§5.3, §6.2 home shapes, §6.3): the
// home console's link state and its /api/cli/link doors.

const homeTestLinkID = "0123456789ab"

// chmodHomeRegistry sets the mode of the registry file at path and of
// every journal beside it that exists (the registry runs in WAL mode).
func chmodHomeRegistry(t *testing.T, path string, mode os.FileMode) {
	t.Helper()
	for _, sfx := range []string{"", "-wal", "-shm", "-journal"} {
		if err := os.Chmod(path+sfx, mode); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
	}
}

// newHomeFixture is a home console: the ordinary fixture (paul owns the ops
// account, so he passes apiSystemRoller) with its registry file and its
// journals at the bootstrap's 0640, and a fast background poll.
func newHomeFixture(t *testing.T) *consoleFixture {
	t.Helper()
	fx := newConsoleFixture(t)
	chmodHomeRegistry(t, fx.regPath, 0o640)
	fx.srv.homeLink.pollEvery = 200 * time.Millisecond
	t.Cleanup(fx.srv.homeLink.polls.Wait)
	return fx
}

func homeRegistry(t *testing.T, fx *consoleFixture) *registry.Registry {
	t.Helper()
	reg, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	return reg
}

// homeReq sends one request to a home door and returns the status and body.
func homeReq(t *testing.T, fx *consoleFixture, method, path, token, body string) (int, string) {
	t.Helper()
	status, _, out := rawReq(t, method, fx.ts.URL+path, token, body)
	return status, out
}

// fakeServing is a serving console's link doors, recording every request.
// Its bearer is token; a request bearing anything else gets 401.
type fakeServing struct {
	t   *testing.T
	srv *httptest.Server

	mu    sync.Mutex
	calls []string // "METHOD path"
	token string
	pubs  map[string]bool
	// handle, when set, answers a request first; returning true ends it.
	handle func(w http.ResponseWriter, r *http.Request) bool
	// approve is the poll's approved answer (approved once polled).
	approve map[string]any
	// remove is the status DELETE /api/link answers (204 when 0).
	remove int
}

func newFakeServing(t *testing.T) *fakeServing {
	t.Helper()
	f := &fakeServing{t: t, token: "link-token-one", pubs: map[string]bool{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	f.approve = map[string]any{"status": "approved", "token": f.token, "purpose": "link", "link_id": homeTestLinkID,
		"account": "bab", "tunnel_url": "https://tunnel.example.com/register", "apps_domain": "apps.example.com",
		"console": f.srv.URL}
	return f
}

func (f *fakeServing) callLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeServing) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path)
	handle := f.handle
	f.mu.Unlock()
	if handle != nil && handle(w, r) {
		return
	}
	switch {
	case r.Method == http.MethodPost && r.URL.Path == "/auth/cli/start":
		writeJSON(w, http.StatusOK, map[string]any{"user_code": "ABCD-EFGH", "device_code": "dev-code",
			"verification_uri": f.srv.URL + "/auth/cli", "interval": 1, "expires_in": 600, "purpose": "link"})
		return
	case r.Method == http.MethodPost && r.URL.Path == "/auth/cli/poll":
		writeJSON(w, http.StatusOK, f.approve)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+f.token {
		jsonError(w, http.StatusUnauthorized, "not signed in")
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/api/link":
		pubs := []map[string]string{}
		for app := range f.pubs {
			pubs = append(pubs, map[string]string{"app": app, "url": "https://" + app + ".bab.apps.example.com"})
		}
		writeJSON(w, http.StatusOK, map[string]any{"link_id": homeTestLinkID, "account": "bab", "name": "shop-home", "publications": pubs})
	case r.Method == http.MethodPost && r.URL.Path == "/api/link/publications":
		var req struct{ App string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		status := http.StatusCreated
		if f.pubs[req.App] {
			status = http.StatusOK
		}
		f.pubs[req.App] = true
		writeJSON(w, status, map[string]string{"app": req.App, "url": "https://" + req.App + ".bab.apps.example.com"})
	case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/link/publications/"):
		delete(f.pubs, strings.TrimPrefix(r.URL.Path, "/api/link/publications/"))
		w.WriteHeader(http.StatusNoContent)
	case r.Method == http.MethodPost && r.URL.Path == "/api/link/rotate":
		f.token = "link-token-two"
		writeJSON(w, http.StatusOK, map[string]string{"token": f.token})
	case r.Method == http.MethodDelete && r.URL.Path == "/api/link":
		if f.remove == http.StatusAccepted {
			writeJSON(w, http.StatusAccepted, map[string]string{"revocation": "pending"})
			return
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		http.NotFound(w, r)
	}
}

// linkHomeTo stores a link to f in fx's registry, as an approved start
// would, with f's current token.
func linkHomeTo(t *testing.T, fx *consoleFixture, f *fakeServing) {
	t.Helper()
	f.mu.Lock()
	tok := f.token
	f.mu.Unlock()
	if err := homeRegistry(t, fx).PutHomeLink(registry.HomeLink{ID: homeTestLinkID, ServingURL: f.srv.URL,
		TunnelURL: "https://tunnel.example.com/register", Token: tok, Account: "bab", AppsDomain: "apps.example.com"}); err != nil {
		t.Fatal(err)
	}
}

// homeApp makes app an app of the ops account with routes rts.
func homeApp(t *testing.T, fx *consoleFixture, app string, rts ...registry.Route) {
	t.Helper()
	if _, err := fx.st.CreateAppIn(OpsAccountID, app, "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	reg := homeRegistry(t, fx)
	for _, rt := range rts {
		rt.App = app
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
}

func homeStatus(t *testing.T, fx *consoleFixture, token string) homeLinkWire {
	t.Helper()
	status, body := homeReq(t, fx, http.MethodGet, "/api/cli/link", token, "")
	var out homeLinkWire
	if err := json.Unmarshal([]byte(body), &out); status != http.StatusOK || err != nil {
		t.Fatalf("GET /api/cli/link = %d %s %v", status, body, err)
	}
	return out
}

// waitHomeStart waits for the background poll to end, and returns the
// status after it.
func waitHomeStart(t *testing.T, fx *consoleFixture, token string) homeLinkWire {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		st := homeStatus(t, fx, token)
		if st.Linked || (st.Start != nil && st.Start.Status == "failed") {
			return st
		}
		if time.Now().After(deadline) {
			t.Fatalf("the link request never ended: %+v", st)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func TestHomeStartPollStores(t *testing.T) {
	serving := newLinkFixture(t, "tunnel.example.com")
	browser := signInPaul(t, serving)
	home := newHomeFixture(t)
	op := cliToken(t, home, "paul@keymail.dev", "code-home-start")

	status, start := postJSON(t, home.ts.URL+"/api/cli/link/start", map[string]string{"to": serving.ts.URL, "name": "shop-home"}, op)
	if status != http.StatusOK || str(t, start, "user_code") == "" || str(t, start, "verification_uri") != serving.ts.URL+"/auth/cli" {
		t.Fatalf("start = %d %v", status, start)
	}
	if len(start) != 2 {
		t.Fatalf("start answered %v; want only verification_uri and user_code", start)
	}
	if st := homeStatus(t, home, op); st.Linked || st.Start == nil || st.Start.Status != "pending" {
		t.Fatalf("status while pending = %+v", st)
	}
	code, _, body := postGated(t, serving, browser, serving.ts.URL+"/auth/cli/approve", url.Values{
		"code": {str(t, start, "user_code")}, "action": {"approve"}, "account": {serving.sqid}, "csrf": {sessionToken(t, serving, browser)}})
	if code != http.StatusOK {
		t.Fatalf("approve = %d:\n%s", code, body)
	}
	st := waitHomeStart(t, home, op)
	serving.srv.linkFirstSyncs.Wait()
	if !st.Linked || st.Console != serving.ts.URL || st.Account != serving.sqid || st.Name != "shop-home" || st.Start != nil || st.ServingError != "" {
		t.Fatalf("status after approval = %+v", st)
	}
	l, err := homeRegistry(t, home).HomeLink()
	if err != nil || l == nil {
		t.Fatalf("HomeLink = %+v, %v", l, err)
	}
	if !registry.ValidLinkID(l.ID) || l.ServingURL != serving.ts.URL || l.TunnelURL != "https://tunnel.example.com/register" ||
		l.Account != serving.sqid || l.AppsDomain != "apps.example.com" || l.Token == "" {
		t.Fatalf("stored link = %+v", l)
	}
	// The stored token is the serving console's link credential for this link.
	if p, ok := serving.st.CLIPrincipal(l.Token, time.Now()); !ok || p.Kind != PrincipalLink || p.LinkID != l.ID {
		t.Fatalf("stored token resolves to %+v %v on the serving console", p, ok)
	}
	// One link per deployment.
	status, again := postJSON(t, home.ts.URL+"/api/cli/link/start", map[string]string{"to": serving.ts.URL}, op)
	if want := linkCopy(copyLD41, "account", serving.sqid, "console", serving.ts.URL); status != http.StatusConflict || str(t, again, "error") != want {
		t.Fatalf("second start = %d %v; want 409 %q", status, again, want)
	}
}

func TestHomeStartRefusesOldServingConsole(t *testing.T) {
	home := newHomeFixture(t)
	op := cliToken(t, home, "paul@keymail.dev", "code-home-old")

	t.Run("start without the purpose", func(t *testing.T) {
		f := newFakeServing(t)
		var sent map[string]any
		f.handle = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != "/auth/cli/start" {
				return false
			}
			_ = json.NewDecoder(r.Body).Decode(&sent)
			// A console before links: a person's login, no purpose echoed.
			writeJSON(w, http.StatusOK, map[string]any{"user_code": "ABCD-EFGH", "device_code": "dev-code",
				"verification_uri": f.srv.URL + "/auth/cli", "interval": 1, "expires_in": 600})
			return true
		}
		status, out := postJSON(t, home.ts.URL+"/api/cli/link/start", map[string]string{"to": f.srv.URL, "name": "shop-home"}, op)
		if want := linkCopy(copyLD37, "console", f.srv.URL); status != http.StatusBadGateway || str(t, out, "error") != want {
			t.Fatalf("start = %d %v; want 502 %q", status, out, want)
		}
		if sent["purpose"] != "link" || sent["name"] != "shop-home" {
			t.Fatalf("the serving console was sent %v", sent)
		}
		if got := f.callLog(); len(got) != 1 {
			t.Fatalf("calls = %v; want the start only (no poll)", got)
		}
		if l, _ := homeRegistry(t, home).HomeLink(); l != nil {
			t.Fatalf("a link was stored: %+v", l)
		}
	})

	for _, missing := range []string{"link_id", "tunnel_url", "account", "token"} {
		t.Run("approved without "+missing, func(t *testing.T) {
			f := newFakeServing(t)
			delete(f.approve, missing)
			status, out := postJSON(t, home.ts.URL+"/api/cli/link/start", map[string]string{"to": f.srv.URL}, op)
			if status != http.StatusOK {
				t.Fatalf("start = %d %v", status, out)
			}
			st := waitHomeStart(t, home, op)
			if want := linkCopy(copyLD38, "console", f.srv.URL); st.Linked || st.Start == nil || st.Start.Error != want {
				t.Fatalf("status = %+v; want failed with %q", st, want)
			}
			if l, _ := homeRegistry(t, home).HomeLink(); l != nil {
				t.Fatalf("a link was stored: %+v", l)
			}
		})
	}

	t.Run("an http tunnel address", func(t *testing.T) {
		f := newFakeServing(t)
		f.approve["tunnel_url"] = "http://tunnel.example.com/register"
		if status, out := postJSON(t, home.ts.URL+"/api/cli/link/start", map[string]string{"to": f.srv.URL}, op); status != http.StatusOK {
			t.Fatalf("start = %d %v", status, out)
		}
		if st := waitHomeStart(t, home, op); st.Linked {
			t.Fatalf("linked with an http tunnel address: %+v", st)
		}
	})

	t.Run("denied", func(t *testing.T) {
		f := newFakeServing(t)
		f.approve = map[string]any{"status": "denied"}
		if status, out := postJSON(t, home.ts.URL+"/api/cli/link/start", map[string]string{"to": f.srv.URL}, op); status != http.StatusOK {
			t.Fatalf("start = %d %v", status, out)
		}
		if st := waitHomeStart(t, home, op); st.Linked || st.Start.Error != copyLD39 {
			t.Fatalf("status = %+v; want failed with %q", st, copyLD39)
		}
	})

	t.Run("not a console address", func(t *testing.T) {
		for _, to := range []string{"http://console.example.com", "ftp://console.example.com", "https://u:p@console.example.com", "https://console.example.com/x", ""} {
			status, out := postJSON(t, home.ts.URL+"/api/cli/link/start", map[string]string{"to": to}, op)
			if want := linkCopy(copyHomeLinkBadURL, "console", to); status != http.StatusBadRequest || str(t, out, "error") != want {
				t.Fatalf("start to %q = %d %v; want 400 %q", to, status, out, want)
			}
		}
	})

	for _, readable := range []string{"", "-wal"} {
		t.Run("a registry others can read: registry.db"+readable, func(t *testing.T) {
			f := newFakeServing(t)
			if readable == "-wal" {
				if fi, err := os.Stat(home.regPath + "-wal"); err != nil || fi.Size() == 0 {
					t.Fatalf("the WAL = %v, %v; want a nonempty file", fi, err)
				}
			}
			if err := os.Chmod(home.regPath+readable, 0o644); err != nil {
				t.Fatal(err)
			}
			defer chmodHomeRegistry(t, home.regPath, 0o640)
			status, out := postJSON(t, home.ts.URL+"/api/cli/link/start", map[string]string{"to": f.srv.URL}, op)
			if status != http.StatusConflict || str(t, out, "error") != copyHomeLinkRegistryReadable {
				t.Fatalf("start = %d %v; want 409 %q", status, out, copyHomeLinkRegistryReadable)
			}
			if got := f.callLog(); len(got) != 0 {
				t.Fatalf("the serving console was called: %v", got)
			}
		})
	}
}

func TestHomePublishRefusesStatic(t *testing.T) {
	home := newHomeFixture(t)
	op := cliToken(t, home, "paul@keymail.dev", "code-home-static")
	f := newFakeServing(t)
	linkHomeTo(t, home, f)
	homeApp(t, home, "blog", registry.Route{Host: "blog.home.example.com", Kind: "static", Status: "ready", Version: "v1"})

	status, body := homeReq(t, home, http.MethodPost, "/api/cli/link/publications", op, `{"account":"`+home.sqid+`","app":"blog"}`)
	if want := linkCopy(copyLD44, "app", "blog"); status != http.StatusConflict || linkJSONErr(body) != want {
		t.Fatalf("publish static = %d %s; want 409 %q", status, body, want)
	}
	if got := f.callLog(); len(got) != 0 {
		t.Fatalf("the serving console was called: %v", got)
	}
	if apps, _ := homeRegistry(t, home).HomeLinkApps(); len(apps) != 0 {
		t.Fatalf("published set = %v", apps)
	}
}

func TestHomePublishRefusesGatedApp(t *testing.T) {
	home := newHomeFixture(t)
	op := cliToken(t, home, "paul@keymail.dev", "code-home-gated")
	f := newFakeServing(t)
	linkHomeTo(t, home, f)
	homeApp(t, home, "locked", registry.Route{Host: "locked.home.example.com", Kind: "instance", Status: "ready", Gate: "$2a$hash"})
	homeApp(t, home, "seeded", registry.Route{Host: "seeded.home.example.com", Kind: "instance", Status: "ready", ImportGate: strings.Repeat("a", 64)})
	homeApp(t, home, "fresh", registry.Route{Host: "fresh.home.example.com", Kind: "instance", Status: "pending"})
	homeApp(t, home, "shop", registry.Route{Host: "shop.home.example.com", Kind: "instance", Status: "ready", Socket: "/run/carlos/shop.sock"})

	for _, c := range []struct {
		app, body string
		status    int
		want      string
	}{
		{"locked", `{"account":"` + home.sqid + `","app":"locked"}`, http.StatusConflict, linkCopy(copyLD45, "app", "locked")},
		{"seeded", `{"account":"` + home.sqid + `","app":"seeded"}`, http.StatusConflict, linkCopy(copyLD46, "app", "seeded")},
		{"fresh", `{"account":"` + home.sqid + `","app":"fresh"}`, http.StatusConflict, linkCopy(copyLD47, "app", "fresh")},
		{"absent", `{"account":"` + home.sqid + `","app":"absent"}`, http.StatusNotFound, linkCopy(copyLD43, "app", "absent", "account", home.sqid)},
	} {
		status, body := homeReq(t, home, http.MethodPost, "/api/cli/link/publications", op, c.body)
		if status != c.status || linkJSONErr(body) != c.want {
			t.Fatalf("publish %s = %d %s; want %d %q", c.app, status, body, c.status, c.want)
		}
	}
	if got := f.callLog(); len(got) != 0 {
		t.Fatalf("the serving console was called for a refused app: %v", got)
	}

	// The control: an ungated, running instance app publishes, under the
	// name asked for, and lands in the published set at its home host.
	status, body := homeReq(t, home, http.MethodPost, "/api/cli/link/publications", op, `{"app":"shop","name":"demo"}`)
	var out map[string]string
	if err := json.Unmarshal([]byte(body), &out); status != http.StatusCreated || err != nil ||
		out["app"] != "demo" || out["url"] != "https://demo.bab.apps.example.com" || out["home_app"] != "shop" || out["home_account"] != home.sqid {
		t.Fatalf("publish shop = %d %s", status, body)
	}
	got, err := homeRegistry(t, home).HomeLinkAppByName(homeTestLinkID, "demo")
	want := registry.HomeLinkApp{Name: "demo", HomeAccount: home.sqid, HomeApp: "shop", HomeHost: "shop.home.example.com"}
	if err != nil || got == nil || *got != want {
		t.Fatalf("HomeLinkAppByName(demo) = %+v, %v; want %+v", got, err, want)
	}
	if st := homeStatus(t, home, op); len(st.Apps) != 1 || st.Apps[0] != (homeLinkAppWire{App: "demo", HomeAccount: home.sqid, HomeApp: "shop", URL: "https://demo.bab.apps.example.com"}) {
		t.Fatalf("status apps = %+v", st.Apps)
	}
}

func TestHomeLostRotationRecovery(t *testing.T) {
	home := newHomeFixture(t)
	op := cliToken(t, home, "paul@keymail.dev", "code-home-lost")
	f := newFakeServing(t)
	linkHomeTo(t, home, f)
	// The serving console no longer accepts the stored credential (a
	// rotation whose answer was lost).
	f.mu.Lock()
	f.token = "a-key-home-never-saw"
	f.mu.Unlock()

	status, body := homeReq(t, home, http.MethodDelete, "/api/cli/link", op, "")
	if want := linkCopy(copyLD49, "console", f.srv.URL); status != http.StatusBadGateway || linkJSONErr(body) != want {
		t.Fatalf("remove = %d %s; want 502 %q", status, body, want)
	}
	if l, _ := homeRegistry(t, home).HomeLink(); l == nil {
		t.Fatal("a refused remove forgot the link")
	}
	if st := homeStatus(t, home, op); st.ServingError != linkCopy(copyLD49, "console", f.srv.URL) {
		t.Fatalf("status serving_error = %q", st.ServingError)
	}
	before := len(f.callLog())
	status, body = homeReq(t, home, http.MethodDelete, "/api/cli/link?local=1", op, "")
	if status != http.StatusOK {
		t.Fatalf("remove --local = %d %s", status, body)
	}
	if got := f.callLog(); len(got) != before {
		t.Fatalf("remove --local called the serving console: %v", got[before:])
	}
	if l, _ := homeRegistry(t, home).HomeLink(); l != nil {
		t.Fatalf("remove --local kept the link: %+v", l)
	}
	if st := homeStatus(t, home, op); st.Linked {
		t.Fatalf("status after remove --local = %+v", st)
	}
	// Not linked now: every other door says so.
	for _, d := range [][2]string{{http.MethodDelete, "/api/cli/link"}, {http.MethodPost, "/api/cli/link/rotate"},
		{http.MethodDelete, "/api/cli/link/publications/shop"}} {
		if status, body := homeReq(t, home, d[0], d[1], op, ""); status != http.StatusConflict || linkJSONErr(body) != copyLD42 {
			t.Fatalf("%s %s unlinked = %d %s; want 409 %q", d[0], d[1], status, body, copyLD42)
		}
	}
}

func TestHomeUnpublishDropsHomeSetFirst(t *testing.T) {
	home := newHomeFixture(t)
	op := cliToken(t, home, "paul@keymail.dev", "code-home-unpublish")
	f := newFakeServing(t)
	linkHomeTo(t, home, f)
	homeApp(t, home, "shop", registry.Route{Host: "shop.home.example.com", Kind: "instance", Status: "ready", Socket: "/run/carlos/shop.sock"})
	if status, body := homeReq(t, home, http.MethodPost, "/api/cli/link/publications", op, `{"app":"shop"}`); status != http.StatusCreated {
		t.Fatalf("publish = %d %s", status, body)
	}
	reg := homeRegistry(t, home)
	held, err := reg.HomeLink()
	if err != nil || held == nil {
		t.Fatal(held, err)
	}
	gen := held.ConnGen

	var seenAtDelete []registry.HomeLinkApp
	deletes := 0
	f.handle = func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodDelete && r.URL.Path == "/api/link/publications/shop" {
			deletes++
			apps, err := reg.HomeLinkApps()
			if err != nil {
				t.Error(err)
			}
			seenAtDelete = apps
		}
		return false
	}
	status, body := homeReq(t, home, http.MethodDelete, "/api/cli/link/publications/shop", op, "")
	if status != http.StatusOK {
		t.Fatalf("unpublish = %d %s", status, body)
	}
	if deletes != 1 {
		t.Fatalf("serving DELETE calls = %d; want 1", deletes)
	}
	if len(seenAtDelete) != 0 {
		t.Fatalf("the home set still held %v when the serving console was told", seenAtDelete)
	}
	if l, _ := reg.HomeLink(); l == nil || l.ConnGen != gen+1 {
		t.Fatalf("link after unpublish = %+v; want conn_gen %d", l, gen+1)
	}
	// Neither side holds it now.
	if status, body := homeReq(t, home, http.MethodDelete, "/api/cli/link/publications/shop", op, ""); status != http.StatusNotFound || linkJSONErr(body) != linkCopy(copyLD48, "app", "shop") {
		t.Fatalf("second unpublish = %d %s", status, body)
	}
	// Interrupted between the two: gone at home, still on the serving
	// console. Another unpublish finishes it there.
	f.mu.Lock()
	f.pubs["shop"] = true
	f.mu.Unlock()
	if status, body := homeReq(t, home, http.MethodDelete, "/api/cli/link/publications/shop", op, ""); status != http.StatusOK || deletes != 2 {
		t.Fatalf("finishing unpublish = %d %s (deletes %d)", status, body, deletes)
	}
}

// TestHomeUnpublishNormalisesTheName: unpublish takes a name as publish
// does, lower case (the serving console lower-cases what it publishes), so
// "carlos link unpublish Shop" takes shop down rather than answering
// LD-C48 (Fable final review).
func TestHomeUnpublishNormalisesTheName(t *testing.T) {
	home := newHomeFixture(t)
	op := cliToken(t, home, "paul@keymail.dev", "code-home-unpublish-case")
	f := newFakeServing(t)
	linkHomeTo(t, home, f)
	homeApp(t, home, "shop", registry.Route{Host: "shop.home.example.com", Kind: "instance", Status: "ready", Socket: "/run/carlos/shop.sock"})
	if status, body := homeReq(t, home, http.MethodPost, "/api/cli/link/publications", op, `{"app":"shop"}`); status != http.StatusCreated {
		t.Fatalf("publish = %d %s", status, body)
	}
	status, body := homeReq(t, home, http.MethodDelete, "/api/cli/link/publications/%20Shop%20", op, "")
	var out map[string]string
	if err := json.Unmarshal([]byte(body), &out); status != http.StatusOK || err != nil || out["app"] != "shop" {
		t.Fatalf("unpublish Shop = %d %s; want 200 for shop", status, body)
	}
	if apps, err := homeRegistry(t, home).HomeLinkApps(); err != nil || len(apps) != 0 {
		t.Fatalf("the home set after unpublish = %v, %v", apps, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pubs["shop"] {
		t.Fatal("the serving console still holds shop")
	}
}

func TestHomeLinkRemovePending(t *testing.T) {
	home := newHomeFixture(t)
	op := cliToken(t, home, "paul@keymail.dev", "code-home-pending")
	f := newFakeServing(t)
	linkHomeTo(t, home, f)
	f.remove = http.StatusAccepted

	status, body := homeReq(t, home, http.MethodDelete, "/api/cli/link", op, "")
	var out map[string]string
	_ = json.Unmarshal([]byte(body), &out)
	if status != http.StatusAccepted || out["revocation"] != "pending" || out["message"] != linkCopy(copyHomeLinkUnlinkPending, "console", f.srv.URL) {
		t.Fatalf("remove while pending = %d %s", status, body)
	}
	if l, _ := homeRegistry(t, home).HomeLink(); l == nil {
		t.Fatal("a pending remove forgot the link")
	}
	if st := homeStatus(t, home, op); !st.Linked || st.Revocation != "pending" {
		t.Fatalf("status = %+v; want linked, revocation pending", st)
	}
	// A fresh console on the same registry (the console restarted) still
	// reports the pending unlink, and its remove finishes it.
	fresh := newConsoleFixtureWith(t, consoleFixtureOptions{Tweak: func(c *Config) { c.Registry = home.regPath }})
	freshOp := cliToken(t, fresh, "paul@keymail.dev", "code-home-pending-fresh")
	if st := homeStatus(t, fresh, freshOp); !st.Linked || st.Revocation != "pending" {
		t.Fatalf("a fresh console's status = %+v; want linked, revocation pending", st)
	}
	f.mu.Lock()
	f.remove = 0
	f.mu.Unlock()
	status, body = homeReq(t, fresh, http.MethodDelete, "/api/cli/link", freshOp, "")
	if status != http.StatusOK {
		t.Fatalf("second remove = %d %s", status, body)
	}
	if l, _ := homeRegistry(t, home).HomeLink(); l != nil {
		t.Fatalf("the finished remove kept the link: %+v", l)
	}
	if st := homeStatus(t, home, op); st.Linked || st.Revocation != "" {
		t.Fatalf("status after remove = %+v", st)
	}
}

func TestHomeLinkTokenNeverReturned(t *testing.T) {
	home := newHomeFixture(t)
	op := cliToken(t, home, "paul@keymail.dev", "code-home-token")
	f := newFakeServing(t)
	homeApp(t, home, "shop", registry.Route{Host: "shop.home.example.com", Kind: "instance", Status: "ready", Socket: "/run/carlos/shop.sock"})

	var bodies []string
	send := func(method, path, body string) int {
		t.Helper()
		status, out := homeReq(t, home, method, path, op, body)
		bodies = append(bodies, out)
		return status
	}
	if status := send(http.MethodPost, "/api/cli/link/start", `{"to":"`+f.srv.URL+`"}`); status != http.StatusOK {
		t.Fatalf("start = %d", status)
	}
	if st := waitHomeStart(t, home, op); !st.Linked {
		t.Fatalf("not linked: %+v", st)
	}
	send(http.MethodGet, "/api/cli/link", "")
	send(http.MethodPost, "/api/cli/link/publications", `{"app":"shop"}`)
	send(http.MethodPost, "/api/cli/link/publications", `{"app":"shop"}`)
	send(http.MethodGet, "/api/cli/link", "")
	if status := send(http.MethodPost, "/api/cli/link/rotate", ""); status != http.StatusOK {
		t.Fatalf("rotate = %d", status)
	}
	if l, _ := homeRegistry(t, home).HomeLink(); l == nil || l.Token != "link-token-two" {
		t.Fatalf("after rotate the stored link is %+v", l)
	}
	send(http.MethodGet, "/api/cli/link", "")
	send(http.MethodDelete, "/api/cli/link/publications/shop", "")
	f.mu.Lock()
	f.remove = http.StatusAccepted
	f.mu.Unlock()
	send(http.MethodDelete, "/api/cli/link", "")
	send(http.MethodGet, "/api/cli/link", "")
	f.mu.Lock()
	f.remove = 0
	f.mu.Unlock()
	send(http.MethodDelete, "/api/cli/link", "")
	send(http.MethodGet, "/api/cli/link", "")

	if len(bodies) < 12 {
		t.Fatalf("only %d answers collected", len(bodies))
	}
	for i, b := range bodies {
		for _, tok := range []string{"link-token-one", "link-token-two"} {
			if strings.Contains(b, tok) {
				t.Fatalf("answer %d carries the link credential %q:\n%s", i, tok, b)
			}
		}
	}
}

// TestHomeLinkDoorsNeedSystemOperator: a person who is neither the ops
// account's owner nor a system operator gets the stranger's 404 at every
// home link door, and nothing reaches the serving console.
func TestHomeLinkDoorsNeedSystemOperator(t *testing.T) {
	home := newHomeFixture(t)
	f := newFakeServing(t)
	linkHomeTo(t, home, f)
	kim := cliToken(t, home, "kim@example.com", "code-home-kim")
	for _, d := range []struct{ method, path, body string }{
		{http.MethodPost, "/api/cli/link/start", `{"to":"` + f.srv.URL + `"}`},
		{http.MethodGet, "/api/cli/link", ""},
		{http.MethodPost, "/api/cli/link/publications", `{"app":"kass"}`},
		{http.MethodDelete, "/api/cli/link/publications/kass", ""},
		{http.MethodPost, "/api/cli/link/rotate", ""},
		{http.MethodDelete, "/api/cli/link", ""},
	} {
		status, _, _ := rawReq(t, d.method, home.ts.URL+d.path, kim, d.body)
		if status != http.StatusNotFound {
			t.Fatalf("%s %s as a member = %d; want 404", d.method, d.path, status)
		}
	}
	if got := f.callLog(); len(got) != 0 {
		t.Fatalf("the serving console was called: %v", got)
	}
	if l, _ := homeRegistry(t, home).HomeLink(); l == nil {
		t.Fatal("the link was removed")
	}
}

// TestHomeLinkClientFollowsNoRedirect: a redirect from the serving console
// is an answer, never followed, so the credential goes to no other host.
func TestHomeLinkClientFollowsNoRedirect(t *testing.T) {
	var elsewhere int
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		elsewhere++
		_, _ = io.WriteString(w, "{}")
	}))
	t.Cleanup(other.Close)
	f := newFakeServing(t)
	f.handle = func(w http.ResponseWriter, r *http.Request) bool {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
		return true
	}
	c := newLinkClient(f.srv.URL, "link-token-one")
	if _, err := c.Status(t.Context()); err == nil {
		t.Fatal("a redirect was taken as an answer")
	}
	if elsewhere != 0 {
		t.Fatal("the redirect was followed")
	}
	if c.httpc.Timeout != linkClientTimeout || linkClientTimeout != 30*time.Second {
		t.Fatalf("timeout = %v", c.httpc.Timeout)
	}
}

// ---- the claim census's probes for the home link doors ----------------------

// claimHomeServing gives the claim case's console a fake serving console
// (its URL in vars as <serving>) and a registry file that may hold a link
// credential. linked stores the link as an approved start would.
func claimHomeServing(t *testing.T, cx *claimCase, linked bool) *fakeServing {
	t.Helper()
	chmodHomeRegistry(t, cx.regPath, 0o640)
	f := newFakeServing(t)
	cx.vars["serving"] = f.srv.URL
	if linked {
		linkHomeTo(t, cx.consoleFixture, f)
	}
	return f
}

// claimHomePublishKass publishes bab/kass (its fixture route is a ready
// instance) under its own name, straight into the registry.
func claimHomePublishKass(t *testing.T, cx *claimCase) {
	t.Helper()
	if err := homeRegistry(t, cx.consoleFixture).PutHomeLinkApp(registry.HomeLinkApp{
		Name: "kass", HomeAccount: "bab", HomeApp: "kass", HomeHost: "kass.carlosapp.dev"}); err != nil {
		t.Fatal(err)
	}
}

// claimHomeLinkIs reports "" when the case's registry holds a link with
// token tok ("" for no link at all).
func claimHomeLinkIs(t *testing.T, cx *claimCase, tok string) string {
	t.Helper()
	l, err := homeRegistry(t, cx.consoleFixture).HomeLink()
	switch {
	case err != nil:
		return err.Error()
	case tok == "" && l != nil:
		return "the registry still holds the link"
	case tok != "" && (l == nil || l.Token != tok):
		return fmt.Sprintf("the registry's link is %+v, want one with the key %q", l, tok)
	}
	return ""
}

var claimHomeLinkReadProbes = map[string]claimProbe{
	"route GET /api/cli/link": claimAPIRead(func(t *testing.T, cx *claimCase) { claimHomeServing(t, cx, true) },
		"/api/cli/link", `"linked":true`, `"name":"shop-home"`),
}

var claimHomeLinkNonAppProbes = map[string]claimProbe{
	"route POST /api/cli/link/start": {
		setup: func(t *testing.T, cx *claimCase) {
			claimHomeServing(t, cx, false)
			cx.srv.homeLink.pollEvery = 20 * time.Millisecond
		},
		do:   claimAPIReply(http.MethodPost, "/api/cli/link/start", `{"to":"<serving>","name":"shop-home"}`),
		body: []string{`"user_code"`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			cx.srv.homeLink.polls.Wait()
			return claimHomeLinkIs(t, cx, "link-token-one")
		},
	},
	"route POST /api/cli/link/publications": {
		setup:  func(t *testing.T, cx *claimCase) { claimHomeServing(t, cx, true) },
		do:     claimAPIReply(http.MethodPost, "/api/cli/link/publications", `{"account":"bab","app":"kass"}`),
		status: http.StatusCreated,
		body:   []string{`"app":"kass"`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			a, err := homeRegistry(t, cx.consoleFixture).HomeLinkAppByName(homeTestLinkID, "kass")
			if err != nil || a == nil || a.HomeHost != "kass.carlosapp.dev" {
				return fmt.Sprintf("the published set holds %+v (%v)", a, err)
			}
			return ""
		},
	},
	"route DELETE /api/cli/link/publications/{name}": {
		setup: func(t *testing.T, cx *claimCase) {
			claimHomeServing(t, cx, true)
			claimHomePublishKass(t, cx)
		},
		do:   claimAPIReply(http.MethodDelete, "/api/cli/link/publications/kass", ""),
		body: []string{`"app":"kass"`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			if a, err := homeRegistry(t, cx.consoleFixture).HomeLinkAppByName(homeTestLinkID, "kass"); err != nil || a != nil {
				return fmt.Sprintf("the published set still holds %+v (%v)", a, err)
			}
			return ""
		},
	},
	"route POST /api/cli/link/rotate": {
		setup: func(t *testing.T, cx *claimCase) { claimHomeServing(t, cx, true) },
		do:    claimAPIReply(http.MethodPost, "/api/cli/link/rotate", ""),
		body:  []string{`"rotated":true`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			return claimHomeLinkIs(t, cx, "link-token-two")
		},
	},
	"route DELETE /api/cli/link": {
		setup: func(t *testing.T, cx *claimCase) { claimHomeServing(t, cx, true) },
		do:    claimAPIReply(http.MethodDelete, "/api/cli/link", ""),
		body:  []string{`"console":"`},
		effect: func(t *testing.T, cx *claimCase, r claimReply) string {
			return claimHomeLinkIs(t, cx, "")
		},
	},
}

// TestHomeStartSupersededAtTheLastMoment: request A's poll has its
// approval and is about to save when request B supersedes it. A saves
// nothing; B's link is the one kept.
func TestHomeStartSupersededAtTheLastMoment(t *testing.T) {
	home := newHomeFixture(t)
	op := cliToken(t, home, "paul@keymail.dev", "code-home-supersede")
	a, b := newFakeServing(t), newFakeServing(t)
	b.approve["token"], b.approve["link_id"], b.approve["account"] = "link-token-b", "ba9876543210", "cab"
	// B's request stays pending until A's save has been refused. A failing
	// run releases it too, so B's poll ends before the fixture waits.
	approveB := make(chan struct{})
	var releaseB sync.Once
	release := func() { releaseB.Do(func() { close(approveB) }) }
	t.Cleanup(release)
	// And ends the request in flight before the fake consoles close, so a
	// failing run fails rather than polling a closed server until expiry.
	t.Cleanup(func() {
		home.srv.homeLink.mu.Lock()
		defer home.srv.homeLink.mu.Unlock()
		if st := home.srv.homeLink.start; st != nil && st.cancel != nil {
			st.cancel()
		}
	})
	b.handle = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/auth/cli/poll" {
			return false
		}
		select {
		case <-approveB:
			return false
		default:
			writeJSON(w, http.StatusOK, map[string]any{"status": "pending"})
			return true
		}
	}
	var once sync.Once
	home.srv.homeLink.beforeSave = func(seq uint64) {
		once.Do(func() {
			// The barrier: A is approved and about to persist. B
			// supersedes it now, through the door.
			status, out := postJSON(t, home.ts.URL+"/api/cli/link/start", map[string]string{"to": b.srv.URL}, op)
			if status != http.StatusOK {
				t.Errorf("start B = %d %v", status, out)
			}
		})
	}
	if status, out := postJSON(t, home.ts.URL+"/api/cli/link/start", map[string]string{"to": a.srv.URL}, op); status != http.StatusOK {
		t.Fatalf("start A = %d %v", status, out)
	}
	// A's poll ends (saving nothing) once B superseded it.
	deadline := time.Now().Add(10 * time.Second)
	for !slicesContains(a.callLog(), "POST /auth/cli/poll") || !slicesContains(b.callLog(), "POST /auth/cli/start") {
		if time.Now().After(deadline) {
			t.Fatalf("A polled %v, B saw %v", a.callLog(), b.callLog())
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(300 * time.Millisecond) // A's save, had it not been refused, is done by now
	if l, _ := homeRegistry(t, home).HomeLink(); l != nil {
		t.Fatalf("the superseded request saved its link: %+v", l)
	}
	release()
	st := waitHomeStart(t, home, op)
	if !st.Linked || st.Console != b.srv.URL || st.Account != "cab" {
		t.Fatalf("status = %+v; want B's link", st)
	}
	l, err := homeRegistry(t, home).HomeLink()
	if err != nil || l == nil || l.ID != "ba9876543210" || l.Token != "link-token-b" || l.ServingURL != b.srv.URL {
		t.Fatalf("stored link = %+v, %v; want B's", l, err)
	}
}

func slicesContains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}
