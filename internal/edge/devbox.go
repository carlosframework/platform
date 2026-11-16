package edge

// Devbox mode's front door (devbox mode design §5.2, #474). A devbox is a
// shared workstation on a private network: no CA can reach it, so HTTP-01
// and TLS-ALPN-01 never validate there, and its only certificate is one
// DNS-01 wildcard, *.<devbox domain>, obtained by the existing wildcard
// manager. Run is the wrong shape for that. It always binds :80 and always
// falls through to autocert's per-host issuance for any name the wildcard
// does not cover, including every name before the wildcard first arrives;
// on a devbox each of those handshakes would place an order that can only
// fail, and spend Let's Encrypt's failed-validation allowance doing it.
//
// ServeDevbox is a separate, smaller entrypoint built from Run's parts: one
// HTTPS listener on a named address, the wildcard and nothing behind it. A
// name the wildcard does not cover, or any name before the wildcard exists,
// fails the handshake. Nothing here builds an autocert.Manager, so no
// handshake can reach one.

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// DevboxConfig is what ServeDevbox needs beyond the environment. The
// wildcard parent and the DNS provider come from the environment Run already
// reads (CARLOS_WILDCARD_DOMAINS, CARLOS_DNS_PROVIDER and its credential).
type DevboxConfig struct {
	// Identity resolves visitors; nil, errors and timeouts mean anonymous.
	// Who must honor its context, which has a maximum two-second deadline.
	Identity VisitorIdentity
	// SharedNodes names devices whose visitors are anonymous, matched
	// case-insensitively. The ListenAddr IP is always anonymous too.
	SharedNodes []string
	// AllowFor reads the current login list for the unmodified request Host.
	// A nil callback or empty list allows anonymous visitors.
	AllowFor func(host string) []string
	// SocketOwnerFor returns the expected socket path and listener UID for
	// the unmodified request Host. Nil or ok=false refuses socket routes.
	// Each socket request uses a fresh connection and peer-UID check: pooling
	// would let an earlier connection bypass a changed owner expectation.
	SocketOwnerFor func(host string) (path string, uid uint32, ok bool)
	Registry       *registry.Registry
	ListenAddr     string // host:port; host must be a specific IP
	CertDir        string // autocert.DirCache for the wildcard + ACME account key
	SpoolRoot      string // passed to WithLocalStatic
	// Listener, when set, is served on instead of binding ListenAddr: on
	// macOS launchd binds port 443 and hands the socket over (#488). It
	// must be on ListenAddr exactly (CheckDevboxListener). ServeDevbox
	// owns it from the call on and closes it before returning.
	Listener net.Listener
}

// DevboxListenerError is a listener handed to ServeDevbox that is not on
// ListenAddr: Addr is where it listens and Want is ListenAddr. Unspecified
// says it listens on every interface (0.0.0.0 or ::), which is never
// served. The caller words it for a person.
type DevboxListenerError struct {
	Addr, Want  string
	Unspecified bool
}

func (e *DevboxListenerError) Error() string {
	if e.Unspecified {
		return fmt.Sprintf("edge: devbox: the given listener is on %s, which is every interface; want %s", e.Addr, e.Want)
	}
	return fmt.Sprintf("edge: devbox: the given listener is on %s, not on the listen address %s", e.Addr, e.Want)
}

// CheckDevboxListener refuses, with a *DevboxListenerError, a listener that
// is not a TCP listener on exactly listenAddr (the same IP and port), or
// that listens on every interface. A listenAddr ServeDevbox would refuse
// is refused first, with that error.
func CheckDevboxListener(ln net.Listener, listenAddr string) error {
	if err := checkDevboxListenAddr(listenAddr); err != nil {
		return err
	}
	addr := ln.Addr()
	refused := &DevboxListenerError{Addr: addr.String(), Want: listenAddr}
	tcp, ok := addr.(*net.TCPAddr)
	if !ok {
		return refused
	}
	got, ok := netip.AddrFromSlice(tcp.IP)
	if !ok {
		return refused
	}
	got = got.Unmap()
	if got.IsUnspecified() {
		refused.Unspecified = true
		return refused
	}
	want, err := netip.ParseAddrPort(listenAddr)
	if err != nil || want.Addr().Unmap() != got || int(want.Port()) != tcp.Port {
		return refused
	}
	return nil
}

// ServeDevbox serves the registry's routes over HTTPS on cfg.ListenAddr with
// the wildcard as the only certificate, until ctx is done; then it drains
// in-flight requests for up to 10s, as Run does, and returns nil. A drain
// that runs out of time closes what is left and returns an error, so a
// caller never tears down what a handler may still be using on the word of
// a clean shutdown. Every refusal and bind failure is returned, never fatal:
// a caller may run this beside another server in one process.
func ServeDevbox(ctx context.Context, cfg DevboxConfig) error {
	return serveDevbox(ctx, cfg, devboxSeams{})
}

// devboxDrainTimeout bounds the drain, as Run's does.
const devboxDrainTimeout = 10 * time.Second

// devboxSeams are the test hooks serveDevbox takes; the zero value is
// production. bound is handed the listener's address once it exists, so a
// test can listen on port 0 and dial what it got. errorLog replaces the
// server's default logger (the standard one), so a test can read the
// handshake refusals it causes. drainTimeout, when set, replaces
// devboxDrainTimeout so a test can run a drain out of time quickly.
type devboxSeams struct {
	bound        func(net.Addr)
	errorLog     *log.Logger
	drainTimeout time.Duration
}

func serveDevbox(ctx context.Context, cfg DevboxConfig, seams devboxSeams) error {
	// A given listener is ours to close whatever happens. Once the server
	// has it, Shutdown or Close closes it first, and this Close is a no-op.
	if cfg.Listener != nil {
		defer cfg.Listener.Close()
	}
	// The address first, before anything is built: a devbox is reachable
	// only on its tailnet address, and an empty or wildcard host would put
	// every route on the office LAN too. A given listener is held to the
	// same address.
	if err := checkDevboxListenAddr(cfg.ListenAddr); err != nil {
		return err
	}
	if cfg.Listener != nil {
		if err := CheckDevboxListener(cfg.Listener, cfg.ListenAddr); err != nil {
			return err
		}
	}
	if cfg.Registry == nil {
		return errors.New("edge: devbox: no registry")
	}
	// Both are paths the edge writes or reads relative to: empty would mean
	// the process's working directory.
	if cfg.CertDir == "" {
		return errors.New("edge: devbox: no certificate directory")
	}
	if cfg.SpoolRoot == "" {
		return errors.New("edge: devbox: no spool root")
	}
	// Devbox certificates come only from CARLOS_WILDCARD_DOMAINS. The two
	// other variables newWildcardFromEnv turns into parents are refused, not
	// ignored: an apps domain derives a parent per account from routes, and a
	// steering zone adds the apps domain itself. The devbox's DNS credential
	// can publish neither challenge, so each would be an order attempt that
	// fails at present, every hour.
	if len(splitDomains(os.Getenv("CARLOS_WILDCARD_DOMAINS"))) == 0 {
		return errors.New("edge: devbox: CARLOS_WILDCARD_DOMAINS is unset; the wildcard is the only certificate devbox mode serves")
	}
	for _, name := range []string{"PLATFORM_APPS_DOMAIN", "CARLOS_STEERING_ZONE_ID"} {
		if strings.TrimSpace(os.Getenv(name)) != "" {
			return fmt.Errorf("edge: devbox: %s is set; devbox certificates come only from CARLOS_WILDCARD_DOMAINS, so unset it", name)
		}
	}

	e, err := newDevboxEdge(cfg)
	if err != nil {
		return err
	}
	certCache, err := newCertCache(cfg.CertDir)
	if err != nil {
		return fmt.Errorf("edge: devbox: %w", err)
	}
	// No issuer gate (e.issuer is nil, so ungated): a devbox is a deployment
	// of one, and its manager is the only thing that orders.
	w := newWildcardFromEnv(e, certCache)
	if w == nil || w.dns == nil {
		// newWildcardFromEnv has logged why (no DNS provider, or its config
		// failed to load).
		return errors.New("edge: devbox: wildcard certificates are off; devbox mode needs CARLOS_DNS_PROVIDER and its credential")
	}

	// Bind before starting anything, so a bind failure leaves no goroutine
	// behind. The address is never empty here, so listen's default never
	// applies; it is the address again rather than ":https", which would be
	// every interface.
	ln := cfg.Listener
	if ln == nil {
		ln, err = listen("https", cfg.ListenAddr, cfg.ListenAddr)
		if err != nil {
			return err
		}
	}
	if seams.bound != nil {
		seams.bound(ln.Addr())
	}

	stop := make(chan struct{})
	defer close(stop)
	e.OnReload(w.refresh)
	w.refresh()
	// run has no stop and outlives this function; that is fine because the
	// process exits once ServeDevbox returns.
	go w.run()
	go e.Watch(stop)

	// ReadHeaderTimeout and IdleTimeout for the same reasons as Run's
	// servers, and no Read/WriteTimeout, which would cut proxied WebSockets.
	selfHost, _, _ := net.SplitHostPort(cfg.ListenAddr)
	selfIP, _ := netip.ParseAddr(selfHost) // checked before building the edge
	srv := &http.Server{
		Handler: devboxFront(e, cfg, selfIP),
		TLSConfig: &tls.Config{
			GetCertificate: devboxGetCertificate(w),
			// No acme-tls/1: there is no per-host order for it to answer.
			NextProtos: []string{"h2", "http/1.1"},
			MinVersion: tls.VersionTLS12,
		},
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       publicIdleTimeout,
		ErrorLog:          seams.errorLog,
	}
	served := make(chan error, 1)
	go func() { served <- srv.ServeTLS(ln, "", "") }()
	log.Printf("edge: devbox: serving %d route(s) on %s, wildcard only (parents %v)",
		len(e.current()), ln.Addr(), w.currentParents())

	select {
	case <-ctx.Done():
	case err := <-served:
		return fmt.Errorf("edge: https listener %s: %w", cfg.ListenAddr, err)
	}
	log.Printf("edge: devbox: draining and shutting down")
	drain := devboxDrainTimeout
	if seams.drainTimeout > 0 {
		drain = seams.drainTimeout
	}
	sctx, cancel := context.WithTimeout(context.Background(), drain)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		// Shutdown gives up at the deadline without touching the connections
		// still active. Close closes them and says the drain failed. It does
		// not wait for their handlers, which may still be running when this
		// returns; the devbox process exits right after, which ends them.
		// Close does not reach hijacked connections (proxied WebSockets);
		// as in Run, those are not drained either.
		if cerr := srv.Close(); cerr != nil {
			err = errors.Join(err, cerr)
		}
		return fmt.Errorf("edge: devbox: drain did not finish within %s; closed the remaining connections: %w", drain, err)
	}
	return nil
}

// newDevboxEdge builds the edge ServeDevbox serves: static routes from the
// spool, and the request guard, the rate limit and the response cache off
// whatever the environment says. Each of those is for a public edge; on a
// devbox every caller is a developer on the tailnet looking at their own
// work, where a block page, a 429 or a stale cached page is only in the way.
func newDevboxEdge(cfg DevboxConfig) (*Edge, error) {
	e, err := New(cfg.Registry, nil)
	if err != nil {
		return nil, fmt.Errorf("edge: devbox: %w", err)
	}
	e.devbox = true
	WithLocalStatic(cfg.SpoolRoot)(e)
	e.guard = guardOff
	e.rateMode = RateOff
	e.EnableCache(nil)
	// New's startup Reload ran before the spool root was set; build the
	// table again so static routes get local handlers from the start rather
	// than at the watcher's first tick.
	if err := e.Reload(); err != nil {
		return nil, fmt.Errorf("edge: devbox: %w", err)
	}
	return e, nil
}

// checkDevboxListenAddr refuses any address that is not one specific IP and
// a port. An empty host, 0.0.0.0, :: and the IPv4 wildcard written as IPv6
// all bind every interface, and a host name could resolve to anything.
func checkDevboxListenAddr(addr string) error {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("edge: devbox: listen address %q: %w", addr, err)
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return fmt.Errorf("edge: devbox: listen address %q: the host must be a specific IP address, such as the tailnet address", addr)
	}
	// Unmap: Go binds ::ffff:0.0.0.0 as the IPv4 wildcard.
	if ip.Unmap().IsUnspecified() {
		return fmt.Errorf("edge: devbox: listen address %q binds every interface; give the tailnet address", addr)
	}
	if port == "" {
		return fmt.Errorf("edge: devbox: listen address %q has no port", addr)
	}
	return nil
}

// devboxGetCertificate is the devbox handshake chain: the wildcard for a
// name one label under its parent, once the wildcard exists, and a refusal
// for everything else. It is wrapGetCertificate with a refusal where Run has
// autocert, so the wildcard's matching (and its tls-alpn-01 rule, which here
// refuses too) is exactly Run's, and nothing behind it can order.
func devboxGetCertificate(w *wildcardManager) func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	return wrapGetCertificate(w, devboxNoCertificate)
}

// devboxNoCertificate fails the handshake. The server logs it as a TLS
// handshake error; the name is quoted because the client chose it.
func devboxNoCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	return nil, fmt.Errorf("edge: devbox: no certificate for %q: devbox mode serves only names one label under its wildcard, once the wildcard is obtained", hello.ServerName)
}
