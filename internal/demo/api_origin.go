package demo

import (
	"net/url"
	"strings"
)

// ValidAPIOrigin is the shared grammar for console and edge demo API origins.
func ValidAPIOrigin(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || !ValidDomain(u.Hostname()) || raw != "https://"+u.Hostname() {
		return false
	}
	// Browsers can interpret numeric final labels as noncanonical IP addresses.
	host := u.Hostname()
	last := host[strings.LastIndexByte(host, '.')+1:]
	digits := "0123456789"
	if strings.HasPrefix(last, "0x") {
		last = last[2:]
		digits += "abcdef"
	}
	return strings.Trim(last, digits) != ""
}
