package host

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// instanceForTest serves h on a unix socket, the way an exec instance
// listens, and returns the route that names it.
func instanceForTest(t *testing.T, h http.HandlerFunc) registry.Route {
	t.Helper()
	dir, err := os.MkdirTemp("", "s1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "i.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: h}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })
	return registry.Route{Host: p1Host, Kind: "instance", Hibernate: true, Status: "ready", Socket: sock}
}

// wakeThenProxy is an activator that wakes and hands the request to the
// probe's proxy, as Service.ServeScheduled does for an awake instance.
func wakeThenProxy(w http.ResponseWriter, r *http.Request, _ registry.Route, proxy http.Handler) bool {
	proxy.ServeHTTP(w, r)
	return true
}

// S1 must prove the instance itself answered, in full, with a 2xx, within
// its deadline (Task 14 review finding 4).
func TestS1ProbeNeedsTheInstanceItself(t *testing.T) {
	ctx := context.Background()
	answer := func(code int) registry.Route {
		return instanceForTest(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Host != p1Host || r.URL.Path != "/ready" {
				w.WriteHeader(http.StatusTeapot)
				return
			}
			w.WriteHeader(code)
			w.Write([]byte("ok"))
		})
	}
	if c := probeInstance(ctx, wakeThenProxy, answer(200), "/ready"); !c.OK {
		t.Fatalf("a 200 from the instance: %+v", c)
	}
	if c := probeInstance(ctx, wakeThenProxy, answer(204), "/ready"); !c.OK {
		t.Fatalf("a 204 from the instance: %+v", c)
	}
	for name, code := range map[string]int{"redirect": 302, "password gate": 401, "server error": 503, "not found": 404} {
		if c := probeInstance(ctx, wakeThenProxy, answer(code), "/ready"); c.OK || c.Reason != s1NoAnswer(p1Host) {
			t.Errorf("%s (%d) from the instance passed S1: %+v", name, code, c)
		}
	}

	// Answers that never reached the instance: the edge's unknown-host
	// fallback redirect, a gate's 401 and even a 200 written by the
	// activator itself (a fenced or refused wake) all fail.
	rt := answer(200)
	for name, wake := range map[string]func(http.ResponseWriter, *http.Request, registry.Route, http.Handler) bool{
		"fallback redirect": func(w http.ResponseWriter, r *http.Request, _ registry.Route, _ http.Handler) bool {
			http.Redirect(w, r, "https://example.com/", http.StatusFound)
			return true
		},
		"password gate": func(w http.ResponseWriter, _ *http.Request, _ registry.Route, _ http.Handler) bool {
			w.WriteHeader(http.StatusUnauthorized)
			return true
		},
		"a 200 not from the instance": func(w http.ResponseWriter, _ *http.Request, _ registry.Route, _ http.Handler) bool {
			w.WriteHeader(http.StatusOK)
			return true
		},
	} {
		if c := probeInstance(ctx, wake, rt, "/ready"); c.OK {
			t.Errorf("%s passed S1", name)
		}
	}

	// 200 headers, part of a body, then nothing until the deadline.
	slow := instanceForTest(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusOK)
		w.Write([]byte("partial"))
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	})
	short, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
	defer cancel()
	if c := probeInstance(short, wakeThenProxy, slow, "/ready"); c.OK {
		t.Fatal("a partial 200 that ran out its deadline passed S1")
	}

	// The instance answered in time, but the wake held the probe past its
	// deadline: the probe expired, so S1 fails.
	late, cancelLate := context.WithTimeout(ctx, 200*time.Millisecond)
	defer cancelLate()
	overrun := func(w http.ResponseWriter, r *http.Request, rt registry.Route, proxy http.Handler) bool {
		proxy.ServeHTTP(w, r)
		<-r.Context().Done()
		return true
	}
	if c := probeInstance(late, overrun, answer(200), "/ready"); c.OK {
		t.Fatal("a probe that ran out its deadline passed S1")
	}

	// A route the activator does not manage is asked directly.
	notManaged := func(http.ResponseWriter, *http.Request, registry.Route, http.Handler) bool { return false }
	if c := probeInstance(ctx, notManaged, answer(200), "/ready"); !c.OK {
		t.Fatalf("an always-on instance: %+v", c)
	}
}

// The declared readiness path reaches the instance as declared: an escaped
// slash stays escaped (Task 14 re-review), so an app that tells
// /ready%2Fcheck from /ready/check is asked the one it declared.
func TestS1ProbeSendsTheDeclaredPathVerbatim(t *testing.T) {
	var got []string
	rt := instanceForTest(t, func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.RequestURI)
		w.WriteHeader(http.StatusOK)
	})
	for _, path := range []string{"/ready%2Fcheck", "/ready?probe=a%2Fb", "/plain"} {
		got = nil
		if c := probeInstance(context.Background(), wakeThenProxy, rt, path); !c.OK {
			t.Fatalf("%s: %+v", path, c)
		}
		if len(got) != 1 || got[0] != path {
			t.Fatalf("declared %q, the instance received %q", path, got)
		}
	}
}
