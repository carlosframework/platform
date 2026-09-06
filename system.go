package main

import (
	"fmt"
	"log"
	"os"

	"github.com/carlosframework/platform/internal/host"
)

// carlos system: what is not an app (spec §0, the console-as-an-app
// dividing line). One component today, the router — the substrate binary.
// `carlos system router update` is the same verb scoped to it, so the
// command Paul named works and a future split needs no new verb.

const systemComponentRouter = "router"

func systemVerb(args []string) (verb string, rest []string, component string) {
	component = systemComponentRouter
	if len(args) > 0 && args[0] == systemComponentRouter {
		args = args[1:]
	}
	if len(args) == 0 {
		return "", nil, component
	}
	switch args[0] {
	case "update", "status", "rollback", "apply", "help", "-h", "--help":
		return args[0], args[1:], component
	}
	return "", args, component
}

func runSystem(args []string) {
	verb, rest, _ := systemVerb(args)
	switch verb {
	case "apply":
		host.RunSystemApply(rest)
	case "update":
		runSystemUpdate(rest)
	case "status":
		runSystemStatus(rest)
	case "rollback":
		runSystemRollback(rest)
	case "help", "-h", "--help":
		systemUsage()
	default:
		if len(args) > 0 && verb == "" {
			fmt.Fprintf(os.Stderr, "system: unknown verb %q\n\n", args[0])
		}
		systemUsage()
		os.Exit(2)
	}
}

func systemUsage() {
	fmt.Fprint(os.Stderr, `usage: carlos system <verb> [flags]
       carlos system router <verb> [flags]

  update    promote a platform release to a channel; every box on it rolls itself
  status    every box: platform, channel, running build, channel target, last apply outcome
  rollback  point a channel back at the release before this one
  apply     (root oneshot behind carlos-system-update.service; not for operators)

The platform is not an app: the console is updated with carlos deploy --app console.
`)
}

// Placeholders until Task 12.
func runSystemUpdate(args []string) { log.Fatal("carlos system update: not yet wired to the console") }
func runSystemStatus(args []string) { log.Fatal("carlos system status: not yet wired to the console") }
func runSystemRollback(args []string) {
	log.Fatal("carlos system rollback: not yet wired to the console")
}
