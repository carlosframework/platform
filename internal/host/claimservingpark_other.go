//go:build !linux

package host

import (
	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/rootstate"
)

type servingParkFS struct{}

func newServingParkFS(string, rootstate.Store) *servingParkFS { return &servingParkFS{} }
func (*servingParkFS) Capture(servingParkAuthorization) (servingParkSource, error) {
	return servingParkSource{}, hostbox.ErrUnsupported
}
func (*servingParkFS) Prepare(*servingParkRecord, func() error) error { return hostbox.ErrUnsupported }
func (*servingParkFS) Move(*servingParkRecord, func() error) error    { return hostbox.ErrUnsupported }
func (*servingParkFS) Delete(*servingParkRecord, func() error) error  { return hostbox.ErrUnsupported }

func (*servingParkFS) CheckParked(*servingParkRecord) error { return hostbox.ErrUnsupported }

func newServingParkAuthority(ClaimRootHTTP, rootstate.Store, servingEmptyAuthority) (servingParkAuthority, error) {
	return nil, hostbox.ErrUnsupported
}

func claimServingRoom(string) error { return hostbox.ErrUnsupported }
