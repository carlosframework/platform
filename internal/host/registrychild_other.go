//go:build !unix

package host

import (
	"errors"
	"github.com/carlosframework/platform/internal/registry"
)

func openRegistryChild(string, int, int) (*registry.Registry, error) {
	return nil, errors.New("registry: privilege-dropped workers require unix")
}

func RunRegistryChild([]string) error {
	return errors.New("registry: privilege-dropped workers require unix")
}

func openRegistryChildReadOnly(string, int, int) (*registry.Registry, error) {
	return nil, errors.New("registry: privilege-dropped workers require unix")
}
