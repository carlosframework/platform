package main

// systemPDFCopy is `carlos system pdf status`'s refusal breakdown (#1870).
// Approved in docs/superpowers/notes/pdf-service-copy-deck.md (Paul's copy
// review jnnd2v22rdqy67jnak72eyze3a, 2026-12-10).
var systemPDFCopy = map[string]string{
	"by_reason": "refused by reason:",
	"by_app":    "refused by app and credential, most first:",
	"flag_json": "print the console's answer as JSON",
}

// systemPDFReasonLabels name the console's refusal reasons (pdfReason in
// internal/console). "" is a row from a console before #1870.
var systemPDFReasonLabels = map[string]string{
	"":                 "reason not recorded",
	"unknown_route":    "not a PDF route",
	"webhook":          "webhook header",
	"unconfigured":     "no engine configured",
	"too_large":        "over 32 MiB",
	"plan_cap":         "over the monthly allowance",
	"app_inflight":     "app at its running limit",
	"account_inflight": "account at its running limit",
	"rate":             "over the rate limit",
	"total_inflight":   "engine busy",
}

// systemPDFReasonLabel names a reason; one this CLI does not know (from a
// newer console) prints as the console sent it.
func systemPDFReasonLabel(reason string) string {
	if label, ok := systemPDFReasonLabels[reason]; ok {
		return label
	}
	return reason
}
