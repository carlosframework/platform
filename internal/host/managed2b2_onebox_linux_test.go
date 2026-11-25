//go:build linux

package host

// Managed fleets 2b-2 Task 6: one managed box end to end. A real console
// (built through its exported API, served over TLS) creates the fleet,
// launches into a fake cloud and serves its real doors; the box is this
// package's production managed boot over a fake root, its real prober and
// managed join, a root door running root's real admission code against
// that fake root, and provision.Reconcile. External dependencies are fakes:
// the cloud (compute.Fake), IAM/S3 provisioning (fleetstore.Fake), the
// fleet bucket (a DirStore, and a fake S3 endpoint for the probe), systemd
// and exec (the boot fixture's recorder) and the fleet hub (an in-process
// stand-in that checks the console's signature, as the hub does, and asks
// the box's own probe handler). Steps that need real root and real systemd
// are cited to their root-runner witnesses in the Task 6 report.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/edgeproof"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/fleetstore"
	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/managedboot/boottest"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
	"github.com/carlosframework/platform/internal/tunnelclient"
)

// obCloud is the fake cloud: it records each launch's frozen request and
// counts console-output reads.
type obCloud struct {
	*compute.Fake
	mu    sync.Mutex
	specs []compute.LaunchSpec
}

func (c *obCloud) Launch(ctx context.Context, s compute.LaunchSpec) (compute.Instance, error) {
	c.mu.Lock()
	c.specs = append(c.specs, s)
	c.mu.Unlock()
	return c.Fake.Launch(ctx, s)
}

// obStorage is fleetstore.Fake with AWS-shaped answers, so the box's own
// reply checks accept what the console delivers.
type obStorage struct {
	*fleetstore.Fake
	mu sync.Mutex
	n  int
}

func (p *obStorage) EnsureFleetStorage(ctx context.Context, fleet, region string) (fleetstore.FleetStorage, error) {
	got, err := p.Fake.EnsureFleetStorage(ctx, fleet, region)
	if err != nil {
		return got, err
	}
	sum := sha256.Sum256([]byte(fleet))
	return fleetstore.FleetStorage{Bucket: "carlos-fleet-" + hex.EncodeToString(sum[:])[:24], Region: got.Region}, nil
}
func (p *obStorage) RotateFleetCredentials(ctx context.Context, fleet, keep string, delivered []string) (fleetstore.Credentials, error) {
	if _, err := p.Fake.RotateFleetCredentials(ctx, fleet, "", nil); err != nil {
		return fleetstore.Credentials{}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.n++
	return fleetstore.Credentials{ID: fmt.Sprintf("AKIAEXAMPLE%09d", p.n), Secret: []byte(fmt.Sprintf("examplesecret%027d", p.n))}, nil
}

// obRootDoor is the instance-control root door over the fake root: root's
// real CommitAdmission and RootAdmission code, with the test's uid and the
// admission directory's gid standing in for root.
type obRootDoor struct {
	root  string
	owner managedboot.RootOwner
}

func (d obRootDoor) ManagedAdmit(_ context.Context, wire []byte) error {
	return managedboot.CommitAdmissionAs(d.root, wire, d.owner)
}
func (d obRootDoor) ManagedAdmission(context.Context) (bool, bool, error) {
	return managedboot.RootAdmissionAs(d.root, d.owner)
}

// hubTransport routes the console's fleet-hub requests to an in-process
// hub; everything else goes through the default transport.
type hubTransport struct {
	host string
	hub  http.Handler
	next http.RoundTripper
}

func (h hubTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != h.host {
		return h.next.RoundTrip(r)
	}
	w := httptest.NewRecorder()
	h.hub.ServeHTTP(w, r)
	return w.Result(), nil
}

type oneBoxWorld struct {
	t       *testing.T
	ctx     context.Context
	srv     *console.Server
	ts      *httptest.Server
	store   *release.DirStore
	cloud   *obCloud
	token   string
	box     *mbFixture
	bucket  *release.DirStore
	s3      *fakeS3
	reg     *registry.Registry
	edge    *edge.Edge
	svc     *activator.Service
	eb      *activator.ExecBackend
	join    *managedJoin
	door    obRootDoor
	now     time.Time
	hubHits int
	stable  string
}

// obAccount is account 42's sqid (domains.Sqid(42)), as the record
// reconciler checks it.
const obAccount = "bbw"

func newOneBoxWorld(t *testing.T) *oneBoxWorld {
	t.Helper()
	ctx := context.Background()
	w := &oneBoxWorld{t: t, ctx: ctx, store: release.NewDirStore(t.TempDir()), now: time.Now().UTC(), stable: "v0.35.1"}
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	// The console, over TLS.
	var handler http.Handler
	w.ts = httptest.NewTLSServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { handler.ServeHTTP(rw, r) }))
	t.Cleanup(w.ts.Close)
	dir := t.TempDir()
	st, err := console.Open(filepath.Join(dir, "console.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	w.cloud = &obCloud{Fake: compute.NewFake()}
	cfg := console.Config{Origin: w.ts.URL, Keymail: "https://keymail.example", Releases: w.store, Registry: filepath.Join(dir, "registry.db"),
		AlertSealKeyPath: filepath.Join(dir, "seal"), Key: priv, ReleasePub: pub, TunnelHost: mbtTunnelHost,
		ManagedCompute: w.cloud, ManagedStorage: &obStorage{Fake: fleetstore.NewFake()}, ManagedDeployment: "test",
		SecretsPub: obSecretsPub(t)}
	if _, err = provision.WriteHostsState(ctx, w.store, provision.HostsState{Mode: provision.HostsModeIncomplete}, ""); err != nil {
		t.Fatal(err)
	}
	if err = edge.MintMeshKey(ctx, w.store); err != nil {
		t.Fatal(err)
	}
	// The stable release: its linux-arm64 artifact is both the seed the
	// console freezes and the binary the box installs.
	body := []byte("#!/bin/true stable release " + w.stable + "\n")
	sum := sha256.Sum256(body)
	art := release.SystemArtifact{Key: release.SystemArtifactKey(w.stable, managedboot.SeedArtifactPlatform), SHA256: hex.EncodeToString(sum[:])}
	if _, err = w.store.Put(ctx, art.Key, body, ""); err != nil {
		t.Fatal(err)
	}
	if _, err = release.PromoteSystem(ctx, w.store, release.RootSigner(priv), "router", "stable", release.SystemRelease{Version: w.stable, ReleaseTag: w.stable,
		Artifacts: map[string]release.SystemArtifact{managedboot.SeedArtifactPlatform: art}}, release.SystemPromoteOptions{}); err != nil {
		t.Fatal(err)
	}
	conf, _ := json.Marshal(map[string]any{"enabled": true, "ceiling": 10, "account_limit": 0, "regions": map[string]any{
		"eu-west-1": map[string]any{"image": "image", "subnets": []string{"subnet-a"}, "security_groups": []string{"sg"}, "root_gb": 20, "sizes": map[string]string{"large": "m7g.large"}}}})
	if _, err = w.store.Put(ctx, release.ManagedFleetsConfigKey, conf, ""); err != nil {
		t.Fatal(err)
	}
	if w.srv, err = console.NewServer(cfg, st); err != nil {
		t.Fatal(err)
	}
	handler = w.srv
	watch := release.NewChangeWatch(w.store)
	if _, err = watch.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	if err = w.srv.SetManagedConfigWatch(ctx, watch); err != nil {
		t.Fatal(err)
	}
	if err = st.CreateAccount(42, obAccount, "shop", "owner@example.com", w.now); err != nil {
		t.Fatal(err)
	}
	if err = st.AddMember(42, "member@example.com", console.RoleMember, w.now); err != nil {
		t.Fatal(err)
	}
	user, device, err := st.NewCLIAuth("test", "192.0.2.1", w.now)
	if err != nil {
		t.Fatal(err)
	}
	if err = st.ApproveCLIAuth(user, "member@example.com", w.now); err != nil {
		t.Fatal(err)
	}
	if _, w.token, _, err = st.PollCLIAuth(device, w.now); err != nil || w.token == "" {
		t.Fatal("cli token", err)
	}
	// The fleet hub the console probes through.
	prev := http.DefaultTransport
	http.DefaultTransport = hubTransport{host: mbtTunnelHost, hub: http.HandlerFunc(w.hub), next: prev}
	t.Cleanup(func() { http.DefaultTransport = prev })
	// The fleet bucket's S3 endpoint, for the probe's static-key client.
	w.s3 = &fakeS3{objects: map[string][]byte{}, fail: map[string]int{}}
	s3srv := httptest.NewServer(w.s3)
	t.Cleanup(s3srv.Close)
	t.Setenv("CARLOS_S3_ENDPOINT", s3srv.URL)
	// The instance lease's default-chain client: dummy keys, no files, no
	// metadata service; every request goes to the fake S3 above.
	none := filepath.Join(t.TempDir(), "none")
	for k, v := range map[string]string{"AWS_ACCESS_KEY_ID": "AKIDEXAMPLE", "AWS_SECRET_ACCESS_KEY": "example-secret", "AWS_SESSION_TOKEN": "",
		"AWS_PROFILE": "", "AWS_DEFAULT_PROFILE": "", "AWS_CONFIG_FILE": none, "AWS_SHARED_CREDENTIALS_FILE": none, "AWS_EC2_METADATA_DISABLED": "true"} {
		t.Setenv(k, v)
	}
	w.bucket = release.NewDirStore(t.TempDir())
	return w
}

// obSecretsPub is a deployment secrets public key (CARLOS_SECRETS_PUBKEY).
func obSecretsPub(t *testing.T) string {
	t.Helper()
	k, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(k.PublicKey().Bytes())
}

// api calls a console CLI route as the member.
func (w *oneBoxWorld) api(method, path, body string) (int, []byte) {
	w.t.Helper()
	r, err := http.NewRequest(method, w.ts.URL+path, strings.NewReader(body))
	if err != nil {
		w.t.Fatal(err)
	}
	r.Header.Set("Authorization", "Bearer "+w.token)
	r.Header.Set("Content-Type", "application/json")
	resp, err := w.ts.Client().Do(r)
	if err != nil {
		w.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

type obShow struct {
	Boxes []struct {
		Label, State, Boot string
		LastError          string `json:"last_error"`
		Checks             map[string]struct{ State, Reason string }
	}
	Operation *struct{ State, Outcome string }
}

func (w *oneBoxWorld) show() obShow {
	w.t.Helper()
	code, body := w.api("GET", "/api/cli/fleets/"+obAccount+"/shop", "")
	var out obShow
	if code != 200 || json.Unmarshal(body, &out) != nil {
		w.t.Fatalf("show: %d %s", code, body)
	}
	return out
}

func (w *oneBoxWorld) pass(at time.Time) {
	w.t.Helper()
	if err := w.srv.RunManagedFleetsPass(w.ctx, at); err != nil {
		w.t.Fatalf("worker pass: %v", err)
	}
}

// createAndLaunch creates the fleet through the CLI door and runs the
// worker until the box is launched; it returns the user data.
func (w *oneBoxWorld) createAndLaunch() string {
	w.t.Helper()
	body := fmt.Sprintf(`{"name":"shop","managed":true,"region":"eu-west-1","size":"large","boxes":1,"request_id":%q}`, strings.Repeat("a", 22))
	if code, out := w.api("POST", "/api/cli/fleets/"+obAccount+"/new", body); code != 202 && code != 200 {
		w.t.Fatalf("create: %d %s", code, out)
	}
	w.pass(w.now)
	w.cloud.mu.Lock()
	defer w.cloud.mu.Unlock()
	if len(w.cloud.specs) != 1 {
		w.t.Fatalf("launches: %d", len(w.cloud.specs))
	}
	return w.cloud.specs[0].UserData
}

// bootBox lays the box's disk out as cloud-init and the seed script leave
// it (the seed fetched through the console's seed door and checked against
// the frozen digest), then runs the production managed boot once.
func (w *oneBoxWorld) bootBox(userData string) {
	t := w.t
	t.Helper()
	in, err := managedboot.DecodeLaunchInput([]byte(boottest.Heredoc(userData, "BOOTINPUT")))
	if err != nil {
		t.Fatal("boot input:", err)
	}
	seedReq := strings.TrimSpace(boottest.Heredoc(userData, "SEEDREQUEST"))
	code, seed := w.post("/api/fleet/enrol/seed", seedReq)
	sum := sha256.Sum256(seed)
	if code != 200 || hex.EncodeToString(sum[:]) != in.Frozen.SeedSHA256 {
		t.Fatalf("seed door: %d", code)
	}
	f := newMBFixture(t)
	f.in = in
	input, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	f.write(managedboot.BootInputPath, append(input, '\n'), 0o600)
	f.write(managedboot.SeedRequestPath, []byte(seedReq+"\n"), 0o600)
	f.write("/var/lib/carlos-managed-boot/seed", seed, 0o700)
	for _, p := range []string{"user-data.txt", "user-data.txt.i", "scripts/part-001", "obj.pkl"} {
		f.write("/var/lib/cloud/instances/i-0abc/"+p, []byte(userData), 0o600)
	}
	f.client = w.ts.Client()
	f.dir = w.store
	f.store.Store = w.store
	f.openStoreFn = func(env map[string]string) (release.Store, error) {
		if env["CARLOS_TUNNEL_URL"] != "https://"+mbtTunnelHost || len(env["CARLOS_TUNNEL_TOKEN"]) != 64 {
			return nil, errors.New("store door opened without the committed tunnel")
		}
		return w.store, nil
	}
	f.fleetStore = func(context.Context, map[string]string) (release.Store, error) { return w.bucket, nil }
	w.box = f
	if err = f.boot(""); err != nil {
		t.Fatalf("managed boot: %v (crumbs %v, logs %v)", err, f.crumbs, f.logs)
	}
}

func (w *oneBoxWorld) post(path, body string) (int, []byte) {
	w.t.Helper()
	resp, err := w.ts.Client().Post(w.ts.URL+path, "application/json", strings.NewReader(body))
	if err != nil {
		w.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

// hostEnv is the box's committed host.env.
func (w *oneBoxWorld) hostEnv() map[string]string {
	w.t.Helper()
	raw, err := os.ReadFile(w.box.path(managedboot.HostEnvPath))
	if err != nil {
		w.t.Fatal(err)
	}
	env := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for sc.Scan() {
		if k, v, ok := strings.Cut(sc.Text(), "="); ok {
			env[k] = v
		}
	}
	return env
}

// agent is the box's agent after the boot queued its edge: the managed
// join against the root door, the prober and the box edge with the join's
// admission hooks, as runAgent wires them.
func (w *oneBoxWorld) agent() {
	t := w.t
	t.Helper()
	st, err := os.Stat(w.box.path(managedboot.RootAdmissionDir))
	if err != nil {
		t.Fatal("root admission directory:", err)
	}
	w.door = obRootDoor{root: w.box.root, owner: managedboot.RootOwner{UID: os.Getuid(), GID: int(st.Sys().(*syscall.Stat_t).Gid)}}
	w.join = newManagedJoinAt(context.Background(), w.box.root, w.door, func(string, ...any) {})
	if w.join == nil || w.join.refused || !w.join.Joining() {
		t.Fatalf("join: %+v", w.join)
	}
	env := w.hostEnv()
	p := managedProberFor(w.join)
	p.getenv = func(k string) string { return env[k] }
	p.readCreds = func() ([]byte, error) { return os.ReadFile(w.box.path(managedboot.CredentialsPath)) }
	w.reg = openTestRegistry(t)
	// The production start path's backend as the agent configures it on a
	// fleet box: the pools this box serves and the fleet bucket the
	// instance lease lives in (host.env), reached through the fake S3.
	w.eb = &activator.ExecBackend{
		ServedPools: func() edgesfile.PoolEvidence { return edgesfile.PoolEvidence(`["shop"]`) },
		Cfg:         activator.Config{Bucket: env["CARLOS_HIBERNATE_BUCKET"], Region: env["CARLOS_HIBERNATE_REGION"], Prefix: env["CARLOS_HIBERNATE_PREFIX"]},
	}
	w.svc = activator.New(activator.Config{}, w.eb, w.reg)
	if w.edge, err = edge.New(w.reg, w.svc); err != nil {
		t.Fatal(err)
	}
	w.join.bind(w.svc, w.eb)(w.edge)
	edge.WithManagedProbe(p)(w.edge)
}

// heartbeat is the agent's status tick: the box's own key status file read
// by managedKeyHeartbeat, published to the console's store.
func (w *oneBoxWorld) heartbeat(at time.Time) string {
	w.t.Helper()
	prevRoot, prevOwner := managedKeyStatusRoot, managedKeyStatusOwner
	managedKeyStatusRoot, managedKeyStatusOwner = w.box.root, os.Getuid()
	key := managedKeyHeartbeat()
	managedKeyStatusRoot, managedKeyStatusOwner = prevRoot, prevOwner
	beat, _ := json.Marshal(status.Box{Label: "box-1", GeneratedAt: at, ManagedKey: key, Metrics: &status.BoxMetrics{Release: w.stable, RootfsReady: true, Tunnel: "connected"}})
	k := "fleets/shop/status/boxes/box-1.json"
	_, etag, _ := w.store.Get(w.ctx, k)
	if _, err := w.store.Put(w.ctx, k, beat, etag); err != nil {
		w.t.Fatal(err)
	}
	return key
}

// hub checks the console's signature as the fleet hub does (the request's
// own channel, the mirrored mesh key, ±30 s), delivers the probe to the box
// over its tunnel marker, and attests the channel on an exact echo.
func (w *oneBoxWorld) hub(rw http.ResponseWriter, r *http.Request) {
	w.hubHits++
	body, _ := io.ReadAll(io.LimitReader(r.Body, managedboot.MaxProbeRequest+1))
	req, err := managedboot.ParseProbeRequest(body)
	cur, _, kerr := edgeproof.LoadKeys(r.Context(), w.store)
	auth := r.Header.Get(edge.FleetProbeAuthHeader)
	ts, _, _ := strings.Cut(auth, ":")
	sec, _ := strconv.ParseInt(ts, 10, 64)
	if r.URL.Path != edge.FleetProbePath || err != nil || kerr != nil || auth != edge.SignFleetProbe(cur, nil, req.Channel(), body, time.Unix(sec, 0)) {
		rw.WriteHeader(http.StatusUnauthorized)
		return
	}
	if w.edge == nil {
		rw.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	br := httptest.NewRequest(http.MethodPost, "https://"+mbtTunnelHost+"/__carlos/managed-probe", bytes.NewReader(body))
	br.Header.Set(tunnelclient.ManagedProbeHeader, "1")
	bw := httptest.NewRecorder()
	tunnelclient.Mark(w.edge).ServeHTTP(bw, br)
	reply, err := managedboot.ParseProbeReply(bw.Body.Bytes())
	if bw.Code != 200 || err != nil || !reply.Echoes(req) {
		rw.WriteHeader(http.StatusBadGateway)
		return
	}
	rw.Header().Set(edge.FleetProbeChannelHeader, req.Channel())
	rw.Write(bw.Body.Bytes())
}

// shopRecord is the native app placed on the fleet, in the deployment
// store the box reads through its store door.
func (w *oneBoxWorld) shopRecord() provision.Record {
	w.t.Helper()
	if _, _, err := w.store.Get(w.ctx, "accounts/"+obAccount+"/account.json"); errors.Is(err, os.ErrNotExist) {
		if _, err = w.store.Put(w.ctx, "accounts/"+obAccount+"/account.json", []byte(`{"id":42,"sqid":"`+obAccount+`","name":"shop","created_at":"2026-11-09T00:00:00Z"}`), ""); err != nil {
			w.t.Fatal(err)
		}
	}
	if err := provision.PutManifest(w.ctx, w.store, obAccount, "shop", provision.Manifest{Schema: 1, App: "shop", Domain: "example.com", Pool: "shop"}); err != nil {
		w.t.Fatal(err)
	}
	rec := provision.Record{Schema: 1, Host: "shop.example.com", Slug: "shop", App: "shop", Account: obAccount, Pool: "shop", Region: "fleet/shop", Channel: "stable", CreatedAt: time.Now().UTC()}
	if err := provision.CreateRecord(w.ctx, w.store, rec); err != nil {
		w.t.Fatal(err)
	}
	return rec
}

func (w *oneBoxWorld) reconcile() {
	w.t.Helper()
	cfg := provision.ReconcileConfig{Region: "fleet/shop", FleetBox: "box-1", Pools: []string{"shop"}, DataDir: "/data", Joining: w.join.Joining, Now: time.Now}
	if err := provision.Reconcile(w.ctx, w.store, w.reg, cfg); err != nil {
		w.t.Fatalf("reconcile: %v", err)
	}
}

// TestManaged2B2OneBox: create → frozen boot → seed → trade → staged →
// key minted and registered → stable installed → edge queued → joining
// heartbeat and probe → six checks → signed ready.json → agent relays →
// root commits → the native shop record reconciles and may start. Nothing
// is placed or allowed to start before root's record.
func TestManaged2B2OneBox(t *testing.T) {
	w := newOneBoxWorld(t)
	userData := w.createAndLaunch()
	w.bootBox(userData)
	f := w.box
	f.assertSucceeded()
	// Staged and installed: credentials, host.env, identity, the stable
	// binary, the fleet key in host.env, its status ok; the edge queued.
	for _, p := range []string{managedboot.CredentialsPath, managedboot.HostEnvPath, managedboot.IdentityPath, mbStableBinary} {
		if !f.exists(p) {
			t.Fatalf("%s not installed", p)
		}
	}
	if bin, _ := os.ReadFile(f.path(mbStableBinary)); !strings.Contains(string(bin), "stable release "+w.stable) {
		t.Fatalf("stable binary %q", bin)
	}
	env := w.hostEnv()
	if env["CARLOS_SECRETS_KEY"] == "" {
		t.Fatal("no fleet key installed")
	}
	if raw, _, err := w.bucket.Get(w.ctx, managedboot.FleetKeyObject); err != nil || len(raw) == 0 {
		t.Fatal("fleet key object not minted", err)
	}
	if n := f.count("systemctl start --no-block carlos-edge.service"); n != 1 {
		t.Fatalf("edge queued %d times", n)
	}
	if out := w.show(); len(out.Boxes) != 1 || out.Boxes[0].State != "joining" {
		t.Fatalf("after trade: %+v", out.Boxes)
	}

	w.agent()
	rec := w.shopRecord()
	// The route Reconcile mints for the record (provision.RouteFor, its one
	// definition): the start attempt made before and after admission.
	rt := provision.RouteFor(rec, "/data", "", false, nil)
	// Joining: nothing placed, nothing may start.
	w.reconcile()
	if got, _ := w.reg.Get(rec.Host); got != nil {
		t.Fatal("placed before root's record")
	}
	w.startRefused(rt)

	// A minute of joining: heartbeat and probe from the box itself.
	at := w.now.Add(time.Minute)
	if key := w.heartbeat(at); key != managedboot.KeyStatusOK {
		t.Fatalf("heartbeat managed_key %q", key)
	}
	w.pass(at)
	w.pass(at.Add(10 * time.Second))
	out := w.show()
	if out.Boxes[0].State != "ready" || out.Operation == nil || out.Operation.State != "done" || out.Operation.Outcome != "success" {
		t.Fatalf("console: %+v %+v", out.Boxes, out.Operation)
	}
	for name, c := range out.Boxes[0].Checks {
		if c.State != "pass" {
			t.Fatalf("check %s: %+v", name, c)
		}
	}
	if w.hubHits == 0 || len(w.s3.objects) != 0 {
		t.Fatalf("probe: %d hub requests, %d objects left", w.hubHits, len(w.s3.objects))
	}
	// Still joining until the agent relays and root commits.
	w.reconcile()
	if got, _ := w.reg.Get(rec.Host); got != nil || !w.join.Joining() {
		t.Fatal("placed before root's record")
	}
	w.startRefused(rt)

	// The agent's ready leg: one read through the store door, relayed to
	// root, which verifies and commits.
	if !w.join.readyLeg(w.ctx, w.store, time.Now(), 1, true) {
		t.Fatal("ready leg did not admit")
	}
	if managed, admitted, err := w.door.ManagedAdmission(w.ctx); !managed || !admitted || err != nil {
		t.Fatalf("root admission: %v %v %v", managed, admitted, err)
	}
	if !f.exists(managedboot.AdmittedMarker) {
		t.Fatal("no admitted marker")
	}
	w.reconcile()
	got, err := w.reg.Get(rec.Host)
	if err != nil || got == nil || !got.Provisioned {
		t.Fatalf("shop not placed after admission: %+v %v", got, err)
	}
	if !w.svc.TenantAdmitted() || !w.eb.TenantStartAllowed(*got) {
		t.Fatal("start still refused after admission")
	}
	if got.Host != rt.Host || got.Pool != rt.Pool || got.Provisioned != rt.Provisioned || got.Kind != rt.Kind {
		t.Fatalf("minted route %+v differs from the attempted one %+v", got, rt)
	}
	// The same start attempt now reaches the start boundary and succeeds:
	// the instance's single-writer lease is taken in the fleet bucket.
	w.s3.take()
	l, err := w.eb.Acquire(w.ctx, *got)
	if err != nil || l == nil {
		t.Fatalf("start after admission: %v", err)
	}
	if calls := w.s3.take(); len(calls) == 0 {
		t.Fatal("the start path never reached the lease")
	}
	if err = l.Release(w.ctx); err != nil {
		t.Fatal(err)
	}
}

// startRefused is the workload-start invariant on a joining box: the start
// attempt is refused with ErrTenantAdmission and never reaches the lease
// (no fleet-bucket request), so no instance can start before root's record.
func (w *oneBoxWorld) startRefused(rt registry.Route) {
	w.t.Helper()
	w.s3.take()
	if l, err := w.eb.Acquire(w.ctx, rt); l != nil || !errors.Is(err, activator.ErrTenantAdmission) {
		w.t.Fatalf("start allowed while joining: %v", err)
	}
	if calls := w.s3.take(); len(calls) != 0 {
		w.t.Fatalf("a joining box reached the start boundary: %v", calls)
	}
}

// TestManaged2B2KeyFailureStatus: the fleet bucket already holds a malformed
// key object. The box's real key step loads it, installs no key and records
// object_invalid; the agent's heartbeat carries it; the console fails
// storage with the key reason, writes no ready object, and the deadline
// cleans the box up with its one console-output read.
func TestManaged2B2KeyFailureStatus(t *testing.T) {
	w := newOneBoxWorld(t)
	userData := w.createAndLaunch()
	if _, err := w.bucket.Put(w.ctx, managedboot.FleetKeyObject, []byte(`{"schema":1,"fleet":"shop","public":"not a key"}`), ""); err != nil {
		t.Fatal(err)
	}
	w.bootBox(userData)
	if env := w.hostEnv(); env["CARLOS_SECRETS_KEY"] != "" {
		t.Fatal("a key was installed from a malformed object")
	}
	w.agent()
	at := w.now.Add(time.Minute)
	if key := w.heartbeat(at); key != managedboot.KeyStatusObjectInvalid {
		t.Fatalf("heartbeat managed_key %q", key)
	}
	w.pass(at)
	out := w.show()
	if out.Boxes[0].State != "joining" || out.Boxes[0].Checks["storage"].State != "fail" || !strings.Contains(out.Boxes[0].Checks["storage"].Reason, "is not valid") {
		t.Fatalf("show: %+v", out.Boxes)
	}
	if _, _, err := w.store.Get(w.ctx, "fleets/shop/boxes/box-1/ready.json"); err == nil {
		t.Fatal("ready object written for a box whose key failed")
	}
	if !w.join.Joining() {
		t.Fatal("admitted")
	}
	deadline := w.now.Add(20 * time.Minute)
	w.pass(deadline)
	w.pass(deadline.Add(15 * time.Second))
	out = w.show()
	if out.Boxes[0].LastError != "managed_readiness_timeout" || w.cloud.Calls()["ConsoleOutput"] != 1 || w.cloud.Calls()["Terminate"] != 1 || out.Boxes[0].Boot == "" {
		t.Fatalf("deadline: %+v %v", out.Boxes, w.cloud.Calls())
	}
}
