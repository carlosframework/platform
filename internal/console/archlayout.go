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
// "alarm" is the one satellite that is DRAWN (spec §6.4). It shares that
// same layer 3, which puts it in the column immediately LEFT of the boxes
// and machines: its `watches` edge then reads left-to-right like every
// other edge on the page, it costs no extra width because that column is
// reserved anyway, and the barycentre sweep below orders it by the row of
// the thing it watches — which is what "anchored to its owner" amounts to
// in a layered layout. Non-overlap is structural: every node in a layer
// gets its own row index.
var archLayer = map[string]int{
	"zone": 0, "record": 1, "ip": 2, "router": 3, "external": 3, "alarm": 3,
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

func layout(v *ArchView) {
	// Identities, firewalls, networks, disks and certificates are listed in
	// the tables below the diagram rather than drawn: a graph that draws
	// every IAM role is a hairball, and the resource groups already carry
	// them in full. Alarms are the exception and are drawn — they are few
	// (one auto-recover alarm per box on this fleet) and an armed alarm
	// beside the box it watches is exactly the operator-facing fact this
	// page exists to surface.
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
func RenderArchSVG(v ArchView) template.HTML {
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
		mid := (x1 + x2) / 2
		fmt.Fprintf(&b, `<path class="archedge" d="M%d %d H%d V%d H%d" />`, x1, y1, mid, y2, x2)
	}
	for _, n := range v.Nodes {
		fmt.Fprintf(&b, `<g class="archnode archnode-%s">`, template.HTMLEscapeString(n.Kind))
		fmt.Fprintf(&b, `<rect x="%d" y="%d" width="%d" height="%d" rx="8" />`, n.X, n.Y, n.W, n.H)
		fmt.Fprintf(&b, `<text x="%d" y="%d" class="archtitle">%s</text>`,
			n.X+12, n.Y+24, template.HTMLEscapeString(n.Title))
		if n.Subtitle != "" {
			fmt.Fprintf(&b, `<text x="%d" y="%d" class="archsub">%s</text>`,
				n.X+12, n.Y+44, template.HTMLEscapeString(n.Subtitle))
		}
		b.WriteString(`</g>`)
	}
	b.WriteString(`</svg>`)
	return template.HTML(b.String())
}
