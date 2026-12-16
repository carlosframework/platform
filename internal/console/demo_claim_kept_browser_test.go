package console

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestDemoClaimKeptHeadless(t *testing.T) {
	chromium, err := exec.LookPath("chromium")
	if err != nil {
		t.Skip("no Chromium")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node")
	}
	type scene struct {
		URL, Mode, Theme string
		Width            int
	}
	var scenes []scene
	for _, mode := range []string{"live", "done"} {
		for _, theme := range []string{"light", "dark"} {
			for _, width := range []int{390, 1280} {
				s, token, _, op := keptFixture(t)
				if mode == "done" {
					if _, err := s.store.db.Exec(`UPDATE demo_claim_ops SET phase='done' WHERE id=?`, op.ID); err != nil {
						t.Fatal(err)
					}
				}
				ts := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/__test_complete" {
						if _, err := s.store.db.Exec(`UPDATE demo_claim_ops SET phase='done' WHERE id=?`, op.ID); err != nil {
							t.Error(err)
						}
						w.WriteHeader(204)
						return
					}
					s.mux.ServeHTTP(w, r)
				}))
				t.Cleanup(ts.Close)
				s.cfg.Origin = "http://" + ts.Listener.Addr().String()
				ts.Start()
				scenes = append(scenes, scene{ts.URL + "/demo/claim/kept#k=" + token, mode, theme, width})
			}
		}
	}
	encoded, err := json.Marshal(scenes)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "testdata/demo_claim_kept_browser.mjs", chromium, t.TempDir(), string(encoded), os.Getenv("CARLOS_DEMO_CLAIM_SCREENSHOTS"))
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("kept browser: %v\n%s", err, output)
	}
	t.Log(string(output))
}
