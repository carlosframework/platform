package edge

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

func queueSlots(t *testing.T, e *Edge, box string, n int) []func() {
	t.Helper()
	var slots []func()
	for range n {
		release, ok, _ := e.backhaulAcquire(box, keyed(""))
		if !ok {
			t.Fatalf("slot %d refused", len(slots))
		}
		t.Cleanup(release)
		slots = append(slots, release)
	}
	return slots
}

func queueScene(t *testing.T) (*Edge, chan struct{}) {
	t.Helper()
	backhaulCap(t, 64)
	e := &Edge{rateMode: RateObserve}
	entered := make(chan struct{}, 256)
	e.queueEntered = func() { entered <- struct{}{} }
	return e, entered
}

func waitQueue[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(4 * time.Second):
		t.Fatal("no queue progress")
		panic("unreachable")
	}
}

func enqueueTestRead(ctx context.Context, e *Edge, box, key string) <-chan queueGrant {
	done := make(chan queueGrant, 1)
	go func() { done <- e.reserveRead(ctx, box, keyed(key), nil) }()
	return done
}

func TestQueueCapacityAndProgress(t *testing.T) {
	logs := captureLog(t)
	e, entered := queueScene(t)
	slots := queueSlots(t, e, "home", 64)
	var pending []<-chan queueGrant
	for range 64 {
		pending = append(pending, enqueueTestRead(t.Context(), e, "home", shareClientA))
		waitQueue(t, entered)
	}
	if g := e.reserveRead(t.Context(), "home", keyed(shareClientB), nil); g.result != queueFull {
		t.Fatal(g.result)
	}
	// Every returned slot can be reused straight away, even if the other
	// requests in the first wave have not yet returned.
	slots[0]()
	first := waitQueue(t, pending[0])
	if first.release == nil {
		t.Fatal(first.result)
	}
	for _, release := range slots[1:] {
		release()
	}
	first.release()
	for _, done := range pending[1:] {
		g := waitQueue(t, done)
		if g.release == nil || g.cutoff.IsZero() {
			t.Fatal(g.result)
		}
		g.release()
	}
	if e.queueWaiting.Load() != 0 {
		t.Fatal("waiting count leaked")
	}
	queueSlots(t, e, "home", 64)
	e.flushQueueStats()
	line := logs.String()
	if strings.Count(line, "forward queue") != 1 || !strings.Contains(line, "peak=64") || !strings.Contains(line, "granted=64") || !strings.Contains(line, "full=1") {
		t.Fatal(line)
	}
}

func TestQueueCancelAndDrain(t *testing.T) {
	for _, how := range []string{"cancel", "shutdown", "ingress", "expire"} {
		t.Run(how, func(t *testing.T) {
			e, entered := queueScene(t)
			slots := queueSlots(t, e, "home", 64)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if how == "expire" {
				e.queueWindow = 50 * time.Millisecond
			}
			ch := enqueueTestRead(ctx, e, "home", "")
			waitQueue(t, entered)
			want := queueStopped
			switch how {
			case "cancel":
				cancel()
				want = queueCancelled
			case "shutdown":
				e.beginShutdown()
			case "ingress":
				if err := e.BeginIngressDrain(); err != nil {
					t.Fatal(err)
				}
			case "expire":
				want = queueExpired
			}
			if g := waitQueue(t, ch); g.release != nil || g.result != want || e.queueWaiting.Load() != 0 {
				t.Fatal(g.result)
			}
			if how == "expire" && e.reserveRead(ctx, "home", keyed(""), nil).result != queueFull {
				t.Fatal("reopened at capacity")
			}
			for _, release := range slots {
				release()
			}
			queueSlots(t, e, "home", 64)
		})
	}
}

func TestQueueShareAndEdgeLimit(t *testing.T) {
	for _, mode := range []RateMode{RateEnforce, RateObserve} {
		e, entered := queueScene(t)
		e.rateMode = mode
		ctx, cancel := context.WithCancel(t.Context())
		var pending []<-chan queueGrant
		for _, box := range []string{"a", "b", "c"} {
			queueSlots(t, e, box, 64)
			n := 64
			if mode == RateEnforce {
				n = 16
			}
			if box == "c" && mode == RateObserve {
				if g := e.reserveRead(ctx, box, keyed(""), nil); g.result != queueFull {
					t.Fatal(g.result)
				}
				break
			}
			for range n {
				pending = append(pending, enqueueTestRead(ctx, e, box, shareClientA))
				waitQueue(t, entered)
			}
			if mode == RateEnforce && e.reserveRead(ctx, box, keyed(shareClientA), nil).result != queueShare {
				t.Fatal("visitor monopolized queue")
			}
			if got := e.BackhaulSheds().ByBox[box].Requests.FairShare; mode == RateEnforce && got != 1 {
				t.Fatalf("counted %d refusals over the queue share, want 1", got)
			}
		}
		cancel()
		for _, done := range pending {
			if waitQueue(t, done).result != queueCancelled {
				t.Fatal("not withdrawn")
			}
		}
		if e.queueWaiting.Load() != 0 {
			t.Fatal("waiting count leaked")
		}
	}
}

func TestQueueEligibility(t *testing.T) {
	for _, method := range []string{"GET", "HEAD", "POST", "PUT"} {
		r := httptest.NewRequest(method, "/", nil)
		if queueableRead(r) != (method == "GET" || method == "HEAD") {
			t.Fatal(method)
		}
	}
	for _, mutate := range []func(*http.Request){
		func(r *http.Request) { r.ContentLength = -1 },
		func(r *http.Request) { r.TransferEncoding = []string{"chunked"} },
		func(r *http.Request) { r.Header.Set("Expect", "100-continue") },
		func(r *http.Request) { r.Header.Set("Upgrade", "websocket"); r.Header.Set("Connection", "Upgrade") },
		func(r *http.Request) { r.Header.Set("X-Test", strings.Repeat("x", 16384)) },
		func(r *http.Request) { r.Trailer = http.Header{"X-Trailer": nil} },
	} {
		r := httptest.NewRequest("GET", "/", nil)
		mutate(r)
		if queueableRead(r) {
			t.Fatal("queued ineligible request")
		}
	}
}

func TestQueueForward(t *testing.T) {
	for _, how := range []string{"grant", "off", "change", "expiry", "cancel", "stop", "POST", "upgrade"} {
		t.Run(how, func(t *testing.T) {
			if how == "off" {
				t.Setenv("CARLOS_BACKHAUL_QUEUE", "off")
			} else {
				t.Setenv("CARLOS_BACKHAUL_QUEUE", "on")
			}
			e, m, _ := hopEdge(t, "sender")
			backhaulCap(t, 1)
			rec, ip := fakeHomeEdge(t, nil)
			put := func(app string) {
				putJSON(t, m.s, "control/edges/home.json", fmt.Sprintf(`{"v":1,"box":"home","eip":%q,"hosts":{"example.com":{"role":"home","account":"abc","app":%q}}}`, ip, app))
				refreshHomeMap(t, m)
			}
			put("shop")
			entered := make(chan struct{}, 1)
			e.queueEntered = func() { entered <- struct{}{} }
			if how == "expiry" {
				e.queueWindow = time.Millisecond * 50
			}
			slot := queueSlots(t, e, "home", 1)[0]
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r := httptest.NewRequestWithContext(ctx, "GET", "https://example.com/", nil)
			if how == "POST" {
				r.Method = "POST"
			}
			if how == "upgrade" {
				r.Header.Set("Connection", "Upgrade")
				r.Header.Set("Upgrade", "websocket")
			}
			w := httptest.NewRecorder()
			done := make(chan struct{})
			go func() { defer close(done); e.ServeHTTP(w, r) }()
			want := 503
			switch how {
			case "off", "POST", "upgrade":
			default:
				select {
				case <-entered:
				case <-done:
					t.Fatal("did not queue", w.Code)
				case <-time.After(time.Second):
					t.Fatal("stuck")
				}
				switch how {
				case "change":
					put("other")
					slot()
				case "grant":
					slot()
					want = 200
				case "cancel":
					cancel()
					want = 200 // no response written
				case "stop":
					e.beginShutdown()
				}
			}
			waitQueue(t, done)
			slot()
			if w.Code != want {
				t.Fatalf("%d: %s", w.Code, w.Body.String())
			}
			if (how == "grant") != (rec.get().n == 1) || rec.get().n > 1 {
				t.Fatal("unexpected deliveries", rec.get().n)
			}
			if how == "cancel" && w.Body.Len() != 0 {
				t.Fatal("answered cancelled request")
			}
			if how == "expiry" || how == "off" || how == "POST" || how == "upgrade" {
				if w.Header().Get("Retry-After") != "2" || e.BackhaulSheds().Requests != 1 {
					t.Fatal(w.Header(), e.BackhaulSheds())
				}
			} else if e.BackhaulSheds().Requests != 0 {
				t.Fatal("spurious shed", e.BackhaulSheds())
			}
			queueSlots(t, e, "home", 1)
		})
	}
}

func TestQueueAcquisitionCutoff(t *testing.T) {
	for _, stage := range []string{"dial", "retry", "redial", "connected"} {
		t.Run(stage, func(t *testing.T) {
			cutoff := time.Now().Add(100 * time.Millisecond)
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			r := httptest.NewRequestWithContext(context.WithValue(ctx, queueCutoffKey{}, cutoff), "GET", "https://example.com/", nil)
			calls := 0
			tr := fwRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				calls++
				trace := httptrace.ContextClientTrace(r.Context())
				trace.GetConn("example.com")
				if stage == "retry" {
					return nil, io.EOF
				}
				if stage == "redial" || stage == "connected" {
					trace.GotConn(httptrace.GotConnInfo{})
					if stage == "connected" {
						select {
						case <-r.Context().Done():
							t.Fatal("connected request cancelled")
						case <-time.After(150 * time.Millisecond):
							return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
						}
					}
					trace.GetConn("example.com")
				}
				<-r.Context().Done()
				return nil, r.Context().Err()
			})
			e := &Edge{}
			resp, err := e.heldBackhaul("home", tr, func() bool { return false }).RoundTrip(r)
			var unreachable *backhaulUnreachableError
			if stage == "connected" {
				if err != nil {
					t.Fatal(err)
				}
				resp.Body.Close()
			} else if !errors.As(err, &unreachable) || ctx.Err() != nil || calls != 1 {
				t.Fatal(err, ctx.Err(), calls)
			}
		})
	}
}

// Compare equal windows on a healthy 50 ms service. Add a burst halfway
// through the first batch. A fixed delay per grant would leave most slots
// idle in the second window. The virtual clock removes scheduler noise.
func TestQueueHealthyThroughput(t *testing.T) {
	backhaulCap(t, 64)
	type sample struct{ completed, refused int64 }
	run := func(queued bool) sample {
		var result sample
		synctest.Test(t, func(t *testing.T) {
			e := &Edge{}
			var completed, refused atomic.Int64
			batch := func(n int) {
				for range n {
					go func() {
						var release func()
						if queued {
							release = e.reserveRead(t.Context(), "home", keyed(""), nil).release
						} else {
							release, _, _ = e.backhaulAcquire("home", keyed(""))
						}
						if release == nil {
							refused.Add(1)
							return
						}
						<-time.After(50 * time.Millisecond)
						release()
						completed.Add(1)
					}()
				}
				synctest.Wait()
			}
			batch(64)
			<-time.After(25 * time.Millisecond)
			batch(32)
			<-time.After(26 * time.Millisecond)
			synctest.Wait()
			batch(64)
			<-time.After(51 * time.Millisecond)
			synctest.Wait()
			result = sample{completed.Load(), refused.Load()}
			<-time.After(50 * time.Millisecond)
			synctest.Wait()
			if completed.Load()+refused.Load() != 160 {
				t.Fatal("outstanding requests")
			}
		})
		return result
	}
	before, after := run(false), run(true)
	if before != (sample{128, 32}) || after.refused > before.refused || after.completed < before.completed {
		t.Fatal(before, after)
	}
	t.Logf("by 102 ms: baseline %+v, with queue %+v", before, after)
}

func TestQueueSettings(t *testing.T) {
	for _, setting := range []string{"", "on", "off", "invalid"} {
		t.Setenv("CARLOS_BACKHAUL_QUEUE", setting)
		if queueDisabledFromEnv() != (setting == "off") {
			t.Fatal(setting)
		}
	}
}
