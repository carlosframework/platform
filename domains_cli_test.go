// Tests for the `carlos domains` verb family — the CLI door onto
// internal/console/apidomains.go (Task 10, issue #151). Same two-layer shape
// fleets_cli_test.go established: apiSession-level tests drive the three new
// client methods (apimode.go) directly against an httptest fake console
// (path, body, wire-shape round trips), and RunDomains-level tests drive the
// full verb (flag parsing, printing) against the same kind of fake console,
// credentials written straight to disk. Usage-error paths (log.Fatal, would
// kill an in-process test binary) run as a real subprocess, carlosTestEnv +
// scratch cmd.Dir per AGENTS.md's rule.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// ---- apiSession-level: path + body + wire-shape round trips ---------------

// TestAPISessionDomainAttach: domainAttach POSTs {host,route} to the app's
// domains door and decodes created + the route the server resolved.
func TestAPISessionDomainAttach(t *testing.T) {
	var gotPath, gotMethod string
	var gotBody struct{ Host, Route string }
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod = r.URL.Path, r.Method
		json.NewDecoder(r.Body).Decode(&gotBody)
		json.NewEncoder(w).Encode(map[string]any{
			"host": gotBody.Host, "route": gotBody.Route, "created": true,
		})
	}))
	defer ts.Close()
	s := newTestSession(ts.URL)

	created, route, err := s.domainAttach(context.Background(), apiAcct{Seg: "bab"}, "tito",
		"tickets.example.com", "slug.go.tito.io", "", "", nil, nil)
	if err != nil {
		t.Fatalf("domainAttach: %v", err)
	}
	if gotPath != "/api/cli/apps/bab/tito/domains" || gotMethod != http.MethodPost {
		t.Fatalf("request = %s %s, want POST .../tito/domains", gotMethod, gotPath)
	}
	if gotBody.Host != "tickets.example.com" || gotBody.Route != "slug.go.tito.io" {
		t.Fatalf("body = %+v", gotBody)
	}
	if !created || route != "slug.go.tito.io" {
		t.Fatalf("domainAttach = created=%v route=%q", created, route)
	}
}

// TestAPISessionDomainAttachNoOp: created=false round-trips (the re-attach,
// nothing-changed case), and the server's resolved route still comes back
// even when the caller sent none.
func TestAPISessionDomainAttachNoOp(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{
			"host": "tickets.example.com", "route": "default.go.tito.io", "created": false,
		})
	}))
	defer ts.Close()
	s := newTestSession(ts.URL)

	created, route, err := s.domainAttach(context.Background(), apiAcct{Seg: "bab"}, "tito",
		"tickets.example.com", "", "", "", nil, nil)
	if err != nil {
		t.Fatalf("domainAttach: %v", err)
	}
	if created || route != "default.go.tito.io" {
		t.Fatalf("domainAttach = created=%v route=%q, want created=false route=default.go.tito.io", created, route)
	}
}

// TestAPISessionDomainAttachConflict: a 409 surfaces the server's
// "hostname unavailable" message verbatim, apiErrorFromBody's json-first
// decode doing the work — no special-casing needed on this side.
func TestAPISessionDomainAttachConflict(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		json.NewEncoder(w).Encode(map[string]any{"error": "hostname unavailable"})
	}))
	defer ts.Close()
	s := newTestSession(ts.URL)

	_, _, err := s.domainAttach(context.Background(), apiAcct{Seg: "bab"}, "tito", "taken.example.com", "", "", "", nil, nil)
	if err == nil || err.Error() != "hostname unavailable" {
		t.Fatalf("domainAttach against 409 = %v, want exactly \"hostname unavailable\"", err)
	}
}

// TestAPISessionDomainAttachWildcardRefusal: a 422 (the wildcard/catchall
// gate) surfaces its own message verbatim too — the CNAME record the caller
// needs to create, exactly as the door wrote it, not summarized.
func TestAPISessionDomainAttachWildcardRefusal(t *testing.T) {
	const msg = "create CNAME _acme-challenge.tickets.example.com -> _acme-challenge.tickets.example.com.acme.oncarlos.com, then retry"
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnprocessableEntity)
		json.NewEncoder(w).Encode(map[string]any{"error": msg})
	}))
	defer ts.Close()
	s := newTestSession(ts.URL)

	yes := true
	_, _, err := s.domainAttach(context.Background(), apiAcct{Seg: "bab"}, "tito", "tickets.example.com", "", "", "", &yes, nil)
	if err == nil || err.Error() != msg {
		t.Fatalf("domainAttach against a 422 = %v, want exactly %q", err, msg)
	}
}

// TestAPISessionDomainAttachWildcardCatchallWireShape: wildcard/catchall
// pointers marshal only when non-nil — nil never reaches the wire at all
// (omitempty on a nil *bool), so a caller that names neither sends a body
// indistinguishable from the pre-Task-5 shape.
func TestAPISessionDomainAttachWildcardCatchallWireShape(t *testing.T) {
	var gotBody map[string]json.RawMessage
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&gotBody)
		json.NewEncoder(w).Encode(map[string]any{"host": "tickets.example.com", "route": "go.tito.io", "created": true})
	}))
	defer ts.Close()
	s := newTestSession(ts.URL)

	// Neither named: the wire body must carry no "wildcard"/"catchall" keys
	// at all, not false-valued ones — an absent key is what "leave
	// unchanged" means to the door.
	if _, _, err := s.domainAttach(context.Background(), apiAcct{Seg: "bab"}, "tito", "tickets.example.com", "", "", "", nil, nil); err != nil {
		t.Fatalf("domainAttach: %v", err)
	}
	if _, ok := gotBody["wildcard"]; ok {
		t.Fatalf("body = %v, want no wildcard key when nil", gotBody)
	}
	if _, ok := gotBody["catchall"]; ok {
		t.Fatalf("body = %v, want no catchall key when nil", gotBody)
	}

	// wildcard named true, catchall named false: both keys present, with
	// their own values — false is a real request ("turn it off"), not an
	// absence.
	yes, no := true, false
	if _, _, err := s.domainAttach(context.Background(), apiAcct{Seg: "bab"}, "tito", "tickets.example.com", "", "", "", &yes, &no); err != nil {
		t.Fatalf("domainAttach: %v", err)
	}
	var w, c bool
	if err := json.Unmarshal(gotBody["wildcard"], &w); err != nil || !w {
		t.Fatalf("wildcard = %v (err %v), want true", gotBody["wildcard"], err)
	}
	if err := json.Unmarshal(gotBody["catchall"], &c); err != nil || c {
		t.Fatalf("catchall = %v (err %v), want false", gotBody["catchall"], err)
	}
}

// TestAPISessionDomainDetach: domainDetach DELETEs with the host
// path-escaped and decodes removed.
func TestAPISessionDomainDetach(t *testing.T) {
	var gotPath, gotMethod string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod = r.URL.EscapedPath(), r.Method
		json.NewEncoder(w).Encode(map[string]any{"host": "tickets.example.com", "removed": true})
	}))
	defer ts.Close()
	s := newTestSession(ts.URL)

	removed, err := s.domainDetach(context.Background(), apiAcct{Seg: "bab"}, "tito", "tickets.example.com")
	if err != nil {
		t.Fatalf("domainDetach: %v", err)
	}
	if gotMethod != http.MethodDelete {
		t.Fatalf("method = %s, want DELETE", gotMethod)
	}
	if gotPath != "/api/cli/apps/bab/tito/domains/tickets.example.com" {
		t.Fatalf("path = %s, want the app's domains door with the host appended", gotPath)
	}
	if !removed {
		t.Fatal("removed = false, want true")
	}
}

// TestAPISessionDomainDetachWasNotAttached: removed=false round-trips
// unchanged — the door's own three-ways-the-same neutrality (spec §5).
func TestAPISessionDomainDetachWasNotAttached(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewEncoder(w).Encode(map[string]any{"host": "ghost.example.com", "removed": false})
	}))
	defer ts.Close()
	s := newTestSession(ts.URL)

	removed, err := s.domainDetach(context.Background(), apiAcct{Seg: "bab"}, "tito", "ghost.example.com")
	if err != nil {
		t.Fatalf("domainDetach: %v", err)
	}
	if removed {
		t.Fatal("removed = true, want false")
	}
}

// TestAPISessionDomainList: domainList GETs the domains door and decodes the
// "domains" wrapper, tolerating rows that omit dns_status/cert_expires_at
// (a claim no live box has materialized yet — apidomains.go's "pending").
func TestAPISessionDomainList(t *testing.T) {
	var gotPath, gotMethod string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod = r.URL.Path, r.Method
		json.NewEncoder(w).Encode(map[string]any{
			"domains": []map[string]any{
				{"host": "tickets.example.com", "route": "slug.go.tito.io", "status": "live",
					"dns_status": "pointing", "cert_expires_at": 1799999999},
				{"host": "new.example.com", "route": "slug.go.tito.io", "status": "pending"},
			},
		})
	}))
	defer ts.Close()
	s := newTestSession(ts.URL)

	recs, err := s.domainList(context.Background(), apiAcct{Seg: "bab"}, "tito")
	if err != nil {
		t.Fatalf("domainList: %v", err)
	}
	if gotPath != "/api/cli/apps/bab/tito/domains" || gotMethod != http.MethodGet {
		t.Fatalf("request = %s %s, want GET .../tito/domains", gotMethod, gotPath)
	}
	if len(recs) != 2 {
		t.Fatalf("domainList returned %d records, want 2", len(recs))
	}
	if recs[0].Host != "tickets.example.com" || recs[0].Route != "slug.go.tito.io" ||
		recs[0].Status != "live" || recs[0].DNSStatus != "pointing" || recs[0].CertExpiresAt != 1799999999 {
		t.Fatalf("recs[0] = %+v", recs[0])
	}
	if recs[1].Host != "new.example.com" || recs[1].Status != "pending" ||
		recs[1].DNSStatus != "" || recs[1].CertExpiresAt != 0 {
		t.Fatalf("recs[1] = %+v, want empty dns_status and zero cert_expires_at", recs[1])
	}
}

// TestAPISessionDomainDoorsSurfaceServerErrors: a non-2xx from any of the
// three domain doors surfaces an error rather than a swallowed one.
func TestAPISessionDomainDoorsSurfaceServerErrors(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		w.Write([]byte("404 page not found\n"))
	}))
	defer ts.Close()
	s := newTestSession(ts.URL)
	acct := apiAcct{Seg: "bab"}

	if _, _, err := s.domainAttach(context.Background(), acct, "ghost", "x.example.com", "", "", "", nil, nil); err == nil {
		t.Fatal("domainAttach against a 404 must error")
	}
	if _, err := s.domainDetach(context.Background(), acct, "ghost", "x.example.com"); err == nil {
		t.Fatal("domainDetach against a 404 must error")
	}
	if _, err := s.domainList(context.Background(), acct, "ghost"); err == nil {
		t.Fatal("domainList against a 404 must error")
	}
}

// ---- RunDomains-level: full verb, flag parsing + printing -----------------

// fakeDomainsConsole is a minimal in-process console answering every
// domains door with fixed, easily-asserted bodies.
type fakeDomainsConsole struct {
	ts             *httptest.Server
	lastAttachPath string
	lastAttachBody struct {
		Host, Route        string
		Wildcard, Catchall *bool
		Platform           bool
	}
	attachCreated  bool
	lastDetachPath string
	detachRemoved  bool
	// paths is what the per-host GET answers as the hostname's PUBLISHED
	// prefix map, and lastPathsPath records the URL it was asked for. nil
	// means the console sends no `paths` key at all — the shape a deployment
	// predating path routing sends.
	paths         map[string]string
	lastPathsPath string
	// The paths PUT (#1722): its body, raw, so a test can tell an empty map
	// from a null or an absent field; how many PUTs arrived; and whether it
	// answers changed. A PUT also becomes the map the GET answers.
	lastPathsPut   map[string]json.RawMessage
	pathsPuts      int
	pathsUnchanged bool
	// placements is what the placements GET answers, and
	// lastPlacementsPath records the URL it was asked for.
	placements         map[string]any
	lastPlacementsPath string
	// The placements PUT: the body it was sent, raw by key so a test can
	// tell an absent key from a false one, and its answer. putStatus 0 is
	// 200 with placements; putBody, when set, is written verbatim.
	lastPlacementsPut map[string]json.RawMessage
	putStatus         int
	putBody           string
}

func newFakeDomainsConsole(t *testing.T) *fakeDomainsConsole {
	t.Helper()
	fc := &fakeDomainsConsole{attachCreated: true, detachRemoved: true}
	fc.ts = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/cli/apps":
			// The memberships fetch resolvedAccount makes when -account is
			// omitted (project-defaults spec) — before this row existed the
			// catch-all GET below answered it with domains JSON, which
			// decodes to zero memberships and a fatal.
			json.NewEncoder(w).Encode(map[string]any{"accounts": []map[string]any{
				{"sqid": "bab", "name": "ops", "role": "owner", "apps": []string{"tito"}},
			}})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/domains"):
			fc.lastAttachPath = r.URL.Path
			json.NewDecoder(r.Body).Decode(&fc.lastAttachBody)
			route := fc.lastAttachBody.Route
			if route == "" {
				route = "default.go.tito.io"
			}
			json.NewEncoder(w).Encode(map[string]any{
				"host": fc.lastAttachBody.Host, "route": route, "created": fc.attachCreated,
			})
		case r.Method == http.MethodDelete:
			fc.lastDetachPath = r.URL.Path
			json.NewEncoder(w).Encode(map[string]any{"host": "x", "removed": fc.detachRemoved})
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/placements"):
			fc.lastPlacementsPath = r.URL.Path
			fc.lastPlacementsPut = nil
			json.NewDecoder(r.Body).Decode(&fc.lastPlacementsPut)
			if fc.putStatus != 0 {
				w.WriteHeader(fc.putStatus)
			}
			if fc.putBody != "" {
				w.Write([]byte(fc.putBody))
				return
			}
			json.NewEncoder(w).Encode(fc.placements)
		case r.Method == http.MethodPut && strings.HasSuffix(r.URL.Path, "/paths"):
			fc.pathsPuts++
			fc.lastPathsPut = nil
			json.NewDecoder(r.Body).Decode(&fc.lastPathsPut)
			var m map[string]string
			json.Unmarshal(fc.lastPathsPut["paths"], &m)
			fc.paths = m
			json.NewEncoder(w).Encode(map[string]any{"host": "ti.to", "prefixes": len(m), "changed": !fc.pathsUnchanged})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/placements"):
			fc.lastPlacementsPath = r.URL.Path
			json.NewEncoder(w).Encode(fc.placements)
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/domains/"):
			// The per-host claim door, which carries the published prefix
			// map. Matched BEFORE the catch-all list GET below, which would
			// otherwise answer it with a list body and no `paths` key at all
			// — making an assertion about the map impossible to distinguish
			// from a client that never read it.
			fc.lastPathsPath = r.URL.Path
			body := map[string]any{"domain": map[string]any{"host": "tickets.example.com"}}
			if fc.paths != nil {
				body["paths"] = fc.paths
			}
			json.NewEncoder(w).Encode(body)
		case r.Method == http.MethodGet:
			json.NewEncoder(w).Encode(map[string]any{
				"domains": []map[string]any{
					{"host": "tickets.example.com", "route": "slug.go.tito.io", "status": "live",
						"dns_status": "pointing", "cert_expires_at": 1799999999,
						"wildcard": true, "catchall": true, "delegation_status": "delegated"},
					{"host": "new.example.com", "route": "slug.go.tito.io", "status": "pending",
						"wildcard": false, "catchall": false},
					// guide.example.com is not pointing yet and carries guidance —
					// the row TestRunDomainsAttachPrintsDNSGuidanceWhenNotPointing
					// and TestRunDomainsListPrintsTable's GUIDANCE-column assertion
					// exercise, alongside tickets.example.com's pointing case and
					// new.example.com's no-guidance-yet ("pending", no dns_status
					// sent at all) case above.
					{"host": "guide.example.com", "route": "default.go.tito.io", "status": "pending",
						"dns_status": "elsewhere",
						"guidance":   "Point an A record for guide.example.com at 203.0.113.5. Checks run every few minutes."},
					// flaky.example.com's lookup FAILED on the box (our resolver,
					// not the member's record) — the door sends "unresolved" with
					// no guidance, and TestRunDomainsListRendersUnresolvedHonestly
					// pins that the CLI prints it as such, never as "pending" (no
					// answer yet) and never with a "Create:" instruction.
					{"host": "flaky.example.com", "route": "default.go.tito.io", "status": "live",
						"dns_status": "unresolved"},
					// An instance catch-all and one name derived from it.
					{"host": "*.teams.example.com", "route": "", "status": "live", "state": "live",
						"instances": true},
					{"host": "acme.teams.example.com", "route": "acme.go.tito.io", "status": "live", "state": "live",
						"dns_status": "pointing", "via": "*.teams.example.com"},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(fc.ts.Close)
	return fc
}

// domainsCLIFixture wires up a fake console plus a credential pointed at it,
// entirely in-process — the same shape fleetsCLIFixture uses.
func domainsCLIFixture(t *testing.T) *fakeDomainsConsole {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CARLOS_CONSOLE", "")
	t.Setenv("CARLOS_DEPLOYMENT_BUCKET", "")
	t.Setenv("CARLOS_DEPLOYMENT_DIR", "")
	t.Chdir(t.TempDir())
	creds := filepath.Join(home, "carlos-credentials")
	t.Setenv("CARLOS_CREDENTIALS", creds)
	fc := newFakeDomainsConsole(t)
	writeTestCredential(t, creds, fc.ts.URL)
	return fc
}

// TestRunDomainsAttachPrintsAttached also pins the no-infra completion the
// spec asks for (§5): a successful attach re-fetches the domain list and
// prints the just-attached host's own DNS stamp — here "pointing", since
// the fake's fixed GET row for tickets.example.com already carries it — so
// the command answers "is this live?" without a second `carlos domains
// list`.
func TestRunDomainsAttachPrintsAttached(t *testing.T) {
	fc := domainsCLIFixture(t)
	fc.attachCreated = true
	buf := captureStdout(t)

	runDomains([]string{"attach", "-app", "tito", "-route", "slug.go.tito.io", "tickets.example.com"})

	if fc.lastAttachBody.Host != "tickets.example.com" || fc.lastAttachBody.Route != "slug.go.tito.io" {
		t.Fatalf("console saw body %+v", fc.lastAttachBody)
	}
	out := buf.String()
	if !strings.Contains(out, "attached tickets.example.com -> slug.go.tito.io") {
		t.Fatalf("stdout = %q, want the attached confirmation", out)
	}
	if !strings.Contains(out, "DNS: pointing") {
		t.Fatalf("stdout = %q, want the DNS stamp line completing the job", out)
	}
}

// TestRunDomainsAttachPrintsDNSGuidanceWhenNotPointing pins the other arm:
// a host whose DNS is not pointing yet gets the console's own guidance text
// verbatim, ending the command's output with exactly what the member still
// has to do (spec §5's "completes the job or says exactly what is left").
func TestRunDomainsAttachPrintsDNSGuidanceWhenNotPointing(t *testing.T) {
	domainsCLIFixture(t)
	buf := captureStdout(t)

	runDomains([]string{"attach", "-app", "tito", "-route", "default.go.tito.io", "guide.example.com"})

	want := "DNS: elsewhere — Point an A record for guide.example.com at 203.0.113.5. Checks run every few minutes."
	if out := buf.String(); !strings.Contains(out, want) {
		t.Fatalf("stdout = %q, want it to contain %q", out, want)
	}
}

// TestRunDomainsAttachPrintsUnresolvedHonestly: an attach onto a host whose
// DNS lookup FAILED (our resolver — flaky.example.com's fixed "unresolved"
// row, no guidance) must complete with that literal status, never with a
// "Create:" instruction telling the member to fix a record we never even
// managed to check.
func TestRunDomainsAttachPrintsUnresolvedHonestly(t *testing.T) {
	domainsCLIFixture(t)
	buf := captureStdout(t)

	runDomains([]string{"attach", "-app", "tito", "-route", "default.go.tito.io", "flaky.example.com"})

	out := buf.String()
	if !strings.Contains(out, "DNS: unresolved") {
		t.Fatalf("stdout = %q, want a plain \"DNS: unresolved\" line", out)
	}
	if strings.Contains(out, "Create:") {
		t.Fatalf("stdout = %q, must not print guidance for a lookup WE failed", out)
	}
}

func TestRunDomainsAttachPrintsAlreadyAttachedOnNoOp(t *testing.T) {
	fc := domainsCLIFixture(t)
	fc.attachCreated = false
	buf := captureStdout(t)

	runDomains([]string{"attach", "-app", "tito", "tickets.example.com"})

	if !strings.Contains(buf.String(), "already attached") {
		t.Fatalf("stdout = %q, want the already-attached confirmation", buf.String())
	}
}

func TestRunDomainsDetachPrintsDetached(t *testing.T) {
	fc := domainsCLIFixture(t)
	fc.detachRemoved = true
	buf := captureStdout(t)

	runDomains([]string{"detach", "-app", "tito", "tickets.example.com"})

	if !strings.HasSuffix(fc.lastDetachPath, "/domains/tickets.example.com") {
		t.Fatalf("detach path = %s, want it to end in the escaped host", fc.lastDetachPath)
	}
	if !strings.Contains(buf.String(), "detached tickets.example.com") {
		t.Fatalf("stdout = %q, want the detached confirmation", buf.String())
	}
}

func TestRunDomainsDetachPrintsWasNotAttached(t *testing.T) {
	fc := domainsCLIFixture(t)
	fc.detachRemoved = false
	buf := captureStdout(t)

	runDomains([]string{"detach", "-app", "tito", "ghost.example.com"})

	if !strings.Contains(buf.String(), "was not attached") {
		t.Fatalf("stdout = %q, want the was-not-attached confirmation", buf.String())
	}
}

// TestRunDomainsListPrintsTable: the list table carries every column
// (including the GUIDANCE column added for the no-infra rule — the DNS
// stamp alone tells a member DNS is wrong, but only guidance tells them
// what to do about it) and falls back to "-" for a row with no
// dns_status/cert_expires_at/guidance.
func TestRunDomainsListPrintsTable(t *testing.T) {
	domainsCLIFixture(t)
	buf := captureStdout(t)

	runDomains([]string{"list", "-app", "tito"})

	out := buf.String()
	for _, want := range []string{
		"HOST", "ROUTE", "STATE", "DNS", "CERT-EXPIRES", "WILDCARD", "CATCHALL", "DELEGATION", "GUIDANCE",
		"tickets.example.com", "slug.go.tito.io", "live", "pointing", "2027-01-15",
		"new.example.com", "pending",
		"guide.example.com", "elsewhere",
		"Point an A record for guide.example.com at 203.0.113.5. Checks run every few minutes.",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("stdout missing %q:\n%s", want, out)
		}
	}
	lines := strings.Split(out, "\n")
	var wildcardLine, plainLine string
	for _, l := range lines {
		if strings.Contains(l, "tickets.example.com") {
			wildcardLine = l
		}
		if strings.Contains(l, "new.example.com") {
			plainLine = l
		}
	}
	// tickets.example.com carries wildcard+catchall+delegated: "yes" twice
	// and "delegated" once, followed only by the trailing GUIDANCE cell —
	// "-" here, since the row is pointing and the door sends no guidance.
	if wildcardLine == "" {
		t.Fatal("no row for tickets.example.com")
	}
	if fields := strings.Fields(wildcardLine); len(fields) < 4 ||
		fields[len(fields)-4] != "yes" || fields[len(fields)-3] != "yes" ||
		fields[len(fields)-2] != "delegated" || fields[len(fields)-1] != "-" {
		t.Fatalf("wildcard row = %q, want yes/yes/delegated/- in the last four columns", wildcardLine)
	}
	// The pending row's dns/cert columns read "-", and wildcard/catchall are
	// blank (not "yes") with delegation and guidance both "-" — the door
	// omits both fields.
	if plainLine == "" {
		t.Fatal("no row for new.example.com")
	}
	if fields := strings.Fields(plainLine); len(fields) < 2 ||
		fields[len(fields)-2] != "-" || fields[len(fields)-1] != "-" {
		t.Fatalf("pending row = %q, want delegation and guidance \"-\"", plainLine)
	}
	if strings.Contains(plainLine, "yes") {
		t.Fatalf("pending row = %q, want no wildcard/catchall yes when both are false", plainLine)
	}
}

// TestRunDomainsListRendersUnresolvedHonestly pins the CLI's half of the
// consumer sweep: "unresolved" means the LOOKUP failed on the box (our
// resolver), not that the member's record is missing — the DNS column must
// print the literal status, never fall back to "pending" (which means "no
// answer yet", a different and better state), and the GUIDANCE column must
// stay "-" since the door sends none for it.
func TestRunDomainsListRendersUnresolvedHonestly(t *testing.T) {
	domainsCLIFixture(t)
	buf := captureStdout(t)

	runDomains([]string{"list", "-app", "tito"})

	var flakyLine string
	for _, l := range strings.Split(buf.String(), "\n") {
		if strings.Contains(l, "flaky.example.com") {
			flakyLine = l
		}
	}
	if flakyLine == "" {
		t.Fatal("no row for flaky.example.com")
	}
	fields := strings.Fields(flakyLine)
	if len(fields) < 4 {
		t.Fatalf("flaky row = %q, too few columns", flakyLine)
	}
	if dns := fields[3]; dns != "unresolved" {
		t.Fatalf("flaky row DNS column = %q, want the literal \"unresolved\" status (not \"pending\")", dns)
	}
	if guidance := fields[len(fields)-1]; guidance != "-" {
		t.Fatalf("flaky row GUIDANCE column = %q, want \"-\" — our lookup failure is not the member's problem to fix", guidance)
	}
	if strings.Contains(flakyLine, "Create:") || strings.Contains(flakyLine, "Point an A record") {
		t.Fatalf("flaky row = %q, must not tell the member to (re)point DNS we failed to check", flakyLine)
	}
}

// TestRunDomainsAttachWildcardFlagSentOnlyWhenNamed: -wildcard/-catchall are
// tri-state on the wire, the way -target already is on `apps place` —
// fs.Visit is what makes "not named" and "named false" distinguishable, and
// this is the regression that would silently break if runDomainsAttach ever
// switched to reading *wildcard/*catchall unconditionally.
func TestRunDomainsAttachWildcardFlagSentOnlyWhenNamed(t *testing.T) {
	fc := domainsCLIFixture(t)

	// Bare attach: neither flag named, neither pointer sent.
	runDomains([]string{"attach", "-app", "tito", "tickets.example.com"})
	if fc.lastAttachBody.Wildcard != nil || fc.lastAttachBody.Catchall != nil {
		t.Fatalf("bare attach body = %+v, want both wildcard and catchall unset", fc.lastAttachBody)
	}

	// -wildcard named (implicitly true): wildcard sent true, catchall still
	// unset — naming one flag must not touch the other.
	runDomains([]string{"attach", "-app", "tito", "-wildcard", "tickets.example.com"})
	if fc.lastAttachBody.Wildcard == nil || !*fc.lastAttachBody.Wildcard {
		t.Fatalf("wildcard body = %+v, want wildcard=true", fc.lastAttachBody)
	}
	if fc.lastAttachBody.Catchall != nil {
		t.Fatalf("wildcard body = %+v, want catchall still unset", fc.lastAttachBody)
	}

	// -wildcard=false named explicitly: a real request to turn it off, sent
	// as a present false, not treated as "not named".
	runDomains([]string{"attach", "-app", "tito", "-wildcard=false", "tickets.example.com"})
	if fc.lastAttachBody.Wildcard == nil || *fc.lastAttachBody.Wildcard {
		t.Fatalf("wildcard=false body = %+v, want wildcard present and false", fc.lastAttachBody)
	}

	// Both named: both sent.
	runDomains([]string{"attach", "-app", "tito", "-wildcard", "-catchall", "tickets.example.com"})
	if fc.lastAttachBody.Wildcard == nil || !*fc.lastAttachBody.Wildcard {
		t.Fatalf("both body = %+v, want wildcard=true", fc.lastAttachBody)
	}
	if fc.lastAttachBody.Catchall == nil || !*fc.lastAttachBody.Catchall {
		t.Fatalf("both body = %+v, want catchall=true", fc.lastAttachBody)
	}
}

// TestRunDomainsPathsPrintsThePublishedMap: the read surface for path
// routing. It prints the map as PUBLISHED, sorted by prefix, and says in
// words that this is desired state — because the other surface (`carlos
// routes`) prints the rows a box DERIVED, and the difference between the two
// is the whole diagnostic: the reconcile pass drops an entry whose target is
// not a same-account route on that box, so a prefix visible here and not
// there is a flip the deployment refused.
func TestRunDomainsPathsPrintsThePublishedMap(t *testing.T) {
	fc := domainsCLIFixture(t)
	// Deliberately out of alphabetical order in the map, and with one target
	// that is not a route of this deployment at all — the refused entry this
	// surface exists to make visible.
	fc.paths = map[string]string{
		"paulca":  "go.tito.io",
		"bigcorp": "not-deployed-here.example",
		"acme":    "go.tito.io",
	}
	buf := captureStdout(t)

	runDomains([]string{"paths", "-app", "tito", "ti.to"})

	out := buf.String()
	// It asked the per-host claim door for the hostname it was given.
	if !strings.HasSuffix(fc.lastPathsPath, "/domains/ti.to") {
		t.Fatalf("asked for %q, want the per-host claim door for ti.to", fc.lastPathsPath)
	}
	for _, want := range []string{
		"PREFIX", "TARGET",
		"/acme", "/bigcorp", "/paulca",
		"go.tito.io", "not-deployed-here.example",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("stdout missing %q:\n%s", want, out)
		}
	}
	// Sorted by prefix: a map has no order, and a listing that reshuffles
	// between calls is one nobody can diff.
	acme, bigcorp, paulca := strings.Index(out, "/acme"), strings.Index(out, "/bigcorp"), strings.Index(out, "/paulca")
	if !(acme < bigcorp && bigcorp < paulca) {
		t.Fatalf("rows are not prefix-sorted (acme=%d bigcorp=%d paulca=%d):\n%s", acme, bigcorp, paulca, out)
	}
	// And it says which KIND of state this is. Without that line a reader
	// takes a published map for what is serving, which is the exact confusion
	// that makes a refused flip look like a working one.
	if !strings.Contains(out, "published desired state") || !strings.Contains(out, "carlos routes") {
		t.Fatalf("stdout does not distinguish published state from what a box serves:\n%s", out)
	}
}

// TestRunDomainsPathsSaysSoWhenThereAreNone: a hostname with no prefix map
// prints a line, not a bare header. An older console sends no `paths` key at
// all and must read the same way — "this hostname splits no traffic by path"
// is the true answer for a deployment that has no path routing.
func TestRunDomainsPathsSaysSoWhenThereAreNone(t *testing.T) {
	for _, tc := range []struct {
		name  string
		paths map[string]string
	}{
		{"an empty published map", map[string]string{}},
		{"a console that predates path routing", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fc := domainsCLIFixture(t)
			fc.paths = tc.paths
			buf := captureStdout(t)

			runDomains([]string{"paths", "-app", "tito", "ti.to"})

			if out := buf.String(); !strings.Contains(out, "splits no traffic by path") {
				t.Fatalf("stdout = %q, want a line saying there are none", out)
			}
		})
	}
}

// TestRunDomainsPathsSetPublishesTheWholeMap (#1722): --set flags are the
// whole map, sent once to the paths door, never merged with what is
// published; the answer is said in words and the map is read back.
func TestRunDomainsPathsSetPublishesTheWholeMap(t *testing.T) {
	fc := domainsCLIFixture(t)
	fc.paths = map[string]string{"old": "old.example.com"}
	buf := captureStdout(t)

	runDomains([]string{"paths", "-app", "tito", "-set", "home=marketing.example.com", "-set", "docs=docs.example.com", "ti.to"})

	if fc.pathsPuts != 1 {
		t.Fatalf("paths PUTs = %d, want 1", fc.pathsPuts)
	}
	var sent map[string]string
	if err := json.Unmarshal(fc.lastPathsPut["paths"], &sent); err != nil {
		t.Fatalf("paths body %v: %v", fc.lastPathsPut, err)
	}
	if len(sent) != 2 || sent["home"] != "marketing.example.com" || sent["docs"] != "docs.example.com" {
		t.Fatalf("sent %v, want exactly the two --set prefixes (no merge with the published old)", sent)
	}
	out := buf.String()
	for _, want := range []string{"ti.to now splits its traffic by 2 path prefixes.", "/docs", "/home", "marketing.example.com"} {
		if !strings.Contains(out, want) {
			t.Fatalf("stdout missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "/old") {
		t.Fatalf("stdout still lists the replaced prefix:\n%s", out)
	}
}

// TestRunDomainsPathsClearSendsAnEmptyMap: --clear is {"paths": {}}, the
// door's spelling of "clear it", never a missing or null field (which the
// door refuses).
func TestRunDomainsPathsClearSendsAnEmptyMap(t *testing.T) {
	fc := domainsCLIFixture(t)
	fc.paths = map[string]string{"home": "marketing.example.com"}
	buf := captureStdout(t)

	runDomains([]string{"paths", "-app", "tito", "-clear", "ti.to"})

	if got := string(fc.lastPathsPut["paths"]); got != "{}" {
		t.Fatalf("--clear sent paths %q, want {}", got)
	}
	out := buf.String()
	if !strings.Contains(out, "ti.to no longer splits its traffic by path.") || !strings.Contains(out, "splits no traffic by path") {
		t.Fatalf("stdout = %q", out)
	}
}

// TestRunDomainsPathsFile: --file is the whole map from a JSON object, and
// an unchanged republish says so.
func TestRunDomainsPathsFile(t *testing.T) {
	fc := domainsCLIFixture(t)
	fc.pathsUnchanged = true
	f := filepath.Join(t.TempDir(), "paths.json")
	if err := os.WriteFile(f, []byte(`{"home": "marketing.example.com", "docs": "docs.example.com"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	buf := captureStdout(t)

	runDomains([]string{"paths", "-app", "tito", "-file", f, "ti.to"})

	var sent map[string]string
	json.Unmarshal(fc.lastPathsPut["paths"], &sent)
	if len(sent) != 2 || sent["docs"] != "docs.example.com" {
		t.Fatalf("sent %v, want the file's map", sent)
	}
	if out := buf.String(); !strings.Contains(out, "ti.to already had this map. nothing changed.") {
		t.Fatalf("stdout = %q", out)
	}
}

// TestRunDomainsPathsReadsALargeMap (#1722 review R2 P1-5): a map the
// console accepts reads back whole past getJSON's 1 MiB default.
func TestRunDomainsPathsReadsALargeMap(t *testing.T) {
	fc := domainsCLIFixture(t)
	fc.paths = map[string]string{}
	target := strings.Repeat("a", 120) + ".example.com"
	for i := 0; i < 10000; i++ {
		fc.paths[fmt.Sprintf("p%05d", i)] = target
	}
	if b, _ := json.Marshal(fc.paths); len(b) <= 1<<20 {
		t.Fatalf("fixture: the map is %d bytes as JSON, want over 1 MiB", len(b))
	}
	buf := captureStdout(t)

	runDomains([]string{"paths", "-app", "tito", "ti.to"})

	if out := buf.String(); !strings.Contains(out, "/p00000") || !strings.Contains(out, "/p09999") {
		t.Fatalf("read back %d bytes, want the whole map, /p00000 through /p09999", len(out))
	}
}

// TestRunDomainsPathsEmptyFileIsNotARead: --file "" names a write with a
// bad path; it never falls back to the read.
func TestRunDomainsPathsEmptyFileIsNotARead(t *testing.T) {
	if err := domainsPaths("ti.to", "tito", "", new(string), new(string), pathSet{}, "", true, false); err == nil {
		t.Fatal("--file \"\" was accepted")
	}
}

// TestReadPathsFileRefusesWhatAMapWouldHide: a duplicate prefix (which
// encoding/json would settle by keeping the last), a non-object, a
// non-string target and trailing data are refused, each naming the file.
func TestReadPathsFileRefusesWhatAMapWouldHide(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct{ name, body, want string }{
		{"duplicate", `{"docs": "a.example.com", "docs": "b.example.com"}`, "names the prefix docs twice"},
		{"array", `["docs"]`, "is not a JSON object of prefix to hostname"},
		{"null", `null`, "is not a JSON object of prefix to hostname"},
		{"number target", `{"docs": 1}`, "is not a JSON object of prefix to hostname"},
		{"wrapped", `{"paths": {"docs": "a.example.com"}}`, "is not a JSON object of prefix to hostname"},
		{"trailing", `{"docs": "a.example.com"} {}`, "is not a JSON object of prefix to hostname"},
		{"stray bracket", `{}]`, "is not a JSON object of prefix to hostname"},
		{"stray brace", `{"docs": "a.example.com"}}`, "is not a JSON object of prefix to hostname"},
	} {
		f := filepath.Join(dir, tc.name+".json")
		if err := os.WriteFile(f, []byte(tc.body), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := readPathsFile(f)
		if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), f) {
			t.Errorf("%s: err = %v, want %q naming the file", tc.name, err, tc.want)
		}
	}
	f := filepath.Join(dir, "empty.json")
	os.WriteFile(f, []byte(`{}`), 0o600)
	if m, err := readPathsFile(f); err != nil || m == nil || len(m) != 0 {
		t.Errorf("{}: got %v, %v; want an empty, non-nil map (a clear)", m, err)
	}
}

// ---- subprocess: the usage-error / bad-argument paths ---------------------

// TestDomainsCLIUsageErrors drives every domains verb with missing or
// malshaped arguments as a real subprocess (buildCarlos) — the only way to
// observe a log.Fatal/os.Exit refusal without killing the test binary.
// carlosTestEnv masks CARLOS_CREDENTIALS/HOME/CARLOS_CONSOLE and cmd.Dir is
// a scratch dir (AGENTS.md's rule), so a case that DID try to dial out would
// fail on "not logged in", not silently succeed.
func TestDomainsCLIUsageErrors(t *testing.T) {
	bin := buildCarlos(t)
	scratch := t.TempDir()
	env := carlosTestEnv(t)

	run := func(args ...string) (string, error) {
		cmd := exec.Command(bin, args...)
		cmd.Env = env
		cmd.Dir = scratch
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"domains no args", []string{"domains"}, "usage: carlos domains"},
		{"domains bogus verb", []string{"domains", "bogus"}, "usage: carlos domains"},
		// The no-app cases stop on the missing SESSION since the
		// project-defaults spec (2026-08-13): -app resolves once a session
		// exists, so with nothing configured the real blocker is named —
		// not a usage line for a flag that is no longer required.
		{"attach no app", []string{"domains", "attach", "tickets.example.com"}, "no deployment target configured"},
		{"attach no positional host", []string{"domains", "attach", "-app", "tito"}, "usage: carlos domains attach"},
		{"detach no app", []string{"domains", "detach", "tickets.example.com"}, "no deployment target configured"},
		{"detach no positional host", []string{"domains", "detach", "-app", "tito"}, "usage: carlos domains detach"},
		{"list no app", []string{"domains", "list"}, "no deployment target configured"},
		{"paths no app", []string{"domains", "paths", "ti.to"}, "no deployment target configured"},
		{"paths no positional host", []string{"domains", "paths", "-app", "tito"}, "usage: carlos domains paths"},
		{"placements no positional host", []string{"domains", "placements", "-app", "tito"}, "usage: carlos domains placements"},
		// The paths writer (#1722): one write at a time, and the shapes it
		// alone can see are refused before anything is sent.
		{"paths set and clear", []string{"domains", "paths", "-app", "tito", "-set", "docs=docs.example.com", "-clear", "ti.to"},
			"use one of --set, --file or --clear, not more than one"},
		{"paths set without =", []string{"domains", "paths", "-app", "tito", "-set", "docs", "ti.to"},
			"write each --set as prefix=hostname, like docs=docs.example.com"},
		{"paths empty file and clear", []string{"domains", "paths", "-app", "tito", "-file", "", "-clear", "ti.to"},
			"use one of --set, --file or --clear, not more than one"},
		{"paths set twice", []string{"domains", "paths", "-app", "tito", "-set", "docs=a.example.com", "-set", "docs=b.example.com", "ti.to"},
			"--set names the prefix docs twice. give each prefix once"},
		// A --set value is region=instance; without the "=" it is refused
		// before anything is sent (RD-42).
		{"placements set without =", []string{"domains", "placements", "-app", "tito", "-set", "shop-uk.example.net", "shop.example.com"},
			"write each --set as region=instance, like uk=shop-uk.example.net"},
		// The capabilities take effect only with --set: on a read they
		// would be ignored, so naming one there is a usage error.
		{"placements wildcard without set", []string{"domains", "placements", "-app", "tito", "-wildcard", "shop.example.com"},
			"usage: carlos domains placements"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := run(tc.args...)
			if err == nil {
				t.Fatalf("carlos %s exited 0, want a nonzero (usage) exit:\n%s", strings.Join(tc.args, " "), out)
			}
			if !strings.Contains(out, tc.want) {
				t.Fatalf("carlos %s output missing %q:\n%s", strings.Join(tc.args, " "), tc.want, out)
			}
		})
	}
}

// TestRunDomainsAttachPlatformFlag: --platform asks for the operator's door
// (#209) and is sent only when named.
func TestRunDomainsAttachPlatformFlag(t *testing.T) {
	fc := domainsCLIFixture(t)
	runDomains([]string{"attach", "-app", "tito", "tickets.example.com"})
	if fc.lastAttachBody.Platform {
		t.Fatalf("bare attach body = %+v, want platform unset", fc.lastAttachBody)
	}
	runDomains([]string{"attach", "-app", "tito", "--platform", "carloku.example.com"})
	if !fc.lastAttachBody.Platform || fc.lastAttachBody.Host != "carloku.example.com" {
		t.Fatalf("--platform body = %+v, want platform true", fc.lastAttachBody)
	}
}

// TestRunDomainsInstanceCatchall: the star is the whole instruction — the
// body carries the host and nothing else — and the list marks the
// catch-all and the names derived from it.
func TestRunDomainsInstanceCatchall(t *testing.T) {
	fc := domainsCLIFixture(t)
	fc.attachCreated = true
	buf := captureStdout(t)
	runDomains([]string{"attach", "-app", "tito", "*.teams.example.com"})
	if b := fc.lastAttachBody; b.Host != "*.teams.example.com" || b.Route != "" || b.Wildcard != nil || b.Catchall != nil || b.Platform {
		t.Fatalf("console saw body %+v", b)
	}
	if out := buf.String(); !strings.Contains(out, "attached *.teams.example.com -> <label>.teams.example.com for each instance") {
		t.Fatalf("stdout = %q", out)
	}

	buf = captureStdout(t)
	runDomains([]string{"list", "-app", "tito"})
	var head, derived string
	for _, l := range strings.Split(buf.String(), "\n") {
		if strings.HasPrefix(l, "*.teams.example.com") {
			head = l
		}
		if strings.HasPrefix(l, "acme.teams.example.com") {
			derived = l
		}
	}
	if !strings.Contains(head, "per-instance") || !strings.Contains(head, "instances") {
		t.Fatalf("catch-all row = %q", head)
	}
	if !strings.Contains(derived, "acme.go.tito.io") || !strings.Contains(derived, "via *.teams.example.com") {
		t.Fatalf("derived row = %q", derived)
	}

	fc.detachRemoved = true
	buf = captureStdout(t)
	runDomains([]string{"detach", "-app", "tito", "*.teams.example.com"})
	if !strings.HasSuffix(fc.lastDetachPath, "/domains/*.teams.example.com") {
		t.Fatalf("detach path = %s", fc.lastDetachPath)
	}
	if !strings.Contains(buf.String(), "detached *.teams.example.com") {
		t.Fatalf("stdout = %q, want the detached confirmation", buf.String())
	}
}

// TestAPISessionDomainPlacements: domainPlacements GETs the placements door
// for one hostname and decodes every field, aws_region included, and an
// empty boxes list as empty.
func TestAPISessionDomainPlacements(t *testing.T) {
	var gotPath, gotMethod string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod = r.URL.Path, r.Method
		w.Write([]byte(`{"host":"example.com","mode":"regional","route":"shop-ie.example.net","wildcard":true,"catchall":true,
			"placements":[
			 {"region":"ie","target":"shop-ie.example.net","ready":true,
			  "boxes":[{"box":"annie","eip":"203.0.113.10","aws_region":"eu-west-1","release":"v0.31.0","counted":true}]},
			 {"region":"uk","target":"shop-uk.example.net","ready":false,"reason":"no-serving-box","boxes":[]}]}`))
	}))
	defer ts.Close()
	s := newTestSession(ts.URL)

	got, err := s.domainPlacements(context.Background(), apiAcct{Seg: "bab"}, "shop", "example.com")
	if err != nil {
		t.Fatalf("domainPlacements: %v", err)
	}
	if gotPath != "/api/cli/apps/bab/shop/domains/example.com/placements" || gotMethod != http.MethodGet {
		t.Fatalf("request = %s %s, want GET .../shop/domains/example.com/placements", gotMethod, gotPath)
	}
	if got.Host != "example.com" || got.Mode != "regional" || got.Route != "shop-ie.example.net" ||
		!got.Wildcard || !got.Catchall || len(got.Placements) != 2 {
		t.Fatalf("answer = %+v", got)
	}
	ie, uk := got.Placements[0], got.Placements[1]
	wantBox := apiPlacementBox{Box: "annie", EIP: "203.0.113.10", AWSRegion: "eu-west-1", Release: "v0.31.0", Counted: true}
	if ie.Region != "ie" || ie.Target != "shop-ie.example.net" || !ie.Ready || ie.Reason != "" ||
		len(ie.Boxes) != 1 || ie.Boxes[0] != wantBox {
		t.Fatalf("ie = %+v, want ready with %+v", ie, wantBox)
	}
	if uk.Region != "uk" || uk.Ready || uk.Reason != "no-serving-box" || len(uk.Boxes) != 0 {
		t.Fatalf("uk = %+v, want not ready, no-serving-box, no boxes", uk)
	}
}

// TestRunDomainsPlacementsPrintsTable: a single-mode claim prints RD-7, the
// RD-5 table with one ready row whose ADDRESSES are its counted boxes' EIPs,
// and RD-8.
func TestRunDomainsPlacementsPrintsTable(t *testing.T) {
	fc := domainsCLIFixture(t)
	fc.placements = map[string]any{
		"host": "shop.example.com", "mode": "single", "route": "shop-ie.example.net",
		"placements": []map[string]any{{
			"region": "ie", "target": "shop-ie.example.net", "ready": true,
			"boxes": []map[string]any{
				{"box": "annie", "eip": "203.0.113.10", "aws_region": "eu-west-1", "release": "v0.30.2", "counted": true},
				{"box": "betty", "eip": "203.0.113.11", "aws_region": "eu-west-1", "release": "v0.30.2", "counted": false},
			},
		}},
	}
	buf := captureStdout(t)

	runDomains([]string{"placements", "-app", "tito", "shop.example.com"})

	if !strings.HasSuffix(fc.lastPlacementsPath, "/domains/shop.example.com/placements") {
		t.Fatalf("asked for %q, want the placements door for shop.example.com", fc.lastPlacementsPath)
	}
	out := buf.String()
	for _, want := range []string{
		"shop.example.com is served from shop-ie.example.net.",
		"point DNS for shop.example.com at the addresses of the ready regions, with latency-based routing.",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("stdout missing %q:\n%s", want, out)
		}
	}
	var header, row []string
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) > 0 && f[0] == "REGION" {
			header = f
		}
		if len(f) > 0 && f[0] == "ie" {
			row = f
		}
	}
	if strings.Join(header, " ") != "REGION INSTANCE READY ADDRESSES" {
		t.Fatalf("header = %q:\n%s", header, out)
	}
	if strings.Join(row, " ") != "ie shop-ie.example.net yes 203.0.113.10" {
		t.Fatalf("row = %q, want betty (not counted) left out of ADDRESSES:\n%s", row, out)
	}
}

// TestRunDomainsPlacementsPrintsTheReason: a region that is not ready says
// why, and with no ready region there is no DNS line.
func TestRunDomainsPlacementsPrintsTheReason(t *testing.T) {
	fc := domainsCLIFixture(t)
	fc.placements = map[string]any{
		"host": "shop.example.com", "mode": "single", "route": "shop-ie.example.net",
		"placements": []map[string]any{{
			"region": "", "target": "shop-ie.example.net", "ready": false, "reason": "no-serving-box", "boxes": []any{},
		}},
	}
	buf := captureStdout(t)

	runDomains([]string{"placements", "-app", "tito", "shop.example.com"})

	out := buf.String()
	if !strings.Contains(out, "no server in this region serves shop-ie.example.net yet.") {
		t.Fatalf("stdout missing the no-serving-box sentence:\n%s", out)
	}
	if strings.Contains(out, "point DNS") {
		t.Fatalf("stdout tells the member to point DNS with no ready region:\n%s", out)
	}
}

// regionalPlacementsAnswer is a regional claim's placements body: ie ready
// from annie, uk not ready with no serving box.
func regionalPlacementsAnswer() map[string]any {
	return map[string]any{
		"host": "shop.example.com", "mode": "regional", "route": "shop-ie.example.net",
		"placements": []map[string]any{
			{"region": "ie", "target": "shop-ie.example.net", "ready": true,
				"boxes": []map[string]any{{"box": "annie", "eip": "203.0.113.10", "aws_region": "eu-west-1", "release": "v0.31.0", "counted": true}}},
			{"region": "uk", "target": "shop-uk.example.net", "ready": false, "reason": "no-serving-box", "boxes": []any{}},
		},
	}
}

// TestRunDomainsPlacementsSendsTheWholeSet (Review Focus 3): every --set is
// sent in the order given and exactly as typed, the same region twice
// included (the console refuses that, RD-18, not the CLI); no capability
// key is sent when no flag is named. The answer prints RD-15 and the view.
func TestRunDomainsPlacementsSendsTheWholeSet(t *testing.T) {
	fc := domainsCLIFixture(t)
	fc.placements = regionalPlacementsAnswer()
	buf := captureStdout(t)

	runDomains([]string{"placements", "-app", "tito", "-account", "bab",
		"-set", "uk=shop-uk.example.net", "-set", "IE=Shop-IE.example.net", "-set", "uk=other.example.net", "shop.example.com"})

	if fc.lastPlacementsPath != "/api/cli/apps/bab/tito/domains/shop.example.com/placements" {
		t.Fatalf("PUT path = %q", fc.lastPlacementsPath)
	}
	var set []map[string]string
	if err := json.Unmarshal(fc.lastPlacementsPut["placements"], &set); err != nil {
		t.Fatalf("placements %s: %v", fc.lastPlacementsPut["placements"], err)
	}
	want := []map[string]string{
		{"region": "uk", "host": "shop-uk.example.net"},
		{"region": "IE", "host": "Shop-IE.example.net"},
		{"region": "uk", "host": "other.example.net"},
	}
	if len(set) != len(want) {
		t.Fatalf("placements sent = %v, want %v", set, want)
	}
	for i := range want {
		if set[i]["region"] != want[i]["region"] || set[i]["host"] != want[i]["host"] || len(set[i]) != 2 {
			t.Fatalf("placements sent = %v, want %v", set, want)
		}
	}
	if _, ok := fc.lastPlacementsPut["wildcard"]; ok {
		t.Fatalf("body = %v, want no wildcard key", fc.lastPlacementsPut)
	}
	if _, ok := fc.lastPlacementsPut["catchall"]; ok {
		t.Fatalf("body = %v, want no catchall key", fc.lastPlacementsPut)
	}
	out := buf.String()
	for _, line := range []string{
		"shop.example.com now serves from one instance in each of 2 regions.",
		"shop.example.com is a regional domain. each region serves it from its own instance.",
	} {
		if !strings.Contains(out, line) {
			t.Fatalf("stdout missing %q:\n%s", line, out)
		}
	}
	if strings.Index(out, "now serves") > strings.Index(out, "is a regional domain") {
		t.Fatalf("RD-15 comes after the view:\n%s", out)
	}
}

// TestRunDomainsPlacementsCapabilityFlagsSentOnlyWhenNamed: --wildcard and
// --catchall are sent only when named, an explicit false as false, as
// attach sends them.
func TestRunDomainsPlacementsCapabilityFlagsSentOnlyWhenNamed(t *testing.T) {
	fc := domainsCLIFixture(t)
	fc.placements = regionalPlacementsAnswer()
	captureStdout(t)
	base := []string{"placements", "-app", "tito", "-account", "bab", "-set", "ie=shop-ie.example.net"}
	for _, c := range []struct {
		name               string
		flags              []string
		wildcard, catchall string // "" absent
	}{
		{"neither", nil, "", ""},
		{"wildcard", []string{"-wildcard"}, "true", ""},
		{"wildcard false", []string{"-wildcard=false"}, "false", ""},
		{"catchall", []string{"-catchall"}, "", "true"},
		{"both", []string{"-wildcard", "-catchall"}, "true", "true"},
	} {
		runDomains(append(append(append([]string{}, base...), c.flags...), "shop.example.com"))
		for key, want := range map[string]string{"wildcard": c.wildcard, "catchall": c.catchall} {
			got, ok := fc.lastPlacementsPut[key]
			if (want == "") == ok || (ok && string(got) != want) {
				t.Errorf("%s: %s = %s (present %v), want %q", c.name, key, got, ok, want)
			}
		}
	}
}

// TestRunDomainsPlacementsPrintsRegionalView: the read of a regional claim
// prints RD-6, a row per region, the reason line of the region that is not
// ready, and RD-8 because one is.
func TestRunDomainsPlacementsPrintsRegionalView(t *testing.T) {
	fc := domainsCLIFixture(t)
	fc.placements = regionalPlacementsAnswer()
	buf := captureStdout(t)

	runDomains([]string{"placements", "-app", "tito", "-account", "bab", "shop.example.com"})

	if fc.lastPlacementsPut != nil {
		t.Fatalf("a read sent a PUT: %v", fc.lastPlacementsPut)
	}
	out := buf.String()
	for _, want := range []string{
		"shop.example.com is a regional domain. each region serves it from its own instance.",
		"uk: no server in this region serves shop-uk.example.net yet.",
		"point DNS for shop.example.com at the addresses of the ready regions, with latency-based routing.",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("stdout missing %q:\n%s", want, out)
		}
	}
	rows := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) == 4 {
			rows[f[0]] = strings.Join(f, " ")
		}
	}
	if rows["ie"] != "ie shop-ie.example.net yes 203.0.113.10" || rows["uk"] != "uk shop-uk.example.net no -" {
		t.Fatalf("rows = %v:\n%s", rows, out)
	}
	if strings.Contains(out, "now serves") {
		t.Fatalf("a read printed RD-15:\n%s", out)
	}
}

// TestAPISessionDomainPlacementsSet: the PUT's wire shape, its answer, and
// the two refusals the CLI reads itself: a bare 404 (a console without the
// door, Review Focus 5) is RD-16, and the 409 that carries "verify" (proof
// pending, no claim written) comes back with the record to publish.
func TestAPISessionDomainPlacementsSet(t *testing.T) {
	var (
		status int
		body   string
		got    map[string]json.RawMessage
		method string
	)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method = r.Method
		got = nil
		json.NewDecoder(r.Body).Decode(&got)
		if status != 0 {
			w.WriteHeader(status)
		}
		w.Write([]byte(body))
	}))
	defer ts.Close()
	s := newTestSession(ts.URL)
	ctx := context.Background()
	tru := true
	set := []apiPlacementIn{{Region: "ie", Host: "shop-ie.example.net"}}

	body = `{"host":"shop.example.com","mode":"regional","route":"shop-ie.example.net","placements":[{"region":"ie","target":"shop-ie.example.net","ready":false,"reason":"settling","boxes":[]}]}`
	pl, err := s.domainSetPlacements(ctx, apiAcct{Seg: "bab"}, "shop", "shop.example.com", set, &tru, nil)
	if err != nil || method != http.MethodPut || pl.Mode != "regional" || len(pl.Placements) != 1 || pl.Placements[0].Reason != "settling" {
		t.Fatalf("PUT = %s %+v, %v", method, pl, err)
	}
	if string(got["wildcard"]) != "true" || got["catchall"] != nil || string(got["placements"]) != `[{"region":"ie","host":"shop-ie.example.net"}]` {
		t.Fatalf("body = %v", got)
	}

	status, body = http.StatusNotFound, "404 page not found\n"
	if _, err := s.domainSetPlacements(ctx, apiAcct{Seg: "bab"}, "shop", "shop.example.com", set, nil, nil); err == nil ||
		err.Error() != "this console does not support regional domains yet." {
		t.Fatalf("bare 404 = %v, want RD-16", err)
	}
	// A 404 the console wrote itself is its own diagnosis.
	status, body = http.StatusNotFound, `{"error":"no such app"}`
	if _, err := s.domainSetPlacements(ctx, apiAcct{Seg: "bab"}, "shop", "shop.example.com", set, nil, nil); err == nil || err.Error() != "no such app" {
		t.Fatalf("JSON 404 = %v, want the console's own error", err)
	}

	status, body = http.StatusConflict, `{"host":"shop.example.com","route":"shop-ie.example.net","created":false,"verified":false,`+
		`"verify":{"type":"TXT","name":"_carlos-challenge.shop.example.com","value":"proof-123","ttl":300,"set":"verify"}}`
	_, err = s.domainSetPlacements(ctx, apiAcct{Seg: "bab"}, "shop", "shop.example.com", set, nil, nil)
	var proof *placementsProofError
	if !errors.As(err, &proof) || proof.Verify == nil || proof.Verify.Name != "_carlos-challenge.shop.example.com" || proof.Verify.Value != "proof-123" {
		t.Fatalf("proof 409 = %v, want the record to publish", err)
	}
	// Any other 409 is the console's sentence.
	status, body = http.StatusConflict, `{"error":"hostname unavailable"}`
	if _, err := s.domainSetPlacements(ctx, apiAcct{Seg: "bab"}, "shop", "shop.example.com", set, nil, nil); err == nil ||
		errors.As(err, &proof) || err.Error() != "hostname unavailable" {
		t.Fatalf("plain 409 = %v", err)
	}
}

// TestRunDomainsPlacementsAgainstAnOlderConsole (Review Focus 5): a console
// that predates the door answers the PUT with the mux's bare 404; the
// member reads RD-16, not a decode error. Through the real binary, since
// the verb exits.
func TestRunDomainsPlacementsAgainstAnOlderConsole(t *testing.T) {
	bin := buildCarlos(t)
	fc := newFakeDomainsConsole(t)
	home := t.TempDir()
	creds := filepath.Join(home, "credentials")
	writeTestCredential(t, creds, fc.ts.URL)
	run := func() (string, error) {
		cmd := exec.Command(bin, "domains", "placements", "-app", "tito", "-account", "bab",
			"-set", "ie=shop-ie.example.net", "shop.example.com")
		cmd.Env = carlosTestEnv(t, "CARLOS_CREDENTIALS="+creds, "CARLOS_DEPLOYMENT_BUCKET=", "CARLOS_DEPLOYMENT_DIR=")
		cmd.Dir = home
		out, err := cmd.CombinedOutput()
		return string(out), err
	}

	fc.putStatus, fc.putBody = http.StatusNotFound, "404 page not found\n"
	out, err := run()
	if err == nil || !strings.Contains(out, "this console does not support regional domains yet.") {
		t.Fatalf("against an older console: %v\n%s", err, out)
	}

	// Proof pending: nothing was written, and the member is told which
	// record to publish and to run the command again.
	fc.putStatus = http.StatusConflict
	fc.putBody = `{"host":"shop.example.com","route":"shop-ie.example.net","created":false,"verified":false,` +
		`"verify":{"type":"TXT","name":"_carlos-challenge.shop.example.com","value":"proof-123","ttl":300,"set":"verify"}}`
	out, err = run()
	for _, want := range []string{
		"prove you control shop.example.com first. add this TXT record, then run the same command again.",
		"Add:  TXT _carlos-challenge.shop.example.com -> proof-123",
	} {
		if err == nil || !strings.Contains(out, want) {
			t.Fatalf("proof pending: %v, output missing %q:\n%s", err, want, out)
		}
	}
	if strings.Contains(out, "carlos domains verify") {
		t.Fatalf("proof pending points at domains verify, which has no claim to verify:\n%s", out)
	}
}

// TestRunDomainsPlacementsPublishedExamples (#447 whole-branch R1 P2-1):
// every fenced `carlos domains placements` line in docs/site/cli.md runs as
// published, through the real binary (a usage error is a log.Fatal), and
// reaches the console: the read as a GET, each --set line as a PUT carrying
// its whole set and exactly the capability flags it names. Go's flag parser
// stops at the first non-flag, so a hostname placed before --set is a usage
// error, which is what the page used to show.
func TestRunDomainsPlacementsPublishedExamples(t *testing.T) {
	raw, err := os.ReadFile("docs/site/cli.md")
	if err != nil {
		t.Fatal(err)
	}
	var examples [][]string
	inFence := false
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "```") {
			inFence = !inFence
			continue
		}
		if inFence && strings.HasPrefix(line, "carlos domains placements ") {
			examples = append(examples, strings.Fields(line)[1:])
		}
	}
	if len(examples) < 3 {
		t.Fatalf("docs/site/cli.md has %d placements examples, want the read and both writes", len(examples))
	}

	bin := buildCarlos(t)
	fc := newFakeDomainsConsole(t)
	fc.placements = regionalPlacementsAnswer()
	home := t.TempDir()
	creds := filepath.Join(home, "credentials")
	writeTestCredential(t, creds, fc.ts.URL)
	writes := 0
	for _, args := range examples {
		fc.lastPlacementsPath, fc.lastPlacementsPut = "", nil
		cmd := exec.Command(bin, args...)
		cmd.Env = carlosTestEnv(t, "CARLOS_CREDENTIALS="+creds, "CARLOS_DEPLOYMENT_BUCKET=", "CARLOS_DEPLOYMENT_DIR=")
		cmd.Dir = home
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("carlos %s: %v\n%s", strings.Join(args, " "), err, out)
		}
		host := args[len(args)-1]
		if !strings.HasSuffix(fc.lastPlacementsPath, "/domains/"+host+"/placements") {
			t.Fatalf("carlos %s asked for %q, want the placements door for %s", strings.Join(args, " "), fc.lastPlacementsPath, host)
		}
		var sets int
		named := map[string]bool{}
		for _, a := range args {
			switch a {
			case "--set", "-set":
				sets++
			case "--wildcard", "-wildcard":
				named["wildcard"] = true
			case "--catchall", "-catchall":
				named["catchall"] = true
			}
		}
		if sets == 0 {
			if fc.lastPlacementsPut != nil {
				t.Fatalf("carlos %s (a read) sent a PUT: %v", strings.Join(args, " "), fc.lastPlacementsPut)
			}
			continue
		}
		writes++
		var set []map[string]string
		if err := json.Unmarshal(fc.lastPlacementsPut["placements"], &set); err != nil || len(set) != sets {
			t.Fatalf("carlos %s sent placements %s (%v), want %d entries", strings.Join(args, " "), fc.lastPlacementsPut["placements"], err, sets)
		}
		for _, key := range []string{"wildcard", "catchall"} {
			got, ok := fc.lastPlacementsPut[key]
			if ok != named[key] || (ok && string(got) != "true") {
				t.Fatalf("carlos %s sent %s = %s (present %v), want present %v", strings.Join(args, " "), key, got, ok, named[key])
			}
		}
	}
	if writes < 2 {
		t.Fatalf("ran %d published write examples, want both", writes)
	}
}

func TestDomainsPlacementsConfiguredIngressRefusal(t *testing.T) {
	const msg = "Placement readiness for shop.example.com is unavailable here. For DNS, use the configured public ingress addresses: 192.0.2.90."
	fc := newFakeDomainsConsole(t)
	fc.putStatus, fc.putBody = http.StatusConflict, `{"error":"`+msg+`"}`
	home := t.TempDir()
	creds := filepath.Join(home, "credentials")
	writeTestCredential(t, creds, fc.ts.URL)
	// Exercise both existing client doors, including the command's fatal-error printing.
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/placements") {
			w.WriteHeader(http.StatusConflict)
			json.NewEncoder(w).Encode(map[string]string{"error": msg})
			return
		}
		fc.ts.Config.Handler.ServeHTTP(w, r)
	}))
	defer ts.Close()
	writeTestCredential(t, creds, ts.URL)
	bin := buildCarlos(t)
	for _, set := range []bool{false, true} {
		args := []string{"domains", "placements", "-app", "tito", "-account", "bab"}
		if set {
			args = append(args, "-set", "ie=shop-ie.example.net")
		}
		args = append(args, "shop.example.com")
		cmd := exec.Command(bin, args...)
		cmd.Env = carlosTestEnv(t, "CARLOS_CREDENTIALS="+creds, "CARLOS_DEPLOYMENT_BUCKET=", "CARLOS_DEPLOYMENT_DIR=")
		cmd.Dir = home
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), msg) {
			t.Fatalf("CLI = %v %s", err, out)
		}
		for _, bad := range []string{"DNS-ready", "203.0.113.10", "BOX", "TARGET"} {
			if strings.Contains(string(out), bad) {
				t.Fatalf("CLI advertised member table: %s", out)
			}
		}
	}
}
