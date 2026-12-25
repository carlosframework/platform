// Package mailwire is the small, pure part of the tenant-email record that
// the agent and the box-local mailer read (platform mail submission design,
// docs/superpowers/specs/2026-11-12-platform-mail-submission-design.md).
//
// It holds wire types and string rules only: no AWS, no store writes, and no
// import of internal/mail. internal/mail carries the IAM and SES walks, and
// keeping it out of the root binary is what keeps those walks out of census
// scope; the mailer-side packages import this package instead, and
// internal/mail defines its constants from these so there is one definition.
package mailwire

import (
	"regexp"
	"slices"
	"time"
)

// The pause kinds (decision 8, kept from internal/mail's Provisioned.PauseKind).
// A manual (operator) pause carries the empty kind.
const (
	// PauseKindCap is the per-day send cap. It lifts on the UTC day roll.
	PauseKindCap = "cap"
	// PauseKindRate is a bounce or complaint threshold breach. It never
	// lifts on its own: SES's account-review thresholds are not a daily
	// allowance.
	PauseKindRate = "rate"
	// PauseKindPlan is the account-wide pause at twice the plan's daily
	// email limit (plans 4b). Like a cap pause it lifts on the UTC day roll
	// (gap G1: the plan keeps today's behaviour rather than spec decision
	// 8's wording, which would have been a billing change).
	PauseKindPlan = "plan"
	// PauseKindPlanHour is the account-wide pause once the account's sends
	// in one UTC hour reach the plan's hourly email limit (#1076). It lifts
	// on the UTC hour roll (LiftsAtHourRoll). A reader that predates it
	// treats it as a pause that does not lift on its own, which only ever
	// holds mail back longer.
	PauseKindPlanHour = "plan-hour"
	// PauseKindPerInstance is the pause an app sender carries once its app
	// has moved to per-instance senders. It never lifts on its own.
	PauseKindPerInstance = "per-instance"
	// PauseKindSuspended is an operator's hold: the account is suspended or
	// the app was taken down. Only restoring it lifts the pause. A reader that
	// predates it holds the sender all the same.
	PauseKindSuspended = "suspended"
)

// Pause is a sender's pause, on the sender record itself (decision 8), so it
// means the same whether or not the sender still has an IAM user. Kind is
// one of the PauseKind constants, or "" for a manual pause.
type Pause struct {
	Kind string    `json:"kind,omitempty"`
	At   time.Time `json:"at"`
}

// LiftsAtDayRoll reports whether the pause clears itself once the UTC day it
// was taken on has passed: a cap pause and a plan pause do, and nothing else
// does (gap G1). A nil pause lifts nothing.
func (p *Pause) LiftsAtDayRoll() bool {
	if p == nil {
		return false
	}
	return p.Kind == PauseKindCap || p.Kind == PauseKindPlan
}

// LiftsAtHourRoll reports whether the pause clears itself once the UTC hour
// it was taken in has passed: the plan's hourly pause, and nothing else.
func (p *Pause) LiftsAtHourRoll() bool {
	return p != nil && p.Kind == PauseKindPlanHour
}

// Submission is the per-app switch to the submit transport (decision 10).
// It lives on the app sender record. Nothing writes it until the switch's
// door exists; it is defined here so the agent can read it.
type Submission struct {
	On              bool       `json:"on"`
	At              time.Time  `json:"at"`
	By              string     `json:"by,omitempty"`
	AppUserReapedAt *time.Time `json:"app_user_reaped_at,omitempty"`
}

// DeclaredView is the part of the sender's declared block the mailer reads.
type DeclaredView struct {
	From string `json:"from"`
}

// GrantView is the part of the sender's grant block the mailer reads.
type GrantView struct {
	Domains  []string `json:"domains"`
	DailyCap int      `json:"daily_cap"`
	// Addresses is an instance sender's exact address grants, canonical
	// (CanonicalAddress). Additive; empty on every app sender.
	Addresses []string `json:"addresses,omitempty"`
}

// ProvisionedView is the part of the sender's provisioned block that still
// carries a pause on a record written before Pause existed.
type ProvisionedView struct {
	Active    bool      `json:"active"`
	PauseKind string    `json:"pause_kind,omitempty"`
	At        time.Time `json:"at"`
}

// SenderView is apps/<acct>/<app>/email/senders/<id>.json as the agent and
// the mailer read it: only the fields they act on, under internal/mail's
// JSON names. Every other field of the record is ignored on decode.
type SenderView struct {
	ID          string           `json:"id"`
	Declared    *DeclaredView    `json:"declared,omitempty"`
	Grant       *GrantView       `json:"grant,omitempty"`
	Provisioned *ProvisionedView `json:"provisioned,omitempty"`
	Pause       *Pause           `json:"pause,omitempty"`
	Submission  *Submission      `json:"submission,omitempty"`
	TenantARN   string           `json:"tenant_arn,omitempty"`
	PerInstance bool             `json:"per_instance,omitempty"`
	// The instance-sender fields (instance senders design §6, "Wire
	// projection"). Additive: absent on every record written before them,
	// where an absent scope reads as the app sender.
	Scope    string     `json:"scope,omitempty"`
	Host     string     `json:"host,omitempty"`
	Removing *time.Time `json:"removing,omitempty"`
	// InstancesPause is the app sender's hold over every instance sender of
	// a per-instance app (decision 16 (a)): the account plan pause, written
	// once rather than per instance.
	InstancesPause *Pause `json:"instances_pause,omitempty"`
}

// EffectivePause is the sender's pause: the record's Pause when it has one,
// else the legacy reading of a record written before Pause existed (a
// Provisioned block that is not active), else nil.
func (v *SenderView) EffectivePause() *Pause {
	if v == nil {
		return nil
	}
	if v.Pause != nil {
		return v.Pause
	}
	if v.Provisioned != nil && !v.Provisioned.Active {
		return &Pause{Kind: v.Provisioned.PauseKind, At: v.Provisioned.At}
	}
	return nil
}

// SenderAppID is the app sender's id, internal/mail's SenderAppID (a test
// pins them equal). Every instance of a switched app sends as it (design
// decision 5), and its record carries the app's submission switch.
const SenderAppID = "app"

// SenderKey is the bucket key of one sender. It is the same string as
// internal/mail's SenderKey, which a test pins.
func SenderKey(acct, app, id string) string {
	return "apps/" + acct + "/" + app + "/email/senders/" + id + ".json"
}

// DomainKey is the bucket key of one sending domain. It is the same string
// as internal/mail's DomainKey, which a test pins.
func DomainKey(acct, domain string) string {
	return "accounts/" + acct + "/email/domains/" + domain + ".json"
}

// DefaultDailyCap is a sender's daily cap when its grant names none (a
// zero DailyCap): the console's TierCap("") and the mailer's cap read this
// one constant, so the two cannot disagree.
const DefaultDailyCap = 50

// TenantName is the SES tenant of an account, the same string as
// internal/mail's TenantName, which a test pins.
func TenantName(acct string) string { return "carlos-" + acct }

// DomainRegionView is the part of one region's identity state the mailer
// reads.
type DomainRegionView struct {
	IdentityARN string `json:"identity_arn"`
	ConfigSet   string `json:"config_set"`
	Status      string `json:"status"`
}

// DomainView is accounts/<acct>/email/domains/<domain>.json as the mailer
// reads it: the domain, the apps that may send from it, and each region's
// identity state, under internal/mail's JSON names. Every other field is
// ignored on decode.
type DomainView struct {
	Domain  string                       `json:"domain"`
	Apps    []string                     `json:"apps"`
	Regions map[string]*DomainRegionView `json:"regions"`
}

// DomainStatusVerified is a region's identity status once SES has verified
// it: the only status the mailer sends from.
const DomainStatusVerified = "verified"

// MailerSocket is the box-local mailer's socket (carlos-mailer.socket). The
// agent dials it to forward a stamped message, and to report whether the
// box's mailer is armed. Its directory is root's and hidden from every
// instance template.
const MailerSocket = "/run/carlos-mailer/mailer.sock"

// The SES EmailTags the mailer puts on every send (decision 6). The console
// believes them only from the mailer's own principal (IsMailerCaller).
const (
	TagAccount = "account"
	TagApp     = "app"
	TagSender  = "sender"
)

// The mailer's IAM user: one per region, carlos-mailer-<region>, under its
// own path. The path is outside the console's /carlos-mail/ (internal/mail's
// UserPath), so no console sweep or reap can ever reach it.
const (
	MailerUserPath   = "/carlos-mailer/"
	MailerUserPrefix = "carlos-mailer-"
)

// MailerUserName is the mailer's IAM user name in one region.
func MailerUserName(region string) string { return MailerUserPrefix + region }

var (
	mailerBareRe = regexp.MustCompile(`^carlos-mailer-[a-z0-9-]{1,48}$`)
	mailerARNRe  = regexp.MustCompile(`^arn:aws:iam::[0-9]{12}:user/carlos-mailer/(carlos-mailer-[a-z0-9-]{1,48})$`)
)

// IsMailerCaller reports whether an SES event's caller identity
// (mail.tags["ses:caller-identity"]) names the mailer: a bare name
// carlos-mailer-<region>, or an IAM USER ARN of that name under the
// mailer's path /carlos-mailer/. This is the one test decision 6's guard
// asks before a tag is believed.
//
// THE TRUST BOUNDARY IS A NAME, NOT A PRINCIPAL. SES reports the bare name
// (§9.0), and the bare name of an IAM user under ANY path, or of an assumed
// ROLE, looks exactly the same. So a bare match believes any principal in
// the SES account named carlos-mailer-*, user or role, whatever its path.
// Only the ARN forms are pinned: an assumed-role ARN, a user ARN under
// another path, and every carlos-mail-… app user name are false. What keeps
// the boundary is that nothing else in the SES account may take that name
// prefix, which only the account's IAM operators can do; the mailer runbook
// states the rule (plan Task 8).
func IsMailerCaller(caller string) bool {
	return mailerBareRe.MatchString(caller) || mailerARNRe.MatchString(caller)
}

// FromVerdict is CheckFromDomain's answer.
type FromVerdict int

// The From-domain verdicts, in the order CheckFromDomain tries them.
const (
	FromSendable       FromVerdict = iota // the mailer sends from it
	FromNotGranted                        // not one of the sender's granted domains
	FromNoDomainRecord                    // no record, or one whose body names another domain
	FromAppNotListed                      // the record does not list the app
	FromNotVerified                       // not verified, with an identity, in the mail region
	FromNoConfigSet                       // verified, but no configuration set in the mail region
)

// CheckFromDomain is the one rule for whether the box-local mailer sends
// from domain for app: granted to the sender exactly, its record (dv, read
// by DomainKey; nil when absent) names the domain and lists the app, and it
// is verified with an identity and a configuration set in region. The mailer
// applies it to every message, and the console's switch door to the app's
// declared From before it switches (review P3: one rule, not two).
func CheckFromDomain(granted []string, domain, app, region string, dv *DomainView) FromVerdict {
	if !slices.Contains(granted, domain) {
		return FromNotGranted
	}
	if dv == nil || dv.Domain != domain {
		return FromNoDomainRecord
	}
	if !slices.Contains(dv.Apps, app) {
		return FromAppNotListed
	}
	r := dv.Regions[region]
	if r == nil || r.Status != DomainStatusVerified || r.IdentityARN == "" {
		return FromNotVerified
	}
	if r.ConfigSet == "" {
		return FromNoConfigSet
	}
	return FromSendable
}
