package main

// `carlos status --instances` — who is using what right now (discussion #11).
//
// The question "which account is using what on this box?" had no terminal
// answer. Every door holding it gated on a browser session, and the last
// person who needed it read four boxes' metrics objects and nine accounts'
// usage objects out of the bucket with `aws s3 cp` — which AGENTS.md's
// "operate via API and CLI" rule names as a product gap rather than a path.
//
// Console-backed, unlike `--live`. `--live` reads the status bucket with the
// operator's own bucket credentials, which is exactly the move this verb
// exists to make unnecessary: the console already sweeps the per-unit
// readings for its own browser page, and the account each unit belongs to is
// a registry join only the console can do.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// statusInstanceRow is one awake instance, as the console answers it
// (internal/console/apistatusinstances.go). Declared here rather than
// imported, the convention every other CLI-side wire struct follows.
//
// CPU and Mem are pointers because a missing reading is a real state — a unit
// seen for the first time has no CPU delta yet — and printing it as 0 would
// be printing a number an operator might act on.
type statusInstanceRow struct {
	Box      string   `json:"box"`
	Unit     string   `json:"unit"`
	Host     string   `json:"host"`
	Account  string   `json:"account"`
	App      string   `json:"app"`
	CPU      *float64 `json:"cpu"`
	Mem      *int64   `json:"mem_bytes"`
	Platform bool     `json:"platform"`
	// Unattributed is an instance whose owner the console cannot establish
	// (#390); Account and App are empty. Absent from an older console.
	Unattributed bool `json:"unattributed"`
	// Region and RegionName are the box's placement code and label (region
	// labels spec §4); "" from an older console or for a box it cannot name.
	Region     string `json:"region"`
	RegionName string `json:"region_name"`
	// Fleet is the fleet the box belongs to, "" for a platform box; and the
	// 48h mean and peak readings (#1716). All absent from an older console.
	Fleet   string   `json:"fleet"`
	CPUMean *float64 `json:"cpu_mean"`
	CPUPeak *float64 `json:"cpu_peak"`
	MemMean *int64   `json:"mem_mean_bytes"`
	MemPeak *int64   `json:"mem_peak_bytes"`
	// RequestsPerHour is averaged since 00:00 UTC yesterday (#1716); absent
	// from an older console or with no usage counted.
	RequestsPerHour *float64 `json:"requests_per_hour"`
}

func (s *apiSession) statusInstanceList(ctx context.Context, account string) (statusInstancesAnswer, error) {
	path := "/api/cli/status/instances"
	if account != "" {
		path += "?account=" + url.QueryEscape(account)
	}
	status, body, err := s.getJSON(ctx, path)
	if err != nil {
		return statusInstancesAnswer{}, err
	}
	if status != http.StatusOK {
		if status == http.StatusNotFound {
			// The same bare 404 an unknown route gives, and deliberately so:
			// the answer names other people's accounts, so the refusal says
			// nothing about them and nothing about who holds the operator
			// bit. Which leaves this message covering both readings, because
			// the caller genuinely cannot tell them apart from here.
			return statusInstancesAnswer{}, errors.New("not found — this needs the fleet-operator bit on your account, " +
				"or this console predates `carlos status --instances` (deploy a console built from current main)")
		}
		return statusInstancesAnswer{}, apiErrorFromBody(status, body)
	}
	var out struct {
		Instances    []statusInstanceRow `json:"instances"`
		FleetsUnread []string            `json:"fleets_unread"`
		BoxesRefused []string            `json:"fleet_boxes_refused"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return statusInstancesAnswer{}, fmt.Errorf("status instances: unreadable response: %w", err)
	}
	return statusInstancesAnswer{Rows: out.Instances, FleetsUnread: out.FleetsUnread, BoxesRefused: out.BoxesRefused}, nil
}

func statusInstances(w io.Writer, consoleFlag, account string) error {
	sess, err := resolveMode(consoleFlag)
	if err != nil {
		return err
	}
	if sess == nil {
		return errors.New("carlos status --instances works through a console, and this shell is in direct bucket mode\n" +
			"(CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR is set). Unset the store env and run:\n" +
			"carlos auth login --console <url>")
	}
	ans, err := sess.statusInstanceList(context.Background(), account)
	if err != nil {
		return fmt.Errorf("status --instances: %w", err)
	}
	printStatusInstancesReport(w, ans.Rows, account, ans.FleetsUnread, ans.BoxesRefused)
	return nil
}

// statusInstancesAnswer is the door's answer: the rows, each fleet it
// could not read, and each fleet box ("<fleet>/<box>") whose readings were
// past its limits (#1716).
type statusInstancesAnswer struct {
	Rows                       []statusInstanceRow
	FleetsUnread, BoxesRefused []string
}

func printStatusInstances(w io.Writer, rows []statusInstanceRow, account string) {
	printStatusInstancesReport(w, rows, account, nil, nil)
}

// printStatusInstancesReport is the table, then each fleet the console
// could not read and each fleet box whose readings it refused (#1716):
// named, because their instances or hours are missing from the rows.
func printStatusInstancesReport(w io.Writer, rows []statusInstanceRow, account string, unread, refused []string) {
	defer func() {
		for _, f := range unread {
			mutedf(w, statusInstancesCopy.FleetUnread, textCell(f))
		}
		for _, b := range refused {
			mutedf(w, statusInstancesCopy.BoxRefused, textCell(b))
		}
	}()
	if len(rows) == 0 {
		if account != "" {
			mutedf(w, "no awake instances for %s right now", account)
		} else {
			mutedf(w, "no awake instances right now")
		}
		return
	}
	t := newTable(w)
	fmt.Fprintln(t, strings.ReplaceAll(statusInstancesCopy.Header, "  ", "\t"))
	for _, r := range rows {
		host, app := r.Host, r.App
		if r.Platform {
			// A unit that matched no route: the console's own unit, the
			// agent, system units. Named as what it is rather than left as
			// two blank cells a reader would take for missing data — an
			// operator asking what is on the box wants the box's own
			// overhead in the picture.
			host, app = r.Unit, "(platform)"
		}
		if r.Unattributed {
			// An instance whose owner the console cannot establish: named
			// by its host, with the reason under the table, rather than
			// filed under the platform.
			app = statusInstancesCopy.Unattributed
		}
		fmt.Fprintf(t, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			dashIfEmpty(textCell(r.Fleet)), textCell(r.Box), statusRegionCell(r.Region, r.RegionName), dashIfEmpty(textCell(host)), dashIfEmpty(textCell(r.Account)), dashIfEmpty(textCell(app)),
			cpuCell(r.CPU), memCell(r.Mem),
			cpuCell(r.CPUMean)+"/"+cpuCell(r.CPUPeak), memCell(r.MemMean)+"/"+memCell(r.MemPeak), rateCell(r.RequestsPerHour))
	}
	t.Flush()
	// Both said every time, because both are ways a short list misleads.
	//
	// A hibernating instance has no process, so it has no cgroup and no
	// reading — it is not in this list and its absence is not evidence that
	// it does not exist. The question this verb answers is "right now", and
	// that limit belongs next to the answer.
	mutedf(w, "(awake instances only — a hibernating instance has no process to measure)")
	mutedf(w, "%s", statusInstancesCopy.WindowNote)
	// Said only when it applies: since #390 the console joins every box's
	// readings to the instance records, so an instance on another box is
	// its tenant's. What is left is an instance nothing can be shown to own.
	for _, r := range rows {
		if r.Unattributed {
			mutedf(w, "%s", statusInstancesCopy.UnattributedNote)
			break
		}
	}
}

// statusInstancesCopy is `carlos status --instances`' new copy (#390; Luna
// passes 2026-10-26, docs/superpowers/notes/LUNA-COPY-REVIEW-USAGE-ATTRIBUTION*.md).
var statusInstancesCopy = struct {
	Unattributed, UnattributedNote string
	// #1716 (fleet boxes, the 48h window, requests per hour): approved
	// copy, Luna review by Paul's delegation 2026-12-05, the help text in
	// cli.go's statusUsage with them. Header's columns are separated by two
	// spaces; the table takes them as its tab stops.
	Header, WindowNote, FleetUnread string
	// BoxRefused: "<fleet>/<box>" (stopping rule 2, option 1); Luna
	// review by Paul's delegation 2026-12-05.
	BoxRefused string
}{
	Unattributed:     "(unattributed)",
	UnattributedNote: "(unattributed: neither its box nor its hostname identifies its account, so its usage counts against no account)",
	Header:           "FLEET  BOX  REGION  HOST  ACCOUNT  APP  CPU  MEM  CPU 48H  MEM 48H  REQ/H",
	WindowNote:       "(48H columns: mean/peak over the last 48 hours. REQ/H: requests per hour since 00:00 UTC yesterday)",
	FleetUnread:      "(could not read readings for fleet %s, so its instances are missing)",
	BoxRefused:       "(fleet box %s sent readings that exceeded the limits, so some of its hours are left out)",
}

// statusLayoutRow is one host's layout, as the console answers it
// (internal/console/apistatuslayout.go). Declared here rather than
// imported, the same wire-struct convention statusInstanceRow above
// follows.
type statusLayoutRow struct {
	Sandbox string `json:"sandbox"`
	Host    string `json:"host"`
	Layout  string `json:"layout"`
	Reason  string `json:"reason"`
	Note    string `json:"note"`
	// Egress is the host's egress read-back (#328); nil from an older
	// console or when the box reports none.
	Egress *apiEgress `json:"egress"`
	// Size is the host's size cell (#329): a size name, "in>want" while a
	// new size waits for a cold start, or swap, ? or -. Empty from an older
	// console or box, which prints "-".
	Size string `json:"size"`
}

// Copy for `carlos status --layout`. The pending-size text is approved
// (plan 3 IP3-04 and IP3-09); the sandbox copy follows the delegated Luna review.
const (
	// Instance sandbox heading approved by the delegated Luna review.
	statusLayoutHeading     = "BOX  REGION  HOST  LAYOUT  INSTANCE-SANDBOX  SIZE  EGRESS  REASON"
	statusLayoutSizePending = "A size after > is the wanted size. A larger size takes effect at the instance's next start or deploy; a smaller size waits for a cold start. Restart the instance to apply the new memory size now."
)

// statusLayoutBox is one box's layout report.
type statusLayoutBox struct {
	ExecSandbox *statusExecSandbox `json:"exec_sandbox"`
	EdgeFence   *statusEdgeFence   `json:"edge_fence"`
	Box         string             `json:"box"`
	Mode        string             `json:"mode"`
	Stale       bool               `json:"stale"`
	Rows        []statusLayoutRow  `json:"rows"`
	Mixed       bool               `json:"mixed"`
	// Default: nested by the deployment's default, not a recorded intent;
	// DefaultBlocked: why the default is not in force on this box.
	Default        bool   `json:"default"`
	DefaultBlocked string `json:"default_blocked"`
	// Region and RegionName are the box's placement code and label (region
	// labels spec §4); "" from an older console or for a box it cannot name.
	Region     string `json:"region"`
	RegionName string `json:"region_name"`
}

// statusProcessSizePublication is one app's process sizes publication
// state in the layout reply (the console's processSizePublicationRow,
// #1743): the app, by its account's sqid, and the state's view.
type statusProcessSizePublication struct {
	Account string `json:"account"`
	App     string `json:"app"`
	apiProcessSizePublication
}

// statusLayoutAnswer is the layout door's reply: the boxes, and one row per
// app whose process sizes are not simply published (absent from an older
// console, and when there is none).
type statusLayoutAnswer struct {
	Boxes                   []statusLayoutBox              `json:"boxes"`
	ProcessSizePublications []statusProcessSizePublication `json:"process_size_publications"`
}

// Copy for the process sizes under `carlos status --layout` (#1743): rows
// of docs/superpowers/plans/2026-12-07-process-sizes-copy.md, approved by
// Luna.
const (
	statusProcessSizeLine = "process sizes of app {app} in account {account}: {state}"                                                                                                                                                                                      // PZ-48
	statusProcessShared   = "a worker shown as shared has a process size set but no slice of its own at that size. it may be running in its copy's slice, not running, or on a box that does not know the size. it takes the size at its next start on a box that knows it" // PZ-26
)

// printProcessSizeStatus is what `carlos status --layout` says of process
// sizes after the table and the box notes: one line per app whose
// publication state has a line (PZ-48 with processSizeStateText), in the
// console's order, then the shared note (PZ-26) once, last, when any SIZE
// cell names a worker as shared. Nothing when neither applies, so a
// deployment with no process size prints what it always did.
func printProcessSizeStatus(w io.Writer, boxes []statusLayoutBox, pubs []statusProcessSizePublication) {
	first := true
	for i := range pubs {
		state := processSizeStateText(&pubs[i].apiProcessSizePublication, nil)
		if state == "" {
			continue
		}
		if first {
			fmt.Fprintln(w)
			first = false
		}
		fmt.Fprintln(w, fillLinkCopy(statusProcessSizeLine, "app", pubs[i].App, "account", pubs[i].Account, "state", state))
	}
	for _, b := range boxes {
		for _, r := range b.Rows {
			for _, cell := range strings.Fields(r.Size) {
				if strings.HasSuffix(cell, ":shared") {
					fmt.Fprintf(w, "\n%s\n", statusProcessShared)
					return
				}
			}
		}
	}
}

func (s *apiSession) statusLayoutList(ctx context.Context) ([]statusLayoutBox, error) {
	got, err := s.statusLayoutRead(ctx)
	return got.Boxes, err
}

// statusLayoutRead is the layout door's whole reply.
func (s *apiSession) statusLayoutRead(ctx context.Context) (statusLayoutAnswer, error) {
	status, body, err := s.getJSON(ctx, "/api/cli/status/layout")
	if err != nil {
		return statusLayoutAnswer{}, err
	}
	if status != http.StatusOK {
		if status == http.StatusNotFound {
			// The same bare 404 an unknown route gives, and for the same
			// reason statusInstanceList's own comment gives: the answer
			// names every box's own layout, so the refusal must say
			// nothing about whether the caller holds the operator bit.
			return statusLayoutAnswer{}, errors.New("not found. this needs the fleet-operator bit on your account, " +
				"or this console predates `carlos status --layout` (deploy a console built from current main)")
		}
		return statusLayoutAnswer{}, apiErrorFromBody(status, body)
	}
	var out statusLayoutAnswer
	if err := json.Unmarshal(body, &out); err != nil {
		return statusLayoutAnswer{}, fmt.Errorf("status layout: unreadable response: %w", err)
	}
	return out, nil
}

func statusLayout(w io.Writer, consoleFlag string) error {
	sess, err := resolveMode(consoleFlag)
	if err != nil {
		return err
	}
	if sess == nil {
		return errors.New("carlos status --layout works through a console, and this shell is in direct bucket mode\n" +
			"(CARLOS_DEPLOYMENT_BUCKET/CARLOS_DEPLOYMENT_DIR is set). Unset the store env and run:\n" +
			"carlos auth login --console <url>")
	}
	got, err := sess.statusLayoutRead(context.Background())
	if err != nil {
		return fmt.Errorf("status --layout: %w", err)
	}
	printStatusLayout(w, got.Boxes)
	printProcessSizeStatus(w, got.Boxes, got.ProcessSizePublications)
	return nil
}

// printStatusLayout renders the door's answer as one row per host, sorted
// by box then host so two runs diff on the fleet rather than on request
// order. Box summaries include reports with no instance rows.
func printStatusLayout(w io.Writer, boxes []statusLayoutBox) {
	type line struct{ box, region, host, layout, sandbox, size, egress, reason string }
	pending := false
	var lines []line
	for _, b := range boxes {
		name := b.Box
		if b.Stale {
			name += " (stale)"
		}
		// Nested by default is said on the box, not implied by its rows:
		// an operator reading nested rows must be able to tell a box that
		// was migrated on purpose from one that moved on its own.
		if b.Default {
			name += " (nested by default)"
		}
		for _, r := range b.Rows {
			// A note is an event, not a refusal; it shares the column so
			// the heading stays the approved one.
			reason := r.Reason
			for _, more := range []string{r.Note, egressReason(r.Egress)} {
				if more == "" {
					continue
				}
				if reason != "" {
					reason += "; "
				}
				reason += more
			}
			size := r.Size
			if size == "" {
				size = "-"
			}
			if strings.Contains(size, ">") {
				pending = true
			}
			// REGION (region labels §5 row 23): the console's label, else
			// its code, else this table's dash.
			region := placeOr(b.RegionName, b.Region)
			if region == "" {
				region = "-"
			}
			lines = append(lines, line{name, region, r.Host, r.Layout, sandboxWord(r.Sandbox), size, egressCell(r.Egress), reason})
		}
	}
	if len(boxes) == 0 {
		mutedf(w, "no boxes have reported a layout yet")
		return
	}
	sort.Slice(lines, func(i, j int) bool {
		if lines[i].box != lines[j].box {
			return lines[i].box < lines[j].box
		}
		return lines[i].host < lines[j].host
	})
	fmt.Fprintln(w, statusLayoutHeading)
	for _, l := range lines {
		reason := l.reason
		if reason == "" {
			reason = "-"
		}
		fmt.Fprintf(w, "%s  %s  %s  %s  %s  %s  %s  %s\n", l.box, l.region, l.host, l.layout, l.sandbox, l.size, l.egress, reason)
	}
	printExecSandboxStatus(w, boxes)
	printEdgeFenceStatus(w, boxes)
	// A size cell "in>want" is a new size waiting for a cold start (a
	// populated slice is not shrunk live, and under host claims no size
	// changes live). Said once, whatever the number of such rows.
	if pending {
		fmt.Fprintf(w, "\n%s\n", statusLayoutSizePending)
	}
	// A box with flat, foreign or external rows beside nested ones, or
	// under a nested intent, is the loud case: each of those still shares
	// the agent's uid and mount namespace, so the nested rows on that box
	// are not isolated from it yet.
	for _, b := range boxes {
		if b.Mixed {
			fmt.Fprintf(w, "\nWARNING: %s runs nested instances beside flat, foreign or external ones, which share the agent's user and its view of /data. Nested isolation on this box is not in force until none of those remains.\n", b.Box)
		}
	}
	// A box the default has not reached says why, once per box, so an
	// operator waiting for a fleet to move on its own can see what each
	// box is waiting for.
	for _, b := range boxes {
		if b.DefaultBlocked != "" && !b.Stale {
			fmt.Fprintf(w, "\n%s is not nested by default: %s\n", b.Box, b.DefaultBlocked)
		}
	}
	// Boxes that disagree about their mode are the other loud case: a
	// box-scoped intent covers the boxes it names, and an instance placed
	// or relocated onto a box outside it is minted flat there (#126, the
	// Region HA 1b note). Said once, naming both sides.
	if nested, other := layoutModeSplit(boxes); len(nested) > 0 && len(other) > 0 {
		fmt.Fprintf(w, "\nWARNING: %s nested while %s not: an instance placed or moved onto a box that is not nested starts flat there. Run carlos system layout migrate without --box once every box is ready.\n",
			boxList(nested), boxList(other))
	}
}

type statusExecSandbox struct {
	Configured string       `json:"configured"`
	Effective  string       `json:"effective"`
	Runsc      *statusRunsc `json:"runsc"`
	Ready      bool         `json:"ready"`
	Blocked    string       `json:"blocked"`
}

// statusEdgeFence is a box's edge fence report (#990).
type statusEdgeFence struct {
	State  string `json:"state"`
	Reason string `json:"reason"`
}

// printEdgeFenceStatus says, one line per box, whether instances there can
// call other apps on the same box by hostname (#990): on, off with why,
// or unknown.
func printEdgeFenceStatus(w io.Writer, boxes []statusLayoutBox) {
	sorted := append([]statusLayoutBox(nil), boxes...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Box < sorted[j].Box })
	for _, b := range sorted {
		f := b.EdgeFence
		switch {
		case b.Stale:
			fmt.Fprintf(w, "%s same-box calls: unknown (stale report)\n", b.Box)
		case f == nil || f.State == "":
			fmt.Fprintf(w, "%s same-box calls: unknown\n", b.Box)
		case f.State == "on":
			fmt.Fprintf(w, "%s same-box calls: on\n", b.Box)
		default:
			fmt.Fprintf(w, "%s same-box calls: %s (%s)\n", b.Box, f.State, sandboxWord(f.Reason))
		}
	}
}

type statusRunsc struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

// Empty instance observations follow the existing missing-value convention.
func sandboxWord(value string) string {
	if value == "" {
		return "-"
	}
	return value
}

// execSandboxUnsetLine is the exec-sandbox line of a demo box that names
// no sandbox (gVisor flagship plan, slice 2.1).
const execSandboxUnsetLine = "unset on a demo box"

func printExecSandboxStatus(w io.Writer, boxes []statusLayoutBox) {
	sorted := append([]statusLayoutBox(nil), boxes...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Box < sorted[j].Box })
	for _, b := range sorted {
		switch {
		case b.Stale:
			fmt.Fprintf(w, "%s exec-sandbox: unknown (stale report)\n", b.Box)
		case b.ExecSandbox == nil:
			fmt.Fprintf(w, "%s exec-sandbox: unknown\n", b.Box)
		case b.ExecSandbox.Configured == "unset":
			// Root says so only for a demo box whose host.env names no
			// sandbox: it admits no demos until it says gvisor or systemd.
			fmt.Fprintf(w, "%s exec-sandbox: %s\n", b.Box, execSandboxUnsetLine)
		default:
			s := b.ExecSandbox
			fmt.Fprintf(w, "%s exec-sandbox: configured=%s effective=%s ready=%t", b.Box, sandboxWord(s.Configured), sandboxWord(s.Effective), s.Ready)
			if s.Runsc != nil {
				fmt.Fprintf(w, " runsc=%s sha256=%s", sandboxWord(s.Runsc.Version), sandboxWord(s.Runsc.SHA256))
			}
			if s.Blocked != "" {
				fmt.Fprintf(w, " blocked=%s", s.Blocked)
			}
			fmt.Fprintln(w)
		}
	}
}

// layoutModeSplit sorts the boxes by mode: nested, and anything else
// (flat, none, unreadable). Stale boxes are left out: their mode is what
// they last said, not what they are.
func layoutModeSplit(boxes []statusLayoutBox) (nested, other []string) {
	for _, b := range boxes {
		if b.Stale {
			continue
		}
		if b.Mode == "nested" {
			nested = append(nested, b.Box)
		} else {
			other = append(other, b.Box)
		}
	}
	sort.Strings(nested)
	sort.Strings(other)
	return nested, other
}

// boxList is "kass-1 is" or "kass-1 and kass-2 are", for a sentence.
func boxList(labels []string) string {
	if len(labels) == 1 {
		return labels[0] + " is"
	}
	return strings.Join(labels[:len(labels)-1], ", ") + " and " + labels[len(labels)-1] + " are"
}

// cpuCell renders a fraction of one core. A nil reading prints as a dash: the
// unit was sampled but has no CPU delta yet, which is not the same as idle,
// and 0.000 is a claim about the process rather than about the sample.
func cpuCell(v *float64) string {
	if v == nil {
		return "—"
	}
	return fmt.Sprintf("%.3f", *v)
}

// textCell is a name the console passed on, fit for a table cell: as it
// is when printable, else quoted in ASCII. Fleet boxes name their own
// units, and a control byte in a cell would draw rows of its own (#1716).
func textCell(s string) string {
	if s == "" || cleanConsoleText(s, 512) != "" {
		return s
	}
	return strconv.QuoteToASCII(s)
}

// rateCell renders requests per hour: whole numbers from 10 up, one decimal
// below. Same nil rule as cpuCell.
func rateCell(v *float64) string {
	switch {
	case v == nil:
		return "—"
	case *v >= 10:
		return fmt.Sprintf("%.0f", *v)
	}
	return fmt.Sprintf("%.1f", *v)
}

// memCell renders bytes the way an operator scans them. Same nil rule.
func memCell(v *int64) string {
	if v == nil {
		return "—"
	}
	b := float64(*v)
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.1fGB", b/(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.0fMB", b/(1<<20))
	case b >= 1<<10:
		return fmt.Sprintf("%.0fKB", b/(1<<10))
	}
	return fmt.Sprintf("%.0fB", b)
}

// statusRegionCell is the REGION column (region labels §5 rows 22 and 23):
// the console's label, else its code, else a dash (an older console).
func statusRegionCell(code, name string) string {
	return dashIfEmpty(placeOr(name, code))
}
