package host

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	_ "unsafe"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease/locktest"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

//go:linkname startupForwardDial github.com/carlosframework/platform/internal/edge.forwardDial
var startupForwardDial func(context.Context, string, string) (net.Conn, error)

//go:linkname startupBackhaulRoots github.com/carlosframework/platform/internal/edge.backhaulRootCAs
var startupBackhaulRoots *x509.CertPool

func TestHAIngressStartupWiring(t *testing.T) {
	src, err := os.ReadFile("agent.go")
	if err != nil {
		t.Fatal(err)
	}
	body := string(src)
	start := strings.Index(body, "runHAIngressStartup(agentCtx, openDeployStore, boxJudge, reg)")
	if strings.Count(body, "runHAIngressStartup(agentCtx, openDeployStore, boxJudge, reg)") != 1 || start < 0 || start < strings.Index(body, "armChangeIndex(agentCtx,") || start > strings.Index(body, "go instancesLoop(") {
		t.Fatal("agent does not build the ingress projection at startup after arming the index and before starting instancesLoop")
	}
}

func TestHAIngressStartupForwards(t *testing.T) {
	testHAIngressStartupForwards(t, false)
}

func TestHAIngressStartupNames(t *testing.T) {
	testHAIngressStartupForwards(t, true)
}

func testHAIngressStartupForwards(t *testing.T, names bool) {
	failures := []string{"", "accounts/"}
	if names {
		failures = append(failures, domains.ClaimsPrefix, "control/edges/")
	}
	for _, indexed := range []bool{false, true} {
		for _, failure := range failures {
			t.Run(fmt.Sprintf("indexed=%v/failure=%s", indexed, failure), func(t *testing.T) {
				disarmView(t)
				oldAliases := boxHAIngress.aliases.Load()
				boxHAIngress.aliases.Store(nil)
				aliasClaimCache.Reset()
				oldAuthority := boxAssetAuthority
				boxAssetAuthority = newAssetAuthority(nil)
				t.Cleanup(func() {
					boxHAIngress.aliases.Store(oldAliases)
					aliasClaimCache.Reset()
					boxAssetAuthority = oldAuthority
				})
				oldRoutes, oldNames, oldEpoch := boxHAIngress.routes.Load(), boxHAIngress.regional.Load(), boxHAIngress.epoch
				boxHAIngress.routes.Store(nil)
				boxHAIngress.regional.Store(nil)
				boxHAIngress.epoch = 0
				t.Cleanup(func() {
					boxHAIngress.routes.Store(oldRoutes)
					boxHAIngress.regional.Store(oldNames)
					boxHAIngress.epoch = oldEpoch
				})
				w := newCIWorld(t)
				t.Setenv("CARLOS_REGION", "")
				t.Setenv("CARLOS_REGION_HA", "1")
				t.Setenv("CARLOS_POOLS", "other")
				fx := locktest.NewLockFixture(t)
				rec := provision.Record{Schema: 1, Host: "example.com", Slug: "ha", Account: w.acct, App: "shop", Channel: "stable", Pool: "ha", HA: true, CreatedAt: time.Now()}
				if err := provision.CreateRecord(t.Context(), w.live, rec); err != nil {
					t.Fatal(err)
				}
				hosts := []string{rec.Host}
				if names {
					hosts = []string{"alias.example.net", "regional.example.net"}
					for _, claim := range []domains.Claim{
						{Schema: 1, Host: hosts[0], Route: rec.Host, Account: rec.Account, App: rec.App},
						{Schema: 2, Host: hosts[1], Route: rec.Host, Account: rec.Account, App: rec.App, Placements: []domains.Placement{{Region: "", Host: rec.Host}}},
					} {
						claim.CreatedAt = time.Now().UTC().Format(time.RFC3339)
						data, err := json.Marshal(claim)
						if err != nil {
							t.Fatal(err)
						}
						if _, err := w.live.Put(t.Context(), domains.ClaimKey(claim.Host), data, ""); err != nil {
							t.Fatal(err)
						}
					}
				}
				if indexed {
					armView(t, w.live)
				}
				reg := edgesTestRegistry(t)
				peerReg := edgesTestRegistry(t)
				if err := peerReg.Upsert(registry.Route{Host: rec.Host, Account: rec.Account, App: rec.App, Pool: rec.Pool, HA: true, Hibernate: true, Socket: "/unused"}); err != nil {
					t.Fatal(err)
				}
				for _, peer := range []struct {
					name, ip, pool string
					reg            *registry.Registry
				}{
					{"ingress", "127.0.0.1", "other", reg}, {"holder", "127.0.0.2", "ha", peerReg},
				} {
					t.Setenv("CARLOS_POOLS", peer.pool)
					var last []byte
					yes, no := true, false
					ident := edgesFile{ServedPools: (provision.ReconcileConfig{Pools: []string{peer.pool}}).ServedPools(), Box: peer.name, Region: "eu-west-1", DataBucket: fx.Bucket, SecretsKeyFP: "shared", HibernationConfigured: true, Capabilities: []string{capRegionHA1}, BoxRole: "serve", Admitted: &yes, Drained: &no, Headroom: &edgeHeadroom{MemFreeMiB: 300, MemTotalMiB: 1000, DiskFreeMiB: 300, DiskTotalMiB: 1000}}
					if err := edgesFileWrite(t.Context(), w.live, peer.reg, ident, peer.ip, &last, true); err != nil {
						t.Fatal(err)
					}
				}
				t.Setenv("CARLOS_POOLS", "other")
				stale := registry.Route{Host: rec.Host, Account: rec.Account, App: rec.App, Pool: rec.Pool, Hibernate: true, Provisioned: true, Socket: "/unused"}
				if !names {
					if err := reg.Upsert(stale); err != nil {
						t.Fatal(err)
					}
					row, err := reg.Get(stale.Host)
					if err != nil || row == nil {
						t.Fatalf("stale fixture: %v", err)
					}
					stale = *row
				}
				if _, err := w.live.Put(t.Context(), "control/edge-mesh-key", []byte(strings.Repeat("a", 64)), ""); err != nil {
					t.Fatal(err)
				}
				var deliveries atomic.Int32
				peer := httptest.NewUnstartedServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
					if r.Header.Get("X-Carlos-Hop-Auth") == "" || (r.Host != rec.Host && r.Host != "alias.example.net" && r.Host != "regional.example.net") {
						t.Errorf("unsigned or wrong host: %s %v", r.Host, r.Header)
					}
					deliveries.Add(1)
					io.WriteString(rw, "forwarded")
				}))
				pub, key, err := ed25519.GenerateKey(rand.Reader)
				if err != nil {
					t.Fatal(err)
				}
				cert := &x509.Certificate{SerialNumber: big.NewInt(1), DNSNames: []string{rec.Host, "*.example.net"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
				der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
				if err != nil {
					t.Fatal(err)
				}
				peer.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
				peer.StartTLS()
				defer peer.Close()
				oldDial, oldRoots := startupForwardDial, startupBackhaulRoots
				startupBackhaulRoots = x509.NewCertPool()
				startupBackhaulRoots.AddCert(peer.Certificate())
				startupForwardDial = func(ctx context.Context, network, addr string) (net.Conn, error) {
					if !strings.HasPrefix(addr, "127.0.0.2:") {
						return nil, fmt.Errorf("unexpected target %s", addr)
					}
					return (&net.Dialer{}).DialContext(ctx, network, peer.Listener.Addr().String())
				}
				defer func() { startupForwardDial, startupBackhaulRoots = oldDial, oldRoots }()
				cfg := activator.Config{Bucket: fx.Bucket, Idle: time.Hour, Self: func() hafresh.Self { return hafresh.Self{Ref: "ingress", IID: "i-ingress"} }}
				svc := activator.New(cfg, &activator.ExecBackend{Cfg: cfg, ServedPools: (provision.ReconcileConfig{Pools: []string{"other"}}).ServedPools}, nil)
				defer svc.Shutdown(context.Background())
				e, err := edge.New(reg, svc)
				if err != nil {
					t.Fatal(err)
				}
				edge.WithBoxLabel("ingress")(e)
				e.EnableStatic(w.live, ed25519.NewKeyFromSeed(make([]byte, 32)).Public().(ed25519.PublicKey), t.TempDir())
				e.SetHAIngressLookup(boxHAIngress.lookup)
				if e.ArmHomeMap() == nil {
					t.Fatal("peer view not armed")
				}
				snapshot := e.DutySnapshot(registry.Route{Host: rec.Host, Account: rec.Account, App: rec.App, Pool: rec.Pool, HA: true})
				if !snapshot.Usable || !snapshot.LocalDenied || len(snapshot.Serving) != 1 || snapshot.Serving[0].BoxID != "holder" {
					t.Fatalf("startup peer view: %+v", snapshot)
				}
				request := func(host string) *httptest.ResponseRecorder {
					r := httptest.NewRequest(http.MethodPost, "https://"+host+"/", strings.NewReader("once"))
					rw := httptest.NewRecorder()
					e.ServeHTTP(rw, r)
					return rw
				}
				if failure != "" {
					w.live.setFailList(failure)
				}
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan struct{})
				go func() {
					defer close(done)
					runHAIngressStartup(ctx, func(context.Context) (release.Store, error) { return startupAliasStore{w.live}, nil }, newBoxJudge(claimsOffEnv), reg)
				}()
				defer func() { cancel(); <-done }()
				start := time.Now()
				if failure != "" {
					deadline := time.Now().Add(time.Second)
					for (boxHAIngress.routes.Load() == nil || ((failure == domains.ClaimsPrefix || failure == "control/edges/") && boxHAIngress.aliases.Load() == nil)) && time.Now().Before(deadline) {
						time.Sleep(time.Millisecond)
					}
					if boxHAIngress.routes.Load() == nil {
						t.Fatal("initial failure was not published")
					}
					for _, host := range hosts {
						rw := request(host)
						if (rw.Code != 404 && rw.Code != 503) || (!names && (rw.Code != 503 || rw.Header().Get("X-Carlos-Holder") != "none")) || deliveries.Load() != 0 {
							t.Fatalf("failed projection served %s: %d", host, rw.Code)
						}
						if rt, _ := boxHAIngress.lookup(host); rt.HA {
							t.Fatalf("failed projection usable for %s", host)
						}
					}
					w.live.setFailList("")
				}
				select {
				case <-done:
				case <-time.After(9 * time.Second):
					t.Fatal("startup did not publish within 10 seconds without instancesLoop")
				}
				if rt, ok := boxHAIngress.lookup(rec.Host); !ok || !rt.HA {
					t.Fatalf("startup projection missing: %+v %v", rt, ok)
				}
				for _, host := range hosts {
					t.Run(host, func(t *testing.T) {
						before := deliveries.Load()
						rw := request(host)
						if rw.Code != 200 || rw.Body.String() != "forwarded" || deliveries.Load() != before+1 {
							t.Fatalf("startup forward %s: %d %q deliveries=%d", host, rw.Code, rw.Body.String(), deliveries.Load()-before)
						}
					})
				}
				if time.Since(start) >= 10*time.Second {
					t.Fatal("forward took 10 seconds")
				}
				if rows, err := reg.List(); err != nil || (names && len(rows) != 0) || (!names && (len(rows) != 1 || rows[0] != stale)) {
					t.Fatalf("ingress acquired local routes: %+v %v", rows, err)
				}
				for _, req := range fx.Requests() {
					if strings.HasPrefix(req, "PUT ") {
						t.Fatalf("ingress acquired a lease: %s", req)
					}
				}
				t.Logf("forwarded in %s without instancesLoop", time.Since(start).Round(time.Millisecond))
			})
		}
	}
}

func TestHAIngressStartupCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	var calls int
	runHAIngressStartup(ctx, func(context.Context) (release.Store, error) {
		calls++
		cancel()
		return nil, fmt.Errorf("store unavailable")
	}, nil, nil)
	if calls != 1 {
		t.Fatalf("cancelled startup opened store %d times", calls)
	}
}

func TestHAIngressStartupLockDeadline(t *testing.T) {
	reconcileMu.Lock()
	defer reconcileMu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := refreshHAIngressAtStart(ctx, func(context.Context) (release.Store, error) {
		t.Fatal("opened store after timing out waiting for reconcile")
		return nil, nil
	}, nil)
	if err != context.DeadlineExceeded || time.Since(start) > time.Second {
		t.Fatalf("startup lock deadline: %v, %s", err, time.Since(start))
	}
}

func TestHAIngressStartupAliasLockDeadline(t *testing.T) {
	aliasPassMu.Lock()
	defer aliasPassMu.Unlock()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	start := time.Now()
	complete, err := aliasPassReportingComplete(ctx, nil, nil, &aliasClaimCache, boxAssetAuthority, "", false)
	if complete || err != context.DeadlineExceeded || time.Since(start) > time.Second {
		t.Fatalf("startup alias lock deadline: complete=%v err=%v elapsed=%s", complete, err, time.Since(start))
	}
}

type startupAliasStore struct{ *ciCountingStore }

func (s startupAliasStore) ListMod(ctx context.Context, prefix string) ([]release.KeyMod, error) {
	if s.listFails(prefix) {
		return nil, fmt.Errorf("list mods refused")
	}
	return s.DirStore.ListMod(ctx, prefix)
}
