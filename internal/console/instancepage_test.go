package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/dbverify"
	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/regionlabel"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

func TestInstanceGroupingPaginatesWithoutLoss(t *testing.T) {
	rows := []InstanceRow{
		{Host: "a.example.com", Channel: "stable", HealthWord: "Running"},
		{Host: "b.example.com", Channel: "edge", HealthWord: "Asleep"},
		{Host: "c.example.com", Channel: "stable", HealthWord: "Running"},
		{Host: "d.example.com", Channel: "edge", HealthWord: "Running"},
	}
	q := instanceQuery{Group: true}
	var got []string
	for i := 0; i < 4; i++ {
		p := pageInstanceRows(rows, q, 1)
		for _, r := range p.Rows {
			got = append(got, r.Host)
		}
		if p.NextCursor == "" {
			break
		}
		q.Cursor = p.NextCursor
		u, err := url.Parse(p.NextURL)
		if err != nil {
			t.Fatal(err)
		}
		if u.Query().Get("group") != "channel" {
			t.Fatal(p.NextURL)
		}
	}
	want := []string{"b.example.com", "d.example.com", "a.example.com", "c.example.com"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v want %v", got, want)
	}
	p := pageInstanceRows(rows, instanceQuery{Cursor: q.Cursor}, 50)
	if len(p.Rows) != 4 {
		t.Fatal("changing grouping must reset a cursor from the other order")
	}
}

func TestInstanceRowsExcludePlatformAliases(t *testing.T) {
	routes := []RouteView{
		{Host: "app.example", Account: "ours", Kind: "instance"},
		{Host: "static.example", Account: "ours", Kind: "static"},
		{Host: "alias.example", Account: "ours", Kind: "static", Platform: true},
		{Host: "foreign.example", Account: "theirs", Kind: "instance"},
	}
	owned := ownedInstanceRoutes(routes, "ours")
	if len(owned) != 2 || owned[0].Host != "app.example" || owned[1].Host != "static.example" {
		t.Fatalf("owned instance routes = %+v", owned)
	}
	rows := assembleInstanceRows(&AppView{Routes: routes}, &Account{Sqid: "ours"}, nil)
	if len(rows) != 2 || rows[0].Host != "app.example" || rows[1].Host != "static.example" {
		t.Fatalf("instance rows = %+v", rows)
	}
}

func TestInstanceChannelFilterAndLinks(t *testing.T) {
	rows := []InstanceRow{{Host: "a.example.com", Channel: "canary/a+b", HealthWord: "Running"}, {Host: "b.example.com", Channel: "edge", HealthWord: "Asleep"}}
	q := instanceQuery{Channel: "canary/a+b", Group: true}
	p := pageInstanceRows(rows, q, 50)
	if p.Total != 1 || p.Rows[0].Host != "a.example.com" {
		t.Fatalf("%+v", p)
	}
	for _, l := range p.Links {
		u, e := url.Parse(l.URL)
		if e != nil {
			t.Fatal(e)
		}
		if u.Query().Get("channel") != q.Channel || u.Query().Get("group") != "channel" {
			t.Fatal(l.URL)
		}
	}
	q.Channel = "missing"
	if p := pageInstanceRows(rows, q, 50); p.Total != 0 {
		t.Fatalf("unmatched channel widened: %+v", p)
	}
}

func TestInstanceGroupsKeepTargetSeparate(t *testing.T) {
	rows := []InstanceRow{{Host: "a.example.com", Channel: "edge", Version: "old"}, {Host: "b.example.com", Channel: "edge", Version: "new"}}
	groups := groupInstanceRows(rows[:1], []ChannelView{{Name: "edge", Version: "new"}}, rows)
	if len(groups) != 1 || groups[0].Total != 2 || groups[0].TargetVersion != "new" || groups[0].Rows[0].Version != "old" {
		t.Fatalf("%+v", groups)
	}
}

func TestInstanceGroupCountsRespectActiveFilters(t *testing.T) {
	rows := []InstanceRow{
		{Host: "a.example.com", Channel: "edge", HealthWord: "Running"},
		{Host: "b.example.com", Channel: "edge", HealthWord: "Asleep"},
		{Host: "c.example.com", Channel: "stable", HealthWord: "Running"},
	}
	p := pageInstanceRows(rows, instanceQuery{Group: true, Channel: "edge", Health: "Running"}, 1)
	groups := groupInstanceRows(p.Rows, nil, p.Matching)
	if len(groups) != 1 || groups[0].Channel != "edge" || groups[0].Total != 1 || len(groups[0].Rows) != 1 {
		t.Fatalf("groups = %+v; page = %+v", groups, p)
	}
	if p.Counts["Running"] != 2 || p.Counts["Asleep"] != 1 {
		t.Fatalf("global health counts changed with filters: %+v", p.Counts)
	}
}

func TestOwnedInstanceRoutesDoesNotPassOtherAccountsToSelfReport(t *testing.T) {
	routes := []RouteView{{Host: "mine.example.com", Account: "bab"}, {Host: "theirs.example.com", Account: "bac"}}
	got := ownedInstanceRoutes(routes, "bab")
	if len(got) != 1 || got[0].Host != "mine.example.com" {
		t.Fatalf("%+v", got)
	}
}

func TestInstanceDetailOwnsRouteAndAliases(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	reg, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	if err := reg.Upsert(registry.Route{Host: "foreign.example.com", App: "kass", Account: "bac", Kind: "instance", Version: "foreign-version"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.UpsertAlias(registry.RouteAlias{Alias: "alias.example.com", Host: "kass.carlosapp.dev", Account: fx.sqid, App: "kass"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.UpsertAlias(registry.RouteAlias{Alias: "foreign-alias.example.com", Host: "kass.carlosapp.dev", Account: "bac", App: "kass"}); err != nil {
		t.Fatal(err)
	}
	status, _, body := get(t, c, fx.u("/apps/kass/instances/kass.carlosapp.dev?channel=stable&group=channel"))
	if status != http.StatusOK {
		t.Fatalf("%d: %s", status, body)
	}
	for _, want := range []string{"kass.carlosapp.dev", "alias.example.com", `/instances?channel=stable&amp;group=channel`, `href="https://kass.carlosapp.dev"`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, bad := range []string{"foreign-version", "foreign-alias.example.com", "stamp its unit"} {
		if strings.Contains(body, bad) {
			t.Errorf("leaked %q", bad)
		}
	}
	for _, host := range []string{"foreign.example.com", "otherapp.carlosapp.dev", "missing.example.com"} {
		status, _, body := get(t, c, fx.u("/apps/kass/instances/"+host))
		if status != http.StatusNotFound || body != "404 page not found\n" {
			t.Fatalf("%s = %d %q", host, status, body)
		}
	}
}

func TestInstanceDetailRejectsPlatformAlias(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	fx.addRoute(t, registry.Route{Host: "platform-alias.example.com", App: "kass", Account: fx.sqid, Kind: "static", Platform: true})

	status, _, body := get(t, c, fx.u("/apps/kass/instances/platform-alias.example.com"))
	if status != http.StatusNotFound || body != "404 page not found\n" {
		t.Fatalf("platform alias detail = %d %q", status, body)
	}
}

func TestInstanceListLinksToDetailAndKeepsHealthShort(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	status, _, body := get(t, c, fx.u("/apps/kass/instances?group=channel&channel=stable"))
	if status != http.StatusOK {
		t.Fatalf("%d %s", status, body)
	}
	if !strings.Contains(body, `/instances/kass.carlosapp.dev?channel=stable&amp;group=channel`) {
		t.Fatal("missing filtered detail link")
	}
	if !strings.Contains(body, `href="https://kass.carlosapp.dev"`) {
		t.Fatal("missing separate external link")
	}
	if strings.Contains(body, "stamp its unit") {
		t.Fatal("health cell still carries infrastructure instructions")
	}
	if !strings.Contains(body, `class="instance-group"`) {
		t.Fatal("missing grouped table")
	}
}

func TestInstanceListKeepsUnknownSelectedChannelVisible(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	status, _, body := get(t, c, fx.u("/apps/kass/instances?channel=retired"))
	if status != http.StatusOK {
		t.Fatalf("%d %s", status, body)
	}
	if !strings.Contains(body, `<option value="retired" selected>retired</option>`) {
		t.Fatalf("selected unknown channel is invisible: %s", body)
	}
	if strings.Contains(body, `<option value="" selected>`) {
		t.Fatal("unknown channel made the selector appear unfiltered")
	}
}

func TestInstanceDetailRendersFlashBeforeNavigation(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	u, err := url.Parse(fx.u("/apps/kass/instances/kass.carlosapp.dev"))
	if err != nil {
		t.Fatal(err)
	}
	c.Jar.SetCookies(u, []*http.Cookie{{Name: flashCookie, Value: url.QueryEscape("err|flash marker"), Path: "/"}})
	status, _, body := get(t, c, u.String())
	if status != http.StatusOK {
		t.Fatalf("%d %s", status, body)
	}
	flash := strings.Index(body, `<p class="banner error">flash marker</p>`)
	nav := strings.Index(body, `<nav class="tabs"`)
	if flash < 0 || nav < 0 || flash > nav {
		t.Fatalf("flash=%d nav=%d", flash, nav)
	}
}

// TestInstanceDetailShowsLayoutWord pins R10: the instance page's Layout
// fact shows the WORD a box's report gives this host, never the reason —
// proven here with a foreign row, whose reason names paths a member has no
// business seeing.
func TestInstanceDetailShowsLayoutWord(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	seedLayoutBox(t, fx.rel, "box-a", time.Now(), &status.LayoutReport{
		Mode: "nested",
		Rows: map[string]status.RowLayout{
			"kass.carlosapp.dev": {Layout: "foreign", Reason: "db \"/secret/path\" is not the flat or nested default"},
		},
	})
	httpStatus, _, body := get(t, c, fx.u("/apps/kass/instances/kass.carlosapp.dev"))
	if httpStatus != http.StatusOK {
		t.Fatalf("%d: %s", httpStatus, body)
	}
	if !strings.Contains(body, "<dt>Layout</dt><dd>foreign</dd>") {
		t.Errorf("missing the layout fact showing the word: %s", body)
	}
	if strings.Contains(body, "/secret/path") {
		t.Errorf("the reason leaked onto the page: %s", body)
	}
}

// TestInstanceDetailShowsLayoutUnknownWithNoReport: a box that has never
// reported this host's layout (predates layout reporting, or has armed no
// pass) must not silently omit the fact — the approved fallback text says
// so, byte for byte.
func TestInstanceDetailShowsLayoutUnknownWithNoReport(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)
	httpStatus, _, body := get(t, c, fx.u("/apps/kass/instances/kass.carlosapp.dev"))
	if httpStatus != http.StatusOK {
		t.Fatalf("%d: %s", httpStatus, body)
	}
	if !strings.Contains(body, "<dt>Layout</dt><dd>not reported yet</dd>") {
		t.Errorf("missing the unknown-layout fallback: %s", body)
	}
}

// The nil-Releases shape is not separately tested here: appPage's own
// Assemble already dereferences cfg.Releases (assembleChannels, view.go)
// before handleAppInstance's layout read ever runs, so the whole instance
// page panics on that configuration regardless of this feature — a
// pre-existing gap in Assemble (R10: "do not touch"), not one this task
// introduces. The `s.cfg.Releases != nil` guard above is still correct
// defensive code for the day Assemble stops assuming a bucket.

// backupsPageFixture is a console whose replica reader serves the fakes in
// replicas by prefix (instances/<host>) and fails for every other host,
// signed in as the owner of kass.
func backupsPageFixture(t *testing.T, replicas map[string]replicaReader) (*consoleFixture, *http.Client) {
	t.Helper()
	return backupsPageFixtureWith(t, consoleFixtureOptions{}, replicas)
}

// backupsPageFixtureWith is backupsPageFixture on newConsoleFixtureWith(o).
func backupsPageFixtureWith(t *testing.T, o consoleFixtureOptions, replicas map[string]replicaReader) (*consoleFixture, *http.Client) {
	t.Helper()
	fx := newConsoleFixtureWith(t, o)
	c := signInPaul(t, fx)
	fx.srv.cfg.HibernateBucket = "data-test"
	fx.srv.cfg.HibernatePrefix = "instances"
	fx.srv.dbReplica = rootReplica(func(_ context.Context, prefix string) (replicaReader, error) {
		if rd, ok := replicas[prefix]; ok {
			return rd, nil
		}
		return nil, errors.New("no such replica")
	})
	return fx, c
}

// putBackupsHost writes kass's instance record for rec.Host (hibernating
// unless rec says otherwise) and the registry route the page lists.
func putBackupsHost(t *testing.T, fx *consoleFixture, rec provision.Record) {
	t.Helper()
	rec.App, rec.Account = "kass", fx.sqid
	if rec.Hibernate == nil {
		yes := true
		rec.Hibernate = &yes
	}
	body, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fx.rel.Put(context.Background(), provision.RecordKey(rec.Account, rec.App, rec.Host), body, ""); err != nil {
		t.Fatal(err)
	}
	kind := rec.Kind
	if kind == "" {
		kind = "instance"
	}
	fx.addRoute(t, registry.Route{Host: rec.Host, App: "kass", Account: fx.sqid, Kind: kind})
}

// spanReplica is a replica of two level-0 files: the first transaction
// written at from, the second at to. Its history starts just after from.
type spanReplica struct{ from, to time.Time }

func (r spanReplica) LTXFiles(_ context.Context, level int, _ ltx.TXID, _ bool) (ltx.FileIterator, error) {
	if level != 0 {
		return ltx.NewFileInfoSliceIterator(nil), nil
	}
	return ltx.NewFileInfoSliceIterator([]*ltx.FileInfo{
		{Level: 0, MinTXID: 1, MaxTXID: 1, Size: 100, CreatedAt: r.from},
		{Level: 0, MinTXID: 2, MaxTXID: 2, Size: 100, CreatedAt: r.to},
	}), nil
}

func (r spanReplica) OpenLTXFile(_ context.Context, _ int, minTXID, maxTXID ltx.TXID, offset, size int64) (io.ReadCloser, error) {
	at := r.from
	if maxTXID == 2 {
		at = r.to
	}
	h := ltx.Header{Version: ltx.Version, Flags: ltx.HeaderFlagNoChecksum, PageSize: 4096, Commit: 2, MinTXID: minTXID, MaxTXID: maxTXID, Timestamp: at.UnixMilli()}
	b, err := h.MarshalBinary()
	if err != nil {
		return nil, err
	}
	end := offset + size
	if size <= 0 || end > int64(len(b)) {
		end = int64(len(b))
	}
	return io.NopCloser(bytes.NewReader(b[offset:end])), nil
}

// backupsFailReplica fails every listing with err.
type backupsFailReplica struct{ err error }

func (r backupsFailReplica) LTXFiles(context.Context, int, ltx.TXID, bool) (ltx.FileIterator, error) {
	return nil, r.err
}

func (r backupsFailReplica) OpenLTXFile(context.Context, int, ltx.TXID, ltx.TXID, int64, int64) (io.ReadCloser, error) {
	return nil, r.err
}

// backupsSectionOf is the page's Backups section, from its opening tag to
// the tag that closes it (the tiles are a section inside it); "" without
// one.
func backupsSectionOf(t *testing.T, body string) string {
	t.Helper()
	start := strings.Index(body, `<section class="backups">`)
	if start < 0 {
		return ""
	}
	depth, i := 0, start
	for {
		open := strings.Index(body[i:], "<section")
		end := strings.Index(body[i:], "</section>")
		if end < 0 {
			t.Fatalf("the backups section never closes: %s", body[start:])
		}
		if open >= 0 && open < end {
			depth++
			i += open + len("<section")
			continue
		}
		depth--
		i += end + len("</section>")
		if depth == 0 {
			return body[start:i]
		}
	}
}

// backupsPage is the Backups section of host's instance page.
func backupsPage(t *testing.T, fx *consoleFixture, c *http.Client, host string) string {
	t.Helper()
	status, _, body := get(t, c, fx.u("/apps/kass/instances/"+host))
	if status != http.StatusOK {
		t.Fatalf("%s = %d: %s", host, status, body)
	}
	return backupsSectionOf(t, body)
}

// pageText is s as html/template prints it in a text node.
func pageText(s string) string { return template.HTMLEscapeString(s) }

var backupsAtRE = regexp.MustCompile(`--at ([0-9TZ:-]+)`)

func TestInstancePageBackupsReplicated(t *testing.T) {
	now := time.Now()
	from, to := now.Add(-6*24*time.Hour), now.Add(-2*time.Minute)
	fx, c := backupsPageFixture(t, map[string]replicaReader{
		"instances/keep.carlosapp.dev": spanReplica{from: from, to: to},
		"instances/ha.carlosapp.dev":   spanReplica{from: from, to: to},
	})
	putBackupsHost(t, fx, provision.Record{Host: "keep.carlosapp.dev"})
	putBackupsHost(t, fx, provision.Record{Host: "ha.carlosapp.dev", HA: true})

	sec := backupsPage(t, fx, c, "keep.carlosapp.dev")
	if sec == "" {
		t.Fatal("no backups section")
	}
	v := fx.srv.backupsFor(t.Context(), provision.Record{Host: "keep.carlosapp.dev", Hibernate: backupsYes()})
	if v.CopiedTo == nil || v.HistoryFrom == nil {
		t.Fatalf("view = %+v, want a position and a history", v)
	}
	saved := v.CopiedTo.WrittenAt.UTC()
	historyDay := v.HistoryFrom.UTC().Format("2 Jan")
	if v.HistoryFrom.UTC().Year() != time.Now().UTC().Year() {
		historyDay = v.HistoryFrom.UTC().Format("2 Jan 2006")
	}
	for _, want := range []string{
		`<h2 id="backups-heading">Backups</h2>`,
		`<section class="tiles stat-tiles" aria-labelledby="backups-heading">`,
		"<h2>Last change saved</h2>",
		`<p class="tile-value"><time datetime="` + saved.Format(time.RFC3339) + `">` + saved.Format("15:04") + " UTC</time></p>",
		"<h2>Go back as far as</h2>",
		`<p class="tile-value"><time datetime="` + v.HistoryFrom.UTC().Format(time.RFC3339) + `">` + historyDay + "</time></p>",
		`<p class="tile-detail">about 7 days of history</p>`,
		"<h2>Restore test</h2>",
		`<p class="tile-detail">not shown yet</p>`,
		`<h3 class="small">What we keep</h3>`,
		`<tr><td>Database</td><td><span class="chip chip-env">Copied</span></td></tr>`,
		`<tr><td>Files on disk</td><td><span class="chip chip-stale">Not copied</span></td></tr>`,
		`<details class="reveal">`,
		"<summary>Use the command line</summary>",
		`<p class="small">The latest copy:</p>`,
		"<pre><code>carlos db pull --app kass --instance keep.carlosapp.dev --out keep.db</code></pre>",
		`<p class="small">As it was at a given time:</p>`,
	} {
		if !strings.Contains(sec, want) {
			t.Errorf("missing %q in %s", want, sec)
		}
	}
	m := backupsAtRE.FindStringSubmatch(sec)
	if m == nil {
		t.Fatalf("no --at example in %s", sec)
	}
	at, err := time.Parse(time.RFC3339, m[1])
	if err != nil {
		t.Fatal(err)
	}
	if at.Before(*v.HistoryFrom) || at.After(time.Now()) {
		t.Errorf("--at %s is outside the history %s .. now", at, v.HistoryFrom)
	}
	if !strings.Contains(sec, "--at "+m[1]+" --out keep-"+at.Format("20060102T1504Z")+".db</code></pre>") {
		t.Errorf("the --at command does not name its own file: %s", sec)
	}
	// No reason line: no row needs one. The two small lines label the
	// commands.
	if n := strings.Count(sec, `<p class="small">`); n != 2 {
		t.Errorf("%d small lines, want the two command labels: %s", n, sec)
	}

	ha := backupsPage(t, fx, c, "ha.carlosapp.dev")
	if !strings.Contains(ha, `<tr><td>Files on disk</td><td><span class="chip chip-env">Not shown here</span></td></tr>`) {
		t.Errorf("born HA: files row is not Not shown here: %s", ha)
	}
}

// TestBackupsSectionTimes pins the tiles' clock: UTC, the time and today
// for a change saved today, the weekday and date otherwise, and the year
// only when it isn't this one.
func TestBackupsSectionTimes(t *testing.T) {
	now := time.Date(2026, 11, 11, 15, 30, 0, 0, time.UTC)
	from := time.Date(2026, 11, 4, 9, 0, 1, 0, time.UTC)
	view := func(saved time.Time) backupsView {
		return backupsView{Class: backupReplicated, CopiedTo: &backupsPosition{Transaction: 9, WrittenAt: saved}, HistoryFrom: &from, Files: backupFilesNotCopied}
	}
	for _, c := range []struct {
		saved      time.Time
		time, day  string
		historyDay string
	}{
		{time.Date(2026, 11, 11, 14, 2, 0, 0, time.FixedZone("CET", 3600)), "13:02 UTC", "today", "4 Nov"},
		{time.Date(2026, 11, 10, 23, 59, 0, 0, time.UTC), "23:59 UTC", "Tue 10 Nov", "4 Nov"},
		{time.Date(2025, 12, 31, 8, 0, 0, 0, time.UTC), "08:00 UTC", "Wed 31 Dec 2025", "4 Nov"},
	} {
		s := backupsSectionFor(view(c.saved), "kass", "keep.carlosapp.dev", now)
		if s.SavedTime != c.time || s.SavedDay != c.day || s.HistoryDay != c.historyDay {
			t.Errorf("saved %s: tiles %q %q %q, want %q %q %q", c.saved, s.SavedTime, s.SavedDay, s.HistoryDay, c.time, c.day, c.historyDay)
		}
	}
	// A history shorter than a day: the example is inside it, not a day ago.
	short := time.Date(2026, 11, 11, 10, 0, 1, 0, time.UTC)
	s := backupsSectionFor(backupsView{Class: backupReplicated, CopiedTo: &backupsPosition{WrittenAt: now.Add(-time.Minute)}, HistoryFrom: &short}, "kass", "h.example.com", now)
	if !strings.Contains(s.PullAt, "--at 2026-11-11T10:01:00Z ") {
		t.Errorf("short history: %q", s.PullAt)
	}
	// No history known: a day ago, on the hour.
	s = backupsSectionFor(backupsView{Class: backupReplicated, CopiedTo: &backupsPosition{WrittenAt: now.Add(-time.Minute)}}, "kass", "h.example.com", now)
	if !strings.Contains(s.PullAt, "--at 2026-11-10T15:00:00Z ") || s.HistoryDay != "" {
		t.Errorf("unknown history: %q, history %q", s.PullAt, s.HistoryDay)
	}
}

// TestInstancePageBackupsKnownGaps: every instance the platform keeps no
// copy of, or doesn't show here, shows the same shape (the table, its
// chip and one reason line) and no tiles; only those db pull can serve
// show the command.
func TestInstancePageBackupsKnownGaps(t *testing.T) {
	no := false
	fx, c := backupsPageFixture(t, nil)
	fx.srv.dbReplica = rootReplica(func(_ context.Context, prefix string) (replicaReader, error) {
		switch prefix {
		case "instances/empty.carlosapp.dev":
			return emptyReplica{}, nil
		case "instances/large.carlosapp.dev":
			return backupsFailReplica{err: context.DeadlineExceeded}, nil
		}
		return backupsFailReplica{err: errors.New("listing failed")}, nil
	})
	for _, rec := range []provision.Record{
		{Host: "awake.carlosapp.dev", Hibernate: &no},
		{Host: "addr.carlosapp.dev", Addr: "127.0.0.1:9000"},
		{Host: "site.carlosapp.dev", Kind: "static"},
		{Host: "demo.carlosapp.dev", Demo: &demo.Descriptor{ID: "d1", Host: "demo.carlosapp.dev"}},
		{Host: "pool.carlosapp.dev", Pool: "shared"},
		{Host: "fleet.carlosapp.dev", Region: "fleet/acme"},
		{Host: "empty.carlosapp.dev"},
		{Host: "large.carlosapp.dev"},
		{Host: "broken.carlosapp.dev"},
	} {
		putBackupsHost(t, fx, rec)
	}
	for _, c2 := range []struct {
		host, chip, why string
		command         bool
	}{
		{"awake.carlosapp.dev", `<span class="chip chip-stale">Not copied</span>`, "This instance never sleeps, so we don't copy it yet.", false},
		{"addr.carlosapp.dev", `<span class="chip chip-stale">Not copied</span>`, "It runs outside the platform, so we can't copy it.", false},
		{"site.carlosapp.dev", `<span class="chip chip-stale">Not copied</span>`, "site.carlosapp.dev is a redirect or site, with no database.", false},
		{"demo.carlosapp.dev", `<span class="chip chip-stale">Not copied</span>`, "Demo data isn't kept.", false},
		{"pool.carlosapp.dev", `<span class="chip chip-env">Not shown here</span>`, "Copies of pooled instances aren't shown here yet.", false},
		{"fleet.carlosapp.dev", `<span class="chip chip-env">Not shown here</span>`, "Copies on your own servers aren't shown here yet.", false},
		{"empty.carlosapp.dev", `<span class="chip chip-env">Nothing yet</span>`, "Check back in a minute.", false},
		{"large.carlosapp.dev", `<span class="chip chip-env">Can&#39;t read now</span>`, "", true},
		{"broken.carlosapp.dev", `<span class="chip chip-env">Can&#39;t read now</span>`, "", false},
	} {
		t.Run(c2.host, func(t *testing.T) {
			sec := backupsPage(t, fx, c, c2.host)
			if sec == "" {
				t.Fatal("no backups section")
			}
			if want := `<tr><td>Database</td><td>` + c2.chip + `</td></tr>`; !strings.Contains(sec, want) {
				t.Errorf("missing %q in %s", want, sec)
			}
			if !strings.Contains(sec, `<tr><td>Files on disk</td><td><span class="chip chip-stale">Not copied</span></td></tr>`) {
				t.Errorf("files row: %s", sec)
			}
			if c2.why != "" && !strings.Contains(sec, `<p class="small">`+pageText(c2.why)+`</p>`) {
				t.Errorf("missing the reason %q in %s", c2.why, sec)
			}
			// One small line per command label, and one for the reason.
			lines := 0
			if c2.command {
				lines += 2
			}
			if c2.why != "" {
				lines++
			}
			if n := strings.Count(sec, `<p class="small">`); n != lines {
				t.Errorf("%d small lines, want %d: %s", n, lines, sec)
			}
			if strings.Contains(sec, "Last change saved") || strings.Contains(sec, "stat-tiles") {
				t.Errorf("tiles without a position: %s", sec)
			}
			if got := strings.Contains(sec, "carlos db pull"); got != c2.command {
				t.Errorf("command shown = %v, want %v: %s", got, c2.command, sec)
			}
		})
	}
}

// emptyReplica lists nothing at any level: nothing replicated yet.
type emptyReplica struct{}

func (emptyReplica) LTXFiles(context.Context, int, ltx.TXID, bool) (ltx.FileIterator, error) {
	return ltx.NewFileInfoSliceIterator(nil), nil
}

func (emptyReplica) OpenLTXFile(context.Context, int, ltx.TXID, ltx.TXID, int64, int64) (io.ReadCloser, error) {
	return nil, os.ErrNotExist
}

// TestInstancePageBackupsOtherRegion: an instance kept in another region
// says so, names the region, and still shows the command, since db pull
// forwards to that region.
func TestInstancePageBackupsOtherRegion(t *testing.T) {
	fx, c := backupsPageFixture(t, nil)
	putBackupsHost(t, fx, provision.Record{Host: "far.carlosapp.dev", Region: "uk"})
	far := regionlabel.ForCode("uk", fx.srv.regionHome(), fx.srv.regionNames()).Text
	if far == "" {
		t.Fatal("no label for uk")
	}
	sec := backupsPage(t, fx, c, "far.carlosapp.dev")
	for _, want := range []string{
		`<tr><td>Database</td><td><span class="chip chip-env">Not shown here</span></td></tr>`,
		`<p class="small">` + pageText("Copies in "+far+" aren't shown here yet. Use the command line below to get one.") + `</p>`,
		"<pre><code>carlos db pull --app kass --instance far.carlosapp.dev --out far.db</code></pre>",
		"--at ",
	} {
		if !strings.Contains(sec, want) {
			t.Errorf("missing %q in %s", want, sec)
		}
	}
	if strings.Contains(sec, "stat-tiles") {
		t.Errorf("tiles for another region's instance: %s", sec)
	}
}

// TestInstancePageBackupsNoForbiddenWords: across every class the section
// says none of the words that would overclaim the copy.
func TestInstancePageBackupsNoForbiddenWords(t *testing.T) {
	no := false
	now := time.Now()
	fx, c := backupsPageFixture(t, map[string]replicaReader{
		"instances/keep.carlosapp.dev":  spanReplica{from: now.Add(-24 * time.Hour), to: now.Add(-time.Minute)},
		"instances/empty.carlosapp.dev": emptyReplica{},
	})
	recs := []provision.Record{
		{Host: "keep.carlosapp.dev"},
		{Host: "ha.carlosapp.dev", HA: true},
		{Host: "awake.carlosapp.dev", Hibernate: &no},
		{Host: "addr.carlosapp.dev", Addr: "127.0.0.1:9000"},
		{Host: "site.carlosapp.dev", Kind: "static"},
		{Host: "demo.carlosapp.dev", Demo: &demo.Descriptor{ID: "d1", Host: "demo.carlosapp.dev"}},
		{Host: "pool.carlosapp.dev", Pool: "shared"},
		{Host: "fleet.carlosapp.dev", Region: "fleet/acme"},
		{Host: "far.carlosapp.dev", Region: "uk"},
		{Host: "empty.carlosapp.dev"},
		{Host: "broken.carlosapp.dev"},
	}
	for _, rec := range recs {
		putBackupsHost(t, fx, rec)
	}
	for _, rec := range recs {
		sec := strings.ToLower(backupsPage(t, fx, c, rec.Host))
		if sec == "" {
			t.Errorf("%s: no backups section", rec.Host)
			continue
		}
		for _, bad := range []string{"backed up", "up to date", "current", "✓", "&#10003;", "&#x2713;"} {
			if strings.Contains(sec, bad) {
				t.Errorf("%s: the section says %q: %s", rec.Host, bad, sec)
			}
		}
	}
}

// TestInstancePageBackupsWithoutRecord: a route with no instance record
// gets no section when it's an instance (nothing says what its copy is),
// and its line when it's a site.
func TestInstancePageBackupsWithoutRecord(t *testing.T) {
	fx, c := backupsPageFixture(t, nil)
	fx.addRoute(t, registry.Route{Host: "bare-site.carlosapp.dev", App: "kass", Account: fx.sqid, Kind: "static"})
	if sec := backupsPage(t, fx, c, "kass.carlosapp.dev"); sec != "" {
		t.Errorf("a section for an instance with no record: %s", sec)
	}
	sec := backupsPage(t, fx, c, "bare-site.carlosapp.dev")
	if want := `<p class="small">bare-site.carlosapp.dev is a redirect or site, with no database.</p>`; !strings.Contains(sec, want) {
		t.Errorf("missing %q in %q", want, sec)
	}
}

// backupsUnreadStore fails every read of one key, as a bucket that can't be
// reached right now does.
type backupsUnreadStore struct {
	release.Store
	key string
}

func (s backupsUnreadStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == s.key {
		return nil, "", errors.New("the bucket did not answer")
	}
	return s.Store.Get(ctx, key)
}

// TestInstancePageBackupsRecordUnread: when the instance's record can't be
// read, nothing is known about either row (born HA or not, copied or not),
// so both say "Can't read now", with no reason line, no tiles and no
// command. Distinct from a replica listing that fails, where the record
// was read and the files row is known.
func TestInstancePageBackupsRecordUnread(t *testing.T) {
	key := provision.RecordKey(release.OpsAccount, "kass", "unread.carlosapp.dev")
	fx, c := backupsPageFixtureWith(t, consoleFixtureOptions{WrapReleases: func(s release.Store) release.Store {
		return backupsUnreadStore{Store: s, key: key}
	}}, nil)
	putBackupsHost(t, fx, provision.Record{Host: "unread.carlosapp.dev", HA: true})
	sec := backupsPage(t, fx, c, "unread.carlosapp.dev")
	for _, want := range []string{
		`<tr><td>Database</td><td><span class="chip chip-env">Can&#39;t read now</span></td></tr>`,
		`<tr><td>Files on disk</td><td><span class="chip chip-env">Can&#39;t read now</span></td></tr>`,
	} {
		if !strings.Contains(sec, want) {
			t.Errorf("missing %q in %s", want, sec)
		}
	}
	for _, bad := range []string{`<p class="small">`, "stat-tiles", "carlos db pull", "Not copied", "Not shown here"} {
		if strings.Contains(sec, bad) {
			t.Errorf("the section says %q without the record: %s", bad, sec)
		}
	}
}

// TestInstancePageBackupsRestoreTest (member backups slice 2b, Task 4):
// the Restore test tile in each state of the approved layout. Passed today
// and on an earlier date; failed, with "We've been alerted." only once an
// alert would reach an operator, in the warning tone; no accepted test
// (slice 1's dash and "not shown yet"); and the tile alone, full width,
// when slice 1 hides the other two (another region, can't read now) and a
// test exists, while without a test there are still no tiles. No state
// says a forbidden word.
func TestInstancePageBackupsRestoreTest(t *testing.T) {
	now := time.Now().UTC()
	span := spanReplica{from: now.Add(-6 * 24 * time.Hour), to: now.Add(-2 * time.Minute)}
	fx, c := backupsPageFixture(t, map[string]replicaReader{
		"instances/pass.carlosapp.dev":  span,
		"instances/early.carlosapp.dev": span,
		"instances/fail.carlosapp.dev":  span,
		"instances/none.carlosapp.dev":  span,
	})
	fx.srv.sendFederated, fx.srv.consoleMail = nil, nil
	recs := map[string]provision.Record{}
	for _, rec := range []provision.Record{
		{Host: "pass.carlosapp.dev"},
		{Host: "early.carlosapp.dev"},
		{Host: "fail.carlosapp.dev"},
		{Host: "none.carlosapp.dev"},
		{Host: "far.carlosapp.dev", Region: "uk"},
		{Host: "broken.carlosapp.dev"},
		{Host: "brokenquiet.carlosapp.dev"},
	} {
		putBackupsHost(t, fx, rec)
		rec.App, rec.Account = "kass", fx.sqid
		recs[rec.Host] = rec
	}
	today := now.Add(-time.Minute).Truncate(time.Second)
	early := time.Date(now.Year(), now.Month(), now.Day(), 3, 12, 0, 0, time.UTC).Add(-3 * 24 * time.Hour)
	v := func(host, result string, at time.Time) dbverify.Verdict {
		return ltVerdict(t, fx, recs[host], result, at)
	}
	ltPublish(t, fx, "box-page-a",
		v("pass.carlosapp.dev", dbverify.ResultPassed, today),
		v("early.carlosapp.dev", dbverify.ResultPassed, early),
		v("fail.carlosapp.dev", dbverify.ResultFailed, today),
		v("far.carlosapp.dev", dbverify.ResultPassed, today),
		v("broken.carlosapp.dev", dbverify.ResultFailed, early))
	ltReader(t, fx)

	// when is the detail line as the page should print it, worked out here
	// rather than by backupswords.
	when := func(at time.Time) string {
		day := at.Format("Mon 2 Jan")
		if at.Year() != now.Year() {
			day = at.Format("Mon 2 Jan 2006")
		}
		if at.Year() == now.Year() && at.YearDay() == now.YearDay() {
			day = "today"
		}
		return `<p class="tile-detail"><time datetime="` + at.Format(time.RFC3339) + `">` + day + " at " + at.Format("15:04") + " UTC</time></p>"
	}
	const (
		label   = "<h2>Restore test</h2>"
		passed  = `<div class="tile"><h2>Restore test</h2><p class="tile-value">Passed</p>`
		failed  = `<div class="tile tile-warn"><h2>Restore test</h2><p class="tile-value">Failed</p>`
		alerted = `<p class="tile-detail">We&#39;ve been alerted.</p>`
		none    = `<div class="tile"><h2>Restore test</h2><p class="tile-value">—</p><p class="tile-detail">not shown yet</p></div>`
		tiles   = `<section class="tiles stat-tiles" aria-labelledby="backups-heading">`
	)
	type state struct {
		host           string
		want           []string
		alone, noTiles bool
		alerted        bool
	}
	check := func(t *testing.T, s state) {
		t.Helper()
		sec := backupsPage(t, fx, c, s.host)
		if sec == "" {
			t.Fatal("no backups section")
		}
		for _, w := range s.want {
			if !strings.Contains(sec, w) {
				t.Errorf("missing %q in %s", w, sec)
			}
		}
		if got := strings.Contains(sec, alerted); got != s.alerted {
			t.Errorf("alerted line shown = %v, want %v: %s", got, s.alerted, sec)
		}
		if n := strings.Count(sec, label); n != map[bool]int{true: 0, false: 1}[s.noTiles] {
			t.Errorf("%d Restore test tiles: %s", n, sec)
		}
		if got := strings.Contains(sec, "Last change saved"); got == (s.alone || s.noTiles) {
			t.Errorf("first tile shown = %v, alone %v, no tiles %v: %s", got, s.alone, s.noTiles, sec)
		}
		if s.noTiles && strings.Contains(sec, "stat-tiles") {
			t.Errorf("tiles without a position or a test: %s", sec)
		}
		low := strings.ToLower(sec)
		for _, bad := range []string{"backed up", "up to date", "current", "✓", "&#10003;", "&#x2713;"} {
			if strings.Contains(low, bad) {
				t.Errorf("the section says %q: %s", bad, sec)
			}
		}
	}
	for _, s := range []state{
		{host: "pass.carlosapp.dev", want: []string{tiles, passed + when(today) + "</div>"}},
		{host: "early.carlosapp.dev", want: []string{tiles, passed + when(early) + "</div>"}},
		{host: "fail.carlosapp.dev", want: []string{tiles, failed + when(today) + "</div>"}},
		{host: "none.carlosapp.dev", want: []string{tiles, none}},
		{host: "far.carlosapp.dev", alone: true, want: []string{tiles, passed + when(today) + "</div>",
			`<span class="chip chip-env">Not shown here</span>`}},
		{host: "broken.carlosapp.dev", alone: true, want: []string{tiles, failed + when(early) + "</div>",
			`<span class="chip chip-env">Can&#39;t read now</span>`}},
		{host: "brokenquiet.carlosapp.dev", noTiles: true, want: []string{`<span class="chip chip-env">Can&#39;t read now</span>`}},
	} {
		t.Run(s.host, func(t *testing.T) { check(t, s) })
	}

	// Once a failure's alert reaches an operator, its second line shows,
	// on the tile beside the others and on the tile alone.
	ltConfirmedEmail(t, fx.st)
	fx.srv.consoleMail = &fakeConsoleMail{ready: true}
	fx.srv.forgetVerifyAlertsReach()
	for _, s := range []state{
		{host: "fail.carlosapp.dev", alerted: true, want: []string{failed + when(today) + alerted + "</div>"}},
		{host: "broken.carlosapp.dev", alone: true, alerted: true, want: []string{failed + when(early) + alerted + "</div>"}},
		{host: "pass.carlosapp.dev", want: []string{passed + when(today) + "</div>"}},
	} {
		t.Run("alerted "+s.host, func(t *testing.T) { check(t, s) })
	}

	// Review Focus 1: the reader loaded, no record published yet. Every
	// tile says slice 1's "not shown yet"; nothing fails.
	t.Run("no records yet", func(t *testing.T) {
		fx2, c2 := backupsPageFixture(t, map[string]replicaReader{"instances/pass.carlosapp.dev": span})
		putBackupsHost(t, fx2, provision.Record{Host: "pass.carlosapp.dev"})
		ltReader(t, fx2)
		if !fx2.srv.verify.Load().Loaded() {
			t.Fatal("the reader did not load")
		}
		sec := backupsPage(t, fx2, c2, "pass.carlosapp.dev")
		if !strings.Contains(sec, tiles) || !strings.Contains(sec, none) || strings.Contains(sec, "tile-warn") {
			t.Errorf("no records: %s", sec)
		}
	})
}
