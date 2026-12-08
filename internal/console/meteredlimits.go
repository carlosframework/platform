package console

// settleMeteredLimits is NewServer's check of the per-request metered
// engines' limits, PDF and media: zero limits become each engine's
// defaults, and limits a limiter cannot run with are refused, before
// anything is built from them.
func (c *Config) settleMeteredLimits() error {
	if c.PDFLimits == (pdfLimits{}) {
		c.PDFLimits = pdfLimitsDefault()
	}
	if !c.PDFLimits.valid() {
		return errPDFLimits()
	}
	return c.MediaConfig.settle()
}
