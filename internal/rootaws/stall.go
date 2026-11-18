package rootaws

import (
	"context"
	"crypto/tls"
	"errors"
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
	"github.com/aws/aws-sdk-go-v2/credentials/endpointcreds"
	"github.com/aws/aws-sdk-go-v2/credentials/logincreds"
	"github.com/aws/aws-sdk-go-v2/credentials/ssocreds"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/sso"
	"github.com/aws/aws-sdk-go-v2/service/ssooidc"
	"github.com/aws/aws-sdk-go-v2/service/sts"
)

// The invariant (stopping rule 2, root-worker liveness): every response a
// platform AWS client receives is read through one bounded RoundTripper
// (boundedTransport). It applies a header timeout and a body inactivity
// limit measured per response, before net/http's own client sees the
// response, so a redirect body the client drains is bounded too. The
// loaders here (LoadDefaultConfig, LoadStaticConfig) hand out configs whose
// HTTPClient is that transport's client, the credential clients the SDK
// builds while loading (STS, SSO, container credentials) call through it
// too, login-session credentials, which cannot, are refused, and
// BoundedHTTPClient is the same client for one built from bare service
// options. TestAWSClientsAreBounded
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

// stallLoad is one config load under the stall bounds: the body bound, the
// loading client it injects (which carries the header bound), and whether
// that client is still the one the SDK loads over once every option has run
// (owned). A caller's explicit
// client (WithHTTPClient, or an option setting LoadOptions.HTTPClient) is a
// deliberate override, which only tests use (awsmanaged's fake transports)
// and TestAWSClientsAreBounded keeps out of the root binary's production
// code: it is left as given, and so are the credential clients built over
// it. Ownership is decided by identity before the SDK resolves anything,
// so a CA bundle, which the SDK applies to a copy of whichever
// BuildableClient it was given, does not blur ours with a caller's.
type stallLoad struct {
	idle    time.Duration
	loading *awshttp.BuildableClient
	owned   bool // set while the options run, before the SDK resolves
	// login is set when a credential the load resolved is a login session
	// (logincreds), directly or as an assumed role's source: its sign-in
	// client cannot be bounded, so boundConfig refuses the load.
	login bool
}

// errLoginSession refuses login-session credentials (a profile's
// login_session): the SDK builds their sign-in client from the config while
// it loads and offers no hook to replace it, so their refresh would have the
// header bound but no body bound.
var errLoginSession = errors.New("rootaws: login-session credentials (login_session) are not supported: their sign-in client cannot be bounded; use another credential source")

func newStallLoad(header, idle time.Duration) *stallLoad {
	return &stallLoad{idle: idle, loading: loadingClient(header)}
}

// withStallBounds is the production bounds around the caller's options.
func withStallBounds(opts []func(*awsconfig.LoadOptions) error) ([]func(*awsconfig.LoadOptions) error, *stallLoad) {
	l := newStallLoad(ResponseHeaderTimeout, BodyIdleTimeout)
	return l.options(opts), l
}

// options puts the loading client ahead of the caller's options, so a
// caller's own client still wins, and an option after them that records
// whether it did and, if not, bounds the credential clients
// (boundCredentialClients). The loaders' own options that follow set neither
// the HTTP client nor a credential provider's options. boundConfig finishes
// the job once the config loads.
func (l *stallLoad) options(opts []func(*awsconfig.LoadOptions) error) []func(*awsconfig.LoadOptions) error {
	out := make([]func(*awsconfig.LoadOptions) error, 0, len(opts)+2)
	out = append(out, awsconfig.WithHTTPClient(l.loading))
	out = append(out, opts...)
	return append(out, func(o *awsconfig.LoadOptions) error {
		l.owned = o.HTTPClient == aws.HTTPClient(l.loading)
		if l.owned {
			l.boundCredentialClients(o)
		}
		return nil
	})
}

// loadingClient is the HTTP client the SDK loads the config over: a
// BuildableClient, because the SDK applies a CA bundle (AWS_CA_BUNDLE) only
// to one and refuses to load a bundle over anything else, with the header
// timeout and HTTP/1.1 only already set (http1Only). The credential clients
// the loader builds over it (STS for assume-role and web identity, SSO and
// SSO OIDC) are bounded when their providers are built, and container
// credentials, which the SDK would give a default client of their own, get
// a bounded one (boundCredentialClients). Login-session credentials are
// refused (errLoginSession). IMDS keeps this client as the SDK builds it:
// IMDS adds its own 250 ms dial and 500 ms header timeouts to a
// BuildableClient, which a non-buildable client would lose, and its
// provider builds the client after every option has run. Service clients
// built from the loaded config get boundConfig's client.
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

// boundCredentialClients bounds the clients the SDK builds for credential
// providers while it loads: each provider's options hook gets ours first,
// then any hook the caller set, so a client the caller's hook supplies stays
// as given. Ours wraps the SDK's client so every call it makes passes the
// bounded client as a per-operation option, built from that client's own
// HTTP client: the loading client with the CA bundle and defaults mode the
// SDK applied. Rebuilding the service client instead would rerun its
// constructor's finalizers on options that already carry them.
func (l *stallLoad) boundCredentialClients(o *awsconfig.LoadOptions) {
	endpoint := o.EndpointCredentialOptions
	o.EndpointCredentialOptions = func(eo *endpointcreds.Options) {
		// Container credentials (AWS_CONTAINER_CREDENTIALS_*): with no
		// client the provider would build a default one with no bounds. The
		// loading client without its CA bundle, as that default has none.
		if eo.HTTPClient == nil {
			eo.HTTPClient = mustBoundedClient(l.loading, l.idle)
		}
		if endpoint != nil {
			endpoint(eo)
		}
	}
	assumeRole := o.AssumeRoleCredentialOptions
	o.AssumeRoleCredentialOptions = func(ro *stscreds.AssumeRoleOptions) {
		if c, ok := ro.Client.(*sts.Client); ok {
			// The source credentials the role is assumed with. This SDK
			// refuses a login-session source profile itself; the check
			// keeps the refusal if a later one accepts it.
			if aws.IsCredentialsProvider(c.Options().Credentials, (*logincreds.Provider)(nil)) {
				l.login = true
			}
			if hc, ok := l.credentialClient(c.Options().HTTPClient); ok {
				ro.Client = boundedSTS{c: c, hc: hc}
			}
		}
		if assumeRole != nil {
			assumeRole(ro)
		}
	}
	webIdentity := o.WebIdentityRoleCredentialOptions
	o.WebIdentityRoleCredentialOptions = func(wo *stscreds.WebIdentityRoleOptions) {
		// The SDK runs this hook twice: once with no client, to see whether
		// the options name one, then on the provider over its own client.
		if c, ok := wo.Client.(*sts.Client); ok {
			if hc, ok := l.credentialClient(c.Options().HTTPClient); ok {
				wo.Client = boundedSTS{c: c, hc: hc}
			}
		}
		if webIdentity != nil {
			webIdentity(wo)
		}
	}
	ssoProvider := o.SSOProviderOptions
	o.SSOProviderOptions = func(so *ssocreds.Options) {
		if c, ok := so.Client.(*sso.Client); ok {
			if hc, ok := l.credentialClient(c.Options().HTTPClient); ok {
				so.Client = boundedSSO{c: c, hc: hc}
			}
		}
		if ssoProvider != nil {
			ssoProvider(so)
		}
	}
	ssoToken := o.SSOTokenProviderOptions
	o.SSOTokenProviderOptions = func(to *ssocreds.SSOTokenProviderOptions) {
		if c, ok := to.Client.(*ssooidc.Client); ok {
			if hc, ok := l.credentialClient(c.Options().HTTPClient); ok {
				to.Client = boundedSSOOIDC{c: c, hc: hc}
			}
		}
		if ssoToken != nil {
			ssoToken(to)
		}
	}
}

// credentialClient is the bounded client over a credential client's own
// HTTP client, which is the loading client (or the SDK's CA-bundle copy of
// it, with the client's defaults mode applied) while the load is owned.
func (l *stallLoad) credentialClient(hc any) (aws.HTTPClient, bool) {
	bc, ok := hc.(*awshttp.BuildableClient)
	if !ok {
		return nil, false
	}
	return mustBoundedClient(bc, l.idle), true
}

// boundedSTS, boundedSSO and boundedSSOOIDC are the SDK's credential
// clients with the bounded HTTP client set ahead of the provider's own
// per-operation options.
type boundedSTS struct {
	c  *sts.Client
	hc aws.HTTPClient
}

func (b boundedSTS) use(o *sts.Options) { o.HTTPClient = b.hc }

func (b boundedSTS) AssumeRole(ctx context.Context, in *sts.AssumeRoleInput, optFns ...func(*sts.Options)) (*sts.AssumeRoleOutput, error) {
	return b.c.AssumeRole(ctx, in, append([]func(*sts.Options){b.use}, optFns...)...)
}

func (b boundedSTS) AssumeRoleWithWebIdentity(ctx context.Context, in *sts.AssumeRoleWithWebIdentityInput, optFns ...func(*sts.Options)) (*sts.AssumeRoleWithWebIdentityOutput, error) {
	return b.c.AssumeRoleWithWebIdentity(ctx, in, append([]func(*sts.Options){b.use}, optFns...)...)
}

type boundedSSO struct {
	c  *sso.Client
	hc aws.HTTPClient
}

func (b boundedSSO) GetRoleCredentials(ctx context.Context, in *sso.GetRoleCredentialsInput, optFns ...func(*sso.Options)) (*sso.GetRoleCredentialsOutput, error) {
	use := func(o *sso.Options) { o.HTTPClient = b.hc }
	return b.c.GetRoleCredentials(ctx, in, append([]func(*sso.Options){use}, optFns...)...)
}

type boundedSSOOIDC struct {
	c  *ssooidc.Client
	hc aws.HTTPClient
}

func (b boundedSSOOIDC) CreateToken(ctx context.Context, in *ssooidc.CreateTokenInput, optFns ...func(*ssooidc.Options)) (*ssooidc.CreateTokenOutput, error) {
	use := func(o *ssooidc.Options) { o.HTTPClient = b.hc }
	return b.c.CreateToken(ctx, in, append([]func(*ssooidc.Options){use}, optFns...)...)
}

// boundConfig replaces the loaded config's HTTP client with the bounded
// one, built from the client the SDK loaded over (so a CA bundle it applied
// stays) with the config's defaults mode applied now, as each service client
// would have applied it. The result is not a BuildableClient, so no service
// client can rewrite its dialer and drop the progress wrap under a
// non-legacy defaults mode. A load whose client the caller overrode
// (stallLoad) is left as given, whatever the client's type. A load that
// resolved login-session credentials is refused (errLoginSession).
func boundConfig(cfg aws.Config, l *stallLoad) (aws.Config, error) {
	if !l.owned {
		return cfg, nil
	}
	if l.login || aws.IsCredentialsProvider(cfg.Credentials, (*logincreds.Provider)(nil)) {
		return aws.Config{}, errLoginSession
	}
	bc, ok := cfg.HTTPClient.(*awshttp.BuildableClient)
	if !ok {
		return aws.Config{}, fmt.Errorf("rootaws: the SDK loaded over a %T, not the loading client", cfg.HTTPClient)
	}
	client, err := boundedClient(withDefaultsMode(bc, cfg), l.idle)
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
	return mustBoundedClient(loadingClient(ResponseHeaderTimeout), BodyIdleTimeout)
}

func mustBoundedClient(bc *awshttp.BuildableClient, idle time.Duration) aws.HTTPClient {
	c, err := boundedClient(bc, idle)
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
