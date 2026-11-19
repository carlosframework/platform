package proxyproto

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"
)

var loopback = []netip.Addr{netip.MustParseAddr("127.0.0.1")}

// listen wraps a real loopback listener with cfg.
func listen(t *testing.T, cfg Config) *Listener {
	t.Helper()
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	l := NewListener(inner, cfg)
	t.Cleanup(func() { l.Close() })
	return l
}

// dial connects a client to l.
func dial(t *testing.T, l *Listener) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// accept returns the next wrapped connection, failing if Accept takes
// longer than a second (it must never wait on the client).
func accept(t *testing.T, l *Listener) *Conn {
	t.Helper()
	type res struct {
		c   net.Conn
		err error
	}
	ch := make(chan res, 1)
	go func() {
		c, err := l.Accept()
		ch <- res{c, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatalf("accept: %v", r.err)
		}
		pc, ok := r.c.(*Conn)
		if !ok {
			t.Fatalf("accept returned %T, want *Conn", r.c)
		}
		t.Cleanup(func() { pc.Close() })
		return pc
	case <-time.After(time.Second):
		t.Fatal("accept did not return within 1s")
		return nil
	}
}

// pair dials l and accepts the connection.
func pair(t *testing.T, l *Listener) (client net.Conn, server *Conn) {
	t.Helper()
	client = dial(t, l)
	return client, accept(t, l)
}

func write(t *testing.T, c net.Conn, b []byte) {
	t.Helper()
	if _, err := c.Write(b); err != nil {
		t.Fatalf("write: %v", err)
	}
}

// readExactly reads len(want) bytes from c within a second and compares.
func readExactly(t *testing.T, c net.Conn, want []byte) {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(time.Second))
	defer c.SetReadDeadline(time.Time{})
	got := make([]byte, len(want))
	if _, err := io.ReadFull(c, got); err != nil {
		t.Fatalf("read: %v (got %q)", err, got)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("read %q, want %q", got, want)
	}
}

// stateWithin resolves c's state on another goroutine and fails if that
// takes longer than d.
func stateWithin(t *testing.T, c *Conn, d time.Duration) State {
	t.Helper()
	ch := make(chan State, 1)
	go func() { ch <- c.State() }()
	select {
	case s := <-ch:
		return s
	case <-time.After(d):
		t.Fatalf("State() did not resolve within %v", d)
		return StatePending
	}
}

// expectClosed checks the client side sees the server close the connection.
func expectClosed(t *testing.T, client net.Conn) {
	t.Helper()
	client.SetReadDeadline(time.Now().Add(time.Second))
	var b [1]byte
	n, err := client.Read(b[:])
	if err == nil || n != 0 {
		t.Fatalf("client read = %d, %v; want the connection closed", n, err)
	}
	if ne, ok := err.(net.Error); ok && ne.Timeout() {
		t.Fatalf("client read timed out; want the connection closed")
	}
}

func proxyHeader(src string) []byte {
	return build(0x1, 0x11, src, "54.77.110.223:443", nil)
}

func TestTrustedProxyRewritesRemoteAddr(t *testing.T) {
	l := listen(t, Config{Trusted: loopback, HeaderTimeout: 5 * time.Second})
	client, c := pair(t, l)
	write(t, client, append(proxyHeader("203.0.113.7:51000"), "GET"...))

	if got := c.RemoteAddr().String(); got != "203.0.113.7:51000" {
		t.Fatalf("RemoteAddr = %s, want 203.0.113.7:51000", got)
	}
	if s := c.State(); s != StateProxied {
		t.Fatalf("State = %v, want proxied", s)
	}
	if !c.Trusted() {
		t.Fatal("Trusted = false, want true")
	}
	if got, want := c.Peer().String(), client.LocalAddr().String(); got != want {
		t.Fatalf("Peer = %s, want the kernel peer %s", got, want)
	}
	readExactly(t, c, []byte("GET"))
	cn := l.Counters()
	if cn.Proxied != 1 {
		t.Fatalf("Proxied = %d, want 1", cn.Proxied)
	}
	if n := cn.ProxiedByNode[netip.MustParseAddr("127.0.0.1")]; n != 1 {
		t.Fatalf("ProxiedByNode[127.0.0.1] = %d, want 1", n)
	}
}

func TestUntrustedHeaderIgnored(t *testing.T) {
	l := listen(t, Config{HeaderTimeout: 5 * time.Second})
	client, c := pair(t, l)
	write(t, client, append(proxyHeader("203.0.113.7:51000"), "GET"...))

	if got, want := c.RemoteAddr().String(), client.LocalAddr().String(); got != want {
		t.Fatalf("RemoteAddr = %s, want the kernel peer %s", got, want)
	}
	readExactly(t, c, []byte("GET"))
	if s := c.State(); s != StatePlain {
		t.Fatalf("State = %v, want plain", s)
	}
	cn := l.Counters()
	if cn.Ignored != 1 || cn.IgnoredPrivate != 0 || cn.Proxied != 0 {
		t.Fatalf("counters = %+v, want Ignored 1 only", cn)
	}
}

func TestUntrustedPrivateHeaderCounted(t *testing.T) {
	l := listen(t, Config{HeaderTimeout: 5 * time.Second}).withPeer(func(k netip.AddrPort) netip.AddrPort {
		return netip.AddrPortFrom(netip.MustParseAddr("172.31.99.9"), k.Port())
	})
	client, c := pair(t, l)
	write(t, client, append(proxyHeader("203.0.113.7:51000"), "GET"...))

	readExactly(t, c, []byte("GET"))
	if got := c.Peer().Addr().String(); got != "172.31.99.9" {
		t.Fatalf("Peer = %s, want 172.31.99.9", got)
	}
	if c.Trusted() {
		t.Fatal("Trusted = true, want false")
	}
	cn := l.Counters()
	if cn.Ignored != 1 || cn.IgnoredPrivate != 1 {
		t.Fatalf("Ignored = %d, IgnoredPrivate = %d, want 1 and 1", cn.Ignored, cn.IgnoredPrivate)
	}
}

func TestUntrustedMalformedClosed(t *testing.T) {
	l := listen(t, Config{HeaderTimeout: 5 * time.Second})
	client, c := pair(t, l)
	bad := proxyHeader("203.0.113.7:51000")
	bad[12] = 0x11 // version 1
	write(t, client, bad)

	if s := stateWithin(t, c, time.Second); s != StateFailed {
		t.Fatalf("State = %v, want failed", s)
	}
	expectClosed(t, client)
	if n := l.Counters().Malformed; n != 1 {
		t.Fatalf("Malformed = %d, want 1", n)
	}
}

func TestNoSignaturePassthrough(t *testing.T) {
	data := []byte("\x16\x03\x01\x02\x00hello")
	for _, tc := range []struct {
		name    string
		trusted []netip.Addr
		want    State
	}{
		{"untrusted", nil, StatePlain},
		{"trusted", loopback, StateNoClient},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := listen(t, Config{Trusted: tc.trusted, HeaderTimeout: 5 * time.Second})
			client, c := pair(t, l)
			write(t, client, data)
			readExactly(t, c, data)
			if s := c.State(); s != tc.want {
				t.Fatalf("State = %v, want %v", s, tc.want)
			}
			if got, want := c.RemoteAddr().String(), client.LocalAddr().String(); got != want {
				t.Fatalf("RemoteAddr = %s, want the kernel peer %s", got, want)
			}
			cn := l.Counters()
			if tc.want == StateNoClient && cn.NoClient != 1 {
				t.Fatalf("NoClient = %d, want 1", cn.NoClient)
			}
			if cn.Proxied != 0 || cn.Ignored != 0 || cn.Malformed != 0 {
				t.Fatalf("counters = %+v, want no header counted", cn)
			}
		})
	}
}

// TestSignaturePrefixReplayed: a stream that matches the signature for
// several bytes and then differs is replayed whole, on a trusted connection.
func TestTrustedSignaturePrefixReplayed(t *testing.T) {
	data := []byte("\r\n\r\nGET / HTTP/1.1\r\n")
	l := listen(t, Config{Trusted: loopback, HeaderTimeout: 5 * time.Second})
	client, c := pair(t, l)
	write(t, client, data)
	readExactly(t, c, data)
	if s := c.State(); s != StateNoClient {
		t.Fatalf("State = %v, want no-client", s)
	}
}

func TestLocalHeaderNoClient(t *testing.T) {
	l := listen(t, Config{Trusted: loopback, HeaderTimeout: 5 * time.Second})
	client, c := pair(t, l)
	write(t, client, append(build(0x0, 0x00, "", "", nil), "GET"...))

	if s := c.State(); s != StateNoClient {
		t.Fatalf("State = %v, want no-client", s)
	}
	if got, want := c.RemoteAddr().String(), client.LocalAddr().String(); got != want {
		t.Fatalf("RemoteAddr = %s, want the kernel peer %s", got, want)
	}
	readExactly(t, c, []byte("GET"))
	if n := l.Counters().NoClient; n != 1 {
		t.Fatalf("NoClient = %d, want 1", n)
	}
}

func TestSecondHeaderIsPayload(t *testing.T) {
	l := listen(t, Config{Trusted: loopback, HeaderTimeout: 5 * time.Second})
	client, c := pair(t, l)
	second := proxyHeader("198.51.100.4:4000")
	write(t, client, append(proxyHeader("203.0.113.7:51000"), second...))

	if got := c.RemoteAddr().String(); got != "203.0.113.7:51000" {
		t.Fatalf("RemoteAddr = %s, want the first header's source", got)
	}
	readExactly(t, c, second)
	if n := l.Counters().Proxied; n != 1 {
		t.Fatalf("Proxied = %d, want 1", n)
	}
}

func TestMarkerSourceClosed(t *testing.T) {
	l := listen(t, Config{
		Trusted:       loopback,
		HeaderTimeout: 5 * time.Second,
		Marker:        netip.MustParsePrefix("192.0.2.0/24"),
	})
	client, c := pair(t, l)
	write(t, client, append(proxyHeader("192.0.2.1:4000"), "GET"...))

	if s := stateWithin(t, c, time.Second); s != StateFailed {
		t.Fatalf("State = %v, want failed", s)
	}
	expectClosed(t, client)
	cn := l.Counters()
	if cn.MarkerTrusted != 1 || cn.Proxied != 0 {
		t.Fatalf("MarkerTrusted = %d, Proxied = %d, want 1 and 0", cn.MarkerTrusted, cn.Proxied)
	}
}

func TestTrustedUnusableSourceClosed(t *testing.T) {
	l := listen(t, Config{Trusted: loopback, HeaderTimeout: 5 * time.Second})
	client, c := pair(t, l)
	write(t, client, append(proxyHeader("127.0.0.9:4000"), "GET"...))

	if s := stateWithin(t, c, time.Second); s != StateFailed {
		t.Fatalf("State = %v, want failed", s)
	}
	expectClosed(t, client)
	cn := l.Counters()
	if cn.Malformed != 1 || cn.Proxied != 0 {
		t.Fatalf("Malformed = %d, Proxied = %d, want 1 and 0", cn.Malformed, cn.Proxied)
	}
}

// TestTrustedIdleBeforeHeader: a trusted connection that sends nothing (an
// NLB connection whose client never sent a byte) closes at the deadline and
// counts as idle, not as a timeout.
func TestTrustedIdleBeforeHeader(t *testing.T) {
	l := listen(t, Config{Trusted: loopback, HeaderTimeout: 50 * time.Millisecond})
	client, c := pair(t, l)

	if s := stateWithin(t, c, time.Second); s != StateFailed {
		t.Fatalf("State = %v, want failed", s)
	}
	expectClosed(t, client)
	cn := l.Counters()
	if cn.Idle != 1 || cn.Timeout != 0 || cn.Malformed != 0 {
		t.Fatalf("Idle = %d, Timeout = %d, Malformed = %d, want 1, 0 and 0", cn.Idle, cn.Timeout, cn.Malformed)
	}
}

// TestTrustedHeaderTimeoutPartialSignature: a few signature bytes, then
// silence. A started header is a timeout, never idle.
func TestTrustedHeaderTimeoutPartialSignature(t *testing.T) {
	l := listen(t, Config{Trusted: loopback, HeaderTimeout: 50 * time.Millisecond})
	client, c := pair(t, l)
	write(t, client, proxyHeader("203.0.113.7:51000")[:3])

	if s := stateWithin(t, c, time.Second); s != StateFailed {
		t.Fatalf("State = %v, want failed", s)
	}
	expectClosed(t, client)
	cn := l.Counters()
	if cn.Timeout != 1 || cn.Idle != 0 {
		t.Fatalf("Timeout = %d, Idle = %d, want 1 and 0", cn.Timeout, cn.Idle)
	}
}

// TestUntrustedSilentIsNotIdle: idle counts trusted connections only; an
// untrusted one has no header deadline and is left to the server.
func TestUntrustedSilentIsNotIdle(t *testing.T) {
	l := listen(t, Config{HeaderTimeout: 50 * time.Millisecond})
	_, c := pair(t, l)
	c.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	buf := make([]byte, 1)
	if _, err := c.Read(buf); err == nil {
		t.Fatal("Read returned no error on a silent connection")
	}
	cn := l.Counters()
	if cn.Idle != 0 || cn.Timeout != 0 {
		t.Fatalf("Idle = %d, Timeout = %d, want 0 and 0", cn.Idle, cn.Timeout)
	}
}

// TestTrustedHeaderTimeoutPartial: half a header, then silence.
func TestTrustedHeaderTimeoutPartial(t *testing.T) {
	l := listen(t, Config{Trusted: loopback, HeaderTimeout: 50 * time.Millisecond})
	client, c := pair(t, l)
	write(t, client, proxyHeader("203.0.113.7:51000")[:20])

	if s := stateWithin(t, c, time.Second); s != StateFailed {
		t.Fatalf("State = %v, want failed", s)
	}
	expectClosed(t, client)
	cn := l.Counters()
	if cn.Timeout != 1 || cn.Malformed != 0 || cn.Idle != 0 {
		t.Fatalf("Timeout = %d, Malformed = %d, Idle = %d, want 1, 0 and 0", cn.Timeout, cn.Malformed, cn.Idle)
	}
}

func TestSilentTrustedDoesNotBlockAccept(t *testing.T) {
	l := listen(t, Config{Trusted: loopback, HeaderTimeout: 10 * time.Second})
	_, silent := pair(t, l)

	client, c := pair(t, l)
	write(t, client, append(proxyHeader("203.0.113.7:51000"), "GET"...))
	if s := stateWithin(t, c, time.Second); s != StateProxied {
		t.Fatalf("second connection State = %v, want proxied", s)
	}
	if s := State(silent.state.Load()); s != StatePending {
		t.Fatalf("silent connection state = %v, want still pending", s)
	}
}

func TestCloseDuringPendingParse(t *testing.T) {
	l := listen(t, Config{Trusted: loopback, HeaderTimeout: 10 * time.Second})
	client, c := pair(t, l)
	write(t, client, []byte(Signature)[:5]) // a partial signature, then silence

	got := make(chan State, 1)
	go func() { got <- c.State() }()
	time.Sleep(50 * time.Millisecond) // let State() block in the read

	closed := make(chan error, 1)
	go func() { closed <- c.Close() }()
	select {
	case <-closed:
	case <-time.After(100 * time.Millisecond):
		t.Fatal("Close did not return within 100ms")
	}
	select {
	case s := <-got:
		if s != StateFailed {
			t.Fatalf("State = %v, want failed", s)
		}
	case <-time.After(time.Second):
		t.Fatal("State() did not return after Close")
	}
	cn := l.Counters()
	if cn.Timeout != 0 || cn.Malformed != 0 {
		t.Fatalf("counters = %+v, want a local close counted nowhere", cn)
	}
}

// TestBarrierPendingHeaderCompletesAsNoClient is mandatory race test (a),
// spec §9: a trusted connection is mid-header (signature consumed, fixed
// part not yet read) when the barrier goes up; it then completes a valid
// PROXY header and must resolve to no-client, without CloseTrusted.
func TestBarrierPendingHeaderCompletesAsNoClient(t *testing.T) {
	var barrier atomic.Bool
	reached := make(chan string, 1)
	release := make(chan struct{})
	l := listen(t, Config{
		Trusted:       loopback,
		HeaderTimeout: 10 * time.Second,
		Barrier:       barrier.Load,
		ParseHook: func(stage string) {
			reached <- stage
			<-release
		},
	})
	client, c := pair(t, l)
	header := proxyHeader("203.0.113.7:51000")
	write(t, client, header[:12]) // the signature only

	got := make(chan State, 1)
	go func() { got <- c.State() }()
	select {
	case stage := <-reached:
		if stage != "signature-read" {
			t.Fatalf("hook stage = %q, want signature-read", stage)
		}
	case <-time.After(time.Second):
		t.Fatal("the parse never reached signature-read")
	}
	if s := State(c.state.Load()); s != StatePending {
		t.Fatalf("state at the hook = %v, want pending", s)
	}

	barrier.Store(true)
	write(t, client, append(header[12:], "GET"...))
	close(release)

	select {
	case s := <-got:
		if s != StateNoClient {
			t.Fatalf("State = %v, want no-client", s)
		}
	case <-time.After(time.Second):
		t.Fatal("State() did not resolve")
	}
	if got, want := c.RemoteAddr().String(), client.LocalAddr().String(); got != want {
		t.Fatalf("RemoteAddr = %s, want the kernel peer %s", got, want)
	}
	readExactly(t, c, []byte("GET"))
	cn := l.Counters()
	if cn.Proxied != 0 || len(cn.ProxiedByNode) != 0 {
		t.Fatalf("Proxied = %d, ProxiedByNode = %v, want none", cn.Proxied, cn.ProxiedByNode)
	}
	if cn.NoClient != 1 {
		t.Fatalf("NoClient = %d, want 1", cn.NoClient)
	}
}

// TestBarrierLaterAcceptIsNoClient is mandatory race test (b), spec §9: a
// trusted connection accepted after the barrier is up, with a valid header,
// resolves to no-client.
func TestBarrierLaterAcceptIsNoClient(t *testing.T) {
	l := listen(t, Config{
		Trusted:       loopback,
		HeaderTimeout: 10 * time.Second,
		Barrier:       func() bool { return true },
	})
	client, c := pair(t, l)
	write(t, client, append(proxyHeader("203.0.113.7:51000"), "GET"...))

	if s := stateWithin(t, c, time.Second); s != StateNoClient {
		t.Fatalf("State = %v, want no-client", s)
	}
	if got, want := c.RemoteAddr().String(), client.LocalAddr().String(); got != want {
		t.Fatalf("RemoteAddr = %s, want the kernel peer %s", got, want)
	}
	readExactly(t, c, []byte("GET"))
	if n := l.Counters().Proxied; n != 0 {
		t.Fatalf("Proxied = %d, want 0", n)
	}
}

func TestCloseTrustedClosesPendingAndOpen(t *testing.T) {
	untrustedPort := make(chan uint16, 1)
	l := listen(t, Config{Trusted: loopback, HeaderTimeout: 10 * time.Second})
	l.withPeer(func(k netip.AddrPort) netip.AddrPort {
		select {
		case p := <-untrustedPort:
			if p == k.Port() {
				return netip.AddrPortFrom(netip.MustParseAddr("198.51.100.9"), k.Port())
			}
			untrustedPort <- p
		default:
		}
		return k
	})

	pendingClient, pending := pair(t, l)

	openClient, open := pair(t, l)
	write(t, openClient, append(proxyHeader("203.0.113.7:51000"), "GET"...))
	if s := stateWithin(t, open, time.Second); s != StateProxied {
		t.Fatalf("open State = %v, want proxied", s)
	}

	plainClient := dial(t, l)
	untrustedPort <- netip.MustParseAddrPort(plainClient.LocalAddr().String()).Port()
	plain := accept(t, l)
	if plain.Trusted() {
		t.Fatal("the third connection is trusted; want untrusted")
	}

	if n := l.CloseTrusted(); n != 2 {
		t.Fatalf("CloseTrusted = %d, want 2", n)
	}
	expectClosed(t, pendingClient)
	expectClosed(t, openClient)
	if s := stateWithin(t, pending, time.Second); s != StateFailed {
		t.Fatalf("pending State = %v, want failed", s)
	}

	write(t, plainClient, []byte("hello"))
	readExactly(t, plain, []byte("hello"))
	if s := plain.State(); s != StatePlain {
		t.Fatalf("plain State = %v, want plain", s)
	}

	if n := l.CloseTrusted(); n != 0 {
		t.Fatalf("second CloseTrusted = %d, want 0 (closed conns leave the registry)", n)
	}
}

// readWithin reads len(want) bytes from c without setting a deadline of its
// own, failing if that takes longer than d.
func readWithin(t *testing.T, c net.Conn, want []byte, d time.Duration) {
	t.Helper()
	type res struct {
		b   []byte
		err error
	}
	ch := make(chan res, 1)
	go func() {
		b := make([]byte, len(want))
		_, err := io.ReadFull(c, b)
		ch <- res{b, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatalf("read: %v (got %q)", r.err, r.b)
		}
		if !bytes.Equal(r.b, want) {
			t.Fatalf("read %q, want %q", r.b, want)
		}
	case <-time.After(d):
		c.Close()
		t.Fatalf("read did not return within %v", d)
	}
}

// TestTrustedHeaderDeadlineCleared: once the header is read, the header
// deadline is gone; a keep-alive read after it would have passed succeeds.
func TestTrustedHeaderDeadlineCleared(t *testing.T) {
	l := listen(t, Config{Trusted: loopback, HeaderTimeout: 50 * time.Millisecond})
	client, c := pair(t, l)
	write(t, client, proxyHeader("203.0.113.7:51000"))
	if s := stateWithin(t, c, time.Second); s != StateProxied {
		t.Fatalf("State = %v, want proxied", s)
	}
	time.Sleep(100 * time.Millisecond) // past accept + HeaderTimeout
	write(t, client, []byte("GET"))
	readWithin(t, c, []byte("GET"), time.Second)
	if n := l.Counters().Timeout; n != 0 {
		t.Fatalf("Timeout = %d, want 0", n)
	}
}

// TestTrustedCallerDeadlineSurvivesParse: a read deadline the caller set
// before the state resolved is the one in force after the parse, not the
// header deadline and not none.
func TestTrustedCallerDeadlineSurvivesParse(t *testing.T) {
	l := listen(t, Config{Trusted: loopback, HeaderTimeout: 50 * time.Millisecond})
	client, c := pair(t, l)
	callerDL := time.Now().Add(400 * time.Millisecond)
	if err := c.SetReadDeadline(callerDL); err != nil {
		t.Fatalf("SetReadDeadline: %v", err)
	}
	write(t, client, proxyHeader("203.0.113.7:51000"))
	if s := stateWithin(t, c, time.Second); s != StateProxied {
		t.Fatalf("State = %v, want proxied", s)
	}
	time.Sleep(100 * time.Millisecond) // past the header deadline
	write(t, client, []byte("GET"))
	readWithin(t, c, []byte("GET"), time.Second)

	// No more data: the read must end at the caller's deadline.
	errc := make(chan error, 1)
	go func() {
		var b [1]byte
		_, err := c.Read(b[:])
		errc <- err
	}()
	select {
	case err := <-errc:
		if !isTimeout(err) {
			t.Fatalf("read error = %v, want a timeout", err)
		}
		if time.Now().Before(callerDL) {
			t.Fatal("read timed out before the caller's deadline")
		}
	case <-time.After(2 * time.Second):
		c.Close()
		t.Fatal("read did not time out: the caller's deadline was lost")
	}
}

// TestTrustedHeaderDeadlineFromAccept: the header deadline counts from
// accept, so a resolution started after HeaderTimeout has passed times out
// even with the header already sent.
func TestTrustedHeaderDeadlineFromAccept(t *testing.T) {
	l := listen(t, Config{Trusted: loopback, HeaderTimeout: 50 * time.Millisecond})
	client, c := pair(t, l)
	write(t, client, append(proxyHeader("203.0.113.7:51000"), "GET"...))
	time.Sleep(100 * time.Millisecond)

	if s := stateWithin(t, c, time.Second); s != StateFailed {
		t.Fatalf("State = %v, want failed (deadline from accept)", s)
	}
	cn := l.Counters()
	if cn.Timeout != 1 || cn.Proxied != 0 {
		t.Fatalf("Timeout = %d, Proxied = %d, want 1 and 0", cn.Timeout, cn.Proxied)
	}
}

// TestBarrierMarkerStillClosed: with the barrier up, a marker header is
// still closed and counted MarkerTrusted, the S3 evidence spec §4.7 and
// §6.4 read before trust-resume.
func TestBarrierMarkerStillClosed(t *testing.T) {
	l := listen(t, Config{
		Trusted:       loopback,
		HeaderTimeout: 5 * time.Second,
		Marker:        netip.MustParsePrefix("192.0.2.0/24"),
		Barrier:       func() bool { return true },
	})
	client, c := pair(t, l)
	write(t, client, append(proxyHeader("192.0.2.1:4000"), "GET"...))

	if s := stateWithin(t, c, time.Second); s != StateFailed {
		t.Fatalf("State = %v, want failed", s)
	}
	expectClosed(t, client)
	cn := l.Counters()
	if cn.MarkerTrusted != 1 || cn.NoClient != 0 || cn.Proxied != 0 {
		t.Fatalf("MarkerTrusted = %d, NoClient = %d, Proxied = %d, want 1, 0, 0",
			cn.MarkerTrusted, cn.NoClient, cn.Proxied)
	}
}

// TestTrustedIPv4MappedPeer: on a dual-stack listener an IPv4 peer arrives
// as ::ffff:a.b.c.d and must still match a trusted IPv4 address; a
// Trusted entry written IPv4-mapped matches too.
func TestTrustedIPv4MappedPeer(t *testing.T) {
	for _, tc := range []struct {
		name    string
		trusted string
	}{
		{"trusted-ipv4", "127.0.0.1"},
		{"trusted-mapped", "::ffff:127.0.0.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inner, err := net.Listen("tcp", "[::]:0")
			if err != nil {
				t.Skipf("no IPv6 listener: %v", err)
			}
			l := NewListener(inner, Config{
				Trusted:       []netip.Addr{netip.MustParseAddr(tc.trusted)},
				HeaderTimeout: 5 * time.Second,
			})
			t.Cleanup(func() { l.Close() })
			port := inner.Addr().(*net.TCPAddr).Port
			client, err := net.Dial("tcp", net.JoinHostPort("127.0.0.1", fmt.Sprint(port)))
			if err != nil {
				t.Skipf("listener is not dual-stack: %v", err)
			}
			t.Cleanup(func() { client.Close() })
			c := accept(t, l)
			kernel := c.NetConn().RemoteAddr().(*net.TCPAddr).AddrPort().Addr()
			if !kernel.Is4In6() {
				t.Skipf("kernel peer %s is not IPv4-mapped", kernel)
			}

			write(t, client, append(proxyHeader("203.0.113.7:51000"), "GET"...))
			if !c.Trusted() {
				t.Fatalf("Trusted = false for mapped peer %s, want true", kernel)
			}
			if s := stateWithin(t, c, time.Second); s != StateProxied {
				t.Fatalf("State = %v, want proxied", s)
			}
			if got := c.RemoteAddr().String(); got != "203.0.113.7:51000" {
				t.Fatalf("RemoteAddr = %s, want 203.0.113.7:51000", got)
			}
			if n := l.Counters().ProxiedByNode[netip.MustParseAddr("127.0.0.1")]; n != 1 {
				t.Fatalf("ProxiedByNode[127.0.0.1] = %d, want 1", n)
			}
		})
	}
}

// closeWriter is the interface net/http asserts on its connection before
// it half-closes an early error reply (net/http's closeWriteAndWait).
type closeWriter interface{ CloseWrite() error }

// A *Conn keeps the inner TCP connection's half-close: CloseWrite ends the
// server's writes (the client reads EOF) while the client can still send,
// trusted or not. Over a connection without one it is an error, not a
// full close.
func TestConnCloseWrite(t *testing.T) {
	for _, trusted := range []bool{false, true} {
		t.Run(fmt.Sprintf("trusted=%v", trusted), func(t *testing.T) {
			cfg := Config{}
			if trusted {
				cfg.Trusted = loopback
			}
			l := listen(t, cfg)
			client, server := pair(t, l)
			if trusted {
				write(t, client, proxyHeader("203.0.113.7:51000"))
				if s := stateWithin(t, server, time.Second); s != StateProxied {
					t.Fatalf("State = %v, want proxied", s)
				}
			}
			var c net.Conn = server
			cw, ok := c.(closeWriter)
			if !ok {
				t.Fatal("*Conn has no CloseWrite: net/http cannot half-close an armed listener's connection")
			}
			write(t, server, []byte("bye"))
			if err := cw.CloseWrite(); err != nil {
				t.Fatalf("CloseWrite: %v", err)
			}
			readExactly(t, client, []byte("bye"))
			client.SetReadDeadline(time.Now().Add(time.Second))
			if n, err := client.Read(make([]byte, 1)); n != 0 || err != io.EOF {
				t.Fatalf("client read after CloseWrite = %d, %v; want EOF", n, err)
			}
			// The read side is still open: the client's bytes arrive.
			write(t, client, []byte("still here"))
			readExactly(t, server, []byte("still here"))
		})
	}
	// An inner connection without a half-close: an error, and the
	// connection is not closed.
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	var pc net.Conn = &Conn{inner: a}
	cw, ok := pc.(closeWriter)
	if !ok {
		t.Fatal("*Conn has no CloseWrite")
	}
	if err := cw.CloseWrite(); err == nil {
		t.Fatal("CloseWrite over a net.Pipe returned nil")
	}
	go func() { _, _ = b.Write([]byte("x")) }()
	if _, err := io.ReadFull(a, make([]byte, 1)); err != nil {
		t.Fatalf("the pipe was closed by CloseWrite: %v", err)
	}
}
