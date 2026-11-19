//go:build linux || darwin

package grouproll

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// The floor's witnesses: held-floor-sha-map's region_group_held_test.py
// FloorTests, ReleaseMapTests and the drained roll's floor cases, run on
// Engine.Floor directly (the verbs that call it come later). The router
// pointer fixtures are the branch's, copied into internal/release/testdata.

var (
	floorCurrent    = strings.Repeat("11", 32) // v0.35.1 linux-arm64
	floorAMD64      = strings.Repeat("22", 32) // v0.35.1 linux-amd64
	floorHistory    = strings.Repeat("55", 32) // v0.35.0
	floorOldHistory = strings.Repeat("33", 32) // v0.34.9
	floorRouterKey  = "control/system/router/stable.json"
)

func floorFixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "release", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// floorSign is the wrapper the seed 1..32 root key writes for payload.
func floorSign(t *testing.T, payload any) []byte {
	t.Helper()
	body, ok := payload.([]byte)
	if !ok {
		var err error
		if body, err = json.MarshalIndent(payload, "", "  "); err != nil {
			t.Fatal(err)
		}
	}
	seed := make([]byte, ed25519.SeedSize)
	for i := range seed {
		seed[i] = byte(i + 1)
	}
	encoded := base64.StdEncoding.EncodeToString(body)
	sig := ed25519.Sign(ed25519.NewKeyFromSeed(seed), []byte(encoded))
	w, err := json.MarshalIndent(map[string]string{"payload": encoded, "sig": base64.StdEncoding.EncodeToString(sig)}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// floorRelease and floorPointer are the Python test's system_release and
// router_payload.
func floorRelease(version, arm64 string) map[string]any {
	return map[string]any{"release_tag": version, "version": version, "source": "release:" + version,
		"released_at": "2026-11-09T12:00:00Z",
		"artifacts": map[string]any{"linux-arm64": map[string]any{
			"key": "bootstrap/router/" + version + "/carlos-linux-arm64", "sha256": arm64}}}
}

func floorPointer(current map[string]any, channel string, extra map[string]any) map[string]any {
	p := map[string]any{"schema": 1, "component": "router", "channel": channel, "current": current,
		"spread": "5m0s", "promoted_at": "2026-11-09T12:00:00Z"}
	for k, v := range extra {
		p[k] = v
	}
	return p
}

// newFloorHarness is HeldBase.setUp: ha_floor v0.35.0 with a data bucket
// and prefix, the fixed box adi declared in fixed_boxes, every box publishing ha_handover 1 (the members, which also
// publish ha_take 1, and the fixed box adi, which is not HA and publishes
// no ha_take), the template pinned at v0.35.0, and the golden pointer in
// the stable channel. withKey adds the golden release_public_key
// (ReleaseMapTests).
func newFloorHarness(t *testing.T, withKey bool) *harness {
	t.Helper()
	h := newHarness(t, 2)
	floor, prefix, bucket := "v0.35.0", "instances", "example-bucket"
	h.c.HAFloor, h.c.DataPrefix, h.c.DataBucket = &floor, &prefix, &bucket
	h.c.FixedBoxes = []string{"adi"}
	if withKey {
		pub := strings.TrimSpace(string(floorFixture(t, "router-pointer-golden.pub")))
		h.c.ReleasePublicKey = &pub
	}
	h.f.c = h.c
	h.f.haTake, h.f.haHandover = map[string]any{}, map[string]any{}
	h.f.fixed = map[string]fixedEdges{"adi": {haHandover: int64(1), age: 5 * time.Second}}
	h.f.templateRelease = "v0.35.0"
	h.f.pointers = map[string][]byte{"stable": floorFixture(t, "router-pointer-golden.json")}
	return h
}

func ref(iid string) string { return "g-" + iid[2:] }

type floorRun struct {
	e    *Engine
	rule string
	err  error
}

// floor runs Engine.Floor in a journal whose header names the pinned
// template and the roll's artifact (newSHA).
func (h *harness) floor(kind, version string) floorRun {
	h.t.Helper()
	e := h.journaled()
	e.header = Row{"iid": fakeIID, "template": copyArgs(fakeTemplate), "new": newSHA}
	rule, err := e.Floor(context.Background(), kind, version)
	return floorRun{e, rule, err}
}

func (r floorRun) row(t *testing.T, kind string) Row {
	t.Helper()
	row, _ := r.e.j.Last(kind, nil)
	return row
}

func (h *harness) routerGets() int {
	n := 0
	for _, op := range h.f.ops() {
		if op == "release_pointer" {
			n++
		}
	}
	return n
}

// refused is assert_floor_refused at the floor: the rule is dr4, said with
// the reason, and journaled.
func (h *harness) refused(t *testing.T, r floorRun, reason string) {
	t.Helper()
	if r.err != nil || r.rule != "dr4" {
		t.Fatalf("Floor = %q, %v; want dr4", r.rule, r.err)
	}
	out := h.out.String()
	if !strings.Contains(out, Text("line", "phase", "rule", "detail", Text("rule_dr4"))) ||
		!strings.Contains(out, Text("line", "phase", "floor", "detail", reason)) {
		t.Fatalf("output %q lacks the DR-4 rule or %q", out, reason)
	}
	row := r.row(t, "floor")
	if row == nil || row["rule"] != "dr4" || !containsValue(row["reasons"], reason) {
		t.Fatalf("floor row = %v", row)
	}
	if r.row(t, "floor-error") != nil {
		t.Fatal("a floor-error row beside the rule")
	}
}

// floorError is assert_floor_error: the floor could not be read, so the
// transaction is refused with no rule and never falls back to DR-4.
func (h *harness) floorError(t *testing.T, r floorRun, reason string) {
	t.Helper()
	var ref Refusal
	if !errors.As(r.err, &ref) || ref.Key != "floor_error" || r.rule != "" {
		t.Fatalf("Floor = %q, %v; want the floor_error refusal", r.rule, r.err)
	}
	out := h.out.String()
	if strings.Contains(out, Text("rule_dr4")) || strings.Contains(out, Text("rule_drain")) {
		t.Fatalf("a rule was said: %q", out)
	}
	if !strings.Contains(out, Text("line", "phase", "floor", "detail", reason)) {
		t.Fatalf("output %q lacks %q", out, reason)
	}
	if r.row(t, "floor") != nil {
		t.Fatal("a floor row was journaled")
	}
	row := r.row(t, "floor-error")
	if row == nil || !containsValue(row["errors"], reason) {
		t.Fatalf("floor-error row = %v, want %q among its errors", row, reason)
	}
	if _, ok := row["reasons"].([]any); !ok {
		t.Fatalf("floor-error row has no reasons list: %v", row)
	}
}

func (h *harness) drained(t *testing.T, r floorRun) Row {
	t.Helper()
	if r.err != nil || r.rule != "drain" {
		t.Fatalf("Floor = %q, %v; want drain (output %q)", r.rule, r.err, h.out.String())
	}
	if !strings.Contains(h.out.String(), Text("line", "phase", "rule", "detail", Text("rule_drain"))) {
		t.Fatalf("output %q lacks the drain rule", h.out.String())
	}
	return r.row(t, "floor")
}

func containsValue(list any, want string) bool {
	l, _ := list.([]any)
	for _, v := range l {
		if v == want {
			return true
		}
	}
	return false
}

func TestFloorMetDrains(t *testing.T) {
	h := newFloorHarness(t, false)
	r := h.floor("replace", "")
	row := h.drained(t, r)
	want := Row{"rule": "drain", "reasons": []any{}, "live": []any{"adi", ref(fakeIID), ref(fakePeer)},
		"ha_floor": "v0.35.0", "releases": map[string]any{}}
	for k, v := range want {
		if !sameValue(row[k], v) {
			t.Fatalf("floor row %s = %v, want %v", k, row[k], v)
		}
	}
	if _, ok := row["at_ms"].(int64); !ok {
		t.Fatalf("floor row time %v is not integer ms", row["at_ms"])
	}
	// The script's calls, journaled: one listing, each edges file, the
	// template; no router pointer for a version pin.
	var ops []string
	for _, row := range r.e.j.Rows() {
		if row["kind"] == "intent" {
			ops = append(ops, row["op"].(string))
		}
	}
	if !reflect.DeepEqual(ops, []string{"edges_list", "edges_key", "edges_key", "edges_key", "template_release"}) {
		t.Fatalf("journaled ops = %v", ops)
	}
	var keys []any
	for _, row := range r.e.j.Rows() {
		if row["kind"] == "intent" && row["op"] == "edges_key" {
			keys = append(keys, row["args"].(map[string]any)["key"])
		}
	}
	if want := []any{"control/edges/adi.json", "control/edges/" + ref(fakeIID) + ".json",
		"control/edges/" + ref(fakePeer) + ".json"}; !reflect.DeepEqual(keys, want) {
		t.Fatalf("edges_key keys = %v, want %v (the index key skipped)", keys, want)
	}
	if in, _ := r.e.j.Last("intent", map[string]any{"op": "template_release"}); !sameValue(in["args"], map[string]any{"template": fakeTemplate}) {
		t.Fatalf("template_release args = %v", in["args"])
	}
	if h.routerGets() != 0 {
		t.Fatal("a version pin read a router pointer")
	}
}

func TestFloorMemberWithoutHAHandover(t *testing.T) {
	h := newFloorHarness(t, false)
	h.f.haHandover[ref(fakePeer)] = nil
	h.refused(t, h.floor("replace", ""), Text("floor_box", "box", ref(fakePeer)))
	// ha_take is not the floor's capability: a member that says ha_take: 1
	// and no ha_handover is still below the floor.
	if h.f.haTake[ref(fakePeer)] != nil {
		t.Fatal("the peer's ha_take was overridden")
	}
}

// The floor counts ha_handover, not ha_take: no box needs ha_take for the
// floor, so a floor met with no ha_take anywhere drains.
func TestFloorIgnoresHATake(t *testing.T) {
	h := newFloorHarness(t, false)
	h.f.haTake = nil
	row := h.drained(t, h.floor("replace", ""))
	if !sameValue(row["live"], []any{"adi", ref(fakeIID), ref(fakePeer)}) {
		t.Fatalf("live = %v", row["live"])
	}
	// A fixed box that is not HA publishes ha_handover and no ha_take.
	h = newFloorHarness(t, false)
	h.f.fixed["tito"] = fixedEdges{haHandover: int64(1), age: time.Minute}
	h.drained(t, h.floor("replace", ""))
}

// Only the JSON integer 1 is the floor value (the script's `type(take) is
// int and take == 1`, now read from ha_handover). 1.0 and 1e0 are floats
// to json.loads, and True is a bool, so each is a DR-4 reason, never a
// refusal; the edges_key row journals 1.0 and 1e0 as 1 (the journal's
// float ruling) while the floor reads the raw token the decoder kept as a
// json.Number.
func TestFloorMemberWithOtherHAHandover(t *testing.T) {
	for _, c := range []struct {
		take any
		raw  string
	}{
		{int64(1), "1"}, {json.Number("1.0"), "1.0"}, {json.Number("1e0"), "1e0"}, {true, "true"},
		{"1", `"1"`}, {int64(2), "2"}, {int64(0), "0"}, {nil, ""},
	} {
		t.Run(c.raw, func(t *testing.T) {
			h := newFloorHarness(t, false)
			h.f.haHandover[ref(fakeIID)] = c.take
			r := h.floor("replace", "")
			if c.raw == "1" {
				h.drained(t, r)
				return
			}
			h.refused(t, r, Text("floor_box", "box", ref(fakeIID)))
			if c.raw == "1.0" || c.raw == "1e0" {
				for _, row := range r.e.j.Rows() {
					res, _ := row["result"].(map[string]any)
					if row["kind"] == "response" && res["box"] == ref(fakeIID) && res["ha_handover"] != int64(1) {
						t.Fatalf("journaled ha_handover = %#v, want 1", res["ha_handover"])
					}
				}
			}
		})
	}
}

func TestFloorFixedForwarderWithoutHAHandover(t *testing.T) {
	h := newFloorHarness(t, false)
	h.f.fixed["adi"] = fixedEdges{age: 5 * time.Second}
	h.refused(t, h.floor("replace", ""), Text("floor_box", "box", "adi"))
	// ha_take does not stand in for it.
	h = newFloorHarness(t, false)
	h.f.fixed["adi"] = fixedEdges{haTake: int64(1), age: 5 * time.Second}
	h.refused(t, h.floor("replace", ""), Text("floor_box", "box", "adi"))
}

// The floor counts every edges file present in the listing, whatever its
// age (held floor capability ruling, 2026-11-10): a box that publishes
// only on change may be hours quiet and still forward. An old file that
// says ha_handover: 1 is counted and met; one without it, of any age, is
// a DR-4 reason naming the box. A file ahead of the clock, or with no
// readable generation, is counted the same way.
func TestFloorCountsEveryEdgesFileWhateverItsAge(t *testing.T) {
	ages := map[string]time.Duration{"old": 6 * time.Hour, "week": 7 * 24 * time.Hour,
		"just-past": 16 * time.Minute, "ahead": -2 * time.Hour, "fresh": time.Second}
	for name, age := range ages {
		t.Run(name, func(t *testing.T) {
			h := newFloorHarness(t, false)
			h.f.fixed[name] = fixedEdges{haHandover: int64(1), age: age}
			row := h.drained(t, h.floor("replace", ""))
			if !containsValue(row["live"], name) {
				t.Fatalf("%s is not counted: %v", name, row["live"])
			}
			h = newFloorHarness(t, false)
			h.f.fixed[name] = fixedEdges{haTake: int64(1), age: age}
			r := h.floor("replace", "")
			h.refused(t, r, Text("floor_box", "box", name))
			if !containsValue(r.row(t, "floor")["live"], name) {
				t.Fatalf("%s is not counted: %v", name, r.row(t, "floor")["live"])
			}
		})
	}
	// No readable generation: counted by its capability, not an error.
	for _, handover := range []any{int64(1), nil} {
		h := newFloorHarness(t, false)
		h.f.fixed["nogen"] = fixedEdges{haHandover: handover}
		h.f.wrap = func(op string, args map[string]any, r any, err error) (any, error) {
			if op == "edges" && args["box_ref"] == "nogen" {
				r.(map[string]any)["generation"] = "yesterday"
			}
			return r, err
		}
		r := h.floor("replace", "")
		if handover == nil {
			h.refused(t, r, Text("floor_box", "box", "nogen"))
		} else {
			h.drained(t, r)
		}
		if !containsValue(r.row(t, "floor")["live"], "nogen") {
			t.Fatalf("nogen is not counted: %v", r.row(t, "floor")["live"])
		}
	}
}

// A declared fixed box with no edges file is DR-4, naming it (Astra r1
// F1.2): a fixed box whose first PUT fails can serve and forward with no
// file, so the listing alone cannot prove every forwarder was counted.
func TestFloorDeclaredFixedBoxWithoutAFile(t *testing.T) {
	h := newFloorHarness(t, false)
	h.c.FixedBoxes = []string{"adi", "tito"}
	r := h.floor("replace", "")
	h.refused(t, r, Text("floor_fixed_missing", "box", "tito"))
	if containsValue(r.row(t, "floor")["live"], "tito") {
		t.Fatalf("tito counted: %v", r.row(t, "floor")["live"])
	}
	// adi's first PUT failed: its file was never written.
	h = newFloorHarness(t, false)
	delete(h.f.fixed, "adi")
	h.refused(t, h.floor("replace", ""), Text("floor_fixed_missing", "box", "adi"))
	// A file present for a box not declared still counts by its capability.
	h = newFloorHarness(t, false)
	h.f.fixed["other"] = fixedEdges{age: time.Minute}
	h.refused(t, h.floor("replace", ""), Text("floor_box", "box", "other"))
}

// The fixed-box declaration must be explicit: a non-empty fixed_boxes, or
// no_fixed_boxes true, never both and never neither. Anything else is a
// floor error, never read as "no fixed boxes".
func TestFloorFixedBoxesDeclaration(t *testing.T) {
	yes, no := true, false
	for _, c := range []struct {
		name  string
		boxes []string
		none  *bool
		err   string // "" drains
	}{
		{"list", []string{"adi"}, nil, ""},
		{"list, none false", []string{"adi"}, &no, ""},
		{"none true, list absent", nil, &yes, ""},
		{"none true, list empty", []string{}, &yes, ""},
		{"both", []string{"adi"}, &yes, "floor_fixed_both"},
		{"neither", nil, nil, "floor_fixed_boxes"},
		{"list empty", []string{}, nil, "floor_fixed_boxes"},
		{"none false, list absent", nil, &no, "floor_fixed_boxes"},
		{"none false, list empty", []string{}, &no, "floor_fixed_boxes"},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newFloorHarness(t, false)
			h.c.FixedBoxes, h.c.NoFixedBoxes = c.boxes, c.none
			if c.err == "" {
				h.drained(t, h.floor("replace", ""))
				return
			}
			h.floorError(t, h.floor("replace", ""), Text(c.err))
		})
	}
	// no_fixed_boxes true does not excuse a present file: adi still counts.
	h := newFloorHarness(t, false)
	h.c.FixedBoxes, h.c.NoFixedBoxes = nil, &yes
	h.f.fixed["adi"] = fixedEdges{age: time.Minute}
	h.refused(t, h.floor("replace", ""), Text("floor_box", "box", "adi"))
}

func TestFloorOldPinnedTemplate(t *testing.T) {
	h := newFloorHarness(t, false)
	h.f.templateRelease = "v0.34.9"
	h.refused(t, h.floor("replace", ""), Text("floor_template", "release", "v0.34.9"))
	// remove reads no template.
	h = newFloorHarness(t, false)
	h.f.templateRelease = "v0.34.9"
	h.drained(t, h.floor("remove", ""))
	for _, op := range h.f.ops() {
		if op == "template_release" {
			t.Fatal("remove read the template")
		}
	}
}

func TestFloorUncomparablePinnedTemplateIsAnError(t *testing.T) {
	for _, rel := range []string{"v0.35.0-rc1", ""} {
		h := newFloorHarness(t, false)
		h.f.templateRelease = rel
		h.floorError(t, h.floor("replace", ""), Text("floor_template", "release", rel))
	}
	// A SHA pin with no release_public_key cannot be mapped.
	h := newFloorHarness(t, false)
	h.f.templateRelease = strings.Repeat("a", 64)
	h.floorError(t, h.floor("replace", ""), Text("floor_sha", "sha", strings.Repeat("a", 64), "why", Text("release_key")))
	if h.routerGets() != 0 {
		t.Fatal("a router pointer was read without a key")
	}
}

func TestFloorNoFloorConfig(t *testing.T) {
	for _, key := range []string{"ha_floor", "data_prefix", "data_bucket"} {
		h := newFloorHarness(t, false)
		switch key {
		case "ha_floor":
			h.c.HAFloor = nil
		case "data_prefix":
			h.c.DataPrefix = nil
		case "data_bucket":
			h.c.DataBucket = nil
		}
		r := h.floor("replace", "")
		h.refused(t, r, Text("floor_config"))
		if len(h.f.ops()) != 0 {
			t.Fatalf("%s: calls %v without a floor config", key, h.f.ops())
		}
		if key == "ha_floor" && r.row(t, "floor")["ha_floor"] != nil {
			t.Fatalf("ha_floor = %v, want null", r.row(t, "floor")["ha_floor"])
		}
	}
}

// test_unreadable_edges_file: refuse (floor_error), never DR-4.
func TestFloorUnreadableEdgesFile(t *testing.T) {
	for name, fail := range map[string]func(r any) (any, error){
		"get fails": func(any) (any, error) { return nil, Uncertain{Key: "api"} },
		"not JSON":  func(any) (any, error) { return []byte("{not json"), nil },
	} {
		t.Run(name, func(t *testing.T) {
			h := newFloorHarness(t, false)
			h.f.wrap = func(op string, args map[string]any, r any, err error) (any, error) {
				if op == "edges" && args["box_ref"] == "adi" {
					return fail(r)
				}
				return r, err
			}
			h.floorError(t, h.floor("replace", ""), Text("floor_unreadable", "key", "control/edges/adi.json"))
		})
	}
}

func TestFloorListingErrorRefusesWithoutDR4(t *testing.T) {
	h := newFloorHarness(t, false)
	h.f.before = func(op string, args map[string]any) error {
		if op == "edges_list" {
			return Uncertain{Key: "api"}
		}
		return nil
	}
	h.floorError(t, h.floor("roll", "v0.35.0"), Text("api"))
}

func TestFloorRollToReleaseBelowFloorUsesDR4(t *testing.T) {
	h := newFloorHarness(t, false)
	h.refused(t, h.floor("roll", "v0.34.0"), Text("floor_version", "release", "v0.34.0"))
	h = newFloorHarness(t, false)
	h.floorError(t, h.floor("roll", "v0.35.0-rc1"), Text("floor_version", "release", "v0.35.0-rc1"))
	// Without release_public_key the prepared release is kept: no pointer.
	h = newFloorHarness(t, false)
	h.drained(t, h.floor("roll", "v0.35.0"))
	if h.routerGets() != 0 {
		t.Fatal("a router pointer was read without a key")
	}
}

// ReleaseMapTests: a SHA pin is mapped through the signed router pointers.

func (h *harness) shaError(t *testing.T, r floorRun, sha, why string) {
	t.Helper()
	h.floorError(t, r, Text("floor_sha", "sha", sha, "why", why))
}

func TestFloorCurrentReleaseMeetsFloor(t *testing.T) {
	h := newFloorHarness(t, true)
	h.f.templateRelease = floorCurrent
	r := h.floor("replace", "")
	row := h.drained(t, r)
	if !sameValue(row["releases"], map[string]any{floorCurrent: "v0.35.1"}) {
		t.Fatalf("releases = %v", row["releases"])
	}
	in, _ := r.e.j.Last("intent", map[string]any{"op": "release_pointer"})
	if !sameValue(in["args"], map[string]any{"channel": "stable"}) {
		t.Fatalf("release_pointer args = %v", in["args"])
	}
	resp, _ := r.e.j.Last("response", map[string]any{"op": "release_pointer"})
	if !sameValue(resp["result"], map[string]any{"body": base64.StdEncoding.EncodeToString(h.f.pointers["stable"])}) {
		t.Fatalf("release_pointer result = %v", resp["result"])
	}
	if h.routerGets() != 1 {
		t.Fatalf("%d router GETs, want one per channel", h.routerGets())
	}
}

func TestFloorHistoryRelease(t *testing.T) {
	h := newFloorHarness(t, true)
	h.f.templateRelease = floorHistory
	row := h.drained(t, h.floor("replace", ""))
	if !sameValue(row["releases"], map[string]any{floorHistory: "v0.35.0"}) {
		t.Fatalf("releases = %v", row["releases"])
	}
	h = newFloorHarness(t, true)
	h.f.templateRelease = floorOldHistory
	h.refused(t, h.floor("replace", ""), Text("floor_template_sha", "sha", floorOldHistory, "release", "v0.34.9"))
}

func TestFloorConfiguredPlatform(t *testing.T) {
	h := newFloorHarness(t, true)
	amd := "linux-amd64"
	h.c.ReleasePlatform = &amd
	h.f.templateRelease = floorAMD64
	row := h.drained(t, h.floor("replace", ""))
	if !sameValue(row["releases"], map[string]any{floorAMD64: "v0.35.1"}) {
		t.Fatalf("releases = %v", row["releases"])
	}
	h = newFloorHarness(t, true)
	h.c.ReleasePlatform = &amd
	h.f.templateRelease = floorCurrent
	h.shaError(t, h.floor("replace", ""), floorCurrent,
		Text("release_unknown", "channels", "stable", "platform", "linux-amd64"))
}

func TestFloorUnknownSHA(t *testing.T) {
	h := newFloorHarness(t, true)
	sha := strings.Repeat("77", 32)
	h.f.templateRelease = sha
	h.shaError(t, h.floor("replace", ""), sha, Text("release_unknown", "channels", "stable", "platform", "linux-arm64"))
}

func TestFloorPointerRefusals(t *testing.T) {
	golden := floorFixture(t, "router-pointer-golden.json")
	var gw map[string]any
	if err := json.Unmarshal(golden, &gw); err != nil {
		t.Fatal(err)
	}
	sig, _ := base64.StdEncoding.DecodeString(gw["sig"].(string))
	sig[len(sig)-1] ^= 1
	flipped, _ := json.Marshal(map[string]any{"payload": gw["payload"], "sig": base64.StdEncoding.EncodeToString(sig)})
	scoped, _ := json.Marshal(map[string]any{"payload": gw["payload"], "sig": gw["sig"],
		"grant": map[string]any{"payload": "e30=", "sig": "AA=="}})
	extra, _ := json.Marshal(map[string]any{"payload": gw["payload"], "sig": gw["sig"], "note": "x"})
	good := floorRelease("v0.35.1", floorCurrent)
	invalid := Text("release_invalid", "key", floorRouterKey, "channel", "stable")
	cases := map[string]struct {
		body []byte
		why  string
	}{
		"bad signature":   {flipped, Text("release_signature", "key", floorRouterKey)},
		"scoped key":      {scoped, Text("release_scoped", "key", floorRouterKey)},
		"wrapper field":   {extra, invalid},
		"wrong channel":   {floorSign(t, floorPointer(good, "canary", nil)), invalid},
		"wrong component": {floorSign(t, map[string]any{"schema": 1, "component": "edge", "channel": "stable", "current": good, "spread": "5m0s", "promoted_at": "2026-11-09T12:00:00Z"}), invalid},
		"spread 25h":      {floorSign(t, floorPointer(good, "stable", map[string]any{"spread": "25h"})), invalid},
		"zero promoted":   {floorSign(t, floorPointer(good, "stable", map[string]any{"promoted_at": "0001-01-01T00:00:00Z"})), invalid},
		"not json":        {floorSign(t, []byte("not json")), invalid},
		"cancelled": {floorSign(t, floorPointer(map[string]any{"version": "", "artifacts": map[string]any{}, "released_at": "2026-11-09T12:00:00Z"},
			"stable", map[string]any{"cancellation_id": "c1"})), Text("release_cancelled", "key", floorRouterKey)},
		"suffixed version": {floorSign(t, floorPointer(floorRelease("v0.35.1-rc1", floorCurrent), "stable", nil)),
			Text("release_uncomparable", "release", "v0.35.1-rc1")},
	}
	// The branch's Go-invalid and Go-ambiguous fixtures refuse as invalid.
	for _, name := range []string{"conservative-history-capital-ambiguous", "reject-audit-version-number", "reject-history-capital-empty"} {
		cases[name] = struct {
			body []byte
			why  string
		}{floorFixture(t, filepath.Join("router-pointer-diff", name+".json")), invalid}
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			h := newFloorHarness(t, true)
			h.f.templateRelease = floorCurrent
			h.f.pointers["stable"] = c.body
			h.shaError(t, h.floor("replace", ""), floorCurrent, c.why)
		})
	}
	t.Run("unreadable", func(t *testing.T) {
		h := newFloorHarness(t, true)
		h.f.templateRelease = floorCurrent
		delete(h.f.pointers, "stable")
		h.shaError(t, h.floor("replace", ""), floorCurrent, Text("release_unreadable", "key", floorRouterKey))
	})
	t.Run("no key", func(t *testing.T) {
		h := newFloorHarness(t, false)
		h.f.templateRelease = floorCurrent
		h.shaError(t, h.floor("replace", ""), floorCurrent, Text("release_key"))
		if h.routerGets() != 0 {
			t.Fatal("a router pointer was read without a key")
		}
	})
}

func TestFloorValidSignedPayloadForms(t *testing.T) {
	good := floorRelease("v0.35.1", floorCurrent)
	for _, extra := range []map[string]any{
		{"spread": "1h30m0.5s"}, {"spread": "0"}, {"promoted_at": "2026-11-09T13:00:00.25+01:00"},
		{"history": []any{floorRelease("v0.36.0-rc1", strings.Repeat("99", 32))}},
	} {
		h := newFloorHarness(t, true)
		h.f.templateRelease = floorCurrent
		h.f.pointers["stable"] = floorSign(t, floorPointer(good, "stable", extra))
		row := h.drained(t, h.floor("replace", ""))
		if !sameValue(row["releases"], map[string]any{floorCurrent: "v0.35.1"}) {
			t.Fatalf("%v: releases = %v", extra, row["releases"])
		}
	}
}

func TestFloorTwoChannels(t *testing.T) {
	both := func(h *harness) {
		h.c.ReleaseChannels = []string{"stable", "canary"}
		h.f.templateRelease = floorCurrent
	}
	h := newFloorHarness(t, true)
	both(h)
	h.f.pointers["canary"] = floorSign(t, floorPointer(floorRelease("v0.35.1", floorCurrent), "canary", nil))
	row := h.drained(t, h.floor("replace", ""))
	if !sameValue(row["releases"], map[string]any{floorCurrent: "v0.35.1"}) || h.routerGets() != 2 {
		t.Fatalf("releases = %v, %d GETs", row["releases"], h.routerGets())
	}
	// One artifact named by two versions is a doubt: refuse.
	h = newFloorHarness(t, true)
	both(h)
	h.f.pointers["canary"] = floorSign(t, floorPointer(floorRelease("v0.36.0", floorCurrent), "canary", nil))
	h.shaError(t, h.floor("replace", ""), floorCurrent, Text("release_ambiguous", "versions", "v0.35.1, v0.36.0"))
	// A configured channel that cannot be read refuses, even with a match elsewhere.
	h = newFloorHarness(t, true)
	both(h)
	h.shaError(t, h.floor("replace", ""), floorCurrent,
		Text("release_unreadable", "key", "control/system/router/canary.json"))
}

func TestFloorVersionPinNeedsNoReleaseRecords(t *testing.T) {
	h := newFloorHarness(t, false)
	row := h.drained(t, h.floor("replace", ""))
	if !sameValue(row["releases"], map[string]any{}) || h.routerGets() != 0 {
		t.Fatalf("releases = %v, %d GETs", row["releases"], h.routerGets())
	}
}

// roll --to-sha256: the same mapping, cross-checked with what the member
// prepared.

func (h *harness) rollPointer(t *testing.T, version string) {
	h.f.pointers["stable"] = floorSign(t, floorPointer(floorRelease(version, newSHA), "stable", nil))
}

func TestFloorRollMapsItsSHA(t *testing.T) {
	h := newFloorHarness(t, true)
	h.rollPointer(t, "v0.35.0")
	row := h.drained(t, h.floor("roll", "v0.35.0"))
	if !sameValue(row["releases"], map[string]any{newSHA: "v0.35.0"}) || h.routerGets() != 1 {
		t.Fatalf("releases = %v, %d GETs", row["releases"], h.routerGets())
	}
}

func TestFloorRollBelowFloorBySHAUsesDR4(t *testing.T) {
	h := newFloorHarness(t, true)
	h.rollPointer(t, "v0.34.0")
	h.refused(t, h.floor("roll", "v0.34.0"), Text("floor_version", "release", "v0.34.0"))
}

func TestFloorRollPreparedReleaseMustMatchTheMapping(t *testing.T) {
	h := newFloorHarness(t, true)
	h.rollPointer(t, "v0.35.1")
	h.shaError(t, h.floor("roll", "v0.35.0"), newSHA,
		Text("release_mismatch", "prepared", "v0.35.0", "release", "v0.35.1"))
}

func TestFloorRollUnmappedSHARefuses(t *testing.T) {
	h := newFloorHarness(t, true)
	h.shaError(t, h.floor("roll", "v0.35.0"), newSHA,
		Text("release_unknown", "channels", "stable", "platform", "linux-arm64"))
}

// rollRelease is the mapping Task 7's roll calls: the release the signed
// pointers name for sha, which must be the release prepare reported.
func TestRollRelease(t *testing.T) {
	h := newFloorHarness(t, true)
	h.rollPointer(t, "v0.35.1")
	e := h.journaled()
	if v, err := e.rollRelease(context.Background(), newSHA, "v0.35.1"); err != nil || v != "v0.35.1" {
		t.Fatalf("rollRelease = %q, %v", v, err)
	}
	_, err := e.rollRelease(context.Background(), newSHA, "v0.35.0")
	var r Refusal
	if !errors.As(err, &r) || r.Key != "release_mismatch" || r.Error() != Text("release_mismatch", "prepared", "v0.35.0", "release", "v0.35.1") {
		t.Fatalf("err = %v, want release_mismatch", err)
	}
}

// The enforced generations floor (Task 13; ruling A, 2026-11-17): while
// generations_floor is set, a candidate release below it, or a present
// edges file without replica-generations-1, refuses the transaction with
// floor_generations and journals floor-error. It is never DR-4, so a
// lock-free member is refused too.

const generationsCap = "replica-generations-1"

// newGenerationsHarness is newFloorHarness with generations_floor v0.39.0,
// every box publishing replica-generations-1, and the template pinned at
// v0.39.0: a floor every check meets.
func newGenerationsHarness(t *testing.T, withKey bool) *harness {
	t.Helper()
	h := newFloorHarness(t, withKey)
	floor := "v0.39.0"
	h.c.GenerationsFloor = &floor
	h.f.c = h.c
	h.f.templateRelease = "v0.39.0"
	h.capabilities(func(string) []any { return []any{"lifetimes-1", generationsCap} })
	return h
}

// capabilities sets each edges file's capabilities by box ref (nil leaves
// the key out).
func (h *harness) capabilities(caps func(box string) []any) {
	h.f.wrap = func(op string, args map[string]any, r any, err error) (any, error) {
		e, ok := r.(map[string]any)
		if op != "edges" || err != nil || !ok {
			return r, err
		}
		box, _ := args["box_ref"].(string)
		if c := caps(box); c != nil {
			e["capabilities"] = c
		} else {
			delete(e, "capabilities")
		}
		return e, nil
	}
}

// generationsRefused: Floor refused with floor_generations, said reason,
// journaled it among the floor-error row's errors, and chose no rule.
func (h *harness) generationsRefused(t *testing.T, r floorRun, reason string) {
	t.Helper()
	var ref Refusal
	if !errors.As(r.err, &ref) || ref.Key != "floor_generations" || r.rule != "" {
		t.Fatalf("Floor = %q, %v; want the floor_generations refusal", r.rule, r.err)
	}
	out := h.out.String()
	if strings.Contains(out, Text("rule_dr4")) || strings.Contains(out, Text("rule_drain")) {
		t.Fatalf("a rule was said: %q", out)
	}
	if !strings.Contains(out, Text("line", "phase", "floor", "detail", reason)) {
		t.Fatalf("output %q lacks %q", out, reason)
	}
	if r.row(t, "floor") != nil {
		t.Fatal("a floor row was journaled")
	}
	row := r.row(t, "floor-error")
	if row == nil || !containsValue(row["errors"], reason) || row["generations_floor"] != *h.c.GenerationsFloor {
		t.Fatalf("floor-error row = %v, want %q among its errors", row, reason)
	}
	if _, ok := row["reasons"].([]any); !ok {
		t.Fatalf("floor-error row has no reasons list: %v", row)
	}
}

func TestFloorRefusesBelowGenerationsFloor(t *testing.T) {
	// A roll to a release at or above ha_floor but below generations_floor.
	h := newGenerationsHarness(t, false)
	h.generationsRefused(t, h.floor("roll", "v0.38.0"), Text("floor_generations_version", "release", "v0.38.0"))
	// Below both floors: today's DR-4, now refused.
	h = newGenerationsHarness(t, false)
	h.generationsRefused(t, h.floor("roll", "v0.34.0"), Text("floor_generations_version", "release", "v0.34.0"))
	// The release the signed pointers map the roll's SHA to.
	h = newGenerationsHarness(t, true)
	h.rollPointer(t, "v0.38.0")
	h.generationsRefused(t, h.floor("roll", "v0.38.0"), Text("floor_generations_version", "release", "v0.38.0"))
	// A replacement boots the pinned template's release.
	h = newGenerationsHarness(t, false)
	h.f.templateRelease = "v0.38.0"
	h.generationsRefused(t, h.floor("replace", ""), Text("floor_generations_template", "release", "v0.38.0"))
	h = newGenerationsHarness(t, true)
	h.f.templateRelease = floorCurrent // v0.35.1
	h.generationsRefused(t, h.floor("replace", ""),
		Text("floor_generations_template_sha", "sha", floorCurrent, "release", "v0.35.1"))
	// generations_floor needs the floor config it is read with.
	h = newGenerationsHarness(t, false)
	h.c.HAFloor = nil
	h.f.c = h.c
	h.generationsRefused(t, h.floor("remove", ""), Text("floor_config"))
	if len(h.f.ops()) != 0 {
		t.Fatalf("calls %v without a floor config", h.f.ops())
	}
	// At the floor, every box capable: the floor drains and records it.
	h = newGenerationsHarness(t, false)
	row := h.drained(t, h.floor("roll", "v0.39.0"))
	if row["generations_floor"] != "v0.39.0" {
		t.Fatalf("floor row generations_floor = %v", row["generations_floor"])
	}
	h = newGenerationsHarness(t, false)
	h.drained(t, h.floor("replace", ""))
}

// A lock-free member's roll to a release below generations_floor stops
// at prepare, before any group write, and never reaches DR-4.
func TestRollRefusesBelowGenerationsFloor(t *testing.T) {
	h := newHarnessWith(t, stateRoot(t), 2, func(c *Config) {
		floor := "v0.39.0"
		c.GenerationsFloor = &floor
	})
	h.f.version = "v0.38.0"
	if err := h.runRoll(); refusalKey(err) != "floor_generations" {
		t.Fatalf("roll = %v", err)
	}
	if !reflect.DeepEqual(h.f.writes, []string{"prepare"}) {
		t.Fatalf("writes %v", h.f.writes)
	}
	reason := Text("floor_generations_version", "release", "v0.38.0")
	row, _ := h.txJournal(h.onlyTx()).Last("floor-error", nil)
	if row == nil || !containsValue(row["errors"], reason) || row["generations_floor"] != "v0.39.0" {
		t.Fatalf("floor-error row = %v", row)
	}
	if !strings.Contains(h.out.String(), reason) || strings.Contains(h.out.String(), Text("rule_dr4")) {
		t.Fatalf("output %q", h.out.String())
	}
}

func TestFloorRefusesMemberWithoutGenerationsCapability(t *testing.T) {
	for name, caps := range map[string][]any{
		"other capabilities": {"lifetimes-1", "region-ha-1"},
		"no capabilities":    nil,
		"empty list":         {},
	} {
		for _, box := range []string{ref(fakePeer), ref(fakeIID), "adi"} {
			for _, kind := range []string{"replace", "remove", "roll"} {
				t.Run(name+"/"+box+"/"+kind, func(t *testing.T) {
					h := newGenerationsHarness(t, false)
					h.capabilities(func(b string) []any {
						if b == box {
							return caps
						}
						return []any{generationsCap}
					})
					h.generationsRefused(t, h.floor(kind, "v0.39.0"), Text("floor_generations_box", "box", box))
				})
			}
		}
	}
	// A capabilities value that is not a list of strings lacks it.
	h := newGenerationsHarness(t, false)
	h.f.wrap = func(op string, args map[string]any, r any, err error) (any, error) {
		if e, ok := r.(map[string]any); ok && op == "edges" && args["box_ref"] == "adi" {
			e["capabilities"] = generationsCap
		}
		return r, err
	}
	h.generationsRefused(t, h.floor("replace", ""), Text("floor_generations_box", "box", "adi"))
	// A box below both floors (no ha_handover, no capability) is refused,
	// not DR-4.
	h = newGenerationsHarness(t, false)
	h.f.haHandover[ref(fakePeer)] = nil
	h.capabilities(func(b string) []any {
		if b == ref(fakePeer) {
			return nil
		}
		return []any{generationsCap}
	})
	r := h.floor("replace", "")
	h.generationsRefused(t, r, Text("floor_generations_box", "box", ref(fakePeer)))
	if !containsValue(r.row(t, "floor-error")["reasons"], Text("floor_box", "box", ref(fakePeer))) {
		t.Fatalf("floor-error reasons = %v", r.row(t, "floor-error")["reasons"])
	}
}

// A declared fixed box with no edges file is a generations refusal while
// generations_floor is set (Fable branch review P2-3): its release and
// capabilities are unknown, so it is refused, never DR-4 only. The DR-4
// reason stays among the row's reasons.
func TestFloorGenerationsRefusesDeclaredFixedBoxWithoutAFile(t *testing.T) {
	for _, kind := range []string{"replace", "remove", "roll"} {
		t.Run(kind, func(t *testing.T) {
			h := newGenerationsHarness(t, false)
			h.c.FixedBoxes = []string{"adi", "tito"}
			h.f.c = h.c
			reason := Text("floor_fixed_missing", "box", "tito")
			r := h.floor(kind, "v0.39.0")
			h.generationsRefused(t, r, reason)
			if !containsValue(r.row(t, "floor-error")["reasons"], reason) {
				t.Fatalf("floor-error reasons = %v", r.row(t, "floor-error")["reasons"])
			}
		})
	}
	// Unset, the same box is DR-4 as before (TestFloorDeclaredFixedBoxWithoutAFile).
	h := newFloorHarness(t, false)
	h.c.FixedBoxes = []string{"adi", "tito"}
	h.refused(t, h.floor("replace", ""), Text("floor_fixed_missing", "box", "tito"))
}

// Unset, the generations floor reads nothing new and records nothing:
// boxes without replica-generations-1 still drain.
func TestFloorGenerationsFloorUnset(t *testing.T) {
	h := newFloorHarness(t, false)
	r := h.floor("roll", "v0.35.0")
	row := h.drained(t, r)
	if _, ok := row["generations_floor"]; ok {
		t.Fatalf("floor row = %v, want no generations_floor", row)
	}
	h = newFloorHarness(t, false)
	h.f.templateRelease = "v0.34.9"
	r = h.floor("replace", "")
	h.refused(t, r, Text("floor_template", "release", "v0.34.9"))
	if _, ok := r.row(t, "floor")["generations_floor"]; ok {
		t.Fatal("a DR-4 floor row names generations_floor")
	}
}

// Fix round 1 (Astra R1): the generations floor at admission, on resume,
// and before min_release.

// newGenerationsHeldHarness is newHeldHarness with generations_floor at
// the held release, every box publishing replica-generations-1 unless
// lacks says otherwise for its box ref.
func newGenerationsHeldHarness(t *testing.T, lacks func(box string) bool) *harness {
	t.Helper()
	h := newHeldHarness(t, 2, func(c *Config) {
		floor := "v0.35.0"
		c.GenerationsFloor = &floor
	})
	h.capabilities(func(box string) []any {
		if lacks != nil && lacks(box) {
			return []any{"lifetimes-1"}
		}
		return []any{"lifetimes-1", generationsCap}
	})
	return h
}

// mustGenerationsRow: transaction tx's journal has a floor-error row
// naming generations_floor with reason among its errors.
func (h *harness) mustGenerationsRow(t *testing.T, tx, reason string) {
	t.Helper()
	row, _ := h.txJournal(tx).Last("floor-error", nil)
	if row == nil || !containsValue(row["errors"], reason) || row["generations_floor"] == nil {
		t.Fatalf("floor-error row = %v, want %q", row, reason)
	}
	if !strings.Contains(h.out.String(), Text("line", "phase", "floor", "detail", reason)) {
		t.Fatalf("output %q lacks %q", h.out.String(), reason)
	}
}

// A rolled member whose new binary's fresh edges file lacks the
// capability is refused before ExitStandby; rollback still returns it.
func TestRollRefusesRolledMemberWithoutGenerationsCapability(t *testing.T) {
	var h *harness
	h = newGenerationsHeldHarness(t, func(box string) bool {
		return box == ref(fakeIID) && h.f.boxes[fakeIID]["binary_sha256"] == newSHA
	})
	if err := h.heldRoll(); refusalKey(err) != "floor_generations" {
		t.Fatalf("roll = %v\n%s", err, h.out.String())
	}
	if countOf(h.f.writes, "apply") != 1 || countOf(h.f.writes, "exit") != 0 {
		t.Fatalf("writes %v", h.f.writes)
	}
	if h.f.states[fakeIID] != "Standby" || h.activeTx() != "t6-roll" {
		t.Fatalf("state %s active %q", h.f.states[fakeIID], h.activeTx())
	}
	h.mustGenerationsRow(t, "t6-roll", Text("floor_generations_box", "box", ref(fakeIID)))
	if _, ok := h.txJournal("t6-roll").Last("exit-intent", nil); ok {
		t.Fatal("an exit intent was journaled")
	}
	// resume refuses again; rollback restores the capable old binary.
	if err := h.resume(); refusalKey(err) != "floor_generations" || countOf(h.f.writes, "exit") != 0 {
		t.Fatalf("resume = %v, writes %v", err, h.f.writes)
	}
	if err := h.rollbackMember(); err != nil {
		t.Fatalf("rollback: %v\n%s", err, h.out.String())
	}
	if h.f.states[fakeIID] != "InService" || h.f.boxes[fakeIID]["binary_sha256"] != oldSHA || h.activeTx() != "" {
		t.Fatalf("state %s binary %v active %q", h.f.states[fakeIID], h.f.boxes[fakeIID]["binary_sha256"], h.activeTx())
	}
}

// A replacement whose fresh edges file lacks the capability is never
// admitted; the transaction stays open.
func TestDepartRefusesReplacementWithoutGenerationsCapability(t *testing.T) {
	h := newGenerationsHeldHarness(t, func(box string) bool { return box == ref(replacementIID) })
	if err := h.depart("replace", heldTx); refusalKey(err) != "floor_generations" {
		t.Fatalf("depart = %v\n%s", err, h.out.String())
	}
	if _, ok := h.txJournal(heldTx).Last("replacement-admitted", nil); ok {
		t.Fatal("the replacement was admitted")
	}
	if h.activeTx() != heldTx {
		t.Fatalf("active %q", h.activeTx())
	}
	h.mustGenerationsRow(t, heldTx, Text("floor_generations_box", "box", ref(replacementIID)))
	if err := h.resume(); refusalKey(err) != "floor_generations" {
		t.Fatalf("resume = %v", err)
	}
}

// Unset, a replacement and a rolled member without the capability are
// admitted as today.
func TestGenerationsFloorUnsetAdmitsWithoutCapability(t *testing.T) {
	h := newHeldHarness(t, 2, nil)
	if err := h.heldRoll(); err != nil {
		t.Fatalf("roll: %v", err)
	}
	h = newHeldHarness(t, 2, nil)
	if err := h.depart("replace", heldTx); err != nil {
		t.Fatalf("replace: %v", err)
	}
}

// Resume re-reads the population after a floor row: a fixed forwarder
// that stopped publishing the capability, or an edges file that cannot be
// read, refuses before any further write, from Standby too.
func TestResumeRechecksGenerationsFloor(t *testing.T) {
	type cut struct {
		name string
		run  func(h *harness) error
		at   int // the write the process dies after
	}
	cuts := []cut{
		{"roll after enter", func(h *harness) error { return h.heldRoll() }, 3},
		{"roll after minimum", func(h *harness) error { return h.heldRoll() }, 2},
		{"replace after enter", func(h *harness) error { return h.depart("replace", heldTx) }, 2},
	}
	for _, c := range cuts {
		for _, change := range []string{"capability", "unreadable", "listing"} {
			t.Run(c.name+"/"+change, func(t *testing.T) {
				lost := false
				h := newGenerationsHeldHarness(t, func(box string) bool { return lost && box == "adi" })
				h.f.fault, h.f.faultAt = "death", c.at
				if !expectDeath(t, func() { c.run(h) }) {
					t.Fatal("no death")
				}
				tx := h.activeTx()
				if _, ok := h.txJournal(tx).Last("floor", nil); !ok {
					t.Fatal("no floor row before the cut")
				}
				writes := append([]string(nil), h.f.writes...)
				state := h.f.states[fakeIID]
				reason := Text("floor_generations_box", "box", "adi")
				switch change {
				case "capability":
					lost = true
				case "unreadable", "listing":
					caps := h.f.wrap
					h.f.wrap = func(op string, args map[string]any, r any, err error) (any, error) {
						if change == "unreadable" && op == "edges" && args["box_ref"] == "adi" {
							return nil, Uncertain{Key: "api"}
						}
						return caps(op, args, r, err)
					}
					h.f.before = func(op string, args map[string]any) error {
						if change == "listing" && op == "edges_list" {
							return Uncertain{Key: "api"}
						}
						return nil
					}
					reason = Text("floor_unreadable", "key", "control/edges/adi.json")
					if change == "listing" {
						reason = Text("api")
					}
				}
				if err := h.resume(); refusalKey(err) != "floor_generations" {
					t.Fatalf("resume = %v\n%s", err, h.out.String())
				}
				if !reflect.DeepEqual(h.f.writes, writes) || h.f.states[fakeIID] != state || h.activeTx() != tx {
					t.Fatalf("writes %v (were %v) state %s (was %s)", h.f.writes, writes, h.f.states[fakeIID], state)
				}
				h.mustGenerationsRow(t, tx, reason)
			})
		}
	}
	// With the population capable again, resume finishes the roll.
	lost := false
	h := newGenerationsHeldHarness(t, func(box string) bool { return lost && box == "adi" })
	h.f.fault, h.f.faultAt = "death", 3
	if !expectDeath(t, func() { h.heldRoll() }) {
		t.Fatal("no death")
	}
	if err := h.resume(); err != nil || h.activeTx() != "" || h.f.states[fakeIID] != "InService" {
		t.Fatalf("resume = %v active %q state %s", err, h.activeTx(), h.f.states[fakeIID])
	}
}

// A candidate below both generations_floor and min_release is the
// generations refusal, with its floor-error row.
func TestRollBelowGenerationsFloorAndMinRelease(t *testing.T) {
	h := newHarnessWith(t, stateRoot(t), 2, func(c *Config) {
		floor := "v0.39.0"
		c.GenerationsFloor = &floor
	})
	h.f.version = "v0.33.0" // below min_release v0.34.0 too
	if err := h.runRoll(); refusalKey(err) != "floor_generations" {
		t.Fatalf("roll = %v", err)
	}
	if !reflect.DeepEqual(h.f.writes, []string{"prepare"}) {
		t.Fatalf("writes %v", h.f.writes)
	}
	h.mustGenerationsRow(t, h.onlyTx(), Text("floor_generations_version", "release", "v0.33.0"))
}
