// The app settings page's editable Environments section (console secrets,
// Task 7): one form over every bundle card, staged changes carried in its
// own fields (no server-side draft, spec "Left to the builder"), one bundle
// staged at a time because Save is one config write.
//
// Form protocol, POST /a/{sqid}/apps/{app}/settings/environments, sent
// application/x-www-form-urlencoded only:
//
//	csrf                   csrfToken(session), csrf.go
//	bundle                 the bundle with staged changes, "" when none
//	ver.<b>                every card's version as the page showed it
//	sealed_to              the fingerprint of the key the page seals to:
//	                       the provenance of the envelopes the browser
//	                       sealed for this submit (env.*, addenv.*)
//	val.<b>.<NAME>         an existing ordinary setting's value (prefilled)
//	orig.<b>.<NAME>        the value that field was drawn with: an edit is
//	                       val != orig, whatever storage holds now
//	sec.<b>.<NAME>         an existing secret's Replace field: plaintext,
//	                       rendered disabled, enabled and stripped by the
//	                       sealing script; never accepted here
//	env.<b>.<NAME>         the Replace field's envelope
//	new.<b>.<NAME>         a staged ordinary set: a new setting, or one
//	                       replacing a secret of that name
//	newenv.<b>.<NAME>      a staged secret's envelope, new or replacing,
//	fp.<b>.<NAME>          and the fingerprint of the key that sealed it
//	rm.<b>                 a staged removal (repeated)
//	add.<b>.name, .value   the add row; .secret ("" or "1") ticks it
//	addenv.<b>             secret, and then carries the sealed value and
//	                       .value must be gone
//	op                     add:<b> | remove:<b>.<NAME> | undo:<b>.<NAME> |
//	                       discard | stage | save | check
//	check_bundle           Retry's own small form (op=check): the bundle a
//	check_key              save wrote, and each key it touched (repeated)
//
// <b> is "default" for the default bundle or the environment's name. Only
// rm.<b> and check_key repeat. Anything else posted twice, any field the
// protocol does not name, any secret plaintext (a non-empty sec.*, or an
// add row ticked Secret that still carries its value, on ANY op), any
// non-empty env.*, newenv.* or addenv.* that is not an envelope, and two
// fields staging one var two ways are refused with the Unsealed copy before
// any op runs: nothing is drawn back and nothing is written.
//
// A post is drawn against every card as read now. If any read fails (the
// default bundle, the listing, or any named bundle), the section is
// unavailable for that request: nothing is written and nothing posted is
// drawn back; the page says so and offers Try again, a plain reload.
package console

import (
	"context"
	"errors"
	"log"
	"mime"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
)

// envSealView is what the page's form tells the sealing script: the key,
// the envelope version ("1" or "2", decided as the config GET decides), the
// binding for v2, and the key's fingerprint for sealed_to.
type envSealView struct {
	Pub      string
	Version  string
	Account  string
	App      string
	SealedTo string
}

// envSection fills the section's editing half of sv: who may edit, the
// seal key, the copy and the script.
func (s *Server) envSection(ctx context.Context, sv *SettingsView, acct *Account, app string) {
	sv.EnvCopy = envCopyFor(s.consoleName())
	sv.ConfigSealJS = configSealJS
	// Any account member may edit (spec "Other calls"); accountApp has
	// already admitted only members, so a bucket is the one condition.
	sv.EnvCanEdit = s.cfg.Releases != nil
	sealer, err := s.sealKeyFor(ctx, acct.Sqid, app)
	var keyless errFleetNoSecretsKey
	switch {
	case err == nil && len(sealer.Also()) > 0:
		// The app's secrets are also sealed to a region's own key (region
		// secrets key spec §5), and the page's script seals to one key.
		// So the page offers no secret editing for this app and says to
		// use the CLI, which seals every copy. A write that reached the
		// door without them is refused there (configCheckSealedAlso).
		sv.EnvSealOff = "region-keys"
	case err == nil:
		v := &envSealView{Pub: sealer.PublicKeyB64(), Version: "1", SealedTo: sealer.Fingerprint()}
		// handleAPIConfigGet's rule: secrets_account present means v2.
		if sealer.Bound() {
			v.Version, v.Account, v.App = "2", acct.Sqid, app
		}
		sv.EnvSeal = v
	case errors.As(err, &keyless):
		sv.EnvSealOff, sv.EnvSealFleet = "keyless", keyless.Fleet
	case errors.Is(err, errNoDeploymentKey), errors.Is(err, errDeploymentKeyUnreadable):
		if errors.Is(err, errDeploymentKeyUnreadable) {
			log.Printf("console: settings seal key %s/%s: %v", acct.Sqid, app, err)
		}
		sv.EnvSealOff = "no-key"
	default:
		log.Printf("console: settings seal key %s/%s: %v", acct.Sqid, app, err)
		sv.EnvSealOff = "unavailable"
	}
}

// envSecret is one staged secret: its envelope and the fingerprint of the
// key that sealed it, kept together through every round trip. The page's
// current key never relabels an envelope it did not seal.
type envSecret struct{ Envelope, FP string }

// envDraft is one bundle's staged changes: ordinary sets (Values: changes
// to settings drawn as ordinary rows; New: new settings, and ordinary
// replacements of secrets), secrets (new or replacing, as envelopes with
// their key) and removals. Version is the bundle's version as the page that
// staged them showed it, which Save writes at.
type envDraft struct {
	Bundle  string
	Version string
	Values  map[string]string
	New     map[string]string
	Secrets map[string]envSecret
	Unset   []string

	// The add row to draw again after a refused add: its bundle, name and
	// (ordinary only) value. A secret's value is never drawn.
	AddBundle, AddName, AddValue string
	AddSecret                    bool

	stored map[string]appconfig.Var
}

func newEnvDraft(card *EnvCard) *envDraft {
	return &envDraft{Bundle: card.Bundle, Version: card.Version, Values: map[string]string{},
		New: map[string]string{}, Secrets: map[string]envSecret{}, stored: card.stored}
}

// Empty reports whether nothing is staged.
func (d *envDraft) Empty() bool {
	return d == nil || len(d.Values)+len(d.New)+len(d.Secrets)+len(d.Unset) == 0
}

func (d *envDraft) removing(name string) bool {
	for _, n := range d.Unset {
		if n == name {
			return true
		}
	}
	return false
}

// drop forgets everything staged for name.
func (d *envDraft) drop(name string) {
	delete(d.Values, name)
	delete(d.New, name)
	delete(d.Secrets, name)
	out := d.Unset[:0]
	for _, n := range d.Unset {
		if n != name {
			out = append(out, n)
		}
	}
	d.Unset = out
}

// envName is the bundle's environment name as writeConfig takes it: "" for
// the default bundle.
func (d *envDraft) envName() string {
	if d.Bundle == appconfig.DefaultBundle {
		return ""
	}
	return d.Bundle
}

// writeInput is the draft as writeConfig's sets and unsets (Save), each
// secret marked sealed to the key that sealed it.
func (d *envDraft) writeInput() (map[string]configVarIn, []string) {
	in := map[string]configVarIn{}
	for k, v := range d.Values {
		in[k] = configVarIn{Kind: "env", Value: v}
	}
	for k, v := range d.New {
		in[k] = configVarIn{Kind: "env", Value: v}
	}
	for k, e := range d.Secrets {
		in[k] = configVarIn{Kind: "secret", Envelope: e.Envelope, SealedTo: e.FP}
	}
	return in, append([]string(nil), d.Unset...)
}

// normalize puts each ordinary set where the card draws it: a set of a
// name stored as an ordinary setting is that row's change (Values, dropped
// when it equals what is stored: there is nothing to change), anything
// else is a New row. Representation only: no set is lost.
func (d *envDraft) normalize() {
	for k, v := range d.New {
		if s, ok := d.stored[k]; ok && s.Kind != "secret" {
			delete(d.New, k)
			if s.Value != v {
				d.Values[k] = v
			}
		}
	}
	for k, v := range d.Values {
		if s, ok := d.stored[k]; !ok || s.Kind == "secret" {
			delete(d.Values, k)
			d.New[k] = v
		}
	}
}

type envChangeKind int

const (
	envChangeNew envChangeKind = iota
	envChangeNewSecret
	envChangeValue
	envChangeSecret
	envChangeRemoved
)

type envChange struct {
	name string
	kind envChangeKind
}

// changes is the draft one change per name, sorted by name.
func (d *envDraft) changes() []envChange {
	var out []envChange
	for k := range d.Values {
		out = append(out, envChange{k, envChangeValue})
	}
	for k := range d.New {
		if _, ok := d.stored[k]; ok {
			out = append(out, envChange{k, envChangeValue})
		} else {
			out = append(out, envChange{k, envChangeNew})
		}
	}
	for k := range d.Secrets {
		if _, ok := d.stored[k]; ok {
			out = append(out, envChange{k, envChangeSecret})
		} else {
			out = append(out, envChange{k, envChangeNewSecret})
		}
	}
	for _, k := range d.Unset {
		out = append(out, envChange{k, envChangeRemoved})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out
}

// envFormRefusal is a staging refusal: what went wrong (the envRefuse*
// codes), the var it is about and the card it names ("" if none). The
// section's copy words it (envPageCopy.staging).
type envFormRefusal struct {
	Code string
	Var  string
	Env  string
}

// The staging refusals.
const (
	envRefuseUnsealed  = "unsealed"
	envRefuseOneBundle = "one-bundle"
	envRefuseNoName    = "no-name"
	envRefuseVarName   = "var-name"
	envRefuseTaken     = "taken"
	envRefuseEmptySec  = "empty-secret"
	envRefuseVarValue  = "var-value"
	envRefuseKeyChange = "key-changed"
)

// envFormOp is a parsed op button.
type envFormOp struct {
	verb   string // add, remove, undo, discard, stage, save, check
	bundle string
	name   string
}

func parseEnvOp(raw string) (envFormOp, bool) {
	verb, rest, _ := strings.Cut(raw, ":")
	switch verb {
	case "discard", "stage", "save", "check":
		return envFormOp{verb: verb}, rest == ""
	case "add":
		return envFormOp{verb: verb, bundle: rest}, rest != ""
	case "remove", "undo":
		b, n, ok := strings.Cut(rest, ".")
		return envFormOp{verb: verb, bundle: b, name: n}, ok && b != "" && n != ""
	}
	return envFormOp{}, false
}

// envField splits a posted field name into its kind, bundle and var name.
// ok is false for a name the protocol does not have.
func envField(key string) (kind, bundle, name string, ok bool) {
	switch key {
	case "csrf", "bundle", "sealed_to", "op", "check_bundle", "check_key":
		return key, "", "", true
	}
	kind, rest, found := strings.Cut(key, ".")
	if !found || rest == "" {
		return "", "", "", false
	}
	switch kind {
	case "ver", "rm", "addenv":
		return kind, rest, "", !strings.Contains(rest, ".")
	case "val", "orig", "sec", "env", "new", "newenv", "fp":
		b, n, ok := strings.Cut(rest, ".")
		return kind, b, n, ok && b != "" && n != ""
	case "add":
		b, part, ok := strings.Cut(rest, ".")
		if !ok || b == "" || (part != "name" && part != "value" && part != "secret") {
			return "", "", "", false
		}
		return "add." + part, b, "", true
	}
	return "", "", "", false
}

// envFormMaxFields bounds one post's fields: far more than a page of
// settings draws, few enough that a forged form cannot make one parse or
// one draft expensive.
const envFormMaxFields = 2000

// envClassify reads the whole request once, before any op is looked at,
// and reports whether it must be refused unread (the Unsealed copy, no
// draft): a field the protocol does not name, a field that may appear once
// posted twice, a Secret flag other than "" or "1", secret plaintext (a
// non-empty sec.*, or any card's add row ticked Secret that still carries
// its value), a non-empty env.*, newenv.* or addenv.* that is not an
// envelope (appconfig.CheckEnvelope: the one place envelope fields are
// validated, whatever storage does next), a val without the orig it was
// drawn with (or the reverse), a carried envelope without its key (or the
// reverse), or one var staged two ways at once. Every op passes through it:
// Save, Retry, Remove and Discard as much as Add.
func envClassify(form url.Values) bool {
	type varKey struct{ b, n string }
	ways := map[varKey]int{}
	for key, vs := range form {
		kind, b, n, ok := envField(key)
		if !ok {
			return true
		}
		if kind != "rm" && kind != "check_key" && len(vs) != 1 {
			return true
		}
		v := ""
		if len(vs) > 0 {
			v = vs[0]
		}
		switch kind {
		case "sec":
			if v != "" {
				return true
			}
		case "add.secret":
			if v != "" && v != "1" {
				return true
			}
			if v == "1" && form.Get("add."+b+".value") != "" {
				return true
			}
		case "val":
			if _, ok := form["orig."+b+"."+n]; !ok {
				return true
			}
			ways[varKey{b, n}]++
		case "orig":
			if _, ok := form["val."+b+"."+n]; !ok {
				return true
			}
		case "newenv":
			if _, ok := form["fp."+b+"."+n]; !ok {
				return true
			}
			if appconfig.CheckEnvelope(v) != nil {
				return true
			}
			ways[varKey{b, n}]++
		case "fp":
			if _, ok := form["newenv."+b+"."+n]; !ok {
				return true
			}
		case "new":
			ways[varKey{b, n}]++
		case "env":
			if v != "" {
				if appconfig.CheckEnvelope(v) != nil {
					return true
				}
				ways[varKey{b, n}]++
			}
		case "addenv":
			if v != "" && appconfig.CheckEnvelope(v) != nil {
				return true
			}
		case "rm":
			for _, rn := range vs {
				ways[varKey{b, rn}]++
			}
		}
	}
	for _, n := range ways {
		if n > 1 {
			return true
		}
	}
	return false
}

// envAddFilled reports whether card b's add row holds anything typed or
// sealed: a Save, or an op on another card, must not drop it unsaid.
func envAddFilled(form url.Values, b string) bool {
	return strings.TrimSpace(form.Get("add."+b+".name")) != "" || form.Get("add."+b+".value") != "" || form.Get("addenv."+b) != ""
}

// parseEnvForm reads the posted form, already through envClassify, against
// the cards as read now and returns the draft to draw, with the op applied,
// and the refusal to show with it (nil when there is none). It writes
// nothing; save and check are returned as the draft they would write (the
// caller acts on the op).
//
// Every staged change is read from the form as the page drew it, before
// anything is compared with storage: an edit is a val that differs from
// its orig, a carried set or removal stays one whatever storage now holds,
// so a bundle that moved meanwhile reaches Save's conflict path with the
// changes intact rather than losing them here.
func parseEnvForm(form url.Values, cards []*EnvCard) (*envDraft, *envFormRefusal) {
	byBundle := map[string]*EnvCard{}
	for _, card := range cards {
		byBundle[card.Bundle] = card
	}
	var ref *envFormRefusal
	refuse := func(r *envFormRefusal) {
		if ref == nil {
			ref = r
		}
	}
	sealedTo := form.Get("sealed_to")
	posted := form.Get("bundle")
	op, opOK := parseEnvOp(form.Get("op"))
	if !opOK {
		op = envFormOp{verb: "stage"}
	}
	if op.verb == "discard" {
		return nil, nil
	}

	// Every bundle's changes as posted.
	drafts := map[string]*envDraft{}
	draftFor := func(card *EnvCard) *envDraft {
		d := drafts[card.Bundle]
		if d == nil {
			d = newEnvDraft(card)
			drafts[card.Bundle] = d
		}
		return d
	}
	for _, card := range cards {
		b := card.Bundle
		d := draftFor(card)
		if v, ok := appconfig.ParseBundleVersion(form.Get("ver." + b)); ok {
			d.Version = v.String()
		}
		for key, vs := range form {
			kind, fb, name, _ := envField(key)
			if fb != b || len(vs) == 0 {
				continue
			}
			switch kind {
			case "val":
				if appconfig.ValidVarName(name) && vs[0] != form.Get("orig."+b+"."+name) {
					d.Values[name] = vs[0]
				}
			case "new":
				if appconfig.ValidVarName(name) {
					d.New[name] = vs[0]
				}
			case "env", "newenv":
				// envClassify has checked the envelope.
				if vs[0] == "" || !appconfig.ValidVarName(name) {
					continue
				}
				fp := sealedTo
				if kind == "newenv" {
					fp = form.Get("fp." + b + "." + name)
				}
				d.Secrets[name] = envSecret{Envelope: vs[0], FP: fp}
			case "rm":
				for _, n := range vs {
					if appconfig.ValidVarName(n) && !d.removing(n) {
						d.Unset = append(d.Unset, n)
					}
				}
			}
		}
		sort.Strings(d.Unset)
	}

	// The op.
	adds := map[string]bool{} // add rows this op stages
	switch op.verb {
	case "remove", "undo":
		if card := byBundle[op.bundle]; card != nil {
			d := draftFor(card)
			d.drop(op.name)
			if _, exists := card.stored[op.name]; exists && op.verb == "remove" {
				d.Unset = append(d.Unset, op.name)
				sort.Strings(d.Unset)
			}
		}
	case "add":
		adds[op.bundle] = true
	case "stage":
		// Enter in an add row submits the form's default button, the
		// hidden stage: a typed name there means add.
		for _, card := range cards {
			if strings.TrimSpace(form.Get("add."+card.Bundle+".name")) != "" {
				adds[card.Bundle] = true
				break
			}
		}
	case "save":
		// Save takes what a filled add row holds as part of this save.
		for _, card := range cards {
			if envAddFilled(form, card.Bundle) {
				adds[card.Bundle] = true
			}
		}
	}
	for _, card := range cards {
		if adds[card.Bundle] {
			if r := envAdd(form, card, draftFor(card), sealedTo); r != nil {
				refuse(r)
			}
		}
	}
	for _, d := range drafts {
		d.normalize()
	}

	// One bundle at a time: the posted one if it has changes, else the
	// first card that does. A filled add row counts as a change of its
	// card's, so nothing typed anywhere is dropped without a word.
	changed := func(card *EnvCard) bool {
		d := drafts[card.Bundle]
		return !d.Empty() || d.AddBundle != "" || envAddFilled(form, card.Bundle)
	}
	var keep *envDraft
	if card := byBundle[posted]; card != nil && changed(card) {
		keep = drafts[posted]
	}
	others := false
	for _, card := range cards {
		if !changed(card) {
			continue
		}
		if keep == nil {
			keep = drafts[card.Bundle]
		} else if drafts[card.Bundle] != keep {
			others = true
		}
	}
	if others && keep != nil {
		ref = &envFormRefusal{Code: envRefuseOneBundle, Env: byBundle[keep.Bundle].Title}
	}
	return keep, ref
}

// envAdd stages the add row of card into d, or says why not. A secret row
// arrives sealed (addenv.<b>, sealed to sealedTo) with its value field gone
// (envClassify has already refused one that still carries it, and any
// addenv that is not an envelope).
func envAdd(form url.Values, card *EnvCard, d *envDraft, sealedTo string) *envFormRefusal {
	b := card.Bundle
	name := strings.TrimSpace(form.Get("add." + b + ".name"))
	value := form.Get("add." + b + ".value")
	secret := form.Get("add."+b+".secret") == "1"
	envelope := form.Get("addenv." + b)
	redraw := func(code string) *envFormRefusal {
		d.AddBundle, d.AddName, d.AddSecret = b, name, secret
		if !secret {
			d.AddValue = value
		}
		return &envFormRefusal{Code: code, Var: name, Env: card.Title}
	}
	if name == "" {
		if value == "" && envelope == "" {
			return nil // an untouched row
		}
		return redraw(envRefuseNoName)
	}
	if !appconfig.ValidVarName(name) {
		return redraw(envRefuseVarName)
	}
	_, stored := card.stored[name]
	_, staged := d.New[name]
	_, stagedValue := d.Values[name]
	_, stagedSecret := d.Secrets[name]
	if (stored && !d.removing(name)) || staged || stagedValue || stagedSecret {
		return redraw(envRefuseTaken)
	}
	d.drop(name)
	if secret {
		if envelope == "" {
			return redraw(envRefuseEmptySec)
		}
		d.Secrets[name] = envSecret{Envelope: envelope, FP: sealedTo}
		return nil
	}
	if appconfig.ValidVarValue(value) != nil {
		return redraw(envRefuseVarValue)
	}
	// Removed, then added back, ordinary: an explicit ordinary set, which
	// normalize draws as the row's change or as the secret's replacement.
	d.New[name] = value
	return nil
}

// applyEnvDraft draws d onto its card: staged rows marked, changed values
// shown, replacements of one kind by the other drawn as the new kind, new
// ones appended; and the save bar's line.
func applyEnvDraft(sv *SettingsView, d *envDraft, ref *envFormRefusal) {
	sv.EnvDraft = d
	if ref != nil {
		sv.EnvError = sv.EnvCopy.staging(ref)
	}
	if d == nil {
		return
	}
	for _, card := range sv.Envs {
		if card.Bundle != d.Bundle {
			continue
		}
		card.Version = d.Version
		for i := range card.Vars {
			row := &card.Vars[i]
			_, secretSet := d.Secrets[row.Name]
			newValue, ordinarySet := d.New[row.Name]
			switch {
			case d.removing(row.Name):
				row.Staged = "removed"
			case secretSet:
				// A secret's new value, or an ordinary setting replaced by
				// a secret: drawn sealed.
				row.Secret, row.Value, row.Staged = true, "", "changed"
			case ordinarySet:
				// A secret replaced by an ordinary setting.
				row.Secret, row.Value, row.Staged = false, newValue, "replaced"
			case !row.Secret:
				if v, ok := d.Values[row.Name]; ok {
					row.Value, row.Staged = v, "changed"
				}
			}
			if ref != nil && ref.Var == row.Name {
				row.Open = true
			}
		}
		var added []EnvVarRow
		for k, v := range d.New {
			if _, ok := d.stored[k]; !ok {
				added = append(added, EnvVarRow{Name: k, Value: v, Staged: "new"})
			}
		}
		for k := range d.Secrets {
			if _, ok := d.stored[k]; !ok {
				added = append(added, EnvVarRow{Name: k, Secret: true, Staged: "new"})
			}
		}
		sort.Slice(added, func(i, j int) bool { return added[i].Name < added[j].Name })
		card.Vars = append(card.Vars, added...)
		if !d.Empty() {
			sv.EnvSummary = sv.EnvCopy.summary(d, card.Title)
		}
	}
}

// handleEnvForm is the Environments section's one form. Admission, the
// same for every op and in this order: the session; a total body cap; the
// URL-encoded content type only (no multipart, so no file parts and no
// spill to disk); the form parse, its error refused; the field cap; CSRF;
// membership and the app (accountApp: a non-member's 404 is an unknown
// app's); the write budget, one for every op; and only then the page and
// the bundle reads. Then the whole request is classified (envClassify)
// before any op runs, and a post whose bundles did not all read is refused
// up front with nothing drawn back. Nothing here writes: Save goes to envFormSave
// (envsave.go), the one write, and Retry to envFormCheck, which only reads.
func (s *Server) handleEnvForm(w http.ResponseWriter, r *http.Request) {
	_, raw, sok := s.session(r)
	if !sok {
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, configPutMaxBytes)
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/x-www-form-urlencoded" {
		s.renderMessage(w, r, http.StatusUnsupportedMediaType, "Refused", "This form can only be sent from its page.")
		return
	}
	if err := r.ParseForm(); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			s.renderMessage(w, r, http.StatusRequestEntityTooLarge, "Refused", "This form is too large.")
			return
		}
		s.renderMessage(w, r, http.StatusBadRequest, "Refused", "This form could not be read.")
		return
	}
	fields := 0
	for _, vs := range r.PostForm {
		fields += len(vs)
	}
	if fields > envFormMaxFields {
		s.renderMessage(w, r, http.StatusRequestEntityTooLarge, "Refused", "This form is too large.")
		return
	}
	if !csrfFormOK(r, raw) {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	addr, _, _, _, _, ok := s.accountApp(w, r)
	if !ok {
		return
	}
	op, _ := parseEnvOp(r.PostForm.Get("op"))
	if !s.allowWrite(Principal{Kind: PrincipalUser, Address: addr}, time.Now()) {
		c := envCopyFor(s.consoleName())
		line := c.RateLimited
		if op.verb == "check" {
			line = c.CheckLimited
		}
		s.renderMessage(w, r, http.StatusTooManyRequests, "Refused", line)
		return
	}
	p, acct, ok := s.appPage(w, r, "settings")
	if !ok {
		return
	}
	setAppSettingsSection(&p, "environments")
	s.populateAppSettings(r, &p, acct, "environments")
	sv := p.Settings
	if sv != nil && sv.EnvCanEdit && envClassify(r.PostForm) {
		applyEnvDraft(sv, nil, &envFormRefusal{Code: envRefuseUnsealed})
		s.render(w, http.StatusBadRequest, "app_settings", p)
		return
	}
	if sv == nil || !sv.EnvCanEdit || sv.EnvsUnavailable {
		// Refused up front: nothing is written and nothing posted is drawn
		// back (no draft, no envelopes, no values, no fingerprints). The
		// section says it could not read the settings and offers a reload.
		if sv != nil {
			sv.Envs, sv.EnvDraft, sv.EnvSummary, sv.EnvError = nil, nil, "", ""
		}
		s.render(w, http.StatusConflict, "app_settings", p)
		return
	}
	d, ref := parseEnvForm(r.PostForm, sv.Envs)
	if ref == nil && op.verb == "save" {
		s.envFormSave(w, r, p, acct, addr, d)
		return
	}
	if ref == nil && op.verb == "check" {
		s.envFormCheck(w, r, p, acct)
		return
	}
	applyEnvDraft(sv, d, ref)
	status := http.StatusOK
	if ref != nil {
		status = http.StatusBadRequest
	}
	s.render(w, status, "app_settings", p)
}
