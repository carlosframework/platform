//go:build linux || darwin

package grouproll

import (
	"reflect"
	"testing"
)

// repinned pins the fake group to fakeTemplate's version 2: the harness's
// observation still names version 1.
func repinned(h *harness) {
	p := copyArgs(fakeTemplate)
	p["Version"] = "2"
	h.f.pinned = p
}

func templateDataReads(h *harness) []any {
	var vs []any
	for _, r := range h.planLog().Rows() {
		if r["kind"] == "intent" && r["op"] == "template_data" {
			vs = append(vs, r["args"].(map[string]any)["template"].(map[string]any)["Version"])
		}
	}
	return vs
}

// V19 (spec §7.1): after a re-pin that changed only user data, the
// observation for the old version carries, proved by reading both
// versions; plan is clean and both reads are journaled.
func TestObservationCarriesUserDataOnlyRepin(t *testing.T) {
	h := newHarness(t, 2)
	repinned(h)
	ok, err := h.plan(fakeIID, newSHA)
	if err != nil || !ok {
		t.Fatalf("plan = %v, %v; refusals %v", ok, err, refusalsOf(t, h.planLog()))
	}
	if got := templateDataReads(h); !reflect.DeepEqual(got, []any{"1", "2"}) {
		t.Fatalf("template_data reads %v, want the observation's version then the pinned one", got)
	}
	// The same template, unchanged: no extra read.
	h = newHarness(t, 2)
	if ok, err := h.plan(fakeIID, newSHA); err != nil || !ok || len(templateDataReads(h)) != 0 {
		t.Fatalf("exact template: %v, %v, reads %v", ok, err, templateDataReads(h))
	}
}

// Anything but user data differing refuses observation, as before.
func TestObservationCarryRefusals(t *testing.T) {
	cases := []struct {
		name  string
		setup func(h *harness)
		reads int
	}{
		{"other AMI", func(h *harness) {
			repinned(h)
			h.f.templateData = map[string]map[string]any{"2": {"ImageId": "ami-other", "InstanceType": "t4g.small"}}
		}, 2},
		{"extra field", func(h *harness) {
			repinned(h)
			h.f.templateData = map[string]map[string]any{"2": {"ImageId": "ami-0123", "InstanceType": "t4g.small", "KeyName": "k"}}
		}, 2},
		{"other template id", func(h *harness) {
			p := copyArgs(fakeTemplate)
			p["Version"], p["LaunchTemplateId"] = "2", "lt-0fedcba9876543210"
			h.f.pinned = p
		}, 0},
		{"other template name", func(h *harness) {
			p := copyArgs(fakeTemplate)
			p["Version"], p["LaunchTemplateName"] = "2", "other-group"
			h.f.pinned = p
		}, 0},
		{"record for another hook", func(h *harness) {
			repinned(h)
			h.withLock(func() {
				if err := h.state.Write(h.state.ObservationPath(), map[string]any{"v": 1, "group_arn": h.c.GroupARN,
					"hook": "other-hook", "template": copyArgs(fakeTemplate), "documented_no_hook": true}); err != nil {
					h.t.Fatal(err)
				}
			})
		}, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := newHarness(t, 2)
			c.setup(h)
			ok, err := h.plan(fakeIID, newSHA)
			if err != nil || ok {
				t.Fatalf("plan = %v, %v", ok, err)
			}
			if rs := refusalsOf(t, h.planLog()); !reflect.DeepEqual(rs, []string{Text("observation")}) {
				t.Fatalf("refusals %v, want observation only", rs)
			}
			if n := len(templateDataReads(h)); n != c.reads {
				t.Fatalf("template_data reads %d, want %d", n, c.reads)
			}
		})
	}
	// A read that fails is the read's own answer, never a carried record.
	h := newHarness(t, 2)
	repinned(h)
	h.f.before = func(op string, _ map[string]any) error {
		if op == "template_data" {
			return Uncertain{Key: "api"}
		}
		return nil
	}
	if ok, err := h.plan(fakeIID, newSHA); err != nil || ok {
		t.Fatalf("plan = %v, %v", ok, err)
	}
	if rs := refusalsOf(t, h.planLog()); !reflect.DeepEqual(rs, []string{Text("api")}) {
		t.Fatalf("refusals %v, want api", rs)
	}
}

// The roll's preflight carries the observation too, and refuses before
// any group write when the data differ.
func TestPreflightObservationCarry(t *testing.T) {
	h := newHarness(t, 2)
	repinned(h)
	h.f.templateData = map[string]map[string]any{"2": {"ImageId": "ami-other", "InstanceType": "t4g.small"}}
	err := h.runRoll()
	if r, ok := err.(Refusal); !ok || r.Key != "observation" || len(h.f.writes) != 0 {
		t.Fatalf("roll = %v, writes %v", err, h.f.writes)
	}
	h = newHarness(t, 2)
	repinned(h)
	if err := h.runRoll(); err != nil {
		t.Fatalf("roll with a carried observation: %v", err)
	}
}
