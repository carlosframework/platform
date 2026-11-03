package console

import "fmt"

// Approved in docs/superpowers/notes/pdf-service-copy-deck.md.
var pdfCopy = map[string]string{
	"pdf.unconfigured":   "no PDF engine is configured for this deployment (CARLOS_PDF_ADDR)",
	"pdf.unknown_route":  "that is not a PDF route. the PDFs docs page lists the routes this door carries",
	"pdf.webhook":        "webhooks are not available here. send the PDF request without a webhook header",
	"pdf.too_large":      "the request is over 32 MiB. send a smaller request",
	"pdf.busy_account":   "this account already has %d PDFs rendering. wait for one to finish and try again",
	"pdf.rate":           "this account has asked for more than %d PDFs in a minute. try again in a moment",
	"pdf.busy_engine":    "the PDF engine is busy. try again in a few seconds",
	"pdf.engine_down":    "the PDF engine did not answer. try again shortly",
	"pdf.engine_timeout": "the PDF engine took more than 60 seconds and was stopped. try again",
}

func pdfText(key string, args ...any) string { return fmt.Sprintf(pdfCopy[key], args...) }
