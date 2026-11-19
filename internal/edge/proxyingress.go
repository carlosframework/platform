package edge

// PROXY protocol v2 on the public :80 and :443 listeners (edge PPv2 spec
// §4). Dormant unless CARLOS_INGRESS_PROXY_SOURCES names the region NLB's
// node addresses: without it nothing here is built and the listeners are
// exactly today's. Armed, each listener is wrapped outermost (after the
// hairpin), every connection resolves a parse state on its own goroutine
// (internal/proxyproto), and a gate in front of each server's handler lets
// a connection with no client address answer the health check and nothing
// else (§4.6). The trust barrier (§4.7) is a flag every trusted parse asks
// when it resolves, backed by a file so a restart keeps it up.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/hostenv"
	"github.com/carlosframework/platform/internal/lbhealth"
	"github.com/carlosframework/platform/internal/proxyproto"
)

// proxyMarker is the forgery probe's source range (spec §6.4): a trusted
// header from it closes the connection and counts marker_trusted.
var proxyMarker = netip.MustParsePrefix("192.0.2.0/24")

// proxyHeaderTimeout bounds a trusted connection's header, from accept: the
// public listeners' ReadHeaderTimeout (publicServers).
const proxyHeaderTimeout = 10 * time.Second

// proxyJournalEvery is how often an armed edge writes its counters line.
const proxyJournalEvery = time.Minute

// ErrProxyProtocolOff refuses a trust barrier verb on an edge that was not
// armed for PROXY protocol at start.
var ErrProxyProtocolOff = errors.New("edge: this box is not armed for PROXY protocol")

// ErrBarrierNotPersisted is RaiseTrustBarrier's error when the barrier is
// up in the running edge but its file could not be written: a restart
// would come up with it down.
var ErrBarrierNotPersisted = errors.New("edge: trust barrier raised in the running edge, not persisted")

// proxyIngress is an armed edge's PROXY protocol state.
type proxyIngress struct {
	trusted     []netip.Addr // sorted
	barrierPath string
	barrier     atomic.Bool
	// instance is a random id set once when the edge arms (once per edge
	// process, before either listener is wrapped): the counters' lifetime.
	// A reader that sees it change knows the counters started again.
	instance string

	// parseHook is proxyproto.Config.ParseHook; nil in production, set by
	// tests before the listeners are wrapped.
	parseHook func(stage string)
	// persist writes the barrier file; nil is writeBarrierFile. Tests set
	// it to hold the write.
	persist func(path string) error

	// mu serialises the barrier verbs.
	mu sync.Mutex
	// The wrapped listeners, nil until Serve wraps them; the agent's
	// socket may reach the verbs before that. A listener stored after a
	// raise asks the same flag, so it needs no sweep.
	http, https atomic.Pointer[proxyproto.Listener]

	// lastRefused is the socket peer of the latest refused request, for
	// the minute's warning line.
	lastRefused atomic.Pointer[netip.Addr]
}

// proxyConnKey holds a request's *proxyproto.Conn in its context.
type proxyConnKey struct{}

// barrierFile is where the trust barrier persists under the data dir.
func barrierFile(dataDir string) string {
	return filepath.Join(dataDir, "edge", "trust-barrier")
}

// loadProxyIngress arms the edge when CARLOS_INGRESS_PROXY_SOURCES parses
// to a non-empty list, and leaves it unarmed (byte for byte today's edge)
// when it is empty or absent. A value that does not parse is an error
// naming the key; Serve treats it as fatal. Called once, before either
// public listener binds.
func (e *Edge) loadProxyIngress(getenv func(string) string, dataDir string) error {
	trusted, err := hostenv.ParseProxySources(getenv("CARLOS_INGRESS_PROXY_SOURCES"))
	if err != nil {
		return fmt.Errorf("edge: proxy protocol: %w", err)
	}
	if len(trusted) == 0 {
		return nil
	}
	return e.armProxyIngress(trusted, dataDir)
}

// armProxyIngress builds the armed state for trusted and reads the barrier
// file once: present means the barrier is up from the first connection.
// Any error other than its absence is returned, so an unreadable state
// directory never lowers a barrier by accident.
func (e *Edge) armProxyIngress(trusted []netip.Addr, dataDir string) error {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return fmt.Errorf("edge: proxy protocol: edge instance id: %w", err)
	}
	p := &proxyIngress{
		trusted:     slices.Clone(trusted),
		barrierPath: barrierFile(dataDir),
		instance:    hex.EncodeToString(id[:]),
	}
	slices.SortFunc(p.trusted, netip.Addr.Compare)
	switch _, err := os.Lstat(p.barrierPath); {
	case err == nil:
		p.barrier.Store(true)
	case errors.Is(err, os.ErrNotExist):
	default:
		return fmt.Errorf("edge: read trust barrier %s: %w", p.barrierPath, err)
	}
	e.proxy.Store(p)
	return nil
}

// wrapProxyIngress is Serve's last step on the two public listeners, after
// ConfigureGroupHairpin and before connDrain.serve: on an armed edge it
// wraps both listeners outermost, records each connection in its request
// context, and puts the no-client gate outermost on both handlers. Unarmed
// it returns the listeners untouched and changes nothing.
func (e *Edge) wrapProxyIngress(httpsSrv, httpSrv *http.Server, httpsLn, httpLn net.Listener) (net.Listener, net.Listener) {
	p := e.proxy.Load()
	if p == nil {
		return httpsLn, httpLn
	}
	cfg := proxyproto.Config{
		Trusted:       p.trusted,
		HeaderTimeout: proxyHeaderTimeout,
		Marker:        proxyMarker,
		Barrier:       p.barrier.Load,
		ParseHook:     p.parseHook,
	}
	wrappedHTTPS := proxyproto.NewListener(httpsLn, cfg)
	wrappedHTTP := proxyproto.NewListener(httpLn, cfg)
	p.https.Store(wrappedHTTPS)
	p.http.Store(wrappedHTTP)
	for _, s := range []struct {
		srv    *http.Server
		l      *proxyproto.Listener
		health bool
	}{{httpsSrv, wrappedHTTPS, false}, {httpSrv, wrappedHTTP, true}} {
		previous := s.srv.ConnContext
		s.srv.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
			if previous != nil {
				ctx = previous(ctx, c)
			}
			// No RemoteAddr or State here: this runs on the accept
			// goroutine, and a trusted connection's parse may wait for
			// its header (spec §4.3).
			if pc := proxyConnOf(c); pc != nil {
				ctx = context.WithValue(ctx, proxyConnKey{}, pc)
			}
			return ctx
		}
		s.srv.Handler = e.noClientGate(p, s.l, s.health, s.srv.Handler)
	}
	return wrappedHTTPS, wrappedHTTP
}

// proxyConnOf finds the *proxyproto.Conn under c (a *tls.Conn on :443),
// unwrapping NetConn() layers. It reads nothing.
func proxyConnOf(c net.Conn) *proxyproto.Conn {
	for c != nil {
		if pc, ok := c.(*proxyproto.Conn); ok {
			return pc
		}
		u, ok := c.(interface{ NetConn() net.Conn })
		if !ok {
			return nil
		}
		c = u.NetConn()
	}
	return nil
}

// noClientGate is the outermost handler on an armed public server (spec
// §4.6). A request on a connection with no client address (LOCAL, UNSPEC,
// no header from a node, or any header while the barrier is up), or on any
// trusted connection while the barrier is up (a proxied one the sweep has
// not closed yet keeps no identity past the flag), is served
// only when it is the health check on :80 (health), answered by
// lbHealthAnswer directly, never through the ordinary chain, where a demo
// Host is redirected before the health branch. Everything else on such a
// connection is a 503 with Connection: close, counted no_client_refused,
// before any routing, limit, analytics or forwarding. Both 503s go through
// UnavailableHeader (#421 finding 1), as every edge 503 does.
//
// State is read here, after net/http has read the request, so it is
// resolved and costs no read. A request whose connection was not recorded
// cannot occur on a wrapped listener; it is refused all the same.
func (e *Edge) noClientGate(p *proxyIngress, l *proxyproto.Listener, health bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pc, _ := r.Context().Value(proxyConnKey{}).(*proxyproto.Conn)
		if pc != nil && pc.State() != proxyproto.StateNoClient && !(pc.Trusted() && p.barrier.Load()) {
			next.ServeHTTP(w, r)
			return
		}
		if pc != nil && health && r.URL.Path == lbhealth.Path && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			if !e.lbHealthAnswer(w, r) {
				// Region HA off: nothing on this box answers the check.
				w.Header().Set("Cache-Control", "no-store")
				UnavailableHeader(w, "proxy-health-off", 10)
			}
			return
		}
		l.NoteRefused()
		if pc != nil {
			peer := pc.Peer().Addr()
			p.lastRefused.Store(&peer)
		}
		w.Header().Set("Connection", "close")
		w.Header().Set("Cache-Control", "no-store")
		UnavailableHeader(w, "proxy-no-client", 2)
	})
}

// RaiseTrustBarrier raises the trust barrier (spec §4.7): it sets the
// flag, then closes every trusted connection on both public listeners,
// pending ones included, then writes the barrier file (synced, with its
// directory), and returns how many connections it closed. The order is the
// guarantee: a connection the sweep misses resolves after the flag, so its
// header grants nothing, and a proxied connection the sweep has not reached
// yet is refused by the gate. Containment never waits on the disk: a
// stalled data disk delays only the file. Calling it again sweeps again
// and rewrites the file.
//
// A failed write does not undo the raise: the flag is up and the sweep has
// run, so the live edge is barred, and the error (wrapping
// ErrBarrierNotPersisted) says a restart may come up without it.
func (e *Edge) RaiseTrustBarrier() (closed int, err error) {
	p := e.proxy.Load()
	if p == nil {
		return 0, ErrProxyProtocolOff
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.barrier.Store(true)
	for _, l := range []*proxyproto.Listener{p.http.Load(), p.https.Load()} {
		if l != nil {
			closed += l.CloseTrusted()
		}
	}
	persist := p.persist
	if persist == nil {
		persist = writeBarrierFile
	}
	if werr := persist(p.barrierPath); werr != nil {
		err = fmt.Errorf("%w: %w", ErrBarrierNotPersisted, werr)
	}
	return closed, err
}

// ResumeTrust lowers the barrier: it removes the file (and syncs its
// directory), then clears the flag. If the file cannot be removed the
// barrier stays up.
func (e *Edge) ResumeTrust() error {
	p := e.proxy.Load()
	if p == nil {
		return ErrProxyProtocolOff
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := os.Remove(p.barrierPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("edge: remove trust barrier %s: %w", p.barrierPath, err)
	}
	if err := syncDir(filepath.Dir(p.barrierPath)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("edge: sync %s: %w", filepath.Dir(p.barrierPath), err)
	}
	p.barrier.Store(false)
	return nil
}

// TrustBarrierUp reports whether the trust barrier is up; false unarmed.
func (e *Edge) TrustBarrierUp() bool {
	p := e.proxy.Load()
	return p != nil && p.barrier.Load()
}

// ProxyStatus is an armed edge's PROXY protocol counters, per public
// listener, and the edge's instance.
type ProxyStatus struct {
	// Instance is a random id set once when the edge armed: unchanged
	// while these counters keep counting, new after a restart.
	Instance string
	// Listeners holds each public listener's counters since the edge
	// started, keyed "80" and "443"; a listener not yet wrapped counts
	// zero.
	Listeners map[string]proxyproto.Counters
}

// ProxyStatus reads both public listeners' counters, one snapshot each,
// and the edge's instance. It reports false on an edge that is not armed.
func (e *Edge) ProxyStatus() (ProxyStatus, bool) {
	p := e.proxy.Load()
	if p == nil {
		return ProxyStatus{}, false
	}
	s := ProxyStatus{Instance: p.instance, Listeners: make(map[string]proxyproto.Counters, 2)}
	for port, l := range map[string]*proxyproto.Listener{"80": p.http.Load(), "443": p.https.Load()} {
		c := proxyproto.Counters{}
		if l != nil {
			c = l.Counters()
		}
		if c.ProxiedByNode == nil {
			c.ProxiedByNode = map[netip.Addr]uint64{}
		}
		s.Listeners[port] = c
	}
	return s, true
}

// SumProxyCounters adds per-listener counters into one.
func SumProxyCounters(listeners map[string]proxyproto.Counters) proxyproto.Counters {
	sum := proxyproto.Counters{ProxiedByNode: map[netip.Addr]uint64{}}
	for _, c := range listeners {
		sum.Proxied += c.Proxied
		sum.NoClient += c.NoClient
		sum.NoClientRefused += c.NoClientRefused
		sum.Ignored += c.Ignored
		sum.IgnoredPrivate += c.IgnoredPrivate
		sum.MarkerTrusted += c.MarkerTrusted
		sum.Malformed += c.Malformed
		sum.Timeout += c.Timeout
		sum.Idle += c.Idle
		for a, n := range c.ProxiedByNode {
			sum.ProxiedByNode[a] += n
		}
	}
	return sum
}

// ProxyCounters sums both public listeners' counters since start: the
// trust metric's and the journal's view. It reports false on an edge that
// is not armed.
func (e *Edge) ProxyCounters() (proxyproto.Counters, bool) {
	s, ok := e.ProxyStatus()
	if !ok {
		return proxyproto.Counters{}, false
	}
	return SumProxyCounters(s.Listeners), true
}

// writeBarrierFile writes the barrier file and syncs it, its directory and
// the data dir (which holds the directory's entry if it was just made).
func writeBarrierFile(path string) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("edge: trust barrier directory %s: %w", dir, err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("edge: write trust barrier %s: %w", path, err)
	}
	_, werr := fmt.Fprintf(f, "raised %s\n", time.Now().UTC().Format(time.RFC3339))
	serr := f.Sync()
	cerr := f.Close()
	if err := errors.Join(werr, serr, cerr); err != nil {
		return fmt.Errorf("edge: write trust barrier %s: %w", path, err)
	}
	for _, d := range []string{dir, filepath.Dir(dir)} {
		if err := syncDir(d); err != nil {
			return fmt.Errorf("edge: sync %s: %w", d, err)
		}
	}
	return nil
}

func barrierWord(up bool) string {
	if up {
		return "up"
	}
	return "down"
}

// armedLine is the start line of an armed edge.
func (p *proxyIngress) armedLine() string {
	addrs := make([]string, len(p.trusted))
	for i, a := range p.trusted {
		addrs[i] = a.String()
	}
	return fmt.Sprintf("edge: proxy protocol: armed on :80 and :443, trusting %s, barrier %s",
		strings.Join(addrs, ","), barrierWord(p.barrier.Load()))
}

// proxyJournalLines is one minute's journal: the counters line, and a
// warning when no_client_refused or ignored_private moved since prev,
// which it then advances. Nil unarmed.
func (e *Edge) proxyJournalLines(prev *proxyproto.Counters) []string {
	p := e.proxy.Load()
	c, ok := e.ProxyCounters()
	if !ok {
		return nil
	}
	nodes := make([]string, 0, len(p.trusted))
	for _, a := range p.trusted {
		nodes = append(nodes, fmt.Sprintf("%s:%d", a, c.ProxiedByNode[a]))
	}
	lines := []string{fmt.Sprintf("edge: proxy protocol: proxied=%d no_client=%d no_client_refused=%d ignored=%d ignored_private=%d marker_trusted=%d malformed=%d timeout=%d idle=%d proxied_by_node=%s barrier=%s",
		c.Proxied, c.NoClient, c.NoClientRefused, c.Ignored, c.IgnoredPrivate, c.MarkerTrusted, c.Malformed, c.Timeout, c.Idle,
		strings.Join(nodes, ","), barrierWord(p.barrier.Load()))}
	refused := c.NoClientRefused - prev.NoClientRefused
	private := c.IgnoredPrivate - prev.IgnoredPrivate
	if refused > 0 || private > 0 {
		last := "none"
		if a := p.lastRefused.Load(); a != nil {
			last = a.String()
		}
		lines = append(lines, fmt.Sprintf("edge: WARNING: proxy protocol: in the last minute no_client_refused +%d (last peer %s), ignored_private +%d (a header from a private address not in CARLOS_INGRESS_PROXY_SOURCES)",
			refused, last, private))
	}
	*prev = c
	return lines
}

// runProxyJournal writes the minute's journal for the process's life.
func (e *Edge) runProxyJournal() {
	t := time.NewTicker(proxyJournalEvery)
	defer t.Stop()
	var prev proxyproto.Counters
	for range t.C {
		for _, line := range e.proxyJournalLines(&prev) {
			log.Print(line)
		}
	}
}
