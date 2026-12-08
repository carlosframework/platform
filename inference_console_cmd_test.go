package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// infFake is a console that answers each "METHOD path" with a queue of
// answers (the last repeats) and records every request with its body.
type infFake struct {
	mu      sync.Mutex
	url     string // the fake console's origin
	answers map[string][]infFakeAnswer
	reqs    []string
	bodies  []string
}

type infFakeAnswer struct {
	status int
	body   string
}

// infHang is an answer that holds the request until the client gives up
// on it (a console that never answers), then answers nothing.
var infHang = infFakeAnswer{status: -1}

func newInfFake(t *testing.T) *infFake {
	t.Helper()
	f := &infFake{answers: map[string][]infFakeAnswer{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		key := r.Method + " " + r.URL.Path
		if r.URL.RawQuery != "" {
			key += "?" + r.URL.RawQuery
		}
		f.mu.Lock()
		f.reqs = append(f.reqs, key)
		f.bodies = append(f.bodies, string(raw))
		q := f.answers[key]
		var a infFakeAnswer
		switch {
		case len(q) == 0:
			a = infFakeAnswer{http.StatusNotFound, "404 page not found\n"}
		case len(q) == 1:
			a = q[0]
		default:
			a, f.answers[key] = q[0], q[1:]
		}
		f.mu.Unlock()
		if a == infHang {
			select {
			case <-r.Context().Done():
			case <-time.After(10 * time.Second):
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(a.status)
		io.WriteString(w, a.body)
	}))
	t.Cleanup(srv.Close)
	f.url = srv.URL
	clearDeploymentEnv(t)
	useTempCredentials(t)
	t.Setenv("CARLOS_CONSOLE", srv.URL)
	t.Setenv("CARLOS_SERVICE_TOKEN", "tok")
	return f
}

// on queues answers for key.
func (f *infFake) on(key string, answers ...infFakeAnswer) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers[key] = append(f.answers[key], answers...)
}

func (f *infFake) requests() ([]string, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.reqs...), append([]string(nil), f.bodies...)
}

func infOK(body string) infFakeAnswer { return infFakeAnswer{http.StatusOK, body} }

// infTicks makes the credit wait's ticker fire at once, n times at most,
// and counts nothing itself: the fake counts the polls.
func infTicks(t *testing.T) {
	t.Helper()
	orig := inferenceCreditTicker
	inferenceCreditTicker = func() (<-chan time.Time, func()) {
		c := make(chan time.Time, inferenceCreditPolls+1)
		for range inferenceCreditPolls + 1 {
			c <- time.Time{}
		}
		return c, func() {}
	}
	t.Cleanup(func() { inferenceCreditTicker = orig })
}

// infRun runs a verb with stdout captured, returning what it printed and
// its error.
func infRun(t *testing.T, run func([]string) error, args ...string) (string, error) {
	t.Helper()
	buf := captureStdout(t)
	err := run(args)
	return buf.String(), err
}

func infWant(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s:\n%s\nwant:\n%s", what, got, want)
	}
}

const infDeploymentOK = `"deployment":{"gateway":"https://inference.example.com","host":"inference.example.com",` +
	`"box_expected":"box-a1","box_seen":"box-a1","cut_off_title":"after a disable, the gateway stops accepting the key:",` +
	`"cut_off":[{"label":"bucket reachable","value":"in about 60 s, at its next read"},` +
	`{"label":"bucket reads failing","value":"within 15 min, when its lease runs out"},` +
	`{"label":"an older list replayed","value":"within 1 hour, when that list expires"}],` +
	`"behind":false,"published_revision":412,"published_at":"2026-11-30 14:15:03Z","publish_owed":false,"too_large":false,"lines":[]}`

const infCutOffsOut = "after a disable, the gateway stops accepting the key:\n" +
	"  bucket reachable        in about 60 s, at its next read\n" +
	"  bucket reads failing    within 15 min, when its lease runs out\n" +
	"  an older list replayed  within 1 hour, when that list expires\n"

// infDeployRowsOut is infDeploymentOK's gateway rows in app status.
const infDeployRowsOut = "  gateway         https://inference.example.com\n" +
	"  gateway box     box-a1, as expected\n" +
	"  published       revision 412 at 2026-11-30 14:15:03Z\n"

const infIdentity = "k3x9a:shop:9f2c4e1a0b3d5c7e:4a1b2c3d4e5f6a7b"

func TestInferenceEnableOutput(t *testing.T) {
	const path = "POST /api/cli/apps/k3x9a/shop/inference/enable"
	body := `{"app":"shop","enabled":true,"incarnation":"9f2c4e1a0b3d5c7e","generation":"4a1b2c3d4e5f6a7b",` +
		`"identity":"` + infIdentity + `","phase":"done","enabled_at":"2026-11-30 14:02:11Z","changed":true}` + "\n"
	t.Run("enabled", func(t *testing.T) {
		f := newInfFake(t)
		f.on(path, infOK(body))
		out, err := infRun(t, runInferenceEnable, "-app", "shop", "-account", "k3x9a")
		if err != nil {
			t.Fatal(err)
		}
		infWant(t, "enable", out, "inference enabled for shop\n"+
			"  identity    "+infIdentity+"\n"+
			"  delivered   CARLOS_INFERENCE, in the app's config\n"+
			"each route picks up the key when the platform restarts it with the new config; a\n"+
			"hibernating route waits until it wakes. to follow it, run:\n"+
			"  carlos inference status -app shop\n")
		if reqs, _ := f.requests(); len(reqs) != 1 || reqs[0] != path {
			t.Errorf("requests %v, want one %s", reqs, path)
		}
	})
	t.Run("already", func(t *testing.T) {
		f := newInfFake(t)
		f.on(path, infOK(strings.Replace(body, `"changed":true`, `"changed":false`, 1)))
		out, err := infRun(t, runInferenceEnable, "-app", "shop", "-account", "k3x9a")
		if err != nil {
			t.Fatal(err)
		}
		infWant(t, "enable again", out, "inference is already enabled for shop; nothing changed\n"+
			"  identity    "+infIdentity+"\n"+
			"  delivered   CARLOS_INFERENCE, in the app's config\n")
	})
	t.Run("not yet published", func(t *testing.T) {
		f := newInfFake(t)
		msg := "enabled, not yet published: the gateway accepts the key once the console publishes; carlos inference status shows when"
		f.on(path, infFakeAnswer{http.StatusAccepted, strings.Replace(body, `"changed":true`, `"changed":true,"message":"`+msg+`"`, 1)})
		out, err := infRun(t, runInferenceEnable, "-app", "shop", "-account", "k3x9a")
		if err != nil {
			t.Fatal(err)
		}
		infWant(t, "enable 202", out, "inference enabled for shop\n"+
			"  identity    "+infIdentity+"\n"+
			"  delivered   CARLOS_INFERENCE, in the app's config\n"+
			"enabled, not yet published: the gateway accepts the key once the console\n"+
			"publishes; carlos inference status shows when\n")
	})
	t.Run("json passes the body through", func(t *testing.T) {
		f := newInfFake(t)
		f.on(path, infOK(body))
		out, err := infRun(t, runInferenceEnable, "-app", "shop", "-account", "k3x9a", "-json")
		if err != nil {
			t.Fatal(err)
		}
		infWant(t, "enable -json", out, body)
	})
	t.Run("account-id is exact", func(t *testing.T) {
		f := newInfFake(t)
		f.on("POST /api/cli/apps/kxqab/shop/inference/enable?exact=sqid", infOK(body))
		if _, err := infRun(t, runInferenceEnable, "-app", "shop", "-account-id", "kxqab"); err != nil {
			t.Fatal(err)
		}
	})
}

func TestInferenceDisableShowsCutOffs(t *testing.T) {
	const path = "POST /api/cli/apps/k3x9a/shop/inference/disable"
	body := `{"app":"shop","enabled":false,"phase":"done","disabled_at":"2026-11-30 15:00:00Z","changed":true,` +
		`"cut_off_title":"after a disable, the gateway stops accepting the key:",` +
		`"cut_off":[{"label":"bucket reachable","value":"in about 60 s, at its next read"},` +
		`{"label":"bucket reads failing","value":"within 15 min, when its lease runs out"},` +
		`{"label":"an older list replayed","value":"within 1 hour, when that list expires"}]}`
	f := newInfFake(t)
	f.on(path, infOK(body))
	out, err := infRun(t, runInferenceDisable, "-app", "shop", "-account", "k3x9a")
	if err != nil {
		t.Fatal(err)
	}
	infWant(t, "disable", out, "inference disabled for shop\n"+infCutOffsOut+
		"CARLOS_INFERENCE is removed from the app's config\n")

	f = newInfFake(t)
	f.on(path, infOK(strings.Replace(body, `"changed":true`, `"changed":false`, 1)))
	out, err = infRun(t, runInferenceDisable, "-app", "shop", "-account", "k3x9a")
	if err != nil {
		t.Fatal(err)
	}
	infWant(t, "disable again", out, "inference is already disabled for shop; nothing changed\n")

	f = newInfFake(t)
	msg := "disabled, not yet published: the gateway's current list expires within an hour, so the key stops working by then at the latest"
	f.on(path, infFakeAnswer{http.StatusAccepted, strings.Replace(body, `"changed":true`, `"changed":true,"message":"`+msg+`"`, 1)})
	out, err = infRun(t, runInferenceDisable, "-app", "shop", "-account", "k3x9a")
	if err != nil {
		t.Fatal(err)
	}
	infWant(t, "disable 202", out, "inference disabled for shop\n"+
		"disabled, not yet published: the gateway's current list expires within an hour,\n"+
		"so the key stops working by then at the latest\n")
}

// infAppBody is an app status answer: the row's fields, then the
// deployment.
func infAppBody(row string, deployment string) string {
	return `{` + row + `,` + deployment + `}`
}

const infEnabledRow = `"app":"shop","enabled":true,"incarnation":"9f2c4e1a0b3d5c7e","generation":"4a1b2c3d4e5f6a7b",` +
	`"identity":"` + infIdentity + `","phase":"done","enabled_at":"2026-11-30 14:02:11Z","drifted":false,"lines":[]`

func TestInferenceStatusOutputs(t *testing.T) {
	const path = "GET /api/cli/apps/k3x9a/shop/inference"
	adopted := `"adopted":[{"host":"shop.example.com","state":"adopted"},{"host":"api.shop.example.com","state":"adopted"}]`
	head := "inference for shop: enabled\n"
	rows := func(routes string) string {
		return "  identity        " + infIdentity + "\n" +
			"  enabled at      2026-11-30 14:02:11Z\n" +
			"  routes\n" + routes +
			"  gateway         https://inference.example.com\n" +
			"  gateway box     box-a1, as expected\n" +
			"  published       revision 412 at 2026-11-30 14:15:03Z\n"
	}
	both := "    shop.example.com        adopted\n    api.shop.example.com    adopted\n"
	behindDep := strings.Replace(infDeploymentOK, `"behind":false,`,
		`"behind":true,"behind_since":"2026-11-30 13:00:00Z","last_detected_restore":"2026-11-30 13:00:00Z",`, 1)
	behindDep = strings.Replace(behindDep, `"lines":[]`, `"lines":["console behind the bucket: run carlos inference authority recover"]`, 1)
	noGateway := `"deployment":{"gateway":"","host":"","box_expected":"","box_seen":"","cut_off_title":"after a disable, the gateway stops accepting the key:",` +
		`"cut_off":[],"behind":false,"publish_owed":false,"too_large":false,` +
		`"lines":["this deployment runs no inference gateway (CONSOLE_INFERENCE_URL is not set); ask the operator to set one up"]}`
	cases := []struct {
		name, body, want string
	}{
		{"enabled and adopted", infAppBody(infEnabledRow+","+adopted, infDeploymentOK),
			head + rows(both) + infCutOffsOut},
		{"a route hibernating", infAppBody(infEnabledRow+`,"adopted":[{"host":"shop.example.com","state":"hibernating"}]`, infDeploymentOK),
			head + rows("    shop.example.com        hibernating: picks up the key when it wakes\n") + infCutOffsOut},
		{"a route whose restart failed", infAppBody(infEnabledRow+`,"adopted":[{"host":"shop.example.com","state":"restart-failed","error":"exit status 1"}]`, infDeploymentOK),
			head + rows("    shop.example.com        restart failed: exit status 1\n") + infCutOffsOut},
		{"drifted", infAppBody(strings.Replace(infEnabledRow, `"drifted":false,"lines":[]`,
			`"drifted":true,"drifted_at":"2026-11-30 15:00:00Z","lines":["bundle drifted: run disable then enable",`+
				`"CARLOS_INFERENCE in the app's config is not the key the console wrote; drifted since 2026-11-30 15:00:00Z"]`, 1)+","+adopted, infDeploymentOK),
			head + "bundle drifted: run disable then enable\n" +
				"CARLOS_INFERENCE in the app's config is not the key the console wrote; drifted\n" +
				"since 2026-11-30 15:00:00Z\n" + rows(both) + infCutOffsOut},
		{"console behind", infAppBody(infEnabledRow+","+adopted, behindDep),
			head + "console behind the bucket: run carlos inference authority recover\n" +
				"behind since 2026-11-30 13:00:00Z\n" + rows(both) +
				"  last recover            never\n" +
				"  last detected restore   2026-11-30 13:00:00Z\n" + infCutOffsOut},
		{"no gateway", infAppBody(`"app":"shop","enabled":false,"phase":"","adopted":[],"drifted":false,"lines":[]`, noGateway),
			"inference for shop: not enabled\n" +
				"this deployment runs no inference gateway (CONSOLE_INFERENCE_URL is not set);\n" +
				"ask the operator to set one up\n"},
		{"not enabled", infAppBody(`"app":"shop","enabled":false,"phase":"","adopted":[],"drifted":false,"lines":[]`, infDeploymentOK),
			"inference for shop: not enabled\n" +
				"to turn it on, run carlos inference enable -app shop\n"},
		{"config cleanup failing", infAppBody(`"app":"shop","enabled":false,"phase":"config","adopted":[],"drifted":false,`+
			`"cleanup_error":"bucket unavailable","cleanup_failed_at":"2026-11-30 15:05:00Z","lines":[]`, infDeploymentOK),
			"inference for shop: disabled\n" +
				"still turning off: the console finishes this within a few minutes\n" +
				"updating the app's config failed at 2026-11-30 15:05:00Z: bucket unavailable;\n" +
				"the console retries every 5 minutes\n" + infDeployRowsOut + infCutOffsOut},
		// Fable final P2-1: with the publisher off, nothing finishes on its
		// own; status says to run disable again, and makes no retry promise.
		{"config cleanup failing, publisher off", infAppBody(`"app":"shop","enabled":false,"phase":"config","adopted":[],"drifted":false,`+
			`"cleanup_error":"bucket unavailable","cleanup_failed_at":"2026-11-30 15:05:00Z","lines":[]`,
			strings.Replace(noGateway, `"too_large":false,`, `"too_large":false,"publisher_off":true,`, 1)),
			"inference for shop: disabled\n" +
				"this deployment runs no inference gateway (CONSOLE_INFERENCE_URL is not set);\n" +
				"ask the operator to set one up\n" +
				"still turning off: the console publishes nothing here, so run carlos inference\n" +
				"disable -app shop again to finish\n" +
				"updating the app's config failed at 2026-11-30 15:05:00Z: bucket unavailable\n"},
		{"disabled while behind", infAppBody(`"app":"shop","enabled":false,"phase":"done","adopted":[],"drifted":false,"lines":[]`, behindDep),
			"inference for shop: disabled\n" +
				"console behind the bucket: run carlos inference authority recover\n" +
				"behind since 2026-11-30 13:00:00Z\n" + infDeployRowsOut +
				"  last recover            never\n" +
				"  last detected restore   2026-11-30 13:00:00Z\n" + infCutOffsOut},
		{"no routes, box elsewhere, never published", infAppBody(infEnabledRow+`,"adopted":[]`,
			strings.NewReplacer(`"box_seen":"box-a1"`, `"box_seen":"box-b2"`, `"published_revision":412,`, ``).Replace(infDeploymentOK)),
			head + "  identity        " + infIdentity + "\n" +
				"  enabled at      2026-11-30 14:02:11Z\n" +
				"  routes          no routes yet; the key waits in the app's config for the first\n" +
				"                  one\n" +
				"  gateway         https://inference.example.com\n" +
				"  gateway box     box-b2, but the console expects box-a1; the gateway serves\n" +
				"                  nothing until they match\n" +
				"  published       nothing yet\n" + infCutOffsOut},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newInfFake(t)
			f.on(path, infOK(c.body))
			out, err := infRun(t, runInferenceStatus, "-app", "shop", "-account", "k3x9a")
			if err != nil {
				t.Fatal(err)
			}
			infWant(t, c.name, out, c.want)
		})
	}
}

func TestInferenceAccountStatusOutput(t *testing.T) {
	const path = "GET /api/cli/accounts/k3x9a/inference"
	app := func(name, row string) string {
		return `{"app":"` + name + `",` + row + `,"lines":[]}`
	}
	apps := `"apps":[` +
		app("shop", `"enabled":true,"phase":"done","drifted":false,"adopted":[{"host":"a","state":"adopted"},{"host":"b","state":"adopted"}]`) + `,` +
		app("api", `"enabled":true,"phase":"done","drifted":false,"adopted":[]`) + `,` +
		app("worker", `"enabled":false,"phase":"done","drifted":false,"adopted":[]`) + `]`
	body := `{"account":"k3x9a","currency":"eur","balance":"41.250000","balance_state":"known","open_grants":3,` +
		`"heartbeat_age":"2 min","heartbeat_stale":false,"last_read_age":"1 min","lease_live":true,` +
		`"unapplied":["3f9a0c1d2e4b5a6978c1d2e3f4a5b6c7","7d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a"],"refused":[],"unknown":2,` +
		apps + `,` + infDeploymentOK + `}`
	want := "inference for account k3x9a\n" +
		"  currency                eur\n" +
		"  balance                 41.250000 eur\n" +
		"  open grants             3\n" +
		"  heartbeat               written 2 min ago by box-a1\n" +
		"  last bucket read        1 min ago\n" +
		"  not yet applied         3f9a0c1d2e4b5a6978c1d2e3f4a5b6c7\n" +
		"                          7d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a\n" +
		"  2 credits are older than 90 days; the gateway no longer reports them, so\n" +
		"  whether they were applied is unknown\n" +
		"  apps\n" +
		"    shop                  enabled, 2 of 2 routes adopted\n" +
		"    api                   enabled, no routes yet\n" +
		"    worker                disabled\n" +
		"  gateway                 https://inference.example.com\n" +
		"  gateway box             box-a1, as expected\n" +
		"  last recover            never\n" +
		"  last detected restore   none\n"
	f := newInfFake(t)
	f.on(path, infOK(body))
	out, err := infRun(t, runInferenceStatus, "-account", "k3x9a")
	if err != nil {
		t.Fatal(err)
	}
	infWant(t, "account status", out, want)

	// Stale, refused credits, a heartbeat that does not list the account,
	// no currency yet.
	stale := strings.NewReplacer(`"currency":"eur","balance":"41.250000","balance_state":"known"`,
		`"currency":"","balance":"","balance_state":"not-listed"`,
		`"heartbeat_stale":false`, `"heartbeat_stale":true`,
		`"refused":[]`, `"refused":["0a0b0c0d0e0f0a1b2c3d4e5f6a7b8c9d"]`,
		`"unapplied":["3f9a0c1d2e4b5a6978c1d2e3f4a5b6c7","7d1e2f3a4b5c6d7e8f9a0b1c2d3e4f5a"]`, `"unapplied":[]`,
		`"unknown":2`, `"unknown":0`).Replace(body)
	f = newInfFake(t)
	f.on(path, infOK(stale))
	out, err = infRun(t, runInferenceStatus, "-account", "k3x9a")
	if err != nil {
		t.Fatal(err)
	}
	infWant(t, "account status, stale", out, "inference for account k3x9a\n"+
		"the gateway's last heartbeat is over 15 minutes old, so these figures may be out\n"+
		"of date\n"+
		"  currency                not set yet; the first credit sets it\n"+
		"  balance                 unknown: the gateway has not read this account's first\n"+
		"                          credit or currency yet\n"+
		"  open grants             3\n"+
		"  heartbeat               written 2 min ago by box-a1\n"+
		"  last bucket read        1 min ago\n"+
		"  not yet applied         none\n"+
		"  refused, never applied  0a0b0c0d0e0f0a1b2c3d4e5f6a7b8c9d\n"+
		"  apps\n"+
		"    shop                  enabled, 2 of 2 routes adopted\n"+
		"    api                   enabled, no routes yet\n"+
		"    worker                disabled\n"+
		"  gateway                 https://inference.example.com\n"+
		"  gateway box             box-a1, as expected\n"+
		"  last recover            never\n"+
		"  last detected restore   none\n")

	// No heartbeat at all.
	none := strings.NewReplacer(`"balance_state":"known"`, `"balance_state":"no-heartbeat"`, `"balance":"41.250000"`, `"balance":""`,
		`"heartbeat_age":"2 min"`, `"heartbeat_age":""`).Replace(body)
	f = newInfFake(t)
	f.on(path, infOK(none))
	out, err = infRun(t, runInferenceStatus, "-account", "k3x9a")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "  balance                 unknown: the gateway has not written a heartbeat yet\n") ||
		strings.Contains(out, "heartbeat  ") || strings.Contains(out, "bucket read") {
		t.Errorf("account status, no heartbeat:\n%s", out)
	}

	// Astra final P2-4: a fresh heartbeat from a gateway whose lease ran
	// out (its bucket reads keep failing) is an outage, not a quiet line;
	// one that has never read the bucket is too.
	for _, c := range []struct{ name, read, row string }{
		{"lease run out", `"last_read_age":"16 min","lease_live":false`, "16 min ago"},
		{"never read", `"last_read_age":"","lease_live":false`, "never"},
	} {
		lapsed := strings.Replace(body, `"last_read_age":"1 min","lease_live":true`, c.read, 1)
		f = newInfFake(t)
		f.on(path, infOK(lapsed))
		out, err = infRun(t, runInferenceStatus, "-account", "k3x9a")
		if err != nil {
			t.Fatal(err)
		}
		infWant(t, "account status, "+c.name, out, "inference for account k3x9a\n"+
			"the gateway's lease is no longer valid: it is serving no requests; ask an\n"+
			"operator to check bucket access and console publishing\n"+
			strings.Replace(strings.TrimPrefix(want, "inference for account k3x9a\n"),
				"  last bucket read        1 min ago\n", "  last bucket read        "+c.row+"\n", 1))
	}
}

func TestInferenceModelsOutput(t *testing.T) {
	const path = "GET /api/cli/accounts/k3x9a/inference/models"
	body := `{"account":"k3x9a","currency":"eur","billing_stand_in":false,"models":[` +
		`{"alias":"fast","input":"0.150000","cached_input":"0.075000","output":"0.600000","max_tokens_default":4096,"max_tokens_cap":16384,"reasoning_efforts":[]},` +
		`{"alias":"deep","input":"1.250000","cached_input":"0.125000","output":"10.000000","max_tokens_default":8192,"max_tokens_cap":65536,"reasoning_efforts":["low","medium","high"]}]}`
	f := newInfFake(t)
	f.on(path, infOK(body))
	out, err := infRun(t, runInferenceModels, "-account", "k3x9a")
	if err != nil {
		t.Fatal(err)
	}
	infWant(t, "models", out, "models priced in eur, per million tokens\n"+
		"  model   input      cached     output      max tokens         reasoning\n"+
		"  fast    0.150000   0.075000   0.600000    4096 (cap 16384)   none\n"+
		"  deep    1.250000   0.125000   10.000000   8192 (cap 65536)   low,medium,high\n")

	f = newInfFake(t)
	f.on(path, infOK(strings.Replace(body, `"billing_stand_in":false`, `"billing_stand_in":true`, 1)))
	out, err = infRun(t, runInferenceModels, "-account", "k3x9a")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "models priced in eur, per million tokens\n"+
		"the account has no inference currency yet; these are priced in its billing\n"+
		"currency, eur, which its first credit uses by default\n  model") {
		t.Errorf("models, billing stand-in:\n%s", out)
	}

	f = newInfFake(t)
	msg := "no balance yet: once an operator credits this account, the models priced in its currency are listed here"
	f.on(path, infOK(`{"account":"k3x9a","currency":"","billing_stand_in":false,"models":[],"message":"`+msg+`"}`))
	out, err = infRun(t, runInferenceModels, "-account", "k3x9a")
	if err != nil {
		t.Fatal(err)
	}
	infWant(t, "models, no currency", out, "no balance yet: once an operator credits this account, the models priced in its\ncurrency are listed here\n")

	f = newInfFake(t)
	f.on(path, infOK(`{"account":"k3x9a","currency":"usd","billing_stand_in":false,"models":[]}`))
	out, err = infRun(t, runInferenceModels, "-account", "k3x9a")
	if err != nil {
		t.Fatal(err)
	}
	infWant(t, "models, none priced", out, "no models are priced in usd yet\n")

	f = newInfFake(t)
	f.on(path, infOK(body))
	out, err = infRun(t, runInferenceModels, "-account", "k3x9a", "-json")
	if err != nil {
		t.Fatal(err)
	}
	infWant(t, "models -json", out, body+"\n")
}

const (
	infCreditID   = "3f9a0c1d2e4b5a6978c1d2e3f4a5b6c7"
	infCreditPath = "/api/cli/system/inference/credits"
)

func TestInferenceCreditWaits(t *testing.T) {
	saved := `{"id":"` + infCreditID + `","account":"k3x9a","amount":"25.000000","currency":"eur",` +
		`"wait":"/api/cli/system/inference/credits/` + infCreditID + `","revision":413}`
	pending := infOK(`{"id":"` + infCreditID + `","state":"pending","currency":"eur","message":"m","wait":"w"}`)
	applied := infOK(`{"id":"` + infCreditID + `","state":"applied","balance":"66.250000","currency":"eur"}`)
	wait := "GET " + infCreditPath + "/" + infCreditID
	polls := func(f *infFake) int {
		reqs, _ := f.requests()
		n := 0
		for _, r := range reqs {
			if r == wait {
				n++
			}
		}
		return n
	}
	head := "saved credit " + infCreditID + ": 25.000000 eur to account k3x9a\n" +
		"waiting up to 2 min for the gateway to apply it\n"

	t.Run("pending, pending, applied", func(t *testing.T) {
		infTicks(t)
		f := newInfFake(t)
		f.on("POST "+infCreditPath, infFakeAnswer{http.StatusCreated, saved})
		f.on(wait, pending, pending, applied)
		out, err := infRun(t, runInferenceCredit, "-account", "k3x9a", "-amount", "25", "-note", "first top-up")
		if err != nil {
			t.Fatal(err)
		}
		infWant(t, "credit", out, head+"applied: the balance is now 66.250000 eur\n")
		if n := polls(f); n != 3 {
			t.Errorf("%d polls, want 3", n)
		}
		_, bodies := f.requests()
		var req map[string]any
		if err := json.Unmarshal([]byte(bodies[0]), &req); err != nil {
			t.Fatal(err)
		}
		if req["account"] != "k3x9a" || req["amount"] != "25" || req["note"] != "first top-up" || req["currency"] != nil {
			t.Errorf("credit body %s: the amount travels as a decimal string, currency only when given", bodies[0])
		}
	})
	t.Run("always pending", func(t *testing.T) {
		infTicks(t)
		f := newInfFake(t)
		f.on("POST "+infCreditPath, infFakeAnswer{http.StatusCreated, saved})
		f.on(wait, pending)
		out, err := infRun(t, runInferenceCredit, "-account", "k3x9a", "-amount", "-1.5")
		if err != nil {
			t.Fatal(err)
		}
		infWant(t, "credit pending", out, head+
			"pending: the gateway has not applied it yet; check again with carlos inference\n"+
			"credit wait "+infCreditID+"\n")
		if n := polls(f); n != inferenceCreditPolls {
			t.Errorf("%d polls, want %d (2 minutes every 5 seconds)", n, inferenceCreditPolls)
		}
		if _, bodies := f.requests(); !strings.Contains(bodies[0], `"amount":"-1.5"`) {
			t.Errorf("a negative amount is sent as typed: %s", bodies[0])
		}
	})
	t.Run("refused", func(t *testing.T) {
		infTicks(t)
		f := newInfFake(t)
		f.on("POST "+infCreditPath, infFakeAnswer{http.StatusCreated, saved})
		f.on(wait, infOK(`{"id":"`+infCreditID+`","state":"refused","currency":"eur"}`))
		out, err := infRun(t, runInferenceCredit, "-account", "k3x9a", "-amount", "25")
		var ee *exitError
		if !errors.As(err, &ee) || ee.code != 1 {
			t.Fatalf("refused: err %v, want exit 1", err)
		}
		infWant(t, "credit refused", out, head+
			"refused by the gateway: its currency is not the account's, so it is never\napplied\n")
	})
	t.Run("no wait", func(t *testing.T) {
		infTicks(t)
		f := newInfFake(t)
		f.on("POST "+infCreditPath, infFakeAnswer{http.StatusCreated, saved})
		out, err := infRun(t, runInferenceCredit, "-account", "k3x9a", "-amount", "25", "-currency", "eur", "-no-wait")
		if err != nil {
			t.Fatal(err)
		}
		infWant(t, "credit -no-wait", out, "saved credit "+infCreditID+": 25.000000 eur to account k3x9a\npublished: revision 413\n")
		if n := polls(f); n != 0 {
			t.Errorf("-no-wait polled %d times", n)
		}
	})
	t.Run("saved, publish failed, no wait", func(t *testing.T) {
		infTicks(t)
		f := newInfFake(t)
		f.on("POST "+infCreditPath, infFakeAnswer{http.StatusAccepted, strings.Replace(saved, `"revision":413`,
			`"message":"saved; publishing failed, and the console retries every minute"`, 1)})
		out, err := infRun(t, runInferenceCredit, "-account", "k3x9a", "-amount", "25", "-no-wait")
		if err != nil {
			t.Fatal(err)
		}
		infWant(t, "credit 202 -no-wait", out, "saved credit "+infCreditID+": 25.000000 eur to account k3x9a\n"+
			"saved; publishing failed, and the console retries every minute\n")
	})
	t.Run("credit wait", func(t *testing.T) {
		infTicks(t)
		f := newInfFake(t)
		f.on(wait, pending, applied)
		out, err := infRun(t, runInferenceCreditWait, infCreditID)
		if err != nil {
			t.Fatal(err)
		}
		infWant(t, "credit wait", out, "waiting up to 2 min for the gateway to apply it\n"+
			"applied: the balance is now 66.250000 eur\n")
		if n := polls(f); n != 2 {
			t.Errorf("%d polls, want 2", n)
		}
	})
}

// TestInferenceCreditWaitBounded (Astra Task 9 r1 #1): the wait as a whole
// ends at its budget, a poll still outstanding included, with the pending
// line naming credit wait; it does not wait out 24 slow polls.
func TestInferenceCreditWaitBounded(t *testing.T) {
	infTicks(t)
	orig := inferenceCreditBudget
	inferenceCreditBudget = 200 * time.Millisecond
	t.Cleanup(func() { inferenceCreditBudget = orig })
	f := newInfFake(t)
	wait := "GET " + infCreditPath + "/" + infCreditID
	f.on(wait, infOK(`{"id":"`+infCreditID+`","state":"pending","currency":"eur"}`), infHang)
	type result struct {
		out string
		err error
	}
	done := make(chan result, 1)
	buf := captureStdout(t)
	go func() {
		err := runInferenceCreditWait([]string{infCreditID})
		done <- result{buf.String(), err}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			t.Fatalf("a wait that ran out: %v, want the pending line and no error", r.err)
		}
		infWant(t, "a wait that ran out", r.out, "waiting up to 2 min for the gateway to apply it\n"+
			"pending: the gateway has not applied it yet; check again with carlos inference\n"+
			"credit wait "+infCreditID+"\n")
	case <-time.After(5 * time.Second):
		t.Fatal("the credit wait did not end at its budget")
	}
	if reqs, _ := f.requests(); len(reqs) != 2 {
		t.Errorf("polls %v, want 2 (the second outstanding when the budget ran out)", reqs)
	}
}

// TestInferenceCreditTickerIsFiveSeconds: the real ticker's period and the
// poll count make the 2 minutes.
func TestInferenceCreditTickerIsFiveSeconds(t *testing.T) {
	if inferenceCreditEvery != 5*time.Second || time.Duration(inferenceCreditPolls)*inferenceCreditEvery != 2*time.Minute ||
		inferenceCreditBudget != 2*time.Minute {
		t.Fatalf("the credit wait polls every %v, %d times", inferenceCreditEvery, inferenceCreditPolls)
	}
}

const infRecoverPlanBody = `{"bucket_revision":412,"database_revision":398,"publish_revision":413,"object_found":true,` +
	`"retire":[{"account":"k3x9a","app":"shop","incarnation":"x","enabled":true},{"account":"p7q2m","app":"api","incarnation":"y","enabled":true}],` +
	`"import":[{"id":"a"},{"id":"b"},{"id":"c"}],` +
	`"import_totals":[{"account":"k3x9a","credits":2,"amount":"30.000000","currency":"eur"},{"account":"p7q2m","credits":1,"amount":"5.000000","currency":"usd"}],` +
	`"accounts":{"zz81c":"eur"},"conflicts":[],"clashes":[],` +
	`"aliases":[{"name":"fast","vendor":"fast-vendor","model":"small-1","input_cap":100000,"max_tokens_default":4096,"max_tokens_cap":16384,"reasoning":false,"efforts":[],"reasoning_in_cap":false},` +
	`{"name":"deep","vendor":"fast-vendor","model":"large-2","input_cap":100000,"max_tokens_default":8192,"max_tokens_cap":65536,"reasoning":true,"efforts":["low","medium","high"],"reasoning_in_cap":true}],` +
	`"price_version":"12","prices":[{"alias":"fast","currency":"eur","input":"0.150000","cached_input":"0.075000","output":"0.600000"},` +
	`{"alias":"fast","currency":"vendor","input":"0.100000","cached_input":"0.050000","output":"0.400000"}],"confirmed":false}`

const infRecoverPlanOut = "recover plan: nothing has changed yet\n" +
	"  bucket revision     412\n" +
	"  console revision    398\n" +
	"  publishes as        413\n" +
	"  signed list         verified\n" +
	"app keys it retires (2); each owner must enable the app again:\n" +
	"  k3x9a   shop\n" +
	"  p7q2m   api\n" +
	"credits it imports from the signed list (3):\n" +
	"  k3x9a   2 credits, 30.000000 eur in total\n" +
	"  p7q2m   1 credits, 5.000000 usd in total\n" +
	"account currencies it imports (1):\n" +
	"  zz81c   eur\n" +
	"aliases it signs as they stand (2):\n" +
	"  fast    fast-vendor small-1, max tokens 4096 (cap 16384)\n" +
	"  deep    fast-vendor large-2, max tokens 8192 (cap 65536), reasoning low,\n" +
	"          medium, high\n" +
	"prices it signs as they stand (version 12):\n" +
	"  fast    eur      input 0.150000   cached 0.075000   output 0.600000\n" +
	"  fast    vendor   input 0.100000   cached 0.050000   output 0.400000\n"

func TestInferenceRecoverDryRunThenConfirm(t *testing.T) {
	const path = "POST /api/cli/system/inference/authority/recover"
	f := newInfFake(t)
	f.on(path, infOK(infRecoverPlanBody),
		infOK(strings.Replace(infRecoverPlanBody, `"confirmed":false`, `"confirmed":true,"published_revision":413`, 1)))
	out, err := infRun(t, runInferenceRecover)
	if err != nil {
		t.Fatal(err)
	}
	infWant(t, "recover dry run", out, infRecoverPlanOut+"to recover, run:\n  carlos inference authority recover -confirm --console "+f.url+"\n")
	out, err = infRun(t, runInferenceRecover, "-confirm")
	if err != nil {
		t.Fatal(err)
	}
	infWant(t, "recover -confirm", out, "recovered: published revision 413\n"+
		"2 app keys retired; tell each owner to run carlos inference enable -app <app>\n"+
		"3 credits imported\n")
	_, bodies := f.requests()
	if len(bodies) != 2 || bodies[0] != `{"confirm":false}` || bodies[1] != `{"confirm":true}` {
		t.Errorf("recover bodies %q", bodies)
	}

	t.Run("publish failed", func(t *testing.T) {
		f := newInfFake(t)
		f.on(path, infOK(strings.Replace(infRecoverPlanBody, `"confirmed":false`, `"confirmed":true,"publish_error":"bucket unavailable"`, 1)))
		out, err := infRun(t, runInferenceRecover, "-confirm")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(out, "recovered, but publishing failed: bucket unavailable; the console retries every\nminute\n") {
			t.Errorf("recover, publish failed:\n%s", out)
		}
	})
	t.Run("refused", func(t *testing.T) {
		f := newInfFake(t)
		line := "recover refused: account k3x9a has currency eur in the console and usd in the signed list; nothing changed"
		f.on(path, infFakeAnswer{http.StatusConflict, strings.Replace(infRecoverPlanBody, `"confirmed":false`,
			`"confirmed":false,"error":"`+line+`\nrecover refused: credit a differs between the console and the signed list; nothing changed"`, 1)})
		var errOut bytes.Buffer
		orig := inferenceStderr
		inferenceStderr = &errOut
		t.Cleanup(func() { inferenceStderr = orig })
		out, err := infRun(t, runInferenceRecover, "-confirm")
		var ee *exitError
		if !errors.As(err, &ee) || ee.code != 1 {
			t.Fatalf("refused recover: err %v, want exit 1", err)
		}
		infWant(t, "refused recover, the plan", out, infRecoverPlanOut)
		infWant(t, "refused recover, the lines", errOut.String(), "carlos inference authority recover: "+line+"\n"+
			"carlos inference authority recover: recover refused: credit a differs between the console and the signed list; nothing changed\n")
	})
	t.Run("empty sections and an unverifiable list", func(t *testing.T) {
		f := newInfFake(t)
		f.on(path, infOK(`{"bucket_revision":0,"database_revision":2,"publish_revision":3,"object_found":false,"object_error":"signature does not verify",`+
			`"retire":[],"import":[],"import_totals":[],"accounts":{},"aliases":[],"price_version":"","prices":[],"confirmed":false}`))
		out, err := infRun(t, runInferenceRecover)
		if err != nil {
			t.Fatal(err)
		}
		infWant(t, "recover, nothing", out, "recover plan: nothing has changed yet\n"+
			"  bucket revision     0\n"+
			"  console revision    2\n"+
			"  publishes as        3\n"+
			"  signed list         does not verify, so it is treated as none and overwritten:\n"+
			"                      signature does not verify\n"+
			"app keys it retires (0); each owner must enable the app again:\n  none\n"+
			"credits it imports from the signed list (0):\n  none\n"+
			"account currencies it imports (0):\n  none\n"+
			"aliases it signs as they stand (0):\n  none\n"+
			"prices it signs as they stand (version ):\n  none\n"+
			"to recover, run:\n  carlos inference authority recover -confirm --console "+f.url+"\n")
	})
}

// TestInferenceRecoverConfirmNamesConsole (Astra final P1-2): a dry run
// against a console other than the default prints a confirm command that
// names the console it previewed, quoted for the shell, so pasting it can
// never carry out the recovery on the default console instead.
func TestInferenceRecoverConfirmNamesConsole(t *testing.T) {
	const path = "POST /api/cli/system/inference/authority/recover"
	other := newInfFake(t)
	other.on(path, infOK(infRecoverPlanBody))
	def := newInfFake(t) // CARLOS_CONSOLE now names this one
	def.on(path, infOK(infRecoverPlanBody))
	out, err := infRun(t, runInferenceRecover, "--console", other.url)
	if err != nil {
		t.Fatal(err)
	}
	infWant(t, "dry run on another console", out, infRecoverPlanOut+
		"to recover, run:\n  carlos inference authority recover -confirm --console "+other.url+"\n")
	if reqs, _ := def.requests(); len(reqs) != 0 {
		t.Errorf("the default console was asked %q", reqs)
	}
	if got, want := infRecoverConfirmFor("https://console.example.com/a b"),
		"carlos inference authority recover -confirm --console 'https://console.example.com/a b'"; got != want {
		t.Errorf("confirm command %q, want %q", got, want)
	}
}

func TestInferenceAliasAndPriceOutput(t *testing.T) {
	const aliasPath = "PUT /api/cli/system/inference/aliases/deep"
	f := newInfFake(t)
	f.on(aliasPath, infOK(`{"name":"deep","vendor":"fast-vendor","model":"large-2","input_cap":100000,"max_tokens_default":8192,`+
		`"max_tokens_cap":65536,"reasoning":true,"efforts":["low","medium","high"],"reasoning_in_cap":true,"revision":413}`))
	out, err := infRun(t, runInferenceAliasSet, "deep", "-vendor", "fast-vendor", "-model", "large-2", "-input-cap", "100000",
		"-max-tokens", "8192", "-max-tokens-cap", "65536", "-reasoning", "-efforts", "low, medium,high", "-reasoning-in-cap")
	if err != nil {
		t.Fatal(err)
	}
	infWant(t, "alias set", out, "alias deep saved\n"+
		"  vendor        fast-vendor\n"+
		"  model         large-2\n"+
		"  input cap     100000 tokens\n"+
		"  max tokens    8192 by default, up to 65536\n"+
		"  reasoning     low, medium, high; counted inside max tokens\n"+
		"published: revision 413\n")
	_, bodies := f.requests()
	if want := `{"vendor":"fast-vendor","model":"large-2","input_cap":100000,"max_tokens_default":8192,"max_tokens_cap":65536,` +
		`"reasoning":true,"efforts":["low","medium","high"],"reasoning_in_cap":true}`; bodies[0] != want {
		t.Errorf("alias body\n%s\nwant\n%s", bodies[0], want)
	}

	const pricePath = "PUT /api/cli/system/inference/prices/fast"
	f = newInfFake(t)
	f.on(pricePath, infOK(`{"alias":"fast","currency":"eur","input":"0.150000","cached_input":"0.075000","output":"0.600000","version":12,"revision":414}`))
	out, err = infRun(t, runInferencePriceSet, "-alias", "fast", "-currency", "eur", "-input", "0.15", "-cached-input", "0.075", "-output", "0.60")
	if err != nil {
		t.Fatal(err)
	}
	infWant(t, "price set", out, "price for fast in eur saved\n"+
		"  input           0.150000 per million tokens\n"+
		"  cached input    0.075000 per million tokens\n"+
		"  output          0.600000 per million tokens\n"+
		"  price version   12\n"+
		"published: revision 414\n")
	if _, bodies := f.requests(); bodies[0] != `{"currency":"eur","input":"0.15","output":"0.60","cached_input":"0.075"}` {
		t.Errorf("price body %s", bodies[0])
	}

	f = newInfFake(t)
	f.on(pricePath, infFakeAnswer{http.StatusAccepted, `{"alias":"fast","currency":"vendor","input":"0.100000","cached_input":"0.100000","output":"0.400000","version":13,` +
		`"message":"saved; publishing failed, and the console retries every minute"}`})
	out, err = infRun(t, runInferencePriceSet, "-alias", "fast", "-vendor", "-input", "0.10", "-output", "0.40")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "vendor cost for fast saved, in usd\n") ||
		!strings.HasSuffix(out, "  price version   13\nsaved; publishing failed, and the console retries every minute\n") {
		t.Errorf("price set -vendor, 202:\n%s", out)
	}
	if _, bodies := f.requests(); bodies[0] != `{"vendor":true,"input":"0.10","output":"0.40"}` {
		t.Errorf("vendor price body %s", bodies[0])
	}
}

func TestInferenceAliasRefusesReasoningWithoutCap(t *testing.T) {
	f := newInfFake(t)
	_, err := infRun(t, runInferenceAliasSet, "deep", "-vendor", "v", "-model", "m", "-input-cap", "1",
		"-max-tokens", "1", "-max-tokens-cap", "2", "-reasoning", "-efforts", "low")
	if err == nil || err.Error() != infBReasoningNeedsCap {
		t.Fatalf("err %v, want %q", err, infBReasoningNeedsCap)
	}
	if reqs, _ := f.requests(); len(reqs) != 0 {
		t.Fatalf("requests %v before refusing", reqs)
	}
}

// TestInferenceVerbErrorsReturn: a missing flag, an unknown flag, no
// session and a refusing console each come back as the verb's error; no
// verb exits.
func TestInferenceVerbErrorsReturn(t *testing.T) {
	type verb struct {
		name string
		run  func([]string) error
		ok   []string // a valid invocation
	}
	verbs := []verb{
		{"enable", runInferenceEnable, []string{"-app", "shop", "-account", "k3x9a"}},
		{"disable", runInferenceDisable, []string{"-app", "shop", "-account", "k3x9a"}},
		{"status", runInferenceStatus, []string{"-account", "k3x9a"}},
		{"models", runInferenceModels, []string{"-account", "k3x9a"}},
		{"credit", runInferenceCredit, []string{"-account", "k3x9a", "-amount", "1"}},
		{"credit wait", runInferenceCreditWait, []string{infCreditID}},
		{"alias set", runInferenceAliasSet, []string{"fast", "-vendor", "v", "-model", "m", "-input-cap", "1", "-max-tokens", "1", "-max-tokens-cap", "2"}},
		{"price set", runInferencePriceSet, []string{"-alias", "fast", "-currency", "eur", "-input", "1", "-output", "1"}},
		{"authority recover", runInferenceRecover, nil},
	}
	missing := map[string][]string{
		"enable":    {"-account", "k3x9a"},
		"disable":   {},
		"credit":    {"-amount", "1"},
		"alias set": {"fast", "-vendor", "v", "-model", "m", "-input-cap", "1", "-max-tokens", "1"},
		"price set": {"-alias", "fast", "-currency", "eur", "-input", "1"},
	}
	wantMissing := map[string]string{
		"enable":    "carlos inference enable needs -app",
		"disable":   "carlos inference disable needs -app",
		"credit":    "carlos inference credit needs -account",
		"alias set": "carlos inference alias set needs -max-tokens-cap",
		"price set": "carlos inference price set needs -output",
	}
	for _, v := range verbs {
		t.Run(v.name, func(t *testing.T) {
			if args, ok := missing[v.name]; ok {
				f := newInfFake(t)
				_, err := infRun(t, v.run, args...)
				if err == nil || err.Error() != wantMissing[v.name] {
					t.Errorf("missing flag: err %v, want %q", err, wantMissing[v.name])
				}
				if reqs, _ := f.requests(); len(reqs) != 0 {
					t.Errorf("missing flag sent %v", reqs)
				}
			}
			// An unknown flag: the flag set prints it with the usage; exit 2.
			newInfFake(t)
			_, err := infRun(t, v.run, append([]string{"--zz-unknown"}, v.ok...)...)
			var ee *exitError
			if !errors.As(err, &ee) || ee.code != 2 {
				t.Errorf("unknown flag: err %v, want exit 2", err)
			}
			// No session: a deployment directory, then no sign-in at all.
			clearDeploymentEnv(t)
			t.Setenv("CARLOS_DEPLOYMENT_DIR", t.TempDir())
			want := fmt.Sprintf(infCliNeedsConsole, v.name)
			if _, err := infRun(t, v.run, v.ok...); err == nil || err.Error() != want {
				t.Errorf("bucket mode: err %v, want %q", err, want)
			}
			clearDeploymentEnv(t)
			useTempCredentials(t)
			if _, err := infRun(t, v.run, v.ok...); err == nil || err.Error() != want {
				t.Errorf("signed out: err %v, want %q", err, want)
			}
			// A console that refuses: its words, returned.
			f := newInfFake(t)
			refusal := infFakeAnswer{http.StatusForbidden, `{"error":"inference credits, aliases, prices and recovery need a system operator (CARLOS_SYSTEM_OPERATORS)"}`}
			for _, k := range []string{
				"POST /api/cli/apps/k3x9a/shop/inference/enable", "POST /api/cli/apps/k3x9a/shop/inference/disable",
				"GET /api/cli/accounts/k3x9a/inference", "GET /api/cli/accounts/k3x9a/inference/models",
				"POST " + infCreditPath, "GET " + infCreditPath + "/" + infCreditID,
				"PUT /api/cli/system/inference/aliases/fast", "PUT /api/cli/system/inference/prices/fast",
				"POST /api/cli/system/inference/authority/recover",
			} {
				f.on(k, refusal)
			}
			infTicks(t)
			if _, err := infRun(t, v.run, v.ok...); err == nil || !strings.Contains(err.Error(), "need a system operator") {
				t.Errorf("refused: err %v", err)
			}
		})
	}
	t.Run("account-id that is a name", func(t *testing.T) {
		newInfFake(t)
		_, err := infRun(t, runInferenceStatus, "-account-id", "ops")
		if err == nil || !strings.Contains(err.Error(), `--account-id takes a sqid; "ops" is a name`) {
			t.Errorf("err %v", err)
		}
	})
}

// TestInferenceCommandTree: the verbs hang under plan 3's node, each
// branch answering with its approved usage.
func TestInferenceCommandTree(t *testing.T) {
	n := inferenceCommand()
	got := map[string]*infTreeNode{}
	for _, c := range n.Children {
		got[c.Name] = &infTreeNode{audience: string(c.Audience), branch: len(c.Children) > 0}
	}
	for name, aud := range map[string]string{
		"enable": "customer", "disable": "customer", "status": "customer", "models": "customer",
		"credit": "operator", "alias": "operator", "price": "operator", "authority": "operator",
		"restore": "box-local", "serve": "box-local", "replicate": "box-local",
		"fake-vendor": "box-local",
	} {
		if g := got[name]; g == nil || g.audience != aud {
			t.Errorf("inference %s: %+v, want audience %s", name, g, aud)
		}
	}
	byName := map[string]func([]string, []string) error{}
	for _, c := range n.Children {
		byName[c.Name] = c.FallbackErr
	}
	for name, want := range map[string]string{
		"alias":     infUsageAlias + "\n",
		"price":     infUsagePrice + "\n",
		"authority": infUsageAuthority + "\n",
		"credit":    infUsageCredit + "\n" + infUsageCreditWait + "\n",
	} {
		fallback := byName[name]
		if fallback == nil {
			t.Errorf("inference %s has no usage fallback", name)
			continue
		}
		var err error
		out := runCapturingRealStdout(t, func() { err = fallback([]string{"help"}, nil) })
		if err != nil {
			t.Errorf("inference %s help: %v", name, err)
		}
		infWant(t, "inference "+name+" help", out, want)
	}
}

type infTreeNode struct {
	audience string
	branch   bool
}

// TestInferencePriceNeedsOneOf: price set with both -currency and -vendor,
// or neither, is refused before any request.
func TestInferencePriceNeedsOneOf(t *testing.T) {
	for name, args := range map[string][]string{
		"both":    {"-alias", "fast", "-currency", "eur", "-vendor", "-input", "1", "-output", "1"},
		"neither": {"-alias", "fast", "-input", "1", "-output", "1"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newInfFake(t)
			if _, err := infRun(t, runInferencePriceSet, args...); err == nil || err.Error() != infCliPriceOneOf {
				t.Errorf("err %v, want %q", err, infCliPriceOneOf)
			}
			if reqs, _ := f.requests(); len(reqs) != 0 {
				t.Errorf("requests %v before refusing", reqs)
			}
		})
	}
}

// TestInferenceRecoverLargeAnswer (Astra Task 9 r1 #2): a recover answer
// past 1 MiB, the dry run's and the confirm's, is read and printed whole;
// one past the recover limit is refused as too large, never half-read.
func TestInferenceRecoverLargeAnswer(t *testing.T) {
	const path = "POST /api/cli/system/inference/authority/recover"
	const n = 12000
	var retire, imports strings.Builder
	for i := range n {
		if i > 0 {
			retire.WriteString(",")
			imports.WriteString(",")
		}
		fmt.Fprintf(&retire, `{"account":"k3x9a","app":"app-%05d","incarnation":"0123456789abcdef","enabled":true}`, i)
		fmt.Fprintf(&imports, `{"id":"%032x","account":"k3x9a","amount":"1.000000","currency":"eur","at":"2026-11-30T14:00:00Z"}`, i)
	}
	body := strings.NewReplacer(
		`"retire":[{"account":"k3x9a","app":"shop","incarnation":"x","enabled":true},{"account":"p7q2m","app":"api","incarnation":"y","enabled":true}]`,
		`"retire":[`+retire.String()+`]`,
		`"import":[{"id":"a"},{"id":"b"},{"id":"c"}]`, `"import":[`+imports.String()+`]`).Replace(infRecoverPlanBody)
	if len(body) <= 1<<20 {
		t.Fatalf("the fixture is %d bytes, want more than 1 MiB", len(body))
	}
	f := newInfFake(t)
	f.on(path, infOK(body), infOK(strings.Replace(body, `"confirmed":false`, `"confirmed":true,"published_revision":413`, 1)))
	out, err := infRun(t, runInferenceRecover)
	if err != nil {
		t.Fatalf("dry run over 1 MiB: %v", err)
	}
	if !strings.Contains(out, fmt.Sprintf("app keys it retires (%d);", n)) || !strings.Contains(out, "  k3x9a   app-11999\n") ||
		!strings.Contains(out, fmt.Sprintf("credits it imports from the signed list (%d):", n)) ||
		!strings.HasSuffix(out, "  carlos inference authority recover -confirm --console "+f.url+"\n") {
		t.Errorf("dry run over 1 MiB is not whole: %d bytes, ends %q", len(out), out[max(0, len(out)-200):])
	}
	out, err = infRun(t, runInferenceRecover, "-confirm")
	if err != nil {
		t.Fatalf("confirm over 1 MiB: %v", err)
	}
	infWant(t, "confirm over 1 MiB", out, "recovered: published revision 413\n"+
		fmt.Sprintf("%d app keys retired; tell each owner to run carlos inference enable -app <app>\n%d credits imported\n", n, n))

	orig := inferenceRecoverLimit
	inferenceRecoverLimit = int64(len(body)) - 1
	t.Cleanup(func() { inferenceRecoverLimit = orig })
	f = newInfFake(t)
	f.on(path, infOK(body))
	if _, err := infRun(t, runInferenceRecover); !errors.Is(err, errResponseTooLarge) {
		t.Errorf("an answer past the limit: err %v, want errResponseTooLarge", err)
	}
}
