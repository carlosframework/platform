package console

// submissionCopy is every person-facing string of the mail submission
// switch's door (platform mail submission plan, Task 6): its refusals, its
// answers and the build refusal the serve doors give while it is on. One
// place, so the copy review reads them together. The draft IDs are
// PMS-C1.. in docs/superpowers/plans/platform-mail-submission-copy.json;
// TestApprovedPlatformMailSubmissionCopy pins each one here.
var submissionCopy = struct {
	NotDeclared, NotEnabled, PrefixNotSMTP, NoEventIngest, DomainNoConfigSet string
	FromNotSendable, ConfigSetUnbuildable                                    string
	RouteUnreported, RouteUndeclared, RoutesUnreadable                       string
	RoutePinUndeclared, EnvironmentNoFrom, EnvironmentFromFailed             string
	DeclaredFromUndelivered, RotateSwitched                                  string
	ChannelUndeclared, ChannelUnreadable                                     string
	TenantUnassociated, TenantUnconfirmed                                    string
	BoxUnarmed, BoxesUnreadable                                              string
	BuildUndeclared, BuildUnreadable, EnvironmentUnreadable, NotSerialised   string
	SwitchFailed, RestartNotRequested, RestartWriteFailed                    string
	NotConfigured, SayOnOrOff, ReshipMailDiffers, RootfsCannotDeclare        string
}{
	NotDeclared:       "No email is declared for this app. Declare and enable it first.",
	NotEnabled:        "Email is not enabled for this app. Run carlos email enable --app %s first.",
	PrefixNotSMTP:     "This app's mail variables use the prefix %s, which does not end in _SMTP, so the submit transport can't find its From address. Run carlos email undeclare, then enable email again with a prefix ending in _SMTP.",
	NoEventIngest:     "This deployment has no SES event destination, so mail sent through the platform's mailer couldn't be counted or capped. Submission needs event ingest.",
	DomainNoConfigSet: "Sending domain %s has no configuration set in %s, so its mail couldn't be counted or capped. Submission needs one.",

	FromNotSendable:      "This app sends as %s, and the platform's mailer would refuse it: %s must be granted to the app, list the app and be verified in %s. Run carlos email enable for the app again.",
	ConfigSetUnbuildable: "Can't name the configuration set of %s from its identity, so its tenant can't be checked. Run carlos email domains add for it again.",

	RouteUnreported:  "Can't confirm instance %s: no server has reported it recently. Wait for it to report, or check it is running.",
	RouteUndeclared:  "Instance %s runs build %s, which doesn't declare --mail submit. Ship a binary build with --mail submit (a rootfs release can't declare it yet) and promote it first.",
	RoutesUnreadable: "Can't read this app's instances, so submission stays off. Try again.",

	RoutePinUndeclared:      "Instance %s is pinned to build %s, which doesn't declare --mail submit. Pin a build that does, or unpin it, first.",
	EnvironmentNoFrom:       "Email submission is on for %s, and environment %s has no From address for it yet, so an instance there couldn't send. Run carlos email enable --app %s to deliver it.",
	RotateSwitched:          "Email submission is on for %s, so it has no SMTP credential to rotate. Switch submission off first: carlos email submission off --app %s.",
	DeclaredFromUndelivered: "Declared, but email submission is on for %s and the new From couldn't reach every environment yet. Run carlos email enable --app %s to deliver it.",
	EnvironmentFromFailed:   "Environment %s was written, but email submission is on for %s and its From address couldn't be delivered, so no instance can use it yet. Run carlos email enable --app %s to deliver it.",

	ChannelUndeclared: "Channel %s points at build %s, which doesn't declare --mail submit. Ship a binary build with --mail submit (a rootfs release can't declare it yet) and promote it first.",
	ChannelUnreadable: "Can't confirm channel %s: its pointer or build couldn't be read. Try again.",

	TenantUnassociated: "This app's sender sends as tenant %s, and %s isn't associated with it. Associate it first.",
	TenantUnconfirmed:  "Can't confirm this app's SES tenant associations (the console's role needs ses:ListTenantResources), so submission stays off. Try again.",

	BoxUnarmed:      "Server %s hosts this app and its mailer isn't armed. Ask the platform operator to arm it, then switch on.",
	BoxesUnreadable: "Can't read the servers' reports, so submission stays off. Try again.",

	BuildUndeclared:       "This build doesn't declare --mail submit, and email submission is on for %s. Switch submission off first (carlos email submission off --app %s), or ship with --mail submit.",
	BuildUnreadable:       "Couldn't confirm this build declares --mail submit, so nothing changed. Try again.",
	EnvironmentUnreadable: "Couldn't confirm this environment can send email while submission is on, so nothing changed. Try again.",
	NotSerialised:         "This change isn't serialised with the email submission switch, so nothing changed. Try again.",

	SwitchFailed:        "Couldn't change email submission, so it stays as it was; a switch-off may have delivered some SMTP credentials already. Run the same command again to finish.",
	RestartNotRequested: "Submission changed, but the restart couldn't be requested (%s). Run carlos restart --app %s.",
	RestartWriteFailed:  "the restart request couldn't be stored",

	NotConfigured:       "Email is not configured on this console.",
	SayOnOrOff:          `Say "on": true or "on": false.`,
	ReshipMailDiffers:   "version %s was already shipped with a different mail declaration — versions are immutable; ship under a new version",
	RootfsCannotDeclare: "a rootfs release cannot declare --mail yet",
}
