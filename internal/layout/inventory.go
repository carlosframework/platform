package layout

import (
	"errors"
	"fmt"
	"os"
	"sort"

	"github.com/carlosframework/platform/internal/controlname"
	"github.com/carlosframework/platform/internal/layout/pubclass"
	"github.com/carlosframework/platform/internal/provision"
)

// InventoryEntry is one top-level entry of a host's inventory root and the
// classifier's verdict on it.
type InventoryEntry struct {
	Rel   string
	Dir   bool
	Class pubclass.Class
}

// Inventory is §5.3's file inventory: every top-level entry of the host's
// inventory root it owns (nested: every entry of the instance directory;
// flat: every entry of dataDir the longest-host rule gives it), sorted by
// Rel. Flat ownership is the extras scan's own (hostEntries over
// knownHosts), with hosts the box's rows; the host itself is always one.
// A missing directory is an empty inventory. Nothing is opened or
// followed: the listing's own names and types are all it reads.
func Inventory(dataDir, host string, l pubclass.Layout, hosts []string) ([]InventoryEntry, error) {
	if !controlname.ValidHostShape(host) {
		return nil, fmt.Errorf("layout: %q is not a hostname", host)
	}
	if l != pubclass.Flat && l != pubclass.Nested {
		return nil, fmt.Errorf("layout: %s: layout %v is not flat or nested", host, l)
	}
	root := dataDir
	if l == pubclass.Nested {
		root = provision.InstanceDir(dataDir, host)
	}
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("layout: %s: list %s: %w", host, root, err)
	}
	isDir := make(map[string]bool, len(entries))
	var names []string
	for _, e := range entries {
		isDir[e.Name()] = e.IsDir()
		names = append(names, e.Name())
	}
	if l == pubclass.Flat {
		names, _ = hostEntries(entries, host, knownHosts(entries, append([]string{host}, hosts...)), nil)
	}
	sort.Strings(names)
	out := make([]InventoryEntry, 0, len(names))
	for _, name := range names {
		out = append(out, InventoryEntry{Rel: name, Dir: isDir[name], Class: pubclass.Of(l, host, name, isDir[name])})
	}
	return out, nil
}
