package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Task 16 fix round 1 (Astra T16 R1, findings 1 to 5): each test fails
// without its fix.

// TestSigninWatchRedirectErrorsHideTheQuery (R1 #1): a redirect the client
// cannot parse, or a same-origin follow that fails, never puts the
// redirect's URL, with its query, in the watch's timeout report.
func TestSigninWatchRedirectErrorsHideTheQuery(t *testing.T) {
	const secret = "state=SECRET-sign-in-state"
	for _, c := range []struct {
		name, probe string
		serve       func(w http.ResponseWriter, r *http.Request)
	}{
		{"malformed Location", "", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "%zz/begin?"+secret)
			w.WriteHeader(http.StatusFound)
		}},
		{"failed same-origin follow", "/healthz", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/healthz" {
				http.Redirect(w, r, "/next?"+secret, http.StatusFound)
				return
			}
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				conn.Close()
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newSigninEdge(t, func(w http.ResponseWriter, r *http.Request, _ bool) { c.serve(w, r) })
			useSigninTLS(t, e.srv)
			var out bytes.Buffer
			err := watchVersion(&out, []watchTarget{{Host: swHost, Origin: e.srv.URL, Probe: c.probe, Signin: true, Gated: true,
				Cookie: "__Host-carlos_signin=" + signinTestPass}}, swVer, 300*time.Millisecond, 50*time.Millisecond, nil)
			if err == nil {
				t.Fatal("the watch went live through a broken redirect")
			}
			if strings.Contains(err.Error()+out.String(), "SECRET") {
				t.Fatalf("the report carries the redirect's query:\n%v\n%s", err, out.String())
			}
			if !strings.Contains(err.Error(), swHost+": could not follow the redirect") {
				t.Fatalf("the report does not say why: %v", err)
			}
		})
	}
}

// TestSigninWatchPendingClearWithNoGateFields (R1 #2): a pending clear the
// finisher has half done shows no gate fields, only signin_state pending; it
// is not watched as an open host.
func TestSigninWatchPendingClearWithNoGateFields(t *testing.T) {
	open := false
	r := newSigninRig(t, swVer, []apiInstanceRecord{{Host: swHost, Channel: swChannel, Kind: "static", Gated: &open, SigninState: "pending"}}, passAnswer)
	e := newSigninEdge(t, func(w http.ResponseWriter, _ *http.Request, _ bool) { w.Header().Set("X-Carlos-Version", swVer) })
	pointWatchAt(t, e)
	out := staticSigninDeploy(t, "5s")
	if want := swHost + ": the sign-in gate is still switching; this host is not watched"; !strings.Contains(out, want) {
		t.Errorf("output lacks %q:\n%s", want, out)
	}
	if e.hits.Load() != 0 || r.signinAsks.Load() != 0 {
		t.Errorf("edge asked %d times, signin-pass %d; want neither", e.hits.Load(), r.signinAsks.Load())
	}
}

// TestSigninWatchTerminalRefusalDrops (R1 #3): a refusal no retry can mend
// (403, 404, 409) drops the host at once with the reviewed line, on the
// static watch after a transient fetch and on both rollout paths, instead of
// keeping it until the deadline.
func TestSigninWatchTerminalRefusalDrops(t *testing.T) {
	const cause = "sign-in gates need the lifetimes record mode"
	refused := swHost + " has a sign-in gate and the console could not give the watch a pass: " + string(reasonCannotIssue) +
		"\n  " + swVer + " is on " + swChannel + ". its version can't be checked from outside, so this host is not watched"
	service := " has a sign-in gate, which lets in people only, so a deploy credential cannot watch it\n  " +
		swVer + " is on " + swChannel + ". its version can't be checked from outside, so this host is not watched"
	const people = "a sign-in gate lets in people only, so a deploy credential cannot get a pass for it"

	t.Run("static, 503 then 409", func(t *testing.T) {
		r := newSigninRig(t, swVer, []apiInstanceRecord{signinRec(swHost, swChannel, "static", "on")},
			errAnswer(http.StatusServiceUnavailable, "the console is starting. try again in a minute", "1"),
			errAnswer(http.StatusConflict, cause, ""))
		e := versionEdge(t, swVer)
		pointWatchAt(t, e)
		start := time.Now()
		out := staticSigninDeploy(t, "20s")
		if !strings.Contains(out, refused) || r.signinAsks.Load() != 2 {
			t.Errorf("signin-pass asked %d times (want 2); output lacks the refusal:\n%s", r.signinAsks.Load(), out)
		}
		if took := time.Since(start); took > 10*time.Second || e.hits.Load() != 0 {
			t.Errorf("took %s with %d edge requests; want the host dropped at the 409", took, e.hits.Load())
		}
	})
	t.Run("rollout fallback, 403", func(t *testing.T) {
		newSigninRig(t, swVer, []apiInstanceRecord{signinRec(swHost, swChannel, "", "on")},
			errAnswer(http.StatusForbidden, people, ""))
		e := versionEdge(t, swVer)
		pointWatchAt(t, e)
		start := time.Now()
		out := instanceSigninDeploy(t, "10s")
		if !strings.Contains(out, swHost+service) {
			t.Errorf("output lacks the people-only line:\n%s", out)
		}
		if took := time.Since(start); took > 5*time.Second || e.hits.Load() != 0 {
			t.Errorf("took %s with %d edge requests; want the host dropped at the 403", took, e.hits.Load())
		}
	})
	t.Run("rollout followed, 403", func(t *testing.T) {
		console := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case strings.HasSuffix(r.URL.Path, "/signin-pass"):
				w.WriteHeader(http.StatusForbidden)
				json.NewEncoder(w).Encode(map[string]string{"error": people})
			case strings.HasSuffix(r.URL.Path, "/instances"):
				json.NewEncoder(w).Encode(map[string]any{"instances": []apiInstanceRecord{
					rec("b.test", &apiRollout{Box: "x1", Installed: B, Serving: B, Awake: true, SchedulerIdle: true}),
					rec("c.test", nil),
				}})
			default:
				http.NotFound(w, r)
			}
		}))
		defer console.Close()
		bOrigin, _ := hitServer(t)
		cOrigin, cHits := hitServer(t)
		sess := &apiSession{c: newConsoleClient(console.URL, "tok"), console: console.URL}
		rw := newDeployWatch(context.Background(), sess, apiAcct{Seg: "acme"}, "shop", B, swChannel, "", 5*time.Second,
			map[string]gateDoor{"c.test": doorSignin})
		var out bytes.Buffer
		rw.w, rw.onURL, rw.diag = &out, nil, nil
		start := time.Now()
		err := rw.run([]watchTarget{{Host: "b.test", Origin: bOrigin}, {Host: "c.test", Origin: cOrigin}})
		if err != nil || !strings.Contains(out.String(), "c.test has a sign-in gate, which lets in people only") {
			t.Errorf("err %v; output lacks the people-only line:\n%s", err, out.String())
		}
		if took := time.Since(start); took > 3*time.Second || cHits.Load() != 0 {
			t.Errorf("took %s with %d requests to c.test; want it dropped at the 403", took, cHits.Load())
		}
	})
}

// TestSigninWatchPassFetchBoundedByDeadline (R1 #4): a pass fetch asked
// again inside the watch ends at its deadline, none starts after it, and a
// pass that would come later does not count. The watch times out, so the
// deploy runs in a child.
func TestSigninWatchPassFetchBoundedByDeadline(t *testing.T) {
	if signinChild(t) {
		return
	}
	var mu sync.Mutex
	var starts []time.Time
	var lateWrites atomic.Int64
	note := func() {
		mu.Lock()
		starts = append(starts, time.Now())
		mu.Unlock()
	}
	r := newSigninRig(t, swVer, []apiInstanceRecord{signinRec(swHost, swChannel, "static", "on")},
		func(w http.ResponseWriter, req *http.Request) {
			note()
			errAnswer(http.StatusServiceUnavailable, "the console is starting. try again in a minute", "1")(w, req)
		},
		func(w http.ResponseWriter, req *http.Request) {
			note()
			select {
			case <-req.Context().Done():
			case <-time.After(6 * time.Second):
				lateWrites.Add(1)
				passAnswer(w, req)
			}
		})
	e := versionEdge(t, swVer)
	args := []string{"-app", swApp, "-account", "ops", "-kind", "static", "-version", swVer,
		"-channel", swChannel, "-host", swHost, "-timeout", "3s", signinSite(t)}
	out, err := runSigninChild(t, "TestSigninWatchPassFetchBoundedByDeadline", e, args)
	if err == nil || strings.Contains(string(out), "live https://") {
		t.Fatalf("a pass that came after the deadline counted:\n%s", out)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(starts) < 2 {
		t.Fatalf("signin-pass asked %d times, want a retry inside the watch:\n%s", len(starts), out)
	}
	for _, s := range starts[1:] {
		if s.Sub(starts[0]) > 3*time.Second+700*time.Millisecond {
			t.Errorf("a fetch started %s after the first, past the 3s watch", s.Sub(starts[0]))
		}
	}
	_ = r
}

// TestSigninWatchAllPendingAsksNoList (R1 #5): when every target is pending
// the rollout watch returns at once, without asking the console's list,
// which here would fail.
func TestSigninWatchAllPendingAsksNoList(t *testing.T) {
	var lists atomic.Int64
	console := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lists.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
		io.WriteString(w, `{"error":"could not list instances"}`)
	}))
	defer console.Close()
	captureStdout(t)
	sess := &apiSession{c: newConsoleClient(console.URL, "tok"), console: console.URL}
	err := watchDeployed(context.Background(), sess, apiAcct{Seg: "acme"}, "shop", B, swChannel,
		[]watchTarget{{Host: swHost, Origin: "http://127.0.0.1:1"}}, map[string]gateDoor{swHost: doorPending}, "", time.Second)
	if err != nil || lists.Load() != 0 {
		t.Fatalf("err %v after %d console requests; want nil and none", err, lists.Load())
	}
}
