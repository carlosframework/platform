//go:build !linux

package host

import (
	"github.com/carlosframework/platform/internal/rootstate"
	"os"
)

func claimPredecessorGroup(string) (rootstate.FileIdentity, bool, error) {
	return rootstate.FileIdentity{}, false, os.ErrPermission
}

func claimUnitBoot() (string, error) { return "", os.ErrPermission }
