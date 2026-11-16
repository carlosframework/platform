package upstreamguard_test

import (
	"context"
	"errors"
	"net"
	"syscall"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/upstreamguard"
	"github.com/carlosframework/platform/internal/upstreamguard/guardtest"
)

// TestControl is the hook's table: link-local (IPv4 and IPv6, mapped or
// zoned) and the AWS IMDS IPv6 address are refused; loopback and private
// addresses, which real upstreams use, and unix paths are not.
func TestControl(t *testing.T) {
	for _, tc := range []struct {
		network, address string
		refused          bool
	}{
		{"tcp4", "169.254.169.254:80", true},
		{"tcp6", "[::ffff:169.254.169.254]:80", true},
		{"tcp4", "169.254.0.1:8080", true},
		{"tcp6", "[fe80::1]:80", true},
		{"tcp6", "[fe80::1%eth0]:80", true},
		{"tcp6", "[fd00:ec2::254]:80", true},
		{"tcp4", "127.0.0.1:80", false},
		{"tcp4", "10.0.0.5:80", false},
		{"tcp6", "[::1]:80", false},
		{"tcp6", "[fd00:ec2::253]:80", false},
		{"unix", "/run/carlos/app.sock", false},
	} {
		err := upstreamguard.Control(tc.network, tc.address, nil)
		if got := errors.Is(err, upstreamguard.ErrLinkLocal); got != tc.refused {
			t.Errorf("Control(%q, %q) = %v, want refused=%v", tc.network, tc.address, err, tc.refused)
		}
	}
}

// TestDialerKeepsBaseAndChainsControl: Dialer keeps the caller's settings
// and runs the caller's own Control (and ControlContext) after the guard.
func TestDialerKeepsBaseAndChainsControl(t *testing.T) {
	r := guardtest.Resolver(t, "imds.test", "169.254.169.254")
	var ran int
	base := net.Dialer{Timeout: 7 * time.Second, KeepAlive: 11 * time.Second, Resolver: r,
		Control: func(string, string, syscall.RawConn) error { ran++; return nil }}
	d := upstreamguard.Dialer(base)
	if d.Timeout != base.Timeout || d.KeepAlive != base.KeepAlive || d.Resolver != r {
		t.Fatalf("Dialer lost the base settings: %+v", d)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, err := d.DialContext(ctx, "tcp", "imds.test:80"); !errors.Is(err, upstreamguard.ErrLinkLocal) {
		t.Fatalf("dial imds.test = %v, want ErrLinkLocal after resolution", err)
	}
	if ran != 0 {
		t.Fatalf("base Control ran %d times on a refused address, want 0", ran)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	c, err := d.DialContext(ctx, "tcp", ln.Addr().String())
	if err != nil {
		t.Fatalf("dial loopback: %v", err)
	}
	c.Close()
	if ran != 1 {
		t.Fatalf("base Control ran %d times on loopback, want 1", ran)
	}

	var ranCtx int
	dc := upstreamguard.Dialer(net.Dialer{ControlContext: func(context.Context, string, string, syscall.RawConn) error { ranCtx++; return nil }})
	if _, err := dc.DialContext(ctx, "tcp", "169.254.169.254:80"); !errors.Is(err, upstreamguard.ErrLinkLocal) {
		t.Fatalf("dial with a base ControlContext = %v, want ErrLinkLocal", err)
	}
	if c, err := dc.DialContext(ctx, "tcp", ln.Addr().String()); err != nil {
		t.Fatalf("dial loopback with a base ControlContext: %v", err)
	} else {
		c.Close()
	}
	if ranCtx != 1 {
		t.Fatalf("base ControlContext ran %d times, want 1", ranCtx)
	}
}
