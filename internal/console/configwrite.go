// One config write check for every door (console secrets, Task 4). The
// JSON door (handleAPIConfigPut, the CLI's) and the console's own settings
// form both write an app's config bundle; if each carried its own copy of
// the rules, the two would drift, and the door that drifted looser would
// be the one an attacker used. So the rules live here, once, and each
// door only renders what they decide.
//
// A refusal is a value, not a written response: configRefusal carries the
// JSON door's exact status and sentence (byte-identical to what that door
// has always answered) and a closed code another door can render in its
// own words. Every refusal still comes back before the first store call;
// the only store-shaped refusals (conflict, nothing-to-remove, store, and
// sealed-old for a v1 envelope the store will not take) are the write's own
// outcome.
//
// NOTHING IN A REFUSAL OR A LOG LINE CARRIES CONTENT. Var names appear
// (the caller has to learn which var was refused, and names are not
// secret); values and envelopes never do.
package console

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/release"
)

// configVarIn is one var a write asks to set, in the PUT's wire shape but
// door-neutral: the JSON door decodes into it, a form door fills it in.
type configVarIn struct {
	Kind, Value, Envelope, SealedTo string
	// SealedAlso is the secret's further envelopes, by key fingerprint
	// (appconfig.Var.SealedAlso; region secrets key spec §5).
	SealedAlso map[string]string
}

// configRefusalCode names why a config write was refused. The set is
// closed: a door renders each one, and a new code is a new rule every door
// has to learn.
type configRefusalCode string

const (
	configRefusalEnvName         configRefusalCode = "env-name"
	configRefusalEnvDefault      configRefusalCode = "env-default"
	configRefusalVarName         configRefusalCode = "var-name"
	configRefusalVarValue        configRefusalCode = "var-value"
	configRefusalEnvEnvelope     configRefusalCode = "env-envelope"
	configRefusalSecretEnvelope  configRefusalCode = "secret-envelope"
	configRefusalSecretPlaintext configRefusalCode = "secret-plaintext"
	configRefusalVarKind         configRefusalCode = "var-kind"
	configRefusalKeylessFleet    configRefusalCode = "keyless-fleet"
	configRefusalSealedWrongKey  configRefusalCode = "sealed-wrong-key"
	configRefusalSealedUnchecked configRefusalCode = "sealed-unchecked"
	configRefusalSealedOld       configRefusalCode = "sealed-old"
	configRefusalSealedFormat    configRefusalCode = "sealed-format"
	configRefusalNotFound        configRefusalCode = "not-found"
	configRefusalConflict        configRefusalCode = "conflict"
	configRefusalNothingToRemove configRefusalCode = "nothing-to-remove"
	configRefusalStore           configRefusalCode = "store"
	configRefusalSealKey         configRefusalCode = "seal-key"
)

// copyWriteSealedFormatAPI is the JSON door's sentence for
// configRefusalSealedFormat. {name} is the var.
//
// write.sealedformat.api (approved by Paul, review eqi3vvcitroy2gbx5rotjn7nee)
const copyWriteSealedFormatAPI = "{name} was sealed with the post-quantum format (CSB3), which this deployment doesn't accept yet. Unset CARLOS_SECRETS_PUBKEY in your terminal and set {name} again."

// configRefusal is one refused config write: a code every door can render,
// and the JSON door's own status and sentence for it.
type configRefusal struct {
	Code   configRefusalCode
	Status int    // the JSON door's status
	Msg    string // the JSON door's exact current text
	Var    string // the offending name, "" if none
}

// writeJSONDoor answers ref the way the JSON door always has: not-found is
// http.NotFound's own body (the gate's byte-identical 404), everything else
// a JSON error.
func (ref *configRefusal) writeJSONDoor(w http.ResponseWriter, r *http.Request) {
	if ref.Code == configRefusalNotFound {
		http.NotFound(w, r)
		return
	}
	jsonError(w, ref.Status, ref.Msg)
}

func badConfig(code configRefusalCode, name, msg string) *configRefusal {
	return &configRefusal{Code: code, Status: http.StatusBadRequest, Msg: msg, Var: name}
}

// checkConfigEnvironment refuses a bad environment name, or returns nil.
//
// "" is not a refusal: it is how every door says "the default bundle". But
// "default" IS refused, and with its own sentence, because it already NAMES
// that bundle (config.json) — accepting it would either error confusingly
// deep in appconfig or, worse, read and write a second bundle that merely
// looks like the default one. Same rule the CLI enforces client-side
// (checkEnvironmentFlag, appconfig_cli.go); enforced here too, because a
// door must not depend on its client's manners.
//
// The name is NOT echoed back. There is exactly one of them per request, so
// naming it buys a caller nothing they don't already know, and the shape
// rule is the actionable half.
func checkConfigEnvironment(name string) *configRefusal {
	if name == "" {
		return nil
	}
	if name == appconfig.DefaultBundle {
		return badConfig(configRefusalEnvDefault, "",
			`"default" already names the base bundle (config.json) that every route gets when no `+
				`environment is bound — omit the environment to work on it directly, don't name it`)
	}
	if !appconfig.ValidEnvironmentName(name) {
		return badConfig(configRefusalEnvName, "", "invalid environment name — want [a-z0-9-]{1,32}")
	}
	return nil
}

// checkConfigSets checks every var a write asks to set and builds the vars
// it will store, returning the names sorted.
//
// Sorted, so a request with several defects always refuses on the same
// one — a map's own iteration order would make the error a caller sees
// depend on nothing they can reason about. Each name is checked before its
// kind, and each kind's rules in a fixed order.
//
// A garbage envelope is caught HERE, while the person who pasted it is
// still looking at it — accepted now, it would stall the app's whole config
// at render time, hours later, on every host, out of sight
// (appconfig.CheckEnvelope's doc comment).
func checkConfigSets(in map[string]configVarIn) ([]string, map[string]appconfig.Var, *configRefusal) {
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	sets := make(map[string]appconfig.Var, len(in))
	for _, k := range keys {
		v := in[k]
		if !appconfig.ValidVarName(k) {
			return nil, nil, badConfig(configRefusalVarName, k,
				fmt.Sprintf("invalid var name %q — want a letter or underscore, then letters, digits or underscores", k))
		}
		switch v.Kind {
		case "env":
			// The same check applyAt makes, made earlier: here the operator
			// can still see the plaintext and fix it.
			if err := appconfig.ValidVarValue(v.Value); err != nil {
				return nil, nil, badConfig(configRefusalVarValue, k, fmt.Sprintf("var %s: %v", k, err))
			}
			if v.Envelope != "" {
				return nil, nil, badConfig(configRefusalEnvEnvelope, k,
					fmt.Sprintf(`var %s is kind "env" but carries an envelope — send it as kind "secret", or drop the envelope`, k))
			}
			// Built field by field, never copied wholesale from the wire
			// shape: an "env" var cannot smuggle an envelope into the bucket
			// even if the check above were ever loosened.
			sets[k] = appconfig.Var{Kind: "env", Value: v.Value}
		case "secret":
			if err := appconfig.CheckEnvelope(v.Envelope); err != nil {
				// CheckEnvelope's errors name the defect and never echo the
				// envelope — deliberately, because they end up here.
				return nil, nil, badConfig(configRefusalSecretEnvelope, k, fmt.Sprintf("var %s: %v", k, err))
			}
			if v.Value != "" {
				// Refused, not silently dropped: a caller who sent plaintext
				// to a door that stores ciphertext has to LEARN that their
				// secret crossed the wire in the clear, so they can rotate
				// it. The refusal never echoes the value it is refusing.
				return nil, nil, badConfig(configRefusalSecretPlaintext, k,
					fmt.Sprintf(`var %s is kind "secret" but carries a plaintext value — seal it client-side and send only the envelope`, k))
			}
			// The further envelopes (region secrets key spec §5) get the
			// same structural check here, without the lock; which keys
			// they may be filed under is writeConfig's, below.
			sv := appconfig.Var{Kind: "secret", Envelope: v.Envelope, SealedTo: v.SealedTo, SealedAlso: v.SealedAlso}
			if err := appconfig.CheckSealedAlso(sv); err != nil {
				return nil, nil, badConfig(configRefusalSecretEnvelope, k, fmt.Sprintf("var %s: %v", k, err))
			}
			// SealedTo and SealedAlso are checked against the app's keys
			// by writeConfig, under the account lock, before anything is
			// written.
			sets[k] = sv
		default:
			return nil, nil, badConfig(configRefusalVarKind, k,
				fmt.Sprintf(`var %s: invalid kind %q — want "env" or "secret"`, k, v.Kind))
		}
	}
	return keys, sets, nil
}

// writeConfig writes one bundle's sets and unsets: the environment and var
// checks (checkConfigEnvironment, checkConfigSets), the account lock when a
// secret is set, the seal check under it, the store write (Apply or
// ApplyEnvironment when want is nil, ApplyAtVersion at want otherwise), and
// the unlock after it. Audit and bumpSerial are the door's: each names
// itself in the trail.
//
// It takes the wire input, not built vars, and validates it itself: only
// checkConfigSets' keys and vars ever reach the seal check and the store, so
// no caller can skip validation, the sealed_to check or the field-by-field
// construction by handing in vars of its own. A door that also checks early
// (the JSON door, for its refusal order) passes the same map.
//
// A write with nothing to set or unset writes nothing and is not refused.
func (s *Server) writeConfig(ctx context.Context, acct *Account, app, envName string, want *appconfig.BundleVersion, in map[string]configVarIn, unset []string) (removed int, ref *configRefusal) {
	if ref := checkConfigEnvironment(envName); ref != nil {
		return 0, ref
	}
	keys, sets, ref := checkConfigSets(in)
	if ref != nil {
		return 0, ref
	}
	unlock, ref := s.configWriteBegin(ctx, acct, app, keys, sets, false)
	defer unlock()
	if ref != nil {
		return 0, ref
	}
	if len(sets) == 0 && len(unset) == 0 {
		return 0, nil
	}
	return s.configWriteBundle(ctx, unlock, acct, app, envName, want, sets, unset)
}

// configWriteBundle is configWriteStore over the bundle's own write: Apply
// or ApplyEnvironment when want is nil, ApplyAtVersion at want otherwise.
// sets must be checkConfigSets' answer and the caller must hold
// configWriteBegin's lock: writeConfig, and the JSON door after its own
// checkConfigSets call, are its only callers.
func (s *Server) configWriteBundle(ctx context.Context, unlock func(), acct *Account, app, envName string, want *appconfig.BundleVersion, sets map[string]appconfig.Var, unset []string) (int, *configRefusal) {
	return s.configWriteStore(ctx, unlock, acct, app, envName, func(ctx context.Context) (int, error) {
		switch {
		case want != nil:
			return appconfig.ApplyAtVersion(ctx, s.cfg.Releases, acct.Sqid, app, envName, *want, sets, unset)
		case envName == "":
			return appconfig.Apply(ctx, s.cfg.Releases, acct.Sqid, app, sets, unset)
		default:
			return appconfig.ApplyEnvironment(ctx, s.cfg.Releases, acct.Sqid, app, envName, sets, unset)
		}
	})
}

// configWriteBegin is a write's first half: the account lock, then the
// seal check under it. It returns the unlock (idempotent; a no-op when no
// lock was taken), which the caller must defer even on a refusal.
//
// A request carrying a sealed value holds the account lock from the key
// check through the write (fleet secrets key spec §5.2.1), so a key
// replacement cannot land between them: the key door takes the same lock
// and then sees this value. Taken here, before any app lock
// (teamApplyEnvironment's comes after: account, then app). Nothing in the
// write takes the account lock again: planLock is only on the create
// doors. lockAlways is the JSON door's team write into an environment,
// which holds it sealed value or not: one that brings the environment into
// being mints its platform credentials (mintOwnedEnvironment) under it.
// Any other plain env write takes no lock.
func (s *Server) configWriteBegin(ctx context.Context, acct *Account, app string, keys []string, sets map[string]appconfig.Var, lockAlways bool) (func(), *configRefusal) {
	unlockAcct := func() {}
	secret := configSetsSecret(sets)
	if secret || lockAlways {
		unlock := s.lockAccount(acct.Sqid)
		held := true
		unlockAcct = func() {
			if held {
				held = false
				unlock()
			}
		}
	}
	if secret {
		if ref := s.configCheckSealedTo(ctx, acct, app, keys, sets); ref != nil {
			return unlockAcct, ref
		}
	}
	return unlockAcct, nil
}

// configWriteStore is a write's second half: the test hook, the store write
// apply makes, the unlock, and the store error's refusal.
func (s *Server) configWriteStore(ctx context.Context, unlock func(), acct *Account, app, envName string, apply func(context.Context) (int, error)) (int, *configRefusal) {
	if configPutBeforeApply != nil {
		configPutBeforeApply()
	}
	removed, err := apply(ctx)
	unlock()
	if errors.Is(err, errTeamOutOfScope) {
		// Only teamApplyEnvironment says this: the not-found an unknown
		// environment gets (§3, §4), with no log line.
		return 0, &configRefusal{Code: configRefusalNotFound, Status: http.StatusNotFound, Msg: notFoundBody}
	}
	var unbound *appconfig.UnboundEnvelopeError
	if errors.As(err, &unbound) {
		// The store's refusal of a v1 envelope that is not already the
		// value in that slot (hunt H3-M3): one opens in any tenant's
		// config, so it is either a copy or the work of a CLI from before
		// every seal was v2. configCheckSealedTo words the same case for an app
		// on a fleet. It is the config store that refuses, not the boxes:
		// they still open the v1 envelopes already stored.
		k := unbound.Var
		return 0, badConfig(configRefusalSealedOld, k, fmt.Sprintf("%s was sealed in an older format that %s's config no longer accepts. upgrade the carlos CLI and set %s again", k, app, k))
	}
	var fromErr *envFromError
	if errors.As(err, &fromErr) {
		// The environment was written; a switched app's From was not
		// (P2-4, ruled 2026-11-14): say so, never "ready".
		log.Printf("console: api config apply %s/%s (%s): %v", acct.Sqid, app, configBundleName(envName), err)
		return removed, &configRefusal{Code: configRefusalStore, Status: http.StatusBadGateway, Msg: fromErr.msg()}
	}
	if err != nil {
		return 0, configStoreRefusal(fmt.Sprintf("api config apply %s/%s (%s)", acct.Sqid, app, configBundleName(envName)), err)
	}
	return removed, nil
}

// notFoundBody is http.NotFound's text, without its newline: the Msg of a
// not-found refusal, which the JSON door renders with http.NotFound itself.
const notFoundBody = "404 page not found"

// configStoreRefusal is a config write that failed, mapping the three
// outcomes a caller can act on differently and describing none of them in
// bucket terms — the store's own error text (bucket names, key paths, AWS
// request ids) goes to the log, where the operator who can act on it will
// see it, and never to the client.
func configStoreRefusal(what string, err error) *configRefusal {
	log.Printf("console: %s: %v", what, err)
	if errors.Is(err, release.ErrCASConflict) {
		// Someone else wrote this bundle between our read and our write.
		// Retry-worthy, and the operator has to re-read first — appconfig
		// deliberately has no automatic retry (see apply's doc comment).
		return &configRefusal{Code: configRefusalConflict, Status: http.StatusConflict, Msg: "config changed concurrently — try again"}
	}
	if configNothingToRemove(err) {
		// appconfig's own sentence, verbatim: it names the app and the
		// bundle, which is exactly what the operator needs and carries
		// nothing they didn't send.
		return &configRefusal{Code: configRefusalNothingToRemove, Status: http.StatusConflict, Msg: err.Error()}
	}
	return &configRefusal{Code: configRefusalStore, Status: http.StatusBadGateway, Msg: "could not store the config — try again"}
}

// configCheckSealedTo checks each sealed var of a write against the key the
// app's boxes hold (fleet secrets key spec §5.3), returning the refusal or
// nil. keys is the sorted var names, so a request with several defects
// always refuses on the same one. The caller holds the account lock.
//
// A CSB3 value is refused for every placement (configRefusalSealedFormat).
// For an app on a fleet, each value must say it is sealed to the fleet's key
// (an older CLI says nothing and is told to upgrade) and be CSB2. For an app
// placed nowhere, an absent sealed_to is today's behaviour and accepted; a
// present one must be the deployment key. A console without a usable
// deployment key has nothing to compare, and accepts as it always has,
// except a further envelope (sealed_also), which it refuses.
//
// It reads chooseSealKey, not sealKeyFor: the write never seals, and it
// needs the fleet's name for its refusals. sealKeyFor is chooseSealKey plus
// the sealer, so the key checked here is the key the GET served.
func (s *Server) configCheckSealedTo(ctx context.Context, acct *Account, app string, keys []string, sets map[string]appconfig.Var) *configRefusal {
	// No placement accepts CSB3 yet: nothing writes it before the
	// deployment activates the format (PQ secrets spec decision 8). First,
	// so it holds for every placement, ahead of chooseSealKey and its
	// accept-all for a console with no deployment key; under the account
	// lock, before anything is stored, so a write mixing formats stores
	// none of them. Slice 2 replaces this with the activation record's
	// per-placement rule.
	for _, k := range keys {
		if v, ok := sets[k]; ok && v.Kind == "secret" && appconfig.EnvelopeVersionOf(v.Envelope) == appconfig.EnvelopeCSB3 {
			return badConfig(configRefusalSealedFormat, k, envFill(copyWriteSealedFormatAPI, "name", k))
		}
	}
	c, err := s.chooseSealKey(ctx, acct.Sqid, app)
	var keyless errFleetNoSecretsKey
	var unknown errUnknownApp
	switch {
	case err == nil:
	case errors.As(err, &keyless):
		return &configRefusal{Code: configRefusalKeylessFleet, Status: http.StatusConflict, Msg: keyless.Error()}
	case errors.Is(err, errNoDeploymentKey), errors.Is(err, errDeploymentKeyUnreadable):
		// The primary envelope is accepted as it always has been. A
		// further envelope is not: this console has no region keys
		// (checkRegionSecretsKeys needs a deployment key), so each one
		// would be a reader nobody named.
		for _, k := range keys {
			if v, ok := sets[k]; ok && v.Kind == "secret" {
				if ref := configCheckSealedAlso(k, app, nil, v); ref != nil {
					return ref
				}
			}
		}
		return nil
	case errors.As(err, &unknown):
		// The gate saw the app a moment ago; it went since. The gate's own
		// answer.
		return &configRefusal{Code: configRefusalNotFound, Status: http.StatusNotFound, Msg: notFoundBody}
	default:
		log.Printf("console: api config apply %s/%s: seal key: %v", acct.Sqid, app, err)
		return &configRefusal{Code: configRefusalSealKey, Status: http.StatusBadGateway, Msg: "could not read the config — try again"}
	}
	fp := appconfig.KeyFingerprint(c.pub)
	for _, k := range keys {
		v, ok := sets[k]
		if !ok || v.Kind != "secret" {
			continue
		}
		if c.fleet == "" {
			if v.SealedTo != "" && v.SealedTo != fp {
				return badConfig(configRefusalSealedWrongKey, k, fmt.Sprintf("%s was sealed to a key that this app's boxes do not hold. unset CARLOS_SECRETS_PUBKEY in your terminal and set %s again", k, k))
			}
			if ref := configCheckSealedAlso(k, app, c.regions, v); ref != nil {
				return ref
			}
			continue
		}
		if ref := configCheckFleetVar(k, app, c.fleet, fp, v); ref != nil {
			return ref
		}
		// A fleet's boxes hold the fleet's key and nothing else: a further
		// envelope is one more key able to read the secret.
		if len(v.SealedAlso) > 0 {
			return badConfig(configRefusalSealedWrongKey, k, fmt.Sprintf("%s was sealed to more keys than %s's boxes hold. upgrade the carlos CLI and set %s again", k, c.fleet, k))
		}
	}
	return nil
}

// configCheckSealedAlso is configCheckSealedTo's rule for the further
// envelopes of one sealed var k of an app placed nowhere, whose region keys
// are regions (sealChoice.regions): the var must carry exactly one further
// envelope per region key, filed under that key's fingerprint, and none
// under any other. That is R1 at the write door (region secrets key spec
// §2): a client cannot add a reader the app's manifest did not name, and R2:
// a client that left one out (a CLI from before region keys) is told so,
// before the region's box would refuse the instance. Their shape was
// checked when the request was read (CheckSealedAlso).
//
// It runs for every app placed nowhere, so on a console with no region key,
// or for an app that names no region with one, a var with any further
// envelope is refused. A console without a usable deployment key has no
// region keys either (checkRegionSecretsKeys), and asks this with none.
func configCheckSealedAlso(k, app string, regions []regionSecretsKey, v appconfig.Var) *configRefusal {
	want := make(map[string]string, len(regions))
	for _, r := range regions {
		want[r.FP] = r.Code
		if _, ok := v.SealedAlso[r.FP]; !ok {
			return badConfig(configRefusalSealedUnchecked, k, fmt.Sprintf("%s is not sealed for region %s, which %s's instances can run in and which has its own secrets key. upgrade the carlos CLI and set %s again", k, r.Code, app, k))
		}
	}
	for fp := range v.SealedAlso {
		if _, ok := want[fp]; !ok {
			return badConfig(configRefusalSealedWrongKey, k, fmt.Sprintf("%s was sealed to a key that is not one of %s's. unset CARLOS_SECRETS_PUBKEY in your terminal and set %s again", k, app, k))
		}
	}
	return nil
}

// configCheckFleetVar is configCheckSealedTo's rule for one sealed var k of
// an app on fleet, whose key's fingerprint is fp: it must say it is sealed
// to that key (an older CLI says nothing and is told to upgrade), and be
// exactly CSB2. Named, not EnvelopeBound: that covers CSB3 too (accounts
// migrate relies on it), and fp is the fleet's P-256 key, which a CSB3
// envelope is never sealed to, whatever sealed_to it claims (PQ secrets
// spec decision 8). A CSB3 envelope gets configCheckSealedTo's own
// refusal first; this is the second lock on the same door.
func configCheckFleetVar(k, app, fleet, fp string, v appconfig.Var) *configRefusal {
	switch {
	case v.SealedTo == "":
		return badConfig(configRefusalSealedUnchecked, k, fmt.Sprintf("%s cannot be checked, because the carlos CLI that sealed it did not say which key it used, and %s is placed on %s. upgrade the carlos CLI and set %s again", k, app, fleet, k))
	case v.SealedTo != fp:
		return badConfig(configRefusalSealedWrongKey, k, fmt.Sprintf("%s was sealed to a key that %s's boxes do not hold. unset CARLOS_SECRETS_PUBKEY in your terminal and set %s again", k, fleet, k))
	case appconfig.EnvelopeVersionOf(v.Envelope) != appconfig.EnvelopeCSB2:
		return badConfig(configRefusalSealedOld, k, fmt.Sprintf("%s was sealed in an older format that %s's boxes do not accept. upgrade the carlos CLI and set %s again", k, fleet, k))
	}
	return nil
}
