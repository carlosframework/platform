// The CLI's config API: `carlos env` and `carlos secrets` reading and
// writing an app's config bundles THROUGH the console, so "give Vicky deploy
// access" stops meaning "give Vicky the deployment bucket's credentials the
// moment her app needs a secret" (issue #43). Three doors, all behind the
// same apiAccountApp gate as ship/promote — an unknown account, an unknown
// app and someone else's account are one byte-identical 404.
//
// WHAT THE CONSOLE LEARNS BY RELAYING THIS: nothing it could not already
// see. Plain env vars it stores and serves in the clear, exactly as the
// bucket does. SECRETS arrive already sealed — `carlos secrets set` seals
// against CARLOS_SECRETS_PUBKEY on the operator's own machine — so what
// crosses this door is an opaque envelope, strictly less sensitive than the
// release artifacts the ship door already accepts. Only a box holding
// CARLOS_SECRETS_KEY can open one, and the console holds no such key by
// design. That is why a sealed envelope may pass through here at all, and
// why an envelope must never come back OUT: the GET door has no field for
// one (see handleAPIConfigGet), and a "secret" var carrying a plaintext
// `value` is refused rather than quietly stripped.
//
// There is NO signing-key check on any door here, unlike promote/rollback:
// config manifests aren't signed. Nothing in the fleet executes because a
// manifest says so (store.go's package comment), so a read-only console —
// one running without CARLOS_RELEASE_KEY — still serves config in full.
//
// Spec: docs/superpowers/specs/2026-08-04-config-console-api-design.md §2.
package console

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/release"
)

// configStoreTimeout bounds every store round trip these handlers make — the
// same 15s its siblings in apicli.go and apiledger.go use, for the same
// reason: a wedged bucket must cost one request 15 seconds, not a console
// goroutine forever. Each handler derives its context from the request's, so
// a client that hangs up still cancels immediately; this only adds a ceiling.
const configStoreTimeout = 15 * time.Second

// configPutMaxBytes caps the PUT door's body — its own cap, not readJSON's
// 8KiB, because sealed envelopes make config writes legitimately larger than
// every other CLI JSON body: an envelope runs ~4/3 the size of the plaintext
// it seals, so one long base64 credential can pass 8KiB alone, and a bulk
// import of a few dozen is routine. 1MiB because a CSB3 envelope (HPKE,
// post-quantum) is about 2.3KB in base64 against about 140 bytes for the
// old one, so 256KiB would refuse a bulk edit that used to fit; 1MiB holds
// about 450 CSB3 secrets in one atomic write (spec decision 15) while
// staying nothing like an upload — the ship door (256MiB) is where real
// bytes belong. The settings form (envform.go) and the team scope step
// (teamScopeBodyMax) take the same cap from here.
const configPutMaxBytes = 1 << 20

// configWriteAllowed is the write budget both MUTATING doors pass, via
// allowWrite (svcprincipal.go), the same picker every other write door here
// uses.
//
// A person is keyed on the ADDRESS, not the token: the principal a write
// budget belongs to is the PERSON, not the terminal they happen to be
// typing on. Keying by token instead would give someone with several live
// tokens an independent budget per token, which is the limit doing less
// than it should, not more. A service is keyed on its NAME, its own budget
// separate from the operator who minted it (issue #220).
//
// The GET door is deliberately unlimited, matching its read-only siblings:
// an exhausted write budget must not blind a CLI to what it already wrote.
func (s *Server) configWriteAllowed(w http.ResponseWriter, p Principal) bool {
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, "too many requests — wait a minute and try again")
		return false
	}
	return true
}

// configBundleName is how a bundle is named back to a human — the same
// vocabulary appconfig.DefaultBundle and the CLI's own `list` header use, so
// an audit row, an error and a response can never disagree about what "" is.
func configBundleName(envName string) string {
	if envName == "" {
		return appconfig.DefaultBundle
	}
	return envName
}

// validAPIEnvironment refuses a bad environment name — from the GET door's
// query parameter or the PUT door's body — before it can reach the store,
// answering 400 itself and reporting whether the caller may proceed. The
// rules are checkConfigEnvironment's (configwrite.go), shared with every
// door that writes config.
func validAPIEnvironment(w http.ResponseWriter, name string) bool {
	if ref := checkConfigEnvironment(name); ref != nil {
		jsonError(w, ref.Status, ref.Msg)
		return false
	}
	return true
}

// configNothingToRemove reports whether err is appconfig's refusal to create
// a bundle for a call that only REMOVES things — `nothing to unset` from
// applyAt, or `nothing to turn off` from SetExecDelivery. A permanent
// conflict a retry can never fix, so it earns a 409 rather than the
// retry-flavored 502 every genuine store failure gets.
//
// A STRING match, like shipImmutableConflict's (apicli.go), and fragile in
// exactly the same way: appconfig exposes no sentinel or typed error for
// this case, so the literal wording of those two fmt.Errorf calls is the
// only signal available (errors.Is/As have nothing to grab onto). If either
// wording changes in appconfig, this silently stops firing and the refusal
// falls back to the 502 below — worth revisiting if appconfig ever grows a
// proper sentinel for it.
//
// No other error from these paths can match: the store's own failures are
// IO/HTTP text, and appconfig's other refusals ("invalid account", "invalid
// var name", the schema check) share no wording with either phrase.
func configNothingToRemove(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "nothing to unset") || strings.Contains(msg, "nothing to turn off")
}

// configStoreError answers a config write that failed: configStoreRefusal's
// mapping (configwrite.go), written as a JSON error.
func (s *Server) configStoreError(w http.ResponseWriter, what string, err error) {
	ref := configStoreRefusal(what, err)
	jsonError(w, ref.Status, ref.Msg)
}

// handleAPIConfigGet answers `carlos env list` / `carlos secrets list` /
// `carlos env environments`: one bundle's vars, the app's environment names,
// and (when this console serves one) the public key a client seals with.
//
// A SECRET'S ENVELOPE IS STRUCTURALLY ABSENT from the answer, not blanked:
// the row for a secret carries only `key` and `kind`, so there is no field
// for ciphertext to occupy even if a future edit forgot why. Only "env"
// vars get a `value` — fail-closed, so a var whose kind is neither (a
// hand-edited manifest, a future kind this binary predates) reveals nothing.
//
// An app that has never been configured answers as an empty bundle rather
// than a 404 — appconfig.Get's own "never configured is not an error"
// convention, which `list` needs since it has nothing to print either way.
// The same is true of a NAMED bundle: appconfig.LoadLayer returns an empty
// manifest and a nil error when the object is absent, so there is no
// not-found case to translate here — a bundle you haven't created yet lists
// empty, at version "none".
//
// The bundle's version and each var's digest (#522) let a caller tell later
// whether the bundle, or one var, has moved since this read.
func (s *Server) handleAPIConfigGet(w http.ResponseWriter, r *http.Request) {
	_, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	envName := strings.TrimSpace(r.URL.Query().Get("environment"))
	if !validAPIEnvironment(w, envName) {
		return
	}
	// A team credential reads only an environment it owns (the scoped
	// registration refused everything else, the default bundle included),
	// and sees only its own environments listed (§4).
	tv, team := teamFrom(r.Context())
	if team && envName == "" {
		http.NotFound(w, r)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), configStoreTimeout)
	defer cancel()
	// One read gives the vars and the version of the bytes they came from
	// (#522): a version taken from a second read could describe a bundle
	// written in between. An absent bundle lists empty, version "none".
	layer, err := appconfig.LoadLayer(ctx, s.cfg.Releases, appconfig.BundleKey(acct.Sqid, app, envName), app)
	m := layer.Manifest
	if err != nil {
		log.Printf("console: api config get %s/%s (%s): %v", acct.Sqid, app, configBundleName(envName), err)
		jsonError(w, http.StatusBadGateway, "could not read the config — try again")
		return
	}
	// A team is authorised on the bytes it is about to be shown, not only
	// on the scope step's earlier read (round 1, P1-2): the bundle can be
	// released or handed to another scope in between, and its new vars,
	// digests and version are then not this caller's. The scope step's
	// answer for a bundle it does not own, byte for byte.
	if team && (!layer.Found || layer.Manifest.OwnerScope != tv.scope) {
		http.NotFound(w, r)
		return
	}
	// Always present, possibly empty: it powers `carlos env environments`
	// without a fourth door, and a client should read the key rather than
	// test for its absence.
	var envs []string
	if team {
		envs, err = tv.ownedNames(ctx, s)
	} else {
		envs, err = appconfig.ListEnvironments(ctx, s.cfg.Releases, acct.Sqid, app)
	}
	if err != nil {
		log.Printf("console: api config environments %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, "could not read the config — try again")
		return
	}
	if envs == nil {
		envs = []string{}
	}
	keys := make([]string, 0, len(m.Vars))
	for k := range m.Vars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	vars := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		v := m.Vars[k]
		// The digest is taken over the stored var, envelope included for a
		// secret; the envelope itself still has no field here.
		row := map[string]any{"key": k, "kind": v.Kind, "digest": appconfig.Digest(v)}
		if v.Kind == "env" {
			row["value"] = v.Value
		}
		vars = append(vars, row)
	}
	out := map[string]any{
		"bundle":       configBundleName(envName),
		"version":      layer.Version,
		"environments": envs,
		"vars":         vars,
	}
	// exec_delivery is emitted for whichever bundle was asked for: since
	// issue #195 it can be set in a named one, where it means "the TCP-addr
	// exec routes bound to this environment get files". Omitted when the
	// bundle is silent on it, rather than reported as the value it
	// INHERITS — the answer describes this bundle, and an inherited value
	// would read as a statement the bundle does not make.
	if m.ExecDelivery != "" {
		out["exec_delivery"] = m.ExecDelivery
	}
	// The key a client seals this app's secrets with, from sealKeyFor (fleet
	// secrets key spec §5.2): the fleet's own key for an app placed on a
	// fleet, the deployment's for one placed nowhere. Public material by
	// design, it only encrypts; serving it is what makes `carlos auth login`
	// sufficient for `carlos secrets set`. Omitted when there is none, so the
	// CLI can tell "no key here" from "empty key".
	//
	// secrets_account is the account a secret for this app is bound to
	// (appconfig.Binding), as the sqid this console resolved the request to;
	// the CLI may only know the account by name. Its presence is how the CLI
	// learns to seal v2, and it is present for every app (hunt H3-M3: the
	// config store refuses a new v1 envelope, which would open in any
	// tenant's config). Only a console from before that omits it for a
	// platform app, and the CLI then seals v1 (discussion #220).
	//
	// On a keyless fleet both are omitted and secrets_keyless_fleet names the
	// caller's own fleet, so the CLI can name the fix (B8). Not a refusal:
	// the same GET serves `env list` and `secrets list`, and the PUT refuses
	// the seal itself.
	sealer, err := s.sealKeyFor(ctx, acct.Sqid, app)
	var keyless errFleetNoSecretsKey
	var unknown errUnknownApp
	switch {
	case errors.As(err, &unknown):
		// The gate saw the app a moment ago; it went since. The gate's own
		// answer.
		http.NotFound(w, r)
		return
	case err == nil:
		out["secrets_pubkey"] = sealer.PublicKeyB64()
		if sealer.Bound() {
			out["secrets_account"] = acct.Sqid
		}
		// The region keys a secret for this app is sealed to as well, one
		// further envelope each (region secrets key spec §5): the same
		// keys the PUT will require. Omitted when the app names no region
		// with a key of its own, which is every app on a deployment
		// without region keys. An older CLI ignores the field, and the PUT
		// then tells it to upgrade.
		if regionKeys := s.sealerRegionKeys(sealer); len(regionKeys) > 0 {
			out["secrets_region_keys"] = regionKeys
			// Each secret of this bundle with no envelope for one of
			// those keys says which regions it is missing for, so
			// `carlos secrets list` can name what to set again. Only
			// names and region codes: nothing of any envelope.
			for i, k := range keys {
				v := m.Vars[k]
				if v.Kind != "secret" {
					continue
				}
				var missing []string
				for _, rk := range regionKeys {
					if _, ok := v.SealedAlso[rk.Fingerprint]; !ok {
						missing = append(missing, rk.Region)
					}
				}
				if len(missing) > 0 {
					vars[i]["missing_regions"] = missing
				}
			}
		}
	case errors.As(err, &keyless):
		out["secrets_keyless_fleet"] = keyless.Fleet
	case errors.Is(err, errNoDeploymentKey), errors.Is(err, errDeploymentKeyUnreadable):
		// A platform app on a console without a usable key: the terminal's
		// own CARLOS_SECRETS_PUBKEY is the only key, as before, and the
		// account is named all the same, so the CLI seals v2.
		if errors.Is(err, errDeploymentKeyUnreadable) {
			log.Printf("console: api config get %s/%s: %v", acct.Sqid, app, err)
		}
		out["secrets_account"] = acct.Sqid
	default:
		log.Printf("console: api config get %s/%s: seal key: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, "could not read the config — try again")
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleAPIConfigPut answers `carlos env set/unset`, `carlos secrets
// set/unset` and `carlos env exec-delivery`: one bundle, one request, one CAS
// write for the set/unset half (appconfig.ApplyIf) — two would mean a
// half-applied request whenever the second lost a race.
//
// With if_version that write is conditional on the bundle's
// version (#522 §4.5): a bundle not at it is a 412 naming the version it is
// at, nothing written. Every set/unset write answers with a receipt (§4.6)
// saying exactly what it did, and the version the whole request left the
// bundle at (configReceiptReread). Versions and digests go to
// this caller only, never to a log line or an audit row: a version of plain
// vars is a hash of plaintext, and an audit reader could test guesses
// against it (R1-1).
//
// EVERY REFUSAL RUNS BEFORE THE FIRST STORE CALL. That is not tidiness: a
// request carrying one good var and one malformed one must leave the bundle
// exactly as it found it, or an operator retrying a corrected request would
// be reasoning about a bundle that already half-moved. (The invariant is
// about REFUSALS, not store failures: a request carrying both a set/unset
// half and exec_delivery is two CAS writes — see the comment at the second
// one — so a store failure between them can land the first half alone. The
// CLI never sends both halves in one request.) It also means a
// garbage envelope is caught HERE, while the person who pasted it is still
// looking at their terminal — accepted now, it would stall the app's whole
// config at render time, hours later, on every host, out of sight
// (appconfig.CheckEnvelope's doc comment).
//
// NOTHING IN AN ERROR, A LOG LINE OR AN AUDIT ROW CARRIES CONTENT. Var NAMES
// do appear in 400s — a caller who sent five vars has to learn which one was
// refused, and the names are not secret (the secrets list shows them). Values
// and envelopes never do.
func (s *Server) handleAPIConfigPut(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.configWriteAllowed(w, p) {
		return
	}
	// No s.cfg.Key check, unlike promote/rollback: config manifests are not
	// signed, so a console with no signing key writes them just as well.
	var req struct {
		Environment string `json:"environment"`
		Message     string `json:"message"`
		Set         map[string]struct {
			Kind     string `json:"kind"`
			Value    string `json:"value"`
			Envelope string `json:"envelope"`
			// SealedTo is the fingerprint of the key the client sealed
			// with; absent from an older CLI (fleet secrets key §5.3).
			SealedTo string `json:"sealed_to"`
			// SealedAlso is one further envelope per region key the
			// config GET named (secrets_region_keys), by that key's
			// fingerprint; absent from a CLI from before region keys
			// (region secrets key spec §5).
			SealedAlso map[string]string `json:"sealed_also"`
		} `json:"set"`
		Unset []string `json:"unset"`
		// A POINTER, so an absent field ("leave it alone") is
		// distinguishable from a present empty one. The wire vocabulary is
		// "file"/"off" rather than "file"/"": a client that forgot to set
		// the field would otherwise be indistinguishable from one asking to
		// turn the flag OFF.
		ExecDelivery *string `json:"exec_delivery"`
		// if_version is deliberately NOT a field here. Whether a request
		// carries a precondition is decided in one place, configIfVersion,
		// from the raw body: a struct field cannot tell an absent member
		// from a null one, and keeps only the last of a repeated one.
	}
	// One read of the whole body, and everything below works from it: the
	// struct and the precondition come from the same bytes (round 3).
	rawBody, ok := readConfigPutBody(w, r, &req)
	if !ok {
		return
	}
	message, ok := checkedActivityMessage(w, req.Message)
	if !ok {
		return
	}
	if len(req.Set) == 0 && len(req.Unset) == 0 && req.ExecDelivery == nil {
		jsonError(w, http.StatusBadRequest, "nothing to do — send set, unset or exec_delivery")
		return
	}
	envName := strings.TrimSpace(req.Environment)
	if !validAPIEnvironment(w, envName) {
		return
	}
	// A team credential writes only an environment it owns or may create
	// (§3's capture rules, teamApplyEnvironment), never the default bundle,
	// never exec_delivery, and never a platform-managed key (§3a).
	tv, team := teamFrom(r.Context())
	if team {
		if envName == "" {
			http.NotFound(w, r)
			return
		}
		if req.ExecDelivery != nil {
			teamRefuse(w, "cannot set exec_delivery")
			return
		}
	}
	// The var rules are checkConfigSets' (configwrite.go), shared with
	// every door that writes config: sorted names, each name before its
	// kind, nothing written on a refusal.
	in := make(map[string]configVarIn, len(req.Set))
	for k, v := range req.Set {
		in[k] = configVarIn{Kind: v.Kind, Value: v.Value, Envelope: v.Envelope, SealedTo: v.SealedTo, SealedAlso: v.SealedAlso}
	}
	keys, sets, ref := checkConfigSets(in)
	if ref != nil {
		ref.writeJSONDoor(w, r)
		return
	}
	// Unset keys are deliberately NOT name-checked: a name that could never
	// be SET can never be present to remove, so refusing one would only turn
	// a harmless no-op into an error. Same division appconfig.applyAt makes.
	execDelivery := ""
	if req.ExecDelivery != nil {
		// The wire's clearing word is the SCOPE's own, and the two are not
		// interchangeable (issue #195): clearing the default bundle's flag
		// stops delivery, while clearing a named bundle's hands the
		// question back to the default. Accepting "off" for a named bundle
		// would let a caller ask to stop delivery and get the opposite
		// whenever the app default is on. Both refusals are worded here,
		// once, so the CLI and any other client read the same sentence
		// rather than a paraphrase of it.
		switch *req.ExecDelivery {
		case appconfig.ExecDeliveryFile:
			execDelivery = appconfig.ExecDeliveryFile
		case "off":
			if envName != "" {
				jsonError(w, http.StatusBadRequest,
					"exec_delivery \"off\" is app-level — in a named environment, clearing the flag means \"inherit\" "+
						"(routes bound to it fall back to the app's default bundle), which is not the same as turning "+
						"delivery off. Send \"inherit\" for this bundle, or send \"off\" with no environment to turn "+
						"the app's default off.")
				return
			}
			// The wire's "off" is appconfig's "" — the vocabulary changes at
			// this boundary and nowhere else.
			execDelivery = ""
		case "inherit":
			if envName == "" {
				jsonError(w, http.StatusBadRequest,
					"exec_delivery \"inherit\" needs an environment — the default bundle has nothing above it to "+
						"inherit from. Send \"off\" to clear it.")
				return
			}
			execDelivery = ""
		default:
			want := `"off"`
			if envName != "" {
				want = `"inherit"`
			}
			jsonError(w, http.StatusBadRequest,
				fmt.Sprintf("invalid exec_delivery %q — want %q or %s", *req.ExecDelivery, appconfig.ExecDeliveryFile, want))
			return
		}
	}
	// The precondition's refusals come last among the body checks and,
	// like them, before the first store call: a request refused here has
	// read nothing, so it cannot have learnt a version either.
	ifVersion, ok := configIfVersion(w, r, rawBody)
	if !ok {
		return
	}
	if ifVersion != "" {
		if req.ExecDelivery != nil {
			// exec_delivery is a second CAS write (below), and one
			// precondition cannot guard two writes.
			jsonError(w, http.StatusBadRequest,
				"if_version cannot cover exec_delivery. send exec_delivery in a request of its own")
			return
		}
		if !release.HasAtomicConditionalPut(s.cfg.Releases) {
			// The guarantee is the store's to keep (R2-2): a DirStore checks
			// the etag under a mutex one process holds, so a conditional
			// write there would promise what it cannot keep.
			jsonError(w, http.StatusBadRequest, "conditional writes are not supported here")
			return
		}
		if team && ifVersion == appconfig.VersionNone {
			// Creating an owned environment mints its platform credentials
			// in further writes (mintOwnedEnvironment), which one
			// precondition cannot cover (R1-3).
			teamRefuse(w, `cannot create an environment with if_version "none". create it without if_version, then send the version in its receipt`)
			return
		}
		// A name in both halves: applyToManifest unsets then sets, so the
		// write is well defined, but a receipt listing the name as both set
		// and removed answers a question the caller should not have asked
		// while promising exactness. Refused only here, so an unconditional
		// write behaves exactly as it always has.
		if k := configSetAndUnset(keys, req.Unset); k != "" {
			jsonError(w, http.StatusBadRequest,
				fmt.Sprintf("%s is in both set and unset. a write with if_version accepts it in only one of them", k))
			return
		}
	}

	ctx, cancel := context.WithTimeout(r.Context(), configStoreTimeout)
	defer cancel()
	bundle := configBundleName(envName)
	removed := 0
	var receipt *apiConfigReceipt
	// rereadReceipt is set when the request writes the bundle again after
	// the set/unset write: exec_delivery, or the credentials a team's new
	// environment is minted.
	rereadReceipt := req.ExecDelivery != nil
	audit := ""
	// The account lock and the seal check under it are configWriteBegin's
	// (configwrite.go), the same first half writeConfig runs. A team write
	// into an environment holds the lock sealed value or not (lockAlways):
	// one that brings the environment into being mints its platform
	// credentials (mintOwnedEnvironment) under it, sealed to the key chosen
	// there (Task 6). Any other plain env write takes no lock.
	unlockAcct, ref := s.configWriteBegin(ctx, acct, app, keys, sets, team && envName != "")
	defer unlockAcct()
	if ref != nil {
		ref.writeJSONDoor(w, r)
		return
	}
	if team {
		managed, err := s.platformManagedKeys(ctx, acct.Sqid, app, envName)
		if err != nil {
			log.Printf("console: api config apply %s/%s (%s): platform-managed keys: %v", acct.Sqid, app, bundle, err)
			jsonError(w, http.StatusBadGateway, "could not read the config — try again")
			return
		}
		if bad := platformManagedList(managed, append(keys, req.Unset...)); len(bad) > 0 {
			teamRefuse(w, "cannot set or unset a platform-managed key ("+strings.Join(bad, ", ")+"): the platform delivers those into its environments itself")
			return
		}
		audit = tv.auditSuffix()
	}
	// Skipped entirely for an exec_delivery-only request: Apply with neither
	// sets nor unsets against an app with no bundle is appconfig's
	// unset-only refusal (applyAt), and asking to set a flag is not asking
	// to remove anything.
	if len(sets) > 0 || len(req.Unset) > 0 {
		// configWriteStore runs the test hook, the write, the unlock and
		// the store error's mapping: writeConfig's second half. The team
		// path is this door's alone. The closures keep what the shared
		// half does not carry: the write's receipt (config receipts §4.6),
		// and its error, so a conditional write refused for its version is
		// answered here with a 412 rather than as a store failure.
		var (
			rc         appconfig.Receipt
			applyErr   error
			created    bool
			defBefore  string
			defReadErr error
		)
		if team {
			removed, ref = s.configWriteStore(ctx, unlockAcct, acct, app, envName, func(ctx context.Context) (int, error) {
				rc, created, applyErr = s.teamApplyEnvironment(ctx, tv, envName, ifVersion, sets, req.Unset)
				return len(rc.Unset), applyErr
			})
			if created {
				rereadReceipt = true
			}
		} else {
			if envName != "" {
				defBefore, defReadErr = s.configDefaultVersion(ctx, acct.Sqid, app)
			}
			removed, ref = s.configWriteStore(ctx, unlockAcct, acct, app, envName, func(ctx context.Context) (int, error) {
				rc, applyErr = appconfig.ApplyIf(ctx, s.cfg.Releases, acct.Sqid, app, envName, ifVersion, sets, req.Unset)
				return len(rc.Unset), applyErr
			})
		}
		if errors.Is(applyErr, appconfig.ErrVersionMismatch) {
			s.configPreconditionFailed(w, r, ctx, fmt.Sprintf("api config apply %s/%s (%s)", acct.Sqid, app, bundle), acct.Sqid, app, envName, tv, applyErr)
			return
		}
		if ref != nil {
			ref.writeJSONDoor(w, r)
			return
		}
		receipt = configReceiptWire(bundle, rc)
		// For a named environment that folds the default in, the default's
		// version either side of the write (§4.6). The two are separate
		// objects with no shared transaction, so this reports, it does not
		// guard: a before and after that differ mean someone wrote the
		// default during this request. A team's environment is owned, and a
		// team sees nothing of the default. Either read failing costs the
		// write nothing and is reported as such (round 1, P2-4): the pair is
		// marked unavailable and keeps the read that worked, because a
		// receipt with no pair would read as one where the default does not
		// matter.
		if envName != "" && !team && !rc.Owned {
			defAfter, defAfterErr := s.configDefaultVersion(ctx, acct.Sqid, app)
			receipt.Others = map[string]apiConfigVersionPair{
				appconfig.DefaultBundle: configVersionPair(defBefore, defReadErr, defAfter, defAfterErr),
			}
		}
		// Counts and the bundle, never keys and never values — an audit trail
		// that recorded a secret's envelope would be a copy of the secret
		// store in a database with different reach. The unset count is what
		// was ACTUALLY removed, matching the wire's own `removed` (2026-08-02
		// review, MINOR 9): a row claiming three removals when nothing was
		// there would mislead exactly the person reading rows to find out
		// what happened.
		s.auditActivity(acct, app, addr, Activity{
			Action: "config", TargetType: "environment", Target: bundle, Message: message,
			Detail: fmt.Sprintf("config: %d set, %d unset (%s) (cli)", len(sets), removed, bundle) + audit,
		})
		// Box-consumed (carlos-deploy §3): the fast loop's config-sync leg
		// renders this bundle onto every route that references it. Announced
		// per successful write rather than once at the end, for the same
		// reason the audit row is: the two writes below are separate CAS
		// operations, and if the second fails the first has still landed and
		// must still reach the boxes.
		s.bumpSerial(ctx)
	}
	if req.ExecDelivery != nil {
		// A SECOND CAS write, and deliberately not folded into the one
		// above: it writes one FIELD of the bundle through a different
		// setter, where the block above writes vars. The two cannot be one
		// transaction, so the audit row for the set/unset half is written
		// above, before this runs — if this fails, the trail still says
		// truthfully what landed.
		if err := appconfig.SetExecDeliveryAt(ctx, s.cfg.Releases, acct.Sqid, app, envName, execDelivery); err != nil {
			s.configStoreError(w, fmt.Sprintf("api config exec-delivery %s/%s (%s)", acct.Sqid, app, bundle), err)
			return
		}
		// The caller's own word, not one reconstructed from the stored
		// value: "off" and "inherit" both store "", and a trail that
		// recorded them identically would lose which scope was acted on.
		s.audit(acct, app, addr, "exec-delivery", "exec-delivery "+*req.ExecDelivery+" ("+bundle+") (cli)")
		s.bumpSerial(ctx)
	}
	// The receipt describes the completed request (round 1, P2-3). When
	// the request wrote the bundle again after its set/unset write, the
	// version that write reported is already history, so the bundle is read
	// once more and the receipt reports that version: the one a caller can
	// pass as its next if_version.
	if receipt != nil && rereadReceipt {
		receipt = s.configReceiptReread(ctx, acct.Sqid, app, envName, tv, receipt)
	}
	out := map[string]any{"result": "ok", "removed": removed}
	// Only the set/unset half has a receipt: an exec_delivery-only request
	// wrote through a setter that reports no versions, and an answer
	// claiming one would describe a write this door did not make.
	if receipt != nil {
		out["receipt"] = receipt
	}
	// Whether this write landed on a process that will never read it
	// (discussion #16). Computed AFTER both writes, because it describes
	// what they left behind, and only when something actually changed: an
	// unset of keys that were not there removed nothing and moved no file,
	// so there is nothing for anyone to restart over.
	if len(sets) > 0 || removed > 0 || req.ExecDelivery != nil {
		out["restart"] = s.configRestartNotice(ctx, acct.Sqid, app, envName, writtenKeys(sets, req.Unset))
	}
	writeJSON(w, http.StatusOK, out)
}

// configPutBeforeApply runs inside the PUT's account lock, after its key
// check and before its write. Test-only (TestConfigPutRacesReplacement);
// nil in production.
var configPutBeforeApply func()

// configSetsSecret reports whether a PUT's sets carry a sealed value.
func configSetsSecret(sets map[string]appconfig.Var) bool {
	for _, v := range sets {
		if v.Kind == "secret" {
			return true
		}
	}
	return false
}

// apiConfigRestart is the config door's answer to "did that reach
// anything?" — the wire half of appconfig.AwaitingRestart.
//
// Known is the field that carries the whole point. A console with no
// registry, or one whose registry will not open, has not looked and must
// not answer with an empty list: "nothing needs restarting" and "I could
// not tell" rendering identically is the failure discussion #16 reported,
// and answering it with a second instance of itself would be worse than
// saying nothing. The CLI renders the two differently, and a client that
// predates the field sees no `restart` key at all — see apimode.go, where
// the field is a pointer for exactly that third state.
type apiConfigRestart struct {
	Known bool `json:"known"`
	// Hosts got a file that nothing will bounce. Unit, when set, is the
	// systemd unit that owns the process — the difference between an
	// operator who can be pointed at a command and one who has to reach
	// for their own supervisor.
	Hosts []apiConfigRestartHost `json:"hosts,omitempty"`
	// Unresolved got neither a yes nor a no: their bundle would not read,
	// or the bundle they are bound to is missing.
	Unresolved []string `json:"unresolved,omitempty"`
	// Undelivered: routes this write reached that no pass delivers to.
	// Blocked: stamped routes the root pass will refuse, with the reason.
	// Both omitted when empty so an older CLI sees exactly what it saw.
	Undelivered []string               `json:"undelivered,omitempty"`
	Blocked     []apiConfigBlockedHost `json:"blocked,omitempty"`

	// The shared classifier's buckets (appconfig.ClassifyWrite), additive
	// and omitted when empty, so an older CLI sees exactly what it saw and
	// a newer one prints these in place of Hosts (Hosts ⊆ Yours). Self:
	// delivery restarts it. Yours: the file lands, nothing here restarts
	// it (How says how to). Starting: it picks the write up when it starts
	// (Why says why it is not running). Unseen: a provision record with no
	// route in this box's registry, so this box cannot say.
	Self     []apiConfigReachHost `json:"self,omitempty"`
	Yours    []apiConfigReachHost `json:"yours,omitempty"`
	Starting []apiConfigReachHost `json:"starting,omitempty"`
	Unseen   []string             `json:"unseen,omitempty"`
	// UnresolvedRoutes is the classifier's whole Unresolved bucket: routes
	// whose settings could not be worked out (a bound bundle that is
	// missing or will not read, a config name another route owns, an
	// overlay that will not read). Additive and omitted when empty; the
	// legacy Unresolved above is unchanged for older CLIs, and names only
	// the subset its old predicates reach, so a newer CLI prints this one
	// and drops a legacy line for a host it names. Its JSON name is not
	// "unresolved" because the legacy field already holds that name.
	UnresolvedRoutes []apiConfigReachHost `json:"unresolved_routes,omitempty"`
}

// apiConfigReachHost is one route in a bucket. How is set on Yours ("addr",
// "sidecar"), Why on Starting ("asleep", "not-running").
type apiConfigReachHost struct {
	Host string `json:"host"`
	How  string `json:"how,omitempty"`
	Why  string `json:"why,omitempty"`
}

type apiConfigRestartHost struct {
	Host string `json:"host"`
	Unit string `json:"unit,omitempty"`
}

// apiConfigBlockedHost is a stamped route the root pass will refuse, with
// the door-side reason.
type apiConfigBlockedHost struct {
	Host   string `json:"host"`
	Reason string `json:"reason"`
}

// configRestartNotice resolves the notice for one config write, or reports
// that it could not.
//
// SCOPE: the console reads its OWN box's registry, so in a multi-box fleet
// the other boxes' routes are not represented here — the same blind spot
// handleAPIRoutes documents at the top of apiroutes.go, and internal/
// fleetapi (#145) is the eventual fix. The CLI says what it looked at
// rather than letting a short list read as a complete one. It classifies
// over local facts only (classifyConfigWriteLocal): no records listing and
// no box reports on a CLI write.
func (s *Server) configRestartNotice(ctx context.Context, acct, app, envName string, keys []string) apiConfigRestart {
	r, ok := s.classifyConfigWriteLocal(ctx, acct, app, envName, keys)
	if !ok {
		return apiConfigRestart{}
	}
	return reachWire(r)
}

// reachWire is the wire shape of one WriteReach: the legacy fields from its
// Pending projection (restartWire, unchanged), then the buckets. Pure.
func reachWire(r appconfig.WriteReach) apiConfigRestart {
	out := restartWire(r.Pending())
	out.Self = reachHostsWire(r.Self)
	out.Yours = reachHostsWire(r.Yours)
	out.Starting = reachHostsWire(r.Starting)
	out.Unseen = r.Unseen
	out.UnresolvedRoutes = reachHostsWire(r.Unresolved)
	return out
}

func reachHostsWire(l []appconfig.ReachHost) []apiConfigReachHost {
	var out []apiConfigReachHost
	for _, h := range l {
		out = append(out, apiConfigReachHost{Host: h.Host, How: string(h.How), Why: string(h.Why)})
	}
	return out
}

// restartWire is the wire shape of one RestartPending, Known: this box
// looked. Pure, so the field-by-field copy is testable without a server.
func restartWire(p appconfig.RestartPending) apiConfigRestart {
	out := apiConfigRestart{Known: true, Unresolved: p.Unresolved, Undelivered: p.Undelivered}
	for _, h := range p.Hosts {
		out.Hosts = append(out.Hosts, apiConfigRestartHost{Host: h.Host, Unit: h.Unit})
	}
	for _, b := range p.Blocked {
		out.Blocked = append(out.Blocked, apiConfigBlockedHost{Host: b.Host, Reason: b.Reason})
	}
	return out
}

// writtenKeys is the var names one config write touched, set and unset
// together — what AwaitingRestart needs to tell whether a default-bundle
// write can have changed anything a BOUND route resolves to. Sets and
// unsets are one list because the shadowing question does not care which
// it was: a key the route's own bundle states is a key this write did not
// move for that route, whichever way it moved elsewhere.
func writtenKeys(sets map[string]appconfig.Var, unset []string) []string {
	out := make([]string, 0, len(sets)+len(unset))
	for k := range sets {
		out = append(out, k)
	}
	return append(out, unset...)
}

// handleAPIConfigSync answers `carlos env sync`: touch the app's generation
// object so the agent's fast loop picks the CURRENT bucket contents up within
// seconds, instead of waiting out the hourly configSyncLoop (issue #44). The
// escape hatch for "apply what's already there, now" — and the alternative it
// replaces is restarting the box's shared TLS terminator over SSM to deliver
// one app's variable.
//
// Audited, unlike a read: this makes exec-backed instances converge and
// bounce, which an operator reading audit rows must be able to see.
//
// No body is read. There is nothing to say beyond the app already named in
// the path, and a bearer request carries no cookie for a cross-site form to
// forge in the first place. An app with no config at all is not refused: the
// touch is a signal, and SyncExec resolves what (if anything) that app's
// routes actually need — a generation nobody's config references costs one
// small read on the next tick.
func (s *Server) handleAPIConfigSync(w http.ResponseWriter, r *http.Request) {
	addr, acct, app, ok := s.apiAccountApp(w, r)
	if !ok {
		return
	}
	p, _ := principalFrom(r.Context())
	if !s.configWriteAllowed(w, p) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), configStoreTimeout)
	defer cancel()
	if err := appconfig.TouchGeneration(ctx, s.cfg.Releases, acct.Sqid, app); err != nil {
		log.Printf("console: api config sync %s/%s: %v", acct.Sqid, app, err)
		jsonError(w, http.StatusBadGateway, "could not request the sync — try again")
		return
	}
	s.audit(acct, app, addr, "config-sync", "requested config sync (cli)")
	// This door exists to make the fleet converge NOW; the generation touch
	// without the announcement would leave it waiting on the hourly loop it
	// was written to skip.
	s.bumpSerial(ctx)
	writeJSON(w, http.StatusOK, map[string]any{"result": "requested"})
}

// errTeamOutOfScope is teamApplyEnvironment's answer for a name the scope
// may neither write nor create: the door renders it as the not-found an
// unknown environment gets (§3, §4).
var errTeamOutOfScope = errors.New("console: environment is out of the team's scope")

// teamApplyEnvironment is a team credential's PUT /config: a write into an
// environment its scope owns, or the creation of one it may own, under the
// capture rules of §3 (round 1, P1-2). Under the app's record lock
// (s.lockApp, the lock every record write holds, so no record can start
// referencing the name while this looks): a name any record of the app
// references — a record bound to a never-created environment included —
// or that any bundle already holds, is not the scope's to create; the
// scope's own bundle is written, and a bundle another scope holds is out
// of scope. The ownership is re-checked on the CAS bytes inside
// appconfig.ApplyEnvironmentOwnedIf, so a release or adopt that lands between
// the check here and the write is a refusal, not a write into a bundle the
// scope no longer holds.
//
// created reports that this write brought the bundle into being, and so
// that the credentials minted into it after the write have moved its
// version on.
func (s *Server) teamApplyEnvironment(ctx context.Context, tv *teamView, envName, ifVersion string, sets map[string]appconfig.Var, unsets []string) (rc appconfig.Receipt, created bool, err error) {
	defer s.lockApp(tv.acct.Sqid, tv.app)()
	m, _, found, err := appconfig.GetEnvironment(ctx, s.cfg.Releases, tv.acct.Sqid, tv.app, envName)
	if err != nil {
		return appconfig.Receipt{}, false, err
	}
	if found {
		if m.OwnerScope != tv.scope {
			return appconfig.Receipt{}, false, errTeamOutOfScope
		}
	} else {
		recs, truncated, err := s.listRecords(ctx, tv.acct.Sqid, tv.app, instanceListMax)
		if err != nil {
			return appconfig.Receipt{}, false, err
		}
		if truncated {
			// More records than the listing holds: whether one references
			// the name is not known, so the name is not the scope's.
			return appconfig.Receipt{}, false, fmt.Errorf("config: %s/%s has more than %d instance records, so a new environment's name cannot be checked against them", tv.acct.Sqid, tv.app, instanceListMax)
		}
		for _, rec := range recs {
			if rec.Environment == envName {
				return appconfig.Receipt{}, false, errTeamOutOfScope
			}
		}
	}
	// The version is compared inside, on the read whose etag guards the
	// write, after the ownership check there: the check above is not the
	// one the write rests on (§4.5, R1-3).
	rc, err = appconfig.ApplyEnvironmentOwnedIf(ctx, s.cfg.Releases, tv.acct.Sqid, tv.app, envName, tv.scope, ifVersion, sets, unsets)
	if errors.Is(err, appconfig.ErrNotOwnedBy) {
		return appconfig.Receipt{}, false, errTeamOutOfScope
	}
	if err == nil && !found {
		// A bundle this scope just brought into being: the walks mint its
		// own platform credentials (§3a), under the lock, best-effort — a
		// re-enable repairs anything that did not land — except a switched
		// app's From, whose failure the door answers (P2-4). Never after a
		// conditional write: the door refuses "none" for a team, and any
		// other version of an absent bundle is a mismatch.
		if mintErr := s.mintOwnedEnvironment(ctx, tv.acct, tv.app, envName); mintErr != nil {
			return rc, true, mintErr
		}
		return rc, true, nil
	}
	return rc, false, err
}

// readConfigPutBody reads the PUT's whole body once, within
// configPutMaxBytes, decodes it into out and hands the same bytes back for
// configIfVersion. The body must be exactly one JSON value with nothing but
// whitespace after it (round 3 ruling): a second object, a literal or
// garbage after the first is a 400 before any store read. A decoder that
// stops at the end of the first value never looks at what follows, so a
// precondition placed there would vanish, and a write meant to be
// conditional would land unconditionally.
//
// Its own reader rather than the shared decodeJSONBody, which other doors
// use and which this ruling leaves alone; the refusals for content type,
// size and malformed JSON keep that function's words.
func readConfigPutBody(w http.ResponseWriter, r *http.Request, out any) ([]byte, bool) {
	ct, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
	if strings.TrimSpace(strings.ToLower(ct)) != "application/json" {
		jsonError(w, http.StatusUnsupportedMediaType, "send a JSON body with Content-Type: application/json")
		return nil, false
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, configPutMaxBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			jsonError(w, http.StatusRequestEntityTooLarge, "request body too large")
			return nil, false
		}
		jsonError(w, http.StatusBadRequest, "could not read the request body")
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(out); err != nil {
		jsonError(w, http.StatusBadRequest, "malformed JSON body")
		return nil, false
	}
	var rest json.RawMessage
	if err := dec.Decode(&rest); err != io.EOF {
		jsonError(w, http.StatusBadRequest, configCopyTrailingBody)
		return nil, false
	}
	return raw, true
}

// configIfVersion is the PUT's precondition, and the ONE place that decides
// whether the request supplied one (round 2 ruling, after the same fault
// recurred in rounds 1 and 2): a supplied precondition must never become
// none on the way in. It reads the raw body, the same bytes
// readConfigPutBody decoded the request from (one JSON object, nothing
// after it), and answers the 400 itself.
//
// Absent means an unconditional write, as it always did. Otherwise
// if_version must be exactly one top-level member holding a non-empty JSON
// string. null, an empty or blank string, any other JSON type, and a
// member that appears more than once are refused: decoded into a struct,
// null reads as absent and a repeated member keeps only its last value, so
// either could turn a conditional write into an unconditional one. The
// member is matched as encoding/json matches names, ignoring case, so
// "IF_VERSION" is the precondition too and never an ignored field.
//
// The If-Match header is not a synonym (it was until round 2): a request
// carrying one is refused, so a client that relied on it learns rather
// than writing unconditionally. All of this runs before any store read.
func configIfVersion(w http.ResponseWriter, r *http.Request, raw []byte) (string, bool) {
	if len(r.Header.Values("If-Match")) > 0 {
		jsonError(w, http.StatusBadRequest, configCopyIfMatch)
		return "", false
	}
	version, refusal := configIfVersionMember(raw)
	if refusal != "" {
		jsonError(w, http.StatusBadRequest, refusal)
		return "", false
	}
	return version, true
}

// configIfVersionMember is the version the body's if_version member names,
// "" when there is no such member, or the refusal for any other shape.
func configIfVersionMember(raw []byte) (version, refusal string) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return "", configCopyIfVersionUnreadable
	}
	seen := false
	for dec.More() {
		tok, err := dec.Token()
		if err != nil {
			return "", configCopyIfVersionUnreadable
		}
		name, _ := tok.(string)
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return "", configCopyIfVersionUnreadable
		}
		if !strings.EqualFold(name, "if_version") {
			continue
		}
		if seen {
			return "", configCopyIfVersionTwice
		}
		seen = true
		var s string
		if len(value) == 0 || value[0] != '"' || json.Unmarshal(value, &s) != nil {
			return "", configCopyIfVersionNotString
		}
		if version = strings.TrimSpace(s); version == "" {
			return "", configCopyEmptyIfVersion
		}
	}
	return version, ""
}

// The precondition's 400s.
const (
	configCopyEmptyIfVersion      = "if_version is empty. send the version to write against, or leave the field out"
	configCopyIfVersionNotString  = "if_version must be a version string. send the version to write against, or leave the field out"
	configCopyIfVersionTwice      = "if_version is in the body more than once. send it once"
	configCopyIfVersionUnreadable = "if_version could not be read from the body. send the body as one JSON object"
	configCopyIfMatch             = "this request takes if_version in the body, not an If-Match header"
	configCopyTrailingBody        = "the body must be one JSON object with nothing after it"
)

// configSetAndUnset is the first of keys (sorted) that unsets also names,
// "" when none: a request with several such names always refuses on the
// same one.
func configSetAndUnset(keys, unsets []string) string {
	unset := make(map[string]bool, len(unsets))
	for _, k := range unsets {
		unset[k] = true
	}
	for _, k := range keys {
		if unset[k] {
			return k
		}
	}
	return ""
}

// configDefaultVersion is the default bundle's version, for a receipt's
// others. A failure is logged and handed back; the caller marks the pair
// unavailable.
func (s *Server) configDefaultVersion(ctx context.Context, acct, app string) (string, error) {
	l, err := appconfig.LoadLayer(ctx, s.cfg.Releases, appconfig.Key(acct, app), app)
	if err != nil {
		log.Printf("console: api config apply %s/%s: default version: %v", acct, app, err)
		return "", err
	}
	return l.Version, nil
}

// configVersionPair is a receipt's pair for another layer, from the two
// reads either side of the write. A read that failed leaves its half out
// and marks the pair unavailable, so "could not compare" never reads as
// "compared, and nothing moved".
func configVersionPair(before string, beforeErr error, after string, afterErr error) apiConfigVersionPair {
	var p apiConfigVersionPair
	if beforeErr == nil {
		p.Before = before
	}
	if afterErr == nil {
		p.After = after
	}
	p.Unavailable = beforeErr != nil || afterErr != nil
	return p
}

// configReceiptReread is rc with its version_after and changed taken from a
// fresh read of the bundle, for a request that wrote it again after the
// set/unset write. It answers nil, and the request answers with no receipt
// (as an older console's does), when that read fails, or when, for a team,
// the bundle read is no longer its scope's: a version the request cannot
// vouch for, or one that is another scope's, is not reported.
func (s *Server) configReceiptReread(ctx context.Context, acct, app, envName string, tv *teamView, rc *apiConfigReceipt) *apiConfigReceipt {
	l, err := appconfig.LoadLayer(ctx, s.cfg.Releases, appconfig.BundleKey(acct, app, envName), app)
	if err != nil {
		log.Printf("console: api config apply %s/%s (%s): receipt version: %v", acct, app, configBundleName(envName), err)
		return nil
	}
	if tv != nil && (!l.Found || l.Manifest.OwnerScope != tv.scope) {
		return nil
	}
	rc.VersionAfter = l.Version
	rc.Changed = rc.VersionBefore != l.Version
	return rc
}

// configPreconditionFailed answers a conditional write refused because the
// bundle was not at the caller's version, at read or by the write. The
// answer names the version now stored, read once more, so the caller can
// re-read and decide without a second round trip to learn it. A team hears
// it only for a bundle its scope still owns (or one still absent, which it
// could create): the bundle can change hands between the refused write and
// this read, and another scope's version is not this caller's to see. If
// the read fails the 412 still stands, without a version: nothing was
// written either way.
func (s *Server) configPreconditionFailed(w http.ResponseWriter, r *http.Request, ctx context.Context, what, acct, app, envName string, tv *teamView, err error) {
	log.Printf("console: %s: %v", what, err)
	out := map[string]any{"error": "the bundle is not at the version you sent, so nothing was written. read it again before you retry"}
	l, rerr := appconfig.LoadLayer(ctx, s.cfg.Releases, appconfig.BundleKey(acct, app, envName), app)
	switch {
	case rerr != nil:
		log.Printf("console: %s: current version: %v", what, rerr)
	case tv != nil && l.Found && l.Manifest.OwnerScope != tv.scope:
		http.NotFound(w, r)
		return
	default:
		out["version"] = l.Version
	}
	writeJSON(w, http.StatusPreconditionFailed, out)
}

// apiConfigReceipt is the wire shape of one write's receipt (§4.6). Names
// and digests only: a secret's envelope has no field here, as on the GET.
type apiConfigReceipt struct {
	Bundle        string            `json:"bundle"`
	VersionBefore string            `json:"version_before"`
	VersionAfter  string            `json:"version_after"`
	Changed       bool              `json:"changed"`
	Set           []string          `json:"set"`
	Unset         []string          `json:"unset"`
	UnsetAbsent   []string          `json:"unset_absent"`
	Digests       map[string]string `json:"digests"`
	// Others names other layers' versions either side of the write, keyed
	// by bundle: today only the default, for a named environment that folds
	// it in.
	Others map[string]apiConfigVersionPair `json:"others,omitempty"`
}

// apiConfigVersionPair is another layer's version either side of a write.
// Unavailable marks a pair where a read failed: the half that was read is
// kept and the other left out.
type apiConfigVersionPair struct {
	Before      string `json:"before,omitempty"`
	After       string `json:"after,omitempty"`
	Unavailable bool   `json:"unavailable,omitempty"`
}

// configReceiptWire copies a Receipt onto the wire field by field, so a
// field added to appconfig.Receipt reaches callers only when chosen here
// (Owned, for one, is the door's to act on, not to report).
func configReceiptWire(bundle string, rc appconfig.Receipt) *apiConfigReceipt {
	return &apiConfigReceipt{
		Bundle:        bundle,
		VersionBefore: rc.VersionBefore,
		VersionAfter:  rc.VersionAfter,
		Changed:       rc.Changed,
		Set:           rc.Set,
		Unset:         rc.Unset,
		UnsetAbsent:   rc.UnsetAbsent,
		Digests:       rc.Digests,
	}
}
