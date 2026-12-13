package fakevendor

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"time"
)

// MsgNotLoopback is the refusal of an address that is not a loopback IP
// address and port. The address fills %q.
const MsgNotLoopback = "the fake vendor listens only on a loopback IP address and port, such as 127.0.0.1:9911 or [::1]:9911; %q is not one"

// Serve's bounds: a request's headers, and the wait for open requests
// once ctx ends.
const (
	readHeaderTimeout = 10 * time.Second
	shutdownGrace     = 5 * time.Second
)

// CheckListen accepts only a literal loopback IP (127.0.0.0/8 or ::1, no
// zone) with a numeric port, 0 to 65535, and returns the address to bind.
// A hostname (localhost included), an unspecified or any other address,
// or a bare :port is refused, before anything binds: the fake vendor
// answers anyone who reaches it.
func CheckListen(addr string) (string, error) {
	refused := fmt.Errorf(MsgNotLoopback, addr)
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", refused
	}
	ip, err := netip.ParseAddr(host)
	if err != nil || ip.Zone() != "" || ip.Is4In6() || !ip.IsLoopback() {
		return "", refused
	}
	if n, err := strconv.ParseUint(port, 10, 16); err != nil || strconv.FormatUint(n, 10) != port {
		return "", refused
	}
	return net.JoinHostPort(ip.String(), port), nil
}

// Listen is net.Listen on tcp, after CheckListen.
func Listen(addr string) (net.Listener, error) {
	bind, err := CheckListen(addr)
	if err != nil {
		return nil, err
	}
	return net.Listen("tcp", bind)
}

// Serve answers on ln with scripts, or with the default alone when scripts
// is nil, until ctx ends. It then shuts down, giving open requests
// shutdownGrace, and closes ln. A clean stop is nil.
func Serve(ctx context.Context, ln net.Listener, scripts *Scripts) error {
	h := &Handler{}
	if scripts != nil {
		h.Next = scripts.Next
	}
	return serveWith(ctx, ln, h)
}

// serveWith is Serve with its handler given.
func serveWith(ctx context.Context, ln net.Listener, h http.Handler) error {
	srv := &http.Server{Handler: h, ReadHeaderTimeout: readHeaderTimeout}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	select {
	case err := <-done:
		return fmt.Errorf("fake vendor: %w", err)
	case <-ctx.Done():
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownGrace)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		_ = srv.Close()
	}
	if err := <-done; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("fake vendor: %w", err)
	}
	return nil
}
