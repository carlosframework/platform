//go:build !linux

package host

import (
	"context"
	"crypto/ed25519"
	"github.com/carlosframework/platform/internal/hostwrite"
)

type productionStopControllers struct{}

func (productionStopControllers) VerifiedController(context.Context, int) (string, error) {
	return "", hostwrite.ErrUnavailable
}
func readClaimEvidenceKey(string) (ed25519.PrivateKey, error) { return nil, hostwrite.ErrUnavailable }

func prepareClaimParticipationDirectory(string) error { return hostwrite.ErrUnavailable }
