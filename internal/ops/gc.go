// carlos ops gc — collect the on-box version store (issue #221, spec
// 2026-08-22-release-gc-design.md §6).
//
// The ambient sweep in the root adopt pass keeps a box flat on its own; this
// verb exists so an operator watching a filling box can SEE what would go
// before it goes (-dry-run), and force the sweep now rather than waiting for
// the hourly timer.
//
// Like `carlos adopt -restart-only`, it needs no release key, no store and no
// network: a box whose credentials have rotted must still be collectable, and
// a box that cannot reach S3 is a box especially likely to be full.
package ops

import (
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func runGC(args []string) {
	fs := flag.NewFlagSet("ops gc", flag.ExitOnError)
	dryRun := fs.Bool("dry-run", false, "list what would be collected and delete nothing")
	grace := fs.Duration("grace", release.DefaultGCGrace, "protect anything staged more recently than this")
	regPath := fs.String("registry", "", "registry database (default <data>/registry.db)")
	data := fs.String("data", "", "data directory holding registry.db (default $CARLOS_DATA_DIR or /data)")
	optDir := fs.String("opt", release.OptDir(), "on-box install root holding versions/ and live/")
	_ = fs.Parse(args)

	rp, err := resolveRegistryPath(*regPath, *data)
	if err != nil {
		log.Fatalf("%v", err)
	}
	reg, err := registry.Open(rp)
	if err != nil {
		log.Fatalf("gc: open registry %s: %v", rp, err)
	}
	defer reg.Close()
	routes, err := reg.List()
	if err != nil {
		log.Fatalf("gc: list routes: %v", err)
	}
	if err := gcReport(os.Stdout, *optDir, routes, time.Now(), *grace, *dryRun); err != nil {
		log.Fatalf("%v", err)
	}
}

// resolveRegistryPath picks the registry the sweep will read its pins from and
// refuses one that does not exist. registry.Open would CREATE a missing
// database, and an empty registry means "nothing is pinned" to a verb whose
// only job is deletion — so a mistyped -registry would quietly widen the
// sweep to every PrevVersion rollback binary not currently symlinked.
func resolveRegistryPath(regPath, data string) (string, error) {
	rp := regPath
	if rp == "" {
		rp = dataDir(data) + "/registry.db"
	}
	if _, err := os.Stat(rp); err != nil {
		return "", fmt.Errorf("gc: no registry at %s", rp)
	}
	return rp, nil
}

// gcReport is the verb's testable core: select, print, and (unless dryRun)
// collect. Selection errors are fatal to the VERB — an operator who typed this
// wants to know it could not answer, which is the opposite of the ambient
// pass's posture, where a failure must never take the adoption pass down.
func gcReport(w io.Writer, optDir string, routes []registry.Route, now time.Time, grace time.Duration, dryRun bool) error {
	cs, err := release.GCEligible(optDir, routes, now, grace)
	if err != nil {
		return err
	}
	if len(cs) == 0 {
		fmt.Fprintf(w, "gc: nothing to collect under %s\n", optDir)
		return nil
	}
	var total int64
	for _, c := range cs {
		total += c.Bytes
		fmt.Fprintf(w, "  %s  %s\n", release.HumanBytes(c.Bytes), c.Path)
	}
	if dryRun {
		fmt.Fprintf(w, "gc: would collect %d file(s), %s — nothing deleted (-dry-run)\n",
			len(cs), release.HumanBytes(total))
		return nil
	}
	freed, errs := release.Collect(optDir, cs)
	for _, e := range errs {
		fmt.Fprintf(w, "%v\n", e)
	}
	fmt.Fprintf(w, "gc: %d file(s) eligible, %s reclaimed, %d error(s)\n", len(cs), release.HumanBytes(freed), len(errs))
	if len(errs) > 0 {
		return fmt.Errorf("gc: %d file(s) could not be collected", len(errs))
	}
	return nil
}
