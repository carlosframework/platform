package host

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/service/cloudwatch"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch/types"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/proxyproto"
)

// fakeTrustEdge stands in for *edge.Edge behind the socket and the metric.
type fakeTrustEdge struct {
	mu       sync.Mutex
	armed    bool
	barrier  bool
	closed   int
	raiseErr error
	// raiseUp: a raise that fails still raises (an unpersisted barrier).
	raiseUp bool
	// counters by listener ("80", "443"); instance is the edge's.
	counters map[string]proxyproto.Counters
	instance string
	raised   int
	resumed  int
}

func (f *fakeTrustEdge) RaiseTrustBarrier() (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.armed {
		return 0, edge.ErrProxyProtocolOff
	}
	if f.raiseErr != nil {
		if f.raiseUp {
			f.raised++
			f.barrier = true
			return f.closed, f.raiseErr
		}
		return 0, f.raiseErr
	}
	f.raised++
	f.barrier = true
	return f.closed, nil
}

func (f *fakeTrustEdge) ResumeTrust() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.armed {
		return edge.ErrProxyProtocolOff
	}
	f.resumed++
	f.barrier = false
	return nil
}

func (f *fakeTrustEdge) TrustBarrierUp() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.armed && f.barrier
}

func (f *fakeTrustEdge) ProxyStatus() (edge.ProxyStatus, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.armed {
		return edge.ProxyStatus{}, false
	}
	s := edge.ProxyStatus{Instance: f.instance, Listeners: map[string]proxyproto.Counters{}}
	if s.Instance == "" {
		s.Instance = fakeEdgeInstance
	}
	for _, port := range []string{"80", "443"} {
		c := f.counters[port]
		c.ProxiedByNode = map[netip.Addr]uint64{}
		for a, n := range f.counters[port].ProxiedByNode {
			c.ProxiedByNode[a] = n
		}
		s.Listeners[port] = c
	}
	return s, true
}

// ProxyCounters is the metric's view: both listeners summed.
func (f *fakeTrustEdge) ProxyCounters() (proxyproto.Counters, bool) {
	s, ok := f.ProxyStatus()
	if !ok {
		return proxyproto.Counters{}, false
	}
	return edge.SumProxyCounters(s.Listeners), true
}

// setCounters puts c on :443, :80 at zero.
func (f *fakeTrustEdge) setCounters(c proxyproto.Counters) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.counters = map[string]proxyproto.Counters{"443": c}
}

const fakeEdgeInstance = "0123456789abcdef0123456789abcdef"

func trustCountersFixture() map[string]proxyproto.Counters {
	return map[string]proxyproto.Counters{
		"80": {
			Proxied: 3, NoClient: 2, Ignored: 1, IgnoredPrivate: 4, Malformed: 2, Timeout: 3,
			ProxiedByNode: map[netip.Addr]uint64{
				netip.MustParseAddr("172.31.29.110"): 2,
				netip.MustParseAddr("172.31.11.189"): 1,
			},
		},
		"443": {
			Proxied: 7, NoClientRefused: 1, Ignored: 2, MarkerTrusted: 5, Malformed: 4, Timeout: 4,
			ProxiedByNode: map[netip.Addr]uint64{
				netip.MustParseAddr("172.31.29.110"): 4,
				netip.MustParseAddr("172.31.11.189"): 3,
			},
		},
	}
}

const trustStatusFixtureJSON = `{"armed":true,"barrier":false,"edge_instance":"0123456789abcdef0123456789abcdef",` +
	`"counters":{"proxied":10,"no_client":2,"no_client_refused":1,"ignored":3,"ignored_private":4,"marker_trusted":5,"malformed":6,"timeout":7,"idle":0},` +
	`"proxied_by_node":{"172.31.11.189":4,"172.31.29.110":6},` +
	`"by_listener":{"443":{"proxied":7,"no_client":0,"no_client_refused":1,"ignored":2,"ignored_private":0,"marker_trusted":5,"malformed":4,"timeout":4,"idle":0,"proxied_by_node":{"172.31.11.189":3,"172.31.29.110":4}},` +
	`"80":{"proxied":3,"no_client":2,"no_client_refused":0,"ignored":1,"ignored_private":4,"marker_trusted":0,"malformed":2,"timeout":3,"idle":0,"proxied_by_node":{"172.31.11.189":1,"172.31.29.110":2}}}}`

// unarmedStatusJSON is an unarmed edge's status line.
const unarmedStatusJSON = `{"armed":false,"barrier":false,"edge_instance":"","counters":{"proxied":0,"no_client":0,"no_client_refused":0,"ignored":0,"ignored_private":0,"marker_trusted":0,"malformed":0,"timeout":0,"idle":0},"proxied_by_node":{},"by_listener":{}}`

// zeroStatusJSON is an armed edge's status line with nothing counted.
const zeroStatusJSON = `{"armed":true,"barrier":false,"edge_instance":"0123456789abcdef0123456789abcdef","counters":{"proxied":0,"no_client":0,"no_client_refused":0,"ignored":0,"ignored_private":0,"marker_trusted":0,"malformed":0,"timeout":0,"idle":0},"proxied_by_node":{},` +
	`"by_listener":{"443":{"proxied":0,"no_client":0,"no_client_refused":0,"ignored":0,"ignored_private":0,"marker_trusted":0,"malformed":0,"timeout":0,"idle":0,"proxied_by_node":{}},"80":{"proxied":0,"no_client":0,"no_client_refused":0,"ignored":0,"ignored_private":0,"marker_trusted":0,"malformed":0,"timeout":0,"idle":0,"proxied_by_node":{}}}}`

func serveTrust(t *testing.T, h http.Handler, method, target string) (int, string) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
	return rec.Code, strings.TrimSpace(rec.Body.String())
}

// TestEdgeTrustRoutes: the three /v1/edge/ routes on the drain socket
// answer the barrier, the resume and the status, and a query string or
// another method is 404. On a box without CARLOS_INGRESS_PROXY_SOURCES the
// agent's socket has no /v1/edge/ routes at all: 404, as before them.
func TestEdgeTrustRoutes(t *testing.T) {
	f := &fakeTrustEdge{armed: true, closed: 3, counters: trustCountersFixture()}
	h := (&haDrainSocket{edge: f}).handler()

	if code, body := serveTrust(t, h, http.MethodGet, "/v1/edge/trust"); code != 200 || body != trustStatusFixtureJSON {
		t.Fatalf("status: %d %s", code, body)
	}
	if code, body := serveTrust(t, h, http.MethodPost, "/v1/edge/trust-barrier"); code != 200 || body != `{"barrier":true,"closed":3}` {
		t.Fatalf("barrier: %d %s", code, body)
	}
	if code, body := serveTrust(t, h, http.MethodGet, "/v1/edge/trust"); code != 200 || !strings.Contains(body, `"barrier":true`) {
		t.Fatalf("status after the barrier: %d %s", code, body)
	}
	if code, body := serveTrust(t, h, http.MethodPost, "/v1/edge/trust-resume"); code != 200 || body != `{"barrier":false}` {
		t.Fatalf("resume: %d %s", code, body)
	}
	for _, tc := range []struct{ method, target string }{
		{http.MethodGet, "/v1/edge/trust?x=1"},
		{http.MethodPost, "/v1/edge/trust-barrier?x=1"},
		{http.MethodPost, "/v1/edge/trust-resume?"},
		{http.MethodGet, "/v1/edge/trust-barrier"},
		{http.MethodPost, "/v1/edge/trust"},
		{http.MethodPost, "/v1/edge/close-trusted"},
	} {
		if code, _ := serveTrust(t, h, tc.method, tc.target); code != http.StatusNotFound {
			t.Fatalf("%s %s: %d, want 404", tc.method, tc.target, code)
		}
	}
	if f.raised != 1 || f.resumed != 1 {
		t.Fatalf("raised %d resumed %d after the refused requests", f.raised, f.resumed)
	}

	// A barrier raised in the running edge but not persisted is up, and
	// says so: never "nothing happened".
	f.raiseErr = fmt.Errorf("%w: %w", edge.ErrBarrierNotPersisted, errors.New("disk full"))
	f.raiseUp = true
	if code, body := serveTrust(t, h, http.MethodPost, "/v1/edge/trust-barrier"); code != 200 ||
		body != `{"barrier":true,"closed":3,"persisted":false,"error":"edge: trust barrier raised in the running edge, not persisted: disk full"}` {
		t.Fatalf("unpersisted raise: %d %s", code, body)
	}
	// Any other failed raise is the edge's error.
	f.raiseErr, f.raiseUp = errors.New("edge: something else"), false
	if code, body := serveTrust(t, h, http.MethodPost, "/v1/edge/trust-barrier"); code != http.StatusInternalServerError || !strings.Contains(body, "something else") {
		t.Fatalf("failed raise: %d %s", code, body)
	}

	// Dormant: the agent's socket on a box without the key serves no
	// /v1/edge/ route, whatever edge it runs.
	for _, e := range []*fakeTrustEdge{{}, {armed: true}} {
		h := newAgentDrainSocket(nil, e, envOf(nil)).handler()
		for _, tc := range []struct{ method, target string }{
			{http.MethodGet, "/v1/edge/trust"}, {http.MethodPost, "/v1/edge/trust-barrier"}, {http.MethodPost, "/v1/edge/trust-resume"},
		} {
			if code, _ := serveTrust(t, h, tc.method, tc.target); code != http.StatusNotFound {
				t.Fatalf("unarmed box (edge armed %v) %s %s: %d, want 404", e.armed, tc.method, tc.target, code)
			}
		}
		if e.raised != 0 || e.resumed != 0 {
			t.Fatalf("an unarmed box's socket reached the edge: raised %d resumed %d", e.raised, e.resumed)
		}
	}

	// Defensive only (the key set but the edge unarmed cannot happen: the
	// edge refuses to start on a value it cannot read): armed false.
	off := edgeTrustHandler(&fakeTrustEdge{})
	if code, body := serveTrust(t, off, http.MethodGet, "/v1/edge/trust"); code != 200 ||
		body != unarmedStatusJSON {
		t.Fatalf("unarmed status: %d %s", code, body)
	}
	for _, p := range []string{"/v1/edge/trust-barrier", "/v1/edge/trust-resume"} {
		if code, body := serveTrust(t, off, http.MethodPost, p); code != 200 || body != `{"armed":false,"barrier":false}` {
			t.Fatalf("unarmed %s: %d %s", p, code, body)
		}
	}

	// Without an edge the prefix is not served.
	if code, _ := serveTrust(t, (&haDrainSocket{}).handler(), http.MethodGet, "/v1/edge/trust"); code != http.StatusNotFound {
		t.Fatalf("no edge: %d, want 404", code)
	}
}

// TestAgentDrainSocketEdgeRoutes: the agent's socket carries the edge
// only on a box whose host.env arms it.
func TestAgentDrainSocketEdgeRoutes(t *testing.T) {
	f := &fakeTrustEdge{armed: true}
	if s := newAgentDrainSocket(nil, f, envOf(map[string]string{"CARLOS_INGRESS_PROXY_SOURCES": "172.31.29.110"})); s.edge == nil {
		t.Fatal("an armed box's socket has no edge")
	}
	for _, v := range []string{"", " ", "8.8.8.8"} {
		if s := newAgentDrainSocket(nil, f, envOf(map[string]string{"CARLOS_INGRESS_PROXY_SOURCES": v})); s.edge != nil {
			t.Fatalf("CARLOS_INGRESS_PROXY_SOURCES=%q: the socket carries the edge", v)
		}
	}
}

// TestDrainSocketServedWhenArmed: a fixed box with only
// CARLOS_INGRESS_PROXY_SOURCES serves the socket; nothing set, it does not.
func TestDrainSocketServedWhenArmed(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	fixed := &fixedAdmission{}
	if !drainSocketServed(false, env(map[string]string{"CARLOS_INGRESS_PROXY_SOURCES": "172.31.29.110,172.31.11.189"}), fixed) {
		t.Fatal("an armed fixed box does not serve the drain socket")
	}
	if drainSocketServed(false, env(nil), fixed) || drainSocketServed(false, env(nil), nil) {
		t.Fatal("a box with nothing set serves the drain socket")
	}
	if drainSocketServed(false, env(map[string]string{"CARLOS_INGRESS_PROXY_SOURCES": "8.8.8.8"}), fixed) {
		t.Fatal("a value the edge refuses arms the socket")
	}
	if !drainSocketServed(true, env(nil), nil) {
		t.Fatal("a group member does not serve the drain socket")
	}
	if !proxySourcesSet(env(map[string]string{"CARLOS_INGRESS_PROXY_SOURCES": " 172.31.29.110 "})) || proxySourcesSet(env(map[string]string{"CARLOS_INGRESS_PROXY_SOURCES": " "})) {
		t.Fatal("proxySourcesSet")
	}
}

// TestTrustViolationDatum: name, unit, dimensions and value.
func TestTrustViolationDatum(t *testing.T) {
	now := time.Unix(1700000000, 0)
	dims := trustMetricDimensions("deploy-bucket", "euw1")
	d := trustViolationDatum(dims, 3, now)
	if *d.MetricName != "IngressProxyTrustViolations" || d.Unit != types.StandardUnitCount || *d.Value != 3 || !d.Timestamp.Equal(now) {
		t.Fatalf("datum %+v", d)
	}
	if len(d.Dimensions) != 2 || *d.Dimensions[0].Name != "Deployment" || *d.Dimensions[0].Value != "deploy-bucket" ||
		*d.Dimensions[1].Name != "Region" || *d.Dimensions[1].Value != "euw1" {
		t.Fatalf("dimensions %+v", d.Dimensions)
	}
}

func trustMemwatch(f *fakePutter, counters func() (proxyproto.Counters, bool)) memwatch {
	return memwatch{
		put:        f,
		instanceID: "i-0123",
		mem:        func() (*int64, *int64) { tot, av := int64(4000), int64(1000); return &tot, &av },
		pressure:   func() (string, error) { return "", errors.New("no psi") },
		logf:       func(string, ...any) {},
		trust:      &trustMetric{dims: trustMetricDimensions("deploy-bucket", "euw1"), counters: counters},
	}
}

func trustData(calls []*cloudwatch.PutMetricDataInput) []types.MetricDatum {
	var out []types.MetricDatum
	for _, in := range calls {
		for _, d := range in.MetricData {
			if *d.MetricName == "IngressProxyTrustViolations" {
				out = append(out, d)
			}
		}
	}
	return out
}

// TestMemwatchPublishesTrustDelta: two ticks with the violation sum at 0
// then 5 put one datum, 5; a failed put keeps the increase for the next
// tick; an unarmed edge puts none.
func TestMemwatchPublishesTrustDelta(t *testing.T) {
	f := &fakeTrustEdge{armed: true}
	put := &fakePutter{}
	w := trustMemwatch(put, f.ProxyCounters)
	now := time.Unix(1700000000, 0)
	w.tick(context.Background(), now)
	f.setCounters(proxyproto.Counters{NoClientRefused: 2, MarkerTrusted: 3, Proxied: 100})
	w.tick(context.Background(), now.Add(time.Minute))
	got := trustData(put.calls)
	if len(put.calls) != 2 || len(got) != 1 || *got[0].Value != 5 {
		t.Fatalf("calls %d, trust data %+v", len(put.calls), got)
	}
	w.tick(context.Background(), now.Add(2*time.Minute))
	if got = trustData(put.calls); len(got) != 1 {
		t.Fatalf("no increase put a datum: %+v", got)
	}

	// A failed put does not lose the increase.
	f.setCounters(proxyproto.Counters{NoClientRefused: 4, MarkerTrusted: 3})
	w.put = &failPutter{err: errors.New("throttled")}
	w.tick(context.Background(), now.Add(3*time.Minute))
	f.setCounters(proxyproto.Counters{NoClientRefused: 5, MarkerTrusted: 3})
	put2 := &fakePutter{}
	w.put = put2
	w.tick(context.Background(), now.Add(4*time.Minute))
	if got = trustData(put2.calls); len(got) != 1 || *got[0].Value != 3 {
		t.Fatalf("after a failed put: %+v", got)
	}

	// An unarmed edge, or none yet, puts none.
	for _, counters := range []func() (proxyproto.Counters, bool){
		(&fakeTrustEdge{}).ProxyCounters,
		func() (proxyproto.Counters, bool) { return proxyproto.Counters{}, false },
	} {
		put := &fakePutter{}
		w := trustMemwatch(put, counters)
		w.tick(context.Background(), now)
		w.tick(context.Background(), now.Add(time.Minute))
		if len(put.calls) != 2 || len(trustData(put.calls)) != 0 {
			t.Fatalf("unarmed: calls %d, trust data %+v", len(put.calls), trustData(put.calls))
		}
	}
}

// TestTrustMetricFromEnv: built on an armed box with a deployment and a
// region, on fixed boxes and members alike; nil otherwise.
func TestTrustMetricFromEnv(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	region := func(path, placement string) (roleRegionConfig, error) {
		if path != roleRegionConfigPath || placement != "eu-west-1" {
			t.Fatalf("region read %q %q", path, placement)
		}
		return roleRegionConfig{RegionCode: "euw1"}, nil
	}
	none := func() (proxyproto.Counters, bool) { return proxyproto.Counters{}, false }
	armed := map[string]string{"CARLOS_INGRESS_PROXY_SOURCES": "172.31.29.110", "CARLOS_DEPLOYMENT_BUCKET": "deploy-bucket", "CARLOS_REGION": "eu-west-1"}
	m := trustMetricFromEnv(env(armed), region, none)
	if m == nil || *m.dims[0].Value != "deploy-bucket" || *m.dims[1].Value != "euw1" {
		t.Fatalf("armed: %+v", m)
	}
	for _, drop := range []string{"CARLOS_INGRESS_PROXY_SOURCES", "CARLOS_DEPLOYMENT_BUCKET"} {
		e := map[string]string{}
		for k, v := range armed {
			if k != drop {
				e[k] = v
			}
		}
		if trustMetricFromEnv(env(e), region, none) != nil {
			t.Fatalf("without %s: built", drop)
		}
	}
	bad := func(string, string) (roleRegionConfig, error) { return roleRegionConfig{}, errors.New("no config") }
	if trustMetricFromEnv(env(armed), bad, none) != nil {
		t.Fatal("without region config: built")
	}
}

// TestDrainCallTrustRoundTrip: root reads the child's trust answer, whose
// shape parseDrainCall checks strictly.
func TestDrainCallTrustRoundTrip(t *testing.T) {
	armed, up, down, closed := true, true, false, 2
	instance := fakeEdgeInstance
	one := zeroCountersWire()
	*one.Proxied = 1
	status := trustResult{Armed: &armed, Barrier: &up, EdgeInstance: &instance, Counters: one, ProxiedByNode: map[string]uint64{"172.31.29.110": 1},
		ByListener: map[string]*trustListenerWire{
			"80":  {trustCountersWire: *zeroCountersWire(), ProxiedByNode: map[string]uint64{}},
			"443": {trustCountersWire: *one, ProxiedByNode: map[string]uint64{"172.31.29.110": 1}},
		}}
	empty := status
	empty.ProxiedByNode = map[string]uint64{}
	for _, want := range []trustResult{
		{Barrier: &up, Closed: &closed},
		{Barrier: &down},
		{Barrier: &up, Closed: &closed, Persisted: new(bool), Error: "edge: not persisted"},
		status,
		empty,
	} {
		b, err := json.Marshal(drainCallResult{V: 1, Trust: &want})
		if err != nil {
			t.Fatal(err)
		}
		r, err := parseDrainCall(b)
		if err != nil || r.Trust == nil {
			t.Fatalf("%s: %+v %v", b, r, err)
		}
		got, _ := json.Marshal(r.Trust)
		exp, _ := json.Marshal(want)
		if !bytes.Equal(got, exp) {
			t.Fatalf("round trip %s, want %s", got, exp)
		}
		if want.Armed != nil && (r.Trust.ProxiedByNode == nil || r.Trust.ByListener == nil || r.Trust.EdgeInstance == nil) {
			t.Fatalf("%s: proxied_by_node, by_listener or edge_instance lost its presence", b)
		}
	}
	if _, err := parseDrainCall([]byte(`{"v":1,"trust":{"barrier":true,"other":1}}`)); err == nil {
		t.Fatal("an unknown trust field was accepted")
	}
	for _, op := range []string{"trust-barrier", "trust-resume", "trust-status"} {
		if !drainCallOp(op) || !drainCallTxnless(op) {
			t.Fatalf("%s is not a txnless drain call op", op)
		}
		if a := drainCallChildArgs(op, "t1", nil); len(a) != 2 || a[0] != op || a[1] != "-" {
			t.Fatalf("%s child args %q", op, a)
		}
		if gotOp, txn, _, err := drainCallArgs([]string{op, "-"}); err != nil || gotOp != op || txn != "" {
			t.Fatalf("%s args: %q %q %v", op, gotOp, txn, err)
		}
		if _, _, _, err := drainCallArgs([]string{op, "t1"}); err == nil {
			t.Fatalf("%s with a transaction was accepted", op)
		}
	}
}

// TestEdgeTrustVerbAnswers: the root verbs over a caller standing in for
// the child: the one JSON line each prints, not-armed as exit 2, the
// agent's failures as exit 1, and arguments and root checked first.
func TestEdgeTrustVerbAnswers(t *testing.T) {
	armed, notArmed, up, down, closed := true, false, true, false, 4
	status := zeroStatusWire(true)
	unarmedStatus := zeroStatusWire(false)
	run := func(r drainCallResult, callErr error, hostEnv string, euid int, args ...string) (int, string, string, []string) {
		var asked []string
		cmd := edgeTrustCommand{
			euid: func() int { return euid },
			call: func(_ context.Context, op, txn string, peers []string) (drainCallResult, error) {
				asked = append(asked, op)
				if txn != "" || peers != nil {
					t.Fatalf("%s asked with %q %v", op, txn, peers)
				}
				return r, callErr
			},
			hostEnv: func() (func(string) string, error) {
				return func(k string) string {
					if k == "CARLOS_INGRESS_PROXY_SOURCES" {
						return hostEnv
					}
					return ""
				}, nil
			},
		}
		var out, errOut bytes.Buffer
		code := cmd.run(context.Background(), args, &out, &errOut)
		return code, out.String(), errOut.String(), asked
	}
	for _, tc := range []struct {
		name    string
		r       drainCallResult
		callErr error
		hostEnv string
		euid    int
		args    []string
		code    int
		out     string
		errOut  string
	}{
		{"barrier", drainCallResult{V: 1, Trust: &trustResult{Barrier: &up, Closed: &closed}}, nil, "", 0, []string{"trust-barrier"}, 0, `{"barrier":true,"closed":4}` + "\n", ""},
		{"resume", drainCallResult{V: 1, Trust: &trustResult{Barrier: &down}}, nil, "", 0, []string{"trust-resume"}, 0, `{"barrier":false}` + "\n", ""},
		{"resume, empty answer", drainCallResult{V: 1, Trust: &trustResult{}}, nil, "", 0, []string{"trust-resume"}, 1, "", "edge: the agent answered nothing usable\n"},
		{"status, no barrier", drainCallResult{V: 1, Trust: &trustResult{Armed: &armed, Counters: zeroCountersWire(), ProxiedByNode: map[string]uint64{}}}, nil, "", 0, []string{"trust-status"}, 1, "", "edge: the agent answered nothing usable\n"},
		{"status, no proxied_by_node", drainCallResult{V: 1, Trust: &trustResult{Armed: &armed, Barrier: &down, Counters: zeroCountersWire()}}, nil, "", 0, []string{"trust-status"}, 1, "", "edge: the agent answered nothing usable\n"},
		{"status, a counter missing", drainCallResult{V: 1, Trust: &trustResult{Armed: &armed, Barrier: &down, Counters: &trustCountersWire{Proxied: new(uint64)}, ProxiedByNode: map[string]uint64{}}}, nil, "", 0, []string{"trust-status"}, 1, "", "edge: the agent answered nothing usable\n"},
		{"barrier, no closed", drainCallResult{V: 1, Trust: &trustResult{Barrier: &up}}, nil, "", 0, []string{"trust-barrier"}, 1, "", "edge: the agent answered nothing usable\n"},
		{"status", drainCallResult{V: 1, Trust: status}, nil, "", 0, []string{"trust-status"}, 0, zeroStatusJSON + "\n", ""},
		// An older edge sends no idle; the line printed for ppv2-step.py must
		// not invent one (it refuses B steps on such a target).
		{"status, older edge", drainCallResult{V: 1, Trust: withoutIdle(zeroStatusWire(true))}, nil, "", 0, []string{"trust-status"}, 0,
			strings.ReplaceAll(zeroStatusJSON, `,"idle":0`, "") + "\n", ""},
		{"status, idle in some places only", drainCallResult{V: 1, Trust: func() *trustResult {
			t := zeroStatusWire(true)
			t.ByListener["80"].Idle = nil
			return t
		}()}, nil, "", 0, []string{"trust-status"}, 1, "", "edge: the agent answered nothing usable\n"},
		{"status unarmed", drainCallResult{V: 1, Trust: unarmedStatus}, nil, "", 0, []string{"trust-status"}, 2, unarmedStatusJSON + "\n",
			"edge: this box is not armed for PROXY protocol\n"},
		{"barrier unarmed", drainCallResult{V: 1, Trust: &trustResult{Armed: &notArmed, Barrier: &down}}, nil, "", 0, []string{"trust-barrier"}, 2, "", "edge: this box is not armed for PROXY protocol\n"},
		{"resume unarmed", drainCallResult{V: 1, Trust: &trustResult{Armed: &notArmed, Barrier: &down}}, nil, "", 0, []string{"trust-resume"}, 2, "", "edge: this box is not armed for PROXY protocol\n"},
		{"no socket, host.env unarmed", drainCallResult{V: 1, AgentDown: true, Error: "dial"}, nil, "", 0, []string{"trust-status"}, 2, "", "edge: this box is not armed for PROXY protocol\n"},
		{"no socket, host.env armed", drainCallResult{V: 1, AgentDown: true, Error: "dial"}, nil, "172.31.29.110", 0, []string{"trust-barrier"}, 1, "", "edge: the agent's drain socket is not answering\n"},
		{"no route, host.env unarmed", drainCallResult{V: 1, NoRoute: true, Error: "404"}, nil, "", 0, []string{"trust-barrier"}, 2, "", "edge: this box is not armed for PROXY protocol\n"},
		{"no route, host.env armed", drainCallResult{V: 1, NoRoute: true, Error: "404"}, nil, "172.31.29.110", 0, []string{"trust-status"}, 1, "", "edge: the agent does not serve the trust routes: an older release, or not restarted since CARLOS_INGRESS_PROXY_SOURCES was set\n"},
		{"agent error", drainCallResult{V: 1, Error: "edge: write trust barrier: disk\nfull"}, nil, "", 0, []string{"trust-barrier"}, 1, "", "edge: edge: write trust barrier: disk full\n"},
		{"child failed", drainCallResult{}, errors.New("the drain call failed"), "", 0, []string{"trust-barrier"}, 1, "", "edge: the drain call failed\n"},
		{"no answer", drainCallResult{V: 1}, nil, "", 0, []string{"trust-status"}, 1, "", "edge: the agent answered nothing usable\n"},
		{"barrier not persisted", drainCallResult{V: 1, Trust: &trustResult{Barrier: &up, Closed: &closed, Persisted: &notArmed, Error: "edge: trust barrier raised in the running edge, not persisted: disk\nfull"}}, nil, "", 0, []string{"trust-barrier"}, 1,
			`{"barrier":true,"closed":4,"persisted":false,"error":"edge: trust barrier raised in the running edge, not persisted: disk\nfull"}` + "\n",
			"edge: the trust barrier is up in the running edge but not persisted, so a restart would come up without it: edge: trust barrier raised in the running edge, not persisted: disk full\n"},
		{"persisted on resume", drainCallResult{V: 1, Trust: &trustResult{Barrier: &down, Persisted: &notArmed, Error: "x"}}, nil, "", 0, []string{"trust-resume"}, 1, "", "edge: the agent answered nothing usable\n"},
		{"wrong shape", drainCallResult{V: 1, Trust: &trustResult{Barrier: &down}}, nil, "", 0, []string{"trust-barrier"}, 1, "", "edge: the agent answered nothing usable\n"},
	} {
		code, out, errOut, asked := run(tc.r, tc.callErr, tc.hostEnv, tc.euid, tc.args...)
		if code != tc.code || out != tc.out || errOut != tc.errOut || len(asked) != 1 || asked[0] != tc.args[0] {
			t.Errorf("%s: code %d out %q err %q asked %q", tc.name, code, out, errOut, asked)
		}
	}
	// Root first, then arguments; neither asks the agent.
	if code, out, errOut, asked := run(drainCallResult{}, nil, "", 1000, "trust-barrier"); code != 1 || out != "" || errOut != "edge: root required\n" || asked != nil {
		t.Errorf("not root: %d %q %q %q", code, out, errOut, asked)
	}
	for _, args := range [][]string{nil, {"trust-barrier", "now"}, {"close-trusted"}, {"--force", "trust-barrier"}} {
		if code, out, errOut, asked := run(drainCallResult{}, nil, "", 0, args...); code != 2 || out != "" || !strings.HasPrefix(errOut, "Usage: carlos system edge") || asked != nil {
			t.Errorf("%q: %d %q %q %q", args, code, out, errOut, asked)
		}
	}
	for _, h := range []string{"help", "-h", "--help"} {
		if code, out, errOut, asked := run(drainCallResult{}, nil, "", 1000, h); code != 0 || !strings.HasPrefix(out, "Usage: carlos system edge") || errOut != "" || asked != nil {
			t.Errorf("%s: %d %q %q %q", h, code, out, errOut, asked)
		}
	}
}

// zeroStatusWire is a status answer with nothing counted, armed (both
// listeners, an instance) or not (neither).
func zeroStatusWire(armed bool) *trustResult {
	down, instance := false, ""
	t := &trustResult{Armed: &armed, Barrier: &down, EdgeInstance: &instance, Counters: zeroCountersWire(),
		ProxiedByNode: map[string]uint64{}, ByListener: map[string]*trustListenerWire{}}
	if armed {
		instance = fakeEdgeInstance
		for _, port := range []string{"80", "443"} {
			t.ByListener[port] = &trustListenerWire{trustCountersWire: *zeroCountersWire(), ProxiedByNode: map[string]uint64{}}
		}
	}
	return t
}

// zeroCountersWire is a status answer's counters, every one present.
func zeroCountersWire() *trustCountersWire {
	z := func() *uint64 { return new(uint64) }
	return &trustCountersWire{Proxied: z(), NoClient: z(), NoClientRefused: z(), Ignored: z(), IgnoredPrivate: z(), MarkerTrusted: z(), Malformed: z(), Timeout: z(), Idle: z()}
}

// withoutIdle is t as an edge from before the idle counter answers it.
func withoutIdle(t *trustResult) *trustResult {
	t.Counters.Idle = nil
	for _, l := range t.ByListener {
		l.Idle = nil
	}
	return t
}

// TestTrustStatusIdleOptional: an edge from before the idle counter (still
// running while a newer binary asks during an update) sends no "idle"; its
// status is accepted and printed without idle, so a reader sees what the
// edge reports. Idle is in every place or none; every other counter stays
// required.
func TestTrustStatusIdleOptional(t *testing.T) {
	old := strings.ReplaceAll(trustStatusFixtureJSON, `,"idle":0`, "")
	if strings.Contains(old, "idle") {
		t.Fatal("fixture still names idle")
	}
	var r trustResult
	if err := json.Unmarshal([]byte(old), &r); err != nil {
		t.Fatal(err)
	}
	if a, err := validTrust("trust-status", &r); err != nil || a != trustAnswerStatus {
		t.Fatalf("old edge status: answer %v, err %v; want accepted", a, err)
	}
	if line := trustStatusLine(&r); line.Counters.Idle != nil || line.ByListener["80"].Idle != nil || line.Counters.Timeout != 7 {
		t.Fatalf("old edge status line counters = %+v", line.Counters)
	}
	if b, err := json.Marshal(trustStatusLine(&r)); err != nil || strings.Contains(string(b), "idle") {
		t.Fatalf("old edge status line prints idle: %s %v", b, err)
	}

	withIdle := strings.Replace(strings.Replace(strings.Replace(trustStatusFixtureJSON,
		`"timeout":7,"idle":0`, `"timeout":7,"idle":5`, 1),
		`"timeout":4,"idle":0`, `"timeout":4,"idle":2`, 1),
		`"timeout":3,"idle":0`, `"timeout":3,"idle":3`, 1)
	var n trustResult
	if err := json.Unmarshal([]byte(withIdle), &n); err != nil {
		t.Fatal(err)
	}
	if a, err := validTrust("trust-status", &n); err != nil || a != trustAnswerStatus {
		t.Fatalf("status with idle: answer %v, err %v; want accepted", a, err)
	}
	if line := trustStatusLine(&n); line.Counters.Idle == nil || *line.Counters.Idle != 5 || *line.ByListener["80"].Idle != 3 {
		t.Fatalf("status with idle counters = %+v", line.Counters)
	}
	for _, mixed := range []string{
		strings.Replace(withIdle, `"timeout":3,"idle":3`, `"timeout":3`, 1),                                      // a listener without it
		strings.Replace(strings.Replace(withIdle, `"timeout":7,"idle":5`, `"timeout":7`, 1), `,"idle":2`, ``, 1), // the total without it
		strings.Replace(trustStatusFixtureJSON, `"timeout":7,"idle":0`, `"timeout":7`, 1),                        // zeros, total missing
	} {
		var x trustResult
		if err := json.Unmarshal([]byte(mixed), &x); err != nil {
			t.Fatal(err)
		}
		if _, err := validTrust("trust-status", &x); err == nil {
			t.Fatalf("idle present in some places only accepted: %s", mixed)
		}
	}

	noTimeout := strings.Replace(trustStatusFixtureJSON, `"timeout":7,`, "", 1)
	var m trustResult
	if err := json.Unmarshal([]byte(noTimeout), &m); err != nil {
		t.Fatal(err)
	}
	if _, err := validTrust("trust-status", &m); err == nil {
		t.Fatal("status without timeout accepted; only idle may be absent")
	}
}
