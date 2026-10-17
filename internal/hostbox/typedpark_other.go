//go:build !linux

package hostbox

import "context"

var ErrTypedParkUnsupported = ErrUnsupported

type TypedParker struct {
	CapturePersistent                         bool
	Roots                                     map[string]string
	ParkedRoots                               map[string]string
	ParkedRoot, Incarnation, Host, Retirement string
}

func (TypedParker) CaptureArtifact(string, string, string, ArtifactKind) (Artifact, error) {
	return Artifact{}, ErrTypedParkUnsupported
}
func (TypedParker) Park(context.Context, string, Artifact) error { return ErrTypedParkUnsupported }

func (TypedParker) VerifyEmptyDirectory(Artifact) error { return ErrTypedParkUnsupported }
