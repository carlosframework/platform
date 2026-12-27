package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/telemetry"
)

// protectionE2E is a real console whose ops account (bab) has the app shop,
// with its owner signed in to the CLI, and the built carlos binary.
type protectionE2E struct {
	bin, creds string
	rel        release.Store
}

func newProtectionE2E(t *testing.T) *protectionE2E {
	t.Helper()
	bin := buildCarlos(t) // first: useTempCredentials chdirs out of the module
	creds := useTempCredentials(t)
	clearDeploymentEnv(t)
	const addr = "paul@keymail.dev"
	tmp := t.TempDir()
	rel := release.NewDirStore(filepath.Join(tmp, "store"))
	seed, pubB64, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, err := release.ParseSigningKey(seed, "e2e")
	if err != nil {
		t.Fatal(err)
	}
	pub, err := release.ParsePublicKey(pubB64, "e2e")
	if err != nil {
		t.Fatal(err)
	}
	cst, err := console.Open(filepath.Join(tmp, "console.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cst.Close() })
	var srv *console.Server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { srv.ServeHTTP(w, r) }))
	t.Cleanup(ts.Close)
	srv, err = console.NewServer(console.Config{
		Origin: ts.URL, Keymail: "http://keymail.invalid",
		Registry: filepath.Join(tmp, "registry.db"), Releases: rel,
		ReleasePub: pub, Key: priv, AppScheme: "http", AppsDomain: "oncarlos.test",
	}, cst)
	if err != nil {
		t.Fatal(err)
	}
	if err := cst.AddMember(console.OpsAccountID, addr, console.RoleOwner, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := cst.CreateAppIn(console.OpsAccountID, "shop", addr, time.Now()); err != nil {
		t.Fatal(err)
	}
	token, expiresAt := e2eDeviceLogin(t, ts.URL, cst, addr, "e2e@laptop")
	credFile, err := loadCredentials()
	if err != nil {
		t.Fatal(err)
	}
	credFile.put(credential{Console: ts.URL, Address: addr, Token: token, ExpiresAt: expiresAt})
	if err := credFile.save(); err != nil {
		t.Fatal(err)
	}
	return &protectionE2E{bin: bin, creds: creds, rel: rel}
}

func (e *protectionE2E) run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command(e.bin, append([]string{"protection"}, args...)...)
	cmd.Env = carlosTestEnv(t, "CARLOS_CREDENTIALS="+e.creds)
	cmd.Dir = t.TempDir()
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// carlos protection through a real console: with no flag it shows the
// switch, --record-only on and off set it in the app's own settings, and
// each answer is the approved deck's (PB-C11, PB-C12).
func TestProtectionCmdSetsAndShows(t *testing.T) {
	e := newProtectionE2E(t)
	const on, off = "Protection records only on shop. Nothing is blocked.\n", "Protection can block on shop again.\n"
	recordOnly := func() bool {
		t.Helper()
		st, _, err := telemetry.Read(context.Background(), e.rel, telemetry.AppKey(release.OpsAccount, "shop"))
		if err != nil {
			t.Fatal(err)
		}
		return telemetry.RecordOnly(st)
	}
	for _, c := range []struct {
		args []string
		want string
		on   bool
	}{
		{nil, off, false},
		{[]string{"--record-only", "on"}, on, true},
		{nil, on, true},
		{[]string{"--record-only", "off"}, off, false},
		{nil, off, false},
	} {
		args := append([]string{"--app", "shop", "--account", "bab"}, c.args...)
		out, err := e.run(t, args...)
		if err != nil || out != c.want {
			t.Fatalf("carlos protection %v: %v\n%q, want %q", c.args, err, out, c.want)
		}
		if recordOnly() != c.on {
			t.Fatalf("after carlos protection %v the stored switch is %v, want %v", c.args, !c.on, c.on)
		}
	}
	// A value that is neither is refused before anything is sent.
	if out, err := e.run(t, "--app", "shop", "--account", "bab", "--record-only", "maybe"); err == nil || !strings.Contains(out, "--record-only") {
		t.Fatalf("--record-only maybe: %v\n%s", err, out)
	}
	if recordOnly() {
		t.Fatal("a refused value wrote")
	}
	// The help line is the deck's (PB-C10).
	out, _ := e.run(t, "-h")
	if !strings.Contains(out, "carlos protection [--account a] [--app x] [--record-only on|off] [--block-probes on|off] [--except /path,/path|none]: show or set what protection does on this app") {
		t.Fatalf("help:\n%s", out)
	}
}

// carlos protection --block-probes through a real console: it sets its own
// switch and leaves record only alone, and the answer says what protection
// then does on the app. Record only blocks nothing, so while it is on that
// is the whole answer (PB-C11, PB-C12, PB-C18, PB-C19).
func TestProtectionCmdBlockProbes(t *testing.T) {
	e := newProtectionE2E(t)
	const (
		records = "Protection records only on shop. Nothing is blocked.\n"
		blocks  = "Protection can block on shop again.\n"
		probes  = "Requests for software shop doesn't run, such as WordPress and PHP pages, get a 404 and never reach it.\n"
		through = "Requests for software shop doesn't run, such as WordPress and PHP pages, are recorded and let through.\n"
	)
	stored := func() (recordOnly, blockProbes bool) {
		t.Helper()
		st, _, err := telemetry.Read(context.Background(), e.rel, telemetry.AppKey(release.OpsAccount, "shop"))
		if err != nil {
			t.Fatal(err)
		}
		return telemetry.RecordOnly(st), telemetry.BlockProbes(st)
	}
	for _, c := range []struct {
		args                    []string
		want                    string
		recordOnly, blockProbes bool
	}{
		{[]string{"--block-probes", "on"}, probes, false, true},
		{nil, blocks + probes, false, true},
		{[]string{"--record-only", "on"}, records, true, true},
		{nil, records, true, true},
		{[]string{"--block-probes", "off"}, records, true, false},
		{[]string{"--block-probes", "on"}, records, true, true},
		{[]string{"--record-only", "off"}, blocks, false, true},
		{[]string{"--block-probes", "off"}, through, false, false},
		{nil, blocks, false, false},
		{[]string{"--record-only", "on", "--block-probes", "on"}, records, true, true},
		{[]string{"--record-only", "off", "--block-probes", "on"}, blocks + probes, false, true},
		{[]string{"--record-only", "off", "--block-probes", "off"}, blocks + through, false, false},
	} {
		args := append([]string{"--app", "shop", "--account", "bab"}, c.args...)
		out, err := e.run(t, args...)
		if err != nil || out != c.want {
			t.Fatalf("carlos protection %v: %v\n%q, want %q", c.args, err, out, c.want)
		}
		if ro, bp := stored(); ro != c.recordOnly || bp != c.blockProbes {
			t.Fatalf("after carlos protection %v: record only %v, block probes %v, want %v, %v", c.args, ro, bp, c.recordOnly, c.blockProbes)
		}
	}
	// One bad value refuses the whole command before anything is sent.
	if out, err := e.run(t, "--app", "shop", "--account", "bab", "--record-only", "on", "--block-probes", "maybe"); err == nil || !strings.Contains(out, "--block-probes wants on or off") {
		t.Fatalf("--block-probes maybe: %v\n%s", err, out)
	}
	if ro, bp := stored(); ro || bp {
		t.Fatal("a refused value wrote")
	}
}

// A console from before the switch reads errors, analytics and protection from
// a PUT and nothing else. Turning block probes on or off against one is an
// error, and never touches record only, which reads an absent mode as off.
func TestProtectionBlockProbesOnAnOlderConsole(t *testing.T) {
	stored := telemetry.ProtectRecordOnly
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			json.NewEncoder(w).Encode(map[string]any{"protection": map[string]string{"mode": stored}})
			return
		}
		var body struct {
			Protection *struct {
				Mode string `json:"mode"`
			} `json:"protection"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Protection == nil {
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"error":"nothing to set: want errors, analytics, protection or more than one"}`))
			return
		}
		stored = body.Protection.Mode
		json.NewEncoder(w).Encode(map[string]string{"protection_mode": stored})
	}))
	t.Cleanup(ts.Close)
	sess := &apiSession{c: newConsoleClient(ts.URL, "person-token"), console: ts.URL}
	for _, c := range []struct {
		change map[string]string
		mode   string
	}{
		{map[string]string{"probes": telemetry.ProbesBlock}, telemetry.ProtectRecordOnly},
		{map[string]string{"probes": ""}, telemetry.ProtectRecordOnly},
		{map[string]string{"mode": "", "probes": telemetry.ProbesBlock}, ""},
	} {
		out, err := protection(context.Background(), sess, apiAcct{}, "shop", c.change)
		if err == nil || !strings.Contains(err.Error(), "predates --block-probes") || out != "" {
			t.Fatalf("%v on an older console gave %q, %v", c.change, out, err)
		}
		if stored != c.mode {
			t.Fatalf("%v on an older console left the mode %q, want %q", c.change, stored, c.mode)
		}
	}
}

// Only an older console's own answer to a body holding nothing it knows is
// read as an older console. Any other refusal is passed on as it came.
func TestProtectionBlockProbesKeepsOtherRefusals(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Write([]byte(`{}`))
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		w.Write([]byte(`{"error":"protection_probes: want block or empty"}`))
	}))
	t.Cleanup(ts.Close)
	sess := &apiSession{c: newConsoleClient(ts.URL, "person-token"), console: ts.URL}
	_, err := protection(context.Background(), sess, apiAcct{}, "shop", map[string]string{"probes": telemetry.ProbesBlock})
	if err == nil || !strings.Contains(err.Error(), "want block or empty") || strings.Contains(err.Error(), "predates") {
		t.Fatalf("a refusal from a console that knows the switch gave %v", err)
	}
}

// carlos protection --except through a real console: the list is kept while
// the switch goes off and on, each use replaces it, and the answer says what
// it does now (PB-C25 to PB-C28).
func TestProtectionCmdExceptions(t *testing.T) {
	e := newProtectionE2E(t)
	const (
		records = "Protection records only on shop. Nothing is blocked.\n"
		blocks  = "Protection can block on shop again.\n"
		probes  = "Requests for software shop doesn't run, such as WordPress and PHP pages, get a 404 and never reach it.\n"
		through = "Requests for software shop doesn't run, such as WordPress and PHP pages, are recorded and let through.\n"
		none    = "shop has no exceptions.\n"
	)
	still := func(paths string) string { return "Requests under " + paths + " still reach it.\n" }
	saved := func(paths string) string {
		return "Requests under " + paths + " will still reach shop once you turn on --block-probes.\n"
	}
	stored := func() (blocking bool, except string) {
		t.Helper()
		st, _, err := telemetry.Read(context.Background(), e.rel, telemetry.AppKey(release.OpsAccount, "shop"))
		if err != nil {
			t.Fatal(err)
		}
		return telemetry.BlockProbes(st), telemetry.ProbesExcept(st)
	}
	for _, c := range []struct {
		args     []string
		want     string
		blocking bool
		except   string
	}{
		{[]string{"--except", "/WordPress/"}, saved("/wordpress"), false, "/wordpress"},
		{nil, blocks + saved("/wordpress"), false, "/wordpress"},
		{[]string{"--block-probes", "on"}, probes + still("/wordpress"), true, "/wordpress"},
		{nil, blocks + probes + still("/wordpress"), true, "/wordpress"},
		{[]string{"--except", "/wordpress,/blog"}, probes + still("/wordpress, /blog"), true, "/wordpress,/blog"},
		{[]string{"--record-only", "on"}, records, true, "/wordpress,/blog"},
		{[]string{"--record-only", "off"}, blocks, true, "/wordpress,/blog"},
		{[]string{"--block-probes", "off"}, through + saved("/wordpress, /blog"), false, "/wordpress,/blog"},
		{[]string{"--block-probes", "on", "--except", "/pma"}, probes + still("/pma"), true, "/pma"},
		{[]string{"--except", "none"}, probes + none, true, ""},
		{[]string{"--block-probes", "off", "--except", "none"}, through + none, false, ""},
		{nil, blocks, false, ""},
	} {
		args := append([]string{"--app", "shop", "--account", "bab"}, c.args...)
		out, err := e.run(t, args...)
		if err != nil || out != c.want {
			t.Fatalf("carlos protection %v: %v\n%q, want %q", c.args, err, out, c.want)
		}
		if b, x := stored(); b != c.blocking || x != c.except {
			t.Fatalf("after carlos protection %v: blocking %v, exceptions %q, want %v, %q", c.args, b, x, c.blocking, c.except)
		}
	}
	// A bad list, or one a script left empty, turns nothing on.
	for list, want := range map[string]string{"/": "whole app", "wordpress": "starts with /", "": "--except wants"} {
		out, err := e.run(t, "--app", "shop", "--account", "bab", "--block-probes", "on", "--except", list)
		if err == nil || !strings.Contains(out, want) {
			t.Fatalf("--except %q: %v\n%s", list, err, out)
		}
		if b, x := stored(); b || x != "" {
			t.Fatalf("--except %q wrote: blocking %v, exceptions %q", list, b, x)
		}
	}
}

// v073Console is a console from v0.73.0, over the stored object *stored: it
// knows block probes and not exceptions, so it drops the list from every
// answer and every rewrite, and refuses a PUT holding only the list.
func v073Console(t *testing.T, stored *string) *apiSession {
	t.Helper()
	type protection struct {
		Mode   string `json:"mode,omitempty"`
		Probes string `json:"probes,omitempty"`
	}
	type settings struct {
		Protection *protection `json:"protection,omitempty"`
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var st settings
		if err := json.Unmarshal([]byte(*stored), &st); err != nil {
			t.Error(err)
		}
		if r.Method == http.MethodGet {
			json.NewEncoder(w).Encode(st)
			return
		}
		var body struct {
			Protection       *protection `json:"protection"`
			ProtectionProbes *string     `json:"protection_probes"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Protection == nil && body.ProtectionProbes == nil {
			w.WriteHeader(http.StatusBadRequest)
			w.Write([]byte(`{"error":"nothing to set: want errors, analytics, protection or more than one"}`))
			return
		}
		out := map[string]string{}
		if st.Protection == nil {
			st.Protection = &protection{}
		}
		if body.Protection != nil {
			st.Protection.Mode, out["protection_mode"] = body.Protection.Mode, body.Protection.Mode
		}
		if body.ProtectionProbes != nil {
			st.Protection.Probes, out["protection_probes"] = *body.ProtectionProbes, *body.ProtectionProbes
		}
		b, _ := json.Marshal(st)
		*stored = string(b)
		json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(ts.Close)
	return &apiSession{c: newConsoleClient(ts.URL, "person-token"), console: ts.URL}
}

// Against a v0.73.0 console, which is a platform rolled back or halfway
// through an update, no call of this CLI leaves block probes on without the
// exceptions the owner stored or asked for.
func TestProtectionExceptionsOnV073(t *testing.T) {
	const (
		blocking = `{"protection":{"probes":"block-except","probes_except":"/wordpress"}}`
		off      = `{"protection":{"probes":"off-except","probes_except":"/wordpress"}}`
	)
	for _, start := range []string{blocking, off, `{}`} {
		for _, c := range []struct {
			change map[string]string
			err    string
		}{
			{map[string]string{"probes": telemetry.ProbesBlock}, "exceptions"},
			{map[string]string{"probes": ""}, "exceptions"},
			{map[string]string{"mode": "", "probes": telemetry.ProbesBlock}, "exceptions"},
			{map[string]string{"except": "/wordpress"}, "predates --except"},
			{map[string]string{"mode": telemetry.ProtectRecordOnly, "probes": telemetry.ProbesBlock}, "exceptions"},
			{map[string]string{"probes": telemetry.ProbesBlock, "except": "/wordpress"}, "predates --except"},
			{map[string]string{"mode": "", "probes": telemetry.ProbesBlock, "except": "/wordpress"}, "predates --except"},
		} {
			if start == `{}` && c.err == "exceptions" {
				continue // no exceptions to lose
			}
			stored := start
			sess := v073Console(t, &stored)
			if _, err := protection(context.Background(), sess, apiAcct{}, "shop", c.change); err == nil || !strings.Contains(err.Error(), c.err) {
				t.Fatalf("%v over %s: %v, want %q", c.change, start, err, c.err)
			}
			if stored != start {
				t.Fatalf("%v over %s changed it to %s", c.change, start, stored)
			}
		}
	}
	// Named again beside a switch being turned down, the list still goes
	// first, so the refusal comes before the marker can be lost.
	for _, start := range []string{blocking, off} {
		stored := start
		sess := v073Console(t, &stored)
		if _, err := protection(context.Background(), sess, apiAcct{}, "shop", map[string]string{"probes": "", "except": "/blog"}); err == nil || stored != start {
			t.Fatalf("over %s: %v, stored %s", start, err, stored)
		}
	}
	// Record only works there, and what it rewrites still says there were
	// exceptions, so the next change to block probes is refused too.
	stored := blocking
	sess := v073Console(t, &stored)
	for _, mode := range []string{telemetry.ProtectRecordOnly, ""} {
		if _, err := protection(context.Background(), sess, apiAcct{}, "shop", map[string]string{"mode": mode}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := protection(context.Background(), sess, apiAcct{}, "shop", map[string]string{"probes": telemetry.ProbesBlock}); err == nil || strings.Contains(stored, `"block"`) {
		t.Fatalf("block probes on after a rewrite: %v, stored %s", err, stored)
	}
}

// A call that sets exceptions beside a switch makes more than one PUT:
// what blocks less, the exceptions, then what blocks more. So after each, a
// page that is excepted or let through both before and after the call still
// is, and a call that fails part way leaves it so.
func TestProtectionExceptionsOrder(t *testing.T) {
	record, block := telemetry.ProtectRecordOnly, telemetry.ProbesBlock
	var puts []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Write([]byte(`{}`))
			return
		}
		var body struct {
			Protection *struct{ Mode string }
			Probes     *string `json:"protection_probes"`
			Except     *string `json:"protection_probes_except"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		var sent []string
		out := map[string]string{}
		if body.Protection != nil {
			sent = append(sent, "mode="+body.Protection.Mode)
			out["protection_mode"] = body.Protection.Mode
		}
		if body.Probes != nil {
			sent = append(sent, "probes="+*body.Probes)
			out["protection_probes"] = *body.Probes
		}
		if body.Except != nil {
			sent = append(sent, "except="+*body.Except)
			out["protection_probes_except"] = *body.Except
		}
		puts = append(puts, strings.Join(sent, " "))
		json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(ts.Close)
	sess := &apiSession{c: newConsoleClient(ts.URL, "person-token"), console: ts.URL}
	for _, c := range []struct {
		change map[string]string
		want   string
	}{
		{map[string]string{"except": "/a"}, "except=/a"},
		{map[string]string{"probes": block, "except": "/a"}, "except=/a, probes=block"},
		{map[string]string{"probes": "", "except": ""}, "probes=, except="},
		{map[string]string{"mode": "", "except": "/a"}, "except=/a, mode="},
		{map[string]string{"mode": record, "except": ""}, "mode=record, except="},
		{map[string]string{"mode": record, "probes": block, "except": ""}, "mode=record, except=, probes=block"},
		{map[string]string{"mode": "", "probes": "", "except": "/a"}, "probes=, except=/a, mode="},
		{map[string]string{"mode": "", "probes": block, "except": "/a"}, "except=/a, mode= probes=block"},
		{map[string]string{"mode": record, "probes": "", "except": ""}, "mode=record probes=, except="},
		{map[string]string{"mode": "", "probes": block}, "mode= probes=block"},
		{map[string]string{"mode": record, "probes": block}, "mode=record probes=block"},
	} {
		puts = nil
		if _, err := protection(context.Background(), sess, apiAcct{}, "shop", c.change); err != nil || strings.Join(puts, ", ") != c.want {
			t.Fatalf("%v: %v, sent %q, want %q", c.change, err, strings.Join(puts, ", "), c.want)
		}
	}
}

// When the second PUT fails, the error says which half is set.
func TestProtectionExceptionsHalfSet(t *testing.T) {
	n := 0
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n++; n%2 == 0 {
			w.WriteHeader(http.StatusBadGateway)
			w.Write([]byte(`{"error":"could not write the setting"}`))
			return
		}
		w.Write([]byte(`{"protection_mode":"record","protection_probes_except":"/blog"}`))
	}))
	t.Cleanup(ts.Close)
	sess := &apiSession{c: newConsoleClient(ts.URL, "person-token"), console: ts.URL}
	for want, change := range map[string]map[string]string{
		"--record-only is set, but --except is not":  {"mode": telemetry.ProtectRecordOnly, "except": "/blog"},
		"--except is set, but --block-probes is not": {"probes": telemetry.ProbesBlock, "except": "/blog"},
	} {
		n = 0
		if _, err := protectionSet(context.Background(), sess, apiAcct{}, "shop", change, false); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%v: %v, want %q", change, err, want)
		}
	}
}
