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
	if policy.Mode != "unpublished" {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		store, pub, e := openSystemStore(ctx)
		if e == nil {
			e = hostfloor.CheckRemote(ctx, store, pub, d.Bucket, local)
		}
		cancel()
		if e != nil && !hostfloor.Offline(e) {
			log.Fatal(e)
		}
	}
	current := systemBinaryPath(release.OptDir())
	candidate := current
	component := "router"
	switch args[0] {
	case "apply", "recover":
		_, err := os.Stat(filepath.Join(systemRootDir(release.OptDir()), "journal.json"))
		if err == nil {
			candidate = systemPrevPath(release.OptDir())
		} else if !errors.Is(err, os.ErrNotExist) {
			log.Fatal(err)
		}
		mode := args[0]
		args = []string{"system", "apply"}
		if mode == "recover" {
			args = append(args, "--recover")
		}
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
	if err = d.Exec(candidate, runtime.GOOS+"-"+runtime.GOARCH, args, os.Environ(), component); err != nil {
		log.Fatal(err)
	}
}
