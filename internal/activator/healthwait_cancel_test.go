package activator

import (
	"context"
	"errors"
	"net"
	"net/http"
	"sync/atomic"
	"testing"
	"time"
)

// healthWaitKinds are the two health waits a wake runs: on the instance's
// unix socket (exec, rootfs, generations) and on a unit route's TCP addr.
// Each listens with h and returns the wait to run against it.
type healthWaitKind func(t *testing.T, h http.Handler) func(ctx context.Context) error

var healthWaitKinds = map[string]healthWaitKind{
	"socket": func(t *testing.T, h http.Handler) func(ctx context.Context) error {
		requireUnixSockets(t)
		sock := tmpSock(t)
		ln, err := net.Listen("unix", sock)
		if err != nil {
			t.Fatal(err)
		}
		serveHealth(t, ln, h)
		return func(ctx context.Context) error { return waitHealthyCtx(ctx, sock, 30*time.Second) }
	},
	"addr": func(t *testing.T, h http.Handler) func(ctx context.Context) error {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		serveHealth(t, ln, h)
		addr := ln.Addr().String()
		return func(ctx context.Context) error { return waitHealthyAddrCtx(ctx, addr, 30*time.Second) }
	},
}

func serveHealth(t *testing.T, ln net.Listener, h http.Handler) {
	t.Helper()
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
}

// runWait starts wait in the background and returns its result channel.
func runWait(ctx context.Context, wait func(context.Context) error) <-chan error {
	done := make(chan error, 1)
	go func() { done <- wait(ctx) }()
	return done
}

func wantCanceled(t *testing.T, done <-chan error) {
	t.Helper()
	wantCanceledWithin(t, done, time.Second)
}

func wantCanceledWithin(t *testing.T, done <-chan error, d time.Duration) {
	t.Helper()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("wait = %v, want context.Canceled", err)
		}
	case <-time.After(d):
		t.Fatalf("the wait did not return within %v", d)
	}
}

// TestHealthWaitStopsProbingWhenCancelled: a wake that is cancelled while
// its instance answers 503 stops probing. Before, the wait returned but
// left its polling loop running for the rest of its 30 s (120 s rootfs), so
// a retried wake's process on the same socket got the stale probes.
func TestHealthWaitStopsProbingWhenCancelled(t *testing.T) {
	for name, listen := range healthWaitKinds {
		t.Run(name, func(t *testing.T) {
			// The wake is cancelled from inside the second probe's handler.
			// The wait sends one probe at a time, so at that moment that
			// probe is the only one in flight and is already counted: any
			// later start is a probe begun after the cancel.
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			const cancelAt = 2
			var probes atomic.Int32
			wait := listen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if probes.Add(1) == cancelAt {
					cancel()
				}
				w.WriteHeader(http.StatusServiceUnavailable)
			}))
			done := runWait(ctx, wait)
			wantCanceledWithin(t, done, 5*time.Second)
			// No new probe may start across several poll intervals
			// (healthPollMax is 50 ms); before, the loop kept going.
			time.Sleep(6 * healthPollMax)
			if got := probes.Load(); got != cancelAt {
				t.Fatalf("%d probes started after the cancel; a cancelled wait must stop probing", got-cancelAt)
			}
		})
	}
}

// TestHealthWaitCancelsTheProbeInFlight: an instance that accepts the probe
// and never answers does not hold a cancelled wait's request for the
// probe's 3 s client timeout; the request is cancelled with the wake.
func TestHealthWaitCancelsTheProbeInFlight(t *testing.T) {
	for name, listen := range healthWaitKinds {
		t.Run(name, func(t *testing.T) {
			entered := make(chan struct{}, 1)
			released := make(chan struct{})
			wait := listen(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				select {
				case entered <- struct{}{}:
				default:
				}
				<-r.Context().Done()
				select {
				case <-released:
				default:
					close(released)
				}
			}))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := runWait(ctx, wait)
			select {
			case <-entered:
			case <-time.After(5 * time.Second):
				t.Fatal("the probe never reached the instance")
			}
			cancel()
			wantCanceled(t, done)
			select {
			case <-released:
			case <-time.After(time.Second):
				t.Fatal("the instance still holds the probe 1s after the wake was cancelled")
			}
		})
	}
}
