package console

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/svcrole"
)

// plantUnboundRecord writes acct/app/version's promotion record the way a
// console before v0.44.2 did (#1684): signed by a scoped key under a key
// grant named grantName that names no account, minted at mintedAt and
// living ttl (a console's deploy grant lives deployGrantTTL). The grant is
// built by hand because MintKeyGrant no longer mints one without an
// account. The record is an edge promotion of the build's current
// manifest, dated a minute after the mint.
func plantUnboundRecord(t *testing.T, s release.Store, root ed25519.PrivateKey, acct, app, version, grantName string, mintedAt time.Time, ttl time.Duration) {
	t.Helper()
	ctx := context.Background()
	gpub, gpriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	sign := func(key ed25519.PrivateKey, v any) (string, string) {
		payload, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		b64 := base64.StdEncoding.EncodeToString(payload)
		return b64, base64.StdEncoding.EncodeToString(ed25519.Sign(key, []byte(b64)))
	}
	gPayload, gSig := sign(root, release.Grant{Schema: 1, Pub: base64.StdEncoding.EncodeToString(gpub),
		Rungs: []string{release.RungCanary, release.RungEdge}, Name: grantName,
		MintedAt: mintedAt.UTC(), ExpiresAt: mintedAt.UTC().Add(ttl)})
	m, _, err := s.Get(ctx, release.ManifestKey(acct, app, version))
	if err != nil {
		t.Fatal(err)
	}
	rPayload, rSig := sign(gpriv, release.PromotionRecord{Schema: 1, Account: acct, App: app, Version: version,
		ManifestDigest: release.ManifestDigest(m), Channel: "edge", Actor: "service:" + acct + "/" + grantName,
		At: mintedAt.UTC().Add(time.Minute)})
	wire, err := json.MarshalIndent(map[string]any{
		"payload": rPayload, "sig": rSig,
		"grant": map[string]string{"payload": gPayload, "sig": gSig},
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	key := release.PromotionRecordKey(acct, app, version)
	_, etag, _ := s.Get(ctx, key)
	if _, err := s.Put(ctx, key, wire, etag); err != nil {
		t.Fatal(err)
	}
	if _, err := release.ReadPromotionRecord(ctx, s, pubOf(root), acct, app, version); !errors.Is(err, release.ErrGrantUnbound) {
		t.Fatalf("control: planted %s/%s reads %v, want ErrGrantUnbound", app, version, err)
	}
}

func pubOf(k ed25519.PrivateKey) ed25519.PublicKey { return k.Public().(ed25519.PublicKey) }

// auditPromote writes the row the CLI promote door writes after a
// promote (apicli.go), under actor addr (service:<sqid>/<name> for a
// deploy credential, auditActor), at at.
func auditPromote(t *testing.T, st *Store, accountID int64, app, addr, version, channel string, at time.Time) {
	t.Helper()
	if err := st.RecordActivity(accountID, app, addr, Activity{Action: "promote", TargetType: "channel", Target: channel,
		Detail: "promoted " + version + " to " + channel + " (cli)"}, at); err != nil {
		t.Fatal(err)
	}
}

// mintCredentialAt mints a service credential whose row says it was
// created at created, and revokes it at revoked unless that is zero.
// Returns its bearer.
func mintCredentialAt(t *testing.T, st *Store, accountID int64, name, app string, role svcrole.Role, created, revoked time.Time) string {
	t.Helper()
	defer mintAsOwner(t, st, accountID, "paul@example.test")()
	var rungs []string
	if role == svcrole.Deploy {
		rungs = []string{release.RungCanary, release.RungEdge}
	}
	raw, err := st.NewServicePrincipalScoped(accountID, name, app, role, rungs, nil, "paul@example.test", created)
	if err != nil {
		t.Fatalf("NewServicePrincipal(%q): %v", name, err)
	}
	if !revoked.IsZero() {
		if err := st.RevokeServicePrincipal(accountID, name, revoked); err != nil {
			t.Fatal(err)
		}
	}
	return raw
}

// unboundFixture is newDigestsFixture (km in the ops account bab, v1 and
// v2 with root-signed records) plus v3..v9, each with a record signed under
// a grant that names no account, minted a day ago, and the credentials
// that make each grant pass or fail the console's check (#1684 rule 4):
//
//	v3  deploy.ci          ci: deploy, km, live since before the mint       bind
//	v4  deploy.old-ci      old-ci: deploy, revoked after the mint           bind
//	v5  deploy.late        late: deploy, created after the mint             not-deploy-credential
//	v6  deploy.gone        gone: deploy, revoked before the mint            not-deploy-credential
//	v7  deploy.pub         pub: publish, not deploy                         not-deploy-credential
//	v8  builder            not a deploy.<name> grant                        not-deploy-credential
//	v9  deploy.elsewhere   only another account holds "elsewhere"           not-deploy-credential
//	x1  deploy.ci          ci, but a 72-hour grant (a builder key's shape)  not-console-grant
//	x2  deploy.ci          ci, a console's grant, but no audit row          no-console-record
//
// Every line but x2 has the audit row the CLI promote door writes: a
// "promote" of the version to edge, a minute after the mint, under the
// credential's actor service:bab/<name> (auditActor; #1684 review rounds
// 1 and 2).
type unboundFixture struct {
	*digestsFixture
	deployToken string    // the bearer of bab's live deploy credential "ci"
	now         time.Time // the instant every credential and grant time is counted from
}

func newUnboundFixture(t *testing.T) *unboundFixture {
	t.Helper()
	fx := newDigestsFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	created, minted := now.Add(-48*time.Hour), now.Add(-24*time.Hour)
	ux := &unboundFixture{digestsFixture: fx, now: now}
	ux.deployToken = mintCredentialAt(t, fx.st, OpsAccountID, "ci", "km", svcrole.Deploy, created, time.Time{})
	mintCredentialAt(t, fx.st, OpsAccountID, "old-ci", "km", svcrole.Deploy, created, now.Add(-time.Hour))
	mintCredentialAt(t, fx.st, OpsAccountID, "late", "km", svcrole.Deploy, now.Add(-time.Hour), time.Time{})
	mintCredentialAt(t, fx.st, OpsAccountID, "gone", "km", svcrole.Deploy, created, now.Add(-30*time.Hour))
	mintCredentialAt(t, fx.st, OpsAccountID, "pub", "km", svcrole.Publish, created, time.Time{})
	otherID := testAccountID()
	if err := fx.st.CreateAccount(otherID, accountSqid(otherID), "other", "sam@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(otherID, "shop", "sam@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	mintCredentialAt(t, fx.st, otherID, "elsewhere", "shop", svcrole.Deploy, created, time.Time{})
	grants := map[string]string{"v3": "deploy.ci", "v4": "deploy.old-ci", "v5": "deploy.late", "v6": "deploy.gone",
		"v7": "deploy.pub", "v8": "builder", "v9": "deploy.elsewhere"}
	grants["x1"], grants["x2"] = "deploy.ci", "deploy.ci"
	for _, v := range []string{"v3", "v4", "v5", "v6", "v7", "v8", "v9", "x1", "x2"} {
		shipVersion(t, fx.consoleFixture, "km", v)
		ttl := deployGrantTTL
		if v == "x1" {
			ttl = 72 * time.Hour
		}
		plantUnboundRecord(t, fx.store, fx.priv, release.OpsAccount, "km", v, grants[v], minted, ttl)
		if v != "x2" {
			name := strings.TrimPrefix(grants[v], "deploy.")
			auditPromote(t, fx.st, OpsAccountID, "km", "service:bab/"+name, v, "edge", minted.Add(time.Minute))
		}
	}
	return ux
}

type unboundLineWire struct {
	Version       string    `json:"version"`
	Grant         string    `json:"grant"`
	GrantMintedAt time.Time `json:"grant_minted_at"`
	Channel       string    `json:"channel"`
	Skip          string    `json:"skip"`
	Result        string    `json:"result"`
	Reason        string    `json:"reason"`
	AuditMatch    bool      `json:"audit_match"`
}

type unboundPageWire struct {
	Lines []unboundLineWire `json:"lines"`
	Next  string            `json:"next"`
}

const unboundURL = "/api/cli/apps/bab/km/releases/unbound"

// unboundCall sends one GET (body nil) or POST of the unbound door and
// decodes the page; a non-200 fails the test.
func (fx *unboundFixture) unboundCall(t *testing.T, query string, body any) unboundPageWire {
	t.Helper()
	u := fx.ts.URL + unboundURL + query
	var st int
	var out string
	if body == nil {
		st, out = getRaw(t, u, fx.operator)
	} else {
		st, out = postRaw(t, u, body, fx.operator)
	}
	if st != http.StatusOK {
		t.Fatalf("%s: %d %s", u, st, out)
	}
	var p unboundPageWire
	if err := json.Unmarshal([]byte(out), &p); err != nil {
		t.Fatalf("page body %s: %v", out, err)
	}
	return p
}

// results flattens a page to version -> "result|reason".
func results(lines []unboundLineWire) map[string]string {
	got := map[string]string{}
	for _, l := range lines {
		got[l.Version] = l.Result + "|" + l.Reason
	}
	return got
}

func requireResults(t *testing.T, what string, lines []unboundLineWire, want map[string]string) {
	t.Helper()
	if got := results(lines); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("%s:\n got  %v\n want %v", what, got, want)
	}
}

func (fx *unboundFixture) authorizeRows(t *testing.T) []FeedRow {
	t.Helper()
	rows, err := fx.st.ActivityFeed(ActivityFilter{AccountID: OpsAccountID, Actions: []string{"authorize"}}, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

// unboundBothGrants names the fixture's two bindable grants, as an operator
// names them after the dry run.
var unboundBothGrants = []string{"deploy.ci", "deploy.old-ci"}

var unboundPlanWant = map[string]string{
	"v3": "bind|",
	"v4": "bind|",
	"v5": "skip|not-deploy-credential",
	"v6": "skip|not-deploy-credential",
	"v7": "skip|not-deploy-credential",
	"v8": "skip|not-deploy-credential",
	"v9": "skip|not-deploy-credential",
	"x1": "skip|not-console-grant",
	"x2": "skip|no-console-record",
}

// The GET is the dry run: each record a v0.44.2+ reader refuses, with its
// grant and the grant's mint time, says whether it would be bound. Only a
// grant naming one of this account's deploy credentials, live when the
// grant was minted, is bound (#1684 rule 4). It writes nothing.
func TestUnboundDoorListsWhatItWouldBind(t *testing.T) {
	fx := newUnboundFixture(t)
	p := fx.unboundCall(t, "", nil)
	if p.Next != "" {
		t.Fatalf("one page of 9 versions has next %q", p.Next)
	}
	requireResults(t, "dry run", p.Lines, unboundPlanWant)
	for _, l := range p.Lines {
		if l.Version == "v3" && (l.Grant != "deploy.ci" || l.Channel != "edge" || l.GrantMintedAt.IsZero()) {
			t.Fatalf("v3's line %+v lacks its grant, channel or mint time", l)
		}
	}
	if _, err := release.ReadPromotionRecord(context.Background(), fx.store, fx.pub, "bab", "km", "v3"); !errors.Is(err, release.ErrGrantUnbound) {
		t.Fatalf("the dry run bound v3: %v", err)
	}
	if rows := fx.authorizeRows(t); len(rows) != 0 {
		t.Fatalf("the dry run wrote activity: %+v", rows)
	}
}

// The POST binds exactly the lines the dry run said it would, writes one
// activity line for the page, and a second POST finds them bound.
func TestUnboundDoorBindsThenSaysAlready(t *testing.T) {
	fx := newUnboundFixture(t)
	ctx := context.Background()
	p := fx.unboundCall(t, "", map[string]any{"grants": unboundBothGrants})
	want := map[string]string{}
	for k, v := range unboundPlanWant {
		want[k] = strings.Replace(v, "bind|", "bound|", 1)
	}
	requireResults(t, "bind", p.Lines, want)
	for _, v := range []string{"v3", "v4"} {
		rec, err := release.ReadPromotionRecord(ctx, fx.store, fx.pub, "bab", "km", v)
		if err != nil || rec.Channel != "edge" || rec.Authorized {
			t.Fatalf("%s after the bind: %+v, %v", v, rec, err)
		}
	}
	for _, v := range []string{"v5", "v6", "v7", "v8", "v9"} {
		if _, err := release.ReadPromotionRecord(ctx, fx.store, fx.pub, "bab", "km", v); !errors.Is(err, release.ErrGrantUnbound) {
			t.Fatalf("%s, which fails the credential check, was bound: %v", v, err)
		}
	}
	rows := fx.authorizeRows(t)
	if len(rows) != 1 || !strings.Contains(rows[0].Detail, "bound 2 promotion records") || rows[0].App != "km" ||
		!strings.Contains(rows[0].Detail, ": v3, v4 (cli)") {
		t.Fatalf("activity after one binding POST: %+v", rows)
	}
	again := fx.unboundCall(t, "", map[string]any{"grants": unboundBothGrants})
	for _, l := range again.Lines {
		if l.Version == "v3" || l.Version == "v4" {
			t.Fatalf("a bound record is listed again: %+v", l)
		}
	}
	if rows := fx.authorizeRows(t); len(rows) != 1 {
		t.Fatalf("a POST that bound nothing wrote activity: %+v", rows)
	}
}

// A record that turns bound between the plan and the write (another
// operator's POST) is never bound twice: the console reports it as
// "already" (or as changed, since its bytes moved), and writes no activity
// line for a page that bound nothing itself.
func TestUnboundDoorDoesNotRebindARecordBoundMeanwhile(t *testing.T) {
	fx := newUnboundFixture(t)
	ctx := context.Background()
	lines, _, err := release.PlanRecordBinds(ctx, fx.store, fx.pub, "bab", "km", "", release.MaxRecordBindLimit)
	if err != nil {
		t.Fatal(err)
	}
	var v4 release.RecordBindLine
	for _, l := range lines {
		if l.Version == "v4" {
			v4 = l
		}
	}
	if v4.RecordDigest == "" {
		t.Fatalf("control: the plan has no record digest for v4: %+v", v4)
	}
	// The handler's plan reads v4's record, then its manifest; the other
	// operator's bind lands in between, before the handler's write.
	race := &bindRaceStore{Store: fx.store, version: "v4"}
	race.onManifest = func() {
		if _, err := release.RootSigner(fx.priv).BindRecord(ctx, fx.store, "bab", "km", "v4", v4.RecordDigest); err != nil {
			t.Error(err)
		}
	}
	fx.srv.cfg.Releases = race
	p := fx.unboundCall(t, "", map[string]any{"grants": []string{"deploy.old-ci"}})
	if got := results(p.Lines)["v4"]; got != "already|" && got != "skip|changed" {
		t.Fatalf("v4 bound between plan and write = %q, want already| or skip|changed", got)
	}
	if !race.done {
		t.Fatal("control: the race never ran")
	}
	if _, err := release.ReadPromotionRecord(ctx, fx.store, fx.pub, "bab", "km", "v4"); err != nil {
		t.Fatalf("v4 after the race: %v", err)
	}
	if rows := fx.authorizeRows(t); len(rows) != 0 {
		t.Fatalf("a POST that bound nothing itself wrote activity: %+v", rows)
	}
}

// bindRaceStore runs onManifest once, the first time the bind plan reads
// version's manifest: after the plan read its record, before the write.
type bindRaceStore struct {
	release.Store
	onManifest func()
	version    string
	done       bool
}

func (s *bindRaceStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if !s.done && key == release.ManifestKey("bab", "km", s.version) {
		s.done = true
		s.onManifest()
	}
	return s.Store.Get(ctx, key)
}

// The grants filter: a POST naming grants binds only lines under them; the
// rest are "not-requested". The GET takes the same filter as ?grant=.
func TestUnboundDoorBindsOnlyRequestedGrants(t *testing.T) {
	fx := newUnboundFixture(t)
	ctx := context.Background()
	dry := fx.unboundCall(t, "?grant=deploy.ci", nil)
	if got := results(dry.Lines); got["v3"] != "bind|" || got["v4"] != "skip|not-requested" {
		t.Fatalf("dry run filtered to deploy.ci: %v", got)
	}
	p := fx.unboundCall(t, "", map[string]any{"grants": []string{"deploy.ci"}})
	got := results(p.Lines)
	if got["v3"] != "bound|" || got["v4"] != "skip|not-requested" || got["v5"] != "skip|not-deploy-credential" {
		t.Fatalf("POST filtered to deploy.ci: %v", got)
	}
	if _, err := release.ReadPromotionRecord(ctx, fx.store, fx.pub, "bab", "km", "v4"); !errors.Is(err, release.ErrGrantUnbound) {
		t.Fatalf("v4, not requested, was bound: %v", err)
	}
}

// Paging: limit bounds a page, next is the cursor, and the pages together
// are the one-page answer. A bad limit or cursor is a 400.
func TestUnboundDoorPages(t *testing.T) {
	fx := newUnboundFixture(t)
	var all []unboundLineWire
	after, pages := "", 0
	for {
		p := fx.unboundCall(t, "?limit=2&after="+url.QueryEscape(after), nil)
		all = append(all, p.Lines...)
		pages++
		if p.Next == "" {
			break
		}
		if p.Next <= after || pages > 10 {
			t.Fatalf("cursor %q after %q", p.Next, after)
		}
		after = p.Next
	}
	if pages != 6 { // v1..v9, x1, x2: two versions a page
		t.Fatalf("%d pages, want 6", pages)
	}
	requireResults(t, "paged dry run", all, unboundPlanWant)
	var bound []string
	after = ""
	for {
		p := fx.unboundCall(t, "?limit=3&after="+url.QueryEscape(after), map[string]any{"grants": unboundBothGrants})
		for _, l := range p.Lines {
			if l.Result == "bound" {
				bound = append(bound, l.Version)
			}
		}
		if p.Next == "" {
			break
		}
		after = p.Next
	}
	if !slices.Equal(bound, []string{"v3", "v4"}) {
		t.Fatalf("paged POSTs bound %v", bound)
	}
	if rows := fx.authorizeRows(t); len(rows) != 2 {
		t.Fatalf("two binding pages wrote %d activity lines, want one each: %+v", len(rows), rows)
	}
	for _, q := range []string{"?limit=0", "?limit=501", "?limit=x", "?after=..%2Fx"} {
		if st, out := getRaw(t, fx.ts.URL+unboundURL+q, fx.operator); st != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", q, st, out)
		}
	}
}

// Operator-only and person-only, as authorize (R19, R20): a member who is
// not an operator gets the bare 404, and so does a service credential,
// the account's own deploy credential included. Nothing is bound.
func TestUnboundDoorRefusesMembersAndCredentials(t *testing.T) {
	fx := newUnboundFixture(t)
	for who, bearer := range map[string]string{
		"a plain member":                  fx.member,
		"a publish credential":            fx.serviceToken,
		"the account's deploy credential": fx.deployToken,
	} {
		u := fx.ts.URL + unboundURL
		if st, out := getRaw(t, u, bearer); st != http.StatusNotFound && st != http.StatusForbidden {
			t.Fatalf("%s read the unbound plan: %d %s", who, st, out)
		}
		if st, out := postRaw(t, u, map[string]any{}, bearer); st != http.StatusNotFound && st != http.StatusForbidden {
			t.Fatalf("%s bound records: %d %s", who, st, out)
		}
	}
	if st, out := getRaw(t, fx.ts.URL+unboundURL, fx.member); strings.TrimSpace(out) != "404 page not found" {
		t.Fatalf("the member's refusal is not the bare 404: %d %s", st, out)
	}
	if _, err := release.ReadPromotionRecord(context.Background(), fx.store, fx.pub, "bab", "km", "v3"); !errors.Is(err, release.ErrGrantUnbound) {
		t.Fatalf("a refused caller bound v3: %v", err)
	}
}

// The POST draws once on the write budget per page, before any store work.
func TestUnboundDoorSpendsTheWriteBudget(t *testing.T) {
	fx := newUnboundFixture(t)
	fx.srv.cli.write = newRateLimiter(1, time.Minute)
	fx.unboundCall(t, "?grant=nothing", nil)
	fx.unboundCall(t, "", map[string]any{"grants": []string{"nothing"}})
	if st, out := postRaw(t, fx.ts.URL+unboundURL, map[string]any{"grants": unboundBothGrants}, fx.operator); st != http.StatusTooManyRequests {
		t.Fatalf("second POST over the budget: %d %s", st, out)
	}
	if _, err := release.ReadPromotionRecord(context.Background(), fx.store, fx.pub, "bab", "km", "v3"); !errors.Is(err, release.ErrGrantUnbound) {
		t.Fatalf("a POST over the budget bound v3: %v", err)
	}
}

// A console with no release key cannot bind, and says so.
func TestUnboundDoorNeedsTheKey(t *testing.T) {
	fx := newUnboundFixture(t)
	fx.srv.cfg.Key = nil
	st, out := postRaw(t, fx.ts.URL+unboundURL, map[string]any{"grants": unboundBothGrants}, fx.operator)
	if st != http.StatusServiceUnavailable {
		t.Fatalf("POST with no key: %d %s", st, out)
	}
}

// DeployCredentialLiveAt is rule 4's lookup: a deploy credential of this
// account, for this app or account-wide, created at or before the time and
// not revoked before it. A revoked row is a tombstone and still counts for
// a time it was live.
func TestDeployCredentialLiveAt(t *testing.T) {
	fx := newUnboundFixture(t)
	ctx := context.Background()
	now := fx.now
	minted := now.Add(-24 * time.Hour)
	for _, c := range []struct {
		acct      int64
		app, name string
		at        time.Time
		want      bool
	}{
		{OpsAccountID, "km", "ci", minted, true},
		{OpsAccountID, "km", "ci", now.Add(-48 * time.Hour), true}, // created at exactly that second
		{OpsAccountID, "km", "ci", now.Add(-49 * time.Hour), false},
		{OpsAccountID, "other-app", "ci", minted, false},
		{OpsAccountID, "km", "old-ci", minted, true},
		{OpsAccountID, "km", "old-ci", now.Add(-time.Hour), true}, // revoked at exactly that second
		{OpsAccountID, "km", "old-ci", now, false},
		{OpsAccountID, "km", "late", minted, false},
		{OpsAccountID, "km", "gone", minted, false},
		{OpsAccountID, "km", "pub", minted, false},
		{OpsAccountID, "km", "elsewhere", minted, false},
		{OpsAccountID, "km", "", minted, false},
	} {
		got, err := fx.st.DeployCredentialLiveAt(ctx, c.acct, c.app, c.name, c.at)
		if err != nil || got != c.want {
			t.Errorf("DeployCredentialLiveAt(%d, %q, %q, %s) = %v, %v; want %v", c.acct, c.app, c.name, c.at, got, err, c.want)
		}
	}
}

// DeployPromoteAudited finds the console's own row for the promote a grant
// was minted for, and nothing near it (#1684 review round 1): the fixture
// writes v3's row a minute after the mint, by the credentials' minter.
func TestDeployPromoteAudited(t *testing.T) {
	fx := newUnboundFixture(t)
	ctx := context.Background()
	minted := fx.now.Add(-24 * time.Hour)
	expires := minted.Add(deployGrantTTL)
	auditPromote(t, fx.st, OpsAccountID, "km", "service:bab/pub", "y1", "edge", minted.Add(time.Minute))
	auditPromote(t, fx.st, OpsAccountID, "km", "service:bab/ci", "y2", "edge", expires.Add(2*time.Minute))
	auditPromote(t, fx.st, OpsAccountID, "km", "service:bab/ci", "y3", "edge", minted.Add(-time.Second))
	auditPromote(t, fx.st, OpsAccountID, "km", "paul@example.test", "y4", "edge", minted.Add(time.Minute))
	auditPromote(t, fx.st, OpsAccountID, "km", "service:bab/old-ci", "y5", "edge", minted.Add(time.Minute))
	for _, c := range []struct {
		name, sqid, app, cred, version, channel string
		want                                    bool
	}{
		{"the row", "bab", "km", "ci", "v3", "edge", true},
		{"another channel", "bab", "km", "ci", "v3", "beta", false},
		{"another version", "bab", "km", "ci", "v99", "edge", false},
		{"another app", "bab", "other", "ci", "v3", "edge", false},
		{"another sqid", "cdf", "km", "ci", "v3", "edge", false},
		{"no sqid", "", "km", "ci", "v3", "edge", false},
		{"a credential not live at the mint", "bab", "km", "late", "v3", "edge", false},
		{"no name", "bab", "km", "", "v3", "edge", false},
		{"a row by another credential", "bab", "km", "ci", "y5", "edge", false},
		{"a row by a non-deploy credential of that name", "bab", "km", "pub", "y1", "edge", false},
		{"a row by the minter's own address", "bab", "km", "ci", "y4", "edge", false},
		{"a row after the grant's end", "bab", "km", "ci", "y2", "edge", false},
		{"a row before the mint", "bab", "km", "ci", "y3", "edge", false},
	} {
		got, err := fx.st.DeployPromoteAudited(ctx, OpsAccountID, c.sqid, c.app, c.cred, c.version, c.channel, minted, expires)
		if err != nil || got != c.want {
			t.Errorf("%s: DeployPromoteAudited = %v, %v; want %v", c.name, got, err, c.want)
		}
	}
}

// A POST must name the grants it binds (Paul's ruling A): with none, it is
// refused before anything is read or written.
func TestUnboundDoorPostNeedsNamedGrants(t *testing.T) {
	fx := newUnboundFixture(t)
	for _, body := range []any{map[string]any{}, map[string]any{"grants": []string{}}} {
		if st, out := postRaw(t, fx.ts.URL+unboundURL, body, fx.operator); st != http.StatusBadRequest {
			t.Fatalf("POST %v = %d %s, want 400", body, st, out)
		}
	}
	if _, err := release.ReadPromotionRecord(context.Background(), fx.store, fx.pub, "bab", "km", "v3"); !errors.Is(err, release.ErrGrantUnbound) {
		t.Fatalf("a POST naming no grant bound v3: %v", err)
	}
}

// End to end through the real promote door (review round 2, Fable P1-1):
// a deploy credential's promote writes its record and its audit row as
// the console does, the record is then re-signed under the account-less
// grant a console before v0.44.2 would have used (same payload, a
// 5-minute deploy.ci grant minted at the promote), and the unbound door's
// dry run shows the audit match and the POST binds it. The member's own
// promote of v2, re-signed the same way, has no service audit row and is
// listed, never bound.
func TestUnboundDoorBindsARealDeployPromote(t *testing.T) {
	fx, person, deploy := deployFixture(t)
	ctx := context.Background()
	if st, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/hello/promote", map[string]any{"version": "v1", "channel": "edge"}, deploy); st != http.StatusOK || str(t, out, "result") != "promoted" {
		t.Fatalf("deploy promote = %d %v", st, out)
	}
	if st, out := postJSON(t, fx.ts.URL+"/api/cli/apps/bab/hello/promote", map[string]any{"version": "v2", "channel": "edge"}, person); st != http.StatusOK {
		t.Fatalf("member promote = %d %v", st, out)
	}
	for _, v := range []string{"v1", "v2"} {
		resignUnbound(t, fx.rel, fx.priv, "bab", "hello", v, "deploy.ci")
	}
	u := fx.ts.URL + "/api/cli/apps/bab/hello/releases/unbound"
	st, out := getRaw(t, u, person)
	if st != http.StatusOK {
		t.Fatalf("dry run = %d %s", st, out)
	}
	var dry unboundPageWire
	if err := json.Unmarshal([]byte(out), &dry); err != nil {
		t.Fatal(err)
	}
	byVersion := map[string]unboundLineWire{}
	for _, l := range dry.Lines {
		byVersion[l.Version] = l
	}
	if l := byVersion["v1"]; l.Result != "bind" || !l.AuditMatch || l.Grant != "deploy.ci" {
		t.Fatalf("v1 (the credential's promote) in the dry run = %+v, want bind with an audit match", l)
	}
	if l := byVersion["v2"]; l.Result != "skip" || l.Reason != "no-console-record" || l.AuditMatch {
		t.Fatalf("v2 (the member's own promote) in the dry run = %+v, want skip no-console-record", l)
	}
	st, out = postRaw(t, u, map[string]any{"grants": []string{"deploy.ci"}}, person)
	if st != http.StatusOK {
		t.Fatalf("bind = %d %s", st, out)
	}
	if _, err := release.ReadPromotionRecord(ctx, fx.rel, fx.pub, "bab", "hello", "v1"); err != nil {
		t.Fatalf("v1 after the bind: %v", err)
	}
	if _, err := release.ReadPromotionRecord(ctx, fx.rel, fx.pub, "bab", "hello", "v2"); !errors.Is(err, release.ErrGrantUnbound) {
		t.Fatalf("v2 after the bind = %v, want still unbound", err)
	}
}

// resignUnbound re-signs acct/app/version's promotion record, its payload
// unchanged, under a fresh 5-minute key grant named grantName that names
// no account, minted at the record's own time: what a console before
// v0.44.2 wrote for the same promote.
func resignUnbound(t *testing.T, s release.Store, root ed25519.PrivateKey, acct, app, version, grantName string) {
	t.Helper()
	ctx := context.Background()
	key := release.PromotionRecordKey(acct, app, version)
	raw, etag, err := s.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	var w struct {
		Payload string `json:"payload"`
	}
	if err := json.Unmarshal(raw, &w); err != nil {
		t.Fatal(err)
	}
	pl, err := base64.StdEncoding.DecodeString(w.Payload)
	if err != nil {
		t.Fatal(err)
	}
	var rec release.PromotionRecord
	if err := json.Unmarshal(pl, &rec); err != nil {
		t.Fatal(err)
	}
	gpub, gpriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	gPayload, err := json.MarshalIndent(release.Grant{Schema: 1, Pub: base64.StdEncoding.EncodeToString(gpub),
		Rungs: []string{release.RungCanary, release.RungEdge}, Name: grantName,
		MintedAt: rec.At.UTC(), ExpiresAt: rec.At.UTC().Add(deployGrantTTL)}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	gB64 := base64.StdEncoding.EncodeToString(gPayload)
	wire, err := json.MarshalIndent(map[string]any{
		"payload": w.Payload, "sig": base64.StdEncoding.EncodeToString(ed25519.Sign(gpriv, []byte(w.Payload))),
		"grant": map[string]string{"payload": gB64, "sig": base64.StdEncoding.EncodeToString(ed25519.Sign(root, []byte(gB64)))},
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, key, wire, etag); err != nil {
		t.Fatal(err)
	}
	if _, err := release.ReadPromotionRecord(ctx, s, pubOf(root), acct, app, version); !errors.Is(err, release.ErrGrantUnbound) {
		t.Fatalf("control: re-signed %s/%s reads %v, want ErrGrantUnbound", app, version, err)
	}
}

// A page whose store is slow ends at the door's deadline, inside the CLI's
// 30-second client: it answers 200 with its unreached lines as "error",
// binds nothing it did not finish, and writes no activity line (review
// round 3, Astra P2-1).
func TestUnboundDoorEndsASlowPageAtItsDeadline(t *testing.T) {
	fx := newUnboundFixture(t)
	old := unboundPageDeadline
	unboundPageDeadline = 300 * time.Millisecond
	t.Cleanup(func() { unboundPageDeadline = old })
	fx.srv.cfg.Releases = slowRecordStore{Store: fx.store}
	start := time.Now()
	p := fx.unboundCall(t, "", map[string]any{"grants": unboundBothGrants})
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("the page took %s, past its deadline", took)
	}
	if got := results(p.Lines); got["v3"] != "skip|error" || got["v4"] != "skip|error" {
		t.Fatalf("a page past its deadline = %v, want v3 and v4 skip|error", got)
	}
	for _, v := range []string{"v3", "v4"} {
		if _, err := release.ReadPromotionRecord(context.Background(), fx.store, fx.pub, "bab", "km", v); !errors.Is(err, release.ErrGrantUnbound) {
			t.Fatalf("%s after a page past its deadline: %v", v, err)
		}
	}
	if rows := fx.authorizeRows(t); len(rows) != 0 {
		t.Fatalf("a page that bound nothing wrote activity: %+v", rows)
	}
}

// slowRecordStore is a bucket that honours its context, as S3 does, and
// whose promotion-record writes take longer than any page's deadline.
type slowRecordStore struct{ release.Store }

func (s slowRecordStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	return s.Store.Get(ctx, key)
}

func (s slowRecordStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if strings.Contains(key, "/promoted/") {
		<-ctx.Done()
		return "", ctx.Err()
	}
	return s.Store.Put(ctx, key, body, ifMatch)
}
