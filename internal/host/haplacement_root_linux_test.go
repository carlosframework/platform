//go:build linux && rootrunner

package host

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"golang.org/x/crypto/acme/autocert"
	"golang.org/x/sys/unix"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/analytics"
	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/controlsock"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/hostactors"
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostfloor"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/leasetest"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rollout"
	"github.com/carlosframework/platform/internal/rootparticipation"
	"github.com/carlosframework/platform/internal/rootstate"
	"github.com/carlosframework/platform/internal/termfence"
	"github.com/carlosframework/platform/internal/usage"
	"github.com/carlosframework/platform/internal/version"
)

func init() {
	if lifecyclePayloadArgs(os.Args) {
		f, err := os.OpenFile(filepath.Join(filepath.Dir(os.Args[4]), "cold-starts"), os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil && !os.IsNotExist(err) {
			panic(err)
		}
		// Only the competing-wake fixture pre-creates this journal. Other
		// lifecycle payloads must not acquire a cold-placement side effect.
		if f != nil {
			if _, err = f.WriteString("start\n"); err != nil {
				panic(err)
			}
			f.Close()
		}
	}
	coldPlacementProductionLaunch = coldRootProductionWiring
	if os.Getenv("COLD_ROOT_BOX") != "" {
		version.Build = "v2.0.0"
	}
	if os.Getenv("COLD_ROOT_BOX") != "" && len(os.Args) == 2 && os.Args[1] == "agent" {
		os.Args = []string{os.Args[0], "-test.run=^TestColdPlacementRootAgent$", "-test.v", "-test.timeout=15m"}
	}
	if os.Getenv("COLD_ROOT_BOX") != "" && len(os.Args) >= 2 && os.Args[1] == "instance-control" {
		RunInstanceControl(os.Args[2:])
		os.Exit(0)
	}
}

type coldRootStats struct {
	Owned     bool
	Apps      map[string]int
	Meter     usage.EdgeFlush
	Analytics int64
	Pages     []coldRootPage
	Dials     int64
}

type coldRootPage struct{ Level, Subject, Body string }

type coldRootAnalytics struct{ n atomic.Int64 }

func (a *coldRootAnalytics) Observe(analytics.Obs) { a.n.Add(1) }

// A private Go-test payload keeps guard-arm's log.Fatal confined to this
// fixture child, so a setup error cannot prevent the other witnesses running.
func TestColdPlacementRootGuardArm(t *testing.T) {
	if os.Getenv("COLD_ROOT_GUARD_ARM") != "1" {
		t.Skip("private guard-arm payload")
	}
	version.Build = "v2.0.0"
	RunSystemGuardArm([]string{"--policy", "/etc/carlos/policy.json", "--identity", "/etc/carlos/identity.json", "--enrollment", "/etc/carlos/enrollment.json"})
}

func TestColdPlacementRootAgent(t *testing.T) {
	if os.Getenv("COLD_ROOT_MODE") == "terminate" {
		terminateRootAgent(t)
		return
	}
	ref := os.Getenv("COLD_ROOT_BOX")
	if ref == "" {
		t.Skip("installed edge child payload")
	}
	version.Build = "v2.0.0"
	var dialCount atomic.Int64
	originalDial := startupForwardDial
	startupForwardDial = func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialCount.Add(1)
		return originalDial(ctx, network, addr)
	}
	publisher, err := release.NewS3StoreIn(t.Context(), os.Getenv("CARLOS_DEPLOYMENT_BUCKET"), "eu-west-1")
	lifecycleCheck(t, "publication transport", err)
	t.Setenv("CARLOS_S3_ENDPOINT", os.Getenv("COLD_ROOT_DATA_ENDPOINT"))
	t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "")
	data := os.Getenv("CARLOS_DATA_DIR")
	var store release.Store = release.NewDirStore(os.Getenv("CARLOS_DEPLOYMENT_DIR"))
	if strings.HasPrefix(os.Getenv("COLD_ROOT_MODE"), "departure-") {
		store = publisher
	}
	reg, err := registry.Open(filepath.Join(data, "registry.db"))
	lifecycleCheck(t, "edge registry", err)
	defer reg.Close()
	cfg := activator.Config{Bucket: "data", Region: "eu-west-1", Prefix: "instances", Idle: time.Hour, Record: haRecordFacts(func(context.Context) (release.Store, error) { return store, nil }, nil)}
	lease.SetSelf(hafresh.Self{Ref: ref, IID: "i-" + ref, Account: "111122223333", Region: "eu-west-1"})
	if strings.HasPrefix(os.Getenv("COLD_ROOT_MODE"), "departure-") {
		lease.SetSelf(departureRootSelf(ref))
	}
	lifecycleCheck(t, "obligation store", lease.SetObligationDir(filepath.Join(data, "obligations")))
	files, err := newProductionFilesStore(t.Context(), cfg.Bucket, cfg.Region)
	lifecycleCheck(t, "files store", err)
	ctl := coldRootControlClient(t, ref)
	manager := cgroup.SetupRetaining(t.Logf)
	eb := &activator.ExecBackend{ServedPools: testSharedPoolEvidence, Cfg: cfg, Registry: reg, DataDir: "/data", OptDir: "/opt/carlos", FilesStore: files, EscrowKey: haEscrowKey(os.Getenv("CARLOS_SECRETS_KEY")), Control: ctl, Cgroups: manager}
	if os.Getenv("COLD_ROOT_NO_PROOF") != "1" {
		deadline := time.Now().Add(time.Minute)
		for {
			err := ctl.Ready(t.Context())
			if err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("real nested readiness", err)
			}
			time.Sleep(100 * time.Millisecond)
		}
		swept, err := ctl.Sweep(t.Context())
		lifecycleCheck(t, "startup stop-and-prove", err)
		eb.StartupSwept = func() bool { return len(swept.Failed) == 0 }
	}
	eb.NestedOK = func() error { return ctl.Ready(t.Context()) }
	confirmer := &termfence.Confirmer{Self: func() boxid.Cloud {
		return boxid.Cloud{Provider: "aws", Account: "111122223333", Region: "eu-west-1", InstanceID: "i-" + ref}
	}, API: func(context.Context, string) (termfence.EC2, error) {
		return coldRootEC2{dir: os.Getenv("COLD_ROOT_SHARED")}, nil
	}}
	eb.OwnerTerminated = confirmer.Terminated
	svc := activator.New(cfg, &activator.SplitBackend{Exec: eb, Unit: &activator.UnitBackend{}}, reg)
	var activeEdge *edge.Edge
	if ref == "sophie" && (os.Getenv("COLD_ROOT_MODE") == "out-of-view" || os.Getenv("COLD_ROOT_MODE") == "key-lost") {
		log.SetOutput(&coldRootProjectionLog{out: os.Stderr, after: func() {
			faultKey := edgesFileKey("leo")
			if os.Getenv("COLD_ROOT_MODE") == "key-lost" {
				faultKey = "control/edge-mesh-key"
			}
			raw, _, err := store.Get(t.Context(), faultKey)
			lifecycleCheck(t, "projection peer", err)
			lifecycleCheck(t, "peer leaves forwarding view", store.Delete(t.Context(), faultKey))
			coldRootKeysOnly.Store(os.Getenv("COLD_ROOT_MODE") == "key-lost")
			coldRootRefresh(t, activeEdge)
			coldRootKeysOnly.Store(false)
			_, err = store.Put(t.Context(), faultKey, raw, "")
			lifecycleCheck(t, "fresh peer publication retained", err)
		}})
	}
	var pageMu sync.Mutex
	var pages []coldRootPage
	armHAPlacementWitness(svc, func(_ context.Context, level, subject, body string) error {
		pageMu.Lock()
		defer pageMu.Unlock()
		pages = append(pages, coldRootPage{level, subject, body})
		return nil
	})
	var departureHandler http.Handler
	if strings.HasPrefix(os.Getenv("COLD_ROOT_MODE"), "departure-") {
		departureHandler = departureRootWire(t, ref, svc, eb, reg, store)
	}
	svc.Start()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		svc.Shutdown(ctx)
	}()
	meter := edge.NewUsageMeter()
	observer := &coldRootAnalytics{}
	admin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if departureHandler != nil && strings.HasPrefix(r.URL.Path, "/departure/") {
			departureHandler.ServeHTTP(w, r)
			return
		}
		switch r.URL.Path {
		case "/refresh":
			coldRootRefresh(t, activeEdge)
			w.WriteHeader(204)
			return
		case "/publish":
			var last []byte
			ident := coldRootIdentity(ref, 800)
			ident.Headroom = headroomFor(ident.Capabilities, data, reg)
			if err := edgesFileWrite(r.Context(), publisher, reg, ident, coldRootIP(ref), &last, true); err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			w.WriteHeader(204)
			return
		case "/shutdown":
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			svc.Shutdown(ctx)
			w.WriteHeader(204)
			return
		}
		pageMu.Lock()
		defer pageMu.Unlock()
		_ = json.NewEncoder(w).Encode(coldRootStats{Dials: dialCount.Load(), Pages: append([]coldRootPage(nil), pages...), Owned: svc.Owns(lifecycleHost), Apps: svc.AwakeApps(), Meter: meter.Drain(), Analytics: observer.n.Load()})
	}))
	defer admin.Close()
	lifecycleCheck(t, "admin address", os.WriteFile(filepath.Join(data, "cold-root-admin"), []byte(admin.URL), 0600))
	coldRootSeedCertificates(t, store, autocert.DirCache(filepath.Join(data, "acme")))
	edge.RunWithActivatorReady([]string{"--registry", filepath.Join(data, "registry.db"), "--https", os.Getenv("COLD_ROOT_HTTPS"), "--http", "127.0.0.1:0"}, svc, nil, func(e *edge.Edge) {
		activeEdge = e
		e.EnableUsage(meter)
		e.EnableAnalytics(observer)
		e.SetAnalyticsOn(map[string]bool{"bab/lifecycle": true})
	}, edge.WithBoxLabel(ref))
}

// Logical boxes have independent agent processes but share this runner's
// kernel and production instance-control unit. Its SO_PEERCRED gate accepts
// only carlos-edge.service's MainPID. Relay Sophie's control transport through
// that process, without replacing any readiness, sweep, launch or stop logic.
func coldRootControlClient(t *testing.T, ref string) *instancectl.Client {
	t.Helper()
	const relay = "/run/carlos/cold-root-control.sock"
	client := instancectl.NewClient(controlsock.Path)
	if ref != "leo" {
		client.Dial = func(ctx context.Context, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", relay)
		}
		return client
	}
	if err := os.Remove(relay); err != nil && !os.IsNotExist(err) {
		lifecycleCheck(t, "remove stale control relay", err)
	}
	listener, err := net.Listen("unix", relay)
	lifecycleCheck(t, "control relay", err)
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			incoming, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer incoming.Close()
				upstream, err := net.DialTimeout("unix", controlsock.Path, 5*time.Second)
				if err != nil {
					return
				}
				defer upstream.Close()
				done := make(chan struct{})
				go func() {
					io.Copy(upstream, incoming)
					upstream.(*net.UnixConn).CloseWrite()
					close(done)
				}()
				io.Copy(incoming, upstream)
				incoming.Close()
				<-done
			}()
		}
	}()
	return client
}

func TestColdPlacementSealedWake(t *testing.T)           { coldRootSealedWake(t) }
func TestColdPlacementCompetingViews(t *testing.T)       { coldRootCompetingViews(t) }
func TestColdPlacementExpiredOwnerRecovery(t *testing.T) { coldRootExpiredOwner(t) }
func TestColdPlacementSwitchOff(t *testing.T)            { coldRootSwitchOff(t) }
func TestColdPlacementDeadChoice(t *testing.T)           { coldRootDeadChoice(t) }
func TestColdPlacementUnusableChoice(t *testing.T)       { coldRootUnusableChoice(t) }
func TestColdPlacementNewHostNoFold(t *testing.T)        { coldRootNewHost(t) }

func TestColdPlacementRootRunner(t *testing.T) {
	f := newColdRootHarness(t, "normal")
	model, client, ctl, ingress := f.model, f.client, f.ctl, f.ingress

	response, err := coldRootGET(t, client)
	lifecycleCheck(t, "non-choice request", err)
	body, err := io.ReadAll(response.Body)
	response.Body.Close()
	lifecycleCheck(t, "response body", err)
	if response.StatusCode != 200 || string(body) != "lifecycle tenant" {
		t.Fatalf("production wake: %d %q", response.StatusCode, body)
	}
	selectedStats := coldRootReadStats(t, "/data")
	ingressStats := coldRootReadStats(t, ingress)
	if !selectedStats.Owned || ingressStats.Owned || selectedStats.Apps["bab/lifecycle"] != 1 {
		t.Fatalf("ownership selected=%+v ingress=%+v", selectedStats, ingressStats)
	}
	coldRootAssertAccounting(t, selectedStats, ingressStats)

	if owner, ok := hafresh.ParseOwner(func() string {
		v, e := lease.ReadLock(t.Context(), "data", "instances/"+lifecycleHost, "eu-west-1")
		lifecycleCheck(t, "lock owner", e)
		return v.Lock.Owner
	}()); !ok || !owner.HA || owner.Ref != "leo" {
		t.Fatalf("wrong writer: %+v", owner)
	}
	untilReplicated := time.Now().Add(30 * time.Second)
	for {
		versions, err := model.ListVersions(t.Context(), "data", "instances/"+lifecycleHost+"/")
		lifecycleCheck(t, "replica evidence", err)
		haveLTX := false
		for _, v := range versions {
			haveLTX = haveLTX || strings.HasSuffix(v.Key, ".ltx")
		}
		if haveLTX {
			break
		}
		if time.Now().After(untilReplicated) {
			t.Fatal("real replication did not persist the database before the crash")
		}
		time.Sleep(100 * time.Millisecond)
	}
	out, err := ctl("kill", "--kill-whom=main", "--signal=KILL", "carlos-edge.service")
	lifecycleCheck(t, "crash selected edge: "+out, err)
	out, err = ctl("stop", "carlos-edge.service")
	lifecycleCheck(t, "stop and prove edge: "+out, err)
	// SIGKILL cannot create a clean marker; the real startup sweep must stop the tenant before recovery.
	v, err := lease.ReadLock(t.Context(), "data", "instances/"+lifecycleHost, "eu-west-1")
	lifecycleCheck(t, "crashed owner observation", err)
	if v.Lock.Release != nil {
		t.Fatal("agent crash fabricated a clean release")
	}
	if state, _ := ctl("show", instancectl.UnitName(instancectl.RoleRun, lifecycleHost), "-p", "ActiveState", "--value"); strings.TrimSpace(state) == "active" {
		t.Fatal("nested writer survived the stopped edge")
	}
	// Move only the crashed lease deadline at the low-level store seam. Acquire,
	// same-box proof, restore, publication and launch remain production code.
	v.Lock.ExpiresAt = time.Now().Add(-time.Minute)
	expired, err := json.Marshal(v.Lock)
	lifecycleCheck(t, "expired lock fixture", err)
	model.Put("data", "instances/"+lifecycleHost+"/lock.json", expired)
	out, err = ctl("reset-failed", "carlos-edge.service")
	lifecycleCheck(t, out, err)
	out, err = ctl("start", "carlos-edge.service")
	lifecycleCheck(t, "restart actual edge: "+out, err)
	readyUntil := time.Now().Add(2 * time.Minute)
	var recovered bool
	for time.Now().Before(readyUntil) {
		response, e := coldRootGET(t, client)
		if e == nil {
			raw, _ := io.ReadAll(response.Body)
			response.Body.Close()
			if response.StatusCode == 200 && string(raw) == "lifecycle tenant" {
				recovered = true
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !recovered {
		journal, _ := ctl("status", "carlos-edge.service")
		t.Fatal("restart did not recover through the request path", journal)
	}
	selectedStats = coldRootReadStats(t, "/data")
	ingressStats = coldRootReadStats(t, ingress)
	if !selectedStats.Owned || ingressStats.Owned {
		t.Fatal("recovery moved authority away from the expired owner", selectedStats, ingressStats)
	}
	v, err = lease.ReadLock(t.Context(), "data", "instances/"+lifecycleHost, "eu-west-1")
	lifecycleCheck(t, "recovered writer", err)
	owner, ok := hafresh.ParseOwner(v.Lock.Owner)
	if !ok || !owner.HA || owner.Ref != "leo" {
		t.Fatalf("wrong recovered writer: %+v", owner)
	}
	out, err = ctl("stop", "carlos-edge.service")
	lifecycleCheck(t, "graceful real stop: "+out, err)
	v, err = lease.ReadLock(t.Context(), "data", "instances/"+lifecycleHost, "eu-west-1")
	lifecycleCheck(t, "release after stop-and-prove", err)
	if v.Lock.Release == nil {
		t.Fatal("graceful stop did not publish a release marker")
	}
	t.Log("selected nested host woke, crashed without a marker, recovered through real emptiness proof and restore, and released only after stop-and-prove")
}

func coldRootProbeFixtures(t *testing.T, uid, gid int) {
	lifecycleCheck(t, "probe secret", os.WriteFile("/etc/carlos/probe-secret", []byte("probe"), 0640))
	lifecycleCheck(t, "probe secret group", os.Chown("/etc/carlos/probe-secret", 0, gid))
	f, err := os.OpenFile("/dev/shm/carlos-probe", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	lifecycleCheck(t, "exclusive probe shared memory", err)
	_, err = f.WriteString("probe")
	lifecycleCheck(t, "probe fixture", err)
	f.Close()
	t.Cleanup(func() { _ = os.Remove("/dev/shm/carlos-probe") })
	for _, path := range []string{"/data/instances/_probe", "/run/carlos/instances/_probe"} {
		lifecycleCheck(t, "probe directory", os.Mkdir(path, 0700))
		lifecycleCheck(t, "probe directory owner", os.Chown(path, uid, gid))
	}
}

func coldRootCertificate(t *testing.T, store release.Store, caFile string) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	lifecycleCheck(t, "CA key", err)
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "cold-wake witness"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(90 * 24 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, &key.PublicKey, key)
	lifecycleCheck(t, "CA", err)
	lifecycleCheck(t, "CA trust", os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0644))
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	lifecycleCheck(t, "leaf key", err)
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), DNSNames: []string{lifecycleHost, lifecycleSibling}, NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err = x509.CreateCertificate(rand.Reader, leaf, ca, &leafKey.PublicKey, key)
	lifecycleCheck(t, "leaf", err)
	priv, err := x509.MarshalECPrivateKey(leafKey)
	lifecycleCheck(t, "leaf private key", err)
	bundle := append(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: priv}), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	_, err = store.Put(t.Context(), "control/certs/"+lifecycleHost, bundle, "")
	lifecycleCheck(t, "certificate publication", err)
	_, err = store.Put(t.Context(), "control/certs/"+lifecycleSibling, bundle, "")
	lifecycleCheck(t, "sibling certificate publication", err)
}

func TestColdPlacementFixtureCertificateCache(t *testing.T) {
	store := release.NewDirStore(t.TempDir())
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	coldRootCertificate(t, store, caFile)
	cache := autocert.DirCache(t.TempDir())
	coldRootSeedCertificates(t, store, cache)
	trust, err := os.ReadFile(caFile)
	lifecycleCheck(t, "fixture trust", err)
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(trust) {
		t.Fatal("invalid fixture trust")
	}
	for _, host := range []string{lifecycleHost, lifecycleSibling} {
		raw, err := cache.Get(t.Context(), host)
		lifecycleCheck(t, "seeded cache", err)
		cert, err := tls.X509KeyPair(raw, raw)
		lifecycleCheck(t, "seeded key pair", err)
		_, err = cert.Leaf.Verify(x509.VerifyOptions{Roots: roots, DNSName: host})
		lifecycleCheck(t, "trusted fixture identity", err)
	}
}

func coldRootReadStats(t *testing.T, data string) coldRootStats {
	raw, err := os.ReadFile(filepath.Join(data, "cold-root-admin"))
	lifecycleCheck(t, "stats address", err)
	client := &http.Client{Timeout: 5 * time.Second}
	defer client.CloseIdleConnections()
	response, err := client.Get(string(raw))
	lifecycleCheck(t, "stats request", err)
	defer response.Body.Close()
	var stats coldRootStats
	lifecycleCheck(t, "stats decode", json.NewDecoder(response.Body).Decode(&stats))
	return stats
}

func coldRootSeedCertificates(t *testing.T, store release.Store, cache autocert.Cache) {
	t.Helper()
	for _, host := range []string{lifecycleHost, lifecycleSibling} {
		raw, _, err := store.Get(t.Context(), "control/certs/"+host)
		lifecycleCheck(t, "fixture certificate", err)
		lifecycleCheck(t, "seed edge certificate cache", cache.Put(t.Context(), host, raw))
	}
}

func coldRootAuthorize(t *testing.T, req *http.Request) {
	t.Helper()
	reg, err := registry.Open("/data/registry.db")
	lifecycleCheck(t, "gate registry", err)
	defer reg.Close()
	route, err := reg.Get(req.URL.Hostname())
	lifecycleCheck(t, "gate route", err)
	if route == nil || route.Gate == "" {
		t.Fatal("fixture route has no gate")
	}
	req.AddCookie(&http.Cookie{Name: gate.CookieName, Value: gate.Mint(route.Host, route.Gate, time.Now().Add(time.Hour))})
}

func coldRootGET(t *testing.T, client *http.Client) (*http.Response, error) {
	req, err := http.NewRequest("GET", "https://"+lifecycleHost+"/", nil)
	if err != nil {
		return nil, err
	}
	coldRootAuthorize(t, req)
	return client.Do(req)
}

func coldRootArmGuard(t *testing.T, store release.Store, key ed25519.PrivateKey, actor hostbox.Actor, pointer release.SystemPointer) {
	t.Helper()
	for _, unit := range []string{"carlos-edge.service", "carlos-system-update.service", "carlos-system-recover.service"} {
		path := "/etc/systemd/system/" + unit + ".d"
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Fatal("pre-existing guard drop-in", path, err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(path); _, _ = egressCtl("daemon-reload") })
	}
	floor, err := json.Marshal(hostfloor.Floor{Min: 1, MinRelease: "v2.0.0"})
	lifecycleCheck(t, "guard floor", err)
	auth, err := release.SignRootEnvelope(release.RootSigner(key), hostfloor.Authorization{Schema: 1, Purpose: "moves-protocol", DeploymentBucket: actor.ControlBucket, Key: hostfloor.Key, SHA256: hostfloor.Digest(floor)})
	lifecycleCheck(t, "guard authorization", err)
	policy, err := json.Marshal(hostfloor.Policy{Schema: 1, DeploymentBucket: actor.ControlBucket, Mode: "armed", Floor: floor, Authorization: auth})
	lifecycleCheck(t, "guard policy", err)
	identity, err := release.SignRootEnvelope(release.RootSigner(key), pointer)
	lifecycleCheck(t, "guard identity", err)
	enrollment, err := json.Marshal(hostfloor.Enrollment{Box: actor.Box, Enrollment: actor.Enrollment, InstanceID: actor.Cloud.InstanceID})
	lifecycleCheck(t, "guard enrollment", err)
	for name, raw := range map[string][]byte{"policy": policy, "identity": identity, "enrollment": enrollment} {
		lifecycleCheck(t, "guard input", os.WriteFile("/etc/carlos/"+name+".json", raw, 0600))
	}
	// Execute the production entry point in a private Go-test child with an
	// explicit environment and scratch working directory, as for the agents.
	t.Run("guard-arm", func(t *testing.T) {
		t.Setenv("CARLOS_DEPLOYMENT_BUCKET", actor.ControlBucket)
		t.Setenv("CARLOS_S3_ENDPOINT", activationS3Fixture(t, store))
		previous := version.Build
		version.Build = "v2.0.0"
		defer func() { version.Build = previous }()
		disk, err := floorDisk(release.OptDir())
		lifecycleCheck(t, "guard disk", err)
		hash, err := hostfloor.ExecutingHash()
		lifecycleCheck(t, "guard executing hash", err)
		_, verified, err := guardArmInputs(policy, identity, disk.PublicKey, disk.Bucket, version.Build, runtime.GOOS+"-"+runtime.GOARCH, hash)
		lifecycleCheck(t, "guard inputs", err)
		for _, path := range []string{"/opt/carlos/carlos", "/opt/carlos/carlos.prev"} {
			raw, err := os.ReadFile(path)
			lifecycleCheck(t, "guard executor bytes", err)
			lifecycleCheck(t, "guard executor identity "+path, hostfloor.CheckImage(disk.PublicKey, verified, identity, version.Build, runtime.GOOS+"-"+runtime.GOARCH, hostfloor.Digest(raw)))
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestColdPlacementRootGuardArm$", "-test.v", "-test.timeout=1m")
		cmd.Dir = lifecycleHome
		cmd.Env = []string{"COLD_ROOT_GUARD_ARM=1"}
		for _, name := range []string{"PATH", "TMPDIR", "CARLOS_DATA_DIR", "CARLOS_OPT_DIR", "CARLOS_DEPLOYMENT_BUCKET", "CARLOS_RELEASE_PUBKEY", "CARLOS_S3_ENDPOINT", "AWS_REGION", "AWS_DEFAULT_REGION", "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_EC2_METADATA_DISABLED", "AWS_CONFIG_FILE", "AWS_SHARED_CREDENTIALS_FILE"} {
			cmd.Env = append(cmd.Env, name+"="+os.Getenv(name))
		}
		out, err := cmd.CombinedOutput()
		lifecycleCheck(t, "real guard-arm: "+string(out), err)
	})
	raw, err := os.ReadFile("/etc/systemd/system/carlos-edge.service.d/90-host-floor.conf")
	lifecycleCheck(t, "armed edge dependency", err)
	if string(raw) != "[Unit]\nRequires=carlos-system-recover.service\nAfter=carlos-system-recover.service\n[Service]\nExecStart=\nExecStart=/opt/carlos/system/guard/carlos system guard-exec edge\n" {
		t.Fatal("guard dependencies differ", string(raw))
	}
	guard, err := os.Stat("/opt/carlos/system/guard/carlos")
	lifecycleCheck(t, "guard inode", err)
	current, err := os.Stat("/opt/carlos/carlos")
	lifecycleCheck(t, "executor inode", err)
	if os.SameFile(guard, current) {
		t.Fatal("guard must be an independent copy")
	}
}

type coldRootHarness struct {
	t               *testing.T
	model           *leasetest.VersionedBucket
	store           *release.DirStore
	reg             *registry.Registry
	client          *http.Client
	ingress         string
	cmd             *exec.Cmd
	ctl             func(...string) (string, error)
	env             map[string]string
	leoS3, sophieS3 *coldRootS3Counts
	sophieEndpoint  string
}

func newColdRootHarness(t *testing.T, mode string, wrapS3 ...func(http.Handler) http.Handler) *coldRootHarness {
	egressRootPrereqs(t)
	uid, gid := generationRunnerRegistryUser(t)
	deploymentDir := lifecycleHome + "/deployment"
	// The W6 ingress drain witness (ingressdrain_rootrunner_linux_test.go)
	// runs the terminate fixture's real agent, with its drain armed.
	terminateLike := mode == "terminate" || mode == ingressRootMode
	if terminateLike {
		deploymentDir = "/data/terminate-deployment"
	}
	for _, path := range []string{lifecycleHome, "/data", "/opt/carlos", "/run/carlos", "/run/carlos-control", "/etc/carlos", "/var/lib/carlos-claims", "/var/lib/carlos-release"} {
		lifecycleCheck(t, "exclusive root "+path, os.Mkdir(path, 0755))
		t.Cleanup(func() { lifecycleCheck(t, "remove owned root "+path, os.RemoveAll(path)) })
	}
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		for _, path := range []string{"/data/cold-sophie/edge.log", "/data/cold-sophie/restart.log"} {
			if raw, err := os.ReadFile(path); err == nil {
				t.Logf("%s:\n%s", path, raw)
			}
		}
		out, _ := exec.Command("journalctl", "--no-pager", "-n", "60", "-u", "carlos-edge.service", "-u", "carlos-instance-control.service", "-u", "carlos-system-recover.service").CombinedOutput()
		t.Logf("root fixture journal:\n%s", out)
	})
	lifecycleCheck(t, "private root authority", os.Chmod("/var/lib/carlos-claims", 0700))
	for _, path := range []string{deploymentDir, "/data/.instances", "/data/instances", "/run/carlos/.instances", "/run/carlos/instances", "/run/carlos/.logs", "/run/carlos/logs", "/opt/carlos/versions"} {
		lifecycleCheck(t, "tree", os.MkdirAll(path, 0755))
	}
	// openServiceRegistry creates the database as carlos. Match bootstrap and
	// the lifecycle fixture before that first open, not only after staging.
	for _, path := range []string{lifecycleHome, deploymentDir, "/data", "/data/.instances", "/data/instances", "/run/carlos", "/run/carlos/.instances", "/run/carlos/instances", "/run/carlos/.logs", "/run/carlos/logs"} {
		lifecycleCheck(t, "bootstrap service owner "+path, os.Chown(path, uid, gid))
	}
	for _, path := range []string{"/data/.instances", "/data/instances", "/run/carlos/.logs", "/run/carlos/logs"} {
		lifecycleCheck(t, "private instance tree "+path, os.Chmod(path, 0700))
	}
	model := leasetest.NewVersionedBucket()
	model.AddBucket("data")
	s3, _ := leasetest.NewS3Server(model)
	var s3Handler http.Handler = lifecycleS3(s3, model)
	for _, wrap := range wrapS3 {
		s3Handler = wrap(s3Handler)
	}
	if mode == "competing" {
		s3Handler = coldRootRaceS3(s3Handler)
	}
	leoS3, sophieS3 := &coldRootS3Counts{}, &coldRootS3Counts{}
	server := httptest.NewServer(leoS3.handler(s3Handler))
	receiverServer := httptest.NewServer(sophieS3.handler(s3Handler))
	t.Cleanup(receiverServer.Close)
	t.Cleanup(server.Close)
	lifecycleEnvironment(t, server.URL)
	t.Setenv("CARLOS_DEPLOYMENT_DIR", deploymentDir)
	t.Setenv("CARLOS_HOST_CLAIM", "")
	t.Setenv("CARLOS_REGION_HA", "true")
	t.Setenv("AWS_REGION", "eu-west-1")
	t.Setenv("AWS_DEFAULT_REGION", "eu-west-1")
	key := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{1}, ed25519.SeedSize))
	store := release.NewDirStore(deploymentDir)
	identity := handoverRecoveryIdentity(t, hostbox.Actor{Box: "box", Enrollment: strings.Repeat("a", 32), Revision: 1, Binding: "1", Region: "ie", FleetHomeRegion: "ie", ControlBucket: "deployment"})
	identity.HomeRegion = "ie"
	actor, err := identity.Verify(t.Context())
	lifecycleCheck(t, "guard fixture identity", err)
	// Migration fixtures seed placeholder executors. Install the real binary
	// and its signed identity afterwards, as the lifecycle root fixture does.
	filesSeedConstructionMigration(t, "/opt/carlos", actor.ControlBucket, actor.Box, actor.Enrollment)
	binary, err := os.Executable()
	lifecycleCheck(t, "binary", err)
	image, err := os.ReadFile(binary)
	lifecycleCheck(t, "binary bytes", err)
	lifecycleCheck(t, "executor", os.WriteFile("/opt/carlos/carlos", image, 0755))
	lifecycleCheck(t, "previous executor", os.WriteFile("/opt/carlos/carlos.prev", image, 0755))
	sum := sha256.Sum256(image)
	platform := runtime.GOOS + "-" + runtime.GOARCH
	pointer := release.SystemPointer{Schema: 1, Component: "router", Channel: "stable", Spread: "0s", PromotedAt: time.Now(), Current: release.SystemRelease{Version: "v2.0.0", ReleaseTag: "v2.0.0", MovesProtocol: 1, Artifacts: map[string]release.SystemArtifact{platform: {Key: release.SystemArtifactKey("v2.0.0", platform), SHA256: hex.EncodeToString(sum[:])}}}}
	identityBytes, err := release.SignRootEnvelope(release.RootSigner(key), pointer)
	lifecycleCheck(t, "executor identity", err)
	// Bootstrap the public root-owned identity namespace before arming guard,
	// as provisioning does; a fresh designated runner has no guard tree.
	identities, err := rootstate.Open("/opt/carlos/system/guard/identities", true, true)
	lifecycleCheck(t, "executor identities", err)
	lifecycleCheck(t, "executor identity persistence", identities.Write("v2.0.0.json", identityBytes))
	identities.Close()
	roster := hostactors.Roster{V: 1, HomeRegion: "ie", DeploymentBucket: actor.ControlBucket, Revision: 1, RequestLimitNS: int64(hostbox.RequestLimit), Boxes: map[string]hostactors.Box{actor.Box: {BoxID: actor.Box, Enrollment: actor.Enrollment, Namespace: actor.Namespace, Label: actor.Box, Region: actor.Region, Pool: "default", Cloud: hostactors.Cloud{Provider: actor.Cloud.Provider, Account: actor.Cloud.Account, Region: actor.Cloud.Region, InstanceID: actor.Cloud.InstanceID}, EvidenceSHA256: strings.Repeat("c", 64), CensusPublicKey: ed25519.NewKeyFromSeed(bytes.Repeat([]byte{2}, ed25519.SeedSize)).Public().(ed25519.PublicKey), State: "active"}}, Consoles: map[string]hostactors.Console{}, Holds: map[string]hostactors.Reservation{}, Activations: map[string]hostactors.Reservation{}}
	rosterBytes, err := release.SignRootEnvelope(release.RootSigner(key), roster)
	lifecycleCheck(t, "guard roster", err)
	_, err = store.Put(t.Context(), hostactors.Key, rosterBytes, "")
	lifecycleCheck(t, "guard roster persistence", err)
	coldRootArmGuard(t, store, key, actor, pointer)
	censusState, err := rootstate.Open(rootparticipation.Namespace, true, false)
	lifecycleCheck(t, "census store", err)
	census := rootparticipation.Census{Schema: 1, Box: actor.Box, Enrollment: actor.Enrollment, Migration: 1, Revision: 1, LaunchRevision: 1, Complete: true}
	censusBytes, err := json.Marshal(census)
	lifecycleCheck(t, "census fixture", err)
	lifecycleCheck(t, "census persistence", censusState.Write("census.json", censusBytes))
	censusState.Close()
	failures, err := rootstate.Open(rollout.RootFailuresDir, true, false)
	lifecycleCheck(t, "failures store", err)
	_, err = rollout.InitializeRootFailures(failures, rootUpdatesMigration(census), nil)
	lifecycleCheck(t, "failure migration", err)
	failures.Close()
	pins, err := rootstate.Open(release.RootGenerationsDir, true, false)
	lifecycleCheck(t, "generation pins", err)
	pins.Close()
	lifecycleInstallUnits(t)
	ctl := func(args ...string) (string, error) {
		out, err := exec.Command("systemctl", args...).CombinedOutput()
		return string(out), err
	}
	units := []string{"carlos-edge.service", "carlos-instance-probe.service"}
	if terminateLike {
		units = append(units, "carlos-instance-gen@.service")
	}
	if mode == ingressRootMode {
		units = append(units, ingressRootDrainUnit)
	}
	for _, name := range units {
		raw, err := unitsFS.ReadFile("units/" + name)
		lifecycleCheck(t, "production unit", err)
		path := filepath.Join("/etc/systemd/system", name)
		f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
		lifecycleCheck(t, "exclusive production unit", err)
		_, err = f.Write(raw)
		lifecycleCheck(t, "write production unit", err)
		lifecycleCheck(t, "close production unit", f.Close())
		t.Cleanup(func() { _, _ = ctl("stop", name); _ = os.Remove(path); _, _ = ctl("daemon-reload") })
	}
	secret := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	caFile := lifecycleHome + "/root-ca.pem"
	coldRootCertificate(t, store, caFile)
	_, err = store.Put(t.Context(), "control/edge-mesh-key", []byte(strings.Repeat("a", 64)), "")
	lifecycleCheck(t, "mesh key", err)
	env := map[string]string{"COLD_ROOT_SHARED": lifecycleHome, "RHASIM_MUTATE": os.Getenv("RHASIM_MUTATE"), "COLD_ROOT_MODE": mode, "COLD_ROOT_BOX": "leo", "COLD_ROOT_HTTPS": "127.0.0.1:443", "PLAN14_LIFECYCLE_GUARD": "1", "CARLOS_HOST_CLAIM": "", "CARLOS_REGION_HA": "true", "CARLOS_HIBERNATE_BUCKET": "data", "CARLOS_HIBERNATE_REGION": "eu-west-1", "CARLOS_HIBERNATE_PREFIX": "instances", "CARLOS_DATA_DIR": "/data", "CARLOS_OPT_DIR": "/opt/carlos", "CARLOS_DEPLOYMENT_DIR": deploymentDir, "CARLOS_DEPLOYMENT_BUCKET": actor.ControlBucket, "CARLOS_RELEASE_PUBKEY": base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey)), "CARLOS_SECRETS_KEY": secret, "CARLOS_S3_ENDPOINT": activationS3Fixture(t, store), "COLD_ROOT_DATA_ENDPOINT": server.URL, "AWS_ACCESS_KEY_ID": "test-key", "AWS_SECRET_ACCESS_KEY": "test-secret", "AWS_EC2_METADATA_DISABLED": "true", "AWS_CONFIG_FILE": "/nonexistent", "AWS_SHARED_CREDENTIALS_FILE": "/nonexistent", "AWS_REGION": "eu-west-1", "SSL_CERT_FILE": caFile, "TMPDIR": "/run/carlos", "PATH": os.Getenv("PATH")}
	if mode == ingressRootMode {
		ingressRootEnv(t, env)
	}
	var lines []string
	for name, value := range env {
		lines = append(lines, name+"="+value)
	}
	lifecycleCheck(t, "host environment", os.WriteFile("/etc/carlos/host.env", []byte(strings.Join(lines, "\n")+"\n"), 0600))
	reg, err := openServiceRegistry("/data/registry.db")
	lifecycleCheck(t, "registry", err)
	t.Cleanup(func() { reg.Close() })
	gateHash, err := gate.Hash("cold-root-password")
	lifecycleCheck(t, "selected gate", err)
	rec := provision.Record{Gate: gateHash, Schema: 1, Host: lifecycleHost, Account: "bab", App: "lifecycle", Channel: "stable", HA: true, CreatedAt: time.Now().UTC()}
	raw, err := json.Marshal(rec)
	lifecycleCheck(t, "record encode", err)
	_, err = store.Put(t.Context(), provision.RecordKey(rec.Account, rec.App, rec.Host), raw, "")
	lifecycleCheck(t, "record", err)
	sibling := rec
	sibling.Host = lifecycleSibling
	siblingRaw, err := json.Marshal(sibling)
	lifecycleCheck(t, "sibling record encode", err)
	_, err = store.Put(t.Context(), provision.RecordKey(sibling.Account, sibling.App, sibling.Host), siblingRaw, "")
	lifecycleCheck(t, "sibling record", err)
	cfg := provision.ReconcileConfig{DataDir: "/data", Layout: func(context.Context, release.Store) (string, error) { return release.LayoutModeNested, nil }}
	lifecycleCheck(t, "provision real HA record", provision.Reconcile(t.Context(), store, reg, cfg))
	if mode == "departure-sidecar" {
		departureSidecarCreate(t, store, reg, cfg)
	}

	manifest := release.Manifest{App: "lifecycle", Version: "v1", Kind: "binary", Artifacts: map[string]release.Artifact{release.AdoptPlatform(): {}}}
	lifecycleCheck(t, "ship", release.Ship(t.Context(), store, "bab", manifest, map[string][]byte{release.AdoptPlatform(): image}))
	lifecycleCheck(t, "promote", release.Promote(t.Context(), store, key, "bab", "lifecycle", "stable", "v1"))
	_, _, err = release.StageSignedHead(t.Context(), store, key.Public().(ed25519.PublicKey), nil, "/opt/carlos", registry.Route{Host: lifecycleHost, Account: "bab", App: "lifecycle", Channel: "stable"})

	lifecycleCheck(t, "stage signed app", err)
	lifecycleCheck(t, "point live", release.PointLive(context.Background(), nil, "/opt/carlos", lifecycleHost, "bab", "v1", "lifecycle"))
	lifecycleCheck(t, "point sibling live", release.PointLive(context.Background(), nil, "/opt/carlos", lifecycleSibling, "bab", "v1", "lifecycle"))
	if terminateLike {
		for _, host := range []string{lifecycleHost, lifecycleSibling} {
			lifecycleCheck(t, "install managed fixture build", release.MaterializeHost(t.Context(), reg, store, key.Public().(ed25519.PublicKey), "/opt/carlos", "/data", host))
			row, err := reg.Get(host)
			lifecycleCheck(t, "installed fixture row", err)
			if row == nil || row.Version != "v1" {
				t.Fatalf("fixture build was not adopted: %+v", row)
			}
		}
	}

	if mode == "departure-sidecar" {
		lifecycleCheck(t, "point sidecar live", release.PointLive(context.Background(), nil, "/opt/carlos", departureSidecarHost, "bab", "v1", "lifecycle"))
	}
	for _, path := range []string{"/data", "/run/carlos", lifecycleHome} {
		lifecycleCheck(t, "fixture service owner", filepath.Walk(path, func(path string, _ os.FileInfo, err error) error {
			if err != nil {
				return err
			}
			return os.Chown(path, uid, gid)
		}))
	}
	var last []byte
	ident := edgesFile{Box: "leo", Region: "eu-west-1", Placement: "ie", DataBucket: "data", SecretsKeyFP: "shared", HibernationConfigured: true, Capabilities: []string{capRegionHA1}, Headroom: &edgeHeadroom{MemFreeMiB: 800, MemTotalMiB: 1000, DiskFreeMiB: 500, DiskTotalMiB: 1000}}
	lifecycleCheck(t, "selected publication", edgesFileWrite(t.Context(), store, reg, ident, "127.0.0.1", &last, true))
	ident.Box, ident.Headroom.MemFreeMiB = "sophie", 300
	last = nil
	lifecycleCheck(t, "ingress publication", edgesFileWrite(t.Context(), store, reg, ident, "127.0.0.2", &last, true))
	for _, name := range systemUnitFiles {
		path := filepath.Join("/etc/systemd/system", name)
		if _, e := os.Lstat(path); os.IsNotExist(e) {
			t.Cleanup(func() { _, _ = ctl("disable", "--now", name); _ = os.Remove(path); _, _ = ctl("daemon-reload") })
		}
	}

	controlDropin := "/etc/systemd/system/carlos-instance-control.service.d"
	lifecycleCheck(t, "exclusive control fixture environment", os.Mkdir(controlDropin, 0755))
	lifecycleCheck(t, "control fixture environment", os.WriteFile(filepath.Join(controlDropin, "10-cold-root.conf"), []byte("[Service]\nEnvironmentFile=/etc/carlos/host.env\n"), 0644))
	t.Cleanup(func() {
		_, _ = ctl("stop", "carlos-instance-control.service")
		_ = os.RemoveAll(controlDropin)
		_, _ = ctl("daemon-reload")
	})
	ensureSystemUnits("/etc", "/opt/carlos/system/router/lock", ctl, ctl, t.Logf)
	out, err := ctl("daemon-reload")
	lifecycleCheck(t, out, err)
	out, err = ctl("start", "data-instances.mount", "run-carlos-instances.mount", "run-carlos-logs.mount")
	lifecycleCheck(t, out, err)
	dropin := "/run/systemd/system/carlos-edge.service.d"
	lifecycleCheck(t, "exclusive edge fixture drop-in", os.Mkdir(dropin, 0755))
	lifecycleCheck(t, "disable fixture automatic restart", os.WriteFile(filepath.Join(dropin, "10-cold-root.conf"), []byte("[Service]\nRestart=no\n"), 0644))
	t.Cleanup(func() {
		_, _ = ctl("stop", "carlos-edge.service")
		_ = os.RemoveAll(dropin)
		_, _ = ctl("daemon-reload")
	})
	_, err = ctl("daemon-reload")
	lifecycleCheck(t, "fixture daemon reload", err)
	coldRootProbeFixtures(t, uid, gid)
	coldRootPrepareView(t, store, mode)
	if strings.HasPrefix(mode, "departure-") {
		departureRootIdentities(t, store)
	}
	lifecycleCheck(t, "fault publication owner", filepath.Walk(deploymentDir+"/control", func(path string, _ os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		return os.Chown(path, uid, gid)
	}))
	if mode == "switch-off" {
		env["CARLOS_REGION_HA"] = "0"
	}
	if mode == "missing-proof" {
		env["COLD_ROOT_NO_PROOF"] = "1"
	}
	var envLines []string
	for k, v := range env {
		envLines = append(envLines, k+"="+v)
	}
	lifecycleCheck(t, "scenario environment", os.WriteFile("/etc/carlos/host.env", []byte(strings.Join(envLines, "\n")+"\n"), 0600))
	out, err = ctl("start", "carlos-edge.service")
	lifecycleCheck(t, out, err)
	if terminateLike {
		f := &coldRootHarness{t: t, model: model, store: store, reg: reg, ctl: ctl, env: env}
		f.waitLeo()
		return f
	}
	ingress := "/data/cold-sophie"
	lifecycleCheck(t, "ingress dir", os.Mkdir(ingress, 0755))
	lifecycleCheck(t, "ingress owner", os.Chown(ingress, uid, gid))
	ingressReg, err := registry.Open(filepath.Join(ingress, "registry.db"))
	lifecycleCheck(t, "ingress registry", err)
	route, err := reg.Get(lifecycleHost)
	lifecycleCheck(t, "provisioned row", err)
	if route == nil || !route.HA {
		t.Fatal("provisioning did not produce an HA route")
	}
	ingressRoute := *route
	if mode == "production" {
		ingressRoute.Gate, err = gate.Hash("ingress-must-not-run-this-gate")
	}
	lifecycleCheck(t, "ingress gate", err)
	lifecycleCheck(t, "ingress row", ingressReg.Upsert(ingressRoute))
	siblingRoute, err := reg.Get(lifecycleSibling)
	lifecycleCheck(t, "sibling route", err)
	if siblingRoute == nil {
		t.Fatal("missing provisioned sibling")
	}
	lifecycleCheck(t, "ingress sibling row", ingressReg.Upsert(*siblingRoute))
	ingressReg.Close()
	lifecycleCheck(t, "ingress registry owner", filepath.Walk(ingress, func(p string, _ os.FileInfo, e error) error {
		if e != nil {
			return e
		}
		return os.Chown(p, uid, gid)
	}))
	addr := "127.0.0.2:443"
	cmd := exec.Command("/opt/carlos/carlos", "-test.run=^TestColdPlacementRootAgent$", "-test.v", "-test.timeout=15m")
	cmd.Dir = ingress
	cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}, AmbientCaps: []uintptr{unix.CAP_NET_BIND_SERVICE}}
	for name, value := range env {
		switch name {
		case "COLD_ROOT_DATA_ENDPOINT":
			value = receiverServer.URL
		case "CARLOS_DEPLOYMENT_DIR":
			if mode == "competing" {
				value = coldRootDivergentView(t, ingress)
			}
		case "COLD_ROOT_NO_PROOF":
			value = ""
		case "COLD_ROOT_BOX":
			value = "sophie"
		case "COLD_ROOT_HTTPS":
			value = addr
		case "CARLOS_DATA_DIR":
			value = ingress
		case "TMPDIR":
			value = ingress
		}
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	log, err := os.Create(filepath.Join(ingress, "edge.log"))
	lifecycleCheck(t, "ingress log", err)
	cmd.Stdout, cmd.Stderr = log, log
	lifecycleCheck(t, "start ingress process", cmd.Start())
	t.Cleanup(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		timer := time.AfterFunc(15*time.Second, func() { _ = cmd.Process.Kill() })
		_ = cmd.Wait()
		timer.Stop()
		log.Close()
	})
	caBytes, err := os.ReadFile(caFile)
	lifecycleCheck(t, "parent CA", err)
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caBytes) {
		t.Fatal("invalid fixture CA")
	}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}, DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}}, Timeout: 45 * time.Second}
	t.Cleanup(client.CloseIdleConnections)
	deadline := time.Now().Add(2 * time.Minute)
	for {
		conn, err := net.DialTimeout("tcp", addr, time.Second)
		if err == nil {
			conn.Close()
			break
		}
		if time.Now().After(deadline) {
			raw, _ := os.ReadFile(log.Name())
			t.Fatalf("ingress never listened: %s", raw)
		}
		time.Sleep(100 * time.Millisecond)
	}

	f := &coldRootHarness{t: t, model: model, store: store, reg: reg, client: client, ingress: ingress, cmd: cmd, ctl: ctl, env: env, leoS3: leoS3, sophieS3: sophieS3, sophieEndpoint: receiverServer.URL}
	f.waitLeo()
	return f
}
