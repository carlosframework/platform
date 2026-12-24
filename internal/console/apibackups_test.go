package console

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/dbdoor"
	"github.com/carlosframework/platform/internal/dbreads"
	"github.com/carlosframework/platform/internal/dbverify"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/regionlabel"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/svcrole"
)

func backupsURL(fx *consoleFixture, app, host string) string {
	return fx.ts.URL + "/api/cli/apps/" + release.OpsAccount + "/" + app + "/instances/" + host + "/backups"
}

// untimedReplica is listedReplica with no times on its listing, which is
// what makes PositionAndHistory answer the position with history unknown.
type untimedReplica struct{ listedReplica }

func (r *untimedReplica) LTXFiles(ctx context.Context, level int, seek ltx.TXID, useMetadata bool) (ltx.FileIterator, error) {
	itr, err := r.listedReplica.LTXFiles(ctx, level, seek, useMetadata)
	if err != nil {
		return nil, err
	}
	defer itr.Close()
	var fs []*ltx.FileInfo
	for itr.Next() {
		f := *itr.Item()
		f.CreatedAt = time.Time{}
		fs = append(fs, &f)
	}
	return ltx.NewFileInfoSliceIterator(fs), nil
}

// backupsKeys is the sorted top-level key set of a JSON object, and the
// object itself.
func backupsKeys(t *testing.T, body string) ([]string, map[string]any) {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("not a JSON object: %s: %v", body, err)
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys, m
}

// TestAPIInstanceBackupsKeySets (P2-17): each class carries exactly its
// keys and no others, read as a member through the door itself.
func TestAPIInstanceBackupsKeySets(t *testing.T) {
	fx := dbFixture(t)
	here := fx.srv.cfg.Region // dbTestHost's record is homed here
	const untimed = "untimed.go.tito.io"
	onDisk := fx.srv.dbReplica
	fx.srv.dbReplica = rootReplica(func(ctx context.Context, prefix string) (replicaReader, error) {
		if prefix == "instances/"+untimed {
			return &untimedReplica{listedReplica{n: 2, at: time.Date(2026, 11, 11, 9, 0, 0, 0, time.UTC)}}, nil
		}
		res, err := onDisk(ctx, prefix, "", time.Time{})
		return res.Client, err
	})
	for _, rec := range []provision.Record{
		{Host: untimed, Region: here},
		{Host: "born-ha.go.tito.io", Region: here, HA: true},
		{Host: "awake.go.tito.io", Region: here, Hibernate: backupsNo()},
		{Host: "svc.go.tito.io", Region: here, Kind: "service"},
		{Host: "far.go.tito.io", Region: "uk"},
		{Host: "pool.go.tito.io", Region: here, Pool: "shared"},
		{Host: "fleet.go.tito.io", Region: "fleet/acme"},
		{Host: "empty.go.tito.io", Region: here},
	} {
		putDBRecord(t, fx.consoleFixture, rec)
	}
	fx.replicate(t, dbTestHost, 2)
	fx.replicate(t, "born-ha.go.tito.io", 1)

	far := regionlabel.ForCode("uk", fx.srv.regionHome(), fx.srv.regionNames()).Text
	for _, c := range []struct {
		host, class, reason, files string
		keys                       []string
	}{
		{dbTestHost, "replicated", "", "not_copied", []string{"class", "copied_to", "files", "history_from"}},
		{untimed, "replicated", "", "not_copied", []string{"class", "copied_to", "files"}},
		{"born-ha.go.tito.io", "replicated", "", "not_shown", []string{"class", "copied_to", "files", "history_from"}},
		{"awake.go.tito.io", "no_copy", "no_sleep", "not_copied", []string{"class", "files", "reason"}},
		{"svc.go.tito.io", "no_copy", "not_instance", "not_copied", []string{"class", "files", "reason"}},
		{"far.go.tito.io", "not_shown", "other_region", "not_copied", []string{"class", "files", "reason", "region"}},
		{"pool.go.tito.io", "not_shown", "pooled", "not_copied", []string{"class", "files", "reason"}},
		{"fleet.go.tito.io", "not_shown", "fleet", "not_copied", []string{"class", "files", "reason"}},
		{"empty.go.tito.io", "not_shown", "nothing_replicated", "not_copied", []string{"class", "files", "reason"}},
	} {
		t.Run(c.host, func(t *testing.T) {
			status, h, body := rawReq(t, http.MethodGet, backupsURL(fx.consoleFixture, "titogo", c.host), fx.member, "")
			if status != http.StatusOK || h.Get("Content-Type") != "application/json" {
				t.Fatalf("backups = %d %q %s, want 200 JSON", status, h.Get("Content-Type"), body)
			}
			keys, m := backupsKeys(t, body)
			if !slices.Equal(keys, c.keys) {
				t.Fatalf("keys = %v, want exactly %v: %s", keys, c.keys, body)
			}
			if m["class"] != c.class || m["files"] != c.files {
				t.Fatalf("class %v files %v, want %s and %s: %s", m["class"], m["files"], c.class, c.files, body)
			}
			if c.reason != "" && m["reason"] != c.reason {
				t.Fatalf("reason = %v, want %s", m["reason"], c.reason)
			}
			if c.reason == "other_region" && (m["region"] != far || far == "") {
				t.Fatalf("region = %v, want %q", m["region"], far)
			}
			if pos, ok := m["copied_to"]; ok {
				p, _ := pos.(map[string]any)
				pk := make([]string, 0, len(p))
				for k := range p {
					pk = append(pk, k)
				}
				sort.Strings(pk)
				if !slices.Equal(pk, []string{"transaction", "written_at"}) {
					t.Fatalf("copied_to keys = %v, want exactly transaction and written_at: %s", pk, body)
				}
				if _, err := time.Parse(time.RFC3339Nano, p["written_at"].(string)); err != nil {
					t.Fatalf("written_at %v is not Go's time encoding: %v", p["written_at"], err)
				}
			}
		})
	}
}

// backupsToken is serviceToken for every role, the two that are minted
// with a scope included: deploy with a rung, run with a command.
func backupsToken(t *testing.T, st *Store, accountID int64, name, app string, role svcrole.Role) string {
	t.Helper()
	var rungs []string
	var commands [][]string
	switch role {
	case svcrole.Deploy:
		rungs = []string{"edge"}
	case svcrole.Run:
		commands = [][]string{{"rake", "db:migrate"}}
	case svcrole.Moderator:
		return serviceToken(t, st, OpsAccountID, name, "", role) // the ops account's, never app-bound
	default:
		return serviceToken(t, st, accountID, name, app, role)
	}
	defer mintAsOwner(t, st, accountID, "paul@example.test")()
	tok, err := st.NewServicePrincipalScoped(accountID, name, app, role, rungs, commands, "paul@example.test", time.Now())
	if err != nil {
		t.Fatalf("mint %s %q: %v", role, name, err)
	}
	return tok
}

// TestAPIInstanceBackupsRoles (P-2): a member and the deploy, operate and
// admin credentials of the app read the door; every other role meets the
// role gate's 403 as cliGate writes it; a credential or member whose scope
// does not reach the app meets the instance gate's byte-identical 404.
func TestAPIInstanceBackupsRoles(t *testing.T) {
	fx := dbFixture(t)
	fx.replicate(t, dbTestHost, 1)
	u := backupsURL(fx.consoleFixture, "titogo", dbTestHost)
	if status, _, body := rawReq(t, http.MethodGet, u, fx.member, ""); status != http.StatusOK {
		t.Fatalf("member = %d %s, want 200", status, body)
	}

	for _, role := range []svcrole.Role{svcrole.Deploy, svcrole.Operate, svcrole.Admin} {
		tok := backupsToken(t, fx.st, OpsAccountID, "ok-"+string(role), "titogo", role)
		status, _, body := rawReq(t, http.MethodGet, u, tok, "")
		if status != http.StatusOK {
			t.Errorf("%s bound to titogo = %d %s, want 200", role, status, body)
			continue
		}
		if keys, m := backupsKeys(t, body); m["class"] != "replicated" || !slices.Contains(keys, "copied_to") {
			t.Errorf("%s bound to titogo = %s, want the replicated view", role, body)
		}
	}
	// An account-scoped operate or admin credential reaches every app of
	// its account, this one included.
	for _, role := range []svcrole.Role{svcrole.Operate, svcrole.Admin} {
		tok := serviceToken(t, fx.st, OpsAccountID, "acct-"+string(role), "", role)
		if status, _, body := rawReq(t, http.MethodGet, u, tok, ""); status != http.StatusOK {
			t.Errorf("account-scoped %s = %d %s, want 200", role, status, body)
		}
	}

	// Every other role: the role gate's 403, before the handler runs.
	for _, role := range svcrole.All() {
		if role == svcrole.Deploy || role == svcrole.Operate || role == svcrole.Admin {
			continue
		}
		var tok string
		if role == svcrole.Platform {
			tok = platformRoleToken(t, fx.st, "no-platform") // never app-bound, never ops's
		} else {
			tok = backupsToken(t, fx.st, OpsAccountID, "no-"+string(role), "titogo", role)
		}
		status, h, body := rawReq(t, http.MethodGet, u, tok, "")
		want := `{"error":"this credential holds role \"` + string(role) + `\"; this door needs one of [admin deploy operate]"}` + "\n"
		if status != http.StatusForbidden || h.Get("Content-Type") != "application/json" || body != want {
			t.Errorf("%s = %d %q %q, want 403 %q", role, status, h.Get("Content-Type"), body, want)
		}
	}

	// Scope refusals: the instance gate's byte-identical 404.
	nf := canonicalNotFound(t)
	if _, err := fx.st.CreateAppIn(OpsAccountID, "other", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, role := range []svcrole.Role{svcrole.Deploy, svcrole.Operate, svcrole.Admin} {
		tok := backupsToken(t, fx.st, OpsAccountID, "elsewhere-"+string(role), "other", role)
		status, h, body := rawReq(t, http.MethodGet, u, tok, "")
		assertNotFound(t, string(role)+" bound to another app", nf, status, h, body)
	}
	// A deploy credential is never app-less: the gate's app binding is
	// required for it at the mint.
	if _, err := fx.st.NewServicePrincipalScoped(OpsAccountID, "loose-deploy", "", svcrole.Deploy, []string{"edge"}, nil, "paul@example.test", time.Now()); !errors.Is(err, ErrAccountScopedDeploy) {
		t.Fatalf("app-less deploy mint = %v, want ErrAccountScopedDeploy", err)
	}
	otherID := testAccountID()
	if err := fx.st.CreateAccount(otherID, accountSqid(otherID), "other-account", "sam@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(otherID, "titogo", "sam@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, role := range []svcrole.Role{svcrole.Operate, svcrole.Admin} {
		for _, app := range []string{"", "titogo"} {
			tok := serviceToken(t, fx.st, otherID, "foreign-"+string(role)+app, app, role)
			status, h, body := rawReq(t, http.MethodGet, u, tok, "")
			assertNotFound(t, "another account's "+string(role)+" (app "+app+")", nf, status, h, body)
		}
	}
	if err := fx.st.AddMember(otherID, "bob@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	stranger := cliToken(t, fx.consoleFixture, "bob@keymail.dev", "code-backups-stranger")
	status, h, body := rawReq(t, http.MethodGet, u, stranger, "")
	assertNotFound(t, "another account's member", nf, status, h, body)
}

// TestAPIInstanceBackupsBadHostAndMissing: a host that cannot name a record
// and one that names none are the instance family's byte-identical 404.
func TestAPIInstanceBackupsBadHostAndMissing(t *testing.T) {
	fx := dbFixture(t)
	nf := canonicalNotFound(t)
	for name, host := range map[string]string{
		"bad shape":    "..%2f..%2fchannels",
		"unknown host": "nobody.go.tito.io",
	} {
		status, h, body := rawReq(t, http.MethodGet, backupsURL(fx.consoleFixture, "titogo", host), fx.member, "")
		assertNotFound(t, name, nf, status, h, body)
	}
	if n := fx.opens.Load(); n != 0 {
		t.Fatalf("dbReplica opened %d times for refused hosts", n)
	}
}

// TestAPIInstanceBackupsOtherRegion: an instance homed in another region is
// not_shown with that region's label, and `carlos db pull`'s forward for
// the same host is still admitted (spec §1, R2-2): the door's region rule
// is its own and never reaches db pull's path.
func TestAPIInstanceBackupsOtherRegion(t *testing.T) {
	fx := newDBFFixture(t, true)
	fx.srv.dbf.pickup = 200 * time.Millisecond
	status, _, body := rawReq(t, http.MethodGet, backupsURL(fx.consoleFixture, "shop", dbfHost), fx.member, "")
	if status != http.StatusOK {
		t.Fatalf("backups = %d %s", status, body)
	}
	var v struct {
		Class, Reason, Region, Files string
	}
	if err := json.Unmarshal([]byte(body), &v); err != nil {
		t.Fatal(err)
	}
	label := regionlabel.ForCode("uk", fx.srv.regionHome(), fx.srv.regionNames()).Text
	if v.Class != "not_shown" || v.Reason != "other_region" || v.Region != label || label == "" {
		t.Fatalf("backups = %s, want not_shown/other_region in %q", body, label)
	}

	// The list door still marks the host for forwarding...
	status, _, body = rawReq(t, http.MethodGet, fx.listURL(), fx.member, "")
	var mark dbdoor.ForwardBody
	if err := json.Unmarshal([]byte(body), &mark); err != nil || status != http.StatusConflict || mark.Forward != 1 ||
		!slices.Contains(mark.ForwardOps, dbreads.OpPull) {
		t.Fatalf("list door = %d %s, want the forward marker offering pull", status, body)
	}
	// ...and the forwarded pull is admitted, not refused for residency.
	key, err := dbreads.NewReplyKey()
	if err != nil {
		t.Fatal(err)
	}
	res := fx.openRead(t, dbfHost, fx.member, dbreads.ReadBody{Op: dbreads.OpPull, ReplyKey: dbreads.EncodeReplyKey(key.PublicKey())})
	if res.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(res.Body)
		res.Body.Close()
		t.Fatalf("forwarded pull = %d %s, want admitted", res.StatusCode, b)
	}
	lines := readLines(t, res.Body)
	res.Body.Close()
	if len(lines) == 0 || lines[0].Admitted == "" {
		t.Fatalf("forwarded pull lines %+v, want an admitted read", lines)
	}
}

// ---- last_test (member backups slice 2b, Task 4) ----------------------------

// ltVerdict is a decided verdict for rec's current identity (with no App,
// rec as putDBRecord writes it: titogo in the ops account), restored from
// this console's replica prefix for the host, reached at at.
func ltVerdict(t *testing.T, fx *consoleFixture, rec provision.Record, result string, at time.Time) dbverify.Verdict {
	t.Helper()
	if rec.App == "" {
		rec.App, rec.Account = "titogo", release.OpsAccount
	}
	inc, err := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	return dbverify.Verdict{
		Result:          result,
		Identity:        dbverify.Identity{Account: rec.Account, App: rec.App, Host: rec.Host, Region: rec.Region, Incarnation: inc},
		Prefix:          activator.HibernatePrefix(fx.srv.cfg.HibernatePrefix, rec.Host),
		BracketOpenedAt: at.Add(-time.Minute),
		VerifiedAt:      at,
		WrittenAt:       at.Add(-3 * time.Hour),
	}
}

// ltPublish writes box's restore-test record holding vs, checked now.
func ltPublish(t *testing.T, fx *consoleFixture, box string, vs ...dbverify.Verdict) {
	t.Helper()
	rec := &dbverify.Record{V: 2, Box: box, CheckedAt: time.Now(), Hosts: map[string]dbverify.Verdict{}}
	for _, v := range vs {
		rec.Hosts[v.Identity.Host] = v
	}
	if err := dbverify.Publish(context.Background(), fx.rel, rec); err != nil {
		t.Fatal(err)
	}
}

// ltReader starts a restore-test reader over the fixture's deployment
// store, as StartVerifyReader would, without its goroutine.
func ltReader(t *testing.T, fx *consoleFixture) *verifyReader {
	t.Helper()
	r := newVerifyReader(fx.rel, nil, time.Now)
	if err := r.start(context.Background()); err != nil {
		t.Fatal(err)
	}
	fx.srv.verify.Store(r)
	return r
}

// forgetVerifyAlertsReach drops verifyAlertsReach's cached answer.
func (s *Server) forgetVerifyAlertsReach() {
	s.verifyReach.mu.Lock()
	s.verifyReach.at = time.Time{}
	s.verifyReach.mu.Unlock()
}

// ltConfirmedEmail adds a confirmed operator email connector.
func ltConfirmedEmail(t *testing.T, st *Store) int64 {
	t.Helper()
	id := alertTestConnector(t, st, alertConnectorEmail)
	if err := st.ConfirmAlertConnector(id); err != nil {
		t.Fatal(err)
	}
	return id
}

// TestAPIInstanceBackupsLastTest (spec §12): through the real router and
// gate, as a member. A published passing test gives last_test with result,
// at and copy_written_at; a failing one carries operators_alerted only when
// a confirmed email connector and a sender exist; no record, an unaccepted
// verdict, a pooled or a fleet instance omit the key; an instance in
// another region still gets it; and the home region (Region "" on the
// record, in the verdict and in the console's config) is matched (R2-1).
func TestAPIInstanceBackupsLastTest(t *testing.T) {
	fx := dbFixture(t)
	if fx.srv.cfg.Region != "" {
		t.Fatalf("the fixture's console region is %q, want the home region \"\"", fx.srv.cfg.Region)
	}
	fx.srv.sendFederated, fx.srv.consoleMail = nil, nil
	const (
		failing  = "fail.go.tito.io"
		untested = "untested.go.tito.io"
		stranger = "stranger.go.tito.io"
		pooled   = "pool.go.tito.io"
		fleet    = "fleet.go.tito.io"
		far      = "far.go.tito.io"
	)
	recs := map[string]provision.Record{
		dbTestHost: {Host: dbTestHost},
		failing:    {Host: failing},
		untested:   {Host: untested},
		stranger:   {Host: stranger},
		pooled:     {Host: pooled, Pool: "shared"},
		fleet:      {Host: fleet, Region: "fleet/acme"},
		far:        {Host: far, Region: "uk"},
	}
	for h, rec := range recs {
		if h != dbTestHost {
			putDBRecord(t, fx.consoleFixture, rec)
		}
	}
	fx.replicate(t, dbTestHost, 2)
	fx.replicate(t, failing, 1)

	at := time.Now().Add(-2 * time.Hour).Truncate(time.Second).UTC()
	pass := ltVerdict(t, fx.consoleFixture, recs[dbTestHost], dbverify.ResultPassed, at)
	fail := ltVerdict(t, fx.consoleFixture, recs[failing], dbverify.ResultFailed, at)
	fail.WrittenAt = time.Time{} // no restored transaction: no copy_written_at
	wrong := ltVerdict(t, fx.consoleFixture, recs[stranger], dbverify.ResultPassed, at)
	wrong.Identity.Incarnation = "an-earlier-instance"
	farV := ltVerdict(t, fx.consoleFixture, recs[far], dbverify.ResultPassed, at)
	ltPublish(t, fx.consoleFixture, "box-lt-a", pass, fail, wrong, farV,
		ltVerdict(t, fx.consoleFixture, recs[pooled], dbverify.ResultPassed, at),
		ltVerdict(t, fx.consoleFixture, recs[fleet], dbverify.ResultFailed, at))
	ltReader(t, fx.consoleFixture)

	door := func(host string) map[string]any {
		t.Helper()
		status, _, body := rawReq(t, http.MethodGet, backupsURL(fx.consoleFixture, "titogo", host), fx.member, "")
		if status != http.StatusOK {
			t.Fatalf("%s: backups = %d %s", host, status, body)
		}
		_, m := backupsKeys(t, body)
		return m
	}
	lastTest := func(host string, keys []string) map[string]any {
		t.Helper()
		m := door(host)
		raw, ok := m["last_test"]
		if keys == nil {
			if ok {
				t.Fatalf("%s: last_test = %v, want the key omitted", host, raw)
			}
			return nil
		}
		lt, _ := raw.(map[string]any)
		got := make([]string, 0, len(lt))
		for k := range lt {
			got = append(got, k)
		}
		sort.Strings(got)
		if !slices.Equal(got, keys) {
			t.Fatalf("%s: last_test keys %v, want exactly %v: %v", host, got, keys, m)
		}
		if ts, err := time.Parse(time.RFC3339Nano, lt["at"].(string)); err != nil || !ts.Equal(at) {
			t.Fatalf("%s: at = %v (%v), want %s", host, lt["at"], err, at)
		}
		return lt
	}

	lt := lastTest(dbTestHost, []string{"at", "copy_written_at", "result"})
	if lt["result"] != "passed" {
		t.Fatalf("result = %v, want passed", lt["result"])
	}
	if w, err := time.Parse(time.RFC3339Nano, lt["copy_written_at"].(string)); err != nil || !w.Equal(pass.WrittenAt) {
		t.Fatalf("copy_written_at = %v, want %s", lt["copy_written_at"], pass.WrittenAt)
	}
	if lt := lastTest(failing, []string{"at", "result"}); lt["result"] != "failed" {
		t.Fatalf("failing: result = %v", lt["result"])
	}
	lastTest(untested, nil)
	lastTest(stranger, nil)
	lastTest(pooled, nil)
	lastTest(fleet, nil)
	if lt := lastTest(far, []string{"at", "copy_written_at", "result"}); lt["result"] != "passed" {
		t.Fatalf("another region: result = %v", lt["result"])
	}
	if m := door(far); m["class"] != "not_shown" || m["reason"] != "other_region" {
		t.Fatalf("another region: %v, want not_shown/other_region beside its test", m)
	}

	// A confirmed email connector with no sender: still no assurance.
	ltConfirmedEmail(t, fx.st)
	fx.srv.forgetVerifyAlertsReach()
	lastTest(failing, []string{"at", "result"})
	// With a sender it reaches an operator; a pass never says so.
	fx.srv.consoleMail = &fakeConsoleMail{ready: true}
	fx.srv.forgetVerifyAlertsReach()
	if lt := lastTest(failing, []string{"at", "operators_alerted", "result"}); lt["operators_alerted"] != true {
		t.Fatalf("operators_alerted = %v, want true", lt["operators_alerted"])
	}
	lastTest(dbTestHost, []string{"at", "copy_written_at", "result"})
}

// TestBackupsLastTestNotMemoised: the memo keeps the copy's position for
// five minutes, never the test. A test the reader reads between two door
// calls shows on the second, while the copy is not read again.
func TestBackupsLastTestNotMemoised(t *testing.T) {
	fx := dbFixture(t)
	fx.replicate(t, dbTestHost, 2)
	rec := provision.Record{Host: dbTestHost}
	first := time.Now().Add(-26 * time.Hour).Truncate(time.Second).UTC()
	ltPublish(t, fx.consoleFixture, "box-lt-m", ltVerdict(t, fx.consoleFixture, rec, dbverify.ResultPassed, first))
	r := ltReader(t, fx.consoleFixture)

	call := func() backupsView {
		t.Helper()
		status, _, body := rawReq(t, http.MethodGet, backupsURL(fx.consoleFixture, "titogo", dbTestHost), fx.member, "")
		if status != http.StatusOK {
			t.Fatalf("backups = %d %s", status, body)
		}
		var v backupsView
		if err := json.Unmarshal([]byte(body), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	v := call()
	if v.LastTest == nil || v.LastTest.Result != "passed" || !v.LastTest.At.Equal(first) {
		t.Fatalf("first call: last_test %+v, want the pass at %s", v.LastTest, first)
	}
	opens := fx.opens.Load()

	second := time.Now().Add(-time.Hour).Truncate(time.Second).UTC()
	ltPublish(t, fx.consoleFixture, "box-lt-m", ltVerdict(t, fx.consoleFixture, rec, dbverify.ResultFailed, second))
	r.relist(context.Background(), time.Now())
	v = call()
	if v.LastTest == nil || v.LastTest.Result != "failed" || !v.LastTest.At.Equal(second) {
		t.Fatalf("second call: last_test %+v, want the new failure at %s", v.LastTest, second)
	}
	if fx.opens.Load() != opens {
		t.Fatalf("the copy was read again (%d opens, then %d): the position should come from the memo", opens, fx.opens.Load())
	}
}

// TestBackupsDoorRacesReaderStart (R3-2, run with -race): the backups door
// called from several goroutines while StartVerifyReader publishes and
// starts the reader. No race; once the reader has loaded, the test shows.
func TestBackupsDoorRacesReaderStart(t *testing.T) {
	fx := dbFixture(t)
	fx.replicate(t, dbTestHost, 1)
	rec := provision.Record{Host: dbTestHost}
	ltPublish(t, fx.consoleFixture, "box-lt-r",
		ltVerdict(t, fx.consoleFixture, rec, dbverify.ResultFailed, time.Now().Add(-time.Hour).UTC()))
	full := rec
	full.App, full.Account = "titogo", release.OpsAccount
	yes := true
	full.Hibernate = &yes

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var stop atomic.Bool
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for !stop.Load() {
				v := fx.srv.backupsFor(ctx, full)
				if v.LastTest != nil && v.LastTest.Result != "failed" {
					t.Errorf("last_test %+v, want the failure", v.LastTest)
					return
				}
			}
		}()
	}
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; !stop.Load() && i < 50; i++ {
				status, _, body := rawReq(t, http.MethodGet, backupsURL(fx.consoleFixture, "titogo", dbTestHost), fx.member, "")
				if status != http.StatusOK {
					t.Errorf("backups = %d %s", status, body)
					return
				}
			}
		}()
	}
	fx.srv.StartVerifyReader(ctx, nil)
	deadline := time.Now().Add(10 * time.Second)
	for fx.srv.backupsFor(ctx, full).LastTest == nil {
		if time.Now().After(deadline) {
			stop.Store(true)
			wg.Wait()
			t.Fatal("the door never showed the test")
		}
		time.Sleep(5 * time.Millisecond)
	}
	stop.Store(true)
	wg.Wait()
}

// TestVerifyAlertsReach (R1-5, R2-2, B-4): "We've been alerted" is earned
// only by a confirmed email connector the verify_failed rule reaches, not
// suspended or unsubscribed, with a sender configured, on a console that
// runs the alert engine. Sealed kinds never count, seal key or not. Any
// store error is false. The answer is kept for a minute.
func TestVerifyAlertsReach(t *testing.T) {
	type setup struct {
		srv *Server
		st  *Store
	}
	fresh := func(t *testing.T) setup {
		t.Helper()
		st := openTestStore(t)
		srv, err := NewServer(Config{Releases: release.NewDirStore(t.TempDir())}, st)
		if err != nil {
			t.Fatal(err)
		}
		srv.sendFederated, srv.consoleMail = nil, &fakeConsoleMail{ready: true}
		return setup{srv, st}
	}
	sealed := func(t *testing.T, s setup, kind string, withKey bool) {
		t.Helper()
		id := alertTestConnector(t, s.st, kind)
		if err := s.st.ConfirmAlertConnector(id); err != nil {
			t.Fatal(err)
		}
		if withKey {
			seal, _, err := openConnectorSeal(filepath.Join(t.TempDir(), "alert-connectors.key"))
			if err != nil {
				t.Fatal(err)
			}
			s.srv.alertSeal.Store(seal)
		}
	}
	t0 := time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name string
		set  func(t *testing.T, s setup)
		want bool
	}{
		{"confirmed email and a mailer", func(t *testing.T, s setup) { ltConfirmedEmail(t, s.st) }, true},
		{"confirmed email and keymail only", func(t *testing.T, s setup) {
			ltConfirmedEmail(t, s.st)
			s.srv.consoleMail = nil
			s.srv.sendFederated = func(context.Context, string, string, string) (string, error) { return "", nil }
		}, true},
		{"no connector", func(t *testing.T, s setup) {}, false},
		{"confirmed email, no sender", func(t *testing.T, s setup) {
			ltConfirmedEmail(t, s.st)
			s.srv.consoleMail = nil
		}, false},
		{"unconfirmed email", func(t *testing.T, s setup) { alertTestConnector(t, s.st, alertConnectorEmail) }, false},
		{"webhook, no seal key", func(t *testing.T, s setup) { sealed(t, s, alertConnectorWebhook, false) }, false},
		{"webhook, seal key loaded", func(t *testing.T, s setup) { sealed(t, s, alertConnectorWebhook, true) }, false},
		{"slack, no seal key", func(t *testing.T, s setup) { sealed(t, s, alertConnectorSlack, false) }, false},
		{"slack, seal key loaded", func(t *testing.T, s setup) { sealed(t, s, alertConnectorSlack, true) }, false},
		{"rule disabled", func(t *testing.T, s setup) {
			ltConfirmedEmail(t, s.st)
			if err := s.st.SetAlertRule(alertScopeFleet, "verify_failed", alertRuleSetting{Enabled: false}); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"rule subscribed to a webhook only", func(t *testing.T, s setup) {
			ltConfirmedEmail(t, s.st)
			hook := alertTestConnector(t, s.st, alertConnectorWebhook)
			if err := s.st.ConfirmAlertConnector(hook); err != nil {
				t.Fatal(err)
			}
			if err := s.st.SetAlertRule(alertScopeFleet, "verify_failed", alertRuleSetting{Enabled: true, ConnectorIDs: []int64{hook}}); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"suspended email", func(t *testing.T, s setup) {
			id := ltConfirmedEmail(t, s.st)
			for _, at := range []time.Time{t0, t0.Add(alertSuspendAfter)} {
				if _, err := s.st.SetConnectorHealth(id, false, at); err != nil {
					t.Fatal(err)
				}
			}
		}, false},
		{"unsubscribed email", func(t *testing.T, s setup) {
			id := ltConfirmedEmail(t, s.st)
			if _, err := s.st.db.Exec(`INSERT INTO alert_meta (k, v) VALUES (?, ?)`, alertUnsubscribedMarker(id), "1"); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"one usable email beside a suspended one", func(t *testing.T, s setup) {
			id := ltConfirmedEmail(t, s.st)
			for _, at := range []time.Time{t0, t0.Add(alertSuspendAfter)} {
				if _, err := s.st.SetConnectorHealth(id, false, at); err != nil {
					t.Fatal(err)
				}
			}
			ltConfirmedEmail(t, s.st)
		}, true},
		// The store marks only sealed connectors for re-entry; an email
		// connector so marked (by hand, or a later store) still never counts.
		{"email needing re-entry", func(t *testing.T, s setup) {
			id := ltConfirmedEmail(t, s.st)
			if _, err := s.st.db.Exec(`UPDATE alert_connectors SET needs_reentry = 1 WHERE id = ?`, id); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"store error", func(t *testing.T, s setup) {
			ltConfirmedEmail(t, s.st)
			s.st.Close()
		}, false},
		// The rules read, the connectors not: still false.
		{"connector store error", func(t *testing.T, s setup) {
			ltConfirmedEmail(t, s.st)
			if _, err := s.st.db.Exec(`ALTER TABLE alert_connectors RENAME TO alert_connectors_gone`); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"host-claim console", func(t *testing.T, s setup) {
			ltConfirmedEmail(t, s.st)
			s.srv.cfg.HostClaim = true
		}, false},
		{"no deployment store", func(t *testing.T, s setup) {
			ltConfirmedEmail(t, s.st)
			s.srv.cfg.Releases = nil
		}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := fresh(t)
			c.set(t, s)
			if got := s.srv.verifyAlertsReach(); got != c.want {
				t.Fatalf("verifyAlertsReach = %v, want %v", got, c.want)
			}
		})
	}

	// Kept for a minute: a change inside it is not seen until it passes.
	s := fresh(t)
	ltConfirmedEmail(t, s.st)
	if !s.srv.verifyAlertsReach() {
		t.Fatal("want true")
	}
	s.srv.consoleMail = nil
	if !s.srv.verifyAlertsReach() {
		t.Fatal("the cached answer was not kept")
	}
	s.srv.verifyReach.mu.Lock()
	s.srv.verifyReach.at = s.srv.verifyReach.at.Add(-verifyAlertsReachTTL)
	s.srv.verifyReach.mu.Unlock()
	if s.srv.verifyAlertsReach() {
		t.Fatal("the cached answer outlived a minute")
	}
}
