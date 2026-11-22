package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// recordingConsole answers every request with answer and records the last
// request's method, URI and body.
type recordingConsole struct {
	method, uri, body string
}

func (c *recordingConsole) server(t *testing.T, answer any) *httptest.Server {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.method, c.uri = r.Method, r.URL.RequestURI()
		b := new(bytes.Buffer)
		b.ReadFrom(r.Body)
		c.body = strings.TrimSpace(b.String())
		json.NewEncoder(w).Encode(answer)
	}))
	t.Cleanup(ts.Close)
	return ts
}

func TestStoreVersioningWireShapes(t *testing.T) {
	ctx := context.Background()
	var c recordingConsole
	ts := c.server(t, map[string]any{"environment": "acme", "versioning": "on", "keep_days": 45, "bucket": "in_place"})
	sess := newTestSession(ts.URL)
	acct := apiAcct{Seg: "bab"}

	res, err := sess.storeVersioningSet(ctx, acct, "jam", "acme", true, 45)
	if err != nil || res.Versioning != "on" || res.KeepDays != 45 {
		t.Fatalf("set: %+v, %v", res, err)
	}
	if c.method != http.MethodPost || c.uri != "/api/cli/apps/bab/jam/store/versioning?environment=acme" || c.body != `{"enabled":true,"keep_days":45}` {
		t.Fatalf("set sent %s %s %s", c.method, c.uri, c.body)
	}
	if _, err := sess.storeVersioningStatus(ctx, acct, "jam", ""); err != nil || c.method != http.MethodGet {
		t.Fatalf("status: %s, %v", c.method, err)
	}
	if _, err := sess.storeVersions(ctx, acct, "jam", "acme", "dir/a b+c", ""); err != nil {
		t.Fatal(err)
	}
	if c.method != http.MethodGet || c.uri != "/api/cli/apps/bab/jam/store/versions?environment=acme&key=dir%2Fa+b%2Bc" {
		t.Fatalf("versions sent %s %s", c.method, c.uri)
	}
	if _, err := sess.storeVersions(ctx, acct, "jam", "", "k", "v+2"); err != nil {
		t.Fatal(err)
	}
	if c.uri != "/api/cli/apps/bab/jam/store/versions?after=v%2B2&key=k" {
		t.Fatalf("versions after sent %s", c.uri)
	}
	if _, err := sess.storeRestore(ctx, acct, "jam", "", "k", "v1"); err != nil {
		t.Fatal(err)
	}
	if c.method != http.MethodPost || c.uri != "/api/cli/apps/bab/jam/store/restore" || c.body != `{"key":"k","version_id":"v1"}` {
		t.Fatalf("restore sent %s %s %s", c.method, c.uri, c.body)
	}
}

// A versioned create sends the versioning object, with keep_days only when
// one was chosen; a plain create still sends the bare body it always did.
func TestStoreCreateVersionedWireShape(t *testing.T) {
	var c recordingConsole
	ts := c.server(t, map[string]any{"app": "jam", "backend": "", "env_names": []string{}, "missing_vars": []string{},
		"versioning": map[string]any{"enabled": true, "keep_days": 30}})
	sess := newTestSession(ts.URL)
	for _, tc := range []struct {
		versioned bool
		keep      int
		want      string
	}{{false, 0, `{}`}, {true, 0, `{"versioning":{}}`}, {true, 90, `{"versioning":{"keep_days":90}}`}} {
		if err := storeCreateAndProvisionVersioned(context.Background(), sess, apiAcct{Seg: "bab"}, "jam", "", "", tc.versioned, tc.keep, new(bytes.Buffer)); err != nil {
			t.Fatal(err)
		}
		if c.body != tc.want {
			t.Fatalf("%+v sent %s, want %s", tc, c.body, tc.want)
		}
	}
}

// A retention out of range is refused before any request, never turned
// into an unversioned create (Astra round 1 P2).
func TestStoreCreateRefusesBadKeepDaysLocally(t *testing.T) {
	var c recordingConsole
	ts := c.server(t, map[string]any{"app": "jam"})
	for _, days := range []int{-1, 7, 366} {
		err := storeCreateAndProvisionVersioned(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "jam", "", "", true, days, new(bytes.Buffer))
		if err == nil || !strings.Contains(err.Error(), "--keep-days must be from 30 to 365") || c.method != "" {
			t.Fatalf("keep %d: err %v, sent %q", days, err, c.method)
		}
	}
}

// A console older than store versioning ignores the field and answers a
// plain store: the CLI refuses and provisions nothing (Astra round 1 P1).
func TestStoreCreateVersionedRefusesAnOlderConsole(t *testing.T) {
	var paths []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		json.NewEncoder(w).Encode(map[string]any{"app": "jam", "backend": "aws", "self_serve": true,
			"declared":    map[string]any{"env_prefix": "CARLOS_STORE", "at": "2026-11-22T10:00:00Z", "by": "a@b"},
			"entitlement": map[string]any{"decision": map[string]any{"approved": true, "at": "2026-11-22T10:00:00Z"}},
			"env_names":   []string{}, "missing_vars": []string{}})
	}))
	t.Cleanup(ts.Close)
	err := storeCreateAndProvisionVersioned(context.Background(), newTestSession(ts.URL), apiAcct{Seg: "bab"}, "jam", "", "", true, 0, new(bytes.Buffer))
	if err == nil || !strings.Contains(err.Error(), "older than store versioning") {
		t.Fatalf("err = %v", err)
	}
	for _, p := range paths {
		if strings.HasSuffix(p, "/provision") {
			t.Fatal("provisioned an unversioned store behind an older console")
		}
	}
}

// The same for instances enable: asked for and not echoed is a refusal.
func TestInstancesEnableRefusesAnOlderConsole(t *testing.T) {
	yes, no := true, false
	if err := storeVersioningEchoed(&yes, apiInstanceManifest{}); err == nil || !strings.Contains(err.Error(), "older than store versioning") {
		t.Fatalf("not echoed = %v", err)
	}
	for _, tc := range []struct {
		asked *bool
		m     apiInstanceManifest
	}{{nil, apiInstanceManifest{}}, {&no, apiInstanceManifest{}}, {&yes, apiInstanceManifest{StoreVersioning: true}}} {
		if err := storeVersioningEchoed(tc.asked, tc.m); err != nil {
			t.Fatalf("%+v = %v", tc, err)
		}
	}
}

func TestInstancesEnableSendsStoreVersioning(t *testing.T) {
	var c recordingConsole
	ts := c.server(t, map[string]any{"app": "jam", "domain": "bab.example.com", "private_storage": true, "store_versioning": true})
	yes := true
	m, err := newTestSession(ts.URL).instancesEnable(context.Background(), apiAcct{Seg: "bab"}, "jam", nil, nil, &yes, &yes)
	if err != nil || !m.StoreVersioning {
		t.Fatalf("enable: %+v, %v", m, err)
	}
	if c.body != `{"private_storage":true,"store_versioning":true}` {
		t.Fatalf("body = %s", c.body)
	}
	if _, err := newTestSession(ts.URL).instancesEnable(context.Background(), apiAcct{Seg: "bab"}, "jam", nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if c.body != `{}` {
		t.Fatalf("an enable that names nothing sent %s", c.body)
	}
}

func TestPrintStoreVersioning(t *testing.T) {
	for _, tc := range []struct {
		res  apiVersioningReply
		want []string
	}{
		{apiVersioningReply{Versioning: "on", KeepDays: 30, Bucket: "in_place"}, []string{"versioning  on", "keep        old versions for 30 days", "bucket      in place"}},
		{apiVersioningReply{Versioning: "on", KeepDays: 30, Bucket: "pending"}, []string{"bucket      set when the store is provisioned"}},
		{apiVersioningReply{Versioning: "on", KeepDays: 30, Bucket: "not_applied"}, []string{"not set yet. Run the same command again"}},
		{apiVersioningReply{Versioning: "on", KeepDays: 30, Bucket: "rule_changed"}, []string{"a lifecycle rule this platform didn't write"}},
		{apiVersioningReply{Versioning: "never"}, []string{"versioning  never turned on"}},
	} {
		var b bytes.Buffer
		printStoreVersioning(&b, tc.res)
		for _, w := range tc.want {
			if !strings.Contains(b.String(), w) {
				t.Errorf("%+v printed\n%s\nwant %q", tc.res, b.String(), w)
			}
		}
	}
	var b bytes.Buffer
	printStoreVersioning(&b, apiVersioningReply{Versioning: "never"})
	if strings.Contains(b.String(), "bucket") {
		t.Fatalf("a store never versioned printed a bucket line:\n%s", b.String())
	}
}

func TestPrintStoreVersioningLine(t *testing.T) {
	var b bytes.Buffer
	printStoreVersioningLine(&b, nil)
	if b.Len() != 0 {
		t.Fatalf("never versioned printed %q", b.String())
	}
	printStoreVersioningLine(&b, &apiStoreVersioningBlock{Enabled: true, KeepDays: 30})
	printStoreVersioningLine(&b, &apiStoreVersioningBlock{Enabled: false, KeepDays: 30})
	if want := "  versioning: on, old versions kept 30 days\n"; b.String() != want {
		t.Fatalf("printed %q, want %q", b.String(), want)
	}
}

func TestPrintStoreVersions(t *testing.T) {
	at := time.Date(2026, 11, 22, 10, 4, 0, 0, time.UTC)
	var b bytes.Buffer
	printStoreVersions(&b, apiVersionsReply{Key: "k", Versions: []apiObjectVersion{
		{VersionID: "m2", Current: true, DeleteMarker: true, Modified: at},
		{VersionID: "v1", Size: 4 << 20, Modified: at.Add(-time.Hour)},
	}})
	lines := strings.Split(strings.TrimSpace(b.String()), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "VERSION") {
		t.Fatalf("table:\n%s", b.String())
	}
	if f := strings.Fields(lines[1]); f[0] != "m2" || f[len(f)-2] != "-" || f[len(f)-1] != "deleted" {
		t.Fatalf("marker row = %q", lines[1])
	}
	if f := strings.Fields(lines[2]); f[0] != "v1" || f[len(f)-1] != "old" || !strings.Contains(lines[2], "2026-11-22 09:04 UTC") {
		t.Fatalf("version row = %q", lines[2])
	}
	b.Reset()
	printStoreVersions(&b, apiVersionsReply{Key: "k", Versions: []apiObjectVersion{{VersionID: "v1", Modified: at}}, Next: "v1"})
	if !strings.HasSuffix(b.String(), "more: run the same command with --after v1\n") {
		t.Fatalf("a page with more = %q", b.String())
	}
	b.Reset()
	printStoreVersions(&b, apiVersionsReply{Key: "k"})
	if b.String() != "no versions of k\n" {
		t.Fatalf("empty = %q", b.String())
	}
}

// The next-page cursor is pasted back into a shell, so anything a shell
// treats specially is quoted (Astra round 2 P2).
func TestShellQuote(t *testing.T) {
	for in, want := range map[string]string{
		"3HL4kqtJlcpXroDTDmJ.rmSpXd3dIbrH": "3HL4kqtJlcpXroDTDmJ.rmSpXd3dIbrH",
		"null":                             "null",
		"a b":                              "'a b'",
		"x;rm -rf ~":                       "'x;rm -rf ~'",
		"it's":                             `'it'\''s'`,
		"":                                 "''",
	} {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %s, want %s", in, got, want)
		}
	}
}

// A bad --keep-days, an explicit 0 included, is refused straight after the
// flags are parsed: no session is looked for and no console is contacted
// (Astra round 2 P2). With no login, a check that ran later would report
// the missing session instead.
func TestKeepDaysRefusedBeforeAnySession(t *testing.T) {
	bin := buildCarlos(t)
	for _, args := range [][]string{
		{"store", "versioning", "on", "--app", "jam", "--keep-days=-1"},
		{"store", "versioning", "on", "--app", "jam", "--keep-days=0"},
		{"store", "create", "--app", "jam", "--keep-days=0"},
		{"store", "create", "--app", "jam", "--versioning", "--keep-days=400"},
	} {
		cmd := exec.Command(bin, args...)
		cmd.Env = carlosTestEnv(t)
		cmd.Dir = t.TempDir()
		out, err := cmd.CombinedOutput()
		if err == nil || !strings.Contains(string(out), "--keep-days must be from 30 to 365") {
			t.Errorf("carlos %v = %v %q, want the keep-days refusal", args, err, out)
		}
	}
}
