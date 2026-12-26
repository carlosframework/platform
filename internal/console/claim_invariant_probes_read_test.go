package console

// claim_invariant_probes_read_test.go is the probe table for every read: each
// is a valid request for a resource that exists (staged where the plain world
// has none), accepted only on the exact success status with the resource named
// in the answer. A read that comes back 404 because the id was made up, 401
// because the bearer was missing, or a redirect to sign-in is not coverage.

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/edgerules"
	"github.com/carlosframework/platform/internal/geo"
	"github.com/carlosframework/platform/internal/geoip"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/reqrec"
	"github.com/carlosframework/platform/internal/telemetry"
)

// claimPageRead is a browser GET of a page, the owner signed in.
func claimPageRead(setup func(*testing.T, *claimCase), path string, want ...string) claimProbe {
	return claimProbe{setup: setup, do: claimPageReply(path), body: want}
}

// claimAPIRead is the GET the CLI sends, as the owner's bearer.
func claimAPIRead(setup func(*testing.T, *claimCase), path string, want ...string) claimProbe {
	return claimProbe{setup: setup, do: claimGetAPI(path), body: want}
}

// claimRedirectRead is a GET whose answer is the one named redirect.
func claimRedirectRead(path string, status int, loc string) claimProbe {
	return claimProbe{do: claimPageReply(path), status: status, loc: loc}
}

// ---- the worlds reads need -------------------------------------------------------

func claimWorldInstance(t *testing.T, cx *claimCase) {
	t.Helper()
	cx.instanceWorld(t)
	cx.instance(t, `{"host":"acme.go.tito.io","region":"ie"}`)
}

func claimWorldFleet(t *testing.T, cx *claimCase) { t.Helper(); cx.fleet(t) }

// claimWorldDPAPDF is an acceptance in force for account bab and a fake PDF
// engine (dpapdfroute_test.go).
func claimWorldDPAPDF(t *testing.T, cx *claimCase) {
	t.Helper()
	docID, lhID := dpaWorld(t, cx.consoleFixture)
	dpaAcceptFor(t, cx.consoleFixture, docID, lhID)
	dpaPDFEngineFor(t, cx.consoleFixture)
}

// claimWorldLapse turns plans on and puts account bab on a lapse (plans 4d).
func claimWorldLapse(t *testing.T, cx *claimCase) {
	t.Helper()
	cx.srv.cfg.PlanCatalog = examplePlanCatalog(t)
	if _, err := cx.st.SetAccountPlan(OpsAccountID, "free", nil, PlanSourceOperator, nil, "r", "ops@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := cx.st.MarkLapse(OpsAccountID, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func claimWorldMove(t *testing.T, cx *claimCase) { t.Helper(); cx.movableInstance(t) }

func claimWorldAlias(t *testing.T, cx *claimCase) {
	t.Helper()
	cx.claimedAlias(t, "tickets.example.com")
}

func claimWorldDoorKey(t *testing.T, cx *claimCase) {
	t.Helper()
	cx.mustAPI(t, http.MethodPost, "/api/cli/apps/bab/titogo/door-keys", `{"label":"router"}`, http.StatusCreated)
}

// claimWorldPolicy stages an app policy for bab/titogo through its door,
// with the fake writer lease the claim case's Bucket needs.
func claimWorldPolicy(t *testing.T, cx *claimCase) {
	t.Helper()
	claimPolicyLease(cx)
	if st, _, out := rawReqHeader(t, http.MethodPut, cx.ts.URL+"/api/cli/apps/bab/titogo/policy", cx.bearer,
		`{"default_size":"small"}`, map[string]string{"If-None-Match": "*"}); st != http.StatusOK {
		t.Fatalf("stage the app policy = %d %s", st, out)
	}
}

func claimWorldLedger(t *testing.T, cx *claimCase) {
	t.Helper()
	cx.mustAPI(t, http.MethodPost, "/api/cli/apps/bab/titogo/ledgers/carbon/append", `{"payload":{"kg_central":1}}`, http.StatusOK)
}

func claimWorldSchedule(t *testing.T, cx *claimCase) {
	t.Helper()
	cx.mustAPI(t, http.MethodPost, "/api/cli/apps/bab/titogo/schedules", `{"name":"sync","every":"6h","path":"/jobs/sync"}`, http.StatusOK)
}

func claimWorldTag(t *testing.T, cx *claimCase) {
	t.Helper()
	body, err := json.Marshal(release.Tag{Schema: 1, Version: "0.1.0", Release: "v1", TaggedAt: time.Now().UTC(), Actor: claimFxOwner, Changelog: "census"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cx.rel.Put(context.Background(), release.TagKey("bab", "kass", "0.1.0"), body, ""); err != nil {
		t.Fatalf("stage a tag: %v", err)
	}
}

func claimWorldApply(t *testing.T, cx *claimCase) {
	t.Helper()
	cx.mustAPI(t, http.MethodPost, "/api/cli/accounts/bab/store/apply", `{"note":"census"}`, http.StatusOK)
}

func claimWorldGeoip(t *testing.T, cx *claimCase) {
	t.Helper()
	claimMustRunAlone(t, "claimWorldGeoip")
	withFixtureProbes(t)
	if _, err := cx.srv.geoip.Publish(context.Background(), bytes.NewReader(fixture(t, "GeoIP2-City-Test.mmdb")), geoipPublishOpts{Origin: "manual"}); err != nil {
		t.Fatalf("stage a published geoip database: %v", err)
	}
	if !cx.bucketHas(geoip.PointerKey) {
		t.Fatal("stage a published geoip database: no pointer")
	}
}

// claimWorldAlertLinks is an unconfirmed fleet email connector, census, and
// one alert link of each kind for it (the snooze for disk on box-1), their
// tokens and its id in vars.
func claimWorldAlertLinks(t *testing.T, cx *claimCase) {
	t.Helper()
	id, err := cx.st.AddAlertConnector(alertConnector{Scope: alertScopeFleet, Kind: alertConnectorEmail, Name: "census",
		TargetHint: "census@example.com"}, nil, "census@example.com")
	if err != nil {
		t.Fatal(err)
	}
	cx.vars["alertconn"] = itoa(id)
	for v, tok := range map[string]alertToken{
		"alertconfirm": {Action: alertTokenConfirm, Scope: alertScopeFleet, ConnectorID: id, ExpiresAt: time.Now().Add(alertConfirmLinkTTL)},
		"alertunsub":   {Action: alertTokenUnsubscribe, Scope: alertScopeFleet, ConnectorID: id},
		"alertsnooze":  {Action: alertTokenSnooze, Scope: alertScopeFleet, Rule: "disk", Subject: "box-1", ExpiresAt: time.Now().Add(alertSnoozeLinkTTL)},
	} {
		raw, err := cx.st.NewAlertToken(tok)
		if err != nil {
			t.Fatal(err)
		}
		cx.vars[v] = raw
	}
}

// claimAlertDoorRead is an alert link's page, opened by a browser with no
// session: the token in the path is the only credential.
func claimAlertDoorRead(path string, want ...string) claimProbe {
	return claimProbe{setup: claimWorldAlertLinks, body: want,
		do: func(t *testing.T, cx *claimCase) claimReply { return cx.pageReplyAs(t, newBrowser(t), path) }}
}

// claimWorldAlertIncident is one closed fleet incident, disk on box-1.
func claimWorldAlertIncident(t *testing.T, cx *claimCase) {
	t.Helper()
	now := time.Now()
	if err := cx.st.CommitAlertStep([]alertIncident{{Scope: alertScopeFleet, Rule: "disk", Level: "incident",
		OpenedAt: now.Add(-time.Hour), NotifyAt: now, ClosedAt: now, CloseReason: alertCloseCleared, Members: []string{"box-1"}}}, nil, nil); err != nil {
		t.Fatal(err)
	}
}

func claimInvitePageProbe() claimProbe {
	return claimProbe{
		setup: claimInviteWorld,
		do: func(t *testing.T, cx *claimCase) claimReply {
			// The invitation is kim's: its page is kim's own signed-in browser.
			cx.setUser("kim@keymail.dev")
			c := newBrowser(t)
			signUp(t, cx.consoleFixture, c, "code-claim-kim-page")
			return cx.pageReplyAs(t, c, "/invite/<invite>")
		},
		body: []string{"<h1>Join "},
	}
}

var claimReadProbes = map[string]claimProbe{
	"route GET /accounts": claimPageRead(nil, "/accounts", `id="index-title">Accounts</h1>`),
	// ---- methodless ----
	"route /api/economics/backhaul":    claimAPIRead(nil, "/api/economics/backhaul", `"period"`, `"accounts"`),
	"route /fleet/architecture":        claimPageRead(nil, "/fleet/architecture", "<h1>Architecture</h1>"),
	"route /fleet/billing":             claimPageRead(claimBillingWorld, "/fleet/billing", "<h1>"+billCopyRail+"</h1>"),
	"route /fleet/billing/accounts":    claimPageRead(claimBillingWorld, "/fleet/billing/accounts", "<h1>"+billCopyAccounts+"</h1>"),
	"route /fleet/billing/payments":    claimPageRead(claimBillingWorld, "/fleet/billing/payments", "<h1>"+billCopyPaymentsTitle+"</h1>"),
	"route /fleet/billing/sync/status": claimPageRead(claimBillingWorld, "/fleet/billing/sync/status", `"syncing":`),

	// ---- browser pages ----
	"route GET /a/{sqid}/apps/new":                    claimPageRead(nil, "/a/bab/apps/new", `action="/a/bab/apps/new"`),
	"route GET /a/{sqid}/apps/{app}":                  claimPageRead(nil, "/a/bab/apps/kass", "kass"),
	"route GET /a/{sqid}/apps/{app}/account-review":   claimPageRead(nil, "/a/bab/apps/kass/account-review", "kass"),
	"route GET /a/{sqid}/apps/{app}/icon/{hash}":      claimPageRead(claimSeedIcon, "/a/bab/apps/kass/icon/8f8cbb7dcf46e0bc", "png"),
	"route GET /a/{sqid}/apps/{app}/activity":         claimPageRead(nil, "/a/bab/apps/kass/activity", "kass"),
	"route GET /a/{sqid}/apps/{app}/analytics":        claimPageRead(nil, "/a/bab/apps/titogo/analytics", "titogo"),
	"route GET /a/{sqid}/apps/{app}/analytics/live":   claimPageRead(nil, "/a/bab/apps/titogo/analytics/live?view=tab", "titogo"),
	"route GET /a/{sqid}/apps/{app}/availability":     claimPageRead(nil, "/a/bab/apps/titogo/availability", "titogo"),
	"route GET /a/{sqid}/apps/{app}/deployments":      claimRedirectRead("/a/bab/apps/kass/deployments", http.StatusSeeOther, "/a/bab/apps/kass/releases"),
	"route GET /a/{sqid}/apps/{app}/errors":           claimPageRead(nil, "/a/bab/apps/titogo/errors", "titogo"),
	"route GET /a/{sqid}/apps/{app}/index":            claimPageRead(nil, "/a/bab/apps/kass/index", `id="nav-overview"`, "kass"),
	"route GET /a/{sqid}/apps/{app}/instances":        claimPageRead(nil, "/a/bab/apps/kass/instances", "kass.carlosapp.dev"),
	"route GET /a/{sqid}/apps/{app}/instances/{host}": claimPageRead(nil, "/a/bab/apps/kass/instances/kass.carlosapp.dev", "kass.carlosapp.dev"),
	"route GET /a/{sqid}/apps/{app}/logs":             claimPageRead(nil, "/a/bab/apps/titogo/logs", "titogo"),
	"route GET /a/{sqid}/apps/{app}/logs/data":        claimPageRead(nil, "/a/bab/apps/titogo/logs/data", `"lines"`),
	"route GET /a/{sqid}/apps/{app}/protection":       claimPageRead(nil, "/a/bab/apps/kass/protection", "kass"),
	"route GET /a/{sqid}/apps/{app}/protection/data":  claimPageRead(nil, "/a/bab/apps/kass/protection/data", `"checked"`),
	"route GET /a/{sqid}/apps/{app}/pipeline":         claimRedirectRead("/a/bab/apps/titogo/pipeline", http.StatusSeeOther, "/a/bab/apps/titogo/settings/pipeline"),
	"route GET /a/{sqid}/apps/{app}/releases":         claimPageRead(nil, "/a/bab/apps/kass/releases", "v1"),
	"route GET /a/{sqid}/apps/{app}/settings":         claimPageRead(nil, "/a/bab/apps/titogo/settings", "titogo"),
	"route GET /a/{sqid}/apps/{app}/settings/{section}": claimPageRead(nil, "/a/bab/apps/titogo/settings/general",
		"/apps/titogo/control-plane/set"),
	"route GET /a/{sqid}/apps/{app}/settings/index": claimPageRead(nil, "/a/bab/apps/titogo/settings/index",
		`id="nav-general"`),
	"route GET /a/{sqid}/billing": claimPageRead(claimBillingWorld, "/a/bab/billing", "<h1>"+billingCopy["page.title"]+"</h1>"),
	"route GET /a/{sqid}/domains": claimPageRead(claimWorldAlias, "/a/bab/domains", `aria-label="example.com"`, "tickets.example.com"),
	"route GET /a/{sqid}/domains/{domain}": claimPageRead(claimWorldAlias, "/a/bab/domains/example.com",
		"<h1>example.com</h1>", "tickets.example.com"),
	"route GET /a/{sqid}/fleet":          claimPageRead(claimWorldFleet, "/a/bab/fleet", "pi"),
	"route GET /a/{sqid}/fleet/byo":      claimPageRead(nil, "/a/bab/fleet/byo", "<h1>Bring your own fleet</h1>"),
	"route GET /a/{sqid}/fleets/{fleet}": claimPageRead(claimWorldFleet, "/a/bab/fleets/pi", "<h1>pi</h1>"),
	"route GET /a/{sqid}/index":          claimPageRead(nil, "/a/bab/index", `id="nav-apps"`),
	"route GET /a/{sqid}/settings":       claimPageRead(nil, "/a/bab/settings", "<h1>Account settings</h1>"),
	"route GET /a/{sqid}/settings/dpa":   claimPageRead(nil, "/a/bab/settings/dpa", "<h1>Data processing agreement</h1>"),
	// An acceptance in force and a fake engine: the PDF's bytes.
	"route GET /a/{sqid}/settings/dpa.pdf": claimPageRead(claimWorldDPAPDF, "/a/bab/settings/dpa.pdf",
		"%PDF-1.7 test"),
	"route GET /a/{sqid}/plan/keep": claimPageRead(claimWorldLapse, "/a/bab/plan/keep", "<h1>Choose what stays</h1>"),
	"route GET /a/{sqid}/team":      claimPageRead(nil, "/a/bab/team", "<h1>Team</h1>", claimFxOwner),
	"route GET /a/{sqid}/trash": claimPageRead(func(t *testing.T, cx *claimCase) { cx.trash(t, "titogo") },
		"/a/bab/trash", "<h1>Trash</h1>", "titogo"),
	"route GET /a/{sqid}/{$}":             claimPageRead(nil, "/a/bab/", "kass"),
	"route GET /accounts/new":             claimPageRead(nil, "/accounts/new", "<h1>New account</h1>"),
	"route GET /settings":                 claimPageRead(nil, "/settings", "<h1>Your settings</h1>"),
	"route GET /auth/cli":                 claimPageRead(claimDeviceLogin, "/auth/cli?code=<usercode>", "<h1>Approve a sign-in</h1>", "census terminal", `value="approve"`),
	"route GET /invite/{token}":           claimInvitePageProbe(),
	"route GET /fleet":                    claimPageRead(nil, "/fleet", "<h1>Dashboard</h1>"),
	"route GET /fleet/activity":           claimPageRead(nil, "/fleet/activity", "<h1>Activity</h1>"),
	"route GET /fleet/alerts/history":     claimPageRead(claimWorldAlertIncident, "/fleet/alerts/history", "<h1>History</h1>", `id="incident-1"`, "box-1"),
	"route GET /fleet/boxes":              claimPageRead(nil, "/fleet/boxes", "<h1>Boxes</h1>"),
	"route GET /fleet/economics":          claimPageRead(nil, "/fleet/economics", "<h1>Economics</h1>"),
	"route GET /fleet/economics/accounts": claimPageRead(nil, "/fleet/economics/accounts", "<h1>Economics</h1>"),
	"route GET /fleet/index":              claimPageRead(nil, "/fleet/index", "rst-shell-console=\"index\""),
	"route GET /fleet/metrics":            claimPageRead(nil, "/fleet/metrics", "<h1>Metrics</h1>"),
	"route GET /fleet/people":             claimPageRead(nil, "/fleet/people", "<h1>People and accounts</h1>"),
	"route GET /fleet/accounts":           claimPageRead(nil, "/fleet/accounts", "<h1>Accounts</h1>"),
	"route GET /fleet/apps":               claimPageRead(nil, "/fleet/apps", "<h1>Apps</h1>"),
	"route GET /fleet/people/{address}":   claimPageRead(nil, "/fleet/people/paul@keymail.dev", "<h1>paul@keymail.dev</h1>"),
	"route GET /fleet/protection":         claimPageRead(nil, "/fleet/protection", "<h1>Protection</h1>"),
	"route GET /fleet/protection/data":    claimPageRead(nil, "/fleet/protection/data", `"unreadable_fleets"`),
	"route GET /fleet/backups":            claimPageRead(nil, "/fleet/backups", "<h1>Backups</h1>"),
	"route GET /fleet/legal":              claimPageRead(nil, "/fleet/legal", "<h1>Legal</h1>"),
	"route GET /fleet/store":              claimPageRead(claimWorldApply, "/fleet/store", "<h1>Storage requests</h1>"),
	"route GET /healthz":                  claimPageRead(nil, "/healthz", "ok"),
	"route GET /static/{hash}/{file...}":  claimPageRead(nil, assetURL("rastrillo/tokens.css"), "--rst-"),

	// ---- alert links: each GET is a page with a button ----
	"route GET /alerts/confirm/{token}":     claimAlertDoorRead("/alerts/confirm/<alertconfirm>", "Confirm alerts to census"),
	"route GET /alerts/unsubscribe/{token}": claimAlertDoorRead("/alerts/unsubscribe/<alertunsub>", "Stop alerts to census"),
	"route GET /alerts/snooze/{token}":      claimAlertDoorRead("/alerts/snooze/<alertsnooze>", "Snooze disk nearly full on box-1"),

	// ---- redirects ----
	"route GET /apps":            claimRedirectRead("/apps", http.StatusFound, "/a/"),
	"route GET /apps/{app}":      claimRedirectRead("/apps/kass", http.StatusFound, "/a/"),
	"route GET /auth/cli/tokens": claimRedirectRead("/auth/cli/tokens", http.StatusSeeOther, "/settings"),
	"route GET /{$}":             claimRedirectRead("/", http.StatusFound, "/a/"),
	"route GET /upgrade": {setup: claimBillingWorld, do: claimPageReply("/upgrade?plan=personal"), status: http.StatusSeeOther,
		loc: "/a/bab/billing?plan=personal"},

	// ---- the CLI's reads ----
	"route GET /api/cli/apps":                              claimAPIRead(nil, "/api/cli/apps", `"sqid":"bab"`, `"kass"`),
	"route GET /api/cli/apps/{account}/list":               claimAPIRead(nil, "/api/cli/apps/bab/list", `"kass"`),
	"route GET /api/cli/apps/{account}/{app}/analytics":    claimAPIRead(nil, "/api/cli/apps/bab/titogo/analytics", `"pv"`),
	"route GET /api/cli/apps/{account}/{app}/assets":       claimAPIRead(claimWorldInstance, "/api/cli/apps/bab/titogo/assets", `"host":"acme.go.tito.io"`),
	"route GET /api/cli/apps/{account}/{app}/availability": claimAPIRead(nil, "/api/cli/apps/bab/titogo/availability", `"groups"`),
	"route GET /api/cli/apps/{account}/{app}/channels":     claimAPIRead(nil, "/api/cli/apps/bab/kass/channels", `"stable"`),
	"route GET /api/cli/apps/{account}/{app}/config":       claimAPIRead(nil, "/api/cli/apps/bab/titogo/config", `"bundle"`),
	"route GET /api/cli/apps/{account}/{app}/config/effective": claimAPIRead(claimWorldInstance,
		"/api/cli/apps/bab/titogo/config/effective?host=acme.go.tito.io", `"host":"acme.go.tito.io"`),
	"route GET /api/cli/apps/{account}/{app}/db/{host}/ltx/{level}": claimAPIRead(func(t *testing.T, cx *claimCase) { cx.dbWorld(t) },
		"/api/cli/apps/bab/titogo/db/"+claimDBHost+"/ltx/0", `"files"`, `"handle"`, `"min_txid":1`),
	"route GET /api/cli/apps/{account}/{app}/domains":        claimAPIRead(claimWorldAlias, "/api/cli/apps/bab/titogo/domains", "tickets.example.com"),
	"route GET /api/cli/apps/{account}/{app}/domains/{host}": claimAPIRead(claimWorldAlias, "/api/cli/apps/bab/titogo/domains/tickets.example.com", "tickets.example.com"),

	// The placements read (#447).
	"route GET /api/cli/apps/{account}/{app}/domains/{host}/placements": claimAPIRead(claimWorldAlias,
		"/api/cli/apps/bab/titogo/domains/tickets.example.com/placements", `"mode":"single"`),

	"route GET /api/cli/apps/{account}/{app}/door-keys": claimAPIRead(claimWorldDoorKey, "/api/cli/apps/bab/titogo/door-keys", `"label":"router"`),
	"route GET /api/cli/apps/{account}/{app}/policy":    claimAPIRead(claimWorldPolicy, "/api/cli/apps/bab/titogo/policy", `"default_size":"small"`),
	// The interactive sessions read: the world turns it on for titogo, so
	// the answer names the stored value, and a host-claim console answers
	// it alone (no passkey, owner_approval or limit_seconds).
	"route GET /api/cli/apps/{account}/{app}/interactive": claimAPIRead(func(t *testing.T, cx *claimCase) {
		t.Helper()
		if _, err := appconfig.SetInteractive(context.Background(), cx.rel, "bab", "titogo", true); err != nil {
			t.Fatal(err)
		}
	}, "/api/cli/apps/bab/titogo/interactive", `{"interactive":true}`),
	"route GET /api/cli/apps/{account}/{app}/email": claimAPIRead(func(t *testing.T, cx *claimCase) { cx.emailDeclared(t) },
		"/api/cli/apps/bab/titogo/email", claimMailDomain),
	"route GET /api/cli/apps/{account}/{app}/instances/{host}/email": claimAPIRead(func(t *testing.T, cx *claimCase) { cx.instanceSenderWorld(t, true) },
		"/api/cli/apps/bab/titogo/instances/acme.go.tito.io/email", "p@"+claimMailDomain),
	"route GET /api/cli/apps/{account}/{app}/email/events": claimAPIRead(func(t *testing.T, cx *claimCase) { cx.emailProvisioned(t) },
		"/api/cli/apps/bab/titogo/email/events", `"events"`),
	// The push status (platform push submission Task 5): no pause record,
	// no box, and never a claim about grants.
	"route GET /api/cli/apps/{account}/{app}/push": claimAPIRead(nil, "/api/cli/apps/bab/titogo/push", `"grants_shown":false`),
	"route GET /api/cli/apps/{account}/{app}/email/events/push": claimAPIRead(func(t *testing.T, cx *claimCase) { cx.emailPush(t) },
		"/api/cli/apps/bab/titogo/email/events/push", "/mail/events"),
	// An unsealed code needs no mesh key to decode, so the probe answers 200
	// without seeding one; the record is simply not found.
	"route GET /api/cli/apps/{account}/{app}/edge-refs/{code}": claimAPIRead(nil,
		"/api/cli/apps/bab/titogo/edge-refs/"+reqrec.NewRef(time.Now(), reqrec.TierProbe, "probe-paths", "box1", nil), `"tier":"probe"`),
	"route GET /api/cli/apps/{account}/{app}/edge-rules": claimAPIRead(func(t *testing.T, cx *claimCase) {
		t.Helper()
		if _, err := cx.rel.Put(context.Background(), edgerules.Key("bab", "kass"), []byte(`{"schema":1,"headers":[],"paths":["/__internal"]}`), ""); err != nil {
			t.Fatal(err)
		}
	}, "/api/cli/apps/bab/kass/edge-rules", `"paths":["/__internal"]`),
	"route GET /api/cli/apps/{account}/{app}/errors":   claimAPIRead(nil, "/api/cli/apps/bab/titogo/errors", `"log_level"`),
	"route GET /api/cli/apps/{account}/{app}/features": claimAPIRead(nil, "/api/cli/apps/bab/titogo/features", `"features"`),
	"route GET /api/cli/apps/{account}/{app}/geo": claimAPIRead(func(t *testing.T, cx *claimCase) {
		db, err := geo.OpenMMDB("../geo/testdata/GeoIP2-City-Test.mmdb")
		if err != nil {
			t.Fatal(err)
		}
		sw := geo.NewSwappable()
		sw.Swap(db)
		t.Cleanup(func() { sw.Swap(nil) })
		cx.srv.cfg.GeoIPReader = sw
	}, "/api/cli/apps/bab/titogo/geo?ip=81.2.69.142", `"found":true`, `"country":"GB"`),
	"route GET /api/cli/apps/{account}/{app}/instances": claimAPIRead(claimWorldInstance, "/api/cli/apps/bab/titogo/instances", "acme.go.tito.io"),
	"route GET /api/cli/apps/{account}/{app}/instances/{host}": claimAPIRead(claimWorldInstance,
		"/api/cli/apps/bab/titogo/instances/acme.go.tito.io", "acme.go.tito.io"),
	"route GET /api/cli/apps/{account}/{app}/instances/{host}/backups": claimAPIRead(claimWorldInstance,
		"/api/cli/apps/bab/titogo/instances/acme.go.tito.io/backups", `"class":"not_shown","reason":"pooled"`),
	"route GET /api/cli/apps/{account}/{app}/instances/{host}/move": claimAPIRead(claimWorldMove,
		"/api/cli/apps/bab/titogo/instances/acme.go.tito.io/move", `"state":"none"`),
	"route GET /api/cli/apps/{account}/{app}/instances/{host}/rate-limit": claimAPIRead(claimWorldInstance,
		"/api/cli/apps/bab/titogo/instances/acme.go.tito.io/rate-limit", `"host":"acme.go.tito.io"`, `"counts":{`),
	"route GET /api/cli/apps/{account}/{app}/instances/{host}/updates": claimAPIRead(claimWorldInstance,
		"/api/cli/apps/bab/titogo/instances/acme.go.tito.io/updates", `"host":"acme.go.tito.io"`, `"updates":"auto"`),
	"route GET /api/cli/apps/{account}/{app}/ledgers": claimAPIRead(claimWorldLedger, "/api/cli/apps/bab/titogo/ledgers", `"carbon"`),
	"route GET /api/cli/apps/{account}/{app}/ledgers/{ledger}/head": claimAPIRead(claimWorldLedger,
		"/api/cli/apps/bab/titogo/ledgers/carbon/head", `"head_sha256"`),
	"route GET /api/cli/apps/{account}/{app}/logs": claimAPIRead(nil, "/api/cli/apps/bab/titogo/logs", `"records"`),
	"route GET /api/cli/apps/{account}/{app}/pending": claimAPIRead(func(t *testing.T, cx *claimCase) { cx.proposal(t) },
		"/api/cli/apps/bab/titogo/pending", "<pending>"),
	"route GET /api/cli/apps/{account}/{app}/pipeline": claimAPIRead(nil, "/api/cli/apps/bab/titogo/pipeline", `"pipeline"`),
	"route GET /api/cli/apps/{account}/{app}/regions":  claimAPIRead(nil, "/api/cli/apps/bab/titogo/regions", `"regions"`),
	"route GET /api/cli/apps/{account}/{app}/region":   claimAPIRead(nil, "/api/cli/apps/bab/titogo/region", `"app":"titogo"`),
	"route GET /api/cli/apps/{account}/{app}/relay": claimSerialProbe("relayEnabled stages the region's relay master through t.Setenv: process environment",
		claimAPIRead(func(t *testing.T, cx *claimCase) { cx.relayEnabled(t) },
			"/api/cli/apps/bab/titogo/relay", `"app":"titogo"`, `"enabled":true`)),
	"route GET /api/cli/apps/{account}/{app}/releases": claimAPIRead(nil, "/api/cli/apps/bab/kass/releases", `"version":"v1"`),
	"route GET /api/cli/apps/{account}/{app}/releases/{version}/authorize": claimAPIRead(nil,
		"/api/cli/apps/bab/kass/releases/v1/authorize", `"version":"v1"`, `"manifest_digest":"`),
	"route GET /api/cli/apps/{account}/{app}/releases/unbound": claimAPIRead(func(t *testing.T, cx *claimCase) { cx.unboundRecord(t) },
		"/api/cli/apps/bab/kass/releases/unbound", `"version":"v1"`, `"grant":"deploy.claim-ci"`, `"result":"bind"`),
	"route GET /api/cli/apps/{account}/{app}/releases/{version}/manifest": claimAPIRead(nil,
		"/api/cli/apps/bab/kass/releases/v1/manifest", `"app": "kass"`, `"version": "v1"`, `"file": "kass"`),
	"route GET /api/cli/apps/{account}/{app}/releases/{version}/artifacts/{file}": claimAPIRead(nil,
		"/api/cli/apps/bab/kass/releases/v1/artifacts/kass", "binary v1"),
	"route GET /api/cli/apps/{account}/{app}/retention": claimAPIRead(nil, "/api/cli/apps/bab/titogo/retention", `"keep"`),
	"route GET /api/cli/apps/{account}/{app}/routes":    claimAPIRead(nil, "/api/cli/apps/bab/kass/routes", `"kass.carlosapp.dev"`),
	"route GET /api/cli/apps/{account}/{app}/schedules": claimAPIRead(claimWorldSchedule, "/api/cli/apps/bab/titogo/schedules", `"sync"`),
	"route GET /api/cli/apps/{account}/{app}/sidecars": claimAPIRead(func(t *testing.T, cx *claimCase) { cx.sidecar(t) },
		"/api/cli/apps/bab/titogo/sidecars", `"bot"`),
	"route GET /api/cli/apps/{account}/{app}/sidecars/{name}": claimAPIRead(func(t *testing.T, cx *claimCase) { cx.sidecar(t) },
		"/api/cli/apps/bab/titogo/sidecars/bot", `"bot"`),
	"route GET /api/cli/apps/{account}/{app}/store": claimAPIRead(func(t *testing.T, cx *claimCase) { cx.storeGranted(t) },
		"/api/cli/apps/bab/titogo/store", `"app":"titogo"`, `"entitlement"`),
	"route GET /api/cli/apps/{account}/{app}/store/scan": claimAPIRead(func(t *testing.T, cx *claimCase) { cx.scanGranted(t) },
		"/api/cli/apps/bab/titogo/store/scan", `"app":"titogo"`, `"scanning"`),
	"route GET /api/cli/apps/{account}/{app}/store/scan/object": claimAPIRead(func(t *testing.T, cx *claimCase) {
		cx.scanObjectStaged(t)
		cx.mustAPI(t, http.MethodPost, "/api/cli/apps/bab/titogo/store/scan/sweep", `{}`, http.StatusOK)
	}, "/api/cli/apps/bab/titogo/store/scan/object?key=claim-fixture.txt", `"state":"clean"`),
	"route GET /api/cli/apps/{account}/{app}/tags":           claimAPIRead(claimWorldTag, "/api/cli/apps/bab/kass/tags", `"version":"0.1.0"`),
	"route GET /api/cli/apps/{account}/{app}/tags/{version}": claimAPIRead(claimWorldTag, "/api/cli/apps/bab/kass/tags/0.1.0", `"version":"0.1.0"`, `"changelog":"census"`),
	"route GET /api/cli/apps/{account}/{app}/telemetry": claimAPIRead(func(t *testing.T, cx *claimCase) {
		t.Helper()
		if err := telemetry.Update(context.Background(), cx.rel, telemetry.AppKey("bab", "kass"), func(st *telemetry.Settings) {
			st.Protection = &telemetry.Protection{Mode: telemetry.ProtectRecordOnly}
		}); err != nil {
			t.Fatal(err)
		}
	}, "/api/cli/apps/bab/kass/telemetry", `"protection":{"mode":"record"}`),
	"route GET /api/cli/apps/{account}/{app}/version-target": claimAPIRead(nil, "/api/cli/apps/bab/titogo/version-target", `"target"`),
	"route GET /api/cli/fleets/{account}":                    claimAPIRead(claimWorldFleet, "/api/cli/fleets/bab", `"pi"`, `"pi-fleet-data"`),
	"route GET /api/cli/services/{account}": claimAPIRead(func(t *testing.T, cx *claimCase) { cx.service(t) },
		"/api/cli/services/bab", `"svc-a"`),
	"route GET /api/cli/status/instances":           claimAPIRead(nil, "/api/cli/status/instances", `"instances"`),
	"route GET /api/cli/status/layout":              claimAPIRead(nil, "/api/cli/status/layout", `"boxes"`),
	"route GET /api/cli/store/approvals":            claimAPIRead(claimWorldApply, "/api/cli/store/approvals", `"applications"`, claimFxOwner),
	"route GET /api/cli/accounts/{account}/domains": claimAPIRead(claimWorldAlias, "/api/cli/accounts/bab/domains", `"domain":"example.com"`, `"host":"tickets.example.com"`),
	"route GET /api/cli/ops/people/{address}":       claimAPIRead(nil, "/api/cli/ops/people/paul@keymail.dev", `"address":"paul@keymail.dev"`, `"account":"bab"`),
	"route GET /api/cli/accounts/{account}/plan": claimAPIRead(func(t *testing.T, cx *claimCase) { cx.srv.cfg.PlanCatalog = examplePlanCatalog(t) },
		"/api/cli/accounts/bab/plan", `"plan":"free"`),
	"route GET /api/cli/accounts/{account}/platform": claimAPIRead(claimPlatformGranted,
		"/api/cli/accounts/"+claimSecondSqid+"/platform", `"state":"active"`, `"max_customers":5`),
	"route GET /api/cli/platform/{account}/customers": claimAPIRead(claimPlatformCustomer,
		"/api/cli/platform/"+claimSecondSqid+"/customers", `"account":"`+claimCustomerSqid+`"`, `"ref":"census"`),
	"route GET /api/cli/platform/{account}/customers/{customer}": claimAPIRead(claimPlatformCustomer,
		"/api/cli/platform/"+claimSecondSqid+"/customers/"+claimCustomerSqid, `"account":"`+claimCustomerSqid+`"`),
	"route GET /api/cli/billing/problems":                claimAPIRead(claimBillingProblemWorld, "/api/cli/billing/problems", `"reason":"unrecognised"`),
	"route GET /api/cli/billing/revenue":                 claimAPIRead(claimBillingWorld, "/api/cli/billing/revenue", `"accounts":`, `"arr":`),
	"route GET /api/cli/billing/payments":                claimAPIRead(claimBillingWorld, "/api/cli/billing/payments", `"available":`, `"test_mode":`),
	"route GET /api/cli/fleets/{account}/{fleet}":        claimAPIRead(claimWorldFleet, "/api/cli/fleets/bab/pi", `"name":"pi"`),
	"route GET /api/cli/system/managed-fleets":           claimAPIRead(nil, "/api/cli/system/managed-fleets", `"enabled":false`),
	"route GET /api/cli/system/antivirus":                claimAPIRead(nil, "/api/cli/system/antivirus", `"wired":true`),
	"route GET /api/cli/apps/{account}/{app}/pdf/health": claimAPIRead(nil, "/api/cli/apps/bab/titogo/pdf/health", `"door":"ok"`, `"engine":"not_configured"`),
	"route GET /api/cli/system/pdf":                      claimAPIRead(nil, "/api/cli/system/pdf", `"configured":false`, `"rendered_24h":0`, `"refused_24h":0`, `"failed_24h":0`),
	"route GET /api/cli/system/media":                    claimAPIRead(nil, "/api/cli/system/media", `"configured":false`, `"checks":{}`, `"done_24h":0`, `"failed_24h":0`),
	"route GET /api/cli/system/backups":                  claimAPIRead(nil, "/api/cli/system/backups", `"loaded":false`, `"regions":[`),
	"route GET /api/cli/operator/people":                 claimAPIRead(nil, "/api/cli/operator/people", `"total":`, `"people":[`),
	"route GET /api/cli/operator/people/{address}":       claimAPIRead(nil, "/api/cli/operator/people/paul@keymail.dev", `"apps_created":`, `"accounts":[`),
	"route GET /api/cli/operator/accounts/{account}":     claimAPIRead(nil, "/api/cli/operator/accounts/bab", `"account":"bab"`, `"apps":[`),
	"route GET /api/cli/operator/activity":               claimAPIRead(nil, "/api/cli/operator/activity", `"entries":[`),
	"route GET /api/cli/system/ha-readiness":             claimAPIRead(nil, "/api/cli/system/ha-readiness", `"regions":[`, `"instances":[`),
	"route GET /api/cli/system/incidents":                claimAPIRead(nil, "/api/cli/system/incidents", `"checks":`, `"incidents":[`),
	"route GET /api/cli/system/geoip": func() claimProbe {
		p := claimAPIRead(claimWorldGeoip, "/api/cli/system/geoip", `"pointer"`, "GeoIP2-City")
		p.serial = "claimWorldGeoip swaps the package variable geoipProbeAddrs (withFixtureProbes)"
		return p
	}(),
	"route GET /api/cli/system/jobs/{id}": {
		setup: func(t *testing.T, cx *claimCase) { cx.vars["job"] = cx.systemRelease(t, "canary", "66587fa") },
		do:    claimGetAPI("/api/cli/system/jobs/<job>"),
		body:  []string{`"steps"`, `"done":true`},
	},
	"route GET /api/cli/system/hosts-used/status": claimAPIRead(nil, "/api/cli/system/hosts-used/status", `"mode":"incomplete"`),
	"route GET /api/cli/system/layout":            claimAPIRead(nil, "/api/cli/system/layout", `"mode":"none"`),
	"route GET /api/cli/system/pointer-digests": claimAPIRead(nil, "/api/cli/system/pointer-digests",
		`"account":"bab"`, `"app":"kass","channel":"stable"`),
	"route GET /api/cli/system/status": claimAPIRead(func(t *testing.T, cx *claimCase) { cx.systemRelease(t, "canary", "66587fa") },
		"/api/cli/system/status", `"pointers"`, `"version":"66587fa"`),
	"route GET /auth/cli/whoami": claimAPIRead(nil, "/auth/cli/whoami", `"address":"`+claimFxOwner+`"`),
	"route GET /api/cli/links/{account}": claimAPIRead(func(t *testing.T, cx *claimCase) { cx.vars["linktoken"], cx.vars["linkid"] = claimMintLink(t, cx) },
		"/api/cli/links/bab", `"id":"<linkid>"`, `"name":"shop-home"`),
	"route GET /api/link": {
		setup: func(t *testing.T, cx *claimCase) { cx.vars["linktoken"], cx.vars["linkid"] = claimMintLink(t, cx) },
		do: func(t *testing.T, cx *claimCase) claimReply {
			return cx.apiReplyAs(t, cx.vars["linktoken"], http.MethodGet, "/api/link", "")
		},
		body: []string{`"link_id":"<linkid>"`, `"name":"shop-home"`},
	},

	// ---- POSTs that only read ----
	"route POST /a/{sqid}/apps/new/region": {
		do:   claimFormReply("/a/bab/apps/new/region", "tz", "Europe/Dublin"),
		body: []string{`"code"`, `"source"`},
	},
	"route POST /api/cli/apps/{account}/{app}/pdf/health": {
		do:   claimAPIReply(http.MethodPost, "/api/cli/apps/bab/titogo/pdf/health", ""),
		body: []string{`"door":"ok"`, `"engine":"not_configured"`},
	},
	"route POST /api/cli/apps/{account}/{app}/regions/guess": {
		do:   claimAPIReply(http.MethodPost, "/api/cli/apps/bab/titogo/regions/guess", `{"tz":"Europe/Dublin"}`),
		body: []string{`"guess"`},
	},
	"route POST /api/cli/ops/hosts/{host}/resolve/inspect": {
		setup: func(t *testing.T, cx *claimCase) { cx.hostLossWorld(t) },
		do: claimAPIReply(http.MethodPost, "/api/cli/ops/hosts/"+claimLossHost+"/resolve/inspect",
			`{"action":"declare-lost","box":"`+claimLossBox+`"}`),
		body: []string{`"challenge"`, `"details"`, `"` + claimLossBox + `"`},
	},
}
