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
	"log"
	"net/http"
	"os"
	"strings"
	"time"
)

// activationHeldError names the executable activation reservation that
// blocks a channel (I-4), so the operator learns what to wait for or
// cancel. It is still hostactors.ErrRoster to every errors.Is check.
type activationHeldError struct{ id, component, channel string }

func (e activationHeldError) Error() string {
	return "activation " + e.id + " is held for " + e.component + "/" + e.channel + ". It is released when every reserved box reports completion or is excluded by a termination fence or quarantine. If it was never published, cancel it with carlos system cancel-activation"
}

func (e activationHeldError) Unwrap() error { return hostactors.ErrRoster }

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
	// Holds are refused up front on a deployment with reservations
	// (apisystemhold.go); this is the backstop, so a reservation never
	// carries holds stamped for one attempt into another.
	if len(options.Holds) > 0 {
		return "", errHoldsWithReservations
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
	// M-8: a floor binds host updates only through a roster published at
	// exactly its digest. A preparing, unpublished or differently bound
	// roster is an unfinished publication, never permission to reserve.
	if o.Roster.Publication != "published" || o.Roster.FloorSHA256 != floor.Digest {
		return "", hostfloor.ErrFloor
	}
	requestRelease := *rel
	requestRelease.ReleasedAt = time.Time{}
	// The rootfs floor override is part of the request (Task 15 round 4): a
	// retry that asks with a different override is another request, so it
	// meets the held reservation and is refused, never handed its pointer.
	// So is the regional floor override (#447 W7), and the fleet forward
	// floor override (fleet public routes spec §9). omitempty keeps a
	// request without them at the digest it had before the fields existed,
	// so a reservation held across a console upgrade still meets its retry.
	// The holds an update sets are part of it too (#1442), by box and
	// length: their stamps differ on every retry, and a retry that holds
	// the same boxes for as long is the same request.
	var holds []string
	for _, h := range options.Holds {
		holds = append(holds, h.Box()+"@"+h.Until.Sub(h.SetAt).String())
	}
	request, err := json.Marshal(struct {
		Channel                     string
		Mode                        string
		Release                     release.SystemRelease
		Spread                      time.Duration
		AllowBelowRootfsFloor       bool
		AllowBelowRegionalFloor     bool     `json:",omitempty"`
		AllowBelowFleetForwardFloor bool     `json:",omitempty"`
		Holds                       []string `json:",omitempty"`
	}{channel, mode, requestRelease, options.Spread, options.AllowBelowRootfsFloor, options.AllowBelowRegionalFloor, options.AllowBelowFleetForwardFloor, holds})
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
			return "", activationHeldError{id: id, component: existing.Publication.Component, channel: channel}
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
		publication, err = release.PrepareSystemRollback(ctx, s.cfg.Releases, release.RootSigner(s.cfg.Key), "router", channel, options, id, expectedETag...)
	} else {
		publication, err = release.PrepareSystemPromotion(ctx, s.cfg.Releases, release.RootSigner(s.cfg.Key), "router", channel, *rel, options, id, expectedETag...)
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
	// The floor decision binds the snapshot it judged: preparation, here
	// or in the unreserved fallback, refuses a pointer that moved since.
	cur, etag, err := s.systemFloorSnapshot(ctx, component, channel, rel.Version, options.AllowBelowRootfsFloor, options.AllowBelowRegionalFloor, options.AllowBelowFleetForwardFloor)
	if err != nil {
		return nil, err
	}
	// The fleet forward floor and the regional floor are judged again on
	// the same snapshot, under fleetFloorMu and then regionalMu, with the
	// write (#447 T10 R1 P1; fleet public routes spec §9). The activation is
	// reserved under fleetFloorMu and signinFloorMu, once the fleet floor
	// and the sign-in floor have passed: a refusal by either leaves nothing
	// held, where a reservation made before them would block every later
	// publication of the channel until an operator cancelled it. It comes
	// before replicaFloorMu and regionalMu, which the tenants' doors take
	// and which never cover a reservation's reads. A reservation held from
	// an earlier attempt binds the same snapshot through its expected ETag,
	// and one already published judged here as its own target, which never
	// crosses, so it keeps its idempotent answer. A snapshot with no
	// pointer is a first publication: the fleet floor judges it too, the
	// regional floor does not.
	d := hostactors.Directory{Store: s.cfg.Releases, PublicKey: release.RootSigner(s.cfg.Key).RootPublicKey(), Bucket: s.cfg.Bucket}
	return s.fleetFloorPublish(ctx, channel, judgedPointer(cur), rel.Version, options.AllowBelowFleetForwardFloor, func() (*release.SystemPointer, error) {
		id, err := s.reserveHostUpdate(ctx, &rel, channel, "promote", options, etag)
		if err != nil {
			return nil, err
		}
		return s.replicaFloorPublish(ctx, channel, judgedPointer(cur), rel.Version, func() (*release.SystemPointer, error) {
			return s.regionalFloorPublish(ctx, channel, judgedPointer(cur), rel.Version, options.AllowBelowRegionalFloor, func() (*release.SystemPointer, error) {
				if id == "" {
					return release.PromoteSystem(ctx, s.cfg.Releases, release.RootSigner(s.cfg.Key), component, channel, rel, options, etag)
				}
				return d.PublishActivation(ctx, id)
			})
		})
	})
}

func (s *Server) rollbackHostUpdate(ctx context.Context, component, channel, actor string, allowBelowRootfsFloor, allowBelowRegionalFloor, allowBelowFleetForwardFloor bool) (*release.SystemPointer, error) {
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
				return nil, activationHeldError{id: id, component: component, channel: channel}
			}
			// A retry with another rootfs, regional or fleet forward floor
			// override is another request: refused, never handed the held
			// pointer.
			held, err := h.Publication.Verify(d.PublicKey)
			if err != nil {
				return nil, err
			}
			if held.AllowBelowRootfsFloor != allowBelowRootfsFloor || held.AllowBelowRegionalFloor != allowBelowRegionalFloor ||
				held.AllowBelowFleetForwardFloor != allowBelowFleetForwardFloor {
				return nil, activationHeldError{id: id, component: component, channel: channel}
			}
			// An unpublished rollback is judged again under regionalMu
			// before it publishes (#447 T10 R1 P1): a regional claim may
			// have been created since it was reserved. It is judged on the
			// pointer as it stands: the one it replaces, or, once it has
			// landed, itself, which never crosses, so a publication already
			// committed keeps its idempotent answer. Any other pointer fails
			// the publication's CAS whatever the judgment. The rootfs floor
			// needs no second look: it depends on the pointer alone, which
			// the CAS binds. The fleet forward floor does, for the same
			// reason as the regional one (a fleet may have been created
			// since), first, under fleetFloorMu; both judge the one read,
			// since the CAS binds the publication to the pointer anyway.
			// So does the stateless replicas floor, under replicaFloorMu
			// between the two (copies may have been set since).
			var standingRead bool
			var standingPointer *release.SystemPointer
			var standingErr error
			standing := func() (*release.SystemPointer, error) {
				if !standingRead {
					standingRead = true
					standingPointer, _, standingErr = release.GetSystemPointer(ctx, s.cfg.Releases, d.PublicKey, component, channel)
					if errors.Is(standingErr, os.ErrNotExist) {
						standingPointer, standingErr = nil, nil
					}
				}
				return standingPointer, standingErr
			}
			return s.fleetFloorPublish(ctx, channel, standing, held.Current.Version, allowBelowFleetForwardFloor, func() (*release.SystemPointer, error) {
				return s.replicaFloorPublish(ctx, channel, standing, held.Current.Version, func() (*release.SystemPointer, error) {
					return s.regionalFloorPublish(ctx, channel, standing, held.Current.Version, allowBelowRegionalFloor, func() (*release.SystemPointer, error) {
						return d.PublishActivation(ctx, id)
					})
				})
			})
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
	// Every floor judges the snapshot the target came from, and both
	// publication paths carry its ETag and the full options (P1-3, P2-4;
	// #447 W7; fleet public routes spec §9).
	if err := rootfsFloorJudge(channel, current, target.Version, allowBelowRootfsFloor); err != nil {
		return nil, err
	}
	if err := s.regionalFloorJudge(ctx, channel, current, target.Version, allowBelowRegionalFloor); err != nil {
		return nil, err
	}
	if err := s.fleetForwardFloorJudge(ctx, channel, current, target.Version, allowBelowFleetForwardFloor); err != nil {
		return nil, err
	}
	if err := s.replicaFloorJudge(ctx, channel, current, target.Version); err != nil {
		return nil, err
	}
	// Early and unlocked; judged again under signinFloorMu, before the
	// reservation and the publication.
	if err := s.signinChannelJudge(ctx, channel, target.Version); err != nil {
		return nil, err
	}
	options := release.SystemPromoteOptions{Actor: actor, AllowBelowRootfsFloor: allowBelowRootfsFloor, AllowBelowRegionalFloor: allowBelowRegionalFloor,
		AllowBelowFleetForwardFloor: allowBelowFleetForwardFloor}
	// Reserved once the fleet floor and the sign-in floor have passed, under
	// their locks, as promoteHostUpdate does.
	return s.fleetFloorPublish(ctx, channel, judgedPointer(current), target.Version, allowBelowFleetForwardFloor, func() (*release.SystemPointer, error) {
		id, err := s.reserveHostUpdate(ctx, &target, channel, "rollback", options, etag)
		if err != nil {
			return nil, err
		}
		return s.replicaFloorPublish(ctx, channel, judgedPointer(current), target.Version, func() (*release.SystemPointer, error) {
			return s.regionalFloorPublish(ctx, channel, judgedPointer(current), target.Version, allowBelowRegionalFloor, func() (*release.SystemPointer, error) {
				if id == "" {
					return release.RollbackSystem(ctx, s.cfg.Releases, release.RootSigner(s.cfg.Key), component, channel, options, etag)
				}
				return d.PublishActivation(ctx, id)
			})
		})
	})
}

// handleAPISystemActivationCancel is the operator's way out of an executable
// activation reservation that was never published (I-4). Such a reservation
// blocks rollback and every other promote of its channel, and nothing else
// releases it: no box ever saw it, so no box can report completing it.
//
// It takes the update doors' gate (apiSystemRoller: a person who owns the
// ops account or is on CARLOS_SYSTEM_OPERATORS) and the signing key. The
// channel names the reservation, since at most one is held per channel; an
// activation ID, when given, must be the one held. CancelActivation fences
// the pointer at the publication's expected ETag before it removes the
// reservation, so a delayed publication can never land afterwards, and a
// publication that already landed answers 409: a published activation is
// released only by completion or the D7 exclusions, never by this door.
func (s *Server) handleAPISystemActivationCancel(w http.ResponseWriter, r *http.Request) {
	addr, _, ok := s.apiSystemRoller(w, r)
	if !ok {
		return
	}
	if !s.systemBucket(w) {
		return
	}
	if s.cfg.Key == nil {
		jsonError(w, http.StatusServiceUnavailable, "no signing key on this host, so the console is running read-only")
		return
	}
	var in struct {
		Component  string `json:"component"`
		Channel    string `json:"channel"`
		Activation string `json:"activation"`
	}
	if !readJSONStrictLimit(w, r, &in, 1<<10) {
		return
	}
	if in.Component == "" {
		in.Component = release.SystemComponentRouter
	}
	if in.Component != release.SystemComponentRouter {
		jsonError(w, http.StatusBadRequest, "unknown component "+in.Component)
		return
	}
	if in.Channel != release.RungCanary && in.Channel != release.RungStable {
		jsonError(w, http.StatusBadRequest, "channel must be canary or stable")
		return
	}
	target := in.Component + "/" + in.Channel
	s.systemMu.Lock()
	running := s.systemRunning[target]
	s.systemMu.Unlock()
	if running != "" {
		writeJSON(w, http.StatusConflict, map[string]string{
			"error": "a promote of " + target + " is running on this console; watch it or wait for it to finish",
			"job":   running,
		})
		return
	}
	ctx := r.Context()
	sg := release.RootSigner(s.cfg.Key)
	d := hostactors.Directory{Store: s.cfg.Releases, PublicKey: sg.RootPublicKey(), Bucket: s.cfg.Bucket}
	o, err := d.Read(ctx)
	if errors.Is(err, os.ErrNotExist) {
		jsonError(w, http.StatusNotFound, "no activation reservation is held for "+target)
		return
	}
	if err != nil {
		log.Printf("console: cancel activation %s: read roster: %v", target, err)
		jsonError(w, http.StatusInternalServerError, "could not read the actor roster; see the console log")
		return
	}
	id := ""
	for key, h := range o.Roster.Activations {
		if h.Publication != nil && h.Publication.Component == in.Component && h.Publication.Channel == in.Channel {
			id = key
		}
	}
	if id == "" {
		jsonError(w, http.StatusNotFound, "no activation reservation is held for "+target)
		return
	}
	if in.Activation != "" && in.Activation != id {
		jsonError(w, http.StatusConflict, "the reservation held for "+target+" is "+id+", not "+in.Activation+"; nothing was cancelled")
		return
	}
	err = d.CancelActivation(ctx, sg, id)
	switch {
	case errors.Is(err, release.ErrCASConflict):
		jsonError(w, http.StatusConflict, "activation "+id+" was already published, or its channel pointer has moved, so it cannot be cancelled. It is released when every reserved box reports completion or is excluded by a termination fence or quarantine")
		return
	case errors.Is(err, hostactors.ErrRoster):
		jsonError(w, http.StatusConflict, "activation "+id+" changed while it was being cancelled; nothing was released. Check carlos system status and try again")
		return
	case err != nil:
		log.Printf("console: cancel activation %s on %s: %v", id, target, err)
		jsonError(w, http.StatusInternalServerError, "could not cancel activation "+id+"; see the console log")
		return
	}
	s.auditSystem(addr, "system-activation-cancel", "cancelled activation "+id+" on "+target)
	writeJSON(w, http.StatusOK, map[string]string{"component": in.Component, "channel": in.Channel, "activation": id, "state": "cancelled"})
}
