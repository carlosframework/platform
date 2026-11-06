package host

import (
	"context"
	"errors"
	"io"
	"path/filepath"

	"github.com/carlosframework/platform/internal/democlaim"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

func (w *demoWorker) wireDemoClaimSnapshot(root *instancectl.Client, dataDir string) {
	if root == nil || !filepath.IsAbs(dataDir) {
		return
	}
	w.claimFreeze = root.FreezeDemo
	w.claimSnapshot = func(ctx context.Context, work democlaim.Work, rt registry.Route) (demoClaimSnapshot, error) {
		if ctx.Err() != nil || w.claimActivator == nil || !w.claimActivator.Quiesced(work.Demo.Host) || w.claimActivator.StopUncertain(work.Demo.Host) || !rt.Provisioned || rt.Host != work.Demo.Host || rt.DemoID != work.Demo.ID || rt.DemoHost != work.Demo.Host || rt.DemoLifetime != work.Demo.Lifetime || rt.DemoExpiresAt != work.Demo.ExpiresAt || rt.Account != work.Account || rt.App != work.App || rt.FleetBox != work.Box || rt.Region != "fleet/"+work.Fleet || rt.Status != "moving" || rt.HoldOp != "demo-claim/"+work.ID {
			return demoClaimSnapshot{}, democlaim.ErrSnapshot
		}
		// Demo durability supports the nested layout only. Even a registry DBPath
		// cannot select another host's files or an agent credential.
		path := provision.NestedDBPath(dataDir, rt.Host)
		if rt.DBPath != path {
			return demoClaimSnapshot{}, democlaim.ErrSnapshot
		}
		source, err := democlaim.OpenSource(filepath.Dir(path), filepath.Base(path))
		if err != nil {
			return demoClaimSnapshot{}, err
		}
		var wal io.Reader
		if source.WAL != nil {
			wal = source.WAL
		}
		body, err := root.SnapshotDemo(ctx, work.Demo, work.ID, source.DB, source.DBBytes, wal, source.WALBytes)
		err = errors.Join(err, source.VerifyUnchanged(), source.Close())
		if err != nil {
			if body != nil {
				err = errors.Join(err, body.Close())
			}
			return demoClaimSnapshot{}, err
		}
		metadata, ok := body.(interface{ SnapshotMetadata() democlaim.Snapshot })
		if !ok {
			body.Close()
			return demoClaimSnapshot{}, democlaim.ErrSnapshot
		}
		snapshot := metadata.SnapshotMetadata()
		return demoClaimSnapshot{Body: body, Bytes: snapshot.Bytes, SHA256: snapshot.SHA256}, nil
	}
}
