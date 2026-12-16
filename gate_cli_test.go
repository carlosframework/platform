package main

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
)

func runCarlosCLI(t *testing.T, args ...string) (string, error) {
	t.Helper()
	bin := buildCarlos(t)
	cmd := exec.Command(bin, args...)
	cmd.Env = carlosTestEnv(t)
	cmd.Dir = t.TempDir()
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestGateNeedsASubVerb(t *testing.T) {
	out, err := runCarlosCLI(t, "gate")
	if err == nil {
		t.Fatalf("bare `gate` exited 0: %s", out)
	}
	for _, w := range []string{"set", "clear", "list"} {
		if !strings.Contains(out, w) {
			t.Fatalf("usage should name %s: %s", w, out)
		}
	}
}

func TestGateSetRefusesAnEmptyPasswordBeforeTheNetwork(t *testing.T) {
	out, err := runCarlosCLI(t, "gate", "set", "-app", "site", "-password", "")
	if err == nil || !strings.Contains(out, "password") {
		t.Fatalf("empty -password: err=%v out=%s", err, out)
	}
}

func TestReadGatePassword(t *testing.T) {
	if got, err := readGatePassword("flagged", strings.NewReader("")); err != nil || got != "flagged" {
		t.Fatalf("flag: %q %v", got, err)
	}
	if got, err := readGatePassword("", strings.NewReader("from stdin\n")); err != nil || got != "from stdin" {
		t.Fatalf("stdin: %q %v", got, err)
	}
	if _, err := readGatePassword("", strings.NewReader("\n")); err == nil {
		t.Fatal("empty stdin line accepted")
	}
}

// A `gate set` in a shell with no console must refuse BEFORE it reads
// stdin. Reading first meant the CLI sat there swallowing a typed password
// and only then said it could not use it — the person has now typed a
// secret at a prompt that was never going to work, with no idea where it
// went. Stdin is empty here, which is what separates the two orders: read
// first and the CLI complains about the missing password, when the real
// problem is that it had nowhere to send one.
func TestGateSetResolvesTheSessionBeforeReadingThePassword(t *testing.T) {
	bin := buildCarlos(t)
	cmd := exec.Command(bin, "gate", "set", "-app", "site")
	cmd.Env = carlosTestEnv(t)
	cmd.Dir = t.TempDir()
	cmd.Stdin = strings.NewReader("")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("gate set with no console exited 0: %s", out)
	}
	if strings.Contains(string(out), "no password given") {
		t.Fatalf("the password was read before the session was resolved: %s", out)
	}
	if !strings.Contains(string(out), "auth login") {
		t.Fatalf("want the sign-in refusal, got: %s", out)
	}
}

// gateConsole is a fake console for the gate client: it answers the two
// doors `carlos gate` uses (GET the instance list, PATCH one instance) with
// whatever the test hands it, and records every request so a test can prove
// a door was NOT knocked on.
type gateConsole struct {
	ts    *httptest.Server
	seen  []string
	list  string                          // body for GET .../instances
	patch func(host string) (int, string) // status and body for PATCH .../instances/<host>
}

func newGateConsole(t *testing.T) *gateConsole {
	t.Helper()
	fc := &gateConsole{}
	fc.ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fc.seen = append(fc.seen, r.Method+" "+r.URL.Path)
		if r.Method == http.MethodPatch {
			host := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
			status, body := 200, `{"host":"`+host+`","gated":true}`
			if fc.patch != nil {
				status, body = fc.patch(host)
			}
			w.WriteHeader(status)
			w.Write([]byte(body))
			return
		}
		w.Write([]byte(fc.list))
	}))
	t.Cleanup(fc.ts.Close)
	return fc
}

// instanceSetGate sends the plaintext for the console to hash, and decodes
// the console's word about the host.
func TestInstanceSetGate(t *testing.T) {
	var gotBody, gotMethod string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.Write([]byte(`{"host":"h","gated":true}`))
	}))
	defer ts.Close()

	rec, err := newTestSession(ts.URL).instanceSetGate(context.Background(), apiAcct{Seg: "bah"}, "app", "h", "correct horse")
	if err != nil {
		t.Fatalf("instanceSetGate: %v", err)
	}
	if gotMethod != http.MethodPatch {
		t.Errorf("method = %s, want PATCH", gotMethod)
	}
	if !strings.Contains(gotBody, `"gate":"correct horse"`) {
		t.Errorf("request body = %s, want the plaintext for the console to hash", gotBody)
	}
	if rec.Gated == nil || !*rec.Gated {
		t.Errorf("decoded gated = %v, want the console's true", rec.Gated)
	}
}

// The one refusal an operator cannot otherwise read: a PATCH carrying only
// `gate` looks like an empty update to a door that has never heard of the
// field, and the door's own "nothing to update" reads like a bug in the CLI.
func TestInstanceSetGateAgainstAnOldConsole(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":"nothing to update — send addrs, probe, steering"}`))
	}))
	defer ts.Close()

	_, err := newTestSession(ts.URL).instanceSetGate(context.Background(), apiAcct{Seg: "bah"}, "app", "h", "correct horse")
	if err == nil || !strings.Contains(err.Error(), "does not know about password gates") {
		t.Fatalf("err = %v, want the older-console sentence", err)
	}
}

// Every other refusal is the console's own, passed through verbatim:
// guessing at what a 403 or a 409 meant would put words in its mouth.
func TestInstanceSetGatePassesOtherRefusalsThrough(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		w.Write([]byte(`{"error":"the record moved under you — try again"}`))
	}))
	defer ts.Close()

	_, err := newTestSession(ts.URL).instanceSetGate(context.Background(), apiAcct{Seg: "bah"}, "app", "h", "")
	if err == nil || err.Error() != "the record moved under you — try again" {
		t.Fatalf("err = %v, want the console's own message", err)
	}
}

// The fan-out: no -host means every instance of the app, and -host means
// exactly that one — without asking the console for a list it does not need.
func TestGateHostsFanOut(t *testing.T) {
	fc := newGateConsole(t)
	fc.list = `{"instances":[{"host":"a.example.com"},{"host":"b.example.com"}],"total":2}`
	sess := newTestSession(fc.ts.URL)

	got := gateHosts(sess, apiAcct{Seg: "bah"}, "app", "")
	if len(got) != 2 || got[0] != "a.example.com" || got[1] != "b.example.com" {
		t.Fatalf("hosts = %v, want both instances", got)
	}

	fc.seen = nil
	if got := gateHosts(sess, apiAcct{Seg: "bah"}, "app", "one.example.com"); len(got) != 1 || got[0] != "one.example.com" {
		t.Fatalf("hosts = %v, want just the named one", got)
	}
	if len(fc.seen) != 0 {
		t.Fatalf("-host still called the console: %v", fc.seen)
	}
}

// gateApply keeps going after a refusal and counts it. With no -host the
// fan-out is every instance of the app, so stopping at the first failure
// would leave the operator not knowing which of the rest took the password
// — and the exit code must still say something went wrong.
func TestGateApplyReportsEveryHostAndCountsFailures(t *testing.T) {
	fc := newGateConsole(t)
	fc.patch = func(host string) (int, string) {
		if host == "b.example.com" {
			return http.StatusConflict, `{"error":"the record moved under you"}`
		}
		return 200, `{"host":"` + host + `","gated":true}`
	}
	var out bytes.Buffer
	failed := gateApply(newTestSession(fc.ts.URL), apiAcct{Seg: "bah"}, "app",
		[]string{"a.example.com", "b.example.com", "c.example.com"}, "correct horse", &out)

	if failed != 1 {
		t.Errorf("failed = %d, want 1 — the caller turns this into the exit code", failed)
	}
	s := out.String()
	for _, want := range []string{
		"password set on a.example.com",
		"gate not set on b.example.com: the record moved under you",
		"password set on c.example.com",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("output missing %q:\n%s", want, s)
		}
	}
	if n := len(fc.seen); n != 3 {
		t.Errorf("%d PATCHes, want 3 — the loop stopped at the refusal: %v", n, fc.seen)
	}
}

// Clearing says so. Same loop, and the words an operator reads are the only
// thing that tells them which way it went.
func TestGateApplyWordsTheClear(t *testing.T) {
	fc := newGateConsole(t)
	fc.patch = func(host string) (int, string) { return 200, `{"host":"` + host + `","gated":false}` }
	var out bytes.Buffer
	if failed := gateApply(newTestSession(fc.ts.URL), apiAcct{Seg: "bah"}, "app",
		[]string{"a.example.com"}, "", &out); failed != 0 {
		t.Fatalf("failed = %d, want 0", failed)
	}
	if !strings.Contains(out.String(), "password turned off on a.example.com") {
		t.Errorf("output = %q, want the clear's own wording", out.String())
	}
}

// All three states of the GATE column. The third is the one that matters:
// a console that predates the field sends no "gated" key, and calling that
// "open" would tell someone checking whether a host is exposed exactly what
// they hoped to hear on no evidence at all.
func TestPrintGateList(t *testing.T) {
	yes, no := true, false
	var out bytes.Buffer
	printGateList(&out, []apiInstanceRecord{
		{Host: "set.example.com", Gated: &yes},
		{Host: "open.example.com", Gated: &no},
		{Host: "old.example.com"},
	})
	s := out.String()
	for _, want := range []string{
		"set.example.com", "password set",
		"open.example.com", "open",
		"old.example.com", "unknown — console predates gates",
	} {
		if !strings.Contains(s, want) {
			t.Errorf("table missing %q:\n%s", want, s)
		}
	}
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(line, "old.example.com") && !strings.Contains(line, "unknown") {
			t.Errorf("a console that said nothing was reported as %q", line)
		}
	}

	out.Reset()
	printGateList(&out, nil)
	if strings.TrimSpace(out.String()) != "no instances" {
		t.Errorf("empty list = %q, want \"no instances\"", out.String())
	}
}

// signinGateConsole is a fake console for the sign-in gate doors: PUT and
// DELETE .../signin-gate, answered with the status, body and Retry-After the
// test hands it (preflight F12: {"state","pending","cause"}). Every
// request is recorded, so a test can prove no other door was asked.
func signinGateConsole(t *testing.T, status int, body, retryAfter string) (*httptest.Server, *[]string) {
	t.Helper()
	var seen []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path)
		if retryAfter != "" {
			w.Header().Set("Retry-After", retryAfter)
		}
		w.WriteHeader(status)
		w.Write([]byte(body))
	}))
	t.Cleanup(ts.Close)
	return ts, &seen
}

// set -signin is one PUT for the whole app, and its line says whether the
// gate is on or still switching on.
func TestSigninGateSet(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       string
	}{
		{"on", `{"state":"on","pending":false,"cause":""}`, "sign-in gate on for shop"},
		{"pending", `{"state":"on","pending":true,"cause":""}`,
			"sign-in gate switching on for shop. boxes pick it up within a minute or so; carlos gate list shows when it is done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts, seen := signinGateConsole(t, http.StatusOK, tc.body, "")
			var out bytes.Buffer
			if err := gateSigninApply(newTestSession(ts.URL), apiAcct{Seg: "bah"}, "shop", true, &out); err != nil {
				t.Fatalf("set: %v", err)
			}
			if len(*seen) != 1 || (*seen)[0] != "PUT /api/cli/apps/bah/shop/signin-gate" {
				t.Fatalf("requests = %v, want one PUT to the app's signin-gate door", *seen)
			}
			if strings.TrimSpace(out.String()) != tc.want {
				t.Errorf("output = %q, want %q", out.String(), tc.want)
			}
		})
	}

	// A 409 is the console's own sentence (it names the wait), returned as
	// an error so the caller exits non-zero.
	ts, _ := signinGateConsole(t, http.StatusConflict, `{"error":"try again in 120 seconds"}`, "120")
	var out bytes.Buffer
	err := gateSigninApply(newTestSession(ts.URL), apiAcct{Seg: "bah"}, "shop", true, &out)
	if err == nil {
		t.Fatal("a 409 was taken as success")
	}
	if got := strings.TrimSpace(out.String()); got != "sign-in gate not set on shop: try again in 120 seconds" {
		t.Errorf("output = %q, want the failed line with the console's reason", got)
	}
}

// clear -signin is one DELETE and nothing else, and its line speaks for the
// sign-in gate only: whether the app is now open depends on a password the
// answer says nothing about, and no instance list can prove it (a list can
// be cut short or skip a record), so clear never claims it.
func TestSigninGateClear(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       string
	}{
		{"off", `{"state":"off","pending":false,"cause":""}`, "sign-in gate off for shop"},
		{"pending", `{"state":"off","pending":true,"cause":""}`, "sign-in gate switching off for shop. boxes pick it up within a minute or so; carlos gate list shows when it is done"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts, seen := signinGateConsole(t, http.StatusOK, tc.body, "")
			var out bytes.Buffer
			if err := gateSigninApply(newTestSession(ts.URL), apiAcct{Seg: "bah"}, "shop", false, &out); err != nil {
				t.Fatalf("clear: %v", err)
			}
			if len(*seen) != 1 || (*seen)[0] != "DELETE /api/cli/apps/bah/shop/signin-gate" {
				t.Fatalf("requests = %v, want exactly one DELETE to the app's signin-gate door and no list read", *seen)
			}
			if got := strings.TrimSpace(out.String()); got != tc.want {
				t.Errorf("output = %q, want %q", got, tc.want)
			}
			if strings.Contains(out.String(), "everyone") {
				t.Errorf("clear claimed the app is open: %q", out.String())
			}
		})
	}

	ts, _ := signinGateConsole(t, http.StatusForbidden, `{"error":"only an account owner can turn off a sign-in gate"}`, "")
	var out bytes.Buffer
	if err := gateSigninApply(newTestSession(ts.URL), apiAcct{Seg: "bah"}, "shop", false, &out); err == nil {
		t.Fatal("a 403 was taken as success")
	}
	if got := strings.TrimSpace(out.String()); got != "sign-in gate not cleared on shop: only an account owner can turn off a sign-in gate" {
		t.Errorf("output = %q, want the failed line with the console's reason", got)
	}
}

// sends no gate_kind gets today's output (preflight F25).
func TestSigninGateList(t *testing.T) {
	yes, no := true, false
	var out bytes.Buffer
	printGateList(&out, []apiInstanceRecord{
		{Host: "pw.example.com", Gated: &yes, GateKind: "password"},
		{Host: "pend.example.com", Gated: &yes, GateKind: "password", SigninState: "pending"},
		{Host: "pendoff.example.com", Gated: &yes, GateKind: "signin", SigninState: "pending"},
		{Host: "on.example.com", Gated: &yes, GateKind: "signin", SigninState: "on"},
		{Host: "stale.example.com", Gated: &yes, GateKind: "signin", SigninState: "off"},
		{Host: "open.example.com", Gated: &no},
		{Host: "oldset.example.com", Gated: &yes},
		{Host: "old.example.com"},
	})
	want := map[string]string{
		"pw.example.com":      "password",
		"pend.example.com":    "signin (pending)",
		"pendoff.example.com": "signin (pending)",
		"on.example.com":      "signin",
		"stale.example.com":   "signin",
		"open.example.com":    "open",
		"oldset.example.com":  "password set",
		"old.example.com":     "unknown — console predates gates",
	}
	got := map[string]string{}
	for _, line := range strings.Split(out.String(), "\n")[1:] {
		if host, state, ok := strings.Cut(line, " "); ok {
			got[host] = strings.TrimSpace(state)
		}
	}
	for host, w := range want {
		if got[host] != w {
			t.Errorf("%s: GATE = %q, want %q\n%s", host, got[host], w, out.String())
		}
	}
}

// -signin covers the whole app: with -password or -host it is refused, and
// before any console is asked (this shell has none).
func TestSigninGateSigninAndPasswordExclusive(t *testing.T) {
	const want = "-signin covers the whole app, so it cannot be used with -password or -host"
	for _, args := range [][]string{
		{"gate", "set", "-app", "shop", "-signin", "-password", "correct horse"},
		{"gate", "set", "-app", "shop", "-signin", "-host", "a.example.com"},
		{"gate", "clear", "-app", "shop", "-signin", "-host", "a.example.com"},
		{"gate", "set", "-app", "shop", "-signin", "-host", ""},
		{"gate", "set", "-app", "shop", "-signin", "-host", "  "},
		{"gate", "clear", "-app", "shop", "-signin", "-host", ""},
		{"gate", "clear", "-app", "shop", "-signin", "-host", "  "},
	} {
		out, err := runCarlosCLI(t, args...)
		if err == nil || !strings.Contains(out, want) {
			t.Errorf("%v: err=%v out=%s", args, err, out)
		}
	}
}

// A word left over after the flags is refused before any session or app is
// resolved, on every gate verb: `gate clear -signin staging` must not clear
// the configured default app instead of staging.
func TestSigninGateRefusesPositionalArguments(t *testing.T) {
	const want = `unexpected argument "staging"`
	for _, args := range [][]string{
		{"gate", "set", "-signin", "staging"},
		{"gate", "clear", "-signin", "staging"},
		{"gate", "set", "-app", "shop", "-password", "correct horse", "staging"},
		{"gate", "clear", "-app", "shop", "staging"},
		{"gate", "list", "staging"},
	} {
		out, err := runCarlosCLI(t, args...)
		if err == nil || !strings.Contains(out, want) {
			t.Errorf("%v: err=%v out=%s", args, err, out)
		}
	}
}

// Success is reported only for a well-formed answer: the state asked for
// and pending present. Anything else fails with a fixed reason.
func TestSigninGateMalformedAnswerFails(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		on         bool
	}{
		{"set empty object", `{}`, true},
		{"set null", `null`, true},
		{"set no pending", `{"state":"on"}`, true},
		{"set wrong state", `{"state":"off","pending":false}`, true},
		{"set pending null", `{"state":"on","pending":null}`, true},
		{"set not json", `ok`, true},
		{"clear empty object", `{}`, false},
		{"clear wrong state", `{"state":"on","pending":false}`, false},
		{"clear no pending", `{"state":"off"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ts, _ := signinGateConsole(t, http.StatusOK, tc.body, "")
			var out bytes.Buffer
			err := gateSigninApply(newTestSession(ts.URL), apiAcct{Seg: "bah"}, "shop", tc.on, &out)
			if err == nil {
				t.Fatalf("%s was reported as success: %q", tc.body, out.String())
			}
			want := "sign-in gate not set on shop: unexpected response (status 200)"
			if !tc.on {
				want = "sign-in gate not cleared on shop: unexpected response (status 200)"
			}
			if got := strings.TrimSpace(out.String()); got != want {
				t.Errorf("output = %q, want %q", got, want)
			}
		})
	}
}
