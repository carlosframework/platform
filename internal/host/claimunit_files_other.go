//go:build !linux

package host

import (
	"github.com/carlosframework/platform/internal/rootstate"
	"os"
)

type claimUnitFiles struct{ dir string }

func (claimUnitFiles) read(string) ([]byte, rootstate.FileIdentity, error) {
	return nil, rootstate.FileIdentity{}, os.ErrPermission
}
func (claimUnitFiles) create(string, []byte) error                          { return os.ErrPermission }
func (claimUnitFiles) replace(string, rootstate.FileIdentity, []byte) error { return os.ErrPermission }

func projectClaimBoundSocket(claimUnitShape) error { return os.ErrPermission }
