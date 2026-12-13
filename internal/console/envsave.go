// Save on the app settings page's Environments form (console secrets,
// Task 8): one conditional config write per Save through the shared write
// boundary (writeConfig), no restart requested, then "After you save" from
// the shared classifier (classifyConfigWrite), the same WriteReach the CLI's
// restart notice is built from. Retry (op=check) re-runs that classification
// and writes nothing.
//
// What Save never does: request a restart (no restart-scope or
// restart-generation write; spec "How Save applies"), write more than the
// one staged bundle, or put a value or an envelope into a log line, an audit
// row or a refusal.
package console

import (
	"fmt"
	"net/http"
	"sort"

	"github.com/carlosframework/platform/internal/appconfig"
)

// envOutcome is "After you save": where one write lands, bucket by bucket,
// in the page's words. Every host comes from one appconfig.WriteReach
// (envOutcomeOf), so the page and the CLI notice (reachWire) cannot
// disagree about a route.
type envOutcome struct {
	Bundle string // the bundle written: "default" or the environment
	Title  string // its card's title
	Count  int    // changes saved; 0 for a Retry, which saved nothing

	Self, Yours, Starting []envOutcomeRow
	Unseen                []string
	Blocked               []appconfig.BlockedHost
	Undelivered           []string
	Unresolved            []string
	// Unknown: this console did not look (no registry, or one that would not
	// open or list). Never drawn as an empty answer.
	Unknown bool

	// The Retry form's fields: the bundle and the keys the save touched.
	CheckBundle string
	CheckKeys   []string
}

// envOutcomeRow is one route in a bucket: its chip, and for Yours the How
// sentence (Line, then for a sidecar a link to Running and the rest).
type envOutcomeRow struct {
	Host, Chip, Line, Link, After string

	why appconfig.ReachWhy
}

// Empty reports whether the write reached nothing this box can name.
func (o *envOutcome) Empty() bool {
	return len(o.Self)+len(o.Yours)+len(o.Starting)+len(o.Unseen)+len(o.Blocked)+len(o.Undelivered)+len(o.Unresolved) == 0
}

// Asleep and NotRunning say which Starting lines the page explains.
func (o *envOutcome) Asleep() bool     { return o.startingWhy(appconfig.ReachWhyAsleep) }
func (o *envOutcome) NotRunning() bool { return o.startingWhy(appconfig.ReachWhyNotRunning) }

func (o *envOutcome) startingWhy(why appconfig.ReachWhy) bool {
	for _, r := range o.Starting {
		if r.why == why {
			return true
		}
	}
	return false
}

// envOutcomeOf words one classification. ok false is "this console did not
// look": Unknown, with Retry.
func envOutcomeOf(c envPageCopy, bundle, title string, count int, keys []string, reach appconfig.WriteReach, ok bool) *envOutcome {
	o := &envOutcome{Bundle: bundle, Title: title, Count: count, CheckBundle: bundle, CheckKeys: keys}
	if !ok {
		o.Unknown = true
		return o
	}
	for _, h := range reach.Self {
		o.Self = append(o.Self, envOutcomeRow{Host: h.Host, Chip: c.OutcomeSelf})
	}
	for _, h := range reach.Yours {
		row := envOutcomeRow{Host: h.Host, Chip: c.OutcomeYou}
		switch h.How {
		case appconfig.ReachHowSidecar:
			row.Line, row.Link, row.After = envFill(c.OutcomeYouSidecar, "host", h.Host), c.OutcomeCheckRun, c.OutcomeSidecarAfter
		default:
			// addr, and any How a later classifier adds: restart it the way
			// you started it is true of every route CARLOS does not restart.
			row.Line = envFill(c.OutcomeYouAddr, "host", h.Host)
		}
		o.Yours = append(o.Yours, row)
	}
	for _, h := range reach.Starting {
		chip := c.OutcomeAsleep
		if h.Why != appconfig.ReachWhyAsleep {
			chip = c.OutcomeNotRunning
		}
		o.Starting = append(o.Starting, envOutcomeRow{Host: h.Host, Chip: chip, why: h.Why})
	}
	o.Unseen = append(o.Unseen, reach.Unseen...)
	o.Blocked = append(o.Blocked, reach.Blocked...)
	o.Undelivered = append(o.Undelivered, reach.Undelivered...)
	for _, h := range reach.Unresolved {
		o.Unresolved = append(o.Unresolved, h.Host)
	}
	return o
}

// envSaveBeforeWrite, when set, runs in Save just before the shared
// writer: a test hook, nil in production.
var envSaveBeforeWrite func()

// envFormSave is Save: the staged bundle's one write at the version the
// page showed, then the outcome. The gates before it (membership, CSRF, the
// form's own refusals) are handleEnvForm's; the write boundary's rules
// (environment, var names and values, the seal check under the account
// lock) are writeConfig's, the same function the JSON door's checks are.
func (s *Server) envFormSave(w http.ResponseWriter, r *http.Request, p page, acct *Account, addr string, d *envDraft) {
	sv := p.Settings
	c := sv.EnvCopy
	if d.Empty() {
		sv.EnvError = c.NothingToSave
		s.render(w, http.StatusOK, "app_settings", p)
		return
	}
	// Every envelope must have been sealed to the key the app's boxes hold
	// now. Each carries the key that sealed it; one sealed before the key
	// changed is refused here, with every envelope dropped (they all came
	// from pages that sealed to the old key) and the rest kept.
	if seal := sv.EnvSeal; seal != nil {
		for _, sec := range d.Secrets {
			if sec.FP != seal.SealedTo {
				d.Secrets = map[string]envSecret{}
				applyEnvDraft(sv, d, &envFormRefusal{Code: envRefuseKeyChange})
				s.render(w, http.StatusConflict, "app_settings", p)
				return
			}
		}
	}
	ctx := r.Context()
	card := envCardFor(sv.Envs, d.Bundle)
	// The version the page showed the staged bundle at, as posted. A form
	// without one cannot say what it was looking at, so it is not written:
	// the conflict path re-reads it, as for a bundle that moved.
	want, verOK := appconfig.ParseBundleVersion(r.PostFormValue("ver." + d.Bundle))
	var removed int
	var ref *configRefusal
	if !verOK || card == nil {
		ref = &configRefusal{Code: configRefusalConflict, Status: http.StatusConflict}
	} else {
		in, unset := d.writeInput()
		if envSaveBeforeWrite != nil {
			envSaveBeforeWrite()
		}
		removed, ref = s.writeConfig(ctx, acct, p.AppName, d.envName(), &want, in, unset)
		if ref == nil {
			bundle := configBundleName(d.envName())
			// Counts and the bundle, never keys or values: the JSON door's
			// row, naming this door.
			s.auditActivity(acct, p.AppName, addr, Activity{
				Action: "config", TargetType: "environment", Target: bundle,
				Detail: fmt.Sprintf("config: %d set, %d unset (%s) (console)", len(in), removed, bundle),
			})
			s.bumpSerial(ctx)
			keys := envWrittenKeys(in, unset)
			reach, ok := s.classifyConfigWrite(ctx, acct.Sqid, p.AppName, d.envName(), keys)
			sv.EnvOutcome = envOutcomeOf(c, d.Bundle, card.Title, len(d.changes()), keys, reach, ok)
			// Drawn fresh: the new versions, nothing staged.
			sv.Envs, sv.EnvsUnavailable = s.envCards(ctx, acct, p.AppName, p.Detail.Routes)
			s.render(w, http.StatusOK, "app_settings", p)
			return
		}
	}
	if ref.Code == configRefusalStore || ref.Code == configRefusalSealKey {
		// Storage failed during the save: a read or a write, of any kind,
		// the seal check's key read included (configRefusalSealKey is only
		// ever a storage failure; a key that does not match is its own code).
		// As for a read that failed when the page was assembled, the
		// section is unavailable and nothing posted is drawn back (no
		// draft, no values, no envelopes, no fingerprints). The one place
		// the form door handles a storage failure.
		sv.Envs, sv.EnvsUnavailable = nil, true
		sv.EnvDraft, sv.EnvSummary, sv.EnvError = nil, "", ""
		status := ref.Status
		if status == 0 {
			status = http.StatusBadGateway
		}
		s.render(w, status, "app_settings", p)
		return
	}
	if ref.Code == configRefusalConflict {
		// Nothing was written. Drawn from the bundles as they are now, the
		// ordinary changes put back on top, the sealed ones dropped: they
		// were sealed against a page that is gone, and are entered again.
		sv.Envs, sv.EnvsUnavailable = s.envCards(ctx, acct, p.AppName, p.Detail.Routes)
		var nd *envDraft
		if fresh := envCardFor(sv.Envs, d.Bundle); fresh != nil {
			nd = d.rebase(fresh)
		}
		applyEnvDraft(sv, nd, nil)
		sv.EnvError = c.refusal(ref, sv.EnvSealFleet)
		s.render(w, http.StatusConflict, "app_settings", p)
		return
	}
	// Any other refusal: nothing was written, the draft stays, less what
	// the refusal is about (never drawn back), and the row it names opens.
	switch ref.Code {
	case configRefusalKeylessFleet, configRefusalSealedWrongKey, configRefusalSealedUnchecked, configRefusalSealedOld, configRefusalSealedFormat:
		// Every secret on the page was sealed by the same page to the same
		// key, in the same format: if one is refused for its key or its
		// format, all of them would be.
		d.Secrets = map[string]envSecret{}
	default:
		if ref.Var != "" {
			d.drop(ref.Var)
		}
	}
	applyEnvDraft(sv, d, nil)
	envOpenRow(sv, d.Bundle, ref.Var)
	sv.EnvError = c.refusal(ref, sv.EnvSealFleet)
	status := ref.Status
	if status == 0 {
		status = http.StatusBadRequest
	}
	s.render(w, status, "app_settings", p)
}

// envFormCheck is Retry: the classification for the bundle and keys the
// Retry form carries, and no write. Only names are read from it, each
// checked; anything else is refused rather than classified as something
// it is not (fewer keys would hide a route the shadowing test should show).
func (s *Server) envFormCheck(w http.ResponseWriter, r *http.Request, p page, acct *Account) {
	sv := p.Settings
	c := sv.EnvCopy
	bundle := r.PostFormValue("check_bundle")
	card := envCardFor(sv.Envs, bundle)
	keys := r.PostForm["check_key"]
	valid := card != nil && len(keys) <= envCheckMaxKeys
	for _, k := range keys {
		valid = valid && appconfig.ValidVarName(k)
	}
	if !valid {
		sv.EnvError = c.OutcomeCheckBad
		s.render(w, http.StatusBadRequest, "app_settings", p)
		return
	}
	keys = append([]string(nil), keys...)
	sort.Strings(keys)
	envName := ""
	if bundle != appconfig.DefaultBundle {
		envName = bundle
	}
	reach, ok := s.classifyConfigWrite(r.Context(), acct.Sqid, p.AppName, envName, keys)
	sv.EnvOutcome = envOutcomeOf(c, bundle, card.Title, 0, keys, reach, ok)
	s.render(w, http.StatusOK, "app_settings", p)
}

// envCheckMaxKeys bounds one Retry: far more keys than one page's save can
// touch, few enough that a forged form cannot make one check expensive.
const envCheckMaxKeys = 512

// envWrittenKeys is writtenKeys over the form's input, sorted (the Retry
// form carries them in this order).
func envWrittenKeys(in map[string]configVarIn, unset []string) []string {
	sets := make(map[string]appconfig.Var, len(in))
	for k := range in {
		sets[k] = appconfig.Var{}
	}
	keys := writtenKeys(sets, unset)
	sort.Strings(keys)
	return keys
}

func envCardFor(cards []*EnvCard, bundle string) *EnvCard {
	for _, c := range cards {
		if c.Bundle == bundle {
			return c
		}
	}
	return nil
}

// envOpenRow opens name's row on bundle's card, so a refusal about it is
// next to it.
func envOpenRow(sv *SettingsView, bundle, name string) {
	if name == "" {
		return
	}
	if card := envCardFor(sv.Envs, bundle); card != nil {
		for i := range card.Vars {
			if card.Vars[i].Name == name {
				card.Vars[i].Open = true
			}
		}
	}
}

// rebase is d's ordinary changes over card as it is now, at its version:
// every ordinary set kept (normalize draws it as the row's change, a new
// row, or a secret's replacement, and drops only one that now equals what
// is stored), removals of what is still there. Secrets are dropped.
func (d *envDraft) rebase(card *EnvCard) *envDraft {
	nd := newEnvDraft(card)
	for k, v := range d.Values {
		nd.New[k] = v
	}
	for k, v := range d.New {
		nd.New[k] = v
	}
	for _, k := range d.Unset {
		if _, ok := card.stored[k]; ok {
			nd.Unset = append(nd.Unset, k)
		}
	}
	nd.normalize()
	return nd
}
