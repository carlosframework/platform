package console

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
)

// askedManaged posts body to a managed door, wants the 409 that names hosts
// with nothing changed, and answers the same body with the list accepted.
func askedManaged(t *testing.T, post func(body string) *httptest.ResponseRecorder, body, hosts string, unchanged func() bool) string {
	t.Helper()
	w := post(body)
	named, accept := unsavedNamed(t, w.Code, w.Body.String())
	if got := strings.Join(named, ","); got != hosts {
		t.Fatalf("named %s, want %s", got, hosts)
	}
	if !unchanged() {
		t.Fatal("the refused request changed something")
	}
	if rest := strings.TrimPrefix(body, "{"); rest != "}" {
		return "{" + accept + "," + rest
	}
	return "{" + accept + "}"
}

// Removing a managed box names the instances tied to it and begins nothing
// until they are accepted.
func TestManagedRemoveNamesInstancesWithNoSavedCopy(t *testing.T) {
	g := newLostRig(t, 2)
	g.record("a.example.com", "box-1")
	g.record("b.example.com", "box-2")
	remove := func(body string) *httptest.ResponseRecorder {
		return removeDoor(g.s, "abc", "shop", "box-1", body)
	}
	body := askedManaged(t, remove, "{}", "a.example.com", func() bool {
		return g.box("box-1").Removal == nil && g.row("box-1").DrainingSince == 0 && g.labelOf("a.example.com") == "box-1"
	})
	wantOutcome(t, remove(body), managedRemoveStarted)
	if got := g.labelOf("a.example.com"); got != "box-2" {
		t.Fatalf("the accepted instance is on %q, want box-2", got)
	}
	// Asked again, the door has nothing left to ask about.
	wantOutcome(t, remove("{}"), managedRemoveAlreadyRemoving)
}

// Adding managed boxes names the untied instances and reserves nothing
// until they are accepted. The retry of an accepted request is answered
// without the question.
func TestManagedAddNamesInstancesWithNoSavedCopy(t *testing.T) {
	g := newLostRig(t, 1)
	g.record("a.example.com", "")
	g.record("b.example.com", "box-1")
	add := func(body string) *httptest.ResponseRecorder { return managedAPICall(g.s, "add", "abc", "shop", body) }
	first := fmt.Sprintf(`{"boxes":1,"request_id":%q}`, strings.Repeat("d", 22))
	body := askedManaged(t, add, first, "a.example.com", func() bool { return len(g.boxes()) == 1 })
	if w := add(body); w.Code != http.StatusAccepted {
		t.Fatalf("accepted add = %d %s", w.Code, w.Body)
	}
	if n := len(g.boxes()); n != 2 {
		t.Fatalf("%d boxes, want 2", n)
	}
	if w := add(first); w.Code != http.StatusAccepted || len(g.boxes()) != 2 {
		t.Fatalf("the same request again = %d %s, %d boxes", w.Code, w.Body, len(g.boxes()))
	}
}

// A fleet with no box left grows past one when two are added at once.
func TestManagedAddOfTwoToAnEmptyFleetNamesInstances(t *testing.T) {
	g := newLostRig(t, 1)
	g.record("a.example.com", "")
	if err := g.reg.SetFleetBoxStatus("shop", "box-1", "detached"); err != nil {
		t.Fatal(err)
	}
	for boxes, asks := range map[int]bool{1: false, 2: true} {
		err := g.s.growthSavedCopyGate(context.Background(), g.reg, "shop", "", boxes, nil)
		var e *noSavedCopyError
		if errors.As(err, &e) != asks || (err != nil) != asks {
			t.Fatalf("adding %d: %v, want it to ask: %v", boxes, err, asks)
		}
	}
}

// Confirming a lost box gone names the instances tied to it, whose files
// went with it, and confirms nothing until they are accepted.
func TestManagedConfirmGoneNamesInstancesWithNoSavedCopy(t *testing.T) {
	g := newLostRig(t, 1)
	g.recordWith("a.example.com", "box-1", func(r *provision.Record) { r.FleetBoxAt = time.Now().UTC().Format(time.RFC3339Nano) })
	if err := g.reg.MarkFleetBoxLabelled("shop", "box-1", time.Now().UnixNano()); err != nil {
		t.Fatal(err)
	}
	g.sweep("box-1", g.t0)
	g.kill("box-1")
	g.c.fail(os.ErrNotExist)
	g.pass(g.t0.Add(2 * time.Minute))
	g.now = g.t0.Add(2 * time.Hour)
	confirm := func(body string) *httptest.ResponseRecorder {
		return confirmGoneDoor(g.s, "operator@example.com", body)
	}
	body := askedManaged(t, confirm, `{"fleet":"shop","label":"box-1"}`, "a.example.com", func() bool {
		l := g.box("box-1").Lost
		return l != nil && l.ConfirmedAt.IsZero() && len(operatorEvents(t, g.s)) == 0
	})
	if w := confirm(body); w.Code != http.StatusOK {
		t.Fatalf("accepted confirm = %d %s", w.Code, w.Body)
	}
	if l := g.box("box-1").Lost; l == nil || l.ConfirmedAt.IsZero() {
		t.Fatalf("not confirmed: %+v", l)
	}
}
