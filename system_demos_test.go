package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestSystemDemosRemote(t *testing.T) {
	bin := buildCarlos(t)
	var mu sync.Mutex
	var requests []string
	status := 202
	body := `{"servingDesired":false,"servingConfirmed":false,"cleanup":"pending"}`
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Header.Get("Authorization") != "Bearer tok-operator" {
			t.Error("wrong credential")
		}
		mu.Lock()
		defer mu.Unlock()
		requests = append(requests, r.Method+" "+r.URL.RequestURI()+" "+string(b))
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	defer ts.Close()
	cred := filepath.Join(t.TempDir(), "credentials")
	raw, _ := json.Marshal(map[string]any{"version": 1, "credentials": []any{map[string]string{"console": ts.URL, "address": "operator@example.com", "token": "tok-operator"}}})
	if err := os.WriteFile(cred, raw, 0600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, int) {
		cmd := exec.Command(bin, append([]string{"system", "demos"}, args...)...)
		cmd.Env = carlosTestEnv(t, "CARLOS_CREDENTIALS="+cred)
		cmd.Dir = t.TempDir()
		b, err := cmd.CombinedOutput()
		if err == nil {
			return string(b), 0
		}
		if e, ok := err.(*exec.ExitError); ok {
			return string(b), e.ExitCode()
		}
		t.Fatal(err)
		return "", -1
	}
	if out, code := run("help"); code != 0 || out != "Manage anonymous demos: status, serving on or off, takedown, takedown-status, and reports. Commands use your configured console.\n" {
		t.Fatalf("approved help: code=%d output=%q", code, out)
	}
	for _, tc := range []struct {
		args    []string
		request string
	}{
		{[]string{"status"}, "GET /api/cli/system/demos "},
		{[]string{"serving", "off"}, `PUT /api/cli/system/demos/serving {"enabled":false}`},
		{[]string{"serving", "on"}, `PUT /api/cli/system/demos/serving {"enabled":true}`},
		{[]string{"takedown", "--host", "shop.example.com"}, `POST /api/cli/system/demos/takedown {"host":"shop.example.com"}`},
		{[]string{"takedown-status", "--host", "shop.example.com"}, "GET /api/cli/system/demos/takedown?host=shop.example.com "},
	} {
		out, code := run(tc.args...)
		if code != 0 || !strings.Contains(out, "Pending") {
			t.Fatalf("%v code=%d %s", tc.args, code, out)
		}
		mu.Lock()
		got := requests[len(requests)-1]
		mu.Unlock()
		if strings.TrimSpace(got) != strings.TrimSpace(tc.request) {
			t.Fatalf("request %q want %q", got, tc.request)
		}
	}
	for _, args := range [][]string{{"serving", "maybe"}, {"takedown"}, {"status", "--registry", "example.db"}, {"takedown", "--host", "https://shop.example.com"}} {
		if _, code := run(args...); code != 2 {
			t.Fatalf("usage %v: %d", args, code)
		}
	}
	mu.Lock()
	status = 503
	mu.Unlock()
	if _, code := run("status"); code != 1 {
		t.Fatalf("server failure %d", code)
	}
	mu.Lock()
	status = 200
	body = `{"servingDesired":false,"servingConfirmed":true,"cleanup":"complete"}`
	mu.Unlock()
	if out, code := run("takedown-status", "--host", "shop.example.com"); code != 0 || !strings.Contains(out, "This demo has been removed.") {
		t.Fatalf("purged %d %s", code, out)
	}
}

func TestSystemDemosReports(t *testing.T) {
	bin := buildCarlos(t)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer tok-operator" {
			t.Error("credential")
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/cli/system/demos/reports":
			if r.URL.Query().Get("limit") != "2" || r.URL.Query().Get("after") != "cursor" {
				t.Errorf("query %s", r.URL.RawQuery)
			}
			io.WriteString(w, `{"reports":[{"id":"report","host":"shop.example.com","category":"other","details":"bad\u001b[31m\ntext\u009b31m","state":"open","createdAt":1}],"next":"next-id"}`)
		case "POST /api/cli/system/demos/reports/report/resolve":
			io.WriteString(w, `{"state":"resolved"}`)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	cred := filepath.Join(t.TempDir(), "credentials")
	raw, _ := json.Marshal(map[string]any{"version": 1, "credentials": []any{map[string]string{"console": ts.URL, "address": "operator@example.com", "token": "tok-operator"}}})
	if err := os.WriteFile(cred, raw, 0600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, int) {
		cmd := exec.Command(bin, append([]string{"system", "demos", "reports"}, args...)...)
		cmd.Env = carlosTestEnv(t, "CARLOS_CREDENTIALS="+cred)
		cmd.Dir = t.TempDir()
		b, err := cmd.CombinedOutput()
		if err == nil {
			return string(b), 0
		}
		if e, ok := err.(*exec.ExitError); ok {
			return string(b), e.ExitCode()
		}
		t.Fatal(err)
		return "", -1
	}
	out, code := run("--limit", "2", "--after", "cursor")
	if code != 0 || !strings.Contains(out, "Details: ") || strings.ContainsAny(out, "\x1b\u009b") || !strings.Contains(out, "next-id") {
		t.Fatalf("list %d %s", code, out)
	}
	out, code = run("resolve", "--id", "report")
	if code != 0 || !strings.Contains(out, "Report resolved.") {
		t.Fatalf("resolve %d %s", code, out)
	}
	for _, args := range [][]string{{"--limit", "0"}, {"--limit", "101"}, {"--limit", "x"}, {"resolve"}, {"resolve", "--id", "../bad"}, {"--limit", "2", "--limit", "3"}, {"--id", "report"}, {"resolve", "--id", "report", "--after", "cursor"}} {
		if _, code := run(args...); code != 2 {
			t.Fatalf("usage %v %d", args, code)
		}
	}
}
