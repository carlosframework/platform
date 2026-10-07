package hostguard

import (
	"context"
	"os"
	"path/filepath"
	"strings"
)

func (g Guard) PendingFences(ctx context.Context) ([]FenceTarget, error) {
	entries, err := os.ReadDir(filepath.Join(g.DataDir, "hostguard"))
	if err != nil {
		return nil, err
	}
	var out []FenceTarget
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		host := strings.TrimSuffix(entry.Name(), ".json")
		err := g.locked(ctx, host, func(d *recordDir) error {
			r, err := d.read(host)
			if err != nil {
				return err
			}
			if r.ActiveFence == nil {
				return nil
			}
			for _, receipt := range r.FenceJournal {
				if receipt.Target == *r.ActiveFence {
					return nil
				}
			}
			out = append(out, *r.ActiveFence)
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
func (g Guard) ResumeFence(ctx context.Context, target FenceTarget) error {
	return g.locked(ctx, target.Host, func(d *recordDir) error {
		r, err := d.read(target.Host)
		if err != nil {
			return err
		}
		if r.ActiveFence == nil || *r.ActiveFence != target {
			return ErrFenceTarget
		}
		return nil
	})
}

func (g Guard) ExistingFence(ctx context.Context, want FenceTarget) (FenceTarget, error) {
	var found FenceTarget
	err := g.locked(ctx, want.Host, func(d *recordDir) error {
		r, err := d.read(want.Host)
		if err != nil {
			return err
		}
		if r.ActiveFence == nil || !r.ActiveFence.sameAuthority(want) {
			return ErrFenceTarget
		}
		found = *r.ActiveFence
		return nil
	})
	return found, err
}
