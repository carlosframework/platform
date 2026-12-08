package edge

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	"github.com/carlosframework/platform/internal/hairpin"
)

type hairpinContextKey struct{}
type hairpinIngress struct {
	config hairpin.Config
}
type hairpinConnection struct {
	net.Conn
	public string
}
type hairpinListener struct {
	net.Listener
	ingress *hairpinIngress
}

// Only the accept path can create this mark, before TLS. Headers, connection
// marks set by callers and the request's Host never select the hairpin path.
func (h *hairpinIngress) classify(local, peer net.Addr) (string, error) {
	dst, ok := local.(*net.TCPAddr)
	if !ok {
		return "", fmt.Errorf("%w: local socket address is not TCP", hairpin.ErrConfig)
	}
	a, ok := netip.AddrFromSlice(dst.IP)
	if !ok {
		return "", fmt.Errorf("%w: local socket IP invalid", hairpin.ErrConfig)
	}
	a = a.Unmap()
	ingress := false
	for _, ip := range h.config.PublicIPs {
		if a.String() == ip {
			ingress = true
			break
		}
	}
	if !ingress {
		return "", nil
	}
	src, ok := peer.(*net.TCPAddr)
	if !ok {
		return "", fmt.Errorf("%w: peer socket address is not TCP", hairpin.ErrConfig)
	}
	p, ok := netip.AddrFromSlice(src.IP)
	p = p.Unmap()
	localPeer := p.IsLoopback() || p.String() == h.config.PrimaryIPv4 || slices.Contains(h.config.PublicIPs, p.String())
	if !ok || !localPeer || (dst.Port != 80 && dst.Port != 443) {
		return "", fmt.Errorf("%w: ingress peer or destination port invalid", hairpin.ErrConfig)
	}
	if !hairpin.PublicIPv4(h.config.PublicIPv4) {
		return "", fmt.Errorf("%w: derived public source invalid", hairpin.ErrConfig)
	}
	return h.config.PublicIPv4, nil
}
func (l *hairpinListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		mark, err := l.ingress.classify(c.LocalAddr(), c.RemoteAddr())
		if err != nil {
			c.Close()
			continue
		}
		if mark != "" {
			return &hairpinConnection{Conn: c, public: mark}, nil
		}
		return c, nil
	}
}

// hairpinConnContext marks a hairpin connection's requests. The mark sits
// under every wrapper the accept path adds (TLS on :443, the PROXY
// protocol connection on an armed edge), so each NetConn() layer is
// unwrapped until the hairpin connection or the raw socket.
func hairpinConnContext(ctx context.Context, c net.Conn) context.Context {
	for c != nil {
		if h, ok := c.(*hairpinConnection); ok {
			return context.WithValue(ctx, hairpinContextKey{}, h.public)
		}
		u, ok := c.(interface{ NetConn() net.Conn })
		if !ok {
			break
		}
		c = u.NetConn()
	}
	return ctx
}
func normalizeHairpin(r *http.Request) {
	public, ok := r.Context().Value(hairpinContextKey{}).(string)
	if !ok {
		return
	}
	_, port, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		port = "0"
	}
	r.RemoteAddr = net.JoinHostPort(public, port)
	// The ordinary public path reconstructs client forwarding and its proof.
	// A local connection has no right to supply any prior forwarding identity.
	for key := range r.Header {
		lower := strings.ToLower(key)
		if strings.HasPrefix(lower, "x-forwarded-") || lower == "forwarded" || lower == "x-real-ip" || lower == "x-carlos-hairpin" {
			delete(r.Header, key)
		}
	}
	// Every other address claim, in every spelling (clientip.go, #1791).
	stripLocalClaims(r)
}

// ConfigureGroupHairpin preserves the exact fixed-box listener/server objects.
// Root ownership, signed instance identity and the boot binding are checked
// once before any group listener serves. Public requests retain socket identity.
func ConfigureGroupHairpin(srv *http.Server, ln net.Listener) (net.Listener, error) {
	c, err := hairpin.Load()
	if err != nil || c == nil {
		return ln, err
	}
	if err := hairpinSupported(); err != nil {
		return nil, err
	}
	return configureHairpin(srv, ln, *c), nil
}

// configureHairpin is ConfigureGroupHairpin once the configuration is
// loaded and checked: it marks connections on ln and normalises their
// requests on srv.
func configureHairpin(srv *http.Server, ln net.Listener, c hairpin.Config) net.Listener {
	h := &hairpinIngress{config: c}
	previous := srv.ConnContext
	srv.ConnContext = func(ctx context.Context, c net.Conn) context.Context {
		if previous != nil {
			ctx = previous(ctx, c)
		}
		return hairpinConnContext(ctx, c)
	}
	handler := srv.Handler
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { normalizeHairpin(r); handler.ServeHTTP(w, r) })
	return &hairpinListener{Listener: ln, ingress: h}
}
