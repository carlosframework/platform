package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
)

// carlos system incidents: what the console's alert engine has open, from
// GET /api/cli/system/incidents (internal/console/apisystemincidents.go).
// Ops account owners and CARLOS_SYSTEM_OPERATORS. It reads and never writes.
// The words are the copy review approved by Paul on 2026-12-15
// (copy-system-incidents, review 5w7fk4xqyyab2idhvb4khy5rda).

const systemIncidentsDoor = "/api/cli/system/incidents"

var systemIncidentsCopy = map[string]string{
	"usage.desc":     "what the alert checks found that is still open",
	"flag.closed":    "also list recent incidents that have closed",
	"flag.json":      "print the console's answer as JSON",
	"head.many":      "%d open incidents",
	"head.one":       "1 open incident",
	"head.none":      "No open incidents",
	"label.affected": "Affected",
	"label.reason":   "Reason",
	"label.todo":     "What to do",
	"state.open":     "open %s",
	"state.quiet":    "on and off, quiet now",
	"state.closed":   "closed %s ago",
	"checks.failed":  "The last alert check failed, so this list may be out of date.",
	"checks.late":    "The alert checks last ran %s ago, so this list may be out of date.",
	"checks.not_run": "The alert checks haven't run since the console started, so this list may be out of date.",
	"checks.off":     "This console doesn't run alert checks.",
}

// systemIncidentsView is the door's answer, the fields this prints.
type systemIncidentsView struct {
	Checks struct {
		State   string     `json:"state"`
		LastRan *time.Time `json:"last_ran"`
	} `json:"checks"`
	Incidents []systemIncidentRow `json:"incidents"`
}

type systemIncidentRow struct {
	ID          int64      `json:"id"`
	Level       string     `json:"level"`
	State       string     `json:"state"`
	Title       string     `json:"title"`
	Since       time.Time  `json:"since"`
	ClosedAt    *time.Time `json:"closed_at"`
	Members     []string   `json:"members"`
	AccountName string     `json:"account_name"`
	Account     string     `json:"account"`
	App         string     `json:"app"`
	Reason      string     `json:"reason"`
	WhatToDo    string     `json:"what_to_do"`
}

// systemIncidentsBody asks the door, closed incidents too when closed.
func systemIncidentsBody(ctx context.Context, get roleGet, closed bool) ([]byte, error) {
	path := systemIncidentsDoor
	if closed {
		path += "?closed=1"
	}
	status, body, err := get(ctx, path)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, incidentsRefusal(status, body)
	}
	if !json.Valid(body) {
		return nil, fmt.Errorf("unexpected response (status %d)", status)
	}
	return body, nil
}

// incidentsRefusal is apiErrorFromBody with the console's words kept off the
// terminal unless they are fit to print; otherwise its status alone.
func incidentsRefusal(status int, body []byte) error {
	err := apiErrorFromBody(status, body)
	if incidentText(err.Error()) == "" {
		return fmt.Errorf("unexpected response (status %d)", status)
	}
	return err
}

// incidentsJSON is a valid JSON body as --json prints it: every rune that
// is not printable is written as a \u escape. In valid JSON such a rune can
// only be inside a string, where the escape means the same thing, so the
// output is the same JSON with nothing that can steer a terminal.
func incidentsJSON(body []byte) []byte {
	var out bytes.Buffer
	for _, r := range string(body) {
		switch {
		case r == '\n' || r == '\t' || r == '\r' || unicode.IsPrint(r):
			out.WriteRune(r)
		case r > 0xFFFF:
			hi, lo := utf16.EncodeRune(r)
			fmt.Fprintf(&out, "\\u%04x\\u%04x", hi, lo)
		default:
			fmt.Fprintf(&out, "\\u%04x", r)
		}
	}
	return out.Bytes()
}

// systemConsoleSession is the console session for verb, or why there is
// none: in direct bucket mode there is no console to ask.
func systemConsoleSession(consoleFlag, verb string) (*apiSession, error) {
	sess, err := resolveMode(consoleFlag)
	if err != nil {
		return nil, err
	}
	if sess == nil {
		return nil, errors.New(fillLinkCopy(copyLinkDirectMode, "verb", verb))
	}
	return sess, nil
}

// runSystemIncidents is `carlos system incidents`.
func runSystemIncidents(args []string) error {
	fs := flag.NewFlagSet("system incidents", flag.ContinueOnError)
	consoleFlag := consoleOption(fs, "console origin (default: the only logged-in one)")
	closed := fs.Bool("closed", false, systemIncidentsCopy["flag.closed"])
	asJSON := fs.Bool("json", false, systemIncidentsCopy["flag.json"])
	fs.Usage = flagUsage(fs, "carlos system incidents [--closed] [--json]")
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
	sess, err := systemConsoleSession(*consoleFlag, "system incidents")
	if err != nil {
		return err
	}
	body, err := systemIncidentsBody(context.Background(), sess.getJSON, *closed)
	if err != nil {
		return err
	}
	if *asJSON {
		stdout.Write(incidentsJSON(body))
		fmt.Fprintln(stdout)
		return nil
	}
	var v systemIncidentsView
	if err := json.Unmarshal(body, &v); err != nil {
		return fmt.Errorf("unreadable response: %w", err)
	}
	printUsing(stdout, sess)
	printSystemIncidents(stdout, v, time.Now())
	return nil
}

// incidentAge is a duration as the list says it: 40s, 12m, 3h12m, 5d17h.
func incidentAge(d time.Duration) string {
	d = max(d, 0)
	switch {
	case d < time.Minute:
		return strconv.Itoa(int(d/time.Second)) + "s"
	case d < time.Hour:
		return strconv.Itoa(int(d/time.Minute)) + "m"
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh%dm", int(d/time.Hour), int(d%time.Hour/time.Minute))
	}
	return fmt.Sprintf("%dd%dh", int(d/(24*time.Hour)), int(d%(24*time.Hour)/time.Hour))
}

// incidentText is console text fit for a terminal, or "".
func incidentText(s string) string { return cleanConsoleText(s, 1024) }

func printSystemIncidents(w io.Writer, v systemIncidentsView, now time.Time) {
	c := colorFor(w)
	cp := systemIncidentsCopy
	switch v.Checks.State {
	case "ok":
	case "failed", "not_run", "off":
		fmt.Fprintln(w, c.warn(cp["checks."+v.Checks.State]))
	case "late":
		ago := "a while"
		if v.Checks.LastRan != nil {
			ago = incidentAge(now.Sub(*v.Checks.LastRan))
		}
		fmt.Fprintln(w, c.warn(fmt.Sprintf(cp["checks.late"], ago)))
	default:
		fmt.Fprintln(w, c.warn(cp["checks.failed"]))
	}
	open := 0
	for _, in := range v.Incidents {
		if in.State != "closed" {
			open++
		}
	}
	switch open {
	case 0:
		fmt.Fprintln(w, c.head(cp["head.none"]))
	case 1:
		fmt.Fprintln(w, c.head(cp["head.one"]))
	default:
		fmt.Fprintln(w, c.head(fmt.Sprintf(cp["head.many"], open)))
	}
	for _, in := range v.Incidents {
		var state string
		switch {
		case in.State == "closed" && in.ClosedAt != nil:
			state = fmt.Sprintf(cp["state.closed"], incidentAge(now.Sub(*in.ClosedAt)))
		case in.State == "quiet":
			state = cp["state.quiet"]
		default:
			state = fmt.Sprintf(cp["state.open"], incidentAge(now.Sub(in.Since)))
		}
		level := incidentText(in.Level)
		if level == "incident" {
			level = c.bad(level)
		} else {
			level = c.warn(level)
		}
		fmt.Fprintf(w, "\n%s %s %s %s\n", level, c.head(incidentText(in.Title)), c.muted(state), c.muted(fmt.Sprintf("#%d", in.ID)))
		t := newTable(w)
		t.pal.on = false
		row := func(label, value string) {
			if value != "" {
				fmt.Fprintf(t, "   %s\t%s\n", c.muted(cp[label]), value)
			}
		}
		row("label.affected", incidentAffected(in))
		row("label.reason", incidentText(in.Reason))
		row("label.todo", incidentText(in.WhatToDo))
		t.Flush()
	}
}

// incidentAffected is what an incident is about: the account and app a
// restore test names, then its members (boxes, hosts or copies).
func incidentAffected(in systemIncidentRow) string {
	var who []string
	if name := incidentText(in.AccountName); name != "" {
		who = append(who, name)
	} else if sqid := incidentText(in.Account); sqid != "" {
		who = append(who, sqid)
	}
	if app := incidentText(in.App); app != "" {
		who = append(who, app)
	}
	var members []string
	for _, m := range in.Members {
		if m = incidentText(m); m != "" {
			members = append(members, m)
		}
	}
	switch {
	case len(who) == 0:
		return strings.Join(members, ", ")
	case len(members) == 0:
		return strings.Join(who, " / ")
	}
	return strings.Join(who, " / ") + ", on " + strings.Join(members, ", ")
}
