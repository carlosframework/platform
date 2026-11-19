package console

import "errors"

// settleMeteredLimits is NewServer's check of the per-request metered
// engines' limits, PDF and media: zero limits become each engine's
// defaults, and limits a limiter cannot run with are refused, before
// anything is built from them.
func (c *Config) settleMeteredLimits() error {
	if c.PDFLimits == (pdfLimits{}) {
		c.PDFLimits, _ = parsePDFLimits("")
	}
	if c.PDFLimits.PerAccountInflight <= 0 || c.PDFLimits.PerMinute <= 0 || c.PDFLimits.Burst <= 0 || c.PDFLimits.TotalInflight <= 0 {
		return errors.New("CARLOS_PDF_LIMITS must contain four positive integers")
	}
	return c.MediaConfig.settle()
}
