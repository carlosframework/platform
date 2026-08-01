// End-to-end smoke of the release/serve/rollback loop, AWS-free: a DirStore
// deployment bucket, a plain-HTTP edge on a TCP port, a real compiled tenant
// (testdata/echoapp) behind a TCP-addr route, a static site behind a
// channel-tracked static route, and the fleet status page behind a
// bucket-backed kind=status route. Host-side adoption (release.Pass, symlink
// repointing) is internal/host territory and is deliberately NOT exercised
// here — the loop this test proves is:
//
//  1. the edge routes to a live backend by Host header,
//  2. a shipped+promoted static tree is served through the edge,
//  3. promote advances the served content, rollback returns the pointer to
//     the previous version, and the static handler swaps back on re-check.
//  4. one fleet status publish tick lands status/{index.html,fleet.json} in
//     the same deployment bucket, and the edge's kind=status route serves
//     both back out through the identical Host-routed path.
package main_test

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
	"github.com/carlosframework/platform/internal/vet"
)

// e2eGet GETs the edge with an explicit Host header, the way a real client
// reaches a routed hostname.
func e2eGet(t *testing.T, base, host, path string) (int, string) {
	t.Helper()
	req, err := http.NewRequest("GET", base+path, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Host = host
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s%s (host %s): %v", base, path, host, err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, string(b)
}

func e2eShipSite(t *testing.T, store release.Store, version string, files map[string]string) {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}
	tarball, err := edge.PackDir(dir)
	if err != nil {
		t.Fatalf("PackDir: %v", err)
	}
	m := release.Manifest{
		Schema: 1, App: "site", Version: version, Kind: "static",
		Artifacts: map[string]release.Artifact{"site.tar.gz": {}},
	}
	if err := release.Ship(context.Background(), store, m, map[string][]byte{"site.tar.gz": tarball}); err != nil {
		t.Fatalf("Ship site %s: %v", version, err)
	}
}

func e2eShipBinary(t *testing.T, store release.Store, version string, bin []byte) {
	t.Helper()
	m := release.Manifest{
		Schema: 1, App: "echoapp", Version: version, Kind: "binary",
		Artifacts: map[string]release.Artifact{"echoapp": {}},
	}
	if err := release.Ship(context.Background(), store, m, map[string][]byte{"echoapp": bin}); err != nil {
		t.Fatalf("Ship echoapp %s: %v", version, err)
	}
}

// The carlos-app@.socket listener handoff, systemd-free: the test plays
// root systemd — binds the tenant's unix socket itself, passes the fd as fd
// 3 with LISTEN_FDS=1 — and proves the tenant serves on the inherited
// listener without ever touching the socket path. This is the contract that
// lets the socket file stay carlos-owned 0600 (only the edge connects,
// tenants can't reach each other) while a DynamicUser tenant owns the
// process.
func TestTenantInheritsActivationSocket(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not found")
	}
	tmp := t.TempDir()
	appBin := filepath.Join(tmp, "echoapp")
	build := exec.Command(goBin, "build", "-o", appBin, "./testdata/echoapp")
	build.Env = os.Environ()
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build echoapp: %v\n%s", err, out)
	}

	// Short path — sun_path is ~104 bytes and t.TempDir() can blow it.
	sock := filepath.Join(os.TempDir(), fmt.Sprintf("carlos-e2e-%d.sock", os.Getpid()))
	os.Remove(sock)
	t.Cleanup(func() { os.Remove(sock) })
	ln, err := net.Listen("unix", sock)
	if err != nil {
		if strings.Contains(err.Error(), "operation not permitted") {
			t.Skipf("unix-socket listeners not permitted in this environment: %v", err)
		}
		t.Fatalf("listen unix: %v", err)
	}
	defer ln.Close()
	f, err := ln.(*net.UnixListener).File()
	if err != nil {
		t.Fatalf("listener fd: %v", err)
	}
	defer f.Close()

	app := exec.Command(appBin)    // no -socket, no -addr: the fd is the listener
	app.ExtraFiles = []*os.File{f} // child fd 3, where sd_listen_fds starts
	app.Env = append(os.Environ(), "LISTEN_FDS=1", "BUILD=sockv1")
	if err := app.Start(); err != nil {
		t.Fatalf("start echoapp: %v", err)
	}
	t.Cleanup(func() {
		_ = app.Process.Kill()
		_, _ = app.Process.Wait()
	})

	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		},
	}}
	get := func(path string) (int, string, error) {
		resp, err := client.Get("http://tenant.local" + path)
		if err != nil {
			return 0, "", err
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), nil
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		code, body, err := get("/healthz")
		if err == nil && code == 200 && body == "ok" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("tenant never healthy on the inherited listener: %d %q %v", code, body, err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if code, body, err := get("/"); err != nil || code != 200 || !strings.Contains(body, "BUILD=sockv1") {
		t.Fatalf("GET / over inherited socket = %d %q %v, want 200 containing BUILD=sockv1", code, body, err)
	}
}

func TestEndToEndSmoke(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not found; skipping e2e smoke")
	}
	ctx := context.Background()
	tmp := t.TempDir()

	// --- build the tenant ---------------------------------------------------
	appBin := filepath.Join(tmp, "echoapp")
	build := exec.Command(goBin, "build", "-o", appBin, "./testdata/echoapp")
	build.Env = os.Environ()
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build echoapp: %v\n%s", err, out)
	}
	binBytes, err := os.ReadFile(appBin)
	if err != nil {
		t.Fatalf("read echoapp: %v", err)
	}

	// --- release plane: DirStore + signing keys -----------------------------
	store := release.NewDirStore(filepath.Join(tmp, "store"))
	seedB64, pubB64, err := release.GenerateKey()
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	priv, err := release.ParseSigningKey(seedB64, "e2e")
	if err != nil {
		t.Fatalf("ParseSigningKey: %v", err)
	}
	var pub ed25519.PublicKey
	if pub, err = release.ParsePublicKey(pubB64, "e2e"); err != nil {
		t.Fatalf("ParsePublicKey: %v", err)
	}

	// Ship + promote the binary app and the static site to canary/x.
	e2eShipBinary(t, store, "v1", binBytes)
	if err := release.Promote(ctx, store, priv, "echoapp", "canary/x", "v1"); err != nil {
		t.Fatalf("Promote echoapp v1: %v", err)
	}
	e2eShipSite(t, store, "v1", map[string]string{"index.html": "site v1", "docs/page.html": "docs v1"})
	e2eShipSite(t, store, "v2", map[string]string{"index.html": "site v2"})
	if err := release.Promote(ctx, store, priv, "site", "canary/x", "v1"); err != nil {
		t.Fatalf("Promote site v1: %v", err)
	}

	// The shipped binary release passes vet (boot check self-skips where the
	// sandbox forbids unix listeners).
	if probs := vet.Check(ctx, store, pub, "echoapp", "v1", true); len(probs) != 0 {
		t.Fatalf("vet.Check echoapp v1 = %v, want clean", probs)
	}

	// --- backend process on a TCP port (NOT a unix socket: sandbox) ---------
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("pick port: %v", err)
	}
	backendAddr := ln.Addr().String()
	ln.Close()
	app := exec.Command(appBin, "-addr", backendAddr)
	app.Env = append(os.Environ(), "BUILD=v1")
	if err := app.Start(); err != nil {
		t.Fatalf("start echoapp: %v", err)
	}
	t.Cleanup(func() {
		_ = app.Process.Kill()
		_, _ = app.Process.Wait()
	})
	waitUp := func() {
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			resp, err := http.Get("http://" + backendAddr + "/healthz")
			if err == nil {
				resp.Body.Close()
				if resp.StatusCode == 200 {
					return
				}
			}
			time.Sleep(100 * time.Millisecond)
		}
		t.Fatalf("echoapp never became healthy on %s", backendAddr)
	}
	waitUp()

	// --- registry + edge (dev shape: plain HTTP on a TCP port) --------------
	reg, err := registry.Open(filepath.Join(tmp, "registry.db"))
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	if err := reg.Upsert(registry.Route{Host: "app.local", Kind: "service", Addr: backendAddr, App: "echoapp", Channel: "canary/x", Status: "ready"}); err != nil {
		t.Fatalf("upsert app route: %v", err)
	}
	if err := reg.Upsert(registry.Route{Host: "site.local", Kind: "static", App: "site", Channel: "canary/x", Status: "ready"}); err != nil {
		t.Fatalf("upsert site route: %v", err)
	}
	if err := reg.Upsert(registry.Route{Host: "status.local", Kind: "status", Status: "ready"}); err != nil {
		t.Fatalf("upsert status route: %v", err)
	}
	e, err := edge.New(reg, nil)
	if err != nil {
		t.Fatalf("edge.New: %v", err)
	}
	e.EnableStatic(store, pub, filepath.Join(tmp, "static-cache"))
	e.SetStaticRecheck(0) // re-check the channel pointer on every request
	if err := e.Reload(); err != nil {
		t.Fatalf("edge.Reload: %v", err)
	}
	srv := httptest.NewServer(e)
	defer srv.Close()

	// (1) The edge routes by Host header to the live backend.
	if code, body := e2eGet(t, srv.URL, "app.local", "/"); code != 200 || !strings.Contains(body, "BUILD=v1") {
		t.Fatalf("GET app.local / = %d %q, want 200 containing BUILD=v1", code, body)
	}
	if code, body := e2eGet(t, srv.URL, "app.local", "/healthz"); code != 200 || body != "ok" {
		t.Fatalf("GET app.local /healthz = %d %q, want 200 ok", code, body)
	}
	if code, _ := e2eGet(t, srv.URL, "nobody.local", "/"); code != http.StatusNotFound {
		t.Fatalf("GET unknown host = %d, want 404", code)
	}

	// (2) The static site is served from the shipped+promoted tree.
	if code, body := e2eGet(t, srv.URL, "site.local", "/"); code != 200 || body != "site v1" {
		t.Fatalf("GET site.local / = %d %q, want 200 %q", code, body, "site v1")
	}
	if code, body := e2eGet(t, srv.URL, "site.local", "/docs/page.html"); code != 200 || body != "docs v1" {
		t.Fatalf("GET site.local /docs/page.html = %d %q, want 200 %q", code, body, "docs v1")
	}
	if code, _ := e2eGet(t, srv.URL, "site.local", "/missing"); code != http.StatusNotFound {
		t.Fatalf("GET site.local /missing = %d, want 404", code)
	}

	// (3) Promote advances the served site; rollback swaps it back.
	if err := release.Promote(ctx, store, priv, "site", "canary/x", "v2"); err != nil {
		t.Fatalf("Promote site v2: %v", err)
	}
	if code, body := e2eGet(t, srv.URL, "site.local", "/"); code != 200 || body != "site v2" {
		t.Fatalf("after promote, GET site.local / = %d %q, want 200 %q", code, body, "site v2")
	}
	if err := release.Rollback(ctx, store, priv, "site", "canary/x"); err != nil {
		t.Fatalf("Rollback site: %v", err)
	}
	cp, err := release.Channel(ctx, store, pub, "site", "canary/x")
	if err != nil {
		t.Fatalf("Channel site after rollback: %v", err)
	}
	if cp.Version != "v1" || len(cp.History) == 0 || cp.History[0] != "v2" {
		t.Fatalf("rolled-back pointer = %s (history %v), want v1 with v2 first in history", cp.Version, cp.History)
	}
	if code, body := e2eGet(t, srv.URL, "site.local", "/"); code != 200 || body != "site v1" {
		t.Fatalf("after rollback, GET site.local / = %d %q, want 200 %q", code, body, "site v1")
	}

	// (4) The fleet status page: one publish tick, then served through the
	// same edge by Host header. statusTick (internal/host/agent.go) is
	// unexported and lives in a different package, so this composes the
	// identical seam it runs on every 5-minute tick — CollectBox -> WriteBox
	// -> BuildFleet -> PublishFleet — directly over the same DirStore the
	// release plane above already writes to (EnableStatic wired that same
	// `store` in as the status route's backing store too).
	statusRoutes, err := reg.List()
	if err != nil {
		t.Fatalf("list routes for status tick: %v", err)
	}
	tickNow := time.Now()
	box := status.CollectBox(statusRoutes, status.Probes{MachineID: "e2e-box"}, tickNow)
	if err := status.WriteBox(ctx, store, box); err != nil {
		t.Fatalf("WriteBox: %v", err)
	}
	fleet, err := status.BuildFleet(ctx, store, statusRoutes, tickNow, 5*time.Minute)
	if err != nil {
		t.Fatalf("BuildFleet: %v", err)
	}
	if err := status.PublishFleet(ctx, store, fleet); err != nil {
		t.Fatalf("PublishFleet: %v", err)
	}

	if code, body := e2eGet(t, srv.URL, "status.local", "/"); code != 200 || !strings.Contains(body, "Fleet status") {
		t.Fatalf("GET status.local / = %d %q, want 200 containing %q", code, body, "Fleet status")
	}
	code, body := e2eGet(t, srv.URL, "status.local", "/fleet.json")
	if code != 200 {
		t.Fatalf("GET status.local /fleet.json = %d, want 200", code)
	}
	var decodedFleet status.Fleet
	if err := json.Unmarshal([]byte(body), &decodedFleet); err != nil {
		t.Fatalf("decode status.local /fleet.json: %v\nbody: %s", err, body)
	}

	// Binary channel pointer flow: ship v2 (same bytes — a rebuild), promote,
	// then roll back; the pointer must return to v1 with v2 as the rollback
	// target. (Applying the pointer on a box is host/agent territory.)
	e2eShipBinary(t, store, "v2", binBytes)
	if err := release.Promote(ctx, store, priv, "echoapp", "canary/x", "v2"); err != nil {
		t.Fatalf("Promote echoapp v2: %v", err)
	}
	cp, err = release.Channel(ctx, store, pub, "echoapp", "canary/x")
	if err != nil {
		t.Fatalf("Channel echoapp: %v", err)
	}
	if cp.Version != "v2" || len(cp.History) == 0 || cp.History[0] != "v1" {
		t.Fatalf("promoted pointer = %s (history %v), want v2 over v1", cp.Version, cp.History)
	}
	if err := release.Rollback(ctx, store, priv, "echoapp", "canary/x"); err != nil {
		t.Fatalf("Rollback echoapp: %v", err)
	}
	cp, err = release.Channel(ctx, store, pub, "echoapp", "canary/x")
	if err != nil {
		t.Fatalf("Channel echoapp after rollback: %v", err)
	}
	if cp.Version != "v1" || len(cp.History) == 0 || cp.History[0] != "v2" {
		t.Fatalf("rolled-back pointer = %s (history %v), want v1 with v2 first in history", cp.Version, cp.History)
	}
}

// TestStatusDryRun exercises the CLI's `carlos status -dry-run <dir>` path.
// RunStatus (cli.go) is three lines of flag parsing around status.DryRun —
// the substance under test is DryRun itself, run the way an operator would
// run it against a scratch directory before ever pointing the binary at a
// real bucket: build a fixture fleet stuffed with needles, publish it, read
// every object back, and fail loudly if anything leaked.
func TestStatusDryRun(t *testing.T) {
	if err := status.DryRun(t.TempDir(), io.Discard); err != nil {
		t.Fatalf("status.DryRun: %v", err)
	}
}
