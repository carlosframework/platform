package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// subdomainConsole answers the subdomain doors with handler and records
// each request as "METHOD path" and each POST body's name.
func subdomainConsole(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) (*apiSession, *[]string, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var paths, names []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.Method+" "+r.URL.RequestURI())
		if r.Method == http.MethodPost {
			var req struct {
				Name string `json:"name"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode request: %v", err)
			}
			names = append(names, req.Name)
		}
		mu.Unlock()
		handler(w, r)
	}))
	t.Cleanup(ts.Close)
	return newTestSession(ts.URL), &paths, &names
}

func writeTestJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// fastSubdomainCheck shortens set's TLS wait and replaces its handshake:
// answer decides each attempt, and the hosts tried are recorded.
func fastSubdomainCheck(t *testing.T, answer func(n int) error) *[]string {
	t.Helper()
	var mu sync.Mutex
	var tried []string
	oldEvery, oldFor, oldShake := subdomainCheckEvery, subdomainCheckFor, subdomainHandshake
	subdomainCheckEvery, subdomainCheckFor = time.Millisecond, 50*time.Millisecond
	subdomainHandshake = func(ctx context.Context, host string) error {
		mu.Lock()
		tried = append(tried, host)
		n := len(tried)
		mu.Unlock()
		return answer(n)
	}
	t.Cleanup(func() { subdomainCheckEvery, subdomainCheckFor, subdomainHandshake = oldEvery, oldFor, oldShake })
	return &tried
}

func TestAccountsSubdomainSet(t *testing.T) {
	const checkHost = "shop.harbour.apps.test"
	sess, paths, names := subdomainConsole(t, func(w http.ResponseWriter, r *http.Request) {
		writeTestJSON(w, http.StatusOK, map[string]any{"account": "bdq", "name": "harbour", "host": "harbour.apps.test",
			"foreign": []any{}, "check_host": checkHost})
	})

	// A per-host deployment: only real hosts have certificates, so only the
	// check host the console named answers, on the second handshake.
	tried := fastSubdomainCheck(t, func(n int) error {
		if n < 2 {
			return errors.New("tls: no certificate yet")
		}
		return nil
	})
	var out bytes.Buffer
	if err := runAccountsSubdomainWithSession(context.Background(), sess, "set", []string{"--account", "bdq", "harbour"}, &out); err != nil {
		t.Fatal(err)
	}
	if want := []string{"POST /api/cli/accounts/bdq/subdomain"}; !reflect.DeepEqual(*paths, want) {
		t.Fatalf("paths %v, want %v", *paths, want)
	}
	if want := []string{"harbour"}; !reflect.DeepEqual(*names, want) {
		t.Fatalf("names %v, want %v", *names, want)
	}
	text := out.String()
	for _, want := range []string{
		"account bdq has the subdomain harbour. its apps answer at <app>.harbour.apps.test, and at their old addresses too",
		"checked: " + checkHost + " answers over https",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("output lacks %q:\n%s", want, text)
		}
	}
	if want := []string{checkHost, checkHost}; !reflect.DeepEqual(*tried, want) {
		t.Fatalf("handshakes %v, want the console's check host twice", *tried)
	}

	// Still issuing when the wait ends: said, and not a failure.
	fastSubdomainCheck(t, func(int) error { return errors.New("tls: no certificate") })
	out.Reset()
	if err := runAccountsSubdomainWithSession(context.Background(), sess, "set", []string{"harbour", "--account", "bdq"}, &out); err != nil {
		t.Fatalf("a certificate still being issued must not fail set: %v", err)
	}
	if want := "the certificate for *.harbour.apps.test is still being issued. addresses under it should work in a minute or two"; !strings.Contains(out.String(), want) {
		t.Errorf("output lacks %q:\n%s", want, out.String())
	}
	if strings.Contains(out.String(), "checked:") {
		t.Errorf("a handshake that never succeeded must not be reported as checked:\n%s", out.String())
	}
}

// An account with no app under the name: the console names no check host,
// so set checks nothing and says only that the name is set.
func TestAccountsSubdomainSetWithNoAppSkipsTheCheck(t *testing.T) {
	sess, _, _ := subdomainConsole(t, func(w http.ResponseWriter, r *http.Request) {
		writeTestJSON(w, http.StatusOK, map[string]any{"account": "bdq", "name": "harbour", "host": "harbour.apps.test", "foreign": []any{}})
	})
	tried := fastSubdomainCheck(t, func(int) error { return nil })
	var out bytes.Buffer
	if err := runAccountsSubdomainWithSession(context.Background(), sess, "set", []string{"--account", "bdq", "harbour"}, &out); err != nil {
		t.Fatal(err)
	}
	if len(*tried) != 0 {
		t.Fatalf("handshakes %v, want none with no check host", *tried)
	}
	want := "account bdq has the subdomain harbour. its apps answer at <app>.harbour.apps.test, and at their old addresses too\n"
	if out.String() != want {
		t.Fatalf("output %q, want only %q", out.String(), want)
	}
}

// Every handshake runs under the one overall deadline: an attempt that
// hangs is cut off at it, and set reports still issuing.
func TestAccountsSubdomainSetHandshakesShareTheDeadline(t *testing.T) {
	sess, _, _ := subdomainConsole(t, func(w http.ResponseWriter, r *http.Request) {
		writeTestJSON(w, http.StatusOK, map[string]any{"account": "bdq", "name": "harbour", "host": "harbour.apps.test",
			"foreign": []any{}, "check_host": "shop.harbour.apps.test"})
	})
	oldEvery, oldFor, oldShake := subdomainCheckEvery, subdomainCheckFor, subdomainHandshake
	t.Cleanup(func() { subdomainCheckEvery, subdomainCheckFor, subdomainHandshake = oldEvery, oldFor, oldShake })
	subdomainCheckEvery, subdomainCheckFor = time.Millisecond, 50*time.Millisecond
	start := time.Now()
	subdomainHandshake = func(ctx context.Context, host string) error {
		if d, ok := ctx.Deadline(); !ok || d.After(start.Add(time.Second)) {
			t.Errorf("handshake deadline %v (set %v), want the overall one", d, ok)
		}
		<-ctx.Done() // hangs until the overall deadline
		return ctx.Err()
	}
	var out bytes.Buffer
	if err := runAccountsSubdomainWithSession(context.Background(), sess, "set", []string{"--account", "bdq", "harbour"}, &out); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("set waited %v past a 50ms deadline", elapsed)
	}
	if !strings.Contains(out.String(), "is still being issued") || strings.Contains(out.String(), "checked:") {
		t.Fatalf("output:\n%s", out.String())
	}

	// A handshake that returns nil only once the deadline has passed is not
	// success.
	subdomainHandshake = func(ctx context.Context, host string) error {
		<-ctx.Done()
		return nil
	}
	out.Reset()
	if err := runAccountsSubdomainWithSession(context.Background(), sess, "set", []string{"--account", "bdq", "harbour"}, &out); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "checked:") {
		t.Fatalf("a handshake past the deadline was reported as checked:\n%s", out.String())
	}
}

// Direct bucket mode and an unknown account are said in the CLI's own
// approved words, not the plan command's or the shared --app riddle.
func TestAccountsSubdomainNeedsConsoleAndNotFound(t *testing.T) {
	t.Setenv("CARLOS_DEPLOYMENT_DIR", t.TempDir())
	for _, verb := range []string{"set", "remove", "show", "inventory"} {
		args := []string{"--account", "bdq"}
		switch verb {
		case "set":
			args = append(args, "harbour")
		case "inventory":
			args = nil
		}
		err := runAccountsSubdomainWithSession(context.Background(), nil, verb, args, io.Discard)
		if err == nil || err.Error() != cliSubdomainCopyNeedsConsole {
			t.Errorf("%s in direct bucket mode: err = %v, want %q", verb, err, cliSubdomainCopyNeedsConsole)
		}
	}

	sess, _, _ := subdomainConsole(t, func(w http.ResponseWriter, r *http.Request) {
		writeTestJSON(w, http.StatusNotFound, map[string]any{"error": "404 page not found", "code": "not_found"})
	})
	for _, verb := range []string{"set", "remove", "show"} {
		args := []string{"--account", "bdq"}
		if verb == "set" {
			args = append(args, "harbour")
		}
		err := runAccountsSubdomainWithSession(context.Background(), sess, verb, args, io.Discard)
		if want := "no account bdq. check the sqid with carlos accounts list"; err == nil || err.Error() != want {
			t.Errorf("%s of an unknown account: err = %v, want %q", verb, err, want)
		}
	}
}

func TestAccountsSubdomainSetRefusalPrintsReason(t *testing.T) {
	tried := fastSubdomainCheck(t, func(int) error { return nil })

	sqidShaped := `"bcdfg" could be another account's own label later. pick a name with 7 or more letters, or with i, l, o, a digit or a hyphen in it`
	sess, _, _ := subdomainConsole(t, func(w http.ResponseWriter, r *http.Request) {
		writeTestJSON(w, http.StatusUnprocessableEntity, map[string]any{"error": sqidShaped, "code": "sqid_shaped"})
	})
	err := runAccountsSubdomainWithSession(context.Background(), sess, "set", []string{"--account", "bdq", "bcdfg"}, io.Discard)
	if err == nil || err.Error() != sqidShaped {
		t.Fatalf("err = %v, want the console's refusal as it came", err)
	}

	// A refusal about hosts lists them under its line.
	occupied := "other accounts already have hosts under harbour.apps.test:"
	sess, _, _ = subdomainConsole(t, func(w http.ResponseWriter, r *http.Request) {
		writeTestJSON(w, http.StatusConflict, map[string]any{"error": occupied, "code": "occupied",
			"hosts": []map[string]string{{"host": "shop.harbour.apps.test", "account": "bcd", "app": "shop", "source": "claim"}}})
	})
	err = runAccountsSubdomainWithSession(context.Background(), sess, "set", []string{"--account", "bdq", "harbour"}, io.Discard)
	if err == nil {
		t.Fatal("an occupied name must fail")
	}
	lines := strings.Split(err.Error(), "\n")
	if lines[0] != occupied || len(lines) != 2 || !strings.Contains(lines[1], "shop.harbour.apps.test") || !strings.Contains(lines[1], "bcd") {
		t.Fatalf("err = %q, want the refusal then the host", err.Error())
	}

	// The not-operator 404 carries only its sentence.
	notOperator := "only a platform operator can change subdomains"
	sess, _, _ = subdomainConsole(t, func(w http.ResponseWriter, r *http.Request) {
		writeTestJSON(w, http.StatusNotFound, map[string]any{"error": notOperator})
	})
	if err := runAccountsSubdomainWithSession(context.Background(), sess, "set", []string{"--account", "bdq", "harbour"}, io.Discard); err == nil || err.Error() != notOperator {
		t.Fatalf("err = %v, want %q", err, notOperator)
	}

	if len(*tried) != 0 {
		t.Fatalf("a refused set waited for a certificate: %v", *tried)
	}

	// Bad arguments stop before the network.
	hits := 0
	sess, _, _ = subdomainConsole(t, func(w http.ResponseWriter, r *http.Request) { hits++ })
	for _, args := range [][]string{{"harbour"}, {"--account", "bdq"}, {"--account", "bdq", "harbour", "extra"}, {"--account", "not a sqid", "harbour"}} {
		if err := runAccountsSubdomainWithSession(context.Background(), sess, "set", args, io.Discard); err == nil {
			t.Errorf("set %v: no error", args)
		}
	}
	if hits != 0 {
		t.Fatalf("invalid arguments reached the console %d times", hits)
	}
}

func TestAccountsSubdomainRemoveListsConflicts(t *testing.T) {
	blocked := "account bdq still has hosts under harbour.apps.test. detach them first:"
	sess, paths, _ := subdomainConsole(t, func(w http.ResponseWriter, r *http.Request) {
		writeTestJSON(w, http.StatusConflict, map[string]any{"error": blocked, "code": "remove_blocked",
			"hosts": []map[string]string{
				{"host": "blog.harbour.apps.test", "account": "bdq", "app": "shop", "source": "claim"},
				{"host": "docs.harbour.apps.test", "account": "bdq", "app": "", "source": "record"},
			}})
	})
	err := runAccountsSubdomainWithSession(context.Background(), sess, "remove", []string{"--account", "bdq"}, io.Discard)
	if err == nil {
		t.Fatal("a blocked remove must fail")
	}
	if want := []string{"DELETE /api/cli/accounts/bdq/subdomain"}; !reflect.DeepEqual(*paths, want) {
		t.Fatalf("paths %v, want %v", *paths, want)
	}
	lines := strings.Split(err.Error(), "\n")
	if lines[0] != blocked || len(lines) != 3 {
		t.Fatalf("err = %q, want the refusal and two hosts", err.Error())
	}
	if !strings.Contains(lines[1], "blog.harbour.apps.test") || !strings.Contains(lines[1], "shop") ||
		!strings.Contains(lines[2], "docs.harbour.apps.test") {
		t.Fatalf("hosts listed as %q", lines[1:])
	}

	sess, _, _ = subdomainConsole(t, func(w http.ResponseWriter, r *http.Request) {
		writeTestJSON(w, http.StatusOK, map[string]any{"account": "bdq", "name": "", "host": "", "foreign": []any{}})
	})
	var out bytes.Buffer
	if err := runAccountsSubdomainWithSession(context.Background(), sess, "remove", []string{"--account", "bdq"}, &out); err != nil {
		t.Fatal(err)
	}
	if want := "account bdq no longer has a subdomain. its apps answer only at their bdq addresses\n"; !strings.HasSuffix(out.String(), want) {
		t.Fatalf("output %q, want it to end %q", out.String(), want)
	}
}

func TestAccountsSubdomainShowListsForeign(t *testing.T) {
	sess, paths, _ := subdomainConsole(t, func(w http.ResponseWriter, r *http.Request) {
		writeTestJSON(w, http.StatusOK, map[string]any{"account": "bdq", "name": "harbour", "host": "harbour.apps.test",
			"foreign": []map[string]string{{"host": "x.harbour.apps.test", "account": "bcd", "app": "shop", "source": "record"}}})
	})
	var out bytes.Buffer
	if err := runAccountsSubdomainWithSession(context.Background(), sess, "show", []string{"--account", "bdq"}, &out); err != nil {
		t.Fatal(err)
	}
	if want := []string{"GET /api/cli/accounts/bdq/subdomain"}; !reflect.DeepEqual(*paths, want) {
		t.Fatalf("paths %v, want %v", *paths, want)
	}
	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if len(lines) != 3 || lines[0] != "account bdq has the subdomain harbour" ||
		lines[1] != "these hosts under it belong to other accounts:" ||
		!strings.Contains(lines[2], "x.harbour.apps.test") || !strings.Contains(lines[2], "bcd") {
		t.Fatalf("show output:\n%s", out.String())
	}

	sess, _, _ = subdomainConsole(t, func(w http.ResponseWriter, r *http.Request) {
		writeTestJSON(w, http.StatusOK, map[string]any{"account": "bdq", "name": "", "host": "", "foreign": []any{}})
	})
	out.Reset()
	if err := runAccountsSubdomainWithSession(context.Background(), sess, "show", []string{"--account", "bdq"}, &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "account bdq has no subdomain\n" {
		t.Fatalf("show output %q", out.String())
	}

	// The unreadable answer is the console's sentence, as it came.
	unreadable := "could not check which accounts hold names under apps.test. nothing changed. try again"
	sess, _, _ = subdomainConsole(t, func(w http.ResponseWriter, r *http.Request) {
		writeTestJSON(w, http.StatusBadGateway, map[string]any{"error": unreadable, "code": "unreadable"})
	})
	if err := runAccountsSubdomainWithSession(context.Background(), sess, "show", []string{"--account", "bdq"}, io.Discard); err == nil || err.Error() != unreadable {
		t.Fatalf("err = %v, want %q", err, unreadable)
	}
}

func TestAccountsSubdomainInventory(t *testing.T) {
	sess, paths, _ := subdomainConsole(t, func(w http.ResponseWriter, r *http.Request) {
		writeTestJSON(w, http.StatusOK, map[string]any{"apps_domain": "apps.test", "labels": []map[string]any{
			{"label": "team", "hosts": []map[string]string{
				{"host": "*.team.apps.test", "account": "bdq", "app": "shop", "source": "claim"},
				{"host": "x.team.apps.test", "account": "bcd", "app": "shop", "source": "record"},
			}},
		}})
	})
	var out bytes.Buffer
	if err := runAccountsSubdomainWithSession(context.Background(), sess, "inventory", nil, &out); err != nil {
		t.Fatal(err)
	}
	if want := []string{"GET /api/cli/system/subdomain-inventory"}; !reflect.DeepEqual(*paths, want) {
		t.Fatalf("paths %v, want %v", *paths, want)
	}
	text := out.String()
	if !strings.HasPrefix(text, "unused labels under apps.test. give one to an account to add hosts under it:\n") {
		t.Fatalf("inventory output:\n%s", text)
	}
	for _, want := range []string{"team", "*.team.apps.test", "x.team.apps.test", "bcd"} {
		if !strings.Contains(text, want) {
			t.Errorf("inventory output lacks %q:\n%s", want, text)
		}
	}

	sess, _, _ = subdomainConsole(t, func(w http.ResponseWriter, r *http.Request) {
		writeTestJSON(w, http.StatusOK, map[string]any{"apps_domain": "apps.test", "labels": []any{}})
	})
	out.Reset()
	if err := runAccountsSubdomainWithSession(context.Background(), sess, "inventory", nil, &out); err != nil {
		t.Fatal(err)
	}
	if out.String() != "every label under apps.test is an account sqid or an assigned subdomain\n" {
		t.Fatalf("inventory output %q", out.String())
	}

	// inventory takes no account and no words.
	if err := runAccountsSubdomainWithSession(context.Background(), sess, "inventory", []string{"--account", "bdq"}, io.Discard); err == nil {
		t.Error("inventory --account: no error")
	}
	if err := runAccountsSubdomainWithSession(context.Background(), sess, "inventory", []string{"team"}, io.Discard); err == nil {
		t.Error("inventory team: no error")
	}
}

// The shown host is public_host where the console sent one; matching and
// probing stay on host.
const (
	testSqidHost = "shop.bdq.apps.test"
	testNameHost = "shop.harbour.apps.test"
)

func TestInstancesTablePrintsPublicHost(t *testing.T) {
	var out bytes.Buffer
	printInstancesList(&out, []apiInstanceRecord{
		{Host: testSqidHost, PublicHost: testNameHost, Channel: "stable"},
		{Host: "blog.bdq.apps.test", Channel: "stable"},
	})
	text := out.String()
	if !strings.Contains(text, testNameHost) || strings.Contains(text, testSqidHost) {
		t.Fatalf("table must show the public host, not the sqid host:\n%s", text)
	}
	if !strings.Contains(text, "blog.bdq.apps.test") {
		t.Fatalf("a record with no public host shows its host:\n%s", text)
	}
}

func TestDeployWatchPrintsPublicHostProbesHost(t *testing.T) {
	recs := []apiInstanceRecord{{Host: testSqidHost, PublicHost: testNameHost}, {Host: "blog.bdq.apps.test"}}
	targets := watchTargetsFor([]string{testSqidHost, "blog.bdq.apps.test"}, recs, "")
	if targets[0].Host != testSqidHost || targets[0].Origin != "https://"+testSqidHost || targets[0].Display != testNameHost {
		t.Fatalf("target %+v: probe the sqid host, show the name host", targets[0])
	}
	if targets[1].shown() != "blog.bdq.apps.test" {
		t.Fatalf("target %+v: no public host shows the host", targets[1])
	}

	// The rollout watch reads the box's report by host and prints the name.
	var out bytes.Buffer
	var calls atomic.Int64
	list := sweeps(&calls, []apiInstanceRecord{
		{Host: testSqidHost, PublicHost: testNameHost, Rollout: &apiRollout{Box: "x1", Installed: B, Serving: B, Awake: true, SchedulerIdle: true}},
	})
	if err := testWatch(&out, list, noURL(t)).run(targets[:1]); err != nil {
		t.Fatalf("watch: %v\n%s", err, out.String())
	}
	if want := watchWordSwapped + " https://" + testNameHost; !strings.Contains(out.String(), want) || strings.Contains(out.String(), testSqidHost) {
		t.Fatalf("output %q, want %q and no sqid host", out.String(), want)
	}

	// The URL watch polls the origin built from host and prints the name,
	// live or timed out.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Carlos-Version", B)
	}))
	defer srv.Close()
	live := []watchTarget{{Host: testSqidHost, Display: testNameHost, Origin: srv.URL}}
	out.Reset()
	if err := watchVersion(&out, live, B, time.Second, 5*time.Millisecond, nil); err != nil {
		t.Fatal(err)
	}
	if want := "live https://" + testNameHost; !strings.Contains(out.String(), want) {
		t.Fatalf("output %q, want %q", out.String(), want)
	}
	err := watchVersion(io.Discard, live, "b-never", 20*time.Millisecond, 5*time.Millisecond, &watchDiagnostics{
		wakeReason: func(host string) string {
			if host != testSqidHost {
				t.Errorf("wake reason asked for %q, want the probed host", host)
			}
			return ""
		},
	})
	if err == nil || !strings.Contains(err.Error(), testNameHost) || strings.Contains(err.Error(), testSqidHost) {
		t.Fatalf("timeout report %v, want the name host only", err)
	}
}

func TestDeployAnnouncementPrintsPublicHost(t *testing.T) {
	recs := []apiInstanceRecord{{Host: testSqidHost, PublicHost: testNameHost}}
	if got, want := deployingLine([]string{testSqidHost}, "stable", publicHosts(recs)), "deploying https://"+testNameHost; got != want {
		t.Fatalf("deployingLine = %q, want %q", got, want)
	}
	if got, want := deployingLine([]string{"blog.bdq.apps.test"}, "stable", publicHosts(recs)), "deploying https://blog.bdq.apps.test"; got != want {
		t.Fatalf("deployingLine = %q, want %q", got, want)
	}
}

func TestRoutesPrintsPublicHost(t *testing.T) {
	useTempCredentials(t)
	// A neutral console: account bdq with app shop, answering the account
	// list and shop's routes.
	rows := []map[string]any{
		{"host": testSqidHost, "public_host": testNameHost, "kind": "instance", "upstream": "127.0.0.1:9001",
			"channel": "stable", "status": "ready", "health": "Running"},
		{"host": "blog.bdq.apps.test", "kind": "instance", "upstream": "127.0.0.1:9002",
			"channel": "stable", "status": "ready", "health": "Running"},
	}
	origin := signedInConsole(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/cli/apps":
			json.NewEncoder(w).Encode(map[string]any{"accounts": []map[string]any{
				{"sqid": "bdq", "name": "harbour", "role": "owner", "apps": []string{"shop"}},
			}})
		case "/api/cli/apps/bdq/shop/routes":
			json.NewEncoder(w).Encode(map[string]any{"routes": rows})
		default:
			http.NotFound(w, r)
		}
	})
	var out bytes.Buffer
	old := stdout
	stdout = &out
	t.Cleanup(func() { stdout = old })

	// --match matches host, the identity: "bdq" finds both rows.
	runRoutes([]string{"-app", "shop", "-account-id", "bdq", "-console", origin, "-match", "bdq"})
	text := out.String()
	if !strings.Contains(text, testNameHost) || strings.Contains(text, testSqidHost) {
		t.Fatalf("routes must show the public host, not the sqid host:\n%s", text)
	}
	if !strings.Contains(text, "blog.bdq.apps.test") {
		t.Fatalf("a row with no public host shows its host:\n%s", text)
	}
	if n := strings.Count(text, "Running"); n != 2 {
		t.Fatalf("--match bdq matched %d rows, want 2:\n%s", n, text)
	}
}

// A first static deploy mints the app's platform host; the create door's
// public_host rides through to the announcement and the watch, which still
// dials the sqid host (Task 7 fix round 1, I2).
func TestFirstStaticDeployPrintsPublicHost(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	fc := newDeployFakeConsole(t, "sha0001")
	fc.mintDomain, fc.mintPublicDomain = "bdq.apps.test", "harbour.apps.test"
	credFile, err := loadCredentials()
	if err != nil {
		t.Fatal(err)
	}
	credFile.put(credential{Console: fc.ts.URL, Address: "a@example.com", Token: "cli-token",
		ExpiresAt: time.Now().Add(time.Hour)})
	if err := credFile.save(); err != nil {
		t.Fatal(err)
	}
	edgeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Carlos-Version", "sha0001")
	}))
	defer edgeSrv.Close()
	var mu sync.Mutex
	var dialed []string
	origOrigin := watchOrigin
	watchOrigin = func(h string) string {
		mu.Lock()
		dialed = append(dialed, h)
		mu.Unlock()
		return edgeSrv.URL
	}
	defer func() { watchOrigin = origOrigin }()
	siteDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(siteDir, "index.html"), []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}

	buf := captureStdout(t)
	runDeploy([]string{"-app", "shop", "-account", "bdq", "-kind", "static", "-version", "sha0001",
		"-channel", "stable", "-timeout", "5s", siteDir})
	out := buf.String()
	if fc.callIndex("POST /api/cli/apps/bdq/shop/instances") < 0 {
		t.Fatalf("the platform host was never minted: %v\n%s", fc.calls, out)
	}
	for _, want := range []string{"deploying https://" + testNameHost, "live https://" + testNameHost} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(dialed, []string{testSqidHost}) {
		t.Fatalf("watch dialed %v, want the sqid host only", dialed)
	}
}
