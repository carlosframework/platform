package main

import (
	"os"
	"strings"
	"testing"
)

// Approved by delegation (Luna), 2026-11-22:
// docs/superpowers/specs/LUNA-COPY-RESULT-TRANSFERS-1.md, with the
// controller's rulings on its flags (StepRegistered "Arrived here" with no
// extra string; "Usually 5 days"; "Bought here" beside "DNS hosted
// elsewhere"). Domain transfers in: the transfer form and its refusals, the
// transfer card, Move to Carloku, a moved-in domain, the owner's email, the
// operator's alerts and resolve door, the expiry alert, and carlos domains
// transfer. Go literals are compared byte for byte (approved_copy_test.go's
// goLiteralMatches); a string the code builds from pieces is pinned piece
// by piece (key/1, key/2).
func TestApprovedDomainTransfersCopy(t *testing.T) {
	rows := []struct{ key, path, want string }{
		{"browser.transferForm.Title", "internal/console/domaintransfer_copy.go", "Move {domain} to Carloku"},
		{"browser.transferForm.Lede", "internal/console/domaintransfer_copy.go", "Your DNS and email don’t change. Only the registration moves."},
		{"browser.transferForm.Summary", "internal/console/domaintransfer_copy.go", "The move"},
		{"browser.transferForm.TilePrice", "internal/console/domaintransfer_copy.go", "Price"},
		{"browser.transferForm.PriceDetail", "internal/console/domaintransfer_copy.go", "adds one year to its expiry"},
		{"browser.transferForm.TileTakes", "internal/console/domaintransfer_copy.go", "Time"},
		{"browser.transferForm.TakesValue", "internal/console/domaintransfer_copy.go", "Usually 5 days"},
		{"browser.transferForm.TakesDetail", "internal/console/domaintransfer_copy.go", "Approve it sooner at the current registrar. If the registrar does not answer, it stays open."},
		{"browser.transferForm.Nameservers", "internal/console/domaintransfer_copy.go", "Its current nameservers are:"},
		{"browser.transferForm.And", "internal/console/domaintransfer_copy.go", " and "},
		{"browser.transferForm.BeforeTitle", "internal/console/domaintransfer_copy.go", "Before you start"},
		{"browser.transferForm.BeforeNote", "internal/console/domaintransfer_copy.go", "At the registrar where {domain} is now:"},
		{"browser.transferForm.Unlock", "internal/console/domaintransfer_copy.go", "Unlock the domain."},
		{"browser.transferForm.GetCode", "internal/console/domaintransfer_copy.go", "Get its transfer code. It may be called an auth code."},
		{"browser.transferForm.AuthCode", "internal/console/domaintransfer_copy.go", "Transfer code"},
		{"browser.transferForm.RegisteredNote", "internal/console/domaintransfer_copy.go", "The domain will be registered to you."},
		{"browser.transferForm.Back", "internal/console/domaintransfer_copy.go", "Back"},
		{"browser.transferForm.CheckAgain", "internal/console/domaintransfer_copy.go", "Check again"},
		{"browser.transferForm.MoneyBack", "internal/console/domaintransfer_copy.go", "If the move doesn’t go through, a hold is released or your payment is refunded in full."},
		{"browser.transferRefusal.authCode", "internal/console/domaintransfer_copy.go", "Enter the transfer code from the domain’s current registrar."},
		{"browser.transferRefusal.notOffered", "internal/console/domaintransfer_copy.go", "Transfers for this ending aren’t available yet."},
		{"browser.transferRefusal.dnssec", "internal/console/domaintransfer_copy.go", "This domain uses DNSSEC, which can’t be moved here yet. Turn DNSSEC off at its DNS host and wait a day before moving it."},
		{"browser.transferRefusal.dnsUnread", "internal/console/domaintransfer_copy.go", "We couldn’t check this domain’s DNS just now. Try again in a minute."},
		{"browser.transferRefusal.nameservers", "internal/console/domaintransfer_copy.go", "We couldn’t read this domain’s nameservers. Check that it’s registered and that its DNS works, then check again."},
		{"browser.transferRefusal.locked", "internal/console/domaintransfer_copy.go", "This domain is locked at its current registrar. Unlock it there, then check again."},
		{"browser.transferRefusal.recent", "internal/console/domaintransfer_copy.go", "This domain was registered or moved in the last 60 days, so it can’t move yet. Try again once 60 days have passed."},
		{"browser.transferRefusal.expired", "internal/console/domaintransfer_copy.go", "This domain expired too long ago to move. Renew it at its current registrar first."},
		{"browser.transferRefusal.notRegistered", "internal/console/domaintransfer_copy.go", "This domain isn’t registered, so there’s nothing to move. You can buy it instead."},
		{"browser.transferRefusal.notNow", "internal/console/domaintransfer_copy.go", "This domain can’t be moved right now."},
		{"door.transfer.unavailable", "internal/console/domaintransfer_copy.go", "moving domains here is unavailable right now"},
		{"browser.transferCard.Heading", "internal/console/domaintransfer_copy.go", "Move to Carloku"},
		{"browser.transferCard.StepPaid", "internal/console/domaintransfer_copy.go", "Payment held"},
		{"browser.transferCard.StepSending", "internal/console/domaintransfer_copy.go", "Sending the transfer"},
		{"browser.transferCard.StepSent", "internal/console/domaintransfer_copy.go", "Sent"},
		{"browser.transferCard.StepWaiting", "internal/console/domaintransfer_copy.go", "Waiting for the current registrar"},
		{"browser.transferCard.StepRegistered", "internal/console/domaintransfer_copy.go", "Arrived here"},
		{"browser.transferCard.SentToday", "internal/console/domaintransfer_copy.go", "today"},
		{"browser.transferCard.SentYesterday", "internal/console/domaintransfer_copy.go", "yesterday"},
		{"browser.transferCard.SentDaysAgo", "internal/console/domaintransfer_copy.go", "{n} days ago"},
		{"browser.transferCard.StatusAwaiting", "internal/console/domaintransfer_copy.go", "Waiting for payment"},
		{"browser.transferCard.StatusReleasing", "internal/console/domaintransfer_copy.go", "Releasing your card hold"},
		{"browser.transferCard.StatusRefunding", "internal/console/domaintransfer_copy.go", "Refunding your payment"},
		{"browser.transferCard.AwaitingTitle", "internal/console/domaintransfer_copy.go", "Almost there"},
		{"browser.transferCard.AwaitingLede", "internal/console/domaintransfer_copy.go", "Finish paying to move {domain} here. Your checkout stays open for an hour."},
		{"browser.transferCard.MovingTitle", "internal/console/domaintransfer_copy.go", "Moving {domain}"},
		{"browser.transferCard.SendingLede", "internal/console/domaintransfer_copy.go", "We’ve placed a hold on your card. We’re sending the transfer to {domain}’s current registrar. Your DNS and email keep working."},
		{"browser.transferCard.WaitingLede", "internal/console/domaintransfer_copy.go", "We’re waiting for {domain}’s current registrar to let it go. It can take up to five days, or longer if the registrar does not answer. Approve it there to finish sooner."},
		{"browser.transferCard.WaitingNote", "internal/console/domaintransfer_copy.go", "Look for an email from the current registrar, or its transfers section, to approve the move. You can leave this page. Your DNS and email keep working."},
		{"browser.transferCard.SlowLede", "internal/console/domaintransfer_copy.go", "We’re still waiting for {domain}’s current registrar. This is taking longer than usual. We keep checking and will update this page when it answers."},
		{"browser.transferCard.SlowNote", "internal/console/domaintransfer_copy.go", "You can still approve it at the current registrar. Your DNS and email keep working the whole time."},
		{"browser.transferCard.ArrivedLede", "internal/console/domaintransfer_copy.go", "The transfer for {domain} was accepted. We’re taking the payment now, and this page will update when it’s done. Its DNS and email didn’t change."},
		{"browser.transferCard.DoneTitle", "internal/console/domaintransfer_copy.go", "{domain} is registered here"},
		{"browser.transferCard.DoneLede", "internal/console/domaintransfer_copy.go", "It now expires on {date}, one year later than before. Its DNS and email didn’t change."},
		{"browser.transferCard.DoneLedeNoDate", "internal/console/domaintransfer_copy.go", "A year was added to its registration. Its DNS and email didn’t change."},
		{"browser.transferCard.SeeDomain", "internal/console/domaintransfer_copy.go", "See {domain}"},
		{"browser.transferCard.Ownership", "internal/console/domaintransfer_copy.go", "It’s registered in your name, so it’s yours to keep or take elsewhere."},
		{"browser.transferCard.FailedTitle", "internal/console/domaintransfer_copy.go", "{domain} didn’t move"},
		{"browser.transferCard.ChipFailed", "internal/console/domaintransfer_copy.go", "Didn’t move"},
		{"browser.transferCard.ChipNotCharged", "internal/console/domaintransfer_copy.go", "Not charged"},
		{"browser.transferCard.ChipRefunding", "internal/console/domaintransfer_copy.go", "Refunding"},
		{"browser.transferCard.ChipRefunded", "internal/console/domaintransfer_copy.go", "Refunded"},
		{"browser.transferCard.ReleasingNote", "internal/console/domaintransfer_copy.go", "Nothing was charged. We’re releasing the hold on your card. The domain stays where it was, and its DNS and email didn’t change."},
		{"browser.transferCard.NotChargedNote", "internal/console/domaintransfer_copy.go", "The hold on your card has been released. The domain stays where it was, and its DNS and email didn’t change."},
		{"browser.transferCard.RefundingNote", "internal/console/domaintransfer_copy.go", "We’re refunding the {amount} to your card. The domain stays where it was, and its DNS and email didn’t change."},
		{"browser.transferCard.RefundedNote", "internal/console/domaintransfer_copy.go", "We refunded the {amount} to your card. It can take a few days to show. The domain stays where it was, and its DNS and email didn’t change."},
		{"browser.transferCard.RefundedOutsideNote", "internal/console/domaintransfer_copy.go", "We refunded the {amount} in full. The domain stays where it was, and its DNS and email didn’t change."},
		{"browser.transferCard.TryAgain", "internal/console/domaintransfer_copy.go", "Try again"},
		{"browser.transferCard.ExpiredTitle", "internal/console/domaintransfer_copy.go", "The move didn’t start"},
		{"browser.transferCard.ExpiredLede", "internal/console/domaintransfer_copy.go", "Nothing was charged and nothing was sent. If you still want to move {domain}, start again."},
		{"browser.transferCard.UnpaidTitle", "internal/console/domaintransfer_copy.go", "{domain} has moved, but the payment didn’t go through"},
		{"browser.transferCard.UnpaidLede", "internal/console/domaintransfer_copy.go", "Its registration is here now, and its DNS and email didn’t change. We’ll be in touch about paying for it."},
		{"browser.transferCard.PollError", "internal/console/domaintransfer_copy.go", "We can’t check on the move just now. It carries on, so try refreshing in a minute."},
		{"browser.transferReason.authCode", "internal/console/domaintransfer_copy.go", "The current registrar didn’t accept the transfer code. Get a new code there and try again."},
		{"browser.transferReason.rejected", "internal/console/domaintransfer_copy.go", "The current registrar refused the transfer. Ask them why, then try again."},
		{"browser.transferReason.timeout", "internal/console/domaintransfer_copy.go", "The current registrar didn’t answer in time."},
		{"browser.transferReason.locked", "internal/console/domaintransfer_copy.go", "The domain was still locked at its current registrar."},
		{"browser.transferReason.recent", "internal/console/domaintransfer_copy.go", "The domain was registered or moved in the last 60 days."},
		{"browser.transferReason.expired", "internal/console/domaintransfer_copy.go", "The domain had expired too long ago to move."},
		{"browser.transferReason.notRegistered", "internal/console/domaintransfer_copy.go", "The domain isn’t registered."},
		{"browser.transferReason.other", "internal/console/domaintransfer_copy.go", "The transfer didn’t go through."},
		{"browser.move.Title", "internal/console/accountdomains_copy.go", "Registration"},
		{"browser.move.Move", "internal/console/accountdomains_copy.go", "Move to Carloku"},
		{"browser.move.Note", "internal/console/accountdomains_copy.go", "Move the registration here. Its DNS and email don’t change."},
		{"browser.move.Moving", "internal/console/accountdomains_copy.go", "Moving here"},
		{"browser.move.SeeMove", "internal/console/accountdomains_copy.go", "See the move"},
		{"browser.dnsElsewhere.Chip", "internal/console/accountdomains_copy.go", "DNS hosted elsewhere"},
		{"browser.dnsElsewhere.Line", "internal/console/accountdomains_copy.go", "{domain}’s DNS is hosted elsewhere, not here."},
		{"browser.dnsElsewhere.RecordsNote", "internal/console/accountdomains_copy.go", "{domain}’s DNS is hosted elsewhere, not here. Add these records at its DNS host. Checks run every few minutes."},
		{"browser.dnsElsewhere.AddAddress", "internal/console/accountdomains_copy.go", "Add an address"},
		{"door.point.dnsElsewhere", "internal/console/accountdomains_copy.go", "this domain’s DNS is hosted elsewhere, so it can’t be pointed at an app here. attach its addresses to the app instead"},
		{"email.owner.transfer.doneSubject", "internal/console/domaintransfer_copy.go", "%s has moved"},
		{"email.owner.transfer.doneBody", "internal/console/domaintransfer_copy.go", "Your domain’s registration has moved here, and a year has been added. Its DNS and email haven’t changed."},
		{"email.owner.transfer.unpaidSubject", "internal/console/domaintransfer_copy.go", "Payment for %s needs attention"},
		{"email.owner.transfer.unpaidBody", "internal/console/domaintransfer_copy.go", "Your domain’s registration has moved here, but the payment didn’t go through. We’ll contact you about paying for it."},
		{"email.owner.transfer.failedSubject", "internal/console/domaintransfer_copy.go", "%s didn’t move"},
		{"email.owner.transfer.failedRefunded", "internal/console/domaintransfer_copy.go", "We’ve refunded your payment in full. The domain stays where it was, and its DNS and email haven’t changed."},
		{"email.owner.transfer.failedNothingTaken", "internal/console/domaintransfer_copy.go", "Nothing was charged, and the hold on your card has been released. The domain stays where it was, and its DNS and email haven’t changed."},
		{"operator.transfer.alertLine", "internal/console/domaintransfer_notices.go", "Alert: "},
		{"operator.transfer.unknown24h", "internal/console/domaintransfer_copy.go", "transfer outcome unknown for a day; check the registrar, then resolve it"},
		{"operator.transfer.lapse", "internal/console/domaintransfer_copy.go", "transfer outcome unknown and the card authorisation lapses within a day"},
		{"operator.transfer.unknownWeekly", "internal/console/domaintransfer_copy.go", "transfer outcome still unknown; resolve it once the registrar answers"},
		{"operator.transfer.captureRefused", "internal/console/domaintransfer_copy.go", "transfer accepted but the capture was refused or the hold ended"},
		{"operator.transfer.captureFailing", "internal/console/domaintransfer_copy.go", "capture of an accepted transfer keeps failing while the hold is in place; check the payment provider"},
		{"operator.transfer.refundRefused", "internal/console/domaintransfer_copy.go", "the payment provider refuses the refund of a failed transfer; retried with backoff. Once refunded another way, resolve it as refunded_outside"},
		{"operator.transfer.refundMismatch", "internal/console/domaintransfer_copy.go", "a refund of a failed transfer succeeded for less than the capture; refund the rest by hand"},
		{"operator.transfer.paymentWrong", "internal/console/domaintransfer_copy.go", "the transfer authorisation does not match its amount, currency or payment; check the payment provider"},
		{"operator.transfer.unpaid", "internal/console/domaintransfer_copy.go", "transfer completed but nothing was captured: recorded unpaid"},
		{"operator.transfer.refundFailed/1", "internal/console/domaintransfer_copy.go", "transfer failed and refund attempt "},
		{"operator.transfer.refundFailed/2", "internal/console/domaintransfer_copy.go", " failed; a new attempt is under way"},
		{"operator.lapse.notSent", "internal/console/domaintransfer_copy.go", "transfer not sent yet and the card authorisation lapses within a day"},
		{"operator.lapse.unknown", "internal/console/domaintransfer_copy.go", "transfer outcome unknown and the card authorisation lapses within a day"},
		{"operator.lapse.pending", "internal/console/domaintransfer_copy.go", "transfer accepted but not captured, and the card authorisation lapses within a day"},
		{"operator.lapse.completed", "internal/console/domaintransfer_copy.go", "transfer completed but not captured, and the card authorisation lapses within a day"},
		{"operator.lapse.failed", "internal/console/domaintransfer_copy.go", "transfer failed and the card authorisation, not yet released, lapses within a day"},
		{"operator.reason.transferCost", "internal/console/domaintransfer_start.go", "registrar transfer cost above ceiling"},
		{"operator.expiry.Subject", "internal/console/domainexpiry_copy.go", "Domain %s expires on %s"},
		{"operator.expiry.Body/1", "internal/console/domainexpiry_copy.go", "Domain: %s\nAccount: %s\nExpires: %s\n\n"},
		{"operator.expiry.Body/2", "internal/console/domainexpiry_copy.go", "Nothing renews domains yet. Renew it at the registrar before that date, or the account loses it.\n"},
		{"operator.expiry.ExpiredSubject", "internal/console/domainexpiry_copy.go", "Domain %s expired on %s"},
		{"operator.expiry.ExpiredBody/1", "internal/console/domainexpiry_copy.go", "Domain: %s\nAccount: %s\nExpired: %s\n\n"},
		{"operator.expiry.ExpiredBody/2", "internal/console/domainexpiry_copy.go", "Nothing renews domains yet. Ask the registrar whether it can still be renewed, or the account loses it.\n"},
		{"operator.resolve.outcome", "internal/console/domaintransfer_resolve.go", "outcome must be \"failed\", \"completed\" or \"refunded_outside\""},
		{"operator.resolve.notUnknown", "internal/console/domaintransfer_resolve.go", "only a live transfer whose outcome is unknown can be resolved"},
		{"operator.resolve.notRefused", "internal/console/domaintransfer_resolve.go", "only a failed transfer whose refund the payment provider has refused at least three times can be resolved as refunded_outside"},
		{"operator.resolve.notOurs", "internal/console/domaintransfer_resolve.go", "the registrar does not show this domain in our account, so it cannot be resolved as completed"},
		{"operator.resolve.registrar", "internal/console/domaintransfer_resolve.go", "could not read the domain at the registrar; try again"},
		{"operator.resolve.busy", "internal/console/domaintransfer_resolve.go", "could not record the resolution; try again"},
		{"cli.transfer.authCodeFlag", "domains_buy_copy.go", "the transfer code from the current registrar, or - to read it from stdin"},
		{"cli.transfer.yesFlag", "domains_buy_copy.go", "confirm the transfer without prompting"},
		{"cli.transfer.codePrompt", "domains_buy_copy.go", "transfer code: "},
		{"cli.transfer.codeEmpty", "domains_buy_copy.go", "--auth-code - read no transfer code from stdin"},
		{"cli.transfer.quote", "domains_buy_copy.go", "%s: %s %s to move it here, adding one year to its expiry\n"},
		{"cli.transfer.nameservers", "domains_buy_copy.go", "it keeps its current nameservers: %s\n"},
		{"cli.transfer.confirm", "domains_buy_copy.go", "move this domain here? [y/N] "},
		{"cli.transfer.confirmContact", "domains_buy_copy.go", "move this domain here, registered to %s? [y/N] "},
		{"cli.transfer.confirmChanged", "domains_buy_copy.go", "move this domain at the new price? [y/N] "},
		{"cli.transfer.confirmNonTTY", "domains_buy_copy.go", "use --yes to confirm the transfer when stdin is not a terminal"},
		{"cli.transfer.cancelled", "domains_buy_copy.go", "transfer cancelled"},
		{"cli.transfer.id", "domains_buy_copy.go", "transfer id: %s\n"},
		{"cli.transfer.state", "domains_buy_copy.go", "transfer state: %s\n"},
		{"cli.transfer.stateStage", "domains_buy_copy.go", "transfer state: %s (%s)\n"},
		{"cli.transfer.waitingNote", "domains_buy_copy.go", "waiting for the current registrar to let it go, which can take up to five days or longer if the registrar does not answer. approve the transfer there to finish sooner. you can stop waiting: the move carries on, and carlos domains list --all shows it"},
		{"cli.transfer.done", "domains_buy_copy.go", "%s is registered here now. its DNS and email did not change"},
		{"cli.transfer.failed", "domains_buy_copy.go", "transfer failed: %s. the domain stays where it was. the hold on your card is released or your payment is refunded in full"},
		{"cli.transfer.failedNotCharged", "domains_buy_copy.go", "transfer failed: %s. the hold on your card has been released. the domain stays where it was, and its DNS and email did not change"},
		{"cli.transfer.failedRefunded", "domains_buy_copy.go", "transfer failed: %s. we refunded the %s to your card. it can take a few days to show. the domain stays where it was, and its DNS and email did not change"},
		{"cli.transfer.failedRefundedOutside", "domains_buy_copy.go", "transfer failed: %s. we refunded the %s in full. the domain stays where it was, and its DNS and email did not change"},
		{"cli.transfer.expired", "domains_buy_copy.go", "nothing was charged and nothing was sent"},
		{"cli.transfer.unpaid", "domains_buy_copy.go", "the domain has moved here, but the payment did not go through. we will contact you about paying"},
		{"cli.transfer.redacted", "domains_buy_copy.go", "[transfer code]"},
		{"cli.transferReason.authCode", "domains_buy_copy.go", "the transfer code was wrong or out of date"},
		{"cli.transferReason.rejected", "domains_buy_copy.go", "the current registrar turned the transfer down"},
		{"cli.transferReason.timeout", "domains_buy_copy.go", "the current registrar did not answer in time"},
		{"cli.transferReason.locked", "domains_buy_copy.go", "the domain was still locked at its current registrar"},
		{"cli.transferReason.recent", "domains_buy_copy.go", "the domain was registered or moved in the last 60 days"},
		{"cli.transferReason.expired", "domains_buy_copy.go", "the domain had expired too long ago to move"},
		{"cli.transferReason.notRegistered", "domains_buy_copy.go", "the domain is not registered"},
		{"cli.transferReason.other", "domains_buy_copy.go", "the transfer did not go through"},
		{"cli.usage.domains", "domains_cli.go", "usage: carlos domains <check|buy|transfer|attach|verify|detach|list|point|contacts|paths|placements> [flags]\n\n"},
		{"cli.help.transfer", "domains_buy_copy.go", "  transfer <name> --auth-code <code|-> [--contact <id> | --contact-file contact.json] [--yes] [--no-wait] [flags]\n                  move a domain registered elsewhere here. it keeps the\n                  nameservers it uses today, so its DNS and email do not\n                  change. --auth-code - reads the transfer code from stdin.\n                  waits until the move is done or fails. it can take up to\n                  five days, or longer if the registrar does not answer.\n                  owners only\n"},
		{"cli.usage.transfer", "domains_buy_copy.go", "usage: carlos domains transfer <name> --auth-code <code|-> [--contact <id> | --contact-file contact.json] [--yes] [--no-wait] [--account <a>] [--account-id <id>] [--console <origin>]\n"},
	}
	for _, row := range rows {
		t.Run(row.key, func(t *testing.T) {
			body, err := os.ReadFile(row.path)
			if err != nil {
				t.Fatal(err)
			}
			if !goLiteralMatches(body, func(s string) bool { return s == row.want }) {
				t.Errorf("%s: missing approved string %q", row.path, row.want)
			}
		})
	}
}

// TestApprovedDomainTransfersFinalFixCopy pins the strings the final
// review's fixes added. Approved by delegation (Luna), 2026-11-22:
// docs/superpowers/specs/LUNA-COPY-RESULT-TRANSFERS-2.md (six rewritten,
// Reload and moving kept as drafted). Compared byte for byte, as above.
func TestApprovedDomainTransfersFinalFixCopy(t *testing.T) {
	rows := []struct{ key, path, want string }{
		{"operator.alert.cancel-failing", "internal/console/domaintransfer_copy.go", "releasing the card hold for a transfer keeps failing; retried with backoff. check the payment provider before the hold lapses"},
		{"operator.alert.refund-failing", "internal/console/domaintransfer_copy.go", "sending the refund for a failed transfer keeps failing; retried with backoff. check the payment provider"},
		{"operator.alert.notice-dropped", "internal/console/domaintransfer_copy.go", "the owner email %s for this transfer could not reach every owner (an address was refused or blocked, no email sender is configured, or the account was deleted) and was given up; contact the owners another way"},
		{"browser.card.StaleNote", "internal/console/domaintransfer_copy.go", "This page has stopped updating. The move is not affected."},
		{"browser.card.Reload", "internal/console/domaintransfer_copy.go", "Reload the page"},
		{"cli.pollGaveUp", "domains_buy_copy.go", "could not check on the move (%v). the move carries on. check on it with carlos domains list --all"},
		{"cli.account.moving", "domains_buy_copy.go", "moving here: %s"},
		{"cli.account.dnsElsewhere", "domains_buy_copy.go", "its DNS is hosted elsewhere, so it cannot be pointed at an app here. attach its addresses to an app with: carlos domains attach --app <app> %s"},
	}
	for _, row := range rows {
		t.Run(row.key, func(t *testing.T) {
			body, err := os.ReadFile(row.path)
			if err != nil {
				t.Fatal(err)
			}
			if !goLiteralMatches(body, func(s string) bool { return s == row.want }) {
				t.Errorf("%s: missing approved string %q", row.path, row.want)
			}
		})
	}
}

// TestApprovedDomainTransfersPageText: the approved prose in the docs,
// compared with runs of whitespace folded (the prose is wrapped).
func TestApprovedDomainTransfersPageText(t *testing.T) {
	rows := []struct{ key, path, want string }{
		{"docs.cli.transfer", "docs/site/cli.md", "`transfer` moves a domain registered elsewhere here. Unlock it at its current registrar and get its transfer code first. The domain keeps the nameservers it uses today, so its DNS and email don’t change, and `transfer` shows them with the price before you confirm. Pass the code with `--auth-code`, or `--auth-code -` to type it or pipe it in on one line of stdin, which keeps it out of your shell history. The code is never printed. After checkout, `transfer` waits until the move is done or fails. It can take up to five days, or longer if the current registrar does not answer. You can stop waiting: the move carries on, and `carlos domains list --all` shows it. If the move does not go through, the hold is released or your payment is refunded in full. It takes the same contact flags as `buy`."},
		{"docs.buying.transferable", "docs/site/domains-buying.md", "Set `\"transferable\": true` on a TLD to let customers move domains under it in from another registrar. Mark only TLDs where a transfer adds one year to the existing expiry, as `com` and `net` do. Some country-code TLDs keep or restart the expiry instead, so the year the customer pays for would not be added; leave those unmarked. A TLD without the flag refuses transfers. The optional `transfer` map sets the one-year transfer price per currency, in the same format as `renew`; a currency missing from it uses the `renew` price. The `max_cost` ceiling applies to the registrar's transfer cost as it does to purchases. The console never computes a transferred domain's expiry: it records the date the registrar reports when the transfer completes."},
	}
	for _, row := range rows {
		t.Run(row.key, func(t *testing.T) {
			body, err := os.ReadFile(row.path)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(strings.Join(strings.Fields(string(body)), " "), row.want) {
				t.Errorf("%s: missing approved text %q", row.path, row.want)
			}
		})
	}
}
