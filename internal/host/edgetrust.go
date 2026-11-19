package host

// The edge's trust barrier, reached from root (edge PPv2 spec §4.7), and
// the trust-violation metric (§4.5).
//
// The agent runs the edge in-process, so the agent's drain socket
// (hadrain_socket.go) carries three routes to it:
//
//	POST /v1/edge/trust-barrier  raise the barrier; {"barrier":true,"closed":N}
//	                             (plus "persisted":false and "error" when the
//	                             edge raised it but could not write its file)
//	POST /v1/edge/trust-resume   lower it; {"barrier":false}
//	GET  /v1/edge/trust          {"armed","barrier","edge_instance","counters",
//	                             "proxied_by_node","by_listener"}
//
// The status's counters and proxied_by_node are both listeners summed (the
// metric's view); by_listener has each listener's own, keyed "80" and
// "443", from the same snapshot. edge_instance is a random id the edge set
// once when it armed: a step that sees it change knows the counters
// started again (a restart), whatever they read.
//
// An edge not armed for PROXY protocol answers {"armed":false,...} on each.
// The root verbs `carlos system edge trust-barrier|trust-resume|trust-status`
// reach them the way the drain verbs do: a child that drops to the agent's
// user and makes the call (hadrain_call.go). Root prints the answer and
// acts on nothing else.
//
// The metric is the per-minute increase of no_client_refused plus
// marker_trusted, published by memwatch on every armed box with
// CARLOS_HOST_METRICS=cloudwatch, fixed boxes and group members alike.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/cloudwatch/types"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hostenv"
	"github.com/carlosframework/platform/internal/proxyproto"
)

// trustEdge is what the socket's routes need of the edge: *edge.Edge.
type trustEdge interface {
	RaiseTrustBarrier() (closed int, err error)
	ResumeTrust() error
	TrustBarrierUp() bool
	ProxyStatus() (edge.ProxyStatus, bool)
}

// trustListeners are the ports by_listener carries, exactly.
var trustListeners = []string{"80", "443"}

// proxySourcesSet is whether host.env arms the edge for PROXY protocol:
// CARLOS_INGRESS_PROXY_SOURCES parses to a non-empty list. A value that
// does not parse is false here; the edge refuses to start on it.
func proxySourcesSet(getenv func(string) string) bool {
	addrs, err := hostenv.ParseProxySources(getenv("CARLOS_INGRESS_PROXY_SOURCES"))
	return err == nil && len(addrs) > 0
}

// drainSocketServed is whether the agent serves its drain socket: on a
// group member for its drain verbs, on a fixed box whose ingress drain is
// configured (W6 §5.2), and on a box armed for PROXY protocol, for the
// trust barrier verbs.
func drainSocketServed(groupMember bool, getenv func(string) string, admission *fixedAdmission) bool {
	return groupMember || ingressDrainServed(getenv, admission) || proxySourcesSet(getenv)
}

// newAgentDrainSocket is the agent's drain socket surface: the ingress
// drain's routes, and the edge's trust routes only on a box whose host.env
// arms it for PROXY protocol, so a box without the key answers /v1/edge/
// with 404 as before them. runAgent sets the group drain on members.
func newAgentDrainSocket(ingress *ingressDrain, e trustEdge, getenv func(string) string) *haDrainSocket {
	s := &haDrainSocket{ingress: ingress}
	if proxySourcesSet(getenv) {
		s.edge = e
	}
	return s
}

// edgeProxyCounters is the trust metric's counter source over the agent's
// edge pointer: false until the edge runs, and while it is not armed.
func edgeProxyCounters(current *atomic.Pointer[edge.Edge]) func() (proxyproto.Counters, bool) {
	return func() (proxyproto.Counters, bool) {
		if e := current.Load(); e != nil {
			return e.ProxyCounters()
		}
		return proxyproto.Counters{}, false
	}
}

// trustCounters is proxyproto.Counters without the per-node map, under the
// names the journal line uses (spec §4.5).
type trustCounters struct {
	Proxied         uint64 `json:"proxied"`
	NoClient        uint64 `json:"no_client"`
	NoClientRefused uint64 `json:"no_client_refused"`
	Ignored         uint64 `json:"ignored"`
	IgnoredPrivate  uint64 `json:"ignored_private"`
	MarkerTrusted   uint64 `json:"marker_trusted"`
	Malformed       uint64 `json:"malformed"`
	Timeout         uint64 `json:"timeout"`
	// Idle is nil when the running edge predates the counter: trust-status
	// then prints no "idle", so a reader (ppv2-step.py refuses B steps on
	// such a target) sees what the edge reports, not what this binary knows.
	Idle *uint64 `json:"idle,omitempty"`
}

// trustStatus is GET /v1/edge/trust and trust-status's line. Counters and
// ProxiedByNode sum ByListener's two entries.
type trustStatus struct {
	Armed         bool                     `json:"armed"`
	Barrier       bool                     `json:"barrier"`
	EdgeInstance  string                   `json:"edge_instance"`
	Counters      trustCounters            `json:"counters"`
	ProxiedByNode map[string]uint64        `json:"proxied_by_node"`
	ByListener    map[string]trustListener `json:"by_listener"`
}

// trustListener is one public listener's counters, flat, and its per-node
// proxied counts.
type trustListener struct {
	trustCounters
	ProxiedByNode map[string]uint64 `json:"proxied_by_node"`
}

// trustChange is the barrier and resume routes' answer. Persisted (false)
// and Error are set only on a barrier the edge raised but could not write
// to its file: up in the running edge, down after a restart.
type trustChange struct {
	Barrier   bool   `json:"barrier"`
	Closed    *int   `json:"closed,omitempty"`
	Persisted *bool  `json:"persisted,omitempty"`
	Error     string `json:"error,omitempty"`
}

// trustOff is the barrier and resume answer of an edge not armed.
type trustOff struct {
	Armed   bool `json:"armed"`
	Barrier bool `json:"barrier"`
}

// trustResult is any of the three routes' answers on the wire, as the
// drain call child reads it from the socket and carries it to root
// (drainCallResult.Trust). Every field is presence-aware, so an answer
// missing what its op requires is refused (validTrust), never read as a
// zero: a lost barrier field is not "down". ProxiedByNode and ByListener
// are not omitted when nil, so an empty object and an absent one stay
// apart.
type trustResult struct {
	Armed         *bool                         `json:"armed,omitempty"`
	Barrier       *bool                         `json:"barrier,omitempty"`
	Closed        *int                          `json:"closed,omitempty"`
	Persisted     *bool                         `json:"persisted,omitempty"`
	Error         string                        `json:"error,omitempty"`
	EdgeInstance  *string                       `json:"edge_instance,omitempty"`
	Counters      *trustCountersWire            `json:"counters,omitempty"`
	ProxiedByNode map[string]uint64             `json:"proxied_by_node"`
	ByListener    map[string]*trustListenerWire `json:"by_listener"`
}

// trustListenerWire is trustListener with each counter's presence.
type trustListenerWire struct {
	trustCountersWire
	ProxiedByNode map[string]uint64 `json:"proxied_by_node"`
}

// trustCountersWire is trustCounters with each counter's presence.
type trustCountersWire struct {
	Proxied         *uint64 `json:"proxied,omitempty"`
	NoClient        *uint64 `json:"no_client,omitempty"`
	NoClientRefused *uint64 `json:"no_client_refused,omitempty"`
	Ignored         *uint64 `json:"ignored,omitempty"`
	IgnoredPrivate  *uint64 `json:"ignored_private,omitempty"`
	MarkerTrusted   *uint64 `json:"marker_trusted,omitempty"`
	Malformed       *uint64 `json:"malformed,omitempty"`
	Timeout         *uint64 `json:"timeout,omitempty"`
	// Idle is the one counter that may be absent: an edge from before it
	// existed (still running while a newer binary asks during an update)
	// does not send it. It reads as zero; it is no trust evidence.
	Idle *uint64 `json:"idle,omitempty"`
}

// counters is c with every counter present, ok false when one is absent.
func (c *trustCountersWire) counters() (trustCounters, bool) {
	if c == nil {
		return trustCounters{}, false
	}
	for _, p := range []*uint64{c.Proxied, c.NoClient, c.NoClientRefused, c.Ignored, c.IgnoredPrivate, c.MarkerTrusted, c.Malformed, c.Timeout} {
		if p == nil {
			return trustCounters{}, false
		}
	}
	out := trustCounters{
		Proxied: *c.Proxied, NoClient: *c.NoClient, NoClientRefused: *c.NoClientRefused, Ignored: *c.Ignored,
		IgnoredPrivate: *c.IgnoredPrivate, MarkerTrusted: *c.MarkerTrusted, Malformed: *c.Malformed, Timeout: *c.Timeout,
	}
	if c.Idle != nil {
		idle := *c.Idle
		out.Idle = &idle
	}
	return out, true
}

// add is c plus d, counter by counter.
func (c trustCounters) add(d trustCounters) trustCounters {
	return trustCounters{
		Proxied: c.Proxied + d.Proxied, NoClient: c.NoClient + d.NoClient, NoClientRefused: c.NoClientRefused + d.NoClientRefused,
		Ignored: c.Ignored + d.Ignored, IgnoredPrivate: c.IgnoredPrivate + d.IgnoredPrivate, MarkerTrusted: c.MarkerTrusted + d.MarkerTrusted,
		Malformed: c.Malformed + d.Malformed, Timeout: c.Timeout + d.Timeout, Idle: addIdle(c.Idle, d.Idle),
	}
}

// addIdle sums two idle counts, nil when both are absent. Callers check
// presence is consistent first (idleConsistent).
func addIdle(a, b *uint64) *uint64 {
	if a == nil && b == nil {
		return nil
	}
	var v uint64
	if a != nil {
		v += *a
	}
	if b != nil {
		v += *b
	}
	return &v
}

// equal is c == d by value, idle's presence included.
func (c trustCounters) equal(d trustCounters) bool {
	ci, di := c.Idle, d.Idle
	c.Idle, d.Idle = nil, nil
	if c != d || (ci == nil) != (di == nil) {
		return false
	}
	return ci == nil || *ci == *di
}

// idleConsistent: an answer carries idle in its counters and in every
// listener, or nowhere (an edge from before the counter). Anything else is
// not one edge's snapshot.
func (t *trustResult) idleConsistent() bool {
	present := t.Counters != nil && t.Counters.Idle != nil
	for _, l := range t.ByListener {
		if l != nil && (l.Idle != nil) != present {
			return false
		}
	}
	return true
}

// statusShape is whether a status answer's instance and per-listener
// counters are complete: armed, a non-empty instance and exactly the two
// listeners, each with every counter and its per-node map, summing to the
// answer's own counters and proxied_by_node; not armed, an empty instance
// and no listener.
func (t *trustResult) statusShape(armed bool, total trustCounters) bool {
	if t.EdgeInstance == nil || t.ByListener == nil {
		return false
	}
	if !armed {
		return *t.EdgeInstance == "" && len(t.ByListener) == 0
	}
	if *t.EdgeInstance == "" || len(t.ByListener) != len(trustListeners) || !t.idleConsistent() {
		return false
	}
	var sum trustCounters
	byNode := map[string]uint64{}
	for _, port := range trustListeners {
		l := t.ByListener[port]
		if l == nil || l.ProxiedByNode == nil {
			return false
		}
		c, ok := l.counters()
		if !ok {
			return false
		}
		sum = sum.add(c)
		for a, n := range l.ProxiedByNode {
			byNode[a] += n
		}
	}
	if !sum.equal(total) || len(byNode) != len(t.ProxiedByNode) {
		return false
	}
	for a, n := range byNode {
		if t.ProxiedByNode[a] != n {
			return false
		}
	}
	return true
}

// errTrustIncomplete is an agent's trust answer without what its op
// requires.
var errTrustIncomplete = errors.New("the agent answered nothing usable")

// trustAnswer is what an op's answer t says, once validTrust accepts it.
type trustAnswer int

const (
	trustAnswerNotArmed trustAnswer = iota + 1
	trustAnswerStatus
	trustAnswerRaised
	trustAnswerRaisedNotPersisted
	trustAnswerLowered
)

// validTrust reads t as op's answer: every field the answer needs present,
// nothing another answer carries. The child checks it before it prints,
// and root again before it acts.
func validTrust(op string, t *trustResult) (trustAnswer, error) {
	if t == nil {
		return 0, errTrustIncomplete
	}
	change := t.Counters == nil && t.ProxiedByNode == nil && t.ByListener == nil && t.EdgeInstance == nil
	switch {
	case t.Armed != nil && !*t.Armed:
		// Not armed: the barrier and resume answer is exactly
		// {"armed":false,"barrier":false}; status carries the rest too.
		if t.Barrier == nil || *t.Barrier || t.Closed != nil || t.Persisted != nil || t.Error != "" {
			return 0, errTrustIncomplete
		}
		if op == "trust-status" {
			if c, ok := t.Counters.counters(); !ok || t.ProxiedByNode == nil || !t.statusShape(false, c) {
				return 0, errTrustIncomplete
			}
		} else if !change {
			return 0, errTrustIncomplete
		}
		return trustAnswerNotArmed, nil
	case op == "trust-status":
		c, ok := t.Counters.counters()
		if t.Armed == nil || !ok || t.Barrier == nil || t.ProxiedByNode == nil || !t.statusShape(true, c) ||
			t.Closed != nil || t.Persisted != nil || t.Error != "" {
			return 0, errTrustIncomplete
		}
		return trustAnswerStatus, nil
	case t.Armed != nil || !change || t.Barrier == nil:
		return 0, errTrustIncomplete
	case op == "trust-barrier":
		if !*t.Barrier || t.Closed == nil || *t.Closed < 0 {
			return 0, errTrustIncomplete
		}
		switch {
		case t.Persisted == nil && t.Error == "":
			return trustAnswerRaised, nil
		case t.Persisted != nil && !*t.Persisted && t.Error != "":
			return trustAnswerRaisedNotPersisted, nil
		}
	case op == "trust-resume":
		if !*t.Barrier && t.Closed == nil && t.Persisted == nil && t.Error == "" {
			return trustAnswerLowered, nil
		}
	}
	return 0, errTrustIncomplete
}

func barrierWord(up bool) string {
	if up {
		return "up"
	}
	return "down"
}

// trustCountersOf is c's counters under the journal's names.
func trustCountersOf(c proxyproto.Counters) trustCounters {
	return trustCounters{
		Proxied: c.Proxied, NoClient: c.NoClient, NoClientRefused: c.NoClientRefused,
		Ignored: c.Ignored, IgnoredPrivate: c.IgnoredPrivate, MarkerTrusted: c.MarkerTrusted,
		Malformed: c.Malformed, Timeout: c.Timeout, Idle: &c.Idle,
	}
}

func byNodeOf(c proxyproto.Counters) map[string]uint64 {
	m := make(map[string]uint64, len(c.ProxiedByNode))
	for a, n := range c.ProxiedByNode {
		m[a.String()] = n
	}
	return m
}

// trustStatusOf is the status from one snapshot of e: the sums are made
// from the very per-listener counters it carries.
func trustStatusOf(e trustEdge) trustStatus {
	ps, armed := e.ProxyStatus()
	s := trustStatus{Armed: armed, Barrier: e.TrustBarrierUp(), EdgeInstance: ps.Instance,
		ByListener: map[string]trustListener{}}
	if !armed {
		s.EdgeInstance = ""
		s.Counters = trustCountersOf(proxyproto.Counters{})
		s.ProxiedByNode = map[string]uint64{}
		return s
	}
	listeners := make(map[string]proxyproto.Counters, len(trustListeners))
	for _, port := range trustListeners {
		c := ps.Listeners[port]
		listeners[port] = c
		s.ByListener[port] = trustListener{trustCounters: trustCountersOf(c), ProxiedByNode: byNodeOf(c)}
	}
	sum := edge.SumProxyCounters(listeners)
	s.Counters, s.ProxiedByNode = trustCountersOf(sum), byNodeOf(sum)
	return s
}

// edgeTrustHandler is the socket's /v1/edge/ surface over e.
func edgeTrustHandler(e trustEdge) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			http.NotFound(w, r)
			return
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/edge/trust":
			_ = json.NewEncoder(w).Encode(trustStatusOf(e))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/edge/trust-barrier":
			closed, err := e.RaiseTrustBarrier()
			switch {
			case errors.Is(err, edge.ErrProxyProtocolOff):
				_ = json.NewEncoder(w).Encode(trustOff{})
			case errors.Is(err, edge.ErrBarrierNotPersisted):
				// The edge raised the flag and swept all the same: the
				// barrier is up, and the answer says it, with why a
				// restart would lower it. The verb fails on it.
				log.Printf("agent: edge trust barrier raised by the root verb, NOT persisted; %d trusted connections closed: %v", closed, err)
				persisted := false
				_ = json.NewEncoder(w).Encode(trustChange{Barrier: true, Closed: &closed, Persisted: &persisted, Error: err.Error()})
			case err != nil:
				// Whether the flag went up despite the error is the edge's
				// to say; report it with the error rather than guess.
				msg := fmt.Sprintf("%v (barrier %s in the running edge, %d trusted connections closed)", err, barrierWord(e.TrustBarrierUp()), closed)
				log.Printf("agent: edge trust barrier: %s", msg)
				w.WriteHeader(http.StatusInternalServerError)
				_ = json.NewEncoder(w).Encode(drainError{Error: msg})
			default:
				log.Printf("agent: edge trust barrier raised by the root verb; %d trusted connections closed", closed)
				_ = json.NewEncoder(w).Encode(trustChange{Barrier: true, Closed: &closed})
			}
		case r.Method == http.MethodPost && r.URL.Path == "/v1/edge/trust-resume":
			err := e.ResumeTrust()
			switch {
			case errors.Is(err, edge.ErrProxyProtocolOff):
				_ = json.NewEncoder(w).Encode(trustOff{})
			case err != nil:
				msg := fmt.Sprintf("%v (barrier %s in the running edge)", err, barrierWord(e.TrustBarrierUp()))
				log.Printf("agent: edge trust barrier: %s", msg)
				w.WriteHeader(http.StatusInternalServerError)
				_ = json.NewEncoder(w).Encode(drainError{Error: msg})
			default:
				log.Print("agent: edge trust barrier lowered by the root verb")
				_ = json.NewEncoder(w).Encode(trustChange{Barrier: false})
			}
		default:
			http.NotFound(w, r)
		}
	})
}

// edgeTrustCallBound bounds one trust verb's call: the agent writes a file
// and closes connections, which takes well under this.
const edgeTrustCallBound = time.Minute

// edgeTrustVerb is whether verb is one of the trust verbs, which are also
// the drain call child's ops for them.
func edgeTrustVerb(verb string) bool {
	return verb == "trust-barrier" || verb == "trust-resume" || verb == "trust-status"
}

// trust asks the agent's edge for one trust op. An answer without what
// the op requires is an error (validTrust), so the child never passes on
// a zero.
func (c *drainClient) trust(ctx context.Context, op string) (*trustResult, error) {
	method, path := http.MethodPost, "/v1/edge/"+op
	if op == "trust-status" {
		method, path = http.MethodGet, "/v1/edge/trust"
	}
	var r *trustResult
	if err := c.call(ctx, method, path, nil, &r); err != nil {
		return nil, err
	}
	if _, err := validTrust(op, r); err != nil {
		return nil, err
	}
	return r, nil
}

const edgeTrustHelp = `Usage: carlos system edge {trust-barrier|trust-resume|trust-status}
Root only, on a box whose edge reads PROXY protocol from its load balancer.
  trust-barrier  Raise the trust barrier: no load balancer header grants a
                 client address until trust-resume, across restarts. Close
                 every open connection from a load balancer node.
  trust-resume   Lower the trust barrier.
  trust-status   Print whether the edge is armed, the barrier, and the
                 PROXY protocol counters since the edge started.
Each prints one JSON line.
Exit codes: 0 success or help, 1 refused or failed, 2 invalid arguments or
a box not armed for PROXY protocol.
`

// errEdgeNotArmed is the verbs' answer on a box not armed for PROXY
// protocol (exit 2).
var errEdgeNotArmed = errors.New("this box is not armed for PROXY protocol")

// edgeTrustCommand is the root verbs; zero fields are never used.
type edgeTrustCommand struct {
	euid func() int
	call drainCaller
	// hostEnv reads /etc/carlos/host.env, to tell a box with no socket
	// because it is not armed from one whose agent is down.
	hostEnv func() (func(string) string, error)
}

// RunSystemEdge is `carlos system edge <verb>`, args starting at the verb.
// It returns the exit code.
func RunSystemEdge(args []string, out, stderr io.Writer) int {
	cmd := edgeTrustCommand{euid: os.Geteuid, call: execDrainCall, hostEnv: sandboxHostEnvironment}
	return cmd.run(context.Background(), args, out, stderr)
}

func (cmd edgeTrustCommand) run(ctx context.Context, args []string, out, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "help" || args[0] == "-h" || args[0] == "--help") {
		if _, err := io.WriteString(out, edgeTrustHelp); err != nil {
			return 1
		}
		return 0
	}
	if len(args) != 1 || !edgeTrustVerb(args[0]) {
		fmt.Fprint(stderr, edgeTrustHelp)
		return 2
	}
	verb := args[0]
	fail := func(code int, msg string) int {
		fmt.Fprintf(stderr, "edge: %s\n", msg)
		return code
	}
	if cmd.euid() != 0 {
		return fail(1, "root required")
	}
	ctx, cancel := context.WithTimeout(ctx, edgeTrustCallBound+5*time.Second)
	defer cancel()
	r, err := cmd.call(ctx, verb, "", nil)
	switch {
	case err != nil:
		return fail(1, oneLine(err.Error()))
	case r.AgentDown:
		// No socket: an agent that is down, or one that serves none
		// because nothing arms it. Only host.env tells which.
		if getenv, err := cmd.hostEnv(); err == nil && !proxySourcesSet(getenv) {
			return fail(2, errEdgeNotArmed.Error())
		}
		return fail(1, errDrainAgentDown.Error())
	case r.NoRoute:
		// A socket without the routes: a box not armed (whose socket
		// serves other verbs), or an agent older than the routes or not
		// restarted since CARLOS_INGRESS_PROXY_SOURCES was set. host.env tells which.
		if getenv, err := cmd.hostEnv(); err == nil && !proxySourcesSet(getenv) {
			return fail(2, errEdgeNotArmed.Error())
		}
		return fail(1, "the agent does not serve the trust routes: an older release, or not restarted since CARLOS_INGRESS_PROXY_SOURCES was set")
	case r.Error != "":
		return fail(1, oneLine(r.Error))
	}
	t := r.Trust
	answer, err := validTrust(verb, t)
	if err != nil {
		return fail(1, err.Error())
	}
	var line any
	switch answer {
	case trustAnswerNotArmed:
		if verb == "trust-status" {
			if err := json.NewEncoder(out).Encode(trustStatusLine(t)); err != nil {
				return 1
			}
		}
		return fail(2, errEdgeNotArmed.Error())
	case trustAnswerStatus:
		line = trustStatusLine(t)
	case trustAnswerRaisedNotPersisted:
		// Up in the running edge, not on disk: print it as it is and fail,
		// so the operator sees the barrier is up and will not survive a
		// restart.
		if err := json.NewEncoder(out).Encode(trustChange{Barrier: true, Closed: t.Closed, Persisted: t.Persisted, Error: t.Error}); err != nil {
			return 1
		}
		return fail(1, "the trust barrier is up in the running edge but not persisted, so a restart would come up without it: "+oneLine(t.Error))
	case trustAnswerRaised:
		line = trustChange{Barrier: true, Closed: t.Closed}
	case trustAnswerLowered:
		line = trustChange{Barrier: false}
	default:
		return fail(1, errTrustIncomplete.Error())
	}
	if err := json.NewEncoder(out).Encode(line); err != nil {
		return 1
	}
	return 0
}

// trustStatusLine is a status answer validTrust accepted, as trust-status
// prints it: every field present, proxied_by_node and by_listener objects
// even when empty.
func trustStatusLine(t *trustResult) trustStatus {
	counters, _ := t.Counters.counters()
	s := trustStatus{Armed: *t.Armed, Barrier: *t.Barrier, EdgeInstance: *t.EdgeInstance, Counters: counters,
		ProxiedByNode: maps.Clone(t.ProxiedByNode), ByListener: map[string]trustListener{}}
	for port, l := range t.ByListener {
		c, _ := l.counters()
		s.ByListener[port] = trustListener{trustCounters: c, ProxiedByNode: maps.Clone(l.ProxiedByNode)}
	}
	return s
}

// trustMetric is memwatch's trust-violation datum on an armed box.
type trustMetric struct {
	dims     []types.Dimension
	counters func() (proxyproto.Counters, bool)
	// sent is the violation sum the last successful put covered. The edge
	// counts from its start, in this process, so it starts at zero.
	sent uint64
}

// trustMetricDimensions are the admission metrics' dimensions
// (admissionMetricData), which the ingress alarm reads.
func trustMetricDimensions(deployment, region string) []types.Dimension {
	return []types.Dimension{
		{Name: aws.String("Deployment"), Value: aws.String(deployment)},
		{Name: aws.String("Region"), Value: aws.String(region)},
	}
}

// trustMetricFromEnv is the metric on a box armed for PROXY protocol with a
// deployment bucket and region configuration, fixed box or group member,
// whatever CARLOS_GROUP_ADMISSION says; nil otherwise. counters reads the
// running edge's (false until it runs, or when it is not armed).
func trustMetricFromEnv(getenv func(string) string, readRegion func(string, string) (roleRegionConfig, error), counters func() (proxyproto.Counters, bool)) *trustMetric {
	if !proxySourcesSet(getenv) {
		return nil
	}
	deployment := strings.TrimSpace(getenv("CARLOS_DEPLOYMENT_BUCKET"))
	region, err := readRegion(roleRegionConfigPath, strings.TrimSpace(getenv("CARLOS_REGION")))
	if deployment == "" || err != nil || region.RegionCode == "" {
		return nil
	}
	return &trustMetric{dims: trustMetricDimensions(deployment, region.RegionCode), counters: counters}
}

// pending is the datum for the violations since the last successful put,
// and the sum to record once this one succeeds; ok is false when there is
// nothing to publish (no increase, or no armed edge).
func (m *trustMetric) pending(now time.Time) (d types.MetricDatum, sum uint64, ok bool) {
	c, armed := m.counters()
	if !armed {
		return types.MetricDatum{}, 0, false
	}
	sum = c.NoClientRefused + c.MarkerTrusted
	if sum < m.sent {
		// A new edge counting from zero.
		m.sent = 0
	}
	if sum == m.sent {
		return types.MetricDatum{}, sum, false
	}
	return trustViolationDatum(m.dims, sum-m.sent, now), sum, true
}

// trustViolationDatum is IngressProxyTrustViolations: delta violations
// (no_client_refused plus marker_trusted) in the minute.
func trustViolationDatum(dims []types.Dimension, delta uint64, now time.Time) types.MetricDatum {
	return types.MetricDatum{
		MetricName: aws.String("IngressProxyTrustViolations"),
		Dimensions: dims,
		Timestamp:  aws.Time(now),
		Unit:       types.StandardUnitCount,
		Value:      aws.Float64(float64(delta)),
	}
}
