package console

// A secrets key per region (region secrets key spec,
// docs/superpowers/specs/2026-12-17-region-secrets-key-design.md; platform
// discussion #202, requirement R2).
//
// A region other than the home can have a secrets keypair of its own. Its
// private half is the CARLOS_SECRETS_KEY of that region's boxes and of
// nothing else; its public half is this console's configuration
// (CONSOLE_REGION_SECRETS_PUBKEYS). An app's secrets are sealed to the
// deployment key as they always were, and also, one more envelope each
// (appconfig.Var.SealedAlso), to the key of every such region the app's
// instances manifest names in its region allow-list.
//
// R1, confidentiality (hard). The private key of region R opens a secret
// of app X only if X's instances manifest named R when the secret was
// sealed. Three things hold it, and nothing else is relied on:
//
//   - the only further keys a console sealer seals to are the ones
//     appSealRegions returns, read inside chooseSealKey (sealkey.go), which
//     the seal guard pins as the one place a sealer's keys are chosen;
//   - the config PUT stores a client's further envelopes only when they are
//     filed under exactly those keys' fingerprints (configCheckSealedAlso).
//     That checks the labels and the shape, which catches an old CLI and an
//     honest mistake; it cannot check what a ciphertext holds or who can
//     open it;
//   - a region key is none of the deployment key, another region's key, or
//     a key any fleet registered, now or ever (checkRegionSecretsKeys and
//     checkRegionKeysAgainstFleets at start, and the fleet key door's
//     refusal of a region's key).
//
// R1 is about what this console and an honest CLI seal. It is not a claim
// about ciphertext a client makes: see the trusted-sealer boundary in the
// spec, §2.
//
// R2, availability (best effort). A secret of an app that names region R
// should carry a copy for R's key. A secret sealed before the app named R,
// or before R had a key, has none, and R's box then refuses the instance
// (the config guard, cannot_open). The create door refuses up front where
// it can see that (regionStaleRefusal); the box's guard is the last line.
//
// The home region has no key of its own: its boxes hold the deployment
// key, which opens every platform app's secrets, as before.

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/hostops"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// regionSecretsKey is one region's registered secrets public key.
type regionSecretsKey struct {
	Code   string // the region's placement code, as its boxes publish it
	Pub    *ecdh.PublicKey
	PubB64 string
	FP     string
}

// ParseRegionSecretsKeys parses CONSOLE_REGION_SECRETS_PUBKEYS, a
// comma-separated list of <region>=<base64 public key>, into region code ->
// base64 key. Each key is the CARLOS_SECRETS_PUBKEY line of a `carlos
// secrets genkey` run for that region. An empty value is no keys. It checks
// the list's own shape (a valid region code once, a key that parses); what
// needs the rest of the configuration is checkRegionSecretsKeys'. No error
// quotes a key.
func ParseRegionSecretsKeys(raw string) (map[string]string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	out := map[string]string{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		code, key, ok := strings.Cut(part, "=")
		code, key = strings.TrimSpace(code), strings.TrimSpace(key)
		if !ok || code == "" || key == "" {
			return nil, errors.New("CONSOLE_REGION_SECRETS_PUBKEYS: each entry is <region>=<public key>")
		}
		if !provision.ValidRegion(code) || strings.HasPrefix(code, "fleet/") {
			return nil, fmt.Errorf("CONSOLE_REGION_SECRETS_PUBKEYS: %q is not a region code", code)
		}
		if _, dup := out[code]; dup {
			return nil, fmt.Errorf("CONSOLE_REGION_SECRETS_PUBKEYS: region %s is listed twice", code)
		}
		if _, err := appconfig.ParsePublicKey(key, "CONSOLE_REGION_SECRETS_PUBKEYS: region "+code); err != nil {
			return nil, err
		}
		out[code] = key
	}
	return out, nil
}

// checkRegionSecretsKeys turns cfg.RegionSecretsPub into the keys the
// server uses, refusing a configuration that would break R1 or mean
// nothing: no deployment key to be the first recipient, a key for the home
// region (whose boxes hold the deployment key), a region's key equal to the
// deployment key, and one key given to two regions. A console refuses to
// start on any of them: sealing to a wrong key cannot be taken back.
func checkRegionSecretsKeys(cfg Config) (map[string]regionSecretsKey, error) {
	if len(cfg.RegionSecretsPub) == 0 {
		return nil, nil
	}
	const name = "CONSOLE_REGION_SECRETS_PUBKEYS"
	if cfg.SecretsPub == "" {
		return nil, errors.New(name + " is set but CARLOS_SECRETS_PUBKEY is not. every secret is sealed to the deployment key first")
	}
	depFP, err := appconfig.PublicFingerprint(cfg.SecretsPub)
	if err != nil {
		return nil, err
	}
	codes := make([]string, 0, len(cfg.RegionSecretsPub))
	for code := range cfg.RegionSecretsPub {
		codes = append(codes, code)
	}
	sort.Strings(codes)
	out := make(map[string]regionSecretsKey, len(codes))
	byFP := map[string]string{}
	for _, code := range codes {
		if code == "" || !provision.ValidRegion(code) || strings.HasPrefix(code, "fleet/") {
			return nil, fmt.Errorf("%s: %q is not a region code", name, code)
		}
		if cfg.HomeRegion != "" && code == cfg.HomeRegion {
			return nil, fmt.Errorf("%s: %s is the home region, whose boxes hold the deployment key. only other regions take a key of their own", name, code)
		}
		pub, err := appconfig.ParsePublicKey(cfg.RegionSecretsPub[code], name+": region "+code)
		if err != nil {
			return nil, err
		}
		fp := appconfig.KeyFingerprint(pub)
		if fp == depFP {
			return nil, fmt.Errorf("%s: region %s is given the deployment's own key. make it a pair of its own with carlos secrets genkey", name, code)
		}
		if other, dup := byFP[fp]; dup {
			return nil, fmt.Errorf("%s: regions %s and %s are given the same key. each region needs a pair of its own", name, other, code)
		}
		byFP[fp] = code
		out[code] = regionSecretsKey{Code: code, Pub: pub, PubB64: strings.TrimSpace(cfg.RegionSecretsPub[code]), FP: fp}
	}
	return out, nil
}

// checkRegionKeysAgainstFleets refuses a region key that is, or ever was, a
// fleet's secrets key (R1). A fleet's private key lives on a customer's
// boxes, so a region given that key would seal every app that names the
// region to a key that customer holds. The fleet key door refuses the
// other order (registerFleetSecretsKey); this is the order it cannot see: a
// key a fleet registered first, later put in the console's configuration.
//
// It reads every fleet owner record in the bucket, whose secrets_key_fps is
// append-only (every key the fleet ever registered, a replaced one and a
// deleted fleet's included), and the registry's current rows. For a deleted
// fleet the record is the only evidence left of a key it held, so every
// record must establish its history (fleetOwnerHistory): one that was listed
// and is gone at the read, one that does not name its own fleet and account
// (null and {} among them), and one whose fingerprints are not well formed
// all refuse, as does a row holding a key its record does not list. A list,
// a record or a row it cannot read refuses too: a check that did not run is
// not a pass, and the console does not start on a configuration it cannot
// clear. A record that lists no key, for a fleet whose row holds none, is a
// fleet that never registered one. rows is the registry's fleets (nil for
// none). It makes no request on a console with no region keys.
func checkRegionKeysAgainstFleets(ctx context.Context, st release.Store, rows []registry.Fleet, keys map[string]regionSecretsKey) error {
	if len(keys) == 0 {
		return nil
	}
	const name = "CONSOLE_REGION_SECRETS_PUBKEYS"
	region := make(map[string]string, len(keys))
	for code, k := range keys {
		region[k.FP] = code
	}
	clash := func(fp, acct, fleet string) error {
		code, ok := region[fp]
		if !ok {
			return nil
		}
		return fmt.Errorf("%s: region %s is given a key that fleet %s of account %s registered as its own. make the region a pair of its own with carlos secrets genkey", name, code, fleet, acct)
	}
	for _, row := range rows {
		if err := clash(row.SecretsKeyFP, row.Account, row.Name); err != nil {
			return err
		}
	}
	if st == nil {
		return nil
	}
	unread := func(what string, err error) error {
		return fmt.Errorf("%s: could not check the regions' keys against the fleets' keys (%s: %v). the console does not start until it can", name, what, err)
	}
	listed, err := st.List(ctx, "accounts/")
	if err != nil {
		return unread("list accounts/", err)
	}
	history := map[string][]string{}
	for _, key := range listed {
		// Every accounts/<x>/fleets/<y> key, as hostops routes them
		// (isFleetOwnerShape): the classifier judges the rest of the key.
		p := strings.Split(key, "/")
		if len(p) != 4 || p[0] != "accounts" || p[2] != "fleets" {
			continue
		}
		fleet := strings.TrimSuffix(p[3], ".json")
		rec, err := fleetOwnerHistory(ctx, st, key, registry.Fleet{Name: fleet, Account: p[1]})
		if err != nil {
			return unread(key, err)
		}
		for _, fp := range rec.SecretsKeyFPs {
			if err := clash(fp, p[1], fleet); err != nil {
				return err
			}
		}
		history[key] = rec.SecretsKeyFPs
	}
	// The key door lists a key on the record before the row takes it
	// (registerFleetSecretsKey), so a row ahead of its record is a history
	// with a hole in it.
	for _, row := range rows {
		key := release.FleetOwnerKey(row.Account, row.Name)
		if row.SecretsKeyFP != "" && !slices.Contains(history[key], row.SecretsKeyFP) {
			return unread(key, errors.New("the record does not list the key the fleet holds now"))
		}
	}
	return nil
}

// fleetOwnerHistory reads the owner record at key as evidence of every key
// fleet f ever registered. It is evidence only when the record is there and
// is one the console and a box would both take: fleetOwnerNamed's identity
// rule (the one fleetOwnerRecorded applies) and the write boundary's own
// judgement of the body as a create (hostops.ClassifyMutation: strict JSON,
// the key's account and fleet, each fingerprint well formed and listed
// once). Neither rule is restated here. A record listed and then missing is
// an error, never an empty history.
func fleetOwnerHistory(ctx context.Context, st release.Store, key string, f registry.Fleet) (release.FleetOwner, error) {
	body, _, err := st.Get(ctx, key)
	if err != nil {
		return release.FleetOwner{}, err
	}
	rec, err := fleetOwnerNamed(key, body, f)
	if err != nil {
		return release.FleetOwner{}, err
	}
	if _, err := hostops.ClassifyMutation(ctx, nil, nil, hostops.MutationTarget{Method: "Put", Key: key, After: body}); err != nil {
		return release.FleetOwner{}, err
	}
	if err := checkOwnerFields(json.NewDecoder(bytes.NewReader(body))); err != nil {
		return release.FleetOwner{}, err
	}
	return rec, nil
}

// checkOwnerFields walks one value of the already schema-checked record.
// Both decoders accept repeated fields, so a later list could erase earlier
// fingerprints. Match names as encoding/json does, separately in each object.
func checkOwnerFields(d *json.Decoder) error {
	tok, err := d.Token()
	if err != nil {
		return err
	}
	if tok != json.Delim('{') && tok != json.Delim('[') {
		return nil
	}
	var names []string
	for d.More() {
		if tok == json.Delim('{') {
			field, err := d.Token()
			if err != nil {
				return err
			}
			name := field.(string) // object member names are always strings
			for _, prev := range names {
				if strings.EqualFold(prev, name) {
					return errors.New("the fleet owner record repeats a field")
				}
			}
			names = append(names, name)
		}
		if err := checkOwnerFields(d); err != nil {
			return err
		}
	}
	_, err = d.Token() // closing delimiter
	return err
}

// regionKeysStartTimeout bounds checkRegionKeysAtStart's bucket walk.
const regionKeysStartTimeout = 2 * time.Minute

// checkRegionKeysAtStart is NewServer's call of checkRegionKeysAgainstFleets
// with this console's registry and bucket: nothing on a console with no
// region keys, and an error that stops the start otherwise.
func (s *Server) checkRegionKeysAtStart() error {
	if len(s.regionKeys) == 0 {
		return nil
	}
	var rows []registry.Fleet
	if s.cfg.Registry != "" {
		reg, err := openRegistry(s.cfg.Registry)
		if err == nil {
			rows, err = reg.ListFleets()
		}
		if err != nil {
			return fmt.Errorf("CONSOLE_REGION_SECRETS_PUBKEYS: could not check the regions' keys against the fleets' keys (registry: %v). the console does not start until it can", err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), regionKeysStartTimeout)
	defer cancel()
	return checkRegionKeysAgainstFleets(ctx, s.cfg.Releases, rows, s.regionKeys)
}

// regionSecretsKey is the key registered for the region code names, in the
// record vocabulary ("" is the home, which never has one).
func (s *Server) regionSecretsKey(code string) (regionSecretsKey, bool) {
	k, ok := s.regionKeys[code]
	return k, ok
}

// regionKeyByFP is the region whose registered key has fingerprint fp.
func (s *Server) regionKeyByFP(fp string) (regionSecretsKey, bool) {
	for _, k := range s.regionKeys {
		if k.FP == fp {
			return k, true
		}
	}
	return regionSecretsKey{}, false
}

// regionSecretsFPs is every registered region key's fingerprint by region
// code: what regionCandidates compares a box's published fingerprint with,
// and what the console record publishes. nil when no region has a key.
func (s *Server) regionSecretsFPs() map[string]string {
	if len(s.regionKeys) == 0 {
		return nil
	}
	out := make(map[string]string, len(s.regionKeys))
	for code, k := range s.regionKeys {
		out[code] = k.FP
	}
	return out
}

// expectedSecretsFPFor is the fingerprint a box of region code must publish
// to be handed instances: the region's own key when it has one, else the
// deployment key (expectedSecretsFP). A region with a key of its own is not
// served by a box still holding the deployment key, and the reverse.
func (s *Server) expectedSecretsFPFor(code string) string {
	if k, ok := s.regionSecretsKey(code); ok {
		return k.FP
	}
	return s.expectedSecretsFP()
}

// appSealRegions is the registered region keys acctSqid/app's secrets are
// also sealed to, sorted by region code: the regions the app's instances
// manifest names in its allow-list that have a key of their own. The one
// reading of "which regions' boxes may read this app's secrets" (R1);
// chooseSealKey is its only caller.
//
// An app with no manifest, or an empty allow-list (any region), names no
// region and gets none: sealing to a region's key is always the app's
// stated choice of that region, never a default. With no region key
// registered it reads nothing, so a deployment without region keys pays no
// request for it. A manifest that cannot be read is an error, never "no
// regions": the secret would be sealed short of a region the app runs in.
func (s *Server) appSealRegions(ctx context.Context, acctSqid, app string) ([]regionSecretsKey, error) {
	if len(s.regionKeys) == 0 || s.cfg.Releases == nil {
		return nil, nil
	}
	m, err := provision.GetManifest(ctx, s.cfg.Releases, acctSqid, app)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("console: seal key: instances manifest of %s/%s: %w", acctSqid, app, err)
	}
	var out []regionSecretsKey
	seen := map[string]bool{}
	for _, code := range m.Regions {
		if k, ok := s.regionSecretsKey(code); ok && !seen[code] {
			seen[code] = true
			out = append(out, k)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Code < out[j].Code })
	return out, nil
}

// regionStale counts the sealed vars an instance of app bound to envName
// ("" for none) would read that carry no envelope for region key k: what
// k's boxes cannot open. It answers a number and nothing else, so no caller
// of it can put a secret's name in a refusal (spec §2).
//
// The view is the one a box renders, from the code a box renders with
// (appconfig.LoadMerged): the default bundle for no environment, a named
// environment over the default, and an OWNED environment alone, with
// nothing of the default folded in. So an owned environment is never
// refused for a secret it does not read. An environment that does not exist
// yet (the private-storage policy's own, made after this check) reads as
// the default. The instance's own overlay does not exist yet either.
func (s *Server) regionStale(ctx context.Context, sqid, app, envName string, k regionSecretsKey) (int, error) {
	st := s.cfg.Releases
	if st == nil {
		return 0, nil
	}
	if envName != "" {
		_, _, found, err := appconfig.GetEnvironment(ctx, st, sqid, app, envName)
		if err != nil {
			return 0, err
		}
		if !found {
			envName = ""
		}
	}
	m, err := appconfig.LoadMerged(ctx, st, sqid, app, envName)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, v := range m.Vars {
		if _, ok := v.SealedAlso[k.FP]; v.Kind == "secret" && !ok {
			n++
		}
	}
	return n, nil
}

// regionStaleRefusal is the door's up-front check (R2) for an instance of
// app in region (record vocabulary), bound to envName: when the region has
// a key of its own and the instance would read a secret with no envelope
// for it, the instance would be created and then refused by the region's
// box. It refuses too when the app's region list does not name the region.
// nil when the region has no key of its own, or the app names it and every
// secret the instance would read carries the copy. A read failure refuses
// too: the door cannot tell. Best effort: a secret written between this
// read and the instance's first start is the box guard's to refuse.
//
// The refusal is the same for every caller and names no secret: it says how
// many lack the region's copy, and that an operator can list them. Names
// come only from the config GET (carlos secrets list), under its own read
// check. The door takes no principal, so it has none to branch on.
func (s *Server) regionStaleRefusal(ctx context.Context, acct *Account, app, envName, region string) *doorRefusal {
	k, ok := s.regionSecretsKey(region)
	if !ok {
		return nil
	}
	unread := &doorRefusal{Status: 502, Msg: "could not read the config to check " + app + "'s secrets for region " + region + ". try again"}
	// The app must name the region itself. An app with no region list may
	// run anywhere, but nothing seals its secrets for this region's key
	// (appSealRegions), so a secret set after this instance exists would
	// stop it at its next start. Naming the region is what makes every
	// later seal carry the copy.
	named, err := s.appSealRegions(ctx, acct.Sqid, app)
	if err != nil {
		return unread
	}
	if !slices.ContainsFunc(named, func(n regionSecretsKey) bool { return n.Code == region }) {
		return &doorRefusal{Status: 409, Msg: msgRegionKeyNotNamed(app, region)}
	}
	n, err := s.regionStale(ctx, acct.Sqid, app, envName, k)
	if err != nil {
		return unread
	}
	if n == 0 {
		return nil
	}
	return &doorRefusal{Status: 409, Msg: msgRegionStale(app, region, n)}
}

// regionKeyCreateRefusal is the instance create door's whole check for
// regions with a secrets key of their own (spec §6): regionStaleRefusal for
// the instance's region and for each region its replicas go to, which read
// the same config. nil at once for an app placed on a fleet, whose region
// is its fleet, and on a console with no region keys. It asks for every
// kind of instance, a static one included, so the rule is one rule.
//
// envName is the record's FINAL environment: the create door calls it after
// the private-storage policy has derived one from the host, beside the
// owned-environment binding check and before anything is provisioned. The
// rebind door (set-environment) asks it of the environment it is about to
// bind.
func (s *Server) regionKeyCreateRefusal(ctx context.Context, acct *Account, app, placed, envName, region string, replicas []string) *doorRefusal {
	if placed != "" || len(s.regionKeys) == 0 {
		return nil
	}
	for _, r := range append([]string{region}, replicas...) {
		if ref := s.regionStaleRefusal(ctx, acct, app, envName, s.homeRegionIn(r)); ref != nil {
			return ref
		}
	}
	return nil
}

// msgRegionKeyNotNamed refuses an instance in a region with a secrets key
// of its own for an app whose region list does not name that region. The
// list is an operator's to change: the signed-in CLI refuses --regions
// (instances_cli.go), so the sentence sends the caller to them and names no
// command. Copy: spec §9 deck, not yet through copy review.
func msgRegionKeyNotNamed(app, region string) string {
	return "region " + region + " has its own secrets key, and " + app + " is not set up to run there. " +
		"ask the people who run your platform to add " + region + " to " + app + "'s regions"
}

// msgRegionStale is regionStaleRefusal's sentence, for every caller: how
// many of the secrets the instance would read lack the region's copy, and
// who can list them. It takes a count, so it cannot name one. Copy: spec §9
// deck, not yet through copy review.
func msgRegionStale(app, region string, n int) string {
	are := "are"
	if n == 1 {
		are = "is"
	}
	return fmt.Sprintf("region %s has its own secrets key, and %d of %s's secrets %s not sealed for it. "+
		"an operator can list them with carlos secrets list. set them again with carlos secrets set, and rotate any credential the platform made (carlos store rotate, carlos email rotate)",
		region, n, app, are)
}

// msgRegionKeyMove refuses a move into or out of a region with a secrets
// key of its own. A move's archive is sealed on the source to its own key
// and its launch report is keyed from it (internal/moves), so two regions
// that hold different keys cannot hand an instance over. Refused before
// anything is staged. Copy: spec §9 deck, not yet through copy review.
func msgRegionKeyMove(region string) string {
	return "region " + region + " has its own secrets key, and an instance cannot be moved into or out of such a region yet. create the instance there instead"
}

// regionKeyMoveRefusal is msgRegionKeyMove for a move between from and to
// (record vocabulary), or "" when neither has a key of its own.
func (s *Server) regionKeyMoveRefusal(from, to string) string {
	for _, code := range []string{to, from} {
		if _, ok := s.regionSecretsKey(code); ok {
			return msgRegionKeyMove(code)
		}
	}
	return ""
}

// regionKeyView is one entry of the config GET's secrets_region_keys.
type regionKeyView struct {
	Region      string `json:"region"`
	PubKey      string `json:"pubkey"`
	Fingerprint string `json:"fingerprint"`
}

// sealerRegionKeys is the region keys sealer seals a further envelope to,
// as the config GET serves them: the sealer's own further keys
// (Sealer.Also), each matched to its registered region. So the keys a
// client is told to seal to are the keys a console seal would use, read
// from the one sealer sealKeyFor built.
func (s *Server) sealerRegionKeys(sealer appconfig.Sealer) []regionKeyView {
	var out []regionKeyView
	for _, fp := range sealer.Also() {
		if k, ok := s.regionKeyByFP(fp); ok {
			out = append(out, regionKeyView{Region: k.Code, PubKey: k.PubB64, Fingerprint: k.FP})
		}
	}
	return out
}
