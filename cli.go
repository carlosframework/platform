// Operator CLI verbs: route management (add/remove/instances) and the
// release pipeline (ship/promote/channels/rollback). Route verbs adapted
// from titogo internal/carlos/cli.go — deliberately thin: a route is a row,
// and starting the process is the agent's job.
package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
	"github.com/carlosframework/platform/internal/version"
)

func dataDir() string {
	if d := os.Getenv("CARLOS_DATA_DIR"); d != "" {
		return d
	}
	return "/data"
}

func defaultRegistry() string { return filepath.Join(dataDir(), "registry.db") }

// reservedSlugs comes from configuration, not a hardcoded list (titogo's
// lesson: its reserved list named Tito features).
func reservedSlugs() map[string]bool {
	out := map[string]bool{}
	for _, s := range strings.Split(os.Getenv("CARLOS_RESERVED_SLUGS"), ",") {
		if s = strings.TrimSpace(s); s != "" {
			out[s] = true
		}
	}
	return out
}

func runAdd(args []string) {
	fs := flag.NewFlagSet("add", flag.ExitOnError)
	reg := fs.String("registry", defaultRegistry(), "registry database")
	app := fs.String("app", "", "app whose releases this route runs")
	acct := fs.String("account", "ops", "account (sqid or name) the app belongs to")
	slug := fs.String("slug", "", "root-domain short name (optional)")
	kind := fs.String("kind", "instance", "instance | service | static")
	socket := fs.String("socket", "", "unix socket upstream")
	addr := fs.String("addr", "", "TCP upstream host:port (whole-app tenants)")
	channel := fs.String("channel", "stable", "release channel to follow")
	hibernate := fs.Bool("hibernate", false, "hibernate when idle")
	statusNamed := fs.Bool("status-named", false, "opt this app into being named on the public status page")
	backing := fs.String("backing", "", `process backing: "" (agent exec child) | "unit" (carlos-app@<host> systemd unit)`)
	dbPath := fs.String("db", "", "instance database path")
	fs.Parse(args)
	if fs.NArg() != 1 {
		log.Fatal("usage: carlos add [flags] <host>")
	}
	host := fs.Arg(0)
	if reservedSlugs()[*slug] {
		log.Fatalf("slug %q is reserved", *slug)
	}
	if *backing != "" && *backing != registry.BackingUnit {
		log.Fatalf("backing %q: want \"\" or %q", *backing, registry.BackingUnit)
	}
	if *socket == "" && *addr == "" && *kind == "instance" {
		if *backing == registry.BackingUnit {
			// The carlos-app@<host>.socket unit's path — enable that unit
			// alongside this route (or use -addr for a TCP-only app).
			*socket = filepath.Join("/run/carlos/apps", host+".sock")
		} else {
			*socket = filepath.Join("/run/carlos", host+".sock")
		}
	}
	// No DB default for unit tenants: their data lives in the unit's
	// StateDirectory (/var/lib/carlos-app/<host>), under a filename the APP
	// chooses (no platform-wide convention the way dataDir/<host>.db is for
	// exec children) — so there is no honest path to default to. -db stays
	// an explicit operator choice there, and ops.FleetDBs (the box-wide
	// litestream unit's config generator) only learns a unit tenant's
	// database path from this flag; leave it unset and that tenant's data
	// is replicated by nobody.
	if *dbPath == "" && *kind == "instance" && *backing != registry.BackingUnit {
		*dbPath = filepath.Join(dataDir(), host+".db")
	}
	// A hibernating unit tenant stops and starts with systemd, not the
	// agent — box-wide litestream (root) is the ONLY thing that can
	// replicate it, so skipping -db here is a genuine data-loss risk
	// (not just a missed nicety) the moment the unit is ever stopped for
	// idleness. Require it. A non-hibernating unit tenant is always running
	// and so has no equivalent forced moment of data being unreachable if
	// unreplicated — -db is still strongly recommended there but stays the
	// operator's call, unenforced.
	if *backing == registry.BackingUnit && *hibernate && *dbPath == "" {
		log.Fatalf("add %s: -backing unit -hibernate requires -db <path> — the box-wide litestream unit can't find a unit tenant's database on its own (see ops.FleetDBs)", host)
	}
	r, err := registry.Open(*reg)
	if err != nil {
		log.Fatal(err)
	}
	// The account is stamped on the row: it is what adopt and the edge build
	// this app's bucket keys from. Reads still fall back to the legacy
	// unqualified keys, so an unmigrated app added here keeps working.
	if err := r.Upsert(registry.Route{
		Host: host, Slug: *slug, Kind: *kind, Socket: *socket, Addr: *addr,
		App: *app, Account: resolveAccount(*reg, *acct),
		Channel: *channel, Hibernate: *hibernate, StatusNamed: *statusNamed, Backing: *backing,
		DBPath: *dbPath, Status: "ready",
	}); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("added %s\n", host)
}

func runRemove(args []string) {
	fs := flag.NewFlagSet("remove", flag.ExitOnError)
	reg := fs.String("registry", defaultRegistry(), "registry database")
	fs.Parse(args)
	if fs.NArg() != 1 {
		log.Fatal("usage: carlos remove <host>")
	}
	r, err := registry.Open(*reg)
	if err != nil {
		log.Fatal(err)
	}
	// Data-safe by contract: stops routing the host, never touches its DB.
	if err := r.Delete(fs.Arg(0)); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("removed %s\n", fs.Arg(0))
}

func runInstances(args []string) {
	fs := flag.NewFlagSet("instances", flag.ExitOnError)
	reg := fs.String("registry", defaultRegistry(), "registry database")
	fs.Parse(args)
	r, err := registry.Open(*reg)
	if err != nil {
		log.Fatal(err)
	}
	routes, err := r.List()
	if err != nil {
		log.Fatal(err)
	}
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "HOST\tAPP\tKIND\tCHANNEL\tSTATUS\tVERSION\tHIB\tBACKING")
	for _, t := range routes {
		hib := ""
		if t.Hibernate {
			hib = "yes"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			t.Host, t.App, t.Kind, t.Channel, t.Status, t.Version, hib, t.Backing)
	}
	w.Flush()
}

// accountFlags registers the -account (and its -registry seam) every app verb
// carries. -account takes a sqid OR a name, resolved against the registry's
// materialized accounts; it defaults to the built-in ops account, so a
// single-tenant deployment never types it. Reads fall back to the legacy
// unqualified keys either way, so an unmigrated app keeps working.
//
// Returns a thunk rather than the value because resolution has to happen
// AFTER fs.Parse — and it opens the registry, which a verb that never uses
// the account should not pay for.
func accountFlags(fs *flag.FlagSet) func() string {
	acct := fs.String("account", "ops", "account (sqid or name) the app belongs to")
	regPath := fs.String("registry", defaultRegistry(), "registry database (resolves -account)")
	return func() string { return resolveAccount(*regPath, *acct) }
}

func openStore() release.Store {
	if b := os.Getenv("CARLOS_DEPLOYMENT_BUCKET"); b != "" {
		s, err := release.NewS3Store(context.Background(), b)
		if err != nil {
			log.Fatal(err)
		}
		return s
	}
	if d := os.Getenv("CARLOS_DEPLOYMENT_DIR"); d != "" {
		return release.NewDirStore(d)
	}
	log.Fatal("set CARLOS_DEPLOYMENT_BUCKET (S3) or CARLOS_DEPLOYMENT_DIR (local)")
	return nil
}

func signingKey() ed25519.PrivateKey {
	k, err := release.ParseSigningKey(os.Getenv("CARLOS_RELEASE_KEY"), "CARLOS_RELEASE_KEY")
	if err != nil {
		log.Fatal(err)
	}
	return k
}

func publicKey() ed25519.PublicKey {
	k, err := release.ParsePublicKey(os.Getenv("CARLOS_RELEASE_PUBKEY"), "CARLOS_RELEASE_PUBKEY")
	if err != nil {
		log.Fatal(err)
	}
	return k
}

func runShip(args []string) {
	fs := flag.NewFlagSet("ship", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	acctOf := accountFlags(fs)
	kind := fs.String("kind", "binary", "binary | static")
	ver := fs.String("version", "", "version (git short sha)")
	target := fs.String("target", "linux-arm64", "GOOS-GOARCH the binary was built for (binary kind, single file)")
	fs.Parse(args)
	if *app == "" || *ver == "" || fs.NArg() == 0 {
		log.Fatal("usage: carlos ship -app <a> -version <sha> [-kind binary|static] <files-or-site-dir>")
	}
	files := map[string][]byte{}
	arts := map[string]release.Artifact{}
	addFile := func(name string, data []byte) {
		files[name] = data
		sum := sha256.Sum256(data)
		arts[name] = release.Artifact{File: name, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(data))}
	}
	if *kind == "static" {
		// A static release is one deterministic artifact: site.tar.gz of the
		// given directory, so re-shipping an unchanged tree is byte-identical.
		if fs.NArg() != 1 {
			log.Fatal("static ship takes exactly one site directory")
		}
		data, err := edge.PackDir(fs.Arg(0))
		if err != nil {
			log.Fatal(err)
		}
		addFile("site.tar.gz", data)
	} else if fs.NArg() == 1 {
		// The adopt pass looks artifacts up by GOOS-GOARCH, so a binary's
		// artifact key is its target, not its build filename (learned live
		// 2026-08-01: a basename-keyed artifact is invisible to every host).
		data, err := os.ReadFile(fs.Arg(0))
		if err != nil {
			log.Fatal(err)
		}
		addFile(*target, data)
	} else {
		// Multiple files: pre-named per target (linux-arm64, linux-amd64, ...).
		for _, path := range fs.Args() {
			data, err := os.ReadFile(path)
			if err != nil {
				log.Fatal(err)
			}
			addFile(filepath.Base(path), data)
		}
	}
	m := release.Manifest{
		Schema: 1, App: *app, Version: *ver, Kind: *kind,
		BuiltBy: "carlos " + version.Build, BuiltAt: time.Now().UTC().Format(time.RFC3339),
		Artifacts: arts,
	}
	if err := release.Ship(context.Background(), openStore(), acctOf(), m, files); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("shipped %s %s (%d artifacts)\n", *app, *ver, len(files))
}

// runPromote points a channel at a shipped version, with the ladder enforced:
// beta is entered from edge and stable from beta, so "it was signed off on
// beta" means something. Canary channels are never refused (the fleet runs on
// them), a repeated command is a no-op success, and -hotfix is the one
// bypass — explicit, so it can be seen.
func runPromote(args []string) {
	fs := flag.NewFlagSet("promote", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	hotfix := fs.Bool("hotfix", false, "bypass the channel ladder (recorded as a hotfix)")
	acctOf := accountFlags(fs)
	fs.Parse(args)
	if *app == "" || fs.NArg() != 2 {
		log.Fatal("usage: carlos promote -app <a> [-hotfix] <version> <channel>")
	}
	version, channel := fs.Arg(0), fs.Arg(1)
	res, err := release.PromoteOnLadder(context.Background(), openStore(), signingKey(),
		acctOf(), *app, channel, version,
		release.PromoteOptions{Hotfix: *hotfix, Actor: promoteActor()})
	if err != nil {
		log.Fatal(err)
	}
	switch {
	case res.NoOp:
		fmt.Printf("%s %s is already on %s — nothing to do\n", *app, version, channel)
	case res.Hotfix:
		fmt.Printf("promoted %s %s -> %s (HOTFIX: ladder bypassed, recorded)\n", *app, version, channel)
	default:
		fmt.Printf("promoted %s %s -> %s\n", *app, version, channel)
	}
}

// promoteActor names who is promoting, for the pointer's audit trail: the
// logged-in console identity when this terminal has one, and otherwise the
// operator's user@host. Never fatal and never blocking — a release verb runs
// from CI as often as from a laptop, and "we don't know who" is a worse
// answer than "someone on this machine", but neither is worth refusing a
// promotion over.
func promoteActor() string {
	if c, err := loggedInCredential(""); err == nil && c.Address != "" {
		return c.Address
	}
	return defaultLabel()
}

func runChannels(args []string) {
	fs := flag.NewFlagSet("channels", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	acctOf := accountFlags(fs)
	fs.Parse(args)
	if *app == "" {
		log.Fatal("usage: carlos channels -app <a> [-account <sqid-or-name>]")
	}
	acct := acctOf()
	s := openStore()
	keys, prefix, _, err := release.ListWithFallback(context.Background(), s,
		release.ChannelsPrefix(acct, *app), release.LegacyChannelsPrefix(*app))
	if err != nil {
		log.Fatal(err)
	}
	pub := publicKey()
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "CHANNEL\tVERSION\tPROMOTED")
	for _, k := range keys {
		name := strings.TrimSuffix(strings.TrimPrefix(k, prefix), ".json")
		cp, err := release.Channel(context.Background(), s, pub, acct, *app, name)
		if err != nil {
			fmt.Fprintf(w, "%s\tERROR: %v\t\n", name, err)
			continue
		}
		fmt.Fprintf(w, "%s\t%s\t%s\n", name, cp.Version, cp.PromotedAt.Format(time.RFC3339))
	}
	w.Flush()
}

func runRollback(args []string) {
	fs := flag.NewFlagSet("rollback", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	acctOf := accountFlags(fs)
	fs.Parse(args)
	if *app == "" || fs.NArg() != 1 {
		log.Fatal("usage: carlos rollback -app <a> <channel>")
	}
	if err := release.Rollback(context.Background(), openStore(), signingKey(), acctOf(), *app, fs.Arg(0)); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("rolled back %s %s\n", *app, fs.Arg(0))
}

func runKeygen(args []string) {
	seed, pub, err := release.GenerateKey()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("CARLOS_RELEASE_KEY=%s\nCARLOS_RELEASE_PUBKEY=%s\n", seed, pub)
	fmt.Fprintln(os.Stderr, "store the KEY in your secret manager; the PUBKEY goes in host config")
}

// statusUsage is shared between "no flag given" and "-h/--help" so an
// operator gets the same explanation either way: this verb only has a
// dry-run mode. The fleet status page's LIVE publish loop (CollectBox ->
// WriteBox on every box, BuildFleet -> PublishFleet on the lease holder)
// runs inside the box agent's own 5-minute tick, not from a one-shot CLI
// invocation — there is deliberately no "carlos status publish" here.
const statusUsage = `usage: carlos status -dry-run <dir>

  -dry-run <dir>  build a throwaway fleet stuffed with fixture secrets
                   (hostnames, a machine id, mid-band fractions), run it
                   through the real CollectBox/WriteBox/BuildFleet/
                   PublishFleet path into <dir>, then read every published
                   object back and fail if any fixture leaked. The self-
                   hoster's "what would I publish?" check, run against a
                   scratch directory before ever pointing this binary at a
                   real bucket.

carlos status has no live mode: the fleet status page is published every 5
minutes by the box agent's own status lease holder (see "carlos agent"),
never by a one-shot CLI invocation.
`

// RunStatus is the "carlos status" verb: dry-run only. Modeled on ops.Run's
// FlagSet shape (main.go's "ops" case), but flatter — status has exactly one
// mode today, so there is no sub-verb dispatch to build out yet.
func RunStatus(args []string) {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	dryRunDir := fs.String("dry-run", "", "build a fixture fleet, publish it into this directory, and verify no leaks")
	fs.Parse(args)

	if *dryRunDir == "" {
		fmt.Fprint(os.Stderr, statusUsage)
		os.Exit(1)
	}
	if err := status.DryRun(*dryRunDir, os.Stdout); err != nil {
		log.Fatal(err)
	}
}
