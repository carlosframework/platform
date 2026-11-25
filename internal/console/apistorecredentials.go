package console

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/carlosframework/platform/internal/objstore"
)

// Write credentials (spec 2026-11-25-store-write-credential-design.md):
// `carlos store credential --write` and `--revoke`. A temporary credential
// that can only upload under one prefix of the app's own store, for the app
// to hand to a third party such as a LiveKit recorder. The walk is
// objstore.MintWriteCredentialIn; this file is the two doors.
//
// Service credentials reach both (Paul, 2026-11-25: the app's backend
// starts each recording), so do members and Admin. Both take the account
// lock and then the store walk lock, as the uploads door does: the walks
// write the store's writer policy, and that lock discipline is what spec
// §2.3 rests on.

// writeCredentialsReleasedPhase is the rollout phase this build is (spec
// §10). Phase 1 knows store writers everywhere they live (grant, teardown,
// purge, storage-limit convergence) but cannot make one: both doors refuse.
// Phase 2, a later release, is this constant set to 2, once every console a
// rollback could reach is phase 1 or later.
const writeCredentialsReleasedPhase = 1

// writeCredentialsPhase is the phase the doors judge by: always
// writeCredentialsReleasedPhase outside tests, which raise it to open the
// doors (setWriteCredentialsPhase) and put it back.
var writeCredentialsPhase = writeCredentialsReleasedPhase

// writeCredentialsBodyLimit caps the mint body: a 200-byte prefix and two
// small fields fit many times over.
const writeCredentialsBodyLimit = 4 << 10

// The codes the doors answer.
const (
	wcCodeNotConfigured = "write_credentials_not_configured"
	wcCodeNotReleased   = "write_credentials_not_released"
	wcCodeUnsupported   = "write_credentials_unsupported"
	wcCodeNoStore       = "no_store"
	wcCodeBadAccess     = "bad_access"
	wcCodeBadPrefix     = "bad_prefix"
	wcCodeBadTTL        = "bad_ttl"
	wcCodeSettling      = "revocation_settling"
	wcCodeNoneIssued    = "no_write_credentials"
)

// writeCredentialsCopy is the doors' refusals by code. Copy approved in
// the Luna pass (docs/superpowers/notes/copy-luna-result-store-write-credential.md).
var writeCredentialsCopy = map[string]string{
	wcCodeNotConfigured: "write credentials are not turned on for this deployment (CARLOS_STORE_WRITE_CREDENTIALS)",
	wcCodeNotReleased:   "this console release cannot issue write credentials yet; a later release turns them on",
	wcCodeUnsupported:   "this store uses an S3-compatible endpoint; write credentials need AWS S3 and STS",
	wcCodeNoStore:       "this app has no store yet; create one with carlos store create",
	wcCodeBadAccess:     "the only kind of credential is write",
	wcCodeBadTTL:        "the lifetime must be from 15 minutes to 24 hours",
	wcCodeSettling:      "write credentials were just revoked; try again in about two minutes",
	wcCodeNoneIssued:    "this store has not issued any write credentials, so there is nothing to revoke",
}

// writeCredentialBody is the mint door's body, decoded strictly.
type writeCredentialBody struct {
	Access     string `json:"access"`
	Prefix     string `json:"prefix"`
	TTLSeconds int64  `json:"ttl_seconds"`
}

// writeCredentialAnswer is the mint door's answer. The first five names are
// the ones LiveKit's S3Upload takes.
type writeCredentialAnswer struct {
	AccessKey    string    `json:"access_key"`
	Secret       string    `json:"secret"`
	SessionToken string    `json:"session_token"`
	Region       string    `json:"region"`
	Bucket       string    `json:"bucket"`
	Prefix       string    `json:"prefix"`
	ExpiresAt    time.Time `json:"expires_at"`
}

// writeCredentialsGates are both doors' gates after apiAccountApp, in
// order: a host-claim console, the switch, the phase, then the store walk
// gates every store door shares.
func (s *Server) writeCredentialsGates(w http.ResponseWriter, r *http.Request) bool {
	if s.cfg.HostClaim {
		mediaRefuse(w, http.StatusServiceUnavailable, "claims_console", mediaText("media.claims_console"))
		return false
	}
	if !s.cfg.StoreDeployment.WriteCredentials {
		jsonErrorCode(w, http.StatusServiceUnavailable, wcCodeNotConfigured, writeCredentialsCopy[wcCodeNotConfigured])
		return false
	}
	if writeCredentialsPhase < 2 {
		jsonErrorCode(w, http.StatusServiceUnavailable, wcCodeNotReleased, writeCredentialsCopy[wcCodeNotReleased])
		return false
	}
	p, _ := principalFrom(r.Context())
	return s.storeWalkGates(w, p)
}

// writeCredentialsRefusal answers the walk's refusals, and false for an
// error that is not one.
func writeCredentialsRefusal(w http.ResponseWriter, err error) bool {
	var settling *objstore.RevocationSettlingError
	switch {
	case errors.Is(err, objstore.ErrNotProvisioned):
		jsonErrorCode(w, http.StatusConflict, wcCodeNoStore, writeCredentialsCopy[wcCodeNoStore])
	case errors.Is(err, objstore.ErrWriteCredentialsUnsupported):
		jsonErrorCode(w, http.StatusConflict, wcCodeUnsupported, writeCredentialsCopy[wcCodeUnsupported])
	case errors.Is(err, objstore.ErrNoWriteCredentials):
		jsonErrorCode(w, http.StatusConflict, wcCodeNoneIssued, writeCredentialsCopy[wcCodeNoneIssued])
	case errors.As(err, &settling):
		secs := int(time.Until(settling.Until).Seconds()) + 1
		if secs < 1 {
			secs = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		jsonErrorCode(w, http.StatusConflict, wcCodeSettling, writeCredentialsCopy[wcCodeSettling])
	default:
		return false
	}
	return true
}

// handleAPIStoreCredentials is POST /api/cli/apps/{account}/{app}/store/credentials:
// mint a write credential. The secret and token go into the answer and
// nowhere else: not the audit row, not a log line.
func (s *Server) handleAPIStoreCredentials(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok || !s.writeCredentialsGates(w, r) {
		return
	}
	env, ok := s.storeEnvParam(w, r)
	if !ok {
		return
	}
	var body writeCredentialBody
	if !readJSONStrictLimit(w, r, &body, writeCredentialsBodyLimit) {
		return
	}
	if body.Access != "write" {
		jsonErrorCode(w, http.StatusBadRequest, wcCodeBadAccess, writeCredentialsCopy[wcCodeBadAccess])
		return
	}
	if err := objstore.ValidWritePrefix(body.Prefix); err != nil {
		jsonErrorCode(w, http.StatusBadRequest, wcCodeBadPrefix, err.Error())
		return
	}
	ttl := time.Duration(body.TTLSeconds) * time.Second
	if body.TTLSeconds <= 0 || body.TTLSeconds > int64(objstore.WriteCredentialMaxTTL/time.Second) || objstore.ValidWriteTTL(ttl) != nil {
		jsonErrorCode(w, http.StatusBadRequest, wcCodeBadTTL, writeCredentialsCopy[wcCodeBadTTL])
		return
	}
	// The grant timeout: a mint waits up to about 30 seconds for a new key
	// to reach STS.
	ctx, cancel := context.WithTimeout(r.Context(), storeGrantTimeout)
	defer cancel()
	defer s.lockAccount(acct.Sqid)()
	defer s.storeWalks.lock(acct.Sqid, app, env)()
	cred, err := claimAppCall(s, ctx, acct, app, "store-credential-mint", func(ctx context.Context) (*objstore.WriteCredential, error) {
		return objstore.MintWriteCredentialIn(ctx, s.cfg.Releases, s.cfg.StoreProvisioner, acct.Sqid, app, env, addr, body.Prefix, ttl, time.Now())
	})
	if err != nil {
		if !writeCredentialsRefusal(w, err) {
			log.Printf("console: api store credential mint %s/%s: %v", acct.Sqid, app, err)
			jsonError(w, http.StatusBadGateway, "could not issue the write credential; nothing was handed out. Try again")
		}
		return
	}
	s.audit(acct, app, addr, "store-credential-mint",
		"issued a write credential for "+body.Prefix+" until "+cred.Expires.UTC().Format(time.RFC3339)+storeEnvSuffix(env)+" (cli)")
	writeJSON(w, http.StatusOK, writeCredentialAnswer{
		AccessKey: cred.AccessKeyID, Secret: cred.SecretAccessKey, SessionToken: cred.SessionToken,
		Region: cred.Region, Bucket: cred.Bucket, Prefix: cred.Prefix, ExpiresAt: cred.Expires.UTC(),
	})
}

// handleAPIStoreCredentialsRevoke is POST
// /api/cli/apps/{account}/{app}/store/credentials/revoke: every write
// credential the store issued until now stops working once IAM's change
// has propagated. No body.
func (s *Server) handleAPIStoreCredentialsRevoke(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok || !s.writeCredentialsGates(w, r) {
		return
	}
	env, ok := s.storeEnvParam(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), storeRotateTimeout)
	defer cancel()
	defer s.lockAccount(acct.Sqid)()
	defer s.storeWalks.lock(acct.Sqid, app, env)()
	rb, err := claimAppCall(s, ctx, acct, app, "store-credential-revoke", func(ctx context.Context) (time.Time, error) {
		return objstore.RevokeWriteCredentialsIn(ctx, s.cfg.Releases, s.cfg.StoreProvisioner, acct.Sqid, app, env, time.Now())
	})
	if err != nil {
		if !writeCredentialsRefusal(w, err) {
			log.Printf("console: api store credential revoke %s/%s: %v", acct.Sqid, app, err)
			jsonError(w, http.StatusBadGateway, "could not revoke the write credentials. Try again")
		}
		return
	}
	s.audit(acct, app, addr, "store-credential-revoke",
		"revoked every write credential issued before "+rb.UTC().Format(time.RFC3339)+storeEnvSuffix(env)+" (cli)")
	writeJSON(w, http.StatusOK, map[string]time.Time{"revoked_before": rb.UTC()})
}
