package tunnelclient

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/http2"
)

// h2Pair serves handler with ServeWith on one end of an in-memory pipe and
// returns an HTTP/2 client conn on the other: the box half of the tunnel
// with nothing between the test and Mark but x/net.
//
//lint:ignore SA1019 drives the x/net ClientConn the hub uses in production (internal/edge/tunnel.go)
func h2Pair(t *testing.T, handler http.Handler) *http2.ClientConn {
	t.Helper()
	box, hub := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		ServeWith(box, handler, DefaultLimits)
	}()
	//lint:ignore SA1019 drives the x/net ClientConn the hub uses in production (internal/edge/tunnel.go)
	cc, err := (&http2.Transport{}).NewClientConn(hub)
	if err != nil {
		t.Fatalf("h2 client: %v", err)
	}
	t.Cleanup(func() {
		cc.Close()
		hub.Close()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("ServeWith did not return after the client hung up")
		}
	})
	return cc
}

const switching = "HTTP/1.1 101 Switching Protocols\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n\r\n"

func TestShimRebuildsTheUpgrade(t *testing.T) {
	type seen struct {
		conn, upgrade, marker, key string
		hasMarker                  bool
		contentLength              int64
		noBody                     bool
		fromTunnel                 bool
	}
	got := make(chan seen, 1)
	handlerDone := make(chan struct{})
	h := Mark(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(handlerDone)
		// Not read: before the shim, the body is the live stream and a
		// read would block; the shim must have swapped it for NoBody.
		_, has := r.Header[UpgradeHeader]
		got <- seen{
			conn: r.Header.Get("Connection"), upgrade: r.Header.Get("Upgrade"),
			hasMarker: has, key: r.Header.Get("Sec-WebSocket-Key"),
			contentLength: r.ContentLength, noBody: r.Body == http.NoBody,
			fromTunnel: FromTunnel(r.Context()),
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Errorf("the shim's writer is not a Hijacker on an upgrade")
			return
		}
		conn, brw, err := hj.Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		defer conn.Close()
		brw.WriteString(switching)
		if err := brw.Flush(); err != nil {
			t.Errorf("flush 101: %v", err)
			return
		}
		io.Copy(conn, conn) // echo until the hub ends its side
	}))
	cc := h2Pair(t, h)

	pr, pw := io.Pipe()
	defer pw.Close()
	req, _ := http.NewRequest("GET", "https://shop.example.com/cable", pr)
	req.Header.Set(UpgradeHeader, "websocket")
	req.Header.Set("Sec-WebSocket-Key", "dGhlIHNhbXBsZSBub25jZQ==")
	resp, err := cc.RoundTrip(req)
	if err != nil {
		t.Fatalf("round trip: %v", err)
	}
	defer resp.Body.Close()
	s := <-got
	if s.conn != "Upgrade" || s.upgrade != "websocket" || s.hasMarker ||
		s.contentLength != 0 || !s.noBody || s.key != "dGhlIHNhbXBsZSBub25jZQ==" || !s.fromTunnel {
		t.Fatalf("handler saw %+v", s)
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get(UpgradedHeader) != "1" {
		t.Fatalf("hub saw %d with %s=%q, want 200 with 1", resp.StatusCode, UpgradedHeader, resp.Header.Get(UpgradedHeader))
	}
	in := make([]byte, len(switching))
	if _, err := io.ReadFull(resp.Body, in); err != nil || string(in) != switching {
		t.Fatalf("in-band 101 = %q, %v", in, err)
	}
	if _, err := pw.Write([]byte("ping")); err != nil {
		t.Fatalf("write ping: %v", err)
	}
	echo := make([]byte, 4)
	if _, err := io.ReadFull(resp.Body, echo); err != nil || string(echo) != "ping" {
		t.Fatalf("echo = %q, %v", echo, err)
	}
	pw.Close() // the hub's half-close: the box reads EOF and its handler returns
	select {
	case <-handlerDone:
	case <-time.After(5 * time.Second):
		t.Fatal("the box's handler did not return after the hub closed its side")
	}
	if rest, err := io.ReadAll(resp.Body); err != nil || len(rest) != 0 {
		t.Fatalf("after the handler returned: %q, %v; want a clean end of stream", rest, err)
	}
}

// plainFixture is the handler for the plain-request tests: it reports what
// it saw and answers a 302 with a body, setting the upgraded marker when
// asked to.
func plainFixture(t *testing.T, setMarker bool, saw chan<- *http.Request, body chan<- []byte) http.Handler {
	return Mark(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := w.(http.Hijacker); ok {
			t.Errorf("a plain request's writer offers Hijack")
		}
		b, _ := io.ReadAll(r.Body)
		saw <- r
		body <- b
		w.Header().Set("Location", "/elsewhere")
		w.Header().Set("X-App", "kept")
		if setMarker {
			w.Header().Set(UpgradedHeader, "1")
		}
		w.WriteHeader(http.StatusFound)
		io.WriteString(w, "moved")
	}))
}

func TestShimPassesPlainRequestsThrough(t *testing.T) {
	saw, body := make(chan *http.Request, 1), make(chan []byte, 1)
	cc := h2Pair(t, plainFixture(t, false, saw, body))
	payload := bytes.Repeat([]byte("0123456789abcdef"), 256) // 4 KiB
	req, _ := http.NewRequest("POST", "https://shop.example.com/orders/7?x=1", bytes.NewReader(payload))
	req.Header.Set("X-Thing", "a")
	req.Header.Add("X-Thing", "b")
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := cc.RoundTrip(req)
	if err != nil {
		t.Fatalf("round trip: %v", err)
	}
	defer resp.Body.Close()
	r, b := <-saw, <-body
	if r.Method != "POST" || r.URL.RequestURI() != "/orders/7?x=1" || r.Host != "shop.example.com" ||
		strings.Join(r.Header.Values("X-Thing"), ",") != "a,b" ||
		r.Header.Get("Content-Type") != "application/octet-stream" ||
		r.Header.Get("Connection") != "" || r.Header.Get("Upgrade") != "" ||
		r.ContentLength != int64(len(payload)) || !bytes.Equal(b, payload) {
		t.Fatalf("handler saw %s %s host %q headers %v, %d-byte body (want the request as sent)",
			r.Method, r.URL.RequestURI(), r.Host, r.Header, len(b))
	}
	got, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != "/elsewhere" ||
		resp.Header.Get("X-App") != "kept" || string(got) != "moved" {
		t.Fatalf("hub saw %d %v %q", resp.StatusCode, resp.Header, got)
	}
}

func TestShimStripsAnAppSetUpgradedMarker(t *testing.T) {
	saw, body := make(chan *http.Request, 1), make(chan []byte, 1)
	cc := h2Pair(t, plainFixture(t, true, saw, body))
	req, _ := http.NewRequest("GET", "https://shop.example.com/", nil)
	resp, err := cc.RoundTrip(req)
	if err != nil {
		t.Fatalf("round trip: %v", err)
	}
	defer resp.Body.Close()
	<-saw
	<-body
	got, _ := io.ReadAll(resp.Body)
	if _, ok := resp.Header[UpgradedHeader]; ok {
		t.Fatalf("an app-set %s reached the hub: %v", UpgradedHeader, resp.Header)
	}
	// The rest of the response is untouched (the fixture can answer).
	if resp.StatusCode != http.StatusFound || resp.Header.Get("X-App") != "kept" || string(got) != "moved" {
		t.Fatalf("hub saw %d %v %q", resp.StatusCode, resp.Header, got)
	}
}

// The marker is stripped however the response's header goes out: an
// implicit 200 on the first Write, a Flush before any Write, and the
// implicit 200 x/net sends when the handler returns having written nothing.
func TestShimStripsTheMarkerOnImplicitHeaders(t *testing.T) {
	for _, name := range []string{"write", "flush", "return"} {
		t.Run(name, func(t *testing.T) {
			want := "hello"
			if name == "return" {
				want = ""
			}
			cc := h2Pair(t, Mark(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set(UpgradedHeader, "1")
				w.Header().Set("X-App", "kept")
				switch name {
				case "flush":
					w.(http.Flusher).Flush()
				case "return":
					return
				}
				io.WriteString(w, "hello")
			})))
			req, _ := http.NewRequest("GET", "https://shop.example.com/", nil)
			resp, err := cc.RoundTrip(req)
			if err != nil {
				t.Fatalf("round trip: %v", err)
			}
			defer resp.Body.Close()
			got, _ := io.ReadAll(resp.Body)
			if _, ok := resp.Header[UpgradedHeader]; ok || resp.StatusCode != http.StatusOK ||
				resp.Header.Get("X-App") != "kept" || string(got) != want {
				t.Fatalf("hub saw %d %v %q", resp.StatusCode, resp.Header, got)
			}
		})
	}
}

// An upgrade the box answers without hijacking (the gate's 302, a 404, a
// 502) is an ordinary response, and it too loses an app-set marker.
func TestShimStripsTheMarkerOnAnUnhijackedUpgrade(t *testing.T) {
	for _, tc := range []struct {
		name       string
		write      bool
		wantStatus int
		wantBody   string
	}{
		{"404", true, http.StatusNotFound, "no such page"},
		{"returns without writing", false, http.StatusOK, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cc := h2Pair(t, Mark(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set(UpgradedHeader, "1")
				w.Header().Set("X-App", "kept")
				if tc.write {
					w.WriteHeader(http.StatusNotFound)
					io.WriteString(w, "no such page")
				}
			})))
			pr, pw := io.Pipe()
			defer pw.Close()
			req, _ := http.NewRequest("GET", "https://shop.example.com/cable", pr)
			req.Header.Set(UpgradeHeader, "websocket")
			resp, err := cc.RoundTrip(req)
			if err != nil {
				t.Fatalf("round trip: %v", err)
			}
			defer resp.Body.Close()
			got, _ := io.ReadAll(resp.Body)
			if _, ok := resp.Header[UpgradedHeader]; ok || resp.StatusCode != tc.wantStatus ||
				resp.Header.Get("X-App") != "kept" || string(got) != tc.wantBody {
				t.Fatalf("hub saw %d %v %q", resp.StatusCode, resp.Header, got)
			}
		})
	}
}

func TestShimRefusesABadToken(t *testing.T) {
	for _, tc := range []struct {
		name    string
		tokens  []string
		reaches bool
	}{
		{"space", []string{"web socket"}, false},
		{"65 bytes", []string{strings.Repeat("a", MaxUpgradeTokenLen+1)}, false},
		{"empty", []string{""}, false},
		{"two marker lines", []string{"websocket", "websocket"}, false},
		{"64 bytes (control)", []string{strings.Repeat("a", MaxUpgradeTokenLen)}, true},
		{"websocket (control)", []string{"websocket"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var ran bool
			var mu sync.Mutex
			cc := h2Pair(t, Mark(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				ran = true
				mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
			})))
			req, _ := http.NewRequest("GET", "https://shop.example.com/cable", nil)
			req.Header[UpgradeHeader] = tc.tokens
			resp, err := cc.RoundTrip(req)
			if err != nil {
				t.Fatalf("round trip: %v", err)
			}
			resp.Body.Close()
			mu.Lock()
			defer mu.Unlock()
			if tc.reaches {
				if !ran || resp.StatusCode != http.StatusNoContent {
					t.Fatalf("tokens %q: status %d, handler ran %v; want it to reach the handler", tc.tokens, resp.StatusCode, ran)
				}
				return
			}
			if ran || resp.StatusCode != http.StatusBadRequest {
				t.Fatalf("tokens %q: status %d, handler ran %v; want 400 and no handler", tc.tokens, resp.StatusCode, ran)
			}
		})
	}
}

func TestValidUpgradeToken(t *testing.T) {
	for tok, want := range map[string]bool{
		"websocket": true, "h2c": true, "a!#$%&'*+-.^_`|~9": true,
		strings.Repeat("x", 64): true, strings.Repeat("x", 65): false,
		"": false, "web socket": false, "web/socket": false, "a\x00": false, "caf\xc3\xa9": false, "a\tb": false,
	} {
		if got := ValidUpgradeToken(tok); got != want {
			t.Errorf("ValidUpgradeToken(%q) = %v, want %v", tok, got, want)
		}
	}
}

func TestRegistrationCarriesTheCapability(t *testing.T) {
	caps := make(chan []string, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		caps <- r.Header.Values(CapsHeader)
		conn, bufrw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		defer conn.Close()
		fmt.Fprintf(bufrw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: carlos-tunnel/1\r\nConnection: Upgrade\r\n\r\n")
		bufrw.Flush()
	}))
	defer srv.Close()
	conn, err := Dial(context.Background(), srv.URL, "box-1", "sekrit")
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	conn.Close()
	if got := <-caps; len(got) != 1 || got[0] != "upgrade/1" {
		t.Fatalf("%s on /register = %q, want [upgrade/1]", CapsHeader, got)
	}
}

// advertised is what a box's h2 server tells the hub first: its SETTINGS
// and the connection-level window raise that follows.
type advertised struct {
	maxStreams, streamWindow uint32
	connIncrement            uint32
}

// readAdvertised plays the client side of a fresh h2 connection on rw: it
// writes the client preface, reads the server's first two frames, and only
// then sends an empty SETTINGS. The order is deliberate. x/net queues its
// SETTINGS and the connection WINDOW_UPDATE before it reads the preface
// (http2/server.go:780-802), but the WINDOW_UPDATE is written only once the
// serve loop runs, and a pending SETTINGS ACK jumps the write queue
// (scheduleFrameWrite checks needToSendSettingsAck before popping the
// scheduler). A client that sent its SETTINGS with the preface could see
// the ACK between the two; one that sends it after reading them cannot.
// (x/net allows 2 s for the first SETTINGS; we send it at once.) It returns
// an error rather than failing the test so the fake hub's handler
// goroutine can call it.
func readAdvertised(rw io.ReadWriter) (advertised, error) {
	read := make(chan struct{})
	defer close(read)
	// From a goroutine: on a net.Pipe each write blocks until the server
	// reads it. It ends when the test closes its end.
	go func() {
		io.WriteString(rw, http2.ClientPreface)
		<-read
		http2.NewFramer(rw, nil).WriteSettings()
	}()
	fr := http2.NewFramer(nil, rw)
	var a advertised
	f, err := fr.ReadFrame()
	if err != nil {
		return a, fmt.Errorf("first frame: %v", err)
	}
	sf, ok := f.(*http2.SettingsFrame)
	if !ok || sf.IsAck() {
		return a, fmt.Errorf("first frame = %v, want the server's SETTINGS", f)
	}
	var ok1, ok2 bool
	a.maxStreams, ok1 = sf.Value(http2.SettingMaxConcurrentStreams)
	a.streamWindow, ok2 = sf.Value(http2.SettingInitialWindowSize)
	if !ok1 || !ok2 {
		return a, fmt.Errorf("SETTINGS lacks MAX_CONCURRENT_STREAMS (%v) or INITIAL_WINDOW_SIZE (%v)", ok1, ok2)
	}
	if f, err = fr.ReadFrame(); err != nil {
		return a, fmt.Errorf("second frame: %v", err)
	}
	wu, ok := f.(*http2.WindowUpdateFrame)
	if !ok || wu.StreamID != 0 {
		return a, fmt.Errorf("second frame = %v, want a connection-level WINDOW_UPDATE", f)
	}
	a.connIncrement = wu.Increment
	return a, nil
}

func wantAdvertised(l Limits) advertised {
	return advertised{l.MaxStreams, uint32(l.StreamWindow), uint32(l.ConnWindow - 65535)}
}

var smallLimits = Limits{MaxStreams: 8, StreamWindow: 64 << 10, ConnWindow: 768 << 10}

func TestServerAdvertisesTheLimits(t *testing.T) {
	if want := (Limits{MaxStreams: 250, StreamWindow: 1 << 20, ConnWindow: 160 << 20}); DefaultLimits != want {
		t.Fatalf("DefaultLimits = %+v, want %+v", DefaultLimits, want)
	}
	for _, tc := range []struct {
		name  string
		serve func(net.Conn)
		want  advertised
	}{
		{"Serve", func(c net.Conn) { Serve(c, http.NotFoundHandler()) }, advertised{250, 1 << 20, 160<<20 - 65535}},
		{"ServeWith defaults", func(c net.Conn) { ServeWith(c, http.NotFoundHandler(), DefaultLimits) }, wantAdvertised(DefaultLimits)},
		{"ServeWith small", func(c net.Conn) { ServeWith(c, http.NotFoundHandler(), smallLimits) }, advertised{8, 64 << 10, 768<<10 - 65535}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			box, hub := net.Pipe()
			done := make(chan struct{})
			go func() { defer close(done); tc.serve(box) }()
			got, err := readAdvertised(hub)
			hub.Close()
			<-done
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("advertised %+v, want %+v", got, tc.want)
			}
		})
	}
}

// TestLoopAppliesConfigLimits drives the real Loop against a fake hub that
// reads the box's first frames: Config.Limits reaches the server, and a
// Config without it gets DefaultLimits.
func TestLoopAppliesConfigLimits(t *testing.T) {
	for _, tc := range []struct {
		name   string
		limits *Limits
		want   advertised
	}{
		{"configured", &smallLimits, advertised{8, 64 << 10, 768<<10 - 65535}},
		{"default (control)", nil, advertised{250, 1 << 20, 160<<20 - 65535}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			type result struct {
				a   advertised
				err error
			}
			got := make(chan result, 1)
			release := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, bufrw, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Errorf("hijack: %v", err)
					return
				}
				defer conn.Close()
				fmt.Fprintf(bufrw, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: carlos-tunnel/1\r\nConnection: Upgrade\r\n\r\n")
				bufrw.Flush()
				a, err := readAdvertised(struct {
					io.Reader
					io.Writer
				}{bufrw, conn})
				// Only the first registration reports, and the fake hub
				// holds its end open: a hub that hung up would send Loop
				// round again and the test would be measuring a redial.
				select {
				case got <- result{a, err}:
				default:
				}
				<-release
			}))
			defer srv.Close()
			defer close(release) // LIFO: release the handler, then close the server
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() {
				defer close(done)
				Loop(ctx, Config{URL: srv.URL, Name: "box-1", Token: "sekrit", Handler: http.NotFoundHandler(),
					Limits: tc.limits, Logf: func(string, ...any) {}})
			}()
			var res result
			select {
			case res = <-got:
			case <-time.After(10 * time.Second):
				t.Fatal("the fake hub never read the box's settings")
			}
			cancel()
			<-done
			if res.err != nil {
				t.Fatal(res.err)
			}
			if res.a != tc.want {
				t.Fatalf("advertised %+v, want %+v", res.a, tc.want)
			}
		})
	}
}

// The reverse proxy waits for only one direction of its splice before its
// handler returns; the other copy goroutine can still be inside a Write.
// The shim must hold ServeHTTP open until that Write ends (x/net panics on,
// or recycles the state of, a writer used after its handler returned), and
// every Write after that must fail with net.ErrClosed.
//
// Deterministic: the hub never reads until the end, so a Write larger than
// its 4 MiB stream window (x/net's transport default) cannot finish. The
// conn's hooks say when the writer is inside the guarded section and when
// finish reaches the fence; the hub then waits for whichever comes first,
// the fence or ServeHTTP returning, and only one of them can come while the
// write is blocked.
func TestShimHoldsTheStreamWhileAWriteIsBlocked(t *testing.T) {
	const big = 5 << 20
	entered := make(chan struct{})
	fencing := make(chan struct{})
	served := make(chan struct{})
	writeDone := make(chan error, 1)
	lateWrite := make(chan error, 1)
	shim := Mark(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		uc := conn.(*upgradedConn)
		var once sync.Once
		uc.hookWrite = func() { once.Do(func() { close(entered) }) }
		uc.hookFence = func() { close(fencing) }
		go func() {
			n, err := conn.Write(make([]byte, big))
			if err == nil && n != big {
				err = fmt.Errorf("short write: %d of %d", n, big)
			}
			writeDone <- err
			<-served
			_, err = conn.Write([]byte("late"))
			lateWrite <- err
		}()
		<-entered // the writer holds the stream: return under it
	}))
	cc := h2Pair(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(served)
		shim.ServeHTTP(w, r)
	}))
	pr, pw := io.Pipe()
	defer pw.Close()
	req, _ := http.NewRequest("GET", "https://shop.example.com/cable", pr)
	req.Header.Set(UpgradeHeader, "websocket")
	resp, err := cc.RoundTrip(req)
	if err != nil {
		t.Fatalf("round trip: %v", err)
	}
	defer resp.Body.Close()
	select {
	case <-served:
		t.Fatal("ServeHTTP returned while a Write was blocked in the stream's writer")
	case <-fencing:
	case <-time.After(10 * time.Second):
		t.Fatal("the handler never returned to the fence")
	}
	select {
	case err := <-writeDone:
		t.Fatalf("the %d-byte write ended (%v) with the hub not reading", big, err)
	default:
	}
	go io.Copy(io.Discard, resp.Body) // open the window: the write can end
	select {
	case <-served:
	case <-time.After(10 * time.Second):
		t.Fatal("ServeHTTP did not return once the blocked write could end")
	}
	if err := <-writeDone; err != nil {
		t.Fatalf("the blocked write: %v, want it complete", err)
	}
	if err := <-lateWrite; !errors.Is(err, net.ErrClosed) {
		t.Fatalf("a write after ServeHTTP returned: %v, want net.ErrClosed", err)
	}
}

// A flush on a plain tunneled request reports the stream's error, as the
// x/net writer does (http.ResponseController prefers FlushError): the shim
// must not turn it into nil. Deterministic: the handler flushes only after
// the hub's reset has cancelled its context.
func TestShimFlushReportsTheStreamError(t *testing.T) {
	for _, reset := range []bool{false, true} {
		name := "live stream (control)"
		if reset {
			name = "reset stream"
		}
		t.Run(name, func(t *testing.T) {
			entered := make(chan struct{})
			flushErr := make(chan error, 1)
			cc := h2Pair(t, Mark(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if reset {
					close(entered)
					<-r.Context().Done()
				}
				io.WriteString(w, "hello")
				flushErr <- http.NewResponseController(w).Flush()
			})))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			req, _ := http.NewRequestWithContext(ctx, "GET", "https://shop.example.com/", nil)
			rt := make(chan error, 1)
			go func() {
				resp, err := cc.RoundTrip(req)
				if err == nil {
					io.ReadAll(resp.Body)
					resp.Body.Close()
				}
				rt <- err
			}()
			if reset {
				<-entered
				cancel() // RST_STREAM(CANCEL): x/net closes the stream, then the handler's context
			}
			err := <-flushErr
			<-rt
			if reset && err == nil {
				t.Fatal("a flush on a reset stream returned nil, want the stream's error")
			}
			if !reset && err != nil {
				t.Fatalf("a flush on a live stream: %v", err)
			}
		})
	}
}
