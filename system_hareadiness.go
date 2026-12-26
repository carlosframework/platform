package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// carlos system ha-readiness: which instances could change to HA and every
// reason the rest can't, from GET /api/cli/system/ha-readiness
// (internal/console/apisystemhareadiness.go). Ops account owners and
// CARLOS_SYSTEM_OPERATORS. It reads and never writes.

const systemHAReadinessDoor = "/api/cli/system/ha-readiness"

// systemHAReadinessLimit is the most an answer may hold: every instance of
// the deployment, and up to 64 KiB of file names from each box.
const systemHAReadinessLimit = 32 << 20

// systemHAReadinessView is the door's answer, the fields this prints.
type systemHAReadinessView struct {
	Complete  bool                   `json:"complete"`
	Regions   []systemHARegionRow    `json:"regions"`
	Instances []systemHAReadinessRow `json:"instances"`
}

type systemHARegionRow struct {
	Region  string `json:"region"`
	Name    string `json:"name"`
	Ready   int    `json:"ready"`
	On      int    `json:"on"`
	Blocked int    `json:"blocked"`
	Waiting int    `json:"waiting"`
	Unknown int    `json:"unknown"`
	Other   int    `json:"other"`
}

type systemHAReadinessRow struct {
	Region  string `json:"region"`
	State   string `json:"state"`
	Reasons []struct {
		Reason    string `json:"reason"`
		Count     int64  `json:"count"`
		Untrusted struct {
			Examples []string `json:"examples"`
		} `json:"untrusted"`
	} `json:"reasons"`
	Untrusted struct {
		Host string `json:"host"`
	} `json:"untrusted"`
}

// systemHAReadinessBody asks the door, about one region when region is set.
func systemHAReadinessBody(ctx context.Context, get roleGet, region string) ([]byte, error) {
	path := systemHAReadinessDoor
	if region != "" {
		path += "?region=" + url.QueryEscape(region)
	}
	status, body, err := get(ctx, path)
	if err != nil {
		return nil, err
	}
	switch {
	case status == http.StatusNotFound:
		return nil, errors.New(systemHAReadinessCopy["err.old"])
	case status != http.StatusOK:
		return nil, incidentsRefusal(status, body)
	case !json.Valid(body):
		return nil, fmt.Errorf("unexpected response (status %d)", status)
	}
	return body, nil
}

// runSystemHAReadiness is `carlos system ha-readiness`.
func runSystemHAReadiness(args []string) error {
	cp := systemHAReadinessCopy
	fs := flag.NewFlagSet("system ha-readiness", flag.ContinueOnError)
	consoleFlag := consoleOption(fs, "console origin (default: the only logged-in one)")
	region := fs.String("region", "", cp["flag.region"])
	all := fs.Bool("all", false, cp["flag.all"])
	asJSON := fs.Bool("json", false, cp["flag.json"])
	fs.Usage = flagUsage(fs, "carlos system ha-readiness [--region <region>] [--all] [--json]")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 {
		fs.Usage()
		return exitCode(2)
	}
	sess, err := systemConsoleSession(*consoleFlag, "system ha-readiness")
	if err != nil {
		return err
	}
	body, err := systemHAReadinessBody(context.Background(), func(ctx context.Context, path string) (int, []byte, error) {
		return sess.getJSONLimit(ctx, path, systemHAReadinessLimit)
	}, *region)
	if err != nil {
		return err
	}
	if *asJSON {
		_, err := stdout.Write(append(incidentsJSON(body), '\n'))
		return err
	}
	var v systemHAReadinessView
	if err := json.Unmarshal(body, &v); err != nil {
		return fmt.Errorf("unreadable response: %w", err)
	}
	printUsing(stdout, sess)
	printSystemHAReadiness(stdout, v, *all)
	return nil
}

// printSystemHAReadiness prints the totals, then each instance something
// stops with every reason, or with all, every instance.
func printSystemHAReadiness(w io.Writer, v systemHAReadinessView, all bool) {
	c := colorFor(w)
	cp := systemHAReadinessCopy
	if !v.Complete {
		fmt.Fprintln(w, c.warn(cp["notice.incomplete"]))
	}
	names := map[string]string{}
	t := newTable(w)
	fmt.Fprintln(t, strings.Join([]string{"REGION", cp["col.ready"], cp["col.on"], cp["col.blocked"], cp["col.waiting"], cp["col.unknown"], cp["col.other"]}, "\t"))
	for _, r := range v.Regions {
		names[r.Region] = safeWord(placeOr(r.Name, r.Region))
		fmt.Fprintf(t, "%s\t%d\t%d\t%d\t%d\t%d\t%d\n", names[r.Region], r.Ready, r.On, r.Blocked, r.Waiting, r.Unknown, r.Other)
	}
	t.Flush()

	listed, detailed := 0, true
	for _, in := range v.Instances {
		settled := in.State == "ready" || in.State == "on" || in.State == "other"
		if settled && !all {
			continue
		}
		if listed == 0 && !all {
			fmt.Fprintf(w, "\n%s\n", c.head(cp["list.head"]))
		}
		listed++
		lines := haReasonLines(in)
		if detailed || len(lines) > 0 {
			fmt.Fprintln(w)
		}
		detailed = len(lines) > 0
		state := haWord("state.", in.State)
		if settled {
			state = c.muted(state)
		} else {
			state = c.warn(state)
		}
		fmt.Fprintf(w, "%s %s %s\n", safeWord(in.Untrusted.Host), c.muted(names[in.Region]), state)
		for _, l := range lines {
			fmt.Fprintf(w, "   %s\n", l)
		}
	}
	if listed == 0 && v.Complete {
		fmt.Fprintf(w, "\n%s\n", cp["list.none"])
	}
}

// haReasonLines is one line per reason. An unknown instance nothing else
// stops says that its box has no current check of it.
func haReasonLines(in systemHAReadinessRow) []string {
	var out []string
	for _, r := range in.Reasons {
		words := systemHAReadinessCopy["file."+r.Reason]
		if words == "" {
			out = append(out, haWord("reason.", r.Reason))
			continue
		}
		line := fmt.Sprintf("%s (%d)", words, r.Count)
		for i, name := range r.Untrusted.Examples {
			sep := ", "
			if i == 0 {
				sep = ": "
			}
			line += sep + safeWord(name) // the box quoted it
		}
		out = append(out, line)
	}
	if len(out) == 0 && in.State == "unknown" {
		out = append(out, systemHAReadinessCopy["reason.unchecked"])
	}
	return out
}

// haWord is the words for a state or reason, or a newer console's word
// itself.
func haWord(prefix, word string) string {
	if words := systemHAReadinessCopy[prefix+word]; words != "" {
		return words
	}
	return safeWord(word)
}

// safeWord is s when it is fit to print, else s quoted, which escapes
// whatever could steer a terminal.
func safeWord(s string) string {
	if clean := incidentText(s); clean != "" {
		return clean
	}
	return strconv.Quote(s)
}
