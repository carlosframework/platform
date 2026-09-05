package console

import (
	"fmt"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/infraview"
)

// The same fleet must draw the same picture every time. A diagram that
// reshuffles between refreshes cannot be read for change, which is most of
// what an operator opens it for.
func TestLayoutIsDeterministic(t *testing.T) {
	a := renderBoth(BuildArch(archFixture()))
	b := renderBoth(BuildArch(archFixture()))
	if a != b {
		t.Fatal("two builds of the same input produced different SVG")
	}
}

// renderBoth is the whole page's drawing: the CARLOS picture and the
// account's other one. Determinism is a property of the PAGE, so every test
// about it renders both — a split that made one picture stable by letting
// the other reshuffle would be no improvement on one that reshuffled.
func renderBoth(v ArchView) string {
	return string(RenderArchSVG(v.CARLOS)) + "\n" + string(RenderArchSVG(v.Rest))
}

// eachEstate names the two pictures, so a test that must hold of both says
// which one failed.
func eachEstate(v ArchView) map[string]ArchEstate {
	return map[string]ArchEstate{"CARLOS": v.CARLOS, "rest of the account": v.Rest}
}

// Layer order is the story the page tells: DNS enters at the left, routers
// and boxes in the middle, apps at the right. A record pointing outside the
// estate must sit to the RIGHT of the record that names it — the diagram's
// headline unjoined case reads left-to-right like everything else.
func TestLayoutOrdersLayers(t *testing.T) {
	in := archFixture()
	in.Inv.Resources = append(in.Inv.Resources, infraview.Resource{
		Kind: infraview.KindDNSRecord, ID: "r2", Name: "mail.carloku.com",
		Attrs: map[string]string{"zone": "carloku.com", "type": "A", "value": "203.0.113.9"},
	})
	v := BuildArch(in)
	x := map[string]int{}
	for _, n := range archNodes(v) {
		x[n.ID] = n.X
	}
	if !(x["zone:Z1"] < x["record:r1"] && x["record:r1"] < x["ip:eipalloc-1"] &&
		x["ip:eipalloc-1"] < x["box:carlos-eu-west-1"] && x["box:carlos-eu-west-1"] < x["apps:carlos-eu-west-1"]) {
		t.Fatalf("layers out of order: %+v", x)
	}
	if !(x["record:r2"] < x["external:203.0.113.9"]) {
		t.Fatalf("external must sit right of the record that points at it: %+v", x)
	}
}

// No node may overlap another: the layout is the only thing standing
// between a growing fleet and an unreadable page.
func TestLayoutDoesNotOverlap(t *testing.T) {
	v := BuildArch(archFixture())
	// Per picture: two nodes in DIFFERENT diagrams sharing a coordinate is
	// not an overlap, it is two diagrams.
	for name, est := range eachEstate(v) {
		for i := range est.Nodes {
			for j := i + 1; j < len(est.Nodes); j++ {
				a, b := est.Nodes[i], est.Nodes[j]
				if a.X < b.X+b.W && b.X < a.X+a.W && a.Y < b.Y+b.H && b.Y < a.Y+a.H {
					t.Fatalf("%s: %s overlaps %s", name, a.ID, b.ID)
				}
			}
		}
	}
}

// The SVG must scale without script and must not carry raw user strings
// unescaped.
func TestSVGIsSelfContainedAndEscaped(t *testing.T) {
	in := archFixture()
	in.Fleet.Boxes[0].Label = `evil"><script>alert(1)</script>`
	in.Hosts[0].Label = in.Fleet.Boxes[0].Label
	out := renderBoth(BuildArch(in))
	if !strings.Contains(out, "viewBox=") {
		t.Error("SVG must carry a viewBox so it scales with no JS")
	}
	if strings.Contains(out, "<script") {
		t.Error("a box label must never reach the SVG unescaped")
	}
}

// A deployment with no boxes and no inventory yet — an ungranted console on
// day one — must still draw a valid, positive viewBox. This is the FIRST
// page an operator sees after this ships, not a contrived corner case.
func TestLayoutEmptyGraphHasValidViewBox(t *testing.T) {
	v := BuildArch(ArchInput{})
	for name, est := range eachEstate(v) {
		if len(est.Nodes) != 0 {
			t.Fatalf("%s: expected to draw no nodes at all, got %d", name, len(est.Nodes))
		}
		if est.Width <= 0 || est.Height <= 0 {
			t.Fatalf("%s: Width/Height must be positive even with zero nodes: %dx%d", name, est.Width, est.Height)
		}
	}
	out := renderBoth(v)
	if strings.Count(out, "viewBox=") != 2 {
		t.Error("both SVGs must carry a viewBox even when the graph is empty")
	}
	if strings.Contains(out, `viewBox="0 0 -`) {
		t.Error("viewBox must never carry a negative dimension")
	}
}

// The SVG carries an intrinsic size, not a viewBox alone. Without width and
// height a browser has nothing to size the element by, so it fills its
// container and scales the drawing down to fit: a full estate is ~1918 units
// wide against a ~1024px column, which renders 13px node titles at ~7px and
// never overflows, so the wrapper's scrollbar never appears either. The
// labels ARE the content of this diagram, so the size attributes are what
// make it a diagram rather than a texture.
func TestSVGCarriesIntrinsicSize(t *testing.T) {
	v := BuildArch(archFixture())
	out := renderBoth(v)
	for name, est := range eachEstate(v) {
		if want := fmt.Sprintf(`width="%d" height="%d"`, est.Width, est.Height); !strings.Contains(out, want) {
			t.Errorf("%s: SVG must carry %s so it renders 1:1 and .archwrap scrolls; got:\n%s", name, want, out)
		}
		if !strings.Contains(out, fmt.Sprintf(`viewBox="0 0 %d %d"`, est.Width, est.Height)) {
			t.Errorf("%s: the viewBox must still match the intrinsic size", name)
		}
	}
	// Deterministic with the attributes as it was without them.
	if out != renderBoth(BuildArch(archFixture())) {
		t.Error("two renders of the same input differ")
	}
}

// archAlarmFixture is the flagship's real shape for this: one auto-recover
// alarm per box, plus one alarm naming a machine the estate read did not
// return.
func archAlarmFixture() ArchInput {
	in := archFixture()
	in.Inv.Resources = append(in.Inv.Resources,
		infraview.Resource{Kind: infraview.KindAlarm, ID: "a-1", Name: "auto-recover-eu-west-1",
			Attrs: map[string]string{"target": "i-123", "state": "OK", "metric": "StatusCheckFailed"}},
		infraview.Resource{Kind: infraview.KindAlarm, ID: "a-2", Name: "auto-recover-mystery",
			Attrs: map[string]string{"target": "i-999", "state": "ALARM", "metric": "StatusCheckFailed"}},
	)
	return in
}

// An alarm-bearing estate stays clean: the alarms ride the nodes they
// watch instead of standing in the flow (which is what put them under the
// IP-to-box edges), and adding them changes neither the overlap-free
// property nor determinism.
func TestLayoutAlarmBearingEstateStaysClean(t *testing.T) {
	v := BuildArch(archAlarmFixture())

	nodes := archNodes(v)
	for _, n := range nodes {
		if n.Kind == "alarm" {
			t.Fatalf("an alarm must not be a node in the flow: %+v", n)
		}
	}
	worn := map[string]int{}
	for _, n := range nodes {
		worn[n.ID] = len(n.Alarms)
	}
	// One in each picture: the box's alarm is CARLOS, the alarm on a machine
	// no box reports belongs with the rest of the account.
	for _, id := range []string{"box:carlos-eu-west-1", "machine:i-999"} {
		if worn[id] == 0 {
			t.Errorf("%s should wear the alarm that watches it: %+v", id, nodes)
		}
	}

	for name, est := range eachEstate(v) {
		for i := range est.Nodes {
			for j := i + 1; j < len(est.Nodes); j++ {
				a, b := est.Nodes[i], est.Nodes[j]
				if a.X < b.X+b.W && b.X < a.X+a.W && a.Y < b.Y+b.H && b.Y < a.Y+a.H {
					t.Fatalf("%s: %s overlaps %s", name, a.ID, b.ID)
				}
			}
		}
	}
	if renderBoth(v) != renderBoth(BuildArch(archAlarmFixture())) {
		t.Error("two builds of an alarm-bearing estate produced different SVG")
	}
}

// The ordering contract between layout and pruneDanglingEdges. LAYOUT is
// what decides which nodes are drawn — it drops the satellite kinds the page
// lists in tables instead of drawing — so the prune has to run after it, or
// the shipped ArchView carries edges to nodes nobody draws and the invariant
// rests entirely on RenderArchSVG's skip. Two halves: the two functions
// compose in that order, and a built view is already clean when it ships.
func TestPruneRunsAfterLayoutDropsSatellites(t *testing.T) {
	e := ArchEstate{
		Nodes: []Node{
			{ID: "box:a", Kind: "box", Title: "a"},
			{ID: "identity:role", Kind: "identity", Title: "carlos-box-role"},
		},
		Edges: []Edge{{From: "box:a", To: "identity:role", Kind: "runs"}},
	}
	layout(&e)
	pruneDanglingEdges(&e)
	for _, n := range e.Nodes {
		if n.ID == "identity:role" {
			t.Fatal("an identity is table-only; layout must drop it")
		}
	}
	if len(e.Edges) != 0 {
		t.Errorf("edges = %+v, want none — the only edge pointed at a node layout dropped", e.Edges)
	}

	// And on a real build carrying both drawn alarms and a partial estate:
	// pruning the shipped view again must change nothing, because BuildArch
	// already pruned AFTER laying out.
	in := archAlarmFixture()
	in.Inv.Resources = append(in.Inv.Resources, infraview.Resource{
		Kind: infraview.KindAlarm, ID: "a-gone",
		Attrs: map[string]string{"target": "i-terminated", "state": "OK"},
	})
	built := BuildArch(in)
	for name, est := range eachEstate(built) {
		before := len(est.Edges)
		pruneDanglingEdges(&est)
		if len(est.Edges) != before {
			t.Errorf("%s: a shipped view still had %d dangling edges in it", name, before-len(est.Edges))
		}
	}
}
