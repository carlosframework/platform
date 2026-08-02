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
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/domains"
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
	if err := release.Ship(context.Background(), store, release.OpsAccount, m, map[string][]byte{"site.tar.gz": tarball}); err != nil {
		t.Fatalf("Ship site %s: %v", version, err)
	}
}

func e2eShipBinary(t *testing.T, store release.Store, version string, bin []byte) {
	t.Helper()
	m := release.Manifest{
		Schema: 1, App: "echoapp", Version: version, Kind: "binary",
		Artifacts: map[string]release.Artifact{"echoapp": {}},
	}
	if err := release.Ship(context.Background(), store, release.OpsAccount, m, map[string][]byte{"echoapp": bin}); err != nil {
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
	if err := release.Promote(ctx, store, priv, release.OpsAccount, "echoapp", "canary/x", "v1"); err != nil {
		t.Fatalf("Promote echoapp v1: %v", err)
	}
	e2eShipSite(t, store, "v1", map[string]string{"index.html": "site v1", "docs/page.html": "docs v1"})
	e2eShipSite(t, store, "v2", map[string]string{"index.html": "site v2"})
	if err := release.Promote(ctx, store, priv, release.OpsAccount, "site", "canary/x", "v1"); err != nil {
		t.Fatalf("Promote site v1: %v", err)
	}

	// The shipped binary release passes vet (boot check self-skips where the
	// sandbox forbids unix listeners).
	if probs := vet.Check(ctx, store, pub, release.OpsAccount, "echoapp", "v1", true); len(probs) != 0 {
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
	if err := release.Promote(ctx, store, priv, release.OpsAccount, "site", "canary/x", "v2"); err != nil {
		t.Fatalf("Promote site v2: %v", err)
	}
	if code, body := e2eGet(t, srv.URL, "site.local", "/"); code != 200 || body != "site v2" {
		t.Fatalf("after promote, GET site.local / = %d %q, want 200 %q", code, body, "site v2")
	}
	if err := release.Rollback(ctx, store, priv, release.OpsAccount, "site", "canary/x"); err != nil {
		t.Fatalf("Rollback site: %v", err)
	}
	cp, err := release.Channel(ctx, store, pub, release.OpsAccount, "site", "canary/x")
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
	// DisallowUnknownFields turns this decode into a schema check too: a
	// stray top-level key (one Fleet doesn't declare) fails the test instead
	// of silently vanishing into an unused field.
	var decodedFleet status.Fleet
	dec := json.NewDecoder(strings.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&decodedFleet); err != nil {
		t.Fatalf("decode status.local /fleet.json: %v\nbody: %s", err, body)
	}
	if decodedFleet.GeneratedAt.IsZero() {
		t.Errorf("fleet.json generated_at is zero, want the publish tick's timestamp")
	}
	wantLabel := status.Label("e2e-box") // deterministic from the fixture MachineID above
	if len(decodedFleet.Boxes) != 1 || decodedFleet.Boxes[0].Label != wantLabel {
		t.Errorf("fleet.json boxes = %+v, want exactly one box labeled %q", decodedFleet.Boxes, wantLabel)
	}
	// Every route CollectBox saw falls into exactly one of static/resident/
	// hibernating, so instances.total is always the route count — app.local
	// (service), site.local (static), status.local (status): 3 routes, one box.
	wantTotal := len(statusRoutes)
	if got := decodedFleet.Instances["total"]; got == nil || *got != wantTotal {
		t.Errorf("fleet.json instances.total = %v, want %d (one box over %d routes)", got, wantTotal, wantTotal)
	}

	// (5) Domains: one reconcile pass mints the app's platform domain under
	// the account its BUCKET KEYS say it belongs to, and the edge serves it by
	// Host header over the same echo backend — every app is born addressable.
	// echoapp was shipped under ops above, so ops is where it mints; the
	// two-account case is TestMultiAccountEndToEnd.
	acctSqid := release.OpsAccount
	if err := domains.Reconcile(ctx, store, reg, domains.Config{
		AppsDomain: "oncarlos.test",
		EdgeIPs:    []string{"203.0.113.7"},
		Resolve:    func(host string) ([]string, error) { return []string{"203.0.113.7"}, nil },
		Now:        time.Now,
	}); err != nil {
		t.Fatalf("domains.Reconcile: %v", err)
	}
	platformHost := "echoapp." + acctSqid + ".oncarlos.test"
	prt, err := reg.Get(platformHost)
	if err != nil {
		t.Fatalf("get platform route: %v", err)
	}
	if prt == nil {
		t.Fatalf("reconcile minted no platform route %s", platformHost)
	}
	if !prt.Platform || prt.Addr != backendAddr || prt.Account != acctSqid {
		t.Fatalf("platform route = %+v, want platform-flagged, echo upstream, account %s", prt, acctSqid)
	}
	if prt.DNSStatus != "pointing" {
		t.Fatalf("platform route dns_status = %q, want pointing (fake resolver says edge)", prt.DNSStatus)
	}
	// In production the fingerprint watcher reloads the edge; here the test
	// plays the watcher.
	if err := e.Reload(); err != nil {
		t.Fatalf("edge.Reload after reconcile: %v", err)
	}
	if code, body := e2eGet(t, srv.URL, platformHost, "/"); code != 200 || !strings.Contains(body, "BUILD=v1") {
		t.Fatalf("GET %s / = %d %q, want 200 containing BUILD=v1 (the platform domain serves the app)", platformHost, code, body)
	}

	// Binary channel pointer flow: ship v2 (same bytes — a rebuild), promote,
	// then roll back; the pointer must return to v1 with v2 as the rollback
	// target. (Applying the pointer on a box is host/agent territory.)
	e2eShipBinary(t, store, "v2", binBytes)
	if err := release.Promote(ctx, store, priv, release.OpsAccount, "echoapp", "canary/x", "v2"); err != nil {
		t.Fatalf("Promote echoapp v2: %v", err)
	}
	cp, err = release.Channel(ctx, store, pub, release.OpsAccount, "echoapp", "canary/x")
	if err != nil {
		t.Fatalf("Channel echoapp: %v", err)
	}
	if cp.Version != "v2" || len(cp.History) == 0 || cp.History[0] != "v1" {
		t.Fatalf("promoted pointer = %s (history %v), want v2 over v1", cp.Version, cp.History)
	}
	if err := release.Rollback(ctx, store, priv, release.OpsAccount, "echoapp", "canary/x"); err != nil {
		t.Fatalf("Rollback echoapp: %v", err)
	}
	cp, err = release.Channel(ctx, store, pub, release.OpsAccount, "echoapp", "canary/x")
	if err != nil {
		t.Fatalf("Channel echoapp after rollback: %v", err)
	}
	if cp.Version != "v1" || len(cp.History) == 0 || cp.History[0] != "v2" {
		t.Fatalf("rolled-back pointer = %s (history %v), want v1 with v2 first in history", cp.Version, cp.History)
	}
}

// TestStatusCLI exercises the actual `carlos status` command line, not just
// the function underneath it: builds the real carlos binary the same way
// this file already builds testdata/echoapp, then runs it as a subprocess
// exactly the way an operator would from a shell.
//
//   - `carlos status -dry-run <dir>` must exit 0 and its stdout must carry
//     DryRun's "dry-run: no leaks" attestation — proving cli.go's RunStatus
//     is wired to internal/status.DryRun correctly. DryRun's own substance
//     (the fixture-needle leak scan) is already exercised directly by
//     TestDryRunSelfChecks in internal/status/status_test.go; duplicating
//     that here would just be the same assertion via a slower path, so this
//     test's job is only the wrapper's wiring and exit code.
//   - a bare `carlos status` (no -dry-run) must exit non-zero — RunStatus's
//     own input validation, not the pipeline it wraps.
func TestStatusCLI(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not found; skipping status CLI test")
	}
	tmp := t.TempDir()
	carlosBin := filepath.Join(tmp, "carlos")
	build := exec.Command(goBin, "build", "-o", carlosBin, ".")
	build.Env = os.Environ()
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build carlos: %v\n%s", err, out)
	}

	dryRunDir := filepath.Join(tmp, "dryrun")
	if err := os.MkdirAll(dryRunDir, 0o755); err != nil {
		t.Fatalf("mkdir dry-run dir: %v", err)
	}
	out, err := exec.Command(carlosBin, "status", "-dry-run", dryRunDir).CombinedOutput()
	if err != nil {
		t.Fatalf("carlos status -dry-run %s: %v\n%s", dryRunDir, err, out)
	}
	if !strings.Contains(string(out), "dry-run: no leaks") {
		t.Errorf("carlos status -dry-run output = %q, want it to contain %q", out, "dry-run: no leaks")
	}

	if err := exec.Command(carlosBin, "status").Run(); err == nil {
		t.Error("carlos status with no -dry-run flag: want a non-zero exit, got 0")
	}
}

// e2eSiteTar packs a one-file site into the tarball a static release ships.
func e2eSiteTar(t *testing.T, body string) []byte {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	tarball, err := edge.PackDir(dir)
	if err != nil {
		t.Fatalf("PackDir: %v", err)
	}
	return tarball
}

// TestMultiAccountEndToEnd is the whole point of the feature, end to end: two
// accounts, an app of the SAME NAME in each, different builds, and the edge
// serving each account's own bytes on its own host. Plus the migration seam:
// a third app whose objects are still at the legacy, account-less keys serves
// through the read-fallback, unchanged.
func TestMultiAccountEndToEnd(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	store := release.NewDirStore(filepath.Join(tmp, "store"))
	seed, pubB64, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, err := release.ParseSigningKey(seed, "e2e")
	if err != nil {
		t.Fatal(err)
	}
	pub, err := release.ParsePublicKey(pubB64, "e2e")
	if err != nil {
		t.Fatal(err)
	}

	// Two accounts, in the shape minting leaves behind: an id, its frozen
	// sqid, and a bucket manifest the agent materializes from. The ids are
	// hand-picked (and deliberately large) rather than minted here — this test
	// is about the agent reading manifests, and a fixture that depended on the
	// allocator would move every time the allocator did.
	reg, err := registry.Open(filepath.Join(tmp, "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	accounts := map[string]string{} // name -> sqid
	for name, id := range map[string]int64{"Kass": 793481920157, "Woodstar": 481920157793} {
		sqid := domains.Sqid(id)
		accounts[name] = sqid
		body := fmt.Sprintf(`{"id":%d,"sqid":%q,"name":%q,"created_at":"2026-08-02T09:00:00Z"}`, id, sqid, name)
		if _, err := store.Put(ctx, "accounts/"+sqid+"/account.json", []byte(body), ""); err != nil {
			t.Fatal(err)
		}
	}
	if accounts["Kass"] == accounts["Woodstar"] {
		t.Fatal("fixture accounts collided")
	}

	// The same app name in both, shipped with different content.
	for name, content := range map[string]string{"Kass": "kass blog", "Woodstar": "woodstar blog"} {
		acct := accounts[name]
		m := release.Manifest{Schema: 1, App: "blog", Version: "v1", Kind: "static",
			Artifacts: map[string]release.Artifact{"site.tar.gz": {}}}
		if err := release.Ship(ctx, store, acct, m, map[string][]byte{"site.tar.gz": e2eSiteTar(t, content)}); err != nil {
			t.Fatalf("Ship blog for %s: %v", name, err)
		}
		if err := release.Promote(ctx, store, priv, acct, "blog", "stable", "v1"); err != nil {
			t.Fatalf("Promote blog for %s: %v", name, err)
		}
	}
	// And a legacy app: objects at the account-less keys, exactly as an
	// unmigrated deployment's bucket has them.
	legacyTar := e2eSiteTar(t, "legacy site")
	legacyManifest := release.Manifest{Schema: 1, App: "oldsite", Version: "v1", Kind: "static",
		Artifacts: map[string]release.Artifact{"site.tar.gz": {
			File: "site.tar.gz", SHA256: fmt.Sprintf("%x", sha256.Sum256(legacyTar)), Size: int64(len(legacyTar))}}}
	raw, err := json.MarshalIndent(legacyManifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(ctx, release.LegacyArtifactKey("oldsite", "v1", "site.tar.gz"), legacyTar, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(ctx, release.LegacyManifestKey("oldsite", "v1"), raw, ""); err != nil {
		t.Fatal(err)
	}
	if err := release.Promote(ctx, store, priv, release.OpsAccount, "oldsite", "stable", "v1"); err != nil {
		t.Fatal(err)
	}

	for _, rt := range []registry.Route{
		{Host: "blog.kass.test", Kind: "static", App: "blog", Account: accounts["Kass"], Channel: "stable", Status: "ready"},
		{Host: "blog.woodstar.test", Kind: "static", App: "blog", Account: accounts["Woodstar"], Channel: "stable", Status: "ready"},
		{Host: "old.test", Kind: "static", App: "oldsite", Channel: "stable", Status: "ready"},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}

	e, err := edge.New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	e.EnableStatic(store, pub, filepath.Join(tmp, "static-cache"))
	e.SetStaticRecheck(0)
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(e)
	defer srv.Close()

	for host, want := range map[string]string{
		"blog.kass.test":     "kass blog",
		"blog.woodstar.test": "woodstar blog",
		"old.test":           "legacy site", // served through the read-fallback
	} {
		if code, body := e2eGet(t, srv.URL, host, "/"); code != 200 || body != want {
			t.Errorf("GET %s / = %d %q, want 200 %q", host, code, body, want)
		}
	}

	// One reconcile pass: accounts materialize with the bucket's ids, and each
	// app mints its platform domain under the account its KEY PATHS say it
	// belongs to — the legacy one under ops.
	if err := domains.Reconcile(ctx, store, reg, domains.Config{AppsDomain: "oncarlos.test"}); err != nil {
		t.Fatal(err)
	}
	for name, sqid := range accounts {
		id, got, _ := reg.AccountBySqid(sqid)
		if id == 0 || got != name {
			t.Errorf("account %s materialized as id=%d name=%q", sqid, id, got)
		}
	}
	if err := e.Reload(); err != nil {
		t.Fatal(err)
	}
	for host, want := range map[string]string{
		"blog." + accounts["Kass"] + ".oncarlos.test":     "kass blog",
		"blog." + accounts["Woodstar"] + ".oncarlos.test": "woodstar blog",
		"oldsite.bab.oncarlos.test":                       "legacy site",
	} {
		if code, body := e2eGet(t, srv.URL, host, "/"); code != 200 || body != want {
			t.Errorf("GET %s / = %d %q, want 200 %q — the platform domain must serve its own account's build",
				host, code, body, want)
		}
	}
}

// TestAccountsCLI drives the `carlos accounts` verbs as an operator would:
// create mints identity, list shows it, and migrate moves an app's objects to
// the account-qualified prefix WITHOUT ever deleting the legacy ones —
// deletion is a separate operator step behind the verification gate.
func TestAccountsCLI(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not found")
	}
	tmp := t.TempDir()
	carlosBin := filepath.Join(tmp, "carlos")
	build := exec.Command(goBin, "build", "-o", carlosBin, ".")
	build.Env = os.Environ()
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build carlos: %v\n%s", err, out)
	}
	storeDir := filepath.Join(tmp, "store")
	regPath := filepath.Join(tmp, "registry.db")
	env := append(os.Environ(), "CARLOS_DEPLOYMENT_DIR="+storeDir)
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(carlosBin, args...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("carlos %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return string(out)
	}

	// An app in the legacy, account-less shape — what every existing
	// deployment's bucket looks like before the migration.
	store := release.NewDirStore(storeDir)
	ctx := context.Background()
	for _, key := range []string{
		"apps/demo/releases/v1/manifest.json",
		"apps/demo/releases/v1/demo",
		"apps/demo/channels/stable.json",
	} {
		if _, err := store.Put(ctx, key, []byte("body of "+key), ""); err != nil {
			t.Fatal(err)
		}
	}
	reg, err := registry.Open(regPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Route{Host: "demo.example.com", Kind: "instance",
		App: "demo", Status: "ready", Addr: "127.0.0.1:9000"}); err != nil {
		t.Fatal(err)
	}
	reg.Close()

	// FOUND IN PRODUCTION: create used to record an owner NOWHERE, so the
	// accounts kass and keymail were migrated into had no members — and
	// membership is authorization, so the operator could not open either one in
	// the console. -owner is required, and its absence has to name the flag
	// rather than print a shrug.
	failed := exec.Command(carlosBin, "accounts", "create", "-registry", regPath, "-name", "Kass")
	failed.Env = env
	refusal, err := failed.CombinedOutput()
	if err == nil {
		t.Fatalf("accounts create with no -owner succeeded — that is the ownerless account bug:\n%s", refusal)
	}
	if !strings.Contains(string(refusal), "-owner") {
		t.Errorf("refusal does not name the flag to pass:\n%s", refusal)
	}
	// And it refused BEFORE minting: a rejected create must not burn an id or
	// leave a half-made account in the bucket.
	if keys, err := store.List(ctx, "accounts/"); err != nil || len(keys) != 0 {
		t.Errorf("refused create left %v in the bucket", keys)
	}
	// A typo'd address is refused with the same rule the console's sign-in form
	// uses — an owner keymail could never authenticate is a door that does not
	// open either.
	failed = exec.Command(carlosBin, "accounts", "create", "-registry", regPath, "-name", "Kass", "-owner", "paul")
	failed.Env = env
	if refusal, err := failed.CombinedOutput(); err == nil {
		t.Errorf("accounts create accepted the non-address owner %q:\n%s", "paul", refusal)
	}

	// create: a minted id, its frozen sqid printed for the operator to use.
	out := run("accounts", "create", "-registry", regPath, "-name", "Kass", "-owner", "Paul@Keymail.dev")
	m := regexp.MustCompile(`(?m)^\s*sqid:\s*(\S+)`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("accounts create printed no sqid:\n%s", out)
	}
	sqid := m[1]
	if !regexp.MustCompile(`^[a-z]{3,16}$`).MatchString(sqid) {
		t.Fatalf("created sqid = %q, want the frozen encoder's alphabet", sqid)
	}
	// The manifest is in the bucket — that is where identity lives, and now
	// where the OWNER lives too: the console materializes it into an owner
	// membership, so the carlos binary never has to open console state.
	body, _, err := store.Get(ctx, "accounts/"+sqid+"/account.json")
	if err != nil {
		t.Fatalf("create wrote no account manifest: %v", err)
	}
	var manifest domains.AccountManifest
	if err := json.Unmarshal(body, &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.Owner != "paul@keymail.dev" {
		t.Errorf("manifest owner = %q, want the normalized address — the console's memberships "+
			"key is literal text, so a mixed-case owner is an owner who cannot sign in", manifest.Owner)
	}
	// The operator has to be able to see, from the output alone, that the
	// account is reachable and by whom.
	if !strings.Contains(out, "paul@keymail.dev") {
		t.Errorf("create does not say who owns the account:\n%s", out)
	}

	if out := run("accounts", "list", "-registry", regPath); !strings.Contains(out, sqid) ||
		!strings.Contains(out, "Kass") || !strings.Contains(out, "ops") {
		t.Fatalf("accounts list = %q, want ops and the new account", out)
	}

	// migrate -dry-run: says what it would do, touches nothing.
	before, err := store.List(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	out = run("accounts", "migrate", "-registry", regPath, "-app", "demo", "-to", sqid, "-dry-run")
	if !strings.Contains(out, "apps/demo/channels/stable.json") ||
		!strings.Contains(out, "apps/"+sqid+"/demo/channels/stable.json") {
		t.Fatalf("dry run did not report the plan:\n%s", out)
	}
	// The move is not finished until the console's own app→account row moves,
	// and this binary deliberately will not reach into the console's DB to do
	// it — so it must tell the operator the exact command that does.
	wantFollowUp := "console migrate-app -app demo -to " + sqid
	if !strings.Contains(out, wantFollowUp) {
		t.Fatalf("dry run does not name the console follow-up %q:\n%s", wantFollowUp, out)
	}
	after, err := store.List(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("dry run changed the store:\n%v\n%v", before, after)
	}

	// migrate for real: the qualified objects exist AND the legacy ones are
	// still there — nothing in this plan deletes a legacy object.
	if out := run("accounts", "migrate", "-registry", regPath, "-app", "demo", "-to", sqid); !strings.Contains(out, wantFollowUp) {
		t.Fatalf("migrate does not name the console follow-up %q:\n%s", wantFollowUp, out)
	}
	for _, key := range []string{
		"apps/" + sqid + "/demo/releases/v1/manifest.json",
		"apps/" + sqid + "/demo/releases/v1/demo",
		"apps/" + sqid + "/demo/channels/stable.json",
	} {
		body, _, err := store.Get(ctx, key)
		if err != nil {
			t.Errorf("migrated object missing: %s: %v", key, err)
			continue
		}
		legacy := "apps/demo/" + strings.TrimPrefix(key, "apps/"+sqid+"/demo/")
		want, _, err := store.Get(ctx, legacy)
		if err != nil {
			t.Errorf("migrate deleted the legacy object %s: %v", legacy, err)
			continue
		}
		if string(body) != string(want) {
			t.Errorf("%s = %q, want the legacy bytes %q", key, body, want)
		}
	}
	// The route's account moved with it, so adopt builds the new keys.
	reg2, err := registry.Open(regPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reg2.Close()
	rt, err := reg2.Get("demo.example.com")
	if err != nil || rt == nil || rt.Account != sqid {
		t.Fatalf("route account = %+v %v, want %s", rt, err, sqid)
	}

	// Re-running is idempotent: identical bytes at an immutable path are a
	// no-op, not a refusal.
	run("accounts", "migrate", "-registry", regPath, "-app", "demo", "-to", sqid)
}

// TestAccountsMigrateTakesTheLiveObjects is the production-rollback trap.
//
// The moment this binary is adopted, every ship/promote writes to
// apps/bab/<app>/… and every read resolves qualified-first — so the LEGACY
// pointer goes stale the first time anyone deploys. A migrate that blindly
// copied from the legacy prefix would move a stale pointer into the new
// account, miss every post-adopt release, and the next agent tick would
// silently downgrade the app to a pre-adopt build before any human looked at
// it.
//
// So: with objects at BOTH prefixes, the verb must resolve them the way the
// RUNTIME does (qualified wins per key), say that it saw both, and verify
// afterwards that what the destination now serves is what the source served.
func TestAccountsMigrateTakesTheLiveObjects(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not found")
	}
	tmp := t.TempDir()
	carlosBin := filepath.Join(tmp, "carlos")
	build := exec.Command(goBin, "build", "-o", carlosBin, ".")
	build.Env = os.Environ()
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build carlos: %v\n%s", err, out)
	}
	storeDir := filepath.Join(tmp, "store")
	regPath := filepath.Join(tmp, "registry.db")
	store := release.NewDirStore(storeDir)
	ctx := context.Background()

	seed, pubB64, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, err := release.ParseSigningKey(seed, "e2e")
	if err != nil {
		t.Fatal(err)
	}
	pub, err := release.ParsePublicKey(pubB64, "e2e")
	if err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(),
		"CARLOS_DEPLOYMENT_DIR="+storeDir,
		"CARLOS_RELEASE_PUBKEY="+pubB64)
	run := func(args ...string) (string, error) {
		t.Helper()
		cmd := exec.Command(carlosBin, args...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	// The pre-adopt world: v1 shipped and promoted, its objects living at the
	// legacy account-less keys. (Built by promoting under ops and copying the
	// bytes down — a pointer's signature covers app/channel/version, not the
	// key path, so those ARE valid legacy objects, signed by the same key a
	// real deployment used.)
	m1 := release.Manifest{Schema: 1, App: "demo", Version: "v1", Kind: "binary",
		Artifacts: map[string]release.Artifact{"linux-amd64": {File: "demo"}}}
	if err := release.Ship(ctx, store, release.OpsAccount, m1, map[string][]byte{"linux-amd64": []byte("v1 bytes")}); err != nil {
		t.Fatal(err)
	}
	if err := release.Promote(ctx, store, priv, release.OpsAccount, "demo", "stable", "v1"); err != nil {
		t.Fatal(err)
	}
	qualified, err := store.List(ctx, release.AppPrefix(release.OpsAccount, "demo"))
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range qualified {
		body, _, err := store.Get(ctx, k)
		if err != nil {
			t.Fatal(err)
		}
		legacy := release.LegacyAppPrefix("demo") + strings.TrimPrefix(k, release.AppPrefix(release.OpsAccount, "demo"))
		if _, err := store.Put(ctx, legacy, body, ""); err != nil {
			t.Fatal(err)
		}
	}

	// Then the deployment adopts this binary and someone ships again: v2 lands
	// ONLY at the qualified keys, and stable now points at it there. The
	// legacy pointer still says v1 — stale, and invisible to every reader.
	m2 := release.Manifest{Schema: 1, App: "demo", Version: "v2", Kind: "binary",
		Artifacts: map[string]release.Artifact{"linux-amd64": {File: "demo"}}}
	if err := release.Ship(ctx, store, release.OpsAccount, m2, map[string][]byte{"linux-amd64": []byte("v2 bytes")}); err != nil {
		t.Fatal(err)
	}
	if err := release.Promote(ctx, store, priv, release.OpsAccount, "demo", "stable", "v2"); err != nil {
		t.Fatal(err)
	}
	// Sanity: this is genuinely the trap — the two prefixes disagree.
	if p, err := release.Channel(ctx, store, pub, release.OpsAccount, "demo", "stable"); err != nil || p.Version != "v2" {
		t.Fatalf("fixture: runtime resolves %+v %v, want v2", p, err)
	}
	legacyRaw, _, err := store.Get(ctx, release.LegacyChannelKey("demo", "stable"))
	if err != nil {
		t.Fatal(err)
	}
	if string(legacyRaw) == "" {
		t.Fatal("fixture: no legacy pointer")
	}

	reg, err := registry.Open(regPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Route{Host: "demo.example.com", Kind: "instance",
		App: "demo", Status: "ready", Addr: "127.0.0.1:9000"}); err != nil {
		t.Fatal(err)
	}
	reg.Close()

	out, err := run("accounts", "create", "-registry", regPath, "-name", "Kass", "-owner", "paul@keymail.dev")
	if err != nil {
		t.Fatalf("accounts create: %v\n%s", err, out)
	}
	sqid := regexp.MustCompile(`(?m)^\s*sqid:\s*(\S+)`).FindStringSubmatch(out)[1]

	// The verb must SAY it saw both prefixes — an operator staring at a
	// half-migrated bucket needs to know that is what they are looking at.
	out, err = run("accounts", "migrate", "-registry", regPath, "-app", "demo", "-to", sqid, "-dry-run")
	if err != nil {
		t.Fatalf("dry run: %v\n%s", err, out)
	}
	if !strings.Contains(out, release.AppPrefix(release.OpsAccount, "demo")) ||
		!strings.Contains(out, release.LegacyAppPrefix("demo")) {
		t.Errorf("dry run does not mention both source prefixes:\n%s", out)
	}

	out, err = run("accounts", "migrate", "-registry", regPath, "-app", "demo", "-to", sqid)
	if err != nil {
		t.Fatalf("migrate: %v\n%s", err, out)
	}
	// THE assertion: the destination serves what the runtime served, not the
	// stale legacy pointer.
	got, err := release.Channel(ctx, store, pub, sqid, "demo", "stable")
	if err != nil {
		t.Fatalf("resolve the migrated channel: %v", err)
	}
	if got.Version != "v2" {
		t.Fatalf("migrated pointer = %s, want v2 — the verb copied the STALE legacy pointer, "+
			"which would downgrade the app on the next agent tick", got.Version)
	}
	// Both versions' release objects came across, so a rollback target still
	// resolves after the move.
	for _, ver := range []string{"v1", "v2"} {
		if _, err := release.GetManifest(ctx, store, sqid, "demo", ver); err != nil {
			t.Errorf("manifest %s missing after the move: %v", ver, err)
		}
	}
	// And nothing was deleted.
	if _, _, err := store.Get(ctx, release.LegacyChannelKey("demo", "stable")); err != nil {
		t.Errorf("migrate deleted a legacy object: %v", err)
	}
}

// A destination channel pointer that disagrees with the source must CONVERGE,
// not strand the operator. Channel pointers are the one mutable thing in the
// bucket — they move on every promote — so a stale or half-written one at the
// destination is this migration's own leftover, not foreign data, and the
// verb's job is to make the destination serve what the source serves.
//
// The alternative shape (refuse, and tell the operator to re-run) was a dead
// end: the re-run would hit the create-only copy and die at "already exists
// with different content", so the instruction forbade the only exit.
func TestAccountsMigrateConvergesADivergedPointer(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not found")
	}
	tmp := t.TempDir()
	carlosBin := filepath.Join(tmp, "carlos")
	build := exec.Command(goBin, "build", "-o", carlosBin, ".")
	build.Env = os.Environ()
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build carlos: %v\n%s", err, out)
	}
	storeDir := filepath.Join(tmp, "store")
	regPath := filepath.Join(tmp, "registry.db")
	store := release.NewDirStore(storeDir)
	ctx := context.Background()

	seed, pubB64, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, err := release.ParseSigningKey(seed, "e2e")
	if err != nil {
		t.Fatal(err)
	}
	pub, err := release.ParsePublicKey(pubB64, "e2e")
	if err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(),
		"CARLOS_DEPLOYMENT_DIR="+storeDir,
		"CARLOS_RELEASE_PUBKEY="+pubB64)
	run := func(args ...string) (string, error) {
		t.Helper()
		cmd := exec.Command(carlosBin, args...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	for _, ver := range []string{"v1", "v2"} {
		m := release.Manifest{Schema: 1, App: "demo", Version: ver, Kind: "binary",
			Artifacts: map[string]release.Artifact{"linux-amd64": {File: "demo"}}}
		if err := release.Ship(ctx, store, release.OpsAccount, m, map[string][]byte{"linux-amd64": []byte(ver + " bytes")}); err != nil {
			t.Fatal(err)
		}
	}
	if err := release.Promote(ctx, store, priv, release.OpsAccount, "demo", "stable", "v2"); err != nil {
		t.Fatal(err)
	}
	reg, err := registry.Open(regPath)
	if err != nil {
		t.Fatal(err)
	}
	reg.Close()

	out, err := run("accounts", "create", "-registry", regPath, "-name", "Kass", "-owner", "paul@keymail.dev")
	if err != nil {
		t.Fatalf("accounts create: %v\n%s", err, out)
	}
	sqid := regexp.MustCompile(`(?m)^\s*sqid:\s*(\S+)`).FindStringSubmatch(out)[1]

	// A half-finished earlier attempt: the destination already holds this
	// app's releases AND a pointer at the OLD version. (Copied the way the
	// verb copies — same bytes, so only the POINTER diverges.)
	srcKeys, err := store.List(ctx, release.AppPrefix(release.OpsAccount, "demo"))
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range srcKeys {
		if strings.Contains(k, "/channels/") {
			continue
		}
		body, _, err := store.Get(ctx, k)
		if err != nil {
			t.Fatal(err)
		}
		dstKey := release.AppPrefix(sqid, "demo") + strings.TrimPrefix(k, release.AppPrefix(release.OpsAccount, "demo"))
		if _, err := store.Put(ctx, dstKey, body, ""); err != nil {
			t.Fatal(err)
		}
	}
	if err := release.Promote(ctx, store, priv, sqid, "demo", "stable", "v1"); err != nil {
		t.Fatal(err)
	}
	if p, _ := release.Channel(ctx, store, pub, sqid, "demo", "stable"); p == nil || p.Version != "v1" {
		t.Fatalf("fixture: destination pointer is %+v, want v1", p)
	}

	out, err = run("accounts", "migrate", "-registry", regPath, "-app", "demo", "-to", sqid)
	if err != nil {
		t.Fatalf("migrate over a diverged destination pointer must converge, not strand:\n%s", out)
	}
	got, err := release.Channel(ctx, store, pub, sqid, "demo", "stable")
	if err != nil {
		t.Fatalf("resolve the migrated channel: %v", err)
	}
	if got.Version != "v2" {
		t.Fatalf("destination serves %s, want v2 — the migration did not converge the pointer", got.Version)
	}
	if !strings.Contains(out, "stable") {
		t.Errorf("the verb overwrote a pointer without saying so:\n%s", out)
	}
	// And it is re-runnable: that was the whole point.
	if out, err := run("accounts", "migrate", "-registry", regPath, "-app", "demo", "-to", sqid); err != nil {
		t.Fatalf("a second run must be a no-op:\n%s", out)
	}
}

// TestAddUnitBackingRequiresDBForHibernate pins the I1 fix's operator-facing
// half: `carlos add -backing unit -hibernate` with no -db must refuse,
// because ops.FleetDBs (the box-wide litestream unit) has no way to
// discover a unit tenant's database path other than that flag, and a
// hibernating unit tenant left unreplicated is a genuine data-loss risk the
// moment systemd stops it for idleness. A non-hibernating unit route stays
// unenforced (still the operator's call), and -db always persists onto the
// route when given.
func TestAddUnitBackingRequiresDBForHibernate(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not found")
	}
	tmp := t.TempDir()
	carlosBin := filepath.Join(tmp, "carlos")
	build := exec.Command(goBin, "build", "-o", carlosBin, ".")
	build.Env = os.Environ()
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build carlos: %v\n%s", out, err)
	}

	regPath := filepath.Join(tmp, "registry.db")

	// No -db: refused, non-zero exit, no row written.
	out, err := exec.Command(carlosBin, "add", "-registry", regPath, "-app", "kass",
		"-backing", "unit", "-hibernate", "no-db.example.com").CombinedOutput()
	if err == nil {
		t.Fatalf("add -backing unit -hibernate with no -db: want non-zero exit, got 0\n%s", out)
	}
	if !strings.Contains(string(out), "-db") {
		t.Errorf("add refusal output = %q, want it to mention -db", out)
	}

	// With -db: succeeds, and the route's DBPath is exactly what was given
	// (ops.FleetDBs reads this verbatim — no default synthesized here).
	dbPath := filepath.Join(tmp, "unit-state", "app.db")
	out, err = exec.Command(carlosBin, "add", "-registry", regPath, "-app", "kass",
		"-backing", "unit", "-hibernate", "-db", dbPath, "with-db.example.com").CombinedOutput()
	if err != nil {
		t.Fatalf("add -backing unit -hibernate -db %s: %v\n%s", dbPath, err, out)
	}

	reg, err := registry.Open(regPath)
	if err != nil {
		t.Fatalf("open registry: %v", err)
	}
	routes, err := reg.List()
	if err != nil {
		t.Fatalf("list routes: %v", err)
	}
	var found bool
	for _, rt := range routes {
		if rt.Host != "with-db.example.com" {
			continue
		}
		found = true
		if rt.DBPath != dbPath {
			t.Errorf("with-db.example.com DBPath = %q, want %q", rt.DBPath, dbPath)
		}
		if rt.Backing != registry.BackingUnit {
			t.Errorf("with-db.example.com Backing = %q, want %q", rt.Backing, registry.BackingUnit)
		}
	}
	if !found {
		t.Fatal("with-db.example.com route missing after a successful add")
	}
	// The refused add must not have left a partial row behind.
	for _, rt := range routes {
		if rt.Host == "no-db.example.com" {
			t.Fatal("refused add left a route behind")
		}
	}
}

// An app still on the pre-accounts keys can be moved INTO ops. Until `-from
// legacy` existed there was no way to say it: a bare move into ops is refused
// (ops is also the default source, and the verb will not guess a direction),
// and -from only took a sqid, which the account-less key space does not have.
// That left every ops app stranded on legacy keys and made the read-fallback
// impossible to retire.
func TestAccountsMigrateLegacyIntoOps(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not found")
	}
	tmp := t.TempDir()
	carlosBin := filepath.Join(tmp, "carlos")
	build := exec.Command(goBin, "build", "-o", carlosBin, ".")
	build.Env = os.Environ()
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build carlos: %v\n%s", err, out)
	}
	storeDir := filepath.Join(tmp, "store")
	regPath := filepath.Join(tmp, "registry.db")
	store := release.NewDirStore(storeDir)
	ctx := context.Background()

	seed, pubB64, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, err := release.ParseSigningKey(seed, "e2e")
	if err != nil {
		t.Fatal(err)
	}
	pub, err := release.ParsePublicKey(pubB64, "e2e")
	if err != nil {
		t.Fatal(err)
	}
	env := append(os.Environ(),
		"CARLOS_DEPLOYMENT_DIR="+storeDir,
		"CARLOS_RELEASE_PUBKEY="+pubB64)
	run := func(args ...string) (string, error) {
		t.Helper()
		cmd := exec.Command(carlosBin, args...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	// A purely legacy app: the deployment store holds oldapp ONLY at the
	// account-less keys, which is the shape every deployment predating accounts
	// is in. Built in a scratch store and copied down, because a pointer's
	// signature covers app/channel/version rather than the key path — so these
	// are genuine legacy objects, signed by the same key a real deployment used.
	scratch := release.NewDirStore(filepath.Join(tmp, "scratch"))
	m := release.Manifest{Schema: 1, App: "oldapp", Version: "v1", Kind: "binary",
		Artifacts: map[string]release.Artifact{"linux-amd64": {File: "oldapp"}}}
	if err := release.Ship(ctx, scratch, release.OpsAccount, m, map[string][]byte{"linux-amd64": []byte("v1 bytes")}); err != nil {
		t.Fatal(err)
	}
	if err := release.Promote(ctx, scratch, priv, release.OpsAccount, "oldapp", "stable", "v1"); err != nil {
		t.Fatal(err)
	}
	qualified, err := scratch.List(ctx, release.AppPrefix(release.OpsAccount, "oldapp"))
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range qualified {
		body, _, err := scratch.Get(ctx, k)
		if err != nil {
			t.Fatal(err)
		}
		legacy := release.LegacyAppPrefix("oldapp") + strings.TrimPrefix(k, release.AppPrefix(release.OpsAccount, "oldapp"))
		if _, err := store.Put(ctx, legacy, body, ""); err != nil {
			t.Fatal(err)
		}
	}
	// Sanity, and the reason this test asserts on KEYS rather than on what
	// resolves: ops already "serves" oldapp through the read-fallback, so
	// release.Channel would answer v1 whether or not anything migrated. The
	// migration's job is to put the objects at the qualified keys so the
	// fallback can eventually be retired — that is the thing to assert.
	opsKey := release.ChannelKey(release.OpsAccount, "oldapp", "stable")
	if _, _, err := store.Get(ctx, opsKey); err == nil {
		t.Fatal("fixture: the qualified key already exists — the migration would prove nothing")
	}

	// A bare move into ops is still refused — the ambiguity guard stays — and
	// the refusal now NAMES the way out.
	out, err := run("accounts", "migrate", "-registry", regPath, "-app", "oldapp", "-to", release.OpsAccount)
	if err == nil {
		t.Fatalf("a bare move into ops was accepted:\n%s", out)
	}
	if !strings.Contains(out, "-from legacy") {
		t.Errorf("the refusal does not name the fix:\n%s", out)
	}

	// Naming the legacy source works, and the destination then serves what the
	// source served.
	out, err = run("accounts", "migrate", "-registry", regPath, "-app", "oldapp",
		"-from", release.LegacySource, "-to", release.OpsAccount)
	if err != nil {
		t.Fatalf("legacy -> ops migration: %v\n%s", err, out)
	}
	if _, _, err := store.Get(ctx, opsKey); err != nil {
		t.Fatalf("the qualified pointer %s does not exist after the migration: %v\n%s", opsKey, err, out)
	}
	p, err := release.Channel(ctx, store, pub, release.OpsAccount, "oldapp", "stable")
	if err != nil {
		t.Fatalf("ops does not serve oldapp after the migration: %v\n%s", err, out)
	}
	if p.Version != "v1" {
		t.Errorf("ops serves %s, want v1", p.Version)
	}
	// The whole app moved, not just the pointer: the manifest and every
	// artifact must be at qualified keys too, or retiring the fallback would
	// take the app down.
	moved, err := store.List(ctx, release.AppPrefix(release.OpsAccount, "oldapp"))
	if err != nil {
		t.Fatal(err)
	}
	if len(moved) != len(qualified) {
		t.Errorf("migrated %d objects, want all %d", len(moved), len(qualified))
	}

	// "legacy" is a source, never a destination: the point of the verb is to
	// empty that key space, not to fill it.
	if out, err := run("accounts", "migrate", "-registry", regPath, "-app", "oldapp",
		"-to", release.LegacySource); err == nil {
		t.Fatalf("migrating INTO legacy was accepted:\n%s", out)
	}
}

func TestEnvCLI(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not found")
	}
	tmp := t.TempDir()
	carlosBin := filepath.Join(tmp, "carlos")
	build := exec.Command(goBin, "build", "-o", carlosBin, ".")
	build.Env = os.Environ()
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build carlos: %v\n%s", err, out)
	}
	storeDir := filepath.Join(tmp, "store")
	regPath := filepath.Join(tmp, "registry.db")
	env := append(os.Environ(), "CARLOS_DEPLOYMENT_DIR="+storeDir)
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(carlosBin, args...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("carlos %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return string(out)
	}

	run("env", "set", "-registry", regPath, "-account", "bab", "-app", "keymail", "LOG_LEVEL=debug", "FEATURE_X=on")
	out := run("env", "list", "-registry", regPath, "-account", "bab", "-app", "keymail")
	for _, want := range []string{`(?m)^LOG_LEVEL\s+debug$`, `(?m)^FEATURE_X\s+on$`} {
		if !regexp.MustCompile(want).MatchString(out) {
			t.Fatalf("env list = %q, want a line matching %s", out, want)
		}
	}

	run("env", "unset", "-registry", regPath, "-account", "bab", "-app", "keymail", "FEATURE_X")
	out = run("env", "list", "-registry", regPath, "-account", "bab", "-app", "keymail")
	if strings.Contains(out, "FEATURE_X") {
		t.Fatalf("env list = %q, still shows unset FEATURE_X", out)
	}
	if !regexp.MustCompile(`(?m)^LOG_LEVEL\s+debug$`).MatchString(out) {
		t.Fatalf("env list = %q, lost LOG_LEVEL after an unrelated unset", out)
	}

	// The manifest lands at the account-scoped key, matching every other
	// app key internal/release writes.
	store := release.NewDirStore(storeDir)
	if _, _, err := store.Get(context.Background(), "apps/bab/keymail/config.json"); err != nil {
		t.Fatalf("config manifest not at the account-scoped key: %v", err)
	}
}

func TestSecretsCLI(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go toolchain not found")
	}
	tmp := t.TempDir()
	carlosBin := filepath.Join(tmp, "carlos")
	build := exec.Command(goBin, "build", "-o", carlosBin, ".")
	build.Env = os.Environ()
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build carlos: %v\n%s", err, out)
	}
	storeDir := filepath.Join(tmp, "store")
	regPath := filepath.Join(tmp, "registry.db")
	baseEnv := os.Environ()
	run := func(env []string, args ...string) string {
		t.Helper()
		cmd := exec.Command(carlosBin, args...)
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("carlos %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		return string(out)
	}
	storeEnv := append(append([]string{}, baseEnv...), "CARLOS_DEPLOYMENT_DIR="+storeDir)

	keys := run(baseEnv, "secrets", "genkey")
	priv := regexp.MustCompile(`(?m)^CARLOS_SECRETS_KEY=(\S+)`).FindStringSubmatch(keys)
	pub := regexp.MustCompile(`(?m)^CARLOS_SECRETS_PUBKEY=(\S+)`).FindStringSubmatch(keys)
	if priv == nil || pub == nil {
		t.Fatalf("secrets genkey printed no key pair:\n%s", keys)
	}

	sealEnv := append(append([]string{}, storeEnv...), "CARLOS_SECRETS_PUBKEY="+pub[1])
	run(sealEnv, "secrets", "set", "-registry", regPath, "-account", "bab", "-app", "keymail", "SES_SECRET=s3kr1t")

	out := run(sealEnv, "secrets", "list", "-registry", regPath, "-account", "bab", "-app", "keymail")
	if !strings.Contains(out, "SES_SECRET") {
		t.Fatalf("secrets list = %q, want SES_SECRET listed", out)
	}
	if strings.Contains(out, "s3kr1t") {
		t.Fatalf("secrets list = %q, printed a secret value — it must only ever print key names", out)
	}

	// The value stored in the bucket is opaque ciphertext, not the plaintext.
	store := release.NewDirStore(storeDir)
	raw, _, err := store.Get(context.Background(), "apps/bab/keymail/config.json")
	if err != nil {
		t.Fatalf("read config manifest: %v", err)
	}
	if strings.Contains(string(raw), "s3kr1t") {
		t.Fatalf("config.json contains the plaintext secret:\n%s", raw)
	}

	// And it decrypts back to the original plaintext with the private half —
	// the CLI's Seal and the library's Open agree on the wire format.
	var manifest appconfig.Manifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	privKey, err := appconfig.ParsePrivateKey(priv[1], "test")
	if err != nil {
		t.Fatalf("ParsePrivateKey: %v", err)
	}
	plain, err := appconfig.Open(privKey, manifest.Vars["SES_SECRET"].Envelope)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if string(plain) != "s3kr1t" {
		t.Fatalf("decrypted secret = %q, want s3kr1t", plain)
	}
}
