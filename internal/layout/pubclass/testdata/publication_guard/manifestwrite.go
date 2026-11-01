package host

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/release"
)

func zzHandWrittenManifest(ctx context.Context, s release.Store, prefix string, body []byte) error {
	return release.CreateExact(ctx, s, hostfiles.ManifestKey(prefix), body)
}

func zzAliasedManifestKey(ctx context.Context, s release.Store, prefix string, body []byte) error {
	key := hostfiles.ManifestKey(prefix)
	_, err := s.Put(ctx, key, body, "")
	return err
}

func zzUncheckedManifest(ctx context.Context, s release.Store, prefix string, m hostfiles.Manifest) error {
	if err := hostfiles.RefuseRawSecretBaseline(prefix, m); err != nil {
		_ = err
	}
	body, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return release.CreateExact(ctx, s, hostfiles.ManifestKey(prefix), body)
}

func zzWrongManifest(ctx context.Context, s release.Store, prefix string, m, other hostfiles.Manifest) error {
	if err := hostfiles.RefuseRawSecretBaseline(prefix, other); err != nil {
		return err
	}
	body, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return release.CreateExact(ctx, s, hostfiles.ManifestKey(prefix), body)
}

func zzMutatedManifest(ctx context.Context, s release.Store, prefix string, m hostfiles.Manifest) error {
	if err := hostfiles.RefuseRawSecretBaseline(prefix, m); err != nil {
		return err
	}
	m.Entries["instance.key"] = hostfiles.Entry{}
	body, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return release.CreateExact(ctx, s, hostfiles.ManifestKey(prefix), body)
}

func zzBranchManifest(ctx context.Context, s release.Store, prefix string, m hostfiles.Manifest, check bool) error {
	if check {
		if err := hostfiles.RefuseRawSecretBaseline(prefix, m); err != nil {
			return err
		}
	}
	body, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return release.CreateExact(ctx, s, hostfiles.ManifestKey(prefix), body)
}

func zzManifestFunctionAlias(ctx context.Context, s release.Store, prefix string, body []byte) error {
	manifestKey := hostfiles.ManifestKey
	return release.CreateExact(ctx, s, manifestKey(prefix), body)
}

func zzAliasedManifestMutation(ctx context.Context, s release.Store, prefix string, m hostfiles.Manifest) error {
	entries := m.Entries
	if err := hostfiles.RefuseRawSecretBaseline(prefix, m); err != nil {
		return err
	}
	entries["instance.key"] = hostfiles.Entry{}
	body, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return release.CreateExact(ctx, s, hostfiles.ManifestKey(prefix), body)
}

func zzFormattedManifestKey(ctx context.Context, s release.Store, prefix string, body []byte) error {
	key := fmt.Sprintf("%s", hostfiles.ManifestKey(prefix))
	return release.CreateExact(ctx, s, key, body)
}
