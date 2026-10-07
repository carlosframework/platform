package host

import (
	"context"
	"github.com/carlosframework/platform/internal/awsinv"
	"github.com/carlosframework/platform/internal/hostactors"
	"github.com/carlosframework/platform/internal/hostfence"
	"github.com/carlosframework/platform/internal/hostfloor"
	"github.com/carlosframework/platform/internal/release"
	"log"
	"os"
	"strings"
	"time"
)

func runHostFencePass(ctx context.Context) {
	if strings.TrimSpace(os.Getenv("CARLOS_HOST_CLAIM")) == "" || os.Getenv("CARLOS_FLEET") != "" {
		return
	}
	store, pub, err := openSystemStore(ctx)
	if err != nil {
		log.Printf("host fences: %v", err)
		return
	}
	enrollment, err := hostfloor.ReadEnrollment("/etc/carlos/host-actor.json")
	if err != nil {
		log.Printf("host fences: %v", err)
		return
	}
	d := hostactors.Directory{Store: store, PublicKey: pub, Bucket: os.Getenv("CARLOS_DEPLOYMENT_BUCKET")}
	worker := hostfence.TerminationWorker{Enabled: true, Directory: d, Self: hostfence.Worker{Box: enrollment.Box, Enrollment: enrollment.Enrollment}, Reader: awsinv.NewEC2Reader, Now: time.Now}
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()
	for {
		pass, cancel := context.WithTimeout(ctx, 2*time.Minute)
		floor, err := hostfloor.Read(pass, store, pub, d.Bucket)
		if err == nil {
			local, loadErr := floorDisk(release.OptDir())
			if loadErr != nil {
				err = loadErr
			} else {
				_, armed, e := local.Load()
				if e != nil {
					err = e
				} else if armed.Digest != floor.Digest {
					err = hostfloor.ErrFloor
				}
			}
		}
		if err == nil {
			roster, e := d.Read(pass)
			err = e
			if e == nil {
				self := roster.Roster.Boxes[enrollment.Box]
				for ref, box := range roster.Roster.Boxes {
					if ref == enrollment.Box || box.Region != self.Region || box.State == "retired" {
						continue
					}
					if _, fenceErr := worker.Describe(pass, ref); fenceErr != nil {
						log.Printf("host fence %s: awaiting verified termination: %v", ref, fenceErr)
					}
				}
			}
		}
		if err != nil {
			log.Printf("host fence pass: %v", err)
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
