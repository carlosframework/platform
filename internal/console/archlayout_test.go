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
	a := RenderArchSVG(BuildArch(archFixture()))
	b := RenderArchSVG(BuildArch(archFixture()))
	if a != b {
		t.Fatal("two builds of the same input produced different SVG")
	}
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
	for _, n := range v.Nodes {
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
	for i := range v.Nodes {
		for j := i + 1; j < len(v.Nodes); j++ {
			a, b := v.Nodes[i], v.Nodes[j]
			if a.X < b.X+b.W && b.X < a.X+a.W && a.Y < b.Y+b.H && b.Y < a.Y+a.H {
				t.Fatalf("%s overlaps %s", a.ID, b.ID)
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
	out := string(RenderArchSVG(BuildArch(in)))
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
	if len(v.Nodes) != 0 {
		t.Fatalf("this fixture is expected to draw no nodes at all, got %d", len(v.Nodes))
	}
	if v.Width <= 0 || v.Height <= 0 {
		t.Fatalf("Width/Height must be positive even with zero nodes: %dx%d", v.Width, v.Height)
	}
	out := string(RenderArchSVG(v))
	if !strings.Contains(out, "viewBox=") {
		t.Error("SVG must carry a viewBox even when the graph is empty")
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
	out := string(RenderArchSVG(v))
	if want := fmt.Sprintf(`width="%d" height="%d"`, v.Width, v.Height); !strings.Contains(out, want) {
		t.Errorf("SVG must carry %s so it renders 1:1 and .archwrap scrolls; got:\n%s", want, out)
	}
	if !strings.Contains(out, fmt.Sprintf(`viewBox="0 0 %d %d"`, v.Width, v.Height)) {
		t.Error("the viewBox must still match the intrinsic size")
	}
	// Deterministic with the attributes as it was without them.
	if out != string(RenderArchSVG(BuildArch(archFixture()))) {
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

// Alarms are DRAWN, as satellites in the column immediately left of the
// thing they watch — an armed auto-recover alarm beside its box is the
// operator-facing fact this page exists to surface. Left of, not right of,
// so the `watches` edge reads in the same direction as every other edge.
func TestLayoutDrawsAlarmSatellites(t *testing.T) {
	v := BuildArch(archAlarmFixture())
	x := map[string]int{}
	for _, n := range v.Nodes {
		x[n.ID] = n.X
	}
	for _, c := range []struct{ alarm, watched string }{
		{"alarm:a-1", "box:carlos-eu-west-1"},
		{"alarm:a-2", "machine:i-999"},
	} {
		if _, ok := x[c.alarm]; !ok {
			t.Fatalf("%s was dropped by layout: %+v", c.alarm, v.Nodes)
		}
		if !hasEdge(v, c.alarm, c.watched) {
			t.Fatalf("%s must watch %s: %+v", c.alarm, c.watched, v.Edges)
		}
		if x[c.alarm] >= x[c.watched] {
			t.Errorf("%s at x=%d must sit left of %s at x=%d", c.alarm, x[c.alarm], c.watched, x[c.watched])
		}
	}
	for i := range v.Nodes {
		for j := i + 1; j < len(v.Nodes); j++ {
			a, b := v.Nodes[i], v.Nodes[j]
			if a.X < b.X+b.W && b.X < a.X+a.W && a.Y < b.Y+b.H && b.Y < a.Y+a.H {
				t.Fatalf("%s overlaps %s", a.ID, b.ID)
			}
		}
	}
	if RenderArchSVG(v) != RenderArchSVG(BuildArch(archAlarmFixture())) {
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
	v := ArchView{
		Nodes: []Node{
			{ID: "box:a", Kind: "box", Title: "a"},
			{ID: "identity:role", Kind: "identity", Title: "carlos-box-role"},
		},
		Edges: []Edge{{From: "box:a", To: "identity:role", Kind: "runs"}},
	}
	layout(&v)
	pruneDanglingEdges(&v)
	if hasNode(v, "identity:role") {
		t.Fatal("an identity is table-only; layout must drop it")
	}
	if len(v.Edges) != 0 {
		t.Errorf("edges = %+v, want none — the only edge pointed at a node layout dropped", v.Edges)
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
	before := len(built.Edges)
	pruneDanglingEdges(&built)
	if len(built.Edges) != before {
		t.Errorf("a shipped view still had %d dangling edges in it", before-len(built.Edges))
	}
}
