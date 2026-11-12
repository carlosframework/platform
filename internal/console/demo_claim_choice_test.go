package console

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

func TestDemoClaimChoiceRendering(t *testing.T) {
	for _, n := range []int{0, 1, 3} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			s, _, token := claimTestServer(t)
			b := newClaimBrowser(t, s, token)
			b.login("shop@example.com", MethodEmail, true)
			for i := 0; i < n; i++ {
				claimAccount(t, s, int64(501+i), "shop@example.com", RoleOwner)
			}
			s.cfg.AppsDomain = "apps.example.com"
			d, err := s.store.LookupDemoToken(t.Context(), token)
			if err != nil {
				t.Fatal(err)
			}
			body := b.request("GET", "/demo/claim", nil).Body.String()
			for _, want := range []string{d.Name, d.Host, `class="claim-ticket`, `class="claim-clock"`} {
				if !strings.Contains(body, want) {
					t.Errorf("missing %q", want)
				}
			}
			if strings.Contains(body, "<select") {
				t.Error("old select remains")
			}
			if n == 0 && !strings.Contains(body, `name="create" value="1"`) {
				t.Error("missing new account path")
			}
			if n == 1 && (!strings.Contains(body, "This goes into shop") || !strings.Contains(body, `type="hidden" name="accountId"`) || strings.Contains(body, `type="radio"`)) {
				t.Error("single account is not implicit")
			}
			if n > 1 && (strings.Count(body, `type="radio"`) != n || !strings.Contains(body, "<fieldset") || !strings.Contains(body, "<legend>")) {
				t.Error("missing native radio group")
			}
			text := regexp.MustCompile(`<[^>]*>`).ReplaceAllString(body, "")
			accts, _ := s.store.AccountsFor("shop@example.com")
			for _, a := range accts {
				if strings.Contains(text, a.Sqid) {
					t.Errorf("sqid visible: %s", a.Sqid)
				}
			}
			if strings.Contains(body, "apps and instances") {
				t.Error("plans off must omit room")
			}
		})
	}
}

func TestDemoClaimStatusDoor(t *testing.T) {
	s, op, _ := claimTransferFixture(t)
	raw, _ := randomToken()
	if err := s.store.attachDemoClaimBrowser(t.Context(), raw, claimFlow{Hash: op.FlowHash, ExpiresAt: time.Now().Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	s.demoClaimTestEnabled = false
	s.cfg.Demo.ClaimEnabled = false
	s.cfg.Releases = claimNoRemoteStore{}
	request := func(cookie, path, site string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Sec-Fetch-Site", site)
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: demoClaimBrowserCookie, Value: cookie})
		}
		w := httptest.NewRecorder()
		s.mux.ServeHTTP(w, r)
		return w
	}
	for _, tc := range []struct {
		phase, state string
		step         int
	}{{"reserved", "claiming", 1}, {"freezing", "claiming", 1}, {"copying", "claiming", 1}, {"verifying", "claiming", 2}, {"committed", "claiming", 2}, {"done", "claimed", 3}, {"aborted", "aborted", 0}, {"aborting", "stopping", 0}, {"future-phase", "claiming", 0}} {
		if _, err := s.store.db.Exec(`UPDATE demo_claim_ops SET phase=? WHERE id=?`, tc.phase, op.ID); err != nil {
			t.Fatal(err)
		}
		w := request(raw, "/demo/claim/status", "same-origin")
		var got map[string]any
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &got) != nil {
			t.Fatalf("%s: %d %s", tc.phase, w.Code, w.Body)
		}
		if got["state"] != tc.state || got["step"] != float64(tc.step) {
			t.Errorf("%s: %v", tc.phase, got)
		}
		page := request(raw, "/demo/claim", "same-origin").Body.String()
		if tc.step == 0 {
			if strings.Contains(page, `aria-current="step"`) {
				t.Errorf("%s marks a progress step", tc.phase)
			}
			if tc.state != "aborted" && !strings.Contains(page, `id="claim-progress"`) {
				t.Errorf("%s lost polling", tc.phase)
			}
		}
		if tc.state == "stopping" && !strings.Contains(page, demoClaimStopping) {
			t.Error("missing stopping explanation")
		}
		want := 2
		if tc.state == "claiming" {
			// Only a claiming payload says whether the commit has happened.
			want = 3
			if got["committed"] != (tc.phase == "committed") {
				t.Errorf("%s: committed = %v", tc.phase, got["committed"])
			}
		}
		if tc.phase == "done" {
			want = 3
			if got["url"] != "https://"+op.Target.Host {
				t.Error("missing app URL")
			}
		}
		if len(got) != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("unexpected payload or cache: %v", got)
		}
	}
	for _, tc := range []struct {
		cookie, path, site string
		code               int
	}{{"", "/demo/claim/status", "same-origin", 401}, {"wrong", "/demo/claim/status", "same-origin", 401}, {raw, "/demo/claim/status?operationId=other", "same-origin", 400}, {raw, "/demo/claim/status", "cross-site", 403}, {raw, "/demo/claim/status", "same-site", 403}} {
		if w := request(tc.cookie, tc.path, tc.site); w.Code != tc.code {
			t.Errorf("%s %s: %d want %d", tc.path, tc.site, w.Code, tc.code)
		}
	}
	// An operation alone is not sufficient: the cookie must have been
	// promoted to status purpose and both lifetimes must still be valid.
	for _, q := range []string{
		`UPDATE demo_claim_browsers SET purpose='demo-claim-browser'`,
		`UPDATE demo_claim_browsers SET purpose='demo-claim-status',expires_at=1`,
		`UPDATE demo_claim_browsers SET expires_at=9999999999`,
	} {
		if _, err := s.store.db.Exec(q); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(q, "9999999999") {
			if _, err := s.store.db.Exec(`UPDATE demo_claim_ops SET source_expires_at=1`); err != nil {
				t.Fatal(err)
			}
		}
		if w := request(raw, "/demo/claim/status", "same-origin"); w.Code != 401 {
			t.Errorf("expired or wrong-purpose capability accepted: %d", w.Code)
		}
	}

}

// Any accidental remote operation panics, including a newly added Store method.
type claimNoRemoteStore struct{ release.Store }

// List allows one read, on purpose: the claim listing a claimed app's URL is
// shown through (canonical.go, account subdomains spec §4.8: the name URL
// where the account has a subdomain), answered as a deployment with no
// claims. Every other listing still panics.
func (claimNoRemoteStore) List(_ context.Context, prefix string) ([]string, error) {
	if prefix == domains.ClaimsPrefix {
		return nil, nil
	}
	panic("claimNoRemoteStore: List " + prefix)
}

type claimRoomStore struct {
	release.Store
	calls atomic.Int32
	fail  bool
}

func (s *claimRoomStore) List(ctx context.Context, prefix string) ([]string, error) {
	s.calls.Add(1)
	if s.fail {
		return nil, errors.New("count unavailable")
	}
	return s.Store.List(ctx, prefix)
}

func TestDemoClaimChoiceRoom(t *testing.T) {
	for _, tc := range []struct {
		name         string
		role         string
		instances    int
		plans, fail  bool
		reason, room string
	}{
		{"fits exactly", RoleOwner, 0, true, false, "", "Has room"},
		{"needs two slots", RoleMember, 1, true, false, demoClaimNoRoom, ""},
		{"full", RoleOwner, 2, true, false, demoClaimFull, ""},
		{"over limit", RoleOwner, 3, true, false, demoClaimFull, ""},
		{"role", "viewer", 0, true, false, demoClaimRoleDenied, ""},
		{"role at limit", "viewer", 2, true, false, demoClaimRoleDenied, ""},
		{"plans off", RoleOwner, 1, false, false, "", ""},
		{"count failed", RoleOwner, 1, true, true, "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, token := claimTestServer(t)
			b := newClaimBrowser(t, s, token)
			b.login("shop@example.com", MethodEmail, true)
			a := claimChoiceAccount(t, s, 501, "shop@example.com", tc.role)
			if _, err := s.store.CreateAppIn(a.ID, "shop", "shop@example.com", time.Now()); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < tc.instances; i++ {
				if _, err := s.cfg.Releases.Put(t.Context(), provision.RecordKey(a.Sqid, "shop", fmt.Sprintf("shop%d.example.com", i)), []byte(`{}`), ""); err != nil {
					t.Fatal(err)
				}
			}
			if tc.plans {
				s.cfg.PlanCatalog = examplePlanCatalog(t)
			}
			spy := &claimRoomStore{Store: s.cfg.Releases, fail: tc.fail}
			s.cfg.Releases = spy
			w := b.request("GET", "/demo/claim", nil)
			body := w.Body.String()
			if w.Code != 200 {
				t.Fatal(w.Code)
			}
			if tc.reason != "" {
				if !strings.Contains(body, tc.reason) || !strings.Contains(body, `value="`+a.Sqid+`" disabled`) || strings.Contains(body, `action="/demo/claim/select"`) {
					t.Error("ineligible account not disabled with its reason")
				}
				if !strings.Contains(body, "You are signed in as") || !regexp.MustCompile(`<span class="chip chip-(stale|env)">`+regexp.QuoteMeta(tc.reason)+`</span>`).MatchString(body) {
					t.Error("no_accounts missing identity or status chip")
				}
				note := map[string]string{demoClaimNoRoom: demoClaimNoRoomNote, demoClaimRoleDenied: demoClaimRoleDeniedNote}[tc.reason]
				if note != "" && !strings.Contains(body, `<span class="claim-row-note">`+note+"</span>") {
					t.Errorf("ineligible row missing its note %q", note)
				}
			} else if !strings.Contains(body, `type="hidden" name="accountId" value="`+a.Sqid+`"`) {
				t.Error("eligible account lost")
			}
			choice := s.demoClaimAccountView(t.Context(), *a, true)
			if choice.Room != tc.room || choice.Reason != tc.reason {
				t.Errorf("room/reason = %q / %q; want %q / %q", choice.Room, choice.Reason, tc.room, tc.reason)
			}
			if tc.room != "" && strings.Count(body, ">"+tc.room+"<") != 1 {
				t.Errorf("single account must show exactly one %q line", tc.room)
			}
			counted := tc.plans && !tc.fail && tc.role != "viewer"
			if usage := fmt.Sprintf(demoClaimUsageOf, tc.instances+1, 3); counted != strings.Contains(body, `<span class="claim-usage">`+usage+"</span>") {
				t.Errorf("usage %q shown = %v, want %v", usage, !counted, counted)
			}
			if !counted && strings.Contains(body, `class="claim-usage"`) {
				t.Error("uncounted account shows a usage figure")
			}
			if tc.reason != "" && strings.Count(body, ">"+tc.reason+"<") != 1 {
				t.Error("status chip must appear once")
			}
			if (!tc.plans || tc.role == "viewer") && spy.calls.Load() != 0 {
				t.Error("plans off or role-disabled account read store")
			}
			if tc.plans && !tc.fail && tc.role != "viewer" {
				if !strings.Contains(body, `<span class="chip chip-env">Free</span>`) {
					t.Error("missing plan")
				}
				if isPlanCap(s.checkRunningThings(t.Context(), a, 2)) != (tc.instances >= 1) {
					t.Error("hint differs from reservation")
				}
			}
			// HEAD renders no capacity hint and does not count.
			spy.calls.Store(0)
			b.request("HEAD", "/demo/claim", nil)
			if spy.calls.Load() != 0 {
				t.Error("HEAD counted")
			}
			b.session = ""
			spy.calls.Store(0)
			b.request("GET", "/demo/claim", nil)
			if spy.calls.Load() != 0 {
				t.Error("signed out counted")
			}
			b.login("shop@example.com", MethodEmail, true)
			b.cookie = "missing"
			spy.calls.Store(0)
			b.request("GET", "/demo/claim", nil)
			if spy.calls.Load() != 0 {
				t.Error("missing intent counted")
			}
		})
	}
}

func TestDemoClaimChoiceSingleWithIneligible(t *testing.T) {
	s, _, token := claimTestServer(t)
	b := newClaimBrowser(t, s, token)
	b.login("shop@example.com", MethodEmail, true)
	a := claimAccount(t, s, 501, "shop@example.com", RoleMember)
	d := claimChoiceAccount(t, s, 502, "shop@example.com", "viewer")
	body := b.request("GET", "/demo/claim", nil).Body.String()
	for _, want := range []string{`type="hidden" name="accountId" value="` + a.Sqid + `"`, `type="radio" name="accountId" value="` + d.Sqid + `" disabled`, "This goes into shop", "Keep in shop", demoClaimRoleDenied} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	if strings.Count(body, `type="radio"`) != 1 {
		t.Error("eligible single account has a choice UI")
	}
}

func TestDemoClaimChoiceCSP(t *testing.T) {
	s, _, token := claimTestServer(t)
	b := newClaimBrowser(t, s, token)
	w := b.request("GET", "/demo/claim", nil)
	body := w.Body.String()
	styles := regexp.MustCompile(`(?s)<style>(.*?)</style>`).FindAllStringSubmatch(body, -1)
	hashes := []string{}
	for _, style := range styles {
		sum := sha256.Sum256([]byte(style[1]))
		hashes = append(hashes, "'sha256-"+base64.StdEncoding.EncodeToString(sum[:])+"'")
	}
	formAction := "'self'"
	if origin := s.km.Origin(); origin != "" {
		formAction += " " + origin
	}
	want := "default-src 'none'; script-src 'self'; connect-src 'self'; style-src " + strings.Join(hashes, " ") + "; form-action " + formAction + "; frame-ancestors 'none'; base-uri 'none'"
	if w.Header().Get("Content-Security-Policy") != want {
		t.Fatalf("policy changed: %s", w.Header().Get("Content-Security-Policy"))
	}
	if strings.Contains(body, ` style="`) || strings.Count(body, "<script") != 1 {
		t.Error("inline style or extra script")
	}
}

func TestDemoClaimStatusDoorCredentials(t *testing.T) {
	s, _, token := claimTestServer(t)
	b := newClaimBrowser(t, s, token)
	send := func(path, cookie, origin, site string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", path, nil)
		r.Header.Set("Origin", origin)
		r.Header.Set("Sec-Fetch-Site", site)
		r.AddCookie(&http.Cookie{Name: demoClaimBrowserCookie, Value: cookie})
		w := httptest.NewRecorder()
		s.mux.ServeHTTP(w, r)
		return w
	}
	if w := send("/demo/claim/status", b.cookie, "", "same-origin"); w.Code != 401 {
		t.Fatal("intent cookie authorized status", w.Code)
	}
	if w := send("/demo/claim/status", b.cookie, "https://other.example.com", "same-origin"); w.Code != 403 {
		t.Fatal("foreign origin authorized", w.Code)
	}
	if w := send("/demo/claim/status", b.cookie, "", ""); w.Code != 403 {
		t.Fatal("missing origin evidence authorized", w.Code)
	}
	other := newClaimBrowser(t, s, token)
	b.login("shop@example.com", MethodEmail, true)
	if w := b.post("/demo/claim/select", url.Values{"create": {"1"}}); w.Code != 303 {
		t.Fatal(w.Code, w.Body)
	}
	// Cookie-only and cookie-as-Bearer never authorize an agent endpoint.
	for _, bearer := range []bool{false, true} {
		for _, path := range []string{"/api/demo/claims", "/api/demo/claims/verify", "/api/demo/claims/select", "/api/demo/claims/status"} {
			method := "POST"
			if strings.HasSuffix(path, "/status") {
				method = "GET"
			}
			payload, _ := json.Marshal(map[string]string{"flowToken": b.cookie, "claimToken": b.cookie, "email": "shop@example.com"})
			if path != "/api/demo/claims" {
				payload, _ = json.Marshal(map[string]string{"flowToken": b.cookie})
				if strings.HasSuffix(path, "/verify") {
					payload, _ = json.Marshal(map[string]string{"flowToken": b.cookie, "code": "000000"})
				}
			}
			r := httptest.NewRequest(method, path, bytes.NewReader(payload))
			r.Header.Set("Content-Type", "application/json")
			r.AddCookie(&http.Cookie{Name: demoClaimBrowserCookie, Value: b.cookie})
			if bearer {
				r.Header.Set("Authorization", "Bearer "+b.cookie)
			}
			w := httptest.NewRecorder()
			s.mux.ServeHTTP(w, r)
			if w.Code != 401 {
				t.Errorf("agent %s bearer=%v: %d", path, bearer, w.Code)
			}
		}
	}
	// A valid cookie for an unrelated live intent cannot read this operation.
	if w := send("/demo/claim/status", other.cookie, "", "same-origin"); w.Code != 401 {
		t.Fatal("other intent read operation", w.Code)
	}
}

func claimChoiceAccount(t *testing.T, s *Server, id int64, person, role string) *Account {
	t.Helper()
	a := claimAccount(t, s, id, person, RoleMember)
	if _, err := s.store.db.Exec(`UPDATE memberships SET role=? WHERE account_id=? AND address=?`, role, id, person); err != nil {
		t.Fatal(err)
	}
	a.Role = role
	return a
}

func TestDemoClaimProgressAndOutcome(t *testing.T) {
	for _, state := range []string{"claiming", "claimed"} {
		t.Run(state, func(t *testing.T) {
			var rendered bytes.Buffer
			address := "https://a-long-permanent-app-name.account.apps.example.com"
			copy := demoClaimBrowserCopy()
			copy["completeHeading"] = "example is yours"
			if err := demoClaimPageTemplate.ExecuteTemplate(&rendered, "demo_claim.html", demoClaimPageData{Copy: copy, State: state, Step: 2, URL: address, ConsoleURL: "/a/k3x9/apps/example", DeadlineIn: "240", DemoName: "example", DemoHost: "example-demo.example.com"}); err != nil {
				t.Fatal(err)
			}
			body := rendered.String()
			if state == "claiming" {
				if !strings.Contains(body, `id="claim-status" class="claim-sr-only" role="status" aria-live="polite"`) || !strings.Contains(body, "#claim .claim-sr-only") {
					t.Error("live status must use the scoped screen-reader-only class")
				}
				if !strings.Contains(body, `aria-current="step">`) || !strings.Contains(body, `<strong>Starting your app</strong>`) || !regexp.MustCompile(`data-step="2" data-hints="[^"]+" aria-current="step"`).MatchString(body) {
					t.Error("current step is not marked")
				}
				for _, want := range []string{`data-deadline-in="240"`, `role="progressbar"`, `id="claim-stuck"`, `id="claim-elapsed"`, demoClaimStuckHeading} {
					if !strings.Contains(body, want) {
						t.Errorf("progress view missing %q", want)
					}
				}
			} else {
				if !strings.Contains(body, `<h1 id="claim-heading" tabindex="-1">example is yours</h1>`) || strings.Contains(body, demoClaimComplete) {
					t.Error("outcome must appear once, as the heading")
				}
				// Two actions: the app in the console, and the live address as
				// its own link opening a new tab, shown once.
				if !strings.Contains(body, `<a class="btn claim-console" href="/a/k3x9/apps/example">`+demoClaimOpenConsole+`</a>`) {
					t.Error("missing the console action")
				}
				link := regexp.MustCompile(`<a class="claim-open" href="([^"]+)" target="_blank" rel="noopener noreferrer"><span class="claim-open-address">([^<]+)</span><svg[^>]*aria-hidden="true"`).FindStringSubmatch(body)
				if len(link) != 3 || link[1] != address || link[2] != address || !strings.Contains(body, demoClaimOpensNewTab) {
					t.Error("result link must display the permanent address with an external-link icon")
				}
				if strings.Count(body, ">"+address+"<") != 2 || strings.Contains(body, "claim-result-address") {
					t.Error("permanent address must show in the ticket and the action row only")
				}
			}
		})
	}
}

type claimBlockingRoomStore struct {
	release.Store
	calls atomic.Int32
}

func (s *claimBlockingRoomStore) List(ctx context.Context, prefix string) ([]string, error) {
	s.calls.Add(1)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(3 * time.Second):
		return nil, errors.New("test safety timeout")
	}
}

func TestDemoClaimRoomBudget(t *testing.T) {
	for _, n := range []int{2, 22} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			s, _, token := claimTestServer(t)
			b := newClaimBrowser(t, s, token)
			b.login("shop@example.com", MethodEmail, true)
			for i := 0; i < n; i++ {
				a := claimAccount(t, s, int64(501+i), "shop@example.com", RoleOwner)
				if _, err := s.store.CreateAppIn(a.ID, "shop", "shop@example.com", time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			s.cfg.PlanCatalog = examplePlanCatalog(t)
			blocking := &claimBlockingRoomStore{Store: s.cfg.Releases}
			counting := &claimRoomStore{Store: s.cfg.Releases}
			if n == 2 {
				s.cfg.Releases = blocking
			} else {
				s.cfg.Releases = counting
			}
			start := time.Now()
			w := b.request("GET", "/demo/claim", nil)
			elapsed := time.Since(start)
			if w.Code != 200 {
				t.Fatal(w.Code)
			}
			body := w.Body.String()
			if strings.Count(body, ` required`) != n {
				t.Error("budget omitted eligible accounts")
			}
			if n == 2 {
				if elapsed > 2700*time.Millisecond {
					t.Errorf("page exceeded shared 2s budget: %v", elapsed)
				}
				if blocking.calls.Load() != 1 {
					t.Errorf("counted after deadline: %d", blocking.calls.Load())
				}
				if strings.Contains(body, ">Has room<") {
					t.Error("unverified room hint")
				}
			} else {
				if counting.calls.Load() != 20 {
					t.Errorf("counted %d accounts, want 20", counting.calls.Load())
				}
				if strings.Count(body, ">Has room<") != 20 {
					t.Error("wrong number of room hints")
				}
			}
		})
	}
}

func TestDemoClaimChoiceAdmissionAndExemption(t *testing.T) {
	for _, exempt := range []bool{false, true} {
		t.Run(fmt.Sprint(exempt), func(t *testing.T) {
			s, _, token := claimTestServer(t)
			b := newClaimBrowser(t, s, token)
			b.login("shop@example.com", MethodEmail, true)
			a := claimAccount(t, s, 501, "shop@example.com", RoleOwner)
			s.cfg.PlanCatalog = examplePlanCatalog(t)
			if exempt {
				s.store.planExemptID = a.ID
			} else {
				s.demoClaimTestEnabled = false
				s.cfg.Demo.ClaimEnabled = false
			}
			spy := &claimRoomStore{Store: s.cfg.Releases}
			s.cfg.Releases = spy
			if _, err := s.store.CreateAppIn(a.ID, "shop", "shop@example.com", time.Now()); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 2; i++ {
				if _, err := spy.Put(t.Context(), provision.RecordKey(a.Sqid, "shop", fmt.Sprintf("shop%d.example.com", i)), []byte("{}"), ""); err != nil {
					t.Fatal(err)
				}
			}
			body := b.request("GET", "/demo/claim", nil).Body.String()
			if spy.calls.Load() != 0 {
				t.Error("counted unavailable or exempt account")
			}
			if strings.Contains(body, `<span class="chip chip-env">Free</span>`) {
				t.Error("false plan label")
			}
			if !exempt && (!strings.Contains(body, "<p>unavailable</p>") || strings.Contains(body, demoClaimNoEligibleAccount)) {
				t.Error("admission-off state replaced by account refusal")
			}
		})
	}
}

func TestDemoClaimChoicePrivacy(t *testing.T) {
	s, _, token := claimTestServer(t)
	b := newClaimBrowser(t, s, token)
	b.login("shop@example.com", MethodEmail, true)
	a := claimAccount(t, s, 501, "shop@example.com", RoleOwner)
	if _, err := s.store.db.Exec(`UPDATE accounts SET name='Private account name' WHERE id=?`, a.ID); err != nil {
		t.Fatal(err)
	}
	b.session = ""
	body := b.request("GET", "/demo/claim", nil).Body.String()
	if strings.Contains(body, "Private account name") || strings.Contains(body, a.Sqid) {
		t.Error("signed-out account leak")
	}
	if _, err := s.store.db.Exec(`UPDATE demo_claim_flows SET person='someone-else@example.com'`); err != nil {
		t.Fatal(err)
	}
	b.login("shop@example.com", MethodEmail, true)
	body = b.request("GET", "/demo/claim", nil).Body.String()
	if strings.Contains(body, `<div class="claim-summary">`) || strings.Contains(body, "Private account name") {
		t.Error("another person's proved flow revealed summary or accounts")
	}
}

// A sponsored account's "unlimited" limit is a sentinel (sponsorMost). The
// picker shows how many things run, never the sentinel and never a meter
// that would sit empty against it.
func TestDemoClaimChoiceUnlimitedUsage(t *testing.T) {
	s, _, token := claimTestServer(t)
	b := newClaimBrowser(t, s, token)
	b.login("shop@example.com", MethodEmail, true)
	a := claimAccount(t, s, 501, "shop@example.com", RoleOwner)
	claimAccount(t, s, 502, "shop@example.com", RoleOwner)
	s.cfg.PlanCatalog = examplePlanCatalog(t)
	unlimited := sponsorUnlimited()
	if _, err := s.store.SetAccountPlan(a.ID, "personal", nil, 0, PlanSourceSponsored, &unlimited, "test", "ops@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.store.CreateAppIn(a.ID, "shop", "shop@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	if choice := s.demoClaimAccountView(t.Context(), *a, true); choice.Limit != sponsorMost || choice.Usage != fmt.Sprintf(demoClaimUsage, 1) || choice.Status != demoClaimHasRoom {
		t.Fatalf("sponsored choice = %+v", choice)
	}
	body := b.request("GET", "/demo/claim", nil).Body.String()
	for _, banned := range []string{fmt.Sprint(int64(sponsorMost)), "<meter", "claim-slots"} {
		if strings.Contains(body, banned) {
			t.Errorf("sponsored account renders %q", banned)
		}
	}
	if !strings.Contains(body, `<span class="claim-usage">1 running</span>`) || !strings.Contains(body, `<span class="claim-usage">0 of 3 running</span>`) {
		t.Error("rows lack their usage figures")
	}
	for _, c := range []struct {
		used, limit int
		want        string
	}{{17, sponsorMost, "17 running"}, {3, 5, "3 of 5 running"}, {0, 0, ""}} {
		if got := demoClaimUsageText(c.used, c.limit); got != c.want {
			t.Errorf("usage(%d, %d) = %q, want %q", c.used, c.limit, got, c.want)
		}
	}
}

// Past demoClaimSearchFrom accounts the list gets a search box (hidden until
// the script shows it); rows that can take the demo come first, each group
// in its original order.
func TestDemoClaimChoiceSearchAndOrder(t *testing.T) {
	for _, n := range []int{demoClaimSearchFrom, demoClaimSearchFrom + 1} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			s, _, token := claimTestServer(t)
			b := newClaimBrowser(t, s, token)
			b.login("shop@example.com", MethodEmail, true)
			var want, viewers []string
			for i := 0; i < n; i++ {
				role := RoleOwner
				if i%3 == 0 {
					role = "viewer"
				}
				a := claimChoiceAccount(t, s, int64(501+i), "shop@example.com", role)
				if role == "viewer" {
					viewers = append(viewers, a.Sqid)
				} else {
					want = append(want, a.Sqid)
				}
			}
			want = append(want, viewers...)
			body := b.request("GET", "/demo/claim", nil).Body.String()
			var got []string
			for _, m := range regexp.MustCompile(`type="radio" name="accountId" value="([^"]+)"`).FindAllStringSubmatch(body, -1) {
				got = append(got, m[1])
			}
			if strings.Join(got, ",") != strings.Join(want, ",") {
				t.Errorf("row order %v, want %v", got, want)
			}
			searchable := n > demoClaimSearchFrom
			if strings.Contains(body, `<p class="claim-search" hidden><input type="search" id="claim-search"`) != searchable || strings.Contains(body, `id="claim-search-empty"`) != searchable {
				t.Errorf("search box shown = %v, want %v", !searchable, searchable)
			}
			if searchable && regexp.MustCompile(`id="claim-search"[^>]* name=`).MatchString(body) {
				t.Error("search field would be posted with the choice")
			}
		})
	}
}

// Status access does not establish console access. The claim's own browser
// keeps seeing the result and the live address, but "Open in the console"
// needs the signed-in person to be a member of the destination account now,
// and the app to exist there.
func TestDemoClaimDoneConsoleLinkNeedsMembership(t *testing.T) {
	for _, condition := range []string{"member", "viewer", "membership removed", "other person", "app deleted", "signed out"} {
		t.Run(condition, func(t *testing.T) {
			s, _, b := claimSigninFixture(t)
			b.login("shop@example.com", MethodEmail, true)
			a := claimAccount(t, s, 801, "shop@example.com", RoleOwner)
			if w := b.post("/demo/claim/select", url.Values{"accountId": {a.Sqid}}); w.Code != 303 {
				t.Fatalf("select: %d %s", w.Code, w.Body)
			}
			if _, err := s.store.db.Exec(`UPDATE demo_claim_ops SET phase='done'`); err != nil {
				t.Fatal(err)
			}
			switch condition {
			case "viewer":
				_, _ = s.store.db.Exec(`UPDATE memberships SET role='viewer' WHERE account_id=?`, a.ID)
			case "membership removed":
				_, _ = s.store.db.Exec(`DELETE FROM memberships WHERE account_id=?`, a.ID)
			case "other person":
				b.login("other@example.com", MethodEmail, true)
			case "app deleted":
				_, _ = s.store.db.Exec(`UPDATE apps SET deleted_at=1 WHERE account_id=?`, a.ID)
			case "signed out":
				b.session = ""
			}
			body := b.request("GET", "/demo/claim", nil).Body.String()
			if !strings.Contains(body, `data-state="claimed"`) || !strings.Contains(body, `class="claim-open" href="https://`) {
				t.Fatal("the claim's browser lost its result or live address")
			}
			wantLink := condition == "member" || condition == "viewer"
			if got := strings.Contains(body, `class="btn claim-console"`); got != wantLink {
				t.Errorf("console link shown = %v, want %v", got, wantLink)
			}
		})
	}
}

// The commit is the claim's one-way boundary. The status payload and the
// page say so, so the browser never judges a committed claim by the
// rollback deadline.
func TestDemoClaimStatusCommitted(t *testing.T) {
	s, _, b := claimSigninFixture(t)
	b.login("shop@example.com", MethodEmail, true)
	a := claimAccount(t, s, 801, "shop@example.com", RoleOwner)
	if w := b.post("/demo/claim/select", url.Values{"accountId": {a.Sqid}}); w.Code != 303 {
		t.Fatalf("select: %d %s", w.Code, w.Body)
	}
	status := func() map[string]any {
		t.Helper()
		r := httptest.NewRequest("GET", "/demo/claim/status", nil)
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.AddCookie(&http.Cookie{Name: browserClaimCookieName, Value: b.cookie})
		w := httptest.NewRecorder()
		s.mux.ServeHTTP(w, r)
		var out map[string]any
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatalf("status: %d %s", w.Code, w.Body)
		}
		return out
	}
	for _, c := range []struct {
		phase     string
		committed any
	}{{"verifying", false}, {"committed", true}, {"done", nil}, {"aborting", nil}} {
		if _, err := s.store.db.Exec(`UPDATE demo_claim_ops SET phase=?`, c.phase); err != nil {
			t.Fatal(err)
		}
		if got := status()["committed"]; got != c.committed {
			t.Errorf("%s: committed = %v, want %v", c.phase, got, c.committed)
		}
		body := b.request("GET", "/demo/claim", nil).Body.String()
		if strings.Contains(body, "data-committed-for=") != (c.phase == "committed") {
			t.Errorf("%s: page committed marker wrong", c.phase)
		}
	}
}
