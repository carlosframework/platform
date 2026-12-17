package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/svcrole"
)

// rawReqHeader is rawReq with request headers: the policy door's write
// carries its precondition in If-Match or If-None-Match.
func rawReqHeader(t *testing.T, method, u, bearer, body string, hdr map[string]string) (int, http.Header, string) {
	t.Helper()
	var rdr io.Reader
	if body != "" {
		rdr = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, u, rdr)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	out, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, res.Header, string(out)
}

// policyReq is one request to an app's policy door on the fixture's account.
func policyReq(t *testing.T, fx *consoleFixture, method, app, token, body string, hdr map[string]string) (int, http.Header, string) {
	t.Helper()
	return rawReqHeader(t, method, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/"+app+"/policy", token, body, hdr)
}

var policyCreate = map[string]string{"If-None-Match": "*"}

func policyIfMatch(etag string) map[string]string { return map[string]string{"If-Match": etag} }

// policyFx is the console fixture with an app "shop" in the ops account,
// whose owner (paul@keymail.dev) is the system operator, and the owner's
// CLI token. The door's log lines go to logs.
type policyFx struct {
	*consoleFixture
	owner string
	logs  *policyLogRecorder
}

func newPolicyFxFrom(t *testing.T, fx *consoleFixture, code string) *policyFx {
	t.Helper()
	for _, app := range []string{"shop", "shop-b"} {
		if _, err := fx.st.CreateAppIn(OpsAccountID, app, "paul@keymail.dev", time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	logs := &policyLogRecorder{}
	fx.srv.policyLog = logs.logf
	return &policyFx{consoleFixture: fx, owner: cliToken(t, fx, "paul@keymail.dev", code), logs: logs}
}

func newPolicyFx(t *testing.T, code string) *policyFx {
	t.Helper()
	return newPolicyFxFrom(t, newConsoleFixture(t), code)
}

// leased gives the fixture a deployment bucket, so its door takes the
// writer lease from a fake leaser instead of running sole.
func (fx *policyFx) leased() *fakePolicyLeaser {
	f := &fakePolicyLeaser{}
	fx.srv.cfg.Bucket = "deploy"
	fx.srv.cfg.PolicyLease = f.leaser
	return f
}

func lastPolicyLease(t *testing.T, f *fakePolicyLeaser) *fakePolicyLease {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.leases) == 0 {
		t.Fatal("no lease has been acquired")
	}
	return f.leases[len(f.leases)-1]
}

func (fx *policyFx) put(t *testing.T, app, body string, hdr map[string]string) (int, policyReply, string) {
	t.Helper()
	status, h, out := policyReq(t, fx.consoleFixture, http.MethodPut, app, fx.owner, body, hdr)
	var r policyReply
	if status == http.StatusOK {
		if err := json.Unmarshal([]byte(out), &r); err != nil {
			t.Fatalf("PUT reply %q: %v", out, err)
		}
		if h.Get("ETag") != r.ETag {
			t.Fatalf("ETag header %q, reply etag %q", h.Get("ETag"), r.ETag)
		}
	}
	return status, r, out
}

// mustPut is put for a write that must land.
func (fx *policyFx) mustPut(t *testing.T, app, body string, hdr map[string]string) policyReply {
	t.Helper()
	status, r, out := fx.put(t, app, body, hdr)
	if status != http.StatusOK {
		t.Fatalf("PUT %s %s = %d %s", app, body, status, out)
	}
	return r
}

func (fx *policyFx) get(t *testing.T, app string) policyReply {
	t.Helper()
	status, h, out := policyReq(t, fx.consoleFixture, http.MethodGet, app, fx.owner, "", nil)
	if status != http.StatusOK {
		t.Fatalf("GET %s = %d %s", app, status, out)
	}
	var r policyReply
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("GET reply %q: %v", out, err)
	}
	if h.Get("ETag") != r.ETag {
		t.Fatalf("ETag header %q, reply etag %q", h.Get("ETag"), r.ETag)
	}
	return r
}

// stored is the object at the app's key, opened with the fixture's key.
func storedPolicy(t *testing.T, rel release.Store, pub []byte, sqid, app string) (apppolicy.Policy, []byte, string) {
	t.Helper()
	p, wire, etag, err := apppolicy.GetForUpdate(context.Background(), rel, pub, sqid, app)
	if err != nil {
		t.Fatalf("stored policy %s/%s: %v", sqid, app, err)
	}
	return *p, wire, etag
}

func (fx *policyFx) stored(t *testing.T, app string) (apppolicy.Policy, []byte, string) {
	t.Helper()
	return storedPolicy(t, fx.rel, fx.pub, fx.sqid, app)
}

func (fx *policyFx) noObject(t *testing.T, app string) {
	t.Helper()
	if _, _, err := fx.rel.Get(context.Background(), apppolicy.Key(fx.sqid, app)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the policy object of %s exists (%v)", app, err)
	}
}

func (fx *policyFx) row(t *testing.T, app string) AppPolicyRow {
	t.Helper()
	row, err := fx.st.AppPolicyRecordContext(context.Background(), OpsAccountID, app)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func (fx *policyFx) policyEvents(t *testing.T, app string) []Event {
	t.Helper()
	evs, err := fx.st.Events(OpsAccountID, app, 100)
	if err != nil {
		t.Fatal(err)
	}
	var out []Event
	for _, e := range evs {
		if e.Action == "app-policy" {
			out = append(out, e)
		}
	}
	return out
}

func (fx *policyFx) serial(t *testing.T) int64 {
	t.Helper()
	doc, _, err := release.ReadSerial(context.Background(), fx.rel)
	if err != nil {
		t.Fatal(err)
	}
	return doc.Serial
}

// signPolicy signs p as the fixture's console would, at the key it names.
func signPolicy(t *testing.T, fx *consoleFixture, p apppolicy.Policy) []byte {
	t.Helper()
	wire, err := apppolicy.Sign(fx.priv, p)
	if err != nil {
		t.Fatal(err)
	}
	return wire
}

// putAtKey writes bytes at the app's key directly, as a bucket writer or
// another console would, unconditionally.
func putAtKey(t *testing.T, rel release.Store, sqid, app string, wire []byte) string {
	t.Helper()
	ctx := context.Background()
	_, etag, err := rel.Get(ctx, apppolicy.Key(sqid, app))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	newETag, err := rel.Put(ctx, apppolicy.Key(sqid, app), wire, etag)
	if err != nil {
		t.Fatal(err)
	}
	return newETag
}

func policyRecord(t *testing.T, rel release.Store, sqid, app, host string, created time.Time) {
	t.Helper()
	rec := provision.Record{Schema: 1, Host: host, Slug: strings.Split(host, ".")[0], App: app, Account: sqid,
		Channel: "stable", CreatedAt: created}
	if err := provision.CreateRecord(context.Background(), rel, rec); err != nil {
		t.Fatal(err)
	}
}

func TestPolicyDoorsAreForSystemOperatorsOnly(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-op")
	if err := fx.st.AddMember(OpsAccountID, "member@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	member := cliToken(t, fx.consoleFixture, "member@keymail.dev", "code-policy-member")
	_, want := getRaw(t, fx.ts.URL+"/api/cli/system/no-such-door", member)
	body := `{"default_size":"small"}`
	for _, method := range []string{http.MethodGet, http.MethodPut} {
		if st, _, out := policyReq(t, fx.consoleFixture, method, "shop", member, body, policyCreate); st != http.StatusNotFound || out != want {
			t.Errorf("%s as a member = %d %q, want the bare 404", method, st, out)
		}
	}
	for _, svc := range []string{
		serviceToken(t, fx.st, OpsAccountID, "svc-admin", "shop", svcrole.Admin),
		serviceToken(t, fx.st, OpsAccountID, "svc-instance", "", svcrole.Instance),
	} {
		for _, method := range []string{http.MethodGet, http.MethodPut} {
			if st, _, out := policyReq(t, fx.consoleFixture, method, "shop", svc, body, policyCreate); st != http.StatusForbidden {
				t.Errorf("%s as a service credential = %d %q, want 403", method, st, out)
			}
		}
	}
	for _, path := range []string{"/api/cli/apps/bab/nosuch/policy", "/api/cli/apps/zzz/shop/policy"} {
		for _, method := range []string{http.MethodGet, http.MethodPut} {
			if st, _, out := rawReqHeader(t, method, fx.ts.URL+path, fx.owner, body, policyCreate); st != http.StatusNotFound || out != want {
				t.Errorf("%s %s as the operator = %d %q, want the bare 404", method, path, st, out)
			}
		}
	}
	fx.noObject(t, "shop")
	if evs := fx.policyEvents(t, "shop"); len(evs) != 0 {
		t.Fatalf("refused callers recorded %d events", len(evs))
	}
}

func TestPolicyPutSetsAuditsAndBumps(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-set")
	before := fx.serial(t)
	status, h, out := policyReq(t, fx.consoleFixture, http.MethodPut, "shop", fx.owner,
		`{"egress_allow":["fd00:5::20","10.0.5.20","10.0.5.20"],"default_size":"large"}`, policyCreate)
	if status != http.StatusOK {
		t.Fatalf("PUT = %d %s", status, out)
	}
	if !strings.Contains(out, `"not_checked":[]`) {
		t.Fatalf("reply %s has no empty not_checked", out)
	}
	var r policyReply
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatal(err)
	}
	if want := []string{"10.0.5.20", "fd00:5::20"}; !slices.Equal(r.Policy.EgressAllow, want) || r.Policy.DefaultSize != "large" {
		t.Fatalf("reply policy %+v", r.Policy)
	}
	stored, _, etag := fx.stored(t, "shop")
	if !reflect.DeepEqual(stored, r.Policy) {
		t.Fatalf("stored %+v, reply %+v", stored, r.Policy)
	}
	if r.ETag == "" || r.ETag != h.Get("ETag") || r.ETag != etag {
		t.Fatalf("reply etag %q, header %q, stored %q", r.ETag, h.Get("ETag"), etag)
	}
	if got := fx.serial(t); got != before+1 {
		t.Fatalf("serial %d, want %d", got, before+1)
	}
	evs := fx.policyEvents(t, "shop")
	if len(evs) != 1 || !strings.Contains(evs[0].Detail, "egress allow: none -> 10.0.5.20, fd00:5::20") ||
		!strings.Contains(evs[0].Detail, "default size: the build's size -> large") || !strings.HasSuffix(evs[0].Detail, " (cli)") {
		t.Fatalf("events %+v", evs)
	}
}

// TestPolicyGetCarriesEgressConflicts (#328): the GET names the configured
// addresses the fleet-address report found on a box, matched against the
// app's allow as it stands now. The report is keyed by address alone and
// keeps a revoked address until its next pass; that address is not named.
// With no finding the key is absent.
func TestPolicyGetCarriesEgressConflicts(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-conflicts")
	first := fx.mustPut(t, "shop", `{"egress_allow":["10.0.5.20","10.0.5.21","fd00:5::20"]}`, policyCreate)
	if _, _, out := policyReq(t, fx.consoleFixture, http.MethodGet, "shop", fx.owner, "", nil); strings.Contains(out, "egress_conflicts") {
		t.Fatalf("no finding, yet GET = %s", out)
	}
	setEgressConflicts(fx.srv, map[string]string{"10.0.5.20": "box-a", "fd00:5::20": "box-b", "10.0.5.99": "box-c"})
	if got := fx.get(t, "shop").EgressConflicts; !slices.Equal(got, []string{"10.0.5.20", "fd00:5::20"}) {
		t.Fatalf("egress_conflicts = %v, want 10.0.5.20 and fd00:5::20", got)
	}
	// A partial revoke: fd00:5::20 is still in the report until its next
	// pass, but no longer allowed.
	fx.mustPut(t, "shop", `{"egress_allow":["10.0.5.20","10.0.5.21"]}`, policyIfMatch(first.ETag))
	if got := fx.get(t, "shop").EgressConflicts; !slices.Equal(got, []string{"10.0.5.20"}) {
		t.Fatalf("after the revoke egress_conflicts = %v, want 10.0.5.20 alone", got)
	}
	// Another app's GET names only its own allowed addresses.
	if got := fx.get(t, "shop-b").EgressConflicts; got != nil {
		t.Fatalf("shop-b egress_conflicts = %v, want none", got)
	}
}

func TestPolicyPutIsCompareAndSwap(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-cas")
	body := `{"default_size":"small"}`
	if st, _, out := fx.put(t, "shop", body, nil); st != http.StatusPreconditionRequired ||
		errorOf(t, out) != "send If-Match with the policy's etag, or If-None-Match: * when there is none" {
		t.Fatalf("no precondition = %d %s", st, out)
	}
	if st, _, out := fx.put(t, "shop", body, policyIfMatch("stale")); st != http.StatusPreconditionFailed ||
		errorOf(t, out) != "the policy changed since it was read. read it again and retry" {
		t.Fatalf("If-Match stale = %d %s", st, out)
	}
	fx.noObject(t, "shop")
	first := fx.mustPut(t, "shop", body, policyCreate)
	if st, _, out := fx.put(t, "shop", `{"default_size":"large"}`, policyCreate); st != http.StatusPreconditionFailed {
		t.Fatalf("If-None-Match * over an object = %d %s", st, out)
	}
	fx.mustPut(t, "shop", `{"egress_allow":["10.0.5.20"]}`, policyIfMatch(first.ETag))
	if st, _, out := fx.put(t, "shop", `{"default_size":"large"}`, policyIfMatch(first.ETag)); st != http.StatusPreconditionFailed {
		t.Fatalf("the second PUT on one etag = %d %s", st, out)
	}
	if got, _, _ := fx.stored(t, "shop"); got.DefaultSize != "small" || !slices.Equal(got.EgressAllow, []string{"10.0.5.20"}) || got.Revision != 2 {
		t.Fatalf("stored %+v: the losing PUT's change landed", got)
	}
}

func TestPolicyPutRefusesBeforeWriting(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-refuse")
	nine := make([]string, 9)
	for i := range nine {
		nine[i] = fmt.Sprintf(`"10.0.5.%d"`, i+1)
	}
	for _, c := range []struct {
		body   string
		status int
		msg    string
	}{
		{`{}`, http.StatusBadRequest, "nothing to set: send egress_allow, default_size or size"},
		{`{"egress_allow":null}`, http.StatusBadRequest, "nothing to set: send egress_allow, default_size or size"},
		{`{"egress_allow":["10.0.5.20:5432"]}`, http.StatusBadRequest, ""},
		{`{"egress_allow":["8.8.8.8"]}`, http.StatusBadRequest, ""},
		{`{"egress_allow":[` + strings.Join(nine, ",") + `]}`, http.StatusBadRequest, ""},
		{`{"default_size":"huge"}`, http.StatusBadRequest, "default_size must be small, standard, large, xlarge, one of 4g, 6g, 8g, 12g, 16g, 24g, 32g, 48g, 96g or 192g, or empty for the build's size"},
		{`{"size":{"host":"shop-a.example.com","value":"huge"}}`, http.StatusBadRequest, "size must be small, standard, large, xlarge, one of 4g, 6g, 8g, 12g, 16g, 24g, 32g, 48g, 96g or 192g, or default"},
		{`{"size":{"host":"../x","value":"large"}}`, http.StatusBadRequest, "invalid host"},
		{`{"egress_alow":[]}`, http.StatusBadRequest, ""},
		{`{"size":{"host":"shop-a.example.com","value":"large"}}`, http.StatusNotFound, "no instance shop-a.example.com in this app"},
	} {
		st, _, out := fx.put(t, "shop", c.body, policyCreate)
		if st != c.status || (c.msg != "" && errorOf(t, out) != c.msg) {
			t.Errorf("%s = %d %s, want %d %q", c.body, st, out, c.status, c.msg)
		}
	}
	fx.noObject(t, "shop")
	if evs := fx.policyEvents(t, "shop"); len(evs) != 0 {
		t.Fatalf("refused writes recorded events: %+v", evs)
	}
	if row := fx.row(t, "shop"); row.Revision != 0 {
		t.Fatalf("refused writes recorded a row: %+v", row)
	}
}

func TestPolicyOverrideCapturesTheRecord(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-override")
	t0 := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	policyRecord(t, fx.rel, fx.sqid, "shop", "shop-a.example.com", t0)
	r := fx.mustPut(t, "shop", `{"size":{"host":"SHOP-A.example.com","value":"xlarge"}}`, policyCreate)
	got, ok := r.Policy.Sizes["shop-a.example.com"]
	if !ok || got.Size != "xlarge" || !got.CreatedAt.Equal(t0) || len(r.Policy.Sizes) != 1 {
		t.Fatalf("sizes %+v, want shop-a.example.com {xlarge %s}", r.Policy.Sizes, t0)
	}
	if stored, _, _ := fx.stored(t, "shop"); !reflect.DeepEqual(stored.Sizes, r.Policy.Sizes) {
		t.Fatalf("stored sizes %+v", stored.Sizes)
	}
	r = fx.mustPut(t, "shop", `{"size":{"host":"shop-a.example.com","value":"default"}}`, policyIfMatch(r.ETag))
	if len(r.Policy.Sizes) != 0 {
		t.Fatalf("sizes %+v after default, want none", r.Policy.Sizes)
	}
	if evs := fx.policyEvents(t, "shop"); len(evs) != 2 || !strings.Contains(evs[0].Detail+evs[1].Detail, "size of shop-a.example.com: xlarge -> the app's size") {
		t.Fatalf("events %+v", evs)
	}
}

func TestPolicyGetMarksAndPutDropsStaleOverrides(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-stale")
	ctx := context.Background()
	t0 := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	policyRecord(t, fx.rel, fx.sqid, "shop", "shop-a.example.com", t0)
	fx.mustPut(t, "shop", `{"size":{"host":"shop-a.example.com","value":"large"}}`, policyCreate)
	if r := fx.get(t, "shop"); len(r.Stale) != 0 {
		t.Fatalf("stale %v while the record is the one", r.Stale)
	}
	if err := provision.DeleteRecord(ctx, fx.rel, fx.sqid, "shop", "shop-a.example.com"); err != nil {
		t.Fatal(err)
	}
	policyRecord(t, fx.rel, fx.sqid, "shop", "shop-a.example.com", t0.Add(time.Minute))
	r := fx.get(t, "shop")
	if !slices.Equal(r.Stale, []string{"shop-a.example.com"}) {
		t.Fatalf("stale_overrides %v", r.Stale)
	}
	fx.mustPut(t, "shop", `{"default_size":"small"}`, policyIfMatch(r.ETag))
	if stored, _, _ := fx.stored(t, "shop"); len(stored.Sizes) != 0 || stored.DefaultSize != "small" {
		t.Fatalf("stored %+v, want the stale entry gone", stored)
	}
}

// Astra plan R8-3: only the audit insertion fails. The reads before it
// (apiSystemRoller's Role, AccountBySqid, HasAppIn) use the same database,
// so closing it would never reach the audit.
func TestPolicyPutRefusesWhenTheAuditFails(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-audit")
	first := fx.mustPut(t, "shop", `{"default_size":"small"}`, policyCreate)
	_, wire, etag := fx.stored(t, "shop")
	row := fx.row(t, "shop")
	if row.Revision != 1 || !bytes.Equal(row.Wire, wire) || row.SyncedETag != etag {
		t.Fatalf("row %+v", row)
	}
	serial := fx.serial(t)
	if _, err := fx.st.db.Exec(`CREATE TRIGGER fail_policy_audit BEFORE INSERT ON audit WHEN NEW.action = 'app-policy'
BEGIN SELECT RAISE(ABORT, 'test audit failure'); END`); err != nil {
		t.Fatal(err)
	}
	st, _, out := fx.put(t, "shop", `{"default_size":"large"}`, policyIfMatch(first.ETag))
	if st != http.StatusServiceUnavailable || errorOf(t, out) != policyAuditFailedMsg {
		t.Fatalf("PUT with the audit failing = %d %s, want 503 %q", st, out, policyAuditFailedMsg)
	}
	if got, gotWire, gotETag := fx.stored(t, "shop"); got.DefaultSize != "small" || !bytes.Equal(gotWire, wire) || gotETag != etag {
		t.Fatalf("the object changed: %+v", got)
	}
	if got := fx.row(t, "shop"); got.Revision != 1 || !bytes.Equal(got.Wire, wire) || got.SyncedETag != etag {
		t.Fatalf("the row changed: %+v", got)
	}
	if got := fx.serial(t); got != serial {
		t.Fatalf("serial %d, want %d", got, serial)
	}
	if evs := fx.policyEvents(t, "shop"); len(evs) != 1 {
		t.Fatalf("%d app-policy events, want 1", len(evs))
	}
	if _, err := fx.st.db.Exec(`DROP TRIGGER fail_policy_audit`); err != nil {
		t.Fatal(err)
	}
	r := fx.mustPut(t, "shop", `{"default_size":"large"}`, policyIfMatch(first.ETag))
	if r.Policy.Revision != 2 {
		t.Fatalf("revision %d after the refused write, want 2", r.Policy.Revision)
	}
}

func TestPolicyPutSignsOneRevisionAboveTheCurrent(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-revision")
	ctx := context.Background()
	start := time.Now()
	r := fx.mustPut(t, "shop", `{"egress_allow":["10.0.5.20"]}`, policyCreate)
	end := time.Now()
	_, wire, etag := fx.stored(t, "shop")
	if _, err := apppolicy.Verify(fx.pub, wire, time.Now()); err != nil {
		t.Fatal(err)
	}
	p, err := apppolicy.VerifyKey(fx.pub, wire, time.Now(), fx.sqid, "shop")
	if err != nil {
		t.Fatal(err)
	}
	if p.Revision != 1 || p.SignedAt.Before(start.Add(-time.Second)) || p.SignedAt.After(end.Add(time.Second)) {
		t.Fatalf("revision %d signed %s, want 1 within [%s, %s]", p.Revision, p.SignedAt, start, end)
	}
	if row := fx.row(t, "shop"); row.Revision != 1 || !bytes.Equal(row.Wire, wire) || row.SyncedETag != etag || row.Pending {
		t.Fatalf("row %+v", row)
	}
	r = fx.mustPut(t, "shop", `{"default_size":"small"}`, policyIfMatch(r.ETag))
	if r.Policy.Revision != 2 {
		t.Fatalf("second revision %d", r.Policy.Revision)
	}

	at7 := r.Policy
	at7.Revision = 7
	if err := fx.st.RecordAppPolicyContext(ctx, OpsAccountID, "shop", 7, signPolicy(t, fx.consoleFixture, at7)); err != nil {
		t.Fatal(err)
	}
	r = fx.mustPut(t, "shop", `{"default_size":"large"}`, policyIfMatch(r.ETag))
	if r.Policy.Revision != 8 {
		t.Fatalf("after a recorded 7, revision %d, want 8", r.Policy.Revision)
	}

	at9 := r.Policy
	at9.Revision, at9.SignedAt, at9.EgressAllow = 9, time.Now().UTC(), nil
	etag9 := putAtKey(t, fx.rel, fx.sqid, "shop", signPolicy(t, fx.consoleFixture, at9))
	r = fx.mustPut(t, "shop", `{"default_size":"xlarge"}`, policyIfMatch(etag9))
	if r.Policy.Revision != 10 || len(r.Policy.EgressAllow) != 0 {
		t.Fatalf("after a stored 9, policy %+v, want revision 10 built on it", r.Policy)
	}
	if row := fx.row(t, "shop"); row.Revision != 10 {
		t.Fatalf("row revision %d, want 10", row.Revision)
	}
}

func TestAppPolicyRevisionsAreNeverReused(t *testing.T) {
	t.Parallel()
	fx := newConsoleFixture(t)
	st, ctx := fx.st, context.Background()
	want := func(app string, rev uint64, wire, etag string, pending bool) {
		t.Helper()
		row, err := st.AppPolicyRecordContext(ctx, OpsAccountID, app)
		if err != nil {
			t.Fatal(err)
		}
		if row.Revision != rev || string(row.Wire) != wire || row.SyncedETag != etag || row.Pending != pending {
			t.Fatalf("row %+v, want (%d, %q, %q, pending %v)", row, rev, wire, etag, pending)
		}
	}
	listed := func(app string) bool {
		t.Helper()
		rows, err := st.AppPolicyRowsContext(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.App == app {
				if r.Sqid != release.OpsAccount || r.AccountID != OpsAccountID {
					t.Fatalf("listed row %+v without its account's sqid", r)
				}
				return true
			}
		}
		return false
	}
	if row, err := st.AppPolicyRecordContext(ctx, OpsAccountID, "shop"); err != nil || row.Revision != 0 {
		t.Fatalf("no row: %+v %v", row, err)
	}
	if err := st.RecordAppPolicyContext(ctx, OpsAccountID, "shop", 2, []byte("w2")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		rev  uint64
		wire string
	}{{2, "w2'"}, {1, "w1"}} {
		if err := st.RecordAppPolicyContext(ctx, OpsAccountID, "shop", c.rev, []byte(c.wire)); !errors.Is(err, errAppPolicyRevisionUsed) {
			t.Fatalf("record %d: %v, want errAppPolicyRevisionUsed", c.rev, err)
		}
	}
	want("shop", 2, "w2", "", true)
	if err := st.ResignAppPolicyContext(ctx, OpsAccountID, "shop", 2, []byte("w2 re-signed")); err != nil {
		t.Fatal(err)
	}
	if err := st.ResignAppPolicyContext(ctx, OpsAccountID, "shop", 1, []byte("x")); !errors.Is(err, errAppPolicyRevisionMoved) {
		t.Fatalf("resign 1: %v", err)
	}
	want("shop", 2, "w2 re-signed", "", true)
	if err := st.AdoptAppPolicyContext(ctx, OpsAccountID, "shop", 1, []byte("w1''"), "e9"); err != nil {
		t.Fatal(err)
	}
	want("shop", 2, "w1''", "e9", false)
	if err := st.SyncedAppPolicyContext(ctx, OpsAccountID, "shop", 2, "e10"); err != nil {
		t.Fatal(err)
	}
	if err := st.SyncedAppPolicyContext(ctx, OpsAccountID, "shop", 1, "e11"); !errors.Is(err, errAppPolicyRevisionMoved) {
		t.Fatalf("synced 1: %v", err)
	}
	want("shop", 2, "w1''", "e10", false)
	if !listed("shop") {
		t.Fatal("a synced row is not listed")
	}

	// Astra plan R4-2: pending tells an unconfirmed publication from a
	// confirmed absence.
	if err := st.RecordAppPolicyContext(ctx, OpsAccountID, "shop-b", 1, []byte("b1")); err != nil {
		t.Fatal(err)
	}
	want("shop-b", 1, "b1", "", true)
	if !listed("shop-b") {
		t.Fatal("a pending row is not listed")
	}
	if err := st.SyncedAppPolicyContext(ctx, OpsAccountID, "shop-b", 1, "e1"); err != nil {
		t.Fatal(err)
	}
	want("shop-b", 1, "b1", "e1", false)
	if err := st.ResignAppPolicyContext(ctx, OpsAccountID, "shop-b", 1, []byte("b1'")); err != nil {
		t.Fatal(err)
	}
	want("shop-b", 1, "b1'", "e1", true)
	if err := st.SyncedAppPolicyContext(ctx, OpsAccountID, "shop-b", 1, ""); err != nil {
		t.Fatal(err)
	}
	want("shop-b", 1, "b1'", "", false)
	if listed("shop-b") {
		t.Fatal("a row found absent is still listed")
	}
	if err := st.AdoptAppPolicyContext(ctx, OpsAccountID, "shop-c", 4, []byte("c4"), "e4"); err != nil {
		t.Fatal(err)
	}
	want("shop-c", 4, "c4", "e4", false)
}

// Ruling 10's takeover, with Task 8's fake leaser.
func TestPolicyBaseRebasesOnANewHolding(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-rebase")
	f := fx.leased()
	ctx := context.Background()

	// Holding 1.
	r := fx.mustPut(t, "shop", `{"egress_allow":["10.0.5.20"]}`, policyCreate)
	r = fx.mustPut(t, "shop", `{"default_size":"small"}`, policyIfMatch(r.ETag))
	if r.Policy.Revision != 2 || fx.row(t, "shop").SyncedETag != r.ETag {
		t.Fatalf("holding 1 left %+v, row %+v", r.Policy, fx.row(t, "shop"))
	}
	// Another console's record, at the same revision, with other content.
	other := apppolicy.Policy{V: 1, Account: fx.sqid, App: "shop", Revision: 2, SignedAt: time.Now().UTC(), DefaultSize: "large"}
	otherETag := putAtKey(t, fx.rel, fx.sqid, "shop", signPolicy(t, fx.consoleFixture, other))

	// Still holding 1: the recorded content, not the bucket's.
	g := fx.get(t, "shop")
	if g.Policy.Revision != 2 || !slices.Equal(g.Policy.EgressAllow, []string{"10.0.5.20"}) || g.Policy.DefaultSize != "small" || g.ETag != otherETag {
		t.Fatalf("GET within holding 1 = %+v etag %q", g.Policy, g.ETag)
	}
	fx.logs.has(t, "console: app policy bab/shop: not building on the stored object")

	// The lease is lost: the next holding builds on the bucket's record.
	lastPolicyLease(t, f).set(errors.New("renewal lost"), time.Now().Add(10*time.Minute), nil)
	g = fx.get(t, "shop")
	if len(g.Policy.EgressAllow) != 0 || g.Policy.DefaultSize != "large" || g.ETag != otherETag {
		t.Fatalf("GET as a new holding = %+v", g.Policy)
	}
	if row := fx.row(t, "shop"); row.SyncedETag == otherETag {
		t.Fatal("a GET adopted the bucket's record")
	}
	r = fx.mustPut(t, "shop", `{"default_size":"xlarge"}`, policyIfMatch(g.ETag))
	if f.callCount() != 2 {
		t.Fatalf("%d lease acquisitions, want 2", f.callCount())
	}
	fx.logs.has(t, "console: app policy bab/shop: new writer holding; building on the bucket's record (revision 2)")
	stored, wire, etag := fx.stored(t, "shop")
	if stored.Revision != 3 || len(stored.EgressAllow) != 0 || stored.DefaultSize != "xlarge" {
		t.Fatalf("stored %+v, want revision 3 built on the other console's record", stored)
	}
	if row := fx.row(t, "shop"); row.Revision != 3 || !bytes.Equal(row.Wire, wire) || row.SyncedETag != etag {
		t.Fatalf("row %+v", row)
	}

	// A publication interrupted across holdings is finished, never rebased:
	// revision 4 recorded, the bucket still at this console's revision 3.
	at4 := stored
	at4.Revision, at4.SignedAt, at4.EgressAllow = 4, time.Now().UTC(), []string{"10.0.5.20"}
	if err := fx.st.RecordAppPolicyContext(ctx, OpsAccountID, "shop", 4, signPolicy(t, fx.consoleFixture, at4)); err != nil {
		t.Fatal(err)
	}
	lastPolicyLease(t, f).set(errors.New("renewal lost"), time.Now().Add(10*time.Minute), nil)
	g = fx.get(t, "shop")
	if g.Policy.Revision != 4 || !slices.Equal(g.Policy.EgressAllow, []string{"10.0.5.20"}) {
		t.Fatalf("GET across holdings = %+v, want the recorded revision 4", g.Policy)
	}

	// A sole console never rebases, even with nothing marked (a restart).
	sole := newPolicyFx(t, "code-policy-rebase-sole")
	r = sole.mustPut(t, "shop", `{"egress_allow":["10.0.5.20"]}`, policyCreate)
	sole.mustPut(t, "shop", `{"default_size":"small"}`, policyIfMatch(r.ETag))
	putAtKey(t, sole.rel, sole.sqid, "shop", signPolicy(t, sole.consoleFixture, other))
	sole.srv.policySyncedMu.Lock()
	sole.srv.policySynced = nil
	sole.srv.policySyncedMu.Unlock()
	g = sole.get(t, "shop")
	if g.Policy.Revision != 2 || !slices.Equal(g.Policy.EgressAllow, []string{"10.0.5.20"}) || g.Policy.DefaultSize != "small" {
		t.Fatalf("sole GET = %+v, want the recorded revision 2", g.Policy)
	}
}

func TestPolicyDoorRefusesWhileAnotherConsoleHoldsTheLease(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-held")
	fx.srv.cfg.Bucket = "deploy"
	f := &fakePolicyLeaser{err: fmt.Errorf("acquire lease: %w",
		&lease.HeldError{Owner: "console-b:4242", ExpiresAt: time.Now().Add(10 * time.Minute)})}
	fx.srv.cfg.PolicyLease = f.leaser
	st, _, out := fx.put(t, "shop", `{"egress_allow":["10.0.5.20"]}`, policyCreate)
	if st != http.StatusServiceUnavailable || !strings.Contains(errorOf(t, out), "another console (console-b:4242)") {
		t.Fatalf("PUT = %d %s, want 503 naming console-b:4242", st, out)
	}
	fx.noObject(t, "shop")
	if evs := fx.policyEvents(t, "shop"); len(evs) != 0 {
		t.Fatalf("events %+v", evs)
	}
	if row := fx.row(t, "shop"); row.Revision != 0 {
		t.Fatalf("row %+v", row)
	}
	if g := fx.get(t, "shop"); g.Policy.V != 1 || g.ETag != "" || g.Policy.Revision != 0 {
		t.Fatalf("GET = %+v", g)
	}
}

// appPolicyHookStore runs hook on each Put of one policy key, before the
// write: a hook that returns handled answers the Put itself.
type appPolicyHookStore struct {
	release.Store
	key  string
	mu   sync.Mutex
	puts int
	hook func(ctx context.Context, n int, body []byte, ifMatch string) (handled bool, etag string, err error)
}

func (s *appPolicyHookStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if key != s.key {
		return s.Store.Put(ctx, key, body, ifMatch)
	}
	s.mu.Lock()
	s.puts++
	n, hook := s.puts, s.hook
	s.mu.Unlock()
	if hook != nil {
		if handled, etag, err := hook(ctx, n, body, ifMatch); handled {
			return etag, err
		}
	}
	return s.Store.Put(ctx, key, body, ifMatch)
}

func (s *appPolicyHookStore) putCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.puts
}

// Astra plan R3-1, the retry half.
func TestPolicyPublishRechecksTheHoldingOnEveryAttempt(t *testing.T) {
	t.Parallel()
	conflict := fmt.Errorf("test: %w", release.ErrCASConflict)
	setup := func(t *testing.T, code string) (*policyFx, *fakePolicyLeaser, *appPolicyHookStore) {
		fx := newPolicyFx(t, code)
		f := fx.leased()
		hs := &appPolicyHookStore{Store: fx.rel, key: apppolicy.Key(fx.sqid, "shop")}
		fx.srv.cfg.Releases = hs
		return fx, f, hs
	}
	wantLost := func(t *testing.T, st int, out string) {
		t.Helper()
		if st != http.StatusServiceUnavailable || errorOf(t, out) != policyLeaseLostMsg {
			t.Fatalf("PUT = %d %s, want 503 %q", st, out, policyLeaseLostMsg)
		}
	}

	t.Run("the lease fails during a conflicting attempt", func(t *testing.T) {
		t.Parallel()
		fx, f, hs := setup(t, "code-policy-attempt-err")
		hs.hook = func(_ context.Context, n int, _ []byte, _ string) (bool, string, error) {
			if n == 1 {
				lastPolicyLease(t, f).set(errors.New("renewal lost"), time.Now().Add(10*time.Minute), nil)
				return true, "", conflict
			}
			return false, "", nil
		}
		st, _, out := fx.put(t, "shop", `{"egress_allow":["10.0.5.20"]}`, policyCreate)
		wantLost(t, st, out)
		if hs.putCount() != 1 {
			t.Fatalf("%d Puts reached the store, want 1", hs.putCount())
		}
		if row := fx.row(t, "shop"); row.Revision != 1 || !row.Pending {
			t.Fatalf("row %+v, want the recorded revision 1, pending", row)
		}
		fx.noObject(t, "shop")
	})

	t.Run("the safe deadline is too near before the write", func(t *testing.T) {
		t.Parallel()
		fx, f, hs := setup(t, "code-policy-attempt-near")
		r := fx.mustPut(t, "shop", `{"default_size":"small"}`, policyCreate)
		lastPolicyLease(t, f).set(nil, time.Now().Add(8*time.Second), nil)
		st, _, out := fx.put(t, "shop", `{"default_size":"large"}`, policyIfMatch(r.ETag))
		wantLost(t, st, out)
		if hs.putCount() != 1 {
			t.Fatalf("%d Puts, want only the first PUT's", hs.putCount())
		}
		if row := fx.row(t, "shop"); row.Revision != 1 {
			t.Fatalf("row %+v: the refused write recorded", row)
		}
		if evs := fx.policyEvents(t, "shop"); len(evs) != 1 {
			t.Fatalf("%d events, want only the first PUT's", len(evs))
		}
	})

	t.Run("the safe deadline moves in during a conflicting attempt", func(t *testing.T) {
		t.Parallel()
		fx, f, hs := setup(t, "code-policy-attempt-moved")
		hs.hook = func(_ context.Context, n int, _ []byte, _ string) (bool, string, error) {
			if n == 1 {
				lastPolicyLease(t, f).set(nil, time.Now().Add(8*time.Second), nil)
				return true, "", conflict
			}
			return false, "", nil
		}
		st, _, out := fx.put(t, "shop", `{"egress_allow":["10.0.5.20"]}`, policyCreate)
		wantLost(t, st, out)
		if hs.putCount() != 1 {
			t.Fatalf("%d Puts, want 1", hs.putCount())
		}
	})

	t.Run("another writer's record is never overwritten", func(t *testing.T) {
		t.Parallel()
		fx, _, hs := setup(t, "code-policy-attempt-other")
		theirs := signPolicy(t, fx.consoleFixture, apppolicy.Policy{V: 1, Account: fx.sqid, App: "shop", Revision: 1,
			SignedAt: time.Now().UTC(), DefaultSize: "large"})
		hs.hook = func(_ context.Context, n int, _ []byte, _ string) (bool, string, error) {
			if n == 1 {
				if _, err := fx.rel.Put(context.Background(), apppolicy.Key(fx.sqid, "shop"), theirs, ""); err != nil {
					t.Error(err)
				}
				return true, "", conflict
			}
			return false, "", nil
		}
		st, _, out := fx.put(t, "shop", `{"egress_allow":["10.0.5.20"]}`, policyCreate)
		wantLost(t, st, out)
		if hs.putCount() != 1 {
			t.Fatalf("%d Puts, want 1", hs.putCount())
		}
		if _, wire, _ := fx.stored(t, "shop"); !bytes.Equal(wire, theirs) {
			t.Fatal("the other writer's record was overwritten")
		}
	})

	// Review fix round 1, finding 2: a store that answers success after the
	// attempt's holding has ended is not a publication.
	t.Run("a write answered after its holding ended is not published", func(t *testing.T) {
		t.Parallel()
		fx, f, hs := setup(t, "code-policy-attempt-late")
		hs.hook = func(ctx context.Context, n int, body []byte, ifMatch string) (bool, string, error) {
			l := lastPolicyLease(t, f)
			l.mu.Lock()
			close(l.lost)
			l.mu.Unlock()
			<-ctx.Done()
			etag, err := fx.rel.Put(context.Background(), apppolicy.Key(fx.sqid, "shop"), body, ifMatch)
			return true, etag, err
		}
		st, _, out := fx.put(t, "shop", `{"egress_allow":["10.0.5.20"]}`, policyCreate)
		wantLost(t, st, out)
		if hs.putCount() != 1 {
			t.Fatalf("%d Puts, want 1", hs.putCount())
		}
		if row := fx.row(t, "shop"); row.Revision != 1 || !row.Pending || row.SyncedETag != "" {
			t.Fatalf("row %+v, want revision 1 still pending", row)
		}
	})

	t.Run("control: a plain conflict is retried", func(t *testing.T) {
		t.Parallel()
		fx, _, hs := setup(t, "code-policy-attempt-control")
		hs.hook = func(_ context.Context, n int, _ []byte, _ string) (bool, string, error) {
			if n == 1 {
				return true, "", conflict
			}
			return false, "", nil
		}
		r := fx.mustPut(t, "shop", `{"egress_allow":["10.0.5.20"]}`, policyCreate)
		if hs.putCount() != 2 || r.Policy.Revision != 1 {
			t.Fatalf("%d Puts, revision %d; want 2 and 1", hs.putCount(), r.Policy.Revision)
		}
		if row := fx.row(t, "shop"); row.Pending || row.SyncedETag != r.ETag {
			t.Fatalf("row %+v", row)
		}
	})
}

// Astra plan R1-4.
func TestOpenGatedClassifiesAppPolicyRevisions(t *testing.T) {
	t.Parallel()
	s := openGatedStore(t)
	present, err := claimSQLCensus(s.bootDB(), claimSQLTables)
	if err != nil {
		t.Fatal(err)
	}
	if spec, ok := present["app_policy_revisions"]; !ok || spec.NonApp != "" || spec.Account != "account_id" || spec.App != "app" {
		t.Fatalf("app_policy_revisions classified %+v (present %v), want gated by account_id and app", spec, ok)
	}
	_, err = s.db.Exec(`INSERT INTO app_policy_revisions (account_id, app, revision, wire) VALUES (7, 'shop', 1, x'00')`)
	requireDenied(t, "outer insert into app_policy_revisions", err)

	cx := newClaimCase(t)
	if err := cx.st.RecordAppPolicyContext(context.Background(), OpsAccountID, "titogo", 1, []byte("w1")); err != nil {
		t.Fatalf("RecordAppPolicyContext through the admission seam: %v", err)
	}
	if row, err := cx.st.AppPolicyRecordContext(context.Background(), OpsAccountID, "titogo"); err != nil || row.Revision != 1 {
		t.Fatalf("row %+v %v", row, err)
	}
}

func TestPolicyPutDoesNotBuildOnAReplayedRecord(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-replay")
	r := fx.mustPut(t, "shop", `{"egress_allow":["10.0.5.20"]}`, policyCreate)
	_, w1, _ := fx.stored(t, "shop")
	fx.mustPut(t, "shop", `{"egress_allow":[]}`, policyIfMatch(r.ETag))
	etag := putAtKey(t, fx.rel, fx.sqid, "shop", w1)
	g := fx.get(t, "shop")
	if len(g.Policy.EgressAllow) != 0 || g.ETag != etag {
		t.Fatalf("GET over a replayed record = %+v", g.Policy)
	}
	fx.mustPut(t, "shop", `{"default_size":"small"}`, policyIfMatch(etag))
	if stored, _, _ := fx.stored(t, "shop"); stored.Revision != 3 || len(stored.EgressAllow) != 0 || stored.DefaultSize != "small" {
		t.Fatalf("stored %+v, want revision 3 with no egress allow", stored)
	}
}

func TestPolicyPutRepairsAnInvalidObject(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-repair")
	for app, seed := range map[string]string{"shop": `{`, "shop-b": `{"v":1,"egress_allow":["10.0.5.20"]}`} {
		etag := putAtKey(t, fx.rel, fx.sqid, app, []byte(seed))
		g := fx.get(t, app)
		if g.ETag != etag || g.Policy.V != 1 || len(g.Policy.EgressAllow) != 0 || g.Policy.Revision != 0 {
			t.Fatalf("%s: GET over %q = %+v etag %q", app, seed, g.Policy, g.ETag)
		}
		fx.mustPut(t, app, `{"default_size":"small"}`, policyIfMatch(etag))
		_, wire, _ := fx.stored(t, app)
		p, err := apppolicy.VerifyKey(fx.pub, wire, time.Now(), fx.sqid, app)
		if err != nil || len(p.EgressAllow) != 0 || p.Revision != 1 {
			t.Fatalf("%s: repaired object %+v %v", app, p, err)
		}
	}
}

func TestPolicyDoorRefusesWithoutASigningKey(t *testing.T) {
	t.Parallel()
	fx := newPolicyFxFrom(t, newConsoleFixtureKeyed(t, false), "code-policy-nokey")
	st, _, out := fx.put(t, "shop", `{"default_size":"small"}`, policyCreate)
	if st != http.StatusServiceUnavailable || errorOf(t, out) != doorKeyReadOnlyMsg {
		t.Fatalf("PUT = %d %s, want 503 %q", st, out, doorKeyReadOnlyMsg)
	}
	fx.noObject(t, "shop")
	if evs := fx.policyEvents(t, "shop"); len(evs) != 0 {
		t.Fatalf("events %+v", evs)
	}
}

func TestPolicyGetShowsAnExpiredRecord(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-expired")
	signed := time.Now().UTC().Add(-73 * time.Hour).Truncate(time.Second)
	wire := signPolicy(t, fx.consoleFixture, apppolicy.Policy{V: 1, Account: fx.sqid, App: "shop", Revision: 3,
		SignedAt: signed, EgressAllow: []string{"10.0.5.20"}})
	if _, err := apppolicy.Verify(fx.pub, wire, time.Now()); !errors.Is(err, apppolicy.ErrExpired) {
		t.Fatalf("the record is not expired: %v", err)
	}
	putAtKey(t, fx.rel, fx.sqid, "shop", wire)
	g := fx.get(t, "shop")
	if !slices.Equal(g.Policy.EgressAllow, []string{"10.0.5.20"}) || !g.Policy.SignedAt.Equal(signed) || g.Policy.Revision != 3 {
		t.Fatalf("GET = %+v", g.Policy)
	}
}

// claimPolicyLease gives a claim case's console the fake writer lease (the
// case carries a Bucket) and keeps the door's log lines.
func claimPolicyLease(cx *claimCase) *policyLogRecorder {
	cx.srv.cfg.PolicyLease = (&fakePolicyLeaser{}).leaser
	logs := &policyLogRecorder{}
	cx.srv.policyLog = logs.logf
	return logs
}

func claimPolicyReq(t *testing.T, cx *claimCase, method, body string, hdr map[string]string) (int, policyReply, string) {
	t.Helper()
	st, _, out := rawReqHeader(t, method, cx.ts.URL+"/api/cli/apps/bab/titogo/policy", cx.bearer, body, hdr)
	var r policyReply
	if st == http.StatusOK {
		if err := json.Unmarshal([]byte(out), &r); err != nil {
			t.Fatal(err)
		}
	}
	return st, r, out
}

func TestPolicyPutStampsTheAppIDUnderClaims(t *testing.T) {
	t.Parallel()
	cx := newClaimCase(t)
	claimPolicyLease(cx)
	st, _, out := claimPolicyReq(t, cx, http.MethodPut, `{"default_size":"small"}`, policyCreate)
	if st != http.StatusOK {
		t.Fatalf("PUT = %d %s", st, out)
	}
	cur, err := cx.st.ClaimAppID(OpsAccountID, "titogo")
	if err != nil || cur == "" {
		t.Fatalf("ClaimAppID %q %v", cur, err)
	}
	if stored, _, _ := storedPolicy(t, cx.rel, cx.pub, "bab", "titogo"); stored.AppID != cur || stored.Revision != 1 {
		t.Fatalf("stored %+v, want app_id %q", stored, cur)
	}
}

// Astra plan R1-2. The state a purge and a recreate leave when the
// create-time clear failed (or an older console created the app): the
// table's row and the object at the key both carry the predecessor
// incarnation's policy, recorded at revision 1. Staged directly: the
// create-time clear is Task 11's.
func TestPolicyPutStartsEmptyOverAnotherIncarnationsPolicy(t *testing.T) {
	t.Parallel()
	cx := newClaimCase(t)
	logs := claimPolicyLease(cx)
	ctx := context.Background()
	cur, err := cx.st.ClaimAppID(OpsAccountID, "titogo")
	if err != nil {
		t.Fatal(err)
	}
	w1 := signPolicy(t, cx.consoleFixture, apppolicy.Policy{V: 1, Account: "bab", App: "titogo", Revision: 1,
		SignedAt: time.Now().UTC(), AppID: cur + "-predecessor", EgressAllow: []string{"10.0.5.20"}})
	if err := cx.st.RecordAppPolicyContext(ctx, OpsAccountID, "titogo", 1, w1); err != nil {
		t.Fatal(err)
	}
	etag := putAtKey(t, cx.rel, "bab", "titogo", w1)

	st, g, out := claimPolicyReq(t, cx, http.MethodGet, "", nil)
	if st != http.StatusOK || g.Policy.V != 1 || len(g.Policy.EgressAllow) != 0 || g.Policy.Revision != 0 || g.ETag != etag {
		t.Fatalf("GET = %d %s", st, out)
	}
	logs.has(t, fmt.Sprintf("console: app policy bab/titogo: stored policy is for incarnation %q, not %q; starting empty", cur+"-predecessor", cur))
	st, _, out = claimPolicyReq(t, cx, http.MethodPut, `{"default_size":"small"}`, policyIfMatch(etag))
	if st != http.StatusOK {
		t.Fatalf("PUT = %d %s", st, out)
	}
	stored, _, _ := storedPolicy(t, cx.rel, cx.pub, "bab", "titogo")
	if stored.AppID != cur || stored.Revision != 2 || len(stored.EgressAllow) != 0 || stored.DefaultSize != "small" {
		t.Fatalf("stored %+v, want app_id %q, revision 2, no egress allow, default small", stored, cur)
	}
	evs, err := cx.st.Events(OpsAccountID, "titogo", 100)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range evs {
		if e.Action == "app-policy" {
			found = true
			if strings.Contains(e.Detail, "egress allow") {
				t.Fatalf("audit detail %q names the predecessor's egress allow", e.Detail)
			}
		}
	}
	if !found {
		t.Fatal("no app-policy event")
	}
}

// Review fix round 1, finding 1: in a new holding over an object that does
// not verify, a refused write must not leave the holding marked, or the next
// write would build on the older recorded content and bring its allow back.
func TestPolicyRefusedTakeoverKeepsTheEmptyBase(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-takeover-refused")
	f := fx.leased()
	fx.mustPut(t, "shop", `{"egress_allow":["10.0.5.20"]}`, policyCreate)
	lastPolicyLease(t, f).set(errors.New("renewal lost"), time.Now().Add(10*time.Minute), nil)
	etag := putAtKey(t, fx.rel, fx.sqid, "shop", []byte(`{`))

	if st, _, out := fx.put(t, "shop", `{"default_size":"small"}`, policyIfMatch("stale")); st != http.StatusPreconditionFailed {
		t.Fatalf("PUT with a stale etag = %d %s, want 412", st, out)
	}
	if f.callCount() != 2 {
		t.Fatalf("%d lease acquisitions, want 2 (the refused PUT took the new holding)", f.callCount())
	}
	if g := fx.get(t, "shop"); len(g.Policy.EgressAllow) != 0 || g.ETag != etag {
		t.Fatalf("GET after the refused PUT = %+v etag %q, want no egress allow", g.Policy, g.ETag)
	}
	r := fx.mustPut(t, "shop", `{"default_size":"small"}`, policyIfMatch(etag))
	stored, _, _ := fx.stored(t, "shop")
	if len(r.Policy.EgressAllow) != 0 || len(stored.EgressAllow) != 0 || stored.DefaultSize != "small" || stored.Revision != 2 {
		t.Fatalf("stored %+v after a size-only PUT, want revision 2 with no egress allow", stored)
	}
	// The write recorded the takeover's content: the holding builds on it.
	r = fx.mustPut(t, "shop", `{"default_size":"large"}`, policyIfMatch(r.ETag))
	if len(r.Policy.EgressAllow) != 0 || r.Policy.Revision != 3 {
		t.Fatalf("the next PUT = %+v", r.Policy)
	}
}

// Astra plan R1-1 (review fix round 1, finding 3), the door's half and the
// re-sign's: a pass after the replay finishes the interrupted publication
// with the recorded revocation.
func TestPolicyRevokeSurvivesALostWriteAndAReplay(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-lost-write")
	r := fx.mustPut(t, "shop", `{"egress_allow":["10.0.5.20"]}`, policyCreate)
	_, w1, _ := fx.stored(t, "shop")
	hs := &appPolicyHookStore{Store: fx.rel, key: apppolicy.Key(fx.sqid, "shop")}
	hs.hook = func(ctx context.Context, n int, body []byte, ifMatch string) (bool, string, error) {
		if n == 1 {
			if _, err := fx.rel.Put(ctx, apppolicy.Key(fx.sqid, "shop"), body, ifMatch); err != nil {
				t.Error(err)
			}
			return true, "", errors.New("test: the reply was lost")
		}
		return false, "", nil
	}
	fx.srv.cfg.Releases = hs

	st, _, out := fx.put(t, "shop", `{"egress_allow":[]}`, policyIfMatch(r.ETag))
	if st != http.StatusBadGateway || errorOf(t, out) != policyUnpublishedMsg {
		t.Fatalf("PUT whose write landed and errored = %d %s, want 502 %q", st, out, policyUnpublishedMsg)
	}
	row := fx.row(t, "shop")
	recorded, err := apppolicy.OpenKey(fx.pub, row.Wire, fx.sqid, "shop")
	if err != nil || row.Revision != 2 || recorded.Revision != 2 || len(recorded.EgressAllow) != 0 || !row.Pending {
		t.Fatalf("row %+v (%+v, %v), want the revocation recorded at revision 2, pending", row, recorded, err)
	}

	etag := putAtKey(t, fx.rel, fx.sqid, "shop", w1)
	g := fx.get(t, "shop")
	if len(g.Policy.EgressAllow) != 0 || g.Policy.Revision != 2 || g.ETag != etag {
		t.Fatalf("GET over the replayed allow = %+v etag %q, want the recorded revocation", g.Policy, g.ETag)
	}

	// The re-sign pass publishes the recorded revocation, never the replayed
	// allow.
	fx.srv.resignAppPolicies(context.Background())
	stored, wire, etag := fx.stored(t, "shop")
	if stored.Revision != 2 || len(stored.EgressAllow) != 0 {
		t.Fatalf("stored after the re-sign %+v, want the recorded revocation at revision 2", stored)
	}
	if row := fx.row(t, "shop"); !bytes.Equal(row.Wire, wire) || row.SyncedETag != etag || row.Pending {
		t.Fatalf("row after the re-sign %+v, want the stored bytes, synced", row)
	}
	if g := fx.get(t, "shop"); len(g.Policy.EgressAllow) != 0 || g.Policy.Revision != 2 || g.ETag != etag {
		t.Fatalf("GET after the re-sign = %+v etag %q", g.Policy, g.ETag)
	}
	fx.mustPut(t, "shop", `{"default_size":"small"}`, policyIfMatch(etag))
	if stored, _, _ := fx.stored(t, "shop"); stored.Revision != 3 || len(stored.EgressAllow) != 0 || stored.DefaultSize != "small" {
		t.Fatalf("stored %+v, want revision 3 with no egress allow", stored)
	}
}

// ---- the create-time clear (plan Task 11) -----------------------------------

// errDeleteDenied is what an s3:DeleteObject Deny answers (deployments built
// from infra/modules/region-host deny it across the deployment bucket).
var errDeleteDenied = errors.New("AccessDenied: s3:DeleteObject denied by an explicit deny")

// policyDeleteFault is the fixture bucket's Delete hook. While on, a Delete
// of one of keys (of any key, when keys is nil) fails with errDeleteDenied.
// Every Delete is counted, and observe, when set, sees each one first.
type policyDeleteFault struct {
	keys    map[string]bool
	on      atomic.Bool
	observe func(ctx context.Context, key string)
	mu      sync.Mutex
	deletes []string
}

func installPolicyDeleteFault(t *testing.T, fx *consoleFixture, on bool, keys ...string) *policyDeleteFault {
	t.Helper()
	d, ok := fx.rel.(*deletableStore)
	if !ok {
		t.Fatalf("the fixture bucket is %T, want *deletableStore", fx.rel)
	}
	f := &policyDeleteFault{}
	for _, k := range keys {
		if f.keys == nil {
			f.keys = map[string]bool{}
		}
		f.keys[k] = true
	}
	f.on.Store(on)
	d.setDeleteHook(func(ctx context.Context, key string) error {
		f.mu.Lock()
		f.deletes = append(f.deletes, key)
		observe := f.observe
		f.mu.Unlock()
		if observe != nil {
			observe(ctx, key)
		}
		if f.on.Load() && (f.keys == nil || f.keys[key]) {
			return errDeleteDenied
		}
		return nil
	})
	return f
}

func (f *policyDeleteFault) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.deletes...)
}

// policyCreateWorld is one console of either mode with the owner's CLI token
// and a signed-in browser. The owner is a system operator in both.
type policyCreateWorld struct {
	*consoleFixture
	claims  bool
	token   string
	browser *http.Client
	csrf    string
}

func newPolicyCreateWorld(t *testing.T, claims bool) *policyCreateWorld {
	t.Helper()
	if claims {
		cx := newClaimCase(t)
		return &policyCreateWorld{consoleFixture: cx.consoleFixture, claims: true, token: cx.bearer, browser: cx.browser, csrf: cx.csrf}
	}
	fx := newConsoleFixture(t)
	fx.srv.cfg.TemporaryApps = true
	token := cliToken(t, fx, "paul@keymail.dev", "code-cli-"+claimSafeName(t.Name()))
	c := newBrowser(t)
	signUp(t, fx, c, "code-web-"+claimSafeName(t.Name()))
	return &policyCreateWorld{consoleFixture: fx, token: token, browser: c, csrf: sessionToken(t, fx, c)}
}

// forEachCreateMode runs body once with claims off and once with claims on.
func forEachCreateMode(t *testing.T, body func(t *testing.T, w *policyCreateWorld)) {
	for _, claims := range []bool{false, true} {
		name := "claims off"
		if claims {
			name = "claims on"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			body(t, newPolicyCreateWorld(t, claims))
		})
	}
}

// seedPredecessorPolicy writes, at app's key, the policy an earlier app of
// the name left: signed by the fixture's key, xlarge, one egress allow.
func seedPredecessorPolicy(t *testing.T, fx *consoleFixture, app string) []byte {
	t.Helper()
	wire := signPolicy(t, fx, apppolicy.Policy{V: 1, Account: fx.sqid, App: app, Revision: 1,
		SignedAt: time.Now().UTC(), DefaultSize: "xlarge", EgressAllow: []string{"10.0.5.20"}})
	putAtKey(t, fx.rel, fx.sqid, app, wire)
	return wire
}

// policyObject is the bytes at app's key, nil when there is none.
func policyObject(t *testing.T, fx *consoleFixture, app string) []byte {
	t.Helper()
	b, _, err := fx.rel.Get(context.Background(), apppolicy.Key(fx.sqid, app))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func (w *policyCreateWorld) createCLI(t *testing.T, name string) (int, string) {
	t.Helper()
	st, _, out := rawReq(t, http.MethodPost, w.ts.URL+"/api/cli/apps/"+w.sqid+"/new", w.token, `{"name":"`+name+`"}`)
	return st, out
}

func (w *policyCreateWorld) createTemporary(t *testing.T, name string) (int, string) {
	t.Helper()
	st, _, out := rawReq(t, http.MethodPost, w.ts.URL+"/api/cli/apps/"+w.sqid+"/new-temporary", w.token,
		`{"name":"`+name+`","ttl_seconds":86400}`)
	return st, out
}

// createForm returns the inline refusal or the redirected app page.
func (w *policyCreateWorld) createForm(t *testing.T, name string) (string, string) {
	t.Helper()
	st, loc, body := postForm(t, w.browser, w.u("/apps/new"), url.Values{"csrf": {w.csrf}, "name": {name}})
	if st == http.StatusServiceUnavailable && loc == "" && strings.Contains(body, `id="create-error"`) {
		return w.path("/apps/new"), body
	}
	if st != http.StatusSeeOther {
		t.Fatalf("form create %s = %d %s", name, st, body)
	}
	_, _, page := get(t, w.browser, w.ts.URL+loc)
	return loc, page
}

func (w *policyCreateWorld) hasApp(t *testing.T, name string) bool {
	t.Helper()
	has, err := w.st.HasAppIn(OpsAccountID, name)
	if err != nil {
		t.Fatal(err)
	}
	return has
}

// reconcileRow runs a box's reconcile over the fixture bucket into reg and
// returns host's row, nil when none was minted.
func reconcileRow(t *testing.T, fx *consoleFixture, reg *registry.Registry, host string) *registry.Route {
	t.Helper()
	if err := provision.Reconcile(context.Background(), fx.rel, reg,
		provision.ReconcileConfig{DataDir: t.TempDir(), ReleasePub: fx.pub}); err != nil {
		t.Fatalf("reconcile: %v", err)
	}
	got, err := reg.Get(host)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func tempRegistry(t *testing.T) *registry.Registry {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	return reg
}

// Astra plan R5-1: a name that never had a policy is created without a
// delete request, so the region-host Deny does not break every create.
func TestCreateWithNoPolicySendsNoDelete(t *testing.T) {
	t.Parallel()
	w := newPolicyCreateWorld(t, false)
	f := installPolicyDeleteFault(t, w.consoleFixture, true)
	if st, out := w.createCLI(t, "shop"); st != http.StatusOK {
		t.Fatalf("create = %d %s", st, out)
	}
	if !w.hasApp(t, "shop") {
		t.Fatal("no app row")
	}
	if got := f.seen(); len(got) != 0 {
		t.Fatalf("the create sent deletes %v", got)
	}
}

func TestCreateRefusedWhenAPredecessorPolicyCannotBeDeleted(t *testing.T) {
	t.Parallel()
	w := newPolicyCreateWorld(t, false)
	installPolicyDeleteFault(t, w.consoleFixture, true)
	wire := seedPredecessorPolicy(t, w.consoleFixture, "shop")
	st, out := w.createCLI(t, "shop")
	if want := fmt.Sprintf(appCreatePolicyClearMsg, apppolicy.Key(w.sqid, "shop")); st != http.StatusServiceUnavailable || errorOf(t, out) != want {
		t.Fatalf("create = %d %s, want 503 %q", st, out, want)
	}
	if w.hasApp(t, "shop") {
		t.Fatal("the refused create left an app row")
	}
	if got := policyObject(t, w.consoleFixture, "shop"); !bytes.Equal(got, wire) {
		t.Fatalf("the object changed: %s", got)
	}
}

func TestCreatingAnAppClearsAStalePolicy(t *testing.T) {
	t.Parallel()
	forEachCreateMode(t, func(t *testing.T, w *policyCreateWorld) {
		key := apppolicy.Key(w.sqid, "shop")
		seedPredecessorPolicy(t, w.consoleFixture, "shop")
		f := installPolicyDeleteFault(t, w.consoleFixture, false)
		var action string
		f.observe = func(ctx context.Context, k string) {
			if k != key || !w.claims {
				return
			}
			// The operation the delete runs in, read from the raw bucket.
			b, _, err := w.rel.Get(context.WithoutCancel(ctx), admissionKeyOf(w.sqid, "shop"))
			var a hostops.AppAdmission
			if err == nil && json.Unmarshal(b, &a) == nil && a.State == "closed" && a.Op != nil {
				action = a.Op.Intent["action"]
			}
		}
		if st, out := w.createCLI(t, "shop"); st != http.StatusOK {
			t.Fatalf("create = %d %s", st, out)
		}
		if got := policyObject(t, w.consoleFixture, "shop"); got != nil {
			t.Fatalf("the predecessor's policy is still at %s: %s", key, got)
		}
		if !slices.Contains(f.seen(), key) {
			t.Fatalf("deletes %v, want %s", f.seen(), key)
		}
		if w.claims && action != "app-policy-clear" {
			t.Fatalf("the delete ran in operation %q, want app-policy-clear", action)
		}
	})
}

// Astra plan R3-3. Fails if any mode lets the create stand after a failed
// clear.
func TestCreateIsRefusedWhileAPredecessorsPolicyLingers(t *testing.T) {
	t.Parallel()
	forEachCreateMode(t, func(t *testing.T, w *policyCreateWorld) {
		ctx := context.Background()
		const host = "shop-a.example.com"
		wire := seedPredecessorPolicy(t, w.consoleFixture, "shop")
		tmpWire := seedPredecessorPolicy(t, w.consoleFixture, "tmp-shop")
		f := installPolicyDeleteFault(t, w.consoleFixture, true,
			apppolicy.Key(w.sqid, "shop"), apppolicy.Key(w.sqid, "tmp-shop"))
		st, out := w.createCLI(t, "shop")
		if want := fmt.Sprintf(appCreatePolicyClearMsg, apppolicy.Key(w.sqid, "shop")); st != http.StatusServiceUnavailable || errorOf(t, out) != want {
			t.Fatalf("create = %d %s, want 503 %q", st, out, want)
		}
		if w.hasApp(t, "shop") {
			t.Fatal("the refused create left an app row")
		}
		if got := policyObject(t, w.consoleFixture, "shop"); !bytes.Equal(got, wire) {
			t.Fatalf("the object changed: %s", got)
		}
		evs, err := w.st.Events(OpsAccountID, "shop", 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range evs {
			if e.Action == "create" {
				t.Fatalf("a create event for a refused create: %+v", e)
			}
		}

		st, out = w.createTemporary(t, "tmp-shop")
		if want := fmt.Sprintf(appCreatePolicyClearMsg, apppolicy.Key(w.sqid, "tmp-shop")); st != http.StatusServiceUnavailable || errorOf(t, out) != want {
			t.Fatalf("temporary create = %d %s, want 503 %q", st, out, want)
		}
		if w.hasApp(t, "tmp-shop") {
			t.Fatal("the refused temporary create left an app row")
		}
		if got := policyObject(t, w.consoleFixture, "tmp-shop"); !bytes.Equal(got, tmpWire) {
			t.Fatalf("the tmp- object changed: %s", got)
		}

		// Under claims the failed delete was an issued effect, so it leaves
		// the name's admission closed and uncertain (controller ruling on
		// Task 11; a follow-up for claim activation): a later create of the
		// name is refused as a create failure rather than as a failed clear.
		// It fails closed either way.
		loc, page := w.createForm(t, "shop")
		if loc != w.path("/apps/new") || (!w.claims && !strings.Contains(page, "instance policy under this name, so nothing was created. Please try again.")) {
			t.Fatalf("form create -> %s, want the refusal on the form:\n%s", loc, page)
		}
		if w.hasApp(t, "shop") {
			t.Fatal("the refused form create left an app row")
		}
		if w.claims {
			if st, out := w.createCLI(t, "shop"); st == http.StatusOK {
				t.Fatalf("a second create = %d %s, want a refusal", st, out)
			}
			if w.hasApp(t, "shop") {
				t.Fatal("the second refused create left an app row")
			}
		}
		if got := policyObject(t, w.consoleFixture, "shop"); !bytes.Equal(got, wire) {
			t.Fatalf("the object changed after the later creates: %s", got)
		}

		// No app, so no instance and nothing for a box to run.
		if st, _, out := rawReq(t, http.MethodPost, instancesURL(w.consoleFixture, w.sqid, "shop"), w.token, `{"host":"`+host+`"}`); st != http.StatusNotFound {
			t.Fatalf("instance create = %d %s, want 404", st, out)
		}
		if keys, err := w.rel.List(ctx, "apps/"+w.sqid+"/shop/instances/"); err != nil || len(keys) != 0 {
			t.Fatalf("instance records %v %v, want none", keys, err)
		}
		reg := tempRegistry(t)
		if got := reconcileRow(t, w.consoleFixture, reg, host); got != nil {
			t.Fatalf("reconcile minted %+v for an app that does not exist", got)
		}

		if w.claims {
			return // no retry under claims: the admission stays closed (above)
		}

		// The fault cleared: the retry clears the key and creates the app,
		// which runs at the build's size with no allow.
		f.on.Store(false)
		if st, out := w.createCLI(t, "shop"); st != http.StatusOK {
			t.Fatalf("create after the fault cleared = %d %s", st, out)
		}
		if got := policyObject(t, w.consoleFixture, "shop"); got != nil {
			t.Fatalf("the predecessor's policy survived the create: %s", got)
		}
		if err := provision.PutManifest(ctx, w.rel, w.sqid, "shop",
			provision.Manifest{Schema: 1, App: "shop", Domain: "example.com"}); err != nil {
			t.Fatal(err)
		}
		policyRecord(t, w.rel, w.sqid, "shop", host, time.Now())
		got := reconcileRow(t, w.consoleFixture, reg, host)
		if got == nil {
			t.Fatal("reconcile minted no row for the new app's instance")
		}
		if got.Size != "" || got.EgressAllow != "" || got.PolicyExpiresAt != "" {
			t.Fatalf("row size %q egress %q expires %q, want all empty", got.Size, got.EgressAllow, got.PolicyExpiresAt)
		}
	})
}

// Ruling 10's second-console case at the create doors: no clear, no row.
func TestCreateIsRefusedWhileAnotherConsoleIsThePolicyWriter(t *testing.T) {
	t.Parallel()
	w := newPolicyCreateWorld(t, false)
	w.srv.cfg.Bucket = "deploy"
	f := &fakePolicyLeaser{err: fmt.Errorf("acquire lease: %w",
		&lease.HeldError{Owner: "console-b:4242", ExpiresAt: time.Now().Add(10 * time.Minute)})}
	w.srv.cfg.PolicyLease = f.leaser
	wire := seedPredecessorPolicy(t, w.consoleFixture, "shop")
	tmpWire := seedPredecessorPolicy(t, w.consoleFixture, "tmp-shop")
	const holder = "another console (console-b:4242)"

	if st, out := w.createCLI(t, "shop"); st != http.StatusServiceUnavailable || !strings.HasPrefix(errorOf(t, out), holder) {
		t.Fatalf("create = %d %s, want 503 naming console-b:4242", st, out)
	}
	if st, out := w.createTemporary(t, "tmp-shop"); st != http.StatusServiceUnavailable || !strings.HasPrefix(errorOf(t, out), holder) {
		t.Fatalf("temporary create = %d %s, want 503 naming console-b:4242", st, out)
	}
	if loc, page := w.createForm(t, "shop"); loc != w.path("/apps/new") || !strings.Contains(page, holder) {
		t.Fatalf("form create -> %s, want the holder named on the form:\n%s", loc, page)
	}
	for app, want := range map[string][]byte{"shop": wire, "tmp-shop": tmpWire} {
		if w.hasApp(t, app) {
			t.Fatalf("a refused create left a %s row", app)
		}
		if got := policyObject(t, w.consoleFixture, app); !bytes.Equal(got, want) {
			t.Fatalf("the %s object changed: %s", app, got)
		}
	}
}

// Task 9's review: an app purged with a policy, and its name recreated
// through the real doors, starts with nothing from its predecessor, at the
// policy door and on a box.
func TestPurgeAndRecreateStartsWithoutThePredecessorsPolicy(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-purge-recreate")
	fx.mustPut(t, "kass", `{"egress_allow":["10.0.5.20"],"default_size":"xlarge"}`, policyCreate)
	c := newBrowser(t)
	signUp(t, fx.consoleFixture, c, "code-policy-purge-recreate-web")
	trashKass(t, fx.consoleFixture, "paul@keymail.dev", time.Now())
	if st, _, body := postGated(t, fx.consoleFixture, c, fx.u("/trash/delete"),
		url.Values{"csrf": {sessionToken(t, fx.consoleFixture, c)}, "app": {"kass"}, "confirm": {"kass"}}); st != http.StatusSeeOther {
		t.Fatalf("delete now = %d:\n%s", st, body)
	}
	fx.noObject(t, "kass")
	if st, out := postJSON(t, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/new", map[string]string{"name": "kass"}, fx.owner); st != http.StatusOK {
		t.Fatalf("recreate = %d %v", st, out)
	}
	if g := fx.get(t, "kass"); len(g.Policy.EgressAllow) != 0 || g.Policy.DefaultSize != "" || g.ETag != "" {
		t.Fatalf("the recreated app's policy = %+v etag %q, want empty", g.Policy, g.ETag)
	}

	// A box runs the new app's instance at the build's size with no allow.
	const host = "kass-a.example.com"
	if err := provision.PutManifest(context.Background(), fx.rel, fx.sqid, "kass",
		provision.Manifest{Schema: 1, App: "kass", Domain: "example.com"}); err != nil {
		t.Fatal(err)
	}
	policyRecord(t, fx.rel, fx.sqid, "kass", host, time.Now())
	got := reconcileRow(t, fx.consoleFixture, tempRegistry(t), host)
	if got == nil || got.Size != "" || got.EgressAllow != "" || got.PolicyExpiresAt != "" {
		t.Fatalf("the recreated app's row = %+v, want no size, allow or expiry", got)
	}

	// The first write builds on nothing, not on the purged app's revision.
	r := fx.mustPut(t, "kass", `{"default_size":"small"}`, policyCreate)
	if len(r.Policy.EgressAllow) != 0 || r.Policy.DefaultSize != "small" {
		t.Fatalf("the first write after the recreate = %+v, want only default small", r.Policy)
	}
}

// Review fix round 1: a directory deployment's attempt context is the
// request's own; one that ends while the clear runs fails the clear even
// when the store reports the delete done, and no row is inserted.
func TestCreateClearCancelledInADirectoryDeploymentInsertsNoRow(t *testing.T) {
	t.Parallel()
	fx := newConsoleFixture(t)
	seedPredecessorPolicy(t, fx, "shop")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := installPolicyDeleteFault(t, fx, false)
	f.observe = func(context.Context, string) { cancel() }
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil || acct == nil {
		t.Fatalf("account %+v %v", acct, err)
	}
	created, err := fx.srv.createClaimAppRow(ctx, acct, "shop", func(st *Store) (bool, error) {
		return st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now())
	})
	if created || !errors.Is(err, errAppPolicyClear) {
		t.Fatalf("createClaimAppRow = %v %v, want a failed clear", created, err)
	}
	if !slices.Contains(f.seen(), apppolicy.Key(fx.sqid, "shop")) {
		t.Fatalf("deletes %v, want the policy key's", f.seen())
	}
	if has, err := fx.st.HasAppIn(OpsAccountID, "shop"); err != nil || has {
		t.Fatalf("HasAppIn = %v %v, want no row", has, err)
	}
}

// ---- Task 11b: the lease only over a present policy --------------------------

// refuseEveryPolicyLease is the console after a roll whose predecessor never
// gave the lease back (a crash, or a release denied by the region-host
// s3:DeleteObject Deny): every acquisition is refused, naming the holder.
func refuseEveryPolicyLease(w *policyCreateWorld) *fakePolicyLeaser {
	if w.srv.cfg.Bucket == "" {
		w.srv.cfg.Bucket = "deploy"
	}
	f := &fakePolicyLeaser{err: fmt.Errorf("acquire lease: %w",
		&lease.HeldError{Owner: "console-b:4242", ExpiresAt: time.Now().Add(15 * time.Minute)})}
	w.srv.cfg.PolicyLease = f.leaser
	return f
}

// Controller ruling (Task 11b): a name with no policy object is created
// without the writer lease, so an unreleased lease never blocks app creation.
func TestCreateWithNoPolicyNeedsNoWriterLease(t *testing.T) {
	t.Parallel()
	forEachCreateMode(t, func(t *testing.T, w *policyCreateWorld) {
		f := refuseEveryPolicyLease(w)
		if st, out := w.createCLI(t, "shop"); st != http.StatusOK {
			t.Fatalf("create = %d %s", st, out)
		}
		if st, out := w.createTemporary(t, "tmp-shop"); st != http.StatusOK {
			t.Fatalf("temporary create = %d %s", st, out)
		}
		if loc, page := w.createForm(t, "web"); loc == w.path("/apps/new") {
			t.Fatalf("form create was refused:\n%s", page)
		}
		for _, app := range []string{"shop", "tmp-shop", "web"} {
			if !w.hasApp(t, app) {
				t.Fatalf("no %s row", app)
			}
		}
		if n := f.callCount(); n != 0 {
			t.Fatalf("the leaser was called %d times, want none", n)
		}
	})
}

// Controller ruling (Task 11b): over a present policy object the create keeps
// Task 11's path, so a refused holding refuses it with the lease refusal.
func TestCreateOverAPolicyStillNeedsTheWriterLease(t *testing.T) {
	t.Parallel()
	forEachCreateMode(t, func(t *testing.T, w *policyCreateWorld) {
		f := refuseEveryPolicyLease(w)
		wire := seedPredecessorPolicy(t, w.consoleFixture, "shop")
		const holder = "another console (console-b:4242)"
		if st, out := w.createCLI(t, "shop"); st != http.StatusServiceUnavailable || !strings.HasPrefix(errorOf(t, out), holder) {
			t.Fatalf("create = %d %s, want 503 naming console-b:4242", st, out)
		}
		if w.hasApp(t, "shop") {
			t.Fatal("the refused create left an app row")
		}
		if got := policyObject(t, w.consoleFixture, "shop"); !bytes.Equal(got, wire) {
			t.Fatalf("the object changed: %s", got)
		}
		if f.callCount() == 0 {
			t.Fatal("the create never asked for the writer lease")
		}
	})
}

// Controller ruling (Task 11b): a create that cannot read the policy key
// fails closed as a failed clear, before any lease, enrollment or insert.
func TestCreateRefusedWhenThePolicyKeyCannotBeRead(t *testing.T) {
	t.Parallel()
	forEachCreateMode(t, func(t *testing.T, w *policyCreateWorld) {
		f := refuseEveryPolicyLease(w)
		d, ok := w.rel.(*deletableStore)
		if !ok {
			t.Fatalf("the fixture bucket is %T, want *deletableStore", w.rel)
		}
		key := apppolicy.Key(w.sqid, "shop")
		d.setGetHook(func(_ context.Context, k string) error {
			if k == key {
				return errors.New("SlowDown: please reduce your request rate")
			}
			return nil
		})
		st, out := w.createCLI(t, "shop")
		if want := fmt.Sprintf(appCreatePolicyClearMsg, key); st != http.StatusServiceUnavailable || errorOf(t, out) != want {
			t.Fatalf("create = %d %s, want 503 %q", st, out, want)
		}
		if w.hasApp(t, "shop") {
			t.Fatal("the refused create left an app row")
		}
		if n := f.callCount(); n != 0 {
			t.Fatalf("the leaser was called %d times, want none before the read", n)
		}
	})
}
