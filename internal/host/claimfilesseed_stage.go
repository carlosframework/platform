package host

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/carlosframework/platform/internal/hostbox"
	"github.com/carlosframework/platform/internal/hostclaim"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/instancefs"
	"github.com/carlosframework/platform/internal/layout/pubclass"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

type filesSeedOperation struct {
	ctx      context.Context
	claims   release.Store
	registry *registry.Registry
	actor    hostbox.Actor
	files    *movesFiles
	selected filesSeedSelection
	bound    servingArtifactIdentity
	stats    hostfiles.SyncStats
}

func (s *filesSeedOperation) reportSkipped(out io.Writer, host string) error {
	for _, path := range s.stats.TooLarge {
		if _, err := fmt.Fprintf(out, "Host %q: skipped file %q: exceeds 64 MiB and will not be restored on a later cold wake.\n", host, path); err != nil {
			return err
		}
	}
	for _, path := range s.stats.NotRegular {
		if _, err := fmt.Fprintf(out, "Host %q: skipped file %q: not a regular file.\n", host, path); err != nil {
			return err
		}
	}
	return nil
}

// The private provider is freshly opened. No live provider or mutex-bearing
// owner is copied or modified. The command binds admission before materializing.
func newFilesSeedProvider(ctx context.Context, source *movesFilesSource, claims release.Store, data lease.VersionedStore, actor hostbox.Actor, reg *registry.Registry, selected filesSeedSelection) (*movesFiles, *filesSeedOperation, error) {
	if ctx == nil || reg == nil || selected.State != "eligible" {
		return nil, nil, hostbox.ErrUnsupported
	}
	opened, err := source.Open(ctx, claims, data, actor)
	if err != nil {
		return nil, nil, err
	}
	f, ok := opened.(*movesFiles)
	if !ok {
		return nil, nil, hostbox.ErrUnsupported
	}
	op := &filesSeedOperation{ctx: ctx, claims: claims, registry: reg, actor: actor, files: f, selected: selected}
	f.Seed = op
	return f, op, nil
}

func (s *filesSeedOperation) admitted(ctx context.Context, o hostclaim.Observed) error {
	if s == nil || s.ctx == nil || s.ctx.Err() != nil || s.bound != (servingArtifactIdentity{}) || s.selected.State != "eligible" {
		return hostbox.ErrChanged
	}
	current, err := servingWriterIdentity(o, s.actor.Box, s.actor.Region)
	if err != nil {
		return err
	}
	old := s.selected.Observation.Claim.Holder
	if current.Host != s.selected.Observation.Host || current.Incarnation != old.Incarnation || current.Location != old.Location || current.Session <= old.Session || current.Generation == old.Generation {
		return hostbox.ErrChanged
	}
	row, err := s.registry.Get(o.Host)
	if err != nil {
		return err
	}
	selected, err := inspectFilesSeed(ctx, s.claims, s.files, o, s.actor, row)
	if err != nil {
		return err
	}
	if selected.State != "eligible" {
		return hostfiles.ErrManifestExists
	}
	s.bound = current
	return nil
}

func (s *filesSeedOperation) check(ctx context.Context, o hostclaim.Observed, in ClaimLaunchInputs) error {
	if s == nil || s.ctx == nil || s.ctx.Err() != nil || in.Empty || in.Prepared || in.Admission.NewGeneration == "" {
		return hostbox.ErrChanged
	}
	current, err := servingWriterIdentity(o, s.actor.Box, s.actor.Region)
	if err != nil || current != s.bound || current.Generation != in.Admission.NewGeneration {
		return hostbox.ErrChanged
	}
	row, err := s.registry.Get(o.Host)
	if err != nil {
		return err
	}
	selected, err := inspectFilesSeed(ctx, s.claims, s.files, o, s.actor, row)
	if err != nil {
		return err
	}
	if selected.State != "eligible" {
		return hostfiles.ErrManifestExists
	}
	_, err = s.files.proveOrigins(ctx, o, in.Admission, current.Location, []string{current.Generation})
	return err
}

func (s *filesSeedOperation) stage(ctx context.Context, o hostclaim.Observed, in ClaimLaunchInputs, work hostwrite.Work, p *hostfiles.Publisher, env claimEnvFile) error {
	if err := s.check(ctx, o, in); err != nil {
		return err
	}
	var root *os.File
	var wake hostfiles.WakeState
	err := work.With(ctx, in.Identity, func() error {
		var err error
		root, err = instancefs.OpenDirBeneath(env.Dir, o.Host)
		if err != nil {
			return err
		}
		wake, err = hostfiles.ExportWake(s.registry, o.Host)
		return err
	})
	if root != nil {
		defer root.Close()
	}
	if err != nil {
		return err
	}
	// The descriptor opened under work.With is fixed for both the refusal
	// and the seed; the closure's output is not reused as a mutable root.
	dir := root
	before, err := dir.Stat()
	if err != nil {
		return err
	}
	// Durability 3a (Task 5): the tree Seed reads, judged whole first
	// through the descriptor it reads from. Any path the classifier does
	// not call App (the trio at the files directory's root) refuses the
	// seed before its first write: this parked path does not seal.
	if err := hostfiles.RefuseSecretsAt(ctx, dir, pubclass.Nested, o.Host); err != nil {
		return fmt.Errorf("files seed of %s: %w", o.Host, err)
	}
	s.stats, err = hostfiles.Seed(ctx, p, dir, wake, pubclass.FilesDirSkip(pubclass.Nested, o.Host))
	if err != nil {
		return err
	}
	return work.With(ctx, in.Identity, func() error {
		fresh, err := instancefs.OpenDirBeneath(env.Dir, o.Host)
		if err != nil {
			return err
		}
		defer fresh.Close()
		after, err := fresh.Stat()
		if err != nil {
			return err
		}
		if !os.SameFile(before, after) {
			return hostbox.ErrChanged
		}
		return nil
	})
}

type filesSeedCheckingStore struct {
	release.Store
	data           lease.VersionedStore
	bucket, prefix string
}

// A successful create needs no readback. On conflict, pin the current object
// version and compare bounded bytes before the publisher may reference it.
func (s filesSeedCheckingStore) Put(ctx context.Context, key string, body []byte, etag string) (string, error) {
	result, err := s.Store.Put(ctx, key, body, etag)
	if !errors.Is(err, release.ErrCASConflict) || etag != "" || !strings.HasPrefix(key, s.prefix+"objects/") {
		return result, err
	}
	versions, e := s.data.ListVersions(ctx, s.bucket, key)
	if e != nil {
		return "", e
	}
	version := ""
	for _, v := range versions {
		if v.Key == key && v.IsLatest {
			if version != "" || v.DeleteMarker || v.VersionID == "" || v.VersionID == "null" {
				return "", hostfiles.ErrSuperseded
			}
			version = v.VersionID
		}
	}
	if version == "" {
		return "", hostfiles.ErrSuperseded
	}
	reader, e := s.data.OpenVersion(ctx, s.bucket, key, version)
	if e != nil {
		return "", e
	}
	actual, e := io.ReadAll(io.LimitReader(reader, int64(len(body))+1))
	e = errors.Join(e, reader.Close())
	if e != nil {
		return "", e
	}
	if !bytes.Equal(actual, body) {
		return "", hostfiles.ErrSuperseded
	}
	return result, err
}
