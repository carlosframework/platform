package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/rootfsimage"
	"github.com/carlosframework/platform/internal/version"
)

// carlos ship --rootfs: a rootfs release (rootfs apps Plan 1), built here
// from an OCI image or a directory into one squashfs image, then shipped
// through the console (API mode) or straight to the bucket (direct mode).

// shipRootfsUsage is the rootfs form of ship's usage (RFS-1-C34).
const shipRootfsUsage = "usage: carlos ship --app <a> --rootfs <image-or-dir> --processes <file.json> [--hibernate] [--jit] [--version <sha>] [--label <one line>] [--notes <text> | --notes-file <file>] [--swap hold] [--account <sqid-or-name>] [--account-id <sqid>] [--console <origin>]\n       carlos ship --rootfs <image-or-dir> --processes <file.json> [--hibernate] [--jit] --check [--env KEY=VALUE ...]"

// shipEnvFlagHelp is --env's help (RFS-4-C141).
const shipEnvFlagHelp = "with --check, give every process a variable as KEY=VALUE, such as a placeholder secret. repeat it for more than one"

// shipCheckEnvFlag is --env: repeatable, kept in the order given. Set does
// not validate; parseShipCheckEnv runs the rules once over the whole list.
// nil when the flag was never given.
type shipCheckEnvFlag []string

func (f *shipCheckEnvFlag) String() string { return strings.Join(*f, ",") }

func (f *shipCheckEnvFlag) Set(v string) error {
	*f = append(*f, v)
	return nil
}

// shipCheckOwnVars are the variables the check sets itself, as a box would,
// which --env cannot set (RFS-4-C143).
var shipCheckOwnVars = []string{"CARLOS_SOCKET", "CARLOS_DB", "CARLOS_HOST", "CARLOS_REGION"}

// parseShipCheckEnv is --env's whole rule set, run at the flag before the
// runtime is asked for anything. Each argument is split at its first =: KEY
// before it, VALUE after it, which may be empty or hold more = and newlines.
// A later argument with the same KEY replaces an earlier one. nil when none
// were given.
func parseShipCheckEnv(args []string) (map[string]string, error) {
	var env map[string]string
	for _, a := range args {
		k, v, ok := strings.Cut(a, "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("--env takes KEY=VALUE, and %s has no =", a)
		}
		if slices.Contains(shipCheckOwnVars, k) {
			return nil, fmt.Errorf("--env cannot set %s: the check sets it, as a box would", k)
		}
		if env == nil {
			env = map[string]string{}
		}
		env[k] = v
	}
	return env, nil
}

// shipEnvRefusal is --env's refusal, before anything else happens: with
// anything but --check it is refused (RFS-4-C144), and its values meet
// parseShipCheckEnv.
func shipEnvRefusal(fs *flag.FlagSet, check bool, args []string) (map[string]string, error) {
	if !flagWasSet(fs, "env") {
		return nil, nil
	}
	if !check {
		return nil, errors.New("--env works only with --check")
	}
	return parseShipCheckEnv(args)
}

// shipRootfsOnlyFlags are the flags that mean something only with --rootfs,
// in the order their refusal names them (RFS-1-C38). --jit is not one: a
// binary release takes it too (#405).
var shipRootfsOnlyFlags = []string{"check", "hibernate", "processes"}

// shipRootfsExcludedFlags are ship's binary and static flags, which a
// rootfs release has no use for, in the order their refusal names them
// (RFS-1-C35).
var shipRootfsExcludedFlags = []string{"kind", "target", "capabilities", "program-change", "mail"}

// shipCheckExcludedFlags are the flags only a ship uses, which --check
// refuses rather than ignores (RFS-1-C89): a check ships nothing, and a flag
// that seems to take effect but does not would say otherwise.
var shipCheckExcludedFlags = []string{
	"app", "version", "label", "notes", "notes-file", "swap", "assets", "image-sizes",
	"console", "destination", "account", "account-id", "registry",
	"message", "no-prompt",
}

// shipRootfsMaxBytes is the largest image a ship sends (RFS-1-C43). It is
// release.MaxRootfsBytes, the bound WriteSquashfs already writes under, so
// with this value the check never fires for an image this binary built;
// it stays so the bound is stated where the ship decides to send, and a
// test lowers it to prove nothing is sent past it.
var shipRootfsMaxBytes = release.MaxRootfsBytes

// shipRootfsOnlyRefusal refuses a rootfs-only flag given without --rootfs
// (RFS-1-C38). runShip calls it on its binary and static path.
func shipRootfsOnlyRefusal(fs *flag.FlagSet) error {
	for _, name := range shipRootfsOnlyFlags {
		if flagWasSet(fs, name) {
			return fmt.Errorf("--%s works only with --rootfs", name)
		}
	}
	return nil
}

// rootfsShipOpts is one carlos ship --rootfs: the flags runShip parsed,
// then what runShipRootfs resolves from them before anything is built.
type rootfsShipOpts struct {
	src, processesFile           string
	hibernate, jit, check        bool
	stateless                    bool
	checkEnv                     map[string]string // --env, with --check
	app, ver, label, notes, swap string
	notesFile, console           string
	assets                       []string // --assets; nil when not given
	imageSizes                   []int    // --image-sizes; nil when not given
	acctRaw, acctIDRaw           *string
	acctOf                       func() string
	messageFlags                 mutationMessageFlags

	// Resolved by runShipRootfs for --check.
	rt    containerRuntime
	probe string

	// Resolved by runShipRootfs.
	procs    map[string]release.Process
	sess     *apiSession   // API mode
	acct     apiAcct       // API mode
	message  string        // API mode
	st       release.Store // direct mode
	acctName string        // direct mode
}

// builtRootfs is a rootfs image built on this machine: the tree it was
// built from, the processes with the image's config merged in and console
// filled, the squashfs file (empty for a --check build, which writes none)
// and its size, and --jit, carried for the manifest and --check's warning.
type builtRootfs struct {
	tree      *rootfsimage.Tree
	procs     map[string]release.Process
	image     string
	size      int64
	jit       bool
	stateless bool

	// checkEnv is --env: variables the check gives every process, after the
	// process's own env and before the check's own four.
	checkEnv map[string]string
}

var (
	// errRootfsCheckFailed is a --check whose report failed: the report
	// said why, and runShipRootfs exits 1.
	errRootfsCheckFailed = errors.New("ship: the local check failed")
	// errRootfsCheckStopped is a --check ended by a stop signal after it
	// cleaned up: runShipRootfs exits 130, as the stop handler does.
	errRootfsCheckStopped = errors.New("ship: the local check was stopped")
)

// runShipRootfs is runShip's rootfs body. Everything that can exit (the
// flag rules, mode and account resolution, the version mint) runs here,
// before the scratch exists; the build and the ship run in shipRootfsRun,
// which returns its errors so the scratch is removed on every path.
func runShipRootfs(fs *flag.FlagSet, o rootfsShipOpts) {
	for _, name := range shipRootfsExcludedFlags {
		if flagWasSet(fs, name) {
			log.Fatalf("--rootfs cannot be combined with --%s", name)
		}
	}
	if fs.NArg() > 0 {
		log.Fatal("--rootfs takes the image or directory as its value, so leave the other arguments off")
	}
	if o.processesFile == "" {
		log.Fatal("--rootfs needs --processes, a JSON file holding the release's processes")
	}

	// --check runs the image here and ships nothing: it needs no app, no
	// login and no console, and refuses the flags that would name them.
	var sess *apiSession
	if o.check {
		for _, name := range shipCheckExcludedFlags {
			if flagWasSet(fs, name) {
				log.Fatalf("--check ships nothing, so it cannot be combined with --%s", name)
			}
		}
	} else {
		var err error
		if sess, err = resolveMode(o.console); err != nil {
			log.Fatal(err)
		}
		if sess == nil && o.app == "" {
			log.Fatal(shipRootfsUsage)
		}
	}

	procs, err := readProcessesFile(o.processesFile)
	if err != nil {
		log.Fatal(err)
	}
	o.procs = procs
	// One stop lifecycle from here to the end (shipStop): the probe's
	// fetch and cache write, an image export, the build and the ship are
	// all under it.
	stop := newShipStop(context.Background())
	defer stop.close()
	if o.check {
		// Found before the build, so a machine that cannot run the check
		// says so before any time goes into the image.
		if o.rt, err = findContainerRuntime(); err != nil {
			log.Fatal(err)
		}
		if o.probe, err = checkProbeBinary(stop.ctx); err != nil {
			if stop.ctx.Err() != nil {
				os.Exit(130)
			}
			log.Fatal(err)
		}
	} else {
		if o.notes, err = shipNoteText(o.notes, o.notesFile); err != nil {
			log.Fatal(err)
		}
		if err := release.ValidateLabelNotes(o.label, o.notes); err != nil {
			log.Fatal(err)
		}
		if err := validSwapFlag(o.swap); err != nil {
			log.Fatal(err)
		}
		// The binary path's gate, before anything is built or sent.
		if err := checkShipAssets(release.KindRootfs, o.assets, o.imageSizes); err != nil {
			log.Fatal(err)
		}
		if sess != nil {
			if o.message, err = resolveMutationMessage(fs, o.messageFlags); err != nil {
				log.Fatal(err)
			}
			// The banner before the account resolves, as runShip prints it.
			printUsing(stdout, sess)
			o.acct = resolvedAccount(sess, o.acctRaw, o.acctIDRaw)
			o.app = resolvedApp(sess, o.acct, o.app, shipRootfsUsage)
			sess.shipSwap = o.swap
			sess.shipAssets, sess.shipImageSizes = o.assets, o.imageSizes
			o.sess = sess
		} else {
			// Minted now, not after the build: a mint refusal exits.
			o.st = openStore()
			o.acctName = o.acctOf()
			o.ver = mintDirectVersion(o.st, o.acctName, o.app, o.ver)
		}
	}

	err = shipRootfsRun(stop.ctx, o)
	switch {
	case stop.ctx.Err() != nil:
		// A stop signal: the scratch is gone (shipRootfsRun's defer, or the
		// handler's removal) and the exit code is the signal's, whatever
		// the cancelled work reported.
		os.Exit(130)
	case errors.Is(err, errRootfsCheckFailed):
		os.Exit(1)
	case err != nil:
		log.Fatal(err)
	}
}

// shipRootfsRun builds the image in a scratch directory it removes on
// every path, then ships it: through o.sess when set, else to o.st. A
// --check build writes no image and runs the check instead. The scratch is
// registered with the stop lifecycle ctx carries, when it does, so a stop
// signal during the build removes it too.
func shipRootfsRun(ctx context.Context, o rootfsShipOpts) error {
	scratch, err := os.MkdirTemp("", "carlos-rootfs-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)
	stop := shipStopFrom(ctx)
	if stop != nil {
		stop.remove(scratch)
	}

	b, err := buildRootfs(ctx, o.src, o.procs, scratch, !o.check)
	if err != nil {
		return err
	}
	b.stateless = o.stateless
	b.jit = o.jit
	b.checkEnv = o.checkEnv
	if o.check {
		// From here a stop signal cancels the check, which removes its
		// containers, volumes and image before it returns; the defer above
		// then removes the scratch and runShipRootfs exits 130. The handler
		// is disarmed under the same context it would act on, so no signal
		// falls between the two.
		if stop != nil {
			stop.disarm()
		}
		r := runRootfsCheck(ctx, o.rt, b, o.probe, stdout)
		switch {
		case ctx.Err() != nil:
			return errRootfsCheckStopped
		case r.failed:
			return errRootfsCheckFailed
		}
		return nil
	}
	if b.size > shipRootfsMaxBytes {
		return fmt.Errorf("the rootfs image is %s, over the 2 GiB one release can carry. make the image smaller and ship again", humanBytes(&b.size))
	}

	if o.sess != nil {
		res, err := o.sess.shipRootfs(ctx, o.acct, o.app, o.ver, b, o.hibernate, o.label, o.notes, o.message)
		if err != nil {
			return err
		}
		printAPIShipped(o.sess, o.app, res)
		return nil
	}

	m := release.Manifest{
		Schema: 1, App: o.app, Version: o.ver, Kind: release.KindRootfs,
		BuiltBy: "carlos " + version.Build, BuiltAt: shipNow().UTC().Format(time.RFC3339),
		Artifacts: map[string]release.Artifact{release.RootfsArtifactKey: {File: release.RootfsArtifactFile}},
		Processes: b.procs,
		Stateless: o.stateless, Hibernate: o.hibernate,
		JIT:   b.jit,
		Label: o.label,
		Notes: o.notes,
		Swap:  o.swap,
		// nil when --assets was not given: omitempty keeps the bytes as before.
		Assets: shipAssetsBlock(o.assets, o.imageSizes),
	}
	// Refused before a byte is written; ShipSpooled checks again at
	// publication, which is the check that counts.
	if err := release.CheckShipKind(ctx, o.st, o.acctName, &m); err != nil {
		return err
	}
	if err := release.ShipSpooled(ctx, o.st, o.acctName, m, map[string]string{release.RootfsArtifactKey: b.image}); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "%s %s %s (%d artifacts)\n", colorFor(stdout).ok("shipped"), o.app, o.ver, len(m.Artifacts))
	if o.swap == release.DemandHold {
		mutedf(stdout, shipHoldNote)
	}
	return directShipAssetGens(ctx, o.st, o.acctName, o.app, m.Assets)
}

// shipRootfsStopSignals end a rootfs ship early: Ctrl-C, a supervisor's
// SIGTERM and a closed terminal (shipStop handles them). SIGPIPE is left to
// the runtime on purpose: caught, it would also arrive for the upload's
// socket when a console refuses mid-body, and end the ship before the
// console's answer is read.
var shipRootfsStopSignals = []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP}

// readProcessesFile reads --processes: exactly the manifest's processes
// object, decoded strictly (release.DecodeProcesses). Its refusals name the
// file (RFS-1-C39).
func readProcessesFile(path string) (map[string]release.Process, error) {
	raw, err := os.ReadFile(path)
	if err == nil {
		var procs map[string]release.Process
		if procs, err = release.DecodeProcesses(raw); err == nil {
			return procs, nil
		}
	}
	return nil, fmt.Errorf("--processes %s: %w", path, err)
}

// buildRootfs opens src (a path, or a local image name exported with the
// local container runtime: openRootfsSource) and makes it a rootfs release's
// image: the mount points a box needs added, a directory's programs checked
// for arm64, the image's config merged into procs, console filled in for a
// framework it knows (RFS-1-C40), the processes validated, then their
// commands resolved in the image. With write it writes the squashfs image to
// <scratch>/rootfs.squashfs (RFS-1-C42). The tree's spool and any exported
// image are under scratch, which the caller removes.
//
// The order matters: console is filled after the config is merged, so it
// is looked up on the image's PATH, and the processes are validated before
// anything reads a command's first word.
func buildRootfs(ctx context.Context, src string, procs map[string]release.Process, scratch string, write bool) (*builtRootfs, error) {
	t, err := openRootfsSource(ctx, src, scratch)
	if err != nil {
		return nil, err
	}
	if t.Skipped > 0 {
		fmt.Fprintln(stdout, fmt.Sprintf("left out %d device files, sockets and pipes: a rootfs image cannot carry them", t.Skipped))
	}
	if err := rootfsimage.AddMountPoints(t); err != nil {
		return nil, err
	}
	// Only a directory source has no image config: an OCI image always
	// names its architecture (OpenLayout picks arm64 by it).
	if t.Config.Architecture == "" {
		if err := rootfsimage.CheckProgramsArch(t); err != nil {
			return nil, err
		}
	}
	if procs, err = rootfsimage.ApplyImageConfig(procs, t.Config); err != nil {
		return nil, err
	}
	procs, fw := rootfsimage.FillConsole(t, procs)
	if fw != "" {
		fmt.Fprintln(stdout, fmt.Sprintf("filled in console: %s, because this looks like a %s app. declare console in --processes to choose another",
			strings.Join(procs[release.ProcessConsole].Command, " "), fw))
	}
	if err := release.ValidateProcesses(procs); err != nil {
		return nil, err
	}
	if err := rootfsimage.ResolveCommands(t, procs); err != nil {
		return nil, err
	}
	b := &builtRootfs{tree: t, procs: procs}
	if !write {
		return b, nil
	}

	image := filepath.Join(scratch, release.RootfsArtifactFile)
	f, err := os.OpenFile(image, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, err
	}
	st, err := rootfsimage.WriteSquashfs(t, f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, err
	}
	fmt.Fprintln(stdout, fmt.Sprintf("built the rootfs image: %s, %d files.", humanBytes(&st.Bytes), st.Files))
	b.image, b.size = image, st.Bytes
	return b, nil
}
