package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/secretstatus"
)

// User-facing text of carlos secrets status, one place each. The comment
// on each is its id in the copy review Paul approved (review
// eqi3vvcitroy2gbx5rotjn7nee); the text is his, verbatim, with a format
// verb where the review has a {placeholder}. Report.NotMeasured's items
// are internal/secretstatus's NotMeasured constants.
const (
	// status.summary
	statusSummaryFormat = "%d config secrets: %d on P-256 (CSB2), %d post-quantum (CSB3), %d in the old format (v1), %d not recognised."
	// status.table.row.config
	statusRowConfig = "config"
	// status.table.col.other
	statusColOther = "other"
	// status.claims.heading
	statusClaimsHeading = "By the key each secret says it was sealed to"
	// status.claims.deployment
	statusClaimDeploymentFormat = "this deployment's key %s"
	// status.claims.fleet
	statusClaimFleet = "matches a fingerprint in fleet registration history"
	// status.claims.none
	statusClaimNone = "no claim recorded"
	// status.claims.unrecognised
	statusClaimUnrecognised = "a claim that isn't a key fingerprint"
	// status.claims.other
	statusClaimOther = "another key"
	// status.placement
	statusPlacement = "Where each app runs isn't checked here. These rows show what each secret claims."
	// status.verify.skipped
	statusVerifySkipped = "Not verified. To check that these secrets open, set CARLOS_SECRETS_KEY and CARLOS_SECRETS_KEM_KEY in this terminal and run it again."
	// status.verify.result
	statusVerifyResultFormat = "Verified with the keys in this terminal: %d open, %d failed, %d have no key here."
	// status.verify.failed.heading
	statusVerifyFailedHeading = "These did not open with the key here:"
	// status.verify.mismatch.heading
	statusVerifyMismatchHeading = "These say they were sealed to a different key from the one here, so they weren't opened:"
	// status.v1.heading
	statusV1Heading = "Still in the old format (v1). Set these again to move them:"
	// status.stale.unknown
	statusStaleUnknown = "Old-format writes since the switch-on: unknown. This version can't read stored history yet."
	// status.notread.heading
	statusNotReadFormat = "Not read: %d"
	// status.notmeasured.heading
	statusNotMeasuredHeading = "Not measured:"
	// status.nostore
	statusNoStoreText = "carlos secrets status reads the deployment bucket directly. Set CARLOS_DEPLOYMENT_BUCKET or CARLOS_DEPLOYMENT_DIR in this terminal and run it again."
	// status.kemproblem
	statusKEMProblem = "CARLOS_SECRETS_KEM_KEY is set but isn't a valid key, so post-quantum (CSB3) secrets won't open here. Other secrets are still checked."
	// status.flag.json
	statusJSONFlag = "print the report as JSON, for a script"
)

// The Not read lines, one per secretstatus.Reason. Each takes the
// NotRead's What where it has a %s; What holds only shape-checked names,
// and supplies the review's placeholders before the verb as one string
// (internal/secretstatus builds it).
var statusNotReadText = map[secretstatus.Reason]string{
	// status.notread.env_no_json (What: <account>/<app> environment "<env>")
	secretstatus.ReasonEnvNoJSON: "%s is stored without .json",
	// status.notread.bad_var (What: <account>/<app> <bundle>)
	secretstatus.ReasonBadVar: "%s: a secret whose stored name isn't a valid variable name",
	// status.notread.unreadable (What: <account>/<app> <bundle>, or the
	// account or folder whose listing failed)
	secretstatus.ReasonUnreadable: "%s: could not be read",
	// status.notread.fleet_record (What: <account>/<fleet>)
	secretstatus.ReasonFleetRecord: "fleet record for %s: could not be read, so its keys aren't recognised above",
	// status.notread.console_record
	secretstatus.ReasonConsoleRec: "the deployment's key record could not be read, so its key isn't recognised above",
	// status.notread.not_app_path
	secretstatus.ReasonNotAppPath: "a folder under apps/ that isn't an account and an app",
	// status.notread.not_env_bundle (What: <account>/<app>)
	secretstatus.ReasonNotEnvBundle: "%s: an object under environments/ that isn't an environment bundle",
	// status.notread.not_overlay (What: <account>/<app>)
	secretstatus.ReasonNotOverlay: "%s: an object under instances-config/ that isn't an instance overlay",
}

// statusFleetRecordUnnamed is the fleet record line when the record's path
// names no valid account and fleet (What is "").
//
// status.notread.fleet_record_unnamed
const statusFleetRecordUnnamed = "a fleet record could not be read, so its keys aren't recognised above"

// errStatusNoStore is status's refusal when no deployment store is set:
// it has no console route in this release, so a signed-in console alone
// does not do.
var errStatusNoStore = errors.New(statusNoStoreText)

// statusNoDirText is status's refusal when CARLOS_DEPLOYMENT_DIR names
// nothing, or something that is not a directory. It names the variable,
// not the path: the operator typed the path, and a fixed sentence is all
// this needs.
//
// status.nodir (approved by Paul, verbatim, in copy review
// 4smk57znh6nphm65ndhac4suhu)
const statusNoDirText = "CARLOS_DEPLOYMENT_DIR isn't a directory on this machine. Set it to the deployment directory and run it again."

// errStatusNoDir is that refusal.
var errStatusNoDir = errors.New(statusNoDirText)

// runSecretsStatus is `carlos secrets status [--json]`: operators only,
// direct bucket access only.
func runSecretsStatus(args []string) error {
	fs := flag.NewFlagSet("secrets status", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, statusJSONFlag)
	fs.Usage = flagUsage(fs, "")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return exitCode(2)
	}
	if fs.NArg() != 0 {
		fs.Usage()
		return exitCode(2)
	}
	return secretsStatus(context.Background(), stdout, os.Getenv, openS3Bucket, *asJSON)
}

// secretsStatus reads the deployment store named in getenv and writes the
// report to w. It reads the config bundles, the fleet owner records and
// the console record, and nothing else; it writes nothing. Keys come from
// getenv too: the operator's own terminal, held in this process only.
func secretsStatus(ctx context.Context, w io.Writer, getenv func(string) string, open bucketOpener, asJSON bool) error {
	if err := checkStatusDeploymentDir(getenv); err != nil {
		return err
	}
	st, err := deploymentStoreFromEnv(ctx, getenv, open)
	if err != nil {
		return err
	}
	if st == nil {
		return &exitError{code: 1, err: errStatusNoStore}
	}
	keys, err := appconfig.LoadKeys(getenv)
	if err != nil {
		return err
	}
	if keys.KEMProblem() != nil {
		fmt.Fprintln(os.Stderr, statusKEMProblem)
	}
	fleetFPs, unread, err := secretstatus.FleetKeyFPs(ctx, st)
	if err != nil {
		return statusListFailure(err)
	}
	deploymentFP, err := directDeploymentFP(ctx, st)
	if err != nil {
		// deploymentFP is "": no secret is called the deployment's key.
		unread = append(unread, secretstatus.NotRead{What: moves.ConsoleKey, Reason: secretstatus.ReasonConsoleRec})
	}
	r, err := secretstatus.Build(ctx, secretstatus.Source{
		Store:        st,
		FleetFPs:     fleetFPs,
		DeploymentFP: deploymentFP,
		Keys:         keys,
		Unread:       unread,
		LocalStore:   statusLocalStore(st),
	})
	if err != nil {
		return statusListFailure(err)
	}
	return writeSecretsStatus(w, r, asJSON)
}

// checkStatusDeploymentDir refuses, before anything is listed, the
// deployment directory deploymentStoreFromEnv would open when it is
// missing or not a directory. A directory store lists a missing root as
// empty, so a typo or an absent mount would otherwise report a deployment
// with no secrets and nothing unread. An existing empty directory passes.
// With CARLOS_DEPLOYMENT_BUCKET set the directory is not the store and is
// not checked.
func checkStatusDeploymentDir(getenv func(string) string) error {
	if getenv("CARLOS_DEPLOYMENT_BUCKET") != "" {
		return nil
	}
	d := getenv("CARLOS_DEPLOYMENT_DIR")
	if d == "" {
		return nil
	}
	if fi, err := os.Stat(d); err != nil || !fi.IsDir() {
		return &exitError{code: 1, err: errStatusNoDir}
	}
	return nil
}

// statusLocalStore says st is the deployment directory store, whose every
// List walks the whole tree: Build then lists apps/ once (Source.LocalStore).
func statusLocalStore(st release.Store) bool {
	_, ok := st.(*release.DirStore)
	return ok
}

// statusListFailed is a listing status could not go on without, in the
// approved words for a folder that could not be read
// (status.notread.unreadable), naming only the fixed folder it listed.
type statusListFailed struct{ err *secretstatus.ListError }

func (e statusListFailed) Error() string {
	return fmt.Sprintf(statusNotReadText[secretstatus.ReasonUnreadable], e.err.Folder)
}

func (e statusListFailed) Unwrap() error { return e.err }

// statusListFailure is err as the CLI prints it: a *secretstatus.ListError
// becomes statusListFailed, so a stored path in the store's error never
// reaches the terminal; anything else is err.
func statusListFailure(err error) error {
	var le *secretstatus.ListError
	if errors.As(err, &le) {
		return statusListFailed{le}
	}
	return err
}

// writeSecretsStatus is the one output dispatcher: indented JSON of r, or
// the terminal layout, whose last line is r.NotMeasured.
func writeSecretsStatus(w io.Writer, r secretstatus.Report, asJSON bool) error {
	if asJSON {
		b, err := json.MarshalIndent(r, "", "  ")
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(w, "%s\n", b)
		return err
	}
	var out bytes.Buffer
	c := r.Config
	fmt.Fprintf(&out, statusSummaryFormat+"\n\n", c.Total(), c.CSB2, c.CSB3, c.V1, c.Other)

	tw := tabwriter.NewWriter(&out, 0, 4, 2, ' ', 0)
	fmt.Fprintf(tw, "\tv1\tCSB2\tCSB3\t%s\n", statusColOther)
	fmt.Fprintf(tw, "%s\t%s\n", statusRowConfig, countCells(c))
	tw.Flush()

	if len(r.ByClaim) > 0 {
		fmt.Fprintf(&out, "\n%s\n", statusClaimsHeading)
		tw = tabwriter.NewWriter(&out, 0, 4, 2, ' ', 0)
		fmt.Fprintf(tw, "\tv1\tCSB2\tCSB3\t%s\n", statusColOther)
		for _, row := range r.ByClaim {
			fmt.Fprintf(tw, "%s\t%s\n", claimLabel(row), countCells(row.Counts))
		}
		tw.Flush()
		fmt.Fprintln(&out, statusPlacement)
	}

	fmt.Fprintln(&out)
	if v := r.Verified; v == nil {
		fmt.Fprintln(&out, statusVerifySkipped)
	} else {
		// Failed and mismatched are listed apart, as the JSON keeps them:
		// a mismatched secret was never opened (its claim names another
		// key), so it is not counted as failed.
		fmt.Fprintf(&out, statusVerifyResultFormat+"\n", v.Opened, len(v.Failed), v.NoKey)
		if len(v.Failed) > 0 {
			fmt.Fprintln(&out, statusVerifyFailedHeading)
			writeVarRefs(&out, v.Failed)
		}
		if len(v.Mismatched) > 0 {
			fmt.Fprintln(&out, statusVerifyMismatchHeading)
			writeVarRefs(&out, v.Mismatched)
		}
	}

	if len(r.V1) > 0 {
		fmt.Fprintf(&out, "\n%s\n", statusV1Heading)
		writeVarRefs(&out, r.V1)
	}

	fmt.Fprintf(&out, "\n%s\n", statusStaleUnknown)
	fmt.Fprintf(&out, statusNotReadFormat+"\n", len(r.NotRead))
	for _, n := range r.NotRead {
		fmt.Fprintf(&out, "  %s\n", notReadLine(n))
	}
	fmt.Fprintf(&out, "%s %s\n", statusNotMeasuredHeading, strings.Join(r.NotMeasured, ", "))
	_, err := w.Write(out.Bytes())
	return err
}

func countCells(c secretstatus.Counts) string {
	return fmt.Sprintf("%d\t%d\t%d\t%d", c.V1, c.CSB2, c.CSB3, c.Other)
}

func claimLabel(row secretstatus.ClaimRow) string {
	switch row.Holder {
	case secretstatus.HolderDeployment:
		return fmt.Sprintf(statusClaimDeploymentFormat, shortFingerprint(row.Fingerprint))
	case secretstatus.HolderFleetHistory:
		return statusClaimFleet
	case secretstatus.HolderNone:
		return statusClaimNone
	case secretstatus.HolderUnrecognised:
		return statusClaimUnrecognised
	}
	return statusClaimOther
}

// shortFingerprint is "sha256:" and the first 12 hex digits, as the
// SECRETS KEY column of carlos fleets ls shows a key.
func shortFingerprint(fp string) string {
	const keep = len("sha256:") + 12
	if len(fp) <= keep {
		return fp
	}
	return fp[:keep] + "…"
}

func writeVarRefs(out *bytes.Buffer, refs []secretstatus.VarRef) {
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	for _, v := range refs {
		fmt.Fprintf(tw, "  %s/%s\t%s\t%s\n", v.Account, v.App, v.Bundle, v.Var)
	}
	tw.Flush()
}

func notReadLine(n secretstatus.NotRead) string {
	if n.Reason == secretstatus.ReasonFleetRecord && n.What == "" {
		return statusFleetRecordUnnamed
	}
	text := statusNotReadText[n.Reason]
	if !strings.Contains(text, "%s") {
		return text
	}
	return fmt.Sprintf(text, n.What)
}
