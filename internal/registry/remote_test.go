package registry

import (
	"context"
	"encoding/gob"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"
)

func remoteTestRegistry(t *testing.T) (*Registry, string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("in-process transport fixture must not open service files as root; credential tests use a dropped child")
	}
	path := filepath.Join(t.TempDir(), "registry.db")
	r, err := OpenRemoteReconnect(path, func() (io.WriteCloser, io.ReadCloser, func() error, error) {
		requestR, requestW := io.Pipe()
		responseR, responseW := io.Pipe()
		done := make(chan error, 1)
		go func() {
			err := ServeRemote(path, requestR, responseW)
			requestR.Close()
			responseW.Close()
			done <- err
		}()
		return requestW, responseR, func() error { return <-done }, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r, path
}

func TestRemoteRegistryRoundTrip(t *testing.T) {
	r, _ := remoteTestRegistry(t)
	route := Route{Host: "remote.example.com", Kind: "instance", Status: "ready", Stateless: true}
	if err := r.Upsert(route); err != nil {
		t.Fatal(err)
	}
	if err := r.SetVersions(route.Host, "v2", "v1"); err != nil {
		t.Fatal(err)
	}
	got, err := r.Get(route.Host)
	if err != nil || got == nil || got.Version != "v2" || got.PrevVersion != "v1" || !got.Stateless {
		t.Fatalf("route = %+v, %v", got, err)
	}
	resident := Route{Host: "resident.example.com", Kind: "instance", Socket: "/run/carlos/instances/resident.example.com/app.sock",
		Runtime: RuntimeRootfsV1, Status: "ready"}
	if err := r.Upsert(resident); err != nil {
		t.Fatal(err)
	}
	residents, err := r.ResidentInstances()
	if err != nil || len(residents) != 1 || residents[0].Host != resident.Host || !residents[0].Resident() {
		t.Fatalf("ResidentInstances = %+v, %v", residents, err)
	}
	timer, err := r.UpsertTimerRegistration(Timer{Host: route.Host, Name: "tick", Kind: "cron", Spec: "* * * * *"}, "")
	if err != nil {
		t.Fatal(err)
	}
	saved, err := r.GetTimer(route.Host, "tick")
	if err != nil || saved == nil || saved.Registration == "" || saved.Registration != timer.Registration {
		t.Fatalf("timer = %+v, %v", saved, err)
	}
	if _, err := r.GetTimer(route.Host, "missing"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing sentinel = %v", err)
	}
	if err := r.SetClaimHold(t.Context(), route.Host, ClaimOwnership{}, "", "op"); !errors.Is(err, ErrClaimOwnership) {
		t.Fatalf("claim sentinel = %v", err)
	}
	if err := r.RetireClaimRows(t.Context(), "journal", nil, nil); !errors.Is(err, ErrClaimOwnership) {
		t.Fatalf("nil archive = %v", err)
	}
}

// The zero-downtime good-build and serving writers (plan 5) go through the
// service-user child like every other write a root pass makes: without the
// remote branch they would reach a nil *sql.DB. A lost expected-current
// condition keeps its sentinel across the transport.
func TestRemoteGoodBuildAndServingVersion(t *testing.T) {
	r, _ := remoteTestRegistry(t)
	host := "remote.example.com"
	if err := r.Upsert(Route{Host: host, Kind: "instance", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	next := GoodBuild{Version: "v2", Digest: "d2", Demand: "overlap"}
	if err := r.SetGoodBuild(host, GoodBuild{}, next); err != nil {
		t.Fatal(err)
	}
	if err := r.SetGoodBuild(host, GoodBuild{}, next); !errors.Is(err, ErrGoodBuildChanged) {
		t.Fatalf("stale expect = %v, want ErrGoodBuildChanged", err)
	}
	if err := r.SetServingVersion(host, "v2"); err != nil {
		t.Fatal(err)
	}
	got, err := r.Get(host)
	if err != nil || got == nil || got.Good() != next || got.ServingVersion != "v2" {
		t.Fatalf("route = %+v, %v", got, err)
	}
}

func TestRemoteHoldsFrozenKeepsWriteLock(t *testing.T) {
	r, path := remoteTestRegistry(t)
	if err := r.Upsert(Route{Host: "held", Kind: "instance"}); err != nil {
		t.Fatal(err)
	}
	local, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	finished := make(chan error, 1)
	callbackErr := errors.New("parent refused activation")
	err = r.WithHoldsFrozen(func(rows []Route) error {
		go func() { finished <- local.SetHold("held", "moving", "op") }()
		select {
		case err := <-finished:
			t.Fatalf("writer escaped frozen transaction: %v", err)
		case <-time.After(60 * time.Millisecond):
		}
		return callbackErr
	})
	if err != callbackErr {
		t.Fatalf("callback error = %v", err)
	}
	select {
	case err := <-finished:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("writer remained locked after callback")
	}
}

func TestRemoteRetirementArchiveAndCancellation(t *testing.T) {
	for _, mode := range []string{"commit", "cancel", "deadline", "empty-error"} {
		t.Run(mode, func(t *testing.T) {
			cancelRequest := mode == "cancel" || mode == "deadline"
			callbackError := errors.New("")
			r, path := remoteTestRegistry(t)
			owner := ClaimOwnership{ClaimIncarnation: "inc", ClaimStamp: 1, ClaimOwner: "owner", ClaimRowID: "row"}
			if err := r.Upsert(Route{Host: "claim", Kind: "instance"}); err != nil {
				t.Fatal(err)
			}
			row, err := r.Get("claim")
			if err != nil {
				t.Fatal(err)
			}
			if err = r.AdoptClaimRoute(t.Context(), *row, owner); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			if mode == "deadline" {
				cancel()
				ctx, cancel = context.WithTimeout(t.Context(), 100*time.Millisecond)
			}
			defer cancel()
			err = r.RetireClaimRows(ctx, "journal", []ClaimRow{{Kind: "route", Host: "claim", Ownership: owner}}, func(archives []ClaimRowArchive) error {
				if len(archives) != 1 || archives[0].Row.Ownership != owner {
					t.Fatalf("archive = %+v", archives)
				}
				if cancelRequest {
					if mode != "deadline" {
						cancel()
					}
					<-ctx.Done()
				}
				if mode == "empty-error" {
					return callbackError
				}
				return nil
			})
			if mode == "empty-error" && err != callbackError {
				t.Fatalf("empty callback error = %v", err)
			}
			if mode == "deadline" && !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("deadline = %v", err)
			}
			if mode == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatalf("cancel = %v", err)
			}
			if mode == "commit" && err != nil {
				t.Fatal(err)
			}
			if _, err := r.Get("claim"); err != nil {
				t.Fatalf("call after %s: %v", mode, err)
			}
			local, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer local.Close()
			current, err := local.Get("claim")
			if err != nil {
				t.Fatal(err)
			}
			if (mode != "commit") != (current != nil) {
				t.Fatalf("cancel=%v: remaining row = %+v", cancelRequest, current)
			}
		})
	}
}

func TestRemoteCallbackPanicRollsBack(t *testing.T) {
	r, path := remoteTestRegistry(t)
	func() {
		defer func() {
			if recover() == nil {
				t.Error("callback did not panic")
			}
		}()
		r.WithHoldsFrozen(func([]Route) error { panic("parent panic") })
	}()
	local, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer local.Close()
	if err := local.Upsert(Route{Host: "after-panic", Kind: "instance"}); err != nil {
		t.Fatalf("lock remained held: %v", err)
	}
}

func TestRemoteReconnectAfterTransportDies(t *testing.T) {
	r, _ := remoteTestRegistry(t)
	if err := r.Upsert(Route{Host: "survives", Kind: "instance"}); err != nil {
		t.Fatal(err)
	}
	r.remote.output.Close()
	if _, err := r.Get("survives"); err == nil {
		t.Fatal("broken transport unexpectedly succeeded")
	}
	row, err := r.Get("survives")
	if err != nil || row == nil {
		t.Fatalf("reconnected read: %+v, %v", row, err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Get("survives"); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("closed registry reopened: %v", err)
	}
}

func TestRemoteCancellationDuringReconnect(t *testing.T) {
	r, _ := remoteTestRegistry(t)
	connect := r.remote.connect
	if err := r.remote.disconnect(); err != nil {
		t.Fatal(err)
	}
	r.remote.connect = func() (io.WriteCloser, io.ReadCloser, func() error, error) {
		requestR, requestW := io.Pipe()
		responseR, responseW := io.Pipe()
		return requestW, responseR, func() error {
			requestR.Close()
			responseW.Close()
			return nil
		}, nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	err := r.SetClaimHold(ctx, "unused", ClaimOwnership{}, "", "")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("startup cancellation = %v", err)
	}
	r.remote.connect = connect
	if _, err := r.Get("unused"); err != nil {
		t.Fatalf("call after startup cancellation: %v", err)
	}
}

func TestStatelessServingProjectionRemote(t *testing.T) {
	r, _ := remoteTestRegistry(t)
	if err := r.Upsert(Route{Host: "shop.example.com", Kind: "instance", Socket: "/run/shop.sock"}); err != nil {
		t.Fatal(err)
	}
	if err := r.SetServingMode("shop.example.com", "v2", true); err != nil {
		t.Fatal(err)
	}
	got, err := r.Get("shop.example.com")
	if err != nil || !got.Stateless || got.ServingVersion != "v2" || !got.Resident() {
		t.Fatalf("projection=%+v %v", got, err)
	}
	rows, err := r.ResidentInstances()
	if err != nil || len(rows) != 1 {
		t.Fatalf("residents=%v %v", rows, err)
	}
}

func TestFleetContextRemote(t *testing.T) {
	r, _ := remoteTestRegistry(t)
	fleetContextFixture(t, r)
	checkFleetContext(t, r)

	// A worker that never answers: the context must cancel the real call (the
	// pipe closes), not abandon a goroutine around an uncancellable one.
	connect := r.remote.connect
	if err := r.remote.disconnect(); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"GetFleet", "ListFleetBoxes"} {
		t.Run(method, func(t *testing.T) {
			requestR, requestW := io.Pipe()
			responseR, responseW := io.Pipe()
			received := make(chan remoteRequest, 1)
			parked := make(chan struct{})
			r.remote.connect = func() (io.WriteCloser, io.ReadCloser, func() error, error) {
				go func() {
					defer close(parked)
					if gob.NewEncoder(responseW).Encode(remoteResponse{}) != nil {
						return
					}
					var q remoteRequest
					if gob.NewDecoder(requestR).Decode(&q) == nil {
						received <- q
					}
					_, _ = io.Copy(io.Discard, requestR)
				}()
				return requestW, responseR, func() error { return nil }, nil
			}
			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
			defer cancel()
			done := make(chan error, 1)
			go func() {
				var err error
				if method == "GetFleet" {
					_, err = r.GetFleetContext(ctx, "production")
				} else {
					_, err = r.ListFleetBoxesContext(ctx, "production")
				}
				done <- err
			}()
			select {
			case err := <-done:
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("parked %s = %v", method, err)
				}
			case <-time.After(10 * time.Second):
				requestR.Close()
				responseW.Close()
				t.Fatalf("parked %s ignored its context", method)
			}
			select {
			case q := <-received:
				if q.Method != method || q.Deadline == 0 {
					t.Fatalf("request %+v carried no deadline", q)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("request never reached the worker")
			}
			select {
			case <-parked:
			case <-time.After(10 * time.Second):
				t.Fatal("parked worker stayed blocked after cancellation")
			}
			requestR.Close()
			responseW.Close()
		})
	}
	r.remote.connect = connect
	if f, err := r.GetFleet("production"); err != nil || f == nil || f.Bucket != "bucket" {
		t.Fatalf("legacy read after cancellation = %+v, %v", f, err)
	}
}

// A read queued behind another request on the same handle honours its own
// context while it waits for the slot, and the parked request it waited
// behind is neither disconnected nor disturbed.
func TestFleetContextRemoteQueued(t *testing.T) {
	r, _ := remoteTestRegistry(t)
	if err := r.remote.disconnect(); err != nil {
		t.Fatal(err)
	}
	requestR, requestW := io.Pipe()
	responseR, responseW := io.Pipe()
	defer requestR.Close()
	defer responseW.Close()
	release := make(chan struct{})
	entered := make(chan struct{})
	connects := 0
	r.remote.connect = func() (io.WriteCloser, io.ReadCloser, func() error, error) {
		connects++
		go func() {
			enc, dec := gob.NewEncoder(responseW), gob.NewDecoder(requestR)
			if enc.Encode(remoteResponse{}) != nil {
				return
			}
			for first := true; ; first = false {
				var q remoteRequest
				if dec.Decode(&q) != nil {
					return
				}
				if first {
					close(entered)
					<-release
				}
				if enc.Encode(remoteResponse{Fleet: &Fleet{Name: q.Name}}) != nil {
					return
				}
			}
		}()
		return requestW, responseR, func() error { return nil }, nil
	}
	parked := make(chan error, 1)
	go func() {
		f, err := r.GetFleet("production")
		if err == nil && (f == nil || f.Name != "production") {
			err = errors.New("parked request lost its answer")
		}
		parked <- err
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("first request never reached the worker")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	queued := make(chan error, 1)
	go func() {
		_, err := r.GetFleetContext(ctx, "queued")
		queued <- err
	}()
	select {
	case err := <-queued:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("queued read = %v", err)
		}
	case <-time.After(5 * time.Second):
		close(release)
		<-queued
		t.Fatal("queued read waited past its deadline behind another request")
	}
	close(release)
	if err := <-parked; err != nil {
		t.Fatalf("parked request: %v", err)
	}
	if f, err := r.GetFleet("after"); err != nil || f == nil || f.Name != "after" || connects != 1 {
		t.Fatalf("after release: %+v %v, connects=%d", f, err, connects)
	}
}

func TestRemoteInsertRouteDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// A stalled request already owns the pipe. Even queueing for
		// that pipe must be bounded by the insert deadline.
		c := &remoteClient{slot: make(chan struct{}, 1)}
		c.slot <- struct{}{}
		r := &Registry{remote: c}
		start := time.Now()
		if err := r.InsertRoute(Route{Host: "held.example.com"}); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("queued insert: %v", err)
		}
		if elapsed := time.Since(start); elapsed != 10*time.Second {
			t.Fatalf("insert waited %v", elapsed)
		}
	})
}
