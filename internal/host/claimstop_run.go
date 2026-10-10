package host

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func RunInstanceControl(args []string) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx, err := claimEntryContext(ctx, os.Getenv, openDeployStore)
	if err != nil {
		log.Fatal(err)
	}
	if !hostwrite.Enabled(claimEntryEnv(ctx)) {
		instancectl.RunWithRegistry(args, instanceRegistryHostApp(nil))
		return
	}
	reg, err := openServiceRegistry(filepath.Join(dataDir(), "registry.db"))
	if err != nil {
		log.Fatal(err)
	}
	defer reg.Close()
	ctx = withClaimRuntimeResources(ctx, ClaimRuntimeResources{Mode: "instance-control", Registry: reg, DataDir: dataDir(), OptDir: release.OptDir(), UnitsDir: "/etc/systemd/system"})
	ctx, err = ensureProductionClaimAssembly(ctx)
	if err != nil {
		log.Fatal(err)
	}
	entry, _ := ctx.Value(claimEntryKey{}).(claimEntry)
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := entry.Assembly.Close(cleanup); err != nil {
			log.Printf("instance-control: host claims shutdown: %v", err)
		}
	}()
	startup, finishStartup := context.WithTimeout(ctx, 2*time.Minute)
	defer finishStartup()
	handler, err := NewProductionRootClaimStop(startup)
	if err != nil {
		log.Fatal(err)
	}
	handler, err = WithProductionClaimLaunch(startup, handler)
	if err != nil {
		log.Fatal(err)
	}
	recovery, ok := handler.(interface{ RecoverPending(context.Context) error })
	if !ok {
		log.Fatal(ErrClaimStopUnavailable)
	}
	if err := recovery.RecoverPending(startup); err != nil {
		log.Fatal(err)
	}
	finishStartup()
	fenceDone := make(chan struct{})
	go func() { defer close(fenceDone); runHostFencePass(ctx) }()
	defer func() { cancel(); <-fenceDone }()
	instancectl.RunWithClaim(args, handler, instanceRegistryHostApp(reg))
}

func instanceRegistryHostApp(shared *registry.Registry) func(string) (string, string, error) {
	return func(host string) (string, string, error) {
		reg := shared
		if reg == nil {
			var err error
			reg, err = openServiceRegistryReadOnly(filepath.Join(dataDir(), "registry.db"))
			if err != nil {
				return "", "", err
			}
			defer reg.Close()
		}
		row, err := reg.Get(host)
		if err != nil {
			return "", "", err
		}
		if row == nil {
			return "", "", os.ErrNotExist
		}
		return row.Account, row.App, nil
	}
}
