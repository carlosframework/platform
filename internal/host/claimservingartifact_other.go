//go:build !linux

package host

import "github.com/carlosframework/platform/internal/hostbox"

func checkServingArtifactAbsence(string, servingArtifactDirectory) error {
	return hostbox.ErrUnsupported
}

func servingAgentDirectory(string) (servingArtifactDirectory, error) {
	return servingArtifactDirectory{}, hostbox.ErrUnsupported
}
