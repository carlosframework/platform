package edge

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/net/http2"
	"golang.org/x/net/http2/hpack"

	"github.com/carlosframework/platform/internal/tunnelclient"
)

// framerBox is a box at the HTTP/2 frame level: it counts every HEADERS
// frame that reaches it, so a test can tell exactly whether a request was
// written to the tunnel stream (R22's "reached the box" boundary).
type framerBox struct {
	headers atomic.Int32
	box     net.Conn
	tc      *tunnelConn
	done    chan struct{}
}

// Box behaviours for replicaFramerBox.
const (
	framerGoAway       = "goaway"         // refuse every stream with GOAWAY(0), keep the wire open
	framerDieOnHeaders = "die-on-headers" // close the wire when a HEADERS frame arrives
	framerHangUp       = "hang-up"        // close the wire once the handshake is done
	framerDiesOnPick   = "dies-on-pick"   // like hang-up, but only once the hub has picked the copy
	// R26: the box answers a stream's HEADERS with
	framerRefusesData   = "refuses-data"
	framerResetData     = "reset-data"
	framerRefuses       = "refuses"        // RST_STREAM REFUSED_STREAM
	framerResetInternal = "reset-internal" // RST_STREAM INTERNAL_ERROR
	framerGoAwayBelow   = "goaway-below"   // a graceful GOAWAY whose last stream is below it
	framerGoAwayError   = "goaway-error"   // a GOAWAY with an error code, last stream below it
	// the first stream with a 200, a later one with a GOAWAY with an error
	// code whose last stream is below it
	framerGoAwayErrorLater = "goaway-error-later"
)

// replicaFramerBox replaces box's channel on hub with a framerBox and points
// the prober's job for it at the new connection, keeping its sample healthy.
func replicaFramerBox(t *testing.T, hub *TunnelHub, p *replicaProber, host, box, mode string) *framerBox {
	t.Helper()
	channel := "pi/" + box
	hub.CloseChannel(channel)
	a, b := net.Pipe()
	fb := &framerBox{box: b, done: make(chan struct{})}
	settled := make(chan struct{})
	var once sync.Once
	go func() {
		defer close(fb.done)
		preface := make([]byte, len(http2.ClientPreface))
		if _, err := io.ReadFull(b, preface); err != nil {
			return
		}
		fr := http2.NewFramer(b, b)
		// The hub reads only once NewClientConn has flushed, so the box
		// writes from its own goroutine and keeps reading; one goroutine,
		// in order, so its SETTINGS is always its first frame.
		writes := make(chan func() error, 16)
		defer close(writes)
		go func() {
			for f := range writes {
				_ = f()
			}
		}()
		write := func(f func() error) { writes <- f }
		write(func() error { return fr.WriteSettings() })
		reset := false
		for {
			f, err := fr.ReadFrame()
			if err != nil {
				return
			}
			switch f := f.(type) {
			case *http2.SettingsFrame:
				if f.IsAck() {
					once.Do(func() { close(settled) })
					continue
				}
				write(func() error { return fr.WriteSettingsAck() })
				if mode == framerGoAway {
					write(func() error { return fr.WriteGoAway(0, http2.ErrCodeNo, nil) })
				}
			case *http2.DataFrame:
				if !reset && (mode == framerRefusesData || mode == framerResetData) {
					reset = true
					id, code := f.StreamID, http2.ErrCodeRefusedStream
					if mode == framerResetData {
						code = http2.ErrCodeInternal
					}
					write(func() error { return fr.WriteRSTStream(id, code) })
				}
			case *http2.HeadersFrame:
				fb.headers.Add(1)
				id := f.StreamID
				below := uint32(0) // the last stream the box saw before this one
				if id > 2 {
					below = id - 2
				}
				switch mode {
				case framerDieOnHeaders:
					b.Close()
					return
				case framerRefuses:
					write(func() error { return fr.WriteRSTStream(id, http2.ErrCodeRefusedStream) })
				case framerResetInternal:
					write(func() error { return fr.WriteRSTStream(id, http2.ErrCodeInternal) })
				case framerGoAwayBelow:
					write(func() error { return fr.WriteGoAway(below, http2.ErrCodeNo, nil) })
				case framerGoAwayError:
					write(func() error { return fr.WriteGoAway(below, http2.ErrCodeProtocol, nil) })
				case framerGoAwayErrorLater:
					if id == 1 {
						var block bytes.Buffer
						hpack.NewEncoder(&block).WriteField(hpack.HeaderField{Name: ":status", Value: "200"})
						write(func() error {
							return fr.WriteHeaders(http2.HeadersFrameParam{StreamID: id, BlockFragment: block.Bytes(), EndStream: true, EndHeaders: true})
						})
					} else {
						write(func() error { return fr.WriteGoAway(below, http2.ErrCodeProtocol, nil) })
					}
				}
			}
		}
	}()
	wire := &tunnelWire{Conn: a, closed: make(chan struct{})}
	//lint:ignore SA1019 drives the x/net ClientConn the hub uses in production (internal/edge/tunnel.go)
	cc, err := (&http2.Transport{}).NewClientConn(wire)
	if err != nil {
		t.Fatal(err)
	}
	hub.mu.Lock()
	hub.nextGeneration++
	fb.tc = &tunnelConn{raw: wire, cc: cc, closed: wire.closed, generation: hub.nextGeneration, caps: tunnelclient.CapUpgrade}
	hub.conns[channel] = fb.tc
	hub.mu.Unlock()
	p.mu.Lock()
	p.jobs[replicaSlot{host, box}].conn = fb.tc
	p.mu.Unlock()
	t.Cleanup(func() {
		cc.Close()
		b.Close()
		<-fb.done
	})
	select {
	case <-settled:
	case <-time.After(5 * time.Second):
		t.Fatal("framer box handshake did not finish")
	}
	switch mode {
	case framerGoAway:
		replicaAwait(t, "the hub's connection to take the GOAWAY", func() bool { return cc.State().Closing })
	case framerHangUp:
		fb.hangUp(t)
	}
	return fb
}

// hangUp closes the box's end of the wire and waits for the hub's reader to
// see it end (the closed notice). Nothing unregisters the channel: no ping
// loop runs in these fixtures, as in the ~0.8 s before a real one notices.
func (fb *framerBox) hangUp(t *testing.T) {
	fb.box.Close()
	replicaAwait(t, "the hub to see the wire end", func() bool {
		select {
		case <-fb.tc.closed:
			return true
		default:
			return false
		}
	})
}

// TestReplicaNeverReachedBoundary pins R22's boundary against the real
// x/net ClientConn, from both sides of the HEADERS write, with a box that
// counts the HEADERS frames it receives:
//   - a stream the connection refuses before writing it (GOAWAY received,
//     wire still open) never reaches the box, and is classified so;
//   - a wire whose end the hub has seen is never written to;
//   - a request whose HEADERS reached the box, after which the box died
//     before answering, is classified as possibly reached.
//
// A toolchain or x/net change that moved the WroteHeaders trace or the
// abort path's wait fails one side of this.
func TestReplicaNeverReachedBoundary(t *testing.T) {
	for _, tc := range []struct {
		mode        string
		wantReached bool
		wantHeaders int32
	}{
		{framerGoAway, false, 0},
		{framerHangUp, false, 0},
		{framerDieOnHeaders, true, 1},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			hub, p, rt := replicaProxyFixture(t, func(http.ResponseWriter, *http.Request) {}, func(http.ResponseWriter, *http.Request) {})
			fb := replicaFramerBox(t, hub, p, rt.Host, "box-00", tc.mode)
			if tc.mode == framerGoAway {
				select {
				case <-fb.tc.closed:
					t.Fatal("the GOAWAY case must reach ClientConn with its wire still open")
				default:
				}
			}
			body := &replicaReadCounter{Reader: strings.NewReader("payload")}
			_, reach, err := hub.replicaRoundTrip("pi/box-00", replicaDispatchRequest(t, "POST", body))
			reached := reach == reachMaybe
			if err == nil {
				t.Fatal("a dead or refusing box answered")
			}
			// TestReplicaNeverReachedBoundary
			if reached != tc.wantReached || fb.headers.Load() != tc.wantHeaders {
				t.Fatalf("reached %v with %d HEADERS at the box, want %v with %d (%v)", reached, fb.headers.Load(), tc.wantReached, tc.wantHeaders, err)
			}
			if !reached && body.reads != 0 {
				t.Fatal("a request that never reached the box read its body")
			}
			if !hub.replicaChannelLost("pi/box-00") {
				t.Fatal("a dead or refusing connection was not seen as lost")
			}
		})
	}
}

// TestReplicaDeadCopyRetriedOnSurvivor is R22's witness, through the hub's
// front door (ServeHTTP, request records) and the real replica transport:
// the hub selects a copy whose tunnel channel has died or refuses new
// streams, and the request, a POST, is served by the surviving copy with
// its body intact and no 503. The dead copy leaves the live set on that
// failure, before any probe or channel-close cleanup runs (this fixture
// runs neither). A POST whose HEADERS reached the box before it died keeps
// the GET/HEAD-only rule: it is not repeated, and a GET in the same case
// is.
func TestReplicaDeadCopyRetriedOnSurvivor(t *testing.T) {
	serve := func(t *testing.T, mode, method string) (int, string, *framerBox, *replicaProber, *memRecorder, int32) {
		var survivor atomic.Int32
		hub, p, rt := replicaProxyFixture(t, func(http.ResponseWriter, *http.Request) {}, func(w http.ResponseWriter, r *http.Request) {
			survivor.Add(1)
			b, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("survivor body: %v", err)
			}
			io.WriteString(w, r.Method+" "+string(b))
		})
		fb := replicaFramerBox(t, hub, p, rt.Host, "box-00", mode)
		e := edgeWithBackend(t, http.NotFoundHandler())
		proxy := replicaProxy(rt.Host, "pi", p, hub)
		if mode == framerDiesOnPick {
			proxy.Transport.(*replicaTransport).beforeAttempt = func(box string) {
				if box == "box-00" {
					fb.hangUp(t)
				}
			}
		}
		ups := map[string]upstream{rt.Host: {route: rt, proxy: proxy, viaTunnel: true}}
		e.storeHosts(ups)
		records := &memRecorder{}
		e.EnableRequestRecords(records)
		var body io.Reader
		if method == "POST" {
			body = strings.NewReader("once")
		}
		w := httptest.NewRecorder()
		// The first request of a fresh transport selects box-00.
		e.ServeHTTP(w, httptest.NewRequest(method, "http://"+rt.Host+"/", body))
		return w.Code, w.Body.String(), fb, p, records, survivor.Load()
	}
	for _, mode := range []string{framerDiesOnPick, framerGoAway} {
		t.Run(mode, func(t *testing.T) {
			code, got, fb, p, records, survivor := serve(t, mode, "POST")
			live := p.Live("shop.example.com")
			// TestReplicaDeadCopyRetriedOnSurvivor
			if code != 200 || got != "POST once" || survivor != 1 || fb.headers.Load() != 0 {
				t.Fatalf("never-reached POST: %d %q, survivor calls %d, HEADERS at dead box %d", code, got, survivor, fb.headers.Load())
			}
			if len(live) != 1 || live[0].Box != "box-01" {
				t.Fatalf("dead copy not ejected on the failure: %+v", live)
			}
			if len(records.resp) != 1 || records.resp[0].Status != 200 || records.resp[0].Attempts != 2 || records.resp[0].SelectedBox != "box-01" {
				t.Fatalf("records: %+v", records.resp)
			}
		})
	}
	t.Run("reached POST is not repeated", func(t *testing.T) {
		code, _, fb, p, records, survivor := serve(t, framerDieOnHeaders, "POST")
		if code != http.StatusBadGateway || survivor != 0 || fb.headers.Load() != 1 {
			t.Fatalf("possibly reached POST: %d, survivor calls %d, HEADERS at dead box %d", code, survivor, fb.headers.Load())
		}
		if live := p.Live("shop.example.com"); len(live) != 1 || live[0].Box != "box-01" {
			t.Fatalf("dead copy not ejected: %+v", live)
		}
		if len(records.resp) != 1 || records.resp[0].Status != http.StatusBadGateway {
			t.Fatalf("records: %+v", records.resp)
		}
	})
	t.Run("reached GET is retried", func(t *testing.T) {
		code, got, fb, _, _, survivor := serve(t, framerDieOnHeaders, "GET")
		if code != 200 || got != "GET " || survivor != 1 || fb.headers.Load() != 1 {
			t.Fatalf("possibly reached GET: %d %q, survivor calls %d, HEADERS at dead box %d", code, got, survivor, fb.headers.Load())
		}
	})
}

// TestReplicaRefusedStreamKeepsHealthyCopy: a failure that says nothing
// about the box (here a header the HTTP/2 encoder refuses, so nothing is
// written) is never "reached", but it does not eject a healthy copy
// either: only a lost connection does (replicaChannelLost).
func TestReplicaRefusedStreamKeepsHealthyCopy(t *testing.T) {
	var calls atomic.Int32
	f := func(http.ResponseWriter, *http.Request) { calls.Add(1) }
	hub, p, rt := replicaProxyFixture(t, f, f)
	req := replicaDispatchRequest(t, "POST", strings.NewReader("x"))
	req.Header["Bad Name"] = []string{"v"}
	_, err := replicaProxy(rt.Host, "pi", p, hub).Transport.RoundTrip(req)
	if err == nil || calls.Load() != 0 {
		t.Fatalf("invalid header reached a box: %v %d", err, calls.Load())
	}
	if len(p.Live(rt.Host)) != 2 {
		t.Fatal("a request's own failure ejected healthy copies")
	}
}

// TestReplicaRefusedStreamBoundary pins R26's classification against the
// real x/net ClientConn, with a frame-level box that receives the HEADERS
// (so R22's never-written proof does not apply) and then answers:
//   - RST_STREAM REFUSED_STREAM: refused (RFC 9113 §8.7);
//   - a GOAWAY whose last stream is below this one, graceful or with an
//     error code, on the first stream or a later one: refused (§6.8). x/net
//     aborts stream 1 under an error-code GOAWAY with its own message, and
//     every other case with errClientConnGotGoAway; both are matched;
//   - RST_STREAM INTERNAL_ERROR: may have reached, as any other reset.
func TestReplicaRefusedStreamBoundary(t *testing.T) {
	for _, c := range []struct {
		mode string
		want replicaReach
	}{
		{framerRefuses, reachRefused},
		{framerGoAwayBelow, reachRefused},
		{framerGoAwayError, reachRefused},
		{framerGoAwayErrorLater, reachRefused},
		{framerResetInternal, reachMaybe},
	} {
		t.Run(c.mode, func(t *testing.T) {
			hub, p, rt := replicaProxyFixture(t, func(http.ResponseWriter, *http.Request) {}, func(http.ResponseWriter, *http.Request) {})
			fb := replicaFramerBox(t, hub, p, rt.Host, "box-00", c.mode)
			heads := int32(1)
			if c.mode == framerGoAwayErrorLater {
				resp, reach, err := hub.replicaRoundTrip("pi/box-00", replicaDispatchRequest(t, "GET", nil))
				if err != nil || resp.StatusCode != 200 || reach != reachMaybe {
					t.Fatalf("the first stream: %v %v %d", resp, err, reach)
				}
				resp.Body.Close()
				heads = 2
			}
			_, reach, err := hub.replicaRoundTrip("pi/box-00", replicaDispatchRequest(t, "POST", strings.NewReader("payload")))
			// TestReplicaRefusedStreamBoundary
			if err == nil || reach != c.want || fb.headers.Load() != heads {
				t.Fatalf("%s: reach %d (%v) with %d HEADERS at the box, want %d", c.mode, reach, err, fb.headers.Load(), c.want)
			}
		})
	}
}

// TestReplicaRefusedPostServedBySurvivor (R26): a POST whose HEADERS (and
// body) reached a box that refused it unprocessed is sent to the survivor
// with its body whole, and the refusing copy leaves the live set; a POST
// reset any other way is not repeated.
func TestReplicaRefusedPostServedBySurvivor(t *testing.T) {
	for _, c := range []struct {
		mode     string
		repeated bool
	}{
		{framerRefuses, true},
		{framerGoAwayBelow, true},
		{framerResetInternal, false},
	} {
		t.Run(c.mode, func(t *testing.T) {
			var survivor atomic.Int32
			hub, p, rt := replicaProxyFixture(t, func(http.ResponseWriter, *http.Request) {}, func(w http.ResponseWriter, r *http.Request) {
				survivor.Add(1)
				b, _ := io.ReadAll(r.Body)
				io.WriteString(w, r.Method+" "+string(b))
			})
			fb := replicaFramerBox(t, hub, p, rt.Host, "box-00", c.mode)
			body := strings.Repeat("x", 32<<10)
			req := httptest.NewRequest("POST", "https://shop.example.com/", strings.NewReader(body))
			// The copy the set's body admission (replicaBodyProxy) hands on:
			// the transport replays it and never reads the client itself.
			req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(body)), nil }
			resp, err := replicaProxy(rt.Host, "pi", p, hub).Transport.RoundTrip(req)
			if !c.repeated {
				if err == nil || survivor.Load() != 0 {
					t.Fatalf("%s: a POST reset after its HEADERS was repeated", c.mode)
				}
				return
			}
			if err != nil {
				t.Fatalf("%s: %v", c.mode, err)
			}
			got, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			// TestReplicaRefusedPostServedBySurvivor
			if string(got) != "POST "+body || survivor.Load() != 1 || fb.headers.Load() != 1 {
				t.Fatalf("%s: survivor answered %d bytes, calls %d, HEADERS at the refusing box %d", c.mode, len(got), survivor.Load(), fb.headers.Load())
			}
			if live := p.Live(rt.Host); len(live) != 1 || live[0].Box != "box-01" {
				t.Fatalf("%s: the refusing copy stayed live: %+v", c.mode, live)
			}
		})
	}
}

// A spent stream cannot be sent again. Only an explicit refusal tells
// the uploader that retrying is safe (#1943).
func TestReplicaSpentUpload(t *testing.T) {
	for _, mode := range []string{framerRefusesData, framerResetData} {
		for _, size := range []string{"over-limit", "unknown"} {
			t.Run(mode+"/"+size, func(t *testing.T) {
				var peer atomic.Int32
				hub, p, rt := replicaProxyFixture(t, func(http.ResponseWriter, *http.Request) {}, func(http.ResponseWriter, *http.Request) { peer.Add(1) })
				fb := replicaFramerBox(t, hub, p, rt.Host, "box-00", mode)
				req := httptest.NewRequest("POST", "https://shop.example.com/upload", strings.NewReader(strings.Repeat("x", replayBodyLimit+1)))
				if size == "unknown" {
					req.ContentLength = -1
				}
				w := httptest.NewRecorder()
				rp := replicaProxy(rt.Host, "pi", p, hub)
				newReplicaBodyProxy(&Edge{}, rp, rp).ServeHTTP(w, req)
				want, retry := 502, ""
				if mode == framerRefusesData {
					want, retry = 503, "2"
				}
				if w.Code != want || w.Header().Get("Retry-After") != retry || peer.Load() != 0 || fb.headers.Load() != 1 {
					t.Fatalf("got %d Retry-After %q, attempts %d/%d", w.Code, w.Header().Get("Retry-After"), fb.headers.Load(), peer.Load())
				}
			})
		}
	}
}
