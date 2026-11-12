package console

// Approved copy for account subdomains (docs/superpowers/plans/
// 2026-11-11-account-subdomains-copy.json, the entries whose File is this
// file). Byte for byte the record's Text: change the record and this file
// together, never one alone. Each constant names its record ID.
//
// The refuse.create.* strings are the host-creating doors' answers (spec
// §4.2, choice B: the label under the apps domain is platform-owned); the
// other refuse.* strings are the assignment door's (apisubdomain.go), and
// console.app.sqid_url.label labels the sqid URL on the app and instance
// pages (canonical.go).

const (
	// refuse.shape
	subdomainRefuseShapeCopy = "%q cannot be a subdomain. use lowercase letters, digits and hyphens, up to 63 characters, and do not start or end with a hyphen"
	// refuse.sqid_shaped
	subdomainRefuseSqidShapedCopy = "%q could be another account's own label later. pick a name with 7 or more letters, or with i, l, o, a digit or a hyphen in it"
	// refuse.reserved
	subdomainRefuseReservedCopy = "%q is kept for the platform. pick another name"
	// refuse.held
	subdomainRefuseHeldCopy = "%q is taken. pick another name"
	// refuse.infrastructure
	subdomainRefuseInfrastructureCopy = "%q would conflict with an address this deployment uses. pick another name"
	// refuse.occupied
	subdomainRefuseOccupiedCopy = "other accounts already have hosts under %s:"
	// refuse.has_one
	subdomainRefuseHasOneCopy = "account %s already has the subdomain %s. remove it first to change it"
	// refuse.unreadable
	subdomainRefuseUnreadableCopy = "could not check which accounts hold names under %s. nothing changed. try again"
	// refuse.rolled_back
	subdomainRefuseRolledBackCopy = "something else appeared under %s while it was being set. the subdomain was not set:"
	// refuse.rollback_failed
	subdomainRefuseRollbackFailedCopy = "could not undo the change, so %s is still held by account %s. run `carlos accounts subdomain remove --account %s`"
	// refuse.remove_blocked
	subdomainRefuseRemoveBlockedCopy = "account %s still has hosts under %s. detach them first:"
	// refuse.retired_cooldown
	subdomainRefuseRetiredCooldownCopy = "%q was removed from another account less than an hour ago. it becomes available to another account at %s"
	// refuse.not_operator
	subdomainRefuseNotOperatorCopy = "only a platform operator can change subdomains"
	// refuse.host_claims
	subdomainRefuseHostClaimsCopy = "subdomains cannot be changed while host claims are on"
	// refuse.create.unassigned
	subdomainCreateUnassignedCopy = "nothing can be added under %s until an account has that subdomain. ask a platform operator to assign it to this account"
	// refuse.create.other_account
	subdomainCreateOtherAccountCopy = "%s belongs to another account"
	// refuse.create.unassignable
	subdomainCreateUnassignableCopy = "nothing can be added under %s. use an address under the account's own label, or a custom domain"
	// refuse.create.unreadable
	subdomainCreateUnreadableCopy = "could not check which account holds %s. try again"
	// console.app.sqid_url.label
	appSqidURLLabelCopy = "Permanent address"
)
