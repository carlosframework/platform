package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// TestSystemHostsUsedStatusCLI: `carlos system hosts-used status` asks the
// status door and prints one line per field the console answered.
func TestSystemHostsUsedStatusCLI(t *testing.T) {
	if verb, rest, _ := systemVerb([]string{"hosts-used", "status"}); verb != "hosts-used" || len(rest) != 1 || rest[0] != "status" {
		t.Fatalf("systemVerb = %q %q", verb, rest)
	}
	var asked []string
	get := func(body string, status int) func(context.Context, string) (int, []byte, error) {
		return func(_ context.Context, path string) (int, []byte, error) {
			asked = append(asked, path)
			return status, []byte(body), nil
		}
	}
	st, err := systemHostsUsedStatus(context.Background(), get(`{"mode":"active","marks":12,"closed":["fleet:fx"],"floor":{"version":"v0.30.0","commit":"abc"}}`, http.StatusOK))
	if err != nil {
		t.Fatal(err)
	}
	if len(asked) != 1 || asked[0] != "/api/cli/system/hosts-used/status" {
		t.Fatalf("asked %v", asked)
	}
	var out bytes.Buffer
	printHostsUsedStatus(&out, st)
	want := "mode: active. a hostname that has held data is never created again\n" +
		"hostnames recorded: 12\n" +
		"closed fleets: fx\n" +
		"floor: v0.30.0 (abc)\n"
	if out.String() != want {
		t.Fatalf("output:\n%s\nwant:\n%s", out.String(), want)
	}
	if _, err := systemHostsUsedStatus(context.Background(), get(`{"error":"not found"}`, http.StatusNotFound)); err == nil {
		t.Fatal("a refusal was not an error")
	}
}

// TestSystemHostsUsedStatusThroughTheBinary: the built command, through
// runSystem's dispatch and the operator's own session, against a fake
// console: the one door, the saved token, the answer printed, a refusal
// exiting non-zero.
func TestSystemHostsUsedStatusThroughTheBinary(t *testing.T) {
	bin := buildCarlos(t)
	var mu sync.Mutex
	var asked []string
	refuse := false
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		no := refuse
		mu.Unlock()
		if r.Method != http.MethodGet || r.URL.Path != "/api/cli/system/hosts-used/status" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if no {
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"error":"404 page not found"}`))
			return
		}
		w.Write([]byte(`{"mode":"incomplete","marks":7}`))
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	credPath := filepath.Join(t.TempDir(), "credentials")
	if err := os.WriteFile(credPath, []byte(`{"version":1,"credentials":[{"console":"`+ts.URL+`","address":"paul@keymail.dev","token":"tok-operator"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	run := func() (string, error) {
		cmd := exec.Command(bin, "system", "hosts-used", "status")
		cmd.Env = carlosTestEnv(t, "CARLOS_CREDENTIALS="+credPath)
		cmd.Dir = t.TempDir()
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	out, err := run()
	if err != nil {
		t.Fatalf("status: %v\n%s", err, out)
	}
	for _, line := range []string{
		"mode: incomplete. new hostnames are recorded, and a hostname that held data is not refused yet\n",
		"hostnames recorded: 7\n",
	} {
		if !strings.Contains(out, line) {
			t.Fatalf("output lacks %q:\n%s", line, out)
		}
	}
	mu.Lock()
	door := 0
	for _, a := range asked {
		if strings.HasPrefix(a, "GET /api/cli/system/hosts-used/status ") {
			door++
			if a != "GET /api/cli/system/hosts-used/status Bearer tok-operator" {
				t.Errorf("the door was asked as %q, want the saved token", a)
			}
		}
	}
	refuse = true
	mu.Unlock()
	if door != 1 {
		t.Fatalf("the door was asked %d times (%v), want once", door, asked)
	}
	if out, err := run(); err == nil || !strings.Contains(out, "carlos system hosts-used status:") {
		t.Fatalf("a refused status exited %v:\n%s", err, out)
	}
}
