package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/carlosframework/platform/internal/clireg"
	"github.com/carlosframework/platform/internal/demo"
)

const systemDemosHelp = "Manage anonymous demos: status, serving on or off, takedown, takedown-status, and reports. Commands use your configured console."
const systemDemosInvalid = "Check the command arguments. Run carlos system demos help."

// The sandbox-intent leaf's words (gVisor flagship plan, slice 2.3).
const (
	systemDemosSandboxIntentHelp = "Usage: carlos system demos sandbox-intent gvisor|systemd [--console URL]\nSets the sandbox every demo box should run. The console alerts when a box runs another. Ops account owners only, with a sign-in from the last 5 minutes: run carlos auth login first."
	systemDemosSandboxIntentSet  = "Demo sandbox intent: %s\n"
)

// systemDemosCommand is `carlos system demos` (registry spec B6). Every
// leaf runs the manual loop below for the arguments after its word, and
// every error, an unknown verb included, is systemDemosInvalid with exit
// 2; a help word as the only argument is the help on stdout, exit 0.
func systemDemosCommand() *clireg.Node {
	const op = clireg.Operator
	verb := func(name string) *clireg.Node {
		return raw(name, op, func(args []string) { runSystemDemos(name, args) })
	}
	return &clireg.Node{
		Name:     "demos",
		Audience: op,
		Children: []*clireg.Node{
			verb("status"), verb("serving"), verb("takedown"), verb("takedown-status"),
			rawErr("sandbox-intent", op, runSystemDemosSandboxIntent),
			{
				Name:     "reports",
				Audience: op,
				Children: []*clireg.Node{raw("resolve", op, func(args []string) { runSystemDemosReports(true, args) })},
				DefaultLeaf: &clireg.Node{Audience: op, Run: clireg.RawArgs(func(args []string) {
					runSystemDemosReports(false, args)
				})},
				DefaultOn: clireg.OnAbsent | clireg.OnFlag | clireg.OnWord,
			},
		},
		Fallback: func(args, _ []string) {
			if len(args) == 1 && (args[0] == "help" || args[0] == "--help" || args[0] == "-h") {
				fmt.Fprintln(stdout, systemDemosHelp)
				return
			}
			fmt.Fprintln(os.Stderr, systemDemosInvalid)
			os.Exit(2)
		},
	}
}

// runSystemDemos runs status, serving, takedown or takedown-status (verb)
// with the arguments after it.
func runSystemDemos(verb string, rest []string) {
	invalid := func() { fmt.Fprintln(os.Stderr, systemDemosInvalid); os.Exit(2) }
	host, console := "", ""
	enabled := false
	if verb == "serving" {
		if len(rest) == 0 || (rest[0] != "on" && rest[0] != "off") {
			invalid()
			return
		}
		enabled = rest[0] == "on"
		rest = rest[1:]
	}
	for len(rest) > 0 {
		if len(rest) < 2 {
			invalid()
			return
		}
		switch rest[0] {
		case "--host", "-host":
			if host != "" {
				invalid()
				return
			}
			host = rest[1]
		case "--console", "-console":
			if console != "" {
				invalid()
				return
			}
			console = rest[1]
		default:
			invalid()
			return
		}
		rest = rest[2:]
	}
	switch verb {
	case "status", "serving":
		if host != "" {
			invalid()
			return
		}
	case "takedown", "takedown-status":
		if !demo.ValidDomain(host) || host != strings.ToLower(host) {
			invalid()
			return
		}
	default:
		invalid()
		return
	}
	sess, err := resolveMode(console)
	if err != nil {
		log.Print(err)
		os.Exit(1)
	}
	if sess == nil {
		fmt.Fprintln(os.Stderr, systemDemosHelp)
		os.Exit(1)
	}
	out, err := sess.systemDemos(context.Background(), verb, host, enabled)
	if err != nil {
		log.Print(err)
		os.Exit(1)
	}
	printDemoServing(out)
	if verb == "takedown" || verb == "takedown-status" {
		cleanup := "Pending"
		if out.Cleanup == "complete" {
			cleanup = "Complete"
		}
		fmt.Fprintf(stdout, "Cleanup: %s\n", cleanup)
		if !out.ServingDesired && out.ServingConfirmed {
			if out.Cleanup == "complete" {
				fmt.Fprintln(stdout, "This demo has been removed.")
			} else {
				fmt.Fprintln(stdout, "This demo is no longer serving. Cleanup is pending.")
			}
		}
		return
	}
	fmt.Fprintf(stdout, "Request cap: %d\nByte cap: %d\n", out.Caps.Requests, out.Caps.BodyBytes)
	for _, d := range out.Demos {
		fmt.Fprintf(stdout, "Host: %s\nState: %s\nRequest cap: %d\nByte cap: %d\n", d.Host, d.State, d.Caps.Requests, d.Caps.BodyBytes)
		printDemoServing(d)
		cleanup := "Complete"
		if d.Cleanup == "pending" {
			cleanup = "Pending"
		}
		fmt.Fprintf(stdout, "Cleanup: %s\n", cleanup)
	}
	if verb == "serving" && out.ServingConfirmed {
		if out.ServingDesired {
			fmt.Fprintln(stdout, "Demo serving is on.")
		} else {
			fmt.Fprintln(stdout, "Demo serving is off. Responses already being sent may finish.")
		}
	}
}

// runSystemDemosSandboxIntent is `carlos system demos sandbox-intent
// gvisor|systemd [--console URL]`: the sandbox the console expects every
// demo box to run. The console's door decides who may (an ops account
// owner, freshly signed in) and audits it.
func runSystemDemosSandboxIntent(args []string) error {
	if len(args) == 1 && (args[0] == "help" || args[0] == "--help" || args[0] == "-h") {
		fmt.Fprintln(stdout, systemDemosSandboxIntentHelp)
		return nil
	}
	invalid := func() error { fmt.Fprintln(os.Stderr, systemDemosInvalid); return exitCode(2) }
	intent, console := "", ""
	for len(args) > 0 {
		switch {
		case (args[0] == "--console" || args[0] == "-console") && len(args) > 1 && console == "":
			console, args = args[1], args[2:]
		case (args[0] == "gvisor" || args[0] == "systemd") && intent == "":
			intent, args = args[0], args[1:]
		default:
			return invalid()
		}
	}
	if intent == "" {
		return invalid()
	}
	sess, err := resolveMode(console)
	if err != nil {
		return err
	}
	if sess == nil {
		fmt.Fprintln(os.Stderr, systemDemosHelp)
		return exitCode(1)
	}
	got, err := sess.systemDemosSandboxIntent(context.Background(), intent)
	if err != nil {
		return &exitError{code: 1, err: err}
	}
	fmt.Fprintf(stdout, systemDemosSandboxIntentSet, got)
	return nil
}

func printDemoServing(d systemDemoView) {
	desired, confirmed := "Off", "Pending"
	if d.ServingDesired {
		desired = "On"
	}
	if d.ServingConfirmed {
		confirmed = "Complete"
	}
	fmt.Fprintf(stdout, "Serving: %s (%s)\n", desired, confirmed)
}

func demoReportTerminal(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.In(r, unicode.Cf) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
}
func demoReportCLIKey(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

// runSystemDemosReports is `carlos system demos reports` (the list) or,
// with resolve, `carlos system demos reports resolve`, given the arguments
// after the word.
func runSystemDemosReports(resolve bool, args []string) {
	invalid := func() { fmt.Fprintln(os.Stderr, systemDemosInvalid); os.Exit(2) }
	values := map[string]string{}
	for len(args) > 0 {
		if len(args) < 2 {
			invalid()
			return
		}
		key := strings.TrimPrefix(args[0], "-")
		key = strings.TrimPrefix(key, "-")
		if args[0] != "-"+key && args[0] != "--"+key {
			invalid()
			return
		}
		if key != "console" && key != "after" && key != "limit" && key != "id" {
			invalid()
			return
		}
		if _, exists := values[key]; exists || args[1] == "" {
			invalid()
			return
		}
		values[key] = args[1]
		args = args[2:]
	}
	limit := 50
	if raw, ok := values["limit"]; ok {
		var err error
		limit, err = strconv.Atoi(raw)
		if err != nil || limit < 1 || limit > 100 {
			invalid()
			return
		}
	}
	if resolve {
		if !demoReportCLIKey(values["id"]) || values["after"] != "" || values["limit"] != "" {
			invalid()
			return
		}
	} else if values["id"] != "" || (values["after"] != "" && !demoReportCLIKey(values["after"])) {
		invalid()
		return
	}
	sess, err := resolveMode(values["console"])
	if err != nil {
		log.Print(demoReportTerminal(err.Error()))
		os.Exit(1)
	}
	if sess == nil {
		fmt.Fprintln(os.Stderr, systemDemosHelp)
		os.Exit(1)
	}
	out, err := sess.systemDemosReports(context.Background(), values["after"], limit, values["id"])
	if err != nil {
		log.Print(demoReportTerminal(err.Error()))
		os.Exit(1)
	}
	if resolve {
		fmt.Fprintln(stdout, "Report resolved.")
		return
	}
	for _, r := range out.Reports {
		state := "Open"
		if r.State == "resolved" {
			state = "Resolved"
		}
		reason := map[string]string{"phishing": "Phishing", "harmful": "Harmful content", "other": "Other"}[r.Category]
		fmt.Fprintf(stdout, "ID: %s\nHost: %s\nReason: %s\nDetails: %s\nCreated: %s\nState: %s\n", demoReportTerminal(r.ID), demoReportTerminal(r.Host), reason, demoReportTerminal(r.Details), time.Unix(r.CreatedAt, 0).UTC().Format(time.RFC3339), state)
	}
	if out.Next != "" {
		fmt.Fprintf(stdout, "Continue after this report: %s\n", demoReportTerminal(out.Next))
	}
}
