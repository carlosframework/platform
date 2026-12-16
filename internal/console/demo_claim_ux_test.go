package console

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestDemoClaimUXProductionPages(t *testing.T) {
	s, _, b := claimSigninFixture(t)
	body := b.request("GET", "/demo/claim", nil).Body.String()
	for _, want := range []string{`class="claim-ticket`, `class="claim-clock"`, "Keep this app", "One sign-in, then straight back.", `data-working="Checking your email address…"`} {
		if !strings.Contains(body, want) {
			t.Errorf("email missing %q", want)
		}
	}
	b.login("shop@example.com", MethodEmail, true)
	a := claimAccount(t, s, 801, "shop@example.com", RoleOwner)
	s.cfg.PlanCatalog = examplePlanCatalog(t)
	body = b.request("GET", "/demo/claim", nil).Body.String()
	if !strings.Contains(body, `<span class="claim-usage">0 of 3 running</span>`) || !strings.Contains(body, `<span class="chip chip-health-ok">Has room</span>`) {
		t.Error("no capacity figure or status chip")
	}
	if w := b.post("/demo/claim/select", url.Values{"accountId": {a.Sqid}}); w.Code != 303 {
		t.Fatalf("select: %d %s", w.Code, w.Body)
	}
	for _, phase := range []string{"reserved", "copying", "verifying", "committed", "aborting", "aborted", "done"} {
		t.Run(phase, func(t *testing.T) {
			if _, err := s.store.db.Exec(`UPDATE demo_claim_ops SET phase=?`, phase); err != nil {
				t.Fatal(err)
			}
			body := b.request("GET", "/demo/claim", nil).Body.String()
			if !strings.Contains(body, `class="claim-ticket`) {
				t.Error("ticket lost after selection")
			}
			if phase == "done" {
				for _, want := range []string{demoClaimOpenConsole, `class="claim-open"`, "Still in the chat where you built it?", "No saved source for this app.", `data-state="claimed"`} {
					if !strings.Contains(body, want) {
						t.Errorf("result missing %q", want)
					}
				}
			}
			if phase == "aborting" && (!strings.Contains(body, "Nothing is lost.") || strings.Index(body, `<p id="claim-status"`) > strings.Index(body, `<div class="claim-transit"`)) {
				t.Error("missing recovery explanation")
			}
			if phase == "aborted" && (!strings.Contains(body, demoClaimAborted) || strings.Contains(body, `action="/demo/claim/retry"`)) {
				t.Error("status capability must not offer retry")
			}
		})
	}
}

// Reservation irreversibly narrows this cookie to one-operation status. Even
// an aborted op cannot reuse select; retry has no route or authority to grant.
func TestDemoClaimUXRetryRemainsClosed(t *testing.T) {
	for _, condition := range []string{"aborted", "no flow", "other session", "expired", "spent token", "not aborted", "stale step-up", "CSRF", "concurrent op", "admission", "membership"} {
		t.Run(condition, func(t *testing.T) {
			s, _, b := claimSigninFixture(t)
			b.login("shop@example.com", MethodEmail, true)
			a := claimAccount(t, s, 801, "shop@example.com", RoleOwner)
			if w := b.post("/demo/claim/select", url.Values{"accountId": {a.Sqid}}); w.Code != 303 {
				t.Fatal(w.Code)
			}
			query := `UPDATE demo_claim_ops SET phase='aborted'`
			if condition == "not aborted" || condition == "concurrent op" {
				query = `UPDATE demo_claim_ops SET phase='copying'`
			}
			if _, err := s.store.db.Exec(query); err != nil {
				t.Fatal(err)
			}
			switch condition {
			case "no flow":
				b.cookie = ""
			case "other session":
				b.login("other@example.com", MethodEmail, true)
			case "expired":
				_, _ = s.store.db.Exec(`UPDATE demo_claim_flows SET expires_at=1`)
			case "spent token":
				_, _ = s.store.db.Exec(`UPDATE demo_apps SET claim_token_hash=NULL`)
			case "stale step-up":
				b.login("shop@example.com", MethodEmail, false)
			case "CSRF":
				b.nonce = "wrong"
			case "admission":
				s.demoClaimTestEnabled = false
				s.cfg.Demo.ClaimEnabled = false
			case "membership":
				_, _ = s.store.db.Exec(`DELETE FROM memberships WHERE account_id=?`, a.ID)
			}
			for _, path := range []string{"/demo/claim/select", "/demo/claim/retry"} {
				w := b.post(path, url.Values{"accountId": {a.Sqid}})
				if w.Code < 400 {
					t.Fatalf("%s accepted status capability: %d", path, w.Code)
				}
			}
			if claimBrowserCount(t, s, "demo_claim_ops") != 1 {
				t.Fatal("second operation created")
			}
		})
	}
}

// demoClaimUXScenes are the headless claim UX scenes, in the order one browser
// runs them.
var demoClaimUXScenes = []string{"email", "code", "one", "many", "no-accounts", "new-account", "missing", "missing-link", "disabled", "copying", "starting", "unknown", "stopping", "aborted", "done", "fast", "motion", "expired", "kept", "taken-down", "invalid"}

// The headless claim UX is split across top-level tests so the CI gate can
// deal them to different shards. The "fast" and "motion" scenes replay the
// claim's real timing (the page's 3 s status poll, 650 ms a stage) at two
// widths, two themes and both motion settings, and took 80 s of the 106 s
// one browser run needed. Each test below runs its own browser over its own
// fixtures; between them they run every scene and every variant once.

func TestDemoClaimUXHeadless(t *testing.T) {
	var quick []string
	for _, name := range demoClaimUXScenes {
		if name != "fast" && name != "motion" {
			quick = append(quick, name)
		}
	}
	runDemoClaimUXHeadless(t, quick, nil, nil)
}

func TestDemoClaimUXHeadlessFast390(t *testing.T) {
	runDemoClaimUXHeadless(t, []string{"fast"}, []int{390}, nil)
}

func TestDemoClaimUXHeadlessFast1280(t *testing.T) {
	runDemoClaimUXHeadless(t, []string{"fast"}, []int{1280}, nil)
}

func TestDemoClaimUXHeadlessMotion390Light(t *testing.T) {
	runDemoClaimUXHeadless(t, []string{"motion"}, []int{390}, []string{"light"})
}

func TestDemoClaimUXHeadlessMotion390Dark(t *testing.T) {
	runDemoClaimUXHeadless(t, []string{"motion"}, []int{390}, []string{"dark"})
}

func TestDemoClaimUXHeadlessMotion1280Light(t *testing.T) {
	runDemoClaimUXHeadless(t, []string{"motion"}, []int{1280}, []string{"light"})
}

func TestDemoClaimUXHeadlessMotion1280Dark(t *testing.T) {
	runDemoClaimUXHeadless(t, []string{"motion"}, []int{1280}, []string{"dark"})
}

// runDemoClaimUXHeadless drives the named scenes in one headless Chromium.
// widths and themes, when set, narrow the fast and motion scenes' variants
// (testdata/demo_claim_browser.mjs); nil means all of them.
func runDemoClaimUXHeadless(t *testing.T, names []string, widths []int, themes []string) {
	t.Helper()
	chromium, err := exec.LookPath("chromium")
	if err != nil {
		t.Skip("no Chromium")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	type scene struct {
		Name, URL, Cookie, Session, State, Text string
		Widths                                  []int    `json:",omitempty"`
		Themes                                  []string `json:",omitempty"`
	}
	var scenes []scene
	for _, name := range names {
		s, _, b := claimSigninFixture(t)
		s.consoleMail = &fakeConsoleMail{ready: true}
		state := "proof"
		if name == "code" {
			if w := b.post("/demo/claim/prove", url.Values{"email": {"reader@example.com"}}); w.Code != 303 {
				t.Fatal(w.Code)
			}
		}
		phase := map[string]string{"copying": "copying", "starting": "verifying", "unknown": "future-phase", "stopping": "aborting", "aborted": "aborted", "done": "done", "fast": "copying", "motion": "future-phase"}[name]
		if phase != "" || name == "one" || name == "many" || name == "no-accounts" {
			b.login("shop@example.com", MethodEmail, true)
			role := RoleOwner
			if name == "no-accounts" {
				role = "viewer"
				state = "no_accounts"
			}
			a := claimChoiceAccount(t, s, 801, "shop@example.com", role)
			if name == "many" {
				claimAccount(t, s, 802, "shop@example.com", RoleOwner)
				claimChoiceAccount(t, s, 803, "shop@example.com", "viewer")
			}
			s.cfg.PlanCatalog = examplePlanCatalog(t)
			if phase != "" {
				if w := b.post("/demo/claim/select", url.Values{"accountId": {a.Sqid}}); w.Code != 303 {
					t.Fatal(w.Code)
				}
				if _, err := s.store.db.Exec(`UPDATE demo_claim_ops SET phase=?`, phase); err != nil {
					t.Fatal(err)
				}
				state, _ = demoClaimProgressStep(phase)
			}
		}
		if name == "new-account" {
			b.login("shop@example.com", MethodEmail, true)
		}
		if name == "missing" || name == "missing-link" {
			b.cookie = ""
			state = "missing"
		}
		if name == "disabled" {
			s.demoClaimTestEnabled = false
			s.cfg.Demo.ClaimEnabled = false
			state = "disabled"
		}
		suffix, message := "", ""
		reasons := map[string]string{"expired": demoClaimExpired, "kept": demoClaimAlreadyKept, "taken-down": demoClaimTakenDown, "invalid": demoClaimLinkBroken}
		if text, ok := reasons[name]; ok {
			raw, err := randomToken()
			if err != nil {
				t.Fatal(err)
			}
			if name != "invalid" {
				decoded, _ := base64.RawURLEncoding.DecodeString(raw)
				hash := sha256.Sum256(decoded)
				reason := name
				if reason == "taken-down" {
					reason = "operator"
				}
				if _, err = s.store.db.Exec(`INSERT INTO demo_spent_tokens(hash,reason,spent_at) VALUES(?,?,?)`, hash[:], reason, time.Now().Unix()); err != nil {
					t.Fatal(err)
				}
			}
			// Keep an existing unrelated flow: a refused new fragment must clear its UI.
			b.session = ""
			suffix = "#" + raw
			message = text
			state = "missing"
		}
		fast := name == "fast"
		ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if name == "motion" && r.Method == http.MethodPost && r.URL.Path == "/__test_claim_phase" {
				phase := r.URL.Query().Get("phase")
				switch phase {
				case "future-phase", "copying", "verifying", "aborting":
				default:
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if _, err := s.store.db.Exec(`UPDATE demo_claim_ops SET phase=?`, phase); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
				w.WriteHeader(http.StatusNoContent)
				return
			}
			if fast && r.URL.Path == "/demo/claim" && r.URL.Query().Has("replay") {
				if _, err := s.store.db.Exec(`UPDATE demo_claim_ops SET phase='copying'`); err != nil {
					t.Error(err)
				}
			}
			if fast && r.URL.Path == "/demo/claim/status" {
				if _, err := s.store.db.Exec(`UPDATE demo_claim_ops SET phase='done'`); err != nil {
					t.Error(err)
				}
			}
			s.mux.ServeHTTP(w, r)
		}))
		t.Cleanup(ts.Close)
		s.cfg.Origin = "http://" + ts.Listener.Addr().String()
		ts.Start()
		scenes = append(scenes, scene{name, ts.URL + "/demo/claim" + suffix, b.cookie, b.session, state, message, widths, themes})
	}
	encoded, err := json.Marshal(scenes)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "testdata/demo_claim_browser.mjs", chromium, t.TempDir(), string(encoded), os.Getenv("CARLOS_DEMO_CLAIM_SCREENSHOTS"))
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("UX browser: %v\n%s", err, output)
	}
	t.Log(string(output))
}
