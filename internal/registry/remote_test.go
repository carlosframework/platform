package registry

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func remoteTestRegistry(t *testing.T) (*Registry, string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("in-process transport fixture must not open service files as root; credential tests use a dropped child")
	}
	path := filepath.Join(t.TempDir(), "registry.db")
	requestR, requestW := io.Pipe()
	responseR, responseW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := ServeRemote(path, requestR, responseW)
		requestR.Close()
		responseW.Close()
		done <- err
	}()
	r, err := OpenRemote(path, requestW, responseR, func() error { return <-done })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r, path
}

func TestRemoteRegistryRoundTrip(t *testing.T) {
	r, _ := remoteTestRegistry(t)
	route := Route{Host: "remote.example.com", Kind: "instance", Status: "ready"}
	if err := r.Upsert(route); err != nil {
		t.Fatal(err)
	}
	if err := r.SetVersions(route.Host, "v2", "v1"); err != nil {
		t.Fatal(err)
	}
	got, err := r.Get(route.Host)
	if err != nil || got == nil || got.Version != "v2" || got.PrevVersion != "v1" {
		t.Fatalf("route = %+v, %v", got, err)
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
	for _, mode := range []string{"commit", "cancel", "empty-error"} {
		t.Run(mode, func(t *testing.T) {
			cancelRequest := mode == "cancel"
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
			defer cancel()
			err = r.RetireClaimRows(ctx, "journal", []ClaimRow{{Kind: "route", Host: "claim", Ownership: owner}}, func(archives []ClaimRowArchive) error {
				if len(archives) != 1 || archives[0].Row.Ownership != owner {
					t.Fatalf("archive = %+v", archives)
				}
				if cancelRequest {
					cancel()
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
			if cancelRequest && !errors.Is(err, context.Canceled) {
				t.Fatalf("cancel = %v", err)
			}
			if mode == "commit" && err != nil {
				t.Fatal(err)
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
