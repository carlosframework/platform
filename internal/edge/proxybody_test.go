package edge

import (
	"bufio"
	"bytes"
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"

	"github.com/carlosframework/platform/internal/registry"
)

// trailingReadGate is a request body that holds any read after its
// Content-Length bytes have been delivered until open is closed. net/http's
// Transport makes exactly one such read: once it has written the declared
// bytes, it reads the body again to confirm EOF before it calls the write
// finished. Holding that read is the interleaving CI's load produced on
// #1032, made certain: the upstream answers, the edge writes the answer's
// head to the client, and only then does the transport look for EOF.
type trailingReadGate struct {
	io.ReadCloser
	left int64
	open <-chan struct{}
}

func (g *trailingReadGate) Read(p []byte) (int, error) {
	if g.left <= 0 {
		<-g.open
	}
	n, err := g.ReadCloser.Read(p)
	g.left -= int64(n)
	return n, err
}

// #1032: a POST through the edge whose upstream starts streaming its answer
// as soon as it has read the body. net/http's server closes an HTTP/1.1
// request body when the response head is written, and the edge's proxy
// transport may still be about to read that body once more to confirm EOF.
// That read failed ("invalid Read on closed Body"), the transport counted
// the request as not written and closed the upstream connection, and the
// client's stream ended after its first line. The edge's request body now
// answers EOF itself at its declared length (withDeclaredBodyEnd), so the
// confirming read never reaches the closed body and the stream arrives whole.
func TestEdgeStreamSurvivesTheTransportsEOFCheck(t *testing.T) {
	finish := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			t.Errorf("upstream read the body: %v", err)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		io.WriteString(w, "first\n")
		http.NewResponseController(w).Flush()
		select {
		case <-finish:
		case <-r.Context().Done():
			return
		}
		io.WriteString(w, "last\n")
	}))
	t.Cleanup(upstream.Close)
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: "app.example.com", Kind: "service", Addr: upstream.Listener.Addr().String(), Status: "ready", App: "web"}); err != nil {
		t.Fatal(err)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	open := make(chan struct{})
	wrote := make(chan error, 1)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(httptrace.WithClientTrace(r.Context(), &httptrace.ClientTrace{
			WroteRequest: func(info httptrace.WroteRequestInfo) {
				select {
				case wrote <- info.Err:
				default:
				}
			},
		}))
		// On a copy: the server still sees its own body, as in production.
		r.Body = &trailingReadGate{ReadCloser: r.Body, left: r.ContentLength, open: open}
		e.ServeHTTP(w, r)
	}))
	t.Cleanup(front.Close)
	release, end := sync.OnceFunc(func() { close(open) }), sync.OnceFunc(func() { close(finish) })
	t.Cleanup(func() { release(); end() })

	req, err := http.NewRequest(http.MethodPost, front.URL+"/reads", bytes.NewReader([]byte(`{"sql":"SELECT 1"}`)))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "app.example.com"
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Transport: &http.Transport{}}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	br := bufio.NewReader(res.Body)
	if line, err := br.ReadString('\n'); err != nil || line != "first\n" {
		t.Fatalf("first line %q: %v", line, err)
	}
	// The client has the answer's head: the edge's server has made its
	// choice about the request body. Now let the transport look for EOF.
	release()
	if err := <-wrote; err != nil {
		t.Fatalf("the edge's transport did not finish writing the request: %v", err)
	}
	end()
	rest, err := io.ReadAll(br)
	if err != nil || string(rest) != "last\n" {
		t.Fatalf("the stream after its first line: %q, %v", rest, err)
	}
}

// overlapReader serves data, holding its first read until release. It
// notes a read that starts while another is in progress.
type overlapReader struct {
	mu      sync.Mutex
	data    []byte
	active  atomic.Int32
	overlap atomic.Bool
	calls   atomic.Int32
	entered chan struct{}
	release chan struct{}
}

func (o *overlapReader) Read(p []byte) (int, error) {
	if o.active.Add(1) > 1 {
		o.overlap.Store(true)
	}
	defer o.active.Add(-1)
	if o.calls.Add(1) == 1 {
		close(o.entered)
		<-o.release
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.data) == 0 {
		return 0, io.EOF
	}
	n := copy(p, o.data)
	o.data = o.data[n:]
	return n, nil
}

func (o *overlapReader) Close() error { return nil }

// An early answer's cleanup (finishEarlyAnswer) reads the request body while
// the transport's read of it is still pending. net/http's body serialises
// the two; declaredBody must too, and count what both read (Astra #1032 r1,
// P1). Run with -race: an unserialised wrapper races on left.
func TestDeclaredBodySerialisesOverlappingReads(t *testing.T) {
	inner := &overlapReader{data: []byte("abcdef"), entered: make(chan struct{}), release: make(chan struct{})}
	b := &declaredBody{ReadCloser: inner, left: 6}
	type result struct {
		n   int
		err error
	}
	first, second := make(chan result, 1), make(chan result, 1)
	go func() {
		n, err := b.Read(make([]byte, 4))
		first <- result{n, err}
	}()
	<-inner.entered
	go func() {
		n, err := b.Read(make([]byte, 16))
		second <- result{n, err}
	}()
	close(inner.release)
	a, c := <-first, <-second
	if inner.overlap.Load() {
		t.Fatal("two reads reached the request body at once")
	}
	if a.n+c.n != 6 || a.err != nil || c.err != io.EOF {
		t.Fatalf("first %d %v, second %d %v: want 6 bytes in all, the second ending at EOF", a.n, a.err, c.n, c.err)
	}
	if n, err := b.Read(make([]byte, 1)); n != 0 || err != io.EOF || b.left != 0 {
		t.Fatalf("after the declared bytes: %d %v, left %d", n, err, b.left)
	}
}

// h2Edge is an edge behind an HTTP/2 front for app.example.com, whose
// upstream reads the body, answers "ok" and flushes it, then, when hold is
// not nil, ends its answer with "done" once hold is closed. wrote says, for
// each proxied request, how the edge's transport ended its write of the
// request body and which X-Check trailer the edge's server had by then.
func h2Edge(t *testing.T, hold <-chan struct{}) (front *httptest.Server, wrote <-chan h2Wrote) {
	t.Helper()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.ReadAll(r.Body)
		io.WriteString(w, "ok\n")
		if hold == nil {
			return
		}
		http.NewResponseController(w).Flush()
		select {
		case <-hold:
			io.WriteString(w, "done\n")
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(upstream.Close)
	reg := openReg(t)
	if err := reg.Upsert(registry.Route{Host: "app.example.com", Kind: "service", Addr: upstream.Listener.Addr().String(), Status: "ready", App: "web"}); err != nil {
		t.Fatal(err)
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	ch := make(chan h2Wrote, 1)
	front = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		in := r
		r = r.WithContext(httptrace.WithClientTrace(r.Context(), &httptrace.ClientTrace{
			WroteRequest: func(info httptrace.WroteRequestInfo) {
				ch <- h2Wrote{err: info.Err, trailer: in.Trailer.Get("X-Check")}
			},
		}))
		e.ServeHTTP(w, r)
	}))
	front.EnableHTTP2 = true
	front.StartTLS()
	t.Cleanup(front.Close)
	return front, ch
}

type h2Wrote struct {
	err     error
	trailer string
}

// On HTTP/2 the declared bytes arriving do not end the request body: the
// stream's end, its trailers or its error come on a later read. The edge
// leaves an HTTP/2 body as it is, so each still reaches whoever reads the
// body, here the proxy's transport (Astra #1032 r1, P2).
// h2Post opens an HTTP/2 connection to front and sends the headers of a
// POST to app.example.com declaring a 5-byte body. The caller writes the
// DATA frames itself, so it decides when, and whether, the stream ends.
func h2Post(t *testing.T, front *httptest.Server) *http2.Framer {
	t.Helper()
	cfg := front.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	cfg.NextProtos = []string{"h2"}
	conn, err := tls.Dial("tcp", front.Listener.Addr().String(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if _, err := io.WriteString(conn, http2.ClientPreface); err != nil {
		t.Fatal(err)
	}
	fr := http2.NewFramer(conn, conn)
	if err := fr.WriteSettings(); err != nil {
		t.Fatal(err)
	}
	var block bytes.Buffer
	enc := hpack.NewEncoder(&block)
	for _, f := range [][2]string{{":method", "POST"}, {":scheme", "https"}, {":authority", "app.example.com"}, {":path", "/reads"}, {"content-length", "5"}} {
		enc.WriteField(hpack.HeaderField{Name: f[0], Value: f[1]})
	}
	if err := fr.WriteHeaders(http2.HeadersFrameParam{StreamID: 1, BlockFragment: block.Bytes(), EndHeaders: true}); err != nil {
		t.Fatal(err)
	}
	return fr
}

// h2ReadUntil reads frames until stream 1's DATA so far contains want.
func h2ReadUntil(t *testing.T, fr *http2.Framer, want string) {
	t.Helper()
	var got []byte
	for !bytes.Contains(got, []byte(want)) {
		f, err := fr.ReadFrame()
		if err != nil {
			t.Fatalf("waiting for %q (have %q): %v", want, got, err)
		}
		if d, ok := f.(*http2.DataFrame); ok && d.StreamID == 1 {
			got = append(got, d.Data()...)
		}
	}
}

func TestEdgeLeavesAnHTTP2BodyToItsStream(t *testing.T) {
	t.Run("trailers", func(t *testing.T) {
		front, wrote := h2Edge(t, nil)
		req, err := http.NewRequest(http.MethodPost, front.URL+"/reads", strings.NewReader("hello"))
		if err != nil {
			t.Fatal(err)
		}
		req.Host = "app.example.com"
		req.ContentLength = 5
		req.Trailer = http.Header{"X-Check": {"yes"}}
		res, err := front.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if b, err := io.ReadAll(res.Body); err != nil || res.ProtoMajor != 2 || string(b) != "ok\n" {
			t.Fatalf("HTTP/%d answer %q: %v", res.ProtoMajor, b, err)
		}
		if got := <-wrote; got.err != nil || got.trailer != "yes" {
			t.Fatalf("write ended %v with trailer %q, want nil and yes", got.err, got.trailer)
		}
	})

	t.Run("a stream that ends after its answer starts", func(t *testing.T) {
		hold := make(chan struct{})
		release := sync.OnceFunc(func() { close(hold) })
		t.Cleanup(release)
		front, wrote := h2Edge(t, hold)
		fr := h2Post(t, front)
		if err := fr.WriteData(1, false, []byte("hello")); err != nil {
			t.Fatal(err)
		}
		// The upstream has the declared bytes and has started its answer;
		// the stream is still open, so the body has not ended.
		h2ReadUntil(t, fr, "ok\n")
		select {
		case got := <-wrote:
			t.Fatalf("the transport finished the body (%v) before its stream ended", got.err)
		default:
		}
		if err := fr.WriteData(1, true, nil); err != nil {
			t.Fatal(err)
		}
		if got := <-wrote; got.err != nil {
			t.Fatalf("write ended %v after the stream ended", got.err)
		}
		release()
		h2ReadUntil(t, fr, "done\n")
	})

	t.Run("more DATA than declared", func(t *testing.T) {
		hold := make(chan struct{})
		t.Cleanup(sync.OnceFunc(func() { close(hold) }))
		front, wrote := h2Edge(t, hold)
		fr := h2Post(t, front)
		if err := fr.WriteData(1, false, []byte("hello")); err != nil {
			t.Fatal(err)
		}
		h2ReadUntil(t, fr, "ok\n")
		// The transport has sent the declared bytes and is waiting for the
		// stream's end; what comes is one byte too many.
		if err := fr.WriteData(1, true, []byte("!")); err != nil {
			t.Fatal(err)
		}
		if got := <-wrote; got.err == nil {
			t.Fatal("the transport took a body with more DATA than declared as whole")
		}
	})
}
