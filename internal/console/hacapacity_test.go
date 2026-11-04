package console

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/boxid/boxidtest"
	"github.com/carlosframework/platform/internal/release"
)

const haTestConfig = `{"v":1,"regions":{"ie":{"aws_region":"eu-west-1","data_bucket":"test-data","data_bucket_region":"eu-west-1"},"de":{"aws_region":"eu-central-1","data_bucket":"test-de","data_bucket_region":"eu-central-1"}},"fixed_boxes":{"leo":{"region_code":"ie","instance_id":"i-0123456789abcdef0"}}}`

var haTestNow = time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)

const haTestFP = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func haConfig(t *testing.T) *haCapacityConfig {
	t.Helper()
	c, err := parseHACapacityConfig(haTestConfig, []string{"ie", "de"}, "ie")
	if err != nil {
		t.Fatal(err)
	}
	return c
}
func haPut(t *testing.T, s release.Store, key string, body []byte) {
	t.Helper()
	_, etag, _ := s.Get(context.Background(), key)
	if _, err := s.Put(context.Background(), key, body, etag); err != nil {
		t.Fatal(err)
	}
}
func haGolden(t *testing.T) []byte {
	t.Helper()
	b, e := os.ReadFile("../host/testdata/edges-p2b-golden.json")
	if e != nil {
		t.Fatal(e)
	}
	return b
}
func haEdit(t *testing.T, b []byte, edit func(map[string]any)) []byte {
	t.Helper()
	var m map[string]any
	if e := json.Unmarshal(b, &m); e != nil {
		t.Fatal(e)
	}
	edit(m)
	b, e := json.Marshal(m)
	if e != nil {
		t.Fatal(e)
	}
	return b
}
func haFixture(t *testing.T) (*haObserver, *release.DirStore, *boxidtest.Signer) {
	t.Helper()
	root := t.TempDir()
	s := release.NewDirStore(root)
	signer := boxidtest.NewSigner(t)
	haPut(t, s, "control/edges/leo.json", haGolden(t))
	haPut(t, s, "status/boxes/leo.json", []byte(`{"label":"leo","generated_at":"2026-11-04T12:00:00Z","metrics":{"instance_id":"i-0123456789abcdef0"}}`))
	rec, _ := signer.Record(t, "leo", moveTestAccount, "eu-west-1", "i-0123456789abcdef0")
	if e := boxid.Publish(context.Background(), s, rec); e != nil {
		t.Fatal(e)
	}
	o := newHAObserver(haConfig(t), newHACapacityStore(s, root), boxid.Verifier{Account: moveTestAccount, Certs: signer.Certs()}, haTestFP)
	return o, s, signer
}
func haObserve(t *testing.T, o *haObserver) *HACapacityObservation {
	t.Helper()
	return o.observe(context.Background(), haTestNow)
}
func TestHACapacityConfiguredUniverse(t *testing.T) {
	c := haConfig(t)
	root := t.TempDir()
	s := release.NewDirStore(root)
	o := newHAObserver(c, newHACapacityStore(s, root), boxid.Verifier{}, haTestFP)
	obs := haObserve(t, o)
	for _, r := range []string{"ie", "de"} {
		if v := obs.Regional(r, haTestNow); v.Count != 0 || !v.Complete {
			t.Fatalf("%s: %+v", r, v)
		}
	}
	for _, raw := range []string{"", "null", strings.Replace(haTestConfig, `"v":1`, `"v":2`, 1), strings.Replace(haTestConfig, `"v":1`, `"v":1,"v":1`, 1), strings.Replace(haTestConfig, `"aws_region":"eu-west-1"`, `"aws_region":null`, 1), strings.Replace(haTestConfig, `"v":1`, `"unknown":1,"v":1`, 1)} {
		if _, err := parseHACapacityConfig(raw, []string{"ie"}, "ie"); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}
func TestHACapacityIdentityAndScope(t *testing.T) {
	o, _, _ := haFixture(t)
	obs := haObserve(t, o)
	if v := obs.Regional("ie", haTestNow); v.Count != 1 || !v.Complete {
		t.Fatalf("golden: %+v", v)
	}
	if d := obs.Decide("ie", "hapair", haTestNow); d.Kind != HACapacityAllow {
		t.Fatalf("golden decision: %+v", d)
	}
	if d := obs.Decide("ie", "", haTestNow); d.Kind != HACapacityCompleteZero {
		t.Fatalf("shared: %+v", d)
	}
	if v := obs.Regional("de", haTestNow); !v.Complete || v.Count != 0 {
		t.Fatalf("absent region: %+v", v)
	}
}
func TestHACapacityUnknownIsNotZero(t *testing.T) {
	o, s, _ := haFixture(t)
	if e := s.Delete(context.Background(), "status/boxes/leo.json"); e != nil {
		t.Fatal(e)
	}
	obs := haObserve(t, o)
	if v := obs.Regional("ie", haTestNow); v.Complete {
		t.Fatalf("missing status: %+v", v)
	}
	if d := obs.Decide("ie", "hapair", haTestNow); d.Kind != HACapacityUnknown {
		t.Fatalf("missing status: %+v", d)
	}
	haPut(t, s, "control/edges/leo.json", haEdit(t, haGolden(t), func(m map[string]any) { m["generation"] = haTestNow.Add(-25 * time.Hour).Format(time.RFC3339) }))
	if v := haObserve(t, o).Regional("ie", haTestNow); !v.Complete || v.Count != 0 {
		t.Fatalf("self-stale: %+v", v)
	}
}
func TestHACapacityBudget(t *testing.T) {
	o, _, _ := haFixture(t)
	obs := haObserve(t, o)
	if obs.ID() == "" {
		t.Fatal("missing observation identifier")
	}
	if v := obs.Regional("ie", haTestNow.Add(120*time.Second)); v.Complete {
		t.Fatalf("expired observation: %+v", v)
	}
}

func TestHACapacityConfiguredUniverseStrict(t *testing.T) {
	cases := map[string]string{
		"case alias":        strings.Replace(haTestConfig, `"v":1`, `"V":1`, 1),
		"case duplicate":    strings.Replace(haTestConfig, `"v":1`, `"v":1,"V":1`, 1),
		"nested case alias": strings.Replace(haTestConfig, `"aws_region"`, `"AWS_REGION"`, 1),
		"fixed case alias":  strings.Replace(haTestConfig, `"instance_id"`, `"Instance_ID"`, 1),
		"unknown nested":    strings.Replace(haTestConfig, `"aws_region":"eu-west-1"`, `"extra":true,"aws_region":"eu-west-1"`, 1),
		"duplicate nested":  strings.Replace(haTestConfig, `"data_bucket":"test-data"`, `"data_bucket":"test-data","data_bucket":"test-data"`, 1),
		"empty coordinate":  strings.Replace(haTestConfig, `"data_bucket":"test-data"`, `"data_bucket":""`, 1),
		"bad bucket":        strings.Replace(haTestConfig, `"data_bucket":"test-data"`, `"data_bucket":"bad/bucket"`, 1),
		"bad aws region":    strings.Replace(haTestConfig, `"eu-west-1"`, `"../west"`, 1),
		"bad region":        strings.Replace(haTestConfig, `"ie":`, `"IE":`, 1),
		"bad reference":     strings.Replace(haTestConfig, `"leo":`, `"../leo":`, 1),
		"bad iid":           strings.Replace(haTestConfig, `i-0123456789abcdef0`, `oops`, 1),
		"missing field":     strings.Replace(haTestConfig, `"fixed_boxes":{"leo":{"region_code":"ie","instance_id":"i-0123456789abcdef0"}}`, `"fixed_boxes":{}`, 1),
		"absent fixed map":  strings.Replace(haTestConfig, `,"fixed_boxes":{"leo":{"region_code":"ie","instance_id":"i-0123456789abcdef0"}}`, ``, 1),
		"null map":          strings.Replace(haTestConfig, `"fixed_boxes":{"leo":{"region_code":"ie","instance_id":"i-0123456789abcdef0"}}`, `"fixed_boxes":null`, 1),
		"duplicate binding": strings.Replace(haTestConfig, `"fixed_boxes":{`, `"fixed_boxes":{"sophie":{"region_code":"ie","instance_id":"i-0123456789abcdef0"},`, 1),
		"trailing":          haTestConfig + ` {}`,
		"oversize":          haTestConfig + strings.Repeat(" ", haCapacityIdentityLimit),
	}
	// An empty pin map is legal: pins bind identities, not membership.
	delete(cases, "missing field")
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := parseHACapacityConfig(raw, []string{"ie"}, "ie"); err == nil {
				t.Fatal("accepted invalid config")
			}
		})
	}
	if _, err := parseHACapacityConfig(haTestConfig, []string{"missing"}, "ie"); err == nil {
		t.Fatal("missing configured region accepted")
	}
	for _, home := range []string{"", "IE", "../../ie"} {
		if _, err := parseHACapacityConfig(haTestConfig, []string{"ie"}, home); err == nil {
			t.Fatal("invalid home accepted")
		}
	}
	padded := haTestConfig + strings.Repeat(" ", haCapacityIdentityLimit-len(haTestConfig))
	if _, err := parseHACapacityConfig(padded, []string{"ie"}, "ie"); err != nil {
		t.Fatal("exact 64KiB rejected")
	}
	for _, n := range []int{200, 201} {
		var m map[string]any
		json.Unmarshal([]byte(haTestConfig), &m)
		pins := map[string]any{}
		for i := 0; i < n; i++ {
			pins[fmt.Sprintf("box-%d", i)] = map[string]any{"region_code": "ie", "instance_id": fmt.Sprintf("i-%017x", i)}
		}
		m["fixed_boxes"] = pins
		b, _ := json.Marshal(m)
		_, err := parseHACapacityConfig(string(b), []string{"ie"}, "ie")
		if (err == nil) != (n == 200) {
			t.Fatalf("%d pins: %v", n, err)
		}
	}
}
func TestHACapacityIdentityAndScopePrecedence(t *testing.T) {
	type testCase struct {
		name     string
		edit     func(map[string]any)
		kind     HACapacityDecisionKind
		count    int
		complete bool
		noStatus bool
	}
	tests := []testCase{
		{"omitted placement", func(m map[string]any) { delete(m, "placement") }, HACapacityAllow, 1, true, false},
		{"empty placement", func(m map[string]any) { m["placement"] = "" }, HACapacityAllow, 1, true, false},
		{"null placement", func(m map[string]any) { m["placement"] = nil }, HACapacityUnknown, 0, false, false},
		{"malformed placement", func(m map[string]any) { m["placement"] = 42 }, HACapacityUnknown, 0, false, false},
		{"home must stay empty", func(m map[string]any) { m["placement"] = "ie" }, HACapacityCompleteZero, 0, true, true},
		{"other placement", func(m map[string]any) { m["placement"] = "fr" }, HACapacityCompleteZero, 0, true, true},
		{"other data bucket", func(m map[string]any) { m["data_bucket"] = "other-data" }, HACapacityCompleteZero, 0, true, true},
		{"other data region", func(m map[string]any) { m["data_bucket_region"] = "us-east-1" }, HACapacityCompleteZero, 0, true, true},
		{"other fingerprint", func(m map[string]any) { m["secrets_key_fp"] = "sha256:" + strings.Repeat("b", 64) }, HACapacityCompleteZero, 0, true, true},
		{"malformed fingerprint", func(m map[string]any) { m["secrets_key_fp"] = "bad" }, HACapacityUnknown, 0, false, false},
		{"null bucket", func(m map[string]any) { m["data_bucket"] = nil }, HACapacityUnknown, 0, false, false},
		{"no HA neighbor", func(m map[string]any) { m["capabilities"] = []string{}; delete(m, "admitted"); m["placement"] = nil }, HACapacityCompleteZero, 0, true, true},
		{"no hibernation", func(m map[string]any) { m["hibernation_configured"] = false; delete(m, "admitted") }, HACapacityCompleteZero, 0, true, true},
		{"unknown version", func(m map[string]any) { m["v"] = 2 }, HACapacityUnknown, 0, false, false},
		{"old edge no status", func(m map[string]any) {
			m["generation"] = haTestNow.Add(-15*time.Minute - time.Nanosecond).Format(time.RFC3339Nano)
		}, HACapacityCompleteZero, 0, true, true},
		{"edge exact age", func(m map[string]any) { m["generation"] = haTestNow.Add(-15 * time.Minute).Format(time.RFC3339) }, HACapacityAllow, 1, true, false},
		{"edge exact skew", func(m map[string]any) { m["generation"] = haTestNow.Add(time.Minute).Format(time.RFC3339) }, HACapacityAllow, 1, true, false},
		{"edge excessive skew", func(m map[string]any) {
			m["generation"] = haTestNow.Add(time.Minute + time.Nanosecond).Format(time.RFC3339Nano)
		}, HACapacityUnknown, 0, false, false},
		{"zero edge time", func(m map[string]any) { m["generation"] = "0001-01-01T00:00:00Z" }, HACapacityUnknown, 0, false, false},
		{"missing generation", func(m map[string]any) { delete(m, "generation") }, HACapacityUnknown, 0, false, false},
		{"box mismatch", func(m map[string]any) { m["box"] = "sophie" }, HACapacityUnknown, 0, false, false},
		{"box id mismatch", func(m map[string]any) { m["box_id"] = "sophie" }, HACapacityUnknown, 0, false, false},
		{"wire AWS conflict", func(m map[string]any) { m["region"] = "us-east-1" }, HACapacityUnknown, 0, false, false},
		{"booting", func(m map[string]any) { m["box_role"] = "booting" }, HACapacityCompleteZero, 0, true, false},
		{"drain", func(m map[string]any) { m["box_role"] = "drain" }, HACapacityCompleteZero, 0, true, false},
		{"platform", func(m map[string]any) { m["box_role"] = "platform" }, HACapacityCompleteZero, 0, true, false},
		{"unknown role", func(m map[string]any) { m["box_role"] = "new-role" }, HACapacityUnknown, 0, false, false},
		{"missing role", func(m map[string]any) { delete(m, "box_role") }, HACapacityUnknown, 0, false, false},
		{"missing admitted", func(m map[string]any) { delete(m, "admitted") }, HACapacityUnknown, 0, false, false},
		{"null drained", func(m map[string]any) { m["drained"] = nil }, HACapacityUnknown, 0, false, false},
		{"bad boolean", func(m map[string]any) { m["admitted"] = "true" }, HACapacityUnknown, 0, false, false},
		{"not admitted", func(m map[string]any) { m["admitted"] = false }, HACapacityCompleteZero, 0, true, false},
		{"drained", func(m map[string]any) { m["drained"] = true }, HACapacityCompleteZero, 0, true, false},
		{"legacy draining", func(m map[string]any) { m["draining"] = true }, HACapacityCompleteZero, 0, true, false},
		{"malformed legacy draining", func(m map[string]any) { m["draining"] = nil }, HACapacityUnknown, 0, false, false},
		{"absent headroom", func(m map[string]any) { delete(m, "headroom") }, HACapacityCompleteZero, 0, true, false},
		{"absent totals", func(m map[string]any) { m["headroom"] = map[string]any{} }, HACapacityCompleteZero, 0, true, false},
		{"exact headroom", func(m map[string]any) {
			m["headroom"] = map[string]any{"mem_total_mib": 100, "mem_free_mib": 15, "disk_total_mib": 100, "disk_free_mib": 10}
		}, HACapacityAllow, 1, true, false},
		{"low memory", func(m map[string]any) { m["headroom"].(map[string]any)["mem_free_mib"] = 153 }, HACapacityCompleteZero, 0, true, false},
		{"low disk", func(m map[string]any) { m["headroom"].(map[string]any)["disk_free_mib"] = 409 }, HACapacityCompleteZero, 0, true, false},
		{"inconsistent zero total", func(m map[string]any) { m["headroom"].(map[string]any)["mem_total_mib"] = 0 }, HACapacityUnknown, 0, false, false},
		{"negative total", func(m map[string]any) { m["headroom"].(map[string]any)["mem_total_mib"] = -1 }, HACapacityUnknown, 0, false, false},
		{"free exceeds total", func(m map[string]any) { m["headroom"].(map[string]any)["mem_free_mib"] = 1025 }, HACapacityUnknown, 0, false, false},
		{"overflow", func(m map[string]any) {
			m["headroom"].(map[string]any)["mem_total_mib"] = json.Number("9223372036854775807")
		}, HACapacityUnknown, 0, false, false},
		{"fraction", func(m map[string]any) { m["headroom"].(map[string]any)["mem_free_mib"] = 0.5 }, HACapacityUnknown, 0, false, false},
		{"null headroom number", func(m map[string]any) { m["headroom"].(map[string]any)["disk_free_mib"] = nil }, HACapacityUnknown, 0, false, false},
		{"closed inbound", func(m map[string]any) { m["accepts_inbound"] = false }, HACapacityCompleteZero, 1, true, false},
		{"missing inbound", func(m map[string]any) { delete(m, "accepts_inbound") }, HACapacityUnknown, 1, true, false},
		{"empty pools", func(m map[string]any) { m["named_pools"] = []string{} }, HACapacityCompleteZero, 1, true, false},
		{"missing pools", func(m map[string]any) { delete(m, "named_pools") }, HACapacityUnknown, 1, true, false},
		{"null pools", func(m map[string]any) { m["named_pools"] = nil }, HACapacityUnknown, 1, true, false},
		{"wrong pools type", func(m map[string]any) { m["named_pools"] = "hapair" }, HACapacityUnknown, 1, true, false},
		{"invalid pool name", func(m map[string]any) { m["named_pools"] = []string{"../pool"} }, HACapacityUnknown, 1, true, false},
	}
	// Reuse the signed fixture: every subtest changes serialized evidence, then
	// calls the production store/decoder/verifier path anew.
	o, s, _ := haFixture(t)
	statusRaw, _, _ := s.Get(context.Background(), haStatusPrefix+"leo.json")
	identityRaw, _, _ := s.Get(context.Background(), boxid.Key("leo"))
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			haPut(t, s, haStatusPrefix+"leo.json", statusRaw)
			haPut(t, s, boxid.Key("leo"), identityRaw)
			if tt.noStatus {
				s.Delete(context.Background(), haStatusPrefix+"leo.json")
				s.Delete(context.Background(), boxid.Key("leo"))
			}
			haPut(t, s, edgesFilePrefix+"leo.json", haEdit(t, haGolden(t), tt.edit))
			obs := haObserve(t, o)
			v := obs.Regional("ie", haTestNow)
			d := obs.Decide("ie", "hapair", haTestNow)
			if v.Count != tt.count || v.Complete != tt.complete || d.Kind != tt.kind {
				t.Fatalf("regional=%+v decision=%+v blockers=%+v", v, d, obs.Blockers("ie", haTestNow))
			}
			if d.MissingNamedPoolsOnly != (tt.name == "missing pools" || tt.name == "null pools") {
				t.Fatalf("missing pool discriminator: %+v", d)
			}
		})
	}
}

func TestHACapacityIdentityAndScopeSignedEvidence(t *testing.T) {
	o, s, signer := haFixture(t)
	original, _, _ := s.Get(context.Background(), boxid.Key("leo"))
	for _, tt := range []struct {
		name, account, region, instance string
		want                            HACapacityDecisionKind
	}{
		{"wrong account", "999988887777", "eu-west-1", "i-0123456789abcdef0", HACapacityCompleteZero},
		{"wrong signed region", moveTestAccount, "us-east-1", "i-0123456789abcdef0", HACapacityCompleteZero},
		{"no instance", moveTestAccount, "eu-west-1", "", HACapacityCompleteZero},
		{"copied signed identity", moveTestAccount, "eu-west-1", "i-0123456789abcdef1", HACapacityUnknown},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, raw := signer.Record(t, "leo", tt.account, tt.region, tt.instance)
			haPut(t, s, boxid.Key("leo"), raw)
			if d := haObserve(t, o).Decide("ie", "hapair", haTestNow); d.Kind != tt.want {
				t.Fatalf("%+v", d)
			}
		})
	}
	haPut(t, s, boxid.Key("leo"), []byte(`{"v":1,"box":"leo","identity_document":"bad","identity_signature":"bad"}`))
	if d := haObserve(t, o).Decide("ie", "hapair", haTestNow); d.Kind != HACapacityUnknown {
		t.Fatalf("malformed identity: %+v", d)
	}
	haPut(t, s, boxid.Key("leo"), original)
	delete(o.config.FixedBoxes, "leo")
	obs := haObserve(t, o)
	if d := obs.Decide("ie", "hapair", haTestNow); d.Kind != HACapacityCompleteZero {
		t.Fatalf("unbound: %+v", d)
	}
	if b := obs.Blockers("ie", haTestNow); len(b) != 1 || b[0].Code != "identity_unbound" {
		t.Fatalf("unbound diagnostic: %+v", b)
	}
	// A copied identity under a second ref makes the entire affected set unknown,
	// including the valid fixed pin. Merely excluding the unbound alias is unsafe.
	o.config.FixedBoxes["leo"] = haFixedBox{"ie", "i-0123456789abcdef0"}
	haPut(t, s, edgesFilePrefix+"alias.json", haEdit(t, haGolden(t), func(m map[string]any) { m["box"] = "alias"; m["box_id"] = "alias" }))
	_, alias := signer.Record(t, "alias", moveTestAccount, "eu-west-1", "i-0123456789abcdef0")
	haPut(t, s, boxid.Key("alias"), alias)
	if d := haObserve(t, o).Decide("ie", "hapair", haTestNow); d.Kind != HACapacityUnknown {
		t.Fatalf("duplicate iid: %+v", d)
	}
}
func TestHACapacityIdentityAndScopeStatus(t *testing.T) {
	o, s, _ := haFixture(t)
	original, _, _ := s.Get(context.Background(), haStatusPrefix+"leo.json")
	for _, tt := range []struct {
		name string
		edit func(map[string]any)
		want HACapacityDecisionKind
	}{
		{"empty iid", func(m map[string]any) { m["metrics"] = map[string]any{"instance_id": ""} }, HACapacityUnknown},
		{"absent metrics", func(m map[string]any) { delete(m, "metrics") }, HACapacityUnknown},
		{"wrong iid", func(m map[string]any) { m["metrics"] = map[string]any{"instance_id": "i-0123456789abcdef1"} }, HACapacityUnknown},
		{"wrong label", func(m map[string]any) { m["label"] = "elsewhere" }, HACapacityUnknown},
		{"malformed time", func(m map[string]any) { m["generated_at"] = "bad" }, HACapacityUnknown},
		{"zero generation", func(m map[string]any) { m["generated_at"] = "0001-01-01T00:00:00Z" }, HACapacityUnknown},
		{"future", func(m map[string]any) {
			m["generated_at"] = haTestNow.Add(time.Minute + time.Nanosecond).Format(time.RFC3339Nano)
		}, HACapacityUnknown},
		{"exact future", func(m map[string]any) { m["generated_at"] = haTestNow.Add(time.Minute).Format(time.RFC3339) }, HACapacityAllow},
		{"exact age", func(m map[string]any) { m["generated_at"] = haTestNow.Add(-15 * time.Minute).Format(time.RFC3339) }, HACapacityAllow},
		{"stale", func(m map[string]any) {
			m["generated_at"] = haTestNow.Add(-15*time.Minute - time.Nanosecond).Format(time.RFC3339Nano)
		}, HACapacityCompleteZero},
	} {
		t.Run(tt.name, func(t *testing.T) {
			haPut(t, s, haStatusPrefix+"leo.json", haEdit(t, original, tt.edit))
			if d := haObserve(t, o).Decide("ie", "hapair", haTestNow); d.Kind != tt.want {
				t.Fatalf("%+v", d)
			}
		})
	}
	haPut(t, s, haStatusPrefix+"leo.json", original)
	haPut(t, s, haStatusPrefix+"duplicate.json", original)
	if d := haObserve(t, o).Decide("ie", "hapair", haTestNow); d.Kind != HACapacityUnknown {
		t.Fatalf("duplicate label: %+v", d)
	}
}
func TestHACapacityUnknownIsNotZeroMixed(t *testing.T) {
	o, s, _ := haFixture(t)
	haPut(t, s, edgesFilePrefix+"unknown.json", []byte(`{"v":1,"placement":""}`))
	obs := haObserve(t, o)
	if v := obs.Regional("ie", haTestNow); v.Count != 1 || v.Complete {
		t.Fatalf("positive plus unknown metric: %+v", v)
	}
	if d := obs.Decide("ie", "hapair", haTestNow); d.Kind != HACapacityAllow {
		t.Fatalf("positive witness lost: %+v", d)
	}
	if d := obs.Decide("ie", "other", haTestNow); d.Kind != HACapacityUnknown {
		t.Fatalf("no positive witness: %+v", d)
	}
	s.Delete(context.Background(), edgesFilePrefix+"unknown.json")
	haPut(t, s, edgesFilePrefix+"leo.json", haEdit(t, haGolden(t), func(m map[string]any) { delete(m, "named_pools"); m["serves_shared_pool"] = true }))
	obs = haObserve(t, o)
	if d := obs.Decide("ie", "", haTestNow); d.Kind != HACapacityAllow {
		t.Fatalf("old publisher shared: %+v", d)
	}
	if d := obs.Decide("ie", "hapair", haTestNow); d.Kind != HACapacityUnknown || !d.MissingNamedPoolsOnly {
		t.Fatalf("old publisher named: %+v", d)
	}
	if v := obs.Regional("ie", haTestNow); v.Count != 1 || !v.Complete {
		t.Fatalf("old publisher metric: %+v", v)
	}
}
func TestHACapacityGroupReferenceGolden(t *testing.T) {
	// Same vector as host.TestGroupBoxReferenceGolden, whose unexported
	// derivation is deliberately kept out of console's dependency graph.
	if got := haGroupReference("123456789012", "i-0a61f580df1acfa65"); got != "g-c48ba25b2d17574d23d9" {
		t.Fatal(got)
	}
	o, s, signer := haFixture(t)
	s.Delete(context.Background(), edgesFilePrefix+"leo.json")
	ref := haGroupReference(moveTestAccount, "i-0123456789abcdef0")
	haPut(t, s, edgesFilePrefix+ref+".json", haEdit(t, haGolden(t), func(m map[string]any) {
		m["box"] = ref
		m["box_id"] = ref
		m["box_role"] = "booting"
		m["admitted"] = false
	}))
	_, raw := signer.Record(t, ref, moveTestAccount, "eu-west-1", "i-0123456789abcdef0")
	haPut(t, s, boxid.Key(ref), raw)
	haPut(t, s, haStatusPrefix+ref+".json", []byte(fmt.Sprintf(`{"label":%q,"generated_at":"2026-11-04T12:00:00Z","metrics":{"instance_id":"i-0123456789abcdef0"}}`, ref)))
	obs := haObserve(t, o)
	if d := obs.Decide("ie", "hapair", haTestNow); d.Kind != HACapacityCompleteZero {
		t.Fatalf("group not yet admitted: %+v", d)
	}
	if b := obs.Blockers("ie", haTestNow); len(b) != 1 || b[0].Code != "admission_excluded" {
		t.Fatalf("group binding failed: %+v", b)
	}
}

func TestHACapacityJSONDepthLimit(t *testing.T) {
	for _, shape := range []struct{ name, open, close string }{
		{"array", "[", "]"},
		{"object", `{"value":`, "}"},
	} {
		for _, depth := range []int{9999, 10000, 10001} {
			t.Run(fmt.Sprintf("boundary/%s/%d", shape.name, depth), func(t *testing.T) {
				raw := []byte(strings.Repeat(shape.open, depth) + "0" + strings.Repeat(shape.close, depth))
				for _, noNull := range []bool{false, true} {
					err := haJSON(raw, noNull)
					if depth <= 10000 && err != nil {
						t.Fatalf("depth %d, noNull=%v: %v", depth, noNull, err)
					}
					if depth > 10000 && err != errHACapacity {
						t.Fatalf("depth %d, noNull=%v: got %v, want malformed evidence", depth, noNull, err)
					}
				}
			})
		}
	}
	t.Run("malformed publication", func(t *testing.T) {
		o, s, _ := haFixture(t)
		raw := []byte(strings.Repeat("[", haCapacityBodyLimit))
		if err := haJSON(raw, false); err != errHACapacity {
			t.Fatalf("1 MiB of opening arrays: got %v, want depth refusal", err)
		}
		haPut(t, s, edgesFilePrefix+"leo.json", raw)
		obs := haObserve(t, o)
		if v := obs.Regional("ie", haTestNow); v.Complete {
			t.Fatalf("malformed publication classified as complete: %+v", v)
		}
		if d := obs.Decide("ie", "hapair", haTestNow); d.Kind != HACapacityUnknown {
			t.Fatalf("malformed publication did not remain unknown: %+v", d)
		}
		if b := obs.Blockers("ie", haTestNow); len(b) != 1 || b[0].Code != "edges_malformed" {
			t.Fatalf("malformed publication blockers: %+v", b)
		}
	})
}

func TestHACapacityUnknownIsNotZeroMalformed(t *testing.T) {
	o, s, _ := haFixture(t)
	keys := []string{edgesFilePrefix + "leo.json", haStatusPrefix + "leo.json", boxid.Key("leo")}
	original := map[string][]byte{}
	for _, key := range keys {
		b, _, _ := s.Get(context.Background(), key)
		original[key] = b
	}
	for _, key := range keys {
		t.Run(key, func(t *testing.T) {
			limit := haCapacityBodyLimit
			if key == boxid.Key("leo") {
				limit = haCapacityIdentityLimit
			}
			haPut(t, s, key, []byte(strings.Repeat(" ", limit+1)))
			if d := haObserve(t, o).Decide("ie", "hapair", haTestNow); d.Kind != HACapacityUnknown {
				t.Fatalf("oversize became zero: %+v", d)
			}
			haPut(t, s, key, original[key])
		})
	}
	for name, raw := range map[string][]byte{
		"duplicate field":        []byte(`{"v":1,"capabilities":["region-ha-1"],"capabilities":[]}`),
		"invalid JSON":           []byte(`{`),
		"null body":              []byte(`null`),
		"null capability member": haEdit(t, haGolden(t), func(m map[string]any) { m["capabilities"] = []any{nil} }),
	} {
		t.Run(name, func(t *testing.T) {
			haPut(t, s, keys[0], raw)
			if v := haObserve(t, o).Regional("ie", haTestNow); v.Complete {
				t.Fatalf("malformed classified: %+v", v)
			}
		})
	}
	haPut(t, s, keys[0], original[keys[0]])
	haPut(t, s, keys[2], haEdit(t, original[keys[2]], func(m map[string]any) { m["v"] = 2 }))
	if d := haObserve(t, o).Decide("ie", "hapair", haTestNow); d.Kind != HACapacityUnknown {
		t.Fatalf("unknown identity version: %+v", d)
	}
}

func TestHACapacityIdentityAndScopeDuplicateRef(t *testing.T) {
	o, s, _ := haFixture(t)
	haPut(t, s, edgesFilePrefix+"alias.json", haGolden(t))
	obs := haObserve(t, o)
	if v := obs.Regional("ie", haTestNow); v.Count != 0 || v.Complete {
		t.Fatalf("duplicate published reference: %+v", v)
	}
	if d := obs.Decide("ie", "hapair", haTestNow); d.Kind != HACapacityUnknown {
		t.Fatalf("conflicting ref admitted: %+v", d)
	}
}
func TestHACapacityUnknownIsNotZeroScoped(t *testing.T) {
	o, s, _ := haFixture(t)
	s.Delete(context.Background(), haStatusPrefix+"leo.json")
	obs := haObserve(t, o)
	if v := obs.Regional("ie", haTestNow); v.Complete {
		t.Fatal("missing report did not affect home")
	}
	if v := obs.Regional("de", haTestNow); !v.Complete || v.Count != 0 {
		t.Fatalf("scoped failure affected other region: %+v", v)
	}
	// An unassignable key can hide evidence of any configured region.
	haPut(t, s, edgesFilePrefix+"bad.key.json", haGolden(t))
	if v := haObserve(t, o).Regional("de", haTestNow); v.Complete {
		t.Fatal("unassignable key ignored")
	}
}
func TestHACapacityIdentityAndScopeMixedPublishers(t *testing.T) {
	o, s, signer := haFixture(t)
	haPut(t, s, edgesFilePrefix+"sophie.json", haEdit(t, haGolden(t), func(m map[string]any) { m["box"] = "sophie"; m["box_id"] = "sophie"; delete(m, "named_pools") }))
	o.config.FixedBoxes["sophie"] = haFixedBox{"ie", "i-0123456789abcdef1"}
	_, raw := signer.Record(t, "sophie", moveTestAccount, "eu-west-1", "i-0123456789abcdef1")
	haPut(t, s, boxid.Key("sophie"), raw)
	haPut(t, s, haStatusPrefix+"sophie.json", []byte(`{"label":"sophie","generated_at":"2026-11-04T12:00:00Z","metrics":{"instance_id":"i-0123456789abcdef1"}}`))
	obs := haObserve(t, o)
	if v := obs.Regional("ie", haTestNow); v.Count != 2 || !v.Complete {
		t.Fatalf("mixed metric: %+v", v)
	}
	if d := obs.Decide("ie", "hapair", haTestNow); d.Kind != HACapacityAllow {
		t.Fatalf("new positive: %+v", d)
	}
	if d := obs.Decide("ie", "other", haTestNow); d.Kind != HACapacityUnknown || !d.MissingNamedPoolsOnly {
		t.Fatalf("old missing publication: %+v", d)
	}
	if b := obs.CreateBlockers("ie", "hapair", haTestNow); len(b) != 1 || b[0].Code != "named_pools_missing" {
		t.Fatalf("pool diagnostics: %+v", b)
	}
}

func TestHACapacityIdentityAndScopeStatusLabelAlias(t *testing.T) {
	o, s, _ := haFixture(t)
	if err := s.Delete(context.Background(), haStatusPrefix+"leo.json"); err != nil {
		t.Fatal(err)
	}
	// encoding/json matches exported struct fields case-insensitively. The
	// binding must use the same decoded label as LoadBoxesComplete.
	haPut(t, s, haStatusPrefix+"other.json", []byte(`{"label":"other","Label":"leo","generated_at":"2026-11-04T12:00:00Z","metrics":{"instance_id":"i-0123456789abcdef0"}}`))
	obs := haObserve(t, o)
	if d := obs.Decide("ie", "hapair", haTestNow); d.Kind != HACapacityUnknown {
		t.Fatalf("borrowed status under another key: %+v", d)
	}
}

func TestHACapacityIdentityMalformedAndVerification(t *testing.T) {
	o, store, _ := haFixture(t)
	original, _, err := store.Get(context.Background(), boxid.Key("leo"))
	if err != nil {
		t.Fatal(err)
	}
	edit := func(field string, value any) []byte {
		return haEdit(t, original, func(m map[string]any) { m[field] = value })
	}
	doc := func(raw string) []byte {
		return edit("identity_document", base64.StdEncoding.EncodeToString([]byte(raw)))
	}
	for _, tt := range []struct {
		name string
		raw  []byte
		want HACapacityDecisionKind
		code string
	}{
		{"absent", nil, HACapacityUnknown, "identity_missing"},
		{"not JSON", []byte("bad"), HACapacityUnknown, "identity_malformed"},
		{"duplicate keys", []byte(strings.Replace(string(original), `"v":1`, `"v":1,"v":1`, 1)), HACapacityUnknown, "identity_malformed"},
		{"trailing data", append(append([]byte{}, original...), []byte("{}")...), HACapacityUnknown, "identity_malformed"},
		{"unknown field", edit("unknown", true), HACapacityUnknown, "identity_malformed"},
		{"array", []byte("[]"), HACapacityUnknown, "identity_malformed"},
		{"string", []byte(`"leo"`), HACapacityUnknown, "identity_malformed"},
		{"null", []byte("null"), HACapacityUnknown, "identity_malformed"},
		{"unknown version", edit("v", 2), HACapacityUnknown, "identity_version"},
		{"wrong version type", edit("v", "1"), HACapacityUnknown, "identity_version"},
		{"wrong field type", edit("box", 42), HACapacityUnknown, "identity_malformed"},
		{"null field", edit("identity_signature", nil), HACapacityUnknown, "identity_malformed"},
		{"document not base64", edit("identity_document", "bad"), HACapacityUnknown, "identity_malformed"},
		{"signature not base64", edit("identity_signature", "bad"), HACapacityUnknown, "identity_malformed"},
		{"document not JSON", doc("bad"), HACapacityUnknown, "identity_malformed"},
		{"document array", doc("[]"), HACapacityUnknown, "identity_malformed"},
		{"document null", doc("null"), HACapacityUnknown, "identity_malformed"},
		{"document duplicate", doc(`{"region":"eu-west-1","region":"eu-west-1"}`), HACapacityUnknown, "identity_malformed"},
		{"document trailing", doc(`{}{}`), HACapacityUnknown, "identity_malformed"},
		{"document wrong type", doc(`{"instanceId":42}`), HACapacityUnknown, "identity_malformed"},
		{"document null instance", doc(`{"instanceId":null}`), HACapacityUnknown, "identity_malformed"},
		{"unavailable document certificate", doc(`{"region":"unknown","accountId":"123","instanceId":"i-123"}`), HACapacityUnknown, "identity_unreadable"},
		{"different reference", edit("box", "sophie"), HACapacityCompleteZero, "identity_invalid"},
		{"bad signature", edit("identity_signature", base64.StdEncoding.EncodeToString([]byte("bad signature"))), HACapacityCompleteZero, "identity_invalid"},
		{"valid", original, HACapacityAllow, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.raw == nil {
				if err := store.Delete(context.Background(), boxid.Key("leo")); err != nil {
					t.Fatal(err)
				}
			} else {
				haPut(t, store, boxid.Key("leo"), tt.raw)
			}
			obs := haObserve(t, o)
			d := obs.Decide("ie", "hapair", haTestNow)
			v := obs.Regional("ie", haTestNow)
			if d.Kind != tt.want || v.Complete != (tt.want != HACapacityUnknown) {
				t.Fatalf("decision=%+v regional=%+v blockers=%+v", d, v, obs.Blockers("ie", haTestNow))
			}
			if tt.code != "" {
				if b := obs.Blockers("ie", haTestNow); len(b) != 1 || b[0].Code != tt.code {
					t.Fatalf("blockers=%+v want %s", b, tt.code)
				}
			}
		})
	}
}

func TestHACapacityNamedPoolPublication(t *testing.T) {
	o, store, _ := haFixture(t)
	for _, tt := range []struct {
		name    string
		value   any
		missing bool
		code    string
	}{
		{"absent", nil, true, "named_pools_missing"},
		{"null", nil, true, "named_pools_missing"},
		{"wrong type", "hapair", false, "named_pools_malformed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			haPut(t, store, edgesFilePrefix+"leo.json", haEdit(t, haGolden(t), func(m map[string]any) {
				m["named_pools"] = tt.value
				if tt.name == "absent" {
					delete(m, "named_pools")
				}
			}))
			obs := haObserve(t, o)
			if d := obs.Decide("ie", "hapair", haTestNow); d.Kind != HACapacityUnknown || d.MissingNamedPoolsOnly != tt.missing {
				t.Fatalf("%+v", d)
			}
			if b := obs.CreateBlockers("ie", "hapair", haTestNow); len(b) != 1 || b[0].Code != tt.code {
				t.Fatalf("%+v", b)
			}
		})
	}
}

func TestHACapacityIdentityVerifierFailureIsUnknown(t *testing.T) {
	o, _, _ := haFixture(t)
	cert := *o.verifier.Certs["eu-west-1"]
	cert.PublicKey = nil
	o.verifier.Certs["eu-west-1"] = &cert
	obs := haObserve(t, o)
	if d := obs.Decide("ie", "hapair", haTestNow); d.Kind != HACapacityUnknown {
		t.Fatalf("verifier failure became exclusion: %+v", d)
	}
	if b := obs.Blockers("ie", haTestNow); len(b) != 1 || b[0].Code != "identity_unreadable" {
		t.Fatalf("blockers=%+v", b)
	}
}
