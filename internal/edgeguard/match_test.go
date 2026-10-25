package edgeguard

import (
	"path"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/reqrec"
)

type checkCase struct {
	path, rawQuery, wantID string
}

func runCases(t *testing.T, cases []checkCase) {
	t.Helper()
	for _, c := range cases {
		hit, ok := Check(c.path, c.rawQuery)
		switch {
		case c.wantID == "" && ok:
			t.Errorf("Check(%q, %q) = %s (fragment %q), want no match", c.path, c.rawQuery, hit.Rule.ID, hit.Fragment)
		case c.wantID != "" && !ok:
			t.Errorf("Check(%q, %q) = no match, want %s", c.path, c.rawQuery, c.wantID)
		case c.wantID != "" && hit.Rule.ID != c.wantID:
			t.Errorf("Check(%q, %q) = %s, want %s", c.path, c.rawQuery, hit.Rule.ID, c.wantID)
		}
	}
}

func TestCheckHardTier(t *testing.T) {
	runCases(t, []checkCase{
		{"/.env", "", "hard.secrets.env"},
		{"/backend/.env", "", "hard.secrets.env"},
		{"/.env.local", "", "hard.secrets.env-variant"},
		{"/.env.production", "", "hard.secrets.env-variant"},
		{"/.git/config", "", "hard.secrets.git"},
		{"/.git/HEAD", "", "hard.secrets.git"},
		{"/.git-credentials", "", "hard.secrets.git-credentials"},
		{"/.aws/credentials", "", "hard.secrets.aws"},
		{"/.docker/config.json", "", "hard.secrets.docker"},
		{"/credentials.json", "", "hard.keys.credentials-json"},
		{"/gcp-credentials.json", "", "hard.keys.gcp-credentials"},
		{"/firebase-adminsdk.json", "", "hard.keys.firebase-admin"},
		{"/firebase-adminsdk-x1y2.json", "", "hard.keys.firebase-admin"},
		{"/@fs/.env", "", "hard.traversal.vite-fs"},
		// proc-self precedes vite-fs in the catalogue, and the first rule in
		// file order wins, so this is not vite-fs.
		{"/@fs/proc/self/environ", "", "hard.traversal.proc-self"},
		{"/x/proc/self/environ", "", "hard.traversal.proc-self"},
		{"/static/../.env", "", "hard.traversal.dotdot"},
		{"/db.sql", "", "hard.dumps.db-sql"},
		{"/index.php.save", "", "hard.source.php-save"},
		{"/index.php~", "", "hard.source.php-tilde"},
		{"/home/.ssh/id_rsa", "", "hard.secrets.ssh"},
		{"/id_ed25519", "", "hard.keys.id-ed25519"},
	})
}

func TestCheckProbeTier(t *testing.T) {
	runCases(t, []checkCase{
		{"/wp-login.php", "", "probe.wordpress.wp-login"},
		{"/xmlrpc.php", "", "probe.wordpress.xmlrpc"},
		{"/blog/wp-json/wp/v2/users", "", "probe.wordpress.blog-wp-json"},
		{"/wp-admin/install.php", "", "probe.wordpress.wp-admin"},
		{"/info.php", "", "probe.php.php"},
		{"/_profiler/phpinfo", "", "probe.phpframework.profiler-phpinfo"},
		{"/vendor/phpunit/phpunit/src/Util/PHP/eval-stdin.php", "", "probe.phpframework.phpunit"},
		{"/_ignition/execute-solution", "", "probe.phpframework.ignition"},
		{"/vendor/composer/installed.json", "", "probe.phpframework.composer-json"},
		{"/", `s=/index/\think\app/invokefunction`, "probe.phpframework.thinkphp"},
		{"/phpmyadmin/index.php", "", "probe.phpmyadmin.phpmyadmin"},
		{"/pma/", "", "probe.phpmyadmin.pma"},
		{"/actuator/env", "", "probe.java.actuator"},
		{"/login.action", "", "probe.java.action"},
		{"/index.jsp", "", "probe.java.jsp"},
		{"/cgi-bin/luci", "", "probe.cgi.cgi-bin"},
		{"/HNAP1", "", "probe.cgi.hnap1"},
		{"/GponForm/diag_Form", "", "probe.cgi.gponform"},
		{"/server-status", "", "probe.status.server-status"},
		{"/latest/meta-data/iam/", "", "probe.metadata.meta-data"},
		{"/Dockerfile", "", "probe.devconfig.dockerfile"},
		{"/.gitlab-ci.yml", "", "probe.devconfig.gitlab-ci"},
		{"/backup/site.sql", "", "probe.dumps.sql"},
		{"/data/app.sqlite", "", "probe.dumps.sqlite"},
		{"/admin", "", "probe.admin.admin"},
		{"/administrator/", "", "probe.admin.administrator"},
	})
}

func TestCheckEncodingTricks(t *testing.T) {
	runCases(t, []checkCase{
		{"/.ENV", "", "hard.secrets.env"},
		{"/.Git/config", "", "hard.secrets.git"},
		{"/%2eenv", "", "hard.secrets.env"},
		{"/static/%2e%2e/.env", "", "hard.traversal.dotdot"},
		{`/static/..\.env`, "", "hard.traversal.dotdot"},
		{"/x/..;/.env", "", "hard.traversal.dotdot"},
		{"/.env;x=1", "", "hard.secrets.env"},
		{"//.env", "", "hard.secrets.env"},
		{"/./.git/config", "", "hard.secrets.git"},
		{"/a;b=c/.git/config", "", "hard.secrets.git"},
		{"/%2E%2Egit/x", "", ""},
		{"/bad%zz/.env", "", "hard.secrets.env"},
		// One invalid escape does not stop the valid ones being decoded.
		{"/%zz/%2eenv", "", "hard.secrets.env"},
		{"/%/%2e%2e/%2Egit", "", "hard.traversal.dotdot"},
		{"/100%/%2egit/config", "", "hard.secrets.git"},
		{"/%2", "", ""},
		// Decoding happens once: %252e is a literal "%2e", not a dot.
		{"/%252eenv", "", ""},
	})
}

func TestCheckWellKnownExempt(t *testing.T) {
	runCases(t, []checkCase{
		{"/.well-known/acme-challenge/abc", "", ""},
		{"/.well-known/security.txt", "", ""},
		{"/.well-known/.env", "", ""},
		{"/.well-known/../.env", "", "hard.traversal.dotdot"},
		// The exemption covers query rules as well as path rules.
		{"/.well-known/x", `s=/index/\think`, ""},
		{"/.well-known", `s=/index/\think`, ""},
		{"/%2ewell-known/x", `s=/index/\think`, ""},
		{"/x", `s=/index/\think`, "probe.phpframework.thinkphp"},
	})
}

func TestCheckQueryParamBoundary(t *testing.T) {
	runCases(t, []checkCase{
		{"/", `s=/index/\think`, "probe.phpframework.thinkphp"},
		// url.ParseQuery decodes names as well as values, so a name spelled
		// with escapes is the same parameter.
		{"/", `%73=%2Findex%2F%5Cthink`, "probe.phpframework.thinkphp"},
		{"/", `a=1&%73=%2Findex%2F%5Cthink&b=2`, "probe.phpframework.thinkphp"},
		{"/", `utm_source=x%20y&%73=/index/\think`, "probe.phpframework.thinkphp"},
		{"/", `%53=%2Findex%2F%5Cthink`, ""},
		{"/", `%78s=%2Findex%2F%5Cthink`, ""},
		{"/", `a=%73&b=/index/\think`, ""},
		{"/", `a=1&s=/index/\think`, "probe.phpframework.thinkphp"},
		{"/", `a=1&S=/index/\think`, ""},
		{"/", `xs=/index/\think`, ""},
		{"/", `a=1&xs=/index/\think`, ""},
		{"/", `a=s=/index/\think`, ""},
		{"/", `a=1;s=/index/\think`, ""},
	})
}

// withCatalogue swaps the package's catalogue for the given text, built
// through the same parser and index builder as the real one.
func withCatalogue(t *testing.T, text string) {
	t.Helper()
	rs, _, err := parseCatalogue([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	ix, err := buildIndex(rs)
	if err != nil {
		t.Fatal(err)
	}
	oldRules, oldIdx := rules, idx
	rules, idx = rs, ix
	t.Cleanup(func() { rules, idx = oldRules, oldIdx })
}

// A rule outside the requested tier must not end the search for one inside
// it, even when both share a first segment.
func TestCheckTierSharedPrefixSegment(t *testing.T) {
	withCatalogue(t, "# version 1\n"+
		"hard   g one prefix  /a    watch\n"+
		"probe  g two prefix  /a/b  watch\n")
	if h, ok := CheckTier("/a/b", "", reqrec.TierProbe); !ok || h.Rule.ID != "probe.g.two" {
		t.Errorf("probe check = %v, %v; want probe.g.two", h, ok)
	}
	if h, ok := CheckTier("/a/b", "", reqrec.TierHard); !ok || h.Rule.ID != "hard.g.one" {
		t.Errorf("hard check = %v, %v; want hard.g.one", h, ok)
	}
	if h, ok := Check("/a/b", ""); !ok || h.Rule.ID != "hard.g.one" {
		t.Errorf("Check = %v, %v; want hard.g.one", h, ok)
	}
}

func TestCheckMisfireCorpus(t *testing.T) {
	var cases []checkCase
	for _, p := range []string{
		"/help/vat-in-the-european-union",
		"/docs/display-a-selection-of-tickets",
		"/docs/update-the-widget-from-version-1",
		"/en/articles/how-do-i-delete-a-hub",
		"/help/export-attendees-from-all-events",
		"/docs/embeddable-javascript-widget",
		"/assets/admin/application-3f2a9c.js",
		"/favicon-admin-32.png",
		"/help/the-admin-pane",
		"/wp-content/uploads/2024/05/logo.png",
		"/uploads/PMA_FULL_LOGO.png",
		"/img/photo..jpg",
		`/en/articles/"https:/x.example"`,
		"/api/union/members",
		"/env",
		"/environment",
		"/blog/.envoy",
		"/docs/index.php-guide",
		"/products/admin-chair",
		"/static/app.min.js",
		"/todo",
		"/telescopes",
	} {
		cases = append(cases, checkCase{p, "", ""})
	}
	for _, q := range []string{
		"redirect_uri=https://example.com/cb",
		"sig=ZXZhbCBkcm9wIHVuaW9u",
		"s=search+terms",
	} {
		cases = append(cases, checkCase{"/", q, ""})
	}
	runCases(t, cases)
}

// Two kinds can both match one request, and a linear scan in file order picks
// the earlier rule. The indexes must agree, whichever kind found it first.
func TestCheckFileOrderAcrossKinds(t *testing.T) {
	runCases(t, []checkCase{
		// vite-fs (segment) is listed before env (segment) and before
		// php-save (ext).
		{"/@fs/.env", "", "hard.traversal.vite-fs"},
		{"/@fs/index.php.save", "", "hard.traversal.vite-fs"},
		// env (segment) is listed before db-sql (exact).
		{"/.env/db.sql", "", "hard.secrets.env"},
		// A hard rule beats a probe rule even when the probe rule is an
		// exact match on the whole path.
		{"/.git/wp-login.php", "", "hard.secrets.git"},
		// wp-login (exact) is listed before php (ext).
		{"/wp-login.php", "", "probe.wordpress.wp-login"},
		// A query parameter rule loses to an earlier path rule and beats a
		// later one.
		{"/wp-admin/x", `s=/index/\think`, "probe.wordpress.wp-admin"},
		{"/admin", `s=/index/\think`, "probe.phpframework.thinkphp"},
	})
}

func TestCheckFragments(t *testing.T) {
	cases := []struct {
		path, rawQuery, fragment string
		fromQuery                bool
		queryName                string
	}{
		// A fragment is in the request's own spelling, never the folded
		// text the rules compare.
		{"/a/.ENV", "", ".ENV", false, ""},
		{"/a/.env.local", "", ".env.local", false, ""},
		{"/a/.Env.Local", "", ".Env.Local", false, ""},
		{"/static/../.env", "", "..", false, ""},
		{"/static/../.ENV", "", "..", false, ""},
		// A prefix rule's fragment is the pattern's span and nothing under
		// it: what follows /wp-admin is the request's own, and may be a
		// token.
		{"/pma/", "", "/pma", false, ""},
		{"/wp-admin/x/", "", "/wp-admin", false, ""},
		{"/WP-Admin/AbCd12_EfGh34_IjKl56_MnOp78", "", "/WP-Admin", false, ""},
		{`\WP-Admin\AbCd12`, "", "/WP-Admin", false, ""},
		{"//WP-Admin/./x", "", "/WP-Admin", false, ""},
		{"/Blog/WP-Json/wp/v2/users", "", "/Blog/WP-Json", false, ""},
		// A segseq rule's fragment is its run of segments.
		{"/x/proc/self/environ", "", "proc/self", false, ""},
		{"/X/Proc/Self/Environ", "", "Proc/Self", false, ""},
		{"/WP-Login.php", "", "/WP-Login.php", false, ""},
		{"/a/b/info.php", "", "info.php", false, ""},
		{"/a/B/Info.PHP", "", "Info.PHP", false, ""},
		{"/a;x=1/.ENV;y=2", "", ".ENV", false, ""},
		// The decoded form's spelling, when that is the form that matched.
		{"/%2EEnv", "", ".Env", false, ""},
		{"/a/%2EGit/config", "", ".Git", false, ""},
		{"/", `a=1&s=%2Findex%2F%5CThink%5Capp`, `/index/\Think\app`, true, "s"},
		{"/", `a=1&%73=%2Findex%2F%5CThink%5Capp`, `/index/\Think\app`, true, "s"},
	}
	for _, c := range cases {
		hit, ok := Check(c.path, c.rawQuery)
		if !ok {
			t.Errorf("Check(%q, %q) = no match", c.path, c.rawQuery)
			continue
		}
		if hit.Fragment != c.fragment || hit.FromQuery != c.fromQuery || hit.QueryName != c.queryName {
			t.Errorf("Check(%q, %q) = fragment %q, fromQuery %v, name %q; want %q, %v, %q",
				c.path, c.rawQuery, hit.Fragment, hit.FromQuery, hit.QueryName, c.fragment, c.fromQuery, c.queryName)
		}
	}
}

// spell must line up byte for byte with the folded, cleaned text scanPath
// compares, or a fragment would be cut from the wrong place.
func TestSpellLinesUpWithFold(t *testing.T) {
	for _, p := range []string{
		"", "/", "x", "/A/B/C", `\A\..\B`, "/a;X=1/B;y/.ENV", "//A/./B/../C/", "/Ä/.ENV",
		"/%2E%2E/X", "/A;b/;c/D;", `/x/..;\.Git`, "/ABC/./../../D",
	} {
		c := fold(p)
		if strings.IndexByte(c, ';') >= 0 {
			c = stripParams(c)
		}
		if c == "" || c[0] != '/' {
			c = "/" + c
		}
		c = path.Clean(c)
		if got := spell(p); fold(got) != c {
			t.Errorf("spell(%q) = %q, folds to %q; want %q", p, got, fold(got), c)
		}
	}
}

func TestCheckTier(t *testing.T) {
	if _, ok := CheckTier("/.env", "", reqrec.TierProbe); ok {
		t.Error("probe-only check matched a hard rule")
	}
	if _, ok := CheckTier("/wp-login.php", "", reqrec.TierHard); ok {
		t.Error("hard-only check matched a probe rule")
	}
	if h, ok := CheckTier("/wp-login.php", "", reqrec.TierProbe); !ok || h.Rule.ID != "probe.wordpress.wp-login" {
		t.Errorf("probe check = %v, %v", h, ok)
	}
	// The probe tier still sees the path when a hard rule hides it from Check.
	if h, ok := CheckTier("/.git/wp-login.php", "", reqrec.TierProbe); !ok || h.Rule.ID != "probe.php.php" {
		t.Errorf("probe check under a hard hit = %v, %v", h, ok)
	}
	if h, ok := CheckTier("/", `s=/index/\think`, reqrec.TierProbe); !ok || !h.FromQuery {
		t.Errorf("probe query check = %v, %v", h, ok)
	}
	if _, ok := CheckTier("/", `s=/index/\think`, reqrec.TierHard); ok {
		t.Error("hard-only check matched a probe query rule")
	}
	if _, ok := CheckTier("/.env", "", reqrec.TierAttack); ok {
		t.Error("a tier with no rules matched")
	}
}

func TestCheckLongPath(t *testing.T) {
	long := strings.Repeat("/a", 512*1024) + "/.env"
	if len(long) < 1<<20 {
		t.Fatalf("path is %d bytes", len(long))
	}
	hit, ok := Check(long, "")
	if !ok || hit.Rule.ID != "hard.secrets.env" {
		t.Fatalf("Check(long) = %v, %v", hit, ok)
	}
	if n := testing.AllocsPerRun(3, func() { Check(long, "") }); n > 4 {
		t.Fatalf("Check(long) allocates %v times, want at most 4", n)
	}
}

func TestCheckOrdinaryPathAllocs(t *testing.T) {
	for _, c := range []struct{ path, query string }{
		{"/blog/2026/10/some-article-slug", ""},
		{"/assets/app-3f2a9c.js", "v=2"},
		{"/blog/post", "utm_source=newsletter"},
		{"/blog/post", "page=2&sort=asc"},
		{"/blog/post", "session=abc"},
		// An escape in a value is ordinary, and does not send the query to
		// the parser the way an escape in a name does.
		{"/search", "q=hello%20world&page=2"},
		{"/", ""},
	} {
		if n := testing.AllocsPerRun(100, func() { Check(c.path, c.query) }); n != 0 {
			t.Errorf("Check(%q, %q) allocates %v times, want 0", c.path, c.query, n)
		}
	}
}

func BenchmarkCheckOrdinary(b *testing.B) {
	for _, c := range []struct{ name, path, query string }{
		{"article", "/blog/2026/10/some-article-slug", ""},
		{"asset", "/assets/app-3f2a9c.js", "v=2"},
	} {
		b.Run(c.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				Check(c.path, c.query)
			}
		})
	}
}
