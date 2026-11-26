package console

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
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

	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/demobuild"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/fleetapi"
	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"golang.org/x/net/websocket"
)

// Only the compiler and root launcher are substituted in this local witness.
// Admission, box authentication, grants, uploads, release signing, record and
// policy reconciliation, SQLite and exact-host edge requests use real code.
func TestDemoSourceToLiveAndUpdate(t *testing.T) {
	if os.Getenv("CARLOS_DEMO_TOOLCHAIN_DIR") != "" {
		t.Fatal("local witness requires an absent toolchain bundle; run the designated dev witness for root compilation")
	}
	t.Log("R6: no real toolchain bundle: fake builder returns prebuilt linux-arm64 output; native build uses a local-only Go 1.26.0 directive; R23b downloads and verifies the locked closure before building the real starter offline. Submitted source retains the locked Go version. This is not kernel or dev deployment evidence.")
	archives, arm, native := demoE2EBuilds(t)
	started := time.Now()
	s, _ := demoJobServer(t)
	// Configuration fixtures may create an account and box, but no demo rows,
	// source, grants, results, policies or routes are injected into this witness.
	s.demoJobs.peers = nil
	s.cfg.Demo.Account = domains.Sqid(42)
	if _, err := s.store.db.Exec(`UPDATE accounts SET sqid=? WHERE id=42`, s.cfg.Demo.Account); err != nil {
		t.Fatal(err)
	}
	reg, err := registry.Open(s.cfg.Registry)
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	if err := reg.UpsertFleet(registry.Fleet{Name: s.cfg.Demo.Fleet, Account: s.cfg.Demo.Account, Bucket: "demo-data"}); err != nil {
		t.Fatal(err)
	}
	acct, err := s.store.AccountByID(42)
	if err != nil {
		t.Fatal(err)
	}
	if err := WriteAccountManifest(t.Context(), s.cfg.Releases, acct.ID, acct.Sqid, acct.Name, acct.CreatedAt); err != nil {
		t.Fatal(err)
	}
	// Each edge receives its own host.env tuple only while it is constructed.
	for _, k := range []string{"CARLOS_DEMO_ACCOUNT", "CARLOS_DEMO_FLEET", "CARLOS_DEMO_DOMAIN", "CARLOS_DEMO_BOX", "CARLOS_FLEET", "CARLOS_TUNNEL_HOST"} {
		t.Setenv(k, "")
	}

	api := httptest.NewServer(s.mux)
	defer api.Close()
	// Use the real authenticated store door for source and release downloads.
	hub, err := demoE2EEdge(t, "ingress", s.cfg.Demo, reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	hub.EnableTunnels(edge.NewTunnelHub("127.0.0.1", nil))
	hub.EnableStatic(s.cfg.Releases.(*demoCountingStore).Store, s.cfg.ReleasePub, t.TempDir())
	if err := hub.Reload(); err != nil {
		t.Fatal(err)
	}
	door := httptest.NewServer(hub)
	defer door.Close()
	boxStore, err := fleetapi.New(door.URL, "demo/box", "worker-token")
	if err != nil {
		t.Fatal(err)
	}
	wsURL, err := interactive.WebSocketURL(api.URL + demoBuildStreamPath)
	if err != nil {
		t.Fatal(err)
	}
	headers := http.Header{"Authorization": {"Bearer worker-token"}, "Carlos-Tunnel-Name": {"demo/box"}}
	ws, err := interactive.DialFrame(t.Context(), wsURL, api.URL, headers, demobuild.MaxJobWire*2)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Close()
	ready := demobuild.WorkerReady{ServingProbe: 1, Capability: "anonymous-demo-v1", GOARCH: "arm64", BundleSHA256: strings.Repeat("a", 64), Slots: 1}
	if err := websocket.JSON.Send(ws, ready); err != nil {
		t.Fatal(err)
	}
	// The initial frame is sent only after the peer has been registered.
	var message demobuild.StreamMessage
	ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	if err := websocket.JSON.Receive(ws, &message); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	// Keep the real stream alive while builds/reconciliation run.
	heartbeatDone := make(chan struct{})
	go func() {
		defer close(heartbeatDone)
		tick := time.NewTicker(5 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				ready.ServingProbe++
				if websocket.JSON.Send(ws, ready) != nil {
					return
				}
			}
		}
	}()
	defer func() { cancel(); <-heartbeatDone }()
	boxReg, err := registry.Open(filepath.Join(t.TempDir(), "box.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer boxReg.Close()
	policies := provision.NewPolicyCache(nil)
	opt, data := t.TempDir(), t.TempDir()
	// Keep the Unix path below sockaddr_un's limit even with long test names.
	processDir, err := os.MkdirTemp(os.Getenv("TMPDIR"), "demo-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(processDir)
	db := filepath.Join(processDir, "app.db")
	var stopApp func()
	defer func() {
		if stopApp != nil {
			stopApp()
		}
	}()

	var serving atomic.Pointer[edge.Edge]
	front := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if e := serving.Load(); e != nil {
			e.ServeHTTP(w, r)
		} else {
			http.Error(w, "not ready", 503)
		}
	}))
	defer front.Close()
	transport := front.Client().Transport.(*http.Transport).Clone()
	defer transport.CloseIdleConnections()
	transport.TLSClientConfig.ServerName = "example.com"
	address := front.Listener.Addr().String()
	transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, address)
	}
	s.demoTransport = transport
	publisherDone := make(chan struct{})
	go func() { defer close(publisherDone); s.RunDemoJobs(ctx, nil) }()
	defer func() { cancel(); <-publisherDone }()
	var token, host, firstVersion string
	var expires, createdBefore, createdAfter int64
	var lastJob demobuild.Job
	counter := new(demoLiveCounter)
	for generation := 0; generation < 2; generation++ {
		if generation == 0 {
			createdBefore = time.Now().Unix()
		}
		req, err := http.NewRequestWithContext(ctx, "POST", api.URL+"/api/demo/apps", bytes.NewReader(archives[generation]))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/gzip")
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		accepted := demoE2EJSON(t, api.Client(), req, 202)
		if generation == 0 {
			createdAfter = time.Now().Unix()
			token, _ = accepted["claimToken"].(string)
			if token == "" || accepted["claimAvailable"] != false {
				t.Fatal("missing anonymous credential")
			}
		} else if accepted["claimToken"] != nil {
			t.Fatal("update reissued token")
		}
		jobID, _ := accepted["jobId"].(string)
		var j demobuild.Job
		ws.SetReadDeadline(time.Now().Add(10 * time.Second))
		for {
			var m demobuild.StreamMessage
			if err := websocket.JSON.Receive(ws, &m); err != nil {
				t.Fatal(err)
			}
			if len(m.Job) == 0 {
				continue
			}
			j, err = demobuild.VerifyJob(s.cfg.ReleasePub, m.Job, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if j.ID == jobID {
				break
			}
		}
		lastJob = j
		if generation == 0 {
			host = j.Host

		} else if j.Host != host || j.Generation != 2 {
			t.Fatal("update changed lifetime or host")
		}
		req, _ = http.NewRequestWithContext(ctx, "POST", api.URL+"/api/box/demo-builds/"+jobID+"/pickup", strings.NewReader(fmt.Sprintf(`{"attempt":%d}`, j.Attempt)))
		req.Header = headers.Clone()
		req.Header.Set("Content-Type", "application/json")
		grant := demoE2EHTTP(t, api.Client(), req, 200)
		j, err = demobuild.VerifyJob(s.cfg.ReleasePub, grant, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		source, _, err := release.OpenObjectStreaming(ctx, boxStore, demoSourceKey(j))
		if err != nil {
			t.Fatal(err)
		}
		lock, err := demobuild.DefaultLock()
		if err != nil {
			t.Fatal(err)
		}
		validated, _, err := demobuild.ValidateSource(source, lock)
		source.Close()
		if err != nil || validated.SHA256 != j.SourceSHA256 || !bytes.Equal(validated.Archive, archives[generation]) {
			t.Fatalf("source transfer: %v", err)
		}
		sum := sha256.Sum256(arm[generation])
		result := demobuild.Result{JobID: j.ID, Attempt: j.Attempt, SourceSHA256: j.SourceSHA256, BundleSHA256: j.BundleSHA256, BinarySHA256: hex.EncodeToString(sum[:]), BinarySize: int64(len(arm[generation]))}
		var body bytes.Buffer
		mw := multipart.NewWriter(&body)
		part, _ := mw.CreateFormField("metadata")
		if err := json.NewEncoder(part).Encode(result); err != nil {
			t.Fatal(err)
		}
		part, _ = mw.CreateFormFile("binary", "app")
		part.Write(arm[generation])
		mw.Close()
		req, _ = http.NewRequestWithContext(ctx, "POST", api.URL+"/api/box/demo-builds/"+j.ID+"/result", &body)
		req.Header = headers.Clone()
		req.Header.Set("Content-Type", mw.FormDataContentType())
		demoE2EHTTP(t, api.Client(), req, 204)

		// RunDemoJobs must publish from the accepted result without a direct
		// publishDemo call, injected result row or manually signed pointer.
		ptr, err := release.Channel(ctx, boxStore, s.cfg.ReleasePub, j.Account, j.App, "edge")
		deadline := time.Now().Add(10 * time.Second)
		for err != nil || ptr.Version != demoVersion(j) {
			if time.Now().After(deadline) {
				t.Fatalf("publish connection did not produce signed channel: %v", err)
			}
			time.Sleep(20 * time.Millisecond)
			ptr, err = release.Channel(ctx, boxStore, s.cfg.ReleasePub, j.Account, j.App, "edge")
		}
		if generation == 0 {
			firstVersion = ptr.Version
		} else if ptr.Version == firstVersion {
			t.Fatal("update kept old version")
		}
		manifest, raw, err := release.GetManifestRaw(ctx, boxStore, j.Account, j.App, ptr.Version)
		if err != nil {
			t.Fatal(err)
		}
		artifact := manifest.Artifacts["linux-arm64"]
		binary, _, err := boxStore.Get(ctx, release.ArtifactKey(j.Account, j.App, ptr.Version, artifact.File))
		if err != nil || !bytes.Equal(binary, arm[generation]) || artifact.SHA256 != result.BinarySHA256 {
			t.Fatalf("published artifact changed: %v", err)
		}
		if err := release.StageArtifact(opt, j.Account, ptr.Version, j.App, binary); err != nil {
			t.Fatal(err)
		}
		if err := release.StageManifest(opt, j.Account, ptr.Version, j.App, raw); err != nil {
			t.Fatal(err)
		}
		retained, _ := release.RetainedStagedOn("linux-arm64", opt, j.Account, j.App, ptr.Version)
		if retained == nil || retained.Digest != result.BinarySHA256 {
			t.Fatal("staged output unverified")
		}
		if err := release.PointLive(context.Background(), nil, opt, j.Host, j.Account, ptr.Version, j.App); err != nil {
			t.Fatal(err)
		}
		if err := provision.Reconcile(ctx, boxStore, boxReg, provision.ReconcileConfig{Region: "fleet/" + j.Fleet, FleetBox: j.Box, DataDir: data, ReleasePub: s.cfg.ReleasePub, Policies: policies}); err != nil {
			t.Fatal(err)
		}

		if err := provision.Reconcile(ctx, s.cfg.Releases, reg, provision.ReconcileConfig{Region: "home", DataDir: opt, FleetOwners: func() (map[string]string, error) { return map[string]string{j.Fleet: j.Account}, nil }}); err != nil {
			t.Fatal(err)
		}
		t.Run("ingress-routing", func(t *testing.T) {
			t.Setenv("CARLOS_TUNNEL_HOST", "127.0.0.1")
			if err := hub.Reload(); err != nil {
				t.Fatal(err)
			}
			if !hub.Allowed(j.Host) {
				t.Fatal("configured ingress refused demo host")
			}
			unconfigured, err := edge.New(reg, nil)
			if err != nil {
				t.Fatal(err)
			}
			unconfigured.EnableTunnels(edge.NewTunnelHub("127.0.0.1", nil))
			if err := unconfigured.Reload(); err != nil {
				t.Fatal(err)
			}
			if unconfigured.Allowed(j.Host) {
				t.Fatal("ingress inherited another component's demo tuple")
			}
		})

		row, err := boxReg.Get(j.Host)
		if err != nil || row == nil {
			t.Fatalf("missing demo route: %v", err)
		}
		if err := policies.AssertDemoRoute(s.cfg.Demo, *row, false, time.Now()); err != nil {
			t.Fatal(err)
		}
		if generation == 0 {
			expires = row.DemoExpiresAt
		}
		if row.DemoExpiresAt-expires != 0 || expires < createdBefore+86400 || expires > createdAfter+86400 {
			t.Fatal("TTL is not 24 hours")
		}
		if stopApp != nil {
			stopApp()
			stopApp = nil
		}
		socket := filepath.Join(processDir, fmt.Sprintf("app%d.sock", generation))
		stopApp = demoE2EStart(t, native[generation], db, socket)
		version, err := release.LiveVersion(opt, j.Host)
		if err != nil {
			t.Fatal(err)
		}
		localEdge, err := demoE2EEdge(t, "demo-box", s.cfg.Demo, boxReg, &demoLiveProcess{socket: socket, version: version})
		if err != nil {
			t.Fatal(err)
		}

		// This Plan 1 release/data witness supplies admitted traffic. Task 4
		// tests stream authority separately; Task 6 owns the combined witness.
		localEdge.SetDemoBoxLabel(j.Box)
		localEdge.SetDemoTraffic(counter, func(rt registry.Route, now time.Time) bool {
			return rt.DemoID == j.DemoID && rt.DemoLifetime == j.Lifetime && rt.DemoExpiresAt > now.Unix()
		})
		serving.Store(localEdge)
		var status map[string]any
		deadline = time.Now().Add(15 * time.Second)
		for {
			req, _ = http.NewRequestWithContext(ctx, "GET", api.URL+"/api/demo/jobs/"+j.ID, nil)
			status = demoE2EJSON(t, api.Client(), req, 200)
			if status["state"] == "live" {
				break
			}
			if status["state"] == "failed" || time.Now().After(deadline) {
				t.Fatalf("not live: %v", status)
			}
			time.Sleep(500 * time.Millisecond)
		}
		if status["state"] != "live" || status["version"] != version || status["url"] != "https://"+host+"/" {
			t.Fatalf("not live: %v", status)
		}
		client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
		if generation == 0 {
			req, _ = http.NewRequestWithContext(ctx, "POST", "https://"+host+"/?value=saved", nil)
			demoE2EHTTP(t, client, req, 200)
		}
		req, _ = http.NewRequestWithContext(ctx, "GET", "https://"+host+"/", nil)
		want := []string{"one:saved", "two:saved"}[generation]
		if got := string(demoE2EHTTP(t, client, req, 200)); got != want {
			t.Fatalf("persisted value after generation %d: %q want %q", generation+1, got, want)
		}
	}
	if elapsed := time.Since(started); elapsed >= 5*time.Minute {
		t.Fatalf("live elapsed %s", elapsed)
	} else {
		t.Logf("anonymous source -> live -> updated, stored value preserved, elapsed %s", elapsed)
	}
	// Advance only the existing expiry pass's injected clock. The API exposes
	// no TTL override, and the box must receive the signed retirement on stream.
	now := time.Unix(expires, 0)
	s.expiryPass(ctx, now.Add(-time.Second))
	req, _ := http.NewRequestWithContext(ctx, "GET", api.URL+"/api/demo/jobs/"+lastJob.ID, nil)
	if got := demoE2EJSON(t, api.Client(), req, 200); got["state"] != "live" {
		t.Fatal("retired before 24 hours")
	}
	s.expiryPass(ctx, now)
	req, _ = http.NewRequestWithContext(ctx, "GET", api.URL+"/api/demo/jobs/"+lastJob.ID, nil)
	demoE2EHTTP(t, api.Client(), req, 410)
	ws.SetReadDeadline(time.Now().Add(5 * time.Second))
	var retirement []byte
	for len(retirement) == 0 {
		var m demobuild.StreamMessage
		if err := websocket.JSON.Receive(ws, &m); err != nil {
			t.Fatal(err)
		}
		retirement = m.Retirement
	}
	receipt, err := demobuild.VerifyRetirement(s.cfg.ReleasePub, retirement)
	if err != nil || receipt.Demo.ID != lastJob.DemoID || receipt.Demo.Host != host || receipt.Demo.Lifetime != lastJob.Lifetime || receipt.Box != lastJob.Box {
		t.Fatalf("retirement binding: %v", err)
	}
	// This local box substitutes process control only. The gated kernel test
	// separately exercises root's real stop/cgroup/delete implementation.
	serving.Store(nil)
	stopApp()
	stopApp = nil
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if err := os.Remove(db + suffix); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
	}
	for _, suffix := range []string{"", "?complete=1"} {
		req, _ = http.NewRequestWithContext(ctx, "POST", api.URL+"/api/box/demo-retirements/ack"+suffix, bytes.NewReader(retirement))
		req.Header = headers.Clone()
		demoE2EHTTP(t, api.Client(), req, 204)
	}
	s.expiryPass(ctx, now.Add(time.Minute))
	keys, err := s.cfg.Releases.List(ctx, release.AppPrefix(lastJob.Account, lastJob.App))
	if err != nil || len(keys) != 0 {
		t.Fatalf("bucket cleanup incomplete: %v %v", keys, err)
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Fatal("local database retained")
	}
	t.Log("24h boundary, signed stream retirement, both authenticated acknowledgments and bucket cleanup passed; local process control substituted")

}

func demoE2EHTTP(t *testing.T, c *http.Client, r *http.Request, want int) []byte {
	t.Helper()
	res, err := c.Do(r)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != want {
		t.Fatalf("%s %s: status=%d want=%d err=%v body=%s", r.Method, r.URL.Path, res.StatusCode, want, err, raw)
	}
	return raw
}
func demoE2EJSON(t *testing.T, c *http.Client, r *http.Request, want int) map[string]any {
	t.Helper()
	var value map[string]any
	if err := json.Unmarshal(demoE2EHTTP(t, c, r, want), &value); err != nil {
		t.Fatal(err)
	}
	return value
}

func demoE2EBuilds(t *testing.T) (archives [2][]byte, arm [2][]byte, native [2]string) {
	t.Helper()
	lock, err := demobuild.DefaultLock()
	if err != nil {
		t.Fatal(err)
	}

	for i, revision := range []string{"one", "two"} {
		dir := t.TempDir()
		var packed bytes.Buffer
		gz := gzip.NewWriter(&packed)
		tw := tar.NewWriter(gz)
		for _, name := range []string{"go.mod", "go.sum", "main.go"} {
			raw, err := os.ReadFile(filepath.Join("testdata/demo", name))
			if err != nil {
				t.Fatal(err)
			}
			if name == "main.go" {
				raw = bytes.ReplaceAll(raw, []byte(`const revision = "one"`), []byte(`const revision = "`+revision+`"`))
			}
			if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0644, Size: int64(len(raw))}); err != nil {
				t.Fatal(err)
			}
			if _, err := tw.Write(raw); err != nil {
				t.Fatal(err)
			}
			// Only the local build copy uses the repository's minimum Go version.
			// The archive above keeps the builder's exact pin for ValidateSource.
			if name == "go.mod" {
				pinned := []byte("\ngo " + demobuild.ToolchainVersion + "\n")
				if bytes.Count(raw, pinned) != 1 {
					t.Fatal("fixture must contain the locked Go directive")
				}
				raw = bytes.Replace(raw, pinned, []byte("\ngo 1.26.0\n"), 1)
			}
			if err := os.WriteFile(filepath.Join(dir, name), raw, 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := tw.Close(); err != nil {
			t.Fatal(err)
		}
		if err := gz.Close(); err != nil {
			t.Fatal(err)
		}
		archives[i] = packed.Bytes()
		if len(archives[i]) > demo.SourceMaxBytes {
			t.Fatal("fixture exceeds compressed cap")
		}

		if i == 0 {
			// R23b: warm the default cache using the public proxy and sumdb.
			// Both revisions then build the real starter without network access.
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

		for _, arch := range []string{"arm64", runtime.GOARCH} {
			output := filepath.Join(t.TempDir(), "app")
			cmd := exec.CommandContext(t.Context(), "go", "build", "-mod=readonly", "-trimpath", "-buildvcs=false", "-o", output, ".")
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "GOOS="+runtime.GOOS, "GOARCH="+arch, "CGO_ENABLED=0", "GOPROXY=off", "GOSUMDB=off", "GOTOOLCHAIN=local", "GOWORK=off", "GOFLAGS=-mod=readonly")
			if arch == "arm64" {
				cmd.Env = append(cmd.Env, "GOOS=linux")
			}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("fixture build %s: %s %v", arch, out, err)
			}
			if arch == "arm64" && arm[i] == nil {
				arm[i], _ = os.ReadFile(output)
				if _, err := demobuild.ValidateOutput(bytes.NewReader(arm[i])); err != nil {
					t.Fatal(err)
				}
			}
			native[i] = output
		}
	}
	return
}
func demoE2EStart(t *testing.T, binary, db, socket string) func() {
	t.Helper()
	cmd := exec.Command(binary, "--socket", socket, "--db", db)
	cmd.Dir = filepath.Dir(db)
	cmd.Env = []string{} // The box supplies socket and database paths only through argv.
	log, err := os.Create(filepath.Join(filepath.Dir(db), filepath.Base(socket)+".log"))
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Start(); err != nil {
		log.Close()
		t.Fatal(err)
	}
	stopped := false
	stop := func() {
		if !stopped {
			stopped = true
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			_ = log.Close()
		}
	}
	t.Cleanup(stop)
	deadline := time.Now().Add(10 * time.Second)
	for {
		conn, err := net.DialTimeout("unix", socket, 100*time.Millisecond)
		if err == nil {
			conn.Close()
			break
		}
		if time.Now().After(deadline) {
			stop()
			out, _ := os.ReadFile(log.Name())
			t.Fatalf("fixture did not start: %s", out)
		}
		time.Sleep(10 * time.Millisecond)
	}
	return stop
}

func TestDemoDisabledCompatibility(t *testing.T) {
	s := demoTestServer(t)
	s.cfg.Demo = demo.Config{}
	counted := &demoDisabledStore{demoCountingStore: &demoCountingStore{Store: s.cfg.Releases}}
	s.cfg.Releases = counted
	s.mux = http.NewServeMux()
	// The ordinary route is already installed when the optional demo surface
	// registers. Compare its exact handler pattern and response before/after.
	s.mux.HandleFunc("GET /ordinary", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Ordinary", "unchanged")
		w.Write([]byte("shop"))
	})
	request := httptest.NewRequest("GET", "/ordinary", nil)
	_, beforePattern := s.mux.Handler(request)
	before := httptest.NewRecorder()
	s.mux.ServeHTTP(before, request)
	s.registerDecls(func(d routeDecl) bool { return d.Gate == gateDemo })
	_, afterPattern := s.mux.Handler(request)
	after := httptest.NewRecorder()
	s.mux.ServeHTTP(after, request)
	if beforePattern != afterPattern || before.Code != after.Code || before.Body.String() != after.Body.String() || before.Header().Get("X-Ordinary") != after.Header().Get("X-Ordinary") {
		t.Fatal("ordinary route changed")
	}
	for _, route := range []struct{ method, path string }{{"POST", "/api/demo/apps"}, {"GET", "/api/demo/jobs/unknown"}, {"GET", "/demo/claim"}, {"GET", demoBuildStreamPath}, {"POST", "/api/box/demo-builds/unknown/pickup"}, {"POST", "/api/box/demo-builds/unknown/result"}, {"POST", "/api/box/demo-retirements/ack"}} {
		r := httptest.NewRequest(route.method, route.path, nil)
		if _, pattern := s.mux.Handler(r); pattern != "" {
			t.Fatalf("disabled route registered: %s", pattern)
		}
		w := httptest.NewRecorder()
		s.mux.ServeHTTP(w, r)
		if w.Code != 404 {
			t.Fatalf("disabled %s: %d", route.path, w.Code)
		}
	}
	if err := s.ReconcileDemoJobs(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	if err := s.ObserveDemoJobs(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	s.RunDemoJobs(t.Context(), nil)
	if counted.gets.Load() != 0 || counted.puts.Load() != 0 || counted.lists.Load() != 0 || counted.polls.Load() != 0 || counted.deletes.Load() != 0 {
		t.Fatal("disabled demo added store requests")
	}
	for _, table := range []string{"demo_admissions", "demo_apps", "demo_jobs", "demo_job_outbox"} {
		var n int
		if err := s.store.db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil || n != 0 {
			t.Fatalf("off budget/state %s=%d %v", table, n, err)
		}
	}
	if temporaryAppCap != 20 || cliTemporaryCreateBurst != 50 {
		t.Fatal("ordinary temporary budgets changed")
	}
}

// Count deletion as well as the read/write/list/conditional-read operations
// observed by the shared spy: disabled cleanup must cost no store operation.
type demoDisabledStore struct {
	*demoCountingStore
	deletes atomic.Int32
}

func (s *demoDisabledStore) Delete(ctx context.Context, key string) error {
	s.deletes.Add(1)
	return s.Store.Delete(ctx, key)
}

func demoE2EEdge(t *testing.T, component string, cfg demo.Config, reg *registry.Registry, act edge.Activator) (*edge.Edge, error) {
	t.Helper()
	var e *edge.Edge
	var err error
	t.Run(component+"-environment", func(t *testing.T) {
		t.Setenv("CARLOS_DEMO_EDGE_PROTECTIONS", "1")
		t.Setenv("CARLOS_DEMO_ACCOUNT", cfg.Account)
		t.Setenv("CARLOS_DEMO_FLEET", cfg.Fleet)
		t.Setenv("CARLOS_DEMO_DOMAIN", cfg.Domain)
		t.Setenv("CARLOS_DEMO_BOX", "")
		if component == "demo-box" {
			t.Setenv("CARLOS_DEMO_BOX", "1")
		}
		e, err = edge.New(reg, act)
	})
	return e, err
}
func demoE2EVerifyDownload(raw []byte, want demobuild.Module) error {
	var got struct{ Path, Version, Sum, GoModSum, Error string }
	if err := json.Unmarshal(raw, &got); err != nil {
		return fmt.Errorf("decode go mod download output: %w", err)
	}
	if got.Error != "" {
		return fmt.Errorf("go mod download: %s", got.Error)
	}
	if got.Path != want.Path || got.Version != want.Version || got.Sum != want.Sum || got.GoModSum != want.GoModSum {
		return fmt.Errorf("download does not match lock: got %s@%s sum=%q go.mod=%q; want %s@%s sum=%q go.mod=%q", got.Path, got.Version, got.Sum, got.GoModSum, want.Path, want.Version, want.Sum, want.GoModSum)
	}
	return nil
}

func TestDemoE2EDownloadMatchesLock(t *testing.T) {
	want := demobuild.Module{Path: "example.com/module", Version: "v1.0.0", Sum: "h1:module", GoModSum: "h1:gomod"}
	for _, field := range []string{"", "Path", "Version", "Sum", "GoModSum", "Error"} {
		t.Run("changed-"+field, func(t *testing.T) {
			got := map[string]string{"Path": want.Path, "Version": want.Version, "Sum": want.Sum, "GoModSum": want.GoModSum}
			if field != "" {
				got[field] = "unexpected"
			}
			raw, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			if err := demoE2EVerifyDownload(raw, want); (err != nil) != (field != "") {
				t.Fatalf("changed %q: verification error = %v", field, err)
			}
		})
	}
	for _, raw := range []string{`{`, `{}`, `{"Path":"example.com/module","Version":"v1.0.0"}`} {
		if err := demoE2EVerifyDownload([]byte(raw), want); err == nil {
			t.Fatalf("accepted invalid or incomplete download: %s", raw)
		}
	}
}
