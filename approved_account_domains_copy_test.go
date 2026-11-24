package main

import (
	"os"
	"strings"
	"testing"
)

// Approved by delegation (Luna), 2026-11-19:
// docs/superpowers/specs/LUNA-COPY-RESULT-DOMAINS-2A.md and
// LUNA-COPY-RESULT-DOMAINS-2A-FLAGS.md, with the controller's rulings on
// its flags. Domains at the account level (Plan 2a): the Domains page, a
// domain's page, the three-step buy, saved contacts, pointing, and the
// account-wide carlos domains verbs. Go literals are compared byte for byte
// (approved_copy_test.go's goLiteralMatches).
func TestApprovedAccountDomainsCopy(t *testing.T) {
	rows := []struct{ key, path, want string }{
		{"browser.domains.Title", "internal/console/accountdomains_copy.go", "Domains"},
		{"browser.domains.Eyebrow", "internal/console/accountdomains_copy.go", "Account · {account}"},
		{"browser.domains.TileLive", "internal/console/accountdomains_copy.go", "Addresses live"},
		{"browser.domains.TileLiveValue", "internal/console/accountdomains_copy.go", "{live} of {total}"},
		{"browser.domains.TileNotLive", "internal/console/accountdomains_copy.go", "{n} not live yet"},
		{"browser.domains.TileNextExpiry", "internal/console/accountdomains_copy.go", "Next expiry"},
		{"browser.domains.CountOne", "internal/console/accountdomains_copy.go", "1 domain"},
		{"browser.domains.CountMany", "internal/console/accountdomains_copy.go", "{n} domains"},
		{"browser.domains.Buy", "internal/console/accountdomains_copy.go", "Buy a domain"},
		{"browser.domains.AddOwn", "internal/console/accountdomains_copy.go", "Add a domain you own"},
		{"browser.domains.Add", "internal/console/accountdomains_copy.go", "Add"},
		{"browser.domains.Close", "internal/console/accountdomains_copy.go", "Close"},
		{"browser.domains.AddHost", "internal/console/accountdomains_copy.go", "Domain"},
		{"browser.domains.AddHostPlaceholder", "internal/console/accountdomains_copy.go", "www.example.com"},
		{"browser.domains.AttachTo", "internal/console/accountdomains_copy.go", "Attach to"},
		{"browser.domains.AttachToApp", "internal/console/accountdomains_copy.go", "Attach to {app}"},
		{"browser.domains.NoApps", "internal/console/accountdomains_copy.go", "Create an app first."},
		{"browser.domains.EmptyTitle", "internal/console/accountdomains_copy.go", "No domains yet"},
		{"browser.domains.EmptyLede", "internal/console/accountdomains_copy.go", "Buy one here, or add one you already own."},
		{"browser.domains.EmptyLedeAdd", "internal/console/accountdomains_copy.go", "Add one you already own."},
		{"browser.domains.BoughtHere", "internal/console/accountdomains_copy.go", "Bought here"},
		{"browser.domains.Elsewhere", "internal/console/accountdomains_copy.go", "Registered elsewhere"},
		{"browser.domains.Buying", "internal/console/accountdomains_copy.go", "Being bought"},
		{"browser.domains.NotPointed", "internal/console/accountdomains_copy.go", "Not pointed at an app"},
		{"browser.domains.ExpiresLine", "internal/console/accountdomains_copy.go", "Expires"},
		{"browser.domains.NextYearLine", "internal/console/accountdomains_copy.go", "for another year"},
		{"browser.domains.FollowPurchase", "internal/console/accountdomains_copy.go", "See the purchase"},
		{"browser.domains.PointAtApp", "internal/console/accountdomains_copy.go", "Point at an app"},
		{"browser.domains.InTrash", "internal/console/accountdomains_copy.go", "In Trash"},
		{"browser.domains.Contacts", "internal/console/accountdomains_copy.go", "Saved contacts"},
		{"browser.domains.ContactsNote", "internal/console/accountdomains_copy.go", "Changes apply to future purchases only."},
		{"browser.domains.ContactsEmpty", "internal/console/accountdomains_copy.go", "No saved contacts yet."},
		{"browser.domains.Unread", "internal/console/accountdomains_copy.go", "Could not read your domains. Try again."},
		{"browser.domains.PageEyebrow", "internal/console/accountdomains_copy.go", "Domains · {account}"},
		{"browser.domains.NotFound", "internal/console/accountdomains_copy.go", "This account doesn’t use that domain."},
		{"browser.domains.Addresses", "internal/console/accountdomains_copy.go", "Addresses"},
		{"browser.domains.Detach", "internal/console/accountdomains_copy.go", "Detach"},
		{"browser.domains.DetachLabel", "internal/console/accountdomains_copy.go", "Type {host} to confirm detaching it"},
		{"browser.domains.DetachPlaceholder", "internal/console/accountdomains_copy.go", "type {host} to confirm"},
		{"browser.domains.TileExpires", "internal/console/accountdomains_copy.go", "Expires"},
		{"browser.domains.TileExpired", "internal/console/accountdomains_copy.go", "expired"},
		{"browser.domains.InDays", "internal/console/accountdomains_copy.go", "in {n} days"},
		{"browser.domains.InWeeks", "internal/console/accountdomains_copy.go", "in {n} weeks"},
		{"browser.domains.TilePrice", "internal/console/accountdomains_copy.go", "Price for another year"},
		{"browser.domains.PointTo", "internal/console/accountdomains_copy.go", "Point it at"},
		{"browser.domains.PointToApp", "internal/console/accountdomains_copy.go", "Point at {app}"},
		{"browser.domains.PointNote", "internal/console/accountdomains_copy.go", "The app answers at {domain} and www.{domain}."},
		{"browser.domains.RegisteredTo", "internal/console/accountdomains_copy.go", "Registered to"},
		{"browser.domains.Name", "internal/console/accountdomains_copy.go", "Name"},
		{"browser.domains.Email", "internal/console/accountdomains_copy.go", "Email"},
		{"browser.domains.Country", "internal/console/accountdomains_copy.go", "Country"},
		{"browser.domains.DNS", "internal/console/accountdomains_copy.go", "DNS"},
		{"browser.domains.DNSManaged", "internal/console/accountdomains_copy.go", "The records for these addresses are managed for you."},
		{"browser.domains.RecordsToSet", "internal/console/accountdomains_copy.go", "DNS records to set"},
		{"browser.domains.RecordsNote", "internal/console/accountdomains_copy.go", "Add these where {domain} is registered. Checks run every few minutes."},
		{"browser.domains.Or", "internal/console/accountdomains_copy.go", "or"},
		{"browser.domains.RecordName", "internal/console/accountdomains_copy.go", "Name"},
		{"browser.domains.RecordType", "internal/console/accountdomains_copy.go", "Type"},
		{"browser.domains.RecordValue", "internal/console/accountdomains_copy.go", "Value"},
		{"browser.chip.live", "internal/console/accountdomains_copy.go", "Live"},
		{"browser.chip.pending-dns", "internal/console/accountdomains_copy.go", "Waiting for DNS"},
		{"browser.chip.misdirected", "internal/console/accountdomains_copy.go", "DNS points elsewhere"},
		{"browser.chip.unverified", "internal/console/accountdomains_copy.go", "Waiting for proof"},
		{"browser.chip.unknown", "internal/console/accountdomains_copy.go", "Could not check"},
		{"browser.chip.failed", "internal/console/accountdomains_copy.go", "Not working"},
		{"browser.chip.issuing-cert", "internal/console/accountdomains_copy.go", "Getting a certificate"},
		{"browser.chip.regional", "internal/console/accountdomains_copy.go", "Per region"},
		{"browser.chip.checking", "internal/console/accountdomains_copy.go", "Checking"},
		{"browser.domains.AllDomains", "internal/console/accountdomains_copy.go", "All domains"},
		{"browser.point.Pointed", "internal/console/domainbuy_copy.go", "{domain} now points at {app}."},
		{"browser.point.Waiting", "internal/console/domainbuy_copy.go", "Saved {domain} for {app}, but it is not live yet. Its DNS records can take a few minutes to show. Point it again when they do to finish."},
		{"browser.buy.Steps", "internal/console/accountdomains_copy.go", "Steps"},
		{"browser.buy.StepName", "internal/console/accountdomains_copy.go", "Name"},
		{"browser.buy.StepApp", "internal/console/accountdomains_copy.go", "App"},
		{"browser.buy.StepPay", "internal/console/accountdomains_copy.go", "Details and pay"},
		{"browser.buy.Country", "internal/console/accountdomains_copy.go", "Country"},
		{"browser.buy.Choose", "internal/console/accountdomains_copy.go", "Choose"},
		{"browser.buy.PerYear", "internal/console/accountdomains_copy.go", "{price} a year"},
		{"browser.buy.PointAt", "internal/console/accountdomains_copy.go", "Point it at"},
		{"browser.buy.NotYet", "internal/console/accountdomains_copy.go", "Not yet"},
		{"browser.buy.NotYetNote", "internal/console/accountdomains_copy.go", "Point it at an app later."},
		{"browser.buy.ChooseApp", "internal/console/accountdomains_copy.go", "Choose an app, or Not yet."},
		{"browser.buy.Back", "internal/console/accountdomains_copy.go", "Back"},
		{"browser.buy.Next", "internal/console/accountdomains_copy.go", "Next"},
		{"browser.buy.TilePrice", "internal/console/accountdomains_copy.go", "Price"},
		{"browser.buy.PriceDetail", "internal/console/accountdomains_copy.go", "{domain} for one year"},
		{"browser.buy.TilePointsAt", "internal/console/accountdomains_copy.go", "Points at"},
		{"browser.buy.PointsAtDetail", "internal/console/accountdomains_copy.go", "{domain} and www"},
		{"browser.buy.NotYetDetail", "internal/console/accountdomains_copy.go", "not pointed at an app yet"},
		{"browser.buy.Order", "internal/console/accountdomains_copy.go", "Your order"},
		{"browser.buy.OrderNotYet", "internal/console/accountdomains_copy.go", "Your order, not pointed at an app"},
		{"browser.buy.RegisteredNote", "internal/console/accountdomains_copy.go", "The domain will be registered to you."},
		{"browser.buy.FindContact", "internal/console/accountdomains_copy.go", "Find a contact"},
		{"browser.buy.AddContact", "internal/console/accountdomains_copy.go", "Add a new contact"},
		{"browser.buy.SavedForNext", "internal/console/accountdomains_copy.go", "Saved for future purchases."},
		{"browser.buy.Pay", "internal/console/accountdomains_copy.go", "Continue to payment"},
		{"browser.buy.NoAppProgressLede", "internal/console/accountdomains_copy.go", "Payment received. We’re registering your domain. It usually takes a minute or two. You can leave this page."},
		{"browser.buy.ReadyTitle", "internal/console/accountdomains_copy.go", "{domain} is yours"},
		{"browser.buy.ReadyLede", "internal/console/accountdomains_copy.go", "It’s registered and ready to point at an app."},
		{"browser.buy.Edit", "internal/console/accountdomains_copy.go", "Edit"},
		{"browser.buy.Save", "internal/console/accountdomains_copy.go", "Save"},
		{"browser.buy.Remove", "internal/console/accountdomains_copy.go", "Remove"},
		{"browser.buy.SaveContact", "internal/console/accountdomains_copy.go", "Save contact"},
		{"browser.buy.ContactSaved", "internal/console/accountdomains_copy.go", "Contact saved."},
		{"browser.buy.ContactAdded", "internal/console/accountdomains_copy.go", "Contact added."},
		{"browser.buy.ContactRemoved", "internal/console/accountdomains_copy.go", "Contact removed."},
		{"browser.buy.ContactFailed", "internal/console/accountdomains_copy.go", "Could not load or save your contacts. Try again."},
		{"door.chooseApp", "internal/console/accountdomains_copy.go", "choose an app to point the domain at, or choose not yet"},
		{"door.point.Buying", "internal/console/domainbuy_copy.go", "this domain is still being bought. point it once the purchase has finished"},
		{"door.point.Unavailable", "internal/console/domainbuy_copy.go", "could not point this domain right now. try again in a minute"},
		{"browser.delete.Named", "internal/console/domainbuy_copy.go", "This account can’t be deleted while it holds domains it registered or is buying: %s."},
		{"browser.delete.Count", "internal/console/domainbuy_copy.go", "This account can’t be deleted while it holds domains it registered or is buying."},
		{"browser.delete.Unreadable", "internal/console/domainbuy_copy.go", "Could not check whether this account holds domains. Nothing was deleted."},
		{"cli.notYetFlag", "domains_buy_copy.go", "buy the domain without pointing it at an app yet"},
		{"cli.contactFlag", "domains_buy_copy.go", "saved contact to use when registering the domain; list contacts with carlos domains contacts"},
		{"cli.contactUnknown", "domains_buy_copy.go", "no saved contact %s. list them with carlos domains contacts"},
		{"cli.confirmContact", "domains_buy_copy.go", "buy this domain registered to %s? [y/N] "},
		{"cli.contactUsed", "domains_buy_copy.go", "registered to %s\n"},
		{"cli.notPointed", "domains_buy_copy.go", "%s is yours and not pointed at an app yet. point it with: carlos domains point %s --app <app>"},
		{"cli.appGone", "domains_buy_copy.go", "%s went away before %s could be pointed at it. the domain is yours and not pointed at an app. point it with: carlos domains point %s --app <app>"},
		{"cli.allFlag", "domains_buy_copy.go", "list every domain the account uses, not just one app’s"},
		{"cli.noDomains", "domains_buy_copy.go", "no domains yet. buy one with carlos domains buy, or attach one to an app with carlos domains attach"},
		{"cli.bought", "domains_buy_copy.go", "bought here, expires %s"},
		{"cli.boughtNoDate", "domains_buy_copy.go", "bought here"},
		{"cli.elsewhere", "domains_buy_copy.go", "registered elsewhere"},
		{"cli.buying", "domains_buy_copy.go", "being bought: %s"},
		{"cli.inTrash", "domains_buy_copy.go", "%s (in Trash)"},
		{"cli.unpointed", "domains_buy_copy.go", "not pointed at an app. point it with: carlos domains point %s --app <app>"},
		{"cli.pointAppFlag", "domains_buy_copy.go", "app to point the domain at"},
		{"cli.pointed", "domains_buy_copy.go", "%s now points at %s"},
		{"cli.pointWaiting", "domains_buy_copy.go", "saved %s for %s, but it is not live yet. its DNS records can take a few minutes to show. run this again when they do to finish"},
		{"cli.fileFlag", "domains_buy_copy.go", "JSON file containing your contact details"},
		{"cli.noContacts", "domains_buy_copy.go", "no saved contacts. add one with: carlos domains contacts add --file contact.json"},
		{"cli.contactsHeader", "domains_buy_copy.go", "ID\tNAME\tEMAIL\tCOUNTRY"},
		{"cli.contactAdded", "domains_buy_copy.go", "added contact %s\n"},
		{"cli.contactSaved", "domains_buy_copy.go", "saved contact %s\n"},
		{"cli.contactRemoved", "domains_buy_copy.go", "removed contact %s\n"},
		{"cli.fileJSON", "domains_buy_copy.go", "--file must contain one contact JSON object"},
		{"cli.fileSize", "domains_buy_copy.go", "--file is too large (maximum 16 KiB)"},
		{"browser.buy.ReadyingLede", "internal/console/accountdomains_copy.go", "Your domain is registered. We’re taking payment now. You can point it at an app when payment is complete."},
		{"browser.domains.InDayOne", "internal/console/accountdomains_copy.go", "in 1 day"},
		{"browser.domains.InDaysToday", "internal/console/accountdomains_copy.go", "today"},
		{"cli.domains.unread", "internal/console/accountdomains_copy.go", "could not read your domains. try again"},
		{"browser.domain.PointRetryTitle", "internal/console/accountdomains_copy.go", "Finish pointing"},
		{"browser.domain.PointRetryNote", "internal/console/accountdomains_copy.go", "{domain} is not fully pointed at {app} yet. Point it again to finish."},
		{"browser.buy.OpenDomain", "internal/console/accountdomains_copy.go", "Open {domain}"},
		{"browser.domains.MoveHint", "internal/console/accountdomains_copy.go", "To move this domain to another app, detach it first, then point it at the new app."},
		// The help and usage, as cli.help.buyNotYet merged into the approved
		// buy entry and usage (controller ruling 6); the joined buy
		// description from LUNA-COPY-RESULT-DOMAINS-2A-JOIN.md.
		{"cli.help", "domains_buy_copy.go", "  check <name> [--country <cc>] [flags]\n                  check availability and the price for one year\n  buy <name> --app <a> [--contact <id> | --contact-file contact.json] [--yes] [--no-wait] [flags]\n  buy <name> --not-yet [--contact <id> | --contact-file contact.json] [--yes] [--no-wait] [flags]\n                  buy a domain and wait for it to serve the app. with\n                  --not-yet, buy a domain without pointing it at an app yet.\n                  buy needs one of --app or --not-yet. --contact <id>\n                  registers it to that saved contact; with neither contact\n                  flag, buy uses the one used last\n\n"},
		{"cli.buyUsage", "domains_buy_copy.go", "usage: carlos domains buy <name> --app <a> [--contact <id> | --contact-file contact.json] [--yes] [--no-wait] [--account <a>] [--account-id <id>] [--console <origin>]\n       carlos domains buy <name> --not-yet [--contact <id> | --contact-file contact.json] [--yes] [--no-wait] [--account <a>] [--account-id <id>] [--console <origin>]\nbuy needs --app or --not-yet. either accepts --contact <id> in place of --contact-file\n"},
		// The verb list gained transfer; re-approved in
		// LUNA-COPY-RESULT-TRANSFERS-1.md.
		{"cli.usage.domains", "domains_cli.go", "usage: carlos domains <check|buy|transfer|attach|verify|detach|list|point|contacts|paths|placements> [flags]\n\n"},
		{"cli.help.account", "domains_buy_copy.go", "  list   [--app <a> | --all] [flags]\n                  an app's hostname claims, joined to the fleet's own\n                  readings sweep (DNS/CERT-EXPIRES/WILDCARD/CATCHALL/DELEGATION).\n                  without --app, the configured app or the account's only\n                  app. with --all, or when no app is found, every domain\n                  the account uses: bought here, being bought, or\n                  registered elsewhere, each with its addresses\n  point  <domain> --app <a> [flags]\n                  point a domain bought here at an app. its domain and its\n                  www serve the app. owners only\n  contacts [list | add --file contact.json | edit <id> --file contact.json | remove <id>] [flags]\n                  the contacts saved for registering domains. owners only\n"},
		{"cli.usage.list", "domains_buy_copy.go", "usage: carlos domains list [--app <a> | --all] [--account <a>] [--account-id <id>] [--console <origin>]\n"},
		{"cli.usage.point", "domains_buy_copy.go", "usage: carlos domains point <domain> --app <a> [--account <a>] [--account-id <id>] [--console <origin>]\n"},
		{"cli.usage.contacts", "domains_buy_copy.go", "usage: carlos domains contacts [list | add --file contact.json | edit <id> --file contact.json | remove <id>] [--account <a>] [--account-id <id>] [--console <origin>]\n"},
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

// TestApprovedAccountDomainsPageText: the approved text that lives outside
// Go literals, a template attribute and the CLI reference's prose,
// compared with runs of whitespace folded (the prose is wrapped).
func TestApprovedAccountDomainsPageText(t *testing.T) {
	rows := []struct{ key, path, want string }{
		{"tpl.buy.namePlaceholder", "internal/console/templates/account_domain_buy.html", `placeholder="example.com"`},
		{"docs.cli.buyAppOrNotYet", "docs/site/cli.md", "`buy` needs either `--app` to point the new domain at an app or `--not-yet` to buy it without pointing it anywhere. Use `point` later to set up the domain and its `www` for the app. Only account owners can buy, point domains or use saved contacts."},
		{"docs.cli.contacts", "docs/site/cli.md", "A domain is registered to a contact you save once and reuse. Editing a saved contact changes future purchases only. With no contact flag, `buy` uses the one you used last and names it before you confirm. `--contact <id>` picks another, and `--contact-file contact.json` uses new details and saves them. `carlos domains contacts` lists the saved contacts, and `contacts add --file`, `contacts edit <id> --file` and `contacts remove <id>` change them."},
		{"docs.cli.listAll", "docs/site/cli.md", "`carlos domains list --all` shows every domain the account uses, whether bought here, still being bought or registered elsewhere, with each address under its domain. Any member of the account can run it. Without `--all`, `list` shows one app’s hostnames, as below: the app you name with `--app`, else your configured app or the account’s only app. When there is no app to show, it lists every domain, as `--all` does."},
		{"docs.cli.attachDetach", "docs/site/cli.md", "Attaches your hostname to one of the app’s routes, or detaches it."},
		{"docs.cli.listApp", "docs/site/cli.md", "`list --app` combines the app’s hostname claims with the fleet’s own readings for DNS state, certificate expiry and delegation, so you can read them without leaving the terminal."},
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
