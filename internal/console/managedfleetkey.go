package console

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/registry"
)

// The managed key door (managed fleets 2b-2 Task 4): POST
// /api/fleet/managed/secrets-key. A managed box registers the public half of
// its fleet's secrets key, the one its first box minted into the fleet
// bucket. The authority it grants is narrow: a box of a managed fleet,
// proving itself with its active tunnel token, in the enrolled or
// publishing state of the operation that launched it, may register the
// fleet's FIRST key or present the registered one again. It can never
// replace a key (initialOnly), never reach the owner routes, and every
// failure to prove itself is the same 403.

// COPY: the managed key door's answers await the controller's copy review.
const (
	managedKeyForbidden   = "this box cannot register a secrets key for that fleet"
	managedKeyInvalid     = "invalid secrets key registration"
	managedKeyNotAKey     = "that is not a public secrets key"
	managedKeyPlatform    = "that is the platform's own secrets key, and a fleet needs its own"
	managedKeyReplace     = "the fleet already has a different secrets key, and a box cannot replace it"
	managedKeyInUse       = "another fleet already uses this secrets key"
	managedKeyUnavailable = "the secrets key could not be registered right now. try again shortly"
	managedKeyIncomplete  = "the secrets key registration did not finish. try again shortly"
)

// managedOpRE is a managed operation's ID: 16 random bytes in hex.
var managedOpRE = regexp.MustCompile(`^[0-9a-f]{32}$`)

// managedKeyRegistry opens the door's registry; a variable so witnesses
// can make its lookups fail and recover.
var managedKeyRegistry = openRegistry

// managedKeyTimeout bounds the door's registry and bucket work.
const managedKeyTimeout = 30 * time.Second

func (s *Server) handleManagedFleetKey(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if s.cfg.HostClaim {
		jsonError(w, http.StatusConflict, errManagedHostClaim.Error())
		return
	}
	now := time.Now().UTC()
	// Enrolment's pair, before any lookup.
	if !s.cli.managedEnrolIP.allow(s.clientIP(r), now) || !s.cli.managedEnrolGlobal.allow("deployment", now) {
		w.Header().Set("Retry-After", "60")
		jsonError(w, http.StatusTooManyRequests, managedEnrolRetry)
		return
	}
	var wire struct {
		Fleet  *string `json:"fleet"`
		Label  *string `json:"label"`
		Op     *string `json:"op"`
		Pubkey *string `json:"pubkey"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	var extra any
	if dec.Decode(&wire) != nil || dec.Decode(&extra) != io.EOF || wire.Fleet == nil || wire.Label == nil || wire.Op == nil || wire.Pubkey == nil {
		jsonError(w, http.StatusBadRequest, managedKeyInvalid)
		return
	}
	in := managedboot.FleetKeyRequest{Fleet: *wire.Fleet, Label: *wire.Label, Op: *wire.Op, Pubkey: *wire.Pubkey}
	token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	ctx, cancel := context.WithTimeout(r.Context(), managedKeyTimeout)
	defer cancel()
	acct, reg, err := s.managedKeyBox(ctx, in, token, bearer)
	if errors.Is(err, errManagedEnrolRetryable) {
		w.Header().Set("Retry-After", "5")
		jsonError(w, http.StatusServiceUnavailable, managedKeyUnavailable)
		return
	}
	if err != nil {
		jsonError(w, http.StatusForbidden, managedKeyForbidden)
		return
	}
	key, err := appconfig.ParsePublicKey(in.Pubkey, "pubkey")
	if err != nil {
		jsonError(w, http.StatusBadRequest, managedKeyNotAKey)
		return
	}
	out, err := s.registerFleetSecretsKey(ctx, acct, reg, in.Fleet, key, "managed-box "+in.Fleet+"/"+in.Label+" op "+in.Op, true)
	if err == nil {
		writeJSON(w, http.StatusOK, managedboot.FleetKeyReply{Fleet: out.Fleet, Fingerprint: out.Fingerprint, Changed: out.Changed})
		return
	}
	// The wording comes from the outcome class: only a refusal proven to
	// have written nothing may be answered as one.
	switch fleetKeyErrClass(err) {
	case fleetKeyWroteNothing:
		switch {
		case errors.Is(err, errFleetKeyPlatformKey):
			jsonError(w, http.StatusBadRequest, managedKeyPlatform)
		case errors.Is(err, errFleetKeyReplaceRefused):
			jsonError(w, http.StatusConflict, managedKeyReplace)
		default:
			// Failed before any write (fleetKeyNotRecorded, or a refusal
			// of the owner path that cannot reach here): the box retries.
			w.Header().Set("Retry-After", "5")
			jsonError(w, http.StatusServiceUnavailable, managedKeyUnavailable)
		}
	default:
		if errors.Is(err, errFleetKeyInUse) {
			jsonError(w, http.StatusConflict, managedKeyInUse)
			return
		}
		// A write may have landed (the owner record, or a registry commit
		// whose answer was lost). Retryable: the same key converges, since
		// the record append is idempotent and the registry row is either
		// still keyless or already this key; initialOnly refuses any other.
		log.Printf("console: managed fleet key %s/%s: %v", in.Fleet, in.Label, err)
		w.Header().Set("Retry-After", "5")
		jsonError(w, http.StatusServiceUnavailable, managedKeyIncomplete)
	}
}

// managedKeyBox proves the caller is the box in: a managed fleet's
// registry row and its owner account, the box's active tunnel token
// (fleetIdentityOK), and the SQL box row of that fleet, label and operation
// in the enrolled or publishing state. Any mismatch is the one forbidden
// error; a store that cannot answer is errManagedEnrolRetryable.
func (s *Server) managedKeyBox(ctx context.Context, in managedboot.FleetKeyRequest, token string, bearer bool) (*Account, consoleRegistry, error) {
	if !bearer || token == "" || !registry.ValidTunnelName(in.Fleet) || !registry.ValidTunnelName(in.Label) || !managedOpRE.MatchString(in.Op) {
		return nil, nil, errManagedEnrolForbidden
	}
	reg, err := managedKeyRegistry(s.cfg.Registry)
	if err != nil {
		return nil, nil, errManagedEnrolRetryable
	}
	fleet, err := reg.GetFleetContext(ctx, in.Fleet)
	if err != nil {
		return nil, nil, errManagedEnrolRetryable
	}
	if fleet == nil || !fleet.Managed || fleet.Account == "" {
		return nil, nil, errManagedEnrolForbidden
	}
	// The same predicate as fleetIdentityOK, but evidence that could not be
	// read is retryable, never the box's terminal 403.
	ok, err := fleetIdentityCheck(reg, in.Fleet+"/"+in.Label, token, in.Fleet, fleet.Account)
	if err != nil {
		return nil, nil, errManagedEnrolRetryable
	}
	if !ok {
		return nil, nil, errManagedEnrolForbidden
	}
	boxes, err := managedLoadBoxes(ctx, s.store.db, `WHERE fleet=? AND label=? AND op_id=?`, in.Fleet, in.Label, in.Op)
	if err != nil {
		return nil, nil, errManagedEnrolRetryable
	}
	if len(boxes) != 1 || boxes[0].Fleet != in.Fleet || boxes[0].Label != in.Label || boxes[0].OpID != in.Op || boxes[0].Account != fleet.Account || (boxes[0].State != "enrolled" && boxes[0].State != "publishing") {
		return nil, nil, errManagedEnrolForbidden
	}
	acct, err := s.store.AccountBySqid(fleet.Account)
	if err != nil {
		return nil, nil, errManagedEnrolRetryable
	}
	if acct == nil {
		return nil, nil, errManagedEnrolForbidden
	}
	return acct, reg, nil
}

// managedKeyReasons are the storage check's reasons for the key status a
// managed box's heartbeat reports. COPY: they await copy review.
var managedKeyReasons = map[string]string{
	managedboot.KeyStatusObjectInvalid:           "the fleet's secrets key in its bucket is not valid, so the box installed no key",
	managedboot.KeyStatusObjectUnreadable:        "the box could not read or create the fleet's secrets key in the fleet bucket",
	managedboot.KeyStatusRegistrationRefused:     "the console refused the box's registration of the fleet's secrets key",
	managedboot.KeyStatusRegistrationUnavailable: "the box could not reach the console to register the fleet's secrets key",
}

// COPY: the reason for any other code a box reports.
const managedKeyReasonOther = "the box reported a problem with the fleet's secrets key"

// managedKeyFailure is the storage check a heartbeat's managed_key forces:
// none for "" or "ok" (the probe decides), else fail with the code's
// reason. A heartbeat can only make storage fail this way, never pass.
func managedKeyFailure(code string) (managedCheck, bool) {
	if code == "" || code == managedboot.KeyStatusOK {
		return managedCheck{}, false
	}
	reason, ok := managedKeyReasons[code]
	if !ok {
		reason = managedKeyReasonOther
	}
	return managedCheck{State: "fail", Reason: reason}, true
}
