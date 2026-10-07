package console

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/carlosframework/platform/internal/hostactors"
	"github.com/carlosframework/platform/internal/hostfloor"
	"github.com/carlosframework/platform/internal/release"
	"os"
	"strings"
	"time"
)

func (s *Server) reserveHostUpdate(ctx context.Context, rel *release.SystemRelease, channel, mode string, options release.SystemPromoteOptions, expectedETag ...string) (string, error) {
	pub := release.RootSigner(s.cfg.Key).RootPublicKey()
	floor, err := hostfloor.Read(ctx, s.cfg.Releases, pub, s.cfg.Bucket)
	if errors.Is(err, os.ErrNotExist) {
		// Legacy mode only when BOTH the floor and its authorization are
		// absent; any incomplete pair is an unfinished publication, never
		// the old deployment mode (review round 4).
		for _, key := range []string{hostfloor.Key, hostfloor.AuthKey} {
			if _, _, e := s.cfg.Releases.Get(ctx, key); !errors.Is(e, os.ErrNotExist) {
				return "", hostfloor.ErrFloor
			}
		}
		return "", nil
	}
	if err != nil {
		return "", err
	}
	tag := strings.TrimPrefix(rel.Source, "release:")
	if rel.ReleaseTag != "" {
		tag = rel.ReleaseTag
	}
	if rel.Source == "file" {
		keys, e := s.cfg.Releases.List(ctx, "control/system/router/releases/")
		if e != nil {
			return "", e
		}
		tag = ""
		for _, key := range keys {
			raw, _, e := s.cfg.Releases.Get(ctx, key)
			if e != nil {
				return "", e
			}
			identity, e := release.VerifySystemIdentity(pub, raw)
			if e != nil {
				return "", e
			}
			if identity.Current.Version != rel.Version {
				continue
			}
			matches := true
			for platform, artifact := range rel.Artifacts {
				if identity.Current.Artifacts[platform] != artifact {
					matches = false
				}
			}
			if matches {
				if tag != "" && tag != identity.Current.ReleaseTag {
					return "", hostfloor.ErrFloor
				}
				tag = identity.Current.ReleaseTag
			}
		}
	}
	approved, err := release.GetSystemIdentity(ctx, s.cfg.Releases, pub, tag)
	if err != nil {
		return "", err
	}
	if approved.Current.Version != rel.Version {
		return "", hostfloor.ErrFloor
	}
	for platform, artifact := range rel.Artifacts {
		if approved.Current.Artifacts[platform] != artifact {
			return "", hostfloor.ErrFloor
		}
	}
	rel.ReleaseTag = approved.Current.ReleaseTag
	rel.MovesProtocol = approved.Current.MovesProtocol
	rel.ConsoleArtifacts = approved.Current.ConsoleArtifacts
	d := hostactors.Directory{Store: s.cfg.Releases, PublicKey: pub, Bucket: s.cfg.Bucket}
	o, err := d.Read(ctx)
	if err != nil {
		return "", err
	}
	requestRelease := *rel
	requestRelease.ReleasedAt = time.Time{}
	request, err := json.Marshal(struct {
		Channel string
		Mode    string
		Release release.SystemRelease
		Spread  time.Duration
	}{channel, mode, requestRelease, options.Spread})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(request)
	requestID := hex.EncodeToString(digest[:])
	for id, existing := range o.Roster.Activations {
		if existing.Publication == nil || existing.Publication.Channel != channel {
			continue
		}
		if existing.RequestSHA256 != requestID || existing.FloorSHA256 != floor.Digest {
			return "", hostactors.ErrRoster
		}
		if _, err := existing.Publication.Verify(pub); err != nil {
			return "", err
		}
		return id, nil
	}
	var nonce [16]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		return "", err
	}
	id := hex.EncodeToString(nonce[:])
	var publication release.SystemPublication
	if mode == "rollback" {
		publication, err = release.PrepareSystemRollback(ctx, s.cfg.Releases, release.RootSigner(s.cfg.Key), "router", channel, options.Actor, id, expectedETag...)
	} else {
		publication, err = release.PrepareSystemPromotion(ctx, s.cfg.Releases, release.RootSigner(s.cfg.Key), "router", channel, *rel, options, id)
	}
	if err != nil {
		return "", err
	}
	h := hostactors.Reservation{Publication: &publication, RequestSHA256: requestID, UpdateMode: mode, ID: id, FloorSHA256: floor.Digest, Actors: map[string]string{}, Releases: map[string]hostactors.Report{}, Hashes: map[string][]string{}}
	e := hostactors.ExactEvidence{PublicKey: d.PublicKey, Store: s.cfg.Releases, Boxes: d.PrivateBoxReport}
	for ref, b := range o.Roster.Boxes {
		if b.State != "active" {
			continue
		}
		report, err := d.PrivateBoxReport(ctx, ref, b)
		if err != nil {
			return "", err
		}
		if err = hostactors.VerifyReport(ctx, e, pub, floor, report, b.Enrollment, b.Cloud.InstanceID, time.Now()); err != nil {
			return "", err
		}
		if report.SystemChannel == "" {
			return "", hostfloor.ErrFloor
		}
		if report.SystemChannel != channel {
			continue
		}
		target, ok := rel.Artifacts[report.Platform]
		if !ok {
			return "", hostfloor.ErrFloor
		}
		identityKey, _ := release.IdentityKey(rel.ReleaseTag)
		identity, _, err := s.cfg.Releases.Get(ctx, identityKey)
		if err != nil {
			return "", err
		}
		if err = hostfloor.CheckImage(pub, floor, identity, rel.Version, report.Platform, target.SHA256); err != nil {
			return "", err
		}
		if target.SHA256 == report.BinarySHA256 {
			continue
		}
		key := "box:" + ref
		h.Actors[key] = b.Enrollment
		h.Releases[key] = report
		// This transaction refreshes recovery from the authenticated current
		// image. A box unable to do that retains the reservation and refuses.
		h.Hashes[key] = []string{report.BinarySHA256, target.SHA256, report.BinarySHA256}
	}
	if len(h.Actors) == 0 {
		return "", nil
	}
	_, err = d.Reserve(ctx, release.RootSigner(s.cfg.Key), o, h, true)
	return id, err
}

func (s *Server) promoteHostUpdate(ctx context.Context, rel release.SystemRelease, component, channel string, options release.SystemPromoteOptions) (*release.SystemPointer, error) {
	id, err := s.reserveHostUpdate(ctx, &rel, channel, "promote", options)
	if err != nil {
		return nil, err
	}
	if id == "" {
		return release.PromoteSystem(ctx, s.cfg.Releases, release.RootSigner(s.cfg.Key), component, channel, rel, options)
	}
	d := hostactors.Directory{Store: s.cfg.Releases, PublicKey: release.RootSigner(s.cfg.Key).RootPublicKey(), Bucket: s.cfg.Bucket}
	return d.PublishActivation(ctx, id)
}

func (s *Server) rollbackHostUpdate(ctx context.Context, component, channel, actor string) (*release.SystemPointer, error) {
	d := hostactors.Directory{Store: s.cfg.Releases, PublicKey: release.RootSigner(s.cfg.Key).RootPublicKey(), Bucket: s.cfg.Bucket}
	floor, err := hostfloor.Read(ctx, s.cfg.Releases, d.PublicKey, s.cfg.Bucket)
	if err == nil {
		roster, err := d.Read(ctx)
		if err != nil {
			return nil, err
		}
		// A successful publication with a lost response must not pop history again.
		for id, h := range roster.Roster.Activations {
			if h.Publication == nil || h.Publication.Channel != channel {
				continue
			}
			if h.UpdateMode != "rollback" || h.FloorSHA256 != floor.Digest {
				return nil, hostactors.ErrRoster
			}
			return d.PublishActivation(ctx, id)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	current, etag, err := release.GetSystemPointer(ctx, s.cfg.Releases, d.PublicKey, component, channel)
	if err != nil {
		return nil, err
	}
	if len(current.History) == 0 {
		return nil, release.ErrNoSystemHistory
	}
	target := current.History[0]
	id, err := s.reserveHostUpdate(ctx, &target, channel, "rollback", release.SystemPromoteOptions{Actor: actor}, etag)
	if err != nil {
		return nil, err
	}
	if id == "" {
		return release.RollbackSystem(ctx, s.cfg.Releases, release.RootSigner(s.cfg.Key), component, channel, actor, etag)
	}
	return d.PublishActivation(ctx, id)
}
