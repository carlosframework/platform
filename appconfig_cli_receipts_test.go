// The CLI side of config versions, digests and receipts (#522 plan 1, spec
// §4.9): what env/secrets list, set and unset print, and the effective and
// digest verbs.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/release"
)

// listConsole is a logged-in console whose config GET answers body, and
// whose PUT answers put; it returns nothing because the verbs print.
func listConsole(t *testing.T, body map[string]any, put string) {
	t.Helper()
	useTempCredentials(t)
	clearDeploymentEnv(t)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			io.WriteString(w, put)
			return
		}
		json.NewEncoder(w).Encode(body)
	}))
	t.Cleanup(ts.Close)
	loginTo(t, ts.URL, "vicky@keymail.dev")
}

var listBody = map[string]any{
	"bundle":       "default",
	"version":      "cv1:aaaa",
	"environments": []string{},
	"vars": []map[string]any{
		{"key": "LOG_LEVEL", "kind": "env", "value": "info", "digest": "vd1:1111"},
		{"key": "BANK_KEY", "kind": "secret", "digest": "vd1:2222"},
	},
}

func TestEnvListPrintsVersion(t *testing.T) {
	listConsole(t, listBody, "")
	out := runCapturingRealStdout(t, func() {
		runEnvList([]string{"-app", "titogo", "-account", apiTestAccount})
	})
	if !strings.Contains(out, "titogo (default, version cv1:aaaa):") {
		t.Fatalf("stdout = %q, want the version in the header line", out)
	}
	if strings.Contains(out, "vd1:1111") {
		t.Fatalf("stdout = %q, digests shown without --digests", out)
	}
}

// An older console sends no version: the header is today's, not one with an
// empty version in it.
func TestEnvListOlderConsoleHeader(t *testing.T) {
	old := map[string]any{"bundle": "default", "environments": []string{}, "vars": []any{}}
	listConsole(t, old, "")
	out := runCapturingRealStdout(t, func() {
		runEnvList([]string{"-app", "titogo", "-account", apiTestAccount})
	})
	if !strings.Contains(out, "titogo (default):") || strings.Contains(out, "version") {
		t.Fatalf("stdout = %q, want the old header", out)
	}
}

func TestEnvListDigestsColumn(t *testing.T) {
	listConsole(t, listBody, "")
	out := runCapturingRealStdout(t, func() {
		runEnvList([]string{"-app", "titogo", "-account", apiTestAccount, "--digests"})
	})
	if !strings.Contains(out, "DIGEST") || !strings.Contains(out, "vd1:1111") {
		t.Fatalf("stdout = %q, want a digest column", out)
	}
	if strings.Contains(out, "vd1:2222") || strings.Contains(out, "BANK_KEY") {
		t.Fatalf("stdout = %q, env list shows a secret", out)
	}
	out = runCapturingRealStdout(t, func() {
		runSecretsList([]string{"-app", "titogo", "-account", apiTestAccount, "--digests"})
	})
	if !strings.Contains(out, "version cv1:aaaa") || !strings.Contains(out, "BANK_KEY") || !strings.Contains(out, "vd1:2222") || strings.Contains(out, "LOG_LEVEL") {
		t.Fatalf("secrets list --digests = %q", out)
	}
}

// env list --json is the whole bundle under one version: plain vars with
// their values and secrets as digests alone, so one read is a baseline for
// both kinds (round 1, P2-5).
func TestEnvListJSON(t *testing.T) {
	listConsole(t, listBody, "")
	out := runCapturingRealStdout(t, func() {
		runEnvList([]string{"-app", "titogo", "-account", apiTestAccount, "--json"})
	})
	var got struct {
		App, Bundle, Version string
		Vars                 []map[string]any
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("stdout %q is not one JSON document: %v", out, err)
	}
	if got.App != "titogo" || got.Bundle != "default" || got.Version != "cv1:aaaa" || len(got.Vars) != 2 {
		t.Fatalf("json = %+v, want both vars under one version", got)
	}
	bank, logLevel := got.Vars[0], got.Vars[1]
	if bank["key"] != "BANK_KEY" || bank["kind"] != "secret" || bank["digest"] != "vd1:2222" {
		t.Fatalf("secret row = %v", bank)
	}
	for _, field := range []string{"value", "envelope"} {
		if _, has := bank[field]; has {
			t.Fatalf("the secret row carries %q: %v", field, bank)
		}
	}
	if logLevel["key"] != "LOG_LEVEL" || logLevel["value"] != "info" || logLevel["digest"] != "vd1:1111" {
		t.Fatalf("plain row = %v", logLevel)
	}
	out = runCapturingRealStdout(t, func() {
		runSecretsList([]string{"-app", "titogo", "-account", apiTestAccount, "--json"})
	})
	var sec map[string]any
	if err := json.Unmarshal([]byte(out), &sec); err != nil {
		t.Fatalf("secrets list --json %q: %v", out, err)
	}
	vars := sec["vars"].([]any)
	row := vars[0].(map[string]any)
	if sec["version"] != "cv1:aaaa" || len(vars) != 1 || row["key"] != "BANK_KEY" || row["digest"] != "vd1:2222" {
		t.Fatalf("secrets json = %v", sec)
	}
	if _, has := row["value"]; has {
		t.Fatalf("a secret row carries a value field: %v", row)
	}
}

// Bucket mode reads the layer once and prints its version from those bytes,
// and its digests are appconfig.Digest of the stored vars.
func TestEnvListBucketModeVersion(t *testing.T) {
	useTempCredentials(t)
	clearDeploymentEnv(t)
	dir := t.TempDir()
	t.Setenv("CARLOS_DEPLOYMENT_DIR", dir)
	st := release.NewDirStore(dir)
	if err := appconfig.SetEnv(context.Background(), st, "bab", "titogo", map[string]string{"LOG_LEVEL": "info"}); err != nil {
		t.Fatal(err)
	}
	layer, err := appconfig.LoadLayer(context.Background(), st, appconfig.Key("bab", "titogo"), "titogo")
	if err != nil {
		t.Fatal(err)
	}
	out := runCapturingRealStdout(t, func() {
		runEnvList([]string{"-app", "titogo", "-account", "bab", "--digests"})
	})
	want := appconfig.Digest(appconfig.Var{Kind: "env", Value: "info"})
	if !strings.Contains(out, "version "+layer.Version) || !strings.Contains(out, want) {
		t.Fatalf("stdout = %q, want version %s and digest %s", out, layer.Version, want)
	}
	out = runCapturingRealStdout(t, func() {
		runEnvList([]string{"-app", "titogo", "-account", "bab", "-environment", "nothing-here"})
	})
	if !strings.Contains(out, "version none") {
		t.Fatalf("absent environment: stdout = %q, want version none", out)
	}

	// --json in bucket mode is the whole bundle too, the secret as its
	// digest alone.
	secret := appconfig.Var{Kind: "secret", Envelope: "sealed-canary", SealedTo: "fp"}
	if _, err := appconfig.ApplyIf(context.Background(), st, "bab", "titogo", "", "",
		map[string]appconfig.Var{"BANK_KEY": secret}, nil); err != nil {
		t.Fatal(err)
	}
	layer, err = appconfig.LoadLayer(context.Background(), st, appconfig.Key("bab", "titogo"), "titogo")
	if err != nil {
		t.Fatal(err)
	}
	out = runCapturingRealStdout(t, func() {
		runEnvList([]string{"-app", "titogo", "-account", "bab", "--json"})
	})
	if strings.Contains(out, "sealed-canary") {
		t.Fatalf("env list --json carries the envelope: %s", out)
	}
	var got bundleListing
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatal(err)
	}
	if got.Version != layer.Version || len(got.Vars) != 2 || got.Vars[0].Key != "BANK_KEY" ||
		got.Vars[0].Digest != appconfig.Digest(secret) || got.Vars[0].Value != nil {
		t.Fatalf("bucket-mode json = %+v, want both vars at %s", got, layer.Version)
	}
}

// A pair the console could not complete prints one line saying so, and no
// "changed" claim either way.
func TestPrintReceiptOthersUnavailable(t *testing.T) {
	var b strings.Builder
	printReceipt(&b, &apiConfigReceipt{Bundle: "prod", VersionBefore: "cv1:a", VersionAfter: "cv1:b", Changed: true,
		Set: []string{"S"}, Others: map[string]apiConfigVersionPair{"default": {Before: "cv1:d1", Unavailable: true}}})
	out := b.String()
	if !strings.Contains(out, receiptCopyOtherGone) || strings.Contains(out, "the default bundle changed") {
		t.Fatalf("receipt = %q, want the unavailable line alone", out)
	}
	if strings.Count(out, "default bundle") != 1 {
		t.Fatalf("receipt = %q, want one line about the default bundle", out)
	}
}

// --if-version given but empty, as with an unset shell variable, is refused
// rather than read as no precondition; absent, it is no precondition.
func TestIfVersionGivenEmptyRefused(t *testing.T) {
	for _, c := range []struct {
		args []string
		want string
		err  bool
	}{
		{nil, "", false},
		{[]string{"--if-version", "cv1:aa"}, "cv1:aa", false},
		{[]string{"--if-version", " none "}, "none", false},
		{[]string{"--if-version", ""}, "", true},
		{[]string{"--if-version=  "}, "", true},
	} {
		fs := flag.NewFlagSet("t", flag.ContinueOnError)
		v := ifVersionFlag(fs)
		if err := fs.Parse(c.args); err != nil {
			t.Fatal(err)
		}
		err := ifVersionGiven(fs, v)
		if (err != nil) != c.err || *v != c.want {
			t.Errorf("%q: err %v, version %q; want err %v, version %q", c.args, err, *v, c.err, c.want)
		}
		if err != nil && err.Error() != ifVersionCopyEmpty {
			t.Errorf("%q: err %q", c.args, err)
		}
	}
}

func TestIfVersionRefusedInBucketMode(t *testing.T) {
	if err := checkIfVersionDirect(""); err != nil {
		t.Fatalf("no --if-version refused: %v", err)
	}
	err := checkIfVersionDirect("cv1:aaaa")
	if err == nil || !strings.Contains(err.Error(), "--if-version") || strings.Contains(err.Error(), "\n") {
		t.Fatalf("err = %v, want a one-line refusal naming --if-version", err)
	}
}

const receiptChanged = `{"result":"ok","removed":0,"receipt":{"bundle":"default","version_before":"cv1:aaaa","version_after":"cv1:bbbb",
	"changed":true,"set":["A","B"],"unset":[],"unset_absent":[],"digests":{"A":"vd1:a","B":"vd1:b"}}}`

func TestEnvSetPrintsReceipt(t *testing.T) {
	listConsole(t, listBody, receiptChanged)
	out := runCapturingRealStdout(t, func() {
		runEnvSet([]string{"-app", "titogo", "-account", apiTestAccount, "--if-version", "cv1:aaaa", "A=1", "B=2"})
	})
	for _, want := range []string{"set: A, B", "version cv1:bbbb, was cv1:aaaa"} {
		if !strings.Contains(out, want) {
			t.Fatalf("stdout = %q, want %q", out, want)
		}
	}
	if strings.Contains(out, "nothing changed") {
		t.Fatalf("stdout = %q says nothing changed", out)
	}
}

func TestEnvSetUnchangedSaysSo(t *testing.T) {
	listConsole(t, listBody, `{"result":"ok","removed":0,"receipt":{"bundle":"default","version_before":"cv1:aaaa","version_after":"cv1:aaaa",
		"changed":false,"set":["LOG_LEVEL"],"unset":[],"unset_absent":[],"digests":{"LOG_LEVEL":"vd1:1111"}}}`)
	out := runCapturingRealStdout(t, func() {
		runEnvSet([]string{"-app", "titogo", "-account", apiTestAccount, "LOG_LEVEL=info"})
	})
	if !strings.Contains(out, "nothing changed") || !strings.Contains(out, "cv1:aaaa") {
		t.Fatalf("stdout = %q, want it to say nothing changed", out)
	}
}

func TestEnvUnsetPrintsReceiptNames(t *testing.T) {
	listConsole(t, listBody, `{"result":"ok","removed":1,"receipt":{"bundle":"prod","version_before":"cv1:aaaa","version_after":"cv1:bbbb",
		"changed":true,"set":[],"unset":["OLD"],"unset_absent":["NEVER"],"digests":{},
		"others":{"default":{"before":"cv1:d1","after":"cv1:d2"}}}}`)
	out := runCapturingRealStdout(t, func() {
		runEnvUnset([]string{"-app", "titogo", "-account", apiTestAccount, "-environment", "prod", "OLD", "NEVER"})
	})
	for _, want := range []string{"removed: OLD", "not there: NEVER", "the default bundle changed while this was written"} {
		if !strings.Contains(out, want) {
			t.Fatalf("stdout = %q, want %q", out, want)
		}
	}
}

const effectiveBody = `{"host":"shop.example.com","environment":"prod","owned":false,
	"layers":{"default":{"version":"cv1:dddd"},"environment":{"name":"prod","version":"cv1:eeee"},"overlay":{"version":"none"}},
	"vars":[{"key":"DATABASE_URL","kind":"secret","digest":"vd1:s","from":"environment","shadows":["default"]},
	        {"key":"LOG_LEVEL","kind":"env","digest":"vd1:l","from":"default","value":"info","shadows":[]}]}`

func effectiveConsole(t *testing.T) *string {
	t.Helper()
	useTempCredentials(t)
	clearDeploymentEnv(t)
	var gotURI string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotURI = r.URL.RequestURI()
		io.WriteString(w, effectiveBody)
	}))
	t.Cleanup(ts.Close)
	loginTo(t, ts.URL, "vicky@keymail.dev")
	return &gotURI
}

func TestEnvEffectiveTable(t *testing.T) {
	uri := effectiveConsole(t)
	out := runCapturingRealStdout(t, func() {
		runEnvEffective([]string{"-app", "titogo", "-account", apiTestAccount, "--host", "shop.example.com"})
	})
	if *uri != "/api/cli/apps/"+apiTestAccount+"/titogo/config/effective?host=shop.example.com" {
		t.Fatalf("uri = %q", *uri)
	}
	for _, want := range []string{"shop.example.com (prod):", "cv1:dddd", "cv1:eeee", "none", "FROM", "HIDES"} {
		if !strings.Contains(out, want) {
			t.Fatalf("stdout = %q, want %q", out, want)
		}
	}
	var dbLine, logLine string
	for _, l := range strings.Split(out, "\n") {
		switch {
		case strings.HasPrefix(l, "DATABASE_URL"):
			dbLine = l
		case strings.HasPrefix(l, "LOG_LEVEL"):
			logLine = l
		}
	}
	if !strings.Contains(dbLine, "environment") || !strings.Contains(dbLine, "default") || !strings.Contains(logLine, "info") {
		t.Fatalf("rows = %q / %q", dbLine, logLine)
	}
}

func TestEnvEffectiveJSON(t *testing.T) {
	effectiveConsole(t)
	out := runCapturingRealStdout(t, func() {
		runEnvEffective([]string{"-app", "titogo", "-account", apiTestAccount, "--host", "shop.example.com", "--json"})
	})
	var got, want any
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("stdout %q: %v", out, err)
	}
	if err := json.Unmarshal([]byte(effectiveBody), &want); err != nil {
		t.Fatal(err)
	}
	g, _ := json.Marshal(got)
	w, _ := json.Marshal(want)
	if string(g) != string(w) {
		t.Fatalf("--json = %s\nwant the console's answer %s", g, w)
	}
}

func TestEnvDigestMatchesAppconfig(t *testing.T) {
	out := runCapturingRealStdout(t, func() {
		runEnvDigest([]string{"--kind", "env", "--value", "info"})
	})
	if want := appconfig.Digest(appconfig.Var{Kind: "env", Value: "info"}) + "\n"; out != want {
		t.Fatalf("stdout = %q, want %q", out, want)
	}
}

// A secret's digest is over the envelope and the fingerprint it was sealed
// to, so --sealed-to is what makes it match what secrets set stored.
func TestEnvDigestSecretMatchesStored(t *testing.T) {
	_, pubB64, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	pub, err := appconfig.ParsePublicKey(pubB64, "test")
	if err != nil {
		t.Fatal(err)
	}
	stored, err := appconfig.NewSealer(pub, appconfig.Binding{Account: "bab", App: "titogo"}, false).
		Seal(appconfig.Binding{Account: "bab", App: "titogo"}, []byte("hunter2"))
	if err != nil {
		t.Fatal(err)
	}
	path := t.TempDir() + "/envelope"
	if err := os.WriteFile(path, []byte("\n"+stored.Envelope+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := envDigest(digestInput{kind: "secret", envelopeFile: path, sealedTo: stored.SealedTo})
	if err != nil {
		t.Fatal(err)
	}
	if got != appconfig.Digest(stored) {
		t.Fatalf("digest = %s, want the stored var's %s", got, appconfig.Digest(stored))
	}
}

func TestEnvDigestRefusals(t *testing.T) {
	path := t.TempDir() + "/empty"
	if err := os.WriteFile(path, []byte("  \n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, in := range []digestInput{
		{},
		{kind: "plain", value: "x", valueSet: true},
		{kind: "env"},
		{kind: "env", value: "x", valueSet: true, envelopeFile: path},
		{kind: "env", value: "x", valueSet: true, sealedTo: "fp"},
		{kind: "secret"},
		{kind: "secret", envelopeFile: path, value: "x", valueSet: true},
		{kind: "secret", envelopeFile: path},
		{kind: "secret", envelopeFile: path + "-missing"},
	} {
		if d, err := envDigest(in); err == nil {
			t.Errorf("envDigest(%+v) = %s, want a refusal", in, d)
		}
	}
	// An empty plain value is a value.
	if d, err := envDigest(digestInput{kind: "env", valueSet: true}); err != nil || d != appconfig.Digest(appconfig.Var{Kind: "env"}) {
		t.Fatalf("empty value: %s, %v", d, err)
	}
}
