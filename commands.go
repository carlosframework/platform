package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"sort"
	"sync"

	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/clireg"
	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/host"
	"github.com/carlosframework/platform/internal/instanceexec"
	"github.com/carlosframework/platform/internal/version"
	"github.com/carlosframework/platform/internal/vet"
)

// The command tree: every word the carlos binary dispatches on is a node
// (spec docs/superpowers/specs/2026-11-09-cli-registry-design.md, A).
// main() walks it with clireg.Dispatch. It is built on first use, never at
// init: commandRoot is first called after rootaws.ScrubEnvironment (A8).
var (
	commandRootOnce sync.Once
	commandRootNode *clireg.Node
)

func commandRoot() *clireg.Node {
	commandRootOnce.Do(func() { commandRootNode = buildCommandRoot() })
	return commandRootNode
}

// raw is a leaf that hands its arguments, unparsed, to a handler that
// takes them: the shape of every leaf in this step.
func raw(name string, aud clireg.Audience, f func([]string)) *clireg.Node {
	return &clireg.Node{Name: name, Audience: aud, Run: clireg.RawArgs(f)}
}

// rawErr is raw for a handler that returns its error rather than exiting
// (AGENTS.md, "Writing Go here"): main prints it and picks the exit code
// (exitStatus).
func rawErr(name string, aud clireg.Audience, f func([]string) error) *clireg.Node {
	return &clireg.Node{Name: name, Audience: aud, Run: clireg.RawArgsErr(f)}
}

// exitCode is the error a command returns to end with code and no
// further message: its failure is shown in full already (its usage, or a
// failed job's state).
func exitCode(code int) error { return &exitError{code: code} }

// failedAsIs is the OnError of a branch whose errors carry their own words
// (carlos media, store uploads): an exitError keeps its code, and any
// other error prints as it is, with no "carlos <words>:" before it, exit 1.
// It hands the error on to the root's commandFailed.
func failedAsIs(path []string, err error) {
	var ee *exitError
	if !errors.As(err, &ee) {
		err = &exitError{code: 1, err: err}
	}
	commandFailed(path, err)
}

// noHint marks n as one of the words the update hint stays out of: box,
// daemon and plumbing verbs, and verbs whose output is parsed.
func noHint(n *clireg.Node) *clireg.Node {
	n.NoUpdateHint = true
	return n
}

// skipBare keeps the golden corpus from running n bare: it starts a daemon
// or touches the box.
func skipBare(n *clireg.Node, reason string) *clireg.Node {
	n.Golden.SkipBare = reason
	return n
}

// skipGolden keeps the golden corpus from running n at all, not even
// with -h: it acts before it reads its arguments.
func skipGolden(n *clireg.Node, reason string) *clireg.Node {
	n.Golden.Skip = reason
	return n
}

// plumbing is an internal __ word: never typed, no corpus cases.
func plumbing(name string, f func([]string)) *clireg.Node {
	n := raw(name, clireg.Internal, f)
	n.Golden.Skip = "plumbing"
	return n
}

func buildCommandRoot() *clireg.Node {
	const (
		cust = clireg.Customer
		op   = clireg.Operator
		box  = clireg.BoxLocal
	)
	const daemon = "starts a daemon or touches the box"

	children := []*clireg.Node{
		// The plumbing words main.go checked before its switch.
		noHint(plumbing("__demo-snapshot", runDemoSnapshot)),
		// The drain verbs' agent call, run as the agent's user
		// (internal/host/hadrain_call.go): plumbing, never typed.
		plumbing("__drain-call", runDrainCallTop),
		// The ingress drain unit's ExecStop, run as the agent's user
		// (internal/host/hadrain_call.go, W6 spec §5.2): exits 0 always.
		plumbing("__ingress-drain", runIngressDrainTop),
		noHint(plumbing("__registry-child", runRegistryChildTop)),
		// carlos ship --check's health probe, run inside the web container
		// (ship_check_probe.go): plumbing, not a command anyone types.
		plumbing("__rootfs-check-probe", func(args []string) { os.Exit(runRootfsCheckProbe(args)) }),
		// And the container that makes the check's data volume its user's.
		plumbing("__rootfs-check-prepare", func(args []string) { os.Exit(runRootfsCheckPrepare(args)) }),
	}
	children = append(children, shimNodes()...)
	children = append(children,
		// Asking for help is not an error: it prints on stdout and exits 0,
		// so `carlos help | less` works. A bare `carlos` still fails
		// (stderr, 2).
		noHint(&clireg.Node{
			Name:     "help",
			Aliases:  []string{"-h", "--help"},
			Audience: cust,
			Run:      func(*clireg.Invocation) error { usage(os.Stdout); return nil },
		}),
		versionCommand(),
		noHint(skipBare(raw("edge", box, edge.Run), daemon)),
		devboxCommand(),
		noHint(raw("add", box, runAdd)),
		noHint(raw("remove", box, runRemove)),
		noHint(raw("route", box, runRoute)),
		instancesCommand(),
		sidecarsCommand(),
		raw("routes", cust, runRoutes),
		domainsCommand(),
		featuresCommand(),
		assetsCommand(),
		imagesCommand(),
		gateCommand(),
		ratelimitCommand(),
		raw("ship", cust, runShip),
		raw("promote", cust, runPromote),
		raw("deploy", cust, runDeploy),
		rolloutCommand(),
		raw("restart", cust, runRestart),
		dbCommand(),
		raw("run", cust, runRun),
		raw("console", cust, runConsole),
		raw("steering", cust, runSteering),
		scheduleCommand(),
		economicsCommand(),
		storeCommand(),
		mediaCommand(),
		relayCommand(),
		mailerCommand(),
		inferenceCommand(),
		pusherCommand(),
		pushCommand(),
		emailCommand(),
		raw("logs", cust, runLogs),
		raw("errors", cust, runErrors),
		raw("availability", cust, runAvailability),
		raw("geo", cust, runGeo),
		raw("explain", cust, runExplain),
		raw("analytics", cust, runAnalytics),
		rawErr("usage", cust, runUsage),
		raw("protection", cust, runProtection),
		reservedCommand(),
		channelsCommand(),
		pipelineCommand(),
		raw("skills", cust, runSkills),
		releasesCommand(),
		raw("rollback", cust, runRollback),
		ledgerCommand(),
		authCommand(),
		configCommand(),
		accountsCommand(),
		billingCommand(),
		appsCommand(),
		fleetsCommand(),
		linkCommand(),
		shareCommand(),
		linksCommand(),
		servicesCommand(),
		platformCommand(),
		envCommand(),
		secretsCommand(),
		noHint(raw("release-keygen", box, runKeygen)),
		proofCommand(),
		opsCommand(),
		operatorCommand(),
		systemCommand(),
		moveCommand(),
		noHint(raw("status", op, RunStatus)),
		noHint(skipGolden(raw("agent", box, host.RunAgent), "starts the agent before reading its arguments, -h included (lease lock, box identity with its pid, registry open)")),
		noHint(skipBare(raw("bootstrap", box, host.RunBootstrap), daemon)),
		noHint(skipGolden(raw("adopt", box, host.RunAdopt), "opens root's release state and claims before reading its arguments, -h included")),
		skipBare(raw("instance-control", box, host.RunInstanceControl), daemon),
		skipBare(raw("instance-exec", box, instanceexec.RunExec), daemon),
		skipBare(raw("instance-exit", box, instanceexec.RunExit), daemon),
		skipBare(raw("instance-stop", box, instanceexec.RunStop), daemon),
		skipBare(raw("instance-probe", box, instanceexec.RunProbe), daemon),
		noHint(raw("vet", cust, vet.Run)),
		noHint(raw("update", cust, runUpdate)),
		canaryCommand(),
	)
	return &clireg.Node{
		Children: children,
		Fallback: func(args, consumed []string) {
			usage(os.Stderr)
			os.Exit(2)
		},
		// A leaf's error that no nearer OnError takes: main prints it and
		// exits (runCommand).
		OnError: commandFailed,
	}
}

// shimNodes declares cgroup's early words from cgroup.Shims itself, so the
// tree cannot miss one. RunShimIfRequested serves them and exits before
// main reaches the tree.
func shimNodes() []*clireg.Node {
	names := make([]string, 0, len(cgroup.Shims))
	for name := range cgroup.Shims {
		names = append(names, name)
	}
	sort.Strings(names)
	var out []*clireg.Node
	for _, name := range names {
		out = append(out, &clireg.Node{
			Name:     name,
			Audience: clireg.Internal,
			Golden:   clireg.Golden{Skip: "the cgroup shim, dispatched before main"},
			Run: func(*clireg.Invocation) error {
				panic("clireg: " + name + " is dispatched by cgroup before main")
			},
		})
	}
	return out
}

// versionCommand: `carlos version` on its own is the build id and nothing
// else, unchanged, because every install script and support request in
// existence types it. `carlos version target ...` is the only string that
// dispatches anywhere new (release versioning spec, 2026-08-08): a sub-verb
// rather than a top-level `carlos target`, because what it sets IS the
// app's version, and it reads that way at the terminal. `carlos version
// --json`, the flag alone, is the build and its features as one JSON line
// (edge PPv2 spec §7.3), which a box reads before it activates a binary.
// Any other word or flag after `version` still prints the build id.
func versionCommand() *clireg.Node {
	return noHint(&clireg.Node{
		Name:     "version",
		Audience: clireg.Customer,
		Children: []*clireg.Node{raw("target", clireg.Customer, runVersionTarget)},
		DefaultLeaf: &clireg.Node{
			Audience: clireg.Customer,
			Run: func(inv *clireg.Invocation) error {
				writeVersion(stdout, inv.Raw)
				return nil
			},
		},
		DefaultOn: clireg.OnAbsent | clireg.OnFlag | clireg.OnWord,
	})
}

// writeVersion prints `carlos version`: "carlos <build>" exactly as ever,
// or, for the one argument --json, {"version":"<build>","features":[...]}.
// A binary from before the features list prints its bare line for --json
// too, which is how a box tells it has none. Write errors are ignored, as
// fmt.Printf's always were here.
func writeVersion(w io.Writer, args []string) {
	if len(args) == 1 && (args[0] == "--json" || args[0] == "-json") {
		// Marshal of two strings and a string slice cannot fail.
		b, _ := json.Marshal(struct {
			Version  string   `json:"version"`
			Features []string `json:"features"`
		}{version.Build, version.Features})
		fmt.Fprintf(w, "%s\n", b)
		return
	}
	fmt.Fprintf(w, "carlos %s\n", version.Build)
}

func runDemoSnapshot(args []string) {
	if len(args) != 0 {
		log.Fatal(democlaim.ErrSnapshot)
	}
	if err := democlaim.RunSnapshotWorker(context.Background()); err != nil {
		log.Fatal(err)
	}
}

func runDrainCallTop(args []string) {
	os.Exit(host.RunDrainCall(args, os.Stdout))
}

func runIngressDrainTop(args []string) {
	os.Exit(host.RunIngressDrain(args, os.Stdout))
}

func runRegistryChildTop(args []string) {
	if err := host.RunRegistryChild(args); err != nil {
		log.Fatal(err)
	}
}

// channelsCommand is `carlos channels`, moved from main's switch: two
// sub-verbs, resign and digests (#253), and bare `carlos channels` (any
// other word or flag too) still lists, the `carlos releases retention`
// precedent. The sub-verbs returned from main() before the update hint, so
// they skip it.
func channelsCommand() *clireg.Node {
	const cust = clireg.Customer
	return &clireg.Node{
		Name:     "channels",
		Audience: cust,
		Children: []*clireg.Node{
			noHint(raw("resign", cust, runChannelsResign)),
			// digests' on|off counts only as its first argument
			// (runChannelsDigests): an enum positional of this raw leaf.
			noHint(rawErr("digests", clireg.Operator, runChannelsDigests)),
		},
		DefaultLeaf: &clireg.Node{Audience: cust, Run: clireg.RawArgs(runChannels)},
		DefaultOn:   clireg.OnAbsent | clireg.OnFlag | clireg.OnWord,
	}
}

// releasesCommand is `carlos releases`, moved from main's switch. Three
// sub-verbs, `retention`, `authorize` and `pull`: the `carlos version target`
// judgment call: flags-only verbs stay flat until a word genuinely names a
// different action, and a policy write or a signature is not a listing.
// Anything else lists. The sub-verbs skip the update hint, as channels'.
func releasesCommand() *clireg.Node {
	const cust = clireg.Customer
	return &clireg.Node{
		Name:     "releases",
		Audience: cust,
		Children: []*clireg.Node{
			noHint(raw("retention", cust, runReleasesRetention)),
			noHint(rawErr("authorize", clireg.Operator, runReleasesAuthorize)),
			noHint(rawErr("pull", cust, runReleasesPull)),
		},
		DefaultLeaf: &clireg.Node{Audience: cust, Run: clireg.RawArgs(runReleases)},
		DefaultOn:   clireg.OnAbsent | clireg.OnFlag | clireg.OnWord,
	}
}
