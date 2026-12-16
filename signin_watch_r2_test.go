package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Task 16 fix rounds 2 and 3 (Astra T16 R2, R3; Paul's rulings R20, R21):
// what the watch says about a sign-in host is a member of a closed set of
// fixed lines and reasons, never console text, a URL, a path, a header, a
// body or an error's text; and canary claims live only what its watch saw
// live.

const r3Secret = "SECRET-sign-in-state"

// r3ConsoleTexts are console error texts carrying the secret: in a URL
// query, after an apostrophe inside the query, percent-encoded, and bare.
var r3ConsoleTexts = []string{
	"see https://console.test/help?state=" + r3Secret,
	"it's at https://console.test/x?a=1'b&tok=" + r3Secret,
	"see /x%3Ftok%3D" + r3Secret,
	"refused: " + r3Secret,
}

// signinOutputCheck holds output to the closed set. Every line saying
// "sign-in", every timeout line for a host ("  <host>: <diag>") and every
// continuation of a two-line sign-in line must be one of signinLines over
// the hosts, versions and channels given, a status number and the fixed
// reasons; a sign-in host's timeout line is never followed by a wake
// reason; and the secret appears nowhere.
func signinOutputCheck(t *testing.T, all string, hosts, vers, chans []string) {
	t.Helper()
	if strings.Contains(all, r3Secret) {
		t.Fatalf("the secret reached the output:\n%s", all)
	}
	alt := func(vals []string) string {
		q := make([]string, len(vals))
		for i, v := range vals {
			q[i] = regexp.QuoteMeta(v)
		}
		return "(?:" + strings.Join(q, "|") + ")"
	}
	var reasons []string
	for _, r := range signinReasons {
		reasons = append(reasons, string(r))
	}
	slot := alt(append(append(append(append(append([]string{}, hosts...), vers...), chans...), reasons...), signinOtherSite))
	var members []*regexp.Regexp
	for _, l := range signinLines {
		for _, part := range strings.Split(strings.TrimSuffix(l, "\n"), "\n") {
			if part == "%s" { // a bare fixed reason
				members = append(members, regexp.MustCompile("^"+alt(reasons)+"$"))
				continue
			}
			re := strings.ReplaceAll(regexp.QuoteMeta(part), "%s", slot)
			members = append(members, regexp.MustCompile("^"+strings.ReplaceAll(re, "%d", `\d{3}`)+"$"))
		}
	}
	member := func(s string) bool {
		for _, m := range members {
			if m.MatchString(s) {
				return true
			}
		}
		return false
	}
	timeoutLine := regexp.MustCompile(`^  ` + alt(hosts) + `: (.*)$`)
	lines := strings.Split(all, "\n")
	for i, l := range lines {
		if m := timeoutLine.FindStringSubmatch(l); m != nil {
			if !member(m[1]) {
				t.Errorf("timeout reason %q is not in the closed set", m[1])
			}
			if i+1 < len(lines) && strings.HasPrefix(lines[i+1], "      ") {
				t.Errorf("a sign-in host's timeout line is followed by %q", lines[i+1])
			}
			continue
		}
		if strings.Contains(l, "sign-in") || i > 0 && strings.Contains(lines[i-1], "sign-in") && strings.HasPrefix(l, "  ") {
			if !member(strings.TrimSpace(l)) && !member(l) {
				t.Errorf("sign-in line %q is not in the closed set", l)
			}
		}
	}
}

// r3Console is a stand-in console for the watch: the instance list
// (scripted, the last repeated) and the watch door's answer.
func r3Console(t *testing.T, pass func(w http.ResponseWriter), lists ...string) *apiSession {
	t.Helper()
	var n atomic.Int64
	console := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/signin-pass"):
			pass(w)
		case strings.HasSuffix(r.URL.Path, "/instances") && len(lists) > 0:
			i := min(int(n.Add(1)), len(lists)) - 1
			io.WriteString(w, lists[i])
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(console.Close)
	return &apiSession{c: newConsoleClient(console.URL, "tok"), console: console.URL}
}

// roundTripFunc is an http.RoundTripper from a function.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func r3PassOK(w http.ResponseWriter) { passAnswer(w, nil) }

func r3ConsoleError(status int, text, retryAfter string) func(w http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(map[string]string{"error": text})
	}
}

var r3Wake = &watchDiagnostics{wakeReason: func(string) string {
	return "wake failed at https://x.test/w?state=" + r3Secret
}}

// r3StaticWatch is the static watch as runDeploy runs it, short of its
// log.Fatal: targets made by watchTargetsFor, passes by passGatedTargets,
// then watchVersionLive.
func r3StaticWatch(t *testing.T, sess *apiSession, e *signinEdge, probe string) string {
	t.Helper()
	pointWatchAt(t, e)
	recs := []apiInstanceRecord{signinRec(swHost, swChannel, "", "on")}
	var out bytes.Buffer
	targets := passGatedTargets(&out, watchTargetsFor([]string{swHost}, recs, probe), gatedHosts(recs), swVer, swChannel,
		sess.watchPassFetcher(apiAcct{Seg: "acme"}, "shop", recs))
	_, err := watchVersionLive(&out, targets, swVer, 300*time.Millisecond, 50*time.Millisecond, r3Wake)
	if err != nil {
		out.WriteString("\n" + err.Error())
	}
	return out.String()
}

// r3RolloutWatch is the rollout watch as watchDeployed builds it, its
// cadence shortened.
func r3RolloutWatch(t *testing.T, sess *apiSession, e *signinEdge, probe string) string {
	t.Helper()
	pointWatchAt(t, e)
	recs := []apiInstanceRecord{signinRec(swHost, swChannel, "", "on")}
	rw := newDeployWatch(context.Background(), sess, apiAcct{Seg: "acme"}, "shop", swVer, swChannel, probe, time.Second, gatedHosts(recs))
	var out bytes.Buffer
	rw.w, rw.diag, rw.onURL = &out, r3Wake, nil
	rw.interval, rw.listEvery = 20*time.Millisecond, 50*time.Millisecond
	if err := rw.run(watchTargetsFor([]string{swHost}, recs, probe)); err != nil {
		out.WriteString("\n" + err.Error())
	}
	return out.String()
}

// TestSigninWatchSaysOnlyFixedThings drives every sign-in diagnostic path
// (static and rollout watches, canary; header and path modes; pass-fetch
// failures by status; console redirects; timeout reports) with the secret in
// URL queries, console error texts and redirect bodies, and holds all output
// to the closed set.
func TestSigninWatchSaysOnlyFixedThings(t *testing.T) {
	if os.Getenv("SIGNIN_WATCH_CHILD_TTY") != "" {
		// The DNS guidance cases' child deploys on a terminal that answers
		// no to any prompt.
		interactiveTerminal = func() bool { return true }
		chooserIn = strings.NewReader("")
	}
	if signinChild(t) {
		return
	}
	q := "state=" + r3Secret
	hosts, vers, chans := []string{swHost}, []string{swVer}, []string{swChannel}
	type edgeCase struct {
		name, probe string
		serve       func(w http.ResponseWriter, r *http.Request)
	}
	edgeCases := []edgeCase{
		{"malformed Location", "", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", "%zz/begin?"+q)
			w.WriteHeader(http.StatusFound)
		}},
		{"failed same-origin follow", "/healthz", func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/healthz" {
				http.Redirect(w, r, "/next?"+q, http.StatusFound)
				return
			}
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				conn.Close()
			}
		}},
		{"redirect loop at the hop limit, body quoting the URL", "/healthz", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/loop?"+q, http.StatusFound)
		}},
		{"header mode, same-origin redirect with no version", "", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/.carlos/signin/begin?"+q+"#"+r3Secret, http.StatusFound)
		}},
		{"header mode, cross-origin redirect", "", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://elsewhere.test/x?"+q, http.StatusFound)
		}},
		{"path mode, cross-origin redirect", "/healthz", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://elsewhere.test/x?"+q, http.StatusFound)
		}},
		{"probe 200 without the version, body carrying the secret", "/healthz", func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, "ok old https://x.test/?"+q)
		}},
		{"probe 500, body carrying the secret", "/healthz", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			io.WriteString(w, "boom "+q)
		}},
		{"version header carrying the secret", "", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Carlos-Version", "old?"+q)
		}},
		{"version header on a redirect carrying the secret", "", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Carlos-Version", "old?"+q)
			http.Redirect(w, r, "/next?"+q, http.StatusFound)
		}},
	}
	for _, c := range edgeCases {
		for _, watch := range []string{"static", "rollout"} {
			t.Run(watch+": "+c.name, func(t *testing.T) {
				e := newSigninEdge(t, func(w http.ResponseWriter, r *http.Request, _ bool) { c.serve(w, r) })
				useSigninTLS(t, e.srv)
				var out string
				if watch == "static" {
					out = r3StaticWatch(t, r3Console(t, r3PassOK), e, c.probe)
				} else {
					out = r3RolloutWatch(t, r3Console(t, r3PassOK, `{"instances":[{"host":"`+swHost+`"}]}`), e, c.probe)
				}
				signinOutputCheck(t, out, hosts, vers, chans)
			})
		}
	}

	type consoleCase struct {
		name   string
		answer func(text string) func(w http.ResponseWriter)
	}
	byStatus := func(status int, retryAfter string) func(string) func(http.ResponseWriter) {
		return func(text string) func(http.ResponseWriter) { return r3ConsoleError(status, text, retryAfter) }
	}
	consoleCases := []consoleCase{
		{"403", byStatus(http.StatusForbidden, "")},
		{"404", byStatus(http.StatusNotFound, "")},
		{"409", byStatus(http.StatusConflict, "")},
		{"503 starting", byStatus(http.StatusServiceUnavailable, "1")},
		{"503", byStatus(http.StatusServiceUnavailable, "")},
		{"500", byStatus(http.StatusInternalServerError, "")},
		{"malformed redirect", func(text string) func(http.ResponseWriter) {
			return func(w http.ResponseWriter) {
				w.Header().Set("Location", "%zz/x?"+q)
				w.WriteHeader(http.StatusFound)
				io.WriteString(w, text)
			}
		}},
		{"redirect, body quoting the URL", func(text string) func(http.ResponseWriter) {
			return func(w http.ResponseWriter) {
				w.Header().Set("Location", "/elsewhere?"+q)
				w.WriteHeader(http.StatusFound)
				io.WriteString(w, `<a href="/elsewhere?`+q+`">`+text+`</a>`)
			}
		}},
		{"console moved", func(text string) func(http.ResponseWriter) {
			return func(w http.ResponseWriter) {
				w.Header().Set("Location", "https://other-console.test/x?"+q)
				w.WriteHeader(http.StatusMovedPermanently)
				io.WriteString(w, text)
			}
		}},
		{"200 unreadable", func(text string) func(http.ResponseWriter) {
			return func(w http.ResponseWriter) { io.WriteString(w, text) }
		}},
	}
	for _, c := range consoleCases {
		for i, text := range r3ConsoleTexts {
			for _, watch := range []string{"static", "rollout"} {
				t.Run(watch+": console "+c.name+" "+string(rune('a'+i)), func(t *testing.T) {
					e := versionEdge(t, swVer)
					useSigninTLS(t, e.srv)
					var out string
					if watch == "static" {
						out = r3StaticWatch(t, r3Console(t, c.answer(text)), e, "")
					} else {
						out = r3RolloutWatch(t, r3Console(t, c.answer(text), `{"instances":[{"host":"`+swHost+`"}]}`), e, "")
					}
					signinOutputCheck(t, out, hosts, vers, chans)
				})
			}
		}
	}

	// The rollout loop's own report, on the real path: an incomplete list,
	// then a complete one with no report for the host, so it is polled by
	// URL, then a timeout, with the secret in the wake reason. The target is
	// made by watchTargetsFor, as in production.
	t.Run("rollout: incomplete list, complete list, timeout", func(t *testing.T) {
		e := newSigninEdge(t, func(w http.ResponseWriter, r *http.Request, _ bool) {
			http.Redirect(w, r, "/begin?"+q, http.StatusFound)
		})
		useSigninTLS(t, e.srv)
		out := r3RolloutWatch(t, r3Console(t, r3PassOK,
			`{"instances":[{"host":"`+swHost+`"}],"truncated":false,"rollout_incomplete":true}`,
			`{"instances":[{"host":"`+swHost+`"}],"truncated":false}`), e, "")
		if !strings.Contains(out, "timed out") || e.hits.Load() == 0 {
			t.Fatalf("the host was never polled to a timeout:\n%s", out)
		}
		signinOutputCheck(t, out, hosts, vers, chans)
	})

	r3QuietCases(t, q, hosts, vers, chans)

	// Canary: the console's refusals, each text.
	for _, status := range []int{http.StatusForbidden, http.StatusNotFound, http.StatusConflict} {
		for i, text := range r3ConsoleTexts {
			t.Run("canary: "+http.StatusText(status)+" "+string(rune('a'+i)), func(t *testing.T) {
				const host = "probe-titogo.oncarlos.test"
				newSigninRig(t, swVer, []apiInstanceRecord{signinRec(host, "canary/probe", "", "on")},
					errAnswer(status, text, ""))
				pointWatchAt(t, versionEdge(t, swVer))
				buf := captureStdout(t)
				runCanaryDeploy([]string{"-app", "titogo", "-account", "ops", "-name", "probe", "-version", swVer,
					"-timeout", "5s", signinBinary(t)})
				signinOutputCheck(t, buf.String(), []string{host}, vers, []string{"canary/probe"})
			})
		}
	}
}

// r3QuietCases are TestSigninWatchSaysOnlyFixedThings' subtests for the
// console's own channels (census finding 3, rounds 2 and 3): the console-
// moved offer, plan warnings, the rollout list's failures, the box's own
// words, and every console request a sign-in watch makes.
func r3QuietCases(t *testing.T, q string, hosts, vers, chans []string) {
	// Census finding 3 (a): a moved console on a terminal. The watch door's
	// request makes no offer: the move is the fixed console-redirect reason.
	for _, watch := range []string{"static", "rollout"} {
		t.Run(watch+": console moved, on a terminal", func(t *testing.T) {
			forceTerminal(t, true)
			oldIn, oldOffered := chooserIn, consoleMovedOffered
			t.Cleanup(func() { chooserIn, consoleMovedOffered = oldIn, oldOffered })
			chooserIn, consoleMovedOffered = strings.NewReader(""), false
			term := captureStdout(t)
			moved := func(w http.ResponseWriter) {
				w.Header().Set("Location", "https://other-console.test/x?"+q)
				w.WriteHeader(http.StatusMovedPermanently)
			}
			e := versionEdge(t, swVer)
			useSigninTLS(t, e.srv)
			var out string
			if watch == "static" {
				out = r3StaticWatch(t, r3Console(t, moved), e, "")
			} else {
				out = r3RolloutWatch(t, r3Console(t, moved, `{"instances":[{"host":"`+swHost+`"}]}`), e, "")
			}
			if strings.Contains(term.String(), "this console has moved") || consoleMovedOffered {
				t.Fatalf("the watch door's request offered the move:\n%s", term.String())
			}
			if !strings.Contains(out, string(reasonConsoleRedirect)) {
				t.Fatalf("the move is not the console-redirect reason:\n%s", out)
			}
			signinOutputCheck(t, out+term.String(), hosts, vers, chans)
		})
	}

	// Census finding 3 (b): a plan warning on the watch door's answer,
	// carrying the secret, is not printed, and the request asks for none.
	for _, watch := range []string{"static", "rollout"} {
		t.Run(watch+": plan warning on the pass answer", func(t *testing.T) {
			var asked atomic.Bool
			warned := func(w http.ResponseWriter) {
				w.Header().Set("X-Carlos-Plan-Warning", "over your plan, see https://x.test/plan?"+q)
				r3PassOK(w)
			}
			e := versionEdge(t, swVer)
			useSigninTLS(t, e.srv)
			var sess *apiSession
			if watch == "static" {
				sess = r3Console(t, warned)
			} else {
				sess = r3Console(t, warned, `{"instances":[{"host":"`+swHost+`"}]}`)
			}
			var stderr bytes.Buffer
			sess.c.warn.out = &stderr
			sess.c.warn.base = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if strings.HasSuffix(r.URL.Path, "/signin-pass") && r.Header.Get("X-Carlos-Plan-Warnings") != "" {
					asked.Store(true)
				}
				return http.DefaultTransport.RoundTrip(r)
			})
			var out string
			if watch == "static" {
				out = r3StaticWatch(t, sess, e, "")
			} else {
				out = r3RolloutWatch(t, sess, e, "")
			}
			if stderr.Len() > 0 || asked.Load() {
				t.Fatalf("the pass request asked for or printed a plan warning (asked %v):\n%s", asked.Load(), stderr.String())
			}
			signinOutputCheck(t, out+stderr.String(), hosts, vers, chans)
		})
	}

	// Census finding 3 (c): a rollout watch whose instance list never
	// answers gives a fixed reason, not the console's text.
	for _, c := range []struct {
		name   string
		reason signinReason
		answer func(w http.ResponseWriter)
	}{
		{"refused", reasonConsoleError, func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusInternalServerError)
			json.NewEncoder(w).Encode(map[string]string{"error": "list failed at https://x.test/?" + q})
		}},
		{"unreadable", reasonConsoleUnreadable, func(w http.ResponseWriter) {
			io.WriteString(w, r3Secret+" is not JSON")
		}},
	} {
		t.Run("rollout: instance list "+c.name, func(t *testing.T) {
			console := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/signin-pass") {
					r3PassOK(w)
					return
				}
				c.answer(w)
			}))
			t.Cleanup(console.Close)
			e := versionEdge(t, swVer)
			useSigninTLS(t, e.srv)
			out := r3RolloutWatch(t, &apiSession{c: newConsoleClient(console.URL, "tok"), console: console.URL}, e, "")
			if !strings.Contains(out, watchListFailed+": "+string(c.reason)) {
				t.Fatalf("the list failure does not give its fixed reason:\n%s", out)
			}
			signinOutputCheck(t, out, hosts, vers, chans)
		})
	}

	// Census finding 3 (c): a box's own failure word, and the build a held
	// host stayed on, carrying the secret, reach no sign-in line.
	for _, c := range []struct{ name, rollout, want string }{
		{"unknown failure reason", `{"box":"b1","installed":"` + swVer + `","attempt":"failed","attempt_build":"` + swVer + `","reason":"odd ` + q + `"}`, signinWatchFailedOther},
		{"held on a named build", `{"box":"b1","installed":"` + swVer + `","held_by":"` + swVer + `","serving":"old?` + q + `","good":"old?` + q + `"}`, fmt.Sprintf(signinWatchHeldTail, swVer)},
	} {
		t.Run("rollout: "+c.name, func(t *testing.T) {
			e := versionEdge(t, swVer)
			useSigninTLS(t, e.srv)
			out := r3RolloutWatch(t, r3Console(t, r3PassOK, `{"instances":[{"host":"`+swHost+`","rollout":`+c.rollout+`}]}`), e, "")
			if !strings.Contains(out, swHost+": "+c.want) {
				t.Fatalf("the host does not say %q:\n%s", c.want, out)
			}
			signinOutputCheck(t, out, hosts, vers, chans)
		})
	}

	// Census round 2: the rollout's instance-list polls run under the
	// watch's quiet context too. A moved console on a terminal makes no
	// offer, and a plan warning carrying the secret is neither asked for nor
	// printed; nothing of either reaches stdout or stderr.
	for _, c := range []struct {
		name string
		list func(w http.ResponseWriter)
	}{
		{"console moved, on a terminal", func(w http.ResponseWriter) {
			w.Header().Set("Location", "https://other-console.test/x?"+q)
			w.WriteHeader(http.StatusMovedPermanently)
		}},
		{"plan warning", func(w http.ResponseWriter) {
			w.Header().Set("X-Carlos-Plan-Warning", "over your plan, see https://x.test/plan?"+q)
			io.WriteString(w, `{"instances":[{"host":"`+swHost+`"}]}`)
		}},
	} {
		t.Run("rollout: instance list, "+c.name, func(t *testing.T) {
			forceTerminal(t, true)
			oldIn, oldOffered := chooserIn, consoleMovedOffered
			t.Cleanup(func() { chooserIn, consoleMovedOffered = oldIn, oldOffered })
			chooserIn, consoleMovedOffered = strings.NewReader(""), false
			term := captureStdout(t)
			var asked atomic.Bool
			console := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/signin-pass") {
					r3PassOK(w)
					return
				}
				if r.Header.Get("X-Carlos-Plan-Warnings") != "" {
					asked.Store(true)
				}
				c.list(w)
			}))
			t.Cleanup(console.Close)
			sess := &apiSession{c: newConsoleClient(console.URL, "tok"), console: console.URL}
			var stderr bytes.Buffer
			sess.c.warn.out = &stderr
			e := versionEdge(t, swVer)
			useSigninTLS(t, e.srv)
			out := r3RolloutWatch(t, sess, e, "")
			if term.Len() > 0 || stderr.Len() > 0 || consoleMovedOffered || asked.Load() {
				t.Fatalf("the instance list spoke for the console (asked %v, offered %v):\nstdout:\n%s\nstderr:\n%s",
					asked.Load(), consoleMovedOffered, term.String(), stderr.String())
			}
			signinOutputCheck(t, out, hosts, vers, chans)
		})
	}

	// Census round 3: a failed sign-in static watch (its edge refuses
	// connections, so the failure is connection-class) asks the console's
	// domain list for DNS guidance. That request is quiet too: a moved
	// console on a terminal makes no offer, and a plan warning carrying the
	// secret is neither asked for nor printed. The deploy ends in log.Fatal,
	// so it runs in a child, whose stdout and stderr both come back here.
	for _, c := range []struct {
		name    string
		domains func(w http.ResponseWriter)
	}{
		{"console moved, on a terminal", func(w http.ResponseWriter) {
			w.Header().Set("Location", "https://other-console.test/x?"+q)
			w.WriteHeader(http.StatusMovedPermanently)
		}},
		{"plan warning", func(w http.ResponseWriter) {
			w.Header().Set("X-Carlos-Plan-Warning", "over your plan, see https://x.test/plan?"+q)
			io.WriteString(w, `{"domains":[]}`)
		}},
	} {
		t.Run("static: DNS guidance after a failed watch, "+c.name, func(t *testing.T) {
			r := newSigninRig(t, swVer, []apiInstanceRecord{signinRec(swHost, swChannel, "static", "on")}, passAnswer)
			var guidance, asked atomic.Int64
			inner := r.console.Config.Handler
			r.console.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				if req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/domains") && r.signinAsks.Load() > 0 {
					guidance.Add(1)
					if req.Header.Get("X-Carlos-Plan-Warnings") != "" {
						asked.Add(1)
					}
					c.domains(w)
					return
				}
				inner.ServeHTTP(w, req)
			})
			e := versionEdge(t, swVer)
			e.srv.Close() // connection refused: "unreachable: the connection failed"
			t.Setenv("SIGNIN_WATCH_CHILD_TTY", "1")
			args := []string{"-app", swApp, "-account", "ops", "-kind", "static", "-version", swVer,
				"-channel", swChannel, "-host", swHost, "-timeout", "2s", signinSite(t)}
			out, err := runSigninChild(t, "TestSigninWatchSaysOnlyFixedThings", e, args)
			if err == nil || guidance.Load() == 0 {
				t.Fatalf("the watch did not fail into DNS guidance (err %v, %d guidance requests):\n%s", err, guidance.Load(), out)
			}
			if strings.Contains(string(out), r3Secret) || strings.Contains(string(out), "this console has moved") ||
				strings.Contains(string(out), "warning: over your plan") || asked.Load() > 0 {
				t.Fatalf("the DNS guidance request spoke for the console (asked %d):\n%s", asked.Load(), out)
			}
		})
	}
}

// TestSigninCanaryNotLiveAfterADrop (R2 #2): a canary whose watch dropped
// the host, a transient fetch then a refusal, is not reported live.
func TestSigninCanaryNotLiveAfterADrop(t *testing.T) {
	const host = "probe-titogo.oncarlos.test"
	newSigninRig(t, swVer, []apiInstanceRecord{signinRec(host, "canary/probe", "", "on")},
		errAnswer(http.StatusServiceUnavailable, "the console is starting. try again in a minute", "1"),
		errAnswer(http.StatusConflict, "sign-in gates need the lifetimes record mode", ""))
	e := versionEdge(t, swVer)
	pointWatchAt(t, e)
	buf := captureStdout(t)
	runCanaryDeploy([]string{"-app", "titogo", "-account", "ops", "-name", "probe", "-version", swVer,
		"-timeout", "20s", signinBinary(t)})
	out := buf.String()
	if !strings.Contains(out, host+" has a sign-in gate and the console could not give the watch a pass") {
		t.Fatalf("the refusal is missing:\n%s", out)
	}
	if strings.Contains(out, "canary live at") {
		t.Fatalf("canary claimed live after its watch dropped the host:\n%s", out)
	}
}

// TestSigninWatchContextQuietOnlyWithSignin (census round 2): a watch's
// console requests are quiet when any host is sign-in, set or pending, and
// a password-only or open watch keeps its context as it is.
func TestSigninWatchContextQuietOnlyWithSignin(t *testing.T) {
	for _, c := range []struct {
		gated map[string]gateDoor
		quiet bool
	}{
		{nil, false},
		{map[string]gateDoor{"a.test": doorPassword}, false},
		{map[string]gateDoor{"a.test": doorPassword, "b.test": doorSignin}, true},
		{map[string]gateDoor{"a.test": doorPending}, true},
	} {
		if got := isQuietRequest(watchContext(context.Background(), c.gated)); got != c.quiet {
			t.Errorf("watchContext(%v) quiet = %v, want %v", c.gated, got, c.quiet)
		}
	}
}
