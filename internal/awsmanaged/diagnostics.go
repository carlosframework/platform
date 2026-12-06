package awsmanaged

import (
	"encoding/base64"
	"errors"
	"strings"
)

// EC2 keeps the latest 64 KiB of a box's serial output but answers it with
// CRLF line ends, so the decoded answer runs past 64 KiB: a captured one
// was 65,661 bytes in 690 lines (testdata/aws/README.md). The caps allow 64
// KiB with every line end doubled, and the base64 of that.
const (
	maxDecodedConsole = 128 << 10
	maxEncodedConsole = (maxDecodedConsole + 2) / 3 * 4
	maxBreadcrumbs    = 32
	breadcrumbPrefix  = "CARLOS_BOOT:"
)

// breadcrumbCodes are the only words console output can contribute. A box's
// serial console also carries whatever its boot printed, tokens and shell
// traces included, so nothing else from it is ever returned.
var breadcrumbCodes = [...]string{"seed_verified", "enrol_pending", "enrol_failed", "stable_verified", "joining", "bootstrap_failed"}

// sanitizeConsoleOutput decodes EC2's base64 console output and keeps the
// last maxBreadcrumbs lines that are exactly CARLOS_BOOT:<code> for a known
// code, as those fixed codes joined by newlines. Its errors name no content.
func sanitizeConsoleOutput(encoded string) (string, error) {
	if len(encoded) > maxEncodedConsole {
		return "", errors.New("awsmanaged: console output is too long")
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", errors.New("awsmanaged: console output is not valid base64")
	}
	if len(raw) > maxDecodedConsole {
		return "", errors.New("awsmanaged: console output is too long")
	}
	var codes []string
	for _, line := range strings.Split(string(raw), "\n") {
		got, ok := strings.CutPrefix(strings.TrimSuffix(line, "\r"), breadcrumbPrefix)
		if !ok {
			continue
		}
		for _, code := range breadcrumbCodes {
			if got == code {
				codes = append(codes, code)
			}
		}
	}
	if len(codes) > maxBreadcrumbs {
		codes = codes[len(codes)-maxBreadcrumbs:]
	}
	return strings.Join(codes, "\n"), nil
}
