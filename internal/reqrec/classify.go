package reqrec

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/netip"
	"strings"
)

var (
	scannerMarkers = []string{
		"zgrab", "masscan", "nuclei", "sqlmap", "nikto", "nmap", "censys", "expanse",
		"go web pentest", "libredtail", "httpx", "wpscan", "gobuster", "dirbuster",
		"ffuf", "software security research",
	}
	toolMarkers = []string{
		"curl/", "wget/", "python-requests", "python-urllib", "aiohttp", "go-http-client",
		"okhttp", "java/", "libwww", "node-fetch", "axios/", "httpclient", "scrapy",
		"postmanruntime", "insomnia",
	}
	crawlerMarkers = []string{
		"bot", "crawler", "spider", "slurp", "facebookexternalhit", "ahrefs", "semrush",
		"bytespider", "yandex", "baiduspider", "pingdom", "uptimerobot", "statuscake",
		"lighthouse", "pagespeed",
	}
	browserMarkers = []string{"chrome/", "safari/", "firefox/", "edg/"}
)

func containsAny(s string, markers []string) bool {
	for _, m := range markers {
		if strings.Contains(s, m) {
			return true
		}
	}
	return false
}

// UAFamily sorts a User-Agent into one coarse family: empty, scanner, tool,
// crawler, browser or other. The order matters, because scanners often claim
// to be Mozilla and crawlers often carry a browser's tokens too.
func UAFamily(ua string) string {
	ua = strings.ToLower(strings.TrimSpace(ua))
	switch {
	case ua == "":
		return "empty"
	case containsAny(ua, scannerMarkers):
		return "scanner"
	case containsAny(ua, toolMarkers):
		return "tool"
	case containsAny(ua, crawlerMarkers):
		return "crawler"
	case strings.Contains(ua, "mozilla/5.0") && containsAny(ua, browserMarkers):
		return "browser"
	}
	return "other"
}

// clientPrefix parses ip, drops any IPv4-in-IPv6 mapping and zone, and returns
// the network of the given width: v4Bits for IPv4, v6Bits for IPv6. It returns
// "" for anything that is not an address.
func clientPrefix(ip string, v4Bits, v6Bits int) string {
	addr, err := netip.ParseAddr(strings.TrimSpace(ip))
	if err != nil {
		return ""
	}
	addr = addr.Unmap().WithZone("")
	bits := v6Bits
	if addr.Is4() {
		bits = v4Bits
	}
	p, err := addr.Prefix(bits)
	if err != nil {
		return ""
	}
	return p.String()
}

// ClientKey is the network a client is tracked by: its /32 for IPv4 and its /64
// for IPv6, since one IPv6 subscriber holds a whole /64. It is "" when ip is
// not an address.
func ClientKey(ip string) string { return clientPrefix(ip, 32, 64) }

// ClientPrefix is the coarse network a record stores in the clear: the /24 for
// IPv4 and the /48 for IPv6. It is "" when ip is not an address.
func ClientPrefix(ip string) string { return clientPrefix(ip, 24, 48) }

// ClientHash is a short keyed hash of a ClientKey, so records can be grouped by
// client without storing the address. It is "" when there is no salt or no key.
func ClientHash(salt []byte, key string) string {
	if len(salt) == 0 || key == "" {
		return ""
	}
	mac := hmac.New(sha256.New, salt)
	mac.Write([]byte(key))
	return hex.EncodeToString(mac.Sum(nil))[:12]
}
