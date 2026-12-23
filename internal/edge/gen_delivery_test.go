package edge

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The last borrower of a warm connection finds the socket closed before
// its first write. The failed redial sees the replacement generation.
// All preceding borrowers' bytes belong to them, including when a queue
// of concurrent requests takes turns on the same connection.
func TestGenStaleIdleSwitch(t *testing.T) {
	for _, tc := range []struct {
		name, method string
		borrowers    int
	}{
		{"GET", "GET", 1},
		{"HEAD", "HEAD", 1},
		{"parallel", "GET", 16},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const host = "shop.example.com"
			var oldHits, newHits, leases atomic.Int32
			start := func(name string, hits *atomic.Int32) *genApp {
				return startGenApp(t, filepath.Join(genSockDir(t), name), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					hits.Add(1)
					io.WriteString(w, "ok")
				}))
			}
			old, next := start("old", &oldHits), start("new", &newHits)
			src, pools := newFakeGens(true), NewGenPools()
			src.OnGenRetired(pools.Retire)
			g := GenInfo{Socket: old.sock, N: 1, Build: "v1"}
			src.switchTo(host, g)
			pool, _ := pools.pool(host, g, src)
			pool.tr.MaxConnsPerHost = 1
			proxy := appSocketProxy(host, src, pools)
			if warm := serve(t, proxy, "http://"+host+"/"); warm.Code != 200 {
				t.Fatal(warm.Code)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
				GotConn: func(info httptrace.GotConnInfo) {
					if !info.Reused || int(leases.Add(1)) != tc.borrowers {
						return
					}
					// After checkout and before net/http can send a byte.
					info.Conn.Close()
					old.stop()
					src.switchTo(host, GenInfo{Socket: next.sock, N: 2, Build: "v2"})
				},
			})
			var wg sync.WaitGroup
			for range tc.borrowers {
				wg.Go(func() {
					w := httptest.NewRecorder()
					proxy.ServeHTTP(w, httptest.NewRequestWithContext(ctx, tc.method, "http://"+host+"/", nil))
					if w.Code != 200 {
						t.Errorf("%s crossed the switch: %d", tc.method, w.Code)
					}
				})
			}
			wg.Wait()
			if old.opened.Load() != 1 || int(leases.Load()) != tc.borrowers || int(oldHits.Load()) != tc.borrowers || newHits.Load() != 1 {
				t.Fatalf("old connections %d, reuses %d, deliveries old/new %d/%d", old.opened.Load(), leases.Load(), oldHits.Load(), newHits.Load())
			}
		})
	}
}

// A stale checkout is also safe to refuse on each of the box stop paths.
// The hub must get REFUSED_STREAM and deliver the GET to the peer once.
func TestGenStaleIdleRefusal(t *testing.T) {
	for _, tc := range []struct {
		mode, method, body string
		// answers: the app still accepts, but the fresh connection fails too
		// before its first byte, so no dial error is there to refuse on.
		answers bool
	}{
		{"outside", "GET", "", false}, {"drain", "GET", "", false}, {"retire", "GET", "", false},
		// A write moves on the same proof (#1942).
		{"outside", "POST", "order", false}, {"drain", "POST", "order", false}, {"retire", "POST", "order", false},
		{"outside", "POST", "order", true}, {"drain", "POST", "order", true}, {"retire", "POST", "order", true},
	} {
		mode := tc.mode
		t.Run(fmt.Sprintf("%s/%s/answers=%v", mode, tc.method, tc.answers), func(t *testing.T) {
			const host = "shop.example.com"
			a := newReplicaGenActivator()
			stale, resume := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(resume) })
			var first sync.Once
			var fresh atomic.Int32 // connections made after the stale one
			a.trace = &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
				if info.Reused {
					first.Do(func() {
						close(stale)
						<-resume
						info.Conn.Close()
					})
					return
				}
				select {
				case <-stale:
					fresh.Add(1)
					info.Conn.Close()
				default:
				}
			}}
			rig := newReplicaDrainRig(t, drainRigOpts{drains: true, genAct: a})
			defer release()
			old, peer := rig.boxes[0], rig.boxes[1]
			var retire func()
			if mode == "retire" {
				retire = retireBox00(t, old)
			}
			for range 2 {
				if res := retireDo(rig.url, host, "GET", ""); res.code != 200 {
					t.Fatalf("warm: %+v", res)
				}
			}
			done := make(chan drainResult, 1)
			go func() { done <- retireDo(rig.url, host, tc.method, tc.body) }()
			select {
			case <-stale:
			case <-time.After(5 * time.Second):
				t.Fatal("no reused socket")
			}
			if !tc.answers {
				a.app.stop()
			}
			switch mode {
			case "outside":
				a.outside.Store(true)
			case "drain":
				old.edge.beginShutdown()
			case "retire":
				retire()
			}
			release()
			if res := <-done; res.code != 200 || res.got != "box-01 "+tc.method+" "+tc.body || old.backend.Load() != 1 || peer.backend.Load() != 2 {
				t.Fatalf("response %+v, total deliveries %d/%d", res, old.backend.Load(), peer.backend.Load())
			}
			if (fresh.Load() == 1) != tc.answers {
				t.Fatalf("%d fresh app connections on the box that went", fresh.Load())
			}
		})
	}
}

type shortAppWrite struct{ net.Conn }

func (shortAppWrite) Write([]byte) (int, error) { return 1, io.ErrShortWrite }

func TestGenDeliveryEvidence(t *testing.T) {
	p := genTransportFor("shop.example.com", newFakeGens(true), &GenInfo{}).Protocols
	if p == nil || !p.HTTP1() || p.HTTP2() || p.UnencryptedHTTP2() {
		t.Fatal("multiplexed writes cannot be attributed to one app request")
	}
	c := &appWriteConn{Conn: shortAppWrite{}}
	info := httptrace.GotConnInfo{Conn: c}
	var d appDelivery
	d.gotConn(info)
	if n, err := c.Write([]byte("GET")); n != 1 || err != io.ErrShortWrite || d.unreached(nil) {
		t.Fatal("short write with error lost")
	}
	d.gotConn(httptrace.GotConnInfo{Conn: &appWriteConn{}})
	if d.unreached(nil) {
		t.Fatal("second checkout erased the first write")
	}
	var next appDelivery
	next.gotConn(info)
	if !next.unreached(nil) {
		t.Fatal("previous borrower's bytes counted again")
	}
	body := &heldBody{rc: io.NopCloser(strings.NewReader("order"))}
	body.Read(make([]byte, 1))
	if next.unreached(body) {
		t.Fatal("already consumed body")
	}
	next.gotConn(httptrace.GotConnInfo{Conn: shortAppWrite{}})
	next.gotConn(info)
	if next.unreached(nil) {
		t.Fatal("missing connection evidence was forgotten")
	}
}
