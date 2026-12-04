package release

import (
	"context"
	"crypto/ed25519"
	"os"

	"github.com/carlosframework/platform/internal/registry"
)

// StageSignedHead stages the head the route's signed channel pointer names
// and returns the pointer and the staged binary manifest. Named-unit
// recovery (internal/host) calls it to restage a unit's head on a box, so
// it is a second entry to the bytes adoptHost stages, and it binds them the
// same way (stagePointerHead): a pointer that carries a digest binds the
// head itself; a digestless pointer binds to the version's signed promotion
// record, and a missing record, an unreadable one, or a manifest that does
// not hash to it refuse the head. Before that binding a bucket writer could
// swap manifest+artifact behind an untouched digestless head and a fresh
// box recovering a named unit staged the swap (hunt H3-M1, H6-M2 sibling
// path). The ratchet's verdict (digest marks, the require flag, the
// watermark) still comes first.
func StageSignedHead(ctx context.Context, s Store, pub ed25519.PublicKey, ratchet *DigestRatchet, optDir string, rt registry.Route) (*ChannelPointer, *Manifest, error) {
	p, err := Channel(ctx, s, pub, rt.Account, rt.App, rt.Channel)
	if err != nil {
		return nil, nil, err
	}
	if err := ratchet.Admit(rt.Account, p); err != nil {
		return nil, nil, err
	}
	m, err := stagePointerHead(ctx, s, pub, optDir, rt.Account, rt.App, p.Version, rt.Host, p.DigestOf(p.Version), stageCheck{})
	if err != nil {
		return nil, nil, err
	}
	if m == nil || m.Kind != "binary" || m.Artifacts[adoptPlatform].SHA256 == "" {
		return nil, nil, os.ErrPermission
	}
	return p, m, nil
}
