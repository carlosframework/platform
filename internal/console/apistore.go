// The CLI's object-storage API (issue #55): `carlos store create` declares
// that an app wants a bucket, `carlos store status` answers what became of
// that request, and grant/rotate/finish drive the walks that make it real.
// Every door here sits behind the same apiAccountApp gate as
// ship/promote/config — an unknown account, an unknown app and someone else's
// account are one byte-identical 404.
//
// THREE AUTHORS, TWO AUTHORITIES. A store record has three blocks for three
// actors (spec §4): the member DECLARES, a deployment operator GRANTS, and
// the console's own walk records what it PROVISIONED. Declaring and rotating
// are MEMBER verbs — they ask for, or cycle, an estate that costs the
// deployment nothing new — and they need a bearer token and nothing else.
// Granting is the one verb that spends money in the DEPLOYMENT's own cloud
// account, so it needs an address on CARLOS_STORE_OPERATORS as well
// (Config.StoreOperators). That check runs AFTER the member gate on purpose:
// a 403 handed to a stranger would confirm which accounts and apps exist.
// This is the deployment's first explicit operator-identity gate (spec §3).
//
// NOTHING SECRET CROSSES THESE DOORS, in either direction. The record holds
// bucket names, an IAM user, and access key IDs; the secret half of a key
// exists only sealed inside the app's config bundle and is never written to
// the record at all (objstore.Record's doc comment). Key IDs are echoed
// deliberately — `status` prints them so a member can tell which credential
// their app is running on, and match it against a rotation.
//
// THE SERIAL BUMPS EXACTLY WHERE CONFIG MOVED. Declaring changes nothing a
// box reads, and neither does finishing a rotation (it deletes a key in the
// backend and forgets it in the record); both are silent. Grant and rotate
// write the app's config bundle, so both announce, and the fleet picks the new
// credentials up in seconds instead of at the hourly floor.
//
// Spec: docs/superpowers/specs/2026-08-10-object-storage-primitive-design.md
// §3, §4, §5, §7, §8.
package console

import (
	"context"
	"crypto/ecdh"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/usage"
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
// no-infra-access rule (AGENTS.md) says the command alone must complete the
// job, and "declared, nothing happening" with no way to tell those apart
// fails it. Disclosure-wise it is the same class as secrets_pubkey and the
// apps domain: a deployment-wide fact about the platform, carrying nothing
// about any tenant, and every member of it can already see the consequences.
// storeMintsKeys and storeIsolation read the backend's self-description for
// the API reply, answering the shape of a deployment with NO backend the same
// way storeReply's "backend" does: an empty/false answer a client can render
// as "this deployment has no object storage" rather than a nil dereference.
func storeMintsKeys(p objstore.Provisioner) bool {
	return p != nil && p.Capabilities().MintsKeys
}

func storeIsolation(p objstore.Provisioner) string {
	if p == nil {
		return ""
	}
	return string(p.Capabilities().Isolation)
}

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
		"app":     app,
		"backend": s.cfg.StoreDeployment.Backend,
		// What this deployment's backend can do for itself, and how a
		// delivered credential is confined. Both are deployment-wide facts a
		// member cannot see any other way, and both change what the member's
		// own next command is: mints_keys false means a rotation needs an
		// operator with a key pair rather than being the member's own 2am
		// safety verb, and isolation "none" means the credential in their
		// config reaches more than their own bucket. Hiding either would
		// leave `store status` describing an AWS-shaped estate to somebody
		// who does not have one.
		"mints_keys":  storeMintsKeys(s.cfg.StoreProvisioner),
		"isolation":   storeIsolation(s.cfg.StoreProvisioner),
		"declared":    rec.Declared,
		"grant":       rec.Grant,
		"provisioned": rec.Provisioned,
		"env_names":   names,
		// A rotation that minted a new key but has not yet deleted the old
		// one. The member-visible half of §6's two-step: until it is finished,
		// two credentials open this bucket.
		"pending_finish": rec.Provisioned != nil && rec.Provisioned.PrevKeyID != "",
		"missing_vars":   missing,
		// The bucket's size from the daily storage sweep, absent until a
		// sweep has measured this store. See storeSize.
		"size": s.storeSize(ctx, acct, app, rec),
	}, nil
}

// storeSizeLookback is how many UTC days storeSize walks back looking for a
// storage sweep. The sweep runs on the console's first hourly economics wake
// of each day, so today or yesterday normally answers; a week covers a
// console that was down for a while, and anything older is too stale to
// print as the bucket's size.
const storeSizeLookback = 7

// storeSizeReply is the "size" block of `carlos store status`. It is copied
// from the storage sweep (usage/storage/<date>.json) and is NOT measured on
// this request: sizing a bucket means listing every object in it, which is
// what the daily sweep already does once. Unswept means the sweep ran but
// could not size this store (bad credential, endpoint down), and then
// StoreBytes is meaningless. BucketBytes is the app's own files in the
// deployment bucket (releases, config), a separate figure from its store.
type storeSizeReply struct {
	AsOf        string `json:"as_of"`
	StoreBytes  int64  `json:"store_bytes"`
	Unswept     bool   `json:"unswept,omitempty"`
	BucketBytes int64  `json:"bucket_bytes"`
}

// storeSize finds the newest storage sweep that measured this app's store,
// or nil. A sweep dated before the store was granted is skipped: that sweep
// had nothing to size, and its StoreBytes of 0 would read as an empty
// bucket. Read failures are logged and answer nil; the size is an
// annotation on status, never a reason for status to fail.
func (s *Server) storeSize(ctx context.Context, acct *Account, app string, rec *objstore.Record) *storeSizeReply {
	if rec.Provisioned == nil {
		return nil
	}
	granted := rec.Provisioned.At
	if rec.Grant != nil && !rec.Grant.At.IsZero() {
		granted = rec.Grant.At
	}
	key := acct.Sqid + "/" + app
	now := time.Now()
	for i := 0; i < storeSizeLookback; i++ {
		date := usage.DayOf(now.AddDate(0, 0, -i))
		if date < usage.DayOf(granted) {
			return nil
		}
		raw, _, err := s.cfg.Releases.Get(ctx, usage.StorageDayKey(date))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			log.Printf("console: api store size %s: %v", usage.StorageDayKey(date), err)
			return nil
		}
		var day usage.StorageDay
		if err := json.Unmarshal(raw, &day); err != nil {
			log.Printf("console: api store size: parse %s: %v", usage.StorageDayKey(date), err)
			return nil
		}
		st, ok := day.Apps[key]
		if !ok {
			return nil
		}
		// The sweep for the grant's own day may have run before the grant.
		// Its 0 cannot be told apart from an empty bucket, so it is not
		// shown; the next day's sweep answers.
		if date == usage.DayOf(granted) && st.StoreBytes == 0 && !st.StoreUnswept {
			return nil
		}
		return &storeSizeReply{AsOf: date, StoreBytes: st.StoreBytes,
			Unswept: st.StoreUnswept, BucketBytes: st.BucketBytes}
	}
	return nil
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
	p, _ := principalFrom(r.Context())
	if !s.allowWrite(p, time.Now()) {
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

// ---- the walk doors: grant, rotate, finish -----------------------------------

// storeGrantTimeout bounds the grant walk. Longer than storeTimeout because a
// grant is not one round trip: it creates a bucket, an IAM principal with an
// inline policy, and a key, then writes config and the record. Bucket creation
// alone can take seconds on a cold region, and a walk cut off mid-sequence
// costs the operator a re-run they shouldn't need.
const storeGrantTimeout = 60 * time.Second

// storeRotateTimeout bounds rotate and finish. Both act on an estate that
// already exists — delete, reap, mint, deliver — so they are shorter than a
// grant but still well past the 15s a single object write gets.
const storeRotateTimeout = 30 * time.Second

// storeTeardownTimeout bounds a Teardown walk, wherever it is driven from (the
// browser destroy door and the purge door, appsettings.go and ownership.go).
// A grant's ceiling for a walk with a grant's shape and one step a grant does
// not have: EmptyBucket is PAGINATED precisely because a real bucket does not
// empty in one call, so a customer's store can be many round trips before the
// bucket, the principal and the config write even begin. Under storeTimeout's
// 15s — a ceiling documented for a SINGLE round trip — the deadline would land
// mid-walk and be reported as a backend that could not be reached, which is
// the wrong thing to tell someone whose store is simply large.
const storeTeardownTimeout = 60 * time.Second

// storeOperator reports whether this address may drive the grant door.
//
// EXACT MATCH ON THE CANONICAL FORM, never a fold. Every address entry point
// in this codebase ASCII-lowercases on the way in (sign-in, team-add, the
// materialize pass, `console member`), so the address on a CLI token is
// already canonical; the list entry is lowercased and trimmed here so an
// operator who typed Alice@Keymail.dev into a unit file still matches.
//
// strings.EqualFold would be the obvious way to write that and is WRONG for
// the highest-authority gate in the API: it applies Unicode simple folding, in
// which U+017F (ſ, long s) folds to "s" — and ſ is already lowercase, so it
// survives every ToLower on the way in. ValidAddress permits it (anything
// without whitespace and with an @). With a fold, owner@example.teſt would
// match an allowlist entry of owner@example.test and be handed the authority
// to spend the deployment's money.
//
// Empty list is fail-closed — the loop simply never matches — which is the
// right direction for a gate on spending.
func (s *Server) storeOperator(addr string) bool {
	for _, op := range s.cfg.StoreOperators {
		if strings.ToLower(strings.TrimSpace(op)) == addr {
			return true
		}
	}
	return false
}

// storeWalkGates are the gates every store WALK door shares, after the caller
// has resolved the member (and, for grant, checked the operator allowlist):
// the write budget, a bucket to record into, and a backend to act on.
//
// The provisioner check is here rather than inside the walks because a
// deployment with no object storage is a configuration fact, not a failure of
// this request: the member's declaration still stands and the sentence names
// the variable that would wire it up, which is the only thing the person
// reading it can do about it.
func (s *Server) storeWalkGates(w http.ResponseWriter, p Principal) bool {
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests — wait a minute and try again")
		return false
	}
	if s.cfg.Releases == nil {
		storeNoBucket(w)
		return false
	}
	if s.cfg.StoreProvisioner == nil {
		jsonError(w, http.StatusServiceUnavailable,
			"object storage is not configured for this deployment (CARLOS_STORE_BACKEND)")
		return false
	}
	return true
}

// storeSealKey is the gate that says: no sealing key, no minting.
//
// A credential this console cannot seal is one it cannot DELIVER, and a key
// minted without delivery is the worst state in the system — it exists in the
// backend, it is billable, its secret died in this process, and only a reap
// finds it again. So grant and rotate refuse before the first backend call
// rather than after. Finish does not call this at all: it seals nothing.
func (s *Server) storeSealKey(w http.ResponseWriter) (*ecdh.PublicKey, bool) {
	if s.cfg.SecretsPub == "" {
		jsonError(w, http.StatusServiceUnavailable,
			"this console has no secrets key (CARLOS_SECRETS_PUBKEY) — it cannot deliver a store credential, so it will not mint one")
		return nil, false
	}
	pub, err := appconfig.ParsePublicKey(s.cfg.SecretsPub, "CARLOS_SECRETS_PUBKEY")
	if err != nil {
		// Logged with the parse detail, answered without it: the caller cannot
		// fix this console's configuration and the sentence they get is the one
		// that tells the operator where to look.
		log.Printf("console: api store seal key: %v", err)
		jsonError(w, http.StatusServiceUnavailable,
			"this console's secrets key (CARLOS_SECRETS_PUBKEY) cannot be read — it cannot deliver a store credential, so it will not mint one")
		return nil, false
	}
	return pub, true
}

// storeBucketName is the bucket a record names, for an audit line: what was
// provisioned if the walk got that far, otherwise what the grant chose.
func storeBucketName(rec *objstore.Record) string {
	switch {
	case rec == nil:
		return ""
	case rec.Provisioned != nil:
		return rec.Provisioned.Bucket
	case rec.Grant != nil:
		return rec.Grant.Bucket
	}
	return ""
}

// storeWalkReply is the shared tail of all three walk doors: render the same
// answer shape the member doors give, from the record the walk just wrote.
// A walk that succeeded and a reply that could not be rendered are different
// events, and the sentence says so — the thing was done, go and look at it —
// because telling someone their grant failed when it didn't is how a second
// grant gets run over a live estate.
func (s *Server) storeWalkReply(ctx context.Context, w http.ResponseWriter, acct *Account, app string, rec *objstore.Record) {
	out, err := s.storeReply(ctx, acct, app, rec)
	if err != nil {
		log.Printf("console: api store reply %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway,
			"the store changed, but its status could not be read — run `carlos store status`")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// storeSuppliedCredential turns the two optional body fields into the walk's
// optional Credential. Both blank is nil — the ordinary request on every
// minting backend — and anything else is passed through for the walk to
// judge, including a half-filled pair, which ErrCredentialRequired names
// better than a second copy of the rule here could.
func storeSuppliedCredential(accessKeyID, secretKey string) *objstore.Credential {
	accessKeyID, secretKey = strings.TrimSpace(accessKeyID), strings.TrimSpace(secretKey)
	if accessKeyID == "" && secretKey == "" {
		return nil
	}
	return &objstore.Credential{AccessKeyID: accessKeyID, SecretKey: secretKey}
}

// storeCredentialRefusal answers the five ways a supplied key pair can be
// wrong, and reports whether it answered. Shared by the grant and rotate
// doors because both take the same pair and both owe the same sentences.
//
// Every one of these is a 4xx that has spent NOTHING: the walk checks them
// before it touches a backend (objstore.checkCredential's doc says why that
// matters here more than elsewhere — the repair is a human in the provider's
// web console, not a retry). So each message names the next action rather
// than apologising, and none of them says "re-run to resume", which is the
// grant's sentence for a half-finished walk and would be a lie about these.
//
// ErrPolicyNotEnforced is the odd one out: it IS a walk that ran, and it fails
// the grant on purpose, because the bucket policy is the only thing confining
// the credential on that backend. Its own message names both repairs.
func (s *Server) storeCredentialRefusal(w http.ResponseWriter, err error) bool {
	switch {
	case errors.Is(err, objstore.ErrCredentialRequired):
		jsonError(w, http.StatusBadRequest,
			"this deployment's storage backend ("+s.cfg.StoreDeployment.Backend+") has no API for creating keys, so CARLOS cannot mint one — create an S3 key in your provider's console and pass it with --access-key and --secret-key")
		return true
	case errors.Is(err, objstore.ErrCredentialNotWanted):
		jsonError(w, http.StatusBadRequest,
			"this deployment's storage backend ("+s.cfg.StoreDeployment.Backend+") mints its own keys — drop --access-key and --secret-key, and treat the pair you just sent as exposed")
		return true
	case errors.Is(err, objstore.ErrCredentialUnchanged):
		jsonError(w, http.StatusConflict,
			"that is the key this app is already using — a rotation needs a key you have just created, not the current one")
		return true
	case errors.Is(err, objstore.ErrSuppliedIsConsoleKey):
		jsonError(w, http.StatusBadRequest,
			"that is this deployment's own store-admin key — it opens every app's bucket, so it must not be delivered to one app; create a key of its own")
		return true
	case errors.Is(err, objstore.ErrPolicyNotEnforced):
		jsonError(w, http.StatusBadGateway,
			"this store did not enforce the bucket policy CARLOS wrote, so the supplied key would not be confined to this app's bucket — nothing was delivered; check CARLOS_STORE_PRINCIPAL_TEMPLATE matches how this provider spells principals, or set CARLOS_STORE_BUCKET_POLICY=off to grant without per-bucket isolation")
		return true
	case errors.Is(err, objstore.ErrNotAdopter):
		// A wiring bug in this build, not anything the operator did.
		log.Printf("console: api store: backend %q reports it cannot mint but implements no adopt path", s.cfg.StoreDeployment.Backend)
		jsonError(w, http.StatusInternalServerError,
			"this console's storage backend is misconfigured — it can neither mint a key nor accept one")
		return true
	}
	return false
}

// handleAPIStoreGrant answers `carlos store grant`: provision the declared
// store and deliver its credentials. THIS IS THE AUTHORITY DOOR — the one
// request in the whole API that creates a bucket, mints an IAM key and starts
// a bill in the deployment's own cloud account.
//
// The doors, in order, and why this order:
//
//	token           — cliUser's one 401, before any name is resolved.
//	account+app 404 — apiAccountApp, FIRST and before the allowlist. An
//	                  operator is not automatically a member: eve holding the
//	                  operator role must still get the same 404 for an account
//	                  she isn't in that a stranger gets, or this door becomes
//	                  the one place in the API that confirms an account or an
//	                  app exists. Spec §3 wants both — the operator allowlist
//	                  AND account membership.
//	allowlist       — 403, naming CARLOS_STORE_OPERATORS. Safe to speak here:
//	                  the caller has already proved membership, so all they
//	                  learn is what authority THEY lack.
//	rate limit      — the shared write budget, keyed on the ADDRESS.
//	Releases nil    — 503; the record and the delivered config are both bucket
//	                  objects.
//	backend nil     — 503, naming CARLOS_STORE_BACKEND: this deployment has no
//	                  object storage at all, which is the one thing the member
//	                  who declared could not see for themselves.
//	seal key        — 503. Cannot seal → cannot deliver → MUST NOT MINT.
//	bucket name     — 400 before any backend call. An adopt name is
//	                  interpolated into the IAM policy's resource ARN, so an
//	                  unchecked one is a scope nobody meant to grant. The walk
//	                  validates it too (objstore.ValidBucketName, the same
//	                  function) — this copy exists so the refusal is a clean
//	                  400 with the name in it rather than a 502.
//
// IDEMPOTENT, because the walk is: re-running over a healthy store is a no-op
// that mints nothing. A re-run over a DRIFTED one — a delivered variable
// unset, a key gone from the backend — repairs it by reaping and re-minting,
// which means the app's key CHANGES. That is the repair working as designed
// (§5), and it is why the client sentence for a failed grant says "re-run to
// resume" rather than promising nothing will move.
func (s *Server) handleAPIStoreGrant(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	if !s.storeOperator(addr) {
		jsonError(w, http.StatusForbidden,
			"store grants need a deployment operator (CARLOS_STORE_OPERATORS)")
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.storeWalkGates(w, p) {
		return
	}
	pub, ok := s.storeSealKey(w)
	if !ok {
		return
	}
	// The body carries a bucket to ADOPT instead of minting, and — only for a
	// backend with no credential API — the key pair the operator created by
	// hand. `{}` is the ordinary request, as on the create door.
	var req struct {
		Bucket      string `json:"bucket"`
		AccessKeyID string `json:"access_key_id"`
		SecretKey   string `json:"secret_key"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	bucket := strings.TrimSpace(req.Bucket)
	if bucket != "" && !objstore.ValidBucketName(bucket) {
		jsonError(w, http.StatusBadRequest,
			fmt.Sprintf("invalid bucket name %q — want 3-63 characters of lowercase letters, digits, dots and hyphens, starting and ending alphanumeric", req.Bucket))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), storeGrantTimeout)
	defer cancel()
	rec, err := objstore.Grant(ctx, s.cfg.Releases, s.cfg.StoreProvisioner, s.cfg.StoreDeployment,
		pub, acct.Sqid, app, addr,
		objstore.GrantOpts{AdoptBucket: bucket, Credential: storeSuppliedCredential(req.AccessKeyID, req.SecretKey)},
		time.Now())
	switch {
	case s.storeCredentialRefusal(w, err):
		return
	case errors.Is(err, objstore.ErrNotDeclared):
		// The operator's verb never invents the member's half: the env prefix
		// is the member's choice and there is nothing to deliver into.
		jsonError(w, http.StatusConflict,
			"no store is declared for this app — run `carlos store create` first")
		return
	case err != nil:
		// Logged, not returned: a backend error carries bucket names, ARNs,
		// endpoints and request ids. The client sentence promises exactly what
		// the walk's ordering guarantees — every resource this walk created is
		// named by a record it wrote before creating it, so nothing is stranded
		// where only a bill would find it — and the fix is to run the same verb
		// again, which resumes from wherever it stopped.
		log.Printf("console: api store grant %s/%s (bucket %q): %v", acct.Sqid, app, bucket, err)
		jsonError(w, http.StatusBadGateway,
			"could not provision the store — nothing unrecorded was left behind; re-run the grant to resume")
		return
	}
	s.audit(acct, app, addr, "store-grant", "granted a store in bucket "+storeBucketName(rec)+" (cli)")
	// The app's config bundle changed: boxes read config only when the serial
	// moves, so without this the credentials sit in the bucket until the hourly
	// pass and the app keeps failing to reach a store it has been given.
	s.bumpSerial(ctx)
	s.storeWalkReply(ctx, w, acct, app, rec)
}

// handleAPIStoreRotate answers `carlos store rotate`: mint a fresh key,
// deliver it, and leave the OLD key live until an explicit finish.
//
// A MEMBER VERB, not an operator one (spec §8, and the route table in §10).
// Rotation spends nothing new — it cycles a credential inside an estate an
// operator already granted — and the person who needs it most is a member who
// has just leaked a key at 2am. Making them find a deployment operator first
// would make the safety verb the slow one. The gates are therefore create's,
// plus the two 503s that any minting door owes: a backend to mint in and a key
// to seal with.
//
// The overlap the walk leaves behind is the point: adoption swaps a symlink,
// it does not restart processes, so at the instant new credentials land there
// are still hosts and hibernating tenants holding the old pair. `pending_finish`
// in the reply is how a member sees that window is open.
func (s *Server) handleAPIStoreRotate(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.storeWalkGates(w, p) {
		return
	}
	pub, ok := s.storeSealKey(w)
	if !ok {
		return
	}
	// The body is empty on a minting backend — a rotation there has no
	// arguments, and handleAPIRestart, the other verb whose whole request is
	// "do the thing to this app", reads none either, so a CLI can POST with
	// nothing at all. On a backend with no credential API it carries the
	// replacement pair the operator made by hand, because there is nothing
	// here that could produce one.
	var req struct {
		AccessKeyID string `json:"access_key_id"`
		SecretKey   string `json:"secret_key"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), storeRotateTimeout)
	defer cancel()
	rec, err := objstore.Rotate(ctx, s.cfg.Releases, s.cfg.StoreProvisioner, pub, acct.Sqid, app,
		storeSuppliedCredential(req.AccessKeyID, req.SecretKey), time.Now())
	switch {
	case s.storeCredentialRefusal(w, err):
		return
	case errors.Is(err, objstore.ErrNotProvisioned), errors.Is(err, objstore.ErrNotDeclared):
		// Rotation edits an existing estate; it never creates one, because the
		// coordinates it reseals come from the record and there is no
		// defensible guess for them. The repair for this state is a grant.
		jsonError(w, http.StatusConflict,
			"no provisioned store to rotate — grant one first")
		return
	case errors.Is(err, release.ErrCASConflict):
		// A concurrent write to the record. NOT a failed rotation: by the time
		// the walk reaches its final Put it has already minted a key and
		// delivered it into the app's config, so telling the caller nothing
		// happened would send them looking for a key that is already live. The
		// honest instruction is to run it again, which converges.
		log.Printf("console: api store rotate %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusConflict,
			"another rotation is in progress — re-run to converge")
		return
	case err != nil:
		log.Printf("console: api store rotate %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway,
			"could not rotate the store credential — nothing unrecorded was left behind; re-run the rotation to resume")
		return
	}
	key := ""
	if rec.Provisioned != nil {
		key = rec.Provisioned.KeyID
	}
	// Key ids are not secrets — `status` prints them — and the audit row is
	// where a member later matches "which credential did we cut over to".
	s.audit(acct, app, addr, "store-rotate", "rotated the store credential to key "+key+" (cli)")
	s.bumpSerial(ctx)
	s.storeWalkReply(ctx, w, acct, app, rec)
}

// handleAPIStoreRotateFinish answers `carlos store rotate -finish`: delete the
// previous key and stop naming it. The member's explicit "nothing is using it
// any more" — the one destructive step in the rotation state machine, which is
// why it is a verb someone asks for rather than a timer.
//
// TWO DIFFERENCES from its siblings, both deliberate:
//
// It needs NO SEALING KEY. Finishing delivers nothing — the app has been
// reading the current key since the rotation — so a console that has lost its
// CARLOS_SECRETS_PUBKEY can still close a two-key window. Requiring the key
// uniformly would be tidier and would strand exactly the deployment that most
// needs to retire a credential.
//
// It does NOT bump the serial. No object a box reads changed: the delivered
// config is untouched, and the record is console-side. Waking the fleet to
// tell it a key it never held is gone would be pure noise.
func (s *Server) handleAPIStoreRotateFinish(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.storeWalkGates(w, p) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), storeRotateTimeout)
	defer cancel()
	rec, err := objstore.RotateFinish(ctx, s.cfg.Releases, s.cfg.StoreProvisioner, acct.Sqid, app)
	switch {
	case errors.Is(err, objstore.ErrNotProvisioned):
		jsonError(w, http.StatusConflict,
			"no provisioned store to rotate — grant one first")
		return
	case errors.Is(err, objstore.ErrNoPendingFinish):
		// Refused rather than succeeding vacuously: a member who believes they
		// just retired the old key, when an earlier finish already did, has a
		// different picture of the estate than the estate does.
		jsonError(w, http.StatusConflict, "no rotation is pending finish")
		return
	case err != nil:
		log.Printf("console: api store rotate finish %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway,
			"could not finish the rotation — the previous key may still be live; re-run to resume")
		return
	}
	key := ""
	if rec.Provisioned != nil {
		key = rec.Provisioned.KeyID
	}
	s.audit(acct, app, addr, "store-rotate-finish",
		"finished the rotation — the store now runs on key "+key+" alone (cli)")
	// No bumpSerial: see the doc comment.
	s.storeWalkReply(ctx, w, acct, app, rec)
}
