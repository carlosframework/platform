// `carlos status --layout` (isolated-exec design §8.4, plan 4 task 5): which
// layout each instance is on, box by box — the operator's console-backed
// view of the layout pass's own on-box classification (internal/layout's
// Pass.Classify), rather than a bucket walk with bucket credentials.
//
// GATE: the identical posture handleAPIStatusInstances already has
// (apistatusinstances.go): cliUser, then s.store.IsOperator, then a bare
// byte-identical 404 for anyone else. Registered through cliRoute with an
// EMPTY role set — this is an operator's view across the whole fleet, not a
// workload's, and no service credential of any role reaches it.
package console

import (
	"context"
	"log"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/status"
)

// apiStatusLayoutRow is one instance-kind route's layout, as the box's own
// pass classified it — see status.RowLayout, which this mirrors on the
// wire.
type apiStatusLayoutRow struct {
	Sandbox string `json:"sandbox,omitempty"`
	Host    string `json:"host"`
	Layout  string `json:"layout"`
	Reason  string `json:"reason,omitempty"`
	// Note is the pass's last non-refusal event for the host (what a move
	// quarantined or kept aside). Additive; an old CLI ignores it.
	Note string `json:"note,omitempty"`
	// Egress is the host's egress read-back as its box last sent it
	// (status.BoxMetrics.Egress, #328), nil when the box reports none.
	// Additive; an old CLI ignores it.
	Egress *apiEgress `json:"egress,omitempty"`
	// Size is the host's size cell as its box last sent it
	// (status.RowLayout.Size, #329): a size name, "in>want", or a word
	// (swap, ?, -). Empty from a box that predates sizes. Additive; an old
	// CLI ignores it.
	Size string `json:"size,omitempty"`
}

// apiEgress is one host's egress allow as root read it back from its slice
// (status.HostEgress), plus Conflicts: the held addresses the fleet-address
// report (egressReportPass) last found on a fleet box.
type apiEgress struct {
	Allowed   []string `json:"allowed,omitempty"`
	Conflicts []string `json:"conflicts,omitempty"` // allowed addresses a fleet box now holds
	Refused   []string `json:"refused,omitempty"`
	State     string   `json:"state,omitempty"`
	Detail    string   `json:"detail,omitempty"`
	// Names is each name the allow grants, as the box resolved it
	// (#1732); absent with none.
	Names []status.EgressName `json:"names,omitempty"`
}

// egressView is h on the wire, nil when the box reported nothing for the
// host. conflicts is egressConflicts' map, keyed by address: an address the
// slice holds is a conflict whichever app's allow put it on the report.
func egressView(h status.HostEgress, ok bool, conflicts map[string]string) *apiEgress {
	if !ok {
		return nil
	}
	e := &apiEgress{Allowed: h.Allowed, Refused: h.Refused, State: h.State, Detail: h.Detail, Names: h.Names}
	for _, a := range h.Allowed {
		if _, hit := conflicts[a]; hit {
			e.Conflicts = append(e.Conflicts, a)
		}
	}
	return e
}

// apiStatusLayoutBox is one box's layout report: the mode it last converged
// to, whether its snapshot is stale (status.BoxStale — the same rule every
// other private reader of status/boxes/ uses), and its rows.
type apiStatusLayoutBox struct {
	ExecSandbox *status.ExecSandbox `json:"exec_sandbox,omitempty"`
	EdgeFence   *status.EdgeFence   `json:"edge_fence,omitempty"`
	Box         string              `json:"box"`
	Mode        string              `json:"mode"`
	// Region and RegionName are the box's placement code and label from
	// the console's cached name map (region labels spec §4, labels 4),
	// both absent for a box the map does not know.
	Region     string               `json:"region,omitempty"`
	RegionName string               `json:"region_name,omitempty"`
	Stale      bool                 `json:"stale"`
	Rows       []apiStatusLayoutRow `json:"rows"`
	// Mixed is set when the box has a flat, foreign or external row
	// beside a nested one, or under a nested intent. Each of those runs as the agent's uid in the
	// agent's mount namespace, so it reaches every nested sibling's raw
	// directory: the nested rows are not isolated until none remains on
	// the box. Additive; an old CLI ignores it.
	Mixed bool `json:"mixed,omitempty"`
	// Default is set when the box is nested by the deployment's default
	// rather than a recorded intent; DefaultBlocked is why the default is
	// not in force on a box whose mode is none (design §8.6). Additive.
	Default        bool   `json:"default,omitempty"`
	DefaultBlocked string `json:"default_blocked,omitempty"`
}

// layoutMixed is the Mixed rule: a row that runs as the agent's uid with
// no namespace, which is a flat row, a foreign one (paths the pass leaves
// alone, spawned the flat way) or an external one (another supervisor's
// process, also uid carlos), on a box that is nested, either by a nested
// row beside it or by the box's intent (mode) being nested. The second
// half (plan 5) keeps the warning loud for a box that has gone nested but
// whose only remaining rows are the ones the pass cannot move: with no
// nested row left to stand beside, they would otherwise read as clean.
// Fenced and conflict rows are stopped and count for neither side.
func layoutMixed(mode string, rows []apiStatusLayoutRow) bool {
	nested, unisolated := mode == "nested", false
	for _, r := range rows {
		switch r.Layout {
		case "nested":
			nested = true
		case "flat", "foreign", "external":
			unisolated = true
		}
	}
	return nested && unisolated
}

func (s *Server) handleAPIStatusLayout(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.cliUser(w, r)
	if !ok {
		return
	}
	isOp, err := s.store.IsOperator(addr)
	if err != nil {
		log.Printf("console: api status layout: is-operator: %v", err)
		http.NotFound(w, r)
		return
	}
	if !isOp {
		http.NotFound(w, r)
		return
	}
	// systemBoxes is systemapply's own reader (apisystemupdate.go): the
	// platform's own status.LoadBoxes plus every customer fleet's boxes
	// under fleets/<name>/status/boxes/ — the same union carlos system
	// status already answers with, rather than a second, narrower one that
	// would miss fleet boxes (finding S14).
	boxes, _, err := s.systemBoxes(r.Context(), false)
	if err != nil {
		log.Printf("console: api status layout: boxes: %v", err)
		jsonError(w, http.StatusBadGateway, "could not read the fleet's box snapshots — try again")
		return
	}
	now := time.Now()
	conflicts := s.egressConflicts()
	wanted := s.processSizesByHost(r.Context())
	out := make([]apiStatusLayoutBox, 0, len(boxes))
	for _, b := range boxes {
		if b.Metrics == nil || b.Metrics.Layout == nil {
			// A box that predates layout reporting, or has no layout pass
			// armed yet (no activator running): nothing to add.
			continue
		}
		rows := make([]apiStatusLayoutRow, 0, len(b.Metrics.Layout.Rows))
		for host, rl := range b.Metrics.Layout.Rows {
			eg, ok := b.Metrics.Egress[host]
			rows = append(rows, apiStatusLayoutRow{Host: host, Layout: rl.Layout, Reason: rl.Reason, Note: rl.Note,
				Egress: egressView(eg, ok, conflicts), Size: sizeCellWithShared(rl.Size, wanted[host]), Sandbox: rl.Sandbox})
		}
		sort.Slice(rows, func(i, j int) bool { return rows[i].Host < rows[j].Host })
		region, regionName := s.boxRegion(b.Label)
		out = append(out, apiStatusLayoutBox{
			Box:            b.Label,
			ExecSandbox:    b.Metrics.Layout.ExecSandbox,
			EdgeFence:      b.Metrics.Layout.EdgeFence,
			Region:         region,
			RegionName:     regionName,
			Mode:           b.Metrics.Layout.Mode,
			Stale:          status.BoxStale(b, now, status.SnapshotPeriod),
			Rows:           rows,
			Mixed:          layoutMixed(b.Metrics.Layout.Mode, rows),
			Default:        b.Metrics.Layout.Default,
			DefaultBlocked: b.Metrics.Layout.DefaultBlocked,
		})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Box < out[j].Box })
	writeJSON(w, http.StatusOK, apiStatusLayoutReply{Boxes: out, ProcessSizePublications: s.processSizePublicationRows(r.Context())})
}

// apiStatusLayoutReply is the door's answer. ProcessSizePublications
// (#1743) is one row per live app whose process sizes are not simply
// published: owed, dropped, being repaired, repaired or removed. It is left
// out when there is none, so a deployment with no process size gets the
// reply it always got. Additive; an old CLI ignores it.
type apiStatusLayoutReply struct {
	Boxes                   []apiStatusLayoutBox        `json:"boxes"`
	ProcessSizePublications []processSizePublicationRow `json:"process_size_publications,omitempty"`
}

// processSizePublicationRows is the reply's publication rows, from the
// console's own table: one local read, and nothing from a console that
// ignores process sizes (processSizesIgnored). A read that fails is logged
// and the rows left out: they are information.
func (s *Server) processSizePublicationRows(ctx context.Context) []processSizePublicationRow {
	if s.processSizesIgnored() {
		return nil
	}
	pubs, err := s.store.ProcessSizePublications(ctx)
	if err != nil {
		log.Printf("console: api status layout: process size publications: %v", err)
		return nil
	}
	var rows []processSizePublicationRow
	for _, p := range pubs {
		if v := p.Publication.view(); v != nil {
			rows = append(rows, processSizePublicationRow{Account: p.Sqid, App: p.App, processSizePublicationView: *v})
		}
	}
	return rows
}

// workerSharedCell is a worker's size cell while it has no size of its own
// in force: the box's own word (PZ-25, internal/host/sizestatus.go), which
// the console writes for a worker the box's cell does not name.
const workerSharedCell = "shared"

// sizeCellWithShared is a row's size cell as its box sent it, with
// " <worker>:shared" added for each worker of wanted (the app's process
// sizes, worker to size) the cell has no entry for (spec §6.7): a box whose
// agent predates process sizes sends web's cell alone, and a row the size
// has not reached yet does not name the worker. A cell that already names
// every wanted worker passes through, as does every cell when nothing is
// wanted, and the cell of a row with no size read-back ("" and "-": not
// awake, not nested, or a box from before sizes; or only whitespace, which
// names no size either).
func sizeCellWithShared(cell string, wanted map[string]string) string {
	if len(wanted) == 0 || cell == "" || cell == "-" {
		return cell
	}
	fields := strings.Fields(cell)
	if len(fields) == 0 {
		return cell
	}
	named := map[string]bool{}
	for _, f := range fields[1:] {
		if worker, _, ok := strings.Cut(f, ":"); ok {
			named[worker] = true
		}
	}
	for _, worker := range slices.Sorted(maps.Keys(wanted)) {
		if !named[worker] {
			cell += " " + worker + ":" + workerSharedCell
		}
	}
	return cell
}

// processInForceCell is the worker half of a row's size cell, for the
// instances list's process_in_force: "sidekiq:12g", "sidekiq:8g>12g" or
// "sidekiq:shared" for each worker the box reports or the app sizes
// (sizeCellWithShared); "" for a row with no size read-back or no worker
// cell.
func processInForceCell(cell string, wanted map[string]string) string {
	fields := strings.Fields(sizeCellWithShared(cell, wanted))
	if len(fields) < 2 {
		return ""
	}
	return strings.Join(fields[1:], " ")
}

// processSizesByHost is each live host of an app with a process size, to
// that app's wanted sizes: what handleAPIStatusLayout adds shared cells
// from. It reads the console's table, and for each sized app its records;
// a deployment with no process size reads the one table and nothing else,
// and a console that ignores process sizes (processSizesIgnored) nothing
// at all. An app whose account or records cannot be read is logged and
// left out: its rows keep the cell their box sent.
func (s *Server) processSizesByHost(ctx context.Context) map[string]map[string]string {
	if s.processSizesIgnored() {
		return nil
	}
	apps, err := s.store.ProcessSizeApps(ctx)
	if err != nil {
		log.Printf("console: api status layout: process size apps: %v", err)
		return nil
	}
	var out map[string]map[string]string
	for _, ref := range apps {
		acct, err := s.store.AccountBySqid(ref.Sqid)
		if err != nil || acct == nil {
			log.Printf("console: api status layout: process sizes of %s/%s: account: %v", ref.Sqid, ref.App, err)
			continue
		}
		_, sizes, err := s.store.AppProcessSizes(ctx, acct.ID, ref.App)
		if err != nil || len(sizes) == 0 {
			if err != nil {
				log.Printf("console: api status layout: process sizes of %s/%s: %v", ref.Sqid, ref.App, err)
			}
			continue
		}
		recs, ok := s.policySizeRecords(ctx, acct, ref.App, "")
		if !ok {
			continue
		}
		for _, rec := range processSizeRecords(recs) {
			if out == nil {
				out = map[string]map[string]string{}
			}
			out[rec.Host] = sizes
		}
	}
	return out
}
