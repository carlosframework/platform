package rootaws

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
)

// bounds reads back what a client will apply.
func bounds(t *testing.T, c aws.HTTPClient) (header, idle time.Duration) {
	t.Helper()
	if !IsBounded(c) {
		t.Fatalf("HTTP client is %T, not the bounded client", c)
	}
	bt := c.(*http.Client).Transport.(*boundedTransport)
	return bt.header, bt.idle
}

// Every loader in this package hands out a config whose HTTP client is the
// bounded one, at the production values.
func TestLoadersInstallStallBounds(t *testing.T) {
	loaders := map[string]func(t *testing.T) (aws.Config, error){
		"LoadDefaultConfig": func(t *testing.T) (aws.Config, error) {
			dir := t.TempDir()
			t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(dir, "absent"))
			t.Setenv("AWS_CONFIG_FILE", filepath.Join(dir, "absent"))
			return LoadDefaultConfig(context.Background())
		},
		"LoadStaticConfig": func(t *testing.T) (aws.Config, error) {
			return LoadStaticConfig(context.Background(), "ACCESS", "SECRET")
		},
		// LoadDefaultConfig's root branch: its own options come after the
		// caller's, and the config is bounded after it loads.
		"loadRootConfig": func(t *testing.T) (aws.Config, error) {
			opts, l := withStallBounds(nil)
			cfg, err := loadRootConfig(context.Background(), filepath.Join(t.TempDir(), "absent"), opts...)
			if err != nil {
				return cfg, err
			}
			return boundConfig(cfg, l)
		},
	}
	for name, load := range loaders {
		t.Run(name, func(t *testing.T) {
			isolatedAWSEnv(t)
			cfg, err := load(t)
			if err != nil {
				t.Fatal(err)
			}
			header, idle := bounds(t, cfg.HTTPClient)
			if header != ResponseHeaderTimeout || idle != BodyIdleTimeout {
				t.Fatalf("bounds %s/%s, want %s/%s", header, idle, ResponseHeaderTimeout, BodyIdleTimeout)
			}
		})
	}
}

// A caller's explicit HTTP client is a deliberate override and stays as
// given (awsmanaged's tests inject fake transports this way), whether or not
// it is a BuildableClient like the one the loaders inject (#1143), and
// however the caller sets it.
func TestCallerHTTPClientStays(t *testing.T) {
	overrides := map[string]func() aws.HTTPClient{
		"http.Client":     func() aws.HTTPClient { return &http.Client{} },
		"BuildableClient": func() aws.HTTPClient { return awshttp.NewBuildableClient() },
	}
	for name, client := range overrides {
		for _, set := range []string{"WithHTTPClient", "option"} {
			t.Run(name+"/"+set, func(t *testing.T) {
				isolatedAWSEnv(t)
				own := client()
				opt := awsconfig.WithHTTPClient(own)
				if set == "option" {
					opt = func(o *awsconfig.LoadOptions) error { o.HTTPClient = own; return nil }
				}
				cfg, err := LoadStaticConfig(context.Background(), "ACCESS", "SECRET", opt)
				if err != nil {
					t.Fatal(err)
				}
				if cfg.HTTPClient != own {
					t.Fatalf("the caller's client was replaced by %T", cfg.HTTPClient)
				}
			})
		}
	}
}

// With a CA bundle the SDK hands back its own copy of a caller's
// BuildableClient, carrying the bundle: still the caller's, so it is not
// bounded, while the loaders' own client under the same bundle is
// (TestStallBoundsKeepCABundle).
func TestCallerBuildableClientStaysUnderCABundle(t *testing.T) {
	isolatedAWSEnv(t)
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	t.Setenv("AWS_CA_BUNDLE", caBundle(t, srv))
	own := awshttp.NewBuildableClient()
	cfg, err := LoadStaticConfig(context.Background(), "ACCESS", "SECRET", awsconfig.WithHTTPClient(own))
	if err != nil {
		t.Fatal(err)
	}
	if IsBounded(cfg.HTTPClient) {
		t.Fatal("the caller's BuildableClient was replaced by the bounded client")
	}
	bc, ok := cfg.HTTPClient.(*awshttp.BuildableClient)
	if !ok {
		t.Fatalf("the caller's client came back as %T", cfg.HTTPClient)
	}
	if h := bc.GetTransport().ResponseHeaderTimeout; h != 0 {
		t.Fatalf("the caller's client picked up a header timeout: %s", h)
	}
	if bc.GetTransport().TLSClientConfig == nil || bc.GetTransport().TLSClientConfig.RootCAs == nil {
		t.Fatal("the CA bundle did not reach the caller's client")
	}
}

// The client for bare service options carries the same production values.
func TestExportedStallBounds(t *testing.T) {
	header, idle := bounds(t, BoundedHTTPClient())
	if header != ResponseHeaderTimeout || idle != BodyIdleTimeout {
		t.Fatalf("bounds %s/%s", header, idle)
	}
}

// A non-legacy defaults mode's dial and TLS timeouts still apply, as a
// service client applied them to a BuildableClient before.
func TestDefaultsModeTimeoutsStillApply(t *testing.T) {
	cfg := aws.Config{DefaultsMode: aws.DefaultsModeStandard, Region: "us-east-1"}
	bc := withDefaultsMode(loadingClient(ResponseHeaderTimeout), cfg)
	if d := bc.GetDialer().Timeout; d != 3100*time.Millisecond {
		t.Fatalf("standard mode dial timeout %s", d)
	}
	if d := bc.GetTransport().TLSHandshakeTimeout; d != 3100*time.Millisecond {
		t.Fatalf("standard mode TLS timeout %s", d)
	}
	if h := bc.GetTransport().ResponseHeaderTimeout; h != ResponseHeaderTimeout {
		t.Fatalf("defaults mode dropped the header timeout: %s", h)
	}
	legacy := withDefaultsMode(loadingClient(ResponseHeaderTimeout), aws.Config{})
	if d := legacy.GetDialer().Timeout; d != 30*time.Second {
		t.Fatalf("legacy mode dial timeout %s", d)
	}
}

// The CA bundle still loads, through the BuildableClient the SDK loads
// over; TestStallBodyFailsOverTLS shows it reaches the bounded client.
func TestStallBoundsKeepCABundle(t *testing.T) {
	isolatedAWSEnv(t)
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	t.Setenv("AWS_CA_BUNDLE", caBundle(t, srv))
	cfg, err := LoadStaticConfig(context.Background(), "ACCESS", "SECRET")
	if err != nil {
		t.Fatalf("a CA bundle no longer loads: %v", err)
	}
	if header, _ := bounds(t, cfg.HTTPClient); header != ResponseHeaderTimeout {
		t.Fatalf("the CA bundle dropped the header timeout: %s", header)
	}
}

func caBundle(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	bundle := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(bundle, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return bundle
}

const (
	// The stall tests' bounds: a stall must fail, so short is fine.
	testHeaderTimeout = 300 * time.Millisecond
	testIdleTimeout   = 300 * time.Millisecond
	// The progress tests' bound, with the server's gaps a twentieth of it
	// (progressGap): a loaded runner would have to delay one write by
	// nearly a second to fail them falsely.
	progressIdle = time.Second
	progressGap  = progressIdle / 20
	// stallDeadline is the watchdog on a stalled call: the bound plus slack
	// for a loaded machine, far short of a hang.
	stallDeadline = 10 * time.Second
)

// errNotLocal is a test client's refusal to dial anything but loopback.
var errNotLocal = errors.New("rootaws test: refusing to dial a non-loopback address")

// loopbackOnly is a dialer Control that refuses every address but a
// loopback one. It runs on the address actually dialed, after name
// resolution and before any packet is sent, and survives the dialer copies
// a defaults mode and the bounded client make.
func loopbackOnly(network, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	if ip := net.ParseIP(host); ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("%w: %s %s", errNotLocal, network, address)
	}
	return nil
}

// localStallLoad is newStallLoad for tests: its loading client dials only
// loopback addresses and uses no proxy, whatever the environment says, so a
// test can reach nothing but its own fixtures. The client stays the one the
// load injects, so the loads it runs are owned and take the production
// wrapping path.
func localStallLoad(header, idle time.Duration) *stallLoad {
	l := newStallLoad(header, idle)
	l.loading = l.loading.WithDialerOptions(func(d *net.Dialer) { d.Control = loopbackOnly }).
		WithTransportOptions(func(t *http.Transport) { t.Proxy = nil })
	return l
}

// The test clients refuse a non-loopback address before dialing it.
func TestLocalStallLoadDialsOnlyLoopback(t *testing.T) {
	isolatedAWSEnv(t)
	_, err := get(stallClient(t, "http://192.0.2.1", testIdleTimeout))
	if !errors.Is(err, errNotLocal) {
		t.Fatalf("a non-loopback dial was not refused: %v", err)
	}
}

// stallClient is an S3 client built the way the loaders build one, with
// the test bounds (testHeaderTimeout and idle), one attempt per call,
// against url. The environment (AWS_CA_BUNDLE, AWS_DEFAULTS_MODE) applies.
func stallClient(t *testing.T, url string, idle time.Duration) *awss3.Client {
	t.Helper()
	l := localStallLoad(testHeaderTimeout, idle)
	cfg, err := awsconfig.LoadDefaultConfig(context.Background(), l.options([]func(*awsconfig.LoadOptions) error{
		awsconfig.WithRegion("us-east-1"),
		awsconfig.WithSharedConfigFiles([]string{}), awsconfig.WithSharedCredentialsFiles([]string{}),
		awsconfig.WithCredentialsProvider(credentials.NewStaticCredentialsProvider("ACCESS", "SECRET", "")),
		awsconfig.WithRetryMaxAttempts(1),
	})...)
	if err != nil {
		t.Fatal(err)
	}
	if cfg, err = boundConfig(cfg, l); err != nil {
		t.Fatal(err)
	}
	return awss3.NewFromConfig(cfg, func(o *awss3.Options) {
		o.BaseEndpoint = aws.String(url)
		o.UsePathStyle = true
	})
}

// stallServer runs handler; a handler that blocks waits on done, which
// closes before the server does.
func stallServer(t *testing.T, handler func(w http.ResponseWriter, r *http.Request, done <-chan struct{})) string {
	t.Helper()
	isolatedAWSEnv(t)
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { handler(w, r, done) }))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(done) })
	return srv.URL
}

func block(r *http.Request, done <-chan struct{}) {
	select {
	case <-r.Context().Done():
	case <-done:
	}
}

// stalls runs call under a watchdog and wants it to fail with a timeout
// before stallDeadline.
func stalls(t *testing.T, call func() error) error {
	t.Helper()
	got := make(chan error, 1)
	go func() { got <- call() }()
	select {
	case err := <-got:
		if err == nil {
			t.Fatal("a stalled call succeeded")
		}
		var ne net.Error
		if !errors.As(err, &ne) || !ne.Timeout() {
			t.Fatalf("not a timeout: %v", err)
		}
		return err
	case <-time.After(stallDeadline):
		t.Fatalf("a stalled call was still blocked after %s", stallDeadline)
		return nil
	}
}

func getObject(c *awss3.Client) (io.ReadCloser, error) {
	out, err := c.GetObject(context.Background(), &awss3.GetObjectInput{Bucket: aws.String("b"), Key: aws.String("k")})
	if err != nil {
		return nil, err
	}
	return out.Body, nil
}

func get(c *awss3.Client) ([]byte, error) {
	body, err := getObject(c)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	return io.ReadAll(body)
}

func getErr(c *awss3.Client) func() error {
	return func() error { _, err := get(c); return err }
}

// (a) A store that takes the request and never sends headers.
func TestStallNoHeadersFails(t *testing.T) {
	url := stallServer(t, func(w http.ResponseWriter, r *http.Request, done <-chan struct{}) { block(r, done) })
	stalls(t, getErr(stallClient(t, url, testIdleTimeout)))
}

func stallAfterSome(w http.ResponseWriter, r *http.Request, done <-chan struct{}) {
	w.Header().Set("Content-Length", "1048576")
	w.WriteHeader(http.StatusOK)
	w.Write(bytes.Repeat([]byte("x"), 1024))
	w.(http.Flusher).Flush()
	block(r, done)
}

func wantBodyStall(t *testing.T, err error) {
	t.Helper()
	var stall bodyStallError
	if !errors.As(err, &stall) {
		t.Fatalf("not the body bound: %v", err)
	}
}

// (b) Headers, part of the body, then nothing: a streamed GetObject body
// read by the caller.
func TestStallBodyFailsGetObject(t *testing.T) {
	url := stallServer(t, stallAfterSome)
	wantBodyStall(t, stalls(t, getErr(stallClient(t, url, testIdleTimeout))))
}

// (b) under each non-legacy defaults mode, which makes a service client
// rewrite a BuildableClient's dialer (Astra round 2). The bounded client is
// not buildable, so the bound stays.
func TestStallBodyFailsUnderDefaultsModes(t *testing.T) {
	for _, mode := range []string{"standard", "in-region", "cross-region", "auto"} {
		t.Run(mode, func(t *testing.T) {
			url := stallServer(t, stallAfterSome)
			t.Setenv("AWS_DEFAULTS_MODE", mode)
			wantBodyStall(t, stalls(t, getErr(stallClient(t, url, testIdleTimeout))))
		})
	}
}

// (b) A 307 whose body never comes: net/http's client drains a small
// redirect body before following it, under the bounded transport, so the
// drain is bounded too and the call goes on to the redirect's target
// (Astra round 2). Unbounded, the drain blocks for good.
func TestStallRedirectBodyIsBounded(t *testing.T) {
	url := stallServer(t, func(w http.ResponseWriter, r *http.Request, done <-chan struct{}) {
		if strings.HasPrefix(r.URL.Path, "/elsewhere/") {
			io.WriteString(w, "moved")
			return
		}
		w.Header().Set("Location", "/elsewhere"+r.URL.Path)
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusTemporaryRedirect)
		w.(http.Flusher).Flush()
		block(r, done)
	})
	c := stallClient(t, url, testIdleTimeout)
	type result struct {
		body []byte
		err  error
	}
	got := make(chan result, 1)
	go func() { b, err := get(c); got <- result{b, err} }()
	select {
	case r := <-got:
		if r.err != nil || string(r.body) != "moved" {
			t.Fatalf("got %q, %v; want the redirect target's answer", r.body, r.err)
		}
	case <-time.After(stallDeadline):
		t.Fatalf("the redirect's body drain was still blocked after %s", stallDeadline)
	}
}

// (b) over TLS: the bound finds its connection under the TLS one, and the
// handshake succeeds only because the CA bundle reached the bounded client.
func TestStallBodyFailsOverTLS(t *testing.T) {
	isolatedAWSEnv(t)
	done := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { stallAfterSome(w, r, done) }))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(done) })
	t.Setenv("AWS_CA_BUNDLE", caBundle(t, srv))
	wantBodyStall(t, stalls(t, getErr(stallClient(t, srv.URL, testIdleTimeout))))
}

// The transport never negotiates HTTP/2, even against a TLS server that
// offers it: per-connection progress is per-response progress only over
// HTTP/1.1 (Astra round 2).
func TestNeverNegotiatesHTTP2(t *testing.T) {
	isolatedAWSEnv(t)
	var proto atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proto.Store(int32(r.ProtoMajor))
		io.WriteString(w, "ok")
	}))
	srv.EnableHTTP2 = true
	srv.TLS = &tls.Config{NextProtos: []string{"h2", "http/1.1"}} // offer both
	srv.StartTLS()
	t.Cleanup(srv.Close)
	t.Setenv("AWS_CA_BUNDLE", caBundle(t, srv))
	body, err := get(stallClient(t, srv.URL, testIdleTimeout))
	if err != nil || string(body) != "ok" {
		t.Fatalf("got %q, %v", body, err)
	}
	if p := proto.Load(); p != 1 {
		t.Fatalf("the request went over HTTP/%d", p)
	}
}

// (b) The same stall inside an answer the SDK decodes itself.
func TestStallBodyFailsDecodedAnswer(t *testing.T) {
	url := stallServer(t, func(w http.ResponseWriter, r *http.Request, done <-chan struct{}) {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusOK)
		io.WriteString(w, `<?xml version="1.0" encoding="UTF-8"?><ListBucketResult><Name>b</Name>`)
		w.(http.Flusher).Flush()
		block(r, done)
	})
	c := stallClient(t, url, testIdleTimeout)
	stalls(t, func() error {
		_, err := c.ListObjectsV2(context.Background(), &awss3.ListObjectsV2Input{Bucket: aws.String("b")})
		return err
	})
}

// (c) A body that trickles in as many flushed chunks, never quiet for
// long but taking several times the bound overall, arrives whole.
func TestTrickleBodySucceeds(t *testing.T) {
	const chunks, size = 60, 4 << 10 // 60 gaps of progressIdle/20: 3x the bound
	url := stallServer(t, func(w http.ResponseWriter, r *http.Request, done <-chan struct{}) {
		w.WriteHeader(http.StatusOK)
		for i := 0; i < chunks; i++ {
			if _, err := w.Write(bytes.Repeat([]byte{byte('a' + i%26)}, size)); err != nil {
				return
			}
			w.(http.Flusher).Flush()
			time.Sleep(progressGap)
		}
	})
	start := time.Now()
	body, err := get(stallClient(t, url, progressIdle))
	if err != nil {
		t.Fatalf("a steady transfer was cut off after %s: %v", time.Since(start), err)
	}
	if len(body) != chunks*size {
		t.Fatalf("got %d bytes, want %d", len(body), chunks*size)
	}
}

// (c) One HTTP chunk delivered in small fragments, each well inside the
// bound, read with a buffer larger than the chunk: net/http's chunked reader
// keeps filling that buffer until the chunk ends, so a single Read spans
// every fragment and lasts longer than the bound while bytes keep arriving
// (Astra round 1, P1). It must not be cut.
func TestOneSlowChunkInOneReadSucceeds(t *testing.T) {
	isolatedAWSEnv(t)
	const fragments, fragment = 60, 64 // 60 gaps of progressIdle/20: 3x the bound
	want := bytes.Repeat([]byte("z"), fragments*fragment)
	url := rawServer(t, func(c net.Conn) {
		fmt.Fprintf(c, "HTTP/1.1 200 OK\r\nTransfer-Encoding: chunked\r\nContent-Type: application/octet-stream\r\n\r\n%x\r\n", len(want))
		for i := 0; i < fragments; i++ {
			if _, err := c.Write(want[i*fragment : (i+1)*fragment]); err != nil {
				return
			}
			time.Sleep(progressGap)
		}
		io.WriteString(c, "\r\n0\r\n\r\n")
	})
	body, err := getObject(stallClient(t, url, progressIdle))
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	buf := make([]byte, 2*len(want))
	start := time.Now()
	n, err := body.Read(buf)
	took := time.Since(start)
	if err != nil && err != io.EOF {
		t.Fatalf("a chunk arriving steadily was cut off after %s: %v", took, err)
	}
	if took < progressIdle {
		t.Fatalf("the Read took %s, shorter than the bound: the test proves nothing", took)
	}
	rest, err := io.ReadAll(body)
	if err != nil {
		t.Fatal(err)
	}
	if got := append(buf[:n], rest...); !bytes.Equal(got, want) {
		t.Fatalf("got %d bytes, want %d", len(got), len(want))
	}
}

// rawServer answers each request on a connection with respond, writing the
// response bytes itself; it closes its listener and connections at cleanup.
func rawServer(t *testing.T, respond func(net.Conn)) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var conns []net.Conn
	t.Cleanup(func() {
		ln.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, c := range conns {
			c.Close()
		}
	})
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			conns = append(conns, c)
			mu.Unlock()
			go func() {
				defer c.Close()
				if _, err := http.ReadRequest(bufio.NewReader(c)); err != nil {
					return
				}
				respond(c)
			}()
		}
	}()
	return "http://" + ln.Addr().String()
}

// A caller that pauses between reads longer than the bound is not cut off:
// the bound times the store, not the reader.
func TestPausingReaderSucceeds(t *testing.T) {
	want := strings.Repeat("y", 4096)
	url := stallServer(t, func(w http.ResponseWriter, r *http.Request, done <-chan struct{}) {
		io.WriteString(w, want)
	})
	body, err := getObject(stallClient(t, url, testIdleTimeout))
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	head := make([]byte, 10)
	if _, err := io.ReadFull(body, head); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * testIdleTimeout)
	rest, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("a pausing reader was cut off: %v", err)
	}
	if string(head)+string(rest) != want {
		t.Fatal("the body changed")
	}
}
