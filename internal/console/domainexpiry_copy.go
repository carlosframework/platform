package console

// Operator copy for the expiry alert (spec §12), approved by delegation (Luna), 2026-11-22:
// docs/superpowers/specs/LUNA-COPY-RESULT-TRANSFERS-1.md.
// Operator-facing only: it names the domain, account and date, and says
// plainly that nothing renews domains yet. A registration already past its
// expiry date gets the Expired lines.
var domainExpiryCopy = struct {
	OperatorSubject, OperatorBody, ExpiredSubject, ExpiredBody string
}{
	OperatorSubject: "Domain %s expires on %s",
	OperatorBody: "Domain: %s\nAccount: %s\nExpires: %s\n\n" +
		"Nothing renews domains yet. Renew it at the registrar before that date, or the account loses it.\n",
	ExpiredSubject: "Domain %s expired on %s",
	ExpiredBody: "Domain: %s\nAccount: %s\nExpired: %s\n\n" +
		"Nothing renews domains yet. Ask the registrar whether it can still be renewed, or the account loses it.\n",
}
