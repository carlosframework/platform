package activator

import (
	"context"
	"errors"
	"os"
	"path/filepath"

	"github.com/carlosframework/platform/internal/controlname"
	"github.com/carlosframework/platform/internal/instancefs"
)

// PurgeSeedEscrow is the import journal's replica cleanup. The caller has
// stopped the import, restored the old route and proved ownership again
// (replicaIsTheImports). Serialize the bucket delete with the publisher too:
// a sweep already committing must finish before the replica is listed.
func (b *ExecBackend) PurgeSeedEscrow(ctx context.Context, host string, deleteReplica func(context.Context, string) error) error {
	root := filepath.Clean(b.DataDir)
	if !controlname.ValidHostShape(host) || !filepath.IsAbs(root) || filepath.Dir(root) == root || deleteReplica == nil {
		return os.ErrInvalid
	}
	if _, err := instancefs.StatDir(root); err != nil {
		return err
	}
	st := b.escrow.state(host)
	st.op.Lock()
	defer st.op.Unlock()
	if b.holdsLease(host) {
		return errors.New("import rollback: host still holds its instance lease")
	}
	if err := deleteReplica(ctx, host); err != nil {
		return err
	}

	// No local evidence is retired until every bucket delete has succeeded.
	// Unlink only these two names, without following a symlink at any level.
	// A failed unlink or sync leaves the journal at cleanup-pending. The
	// next pass proves ownership again and repeats even a partial cleanup.
	dir, err := instancefs.OpenDirBeneath(root, ".escrow")
	if err == nil {
		defer dir.Close()
		for _, suffix := range []string{".json", ".conflict"} {
			if err := removeIfThere(filepath.Join(root, ".escrow"), host+suffix); err != nil {
				return err
			}
		}
		if err := dir.Sync(); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}

	// A subsequent import must start without a publisher, remembered
	// manifest, prep read, file stamps or lease from this one.
	b.escrow.with(func() {
		delete(b.escrow.hosts, host)
		delete(b.escrow.leases, host)
	})
	return nil
}
