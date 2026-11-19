package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/carlosframework/platform/internal/clireg"
	"github.com/carlosframework/platform/internal/host"
	"github.com/carlosframework/platform/internal/hostenv"
)

// carlos system named-units (spec 2026-11-19-named-units-from-parameters,
// "The operator's command" and "Visibility"). install is root's verb on
// the box. put and show are the operator's, run off the box with their own
// AWS profile: put writes the box's parameter, which root installs on its
// next pass; show prints that parameter beside what the box last reported
// in its heartbeat.
//
// The dispatch lives here rather than in internal/host because show reads
// the heartbeat through the console session, which is this package's.
// internal/host keeps install and the validation gate put runs.

// COPY: help, errors and display in this file await copy review (Task 8).
const namedUnitsUsage = `usage: carlos system named-units install <file>
       carlos system named-units put --instance <id> [--aws-region <region>] <file>
       carlos system named-units show --instance <id> [--aws-region <region>]

  install  install <file> as this box's /etc/carlos/named-units.json.
           Run it on the box as root.
  put      check <file>, then write it to the box's parameter,
           /carlos/host/named-units/<id>, using your AWS profile.
  show     print the box's parameter and its last report.
`

// namedUnitsPickup is the line put prints after a write: when the box
// takes the value.
const namedUnitsPickup = "The box installs it on its next config pass, within the hour. A config write starts an earlier pass only when the app you write to runs as a named unit on that box."

// namedUnitsOutcomeText says what each outcome in root's record means.
var namedUnitsOutcomeText = map[string]string{
	"installed":  "the box installed this version",
	"unchanged":  "the box already had this version installed",
	"not-found":  "the box found no parameter at its path",
	"unreadable": "the box could not read the parameter",
	"invalid":    "the box refused the value and kept its installed file",
	"held":       "a rollback in progress needs the current file, so the box will try again next pass",
	"skipped":    "this box does not take declarations from a parameter",
	"failed":     "the box could not install the file",
}

// systemNamedUnitsCommand is `carlos system named-units <install|put|show>`.
// Bare is the usage on stderr, exit 2; a help word the usage on stdout,
// exit 0; any other word the usage through log, exit 1. put and show
// return their errors to the tree's root (commandFailed); main prints them
// and exits.
func systemNamedUnitsCommand() *clireg.Node {
	return &clireg.Node{
		Name:     "named-units",
		Audience: clireg.Operator,
		Children: []*clireg.Node{
			// Root's, on the box; refuses to run as anyone else.
			raw("install", clireg.BoxLocal, host.RunSystemNamedUnitsInstall),
			{Name: "put", Audience: clireg.Operator, Run: clireg.RawArgsErr(func(args []string) error {
				return namedUnitsErr(runNamedUnitsPut(context.Background(), args, stdout, hostenv.OpenNamedUnitsStore))
			})},
			{Name: "show", Audience: clireg.Operator, Run: clireg.RawArgsErr(func(args []string) error {
				return namedUnitsErr(runNamedUnitsShow(context.Background(), args, stdout, hostenv.OpenNamedUnitsStore, consoleNamedUnitsBoxes))
			})},
		},
		Fallback: func(args, consumed []string) {
			if len(args) == 0 {
				fmt.Fprint(os.Stderr, namedUnitsUsage)
				commandFailed(consumed, &exitError{code: 2})
				return
			}
			if args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
				fmt.Fprint(stdout, namedUnitsUsage)
				return
			}
			commandFailed(consumed, &exitError{code: 1, err: errors.New(namedUnitsUsage)})
		},
	}
}

// namedUnitsNow is show's clock, for the ages it prints; tests fix it.
var namedUnitsNow = time.Now

// errNamedUnitsUsage is a flag or argument error; the flag set has already
// printed the problem and the usage.
var errNamedUnitsUsage = errors.New("usage")

// namedUnitsErr maps put's and show's errors for the root's error path:
// -h's ErrHelp is no error (the flag set printed the usage), a usage error
// exits 2 with nothing more (the flag set printed it), and any other error
// prints as "carlos system named-units <verb>: <err>", exit 1.
func namedUnitsErr(err error) error {
	switch {
	case errors.Is(err, flag.ErrHelp):
		return nil
	case errors.Is(err, errNamedUnitsUsage):
		return &exitError{code: 2}
	}
	return err
}

// namedUnitsFlags parses --instance and --aws-region (and --console for
// show) and checks the instance ID, which is part of the parameter's path.
func namedUnitsFlags(verb string, args []string, withConsole bool) (fs *flag.FlagSet, iid, param, region, console string, err error) {
	fs = flag.NewFlagSet("system named-units "+verb, flag.ContinueOnError)
	instance := fs.String("instance", "", "the box's EC2 instance ID, such as i-0abc1234def567890 (required)")
	awsRegion := fs.String("aws-region", "", "the AWS region where the box runs (default: your AWS profile's region)")
	var consoleFlag *string
	if withConsole {
		consoleFlag = consoleOption(fs, "console to read the box's report from (default: the only logged-in one)")
	}
	fs.Usage = flagUsage(fs, namedUnitsUsage)
	if err = fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, "", "", "", "", err
		}
		return nil, "", "", "", "", errNamedUnitsUsage
	}
	if *instance == "" {
		fmt.Fprintln(fs.Output(), "--instance is required")
		fs.Usage()
		return nil, "", "", "", "", errNamedUnitsUsage
	}
	param, err = hostenv.NamedUnitsParameter(*instance)
	if err != nil {
		return nil, "", "", "", "", fmt.Errorf("--instance %q is not an EC2 instance ID", *instance)
	}
	if consoleFlag != nil {
		console = *consoleFlag
	}
	return fs, *instance, param, *awsRegion, console, nil
}

// storeRegion is the region a store resolved, or the flag's when it
// cannot say.
func storeRegion(store hostenv.NamedUnitsStore, flagRegion string) string {
	if r, ok := store.(interface{ Region() string }); ok && r.Region() != "" {
		return r.Region()
	}
	return flagRegion
}

// runNamedUnitsPut is `carlos system named-units put --instance <id>
// [--aws-region R] <file>`. It checks the file with the gate both of the
// box's readers apply, and only then opens the parameter store: an invalid
// file never reaches AWS. It needs no root, and never applies the box's
// console guard rule, which needs the box.
func runNamedUnitsPut(ctx context.Context, args []string, out io.Writer, open func(ctx context.Context, region string) (hostenv.NamedUnitsStore, error)) error {
	fs, iid, param, region, _, err := namedUnitsFlags("put", args, false)
	if err != nil {
		return err
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(fs.Output(), "put takes one file")
		fs.Usage()
		return errNamedUnitsUsage
	}
	file := fs.Arg(0)
	raw, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	if err := host.ValidateNamedUnitsDeclaration(raw); err != nil {
		return fmt.Errorf("%s: %v. Nothing was written", file, err)
	}
	store, err := open(ctx, region)
	if err != nil {
		return fmt.Errorf("AWS: %v. Nothing was written", err)
	}
	version, err := store.Put(ctx, iid, raw)
	if err != nil {
		return fmt.Errorf("writing %s: %v", param, err)
	}
	region = storeRegion(store, region)
	where := ""
	if region != "" {
		where = " in " + region
	}
	fmt.Fprintf(out, "wrote %s (version %d)%s\n", param, version, where)
	fmt.Fprintln(out, namedUnitsPickup)
	check := "carlos system named-units show --instance " + iid
	if region != "" {
		check += " --aws-region " + region
	}
	fmt.Fprintf(out, "To check: %s\n", check)
	return nil
}

// runNamedUnitsShow is `carlos system named-units show --instance <id>
// [--aws-region R]`: the stored parameter, then what the box with that
// instance ID last reported. boxes is the console's system status rows; when
// it fails, the parameter is still printed and the box report is said to be
// unavailable, with the error.
func runNamedUnitsShow(ctx context.Context, args []string, out io.Writer, open func(ctx context.Context, region string) (hostenv.NamedUnitsStore, error), boxes func(ctx context.Context, console string) ([]systemBoxRow, error)) error {
	fs, iid, param, region, console, err := namedUnitsFlags("show", args, true)
	if err != nil {
		return err
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(fs.Output(), "show takes no arguments")
		fs.Usage()
		return errNamedUnitsUsage
	}

	// The parameter, as stored.
	var (
		stored    []byte
		version   int64
		readErr   error
		haveValue bool
	)
	store, err := open(ctx, region)
	if err == nil {
		region = storeRegion(store, region)
		stored, version, readErr = store.Get(ctx, iid)
	} else {
		readErr = err
	}
	inRegion := ""
	if region != "" {
		inRegion = " in " + region
	}
	switch {
	case errors.Is(readErr, hostenv.ErrNoParameter):
		fmt.Fprintf(out, "parameter  %s%s: no value stored\n", param, inRegion)
	case readErr != nil:
		fmt.Fprintf(out, "parameter  %s%s: could not be read: %v\n", param, inRegion, readErr)
	default:
		haveValue = true
		fmt.Fprintf(out, "parameter  %s version %d%s\n", param, version, inRegion)
		fmt.Fprintln(out, strings.TrimRight(string(stored), "\n"))
	}
	fmt.Fprintln(out)

	// What the box last reported.
	rows, err := boxes(ctx, console)
	if err != nil {
		fmt.Fprintf(out, "box report unavailable: %v\n", err)
	} else {
		printNamedUnitsReport(out, iid, rows, region, haveValue, version, namedUnitsNow())
	}
	if readErr != nil && !errors.Is(readErr, hostenv.ErrNoParameter) {
		return errors.New("the parameter could not be read")
	}
	return nil
}

// printNamedUnitsReport prints the row whose instance ID is iid. region,
// haveValue and version describe the stored parameter, so a box reading
// another region, or one that has not taken the stored version yet, is
// named as such.
func printNamedUnitsReport(out io.Writer, iid string, rows []systemBoxRow, region string, haveValue bool, version int64, now time.Time) {
	var row *systemBoxRow
	for i := range rows {
		if rows[i].InstanceID == iid {
			row = &rows[i]
			break
		}
	}
	if row == nil {
		fmt.Fprintf(out, "No box has reported instance %s to this console. The box may be down, on another console, or on a release from before named-units reports.\n", iid)
		return
	}
	heartbeat := ""
	if !row.HeartbeatAt.IsZero() {
		heartbeat = ", last heartbeat " + agoText(now, row.HeartbeatAt)
	}
	if row.Stale {
		heartbeat += " (stale: the box may be down)"
	}
	fmt.Fprintf(out, "box        %s%s\n", row.Label, heartbeat)
	rec := row.NamedUnits
	if rec == nil {
		fmt.Fprintln(out, "The box has not reported a named-units record. Its release may be from before named-units reports, or its first pass has not run yet.")
		return
	}
	read := rec.Parameter
	if read == "" {
		read = "(no parameter)"
	}
	if rec.Version != 0 {
		read += fmt.Sprintf(" version %d", rec.Version)
	}
	if rec.Region != "" {
		read += " in " + rec.Region
	}
	fmt.Fprintf(out, "read       %s\n", read)
	outcome := rec.Outcome
	if text := namedUnitsOutcomeText[rec.Outcome]; text != "" {
		outcome += ": " + text
	}
	fmt.Fprintf(out, "outcome    %s\n", outcome)
	if rec.Reason != "" {
		fmt.Fprintf(out, "reason     %s\n", rec.Reason)
	}
	if !rec.At.IsZero() {
		fmt.Fprintf(out, "at         %s (%s)\n", rec.At.UTC().Format(time.RFC3339), agoText(now, rec.At))
	}
	if rec.Digest != "" {
		fmt.Fprintf(out, "file       sha256 %s\n", rec.Digest)
	}
	if len(rec.Units) > 0 {
		fmt.Fprintln(out, "units")
		tw := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
		for _, u := range rec.Units {
			state := u.State
			if u.Reason != "" {
				state += ": " + u.Reason
			}
			fmt.Fprintf(tw, "  %s\t%s\t%s\n", u.Host, u.Unit, state)
		}
		tw.Flush()
	}

	switch {
	case region != "" && rec.Region != "" && region != rec.Region:
		fmt.Fprintf(out, "\nThe box reads its parameter in %s, and this one is in %s. Write it there with --aws-region %s.\n", rec.Region, region, rec.Region)
	case haveValue && rec.Version < version:
		taken := fmt.Sprintf("it last read version %d", rec.Version)
		if rec.Version == 0 {
			taken = "it has read no version"
		}
		age := "its heartbeat has no time"
		if !row.HeartbeatAt.IsZero() {
			age = "its last heartbeat was " + agoText(now, row.HeartbeatAt)
		}
		fmt.Fprintf(out, "\nThe box has not taken version %d yet: %s, and %s.\n", version, taken, age)
	}
}

// agoText is "1m30s ago", never negative.
func agoText(now, t time.Time) string {
	d := now.Sub(t)
	if d < 0 {
		d = 0
	}
	return fmtDur(d.Truncate(time.Second)) + " ago"
}

// consoleNamedUnitsBoxes is show's production box list: the rows of GET
// /api/cli/system/status, the read carlos system status makes. Unlike that
// verb it returns errors rather than exiting, so show can still print the
// parameter without a console.
func consoleNamedUnitsBoxes(ctx context.Context, console string) ([]systemBoxRow, error) {
	sess, err := resolveMode(console)
	if err != nil {
		return nil, err
	}
	if sess == nil {
		return nil, errors.New("this shell is in direct bucket mode (CARLOS_DEPLOYMENT_BUCKET or CARLOS_DEPLOYMENT_DIR is set), and box reports come from a console")
	}
	st, body, err := sess.getJSON(ctx, "/api/cli/system/status")
	if err != nil {
		return nil, err
	}
	if st != http.StatusOK {
		return nil, apiErrorFromBody(st, body)
	}
	var resp systemStatusResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, fmt.Errorf("unreadable response: %v", err)
	}
	return resp.Boxes, nil
}
