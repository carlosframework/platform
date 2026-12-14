package console

// An app's image keys (edge image resize spec §5, plan 1 Task 6): the
// console's key state, the one function that gives an instance record its
// keys, and the three CLI doors that mint, rotate and delete them.
//
// The state at apps/<acct>/<app>/image-keys.json is authoritative: at most
// two entries, current first, each the key value ("<kid>.<base64url key>")
// sealed to the deployment's secrets key and bound to (account, app). A
// door writes the state first, then the app's default config bundle
// (CARLOS_IMAGE_KEY, the same envelope), then fans the entries out to every
// instance record. It holds the app lock from its read of the state through
// the fan-out, and every console path that publishes a new record holds
// the same lock while it publishes and then calls applyImageKeysLocked, so
// no record is published from state older than the latest completed
// change. Nothing after the mint needs the plaintext: a retry, even on a
// console with no private key, copies the state's envelopes.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/imageurl"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// imageKeyEnv is the config variable the app signs with.
const imageKeyEnv = "CARLOS_IMAGE_KEY"

// msgImageKeysClaimUnsupported is the doors' 409 on a host-claim console
// (claimUnsupported; copy record IMG-41). Host claims are shelved; their create and recovery
// paths publish records through the claim mutation boundary, which carries
// no image keys yet, so no key is minted, rotated or deleted there (Paul,
// 2026-12-14: v1 leaves these consoles out).
const msgImageKeysClaimUnsupported = "image keys are not available on this console yet."

// imageKeysAppliedHook, set by tests only, sees every completed
// applyImageKeysLocked with the keys it left on the record: the image key
// witness's proof that a created record took its app's state.
var imageKeysAppliedHook atomic.Pointer[func(s *Server, acct, app, host, keys string)]

// The approved refusals (copy record IMG-16, IMG-17, IMG-28).
const (
	msgImageKeyNoneToRotate = "%s has no image key to rotate. run carlos images key --app %s to create one."
	msgImageKeyOnFleet      = "%s runs on a fleet with its own secrets key, so it cannot have an image key yet. nothing was changed. unsigned URLs at the sizes it declares still work."
	msgImageKeyOwnedEnv     = "these instances of %s use an environment a team scope owns, which the image key cannot reach yet: %s. nothing was changed. unsigned URLs at the sizes it declares still work."
)

// imageKeyEntry is one key in the state: the record entry (kid, sealed)
// plus the fingerprint of the key it is sealed to and when it was minted.
type imageKeyEntry struct {
	Kid       string    `json:"kid"`
	Sealed    string    `json:"sealed"`
	SealedTo  string    `json:"sealed_to"`
	CreatedAt time.Time `json:"created_at"`
}

// imageKeyState is the object at imageKeyStateKey.
type imageKeyState struct {
	V    int             `json:"v"`
	Keys []imageKeyEntry `json:"keys"`
}

// recordKeys is the state as instance records carry it, current first.
func (st *imageKeyState) recordKeys() []provision.ImageKey {
	if st == nil || len(st.Keys) == 0 {
		return nil
	}
	out := make([]provision.ImageKey, len(st.Keys))
	for i, e := range st.Keys {
		out[i] = provision.ImageKey{Kid: e.Kid, Sealed: e.Sealed}
	}
	return out
}

func (st *imageKeyState) current() *imageKeyEntry {
	if st == nil || len(st.Keys) == 0 {
		return nil
	}
	return &st.Keys[0]
}

func imageKeyStateKey(acct, app string) string {
	return release.AppPrefix(acct, app) + "image-keys.json"
}

// readImageKeyState reads the app's key state. No object is (nil, "", nil).
// A state that does not decode or fails valid() is an *imageKeyStateInvalid
// with the etag it was read at: no record is ever given keys the state
// cannot vouch for, and the delete door can still remove it.
func readImageKeyState(ctx context.Context, s release.Store, acct, app string) (*imageKeyState, string, error) {
	raw, etag, err := s.Get(ctx, imageKeyStateKey(acct, app))
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", err
	}
	var st imageKeyState
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, etag, &imageKeyStateInvalid{acct: acct, app: app, err: err}
	}
	if err := st.valid(); err != nil {
		return nil, etag, &imageKeyStateInvalid{acct: acct, app: app, err: err}
	}
	return &st, etag, nil
}

// imageKeyStateInvalid is a state object that was read but does not decode,
// or cannot be vouched for. Only the delete door goes past it, removing the object at its etag.
type imageKeyStateInvalid struct {
	acct, app string
	err       error
}

func (e *imageKeyStateInvalid) Error() string {
	return fmt.Sprintf("image key state %s/%s: %v", e.acct, e.app, e.err)
}

// valid is the state's whole check, before it is trusted and before it is
// written: version 1, one or two entries that ValidImageKeys accepts, each a
// structurally sound bound CSB2 envelope (the version the config door
// takes) naming the key it is sealed to by a fingerprint KeyFingerprint
// could have rendered, with its mint time.
func (st *imageKeyState) valid() error {
	if st.V != 1 {
		return fmt.Errorf("version %d", st.V)
	}
	if len(st.Keys) == 0 {
		return errors.New("no keys (a state with none is deleted, not written)")
	}
	if err := provision.ValidImageKeys(st.recordKeys()); err != nil {
		return err
	}
	for _, e := range st.Keys {
		if err := appconfig.CheckEnvelope(e.Sealed); err != nil {
			return fmt.Errorf("key %s: %w", e.Kid, err)
		}
		if appconfig.EnvelopeVersionOf(e.Sealed) != appconfig.EnvelopeCSB2 {
			return fmt.Errorf("key %s: not a CSB2 envelope", e.Kid)
		}
		if !appconfig.IsKeyFingerprint(e.SealedTo) {
			return fmt.Errorf("key %s: sealed_to is not a key fingerprint", e.Kid)
		}
		if e.CreatedAt.IsZero() {
			return fmt.Errorf("key %s: no created_at", e.Kid)
		}
	}
	return nil
}

// writeImageKeyState writes st over the object read at etag ("" when there
// was none: create-only), or deletes it when st holds no key.
func writeImageKeyState(ctx context.Context, s release.Store, acct, app string, st *imageKeyState, etag string) error {
	key := imageKeyStateKey(acct, app)
	if st == nil || len(st.Keys) == 0 {
		if etag == "" {
			return nil
		}
		err := release.DeleteIfMatch(ctx, s, key, etag)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if err := st.valid(); err != nil {
		return fmt.Errorf("image key state %s/%s: refusing to write it: %w", acct, app, err)
	}
	raw, err := json.Marshal(st)
	if err != nil {
		return err
	}
	_, err = s.Put(ctx, key, raw, etag)
	return err
}

// applyImageKeysLocked gives one instance record the app's current key
// state (no state: no keys). The caller holds s.lockApp(acct, app) and has
// published the record under it. It is the only console code that gives a
// record keys or changes them; image_keys_witness_test.go fails any other
// writer that does.
func (s *Server) applyImageKeysLocked(ctx context.Context, acct, app, host string) (changed bool, err error) {
	st, _, err := readImageKeyState(ctx, s.cfg.Releases, acct, app)
	if err != nil {
		return false, err
	}
	return s.setRecordImageKeys(ctx, acct, app, host, st, false)
}

// setRecordImageKeys writes st's keys onto the record, for its two callers
// above and below and no other. fresh says the caller has just created the
// record without keys, so a state with none needs no read of it.
func (s *Server) setRecordImageKeys(ctx context.Context, acct, app, host string, st *imageKeyState, fresh bool) (changed bool, err error) {
	keys := st.recordKeys()
	if !fresh || len(keys) > 0 {
		if changed, err = provision.SetRecordImageKeys(ctx, s.cfg.Releases, acct, app, host, keys); err != nil {
			return false, err
		}
	}
	if h := imageKeysAppliedHook.Load(); h != nil {
		(*h)(s, acct, app, host, provision.EncodeImageKeys(keys))
	}
	return changed, nil
}

// publishedImageKeysLocked is applyImageKeysLocked for a path that has just
// published a record: the record stands whatever happens here, so a failure
// is logged, not returned, and the next key change or ship converges it.
// A created body never carries keys (the witness's rule), so an app with
// no key state costs a create the one read of it. Only for a record this
// caller created: one that may have stood for a while takes
// applyImageKeysLocked, which also clears keys.
func (s *Server) publishedImageKeysLocked(ctx context.Context, acct, app, host string) {
	st, _, err := readImageKeyState(ctx, s.cfg.Releases, acct, app)
	if err == nil {
		_, err = s.setRecordImageKeys(ctx, acct, app, host, st, true)
	}
	if err != nil {
		log.Printf("console: image keys %s/%s: instance %s, just published: %v (the next key change or ship retries)", acct, app, host, err)
	}
}

// convergeLandedImageKeysLocked is publishedImageKeysLocked for a record an
// earlier attempt landed: it may hold keys from then, so it takes the state
// both ways. Its failure names the delete door too: a ship skips an app with
// no key state (shipConvergesImageKeys), so it never clears a stale key.
func (s *Server) convergeLandedImageKeysLocked(ctx context.Context, acct, app, host string) {
	if _, err := s.applyImageKeysLocked(ctx, acct, app, host); err != nil {
		log.Printf("console: image keys %s/%s: instance %s, landed earlier: %v (the next key change retries, as does a ship while the app has a key; once the key is deleted, only deleting it again does)", acct, app, host, err)
	}
}

// imageKeyResult is one instance in a door's reply.
type imageKeyResult struct {
	Host  string `json:"host"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

// imageKeysFanOut applies the state to every instance record of the app,
// continuing past failures, then lists the records again and applies any
// it had not seen. The caller holds s.lockApp(acct, app). complete is
// false when a listing or any record write failed.
func (s *Server) imageKeysFanOut(ctx context.Context, acct, app string) (results []imageKeyResult, complete bool, changed int) {
	results = []imageKeyResult{}
	complete = true
	seen := map[string]bool{}
	for pass := 0; pass < 2; pass++ {
		hosts, err := provision.RecordHosts(ctx, s.cfg.Releases, acct, app)
		if err != nil {
			log.Printf("console: image keys %s/%s: list instances: %v", acct, app, err)
			complete = false
			continue
		}
		for _, host := range hosts {
			if seen[host] {
				continue
			}
			seen[host] = true
			wrote, err := s.applyImageKeysLocked(ctx, acct, app, host)
			if wrote {
				changed++
			}
			if errors.Is(err, os.ErrNotExist) {
				continue // gone since the listing
			}
			if err != nil {
				log.Printf("console: image keys %s/%s: instance %s: %v", acct, app, host, err)
				results = append(results, imageKeyResult{Host: host, Error: assetPurgeWriteFailed})
				complete = false
				continue
			}
			results = append(results, imageKeyResult{Host: host, OK: true})
		}
	}
	sort.Slice(results, func(i, j int) bool { return results[i].Host < results[j].Host })
	return results, complete, changed
}

// imageKeyOp is which door is asking.
type imageKeyOp int

const (
	imageKeyEnsure imageKeyOp = iota // POST images/key: mint if none, else converge
	imageKeyRotate                   // POST images/rotate-key
	imageKeyDelete                   // DELETE images/key
)

// imageKeyRefusal is a door's answer before anything was written.
type imageKeyRefusal struct {
	status int
	msg    string
}

func (e *imageKeyRefusal) Error() string { return e.msg }

// imageKeyReply is a door's 200.
type imageKeyReply struct {
	Kid         string           `json:"kid"`
	Created     bool             `json:"created"` // this request drew Kid
	PreviousKid string           `json:"previous_kid"`
	Config      imageKeyPart     `json:"config"`
	Instances   []imageKeyResult `json:"instances"`
	Complete    bool             `json:"complete"`
}

type imageKeyPart struct {
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
}

func (s *Server) handleAPIImagesKey(w http.ResponseWriter, r *http.Request) {
	s.imageKeyDoor(w, r, imageKeyEnsure)
}

func (s *Server) handleAPIImagesRotateKey(w http.ResponseWriter, r *http.Request) {
	s.imageKeyDoor(w, r, imageKeyRotate)
}

func (s *Server) handleAPIImagesKeyDelete(w http.ResponseWriter, r *http.Request) {
	s.imageKeyDoor(w, r, imageKeyDelete)
}

// imageKeyDoor is the three doors: under the account lock (sealKeyFor's
// rule for a seal and its write) and the app lock, read the state, refuse
// or compute the new one, write it, write the config value, fan out, bump
// the serial and audit once. The app is the one the gate admitted (its
// lifetime and link, withAppAdmission), checked again under the app lock,
// so a request that waited on the account lock while the app was replaced
// answers 404 and writes nothing.
func (s *Server) imageKeyDoor(w http.ResponseWriter, r *http.Request, op imageKeyOp) {
	var adm appAdmission
	r = withAppAdmission(r, &adm)
	principal, acct, app, ok := s.instanceGate(w, r)
	if !ok {
		return
	}
	if s.cfg.HostClaim {
		jsonError(w, http.StatusConflict, msgImageKeysClaimUnsupported)
		return
	}
	// The caller's reason, for the activity row: in the body as the purge
	// door takes it, or for a delete in the header.
	req := struct {
		Message string `json:"message"`
	}{r.Header.Get(activityMessageHeader)}
	if op != imageKeyDelete && r.ContentLength != 0 && !readJSON(w, r, &req) {
		return
	}
	message, ok := checkedActivityMessage(w, req.Message)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), instanceStoreTimeout)
	defer cancel()
	// LOCK ORDER (applocks.go): account, then the app lock that
	// appSettingMutation takes.
	defer s.lockAccount(acct.Sqid)()
	var reply imageKeyReply
	var detail string
	err := s.appSettingMutationAs(ctx, acct, app, adm, "images-key", func(ctx context.Context) error {
		var err error
		reply, detail, err = s.imageKeyChangeLocked(ctx, acct.Sqid, app, op)
		return err
	})
	var refusal *imageKeyRefusal
	switch {
	case err == nil:
	case errors.Is(err, errSettingAppGone):
		http.NotFound(w, r)
		return
	case errors.As(err, &refusal):
		jsonError(w, refusal.status, refusal.msg)
		return
	default:
		log.Printf("console: api images key %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, http.StatusText(http.StatusBadGateway))
		return
	}
	s.bumpSerial(ctx)
	s.auditActivity(acct, app, principal, Activity{
		Action: imageKeyAction(op), TargetType: "app", Target: app, Message: message, Detail: detail + " (cli)",
	})
	writeJSON(w, http.StatusOK, reply)
}

func imageKeyAction(op imageKeyOp) string {
	switch op {
	case imageKeyRotate:
		return "images-rotate-key"
	case imageKeyDelete:
		return "images-key-delete"
	}
	return "images-key"
}

// imageKeyChangeLocked is a door's work under both locks. An error is
// returned only when nothing was written (a refusal, or a fault reading or
// writing the state); after the state is written, failures are reported in
// the reply. The ensure door (images key) finishes a partial mint or
// rotation, copying the state as it stands; the delete door finishes a
// partial delete. A second rotation would draw another key and retire the
// previous one a rotation early, so it is never the retry.
func (s *Server) imageKeyChangeLocked(ctx context.Context, acct, app string, op imageKeyOp) (imageKeyReply, string, error) {
	st, etag, err := readImageKeyState(ctx, s.cfg.Releases, acct, app)
	var invalid *imageKeyStateInvalid
	if errors.As(err, &invalid) && op == imageKeyDelete {
		// A state nothing can vouch for is never spread; delete is how it
		// goes, at the etag it was read at.
		log.Printf("console: image keys %s/%s: deleting %v", acct, app, err)
		st, err = &imageKeyState{V: 1}, nil
	}
	if err != nil {
		return imageKeyReply{}, "", err
	}
	next := st
	switch {
	case op == imageKeyDelete:
		next = nil
	case st.current() != nil && op == imageKeyEnsure:
		// Converging an existing key: only while the app's boxes can open
		// what it was sealed to (an app placed on a fleet since is IMG-17).
		if err := s.imageKeyReachable(ctx, acct, app, st.current()); err != nil {
			return imageKeyReply{}, "", err
		}
	case op == imageKeyRotate && st.current() == nil:
		return imageKeyReply{}, "", &imageKeyRefusal{http.StatusConflict, fmt.Sprintf(msgImageKeyNoneToRotate, app, app)}
	case op == imageKeyRotate || st.current() == nil:
		entry, err := s.mintImageKey(ctx, acct, app)
		if err != nil {
			return imageKeyReply{}, "", err
		}
		next = &imageKeyState{V: 1, Keys: []imageKeyEntry{entry}}
		if cur := st.current(); cur != nil {
			next.Keys = append(next.Keys, *cur)
		}
	}
	if next != st {
		if err := writeImageKeyState(ctx, s.cfg.Releases, acct, app, next, etag); err != nil {
			return imageKeyReply{}, "", err
		}
	}
	var reply imageKeyReply
	if cur := next.current(); cur != nil {
		reply.Kid = cur.Kid
		reply.Created = next != st
	}
	if next != nil && len(next.Keys) > 1 {
		reply.PreviousKid = next.Keys[1].Kid
	}
	reply.Config = s.applyImageKeyConfig(ctx, acct, app, next.current())
	reply.Instances, reply.Complete, _ = s.imageKeysFanOut(ctx, acct, app)
	reply.Complete = reply.Complete && reply.Config.OK
	return reply, imageKeyDetail(op, st, next), nil
}

// imageKeyDetail is the activity row's detail.
func imageKeyDetail(op imageKeyOp, before, after *imageKeyState) string {
	switch {
	case op == imageKeyDelete:
		return "deleted the image keys"
	case after.current() != nil && (before.current() == nil || before.current().Kid != after.current().Kid):
		if op == imageKeyRotate {
			return "rotated the image key to " + after.current().Kid
		}
		return "created image key " + after.current().Kid
	}
	return "converged image key " + after.current().Kid
}

// applyImageKeyConfig sets CARLOS_IMAGE_KEY in the default bundle to the
// current entry's envelope, or unsets it when there is none.
func (s *Server) applyImageKeyConfig(ctx context.Context, acct, app string, cur *imageKeyEntry) imageKeyPart {
	var err error
	if cur == nil {
		// An unset against a bundle that does not hold the var (or does
		// not exist: appconfig refuses an unset-only write there) is done
		// already, so a repeated delete completes and rewrites nothing.
		var m *appconfig.Manifest
		if m, err = appconfig.Get(ctx, s.cfg.Releases, acct, app); err == nil {
			if _, held := m.Vars[imageKeyEnv]; held {
				_, err = appconfig.Apply(ctx, s.cfg.Releases, acct, app, nil, []string{imageKeyEnv})
			}
		}
	} else {
		v := appconfig.Var{Kind: "secret", Envelope: cur.Sealed, SealedTo: cur.SealedTo}
		_, err = appconfig.Apply(ctx, s.cfg.Releases, acct, app, map[string]appconfig.Var{imageKeyEnv: v}, nil)
	}
	if err != nil {
		log.Printf("console: image keys %s/%s: config: %v", acct, app, err)
		return imageKeyPart{Error: http.StatusText(http.StatusBadGateway)}
	}
	return imageKeyPart{OK: true}
}

// mintImageKey refuses an app the key cannot reach (IMG-17, IMG-28) before
// anything is drawn, then draws a key and seals it with the app's sealer,
// which must be the deployment key's and bound. The plaintext goes no
// further than the seal.
func (s *Server) mintImageKey(ctx context.Context, acct, app string) (imageKeyEntry, error) {
	sealer, err := s.deploymentSealer(ctx, acct, app)
	if err != nil {
		return imageKeyEntry{}, err
	}
	owned, err := s.ownedEnvironmentInstances(ctx, acct, app)
	if err != nil {
		return imageKeyEntry{}, err
	}
	if len(owned) > 0 {
		return imageKeyEntry{}, &imageKeyRefusal{http.StatusConflict, fmt.Sprintf(msgImageKeyOwnedEnv, app, strings.Join(owned, ", "))}
	}
	key, err := imageurl.NewKey()
	if err != nil {
		return imageKeyEntry{}, err
	}
	v, err := sealer.Seal(sealer.Binding(), []byte(key.Value()))
	if err != nil {
		return imageKeyEntry{}, err
	}
	if err := appconfig.CheckEnvelope(v.Envelope); err != nil {
		return imageKeyEntry{}, err
	}
	return imageKeyEntry{Kid: key.Kid, Sealed: v.Envelope, SealedTo: v.SealedTo, CreatedAt: time.Now().UTC()}, nil
}

// deploymentSealer is the app's sealer (sealKeyFor) when it seals to the
// deployment key and is bound, the only envelope a record entry may hold;
// any other placement is a refusal (IMG-17, or the keyless fleet's own).
func (s *Server) deploymentSealer(ctx context.Context, acct, app string) (appconfig.Sealer, error) {
	sealer, err := s.sealKeyFor(ctx, acct, app)
	var keyless errFleetNoSecretsKey
	var unknown errUnknownApp
	switch {
	case errors.As(err, &keyless):
		return appconfig.Sealer{}, &imageKeyRefusal{http.StatusConflict, keyless.Error()}
	case errors.As(err, &unknown):
		return appconfig.Sealer{}, errSettingAppGone
	case errors.Is(err, errNoDeploymentKey):
		return appconfig.Sealer{}, &imageKeyRefusal{http.StatusServiceUnavailable, http.StatusText(http.StatusServiceUnavailable)}
	case err != nil:
		return appconfig.Sealer{}, err
	}
	// A console with no readable deployment key can only have been given a
	// fleet's sealer here.
	fp, err := appconfig.PublicFingerprint(s.cfg.SecretsPub)
	if err != nil || fp != sealer.Fingerprint() || !sealer.Bound() {
		return appconfig.Sealer{}, &imageKeyRefusal{http.StatusConflict, fmt.Sprintf(msgImageKeyOnFleet, app)}
	}
	return sealer, nil
}

// imageKeyReachable refuses converging an existing key the app's boxes
// cannot open: the app is placed on a fleet now, or the deployment key is
// no longer the one the entry names.
func (s *Server) imageKeyReachable(ctx context.Context, acct, app string, cur *imageKeyEntry) error {
	sealer, err := s.deploymentSealer(ctx, acct, app)
	if err != nil {
		return err
	}
	if fp := sealer.Fingerprint(); fp != cur.SealedTo {
		// The deployment's secrets key changed since the mint: boxes no
		// longer hold what the entry is sealed to. A rotation re-seals.
		log.Printf("console: image keys %s/%s: key %s is sealed to %s, the deployment key is %s; rotate it", acct, app, cur.Kid, cur.SealedTo, fp)
		return &imageKeyRefusal{http.StatusConflict, http.StatusText(http.StatusConflict)}
	}
	return nil
}

// ownedEnvironmentInstances names the app's instances bound to an
// environment a team scope owns, sorted. Such a bundle takes nothing from
// the default bundle, so CARLOS_IMAGE_KEY would never reach them.
func (s *Server) ownedEnvironmentInstances(ctx context.Context, acct, app string) ([]string, error) {
	owners, err := appconfig.EnvironmentOwners(ctx, s.cfg.Releases, acct, app)
	if err != nil {
		return nil, err
	}
	owned := false
	for _, scope := range owners {
		owned = owned || scope != ""
	}
	if !owned {
		return nil, nil
	}
	hosts, err := provision.RecordHosts(ctx, s.cfg.Releases, acct, app)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, host := range hosts {
		rec, _, err := s.readRecord(ctx, acct, app, host)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if rec.Environment != "" && owners[rec.Environment] != "" {
			out = append(out, host)
		}
	}
	return out, nil
}
