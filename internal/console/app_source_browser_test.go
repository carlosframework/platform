package console

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func sourceDoneFixture(t *testing.T) (*Server, claimOp, string, string) {
	t.Helper()
	s, op, data := claimTransferFixture(t)
	claimToVerify(t, s, op, data)
	claimAdvance(t, s, op)
	s = sourceRouter(t, s)
	cookie, _ := randomToken()
	if err := s.store.attachDemoClaimBrowser(t.Context(), cookie, claimFlow{Hash: op.FlowHash}); err != nil {
		t.Fatal(err)
	}
	session, err := s.store.CreateSession(op.Person, "", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return s, op, cookie, session
}
func TestAppSourceDonePage(t *testing.T) {
	s, op, cookie, _ := sourceDoneFixture(t)
	r := httptest.NewRequest("GET", "/demo/claim", nil)
	r.AddCookie(&http.Cookie{Name: demoClaimBrowserCookie, Value: cookie})
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	acct, err := s.store.AccountByID(op.Target.AccountID)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Still in the chat where you built it?", "Starting fresh, in a new chat or with another agent?", acct.Name, op.Target.Sqid, "https://" + op.Target.Host, "https://carlosframework.com/start#after-you-keep-it", "carlos apps source pull", "--version v1 --swap hold --no-assets ./app", "Source was saved when you kept this app. Later deployments do not update it."} {
		if !strings.Contains(w.Body.String(), want) {
			t.Errorf("missing %q", want)
		}
	}
	// Status cookie alone has no download authority.
	r = httptest.NewRequest("GET", "/a/"+op.Target.Sqid+"/apps/"+op.Target.App+"/source", nil)
	r.AddCookie(&http.Cookie{Name: demoClaimBrowserCookie, Value: cookie})
	w = httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 404 {
		t.Fatal(w.Code)
	}
	r = httptest.NewRequest("GET", "/demo/claim", nil)
	w = httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if strings.Contains(w.Body.String(), op.Target.Sqid) {
		t.Fatal("account identity without browser capability")
	}
}
func TestAppSourceHeadless(t *testing.T) {
	chromium, err := exec.LookPath("chromium")
	if err != nil {
		t.Fatal("Chromium required", err)
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	s, op, cookie, session := sourceDoneFixture(t)
	ts := httptest.NewUnstartedServer(s)
	defer ts.Close()
	s.cfg.Origin = "http://" + ts.Listener.Addr().String()
	ts.Start()
	shots := os.Getenv("CARLOS_CLAIM_SOURCE_SCREENSHOTS")
	if shots != "" {
		if err = os.MkdirAll(shots, 0700); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "testdata/app_source_browser.mjs", chromium, t.TempDir(), ts.URL, cookie, session, "/a/"+op.Target.Sqid+"/apps/"+op.Target.App, shots)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("browser: %v\n%s", err, out)
	}
	t.Log(string(out))
}

// Progress browser tests simulate worker phases; give their completed-page
// fixture the same descriptor shape a real source-bearing claim attaches.
func stampSourcePageFixture(t *testing.T, s *Server) {
	t.Helper()
	op, err := scanDemoClaimOp(s.store.db.QueryRow(`SELECT ` + demoClaimOpColumns + ` FROM demo_claim_ops LIMIT 1`))
	if err != nil {
		t.Error(err)
		return
	}
	src := demoJobSource()
	descriptor, err := json.Marshal(claimedSource{Schema: 1, Operation: op.ID, Lifetime: op.Target.Lifetime, Job: op.ID, SHA256: src.SHA256, Bytes: int64(len(src.Archive)), Version: op.Version, ClaimedAt: time.Now().UTC()})
	if err != nil {
		t.Error(err)
		return
	}
	if _, err = s.store.db.Exec(`UPDATE apps SET claimed_source=? WHERE account_id=? AND app=?`, string(descriptor), op.Target.AccountID, op.Target.App); err != nil {
		t.Error(err)
	}
}

func TestAppSourceDoneDeletedAccount(t *testing.T) {
	s, op, cookie, _ := sourceDoneFixture(t)
	if err := s.store.TrashAppRow(op.Target.AccountID, op.Target.App, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.store.PurgeAppRow(op.Target.AccountID, op.Target.App); err != nil {
		t.Fatal(err)
	}
	if err := s.store.DeleteAccount(op.Target.AccountID, time.Now()); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/demo/claim", nil)
	r.AddCookie(&http.Cookie{Name: demoClaimBrowserCookie, Value: cookie})
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != 200 || strings.Contains(w.Body.String(), "carlos apps source pull") {
		t.Fatalf("deleted account continuation: %d", w.Code)
	}
}
