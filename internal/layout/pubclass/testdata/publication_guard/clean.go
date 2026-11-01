package host

import (
	"context"
	"encoding/json"
	"os"

	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/instancekey"
	"github.com/carlosframework/platform/internal/layout/pubclass"
	"github.com/carlosframework/platform/internal/release"
)

func zzClean(ctx context.Context, p *hostfiles.Publisher, q *hostfiles.Prepared, root *os.File, host, path string) error {
	x := path
	if c := pubclass.Of(pubclass.Nested, host, host+"/"+x, false); c != pubclass.App {
		return nil
	}
	if err := p.Stage(ctx, x, nil, 0600, false); err != nil {
		return err
	}
	if err := q.Stage(ctx, x, nil, 0600); err != nil {
		return err
	}
	stage := p.Stage
	if err := stage(ctx, x, nil, 0600, false); err != nil {
		return err
	}
	if err := q.StagePlatform(ctx, hostfiles.WakeItem, nil); err != nil {
		return err
	}
	var stager hostfiles.PlatformStager = p
	if err := stager.StagePlatform(ctx, instancekey.AdoptionItem, nil); err != nil {
		return err
	}
	_ = &hostfiles.PlatformRelay{Name: instancekey.AdoptionItem, Stage: p}
	if r, ok := pubclass.SealedPath(pubclass.Nested, host, host+".env"); ok {
		if err := p.StageSealed(ctx, r, nil, nil); err != nil {
			return err
		}
	}
	skip := pubclass.FilesDirSkip(pubclass.Nested, host)
	_, err := hostfiles.SyncDirAt(ctx, p, root, skip)
	return err
}

func zzCleanRefusal(ctx context.Context, p *hostfiles.Publisher, root *os.File, host string) error {
	if err := hostfiles.RefuseSecretsAt(ctx, root, pubclass.Nested, host); err != nil {
		return err
	}
	_, err := hostfiles.Seed(ctx, p, root, hostfiles.WakeState{}, pubclass.FilesDirSkip(pubclass.Nested, host))
	return err
}

func zzCleanLoop(ctx context.Context, p *hostfiles.Publisher, host string, paths []string) error {
	for _, x := range paths {
		if pubclass.Of(pubclass.Nested, host, host+"/"+x, false) != pubclass.App {
			continue
		}
		if err := p.Stage(ctx, x, nil, 0600, false); err != nil {
			return err
		}
	}
	return nil
}

func zzCleanRun(ctx context.Context, p *hostfiles.Publisher, host, dir string) error {
	return hostfiles.Run(ctx, p, dir, hostfiles.Options{Skip: pubclass.FilesDirSkip(pubclass.Nested, host)})
}

func zzCleanOtherCalls(ctx context.Context, p *hostfiles.Publisher, root *os.File, host, dir string) error {
	skip := pubclass.FilesDirSkip(pubclass.Nested, host)
	if _, err := hostfiles.SyncDir(ctx, p, dir, skip); err != nil {
		return err
	}
	if _, _, err := hostfiles.Publish(ctx, nil, "files/0/", dir, skip); err != nil {
		return err
	}
	stage := (*hostfiles.Publisher).StagePlatform
	return stage(p, ctx, hostfiles.WakeItem, nil)
}

func zzCleanBreak(ctx context.Context, p *hostfiles.Publisher, host string, paths []string) error {
	for _, x := range paths {
		if pubclass.Of(pubclass.Nested, host, host+"/"+x, false) != pubclass.App {
			break
		}
		if err := p.Stage(ctx, x, nil, 0600, false); err != nil {
			return err
		}
	}
	return nil
}

func zzCleanInventoryPath(ctx context.Context, p *hostfiles.Prepared, host, path string) error {
	x := path
	if pubclass.Of(pubclass.Nested, host, host+"/"+x, false) != pubclass.App {
		return nil
	}
	return p.Stage(ctx, x, nil, 0600)
}

func zzCleanBaselines(ctx context.Context, s release.Store, prefix string, base hostfiles.Manifest, body []byte, etag string) error {
	if _, err := hostfiles.NewFromCopy(s, prefix, base, nil); err != nil {
		return err
	}
	if _, err := hostfiles.CopyManifest(ctx, s, prefix, prefix+"next/", 0, nil); err != nil {
		return err
	}
	if _, err := hostfiles.OpenForSeed(ctx, s, prefix); err != nil {
		return err
	}
	_, err := hostfiles.OpenAtForSeed(s, prefix, body, etag)
	return err
}

func zzCleanManifest(ctx context.Context, s release.Store, prefix string, m hostfiles.Manifest) error {
	key := hostfiles.ManifestKey(prefix)
	if err := hostfiles.RefuseRawSecretBaseline(prefix, m); err != nil {
		return err
	}
	body, err := json.Marshal(m)
	if err != nil {
		return err
	}
	return release.CreateExact(ctx, s, key, body)
}

func zzCleanManifestRead(ctx context.Context, s release.Store, prefix string) ([]byte, error) {
	key := hostfiles.ManifestKey(prefix)
	body, _, err := s.Get(ctx, key)
	return body, err
}

func zzCleanManifestPut(ctx context.Context, s release.Store, prefix string, m hostfiles.Manifest) error {
	if err := hostfiles.RefuseRawSecretBaseline(prefix, m); err != nil {
		return err
	}
	body, err := json.Marshal(m)
	if err != nil {
		return err
	}
	_, err = s.Put(ctx, hostfiles.ManifestKey(prefix), body, "")
	return err
}
