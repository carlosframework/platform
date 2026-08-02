// The `carlos env` and `carlos secrets` verbs: per-app config, backed by
// internal/appconfig. Dispatch shape mirrors RunAccounts/RunAuth (accounts.go,
// auth.go) — a flat switch on the first arg.
package main

import (
	"context"
	"crypto/ecdh"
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
	for i, a := range args {
		k, v, ok := strings.Cut(a, "=")
		if !ok || k == "" {
			// Named by position, never echoed: a mistyped `secrets set`
			// argument IS a secret, and this message lands in stderr and
			// shell scrollback.
			return nil, fmt.Errorf("argument %d is not a KEY=value pair", i+1)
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

const secretsUsage = `usage: carlos secrets <command>

commands:
  set    -app <a> KEY=value [KEY2=value2 ...]   seal and set one or more secrets
  unset  -app <a> KEY [KEY2 ...]                remove secrets
  list   -app <a>                               list a secret's key names only — never values
  genkey                                        mint a CARLOS_SECRETS_KEY/PUBKEY pair
`

// RunSecrets is the `carlos secrets` verb.
func RunSecrets(args []string) {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, secretsUsage)
		os.Exit(1)
	}
	switch args[0] {
	case "set":
		runSecretsSet(args[1:])
	case "unset":
		runSecretsUnset(args[1:])
	case "list":
		runSecretsList(args[1:])
	case "genkey":
		runSecretsGenkey(args[1:])
	default:
		fmt.Fprint(os.Stderr, secretsUsage)
		os.Exit(1)
	}
}

// secretsPubKey reads CARLOS_SECRETS_PUBKEY — distinct from cli.go's
// publicKey()/signingKey(), which are the unrelated release signing pair.
func secretsPubKey() *ecdh.PublicKey {
	k, err := appconfig.ParsePublicKey(os.Getenv("CARLOS_SECRETS_PUBKEY"), "CARLOS_SECRETS_PUBKEY")
	if err != nil {
		log.Fatal(err)
	}
	return k
}

func runSecretsSet(args []string) {
	fs := flag.NewFlagSet("secrets set", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	acctOf := accountFlags(fs)
	fs.Parse(args)
	if *app == "" {
		log.Fatal("usage: carlos secrets set -app <a> KEY=value [KEY2=value2 ...]")
	}
	kv, err := parseKV(fs.Args())
	if err != nil {
		log.Fatalf("secrets set: %v", err)
	}
	pub := secretsPubKey()
	sealed := make(map[string]string, len(kv))
	for k, v := range kv {
		// Validate here, while the plaintext is still in hand — after Seal
		// the value is opaque forever (`secrets list` never shows values), so
		// a bad one would only surface as a render failure in the hourly
		// adopt log, stalling the app's entire config with nothing for the
		// operator to inspect.
		if err := appconfig.ValidVarValue(v); err != nil {
			log.Fatalf("secrets set: %s: %v", k, err)
		}
		env, err := appconfig.Seal(pub, []byte(v))
		if err != nil {
			log.Fatalf("seal %s: %v", k, err)
		}
		sealed[k] = env
	}
	if err := appconfig.SetSecret(context.Background(), openStore(), acctOf(), *app, sealed); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("set %d secret(s) for %s\n", len(kv), *app)
}

func runSecretsUnset(args []string) {
	fs := flag.NewFlagSet("secrets unset", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	acctOf := accountFlags(fs)
	fs.Parse(args)
	if *app == "" || fs.NArg() == 0 {
		log.Fatal("usage: carlos secrets unset -app <a> KEY [KEY2 ...]")
	}
	if err := appconfig.Unset(context.Background(), openStore(), acctOf(), *app, fs.Args()); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("unset %d secret(s) for %s\n", fs.NArg(), *app)
}

func runSecretsList(args []string) {
	fs := flag.NewFlagSet("secrets list", flag.ExitOnError)
	app := fs.String("app", "", "app name")
	acctOf := accountFlags(fs)
	fs.Parse(args)
	if *app == "" {
		log.Fatal("usage: carlos secrets list -app <a>")
	}
	m, err := appconfig.Get(context.Background(), openStore(), acctOf(), *app)
	if err != nil {
		log.Fatal(err)
	}
	var keys []string
	for k, v := range m.Vars {
		if v.Kind == "secret" {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Println(k)
	}
}

func runSecretsGenkey(args []string) {
	priv, pub, err := appconfig.GenerateKey()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("CARLOS_SECRETS_KEY=%s\nCARLOS_SECRETS_PUBKEY=%s\n", priv, pub)
	fmt.Fprintln(os.Stderr, "store the KEY in your secret manager and in every host's host.env; "+
		"the PUBKEY can be held widely — it only encrypts")
	fmt.Fprintln(os.Stderr, "note: config sync currently reaches unit-backed routes (carlos-app@) only; "+
		"exec-backed routes keep their hand-staged env files")
}
