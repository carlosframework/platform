package console

// The fleet secrets key door (fleet secrets key spec §5.1, §5.6; plan Task
// 3): an account owner registers the public half of a fleet's own secrets
// key, so apps placed on the fleet can be sealed to a key its boxes hold
// instead of the deployment's.
//
// Three facts hold the security of it. Only an account OWNER may set the key
// (apiOwnerAccountFor), because whoever sets it decides who can read the
// fleet's future secrets. No two fleets share a key, now or ever: the
// registry's reservation of every fingerprint to the fleet that first
// registered it is the authority (ErrFleetKeyInUse), because a fleet's boxes
// can read the whole account's app prefix, keep a replaced key's private
// half, and v2 binding does not stop a holder of it (spec A3). And the fingerprint is
// always the console's own, computed from the parsed key, never taken from
// the request.
//
// The bucket owner record (release.FleetOwner) lists every fingerprint ever
// registered for the fleet, append-only, and the door writes it BEFORE the
// registry row commits: a failed record write fails the registration, and a
// registration the registry then refuses still leaves the record listing
// the key that stays registered (plan ruling R-4). Direct-bucket mode reads
// that list; no box does.

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/objstore"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// fleetSecretsKeyTimeout bounds the door's bucket work: the sealed-value
// reads of every app on the fleet, and the owner record write.
const fleetSecretsKeyTimeout = 30 * time.Second

// fleetKeyHook is called at after-membership-check with the account lock held.
var fleetKeyHook atomic.Pointer[func(stage string)]

// staleApp is one app's line of the key door's stale report: the sealed
// vars, across every bundle, not sealed to the fleet's key. Minted holds the
// ones the console minted (store, mail, relay credentials), Vars the rest.
type staleApp struct {
	App    string   `json:"app"`
	Vars   []string `json:"vars"`
	Minted []string `json:"minted"`
}

// handleAPIFleetSecretsKey answers `carlos fleets secrets-key`: PUT
// /api/cli/fleets/{account}/{fleet}/secrets-key with {"pubkey": "<base64>"}.
// It answers {"fleet", "fingerprint", "changed", "stale"}; changed is false
// for the same key registered again, which writes nothing. stale is absent
// only when the sealed values could not be read after a registration that
// did commit; running the door again reports it.
//
// Every refusal comes before the first write. The replacement check runs
// under the account lock, which every seal of an app's config also takes
// (spec §5.2.1), so no value can be sealed to the old key between the check
// and the registry commit.
func (s *Server) handleAPIFleetSecretsKey(w http.ResponseWriter, r *http.Request) {
	p, acct, ok := s.apiOwnerAccountFor(w, r, "set a fleet's secrets key")
	if !ok {
		return
	}
	fleet, reg, ok := s.apiFleetOf(w, r, acct)
	if !ok {
		return
	}
	if !s.allowWrite(p, time.Now()) {
		jsonError(w, http.StatusTooManyRequests, textTooManyRequests)
		return
	}
	var req struct {
		Pubkey string `json:"pubkey"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	key, err := appconfig.ParsePublicKey(req.Pubkey, "pubkey")
	if err != nil {
		jsonError(w, http.StatusBadRequest, "that is not a public secrets key. use the CARLOS_SECRETS_PUBKEY value that carlos secrets genkey prints")
		return
	}
	// The console's own reading of the key, never the request's bytes.
	fp := appconfig.KeyFingerprint(key)
	pub := base64.StdEncoding.EncodeToString(key.Bytes())
	if fp == s.expectedSecretsFP() {
		jsonError(w, http.StatusBadRequest, "that is the platform's own secrets key, and a fleet needs its own. mint a new pair with carlos secrets genkey and register its public half")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), fleetSecretsKeyTimeout)
	defer cancel()
	actor := auditActor(p, acct)

	unlock := s.lockAccount(acct.Sqid)
	locked := true
	defer func() {
		if locked {
			unlock()
		}
	}()
	notRecorded := func(status int) {
		jsonError(w, status, fmt.Sprintf("the key was not recorded for %s and nothing was changed. run carlos fleets secrets-key %s %s again", fleet.Name, fleet.Name, pub))
	}
	// The row as it is now, under the lock: the key it holds decides between
	// a first key, a replacement and the no-op.
	row, err := reg.GetFleet(fleet.Name)
	if err != nil || row == nil || row.Account != acct.Sqid {
		log.Printf("console: fleet secrets key %s/%s: reread: %+v, %v", acct.Sqid, fleet.Name, row, err)
		notRecorded(http.StatusInternalServerError)
		return
	}
	changed := row.SecretsKeyFP != fp
	if changed {
		if row.SecretsKeyFP != "" {
			// §5.6: no replacement while any app on the fleet holds a sealed
			// value, whatever key it says it is sealed to.
			apps, err := s.fleetHasSealedValues(ctx, acct, row.Name)
			if err != nil {
				log.Printf("console: fleet secrets key %s/%s: sealed values: %v", acct.Sqid, row.Name, err)
				notRecorded(http.StatusBadGateway)
				return
			}
			if len(apps) > 0 {
				jsonError(w, http.StatusConflict, fmt.Sprintf("%s already has a different secrets key, and these apps hold sealed values: %s. replacing the key would leave them unreadable. unset each app's secrets with carlos secrets unset --app <app> <var>, then run this again", row.Name, strings.Join(apps, ", ")))
				return
			}
			apps, err = s.fleetHasInstances(ctx, acct, row.Name)
			if err != nil {
				log.Printf("console: fleet secrets key %s/%s: instances: %v", acct.Sqid, row.Name, err)
				notRecorded(http.StatusBadGateway)
				return
			}
			if len(apps) > 0 {
				jsonError(w, http.StatusConflict, fmt.Sprintf("%s already has a different secrets key, and these apps still have instances on it: %s. their sealed copies open only with the current key, so replacing it would make them unreadable. keep the current key, or delete those instances first. an app in the trash counts until it is purged, so restore it to delete its instances, or purge it", row.Name, strings.Join(apps, ", ")))
				return
			}
		}
		if h := fleetKeyHook.Load(); h != nil {
			(*h)("after-membership-check")
		}
		if err := s.recordFleetKeyFP(ctx, *row, fp); err != nil {
			log.Printf("console: fleet secrets key %s/%s: owner record: %v", acct.Sqid, row.Name, err)
			notRecorded(http.StatusBadGateway)
			return
		}
		if err := reg.SetFleetSecretsKey(row.Name, pub, fp, actor, time.Now().Unix()); err != nil {
			if errors.Is(err, registry.ErrFleetKeyInUse) {
				jsonError(w, http.StatusConflict, "another fleet already uses this secrets key, and every fleet needs its own. mint a new pair with carlos secrets genkey and register its public half")
				return
			}
			log.Printf("console: fleet secrets key %s/%s: registry: %v", acct.Sqid, row.Name, err)
			notRecorded(http.StatusInternalServerError)
			return
		}
	}
	unlock()
	locked = false
	if changed {
		s.audit(acct, row.Name, actor, "fleet-secrets-key", "registered secrets key "+fp+" for fleet "+row.Name+" (cli)")
	}

	answer := map[string]any{"fleet": row.Name, "fingerprint": fp, "changed": changed}
	stale, err := s.fleetStaleValues(ctx, acct, row.Name, fp)
	if err != nil {
		log.Printf("console: fleet secrets key %s/%s: stale values: %v", acct.Sqid, row.Name, err)
	} else {
		answer["stale"] = stale
	}
	writeJSON(w, http.StatusOK, answer)
}

// fleetHasInstances lists, sorted, the fleet's placed apps that have any
// instance key, including one whose body cannot be read: their instances'
// escrows are sealed to the current key. Conservative: it does not look
// for the escrows themselves. Includes trash until purged. Called under
// the account lock; lists at most one key per app when the store supports it.
func (s *Server) fleetHasInstances(ctx context.Context, acct *Account, fleet string) ([]string, error) {
	apps, err := s.fleetPlacedAppsIn(acct, fleet, true)
	if err != nil {
		return nil, err
	}
	if s.cfg.Releases == nil {
		return nil, errors.New("fleet instances: no deployment store")
	}
	var out []string
	for _, app := range apps {
		prefix := provision.RecordsPrefix(acct.Sqid, app)
		var keys []string
		if pages, ok := s.cfg.Releases.(release.PageLister); ok {
			keys, err = pages.ListPage(ctx, prefix, "", 1)
		} else {
			keys, err = s.cfg.Releases.List(ctx, prefix)
		}
		if err != nil {
			return nil, err
		}
		if len(keys) > 0 {
			out = append(out, app)
		}
	}
	return out, nil
}

// fleetHasSealedValues lists, sorted, the apps placed on fleet that hold any
// sealed var in any bundle, whatever key it says it is sealed to (§5.6: a
// value with no sealed_to may still be sealed to the current key). Includes
// trash until purged, since restore retains those same sealed values.
func (s *Server) fleetHasSealedValues(ctx context.Context, acct *Account, fleet string) ([]string, error) {
	apps, err := s.fleetPlacedAppsIn(acct, fleet, true)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, app := range apps {
		vars, _, err := s.appSealedVars(ctx, acct.Sqid, app)
		if err != nil {
			return nil, err
		}
		if len(vars) > 0 {
			out = append(out, app)
		}
	}
	return out, nil
}

// fleetStaleValues reports, for every app placed on fleet, the sealed vars
// in any bundle (default, named environments, instance overlays) whose
// sealed_to is not fp, an absent sealed_to included: values the fleet's boxes
// cannot open. Each app's names are split into those the console minted
// (store, mail and relay credentials) and the rest, each list sorted and
// never nil. Apps with nothing stale are left out. It is the stale report of
// the key door and of the fleet list, and nothing else: it refuses nothing.
func (s *Server) fleetStaleValues(ctx context.Context, acct *Account, fleet, fp string) ([]staleApp, error) {
	apps, err := s.fleetPlacedApps(acct, fleet)
	if err != nil {
		return nil, err
	}
	out := make([]staleApp, 0)
	for _, app := range apps {
		vars, envs, err := s.appSealedVars(ctx, acct.Sqid, app)
		if err != nil {
			return nil, err
		}
		stale := map[string]bool{}
		for _, v := range vars {
			if v.sealedTo != fp {
				stale[v.name] = true
			}
		}
		if len(stale) == 0 {
			continue
		}
		minted, err := s.mintedVarNames(ctx, acct.Sqid, app, envs)
		if err != nil {
			return nil, err
		}
		line := staleApp{App: app, Vars: []string{}, Minted: []string{}}
		for name := range stale {
			if minted[name] {
				line.Minted = append(line.Minted, name)
			} else {
				line.Vars = append(line.Vars, name)
			}
		}
		sort.Strings(line.Vars)
		sort.Strings(line.Minted)
		out = append(out, line)
	}
	return out, nil
}

// staleForTarget lists, sorted, the sealed vars of app, in any bundle (default,
// named environments, instance overlays), that the boxes of target cannot
// open: those whose sealed_to is not the target's key fingerprint, or is
// absent for a fleet (spec §5.5). An absent sealed_to is a value sealed
// before the field existed, so to the deployment key: it is not stale for the
// platform, and it is for a fleet (controller ruling). target is "" (the platform's boxes, the
// deployment key) or "fleet/<name>" (that fleet's key; a keyless fleet opens
// nothing, so every sealed value is stale for it). The same reading as
// fleetStaleValues, appSealedVars, so the two cannot disagree about what a
// bundle holds.
//
// CARLOS_RELAY is left out: the relay reconcile re-seals an envelope that is
// not sealed to the app's key by itself once the app is placed (Task 6b), so
// it is not a value the owner has to unset.
//
// It takes no lock. Callers that go on to write the placement hold the
// account lock (and, for a place, the app lock) from this read through the
// write (§5.2.1). It refuses nothing itself.
func (s *Server) staleForTarget(ctx context.Context, acct *Account, app, target string) ([]string, error) {
	var fp string
	if target == "" {
		fp = s.expectedSecretsFP()
	} else {
		name, ok := registry.FleetPlacement(target)
		if !ok {
			return nil, fmt.Errorf("console: stale for target: %q names no fleet", target)
		}
		reg, err := openRegistry(s.cfg.Registry)
		if err != nil {
			return nil, err
		}
		row, err := reg.GetFleet(name)
		if err != nil {
			return nil, err
		}
		if row == nil || row.Account != acct.Sqid {
			return nil, errFleetNotOwned{Fleet: name}
		}
		fp = row.SecretsKeyFP
	}
	vars, _, err := s.appSealedVars(ctx, acct.Sqid, app)
	if err != nil {
		return nil, err
	}
	set := map[string]bool{}
	for _, v := range vars {
		if v.name == relayVar {
			continue
		}
		switch {
		case target == "":
			// An absent sealed_to is a value sealed before the field
			// existed, to the deployment key: the platform's boxes open it
			// (the relay reconcile reads it the same way).
			if v.sealedTo != "" && v.sealedTo != fp {
				set[v.name] = true
			}
		case fp == "" || v.sealedTo != fp:
			// A fleet's boxes hold only the fleet's key. An empty fp is a
			// keyless fleet, which nothing is sealed to, an absent
			// sealed_to included.
			set[v.name] = true
		}
	}
	out := make([]string, 0, len(set))
	for name := range set {
		out = append(out, name)
	}
	sort.Strings(out)
	return out, nil
}

// fleetPlacedApps lists, sorted, the account's live apps placed on fleet,
// read as appPlacement reads one: the store's placement column, then the
// routes for an app placed before the column existed (one route listing for
// all of them).
func (s *Server) fleetPlacedApps(acct *Account, fleet string) ([]string, error) {
	return s.fleetPlacedAppsIn(acct, fleet, false)
}

func (s *Server) fleetPlacedAppsIn(acct *Account, fleet string, includeTrash bool) ([]string, error) {
	var apps []string
	var err error
	if includeTrash {
		apps, err = s.store.AppsIncludingTrashIn(acct.ID)
	} else {
		apps, err = s.store.AppsIn(acct.ID)
	}
	if err != nil {
		return nil, err
	}
	target := registry.PlacementTarget(fleet)
	var routes []registry.Route
	listed := false
	var out []string
	for _, app := range apps {
		// fleetPlacedAppsIn's callers carry no context yet.
		stored, haPool, err := s.store.appPlacementRow(context.Background(), acct.ID, app)
		if err != nil {
			return nil, err
		}
		placed, err := effectivePlacement(stored, haPool, func() (string, error) {
			if !listed {
				reg, err := openRegistry(s.cfg.Registry)
				if err != nil {
					return "", err
				}
				if routes, err = reg.List(); err != nil {
					return "", err
				}
				listed = true
			}
			return legacyFleetFromRoutes(routes, acct.Sqid, app), nil
		})
		if err != nil {
			return nil, err
		}
		if placed == target {
			out = append(out, app)
		}
	}
	return out, nil
}

// sealedVar is one sealed var of one bundle.
type sealedVar struct{ name, sealedTo string }

// appSealedVars reads every sealed var of app: its default bundle, each
// named environment and each instance overlay. It also returns the named
// environments it read. A console with no deployment store has none.
func (s *Server) appSealedVars(ctx context.Context, sqid, app string) ([]sealedVar, []string, error) {
	st := s.cfg.Releases
	if st == nil {
		return nil, nil, nil
	}
	var out []sealedVar
	add := func(m *appconfig.Manifest) {
		if m == nil {
			return
		}
		for name, v := range m.Vars {
			if v.Kind == "secret" {
				out = append(out, sealedVar{name, v.SealedTo})
			}
		}
	}
	def, err := appconfig.Get(ctx, st, sqid, app)
	if err != nil {
		return nil, nil, err
	}
	add(def)
	envs, err := appconfig.ListEnvironments(ctx, st, sqid, app)
	if err != nil {
		return nil, nil, err
	}
	for _, env := range envs {
		if !appconfig.ValidEnvironmentName(env) {
			continue
		}
		m, _, found, err := appconfig.GetEnvironment(ctx, st, sqid, app, env)
		if err != nil {
			return nil, nil, err
		}
		if found {
			add(m)
		}
	}
	prefix := appconfig.InstancesConfigPrefix(sqid, app)
	keys, err := st.List(ctx, prefix)
	if err != nil {
		return nil, nil, err
	}
	for _, k := range keys {
		host, ok := strings.CutSuffix(strings.TrimPrefix(k, prefix), ".json")
		if !ok || !appconfig.ValidInstanceHost(host) {
			continue
		}
		m, _, found, err := appconfig.LoadInstanceConfig(ctx, st, sqid, app, host)
		if err != nil {
			return nil, nil, err
		}
		if found {
			add(m)
		}
	}
	return out, envs, nil
}

// mintedVarNames is the set of sealed var names the console mints for app:
// the store's key halves and scan callback secret under each of its store
// prefixes (the app's and each named environment's, and the default), the
// SMTP password under each sender's prefix (and the default), and the relay
// credential.
func (s *Server) mintedVarNames(ctx context.Context, sqid, app string, envs []string) (map[string]bool, error) {
	st := s.cfg.Releases
	names := map[string]bool{relayVar: true}
	storePrefixes := []string{objstore.DefaultEnvPrefix}
	for _, env := range append([]string{""}, envs...) {
		rec, _, err := objstore.GetIn(ctx, st, sqid, app, env)
		if err != nil {
			return nil, err
		}
		storePrefixes = append(storePrefixes, storeEffectivePrefix(rec))
	}
	for _, p := range storePrefixes {
		_, _, _, accessKey, secretKey := objstore.EnvNames(p)
		names[accessKey], names[secretKey], names[p+"_SCAN_CALLBACK_SECRET"] = true, true, true
	}
	mailPrefixes := []string{mail.DefaultEnvPrefix}
	senders, err := mail.ListSenders(ctx, st, sqid, app)
	if err != nil {
		return nil, err
	}
	for _, sn := range senders {
		if sn != nil && sn.Declared != nil && sn.Declared.EnvPrefix != "" {
			mailPrefixes = append(mailPrefixes, sn.Declared.EnvPrefix)
		}
	}
	for _, p := range mailPrefixes {
		_, _, _, pass, _ := mail.EnvNames(p)
		names[pass] = true
	}
	return names, nil
}
