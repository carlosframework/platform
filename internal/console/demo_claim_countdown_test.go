package console

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

var demoClaimCountdownCases = []struct {
	Seconds             int64
	Visible, Accessible string
}{
	{59*3600 + 59*60 + 59, "59 h 59 m left", "59 hours 59 minutes left"},
	{3660, "1 h 1 m left", "1 hour 1 minute left"},
	{3600, "1 h 0 m left", "1 hour 0 minutes left"},
	{3599, "59 min left", "59 minutes left"},
	{3540, "59 min left", "59 minutes left"},
	{300, "5 min left", "5 minutes left"},
	{299, "4 min 59 s left", "4 minutes 59 seconds left"},
	{61, "1 min 1 s left", "1 minute 1 second left"},
	{60, "1 min 0 s left", "1 minute 0 seconds left"},
	{59, "59 s left", "59 seconds left"},
	{1, "1 s left", "1 second left"},
	{0, "Expired", "Expired"},
	{-1, "Expired", "Expired"},
}

func TestDemoClaimCountdown(t *testing.T) {
	for _, tc := range demoClaimCountdownCases {
		visible, accessible := demoClaimCountdown(tc.Seconds)
		if visible != tc.Visible || accessible != tc.Accessible {
			t.Errorf("%d: got %q / %q, want %q / %q", tc.Seconds, visible, accessible, tc.Visible, tc.Accessible)
		}
	}
}

func TestDemoClaimCountdownInitial(t *testing.T) {
	s, _, token := claimTestServer(t)
	b := newClaimBrowser(t, s, token)
	for _, remaining := range []int64{7200 + 30, 4*60 + 30} {
		expiry := time.Now().Unix() + remaining
		if _, err := s.store.db.Exec(`UPDATE apps SET expires_at=? WHERE demo_id<>''`, expiry); err != nil {
			t.Fatal(err)
		}
		before := time.Now()
		w := b.request("GET", "/demo/claim", nil)
		after := time.Now()
		if w.Code != 200 {
			t.Fatal(w.Code)
		}
		body := w.Body.String()
		matched := false
		for seconds := int64(time.Unix(expiry, 0).Sub(after) / time.Second); seconds <= int64(time.Unix(expiry, 0).Sub(before)/time.Second); seconds++ {
			visible, accessible := demoClaimCountdown(seconds)
			if strings.Contains(body, `aria-hidden="true">`+visible+`</span><span class="claim-sr-only">`+accessible+`</span></time>`) {
				matched = true
			}
		}
		if !matched {
			t.Fatalf("initial countdown missing: %s", body)
		}
		if !strings.Contains(body, `datetime="`+time.Unix(expiry, 0).UTC().Format(time.RFC3339)+`"`) {
			t.Fatal("expiry changed")
		}
	}
}

func TestDemoClaimCountdownScript(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no installed node for countdown checks")
	}
	cases, err := json.Marshal(demoClaimCountdownCases)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), node, "testdata/demo_claim_countdown.mjs", string(cases))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("countdown script: %v\n%s", err, out)
	}
}

func TestDemoClaimCountdownBrowser(t *testing.T) {
	chromium, err := exec.LookPath("chromium")
	if err != nil {
		t.Skip("no installed headless browser")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no installed node for countdown checks")
	}
	type scene struct {
		URL, Cookie, Name, Surface, Visible, Accessible string
		Expiry, Seconds                                 int64
	}
	var scenes []scene
	for _, remaining := range []int64{7230, 270} {
		s, _, token := claimTestServer(t)
		b := newClaimBrowser(t, s, token)
		expiry := time.Now().Unix() + remaining
		if _, err := s.store.db.Exec(`UPDATE apps SET expires_at=? WHERE demo_id<>''`, expiry); err != nil {
			t.Fatal(err)
		}
		s.registerRoute(routeDecl{Pattern: "GET /static/{hash}/{file...}"}, s.handleStatic)
		ts := httptest.NewUnstartedServer(s.mux)
		defer ts.Close()
		s.cfg.Origin = "http://" + ts.Listener.Addr().String()
		ts.Start()
		visible, accessible := demoClaimCountdown(remaining)
		name := "ticket-hours"
		if remaining < 300 {
			name = "ticket-last-five"
		}
		scenes = append(scenes, scene{ts.URL + "/demo/claim", b.cookie, name, "ticket", visible, accessible, expiry, remaining})
	}
	payload, _ := json.Marshal(scenes)
	// Expiry stops the timer; negative durations are covered by the shared VM cases.
	checks, _ := json.Marshal(demoClaimCountdownCases[:len(demoClaimCountdownCases)-1])
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "testdata/demo_countdown_browser.mjs", chromium, t.TempDir(), string(payload), os.Getenv("CARLOS_COUNTDOWN_SCREENSHOTS"), string(checks))
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("countdown browser: %v\n%s", err, out)
	} else {
		t.Log(string(out))
	}
}
