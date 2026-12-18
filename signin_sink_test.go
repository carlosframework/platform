package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
)

// ansiStyleRe is a terminal style sequence, taken off before a check that
// must not be fooled by one.
var ansiStyleRe = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// sinkStamp is the log package's timestamp on a fatal line.
var sinkStamp = regexp.MustCompile(`^\d{4}/\d\d/\d\d \d\d:\d\d:\d\d `)

// sinkWatchLines is out's lines from the watch on: past the deploy's own
// opening (its banner, ship and promote lines, and the static route's
// re-check note, printed before the watch starts), with a fatal line's
// timestamp and "deploy: " or "canary: " taken off.
func sinkWatchLines(out string) []string {
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	start := 0
	for i, l := range lines {
		if strings.HasPrefix(l, "promoted ") || strings.HasPrefix(l, "a static route re-checks") {
			start = i + 1
		}
	}
	var watch []string
	for _, l := range lines[start:] {
		l = sinkStamp.ReplaceAllString(l, "")
		l = strings.TrimPrefix(strings.TrimPrefix(l, "deploy: "), "canary: ")
		watch = append(watch, l)
	}
	return watch
}

// sinkCheck holds a sign-in watch's output, stdout and stderr, to ruling
// R22: the secret nowhere, and every line the watch printed of the closed
// set or the withheld line. want, when set, is a line the case must print:
// the fixed text standing in for a field, or the withheld line.
func sinkCheck(t *testing.T, out string, host, channel string, want string) {
	t.Helper()
	if strings.Contains(out, r3Secret) {
		t.Fatalf("the secret reached the output:\n%s", out)
	}
	set := newSigninSink([]watchTarget{{Host: host, Signin: true}}, nil, swApp, "ops", swVer, channel)
	for _, l := range sinkWatchLines(out) {
		if l != signinWithheldLine && !set.member(l) {
			t.Errorf("a sign-in watch printed %q, which is not of the closed set", l)
		}
	}
	if want != "" && !strings.Contains(out, want) {
		t.Errorf("the output lacks %q:\n%s", want, out)
	}
}

// sinkDomains answers the console's domain list with body once the watch
// has asked for its pass (the DNS guidance request), and passes every
// other request to the rig.
func sinkDomains(r *signinRig, body string) {
	inner := r.console.Config.Handler
	r.console.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/domains") && r.signinAsks.Load() > 0 {
			io.WriteString(w, body)
			return
		}
		inner.ServeHTTP(w, req)
	})
}

// sinkUnreachableEdge keeps the port bound while the child polls. Closing
// the listener would let another test serve the watched version there.
// Abort each request before sending headers so the watch asks for DNS guidance.
func sinkUnreachableEdge(t *testing.T) *signinEdge {
	return newSigninEdge(t, func(http.ResponseWriter, *http.Request, bool) {
		panic(http.ErrAbortHandler)
	})
}

func sinkRollout(box string, idle bool) *apiRollout {
	return &apiRollout{Box: box, Installed: swVer, Serving: swVer, Awake: true, SchedulerIdle: idle}
}

// TestSigninWatchSinkPrintsOnlyFixedLines (ruling R22): every diagnostic
// path of a deploy, canary or rollout watch with a sign-in host, with the
// secret in the build probe, the DNS guidance's detail, guidance and
// records, a box label, a console refusal and a redirect, prints on stdout
// and stderr only the closed set or the withheld line. An open deploy's
// watch, the same secrets in it, prints what it always has.
func TestSigninWatchSinkPrintsOnlyFixedLines(t *testing.T) {
	if signinChild(t) {
		return
	}
	q := "state=" + r3Secret
	staticArgs := func(probeTimeout string) []string {
		return []string{"-app", swApp, "-account", "ops", "-kind", "static", "-version", swVer,
			"-channel", swChannel, "-host", swHost, "-timeout", probeTimeout, signinSite(t)}
	}

	// In-process: watches that end well.
	for _, probe := range []string{"/x?" + q, "/" + r3Secret} {
		for _, kind := range []string{"static", "instance"} {
			t.Run(kind+": build probe "+probe[:2], func(t *testing.T) {
				r := newSigninRig(t, swVer, []apiInstanceRecord{signinRec(swHost, swChannel, map[string]string{"static": "static"}[kind], "on")}, passAnswer)
				r.fc.setShipProbe(probe)
				// The version in the body too, for the probe path.
				e := newSigninEdge(t, func(w http.ResponseWriter, r *http.Request, passed bool) {
					if !passed {
						http.Redirect(w, r, "/.carlos/signin/begin", http.StatusFound)
						return
					}
					w.Header().Set("X-Carlos-Version", swVer)
					io.WriteString(w, swVer)
				})
				useSigninTLS(t, e.srv)
				pointWatchAt(t, e)
				var out string
				if kind == "static" {
					out = staticSigninDeploy(t, "5s")
				} else {
					out = instanceSigninDeploy(t, "5s")
				}
				want := "watching " + signinFieldProbe + " for the build " + swApp + " reports itself"
				if strings.Contains(probe, "?") {
					want = "ignoring the console's build probe: " + signinFieldProbeError
				}
				sinkCheck(t, out, swHost, swChannel, want)
			})
		}
	}
	t.Run("instance: a box label carrying the secret, box done", func(t *testing.T) {
		rec := signinRec(swHost, swChannel, "", "on")
		rec.Rollout = sinkRollout("box-"+r3Secret, true)
		newSigninRig(t, swVer, []apiInstanceRecord{rec}, passAnswer)
		e := versionEdge(t, swVer)
		useSigninTLS(t, e.srv)
		pointWatchAt(t, e)
		out := instanceSigninDeploy(t, "5s")
		if !strings.Contains(out, "swapped https://"+swHost) {
			t.Fatalf("the host never swapped:\n%s", out)
		}
		sinkCheck(t, out, swHost, swChannel, "box "+signinFieldBox+": 1 swapped")
	})
	t.Run("canary: a refusal carrying the secret", func(t *testing.T) {
		const host = "probe-titogo.oncarlos.test"
		newSigninRig(t, swVer, []apiInstanceRecord{signinRec(host, "canary/probe", "", "on")},
			errAnswer(http.StatusConflict, "refused, see https://x.test/?"+q, ""))
		pointWatchAt(t, versionEdge(t, swVer))
		buf := captureStdout(t)
		runCanaryDeploy([]string{"-app", "titogo", "-account", "ops", "-name", "probe", "-version", swVer,
			"-timeout", "5s", signinBinary(t)})
		set := newSigninSink([]watchTarget{{Host: host, Signin: true}}, nil, "titogo", "ops", swVer, "canary/probe")
		if strings.Contains(buf.String(), r3Secret) {
			t.Fatalf("the secret reached the output:\n%s", buf.String())
		}
		for _, l := range sinkWatchLines(buf.String()) {
			if l != signinWithheldLine && !set.member(l) {
				t.Errorf("the canary's watch printed %q, which is not of the closed set", l)
			}
		}
	})

	// In a child: watches that end in log.Fatal, stdout and stderr both.
	records, _ := json.Marshal([]apiDomainDNSRecord{{Type: "CNAME", Name: swHost, Value: r3Secret + ".x.test"}})
	// A detail is dropped, so its message is the plain one, which the sink
	// withholds; guidance and records dropped leave nothing to guide with,
	// so the timeout's own report stands.
	for _, c := range []struct{ name, domains, want string }{
		{"DNS guidance detail", `{"domains":[{"host":"` + swHost + `","state":"failed","detail":"see https://x.test/?` + q + `"}]}`, signinWithheldLine},
		{"DNS guidance guidance", `{"domains":[{"host":"` + swHost + `","state":"pending-dns","guidance":"CNAME ` + r3Secret + `"}]}`, "timed out waiting for"},
		{"DNS guidance records", `{"domains":[{"host":"` + swHost + `","state":"pending-dns","records":` + string(records) + `}]}`, "timed out waiting for"},
		{"DNS guidance unverified records", `{"domains":[{"host":"` + swHost + `","state":"unverified","records":` + string(records) + `}]}`, signinWithheldLine},
	} {
		t.Run("static: "+c.name, func(t *testing.T) {
			r := newSigninRig(t, swVer, []apiInstanceRecord{signinRec(swHost, swChannel, "static", "on")}, passAnswer)
			sinkDomains(r, c.domains)
			e := sinkUnreachableEdge(t)
			out, err := runSigninChild(t, "TestSigninWatchSinkPrintsOnlyFixedLines", e, staticArgs("2s"))
			if err == nil {
				t.Fatalf("the deploy did not fail:\n%s", out)
			}
			sinkCheck(t, string(out), swHost, swChannel, c.want)
		})
	}
	t.Run("static: redirect carrying the secret, timed out", func(t *testing.T) {
		newSigninRig(t, swVer, []apiInstanceRecord{signinRec(swHost, swChannel, "static", "on")}, passAnswer)
		e := newSigninEdge(t, func(w http.ResponseWriter, r *http.Request, _ bool) {
			http.Redirect(w, r, "https://elsewhere.test/x?"+q, http.StatusFound)
		})
		out, err := runSigninChild(t, "TestSigninWatchSinkPrintsOnlyFixedLines", e, staticArgs("2s"))
		if err == nil || !strings.Contains(string(out), "timed out") {
			t.Fatalf("the deploy did not time out:\n%s", out)
		}
		sinkCheck(t, string(out), swHost, swChannel, "")
	})
	t.Run("instance: a box label carrying the secret, timed out busy", func(t *testing.T) {
		rec := signinRec(swHost, swChannel, "", "on")
		rec.Rollout = sinkRollout("box-"+r3Secret, false)
		newSigninRig(t, swVer, []apiInstanceRecord{rec}, passAnswer)
		e := versionEdge(t, swVer)
		args := []string{"-app", swApp, "-account", "ops", "-version", swVer, "-channel", swChannel, "-timeout", "2s", signinBinary(t)}
		out, err := runSigninChild(t, "TestSigninWatchSinkPrintsOnlyFixedLines", e, args)
		if err == nil || !strings.Contains(string(out), "timed out") {
			t.Fatalf("the deploy did not time out:\n%s", out)
		}
		sinkCheck(t, string(out), swHost, swChannel, "  box "+signinFieldBox+" is still working through this app's instances")
	})

	// R23: a box label and a DNS detail of two lines, the second a copy of
	// an approved status line, plain and styled. Neither line of either
	// ever appears: the field is fixed text before any line is formatted.
	for _, style := range []string{"plain", "styled"} {
		forge := func(word string) string {
			if style == "styled" {
				return "\x1b[32m" + word + "\x1b[0m https://" + swHost
			}
			return word + " https://" + swHost
		}
		t.Run("instance: a box label of two lines, "+style, func(t *testing.T) {
			rec := signinRec(swHost, swChannel, "", "on")
			rec.Rollout = sinkRollout("b1-"+r3Secret+"\n"+forge("failed")+": "+signinWatchFailedOther+"\nb2", true)
			newSigninRig(t, swVer, []apiInstanceRecord{rec}, passAnswer)
			e := versionEdge(t, swVer)
			useSigninTLS(t, e.srv)
			pointWatchAt(t, e)
			out := instanceSigninDeploy(t, "5s")
			if strings.Contains(ansiStyleRe.ReplaceAllString(out, ""), "failed https://"+swHost) {
				t.Fatalf("the label's second line reached the output:\n%s", out)
			}
			sinkCheck(t, out, swHost, swChannel, "box "+signinFieldBox+": 1 swapped")
		})
		t.Run("static: a DNS detail of two lines, "+style, func(t *testing.T) {
			r := newSigninRig(t, swVer, []apiInstanceRecord{signinRec(swHost, swChannel, "static", "on")}, passAnswer)
			detail, _ := json.Marshal(r3Secret + "\n" + forge("swapped") + "\n")
			sinkDomains(r, `{"domains":[{"host":"`+swHost+`","state":"failed","detail":`+string(detail)+`}]}`)
			e := sinkUnreachableEdge(t)
			out, err := runSigninChild(t, "TestSigninWatchSinkPrintsOnlyFixedLines", e, staticArgs("2s"))
			if err == nil {
				t.Fatalf("the deploy did not fail:\n%s", out)
			}
			if strings.Contains(ansiStyleRe.ReplaceAllString(string(out), ""), "swapped https://") {
				t.Fatalf("the detail's second line reached the output:\n%s", out)
			}
			sinkCheck(t, string(out), swHost, swChannel, signinWithheldLine)
		})
	}

	// An open deploy's watch has no sink: the same secrets print as before.
	t.Run("open: unchanged", func(t *testing.T) {
		rec := apiInstanceRecord{Host: swHost, Channel: swChannel, Rollout: sinkRollout("box-"+r3Secret, true)}
		r := newSigninRig(t, swVer, []apiInstanceRecord{rec}, passAnswer)
		r.fc.setShipProbe("/x?" + q)
		e := versionEdge(t, swVer)
		useSigninTLS(t, e.srv)
		pointWatchAt(t, e)
		out := instanceSigninDeploy(t, "5s")
		for _, want := range []string{"ignoring the console's build probe: \"/x?" + q + "\"", "box box-" + r3Secret + ": 1 swapped"} {
			if !strings.Contains(out, want) {
				t.Errorf("an open watch lost %q:\n%s", want, out)
			}
		}
		if strings.Contains(out, signinWithheldLine) {
			t.Errorf("an open watch withheld a line:\n%s", out)
		}
	})
	t.Run("open: DNS guidance unchanged", func(t *testing.T) {
		r := newSigninRig(t, swVer, []apiInstanceRecord{{Host: swHost, Channel: swChannel, Kind: "static"}}, passAnswer)
		var listed atomic.Int64
		inner := r.console.Config.Handler
		r.console.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			// No pass is asked for an open host, so the guidance request is
			// the second domain list (attach reads the first).
			if req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/domains") && listed.Add(1) > 1 {
				io.WriteString(w, `{"domains":[{"host":"`+swHost+`","state":"failed","detail":"see `+r3Secret+`"}]}`)
				return
			}
			inner.ServeHTTP(w, req)
		})
		e := sinkUnreachableEdge(t)
		out, _ := runSigninChild(t, "TestSigninWatchSinkPrintsOnlyFixedLines", e, staticArgs("2s"))
		if !strings.Contains(string(out), "DNS for "+swHost+" is pointing here. see "+r3Secret) || strings.Contains(string(out), signinWithheldLine) {
			t.Fatalf("an open deploy's DNS guidance changed:\n%s", out)
		}
	})
}

// TestSigninSinkJudgesEachWriteWhole (R23): a write passes only when the
// whole of it is one approved line, with no control byte; the sink writes
// its own copy, and a reviewed line of two passes whole.
func TestSigninSinkJudgesEachWriteWhole(t *testing.T) {
	s := newSigninSink([]watchTarget{{Host: swHost, Signin: true}}, nil, swApp, "ops", swVer, swChannel)
	var buf bytes.Buffer
	s.out = &buf
	live := "live https://" + swHost
	retry := fmt.Sprintf(signinWatchRetryLine, swHost, reasonStarting)
	for _, w := range []string{live + "\n", "x\n" + live + "\n", "\x1b[32mlive\x1b[0m https://" + swHost + "\n",
		live + "\x07\n", retry, live} {
		io.WriteString(s, w)
	}
	want := live + "\n" + signinWithheldLine + "\n" + retry + live + "\n"
	if buf.String() != want {
		t.Fatalf("the sink let out\n%q\nwant\n%q", buf.String(), want)
	}
}

// TestSigninFieldsAreFixedBeforeFormatting (R23): in a watch with a sign-in
// host, signinField gives fixed text or nothing for every field, so the
// formatters never see a response byte; in one without, the field is as it
// came.
func TestSigninFieldsAreFixedBeforeFormatting(t *testing.T) {
	forged := r3Secret + "\nswapped https://" + swHost
	domains := []apiDomainRecord{
		{Host: swHost, State: "failed", Detail: forged},
		{Host: "b.test", State: "pending-dns", Guidance: forged},
		{Host: "c.test", State: "unverified", Records: []apiDomainDNSRecord{{Type: "TXT", Name: forged, Value: forged}}},
	}
	for _, d := range domains {
		if msg, _ := dnsGuidanceMessage(signinDomains(true, domains), d.Host, swApp, apiAcct{Seg: "ops"}); strings.Contains(msg, r3Secret) || strings.Contains(msg, "\n") {
			t.Errorf("DNS guidance for %s carries the console's text: %q", d.Host, msg)
		}
	}
	if got := boxSummary(signinField(true, fieldBox, forged), nil); strings.Contains(got, r3Secret) {
		t.Errorf("box summary carries the label: %q", got)
	}
	for _, k := range []signinFieldKind{fieldBox, fieldRegion, fieldProbe, fieldProbeError, fieldDNSDetail, fieldDNSGuidance,
		fieldDNSRecords, fieldDiag, fieldConsoleError, fieldFailure} {
		if got := signinField(true, k, forged); strings.Contains(got, r3Secret) || strings.Contains(got, "\n") {
			t.Errorf("field %d is %q", k, got)
		}
		if got := signinField(false, k, forged); got != forged {
			t.Errorf("field %d without a sign-in host is %q, want it as it came", k, got)
		}
	}
}

// TestSigninPassWithAnInvalidByteNeverLogs (R23): a pass whose value is no
// RFC 6265 cookie value, from either door, is a fixed reason, and nothing
// reaches the standard logger (http.Cookie's sanitizer logs what it drops).
func TestSigninPassWithAnInvalidByteNeverLogs(t *testing.T) {
	var logged bytes.Buffer
	orig := log.Writer()
	log.SetOutput(&logged)
	t.Cleanup(func() { log.SetOutput(orig) })
	for _, value := range []string{"ab;cd", "ab\x7fcd", "ab cd", `ab"cd`, "ab\\cd", "ab,cd"} {
		answer := func(name string) http.HandlerFunc {
			return func(w http.ResponseWriter, _ *http.Request) {
				json.NewEncoder(w).Encode(map[string]string{"name": name, "value": value + r3Secret})
			}
		}
		mux := http.NewServeMux()
		mux.Handle("/api/cli/apps/acme/shop/instances/"+swHost+"/signin-pass", answer("__Host-carlos_signin"))
		mux.Handle("/api/cli/apps/acme/shop/instances/"+swHost+"/gate-pass", answer("carlos_gate"))
		console := httptest.NewServer(mux)
		sess := &apiSession{c: newConsoleClient(console.URL, "tok"), console: console.URL}
		a := apiAcct{Seg: "acme"}
		if _, err := sess.instanceSigninPass(context.Background(), a, "shop", swHost); !errors.Is(err, reasonConsoleUnreadable) {
			t.Errorf("sign-in pass %q: err %v, want %q", value, err, reasonConsoleUnreadable)
		}
		if _, err := sess.instanceGatePass(context.Background(), a, "shop", swHost); !errors.Is(err, reasonConsoleUnreadable) {
			t.Errorf("gate pass %q: err %v, want %q", value, err, reasonConsoleUnreadable)
		}
		e := versionEdge(t, swVer)
		useSigninTLS(t, e.srv)
		out := r3StaticWatch(t, r3Console(t, func(w http.ResponseWriter) { answer("__Host-carlos_signin")(w, nil) }), e, "")
		signinOutputCheck(t, out, []string{swHost}, []string{swVer}, []string{swChannel})
		console.Close()
	}
	if logged.Len() > 0 {
		t.Fatalf("the standard logger was written to:\n%s", logged.String())
	}
}

// TestSigninSinkRefusesAHostThatIsNotAName (Astra census look after R23): a
// record host carrying a newline or a space never becomes part of an
// approved line, so a line that names it is withheld, and a watch with no
// probe does not claim to check one.
func TestSigninSinkRefusesAHostThatIsNotAName(t *testing.T) {
	bad := swHost + "\nswapped https://" + swHost
	s := newSigninSink([]watchTarget{{Host: swHost, Signin: true}, {Host: bad}, {Host: "a b.test"}}, nil, swApp, "ops", swVer, swChannel)
	var buf bytes.Buffer
	s.out = &buf
	for _, h := range []string{bad, "a b.test"} {
		io.WriteString(s, fmt.Sprintf(signinWatchPendingLine, h))
	}
	if strings.Contains(buf.String(), "swapped") || strings.Contains(buf.String(), "a b.test") {
		t.Fatalf("the sink let a host that is not a name out:\n%q", buf.String())
	}
	if got := signinField(true, fieldProbe, ""); got != "" {
		t.Fatalf("no probe reads %q, want nothing", got)
	}
}
