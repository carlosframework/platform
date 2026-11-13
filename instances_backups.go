// `carlos instances backups`: what the console knows about one instance's
// copy (member backups spec 2026-11-11 §1), from the backups door
// (internal/console/apibackups.go). It prints the facts the instance page's
// Backups section shows, as label/value lines, in the page's approved words
// (internal/backupswords).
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
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/backupswords"
)

const instancesBackupsUsage = `usage: carlos instances backups --app <a> [--instance <host>] [--json] [flags]
`

// backupsHeading is the first line, approved as backups.cli.heading.
const backupsHeading = "Backups for {host}"

// backupsJSON is the door's answer (the console's backupsView): the class,
// the reason when there is one, the region for other_region, the copy's
// newest point and the start of its history when they were read, and what
// is kept of the files on disk.
type backupsJSON struct {
	Class    string `json:"class"`
	Reason   string `json:"reason,omitempty"`
	Region   string `json:"region,omitempty"`
	CopiedTo *struct {
		Transaction uint64    `json:"transaction"`
		WrittenAt   time.Time `json:"written_at"`
	} `json:"copied_to,omitempty"`
	HistoryFrom *time.Time `json:"history_from,omitempty"`
	Files       string     `json:"files"`
	// LastTest is the instance's last accepted restore test (slice 2b),
	// absent when there is none.
	LastTest *struct {
		Result           string     `json:"result"`
		At               time.Time  `json:"at"`
		CopyWrittenAt    *time.Time `json:"copy_written_at,omitempty"`
		OperatorsAlerted bool       `json:"operators_alerted,omitempty"`
	} `json:"last_test,omitempty"`
}

// runInstancesBackups is the registry leaf: instancesBackups, exiting with
// its status.
func runInstancesBackups(args []string) {
	if code := instancesBackups(context.Background(), args, stdout, os.Stderr); code != 0 {
		os.Exit(code)
	}
}

// instancesBackups parses the flags, resolves the session, account and app
// (fatal on refusal, as every API verb is), then shows the backups.
func instancesBackups(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("instances backups", flag.ContinueOnError)
	fs.SetOutput(stderr)
	app := appFlag(fs, "app the instance belongs to")
	instance := fs.String("instance", "", dbInstanceUsage)
	asJSON := fs.Bool("json", false, "print the console's answer as JSON")
	acctRaw, acctIDRaw, _ := accountFlags(fs)
	consoleFlag := consoleOption(fs, "console to read through (default: the only logged-in one)")
	fs.Usage = flagUsage(fs, instancesBackupsUsage)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		fs.Usage()
		return 2
	}
	sess := requireAPISession("backups", *consoleFlag)
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	name := resolvedApp(sess, acct, strings.TrimSpace(*app), instancesBackupsUsage)
	return backupsShow(ctx, sess, acct, name, strings.TrimSpace(*instance), *asJSON, stdout, stderr)
}

// backupsShow picks the instance (resolveDBInstance: --instance, or the
// app's only one), asks the door, and prints its answer.
func backupsShow(ctx context.Context, sess *apiSession, acct apiAcct, app, instance string, asJSON bool, stdout, stderr io.Writer) int {
	fail := func(err error) int {
		fmt.Fprintf(stderr, "carlos instances backups: %v\n", err)
		return 1
	}
	host, err := resolveDBInstance(ctx, sess, acct, app, instance)
	var refused *apiInstancesRefused
	if errors.As(err, &refused) {
		// The door admits credentials the instance list doesn't (operate):
		// such a credential has to name the instance itself.
		fmt.Fprintln(stderr, backupswords.CLINeedInstance)
		return 1
	}
	if err != nil {
		return fail(err)
	}
	st, body, err := sess.getJSON(ctx, apiPath(acct, app, "/instances/"+url.PathEscape(host)+"/backups"))
	if err != nil {
		return fail(err)
	}
	if st != http.StatusOK {
		return fail(apiErrorFromBody(st, body))
	}
	if asJSON {
		stdout.Write(body)
		fmt.Fprintln(stdout)
		return 0
	}
	var v backupsJSON
	if err := json.Unmarshal(body, &v); err != nil {
		return fail(fmt.Errorf("unreadable response: %w", err))
	}
	printBackups(stdout, app, host, v, time.Now())
	return 0
}

// printBackups writes v as the instance page lays it out, through the
// same decisions (backupswords.Show): the three tile rows when the copy's
// newest point is known (the Restore test row alone when it isn't and
// there is a test), the two "What we keep" rows with their chips, the one
// reason line when a row needs one, and the two db pull commands when db
// pull can serve the instance. A value that isn't known prints its label
// alone; now decides "today" and the --at example.
func printBackups(w io.Writer, app, host string, v backupsJSON, now time.Time) {
	in := backupswords.Input{Class: v.Class, Reason: v.Reason, RegionLabel: v.Region,
		HistoryFrom: v.HistoryFrom, Files: v.Files, Host: host, App: app, Now: now}
	if v.CopiedTo != nil {
		in.SavedAt = &v.CopiedTo.WrittenAt
	}
	if t := v.LastTest; t != nil {
		in.Test = &backupswords.TestInput{Result: t.Result, At: t.At,
			CopyWrittenAt: t.CopyWrittenAt, Alerted: t.OperatorsAlerted}
	}
	d := backupswords.Show(in)

	type row struct{ label, value string }
	var rows []row
	if d.Tiles {
		history := ""
		if d.HistoryDay != "" {
			history = d.HistoryDay + " (" + backupswords.HistoryDetail + ")"
		}
		rows = append(rows,
			row{backupswords.SavedLabel, d.SavedTime + " " + d.SavedDay},
			row{backupswords.HistoryLabel, history})
	}
	if d.TestTile {
		// The result and when on one row, the alert note after them when a
		// failure reaches an operator; slice 1's "not shown yet" with no
		// test (the row then shows only beside the other two).
		test := backupswords.TestNone
		if d.TestValue != "" {
			form := backupswords.CLITestRow
			if d.TestNote != "" {
				form = backupswords.CLITestRowAlerted
			}
			test = strings.NewReplacer("{result}", d.TestValue, "{when}", d.TestDetail).Replace(form)
		}
		rows = append(rows, row{backupswords.TestLabel, test})
	}
	rows = append(rows, row{backupswords.KeepDB, d.DBChip}, row{backupswords.KeepFiles, d.FilesChip})

	width := 0
	for _, r := range []string{backupswords.SavedLabel, backupswords.HistoryLabel, backupswords.TestLabel, backupswords.KeepDB, backupswords.KeepFiles} {
		width = max(width, len(r))
	}
	fmt.Fprintln(w, strings.ReplaceAll(backupsHeading, "{host}", host))
	for _, r := range rows {
		if r.value == "" {
			fmt.Fprintln(w, r.label)
			continue
		}
		fmt.Fprintf(w, "%-*s   %s\n", width, r.label, r.value)
	}
	if d.Why != "" {
		fmt.Fprintf(w, "\n%s\n", d.Why)
	}
	if d.PullLatest != "" {
		fmt.Fprintf(w, "\n%s\n  %s\n", backupswords.CLILatest, d.PullLatest)
		fmt.Fprintf(w, "\n%s\n  %s\n", backupswords.CLIAt, d.PullAt)
	}
}
