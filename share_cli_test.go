package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	pubshare "github.com/carlosframework/platform/internal/share"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

// The carlos share CLI (plan Task 7), against a fake console and a stand-in
// for the tunnel loop.

type fakeShareConsole struct {
	mu       sync.Mutex
	calls    []string
	accounts string
	status   int // GET /api/link
	del      int // DELETE /api/link
}

func (f *fakeShareConsole) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.calls = append(f.calls, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
	status, del, accounts := f.status, f.del, f.accounts
	f.mu.Unlock()
	switch r.Method + " " + r.URL.Path {
	case "GET /api/cli/apps":
		w.Write([]byte(accounts))
	case "POST /api/cli/shares/bah", "POST /api/cli/shares/shop":
		json.NewEncoder(w).Encode(map[string]any{})
	case "POST /api/link/publications":
		w.WriteHeader(http.StatusCreated)
		w.Write([]byte(`{"app":"share-abc123","url":"https://share-abc123.shop.apps.example.com"}`))
	case "GET /api/link":
		w.WriteHeader(status)
		w.Write([]byte(`{}`))
	case "DELETE /api/link":
		w.WriteHeader(del)
	default:
		http.NotFound(w, r)
	}
}

func (f *fakeShareConsole) log() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// mintHandler answers the share door with a grant.
func (f *fakeShareConsole) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" && strings.HasPrefix(r.URL.Path, "/api/cli/shares/") {
			f.mu.Lock()
			f.calls = append(f.calls, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
			f.mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			w.Write([]byte(`{"link_id":"0123456789ab","token":"share-secret","name":"share-abc123",` +
				`"channel":"link:0123456789ab/home","tunnel_url":"https://tunnel.example.com/register",` +
				`"expires_at":"` + time.Now().Add(8*time.Hour).UTC().Format(time.RFC3339) + `"}`))
			return
		}
		f.ServeHTTP(w, r)
	})
}

type shareCLIScene struct {
	fc     *fakeShareConsole
	tick   chan time.Time
	states chan string
}

// newShareCLIScene points carlos share at a fake console with a person's
// token, and at a loop that reports what the test sends it.
func newShareCLIScene(t *testing.T) *shareCLIScene {
	t.Helper()
	s := &shareCLIScene{
		fc:     &fakeShareConsole{status: http.StatusOK, del: http.StatusNoContent, accounts: `{"accounts":[{"name":"shop","sqid":"bah","role":"owner"}]}`},
		tick:   make(chan time.Time),
		states: make(chan string, 4),
	}
	ts := httptest.NewServer(s.fc.handler())
	t.Cleanup(ts.Close)
	savedResolve, savedOpts := shareResolve, shareRunOptions
	t.Cleanup(func() { shareResolve, shareRunOptions = savedResolve, savedOpts })
	shareResolve = func(string) (*apiSession, error) {
		return &apiSession{c: newConsoleClient(ts.URL, "person-token"), console: ts.URL}, nil
	}
	var clock atomic.Int64
	shareRunOptions = pubshare.Options{Tick: s.tick, DialWindow: 5 * time.Second,
		// An hour per read: every tick the test sends passes the
		// once-a-minute guard.
		Now: func() time.Time { return time.Now().Add(time.Duration(clock.Add(1)) * time.Hour) },
		Loop: func(ctx context.Context, c tunnelclient.Config) {
			for {
				select {
				case <-ctx.Done():
					return
				case st := <-s.states:
					c.OnState(st)
				}
			}
		}}
	return s
}

func (s *shareCLIScene) run(t *testing.T, ctx context.Context, args ...string) (string, string, error) {
	t.Helper()
	var out, errw bytes.Buffer
	err := shareMain(ctx, args, &out, &errw)
	return out.String(), errw.String(), err
}

func TestShareArgs(t *testing.T) {
	if _, err := shareArgs(nil); err == nil || err.Error() != copySHC1 {
		t.Fatalf("no target = %v", err)
	}
	for _, bad := range []string{"example.com:80", "10.0.0.5:80", "0"} {
		if _, err := shareArgs([]string{bad}); err == nil || err.Error() != copySHC9 {
			t.Errorf("%s = %v, want SH-C9", bad, err)
		}
	}
	o, err := shareArgs([]string{"3000", "--name", "demo", "--account", "shop"})
	if err != nil || o.target.Address != "127.0.0.1:3000" || o.name != "demo" || o.acct != "shop" {
		t.Fatalf("parsed %+v %v", o, err)
	}
}

// ctrlC runs carlos share 3000, waits for the link, then cancels.
func (s *shareCLIScene) ctrlC(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	s.states <- tunnelclient.StateConnected
	type res struct {
		out, errw string
		err       error
	}
	done := make(chan res, 1)
	go func() {
		o, e, err := s.run(t, ctx, append([]string{"3000"}, args...)...)
		done <- res{o, e, err}
	}()
	deadline := time.After(10 * time.Second)
	for {
		published := false
		for _, c := range s.fc.log() {
			published = published || strings.HasPrefix(c, "POST /api/link/publications")
		}
		if published {
			break
		}
		select {
		case <-deadline:
			t.Fatal("never published")
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	r := <-done
	return r.out, r.errw, r.err
}

func TestShareCLIPrintsTheLinkFirst(t *testing.T) {
	s := newShareCLIScene(t)
	out, errw, err := s.ctrlC(t)
	if err != nil {
		t.Fatal(err)
	}
	if first := strings.SplitN(out, "\n", 2)[0]; first != "https://share-abc123.shop.apps.example.com" || strings.Count(out, "\n") != 1 {
		t.Fatalf("stdout = %q, want the link alone", out)
	}
	for _, want := range []string{"account: shop (bah)", fillShare(copySHC2, "target", "127.0.0.1:3000"),
		fillShare(copySHC3, "lifetime", "8 hours"), copySHC6} {
		if !strings.Contains(errw, want) {
			t.Errorf("stderr lacks %q:\n%s", want, errw)
		}
	}
	if strings.Contains(out+errw, "share-secret") {
		t.Fatal("the share's token was printed")
	}
	calls := s.fc.log()
	if len(calls) < 4 || !strings.HasPrefix(calls[len(calls)-1], "DELETE /api/link Bearer share-secret") ||
		!strings.Contains(strings.Join(calls, "\n"), "POST /api/cli/shares/bah Bearer person-token") ||
		!strings.Contains(strings.Join(calls, "\n"), "POST /api/link/publications Bearer share-secret") {
		t.Fatalf("calls = %q", calls)
	}
}

func TestShareCLIConfiguredDefaultAccount(t *testing.T) {
	s := newShareCLIScene(t)
	dir := t.TempDir()
	t.Chdir(dir)
	var consoleURL string
	if sess, _ := shareResolve(""); sess != nil {
		consoleURL = sess.console
	}
	if err := os.MkdirAll(filepath.Join(dir, ".carlos"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg, _ := json.Marshal(map[string]string{"console": consoleURL, "account": "shop"})
	if err := os.WriteFile(filepath.Join(dir, ".carlos", "config"), cfg, 0o644); err != nil {
		t.Fatal(err)
	}
	out, errw, err := s.ctrlC(t)
	if err != nil {
		t.Fatal(err)
	}
	if out != "https://share-abc123.shop.apps.example.com\n" {
		t.Fatalf("stdout = %q", out)
	}
	if !strings.Contains(errw, "account: shop (the default from") {
		t.Fatalf("stderr lacks the default's notice:\n%s", errw)
	}
}

func TestShareCLIStopAnswers(t *testing.T) {
	for del, want := range map[int]string{http.StatusAccepted: copySHC6, http.StatusUnauthorized: copySHC7, http.StatusServiceUnavailable: copySHC8} {
		s := newShareCLIScene(t)
		s.fc.del = del
		_, errw, err := s.ctrlC(t, "--account", "shop")
		if err != nil || !strings.HasSuffix(strings.TrimSpace(errw), want) {
			t.Errorf("DELETE %d: err %v, stderr ends %q, want %q", del, err, errw, want)
		}
	}
}

func TestShareCLIStoppedElsewhere(t *testing.T) {
	s := newShareCLIScene(t)
	s.fc.status = http.StatusUnauthorized
	s.states <- tunnelclient.StateConnected
	done := make(chan string, 1)
	go func() {
		_, errw, _ := s.run(t, t.Context(), "3000", "--account", "shop")
		done <- errw
	}()
	select {
	case s.tick <- time.Now():
	case <-time.After(10 * time.Second):
		t.Fatal("no status check taken")
	}
	errw := <-done
	if !strings.HasSuffix(strings.TrimSpace(errw), copySHC7) {
		t.Fatalf("stderr = %q", errw)
	}
	for _, c := range s.fc.log() {
		if strings.HasPrefix(c, "DELETE") {
			t.Fatal("a share stopped elsewhere sent a DELETE")
		}
	}
}

func TestShareCLINeverConnected(t *testing.T) {
	s := newShareCLIScene(t)
	shareRunOptions.DialWindow = time.Millisecond
	_, _, err := s.run(t, t.Context(), "3000", "--account", "shop")
	if err == nil || err.Error() != copySHC10 {
		t.Fatalf("err = %v, want SH-C10", err)
	}
	if calls := s.fc.log(); !strings.HasPrefix(calls[len(calls)-1], "DELETE /api/link") {
		t.Fatalf("calls = %q", calls)
	}
}

func TestShareCLIAccountFailureReturns(t *testing.T) {
	s := newShareCLIScene(t)
	s.fc.accounts = `{"accounts":[]}`
	_, _, err := s.run(t, t.Context(), "3000")
	if err == nil || !strings.Contains(err.Error(), "belongs to no account") {
		t.Fatalf("err = %v", err)
	}
	_ = errors.New
}
