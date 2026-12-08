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
	"strings"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/egressaddr"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/updatewords"
)

// Copy (approved by delegation, Luna pass 2026-10-26; deck copy-instance-policy-plan1.md).
const (
	appsSetFlagEgress    = `private addresses or ranges every instance of the app may reach, comma-separated, never a port. a range is no wider than /16 (IPv4) or /48 (IPv6). pass the whole list; "" clears it. system operators only`
	appsSetFlagSize      = "the size the app's instances run at: small, standard, large or xlarge, or 4g, 6g, 8g, 12g, 16g, 24g, 32g, 48g, 96g or 192g on your own fleet. default uses the build's size. system operators only"
	instancesSetFlagSize = "this instance's size: small, standard, large or xlarge, or 4g, 6g, 8g, 12g, 16g, 24g, 32g, 48g, 96g or 192g on your own fleet. default follows the app's size. system operators only"
	appsSetPolicyUsage   = `Only system operators may pass --egress-allow or --size. A change reaches
the app's boxes within seconds on a box following the deployment's change index, or within about 33 minutes on another box.
--egress-allow takes at most 8 entries. A range must start at its first address, so
10.0.64.5/20 is refused; write 10.0.64.0/20. Ranges need v0.43.0 or later on
every box, and a box refuses a range that holds one of its own addresses.`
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
	// (PS-2-C03 on a size change, PS-2-C18 on the GET and every PUT);
	// printed as it comes.
	Warnings []string `json:"warnings,omitempty"`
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
	EgressAllow []string                   `json:"egress_allow"`
	DefaultSize string                     `json:"default_size"`
	Sizes       map[string]apiSizeOverride `json:"sizes"`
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
		norm, err := egressaddr.Normalize(strings.Split(egress, ","))
		if err != nil {
			return nil, fmt.Errorf(appsSetBadEgress, err)
		}
		if norm == nil {
			norm = []string{} // [] clears; null would leave the allow as it is
		}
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

// appsSetPolicyRun is the policy part of `carlos apps set`: the change, then
// one line for each field it carried, from what the console stored.
func appsSetPolicyRun(ctx context.Context, sess *apiSession, acct apiAcct, app string, c policyChange) error {
	got, err := sess.changeAppPolicy(ctx, acct, app, c)
	if err != nil {
		return fmt.Errorf(appsSetError, err)
	}
	if c.EgressAllow != nil {
		if len(got.Policy.EgressAllow) == 0 {
			fmt.Fprintf(stdout, appsSetEgressCleared+"\n", app)
		} else {
			fmt.Fprintf(stdout, appsSetEgressDone+"\n", app, strings.Join(got.Policy.EgressAllow, ", "))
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
// instance is gone or was recreated, then the console's warnings.
func appsShowRun(ctx context.Context, sess *apiSession, acct apiAcct, app string) error {
	got, err := sess.getAppPolicy(ctx, acct, app)
	if err != nil {
		return err
	}
	p := got.Policy
	egress := appsShowNone
	if len(p.EgressAllow) > 0 {
		shown := make([]string, len(p.EgressAllow))
		for i, a := range p.EgressAllow {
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
	printPolicyWarnings(stdout, got.Warnings)
	return nil
}
