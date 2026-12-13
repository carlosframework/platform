package console

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// Apps (/fleet/apps, opapps.go, templates/ops_apps.html).

// appsTestDomain is the apps domain these tests give the console, so each
// deployed app has a public address.
const appsTestDomain = "apps.example.com"

var appsRowRE = regexp.MustCompile(`(?s)<div rst-lrow role="row" id="app-([^"]+)">(.*?)</div>`)

// appsRows is the list's rows: their anchors' "<sqid>-<app>" in page order
// and each row's markup by that key.
func appsRows(body string) ([]string, map[string]string) {
	var order []string
	rows := map[string]string{}
	for _, m := range appsRowRE.FindAllStringSubmatch(body, -1) {
		order = append(order, m[1])
		rows[m[1]] = m[2]
	}
	return order, rows
}

// appsWorld is seedOperatorWorld with the apps domain set.
func appsWorld(t *testing.T, fx *consoleFixture) operatorWorld {
	t.Helper()
	fx.srv.cfg.AppsDomain = appsTestDomain
	return seedOperatorWorld(t, fx)
}

func TestOpReleaseText(t *testing.T) {
	want := fmt.Sprintf(appsRelease, "v7", "stable")
	for _, detail := range []string{
		"promoted v7 to stable",
		"promoted v7 to stable (cli)",
		"promoted v7 to stable (proposed by ann@example.com)",
		"promoted v7 to stable (proposed by ann@example.com, 2 confirmations)",
	} {
		if got := opReleaseText(detail); got != want {
			t.Errorf("opReleaseText(%q) = %q, want %q", detail, got, want)
		}
	}
	for _, detail := range []string{
		"Made v2 live",
		"rolled back stable to v3",
		"promoted v7 to stable cli",
		"promoted v 7 to stable",
		"promoted  to stable",
		"promoted v7 to ",
		"",
	} {
		if got := opReleaseText(detail); got != detail {
			t.Errorf("opReleaseText(%q) = %q, want it unchanged", detail, got)
		}
	}
	// The activity feed's own reading still takes only the CLI's shape.
	for detail, ok := range map[string]bool{
		"promoted v7 to stable (cli)":                         true,
		"promoted v7 to stable":                               false,
		"promoted v7 to stable (proposed by ann@example.com)": false,
	} {
		if _, _, got := activityParsePromote(FeedRow{Action: "promote", Detail: detail}); got != ok {
			t.Errorf("activityParsePromote(%q) ok = %v, want %v", detail, got, ok)
		}
	}
}

func TestOpAppState(t *testing.T) {
	at := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		row  OperatorAppRow
		want string
	}{
		{"restoring", OperatorAppRow{Restoring: true}, appsStateRestoring},
		{"restoring and temporary", OperatorAppRow{Restoring: true, ExpiresAt: at}, appsStateRestoring},
		{"demo", OperatorAppRow{Demo: true}, appsStateDemo},
		{"demo and deployed", OperatorAppRow{Demo: true, LastDeploy: at}, appsStateDemo},
		{"linked", OperatorAppRow{Linked: true, LastDeploy: at}, appsStateLinked},
		{"temporary", OperatorAppRow{ExpiresAt: at, LastDeploy: at}, appsStateTemporary},
		{"deployed", OperatorAppRow{LastDeploy: at}, appsStateDeployed},
		{"not deployed", OperatorAppRow{}, appsStateNotDeployed},
	} {
		if got := opAppState(tc.row); got != tc.want {
			t.Errorf("%s: opAppState = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestOpAppsLists(t *testing.T) {
	fx := newConsoleFixture(t)
	w := appsWorld(t, fx)
	body := acctGet(t, fx, w.c, "/fleet/apps")
	assertOpShell(t, "/fleet/apps", body, false)
	for _, want := range []string{
		"<h1>" + opRailLabel("apps") + "</h1>",
		"<p rst-page-header-sub>" + appsSub + "</p>",
		`placeholder="` + appsSearch + `"`,
		`<a id="nav-apps" href="/fleet/apps" aria-current="page">` + opRailLabel("apps") + `</a>`,
		">" + appsColApp + "<", ">" + billCopyColAccount + "<", ">" + appsColAddress + "<",
		">" + appsColState + "<", ">" + appsColRelease + "<", ">" + acctColDeploy + "<",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/fleet/apps has no %s", want)
		}
	}
	if opRailLabel("apps") != "Apps" {
		t.Errorf("rail label %q", opRailLabel("apps"))
	}
	// The rail has Apps straight after Accounts.
	if i, j := strings.Index(body, `id="nav-accounts"`), strings.Index(body, `id="nav-apps"`); i < 0 || j < i || strings.Contains(body[i:j], "<a id=") {
		t.Error("Apps is not the rail item after Accounts")
	}
	shopKey, notesKey := w.shop.Sqid+"-shop", w.notes.Sqid+"-notes"
	order, rows := appsRows(body)
	if !slices.Contains(order, shopKey) || !slices.Contains(order, notesKey) {
		t.Fatalf("rows %q, want shop's and notes' apps", order)
	}
	addr := "https://shop." + w.shop.Sqid + "." + appsTestDomain
	shop := rows[shopKey]
	for _, want := range []string{
		`<a class="rst-nm" href="` + opAppHref(w.shop.Sqid, "shop") + `">shop</a>`,
		`<a href="` + opAccountHref(w.shop.Sqid) + `">shop</a>`,
		`<a href="` + addr + `" target="_blank" rel="noopener" co-ext>shop.` + w.shop.Sqid + "." + appsTestDomain + `</a>`,
		`<span rst-status rst-tone="positive">` + appsStateDeployed + `</span>`,
		">Made v2 live</span>",
		fmt.Sprintf(appsDeployBy, "ann@example.com"),
	} {
		if !strings.Contains(shop, want) {
			t.Errorf("shop's row has no %s:\n%s", want, shop)
		}
	}
	if got := opAppHref(w.shop.Sqid, "shop"); got != "/fleet/apps?account="+w.shop.Sqid+"&q=shop#app-"+w.shop.Sqid+"-shop" {
		t.Errorf("opAppHref = %q", got)
	}
	// The phone's address line is the same link, a sibling of the name's.
	if strings.Count(shop, `href="`+addr+`"`) != 2 || !strings.Contains(shop, `</a><small co-phone><a href="`+addr+`"`) {
		t.Errorf("shop's row has no phone address line:\n%s", shop)
	}
	if strings.Contains(body, `href="/a/`) {
		t.Error("the page links into /a/")
	}
	// No filter line without ?account.
	if strings.Contains(body, appsFilterClear) {
		t.Error("the filter line shows with no account filter")
	}
	if body := acctGet(t, fx, w.c, "/fleet/apps?q=zzz"); !strings.Contains(body, appsNoMatch) {
		t.Errorf("?q=zzz has no %q", appsNoMatch)
	}
}

func TestOpAppsAccountFilter(t *testing.T) {
	fx := newConsoleFixture(t)
	w := appsWorld(t, fx)
	body := acctGet(t, fx, w.c, "/fleet/apps?account="+w.shop.Sqid)
	if order, _ := appsRows(body); !slices.Equal(order, []string{w.shop.Sqid + "-shop"}) {
		t.Errorf("?account=shop: rows %q, want shop's app only", order)
	}
	if want := `<p co-note>` + fmt.Sprintf(appsFilter, "shop") + ` <a href="/fleet/apps">` + appsFilterClear + `</a></p>`; !strings.Contains(body, want) {
		t.Errorf("no %s in:\n%s", want, body)
	}
	// The search and the Sort by tabs carry the account across.
	for _, want := range []string{
		`<input type="hidden" name="account" value="` + w.shop.Sqid + `">`,
		`href="/fleet/apps?account=` + w.shop.Sqid + `&sort=deploy"`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("?account=shop has no %s", want)
		}
	}
	// An account with no apps still names itself, over No apps match.
	drafts, err := fx.srv.mintAccount(t.Context(), "drafts", "cat@example.com")
	if err != nil {
		t.Fatal(err)
	}
	body = acctGet(t, fx, w.c, "/fleet/apps?account="+drafts.Sqid+"&sort=deploy")
	if order, _ := appsRows(body); len(order) != 0 {
		t.Errorf("drafts has no apps, yet rows %q", order)
	}
	for _, want := range []string{fmt.Sprintf(appsFilter, "drafts"), `<a href="/fleet/apps?sort=deploy">` + appsFilterClear + `</a>`, appsNoMatch} {
		if !strings.Contains(body, want) {
			t.Errorf("?account=drafts has no %s", want)
		}
	}
}

func TestOpAppsNoAddressUntilDeployed(t *testing.T) {
	fx := newConsoleFixture(t)
	w := appsWorld(t, fx)
	if _, err := fx.st.CreateAppIn(w.shop.ID, "drafts", "ann@example.com", w.now); err != nil {
		t.Fatal(err)
	}
	// A demo with a deploy has no address of its own either.
	if _, err := fx.st.CreateAppIn(w.shop.ID, "trial", "ann@example.com", w.now); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.db.Exec(`UPDATE apps SET demo_id = 'demo-1' WHERE account_id = ? AND app = 'trial'`, w.shop.ID); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.RecordActivity(w.shop.ID, "trial", "ann@example.com", Activity{Action: "promote", Detail: "promoted v1 to stable (cli)"}, w.now); err != nil {
		t.Fatal(err)
	}
	_, rows := appsRows(acctGet(t, fx, w.c, "/fleet/apps"))
	drafts := rows[w.shop.Sqid+"-drafts"]
	if !strings.Contains(drafts, `>`+appsStateNotDeployed+`</span>`) || strings.Contains(drafts, "https://") {
		t.Errorf("drafts' row:\n%s", drafts)
	}
	if !strings.Contains(drafts, `<small co-phone>`+acctNever+`</small>`) {
		t.Errorf("drafts' row has no %q under its state:\n%s", acctNever, drafts)
	}
	trial := rows[w.shop.Sqid+"-trial"]
	if !strings.Contains(trial, `>`+appsStateDemo+`</span>`) || strings.Contains(trial, "https://") ||
		!strings.Contains(trial, ">"+fmt.Sprintf(appsRelease, "v1", "stable")+"</span>") {
		t.Errorf("trial's row:\n%s", trial)
	}
}

func TestOpAppsSearchAndSort(t *testing.T) {
	fx := newConsoleFixture(t)
	w := appsWorld(t, fx)
	shopKey, notesKey := w.shop.Sqid+"-shop", w.notes.Sqid+"-notes"
	for _, tc := range []struct {
		path string
		want []string
	}{
		{"/fleet/apps?q=NOTE", []string{notesKey}},
		{"/fleet/apps?q=" + w.shop.Sqid, []string{shopKey}},
	} {
		if order, _ := appsRows(acctGet(t, fx, w.c, tc.path)); !slices.Equal(order, tc.want) {
			t.Errorf("%s: rows %q, want %q", tc.path, order, tc.want)
		}
	}
	// drafts is the newest app and never deployed; notes deploys last.
	if _, err := fx.st.CreateAppIn(w.shop.ID, "drafts", "ann@example.com", w.now); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.RecordActivity(w.notes.ID, "notes", "ben@example.com", Activity{Action: "rollback", Detail: "rolled back stable to v1"}, w.now.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	draftsKey := w.shop.Sqid + "-drafts"
	order, _ := appsRows(acctGet(t, fx, w.c, "/fleet/apps"))
	acctBefore(t, "newest", order, draftsKey, notesKey)
	acctBefore(t, "newest", order, draftsKey, shopKey)
	order, rows := appsRows(acctGet(t, fx, w.c, "/fleet/apps?sort=deploy"))
	acctBefore(t, "?sort=deploy", order, notesKey, shopKey)
	acctBefore(t, "?sort=deploy", order, shopKey, draftsKey)
	if r := rows[notesKey]; !strings.Contains(r, ">rolled back stable to v1</span>") {
		t.Errorf("notes' row has no rollback detail:\n%s", r)
	}
}

// A purged app's name can be taken again: the new app starts with no
// deploy, on both directory pages, until it deploys itself.
func TestOpAppsReusedNameStartsUndeployed(t *testing.T) {
	fx := newConsoleFixture(t)
	w := appsWorld(t, fx)
	if err := fx.st.TrashAppRow(w.notes.ID, "notes", w.now); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.PurgeAppRow(w.notes.ID, "notes"); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(w.notes.ID, "notes", "ben@example.com", w.now); err != nil {
		t.Fatal(err)
	}
	notesKey := w.notes.Sqid + "-notes"
	_, rows := appsRows(acctGet(t, fx, w.c, "/fleet/apps"))
	if r := rows[notesKey]; !strings.Contains(r, ">"+appsStateNotDeployed+"</span>") || strings.Contains(r, "Made v1 live") {
		t.Errorf("the new notes app shows its predecessor's deploy:\n%s", r)
	}
	_, accts := acctRows(acctGet(t, fx, w.c, "/fleet/accounts"))
	if r := accts[w.notes.Sqid]; !strings.Contains(r, fmt.Sprintf(acctAppsValue, 0, 1)) || !strings.Contains(r, acctNever) {
		t.Errorf("notes' account row counts the old app's deploy:\n%s", r)
	}
	// Its own deploy, on the second it was made, counts.
	if err := fx.st.RecordActivity(w.notes.ID, "notes", "ben@example.com", Activity{Action: "promote", Detail: "promoted v2 to stable"}, w.now); err != nil {
		t.Fatal(err)
	}
	_, rows = appsRows(acctGet(t, fx, w.c, "/fleet/apps"))
	if r := rows[notesKey]; !strings.Contains(r, ">"+appsStateDeployed+"</span>") || !strings.Contains(r, ">"+fmt.Sprintf(appsRelease, "v2", "stable")+"</span>") {
		t.Errorf("the new notes app's own deploy is missing:\n%s", r)
	}
	_, accts = acctRows(acctGet(t, fx, w.c, "/fleet/accounts"))
	if r := accts[w.notes.Sqid]; !strings.Contains(r, fmt.Sprintf(acctAppsValue, 1, 1)) {
		t.Errorf("notes' account row misses its app's own deploy:\n%s", r)
	}
}

func TestOpAppsMakesNoBucketRequests(t *testing.T) {
	fx, lat := newPerfFixture(t)
	w := appsWorld(t, fx)
	rec := recordS3(lat, nil)
	for _, path := range []string{"/fleet/apps", "/fleet/apps?sort=deploy", "/fleet/apps?account=" + w.shop.Sqid} {
		rec.reset()
		body := acctGet(t, fx, w.c, path)
		if order, _ := appsRows(body); len(order) == 0 {
			t.Errorf("%s lists nothing", path)
		}
		if reqs := rec.all(); len(reqs) != 0 {
			t.Errorf("%s made %d bucket requests: %+v", path, len(reqs), reqs)
		}
	}
}

func TestOpAppsOperatorOnly(t *testing.T) {
	fx := newConsoleFixture(t)
	seedOperatorWorld(t, fx)
	out := newBrowser(t)
	ghostStatus, _, ghost := get(t, out, fx.ts.URL+"/this-route-does-not-exist")
	if ghostStatus != http.StatusNotFound {
		t.Fatalf("sanity: missing route = %d", ghostStatus)
	}
	notOperator := newBrowser(t)
	fx.setUser("cat@example.com")
	signUp(t, fx, notOperator, "code-"+t.Name())
	for _, path := range []string{"/fleet/apps", "/fleet/apps?account=x&q=shop&sort=deploy"} {
		for who, c := range map[string]*http.Client{"signed out": out, "not an operator": notOperator} {
			if st, _, body := get(t, c, fx.ts.URL+path); st != ghostStatus || body != ghost {
				t.Errorf("%s %s = %d %q, want the missing-route 404", path, who, st, body)
			}
		}
	}
}

func TestOpAccountsAppsCellLinks(t *testing.T) {
	fx := newConsoleFixture(t)
	w := seedOperatorWorld(t, fx)
	_, rows := acctRows(acctGet(t, fx, w.c, "/fleet/accounts"))
	want := `<a href="/fleet/apps?account=` + w.shop.Sqid + `">` + fmt.Sprintf(acctAppsValue, 1, 1) + `</a>`
	if r := rows[w.shop.Sqid]; !strings.Contains(r, want) {
		t.Errorf("shop's Apps cell has no %s:\n%s", want, r)
	}
}

// TestOpAppsAccountScopedSearch: with ?account, q matches app names only, so
// an account whose own name contains q does not fill the page with its apps.
func TestOpAppsAccountScopedSearch(t *testing.T) {
	var rows []OperatorAppRow
	for i := 0; i < 60; i++ {
		rows = append(rows, OperatorAppRow{Sqid: "s1", AccountName: "shop", App: fmt.Sprintf("app%02d", i)})
	}
	rows = append(rows, OperatorAppRow{Sqid: "s1", AccountName: "shop", App: "shop"})
	got := appsFilterRows(rows, appsQuery{Account: "s1", Q: "shop"})
	if len(got) != 1 || got[0].App != "shop" {
		t.Errorf("account-scoped q=shop matched %d rows, want only the app shop", len(got))
	}
	if got := appsFilterRows(rows, appsQuery{Q: "shop"}); len(got) != len(rows) {
		t.Errorf("unscoped q still matches the account's name: %d of %d", len(got), len(rows))
	}
}

// TestOpAppsDeepLinkFindsItsRow: an app's own link (opAppHref) opens the
// page with its row first, whatever the sort, however many newer apps of
// the account have names holding its name.
func TestOpAppsDeepLinkFindsItsRow(t *testing.T) {
	fx := newConsoleFixture(t)
	w := appsWorld(t, fx)
	if _, err := fx.st.db.Exec(`UPDATE apps SET created_at = 1 WHERE app = 'shop'`); err != nil {
		t.Fatal(err)
	}
	for i := 0; i <= appsPageSize; i++ {
		app := fmt.Sprintf("shop-%d", i)
		if _, err := fx.st.CreateAppIn(w.shop.ID, app, "ann@example.com", w.now); err != nil {
			t.Fatal(err)
		}
		opMust(t, fx.st.RecordActivity(w.shop.ID, app, "ann@example.com", Activity{Action: "promote", Detail: "Made v1 live"}, w.now))
	}
	path, _, _ := strings.Cut(opAppHref(w.shop.Sqid, "shop"), "#")
	for _, p := range []string{path, path + "&sort=deploy", "/fleet/apps?q=shop"} {
		order, _ := appsRows(acctGet(t, fx, w.c, p))
		if len(order) != appsPageSize || order[0] != w.shop.Sqid+"-shop" {
			t.Errorf("%s: %d rows, want a full page starting with shop: %q", p, len(order), order)
		}
	}
}
