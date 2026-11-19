package main

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/carlosframework/platform/internal/console"
)

// pdfSettings reads CARLOS_PDF_LIMITS and CARLOS_PDF_ADDR.
func pdfSettings(getenv func(string) string) (console.PDFLimits, string, error) {
	limits, err := console.ParsePDFLimits(getenv("CARLOS_PDF_LIMITS"))
	if err != nil {
		return console.PDFLimits{}, "", err
	}
	addr, err := pdfEngine(getenv)
	if err != nil {
		return console.PDFLimits{}, "", err
	}
	return limits, addr, nil
}

func pdfEngine(getenv func(string) string) (string, error) {
	addr := strings.TrimSpace(getenv("CARLOS_PDF_ADDR"))
	if addr == "" {
		return "", nil
	}
	u, err := url.Parse(addr)
	if err != nil || u.Scheme != "http" || u.Hostname() == "" {
		return "", fmt.Errorf("CARLOS_PDF_ADDR must be an http:// URL with a host")
	}
	return addr, nil
}
