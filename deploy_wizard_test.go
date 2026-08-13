package main

import (
	"context"
	"encoding/json"
	"flag"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFlagWasSet(t *testing.T) {
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	fs.String("kind", "binary", "")
	fs.String("target", "linux-arm64", "")
	if err := fs.Parse([]string{"-kind", "static"}); err != nil {
		t.Fatal(err)
	}
	if !flagWasSet(fs, "kind") || flagWasSet(fs, "target") {
		t.Fatal("parsed -kind must report set; untyped -target must not")
	}
}

func TestDeployArtifactWizard(t *testing.T) {
	useTempCredentials(t)
	captureStdout(t)

	// A lone conventional dir pre-fills; an empty answer takes it.
	if err := os.MkdirAll("public", 0o755); err != nil {
		t.Fatal(err)
	}
	swapChooserIn(t, "\n")
	artifact, kind, _, err := deployArtifactWizard()
	if err != nil || artifact != "./public" || kind != "static" {
		t.Fatalf("suggested dir = %q %q %v", artifact, kind, err)
	}

	// Two conventional dirs: no suggestion, the empty answer is a miss and
	// a real answer on the retry lands.
	if err := os.MkdirAll("dist", 0o755); err != nil {
		t.Fatal(err)
	}
	swapChooserIn(t, "\npublic\n")
	if artifact, kind, _, err = deployArtifactWizard(); err != nil || artifact != "public" || kind != "static" {
		t.Fatalf("ambiguous dirs = %q %q %v", artifact, kind, err)
	}

	// A regular file is a binary, target pre-filled.
	if err := os.WriteFile("server", []byte("bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	swapChooserIn(t, "server\n\n")
	artifact, kind, target, err := deployArtifactWizard()
	if err != nil || artifact != "server" || kind != "binary" || target != "linux-arm64" {
		t.Fatalf("binary = %q %q %q %v", artifact, kind, target, err)
	}

	// A missing path re-prompts once, then the wizard gives up with the
	// build-first message.
	swapChooserIn(t, "nope\nalso-nope\n")
	if _, _, _, err = deployArtifactWizard(); err == nil ||
		!strings.Contains(err.Error(), "nothing to ship") {
		t.Fatalf("two misses = %v", err)
	}
}

// swapChooserIn points the shared prompt reader at a script for one test.
func swapChooserIn(t *testing.T, script string) {
	t.Helper()
	old := chooserIn
	chooserIn = strings.NewReader(script)
	t.Cleanup(func() { chooserIn = old })
}

func TestOfferCreateAppUsesDirectoryName(t *testing.T) {
	useTempCredentials(t)
	captureStdout(t)
	forceTerminal(t, true)
	var gotName string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Name string `json:"name"`
		}
		json.NewDecoder(r.Body).Decode(&in)
		gotName = in.Name
		json.NewEncoder(w).Encode(map[string]any{"app": in.Name, "account": "bdk",
			"url": "https://x/a/bdk/" + in.Name})
	}))
	t.Cleanup(ts.Close)

	// cwd's base name is the suggestion — make it a valid app name.
	dir := filepath.Join(t.TempDir(), "taskmonger")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Chdir(dir)
	swapChooserIn(t, "y\n")
	s := newTestSession(ts.URL)
	app := offerCreateApp(context.Background(), s, apiAcct{Seg: "bdk", Exact: true},
		&noAppsError{Account: "tom@keymail.dev"})
	if app != "taskmonger" || gotName != "taskmonger" {
		t.Fatalf("created %q (server saw %q), want the directory's name", app, gotName)
	}
}

func TestAccountName(t *testing.T) {
	s := &apiSession{accts: []apiAccountEntry{{Name: "tom@keymail.dev", Sqid: "bdk"}}}
	if got := s.accountName(apiAcct{Seg: "bdk", Exact: true}); got != "tom@keymail.dev" {
		t.Fatalf("by sqid = %q", got)
	}
	if got := s.accountName(apiAcct{Seg: "acme"}); got != "acme" {
		t.Fatalf("unknown segment must pass through, got %q", got)
	}
}
