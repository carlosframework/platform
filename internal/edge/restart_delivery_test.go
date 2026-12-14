package edge

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// #1943: Go can retry on EOF on a reused connection. The app reads
// some or all of the request before that redial. Check both the new
// generation and the peer so a 200 cannot hide the wrong retry.
func TestRestartDelivery(t *testing.T) {
	for _, tc := range []struct {
		mode, method, body string
		move               bool
	}{
		{"outside", "POST", "", false},
		{"drain", "POST", "", false},
		{"retire", "POST", "", false},
		{"switch", "POST", "", false},
		{"body", "POST", "order", false},
		{"no-key", "POST", "", false},
		{"early", "POST", "", false},
		{"switch-GET", "GET", "", true},
		{"switch-HEAD", "HEAD", "", true},
		{"switch-PUT", "PUT", "", false},
		{"switch-PATCH", "PATCH", "", false},
		{"switch-DELETE", "DELETE", "", false},
		{"switch-GET-body", "GET", "order", false},
		{"early-GET", "GET", "", false},
		{"outside-GET", "GET", "", false},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			mode := tc.mode
			const host = "shop.example.com"
			a := newReplicaGenActivator()
			rig := newReplicaDrainRig(t, drainRigOpts{drains: true, genAct: a})
			var retire func()
			if mode == "retire" {
				retire = retireBox00(t, rig.boxes[0])
			}
			a.app.stop()
			ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: a.sock, Net: "unix"})
			if err != nil {
				t.Fatal(err)
			}
			defer ln.Close()
			ln.SetDeadline(time.Now().Add(10 * time.Second))
			var next atomic.Int32
			second := startGenApp(t, filepath.Join(genSockDir(t), "next.sock"), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				next.Add(1)
				io.WriteString(w, "second")
			}))

			// The first GET reaches box-00 and the second advances the hub cursor
			// back to it. Read the next request on that same connection.
			warm := make(chan drainResult, 1)
			go func() { warm <- retireDo(rig.url, host, "GET", "") }()
			c, err := ln.AcceptUnix()
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(10 * time.Second))
			rd := bufio.NewReader(c)
			first, err := http.ReadRequest(rd)
			if err != nil {
				t.Fatal(err)
			}
			first.Body.Close()
			if _, err = io.WriteString(c, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"); err != nil {
				t.Fatal(err)
			}
			if res := <-warm; res.code != 200 || res.got != "ok" {
				t.Fatalf("warm: %+v", res)
			}
			if code, body := drainDo(t, rig.url, "GET", "/", ""); code != 200 || body != "box-01 GET " {
				t.Fatalf("peer warm: %d %q", code, body)
			}

			var body io.Reader
			if tc.body != "" {
				body = strings.NewReader(tc.body)
			}
			req, err := http.NewRequestWithContext(t.Context(), tc.method, rig.url+"/pay", body)
			if err != nil {
				t.Fatal(err)
			}
			req.Host = host
			if mode != "no-key" && tc.method != "GET" && tc.method != "HEAD" {
				req.Header.Set("Idempotency-Key", "test")
			}
			partial := mode == "outside" || mode == "drain" || mode == "retire"
			if partial {
				for range 96 {
					req.Header.Add("X-Z", strings.Repeat("x", 8192))
				}
			}
			result := make(chan int, 1)
			go func() {
				resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
				if err != nil {
					result <- 0
					return
				}
				resp.Body.Close()
				result <- resp.StatusCode
			}()
			if partial {
				// More than a socket buffer of headers: the request line reaches
				// the app before the transport can finish writing headers.
				line, err := rd.ReadString('\n')
				if err != nil || line != "POST /pay HTTP/1.1\r\n" {
					t.Fatalf("first line %q, %v", line, err)
				}
				// Leave the read side open until Go has seen EOF and begun
				// its redial. Closing both sides now can make a broken pipe
				// win first and skip the retry this test needs to exercise.
				ln.Close()
				redial := make(chan struct{}, 1)
				a.mu.Lock()
				a.onServing = func() {
					select {
					case redial <- struct{}{}:
					default:
					}
				}
				a.mu.Unlock()
				if err := c.CloseWrite(); err != nil {
					t.Fatal(err)
				}
				select {
				case <-redial:
				case <-time.After(5 * time.Second):
					t.Fatal("transport never retried the reused connection")
				}
				switch mode {
				case "drain":
					rig.boxes[0].edge.beginShutdown()
				case "retire":
					retire()
				default:
					a.outside.Store(true)
				}
			} else {
				// The old app accepts the complete request and exits
				// without a final response.
				received, err := http.ReadRequest(rd)
				if err != nil {
					t.Fatal(err)
				}
				data, err := io.ReadAll(received.Body)
				received.Body.Close()
				if err != nil || received.Method != tc.method || received.URL.Path != "/pay" || string(data) != tc.body {
					t.Fatalf("incomplete request: %v", err)
				}
				if mode == "early" || mode == "early-GET" {
					io.WriteString(c, "HTTP/1.1 103 Early Hints\r\n\r\n")
				}
				ln.Close()
				if mode == "outside-GET" {
					// Even a bodyless GET must not be refused as unprocessed.
					a.outside.Store(true)
				} else {
					a.switchTo(host, GenInfo{Socket: second.sock, N: 2, Build: "v2"})
				}
			}
			c.Close()
			wantStatus, wantNext := 502, int32(0)
			if tc.move {
				wantStatus, wantNext = 200, 1
			}
			status := <-result
			peerAttempts := rig.boxes[1].reached.Load() - 1 // exclude the warm GET
			if status != wantStatus || next.Load() != wantNext || peerAttempts != 0 {
				t.Fatalf("status %d, next generation deliveries %d, peer attempts %d", status, next.Load(), peerAttempts)
			}
		})
	}
}
