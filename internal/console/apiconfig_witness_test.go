package console

// Witnesses from the config receipts branch review (#522 plan 1, round 1):
// a supplied precondition never vanishes, a team is authorised on the
// snapshot it is shown, a receipt describes the completed request, a
// default bundle that could not be compared says so, and the door's
// refusals, ownership checks, account isolation and secret handling hold
// end to end.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// keyHookStore counts the Gets of one key and, when at is reached, runs
// hook just before that Get, or fails it when fail is set. It claims an
// atomic conditional Put, as atomicDirStore does, so a conditional write is
// accepted.
type keyHookStore struct {
	release.Store
	key string

	mu   sync.Mutex
	gets int
	at   map[int]bool
	fail bool
	hook func(ctx context.Context)
}

func (k *keyHookStore) AtomicConditionalPut() {}

func (k *keyHookStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if key == k.key {
		k.mu.Lock()
		k.gets++
		hit := k.at[k.gets]
		hook, fail := k.hook, k.fail
		k.mu.Unlock()
		if hit {
			if fail {
				return nil, "", errors.New("test: injected read failure")
			}
			if hook != nil {
				hook(ctx)
			}
		}
	}
	return k.Store.Get(ctx, key)
}

func (k *keyHookStore) reset(at ...int) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.gets = 0
	k.at = map[int]bool{}
	for _, n := range at {
		k.at[n] = true
	}
}

func (k *keyHookStore) count() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.gets
}

// reqWithHeaders is rawReq with any number of values per header.
func reqWithHeaders(t *testing.T, method, u, bearer, body string, hdr http.Header) (int, string) {
	t.Helper()
	return reqWithBody(t, method, u, bearer, strings.NewReader(body), hdr)
}

// reqWithBody is reqWithHeaders over any reader. A reader of unknown length
// goes out chunked, so the door receives the body in pieces.
func reqWithBody(t *testing.T, method, u, bearer string, body io.Reader, hdr http.Header) (int, string) {
	t.Helper()
	req, err := http.NewRequest(method, u, body)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+bearer)
	for k, vs := range hdr {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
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
	return res.StatusCode, string(out)
}

// TestAPIConfigPutRefusesUnusablePrecondition is the guard on the one place
// the PUT decides whether a precondition was supplied (configIfVersion,
// round 2 ruling): if_version is a non-empty JSON string or absent. Every
// other form of the member, a repeated member, and an If-Match header
// (no longer a synonym) is a 400 before anything is read. None may fall
// back to an unconditional write, and none is a 412: no version was given.
func TestAPIConfigPutRefusesUnusablePrecondition(t *testing.T) {
	fx, token := configFixture(t, "code-config-precondition-forms")
	seedDefault(t, fx, token, envSet("A", "1"))
	key := appconfig.Key(release.OpsAccount, "titogo")
	cur := storedVersion(t, fx, key)
	stored := rawAtKey(t, fx, key)
	gen := genEtag(t, fx, "titogo")
	cs := useCfgCountStore(fx, true)
	u := configURL(fx, "titogo")
	const set = `"set":{"B":{"kind":"env","value":"2"}}`
	plain := "{" + set + "}"
	stale := `"cv1:` + strings.Repeat("0", 64) + `"`

	for _, c := range []struct {
		what    string
		body    string
		hdr     http.Header
		chunked bool // delivered one byte per read, as a chunked body
	}{
		{"null", `{"if_version":null,` + set + `}`, nil, false},
		{"empty string", `{"if_version":"",` + set + `}`, nil, false},
		{"blank string", `{"if_version":"  ",` + set + `}`, nil, false},
		{"number", `{"if_version":0,` + set + `}`, nil, false},
		{"boolean", `{"if_version":true,` + set + `}`, nil, false},
		{"object", `{"if_version":{},` + set + `}`, nil, false},
		{"array", `{"if_version":[],` + set + `}`, nil, false},
		{"a version then null", `{"if_version":` + stale + `,"if_version":null,` + set + `}`, nil, false},
		{"null then a version", `{"if_version":null,"if_version":"` + cur + `",` + set + `}`, nil, false},
		{"two versions", `{"if_version":` + stale + `,"if_version":"` + cur + `",` + set + `}`, nil, false},
		{"the same version twice", `{"if_version":"` + cur + `","if_version":"` + cur + `",` + set + `}`, nil, false},
		{"null under another case", `{"IF_VERSION":null,` + set + `}`, nil, false},
		{"two cases of the member", `{"if_version":"` + cur + `","If_Version":null,` + set + `}`, nil, false},
		{"an If-Match header", plain, http.Header{"If-Match": {`"` + cur + `"`}}, false},
		{"an If-Match header beside the field", `{"if_version":"` + cur + `",` + set + `}`, http.Header{"If-Match": {cur}}, false},
		{"an empty If-Match header", plain, http.Header{"If-Match": {""}}, false},
		// Round 3: the body is one JSON object and nothing after it, so no
		// precondition can sit where the decoder never looks.
		{"a trailing object with if_version", plain + "\n" + `{"if_version":` + stale + `}`, nil, false},
		{"a trailing object with if_version, in one-byte reads", plain + "\n" + `{"if_version":` + stale + `}`, nil, true},
		{"a trailing object without it", plain + `{"unset":["A"]}`, nil, false},
		{"trailing x", plain + "x", nil, false},
		{"a trailing ]", plain + "]", nil, false},
		{"a trailing {", plain + " {", nil, false},
		{"a trailing null", plain + " null", nil, false},
		{"a trailing 1", plain + "\n1", nil, false},
	} {
		before := cs.getCount()
		var status int
		var out string
		if c.chunked {
			status, out = reqWithBody(t, http.MethodPut, u, token, iotest.OneByteReader(strings.NewReader(c.body)), c.hdr)
		} else {
			status, out = reqWithHeaders(t, http.MethodPut, u, token, c.body, c.hdr)
		}
		if status != http.StatusBadRequest {
			t.Errorf("%s = %d %s, want 400", c.what, status, out)
		}
		var e map[string]any
		if json.Unmarshal([]byte(out), &e) != nil || e["error"] == "" || strings.Contains(out, cur) {
			t.Errorf("%s: body %s, want an error naming no version", c.what, out)
		}
		if n := cs.getCount() - before; n != 0 {
			t.Errorf("%s read the store %d times, want 0", c.what, n)
		}
		if !bytes.Equal(rawAtKey(t, fx, key), stored) {
			t.Errorf("%s changed the stored bytes", c.what)
			_, etag, err := fx.rel.Get(context.Background(), key)
			if err == nil {
				_, err = fx.rel.Put(context.Background(), key, stored, etag)
			}
			if err != nil {
				t.Fatal(err)
			}
		}
		if g := genEtag(t, fx, "titogo"); g != gen {
			t.Errorf("%s bumped the generation", c.what)
			gen = g
		}
	}

	// A version under another case of the name is still the precondition:
	// a stale one is a 412, not an unconditional write.
	if status, out := reqWithHeaders(t, http.MethodPut, u, token, `{"If_Version":`+stale+`,`+set+`}`, nil); status != http.StatusPreconditionFailed {
		t.Fatalf("a stale If_Version = %d %s, want 412", status, out)
	}
	// An absent precondition is today's unconditional write, and a usable
	// one still works.
	if status, out := reqWithHeaders(t, http.MethodPut, u, token, `{"if_version":"`+cur+`",`+set+`}`, nil); status != http.StatusOK {
		t.Fatalf("a usable if_version = %d %s", status, out)
	}
	if status, out := reqWithHeaders(t, http.MethodPut, u, token, plain, nil); status != http.StatusOK {
		t.Fatalf("no precondition = %d %s", status, out)
	}
	// Whitespace after the object is not trailing data, in one read or in
	// one-byte reads.
	now := `"` + storedVersion(t, fx, key) + `"`
	if status, out := reqWithHeaders(t, http.MethodPut, u, token, `{"if_version":`+now+`,`+set+"}\n\t \r\n", nil); status != http.StatusOK {
		t.Fatalf("a body ending in whitespace = %d %s", status, out)
	}
	now = `"` + storedVersion(t, fx, key) + `"`
	if status, out := reqWithBody(t, http.MethodPut, u, token, iotest.OneByteReader(strings.NewReader(`{"if_version":`+now+`,`+set+"}\n")), nil); status != http.StatusOK {
		t.Fatalf("a chunked body ending in a newline = %d %s", status, out)
	}
}

// TestAPIConfigTeamGetOwnershipRace: a team GET is authorised on the bytes
// it answers with. A bundle that changes hands after the scope step, and
// gains a var and a version on the way, is the canonical 404, carrying
// nothing of the new bytes.
func TestAPIConfigTeamGetOwnershipRace(t *testing.T) {
	for _, c := range []struct {
		what  string
		owner string
	}{{"released", ""}, {"transferred", "beta"}} {
		t.Run(c.what, func(t *testing.T) {
			w := newTeamWorld(t, "code-team-get-race-"+c.what)
			ctx := context.Background()
			key := appconfig.EnvironmentKey(release.OpsAccount, "titogo", "team")
			var fired atomic.Bool
			var hookErr error
			h := func(r *http.Request) {
				if r.URL.Path != "/api/cli/apps/bab/titogo/config" || fired.Swap(true) {
					return
				}
				if _, err := appconfig.ApplyEnvironmentOwned(ctx, w.fx.rel, "bab", "titogo", "team", "alta",
					map[string]appconfig.Var{"LATER": {Kind: "env", Value: "later-canary"}}, nil); err != nil {
					hookErr = err
					return
				}
				if err := appconfig.SetEnvironmentOwner(ctx, w.fx.rel, "bab", "titogo", "team", "", nil); err != nil {
					hookErr = err
					return
				}
				if c.owner != "" {
					hookErr = appconfig.SetEnvironmentOwner(ctx, w.fx.rel, "bab", "titogo", "team", c.owner, nil)
				}
			}
			teamScopedHook.Store(&h)
			t.Cleanup(func() { teamScopedHook.Store(nil) })
			status, hdr, body := rawReq(t, http.MethodGet, w.url("/config?environment=team"), w.team, "")
			teamScopedHook.Store(nil)
			if !fired.Load() || hookErr != nil {
				t.Fatalf("the bundle did not change hands after the scope step (fired %v): %v", fired.Load(), hookErr)
			}
			assertNotFound(t, "team GET after the bundle changed hands", canonicalNotFound(t), status, hdr, body)
			now := storedVersion(t, w.fx, key)
			for _, leak := range []string{now, "LATER", "later-canary", "TEAM_ONLY"} {
				if strings.Contains(body, leak) {
					t.Errorf("the 404 carries %q: %s", leak, body)
				}
			}
		})
	}
}

// TestAPIConfigPutReceiptCoversExecDelivery: an unconditional request that
// sets vars and exec_delivery reports the version the whole request left,
// and a var set that changed nothing still reads as changed when
// exec_delivery moved the bundle.
func TestAPIConfigPutReceiptCoversExecDelivery(t *testing.T) {
	fx, token := configFixture(t, "code-config-receipt-exec")
	seedDefault(t, fx, token, envSet("A", "1"))
	useCfgCountStore(fx, true)
	key := appconfig.Key(release.OpsAccount, "titogo")
	before := storedVersion(t, fx, key)

	status, out := putJSON(t, configURL(fx, "titogo"), map[string]any{
		"set": envSet("A", "1"), "exec_delivery": "file",
	}, token)
	if status != http.StatusOK {
		t.Fatalf("PUT = %d %v", status, out)
	}
	r := receiptOf(t, out)
	if got := str(t, r, "version_before"); got != before {
		t.Errorf("version_before = %q, want %q", got, before)
	}
	if got, want := str(t, r, "version_after"), storedVersion(t, fx, key); got != want || got == before {
		t.Errorf("version_after = %q, want the stored %q after both writes", got, want)
	}
	if r["changed"] != true {
		t.Errorf("changed = %v, want true: exec_delivery moved the bundle", r["changed"])
	}
	// The version is the one to reuse: a conditional write at it lands.
	if status, out := putJSON(t, configURL(fx, "titogo"), map[string]any{
		"if_version": str(t, r, "version_after"), "set": envSet("B", "2"),
	}, token); status != http.StatusOK {
		t.Fatalf("a write at the receipt's version = %d %v", status, out)
	}
}

// TestAPIConfigTeamCreateReceiptCoversMinting: a team write that creates
// its environment mints the environment's platform credentials into it in
// further writes. The receipt reports the version after those, so the
// version it gives is the one a following conditional write can use, as
// the "none" refusal advises.
func TestAPIConfigTeamCreateReceiptCoversMinting(t *testing.T) {
	w := newPlatformWorld(t, "code-team-create-receipt")
	useCfgCountStore(w.fx, true)
	team := teamToken(t, w.fx.st, OpsAccountID, "alta-titogo", "titogo", "alta")
	key := appconfig.EnvironmentKey(release.OpsAccount, "titogo", "fresh")

	status, out := putJSON(t, w.fx.ts.URL+"/api/cli/apps/bab/titogo/config", map[string]any{
		"environment": "fresh", "set": envSet("K", "v"),
	}, team)
	if status != http.StatusOK {
		t.Fatalf("team create = %d %v", status, out)
	}
	if _, ok := w.vars(t, "fresh")["TITO_SMTP_USER"]; !ok {
		t.Fatal("the created environment got no mail credential: the witness needs minting on")
	}
	r := receiptOf(t, out)
	if str(t, r, "version_before") != appconfig.VersionNone {
		t.Errorf("version_before = %v, want none", r["version_before"])
	}
	if got, want := str(t, r, "version_after"), storedVersion(t, w.fx, key); got != want {
		t.Fatalf("version_after = %q, want the stored %q after minting", got, want)
	}
	if r["changed"] != true {
		t.Errorf("changed = %v", r["changed"])
	}
	if status, out := putJSON(t, w.fx.ts.URL+"/api/cli/apps/bab/titogo/config", map[string]any{
		"environment": "fresh", "if_version": str(t, r, "version_after"), "set": envSet("K2", "v"),
	}, team); status != http.StatusOK {
		t.Fatalf("a write at the creation receipt's version = %d %v", status, out)
	}
}

// TestAPIConfigPutOthersUnavailable: when either read of the default
// bundle fails, the write still lands and the receipt says the comparison
// was unavailable, keeping the read that worked.
func TestAPIConfigPutOthersUnavailable(t *testing.T) {
	for _, c := range []struct {
		what       string
		failGet    int
		wantBefore bool
	}{{"before", 1, false}, {"after", 2, true}} {
		t.Run(c.what, func(t *testing.T) {
			fx, token := configFixture(t, "code-config-others-unavailable-"+c.what)
			seedDefault(t, fx, token, envSet("BASE", "1"))
			defKey := appconfig.Key(release.OpsAccount, "titogo")
			def := storedVersion(t, fx, defKey)
			ks := &keyHookStore{Store: fx.rel, key: defKey, fail: true}
			ks.reset(c.failGet)
			fx.srv.cfg.Releases = ks

			status, out := putJSON(t, configURL(fx, "titogo"), map[string]any{
				"environment": "staging", "set": envSet("S", "1"),
			}, token)
			if status != http.StatusOK {
				t.Fatalf("PUT = %d %v, want the write to stand", status, out)
			}
			if ks.count() < 2 {
				t.Fatalf("the door read the default %d times, want 2", ks.count())
			}
			envKey := appconfig.EnvironmentKey(release.OpsAccount, "titogo", "staging")
			r := receiptOf(t, out)
			if str(t, r, "version_after") != storedVersion(t, fx, envKey) {
				t.Errorf("receipt = %v", r)
			}
			others, _ := r["others"].(map[string]any)
			pair, _ := others["default"].(map[string]any)
			if pair == nil || pair["unavailable"] != true {
				t.Fatalf("others = %v, want default marked unavailable", r["others"])
			}
			if c.wantBefore {
				if pair["before"] != def {
					t.Errorf("before = %v, want %q", pair["before"], def)
				}
				if _, ok := pair["after"]; ok {
					t.Errorf("after = %v from a failed read", pair["after"])
				}
			} else {
				if pair["after"] != def {
					t.Errorf("after = %v, want %q", pair["after"], def)
				}
				if _, ok := pair["before"]; ok {
					t.Errorf("before = %v from a failed read", pair["before"])
				}
			}
		})
	}
}

// TestAPIConfigTeamStaleCreateNoMint: a team's conditional write to an
// absent environment it could create, at any version but "none", is a 412
// naming "none". Nothing is written and nothing is minted, with minting on.
func TestAPIConfigTeamStaleCreateNoMint(t *testing.T) {
	w := newPlatformWorld(t, "code-team-stale-create")
	useCfgCountStore(w.fx, true)
	team := teamToken(t, w.fx.st, OpsAccountID, "alta-titogo", "titogo", "alta")
	ctx := context.Background()
	gen := genEtag(t, w.fx, "titogo")
	events := configEventCount(t, w.fx)

	status, out := putJSON(t, w.fx.ts.URL+"/api/cli/apps/bab/titogo/config", map[string]any{
		"environment": "fresh", "if_version": "cv1:" + strings.Repeat("0", 64), "set": envSet("K", "v"),
	}, team)
	if status != http.StatusPreconditionFailed || str(t, out, "version") != appconfig.VersionNone {
		t.Fatalf("stale team create = %d %v, want 412 naming none", status, out)
	}
	if _, _, found, err := appconfig.GetEnvironment(ctx, w.fx.rel, "bab", "titogo", "fresh"); err != nil || found {
		t.Fatalf("the refused create landed (found %v, %v)", found, err)
	}
	mrec, _, err := mail.Get(ctx, w.fx.rel, "bab", "titogo")
	if err != nil {
		t.Fatal(err)
	}
	if mrec.Environments["fresh"] != nil {
		t.Fatalf("a mail credential was minted for a refused create: %+v", mrec.Environments)
	}
	if rr := relayRecord(t, w.fx, "titogo"); rr.Environments["fresh"] != nil {
		t.Fatalf("a relay identity was minted for a refused create: %+v", rr.Environments)
	}
	if genEtag(t, w.fx, "titogo") != gen || configEventCount(t, w.fx) != events {
		t.Fatal("the refused create bumped the generation or left an audit row")
	}
}

// TestAPIConfigTeam412OwnershipRace: the bundle changing hands between a
// team's refused write and the read that names the current version is the
// canonical 404, not a 412 carrying another scope's version.
func TestAPIConfigTeam412OwnershipRace(t *testing.T) {
	w := newTeamWorld(t, "code-team-412-race")
	ctx := context.Background()
	key := appconfig.EnvironmentKey(release.OpsAccount, "titogo", "team")
	ks := &keyHookStore{Store: w.fx.rel, key: key}
	w.fx.srv.cfg.Releases = ks
	stale := putBody(t, map[string]any{"environment": "team", "if_version": "cv1:" + strings.Repeat("0", 64), "set": envSet("K", "v")})

	// The yardstick: the same stale write, untouched, is a 412, and its
	// last read of the bundle is the one that names the version.
	ks.reset()
	status, _, out := rawReq(t, http.MethodPut, w.url("/config"), w.team, stale)
	if status != http.StatusPreconditionFailed {
		t.Fatalf("yardstick = %d %s, want 412", status, out)
	}
	last := ks.count()

	ks.reset(last)
	ks.hook = func(ctx context.Context) {
		if err := appconfig.SetEnvironmentOwner(ctx, w.fx.rel, "bab", "titogo", "team", "", nil); err != nil {
			t.Error(err)
		}
		if err := appconfig.SetEnvironmentOwner(ctx, w.fx.rel, "bab", "titogo", "team", "beta", nil); err != nil {
			t.Error(err)
		}
	}
	status, hdr, out := rawReq(t, http.MethodPut, w.url("/config"), w.team, stale)
	assertNotFound(t, "412 re-read after the bundle changed hands", canonicalNotFound(t), status, hdr, out)
	if m, _, _, _ := appconfig.GetEnvironment(ctx, w.fx.rel, "bab", "titogo", "team"); m.OwnerScope != "beta" || m.Vars["K"].Kind != "" {
		t.Fatalf("after the race: owner %q, K %+v", m.OwnerScope, m.Vars["K"])
	}
	if strings.Contains(out, storedVersion(t, w.fx, key)) {
		t.Fatalf("the 404 names the new owner's version: %s", out)
	}
}

// TestAPIConfigSecondAccountSameNames: a real second account holding an app
// and a host of the same names is the canonical 404 on every config door,
// for a member of the first, and its bytes do not move.
func TestAPIConfigSecondAccountSameNames(t *testing.T) {
	fx, token := effectiveWorld(t, "code-config-second-account")
	ctx := context.Background()
	now := time.Now()
	if err := fx.st.CreateAccount(2, "bac", "widgets", "bob@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(2, "titogo", "bob@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if err := appconfig.SetEnv(ctx, fx.rel, "bac", "titogo", map[string]string{"THEIRS": "bac-canary"}); err != nil {
		t.Fatal(err)
	}
	if err := appconfig.SaveEnvironment(ctx, fx.rel, "bac", "titogo", "prod",
		map[string]appconfig.Var{"THEIRS_ENV": {Kind: "env", Value: "bac-env-canary"}}, nil); err != nil {
		t.Fatal(err)
	}
	rec := provision.Record{Schema: 1, Host: effectiveHost, Slug: "a", App: "titogo", Account: "bac",
		Pool: "tito", Region: "ie", Channel: "stable", Environment: "prod",
		CreatedAt: now.UTC(), CreatedBy: "bob@keymail.dev"}
	if err := provision.CreateRecord(ctx, fx.rel, rec); err != nil {
		t.Fatal(err)
	}
	defKey, envKey := appconfig.Key("bac", "titogo"), appconfig.EnvironmentKey("bac", "titogo", "prod")
	defBytes, envBytes := rawAtKey(t, fx, defKey), rawAtKey(t, fx, envKey)
	defVersion := appconfig.Version(defBytes, true)

	base := fx.ts.URL + "/api/cli/apps/bac/titogo"
	want := canonicalNotFound(t)
	for _, c := range []struct{ what, method, u, body string }{
		{"GET default", http.MethodGet, base + "/config", ""},
		{"GET environment", http.MethodGet, base + "/config?environment=prod", ""},
		{"effective", http.MethodGet, base + "/config/effective?host=" + effectiveHost, ""},
		{"PUT", http.MethodPut, base + "/config", putBody(t, map[string]any{"set": envSet("MINE", "1")})},
		{"conditional PUT", http.MethodPut, base + "/config", putBody(t, map[string]any{"if_version": defVersion, "set": envSet("MINE", "1")})},
	} {
		status, h, body := rawReq(t, c.method, c.u, token, c.body)
		assertNotFound(t, c.what, want, status, h, body)
		for _, leak := range []string{"bac-canary", "bac-env-canary", defVersion} {
			if strings.Contains(body, leak) {
				t.Errorf("%s carries %q", c.what, leak)
			}
		}
	}
	if !bytes.Equal(rawAtKey(t, fx, defKey), defBytes) || !bytes.Equal(rawAtKey(t, fx, envKey), envBytes) {
		t.Fatal("the second account's config moved")
	}
}

// TestAPIConfigEffectiveOverlaySecret: a secret the platform's overlay
// supplies shows in the effective view as its digest alone, with no value
// and no envelope.
func TestAPIConfigEffectiveOverlaySecret(t *testing.T) {
	fx, token := effectiveWorld(t, "code-config-effective-overlay-secret")
	_, _, envelope := sealedFor(t, "overlay-secret-canary")
	if _, _, err := appconfig.ApplyInstance(context.Background(), fx.rel, release.OpsAccount, "titogo", effectiveHost,
		map[string]appconfig.Var{"OS": {Kind: "secret", Envelope: envelope}}, nil); err != nil {
		t.Fatal(err)
	}
	raw := rawAtKey(t, fx, appconfig.InstanceConfigKey(release.OpsAccount, "titogo", effectiveHost))
	var overlay appconfig.Manifest
	if err := json.Unmarshal(raw, &overlay); err != nil {
		t.Fatal(err)
	}
	status, body := getRaw(t, effectiveURL(fx, "titogo", effectiveHost), token)
	if status != http.StatusOK {
		t.Fatalf("effective = %d %s", status, body)
	}
	if strings.Contains(body, envelope) || strings.Contains(body, "overlay-secret-canary") {
		t.Fatalf("the effective view carries the overlay secret: %s", body)
	}
	_, out := getJSON(t, effectiveURL(fx, "titogo", effectiveHost), token)
	row := varsByKey(t, out)["OS"]
	if str(t, row, "from") != appconfig.FromOverlay || str(t, row, "kind") != "secret" || str(t, row, "digest") != appconfig.Digest(overlay.Vars["OS"]) {
		t.Fatalf("OS = %v", row)
	}
	for _, field := range []string{"value", "envelope", "sealed_to"} {
		if _, ok := row[field]; ok {
			t.Errorf("overlay secret row carries %q: %v", field, row)
		}
	}
}
