// Package host is the box side of the platform: `carlos bootstrap` provisions
// a fresh machine (units, dirs, service user), `carlos agent` runs the
// single-box role (edge + activator + release adoption in one process), and
// `carlos adopt` is one immediate adoption pass for the timer unit.
//
// Bootstrap ported from Eleven's bootstrap.go (elevenmessenger/messenger:
// bootstrap.go), radically slimmed: carlos has one long-running unit (the
// edge/agent) plus timers — no sibling-service zoo, no collectors, no SSH
// hardening verbs (those stay app-level concerns).
package host

import (
	"context"
	"github.com/carlosframework/platform/internal/caps"
	"github.com/carlosframework/platform/internal/cliflag"
	"github.com/carlosframework/platform/internal/demo"
	"github.com/carlosframework/platform/internal/hostenv"
	"github.com/carlosframework/platform/internal/systemd"

	"embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// The systemd units ship inside the binary (source of truth:
// internal/host/units), so `carlos bootstrap` can provision a fresh box with
// no separate files to copy. Ported from Eleven's deploy/systemd (renamed,
// same hardening) and titogo's deploy/systemd (litestream + restore-verify).
//
//go:embed units/*.service units/*.timer units/*.socket units/*.path units/*.slice units/*.mount
var unitsFS embed.FS

// serviceUser is the unprivileged account the edge unit runs as; bootstrap
// creates it and hands it the data + runtime dirs. The edge keeps
// CAP_NET_BIND_SERVICE to still bind :80/:443.
const serviceUser = "carlos"

// socketsGroup is the blessed cross-user consumers group for exec-backed
// instance sockets (issue #103): a host app's own process (titogo's router
// was the finding) enrolled here may dial every instance socket on the box.
// A DEDICATED group, never serviceUser's own: group `carlos` is also the
// group on /data (0750), so enrolling a consumer there would grant
// group-read of every instance database and env file — every
// CARLOS_ADMIN_TOKEN on the box — when the grant's whole meaning is "may
// dial sockets".
const socketsGroup = "carlos-sockets"

// mailerUser is the box-local mailer's static user (platform mail
// submission design, decision 2): its own uid, so the mailer's key is
// readable by it and by nothing that runs as carlos.
const mailerUser = "carlos-mailer"

// pusherUser is the box-local pusher's static user (platform push
// submission design, decision 2): its own uid, neither carlos nor
// carlos-mailer, so the APNs key and grant file are readable by it alone.
const pusherUser = "carlos-pusher"

// inferenceUser is the inference gateway's static user (platform inference
// design §5.1): its own uid, so the vendor key and the balances database
// are readable and writable by it and by nothing that runs as carlos. Both
// its units run as it.
const inferenceUser = "carlos-inference"

// tmpfilesConf keeps /run/carlos across reboots (/run is tmpfs). Owned by the
// service user so the non-root units can bind their sockets there; group is
// the consumers group with SETGID so every socket an exec child binds inside
// inherits it — that inheritance is what lets the activator's post-health
// 0660 normalization (backend_exec.go) grant exactly the enrolled consumers
// and nobody else, with no app aware the group exists. The apps subdir holds
// the carlos-app@ tenant sockets: root systemd binds them (SocketUser=carlos,
// 0600), tenants never need path access (the fd is passed in) — it stays
// carlos:carlos, so consumer enrollment deliberately does not reach unit
// tenants. other=0 on both dirs keeps every unenrolled uid out.
const tmpfilesConf = "d /data/.parked 2770 " + serviceUser + " " + serviceUser + " -\n" +
	"d /run/carlos 2750 " + serviceUser + " " + socketsGroup + " -\n" +
	"d /run/carlos/apps 0750 " + serviceUser + " " + serviceUser + " -\n" +
	"d /run/carlos/hostguard 2770 " + serviceUser + " " + serviceUser + " -\n" +
	"d /data/hostguard 2770 " + serviceUser + " " + serviceUser + " -\n" +
	// The isolated-exec trees (design §3.1, §3.2). Each protected view is
	// a nosymfollow bind of the dotted raw directory beside it (the mount
	// units); tmpfiles creates both every boot because /run is tmpfs and
	// because the mounts are ordered after it. The socket trees keep the
	// consumers group and setgid, exactly like /run/carlos above, so an
	// enrolled router can still dial a migrated instance (issue #103).
	"d /data/.instances 0700 " + serviceUser + " " + serviceUser + " -\n" +
	// /data/instances is a nosymfollow bind mount OF /data/.instances, so
	// once the mount is active the two paths name ONE inode: a mode that
	// differed between the two lines would flip back and forth on every
	// tmpfiles run, since each write lands on the same inode the other
	// line just set. Both are 0700 so re-runs converge instead of racing.
	"d /data/instances 0700 " + serviceUser + " " + serviceUser + " -\n" +
	"d /data/layout 0700 " + serviceUser + " " + serviceUser + " -\n" +
	// The relay's one writable state dir (carlos-relay.service's
	// ReadWritePaths). It is in bootstrap's dirs list too, but that list
	// only ever runs against a FRESH box or a staging root — a self-update
	// apply creates no directories, it re-runs tmpfiles. Without this line
	// a box bootstrapped before the relay existed gets the unit, the
	// binary and the master file and still fails to start with "Failed to
	// set up mount namespacing: /data/relay: No such file or directory"
	// (discussion #118, hit on the Ireland box 2026-09-07).
	"d /data/relay 0750 " + serviceUser + " " + serviceUser + " -\n" +
	"d /run/carlos/.instances 2750 " + serviceUser + " " + socketsGroup + " -\n" +
	"d /run/carlos/instances 2750 " + serviceUser + " " + socketsGroup + " -\n" +
	// The readiness probe's own instance directory (design §8.5): a name
	// no host can have, created every boot so the probe unit's bind
	// sources exist before it starts.
	"d /data/.instances/_probe 0700 " + serviceUser + " " + serviceUser + " -\n" +
	"d /run/carlos/.instances/_probe 2750 " + serviceUser + " " + socketsGroup + " -\n" +
	"d /run/carlos/.logs 0700 " + serviceUser + " " + serviceUser + " -\n" +
	"d /run/carlos/logs 0700 " + serviceUser + " " + serviceUser + " -\n" +
	// The root instance-control channel's directory (design §5.2): root's,
	// so no carlos process can create, rename or replace anything in it;
	// group carlos with search so the agent can connect.
	"d /run/carlos-control 0750 root " + serviceUser + " -\n" +
	// The box-local mailer's socket directory and key directory (platform
	// mail submission design §5). Both root's, beside /run/carlos and
	// /etc/carlos rather than under them, and both in every instance
	// template's InaccessiblePaths. The socket directory is group carlos
	// with search so the agent can dial; the key directory is group
	// carlos-mailer, which uid carlos cannot traverse, so the key the
	// operator writes into it is the mailer's alone.
	"d /run/carlos-mailer 0750 root " + serviceUser + " -\n" +
	"d /etc/carlos-mailer 0750 root " + mailerUser + " -\n" +
	// The box-local pusher's socket directory and key directory (platform
	// push submission design §5), the mailer's shape exactly: both root's,
	// both in every instance template's InaccessiblePaths. The key
	// directory is group carlos-pusher, so the APNs key and the grant file
	// the operator writes into it are the pusher's alone.
	"d /run/carlos-pusher 0750 root " + serviceUser + " -\n" +
	"d /etc/carlos-pusher 0750 root " + pusherUser + " -\n" +
	// The image helper's socket directory (edge image resize plan 2), the
	// mailer's shape: root's, group carlos with search so the agent can
	// dial, and in every instance template's InaccessiblePaths. Without
	// it, systemd would make it root:root 0750 on the socket's first start
	// (the socket's DirectoryMode), which the agent cannot search, so the
	// box would not arm.
	"d /run/carlos-image 0750 root " + serviceUser + " -\n" +
	// The inference gateway's key directory and database directory
	// (platform inference design §5.1). The key directory is root's and
	// group carlos-inference, which uid carlos cannot traverse, so the
	// vendor key the operator writes into it (0640
	// root:carlos-inference) is the gateway's alone. The database
	// directory is the gateway's own, 0700, and not under /data, which
	// bootstrap hands to carlos: a process that can write balances can
	// spend the vendor key without reading it. `d` re-asserts both modes
	// and owners on every boot and every apply.
	"d /etc/carlos-inference 0750 root " + inferenceUser + " -\n" +
	"d /var/lib/carlos-inference 0700 " + inferenceUser + " " + inferenceUser + " -\n" +
	// The certificate folders of routes granted tls-cert (caps.TLSRoot):
	// root's, so uid carlos can write inside the folder root made for a
	// host and never add, replace or link one. Group carlos with search, so
	// the agent reaches them and no carlos-app@ tenant can walk to a
	// sibling's. Under /etc/carlos because every template that runs a
	// tenant as uid carlos already hides that tree.
	"d " + caps.TLSRoot + " 0750 root " + serviceUser + " -\n" +
	// The readiness probe's fixture (design §8.5, codex R11-1): a file
	// root:carlos 0640 that an isolated instance must NOT be able to read.
	// Written here, not by the control service, whose ProtectSystem=strict
	// makes /etc read-only to it.
	"f /etc/carlos/probe-secret 0640 root " + serviceUser + " - probe\n" +
	// And one in the host's /dev/shm, which an isolated instance must NOT
	// see: its own /dev/shm is a private tmpfs (#126). Without a file
	// here, an empty listing inside the probe would prove nothing.
	"f /dev/shm/carlos-probe 0644 root root - probe\n" +
	// Rootfs images are read through the page cache (discussion #1965).
	// systemd sets RootImage='s loop device up with direct I/O unless PID
	// 1's own environment says otherwise, and every start gets a new loop
	// device, so each one read its image from the disk again: a Rails boot
	// in carlos run took 62 s on a gp3 volume, and 21 s with this. The
	// executor that makes the loop device inherits PID 1's environment; a
	// unit's Environment= does not reach it. A daemon-reload applies the
	// file, and it changes only the mounts made after that.
	//
	// A tmpfiles line and not a file of its own in the staged etc/ tree,
	// because the build already on the box runs an apply: it runs the new
	// build's tmpfiles.d/carlos.conf just before its daemon-reload, and
	// would not copy a file it has no name for until the update after.
	"d /etc/systemd/system.conf.d 0755 root root -\n" +
	`f+ /etc/systemd/system.conf.d/50-carlos-loop.conf 0644 root root - ` +
	`# Written by carlos (tmpfiles.d/carlos.conf). Do not edit by hand.` +
	`\n[Manager]\nManagerEnvironment=SYSTEMD_LOOP_DIRECT_IO=0\n` + "\n"

// sysusersConf is etc/sysusers.d/carlos.conf. The mailer's and the
// pusher's users come first: tmpfiles' /etc/carlos-mailer and
// /etc/carlos-pusher lines name their groups, and a tmpfiles line whose
// group does not resolve is dropped, so a box whose confs arrive by a
// staged-tree refresh (no live useradd) gets the users from here, before
// systemd-tmpfiles-setup runs. The inference gateway's user follows for
// the same reason: tmpfiles' /etc/carlos-inference and
// /var/lib/carlos-inference lines name it.
const sysusersConf = "u " + mailerUser + " - \"CARLOS mailer\" - /usr/sbin/nologin\n" +
	"u " + pusherUser + " - \"CARLOS pusher\" - /usr/sbin/nologin\n" +
	"u " + inferenceUser + " - \"CARLOS inference gateway\" - /usr/sbin/nologin\n" +
	"g " + socketsGroup + " -\n"

// journaldConfName is the journald drop-in every box gets (discussion #111).
//
// The name matches the one placed by hand on the flagship during the
// 2026-09-06 relief, and must keep matching it: drop-ins are read in name
// order and the LAST assignment wins, so a differently-named file would sit
// beside the hand-placed one and whichever sorted later would decide the cap.
// Same name means this file supersedes it on every box that has it, and the
// hand-placed copy can be deleted or left alone with the same result.
const journaldConfName = "50-cap.conf"

// journaldConf caps the journal. Uncapped, journald's default is 10% of the
// filesystem — 2 GB of a 20 GB root, of which the flagship had spent 1.2 GB
// by the time it filled. A cap is not a fix for a chatty box, it is the
// difference between a chatty box losing old log lines and a chatty box
// losing the ability to accept a push.
//
// Both halves are set explicitly. SystemMaxUse governs /var/log/journal, the
// persistent journal, which is the one that filled; RuntimeMaxUse governs
// /run/log/journal, which is tmpfs — so its default 10% is 10% of RAM, and on
// a small box a journal storm there is memory pressure rather than disk. One
// drop-in that leaves the volatile half at the default would have to be
// reasoned about again the first time that matters.
const journaldConf = "# Written by carlos bootstrap (discussion #111). Do not edit by hand:\n" +
	"# the next bootstrap or self-update apply rewrites this file.\n" +
	"[Journal]\n" +
	"SystemMaxUse=256M\n" +
	"RuntimeMaxUse=64M\n"

// enabledUnits are what a live bootstrap turns on: the always-on front door,
// the hourly adoption timer, and the path units that let the sandboxed
// agent ask a root pass for the halves it cannot do itself: carlos-adopt.path
// (config fast convergence, issue #44), carlos-stage.path (release staging
// — the agent sees a promotion in seconds but cannot write /opt),
// carlos-restart.path (a member's `carlos restart`, issue #113 — the agent
// bounces its own exec children but cannot cycle a unit) and
// carlos-system-update.path (the platform self-update relay, spec §4 — the
// agent can fetch and verify a candidate but cannot write /opt or /etc).
// carlos-system-recover.service is enabled (not armed by a path — it also
// runs Before=carlos-edge.service on every boot, and on the update oneshot's
// own OnFailure=) so recovery from an interrupted self-update never depends
// on a marker file surviving a crash. The litestream + restore-verify units install
// everywhere but stay inert until an operator stages /data/litestream.env and
// generates /etc/litestream.yml (`carlos ops litestream`) — a box with no
// replication bucket is unaffected. carlos-hibernate-verify.timer, the
// nightly restore drill of the activator-owned replicas, is armed
// everywhere (member backups slice 2a, D4): a box with nothing to drill
// runs and exits 0, publishing at most an empty record in place of an old
// one. carlos-relay.service (relay spec §3) is
// enabled AND started fleet-wide, unlike the edge: its
// ConditionPathExists=/etc/carlos/relay-masters makes the start a no-op on
// every box the operator has not armed with a region master. The inference
// gateway and its replicator (platform inference design §5.1) are the same
// shape: enabled and started everywhere, a no-op on every box without
// /etc/carlos-inference/vendor-key.
//
// relayUnitName and the inference unit names are spelled once because two
// places must agree on them: this list and the systemctl plan's start set.
const (
	relayUnitName               = "carlos-relay.service"
	inferenceUnitName           = "carlos-inference.service"
	inferenceReplicatorUnitName = "carlos-inference-litestream.service"
)

// conditionArmed are the services armedUnits starts by name. Each carries a
// ConditionPathExists, so on a box the operator has not armed the start is
// a skipped condition, not a failure and not a running process
// (TestArmedServicesCarryACondition). Every other service stays
// start-by-hand.
var conditionArmed = []string{relayUnitName, inferenceUnitName, inferenceReplicatorUnitName}

var enabledUnits = []string{"carlos-edge.service", relayUnitName, "carlos-adopt.timer", "carlos-adopt.path", "carlos-stage.path", "carlos-restart.path",
	"carlos-system-update.path", "carlos-system-recover.service",
	// The box-local mailer's arming path (platform mail submission design
	// §5): armed like every .path, it starts carlos-mailer.socket only once
	// an operator has written the key. The socket and the service are
	// installed and never enabled on their own.
	"carlos-mailer-arm.path",
	// The box-local pusher's arming path (platform push submission design
	// §5), the mailer's shape: it starts carlos-pusher.socket only once an
	// operator has written the grant file.
	"carlos-pusher-arm.path",
	// The isolated-exec mounts (design §3.2): the edge Requires= them.
	"data-instances.mount", "run-carlos-instances.mount", "run-carlos-logs.mount",
	// The root instance-control channel (design §5.2); socket-activated, so
	// only the socket is enabled and started.
	"carlos-instance-control.socket",
	// The ingress drain (W6 spec §5.2). Enabled, never started here: its
	// BindsTo= would start the edge with it. The edge starts it (Upholds=).
	ingressDrainUnit,
	// The nightly restore drill (member backups slice 2a, D4). The timer,
	// not the oneshot: armedUnits starts it, and it starts the service.
	"carlos-hibernate-verify.timer",
	// The inference gateway and its replicator (platform inference design
	// §5.1), started by name (conditionArmed).
	inferenceUnitName, inferenceReplicatorUnitName}

// ingressDrainUnit runs the ingress drain in its stop, before every tenant
// unit's stop and the edge's (W6 spec §5.2).
const ingressDrainUnit = "carlos-edge-drain.service"

// inertUnits are installed everywhere and deliberately never armed by
// bootstrap or by a self-update apply: restore-verify until an operator
// stages litestream.
var inertUnits = []string{"carlos-restore-verify.timer"}

// bootstrapPlan is what `bootstrap -root <dir> -plan-json` prints: the
// arming list of THIS binary, so a self-update apply arms what the new
// binary's bootstrap would arm and never a list an older binary remembers.
//
// Armed is the other half of that promise, and it was missing until
// discussion #118. Enabled alone says which units to `enable`; WHICH of them
// also get a `start` was decided by the applier's own systemctlPlan — code
// from the OLD binary, which cannot know about a unit the new build just
// introduced. That is how the relay landed on the Ireland box enabled but
// never started on 2026-09-07: the applying build predated
// carlos-relay.service, so its systemctlPlan had no reason to start it.
// Carrying the list the TARGET build would start closes that gap for every
// future unit, not just the relay.
//
// Additive on purpose: a plan.json written by a build older than this field
// (a rollback stages carlos.prev's plan) carries no "armed" key, and arm()
// then decides locally exactly as it always did. The key is NOT omitempty:
// nil ("this build is too old to say") and empty ("start nothing") are
// different answers, and omitempty would collapse them into the same absent
// key, making "start nothing" impossible for a build to express.
type bootstrapPlan struct {
	Enabled []string `json:"enabled"`
	Inert   []string `json:"inert"`
	Armed   []string `json:"armed"`
}

func currentBootstrapPlan() bootstrapPlan {
	return bootstrapPlan{
		Enabled: append([]string(nil), enabledUnits...),
		Inert:   append([]string(nil), inertUnits...),
		Armed:   armedUnits(enabledUnits),
	}
}

// armedUnits is the "and start these too" rule in one place: the unit types
// whose enable-without-start is a silent no-op until the next boot, plus the
// named conditionArmed services, whose ConditionPathExists makes starting
// them safe on a box the operator has not armed. A service is armed by name,
// never by suffix. See systemctlPlan for the long version.
func armedUnits(units []string) []string {
	var armed []string
	for _, u := range units {
		if strings.HasSuffix(u, ".timer") || strings.HasSuffix(u, ".path") ||
			strings.HasSuffix(u, ".socket") || strings.HasSuffix(u, ".mount") || slices.Contains(conditionArmed, u) {
			armed = append(armed, u)
		}
	}
	return armed
}

// systemctlPlan is the exact systemctl sequence a live bootstrap runs — and
// the same sequence a staging run (-root <dir>) PRINTS instead of running, so
// the two can never drift into describing different behaviour.
//
// Timers and path units get an explicit `start` after the `enable`, and that
// line is the point of this function: `systemctl enable` writes a .wants
// symlink and stops there, which arms the unit at the NEXT boot and not a
// moment sooner. carlos-adopt.timer sat enabled-but-inactive on the flagship
// for weeks for exactly this reason — symlink present, nothing rebooted, no
// release ever adopted itself, every deploy silently needing a hand-run
// adoption pass. A path unit fails the same way and just as quietly: an
// unstarted carlos-adopt.path watches nothing, so the agent's config-sync
// marker lands in a file no one is reading. A re-run is harmless: starting an
// already-running timer or path unit is a no-op, which keeps bootstrap
// idempotent.
//
// Services are deliberately NOT started, with one exception. carlos-edge
// needs its binary at /opt/carlos/carlos and /etc/carlos/host.env staged
// first — neither of which bootstrap can do for the operator, which is why
// it ends by telling them to. Starting timers is safe in a way starting
// services is not: a timer that fires before the binary lands just fails one
// adoption pass and tries again on the next tick.
//
// carlos-relay.service is the exception (relay spec §3). It carries
// ConditionPathExists=/etc/carlos/relay-masters, so on a box the operator
// has not armed with a region master the start is a no-op systemd records as
// a failed condition, not a failure — which is what makes starting it safe
// fleet-wide. On a box that IS armed, starting it here is what saves a
// reboot. The inference gateway and its replicator are exceptions for the
// same reason, on /etc/carlos-inference/vendor-key (conditionArmed).
//
// Socket and mount units are armed the same way (isolated-exec design
// §8.6, codex R1-14): an enabled-but-unstarted socket is a control channel
// nobody is listening on, and an enabled-but-unmounted bind is an instance
// tree with no protection, until the next reboot. Starting either is
// idempotent.
func systemctlPlan(units []string) [][]string {
	return systemctlPlanArming(units, armedUnits(units))
}

// systemctlPlanArming is systemctlPlan with the start list supplied rather
// than derived — the shape a self-update apply needs, where the units come
// from the target build's plan.json and so does the decision about which of
// them to start (discussion #118).
func systemctlPlanArming(units, armed []string) [][]string {
	plan := [][]string{
		{"daemon-reload"},
		append([]string{"enable"}, units...),
	}
	if len(armed) > 0 {
		plan = append(plan, append([]string{"start"}, armed...))
	}
	return plan
}

// journaldReload is the one systemctl call that makes a freshly written
// journald drop-in take effect. Kept out of systemctlPlan on purpose: that
// plan is "enable these units and arm the triggers among them", and it is
// also what the self-update relay's arm step and ensureSystemUnits run over
// narrow unit lists — neither of which should be bouncing the box's logging
// daemon. Both places that install the drop-in call this explicitly instead.
var journaldReload = []string{"restart", "systemd-journald"}

// tmpfilesApply applies the conf a live bootstrap just wrote, before it arms
// any unit (#446). Starting carlos-instance-control.socket creates
// /run/carlos-control itself, root:root, and only the conf's line gives it
// group carlos; a fresh box that waited for its next boot had an agent
// refused at the control socket. The self-update apply does the same after
// it installs the conf (systemapply.go).
var tmpfilesApply = []string{"systemd-tmpfiles", "--create", "/etc/tmpfiles.d/carlos.conf"}

// RunBootstrap is the `carlos bootstrap` verb. Idempotent — safe to re-run
// (which is also how a box enrolls a new socket consumer after the fact).
func RunBootstrap(args []string) {
	fs := flag.NewFlagSet("bootstrap", flag.ExitOnError)
	root := fs.String("root", "/", "install root; a staging dir writes files only (no user creation, no systemctl)")
	offcloud := fs.Bool("offcloud", false, "off-cloud box: require a staged 0600 credentials file instead of an EC2 instance profile")
	planJSON := fs.Bool("plan-json", false, "with -root: print the arming plan as JSON on stdout instead of the human summary")
	var consumers repeatableFlag
	fs.Var(&consumers, "socket-consumer", "host-app user to enroll in the "+socketsGroup+" group (repeatable); members may dial every instance socket on the box")
	fs.Usage = cliflag.Usage(fs, "")
	_ = fs.Parse(args)
	if *planJSON && filepath.Clean(*root) == "/" {
		log.Fatal("bootstrap: -plan-json is for a staging root")
	}
	var group *hostenv.GroupConfig
	if filepath.Clean(*root) == "/" {
		var err error
		group, err = loadGroupConfiguration(os.Getenv)
		if err != nil {
			log.Fatal(err)
		}
		if group != nil {
			if _, _, _, err = groupBootEvidence(*group); err != nil {
				log.Fatal(err)
			}
		}
	}
	if *offcloud {
		if group != nil {
			log.Fatal(hostenv.ErrGroupConfig)
		}
		if err := bootstrapOffcloud(*root, consumers); err != nil {
			log.Fatalf("bootstrap: %v", err)
		}
		return
	}
	if err := bootstrapWith(*root, consumers, *planJSON); err != nil {
		log.Fatalf("bootstrap: %v", err)
	}
	if group != nil && !groupInstallationConsumed("/etc") {
		if err := initializeGroupLaunch(*group); err != nil {
			log.Fatal(err)
		}
	}
}

// repeatableFlag collects every occurrence of a string flag.
type repeatableFlag []string

func (f *repeatableFlag) String() string { return strings.Join(*f, ",") }
func (f *repeatableFlag) Set(v string) error {
	*f = append(*f, v)
	return nil
}

// bootstrapOffcloud is bootstrap for a box with no EC2 instance profile
// (issue #53 point 4): identical structural work, plus the credential
// preconditions — a staged 0600 credentials file scoped (at IAM) to this
// host's own region bucket and nothing else, so wrong-region-fails-at-IAM
// holds off-cloud too. Releases and heartbeats go through the fleet door,
// not a deployment-bucket grant (#1007). The flag is explicit; no
// IMDS sniffing (the agent's one IMDS probe is already gated for non-EC2).
//
// Credential shape and mode checks precede bootstrap mutations. A rejected
// credential precondition leaves the box untouched.
func bootstrapOffcloud(root string, consumers []string) error {
	cred := filepath.Join(root, "etc", "carlos", "credentials")
	fi, err := checkOffcloudCredentials(cred)
	if err != nil {
		return fmt.Errorf("offcloud: stage the scoped credentials file first: %s (0600, see infra/remote-host.md): %w", cred, err)
	}
	if fi.Mode().Perm() != 0o600 && fi.Mode().Perm() != 0o640 {
		return fmt.Errorf("offcloud: %s must be mode 0600 or 0640, is %o", cred, fi.Mode().Perm())
	}
	if err := bootstrap(root, consumers); err != nil {
		return err
	}
	fmt.Printf("offcloud bootstrap complete.\n  ensure /etc/carlos/host.env sets:\n    AWS_SHARED_CREDENTIALS_FILE=/etc/carlos/credentials\n  then stage /opt/carlos/carlos and start carlos-edge.service (see infra/remote-host.md)\n")
	return nil
}

// bootstrap provisions (or re-converges) a box under root: units into
// <root>/etc/systemd/system, the standard dirs, the tmpfiles.d entry, and —
// only when root is "/" — the service user, ownership, and the systemctl
// sequence (daemon-reload, enable, and arming the timers; see systemctlPlan).
// A non-"/" root is the staging/test path: files only, with the privileged
// steps printed instead of run.
func bootstrap(root string, consumers []string) error {
	return bootstrapWith(root, consumers, false)
}

// bootstrapWith is bootstrap's body, plus the -plan-json staging path: when
// planJSON is set (staging root only — RunBootstrap refuses it with -root /),
// every "wrote"/"created" line below is redirected to stderr so the JSON
// plan currentBootstrapPlan() prints is alone on stdout.
func bootstrapWith(root string, consumers []string, planJSON bool) error {
	live := filepath.Clean(root) == "/"
	group := live && groupMarkerPresent("/etc")
	if group {
		unlock, err := guardGroupBootstrap()
		if err != nil {
			return err
		}
		defer unlock()
	}
	return bootstrapWithGroup(root, consumers, planJSON, group)
}

func bootstrapWithGroup(root string, consumers []string, planJSON, group bool) error {
	live := filepath.Clean(root) == "/"
	hostEnv := filepath.Join(root, "etc", "carlos", "host.env")
	if live {
		hostEnv = claimBootstrapHostEnv
	}
	claimSettings, settingsErr := readClaimUnitSettings(hostEnv)
	if settingsErr != nil && errors.Is(settingsErr, demo.ErrConfig) {
		return settingsErr
	}
	if settingsErr != nil {
		fmt.Fprintf(os.Stderr, "bootstrap: instance-control unit settings: %v\n", settingsErr)
		// The image helper's slot count is read apart from the refused keys,
		// as the agent reads it, so it stands (readClaimUnitSettings).
		claimSettings = claimUnitSettings{imageSlots: claimSettings.imageSlots}
	}
	beforeControl, err := os.ReadFile(filepath.Join(root, "etc", "systemd", "system", claimControlUnit))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// A host.env this build cannot parse says nothing about the claim
	// (6b-N2). A control unit already rendered for an enabled box stays as
	// it is, unrestarted, as adopt leaves it; a flag-off one is rendered as
	// main renders it.
	keepControl := settingsErr != nil && claimControlRendered(beforeControl)
	var afterControl []byte
	out := io.Writer(os.Stdout)
	if planJSON {
		out = os.Stderr
	}
	if live {
		// Validate consumer users BEFORE any mutation (the offcloud
		// precondition's discipline): a typo in -socket-consumer must leave
		// the box untouched, not abort bootstrap halfway with units written
		// but timers never armed.
		for _, u := range consumers {
			if _, err := user.Lookup(u); err != nil {
				return fmt.Errorf("--socket-consumer %s: no such user (create the host app's user first): %w", u, err)
			}
		}
	}
	unitDir := filepath.Join(root, "etc", "systemd", "system")
	dataDir := filepath.Join(root, "data")
	runDir := filepath.Join(root, "run", "carlos")

	type dir struct {
		path string
		mode os.FileMode
	}
	dirs := []dir{
		{filepath.Join(root, "var/lib/carlos/oci-rootfs"), 0700},
		{filepath.Join(root, "opt/carlos/runsc"), 0755},
		{dataDir, 0o750},
		{filepath.Join(dataDir, "acme"), 0o750},
		// The relay's one writable state dir (carlos-relay.service's
		// ReadWritePaths). Created on every box, armed or not, so the unit
		// never fails for want of a directory the moment a master lands.
		{filepath.Join(dataDir, "relay"), 0o750},
		// Setgid: sockets bound inside inherit the dir's group — the
		// consumers group, once a live run (or the tmpfiles line) sets it.
		// See socketsGroup/tmpfilesConf.
		{runDir, 0o750 | os.ModeSetgid},
		// The carlos-app@ tenant sockets (see tmpfilesConf for the perms
		// rationale).
		{filepath.Join(runDir, "apps"), 0o750},
		// The isolated-exec trees (design §3.1). The dotted names are the
		// raw directories the mount units bind onto the undotted views;
		// see tmpfilesConf for the modes and why both exist.
		{filepath.Join(dataDir, ".instances"), 0o700},
		// One inode once the bind is active (see tmpfilesConf): both this
		// entry and the tmpfiles line for /data/instances must agree, or
		// the mode flips on every tmpfiles run.
		{filepath.Join(dataDir, "instances"), 0o700},
		{filepath.Join(dataDir, "layout"), 0o700},
		{filepath.Join(runDir, ".instances"), 0o750 | os.ModeSetgid},
		{filepath.Join(runDir, "instances"), 0o750 | os.ModeSetgid},
		// The readiness probe's own instance directory (design §8.5): a
		// name no host can have, created here so a staging root has it
		// too (see tmpfilesConf for the modes and why both exist).
		{filepath.Join(dataDir, ".instances", "_probe"), 0o700},
		{filepath.Join(runDir, ".instances", "_probe"), 0o750 | os.ModeSetgid},
		{filepath.Join(runDir, ".logs"), 0o700},
		{filepath.Join(runDir, "logs"), 0o700},
		// Root-owned on a live box (privilegedPlan chowns /run/carlos
		// recursively to the service user; this one sits BESIDE it, not
		// under it, precisely so that chown never reaches it).
		{filepath.Join(root, "run", "carlos-control"), 0o750},
		// The version store + per-host live symlinks (release/versions.go).
		// World-readable/executable so sandboxed instance units can exec their
		// binary; only root (the adopt pass) writes here.
		{filepath.Join(root, "opt", "carlos", "versions"), 0o755},
		{filepath.Join(root, "opt", "carlos", "live"), 0o755},
		// Host-wide config (host.env, 0600 root-owned, staged by the operator).
		{filepath.Join(root, "etc", "carlos"), 0o755},
		// Per-app env files for carlos-app@ tenants (systemd reads them as
		// root before dropping to the unit's DynamicUser, so 0600 root works).
		{filepath.Join(root, "etc", "carlos", "apps"), 0o755},
		// Per-host certificate folders (see tmpfilesConf for the owner).
		{filepath.Join(root, caps.TLSRoot), 0o750},
		// The inference gateway's key and database directories (see
		// tmpfilesConf for the owners), so a staging root has them too.
		{filepath.Join(root, "etc", "carlos-inference"), 0o750},
		{filepath.Join(root, "var", "lib", "carlos-inference"), 0o700},
		{unitDir, 0o755},
		// The journal cap's drop-in dir. systemd creates it on demand for a
		// hand-placed file, but nothing creates it on a fresh box, and the
		// write below would fail ENOENT if this line were missing.
		{filepath.Join(root, "etc", "systemd", "journald.conf.d"), 0o755},
		{filepath.Join(root, "etc", "tmpfiles.d"), 0o755},
		{filepath.Join(root, "etc", "sysusers.d"), 0o755},
	}
	for _, d := range dirs {
		if err := bootstrapMakeDir(d.path, d.mode); err != nil {
			return fmt.Errorf("mkdir/chmod %s: %v", d.path, err)
		}
	}

	// The registry file, created here and by nothing else on a fresh box.
	//
	// It has to exist BEFORE the units below are armed, because four of them
	// (carlos-adopt, -stage, -restart, -config-sync) run `carlos adopt` as
	// root and open this same file — and on a fresh box adopt's .path and
	// .timer can fire before the edge has ever started. Whoever creates the
	// file owns it, and an edge running as serviceUser cannot write a
	// root-owned registry: that is discussion #8, three region boxes left
	// unstartable on 2026-08-31. Creating it here puts it inside the
	// descriptor-based ownership walk that privilegedPlan runs, so it is
	// serviceUser's before anything can race for it.
	//
	// An empty file is a valid empty SQLite database — the first opener
	// (edge or adopt) runs the migrations into it. Deliberately NOT opened
	// as a registry here: on a re-run over a live box this must not touch
	// the schema of a database the running edge holds open, and "the file
	// exists, owned by the right user" is the whole job.
	//
	// One constraint this puts on the deploy side: a STAGING run takes this
	// branch too. `carlos bootstrap -root <dir>` is how a live box refreshes
	// its unit files (pinfra's update-platform-binary.sh stages into
	// /tmp/carlos-unitstage), so a staging tree now contains a 0-byte
	// data/registry.db. Harmless while that script copies only etc/ out of
	// the tree — and destructive the day anything rsyncs the whole tree over
	// /, because a 0-byte file would land on top of the live registry and
	// empty it. The script lives in the private platform-infrastructure repo;
	// whoever widens what it copies has to exclude data/.
	regPath := filepath.Join(dataDir, "registry.db")
	created, err := bootstrapCreateRegistry(regPath)
	if err != nil {
		return fmt.Errorf("create %s: %v", regPath, err)
	}
	if created {
		fmt.Fprintf(out, "  created %s\n", regPath)
	}

	names, err := unitNames()
	if err != nil {
		return err
	}
	// Managed fleets 2b-2 (decisions rule 12): on a managed box this
	// binary's units are gated, durably and reloaded, before any of their
	// files is written; a failure writes no unit. On the live root an
	// identity that fails its checks fails the bootstrap. A staging tree
	// (-root <dir>, what system apply stages into) is no box: it is gated
	// only when it holds a valid managed identity of its own. BYO: no-op.
	if _, managed, idErr := managedIdentityAt(root); live || (managed && idErr == nil) {
		if _, err := managedGateUnits(root, names, nil, func() error {
			if !live {
				return nil
			}
			return systemctl("daemon-reload")
		}); err != nil {
			return err
		}
	}
	for _, name := range names {
		if group && groupAutomaticUnit(name) {
			continue
		}
		content, err := unitsFS.ReadFile("units/" + name)
		if err != nil {
			return fmt.Errorf("read embedded unit %s: %v", name, err)
		}
		path := filepath.Join(unitDir, name)
		if name == claimControlUnit {
			if keepControl {
				afterControl = beforeControl
				fmt.Fprintf(out, "  kept %s (host.env cannot be parsed)\n", path)
				continue
			}
			afterControl = claimUnitContent(name, content, claimSettings)
		}
		if err := os.WriteFile(path, claimUnitContent(name, content, claimSettings), 0o644); err != nil {
			return fmt.Errorf("write %s: %v", path, err)
		}
		fmt.Fprintf(out, "  wrote %s\n", path)
	}
	if err := installDemoUnits(root, claimSettings.demo); err != nil {
		return err
	}
	// Units an earlier build installed and this one no longer ships
	// (retiredunits.go): disabled, stopped and removed, so they are not
	// left armed behind the units above.
	if err := retireUnits(root, retiredUnits); err != nil {
		return err
	}

	// On a live root the privileged plan runs BEFORE the tmpfiles conf is
	// written: the conf's /run/carlos line names socketsGroup, and
	// systemd-tmpfiles DROPS a line whose group doesn't resolve — so a
	// bootstrap interrupted between "conf written" and "groupadd ran" would
	// leave a box that looks healthy until its next reboot, when /run/carlos
	// simply isn't created and carlos-edge (ReadWritePaths=/run/carlos, no
	// "-" prefix) fails its namespace setup forever. Group first, then the
	// conf that names it.
	if live {
		for _, args := range privilegedPlan(consumers) {
			if err := runPrivileged(args); err != nil {
				return err
			}
		}
	}

	// The sysusers.d snippet closes the same hole for confs that arrive
	// WITHOUT a live bootstrap run: a staging root is how a live box
	// refreshes its unit files (pinfra's update-platform-binary.sh), and a
	// refresh that installs the staged etc/ tree ships the tmpfiles line to
	// a box that never ran groupadd. systemd-sysusers.service is ordered
	// Before=systemd-tmpfiles-setup.service, so the group exists by the time
	// the tmpfiles line is parsed, however the conf got there.
	sysusersPath := filepath.Join(root, "etc", "sysusers.d", "carlos.conf")
	if err := os.WriteFile(sysusersPath, []byte(sysusersConf), 0o644); err != nil {
		return fmt.Errorf("write %s: %v", sysusersPath, err)
	}
	fmt.Fprintf(out, "  wrote %s\n", sysusersPath)

	// The journal cap (discussion #111). Written on every root, live or
	// staging, because a staging root is how a live box refreshes its etc/
	// tree — both the self-update apply (systemapply.go's installUnits) and
	// pinfra's update-platform-binary.sh stage with `bootstrap -root <dir>`
	// and copy named files out of it. The apply path names this one; the
	// pinfra script copies only units, sysusers and tmpfiles today, so a box
	// updated by hand gets the cap on its next self-update or bootstrap
	// rather than on that script's next run.
	journaldPath := filepath.Join(root, "etc", "systemd", "journald.conf.d", journaldConfName)
	if err := os.WriteFile(journaldPath, []byte(journaldConf), 0o644); err != nil {
		return fmt.Errorf("write %s: %v", journaldPath, err)
	}
	fmt.Fprintf(out, "  wrote %s\n", journaldPath)

	tmpfilesPath := filepath.Join(root, "etc", "tmpfiles.d", "carlos.conf")
	conf := tmpfilesConf
	if group {
		if err := writeFileDurable(filepath.Join(root, "etc/tmpfiles.d/carlos-group-maintenance.conf"), []byte("d /run/carlos-group-maintenance 0700 root root -\n"), 0644); err != nil {
			return err
		}
		if err := preserveGroupUnits(filepath.Join(root, "etc")); err != nil {
			return err
		}
	}
	if err := os.WriteFile(tmpfilesPath, []byte(conf), 0o644); err != nil {
		return fmt.Errorf("write %s: %v", tmpfilesPath, err)
	}
	fmt.Fprintf(out, "  wrote %s\n", tmpfilesPath)

	toEnable := enabledUnits
	if group {
		toEnable = groupManualUnits(toEnable)
	}
	launchPlan := systemctlPlan(toEnable)

	if !live {
		if planJSON {
			return json.NewEncoder(os.Stdout).Encode(currentBootstrapPlan())
		}
		fmt.Printf("bootstrap: staged under %s — on a real box (--root /) it would also:\n", root)
		// Printed, never run: a staging root is how a LIVE box refreshes its
		// unit files (pinfra's update-platform-binary.sh stages into
		// /tmp/carlos-unitstage), so arming anything from here would reach out
		// of the temp root and touch the running system from a command whose
		// entire contract is "write files, change nothing".
		for _, args := range privilegedPlan(consumers) {
			fmt.Printf("  %s\n", strings.Join(args, " "))
		}
		fmt.Printf("  %s\n", strings.Join(tmpfilesApply, " "))
		for _, args := range launchPlan {
			fmt.Printf("  systemctl %s\n", strings.Join(args, " "))
		}
		fmt.Printf("  systemctl %s\n", strings.Join(journaldReload, " "))
		return nil
	}

	// Repair before arming any root pass that may load these credentials.
	if err := repairOffcloudCredentials("/etc/carlos/credentials"); err != nil {
		return err
	}
	if out, err := exec.Command(tmpfilesApply[0], tmpfilesApply[1:]...).CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %v: %s", strings.Join(tmpfilesApply, " "), err, strings.TrimSpace(string(out)))
	}
	for _, args := range launchPlan {
		if err := systemctl(args...); err != nil {
			return err
		}
	}
	if err := restartClaimControl(filepath.Join(unitDir, claimControlUnit), beforeControl, afterControl, func(args ...string) (string, error) { return "", systemctl(args...) }); err != nil {
		return err
	}
	// A journald drop-in is inert until journald re-reads its configuration,
	// and journald re-reads it only on restart — so a bootstrap that writes
	// the cap and stops leaves a box whose journal is capped from its next
	// reboot, which on a long-lived box is never. Non-fatal: the cap is a
	// safety margin, and refusing to finish bootstrap over it would be a
	// worse outcome than an uncapped journal on one box.
	if err := systemctl(journaldReload...); err != nil {
		fmt.Printf("bootstrap: could not restart systemd-journald (%v) — the journal cap in %s takes effect at the next restart\n", err, journaldConfName)
	}
	fmt.Printf("bootstrap: units installed, %s enabled (timers and path units armed, not just symlinked)\n", strings.Join(enabledUnits, " + "))
	fmt.Println("  next: copy the carlos binary to /opt/carlos/carlos, stage /etc/carlos/host.env, then: systemctl start carlos-edge")
	return nil
}

// unitNames lists every embedded unit, sorted (embed.FS ReadDir order).
func unitNames() ([]string, error) {
	entries, err := unitsFS.ReadDir("units")
	if err != nil {
		return nil, fmt.Errorf("read embedded units: %v", err)
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names, nil
}

// privilegedPlan is the exact non-systemctl privileged sequence a live
// bootstrap dispatches — and the same sequence a staging run PRINTS instead of
// running (systemctlPlan's discipline, extended to the user/group half when
// issue #103 added the consumers group): the two can never drift into
// describing different behaviour.
//
// The sequence: service user, consumers group, ownership. Every chown
// converges TOWARD the target state, never through an intermediate that
// undoes a previous run's work: /run/carlos is recursively
// serviceUser:socketsGroup. Unsafe entries, including live sockets, are
// logged and skipped; their creating units establish socket ownership.
// The apps/ directory (unit-tenant sockets, no path consumers) is then
// put back to serviceUser:serviceUser. The chmod re-asserts the setgid bit
// the tmpfiles line promises; consumers enroll last, one usermod each
// (`-aG` is append — an existing member is a no-op, so re-runs converge).
// It deliberately does NOT touch group `carlos` memberships: an interim
// grant made there (the tito workaround this replaces) is the operator's to
// revoke, per the deployment notes in the #103 spec.
func privilegedPlan(consumers []string) [][]string {
	plan := [][]string{
		{"useradd", "--system", "--user-group", "--no-create-home", "--shell", "/usr/sbin/nologin", serviceUser},
		{"useradd", "--system", "--user-group", "--no-create-home", "--shell", "/usr/sbin/nologin", mailerUser},
		{"useradd", "--system", "--user-group", "--no-create-home", "--shell", "/usr/sbin/nologin", pusherUser},
		{"useradd", "--system", "--user-group", "--no-create-home", "--shell", "/usr/sbin/nologin", inferenceUser},
		{"groupadd", "--system", socketsGroup},
		{"chown", "-R", serviceUser + ":" + serviceUser, "/data"},
		{"chown", "-R", serviceUser + ":" + socketsGroup, "/run/carlos"},
		{"chown", "-R", serviceUser + ":" + serviceUser, "/run/carlos/apps"},
		{"chmod", "2750", "/run/carlos"},
	}
	for _, u := range consumers {
		plan = append(plan, []string{"usermod", "-aG", socketsGroup, u})
	}
	return plan
}

// runPrivileged executes one privilegedPlan step, adding the existence
// guards that keep the raw commands idempotent: useradd and groupadd exit
// non-zero when their subject already exists, and "already provisioned" is
// bootstrap's normal re-run state, not an error. Everything else in the plan
// is idempotent. Ownership and mode steps use descriptor helpers; the
// command text is retained for staging output and is never sent to chown.
func runPrivileged(args []string) error {
	if len(args) == 4 && args[0] == "chown" && args[1] == "-R" {
		owner := strings.SplitN(args[2], ":", 2)
		if len(owner) != 2 {
			return fmt.Errorf("invalid ownership %q", args[2])
		}
		uid, gid, err := bootstrapOwner(owner[0], owner[1])
		if err != nil {
			return err
		}
		return bootstrapChownTree(args[3], uid, gid)
	}
	if len(args) == 3 && args[0] == "chmod" && args[1] == "2750" {
		return bootstrapMakeDir(args[2], 0o750|os.ModeSetgid)
	}
	// The subject is derived from the command line itself (both commands
	// take it as their final argument), never from a package constant — a
	// guard keyed to a constant would silently skip any SECOND useradd or
	// groupadd a later plan revision adds.
	switch subject := args[len(args)-1]; args[0] {
	case "useradd":
		if _, err := user.Lookup(subject); err == nil {
			return nil
		}
	case "groupadd":
		if _, err := user.LookupGroup(subject); err == nil {
			return nil
		}
	}
	out, err := exec.Command(args[0], args[1:]...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func bootstrapOwner(owner, group string) (int, int, error) {
	u, err := user.Lookup(owner)
	if err != nil {
		return 0, 0, err
	}
	g, err := user.LookupGroup(group)
	if err != nil {
		return 0, 0, err
	}
	uid, err := strconv.Atoi(u.Uid)
	if err != nil {
		return 0, 0, err
	}
	gid, err := strconv.Atoi(g.Gid)
	return uid, gid, err
}

func systemctl(args ...string) error {
	// Background: systemctl takes no context; a mutation has no deadline of its own (internal/systemd), as with exec.Command.
	out, err := systemd.Command(systemd.Systemctl, args...).CombinedOutput(context.Background())
	if err != nil {
		return fmt.Errorf("systemctl %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}
