package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
)

func TestCopiesCLI(t *testing.T) {
	for _, reply := range []string{`{"copies":2}`, `{"copies":1}`, `{}`, `invalid`} {
		t.Run(reply, func(t *testing.T) {
			var body struct {
				Copies  int
				Message string
			}
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPut || r.URL.Path != "/api/cli/apps/bab/shop/copies" {
					t.Errorf("request: %s %s", r.Method, r.URL.Path)
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
				}
				io.WriteString(w, reply)
			}))
			defer ts.Close()
			old := stdout
			var out bytes.Buffer
			stdout = &out
			defer func() { stdout = old }()
			err := appsCopiesRun(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop", 2, "add capacity")
			if body.Copies != 2 || body.Message != "add capacity" {
				t.Fatalf("body: %+v", body)
			}
			if reply == `{"copies":2}` {
				if err != nil || out.String() != "shop: 2 copies requested for each instance\n" {
					t.Fatalf("success: %q %v", out.String(), err)
				}
			} else if err == nil || err.Error() != fmt.Sprintf(appsCopiesMismatch, 2) || out.Len() != 0 {
				t.Fatalf("mismatch: %q %v", out.String(), err)
			}
		})
	}
}
func TestCopiesNeverFallsBackToBucket(t *testing.T) {
	cmd := exec.Command(sharedCarlos(t), "apps", "set", "shop", "--copies", "2", "--no-prompt")
	cmd.Dir = t.TempDir()
	cmd.Env = carlosTestEnv(t, "CARLOS_DEPLOYMENT_DIR="+t.TempDir())
	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), appsSetDirectMode) {
		t.Fatalf("direct mode: %v %s", err, out)
	}
}

func TestCopiesHelpHasOneDefault(t *testing.T) {
	cmd := exec.Command(sharedCarlos(t), "apps", "set", "--help")
	cmd.Dir = t.TempDir()
	cmd.Env = carlosTestEnv(t)
	out, _ := cmd.CombinedOutput()
	for _, line := range strings.Split(string(out), "\n") {
		if strings.Contains(line, appsSetFlagCopies) {
			if strings.Count(line, "(default 1)") != 1 || strings.Count(line, "(default") != 1 {
				t.Fatalf("copies help default: %s", line)
			}
			return
		}
	}
	t.Fatalf("copies help missing: %s", out)
}
