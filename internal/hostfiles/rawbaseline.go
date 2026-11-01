package hostfiles

import (
	"context"
	"fmt"
	"log"
	"sort"

	"github.com/carlosframework/platform/internal/layout/pubclass"
	"github.com/carlosframework/platform/internal/release"
)

// ErrRawSecretBaseline refuses inherited plaintext on a parked publisher.
// Historical manifests and their objects are left untouched.
type ErrRawSecretBaseline struct{ Prefix, Item string }

func (e *ErrRawSecretBaseline) Error() string {
	return fmt.Sprintf("%v: the files manifest of %s would carry %s raw; the claim path does not seal", pubclass.ErrSecretPath, e.Prefix, e.Item)
}
func (e *ErrRawSecretBaseline) Unwrap() error { return pubclass.ErrSecretPath }

// RefuseRawSecretBaseline refuses inherited raw items before a parked copy or
// continuation writes anything. It logs the prefix and item for the operator.
// Even a tombstone at a raw secret name is refused, so no such item is inherited.
func RefuseRawSecretBaseline(prefix string, m Manifest) error {
	var raw []string
	for name := range m.Entries {
		if pubclass.IsRawSecretItem(pubclass.FilesDirEntries(), name) {
			raw = append(raw, name)
		}
	}
	for name := range m.Platform {
		if pubclass.IsRawSecretItem(pubclass.PlatformItems(), name) {
			raw = append(raw, name)
		}
	}
	if len(raw) == 0 {
		return nil
	}
	sort.Strings(raw)
	err := &ErrRawSecretBaseline{Prefix: prefix, Item: raw[0]}
	log.Print(err)
	return err
}

func checkedSeedBaseline(p *Publisher, err error) (*Publisher, error) {
	if err != nil {
		return nil, err
	}
	if err := RefuseRawSecretBaseline(p.prefix, p.man); err != nil {
		return nil, err
	}
	return p, nil
}

// OpenForSeed refuses a raw-bearing baseline before any staging can begin.
// Active sealing publishers use Open so they can migrate legacy manifests.
func OpenForSeed(ctx context.Context, s release.Store, prefix string) (*Publisher, error) {
	return checkedSeedBaseline(Open(ctx, s, prefix))
}

// OpenAtForSeed checks the exact bytes and CAS token a prepared replay verified.
func OpenAtForSeed(s release.Store, prefix string, body []byte, etag string) (*Publisher, error) {
	return checkedSeedBaseline(OpenAt(s, prefix, body, etag))
}
