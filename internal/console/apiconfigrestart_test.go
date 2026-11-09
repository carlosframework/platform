package console

// The config door's restart notice (discussion #16): a write that lands on
// a process carlos does not own comes back naming it, so the CLI can say so
// instead of reporting a bare success. And the empty-secret refusal from the
// same report, which this door can enforce without a key because AES-GCM is
// length-preserving.

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// restartOf pulls the `restart` object out of a config PUT's response.
// found==false means the door said nothing about it at all, which is a
// distinct answer from an empty one and is asserted as such below.
func restartOf(t *testing.T, out map[string]any) (map[string]any, bool) {
	t.Helper()
	r, ok := out["restart"].(map[string]any)
	return r, ok
}

// restartHosts lists the hostnames in a restart object, in order.
func restartHosts(t *testing.T, r map[string]any) []string {
	t.Helper()
	raw, _ := r["hosts"].([]any)
	var out []string
	for _, h := range raw {
		m, _ := h.(map[string]any)
		out = append(out, str(t, m, "host"))
	}
	return out
}

// optIn turns exec_delivery on for an app's default bundle — the opt-in that
// makes a TCP-addr route eligible for a delivered file in the first place.
func optIn(t *testing.T, fx *consoleFixture, app string) {
	t.Helper()
	if err := appconfig.SetExecDelivery(context.Background(), fx.rel, release.OpsAccount, app, appconfig.ExecDeliveryFile); err != nil {
		t.Fatalf("SetExecDelivery: %v", err)
	}
}

// TestAPIConfigPutNamesRoutesAwaitingRestart is the door's half of the
// report. routesFixture's connect.go.tito.io is exactly the shape that was
// filed: a hand-added TCP-addr relay bound to the "relay" environment, with
// no instance record anywhere and nothing that will ever bounce it.
func TestAPIConfigPutNamesRoutesAwaitingRestart(t *testing.T) {
	fx, token := routesFixture(t, "code-restart-named")
	optIn(t, fx, "titogo")

	status, out := putJSON(t, configURL(fx, "titogo"), map[string]any{
		"environment": "relay",
		"set":         map[string]any{"LOG_LEVEL": map[string]any{"kind": "env", "value": "debug"}},
	}, token)
	if status != http.StatusOK {
		t.Fatalf("PUT = %d %v", status, out)
	}
	r, ok := restartOf(t, out)
	if !ok {
		t.Fatalf("response carries no restart object: %v", out)
	}
	if r["known"] != true {
		t.Fatalf("known = %v, want true — this console has a registry and read it", r["known"])
	}
	got := restartHosts(t, r)
	if len(got) != 1 || got[0] != "connect.go.tito.io" {
		t.Fatalf("hosts = %v, want just connect.go.tito.io", got)
	}
}

// TestAPIConfigPutRestartUnknownWithoutRegistry is the field that carries
// the whole point. A console that cannot see a registry has not looked, and
// must not answer with an empty list: "nothing needs restarting" and "I
// could not tell" rendering identically IS the bug being fixed.
func TestAPIConfigPutRestartUnknownWithoutRegistry(t *testing.T) {
	fx, token := routesFixture(t, "code-restart-noreg")
	optIn(t, fx, "titogo")
	fx.srv.cfg.Registry = ""

	status, out := putJSON(t, configURL(fx, "titogo"), map[string]any{
		"environment": "relay",
		"set":         map[string]any{"LOG_LEVEL": map[string]any{"kind": "env", "value": "debug"}},
	}, token)
	if status != http.StatusOK {
		t.Fatalf("PUT = %d %v", status, out)
	}
	r, ok := restartOf(t, out)
	if !ok {
		t.Fatalf("response carries no restart object: %v", out)
	}
	if r["known"] != false {
		t.Fatalf("known = %v, want false for a console with no registry", r["known"])
	}
	if hosts := restartHosts(t, r); len(hosts) != 0 {
		t.Fatalf("hosts = %v, want none alongside known:false", hosts)
	}
}

// TestAPIConfigPutRestartSilentForUnoptedApp: the notice appears only where
// a file is actually delivered. An app that never opted into exec delivery
// has routes, and they get nothing, so there is nothing to restart over —
// and this is a genuine "none", not a "could not tell".
func TestAPIConfigPutRestartSilentForUnoptedApp(t *testing.T) {
	fx, token := routesFixture(t, "code-restart-unopted")

	status, out := putJSON(t, configURL(fx, "titogo"), map[string]any{
		"environment": "relay",
		"set":         map[string]any{"LOG_LEVEL": map[string]any{"kind": "env", "value": "debug"}},
	}, token)
	if status != http.StatusOK {
		t.Fatalf("PUT = %d %v", status, out)
	}
	r, ok := restartOf(t, out)
	if !ok {
		t.Fatalf("response carries no restart object: %v", out)
	}
	if r["known"] != true {
		t.Fatalf("known = %v, want true — the registry read fine, the answer is genuinely none", r["known"])
	}
	if hosts := restartHosts(t, r); len(hosts) != 0 {
		t.Fatalf("hosts = %v, want none for an app that never opted in", hosts)
	}
}

// TestAPIConfigPutRestartAbsentWhenNothingChanged: an unset that removed
// nothing moved no file, so the door does not speculate about restarts.
func TestAPIConfigPutRestartAbsentWhenNothingChanged(t *testing.T) {
	fx, token := routesFixture(t, "code-restart-noop")
	optIn(t, fx, "titogo")
	// The bundle has to exist: unsetting from one that does not is a 409
	// refusal, which is a different answer than "removed nothing".
	if status, out := putJSON(t, configURL(fx, "titogo"), map[string]any{
		"environment": "relay",
		"set":         map[string]any{"REAL_KEY": map[string]any{"kind": "env", "value": "v"}},
	}, token); status != http.StatusOK {
		t.Fatalf("seed PUT = %d %v", status, out)
	}

	status, out := putJSON(t, configURL(fx, "titogo"), map[string]any{
		"environment": "relay",
		"unset":       []string{"NEVER_SET"},
	}, token)
	if status != http.StatusOK {
		t.Fatalf("PUT = %d %v", status, out)
	}
	if r, ok := restartOf(t, out); ok {
		t.Fatalf("restart = %v, want the field absent when the write removed nothing", r)
	}
}

// TestAPIConfigPutRefusesEmptySecret pins the door's half of the empty-value
// refusal (the report's aside). The console holds no private key, so it
// reads emptiness the only way it can: AES-GCM is length-preserving, so an
// envelope at exactly the floor sealed nothing.
//
// The refusal must also leave the bucket untouched — a rejected write that
// still stored something would be worse than the silence it replaces.
func TestAPIConfigPutRefusesEmptySecret(t *testing.T) {
	fx, token := configFixture(t, "code-config-empty-secret")
	_, _, envelope := sealedFor(t, "")

	status, out := putJSON(t, configURL(fx, "titogo"), map[string]any{
		"set": map[string]any{"CLIENT_SECRET": map[string]any{"kind": "secret", "envelope": envelope}},
	}, token)
	if status != http.StatusBadRequest {
		t.Fatalf("PUT = %d %v, want 400", status, out)
	}
	msg := str(t, out, "error")
	for _, want := range []string{"empty value", "secrets unset", "env set"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("refusal %q does not mention %q", msg, want)
		}
	}
	if strings.Contains(msg, envelope) {
		t.Fatalf("refusal echoes the envelope back: %q", msg)
	}
	if _, found := storedManifest(t, fx, "titogo"); found {
		t.Fatal("a refused empty secret still wrote a manifest")
	}
}

// TestAPIConfigPutAcceptsOneByteSecret is the boundary from the other side:
// the shortest real secret is one byte longer than an empty one, and the
// length read must never eat it.
func TestAPIConfigPutAcceptsOneByteSecret(t *testing.T) {
	fx, token := configFixture(t, "code-config-one-byte")
	_, _, envelope := sealedFor(t, "x")

	status, out := putJSON(t, configURL(fx, "titogo"), map[string]any{
		"set": map[string]any{"CLIENT_SECRET": map[string]any{"kind": "secret", "envelope": envelope}},
	}, token)
	if status != http.StatusOK {
		t.Fatalf("PUT = %d %v, want 200 for a one-byte secret", status, out)
	}
	m, found := storedManifest(t, fx, "titogo")
	if !found {
		t.Fatal("a one-byte secret was accepted but stored nothing")
	}
	if m.Vars["CLIENT_SECRET"].Envelope != envelope {
		t.Fatal("stored envelope is not the one that was sent")
	}
}

// TestConfigPutRestartBuckets: the door's answer carries the shared
// classifier's buckets beside the legacy fields. A socket route is
// restarted by delivery (self); an opted-in addr route and a sidecar no
// report says is managed are the operator's to restart (yours). The CLI
// door classifies over local facts only (classifyConfigWriteLocal): a host
// with a provision record and no route on this box is NOT listed as unseen,
// because this door reads no records (the page's Save does, and lists it:
// TestEnvSaveOutcomeBuckets). The legacy hosts list says what it always
// said: the addr route only.
func TestConfigPutRestartBuckets(t *testing.T) {
	fx, token := configFixture(t, "code-restart-buckets")
	ctx := context.Background()
	reg, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, rt := range []registry.Route{
		{Host: "sock.shop.example.com", Kind: "instance", Status: "ready", App: "titogo", Account: "bab", Socket: "/run/carlos/sock.sock"},
		{Host: "addr.shop.example.com", Kind: "instance", Status: "ready", App: "titogo", Account: "bab", Addr: "127.0.0.1:9001"},
		{Host: "worker.shop.example.com", Kind: "sidecar", Status: "ready", App: "titogo", Account: "bab"},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	if err := provision.CreateRecord(ctx, fx.rel, provision.Record{Schema: 1, Host: "remote.shop.example.com", Slug: "remote",
		App: "titogo", Account: "bab", Channel: "stable", CreatedAt: time.Now().UTC(), CreatedBy: "paul@keymail.dev"}); err != nil {
		t.Fatal(err)
	}
	optIn(t, fx, "titogo")

	code, out := putJSON(t, configURL(fx, "titogo"), map[string]any{
		"set": map[string]any{"LOG_LEVEL": map[string]any{"kind": "env", "value": "debug"}},
	}, token)
	if code != http.StatusOK {
		t.Fatalf("PUT = %d %v", code, out)
	}
	r, ok := restartOf(t, out)
	if !ok || r["known"] != true {
		t.Fatalf("restart = %v, want a known answer", out["restart"])
	}
	bucket := func(name string) []string {
		raw, _ := r[name].([]any)
		var l []string
		for _, e := range raw {
			if s, ok := e.(string); ok {
				l = append(l, s)
				continue
			}
			m, _ := e.(map[string]any)
			l = append(l, fmt.Sprintf("%v/%v%v", m["host"], m["how"], m["why"]))
		}
		return l
	}
	for name, want := range map[string][]string{
		"self":  {"sock.shop.example.com/<nil><nil>"},
		"yours": {"addr.shop.example.com/addr<nil>", "worker.shop.example.com/sidecar<nil>"},
	} {
		if got := bucket(name); !reflect.DeepEqual(got, want) {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
	for _, name := range []string{"starting", "unseen"} {
		if _, ok := r[name]; ok {
			t.Errorf("%s = %v, want it omitted: the CLI door reads no records or reports", name, r[name])
		}
	}
	if got := restartHosts(t, r); !reflect.DeepEqual(got, []string{"addr.shop.example.com"}) {
		t.Errorf("legacy hosts = %v, want just the addr route", got)
	}
}

// TestReachFactsFromRecordsAndReports: host facts come from a box report
// joined to a record through remoteFacts. A managed entry that is not awake
// is asleep; a managed awake one is not; a host no report names has no
// fact at all (unknown), not a zero one asserted.
func TestReachFactsFromRecordsAndReports(t *testing.T) {
	fx, _ := configFixture(t, "code-reach-facts")
	ctx := context.Background()
	created := time.Now().UTC().Add(-time.Hour)
	for _, h := range []string{"asleep.shop.example.com", "awake.shop.example.com", "silent.shop.example.com"} {
		if err := provision.CreateRecord(ctx, fx.rel, provision.Record{Schema: 1, Host: h, Slug: strings.SplitN(h, ".", 2)[0],
			App: "titogo", Account: "bab", Channel: "stable", Environment: "", CreatedAt: created, CreatedBy: "paul@keymail.dev"}); err != nil {
			t.Fatal(err)
		}
	}
	box := status.CollectBox(nil, status.Probes{MachineID: "box1"}, time.Now())
	box.Metrics = &status.BoxMetrics{Rollout: &status.RolloutReport{Hosts: map[string]status.HostRollout{
		"asleep.shop.example.com": {Account: "bab", App: "titogo", Managed: true},
		"awake.shop.example.com":  {Account: "bab", App: "titogo", Managed: true, Awake: true},
	}}}
	if err := status.WriteBox(ctx, fx.rel, box); err != nil {
		t.Fatal(err)
	}

	f := fx.srv.reachFacts(ctx, "bab", "titogo")
	if !f.RecordsComplete || len(f.Records) != 3 {
		t.Fatalf("records = %+v complete=%v, want all three, complete", f.Records, f.RecordsComplete)
	}
	want := map[string]appconfig.HostFact{
		"asleep.shop.example.com": {Managed: true, Asleep: true},
		"awake.shop.example.com":  {Managed: true},
	}
	if !reflect.DeepEqual(f.Hosts, want) {
		t.Fatalf("hosts = %+v, want %+v", f.Hosts, want)
	}
}

// TestReachFactsIncompleteReportsAreUnknown (branch review P2-2): a fresh,
// qualifying managed-and-asleep report beside a box snapshot that will not
// decode is an incomplete read, so no host fact is recorded at all (the
// unreadable box could hold a newer word). The records are still listed.
func TestReachFactsIncompleteReportsAreUnknown(t *testing.T) {
	fx, _ := configFixture(t, "code-reach-partial")
	ctx := context.Background()
	created := time.Now().UTC().Add(-time.Hour)
	if err := provision.CreateRecord(ctx, fx.rel, provision.Record{Schema: 1, Host: "asleep.shop.example.com", Slug: "asleep",
		App: "titogo", Account: "bab", Channel: "stable", CreatedAt: created, CreatedBy: "paul@keymail.dev"}); err != nil {
		t.Fatal(err)
	}
	box := status.CollectBox(nil, status.Probes{MachineID: "box1"}, time.Now())
	box.Metrics = &status.BoxMetrics{Rollout: &status.RolloutReport{Hosts: map[string]status.HostRollout{
		"asleep.shop.example.com": {Account: "bab", App: "titogo", Managed: true},
	}}}
	if err := status.WriteBox(ctx, fx.rel, box); err != nil {
		t.Fatal(err)
	}
	// The qualifying report alone gives the fact: the guard below is the
	// unreadable box, nothing else.
	if f := fx.srv.reachFacts(ctx, "bab", "titogo"); !f.Hosts["asleep.shop.example.com"].Asleep {
		t.Fatalf("hosts = %+v, want the readable report's asleep fact before the broken box", f.Hosts)
	}
	if _, err := fx.rel.Put(ctx, "status/boxes/broken.json", []byte("{not json"), ""); err != nil {
		t.Fatal(err)
	}
	fx.srv.boxReports.invalidate()
	f := fx.srv.reachFacts(ctx, "bab", "titogo")
	if !f.RecordsComplete || len(f.Records) != 1 {
		t.Fatalf("records = %+v complete=%v, want the one record, complete", f.Records, f.RecordsComplete)
	}
	if len(f.Hosts) != 0 {
		t.Fatalf("hosts = %+v, want none: an incomplete read is unknown", f.Hosts)
	}
}
