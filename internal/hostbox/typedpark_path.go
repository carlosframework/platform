package hostbox

import "path/filepath"

func (p TypedParker) ParkedArtifactRoot(a Artifact) (string, error) {
	root := p.ParkedRoots[a.Root]
	if root == "" {
		root = p.ParkedRoot
	}
	if root == "" {
		return "", ErrTypedInventory
	}
	source := p.Roots[a.Root]
	mount := a.Identity.MountPoint
	if !p.CapturePersistent || root != source || mount == "" {
		return root, nil
	}
	if !filepath.IsAbs(mount) || filepath.Clean(mount) != mount {
		return "", ErrTypedInventory
	}
	rel, err := filepath.Rel(source, mount)
	if err != nil {
		return "", ErrTypedInventory
	}
	if managedName(rel) {
		inside, err := filepath.Rel(mount, filepath.Join(source, a.Name))
		if err != nil || !managedName(inside) {
			return "", ErrTypedInventory
		}
		return mount, nil
	}
	ancestor, err := filepath.Rel(mount, source)
	if err != nil || (ancestor != "." && !managedName(ancestor)) {
		return "", ErrTypedInventory
	}
	return root, nil
}
