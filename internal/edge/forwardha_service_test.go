package edge_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease/locktest"
	"github.com/carlosframework/platform/internal/registry"
)

func holderService(t *testing.T) (*activator.Service, registry.Route, *locktest.LockFixture) {
	t.Helper()
	fx := locktest.NewLockFixture(t)
	cfg := activator.Config{Bucket: fx.Bucket, Region: "eu-west-1", Self: func() hafresh.Self { return hafresh.Self{Ref: "annie", IID: "i-a"} }}
	a := activator.New(cfg, &activator.ExecBackend{Cfg: cfg}, nil)
	t.Cleanup(func() { a.Shutdown(context.Background()) })
	rt := registry.Route{Host: "ha.forward.test", HA: true, Kind: "instance", Hibernate: true}
	body, err := json.Marshal(hafresh.Lock{Owner: hafresh.OwnerFor(hafresh.Self{Ref: "betty", IID: "i-b"}, 1, true), ExpiresAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	fx.PutLock(activator.HibernatePrefix("", rt.Host), body)
	return a, rt, fx
}

// silenceSignal is the activator with a signal sent once it has handled a
// silent-holder note, so a test waits for the report instead of sleeping
// past the window.
type silenceSignal struct {
	*activator.Service
	silent chan struct{}
}

func newSilenceSignal(a *activator.Service) *silenceSignal {
	return &silenceSignal{Service: a, silent: make(chan struct{}, 8)}
}

func (f *silenceSignal) NoteForward(host string, res edge.ForwardResult) {
	f.Service.NoteForward(host, res)
	if res.Outcome == edge.ForwardSilent {
		select {
		case f.silent <- struct{}{}:
		default:
		}
	}
}

// wait waits for the next silent-holder note to be handled.
func (f *silenceSignal) wait(t *testing.T) {
	t.Helper()
	select {
	case <-f.silent:
	case <-time.After(10 * time.Second):
		t.Fatal("the silent holder was never reported")
	}
}

func TestSilentHolderRevalidatesOnceThroughEdge(t *testing.T) {
	edge.ShortenHolderSilenceForTest(t, 100*time.Millisecond)
	a, rt, fx := holderService(t)
	fw := newSilenceSignal(a)
	d := a.ForwardTarget(t.Context(), rt, nil)
	if d.Ref != "betty" {
		t.Fatalf("discovery: %+v", d)
	}
	var writes, departures atomic.Int32
	a.OnDepartureSuspect = func(string) { departures.Add(1) }
	started := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	forward := edge.ForwardHolderForTest(t, fw, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writes.Add(1)
		close(started)
		<-r.Context().Done()
	}))
	done := make(chan edge.ForwardResult, 1)
	go func() { done <- forward(ctx, d) }()
	select {
	case <-started:
	case got := <-done:
		t.Fatalf("forward failed: %+v", got)
	case <-time.After(5 * time.Second):
		t.Fatal("no request")
	}
	fw.wait(t)
	if got, hit := a.ForwardTargetFromMemory(rt, nil); !hit || got.Refuse || got.Ref != "betty" {
		t.Fatalf("silence alone refused: %+v", got)
	}
	results := make(chan edge.ForwardDecision, 50)
	for range 50 {
		go func() { results <- a.ForwardTarget(t.Context(), rt, nil) }()
	}
	for range 50 {
		if got := <-results; got.Refuse || got.Ref != "betty" {
			t.Fatalf("healthy slow holder refused: %+v", got)
		}
	}
	reads := 0
	for _, request := range fx.Requests() {
		if request == "GET "+activator.HibernatePrefix("", rt.Host)+"/lock.json" {
			reads++
		}
		if len(request) >= 4 && request[:4] == "PUT " {
			t.Fatalf("silence caused acquire: %s", request)
		}
	}
	if reads != 2 || writes.Load() != 1 || departures.Load() != 0 {
		t.Fatalf("reads=%d writes=%d departures=%d", reads, writes.Load(), departures.Load())
	}
	cancel()
	if got := <-done; got.Outcome != edge.ForwardCanceled {
		t.Fatalf("canceled original POST: %+v", got)
	}
	if got, hit := a.ForwardTargetFromMemory(rt, nil); !hit || got.Refuse || got.Ref != "betty" {
		t.Fatal("cancel changed the revalidated holder")
	}
}

func TestSlowHolderResponseIsNotAbortedThroughEdge(t *testing.T) {
	for _, holder := range []string{"", "none"} {
		t.Run("503/"+holder, func(t *testing.T) {
			a, rt, _ := holderService(t)
			d := a.ForwardTarget(t.Context(), rt, nil)
			forward := edge.ForwardHolderForTest(t, a, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("X-Carlos-Holder", holder)
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			if got := forward(t.Context(), d); got.Status != 503 {
				t.Fatalf("forward: %+v", got)
			}
			if got, hit := a.ForwardTargetFromMemory(rt, nil); hit {
				t.Fatalf("503 did not drop holder: %+v", got)
			}
		})
	}
	for _, newer := range []bool{false, true} {
		t.Run(map[bool]string{false: "same holder", true: "new holder"}[newer], func(t *testing.T) {
			edge.ShortenHolderSilenceForTest(t, 100*time.Millisecond)
			a, rt, _ := holderService(t)
			fw := newSilenceSignal(a)
			d := a.ForwardTarget(t.Context(), rt, nil)
			headers, body := make(chan struct{}), make(chan struct{})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			forward := edge.ForwardHolderForTest(t, fw, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusEarlyHints)
				select {
				case <-headers:
				case <-r.Context().Done():
					return
				}
				w.WriteHeader(http.StatusCreated)
				w.(http.Flusher).Flush()
				select {
				case <-body:
				case <-r.Context().Done():
					return
				}
				io.WriteString(w, "one response")
			}))
			done := make(chan edge.ForwardResult, 1)
			go func() { done <- forward(ctx, d) }()
			fw.wait(t)
			if got, hit := a.ForwardTargetFromMemory(rt, nil); !hit || got.Refuse || got.Ref != "betty" {
				cancel()
				<-done
				t.Fatalf("103 or silence changed routing: %+v", got)
			}
			want := "betty"
			if newer {
				want = "carol"
				a.NoteForward(rt.Host, edge.ForwardResult{Outcome: edge.ForwardDone, Holder: want})
			}
			close(headers)
			deadline := time.Now().Add(time.Second)
			for {
				got, hit := a.ForwardTargetFromMemory(rt, nil)
				if hit && got.Ref == want && !got.Refuse {
					break
				}
				if time.Now().After(deadline) {
					cancel()
					<-done
					t.Fatalf("final headers: %+v, want %s", got, want)
				}
				time.Sleep(time.Millisecond)
			}
			close(body)
			if got := <-done; got.Status != 201 {
				t.Fatalf("stream: %+v", got)
			}
			if got, hit := a.ForwardTargetFromMemory(rt, nil); !hit || got.Ref != want {
				t.Fatalf("old completion overwrote holder: %+v", got)
			}
		})
	}
}

type pausedSilentForwarder struct {
	*activator.Service
	started, release chan struct{}
}

func (f *pausedSilentForwarder) NoteForward(host string, res edge.ForwardResult) {
	if res.Outcome == edge.ForwardSilent {
		close(f.started)
		<-f.release
	}
	f.Service.NoteForward(host, res)
}

func TestSilentHolderNewOwnershipDuringTimer(t *testing.T) {
	for _, owner := range []string{"carol", "annie"} {
		t.Run(owner, func(t *testing.T) {
			edge.ShortenHolderSilenceForTest(t, 100*time.Millisecond)
			a, rt, _ := holderService(t)
			d := a.ForwardTarget(t.Context(), rt, nil)
			fw := &pausedSilentForwarder{Service: a, started: make(chan struct{}), release: make(chan struct{})}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			forward := edge.ForwardHolderForTest(t, fw, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
			done := make(chan edge.ForwardResult, 1)
			go func() { done <- forward(ctx, d) }()
			select {
			case <-fw.started:
			case <-time.After(4 * time.Second):
				close(fw.release)
				cancel()
				<-done
				t.Fatal("timer did not fire")
			}
			// A new remote owner replaces the hint; local ownership drops it.
			a.NoteForward(rt.Host, edge.ForwardResult{Outcome: edge.ForwardDone, Ref: d.Ref, Gen: d.Gen, Holder: owner})
			close(fw.release)
			cancel()
			<-done
			got, hit := a.ForwardTargetFromMemory(rt, nil)
			if owner == "annie" {
				if hit {
					t.Fatalf("timer resurrected local acquire's dropped hint: %+v", got)
				}
			} else if !hit || got.Ref != owner || got.Refuse {
				t.Fatalf("timer replaced newer owner: %+v", got)
			}
		})
	}
}

// The window stays at its production three seconds here: the twenty seconds
// are the app's, measured against the activator's own timers.
func TestSlowHolderTwentySecondHeadersKeepForwarding(t *testing.T) {
	a, rt, fx := holderService(t)
	fw := newSilenceSignal(a)
	d := a.ForwardTarget(t.Context(), rt, nil)
	var writes atomic.Int32
	headers := make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	arrived := make(chan time.Time, 1)
	forward := edge.ForwardHolderForTest(t, fw, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if writes.Add(1) == 1 {
			arrived <- time.Now()
		}
		select {
		case <-headers:
			w.WriteHeader(http.StatusCreated)
		case <-r.Context().Done():
		}
	}))
	done := make(chan edge.ForwardResult, 4)
	go func() { done <- forward(ctx, d) }()
	var started time.Time
	select {
	case started = <-arrived:
	case <-time.After(5 * time.Second):
		t.Fatal("holder did not receive original POST")
	}
	fw.wait(t)
	for range 3 {
		next := a.ForwardTarget(ctx, rt, nil)
		if next.Refuse || next.Ref != "betty" {
			t.Fatalf("healthy holder refused: %+v", next)
		}
		go func() { done <- forward(ctx, next) }()
	}
	for time.Since(started) < 20*time.Second {
		next := a.ForwardTarget(ctx, rt, nil)
		if next.Refuse || next.Ref != "betty" {
			t.Fatalf("healthy holder refused: %+v", next)
		}
		time.Sleep(100 * time.Millisecond)
	}
	close(headers)
	for range 4 {
		if got := <-done; got.Status != http.StatusCreated {
			t.Fatalf("slow response: %+v", got)
		}
	}
	reads := 0
	for _, req := range fx.Requests() {
		if req == "GET "+activator.HibernatePrefix("", rt.Host)+"/lock.json" {
			reads++
		}
	}
	if reads != 2 || writes.Load() != 4 {
		t.Fatalf("reads=%d writes=%d; want discovery plus one re-read, four original POSTs", reads, writes.Load())
	}
}
