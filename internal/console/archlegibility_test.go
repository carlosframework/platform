package console

import (
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/infraview"
)

// TestNoNodeSitsOnAnEdgePath is the invariant the alarm column broke: a
// node that is not an endpoint of an edge must not sit ON that edge's
// path. Nodes paint after edges, so a node standing in the middle of a
// line hides it and the picture reads as a connection that does not
// exist — an IP appearing to reach its box THROUGH an alarm.
//
// The edge is drawn as three segments (out, across, in), so the check is
// the two horizontal runs at the endpoints' own y values plus the vertical
// hop between them.
func TestNoNodeSitsOnAnEdgePath(t *testing.T) {
	// Per picture: a node in the other diagram cannot obscure this one's
	// lines, and coordinates only mean anything inside one picture.
	for name, est := range eachBand(BuildArch(archFixture())) {
		pos := map[string]Node{}
		for _, n := range est.Nodes {
			pos[n.ID] = n
		}
		for _, e := range est.Edges {
			from, to := pos[e.From], pos[e.To]
			x1, y1 := from.X+from.W, from.Y+from.H/2
			x2, y2 := to.X, to.Y+to.H/2
			mid := (x1 + x2) / 2
			for _, n := range est.Nodes {
				if n.ID == e.From || n.ID == e.To {
					continue
				}
				if segmentHitsNode(x1, mid, y1, n) || segmentHitsNode(mid, x2, y2, n) ||
					verticalHitsNode(mid, y1, y2, n) {
					t.Errorf("%s: edge %s -> %s passes through node %s (%d,%d %dx%d)",
						name, e.From, e.To, n.ID, n.X, n.Y, n.W, n.H)
				}
			}
		}
	}
}

func segmentHitsNode(xa, xb, y int, n Node) bool {
	if xa > xb {
		xa, xb = xb, xa
	}
	return y > n.Y && y < n.Y+n.H && xb > n.X && xa < n.X+n.W
}

func verticalHitsNode(x, ya, yb int, n Node) bool {
	if ya > yb {
		ya, yb = yb, ya
	}
	return x > n.X && x < n.X+n.W && yb > n.Y && ya < n.Y+n.H
}

// TestAlarmsRideTheNodeTheyWatch: an alarm is a property OF the thing it
// watches, so it is drawn on that node rather than as a node of its own in
// the flow. A firing alarm must be distinguishable from a healthy one by
// something other than its wording.
func TestAlarmsRideTheNodeTheyWatch(t *testing.T) {
	in := archFixture()
	in.Inv.Resources = append(in.Inv.Resources,
		infraview.Resource{Provider: "aws", Kind: infraview.KindAlarm, NativeType: "cloudwatch:alarm",
			ID: "arn:alarm/ok", Name: "carlos-eu-west-1-auto-recover", Region: "eu-west-1",
			Attrs: map[string]string{"state": "OK", "metric": "StatusCheckFailed_System", "target": "i-123"}},
		infraview.Resource{Provider: "aws", Kind: infraview.KindAlarm, NativeType: "cloudwatch:alarm",
			ID: "arn:alarm/firing", Name: "carlos-eu-west-1-cpu", Region: "eu-west-1",
			Attrs: map[string]string{"state": "ALARM", "metric": "CPUUtilization", "target": "i-123"}},
	)
	v := BuildArch(in)

	if n := nodeByID(v, "alarm:arn:alarm/ok"); n != nil {
		t.Fatalf("an alarm must not be drawn as its own node in the flow: %+v", n)
	}
	box := nodeByID(v, "box:carlos-eu-west-1")
	if box == nil {
		t.Fatal("no box node")
	}
	if len(box.Alarms) != 2 {
		t.Fatalf("box carries %d alarms, want 2: %+v", len(box.Alarms), box.Alarms)
	}
	var firing, ok bool
	for _, a := range box.Alarms {
		if a.Name == "carlos-eu-west-1-cpu" && a.Firing {
			firing = true
		}
		if a.Name == "carlos-eu-west-1-auto-recover" && !a.Firing {
			ok = true
		}
	}
	if !firing || !ok {
		t.Errorf("firing state not carried per alarm: %+v", box.Alarms)
	}

	out := renderBoth(v)
	if !strings.Contains(out, "archalarm-firing") {
		t.Error("a firing alarm must render differently from a healthy one")
	}
	if !strings.Contains(out, "carlos-eu-west-1-cpu ALARM") {
		t.Error("the alarm's name and state must be reachable on the node (hover title)")
	}
}

// TestSVGTextIsFittedToItsBox: nothing may bleed past the rect it belongs
// to. The full string stays reachable as the node's hover title, so
// truncation costs nothing but the overflow.
func TestSVGTextIsFittedToItsBox(t *testing.T) {
	in := archFixture()
	v := BuildArch(in)
	long := "console, kass, keymail, platform-site, woodstar, status, carloku-site"
	// A box's apps line is the longest string on the page and the one most
	// likely to bleed. Written into the BAND's own node slice — Nodes() is a
	// fresh copy per call, so mutating what it returns would change nothing
	// and this test would pass by drawing the untouched fixture.
	touched := false
	for bi := range v.CARLOS.Bands {
		for i := range v.CARLOS.Bands[bi].Nodes {
			if v.CARLOS.Bands[bi].Nodes[i].Kind != "box" {
				continue
			}
			v.CARLOS.Bands[bi].Nodes[i].Extra = []string{
				long, "static 3 · resident 4 · hibernating 2 · awake 6 · asleep 3",
			}
			touched = true
		}
	}
	if !touched {
		t.Fatal("no box node to widen — the fixture stopped exercising this")
	}
	out := renderBoth(v)
	if strings.Contains(out, ">"+long+"<") {
		t.Error("a title wider than its rect must be truncated, not drawn past the box")
	}
	if !strings.Contains(out, "…") {
		t.Error("truncated text must show an ellipsis")
	}
	if !strings.Contains(out, long) {
		t.Error("the full string must survive as the node's hover title")
	}
}

// TestByoBoxIsNotPriced: the platform does not pay for a box it does not
// own, so a bring-your-own machine gets no monthly figure and no
// "priced by the default spec" chip — a price there would be a claim about
// someone else's bill.
func TestByoBoxIsNotPriced(t *testing.T) {
	v := BuildArch(archFixture())
	for _, c := range v.Boxes {
		if c.CloudID != "" {
			continue
		}
		if c.USDMonth != 0 {
			t.Errorf("BYO box %s priced at %v", c.Label, c.USDMonth)
		}
		for _, d := range c.Drift {
			if strings.Contains(d, "default spec") {
				t.Errorf("BYO box %s carries a pricing-drift chip: %q", c.Label, d)
			}
		}
	}
}
