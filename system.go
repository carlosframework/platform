package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/carlosframework/platform/internal/clireg"
	"github.com/carlosframework/platform/internal/dbreads"
	"github.com/carlosframework/platform/internal/host"
	"github.com/carlosframework/platform/internal/hostenv"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// carlos system: what is not an app (spec §0, the console-as-an-app
// dividing line), and what is true of the DEPLOYMENT rather than of one app.
//
// Two families live here. The first is the platform's own binary: one
// component today, the router — the substrate binary. `carlos system router
// update` is the same verb scoped to it, so the command Paul named works and
// a future split needs no new verb. The second is deployment-wide settings an
// operator owns, which today is `antivirus`: whether object scanning is on at
// all, a question whose answer should not require logging into a box to read
// a unit file.
//
// They are one command because they answer the same shape of question — what
// is this deployment doing — and they keep separate verbs because the
// authority differs: the update family wants an ops account OWNER or an
// address on CARLOS_SYSTEM_OPERATORS (local builds the owner's alone), antivirus
// wants an address on CARLOS_STORE_OPERATORS.

const systemComponentRouter = "router"

// systemCommand is `carlos system`: one child list, the words systemVerb's
// case list and runSystem's arms used to hold in two places (registry spec
// A6). `router` is transparent: `carlos system router <verb>` is `carlos
// system <verb>`, the component dropped once. The box plumbing dispatchers
// (guard-exec, group-maintenance, files, host-env) stay one leaf each with
// all their arguments (spec A0). named-units is a family: root's install
// and the operator's put and show.
func systemCommand() *clireg.Node {
	const (
		op  = clireg.Operator
		box = clireg.BoxLocal
	)
	return noHint(&clireg.Node{
		Name:     "system",
		Audience: op,
		Children: []*clireg.Node{
			{Name: systemComponentRouter, Transparent: true},
			raw("runsc-ensure", box, host.RunSystemRunscEnsure),
			// carlos-image-ensure.service's oneshot (edge image resize
			// plan 2, Task 6); root's, not for operators.
			raw("image-ensure", box, func(args []string) {
				ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
				defer stop()
				host.RunSystemImageEnsure(ctx, args)
			}),
			raw("exec-sandbox-allows-prev", box, host.RunSystemExecSandboxAllowsPrev),
			// The recovery unit's PROXY protocol gate on carlos.prev (edge
			// PPv2 spec §7.3); root's, not for operators.
			raw("proxy-allows-prev", box, host.RunSystemProxyAllowsPrev),
			// The recovery unit's storage generations floor gate on
			// carlos.prev; root's, not for operators.
			raw("generations-allows-prev", box, host.RunSystemGenerationsAllowsPrev),
			raw("group-maintenance", box, func(args []string) {
				os.Exit(host.RunGroupMaintenance(args, os.Stdin, os.Stdout, os.Stderr))
			}),
			systemEdgeCommand(),
			systemDemosCommand(),
			systemSharesCommand(),
			systemManagedFleetsCommand(),
			raw("files", box, host.RunSystemFiles),
			raw("guard-arm", box, host.RunSystemGuardArm),
			raw("guard-exec", box, host.RunSystemGuardExec),
			raw("journal-migrate", box, host.RunSystemJournalMigrate),
			// Root's floor gate for the system units; not for operators.
			raw("floor-allows-prev", box, host.RunSystemFloorAllowsPrev),
			raw("update", op, runSystemUpdate),
			rawErr("hold", op, runSystemHold),
			rawErr("release", op, runSystemRelease),
			raw("status", op, runSystemStatus),
			rawErr("incidents", op, runSystemIncidents),
			rawErr("ha-readiness", op, runSystemHAReadiness),
			raw("rollback", op, runSystemRollback),
			raw("cancel-activation", op, runSystemCancelActivation),
			raw("apply", box, host.RunSystemApply),
			systemAntivirusCommand(),
			systemPDFCommand(),
			systemMediaCommand(),
			systemLayoutCommand(),
			systemGeoipCommand(),
			systemOneVerbCommand("seeds-floor", "publish", runSystemSeedsFloorPublish),
			systemOneVerbCommand("legacy-routes", "assign", runSystemLegacyRoutesAssign),
			systemOneVerbCommand("lifetimes", "cutover", runSystemLifetimesCutover),
			systemOneVerbCommand("hosts-used", "status", runSystemHostsUsedStatus),
			systemBoxCommand(),
			systemGroupCommand(),
			// A joining box's own release (region HA spec 2 §5 step 3); root.
			raw("install-channel", box, host.RunSystemInstallChannel),
			// host.env from and into the deployment's parameters (§5 step 2).
			raw("host-env", box, hostenv.RunSystemHostEnv),
			systemNamedUnitsCommand(),
			// A managed box's first contact: root, run by
			// carlos-managed-boot.service on every boot. Not for operators.
			// The oneshot's own lifetime is the process's: no caller context.
			raw("managed-boot", box, func(args []string) { host.RunSystemManagedBoot(context.Background(), args) }),
			// The db-read worker (db region forward spec §8.3): systemd starts
			// it per connection to carlos-dbread.socket. Never run by hand.
			raw("db-worker", box, dbreads.RunWorker),
		},
		Fallback: systemFallback,
	})
}

// systemFallback is runSystem's old default and help arms: help on stderr
// and exit 0; otherwise the message systemUnknownVerbMessage chooses, the
// usage, exit 2. consumed ends with the component when `router` was typed
// and dropped, which is what tells `carlos system router` (no verb given)
// from bare `carlos system` (nothing said).
func systemFallback(args, consumed []string) {
	if len(args) > 0 {
		switch args[0] {
		case "help", "-h", "--help":
			systemUsage()
			return
		}
	}
	typed := args
	if len(consumed) > 0 && consumed[len(consumed)-1] == systemComponentRouter {
		typed = append([]string{systemComponentRouter}, args...)
	}
	if msg := systemUnknownVerbMessage(typed, args); msg != "" {
		fmt.Fprintf(os.Stderr, "%s\n\n", msg)
	}
	systemUsage()
	os.Exit(2)
}

// systemVerb reads `carlos system [router] <verb> ...` the way the walk
// does, from systemCommand's children: the verb, what follows it, and the
// component. An unmatched word is verb "" with rest = what was left.
func systemVerb(args []string) (verb string, rest []string, component string) {
	component = systemComponentRouter
	if len(args) > 0 && args[0] == systemComponentRouter {
		args = args[1:]
	}
	if len(args) == 0 {
		return "", nil, component
	}
	switch args[0] {
	case "help", "-h", "--help":
		return args[0], args[1:], component
	}
	for _, c := range systemCommand().Children {
		if !c.Transparent && c.Name == args[0] {
			return args[0], args[1:], component
		}
	}
	return "", args, component
}

func runSystem(args []string) {
	clireg.Dispatch(systemCommand(), args)
}

// systemEdgeCommand is `carlos system edge trust-barrier|trust-resume|
// trust-status` (edge PPv2 spec §4.7): root verbs on the box that reach
// the agent's edge the way group-maintenance's drain verbs do. Any other
// word, or none, is host.RunSystemEdge's usage.
func systemEdgeCommand() *clireg.Node {
	const box = clireg.BoxLocal
	verb := func(name string) *clireg.Node {
		return raw(name, box, func(args []string) {
			os.Exit(host.RunSystemEdge(append([]string{name}, args...), os.Stdout, os.Stderr))
		})
	}
	return noHint(&clireg.Node{
		Name:     "edge",
		Audience: box,
		Children: []*clireg.Node{verb("trust-barrier"), verb("trust-resume"), verb("trust-status")},
		Fallback: func(args, _ []string) {
			os.Exit(host.RunSystemEdge(args, os.Stdout, os.Stderr))
		},
	})
}

// systemOneVerbCommand is a family with a single sub-verb (seeds-floor
// publish, legacy-routes assign, lifetimes cutover, hosts-used status):
// any other word, or none, is the usage and exit 2.
func systemOneVerbCommand(name, verb string, run func([]string)) *clireg.Node {
	return &clireg.Node{
		Name:     name,
		Audience: clireg.Operator,
		Children: []*clireg.Node{raw(verb, clireg.Operator, run)},
		Fallback: func(args, _ []string) {
			systemUsage()
			os.Exit(2)
		},
	}
}

// systemUnknownVerbMessage is the line above the usage when no verb matched.
// It reads REST, not args, because systemVerb has already eaten the optional
// component: `carlos system router console` is an unknown verb "console",
// never an unknown verb "router". "" means say nothing at all — bare
// `carlos system` is someone asking for the usage, not a typo to report.
func systemUnknownVerbMessage(args, rest []string) string {
	switch {
	case len(rest) > 0:
		return fmt.Sprintf("system: unknown verb %q", rest[0])
	case len(args) > 0:
		return "system: no verb given"
	default:
		return ""
	}
}

func systemUsage() {
	fmt.Fprint(os.Stderr, `usage: carlos system <verb> [flags]
       carlos system router <verb> [flags]
       carlos system demos <status|serving on|serving off|takedown|takedown-status>
       carlos system managed-fleets <show|set --file f.json|confirm-gone <fleet> <label>>
       carlos system antivirus <status|enable|disable|rotate-webhook-key> [flags]
       carlos system pdf status
       carlos system media status
       carlos system geoip <publish|status|off> [flags]
       carlos system seeds-floor publish --min-release <release>
       carlos system legacy-routes assign --name <name> --to <account>/<app>
       carlos system lifetimes cutover [--no-wait]
       carlos system hosts-used status
       carlos system incidents [--closed] [--json]
       carlos system ha-readiness [--region <region>] [--all] [--json]
       carlos system named-units install <file>
       carlos system named-units <put|show> --instance <id> [flags]
       carlos system box role <box> <default|legacy|platform>
       carlos system box publish-record
       carlos system group role <region> <default|legacy>
       carlos system host-env <write|seed> --deployment <name> --region <code> [flags]

The platform's own binary (ops account owners and CARLOS_SYSTEM_OPERATORS):

  update    promote a platform release to a channel; every box on it rolls itself
  status    every box: platform, channel, running build, channel target, last apply outcome
  incidents `+systemIncidentsCopy["usage.desc"]+`
  ha-readiness
            `+systemHAReadinessCopy["usage.desc"]+`
  rollback  point a channel back at the release before this one
  hold      keep boxes on the release they run: they start no platform
            update until released or the hold ends (--for, 2h by default)
  release   let a held box take the channel's release
  cancel-activation
            release a channel's activation reservation that was never
            published, so promote and rollback work again
  apply     (root oneshot behind carlos-system-update.service; not for operators)
  layout    migrate|revert|status: move every instance into its own directory
            and namespace, or back; see carlos system layout help
  seeds-floor publish --min-release <release>
            the first release whose boxes can place a seed, such as v0.27.0
  legacy-routes assign --name <name> --to <account>/<app>
            `+systemLegacyRoutesVerb+`
  lifetimes cutover [--no-wait]
            switch a console without host claims onto instance lifetimes,
            once, after the old console has stopped. Waits until they are on
  hosts-used status
            the hostname history: its mode, how many hostnames it has
            recorded, its closed fleets and its floor
  box role <box> <default|legacy|platform>
            whether new instances may be placed on a box. A legacy or
            platform box keeps the instances it has and takes no new ones
  group role <region> <default|legacy>
            the same for every box a region's group has enrolled, and for
            every box it enrolls later
  box publish-record
            run on a box as the agent user, with systemd-run -p User=carlos:
            publish its AWS-signed identity record to the deployment
            bucket, once. It never replaces or deletes a record

A box a region's group launches (region HA):

  host-env write   build host.env from the deployment's parameters (root)
  host-env seed    copy a box's host.env into the deployment's parameters
  install-channel  install the release this box's channel names (root)

A fixed box's named units (see carlos system named-units help):

  named-units install  install a declaration file on the box (root)
  named-units put      write a box's declarations to its parameter
  named-units show     the box's parameter and its last report

Deployment-wide settings (CARLOS_STORE_OPERATORS):

  pdf status

  antivirus status    is object scanning wired, switched on, and answering?
                      Reports wiring and policy separately, because they fail
                      separately.
  antivirus enable    turn object scanning on for this deployment. Refused if
                      no engine is wired: a record claiming enabled with
                      nothing behind it would report health where no scan can
                      run.
  antivirus disable   turn it off. Takes effect on the next tick — no restart,
                      which is the point of the switch living in a record
                      rather than in the unit file.
  antivirus rotate-webhook-key
                      deliver the current master-derived callback secret to
                      every scanning-enabled app, one bounded batch at a
                      time. Skips apps already on that key, restarts the
                      rest, and is safe to run again.

Platform GeoIP (ops account owners and CARLOS_SYSTEM_OPERATORS):

  geoip publish <file.mmdb>  publish a MaxMind-format database (DB-IP Lite or
                             GeoLite2) to every edge. -force skips the shrink check
  geoip status               the published database, and whether every box
                             strips forged headers and has it
  geoip off                  stop: edges drop the database and send no geo headers

Enabling antivirus scans nothing by itself: a member still requests scanning
for their app, and an operator still grants it per store.

The platform is not an app: the console is updated with carlos deploy --app console.
`)
}

// ---- the console's answers ---------------------------------------------

// systemPointerRow is one channel in GET /api/cli/system/status's "pointers".
// Error is the console saying it FOUND a pointer and could not verify it —
// distinct from a null pointer, which means the channel has never been
// promoted. Rendering the two the same way would hide the only one of them
// that is an emergency.
type systemPointerRow struct {
	Version    string    `json:"version"`
	PromotedAt time.Time `json:"promoted_at"`
	Spread     string    `json:"spread"`
	Source     string    `json:"source"`
	History    int       `json:"history"`
	Error      string    `json:"error"`
	// Holds are the channel's per-box update holds (system_hold.go). A
	// console from before holds leaves it empty.
	Holds []systemHoldRow `json:"holds"`
}

// systemStateRow is a box's last self-update outcome, as the box published it
// in its heartbeat (internal/status.SystemState).
type systemStateRow struct {
	Channel    string    `json:"channel"`
	Version    string    `json:"version"`
	PromotedAt time.Time `json:"promoted_at"`
	Outcome    string    `json:"outcome"`
	Reason     string    `json:"reason"`
	At         time.Time `json:"at"`
}

type systemBoxRow struct {
	Label string `json:"label"`
	// Fleet is the box's fleet, "" for a platform box (and from a console
	// before holds): what a hold names a box by, with Label.
	Fleet    string          `json:"fleet"`
	Region   string          `json:"region"`
	Platform string          `json:"platform"`
	Channel  string          `json:"channel"`
	Release  string          `json:"release"`
	Target   string          `json:"target"`
	System   *systemStateRow `json:"system"`
	Stale    bool            `json:"stale"`
	// InstanceID, HeartbeatAt and NamedUnits are what carlos system
	// named-units show reads. A console from before them leaves them zero.
	InstanceID  string                   `json:"instance_id"`
	HeartbeatAt time.Time                `json:"heartbeat_at"`
	NamedUnits  *status.NamedUnitsStatus `json:"named_units"`
	// ConsoleFleet is how the box's edge reaches its console for fleet
	// boxes' calls (hub console spec §8). nil on a box with neither, or
	// from a console before the field.
	ConsoleFleet *status.ConsoleFleet `json:"console_fleet"`
}

// systemStatusResponse is the whole picture in one read. Partial says the box
// list is INCOMPLETE — a fleet's heartbeats could not be read — so a short
// list is never mistaken for a small fleet.
type systemStatusResponse struct {
	Pointers  map[string]*systemPointerRow `json:"pointers"`
	Boxes     []systemBoxRow               `json:"boxes"`
	Partial   bool                         `json:"partial"`
	Bootstrap *systemBootstrapRow          `json:"bootstrap"`
}

// systemBootstrapRow is bootstrap/carlos, the binary a new box boots,
// against stable's signed linux-arm64 artifact (issue #316). nil when there
// is nothing to compare, or the console predates the field.
type systemBootstrapRow struct {
	Version string `json:"version"` // stable's version
	Key     string `json:"key"`     // stable's mirrored linux-arm64 artifact
	State   string `json:"state"`   // current, behind or unreadable
	Error   string `json:"error"`
}

// ---- carlos system update ----------------------------------------------

func runSystemUpdate(args []string) {
	fs := flag.NewFlagSet("system update", flag.ExitOnError)
	consoleFlag := consoleOption(fs, "console origin (default: the only logged-in one)")
	channel := fs.String("channel", "stable", "canary or stable")
	version := fs.String("version", "", "release tag to promote (default: the latest public release); with --file, the version the binary reports")
	file := fs.String("file", "", "a locally built binary instead of a public release (dev and pre-release; ops account owners only)")
	platform := fs.String("platform", "linux-arm64", "with --file: the binary's <goos>-<goarch>")
	spread := fs.String("spread", "5m", "boxes jitter their restarts over this; 0 for a hotfix")
	var holds holdBoxes
	fs.Var(&holds, "hold", "a box that does not start this update: <fleet>/<label>, or a platform box's label; repeat it, or separate boxes with commas")
	holdFor := fs.String("for", "", "with --hold: how long the holds last (default 2h, at most 24h)")
	holdReason := fs.String("reason", "", "with --hold: why, shown in carlos system status")
	yes := fs.Bool("yes", false, "do not ask")
	allowBelowRootfsFloor := fs.Bool(release.RootfsFloorOverrideFlag, false, release.RootfsFloorOverrideUsage)
	allowBelowRegionalFloor := fs.Bool(release.RegionalFloorOverrideFlag, false, release.RegionalFloorOverrideUsage)
	allowBelowFleetForwardFloor := fs.Bool(release.FleetForwardFloorOverrideFlag, false, release.FleetForwardFloorOverrideUsage)
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)
	if *file != "" && *version == "" {
		log.Fatal("--file needs --version: the console cannot run a foreign-arch binary to ask it")
	}
	sess := requireDeployAPISession(*consoleFlag)
	ctx := context.Background()

	// What this reaches, before it is done.
	cur, err := systemUpdateStatus(ctx, sess)
	if err != nil {
		log.Fatalf("carlos system update: %v", err)
	}
	held := map[string]bool{}
	for _, h := range holds {
		held[h] = true
	}
	var reach []string
	for _, b := range cur.Boxes {
		if b.Channel == *channel {
			line := fmt.Sprintf("%s (%s, running %s)", release.SystemHoldBox(b.Fleet, b.Label), orDash(b.Platform), orDash(b.Release))
			if held[release.SystemHoldBox(b.Fleet, b.Label)] {
				if release.SystemHoldHonouredBy(b.Release) {
					line += ", held"
				} else {
					line += ", hold set, but its version does not honour holds"
				}
			}
			reach = append(reach, line)
		}
	}
	// Without --version the tag comes from the feed's latest.txt, resolved
	// HERE so the prompt names it: an unsigned pointer the operator never
	// sees is one they cannot judge (hunt H6-M3). The request carries the
	// confirmed tag, and the console refuses it if it is below the channel's
	// current release.
	target, err := systemUpdateTarget(*version, func() (string, error) { return fetchLatest(10 * time.Second) })
	if err != nil {
		log.Fatalf("carlos system update: %v", err)
	}
	fmt.Fprintf(stdout, "promote %s to %s/%s — %d box(es) will roll over %s:\n", target.what, systemComponentRouter, *channel, len(reach), *spread)
	for _, r := range reach {
		fmt.Fprintf(stdout, "  %s\n", r)
	}
	if len(reach) == 0 {
		mutedf(stdout, "  (no box reports channel %s yet; boxes on an older build count as stable)\n", *channel)
	}
	if cur.Partial {
		fmt.Fprintf(stdout, "  %s\n", colorFor(stdout).warn("some fleets could not be read; more boxes than these may roll"))
	}
	if msg := systemLadderWarning(cur.Pointers, *channel, target.tag); msg != "" {
		fmt.Fprintf(stdout, "%s\n", colorFor(stdout).warn(msg))
	}
	if !*yes {
		if !interactiveTerminal() {
			log.Fatal("no terminal to confirm on; pass --yes")
		}
		if !promptYes(stdout, "go ahead? [y/N] ") {
			return
		}
	}

	in := map[string]any{"channel": *channel, "spread": *spread}
	if *allowBelowRootfsFloor {
		in["allow_below_rootfs_floor"] = true
	}
	if *allowBelowRegionalFloor {
		in["allow_below_regional_floor"] = true
	}
	if *allowBelowFleetForwardFloor {
		in["allow_below_fleet_forward_floor"] = true
	}
	// The tag the operator just confirmed is the tag promoted: a resolved
	// one rides with "latest": true, so the console promotes exactly it
	// (never a second resolution of the feed) and still holds it to the
	// resolved-latest floor (hunt H6-M3, fix round 1). A console older
	// than the field refuses the request as a body it does not understand;
	// --version works there.
	in["version"] = target.tag
	if !target.typed {
		in["latest"] = true
	}
	// --for and --reason without --hold are sent as given: the console
	// refuses them, so this verb adds no exit of its own.
	if len(holds) > 0 {
		in["holds"] = []string(holds)
	}
	if *holdFor != "" {
		in["hold_for"] = *holdFor
	}
	if *holdReason != "" {
		in["hold_reason"] = *holdReason
	}
	if *file != "" {
		handle, err := sess.uploadSystemBinary(ctx, *file, *version, *platform)
		if err != nil {
			log.Fatalf("upload: %v", err)
		}
		in["upload"] = handle
	}
	st, body, err := sess.postJSON(ctx, "/api/cli/system/update", in)
	if err != nil {
		log.Fatalf("carlos system update: %v", err)
	}
	if st != http.StatusOK {
		// 409 is the one refusal that carries somewhere to go: the id of the
		// promote already running on this channel, which the operator can
		// watch instead of starting a second one.
		var busy struct {
			Error string `json:"error"`
			Job   string `json:"job"`
		}
		if st == http.StatusConflict && json.Unmarshal(body, &busy) == nil && busy.Job != "" {
			log.Fatalf("carlos system update: %s (job %s)", busy.Error, busy.Job)
		}
		log.Fatalf("carlos system update: %s", systemHoldDoorError(st, body))
	}
	job, err := systemUpdateJob(body, *channel)
	if err != nil {
		log.Fatal(err)
	}
	if err := sess.watchSystemJob(ctx, job, stdout); err != nil {
		log.Fatal(err)
	}
	fmt.Fprintf(stdout, "%s boxes on %s roll themselves; watch with: carlos system status --channel %s\n",
		colorFor(stdout).ok("promoted"), *channel, *channel)
}

// systemUpdateStatus is the console's system status, read before `carlos
// system update` promotes anything, so the preview can name the boxes it
// reaches. A body that does not parse is an error: read on, and the preview
// would say "0 box(es) will roll" about a promote that may reach every box.
func systemUpdateStatus(ctx context.Context, sess *apiSession) (systemStatusResponse, error) {
	var cur systemStatusResponse
	st, body, err := sess.getJSON(ctx, "/api/cli/system/status")
	if err != nil {
		return cur, err
	}
	if st != http.StatusOK {
		return cur, apiErrorFromBody(st, body)
	}
	if err := json.Unmarshal(body, &cur); err != nil {
		return cur, fmt.Errorf("could not read the console's system status, so there is no telling which boxes this would reach; nothing was promoted (%v)", err)
	}
	return cur, nil
}

// systemUpdateTarget is what `carlos system update` is about to promote:
// the tag, how the prompt names it, and whether the operator typed it. A
// typed --version is itself. An empty one is resolved through resolve (the
// feed's latest.txt) so the prompt can say "v0.30.1 (the latest public
// release)" instead of a phrase the operator cannot check; the request
// names that tag with "latest": true, so what is promoted is what was
// confirmed. A feed that cannot be reached is an error, not a fallback to a
// blind promote: the operator can name the release with --version.
type systemTarget struct {
	tag   string
	what  string
	typed bool
}

func systemUpdateTarget(version string, resolve func() (string, error)) (systemTarget, error) {
	if version != "" {
		return systemTarget{tag: version, what: version, typed: true}, nil
	}
	tag, err := resolve()
	if err != nil {
		return systemTarget{}, fmt.Errorf("could not resolve the latest public release: %v. Name one with --version", err)
	}
	return systemTarget{tag: tag, what: tag + " (the latest public release)"}, nil
}

// systemLadderWarning is the canary → stable ladder, said out loud and not
// enforced. A promote straight to stable is a legitimate thing to do — a
// hotfix at three in the morning, a build that has already proved itself
// somewhere else — so this is a line to read, never a refusal: the operator
// is the one who knows whether the rung was skipped on purpose.
//
// It stays quiet unless it is certain. Without --version the tag is the one
// systemUpdateTarget resolved from the feed, so it is compared like a typed
// one; an empty version (no tag to name) says nothing, since a warning would
// be a guess. Only stable has a rung below it worth naming.
func systemLadderWarning(pointers map[string]*systemPointerRow, channel, version string) string {
	if channel != "stable" || version == "" {
		return ""
	}
	if canary := pointers["canary"]; canary != nil && canary.Version == version {
		return ""
	}
	return fmt.Sprintf("warning: %s has not been on canary; promoting straight to stable", version)
}

// systemUpdateJob reads the job id out of the console's 200 answer to a
// promote. The promote is already under way by then, so neither refusal
// says it failed: each says the job cannot be watched from here and where
// to look instead. An empty id used to be polled as /jobs/ for 15 minutes.
func systemUpdateJob(body []byte, channel string) (string, error) {
	var started struct {
		Job string `json:"job"`
	}
	if err := json.Unmarshal(body, &started); err != nil {
		return "", fmt.Errorf("carlos system update: the console accepted the promote but its answer could not be read (%v); follow it with: carlos system status --channel %s", err, channel)
	}
	if started.Job == "" {
		return "", fmt.Errorf("carlos system update: the console accepted the promote but named no job to watch; follow it with: carlos system status --channel %s", channel)
	}
	return started.Job, nil
}

// watchSystemJob polls the job and prints each step once, as deploy's
// watchVersion does for a route. The console runs the promote off the
// request precisely so a dropped connection cannot abandon it, so this is a
// view of work already under way, not the work itself.
func (s *apiSession) watchSystemJob(ctx context.Context, id string, w io.Writer) error {
	if id == "" {
		return errors.New("carlos system update: no job to watch")
	}
	printed := 0
	deadline := time.Now().Add(15 * time.Minute)
	for {
		st, body, err := s.getJSON(ctx, "/api/cli/system/jobs/"+id)
		if err != nil {
			return fmt.Errorf("job %s: %v", id, err)
		}
		if st != http.StatusOK {
			return fmt.Errorf("job %s: %s", id, apiErrorFromBody(st, body))
		}
		var j struct {
			Steps []string `json:"steps"`
			Done  bool     `json:"done"`
			Error string   `json:"error"`
		}
		if err := json.Unmarshal(body, &j); err != nil {
			// An unreadable answer never says done, so polling on would
			// spin for the whole 15 minutes on a reply that will not change.
			return fmt.Errorf("carlos system update: job %s: could not read the console's progress report (%v); the promote may still be running", id, err)
		}
		for ; printed < len(j.Steps); printed++ {
			fmt.Fprintf(w, "  %s\n", j.Steps[printed])
		}
		if j.Done {
			if j.Error != "" {
				return fmt.Errorf("carlos system update: %s", j.Error)
			}
			return nil
		}
		if time.Now().After(deadline) {
			return errors.New("carlos system update: the console's job did not finish in 15 minutes")
		}
		time.Sleep(time.Second)
	}
}

// uploadSystemBinary parks a locally built binary on the console and hands
// back the handle a promote names. The meta part goes FIRST so the console
// can refuse a bad version or platform before buffering the bytes.
func (s *apiSession) uploadSystemBinary(ctx context.Context, path, version, platform string) (string, error) {
	st, body, err := s.c.doMultipartMethod(ctx, http.MethodPut, "/api/cli/system/upload", func(mw *multipart.Writer) error {
		meta, err := mw.CreateFormField("meta")
		if err != nil {
			return err
		}
		if err := json.NewEncoder(meta).Encode(map[string]string{"version": version, "platform": platform}); err != nil {
			return err
		}
		return writeFilePart(mw, "file", path)
	})
	if err != nil {
		return "", err
	}
	if st != http.StatusOK {
		return "", apiErrorFromBody(st, body)
	}
	var out struct {
		Upload string `json:"upload"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.Upload == "" {
		return "", errors.New("the console accepted the upload but named no handle")
	}
	return out.Upload, nil
}

// ---- carlos system status ----------------------------------------------

func runSystemStatus(args []string) {
	fs := flag.NewFlagSet("system status", flag.ExitOnError)
	consoleFlag := consoleOption(fs, "console origin (default: the only logged-in one)")
	channel := fs.String("channel", "", "only boxes on this channel")
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)
	sess := requireDeployAPISession(*consoleFlag)
	st, body, err := sess.getJSON(context.Background(), "/api/cli/system/status")
	if err != nil {
		log.Fatalf("carlos system status: %v", err)
	}
	if st != http.StatusOK {
		log.Fatalf("carlos system status: %s", apiErrorFromBody(st, body))
	}
	var resp systemStatusResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		log.Fatalf("carlos system status: unreadable response: %v", err)
	}
	printSystemStatus(stdout, resp, *channel)
}

// printSystemStatus renders the pointers, then every box against them. It is
// the whole verb minus the fetch, so the rendering is testable without a
// console.
func printSystemStatus(w io.Writer, resp systemStatusResponse, channel string) {
	c := colorFor(w)
	now := time.Now()
	for _, ch := range []string{"canary", "stable"} {
		if channel != "" && ch != channel {
			continue
		}
		p := resp.Pointers[ch]
		switch {
		case p == nil:
			fmt.Fprintf(w, "%-7s (no pointer)\n", ch)
		case p.Error != "":
			// Never "(no pointer)": the console found one and could not
			// verify it, which is the opposite of never promoted.
			fmt.Fprintf(w, "%-7s %s\n", ch, c.bad("(pointer does not verify: "+p.Error+")"))
		default:
			// Built from what is actually there: a console that omits a
			// field must not make this print year 1 or a bare "spread".
			parts := []string{fmt.Sprintf("%-7s %s", ch, p.Version)}
			if !p.PromotedAt.IsZero() {
				parts = append(parts, "promoted "+p.PromotedAt.Format(time.RFC3339))
			}
			if p.Spread != "" {
				parts = append(parts, "spread "+p.Spread)
			}
			if p.Source != "" {
				parts = append(parts, p.Source)
			}
			fmt.Fprintln(w, strings.Join(parts, "  "))
			printSystemHolds(w, p.Holds)
		}
	}
	// What a new box would boot (issue #316): quiet unless it is not stable's
	// build, and only where stable is shown.
	if b := resp.Bootstrap; b != nil && (channel == "" || channel == "stable") {
		switch b.State {
		case "behind":
			fmt.Fprintln(w, c.warn(fmt.Sprintf("bootstrap/carlos is not stable's build (%s), so a new box would boot a different one. Copy %s over it.", b.Version, b.Key)))
		case "unreadable":
			fmt.Fprintln(w, c.warn("bootstrap/carlos could not be read, so this can't say what a new box would boot: "+b.Error))
		}
	}
	fmt.Fprintln(w)
	if resp.Partial {
		fmt.Fprintln(w, c.warn("fleet boxes could not all be read; rows may be missing"))
	}
	for _, b := range resp.Boxes {
		if channel != "" && b.Channel != channel {
			continue
		}
		state := ""
		switch {
		case b.Stale:
			state = c.bad("UNREACHABLE")
		case b.Platform == "":
			state = c.warn("pre-upgrade (no platform reported; counts as stable)")
		case b.Target == "":
			state = "no target"
		case b.Release == b.Target:
			state = c.ok("current")
		default:
			state = c.warn("behind → " + b.Target)
		}
		if h := systemBoxHold(resp.Pointers, b); h != nil && !h.Expired {
			if h.Honoured {
				state += "  " + c.warn("held")
			} else {
				state += "  " + c.bad("hold not honoured by this box's version")
			}
		}
		fmt.Fprintf(w, "%-20s %-12s %-7s %-10s %s", b.Label, orDash(b.Platform), orDash(b.Channel), orDash(b.Release), state)
		switch {
		case b.System == nil || b.System.Outcome == "applied" || b.System.Outcome == "noted":
		case b.System.Outcome == "held":
			// Root deferred the update for a hold: not a failed apply.
			fmt.Fprintf(w, "  %s %s: %s", c.warn("held"), b.System.Version, b.System.Reason)
		default:
			fmt.Fprintf(w, "  %s %s: %s", c.bad(b.System.Outcome), b.System.Version, b.System.Reason)
		}
		fmt.Fprintln(w)
		for _, line := range consoleFleetLines(c, b.ConsoleFleet, now) {
			fmt.Fprintln(w, line)
		}
	}
}

// consoleFleetLines is a box's console fleet block under its line (hub
// console spec §8; UX pass in docs/superpowers/notes/copy/
// hub-console-socket.md): the last box call's result first, then its
// source and age, and a second line only when the socket is not ready.
func consoleFleetLines(c colors, f *status.ConsoleFleet, now time.Time) []string {
	if f == nil {
		return nil
	}
	var lines []string
	if f.Source == "" {
		lines = append(lines, "  console  no call yet")
	} else {
		result := c.ok(f.Result)
		if f.Result != "ok" {
			result = c.bad(f.Result)
		}
		lines = append(lines, fmt.Sprintf("  console  %s · %s · %s", result, strings.ReplaceAll(f.Source, "-", " "), agoText(now, f.At)))
	}
	if !f.SocketReady {
		lines = append(lines, "  "+c.warn("socket not ready")+": "+f.SocketReason)
	}
	return lines
}

// ---- carlos system rollback --------------------------------------------

func runSystemRollback(args []string) {
	fs := flag.NewFlagSet("system rollback", flag.ExitOnError)
	consoleFlag := consoleOption(fs, "console origin (default: the only logged-in one)")
	channel := fs.String("channel", "", "canary or stable (required)")
	yes := fs.Bool("yes", false, "do not ask")
	allowBelowRootfsFloor := fs.Bool(release.RootfsFloorOverrideFlag, false, release.RootfsFloorOverrideUsage)
	allowBelowRegionalFloor := fs.Bool(release.RegionalFloorOverrideFlag, false, release.RegionalFloorOverrideUsage)
	allowBelowFleetForwardFloor := fs.Bool(release.FleetForwardFloorOverrideFlag, false, release.FleetForwardFloorOverrideUsage)
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)
	if *channel == "" {
		log.Fatal("--channel is required")
	}
	sess := requireDeployAPISession(*consoleFlag)
	if !*yes {
		if !interactiveTerminal() {
			log.Fatal("no terminal to confirm on; pass --yes")
		}
		if !promptYes(stdout, fmt.Sprintf("point %s back at the release before this one? every box on it rolls back [y/N] ", *channel)) {
			return
		}
	}
	in := map[string]any{"channel": *channel}
	if *allowBelowRootfsFloor {
		in["allow_below_rootfs_floor"] = true
	}
	if *allowBelowRegionalFloor {
		in["allow_below_regional_floor"] = true
	}
	if *allowBelowFleetForwardFloor {
		in["allow_below_fleet_forward_floor"] = true
	}
	st, body, err := sess.postJSON(context.Background(), "/api/cli/system/rollback", in)
	if err != nil {
		log.Fatalf("carlos system rollback: %v", err)
	}
	if st != http.StatusOK {
		log.Fatalf("carlos system rollback: %s", apiErrorFromBody(st, body))
	}
	printSystemRolledBack(stdout, *channel, body)
}

// printSystemRolledBack reports a rollback the console has already done
// (it answered 200). An answer that cannot be read or names no version
// still means the rollback happened, so this never fails the command: a
// non-zero exit would invite a second rollback, one release further back.
// It says the version is unknown and where to read it instead.
func printSystemRolledBack(w io.Writer, channel string, body []byte) {
	var out struct {
		Version string `json:"version"`
	}
	if err := json.Unmarshal(body, &out); err != nil || out.Version == "" {
		fmt.Fprintf(w, "%s %s; the console did not say which release it is on now. check with: carlos system status --channel %s\n",
			colorFor(w).ok("rolled back"), channel, channel)
		return
	}
	fmt.Fprintf(w, "%s %s → %s\n", colorFor(w).ok("rolled back"), channel, out.Version)
}

// systemPDFCommand is `carlos system pdf status`. Bare is the usage and
// exit 2, a help word the usage and exit 0, any other word the usage and
// exit 2, as runSystemPDFVerb's switch did.
func systemPDFCommand() *clireg.Node {
	return &clireg.Node{
		Name:     "pdf",
		Audience: clireg.Operator,
		Children: []*clireg.Node{raw("status", clireg.Operator, runSystemPDFStatus)},
		Fallback: func(args, _ []string) {
			if len(args) == 0 {
				systemUsage()
				os.Exit(2)
			}
			switch args[0] {
			case "help", "-h", "--help":
				systemUsage()
				return
			default:
				systemUsage()
				os.Exit(2)
			}
		},
	}
}

func runSystemPDFStatus(args []string) {
	fs := flag.NewFlagSet("system pdf status", flag.ExitOnError)
	consoleFlag := consoleOption(fs, "console to act through (default: the only logged-in one)")
	asJSON := fs.Bool("json", false, systemPDFCopy["flag_json"])
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)
	if fs.NArg() != 0 {
		fs.Usage()
		os.Exit(2)
	}
	sess := requireStoreAPISession(*consoleFlag)
	st, body, err := sess.systemPDFStatusBody(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	if *asJSON {
		stdout.Write(body)
		fmt.Fprintln(stdout)
		return
	}
	printSystemPDF(stdout, st)
}

func printSystemPDF(w io.Writer, st systemPDFStatus) {
	clean := func(s string) string {
		return strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return -1
			}
			return r
		}, s)
	}
	if !st.Configured {
		fmt.Fprintln(w, "engine: not configured")
	} else {
		fmt.Fprintf(w, "engine: configured at %s\n", st.Addr)
		if st.Healthy {
			fmt.Fprintf(w, "health: ok (Gotenberg %s)\n", clean(st.Version))
		} else {
			fmt.Fprintf(w, "health: not answering (%s)\n", clean(st.Error))
		}
	}
	if l := st.Limits; l.AppInflight > 0 {
		if l.AccountInflight > 0 {
			fmt.Fprintf(w, "limits: %d running per app, %d per account, %d across the deployment; %d a minute per account, burst %d\n", l.AppInflight, l.AccountInflight, l.TotalInflight, l.PerMinute, l.Burst)
		} else {
			fmt.Fprintf(w, "limits: %d running per app, no account cap, %d across the deployment; %d a minute per account, burst %d\n", l.AppInflight, l.TotalInflight, l.PerMinute, l.Burst)
		}
		fmt.Fprintf(w, "running now: %d\n", st.Running)
	}
	fmt.Fprintf(w, "last 24 hours: %d rendered, %d refused, %d failed\n", st.Rendered24h, st.Refused24h, st.Failed24h)
	// #1870: why those were refused, and by whom. Consoles before it send
	// neither list, and print nothing here.
	if len(st.RefusedByReason) > 0 {
		fmt.Fprintln(w, systemPDFCopy["by_reason"])
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		for _, c := range st.RefusedByReason {
			fmt.Fprintf(tw, "  %s\t%d\n", clean(systemPDFReasonLabel(c.Reason)), c.Count)
		}
		tw.Flush()
	}
	if len(st.RefusedByApp) > 0 {
		fmt.Fprintln(w, systemPDFCopy["by_app"])
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
		for _, c := range st.RefusedByApp {
			fmt.Fprintf(tw, "  %s/%s\t%s\t%s\t%s\t%d\n", clean(c.Account), clean(c.App), clean(c.Credential),
				clean(systemPDFReasonLabel(c.Reason)), clean(c.Route), c.Count)
		}
		tw.Flush()
	}
}

// ---- carlos system antivirus -------------------------------------------

// systemAntivirusCommand is `carlos system antivirus <verb>`: one child per
// sub-verb, each passing its word to runSystemAntivirus, which takes it.
// Every other word, help words included, is an unknown verb.
func systemAntivirusCommand() *clireg.Node {
	verb := func(name string) *clireg.Node {
		return raw(name, clireg.Operator, func(args []string) { runSystemAntivirus(args, name) })
	}
	return &clireg.Node{
		Name:     "antivirus",
		Audience: clireg.Operator,
		Children: []*clireg.Node{verb("status"), verb("enable"), verb("disable"), verb("rotate-webhook-key")},
		Fallback: func(args, _ []string) {
			if len(args) == 0 {
				fmt.Fprint(os.Stderr, "system antivirus: no verb given\n\n")
				systemUsage()
				os.Exit(2)
			}
			fmt.Fprintf(os.Stderr, "system antivirus: unknown verb %q\n\n", args[0])
			systemUsage()
			os.Exit(2)
		},
	}
}

func runSystemAntivirus(args []string, verb string) {
	fs := flag.NewFlagSet("system antivirus "+verb, flag.ExitOnError)
	consoleFlag := consoleOption(fs, "console to act through (default: the only logged-in one)")
	fs.Usage = flagUsage(fs, "")
	fs.Parse(args)

	sess := requireStoreAPISession(*consoleFlag)
	printUsing(stdout, sess)

	ctx := context.Background()
	var res apiSystemAntivirusReply
	var err error
	switch verb {
	case "status":
		res, err = sess.systemAntivirusStatus(ctx)
	case "enable":
		res, err = sess.systemAntivirusSet(ctx, true)
	case "disable":
		res, err = sess.systemAntivirusSet(ctx, false)
	case "rotate-webhook-key":
		warnf(stdout, "this rotation restarts every scanning-enabled app whose callback secret changes")
		for {
			rotated, rotateErr := sess.systemWebhookRotate(ctx)
			if rotateErr != nil {
				log.Fatalf("system antivirus %s: %v", verb, rotateErr)
			}
			fmt.Fprintf(stdout, "rotated callback secrets for %d apps; %d remain\n", rotated.Rotated, rotated.Remaining)
			if rotated.Remaining == 0 {
				break
			}
			if rotated.Rotated == 0 {
				time.Sleep(2 * time.Second)
			}
		}
		return
	}
	if err != nil {
		log.Fatalf("system antivirus %s: %v", verb, err)
	}
	printSystemAntivirus(stdout, res)
}

// printSystemAntivirus reports wiring and policy as the two separate facts
// they are. An operator debugging "why is nothing scanning" needs to know
// which half is missing, and a single "healthy" line would send half of them
// to the wrong place.
func printSystemAntivirus(w io.Writer, res apiSystemAntivirusReply) {
	c := colorFor(w)
	fmt.Fprintf(w, "%s\n", c.head("object scanning, deployment-wide"))
	fmt.Fprintf(w, "Apps with queued scans: %d\n", res.QueueAppsWithWork)

	if !res.Wired {
		warnf(w, "no engine is wired on this deployment — an operator sets CARLOS_CLAMD_ADDR")
	} else if res.EngineError != "" {
		warnf(w, "the engine is wired but not answering: %s", res.EngineError)
	} else {
		fmt.Fprintf(w, "  engine: %s\n", res.EngineWired)
		if res.Signature != "" {
			fmt.Fprintf(w, "  engine database now: %s\n", res.Signature)
			if age, ok := signatureAge(res.Signature, time.Now()); ok {
				max := time.Duration(res.MaxSignatureAgeSeconds) * time.Second
				if max > 0 && age > max {
					warnf(w, "those definitions are %d days old — update the engine's database",
						int(age.Hours()/24))
				}
			}
		}
	}

	if res.RecordError != "" {
		warnf(w, "the scanning record could not be read: %s", res.RecordError)
		return
	}

	if !res.Enabled {
		mutedf(w, "  scanning is OFF for this deployment — carlos system antivirus enable")
		if res.By != "" {
			mutedf(w, "  turned off by %s at %s", res.By, res.At)
		}
		return
	}
	fmt.Fprintf(w, "  scanning is ON, enabled by %s at %s\n", res.By, res.At)
	mutedf(w, "  this alone scans nothing: a member requests scanning for their app,")
	mutedf(w, "  and an operator grants it per store (carlos store scan grant)")
}

// ---- carlos system layout ----------------------------------------------

// systemLayoutCommand is `carlos system layout migrate|revert|status`
// (isolated-exec design §8.2). migrate and revert record an intent through
// the console's layout door and return at once: the boxes in scope
// converge on their next serial move, and `carlos status --layout` is the
// view of that. --force maps to the intent's Force field: an awake
// instance is stopped for its move now instead of waiting out its grace.
func systemLayoutCommand() *clireg.Node {
	verb := func(name string) *clireg.Node {
		return raw(name, clireg.Operator, func(args []string) { runSystemLayout(name, args) })
	}
	return &clireg.Node{
		Name:     "layout",
		Audience: clireg.Operator,
		Children: []*clireg.Node{verb("status"), verb("migrate"), verb("revert")},
		Fallback: func(args, _ []string) {
			if len(args) == 0 {
				fmt.Fprint(os.Stderr, systemLayoutUsage)
				os.Exit(2)
			}
			switch sub := args[0]; sub {
			case "help", "-h", "--help":
				fmt.Fprint(os.Stderr, systemLayoutUsage)
				return
			default:
				fmt.Fprintf(os.Stderr, "system layout: unknown verb %q\n\n%s", sub, systemLayoutUsage)
				os.Exit(2)
			}
		},
	}
}

// runSystemLayout runs one of status, migrate and revert (sub), with the
// arguments after it.
func runSystemLayout(sub string, rest []string) {
	fs := flag.NewFlagSet("system layout "+sub, flag.ExitOnError)
	consoleFlag := consoleOption(fs, "console origin (default: the only logged-in one)")
	box := fs.String("box", "", "one box's label; the default is every box")
	force := fs.Bool("force", false, "stop awake instances for the move now instead of waiting for them to sleep (migrate and revert)")
	yes := fs.Bool("yes", false, "do not ask")
	fs.Usage = flagUsage(fs, systemLayoutUsage)
	fs.Parse(rest)
	sess := requireDeployAPISession(*consoleFlag)
	ctx := context.Background()

	if sub == "status" {
		st, body, err := sess.getJSON(ctx, "/api/cli/system/layout")
		if err != nil {
			log.Fatalf("carlos system layout status: %v", err)
		}
		if st != http.StatusOK {
			log.Fatalf("carlos system layout status: %s", systemLayoutDoorError(st, body))
		}
		var out systemLayoutResponse
		if err := json.Unmarshal(body, &out); err != nil {
			log.Fatalf("carlos system layout status: unreadable response: %v", err)
		}
		printSystemLayoutStatus(stdout, out)
		return
	}

	mode, what := "nested", "move every instance on %s into its own directory and namespace"
	if sub == "revert" {
		mode, what = "flat", "move every isolated instance on %s back to the shared directory"
	}
	scope := "every box"
	if *box != "" {
		scope = "box " + *box
	}
	if !*yes {
		if !interactiveTerminal() {
			log.Fatal("no terminal to confirm on; pass --yes")
		}
		how := "each one is stopped and moved while it is asleep, or after an hour awake"
		if *force {
			how = "awake instances are stopped for the move at once"
		}
		if !promptYes(stdout, fmt.Sprintf(what+"? %s [y/N] ", scope, how)) {
			return
		}
	}
	st, body, err := sess.postJSON(ctx, "/api/cli/system/layout", map[string]any{"mode": mode, "box": *box, "force": *force})
	if err != nil {
		log.Fatalf("carlos system layout %s: %v", sub, err)
	}
	if st != http.StatusOK {
		log.Fatalf("carlos system layout %s: %s", sub, systemLayoutDoorError(st, body))
	}
	fmt.Fprintf(stdout, "%s layout %s for %s; boxes converge on their next serial move. Watch with: carlos status --layout\n",
		colorFor(stdout).ok("recorded"), mode, scope)
}

// systemLayoutResponse is the layout door's answer (console
// apiSystemLayoutResponse). Mode "none" means nothing was ever recorded.
type systemLayoutResponse struct {
	Mode        string `json:"mode"`
	Box         string `json:"box"`
	ID          string `json:"id"`
	RequestedAt string `json:"requested_at"`
	Force       bool   `json:"force"`
}

// systemLayoutDoorError is apiErrorFromBody with the one answer this door
// adds: a bare 404 from a console that predates the door, which the
// generic membership message would misdescribe.
func systemLayoutDoorError(st int, body []byte) error {
	if st == http.StatusNotFound {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(body, &e) != nil || e.Error == "" {
			return errors.New("not found. this needs an owner of the ops account or an address on CARLOS_SYSTEM_OPERATORS, " +
				"or this console predates `carlos system layout` (deploy a console built from current main)")
		}
	}
	return apiErrorFromBody(st, body)
}

// printSystemLayoutStatus renders the recorded intent. It is the fleet's
// INTENT, not what the boxes have done: that is `carlos status --layout`,
// which the line points at.
func printSystemLayoutStatus(w io.Writer, out systemLayoutResponse) {
	if out.Mode == "none" {
		fmt.Fprintln(w, "no layout intent recorded; boxes use the nested layout by default once their isolation is ready (CARLOS_LAYOUT_DEFAULT=flat in a box's host.env opts it out)")
		fmt.Fprintln(w, "to choose the layout yourself, record one: carlos system layout migrate [--box <label>] or carlos system layout revert")
		fmt.Fprintln(w, "which boxes are nested, and which by default: carlos status --layout")
		return
	}
	scope := "every box"
	if out.Box != "" {
		scope = "box " + out.Box
	}
	force := ""
	if out.Force {
		force = ", force"
	}
	fmt.Fprintf(w, "intent: %s for %s (recorded %s%s)\n", out.Mode, scope, out.RequestedAt, force)
	fmt.Fprintln(w, "what each box has done: carlos status --layout")
}

const systemLayoutUsage = `usage: carlos system layout migrate [--box <label>] [--force] [--yes]
       carlos system layout revert  [--box <label>] [--force] [--yes]
       carlos system layout status

migrate records the intent "nested": every instance the activator manages on
the boxes in scope is stopped while asleep, moved into its own directory, and
from its next wake runs in its own mount and pid namespace, where it can read
its own files and nothing else. revert records "flat" and moves them back; run
it, and wait for carlos status --layout to show every instance flat, before
rolling the platform back to a release from before the layout. status prints
the recorded intent.

With no intent recorded, a box whose isolation is ready uses the nested
layout by default (CARLOS_LAYOUT_DEFAULT in its host.env; flat opts out).
revert is the fleet-wide opt-out; migrate --box is how to move one box at a
time instead.

--box scopes the request to one box, so a fleet moves one box at a time.
--force stops an awake instance for its move at once instead of giving it an
hour to go to sleep first. Ops account owners and CARLOS_SYSTEM_OPERATORS.
`
