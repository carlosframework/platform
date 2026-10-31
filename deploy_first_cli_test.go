package main

import (
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFirstDeployCLI(t *testing.T) {
	bin := buildCarlos(t)
	for _, scenario := range []string{"new", "existing", "restricted", "unavailable", "bad artifact", "bad env"} {
		t.Run(scenario, func(t *testing.T) {
			exists := scenario == "existing" || scenario == "restricted"
			handlers := map[string]func(http.ResponseWriter, []byte){}
			handlers["GET /api/cli/apps/ops/hello/instances"] = func(w http.ResponseWriter, _ []byte) {
				if scenario == "unavailable" {
					w.WriteHeader(503)
					return
				}
				if !exists {
					w.WriteHeader(404)
					return
				}
				if scenario == "existing" {
					json.NewEncoder(w).Encode(map[string]any{"instances": []apiInstanceRecord{{Host: "hello.test", Channel: "edge", Environment: "preview"}}})
					return
				}
				json.NewEncoder(w).Encode(map[string]any{"instances": []apiInstanceRecord{}})
			}
			handlers["GET /api/cli/apps"] = func(w http.ResponseWriter, _ []byte) {
				json.NewEncoder(w).Encode(map[string]any{"accounts": []map[string]any{{"name": "ops", "sqid": "bab", "apps": []string{}}}})
			}
			handlers["GET /api/cli/apps/ops/list"] = func(w http.ResponseWriter, _ []byte) { w.Write([]byte("[]")) }
			handlers["POST /api/cli/apps/ops/new"] = func(w http.ResponseWriter, b []byte) {
				exists = true
				json.NewEncoder(w).Encode(map[string]string{"app": "hello", "account": "bab"})
			}
			handlers["GET /api/cli/apps/ops/hello/channels"] = func(w http.ResponseWriter, _ []byte) {
				w.Write([]byte(`{"channels":[],"pipeline_entry":"edge","pipeline_channels":["edge"]}`))
			}
			handlers["PUT /api/cli/apps/ops/hello/instances-manifest"] = func(w http.ResponseWriter, b []byte) {
				if scenario == "restricted" {
					w.WriteHeader(http.StatusForbidden)
					return
				}
				w.Write([]byte(`{"domain":"bab.apps.test"}`))
			}
			handlers["POST /api/cli/apps/ops/hello/instances"] = func(w http.ResponseWriter, b []byte) {
				var in map[string]any
				json.Unmarshal(b, &in)
				if in["channel"] != "edge" || in["host"] != "hello.bab.apps.test" {
					t.Errorf("create body: %s", b)
				}
				w.WriteHeader(http.StatusCreated)
				w.Write([]byte(`{"host":"hello.bab.apps.test","channel":"edge","kind":"instance"}`))
			}
			handlers["PUT /api/cli/apps/ops/hello/config"] = func(w http.ResponseWriter, b []byte) {
				var in apiConfigApply
				if err := json.Unmarshal(b, &in); err != nil {
					t.Error(err)
				}
				wantBundle := ""
				if scenario == "existing" {
					wantBundle = "preview"
				}
				if in.Environment != wantBundle || in.Set["PORT"].Value != "8080" {
					t.Errorf("config: %+v", in)
				}
				w.Write([]byte(`{}`))
			}
			handlers["POST /api/cli/apps/ops/hello/releases"] = func(w http.ResponseWriter, b []byte) {
				w.WriteHeader(http.StatusCreated)
				w.Write([]byte(`{"version":"first493"}`))
			}
			handlers["POST /api/cli/apps/ops/hello/promote"] = func(w http.ResponseWriter, b []byte) {
				w.Write([]byte(`{"result":"promoted","held":true,"held_until":"2099-01-01T00:00:00Z"}`))
			}
			fc := newFirstDeployServer(t, handlers)
			credPath := filepath.Join(t.TempDir(), "credentials")
			t.Setenv("CARLOS_CREDENTIALS", credPath)
			creds, err := loadCredentials()
			if err != nil {
				t.Fatal(err)
			}
			creds.put(credential{Console: fc.ts.URL, Address: "test@example.test", Token: "test-token", ExpiresAt: time.Now().Add(time.Hour)})
			if err := creds.save(); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			artifact := filepath.Join(dir, "hello")
			if scenario != "bad artifact" {
				if err := os.WriteFile(artifact, []byte("binary"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			env := "PORT=8080"
			if scenario == "bad env" {
				env = "DO-NOT-PRINT"
			}
			args := []string{"deploy", "--console", fc.ts.URL, "--account", "ops", "--app", "hello", "--version", "first493"}
			if scenario == "restricted" {
				args = append(args, "--channel", "canary/test")
			} else {
				args = append(args, "--env", env)
			}
			args = append(args, artifact)
			cmd := exec.Command(bin, args...)
			cmd.Env = carlosTestEnv(t, "CARLOS_CREDENTIALS="+credPath, "CARLOS_DEPLOYMENT_BUCKET=", "CARLOS_DEPLOYMENT_DIR=")
			cmd.Dir = dir
			out, err := cmd.CombinedOutput()
			if scenario == "new" || scenario == "existing" || scenario == "restricted" {
				if err != nil {
					t.Fatalf("deploy: %v\n%s", err, out)
				}
				if !fc.called("POST /api/cli/apps/ops/hello/promote") {
					t.Fatalf("did not promote: %s", out)
				}
				if scenario == "existing" && (fc.called("GET /api/cli/apps") || fc.called("POST /api/cli/apps/ops/new") || fc.called("PUT /api/cli/apps/ops/hello/instances-manifest")) {
					t.Fatal("existing deploy attempted setup")
				}
				if scenario == "restricted" && (fc.called("POST /api/cli/apps/ops/hello/instances") || fc.called("PUT /api/cli/apps/ops/hello/config")) {
					t.Fatal("restricted credential created an instance or changed config")
				}
				if scenario == "new" && !strings.Contains(string(out), "created instance hello.bab.apps.test") {
					t.Fatalf("missing creation output: %s", out)
				}
			} else {
				if err == nil {
					t.Fatalf("wanted refusal: %s", out)
				}
				if writes := fc.wrote(); len(writes) > 0 {
					t.Fatalf("refused deploy wrote: %v", writes)
				}
				if strings.Contains(string(out), "DO-NOT-PRINT") {
					t.Fatalf("value leaked: %s", out)
				}
			}
		})
	}
}
