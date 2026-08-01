// The `carlos agent` verb — the single-box role: edge (TLS + host routing) +
// hibernation activator + hourly release adoption composed in one process.
// The composition is new here, but each part is a port: the edge from
// Eleven's router.go, the activator from lchat activator.go, and the adopt
// loop is release.Pass on the cadence of Eleven's updater timer.
package host

import (
	"context"
	"errors"
	"flag"
	"io"
	"log"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// dataDir resolves the fleet data directory (CARLOS_DATA_DIR, default /data).
func dataDir() string {
	if d := os.Getenv("CARLOS_DATA_DIR"); d != "" {
		return d
	}
	return "/data"
}

// RunAgent runs edge + activator + adoption in one process. Flags are exactly
// edge.Run's (-registry, -dev, -http, -https, ...): the args pass through to
// edge.RunWithActivator, which owns the serving loop and blocks until
// SIGTERM/SIGINT.
func RunAgent(args []string) {
	dd := dataDir()
	regPath := peekRegistryPath(args, dd)
	// A second handle on the same registry file the edge opens — the registry
	// is designed for concurrent handles (fresh-connection reads), and this
	// one feeds the activator's due-time index and the adopt loop.
	reg, err := registry.Open(regPath)
	if err != nil {
		log.Fatalf("agent: open registry %s: %v", regPath, err)
	}

	cfg, err := activator.ConfigFromEnv()
	if err != nil {
		log.Fatalf("agent: %v", err)
	}
	var act edge.Activator
	var svc *activator.Service
	if cfg != nil {
		// Exec children and carlos-app@ unit tenants share one state machine;
		// the split backend dispatches per route on Backing. Note the arming
		// gate is still the hibernate bucket env even though unit tenants
		// never touch the bucket — one opt-in switch for the whole activator.
		svc = activator.New(*cfg, &activator.SplitBackend{
			Exec: &activator.ExecBackend{
				Cfg:     *cfg,
				OptDir:  release.OptDir(),
				DataDir: dd,
			},
			Unit: &activator.UnitBackend{OptDir: release.OptDir()},
		}, reg) // the registry satisfies activator.DueStore directly
		svc.Start()
		act = svc
		log.Printf("agent: hibernation activator armed (bucket %s, idle %s)", cfg.Bucket, cfg.Idle)
	}

	go adoptLoop(reg)

	// The same serving loop as `carlos edge`, with the activator injected.
	edge.RunWithActivator(args, act)

	// The edge has drained; take the children down too (they're this process's
	// children — orphaning them would strand their leases until TTL expiry).
	if svc != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		svc.Shutdown(ctx)
	}
}

// peekRegistryPath pre-parses the agent args for -registry (default
// <dataDir>/registry.db) without disturbing them — edge.RunWithActivator does
// the authoritative parse. The set mirrors edge.Run's flags so a full command
// line parses cleanly; an unknown flag just ends the peek early (the edge's
// own ExitOnError parse then reports it properly).
func peekRegistryPath(args []string, dd string) string {
	fs := flag.NewFlagSet("agent", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	regPath := fs.String("registry", filepath.Join(dd, "registry.db"), "")
	fs.String("acme-cache", "", "")
	fs.String("https", "", "")
	fs.String("http", "", "")
	fs.String("fallback", "", "")
	fs.Bool("dev", false, "")
	_ = fs.Parse(args)
	return *regPath
}

// adoptLoop runs a release-adoption pass roughly hourly (plus jitter, so a
// fleet never hits the store in the same second), forever. Missing deployment
// config disables the loop with one log line — an agent with no release store
// is a valid box (routes managed by hand, adopted by the timer unit, or not
// versioned at all).
func adoptLoop(reg *registry.Registry) {
	ctx := context.Background()
	store, err := openDeployStore(ctx)
	if err != nil {
		log.Printf("agent: adopt loop disabled: %v", err)
		return
	}
	pub, err := release.ParsePublicKey(os.Getenv("CARLOS_RELEASE_PUBKEY"), "CARLOS_RELEASE_PUBKEY")
	if err != nil {
		log.Printf("agent: adopt loop disabled: %v", err)
		return
	}
	optDir := release.OptDir()
	log.Printf("agent: adopt loop armed (hourly + jitter)")
	// First pass shortly after boot (Eleven's OnBootSec=5min, compressed —
	// the edge is already up by the time this fires), then hourly + jitter.
	delay := time.Minute
	for {
		time.Sleep(delay)
		delay = time.Hour + rand.N(10*time.Minute)
		if err := release.Pass(ctx, reg, store, pub, optDir, restartRoute); err != nil {
			log.Printf("agent: adopt pass: %v", err)
		}
	}
}

// restartRoute cycles a route's process onto its freshly-repointed live
// symlink. Only systemd-managed routes need anything done here: hibernating
// hosts never reach this (release.Pass gives them the symlink-only path), and
// an awake activator child is converged by the sweep's ConvergeDecision — so
// for those returning nil is the signal. For unit-managed hosts, try-restart
// cycles the unit iff it's running, best-effort: a missing or stopped unit is
// not this pass's problem, and must not poison the build for other hosts.
func restartRoute(host string) error {
	out, err := exec.Command("systemctl", "try-restart", activator.UnitName(host)).CombinedOutput()
	if err != nil {
		log.Printf("adopt: try-restart carlos-app@%s: %v: %s (continuing)", host, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// openDeployStore opens the release store the box adopts from:
// CARLOS_DEPLOYMENT_BUCKET (S3) or CARLOS_DEPLOYMENT_DIR (a directory —
// tests and single-box no-AWS deployments). Mirrors cli.go's openStore, but
// returns the error instead of dying: the agent degrades, the CLI exits.
func openDeployStore(ctx context.Context) (release.Store, error) {
	if b := os.Getenv("CARLOS_DEPLOYMENT_BUCKET"); b != "" {
		return release.NewS3Store(ctx, b)
	}
	if d := os.Getenv("CARLOS_DEPLOYMENT_DIR"); d != "" {
		return release.NewDirStore(d), nil
	}
	return nil, errors.New("neither CARLOS_DEPLOYMENT_BUCKET nor CARLOS_DEPLOYMENT_DIR is set")
}

// RunAdopt is the `carlos adopt` verb: one immediate adoption pass — the
// carlos-adopt.timer unit's ExecStart, and an operator's "converge now".
func RunAdopt(args []string) {
	fs := flag.NewFlagSet("adopt", flag.ExitOnError)
	regPath := fs.String("registry", filepath.Join(dataDir(), "registry.db"), "registry database")
	_ = fs.Parse(args)
	reg, err := registry.Open(*regPath)
	if err != nil {
		log.Fatalf("adopt: open registry %s: %v", *regPath, err)
	}
	ctx := context.Background()
	store, err := openDeployStore(ctx)
	if err != nil {
		log.Fatalf("adopt: %v", err)
	}
	pub, err := release.ParsePublicKey(os.Getenv("CARLOS_RELEASE_PUBKEY"), "CARLOS_RELEASE_PUBKEY")
	if err != nil {
		log.Fatalf("adopt: %v", err)
	}
	if err := release.Pass(ctx, reg, store, pub, release.OptDir(), restartRoute); err != nil {
		log.Fatalf("adopt: %v", err)
	}
}
