package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// viewFixture is a carlos instances list output in testdata/view, written
// by the real renderer: the root package's
// TestReplicaDrillViewFixturesMatchRenderer keeps every file equal to what
// printInstancesList prints today.
func viewFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "view", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// TestReplicaDrillViewParsesRenderer (Astra I5): the live view is read
// from the CLI's actual output, its capitalised State and Health labels
// included: copies from the copies table, one copy from the main row's
// HEALTH, the deploy state from its REASON.
func TestReplicaDrillViewParsesRenderer(t *testing.T) {
	const host = "shop.example.com"
	for _, c := range []struct {
		file           string
		healthy, total int
		mainRunning    bool
		reason         string
	}{
		{"one-of-two.txt", 1, 2, true, ""},
		{"one-of-two-missing.txt", 1, 2, true, ""},
		{"two-of-two-done.txt", 2, 2, true, deployDoneStatus},
		{"two-of-two-failed.txt", 2, 2, true, deployFailedStatus},
		{"one-copy.txt", 0, 0, true, ""},
		{"one-copy-asleep.txt", 0, 0, false, ""},
		{"one-copy-not-responding.txt", 0, 0, false, ""},
	} {
		t.Run(c.file, func(t *testing.T) {
			v := copiesOf(viewFixture(t, c.file), host)
			if v.healthy != c.healthy || v.total != c.total || v.mainRunning != c.mainRunning || v.reason != c.reason {
				t.Fatalf("read %+v, want healthy %d total %d running %v reason %q", v, c.healthy, c.total, c.mainRunning, c.reason)
			}
		})
	}
	// Another host's rows are never this host's.
	if v := copiesOf(viewFixture(t, "two-of-two-done.txt"), "other.example.com"); v.total != 0 || !v.mainRunning || v.reason != "" {
		t.Fatalf("other host read as %+v", v)
	}
	// The labels the drill matches are the renderer's: lower-case words
	// (the console's wire states) are not.
	lower := strings.NewReplacer("Running", "running", "Healthy", "healthy").Replace(viewFixture(t, "one-of-two.txt"))
	if v := copiesOf(lower, host); v.healthy != 0 || v.mainRunning {
		t.Fatalf("lower-case words read as %+v", v)
	}
}

// TestReplicaDrillDeployStatusWords: the deploy states the drill waits for
// are still the console's own words.
func TestReplicaDrillDeployStatusWords(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "internal", "console", "replicadeploy.go"))
	if err != nil {
		t.Fatal(err)
	}
	for name, word := range map[string]string{"replicaDeployDone": deployDoneStatus, "replicaDeployFailed": deployFailedStatus} {
		if !regexp.MustCompile(`\b` + name + `\s*=\s*` + regexp.QuoteMeta(strconv.Quote(word))).Match(src) {
			t.Errorf("internal/console/replicadeploy.go no longer has %s = %q", name, word)
		}
	}
}

// TestReplicaDrillFailingRelease (Astra I6): the failing release step
// passes only when the release command ran exactly once and the live view
// shows the deploy failed.
func TestReplicaDrillFailingRelease(t *testing.T) {
	for _, c := range []struct {
		name  string
		runs  int
		view  string
		fails int
	}{
		{"ran once, reached failed", 1, "two-of-two-failed.txt", 0},
		{"never ran", 0, "two-of-two-failed.txt", 1},
		{"ran twice", 2, "two-of-two-failed.txt", 1},
		{"ran once, never reached failed", 1, "two-of-two-done.txt", 1},
		{"never ran, never reached failed", 0, "two-of-two-done.txt", 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/drill/state" {
					http.NotFound(w, r)
					return
				}
				json.NewEncoder(w).Encode(fixtureState{ReleaseCount: 7 + c.runs})
			}))
			defer srv.Close()
			bin := t.TempDir()
			script := "#!/bin/sh\ncat " + strconv.Quote(filepath.Join(mustAbs(t, "testdata"), "view", c.view)) + "\n"
			if err := os.WriteFile(filepath.Join(bin, "carlos"), []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
			d := &drill{cfg: drillConfig{App: "shop", Host: "shop.example.com"}, client: srv.Client(), baseURL: srv.URL,
				log: devNull(t), viewWait: 300 * time.Millisecond}
			var report drillReport
			if err := d.failingRelease(context.Background(), &report, fixtureState{ReleaseCount: 7}); err != nil {
				t.Fatal(err)
			}
			if len(d.failed) != c.fails || report.FailingReleaseRuns != c.runs || report.FailingReached != (c.view == "two-of-two-failed.txt") {
				t.Fatalf("failed %v, report %+v", d.failed, report)
			}
			// The counter read is a sample the hub counts.
			if all := d.all(); len(all) != 1 || all[0].Phase != phaseState || all[0].Status != 200 || all[0].Done.IsZero() {
				t.Fatalf("state read samples %+v", all)
			}
		})
	}
}

func mustAbs(t *testing.T, p string) string {
	t.Helper()
	a, err := filepath.Abs(p)
	if err != nil {
		t.Fatal(err)
	}
	return a
}
