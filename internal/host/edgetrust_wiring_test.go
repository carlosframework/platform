package host

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/proxyproto"
	"github.com/carlosframework/platform/internal/registry"
)

// TestAgentTrustWiringWithARealEdge: the agent's socket and the metric's
// counter source, built as runAgent builds them, over a real *edge.Edge.
// Unarmed, the socket has no /v1/edge/ route and the source says unarmed;
// armed, a raise through the socket puts the barrier up in the edge and
// on disk, and a resume takes it down from both.
func TestAgentTrustWiringWithARealEdge(t *testing.T) {
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	noErr(t, err)
	t.Cleanup(func() { reg.Close() })
	e, err := edge.New(reg, nil)
	noErr(t, err)

	var current atomic.Pointer[edge.Edge]
	counters := edgeProxyCounters(&current)
	if _, ok := counters(); ok {
		t.Fatal("before the edge runs, the metric source says armed")
	}
	current.Store(e)
	if _, ok := counters(); ok {
		t.Fatal("an unarmed edge's metric source says armed")
	}
	for _, env := range []map[string]string{nil, {"CARLOS_INGRESS_PROXY_SOURCES": "172.31.29.110"}} {
		h := newAgentDrainSocket(nil, e, envOf(env)).handler()
		code, body := serveTrust(t, h, http.MethodPost, "/v1/edge/trust-barrier")
		if env == nil && code != http.StatusNotFound {
			t.Fatalf("unarmed box: %d %s, want 404", code, body)
		}
		if env != nil && (code != 200 || body != `{"armed":false,"barrier":false}`) {
			t.Fatalf("key set, edge unarmed: %d %s", code, body)
		}
	}

	dir := t.TempDir()
	noErr(t, e.ArmProxyIngressForTest([]netip.Addr{netip.MustParseAddr("172.31.29.110")}, dir))
	if c, ok := counters(); !ok || c.NoClientRefused != 0 {
		t.Fatalf("an armed edge's metric source: %+v %v", c, ok)
	}
	if newAgentDrainSocket(nil, e, envOf(nil)).edge != nil {
		t.Fatal("a box without the key carries even an armed edge")
	}
	h := newAgentDrainSocket(nil, e, envOf(map[string]string{"CARLOS_INGRESS_PROXY_SOURCES": "172.31.29.110"})).handler()
	file := filepath.Join(dir, "edge", "trust-barrier")
	if code, body := serveTrust(t, h, http.MethodPost, "/v1/edge/trust-barrier"); code != 200 || body != `{"barrier":true,"closed":0}` {
		t.Fatalf("raise: %d %s", code, body)
	}
	if _, err := os.Stat(file); err != nil || !e.TrustBarrierUp() {
		t.Fatalf("after the raise: file %v, up %v", err, e.TrustBarrierUp())
	}
	code, body := serveTrust(t, h, http.MethodGet, "/v1/edge/trust")
	ps, _ := e.ProxyStatus()
	if code != 200 || len(ps.Instance) != 32 ||
		body != strings.Replace(strings.Replace(zeroStatusJSON, `"barrier":false`, `"barrier":true`, 1), fakeEdgeInstance, ps.Instance, 1) {
		t.Fatalf("status: %d %s", code, body)
	}
	// What the verb would print: the child's and root's checks accept it.
	var r trustResult
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		t.Fatal(err)
	}
	if a, err := validTrust("trust-status", &r); err != nil || a != trustAnswerStatus {
		t.Fatalf("validTrust of the real edge's status: %v %v", a, err)
	}
	if code, body := serveTrust(t, h, http.MethodPost, "/v1/edge/trust-resume"); code != 200 || body != `{"barrier":false}` {
		t.Fatalf("resume: %d %s", code, body)
	}
	if _, err := os.Stat(file); !errors.Is(err, os.ErrNotExist) || e.TrustBarrierUp() {
		t.Fatalf("after the resume: file %v, up %v", err, e.TrustBarrierUp())
	}
}

// TestMemwatchWarnsWhenTrustMetricOff: on a box armed for PROXY protocol,
// every way memwatch stays off names the trust metric; an unarmed box's
// lines are as before.
func TestMemwatchWarnsWhenTrustMetricOff(t *testing.T) {
	armed := map[string]string{"CARLOS_INGRESS_PROXY_SOURCES": "172.31.29.110"}
	metrics := map[string]string{"CARLOS_INGRESS_PROXY_SOURCES": "172.31.29.110", "CARLOS_HOST_METRICS": "cloudwatch"}
	okConfig := func(context.Context) (aws.Config, error) { return aws.Config{Region: "eu-west-1"}, nil }
	badConfig := func(context.Context) (aws.Config, error) { return aws.Config{}, errors.New("no credentials") }
	okID := func() (string, error) { return "i-0123", nil }
	badID := func() (string, error) { return "", errors.New("no IMDS") }
	for _, tc := range []struct {
		name   string
		env    map[string]string
		config func(context.Context) (aws.Config, error)
		id     func() (string, error)
		warn   bool
	}{
		{"metrics unset", armed, okConfig, okID, true},
		{"metrics another value", map[string]string{"CARLOS_INGRESS_PROXY_SOURCES": "172.31.29.110", "CARLOS_HOST_METRICS": "true"}, okConfig, okID, true},
		{"no aws config", metrics, badConfig, okID, true},
		{"no instance id", metrics, okConfig, badID, true},
		{"unarmed, metrics unset", nil, okConfig, okID, false},
		{"unarmed, no instance id", map[string]string{"CARLOS_HOST_METRICS": "cloudwatch"}, okConfig, badID, false},
	} {
		var lines []string
		logf := func(format string, args ...any) { lines = append(lines, format) }
		w := newMemwatch(context.Background(), envOf(tc.env), logf, memwatchDeps{
			loadConfig: tc.config, placement: func() string { return "" }, instanceID: tc.id,
			trustCounters: func() (proxyproto.Counters, bool) { return proxyproto.Counters{}, false },
		})
		if w != nil {
			t.Fatalf("%s: memwatch armed", tc.name)
		}
		warned := strings.Contains(strings.Join(lines, "\n"), "IngressProxyTrustViolations")
		if warned != tc.warn {
			t.Fatalf("%s: trust warning %v, want %v: %q", tc.name, warned, tc.warn, lines)
		}
	}
}

func noErr(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
