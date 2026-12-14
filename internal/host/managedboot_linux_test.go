//go:build linux

package host

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/hostenv"
	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rootaws"
)

const (
	mbtToken       = "5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e"
	mbtTunnelToken = "7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a"
	mbtSecret      = "SECRETsentinelSECRETsentinel0123456789ab"
	mbtKeyID       = "AKIAEXAMPLEKEY000001"
	mbtOp          = "0123456789abcdef0123456789abcdef"
	mbtTunnelHost  = "tunnel.example.com"
)

// mbCountingStore counts every read the box makes of the store door.
type mbCountingStore struct {
	release.Store
	mu       sync.Mutex
	gets     int
	pointers int // reads of the stable pointer alone
}

func (c *mbCountingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	c.mu.Lock()
	c.gets++
	if key == release.SystemPointerKey("router", "stable") {
		c.pointers++
	}
	c.mu.Unlock()
	return c.Store.Get(ctx, key)
}

func (c *mbCountingStore) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gets
}

// mbFixture is a fake root, a fake console and a fake store door for one
// managed box across any number of boots.
type mbFixture struct {
	t       *testing.T
	root    string
	in      managedboot.LaunchInput
	priv    ed25519.PrivateKey
	dir     *release.DirStore
	store   *mbCountingStore
	srv     *httptest.Server
	binary  []byte
	start   time.Time
	clock   time.Time
	nftAt   time.Time // the firewall table exists from this time on
	nftNone bool      // it never does

	mu        sync.Mutex
	used      bool
	enrolN    int
	requests  []managedboot.EnrolRequest
	enrol     func(w http.ResponseWriter, n int) bool // overrides one call when it returns true
	reply     managedboot.EnrolReply
	calls     []string
	crumbs    []string
	bootEnv   [][]string
	atExec    func()
	errs      []string
	sleptFor  time.Duration
	failCheck func() string
	devs      map[string]uint64 // st_dev overrides by absolute path
	client    *http.Client      // overrides the console client
	cancel    bool              // a stop arrives during the first sleep
	logs      []string
	// fleetStore and keyDoor run the fleet secrets key step (Task 4):
	// the fleet bucket and the console's managed key door. nil skips it.
	fleetStore func(ctx context.Context, env map[string]string) (release.Store, error)
	keyDoor    http.HandlerFunc
	// openStoreFn replaces the store door check, for a box enrolled by a
	// real console whose tunnel token the fixture cannot know.
	openStoreFn func(env map[string]string) (release.Store, error)
	// onSleep runs after each fake sleep, at the clock it left: what the
	// rest of the deployment does while the box waits.
	onSleep func(now time.Time)
}

func newMBFixture(t *testing.T) *mbFixture {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	f := &mbFixture{t: t, root: t.TempDir(), priv: priv, dir: release.NewDirStore(t.TempDir()), binary: []byte("#!/bin/true stable release v0.35.1\n")}
	f.store = &mbCountingStore{Store: f.dir}
	f.start = time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	f.clock = f.start
	f.nftAt = f.start
	f.srv = httptest.NewTLSServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	f.in = managedboot.LaunchInput{
		Frozen: managedboot.Frozen{
			Format:        managedboot.FormatV1,
			ConsoleOrigin: f.srv.URL,
			TunnelHost:    mbtTunnelHost,
			ReleasePubkey: base64.StdEncoding.EncodeToString(pub),
			SeedVersion:   "v0.35.0",
			SeedKey:       "bootstrap/router/v0.35.0/carlos-linux-arm64",
			SeedSHA256:    strings.Repeat("ab", 32),
		},
		Fleet: "shop", Label: "box-1", Op: mbtOp, Token: mbtToken,
		Expires: f.start.Add(30 * time.Minute),
	}
	if err := f.in.Validate(); err != nil {
		t.Fatalf("fixture input: %v", err)
	}
	f.reply = managedboot.EnrolReply{Fleet: "shop", Label: "box-1", TunnelURL: "https://" + mbtTunnelHost, TunnelToken: mbtTunnelToken,
		Credentials: managedboot.EnrolCredentials{ID: mbtKeyID, Secret: []byte(mbtSecret)}, Joining: true,
		Bucket: "carlos-fleet-shop", BucketRegion: "eu-west-1", Operation: mbtOp}
	// What cloud-init and the seed script leave behind.
	input, err := json.Marshal(f.in)
	if err != nil {
		t.Fatal(err)
	}
	f.mkdir("/var/lib/carlos-managed-boot", 0o700)
	f.write(managedboot.BootInputPath, append(input, '\n'), 0o600)
	f.write(managedboot.SeedRequestPath, []byte(`{"token":"`+mbtToken+`"}`+"\n"), 0o600)
	f.write("/var/lib/carlos-managed-boot/seed", []byte("seed binary"), 0o700)
	f.write("/etc/systemd/system/carlos-managed-boot.service.d/10-enrol.conf", []byte("[Unit]\nWants=network-online.target\nAfter=network-online.target\n"), 0o644)
	userData := "#!/bin/sh\nput boot-input <<'X'\n" + string(input) + "\nX\n"
	for _, p := range []string{"user-data.txt", "user-data.txt.i", "scripts/part-001", "obj.pkl"} {
		f.write("/var/lib/cloud/instances/i-0abc/"+p, []byte(userData), 0o600)
	}
	if err := os.Symlink("instances/i-0abc", filepath.Join(f.root, "var/lib/cloud/instance")); err != nil {
		t.Fatal(err)
	}
	f.write("/var/lib/cloud/instances/i-0abc/sem/config_scripts_user", []byte("ran\n"), 0o644)
	f.write("/run/cloud-init/instance-data.json", []byte(`{"v1":{"instance_id":"i-0abc"}}`), 0o644)
	f.write("/var/log/cloud-init-output.log", []byte("CARLOS_BOOT:seed_verified\n"), 0o644)
	f.publish(f.binary, "router", "stable", "linux-arm64", f.priv)
	return f
}

func (f *mbFixture) path(abs string) string { return filepath.Join(f.root, abs) }

func (f *mbFixture) mkdir(abs string, mode os.FileMode) {
	f.t.Helper()
	if err := os.MkdirAll(f.path(abs), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Chmod(f.path(abs), mode); err != nil {
		f.t.Fatal(err)
	}
}

func (f *mbFixture) write(abs string, body []byte, mode os.FileMode) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(f.path(abs)), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(f.path(abs), body, mode); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Chmod(f.path(abs), mode); err != nil {
		f.t.Fatal(err)
	}
}

func (f *mbFixture) exists(abs string) bool {
	_, err := os.Lstat(f.path(abs))
	return err == nil
}

// publish promotes v0.35.1 on channel with body as its platform artifact.
func (f *mbFixture) publish(body []byte, component, channel, platform string, key ed25519.PrivateKey) {
	f.publishSigned(body, body, component, channel, platform, key)
}

// fresh replaces the store door's contents with an empty store.
func (f *mbFixture) fresh() {
	f.dir = release.NewDirStore(f.t.TempDir())
	f.store.Store = f.dir
}

// publishSigned stores body but signs the digest of signed.
func (f *mbFixture) publishSigned(body, signed []byte, component, channel, platform string, key ed25519.PrivateKey) {
	f.t.Helper()
	ctx := context.Background()
	version := "v0.35.1"
	sum := sha256.Sum256(signed)
	art := release.SystemArtifact{Key: release.SystemArtifactKey(version, platform), SHA256: hex.EncodeToString(sum[:])}
	rel := release.SystemRelease{Version: version, ReleaseTag: version, Artifacts: map[string]release.SystemArtifact{platform: art}}
	if _, err := f.dir.Put(ctx, art.Key, body, ""); err != nil {
		f.t.Fatal(err)
	}
	if _, err := release.PromoteSystem(ctx, f.dir, release.RootSigner(key), component, channel, rel, release.SystemPromoteOptions{}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *mbFixture) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == managedboot.FleetKeyPath && f.keyDoor != nil {
		f.keyDoor(w, r)
		return
	}
	if r.URL.Path != managedboot.EnrolPath || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	var req managedboot.EnrolRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		w.WriteHeader(400)
		return
	}
	f.mu.Lock()
	f.enrolN++
	n := f.enrolN
	f.requests = append(f.requests, req)
	override := f.enrol
	f.mu.Unlock()
	if override != nil && override(w, n) {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.used || req.Token != mbtToken || !req.DataDirEmpty || req.DataDirEntries != 0 {
		f.used = true
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"enrolment token is invalid or unavailable"}`))
		return
	}
	f.used = true
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(f.reply)
}

// consume marks the token used without answering: the reply is lost.
func (f *mbFixture) consume() {
	f.mu.Lock()
	f.used = true
	f.mu.Unlock()
}

func (f *mbFixture) log(s string) {
	f.mu.Lock()
	f.calls = append(f.calls, s)
	f.mu.Unlock()
}

// boot is one boot: a fresh process over the same disk.
func (f *mbFixture) boot(crashAt string) error {
	f.t.Helper()
	raw, err := os.ReadFile(f.path(managedboot.BootInputPath))
	if err != nil {
		f.t.Fatal(err)
	}
	in, _, err := managedboot.DecodeBootInput(raw)
	if err != nil {
		f.t.Fatalf("boot input: %v", err)
	}
	client := f.srv.Client()
	if f.client != nil {
		client = f.client
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m := &managedBoot{
		root: f.root, uid: os.Getuid(), gid: os.Getgid(), serviceGID: os.Getgid(),
		http: client,
		dev: func(path string) (uint64, error) {
			rel, _ := filepath.Rel(f.root, path)
			if d, ok := f.devs["/"+rel]; ok {
				return d, nil
			}
			return mbDev(path)
		},
		now: func() time.Time { f.mu.Lock(); defer f.mu.Unlock(); return f.clock },
		sleep: func(ctx context.Context, d time.Duration) error {
			f.mu.Lock()
			f.clock = f.clock.Add(d)
			f.sleptFor += d
			stop, now, after := f.cancel, f.clock, f.onSleep
			f.mu.Unlock()
			if after != nil {
				after(now)
			}
			if stop {
				cancel()
				return ctx.Err()
			}
			return nil
		},
		jitter: func() time.Duration { return 7 * time.Second },
		run: func(ctx context.Context, argv []string, env []string) error {
			switch {
			case argv[0] == mbNft:
				f.mu.Lock()
				ready := !f.nftNone && !f.clock.Before(f.nftAt)
				f.mu.Unlock()
				if !ready {
					return errors.New("no such table")
				}
				return nil
			case argv[0] == "/usr/bin/systemctl":
				f.log("systemctl " + strings.Join(argv[1:], " "))
				return nil
			case len(argv) == 2 && argv[0] == f.path(mbStableBinary) && argv[1] == "bootstrap":
				f.mu.Lock()
				f.bootEnv = append(f.bootEnv, append([]string(nil), env...))
				check := f.failCheck
				f.mu.Unlock()
				if check != nil {
					if msg := check(); msg != "" {
						f.mu.Lock()
						f.errs = append(f.errs, msg)
						f.mu.Unlock()
					}
				}
				f.log("bootstrap")
				// Bootstrap writes the units and creates /data.
				f.write("/etc/systemd/system/carlos-app@.service", []byte("[Service]\n"), 0o644)
				f.mkdir("/data", 0o750)
				return nil
			}
			f.t.Errorf("unexpected exec %v", argv)
			return errors.New("unexpected exec")
		},
		breadcrumb: func(code string) {
			f.mu.Lock()
			f.crumbs = append(f.crumbs, code)
			f.mu.Unlock()
		},
		logf: func(format string, args ...any) {
			f.mu.Lock()
			f.logs = append(f.logs, fmt.Sprintf(format, args...))
			f.mu.Unlock()
		},
		openStore: func(env map[string]string) (release.Store, error) {
			if f.openStoreFn != nil {
				return f.openStoreFn(env)
			}
			if env["CARLOS_TUNNEL_URL"] != "https://"+mbtTunnelHost || env["CARLOS_TUNNEL_TOKEN"] != mbtTunnelToken {
				return nil, errors.New("store door opened without the committed tunnel")
			}
			return f.store, nil
		},
		beforeExec: f.atExec,
		fleetStore: f.fleetStore,
	}
	m.systemctl = func(ctx context.Context, args ...string) error {
		if !f.exists(mbEnrolDropIn) && !f.exists(mbCompleteMarker) {
			f.mu.Lock()
			f.errs = append(f.errs, "enrol drop-in removed before the complete marker")
			f.mu.Unlock()
		}
		return m.run(ctx, append([]string{"/usr/bin/systemctl"}, args...), mbCleanEnv)
	}
	if crashAt != "" {
		m.crash = func(step string) error {
			if step == crashAt {
				return errManagedBootHalted
			}
			return nil
		}
	}
	err = m.Run(ctx, in)
	f.mu.Lock()
	errs := f.errs
	f.errs = nil
	f.mu.Unlock()
	for _, e := range errs {
		f.t.Error(e)
	}
	return err
}

func (f *mbFixture) count(prefix string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if strings.HasPrefix(c, prefix) {
			n++
		}
	}
	return n
}

func (f *mbFixture) lastCrumb() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.crumbs) == 0 {
		return ""
	}
	return f.crumbs[len(f.crumbs)-1]
}

func (f *mbFixture) enrols() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.enrolN
}

// assertNothingStaged: no credential, host.env or commit survives, nothing
// ran and the edge was never queued.
func (f *mbFixture) assertNothingStaged() {
	f.t.Helper()
	for _, p := range []string{mbCommittedDir, managedboot.HostEnvPath, managedboot.CredentialsPath, managedboot.IdentityPath, mbCompleteMarker} {
		if f.exists(p) {
			f.t.Errorf("%s exists", p)
		}
	}
	entries, _ := os.ReadDir(f.path(managedboot.BootDir))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), mbStagingPrefix) {
			f.t.Errorf("staging %s survives", e.Name())
		}
	}
	if n := f.count("bootstrap"); n != 0 {
		f.t.Errorf("bootstrap ran %d times", n)
	}
	if n := f.count("systemctl start"); n != 0 {
		f.t.Errorf("edge start queued %d times", n)
	}
	f.assertNotAdmitted()
}

func (f *mbFixture) assertNotAdmitted() {
	f.t.Helper()
	if f.exists(managedboot.AdmittedMarker) {
		f.t.Error("an admission marker exists")
	}
}

func (f *mbFixture) assertSucceeded() {
	f.t.Helper()
	// The complete path emits no breadcrumb, so the last may be the
	// first boot's; it is never a failure.
	last := f.lastCrumb()
	if !f.exists(mbCompleteMarker) || f.exists(mbEnrolDropIn) || last == managedboot.CodeBootstrapFailed || last == managedboot.CodeEnrolFailed {
		f.t.Errorf("boot did not complete: crumbs %v", f.crumbs)
	}
	if n := f.count("systemctl start --no-block carlos-edge.service"); n != 1 {
		f.t.Errorf("edge queued %d times, want 1", n)
	}
	f.assertNotAdmitted()
}

func TestManagedBootFirewallOrdering(t *testing.T) {
	script, err := managedboot.RenderUserData(newMBFixture(t).in)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"[Unit]\nRequires=nftables.service\nAfter=nftables.service cloud-init.service cloud-init-network.service\n", "[Unit]\nWants=network-online.target\nAfter=network-online.target\n"} {
		if !strings.Contains(script, want) {
			t.Errorf("unit text lacks %q", want)
		}
	}
	t.Run("table appears after 5 s", func(t *testing.T) {
		f := newMBFixture(t)
		f.nftAt = f.start.Add(5 * time.Second)
		if err := f.boot(""); err != nil {
			t.Fatal(err)
		}
		f.assertSucceeded()
		if f.sleptFor < 5*time.Second || f.sleptFor > 6*time.Second {
			t.Errorf("waited %v", f.sleptFor)
		}
	})
	t.Run("table never appears", func(t *testing.T) {
		f := newMBFixture(t)
		f.nftNone = true
		if err := f.boot(""); err == nil {
			t.Fatal("boot passed with no firewall")
		}
		if f.enrols() != 0 || f.store.count() != 0 {
			t.Errorf("network calls with no firewall: enrol %d store %d", f.enrols(), f.store.count())
		}
		if f.sleptFor < mbIMDSWait || f.sleptFor > mbIMDSWait+2*time.Second {
			t.Errorf("waited %v, want about %v", f.sleptFor, mbIMDSWait)
		}
		if f.lastCrumb() != managedboot.CodeBootstrapFailed {
			t.Errorf("crumbs %v", f.crumbs)
		}
		if !f.exists(mbEnrolDropIn) {
			t.Error("enrol drop-in removed on a failed boot")
		}
		f.assertNothingStaged()
	})
}

func TestManagedBootAttestation(t *testing.T) {
	cases := []struct {
		name    string
		prep    func(f *mbFixture)
		empty   bool
		entries int
	}{
		{"absent", func(f *mbFixture) {}, true, 0},
		{"empty dir", func(f *mbFixture) { f.mkdir("/data", 0o755) }, true, 0},
		{"dotfile", func(f *mbFixture) { f.write("/data/.keep", nil, 0o644) }, false, 1},
		{"lost+found", func(f *mbFixture) { f.mkdir("/data/lost+found", 0o700) }, false, 1},
		{"two entries", func(f *mbFixture) { f.write("/data/a", nil, 0o644); f.write("/data/b", nil, 0o644) }, false, 2},
		{"symlink", func(f *mbFixture) {
			f.mkdir("/elsewhere", 0o755)
			if err := os.Symlink("elsewhere", f.path("/data")); err != nil {
				t.Fatal(err)
			}
		}, false, 1},
		{"regular file", func(f *mbFixture) { f.write("/data", []byte("x"), 0o644) }, false, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newMBFixture(t)
			c.prep(f)
			err := f.boot("")
			if len(f.requests) != 1 {
				t.Fatalf("%d trades", len(f.requests))
			}
			if got := f.requests[0]; got.DataDirEmpty != c.empty || got.DataDirEntries != c.entries || got.Token != mbtToken {
				t.Errorf("attested empty=%v entries=%d, want %v %d", got.DataDirEmpty, got.DataDirEntries, c.empty, c.entries)
			}
			if c.empty {
				if err != nil {
					t.Fatal(err)
				}
				f.assertSucceeded()
				return
			}
			if err == nil || f.lastCrumb() != managedboot.CodeEnrolFailed {
				t.Errorf("non-empty /data: err %v crumbs %v", err, f.crumbs)
			}
			f.assertNothingStaged()
		})
	}
}

func TestManagedBootTradeRetry(t *testing.T) {
	t.Run("503 429 transport then 200", func(t *testing.T) {
		f := newMBFixture(t)
		f.enrol = func(w http.ResponseWriter, n int) bool {
			switch n {
			case 1:
				w.Header().Set("Retry-After", "5")
				w.WriteHeader(503)
			case 2:
				w.Header().Set("Retry-After", "60")
				w.WriteHeader(429)
			case 3:
				panic(http.ErrAbortHandler)
			default:
				return false
			}
			return true
		}
		if err := f.boot(""); err != nil {
			t.Fatal(err)
		}
		f.assertSucceeded()
		if f.enrols() != 4 || f.sleptFor != 5*time.Second+60*time.Second+7*time.Second {
			t.Errorf("enrols %d slept %v", f.enrols(), f.sleptFor)
		}
		pending := 0
		for _, c := range f.crumbs {
			if c == managedboot.CodeEnrolPending {
				pending++
			}
		}
		if pending != 1 {
			t.Errorf("enrol_pending %d times", pending)
		}
	})
	t.Run("503 until expiry", func(t *testing.T) {
		f := newMBFixture(t)
		f.enrol = func(w http.ResponseWriter, n int) bool {
			w.Header().Set("Retry-After", "5")
			w.WriteHeader(503)
			return true
		}
		if err := f.boot(""); err == nil || f.lastCrumb() != managedboot.CodeEnrolFailed {
			t.Fatalf("err %v crumbs %v", err, f.crumbs)
		}
		if f.clock.Before(f.in.Expires) || f.clock.After(f.in.Expires) {
			t.Errorf("stopped at %v, expiry %v", f.clock, f.in.Expires)
		}
		if n := f.enrols(); n != 30*60/5 {
			t.Errorf("%d attempts", n)
		}
		f.assertNothingStaged()
	})
	t.Run("403 is terminal", func(t *testing.T) {
		f := newMBFixture(t)
		f.consume()
		if err := f.boot(""); err == nil || f.lastCrumb() != managedboot.CodeEnrolFailed {
			t.Fatalf("err %v crumbs %v", err, f.crumbs)
		}
		if f.enrols() != 1 || f.sleptFor != 0 {
			t.Errorf("enrols %d slept %v", f.enrols(), f.sleptFor)
		}
		f.assertNothingStaged()
	})
	bad := map[string]func(r *managedboot.EnrolReply){
		"wrong fleet":       func(r *managedboot.EnrolReply) { r.Fleet = "other" },
		"wrong label":       func(r *managedboot.EnrolReply) { r.Label = "box-2" },
		"wrong op":          func(r *managedboot.EnrolReply) { r.Operation = strings.Repeat("f", 32) },
		"wrong tunnel":      func(r *managedboot.EnrolReply) { r.TunnelURL = "https://evil.example.com" },
		"http tunnel":       func(r *managedboot.EnrolReply) { r.TunnelURL = "http://" + mbtTunnelHost },
		"not joining":       func(r *managedboot.EnrolReply) { r.Joining = false },
		"no tunnel token":   func(r *managedboot.EnrolReply) { r.TunnelToken = "" },
		"no key id":         func(r *managedboot.EnrolReply) { r.Credentials.ID = "" },
		"no secret":         func(r *managedboot.EnrolReply) { r.Credentials.Secret = nil },
		"secret newline":    func(r *managedboot.EnrolReply) { r.Credentials.Secret = []byte(mbtSecret + "\n[x]") },
		"empty bucket":      func(r *managedboot.EnrolReply) { r.Bucket = "" },
		"empty region":      func(r *managedboot.EnrolReply) { r.BucketRegion = "" },
		"bucket injection":  func(r *managedboot.EnrolReply) { r.Bucket = "a b\nCARLOS_HOST_CLAIM=1" },
		"tunnel token form": func(r *managedboot.EnrolReply) { r.TunnelToken = mbtTunnelToken + "\nX=1" },
	}
	for name, mutate := range bad {
		t.Run(name, func(t *testing.T) {
			f := newMBFixture(t)
			mutate(&f.reply)
			err := f.boot("")
			if err == nil || f.lastCrumb() != managedboot.CodeEnrolFailed {
				t.Fatalf("err %v crumbs %v", err, f.crumbs)
			}
			if f.enrols() != 1 {
				t.Errorf("a refused 200 was traded again: %d", f.enrols())
			}
			if strings.Contains(err.Error(), mbtSecret) || strings.Contains(err.Error(), mbtTunnelToken) || strings.Contains(strings.Join(f.crumbs, " "), mbtSecret) {
				t.Errorf("a secret reached the error or breadcrumbs: %v", err)
			}
			f.assertNothingStaged()
		})
	}
}

func TestManagedBootRebootBoundaries(t *testing.T) {
	t.Run("a before trade", func(t *testing.T) {
		f := newMBFixture(t)
		if err := f.boot("trade"); !errors.Is(err, errManagedBootHalted) {
			t.Fatal(err)
		}
		if f.enrols() != 0 {
			t.Fatal("traded before the crash point")
		}
		if err := f.boot(""); err != nil {
			t.Fatal(err)
		}
		if f.enrols() != 1 {
			t.Errorf("%d trades", f.enrols())
		}
		f.assertSucceeded()
	})
	t.Run("b request sent reply lost", func(t *testing.T) {
		f := newMBFixture(t)
		f.enrol = func(w http.ResponseWriter, n int) bool {
			if n == 1 {
				f.consume()
				panic(http.ErrAbortHandler)
			}
			return false
		}
		if err := f.boot(""); err == nil || f.lastCrumb() != managedboot.CodeEnrolFailed {
			t.Fatalf("err %v crumbs %v", err, f.crumbs)
		}
		f.assertNothingStaged()
		if err := f.boot(""); err == nil || f.lastCrumb() != managedboot.CodeEnrolFailed {
			t.Fatalf("next boot: err %v crumbs %v", err, f.crumbs)
		}
		f.assertNothingStaged()
	})
	t.Run("c staging partially written", func(t *testing.T) {
		f := newMBFixture(t)
		if err := f.boot("staging-partial"); !errors.Is(err, errManagedBootHalted) {
			t.Fatal(err)
		}
		var partial string
		entries, _ := os.ReadDir(f.path(managedboot.BootDir))
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), mbStagingPrefix) {
				partial = e.Name()
			}
		}
		if partial == "" {
			t.Fatal("no partial staging to recover from")
		}
		if err := f.boot(""); err == nil || f.lastCrumb() != managedboot.CodeEnrolFailed {
			t.Fatalf("err %v crumbs %v", err, f.crumbs)
		}
		if f.enrols() != 2 {
			t.Errorf("%d trades", f.enrols())
		}
		f.assertNothingStaged()
	})
	t.Run("d after commit", func(t *testing.T) {
		f := newMBFixture(t)
		if err := f.boot("committed"); !errors.Is(err, errManagedBootHalted) {
			t.Fatal(err)
		}
		if err := f.boot(""); err != nil {
			t.Fatal(err)
		}
		if f.enrols() != 1 {
			t.Errorf("%d trades after a commit", f.enrols())
		}
		f.assertSucceeded()
	})
	for _, step := range []string{"scrubbed", "key", "stable", "bootstrapped", "complete"} {
		t.Run("e after "+step, func(t *testing.T) {
			f := newMBFixture(t)
			if err := f.boot(step); !errors.Is(err, errManagedBootHalted) {
				t.Fatal(err)
			}
			f.assertNotAdmitted()
			before := f.store.count()
			if err := f.boot(""); err != nil {
				t.Fatal(err)
			}
			if f.enrols() != 1 {
				t.Errorf("%d trades", f.enrols())
			}
			if f.store.count() != 2 {
				t.Errorf("store reads %d (before the crash %d), want 2 in all", f.store.count(), before)
			}
			f.assertSucceeded()
		})
	}
}

func TestManagedBootStartPlan(t *testing.T) {
	f := newMBFixture(t)
	if err := f.boot(""); err != nil {
		t.Fatal(err)
	}
	want := []string{"systemctl daemon-reload", "bootstrap", "systemctl daemon-reload", "systemctl start --no-block carlos-edge.service"}
	if !slices.Equal(f.calls, want) {
		t.Errorf("calls %q\nwant %q", f.calls, want)
	}
	if want := []string{managedboot.CodeStableVerified, managedboot.CodeJoining}; !slices.Equal(f.crumbs, want) {
		t.Errorf("crumbs %q, want %q", f.crumbs, want)
	}
	f.calls = nil
	// Every later boot: nothing changed, so no reload; the edge is queued.
	if err := f.boot(""); err != nil {
		t.Fatal(err)
	}
	if want := []string{"systemctl start --no-block carlos-edge.service"}; !slices.Equal(f.calls, want) {
		t.Errorf("complete path calls %q", f.calls)
	}
	t.Run("crash between complete and queueing", func(t *testing.T) {
		f := newMBFixture(t)
		if err := f.boot("complete"); !errors.Is(err, errManagedBootHalted) {
			t.Fatal(err)
		}
		if f.count("systemctl start") != 0 {
			t.Fatal("queued before the crash point")
		}
		f.calls = nil
		if err := f.boot(""); err != nil {
			t.Fatal(err)
		}
		if want := []string{"systemctl daemon-reload", "systemctl start --no-block carlos-edge.service"}; !slices.Equal(f.calls, want) {
			t.Errorf("calls %q", f.calls)
		}
	})
}

func TestManagedBootUpdateReboot(t *testing.T) {
	for _, name := range []string{"updated", "rolled back"} {
		t.Run(name, func(t *testing.T) {
			f := newMBFixture(t)
			if err := f.boot(""); err != nil {
				t.Fatal(err)
			}
			// Task 3 owns this record; the boot must leave it alone.
			f.write(managedboot.AdmittedMarker, []byte("admitted\n"), 0o600)
			bin := f.path(mbStableBinary)
			if name == "updated" {
				f.write(mbStableBinary, []byte("a later signed release"), 0o755)
			} else {
				if err := os.Remove(bin); err != nil {
					t.Fatal(err)
				}
				f.write(mbStableBinary, []byte("carlos.prev restored by recovery"), 0o755)
			}
			// Unreadable: a boot that read it would fail.
			if err := os.Chmod(bin, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(bin, 0o755) })
			f.calls, f.crumbs = nil, nil
			enrols, gets := f.enrols(), f.store.count()
			if err := f.boot(""); err != nil {
				t.Fatal(err)
			}
			if f.enrols() != enrols || f.store.count() != gets {
				t.Errorf("network on the complete path: enrol %d store %d", f.enrols()-enrols, f.store.count()-gets)
			}
			if want := []string{"systemctl start --no-block carlos-edge.service"}; !slices.Equal(f.calls, want) {
				t.Errorf("calls %q", f.calls)
			}
			if b, err := os.ReadFile(f.path(managedboot.AdmittedMarker)); err != nil || string(b) != "admitted\n" {
				t.Errorf("admission record changed: %q %v", b, err)
			}
		})
	}
}

func mbOwner(t *testing.T, path string) (uid, gid int, mode os.FileMode) {
	t.Helper()
	st, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	sys := st.Sys().(*syscall.Stat_t)
	return int(sys.Uid), int(sys.Gid), st.Mode()
}

func TestManagedBootStagingModes(t *testing.T) {
	f := newMBFixture(t)
	if err := f.boot(""); err != nil {
		t.Fatal(err)
	}
	uid, gid := os.Getuid(), os.Getgid()
	for _, c := range []struct {
		path string
		mode os.FileMode
	}{
		{managedboot.HostEnvPath, 0o600},
		{managedboot.CredentialsPath, 0o640},
		{managedboot.IdentityPath, 0o644},
		{managedboot.RootAdmissionDir, os.ModeDir | 0o700},
		{"/etc/carlos", os.ModeDir | 0o755},
		{mbStableBinary, 0o755},
	} {
		u, g, mode := mbOwner(t, f.path(c.path))
		if u != uid || g != gid || mode != c.mode {
			t.Errorf("%s: %d:%d %v, want %d:%d %v", c.path, u, g, mode, uid, gid, c.mode)
		}
	}
	creds, _ := os.ReadFile(f.path(managedboot.CredentialsPath))
	parsed, err := rootaws.ParseStaticCredentials(creds)
	if err != nil || parsed.AccessKeyID != mbtKeyID || parsed.SecretAccessKey != mbtSecret {
		t.Errorf("credentials do not parse back: %v", err)
	}
	raw, _ := os.ReadFile(f.path(managedboot.IdentityPath))
	id, err := managedboot.ParseIdentity(raw)
	if err != nil || id.ReleasePubkey != f.in.Frozen.ReleasePubkey || id.Fleet != "shop" || id.Label != "box-1" || id.Op != mbtOp {
		t.Errorf("identity %+v %v", id, err)
	}
	if entries, err := os.ReadDir(f.path(managedboot.RootAdmissionDir)); err != nil || len(entries) != 0 {
		t.Errorf("admission dir holds %v (%v)", entries, err)
	}
	if f.exists(mbCommittedDir + "/credentials") {
		t.Error("a second copy of the credentials survives in the commit")
	}
	t.Run("carlos-writable path refused", func(t *testing.T) {
		f := newMBFixture(t)
		if err := f.boot("committed"); !errors.Is(err, errManagedBootHalted) {
			t.Fatal(err)
		}
		if err := os.Chmod(f.path("/etc/carlos"), 0o775); err != nil {
			t.Fatal(err)
		}
		if err := f.boot(""); err == nil || f.lastCrumb() != managedboot.CodeBootstrapFailed {
			t.Fatalf("a group-writable /etc/carlos was trusted: %v", err)
		}
		if f.count("bootstrap") != 0 {
			t.Error("bootstrap ran")
		}
	})
}

func TestManagedBootUnitDropIns(t *testing.T) {
	f := newMBFixture(t)
	etc := f.path(mbSystemdDir)
	f.failCheck = func() string {
		for _, u := range managedboot.WorkloadUnits {
			b, err := os.ReadFile(filepath.Join(etc, u+".d", managedboot.AdmissionDropInName))
			if err != nil || string(b) != managedboot.AdmissionDropIn {
				return "no admission drop-in for " + u + " before bootstrap"
			}
		}
		if b, err := os.ReadFile(filepath.Join(etc, managedboot.ControlUnit+".d", managedboot.ControlDropInName)); err != nil || string(b) != managedboot.ControlDropIn {
			return "no control drop-in before bootstrap"
		}
		entries, _ := os.ReadDir(etc)
		for _, e := range entries {
			if !e.IsDir() && slices.Contains(managedboot.WorkloadUnits, e.Name()) {
				return "a workload unit file exists before bootstrap"
			}
		}
		return ""
	}
	if err := f.boot(""); err != nil {
		t.Fatal(err)
	}
	if f.count("bootstrap") != 1 {
		t.Fatal("bootstrap did not run")
	}
	for _, u := range managedboot.MaintenanceUnits {
		if _, err := os.Lstat(filepath.Join(etc, u+".d", managedboot.AdmissionDropInName)); err == nil {
			t.Errorf("maintenance unit %s carries the admission condition", u)
		}
	}
	// Rule 12's admitted condition and rule 21's held one (2c-lite).
	if managedboot.AdmissionDropIn != "[Unit]\nConditionPathExists=/var/lib/carlos-managed-root/admitted\nConditionPathExists=!/var/lib/carlos-managed-root/held\n" {
		t.Errorf("drop-in body %q", managedboot.AdmissionDropIn)
	}
	// The complete path rewrites a deleted and an altered drop-in.
	gone := filepath.Join(etc, "carlos-instance@.service.d", managedboot.AdmissionDropInName)
	altered := filepath.Join(etc, "carlos-app@.socket.d", managedboot.AdmissionDropInName)
	control := filepath.Join(etc, managedboot.ControlUnit+".d", managedboot.ControlDropInName)
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(altered, []byte("[Unit]\nConditionPathExists=\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(control); err != nil {
		t.Fatal(err)
	}
	f.calls = nil
	if err := f.boot(""); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{gone, altered} {
		if b, err := os.ReadFile(p); err != nil || string(b) != managedboot.AdmissionDropIn {
			t.Errorf("%s not restored: %q %v", p, b, err)
		}
	}
	if b, err := os.ReadFile(control); err != nil || string(b) != managedboot.ControlDropIn {
		t.Errorf("control drop-in not restored: %v", err)
	}
	if want := []string{"systemctl daemon-reload", "systemctl start --no-block carlos-edge.service"}; !slices.Equal(f.calls, want) {
		t.Errorf("calls %q", f.calls)
	}
	// Present and exact: zero writes.
	st, _ := os.Stat(altered)
	f.calls = nil
	if err := f.boot(""); err != nil {
		t.Fatal(err)
	}
	if st2, _ := os.Stat(altered); !st2.ModTime().Equal(st.ModTime()) || !os.SameFile(st, st2) {
		t.Error("an exact drop-in was rewritten")
	}
	if want := []string{"systemctl start --no-block carlos-edge.service"}; !slices.Equal(f.calls, want) {
		t.Errorf("calls %q", f.calls)
	}
}

func TestManagedUnitClassification(t *testing.T) {
	entries, err := fs.ReadDir(unitsFS, "units")
	if err != nil {
		t.Fatal(err)
	}
	embedded := map[string]bool{}
	var names []string
	for _, e := range entries {
		embedded[e.Name()] = true
		names = append(names, e.Name())
		n := 0
		if slices.Contains(managedboot.WorkloadUnits, e.Name()) {
			n++
		}
		if slices.Contains(managedboot.MaintenanceUnits, e.Name()) {
			n++
		}
		if n != 1 {
			t.Errorf("unit %s is classified %d times, want exactly once (WorkloadUnits or MaintenanceUnits)", e.Name(), n)
		}
	}
	// Default-gated: the maintenance list is the allowlist, and what is
	// gated is everything else. WorkloadUnits documents exactly that set.
	gated, err := managedboot.GatedUnits(names, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := slices.Clone(managedboot.WorkloadUnits)
	slices.Sort(want)
	if !slices.Equal(gated, want) {
		t.Errorf("gated %v, WorkloadUnits %v", gated, want)
	}
	if g, _ := managedboot.GatedUnits([]string{"carlos-future-thing@.service", "carlos-edge.service"}, nil); !slices.Equal(g, []string{"carlos-future-thing@.service"}) {
		t.Errorf("a template a later binary adds is not gated by default: %v", g)
	}
	// Every workload unit is a template except the two inference units:
	// singletons that run no tenant code, gated until admission because a
	// joining box is no gateway (inference design §5.1).
	singletons := map[string]bool{"carlos-inference.service": true, "carlos-inference-litestream.service": true}
	for u := range singletons {
		if !slices.Contains(managedboot.WorkloadUnits, u) {
			t.Errorf("%s is not in WorkloadUnits, so a managed box would run it before admission", u)
		}
	}
	for _, u := range managedboot.WorkloadUnits {
		if !singletons[u] && !strings.HasSuffix(u, "@.service") && !strings.HasSuffix(u, "@.socket") {
			t.Errorf("workload unit %s is not a template", u)
		}
		if !embedded[u] {
			t.Errorf("workload unit %s is not embedded", u)
		}
	}
	for _, u := range managedboot.MaintenanceUnits {
		if !embedded[u] && u != "carlos-managed-boot.service" {
			t.Errorf("maintenance unit %s is not embedded", u)
		}
	}
	for _, u := range []string{"carlos-edge.service", "carlos-instance-control.socket", "../x.service", "a b.service", "carlos-.service", "carlos-instance-.service", "shop-.socket", "x.timer"} {
		if _, err := managedboot.GatedUnits(nil, []string{u}); err == nil {
			t.Errorf("named unit %q accepted", u)
		}
	}
	if g, err := managedboot.GatedUnits(nil, []string{"shop-worker.service"}); err != nil || !slices.Equal(g, []string{"shop-worker.service"}) {
		t.Fatalf("named unit: %v %v", g, err)
	}
}

// filesHolding lists every regular file under root that holds needle.
func filesHolding(t *testing.T, root string, needle string) []string {
	t.Helper()
	var hits []string
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		if b, err := os.ReadFile(path); err == nil && bytes.Contains(b, []byte(needle)) {
			rel, _ := filepath.Rel(root, path)
			hits = append(hits, "/"+rel)
		}
		return nil
	})
	return hits
}

func TestManagedBootScrub(t *testing.T) {
	f := newMBFixture(t)
	// An oversized log holding the token across a scan-chunk boundary, and
	// an oversized clean file beside it.
	big := bytes.Repeat([]byte("x"), 18<<20)
	at := mbReadBoundary(17, len(mbtToken)) - len(mbtToken)/2
	if at <= 16<<20 {
		t.Fatalf("token at %d is not beyond 16 MiB", at)
	}
	copy(big[at:], mbtToken)
	f.write("/var/log/cloud-init.log", big, 0o644)
	f.write("/var/lib/cloud/instances/i-0abc/big-clean.dat", bytes.Repeat([]byte("y"), 17<<20), 0o600)
	if err := f.boot(""); err != nil {
		t.Fatal(err)
	}
	// obj.pkl is cloud-init's datasource cache: removing it makes
	// cloud-init rediscover and write every copy again, so it stays.
	if hits := filesHolding(t, f.root, mbtToken); !slices.Equal(hits, []string{"/var/lib/cloud/instances/i-0abc/obj.pkl"}) {
		t.Errorf("the enrolment token survives in %v", hits)
	}
	if hits := filesHolding(t, f.root, mbtSecret); !slices.Equal(hits, []string{managedboot.CredentialsPath}) {
		t.Errorf("the secret is in %v, want only the credentials", hits)
	}
	if hits := filesHolding(t, f.root, mbtTunnelToken); !slices.Equal(hits, []string{managedboot.HostEnvPath}) {
		t.Errorf("the tunnel token is in %v, want only host.env", hits)
	}
	raw, _ := os.ReadFile(f.path(managedboot.BootInputPath))
	in, scrubbed, err := managedboot.DecodeBootInput(raw)
	want := f.in
	want.Token = ""
	if err != nil || !scrubbed || in != want {
		t.Errorf("boot input after the scrub: %+v scrubbed=%v %v", in, scrubbed, err)
	}
	for _, p := range []string{managedboot.SeedRequestPath, "/var/lib/cloud/instances/i-0abc/user-data.txt", "/var/lib/cloud/instances/i-0abc/user-data.txt.i", "/var/lib/cloud/instances/i-0abc/scripts/part-001", "/var/log/cloud-init.log"} {
		if f.exists(p) {
			t.Errorf("%s survives", p)
		}
	}
	for _, p := range []string{"/var/lib/cloud/instances/i-0abc/sem/config_scripts_user", "/var/lib/cloud/instances/i-0abc/obj.pkl", "/run/cloud-init/instance-data.json", "/var/log/cloud-init-output.log", "/var/lib/carlos-managed-boot/seed", "/var/lib/cloud/instances/i-0abc/big-clean.dat"} {
		if !f.exists(p) {
			t.Errorf("%s was removed though it holds no token", p)
		}
	}
	t.Run("recreated copies on later boots", func(t *testing.T) {
		f := newMBFixture(t)
		if err := f.boot(""); err != nil {
			t.Fatal(err)
		}
		// cloud-init writes the user data again on every boot.
		recreate := func() {
			for _, p := range []string{"user-data.txt", "user-data.txt.i"} {
				f.write("/var/lib/cloud/instances/i-0abc/"+p, []byte("token "+mbtToken), 0o600)
			}
		}
		recreate()
		if err := f.boot(""); err != nil {
			t.Fatal(err)
		}
		if hits := filesHolding(t, f.root, mbtToken); !slices.Equal(hits, []string{"/var/lib/cloud/instances/i-0abc/obj.pkl"}) {
			t.Errorf("recreated copies survive the complete path: %v", hits)
		}
		// Best effort there: a failing shred is logged, the box still serves.
		recreate()
		dir := f.path("/var/lib/cloud/instances/i-0abc")
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
		f.calls, f.logs = nil, nil
		if err := f.boot(""); err != nil {
			t.Fatalf("a scrub failure failed the complete path: %v", err)
		}
		if f.count("systemctl start --no-block carlos-edge.service") != 1 || len(f.logs) == 0 {
			t.Errorf("calls %q logs %q", f.calls, f.logs)
		}
	})
	t.Run("incomplete boot after the token is gone still shreds copies", func(t *testing.T) {
		f := newMBFixture(t)
		if err := f.boot("scrubbed"); !errors.Is(err, errManagedBootHalted) {
			t.Fatal(err)
		}
		f.write("/var/lib/cloud/instances/i-0abc/user-data.txt", []byte("token "+mbtToken), 0o600)
		if err := f.boot(""); err != nil {
			t.Fatal(err)
		}
		if f.exists("/var/lib/cloud/instances/i-0abc/user-data.txt") {
			t.Error("a recreated copy survives a resumed boot")
		}
	})
	t.Run("scrub failure stops before bootstrap", func(t *testing.T) {
		f := newMBFixture(t)
		scripts := f.path("/var/lib/cloud/instances/i-0abc/scripts")
		if err := os.Chmod(scripts, 0o500); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(scripts, 0o755) })
		if err := f.boot(""); err == nil || f.lastCrumb() != managedboot.CodeBootstrapFailed {
			t.Fatalf("err %v crumbs %v", err, f.crumbs)
		}
		if f.count("bootstrap") != 0 || f.store.count() != 0 {
			t.Error("bootstrap or the stable fetch ran after a failed scrub")
		}
	})
}

func TestManagedBootStableTrust(t *testing.T) {
	_, other, _ := ed25519.GenerateKey(rand.Reader)
	stableKey := release.SystemPointerKey("router", "stable")
	cases := map[string]func(f *mbFixture){
		"other key": func(f *mbFixture) { f.fresh(); f.publish(f.binary, "router", "stable", "linux-arm64", other) },
		"scoped grant": func(f *mbFixture) {
			raw, _, err := f.dir.Get(context.Background(), stableKey)
			if err != nil {
				t.Fatal(err)
			}
			var w map[string]any
			_ = json.Unmarshal(raw, &w)
			w["grant"] = map[string]string{"payload": "e30=", "sig": "AA=="}
			raw, _ = json.Marshal(w)
			_, etag, _ := f.dir.Get(context.Background(), stableKey)
			if _, err = f.dir.Put(context.Background(), stableKey, raw, etag); err != nil {
				t.Fatal(err)
			}
		},
		"wrong channel": func(f *mbFixture) {
			beta := release.NewDirStore(t.TempDir())
			if _, err := release.PromoteSystem(context.Background(), beta, release.RootSigner(f.priv), "router", "beta", release.SystemRelease{Version: "v0.35.1", Artifacts: map[string]release.SystemArtifact{"linux-arm64": {Key: release.SystemArtifactKey("v0.35.1", "linux-arm64"), SHA256: strings.Repeat("0", 64)}}}, release.SystemPromoteOptions{}); err != nil {
				t.Fatal(err)
			}
			raw, _, _ := beta.Get(context.Background(), release.SystemPointerKey("router", "beta"))
			_, etag, _ := f.dir.Get(context.Background(), stableKey)
			if _, err := f.dir.Put(context.Background(), stableKey, raw, etag); err != nil {
				t.Fatal(err)
			}
		},
		"wrong component": func(f *mbFixture) {
			raw, etag, err := f.dir.Get(context.Background(), stableKey)
			if err != nil {
				t.Fatal(err)
			}
			var w struct{ Payload, Sig string }
			_ = json.Unmarshal(raw, &w)
			payload, _ := base64.StdEncoding.DecodeString(w.Payload)
			payload = bytes.Replace(payload, []byte(`"component": "router"`), []byte(`"component": "console"`), 1)
			if !bytes.Contains(payload, []byte(`"console"`)) {
				t.Fatal("pointer payload has no component to change")
			}
			w.Payload = base64.StdEncoding.EncodeToString(payload)
			w.Sig = base64.StdEncoding.EncodeToString(ed25519.Sign(f.priv, []byte(w.Payload)))
			raw, _ = json.Marshal(w)
			if _, err = f.dir.Put(context.Background(), stableKey, raw, etag); err != nil {
				t.Fatal(err)
			}
		},
		"cancelled": func(f *mbFixture) {
			// A signed cancellation reads as absent, but the store answered.
			raw, err := release.SignRootEnvelope(release.RootSigner(f.priv), &release.SystemPointer{Schema: 1, Component: "router", Channel: "stable", CancellationID: "act-1"})
			if err != nil {
				t.Fatal(err)
			}
			f.fresh()
			if _, err = f.dir.Put(context.Background(), stableKey, raw, ""); err != nil {
				t.Fatal(err)
			}
		},
		"no linux-arm64": func(f *mbFixture) {
			f.fresh()
			f.publish(f.binary, "router", "stable", "linux-amd64", f.priv)
		},
		"sha mismatch": func(f *mbFixture) {
			f.fresh()
			f.publishSigned([]byte("tampered"), f.binary, "router", "stable", "linux-arm64", f.priv)
		},
		"oversize": func(f *mbFixture) {
			old := mbArtifactLimit
			mbArtifactLimit = 8
			f.t.Cleanup(func() { mbArtifactLimit = old })
		},
		"swapped before exec": func(f *mbFixture) {
			f.atExec = func() {
				if err := os.WriteFile(f.path(mbStableBinary), []byte("swapped"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
		},
		"relinked before exec": func(f *mbFixture) {
			f.atExec = func() {
				if err := os.Link(f.path(mbStableBinary), f.path("/opt/carlos/carlos.link")); err != nil {
					t.Fatal(err)
				}
			}
		},
		"symlinked before exec": func(f *mbFixture) {
			f.atExec = func() {
				bin := f.path(mbStableBinary)
				_ = os.Rename(bin, bin+".real")
				if err := os.Symlink("carlos.real", bin); err != nil {
					t.Fatal(err)
				}
			}
		},
	}
	for name, prep := range cases {
		t.Run(name, func(t *testing.T) {
			f := newMBFixture(t)
			prep(f)
			if err := f.boot(""); err == nil || f.lastCrumb() != managedboot.CodeBootstrapFailed {
				t.Fatalf("err %v crumbs %v", err, f.crumbs)
			}
			if f.count("bootstrap") != 0 || f.exists(mbCompleteMarker) || f.count("systemctl start") != 0 {
				t.Error("something ran from an untrusted release")
			}
			// The store answered, so nothing is asked for twice: one read of
			// the pointer, and at most one of the artifact.
			if n := f.store.count(); f.store.pointers != 1 || n > 2 || f.sleptFor != 0 {
				t.Errorf("a refused release was retried: %d pointer reads of %d, waited %s", f.store.pointers, n, f.sleptFor)
			}
			f.assertNotAdmitted()
		})
	}
	t.Run("valid", func(t *testing.T) {
		f := newMBFixture(t)
		if err := f.boot(""); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(f.binary)
		if got, err := mbHashExec(f.path(mbStableBinary), os.Getuid(), os.Getgid()); err != nil || got != hex.EncodeToString(sum[:]) {
			t.Errorf("installed release %s %v", got, err)
		}
		if !slices.Contains(f.crumbs, managedboot.CodeStableVerified) {
			t.Errorf("crumbs %v", f.crumbs)
		}
		if len(f.bootEnv) != 1 || !slices.Equal(f.bootEnv[0], mbCleanEnv) {
			t.Errorf("bootstrap env %v", f.bootEnv)
		}
	})
	t.Run("children run from /", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "pwd")
		if err := mbRun(context.Background(), []string{"/bin/sh", "-c", `pwd >"$0"`, out}, mbCleanEnv); err != nil {
			t.Fatal(err)
		}
		if b, _ := os.ReadFile(out); string(b) != "/\n" {
			t.Errorf("cwd %q", b)
		}
	})
}

func TestManagedBootNoDeploymentAuthority(t *testing.T) {
	f := newMBFixture(t)
	if err := f.boot(""); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(f.path(managedboot.HostEnvPath))
	env, err := hostenv.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"CARLOS_REGION": "fleet/shop", "CARLOS_FLEET": "shop", "CARLOS_FLEET_BOX": "box-1", "CARLOS_TUNNEL_NAME": "shop/box-1",
		"CARLOS_TUNNEL_URL": "https://" + mbtTunnelHost, "CARLOS_TUNNEL_TOKEN": mbtTunnelToken, "CARLOS_RELEASE_PUBKEY": f.in.Frozen.ReleasePubkey,
		"CARLOS_HIBERNATE_BUCKET": "carlos-fleet-shop", "CARLOS_HIBERNATE_REGION": "eu-west-1", "CARLOS_HIBERNATE_PREFIX": "instances",
		"AWS_SHARED_CREDENTIALS_FILE": "/etc/carlos/credentials",
		// Overlap swaps, as rootfs_ready needs (#1761): a switch, no authority.
		"CARLOS_SWAP": "overlap",
	}
	if len(env) != len(want) {
		t.Errorf("host.env has %d keys, want %d: %v", len(env), len(want), env)
	}
	for k, v := range want {
		if env[k] != v {
			t.Errorf("%s=%q, want %q", k, env[k], v)
		}
	}
	forbidden := []string{"CARLOS_DEPLOYMENT_BUCKET", "CARLOS_DEPLOYMENT_DIR", "CARLOS_HOST_CLAIM", "CARLOS_GROUP_ADMISSION", "AWS_PROFILE", "AWS_DEFAULT_PROFILE", "AWS_CONFIG_FILE", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY"}
	for _, envs := range append([][]string{}, f.bootEnv...) {
		for _, kv := range envs {
			for _, k := range forbidden {
				if strings.HasPrefix(kv, k+"=") {
					t.Errorf("bootstrap env carries %s", k)
				}
			}
			if strings.Contains(kv, mbtToken) {
				t.Error("bootstrap env carries the token")
			}
		}
	}
	for _, k := range forbidden {
		if _, ok := env[k]; ok {
			t.Errorf("host.env carries %s", k)
		}
	}
	id := managedboot.IdentityOf(f.in)
	withKey, err := managedboot.ManagedHostEnv(id, f.reply, f.in.Frozen, "key-material")
	if err != nil || withKey["CARLOS_SECRETS_KEY"] != "key-material" || len(withKey) != len(want)+1 {
		t.Errorf("with a secrets key: %v %v", withKey, err)
	}
}

func TestManagedBootInstallInterrupted(t *testing.T) {
	t.Run("another filesystem refused before the trade", func(t *testing.T) {
		for _, d := range []string{"/etc/carlos", "/var/lib", "/opt/carlos"} {
			f := newMBFixture(t)
			f.devs = map[string]uint64{d: 1<<63 + 7}
			if err := f.boot(""); err == nil || f.lastCrumb() != managedboot.CodeBootstrapFailed {
				t.Fatalf("%s: err %v crumbs %v", d, err, f.crumbs)
			}
			if f.enrols() != 0 || f.used {
				t.Errorf("%s: the token was spent on a box that cannot install by rename", d)
			}
			f.assertNothingStaged()
		}
	})
	t.Run("another filesystem refused on resume", func(t *testing.T) {
		f := newMBFixture(t)
		if err := f.boot("committed"); !errors.Is(err, errManagedBootHalted) {
			t.Fatal(err)
		}
		f.devs = map[string]uint64{"/etc/carlos": 1<<63 + 7}
		if err := f.boot(""); err == nil || f.lastCrumb() != managedboot.CodeBootstrapFailed {
			t.Fatalf("err %v crumbs %v", err, f.crumbs)
		}
		for _, c := range mbCommitted {
			if !f.exists(mbCommittedDir + "/" + c.name) {
				t.Errorf("committed %s was touched by a refused install", c.name)
			}
		}
		f.devs = nil
		if err := f.boot(""); err != nil {
			t.Fatal(err)
		}
		f.assertSucceeded()
	})
	type window struct {
		name  string
		after func(f *mbFixture, c string, final string)
	}
	windows := []window{
		// The rename happened; neither directory is synced yet. As left.
		{"renamed unsynced", func(f *mbFixture, c, final string) {}},
		// The rename did not reach disk: the source is back, no destination.
		{"rename lost", func(f *mbFixture, c, final string) {
			if err := os.Rename(f.path(final), f.path(mbCommittedDir+"/"+c)); err != nil {
				f.t.Fatal(err)
			}
		}},
		// The destination's entry reached disk, the source's removal did
		// not: both hold the committed bytes.
		{"both present", func(f *mbFixture, c, final string) {
			b, err := os.ReadFile(f.path(final))
			if err != nil {
				f.t.Fatal(err)
			}
			st, _ := os.Stat(f.path(final))
			f.write(mbCommittedDir+"/"+c, b, st.Mode().Perm())
		}},
	}
	for _, c := range mbCommitted {
		for _, w := range windows {
			t.Run(c.name+" "+w.name, func(t *testing.T) {
				f := newMBFixture(t)
				if err := f.boot("install-renamed:" + c.name); !errors.Is(err, errManagedBootHalted) {
					t.Fatal(err)
				}
				w.after(f, c.name, c.final)
				if err := f.boot(""); err != nil {
					t.Fatal(err)
				}
				f.assertInstalled()
			})
		}
		t.Run(c.name+" synced", func(t *testing.T) {
			f := newMBFixture(t)
			if err := f.boot("install-synced:" + c.name); !errors.Is(err, errManagedBootHalted) {
				t.Fatal(err)
			}
			if err := f.boot(""); err != nil {
				t.Fatal(err)
			}
			f.assertInstalled()
		})
	}
	t.Run("a stale destination is replaced from the commit", func(t *testing.T) {
		f := newMBFixture(t)
		if err := f.boot("committed"); !errors.Is(err, errManagedBootHalted) {
			t.Fatal(err)
		}
		f.write(managedboot.HostEnvPath, []byte("CARLOS_FLEET=other\n"), 0o600)
		if err := f.boot(""); err != nil {
			t.Fatal(err)
		}
		f.assertInstalled()
	})
}

// assertInstalled: one trade, every file installed whole, and nothing left
// in the commit.
func (f *mbFixture) assertInstalled() {
	f.t.Helper()
	if f.enrols() != 1 {
		f.t.Errorf("%d trades", f.enrols())
	}
	f.assertSucceeded()
	entries, err := os.ReadDir(f.path(mbCommittedDir))
	if err != nil || len(entries) != 0 {
		f.t.Errorf("the commit still holds %v (%v)", entries, err)
	}
	creds, _ := os.ReadFile(f.path(managedboot.CredentialsPath))
	if c, err := rootaws.ParseStaticCredentials(creds); err != nil || c.SecretAccessKey != mbtSecret {
		f.t.Errorf("credentials not recovered: %v", err)
	}
	env, _ := os.ReadFile(f.path(managedboot.HostEnvPath))
	if !bytes.Contains(env, []byte("CARLOS_FLEET=shop\n")) || !bytes.Contains(env, []byte(mbtTunnelToken)) {
		f.t.Errorf("host.env not recovered: %q", env)
	}
	if _, err := os.ReadFile(f.path(managedboot.IdentityPath)); err != nil {
		f.t.Errorf("identity not recovered: %v", err)
	}
}

func TestManagedBootStableModeDurable(t *testing.T) {
	f := newMBFixture(t)
	var synced []string
	old := mbFsyncFile
	mbFsyncFile = func(path string) error {
		st, err := os.Stat(path)
		if err != nil {
			return err
		}
		synced = append(synced, fmt.Sprintf("%s %v complete=%v", strings.TrimPrefix(path, f.root), st.Mode().Perm(), f.exists(mbCompleteMarker)))
		return old(path)
	}
	t.Cleanup(func() { mbFsyncFile = old })
	if err := f.boot(""); err != nil {
		t.Fatal(err)
	}
	if want := []string{mbStablePart + " -rwxr-xr-x complete=false"}; !slices.Equal(synced, want) {
		t.Errorf("stable fsyncs %q, want %q (after its chmod, before the rename and the complete marker)", synced, want)
	}
}

func TestManagedBootStopIsNotAnOutcome(t *testing.T) {
	f := newMBFixture(t)
	f.cancel = true
	f.enrol = func(w http.ResponseWriter, n int) bool {
		w.Header().Set("Retry-After", "5")
		w.WriteHeader(503)
		return true
	}
	if err := f.boot(""); !errors.Is(err, context.Canceled) {
		t.Fatalf("err %v", err)
	}
	if slices.Contains(f.crumbs, managedboot.CodeEnrolFailed) || slices.Contains(f.crumbs, managedboot.CodeBootstrapFailed) {
		t.Errorf("a stop left a failure breadcrumb: %v", f.crumbs)
	}
}

func TestManagedBootTransportClassLogged(t *testing.T) {
	f := newMBFixture(t)
	// A client that does not trust the console's certificate.
	f.client = &http.Client{Transport: &http.Transport{}}
	f.in.Expires = f.start.Add(10 * time.Second)
	input, _ := json.Marshal(f.in)
	f.write(managedboot.BootInputPath, append(input, '\n'), 0o600)
	err := f.boot("")
	if err == nil || f.lastCrumb() != managedboot.CodeEnrolFailed {
		t.Fatalf("err %v crumbs %v", err, f.crumbs)
	}
	if len(f.logs) == 0 || f.logs[0] != "managed boot: enrolment request failed: tls-trust" {
		t.Errorf("logs %q", f.logs)
	}
	for _, l := range f.logs {
		if strings.Contains(l, mbtToken) || strings.Contains(l, "127.0.0.1") {
			t.Errorf("a value reached the log: %q", l)
		}
	}
}

// mbReadBoundary is where mbHolds' k-th read ends (k >= 1): the first read
// fills the whole buffer (mbScanChunk+len(needle) bytes), each later one
// mbScanChunk+1 bytes after the carried len(needle)-1.
func mbReadBoundary(k, needle int) int { return k*(mbScanChunk+1) + needle - 1 }

func TestManagedBootScanStraddles(t *testing.T) {
	dir := t.TempDir()
	size := 18 << 20
	n := len(mbtToken)
	cases := map[string]int{"whole in the first read": 100}
	for _, k := range []int{1, 2, 17} {
		b := mbReadBoundary(k, n)
		cases[fmt.Sprintf("read %d boundary, 1 byte before", k)] = b - 1
		cases[fmt.Sprintf("read %d boundary, half", k)] = b - n/2
		cases[fmt.Sprintf("read %d boundary, all but 1 byte before", k)] = b - (n - 1)
		cases[fmt.Sprintf("read %d boundary, just after", k)] = b
	}
	cases["at the very end"] = size - n
	// Where read 17 would end if no tail were carried: a scan that drops
	// the tail must still miss one token beyond 16 MiB.
	cases["read 17 boundary without a carried tail, half"] = 17*(mbScanChunk+n) - n/2
	for name, at := range cases {
		t.Run(name, func(t *testing.T) {
			body := bytes.Repeat([]byte("x"), size)
			copy(body[at:], mbtToken)
			path := filepath.Join(dir, "f")
			if err := os.WriteFile(path, body, 0o600); err != nil {
				t.Fatal(err)
			}
			if got, err := mbHolds(path, []byte(mbtToken)); err != nil || !got {
				t.Errorf("token at %d not found: %v %v", at, got, err)
			}
		})
	}
	t.Run("clean", func(t *testing.T) {
		path := filepath.Join(dir, "clean")
		// Half a token on each side of a boundary is not a token.
		body := bytes.Repeat([]byte("x"), size)
		b := mbReadBoundary(2, n)
		copy(body[b-n/2:], mbtToken[:n/2])
		if err := os.WriteFile(path, body, 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := mbHolds(path, []byte(mbtToken)); err != nil || got {
			t.Errorf("clean file: %v %v", got, err)
		}
	})
}
