package console

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func demoProtectionWait(t *testing.T, what string, f func() bool) {
	t.Helper()
	until := time.Now().Add(35 * time.Second)
	for !f() {
		if time.Now().After(until) {
			t.Fatal("timed out: " + what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// demoProtectionWarmCache downloads the locked demo closure through the
// public proxy and sumdb, as demoE2EBuilds does (R23b), so the offline
// builds below never depend on another test having warmed this runner's
// module cache first.
func demoProtectionWarmCache(t *testing.T, dir string) {
	t.Helper()
	lock, err := demobuild.DefaultLock()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range lock.Modules {
		cmd := exec.CommandContext(t.Context(), "go", "mod", "download", "-json", m.Path+"@"+m.Version)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOPROXY=https://proxy.golang.org,direct", "GOSUMDB=sum.golang.org", "GOPRIVATE=", "GONOPROXY=none", "GONOSUMDB=none", "GOENV=off", "GOTOOLCHAIN=local", "GOWORK=off", "GOFLAGS=")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("download locked demo closure %s@%s before offline build: %v\n%s\n%s", m.Path, m.Version, err, out, stderr.String())
		}
		if err := demoE2EVerifyDownload(out, m); err != nil {
			t.Fatalf("verify locked demo closure %s@%s before offline build: %v", m.Path, m.Version, err)
		}
	}
}

// All compiler invocations happen here on the development machine, offline.
// The worker substitutes prebuilt arm64 output for root's isolated compiler;
// the matching native binary runs with the real --socket/--db contract.
func demoProtectionBuilds(t *testing.T, dir string) ([][]byte, []string, []string, string) {
	t.Helper()
	demoProtectionWarmCache(t, dir)
	var archives [][]byte
	var arm, native []string
	for _, rev := range []string{"one", "two"} {
		src := filepath.Join(dir, rev)
		if err := os.Mkdir(src, 0700); err != nil {
			t.Fatal(err)
		}
		var packed bytes.Buffer
		gz := gzip.NewWriter(&packed)
		tw := tar.NewWriter(gz)
		for _, name := range []string{"go.mod", "go.sum", "main.go", "app.js", "style.css"} {
			b, err := os.ReadFile(filepath.Join("../edge/testdata/demo-protections", name))
			if err != nil {
				t.Fatal(err)
			}
			if name == "main.go" {
				b = bytes.ReplaceAll(b, []byte(`var revision = "one"`), []byte(`var revision = "`+rev+`"`))
			}
			if err = tw.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(b))}); err != nil {
				t.Fatal(err)
			}
			if _, err = tw.Write(b); err != nil {
				t.Fatal(err)
			}
			// Match demoE2EBuilds: only the local build copy uses the
			// repository's minimum Go version; the archive keeps the lock.
			if name == "go.mod" {
				pinned := []byte("\ngo " + demobuild.ToolchainVersion + "\n")
				if bytes.Count(b, pinned) != 1 {
					t.Fatal("fixture must contain the locked Go directive")
				}
				b = bytes.Replace(b, pinned, []byte("\ngo 1.26.0\n"), 1)
			}
			if err = os.WriteFile(filepath.Join(src, name), b, 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		lock, err := demobuild.DefaultLock()
		if err != nil {
			t.Fatal(err)
		}
		if _, diags, err := demobuild.ValidateSource(bytes.NewReader(packed.Bytes()), lock); err != nil {
			t.Fatalf("fixture source: %v %+v", err, diags)
		}
		archives = append(archives, packed.Bytes())
		for i, arch := range []string{"arm64", runtime.GOARCH} {
			out := filepath.Join(dir, fmt.Sprintf("%s-%d-%s", rev, i, arch))
			cmd := exec.CommandContext(t.Context(), "go", "build", "-p", "1", "-mod=readonly", "-trimpath", "-buildvcs=false", "-o", out, ".")
			cmd.Dir = src
			buildOS := runtime.GOOS
			if i == 0 {
				buildOS = "linux"
			}
			cmd.Env = append(os.Environ(), "GOPROXY=off", "GOTOOLCHAIN=local", "CGO_ENABLED=0", "GOOS="+buildOS, "GOARCH="+arch)
			if b, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("offline fixture build: %v\n%s", err, b)
			}
			if i == 0 {
				arm = append(arm, out)
			} else {
				native = append(native, out)
			}
		}
	}
	worker := filepath.Join(dir, "worker.test")
	cmd := exec.CommandContext(t.Context(), "go", "test", "-p", "1", "-c", "-o", worker, "../host")
	cmd.Env = append(os.Environ(), "GOPROXY=off")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build local worker helper: %v\n%s", err, b)
	}
	return archives, arm, native, worker
}

func TestDemoProtectionsSourceToLimitAndTakedown(t *testing.T) {
	// Use the runner's scratch filesystem, as demo_e2e_test does. A short
	// directory keeps Unix socket paths below sockaddr_un's limit.
	dir, err := os.MkdirTemp(os.Getenv("TMPDIR"), "dp-")
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if t.Failed() {
			if b, err := os.ReadFile(filepath.Join(dir, "worker.log")); err == nil {
				if len(b) > 4096 {
					b = b[len(b)-4096:]
				}
				t.Logf("worker log: %s", b)
			}
		}
		_ = os.RemoveAll(dir)
	}()
	archives, arm, native, workerBinary := demoProtectionBuilds(t, dir)
	s, storage := demoJobServer(t)
	s.demoJobs.peers = nil
	s.cfg.Demo.Account = domains.Sqid(42)
	s.cfg.Demo.BandwidthCapBytes = 100000
	s.cfg.Demo.RequestCap = 100
	s.cfg.SystemOperators = []string{"operator@example.com"}
	s.registerDecls(func(d routeDecl) bool { return d.Gate == gateNoHostClaim })
	bucket := filepath.Join(dir, "bucket")
	storage.Store = release.NewDirStore(bucket)
	if _, err = s.store.db.Exec(`UPDATE accounts SET sqid=? WHERE id=42`, s.cfg.Demo.Account); err != nil {
		t.Fatal(err)
	}
	reg, err := registry.Open(s.cfg.Registry)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	if err = reg.UpsertFleet(registry.Fleet{Name: s.cfg.Demo.Fleet, Account: s.cfg.Demo.Account, Bucket: "demo-data"}); err != nil {
		t.Fatal(err)
	}
	acct, err := s.store.AccountByID(42)
	if err != nil {
		t.Fatal(err)
	}
	if err = WriteAccountManifest(t.Context(), storage, acct.ID, acct.Sqid, acct.Name, acct.CreatedAt); err != nil {
		t.Fatal(err)
	}
	var consoleCalls atomic.Int64
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { consoleCalls.Add(1); s.mux.ServeHTTP(w, r) }))
	defer api.Close()
	api.Client().Timeout = 5 * time.Second
	defer s.closeDemoPeers()
	userCode, deviceCode, err := s.store.NewCLIAuth("local-test", "127.0.0.1", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if err = s.store.ApproveCLIAuth(userCode, "operator@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	_, operator, _, err := s.store.PollCLIAuth(deviceCode, time.Now())
	if err != nil || operator == "" {
		t.Fatalf("operator token: %v", err)
	}
	op := func(method, path, body string) map[string]any {
		t.Helper()
		req, _ := http.NewRequestWithContext(t.Context(), method, api.URL+"/api/cli/system/demos"+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+operator)
		req.Header.Set("Content-Type", "application/json")
		res, err := api.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		if err != nil || (res.StatusCode != 200 && res.StatusCode != 202) {
			t.Fatalf("operator %s: %d %s %v", path, res.StatusCode, b, err)
		}
		var v map[string]any
		if err = json.Unmarshal(b, &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, k := range []string{"CARLOS_FLEET", "CARLOS_TUNNEL_HOST", "CARLOS_DEMO_BOX"} {
		t.Setenv(k, "")
	}
	t.Setenv("CARLOS_TUNNEL_HOST", "127.0.0.1")
	var hubs []*edge.Edge
	var fronts []*httptest.Server
	var hubURLs []string
	for i := range 2 {
		e, err := demoE2EEdge(t, fmt.Sprintf("ingress-%d", i), s.cfg.Demo, reg, nil)
		if err != nil {
			t.Fatal(err)
		}
		e.EnableTunnels(edge.NewTunnelHub("127.0.0.1", nil))
		if err = e.Reload(); err != nil {
			t.Fatal(err)
		}
		hs := httptest.NewServer(e)
		defer hs.Close()
		hubURLs = append(hubURLs, hs.URL)
		front := httptest.NewTLSServer(e)
		defer front.Close()
		fronts = append(fronts, front)
		hubs = append(hubs, e)
	}
	boxPath := filepath.Join(dir, "registry.db")
	boxReg, err := registry.Open(boxPath)
	if err != nil {
		t.Fatal(err)
	}
	defer boxReg.Close()
	data := filepath.Join(dir, "data")
	if err = os.Mkdir(data, 0700); err != nil {
		t.Fatal(err)
	}
	processPath := filepath.Join(dir, "process.json")
	addressPath := filepath.Join(dir, "address")
	trafficPath := filepath.Join(dir, "demo-traffic.db")
	config := map[string]any{"Config": s.cfg.Demo, "Pub": s.cfg.ReleasePub, "Base": api.URL, "Registry": boxPath, "Traffic": trafficPath, "Store": bucket, "Data": data, "Process": processPath, "Address": addressPath, "Hubs": hubURLs, "Binaries": arm}
	raw, _ := json.Marshal(config)
	configPath := filepath.Join(dir, "worker.json")
	if err = os.WriteFile(configPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	var worker *exec.Cmd
	var admin string
	stopWorker := func() {
		if worker != nil {
			_ = worker.Process.Kill()
			_ = worker.Wait()
			worker = nil
		}
	}
	defer stopWorker()
	startWorker := func() {
		_ = os.Remove(addressPath)
		worker = exec.Command(workerBinary, "-test.run=^TestDemoProtectionsWorkerProcess$", "-test.timeout=5m")
		worker.Dir = dir
		worker.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "TMPDIR=" + dir, "CARLOS_DEMO_TEST_WORKER=" + configPath, "CARLOS_DEMO_EDGE_PROTECTIONS=1", "CARLOS_DEMO_ACCOUNT=" + s.cfg.Demo.Account, "CARLOS_DEMO_FLEET=" + s.cfg.Demo.Fleet, "CARLOS_DEMO_DOMAIN=" + s.cfg.Demo.Domain, "CARLOS_DEMO_CONSOLE_URL=" + s.cfg.Origin}
		log, err := os.OpenFile(filepath.Join(dir, "worker.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		defer log.Close()
		worker.Stdout = log
		worker.Stderr = log
		if err = worker.Start(); err != nil {
			t.Fatal(err)
		}
		demoProtectionWait(t, "worker listener", func() bool { b, err := os.ReadFile(addressPath); admin = string(b); return err == nil })
	}
	state := func() map[string]int64 {
		t.Helper()
		res, err := api.Client().Get(admin + "/state")
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		v := map[string]int64{}
		if err = json.NewDecoder(res.Body).Decode(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	reload := func() {
		res, err := api.Client().Get(admin + "/reload")
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != 204 {
			t.Fatal("reload")
		}
	}
	startWorker()
	demoProtectionWait(t, "authenticated worker", func() bool {
		s.demoJobs.mu.Lock()
		defer s.demoJobs.mu.Unlock()
		p := s.demoJobs.peers["box"]
		return p != nil && p.ready.Valid()
	})
	transport := fronts[0].Client().Transport.(*http.Transport).Clone()
	defer transport.CloseIdleConnections()
	transport.TLSClientConfig.ServerName = "example.com"
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, fronts[0].Listener.Addr().String())
	}
	s.demoTransport = transport
	var stopApp func()
	defer func() {
		if stopApp != nil {
			stopApp()
		}
	}()
	policies := provision.NewPolicyCache(nil)
	opt := filepath.Join(dir, "opt")
	var token, host, firstVersion string
	var d DemoRow
	var j demobuild.Job
	var totalBytes int64
	for generation := range 2 {
		req, _ := http.NewRequestWithContext(t.Context(), "POST", api.URL+"/api/demo/apps", bytes.NewReader(archives[generation]))
		req.Header.Set("Content-Type", "application/gzip")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		accepted := demoE2EJSON(t, api.Client(), req, 202)
		if generation == 0 {
			token = accepted["claimToken"].(string)
		} else if accepted["claimToken"] != nil {
			t.Fatal("update reissued token")
		}
		jobID := accepted["jobId"].(string)
		demoProtectionWait(t, "worker result", func() bool {
			row, err := s.readDemoJob(t.Context(), jobID)
			if err != nil {
				return false
			}
			j = row.Job
			return row.State == "ready"
		})
		if err = s.publishReadyDemos(t.Context()); err != nil {
			t.Fatal(err)
		}
		ptr, err := release.Channel(t.Context(), storage, s.cfg.ReleasePub, j.Account, j.App, "edge")
		if err != nil {
			t.Fatal(err)
		}
		if generation == 0 {
			firstVersion = ptr.Version
			host = j.Host
		} else if host != j.Host || firstVersion == ptr.Version {
			t.Fatal("update identity/version")
		}
		d, err = s.store.demoByID(t.Context(), j.DemoID)
		if err != nil {
			t.Fatal(err)
		}
		if err = provision.Reconcile(t.Context(), storage, boxReg, provision.ReconcileConfig{Region: "fleet/" + j.Fleet, FleetBox: j.Box, DataDir: data, ReleasePub: s.cfg.ReleasePub, Policies: policies}); err != nil {
			t.Fatal(err)
		}
		if err = provision.Reconcile(t.Context(), storage, reg, provision.ReconcileConfig{Region: "home", DataDir: opt, FleetOwners: func() (map[string]string, error) { return map[string]string{j.Fleet: j.Account}, nil }}); err != nil {
			t.Fatal(err)
		}
		for _, hub := range hubs {
			if err = hub.Reload(); err != nil {
				t.Fatal(err)
			}
		}
		before := state()
		if stopApp != nil {
			stopApp()
		}
		socket := filepath.Join(dir, fmt.Sprintf("shop%d.sock", generation))
		stopApp = demoE2EStart(t, native[generation], filepath.Join(data, "shop.db"), socket)
		raw, _ = json.Marshal(edge.GenInfo{Socket: socket, N: uint64(generation + 1), Build: ptr.Version})
		if err = os.WriteFile(processPath, raw, 0600); err != nil {
			t.Fatal(err)
		}
		reload()
		demoProtectionWait(t, "resident control", func() bool { return state()["ack"] > 0 })
		if after := state(); after["requests"] != before["requests"] || after["bytes"] != before["bytes"] {
			t.Fatal("update reset counters")
		}
		if ok, err := s.demoReady(t.Context(), d, ptr.Version); err != nil || !ok {
			t.Fatalf("readiness: %t %v", ok, err)
		}
		if err = s.publishReadyDemos(t.Context()); err != nil {
			t.Fatal(err)
		}
		for i, front := range fronts {
			method := "GET"
			if generation == 0 && i == 0 {
				method = "POST"
			}
			req, _ = http.NewRequestWithContext(t.Context(), method, front.URL+"/shop", nil)
			req.Host = host
			req.Header.Set("Accept-Encoding", "identity")
			res, err := front.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			b, err := io.ReadAll(res.Body)
			res.Body.Close()
			if err != nil || res.StatusCode != 200 || res.Header.Get("X-Shop-Revision") != []string{"one", "two"}[generation] || !bytes.Contains(b, []byte(`<p id="count">1</p>`)) || bytes.Count(b, []byte(`id="carlos-demo-warning"`)) != 1 {
				t.Fatalf("ingress %d gen %d: %d %v %s", i, generation, res.StatusCode, err, b)
			}
			if res.Header.Get("Cache-Control") != "no-store" || !strings.Contains(res.Header.Get("Content-Security-Policy"), "script-src 'self'") {
				t.Fatal("missing policy")
			}
			if bytes.Contains(b, []byte(token)) {
				t.Fatal("private token leaked")
			}
			totalBytes += int64(len(b))
		}
	}
	if state()["bytes"] < totalBytes {
		t.Fatal("delivered bytes not durably charged")
	}
	demoProtectionWait(t, "initialization acknowledged", func() bool {
		var v bool
		return s.store.db.QueryRow(`SELECT initialized FROM demo_caps WHERE demo_id=?`, d.ID).Scan(&v) == nil && v
	})
	before := state()
	storeBefore, callsBefore := storage.requests(), consoleCalls.Load()
	for _, front := range fronts {
		req, _ := http.NewRequestWithContext(t.Context(), "GET", front.URL+"/app.js", nil)
		req.Host = host
		req.Header.Set("Accept-Encoding", "identity")
		b := demoE2EHTTP(t, front.Client(), req, 200)
		totalBytes += int64(len(b))
	}
	after := state()
	if after["requests"] != before["requests"]+2 || after["bytes"] <= before["bytes"] || after["store_calls"] != before["store_calls"] || storage.requests() != storeBefore || consoleCalls.Load() != callsBefore {
		t.Fatal("traffic bypassed counters or contacted console/bucket")
	}
	t.Log("Two production tunnel ingresses share resident counters; browser traffic made zero console or bucket calls.")
	before = after
	stopWorker()
	startWorker()
	demoProtectionWait(t, "restart control", func() bool { return state()["ack"] > 0 && state()["tunnels"] >= 2 })
	after = state()
	if after["requests"] != before["requests"] || after["bytes"] != before["bytes"] {
		t.Fatalf("crash reset counters: %v -> %v", before, after)
	}
	op("PUT", "/serving", `{"enabled":false}`)
	for _, front := range fronts {
		demoProtectionWait(t, "serving off", func() bool {
			req, _ := http.NewRequest("GET", front.URL+"/", nil)
			req.Host = host
			res, err := front.Client().Do(req)
			if err != nil {
				return false
			}
			res.Body.Close()
			return res.StatusCode == 503
		})
	}
	op("PUT", "/serving", `{"enabled":true}`)
	demoProtectionWait(t, "serving on control", func() bool {
		setting, _ := s.demoServingSetting(t.Context())
		return state()["ack"] == setting.Revision
	})
	before = state()
	req, _ := http.NewRequestWithContext(t.Context(), "GET", fronts[0].URL+"/stream", nil)
	req.Host = host
	req.Header.Set("Accept-Encoding", "identity")
	res, err := fronts[0].Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, readErr := io.ReadAll(res.Body)
	res.Body.Close()
	after = state()
	if res.StatusCode != 200 || readErr == nil || int64(len(b)) > 100000-before["bytes"] || after["bytes"] != 100000 {
		t.Fatalf("stream cap: status=%d bytes=%d err=%v before=%v after=%v", res.StatusCode, len(b), readErr, before, after)
	}
	for _, front := range fronts {
		req, _ = http.NewRequestWithContext(t.Context(), "GET", front.URL+"/", nil)
		req.Host = host
		demoE2EHTTP(t, front.Client(), req, 429)
	}
	cookie, form := reportForm(t, s, host)
	if out := reportPost(s, cookie, form, s.cfg.Origin, "192.0.2.1"); out.Code != 200 {
		t.Fatalf("report %d %s", out.Code, out.Body.String())
	}
	listed := op("GET", "/reports", "")
	reports := listed["reports"].([]any)
	if len(reports) != 1 {
		t.Fatal("report not listed")
	}
	reportID := reports[0].(map[string]any)["id"].(string)
	if resolved := op("POST", "/reports/"+reportID+"/resolve", ""); resolved["state"] != "resolved" {
		t.Fatalf("resolution: %v", resolved)
	}
	stopWorker()
	stopApp()
	stopApp = nil
	taken := op("POST", "/takedown", `{"host":"`+host+`"}`)
	if taken["cleanup"] != "pending" {
		t.Fatal("offline cleanup claimed complete")
	}
	if _, err = os.Stat(filepath.Join(data, "shop.db")); err != nil {
		t.Fatal("offline data vanished")
	}
	if err = os.WriteFile(filepath.Join(data, "allow-purge"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	startWorker()
	demoProtectionWait(t, "resumed purge acknowledgement", func() bool {
		receipt, err := s.demoRetirement(t.Context(), d.ID)
		return err == nil && receipt.Acknowledged && receipt.InitializedClean
	})
	s.expireDemos(t.Context(), time.Now(), true)
	gone := op("GET", "/takedown?host="+host, "")
	if gone["cleanup"] != "complete" {
		t.Fatalf("cleanup: %v", gone)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if _, err = os.Stat(filepath.Join(data, "shop.db") + suffix); !os.IsNotExist(err) {
			t.Fatal("app data remains")
		}
	}
	if state()["requests"] != 0 || state()["bytes"] != 0 {
		t.Fatal("local counters remain")
	}
	for _, front := range fronts {
		req, _ = http.NewRequestWithContext(t.Context(), "GET", front.URL+"/", nil)
		req.Host = host
		demoE2EHTTP(t, front.Client(), req, 404)
	}
	t.Log("Offline worker takedown stayed pending; reconnect purged app data and counters through signed retirement and both authenticated acknowledgements. Root process deletion was substituted.")
}

func TestDemoProtectionsNoBucketTraffic(t *testing.T) {
	s, d, _, _ := demoPublishFixture(t)
	store := s.cfg.Releases.(*demoCountingStore)
	before := store.requests()
	for _, on := range []bool{false, true} {
		if err := s.setDemoServing(t.Context(), on, "operator@example.com", time.Now()); err != nil {
			t.Fatal(err)
		}
		if _, err := s.demoOperatorView(t.Context(), time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	c, v := reportForm(t, s, d.Host)
	if out := reportPost(s, c, v, s.cfg.Origin, "192.0.2.1"); out.Code != 200 {
		t.Fatal(out.Body.String())
	}
	reports, _, err := s.store.ListDemoReports(t.Context(), "", 50)
	if err != nil || len(reports) != 1 {
		t.Fatalf("reports: %v", err)
	}
	if err = s.store.ResolveDemoReport(t.Context(), reports[0].ID, "operator@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	if store.requests() != before {
		t.Fatal("direct report/status/switch path added bucket calls")
	}
	t.Run("forwarded-report-shared-key-cache-exception", TestDemoReportForwardingUsesSharedKeyCache)
	if err = s.retireDemoLocked(t.Context(), testSigninHold(s), d, time.Now(), "operator"); err != nil {
		t.Fatal(err)
	}
	if store.requests() <= before {
		t.Fatal("retirement store spy did not observe existing cleanup work")
	}
	t.Logf("Existing retirement separately used %d store operations (receipt/tombstone/record cleanup); reports may refresh the shared two-object edge-proof cache per the controller ruling.", store.requests()-before)
}
