package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/svcrole"
)

const opDoor = "/api/cli/operator/"

// operatorDoors is every operator door.
var operatorDoors = []string{
	"GET /api/cli/operator/accounts/{account}",
	"GET /api/cli/operator/actions",
	"GET /api/cli/operator/actions/{id}",
	"GET /api/cli/operator/activity",
	"GET /api/cli/operator/people",
	"GET /api/cli/operator/people/{address}",
	"POST /api/cli/operator/accounts/{account}/apps/{app}/takedown",
	"POST /api/cli/operator/accounts/{account}/suspend",
	"POST /api/cli/operator/actions/{id}/restore",
	"POST /api/cli/operator/people/{address}/suspend",
}

// personDoor is the operator door no credential reaches: telling an owner
// is a person's decision.
const personDoor = "POST /api/cli/operator/actions/{id}/notice"

// TestModeratorDoors: the operator doors admit the moderator role and no
// other, Admin included, and moderator reaches no other door.
func TestModeratorDoors(t *testing.T) {
	s := usageFixture(t, true).srv
	var under, reach []string
	for pattern, set := range s.cliRoles {
		if pattern == personDoor {
			if got := set.Roles(); len(got) != 0 {
				t.Errorf("%s takes %v, want no role", pattern, got)
			}
			continue
		}
		if strings.Contains(pattern, operatorDoorPrefix) {
			under = append(under, pattern)
			if got := set.Roles(); !slices.Equal(got, []svcrole.Role{svcrole.Moderator}) {
				t.Errorf("%s takes %v, want [moderator]", pattern, got)
			}
		}
		if set.Permits(svcrole.Moderator) {
			reach = append(reach, pattern)
		}
	}
	slices.Sort(under)
	slices.Sort(reach)
	if !slices.Equal(under, operatorDoors) || !slices.Equal(reach, operatorDoors) {
		t.Errorf("under the prefix %v, moderator reaches %v, want both %v", under, reach, operatorDoors)
	}
}

// opFixture is a console whose paul@keymail.dev is a fleet operator, with
// that operator's token.
func opFixture(t *testing.T) (*consoleFixture, string) {
	t.Helper()
	fx := newConsoleFixture(t)
	tok := cliToken(t, fx, "paul@keymail.dev", "code-op-reader")
	if _, err := fx.st.db.Exec(`UPDATE users SET operator = 1 WHERE address = 'paul@keymail.dev'`); err != nil {
		t.Fatal(err)
	}
	return fx, tok
}

// moderatorToken mints a moderator whose minter stays an ops owner.
func moderatorToken(t *testing.T, st *Store) string {
	t.Helper()
	mustMintingOwner(t, st, OpsAccountID, modOwner)
	raw, err := st.NewServicePrincipal(OpsAccountID, "watcher", "", svcrole.Moderator, modOwner, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// opGet reads one operator door into out and wants 200.
func opGet(t *testing.T, fx *consoleFixture, tok, path string, out any) {
	t.Helper()
	status, body := getRaw(t, fx.ts.URL+opDoor+path, tok)
	if status != http.StatusOK {
		t.Fatalf("GET %s = %d %s", path, status, body)
	}
	if err := json.Unmarshal([]byte(body), out); err != nil {
		t.Fatalf("GET %s: %v in %s", path, err, body)
	}
}

func opAudit(t *testing.T, st *Store, account int64, app, who, action, detail string, at time.Time) {
	t.Helper()
	if _, err := st.db.Exec(`INSERT INTO audit (account_id, app, address, action, detail, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
		account, app, who, action, detail, at.Unix()); err != nil {
		t.Fatal(err)
	}
}

// TestOperatorDoorsGate: a fleet operator and a moderator read; no bearer
// is 401; anyone else, an ops admin credential and a moderator whose
// minter stopped being an ops owner included, gets an unknown door's bytes.
func TestOperatorDoorsGate(t *testing.T) {
	fx, op := opFixture(t)
	mod := moderatorToken(t, fx.st)
	stranger := cliToken(t, fx, "bill@keymail.dev", "code-op-stranger")
	admin := serviceToken(t, fx.st, OpsAccountID, "root", "", svcrole.Admin)
	_, ghost := getRaw(t, fx.ts.URL+"/api/cli/no-such-door", op)
	paths := []string{"people", "people/paul@keymail.dev", "accounts/" + fx.sqid, "activity"}
	refused := func(who, tok, path string) {
		t.Helper()
		if status, body := getRaw(t, fx.ts.URL+opDoor+path, tok); status != http.StatusNotFound || body != ghost {
			t.Errorf("%s at %s = %d %q, want 404 %q", who, path, status, body, ghost)
		}
	}
	for _, path := range paths {
		if status, _ := getRaw(t, fx.ts.URL+opDoor+path, ""); status != http.StatusUnauthorized {
			t.Errorf("no bearer at %s = %d, want 401", path, status)
		}
		for who, tok := range map[string]string{"operator": op, "moderator": mod} {
			res := cliGet(t, fx.ts.URL+opDoor+path, tok)
			res.Body.Close()
			if res.StatusCode != http.StatusOK || res.Header.Get("Cache-Control") != "no-store" {
				t.Errorf("%s at %s = %d (Cache-Control %q), want 200 no-store", who, path, res.StatusCode, res.Header.Get("Cache-Control"))
			}
		}
		refused("a stranger", stranger, path)
		refused("an admin credential", admin, path)
	}
	if _, err := fx.st.db.Exec(`UPDATE memberships SET role = 'member' WHERE account_id = ? AND address = ?`, OpsAccountID, modOwner); err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		refused("a moderator whose minter stepped down", mod, path)
	}
}

// TestOperatorPersonAndAccount: the two shapes, from both sides.
func TestOperatorPersonAndAccount(t *testing.T) {
	fx, op := opFixture(t)
	acct := planAccount(t, fx, 501)
	owner := "owner" + acct.Sqid + "@example.com"
	at := time.Now().Add(-time.Hour).Truncate(time.Second).UTC()
	opUser(t, fx.st, owner, at)
	for _, app := range []string{"shop", "blog"} {
		if _, err := fx.st.CreateAppIn(acct.ID, app, owner, at); err != nil {
			t.Fatal(err)
		}
	}
	opAudit(t, fx.st, acct.ID, "shop", owner, "promote", "promoted v7 to stable", at.Add(time.Minute))
	opAudit(t, fx.st, acct.ID, "blog", owner, "promote", "an earlier blog's", at.Add(-time.Hour))

	var p operatorPersonAnswer
	opGet(t, fx, op, "people/"+strings.ToUpper(owner), &p)
	if p.Untrusted.Address != owner || p.Joined.IsZero() || p.AppsCreated != 2 || len(p.Accounts) != 1 {
		t.Fatalf("person = %+v", p)
	}
	a := p.Accounts[0]
	if a.Account != acct.Sqid || a.Role != RoleOwner || a.Untrusted.Name == "" || len(a.Apps) != 2 {
		t.Fatalf("their account = %+v", a)
	}
	blog, shop := a.Apps[0], a.Apps[1]
	if blog.Untrusted.App != "blog" || blog.LastDeploy != nil || blog.Untrusted.Address != "" {
		t.Errorf("blog = %+v, want never deployed", blog)
	}
	if shop.Untrusted.App != "shop" || shop.LastDeploy == nil || !shop.LastDeploy.Equal(at.Add(time.Minute)) ||
		shop.Untrusted.LastDeployBy != owner || shop.Untrusted.LastRelease != opReleaseText("promoted v7 to stable") {
		t.Errorf("shop = %+v", shop)
	}

	var got operatorAccountAnswer
	opGet(t, fx, op, "accounts/"+acct.Sqid, &got)
	if got.Account != acct.Sqid || got.Deleted || got.Created.IsZero() || len(got.Apps) != 2 || len(got.Members) != 1 ||
		got.Members[0].Role != RoleOwner || got.Members[0].Untrusted.Address != owner {
		t.Errorf("account = %+v", got)
	}

	if _, err := fx.st.db.Exec(`UPDATE accounts SET deleted_at = 1 WHERE id = ?`, acct.ID); err != nil {
		t.Fatal(err)
	}
	opGet(t, fx, op, "accounts/"+acct.Sqid, &got)
	if !got.Deleted || len(got.Apps) != 0 {
		t.Errorf("deleted account = %+v", got)
	}
	// Their only account is gone: an empty list, never null.
	if _, body := getRaw(t, fx.ts.URL+opDoor+"people/"+owner, op); !strings.Contains(body, `"accounts":[]`) {
		t.Errorf("a person with no accounts = %s", body)
	}
	// Not found inside the gate says so, unlike the gate's own 404.
	for path, key := range map[string]string{"people/nobody@example.com": "err.person", "accounts/zzzz": "err.account"} {
		status, body := getRaw(t, fx.ts.URL+opDoor+path, op)
		if status != http.StatusNotFound || jsonField(t, body, "error") != operatorCopy[key] {
			t.Errorf("%s = %d %s, want 404 %q", path, status, body, operatorCopy[key])
		}
	}
}

// TestOperatorPeopleList: the filters, the count and the pages.
func TestOperatorPeopleList(t *testing.T) {
	fx, op := opFixture(t)
	now := time.Now().Truncate(time.Second)
	for _, a := range []string{"a@example.com", "b_x@example.com", "bzx@example.com", "c@notexample.com", "d@sub.example.com", "example.com@other.test"} {
		opUser(t, fx.st, a, now.Add(-48*time.Hour))
	}
	if _, err := fx.st.db.Exec(`UPDATE users SET address = 'A@Example.com' WHERE address = 'a@example.com'`); err != nil {
		t.Fatal(err)
	}
	list := func(query string) (operatorPeopleAnswer, []string) {
		t.Helper()
		var v operatorPeopleAnswer
		opGet(t, fx, op, "people?"+query, &v)
		var out []string
		for _, p := range v.People {
			out = append(out, p.Untrusted.Address)
		}
		slices.Sort(out)
		return v, out
	}
	if v, got := list("domain=example.com"); !slices.Equal(got, []string{"A@Example.com", "b_x@example.com", "bzx@example.com"}) || v.Total != 3 || v.Next != "" {
		t.Errorf("domain = %v total %d next %q", got, v.Total, v.Next)
	}
	if _, got := list("domain=example.com&q=b_x"); !slices.Equal(got, []string{"b_x@example.com"}) {
		t.Errorf("_ is not literal: %v", got)
	}
	if _, got := list("domain=" + url.QueryEscape("%")); len(got) != 0 {
		t.Errorf("%% is not literal: %v", got)
	}
	if _, got := list("q=example&since=" + fmt.Sprint(now.Add(-time.Hour).Unix())); len(got) != 0 {
		t.Errorf("since keeps %v", got)
	}

	// Pages, with someone joining between the two: a row may repeat, and
	// none is missed.
	for i := range operatorPeoplePageSize + 5 {
		opUser(t, fx.st, fmt.Sprintf("p%03d@page.test", i), now.Add(-time.Duration(i)*time.Minute))
	}
	first, page1 := list("domain=page.test")
	if len(page1) != operatorPeoplePageSize || first.Total != operatorPeoplePageSize+5 || first.Next == "" {
		t.Fatalf("page 1 = %d of %d, next %q", len(page1), first.Total, first.Next)
	}
	opUser(t, fx.st, "late@page.test", now.Add(time.Minute))
	second, page2 := list("domain=page.test&after=" + url.QueryEscape(first.Next))
	seen := map[string]bool{}
	for _, a := range append(page1, page2...) {
		seen[a] = true
	}
	if len(seen) != operatorPeoplePageSize+5 || second.Next != "" {
		t.Errorf("both pages hold %d people, want %d; next %q", len(seen), operatorPeoplePageSize+5, second.Next)
	}
}

// TestOperatorActivityList: each filter, the time cut and the pages.
func TestOperatorActivityList(t *testing.T) {
	fx, op := opFixture(t)
	acct := planAccount(t, fx, 501)
	now := time.Now().Truncate(time.Second)
	who := "maker@example.com"
	opAudit(t, fx.st, acct.ID, "shop", who, "rename", "old", now.Add(-48*time.Hour))
	opAudit(t, fx.st, acct.ID, "shop", who, "promote", "from 203.0.113.7", now.Add(-time.Hour))
	opAudit(t, fx.st, OpsAccountID, "kass", who, "rename", "new", now.Add(-time.Minute))
	list := func(query string) operatorActivityAnswer {
		t.Helper()
		var v operatorActivityAnswer
		opGet(t, fx, op, "activity?"+query, &v)
		return v
	}
	details := func(v operatorActivityAnswer) []string {
		var out []string
		for _, e := range v.Entries {
			out = append(out, e.Untrusted.Detail)
		}
		return out
	}
	w := "who=" + url.QueryEscape(who)
	masked := "from [ip address]"
	for query, want := range map[string][]string{
		w:                           {"new", masked, "old"},
		w + "&account=" + acct.Sqid: {masked, "old"},
		w + "&kind=deploys":         {masked},
		w + "&kind=other":           {"new", "old"},
		w + "&since=" + fmt.Sprint(now.Add(-24*time.Hour).Unix()): {"new", masked},
	} {
		if v := list(query); !slices.Equal(details(v), want) || v.Next != "" {
			t.Errorf("%s = %v next %q, want %v", query, details(v), v.Next, want)
		}
	}
	e := list(w + "&kind=deploys").Entries[0]
	if e.Account != acct.Sqid || e.Action != "promote" || e.Untrusted.Who != who || e.Untrusted.App != "shop" || !e.At.Equal(now.Add(-time.Hour)) {
		t.Errorf("entry = %+v", e)
	}
	for i := range operatorFeedPageSize {
		opAudit(t, fx.st, OpsAccountID, "kass", who, "rename", fmt.Sprint(i), now)
	}
	first := list(w)
	if len(first.Entries) != operatorFeedPageSize || first.Next == "" {
		t.Fatalf("page 1 = %d, next %q", len(first.Entries), first.Next)
	}
	if v := list(w + "&after=" + first.Next); !slices.Equal(details(v), []string{"new", masked, "old"}) || v.Next != "" {
		t.Errorf("page 2 = %v next %q", details(v), v.Next)
	}

	for query, want := range map[string]struct {
		status int
		key    string
	}{
		"activity?kind=nope":              {http.StatusBadRequest, "err.kind"},
		"activity?since=soon":             {http.StatusBadRequest, "err.since"},
		"activity?after=-1":               {http.StatusBadRequest, "err.after"},
		"activity?account=zzzz":           {http.StatusNotFound, "err.account"},
		"activity?who=nobody@example.com": {http.StatusNotFound, "err.person"},
		"activity?after=5.x":              {http.StatusBadRequest, "err.after"},
		"people?after=5.-1":               {http.StatusBadRequest, "err.after"},
		"people?since=-5":                 {http.StatusBadRequest, "err.since"},
		"people?after=x":                  {http.StatusBadRequest, "err.after"},
	} {
		status, body := getRaw(t, fx.ts.URL+opDoor+query, op)
		if status != want.status || jsonField(t, body, "error") != operatorCopy[want.key] {
			t.Errorf("%s = %d %s, want %d %q", query, status, body, want.status, operatorCopy[want.key])
		}
	}
}

// TestOperatorActivityTimesOutOfOrder: an audit row can be stored with a time
// earlier than the row before it, so a page is cut by each row's own time
// and none inside the window is lost behind one outside it.
func TestOperatorActivityTimesOutOfOrder(t *testing.T) {
	fx, op := opFixture(t)
	now := time.Now().Truncate(time.Second)
	who := "maker@example.com"
	in, out := now.Add(-time.Minute), now.Add(-time.Hour)
	add := func(detail string, at time.Time) {
		opAudit(t, fx.st, OpsAccountID, "kass", who, "rename", detail, at)
	}
	add("before the window", out)
	add("first", in)
	add("late write", out)
	for i := range operatorFeedPageSize - 1 {
		add(fmt.Sprint(i), in)
	}
	since := fmt.Sprint(now.Add(-10 * time.Minute).Unix())
	var one, two operatorActivityAnswer
	q := "activity?who=" + url.QueryEscape(who) + "&since=" + since
	opGet(t, fx, op, q, &one)
	if len(one.Entries) != operatorFeedPageSize || one.Entries[operatorFeedPageSize-1].Untrusted.Detail != "first" || one.Next != "" {
		t.Fatalf("page 1 = %d entries, next %q; want %d ending in \"first\" and no next", len(one.Entries), one.Next, operatorFeedPageSize)
	}
	add("newest", in)
	opGet(t, fx, op, q, &one)
	if one.Next == "" {
		t.Fatal("a matching row after the page, and no next")
	}
	opGet(t, fx, op, q+"&after="+url.QueryEscape(one.Next), &two)
	if len(two.Entries) != 1 || two.Entries[0].Untrusted.Detail != "first" || two.Next != "" {
		t.Errorf("page 2 = %+v", two)
	}
}

// TestOperatorActivityLeavesSettingsOut: a detail is returned only for the
// actions operatorDetailActions names. A change to a setting still shows,
// as its action and nothing of its value, and so does an action nobody has
// listed yet.
func TestOperatorActivityLeavesSettingsOut(t *testing.T) {
	fx, op := opFixture(t)
	who, now := "maker@example.com", time.Now()
	for _, action := range []string{"features", "app-policy", "rate-limit", "service-create", "run-start", "not-invented-yet"} {
		opAudit(t, fx.st, OpsAccountID, "kass", who, action, "zz-value", now)
	}
	for action := range operatorDetailActions {
		opAudit(t, fx.st, OpsAccountID, "kass", who, action, "about "+action, now)
	}
	var v operatorActivityAnswer
	opGet(t, fx, op, "activity?who="+url.QueryEscape(who), &v)
	if len(v.Entries) != 6+len(operatorDetailActions) {
		t.Fatalf("%d entries", len(v.Entries))
	}
	for _, e := range v.Entries {
		want := ""
		if operatorDetailActions[e.Action] {
			want = "about " + e.Action
		}
		if e.Untrusted.Detail != want {
			t.Errorf("%s says %q, want %q", e.Action, e.Untrusted.Detail, want)
		}
	}
}

// TestOperatorActivityOfAnOldSpelling: history under an address with
// capitals and no users row is found by that spelling, before the
// lower-cased one.
func TestOperatorActivityOfAnOldSpelling(t *testing.T) {
	fx, op := opFixture(t)
	opAudit(t, fx.st, OpsAccountID, "kass", "Ann@example.com", "rename", "old", time.Now())
	opAudit(t, fx.st, OpsAccountID, "kass", "bo@example.com", "rename", "bo", time.Now())
	opAudit(t, fx.st, OpsAccountID, "kass", "ann@example.com", "rename", "new", time.Now())
	for who, want := range map[string]string{"Ann@example.com": "old", "ann@example.com": "new", "ANN@example.com": "new", "Bo@example.com": "bo"} {
		var v operatorActivityAnswer
		opGet(t, fx, op, "activity?who="+url.QueryEscape(who), &v)
		if len(v.Entries) != 1 || v.Entries[0].Untrusted.Detail != want {
			t.Errorf("%s = %+v, want %q", who, v.Entries, want)
		}
	}
}

// TestOperatorReadsEndWithTheirRequest: a cancelled request stops the feed's
// own queries, with a since and without.
func TestOperatorReadsEndWithTheirRequest(t *testing.T) {
	fx, _ := opFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := fx.st.ActivityFeedSince(ctx, ActivityFilter{}, time.Time{}, 0, 10); !errors.Is(err, context.Canceled) {
		t.Errorf("no since: %v", err)
	}
	if _, err := fx.st.ActivityFeedSince(ctx, ActivityFilter{}, time.Now(), 0, 10); !errors.Is(err, context.Canceled) {
		t.Errorf("since: %v", err)
	}
	// The lookups before the feed end too.
	if _, err := fx.st.db.Exec(`INSERT INTO users (address, created_at) VALUES ('zed@example.com', 1000)`); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.srv.operatorActor(ctx, "zed@example.com"); !errors.Is(err, context.Canceled) {
		t.Errorf("person: %v", err)
	}
	if _, err := fx.st.OperatorAccountBySqidContext(ctx, fx.sqid); !errors.Is(err, context.Canceled) {
		t.Errorf("account: %v", err)
	}
}

// TestOperatorPeopleTotalMatchesThePage: people joining while the list is
// read never leave the total saying something else than the page.
func TestOperatorPeopleTotalMatchesThePage(t *testing.T) {
	fx, _ := opFixture(t)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
				if _, err := fx.st.db.Exec(`INSERT INTO users (address, created_at) VALUES (?, ?)`, fmt.Sprintf("r%d@page.test", i), 1000+i); err != nil {
					t.Errorf("join: %v", err)
					return
				}
			}
		}
	}()
	first, last := -1, 0
	for range 300 {
		rows, total, _, err := fx.st.OperatorPeople(t.Context(), OperatorPeopleFilter{Domain: "page.test"}, 0, 1<<30)
		if err != nil || total != len(rows) {
			t.Errorf("total %d with %d rows, %v", total, len(rows), err)
			break
		}
		if first < 0 {
			first = total
		}
		last = total
	}
	close(stop)
	<-done
	if last <= first {
		t.Errorf("nobody joined while the list was read: %d, then %d", first, last)
	}
}

// TestOperatorPagesKeepTheirWindow: the next page is cut where the first one
// was, whatever since comes with it: the CLI works --since out afresh each
// time it runs.
func TestOperatorPagesKeepTheirWindow(t *testing.T) {
	fx, op := opFixture(t)
	now := time.Now().Truncate(time.Second)
	who := "maker@example.com"
	edge := now.Add(-24 * time.Hour)
	opUser(t, fx.st, "edge@page.test", edge)
	opAudit(t, fx.st, OpsAccountID, "kass", who, "rename", "edge", edge)
	for i := range max(operatorFeedPageSize, operatorPeoplePageSize) {
		opUser(t, fx.st, fmt.Sprintf("p%03d@page.test", i), now)
		opAudit(t, fx.st, OpsAccountID, "kass", who, "rename", fmt.Sprint(i), now)
	}
	first, later := fmt.Sprint(edge.Unix()), fmt.Sprint(edge.Add(10*time.Minute).Unix())

	var a operatorActivityAnswer
	q := "activity?who=" + url.QueryEscape(who) + "&since="
	opGet(t, fx, op, q+first, &a)
	opGet(t, fx, op, q+later+"&after="+url.QueryEscape(a.Next), &a)
	if len(a.Entries) != 1 || a.Entries[0].Untrusted.Detail != "edge" || a.Next != "" {
		t.Errorf("activity page 2 = %+v", a)
	}

	var p operatorPeopleAnswer
	opGet(t, fx, op, "people?domain=page.test&since="+first, &p)
	opGet(t, fx, op, "people?domain=page.test&since="+later+"&after="+url.QueryEscape(p.Next), &p)
	if len(p.People) != 1 || p.People[0].Untrusted.Address != "edge@page.test" || p.Next != "" {
		t.Errorf("people page 2 = %+v", p)
	}
}

// TestOperatorPeopleMoreIsARow: whether more follow is read from the page's
// own query, one row past its end, never from the count.
func TestOperatorPeopleMoreIsARow(t *testing.T) {
	fx, _ := opFixture(t)
	now := time.Now()
	f := OperatorPeopleFilter{Domain: "page.test"}
	for i, want := range []bool{false, false, true} {
		opUser(t, fx.st, fmt.Sprintf("p%d@page.test", i), now)
		rows, total, more, err := fx.st.OperatorPeople(t.Context(), f, 0, 2)
		if err != nil || total != i+1 || len(rows) != min(i+1, 2) || more != want {
			t.Errorf("%d people: %d rows, total %d, more %v, %v", i+1, len(rows), total, more, err)
		}
	}
}

// opLeaks is every place in v where marker stands outside an "untrusted"
// object.
func opLeaks(v any, marker, path string) []string {
	var out []string
	switch v := v.(type) {
	case map[string]any:
		for k, x := range v {
			if strings.Contains(k, marker) {
				out = append(out, path+" key "+k)
			}
			if k != "untrusted" {
				out = append(out, opLeaks(x, marker, path+"."+k)...)
			}
		}
	case []any:
		for i, x := range v {
			out = append(out, opLeaks(x, marker, fmt.Sprintf("%s[%d]", path, i))...)
		}
	case string:
		if strings.Contains(v, marker) {
			out = append(out, path+" = "+v)
		}
	}
	return out
}

// TestOperatorDoorsMarkUntrusted: whatever a customer can choose is under
// "untrusted" and nowhere else, and no answer holds the address a CLI
// token was used from.
func TestOperatorDoorsMarkUntrusted(t *testing.T) {
	const marker, ip = "zz-marker", "203.0.113.7"
	fx, op := opFixture(t)
	acct := planAccount(t, fx, 501)
	person := marker + "@example.com"
	now := time.Now()
	opUser(t, fx.st, person, now)
	if _, err := fx.st.CreateAppIn(acct.ID, marker+"-app", person, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`UPDATE accounts SET name = 'zz-marker account' WHERE id = 501`,
		`INSERT INTO memberships (account_id, address, role, added_at) VALUES (501, 'zz-marker@example.com', 'member', 1)`,
		`UPDATE cli_tokens SET remote_addr = '203.0.113.7', label = 'zz-marker label'`,
	} {
		if _, err := fx.st.db.Exec(strings.ReplaceAll(q, "501", fmt.Sprint(acct.ID))); err != nil {
			t.Fatal(err)
		}
	}
	opAudit(t, fx.st, acct.ID, marker+"-app", "service:"+acct.Sqid+"/"+marker, "promote", marker+" from "+ip, now)
	hits := 0
	for _, path := range []string{"people", "people/" + person, "accounts/" + acct.Sqid, "activity"} {
		status, body := getRaw(t, fx.ts.URL+opDoor+path, op)
		if status != http.StatusOK {
			t.Fatalf("%s = %d %s", path, status, body)
		}
		var v any
		if err := json.Unmarshal([]byte(body), &v); err != nil {
			t.Fatal(err)
		}
		if leaks := opLeaks(v, marker, path); len(leaks) != 0 {
			t.Errorf("customer text outside untrusted: %v", leaks)
		}
		if strings.Contains(body, ip) {
			t.Errorf("%s names an IP address: %s", path, body)
		}
		hits += strings.Count(body, marker)
	}
	if hits < 10 {
		t.Errorf("the marker shows %d times; the fixture does not reach the answers", hits)
	}
}

func TestMaskIPs(t *testing.T) {
	const m = "[ip address]"
	for in, want := range map[string]string{
		"blocked 203.0.113.7.":              "blocked " + m + ".",
		"allow 203.0.113.0/24, 10.0.0.1:80": "allow " + m + ", " + m,
		"from [2001:db8::1]:443":            "from [" + m + "]:443",
		"203.0.113.1-203.0.113.9":           m + "-" + m,
		"promoted v1.2.3 to stable":         "promoted v1.2.3 to stable",
		"promoted v1.2.3.4 at 12:30:05":     "promoted v1.2.3.4 at 12:30:05",
		"Foo::Bar on shop.example.com":      "Foo::Bar on shop.example.com",
		"peer:203.0.113.7":                  "peer:" + m,
		"peer:203.0.113.7:80 up":            "peer:" + m + " up",
		"net:2001:db8::1/64":                "net:" + m,
		"":                                  "",
	} {
		if got := maskIPs(in); got != want {
			t.Errorf("maskIPs(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestOperatorAppsOfNamesOnlyThoseAccounts: other accounts' apps stay out,
// and so do deleted ones.
func TestOperatorAppsOfNamesOnlyThoseAccounts(t *testing.T) {
	fx := newConsoleFixture(t)
	a, b := planAccount(t, fx, 501), planAccount(t, fx, 502)
	for _, x := range []struct {
		id  int64
		app string
	}{{a.ID, "shop"}, {a.ID, "gone"}, {b.ID, "theirs"}} {
		if _, err := fx.st.CreateAppIn(x.id, x.app, "o@example.com", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := fx.st.db.Exec(`UPDATE apps SET deleted_at = 1 WHERE app = 'gone'`); err != nil {
		t.Fatal(err)
	}
	rows, err := fx.st.OperatorAppsOf(context.Background(), []int64{a.ID})
	if err != nil || len(rows) != 1 || rows[0].App != "shop" || rows[0].AccountID != a.ID || rows[0].Sqid != a.Sqid {
		t.Errorf("apps = %+v %v, want shop alone", rows, err)
	}
	if rows, err := fx.st.OperatorAppsOf(context.Background(), nil); err != nil || len(rows) != 0 {
		t.Errorf("no accounts = %+v %v", rows, err)
	}
}
