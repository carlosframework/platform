package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestPendingLoginNewerSurvivesOlderWait(t *testing.T) {
	useTempCredentials(t)
	a := pendingLogin{Console: "https://a.example", DeviceCode: "dev-A", UserCode: "AAAA-1111", ExpiresAt: time.Now().Add(time.Minute)}
	b := pendingLogin{Console: "https://b.example", DeviceCode: "dev-B", UserCode: "BBBB-2222", ExpiresAt: time.Now().Add(time.Minute)}
	if err := savePendingLogin(a); err != nil {
		t.Fatal(err)
	}
	if err := savePendingLogin(b); err != nil {
		t.Fatal(err)
	}
	if err := clearPendingLoginIf(a.DeviceCode); err != nil {
		t.Fatal(err)
	}
	got, err := loadPendingLogin()
	if err != nil || got == nil || got.DeviceCode != "dev-B" {
		t.Fatalf("after clearing A, pending = %+v, %v; want B kept", got, err)
	}
	if err := clearPendingLoginIf("dev-B"); err != nil {
		t.Fatal(err)
	}
	if got, err := loadPendingLogin(); got != nil || err != nil {
		t.Fatalf("after clearing B, pending = %+v, %v; want nil, nil", got, err)
	}
	// Clearing when nothing is there is not an error.
	if err := clearPendingLoginIf("dev-B"); err != nil {
		t.Fatal(err)
	}
}

// A --wait that loaded attempt A, then a --no-wait saved B, then A's cleanup
// ran: B must survive and be what the next --wait picks.
func TestPendingLoginInterleavedCleanupKeepsNewer(t *testing.T) {
	useTempCredentials(t)
	a := pendingLogin{Console: "https://a.example", DeviceCode: "dev-A", ExpiresAt: time.Now().Add(time.Minute)}
	if err := savePendingLogin(a); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadPendingLogin() // the older --wait has A in hand
	if err != nil || loaded == nil || loaded.DeviceCode != "dev-A" {
		t.Fatalf("loaded = %+v, %v", loaded, err)
	}
	b := pendingLogin{Console: "https://b.example", DeviceCode: "dev-B", ExpiresAt: time.Now().Add(2 * time.Minute)}
	if err := savePendingLogin(b); err != nil { // a newer --no-wait lands
		t.Fatal(err)
	}
	if err := clearPendingLoginIf(loaded.DeviceCode); err != nil { // A's cleanup runs late
		t.Fatal(err)
	}
	if _, err := os.Stat(pendingLoginFile("dev-B")); err != nil {
		t.Fatalf("B's file is gone: %v", err)
	}
	if got, _ := loadPendingLogin(); got == nil || got.DeviceCode != "dev-B" {
		t.Fatalf("next --wait would pick %+v, want B", got)
	}
}

// Two concurrent --no-wait writers: neither may delete the other's attempt.
func TestPendingLoginConcurrentWritersKeepBoth(t *testing.T) {
	useTempCredentials(t)
	a := pendingLogin{Console: "https://a.example", DeviceCode: "dev-A", ExpiresAt: time.Now().Add(time.Minute)}
	b := pendingLogin{Console: "https://b.example", DeviceCode: "dev-B", ExpiresAt: time.Now().Add(2 * time.Minute)}
	if err := savePendingLogin(a); err != nil {
		t.Fatal(err)
	}
	if err := savePendingLogin(b); err != nil {
		t.Fatal(err)
	}
	// Each writer's post-save step runs again (its sweep of expired files).
	if _, err := readPendingLogins(true); err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"dev-A", "dev-B"} {
		if _, err := os.Stat(pendingLoginFile(c)); err != nil {
			t.Fatalf("%s's file is gone: %v", c, err)
		}
	}
	if got, _ := loadPendingLogin(); got == nil || got.DeviceCode != "dev-B" {
		t.Fatalf("load picked %+v, want B", got)
	}
}

func TestPendingLoginExpiredFilesAreSweptOthersKept(t *testing.T) {
	useTempCredentials(t)
	dead := pendingLogin{Console: "https://a.example", DeviceCode: "dev-dead", ExpiresAt: time.Now().Add(-time.Second)}
	live := pendingLogin{Console: "https://b.example", DeviceCode: "dev-live", ExpiresAt: time.Now().Add(time.Minute)}
	if err := savePendingLogin(dead); err != nil {
		t.Fatal(err)
	}
	if err := savePendingLogin(live); err != nil { // the save sweeps the dead one
		t.Fatal(err)
	}
	if _, err := os.Stat(pendingLoginFile("dev-dead")); !os.IsNotExist(err) {
		t.Fatalf("expired file survived a save: %v", err)
	}
	if _, err := os.Stat(pendingLoginFile("dev-live")); err != nil {
		t.Fatalf("unexpired file removed: %v", err)
	}
	// And a load sweeps too.
	if err := savePendingLogin(pendingLogin{Console: "https://c.example", DeviceCode: "dev-dead2", ExpiresAt: time.Now().Add(-time.Second)}); err != nil {
		t.Fatal(err)
	}
	if got, _ := loadPendingLogin(); got == nil || got.DeviceCode != "dev-live" {
		t.Fatalf("load picked %+v, want live", got)
	}
	if _, err := os.Stat(pendingLoginFile("dev-dead2")); !os.IsNotExist(err) {
		t.Fatal("expired file survived a load")
	}
}

func TestAuthLoginApprovedButUnsavableEndsTheAttempt(t *testing.T) {
	path := useTempCredentials(t)
	fc := newFakeConsole(t)
	var out bytes.Buffer
	if err := authLogin(&out, []string{"-console", fc.ts.URL, "--no-wait"}); err != nil {
		t.Fatal(err)
	}
	// A directory where the credentials file should be: load and save both fail.
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	err := authLogin(&out, []string{"--wait"})
	if err == nil || !strings.Contains(err.Error(), "approved") || !strings.Contains(err.Error(), "could not be saved") {
		t.Fatalf("err = %v, want approved-but-not-saved", err)
	}
	if p, _ := loadPendingLogin(); p != nil {
		t.Fatalf("pending file survived a consumed attempt: %+v", p)
	}
}

func TestPendingLoginFileMode(t *testing.T) {
	useTempCredentials(t)
	if err := savePendingLogin(pendingLogin{Console: "https://a.example", DeviceCode: "d"}); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(pendingLoginFile("d"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("pending mode = %v, want 0600", fi.Mode().Perm())
	}
}

func TestAuthLoginNoWaitThenWait(t *testing.T) {
	useTempCredentials(t)
	fc := newFakeConsole(t)
	var out bytes.Buffer
	if err := authLogin(&out, []string{"-console", fc.ts.URL, "--no-wait"}); err != nil {
		t.Fatalf("--no-wait: %v\n%s", err, out.String())
	}
	if fc.polls.Load() != 0 {
		t.Fatal("--no-wait polled")
	}
	if !strings.Contains(out.String(), fc.ts.URL+"/auth/cli?code=WXYZ-4823") {
		t.Fatalf("--no-wait did not print the link:\n%s", out.String())
	}
	p, err := loadPendingLogin()
	if err != nil || p == nil || p.Console != fc.ts.URL || p.DeviceCode != "device-secret" || p.UserCode != "WXYZ-4823" {
		t.Fatalf("pending = %+v, %v", p, err)
	}
	if strings.Contains(out.String(), "device-secret") {
		t.Fatal("printed the device code")
	}

	out.Reset()
	// A different -console must be ignored: the pending file names the console.
	if err := authLogin(&out, []string{"-console", "http://127.0.0.1:1", "--wait"}); err != nil {
		t.Fatalf("--wait: %v\n%s", err, out.String())
	}
	f, _ := loadCredentials()
	if c := f.find(fc.ts.URL); c == nil || c.Token != "cli-token" {
		t.Fatalf("stored credential = %+v", c)
	}
	if p, _ := loadPendingLogin(); p != nil {
		t.Fatalf("pending file survived an approved wait: %+v", p)
	}
}

func TestAuthLoginPlainNeverTouchesPending(t *testing.T) {
	useTempCredentials(t)
	fc := newFakeConsole(t)
	keep := pendingLogin{Console: "https://a.example", DeviceCode: "dev-keep", ExpiresAt: time.Now().Add(time.Minute)}
	if err := savePendingLogin(keep); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := authLogin(&out, []string{"-console", fc.ts.URL}); err != nil {
		t.Fatal(err)
	}
	if p, _ := loadPendingLogin(); p == nil || p.DeviceCode != "dev-keep" {
		t.Fatalf("plain login changed the pending file: %+v", p)
	}
}

func TestAuthLoginFlagsConflict(t *testing.T) {
	useTempCredentials(t)
	var out bytes.Buffer
	if err := authLogin(&out, []string{"--wait", "--no-wait"}); err == nil {
		t.Fatal("both flags accepted")
	}
}

func TestAuthLoginWaitNoPending(t *testing.T) {
	useTempCredentials(t)
	var out bytes.Buffer
	err := authLogin(&out, []string{"--wait"})
	if err == nil || !strings.Contains(err.Error(), "no login waiting") {
		t.Fatalf("--wait with nothing pending = %v", err)
	}
}

func TestAuthLoginWaitTerminalStatesClear(t *testing.T) {
	for _, status := range []string{"denied", "unknown", "expired"} {
		t.Run(status, func(t *testing.T) {
			useTempCredentials(t)
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				json.NewEncoder(w).Encode(map[string]any{"status": status, "interval": 0})
			}))
			defer ts.Close()
			if err := savePendingLogin(pendingLogin{Console: ts.URL, DeviceCode: "d1", ExpiresAt: time.Now().Add(time.Minute)}); err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			if err := authLogin(&out, []string{"--wait"}); err == nil {
				t.Fatal("want an error")
			}
			if p, _ := loadPendingLogin(); p != nil {
				t.Fatalf("%s left the pending file: %+v", status, p)
			}
		})
	}
	t.Run("transient keeps", func(t *testing.T) {
		useTempCredentials(t)
		old := loginWaitCap
		loginWaitCap = 1500 * time.Millisecond
		defer func() { loginWaitCap = old }()
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
		}))
		defer ts.Close()
		// Expiry is far away: the wait is cut short by the cap, not by the code's life.
		if err := savePendingLogin(pendingLogin{Console: ts.URL, DeviceCode: "d1", ExpiresAt: time.Now().Add(time.Minute)}); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := authLogin(&out, []string{"--wait"}); err == nil {
			t.Fatal("want an error")
		}
		if p, _ := loadPendingLogin(); p == nil {
			t.Fatal("a transient failure removed the pending file")
		}
	})
	t.Run("own expiry clears", func(t *testing.T) {
		useTempCredentials(t)
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusBadGateway)
		}))
		defer ts.Close()
		if err := savePendingLogin(pendingLogin{Console: ts.URL, DeviceCode: "d1", ExpiresAt: time.Now().Add(1500 * time.Millisecond)}); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err := authLogin(&out, []string{"--wait"})
		if err == nil || !strings.Contains(err.Error(), "expired") {
			t.Fatalf("err = %v, want expired", err)
		}
		if p, _ := loadPendingLogin(); p != nil {
			t.Fatalf("expiry left the pending file: %+v", p)
		}
	})
	t.Run("already expired does not poll", func(t *testing.T) {
		useTempCredentials(t)
		var polls atomic.Int32
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			polls.Add(1)
			json.NewEncoder(w).Encode(map[string]any{"status": "pending"})
		}))
		defer ts.Close()
		if err := savePendingLogin(pendingLogin{Console: ts.URL, DeviceCode: "d1", ExpiresAt: time.Now().Add(-time.Second)}); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		var out bytes.Buffer
		err := authLogin(&out, []string{"--wait"})
		// A dead attempt is swept on load, so there is nothing waiting.
		if err == nil || !strings.Contains(err.Error(), "no login waiting") {
			t.Fatalf("err = %v, want no login waiting", err)
		}
		if polls.Load() != 0 || time.Since(start) > 500*time.Millisecond {
			t.Fatalf("polls = %d after %v, want none, prompt", polls.Load(), time.Since(start))
		}
		if p, _ := loadPendingLogin(); p != nil {
			t.Fatal("pending file survived")
		}
	})
}

func TestAgentLabel(t *testing.T) {
	host, _ := os.Hostname()
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	if got := agentLabel(env(map[string]string{"CLAUDECODE": "1"}), "me@box"); got != "Claude Code on "+host {
		t.Fatalf("agent label = %q", got)
	}
	if got := agentLabel(env(nil), "me@box"); got != "me@box" {
		t.Fatalf("plain label = %q", got)
	}

	useTempCredentials(t)
	t.Setenv("CLAUDECODE", "1")
	fc := newFakeConsole(t)
	var out bytes.Buffer
	if err := authLogin(&out, []string{"-console", fc.ts.URL, "--no-wait"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := fc.label.Load().(string); got != "Claude Code on "+host {
		t.Fatalf("sent label = %q", got)
	}
	if err := authLogin(&out, []string{"-console", fc.ts.URL, "-label", "mine", "--no-wait"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := fc.label.Load().(string); got != "mine" {
		t.Fatalf("-label did not win: %q", got)
	}
}
