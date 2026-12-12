package main

// The app policy from the command line (instance sizes and egress spec §2,
// #328, #329): `carlos apps set --egress-allow/--size`, `carlos instances set
// --size` and `carlos apps show`, all through the console's operator door,
// GET and PUT /api/cli/apps/{account}/{app}/policy (internal/console/
// apipolicy.go). The door is for system operators only, and console-only:
// there is no direct-bucket form.
//
// A write reads the policy first and sends its ETag back (If-Match, or
// If-None-Match: * when there is no object), so a change made by someone
// else in between is refused with 412. That is said, never retried here: the
// operator decides on the policy as it now stands.

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/egressaddr"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/updatewords"
)

// Copy (approved by delegation, Luna pass 2026-10-26; deck copy-instance-policy-plan1.md).
const (
	appsSetFlagEgress    = `private addresses, ranges or host names every instance of the app may reach, comma-separated, never a port. a range is no wider than /16 (IPv4) or /48 (IPv6). a name opens the private addresses it resolves to, and follows them as they change. pass the whole list; "" clears it. system operators only`
	appsSetFlagSize      = "the size the app's instances run at: small, standard, large or xlarge, or 4g, 6g, 8g, 12g, 16g, 24g, 32g, 48g, 96g or 192g on your own fleet. default uses the build's size. system operators only"
	instancesSetFlagSize = "this instance's size: small, standard, large or xlarge, or 4g, 6g, 8g, 12g, 16g, 24g, 32g, 48g, 96g or 192g on your own fleet. default follows the app's size. system operators only"
	appsSetPolicyUsage   = `Only system operators may pass --egress-allow or --size. A change reaches
the app's boxes within seconds on a box following the deployment's change index, or within about 33 minutes on another box.
--egress-allow takes at most 8 entries. A range must start at its first address, so
10.0.64.5/20 is refused; write 10.0.64.0/20. Ranges need v0.43.0 or later on
every box, and a box refuses a range that holds one of its own addresses.
A name, such as cache.example.com, needs v0.58.0 or later on every box. Each box
looks it up and follows its addresses as they change; when a lookup fails, the
box keeps the addresses it had.`
	appsSetBadEgress        = "apps set: --egress-allow: %v"
	appsSetBadSize          = "apps set: --size is small, standard, large, xlarge, one of 4g, 6g, 8g, 12g, 16g, 24g, 32g, 48g, 96g or 192g, or default, not %q"
	instancesSetBadSize     = "instances set: --size is small, standard, large, xlarge, one of 4g, 6g, 8g, 12g, 16g, 24g, 32g, 48g, 96g or 192g, or default, not %q"
	appsPolicyOldConsole    = "not found: either %s is not an app in this account, you are not a system operator, or this console predates app policies (deploy a console built from current main)"
	appsPolicyChanged       = "the policy changed while this ran. run it again"
	appsSetEgressDone       = "egress allow for %s set to %s"
	appsSetEgressCleared    = "egress allow for %s cleared"
	appsSetEgressNotChecked = "not checked against these boxes, which publish no address list (fleet boxes never do): %s. each one still refuses an entry that covers its own address"
	appsSetSizeDone         = "default size for %s set to %s. instances with their own size are unchanged"
	appsSetSizeCleared      = "default size for %s set to the build's size. instances with their own size are unchanged"
	instancesSetSizeDone    = "%s size set to %s"
	instancesSetSizeDefault = "%s size cleared. it follows the app's size"
	appsShowUsage           = "usage: carlos apps show <app> [--account <sqid|name>] [--account-id <sqid>] [--console <origin>]"
	appsShowEgress          = "egress allow   %s"
	appsShowDefault         = "default size   %s"
	appsShowOverride        = "size           %s  %s"
	appsShowNone            = "none"
	appsShowBuildSize       = "the build's size"
	appsShowStale           = "  (not in force. the instance was deleted or recreated)"
	appsShowDirectMode      = "apps show works through a console, and this shell is in direct bucket mode (CARLOS_DEPLOYMENT_BUCKET or CARLOS_DEPLOYMENT_DIR is set). log in instead: carlos auth login --console <url>"
)

// Process sizes (#1743): `carlos apps set --process <worker> --size <size>`
// and the process sizes `carlos apps show` reports. Every line is a row of
// docs/superpowers/plans/2026-12-07-process-sizes-copy.md, approved by
// Luna; its {name} words are filled by fillLinkCopy.
const (
	appsSetFlagProcess       = "the worker to give a memory limit of its own, set with --size. system operators only"                                                                                                                                                                                                                                                                                          // PZ-01
	appsSetProcessUsage      = `--process <worker> --size <size> gives one worker of a rootfs app on your own fleet a memory limit of its own, in its own slice in every copy: 4g, 6g, 8g, 12g, 16g, 24g, 32g, 48g, 96g or 192g. --size "" clears it. A change applies at the worker's next start. The first process size is permanent for the deployment: no console older than {floor} can run on it again.` // PZ-02
	appsSetProcessDone       = "process size of {worker} for {app} set to {size}. it applies at the worker's next start"                                                                                                                                                                                                                                                                                       // PZ-03
	appsSetProcessCleared    = "process size of {worker} for {app} cleared. from its next start the worker runs in the copy's slice without a size of its own"                                                                                                                                                                                                                                                 // PZ-04
	appsSetProcessNeedsSize  = `apps set: --process needs --size: a process size such as 12g, or "" to clear it`                                                                                                                                                                                                                                                                                               // PZ-13
	appsSetProcessAlone      = "apps set: --process and --size change one worker's size and nothing else. change other settings in a separate carlos apps set"                                                                                                                                                                                                                                                 // PZ-14
	appsSetProcessBadSize    = `apps set: with --process, --size is one of 4g, 6g, 8g, 12g, 16g, 24g, 32g, 48g, 96g or 192g, or "" to clear it, not "{size}"`                                                                                                                                                                                                                                                  // PZ-15
	appsSetProcessOldConsole = "not found: either {app} is not an app in this account, you are not a system operator, or this console predates process sizes (it needs {floor} or later)"                                                                                                                                                                                                                      // PZ-16
	appsSetProcessFirst      = "first process size on this deployment: from now on it cannot run a console older than {floor}, even after every process size is cleared"                                                                                                                                                                                                                                       // PZ-37
	appsShowProcessSizes     = "process sizes  {sizes}"                                                                                                                                                                                                                                                                                                                                                        // PZ-20
	appsShowUndeclared       = " (not declared by the serving release)"                                                                                                                                                                                                                                                                                                                                        // PZ-21
	processSizeStateOwed     = "not published yet. if this stays, run the same carlos apps set again"                                                                                                                                                                                                                                                                                                          // PZ-36
	processSizeStateDropped  = "dropped at {detected}: an older console wrote the policy without {missing}. this console puts them back when it next signs the policy"                                                                                                                                                                                                                                         // PZ-22
	processSizeStatePending  = "dropped at {detected}. republished at revision {revision}, not confirmed yet"                                                                                                                                                                                                                                                                                                  // PZ-23
	processSizeStateRepaired = "dropped at {detected}. republished at revision {revision}"                                                                                                                                                                                                                                                                                                                     // PZ-24
	processSizeStateRemoved  = "removed at revision {revision}: {removed}. the published policy had them, and this console's settings did not"                                                                                                                                                                                                                                                                 // PZ-35
)

// appsShowProcessIndent sets a publication state line under the value of
// the process sizes line ("process sizes  ").
const appsShowProcessIndent = "               "

// processSizeDetectedLayout is how a state line dates its incident.
const processSizeDetectedLayout = "2006-01-02 15:04 UTC"

// processSizeReq is the process-size door's body (the console's
// processSizePutReq): "" clears the worker's size.
type processSizeReq struct {
	Type string `json:"type"`
	Size string `json:"size"`
}

// apiProcessSizePublication is the publication state of an app's process
// sizes (the console's processSizePublicationView), sent only when it is
// not simply published.
type apiProcessSizePublication struct {
	State      string    `json:"state"`
	Revision   uint64    `json:"revision"`
	DetectedAt time.Time `json:"detected_at"`
	// Confirmed: the repair or the removal is known to be in the bucket.
	Confirmed bool     `json:"confirmed"`
	Missing   []string `json:"missing"`
	Removed   []string `json:"removed"`
}

// processSizeStateText is the line that says how the published policy and
// the console's settings differ, for v and the app's wanted sizes (a
// missing worker is named with its size when it has one): PZ-36, PZ-22,
// PZ-23, PZ-24 or PZ-35. "" for anything else, a removal that is decided
// but not yet confirmed among them: until it is in the bucket the
// published policy still has the entries.
func processSizeStateText(v *apiProcessSizePublication, wanted map[string]string) string {
	if v == nil {
		return ""
	}
	detected := v.DetectedAt.UTC().Format(processSizeDetectedLayout)
	revision := strconv.FormatUint(v.Revision, 10)
	switch v.State {
	case "owed":
		return processSizeStateOwed
	case "dropped":
		missing := make([]string, len(v.Missing))
		for i, w := range v.Missing {
			missing[i] = w
			if size := wanted[w]; size != "" {
				missing[i] += " " + size
			}
		}
		return fillLinkCopy(processSizeStateDropped, "detected", detected, "missing", strings.Join(missing, ", "))
	case "repair-pending":
		return fillLinkCopy(processSizeStatePending, "detected", detected, "revision", revision)
	case "repaired":
		return fillLinkCopy(processSizeStateRepaired, "detected", detected, "revision", revision)
	case "removed":
		if !v.Confirmed {
			return ""
		}
		removed := make([]string, len(v.Removed))
		for i, e := range v.Removed {
			removed[i] = strings.Replace(e, "=", " ", 1)
		}
		return fillLinkCopy(processSizeStateRemoved, "revision", revision, "removed", strings.Join(removed, ", "))
	}
	return ""
}

// policySizeDefault is the size value that removes an instance's override
// (the door's policySizeValueDefault), and the --size word for "no size of
// its own" on both verbs.
const policySizeDefault = "default"

// policyChange is the door's PUT body (policyPutReq): an absent field is left
// as it is; an empty allow clears it; "" clears the app's default size; a
// size value of "default" removes that host's override.
type policyChange struct {
	EgressAllow *[]string   `json:"egress_allow,omitempty"`
	DefaultSize *string     `json:"default_size,omitempty"`
	Size        *policySize `json:"size,omitempty"`
}

type policySize struct {
	Host  string `json:"host"`
	Value string `json:"value"`
}

// apiAppPolicy is the door's reply (policyReply): the policy, its ETag (""
// when there is no object), the egress addresses the door could not check,
// and the overrides whose instance is gone or was recreated.
type apiAppPolicy struct {
	Policy     apiPolicyBody `json:"policy"`
	ETag       string        `json:"etag"`
	NotChecked []string      `json:"not_checked"`
	Stale      []string      `json:"stale_overrides"`
	// EgressConflicts is the allowed addresses the console's fleet-address
	// report found on a fleet box (#328); absent from an older console.
	EgressConflicts []string `json:"egress_conflicts"`
	// Committed is each checked box's memory figures after a size change
	// (#329); absent when nothing changed a size, or from an older console.
	Committed []sizeCommittedBox `json:"committed,omitempty"`
	// Warnings is the console's own text for a size that may not fit
	// (PS-2-C03 and PZ-17 on a size change, PS-2-C18 on the GET and every
	// PUT); printed as it comes.
	Warnings []string `json:"warnings,omitempty"`
	// The process sizes (#1743), each absent for an app with none and from
	// an older console: the wanted sizes (the console's table), those no
	// serving release declares, the publication state when it is not
	// simply published, and, from the process-size door, whether this set
	// was the deployment's first.
	WantedProcessSizes     map[string]string          `json:"wanted_process_sizes,omitempty"`
	UndeclaredProcessSizes []string                   `json:"undeclared_process_sizes,omitempty"`
	ProcessSizePublication *apiProcessSizePublication `json:"process_size_publication,omitempty"`
	FirstProcessSize       bool                       `json:"first_process_size,omitempty"`
}

// sizeCommittedBox is one box in the reply's committed list (the console's
// sizeCommittedBox, internal/console/policysize.go). Declared here rather
// than imported: package main does not import console types.
type sizeCommittedBox struct {
	Box          string `json:"box"`
	CommittedMiB int64  `json:"committed_mib"`
	TotalMiB     int64  `json:"total_mib"`
	FreeMiB      int64  `json:"free_mib"`
}

// sizeCommittedLine is plan 3's IP3-10 (approved by delegation, Luna pass 2026-10-26).
const sizeCommittedLine = "%s: %d MiB committed to awake instances, of %d MiB. %d MiB free"

// sizeTakesEffectLine is plan 3's IP3-11 (ruling 12; approved by delegation, Luna pass 2026-10-26): printed after
// every size change, since memory changes only at an instance's next start
// or deploy and CPU and IO at once.
const sizeTakesEffectLine = "the new memory size applies at the next start. a larger size also applies at the next deploy; a smaller size waits for a cold start. CPU and IO apply now"

// printSizeCommitted prints one line per box the console checked a size
// change against, in the order the reply gives them.
func printSizeCommitted(w io.Writer, boxes []sizeCommittedBox) {
	for _, b := range boxes {
		fmt.Fprintf(w, sizeCommittedLine+"\n", b.Box, b.CommittedMiB, b.TotalMiB, b.FreeMiB)
	}
}

// printPolicyWarnings prints each warning the console composed, one per line,
// as it is.
func printPolicyWarnings(w io.Writer, warnings []string) {
	for _, s := range warnings {
		fmt.Fprintln(w, s)
	}
}

// apiPolicyBody is the part of the policy object (apppolicy.Policy) the CLI
// shows.
type apiPolicyBody struct {
	EgressAllow []string `json:"egress_allow"`
	// EgressNames is the names the allow grants (#1732); absent from an
	// older console.
	EgressNames []string                   `json:"egress_names"`
	DefaultSize string                     `json:"default_size"`
	Sizes       map[string]apiSizeOverride `json:"sizes"`
}

// entries is the allow's entries as the operator wrote them: the
// addresses and ranges, then the names (#1732).
func (p apiPolicyBody) entries() []string {
	return append(slices.Clone(p.EgressAllow), p.EgressNames...)
}

type apiSizeOverride struct {
	Size string `json:"size"`
}

// appsPolicyChangeFrom builds `carlos apps set`'s policy change from the
// flags given, checked client-side so an address or size the door is
// certain to refuse costs no round trip. It returns nil when neither flag
// was given.
func appsPolicyChangeFrom(fs *flag.FlagSet, egress, size string) (*policyChange, error) {
	var c policyChange
	if flagWasSet(fs, "egress-allow") {
		// Names (#1732) travel in the same list as addresses: the door
		// splits them, and an older console refuses a name as an entry
		// that is not an address.
		addrs, names, err := egressaddr.NormalizeEntries(strings.Split(egress, ","))
		if err != nil {
			return nil, fmt.Errorf(appsSetBadEgress, err)
		}
		norm := append(append([]string{}, addrs...), names...) // [] clears; null would leave the allow as it is
		c.EgressAllow = &norm
	}
	if flagWasSet(fs, "size") {
		v := strings.TrimSpace(size)
		if v == policySizeDefault {
			v = ""
		} else if _, ok := cgroup.SizeByName(v); !ok {
			return nil, fmt.Errorf(appsSetBadSize, size)
		}
		c.DefaultSize = &v
	}
	if c.EgressAllow == nil && c.DefaultSize == nil {
		return nil, nil
	}
	return &c, nil
}

// appsSetOtherSettings is every flag of `carlos apps set` that changes a
// setting other than a process size: --process takes none of them (PZ-14).
var appsSetOtherSettings = []string{"copies", "swap", "swap-concurrency", "instance-control", "default-updates", "default-channel",
	"default-major", "egress-allow", "interactive", "interactive-passkey", "interactive-owner-approval", "interactive-limit"}

// appsProcessSizeFrom reads --process and --size, checked client-side so a
// request the door is certain to refuse costs no round trip. It returns
// nil when --process was not given: --size alone is the app's size.
func appsProcessSizeFrom(fs *flag.FlagSet, process, size string) (*processSizeReq, error) {
	if !flagWasSet(fs, "process") {
		return nil, nil
	}
	if !flagWasSet(fs, "size") {
		return nil, errors.New(appsSetProcessNeedsSize)
	}
	for _, name := range appsSetOtherSettings {
		if flagWasSet(fs, name) {
			return nil, errors.New(appsSetProcessAlone)
		}
	}
	v := strings.TrimSpace(size)
	if v != "" && !cgroup.FleetSize(v) {
		return nil, errors.New(fillLinkCopy(appsSetProcessBadSize, "size", size))
	}
	return &processSizeReq{Type: strings.TrimSpace(process), Size: v}, nil
}

// instancesSizeFrom checks `carlos instances set --size` client-side: a
// size name, or default to follow the app's size.
func instancesSizeFrom(size string) (string, error) {
	v := strings.TrimSpace(size)
	if v == policySizeDefault {
		return v, nil
	}
	if _, ok := cgroup.SizeByName(v); !ok {
		return "", fmt.Errorf(instancesSetBadSize, size)
	}
	return v, nil
}

// policyReplyFrom reads the door's answer. A 404 with no JSON error is an
// unknown app, a caller who is not a system operator, or a console from
// before the door, and the message names all three; a 412 is a change made
// by someone else since the read.
func policyReplyFrom(app string, status int, body []byte) (apiAppPolicy, error) {
	switch {
	case status == http.StatusNotFound && !hasJSONError(body):
		return apiAppPolicy{}, fmt.Errorf(appsPolicyOldConsole, app)
	case status == http.StatusPreconditionFailed:
		return apiAppPolicy{}, errors.New(appsPolicyChanged)
	case status != http.StatusOK:
		return apiAppPolicy{}, apiErrorFromBody(status, body)
	}
	var out apiAppPolicy
	if err := json.Unmarshal(body, &out); err != nil {
		return apiAppPolicy{}, fmt.Errorf("unreadable policy reply: %w", err)
	}
	return out, nil
}

// policyAccount turns the account reference into the sqid the policy door
// takes: unlike the member doors, it resolves no names (its path segment is
// matched as a sqid). --account-id is a sqid already. Otherwise the
// reference is matched against the caller's memberships by pickAccount,
// --account's one rule (a sqid or a name, case-insensitively, an ambiguity
// refused). A reference no membership names travels as it is: an operator
// is often not a member of the account, and a sqid needs no lookup.
func (s *apiSession) policyAccount(ctx context.Context, a apiAcct) (apiAcct, error) {
	if a.Exact {
		return a, nil
	}
	accts, supported, err := s.listAccounts(ctx)
	if err != nil || !supported {
		return a, err
	}
	reg := make([]registry.Account, len(accts))
	for i, e := range accts {
		reg[i] = registry.Account{Sqid: e.Sqid, Name: e.Name}
	}
	sqid, err := pickAccount(reg, a.Seg)
	if err != nil {
		return a, err
	}
	return apiAcct{Seg: sqid, Exact: true}, nil
}

// getAppPolicy is the door's GET: the policy a write would build on now.
func (s *apiSession) getAppPolicy(ctx context.Context, a apiAcct, app string) (apiAppPolicy, error) {
	a, err := s.policyAccount(ctx, a)
	if err != nil {
		return apiAppPolicy{}, err
	}
	status, body, err := s.getJSON(ctx, apiPath(a, app, "/policy"))
	if err != nil {
		return apiAppPolicy{}, err
	}
	return policyReplyFrom(app, status, body)
}

// changeAppPolicy reads the policy, then writes c on the ETag it read. A
// 412 comes back as appsPolicyChanged and is not retried.
func (s *apiSession) changeAppPolicy(ctx context.Context, a apiAcct, app string, c policyChange) (apiAppPolicy, error) {
	a, err := s.policyAccount(ctx, a)
	if err != nil {
		return apiAppPolicy{}, err
	}
	cur, err := s.getAppPolicy(ctx, a, app)
	if err != nil {
		return apiAppPolicy{}, err
	}
	hdr := http.Header{}
	if cur.ETag == "" {
		hdr.Set("If-None-Match", "*")
	} else {
		hdr.Set("If-Match", cur.ETag)
	}
	status, _, body, err := s.sendJSONHeader(ctx, http.MethodPut, apiPath(a, app, "/policy"), c, hdr)
	if err != nil {
		return apiAppPolicy{}, err
	}
	return policyReplyFrom(app, status, body)
}

// setProcessSize is the process-size door: PUT
// /api/cli/apps/{account}/{app}/policy/process-size with the worker and its
// size, "" to clear it. It sends no precondition: the door writes one
// worker's entry under the console's own locks. A bare 404 is an unknown
// app, a caller who is not a system operator, or a console from before
// process sizes, and the message names all three (PZ-16).
func (s *apiSession) setProcessSize(ctx context.Context, a apiAcct, app, typ, size string) (apiAppPolicy, error) {
	a, err := s.policyAccount(ctx, a)
	if err != nil {
		return apiAppPolicy{}, err
	}
	status, _, body, err := s.sendJSONHeader(ctx, http.MethodPut, apiPath(a, app, "/policy/process-size"), processSizeReq{Type: typ, Size: size}, nil)
	if err != nil {
		return apiAppPolicy{}, err
	}
	if status == http.StatusNotFound && !hasJSONError(body) {
		return apiAppPolicy{}, errors.New(fillLinkCopy(appsSetProcessOldConsole, "app", app, "floor", release.ProcessSizesFloor))
	}
	return policyReplyFrom(app, status, body)
}

// appsSetProcessSizeRun is `carlos apps set <app> --process <worker> --size
// <size>`: the door, then PZ-03 (or PZ-04 for a clear), the console's
// warnings, and PZ-37 when this set was the deployment's first. A refusal,
// the floor not confirmed (PZ-40) among them, is an error and exit 1.
func appsSetProcessSizeRun(ctx context.Context, sess *apiSession, acct apiAcct, app string, req processSizeReq) error {
	got, err := sess.setProcessSize(ctx, acct, app, req.Type, req.Size)
	if err != nil {
		return fmt.Errorf(appsSetError, err)
	}
	if req.Size == "" {
		fmt.Fprintln(stdout, fillLinkCopy(appsSetProcessCleared, "worker", req.Type, "app", app))
	} else {
		fmt.Fprintln(stdout, fillLinkCopy(appsSetProcessDone, "worker", req.Type, "app", app, "size", req.Size))
	}
	printPolicyWarnings(stdout, got.Warnings)
	if got.FirstProcessSize {
		fmt.Fprintln(stdout, fillLinkCopy(appsSetProcessFirst, "floor", release.ProcessSizesFloor))
	}
	return nil
}

// appsSetPolicyRun is the policy part of `carlos apps set`: the change, then
// one line for each field it carried, from what the console stored.
func appsSetPolicyRun(ctx context.Context, sess *apiSession, acct apiAcct, app string, c policyChange) error {
	got, err := sess.changeAppPolicy(ctx, acct, app, c)
	if err != nil {
		return fmt.Errorf(appsSetError, err)
	}
	if c.EgressAllow != nil {
		if entries := got.Policy.entries(); len(entries) == 0 {
			fmt.Fprintf(stdout, appsSetEgressCleared+"\n", app)
		} else {
			fmt.Fprintf(stdout, appsSetEgressDone+"\n", app, strings.Join(entries, ", "))
		}
		if len(got.NotChecked) > 0 {
			fmt.Fprintf(stdout, appsSetEgressNotChecked+"\n", strings.Join(got.NotChecked, ", "))
		}
	}
	if c.DefaultSize != nil {
		if got.Policy.DefaultSize == "" {
			fmt.Fprintf(stdout, appsSetSizeCleared+"\n", app)
		} else {
			fmt.Fprintf(stdout, appsSetSizeDone+"\n", app, got.Policy.DefaultSize)
		}
		printSizeCommitted(stdout, got.Committed)
		printPolicyWarnings(stdout, got.Warnings)
		fmt.Fprintln(stdout, sizeTakesEffectLine)
	} else {
		printPolicyWarnings(stdout, got.Warnings)
	}
	return nil
}

// instancesSetSizeRun is the size part of `carlos instances set`: one host's
// override through the app's policy, and a line from what the console
// stored.
func instancesSetSizeRun(ctx context.Context, sess *apiSession, acct apiAcct, app, host, size string) error {
	got, err := sess.changeAppPolicy(ctx, acct, app, policyChange{Size: &policySize{Host: host, Value: size}})
	if err != nil {
		return fmt.Errorf("instances set: %v", err)
	}
	if o, ok := got.Policy.Sizes[host]; ok {
		fmt.Fprintf(stdout, instancesSetSizeDone+"\n", host, o.Size)
	} else {
		fmt.Fprintf(stdout, instancesSetSizeDefault+"\n", host)
	}
	printSizeCommitted(stdout, got.Committed)
	printPolicyWarnings(stdout, got.Warnings)
	fmt.Fprintln(stdout, sizeTakesEffectLine)
	return nil
}

// runAppsShow is `carlos apps show <app>`: the operator's view of the app's
// policy.
func runAppsShow(args []string) {
	lead, args := leadingArg(args)
	fs := flag.NewFlagSet("apps show", flag.ExitOnError)
	acctRaw := fs.String("account", "", "account (sqid or name) the app belongs to (default: your only account, or the configured/chosen one)")
	acctIDRaw := fs.String("account-id", "", updatewords.Text("settings.cli.flag-account-id"))
	consoleFlag := consoleOption(fs, "console to act through (default: the only logged-in one)")
	fs.Usage = flagUsage(fs, appsShowUsage)
	fs.Parse(args)
	app := lead
	switch {
	case app == "" && fs.NArg() == 1:
		app = strings.TrimSpace(fs.Arg(0))
	case fs.NArg() != 0:
		log.Fatal(appsShowUsage)
	}
	if app == "" {
		log.Fatal(appsShowUsage)
	}
	if err := validAppName(app); err != nil {
		log.Fatal(err)
	}
	sess, err := resolveMode(*consoleFlag)
	if err != nil {
		log.Fatal(err)
	}
	if sess == nil {
		log.Fatal(appsShowDirectMode)
	}
	acct := resolvedAccount(sess, acctRaw, acctIDRaw)
	if err := appsShowRun(context.Background(), sess, acct, app); err != nil {
		log.Fatal(err)
	}
}

// appsShowRun prints the policy: the egress allow, the app's default size,
// and each instance's own size, sorted by host, marking an override whose
// instance is gone or was recreated, then the process sizes (#1743), then
// the console's warnings.
func appsShowRun(ctx context.Context, sess *apiSession, acct apiAcct, app string) error {
	got, err := sess.getAppPolicy(ctx, acct, app)
	if err != nil {
		return err
	}
	p := got.Policy
	egress := appsShowNone
	if entries := p.entries(); len(entries) > 0 {
		shown := make([]string, len(entries))
		for i, a := range entries {
			shown[i] = a
			if slices.Contains(got.EgressConflicts, a) {
				shown[i] = "!" + a
			}
		}
		egress = strings.Join(shown, ", ")
	}
	fmt.Fprintf(stdout, appsShowEgress+"\n", egress)
	def := appsShowBuildSize
	if p.DefaultSize != "" {
		def = p.DefaultSize
	}
	fmt.Fprintf(stdout, appsShowDefault+"\n", def)
	stale := map[string]bool{}
	for _, h := range got.Stale {
		stale[h] = true
	}
	hosts := make([]string, 0, len(p.Sizes))
	for h := range p.Sizes {
		hosts = append(hosts, h)
	}
	sort.Strings(hosts)
	for _, h := range hosts {
		line := fmt.Sprintf(appsShowOverride, h, p.Sizes[h].Size)
		if stale[h] {
			line += appsShowStale
		}
		fmt.Fprintln(stdout, line)
	}
	printAppsShowProcessSizes(stdout, got)
	printPolicyWarnings(stdout, got.Warnings)
	return nil
}

// printAppsShowProcessSizes is `carlos apps show`'s process sizes (#1743),
// after the size lines: PZ-20 with each worker's size, sorted, PZ-21 after
// one no serving release declares, and the publication state's line
// indented under the value when there is one. Nothing for an app with no
// process size and no state, whose output is what it always was.
func printAppsShowProcessSizes(w io.Writer, got apiAppPolicy) {
	state := processSizeStateText(got.ProcessSizePublication, got.WantedProcessSizes)
	if len(got.WantedProcessSizes) == 0 && state == "" {
		return
	}
	workers := make([]string, 0, len(got.WantedProcessSizes))
	for worker := range got.WantedProcessSizes {
		workers = append(workers, worker)
	}
	sort.Strings(workers)
	entries := make([]string, len(workers))
	for i, worker := range workers {
		entries[i] = worker + " " + got.WantedProcessSizes[worker]
		if slices.Contains(got.UndeclaredProcessSizes, worker) {
			entries[i] += appsShowUndeclared
		}
	}
	sizes := appsShowNone
	if len(entries) > 0 {
		sizes = strings.Join(entries, ", ")
	}
	fmt.Fprintln(w, fillLinkCopy(appsShowProcessSizes, "sizes", sizes))
	if state != "" {
		fmt.Fprintln(w, appsShowProcessIndent+state)
	}
}
