//go:build !linux

package managedboot

import (
	"crypto/ed25519"
	"errors"
)

// Managed boxes are linux only; loadIdentity never reports one elsewhere,
// so these are unreachable after admissionIdentity and RootAdmissionAs.
func rootAdmitted(root string, owner RootOwner, id Identity, pub ed25519.PublicKey) (bool, error) {
	return false, errors.New("managedboot: root admission is linux only")
}

func commitAdmission(root string, wire []byte, owner RootOwner, id Identity, pub ed25519.PublicKey) error {
	return errors.New("managedboot: root admission is linux only")
}
