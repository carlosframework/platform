package console

// The domains door (apidomains.go): attach, detach and list of the extra
// hostnames an app's routes answer on (#151). The properties that matter, in
// the order they'd hurt if lost: the gate is the instance family's, so an app
// token bound elsewhere gets the byte-identical 404 and learns nothing; a
// hostname someone else holds answers a NEUTRAL 409 that never names the
// holder; detach is quiet in both directions (unknown host and another
// owner's host read alike, and neither touches the claim or the serial); and
// every effective write — and only an effective write — bumps control/serial
// so boxes converge in seconds.

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/status"
)

func domainsURL(fx *consoleFixture, acct, app string) string {
	return fx.ts.URL + "/api/cli/apps/" + acct + "/" + app + "/domains"
}

// attachBody is the door's request shape. route is always sent (empty means
// "default it"), because an omitted field and an empty one must behave the
// same and the tests exercise the empty one.
func attachBody(host, route string) string {
	b, err := json.Marshal(map[string]string{"host": host, "route": route})
	if err != nil {
		panic(err)
	}
	return string(b)
}

type domainAttachResp struct {
	Host    string `json:"host"`
	Route   string `json:"route"`
	Created bool   `json:"created"`
}

type domainDetachResp struct {
	Host    string `json:"host"`
	Removed bool   `json:"removed"`
}

type domainListResp struct {
	Domains []struct {
		Host          string `json:"host"`
		Route         string `json:"route"`
		Status        string `json:"status"`
		DNSStatus     string `json:"dns_status"`
		CertExpiresAt int64  `json:"cert_expires_at"`
	} `json:"domains"`
}

// attachDomain posts one attach and returns the decoded answer, failing the
// test on any status but the one asked for.
func attachDomain(t *testing.T, fx *consoleFixture, token, host, route string) domainAttachResp {
	t.Helper()
	code, _, out := rawReq(t, http.MethodPost, domainsURL(fx, "bab", "titogo"), token, attachBody(host, route))
	if code != http.StatusOK {
		t.Fatalf("attach %s = %d %s, want 200", host, code, out)
	}
	var got domainAttachResp
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("attach body %s: %v", out, err)
	}
	return got
}

// claimOf reads a claim straight from the bucket — the store side of every
// assertion here, so a handler that answers 200 without writing is caught.
func claimOf(t *testing.T, fx *consoleFixture, host string) *domains.Claim {
	t.Helper()
	c, err := domains.GetClaim(context.Background(), fx.rel, host)
	if err != nil {
		t.Fatalf("claim %s: %v", host, err)
	}
	return c
}

func claimAbsent(t *testing.T, fx *consoleFixture, host string) {
	t.Helper()
	if _, err := domains.GetClaim(context.Background(), fx.rel, host); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("claim %s exists (err=%v), want none", host, err)
	}
}

// TestAPIDomainAttachCreates: a member's token attaches a hostname to a
// named route — 200, created true, and a claim object in the bucket carrying
// the member as its author.
func TestAPIDomainAttachCreates(t *testing.T) {
	fx, member := instanceFixture(t, "code-dom-create")
	got := attachDomain(t, fx, member, "tickets.example.com", "go.tito.io")
	if got != (domainAttachResp{Host: "tickets.example.com", Route: "go.tito.io", Created: true}) {
		t.Fatalf("attach answer = %+v, want the host/route echoed with created true", got)
	}
	c := claimOf(t, fx, "tickets.example.com")
	if c.Schema != 1 || c.Account != "bab" || c.App != "titogo" || c.Route != "go.tito.io" {
		t.Fatalf("claim = %+v, want schema 1 bab/titogo -> go.tito.io", *c)
	}
	if c.CreatedBy != "alice@keymail.dev" {
		t.Fatalf("created_by = %q, want the member's address", c.CreatedBy)
	}
	if c.CreatedAt == "" {
		t.Fatalf("claim has no created_at: %+v", *c)
	}
	// The hostname is normalized before it is stored: a caller shouting the
	// host with a trailing dot claims the same object, not a second one.
	if got := attachDomain(t, fx, member, "TICKETS.example.com.", "go.tito.io"); got.Created || got.Host != "tickets.example.com" {
		t.Fatalf("re-attach of the same host in another case = %+v, want the normalized host, created false", got)
	}
}

// TestAPIDomainAttachAppToken: the app-held credential works on its own app
// — and a token bound to a NEIGHBOURING app in the same account meets the
// family's byte-identical 404 (apiInstancePrincipal's contract), never a
// hint that the path exists.
func TestAPIDomainAttachAppToken(t *testing.T) {
	fx, _ := instanceFixture(t, "code-dom-apptoken")
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "other", "alice@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	mine, err := fx.st.NewAppToken(OpsAccountID, "titogo", "alice@keymail.dev", "signup", now)
	if err != nil {
		t.Fatal(err)
	}
	foreign, err := fx.st.NewAppToken(OpsAccountID, "other", "alice@keymail.dev", "signup", now)
	if err != nil {
		t.Fatal(err)
	}
	got := attachDomain(t, fx, mine, "tickets.example.com", "go.tito.io")
	if !got.Created {
		t.Fatalf("app token attach = %+v, want created true", got)
	}
	if c := claimOf(t, fx, "tickets.example.com"); c.CreatedBy != "app:bab/titogo" {
		t.Fatalf("created_by = %q, want the app principal app:bab/titogo", c.CreatedBy)
	}
	want := canonicalNotFound(t)
	for _, c := range []struct{ what, method, url, body string }{
		{"foreign app token attach", http.MethodPost, domainsURL(fx, "bab", "titogo"), attachBody("other.example.com", "go.tito.io")},
		{"foreign app token list", http.MethodGet, domainsURL(fx, "bab", "titogo"), ""},
		{"foreign app token detach", http.MethodDelete, domainsURL(fx, "bab", "titogo") + "/tickets.example.com", ""},
	} {
		code, h, out := rawReq(t, c.method, c.url, foreign, c.body)
		assertNotFound(t, c.what, want, code, h, out)
	}
	// The refused calls changed nothing: no new claim, and the one that
	// existed is still there.
	claimAbsent(t, fx, "other.example.com")
	claimOf(t, fx, "tickets.example.com")
}

// TestAPIDomainAttachIdempotent: attach is the caller's GOAL, not an event —
// a second identical attach is 200 with created false, and an attach naming a
// different route converges the claim in place rather than refusing it.
func TestAPIDomainAttachIdempotent(t *testing.T) {
	fx, member := instanceFixture(t, "code-dom-idem")
	if got := attachDomain(t, fx, member, "tickets.example.com", "go.tito.io"); !got.Created {
		t.Fatalf("first attach = %+v, want created true", got)
	}
	if got := attachDomain(t, fx, member, "tickets.example.com", "go.tito.io"); got.Created {
		t.Fatalf("second identical attach = %+v, want created false", got)
	}
	if got := attachDomain(t, fx, member, "tickets.example.com", "two.go.tito.io"); got.Created || got.Route != "two.go.tito.io" {
		t.Fatalf("re-attach to another route = %+v, want created false on the new route", got)
	}
	if c := claimOf(t, fx, "tickets.example.com"); c.Route != "two.go.tito.io" {
		t.Fatalf("claim route = %q, want the converged two.go.tito.io", c.Route)
	}
}

// TestAPIDomainAttachConflictNeutral: a hostname another account holds is a
// 409 whose body says exactly one thing — never who holds it, never whether
// the holder is in this deployment at all.
func TestAPIDomainAttachConflictNeutral(t *testing.T) {
	fx, member := instanceFixture(t, "code-dom-conflict")
	if _, _, err := domains.AttachClaim(context.Background(), fx.rel, domains.Claim{
		Host: "tickets.example.com", Account: "cdef", App: "widgets",
		Route: "widgets.example.net", CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	code, _, out := rawReq(t, http.MethodPost, domainsURL(fx, "bab", "titogo"), member,
		attachBody("tickets.example.com", "go.tito.io"))
	if code != http.StatusConflict {
		t.Fatalf("attach of a held hostname = %d %s, want 409", code, out)
	}
	if got := strings.TrimSpace(out); got != `{"error":"hostname unavailable"}` {
		t.Fatalf("409 body = %s, want the neutral {\"error\":\"hostname unavailable\"}", got)
	}
	// The holder's claim is untouched by the refusal.
	if c := claimOf(t, fx, "tickets.example.com"); c.Account != "cdef" || c.App != "widgets" {
		t.Fatalf("claim after a refused attach = %+v, want the holder's own", *c)
	}
}

// TestAPIDomainAttachValidation: every hostname this door refuses to take,
// each with nothing written behind it — malformed, bare-label, under a
// configured deny domain, under the deployment's apps domain, the console's
// own origin host, and a RETIRED console origin (CONSOLE_REDIRECT_HOSTS,
// which this console still answers on and 301s away — tito's carlos.tito.io).
func TestAPIDomainAttachValidation(t *testing.T) {
	fx, member := instanceFixture(t, "code-dom-validate")
	fx.srv.cfg.DenyDomains = []string{"", "denied.test"}
	fx.srv.cfg.AppsDomain = "oncarlos.test"
	fx.srv.cfg.RedirectHosts = []string{"", "Carlos.Tito.Test:8443"}
	origin, err := url.Parse(fx.srv.cfg.Origin)
	if err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{
		"Bad_Host!",             // not a hostname at all
		"nodots",                // a bare label is never a public hostname
		"x.denied.test",         // under a CONSOLE_DENY_DOMAINS entry
		"denied.test",           // the deny entry itself
		"one.bab.oncarlos.test", // platform apex space (spec §5)
		origin.Hostname(),       // the console's own origin host
		"carlos.tito.test",      // a retired console origin, normalized as ServeHTTP normalizes it
		"old.carlos.tito.test",  // and anything under it
	} {
		code, _, out := rawReq(t, http.MethodPost, domainsURL(fx, "bab", "titogo"), member,
			attachBody(host, "go.tito.io"))
		if code != http.StatusBadRequest {
			t.Errorf("attach %q = %d %s, want 400", host, code, out)
		}
		claimAbsent(t, fx, strings.ToLower(host))
	}
	// An empty deny entry matches nothing: the ordinary hostname still goes
	// through with "" in the list.
	if got := attachDomain(t, fx, member, "tickets.example.com", "go.tito.io"); !got.Created {
		t.Fatalf("ordinary attach with an empty deny entry present = %+v, want created true", got)
	}
}

// TestAPIDomainAttachRouteDefault: the route may be omitted when there is
// exactly one thing it could mean. Two instance records make it ambiguous,
// and ambiguity names the flag that resolves it rather than guessing.
func TestAPIDomainAttachRouteDefault(t *testing.T) {
	fx, member := instanceFixture(t, "code-dom-route")
	ctx := context.Background()
	rec := provision.Record{Schema: 1, Host: "one.go.tito.io", Slug: "one", App: "titogo",
		Account: "bab", Channel: "stable", CreatedAt: time.Now().UTC()}
	if err := provision.CreateRecord(ctx, fx.rel, rec); err != nil {
		t.Fatal(err)
	}
	if got := attachDomain(t, fx, member, "tickets.example.com", ""); got.Route != "one.go.tito.io" {
		t.Fatalf("attach with no route = %+v, want the app's one instance as the route", got)
	}
	if c := claimOf(t, fx, "tickets.example.com"); c.Route != "one.go.tito.io" {
		t.Fatalf("claim route = %q, want one.go.tito.io", c.Route)
	}
	rec.Host, rec.Slug = "two.go.tito.io", "two"
	if err := provision.CreateRecord(ctx, fx.rel, rec); err != nil {
		t.Fatal(err)
	}
	code, _, out := rawReq(t, http.MethodPost, domainsURL(fx, "bab", "titogo"), member,
		attachBody("other.example.com", ""))
	if code != http.StatusBadRequest {
		t.Fatalf("ambiguous attach = %d %s, want 400", code, out)
	}
	if !strings.Contains(out, "-route") {
		t.Fatalf("ambiguous attach body = %s, want it to name the -route flag", out)
	}
	claimAbsent(t, fx, "other.example.com")
}

// TestAPIDomainDetachQuiet: detach answers the same 200 shape three ways —
// the claim it removed, a hostname nobody claimed, and one another account
// holds — so a caller cannot use detach to discover who owns a hostname.
// Only the first of the three actually removes anything.
func TestAPIDomainDetachQuiet(t *testing.T) {
	fx, member := instanceFixture(t, "code-dom-detach")
	attachDomain(t, fx, member, "tickets.example.com", "go.tito.io")
	if _, _, err := domains.AttachClaim(context.Background(), fx.rel, domains.Claim{
		Host: "theirs.example.com", Account: "cdef", App: "widgets",
		Route: "widgets.example.net", CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	detach := func(host string) domainDetachResp {
		t.Helper()
		code, _, out := rawReq(t, http.MethodDelete, domainsURL(fx, "bab", "titogo")+"/"+host, member, "")
		if code != http.StatusOK {
			t.Fatalf("detach %s = %d %s, want 200", host, code, out)
		}
		var got domainDetachResp
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatalf("detach body %s: %v", out, err)
		}
		return got
	}
	if got := detach("tickets.example.com"); got != (domainDetachResp{Host: "tickets.example.com", Removed: true}) {
		t.Fatalf("detach of an own claim = %+v, want removed true", got)
	}
	claimAbsent(t, fx, "tickets.example.com")
	if got := detach("tickets.example.com"); got.Removed {
		t.Fatalf("second detach = %+v, want removed false", got)
	}
	if got := detach("never.example.com"); got != (domainDetachResp{Host: "never.example.com", Removed: false}) {
		t.Fatalf("detach of an unknown hostname = %+v, want the same shape, removed false", got)
	}
	if got := detach("theirs.example.com"); got != (domainDetachResp{Host: "theirs.example.com", Removed: false}) {
		t.Fatalf("detach of another account's claim = %+v, want the same quiet answer", got)
	}
	if c := claimOf(t, fx, "theirs.example.com"); c.Account != "cdef" || c.App != "widgets" {
		t.Fatalf("another account's claim after a detach = %+v, want it intact", *c)
	}
	// Traversal defence: a {host} arrives percent-decoded, so a path with
	// separators in it reaches the handler. It is refused on shape, before
	// anything builds a bucket key from it.
	for _, bad := range []string{"bad_host", "..%2F..%2Finstances.json"} {
		if code, _, out := rawReq(t, http.MethodDelete,
			domainsURL(fx, "bab", "titogo")+"/"+bad, member, ""); code != http.StatusBadRequest {
			t.Errorf("detach %q = %d %s, want 400", bad, code, out)
		}
	}
}

// TestAPIDomainList: this app's claims only, each joined to the box readings
// sweep — a hostname a live box reports carries its DNS/cert columns and
// reads "live"; one no live box reports reads "pending", including one only a
// STALE box still remembers.
func TestAPIDomainList(t *testing.T) {
	fx, member := instanceFixture(t, "code-dom-list")
	ctx := context.Background()
	now := time.Now()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "other", "alice@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	attachDomain(t, fx, member, "live.example.com", "go.tito.io")
	attachDomain(t, fx, member, "pending.example.com", "go.tito.io")
	attachDomain(t, fx, member, "stale.example.com", "go.tito.io")
	if _, _, err := domains.AttachClaim(ctx, fx.rel, domains.Claim{
		Host: "elsewhere.example.com", Account: "bab", App: "other",
		Route: "other.go.tito.io", CreatedAt: now.UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	if err := status.WriteBox(ctx, fx.rel, status.Box{
		GeneratedAt: now, Label: "ada-reporting", Region: "eu-west-1",
		Metrics: &status.BoxMetrics{Aliases: map[string]status.AliasReading{
			"live.example.com":      {Route: "go.tito.io", DNSStatus: "ok", CertExpiresAt: 1786000000},
			"elsewhere.example.com": {Route: "other.go.tito.io", DNSStatus: "ok"},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	// A box that stopped reporting drops OUT of the join (the stagedVersions
	// rule): its last-known reading must not go on answering as if current.
	if err := status.WriteBox(ctx, fx.rel, status.Box{
		GeneratedAt: now.Add(-2 * time.Hour), Label: "bob-silent", Region: "eu-west-1",
		Metrics: &status.BoxMetrics{Aliases: map[string]status.AliasReading{
			"stale.example.com": {Route: "go.tito.io", DNSStatus: "ok", CertExpiresAt: 1786000000},
		}},
	}); err != nil {
		t.Fatal(err)
	}
	code, _, out := rawReq(t, http.MethodGet, domainsURL(fx, "bab", "titogo"), member, "")
	if code != http.StatusOK {
		t.Fatalf("list = %d %s, want 200", code, out)
	}
	var got domainListResp
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("list body %s: %v", out, err)
	}
	if len(got.Domains) != 3 {
		t.Fatalf("list = %+v, want exactly this app's three claims", got.Domains)
	}
	byHost := map[string]struct {
		Host          string `json:"host"`
		Route         string `json:"route"`
		Status        string `json:"status"`
		DNSStatus     string `json:"dns_status"`
		CertExpiresAt int64  `json:"cert_expires_at"`
	}{}
	for _, d := range got.Domains {
		byHost[d.Host] = d
	}
	if _, ok := byHost["elsewhere.example.com"]; ok {
		t.Fatalf("another app's claim is in this app's listing: %+v", got.Domains)
	}
	live := byHost["live.example.com"]
	if live.Status != "live" || live.DNSStatus != "ok" || live.CertExpiresAt != 1786000000 || live.Route != "go.tito.io" {
		t.Fatalf("reported hostname = %+v, want live with its DNS/cert columns", live)
	}
	if p := byHost["pending.example.com"]; p.Status != "pending" || p.DNSStatus != "" || p.CertExpiresAt != 0 {
		t.Fatalf("unreported hostname = %+v, want pending with no readings", p)
	}
	if s := byHost["stale.example.com"]; s.Status != "pending" || s.DNSStatus != "" {
		t.Fatalf("hostname only a stale box reports = %+v, want pending", s)
	}
}

// domainEvents counts this app's audit rows whose action starts "domain-".
func domainEvents(t *testing.T, fx *consoleFixture) int {
	t.Helper()
	events, err := fx.st.Events(OpsAccountID, "titogo", 50)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, e := range events {
		if strings.HasPrefix(e.Action, "domain-") {
			n++
		}
	}
	return n
}

// TestAPIDomainSerialBump: boxes converge off control/serial, so every
// EFFECTIVE write announces itself — and the two no-ops, a re-attach that
// changed nothing and a detach that removed nothing, announce nothing and
// write no audit row. That matters more than it looks: titogo's router
// re-attaches its hostnames on every reload pass, so redundant attaches are
// the STEADY STATE — a bump per pass would keep the whole fleet converging
// onto nothing, and an audit row per pass would bury the tenant's log.
func TestAPIDomainSerialBump(t *testing.T) {
	fx, member := instanceFixture(t, "code-dom-serial")
	if got := serial(t, fx); got != 0 {
		t.Fatalf("serial before any domain write = %d, want 0", got)
	}
	attachDomain(t, fx, member, "tickets.example.com", "go.tito.io")
	if got := serial(t, fx); got != 1 {
		t.Fatalf("serial after an attach = %d, want 1", got)
	}
	if got := domainEvents(t, fx); got != 1 {
		t.Fatalf("audit rows after an attach = %d, want 1", got)
	}
	// The router's steady state: the same attach again, changing nothing.
	if got := attachDomain(t, fx, member, "tickets.example.com", "go.tito.io"); got.Created {
		t.Fatalf("no-op re-attach = %+v, want created false", got)
	}
	if got := serial(t, fx); got != 1 {
		t.Fatalf("serial after a no-op re-attach = %d, want it unmoved at 1", got)
	}
	if got := domainEvents(t, fx); got != 1 {
		t.Fatalf("audit rows after a no-op re-attach = %d, want it unmoved at 1", got)
	}
	// A converge IS a write: new route, so the fleet hears about it.
	if got := attachDomain(t, fx, member, "tickets.example.com", "two.go.tito.io"); got.Created {
		t.Fatalf("converge attach = %+v, want created false", got)
	}
	if got := serial(t, fx); got != 2 {
		t.Fatalf("serial after a converge = %d, want 2", got)
	}
	if got := domainEvents(t, fx); got != 2 {
		t.Fatalf("audit rows after a converge = %d, want 2", got)
	}
	if code, _, out := rawReq(t, http.MethodDelete,
		domainsURL(fx, "bab", "titogo")+"/tickets.example.com", member, ""); code != http.StatusOK {
		t.Fatalf("detach = %d %s, want 200", code, out)
	}
	if got := serial(t, fx); got != 3 {
		t.Fatalf("serial after an effective detach = %d, want 3", got)
	}
	if got := domainEvents(t, fx); got != 3 {
		t.Fatalf("audit rows after an effective detach = %d, want 3", got)
	}
	if code, _, out := rawReq(t, http.MethodDelete,
		domainsURL(fx, "bab", "titogo")+"/never.example.com", member, ""); code != http.StatusOK {
		t.Fatalf("no-op detach = %d %s, want 200", code, out)
	}
	if got := serial(t, fx); got != 3 {
		t.Fatalf("serial after a no-op detach = %d, want it unmoved at 3", got)
	}
	if got := domainEvents(t, fx); got != 3 {
		t.Fatalf("audit rows after a no-op detach = %d, want it unmoved at 3", got)
	}
}

// attachBodyKind is attachBody with the deploy extras (#82): kind and/or
// channel ride the same POST body; empty fields are simply absent, matching
// what the client sends (omitempty).
func attachBodyKind(host, route, kind, channel string) string {
	m := map[string]string{"host": host}
	if route != "" {
		m["route"] = route
	}
	if kind != "" {
		m["kind"] = kind
	}
	if channel != "" {
		m["channel"] = channel
	}
	b, err := json.Marshal(m)
	if err != nil {
		panic(err)
	}
	return string(b)
}

// TestAPIDomainAttachKindValidation pins the two 400s the kind extension
// adds: route and kind together (an alias target and a first-route mint are
// two different instructions), and any kind but "static" (nothing else can
// be minted from a domain attach). Neither writes a claim.
func TestAPIDomainAttachKindValidation(t *testing.T) {
	fx, member := instanceFixture(t, "code-dom-kind-400")
	for name, body := range map[string]string{
		"route and kind together": attachBodyKind("both.example.com", "go.tito.io", "static", ""),
		"kind other than static":  attachBodyKind("both.example.com", "", "binary", ""),
	} {
		code, _, out := rawReq(t, http.MethodPost, domainsURL(fx, "bab", "titogo"), member, body)
		if code != http.StatusBadRequest {
			t.Errorf("%s = %d %s, want 400", name, code, out)
		}
		claimAbsent(t, fx, "both.example.com")
	}
}

// TestAPIDomainAttachKindStaticFirstRoute: kind=static against an app with
// no ready route runs the shared attach core's first-route branch — the
// claim (empty stored route) AND a declared static provision record land,
// and the answer's route is the host itself, the primary the record just
// declared. This is `carlos deploy -kind static -host <h>`'s server half.
func TestAPIDomainAttachKindStaticFirstRoute(t *testing.T) {
	fx, member := instanceFixture(t, "code-dom-kind-first")
	// The fixture registry holds no titogo routes, so the core has nothing
	// to alias; the first-route branch needs something shipped to resolve
	// the record's channel from.
	shipVersion(t, fx, "titogo", "v1")
	seedChannel(t, fx, "titogo", "canary/live", "v1")
	const host = "fresh.example.com"

	code, _, out := rawReq(t, http.MethodPost, domainsURL(fx, "bab", "titogo"), member,
		attachBodyKind(host, "", "static", ""))
	if code != http.StatusOK {
		t.Fatalf("attach = %d %s, want 200", code, out)
	}
	var got domainAttachResp
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("attach body %s: %v", out, err)
	}
	if got != (domainAttachResp{Host: host, Route: host, Created: true}) {
		t.Fatalf("attach answer = %+v, want route == host (the first-route primary) and created true", got)
	}
	c := claimOf(t, fx, host)
	if c.Route != "" || c.Account != "bab" || c.App != "titogo" {
		t.Fatalf("claim = %+v, want a first-route claim (empty stored route) for bab/titogo", *c)
	}
	rec, err := provision.GetRecord(context.Background(), fx.rel, "bab", "titogo", host)
	if err != nil {
		t.Fatalf("record: %v, want the declared static record", err)
	}
	if rec.Kind != "static" || rec.Channel != "canary/live" || rec.Slug != "" {
		t.Fatalf("record = %+v, want a static record on canary/live", *rec)
	}
}

// TestAPIDomainAttachKindStaticWithReadyRouteAliases: the same kind=static
// body against an app that DOES hold a ready route is an ordinary alias —
// the core answers its own question and nothing static is minted: the claim
// stores the ready route, the answer reports it, and no provision record
// appears at the host's key.
func TestAPIDomainAttachKindStaticWithReadyRouteAliases(t *testing.T) {
	fx, member := instanceFixture(t, "code-dom-kind-alias")
	fx.srv.cfg.Registry = attachRegistry(t,
		registry.Route{Host: "titogo.bab.oncarlos.test", Kind: "static", App: "titogo",
			Account: "bab", Channel: "canary/live", Status: "ready"},
	)
	const host = "alias.example.com"

	code, _, out := rawReq(t, http.MethodPost, domainsURL(fx, "bab", "titogo"), member,
		attachBodyKind(host, "", "static", ""))
	if code != http.StatusOK {
		t.Fatalf("attach = %d %s, want 200", code, out)
	}
	var got domainAttachResp
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("attach body %s: %v", out, err)
	}
	if got != (domainAttachResp{Host: host, Route: "titogo.bab.oncarlos.test", Created: true}) {
		t.Fatalf("attach answer = %+v, want the ready route as the alias target", got)
	}
	if c := claimOf(t, fx, host); c.Route != "titogo.bab.oncarlos.test" {
		t.Fatalf("claim = %+v, want the alias claim naming the ready route", *c)
	}
	if _, err := provision.GetRecord(context.Background(), fx.rel, "bab", "titogo", host); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("record: %v, want NONE — an alias attach must not mint a static record", err)
	}
}
