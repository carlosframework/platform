package console

import "fmt"

// Approved in docs/superpowers/notes/pdf-service-copy-deck.md (#1816
// strings: the 2026-12-08 copy review).
var pdfCopy = map[string]string{
	"pdf.unconfigured":       "no PDF engine is configured for this deployment (CARLOS_PDF_ADDR)",
	"pdf.unknown_route":      "that is not a PDF route. the PDFs docs page lists the routes this door carries",
	"pdf.webhook":            "webhooks are not available here. send the PDF request without a webhook header",
	"pdf.too_large":          "the request is over 32 MiB. send a smaller request",
	"pdf.busy_app":           "this app already has %d PDFs rendering. wait for one to finish and try again",
	"pdf.busy_account":       "this account's apps already have %d PDFs rendering between them. wait for one to finish and try again",
	"pdf.rate":               "this account has asked for more than %d PDFs in a minute. try again in a moment",
	"pdf.busy_engine":        "the PDF engine is busy. try again in a few seconds",
	"pdf.engine_down":        "the PDF engine did not answer. try again shortly",
	"pdf.engine_timeout":     "the PDF engine took more than 60 seconds and was stopped. try again",
	"pdf.engine_bad_request": "the PDF engine could not use this request: %s. check the form fields and files you sent",
	"pdf.engine_page_failed": "the page failed while rendering: %s. fix the page or the files it loads and try again",
	"pdf.engine_unavailable": "the PDF engine could not finish this request: %s. try again in a few seconds",
	"pdf.limits_invalid":     "CARLOS_PDF_LIMITS must be four or five whole numbers separated by commas, with no spaces. The first four must be above 0; the fifth may be 0",
}

func pdfText(key string, args ...any) string { return fmt.Sprintf(pdfCopy[key], args...) }
