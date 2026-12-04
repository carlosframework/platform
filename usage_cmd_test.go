package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// usageFake is a console that answers every request for /usage with one
// status and body, and counts the requests it saw.
type usageFake struct {
	hits  atomic.Int32
	query atomic.Value // the last raw query
}

func newUsageFake(t *testing.T, status int, body []byte) *usageFake {
	t.Helper()
	f := &usageFake{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		f.query.Store(r.URL.RawQuery)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		w.Write(body)
	}))
	t.Cleanup(srv.Close)
	clearDeploymentEnv(t)
	useTempCredentials(t)
	t.Setenv("CARLOS_CONSOLE", srv.URL)
	t.Setenv("CARLOS_SERVICE_TOKEN", "tok")
	return f
}

func usageNow(t *testing.T, s string) {
	t.Helper()
	at, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t.Fatal(err)
	}
	orig := usageClock
	usageClock = func() time.Time { return at }
	t.Cleanup(func() { usageClock = orig })
}

const usageJanBody = `{"app":"patrix-sites","month":"2027-01","from":"2027-01-01T00:00:00Z","to":"2027-02-01T00:00:00Z",` +
	`"instances":[{"host":"alpha.patrix.site","bytes_out":15245075046,"requests":1204331},` +
	`{"host":"beta.patrix.site","bytes_out":327155712,"requests":40112}],` +
	`"unattributed":{"bytes_out":1153434,"requests":88},` +
	`"total":{"bytes_out":15573384192,"requests":1244531},"read_at":"2027-01-14T13:05:30Z"}` + "\n"

func TestUsageHumanOutput(t *testing.T) {
	newUsageFake(t, 200, []byte(usageJanBody))
	usageNow(t, "2027-01-14T13:06:00Z")
	buf := captureStdout(t)
	if err := runUsage([]string{"--app", "patrix-sites", "--account", "ops"}); err != nil {
		t.Fatal(err)
	}
	want := "patrix-sites, January 2027 so far: 14.5GB sent, 1,244,531 requests\n" +
		"Counted up to 14 Jan 13:05 UTC. Traffic not yet counted is not shown.\n" +
		"\n" +
		"  Instance                 Sent     Requests\n" +
		"  alpha.patrix.site        14.2GB   1,204,331\n" +
		"  beta.patrix.site         312.0MB     40,112\n" +
		"  Not tied to an instance  1.1MB           88\n" +
		"\n" +
		"  2 instances\n"
	if got := buf.String(); got != want {
		t.Fatalf("output:\n%s\nwant:\n%s", got, want)
	}
}

func TestUsagePastMonthAndOneInstance(t *testing.T) {
	body := `{"app":"patrix-sites","month":"2026-12","from":"2026-12-01T00:00:00Z","to":"2027-01-01T00:00:00Z",` +
		`"instances":[{"host":"alpha.patrix.site","bytes_out":10523451801,"requests":802114}],` +
		`"unattributed":{"bytes_out":0,"requests":0},"total":{"bytes_out":10523451801,"requests":802114},"read_at":"2027-01-14T13:05:30Z"}`
	f := newUsageFake(t, 200, []byte(body))
	usageNow(t, "2027-01-14T13:06:00Z")
	buf := captureStdout(t)
	if err := runUsage([]string{"--app", "patrix-sites", "--account", "ops", "--month", "2026-12"}); err != nil {
		t.Fatal(err)
	}
	if q, _ := f.query.Load().(string); q != "month=2026-12" {
		t.Fatalf("query = %q", q)
	}
	got := buf.String()
	for _, want := range []string{
		"patrix-sites, December 2026: 9.8GB sent, 802,114 requests\n",
		"Counted up to 31 Dec 23:59 UTC. Traffic not yet counted is not shown.\n",
		"\n  1 instance\n",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("output %q lacks %q", got, want)
		}
	}
	if strings.Contains(got, "Not tied") {
		t.Fatalf("output has an unattributed row with none counted:\n%s", got)
	}
}

func TestUsageNothingCounted(t *testing.T) {
	body := `{"app":"patrix-sites","month":"2027-01","from":"2027-01-01T00:00:00Z","to":"2027-02-01T00:00:00Z",` +
		`"instances":[],"unattributed":{"bytes_out":0,"requests":0},"total":{"bytes_out":0,"requests":0},"read_at":"2027-01-02T00:00:00Z"}`
	newUsageFake(t, 200, []byte(body))
	usageNow(t, "2027-01-02T00:01:00Z")
	buf := captureStdout(t)
	if err := runUsage([]string{"--app", "patrix-sites", "--account", "ops"}); err != nil {
		t.Fatal(err)
	}
	if want := "patrix-sites, January 2027 so far: nothing counted yet\n"; buf.String() != want {
		t.Fatalf("output = %q, want %q", buf.String(), want)
	}
}

func TestUsageJSONPassThrough(t *testing.T) {
	newUsageFake(t, 200, []byte(usageJanBody))
	buf := captureStdout(t)
	if err := runUsage([]string{"--app", "patrix-sites", "--account", "ops", "--json"}); err != nil {
		t.Fatal(err)
	}
	if buf.String() != usageJanBody {
		t.Fatalf("--json = %q, want the body as received", buf.String())
	}
}

func TestUsageBeforeStart(t *testing.T) {
	newUsageFake(t, 409, []byte(`{"error":"Counting by instance starts on 1 January 2027. Ask for 2027-01 or later.","first_month":"2027-01"}`))
	buf := captureStdout(t)
	if err := runUsage([]string{"--app", "patrix-sites", "--account", "ops", "--month", "2026-11"}); err != nil {
		t.Fatalf("a month before counting is not an error: %v", err)
	}
	if want := "Counting by instance starts on 1 January 2027.\n"; buf.String() != want {
		t.Fatalf("output = %q, want %q", buf.String(), want)
	}
}

func TestUsageRouteErrorIsReturned(t *testing.T) {
	newUsageFake(t, 503, []byte(`{"error":"The console is still checking its hostname history. Try again in a minute."}`))
	captureStdout(t)
	err := runUsage([]string{"--app", "patrix-sites", "--account", "ops"})
	if err == nil || err.Error() != "The console is still checking its hostname history. Try again in a minute." {
		t.Fatalf("err = %v", err)
	}
}

func TestUsageRefusesBadMonth(t *testing.T) {
	f := newUsageFake(t, 200, []byte(usageJanBody))
	captureStdout(t)
	for _, m := range []string{"2027-1", "2027-13", "january", "2027-01-01"} {
		if err := runUsage([]string{"--app", "a", "--account", "ops", "--month", m}); err == nil {
			t.Fatalf("--month %q was accepted", m)
		}
	}
	if n := f.hits.Load(); n != 0 {
		t.Fatalf("%d requests went out for a bad month", n)
	}
}

func TestUsageErrorsReturn(t *testing.T) {
	captureStdout(t)
	t.Run("no app", func(t *testing.T) {
		newUsageFake(t, 200, nil)
		var ee *exitError
		if err := runUsage([]string{"--account", "ops"}); !errors.As(err, &ee) {
			t.Fatalf("err = %v, want an exit code", err)
		}
	})
	t.Run("unknown flag", func(t *testing.T) {
		newUsageFake(t, 200, nil)
		if err := runUsage([]string{"--app", "a", "--nope"}); err == nil {
			t.Fatal("an unknown flag was accepted")
		}
	})
	t.Run("no session", func(t *testing.T) {
		clearDeploymentEnv(t)
		useTempCredentials(t)
		t.Setenv("CARLOS_DEPLOYMENT_DIR", t.TempDir())
		if err := runUsage([]string{"--app", "a", "--account", "ops"}); err == nil {
			t.Fatal("direct mode was accepted")
		}
	})
	t.Run("default account fails", func(t *testing.T) {
		f := newUsageFake(t, 500, []byte(`{"error":"memberships are down"}`))
		err := runUsage([]string{"--app", "a"})
		if err == nil {
			t.Fatal("a failed default account was accepted")
		}
		if f.hits.Load() == 0 {
			t.Fatal("the console was never asked for the account")
		}
	})
}

// bigUsageBody is a valid answer with n instances on 253-character hosts.
func bigUsageBody(n int) []byte {
	var b bytes.Buffer
	b.WriteString(`{"app":"a","month":"2027-01","from":"2027-01-01T00:00:00Z","to":"2027-02-01T00:00:00Z","instances":[`)
	suffix := strings.Repeat("x", 253-len("h00000.")-len(".io")) + ".io"
	for i := range n {
		if i > 0 {
			b.WriteString(",")
		}
		fmt.Fprintf(&b, `{"host":"h%05d.%s","bytes_out":%d,"requests":%d}`, i, suffix, i+1, i+1)
	}
	b.WriteString(`],"unattributed":{"bytes_out":0,"requests":0},"total":{"bytes_out":1,"requests":1},"read_at":"2027-01-14T13:05:30Z"}` + "\n")
	return b.Bytes()
}

func TestUsageLargeAnswer(t *testing.T) {
	big := bigUsageBody(10000)
	if len(big) <= 1<<20 {
		t.Fatalf("fixture is %d bytes, want over 1 MiB", len(big))
	}
	newUsageFake(t, 200, big)
	usageNow(t, "2027-01-14T13:06:00Z")
	buf := captureStdout(t)
	if err := runUsage([]string{"--app", "a", "--account", "ops", "--json"}); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(buf.Bytes(), big) {
		t.Fatalf("--json printed %d bytes, want the %d received", buf.Len(), len(big))
	}
	buf.Reset()
	if err := runUsage([]string{"--app", "a", "--account", "ops"}); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(buf.String(), "\n  10000 instances\n") {
		t.Fatalf("human output ends %q", buf.String()[buf.Len()-40:])
	}
	if !strings.Contains(buf.String(), "h09999.") {
		t.Fatal("the last instance is missing from the human output")
	}
}

func TestUsageOverLimitIsAnError(t *testing.T) {
	huge := bigUsageBody(30000)
	if len(huge) <= usageResponseLimit {
		t.Fatalf("fixture is %d bytes, want over %d", len(huge), usageResponseLimit)
	}
	newUsageFake(t, 200, huge)
	buf := captureStdout(t)
	for _, extra := range [][]string{nil, {"--json"}} {
		buf.Reset()
		err := runUsage(append([]string{"--app", "a", "--account", "ops"}, extra...))
		if !errors.Is(err, errResponseTooLarge) {
			t.Fatalf("err = %v, want errResponseTooLarge", err)
		}
		if buf.Len() != 0 {
			t.Fatalf("printed %d bytes of an answer it could not read whole", buf.Len())
		}
	}
}

func TestGetJSONLimitOverflow(t *testing.T) {
	const n = 100
	for _, c := range []struct {
		size int
		ok   bool
	}{{n - 1, true}, {n, true}, {n + 1, false}} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write(bytes.Repeat([]byte("x"), c.size))
		}))
		sess := &apiSession{c: newConsoleClient(srv.URL, "tok"), console: srv.URL}
		status, body, err := sess.getJSONLimit(context.Background(), "/x", n)
		srv.Close()
		if c.ok {
			if err != nil || status != 200 || len(body) != c.size {
				t.Fatalf("%d bytes at limit %d: status %d, %d bytes, err %v", c.size, n, status, len(body), err)
			}
			continue
		}
		if !errors.Is(err, errResponseTooLarge) || body != nil {
			t.Fatalf("%d bytes at limit %d: %d bytes, err %v, want errResponseTooLarge", c.size, n, len(body), err)
		}
	}
}

func TestUsageCommas(t *testing.T) {
	for n, want := range map[int64]string{0: "0", 88: "88", 999: "999", 1000: "1,000", 1244531: "1,244,531", 1000000: "1,000,000"} {
		if got := commas(n); got != want {
			t.Errorf("commas(%d) = %q, want %q", n, got, want)
		}
	}
}

func TestUsageWidensForLongHosts(t *testing.T) {
	host := strings.Repeat("a", 40) + ".example.com"
	a := usageAnswer{App: "a", Month: "2027-01", From: "2027-01-01T00:00:00Z", To: "2027-02-01T00:00:00Z",
		Instances: []usageInstance{{Host: host, BytesOut: 5, Requests: 7}}, ReadAt: "2027-01-02T00:00:00Z"}
	var buf bytes.Buffer
	now, _ := time.Parse(time.RFC3339, "2027-01-02T00:00:00Z")
	if err := printUsage(&buf, a, now); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(buf.String(), "\n")
	if want := "  " + host + "  5B"; !strings.HasPrefix(lines[4], "  "+host+"  5B") {
		t.Fatalf("row = %q, want it to start with %q", lines[4], want)
	}
	if !strings.HasPrefix(lines[3], "  Instance"+strings.Repeat(" ", len(host)+2-len("Instance"))+"Sent") {
		t.Fatalf("header = %q does not widen with the host", lines[3])
	}
}
