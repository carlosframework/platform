// carlos is the CARLOS platform binary: edge, host agent, and operator CLI
// in one artifact, selected by subcommand.
package main

import (
	"fmt"
	"log"
	"os"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/host"
	"github.com/carlosframework/platform/internal/ops"
	"github.com/carlosframework/platform/internal/version"
	"github.com/carlosframework/platform/internal/vet"
)

func main() {
	// Failure is reported through log.Fatal everywhere in this binary, so
	// the logger is where the "this went wrong" colour goes — once, rather
	// than at a few hundred call sites. Off unless stderr is a terminal, so
	// journald and CI logs see exactly what they saw before.
	log.SetOutput(newErrorWriter(os.Stderr))
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	cmd, args := os.Args[1], os.Args[2:]
	switch cmd {
	case "version":
		fmt.Printf("carlos %s\n", version.Build)
	case "edge":
		edge.Run(args)
	case "add":
		runAdd(args)
	case "remove":
		runRemove(args)
	case "route":
		runRoute(args)
	case "instances":
		runInstances(args)
	case "ship":
		runShip(args)
	case "promote":
		runPromote(args)
	case "channels":
		runChannels(args)
	case "rollback":
		runRollback(args)
	case "ledger":
		RunLedger(args)
	case "auth":
		RunAuth(args)
	case "accounts":
		RunAccounts(args)
	case "apps":
		RunApps(args)
	case "env":
		RunEnv(args)
	case "secrets":
		RunSecrets(args)
	case "release-keygen":
		runKeygen(args)
	case "ops":
		ops.Run(args)
	case "status":
		RunStatus(args)
	case "agent":
		host.RunAgent(args)
	case "bootstrap":
		host.RunBootstrap(args)
	case "adopt":
		host.RunAdopt(args)
	case "vet":
		vet.Run(args)
	case "canary":
		log.Fatalf("not implemented: %s", cmd)
	default:
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `usage: carlos <command>

commands:
  version                    print the build id
  edge                       run the mesh front door (router)
  agent                      run edge + activator + release adoption on this host
  add | remove | instances   manage routes (bare "instances" lists THIS
                              box's registry routes; "instances enable"
                              opts an app into instance provisioning —
                              signed-in mode pins it to the account's
                              platform subdomain; "instances
                              create|list|delete" manage instance records
                              through the console API, signed-in only)
  route                      -host <h> | -app <a> [-account <sqid|name|all>]
                              [-channel <c>] [-environment <name>] [-dry-run]:
                              change which release channel and/or named
                              config environment a route follows — at least
                              one of -channel/-environment is required, both
                              may be combined (-account defaults to ops;
                              -app is all-or-nothing and skips
                              platform-minted routes; -channel refuses a
                              version change unless -allow-version-change is
                              passed; -environment refuses a bundle that
                              does not exist yet, and "-" clears to default)
                             -host <h> (-grant | -revoke) <port:n|host-role>:
                              grant or revoke an operator-consented capability
                              for ONE route on THIS box (never -app, never
                              combined with a repoint; 22/80/443 are reserved
                              and ungrantable)
                             -host <h> -hibernate[=false]: hibernate when idle
                              (refused for a route whose release declares the
                              daemon capability)
                             -host <h> -backing <unit|"">: who owns this
                              route's process — a carlos-app@<host> systemd
                              unit, or an exec child of the agent (the
                              migration's one write; grants need unit backing)
  auth                       login | whoami | logout — who this terminal is
                              (headless? don't log in: pass -owner instead)
  accounts                   create | list | migrate — the tenancy primitive
  apps                       create | delete | restore — claim a new app
                              name (console API only, rate limited per
                              address per day; the console form is not),
                              trash an app for 30 days (routes drop
                              everywhere; refused while flagged production),
                              or undo that within the window (no routes come
                              back; carlos add <host> after); delete/restore
                              run signed-in via the console or headless
                              against the bucket (-account-id required
                              headless); no purge here — "Delete now" is
                              console-only
  env                        set | unset | list — plain per-app config vars
  secrets                    set | unset | list | genkey — sealed per-app secrets
  ship | promote | channels  publish and promote releases (-account <sqid|name>)
                              promote climbs the ladder canary -> edge -> beta
                              -> stable; -hotfix is the recorded bypass
  ledger                     append | head | list | publish | blob | verify —
                              the open-ledger primitive (carlos ledger -h for
                              the full usage); every sub but "verify -url"
                              goes through the console API, never bucket
                              credentials — verify -url needs no credentials
                              at all
  release-keygen             mint the deployment's root signing key, or with
                              -scope <rungs> -name <label> [-expires <dur>] a
                              SCOPED key that can only sign those rungs
                              (stable is never delegable; needs the root key
                              in CARLOS_RELEASE_KEY to sign the grant)
  adopt                      run one release-adoption pass (the hourly timer's verb)
  canary                     ship this worktree to an ephemeral canary channel
  bootstrap                  prepare a host (units, dirs, user)
  ops                        litestream | restore-verify
  status                     -dry-run <dir>: fleet status page leak self-check
                              (live publish has no CLI mode; the agent owns it)
  vet                        check an app release against the platform contract`)
}
