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
	if !strings.Contains(out, "carlos protection [--account a] [--app x] [--record-only on|off] [--block-probes on|off]: show or set what protection does on this app") {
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
