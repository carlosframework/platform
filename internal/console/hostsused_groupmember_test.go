package console

// A box its region's group launched is not a target the hostname history
// waits for (Paul's ruling on #421, 2026-11-06, option A). Every
// replacement mints a new g- reference, and before this ruling each one
// refused every data-kind create in its region until the history was
// completed again offline. A group box starts from the launch template
// with a fresh disk, cannot be restored onto (durability §3.1 item 3) and
// holds only copies of state in the region's data bucket, which stays a
// checked target. So the coverage check excuses a box: target only when
// the current HA capacity observation proved it a group member: its signed
// identity verified and its reference haGroupReference of that identity.
// Anything less is refused as before.

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

const groupTestInstance = "i-0fedcba9876543210"

// groupMemberCase is a console whose home region's history was completed
// with one fixed box (leo) and the region's bucket, after which a group
// member published its edges file.
type groupMemberCase struct {
	fx  *consoleFixture
	ref string
	o   *haObserver
}

func newGroupMemberCase(t *testing.T) groupMemberCase {
	return newGroupMemberCaseFor(t, groupTestInstance)
}

func newGroupMemberCaseFor(t *testing.T, instance string) groupMemberCase {
	t.Helper()
	fx := newConsoleFixture(t)
	putHostsEdges(t, fx.rel, "leo", "", "test-data")
	activeAsNow(t, fx.srv)
	ref := haGroupReference(moveTestAccount, instance)
	putMemberEdges(t, fx.rel, ref, "", "test-data")
	return groupMemberCase{fx: fx, ref: ref}
}

// putMemberEdges is putHostsEdges for a group member, which publishes its
// box_id (region HA spec 1 §5.1).
func putMemberEdges(t *testing.T, st release.Store, ref, placement, bucket string) {
	t.Helper()
	body := `{"v":1,"box":"` + ref + `","box_id":"` + ref + `","eip":"192.0.2.1","region":"eu-west-1","placement":"` + placement + `","data_bucket":"` + bucket + `","hosts":{}}`
	key := edgesFilePrefix + ref + ".json"
	_, etag, _ := st.Get(context.Background(), key)
	if _, err := st.Put(context.Background(), key, []byte(body), etag); err != nil {
		t.Fatal(err)
	}
}

// observe publishes the member's evidence to the HA capacity observation's
// store: its edges file (the golden publisher's body, under ref), a signed
// identity for instance, and a fresh status; then observes at "at" and
// installs the observer on the console.
func (c *groupMemberCase) observe(t *testing.T, instance string, at time.Time, edit func(map[string]any)) {
	t.Helper()
	o, store, signer := haFixture(t)
	now := time.Now().UTC()
	haPut(t, store, edgesFilePrefix+"leo.json", haEdit(t, haGolden(t), func(m map[string]any) {
		m["generation"] = now.Format(time.RFC3339Nano)
	}))
	haPut(t, store, edgesFilePrefix+c.ref+".json", haEdit(t, haGolden(t), func(m map[string]any) {
		m["box"], m["box_id"] = c.ref, c.ref
		m["box_role"], m["admitted"] = "booting", false
		m["generation"] = now.Format(time.RFC3339Nano)
		if edit != nil {
			edit(m)
		}
	}))
	_, raw := signer.Record(t, c.ref, moveTestAccount, "eu-west-1", instance)
	haPut(t, store, boxid.Key(c.ref), raw)
	haPut(t, store, haStatusPrefix+c.ref+".json", []byte(fmt.Sprintf(`{"label":%q,"generated_at":%q,"metrics":{"instance_id":%q}}`, c.ref, now.Format(time.RFC3339Nano), instance)))
	o.current.Store(o.observe(context.Background(), at))
	c.fx.srv.haCapacity.Store(o)
	c.o = o
}

// proven fails the test unless the observation proved the member at home,
// so a refusal subtest cannot pass for want of the proof it varies.
func (c groupMemberCase) proven(t *testing.T) {
	t.Helper()
	if _, ok := c.fx.srv.HACapacity(); !ok || !c.o.current.Load().provenGroupMember("", c.ref) {
		t.Fatal("the member was not proven at home: the case tests nothing")
	}
}

func (c groupMemberCase) coverage(t *testing.T) *doorRefusal {
	t.Helper()
	return c.fx.srv.hostsCoverageRefusal(context.Background(), "")
}

func wantS4(t *testing.T, what string, ref *doorRefusal) {
	t.Helper()
	if ref == nil || ref.Status != http.StatusConflict {
		t.Fatalf("%s: coverage = %+v, want 409 S4", what, ref)
	}
}

// TestProvenGroupMemberJoinsRegion: a proven group member that joined the
// home region after completion does not refuse creates there, and the
// whole admission (gateDataCreate) passes.
func TestProvenGroupMemberJoinsRegion(t *testing.T) {
	c := newGroupMemberCase(t)
	c.observe(t, groupTestInstance, time.Now().UTC(), nil)
	if ref := c.coverage(t); ref != nil {
		t.Fatalf("coverage with a proven group member = %+v, want admitted", ref)
	}
	if ref := c.fx.srv.gateDataCreate(context.Background(), "new.example.com", ""); ref != nil {
		t.Fatalf("admission with a proven group member = %+v, want admitted", ref)
	}
}

// TestUnprovenGroupMemberRefused: everything short of the proof refuses,
// as before the ruling.
func TestUnprovenGroupMemberRefused(t *testing.T) {
	t.Run("no observation", func(t *testing.T) {
		c := newGroupMemberCase(t)
		wantS4(t, "no observation", c.coverage(t))
	})
	t.Run("stale observation", func(t *testing.T) {
		c := newGroupMemberCase(t)
		at := time.Now().UTC().Add(-haCapacityLifetime - time.Second)
		c.observe(t, groupTestInstance, at, func(m map[string]any) { m["generation"] = at.Format(time.RFC3339Nano) })
		if !c.o.current.Load().provenGroupMember("", c.ref) {
			t.Fatal("the member was not proven when observed: the case tests nothing")
		}
		wantS4(t, "stale observation", c.coverage(t))
	})
	t.Run("reference not derived from its identity", func(t *testing.T) {
		c := newGroupMemberCase(t)
		c.observe(t, "i-0aaaaaaaaaaaaaaaa", time.Now().UTC(), nil)
		wantS4(t, "a g- reference another instance's identity signs", c.coverage(t))
	})
	t.Run("proven in another region", func(t *testing.T) {
		// Proven as a member of the home's group, but listed in de's
		// edges: de's coverage does not take the home's proof.
		c := newGroupMemberCase(t)
		c.observe(t, groupTestInstance, time.Now().UTC(), nil)
		if !c.o.current.Load().provenGroupMember("", c.ref) {
			t.Fatal("the member was not proven at home: the case tests nothing")
		}
		putMemberEdges(t, c.fx.rel, c.ref, "de", "test-data")
		wantS4(t, "a member proven in another region", c.fx.srv.hostsCoverageRefusal(context.Background(), "de"))
	})
	t.Run("a fixed box joins", func(t *testing.T) {
		c := newGroupMemberCase(t)
		c.observe(t, groupTestInstance, time.Now().UTC(), nil)
		c.proven(t)
		putHostsEdges(t, c.fx.rel, "late", "", "test-data")
		wantS4(t, "a fixed box beside a proven member", c.coverage(t))
	})
	t.Run("a new data bucket", func(t *testing.T) {
		c := newGroupMemberCase(t)
		c.observe(t, groupTestInstance, time.Now().UTC(), nil)
		c.proven(t)
		putMemberEdges(t, c.fx.rel, c.ref, "", "other-data")
		wantS4(t, "a proven member publishing a bucket never scanned", c.coverage(t))
	})
	t.Run("another file names the member", func(t *testing.T) {
		// An edges file under another key whose body names the proven
		// member must not hide behind its proof. Such a body is no file at
		// all since hunt H3-M4 (the edges snapshot skips a body naming a
		// box its key does not), so the snapshot is incomplete and the
		// door refuses before it gets to the proof: 503, not S4's 409.
		c := newGroupMemberCase(t)
		c.observe(t, groupTestInstance, time.Now().UTC(), nil)
		c.proven(t)
		body := `{"v":1,"box":"` + c.ref + `","eip":"192.0.2.9","region":"eu-west-1","placement":"","hosts":{}}`
		if _, err := c.fx.rel.Put(context.Background(), edgesFilePrefix+"old.json", []byte(body), ""); err != nil {
			t.Fatal(err)
		}
		if ref := c.coverage(t); ref == nil || ref.Status != http.StatusServiceUnavailable || ref.Msg != msgHostsInvalidated {
			t.Fatalf("a second file naming the member: coverage = %+v, want the 503 an incomplete edges read gets", ref)
		}
	})
	t.Run("pinned as a fixed box", func(t *testing.T) {
		c := newGroupMemberCase(t)
		c.observe(t, groupTestInstance, time.Now().UTC(), nil)
		c.proven(t)
		c.o.config.FixedBoxes[c.ref] = haFixedBox{RegionCode: "ie", InstanceID: groupTestInstance}
		wantS4(t, "a reference the configuration pins as fixed", c.coverage(t))
	})
	t.Run("an identity two boxes claim", func(t *testing.T) {
		// The member's identity is leo's instance too: identity_duplicate.
		c := newGroupMemberCaseFor(t, "i-0123456789abcdef0")
		c.observe(t, "i-0123456789abcdef0", time.Now().UTC(), nil)
		f := c.o.current.Load().files
		for _, x := range f {
			if x.ref == c.ref && (!x.group || x.identityCode != "identity_duplicate") {
				t.Fatalf("the case tests nothing: %+v", x)
			}
		}
		wantS4(t, "a member whose identity another box also claims", c.coverage(t))
	})
}

// TestGroupMemberLeavesHistoryUnchanged: excusing a member writes nothing:
// the mode's region targets are what completion recorded.
func TestGroupMemberLeavesHistoryUnchanged(t *testing.T) {
	c := newGroupMemberCase(t)
	before, _, err := provision.ReadHostsState(context.Background(), c.fx.rel)
	if err != nil {
		t.Fatal(err)
	}
	c.observe(t, groupTestInstance, time.Now().UTC(), nil)
	if ref := c.coverage(t); ref != nil {
		t.Fatalf("coverage = %+v", ref)
	}
	after, _, err := provision.ReadHostsState(context.Background(), c.fx.rel)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(before.RegionTargets) != fmt.Sprint(after.RegionTargets) {
		t.Fatalf("region targets changed: %v -> %v", before.RegionTargets, after.RegionTargets)
	}
}
