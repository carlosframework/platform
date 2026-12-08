package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/inference"
	"github.com/carlosframework/platform/internal/inference/authority"
	"github.com/carlosframework/platform/internal/svcrole"
)

// inferenceTestOperator is the system operator every door test acts as.
const inferenceTestOperator = "operator@example.com"

// inferenceAliasBody is a valid, non-reasoning alias body.
const inferenceAliasBody = `{"vendor":"openai","model":"gpt-test","input_cap":100000,"max_tokens_default":4096,"max_tokens_cap":16384}`

// inferenceDoorFx is a publishing console (newInferenceFx, sole holding)
// with one system operator and a write budget no test exhausts.
type inferenceDoorFx struct {
	*inferenceFx
	op Principal
}

func newInferenceDoorFx(t *testing.T) *inferenceDoorFx {
	t.Helper()
	f := newInferenceFx(t, false)
	f.srv.cfg.SystemOperators = []string{inferenceTestOperator}
	f.srv.cli.write = newRateLimiter(1<<20, time.Minute)
	return &inferenceDoorFx{inferenceFx: f, op: Principal{Kind: PrincipalUser, Address: inferenceTestOperator}}
}

// inferenceDoorCall calls h directly, as cliRoute would after its role
// gate: p on the context, the path values set, a JSON body.
func inferenceDoorCall(t *testing.T, h http.HandlerFunc, p Principal, method, target string, vals map[string]string, body string) (int, string) {
	t.Helper()
	req := httptest.NewRequest(method, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(context.WithValue(req.Context(), cliRouteKey{}, p))
	for k, v := range vals {
		req.SetPathValue(k, v)
	}
	rec := httptest.NewRecorder()
	h(rec, req)
	return rec.Code, rec.Body.String()
}

func inferenceJSON(t *testing.T, body string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		t.Fatalf("answer %q is not JSON: %v", body, err)
	}
	return m
}

// inferenceErrorIs checks a refusal's status and exact text.
func inferenceErrorIs(t *testing.T, what string, status int, body string, wantStatus int, want string) {
	t.Helper()
	if status != wantStatus {
		t.Fatalf("%s = %d %s, want %d", what, status, body, wantStatus)
	}
	if got, _ := inferenceJSON(t, body)["error"].(string); got != want {
		t.Fatalf("%s error = %q, want %q", what, got, want)
	}
}

func (f *inferenceDoorFx) credit(t *testing.T, body string) (int, string) {
	t.Helper()
	return inferenceDoorCall(t, f.srv.handleAPIInferenceCredit, f.op, http.MethodPost,
		"/api/cli/system/inference/credits", nil, body)
}

func (f *inferenceDoorFx) wait(t *testing.T, id string) (int, string) {
	t.Helper()
	return inferenceDoorCall(t, f.srv.handleAPIInferenceCreditGet, f.op, http.MethodGet,
		"/api/cli/system/inference/credits/"+id, map[string]string{"id": id}, "")
}

func (f *inferenceDoorFx) alias(t *testing.T, name, body string) (int, string) {
	t.Helper()
	return inferenceDoorCall(t, f.srv.handleAPIInferenceAliasSet, f.op, http.MethodPut,
		"/api/cli/system/inference/aliases/"+name, map[string]string{"name": name}, body)
}

func (f *inferenceDoorFx) price(t *testing.T, alias, body string) (int, string) {
	t.Helper()
	return inferenceDoorCall(t, f.srv.handleAPIInferencePriceSet, f.op, http.MethodPut,
		"/api/cli/system/inference/prices/"+alias, map[string]string{"alias": alias}, body)
}

func (f *inferenceDoorFx) recover(t *testing.T, body string) (int, string) {
	t.Helper()
	return inferenceDoorCall(t, f.srv.handleAPIInferenceRecover, f.op, http.MethodPost,
		"/api/cli/system/inference/authority/recover", nil, body)
}

// mustAlias sets a valid alias through the door.
func (f *inferenceDoorFx) mustAlias(t *testing.T, name string) {
	t.Helper()
	if status, body := f.alias(t, name, inferenceAliasBody); status != http.StatusOK {
		t.Fatalf("alias set %s = %d %s", name, status, body)
	}
}

// inferenceSettingsBytes is the three tables an operator setting may touch,
// rendered byte for byte.
func inferenceSettingsBytes(t *testing.T, st *Store) string {
	t.Helper()
	return inferenceRowBytes(t, st, `SELECT * FROM inference_aliases ORDER BY name`) + "--\n" +
		inferenceRowBytes(t, st, `SELECT * FROM inference_prices ORDER BY alias, currency`) + "--\n" +
		inferenceRowBytes(t, st, `SELECT * FROM inference_publish`)
}

// inferencePutKey writes body at key in the fixture's own store, over
// whatever is there (no bucket events).
func inferencePutKey(t *testing.T, f *inferenceFx, key string, body []byte) {
	t.Helper()
	ctx := context.Background()
	_, etag, err := f.rel.Get(ctx, key)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if _, err := f.rel.Put(ctx, key, body, etag); err != nil {
		t.Fatal(err)
	}
}

// inferenceOperatorDoors is each operator door with a request an operator
// passes with: the pattern, the path and body to send, and the status.
func inferenceOperatorDoors(sqid, creditID string) []struct {
	pattern, path, body string
	want                int
} {
	return []struct {
		pattern, path, body string
		want                int
	}{
		{"PUT /api/cli/system/inference/aliases/{name}", "/api/cli/system/inference/aliases/fast", inferenceAliasBody, http.StatusOK},
		{"PUT /api/cli/system/inference/prices/{alias}", "/api/cli/system/inference/prices/fast",
			`{"currency":"eur","input":"0.15","output":"0.6"}`, http.StatusOK},
		{"POST /api/cli/system/inference/credits", "/api/cli/system/inference/credits",
			`{"account":"` + sqid + `","amount":"5","currency":"eur"}`, http.StatusCreated},
		{"GET /api/cli/system/inference/credits/{id}", "/api/cli/system/inference/credits/" + creditID, "", http.StatusOK},
		{"POST /api/cli/system/inference/authority/recover", "/api/cli/system/inference/authority/recover", `{}`, http.StatusOK},
	}
}

// TestInferenceOperatorGate: every service role meets the closed-door 403
// over HTTP; the handlers, called directly with a service principal,
// answer the stranger's 404 (R3 P1-2); a member who is not an operator and
// a store operator only get 403 b.not_operator; a system operator passes.
func TestInferenceOperatorGate(t *testing.T) {
	f := newInferenceDoorFx(t)
	f.srv.cfg.StoreOperators = []string{"store@example.com"}
	now := time.Now()
	if err := f.st.AddMember(OpsAccountID, "member@example.com", RoleMember, now); err != nil {
		t.Fatal(err)
	}
	if err := f.st.AddMember(OpsAccountID, "store@example.com", RoleOwner, now); err != nil {
		t.Fatal(err)
	}
	member := mintUserToken(t, f.st, "member@example.com", now)
	store := mintUserToken(t, f.st, "store@example.com", now)
	operator := mintUserToken(t, f.st, inferenceTestOperator, now)
	pending := strings.Repeat("ab", 16)

	for _, role := range svcrole.All() {
		var tok string
		if role == svcrole.Platform {
			tok = platformRoleToken(t, f.st, "inf-platform") // never app-bound
		} else {
			tok = backupsToken(t, f.st, OpsAccountID, "inf-"+string(role), "kass", role)
		}
		for _, d := range inferenceOperatorDoors(f.sqid, pending) {
			method, _, _ := strings.Cut(d.pattern, " ")
			status, _, out := rawReq(t, method, f.ts.URL+d.path, tok, d.body)
			if status != http.StatusForbidden || !strings.Contains(out, "closed to service credentials") {
				t.Errorf("role %s at %s = %d %s, want the closed-door 403", role, d.pattern, status, out)
			}
		}
	}

	svc := Principal{Kind: PrincipalService, Address: "svc:inf-admin", AccountID: OpsAccountID, Role: svcrole.Admin, Name: "inf-admin"}
	for _, h := range []struct {
		name string
		h    http.HandlerFunc
	}{
		{"credit", f.srv.handleAPIInferenceCredit},
		{"credit wait", f.srv.handleAPIInferenceCreditGet},
		{"alias set", f.srv.handleAPIInferenceAliasSet},
		{"price set", f.srv.handleAPIInferencePriceSet},
		{"recover", f.srv.handleAPIInferenceRecover},
	} {
		status, body := inferenceDoorCall(t, h.h, svc, http.MethodPost, "/", map[string]string{"id": pending,
			"name": "fast", "alias": "fast"}, `{}`)
		if status != http.StatusNotFound || body != "404 page not found\n" {
			t.Errorf("%s called with a service principal = %d %q, want the plain 404", h.name, status, body)
		}
	}

	for _, who := range []struct{ name, tok string }{{"member", member}, {"store operator", store}} {
		for _, d := range inferenceOperatorDoors(f.sqid, pending) {
			method, _, _ := strings.Cut(d.pattern, " ")
			status, _, out := rawReq(t, method, f.ts.URL+d.path, who.tok, d.body)
			inferenceErrorIs(t, who.name+" at "+d.pattern, status, out, http.StatusForbidden, inferenceNotOperatorText)
		}
	}
	if n := inferenceCount(t, f.st, `SELECT COUNT(*) FROM inference_aliases`) +
		inferenceCount(t, f.st, `SELECT COUNT(*) FROM inference_credits`); n != 0 {
		t.Fatalf("refused callers wrote %d rows", n)
	}

	var creditID string
	for _, d := range inferenceOperatorDoors(f.sqid, creditID) {
		path := d.path
		if strings.HasSuffix(d.pattern, "{id}") {
			path += creditID
		}
		method, _, _ := strings.Cut(d.pattern, " ")
		status, _, out := rawReq(t, method, f.ts.URL+path, operator, d.body)
		if status != d.want {
			t.Fatalf("operator at %s = %d %s, want %d", d.pattern, status, out, d.want)
		}
		if id, ok := inferenceJSON(t, out)["id"].(string); ok && creditID == "" {
			creditID = id
		}
	}
}

// TestInferenceAliasValidation: one case per door rule. The door adds the
// effort vocabulary and the -reasoning-in-cap wording; every other rule is
// authority.ValidateAlias's, answered as b.alias_refused naming the rule.
func TestInferenceAliasValidation(t *testing.T) {
	f := newInferenceDoorFx(t)
	refusedFor := func(a inference.Alias) string {
		err := authority.ValidateAlias(a)
		if err == nil {
			t.Fatalf("ValidateAlias(%+v) passed", a)
		}
		return fmt.Sprintf(inferenceAliasRefusedText, a.Name, strings.TrimPrefix(err.Error(), "authority: "))
	}
	base := inference.Alias{Name: "deep", Vendor: "openai", Model: "gpt-test", InputCap: 100000,
		MaxTokensDefault: 4096, MaxTokensCap: 16384}
	with := func(edit func(*inference.Alias)) inference.Alias {
		a := base
		edit(&a)
		return a
	}
	for _, tc := range []struct {
		name, body string
		status     int
		want       string
	}{
		{"an effort outside the vocabulary",
			`{"vendor":"openai","model":"gpt-test","input_cap":100000,"max_tokens_default":4096,"max_tokens_cap":16384,"reasoning":true,"efforts":["low","max"],"reasoning_in_cap":true}`,
			http.StatusBadRequest, fmt.Sprintf(inferenceEffortUnknownText, "max")},
		{"reasoning without reasoning_in_cap",
			`{"vendor":"openai","model":"gpt-test","input_cap":100000,"max_tokens_default":4096,"max_tokens_cap":16384,"reasoning":true,"efforts":["low"]}`,
			http.StatusBadRequest, inferenceReasoningNeedsCapText},
		{"reasoning without efforts",
			`{"vendor":"openai","model":"gpt-test","input_cap":100000,"max_tokens_default":4096,"max_tokens_cap":16384,"reasoning":true,"reasoning_in_cap":true}`,
			http.StatusBadRequest, refusedFor(with(func(a *inference.Alias) { a.Reasoning, a.ReasoningInCap = true, true }))},
		{"efforts without reasoning",
			`{"vendor":"openai","model":"gpt-test","input_cap":100000,"max_tokens_default":4096,"max_tokens_cap":16384,"efforts":["low"]}`,
			http.StatusBadRequest, refusedFor(with(func(a *inference.Alias) { a.ReasoningEfforts = []string{"low"} }))},
		{"no input cap",
			`{"vendor":"openai","model":"gpt-test","max_tokens_default":4096,"max_tokens_cap":16384}`,
			http.StatusBadRequest, refusedFor(with(func(a *inference.Alias) { a.InputCap = 0 }))},
		{"a cap above 2^24",
			`{"vendor":"openai","model":"gpt-test","input_cap":16777217,"max_tokens_default":4096,"max_tokens_cap":16384}`,
			http.StatusBadRequest, refusedFor(with(func(a *inference.Alias) { a.InputCap = 1<<24 + 1 }))},
		{"no max_tokens_default",
			`{"vendor":"openai","model":"gpt-test","input_cap":100000,"max_tokens_cap":16384}`,
			http.StatusBadRequest, refusedFor(with(func(a *inference.Alias) { a.MaxTokensDefault = 0 }))},
		{"a max_tokens_cap above 2^24",
			`{"vendor":"openai","model":"gpt-test","input_cap":100000,"max_tokens_default":4096,"max_tokens_cap":16777217}`,
			http.StatusBadRequest, refusedFor(with(func(a *inference.Alias) { a.MaxTokensCap = 1<<24 + 1 }))},
	} {
		before := inferenceSettingsBytes(t, f.st)
		f.bucket.take()
		status, body := f.alias(t, "deep", tc.body)
		inferenceErrorIs(t, tc.name, status, body, tc.status, tc.want)
		if inferenceSettingsBytes(t, f.st) != before {
			t.Fatalf("%s changed the tables", tc.name)
		}
		if ev := f.bucket.take(); len(ev) != 0 {
			t.Fatalf("%s made bucket calls %v", tc.name, ev)
		}
	}
	status, body := f.alias(t, "deep", `{"vendor":"openai","model":"gpt-test","input_cap":1,"max_tokens_default":1,"max_tokens_cap":1,"extra":1}`)
	if status != http.StatusBadRequest || !strings.Contains(body, "unknown field") {
		t.Fatalf("an unknown field = %d %s, want the strict parse's 400", status, body)
	}
	if !strings.Contains(inferenceReasoningNeedsCapText, "-reasoning-in-cap") {
		t.Fatalf("the reasoning refusal does not name -reasoning-in-cap: %q", inferenceReasoningNeedsCapText)
	}
	if n := inferenceCount(t, f.st, `SELECT COUNT(*) FROM inference_aliases`); n != 0 {
		t.Fatalf("refusals wrote %d aliases", n)
	}

	status, body = f.alias(t, "deep", `{"vendor":"openai","model":"gpt-test","input_cap":100000,"max_tokens_default":4096,"max_tokens_cap":16384,"reasoning":true,"efforts":["low","medium","high"],"reasoning_in_cap":true}`)
	if status != http.StatusOK {
		t.Fatalf("a valid reasoning alias = %d %s", status, body)
	}
	ans := inferenceJSON(t, body)
	if ans["name"] != "deep" || ans["reasoning_in_cap"] != true || fmt.Sprint(ans["efforts"]) != "[low medium high]" || ans["revision"] != float64(1) {
		t.Fatalf("answer = %v", ans)
	}
	o, _, ok := inferenceBucketObject(t, f.inferenceFx)
	if !ok || !o.Aliases["deep"].Reasoning || len(o.Aliases["deep"].ReasoningEfforts) != 3 {
		t.Fatalf("the published object's alias = %+v (present %v)", o.Aliases["deep"], ok)
	}
	var by string
	if err := f.st.db.QueryRow(`SELECT updated_by FROM inference_aliases WHERE name = 'deep'`).Scan(&by); err != nil || by != inferenceTestOperator {
		t.Fatalf("updated_by = %q, %v", by, err)
	}
}

// TestInferenceRejectedSettingKeepsSigning (R1 P1-5): every setting Sign
// would refuse is refused before the commit, with the tables byte-identical
// and no bucket call; a forced publication and a re-sign 15 minutes later
// then each write an object authority.Open verifies.
func TestInferenceRejectedSettingKeepsSigning(t *testing.T) {
	f := newInferenceDoorFx(t)
	f.mustAlias(t, "fast")
	if status, body := f.price(t, "fast", `{"currency":"eur","input":"0.15","output":"0.6"}`); status != http.StatusOK {
		t.Fatalf("price set = %d %s", status, body)
	}
	aliasWith := func(model string, extra string) string {
		m, _ := json.Marshal(model)
		return `{"vendor":"openai","model":` + string(m) + `,"input_cap":100000,"max_tokens_default":4096,"max_tokens_cap":16384` + extra + `}`
	}
	nine := `,"reasoning":true,"reasoning_in_cap":true,"efforts":["low","medium","high","low","medium","high","low","medium","high"]`
	for _, tc := range []struct {
		name string
		call func() (int, string)
	}{
		{"an empty model", func() (int, string) { return f.alias(t, "fast", aliasWith("", "")) }},
		{"a spaced model", func() (int, string) { return f.alias(t, "fast", aliasWith("gpt test", "")) }},
		{"a 129-character model", func() (int, string) { return f.alias(t, "fast", aliasWith(strings.Repeat("m", 129), "")) }},
		{"nine efforts", func() (int, string) { return f.alias(t, "fast", aliasWith("gpt-test", nine)) }},
		{"vendor Open_AI", func() (int, string) {
			return f.alias(t, "fast", `{"vendor":"Open_AI","model":"gpt-test","input_cap":100000,"max_tokens_default":4096,"max_tokens_cap":16384}`)
		}},
		{"alias version", func() (int, string) { return f.alias(t, "version", inferenceAliasBody) }},
		{"default above cap", func() (int, string) {
			return f.alias(t, "fast", `{"vendor":"openai","model":"gpt-test","input_cap":100000,"max_tokens_default":16385,"max_tokens_cap":16384}`)
		}},
		{"a negative price", func() (int, string) {
			return f.price(t, "fast", `{"currency":"eur","input":"-0.15","output":"0.6"}`)
		}},
		{"currency jpy", func() (int, string) { return f.price(t, "fast", `{"currency":"jpy","input":"0.15","output":"0.6"}`) }},
	} {
		before := inferenceSettingsBytes(t, f.st)
		f.bucket.take()
		puts := f.bucket.okPuts()
		status, body := tc.call()
		if status != http.StatusBadRequest {
			t.Fatalf("%s = %d %s, want 400", tc.name, status, body)
		}
		if after := inferenceSettingsBytes(t, f.st); after != before {
			t.Fatalf("%s changed the tables:\n%s\nwant\n%s", tc.name, after, before)
		}
		if ev := f.bucket.take(); len(ev) != 0 || f.bucket.okPuts() != puts {
			t.Fatalf("%s made bucket calls %v", tc.name, ev)
		}
	}
	res, err := f.srv.publishInference(context.Background(), soleInferenceHold, true)
	if err != nil || !res.Wrote {
		t.Fatalf("forced publication = %+v, %v", res, err)
	}
	// inferenceBucketObject opens the object with authority.Open under the
	// console's key, and fails the test if it does not verify.
	if o, _, ok := inferenceBucketObject(t, f.inferenceFx); !ok || o.Revision != res.Revision {
		t.Fatalf("after the forced publication the bucket holds revision %d (present %v), want %d", o.Revision, ok, res.Revision)
	}
	f.clock.add(15 * time.Minute)
	puts := f.bucket.okPuts()
	if err := inferenceTickOn(f.srv); err != nil {
		t.Fatalf("the tick 15 minutes later: %v", err)
	}
	if f.bucket.okPuts() != puts+1 {
		t.Fatalf("the tick 15 minutes later wrote %d objects, want 1", f.bucket.okPuts()-puts)
	}
	o, _, _ := inferenceBucketObject(t, f.inferenceFx)
	if o.Revision != res.Revision+1 || o.Aliases["fast"].Model != "gpt-test" {
		t.Fatalf("re-signed object = revision %d alias %+v", o.Revision, o.Aliases["fast"])
	}
}

// TestInferencePriceSet: cached_input defaults to input; an unknown alias
// is 404; each set raises price_version by one and stamps its row; the
// signed table's version is the highest row's.
func TestInferencePriceSet(t *testing.T) {
	f := newInferenceDoorFx(t)
	f.mustAlias(t, "fast")
	status, body := f.price(t, "fast", `{"currency":"eur","input":"0.15","output":"0.6"}`)
	if status != http.StatusOK {
		t.Fatalf("price set = %d %s", status, body)
	}
	ans := inferenceJSON(t, body)
	if ans["cached_input"] != "0.150000" || ans["input"] != "0.150000" || ans["output"] != "0.600000" ||
		ans["version"] != float64(1) || ans["currency"] != "eur" {
		t.Fatalf("answer = %v", ans)
	}
	if n := inferenceCount(t, f.st, `SELECT cached_input FROM inference_prices WHERE alias = 'fast' AND currency = 'eur'`); n != 150000 {
		t.Fatalf("stored cached_input = %d, want the input's 150000", n)
	}
	for i, tc := range []struct{ body, currency string }{
		{`{"vendor":true,"input":"0.1","cached_input":"0.05","output":"0.4"}`, "vendor"},
		{`{"currency":"eur","input":"0.2","output":"0.8"}`, "eur"},
		{`{"currency":"usd","input":"0.25","output":"1"}`, "usd"},
	} {
		status, body := f.price(t, "fast", tc.body)
		if status != http.StatusOK {
			t.Fatalf("price set %d = %d %s", i, status, body)
		}
		want := int64(i + 2)
		if got := inferenceJSON(t, body)["version"]; got != float64(want) {
			t.Fatalf("price set %d version = %v, want %d", i, got, want)
		}
		if st := inferenceState(t, f.st); st.PriceVersion != want {
			t.Fatalf("price_version after set %d = %d, want %d", i, st.PriceVersion, want)
		}
		if n := inferenceCount(t, f.st, `SELECT version FROM inference_prices WHERE alias = 'fast' AND currency = ?`, tc.currency); int64(n) != want {
			t.Fatalf("the %s row's version = %d, want %d", tc.currency, n, want)
		}
	}
	if n := inferenceCount(t, f.st, `SELECT cached_input FROM inference_prices WHERE alias = 'fast' AND currency = 'vendor'`); n != 50000 {
		t.Fatalf("vendor cached_input = %d, want 50000", n)
	}
	o, _, ok := inferenceBucketObject(t, f.inferenceFx)
	if !ok || o.Prices.Version != "4" {
		t.Fatalf("signed Prices.Version = %q, want 4, the highest row version", o.Prices.Version)
	}
	if p := o.Prices.ByAlias["fast"]; p.Sell["eur"].Input != 200000 || p.VendorUSD.CachedInput != 50000 {
		t.Fatalf("signed prices = %+v", p)
	}

	before := inferenceSettingsBytes(t, f.st)
	status, body = f.price(t, "slow", `{"currency":"eur","input":"0.15","output":"0.6"}`)
	inferenceErrorIs(t, "an unknown alias", status, body, http.StatusNotFound, fmt.Sprintf(inferencePriceUnknownAliasText, "slow"))
	for _, tc := range []struct{ name, body, want string }{
		{"both", `{"currency":"eur","vendor":true,"input":"1","output":"1"}`, inferencePriceOneOfText},
		{"neither", `{"input":"1","output":"1"}`, inferencePriceOneOfText},
		{"a malformed amount", `{"currency":"eur","input":"1.0000001","output":"1"}`, fmt.Sprintf(inferenceAmountInvalidText, "1.0000001")},
		{"an empty output", `{"currency":"eur","input":"1"}`, fmt.Sprintf(inferenceAmountInvalidText, "")},
	} {
		status, body := f.price(t, "fast", tc.body)
		inferenceErrorIs(t, tc.name, status, body, http.StatusBadRequest, tc.want)
	}
	if after := inferenceSettingsBytes(t, f.st); after != before {
		t.Fatalf("refused price sets changed the tables")
	}
}

// inferenceCreditFx is a door fixture with a live account billed in eur.
func inferenceCreditFx(t *testing.T) (*inferenceDoorFx, *Account) {
	t.Helper()
	f := newInferenceDoorFx(t)
	acct := inferenceAccount(t, f.st, "kthreex")
	inferenceBilling(t, f.st, acct, "eur")
	return f, acct
}

var inferenceCreditIDRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// TestInferenceCreditDoor: 201 with a 32-hex id; the object signs the
// entry and the account's currency; the audit row names the operator and
// the id; a credit in another currency is 409 with no row; a tombstoned
// account is 404; amounts and notes outside the rules are 400.
func TestInferenceCreditDoor(t *testing.T) {
	f, acct := inferenceCreditFx(t)
	status, body := f.credit(t, `{"account":"`+acct.Sqid+`","amount":"25","note":"first top-up"}`)
	if status != http.StatusCreated {
		t.Fatalf("credit = %d %s", status, body)
	}
	ans := inferenceJSON(t, body)
	id, _ := ans["id"].(string)
	if !inferenceCreditIDRe.MatchString(id) || ans["account"] != acct.Sqid || ans["amount"] != "25.000000" ||
		ans["currency"] != "eur" || ans["revision"] != float64(1) || ans["wait"] != inferenceCreditsPath+id {
		t.Fatalf("answer = %v", ans)
	}
	o, _, ok := inferenceBucketObject(t, f.inferenceFx)
	if !ok || o.Accounts[acct.Sqid].Currency != "eur" {
		t.Fatalf("signed accounts = %v (present %v)", o.Accounts, ok)
	}
	if !slices.ContainsFunc(o.Credits, func(c authority.Credit) bool {
		return c.ID == id && c.Account == acct.Sqid && c.Currency == "eur" && c.Amount == 25_000_000
	}) {
		t.Fatalf("signed credits %+v do not carry %s", o.Credits, id)
	}
	var addr, detail string
	if err := f.st.db.QueryRow(`SELECT address, detail FROM audit WHERE account_id = ? AND app = 'platform' AND action = 'inference-credit'`,
		OpsAccountID).Scan(&addr, &detail); err != nil {
		t.Fatal(err)
	}
	if addr != inferenceTestOperator || !strings.Contains(detail, id) {
		t.Fatalf("audit = %q %q, want the operator and the id", addr, detail)
	}
	var operator, note string
	if err := f.st.db.QueryRow(`SELECT operator, note FROM inference_credits WHERE id = ?`, id).Scan(&operator, &note); err != nil ||
		operator != inferenceTestOperator || note != "first top-up" {
		t.Fatalf("row operator %q note %q, %v", operator, note, err)
	}

	status, body = f.credit(t, `{"account":"`+acct.Sqid+`","amount":"5","currency":"usd"}`)
	inferenceErrorIs(t, "a credit in another currency", status, body, http.StatusConflict, fmt.Sprintf(inferenceCurrencyFixedText, "eur"))
	if n := inferenceCount(t, f.st, `SELECT COUNT(*) FROM inference_credits`); n != 1 {
		t.Fatalf("%d credits after the refusal, want 1", n)
	}

	gone := inferenceAccount(t, f.st, "gonecoo")
	inferenceBilling(t, f.st, gone, "eur")
	inferenceExec(t, f.st, `UPDATE accounts SET deleted_at = 1 WHERE id = ?`, gone.ID)
	for _, sqid := range []string{gone.Sqid, "nosuchacct", ""} {
		status, body := f.credit(t, `{"account":"`+sqid+`","amount":"5"}`)
		inferenceErrorIs(t, "account "+sqid, status, body, http.StatusNotFound, inferenceUnknownAccountText)
	}

	fresh := inferenceAccount(t, f.st, "nobilling")
	for _, tc := range []struct {
		name, body string
		status     int
		want       string
	}{
		{"seven decimals", `{"account":"` + acct.Sqid + `","amount":"1.0000001"}`, http.StatusBadRequest, fmt.Sprintf(inferenceAmountInvalidText, "1.0000001")},
		{"words", `{"account":"` + acct.Sqid + `","amount":"ten"}`, http.StatusBadRequest, fmt.Sprintf(inferenceAmountInvalidText, "ten")},
		{"zero", `{"account":"` + acct.Sqid + `","amount":"-0.000000"}`, http.StatusBadRequest, inferenceAmountZeroText},
		{"too large", `{"account":"` + acct.Sqid + `","amount":"1000000.000001"}`, http.StatusBadRequest, inferenceAmountTooLargeText},
		{"jpy", `{"account":"` + acct.Sqid + `","amount":"1","currency":"jpy"}`, http.StatusBadRequest, fmt.Sprintf(inferenceCurrencyUnofferedText, "jpy")},
		{"a long note", `{"account":"` + acct.Sqid + `","amount":"1","note":"` + strings.Repeat("n", 201) + `"}`, http.StatusBadRequest, inferenceNoteInvalidText},
		{"a control byte", `{"account":"` + acct.Sqid + `","amount":"1","note":"a\u0007b"}`, http.StatusBadRequest, inferenceNoteInvalidText},
		{"no currency anywhere", `{"account":"` + fresh.Sqid + `","amount":"1"}`, http.StatusBadRequest, inferenceCurrencyNeededText},
	} {
		status, body := f.credit(t, tc.body)
		inferenceErrorIs(t, tc.name, status, body, tc.status, tc.want)
	}
	if n := inferenceCount(t, f.st, `SELECT COUNT(*) FROM inference_credits`); n != 1 {
		t.Fatalf("%d credits after the refusals, want 1", n)
	}
	status, body = f.credit(t, `{"account":"`+acct.Sqid+`","amount":"-1.5","note":"`+strings.Repeat("n", 200)+`"}`)
	if status != http.StatusCreated || inferenceJSON(t, body)["amount"] != "-1.500000" {
		t.Fatalf("a correction with a 200-byte note = %d %s", status, body)
	}
	status, body = f.credit(t, `{"account":"`+acct.Sqid+`","amount":"1","extra":true}`)
	if status != http.StatusBadRequest || !strings.Contains(body, "unknown field") {
		t.Fatalf("an unknown field = %d %s", status, body)
	}
}

// TestInferenceCreditFrozenWhileBehind: while behind, a credit is 409 with
// the D line, nothing is written and the bucket is not called.
func TestInferenceCreditFrozenWhileBehind(t *testing.T) {
	f, acct := inferenceCreditFx(t)
	inferenceExec(t, f.st, `UPDATE inference_publish SET behind_since = ? WHERE id = 1`, inferenceT0.Unix())
	before := inferenceSettingsBytes(t, f.st)
	f.bucket.take()
	status, body := f.credit(t, `{"account":"`+acct.Sqid+`","amount":"25"}`)
	inferenceErrorIs(t, "credit while behind", status, body, http.StatusConflict, inferenceBehindText)
	for _, table := range []string{"inference_credits", "inference_accounts"} {
		if n := inferenceCount(t, f.st, `SELECT COUNT(*) FROM `+table); n != 0 {
			t.Fatalf("%s has %d rows", table, n)
		}
	}
	if inferenceSettingsBytes(t, f.st) != before {
		t.Fatal("the publish row changed")
	}
	if ev := f.bucket.take(); len(ev) != 0 || f.bucket.okPuts() != 0 {
		t.Fatalf("bucket calls %v", ev)
	}
}

// TestInferenceCreditPublishFails: a failed Put after the commit answers
// 202 with b.saved_retry and the id; the row stays, and the next tick
// publishes it.
func TestInferenceCreditPublishFails(t *testing.T) {
	f, acct := inferenceCreditFx(t)
	f.bucket.hooks(nil, func(context.Context, []byte) error { return errors.New("the bucket refused the write") })
	status, body := f.credit(t, `{"account":"`+acct.Sqid+`","amount":"25"}`)
	if status != http.StatusAccepted {
		t.Fatalf("credit with a failing Put = %d %s, want 202", status, body)
	}
	ans := inferenceJSON(t, body)
	id, _ := ans["id"].(string)
	if ans["message"] != inferenceSavedRetryText || !inferenceCreditIDRe.MatchString(id) || ans["revision"] != nil {
		t.Fatalf("answer = %v", ans)
	}
	if n := inferenceCount(t, f.st, `SELECT COUNT(*) FROM inference_credits WHERE id = ?`, id); n != 1 {
		t.Fatalf("the credit row is gone")
	}
	if _, _, ok := inferenceBucketObject(t, f.inferenceFx); ok {
		t.Fatal("an object was written")
	}
	f.bucket.hooks(nil, nil)
	f.clock.add(time.Minute)
	if err := inferenceTickOn(f.srv); err != nil {
		t.Fatal(err)
	}
	o, _, ok := inferenceBucketObject(t, f.inferenceFx)
	if !ok || !slices.ContainsFunc(o.Credits, func(c authority.Credit) bool { return c.ID == id }) {
		t.Fatalf("the next tick did not publish %s", id)
	}
}

// TestInferenceCreditWait: each poll is one heartbeat Get; absent is
// pending with the pointer back to this door, applied carries the balance,
// refused is refused, and a heartbeat over 15 minutes old is pending.
func TestInferenceCreditWait(t *testing.T) {
	f, acct := inferenceCreditFx(t)
	status, body := f.credit(t, `{"account":"`+acct.Sqid+`","amount":"25"}`)
	if status != http.StatusCreated {
		t.Fatalf("credit = %d %s", status, body)
	}
	id := inferenceJSON(t, body)["id"].(string)
	key := authority.HeartbeatKey(inferenceTestBox)
	f.bucket.mu.Lock()
	f.bucket.reads = true
	f.bucket.mu.Unlock()
	f.bucket.take()
	poll := func(what string) map[string]any {
		t.Helper()
		status, body := f.wait(t, id)
		if status != http.StatusOK {
			t.Fatalf("%s: wait = %d %s", what, status, body)
		}
		if ev := f.bucket.take(); !slices.Equal(ev, []string{"read:" + key}) {
			t.Fatalf("%s: bucket calls %v, want one heartbeat Get", what, ev)
		}
		return inferenceJSON(t, body)
	}
	ans := poll("no heartbeat")
	if ans["state"] != "pending" || ans["currency"] != "eur" || ans["message"] != fmt.Sprintf(inferenceCreditPendingText, id) ||
		ans["wait"] != inferenceCreditsPath+id || ans["balance"] != nil || ans["read_at"] != nil {
		t.Fatalf("no heartbeat: %v", ans)
	}

	readAt := f.clock.Now().Add(-30 * time.Second)
	beat := func(written time.Time, applied, refused []string) {
		t.Helper()
		hb := authority.Heartbeat{V: 1, Box: inferenceTestBox, ReadAt: readAt, WrittenAt: written,
			CreditsApplied: map[string][]string{acct.Sqid: applied},
			Balances:       map[string]authority.HeartbeatBalance{acct.Sqid: {Currency: "eur", Available: 66_250_000}}}
		if refused != nil {
			hb.CreditsRefused = map[string][]string{acct.Sqid: refused}
		}
		raw, err := json.Marshal(hb)
		if err != nil {
			t.Fatal(err)
		}
		inferencePutKey(t, f.inferenceFx, key, raw)
	}
	other := strings.Repeat("0", 32)
	beat(f.clock.Now(), []string{other}, nil)
	if ans := poll("heartbeat without it"); ans["state"] != "pending" || ans["read_at"] == nil {
		t.Fatalf("a heartbeat without the id: %v", ans)
	}
	beat(f.clock.Now().Add(-inferenceHeartbeatStale), []string{other, id}, nil)
	ans = poll("applied")
	if ans["state"] != "applied" || ans["balance"] != "66.250000" || ans["currency"] != "eur" ||
		ans["read_at"] != readAt.UTC().Format(time.RFC3339) || ans["message"] != nil || ans["wait"] != nil {
		t.Fatalf("applied, 15 minutes old: %v", ans)
	}
	beat(f.clock.Now().Add(-inferenceHeartbeatStale-time.Second), []string{id}, nil)
	if ans := poll("stale"); ans["state"] != "pending" {
		t.Fatalf("applied, 15 minutes and 1 s old: %v, want pending (F9)", ans)
	}
	beat(f.clock.Now(), []string{other}, []string{id})
	if ans := poll("refused"); ans["state"] != "refused" || ans["balance"] != nil {
		t.Fatalf("refused: %v", ans)
	}
	inferencePutKey(t, f.inferenceFx, key, []byte(`{"v":1,"box":"gw-2"}`))
	if ans := poll("another box's body"); ans["state"] != "pending" {
		t.Fatalf("an undecodable heartbeat: %v, want pending", ans)
	}

	for _, bad := range []string{strings.Repeat("f", 32), "short", strings.ToUpper(id)} {
		status, body := f.wait(t, bad)
		if status != http.StatusNotFound || body != "404 page not found\n" {
			t.Fatalf("wait for %q = %d %q, want the plain 404", bad, status, body)
		}
	}
	if ev := f.bucket.take(); len(ev) != 0 {
		t.Fatalf("an unknown id read the bucket: %v", ev)
	}
}

// TestInferenceOperatorDoorsClosed: the operator patterns are closed doors,
// registered with the zero Set, host-claim-gated (preflight F7) and inside
// systemDoors. inferenceClosedDoors also holds Task 8's four customer
// doors, which TestInferenceEnableDoorPersonOnly pins.
func TestInferenceOperatorDoorsClosed(t *testing.T) {
	fx := newConsoleFixture(t)
	operator := 0
	for _, pattern := range inferenceClosedDoors {
		if !slices.Contains(closedDoors, pattern) {
			t.Errorf("%s is not in closedDoors", pattern)
		}
		set, ok := fx.srv.cliRoles[pattern]
		if !ok || !set.Empty() {
			t.Errorf("%s: registered %v, empty %v; want the zero Set", pattern, ok, set.Empty())
		}
		if strings.Contains(pattern, "/api/cli/system/") {
			operator++
		}
	}
	if operator != 5 || len(inferenceClosedDoors) != 9 {
		t.Fatalf("%d inference operator doors of %d closed, want 5 of 9 (four from Task 6, recover from Task 7, four customer doors from Task 8)",
			operator, len(inferenceClosedDoors))
	}
}

// TestInferenceDoorsOffOnHostClaim (R1 P1-4): a host-claim console
// registers none of the inference doors, so none is in its census and each
// answers 404; an ordinary console registers each. The doors are the closed
// ones and Task 8's app status, which keeps the relay's Allow(Admin).
func TestInferenceDoorsOffOnHostClaim(t *testing.T) {
	cx := newClaimCase(t)
	claimed := claimInventoryKeys(cx.srv.claimEntries.snapshot())
	plain := newConsoleFixture(t)
	registered := claimInventoryKeys(plain.srv.claimEntries.snapshot())
	doors := append(slices.Clone(inferenceClosedDoors), inferenceAppStatusDoor)
	for _, want := range inferenceCustomerDoors {
		if !slices.Contains(doors, want) {
			t.Fatalf("customer door %s is not checked here", want)
		}
	}
	for _, pattern := range doors {
		if slices.Contains(claimed, "route "+pattern) {
			t.Errorf("%s is registered on a host-claim console", pattern)
		}
		if _, ok := claimFixtures["route "+pattern]; ok {
			t.Errorf("%s has a host-claim fixture", pattern)
		}
		if _, ok := cx.srv.cliRoles[pattern]; ok {
			t.Errorf("%s has a role set on a host-claim console", pattern)
		}
		if !slices.Contains(registered, "route "+pattern) {
			t.Errorf("%s is not registered on an ordinary console", pattern)
		}
		method, path, _ := strings.Cut(pattern, " ")
		path = strings.NewReplacer("{id}", strings.Repeat("ab", 16), "{name}", "fast", "{alias}", "fast",
			"{account}", cx.sqid, "{app}", "kass").Replace(path)
		body := ""
		if method != http.MethodGet {
			body = `{}`
		}
		if status := cx.api(t, method, path, body); status != http.StatusNotFound {
			t.Errorf("%s on a host-claim console = %d, want 404", pattern, status)
		}
	}
}

// inferenceWithin runs call and fails the test if it does not return within
// 5 s: the bound a hung door would break (no sleep; the call's own budget
// is far shorter).
func inferenceWithin(t *testing.T, what string, call func() (int, string)) (int, string) {
	t.Helper()
	type answer struct {
		status int
		body   string
	}
	got := make(chan answer, 1)
	go func() {
		status, body := call()
		got <- answer{status, body}
	}()
	select {
	case a := <-got:
		return a.status, a.body
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not return within 5 s", what)
		return 0, ""
	}
}

// TestInferenceDoorPublishBounded (Astra Task 6 r1-1): a door whose
// post-commit publication waits on a lock another holder keeps answers 202
// b.saved_retry within its budget, the committed row stays and the
// obligation stays owed, and the next tick publishes once the lock is free.
// Run once with the publication lock held and once, on a leased console,
// with the policy writer's acquisition lock held.
func TestInferenceDoorPublishBounded(t *testing.T) {
	for _, tc := range []struct {
		name   string
		leased bool
		lock   func(s *Server) *ctxMutex
		events []string
	}{
		{"publication lock", false, func(s *Server) *ctxMutex { return &s.inferencePublishMu }, []string{"get", "put"}},
		{"policy writer lock", true, func(s *Server) *ctxMutex { return &s.policyLeaseMu }, []string{"lease", "get", "put"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &inferenceDoorFx{inferenceFx: newInferenceFx(t, tc.leased), op: Principal{Kind: PrincipalUser, Address: inferenceTestOperator}}
			f.srv.cfg.SystemOperators = []string{inferenceTestOperator}
			f.srv.cli.write = newRateLimiter(1<<20, time.Minute)
			f.srv.inferenceDoorBudget = 100 * time.Millisecond
			acct := inferenceAccount(t, f.st, "kthreex")
			inferenceBilling(t, f.st, acct, "eur")
			mu := tc.lock(f.srv)
			if err := mu.Lock(context.Background()); err != nil {
				t.Fatal(err)
			}
			held := true
			t.Cleanup(func() {
				if held {
					mu.Unlock()
				}
			})
			f.bucket.take()
			status, body := inferenceWithin(t, "the credit door", func() (int, string) {
				return f.credit(t, `{"account":"`+acct.Sqid+`","amount":"25"}`)
			})
			if status != http.StatusAccepted {
				t.Fatalf("credit with the lock held = %d %s, want 202", status, body)
			}
			ans := inferenceJSON(t, body)
			id, _ := ans["id"].(string)
			if ans["message"] != inferenceSavedRetryText || !inferenceCreditIDRe.MatchString(id) {
				t.Fatalf("answer = %v", ans)
			}
			status, body = inferenceWithin(t, "the alias door", func() (int, string) { return f.alias(t, "fast", inferenceAliasBody) })
			if status != http.StatusAccepted || inferenceJSON(t, body)["message"] != inferenceSavedRetryText {
				t.Fatalf("alias set with the lock held = %d %s, want 202", status, body)
			}
			if ev := f.bucket.take(); len(ev) != 0 {
				t.Fatalf("bucket calls while the lock was held: %v", ev)
			}
			if n := inferenceCount(t, f.st, `SELECT COUNT(*) FROM inference_credits WHERE id = ?`, id); n != 1 {
				t.Fatal("the committed credit is gone")
			}
			if st := inferenceState(t, f.st); st.PublishedHash != "" {
				t.Fatalf("published while the lock was held: %+v", st)
			}
			mu.Unlock()
			held = false
			f.clock.add(time.Minute)
			if err := inferenceTickOn(f.srv); err != nil {
				t.Fatal(err)
			}
			if ev := f.bucket.take(); !slices.Equal(ev, tc.events) {
				t.Fatalf("the next tick's events = %v, want %v", ev, tc.events)
			}
			o, _, ok := inferenceBucketObject(t, f.inferenceFx)
			if !ok || o.Aliases["fast"].Model != "gpt-test" ||
				!slices.ContainsFunc(o.Credits, func(c authority.Credit) bool { return c.ID == id }) {
				t.Fatalf("the next tick did not publish the saved settings")
			}
			if st := inferenceState(t, f.st); st.PublishDue != 0 {
				t.Fatalf("publish_due = %d after the tick, want 0", st.PublishDue)
			}
		})
	}
}

// TestInferenceCreditWaitHeartbeatBounded (Astra Task 6 r1-2): the credit
// wait's heartbeat read carries a deadline; a store that never answers is
// cut off by it, the poll answers pending, and it made exactly one Get.
func TestInferenceCreditWaitHeartbeatBounded(t *testing.T) {
	f, acct := inferenceCreditFx(t)
	status, body := f.credit(t, `{"account":"`+acct.Sqid+`","amount":"25"}`)
	if status != http.StatusCreated {
		t.Fatalf("credit = %d %s", status, body)
	}
	id := inferenceJSON(t, body)["id"].(string)
	f.srv.inferenceHeartbeatBudget = 100 * time.Millisecond
	key := authority.HeartbeatKey(inferenceTestBox)
	var hadDeadline bool
	var ended error
	f.bucket.mu.Lock()
	f.bucket.reads = true
	f.bucket.otherGet = func(ctx context.Context, k string) error {
		if k != key {
			return nil
		}
		_, hadDeadline = ctx.Deadline()
		<-ctx.Done() // the hung store: it answers only when the caller gives up
		ended = ctx.Err()
		return ended
	}
	f.bucket.mu.Unlock()
	f.bucket.take()
	status, body = inferenceWithin(t, "the credit wait", func() (int, string) { return f.wait(t, id) })
	if status != http.StatusOK || inferenceJSON(t, body)["state"] != "pending" {
		t.Fatalf("wait against a hung store = %d %s, want 200 pending", status, body)
	}
	if !hadDeadline || !errors.Is(ended, context.DeadlineExceeded) {
		t.Fatalf("the heartbeat read had deadline %v and ended with %v, want a deadline that expired", hadDeadline, ended)
	}
	if ev := f.bucket.take(); !slices.Equal(ev, []string{"read:" + key}) {
		t.Fatalf("bucket calls %v, want one heartbeat Get", ev)
	}
}

// TestInferenceOperatorDoorsOffRefuse (controller ruling, Task 6 fix round
// 1): on a console that does not publish inference, every operator door
// refuses up front with enable's refusal, 503, saving and reading nothing.
func TestInferenceOperatorDoorsOffRefuse(t *testing.T) {
	for _, tc := range []struct {
		name string
		off  func(*Config)
		want string
	}{
		{"no gateway", func(c *Config) { c.InferenceURL = "" }, inferenceNoGatewayText},
		{"no box", func(c *Config) { c.InferenceBox = "" }, inferenceNoBoxText},
		{"no signing key", func(c *Config) { c.Key = nil }, inferenceNoSigningKeyText},
		{"no bucket", func(c *Config) { c.Releases = nil }, inferenceNoBucketText},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, acct := inferenceCreditFx(t)
			f.mustAlias(t, "fast")
			status, body := f.credit(t, `{"account":"`+acct.Sqid+`","amount":"25"}`)
			if status != http.StatusCreated {
				t.Fatalf("credit = %d %s", status, body)
			}
			id := inferenceJSON(t, body)["id"].(string)
			tc.off(&f.srv.cfg)
			if err := f.srv.inferenceConfigured(); err == nil || err.Error() != tc.want {
				t.Fatalf("enable's refusal = %v, want %q", err, tc.want)
			}
			before := inferenceSettingsBytes(t, f.st) + inferenceRowBytes(t, f.st, `SELECT * FROM inference_credits ORDER BY id`) +
				inferenceRowBytes(t, f.st, `SELECT * FROM inference_accounts`)
			f.bucket.mu.Lock()
			f.bucket.reads = true
			f.bucket.mu.Unlock()
			f.bucket.take()
			for _, call := range []struct {
				what string
				do   func() (int, string)
			}{
				{"credit", func() (int, string) { return f.credit(t, `{"account":"`+acct.Sqid+`","amount":"5"}`) }},
				{"credit wait", func() (int, string) { return f.wait(t, id) }},
				{"alias set", func() (int, string) { return f.alias(t, "deep", inferenceAliasBody) }},
				{"price set", func() (int, string) {
					return f.price(t, "fast", `{"currency":"eur","input":"0.15","output":"0.6"}`)
				}},
				{"recover plan", func() (int, string) { return f.recover(t, `{}`) }},
				{"recover", func() (int, string) { return f.recover(t, `{"confirm":true}`) }},
			} {
				status, body := call.do()
				inferenceErrorIs(t, call.what, status, body, http.StatusServiceUnavailable, tc.want)
			}
			after := inferenceSettingsBytes(t, f.st) + inferenceRowBytes(t, f.st, `SELECT * FROM inference_credits ORDER BY id`) +
				inferenceRowBytes(t, f.st, `SELECT * FROM inference_accounts`)
			if after != before {
				t.Fatal("a refused door changed the tables")
			}
			if ev := f.bucket.take(); len(ev) != 0 {
				t.Fatalf("a refused door called the bucket: %v", ev)
			}
		})
	}
}
