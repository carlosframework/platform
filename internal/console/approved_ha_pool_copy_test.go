package console

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestApprovedHAPoolCopy pins the G6 pool path's console strings to the text
// Paul approved verbatim (copy review wlbznpwwh6cd7eo3ginvljcveu; the
// supplementary review for ids the plan added).
func TestApprovedHAPoolCopy(t *testing.T) {
	for _, c := range []struct{ id, got, want string }{
		{"console.app_new.ha.label", haCopyLabel, "High availability"},
		{"console.app_new.ha.explainer", haCopyExplainer, "Keeps a second server in this region ready to take over this app. During releases and server maintenance most requests wait a few seconds instead of failing. If a server fails without warning, the app can be unavailable for up to 15 minutes while another server takes over."},
		{"console.app_new.ha.docs_link", haCopyDocsLink, "What high availability covers"},
		{"console.app_settings.ha.status", haCopyStatus, "High availability is on in %s."},
		{"console.refusal.ha_not_allowed", haCopyNotAllowed, "high availability isn't available for this account yet."},
		{"console.refusal.ha_region", haCopyRegion, "high availability isn't available in %s."},
		{"console.refusal.ha_needs_region", haCopyNeedsRegion, "choose a region to turn on high availability."},
		{"console.refusal.ha_region_locked", haCopyRegionLocked, "this app has high availability on, so its region can't be changed."},
		{"console.refusal.ha_pool_mismatch", haCopyPoolMismatch, "this app's instance setup doesn't match its high availability setting. Contact support."},
		{"console.refusal.ha_swap_concurrency", haCopySwapConcurrency, "apps with high availability on swap one instance at a time."},
	} {
		if c.got != c.want {
			t.Errorf("%s = %q, want the approved %q", c.id, c.got, c.want)
		}
		if strings.ContainsAny(c.got, "\u2014\u2013") {
			t.Errorf("%s carries an em or en dash", c.id)
		}
	}
	for _, c := range []struct{ id, s string }{
		{"console.app_settings.ha.status", haCopyStatus},
		{"console.refusal.ha_region", haCopyRegion},
	} {
		if n := strings.Count(c.s, "%s"); n != 1 {
			t.Errorf("%s has %d %%s, want exactly 1", c.id, n)
		}
	}
}

// TestNoCopyPendingStrings fails while any console source, template or
// root-package (non-test) file still carries a COPY-PENDING placeholder.
func TestNoCopyPendingStrings(t *testing.T) {
	var files []string
	for _, pat := range []string{"*.go", "templates/*.html", "../../*.go"} {
		m, err := filepath.Glob(pat)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, m...)
	}
	if len(files) < 10 {
		t.Fatalf("found only %d files; the walk is broken", len(files))
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "COPY-PENDING:") {
			t.Errorf("%s still holds a COPY-PENDING placeholder", f)
		}
	}
}
