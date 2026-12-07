//go:build linux || darwin

package grouproll

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// refusalsOf is the plan log's done.refusals.
func refusalsOf(t *testing.T, j *Journal) []string {
	t.Helper()
	done, ok := j.Last("done", nil)
	if !ok {
		t.Fatal("plan log has no done row")
	}
	var out []string
	for _, r := range done["refusals"].([]any) {
		out = append(out, r.(string))
	}
	return out
}

func hasRefusal(rs []string, key string) bool {
	for _, r := range rs {
		if r == Text(key) {
			return true
		}
	}
	return false
}

// test_plan (RollArgvTests): a ready group plans clean, journals into one
// plan log and changes nothing.
func TestPlanReady(t *testing.T) {
	h := newHarness(t, 2)
	ok, err := h.plan(fakeIID, newSHA)
	if err != nil || !ok {
		t.Fatalf("plan = %v, %v\n%s", ok, err, h.out.String())
	}
	if got := h.f.ops()[:2]; !reflect.DeepEqual(got, []string{"caller", "group"}) {
		t.Fatalf("first calls = %v, want the caller identity, then the group", got)
	}
	if len(h.f.writes) != 0 {
		t.Fatalf("writes = %v", h.f.writes)
	}
	j := h.planLog()
	if rs := refusalsOf(t, j); len(rs) != 0 {
		t.Fatalf("refusals = %v", rs)
	}
	begin := j.Rows()[0]
	for k, want := range map[string]any{"attended_by": "test operator", "command": "plan",
		"caller_user_id": h.f.userID, "format": int64(2)} {
		if begin[k] != want {
			t.Errorf("begin %s = %v, want %v", k, begin[k], want)
		}
	}
	if !sameValue(begin["config"], h.c.Map()) {
		t.Errorf("begin config = %v", begin["config"])
	}
	if _, ok := begin["at_ms"].(int64); !ok {
		t.Errorf("begin at_ms = %#v, want integer milliseconds", begin["at_ms"])
	}
	out := h.out.String()
	for _, line := range []string{
		Text("line", "phase", "state", "detail", h.state.Directory()),
		Text("line", "phase", "plan", "detail", Text("sequence")),
		Text("line", "phase", "journal", "detail", j.Path()),
	} {
		if !strings.Contains(out, line+"\n") {
			t.Errorf("output lacks %q:\n%s", line, out)
		}
	}
	if strings.Contains(out, "refused") {
		t.Errorf("output names a refusal:\n%s", out)
	}
	if id, err := h.state.ActiveID(); err != nil || id != "" {
		t.Fatalf("plan opened a transaction: %q %v", id, err)
	}
	// Every member's readiness was read and journaled.
	for _, m := range []string{fakeIID, fakePeer} {
		if _, ok := j.Last("readiness", map[string]any{"iid": m}); !ok {
			t.Errorf("no readiness row for %s", m)
		}
	}
}

// test_plan_collects_refusals_without_mutation.
func TestPlanCollectsRefusalsWithoutMutation(t *testing.T) {
	h := newHarness(t, 2)
	h.f.minimum = 1
	h.f.online = false
	h.f.tg[fakePeer] = "unhealthy"
	ok, err := h.plan(fakeIID, newSHA)
	if err != nil || ok {
		t.Fatalf("plan = %v, %v", ok, err)
	}
	if len(h.f.writes) != 0 {
		t.Fatalf("writes = %v", h.f.writes)
	}
	out := h.out.String()
	for _, key := range []string{"offline", "shape", "peer"} {
		line := Text("line", "phase", "refused", "detail", Text(key))
		if strings.Count(out, line+"\n") != 1 {
			t.Errorf("output names %q %d times, want once:\n%s", key, strings.Count(out, line), out)
		}
	}
	rs := refusalsOf(t, h.planLog())
	// Two members offline: the log keeps every refusal, the output each once.
	n := 0
	for _, r := range rs {
		if r == Text("offline") {
			n++
		}
	}
	if n != 2 {
		t.Errorf("log has %d offline refusals, want 2: %v", n, rs)
	}
}

func TestPlanRefusals(t *testing.T) {
	cases := []struct {
		name  string
		iid   string
		sha   string
		setup func(h *harness)
		want  []string
	}{
		{"bad member", "i-xyz", newSHA, nil, []string{"config_invalid", "shape"}},
		{"bad sha", fakeIID, "abc", nil, []string{"config_invalid"}},
		{"active", fakeIID, newSHA, func(h *harness) {
			h.withLock(func() {
				j, err := h.state.Create(Header{Transaction: "t1", IID: fakeIID, New: newSHA, AttendedBy: "x"})
				if err != nil {
					h.t.Fatal(err)
				}
				j.Close()
			})
		}, []string{"active"}},
		{"blocked", fakeIID, newSHA, func(h *harness) {
			h.withLock(func() {
				if err := h.state.Write(h.state.DivergencePath(), map[string]any{"v": 1}); err != nil {
					h.t.Fatal(err)
				}
			})
		}, []string{"blocked"}},
		// The script's plan reported a missing observation as record; the
		// verb says observation, as its preflight does.
		{"no observation", fakeIID, newSHA, func(h *harness) {
			if err := os.Remove(h.state.ObservationPath()); err != nil {
				h.t.Fatal(err)
			}
		}, []string{"observation"}},
		{"other observation", fakeIID, newSHA, func(h *harness) {
			h.withLock(func() {
				if err := h.state.Write(h.state.ObservationPath(), map[string]any{"v": 1, "group_arn": h.c.GroupARN,
					"hook": h.c.Hook, "template": map[string]any{"Version": "2"}, "documented_no_hook": true}); err != nil {
					h.t.Fatal(err)
				}
			})
		}, []string{"observation"}},
		{"hook", fakeIID, newSHA, func(h *harness) { h.f.hookTimeout = 300 }, []string{"hook"}},
		// A failed hook read is the api refusal, and the comparison with
		// nothing is the hook refusal too, as the script's plan reports.
		{"hook read", fakeIID, newSHA, func(h *harness) {
			h.f.before = func(op string, _ map[string]any) error {
				if op == "hooks" {
					return Uncertain{Key: "api"}
				}
				return nil
			}
		}, []string{"api", "hook"}},
		{"permit present", fakeIID, newSHA, func(h *harness) {
			h.f.presentPermit(fakeIID, "other", "apply")
		}, []string{"permit"}},
		{"already on the artifact", fakeIID, oldSHA, nil, []string{"process"}},
		{"member not in group", "i-0aaaaaaaaaaaaaaa0", newSHA, nil, []string{"shape"}},
		{"group read", fakeIID, newSHA, func(h *harness) {
			h.f.before = func(op string, _ map[string]any) error {
				if op == "group" {
					return Uncertain{Key: "api"}
				}
				return nil
			}
		}, []string{"api"}},
		{"scope", fakeIID, newSHA, func(h *harness) {
			h.f.wrap = func(op string, _ map[string]any, r any, err error) (any, error) {
				if op == "group" {
					g := r.(GroupView)
					g.Deployment = "other"
					return g, err
				}
				return r, err
			}
		}, []string{"scope"}},
		{"edges outage", fakeIID, newSHA, func(h *harness) { h.f.outage = true }, []string{"api"}},
		{"plugin missing", fakeIID, newSHA, func(h *harness) {
			h.f.before = func(op string, _ map[string]any) error {
				if op == "session" {
					return Refusal{Key: "plugin_missing"}
				}
				return nil
			}
		}, []string{"plugin_missing"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, 2)
			if tc.setup != nil {
				tc.setup(h)
			}
			ok, err := h.plan(tc.iid, tc.sha)
			if err != nil || ok {
				t.Fatalf("plan = %v, %v\n%s", ok, err, h.out.String())
			}
			rs := refusalsOf(t, h.planLog())
			seen := map[string]bool{}
			for _, r := range rs {
				seen[r] = true
			}
			want := map[string]bool{}
			for _, k := range tc.want {
				want[Text(k)] = true
			}
			if !reflect.DeepEqual(seen, want) {
				t.Fatalf("refusals = %v, want %v", rs, tc.want)
			}
			if len(h.f.writes) != 0 {
				t.Fatalf("writes = %v", h.f.writes)
			}
		})
	}
}

func TestPlanNeedsTheLock(t *testing.T) {
	h := newHarness(t, 2)
	ok, err := h.engine().Plan(context.Background(), fakeIID, newSHA)
	if ok || refusalKey(err) != "busy" || len(h.f.calls) != 0 {
		t.Fatalf("plan without the lock = %v, %v, calls %v", ok, err, h.f.calls)
	}
}

// An expired SSO token fails the first call (Review Focus 4): the plan
// refuses with the api text, writes no plan log and reads no group.
func TestPlanCallerIdentityFails(t *testing.T) {
	h := newHarness(t, 2)
	h.f.before = func(op string, _ map[string]any) error {
		if op == "caller" {
			return Uncertain{Key: "api"}
		}
		return nil
	}
	ok, err := h.plan(fakeIID, newSHA)
	var u Uncertain
	if ok || !errors.As(err, &u) || u.Key != "api" {
		t.Fatalf("plan = %v, %v", ok, err)
	}
	if got := h.f.ops(); !reflect.DeepEqual(got, []string{"caller"}) {
		t.Fatalf("calls = %v", got)
	}
	logs, _ := filepath.Glob(filepath.Join(h.state.Directory(), "plan-*.log"))
	if len(logs) != 0 {
		t.Fatalf("plan logs = %v", logs)
	}
}

func TestPlanCancelled(t *testing.T) {
	h := newHarness(t, 2)
	ctx, cancel := context.WithCancel(context.Background())
	h.f.before = func(op string, _ map[string]any) error {
		if op == "hooks" {
			cancel()
			return context.Canceled
		}
		return nil
	}
	var ok bool
	var err error
	h.withLock(func() { ok, err = h.engine().Plan(ctx, fakeIID, newSHA) })
	if ok || !errors.Is(err, context.Canceled) {
		t.Fatalf("plan = %v, %v", ok, err)
	}
	if n := len(h.f.calls); h.f.calls[n-1].Op != "hooks" {
		t.Fatalf("plan went on after Ctrl-C: %v", h.f.ops())
	}
}

// Every provider and box call is an intent before and a response after,
// with integer millisecond times, as Operator.call journals them.
func TestPlanJournalsEveryCall(t *testing.T) {
	h := newHarness(t, 2)
	h.f.before = func(op string, _ map[string]any) error {
		h.f.sleep(1500 * time.Millisecond)
		return nil
	}
	if ok, err := h.plan(fakeIID, newSHA); err != nil || !ok {
		t.Fatalf("plan = %v, %v\n%s", ok, err, h.out.String())
	}
	j := h.planLog()
	rows := j.Rows()
	intents, sessions := 0, int64(0)
	for i, r := range rows {
		for k, v := range r {
			if k == "at_ms" || k == "received_at" || k == "observed" {
				if _, ok := v.(int64); !ok {
					t.Fatalf("row %d %s = %#v, want integer milliseconds", i, k, v)
				}
			}
		}
		if r["kind"] != "intent" {
			continue
		}
		intents++
		next := rows[i+1]
		if next["kind"] != "response" || next["intent"] != r["seq"] || next["op"] != r["op"] {
			t.Fatalf("intent %v is followed by %v", r, next)
		}
		if r["op"] == "session" {
			sessions++
			if r["session"] != sessions {
				t.Fatalf("session intent %v numbered %v, want %d", r["seq"], r["session"], sessions)
			}
			if _, ok := next["session_id"]; !ok {
				t.Fatalf("session response lacks session_id: %v", next)
			}
		} else if v, ok := r["session"]; !ok || v != nil {
			t.Fatalf("non-session intent has session %v", r)
		}
		if next["received_at"].(int64) < r["at_ms"].(int64) {
			t.Fatalf("response before its intent: %v %v", r, next)
		}
	}
	// group, hooks, then per member online, status, edges, status, and
	// the targets per target group.
	if intents != 2+2*4+2 {
		t.Fatalf("intents = %d, ops %v", intents, h.f.ops())
	}
	snap, ok := j.Last("snapshot", nil)
	if !ok {
		t.Fatal("no snapshot row")
	}
	g := snap["group"].(map[string]any)
	if g["members"].(map[string]any)[fakeIID] != "InService" || g["phases"].(map[string]any)[fakeIID] != "Serving" ||
		g["healthy"].(map[string]any)[fakeIID] != true || len(g["targets"].([]any)) != 2 {
		t.Fatalf("snapshot group = %v", g)
	}
}

// #1762: plan reports what the roll refuses for the candidate's release:
// below generations_floor (floor_generations_version, before min_release,
// as prepare orders them) or below min_release (release_floor), mapped
// through the signed pointers as the floor step maps it.
func TestPlanReportsTheReleaseFloors(t *testing.T) {
	for _, c := range []struct {
		name, release, min string
		want               []string
	}{
		{"below both", "v0.38.0", "v0.39.0", []string{Text("floor_generations_version", "release", "v0.38.0")}},
		{"below min_release", "v0.39.0", "v0.40.0", []string{Text("release_floor")}},
		{"meets both", "v0.39.0", "v0.39.0", []string{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newGenerationsHarness(t, true)
			h.c.MinRelease = c.min
			h.f.c = h.c
			h.rollPointer(t, c.release)
			ok, err := h.plan(fakeIID, newSHA)
			if err != nil {
				t.Fatalf("plan = %v, %v\n%s", ok, err, h.out.String())
			}
			if rs := refusalsOf(t, h.planLog()); !slices.Equal(rs, c.want) || ok != (len(c.want) == 0) {
				t.Fatalf("plan ok %v, refusals %v; want %v", ok, rs, c.want)
			}
		})
	}
}

// Plan maps the release only where the roll's floor step does (a release
// key, and ha_floor, data_bucket and data_prefix set): there a mapping
// failure refuses, as it refuses the roll. Elsewhere plan reads no pointer
// and refuses nothing for the release; prepare checks the release the
// member reports (rounds 1 and 2, Astra and Fable).
func TestPlanReleaseMappingOnlyWhereTheRollMaps(t *testing.T) {
	t.Run("floor step maps", func(t *testing.T) {
		h := newGenerationsHarness(t, true) // no pointer names newSHA
		ok, err := h.plan(fakeIID, newSHA)
		rs := refusalsOf(t, h.planLog())
		want := Text("release_unknown", "channels", "stable", "platform", "linux-arm64")
		if err != nil || ok || !slices.Equal(rs, []string{want}) {
			t.Fatalf("plan = %v, %v, refusals %v; want [%s]", ok, err, rs, want)
		}
	})
	for name, setup := range map[string]func(h *harness){
		"no ha_floor": func(h *harness) { h.c.HAFloor = nil },
		"no key":      func(h *harness) { h.c.ReleasePublicKey = nil },
	} {
		t.Run(name, func(t *testing.T) {
			h := newFloorHarness(t, true)
			h.rollPointer(t, "v0.30.0") // below min_release, were it read
			h.c.MinRelease = "v0.35.0"
			setup(h)
			h.f.c = h.c
			ok, err := h.plan(fakeIID, newSHA)
			if rs := refusalsOf(t, h.planLog()); err != nil || !ok || len(rs) != 0 || h.routerGets() != 0 {
				t.Fatalf("plan = %v, %v, refusals %v, pointer reads %d; want ready with none", ok, err, rs, h.routerGets())
			}
		})
	}
	t.Run("generations_floor without the floor config", func(t *testing.T) {
		h := newGenerationsHarness(t, true)
		h.c.DataPrefix = nil
		h.f.c = h.c
		ok, err := h.plan(fakeIID, newSHA)
		if rs := refusalsOf(t, h.planLog()); err != nil || ok || !slices.Equal(rs, []string{Text("floor_config")}) {
			t.Fatalf("plan = %v, %v, refusals %v; want [floor_config]", ok, err, rs)
		}
	})
}
