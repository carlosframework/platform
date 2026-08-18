package console

// Visual-review helper, seapointish's pattern
// (internal/apptest/uidump_test.go): render the console's screens with
// fixture data to standalone HTML files so a person — or a headless
// browser — can look at them without a running console, a bucket, or an
// account.
//
//	UIDUMP_DIR=/tmp/ui go test ./internal/console/ -run TestUIDump
//	# then open /tmp/ui/index.html
//
// Runs only when UIDUMP_DIR is set; never part of the normal suite. It
// asserts nothing by design — the eye is the assertion. What CAN be
// asserted mechanically lives in logspane_ui_test.go instead.
//
// Every page here is self-contained: the CSS is inline in layout.html and
// the icons are in-code SVG, so a dumped file needs no server and no
// network. The dark palette is a prefers-color-scheme block, so one file
// shows both themes depending on the viewer's own setting.

import (
	"bytes"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/applog"
)

// uidumpPage is one screen to render: the file it lands in, the template,
// and the fixture behind it.
type uidumpPage struct {
	file string
	tmpl string
	page page
}

// uidumpBase is the page fields every screen needs: an account to name in
// the switcher, a nav root, and a signed-in address so the header renders
// its full furniture rather than the signed-out variant.
func uidumpBase(title, tab string) page {
	return page{
		Title: title, CSRF: "fixture-csrf", AppName: "taskmonger",
		ActiveTab: tab, ActiveNav: "apps",
		Account:  &Account{Name: "tom@keymail.dev", Sqid: "bdk"},
		Accounts: []Account{{Name: "tom@keymail.dev", Sqid: "bdk"}, {Name: "carloku", Sqid: "bab"}},
		Nav:      "/a/bdk", Address: "tom@keymail.dev",
	}
}

// uidumpPages is the screen list. Pages whose templates need a populated
// sub-view (AppView, EconomicsView, ConfirmView, SettingsView) are absent
// until there is a fixture for them — add one here rather than working
// around it; a screen nobody can dump is a screen nobody reviews.
func uidumpPages() []uidumpPage {
	logs := uidumpBase("Logs", "logs")
	logs.LogSince = "1h"
	logs.LogRows = uidumpLogRecords()

	logsEmpty := uidumpBase("Logs (nothing yet)", "logs")
	logsEmpty.LogSince = "15m"

	logsTruncated := uidumpBase("Logs (truncated window)", "logs")
	logsTruncated.LogSince = "24h"
	logsTruncated.LogRows = uidumpLogRecords()
	logsTruncated.LogTruncated = true

	logsErr := uidumpBase("Logs (unreadable)", "logs")
	logsErr.LogSince = "1h"
	logsErr.LogsErr = "The logs could not be read just now — try again in a moment."

	out := []uidumpPage{
		{"app-logs", "app_logs", logs},
		{"app-logs-empty", "app_logs", logsEmpty},
		{"app-logs-truncated", "app_logs", logsTruncated},
		{"app-logs-error", "app_logs", logsErr},
	}
	// The screens that render from the base fixture alone. Their own
	// content is thin without seeded data, but the page chrome — header,
	// switcher, tabs, footer — is exactly what ships, which is most of what
	// a layout review is looking at.
	for _, s := range []struct{ file, tmpl, title, tab string }{
		{"app-instances", "app_instances", "Running", "instances"},
		{"app-activity", "app_activity", "Activity", "activity"},
		{"apps", "apps", "Apps", ""},
		{"home", "home", "Home", ""},
		{"team", "team", "Team", ""},
		{"trash", "trash", "Trash", ""},
		{"fleet", "fleet", "Fleet", ""},
		{"flow", "flow", "Flow", ""},
		{"app-new", "app_new", "New app", ""},
		{"account-settings", "account_settings", "Account settings", ""},
		{"newaccount", "newaccount", "New account", ""},
		{"picker", "picker", "Choose an account", ""},
		{"message", "message", "Message", ""},
		{"check", "check", "Check your email", ""},
	} {
		out = append(out, uidumpPage{s.file, s.tmpl, uidumpBase(s.title, s.tab)})
	}
	return out
}

// uidumpLogRecords is a window shaped like a real one: two instances, both
// streams, app output that is itself logfmt, and the two toned levels.
func uidumpLogRecords() []applog.Record {
	ts := time.Date(2026, 8, 16, 13, 49, 38, 0, time.UTC)
	at := func(i int) time.Time { return ts.Add(time.Duration(i) * time.Second) }
	return []applog.Record{
		{TS: at(0), Stream: "platform", Host: "test1.bdk.oncarlos.com", Msg: "instance woke (version ee59628)"},
		{TS: at(0), Stream: "app", Host: "test1.bdk.oncarlos.com", Msg: `time=2026-08-16T13:49:38.848Z level=INFO msg="taskmonger: database ready" path=/data/test1.bdk.oncarlos.com.db`},
		{TS: at(0), Stream: "app", Host: "test1.bdk.oncarlos.com", Msg: `time=2026-08-16T13:49:38.849Z level=INFO msg="rastrillo: serving" addr=/run/carlos/test1.bdk.oncarlos.com.sock version=dev`},
		{TS: at(1), Stream: "app", Host: "test1.bdk.oncarlos.com", Msg: `time=2026-08-16T13:49:39.802Z level=INFO msg=request ref=4030a5b1 route="GET /" status=200 ms=0`},
		{TS: at(1), Stream: "app", Host: "test1.bdk.oncarlos.com", Msg: `time=2026-08-16T13:49:39.805Z level=INFO msg=request ref=0f1442ae route="GET /tasks" status=200 ms=12`},
		{TS: at(2), Stream: "app", Host: "api.bdk.oncarlos.com", Msg: `time=2026-08-16T13:49:40.114Z level=WARN msg="slow query" table=tasks ms=812`, Level: applog.LevelWarn},
		{TS: at(3), Stream: "app", Host: "api.bdk.oncarlos.com", Msg: `time=2026-08-16T13:49:41.006Z level=ERROR msg="write failed" err="disk full" path=/data/api.bdk.oncarlos.com.db`, Level: applog.LevelError, Fields: map[string]string{"status": "500", "attempt": "3"}},
		{TS: at(4), Stream: "platform", Host: "api.bdk.oncarlos.com", Msg: "instance restarted after failure (version ee59628)"},
	}
}

func TestUIDump(t *testing.T) {
	dir := os.Getenv("UIDUMP_DIR")
	if dir == "" {
		t.Skip("UIDUMP_DIR not set")
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	pages := uidumpPages()
	var written []string
	for _, p := range pages {
		var buf bytes.Buffer
		if err := templates.ExecuteTemplate(&buf, p.tmpl, p.page); err != nil {
			t.Errorf("render %s (%s): %v", p.file, p.tmpl, err)
			continue
		}
		path := filepath.Join(dir, p.file+".html")
		if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		written = append(written, p.file)
	}
	sort.Strings(written)

	// An index, so reviewing is one open rather than fifteen.
	var idx bytes.Buffer
	idx.WriteString(`<!doctype html><meta charset="utf-8"><title>CARLOS console — UI dump</title>` +
		`<style>body{font:400 1rem/1.6 system-ui;max-width:40rem;margin:3rem auto;padding:0 1.25rem}` +
		`li{padding:.15rem 0}code{background:#eee;padding:.1em .35em;border-radius:.25rem}</style>` +
		"<h1>CARLOS console — UI dump</h1>" +
		"<p>Fixture renders of the console's screens, straight from the shipped templates. " +
		"Each file is self-contained: inline CSS, in-code SVG icons, no network. " +
		"The dark palette is a <code>prefers-color-scheme</code> block, so switch your OS theme " +
		"to review dark — there is no toggle in the page.</p><ul>")
	for _, f := range written {
		fmt.Fprintf(&idx, `<li><a href="%s.html">%s</a></li>`, html.EscapeString(f), html.EscapeString(f))
	}
	idx.WriteString("</ul>")
	if err := os.WriteFile(filepath.Join(dir, "index.html"), idx.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %d screens to %s — open %s", len(written), dir, filepath.Join(dir, "index.html"))
}
