//go:build linux

package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/carlosframework/platform/internal/edge"
)

// TestEdgeTrustVerbsOverTheSocket: the root verbs through the real drain
// call child, which dials the agent's socket served with an edge, end to
// end: raise, status with the barrier up, resume; a socket nobody serves
// is agent_down.
func TestEdgeTrustVerbsOverTheSocket(t *testing.T) {
	f := &fakeTrustEdge{armed: true, closed: 2, counters: trustCountersFixture()}
	dir, err := os.MkdirTemp("", "et")
	must(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "s", "drain.sock")
	setDrainPeer(t, func(uint32) bool { return true })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); serveHADrainSocket(ctx, path, &haDrainSocket{edge: f}) }()
	t.Cleanup(func() { cancel(); <-done })
	waitSocket(t, path)

	child := func(sock string) drainCaller {
		return func(ctx context.Context, op, txn string, peers []string) (drainCallResult, error) {
			c, err := drainCallExec(op, txn, peers)
			if err != nil {
				return drainCallResult{}, err
			}
			c.Env = []string{"HADRAIN_CALL_TEST_SOCKET=" + sock}
			return runDrainCallChild(ctx, c)
		}
	}
	verb := func(call drainCaller, args ...string) (int, string, string) {
		cmd := edgeTrustCommand{euid: func() int { return 0 }, call: call,
			hostEnv: func() (func(string) string, error) {
				return func(k string) string {
					if k == "CARLOS_INGRESS_PROXY_SOURCES" {
						return "172.31.29.110"
					}
					return ""
				}, nil
			}}
		var out, errOut bytes.Buffer
		code := cmd.run(context.Background(), args, &out, &errOut)
		return code, out.String(), errOut.String()
	}
	if code, out, errOut := verb(child(path), "trust-barrier"); code != 0 || out != `{"barrier":true,"closed":2}`+"\n" || errOut != "" {
		t.Fatalf("barrier: %d %q %q", code, out, errOut)
	}
	want := strings.Replace(trustStatusFixtureJSON, `"barrier":false`, `"barrier":true`, 1) + "\n"
	if code, out, errOut := verb(child(path), "trust-status"); code != 0 || out != want || errOut != "" {
		t.Fatalf("status: %d %q %q", code, out, errOut)
	}
	if code, out, errOut := verb(socketDrainCall(newDrainClient(path)), "trust-resume"); code != 0 || out != `{"barrier":false}`+"\n" || errOut != "" {
		t.Fatalf("resume: %d %q %q", code, out, errOut)
	}
	if f.TrustBarrierUp() {
		t.Fatal("the barrier is still up after the resume")
	}
	// Raised but not persisted: the line says so, and the verb fails.
	f.mu.Lock()
	f.raiseErr, f.raiseUp = fmt.Errorf("%w: %w", edge.ErrBarrierNotPersisted, errors.New("read-only file system")), true
	f.mu.Unlock()
	if code, out, errOut := verb(child(path), "trust-barrier"); code != 1 ||
		out != `{"barrier":true,"closed":2,"persisted":false,"error":"edge: trust barrier raised in the running edge, not persisted: read-only file system"}`+"\n" ||
		!strings.HasPrefix(errOut, "edge: the trust barrier is up in the running edge but not persisted") {
		t.Fatalf("unpersisted barrier: %d %q %q", code, out, errOut)
	}
	if !f.TrustBarrierUp() {
		t.Fatal("the barrier is down after an unpersisted raise")
	}
	if code, _, errOut := verb(child(filepath.Join(dir, "s", "none.sock")), "trust-status"); code != 1 || errOut != "edge: the agent's drain socket is not answering\n" {
		t.Fatalf("no agent: %d %q", code, errOut)
	}
}

// TestDrainCallTrustRefusesIncomplete: an agent answer missing what its op
// requires (null, empty, no barrier, a counter or proxied_by_node absent)
// is an error from the child, never a zero result, and the verb fails.
func TestDrainCallTrustRefusesIncomplete(t *testing.T) {
	dir, err := os.MkdirTemp("", "et")
	must(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "t.sock")
	l, err := net.Listen("unix", path)
	must(t, err)
	var body atomic.Value
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(body.Load().(string)))
	})}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	call := socketDrainCall(newDrainClient(path))
	const counters = `{"proxied":0,"no_client":0,"no_client_refused":0,"ignored":0,"ignored_private":0,"marker_trusted":0,"malformed":0,"timeout":0,"idle":0}`
	const zeroListener = `{"proxied":0,"no_client":0,"no_client_refused":0,"ignored":0,"ignored_private":0,"marker_trusted":0,"malformed":0,"timeout":0,"idle":0,"proxied_by_node":{}}`
	const oneListener = `{"proxied":1,"no_client":0,"no_client_refused":0,"ignored":0,"ignored_private":0,"marker_trusted":0,"malformed":0,"timeout":0,"idle":0,"proxied_by_node":{"172.31.29.110":1}}`
	const one = `{"proxied":1,"no_client":0,"no_client_refused":0,"ignored":0,"ignored_private":0,"marker_trusted":0,"malformed":0,"timeout":0,"idle":0}`
	const inst = `"edge_instance":"` + fakeEdgeInstance + `"`
	listeners := `"by_listener":{"80":` + zeroListener + `,"443":` + zeroListener + `}`
	status := func(fields ...string) string {
		return `{"armed":true,"barrier":false,` + strings.Join(fields, ",") + `}`
	}
	for _, tc := range []struct {
		op, body string
		ok       bool
	}{
		{"trust-resume", `{"barrier":false}`, true},
		{"trust-resume", `null`, false},
		{"trust-resume", `{}`, false},
		{"trust-resume", `{"barrier":true}`, false},
		{"trust-barrier", `{"barrier":true,"closed":0}`, true},
		{"trust-barrier", `{"closed":1}`, false},
		{"trust-barrier", `{"barrier":true}`, false},
		{"trust-barrier", `{"barrier":true,"closed":1,"persisted":false}`, false},
		{"trust-barrier", `{"barrier":true,"closed":1,"persisted":false,"error":"edge: not persisted"}`, true},
		{"trust-barrier", `{"armed":false,"barrier":false}`, true},
		{"trust-status", status(inst, `"counters":`+counters, `"proxied_by_node":{}`, listeners), true},
		{"trust-status", `{"armed":true,` + inst + `,"counters":` + counters + `,"proxied_by_node":{},` + listeners + `}`, false},
		{"trust-status", status(inst, `"counters":{"proxied":1}`, `"proxied_by_node":{}`, listeners), false},
		{"trust-status", status(inst, `"counters":`+counters, listeners), false},
		{"trust-status", status(inst, `"counters":`+counters, `"proxied_by_node":null`, listeners), false},
		{"trust-status", `{"barrier":false,` + inst + `,"counters":` + counters + `,"proxied_by_node":{},` + listeners + `}`, false},
		{"trust-status", `null`, false},
		// The per-listener counters and the edge's instance (a restart
		// must be visible): every one present, summing to the totals.
		{"trust-status", status(`"counters":`+counters, `"proxied_by_node":{}`, listeners), false},
		{"trust-status", status(`"edge_instance":""`, `"counters":`+counters, `"proxied_by_node":{}`, listeners), false},
		{"trust-status", status(inst, `"counters":`+counters, `"proxied_by_node":{}`), false},
		{"trust-status", status(inst, `"counters":`+counters, `"proxied_by_node":{}`, `"by_listener":null`), false},
		{"trust-status", status(inst, `"counters":`+counters, `"proxied_by_node":{}`, `"by_listener":{"80":`+zeroListener+`}`), false},
		{"trust-status", status(inst, `"counters":`+counters, `"proxied_by_node":{}`, `"by_listener":{"80":`+zeroListener+`,"443":`+zeroListener+`,"8080":`+zeroListener+`}`), false},
		{"trust-status", status(inst, `"counters":`+counters, `"proxied_by_node":{}`, `"by_listener":{"80":`+zeroListener+`,"443":{"proxied":0}}`), false},
		{"trust-status", status(inst, `"counters":`+counters, `"proxied_by_node":{}`, `"by_listener":{"80":`+zeroListener+`,"443":`+counters+`}`), false},
		{"trust-status", status(inst, `"counters":`+one, `"proxied_by_node":{"172.31.29.110":1}`, `"by_listener":{"80":`+zeroListener+`,"443":`+oneListener+`}`), true},
		{"trust-status", status(inst, `"counters":`+counters, `"proxied_by_node":{}`, `"by_listener":{"80":`+zeroListener+`,"443":`+oneListener+`}`), false},
		{"trust-status", status(inst, `"counters":`+one, `"proxied_by_node":{"172.31.11.189":1}`, `"by_listener":{"80":`+zeroListener+`,"443":`+oneListener+`}`), false},
		{"trust-status", `{"armed":false,"barrier":false,"edge_instance":"","counters":` + counters + `,"proxied_by_node":{},"by_listener":{}}`, true},
		{"trust-status", `{"armed":false,"barrier":false,"counters":` + counters + `,"proxied_by_node":{},"by_listener":{}}`, false},
		{"trust-status", `{"armed":false,"barrier":false,"edge_instance":"","counters":` + counters + `,"proxied_by_node":{}}`, false},
		{"trust-barrier", `{"barrier":true,"closed":0,` + inst + `}`, false},
	} {
		body.Store(tc.body)
		r, err := call(context.Background(), tc.op, "", nil)
		if err != nil || r.AgentDown || r.NoRoute {
			t.Fatalf("%s %s: %+v %v", tc.op, tc.body, r, err)
		}
		if got := r.Trust != nil && r.Error == ""; got != tc.ok {
			t.Fatalf("%s %s: accepted %v, want %v (%+v)", tc.op, tc.body, got, tc.ok, r)
		}
		cmd := edgeTrustCommand{euid: func() int { return 0 }, call: call,
			hostEnv: func() (func(string) string, error) { return envOf(nil), nil }}
		var out, errOut bytes.Buffer
		if code := cmd.run(context.Background(), []string{tc.op}, &out, &errOut); !tc.ok && (code != 1 || out.Len() != 0) {
			t.Fatalf("%s %s: verb exit %d out %q", tc.op, tc.body, code, out.String())
		}
	}
}
