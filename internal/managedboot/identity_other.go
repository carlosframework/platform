//go:build !linux

package managedboot

// Managed boxes are linux only; nothing else is one.
func loadIdentity(root string, owner int) (Identity, bool, error) {
	return Identity{}, false, nil
}

func loadKeyStatus(root string, owner int) (string, bool, error) {
	return "", false, nil
}
