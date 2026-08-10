// The CLI's object-storage API, member half (issue #55): `carlos store
// create` declares that an app wants a bucket, and `carlos store status`
// answers what became of that request. Both behind the same apiAccountApp
// gate as ship/promote/config — an unknown account, an unknown app and
// someone else's account are one byte-identical 404.
//
// THE MEMBER HALF WRITES ONE BLOCK AND READS ALL THREE. A store record has
// three authors (spec §4): the member DECLARES, a deployment operator GRANTS,
// and the console's own walk records what it PROVISIONED. This file only ever
// writes `declared` — nothing here creates a bucket, mints a key or spends a
// cent, which is why declaring is a member action needing nothing but a
// bearer token. The operator doors (Task 9) are a separate authority.
//
// NOTHING SECRET CROSSES THIS DOOR, in either direction. The record holds
// bucket names, an IAM user, and access key IDs; the secret half of a key
// exists only sealed inside the app's config bundle and is never written to
// the record at all (objstore.Record's doc comment). Key IDs are echoed
// deliberately — `status` prints them so a member can tell which credential
// their app is running on, and match it against a rotation.
//
// NO SERIAL BUMP on the write, unlike promote/config/restart: a declaration
// changes nothing a box reads. Delivery happens later, through the app's
// config bundle, and THAT write does the announcing (objstore.Grant).
//
// Spec: docs/superpowers/specs/2026-08-10-object-storage-primitive-design.md
// §4, §7.
package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/release"
)

// storeTimeout bounds every store round trip these handlers make — the same
// 15s its siblings in apicli.go and apiconfig.go use, for the same reason: a
// wedged bucket must cost one request 15 seconds, not a console goroutine
// forever. Each handler derives its context from the request's, so a client
// that hangs up still cancels immediately; this only adds a ceiling.
const storeTimeout = 15 * time.Second

// storeNoBucket is the 503 both doors give when this console has no
// deployment bucket. The record IS a bucket object: there is nowhere to write
// one and nothing to read one from, and answering "no store is declared"
// instead would be a lie a member could act on (they'd declare again, forever).
func storeNoBucket(w http.ResponseWriter) {
	jsonError(w, http.StatusServiceUnavailable,
		"no deployment bucket on this host — this console cannot serve object storage")
}

// storeEffectivePrefix is the prefix a record's variables are delivered
// under. A record with no declaration at all is not a shape this file can
// write — the create door always writes `declared` — but the operator walks
// and hand-repaired records both exist, so the fallback is the same default a
// fresh declaration would take rather than an empty prefix that would render
// variables named "_BUCKET".
func storeEffectivePrefix(rec *objstore.Record) string {
	if rec != nil && rec.Declared != nil && rec.Declared.EnvPrefix != "" {
		return rec.Declared.EnvPrefix
	}
	return objstore.DefaultEnvPrefix
}

// storeReply is the ONE answer shape both doors give, and the one the CLI
// (`carlos store status`) and the operator doors parse. Kept in a single
// function so create and status can never drift into describing the same
// record differently — a create that reported a different `pending_finish`
// from the status call right after it would be worse than no field at all.
//
// The record is echoed whole. Its three blocks are null-or-present, which is
// exactly the tri-state a client needs to say "declared, waiting for an
// operator" apart from "provisioned": an empty object for an absent block
// would make those indistinguishable without inspecting fields.
//
// env_names is the SET OF NAMES this store delivers under its effective
// prefix, in delivery order, and it includes the endpoint name only when the
// store is provisioned WITH one. A deployment that provisions no endpoint
// never writes that variable, so listing it would send someone hunting for a
// variable nothing will ever set.
//
// missing_vars is the same list filtered to what has NOT arrived in the app's
// config bundle, and it is computed ONLY for a provisioned store: before
// provisioning there is no bucket, no key and nothing owed, so reporting four
// missing variables would describe a healthy waiting-for-an-operator store as
// a broken one. Both lists are always present and never null — a client reads
// them rather than testing for absence.
//
// backend is the DEPLOYMENT's backend name, "" when none is configured, and
// it is here because without it `status` cannot answer the question a waiting
// member actually has: is my declaration queued behind an operator, or does
// this deployment have no object storage at all and never will? The
// no-infra-access rule (CLAUDE.md) says the command alone must complete the
// job, and "declared, nothing happening" with no way to tell those apart
// fails it. Disclosure-wise it is the same class as secrets_pubkey and the
// apps domain: a deployment-wide fact about the platform, carrying nothing
// about any tenant, and every member of it can already see the consequences.
func (s *Server) storeReply(ctx context.Context, acct *Account, app string, rec *objstore.Record) (map[string]any, error) {
	prefix := storeEffectivePrefix(rec)
	wantEndpoint := rec.Provisioned != nil && rec.Provisioned.Endpoint != ""
	bucket, region, endpoint, accessKey, secretKey := objstore.EnvNames(prefix)
	names := []string{bucket, region}
	if wantEndpoint {
		names = append(names, endpoint)
	}
	names = append(names, accessKey, secretKey)
	missing := []string{}
	if rec.Provisioned != nil {
		got, err := objstore.EnvDelivered(ctx, s.cfg.Releases, acct.Sqid, app, prefix, wantEndpoint)
		if err != nil {
			return nil, err
		}
		missing = append(missing, got...)
	}
	return map[string]any{
		"app":         app,
		"backend":     s.cfg.StoreDeployment.Backend,
		"declared":    rec.Declared,
		"grant":       rec.Grant,
		"provisioned": rec.Provisioned,
		"env_names":   names,
		// A rotation that minted a new key but has not yet deleted the old
		// one. The member-visible half of §6's two-step: until it is finished,
		// two credentials open this bucket.
		"pending_finish": rec.Provisioned != nil && rec.Provisioned.PrevKeyID != "",
		"missing_vars":   missing,
	}, nil
}

// handleAPIStoreCreate answers `carlos store create`: record that this app
// wants object storage, under a chosen (or default) env prefix. It is a
// REQUEST, not a provisioning — nothing exists in the backend when this
// returns 200, and on a deployment with no backend configured at all the
// declaration simply waits for an operator who can grant it. That is
// deliberate: a member cannot see whether their deployment has a backend, and
// making them find out by being refused would teach them nothing they could
// act on, while the declaration itself is what an operator needs to act.
//
// The doors, in order, and why this order — handleAPIRestart's exactly:
//
//	token           — cliUser's one 401, before any name is resolved.
//	account+app 404 — apiAccountApp: an unknown account, someone else's
//	                  account and an app that isn't there are one answer, so
//	                  probing this door teaches a stranger nothing. It also
//	                  means a TRASHED app cannot declare a store: the live-apps
//	                  lookup simply doesn't answer for it.
//	rate limit      — the shared `write` budget, keyed on the ADDRESS like
//	                  promote's: a budget belongs to the person, not the
//	                  terminal.
//	Releases nil    — 503. The declaration IS a bucket object; a console with
//	                  no bucket has nowhere to put it and must not answer as
//	                  if it had.
//	prefix          — refused before the first store call, so a corrected
//	                  retry starts from exactly the state the caller left.
//
// A JSON BODY IS REQUIRED, even to take the default: readJSON's
// content-type-and-decode is shared by every CLI door, so `{}` is the empty
// request here — not a zero-length body, which decodes as malformed like
// anywhere else.
//
// IDEMPOTENT by design: re-declaring the same prefix refreshes `at`/`by` and
// answers 200. `carlos store create` is a thing people re-run — after a failed
// grant, from a second terminal, from a deploy script — and turning the second
// run into an error would make the safe verb the scary one.
func (s *Server) handleAPIStoreCreate(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	if !s.cli.write.allow(addr, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests — wait a minute and try again")
		return
	}
	if s.cfg.Releases == nil {
		storeNoBucket(w)
		return
	}
	var req struct {
		EnvPrefix string `json:"env_prefix"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	prefix := strings.TrimSpace(req.EnvPrefix)
	if prefix == "" {
		prefix = objstore.DefaultEnvPrefix
	}
	if !objstore.ValidEnvPrefix(prefix) {
		// The charset is named rather than described: the caller has to be
		// able to fix their own prefix from this sentence alone, and the
		// regexp is shorter than the English for it.
		jsonError(w, http.StatusBadRequest,
			fmt.Sprintf("invalid env prefix %q — want ^[A-Z][A-Z0-9_]{0,31}$ (e.g. %s)", req.EnvPrefix, objstore.DefaultEnvPrefix))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
	defer cancel()
	rec, etag, err := objstore.Get(ctx, s.cfg.Releases, acct.Sqid, app)
	if err != nil {
		// Logged, not returned: a store error carries bucket names, endpoints
		// and request ids. The caller gets the fixed sentence, and a retry is
		// safe — nothing was written.
		log.Printf("console: api store read %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, "could not read the store record — try again")
		return
	}
	if rec == nil {
		rec = &objstore.Record{}
	}
	// THE PREFIX IS FIXED ONCE AN OPERATOR HAS GRANTED. The delivered names
	// are what a RUNNING app reads; renaming them would leave it looking for
	// variables nothing will write again, while the old ones linger in its
	// config pointing at a live credential. The refusal names the only honest
	// way out rather than pretending this is a retry-able race.
	//
	// The guard keys on the GRANT, not on `provisioned`, because the grant
	// walk is a sequence and its middle is exactly where a rename does the
	// damage: the grant block is written first (§5 step 1) and the delivered
	// variables land several steps before `provisioned` does. A re-declare
	// squeezed into that window would be accepted under the old rule, and the
	// vars already written under the OLD prefix would then be orphaned —
	// nothing rewrites them, nothing reaps them, and they name a key the next
	// pass revokes. Same widening Tasks 5 and 6 made to their own guards, for
	// the same window.
	if (rec.Grant != nil || rec.Provisioned != nil) && storeEffectivePrefix(rec) != prefix {
		// Two sentences for two true states: an operator has GRANTED but the
		// walk has not finished, versus a store that is fully provisioned. The
		// way out is the same either way, and it is the half of the sentence
		// that matters — but telling someone their store is "already
		// provisioned" when no bucket exists yet is exactly the kind of
		// confident lie an operator then has to talk them out of.
		if rec.Provisioned == nil {
			jsonError(w, http.StatusConflict,
				"a store grant is already under way — the env prefix is fixed; destroy and re-create to change it")
			return
		}
		jsonError(w, http.StatusConflict,
			"store already provisioned — the env prefix is fixed; destroy and re-create to change it")
		return
	}
	rec.Declared = &objstore.Declared{EnvPrefix: prefix, At: time.Now().UTC(), By: addr}
	if _, err := objstore.Put(ctx, s.cfg.Releases, acct.Sqid, app, rec, etag); err != nil {
		if errors.Is(err, release.ErrCASConflict) {
			// Someone else wrote this record between our read and our write —
			// plausibly the operator's grant landing. Re-read and re-ask; this
			// door deliberately does not retry, because the thing it would be
			// overwriting is the half it doesn't own.
			jsonError(w, http.StatusConflict, "the store record changed underneath you — try again")
			return
		}
		log.Printf("console: api store create %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, "could not record the store — nothing was declared; try again")
		return
	}
	// Audited, unlike a read: this is the request an operator will act on by
	// spending money in the deployment's own cloud account, so who asked and
	// under what prefix has to be visible to anyone reading rows.
	s.audit(acct, app, addr, "store-create", "declared a store with env prefix "+prefix+" (cli)")
	// No bumpSerial: nothing a box reads has changed. See the file comment.
	out, err := s.storeReply(ctx, acct, app, rec)
	if err != nil {
		log.Printf("console: api store reply %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, "the store was declared, but its status could not be read — try `carlos store status`")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleAPIStoreGet answers `carlos store status`: the whole record plus the
// two things a member with no box access cannot see any other way — which
// delivered variables have not arrived in the app's config, and whether a
// rotation is still half-done.
//
// THE 404 HERE SPEAKS, and that is not a weakening of the gate above it. It
// fires only AFTER apiAccountApp has proved the caller is a member of the
// account and that the app exists, so the sentence tells them nothing they
// were not already entitled to. apiAccountApp's OWN refusals stay
// byte-identical with http.NotFound's, which is what keeps a stranger from
// learning that an account, an app or a store exists at all.
//
// Not rate limited, matching every other read door: an exhausted write budget
// must not blind a member to the state of what they already asked for.
func (s *Server) handleAPIStoreGet(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	if s.cfg.Releases == nil {
		storeNoBucket(w)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), storeTimeout)
	defer cancel()
	rec, _, err := objstore.Get(ctx, s.cfg.Releases, acct.Sqid, app)
	if err != nil {
		log.Printf("console: api store status %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, "could not read the store record — try again")
		return
	}
	if rec == nil {
		// A state, not a failure — and a 404 rather than an empty record,
		// because "no store" and "a store with nothing filled in yet" are
		// genuinely different things for the CLI to print.
		jsonError(w, http.StatusNotFound, "no store is declared for this app — run `carlos store create`")
		return
	}
	out, err := s.storeReply(ctx, acct, app, rec)
	if err != nil {
		log.Printf("console: api store delivery %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, "could not read the store's config delivery — try again")
		return
	}
	writeJSON(w, http.StatusOK, out)
}
