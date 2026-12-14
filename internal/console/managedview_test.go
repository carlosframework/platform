package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/compute"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/status"
)

func seedShowFleet(t *testing.T, fx *consoleFixture) {
	t.Helper()
	reg := openTestReg(t, fx)
	defer reg.Close()
	if err := reg.UpsertFleet(registry.Fleet{Name: "production", Account: fx.sqid, Bucket: "private-bucket"}); err != nil {
		t.Fatal(err)
	}
	for _, b := range []registry.FleetBox{{Fleet: "production", Label: "box-1", Status: "active", TokenHash: strings.Repeat("a", 64)}, {Fleet: "production", Label: "box-2", Status: "detached", TokenHash: strings.Repeat("a", 64)}} {
		if err := reg.AddFleetBox(b); err != nil {
			t.Fatal(err)
		}
	}
}

func TestFleetShowBYO(t *testing.T) {
	fx, token := fleetFixture(t, "show-byo")
	seedShowFleet(t, fx)
	writeFleetHeartbeat(t, fx, "production", status.Box{Label: "box-1", GeneratedAt: time.Now(), Metrics: &status.BoxMetrics{Release: "v1.2.3"}})
	code, _, body := rawReq(t, http.MethodGet, fleetsURL(fx, fx.sqid)+"/production", token, "")
	if code != 200 {
		t.Fatalf("show = %d %s", code, body)
	}
	for _, secret := range []string{"token_hash", "secret-hash", "private-bucket", "operation"} {
		if strings.Contains(body, secret) {
			t.Fatalf("leaked %q: %s", secret, body)
		}
	}
	var out fleetShowReply
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		t.Fatal(err)
	}
	if out.Managed || out.Name != "production" || len(out.Boxes) != 2 {
		t.Fatalf("show: %+v", out)
	}
	if out.Boxes[0].Label != "box-1" || out.Boxes[0].State != "active" || out.Boxes[0].Version != "v1.2.3" || out.Boxes[1].State != "detached" {
		t.Fatalf("boxes: %+v", out.Boxes)
	}
	for _, b := range out.Boxes {
		if b.Checks == nil || len(b.Checks) != 0 {
			t.Fatalf("invented checks: %+v", b)
		}
	}
}

func TestFleetShowMembership(t *testing.T) {
	fx, owner := fleetFixture(t, "show-owner")
	seedShowFleet(t, fx)
	if err := fx.st.AddMember(OpsAccountID, "member@example.com", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	member := cliToken(t, fx, "member@example.com", "show-member")
	for _, token := range []string{owner, member} {
		code, _, body := rawReq(t, http.MethodGet, fleetsURL(fx, fx.sqid)+"/production", token, "")
		if code != 200 {
			t.Fatalf("member show = %d %s", code, body)
		}
	}
	if err := fx.st.CreateAccount(42, "cdef", "other", "other@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	other := cliToken(t, fx, "other@example.com", "show-other")
	want := canonicalNotFound(t)
	for _, path := range []string{fx.sqid + "/production", "cdef/production", "cdef/absent"} {
		code, h, body := rawReq(t, http.MethodGet, fleetsURL(fx, path), other, "")
		assertNotFound(t, path, want, code, h, body)
	}
}

// updateManagedShow rewrites the partial-failure show golden from the real
// handler: go test ./internal/console -run TestManagedPartialSummary -update-managed-show
// The root package's TestFleetShowPartialCLI decodes that file with the
// CLI's own wire types; it cannot import this package's handler fixture.
var updateManagedShow = flag.Bool("update-managed-show", false, "rewrite testdata/managed-show-partial.golden.json from the real show handler")

const managedShowGolden = "testdata/managed-show-partial.golden.json"

// managedSummaryFleet reserves a three-box fleet "shop", runs the first
// pass with launch as the provider, and returns the server and its boxes.
func managedSummaryFleet(t *testing.T, launch func(*compute.Fake, context.Context, compute.LaunchSpec) (compute.Instance, error)) (*Server, time.Time) {
	t.Helper()
	s := managedAPIFixture(t)
	setManagedHistory(t, s, provision.HostsState{Mode: provision.HostsModeIncomplete})
	r := managedReq("shop", "abc")
	r.Boxes = 3
	if _, _, _, err := s.reserveManagedFleet(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	p := s.cfg.ManagedCompute.(*compute.Fake)
	s.cfg.ManagedCompute = &managedComputeScript{Fake: p, launch: func(ctx context.Context, spec compute.LaunchSpec) (compute.Instance, error) {
		return launch(p, ctx, spec)
	}}
	now := time.Now().UTC()
	if err := s.RunManagedFleetsPass(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	return s, now
}

func managedShowNormalized(t *testing.T, body []byte) []byte {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatal(err)
	}
	v["operation"].(map[string]any)["id"] = "op-golden"
	out, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(out, '\n')
}

// TestManagedPartialSummary: an operation that closed with boxes that never
// became ready says which and what to run, and each rejected box says why
// in the region it was launched in; the codes stay in their columns.
func TestManagedPartialSummary(t *testing.T) {
	t.Run("two-of-three", func(t *testing.T) {
		launches := 0
		s, now := managedSummaryFleet(t, func(p *compute.Fake, ctx context.Context, spec compute.LaunchSpec) (compute.Instance, error) {
			if launches++; launches == 3 {
				return compute.Instance{}, fmt.Errorf("adapter: %w", compute.LaunchRejection{Reason: compute.LaunchReasonCapacity})
			}
			return p.Launch(ctx, spec)
		})
		_, bs, err := s.store.ManagedFleet(context.Background(), "abc", "shop")
		if err != nil || len(bs) != 3 || bs[2].Label != "box-3" || bs[2].State != "terminated" || bs[2].LaunchReason != compute.LaunchReasonCapacity {
			t.Fatalf("fixture: %+v %v", bs, err)
		}
		for _, b := range bs[:2] {
			next := b
			next.State, next.ReadyAt, next.DrainClearCompleted = "ready", now, true
			if ok, err := s.store.AdvanceManagedBox(context.Background(), b, next); err != nil || !ok {
				t.Fatal(err, ok)
			}
		}
		if err = s.RunManagedFleetsPass(context.Background(), now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		w := managedAPICall(s, "show", "abc", "shop", "")
		out := managedAPIReply(t, w)
		op := out.Operation
		if op == nil || op.State != "done" || op.Error != "managed_partial_failure" || op.Outcome != "failed" {
			t.Fatalf("operation: %s", w.Body)
		}
		if want := "2 of 3 boxes are ready. failed: box-3. add the missing boxes with carlos fleets boxes add --boxes 1 shop"; op.Summary != want {
			t.Fatalf("summary %q", op.Summary)
		}
		if len(out.Boxes) != 3 || out.Boxes[0].Note != "" || out.Boxes[1].Note != "" || out.Boxes[2].LastError != "managed_launch_rejected" ||
			out.Boxes[2].Note != "AWS has no capacity for this size in eu-west-1 right now. try again later or choose another size" {
			t.Fatalf("boxes: %s", w.Body)
		}
		got := managedShowNormalized(t, w.Body.Bytes())
		if *updateManagedShow {
			if err := os.WriteFile(managedShowGolden, got, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		want, err := os.ReadFile(managedShowGolden)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatalf("show body differs from %s (rerun with -update-managed-show): %v\n%s", managedShowGolden, err, got)
		}
	})
	t.Run("none-ready", func(t *testing.T) {
		reasons := []compute.LaunchReason{compute.LaunchReasonInstanceLimit, compute.LaunchReasonSettings, compute.LaunchReasonOther}
		launches := 0
		s, now := managedSummaryFleet(t, func(*compute.Fake, context.Context, compute.LaunchSpec) (compute.Instance, error) {
			launches++
			return compute.Instance{}, compute.LaunchRejection{Reason: reasons[(launches-1)%3]}
		})
		if err := s.RunManagedFleetsPass(context.Background(), now.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		w := managedAPICall(s, "show", "abc", "shop", "")
		out := managedAPIReply(t, w)
		if op := out.Operation; op == nil || op.State != "failed" || op.Error != "managed_provisioning_failed" ||
			op.Summary != "no box is ready now. failed: box-1, box-2, box-3. each box's reason is below" {
			t.Fatalf("operation: %s", w.Body)
		}
		notes := []string{
			"the AWS account reached its instance limit in eu-west-1. ask your operator to raise it",
			"AWS refused the operator's settings for eu-west-1. ask your operator to check the managed fleet settings",
			"AWS refused the launch in eu-west-1. ask your operator to check it",
		}
		for i, b := range out.Boxes {
			if b.State != "terminated" || b.Note != notes[i] {
				t.Fatalf("box %d: %+v", i, b)
			}
		}
		// No machine was launched, so nothing may claim one is terminating.
		if strings.Contains(w.Body.String(), "terminat"+"ing its") || strings.Contains(out.Operation.Summary, "terminat") {
			t.Fatalf("claims a machine: %s", w.Body)
		}
		if p := s.cfg.ManagedCompute.(*managedComputeScript).Fake; p.Calls()["Terminate"] != 0 || launches != 3 {
			t.Fatalf("calls %v, %d launches", p.Calls(), launches)
		}
	})
	t.Run("late-publication", func(t *testing.T) {
		// box-1's publication is uncertain when the operation closes, so it
		// closes managed_provisioning_failed; box-1 then publishes. Show
		// must not keep saying that no box became ready.
		s := managedAPIFixture(t)
		setManagedHistory(t, s, provision.HostsState{Mode: provision.HostsModeIncomplete})
		r := managedReq("shop", "abc")
		if _, _, _, err := s.reserveManagedFleet(context.Background(), r); err != nil {
			t.Fatal(err)
		}
		p := s.cfg.ManagedCompute.(*compute.Fake)
		p.FailLaunchNumber = 2
		now := time.Now().UTC()
		if err := s.RunManagedFleetsPass(context.Background(), now); err != nil {
			t.Fatal(err)
		}
		_, bs, err := s.store.ManagedFleet(context.Background(), "abc", "shop")
		if err != nil || len(bs) != 2 || bs[0].Label != "box-1" || bs[0].CloudID == "" || bs[1].State != "terminated" || bs[1].LaunchReason != compute.LaunchReasonCapacity {
			t.Fatalf("fixture: %+v %v", bs, err)
		}
		reg, err := openRegistry(s.cfg.Registry)
		if err != nil {
			t.Fatal(err)
		}
		b := workerAdvance(t, s, bs[0], func(b *managedBox) { b.EnrolDrainStart = 123 })
		if err = reg.AddManagedFleetBox(registry.FleetBox{Fleet: b.Fleet, Label: b.Label, TokenHash: b.EnrolHash}, b.EnrolDrainStart); err != nil {
			t.Fatal(err)
		}
		if _, err = reg.SetFleetBoxDraining(b.Fleet, b.Label, 123); err != nil {
			t.Fatal(err)
		}
		b = workerAdvance(t, s, b, func(b *managedBox) { b.State = "publishing"; b.ReadyAt = now.Add(time.Minute) })
		raw, err := s.managedReadyWire(b)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.cfg.Releases.Put(context.Background(), managedReadyKey(b), raw, ""); err != nil {
			t.Fatal(err)
		}
		st := &managedWorkerStore{Store: s.cfg.Releases, getErr: errors.New("secret unavailable")}
		s.cfg.Releases = st
		closeAt := now.Add(21 * time.Minute)
		if b = workerStep(t, s, closeAt); b.State != "publishing" || b.RecoveryReason != "uncertain" {
			t.Fatalf("uncertainty: %+v", b)
		}
		if err = s.store.FinishManagedOp(context.Background(), b.OpID, closeAt); err != nil {
			t.Fatal(err)
		}
		out := managedAPIReply(t, managedAPICall(s, "show", "abc", "shop", ""))
		if op := out.Operation; op == nil || op.State != "failed" || op.Error != "managed_provisioning_failed" ||
			op.Summary != "no box is ready now. failed: box-1, box-2. each box's reason is below" {
			t.Fatalf("while uncertain: %+v", out.Operation)
		}
		st.getErr = nil
		if b = workerStep(t, s, b.NextCleanupAt); b.State != "ready" {
			t.Fatalf("late publication: %+v", b)
		}
		w := managedAPICall(s, "show", "abc", "shop", "")
		out = managedAPIReply(t, w)
		if op := out.Operation; op == nil || op.Error != "managed_provisioning_failed" ||
			op.Summary != "1 of 2 boxes are ready. failed: box-2. add the missing boxes with carlos fleets boxes add --boxes 1 shop" {
			t.Fatalf("after recovery: %s", w.Body)
		}
		if out.Boxes[0].State != "ready" || out.Boxes[1].Note != "AWS has no capacity for this size in eu-west-1 right now. try again later or choose another size" {
			t.Fatalf("boxes after recovery: %s", w.Body)
		}
	})
	t.Run("open-or-clean", func(t *testing.T) {
		failed := []managedBox{{OpID: "op", Label: "box-1", State: "terminated"}}
		for _, c := range []struct {
			op    managedOp
			boxes []managedBox
		}{
			{managedOp{ID: "op", State: "open", Error: "managed_partial_failure"}, failed},
			{managedOp{ID: "op", State: "done"}, failed},
			{managedOp{ID: "op", State: "failed", Error: "managed_preparation_failed"}, failed},
			{managedOp{ID: "other", State: "done", Error: "managed_partial_failure"}, failed},
		} {
			if got := managedOperationSummary(c.op, c.boxes); got != "" {
				t.Fatalf("%+v: %q", c.op, got)
			}
		}
		// A box a member removed since counts as neither ready nor failed,
		// as FinishManagedOp counts it; another operation's boxes not at all.
		op := managedOp{ID: "op", Fleet: "shop", State: "done", Error: "managed_partial_failure"}
		boxes := []managedBox{
			{OpID: "op", Label: "box-1", State: "ready"},
			{OpID: "op", Label: "box-2", State: "ready", Removal: &managedRemoval{}},
			{OpID: "op", Label: "box-3", State: "terminated"},
			{OpID: "earlier", Label: "box-4", State: "terminated"},
		}
		if got, want := managedOperationSummary(op, boxes), "1 of 2 boxes are ready. failed: box-3. add the missing boxes with carlos fleets boxes add --boxes 1 shop"; got != want {
			t.Fatalf("summary %q", got)
		}
		// While a box's publication is still uncertain the close's answer
		// stands, even with another box ready now.
		op.Error = "managed_provisioning_failed"
		boxes = []managedBox{
			{OpID: "op", Label: "box-1", State: "ready"},
			{OpID: "op", Label: "box-2", State: "publishing"},
			{OpID: "op", Label: "box-3", State: "terminated"},
		}
		if got, want := managedOperationSummary(op, boxes), "no box is ready now. failed: box-2, box-3. each box's reason is below"; got != want {
			t.Fatalf("uncertain summary %q", got)
		}
		boxes[1].State = "ready"
		if got, want := managedOperationSummary(op, boxes), "2 of 3 boxes are ready. failed: box-3. add the missing boxes with carlos fleets boxes add --boxes 1 shop"; got != want {
			t.Fatalf("resolved summary %q", got)
		}
	})
}

// managedShowRemovalGolden holds the show handler's real bodies for a
// removal's phases, for the root package's TestFleetShowFollowsRemoval:
// rewritten with -update-managed-show by TestFleetShowRemoving.
const managedShowRemovalGolden = "testdata/managed-show-removal.golden.json"

// removalShowFleet is a three-box fleet production whose create succeeded,
// with a holder that never confirms (h.reply decides), and its door
// clock at the returned time.
func removalShowFleet(t *testing.T) (*Server, *testHolder, time.Time) {
	t.Helper()
	s, _, now := managedE2E(t, 3)
	e2ePass(t, s, now)
	for _, b := range e2eBoxes(t, s) {
		e2eEnrol(t, s, b)
	}
	e2eReady(t, s, now.Add(time.Minute))
	for _, b := range e2eBoxes(t, s) {
		if b.State != "ready" {
			t.Fatalf("fixture: %s %s", b.Label, b.State)
		}
		s.cfg.ManagedCompute.(*compute.Fake).SetState(b.CloudID, compute.StateRunning)
	}
	h := &testHolder{reply: holdNever}
	s.managedHold = h
	at := now.Add(2 * time.Minute)
	s.managedClock = func() time.Time { return at }
	return s, h, at
}

func showBox(t *testing.T, out fleetShowReply, label string) fleetShowBox {
	t.Helper()
	for _, b := range out.Boxes {
		if b.Label == label {
			return b
		}
	}
	t.Fatalf("no %s in %+v", label, out.Boxes)
	return fleetShowBox{}
}

func managedRow(t *testing.T, s *Server, label string) managedBox {
	t.Helper()
	for _, b := range e2eBoxes(t, s) {
		if b.Label == label {
			return b
		}
	}
	t.Fatalf("no row %s", label)
	return managedBox{}
}

func stepLabel(t *testing.T, s *Server, label string, at time.Time) managedBox {
	t.Helper()
	if err := s.stepManagedBox(context.Background(), managedRow(t, s, label), at); err != nil {
		t.Fatal(err)
	}
	return managedRow(t, s, label)
}

// TestFleetShowRemoving: a box being removed shows STATE removing, its
// removal field and the note for its phase; a create that succeeded keeps
// outcome success after box-3 is removed, and an operation whose every
// box was removed shows outcome removed.
func TestFleetShowRemoving(t *testing.T) {
	bodies := map[string]json.RawMessage{}
	capture := func(t *testing.T, s *Server, phase string, fleet ...string) fleetShowReply {
		t.Helper()
		name := "production"
		if len(fleet) > 0 {
			name = fleet[0]
		}
		w := managedAPICall(s, "show", "abc", name, "")
		out := managedAPIReply(t, w)
		bodies[phase] = managedShowNormalized(t, w.Body.Bytes())
		return out
	}
	t.Run("phases", func(t *testing.T) {
		s, h, at := removalShowFleet(t)
		wantOutcome(t, removeDoor(s, "abc", "production", "box-3", ""), managedRemoveStarted)
		out := capture(t, s, "moving")
		if b := showBox(t, out, "box-3"); b.State != "removing" || b.Removal != "active" || b.Note != "moving its instances to the fleet's other boxes" {
			t.Fatalf("moving: %+v", b)
		}
		if b := showBox(t, out, "box-1"); b.State != "ready" || b.Removal != "" || b.Note != "" {
			t.Fatalf("box-1: %+v", b)
		}
		if op := out.Operation; op == nil || op.State != "done" || op.Outcome != "success" {
			t.Fatalf("op after removal began: %+v", op)
		}
		b := stepLabel(t, s, "box-3", at)
		if b.Removal.HoldSentAt.IsZero() {
			t.Fatal("no hold sent", b.Removal)
		}
		out = managedAPIReply(t, managedAPICall(s, "show", "abc", "production", ""))
		want := fmt.Sprintf("waiting for its instances to stop, until %s UTC", b.Removal.WaitUntil.UTC().Format("15:04"))
		if got := showBox(t, out, "box-3"); got.State != "removing" || got.Removal != "active" || got.Note != want {
			t.Fatalf("waiting: %+v want %q", got, want)
		}
		h.mu.Lock()
		h.reply = nil
		h.mu.Unlock()
		readyBeat(t, s, b, status.Box{Label: "box-3", GeneratedAt: at, ManagedHold: b.Removal.HoldID, ManagedHeldActive: intp(0)})
		if b = stepLabel(t, s, "box-3", at.Add(time.Minute)); b.State != "terminating" {
			t.Fatalf("not drained: %s %+v", b.State, b.Removal)
		}
		out = capture(t, s, "terminating")
		if got := showBox(t, out, "box-3"); got.State != "removing" || got.Removal != "active" || got.Note != "terminating its machine" {
			t.Fatalf("terminating: %+v", got)
		}
		for i := 2; i < 120 && b.State != "terminated"; i++ {
			b = stepLabel(t, s, "box-3", at.Add(time.Duration(i)*time.Minute))
		}
		out = capture(t, s, "done")
		if got := showBox(t, out, "box-3"); got.State != "terminated" || got.Removal != "done" || got.Note != "removed. its machine is terminated and the box is detached" {
			t.Fatalf("done: %+v", got)
		}
		if op := out.Operation; op.Outcome != "success" || op.Summary != "" {
			t.Fatalf("op after box-3 removed: %+v", op)
		}
	})
	t.Run("stopped", func(t *testing.T) {
		s, h, at := removalShowFleet(t)
		h.reply = nil
		wantOutcome(t, removeDoor(s, "abc", "production", "box-3", ""), managedRemoveStarted)
		b := managedRow(t, s, "box-3")
		readyBeat(t, s, b, status.Box{Label: "box-3", GeneratedAt: at, ManagedHold: b.Removal.HoldID, ManagedHeldActive: intp(1)})
		for i := 0; i <= 15; i++ {
			b = stepLabel(t, s, "box-3", at.Add(time.Duration(i)*time.Minute))
		}
		if b.Removal.Stopped != managedStopInstancesRunning {
			t.Fatal(b.Removal)
		}
		out := capture(t, s, "stopped_instances_running")
		if got := showBox(t, out, "box-3"); got.State != "removing" || got.Removal != "stopped" ||
			got.Note != "removal stopped. instances still ran on it after 15 minutes, so its machine was not terminated. the box takes no new instances. try again with carlos fleets boxes remove production box-3" {
			t.Fatalf("stopped: %+v", got)
		}
	})
	t.Run("hourly", func(t *testing.T) {
		// A terminate that stays shutting-down reaches the hourly confirm
		// phase: the removal is confirming, so show stops following it.
		s, h, at := removalShowFleet(t)
		h.reply = nil
		wantOutcome(t, removeDoor(s, "abc", "production", "box-3", ""), managedRemoveStarted)
		b := managedRow(t, s, "box-3")
		readyBeat(t, s, b, status.Box{Label: "box-3", GeneratedAt: at, ManagedHold: b.Removal.HoldID, ManagedHeldActive: intp(0)})
		if b = stepLabel(t, s, "box-3", at); b.State != "terminating" {
			t.Fatal(b.State, b.Removal)
		}
		p := s.cfg.ManagedCompute.(*compute.Fake)
		next := at
		for i := 0; i < 10 && b.Removal.ConfirmChecks <= len(managedConfirmSteps); i++ {
			if b.NextCleanupAt.After(next) {
				next = b.NextCleanupAt
			}
			p.SetState(b.CloudID, compute.StateShuttingDown)
			b = stepLabel(t, s, "box-3", next)
			if i == 0 {
				if got := showBox(t, managedAPIReply(t, managedAPICall(s, "show", "abc", "production", "")), "box-3"); got.Removal != "active" {
					t.Fatalf("short schedule: %+v", got)
				}
			}
		}
		if b.State != "terminating" || p.Calls()["Terminate"] != 1 {
			t.Fatalf("fixture: %s %v %+v", b.State, p.Calls(), b.Removal)
		}
		out := capture(t, s, "hourly")
		if got := showBox(t, out, "box-3"); got.State != "removing" || got.Removal != "confirming" || got.Note != "terminating its machine" {
			t.Fatalf("hourly: %+v", got)
		}
	})
	t.Run("before-ready", func(t *testing.T) {
		// A box removed before it was ready keeps its reason internal: no
		// LAST ERROR, only the removal's state and note.
		s, p, _, now := managedWorkerFixture(t)
		removeDoorMember(t, s)
		s.managedClock = func() time.Time { return now }
		b := workerStep(t, s, now)
		wantOutcome(t, removeDoor(s, "abc", b.Fleet, b.Label, ""), managedRemoveStarted)
		if b = workerBox(t, s); b.LastError != "managed_removed" {
			t.Fatalf("internal reason: %+v", b)
		}
		out := capture(t, s, "before_ready", "shop")
		if got := showBox(t, out, b.Label); got.State != "removing" || got.LastError != "" || got.Removal != "active" || got.Note != "terminating its machine" {
			t.Fatalf("before ready: %+v", got)
		}
		p.SetState(b.CloudID, compute.StateRunning)
		if b = removalSettle(t, s, now.Add(time.Second)); b.State != "terminated" {
			t.Fatal(b.State)
		}
		w := managedAPICall(s, "show", "abc", "shop", "")
		if got := showBox(t, managedAPIReply(t, w), b.Label); got.State != "terminated" || got.LastError != "" || got.Removal != "done" || strings.Contains(w.Body.String(), "managed_removed") {
			t.Fatalf("removed before ready: %s", w.Body)
		}
	})
	t.Run("removed-after-late-publication", func(t *testing.T) {
		// The operation closed failed while box-1's publication was
		// uncertain; box-1 then became ready and was removed. Every box
		// removed is the outcome; the closed failure stays in state and
		// error, which set the exit status.
		s := managedAPIFixture(t)
		setManagedHistory(t, s, provision.HostsState{Mode: provision.HostsModeIncomplete})
		r := managedReq("shop", "abc")
		r.Boxes = 1
		if _, _, _, err := s.reserveManagedFleet(context.Background(), r); err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		e2ePass(t, s, now)
		reg, err := openRegistry(s.cfg.Registry)
		if err != nil {
			t.Fatal(err)
		}
		b := workerAdvance(t, s, workerBox(t, s), func(b *managedBox) { b.EnrolDrainStart = 123 })
		if err = reg.AddManagedFleetBox(registry.FleetBox{Fleet: b.Fleet, Label: b.Label, TokenHash: b.EnrolHash}, 123); err != nil {
			t.Fatal(err)
		}
		b = workerAdvance(t, s, b, func(b *managedBox) { b.State = "publishing"; b.ReadyAt = now.Add(time.Minute) })
		raw, err := s.managedReadyWire(b)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = s.cfg.Releases.Put(context.Background(), managedReadyKey(b), raw, ""); err != nil {
			t.Fatal(err)
		}
		real := s.cfg.Releases
		st := &managedWorkerStore{Store: real, getErr: errors.New("unavailable")}
		s.cfg.Releases = st
		closeAt := now.Add(21 * time.Minute)
		if b = workerStep(t, s, closeAt); b.RecoveryReason != "uncertain" {
			t.Fatalf("uncertainty: %+v", b)
		}
		if err = s.store.FinishManagedOp(context.Background(), b.OpID, closeAt); err != nil {
			t.Fatal(err)
		}
		st.getErr = nil
		if b = workerStep(t, s, b.NextCleanupAt); b.State != "ready" {
			t.Fatalf("late publication: %+v", b)
		}
		s.cfg.Releases = real
		s.managedClock = func() time.Time { return closeAt.Add(time.Hour) }
		wantOutcome(t, removeDoor(s, "abc", "shop", b.Label, ""), managedRemoveStarted)
		out := managedAPIReply(t, managedAPICall(s, "show", "abc", "shop", ""))
		if op := out.Operation; op == nil || op.State != "failed" || op.Error != "managed_provisioning_failed" || op.Outcome != "removed" {
			t.Fatalf("removed after a failed close: %+v", op)
		}
	})
	t.Run("every-box-removed", func(t *testing.T) {
		s, _, now := managedE2E(t, 1)
		e2ePass(t, s, now)
		e2eEnrol(t, s, e2eBoxes(t, s)[0])
		e2eReady(t, s, now.Add(time.Minute))
		s.managedClock = func() time.Time { return now.Add(2 * time.Minute) }
		wantOutcome(t, removeDoor(s, "abc", "production", "box-1", ""), managedRemoveStarted)
		out := managedAPIReply(t, managedAPICall(s, "show", "abc", "production", ""))
		if op := out.Operation; op == nil || op.State != "done" || op.Outcome != "removed" {
			t.Fatalf("every box removed: %+v", op)
		}
	})
	if t.Failed() {
		return
	}
	got, err := json.MarshalIndent(bodies, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	if *updateManagedShow {
		if err := os.WriteFile(managedShowRemovalGolden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(managedShowRemovalGolden)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("show bodies differ from %s (rerun with -update-managed-show): %v\n%s", managedShowRemovalGolden, err, got)
	}
}

// TestManagedRemovalNotes: every stop reason has its approved sentence,
// naming the fleet and label the re-run needs; a removal before ready is
// terminating until its machine is gone.
func TestManagedRemovalNotes(t *testing.T) {
	stopped := func(reason string) managedBox {
		return managedBox{Fleet: "production", Label: "box-3", State: "ready", Removal: &managedRemoval{Reason: managedRemovalMember, Stopped: reason}}
	}
	for reason, want := range map[string]string{
		managedStopInstancesRunning:    "removal stopped. instances still ran on it after 15 minutes, so its machine was not terminated. the box takes no new instances. try again with carlos fleets boxes remove production box-3",
		managedStopNoReport:            "removal stopped. the box did not report for 15 minutes, so its machine was not terminated. the box takes no new instances. try again with carlos fleets boxes remove production box-3",
		managedStopInventoryIncomplete: "removal stopped. the console could not read the fleet's instances, so the machine was not terminated. try again with carlos fleets boxes remove production box-3",
		managedStopAppsPlaced:          "removal stopped. an app was placed on production while it was being removed, so no machine was terminated. move the app with carlos apps place, then run carlos fleets remove production again",
		managedStopHoldUnconfirmed:     "removal stopped. the box did not confirm within 15 minutes that it takes no new instances, so its machine was not terminated. try again with carlos fleets boxes remove production box-3",
	} {
		b := stopped(reason)
		if got := managedBoxNote(b); got != want {
			t.Errorf("%s: %q", reason, got)
		}
		if got := managedRemovalShow(b); got != "stopped" {
			t.Errorf("%s: removal %q", reason, got)
		}
	}
	early := managedBox{Fleet: "production", Label: "box-3", State: "failed", LastError: "managed_removed", Removal: &managedRemoval{Reason: managedRemovalMember}}
	if managedBoxNote(early) != "terminating its machine" || managedRemovalShow(early) != "active" {
		t.Fatal("before ready", managedBoxNote(early))
	}
	early.State = "terminated"
	if managedBoxNote(early) != "removed before its machine launched. the box is detached" || managedRemovalShow(early) != "done" {
		t.Fatal("terminated before launch", managedBoxNote(early))
	}
	launched := early
	launched.LaunchStartedAt = time.Date(2026, 11, 29, 14, 0, 0, 0, time.UTC)
	if managedBoxNote(launched) != "removed. its machine is terminated and the box is detached" {
		t.Fatal("terminated after launch", managedBoxNote(launched))
	}
	launched = early
	launched.CloudID = "i-0123456789abcdef0"
	if managedBoxNote(launched) != "removed. its machine is terminated and the box is detached" {
		t.Fatal("terminated with a machine", managedBoxNote(launched))
	}
	// Past the short confirm schedule the removal is confirming, so a
	// follow ends; up to it, active.
	early.State = "terminating"
	early.Removal.ConfirmChecks = len(managedConfirmSteps)
	if managedRemovalShow(early) != "active" {
		t.Fatal("short schedule not active")
	}
	early.Removal.ConfirmChecks++
	if managedRemovalShow(early) != "confirming" || managedBoxNote(early) != "terminating its machine" {
		t.Fatal("hourly phase", managedRemovalShow(early))
	}
	early.State = "terminated"
	// C20 only on this run's evidence: a re-run keeps the earlier run's
	// HoldSentAt, so until it sends or reads a report it is moving.
	t0 := time.Unix(1000, 0).UTC()
	rerun := managedBox{Fleet: "production", Label: "box-3", State: "ready", Removal: &managedRemoval{Reason: managedRemovalMember,
		HoldSentAt: t0, RequestedAt: t0.Add(time.Hour), WaitUntil: t0.Add(time.Hour + managedRemovalWait)}}
	if got := managedBoxNote(rerun); got != "moving its instances to the fleet's other boxes" {
		t.Fatal("re-run with an old hold", got)
	}
	rerun.Removal.LastReport = &managedHoldCounts{}
	if got := managedBoxNote(rerun); got != "waiting for its instances to stop, until 01:31 UTC" {
		t.Fatal("re-run with a report", got)
	}
	rerun.Removal.LastReport, rerun.Removal.HoldSentAt = nil, t0.Add(time.Hour)
	if got := managedBoxNote(rerun); got != "waiting for its instances to stop, until 01:31 UTC" {
		t.Fatal("re-run that sent", got)
	}
	// A removed box is no provisioning failure for its operation.
	op := managedOp{ID: "op", Kind: "create", State: "done"}
	boxes := []managedBox{{OpID: "op", Label: "box-1", State: "ready"}, {OpID: "op", Label: "box-2", State: "terminated", Removal: early.Removal}}
	if v := managedOperationView(op, boxes); v.Outcome != "success" {
		t.Fatal("removed box counted as a failure", v.Outcome)
	}
	if v := managedOperationView(op, boxes[1:]); v.Outcome != "removed" {
		t.Fatal("every box removed", v.Outcome)
	}
	failedOp := managedOp{ID: "op", Kind: "create", State: "failed", Error: "managed_provisioning_failed"}
	if v := managedOperationView(failedOp, boxes[1:]); v.Outcome != "removed" || v.State != "failed" || v.Error != "managed_provisioning_failed" {
		t.Fatal("every box removed after a failed close", v)
	}
	if v := managedOperationView(op, nil); v.Outcome != "success" {
		t.Fatal("no boxes", v.Outcome)
	}
}
