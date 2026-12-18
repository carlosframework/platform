package console

import (
	"strconv"
	"strings"
)

// envPageCopy is every string the app settings page's editable Environments
// section shows (console secrets, Task 7), and the save outcome Task 8
// renders. A draft from the approved mockup until the copy pass: one struct,
// so that pass edits one place, and TestEnvCopyNoDashes keeps the house
// rule. {console} is the console's name (fillConsoleName); {name}, {env},
// {hosts}, {fleet}, {n} and {changes} are filled where the line is drawn.
type envPageCopy struct {
	Intro       string
	AllTitle    string
	UsedBy      string // {hosts}
	UsedByNone  string
	Sealed      string
	Edit        string
	Close       string
	Remove      string
	Undo        string
	NewValueFor string // {name}, a label read aloud, not shown
	NewValue    string // the Replace placeholder
	NameLabel   string
	ValueLabel  string
	NamePlace   string
	ValuePlace  string
	Secret      string
	Add         string
	Stage       string // the hidden default button's name (Enter stages)
	SealingNote string
	NeedsScript string
	KeylessFlt  string // {fleet}
	NoKey       string
	RegionKeys  string // the app's secrets are also sealed for a region's own key
	SealOff     string // the key could not be read just now
	StoreUnread string // a named environment's store nothing reads
	StoreNamed  string // the same, with its {bucket}
	StoreLink   string

	// Staged rows' chips.
	New       string
	NewSecret string
	Changed   string
	Removed   string

	// The save bar.
	Save          string
	Discard       string
	Unsaved       string // the bar's line before anything is staged
	SummaryOne    string // {change} {env}
	SummaryMany   string // {n} {env} {changes}
	ChangeNew     string // {name}
	ChangeNewSec  string // {name}
	ChangeValue   string // {name}
	ChangeSecret  string // {name}
	ChangeRemoved string // {name}

	// Refusals while staging.
	OneBundle    string // {env}
	Unsealed     string
	AddNoName    string
	AddNameTaken string // {name} {env}
	AddEmptySec  string
	CouldNotRead string

	// The browser sealing script's refusals (data-msg-* on the form).
	MsgChars   string
	MsgEmpty   string
	MsgSeal    string
	MsgChanged string

	// One line per configRefusalCode, for a person (Task 8 renders them).
	RefEnvName         string
	RefEnvDefault      string
	RefVarName         string // {name}
	RefVarValue        string // {name}
	RefEnvEnvelope     string // {name}
	RefSecretEnvelope  string // {name}
	RefSecretPlaintext string // {name}
	RefVarKind         string // {name}
	RefKeylessFleet    string // {fleet}
	RefSealedWrongKey  string // {name}
	RefSealedUnchecked string // {name}
	RefSealedOld       string // {name}
	RefSealedFormat    string // {name}
	RefNotFound        string
	RefConflict        string
	RefNothingToRemove string // {name}
	RefStore           string
	RefSealKey         string

	// After you save (Task 8).
	OutcomeHead      string
	SavedOne         string // {env}
	SavedMany        string // {n} {env}
	OutcomeSelf      string
	OutcomeSelfHelp  string
	OutcomeYou       string
	OutcomeYouHelp   string
	OutcomeAsleep    string
	OutcomeAsleepHlp string
	OutcomeCantSee   string
	OutcomeCantHelp  string
	OutcomePartial   string
	OutcomeSeeRun    string
	// The Restart it yourself rows' How sentences. A sidecar's links to
	// Running between OutcomeYouSidecar and OutcomeSidecarAfter.
	OutcomeYouAddr      string // {host}
	OutcomeYouSidecar   string // {host}
	OutcomeCheckRun     string
	OutcomeSidecarAfter string
	OutcomeNotRunning   string
	OutcomeNotRunHlp    string
	OutcomeBlocked      string
	OutcomeBlockedHlp   string
	OutcomeUnresolved   string
	OutcomeUnresHlp     string
	OutcomeUndeliv      string
	OutcomeUndelivHlp   string // {app}
	OutcomeNone         string
	OutcomeUnknown      string
	OutcomeRetry        string
	OutcomeCheckBad     string
	RateLimited         string
	NothingToSave       string
	CheckLimited        string
	KeyChanged          string
	TryAgain            string
}

// copyWriteSealedFormatForm is the settings form's line for
// configRefusalSealedFormat. {name} is the var.
//
// write.sealedformat.form (approved by Paul, review eqi3vvcitroy2gbx5rotjn7nee)
const copyWriteSealedFormatForm = "{name} was sealed in a format this app's servers don't accept yet. Reload the page and enter it again."

// envCopyDraft is the section's copy before {console} is filled.
var envCopyDraft = envPageCopy{
	Intro:       "Settings your app reads when it starts. Anything a named environment doesn't set comes from All environments.",
	AllTitle:    "All environments",
	UsedBy:      "Used by {hosts}",
	UsedByNone:  "No host is listed for this environment.",
	Sealed:      "Sealed",
	Edit:        "Edit",
	Close:       "Close",
	Remove:      "Remove",
	Undo:        "Undo",
	NewValueFor: "New value for {name}",
	NewValue:    "New value",
	NameLabel:   "Name",
	ValueLabel:  "Value",
	NamePlace:   "NAME",
	ValuePlace:  "Value",
	Secret:      "Secret",
	Add:         "Add",
	Stage:       "Change",
	SealingNote: "Secrets are sealed in your browser. You can replace them, but you cannot read them back.",
	NeedsScript: "You need JavaScript to set a secret here. You can set one with carlos from your terminal instead.",
	KeylessFlt:  "{fleet} has not set up a secrets key yet, so you cannot set secrets for this app. Regular settings still work.",
	NoKey:       "{console} has not set up a secrets key, so you cannot set secrets here. Regular settings still work.",
	StoreUnread: "This environment has its own object store, but no instance reads it. The bucket still exists and still costs money. Nothing removes a store on its own, so it stays until you destroy it.",
	StoreNamed:  "This environment has its own object store, {bucket}, but no instance reads it. The bucket still exists and still costs money. Nothing removes a store on its own, so it stays until you destroy it.",
	StoreLink:   "See it under Storage",
	// Not yet through copy review (region secrets key spec §9).
	RegionKeys: "This app runs in a region with its own secrets key, so set its secrets with carlos from your terminal. Regular settings still work.",
	SealOff:    "{console} couldn't read this app's secrets key just now, so secrets can't be set. Try again in a moment.",

	New:       "New",
	NewSecret: "New secret",
	Changed:   "Changed",
	Removed:   "Removed",

	Save:          "Save",
	Discard:       "Discard",
	Unsaved:       "You have changes that aren't saved yet.",
	SummaryOne:    "1 change: {change} in {env}.",
	SummaryMany:   "{n} changes in {env}: {changes}.",
	ChangeNew:     "new setting {name}",
	ChangeNewSec:  "new secret {name}",
	ChangeValue:   "{name} changed",
	ChangeSecret:  "new value for secret {name}",
	ChangeRemoved: "{name} removed",

	OneBundle:    "You can change one environment at a time. Save or discard your changes to {env} first.",
	Unsealed:     "A secret reached {console} without being sealed in your browser, so it was thrown away. If it was a real credential, treat it as exposed and replace it.",
	AddNoName:    "Give the setting a name.",
	AddNameTaken: "{name} is already set in {env}. Use Edit to change it.",
	AddEmptySec:  "A secret can't be empty.",
	CouldNotRead: "Couldn't read this app's settings just now. Try again in a moment.",

	MsgChars:   "A value can't contain a backslash, a quote, a line break or a NUL character.",
	MsgEmpty:   "A secret can't be empty.",
	MsgSeal:    "The browser couldn't seal this value, so it was not sent.",
	MsgChanged: "The form changed while sealing, so nothing was sent. Check the form and save again.",

	RefEnvName:         "That environment name isn't valid.",
	RefEnvDefault:      "That environment name isn't valid.",
	RefVarName:         "{name} isn't a valid name. Use letters, digits and underscores, and start with a letter or underscore.",
	RefVarValue:        "The value of {name} can't contain a backslash, a quote, a line break or a NUL character.",
	RefEnvEnvelope:     "{name} is a regular setting but arrived sealed. Reload the page and try again.",
	RefSecretEnvelope:  "The sealed value for {name} couldn't be read. Enter it again.",
	RefSecretPlaintext: "{name} reached {console} without being sealed, so it was thrown away. If it was a real credential, treat it as exposed and replace it.",
	RefVarKind:         "{name} isn't a setting or a secret. Reload the page and try again.",
	RefKeylessFleet:    "{fleet} has no secrets key yet, so secrets can't be set for this app.",
	RefSealedWrongKey:  "{name} was sealed to a key this app's servers don't have. Reload the page and enter it again.",
	RefSealedUnchecked: "{console} couldn't check which key sealed {name}. Reload the page and enter it again.",
	RefSealedOld:       "{name} was sealed in an older format this app's servers don't accept. Reload the page and enter it again.",
	RefSealedFormat:    copyWriteSealedFormatForm,
	RefNotFound:        "This app or environment isn't here any more.",
	RefConflict:        "Someone else saved these settings first. Your other changes are still here. Enter your secrets again.",
	RefNothingToRemove: "{name} is already gone.",
	RefStore:           "Couldn't save just now. Nothing changed. Try again.",
	RefSealKey:         "Couldn't read this app's secrets key just now. Nothing changed. Try again.",

	OutcomeHead:      "After you save",
	SavedOne:         "Saved 1 change to {env}.",
	SavedMany:        "Saved {n} changes to {env}.",
	OutcomeSelf:      "Updates itself",
	OutcomeSelfHelp:  "{console} expects it to restart with the new settings by itself, or on its next wake.",
	OutcomeYou:       "Restart it yourself",
	OutcomeYouHelp:   "the settings go to it, but {console} cannot restart this one for you.",
	OutcomeAsleep:    "Asleep",
	OutcomeAsleepHlp: "it picks up the change when it next wakes.",
	OutcomeCantSee:   "Can't see from here",
	OutcomeCantHelp:  "{console} can't check this copy from here. See Running to check it.",
	OutcomePartial:   "Copies on other boxes may not all be listed here.",
	OutcomeSeeRun:    "See what's running",

	OutcomeYouAddr:      "{host}: your app runs this one itself. Restart it the way you started it.",
	OutcomeYouSidecar:   "{host}: a background worker.",
	OutcomeCheckRun:     "Check Running",
	OutcomeSidecarAfter: "and restart the app if it hasn't picked this up.",
	OutcomeNotRunning:   "Not running",
	OutcomeNotRunHlp:    "it picks up the change when it starts.",
	OutcomeBlocked:      "Blocked",
	OutcomeBlockedHlp:   "its server will not apply the settings in its current setup.",
	OutcomeUnresolved:   "Couldn't check",
	OutcomeUnresHlp:     "{console} couldn't read the settings it would get, so it can't say whether it picks this up.",
	OutcomeUndeliv:      "Doesn't get these settings",
	OutcomeUndelivHlp:   "it will not get these settings. If your app reads a settings file, turn on file delivery with carlos env exec-delivery --app {app} file.",
	OutcomeNone:         "Nothing on this box uses these settings.",
	OutcomeUnknown:      "Saved, but {console} couldn't check what uses these settings just now.",
	OutcomeRetry:        "Retry",
	OutcomeCheckBad:     "Couldn't check the save again. Reload the page.",
	RateLimited:         "Too many changes at once. Nothing was saved. Try again in a minute.",
	NothingToSave:       "There's nothing to save.",
	CheckLimited:        "Too many checks at once. Try again in a minute.",
	KeyChanged:          "This app's secrets key changed after you entered your secrets, so they were not saved. Enter your secrets again.",
	TryAgain:            "Try again",
}

// envCopyFor is the section's copy for a console called consoleName.
func envCopyFor(consoleName string) envPageCopy {
	c := envCopyDraft
	fillConsoleName(&c, consoleName)
	return c
}

// envFill fills one line's placeholders, given as name, value pairs.
func envFill(line string, kv ...string) string {
	pairs := make([]string, 0, len(kv))
	for i := 0; i+1 < len(kv); i += 2 {
		pairs = append(pairs, "{"+kv[i]+"}", kv[i+1])
	}
	return strings.NewReplacer(pairs...).Replace(line)
}

// UsedByLine is the card's subtitle: the hosts that read the bundle, or
// the line for a bundle nothing reads.
func (c envPageCopy) UsedByLine(hosts []string) string {
	if len(hosts) == 0 {
		return c.UsedByNone
	}
	return envFill(c.UsedBy, "hosts", strings.Join(hosts, ", "))
}

// NewValueLabel is the hidden label of a variable's Replace field.
func (c envPageCopy) NewValueLabel(name string) string {
	return envFill(c.NewValueFor, "name", name)
}

// StoreUnreadLine is the line under a card whose store nothing reads.
func (c envPageCopy) StoreUnreadLine(bucket string) string {
	if bucket == "" {
		return c.StoreUnread
	}
	return envFill(c.StoreNamed, "bucket", bucket)
}

// KeylessLine is the keyless-fleet explanation for fleet.
func (c envPageCopy) KeylessLine(fleet string) string {
	return envFill(c.KeylessFlt, "fleet", fleet)
}

// summary is the save bar's line for d, in title's words.
func (c envPageCopy) summary(d *envDraft, title string) string {
	var changes []string
	for _, ch := range d.changes() {
		var line string
		switch ch.kind {
		case envChangeNew:
			line = c.ChangeNew
		case envChangeNewSecret:
			line = c.ChangeNewSec
		case envChangeValue:
			line = c.ChangeValue
		case envChangeSecret:
			line = c.ChangeSecret
		case envChangeRemoved:
			line = c.ChangeRemoved
		}
		changes = append(changes, envFill(line, "name", ch.name))
	}
	if len(changes) == 1 {
		return envFill(c.SummaryOne, "change", changes[0], "env", title)
	}
	return envFill(c.SummaryMany, "n", strconv.Itoa(len(changes)), "env", title, "changes", strings.Join(changes, ", "))
}

// staging is a staging refusal's line.
func (c envPageCopy) staging(ref *envFormRefusal) string {
	line := map[string]string{
		envRefuseUnsealed:  c.Unsealed,
		envRefuseOneBundle: c.OneBundle,
		envRefuseNoName:    c.AddNoName,
		envRefuseVarName:   c.RefVarName,
		envRefuseTaken:     c.AddNameTaken,
		envRefuseEmptySec:  c.AddEmptySec,
		envRefuseVarValue:  c.RefVarValue,
		envRefuseKeyChange: c.KeyChanged,
	}[ref.Code]
	return envFill(line, "name", ref.Var, "env", ref.Env)
}

// refusal is configRefusalCode's line for a person (Task 8's save), with
// the var and fleet filled.
func (c envPageCopy) refusal(ref *configRefusal, fleet string) string {
	line := map[configRefusalCode]string{
		configRefusalEnvName:         c.RefEnvName,
		configRefusalEnvDefault:      c.RefEnvDefault,
		configRefusalVarName:         c.RefVarName,
		configRefusalVarValue:        c.RefVarValue,
		configRefusalEnvEnvelope:     c.RefEnvEnvelope,
		configRefusalSecretEnvelope:  c.RefSecretEnvelope,
		configRefusalSecretPlaintext: c.RefSecretPlaintext,
		configRefusalVarKind:         c.RefVarKind,
		configRefusalKeylessFleet:    c.RefKeylessFleet,
		configRefusalSealedWrongKey:  c.RefSealedWrongKey,
		configRefusalSealedUnchecked: c.RefSealedUnchecked,
		configRefusalSealedOld:       c.RefSealedOld,
		configRefusalSealedFormat:    c.RefSealedFormat,
		configRefusalNotFound:        c.RefNotFound,
		configRefusalConflict:        c.RefConflict,
		configRefusalNothingToRemove: c.RefNothingToRemove,
		configRefusalStore:           c.RefStore,
		configRefusalSealKey:         c.RefSealKey,
	}[ref.Code]
	if line == "" {
		line = c.RefStore
	}
	return envFill(line, "name", ref.Var, "fleet", fleet)
}

// SavedLine is the outcome's banner: how many changes landed where.
func (c envPageCopy) SavedLine(o *envOutcome) string {
	if o.Count == 1 {
		return envFill(c.SavedOne, "env", o.Title)
	}
	return envFill(c.SavedMany, "n", strconv.Itoa(o.Count), "env", o.Title)
}

// UndelivLine explains Doesn't get these for app.
func (c envPageCopy) UndelivLine(app string) string {
	return envFill(c.OutcomeUndelivHlp, "app", app)
}
