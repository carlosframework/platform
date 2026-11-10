package rollout

import (
	"testing"

	"github.com/carlosframework/platform/internal/status"
)

// A host name is not a reason. Failure texts name the host they failed on,
// and a host is any words its owner chose: one under staging.example.com
// that failed its health check read as "the copy on the box did not match
// the release" (discussion #845). reasonWord reads the platform's words,
// never the names in between them.
func TestReasonWordIgnoresHostNames(t *testing.T) {
	for text, want := range map[string]string{
		// The text from #845.
		`wake tito-pro.bae.staging.platform.tito.io: start g20: instance not healthy within 2m0s: Get "https://carlos/": http: server gave HTTP response to HTTPS client`: status.ReasonHealth,
		"shop.staging.example.com: instance not healthy within 30s: unhealthy: HTTP 502":                                                                                  status.ReasonHealth,
		"staged.example.com: exited before it was ready":                                                                                                                  status.ReasonExit,
		"digest.example.com: worker exited before it was observed":                                                                                                        status.ReasonExit,
		"settle.example.com: instance not healthy within 30s: EOF":                                                                                                        status.ReasonHealth,
		"reused.example.com: instance not healthy within 30s: EOF":                                                                                                        status.ReasonHealth,
		"release.example.com: instance not healthy within 30s: EOF":                                                                                                       status.ReasonHealth,
		`wake "app.staging.example.com": instance not healthy within 30s: EOF`:                                                                                            status.ReasonHealth,
		// A socket path names the host too.
		`wake shop.staging.example.com: instance not healthy within 30s: Get "http://carlos/": dial unix /run/carlos/g/20/shop.staging.example.com.sock: connect: no such file or directory`: status.ReasonHealth,
		"dial unix /run/carlos/staging.example.com.sock: connect: connection refused":                                                                                                        status.ReasonHealth,
		// The platform's own words still win, host or no host.
		"staging fallback for shop.staging.example.com: no such build":                      status.ReasonStaging,
		"shop.example.com: build v2 is staged at /a, not at its version's path /b":          status.ReasonStaging,
		"staging: digest mismatch for shop.example.com":                                     status.ReasonStaging,
		"shop.example.com: worker exited before it was observed":                            status.ReasonExit,
		`staged path "/opt/carlos/staging/app.bin" is not a regular file`:                   status.ReasonStaging,
		"release: the release command of build v2 exited with status 1 on shop.example.com": status.ReasonRelease,
	} {
		if got := reasonWord(text); got != want {
			t.Errorf("reasonWord(%q) = %q, want %q", text, got, want)
		}
	}
}
