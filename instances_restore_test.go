package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// restoreConsole is a console whose create door records every body it is
// sent and answers 201 with the given JSON.
type restoreConsole struct {
	mu     sync.Mutex
	bodies []string
	answer string
}

func (c *restoreConsole) serve(t *testing.T) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		defer c.mu.Unlock()
		if r.Method == http.MethodPost && r.URL.Path == "/api/cli/apps/bab/jam/instances" {
			c.bodies = append(c.bodies, string(b))
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			io.WriteString(w, c.answer)
			return
		}
		c.bodies = append(c.bodies, "UNEXPECTED "+r.Method+" "+r.URL.Path)
		http.NotFound(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts
}

func runInstancesCreateBin(t *testing.T, ts *httptest.Server, args ...string) (string, error) {
	t.Helper()
	bin := buildCarlos(t)
	full := append([]string{"instances", "create", "--app", "jam", "--account", "bab", "--host", "acme.jam.bab.oncarlos.com"}, args...)
	return runCarlosEnv(t, bin, full, "CARLOS_SERVICE_TOKEN=tok", "CARLOS_CONSOLE="+ts.URL)
}

const restoreAnswerOn = `{"host":"acme.jam.bab.oncarlos.com","slug":"acme","pool":"p","region":"ie","channel":"stable","restore":true}`
const restoreAnswerOff = `{"host":"acme.jam.bab.oncarlos.com","slug":"acme","pool":"p","region":"ie","channel":"stable"}`

func TestInstancesCreateRestoreSendsTheFlagOnlyWhenGiven(t *testing.T) {
	c := &restoreConsole{answer: restoreAnswerOn}
	ts := c.serve(t)
	if out, err := runInstancesCreateBin(t, ts, "--restore"); err != nil {
		t.Fatalf("create --restore: %v\n%s", err, out)
	}
	if len(c.bodies) != 1 || !strings.Contains(c.bodies[0], `"restore":true`) {
		t.Fatalf("bodies = %q, want one carrying \"restore\":true", c.bodies)
	}
	c.bodies = nil
	c.answer = restoreAnswerOff
	if out, err := runInstancesCreateBin(t, ts); err != nil {
		t.Fatalf("plain create: %v\n%s", err, out)
	}
	if len(c.bodies) != 1 || strings.Contains(c.bodies[0], "restore") {
		t.Fatalf("bodies = %q, want one with no restore key", c.bodies)
	}
}

func TestInstancesCreateRestorePrintsWhatTheAnswerSays(t *testing.T) {
	c := &restoreConsole{answer: restoreAnswerOn}
	ts := c.serve(t)
	out, err := runInstancesCreateBin(t, ts, "--restore")
	if err != nil {
		t.Fatalf("create --restore: %v\n%s", err, out)
	}
	wakes := "  it wakes with whatever data it kept when it was deleted"
	live := "the host comes live on the next reconcile pass on its box"
	if !strings.Contains(out, "restore accepted ") || strings.Contains(out, "created instance") {
		t.Errorf("output lacks the restore line or still says created:\n%s", out)
	}
	i, j := strings.Index(out, wakes), strings.Index(out, live)
	if i < 0 || j < 0 || i > j {
		t.Errorf("want the wakes line before the reconcile line:\n%s", out)
	}

	// An older console ignores the field: the answer has no restore, and
	// the CLI must not claim one.
	c.answer = restoreAnswerOff
	out, err = runInstancesCreateBin(t, ts, "--restore")
	if err != nil {
		t.Fatalf("create --restore, old console: %v\n%s", err, out)
	}
	if !strings.Contains(out, "created instance ") || strings.Contains(out, "restore accepted") || strings.Contains(out, "it wakes with") {
		t.Errorf("an answer without restore must read as an ordinary create:\n%s", out)
	}

	c.answer = restoreAnswerOff
	out, err = runInstancesCreateBin(t, ts)
	if err != nil || !strings.Contains(out, "created instance ") || strings.Contains(out, "restore accepted") {
		t.Errorf("plain create: %v\n%s", err, out)
	}
}

func TestInstancesCreateRestoreRefusesTheOtherShapes(t *testing.T) {
	const want = "instances create: a restore is a plain instance. Drop --from, --kind, --addr and --role."
	for _, extra := range [][]string{
		{"--from", "other.jam.bab.oncarlos.com"},
		{"--kind", "service"},
		{"--addr", "10.0.0.1:8090"},
		{"--role", "replica"},
		{"--from", "other.jam.bab.oncarlos.com", "--kind", "service"},
		{"--from", "other.jam.bab.oncarlos.com", "--addr", "10.0.0.1:8090"},
		{"--from", "other.jam.bab.oncarlos.com", "--role", "replica"},
	} {
		c := &restoreConsole{answer: restoreAnswerOn}
		ts := c.serve(t)
		out, err := runInstancesCreateBin(t, ts, append([]string{"--restore"}, extra...)...)
		if err == nil || !strings.Contains(out, want) {
			t.Errorf("--restore %v: err %v, output\n%s\nwant %q", extra, err, out, want)
		}
		if len(c.bodies) != 0 {
			t.Errorf("--restore %v sent requests: %q", extra, c.bodies)
		}
	}
}

func TestInstancesCreateHelpListsRestore(t *testing.T) {
	bin := buildCarlos(t)
	out, _ := runCarlosEnv(t, bin, []string{"instances", "create", "-h"})
	want := "bring back a deleted instance on this host with the data it kept: the same app's plain instance, created and deleted after restore was available"
	if !strings.Contains(out, "-restore") || !strings.Contains(out, want) {
		t.Errorf("instances create -h lacks the restore flag or its help:\n%s", out)
	}
}
