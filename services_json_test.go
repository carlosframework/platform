// Tests for `carlos services create|rotate --json` (#1056): a script that
// extracted the whole `CARLOS_SERVICE_TOKEN=<secret>` line from the human
// output and stored it as the app's secret made every call answer 401.
// --json hands a script one object with the bare secret, and nothing else
// on stdout.
package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// decodeOnlyObject decodes out as exactly one JSON object and fails if
// anything but whitespace follows it: --json's stdout is for a parser.
func decodeOnlyObject(t *testing.T, out string, v any) {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(out))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		t.Fatalf("stdout is not one JSON object of the expected shape: %v\n%s", err, out)
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		t.Fatalf("stdout carries more than one JSON value (next: %s, err %v):\n%s", extra, err, out)
	}
}

func TestServicesCreateJSONIsOneObjectWithTheBareSecret(t *testing.T) {
	servicesCLIFixture(t)
	buf := captureStdout(t)

	RunServices([]string{"create", "-role", "publish", "-app", "titogo", "-account", "bab", "--json", "amadan-hub"})

	out := buf.String()
	var got struct {
		Name     string     `json:"name"`
		Account  string     `json:"account"`
		App      string     `json:"app"`
		Role     string     `json:"role"`
		Rungs    []string   `json:"rungs"`
		Commands [][]string `json:"commands"`
		Scope    string     `json:"scope"`
		Doors    []string   `json:"doors"`
		Secret   string     `json:"secret"`
	}
	decodeOnlyObject(t, out, &got)
	if got.Name != "amadan-hub" || got.Account != "bab" || got.App != "titogo" || got.Role != "publish" {
		t.Fatalf("object = %+v", got)
	}
	if got.Secret != tokenFor(1) {
		t.Fatalf("secret = %q, want the bare %q", got.Secret, tokenFor(1))
	}
	if got.Rungs == nil || got.Commands == nil {
		t.Fatalf("rungs/commands must be [] rather than null for a script: %s", out)
	}
	if len(got.Doors) != 3 {
		t.Fatalf("doors = %v, want the console's three", got.Doors)
	}
	if n := strings.Count(out, tokenFor(1)); n != 1 {
		t.Fatalf("secret appeared %d times, want exactly 1:\n%s", n, out)
	}
	for _, prose := range []string{"CARLOS_SERVICE_TOKEN", "using ", "shown once", "deliver it"} {
		if strings.Contains(out, prose) {
			t.Fatalf("--json stdout carries the human text %q:\n%s", prose, out)
		}
	}
}

func TestServicesCreateJSONAccountWideHasAnEmptyApp(t *testing.T) {
	servicesCLIFixture(t)
	buf := captureStdout(t)

	RunServices([]string{"create", "-role", "publish", "-account", "bab", "-json", "amadan-hub"})

	var got map[string]any
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, buf)
	}
	if app, ok := got["app"]; !ok || app != "" {
		t.Fatalf("app = %v (present %v), want \"\" for an account-wide credential", app, ok)
	}
}

func TestServicesRotateJSONIsOneObjectWithTheBareSecret(t *testing.T) {
	servicesCLIFixture(t)
	buf := captureStdout(t)

	RunServices([]string{"rotate", "-account", "bab", "--json", "amadan-hub"})

	out := buf.String()
	var got struct {
		Name    string `json:"name"`
		Account string `json:"account"`
		Secret  string `json:"secret"`
	}
	decodeOnlyObject(t, out, &got)
	if got.Name != "amadan-hub" || got.Account != "bab" || got.Secret != tokenFor(1) {
		t.Fatalf("object = %+v", got)
	}
	for _, prose := range []string{"CARLOS_SERVICE_TOKEN", "using ", "ROTATION", "deliver it"} {
		if strings.Contains(out, prose) {
			t.Fatalf("--json stdout carries the human text %q:\n%s", prose, out)
		}
	}
}

// servicesJSONAccountFixture is a fake console for --json with the account
// left out: create, rotate, and the memberships listing default account
// resolution reads (GET /api/cli/apps). accounts nil answers that listing
// 404, the old-console fallback. It returns the console's URL.
func servicesJSONAccountFixture(t *testing.T, accounts []map[string]any) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CARLOS_CONSOLE", "")
	t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "")
	t.Setenv("CARLOS_DEPLOYMENT_DIR", "")
	t.Chdir(t.TempDir())
	creds := filepath.Join(home, "carlos-credentials")
	t.Setenv("CARLOS_CREDENTIALS", creds)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/cli/apps", func(w http.ResponseWriter, r *http.Request) {
		if accounts == nil {
			http.NotFound(w, r)
			return
		}
		json.NewEncoder(w).Encode(map[string]any{"accounts": accounts})
	})
	mux.HandleFunc("POST /api/cli/services/{account}", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		json.NewEncoder(w).Encode(map[string]any{"token": tokenFor(1), "doors": []string{"GET /api/cli/apps"}})
	})
	mux.HandleFunc("POST /api/cli/services/{account}/{name}/rotate", func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"token": tokenFor(1)})
	})
	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)
	writeTestCredential(t, creds, ts.URL)
	return ts.URL
}

// With no --account, default resolution prints "account: …" on its way;
// in --json mode that must not reach stdout, on every path: a configured
// default, the caller's one membership, and an old console's fallback
// (#1056 review R1, P1).
func TestServicesJSONWithoutAccountIsStillOneObject(t *testing.T) {
	for _, tc := range []struct {
		name     string
		accounts []map[string]any
		config   bool
		want     string
	}{
		{"configured default", []map[string]any{{"name": "shop", "sqid": "bab"}, {"name": "other", "sqid": "cad"}}, true, "bab"},
		{"one membership", []map[string]any{{"name": "shop", "sqid": "bab"}}, false, "bab"},
		{"old console", nil, false, "ops"},
	} {
		for _, verb := range [][]string{
			{"create", "-role", "publish", "--json", "amadan-hub"},
			{"rotate", "--json", "amadan-hub"},
		} {
			t.Run(tc.name+"/"+verb[0], func(t *testing.T) {
				url := servicesJSONAccountFixture(t, tc.accounts)
				if tc.config {
					if err := saveConfigAccount(filepath.Join(".carlos", "config"), url, "bab", 0o755); err != nil {
						t.Fatal(err)
					}
				}
				buf := captureStdout(t)
				RunServices(verb)
				var got map[string]any
				dec := json.NewDecoder(strings.NewReader(buf.String()))
				if err := dec.Decode(&got); err != nil {
					t.Fatalf("stdout is not JSON: %v\n%s", err, buf)
				}
				var extra json.RawMessage
				if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
					t.Fatalf("stdout carries more than one JSON value:\n%s", buf)
				}
				if got["account"] != tc.want || got["secret"] != tokenFor(1) {
					t.Fatalf("object = %v, want account %s and the secret", got, tc.want)
				}
				if stdout != buf {
					t.Fatal("the verb left the package stdout pointed elsewhere")
				}
			})
		}
	}
}

type fullWriter struct{}

func (fullWriter) Write([]byte) (int, error) { return 0, errors.New("no space left on device") }

// A secret that could not be written is a failure, and the refusal says
// how to recover without the secret in it (#1056 review R1, P2).
func TestServicesJSONWriteFailureIsReported(t *testing.T) {
	err := writeServiceJSON(fullWriter{}, serviceRotatedJSON{Name: "amadan-hub", Account: "bab", Secret: tokenFor(1)})
	if err == nil {
		t.Fatal("a failed write returned nil")
	}
	msg := serviceSecretUnwritten("services rotate", "rotated", "bab", "amadan-hub", err).Error()
	for _, want := range []string{"amadan-hub was rotated", "could not be written", "no space left on device", "carlos services rotate --account bab amadan-hub"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("refusal %q lacks %q", msg, want)
		}
	}
	if strings.Contains(msg, tokenFor(1)) {
		t.Fatalf("refusal carries the secret: %q", msg)
	}
}

// Through the binary with stdout on /dev/full: non-zero, the refusal on
// stderr, and no secret anywhere.
func TestServicesJSONToAFullDeviceExitsNonZero(t *testing.T) {
	full, err := os.OpenFile("/dev/full", os.O_WRONLY, 0)
	if err != nil {
		t.Skip("no /dev/full here")
	}
	defer full.Close()
	bin := buildCarlos(t)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/rotate") {
			w.WriteHeader(http.StatusCreated)
		}
		json.NewEncoder(w).Encode(map[string]any{"token": tokenFor(1), "doors": []string{}})
	}))
	defer ts.Close()
	scratch := t.TempDir()
	creds := filepath.Join(scratch, "credentials")
	writeTestCredential(t, creds, ts.URL)
	for _, args := range [][]string{
		{"services", "create", "--role", "publish", "--account", "bab", "--json", "amadan-hub"},
		{"services", "rotate", "--account", "bab", "--json", "amadan-hub"},
	} {
		cmd := exec.Command(bin, args...)
		cmd.Env = carlosTestEnv(t, "CARLOS_CREDENTIALS="+creds, "CARLOS_DEPLOYMENT_BUCKET=", "CARLOS_DEPLOYMENT_DIR=")
		cmd.Dir = scratch
		cmd.Stdout = full
		var stderr strings.Builder
		cmd.Stderr = &stderr
		if err := cmd.Run(); err == nil {
			t.Fatalf("%s exited 0 with the secret unwritten; stderr:\n%s", args[1], stderr.String())
		}
		if !strings.Contains(stderr.String(), "could not be written") || strings.Contains(stderr.String(), tokenFor(1)) {
			t.Fatalf("%s: stderr = %q, want the refusal without the secret", args[1], stderr.String())
		}
	}
}
