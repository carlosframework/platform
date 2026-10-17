package hostbox

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
)

// CheckMigrationRoots accounts for every managed entry under offline exclusion.
// Only independently retained inventory may classify an installation subtree.
func CheckMigrationRoots(ctx context.Context, roots map[string]string, shared map[string][]string, inventories []StopInventory) error {
	entries := map[string]map[string]StopInventoryEntry{}
	for _, in := range inventories {
		if !in.Complete {
			return ErrTypedInventory
		}
		for _, e := range in.Entries {
			if e.Kind != "path" {
				continue
			}
			if roots[e.ManagedRoot] == "" || !managedName(e.RelativePath) || e.Materialization != "materialized" || e.Device == 0 || e.Inode == 0 {
				return ErrTypedInventory
			}
			if entries[e.ManagedRoot] == nil {
				entries[e.ManagedRoot] = map[string]StopInventoryEntry{}
			}
			if _, ok := entries[e.ManagedRoot][e.RelativePath]; ok {
				return ErrTypedInventory
			}
			entries[e.ManagedRoot][e.RelativePath] = e
		}
	}
	for _, name := range []string{"data", "opt", "units"} {
		root := roots[name]
		if !filepath.IsAbs(root) {
			return ErrTypedInventory
		}
		info, err := os.Lstat(root)
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return ErrTypedInventory
		}
		rules, err := censusRules(shared[name], "migration-census.invalid")
		if err != nil {
			return err
		}
		count := 0
		if err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			count++
			if count > 65536 {
				return ErrTypedInventory
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			if rel == "." {
				return nil
			}
			if e, ok := entries[name][rel]; ok {
				if err := VerifyInventoryIdentity(root, e); err != nil {
					return err
				}

				delete(entries[name], rel)
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if rule, ok := rules[rel]; ok {
				return rule.check(path, d)
			}
			if name == "units" && censusVendorUnitLink(root, path) {
				return nil
			}
			if censusInTree(rules, rel) && (d.IsDir() || d.Type().IsRegular()) {
				return nil
			}
			if d.IsDir() {
				return nil
			}
			return ErrTypedInventory
		}); err != nil {
			return err
		}
		if len(entries[name]) != 0 {
			return ErrTypedInventory
		}
	}
	return nil
}
