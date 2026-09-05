// Layout and SVG emission for /fleet/architecture. Deterministic by
// construction: layer by kind, order within a layer by one barycentre sweep
// each way, then a stable sort by node id. The same fleet must produce a
// byte-identical picture on every refresh — a diagram that reshuffles
// cannot be read for change.
//
// No JavaScript and no layout library: the console vendors its icons and
// loads nothing from a CDN, and a server-computed layout is the only way to
// keep that promise while still drawing a graph.
package console

import (
	"fmt"
	"html/template"
	"sort"
	"strings"
)

// Layer assignment by node kind — the story the page tells, left to right.
// "external" shares layer 3 with "router": nothing emits a router node yet,
// so the layer is otherwise empty, and an address leaving the estate must
// sit to the RIGHT of the record that names it, not in the zone column.
//
// Alarms are deliberately absent from this map. They were briefly given
// layer 3 — the column between the IPs and the boxes — and that column is
// the one every IP-to-box edge crosses. Nodes paint after edges, so each
// alarm covered the line running under it and the diagram read as a
// request reaching its box THROUGH an alarm. An alarm is not a hop; it is
// a property of the thing it watches, so it now rides that node as a mark
// (Node.Alarms) and no layer can put it in the way of a line.
var archLayer = map[string]int{
	"zone": 0, "record": 1, "ip": 2, "router": 3, "external": 3,
	"box": 4, "machine": 4, "apps": 5, "bucket": 6,
}

const (
	nodeW          = 190
	nodeH          = 64
	gapX           = 90
	gapY           = 26
	padding        = 24
	satelliteKinds = "identity firewall network disk certificate other"
)

func layout(v *ArchEstate) {
	// Identities, firewalls, networks, disks and certificates are listed in
	// the tables below the diagram rather than drawn: a graph that draws
	// every IAM role is a hairball, and the resource groups already carry
	// them in full. Alarms are not in this list because they are no longer
	// nodes at all — they ride the node they watch (see archLayer above).
	kept := v.Nodes[:0]
	for _, n := range v.Nodes {
		if strings.Contains(satelliteKinds, n.Kind) {
			continue
		}
		kept = append(kept, n)
	}
	v.Nodes = kept

	byLayer := map[int][]int{}
	for i := range v.Nodes {
		l := archLayer[v.Nodes[i].Kind]
		byLayer[l] = append(byLayer[l], i)
	}
	// Stable order first, so the barycentre sweeps start from a fixed
	// arrangement and cannot depend on map iteration order anywhere.
	for l := range byLayer {
		idx := byLayer[l]
		sort.Slice(idx, func(a, b int) bool { return v.Nodes[idx[a]].ID < v.Nodes[idx[b]].ID })
	}
	// One sweep forward and one back, ordering each layer by the mean row of
	// its neighbours in the adjacent layer — the standard crossing
	// reduction, and enough for a graph this shape. Ties break on node id so
	// the result cannot depend on map or slice iteration order anywhere.
	row := map[string]int{}
	for _, idx := range byLayer {
		for r, i := range idx {
			row[v.Nodes[i].ID] = r
		}
	}
	// An edge whose other end this layout does not draw carries no row to
	// average, and BuildArch prunes such edges only once layout has run.
	// Counting them would place a node by the row of something that is not
	// on the page — deterministic, but wrong.
	drawn := make(map[string]bool, len(v.Nodes))
	for _, n := range v.Nodes {
		drawn[n.ID] = true
	}
	neighbours := func(id string, forward bool) []string {
		var out []string
		for _, e := range v.Edges {
			if forward && e.To == id && drawn[e.From] {
				out = append(out, e.From)
			}
			if !forward && e.From == id && drawn[e.To] {
				out = append(out, e.To)
			}
		}
		return out
	}
	sweep := func(forward bool) {
		layers := make([]int, 0, len(byLayer))
		for l := range byLayer {
			layers = append(layers, l)
		}
		sort.Ints(layers)
		if !forward {
			for i, j := 0, len(layers)-1; i < j; i, j = i+1, j-1 {
				layers[i], layers[j] = layers[j], layers[i]
			}
		}
		for _, l := range layers {
			idx := byLayer[l]
			bary := map[string]float64{}
			for _, i := range idx {
				id := v.Nodes[i].ID
				ns := neighbours(id, forward)
				if len(ns) == 0 {
					bary[id] = float64(row[id])
					continue
				}
				sum := 0
				for _, n := range ns {
					sum += row[n]
				}
				bary[id] = float64(sum) / float64(len(ns))
			}
			sort.SliceStable(idx, func(a, b int) bool {
				ia, ib := v.Nodes[idx[a]].ID, v.Nodes[idx[b]].ID
				if bary[ia] != bary[ib] {
					return bary[ia] < bary[ib]
				}
				return ia < ib
			})
			for r, i := range idx {
				row[v.Nodes[i].ID] = r
			}
		}
	}
	sweep(true)
	sweep(false)

	maxRows := 0
	for l, idx := range byLayer {
		for r, i := range idx {
			v.Nodes[i].W, v.Nodes[i].H = nodeW, nodeH
			v.Nodes[i].X = padding + l*(nodeW+gapX)
			v.Nodes[i].Y = padding + r*(nodeH+gapY)
		}
		if len(idx) > maxRows {
			maxRows = len(idx)
		}
	}
	layers := 0
	for l := range byLayer {
		if l+1 > layers {
			layers = l + 1
		}
	}
	// An empty graph (no boxes, no inventory yet — an ungranted console on
	// day one) still has to carry a valid, positive viewBox: it is the
	// FIRST page an operator sees, not the busiest. Without this clamp
	// layers==0 and maxRows==0 drive Width/Height negative.
	if layers < 1 {
		layers = 1
	}
	if maxRows < 1 {
		maxRows = 1
	}
	v.Width = padding*2 + layers*nodeW + (layers-1)*gapX
	v.Height = padding*2 + maxRows*nodeH + (maxRows-1)*gapY
}

// RenderArchSVG emits the diagram. Every string that came from a hostname,
// a tag or a label goes through template.HTMLEscapeString — these are
// operator-supplied values from a registry and a cloud account, and the one
// thing this page must never do is execute one of them.
//
// width/height are emitted ALONGSIDE the viewBox, and they are what make the
// picture readable. An <svg> carrying only a viewBox has no intrinsic size,
// so a browser sizes it at 100% of its container and scales the drawing to
// fit: a full estate is 1918 units wide and the console's main column is
// ~1024px, which renders 13px node titles at ~7px and no scrollbar ever
// appears, because the SVG never overflows anything. With an intrinsic size
// the drawing renders 1:1 and .archwrap (overflow-x: auto) scrolls when the
// viewport is narrower — legible everywhere, at the cost of a sideways
// scroll on the widest graphs, which is the right trade for a diagram whose
// labels are the content.
// RenderArchSVG emits the diagram. Every string that came from a hostname,
// a tag or a label goes through template.HTMLEscapeString — these are
// operator-supplied values from a registry and a cloud account, and the one
// thing this page must never do is execute one of them.
//
// width/height are emitted ALONGSIDE the viewBox, and they are what make the
// picture readable. An <svg> carrying only a viewBox has no intrinsic size,
// so a browser sizes it at 100% of its container and scales the drawing to
// fit: a full estate is 1918 units wide and the console's main column is
// ~1024px, which renders 13px node titles at ~7px and no scrollbar ever
// appears, because the SVG never overflows anything. With an intrinsic size
// the drawing renders 1:1 and .archwrap (overflow-x: auto) scrolls when the
// viewport is narrower — legible everywhere, at the cost of a sideways
// scroll on the widest graphs, which is the right trade for a diagram whose
// labels are the content.
// The text-fitting budget. There are no font metrics in a server-rendered
// SVG, so the width of a string is estimated: for the ui-sans stack these
// nodes use, an average glyph runs a little over half its point size, and
// 0.58 is the ratio that keeps the longest real strings (a five-app list,
// a full instance-count line) inside the box without cutting short ones
// that would have fit. It is deliberately a little pessimistic — a string
// cut one character early costs nothing, a string one character too long
// bleeds across the neighbouring node.
const (
	titlePx    = 13
	subPx      = 11
	glyphRatio = 0.58
	textPad    = 12
	alarmR     = 5
	alarmInset = 14
	alarmStep  = 14
)

// fitText cuts s to the pixels available, appending an ellipsis when it
// has to. The full string is never lost — RenderArchSVG puts it in the
// node's hover title.
func fitText(s string, px, avail int) string {
	if avail <= 0 || s == "" {
		return ""
	}
	max := int(float64(avail) / (float64(px) * glyphRatio))
	r := []rune(s)
	if max < 1 {
		return "…"
	}
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}

// alarmRow is the y centre of the alarm marks: near the node's BOTTOM edge,
// below the subtitle's baseline, not on the title's line.
//
// They used to share the title's line, and the title had to stop before
// running underneath them — an `alarmRoom` helper reserved
// len(Alarms)*alarmStep + alarmR pixels of it. With the two alarms every
// flagship box has carried since 2026-08-28 that left 133px of a 190px node,
// which at 13px and the 0.58 glyph ratio is 17 characters, and every flagship
// box is named `carlos-flagship-XX`: 18. Each one truncated exactly one
// character before the character that tells it apart from the other three
// (discussion #9), which is the worst available place to run out of room.
//
// The alarms did not need that space. A node is 64 tall and carries two
// baselines, at +24 and +44; a 5px mark centred at +56 clears the subtitle's
// descenders and sits inside the rect's rounded corner. So the marks moved
// down and BOTH lines of text got the node's full width back. #322 fixed text
// overflowing its box by taking width away from the title; this gives it back
// without putting the overflow back.
func alarmRow(n Node) int { return n.Y + n.H - 8 }

// nodeTitleText is the node in full for the hover title: what the boxes
// say, plus every alarm riding it, none of it truncated.
func nodeTitleText(n Node) string {
	out := n.Title
	if n.Subtitle != "" {
		out += " — " + n.Subtitle
	}
	for _, a := range n.Alarms {
		out += " · " + a.Name + " " + a.State
	}
	return out
}

func RenderArchSVG(v ArchEstate) template.HTML {
	var b strings.Builder
	fmt.Fprintf(&b, `<svg class="archsvg" width="%d" height="%d" viewBox="0 0 %d %d" role="img" aria-label="Deployment architecture">`,
		v.Width, v.Height, v.Width, v.Height)
	pos := map[string]Node{}
	for _, n := range v.Nodes {
		pos[n.ID] = n
	}
	// Edges first so nodes paint over them.
	for _, e := range v.Edges {
		from, okF := pos[e.From]
		to, okT := pos[e.To]
		if !okF || !okT {
			// The second net only: BuildArch prunes dangling edges after
			// layout, so a built view never reaches here. A caller that
			// hand-assembles an ArchView still cannot make this function
			// dereference a node it has not been given.
			continue
		}
		x1, y1 := from.X+from.W, from.Y+from.H/2
		x2, y2 := to.X, to.Y+to.H/2
		if archLayer[to.Kind]-archLayer[from.Kind] > 1 {
			// A LAYER-SKIPPING edge, routed around the columns it skips
			// rather than through them.
			//
			// The plain three-segment route below turns at the midpoint,
			// which for a skipping edge is inside an intervening node
			// COLUMN. Nodes paint after edges, so the line ran under a node
			// and came out the other side, and the picture read as a
			// continuous chain through a hop that does not exist: on the
			// flagship, `13.55.0.44 -> carlos-flagship-au` passed straight
			// under `10 inbound-smtp.eu-west-1…`, whose MX target is a dead
			// end with no outgoing edge at all, and a reader had no way to
			// know (discussion #9).
			//
			// This is the same failure archgraph.go records as the reason
			// alarms stopped being nodes — an edge running under a node
			// makes the picture read as a request flowing through it. It was
			// fixed for the alarm column and not for edges.
			//
			// The lane is below every node, so it crosses nothing, and both
			// vertical runs sit in the middle of an inter-layer GAP (90 wide,
			// nodes never enter it) rather than in a column. Skipping edges
			// share one lane and read as a bus, which is honest: they are the
			// edges that do not follow the left-to-right story.
			lane := v.Height - padding/2
			fmt.Fprintf(&b, `<path class="archedge archedge-skip" d="M%d %d H%d V%d H%d V%d H%d" />`,
				x1, y1, x1+gapX/2, lane, x2-gapX/2, y2, x2)
			continue
		}
		mid := (x1 + x2) / 2
		fmt.Fprintf(&b, `<path class="archedge" d="M%d %d H%d V%d H%d" />`, x1, y1, mid, y2, x2)
	}
	for _, n := range v.Nodes {
		fmt.Fprintf(&b, `<g class="archnode archnode-%s">`, template.HTMLEscapeString(n.Kind))
		// The hover title carries the node in full — every string below is
		// cut to the rect, and this is where the untruncated version lives
		// (it is also what a screen reader reads for the group).
		fmt.Fprintf(&b, `<title>%s</title>`, template.HTMLEscapeString(nodeTitleText(n)))
		fmt.Fprintf(&b, `<rect x="%d" y="%d" width="%d" height="%d" rx="8" />`, n.X, n.Y, n.W, n.H)
		fmt.Fprintf(&b, `<text x="%d" y="%d" class="archtitle">%s</text>`,
			n.X+textPad, n.Y+24, template.HTMLEscapeString(fitText(n.Title, titlePx, n.W-2*textPad)))
		if n.Subtitle != "" {
			fmt.Fprintf(&b, `<text x="%d" y="%d" class="archsub">%s</text>`,
				n.X+textPad, n.Y+44, template.HTMLEscapeString(fitText(n.Subtitle, subPx, n.W-2*textPad)))
		}
		// One mark per alarm, bottom-right, filling leftwards. A firing alarm
		// gets its own class so it reads as different at a glance rather
		// than only in the words of its hover title.
		for i, a := range n.Alarms {
			cls := "archalarm"
			if a.Firing {
				cls = "archalarm archalarm-firing"
			}
			cx := n.X + n.W - alarmInset - i*alarmStep
			fmt.Fprintf(&b, `<circle class="%s" cx="%d" cy="%d" r="%d"><title>%s</title></circle>`,
				cls, cx, alarmRow(n), alarmR,
				template.HTMLEscapeString(a.Name+" "+a.State))
		}
		b.WriteString(`</g>`)
	}
	b.WriteString(`</svg>`)
	return template.HTML(b.String())
}
