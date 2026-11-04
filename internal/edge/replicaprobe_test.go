package edge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/controlsock"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/tunnelclient"
	"github.com/carlosframework/platform/internal/unixdial"
)

type replicaProbeLeg struct{ ctx context.Context }

func (l replicaProbeLeg) Context() context.Context { return l.ctx }
func (l replicaProbeLeg) Done()                    {}

type replicaProbeAct struct {
	*genActivator
	copy    replicas.Copy
	probes  int
	onProbe func()
}

func (a *replicaProbeAct) ProbeCopy(context.Context, string) (replicas.Copy, error) {
	a.probes++
	if a.onProbe != nil {
		a.onProbe()
	}
	return a.copy, nil
}
func (a *replicaProbeAct) AdmitHeldLeg(ctx context.Context, _ registry.Route) (HeldLeg, error) {
	return replicaProbeLeg{ctx}, nil
}

func replicaLanding(t *testing.T, h http.Handler) (*Edge, *replicaProbeAct) {
	t.Helper()
	dir := genSockDir(t)
	app := startGenApp(t, filepath.Join(dir, "serving.sock"), h)
	reg := openReg(t)
	rt := registry.Route{Host: "shop.example.com", Kind: "instance", Status: "ready", Account: "bab", App: "shop", Region: "fleet/pi", Stateless: true, FleetBoxes: `["a","b"]`, Copies: 2, ReplicaRevision: 7, ReplicaIncarnation: "life", Socket: filepath.Join(dir, "wrong.sock")}
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	act := &replicaProbeAct{genActivator: &genActivator{fakeGens: newFakeGens(true)}, copy: replicas.Copy{Host: rt.Host, Account: rt.Account, App: rt.App, Fleet: "pi", Box: "a", BootID: "boot", Incarnation: "life", AssignmentRevision: 7, Generation: 12, Version: "v1", Digest: "digest", State: "running", Socket: app.sock}}
	e, err := New(reg, act)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	e.box = "a"
	return e, act
}

func replicaRequest(t *testing.T, handler http.Handler, marker string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "http://shop.example.com"+replicaProbePath, nil)
	r.Header.Set(tunnelclient.ReplicaProbeHeader, marker)
	r.Header.Set("Authorization", "Bearer secret")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if strings.Contains(w.Body.String(), "secret") || strings.Contains(w.Body.String(), ".sock") {
		t.Fatal("private data in reply")
	}
	return w
}

func TestReplicaProbeLandingRefusesPublic(t *testing.T) {
	var hits atomic.Int64
	e, act := replicaLanding(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); w.WriteHeader(200) }))
	if w := replicaRequest(t, e, "1"); w.Code != 404 {
		t.Fatalf("public forged marker: %d", w.Code)
	}
	if w := replicaRequest(t, tunnelclient.Mark(e), ""); w.Code != 404 {
		t.Fatalf("tunnel without marker: %d", w.Code)
	}
	if w := replicaRequest(t, tunnelclient.Mark(e), "2"); w.Code != 404 {
		t.Fatalf("wrong marker: %d", w.Code)
	}
	for _, ingress := range []string{"door", "backhaul"} {
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if ingress == "door" {
				r = r.WithContext(context.WithValue(r.Context(), doorCallerKey{}, doorCaller{"bab", "shop"}))
			} else {
				r.Header.Set(hopHeader, "forged")
			}
			e.ServeHTTP(w, r)
		})
		if w := replicaRequest(t, tunnelclient.Mark(h), "1"); w.Code != 404 {
			t.Fatalf("%s: %d", ingress, w.Code)
		}
	}
	// A PUBLIC hub route must refuse before its proxy can turn the forged
	// request into an authenticated tunnel request on a box.
	var forwarded atomic.Int64
	_, hub, _ := forwardHubAndBox(t, []registry.Route{forwardRow("shop.example.com", "home", fwdOwner)}, nil, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		forwarded.Add(1)
		if r.Header.Get(tunnelclient.ReplicaProbeHeader) != "" {
			t.Error("public marker crossed tunnel")
		}
		w.WriteHeader(200)
	}))
	if w := replicaRequest(t, hub, "1"); w.Code != 404 || forwarded.Load() != 0 {
		t.Fatalf("public hub: %d forwarded=%d", w.Code, forwarded.Load())
	}
	ordinary := httptest.NewRequest("GET", "http://shop.example.com/", nil)
	ordinary.Header.Set(tunnelclient.ReplicaProbeHeader, "1")
	ordinaryReply := httptest.NewRecorder()
	hub.ServeHTTP(ordinaryReply, ordinary)
	if ordinaryReply.Code != 200 || forwarded.Load() != 1 {
		t.Fatalf("hub fixture did not forward ordinary request: %d", ordinaryReply.Code)
	}
	if act.probes != 0 || hits.Load() != 0 {
		t.Fatal("untrusted ingress probed")
	}
	if w := replicaRequest(t, tunnelclient.Mark(e), "1"); w.Code != 200 {
		t.Fatalf("private landing: %d %s", w.Code, w.Body.String())
	}
	if hits.Load() != 1 {
		t.Fatal("valid private probe did not reach app")
	}
	// Both forwarding boundaries scrub even on ordinary URLs.
	r := httptest.NewRequest("GET", "http://missing.example.com/", nil)
	r.Header.Set(tunnelclient.ReplicaProbeHeader, "1")
	e.ServeHTTP(httptest.NewRecorder(), r)
	if r.Header.Get(tunnelclient.ReplicaProbeHeader) != "" {
		t.Fatal("request scrub retained marker")
	}
	r.Header.Set(tunnelclient.ReplicaProbeHeader, "1")
	pr := &httputil.ProxyRequest{In: r, Out: r.Clone(r.Context())}
	scrubTunnelMarkers(pr)
	if pr.Out.Header.Get(tunnelclient.ReplicaProbeHeader) != "" {
		t.Fatal("rewrite retained marker")
	}
}

func TestReplicaProbeStatusRange(t *testing.T) {
	for _, code := range []int{200, 302, 404, 499, 500, 503} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			var hits atomic.Int64
			e, _ := replicaLanding(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				if r.URL.Path != "/" || r.Method != "GET" || r.Header.Get("Authorization") != "" || r.Header.Get(tunnelclient.ReplicaProbeHeader) != "" {
					t.Error("not a clean GET /")
				}
				w.Header().Set("Location", "/login")
				w.WriteHeader(code)
				_, _ = w.Write([]byte(strings.Repeat("x", 8192)))
			}))
			w := replicaRequest(t, tunnelclient.Mark(e), "1")
			var c replicas.Copy
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &c) != nil {
				t.Fatalf("%d: %s", w.Code, w.Body.String())
			}
			if c.Healthy != replicas.HealthyStatus(code) || hits.Load() != 1 {
				t.Fatalf("health=%v hits=%d", c.Healthy, hits.Load())
			}
		})
	}
}

func TestReplicaProbeAssignedIdentity(t *testing.T) {
	for _, field := range []string{"lifetime", "revision", "box", "account", "fleet", "build", "boot", "state"} {
		t.Run(field, func(t *testing.T) {
			e, a := replicaLanding(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("mismatched identity reached app") }))
			switch field {
			case "lifetime":
				a.copy.Incarnation = "old"
			case "revision":
				a.copy.AssignmentRevision--
			case "box":
				a.copy.Box = "b"
			case "account":
				a.copy.Account = "other"
			case "fleet":
				a.copy.Fleet = "other"
			case "build":
				a.copy.Digest = ""
			case "boot":
				a.copy.BootID = ""
			case "state":
				a.copy.State = "starting"
			}
			if w := replicaRequest(t, tunnelclient.Mark(e), "1"); w.Code != 503 {
				t.Fatalf("%d: %s", w.Code, w.Body.String())
			}
		})
	}
}

type replicaClosedAdmission struct{}

func (replicaClosedAdmission) TenantAdmitted() bool { return false }
func TestReplicaProbeAdmissionAndTimeout(t *testing.T) {
	e, a := replicaLanding(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	e.admission = replicaClosedAdmission{}
	if w := replicaRequest(t, tunnelclient.Mark(e), "1"); w.Code != 503 || a.probes != 0 {
		t.Fatal("closed admission was probed")
	}
	e.admission = nil
	start := time.Now()
	if w := replicaRequest(t, tunnelclient.Mark(e), "1"); w.Code != 503 {
		t.Fatalf("timed-out probe: %d", w.Code)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("probe exceeded timeout")
	}
}

func TestReplicaHealthAppDoorRefusesSnapshot(t *testing.T) {
	s := newDoorScene(t)
	w := s.do(t, "GET", doorOwnHost, "/__carlos/replica-probe", s.key, map[string]string{tunnelclient.ReplicaProbeHeader: "1"}, nil)
	if w.Code != 404 || upstreamCalls(s.own) != 0 {
		t.Fatalf("door private probe: %d", w.Code)
	}
	w = s.do(t, "GET", doorOwnHost, "/replica-health", s.key, nil, nil)
	if w.Code != 200 || w.Body.String() != doorOwnBody {
		t.Fatalf("door snapshot URL must be an ordinary app URL: %d %s", w.Code, w.Body.String())
	}
}

func TestReplicaProbeServingGenerationChanges(t *testing.T) {
	e, a := replicaLanding(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) }))
	a.onProbe = func() {
		if a.probes == 3 {
			a.copy.Generation++
		}
	}
	if w := replicaRequest(t, tunnelclient.Mark(e), "1"); w.Code != 503 {
		t.Fatalf("retired generation accepted: %d", w.Code)
	}
	if a.served.Load() != 0 {
		t.Fatal("probe entered request accounting")
	}
}

func TestReplicaProbeCheckedSocket(t *testing.T) {
	for _, kind := range []string{"control", "symlink"} {
		t.Run(kind, func(t *testing.T) {
			var hits atomic.Int64
			e, a := replicaLanding(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); w.WriteHeader(200) }))
			want := unixdial.ErrControlEndpoint
			if kind == "control" {
				a.copy.Socket = controlsock.Path
			} else {
				link := filepath.Join(filepath.Dir(a.copy.Socket), "alias.sock")
				if err := os.Symlink(a.copy.Socket, link); err != nil {
					t.Fatal(err)
				}
				a.copy.Socket = link
				want = unixdial.ErrPeerMismatch
			}
			// No privileged control listener is created: the checked dial must
			// reject that reserved path before attempting connect. A symlink
			// reaches our fixture listener, but sends no HTTP request to it.
			conn, err := unixdial.Checked(t.Context(), &net.Dialer{}, a.copy.Socket)
			if conn != nil {
				conn.Close()
				t.Fatal("unsafe socket connected")
			}
			if !errors.Is(err, want) {
				t.Fatalf("dial error=%v want %v", err, want)
			}
			w := replicaRequest(t, tunnelclient.Mark(e), "1")
			var c replicas.Copy
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &c) != nil || c.Healthy || c.Reason != replicaFailed || hits.Load() != 0 {
				t.Fatalf("unsafe probe: status=%d copy=%+v hits=%d", w.Code, c, hits.Load())
			}
		})
	}
}

func TestReplicaProbeMalformedHostRefused(t *testing.T) {
	e, a := replicaLanding(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("invalid request reached app") }))
	rt, err := e.reg.Get(a.copy.Host)
	if err != nil {
		t.Fatal(err)
	}
	rt.Host = "bad%zz"
	a.copy.Host = rt.Host
	r := httptest.NewRequest("GET", "http://shop.example.com"+replicaProbePath, nil)
	w := httptest.NewRecorder()
	e.serveReplicaProbe(w, r, rt.Host, *rt, true)
	if w.Code != 503 {
		t.Fatalf("malformed host: %d", w.Code)
	}
}

func TestReplicaProbeLandingUnderBurstProtection(t *testing.T) {
	t.Setenv("CARLOS_EDGE_PROTECT", "block")
	var hits atomic.Int64
	e, a := replicaLanding(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1); w.WriteHeader(200) }))
	g := burstArm(t, e)
	for range burstThreshold {
		e.burst.note("bab/shop", burstScanner)
	}
	if _, _, cooling := e.burst.cooling(burstScanner); !cooling {
		t.Fatal("fixture not in cooldown")
	}
	e.steeringHost = a.copy.Host // same host, but steering only answers GET /.
	r := httptest.NewRequest("GET", "http://"+a.copy.Host+replicaProbePath, nil)
	r.Header.Set(tunnelclient.ReplicaProbeHeader, "1")
	r.Header.Set(burstNoticeAuthHeader, "forged-notice")
	w := httptest.NewRecorder()
	tunnelclient.Mark(e).ServeHTTP(w, r)
	var c replicas.Copy
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &c) != nil || !c.Healthy || hits.Load() != 1 {
		t.Fatalf("protection intercepted probe: %d %s", w.Code, w.Body.String())
	}
	if len(g.rec.trips) != 0 || len(g.rec.match) != 0 {
		t.Fatal("private probe entered protection recording")
	}
}
