package main

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The deploy watch on a sign-in app (#852; sign-in gate spec §7), driven in
// process as the deploy tests drive it: runDeploy and runCanaryDeploy over a
// stand-in console (deployFakeConsole's doors plus the two pass doors) and a
// stand-in edge, both TLS servers under httptest's CA, which useSigninTLS
// makes the default transport trust, so the console client and the watch
// client both reach them as they would reach the real ones.

const signinTestPass = "eyJ2IjoxfQ.c2lnbmVk" // a pass's shape: two base64url parts

// useSigninTLS replaces http.DefaultTransport, for the test, with a clone
// that trusts the stand-ins' certificate.
func useSigninTLS(t *testing.T, srv *httptest.Server) {
	t.Helper()
	orig := http.DefaultTransport
	tr := orig.(*http.Transport).Clone()
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	tr.TLSClientConfig = &tls.Config{RootCAs: pool}
	http.DefaultTransport = tr
	t.Cleanup(func() { http.DefaultTransport = orig })
}

// signinRig is the stand-in console: answers are the watch door's answers in
// turn, the last repeated; the legacy gate-pass door answers a sign-in row
// as the real one does, 409, which an older CLI read as "gate open".
type signinRig struct {
	fc                   *deployFakeConsole
	console              *httptest.Server
	answers              []func(w http.ResponseWriter, r *http.Request)
	signinAsks, gateAsks atomic.Int64
}

func newSigninRig(t *testing.T, ver string, recs []apiInstanceRecord, answers ...func(w http.ResponseWriter, r *http.Request)) *signinRig {
	t.Helper()
	useTempCredentials(t)
	clearDeploymentEnv(t)
	r := &signinRig{fc: newDeployFakeConsole(t, ver), answers: answers}
	r.fc.setInstances(recs)
	r.fc.mu.Lock()
	r.fc.mintDomain = "oncarlos.test"
	r.fc.mu.Unlock()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/cli/apps/{account}/{app}/instances/{host}/signin-pass", func(w http.ResponseWriter, req *http.Request) {
		r.fc.record(req)
		n := int(r.signinAsks.Add(1))
		r.answers[min(n, len(r.answers))-1](w, req)
	})
	mux.HandleFunc("POST /api/cli/apps/{account}/{app}/instances/{host}/gate-pass", func(w http.ResponseWriter, req *http.Request) {
		r.fc.record(req)
		r.gateAsks.Add(1)
		w.WriteHeader(http.StatusConflict)
		io.WriteString(w, `{"error":"this host has a sign-in gate"}`)
	})
	mux.Handle("/", r.fc.ts.Config.Handler)
	r.console = httptest.NewTLSServer(mux)
	t.Cleanup(r.console.Close)
	useSigninTLS(t, r.console)
	credFile, err := loadCredentials()
	if err != nil {
		t.Fatal(err)
	}
	credFile.put(credential{Console: r.console.URL, Address: "paul@keymail.dev", Token: "cli-token",
		ExpiresAt: time.Now().Add(time.Hour)})
	if err := credFile.save(); err != nil {
		t.Fatal(err)
	}
	return r
}

func passAnswer(w http.ResponseWriter, _ *http.Request) {
	json.NewEncoder(w).Encode(map[string]string{"name": "__Host-carlos_signin", "value": signinTestPass,
		"expires": time.Now().Add(15 * time.Minute).UTC().Format(time.RFC3339)})
}

func errAnswer(status int, msg, retryAfter string) func(w http.ResponseWriter, r *http.Request) {
	return func(w http.ResponseWriter, _ *http.Request) {
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(map[string]string{"error": msg})
	}
}

func signinRec(host, channel, kind, state string) apiInstanceRecord {
	gated := true
	return apiInstanceRecord{Host: host, Channel: channel, Kind: kind, Gated: &gated, GateKind: "signin", SigninState: state}
}

// signinEdge is a stand-in edge for a sign-in host: the version only to a
// request carrying the pass, otherwise the sign-in redirect, with no version.
type signinEdge struct {
	srv  *httptest.Server
	hits atomic.Int64
}

func newSigninEdge(t *testing.T, serve func(w http.ResponseWriter, r *http.Request, passed bool)) *signinEdge {
	t.Helper()
	e := &signinEdge{}
	e.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.hits.Add(1)
		c, err := r.Cookie("__Host-carlos_signin")
		serve(w, r, err == nil && c.Value == signinTestPass)
	}))
	t.Cleanup(e.srv.Close)
	return e
}

func versionEdge(t *testing.T, ver string) *signinEdge {
	return newSigninEdge(t, func(w http.ResponseWriter, r *http.Request, passed bool) {
		if !passed {
			http.Redirect(w, r, "/.carlos/signin/begin", http.StatusFound)
			return
		}
		w.Header().Set("X-Carlos-Version", ver)
	})
}

func pointWatchAt(t *testing.T, e *signinEdge) {
	t.Helper()
	orig := watchOrigin
	watchOrigin = func(string) string { return e.srv.URL }
	t.Cleanup(func() { watchOrigin = orig })
}

func signinSite(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func signinBinary(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "app")
	if err := os.WriteFile(bin, []byte("ELF-ish"), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin
}

const (
	swApp     = "sitely"
	swHost    = "sitely.example.test"
	swChannel = "canary/site"
	swVer     = "sha0002"
)

// staticSigninDeploy runs a static deploy of swVer to swHost.
func staticSigninDeploy(t *testing.T, timeout string) string {
	t.Helper()
	buf := captureStdout(t)
	runDeploy([]string{"-app", swApp, "-account", "ops", "-kind", "static", "-version", swVer,
		"-channel", swChannel, "-host", swHost, "-timeout", timeout, signinSite(t)})
	return buf.String()
}

// instanceSigninDeploy runs an instance deploy of swVer: the rollout
// watch, which falls back to the URL watch as no box reports.
func instanceSigninDeploy(t *testing.T, timeout string) string {
	t.Helper()
	buf := captureStdout(t)
	runDeploy([]string{"-app", swApp, "-account", "ops", "-version", swVer,
		"-channel", swChannel, "-timeout", timeout, signinBinary(t)})
	return buf.String()
}

var signinPassLine = swHost + " has a sign-in gate. the watch checks the version with a 15-minute pass from the console"

// TestSigninWatchUsesSigninPass: a sign-in host's pass comes from the
// signin-pass door, never the legacy one, and the watch reads the version
// through the gate with it: deploy (static), canary and rollout.
func TestSigninWatchUsesSigninPass(t *testing.T) {
	check := func(t *testing.T, r *signinRig, e *signinEdge, out, host string) {
		t.Helper()
		if r.signinAsks.Load() == 0 || r.gateAsks.Load() != 0 {
			t.Errorf("signin-pass asked %d times, gate-pass %d; want signin-pass only", r.signinAsks.Load(), r.gateAsks.Load())
		}
		if !strings.Contains(out, "live https://"+host) {
			t.Errorf("the watch never saw %s live:\n%s", host, out)
		}
		if e.hits.Load() == 0 {
			t.Error("the edge was never asked")
		}
	}
	t.Run("deploy", func(t *testing.T) {
		r := newSigninRig(t, swVer, []apiInstanceRecord{signinRec(swHost, swChannel, "static", "on")}, passAnswer)
		e := versionEdge(t, swVer)
		pointWatchAt(t, e)
		out := staticSigninDeploy(t, "10s")
		check(t, r, e, out, swHost)
		if !strings.Contains(out, signinPassLine) {
			t.Errorf("output lacks %q:\n%s", signinPassLine, out)
		}
	})
	t.Run("rollout", func(t *testing.T) {
		r := newSigninRig(t, swVer, []apiInstanceRecord{signinRec(swHost, swChannel, "", "on")}, passAnswer)
		e := versionEdge(t, swVer)
		pointWatchAt(t, e)
		check(t, r, e, instanceSigninDeploy(t, "10s"), swHost)
	})
	t.Run("canary", func(t *testing.T) {
		const host = "probe-titogo.oncarlos.test"
		r := newSigninRig(t, swVer, []apiInstanceRecord{signinRec(host, "canary/probe", "", "on")}, passAnswer)
		e := versionEdge(t, swVer)
		pointWatchAt(t, e)
		buf := captureStdout(t)
		runCanaryDeploy([]string{"-app", "titogo", "-account", "ops", "-name", "probe", "-version", swVer,
			"-timeout", "10s", signinBinary(t)})
		out := buf.String()
		check(t, r, e, out, host)
		if want := host + " has a sign-in gate. the watch checks the version"; !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	})
}

// TestSigninWatch409IsNotOpen: the watch door's 409 carries a cause, which
// the watch replaces with its fixed reason (ruling R21), and the host is not
// watched, never read as a gate that has gone (an older
// CLI's reading of the legacy door's 409, which timed out on the gate).
func TestSigninWatch409IsNotOpen(t *testing.T) {
	const cause = "sign-in gates need the lifetimes record mode"
	r := newSigninRig(t, swVer, []apiInstanceRecord{signinRec(swHost, swChannel, "static", "on")},
		errAnswer(http.StatusConflict, cause, ""))
	e := versionEdge(t, swVer)
	pointWatchAt(t, e)
	out := staticSigninDeploy(t, "10s")
	want := swHost + " has a sign-in gate and the console could not give the watch a pass: " + string(reasonCannotIssue) +
		"\n  " + swVer + " is on " + swChannel + ". its version can't be checked from outside, so this host is not watched"
	if !strings.Contains(out, want) {
		t.Errorf("output lacks %q:\n%s", want, out)
	}
	if e.hits.Load() != 0 || r.gateAsks.Load() != 0 {
		t.Errorf("edge asked %d times, gate-pass %d; want neither", e.hits.Load(), r.gateAsks.Load())
	}
}

// TestSigninWatchPendingNotWatched: while a change is pending no door
// issues, so neither is asked and the host is not watched; both a pending
// clear (gate_kind signin) and a pending set over a password gate.
func TestSigninWatchPendingNotWatched(t *testing.T) {
	want := swHost + ": the sign-in gate is still switching; this host is not watched"
	for _, c := range []struct {
		name   string
		rec    apiInstanceRecord
		deploy func(*testing.T, string) string
	}{
		{"static, pending clear", signinRec(swHost, swChannel, "static", "pending"), staticSigninDeploy},
		{"rollout, pending set", func() apiInstanceRecord {
			r := signinRec(swHost, swChannel, "", "pending")
			r.GateKind = "password"
			return r
		}(), instanceSigninDeploy},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newSigninRig(t, swVer, []apiInstanceRecord{c.rec}, passAnswer)
			e := versionEdge(t, swVer)
			pointWatchAt(t, e)
			out := c.deploy(t, "5s")
			if !strings.Contains(out, want) {
				t.Errorf("output lacks %q:\n%s", want, out)
			}
			if r.signinAsks.Load() != 0 || r.gateAsks.Load() != 0 || e.hits.Load() != 0 {
				t.Errorf("signin-pass %d, gate-pass %d, edge %d; want none", r.signinAsks.Load(), r.gateAsks.Load(), e.hits.Load())
			}
		})
	}
}

// TestSigninWatchServiceCredential403: the door lets in people only, and a
// deploy credential's 403 drops the host with the reviewed line.
func TestSigninWatchServiceCredential403(t *testing.T) {
	r := newSigninRig(t, swVer, []apiInstanceRecord{signinRec(swHost, swChannel, "static", "on")},
		errAnswer(http.StatusForbidden, "a sign-in gate lets in people only, so a deploy credential cannot get a pass for it", ""))
	e := versionEdge(t, swVer)
	pointWatchAt(t, e)
	out := staticSigninDeploy(t, "10s")
	want := swHost + " has a sign-in gate, which lets in people only, so a deploy credential cannot watch it\n  " +
		swVer + " is on " + swChannel + ". its version can't be checked from outside, so this host is not watched"
	if !strings.Contains(out, want) {
		t.Errorf("output lacks %q:\n%s", want, out)
	}
	if e.hits.Load() != 0 || r.signinAsks.Load() != 1 {
		t.Errorf("edge %d, signin-pass %d; want 0 and 1", e.hits.Load(), r.signinAsks.Load())
	}
}

// TestSigninWatchStartingRetries: a console still starting answers 503
// with Retry-After; the static watch keeps the host, asks again when the
// console said to, and sees the version before its deadline.
func TestSigninWatchStartingRetries(t *testing.T) {
	r := newSigninRig(t, swVer, []apiInstanceRecord{signinRec(swHost, swChannel, "static", "on")},
		errAnswer(http.StatusServiceUnavailable, "the console is starting. try again in a minute", "1"), passAnswer)
	e := versionEdge(t, swVer)
	pointWatchAt(t, e)
	out := staticSigninDeploy(t, "20s")
	if want := "the console is starting, so the sign-in pass for " + swHost + " is not ready yet. asking again in a minute"; !strings.Contains(out, want) {
		t.Errorf("output lacks %q:\n%s", want, out)
	}
	if !strings.Contains(out, "live https://"+swHost) || r.signinAsks.Load() != 2 {
		t.Errorf("signin-pass asked %d times (want 2), and the host must go live:\n%s", r.signinAsks.Load(), out)
	}
}

// TestSigninWatchRedirectSameOrigin: in path mode the watch follows a
// redirect to the exact original https origin, the pass with it.
func TestSigninWatchRedirectSameOrigin(t *testing.T) {
	newSigninRig(t, swVer, []apiInstanceRecord{signinRec(swHost, swChannel, "", "on")}, passAnswer).fc.setShipProbe("/healthz")
	var followed atomic.Bool
	e := newSigninEdge(t, func(w http.ResponseWriter, r *http.Request, passed bool) {
		switch {
		case r.URL.Path == "/healthz":
			http.Redirect(w, r, "/healthz/now", http.StatusFound)
		case r.URL.Path == "/healthz/now" && passed:
			followed.Store(true)
			io.WriteString(w, "ok "+swVer)
		default:
			http.Redirect(w, r, "/.carlos/signin/begin", http.StatusFound)
		}
	})
	pointWatchAt(t, e)
	out := instanceSigninDeploy(t, "10s")
	if !followed.Load() || !strings.Contains(out, "live https://"+swHost) {
		t.Fatalf("the watch must follow a same-origin redirect with its pass:\n%s", out)
	}
}

// TestSigninWatchHeaderModeOnRedirect: in header mode the watch stops at the
// first redirect and reads the version on it: here only that redirect
// carries the version, and where it points answers nothing.
func TestSigninWatchHeaderModeOnRedirect(t *testing.T) {
	newSigninRig(t, swVer, []apiInstanceRecord{signinRec(swHost, swChannel, "static", "on")}, passAnswer)
	var past atomic.Int64
	e := newSigninEdge(t, func(w http.ResponseWriter, r *http.Request, passed bool) {
		if r.URL.Path != "/" {
			past.Add(1)
			http.NotFound(w, r)
			return
		}
		if passed {
			w.Header().Set("X-Carlos-Version", swVer)
		}
		http.Redirect(w, r, "/home", http.StatusFound)
	})
	pointWatchAt(t, e)
	out := staticSigninDeploy(t, "10s")
	if !strings.Contains(out, "live https://"+swHost) || past.Load() != 0 {
		t.Fatalf("followed past the redirect %d times; want the version read on it:\n%s", past.Load(), out)
	}
}

// TestSigninWatchRedirectCrossOrigin: a redirect to another origin is never
// followed, in either mode, so the pass never reaches it, and the watch
// says why it could not read the version. The watch times out, which ends
// runDeploy with log.Fatal, so the deploy runs in a child of this test.
func TestSigninWatchRedirectCrossOrigin(t *testing.T) {
	if signinChild(t) {
		return
	}
	for _, mode := range []string{"header", "path"} {
		t.Run(mode, func(t *testing.T) {
			r := newSigninRig(t, swVer, []apiInstanceRecord{signinRec(swHost, swChannel, "", "on")}, passAnswer)
			if mode == "path" {
				r.fc.setShipProbe("/healthz")
			}
			var mu sync.Mutex
			var cookies []string
			other := newSigninEdge(t, func(w http.ResponseWriter, r *http.Request, passed bool) {
				mu.Lock()
				cookies = append(cookies, r.Header.Get("Cookie"))
				mu.Unlock()
				w.Header().Set("X-Carlos-Version", swVer)
				io.WriteString(w, "ok "+swVer)
			})
			e := newSigninEdge(t, func(w http.ResponseWriter, r *http.Request, passed bool) {
				http.Redirect(w, r, other.srv.URL+r.URL.Path, http.StatusFound)
			})
			args := []string{"-app", swApp, "-account", "ops", "-version", swVer, "-channel", swChannel,
				"-timeout", "3s", signinBinary(t)}
			out, err := runSigninChild(t, "TestSigninWatchRedirectCrossOrigin", e, args)
			if err == nil {
				t.Fatalf("the deploy succeeded through a cross-origin redirect:\n%s", out)
			}
			want := swHost + " redirected to another site. the watch does not take its sign-in pass to another site, so the version could not be read there"
			if !strings.Contains(string(out), want) {
				t.Errorf("output lacks %q:\n%s", want, out)
			}
			if other.hits.Load() != 0 {
				mu.Lock()
				t.Errorf("the other origin was asked %d times (cookies %q)", other.hits.Load(), cookies)
				mu.Unlock()
			}
			if e.hits.Load() == 0 {
				t.Errorf("the record host was never asked:\n%s", out)
			}
		})
	}
}

// signinChild is the child half of a test whose deploy must end in
// log.Fatal: it runs runDeploy against the parent's stand-ins and reports
// true when it did.
func signinChild(t *testing.T) bool {
	edge := os.Getenv("SIGNIN_WATCH_CHILD_EDGE")
	if edge == "" {
		return false
	}
	probe := httptest.NewTLSServer(http.NotFoundHandler())
	useSigninTLS(t, probe)
	probe.Close()
	watchOrigin = func(string) string { return edge }
	runDeploy(strings.Split(os.Getenv("SIGNIN_WATCH_CHILD_ARGS"), "\x1f"))
	return true
}

// runSigninChild runs test again as a child that deploys with args,
// watching e.
func runSigninChild(t *testing.T, test string, e *signinEdge, args []string) ([]byte, error) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^"+test+"$", "-test.count=1")
	cmd.Env = append(os.Environ(), "SIGNIN_WATCH_CHILD_EDGE="+e.srv.URL,
		"SIGNIN_WATCH_CHILD_ARGS="+strings.Join(args, "\x1f"))
	return cmd.CombinedOutput()
}
