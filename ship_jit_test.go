package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// shipMeta decodes the "meta" part of a ship's multipart request body
// (the boundary is the body's first line), so a test reads the field the
// CLI sent rather than any text of the body. A body with no meta part is
// an error.
func shipMeta(body []byte) (map[string]any, error) {
	first, err := bufio.NewReader(bytes.NewReader(body)).ReadString('\n')
	boundary, found := strings.CutPrefix(strings.TrimRight(first, "\r\n"), "--")
	if err != nil || !found {
		return nil, errors.New("not a multipart body")
	}
	mr := multipart.NewReader(bytes.NewReader(body), boundary)
	for {
		p, err := mr.NextPart()
		if err != nil {
			return nil, fmt.Errorf("no meta part: %w", err)
		}
		if p.FormName() != "meta" {
			continue
		}
		var meta map[string]any
		if err := json.NewDecoder(p).Decode(&meta); err != nil {
			return nil, fmt.Errorf("the meta part: %w", err)
		}
		return meta, nil
	}
}

// jitShipCLI is the carlos binary logged in to a fake console that answers
// one ship of app hello, and the console, so a test can read what was sent.
// The console echoes the jit its meta part received, as a real one does.
func jitShipCLI(t *testing.T) (run func(args ...string) (string, error), fc *firstDeployServer) {
	t.Helper()
	bin := buildCarlos(t)
	fc = newFirstDeployServer(t, map[string]func(http.ResponseWriter, []byte){
		"POST /api/cli/apps/ops/hello/releases": func(w http.ResponseWriter, body []byte) {
			reply := map[string]any{"result": "shipped", "version": "v1"}
			if meta, err := shipMeta(body); err == nil && meta["jit"] == true {
				reply["jit"] = true
			}
			raw, _ := json.Marshal(reply)
			w.WriteHeader(http.StatusCreated)
			w.Write(raw)
		},
	})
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
	return func(args ...string) (string, error) {
		t.Helper()
		cmd := exec.Command(bin, append([]string{"ship", "--console", fc.ts.URL, "--account", "ops", "--app", "hello"}, args...)...)
		cmd.Env = carlosTestEnv(t, "CARLOS_CREDENTIALS="+credPath, "CARLOS_DEPLOYMENT_BUCKET=", "CARLOS_DEPLOYMENT_DIR=")
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		return string(out), err
	}, fc
}

// TestShipJITOnABinaryReleaseSendsIt: --jit on a binary ship reaches the
// console's meta part as "jit": true, and the direct-bucket path stores it
// in the manifest. A ship without the flag names no jit.
func TestShipJITOnABinaryReleaseSendsIt(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the carlos binary")
	}
	t.Run("api", func(t *testing.T) {
		run, fc := jitShipCLI(t)
		if out, err := run("--version", "v1", "--jit", versioningArtifact(t, "one")); err != nil {
			t.Fatalf("ship --jit: %v\n%s", err, out)
		}
		meta, err := shipMeta(fc.bodies["POST /api/cli/apps/ops/hello/releases"])
		if err != nil || meta["jit"] != true {
			t.Fatalf("the meta part = %v (%v), want \"jit\": true", meta, err)
		}
		if out, err := run("--version", "v1", versioningArtifact(t, "one")); err != nil {
			t.Fatalf("ship: %v\n%s", err, out)
		}
		meta, err = shipMeta(fc.bodies["POST /api/cli/apps/ops/hello/releases"])
		if _, named := meta["jit"]; err != nil || named {
			t.Fatalf("a ship without --jit: the meta part = %v (%v), want no jit", meta, err)
		}
	})
	t.Run("direct", func(t *testing.T) {
		run, bucket := versioningCLI(t)
		if out, err := run("ship", "-app", "kass", "-version", "v1", "--jit", versioningArtifact(t, "one")); err != nil {
			t.Fatalf("ship --jit: %v\n%s", err, out)
		}
		st := release.NewDirStore(bucket)
		m, err := release.GetManifest(context.Background(), st, release.OpsAccount, "kass", "v1")
		if err != nil || !m.JIT || m.Kind != "binary" {
			t.Fatalf("manifest v1 = %+v, %v, want a binary with jit", m, err)
		}
		if out, err := run("ship", "-app", "kass", "-version", "v2", versioningArtifact(t, "two")); err != nil {
			t.Fatalf("ship: %v\n%s", err, out)
		}
		if m, err := release.GetManifest(context.Background(), st, release.OpsAccount, "kass", "v2"); err != nil || m.JIT {
			t.Fatalf("manifest v2 = %+v, %v, want no jit", m, err)
		}
	})
}

// TestShipJITRefusedOnStaticAndFromRelease: a static ship with --jit is
// refused with C3 and --from-release with --jit names the flag; neither
// reaches the console.
func TestShipJITRefusedOnStaticAndFromRelease(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the carlos binary")
	}
	run, fc := jitShipCLI(t)
	site := t.TempDir()
	if err := os.WriteFile(filepath.Join(site, "index.html"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := run("--version", "v1", "--kind", "static", "--jit", site)
	if err == nil || !strings.Contains(out, "jit belongs to binary and rootfs releases only") {
		t.Fatalf("static ship --jit: %v\n%s", err, out)
	}
	out, err = run("--from-release", t.TempDir(), "--jit")
	if err == nil || !strings.Contains(out, "--from-release ships the release's own settings, so it cannot be combined with --jit") {
		t.Fatalf("ship --from-release --jit: %v\n%s", err, out)
	}
	if fc.called("POST /api/cli/apps/ops/hello/releases") {
		t.Fatal("a refused ship reached the console")
	}

	direct, bucket := versioningCLI(t)
	out, err = direct("ship", "-app", "kass", "-version", "v1", "--kind", "static", "--jit", site)
	if err == nil || !strings.Contains(out, "jit belongs to binary and rootfs releases only") {
		t.Fatalf("direct static ship --jit: %v\n%s", err, out)
	}
	if _, err := release.GetManifest(context.Background(), release.NewDirStore(bucket), release.OpsAccount, "kass", "v1"); err == nil {
		t.Fatal("a refused ship stored a manifest")
	}
}

// TestShipFromReleaseCarriesABinaryReleasesJIT: a pulled binary release
// with jit is copied with it, as a rootfs one is.
func TestShipFromReleaseCarriesABinaryReleasesJIT(t *testing.T) {
	sha := strings.Repeat("a", 64)
	m := &release.Manifest{Schema: 1, App: "shop", Version: "v1", Kind: "binary", JIT: true,
		Artifacts: map[string]release.Artifact{"linux-arm64": {File: "linux-arm64", SHA256: sha, Size: 1}}}
	meta, err := fromReleaseMetaFor(m, false, "")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if !meta.JIT || !strings.Contains(string(raw), `"jit":true`) {
		t.Fatalf("meta = %s, want jit", raw)
	}
	m.JIT = false
	if meta, _ := fromReleaseMetaFor(m, false, ""); meta.JIT {
		t.Fatal("a release without jit is copied with it")
	}
}
