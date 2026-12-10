package main_test

// scripts/stripe-setup.sh (plans 6c), run against a fake `stripe`: this test
// binary, re-executed under the name stripe (TestMain). The fake keeps one
// account's objects in world.json and logs every call's arguments, so the
// tests can check the script's mode guards without ever reaching Stripe.

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/plans"
)

const (
	stripeSetupScript = "../../scripts/stripe-setup.sh"
	approvedBook      = "../../deploy/billing/pricebook-2026-12-10-v1.json"
	mediaBook         = "../../deploy/billing/pricebook-2026-11-26-v1.json"
	freeStorageBook   = "../../deploy/billing/pricebook-2026-11-15-v2.json"
	flatApprovedBook  = "../../deploy/billing/pricebook-2026-11-14-v2.json"
	prevApprovedBook  = "../../deploy/billing/pricebook-2026-11-01-v1.json"
	draftBook         = "../../deploy/billing/pricebook-2026-10-27-v1.json"
	flatDraftBook     = "../../deploy/billing/pricebook-2026-11-14-v1.json"
	sandboxAccount    = "acct_1UVFkoIiAD0xflDQ"
	liveAccount       = "acct_LiveTest1"
)

// fakeStripeWorld is the fake's account: its id, its mode and its objects
// by list path (products, prices, coupons, ...).
type fakeStripeWorld struct {
	Account string                      `json:"account"`
	Live    bool                        `json:"live"`
	Objects map[string][]map[string]any `json:"objects"`
	Next    int                         `json:"next"`
	// Idem is every create's first response by idempotency key. As Stripe
	// does, a create under a key it has seen gets that response again,
	// whatever has happened to the object since.
	Idem map[string]json.RawMessage `json:"idem"`
}

var stripeIDPrefix = map[string]string{
	"products": "prod_", "prices": "price_", "billing_portal/configurations": "bpc_",
	"coupons": "house", "webhook_endpoints": "we_",
}

func fakeStripe(args []string) int {
	dir := os.Getenv("FAKE_STRIPE_DIR")
	if f, err := os.OpenFile(filepath.Join(dir, "calls.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		b, _ := json.Marshal(args)
		f.Write(append(b, '\n'))
		f.Close()
	}
	worldPath := filepath.Join(dir, "world.json")
	var w fakeStripeWorld
	if b, err := os.ReadFile(worldPath); err != nil || json.Unmarshal(b, &w) != nil {
		fmt.Fprintln(os.Stderr, "fake stripe: no world")
		return 99
	}
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, "fake stripe: no verb and path")
		return 99
	}
	verb, path := args[0], args[1]
	var data [][2]string
	idem := ""
	for i := 2; i < len(args); i++ {
		switch args[i] {
		case "--confirm", "--live":
		case "--stripe-version", "--project-name":
			i++
		case "-i":
			i++
			idem = args[i]
		case "-d":
			i++
			k, v, _ := strings.Cut(args[i], "=")
			data = append(data, [2]string{k, v})
		default:
			fmt.Fprintf(os.Stderr, "fake stripe: unexpected argument %q\n", args[i])
			return 99
		}
	}
	reply := func(v any) int {
		b, _ := json.Marshal(v)
		fmt.Println(string(b))
		return 0
	}
	param := func(k string) string {
		for _, d := range data {
			if d[0] == k {
				return d[1]
			}
		}
		return ""
	}
	kind := strings.TrimPrefix(path, "/v1/")
	for k := range stripeIDPrefix {
		id, ok := strings.CutPrefix(kind, k+"/")
		if !ok || verb != "get" {
			continue
		}
		for _, o := range w.Objects[k] {
			if o["id"] == id {
				return reply(o)
			}
		}
		fmt.Println(`{"error":{"type":"invalid_request_error","message":"No such object"}}`)
		return 1
	}
	if raw, ok := w.Idem[idem]; ok && verb == "post" && idem != "" {
		fmt.Println(string(raw))
		return 0
	}
	switch {
	case verb == "get" && kind == "account":
		return reply(map[string]any{"id": w.Account, "object": "account"})
	case verb == "get" && kind == "balance":
		return reply(map[string]any{"object": "balance", "livemode": w.Live})
	case verb == "get" && stripeIDPrefix[kind] != "":
		list := []map[string]any{}
		for _, o := range w.Objects[kind] {
			if kind == "prices" && param("product") != "" && o["product"] != param("product") {
				continue
			}
			list = append(list, o)
		}
		if param("limit") == "1" && len(list) > 1 {
			list = list[:1]
		}
		return reply(map[string]any{"object": "list", "data": list, "has_more": false})
	case verb == "post" && stripeIDPrefix[kind] != "":
		o := nestForm(data)
		w.Next++
		o["id"] = stripeIDPrefix[kind] + "Fake" + strconv.Itoa(w.Next)
		o["livemode"] = w.Live
		switch kind {
		case "products":
			o["active"] = true
		case "prices":
			o["active"] = true
			o["transform_quantity"] = nil
			o["currency_options"] = map[string]any{o["currency"].(string): map[string]any{
				"unit_amount": o["unit_amount"], "tax_behavior": o["tax_behavior"]}}
		case "billing_portal/configurations":
			o["active"] = true
		case "coupons":
			o["valid"] = true
			o["amount_off"], o["max_redemptions"], o["redeem_by"] = nil, nil, nil
			o["applies_to"] = map[string]any{"products": []any{}}
		case "webhook_endpoints":
			o["status"] = "enabled"
			o["secret"] = "whsec_FakeSecret"
			o["application"] = nil // an account endpoint, not a Connect one
		}
		stored := map[string]any{}
		for k, v := range o {
			if k != "secret" {
				stored[k] = v
			}
		}
		if w.Objects == nil {
			w.Objects = map[string][]map[string]any{}
		}
		w.Objects[kind] = append(w.Objects[kind], stored)
		if idem != "" {
			if w.Idem == nil {
				w.Idem = map[string]json.RawMessage{}
			}
			w.Idem[idem], _ = json.Marshal(o)
		}
		b, _ := json.Marshal(w)
		if err := os.WriteFile(worldPath, b, 0o600); err != nil {
			return 99
		}
		return reply(o)
	}
	fmt.Fprintf(os.Stderr, "fake stripe: unexpected call %s %s\n", verb, path)
	return 99
}

// nestForm turns Stripe form pairs (a[b][c]=v, a[]=v) into an object, with
// numbers and booleans as Stripe would answer them.
func nestForm(data [][2]string) map[string]any {
	root := map[string]any{}
	for _, d := range data {
		if d[0] == "expand[]" {
			continue
		}
		parts := strings.Split(strings.ReplaceAll(d[0], "]", ""), "[")
		var v any = d[1]
		if n, err := strconv.ParseInt(d[1], 10, 64); err == nil {
			v = n
		} else if d[1] == "true" || d[1] == "false" {
			v = d[1] == "true"
		}
		list := parts[len(parts)-1] == ""
		if list {
			parts = parts[:len(parts)-1]
		}
		m := root
		for _, p := range parts[:len(parts)-1] {
			next, ok := m[p].(map[string]any)
			if !ok {
				next = map[string]any{}
				m[p] = next
			}
			m = next
		}
		leaf := parts[len(parts)-1]
		if list {
			l, _ := m[leaf].([]any)
			m[leaf] = append(l, v)
		} else {
			m[leaf] = v
		}
	}
	return root
}

// stripeWorld is one test's fake Stripe account, its PATH and its scratch.
type stripeWorld struct {
	t        *testing.T
	dir, bin string
}

func newStripeWorld(t *testing.T, account string, live bool) *stripeWorld {
	t.Helper()
	for _, tool := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not installed", tool)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	w := &stripeWorld{t: t, dir: dir, bin: filepath.Join(dir, "bin")}
	if err := os.MkdirAll(w.bin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(exe, filepath.Join(w.bin, "stripe")); err != nil {
		t.Fatal(err)
	}
	w.save(fakeStripeWorld{Account: account, Live: live, Objects: map[string][]map[string]any{}})
	return w
}

func (w *stripeWorld) save(fw fakeStripeWorld) {
	writeJSON(w.t, filepath.Join(w.dir, "world.json"), fw)
}

func (w *stripeWorld) load() fakeStripeWorld {
	w.t.Helper()
	var fw fakeStripeWorld
	b, err := os.ReadFile(filepath.Join(w.dir, "world.json"))
	if err != nil || json.Unmarshal(b, &fw) != nil {
		w.t.Fatalf("read the fake's world: %v", err)
	}
	return fw
}

// calls is every call the fake has answered so far.
func (w *stripeWorld) calls() [][]string {
	w.t.Helper()
	b, err := os.ReadFile(filepath.Join(w.dir, "calls.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		w.t.Fatal(err)
	}
	var out [][]string
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var c []string
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			w.t.Fatal(err)
		}
		out = append(out, c)
	}
	return out
}

func posts(calls [][]string) int {
	n := 0
	for _, c := range calls {
		if c[0] == "post" {
			n++
		}
	}
	return n
}

// run runs the script with the fake first on PATH and no Stripe settings
// from the caller's environment.
func (w *stripeWorld) run(env []string, args ...string) (string, string, int) {
	w.t.Helper()
	return w.runWith(exec.Command(stripeSetupScript, args...), env)
}

// runWith runs cmd, the script under some interpreter, as run does.
func (w *stripeWorld) runWith(cmd *exec.Cmd, env []string) (string, string, int) {
	w.t.Helper()
	for _, e := range os.Environ() {
		if strings.HasPrefix(e, "BASH_ENV=") || strings.HasPrefix(e, "SHELLOPTS=") || strings.HasPrefix(e, "BASH_XTRACEFD=") ||
			strings.HasPrefix(e, "TMPDIR=") {
			continue
		}
		if !strings.HasPrefix(e, "STRIPE_") && !strings.HasPrefix(e, "PORTAL_") && !strings.HasPrefix(e, "PRICE_BOOK") &&
			!strings.HasPrefix(e, "HOUSE_COUPON_NAME=") && !strings.HasPrefix(e, "PRODUCT_NAME_") && !strings.HasPrefix(e, "PATH=") {
			cmd.Env = append(cmd.Env, e)
		}
	}
	cmd.Env = append(cmd.Env, "PATH="+w.bin+string(os.PathListSeparator)+os.Getenv("PATH"),
		"FAKE_STRIPE_DIR="+w.dir, "CONSOLE_URL=https://console.example.com", "TMPDIR="+w.dir)
	cmd.Env = append(cmd.Env, env...)
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		w.t.Fatalf("run the script: %v", err)
	}
	return stdout.String(), stderr.String(), code
}

// A live --apply passes --live on every call, makes the whole set in live
// mode from the approved book, and a second run makes nothing.
func TestStripeSetupLiveApply(t *testing.T) {
	w := newStripeWorld(t, liveAccount, true)
	env := []string{"STRIPE_LIVE_ACCOUNT=" + liveAccount}
	stdout, stderr, code := w.run(env, "--live", "--apply")
	if code != 0 {
		t.Fatalf("live --apply failed (%d):\n%s\n%s", code, stdout, stderr)
	}
	calls := w.calls()
	for _, c := range calls {
		if !slices.Contains(c, "--live") {
			t.Fatalf("a live run made a call without --live: %q", c)
		}
	}
	fw := w.load()
	counts := map[string]int{"products": 9, "prices": 27, "billing_portal/configurations": 1, "coupons": 1, "webhook_endpoints": 1}
	for kind, want := range counts {
		if got := len(fw.Objects[kind]); got != want {
			t.Errorf("%s: made %d, want %d", kind, got, want)
		}
		for _, o := range fw.Objects[kind] {
			if o["livemode"] != true {
				t.Errorf("%s %v is not live", kind, o["id"])
			}
		}
	}
	for _, p := range fw.Objects["prices"] {
		if k, _ := p["lookup_key"].(string); !strings.HasPrefix(k, "2026-12-10-v1/") {
			t.Errorf("price %v has lookup key %q, not one of the approved book's", p["id"], k)
		}
	}
	if c := fw.Objects["coupons"][0]; c["name"] != "House" {
		t.Errorf("house coupon name %v, want House", c["name"])
	}
	if we := fw.Objects["webhook_endpoints"][0]; we["url"] != "https://console.example.com/billing/webhook" || we["api_version"] != "2025-02-24.acacia" {
		t.Errorf("webhook endpoint %v at %v", we["url"], we["api_version"])
	}
	if got := fw.Objects["webhook_endpoints"][0]["enabled_events"]; !reflect.DeepEqual(got, webhookEvents) {
		t.Errorf("webhook endpoint events %v, want %v", got, webhookEvents)
	}
	for _, want := range []string{"CARLOS_BILLING=live", `"2026-12-10-v1/pack/apps/gbp":"price_`, "rk_live_"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	// The signing secret is in the file alone, never on either stream.
	if strings.Contains(stdout+stderr, "FakeSecret") {
		t.Errorf("the signing secret reached the output")
	}
	m := regexp.MustCompile(`signing secret is in (\S+) `).FindStringSubmatch(stdout)
	if m == nil {
		t.Fatalf("stdout does not name the secret file:\n%s", stdout)
	}
	secretFile := m[1]
	if filepath.Dir(filepath.Dir(secretFile)) != w.dir {
		t.Errorf("secret file %s is not in a new directory under TMPDIR", secretFile)
	}
	for path, want := range map[string]os.FileMode{secretFile: 0o600, filepath.Dir(secretFile): 0o700} {
		fi, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != want {
			t.Errorf("%s mode %v, want %v", path, fi.Mode().Perm(), want)
		}
	}
	if b, _ := os.ReadFile(secretFile); string(b) != "CARLOS_STRIPE_WEBHOOK_SECRET=whsec_FakeSecret\n" {
		t.Errorf("secret file holds %q", b)
	}

	before := len(calls)
	if stdout, stderr, code := w.run(env, "--live", "--check"); code != 0 {
		t.Fatalf("live --check after apply failed (%d):\n%s\n%s", code, stdout, stderr)
	}
	if n := posts(w.calls()[before:]); n != 0 {
		t.Fatalf("live --check made %d writes", n)
	}
}

// A sandbox --apply still never passes --live and makes test-mode objects.
func TestStripeSetupSandboxApply(t *testing.T) {
	w := newStripeWorld(t, sandboxAccount, false)
	if stdout, stderr, code := w.run(nil, "--apply"); code != 0 {
		t.Fatalf("sandbox --apply failed (%d):\n%s\n%s", code, stdout, stderr)
	}
	for _, c := range w.calls() {
		if slices.Contains(c, "--live") {
			t.Fatalf("a sandbox run passed --live: %q", c)
		}
	}
	for kind, objs := range w.load().Objects {
		for _, o := range objs {
			if o["livemode"] != false {
				t.Errorf("%s %v is live", kind, o["id"])
			}
		}
	}
}

// A live dry run sends nothing and prints every call with --live.
func TestStripeSetupLiveDryRunSendsNothing(t *testing.T) {
	w := newStripeWorld(t, liveAccount, true)
	stdout, stderr, code := w.run([]string{"STRIPE_LIVE_ACCOUNT=" + liveAccount}, "--live")
	if code != 0 {
		t.Fatalf("live dry run failed (%d):\n%s\n%s", code, stdout, stderr)
	}
	if n := len(w.calls()); n != 0 {
		t.Fatalf("a dry run made %d calls", n)
	}
	printed := 0
	for _, line := range strings.Split(stdout, "\n") {
		if strings.HasPrefix(line, "stripe ") {
			printed++
			if !strings.Contains(line, " --live") {
				t.Errorf("printed call without --live: %s", line)
			}
		}
	}
	if printed == 0 || !strings.Contains(stdout, "2026-12-10-v1/personal/usd") || !strings.Contains(stdout, "CARLOS_BILLING=live") {
		t.Fatalf("the dry run printed no live plan:\n%s", stdout)
	}
}

// Every way into the wrong mode or the wrong account stops before a write.
func TestStripeSetupLiveRefusals(t *testing.T) {
	// The live product comes first, so the preflight's one-product read
	// passes and the full listing is what has to catch the test one.
	liveProduct := map[string]any{"id": "prod_Live", "object": "product", "active": true, "livemode": true,
		"metadata": map[string]any{"carlos_product": "other"}}
	testProduct := map[string]any{"id": "prod_Test", "object": "product", "active": true, "livemode": false,
		"metadata": map[string]any{"carlos_product": "personal"}}
	cases := []struct {
		name      string
		account   string
		live      bool
		seed      []map[string]any // the world's products
		env       []string
		args      []string
		want      string
		noCallsAt bool // refused before any call to Stripe
	}{
		{name: "no second confirmation", account: liveAccount, live: true, args: []string{"--live", "--check"},
			want: "STRIPE_LIVE_ACCOUNT", noCallsAt: true},
		{name: "draft book", account: liveAccount, live: true, args: []string{"--live"},
			env: []string{"STRIPE_LIVE_ACCOUNT=" + liveAccount, "PRICE_BOOK=" + draftBook}, want: "approved", noCallsAt: true},
		{name: "sandbox named as live", account: sandboxAccount, live: false, args: []string{"--live", "--apply"},
			env: []string{"STRIPE_LIVE_ACCOUNT=" + sandboxAccount}, want: "Sandbox", noCallsAt: true},
		{name: "test key with --live", account: liveAccount, live: true, args: []string{"--live", "--apply"},
			env: []string{"STRIPE_LIVE_ACCOUNT=" + liveAccount, "STRIPE_API_KEY=rk_test_x"}, want: "not a live key", noCallsAt: true},
		{name: "live account without --live", account: liveAccount, live: true, args: []string{"--apply"},
			env: []string{"STRIPE_LIVE_ACCOUNT=" + liveAccount}, want: "--live is not", noCallsAt: true},
		{name: "live key without --live", account: sandboxAccount, live: false, args: []string{"--apply"},
			env: []string{"STRIPE_API_KEY=rk_live_x"}, want: "live key", noCallsAt: true},
		{name: "stripe answers in test mode", account: liveAccount, live: false, args: []string{"--live", "--apply"},
			env: []string{"STRIPE_LIVE_ACCOUNT=" + liveAccount}, want: "balance is not in live mode"},
		{name: "another live account", account: "acct_Other", live: true, args: []string{"--live", "--apply"},
			env: []string{"STRIPE_LIVE_ACCOUNT=" + liveAccount}, want: "not " + liveAccount},
		{name: "a test object in a live list", account: liveAccount, live: true, seed: []map[string]any{liveProduct, testProduct},
			args: []string{"--live", "--apply"}, env: []string{"STRIPE_LIVE_ACCOUNT=" + liveAccount}, want: "not in live mode"},
		{name: "a sandbox run against live", account: sandboxAccount, live: true, args: []string{"--apply"},
			want: "balance is not in test mode"},
		{name: "inherited SHELLOPTS xtrace", account: liveAccount, live: true, args: []string{"--live", "--apply"},
			env: []string{"STRIPE_LIVE_ACCOUNT=" + liveAccount, "SHELLOPTS=xtrace"}, want: "refusing to run traced", noCallsAt: true},
		{name: "BASH_XTRACEFD set", account: liveAccount, live: true, args: []string{"--live", "--apply"},
			env: []string{"STRIPE_LIVE_ACCOUNT=" + liveAccount, "BASH_XTRACEFD=2"}, want: "refusing to run traced", noCallsAt: true},
		{name: "BASH_ENV set", account: liveAccount, live: true, args: []string{"--live", "--apply"},
			env: []string{"STRIPE_LIVE_ACCOUNT=" + liveAccount, "BASH_ENV=/dev/null"}, want: "BASH_ENV", noCallsAt: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := newStripeWorld(t, tc.account, tc.live)
			if tc.seed != nil {
				w.save(fakeStripeWorld{Account: tc.account, Live: tc.live,
					Objects: map[string][]map[string]any{"products": tc.seed}})
			}
			stdout, stderr, code := w.run(tc.env, tc.args...)
			if code == 0 {
				t.Fatalf("not refused:\n%s", stdout)
			}
			if !strings.Contains(stderr, tc.want) {
				t.Fatalf("refusal %q lacks %q", stderr, tc.want)
			}
			calls := w.calls()
			if tc.noCallsAt && len(calls) != 0 {
				t.Fatalf("refused after %d calls to Stripe, want none", len(calls))
			}
			if n := posts(calls); n != 0 {
				t.Fatalf("refused after %d writes", n)
			}
			if left, _ := filepath.Glob(filepath.Join(w.dir, "tmp.*")); len(left) != 0 {
				t.Fatalf("a refused run left %v behind", left)
			}
		})
	}
}

// bash -x, the explicit form of tracing, is refused before any call.
func TestStripeSetupRefusesBashX(t *testing.T) {
	w := newStripeWorld(t, liveAccount, true)
	stdout, stderr, code := w.runWith(exec.Command("bash", "-x", stripeSetupScript, "--live", "--apply"),
		[]string{"STRIPE_LIVE_ACCOUNT=" + liveAccount})
	if code == 0 || !strings.Contains(stderr, "refusing to run traced") {
		t.Fatalf("bash -x was not refused (%d):\n%s\n%s", code, stdout, stderr)
	}
	if n := len(w.calls()); n != 0 {
		t.Fatalf("refused after %d calls to Stripe", n)
	}
}

// webhookEvents is every event the console's endpoint subscribes to, in
// the script's order.
var webhookEvents = []any{"checkout.session.completed", "customer.subscription.created", "customer.subscription.updated",
	"customer.subscription.deleted", "invoice.paid", "invoice.payment_failed",
	"charge.succeeded", "charge.captured", "charge.refunded"}

// A Connect application's endpoint at the console's URL is not the
// account's endpoint: it is ignored, and the account's own is made.
func TestStripeSetupIgnoresConnectEndpoint(t *testing.T) {
	w := newStripeWorld(t, sandboxAccount, false)
	connect := map[string]any{"id": "we_Connect", "object": "webhook_endpoint", "livemode": false, "status": "enabled",
		"application": "ca_Other", "url": "https://console.example.com/billing/webhook", "api_version": "2025-02-24.acacia",
		"enabled_events": webhookEvents}
	w.save(fakeStripeWorld{Account: sandboxAccount, Objects: map[string][]map[string]any{"webhook_endpoints": {connect}}})
	if stdout, stderr, code := w.run(nil, "--apply"); code != 0 {
		t.Fatalf("apply failed (%d):\n%s\n%s", code, stdout, stderr)
	}
	eps := w.load().Objects["webhook_endpoints"]
	if len(eps) != 2 || eps[0]["id"] != "we_Connect" || eps[1]["application"] != nil {
		t.Fatalf("endpoints after apply: %v", eps)
	}
}

// A price archived (lookup key cleared) after it was made is not made again
// under the same book version: Stripe answers the create by replaying the
// first response, which still says active, so the script reads the price
// back and stops, naming the way out (a new book version).
func TestStripeSetupReplayedArchivedPriceStops(t *testing.T) {
	w := newStripeWorld(t, sandboxAccount, false)
	if stdout, stderr, code := w.run(nil, "--apply"); code != 0 {
		t.Fatalf("first apply failed (%d):\n%s\n%s", code, stdout, stderr)
	}
	fw := w.load()
	archived := ""
	for _, p := range fw.Objects["prices"] {
		if p["lookup_key"] == "2026-12-10-v1/personal/usd" {
			p["active"], p["lookup_key"] = false, nil
			archived = p["id"].(string)
		}
	}
	if archived == "" {
		t.Fatal("no personal/usd price was made")
	}
	w.save(fw)
	stdout, stderr, code := w.run(nil, "--apply")
	if code == 0 {
		t.Fatalf("a replayed archived price was accepted:\n%s", stdout)
	}
	if !strings.Contains(stderr, archived) || !strings.Contains(stderr, "new price book version") {
		t.Fatalf("refusal does not name the price and the way out: %s", stderr)
	}
	if strings.Contains(stdout, "CARLOS_BILLING_PRICES=") {
		t.Fatalf("the environment block was printed after the refusal")
	}
	if n := len(w.load().Objects["prices"]); n != 27 {
		t.Fatalf("%d prices, want the first run's 27", n)
	}
}

// Every book in deploy/billing names its own version and a known status,
// and loads against the catalog it prices, which lives beside it as
// deploy/billing/catalog-<version>.json (#1076: the file a console
// installs). Books for catalog 2026-10-20-v1 priced its per-member team
// plans, which this console no longer loads (#1033); they stay as the
// record of what was sold, and a subscription bought under one keeps its
// price keys. approvedBook is the newest approved book, 2026-12-10-v1:
// mediaBook (2026-11-26-v1) with the media pack priced for a year and
// smaller media allowances (Paul approved both directly on 2026-12-10, so
// it has no draft). mediaBook added the media pack and media allowances
// (Paul, 2026-11-26). freeStorageBook, 2026-11-15-v2 (Paul,
// 2026-11-15, #1086), is the one before that, written from the draft
// 2026-11-15-v1, which stays a draft; flatApprovedBook, 2026-11-14-v2, is
// the one before that.
func TestRepoPriceBooksLoad(t *testing.T) {
	catalogs := map[string]*plans.Catalog{}
	catalogFor := func(version string) *plans.Catalog {
		if c, ok := catalogs[version]; ok {
			return c
		}
		c, err := plans.LoadCatalog("../../deploy/billing/catalog-" + version + ".json")
		if err != nil {
			c = nil
		}
		catalogs[version] = c
		return c
	}
	files, _ := filepath.Glob("../../deploy/billing/pricebook-*.json")
	if len(files) == 0 {
		t.Fatal("no price books")
	}
	slices.Sort(files)
	name := regexp.MustCompile(`pricebook-(.+)\.json$`)
	newestApproved, current := "", 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var head struct {
			Version        string `json:"version"`
			Status         string `json:"status"`
			CatalogVersion string `json:"catalog_version"`
		}
		if err := json.Unmarshal(b, &head); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		if v := name.FindStringSubmatch(f)[1]; head.Version != v {
			t.Errorf("%s holds version %q", f, head.Version)
		}
		if head.CatalogVersion == "2026-10-20-v1" {
			continue
		}
		cat := catalogFor(head.CatalogVersion)
		if cat == nil {
			t.Errorf("%s prices catalog %q, which deploy/billing does not hold", f, head.CatalogVersion)
			continue
		}
		current++
		if _, err := plans.LoadPriceBook(f, cat); err != nil {
			t.Error(err)
		}
		if head.Status == plans.BookApproved {
			newestApproved = f
		}
	}
	if current == 0 {
		t.Error("no book prices a catalog in deploy/billing")
	}
	for book, catalog := range map[string]string{flatApprovedBook: "2026-11-14-v1", freeStorageBook: "2026-11-15-v1", mediaBook: "2026-11-26-v1"} {
		if b, err := plans.LoadPriceBook(book, catalogFor(catalog)); err != nil || !b.Approved() {
			t.Errorf("%s: %v; want an approved book that loads", book, err)
		}
	}
	if newestApproved != approvedBook {
		t.Errorf("the newest approved book is %s, not %s", newestApproved, approvedBook)
	}
	for book, catalog := range map[string]string{flatDraftBook: "2026-11-14-v1", freeStorageDraftBook: "2026-11-15-v1"} { // drafts

		draft, err := plans.LoadPriceBook(book, catalogFor(catalog))
		if err != nil || draft.Approved() {
			t.Fatalf("%s: %v, approved %v; want a draft that loads", book, err, err == nil && draft.Approved())
		}
	}
}

// freeStorageDraftBook is the draft for catalog 2026-11-15-v1 (#1076).
const freeStorageDraftBook = "../../deploy/billing/pricebook-2026-11-15-v1.json"

// The flat book (#1033) on an account that already has the previous
// approved book's objects: a sandbox --apply of the default (approved flat)
// book reuses the eight products, makes the media pack's (2026-12-10-v1),
// and adds its 27 prices beside the earlier ones, Teams and Business at
// their flat yearly price; the printed price map names only the default
// book's keys. A live run, dry runs included, refuses the flat draft.
func TestStripeSetupFlatBook(t *testing.T) {
	w := newStripeWorld(t, sandboxAccount, false)
	if stdout, stderr, code := w.run([]string{"PRICE_BOOK=" + prevApprovedBook}, "--apply"); code != 0 {
		t.Fatalf("earlier book --apply failed (%d):\n%s\n%s", code, stdout, stderr)
	}
	stdout, stderr, code := w.run(nil, "--apply")
	if code != 0 {
		t.Fatalf("flat --apply failed (%d):\n%s\n%s", code, stdout, stderr)
	}
	fw := w.load()
	if n := len(fw.Objects["products"]); n != 9 {
		t.Errorf("%d products, want the approved run's 8 reused and the media pack's", n)
	}
	if n := len(fw.Objects["prices"]); n != 51 {
		t.Errorf("%d prices, want the earlier book's 24 and the default book's 27", n)
	}
	want := map[string]float64{
		"2026-12-10-v1/community/eur": 5000, "2026-12-10-v1/community/usd": 6000, "2026-12-10-v1/community/gbp": 4500,
		"2026-12-10-v1/business/eur": 50000, "2026-12-10-v1/business/usd": 60000, "2026-12-10-v1/business/gbp": 45000,
		"2026-12-10-v1/personal/eur":   2400,
		"2026-12-10-v1/pack/media/usd": 12000, "2026-12-10-v1/pack/media/eur": 10000, "2026-12-10-v1/pack/media/gbp": 9000,
	}
	for _, p := range fw.Objects["prices"] {
		k, _ := p["lookup_key"].(string)
		if amount, ok := want[k]; ok {
			if p["unit_amount"] != amount {
				t.Errorf("%s: unit_amount %v, want %v", k, p["unit_amount"], amount)
			}
			delete(want, k)
		}
	}
	if len(want) != 0 {
		t.Errorf("no prices for %v", want)
	}
	line := ""
	for _, l := range strings.Split(stdout, "\n") {
		if strings.HasPrefix(l, "CARLOS_BILLING_PRICES='") {
			line = strings.TrimSuffix(strings.TrimPrefix(l, "CARLOS_BILLING_PRICES='"), "'")
		}
	}
	var printed map[string]string
	if err := json.Unmarshal([]byte(line), &printed); err != nil || len(printed) != 27 {
		t.Fatalf("printed price map %q: %v, want the default book's 27 keys", line, err)
	}
	for k := range printed {
		if !strings.HasPrefix(k, "2026-12-10-v1/") {
			t.Errorf("printed key %q is not the default book's", k)
		}
	}

	live := newStripeWorld(t, liveAccount, true)
	_, stderr, code = live.run([]string{"STRIPE_LIVE_ACCOUNT=" + liveAccount, "PRICE_BOOK=" + flatDraftBook}, "--live")
	if code == 0 || !strings.Contains(stderr, "approved") {
		t.Fatalf("a live dry run of the draft = %d %q, want refused for not being approved", code, stderr)
	}
}
