package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/backupswords"
)

// backupsTestNow is the clock every printBackups case reads.
var backupsTestNow = time.Date(2026, 11, 11, 15, 0, 0, 0, time.UTC)

const backupsTestHost = "shop-1.shop.example.com"

// The pull commands the page shows for backupsTestHost at backupsTestNow
// with history from 4 Nov: --at is a day before now, on the hour.
const (
	backupsTestPullLatest = "carlos db pull --app shop --instance shop-1.shop.example.com --out shop-1.db"
	backupsTestPullAt     = "carlos db pull --app shop --instance shop-1.shop.example.com --at 2026-11-10T15:00:00Z --out shop-1-20261110T1500Z.db"
)

func backupsTestView(t *testing.T, body string) backupsJSON {
	t.Helper()
	var v backupsJSON
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// backupsTestCopied is a replicated door answer with the copy read, and
// lastTest spliced in as its last_test ("" for none).
func backupsTestCopied(lastTest string) string {
	body := `{"class":"replicated","copied_to":{"transaction":42,"written_at":"2026-11-11T14:02:31Z"},"history_from":"2026-11-04T09:12:00Z","files":"not_copied"`
	if lastTest != "" {
		body += `,"last_test":` + lastTest
	}
	return body + "}"
}

// A replicated instance prints the page's facts as label/value lines, the
// labels aligned, then the two db pull commands under their intros. The
// Restore test row is the last accepted test (backups.cli.test.row), with
// "We've been alerted." on the same row when a failure reaches an
// operator (backups.cli.test.row.alerted), and slice 1's "not shown yet"
// with none.
func TestInstancesBackupsPrintsLines(t *testing.T) {
	cases := []struct{ name, lastTest, row string }{
		{"no test", "", "Restore test        not shown yet\n"},
		{"passed today",
			`{"result":"passed","at":"2026-11-11T03:12:09Z","copy_written_at":"2026-11-11T02:58:00Z"}`,
			"Restore test        Passed, today at 03:12 UTC\n"},
		{"failed and alerted",
			`{"result":"failed","at":"2026-11-10T03:12:00Z","copy_written_at":"2026-11-10T02:58:00Z","operators_alerted":true}`,
			"Restore test        Failed, Tue 10 Nov at 03:12 UTC. We've been alerted.\n"},
		{"failed, no alert reaches an operator",
			`{"result":"failed","at":"2026-11-10T03:12:00Z"}`,
			"Restore test        Failed, Tue 10 Nov at 03:12 UTC\n"},
		{"passed last year",
			`{"result":"passed","at":"2025-12-31T23:40:00Z"}`,
			"Restore test        Passed, Wed 31 Dec 2025 at 23:40 UTC\n"},
		{"a result this binary doesn't know", `{"result":"skipped","at":"2026-11-11T03:12:00Z"}`,
			"Restore test        not shown yet\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v := backupsTestView(t, backupsTestCopied(c.lastTest))
			var out bytes.Buffer
			printBackups(&out, "shop", backupsTestHost, v, backupsTestNow)
			want := "Backups for shop-1.shop.example.com\n" +
				"Last change saved   14:02 UTC today\n" +
				"Go back as far as   4 Nov (about 7 days of history)\n" +
				c.row +
				"Database            Copied\n" +
				"Files on disk       Not copied\n" +
				"\n" +
				"The latest copy:\n" +
				"  " + backupsTestPullLatest + "\n" +
				"\n" +
				"As it was at a given time:\n" +
				"  " + backupsTestPullAt + "\n"
			if out.String() != want {
				t.Fatalf("got:\n%s\nwant:\n%s", out.String(), want)
			}
		})
	}
}

// When the copy's position can't be shown but there is an accepted test,
// the Restore test row prints alone, above Database and Files on disk, as
// the page shows its tile alone: a failure is never hidden because the
// copy couldn't be read.
func TestInstancesBackupsTestRowAlone(t *testing.T) {
	cases := []struct{ name, body, want string }{
		{"other region, failed and alerted",
			`{"class":"not_shown","reason":"other_region","region":"London","files":"not_copied","last_test":{"result":"failed","at":"2026-11-11T03:12:00Z","operators_alerted":true}}`,
			"Backups for shop-1.shop.example.com\n" +
				"Restore test        Failed, today at 03:12 UTC. We've been alerted.\n" +
				"Database            Not shown here\n" +
				"Files on disk       Not copied\n" +
				"\n" +
				"Copies in London aren't shown here yet. Use the command line below to get one.\n" +
				"\n" +
				"The latest copy:\n" +
				"  " + backupsTestPullLatest + "\n" +
				"\n" +
				"As it was at a given time:\n" +
				"  carlos db pull --app shop --instance shop-1.shop.example.com --at 2026-11-10T15:00:00Z --out shop-1-20261110T1500Z.db\n"},
		{"unavailable, passed",
			`{"class":"not_shown","reason":"unavailable","files":"not_copied","last_test":{"result":"passed","at":"2026-11-09T03:12:00Z"}}`,
			"Backups for shop-1.shop.example.com\n" +
				"Restore test        Passed, Mon 9 Nov at 03:12 UTC\n" +
				"Database            Can't read now\n" +
				"Files on disk       Not copied\n"},
		{"unavailable, no test",
			`{"class":"not_shown","reason":"unavailable","files":"not_copied"}`,
			"Backups for shop-1.shop.example.com\n" +
				"Database            Can't read now\n" +
				"Files on disk       Not copied\n"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var out bytes.Buffer
			printBackups(&out, "shop", backupsTestHost, backupsTestView(t, c.body), backupsTestNow)
			if out.String() != c.want {
				t.Fatalf("got:\n%s\nwant:\n%s", out.String(), c.want)
			}
			lower := strings.ToLower(out.String())
			for _, banned := range []string{"backed up", "up to date", "current", "✓", "✔", "—"} {
				if strings.Contains(lower, banned) {
					t.Errorf("output says %q:\n%s", banned, out.String())
				}
			}
		})
	}
}

// Every class and reason the door answers prints the page's chips and its
// one reason line, tiles only for a read copy, and the commands only where
// db pull can serve the instance. No state says "backed up", "up to date",
// "current", or wears a tick or a dash.
func TestInstancesBackupsPrintsEachClass(t *testing.T) {
	cases := []struct {
		name, body string
		db, files  string
		why        string
		tiles      bool
		pull       bool
		lines      []string
	}{
		{name: "replicated, history unknown, born HA",
			body: `{"class":"replicated","copied_to":{"transaction":42,"written_at":"2026-11-09T08:30:00Z"},"files":"not_shown"}`,
			db:   backupswords.ChipCopied, files: backupswords.ChipNotShown, tiles: true, pull: true,
			lines: []string{"Last change saved   08:30 UTC Mon 9 Nov", "Go back as far as"}},
		{name: "last year",
			body: `{"class":"replicated","copied_to":{"transaction":42,"written_at":"2025-12-31T23:00:00Z"},"history_from":"2025-12-30T10:00:00Z","files":"not_copied"}`,
			db:   backupswords.ChipCopied, files: backupswords.ChipNotCopied, tiles: true, pull: true,
			lines: []string{"Last change saved   23:00 UTC Wed 31 Dec 2025", "Go back as far as   30 Dec 2025 (about 7 days of history)"}},
		{name: "never sleeps", body: `{"class":"no_copy","reason":"no_sleep","files":"not_copied"}`,
			db: backupswords.ChipNotCopied, files: backupswords.ChipNotCopied, why: backupswords.WhyNoSleep},
		{name: "own address", body: `{"class":"no_copy","reason":"own_address","files":"not_copied"}`,
			db: backupswords.ChipNotCopied, files: backupswords.ChipNotCopied, why: backupswords.WhyOwnAddress},
		{name: "not an instance", body: `{"class":"no_copy","reason":"not_instance","files":"not_copied"}`,
			db: backupswords.ChipNotCopied, files: backupswords.ChipNotCopied, why: "shop-1.shop.example.com is a redirect or site, with no database."},
		{name: "demo", body: `{"class":"no_copy","reason":"demo","files":"not_copied"}`,
			db: backupswords.ChipNotCopied, files: backupswords.ChipNotCopied, why: backupswords.WhyDemo},
		{name: "pooled", body: `{"class":"not_shown","reason":"pooled","files":"not_copied"}`,
			db: backupswords.ChipNotShown, files: backupswords.ChipNotCopied, why: backupswords.WhyPooled},
		{name: "fleet", body: `{"class":"not_shown","reason":"fleet","files":"not_shown"}`,
			db: backupswords.ChipNotShown, files: backupswords.ChipNotShown, why: backupswords.WhyFleet},
		{name: "other region", body: `{"class":"not_shown","reason":"other_region","region":"London","files":"not_copied"}`,
			db: backupswords.ChipNotShown, files: backupswords.ChipNotCopied, pull: true,
			why: "Copies in London aren't shown here yet. Use the command line below to get one."},
		{name: "nothing yet", body: `{"class":"not_shown","reason":"nothing_replicated","files":"not_copied"}`,
			db: backupswords.ChipNothingYet, files: backupswords.ChipNotCopied, why: backupswords.WhyNothingYet},
		{name: "too large", body: `{"class":"not_shown","reason":"too_large_to_plan","files":"not_copied"}`,
			db: backupswords.ChipUnavailable, files: backupswords.ChipNotCopied, pull: true},
		{name: "unavailable", body: `{"class":"not_shown","reason":"unavailable","files":"not_copied"}`,
			db: backupswords.ChipUnavailable, files: backupswords.ChipNotCopied},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var out bytes.Buffer
			printBackups(&out, "shop", backupsTestHost, backupsTestView(t, c.body), backupsTestNow)
			got := out.String()
			lines := strings.Split(got, "\n")
			if lines[0] != "Backups for "+backupsTestHost {
				t.Errorf("heading = %q", lines[0])
			}
			for _, want := range append([]string{
				"Database            " + c.db,
				"Files on disk       " + c.files,
			}, c.lines...) {
				if !containsLine(lines, want) {
					t.Errorf("no line %q in:\n%s", want, got)
				}
			}
			for _, label := range []string{backupswords.SavedLabel, backupswords.HistoryLabel, backupswords.TestLabel} {
				if strings.Contains(got, label) != c.tiles {
					t.Errorf("%q shown = %v, want %v:\n%s", label, !c.tiles, c.tiles, got)
				}
			}
			if c.why != "" && !containsLine(lines, c.why) {
				t.Errorf("no reason line %q in:\n%s", c.why, got)
			}
			if c.why == "" {
				for _, w := range backupsWhyLines() {
					// The text after the placeholders, which every
					// filled-in line ends with.
					tail := w[strings.LastIndex(w, "}")+1:]
					if strings.Contains(got, tail) {
						t.Errorf("a reason line where the page shows none:\n%s", got)
					}
				}
			}
			for _, intro := range []string{backupswords.CLILatest, backupswords.CLIAt} {
				if containsLine(lines, intro) != c.pull {
					t.Errorf("%q shown = %v, want %v:\n%s", intro, !c.pull, c.pull, got)
				}
			}
			if strings.Contains(got, "carlos db pull") != c.pull {
				t.Errorf("db pull shown = %v, want %v:\n%s", !c.pull, c.pull, got)
			}
			lower := strings.ToLower(got)
			for _, banned := range []string{"backed up", "up to date", "current", "✓", "✔", "—"} {
				if strings.Contains(lower, banned) {
					t.Errorf("output says %q:\n%s", banned, got)
				}
			}
		})
	}
}

func backupsWhyLines() []string {
	return []string{backupswords.WhyNoSleep, backupswords.WhyOwnAddress, backupswords.WhyNotInstance,
		backupswords.WhyDemo, backupswords.WhyPooled, backupswords.WhyFleet, backupswords.WhyOtherRegion,
		backupswords.WhyNothingYet}
}

func containsLine(lines []string, want string) bool {
	for _, l := range lines {
		if l == want {
			return true
		}
	}
	return false
}

// backupsConsole is a fake console: the instance list answers list, the
// backups door answers status and body, and every path asked is kept.
func backupsConsole(t *testing.T, list string, status int, body string) (*httptest.Server, *[]string) {
	t.Helper()
	var paths []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.RequestURI())
		if r.Method != http.MethodGet {
			t.Errorf("method %s", r.Method)
		}
		if r.Header.Get("Authorization") == "" {
			t.Error("no bearer token")
		}
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/instances") {
			w.Write([]byte(list))
			return
		}
		w.WriteHeader(status)
		w.Write([]byte(body))
	}))
	t.Cleanup(ts.Close)
	return ts, &paths
}

// backupsServiceEnv signs the in-process CLI in with a service token
// against ts, as CI would, with no store env to put it in direct mode.
func backupsServiceEnv(t *testing.T, ts *httptest.Server) []string {
	t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "")
	t.Setenv("CARLOS_DEPLOYMENT_DIR", "")
	t.Setenv("CARLOS_SERVICE_TOKEN", "svc-secret")
	t.Setenv("CARLOS_CONSOLE", "")
	return []string{"--console", ts.URL, "--account", "bab", "--app", "shop"}
}

const backupsTestBody = `{"class":"replicated","copied_to":{"transaction":42,"written_at":"2026-11-11T14:02:31Z"},"history_from":"2026-11-04T09:12:00Z","files":"not_copied"}`

// The verb asks the door's exact path for the named instance, and nothing
// else.
func TestInstancesBackupsRequestPath(t *testing.T) {
	ts, paths := backupsConsole(t, `{"instances":[]}`, http.StatusOK, backupsTestBody)
	args := append(backupsServiceEnv(t, ts), "--instance", backupsTestHost)
	var out, errb bytes.Buffer
	if code := instancesBackups(context.Background(), args, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	want := "/api/cli/apps/bab/shop/instances/shop-1.shop.example.com/backups"
	if len(*paths) != 1 || (*paths)[0] != want {
		t.Fatalf("paths = %v, want [%s]", *paths, want)
	}
	if !strings.HasPrefix(out.String(), "Backups for "+backupsTestHost+"\n") {
		t.Fatalf("output:\n%s", out.String())
	}
}

// --json prints the door's body as it came, plus a newline.
func TestInstancesBackupsJSON(t *testing.T) {
	ts, _ := backupsConsole(t, `{"instances":[]}`, http.StatusOK, backupsTestBody)
	args := append(backupsServiceEnv(t, ts), "--instance", backupsTestHost, "--json")
	var out, errb bytes.Buffer
	if code := instancesBackups(context.Background(), args, &out, &errb); code != 0 {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	if out.String() != backupsTestBody+"\n" {
		t.Fatalf("--json = %q, want the body and a newline", out.String())
	}
}

// A refusal from the door, the shared 429 included, prints the standard
// apiErrorFromBody message and exits 1 with nothing on stdout.
func TestInstancesBackupsRefusal(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   string
	}{
		{http.StatusTooManyRequests, `{"error":"too many requests, retry in a minute"}`, "too many requests, retry in a minute"},
		{http.StatusNotFound, "404 page not found\n", errMembershipNotFound.Error()},
		{http.StatusBadGateway, `{"error":"could not read the instance"}`, "could not read the instance"},
	}
	for _, c := range cases {
		ts, _ := backupsConsole(t, `{"instances":[]}`, c.status, c.body)
		args := append(backupsServiceEnv(t, ts), "--instance", backupsTestHost)
		var out, errb bytes.Buffer
		if code := instancesBackups(context.Background(), args, &out, &errb); code != 1 {
			t.Fatalf("%d: exit %d, want 1", c.status, code)
		}
		if out.Len() != 0 {
			t.Errorf("%d: stdout %q", c.status, out.String())
		}
		want := "carlos instances backups: " + apiErrorFromBody(c.status, []byte(c.body)).Error() + "\n"
		if errb.String() != want || !strings.Contains(want, c.want) {
			t.Errorf("%d: stderr %q, want %q", c.status, errb.String(), want)
		}
	}
}

// With no --instance, an app with one instance uses it; one with several
// refuses, naming them, before asking the door anything.
func TestInstancesBackupsPicksOnlyInstance(t *testing.T) {
	ts, paths := backupsConsole(t, `{"instances":[{"host":"shop-1.shop.example.com"}]}`, http.StatusOK, backupsTestBody)
	var out, errb bytes.Buffer
	if code := backupsShow(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop", "", false, &out, &errb); code != 0 {
		t.Fatalf("one instance: exit %d: %s", code, errb.String())
	}
	if last := (*paths)[len(*paths)-1]; last != "/api/cli/apps/bab/shop/instances/shop-1.shop.example.com/backups" {
		t.Fatalf("one instance asked %v", *paths)
	}

	ts, paths = backupsConsole(t, `{"instances":[{"host":"b.shop.example.com"},{"host":"a.shop.example.com"}]}`, http.StatusOK, backupsTestBody)
	out.Reset()
	errb.Reset()
	if code := backupsShow(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "shop", "", false, &out, &errb); code != 1 {
		t.Fatalf("two instances: exit %d, want 1", code)
	}
	if !strings.Contains(errb.String(), "--instance") || !strings.Contains(errb.String(), "a.shop.example.com, b.shop.example.com") {
		t.Fatalf("two instances: %q, want a refusal naming both", errb.String())
	}
	for _, p := range *paths {
		if strings.HasSuffix(p, "/backups") {
			t.Fatalf("asked the door with no instance chosen: %v", *paths)
		}
	}
}

// Flags it can't read are the person's to fix: usage on stderr, exit 2,
// and no request.
func TestInstancesBackupsBadArgs(t *testing.T) {
	for _, args := range [][]string{{"--nope"}, {"extra"}} {
		var out, errb bytes.Buffer
		if code := instancesBackups(context.Background(), args, &out, &errb); code != 2 {
			t.Errorf("%v: exit %d, want 2", args, code)
		}
		if !strings.Contains(errb.String(), "usage: carlos instances backups") {
			t.Errorf("%v: no usage in %q", args, errb.String())
		}
	}
}

// --instance's help is db pull's, byte for byte: no new copy.
func TestInstancesBackupsInstanceFlagIsDBPulls(t *testing.T) {
	db := flag.NewFlagSet("db pull", flag.ContinueOnError)
	dbFlags(db, "pull")
	want := db.Lookup("instance").Usage
	var out, errb bytes.Buffer
	if code := instancesBackups(context.Background(), []string{"-h"}, &out, &errb); code != 0 {
		t.Fatalf("-h: exit %d", code)
	}
	if !strings.Contains(errb.String(), "--instance <string>") || !strings.Contains(errb.String(), want) {
		t.Fatalf("--instance help is not db pull's %q:\n%s", want, errb.String())
	}
}
