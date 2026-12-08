package main

import (
	"bytes"
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
)

// policyChangeFor parses --egress-allow and --size as `carlos apps set` does
// and builds the change from them.
func policyChangeFor(t *testing.T, args ...string) (*policyChange, error) {
	t.Helper()
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	egress := fs.String("egress-allow", "", "")
	size := fs.String("size", "", "")
	if err := fs.Parse(args); err != nil {
		t.Fatal(err)
	}
	return appsPolicyChangeFrom(fs, *egress, *size)
}

// policyConsole is a fake console's policy door. getBody is the GET's
// answer (getStatus when set); putStatus/putBody the PUT's. accounts is the
// memberships listing (GET /api/cli/apps); "" answers it as an older
// console does, with a bare 404. calls leaves the listing out.
type policyConsole struct {
	accounts  string
	getStatus int
	getBody   string
	putStatus int
	putBody   string

	mu       sync.Mutex
	calls    []string
	puts     []string
	ifMatch  []string
	ifNoneMt []string
}

func (c *policyConsole) session(t *testing.T) *apiSession {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Method == http.MethodGet && r.URL.Path == "/api/cli/apps" {
			if c.accounts == "" {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, c.accounts)
			return
		}
		c.mu.Lock()
		c.calls = append(c.calls, r.Method+" "+r.URL.Path)
		c.mu.Unlock()
		answer := func(status int, body string) {
			if status == 0 {
				status = http.StatusOK
			}
			if strings.HasPrefix(body, "{") {
				w.Header().Set("Content-Type", "application/json")
			}
			w.WriteHeader(status)
			io.WriteString(w, body)
		}
		if !strings.HasSuffix(r.URL.Path, "/policy") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch r.Method {
		case http.MethodGet:
			answer(c.getStatus, c.getBody)
		case http.MethodPut:
			c.mu.Lock()
			c.puts = append(c.puts, string(b))
			c.ifMatch = append(c.ifMatch, r.Header.Get("If-Match"))
			c.ifNoneMt = append(c.ifNoneMt, r.Header.Get("If-None-Match"))
			c.mu.Unlock()
			answer(c.putStatus, c.putBody)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(ts.Close)
	return newTestSession(ts.URL)
}

func TestAppsSetPolicyRefusesClientSide(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"--egress-allow", "10.0.5.20:5432"}, "has a port"},
		{[]string{"--egress-allow", "10.0.64.5/20"}, "has host bits set. write it as 10.0.64.0/20"},
		{[]string{"--egress-allow", "10.0.0.0/8"}, "is wider than /16"},
		{[]string{"--egress-allow", "8.8.8.8"}, "already reachable"},
		{[]string{"--egress-allow", "10.0.5.20,8.8.8.8"}, "already reachable"},
	}
	for _, c := range cases {
		got, err := policyChangeFor(t, c.args...)
		if err == nil || !strings.Contains(err.Error(), c.want) || !strings.HasPrefix(err.Error(), "apps set: --egress-allow: ") || got != nil {
			t.Errorf("%v: change = %+v, err = %v; want an error containing %q", c.args, got, err, c.want)
		}
	}
	for _, bad := range []string{"huge", "", "Large"} {
		got, err := policyChangeFor(t, "--size", bad)
		if err == nil || err.Error() != fmt.Sprintf(appsSetBadSize, bad) || got != nil {
			t.Errorf("--size %q: change = %+v, err = %v", bad, got, err)
		}
	}
	if got, err := policyChangeFor(t); got != nil || err != nil {
		t.Errorf("no policy flag: change = %+v, err = %v; want nil, nil", got, err)
	}
}

func TestChangeAppPolicyWireShape(t *testing.T) {
	ctx := context.Background()
	acct := apiAcct{Seg: "bab"}
	reply := `{"policy":{"v":1,"egress_allow":["10.0.5.20","fd00:5::20"]},"etag":"e2","not_checked":[]}`

	// No object yet: If-None-Match: *, and only the field given.
	c := &policyConsole{getBody: `{"policy":{"v":1},"etag":"","not_checked":[]}`, putBody: reply}
	change, err := policyChangeFor(t, "--egress-allow", "fd00:5::20, 10.0.5.20,10.0.5.20")
	if err != nil {
		t.Fatal(err)
	}
	got, err := c.session(t).changeAppPolicy(ctx, acct, "shop", *change)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"GET /api/cli/apps/bab/shop/policy", "PUT /api/cli/apps/bab/shop/policy"}; !reflect.DeepEqual(c.calls, want) {
		t.Fatalf("requests = %v", c.calls)
	}
	if c.puts[0] != `{"egress_allow":["10.0.5.20","fd00:5::20"]}` || c.ifNoneMt[0] != "*" || c.ifMatch[0] != "" {
		t.Fatalf("PUT %s If-Match %q If-None-Match %q", c.puts[0], c.ifMatch[0], c.ifNoneMt[0])
	}
	if got.ETag != "e2" || !reflect.DeepEqual(got.Policy.EgressAllow, []string{"10.0.5.20", "fd00:5::20"}) {
		t.Fatalf("reply = %+v", got)
	}

	// An object: If-Match its etag.
	c = &policyConsole{getBody: `{"policy":{"v":1,"revision":3},"etag":"\"e1\"","not_checked":[]}`, putBody: reply}
	if _, err := c.session(t).changeAppPolicy(ctx, acct, "shop", *change); err != nil {
		t.Fatal(err)
	}
	if c.ifMatch[0] != `"e1"` || c.ifNoneMt[0] != "" {
		t.Fatalf("If-Match %q If-None-Match %q", c.ifMatch[0], c.ifNoneMt[0])
	}

	// Clearing: an empty allow is [], --size default is "".
	for _, tc := range []struct {
		args []string
		body string
	}{
		{[]string{"--egress-allow", ""}, `{"egress_allow":[]}`},
		{[]string{"--size", "default"}, `{"default_size":""}`},
		{[]string{"--size", "large", "--egress-allow", "10.0.5.20"}, `{"egress_allow":["10.0.5.20"],"default_size":"large"}`},
	} {
		c = &policyConsole{getBody: `{"policy":{"v":1},"etag":"e1"}`, putBody: `{"policy":{"v":1},"etag":"e2"}`}
		change, err := policyChangeFor(t, tc.args...)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := c.session(t).changeAppPolicy(ctx, acct, "shop", *change); err != nil {
			t.Fatal(err)
		}
		if c.puts[0] != tc.body {
			t.Errorf("%v: PUT %s, want %s", tc.args, c.puts[0], tc.body)
		}
	}

	// A 412 is said plainly and not retried.
	c = &policyConsole{getBody: `{"policy":{"v":1},"etag":"e1"}`, putStatus: http.StatusPreconditionFailed,
		putBody: `{"error":"the policy changed since it was read. read it again and retry"}`}
	if _, err := c.session(t).changeAppPolicy(ctx, acct, "shop", *change); err == nil || err.Error() != appsPolicyChanged {
		t.Fatalf("412: err = %v", err)
	}
	if len(c.puts) != 1 {
		t.Fatalf("412: %d PUTs, want 1 (no silent retry)", len(c.puts))
	}

	// A bare 404 is an unknown app, a non-operator, or an older console.
	c = &policyConsole{getStatus: http.StatusNotFound, getBody: "404 page not found\n"}
	if _, err := c.session(t).changeAppPolicy(ctx, acct, "shop", *change); err == nil || err.Error() != fmt.Sprintf(appsPolicyOldConsole, "shop") {
		t.Fatalf("404: err = %v", err)
	}
	if len(c.puts) != 0 {
		t.Fatalf("404: a PUT went out: %v", c.puts)
	}

	// The door's own words come through as they are.
	c = &policyConsole{getBody: `{"policy":{"v":1},"etag":""}`, putStatus: http.StatusNotFound,
		putBody: `{"error":"no instance shop-a.example.com in this app"}`}
	if _, err := c.session(t).changeAppPolicy(ctx, acct, "shop", *change); err == nil || err.Error() != "no instance shop-a.example.com in this app" {
		t.Fatalf("door refusal: err = %v", err)
	}
}

func TestInstancesSetSizeUsesThePolicyDoor(t *testing.T) {
	out := captureStdout(t)
	c := &policyConsole{getBody: `{"policy":{"v":1},"etag":"e1"}`,
		putBody: `{"policy":{"v":1,"sizes":{"shop-a.example.com":{"size":"xlarge","created_at":"2026-10-21T00:00:00Z"}}},"etag":"e2"}`}
	xl := "xlarge"
	if err := instancesSetRun(context.Background(), c.session(t), apiAcct{Seg: "bab"}, "shop", "shop-a.example.com", nil, nil, &xl); err != nil {
		t.Fatal(err)
	}
	if want := []string{"GET /api/cli/apps/bab/shop/policy", "PUT /api/cli/apps/bab/shop/policy"}; !reflect.DeepEqual(c.calls, want) {
		t.Fatalf("requests = %v (want no updates-door request)", c.calls)
	}
	if c.puts[0] != `{"size":{"host":"shop-a.example.com","value":"xlarge"}}` || c.ifMatch[0] != "e1" {
		t.Fatalf("PUT %s If-Match %q", c.puts[0], c.ifMatch[0])
	}
	if want := fmt.Sprintf(instancesSetSizeDone+"\n", "shop-a.example.com", "xlarge") + sizeTakesEffectLine + "\n"; out.String() != want {
		t.Fatalf("stdout = %q, want %q", out.String(), want)
	}

	out.Reset()
	c = &policyConsole{getBody: `{"policy":{"v":1},"etag":"e1"}`, putBody: `{"policy":{"v":1},"etag":"e2"}`}
	def := "default"
	if err := instancesSetRun(context.Background(), c.session(t), apiAcct{Seg: "bab"}, "shop", "shop-a.example.com", nil, nil, &def); err != nil {
		t.Fatal(err)
	}
	if c.puts[0] != `{"size":{"host":"shop-a.example.com","value":"default"}}` {
		t.Fatalf("PUT %s", c.puts[0])
	}
	if want := fmt.Sprintf(instancesSetSizeDefault+"\n", "shop-a.example.com") + sizeTakesEffectLine + "\n"; out.String() != want {
		t.Fatalf("stdout = %q, want %q", out.String(), want)
	}

	// A refused size stops the run: the channel door is not tried after it.
	c = &policyConsole{getBody: `{"policy":{"v":1},"etag":"e1"}`, putStatus: http.StatusPreconditionFailed, putBody: `{"error":"x"}`}
	beta := "beta"
	err := instancesSetRun(context.Background(), c.session(t), apiAcct{Seg: "bab"}, "shop", "shop-a.example.com", nil, &beta, &xl)
	if err == nil || err.Error() != "instances set: "+appsPolicyChanged {
		t.Fatalf("err = %v", err)
	}
	if len(c.calls) != 2 {
		t.Fatalf("requests = %v", c.calls)
	}
}

func TestAppsShowPrintsThePolicy(t *testing.T) {
	out := captureStdout(t)
	c := &policyConsole{getBody: `{"policy":{"v":1,"revision":4,"egress_allow":["10.0.5.20"],"default_size":"large",` +
		`"sizes":{"shop-b.example.com":{"size":"small","created_at":"2026-10-20T00:00:00Z"},` +
		`"shop-a.example.com":{"size":"xlarge","created_at":"2026-10-21T00:00:00Z"}}},` +
		`"etag":"e1","not_checked":[],"stale_overrides":["shop-b.example.com"]}`}
	if err := appsShowRun(context.Background(), c.session(t), apiAcct{Seg: "bab"}, "shop"); err != nil {
		t.Fatal(err)
	}
	want := "egress allow   10.0.5.20\n" +
		"default size   large\n" +
		"size           shop-a.example.com  xlarge\n" +
		"size           shop-b.example.com  small" + appsShowStale + "\n"
	if out.String() != want {
		t.Fatalf("stdout =\n%s\nwant\n%s", out.String(), want)
	}
	if want := []string{"GET /api/cli/apps/bab/shop/policy"}; !reflect.DeepEqual(c.calls, want) {
		t.Fatalf("requests = %v", c.calls)
	}

	out.Reset()
	c = &policyConsole{getBody: `{"policy":{"v":1},"etag":"","not_checked":[]}`}
	if err := appsShowRun(context.Background(), c.session(t), apiAcct{Seg: "bab"}, "shop"); err != nil {
		t.Fatal(err)
	}
	if want := "egress allow   none\ndefault size   the build's size\n"; out.String() != want {
		t.Fatalf("stdout = %q, want %q", out.String(), want)
	}

	c = &policyConsole{getStatus: http.StatusNotFound, getBody: "404 page not found\n"}
	if err := appsShowRun(context.Background(), c.session(t), apiAcct{Seg: "bab"}, "shop"); err == nil || err.Error() != fmt.Sprintf(appsPolicyOldConsole, "shop") {
		t.Fatalf("404: err = %v", err)
	}
}

// TestAppsShowMarksConflicts (#328): a configured address the console's
// report found on a fleet box is marked "!". An address in the report that
// the app no longer allows is not shown, and an old console's reply, with no
// egress_conflicts, marks nothing.
func TestAppsShowMarksConflicts(t *testing.T) {
	out := captureStdout(t)
	c := &policyConsole{getBody: `{"policy":{"v":1,"egress_allow":["10.0.5.20","10.0.64.0/20","fd00:5::20"]},` +
		`"etag":"e1","not_checked":[],"egress_conflicts":["fd00:5::20","10.0.5.30","10.0.64.0/20"]}`}
	if err := appsShowRun(context.Background(), c.session(t), apiAcct{Seg: "bab"}, "shop"); err != nil {
		t.Fatal(err)
	}
	if want := "egress allow   10.0.5.20, !10.0.64.0/20, !fd00:5::20\ndefault size   the build's size\n"; out.String() != want {
		t.Fatalf("stdout = %q, want %q", out.String(), want)
	}

	out.Reset()
	c = &policyConsole{getBody: `{"policy":{"v":1,"egress_allow":["10.0.5.20"]},"etag":"e1","not_checked":[]}`}
	if err := appsShowRun(context.Background(), c.session(t), apiAcct{Seg: "bab"}, "shop"); err != nil {
		t.Fatal(err)
	}
	if want := "egress allow   10.0.5.20\ndefault size   the build's size\n"; out.String() != want {
		t.Fatalf("old console: stdout = %q, want %q", out.String(), want)
	}
}

// TestAppsSetPrintsNotChecked: after the allow line, the boxes the grant
// check could not read are named, only when there are some.
func TestAppsSetPrintsNotChecked(t *testing.T) {
	out := captureStdout(t)
	change, err := policyChangeFor(t, "--egress-allow", "10.0.5.20")
	if err != nil {
		t.Fatal(err)
	}
	c := &policyConsole{getBody: `{"policy":{"v":1},"etag":""}`,
		putBody: `{"policy":{"v":1,"egress_allow":["10.0.5.20"]},"etag":"e1","not_checked":["box-c"]}`}
	if err := appsSetRun(context.Background(), c.session(t), apiAcct{Seg: "bab"}, "shop", nil, nil, change, nil, nil); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf(appsSetEgressDone+"\n", "shop", "10.0.5.20") + fmt.Sprintf(appsSetEgressNotChecked+"\n", "box-c")
	if out.String() != want {
		t.Fatalf("stdout = %q, want %q", out.String(), want)
	}
	if want := "not checked against these boxes, which publish no address list (fleet boxes never do): box-c. each one still refuses an entry that covers its own address\n"; !strings.HasSuffix(out.String(), want) {
		t.Fatalf("stdout = %q, want it to end %q", out.String(), want)
	}

	for _, nc := range []string{`"not_checked":[]`, `"not_checked":["box-c","box-d"]`} {
		out.Reset()
		c = &policyConsole{getBody: `{"policy":{"v":1},"etag":""}`,
			putBody: `{"policy":{"v":1,"egress_allow":["10.0.5.20"]},"etag":"e1",` + nc + `}`}
		if err := appsSetRun(context.Background(), c.session(t), apiAcct{Seg: "bab"}, "shop", nil, nil, change, nil, nil); err != nil {
			t.Fatal(err)
		}
		want := fmt.Sprintf(appsSetEgressDone+"\n", "shop", "10.0.5.20")
		if nc != `"not_checked":[]` {
			want += fmt.Sprintf(appsSetEgressNotChecked+"\n", "box-c, box-d")
		}
		if out.String() != want {
			t.Fatalf("%s: stdout = %q, want %q", nc, out.String(), want)
		}
	}
}

func TestAppsSetWithoutPolicyFlagsSendsNoPolicyRequest(t *testing.T) {
	captureStdout(t)
	var d doorLog
	hold := "hold"
	if err := appsSetRun(context.Background(), appsSetConsole(t, &d), apiAcct{Seg: "bab"}, "shop", &swapPolicyReq{Swap: &hold}, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if want := []string{"PUT /api/cli/apps/bab/shop/swap"}; !reflect.DeepEqual(d.got(), want) {
		t.Fatalf("doors = %v", d.got())
	}
}

// The policy change comes after the swap and update policy changes, one line
// for each field it carried, from what the console stored.
func TestAppsSetRunPolicyChangePrintsWhatTheConsoleStored(t *testing.T) {
	out := captureStdout(t)
	c := &policyConsole{getBody: `{"policy":{"v":1},"etag":""}`,
		putBody: `{"policy":{"v":1,"egress_allow":["10.0.5.20","fd00:5::20"],"default_size":"large"},"etag":"e1"}`}
	change, err := policyChangeFor(t, "--egress-allow", "10.0.5.20,fd00:5::20", "--size", "large")
	if err != nil {
		t.Fatal(err)
	}
	if err := appsSetRun(context.Background(), c.session(t), apiAcct{Seg: "bab"}, "shop", nil, nil, change, nil, nil); err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf(appsSetEgressDone+"\n", "shop", "10.0.5.20, fd00:5::20") + fmt.Sprintf(appsSetSizeDone+"\n", "shop", "large") + sizeTakesEffectLine + "\n"
	if out.String() != want {
		t.Fatalf("stdout = %q, want %q", out.String(), want)
	}

	out.Reset()
	c = &policyConsole{getBody: `{"policy":{"v":1,"egress_allow":["10.0.5.20"],"default_size":"large"},"etag":"e1"}`,
		putBody: `{"policy":{"v":1},"etag":"e2"}`}
	change, err = policyChangeFor(t, "--egress-allow", "", "--size", "default")
	if err != nil {
		t.Fatal(err)
	}
	if err := appsSetRun(context.Background(), c.session(t), apiAcct{Seg: "bab"}, "shop", nil, nil, change, nil, nil); err != nil {
		t.Fatal(err)
	}
	want = fmt.Sprintf(appsSetEgressCleared+"\n", "shop") + fmt.Sprintf(appsSetSizeCleared+"\n", "shop") + sizeTakesEffectLine + "\n"
	if out.String() != want {
		t.Fatalf("stdout = %q, want %q", out.String(), want)
	}

	// A refused change is the console's words under the verb.
	c = &policyConsole{getBody: `{"policy":{"v":1},"etag":"e1"}`, putStatus: http.StatusPreconditionFailed, putBody: `{"error":"x"}`}
	err = appsSetRun(context.Background(), c.session(t), apiAcct{Seg: "bab"}, "shop", nil, nil, change, nil, nil)
	if err == nil || err.Error() != fmt.Sprintf(appsSetError, appsPolicyChanged) {
		t.Fatalf("err = %v", err)
	}
}

// The policy door takes the account's sqid and resolves no names, so a name
// given with --account (or as the configured default) is resolved to the
// sqid among the caller's memberships before the request; one no membership
// names, such as another tenant's sqid, travels as it is.
func TestAppPolicyResolvesAnAccountNameToItsSqid(t *testing.T) {
	ctx := context.Background()
	accounts := `{"accounts":[{"name":"shop-team","sqid":"bab","role":"owner","apps":["shop"]},{"name":"other","sqid":"zzz","role":"member","apps":[]}]}`
	captureStdout(t)

	c := &policyConsole{accounts: accounts, getBody: `{"policy":{"v":1},"etag":""}`}
	if err := appsShowRun(ctx, c.session(t), apiAcct{Seg: "Shop-Team"}, "shop"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"GET /api/cli/apps/bab/shop/policy"}; !reflect.DeepEqual(c.calls, want) {
		t.Fatalf("apps show: requests = %v, want %v", c.calls, want)
	}

	c = &policyConsole{accounts: accounts, getBody: `{"policy":{"v":1},"etag":""}`, putBody: `{"policy":{"v":1,"default_size":"large"},"etag":"e1"}`}
	large := "large"
	if err := appsSetRun(ctx, c.session(t), apiAcct{Seg: "shop-team"}, "shop", nil, nil, &policyChange{DefaultSize: &large}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if want := []string{"GET /api/cli/apps/bab/shop/policy", "PUT /api/cli/apps/bab/shop/policy"}; !reflect.DeepEqual(c.calls, want) {
		t.Fatalf("apps set: requests = %v, want %v", c.calls, want)
	}

	c = &policyConsole{accounts: accounts, getBody: `{"policy":{"v":1},"etag":""}`, putBody: `{"policy":{"v":1},"etag":"e1"}`}
	def := "default"
	if err := instancesSetRun(ctx, c.session(t), apiAcct{Seg: "shop-team"}, "shop", "shop-a.example.com", nil, nil, &def); err != nil {
		t.Fatal(err)
	}
	if want := []string{"GET /api/cli/apps/bab/shop/policy", "PUT /api/cli/apps/bab/shop/policy"}; !reflect.DeepEqual(c.calls, want) {
		t.Fatalf("instances set: requests = %v, want %v", c.calls, want)
	}

	// A sqid no membership names (an operator acting on another account).
	c = &policyConsole{accounts: accounts, getBody: `{"policy":{"v":1},"etag":""}`}
	if err := appsShowRun(ctx, c.session(t), apiAcct{Seg: "bcd"}, "shop"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"GET /api/cli/apps/bcd/shop/policy"}; !reflect.DeepEqual(c.calls, want) {
		t.Fatalf("foreign sqid: requests = %v, want %v", c.calls, want)
	}
}

// TestPrintSizeCommitted: one line per box the console checked, in the
// order it sent them, with the box's committed, total and free MiB.
func TestPrintSizeCommitted(t *testing.T) {
	var buf bytes.Buffer
	printSizeCommitted(&buf, []sizeCommittedBox{
		{Box: "annie", CommittedMiB: 2304, TotalMiB: 3884, FreeMiB: 1200},
		{Box: "bx-1", CommittedMiB: 1024, TotalMiB: 16384, FreeMiB: 9000},
	})
	want := "annie: 2304 MiB committed to awake instances, of 3884 MiB. 1200 MiB free\n" +
		"bx-1: 1024 MiB committed to awake instances, of 16384 MiB. 9000 MiB free\n"
	if buf.String() != want {
		t.Fatalf("got %q, want %q", buf.String(), want)
	}
	buf.Reset()
	printSizeCommitted(&buf, nil)
	if buf.Len() != 0 {
		t.Fatalf("no boxes printed %q", buf.String())
	}
}

// After a size change, both verbs print the reply's committed lines under
// the size line, then when the new size takes effect (ruling 12); an older
// console's reply, with no committed key, prints no committed line.
func TestSizeChangePrintsCommitted(t *testing.T) {
	if sizeTakesEffectLine != "the new memory size applies at the next start. a larger size also applies at the next deploy; a smaller size waits for a cold start. CPU and IO apply now" {
		t.Fatalf("sizeTakesEffectLine = %q", sizeTakesEffectLine)
	}
	out := captureStdout(t)
	committed := `"committed":[{"box":"annie","committed_mib":2304,"total_mib":3884,"free_mib":1200}]`
	line := "annie: 2304 MiB committed to awake instances, of 3884 MiB. 1200 MiB free\n"

	c := &policyConsole{getBody: `{"policy":{"v":1},"etag":""}`,
		putBody: `{"policy":{"v":1,"default_size":"large"},"etag":"e1",` + committed + `}`}
	change, err := policyChangeFor(t, "--size", "large")
	if err != nil {
		t.Fatal(err)
	}
	if err := appsSetRun(context.Background(), c.session(t), apiAcct{Seg: "bab"}, "shop", nil, nil, change, nil, nil); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf(appsSetSizeDone+"\n", "shop", "large") + line + sizeTakesEffectLine + "\n"; out.String() != want {
		t.Fatalf("apps set: stdout = %q, want %q", out.String(), want)
	}

	out.Reset()
	c = &policyConsole{getBody: `{"policy":{"v":1},"etag":"e1"}`,
		putBody: `{"policy":{"v":1,"sizes":{"shop-a.example.com":{"size":"large","created_at":"2026-10-21T00:00:00Z"}}},"etag":"e2",` + committed + `}`}
	large := "large"
	if err := instancesSetRun(context.Background(), c.session(t), apiAcct{Seg: "bab"}, "shop", "shop-a.example.com", nil, nil, &large); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf(instancesSetSizeDone+"\n", "shop-a.example.com", "large") + line + sizeTakesEffectLine + "\n"; out.String() != want {
		t.Fatalf("instances set: stdout = %q, want %q", out.String(), want)
	}
}

// A reply's warnings print as the console wrote them, one per line, after
// the committed lines, from both verbs; a reply with none prints none.
func TestSizeChangePrintsWarnings(t *testing.T) {
	out := captureStdout(t)
	const warn = "annie: sizes add up to more than the box can give"
	line := "annie: 2304 MiB committed to awake instances, of 3884 MiB. 1200 MiB free\n"
	body := `"committed":[{"box":"annie","committed_mib":2304,"total_mib":3884,"free_mib":1200}],"warnings":["` + warn + `"]`

	c := &policyConsole{getBody: `{"policy":{"v":1},"etag":""}`,
		putBody: `{"policy":{"v":1,"default_size":"8g"},"etag":"e1",` + body + `}`}
	change, err := policyChangeFor(t, "--size", "8g")
	if err != nil {
		t.Fatal(err)
	}
	if err := appsSetRun(context.Background(), c.session(t), apiAcct{Seg: "bab"}, "shop", nil, nil, change, nil, nil); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf(appsSetSizeDone+"\n", "shop", "8g") + line + warn + "\n" + sizeTakesEffectLine + "\n"; out.String() != want {
		t.Fatalf("apps set: stdout = %q, want %q", out.String(), want)
	}

	out.Reset()
	c = &policyConsole{getBody: `{"policy":{"v":1},"etag":"e1"}`,
		putBody: `{"policy":{"v":1,"sizes":{"shop-a.example.com":{"size":"8g","created_at":"2026-10-21T00:00:00Z"}}},"etag":"e2",` + body + `}`}
	size := "8g"
	if err := instancesSetRun(context.Background(), c.session(t), apiAcct{Seg: "bab"}, "shop", "shop-a.example.com", nil, nil, &size); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf(instancesSetSizeDone+"\n", "shop-a.example.com", "8g") + line + warn + "\n" + sizeTakesEffectLine + "\n"; out.String() != want {
		t.Fatalf("instances set: stdout = %q, want %q", out.String(), want)
	}
}

// #892 PS-2-C18: the console's warnings print on the GET (apps show),
// after the policy, and on every PUT, an egress-only one included.
func TestPolicyWarningsPrintOnShowAndEveryPut(t *testing.T) {
	out := captureStdout(t)
	const warn = "warning: shop-a.example.com runs 2 copies at size 16g, which is too big for pi-1 to start a new build beside the old one, so deploys to it will fail. choose 12g or smaller"
	c := &policyConsole{getBody: `{"policy":{"v":1,"default_size":"16g"},"etag":"e1","not_checked":[],"warnings":["` + warn + `"]}`}
	if err := appsShowRun(context.Background(), c.session(t), apiAcct{Seg: "bab"}, "shop"); err != nil {
		t.Fatal(err)
	}
	if want := "egress allow   none\ndefault size   16g\n" + warn + "\n"; out.String() != want {
		t.Fatalf("apps show: stdout = %q, want %q", out.String(), want)
	}

	out.Reset()
	change, err := policyChangeFor(t, "--egress-allow", "10.0.5.20")
	if err != nil {
		t.Fatal(err)
	}
	c = &policyConsole{getBody: `{"policy":{"v":1},"etag":"e1"}`,
		putBody: `{"policy":{"v":1,"egress_allow":["10.0.5.20"]},"etag":"e2","not_checked":[],"warnings":["` + warn + `"]}`}
	if err := appsSetRun(context.Background(), c.session(t), apiAcct{Seg: "bab"}, "shop", nil, nil, change, nil, nil); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf(appsSetEgressDone+"\n", "shop", "10.0.5.20") + warn + "\n"; out.String() != want {
		t.Fatalf("apps set --egress-allow: stdout = %q, want %q", out.String(), want)
	}
}
