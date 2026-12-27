package host

import (
	"context"
	"errors"
	"github.com/carlosframework/platform/internal/hostfloor"
	"github.com/carlosframework/platform/internal/release"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
)

func floorDisk(optDir string) (hostfloor.Disk, error) {
	pub, err := release.ParsePublicKey(os.Getenv("CARLOS_RELEASE_PUBKEY"), "CARLOS_RELEASE_PUBKEY")
	if err != nil {
		return hostfloor.Disk{}, err
	}
	bucket := os.Getenv("CARLOS_DEPLOYMENT_BUCKET")
	if bucket == "" {
		return hostfloor.Disk{}, hostfloor.ErrFloor
	}
	return hostfloor.Disk{Dir: filepath.Join(optDir, "system", "guard"), Bucket: bucket, PublicKey: pub}, nil
}
func RunSystemGuardExec(args []string) {
	if len(args) < 1 {
		log.Fatal(hostfloor.ErrFloor)
	}
	d, err := floorDisk(release.OptDir())
	if err != nil {
		log.Fatal(err)
	}
	policy, local, err := d.Load()
	if err != nil {
		log.Fatal(err)
	}
	if args[0] == "recover" {
		held, err := recoverLockHeld(release.OptDir())
		if err != nil {
			log.Fatal(err)
		}
		if held {
			log.Print("system guard-exec recover: an apply holds the lock; it recovers at its own start")
			return
		}
	}
	networkFree := false
	if args[0] == "recover" {
		_, networkFree, err = rootMovesFloorIdentity()
		if err != nil {
			log.Fatal(err)
		}
	}
	if policy.Mode != "unpublished" && !networkFree {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		store, pub, e := openSystemStore(ctx)
		if e == nil {
			e = hostfloor.CheckRemotePolicy(ctx, store, pub, d.Bucket, policy, local)
		}
		cancel()
		if e != nil && !hostfloor.Offline(e) {
			log.Fatal(e)
		}
	}
	current := systemBinaryPath(release.OptDir())
	candidate := current
	component := "router"
	platform := runtime.GOOS + "-" + runtime.GOARCH
	switch args[0] {
	case "apply", "recover":
		err := guardExecRouter(context.Background(), args[0], guardExecRouterBox{
			opt:       release.OptDir(),
			rootMoves: rootMovesFloorIdentity,
			journal:   rootFloorJournalPresent,
			withFloor: withRootFloorGuardCandidate,
			prevAllowed: func(ctx context.Context, prev string) error {
				run := func(ctx context.Context, name string, args ...string) ([]byte, error) {
					ctx, cancel := context.WithTimeout(ctx, systemVersionWait)
					defer cancel()
					out, err := d.Run(ctx, name, platform, args...)
					return []byte(out), err
				}
				if err := proxyPrevAllowed(ctx, prev, productionProxyArmed, run); err != nil {
					return err
				}
				return generationsPrevAllowed(ctx, prev, productionGenerationsRequired, run)
			},
			exec: func(path string, args []string) error { return d.Exec(path, platform, args, os.Environ(), "router") },
			logf: log.Printf,
		})
		if err != nil {
			log.Fatal(err)
		}
		return
	case "console":
		if len(args) < 2 {
			log.Fatal(hostfloor.ErrFloor)
		}
		component = "console"
		candidate = args[1]
		args = args[2:]
	case "edge":
		args = []string{"agent"}
	default:
		log.Fatal(hostfloor.ErrFloor)
	}
	if err = d.Exec(candidate, platform, args, os.Environ(), component); err != nil {
		log.Fatal(err)
	}
}

// guardExecRouterBox is what guardExecRouter needs from the box; the
// production values are RunSystemGuardExec's, tests give their own.
type guardExecRouterBox struct {
	opt       string
	rootMoves func() (rootFloorIdentity, bool, error)
	// journal is rootFloorJournalPresent: the journal through root's
	// checked open, for the floor judge.
	journal   func(opt string) (bool, error)
	withFloor func(ctx context.Context, opt string, id rootFloorIdentity, journal bool, prevAllowed func(context.Context, string) error, effect func(string) error) error
	// prevAllowed is the activation guards on carlos.prev: PROXY
	// protocol's (proxyPrevAllowed), then the storage generations floor's
	// (generationsPrevAllowed): nil, or the first refusal.
	prevAllowed func(ctx context.Context, prev string) error
	exec        func(path string, args []string) error
	logf        func(string, ...any)
}

// guardExecRouter is guard-exec apply and recover: `system apply
// [--recover]` run from carlos.prev while a journal is open, else from the
// current binary. Under a root moves floor the boot judge chooses, with the
// activation guard in its carlos.prev reader; without one, a carlos.prev
// the guard refuses (a box armed for PROXY protocol, a carlos.prev without
// ingress-proxy-v2) is passed over for the current binary, whose own
// recovery then refuses to restore it (edge PPv2 spec §7.3).
func guardExecRouter(ctx context.Context, mode string, b guardExecRouterBox) error {
	current := systemBinaryPath(b.opt)
	candidate := current
	_, err := os.Stat(filepath.Join(systemRootDir(b.opt), "journal.json"))
	if err == nil {
		candidate = systemPrevPath(b.opt)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	args := []string{"system", "apply"}
	if mode == "recover" {
		args = append(args, "--recover")
	}
	allowed := func(ctx context.Context, prev string) error {
		err := b.prevAllowed(ctx, prev)
		if err != nil {
			b.logf("system guard-exec %s: %v; not running it", mode, err)
		}
		return err
	}
	id, required, err := b.rootMoves()
	if err != nil {
		return err
	}
	if required {
		journal, err := b.journal(b.opt)
		if err != nil {
			return err
		}
		return b.withFloor(ctx, b.opt, id, journal, allowed, func(selected string) error {
			return b.exec(selected, args)
		})
	}
	if candidate != current && allowed(ctx, candidate) != nil {
		candidate = current
	}
	return b.exec(candidate, args)
}

// recoverLockHeld reports whether another process holds the apply lock.
// Only root's apply, recover and guard-arm take it, and an apply recovers
// any journal itself at its start, so guard-exec recover leaves the box to
// the holder at once. The edge drop-in Requires= the recover unit, so every
// edge restart inside an apply starts a recover; waiting out
// systemRecoverLockWait there kept the restarted edge down for 30 s (Opus 8b
// review I-2). A missing lock file is a free lock and is not created.
func recoverLockHeld(optDir string) (bool, error) {
	lock, err := os.OpenFile(filepath.Join(systemRootDir(optDir), systemLockFile), os.O_RDWR, 0)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer lock.Close()
	err = flockExclusiveNonblock(lock)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return true, nil
	}
	return false, err
}
