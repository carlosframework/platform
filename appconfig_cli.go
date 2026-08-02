// The `carlos env` and `carlos secrets` verbs: per-app config, backed by
// internal/appconfig. Dispatch shape mirrors RunAccounts/RunAuth (accounts.go,
// auth.go) — a flat switch on the first arg.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/carlosframework/platform/internal/appconfig"
)

const envUsage = `usage: carlos env <command>

commands:
  set   -app <a> KEY=value [KEY2=value2 ...]   set one or more plain config vars
  unset -app <a> KEY [KEY2 ...]                remove config vars
  list  -app <a>                               list an app's config vars
`

// RunEnv is the `carlos env` verb.
func RunEnv(args []string) {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, envUsage)
		os.Exit(1)
	}
	switch args[0] {
	case "set":
		runEnvSet(args[1:])
	case "unset":
		runEnvUnset(args[1:])
	case "list":
		runEnvList(args[1:])
	default:
		fmt.Fprint(os.Stderr, envUsage)
		os.Exit(1)
	}
}

// parseKV turns ["KEY=value", "KEY2=value2"] into a map, refusing anything
// without an "=" or with an empty key. Shared by `env set` and `secrets set`.
func parseKV(args []string) (map[string]string, error) {
	if len(args) == 0 {
		return nil, fmt.Errorf("at least one KEY=value pair is required")
	}
	out := map[string]string{}
	for _, a := range args {
		k, v, ok := strings.Cut(a, "=")
		if !ok || k == "" {
			return nil, fmt.Errorf("invalid KEY=value pair %q", a)
		}
		out[k] = v
	}
	return out, nil
}

func runEnvSet(args []string) {
	fs := flag.NewFlagSet("env set", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	acctOf := accountFlags(fs)
	fs.Parse(args)
	if *app == "" {
		log.Fatal("usage: carlos env set -app <a> KEY=value [KEY2=value2 ...]")
	}
	kv, err := parseKV(fs.Args())
	if err != nil {
		log.Fatalf("env set: %v", err)
	}
	if err := appconfig.SetEnv(context.Background(), openStore(), acctOf(), *app, kv); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("set %d env var(s) for %s\n", len(kv), *app)
}

func runEnvUnset(args []string) {
	fs := flag.NewFlagSet("env unset", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	acctOf := accountFlags(fs)
	fs.Parse(args)
	if *app == "" || fs.NArg() == 0 {
		log.Fatal("usage: carlos env unset -app <a> KEY [KEY2 ...]")
	}
	if err := appconfig.Unset(context.Background(), openStore(), acctOf(), *app, fs.Args()); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("unset %d var(s) for %s\n", fs.NArg(), *app)
}

func runEnvList(args []string) {
	fs := flag.NewFlagSet("env list", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	acctOf := accountFlags(fs)
	fs.Parse(args)
	if *app == "" {
		log.Fatal("usage: carlos env list -app <a>")
	}
	m, err := appconfig.Get(context.Background(), openStore(), acctOf(), *app)
	if err != nil {
		log.Fatal(err)
	}
	var keys []string
	for k, v := range m.Vars {
		if v.Kind == "env" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "KEY\tVALUE")
	for _, k := range keys {
		fmt.Fprintf(w, "%s\t%s\n", k, m.Vars[k].Value)
	}
	w.Flush()
}
