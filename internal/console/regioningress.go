package console

import (
	"fmt"
	"net"
	"strings"
)

// ParseRegionIngress accepts only IP literals; it never resolves names. A
// malformed nonempty configuration must stop startup, rather than re-enable
// legacy folding of group members' public addresses.
func ParseRegionIngress(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	var out []string
	seen := map[string]bool{}
	for _, token := range strings.Split(raw, ",") {
		token = strings.TrimSpace(token)
		ip := net.ParseIP(token)
		if ip == nil {
			return nil, fmt.Errorf("CONSOLE_REGION_INGRESS must contain comma-separated IP addresses. %s is not a valid IP address.", token)
		}
		canonical := ip.String()
		if !seen[canonical] {
			seen[canonical] = true
			out = append(out, canonical)
		}
	}
	return out, nil
}
