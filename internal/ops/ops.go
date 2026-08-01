// Package ops is the box-side operations surface — verbs a systemd timer (or
// an operator's shell on the box) runs to keep replication honest. Inspired by
// titogo internal/ops: every verb encodes knowledge that otherwise lives only
// in prose, and prose drifts silently where a command that runs drifts loudly.
package ops

import (
	"flag"
	"fmt"
	"log"
	"os"

	"github.com/carlosframework/platform/internal/registry"
)

const (
	defaultConfigPath = "/etc/litestream.yml"
	defaultDataDir    = "/data"
)

// Run dispatches `carlos ops <verb>`.
func Run(args []string) {
	verb := ""
	if len(args) > 0 {
		verb = args[0]
		args = args[1:]
	}
	switch verb {
	case "litestream":
		runLitestream(args)
	case "restore-verify":
		runRestoreVerify(args)
	case "", "-h", "--help", "help":
		usage()
		if verb == "" {
			os.Exit(2)
		}
	default:
		fmt.Fprintf(os.Stderr, "ops: unknown verb %q\n\n", verb)
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintf(os.Stderr, `carlos ops — box-side operations verbs

  carlos ops litestream      (re)generate the fleet litestream config from the
                             registry + data dir; prints "changed"/"unchanged"
                             so the caller knows whether to restart replication
  carlos ops restore-verify  restore every configured replica from S3 and
                             integrity-check each (run by the daily timer)

No verb for your task? Extend ops in a small PR — never a hand-run sequence
reconstructed from docs.
`)
}

// dataDir resolves the data directory: flag wins, then CARLOS_DATA_DIR, then
// the fleet default.
func dataDir(flagVal string) string {
	if flagVal != "" {
		return flagVal
	}
	if env := os.Getenv("CARLOS_DATA_DIR"); env != "" {
		return env
	}
	return defaultDataDir
}

// runLitestream — regenerate the fleet replication config. Idempotent: run it
// after every `carlos add`/`remove` (or on a timer; a no-op re-run is cheap
// and prints "unchanged"). Databases of hibernating routes are excluded — see
// FleetDBs for Eleven's two-replicators lesson.
func runLitestream(args []string) {
	fs := flag.NewFlagSet("ops litestream", flag.ExitOnError)
	regPath := fs.String("registry", "", "registry database (default <data>/registry.db)")
	data := fs.String("data", "", "data directory holding the fleet's *.db files (default $CARLOS_DATA_DIR or /data)")
	bucket := fs.String("bucket", "", "S3 bucket receiving the replicas (required)")
	prefix := fs.String("prefix", "", "key prefix inside the bucket for this fleet (required)")
	region := fs.String("region", "", "S3 region for the replica stanza")
	out := fs.String("out", defaultConfigPath, "config file to write")
	_ = fs.Parse(args)

	if *bucket == "" || *prefix == "" {
		log.Fatal("litestream: -bucket and -prefix are required")
	}
	dir := dataDir(*data)
	rp := *regPath
	if rp == "" {
		rp = dir + "/registry.db"
	}
	reg, err := registry.Open(rp)
	if err != nil {
		log.Fatalf("litestream: open registry %s: %v", rp, err)
	}
	dbs, err := FleetDBs(reg, dir)
	if err != nil {
		log.Fatalf("litestream: %v", err)
	}
	if len(dbs) == 0 {
		log.Fatalf("litestream: no non-empty *.db files under %s — wrong box?", dir)
	}

	cfg := LitestreamConfig(dbs, *bucket, *prefix, *region)
	wrote, err := writeIfChanged(*out, cfg)
	if err != nil {
		log.Fatalf("litestream: write %s: %v", *out, err)
	}
	fmt.Fprintf(os.Stderr, "litestream: %d databases -> s3://%s/%s/ (%s)\n", len(dbs), *bucket, *prefix, *out)
	// The one contract line on stdout: the calling unit restarts the
	// replicator on "changed" and leaves it alone on "unchanged".
	if wrote {
		fmt.Println("changed")
	} else {
		fmt.Println("unchanged")
	}
}

// runRestoreVerify — restore every database in the generated config from S3
// into a temp dir and prove each opens clean. Exits non-zero on any failure so
// the oneshot unit lands in 'failed' where the fleet sweeps see it.
func runRestoreVerify(args []string) {
	fs := flag.NewFlagSet("ops restore-verify", flag.ExitOnError)
	cfgPath := fs.String("config", defaultConfigPath, "generated litestream config to read the database set from")
	lsBin := fs.String("litestream-bin", "litestream", "litestream binary (pinned release "+litestreamVersion+")")
	_ = fs.Parse(args)

	tmp, err := os.MkdirTemp("", "carlos-restore")
	if err != nil {
		log.Fatalf("restore-verify: %v", err)
	}
	defer os.RemoveAll(tmp)

	if err := RestoreVerify(*lsBin, *cfgPath, tmp); err != nil {
		os.RemoveAll(tmp) // log.Fatal skips the defer
		log.Fatal(err)
	}
}
