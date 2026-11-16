package rootaws

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/defaults"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
)

// The invariant (stopping rule 2, root-worker liveness): every response a
// platform AWS client receives is read through one bounded RoundTripper
// (boundedTransport). It applies a header timeout and a body inactivity
// limit measured per response, before net/http's own client sees the
// response, so a redirect body the client drains is bounded too. The
// loaders here (LoadDefaultConfig, LoadStaticConfig) hand out configs whose
// HTTPClient is that transport's client, and BoundedHTTPClient is the same
// client for one built from bare service options. TestAWSClientsAreBounded
// fails when root-graph code builds an AWS config or client another way,
// apart from its commented allowlist.
//
// Why it is needed: the SDK's default HTTP client bounds the dial (30 s) and
// the TLS handshake (10 s) and nothing after that. A store that accepts the
// request and never answers, or answers and then stops sending the body,
// holds the call until the caller's context ends, and many agent loops run
// each pass on context.Background(): one such call parks the loop until the
// process restarts.
//
// Both bounds are per-phase INACTIVITY limits, not deadlines. Neither caps a
// whole call: an upload's own write time is not counted, and a download that
// keeps receiving bytes is never cut off, however long it takes. They
// guarantee only that a call cannot wait forever on a store that has gone
// quiet; a caller that needs a whole-request or whole-pass bound still sets
// its own.
//
// The values are this tree's own ceiling for one store request: 120 s is
// hostbox.RequestLimit, lease's stagingRequestTimeout and
// claimgeneration's generationRequestLimit, each a bound on a WHOLE request.
// A healthy bucket answers in well under a second, so a call that waits this
// long for its headers, or gets no bytes at all for this long, is stalled,
// not slow, and no call that fits those whole-request bounds today can be cut
// by these per-phase ones. How long a stalled call takes to fail depends on
// where it stalls: one attempt that stalls at once on the headers ends in
// 120 s, and with the SDK's three attempts in about six minutes plus dial
// time and backoff. The timers are independent, so an attempt whose headers
// come just inside 120 s and whose decoded body then stalls takes up to
// 240 s, about twelve minutes over three attempts, and body progress before
// a stall extends that further.
const (
	// ResponseHeaderTimeout bounds the wait for a response's headers once
	// the request, body included, has been written.
	ResponseHeaderTimeout = 120 * time.Second
	// BodyIdleTimeout bounds how long a body read may wait while the
	// response's connection receives nothing. It runs only while a read is
	// in progress, so a caller pausing between reads is never cut off.
	BodyIdleTimeout = 120 * time.Second
)

// withStallBounds puts the loading client ahead of the caller's options, so
// an explicit WithHTTPClient from a caller still wins: a deliberate
// override, which only tests use (awsmanaged's fake transports) and
// TestAWSClientsAreBounded keeps out of the root binary's production code.
// boundConfig finishes the job once the config loads.
func withStallBounds(opts []func(*awsconfig.LoadOptions) error) []func(*awsconfig.LoadOptions) error {
	return append([]func(*awsconfig.LoadOptions) error{awsconfig.WithHTTPClient(loadingClient(ResponseHeaderTimeout))}, opts...)
}

// loadingClient is the HTTP client the SDK loads the config over: a
// BuildableClient, because the SDK applies a CA bundle (AWS_CA_BUNDLE) only
// to one and refuses to load a bundle over anything else, with the header
// timeout and HTTP/1.1 only already set (http1Only). The credential clients
// the loader builds (STS, SSO, IMDS) keep this client, so they get the
// header timeout but not the body limit; IMDS adds its own 250 ms dial and
// 500 ms header timeouts to a BuildableClient, which a non-buildable client
// would lose. Service clients built from the loaded config get
// boundConfig's client instead.
func loadingClient(header time.Duration) *awshttp.BuildableClient {
	return awshttp.NewBuildableClient().WithTransportOptions(func(t *http.Transport) {
		t.ResponseHeaderTimeout = header
		http1Only(t)
	})
}

// http1Only turns HTTP/2 off. Body progress is measured per connection
// (progressConn), which is per response only when a connection carries one
// response at a time: under HTTP/2 another stream's data or a PING would
// count as progress for a stalled response and keep it alive for good. S3
// and the S3-compatible stores this platform uses speak HTTP/1.1.
//
// The SDK's default transport has already offered "h2" in its TLS config's
// ALPN list by the time this runs (net/http sets it when the transport is
// first cloned), so that entry goes too: a server that picked h2 would
// otherwise answer a client that can no longer speak it.
func http1Only(t *http.Transport) {
	t.ForceAttemptHTTP2 = false
	t.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	var p http.Protocols
	p.SetHTTP1(true)
	t.Protocols = &p
	if c := t.TLSClientConfig; c != nil {
		c.NextProtos = slices.DeleteFunc(slices.Clone(c.NextProtos), func(s string) bool { return s == "h2" })
	}
}

// boundConfig replaces the loaded config's HTTP client with the bounded
// one, built from the client the SDK loaded over (so a CA bundle it applied
// stays) with the config's defaults mode applied now, as each service client
// would have applied it. The result is not a BuildableClient, so no service
// client can rewrite its dialer and drop the progress wrap under a
// non-legacy defaults mode. A client that is not a BuildableClient is a
// caller's own (withStallBounds) and is left as given.
func boundConfig(cfg aws.Config, idle time.Duration) (aws.Config, error) {
	bc, ok := cfg.HTTPClient.(*awshttp.BuildableClient)
	if !ok {
		return cfg, nil
	}
	client, err := boundedClient(withDefaultsMode(bc, cfg), idle)
	if err != nil {
		return aws.Config{}, err
	}
	cfg.HTTPClient = client
	return cfg, nil
}

// withDefaultsMode applies a non-legacy defaults mode's dial and TLS
// timeouts the way a service client's resolveHTTPClient does for a
// BuildableClient. Legacy, the default, changes nothing.
func withDefaultsMode(bc *awshttp.BuildableClient, cfg aws.Config) *awshttp.BuildableClient {
	var mode aws.DefaultsMode
	mode.SetFromString(string(cfg.DefaultsMode))
	if mode == aws.DefaultsModeAuto {
		mode = defaults.ResolveDefaultsModeAuto(cfg.Region, cfg.RuntimeEnvironment)
	}
	mc, err := defaults.GetModeConfiguration(mode)
	if err != nil {
		return bc
	}
	return bc.WithDialerOptions(func(d *net.Dialer) {
		if v, ok := mc.GetConnectTimeout(); ok {
			d.Timeout = v
		}
	}).WithTransportOptions(func(t *http.Transport) {
		if v, ok := mc.GetTLSNegotiationTimeout(); ok {
			t.TLSHandshakeTimeout = v
		}
	})
}

// BoundedHTTPClient is the bounded client for an AWS client built from bare
// service options rather than a loaded config: set it as the options'
// HTTPClient.
func BoundedHTTPClient() aws.HTTPClient {
	c, err := boundedClient(loadingClient(ResponseHeaderTimeout), BodyIdleTimeout)
	if err != nil {
		// Only an SDK whose frozen client is no longer an *http.Client gets
		// here, and TestExportedStallBounds fails on it first.
		panic(err)
	}
	return c
}

// boundedClient is bc's own client (Freeze: the SDK's 307/308-only redirect
// policy and its transport) with boundedTransport between that client and
// the transport, and every connection the transport dials counting its
// reads. The dial wrap goes on last, after any dialer change.
func boundedClient(bc *awshttp.BuildableClient, idle time.Duration) (aws.HTTPClient, error) {
	bc = bc.WithTransportOptions(func(t *http.Transport) {
		http1Only(t)
		if dial := t.DialContext; dial != nil {
			t.DialContext = progressDial(dial)
		} else {
			t.DialContext = progressDial((&net.Dialer{}).DialContext)
		}
	})
	frozen, ok := bc.Freeze().(*http.Client)
	if !ok {
		return nil, fmt.Errorf("rootaws: the SDK's frozen HTTP client is %T, not *http.Client", bc.Freeze())
	}
	c := *frozen
	c.Transport = &boundedTransport{next: frozen.Transport, idle: idle, header: bc.GetTransport().ResponseHeaderTimeout}
	return &c, nil
}

// boundedTransport is the one RoundTripper every response passes through.
// It sits under net/http's client, so the body it hands up is already
// bounded when the client drains a redirect's body or the SDK decodes an
// answer or a caller streams a GetObject body.
type boundedTransport struct {
	next http.RoundTripper
	idle time.Duration
	// header is the transport's ResponseHeaderTimeout, kept for tests to
	// read; the transport under next enforces it.
	header time.Duration
}

func (t *boundedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	var conn atomic.Pointer[progressConn]
	trace := &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
		if pc := connProgress(info.Conn); pc != nil {
			conn.Store(pc)
		}
	}}
	resp, err := t.next.RoundTrip(req.WithContext(httptrace.WithClientTrace(req.Context(), trace)))
	if err != nil || resp == nil {
		return resp, err
	}
	if resp.Body != nil && resp.Body != http.NoBody {
		// conn is nil only if the connection was not dialed through
		// progressDial, which boundedClient always installs; the bound then
		// measures each Read on its own, stricter but never absent.
		resp.Body = &idleBody{rc: resp.Body, idle: t.idle, conn: conn.Load()}
	}
	return resp, nil
}

func progressDial(dial func(ctx context.Context, network, addr string) (net.Conn, error)) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := dial(ctx, network, addr)
		if err != nil || c == nil {
			return c, err
		}
		return &progressConn{Conn: c}, nil
	}
}

// progressConn records when the connection last received bytes. Progress is
// measured here, below TLS and below HTTP's chunk decoding: one body Read
// can span many socket reads (net/http's chunked reader keeps filling the
// caller's buffer until the chunk ends), so the time a single Read takes says
// nothing about whether the store is still sending. With HTTP/2 off, a
// connection carries one response at a time.
type progressConn struct {
	net.Conn
	last atomic.Int64 // UnixNano of the last read that returned bytes; 0 before any
}

func (c *progressConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.last.Store(time.Now().UnixNano())
	}
	return n, err
}

// connProgress finds the progressConn under the connection a request got:
// net/http hands GotConn the TLS connection over it for https.
func connProgress(c net.Conn) *progressConn {
	for i := 0; i < 4 && c != nil; i++ {
		if pc, ok := c.(*progressConn); ok {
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

// bodyStallError is a body read that waited the idle bound with the
// connection receiving nothing. It is a timeout, as the transport's own
// header timeout is.
type bodyStallError struct{ idle time.Duration }

func (e bodyStallError) Error() string {
	return fmt.Sprintf("rootaws: response body stalled: no data for %s", e.idle)
}
func (bodyStallError) Timeout() bool   { return true }
func (bodyStallError) Temporary() bool { return true }

// idleBody fails a Read during which the response's connection has received
// nothing for idle, by closing the body under it, which is how net/http
// aborts a pending read. Quiet time counts from the later of the Read's
// start and the connection's last received bytes, so neither a consumer's
// pause between reads nor a long Read that keeps receiving is a stall.
type idleBody struct {
	rc   io.ReadCloser
	idle time.Duration
	conn *progressConn // nil: each Read measured on its own

	mu        sync.Mutex // guards the fields below; never held across I/O
	timer     *time.Timer
	reading   bool
	readStart int64 // UnixNano
	stalled   bool
}

func (b *idleBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	if b.stalled {
		b.mu.Unlock()
		return 0, bodyStallError{b.idle}
	}
	b.reading, b.readStart = true, time.Now().UnixNano()
	if b.timer == nil {
		b.timer = time.AfterFunc(b.idle, b.check)
	} else {
		b.timer.Reset(b.idle)
	}
	b.mu.Unlock()

	n, err := b.rc.Read(p)

	b.mu.Lock()
	b.reading = false
	b.timer.Stop()
	stalled := b.stalled
	b.mu.Unlock()
	if stalled {
		return n, bodyStallError{b.idle}
	}
	return n, err
}

// check runs when the timer fires: a stall if the connection has been quiet
// for idle since the Read began, otherwise the timer waits out the rest. A
// check that fires after its Read returned finds reading false (or a newer
// Read's start) and does nothing harmful.
func (b *idleBody) check() {
	b.mu.Lock()
	if !b.reading || b.stalled {
		b.mu.Unlock()
		return
	}
	last := b.readStart
	if b.conn != nil {
		last = max(last, b.conn.last.Load())
	}
	if quiet := time.Duration(time.Now().UnixNano() - last); quiet < b.idle {
		b.timer.Reset(b.idle - quiet)
		b.mu.Unlock()
		return
	}
	b.stalled = true
	b.mu.Unlock()
	b.rc.Close() // unblocks the pending Read
}

func (b *idleBody) Close() error { return b.rc.Close() }

// IsBounded reports whether c is a client from this file: net/http's client
// over boundedTransport. Tests elsewhere use it to check their wiring.
func IsBounded(c aws.HTTPClient) bool {
	hc, ok := c.(*http.Client)
	if !ok {
		return false
	}
	_, ok = hc.Transport.(*boundedTransport)
	return ok
}
