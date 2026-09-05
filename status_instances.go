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
}

func (s *apiSession) statusInstanceList(ctx context.Context, account string) ([]statusInstanceRow, error) {
	path := "/api/cli/status/instances"
	if account != "" {
		path += "?account=" + url.QueryEscape(account)
	}
	status, body, err := s.getJSON(ctx, path)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		if status == http.StatusNotFound {
			// The same bare 404 an unknown route gives, and deliberately so:
			// the answer names other people's accounts, so the refusal says
			// nothing about them and nothing about who holds the operator
			// bit. Which leaves this message covering both readings, because
			// the caller genuinely cannot tell them apart from here.
			return nil, errors.New("not found — this needs the fleet-operator bit on your account, " +
				"or this console predates `carlos status --instances` (deploy a console built from current main)")
		}
		return nil, apiErrorFromBody(status, body)
	}
	var out struct {
		Instances []statusInstanceRow `json:"instances"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("status instances: unreadable response: %w", err)
	}
	return out.Instances, nil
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
	rows, err := sess.statusInstanceList(context.Background(), account)
	if err != nil {
		return fmt.Errorf("status --instances: %w", err)
	}
	printStatusInstances(w, rows, account)
	return nil
}

func printStatusInstances(w io.Writer, rows []statusInstanceRow, account string) {
	if len(rows) == 0 {
		if account != "" {
			mutedf(w, "no awake instances for %s right now", account)
		} else {
			mutedf(w, "no awake instances right now")
		}
		return
	}
	t := newTable(w)
	fmt.Fprintln(t, "BOX\tHOST\tACCOUNT\tAPP\tCPU\tMEM")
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
		fmt.Fprintf(t, "%s\t%s\t%s\t%s\t%s\t%s\n",
			r.Box, dashIfEmpty(host), dashIfEmpty(r.Account), dashIfEmpty(app),
			cpuCell(r.CPU), memCell(r.Mem))
	}
	t.Flush()
	// Both said every time, because both are ways a short list misleads.
	//
	// A hibernating instance has no process, so it has no cgroup and no
	// reading — it is not in this list and its absence is not evidence that
	// it does not exist. The question this verb answers is "right now", and
	// that limit belongs next to the answer.
	mutedf(w, "(awake instances only — a hibernating instance has no process to measure)")
	// The readings are fleet-wide, but the console joins them against its own
	// box's route registry, so a unit on any other box matches nothing and
	// lands under (platform) rather than under its tenant. Inert on a
	// single-box deployment and fixed structurally by PR #137; until then an
	// operator reading this for "who is using what" has to be told, the same
	// way `carlos routes` says whose routes it is showing.
	mutedf(w, "(accounts are joined against the console's own box's route registry; "+
		"an instance on another box in a fleet can land under (platform))")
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
