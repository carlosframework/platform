package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// `carlos apps set <app> --process <worker> --size <size>` and the process
// sizes in `carlos apps show` (#1743, plan 2026-12-07 Task 16; spec §6.7).
// App shop, workers sidekiq and mail-jobs. Every line is a row of
// docs/superpowers/plans/2026-12-07-process-sizes-copy.md.

// The approved lines at the floor, filled as the CLI fills them.
var (
	pzCLI03 = "process size of sidekiq for shop set to 12g. it applies at the worker's next start"
	pzCLI04 = "process size of sidekiq for shop cleared. from its next start the worker runs in the copy's slice without a size of its own"
	pzCLI13 = `apps set: --process needs --size: a process size such as 12g, or "" to clear it`
	pzCLI14 = "apps set: --process and --size change one worker's size and nothing else. change other settings in a separate carlos apps set"
	pzCLI15 = `apps set: with --process, --size is one of 4g, 6g, 8g, 12g, 16g, 24g, 32g, 48g, 96g or 192g, or "" to clear it, not "2g"`
	pzCLI16 = "not found: either shop is not an app in this account, you are not a system operator, or this console predates process sizes (it needs " + release.ProcessSizesFloor + " or later)"
	pzCLI37 = "first process size on this deployment: from now on it cannot run a console older than " + release.ProcessSizesFloor + ", even after every process size is cleared"
	pzCLI40 = "the process size is saved, but the console floor is not confirmed yet. run the same command again"
)

// pzWarning is a PZ-17 line as the console composes it.
const pzWarning = "warning: during a deploy, web twice and the process sizes on box-a may add up to 36864 MiB, more than the 28672 MiB it can give. a process there may run out of memory"

// processSizeConsole is a fake console's process-size door: it records each
// request and answers status and body.
type processSizeConsole struct {
	status int
	body   string

	mu    sync.Mutex
	calls []string
	puts  []string
}

// login starts the console and logs this test's CLI in to it, so
// runAppsSet resolves a session as a real run does.
func (c *processSizeConsole) login(t *testing.T) string {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		c.mu.Lock()
		c.calls = append(c.calls, r.Method+" "+r.URL.Path)
		if r.Method == http.MethodPut {
			c.puts = append(c.puts, string(b))
		}
		c.mu.Unlock()
		if !strings.HasSuffix(r.URL.Path, "/policy/process-size") {
			http.NotFound(w, r)
			return
		}
		status := c.status
		if status == 0 {
			status = http.StatusOK
		}
		if strings.HasPrefix(c.body, "{") {
			w.Header().Set("Content-Type", "application/json")
		}
		w.WriteHeader(status)
		io.WriteString(w, c.body)
	}))
	t.Cleanup(ts.Close)
	useIsolatedConfig(t)
	clearDeploymentEnv(t)
	f, _ := loadCredentials()
	f.put(credential{Console: ts.URL, Address: "op@example.com", Token: "t1", ExpiresAt: time.Now().Add(time.Hour)})
	if err := f.save(); err != nil {
		t.Fatal(err)
	}
	return ts.URL
}

// appsSetArgs is `apps set shop` against the fake console, then args.
func appsSetArgs(console string, args ...string) []string {
	return append([]string{"shop", "--account-id", "bab", "--console", console}, args...)
}

func TestAppsSetProcessSize(t *testing.T) {
	const reply = `{"policy":{"v":1,"process_sizes":{"sidekiq":"12g"}},"etag":"e2","not_checked":[],"wanted_process_sizes":{"sidekiq":"12g"}}`
	t.Run("a set", func(t *testing.T) {
		out := captureStdout(t)
		c := &processSizeConsole{body: reply}
		if err := runAppsSet(appsSetArgs(c.login(t), "--process", "sidekiq", "--size", "12g")); err != nil {
			t.Fatal(err)
		}
		if want := []string{"PUT /api/cli/apps/bab/shop/policy/process-size"}; !reflect.DeepEqual(c.calls, want) {
			t.Fatalf("requests = %v", c.calls)
		}
		if want := []string{`{"type":"sidekiq","size":"12g"}`}; !reflect.DeepEqual(c.puts, want) {
			t.Fatalf("bodies = %q", c.puts)
		}
		if out.String() != pzCLI03+"\n" {
			t.Fatalf("stdout = %q", out.String())
		}
	})
	t.Run("warnings, then the first use", func(t *testing.T) {
		out := captureStdout(t)
		c := &processSizeConsole{body: strings.TrimSuffix(reply, "}") + `,"warnings":["` + pzWarning + `"],"first_process_size":true}`}
		if err := runAppsSet(appsSetArgs(c.login(t), "--process", "sidekiq", "--size", "12g")); err != nil {
			t.Fatal(err)
		}
		if want := pzCLI03 + "\n" + pzWarning + "\n" + pzCLI37 + "\n"; out.String() != want {
			t.Fatalf("stdout =\n%s\nwant\n%s", out.String(), want)
		}
	})
	t.Run("a clear", func(t *testing.T) {
		out := captureStdout(t)
		c := &processSizeConsole{body: `{"policy":{"v":1},"etag":"e3","not_checked":[]}`}
		if err := runAppsSet(appsSetArgs(c.login(t), "--process", "sidekiq", "--size", "")); err != nil {
			t.Fatal(err)
		}
		if want := []string{`{"type":"sidekiq","size":""}`}; !reflect.DeepEqual(c.puts, want) {
			t.Fatalf("bodies = %q", c.puts)
		}
		if out.String() != pzCLI04+"\n" {
			t.Fatalf("stdout = %q", out.String())
		}
	})
	t.Run("the floor not confirmed", func(t *testing.T) {
		out := captureStdout(t)
		c := &processSizeConsole{status: http.StatusServiceUnavailable, body: `{"error":"` + pzCLI40 + `"}`}
		err := runAppsSet(appsSetArgs(c.login(t), "--process", "sidekiq", "--size", "12g"))
		var ee *exitError
		if !errors.As(err, &ee) || ee.code == 0 || err.Error() != "apps set: "+pzCLI40 {
			t.Fatalf("err = %v; want a non-zero exit saying PZ-40", err)
		}
		if out.Len() != 0 {
			t.Fatalf("stdout = %q", out.String())
		}
	})
	t.Run("an older console", func(t *testing.T) {
		c := &processSizeConsole{status: http.StatusNotFound, body: "404 page not found\n"}
		if err := runAppsSet(appsSetArgs(c.login(t), "--process", "sidekiq", "--size", "12g")); err == nil || err.Error() != "apps set: "+pzCLI16 {
			t.Fatalf("err = %v; want PZ-16", err)
		}
	})
	t.Run("refused before any request", func(t *testing.T) {
		for _, c := range []struct {
			args []string
			want string
		}{
			{[]string{"--process", "sidekiq"}, pzCLI13},
			{[]string{"--process", "sidekiq", "--size", "12g", "--egress-allow", "10.0.5.20"}, pzCLI14},
			{[]string{"--process", "sidekiq", "--size", "12g", "--copies", "2"}, pzCLI14},
			{[]string{"--process", "sidekiq", "--size", "12g", "--swap", "hold"}, pzCLI14},
			{[]string{"--process", "sidekiq", "--size", "2g"}, pzCLI15},
			{[]string{"--process", "sidekiq", "--size", "large"}, strings.Replace(pzCLI15, `"2g"`, `"large"`, 1)},
		} {
			fake := &processSizeConsole{body: reply}
			err := runAppsSet(appsSetArgs(fake.login(t), c.args...))
			if err == nil || err.Error() != c.want {
				t.Errorf("%v: err = %v; want %q", c.args, err, c.want)
			}
			if len(fake.calls) != 0 {
				t.Errorf("%v: requests %v; want none", c.args, fake.calls)
			}
		}
	})
}

// pzShowConsole is shop's policy GET with the process size fields extra
// carries.
func pzShowConsole(extra string) *policyConsole {
	return &policyConsole{getBody: `{"policy":{"v":1,"egress_allow":["10.0.5.20"],"default_size":"12g"},"etag":"e1","not_checked":[]` + extra + `}`}
}

func TestAppsShowProcessSizes(t *testing.T) {
	show := func(t *testing.T, c *policyConsole) string {
		t.Helper()
		out := captureStdout(t)
		if err := appsShowRun(context.Background(), c.session(t), apiAcct{Seg: "bab"}, "shop"); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	const head = "egress allow   10.0.5.20\ndefault size   12g\n"
	const indent = "               "
	t.Run("no process size, no state: as before", func(t *testing.T) {
		if got := show(t, pzShowConsole("")); got != head {
			t.Fatalf("stdout = %q; want %q", got, head)
		}
	})
	t.Run("sizes, one undeclared", func(t *testing.T) {
		got := show(t, pzShowConsole(`,"wanted_process_sizes":{"sidekiq":"12g","mail-jobs":"8g"},"undeclared_process_sizes":["mail-jobs"]`))
		want := head + "process sizes  mail-jobs 8g (not declared by the serving release), sidekiq 12g\n"
		if got != want {
			t.Fatalf("stdout =\n%s\nwant\n%s", got, want)
		}
	})
	t.Run("after the size lines", func(t *testing.T) {
		c := &policyConsole{getBody: `{"policy":{"v":1,"sizes":{"shop-a.example.com":{"size":"large","created_at":"2026-10-20T00:00:00Z"}}},` +
			`"etag":"e1","not_checked":[],"wanted_process_sizes":{"sidekiq":"12g"}}`}
		want := "egress allow   none\ndefault size   the build's size\nsize           shop-a.example.com  large\nprocess sizes  sidekiq 12g\n"
		if got := show(t, c); got != want {
			t.Fatalf("stdout =\n%s\nwant\n%s", got, want)
		}
	})
	const sized = `,"wanted_process_sizes":{"sidekiq":"12g"}`
	for _, c := range []struct {
		name, pub, want string
	}{
		{"owed", `{"state":"owed","revision":3}`, "not published yet. if this stays, run the same carlos apps set again"},
		{"dropped", `{"state":"dropped","revision":4,"detected_at":"2026-12-07T14:02:31Z","missing":["sidekiq"]}`,
			"dropped at 2026-12-07 14:02 UTC: an older console wrote the policy without sidekiq 12g. this console puts them back when it next signs the policy"},
		{"repair pending", `{"state":"repair-pending","revision":42,"detected_at":"2026-12-07T14:02:31Z","missing":["sidekiq"]}`,
			"dropped at 2026-12-07 14:02 UTC. republished at revision 42, not confirmed yet"},
		{"repaired", `{"state":"repaired","revision":42,"detected_at":"2026-12-07T14:02:31Z","confirmed":true,"missing":["sidekiq"]}`,
			"dropped at 2026-12-07 14:02 UTC. republished at revision 42"},
		{"removed", `{"state":"removed","revision":2,"detected_at":"2026-12-07T14:02:31Z","confirmed":true,"removed":["mail-jobs=8g","old=4g"]}`,
			"removed at revision 2: mail-jobs 8g, old 4g. the published policy had them, and this console's settings did not"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := show(t, pzShowConsole(sized+`,"process_size_publication":`+c.pub))
			want := head + "process sizes  sidekiq 12g\n" + indent + c.want + "\n"
			if got != want {
				t.Fatalf("stdout =\n%s\nwant\n%s", got, want)
			}
		})
	}
	t.Run("an unconfirmed removal says nothing yet", func(t *testing.T) {
		got := show(t, pzShowConsole(sized+`,"process_size_publication":{"state":"removed","revision":2,"detected_at":"2026-12-07T14:02:31Z","removed":["old=4g"]}`))
		if want := head + "process sizes  sidekiq 12g\n"; got != want {
			t.Fatalf("stdout =\n%s\nwant\n%s", got, want)
		}
	})
	t.Run("a removal with no size left", func(t *testing.T) {
		got := show(t, pzShowConsole(`,"process_size_publication":{"state":"removed","revision":2,"detected_at":"2026-12-07T14:02:31Z","confirmed":true,"removed":["sidekiq=12g"]}`))
		want := head + "process sizes  none\n" + indent +
			"removed at revision 2: sidekiq 12g. the published policy had them, and this console's settings did not\n"
		if got != want {
			t.Fatalf("stdout =\n%s\nwant\n%s", got, want)
		}
	})
}
