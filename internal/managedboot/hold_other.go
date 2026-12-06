//go:build !linux

package managedboot

import (
	"crypto/ed25519"
	"errors"
)

// Managed boxes are linux only; loadIdentity never reports one elsewhere,
// so a hold is refused before these are reached.
func commitHold(root string, wire []byte, owner RootOwner, id Identity, pub ed25519.PublicKey, rec HoldRecord) (string, error) {
	return "", errors.New("managedboot: the root hold is linux only")
}

func rootHeld(root string, owner RootOwner, id Identity, pub ed25519.PublicKey) (string, bool, error) {
	return "", true, errors.New("managedboot: the root hold is linux only")
}

func readDropIn(root, unit string, owner int) ([]byte, bool, error) {
	return nil, true, errors.New("managedboot: admission drop-ins are linux only")
}

func heldMarkerPresent(root string, owner RootOwner) (bool, error) {
	return true, errors.New("managedboot: the root hold is linux only")
}
