// Approved in the copy review of 2026-10-24 (#358), unedited.
// Apply later edits through copy review, not by hand.

package console

// rateLimitCopy holds the console's rate-limit refusal. "over_ceiling" is
// copy id console.ratelimit.overCeiling, kept with its {field} and {max}
// placeholders as reviewed; the others are the {field} values, keyed by the
// settings field they name (ids console.ratelimit.field.rate, .burst and
// .share).
var rateLimitCopy = map[string]string{
	"over_ceiling": "{field} can be at most {max} on this account's plan.",
	"rate":         "The backstop rate",
	"burst":        "The backstop burst",
	"client_share": "The share per client",
}
