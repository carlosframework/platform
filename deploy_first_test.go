package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/appconfig"
)

// firstDeployServer is a loopback console. Handlers are keyed "METHOD path";
// every request is recorded so tests can assert that nothing was written.
type firstDeployServer struct {
	mu       sync.Mutex
	handlers map[string]func(w http.ResponseWriter, body []byte)
	calls    []string
	bodies   map[string][]byte
	ts       *httptest.Server
}

func newFirstDeployServer(t *testing.T, handlers map[string]func(w http.ResponseWriter, body []byte)) *firstDeployServer {
	t.Helper()
	fs := &firstDeployServer{handlers: handlers, bodies: map[string][]byte{}}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	fs.ts = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		key := r.Method + " " + r.URL.Path
		fs.mu.Lock()
		fs.calls = append(fs.calls, key)
		fs.bodies[key] = body
		h := fs.handlers[key]
		fs.mu.Unlock()
		if h == nil {
			http.NotFound(w, r)
			return
		}
		h(w, body)
	}))
	fs.ts.Listener.Close()
	fs.ts.Listener = l
	fs.ts.Start()
	t.Cleanup(fs.ts.Close)
	return fs
}

func (f *firstDeployServer) wrote() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if !strings.HasPrefix(c, "GET ") {
			out = append(out, c)
		}
	}
	return out
}

func (f *firstDeployServer) called(key string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c == key {
			return true
		}
	}
	return false
}

func jsonReply(status int, v any) func(w http.ResponseWriter, body []byte) {
	return func(w http.ResponseWriter, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		json.NewEncoder(w).Encode(v)
	}
}

func captureFirstDeployStdout(t *testing.T) *bytes.Buffer {
	t.Helper()
	old := stdout
	var buf bytes.Buffer
	stdout = &buf
	t.Cleanup(func() { stdout = old })
	return &buf
}

func membership(apps ...string) map[string]any {
	return map[string]any{"accounts": []map[string]any{{"name": "acme", "sqid": "s1", "role": "owner", "apps": apps}}}
}

var acmeAcct = apiAcct{Seg: "acme"}

func TestEnsureDeployAppExistingMakesNoWrites(t *testing.T) {
	srv := newFirstDeployServer(t, map[string]func(http.ResponseWriter, []byte){
		"GET /api/cli/apps": jsonReply(200, membership("shop")),
	})
	buf := captureFirstDeployStdout(t)
	created, err := ensureDeployApp(context.Background(), newTestSession(srv.ts.URL), acmeAcct, "shop", "")
	if err != nil || created {
		t.Fatalf("created=%v err=%v, want false nil", created, err)
	}
	if w := srv.wrote(); len(w) != 0 {
		t.Fatalf("writes = %v, want none", w)
	}
	if srv.called("GET /api/cli/apps/acme/list") {
		t.Fatal("a listed app must not need the Trash listing")
	}
	_ = buf
}

func TestEnsureDeployAppAbsentCreatesNormalAppInRegion(t *testing.T) {
	srv := newFirstDeployServer(t, map[string]func(http.ResponseWriter, []byte){
		"GET /api/cli/apps":           jsonReply(200, membership("other")),
		"GET /api/cli/apps/acme/list": jsonReply(200, []map[string]any{{"app": "other"}}),
		"POST /api/cli/apps/acme/new": jsonReply(200, map[string]any{"account": "acme", "app": "shop", "region": "eu", "region_source": "chosen"}),
	})
	captureFirstDeployStdout(t)
	created, err := ensureDeployApp(context.Background(), newTestSession(srv.ts.URL), acmeAcct, "shop", "eu")
	if err != nil || !created {
		t.Fatalf("created=%v err=%v, want true nil", created, err)
	}
	var in map[string]any
	if err := json.Unmarshal(srv.bodies["POST /api/cli/apps/acme/new"], &in); err != nil {
		t.Fatal(err)
	}
	if in["name"] != "shop" || in["region"] != "eu" {
		t.Fatalf("create body = %v", in)
	}
	for _, k := range []string{"place", "control_plane", "build_probe", "analytics"} {
		if _, ok := in[k]; ok {
			t.Fatalf("create body carries %q, want a normal app: %v", k, in)
		}
	}
}

func TestEnsureDeployAppMatchesAccountBySqidWhenExact(t *testing.T) {
	srv := newFirstDeployServer(t, map[string]func(http.ResponseWriter, []byte){
		"GET /api/cli/apps": jsonReply(200, membership("shop")),
	})
	captureFirstDeployStdout(t)
	created, err := ensureDeployApp(context.Background(), newTestSession(srv.ts.URL), apiAcct{Seg: "s1", Exact: true}, "shop", "")
	if err != nil || created || len(srv.wrote()) != 0 {
		t.Fatalf("created=%v err=%v writes=%v", created, err, srv.wrote())
	}
}

func TestEnsureDeployAppMembershipCasesDoNotCreate(t *testing.T) {
	cases := map[string]map[string]func(http.ResponseWriter, []byte){
		"unsupported console": {},
		"not a member":        {"GET /api/cli/apps": jsonReply(200, membership("shop"))},
	}
	for name, h := range cases {
		t.Run(name, func(t *testing.T) {
			srv := newFirstDeployServer(t, h)
			captureFirstDeployStdout(t)
			acct := acmeAcct
			if name == "not a member" {
				acct = apiAcct{Seg: "someone-else"}
			}
			created, err := ensureDeployApp(context.Background(), newTestSession(srv.ts.URL), acct, "fresh", "")
			if err != nil || created {
				t.Fatalf("created=%v err=%v, want false nil", created, err)
			}
			if w := srv.wrote(); len(w) != 0 {
				t.Fatalf("writes = %v", w)
			}
			if srv.called("GET /api/cli/apps/acme/list") || srv.called("GET /api/cli/apps/someone-else/list") {
				t.Fatal("no membership means no further lookups")
			}
		})
	}
}

func TestEnsureDeployAppMembershipErrorDoesNotCreate(t *testing.T) {
	srv := newFirstDeployServer(t, map[string]func(http.ResponseWriter, []byte){
		"GET /api/cli/apps": jsonReply(500, map[string]string{"error": "boom"}),
	})
	captureFirstDeployStdout(t)
	created, err := ensureDeployApp(context.Background(), newTestSession(srv.ts.URL), acmeAcct, "shop", "")
	if err == nil || created {
		t.Fatalf("created=%v err=%v, want an error", created, err)
	}
	if w := srv.wrote(); len(w) != 0 {
		t.Fatalf("writes = %v", w)
	}
}

func TestEnsureDeployAppTrashedAppIsRefusedNotRecreated(t *testing.T) {
	srv := newFirstDeployServer(t, map[string]func(http.ResponseWriter, []byte){
		"GET /api/cli/apps": jsonReply(200, membership()),
		"GET /api/cli/apps/acme/list": jsonReply(200, []map[string]any{
			{"app": "shop", "deleted_at": "2026-10-01T00:00:00Z", "purge_after": "2026-11-01T00:00:00Z"},
		}),
	})
	captureFirstDeployStdout(t)
	created, err := ensureDeployApp(context.Background(), newTestSession(srv.ts.URL), acmeAcct, "shop", "")
	if !errors.Is(err, errDeployAppExists) || created {
		t.Fatalf("created=%v err=%v, want errDeployAppExists", created, err)
	}
	if w := srv.wrote(); len(w) != 0 {
		t.Fatalf("writes = %v, a trashed app must be neither recreated nor restored", w)
	}
}

func TestEnsureDeployAppListFailureStopsBeforeCreate(t *testing.T) {
	for name, reply := range map[string]func(http.ResponseWriter, []byte){
		"500":       jsonReply(500, map[string]string{"error": "boom"}),
		"404":       jsonReply(404, map[string]string{"error": "gone"}),
		"bad json":  func(w http.ResponseWriter, _ []byte) { io.WriteString(w, "not json") },
		"forbidden": jsonReply(403, map[string]string{"error": "no"}),
	} {
		t.Run(name, func(t *testing.T) {
			srv := newFirstDeployServer(t, map[string]func(http.ResponseWriter, []byte){
				"GET /api/cli/apps":           jsonReply(200, membership()),
				"GET /api/cli/apps/acme/list": reply,
			})
			captureFirstDeployStdout(t)
			created, err := ensureDeployApp(context.Background(), newTestSession(srv.ts.URL), acmeAcct, "shop", "")
			if !errors.Is(err, errDeployAppListFailed) || created {
				t.Fatalf("created=%v err=%v, want errDeployAppListFailed", created, err)
			}
			if errors.Unwrap(err) == nil {
				t.Fatal("the underlying failure must stay reachable")
			}
			if w := srv.wrote(); len(w) != 0 {
				t.Fatalf("writes = %v", w)
			}
		})
	}
}

func TestEnsureDeployAppCreateRefusalIsPreserved(t *testing.T) {
	srv := newFirstDeployServer(t, map[string]func(http.ResponseWriter, []byte){
		"GET /api/cli/apps":           jsonReply(200, membership()),
		"GET /api/cli/apps/acme/list": jsonReply(200, []map[string]any{}),
		"POST /api/cli/apps/acme/new": jsonReply(403, map[string]string{"error": "plan limit reached"}),
	})
	captureFirstDeployStdout(t)
	created, err := ensureDeployApp(context.Background(), newTestSession(srv.ts.URL), acmeAcct, "shop", "")
	if err == nil || created || !strings.Contains(err.Error(), "plan limit reached") {
		t.Fatalf("created=%v err=%v, want the server's refusal", created, err)
	}
}

func instanceHandlers(domain string, createStatus int) map[string]func(http.ResponseWriter, []byte) {
	return map[string]func(http.ResponseWriter, []byte){
		"PUT /api/cli/apps/acme/shop/instances-manifest": jsonReply(200, map[string]any{"app": "shop", "domain": domain, "channel": "stable"}),
		"POST /api/cli/apps/acme/shop/instances": func(w http.ResponseWriter, body []byte) {
			var in struct{ Host, Channel string }
			json.Unmarshal(body, &in)
			if createStatus != http.StatusCreated {
				jsonReply(createStatus, map[string]string{"error": "host not allowed"})(w, body)
				return
			}
			jsonReply(201, map[string]any{"host": in.Host, "channel": in.Channel, "kind": "instance"})(w, body)
		},
	}
}

func TestCreateDeployInstanceDefaultHostAndWireShape(t *testing.T) {
	srv := newFirstDeployServer(t, instanceHandlers("acme.example.test", http.StatusCreated))
	captureFirstDeployStdout(t)
	rec, err := createDeployInstance(context.Background(), newTestSession(srv.ts.URL), acmeAcct, "shop", "canary", "", "first deploy")
	if err != nil {
		t.Fatal(err)
	}
	if rec.Host != "shop.acme.example.test" || rec.Channel != "canary" {
		t.Fatalf("rec = %+v", rec)
	}
	// Enable carries no options at all: an existing manifest is preserved.
	if got := strings.TrimSpace(string(srv.bodies["PUT /api/cli/apps/acme/shop/instances-manifest"])); got != "{}" {
		t.Fatalf("instances-manifest body = %s, want {}", got)
	}
	var in map[string]any
	json.Unmarshal(srv.bodies["POST /api/cli/apps/acme/shop/instances"], &in)
	if in["host"] != "shop.acme.example.test" || in["channel"] != "canary" || in["kind"] != "instance" || in["message"] != "first deploy" {
		t.Fatalf("create body = %v", in)
	}
	for _, k := range []string{"region", "environment", "addrs", "probe", "scope"} {
		if _, ok := in[k]; ok {
			t.Fatalf("create body carries %q: %v", k, in)
		}
	}
}

func TestCreateDeployInstanceExplicitHostGoesToTheDoor(t *testing.T) {
	srv := newFirstDeployServer(t, instanceHandlers("acme.example.test", http.StatusCreated))
	captureFirstDeployStdout(t)
	rec, err := createDeployInstance(context.Background(), newTestSession(srv.ts.URL), acmeAcct, "shop", "stable", "www.custom.test", "")
	if err != nil || rec.Host != "www.custom.test" {
		t.Fatalf("rec=%+v err=%v: the door, not the helper, validates an explicit host", rec, err)
	}
}

func TestCreateDeployInstanceEmptyChannelMutatesNothing(t *testing.T) {
	srv := newFirstDeployServer(t, instanceHandlers("acme.example.test", http.StatusCreated))
	captureFirstDeployStdout(t)
	_, err := createDeployInstance(context.Background(), newTestSession(srv.ts.URL), acmeAcct, "shop", "", "", "")
	if !errors.Is(err, errDeployChannelRequired) {
		t.Fatalf("err = %v", err)
	}
	if len(srv.calls) != 0 {
		t.Fatalf("calls = %v, want none", srv.calls)
	}
}

func TestCreateDeployInstanceMissingDomainStopsBeforeCreate(t *testing.T) {
	srv := newFirstDeployServer(t, instanceHandlers("", http.StatusCreated))
	captureFirstDeployStdout(t)
	_, err := createDeployInstance(context.Background(), newTestSession(srv.ts.URL), acmeAcct, "shop", "stable", "", "")
	if !errors.Is(err, errDeployDomainMissing) {
		t.Fatalf("err = %v", err)
	}
	if srv.called("POST /api/cli/apps/acme/shop/instances") {
		t.Fatal("no domain, no default host, no create")
	}
}

func TestCreateDeployInstanceServerErrorsPreserved(t *testing.T) {
	t.Run("create refused", func(t *testing.T) {
		srv := newFirstDeployServer(t, instanceHandlers("acme.example.test", http.StatusUnprocessableEntity))
		captureFirstDeployStdout(t)
		_, err := createDeployInstance(context.Background(), newTestSession(srv.ts.URL), acmeAcct, "shop", "stable", "bad.host", "")
		if err == nil || !strings.Contains(err.Error(), "host not allowed") {
			t.Fatalf("err = %v, want the server's refusal", err)
		}
	})
	t.Run("enable refused", func(t *testing.T) {
		h := instanceHandlers("acme.example.test", http.StatusCreated)
		h["PUT /api/cli/apps/acme/shop/instances-manifest"] = jsonReply(409, map[string]string{"error": "not now"})
		srv := newFirstDeployServer(t, h)
		captureFirstDeployStdout(t)
		_, err := createDeployInstance(context.Background(), newTestSession(srv.ts.URL), acmeAcct, "shop", "stable", "", "")
		if err == nil || !strings.Contains(err.Error(), "not now") {
			t.Fatalf("err = %v", err)
		}
		if srv.called("POST /api/cli/apps/acme/shop/instances") {
			t.Fatal("a refused enable must stop the create")
		}
	})
}

func TestParseDeployEnv(t *testing.T) {
	if got, err := parseDeployEnv(nil); got != nil || err != nil {
		t.Fatalf("nil list = %v, %v", got, err)
	}
	if got, err := parseDeployEnv([]string{}); got != nil || err != nil {
		t.Fatalf("empty list = %v, %v", got, err)
	}
	got, err := parseDeployEnv([]string{"A=1", "B=x=y", "A=2", "C="})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]appconfig.Var{
		"A": {Kind: "env", Value: "2"},
		"B": {Kind: "env", Value: "x=y"},
		"C": {Kind: "env", Value: ""},
	}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for k, v := range want {
		if !got[k].Equal(v) {
			t.Fatalf("%s = %+v, want %+v", k, got[k], v)
		}
	}
}

func TestParseDeployEnvErrorsNeverEchoValues(t *testing.T) {
	const secret = "s3cr3t-token-value"
	for name, args := range map[string][]string{
		"no equals":    {"A=1", "justasecret" + secret},
		"empty key":    {"=" + secret},
		"bad name":     {"1BAD=" + secret},
		"dash name":    {"BAD-NAME=" + secret},
		"quote":        {"A=" + secret + `"`},
		"backslash":    {"A=" + secret + `\`},
		"newline":      {"A=" + secret + "\nB=2"},
		"nul":          {"A=" + secret + "\x00"},
		"single quote": {"A=" + secret + "'"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := parseDeployEnv(args)
			if err == nil || got != nil {
				t.Fatalf("got %v, %v, want a refusal", got, err)
			}
			if strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "BAD") {
				t.Fatalf("error echoes the argument: %q", err)
			}
		})
	}
}

func TestDeployEnvBundle(t *testing.T) {
	rec := func(host, env string) apiInstanceRecord { return apiInstanceRecord{Host: host, Environment: env} }
	t.Run("first deploy is the default bundle", func(t *testing.T) {
		if got, err := deployEnvBundle(nil, nil); got != "" || err != nil {
			t.Fatalf("got %q, %v", got, err)
		}
	})
	t.Run("default bundle is supported", func(t *testing.T) {
		got, err := deployEnvBundle([]apiInstanceRecord{rec("a.test", ""), rec("b.test", "")}, []string{"a.test", "b.test"})
		if got != "" || err != nil {
			t.Fatalf("got %q, %v", got, err)
		}
	})
	t.Run("scoped named bundle", func(t *testing.T) {
		recs := []apiInstanceRecord{rec("a.test", "staging"), rec("b.test", "staging"), rec("c.test", "prod")}
		got, err := deployEnvBundle(recs, []string{"A.test", "b.test"})
		if got != "staging" || err != nil {
			t.Fatalf("got %q, %v, want staging (unwatched hosts are ignored)", got, err)
		}
	})
	t.Run("mixed bundles refused", func(t *testing.T) {
		recs := []apiInstanceRecord{rec("a.test", "staging"), rec("b.test", "")}
		if got, err := deployEnvBundle(recs, []string{"a.test", "b.test"}); !errors.Is(err, errDeployEnvMixed) || got != "" {
			t.Fatalf("got %q, %v", got, err)
		}
		recs = []apiInstanceRecord{rec("a.test", "staging"), rec("b.test", "prod")}
		if _, err := deployEnvBundle(recs, []string{"a.test", "b.test"}); !errors.Is(err, errDeployEnvMixed) {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("missing host refused", func(t *testing.T) {
		recs := []apiInstanceRecord{rec("a.test", "staging")}
		if _, err := deployEnvBundle(recs, []string{"a.test", "gone.test"}); !errors.Is(err, errDeployEnvHostMissing) {
			t.Fatalf("err = %v", err)
		}
		if _, err := deployEnvBundle(nil, []string{"a.test"}); !errors.Is(err, errDeployEnvHostMissing) {
			t.Fatalf("watched host with no records: err = %v", err)
		}
	})
	t.Run("records but no watched hosts refused", func(t *testing.T) {
		if _, err := deployEnvBundle([]apiInstanceRecord{rec("a.test", "staging")}, nil); !errors.Is(err, errDeployEnvNoWatchedHost) {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestEnsureDeployAppPlainSqidAndAmbiguousAccount(t *testing.T) {
	for _, ambiguous := range []bool{false, true} {
		entries := []map[string]any{{"name": "acme", "sqid": "s1", "apps": []string{}}}
		if ambiguous {
			entries = append(entries, map[string]any{"name": "s1", "sqid": "s2", "apps": []string{}})
		}
		srv := newFirstDeployServer(t, map[string]func(http.ResponseWriter, []byte){
			"GET /api/cli/apps":         jsonReply(200, map[string]any{"accounts": entries}),
			"GET /api/cli/apps/s1/list": jsonReply(200, []any{}),
			"POST /api/cli/apps/s1/new": jsonReply(200, map[string]string{"app": "shop", "account": "s1"}),
		})
		captureFirstDeployStdout(t)
		created, err := ensureDeployApp(context.Background(), newTestSession(srv.ts.URL), apiAcct{Seg: "s1"}, "shop", "")
		if err != nil || created == ambiguous {
			t.Fatalf("ambiguous=%v created=%v err=%v", ambiguous, created, err)
		}
		if ambiguous && len(srv.wrote()) != 0 {
			t.Fatal("ambiguous account was mutated")
		}
	}
}
