package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The cold-standby spec (2026-08-12 HA posture, Part I rung 1): the current
// snapshot at a fixed key a runbook can name, a sidecar describing it, and a
// short tail of prior generations. All under control/ beside control/serial;
// platform boxes write direct S3, so no store-door ACL is involved.
const (
	snapshotKey       = "control/registry-snapshot.db"
	snapshotMetaKey   = "control/registry-snapshot.json"
	snapshotGenPrefix = "control/registry-snapshots/"
	snapshotKeep      = 8
	snapshotStamp     = "20060102T150405Z"
)

type snapshotMeta struct {
	V           int       `json:"v"`
	Box         string    `json:"box"`
	Fingerprint string    `json:"fingerprint"`
	CreatedAt   time.Time `json:"created_at"`
	Bytes       int       `json:"bytes"`
}

// registrySnapshotPass snapshots the registry into the bucket when its
// fingerprint moved since *lastFP. One pass; the loop owns cadence. *lastFP
// is updated only after every write (including pruning) succeeded, so a
// partial failure is retried whole next tick.
func registrySnapshotPass(ctx context.Context, s release.Store, reg *registry.Registry, box string, now time.Time, lastFP *string) error {
	fp, err := reg.Fingerprint()
	if err != nil {
		return fmt.Errorf("snapshot: fingerprint: %w", err)
	}
	if fp == *lastFP {
		return nil
	}

	dir, err := os.MkdirTemp("", "carlos-registry-snapshot")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "registry.db")
	if err := reg.SnapshotTo(file); err != nil {
		return fmt.Errorf("snapshot: vacuum: %w", err)
	}
	body, err := os.ReadFile(file)
	if err != nil {
		return err
	}

	// Generation first (create-only — a stamp collision is a real conflict),
	// then current + sidecar (replace with the CAS-retry recipe
	// usage.UpsertEdgeDay uses), then prune.
	genKey := snapshotGenPrefix + now.UTC().Format(snapshotStamp) + ".db"
	if _, err := s.Put(ctx, genKey, body, ""); err != nil && !errors.Is(err, release.ErrCASConflict) {
		return fmt.Errorf("snapshot: put %s: %w", genKey, err)
	}
	if err := putReplacing(ctx, s, snapshotKey, body); err != nil {
		return err
	}
	meta := snapshotMeta{V: 1, Box: box, Fingerprint: fp, CreatedAt: now.UTC(), Bytes: len(body)}
	metaRaw, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	if err := putReplacing(ctx, s, snapshotMetaKey, metaRaw); err != nil {
		return err
	}

	gens, err := s.List(ctx, snapshotGenPrefix)
	if err != nil {
		return fmt.Errorf("snapshot: list generations: %w", err)
	}
	sort.Strings(gens) // stamps are lexically chronological
	for len(gens) > snapshotKeep {
		if err := s.Delete(ctx, gens[0]); err != nil {
			return fmt.Errorf("snapshot: prune %s: %w", gens[0], err)
		}
		gens = gens[1:]
	}

	*lastFP = fp
	return nil
}

// putReplacing writes key regardless of prior state: create-only when
// absent, etag-replace when present, re-reading on a lost race. Three
// attempts, like usage.UpsertEdgeDay.
func putReplacing(ctx context.Context, s release.Store, key string, body []byte) error {
	for attempt := 0; attempt < 3; attempt++ {
		_, etag, err := s.Get(ctx, key)
		switch {
		case errors.Is(err, os.ErrNotExist):
			etag = ""
		case err != nil:
			return fmt.Errorf("snapshot: get %s: %w", key, err)
		}
		if _, err := s.Put(ctx, key, body, etag); err == nil {
			return nil
		} else if !errors.Is(err, release.ErrCASConflict) {
			return fmt.Errorf("snapshot: put %s: %w", key, err)
		}
	}
	return fmt.Errorf("snapshot: %s: lost CAS race three times", key)
}
