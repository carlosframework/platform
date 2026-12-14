package console

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/applog"
	"github.com/carlosframework/platform/internal/edgeguard"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/usage"
)

const ptHost = "shop.example.com"

// ptFixture is a console whose ops account (bab) has the app shop, and
// paul, its owner, signed in.
func ptFixture(t *testing.T) (*consoleFixture, *http.Client) {
	t.Helper()
	fx := newConsoleFixture(t)
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	fx.setUser("paul@keymail.dev")
	return fx, signInPaul(t, fx)
}

// ptSeed writes shop's guard tally for today into root box box-a's day,
// through the edge's own writer, beside a traffic row.
func ptSeed(t *testing.T, fx *consoleFixture, checked, watch, block int64, groups map[string]int64) {
	t.Helper()
	f := usage.EdgeFlush{
		Rows: map[string]usage.EdgeRow{ptHost: {Account: release.OpsAccount, App: "shop", Requests: checked + 10}},
		Guard: map[string]usage.GuardDelta{usage.GuardKey(ptHost, release.OpsAccount, "shop"): {
			Host: ptHost, Account: release.OpsAccount, App: "shop", Checked: checked, Watch: watch, Block: block, Groups: groups,
		}},
	}
	if err := usage.UpsertEdgeDay(context.Background(), fx.rel, "box-a", time.Now(), f); err != nil {
		t.Fatal(err)
	}
}

// ptCopy is a deck row's approved text with its placeholders filled.
func ptCopy(t *testing.T, id string, fill map[string]string) string {
	t.Helper()
	for _, r := range parseProtectionCopyDeck(t) {
		if r.ID != id {
			continue
		}
		s := r.New
		for k, v := range fill {
			s = strings.ReplaceAll(s, "{"+k+"}", v)
		}
		if strings.Contains(s, "{") {
			t.Fatalf("%s: unfilled placeholder in %q", id, s)
		}
		return s
	}
	t.Fatalf("no deck row %s", id)
	return ""
}

// ptPage gets the tab at query and returns its text as a reader sees it:
// entities decoded, runs of space folded.
func ptPage(t *testing.T, fx *consoleFixture, c *http.Client, query string) string {
	t.Helper()
	status, _, body := get(t, c, fx.u("/apps/shop/protection"+query))
	if status != http.StatusOK {
		t.Fatalf("protection tab%s = %d: %s", query, status, body)
	}
	return navSpace(html.UnescapeString(body))
}

func ptWant(t *testing.T, page string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(page, navSpace(w)) {
			t.Errorf("page missing %q", w)
		}
	}
}

func ptRefuse(t *testing.T, page string, refuse ...string) {
	t.Helper()
	for _, r := range refuse {
		if strings.Contains(page, navSpace(r)) {
			t.Errorf("page shows %q", r)
		}
	}
}

// The headline every caught-something page opens with: no deck row's
// placeholder-free lead, so a test can say "no headline".
const ptHeadlineLead = "In the last "

func TestProtectionTabRendersHeadline(t *testing.T) {
	fx, c := ptFixture(t)
	ptSeed(t, fx, 150, 8, 0, map[string]int64{"probe/wordpress": 6, "hard/secrets": 2})

	page := ptPage(t, fx, c, "")
	ptWant(t, page,
		ptCopy(t, "PT-C02", map[string]string{"days": "7", "caught": "8"}),
		ptCopy(t, "PT-C05", map[string]string{"pct": "5%", "checked": "150"}),
		ptCopy(t, "PT-C11", nil), ptCopy(t, "PT-C12", nil), ptCopy(t, "PT-C13", nil),
		ptCopy(t, "PT-C14", nil), ptCopy(t, "PT-C15", nil),
		ptCopy(t, "PT-C16", nil), ptCopy(t, "PT-C17", nil),
		// Seven days break their labels on a phone, as Analytics does.
		`class="an-chart an-chart-day an-chart-week"`,
		protectionGroupName("probe/wordpress"), protectionGroupName("hard/secrets"),
		"/apps/shop/logs?stream=edge&protection=1&since=",
	)
	// Largest group first.
	if i, j := strings.Index(page, protectionGroupName("probe/wordpress")), strings.Index(page, protectionGroupName("hard/secrets")); i > j {
		t.Error("the groups table is not largest first")
	}
	ptRefuse(t, page, ptCopy(t, "PT-C19", nil), ptCopy(t, "PT-C10", nil), ptCopy(t, "PT-C18", nil))

	// The 30-day view says 30 and notes that Logs keep 7 days.
	page = ptPage(t, fx, c, "?range=30d")
	ptWant(t, page,
		ptCopy(t, "PT-C02", map[string]string{"days": "30", "caught": "8"}),
		ptCopy(t, "PT-C19", nil))

	// A page never 400s over its query: an unknown range is 7 days.
	page = ptPage(t, fx, c, "?range=bogus")
	ptWant(t, page, ptCopy(t, "PT-C02", map[string]string{"days": "7", "caught": "8"}))
}

func TestProtectionTabBlockingHeadline(t *testing.T) {
	fx, c := ptFixture(t)
	ptSeed(t, fx, 400, 0, 3, map[string]int64{"hard/secrets": 3})
	page := ptPage(t, fx, c, "")
	ptWant(t, page,
		ptCopy(t, "PT-C03", map[string]string{"days": "7", "blocked": "3"}),
		ptCopy(t, "PT-C05", map[string]string{"pct": "under 1%", "checked": "400"}))
	ptRefuse(t, page, "looked like attacks", "and recorded")
}

func TestProtectionTabMixedHeadline(t *testing.T) {
	fx, c := ptFixture(t)
	ptSeed(t, fx, 1284, 5, 2, map[string]int64{"hard/secrets": 2, "probe/php": 5})
	page := ptPage(t, fx, c, "")
	ptWant(t, page,
		ptCopy(t, "PT-C04", map[string]string{"days": "7", "blocked": "2", "watched": "5"}),
		ptCopy(t, "PT-C05", map[string]string{"pct": "under 1%", "checked": "1,284"}))
	ptRefuse(t, page, "looked like attacks")
}

// Traffic with no guard tallies is no counts, never nothing caught: a
// window the guard did not count must not read as a clean one.
func TestProtectionTabNoCounts(t *testing.T) {
	fx, c := ptFixture(t)
	if err := usage.UpsertEdgeDay(context.Background(), fx.rel, "box-a", time.Now(), usage.EdgeFlush{
		Rows: map[string]usage.EdgeRow{ptHost: {Account: release.OpsAccount, App: "shop", Requests: 40}},
	}); err != nil {
		t.Fatal(err)
	}
	page := ptPage(t, fx, c, "")
	ptWant(t, page, ptCopy(t, "PT-C10", nil))
	ptRefuse(t, page, ptCopy(t, "PT-C06", map[string]string{"days": "7"}), ptHeadlineLead, "That's")
}

func TestProtectionTabNothingCaught(t *testing.T) {
	fx, c := ptFixture(t)
	ptSeed(t, fx, 40, 0, 0, nil)
	page := ptPage(t, fx, c, "")
	ptWant(t, page, ptCopy(t, "PT-C06", map[string]string{"days": "7"}))
	ptRefuse(t, page, ptCopy(t, "PT-C10", nil), "requests to this app", "That's", ptCopy(t, "PT-C15", nil))
}

// A day that cannot be read is said so, with no headline and no zeros.
func TestProtectionTabReadErrorSaysSo(t *testing.T) {
	fx, c := ptFixture(t)
	ptSeed(t, fx, 150, 8, 0, nil)
	edPut(t, fx.rel, usage.EdgeDayKey("box-b", usage.DayOf(time.Now())), "{not json")
	page := ptPage(t, fx, c, "")
	ptWant(t, page, protectionReadErr)
	ptRefuse(t, page, ptHeadlineLead, ptCopy(t, "PT-C10", nil), "That's")

	status, _, body := get(t, c, fx.u("/apps/shop/protection/data"))
	if status != http.StatusBadGateway || strings.Contains(body, `"checked"`) {
		t.Errorf("data door on a read error = %d %s, want 502 and no counts", status, body)
	}
}

func TestProtectionDataJSON(t *testing.T) {
	fx, c := ptFixture(t)
	ptSeed(t, fx, 150, 8, 2, map[string]int64{"probe/wordpress": 8, "hard/secrets": 2})
	for query, days := range map[string]int{"": 7, "?range=30d": 30, "?range=bogus": 7} {
		status, _, body := get(t, c, fx.u("/apps/shop/protection/data"+query))
		if status != http.StatusOK {
			t.Fatalf("data%s = %d %s", query, status, body)
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal([]byte(body), &raw); err != nil {
			t.Fatal(err)
		}
		for _, k := range []string{"checked", "watch", "block", "days", "groups", "from", "to"} {
			if _, ok := raw[k]; !ok {
				t.Errorf("data%s has no %q: %s", query, k, body)
			}
		}
		var sum protectionSummary
		if err := json.Unmarshal([]byte(body), &sum); err != nil {
			t.Fatal(err)
		}
		if sum.Checked != 150 || sum.Watch != 8 || sum.Block != 2 || len(sum.Days) != days ||
			sum.Groups["probe/wordpress"] != 8 || sum.Groups["hard/secrets"] != 2 {
			t.Errorf("data%s = %+v", query, sum)
		}
	}
}

// Whoever cannot open the Analytics tab cannot open this one or its door,
// and gets the same answer: the byte-identical 404 of an account that does
// not exist.
func TestProtectionTabMembersOnly(t *testing.T) {
	fx, _ := ptFixture(t)
	fx.setUser("bob@keymail.dev")
	bob := newBrowser(t)
	signUp(t, fx, bob, "code-pt-bob")
	analytics, _, _ := get(t, bob, fx.u("/apps/shop/analytics"))
	for _, sub := range []string{"/apps/shop/protection", "/apps/shop/protection/data"} {
		if status, _, _ := get(t, bob, fx.u(sub)); status != analytics {
			t.Errorf("non-member %s = %d, Analytics gives %d", sub, status, analytics)
		}
	}
	assertNonMember404(t, fx, "/apps/shop/protection")
	assertNonMember404(t, fx, "/apps/shop/protection/data")
	// Signed out: no page and no counts.
	if status, _, body := get(t, newBrowser(t), fx.u("/apps/shop/protection/data")); status == http.StatusOK || strings.Contains(body, `"checked"`) {
		t.Errorf("signed-out data door = %d", status)
	}
}

func TestEveryCatalogueGroupHasAName(t *testing.T) {
	other := ptCopyText(t, "PT-C36")
	if got := protectionGroupName("probe/nosuch"); got != other {
		t.Errorf("unknown group = %q, want %q", got, other)
	}
	// The burst rule sits outside Rules(), but its refusals are tallied
	// under its group too.
	for _, r := range append(edgeguard.Rules(), *edgeguard.BurstRule) {
		key := r.Tier.String() + "/" + r.Group
		if protectionGroupName(key) == other {
			t.Errorf("catalogue group %s has no name", key)
		}
	}
}

func TestBurstGroupNamed(t *testing.T) {
	key := edgeguard.BurstRule.Tier.String() + "/" + edgeguard.BurstRule.Group
	if key != "burst/probe-burst" {
		t.Fatalf("burst rule group key = %q", key)
	}
	if got, want := protectionGroupName(key), pbCopy(t, "PB-C02"); got != want {
		t.Errorf("burst group name = %q, want %q", got, want)
	}
}

func ptCopyText(t *testing.T, id string) string { return ptCopy(t, id, nil) }

func TestAppNavHasProtection(t *testing.T) {
	fx, c := ptFixture(t)
	status, _, body := get(t, c, fx.u("/apps/shop"))
	if status != http.StatusOK {
		t.Fatalf("overview = %d", status)
	}
	a := strings.Index(body, `/apps/shop/analytics">Analytics</a>`)
	p := strings.Index(body, `/apps/shop/protection">`+ptCopyText(t, "PT-C01")+`</a>`)
	v := strings.Index(body, `/apps/shop/activity">Activity</a>`)
	if a < 0 || p < 0 || v < 0 || !(a < p && p < v) {
		t.Errorf("tab order: analytics %d, protection %d, activity %d; want Protection between", a, p, v)
	}
	if !strings.Contains(ptPage(t, fx, c, ""), `protection" aria-current="page">`+ptCopyText(t, "PT-C01")) {
		t.Error("the Protection tab is not marked current on its own page")
	}
}

// ptLogRecords ships recs as one chunk of shop's logs on box.
func ptLogRecords(t *testing.T, fx *consoleFixture, box string, recs []applog.Record) {
	t.Helper()
	body, err := applog.EncodeChunk(recs)
	if err != nil {
		t.Fatal(err)
	}
	key := mustKey(t)(applog.ChunkKey(release.OpsAccount, "shop", box, applog.HourOf(recs[0].TS), recs[0].Seq, len(body)))
	if _, err := fx.rel.Put(context.Background(), key, body, ""); err != nil {
		t.Fatal(err)
	}
}

func ptEdgeRecord(ts time.Time, seq uint64, kind, rule, path string) applog.Record {
	f := map[string]string{"method": "GET", "path": path, "status": "404"}
	if kind != "" {
		f["kind"] = kind
	}
	if rule != "" {
		f["rule"] = rule
	}
	return applog.Record{TS: ts, Box: "box-a", Host: ptHost, Stream: applog.StreamEdge,
		Msg: strings.TrimSpace(kind + " " + rule + " GET " + path), Seq: seq, Fields: f}
}

func ptLogsData(t *testing.T, fx *consoleFixture, c *http.Client, query string) appLogsDataResponse {
	t.Helper()
	status, _, body := get(t, c, fx.u("/apps/shop/logs/data?"+query))
	if status != http.StatusOK {
		t.Fatalf("logs data ?%s = %d %s", query, status, body)
	}
	var out appLogsDataResponse
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func ptMsgs(lines []appLogsDataLine) []string {
	var out []string
	for _, l := range lines {
		out = append(out, l.Msg)
	}
	return out
}

func TestLogsProtectionFilter(t *testing.T) {
	fx, c := ptFixture(t)
	now := time.Now().UTC().Add(-10 * time.Minute)
	ptLogRecords(t, fx, "box-a", []applog.Record{
		ptEdgeRecord(now, 100, "watch", "probe.wordpress.wp-login", "/wp-login.php"),
		ptEdgeRecord(now.Add(time.Second), 101, "block", "hard.secrets.env", "/.env"),
		ptEdgeRecord(now.Add(2*time.Second), 102, "watch", "probe.admin.admin", "/admin"),
		ptEdgeRecord(now.Add(3*time.Second), 103, "", "", "/"),
		// An app line dressed as a match is the app's output, not the edge's.
		{TS: now.Add(4 * time.Second), Box: "box-a", Host: ptHost, Stream: applog.StreamApp, Msg: "pretend", Seq: 104,
			Fields: map[string]string{"kind": "block", "rule": "hard.secrets.env"}},
	})
	if got := ptMsgs(ptLogsData(t, fx, c, "stream=edge&protection=1").Lines); len(got) != 2 ||
		!strings.Contains(got[0], "probe.wordpress.wp-login") || !strings.Contains(got[1], "hard.secrets.env") {
		t.Errorf("protection=1 lines = %q, want the wordpress watch and the secrets block", got)
	}
	if got := ptLogsData(t, fx, c, "protection=1").Lines; len(got) != 2 {
		t.Errorf("protection=1 on every stream = %q, want the two edge matches", ptMsgs(got))
	}
	if got := ptLogsData(t, fx, c, "stream=edge").Lines; len(got) != 4 {
		t.Errorf("without the filter = %d edge lines, want 4", len(got))
	}
}

// A refusal (or would-be refusal, in record-only) is a catalogue match and
// is kept. The trip record is the client being put on cool-down, not a
// request caught, so it stays out; it shows in Logs under the edge stream.
func TestLogsProtectionFilterKeepsBurst(t *testing.T) {
	fx, c := ptFixture(t)
	now := time.Now().UTC().Add(-10 * time.Minute)
	ptLogRecords(t, fx, "box-a", []applog.Record{
		ptEdgeRecord(now, 100, "block", edgeguard.BurstRule.ID, "/wp-login.php"),
		ptEdgeRecord(now.Add(time.Second), 101, "watch", edgeguard.BurstRule.ID, "/wp-login.php"),
		ptEdgeRecord(now.Add(2*time.Second), 102, "trip", edgeguard.BurstRule.ID, "/wp-login.php"),
	})
	got := ptMsgs(ptLogsData(t, fx, c, "stream=edge&protection=1").Lines)
	if len(got) != 2 || !strings.Contains(got[0], "block") || !strings.Contains(got[1], "watch") {
		t.Errorf("protection=1 lines = %q, want the burst block and the burst watch", got)
	}
	if all := ptLogsData(t, fx, c, "stream=edge").Lines; len(all) != 3 {
		t.Errorf("edge stream = %d lines, want 3 with the trip", len(all))
	}
}

// The filter runs inside the read, before the collect cap trims the
// window's oldest records: a match older than a full cap of ordinary edge
// records is still found, by the data door, its follow, and the CLI door.
func TestLogsProtectionFilterBeforeCap(t *testing.T) {
	if testing.Short() {
		t.Skip("writes a full collect cap of records")
	}
	fx, c := ptFixture(t)
	start := time.Now().UTC().Add(-30 * time.Minute)
	match := ptEdgeRecord(start, 1, "block", "hard.secrets.env", "/.env")
	ptLogRecords(t, fx, "box-a", []applog.Record{match})
	bulk := make([]applog.Record, logsCollectCap+1)
	for i := range bulk {
		bulk[i] = ptEdgeRecord(start.Add(time.Second+time.Duration(i)*time.Millisecond), uint64(10+i), "", "", fmt.Sprintf("/p%d", i))
	}
	ptLogRecords(t, fx, "box-b", bulk)

	if got := ptMsgs(ptLogsData(t, fx, c, "stream=edge&protection=1&since=1h").Lines); len(got) != 1 || !strings.Contains(got[0], "hard.secrets.env") {
		t.Errorf("data door = %q, want the one match", got)
	}
	before := applog.EncodeCursor(applog.Record{TS: start.Add(-time.Minute), Box: "box-a", Seq: 0})
	if got := ptMsgs(ptLogsData(t, fx, c, "stream=edge&protection=1&since=1h&cursor="+url.QueryEscape(before)).Lines); len(got) != 1 {
		t.Errorf("follow = %q, want the one match", got)
	}
	if err := fx.st.AddMember(OpsAccountID, "alice@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "alice@keymail.dev", "code-pt-cap-cli")
	status, _, body := rawReq(t, http.MethodGet, logsURL(fx, fx.sqid, "shop", "stream=edge&protection=1&since=1h"), token, "")
	var resp logsResponse
	if status != http.StatusOK || json.Unmarshal([]byte(body), &resp) != nil || len(resp.Records) != 1 {
		t.Errorf("CLI door = %d, %d records, want the one match", status, len(resp.Records))
	}
}

// The same, with the match and the ordinary records on ONE box. The cap is
// per box, so a filter applied after it (but before the boxes merge) would
// pass the two-box test above and still lose the match here: its chunk comes
// first, and the cap's trim takes the box's oldest record.
func TestLogsProtectionFilterBeforeCapOneBox(t *testing.T) {
	if testing.Short() {
		t.Skip("writes a full collect cap of records")
	}
	fx, c := ptFixture(t)
	start := time.Now().UTC().Add(-30 * time.Minute)
	ptLogRecords(t, fx, "box-a", []applog.Record{ptEdgeRecord(start, 1, "block", "hard.secrets.env", "/.env")})
	bulk := make([]applog.Record, logsCollectCap+1)
	for i := range bulk {
		bulk[i] = ptEdgeRecord(start.Add(time.Second+time.Duration(i)*time.Millisecond), uint64(10+i), "", "", fmt.Sprintf("/p%d", i))
	}
	ptLogRecords(t, fx, "box-a", bulk)

	if got := ptMsgs(ptLogsData(t, fx, c, "stream=edge&protection=1&since=1h").Lines); len(got) != 1 || !strings.Contains(got[0], "hard.secrets.env") {
		t.Errorf("data door = %q, want the one match", got)
	}
	before := applog.EncodeCursor(applog.Record{TS: start.Add(-time.Minute), Box: "box-a", Seq: 0})
	if got := ptMsgs(ptLogsData(t, fx, c, "stream=edge&protection=1&since=1h&cursor="+url.QueryEscape(before)).Lines); len(got) != 1 || !strings.Contains(got[0], "hard.secrets.env") {
		t.Errorf("follow = %q, want the one match", got)
	}
}

func TestProtectionLogsLinkStart(t *testing.T) {
	now := time.Date(2026, 11, 5, 13, 0, 0, 0, time.UTC)
	for days, want := range map[int]string{7: "2026-10-30T00:00:00Z", 30: "2026-10-29T13:00:00Z"} {
		u, err := url.Parse(protectionLogsURL("/a/bab", "shop", protectionDates(days, now), now))
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		if u.Path != "/a/bab/apps/shop/logs" || q.Get("stream") != "edge" || q.Get("protection") != "1" || q.Get("since") != want {
			t.Errorf("%d-day link = %s, want since %s", days, u, want)
		}
	}
}

func TestLogsPageCarriesProtectionFilter(t *testing.T) {
	fx, c := ptFixture(t)
	now := time.Now().UTC().Add(-10 * time.Minute)
	ptLogRecords(t, fx, "box-a", []applog.Record{
		ptEdgeRecord(now, 100, "watch", "probe.wordpress.wp-login", "/wp-login.php"),
		ptEdgeRecord(now.Add(time.Second), 101, "", "", "/plain-response"),
	})
	since := now.Add(-time.Hour).Format(time.RFC3339)
	status, _, body := get(t, c, fx.u("/apps/shop/logs?stream=edge&protection=1&since="+url.QueryEscape(since)))
	if status != http.StatusOK {
		t.Fatalf("logs page = %d", status)
	}
	form, _, _ := strings.Cut(body[strings.Index(body, `id="logs-filter"`):], "</form>")
	for _, want := range []string{
		`<option value="edge" selected>` + ptCopyText(t, "PT-C37") + `</option>`,
		`<input type="hidden" name="protection" value="1">`,
		`<option value="` + since + `" selected>`,
	} {
		if !strings.Contains(form, want) {
			t.Errorf("logs form missing %q:\n%s", want, form)
		}
	}
	// The live follow builds its URL from the form and the data door.
	if !strings.Contains(body, `data-url="`+fx.path("/apps/shop/logs/data")+`"`) || !strings.Contains(body, "new URLSearchParams(new FormData(form))") {
		t.Error("the live follow does not read its query from the form")
	}
	if !strings.Contains(body, "wp-login") || strings.Contains(body, "/plain-response") {
		t.Error("the page's own lines are not filtered to protection matches")
	}

	_, _, body = get(t, c, fx.u("/apps/shop/logs?stream=edge"))
	form, _, _ = strings.Cut(body[strings.Index(body, `id="logs-filter"`):], "</form>")
	if strings.Contains(form, `name="protection"`) || strings.Contains(form, ptCopyText(t, "PT-C37")) || !strings.Contains(form, `<option value="edge" selected>edge</option>`) {
		t.Errorf("without protection=1 the form = %s, want the edge stream and no protection filter", form)
	}
}

// fpGuard writes one app's guard tally for today into box's day on st,
// through the edge's own writer, claiming account for it.
func fpGuard(t *testing.T, st release.Store, box, host, account, app string, checked, watch, block int64) {
	t.Helper()
	f := usage.EdgeFlush{
		Rows: map[string]usage.EdgeRow{host: {Account: account, App: app, Requests: checked}},
		Guard: map[string]usage.GuardDelta{usage.GuardKey(host, account, app): {
			Host: host, Account: account, App: app, Checked: checked, Watch: watch, Block: block,
			Groups: map[string]int64{"probe/php": watch + block},
		}},
	}
	if err := usage.UpsertEdgeDay(context.Background(), st, box, time.Now(), f); err != nil {
		t.Fatal(err)
	}
}

// fpFixture is an operator console with three apps counted: shop on a root
// box (bab, 100 checked, 6 recorded), blog on fleet f1's box (owned by bdk,
// 50 checked, 1 recorded and 3 blocked), and fake, a row the same fleet's
// box files under account bab, which the fleet's owner cannot vouch for.
func fpFixture(t *testing.T) (*consoleFixture, *http.Client) {
	t.Helper()
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)
	edCreateFleet(t, fx, "f1", "bdk")
	fpGuard(t, fx.rel, "box-a", ptHost, "bab", "shop", 100, 6, 0)
	fpGuard(t, edFleetStore(fx, "f1"), "pi-1", "blog.example.com", "bdk", "blog", 50, 1, 3)
	fpGuard(t, edFleetStore(fx, "f1"), "pi-1", "fake.example.com", "bab", "fake", 30, 9, 0)
	return fx, c
}

func fpPage(t *testing.T, fx *consoleFixture, c *http.Client, query string) string {
	t.Helper()
	status, _, body := get(t, c, fx.ts.URL+"/fleet/protection"+query)
	if status != http.StatusOK {
		t.Fatalf("/fleet/protection%s = %d: %s", query, status, body)
	}
	return navSpace(html.UnescapeString(body))
}

// The page and its door are the operator's alone: whoever gets a 404 from
// /fleet/economics gets the same from both.
func TestFleetProtectionOperatorsOnly(t *testing.T) {
	fx := newConsoleFixture(t)
	for who, c := range map[string]*http.Client{"signed out": newBrowser(t), "not an operator": signInPaul(t, fx)} {
		wantStatus, _, want := get(t, c, fx.ts.URL+"/fleet/economics")
		if wantStatus != http.StatusNotFound {
			t.Fatalf("%s: /fleet/economics = %d, want 404", who, wantStatus)
		}
		for _, path := range []string{"/fleet/protection", "/fleet/protection?range=30d", "/fleet/protection/data"} {
			if st, _, body := get(t, c, fx.ts.URL+path); st != wantStatus || body != want {
				t.Errorf("%s: %s = %d %q, want what /fleet/economics gives (%d %q)", who, path, st, body, wantStatus, want)
			}
		}
	}
}

func TestFleetProtectionListsApps(t *testing.T) {
	fx, c := fpFixture(t)
	page := fpPage(t, fx, c, "")
	ptWant(t, page,
		ptCopy(t, "PT-C41", map[string]string{"days": "7", "caught": "10", "apps": "2"}),
		ptCopy(t, "PT-C05", map[string]string{"pct": "7%", "checked": "150"}))
	// Each heading of PT-C42 is its own column, in the deck's order.
	last := -1
	for _, h := range strings.Split(ptCopy(t, "PT-C42", nil), " · ") {
		i := strings.Index(page, ">"+h+"</th>")
		if i < 0 || i < last {
			t.Errorf("column heading %q missing or out of order (at %d, after %d)", h, i, last)
		}
		last = i
	}
	// Largest first, each with its account; the foreign row is no row.
	shop := strings.Index(page, "<td co-m-sub>bab</td> <td co-m-name>shop</td> <td co-m-val>6</td> <td co-m-subval>0</td> <td co-m-hide>6%</td>")
	blog := strings.Index(page, "<td co-m-sub>bdk</td> <td co-m-name>blog</td> <td co-m-val>4</td> <td co-m-subval>3</td> <td co-m-hide>8%</td>")
	if shop < 0 || blog < 0 || shop > blog {
		t.Errorf("rows: shop at %d, blog at %d, want shop then blog:\n%s", shop, blog, page)
	}
	ptRefuse(t, page, "fake", ptCopy(t, "PT-C18", nil), "These fleets")

	page = fpPage(t, fx, c, "?range=30d")
	ptWant(t, page, ptCopy(t, "PT-C41", map[string]string{"days": "30", "caught": "10", "apps": "2"}),
		ptCopy(t, "PT-C16", nil), ptCopy(t, "PT-C17", nil))
	page = fpPage(t, fx, c, "?range=bogus")
	ptWant(t, page, ptCopy(t, "PT-C41", map[string]string{"days": "7", "caught": "10", "apps": "2"}))
}

// Checked traffic with nothing caught reads as a clean window (PT-C06, never
// a count of zero requests), and has no rows. Nothing checked anywhere says no headline at all.
func TestFleetProtectionNothingCaught(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)
	page := fpPage(t, fx, c, "")
	ptRefuse(t, page, ptHeadlineLead, "That's", "<td")
	ptWant(t, page, "<th scope=\"col\" co-m-sub>Account</th>")

	fpGuard(t, fx.rel, "box-a", ptHost, "bab", "shop", 50, 0, 0)
	page = fpPage(t, fx, c, "")
	ptWant(t, page, ptCopy(t, "PT-C06", map[string]string{"days": "7"}))
	ptRefuse(t, page, "That's", "<td", "0 requests", ptCopy(t, "PT-C56", nil))
}

func TestFleetProtectionData(t *testing.T) {
	fx, c := fpFixture(t)
	status, _, body := get(t, c, fx.ts.URL+"/fleet/protection/data")
	if status != http.StatusOK {
		t.Fatalf("data = %d %s", status, body)
	}
	var got struct {
		Summary protectionSummary `json:"summary"`
		Apps    []struct {
			Account string `json:"account"`
			App     string `json:"app"`
			Checked int64  `json:"checked"`
			Watch   int64  `json:"watch"`
			Block   int64  `json:"block"`
		} `json:"apps"`
		Unreadable []string `json:"unreadable_fleets"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	if got.Summary.Checked != 150 || got.Summary.Watch != 7 || got.Summary.Block != 3 || len(got.Summary.Days) != 7 {
		t.Errorf("summary = %+v", got.Summary)
	}
	// Only apps with something caught, as the page's table lists them.
	fpGuard(t, fx.rel, "box-a", "quiet.example.com", "bab", "quiet", 40, 0, 0)
	_, _, body = get(t, c, fx.ts.URL+"/fleet/protection/data")
	got.Apps = nil
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	if len(got.Apps) != 2 || got.Apps[0].App != "shop" || got.Apps[0].Account != "bab" || got.Apps[0].Watch != 6 ||
		got.Apps[1].App != "blog" || got.Apps[1].Block != 3 || got.Apps[1].Checked != 50 {
		t.Errorf("apps = %+v, want shop (6 caught) then blog (4 caught)", got.Apps)
	}
	if got.Unreadable == nil || len(got.Unreadable) != 0 || !strings.Contains(body, `"unreadable_fleets":[]`) {
		t.Errorf("unreadable_fleets = %v in %s, want []", got.Unreadable, body)
	}
	if st, _, b := get(t, c, fx.ts.URL+"/fleet/protection/data?range=30d"); st != http.StatusOK || !strings.Contains(b, `"to"`) {
		t.Errorf("30d data = %d %s", st, b)
	}
}

// A fleet whose days cannot be read is left out and named; the page and the
// rest of its counts stand.
func TestFleetProtectionNamesUnreadableFleet(t *testing.T) {
	fx, c := fpFixture(t)
	edCreateFleet(t, fx, "f2", "bab")
	edCreateFleet(t, fx, "f3", "bdk")
	edPut(t, fx.rel, "fleets/f2/"+usage.EdgeDayKey("pi-2", usage.DayOf(time.Now())), "{not json")
	edPut(t, fx.rel, "fleets/f3/"+usage.EdgeDayKey("pi-3", usage.DayOf(time.Now())), "{not json")

	page := fpPage(t, fx, c, "")
	ptWant(t, page,
		ptCopy(t, "PT-C43", map[string]string{"fleets": "f2, f3"}),
		ptCopy(t, "PT-C41", map[string]string{"days": "7", "caught": "10", "apps": "2"}),
		"<td co-m-name>shop</td>", "<td co-m-name>blog</td>")
	ptRefuse(t, page, ptCopy(t, "PT-C18", nil))

	status, _, body := get(t, c, fx.ts.URL+"/fleet/protection/data")
	if status != http.StatusOK || !strings.Contains(body, `"unreadable_fleets":["f2","f3"]`) {
		t.Errorf("data = %d %s, want 200 naming f2 and f3", status, body)
	}
}

// A root box that cannot be read fails the page as a whole: the error alone,
// no headline, no table and no zeros; the door answers 502.
func TestFleetProtectionRootErrorSaysSo(t *testing.T) {
	fx, c := fpFixture(t)
	edPut(t, fx.rel, usage.EdgeDayKey("box-b", usage.DayOf(time.Now())), "{not json")
	page := fpPage(t, fx, c, "")
	ptWant(t, page, ptCopy(t, "PT-C18", nil))
	ptRefuse(t, page, ptHeadlineLead, "That's", "<table", "<td")

	status, _, body := get(t, c, fx.ts.URL+"/fleet/protection/data")
	if status != http.StatusBadGateway || strings.Contains(body, `"checked"`) {
		t.Errorf("data on a root error = %d %s, want 502 and no counts", status, body)
	}
}

// The operator rail links the page right after Economics, under PT-C40.
func TestOperatorRailHasProtection(t *testing.T) {
	fx, c := fpFixture(t)
	_, _, body := get(t, c, fx.ts.URL+"/fleet/index")
	links := opNavLinks(t, body)
	var keys []string
	for _, l := range links {
		keys = append(keys, l.Key)
	}
	for i, k := range keys {
		if k == "economics" {
			if i+1 >= len(keys) || keys[i+1] != "protection" {
				t.Fatalf("rail %v: want protection right after economics", keys)
			}
			if !strings.Contains(body, `<a id="nav-protection" href="/fleet/protection">`+ptCopy(t, "PT-C40", nil)+`</a>`) {
				t.Error("the rail's Protection link is not worded PT-C40")
			}
			return
		}
	}
	t.Fatalf("rail %v has no economics", keys)
}

// The operator page carries the per-app tab's day-by-day and groups views as
// tables: every date of the window oldest first with blocked and recorded,
// and every group largest first, over both apps' counts.
func TestFleetProtectionShowsDaysAndGroups(t *testing.T) {
	fx, c := fpFixture(t)
	page := fpPage(t, fx, c, "")
	ptWant(t, page, ptCopy(t, "PT-C11", nil), ptCopy(t, "PT-C14", nil),
		">"+ptCopy(t, "PT-C12", nil)+"</th>", ">"+ptCopy(t, "PT-C13", nil)+"</th>")

	// Seven dates, oldest first, today last with both apps' counts: 3
	// blocked and 7 recorded.
	dates := protectionDates(7, time.Now())
	last := -1
	for _, d := range dates {
		i := strings.Index(page, "<th scope=\"row\">"+d+"</th>")
		if i < 0 || i < last {
			t.Errorf("date %s missing or out of order", d)
		}
		last = i
	}
	ptWant(t, page, "<th scope=\"row\">"+dates[6]+"</th> <td co-m-val>3</td> <td co-m-subval>7</td>",
		"<th scope=\"row\">"+dates[0]+"</th> <td co-m-val>0</td> <td co-m-subval>0</td>")

	// Both apps tally under probe/php: 6 + 4 caught there, named as the tab
	// names it.
	ptWant(t, page, "<th scope=\"row\">"+protectionGroupName("probe/php")+"</th> <td co-m-val>10</td>")
}

// The singular headlines: the row that names "1 request" is chosen when the
// count it names is exactly 1, and its plural neighbour for 2.
func TestProtectionTabSingularWatchHeadline(t *testing.T) {
	for _, tc := range []struct {
		watch  int64
		id     string
		fill   map[string]string
		refuse string
	}{
		{1, "PT-C50", map[string]string{"days": "7"}, "looked like attacks"},
		{2, "PT-C02", map[string]string{"days": "7", "caught": "2"}, "looked like an attack."},
	} {
		fx, c := ptFixture(t)
		ptSeed(t, fx, 150, tc.watch, 0, map[string]int64{"probe/php": tc.watch})
		page := ptPage(t, fx, c, "")
		ptWant(t, page, ptCopy(t, tc.id, tc.fill))
		ptRefuse(t, page, tc.refuse)
	}
}

func TestProtectionTabSingularBlockHeadline(t *testing.T) {
	for _, tc := range []struct {
		block int64
		id    string
		fill  map[string]string
	}{
		{1, "PT-C51", map[string]string{"days": "7"}},
		{2, "PT-C03", map[string]string{"days": "7", "blocked": "2"}},
	} {
		fx, c := ptFixture(t)
		ptSeed(t, fx, 150, 0, tc.block, map[string]int64{"hard/secrets": tc.block})
		page := ptPage(t, fx, c, "")
		ptWant(t, page, ptCopy(t, tc.id, tc.fill))
		if tc.block == 1 {
			ptRefuse(t, page, "1 requests")
		}
	}
}

func TestProtectionTabSingularMixedHeadline(t *testing.T) {
	for _, tc := range []struct {
		block, watch int64
		id           string
		fill         map[string]string
	}{
		{1, 5, "PT-C52", map[string]string{"days": "7", "watched": "5"}},
		{1, 1, "PT-C52", map[string]string{"days": "7", "watched": "1"}},
		{2, 5, "PT-C04", map[string]string{"days": "7", "blocked": "2", "watched": "5"}},
		{2, 1, "PT-C04", map[string]string{"days": "7", "blocked": "2", "watched": "1"}},
	} {
		fx, c := ptFixture(t)
		ptSeed(t, fx, 150, tc.watch, tc.block, map[string]int64{"hard/secrets": tc.block, "probe/php": tc.watch})
		page := ptPage(t, fx, c, "")
		ptWant(t, page, ptCopy(t, tc.id, tc.fill))
		if tc.block == 1 {
			ptRefuse(t, page, "blocked 1 requests")
		}
	}
}

// One request checked and caught is "all of the 1 request", never "100% of
// the 1 requests"; two checked and one caught keeps the percentage.
func TestProtectionTabSingularShare(t *testing.T) {
	for _, tc := range []struct {
		checked, watch int64
		want, refuse   string
	}{
		{1, 1, ptCopy(t, "PT-C53", nil), "That's 100%"},
		{2, 1, ptCopy(t, "PT-C05", map[string]string{"pct": "50%", "checked": "2"}), "all of the"},
		{2, 2, ptCopy(t, "PT-C05", map[string]string{"pct": "100%", "checked": "2"}), "all of the"},
	} {
		fx, c := ptFixture(t)
		ptSeed(t, fx, tc.checked, tc.watch, 0, map[string]int64{"probe/php": tc.watch})
		page := ptPage(t, fx, c, "")
		ptWant(t, page, tc.want)
		ptRefuse(t, page, tc.refuse)
	}
}

// The range links are a nav named as the Analytics tab names its own.
func TestProtectionTabRangeNavLabel(t *testing.T) {
	fx, c := ptFixture(t)
	ptSeed(t, fx, 40, 0, 0, nil)
	page := ptPage(t, fx, c, "")
	ptWant(t, page, `<nav class="an-range" aria-label="`+ptCopy(t, "PT-C57", nil)+`">`)
}

// fpOneApp is an operator console with the single app shop counted.
func fpOneApp(t *testing.T, checked, watch, block int64) (*consoleFixture, *http.Client) {
	t.Helper()
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)
	fpGuard(t, fx.rel, "box-a", ptHost, "bab", "shop", checked, watch, block)
	return fx, c
}

// The operator headline: exactly 1 caught is PT-C54, more than 1 all to one
// app is PT-C55, and the plural across apps stays PT-C41.
func TestFleetProtectionSingularHeadlines(t *testing.T) {
	for _, tc := range []struct {
		name         string
		watch, block int64
		twoApps      bool
		id           string
		fill         map[string]string
	}{
		{"one request, watched", 1, 0, false, "PT-C54", map[string]string{"days": "7"}},
		{"one request, blocked", 0, 1, false, "PT-C54", map[string]string{"days": "7"}},
		{"two requests, one app", 2, 0, false, "PT-C55", map[string]string{"days": "7", "caught": "2"}},
		{"mixed, one app", 3, 2, false, "PT-C55", map[string]string{"days": "7", "caught": "5"}},
		{"one request in each of two apps", 1, 0, true, "PT-C41", map[string]string{"days": "7", "caught": "2", "apps": "2"}},
	} {
		fx, c := fpOneApp(t, 100, tc.watch, tc.block)
		if tc.twoApps {
			fpGuard(t, fx.rel, "box-a", "blog.example.com", "bab", "blog", 100, 1, 0)
		}
		page := fpPage(t, fx, c, "")
		ptWant(t, page, ptCopy(t, tc.id, tc.fill))
		if tc.id != "PT-C41" {
			ptRefuse(t, page, "across")
		}
		if tc.id == "PT-C54" {
			ptRefuse(t, page, "1 requests")
		}
	}
	// 30 days says 30.
	fx, c := fpOneApp(t, 100, 1, 0)
	ptWant(t, fpPage(t, fx, c, "?range=30d"), ptCopy(t, "PT-C54", map[string]string{"days": "30"}))
}

// One request checked and caught across the platform is "all of the 1
// request" on the operator page too.
func TestFleetProtectionSingularShare(t *testing.T) {
	fx, c := fpOneApp(t, 1, 1, 0)
	page := fpPage(t, fx, c, "")
	ptWant(t, page, ptCopy(t, "PT-C53", nil))
	ptRefuse(t, page, "That's 100%")
}

// Nothing checked anywhere is PT-C56 in place of the headline, with no
// headline, share or zeros beside it; the first counted request ends it.
func TestFleetProtectionNoCountsYet(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInOperator(t, fx)
	page := fpPage(t, fx, c, "")
	ptWant(t, page, ptCopy(t, "PT-C56", nil))
	ptRefuse(t, page, ptHeadlineLead, "That's", "<td")

	fpGuard(t, fx.rel, "box-a", ptHost, "bab", "shop", 100, 0, 0)
	page = fpPage(t, fx, c, "")
	ptRefuse(t, page, ptCopy(t, "PT-C56", nil))
}
