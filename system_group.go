package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"os/user"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/carlosframework/platform/internal/grouproll"
	"github.com/carlosframework/platform/internal/grouprollaws"
)

// carlos system group plan|status|roll|resume|rollback|return|abandon|
// close-lost|replace|remove|cancel-drain, and the Standby observation
// probe's carlos system group probe start|resume|status|abandon|close-lost
// (group roll verb spec §3-§4, V7): the scripts
// scripts/region-group-roll.py's and scripts/region-group-probe.py's main,
// ported. It runs on an
// operator machine as the deployment's operator account, takes flags only,
// and works from the group config file alone: it never opens a console
// session, reads the CLI's saved login or falls back to a default
// deployment.

// groupProvider is what a writing or reading verb drives: the group's
// provider calls and its members' boxes. The AWS adapter is both.
type groupProvider interface {
	grouproll.Group
	grouproll.Box
}

// groupEnvironment is everything runSystemGroup touches outside itself,
// so tests can replace it.
type groupEnvironment struct {
	stdout, stderr io.Writer
	geteuid        func() int
	hostEnv        string // a carlos box's /etc/carlos/host.env
	username       func() string
	terminal       func() bool // stdin is a terminal
	getenv         func(string) string
	sharedFiles    func() grouprollaws.SharedFiles
	isolate        func(profile string) error
	provider       func(ctx context.Context, c grouproll.Config, files grouprollaws.SharedFiles) (groupProvider, error)
}

var groupEnv = groupEnvironment{
	stdout: os.Stdout, stderr: os.Stderr,
	geteuid: os.Geteuid, hostEnv: "/etc/carlos/host.env",
	username: processUser, terminal: groupStdinIsTerminal, getenv: os.Getenv,
	sharedFiles: grouprollaws.ResolveSharedFiles,
	isolate:     grouprollaws.IsolateEnvironment,
	provider: func(ctx context.Context, c grouproll.Config, files grouprollaws.SharedFiles) (groupProvider, error) {
		return grouprollaws.New(ctx, c, grouprollaws.WithSharedFiles(files))
	},
}

// processUser is the effective user's login name, "" when unknown.
func processUser() string {
	u, err := user.LookupId(strconv.Itoa(os.Geteuid()))
	if err != nil {
		return ""
	}
	return u.Username
}

// The registry's leaves.
func runSystemGroupPlan(args []string)      { os.Exit(runSystemGroup("plan", args)) }
func runSystemGroupStatus(args []string)    { os.Exit(runSystemGroup("status", args)) }
func runSystemGroupRoll(args []string)      { os.Exit(runSystemGroup("roll", args)) }
func runSystemGroupResume(args []string)    { os.Exit(runSystemGroup("resume", args)) }
func runSystemGroupRollback(args []string)  { os.Exit(runSystemGroup("rollback", args)) }
func runSystemGroupReturn(args []string)    { os.Exit(runSystemGroup("return", args)) }
func runSystemGroupAbandon(args []string)   { os.Exit(runSystemGroup("abandon", args)) }
func runSystemGroupCloseLost(args []string) { os.Exit(runSystemGroup("close-lost", args)) }
func runSystemGroupReplace(args []string)   { os.Exit(runSystemGroup("replace", args)) }
func runSystemGroupRemove(args []string)    { os.Exit(runSystemGroup("remove", args)) }
func runSystemGroupCancelDrain(args []string) {
	os.Exit(runSystemGroup("cancel-drain", args))
}

// The probe's leaves, and its branch with no leaf word.
func runSystemGroupProbeStart(args []string)  { os.Exit(runSystemGroup("probe start", args)) }
func runSystemGroupProbeResume(args []string) { os.Exit(runSystemGroup("probe resume", args)) }
func runSystemGroupProbeStatus(args []string) { os.Exit(runSystemGroup("probe status", args)) }
func runSystemGroupProbeAbandon(args []string) {
	os.Exit(runSystemGroup("probe abandon", args))
}
func runSystemGroupProbeCloseLost(args []string) {
	os.Exit(runSystemGroup("probe close-lost", args))
}
func systemGroupProbeFallback(args, _ []string) { os.Exit(runSystemGroup("probe", args)) }

// groupProbeHelp is the probe branch alone: its help on stdout for -h,
// else on stderr with the usage status.
func groupProbeHelp(args []string) int {
	line := grouproll.Text("help_probe") + "\n"
	if len(args) == 1 && (args[0] == "-h" || args[0] == "-help" || args[0] == "--help") {
		fmt.Fprint(groupEnv.stdout, line)
		return 0
	}
	fmt.Fprint(groupEnv.stderr, line)
	return 2
}

// systemGroupFallback is bare `carlos system group`, its -h, and a verb it
// does not have: the group's own help.
func systemGroupFallback(args, _ []string) { os.Exit(runSystemGroup("", args)) }

// groupVerbsHelp is the verb list groupHelp prints, in the order an
// operator meets them.
var groupVerbsHelp = []struct{ verb, key string }{
	{"plan", "plan"}, {"roll", "roll"}, {"replace", "replace"}, {"remove", "remove"},
	{"rollback", "rollback"}, {"resume", "resume"}, {"return", "return"}, {"status", "status"},
	{"abandon", "abandon"}, {"close-lost", "close-lost"}, {"cancel-drain", "cancel_drain"},
	{"probe", "probe_help"},
}

// groupHelp is the group's help: on stdout for -h, else on stderr with the
// usage status, as groupProbeHelp.
func groupHelp(args []string) int {
	var b strings.Builder
	b.WriteString(grouproll.Text("help_group") + "\n\n")
	for _, v := range groupVerbsHelp {
		fmt.Fprintf(&b, "  %-13s %s\n", v.verb, grouproll.Text(v.key))
	}
	// role goes through the console, not the group config; its line is
	// the one carlos system's own help prints.
	b.WriteString("  role <region> <default|legacy>\n")
	if len(args) == 1 && (args[0] == "-h" || args[0] == "-help" || args[0] == "--help") {
		fmt.Fprint(groupEnv.stdout, b.String())
		return 0
	}
	fmt.Fprint(groupEnv.stderr, b.String())
	return 2
}

// groupFlags are one verb's flags, as the script's argparse declares them.
type groupFlags struct {
	config, attendedBy, member, sha, transaction string
	// transactionSet: --transaction was given, even empty.
	transactionSet bool
}

// groupRefused prints the script main's refusal line and returns its exit
// status.
func groupRefused(err error) int {
	reason := grouproll.Text("record")
	var r grouproll.Refusal
	var u grouproll.Uncertain
	switch {
	case errors.As(err, &r):
		reason = r.Error()
	case errors.As(err, &u):
		reason = u.Error()
	}
	fmt.Fprint(groupEnv.stderr, grouproll.Text("refused", "reason", reason)+"\n")
	return 1
}

// groupExitCode is the status for a verb's error: Ctrl-C ends it as the
// shell's interrupt does, with no text; anything else is a refusal.
func groupExitCode(err error) int {
	if errors.Is(err, context.Canceled) {
		return 130
	}
	return 1
}

// parseGroupFlags reads verb's flags. ok is false when the verb has
// already ended with status rc (help, a flag error or a refusal).
func parseGroupFlags(verb string, args []string) (f groupFlags, rc int, ok bool) {
	fs := flag.NewFlagSet("carlos system group "+verb, flag.ContinueOnError)
	var out bytes.Buffer
	fs.SetOutput(&out)
	help := strings.TrimPrefix(verb, "probe ")
	switch verb {
	case "cancel-drain":
		help = "cancel_drain"
	case "probe start":
		help = "probe_probe"
	}
	fs.Usage = func() {
		fmt.Fprintln(&out, grouproll.Text(help))
		fs.PrintDefaults()
	}
	fs.StringVar(&f.config, "config", "", grouproll.Text("config"))
	fs.StringVar(&f.attendedBy, "attended-by", "", grouproll.Text("attended"))
	switch verb {
	case "plan", "roll", "rollback", "replace", "remove", "cancel-drain", "probe start":
		fs.StringVar(&f.member, "member", "", grouproll.Text("member"))
	}
	switch verb {
	case "plan", "roll":
		fs.StringVar(&f.sha, "to-sha256", "", grouproll.Text("sha"))
	}
	switch verb {
	case "roll":
		fs.StringVar(&f.transaction, "transaction", "", grouproll.Text("roll_transaction"))
	case "replace", "remove":
		fs.StringVar(&f.transaction, "transaction", "", grouproll.Text("depart_transaction"))
	case "rollback", "resume", "status", "return", "abandon", "close-lost", "cancel-drain",
		"probe resume", "probe status", "probe abandon", "probe close-lost":
		fs.StringVar(&f.transaction, "transaction", "", grouproll.Text("transaction"))
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			groupEnv.stdout.Write(out.Bytes())
			return f, 0, false
		}
		groupEnv.stderr.Write(out.Bytes())
		return f, 2, false
	}
	if fs.NArg() > 0 {
		return f, groupRefused(grouproll.Refusal{Key: "usage_positional", Args: map[string]string{"arg": fs.Arg(0)}}), false
	}
	// A required flag left out is argparse's usage error: the verb's usage
	// on stderr, status 2. A required flag given empty is refused below, as
	// the script refused it.
	given := map[string]bool{}
	fs.Visit(func(fl *flag.Flag) { given[fl.Name] = true })
	for _, name := range append([]string{"config"}, requiredGroupFlags(verb)...) {
		if !given[name] {
			fs.Usage()
			groupEnv.stderr.Write(out.Bytes())
			return f, 2, false
		}
	}
	if f.config == "" {
		return f, groupRefused(grouproll.Refusal{Key: "config_required"}), false
	}
	fs.Visit(func(fl *flag.Flag) { f.transactionSet = f.transactionSet || fl.Name == "transaction" })
	if err := checkGroupArgs(verb, f); err != nil {
		return f, groupRefused(err), false
	}
	return f, 0, true
}

// requiredGroupFlags are verb's flags the script's argparse declared
// required=True besides --config, which every verb requires (the probe
// verbs follow their checkGroupArgs needs).
func requiredGroupFlags(verb string) []string {
	switch verb {
	case "plan", "roll":
		return []string{"member", "to-sha256"}
	case "replace", "remove", "probe start":
		return []string{"member"}
	case "rollback", "cancel-drain":
		return []string{"member", "transaction"}
	case "resume", "status", "return", "abandon", "close-lost",
		"probe resume", "probe status", "probe abandon", "probe close-lost":
		return []string{"transaction"}
	}
	return nil
}

// checkGroupArgs refuses a verb's missing or malformed arguments before
// any state, config or provider is touched: a chosen roll transaction id
// the drain and fence verbs could not take (the script's main checked it
// first), and an empty member, artifact or transaction where the verb
// needs one (argparse's required arguments).
func checkGroupArgs(verb string, f groupFlags) error {
	chosen := verb == "roll" || verb == "replace" || verb == "remove"
	if chosen && f.transactionSet && (!grouproll.TX.MatchString(f.transaction) ||
		strings.HasPrefix(f.transaction, "probe-") || strings.HasPrefix(f.transaction, "-")) {
		return grouproll.Refusal{Key: "record"}
	}
	switch verb {
	case "plan", "roll", "rollback", "replace", "remove", "cancel-drain", "probe start":
		if f.member == "" {
			return grouproll.Refusal{Key: "config_invalid"}
		}
	}
	switch verb {
	case "plan", "roll":
		if f.sha == "" {
			return grouproll.Refusal{Key: "config_invalid"}
		}
	}
	switch verb {
	case "rollback", "resume", "status", "return", "abandon", "close-lost", "cancel-drain",
		"probe resume", "probe status", "probe abandon", "probe close-lost":
		if f.transaction == "" {
			return grouproll.Refusal{Key: "record"}
		}
	}
	return nil
}

// attendedBy is the script's attended_by or SUDO_USER or getpass.getuser().
func attendedBy(flagValue string) string {
	if flagValue != "" {
		return flagValue
	}
	for _, k := range []string{"SUDO_USER", "LOGNAME", "USER", "LNAME", "USERNAME"} {
		if v := groupEnv.getenv(k); v != "" {
			return v
		}
	}
	return groupEnv.username()
}

// runSystemGroup runs one carlos system group verb and returns its exit
// status. The order of work is fixed: refuse Windows, root and a carlos
// box; read the flags; resolve the state directory and the shared AWS
// files from the environment; load the config; isolate the environment
// for its profile (before any goroutine starts); then the verb.
func runSystemGroup(verb string, args []string) int {
	// The group's help reads nothing and changes nothing, so it prints
	// anywhere, as root and on a box too: the CLI golden must not depend
	// on the machine it runs on (Astra r1 P1).
	if verb == "" {
		return groupHelp(args)
	}
	if !groupSupported {
		return groupRefused(grouproll.Refusal{Key: "windows"})
	}
	if groupEnv.geteuid() == 0 {
		return groupRefused(grouproll.Refusal{Key: "root_refused"})
	}
	if _, err := os.Lstat(groupEnv.hostEnv); err == nil || groupEnv.username() == "carlos" {
		return groupRefused(grouproll.Refusal{Key: "on_box"})
	}
	if verb == "probe" {
		return groupProbeHelp(args)
	}
	f, rc, ok := parseGroupFlags(verb, args)
	if !ok {
		return rc
	}
	if !groupEnv.terminal() && strings.TrimSpace(f.attendedBy) == "" {
		return groupRefused(grouproll.Refusal{Key: "attended_required"})
	}
	attended := attendedBy(f.attendedBy)
	dir, err := grouproll.ResolveStateDir(groupEnv.getenv)
	if err != nil {
		return groupRefused(err)
	}
	files := groupEnv.sharedFiles()
	c, err := grouproll.LoadConfig(f.config)
	if err != nil {
		return groupRefused(err)
	}
	if err := groupEnv.isolate(c.Profile); err != nil {
		return groupRefused(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if verb == "status" || verb == "probe status" {
		var err error
		if verb == "probe status" {
			err = grouproll.ProbeStatus(dir, c, f.transaction, groupEnv.stdout)
		} else {
			err = grouproll.Status(dir, c, f.transaction, groupEnv.stdout)
		}
		if err != nil {
			return groupRefused(err)
		}
		return 0
	}

	state, err := grouproll.OpenState(dir, c, false)
	if err != nil {
		return groupRefused(err)
	}
	unlock, err := state.Lock()
	if err != nil {
		return groupRefused(err)
	}
	defer unlock()
	p, err := groupEnv.provider(ctx, c, files)
	if err != nil {
		return groupRefused(err)
	}
	e := grouproll.NewEngine(c, p, p, state, time.Now, time.Sleep, groupEnv.stdout, attended)
	e.ConfigPath = f.config
	ok = true
	switch verb {
	case "plan":
		ok, err = e.Plan(ctx, f.member, f.sha)
	case "roll":
		err = e.Roll(ctx, f.member, f.sha, f.transaction)
	case "resume":
		err = e.Resume(ctx, f.transaction)
	case "rollback":
		err = e.Rollback(ctx, f.member, f.transaction)
	case "return":
		err = e.Return(ctx, f.transaction)
	case "abandon":
		err = e.Abandon(ctx, f.transaction)
	case "close-lost":
		err = e.CloseLost(ctx, f.transaction)
	case "replace", "remove":
		err = e.Depart(ctx, f.member, verb, f.transaction)
	case "cancel-drain":
		err = e.CancelDrain(ctx, f.member, f.transaction)
	case "probe start":
		err = e.Probe(ctx, f.member)
	case "probe resume":
		err = e.ProbeResume(ctx, f.transaction)
	case "probe abandon":
		err = e.ProbeAbandon(ctx, f.transaction)
	case "probe close-lost":
		err = e.ProbeCloseLost(ctx, f.transaction)
	default:
		err = grouproll.Refusal{Key: "unsupported"}
	}
	if err != nil {
		if groupExitCode(err) == 130 {
			return 130
		}
		return groupRefused(err)
	}
	if !ok {
		return 1
	}
	return 0
}
