package console

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// The guard for the identity contract (internal/identity, H4-M11).
//
// It parses Go source (go/ast, not text) and reports:
//
//   - every reference to a case-folding or case-mapping function: strings/
//     bytes EqualFold, ToLower, ToUpper, ToTitle and their Special forms,
//     strings.Title, unicode.ToLower/ToUpper/ToTitle/To/SimpleFold (which
//     also catches strings.Map(unicode.ToLower, ...)), golang.org/x/text/cases,
//     and anything named NormalizeAddress. Import aliases are resolved, a
//     call split over lines is one call, and a method value
//     (lower := strings.ToLower) is a reference like any other;
//   - every string literal in which SQL folds an address-like column:
//     lower(...)/upper(...), COLLATE NOCASE or LIKE (case-insensitive for
//     ASCII in SQLite) next to address, owner, recipient, email and the like.
//
// The scope is every package that grants or checks an identity: the console,
// cmd/console, account minting (internal/domains and the carlos CLI's
// accounts.go) and the contract itself.
//
// Each hit is keyed by file, enclosing function and the exact expression (or
// SQL line), and identityFoldExceptions lists every reviewed one WITH ITS
// COUNT and the reason it is not an identity decision. A new fold anywhere,
// including a second copy of a reviewed one or a new fold inside a function
// that already has an exception, fails; so does a stale entry.

// identityGuardScope is what the guard parses, relative to the module root:
// a directory means its non-test .go files, a file means just that file.
var identityGuardScope = []string{
	"internal/console",
	"cmd/console",
	"internal/domains",
	"internal/identity",
	"accounts.go",
}

// foldException is one reviewed fold: how many times exactly that
// expression occurs in that function, and why it is not an identity decision.
type foldException struct {
	n   int
	why string
}

// foldTargets are the functions the guard reports, by package path.
var foldTargets = map[string]map[string]bool{
	"strings": {"EqualFold": true, "ToLower": true, "ToUpper": true, "ToTitle": true,
		"ToLowerSpecial": true, "ToUpperSpecial": true, "ToTitleSpecial": true, "Title": true},
	"bytes": {"EqualFold": true, "ToLower": true, "ToUpper": true, "ToTitle": true,
		"ToLowerSpecial": true, "ToUpperSpecial": true, "ToTitleSpecial": true, "Title": true},
	"unicode": {"ToLower": true, "ToUpper": true, "ToTitle": true, "To": true, "SimpleFold": true},
}

var (
	// sqlFold is SQL that folds case. LIKE only in capitals, the way this
	// codebase writes SQL, so English prose ("looks like") is not SQL.
	sqlFold = regexp.MustCompile(`\b(?i:lower|upper)\s*\(|(?i:collate\s+nocase)|\bLIKE\b`)
	// sqlIdentityColumn is a column that may hold a person's address.
	sqlIdentityColumn = regexp.MustCompile(`\b(address|owner|recipient|email|invited_by|subject|actor|person|operator)\b`)
	spaces            = regexp.MustCompile(`\s+`)
)

// findFoldSites reports every fold in one parsed file as "fn: expression"
// keys (one per occurrence).
func findFoldSites(fset *token.FileSet, f *ast.File) []string {
	local := map[string]string{} // local import name -> path
	var sites []string
	for _, imp := range f.Imports {
		path, _ := strconv.Unquote(imp.Path.Value)
		name := path[strings.LastIndex(path, "/")+1:]
		if imp.Name != nil {
			name = imp.Name.Name
		}
		if path == "golang.org/x/text/cases" || (name == "." && foldTargets[path] != nil) {
			sites = append(sites, "<imports>: import "+path)
		}
		local[name] = path
	}
	text := func(n ast.Node) string {
		var b bytes.Buffer
		printer.Fprint(&b, fset, n)
		return spaces.ReplaceAllString(b.String(), " ")
	}
	isTarget := func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.SelectorExpr:
			if id, ok := x.X.(*ast.Ident); ok {
				if path, ok := local[id.Name]; ok && foldTargets[path][x.Sel.Name] {
					return true
				}
			}
			return x.Sel.Name == "NormalizeAddress"
		case *ast.Ident:
			return x.Name == "NormalizeAddress"
		}
		return false
	}
	inspect := func(fn string, root ast.Node) {
		var stack []ast.Node
		ast.Inspect(root, func(n ast.Node) bool {
			if n == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
				if v, err := strconv.Unquote(lit.Value); err == nil {
					for _, line := range strings.Split(v, "\n") {
						if sqlFold.MatchString(line) && sqlIdentityColumn.MatchString(line) {
							sites = append(sites, fn+": sql: "+strings.TrimSpace(spaces.ReplaceAllString(line, " ")))
						}
					}
				}
			}
			if isTarget(n) {
				// A selector inside a selector (x.NormalizeAddress's Ident) is
				// the same reference: report the outermost only.
				if _, inSel := n.(*ast.Ident); !inSel || len(stack) == 0 || !isTarget(stack[len(stack)-1]) {
					expr := n
					if len(stack) > 0 {
						if call, ok := stack[len(stack)-1].(*ast.CallExpr); ok {
							expr = call // the call it is made in, or passed to
						}
					}
					sites = append(sites, fn+": "+text(expr))
				}
			}
			stack = append(stack, n)
			return true
		})
	}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			name := d.Name.Name
			if d.Recv != nil && len(d.Recv.List) == 1 {
				recv := d.Recv.List[0].Type
				star := ""
				if s, ok := recv.(*ast.StarExpr); ok {
					recv, star = s.X, "*"
				}
				if ix, ok := recv.(*ast.IndexExpr); ok {
					recv = ix.X
				}
				if id, ok := recv.(*ast.Ident); ok {
					name = "(" + star + id.Name + ")." + name
				}
			}
			inspect(name, d)
		case *ast.GenDecl:
			if d.Tok != token.IMPORT {
				inspect("<package>", d)
			}
		}
	}
	return sites
}

// foldViolations compares counted sites ("file: fn: expr" -> n) with the
// reviewed exceptions, both ways.
func foldViolations(counted map[string]int, exceptions map[string]foldException) []string {
	var out []string
	for key, n := range counted {
		ex, ok := exceptions[key]
		switch {
		case !ok:
			out = append(out, fmt.Sprintf("unreviewed fold (x%d), outside the identity contract: use identity.Canonical/IsCanonical and ==, or review it into identityFoldExceptions with its count and reason:\n\t%q", n, key))
		case ex.n != n:
			out = append(out, fmt.Sprintf("fold count changed: %q occurs %d times, %d reviewed", key, n, ex.n))
		}
	}
	for key := range exceptions {
		if counted[key] == 0 {
			out = append(out, fmt.Sprintf("stale identityFoldExceptions entry (the fold is gone; drop it): %q", key))
		}
	}
	sort.Strings(out)
	return out
}

func TestIdentityFoldGuard(t *testing.T) {
	root := filepath.Join("..", "..")
	counted := map[string]int{}
	for _, scope := range identityGuardScope {
		files := []string{filepath.Join(root, scope)}
		if !strings.HasSuffix(scope, ".go") {
			var err error
			if files, err = filepath.Glob(filepath.Join(root, scope, "*.go")); err != nil {
				t.Fatal(err)
			}
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, file, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			rel, _ := filepath.Rel(root, file)
			for _, site := range findFoldSites(fset, f) {
				counted[filepath.ToSlash(rel)+": "+site]++
			}
		}
	}
	for _, v := range foldViolations(counted, identityFoldExceptions) {
		t.Error(v)
	}
}

// TestIdentityFoldGuardCatchesTheFamily keeps the detector honest on the
// forms a line grep misses, on a new fold inside a function that already has
// an exception, on a second copy of a reviewed fold, and on SQL.
func TestIdentityFoldGuardCatchesTheFamily(t *testing.T) {
	src := `package p

import (
	"bytes"
	str "strings"
	u "unicode"

	"example.com/domains"
)

func multiLine(grant struct{ Address string }, addr string) bool {
	return str.EqualFold(
		grant.Address,
		addr,
	)
}

func methodValue(a string) string {
	lower := str.ToLower
	return lower(a)
}

func mapped(address string) string { return str.Map(u.ToLower, address) }

func bytesFold(a, b []byte) bool { return bytes.EqualFold(a, b) }

func simple(r rune) rune { return u.SimpleFold(r) }

func normalised(owner string) string { return domains.NormalizeAddress(owner) }

type T struct{}

func (*T) method(a string) string { return str.ToLower(a) }

var pkgLevel = str.ToLower

// exempt has a reviewed token-type fold, then grows an address fold and a
// second copy of the reviewed one.
func exempt(tokenType, address string) (bool, string) {
	ok := str.EqualFold(tokenType, "bearer")
	address = str.ToLower(address)
	return ok && str.EqualFold(tokenType, "bearer"), address
}

const q1 = "SELECT role FROM memberships WHERE lower(address) = ?"
const q2 = ` + "`" + `SELECT 1 FROM invites
WHERE address = ? COLLATE NOCASE` + "`" + `
const q3 = "SELECT address FROM users WHERE address LIKE ?"
const q4 = "SELECT lower(hex(randomblob(8))) FROM apps"
`
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "p.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	counted := map[string]int{}
	for _, s := range findFoldSites(fset, f) {
		counted["p.go: "+s]++
	}
	for _, want := range []string{
		"p.go: multiLine: str.EqualFold( grant.Address, addr, )",
		"p.go: methodValue: str.ToLower",
		"p.go: mapped: str.Map(u.ToLower, address)",
		"p.go: bytesFold: bytes.EqualFold(a, b)",
		"p.go: simple: u.SimpleFold(r)",
		"p.go: normalised: domains.NormalizeAddress(owner)",
		"p.go: (*T).method: str.ToLower(a)",
		"p.go: <package>: str.ToLower",
		"p.go: exempt: str.ToLower(address)",
		"p.go: <package>: sql: SELECT role FROM memberships WHERE lower(address) = ?",
		"p.go: <package>: sql: WHERE address = ? COLLATE NOCASE",
		"p.go: <package>: sql: SELECT address FROM users WHERE address LIKE ?",
	} {
		if counted[want] == 0 {
			t.Errorf("guard misses %q (found %v)", want, counted)
		}
	}
	if counted["p.go: <package>: sql: SELECT lower(hex(randomblob(8))) FROM apps"] != 0 {
		t.Error("guard flags SQL that folds no address-like column")
	}

	// The exempt function, reviewed with ONE token-type fold: the new address
	// fold and the second copy must both fail.
	v := foldViolations(map[string]int{
		"p.go: exempt: str.EqualFold(tokenType, \"bearer\")": counted["p.go: exempt: str.EqualFold(tokenType, \"bearer\")"],
		"p.go: exempt: str.ToLower(address)":                 counted["p.go: exempt: str.ToLower(address)"],
	}, map[string]foldException{
		"p.go: exempt: str.EqualFold(tokenType, \"bearer\")": {1, "a token type"},
	})
	joined := strings.Join(v, "\n")
	if !strings.Contains(joined, "unreviewed fold") || !strings.Contains(joined, "str.ToLower(address)") {
		t.Errorf("a new fold inside an exempt function passed: %v", v)
	}
	if !strings.Contains(joined, "occurs 2 times, 1 reviewed") {
		t.Errorf("a second copy of a reviewed fold passed: %v", v)
	}

	dot, err := parser.ParseFile(fset, "d.go", "package p\n\nimport . \"strings\"\n\nvar x = ToLower(\"A\")\n", 0)
	if err != nil {
		t.Fatal(err)
	}
	if sites := findFoldSites(fset, dot); len(sites) == 0 {
		t.Error("guard misses a dot import of strings")
	}
}

// The reasons, one per kind of non-identity fold.
const (
	whySQLWords       = "SQL keywords and identifiers in the claim gate's schema check"
	whySVG            = "SVG element and attribute names in an uploaded logo check"
	whyHost           = "a DNS name or host (case-insensitive by RFC 4343); not a person's identity"
	whyURL            = "a URL path or scheme check"
	whySeedMarkerP3   = "a bookkeeping key recording that an operator's alert rules were seeded; grants nothing. P3 follow-up: fold-equivalent legacy addresses share one key and can suppress each other's seeding"
	whySearch         = "a case-insensitive search filter over rows the viewer can already see; grants nothing"
	whyUserCode       = "a device-login user code's alphabet normalisation"
	whyDigest         = "a hex digest, cursor or code shape check; not an identity"
	whyConfig         = "a region, account sqid or environment value from configuration; not a person"
	whyBillingNote    = "a word in an operator's billing note"
	whyHTTP           = "an HTTP header token or media type (case-insensitive by RFC 9110)"
	whyCountry        = "an ISO country code"
	whyCurrency       = "an ISO currency code"
	whyAccountName    = "an account NAME among accounts the caller already holds; membership is checked on the resolved account, and no principal is compared"
	whyAppName        = "an app or canary name (a lower-case slug); not a person"
	whyEnvName        = "an environment variable name built from a region code"
	whyDisplay        = "display text: changes the case of a word in a sentence"
	whyMailDomain     = "the DOMAIN half of a sender address, matched against verified sending domains (DNS is case-insensitive)"
	whyFromAddress    = "the console's own configured From address for its outgoing mail; names no principal and grants nothing"
	whyAppMailFilter  = "a recipient filter over one app's own mail events, after that app's authorisation; grants nothing"
	whyOperatorSearch = "the operator-only people search (LIKE is the search, not a match); grants nothing"
	whySortOrder      = "the display order of a list of the viewer's own accounts; compares nothing and grants nothing"
	whyOwnerField     = "matches JSON member names as encoding/json does to reject duplicate fleet history fields without comparing identity values"
	whyProtected      = "the private list of accounts and people a moderator credential may not stop; a fold can only protect more, and grants nothing"
	whyRegionPick     = "a region's code or display name, picking which rows of an operator-only report to show; names no principal and grants nothing"
	whyJSONField      = "a JSON field name in an untrusted fleet chunk, matched regardless of case as encoding/json matches it, so the strict reader counts what the decoder will build (#1716); not an identity"
)

// identityFoldExceptions is every reviewed fold: "file: function: expression"
// (or "...: sql: line"), how many times it occurs there, and why it is not an
// identity decision.
var identityFoldExceptions = map[string]foldException{
	"internal/console/opactions_confirm.go: (*Server).confirmHosts: strings.ToLower(rt.Host)":                                                                {1, whyHost},
	"internal/console/opactions_confirm.go: (*Server).confirmHosts: strings.ToLower(strings.TrimSpace(s.cfg.AppsDomain))":                                    {1, whyHost},
	"internal/console/opactions_hosts.go: (*Server).operatorHosts: strings.ToLower(out[i])":                                                                  {1, whyHost},
	"internal/console/opactions_hosts.go: (*Server).operatorHosts: strings.ToLower(strings.TrimSpace(s.cfg.AppsDomain))":                                     {1, whyHost},
	"internal/console/opactions_policy.go: (*ModeratorPolicy).protects: strings.EqualFold(strings.TrimSpace(y), x)":                                          {1, whyProtected},
	"internal/console/apisystemhareadiness.go: (*systemHAReadinessView).keepRegion: strings.EqualFold(g.Region, want)":                                       {1, whyRegionPick},
	"internal/console/apisystemhareadiness.go: (*systemHAReadinessView).keepRegion: strings.EqualFold(g.Name, want)":                                         {1, whyRegionPick},
	"internal/console/fleetmetrics.go: fleetChunkTokens: strings.EqualFold(key, \"samples\")":                                                                {1, whyJSONField},
	"internal/console/fleetmetrics.go: sampleTokens: strings.EqualFold(key, \"at\")":                                                                         {1, whyJSONField},
	"internal/console/fleetmetrics.go: sampleTokens: strings.EqualFold(key, \"units\")":                                                                      {1, whyJSONField},
	"accounts.go: pickAccount: strings.EqualFold(a.Name, want)":                                                                                              {1, whyAccountName},
	"cmd/console/main.go: appRegionsSwitch: strings.EqualFold(strings.TrimSpace(v), \"on\")":                                                                 {1, whyConfig},
	"cmd/console/main.go: appsDomain: strings.ToLower(strings.TrimSpace(os.Getenv(\"PLATFORM_APPS_DOMAIN\")))":                                               {1, whyHost},
	"cmd/console/main.go: denyDomains: strings.ToLower(strings.TrimSpace(d))":                                                                                {1, whyHost},
	"cmd/console/main.go: haPoolAccounts: strings.ToLower(strings.TrimSpace(a))":                                                                             {1, whyConfig},
	"cmd/console/main.go: mailDeployment: strings.ToLower(strings.TrimSpace(os.Getenv(\"CARLOS_MAIL_PLATFORM_SUFFIX\")))":                                    {1, whyHost},
	"cmd/console/main.go: platformDomain: strings.ToLower(strings.TrimSpace(os.Getenv(\"CARLOS_PLATFORM_DOMAIN\")))":                                         {1, whyHost},
	"cmd/console/main.go: relayRegions: strings.ToLower(strings.TrimSpace(r))":                                                                               {1, whyConfig},
	"cmd/console/main.go: sidecarAccounts: strings.ToLower(strings.TrimSpace(a))":                                                                            {1, whyConfig},
	"cmd/console/main.go: tunnelHostFrom: strings.ToLower(strings.TrimSpace(getenv(\"CARLOS_TUNNEL_HOST\")))":                                                {1, whyHost},
	"internal/console/accountdomains.go: (*Server).accountDomain: strings.ToLower(strings.TrimSpace(domain))":                                                {1, whyHost},
	"internal/console/accountdomains.go: (*Server).domainCardAddresses: strings.ToLower(c.Host)":                                                             {1, whyHost},
	"internal/console/accountdomains.go: (*Server).domainCardAddresses: strings.ToLower(dv.Domain)":                                                          {1, whyHost},
	"internal/console/accountdomains.go: (*Server).domainCardRecords: strings.ToLower(purchases[i].Domain)":                                                  {1, whyHost},
	"internal/console/accountdomains.go: (*Server).domainCardRecords: strings.ToLower(regs[i].Domain)":                                                       {1, whyHost},
	"internal/console/accountdomains.go: (*Server).domainCardsUnread: strings.ToLower(u.Host)":                                                               {1, whyHost},
	"internal/console/accountdomains.go: domainCardKey: strings.ToLower(host)":                                                                               {1, whyHost},
	"internal/console/accountdomainspage.go: domainRegistrable: strings.ToLower(strings.TrimSpace(seg))":                                                     {1, whyHost},
	"internal/console/accountplans.go: disabledColumn: strings.ToLower(strings.TrimSpace(h))":                                                                {1, whyHost},
	"internal/console/alertdial.go: numericLastLabel: strings.ToLower(last)":                                                                                 {1, whyHost},
	"internal/console/alertdial.go: validConnectorURL: strings.ToLower(host)":                                                                                {1, whyHost},
	"internal/console/alertengine_pass.go: alertMidSentence: unicode.ToLower(r)":                                                                             {1, whyDisplay},
	"internal/console/alertnotify.go: (alertTestFailure).Reason: unicode.ToLower(c)":                                                                         {1, whyDisplay},
	"internal/console/alertpages.go: (*Server).alertDoorForm: strings.ToLower(r.Header.Get(\"Content-Type\"))":                                               {1, whyHTTP},
	"internal/console/alertstore.go: alertSeededMarker: strings.ToLower(strings.TrimSpace(addr))":                                                            {1, whySeedMarkerP3},
	"internal/console/analyticsdisplay.go: countryFlag: strings.ToUpper(code)":                                                                               {1, whyCountry},
	"internal/console/analyticsdisplay.go: countryName: strings.ToUpper(code)":                                                                               {1, whyCountry},
	"internal/console/apex.go: (*Server).apexHost: strings.ToLower(strings.TrimSpace(s.cfg.AppsDomain))":                                                     {1, whyHost},
	"internal/console/apex.go: (*Server).apexSquats: strings.ToLower(strings.TrimSpace(s.cfg.AppsDomain))":                                                   {1, whyHost},
	"internal/console/apibilling.go: (*Server).closeUnresolvedOpLocked: strings.ToLower(strings.TrimSpace(note))":                                            {1, whyBillingNote},
	"internal/console/apiconfig.go: configIfVersionMember: strings.EqualFold(name, \"if_version\")":                                                          {1, whyHTTP},
	"internal/console/apiconfig.go: readConfigPutBody: strings.ToLower(ct)":                                                                                  {1, whyHTTP},
	"internal/console/apidbforward.go: readDBReadBody: strings.ToLower(ct)":                                                                                  {1, whyHTTP},
	"internal/console/apidemo.go: (*Server).handleDemoPublish: strings.EqualFold(parts[0], \"Bearer\")":                                                      {1, whyHTTP},
	"internal/console/apidemo.go: validateDemoConfig: strings.ToLower(cfg.AppsDomain)":                                                                       {1, whyHost},
	"internal/console/apidemo.go: validateDemoConfig: strings.ToLower(origin.Hostname())":                                                                    {1, whyHost},
	"internal/console/apidomaincert.go: (*Server).certWildcardCovered: strings.ToLower(strings.TrimSuffix(s.cfg.AppsDomain, \".\"))":                         {1, whyHost},
	"internal/console/apidomaincert.go: exactSAN: strings.EqualFold(strings.TrimSuffix(n, \".\"), host)":                                                     {1, whyHost},
	"internal/console/apidomains.go: (*Server).consoleHosts: strings.ToLower(u.Hostname())":                                                                  {1, whyHost},
	"internal/console/apidomains.go: (*Server).delegationCNAMEDelegated: strings.EqualFold(strings.TrimSuffix(got, \".\"), strings.TrimSuffix(want, \".\"))": {1, whyHost},
	"internal/console/apidomains.go: (*Server).denyEntries: strings.ToLower(strings.TrimSpace(entry))":                                                       {1, whyHost},
	"internal/console/apidomains.go: (*Server).denyEntries: strings.ToLower(strings.TrimSpace(s.cfg.AppsDomain))":                                            {1, whyHost},
	"internal/console/apidomains.go: (*Server).handleAPIDomainAttach: strings.ToLower(strings.TrimSpace(in.Route))":                                          {2, whyHost},
	"internal/console/apidomains.go: (*Server).reservedDomainsWith: strings.ToLower(strings.TrimSpace(s.cfg.AppsDomain))":                                    {1, whyHost},
	"internal/console/apidomains.go: (*Server).resolveAliasRoute: strings.ToLower(strings.TrimSpace(want))":                                                  {1, whyHost},
	"internal/console/apimail.go: (*Server).handleAPIEmailDomainEnsure: strings.ToLower(strings.TrimSpace(req.Domain))":                                      {1, whyHost},
	"internal/console/apimail.go: (*Server).handleAPIEmailDomainRemove: strings.ToLower(strings.TrimSpace(r.PathValue(\"domain\")))":                         {1, whyHost},
	"internal/console/apimail.go: (*Server).handleAPIEmailDomainVerify: strings.ToLower(strings.TrimSpace(r.PathValue(\"domain\")))":                         {1, whyHost},
	"internal/console/apipdf.go: (*Server).handleAPIPDF: strings.ToLower(name)":                                                                              {1, whyURL},
	"internal/console/apiplacements.go: (*Server).placementsBindings: strings.ToLower(given)":                                                                {1, whyConfig},
	"internal/console/apipolicy.go: (*Server).applyPolicyChange: strings.ToLower(req.Size.Host)":                                                             {1, whyHost},
	"internal/console/apipolicy.go: policyAuditDetail: strings.ToLower(req.Size.Host)":                                                                       {1, whyHost},
	"internal/console/apiservices.go: serviceHandleOf: strings.ToLower(seg)":                                                                                 {1, whyAppName},
	"internal/console/apistoreuploads.go: uploadsOrigin: strings.ToLower(raw)":                                                                               {1, whyHost},
	"internal/console/apisubmission.go: (*Server).submissionFromRefusal: strings.ToLower(from[strings.LastIndexByte(from, '@')+1:])":                         {1, whyMailDomain},
	"internal/console/apisubmission.go: (*Server).submissionPreconditions: strings.ToLower(d)":                                                               {1, whyMailDomain},
	"internal/console/apisubmission.go: (*Server).submissionPreconditions: strings.ToLower(from[strings.LastIndexByte(from, '@')+1:])":                       {1, whyMailDomain},
	"internal/console/apisystemupdate.go: (*Server).bootstrapState: strings.EqualFold(got, art.SHA256)":                                                      {1, whyDigest},
	"internal/console/appdomains.go: (*Server).handleAppDomainAttach: strings.ToLower(strings.TrimSpace(r.FormValue(\"host\")))":                             {1, whyHost},
	"internal/console/appdomains.go: (*Server).handleAppDomainDetach: strings.ToLower(strings.TrimSpace(r.FormValue(\"confirm\")))":                          {1, whyHost},
	"internal/console/appdomains.go: (*Server).handleAppDomainDetach: strings.ToLower(strings.TrimSpace(r.FormValue(\"host\")))":                             {1, whyHost},
	"internal/console/appframe.go: (*appFrames).clearAccount: strings.EqualFold(sl.name, seg)":                                                               {1, whyAccountName},
	"internal/console/applist.go: appFilter: strings.ToLower(strings.TrimSpace(q))":                                                                          {1, whySearch},
	"internal/console/applist.go: filterApps: strings.ToLower(r.App)":                                                                                        {1, whySearch},
	"internal/console/applist.go: filterApps: strings.ToLower(r.URL)":                                                                                        {1, whySearch},
	"internal/console/appregionset.go: sentenceCase: strings.ToUpper(msg[:1])":                                                                               {1, whyDisplay},
	"internal/console/appstate.go: stepName: strings.ToUpper(ch[:1])":                                                                                        {1, whyDisplay},
	"internal/console/appsettings.go: (*Server).assembleSettings: strings.ToLower(sv.Domains[i].Domain)":                                                     {1, whyHost},
	"internal/console/appsettings.go: (*Server).settingsDomains: strings.ToLower(c.Host)":                                                                    {1, whyHost},
	"internal/console/appsettings.go: (*Server).settingsDomains: strings.ToLower(d.Domain)":                                                                  {1, whyHost},
	"internal/console/archgraph.go: machineFor: strings.EqualFold(r.Name, label)":                                                                            {1, whyHost},
	"internal/console/authcli.go: bearer: strings.EqualFold(h[:7], \"bearer \")":                                                                             {1, whyHTTP},
	"internal/console/authcli.go: jsonContentType: strings.ToLower(ct)":                                                                                      {1, whyHTTP},
	"internal/console/authstore.go: NormalizeUserCode: strings.ToUpper(strings.TrimSpace(in))":                                                               {1, whyUserCode},
	"internal/console/billingpage.go: (*Server).billingBuy: strings.ToUpper(b.Currency)":                                                                     {1, whyCurrency},
	"internal/console/billingpage.go: (*Server).billingBuy: strings.ToUpper(c)":                                                                              {1, whyCurrency},
	"internal/console/billingpage.go: (*Server).billingViewFor: strings.ToUpper(b.Currency)":                                                                 {1, whyCurrency},
	"internal/console/billingpage.go: currencyQuery: strings.ToLower(raw)":                                                                                   {1, whyCurrency},
	"internal/console/billingpayments_store.go: matchPayment: strings.EqualFold(currency, p.Currency)":                                                       {1, whyCurrency},
	"internal/console/billingrevenue.go: (*Store).BillingFacts: strings.ToLower(f.Currency)":                                                                 {1, whyCurrency},
	"internal/console/claim_backends.go: (backendGuard).domainMembers: strings.ToLower(name)":                                                                {1, whyHost},
	"internal/console/claim_backends.go: (claimDNSWriter).check: strings.ToLower(r.Name)":                                                                    {1, whyHost},
	"internal/console/consolemail.go: ConsoleMailFrom: strings.ToLower(strings.TrimSpace(explicit))":                                                         {1, whyFromAddress},
	"internal/console/delivery.go: domainOf: strings.ToLower(addr[i+1:])":                                                                                    {1, whyMailDomain},
	"internal/console/demo_domains.go: (*Server).demoDomainReserved: strings.ToLower(host)":                                                                  {1, whyHost},
	"internal/console/demo_reports.go: demoReportCursor: strings.ToLower(id)":                                                                                {1, whyDigest},
	"internal/console/demo_serving.go: demoExactHost: strings.ToLower(host)":                                                                                 {1, whyHost},
	"internal/console/dnsds.go: (*Server).lookupDomainNS: strings.ToLower(strings.TrimSpace(r.Host))":                                                        {1, whyHost},
	"internal/console/dnsds.go: dsAnswer: strings.EqualFold(a.Name.String(), q.Name.String())":                                                               {1, whyHost},
	"internal/console/dnsds.go: dsAnswer: strings.EqualFold(qs[0].Name.String(), q.Name.String())":                                                           {1, whyHost},
	"internal/console/domaincatchall.go: (*Server).catchallParentRefused: strings.ToLower(strings.TrimSpace(entry))":                                         {1, whyHost},
	"internal/console/domaincheck.go: (*Server).checkClaims: strings.ToLower(c.Host)":                                                                        {1, whyHost},
	"internal/console/domaincheck.go: (*Server).settingsDomainCheck: strings.ToLower(d.Domain)":                                                              {2, whyHost},
	"internal/console/domainpoint.go: normalizePointDomain: strings.ToLower(strings.TrimSpace(domain))":                                                      {1, whyHost},
	"internal/console/domainpolicy.go: (*Server).directAppsDomainHost: strings.ToLower(strings.TrimSpace(s.cfg.AppsDomain))":                                 {1, whyHost},
	"internal/console/domainpolicy.go: (*Server).domainHostPolicy: strings.ToLower(strings.TrimSpace(s.cfg.AppsDomain))":                                     {1, whyHost},
	"internal/console/domainstate.go: (*Server).zoneHostedHere: strings.ToLower(strings.TrimSuffix(strings.TrimSpace(c.Host), \".\"))":                       {1, whyHost},
	"internal/console/econlistquery.go: pageEconAccounts: strings.ToLower(q.Q)":                                                                              {1, whySearch},
	"internal/console/econlistquery.go: pageEconAccounts: strings.ToLower(r.Account)":                                                                        {1, whySearch},
	"internal/console/econlistquery.go: pageEconAccounts: strings.ToLower(r.Name)":                                                                           {1, whySearch},
	"internal/console/emailsignin.go: (*Server).sameOrigin: strings.EqualFold(got.Host, want.Host)":                                                          {1, whyHost},
	"internal/console/geoipfeed.go: (*geoipFeeder).checkMaxMind: strings.ToLower(strings.TrimSpace(strings.SplitN(string(sumBody), \" \", 2)[0]))":           {1, whyDigest},
	"internal/console/homelink.go: homeLinkPublicURL: strings.ToLower(l.AppsDomain)":                                                                         {1, whyHost},
	"internal/console/keymail.go: (*Keymail).ExchangeGrant: strings.EqualFold(out.TokenType, \"bearer\")":                                                    {1, whyHTTP},
	"internal/console/keymail.go: (*Keymail).Host: strings.ToLower(u.Hostname())":                                                                            {1, whyHost},
	"internal/console/listquery.go: healthSlug: strings.ToLower(word)":                                                                                       {1, whyDisplay},
	"internal/console/mailevents.go: (*Store).MailEvents: sql: recipient = ? COLLATE NOCASE":                                                                 {1, whyAppMailFilter},
	"internal/console/mailpush.go: (*Server).mailPushURL: strings.ToLower(strings.TrimSpace(s.cfg.AppsDomain))":                                              {1, whyHost},
	"internal/console/managedapi.go: readManagedJSONLimit: strings.ToLower(ct)":                                                                              {1, whyHTTP},
	"internal/console/opbilling.go: buildOpBillingPayments: strings.ToLower(p.SettledCurrency)":                                                              {1, whyCurrency},
	"internal/console/opbilling_money.go: accountMoneyRows: strings.ToLower(p.SettledCurrency)":                                                              {1, whyCurrency},
	"internal/console/opbilling_money.go: minorText: strings.ToLower(currency)":                                                                              {1, whyCurrency},
	"internal/console/opbilling_money.go: minorText: strings.ToUpper(c)":                                                                                     {1, whyCurrency},
	"internal/console/opbilling_money.go: moneyByMonth: strings.ToLower(p.SettledCurrency)":                                                                  {1, whyCurrency},
	"internal/console/opbilling_money.go: paymentRowEUR: strings.ToLower(p.SettledCurrency)":                                                                 {1, whyCurrency},
	"internal/console/opbilling_money.go: settledEUR: strings.ToLower(currency)":                                                                             {1, whyCurrency},
	"internal/console/opbilling_overview.go: opBillingNatives: strings.ToLower(p.SettledCurrency)":                                                           {1, whyCurrency},
	"internal/console/opdirectory.go: opSearchMatches: strings.ToLower(h)":                                                                                   {1, whySearch},
	"internal/console/opdirectory.go: opSearchMatches: strings.ToLower(q)":                                                                                   {1, whySearch},
	"internal/console/oplegal.go: legalPublishedText: unicode.ToLower(r)":                                                                                    {1, whyDisplay},
	"internal/console/oplegal.go: svgFuncsOK: strings.ToLower(v)":                                                                                            {1, whySVG},
	"internal/console/oplegal.go: svgLogoOK: strings.ToLower(a.Name.Local)":                                                                                  {1, whySVG},
	"internal/console/oplegal.go: svgLogoOK: strings.ToLower(t.Name.Local)":                                                                                  {1, whySVG},
	"internal/console/opstore.go: <package>: sql: SELECT COUNT(*) FROM users WHERE address LIKE ?1 ESCAPE '\\'":                                              {1, whyOperatorSearch},
	"internal/console/opstore.go: <package>: sql: AND (?2 = '' OR address LIKE ?3 ESCAPE '\\') AND (?4 = '' OR address LIKE ?5 ESCAPE '\\')":                 {1, whyOperatorSearch},
	"internal/console/opstore.go: <package>: sql: WHERE ?1 = '' OR address LIKE ?2 ESCAPE '\\'":                                                              {1, whyOperatorSearch},
	"internal/console/perfspeed.go: consoleSpeedRoute: strings.ToUpper(pm)":                                                                                  {1, whyURL},
	"internal/console/plancaps.go: (*Server).customDomain: strings.ToLower(strings.TrimSpace(s.cfg.AppsDomain))":                                             {1, whyHost},
	"internal/console/planlapse_inventory.go: (*Server).lapseInventory: strings.ToLower(c.Host)":                                                             {1, whyHost},
	"internal/console/planlapse_inventory.go: (*Server).lapseInventory: strings.ToLower(r.Host)":                                                             {2, whyHost},
	"internal/console/planlapse_inventory.go: (*Server).lapseUnreadClaims: strings.ToLower(u.Host)":                                                          {1, whyHost},
	"internal/console/planlapse_inventory.go: lapseHosts: strings.ToLower(out[i])":                                                                           {1, whyHost},
	"internal/console/policysize.go: policySizeChecks: strings.ToLower(req.Size.Host)":                                                                       {1, whyHost},
	"internal/console/fleetsizeoverlap.go: policyClearedOverrideChecks: strings.ToLower(req.Size.Host)":                                                      {1, whyHost},
	"internal/console/regionsecrets.go: checkOwnerFields: strings.EqualFold(prev, name)":                                                                     {1, whyOwnerField},
	"internal/console/relayops.go: (*Server).relayDomain: strings.ToLower(strings.TrimSpace(s.cfg.AppsDomain))":                                              {1, whyHost},
	"internal/console/relayops.go: (*Server).relayDomain: strings.ToLower(strings.TrimSpace(s.cfg.PlatformDomain))":                                          {1, whyHost},
	"internal/console/relayops.go: (*Server).relayRegions: strings.ToLower(strings.TrimSpace(r))":                                                            {1, whyConfig},
	"internal/console/relayops.go: (*Server).relayResolveRegions: strings.ToLower(strings.TrimSpace(r))":                                                     {1, whyConfig},
	"internal/console/relayops.go: (*Server).relayRotate: strings.ToLower(strings.TrimSpace(region))":                                                        {1, whyConfig},
	"internal/console/relayops.go: relayMastersEnv: strings.ToUpper(strings.ReplaceAll(region, \"-\", \"_\"))":                                               {1, whyEnvName},
	"internal/console/resolve.go: matchAccounts: strings.EqualFold(accts[i].Name, seg)":                                                                      {1, whyAccountName},
	"internal/console/resolve.go: preferredSeg: strings.EqualFold(accts[i].Name, a.Name)":                                                                    {1, whyAccountName},
	"internal/console/resolve.go: sortAccountsByName: strings.ToLower(a.Name)":                                                                               {1, whySortOrder},
	"internal/console/resolve.go: sortAccountsByName: strings.ToLower(b.Name)":                                                                               {1, whySortOrder},
	"internal/console/signin_set.go: (*Server).signinRecordHost: strings.ToLower(strings.TrimSpace(s.cfg.AppsDomain))":                                       {1, whyHost},
	"internal/console/signin_flow.go: (*Server).handleSigninBegin: strings.ToLower(strings.TrimSpace(s.cfg.AppsDomain))":                                     {1, whyHost},
	"internal/console/signin_flow.go: (*Server).signinHostParts: strings.ToLower(strings.TrimSpace(s.cfg.AppsDomain))":                                       {1, whyHost},
	"internal/console/scanhook.go: validCallbackPath: strings.ToLower(p)":                                                                                    {1, whyURL},
	"internal/console/server.go: (*Server).handleNewCanary: strings.ToLower(strings.TrimSpace(r.FormValue(\"name\")))":                                       {1, whyAppName},
	"internal/console/canary_retire.go: (*Server).handleRetireCanary: strings.ToLower(strings.TrimSpace(r.FormValue(\"name\")))":                             {1, whyAppName},
	"internal/console/server.go: normalizeAppName: strings.ToLower(strings.TrimSpace(name))":                                                                 {1, whyAppName},
	"internal/console/hostnorm.go: normalizeDelegationZone: strings.ToLower(strings.TrimSpace(raw))":                                                         {1, whyHost},
	"internal/console/server.go: normalizeHost: strings.ToLower(strings.TrimSpace(host))":                                                                    {1, whyHost},
	"internal/console/hostnorm.go: normalizeSteeringHost: strings.ToLower(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(raw), \".\")))":             {1, whyHost},
	"internal/console/sesevents.go: canonicalSigningCertURL: strings.ToLower(u.Host)":                                                                        {1, whyHost},
	"internal/console/sesevents.go: validSigningCertURL: strings.ToLower(strings.TrimSpace(region))":                                                         {1, whyHost},
	"internal/console/sesevents.go: validSigningCertURL: strings.ToLower(u.Hostname())":                                                                      {1, whyHost},
	"internal/console/shares.go: (*Server).handleAPISystemShareStop: strings.ToLower(strings.TrimSpace(req.Host))":                                           {1, whyHost},
	"internal/console/store_gate.go: claimAppish: strings.ToLower(col)":                                                                                      {1, whySQLWords},
	"internal/console/store_gate.go: claimBlockedLiteral: strings.ToLower(strings.TrimSpace(s))":                                                             {1, whySQLWords},
	"internal/console/store_gate.go: claimSQLCensus: strings.EqualFold(o.name, claimSQLReservedName)":                                                        {1, whySQLWords},
	"internal/console/store_gate.go: claimSQLCensus: strings.ToUpper(strings.TrimSpace(o.ddl))":                                                              {1, whySQLWords},
	"internal/console/store_gate.go: claimTriggerSQL: strings.ToUpper(event)":                                                                                {1, whySQLWords},
	"internal/console/store_gate.go: inspectClaimSQL: strings.ToLower(id)":                                                                                   {1, whySQLWords},
	"internal/console/store_gate.go: inspectClaimSQL: strings.ToLower(q[i+1 : i+1+j])":                                                                       {1, whySQLWords},
	"internal/console/store_gate.go: inspectClaimSQL: strings.ToLower(q[i+1:])":                                                                              {1, whySQLWords},
	"internal/console/store_gate.go: inspectClaimSQL: strings.ToLower(q[i:j])":                                                                               {1, whySQLWords},
	"internal/console/releasesnow.go: (page).nowRows: strings.ToLower(next.Name)":                                                                            {1, whyDisplay},
	"internal/console/subdomains.go: (*Server).appsDomain: strings.ToLower(strings.TrimSpace(s.cfg.AppsDomain))":                                             {1, whyHost},
	"internal/console/subdomains.go: (*Server).subdomainInfrastructure: strings.ToLower(strings.TrimSpace(entry))":                                           {1, whyHost},
	"internal/console/svcpage.go: runMintSentence: strings.ToUpper(msg[:1])":                                                                                 {1, whyDisplay},
	"internal/console/teamdoors.go: (*Server).teamInScope: strings.ToLower(strings.TrimSpace(body.Route))":                                                   {1, whyHost},
	"internal/console/usageattrib.go: (*Server).newUsageAttribution: strings.ToLower(strings.TrimSuffix(s.cfg.AppsDomain, \".\"))":                           {1, whyHost},
	"internal/console/usageattrib.go: (*usageAttribution).namespaceOwner: strings.ToLower(host)":                                                             {1, whyHost},
	"internal/console/view.go: isApexDomain: strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), \".\"))":                                            {1, whyHost},
	"internal/domains/claims.go: NormalizeAliasHost: strings.ToLower(raw)":                                                                                   {1, whyHost},
	"internal/domains/claims.go: ParseInstanceCatchallHost: strings.ToLower(raw)":                                                                            {1, whyHost},
	"internal/domains/freshdns.go: (*FreshResolver).Forget: strings.ToLower(strings.TrimSuffix(host, \".\"))":                                                {1, whyHost},
	"internal/domains/freshdns.go: (*FreshResolver).Retain: strings.ToLower(strings.TrimSuffix(h, \".\"))":                                                   {1, whyHost},
	"internal/domains/freshdns.go: (*FreshResolver).Strike: strings.ToLower(strings.TrimSuffix(host, \".\"))":                                                {1, whyHost},
	"internal/domains/freshdns.go: (*FreshResolver).answer: strings.EqualFold(rr.Header.Name.String(), current)":                                             {2, whyHost},
	"internal/domains/freshdns.go: (*FreshResolver).answer: strings.ToLower(c.CNAME.String())":                                                               {1, whyHost},
	"internal/domains/freshdns.go: (*FreshResolver).answer: strings.ToLower(current)":                                                                        {1, whyHost},
	"internal/domains/freshdns.go: (*FreshResolver).answerAAAA: strings.EqualFold(rr.Header.Name.String(), name+\".\")":                                      {1, whyHost},
	"internal/domains/freshdns.go: (*FreshResolver).lookup: strings.ToLower(strings.TrimSuffix(host, \".\"))":                                                {1, whyHost},
	"internal/domains/freshdns.go: (*FreshResolver).query: strings.EqualFold(reply.Questions[0].Name.String(), fqdn)":                                        {1, whyHost},
	"internal/domains/freshdns.go: (*FreshResolver).serverAddrs: strings.ToLower(strings.TrimSuffix(hosts[i], \".\"))":                                       {1, whyHost},
	"internal/domains/freshdns.go: (*FreshResolver).verifyZone: strings.EqualFold(rr.Header.Name.String(), zone+\".\")":                                      {1, whyHost},
	"internal/domains/freshdns.go: noData: strings.EqualFold(rr.Header.Name.String(), zone+\".\")":                                                           {1, whyHost},
	"internal/domains/freshdns.go: referralFrom: strings.ToLower(strings.TrimSuffix(ns.NS.String(), \".\"))":                                                 {1, whyHost},
	"internal/domains/freshdns.go: referralFrom: strings.ToLower(strings.TrimSuffix(rr.Header.Name.String(), \".\"))":                                        {2, whyHost},
	"internal/domains/freshdns.go: zoneHint: strings.ToLower(strings.TrimSuffix(rr.Header.Name.String(), \".\"))":                                            {1, whyHost},
	"internal/domains/namespace.go: NormalizeSubdomain: strings.ToLower(strings.TrimSpace(raw))":                                                             {1, whyHost},
	"internal/domains/reconcile.go: dnsVerdicts: strings.ToLower(strings.TrimSuffix(host, \".\"))":                                                           {1, whyHost},
	"internal/domains/reconcile.go: hostCertExpiry: strings.ToLower(host[i+1:])":                                                                             {1, whyHost},
	"internal/domains/reconcile.go: hostVerdicts: strings.ToLower(cfg.AppsDomain)":                                                                           {1, whyHost},
	"internal/domains/reconcile.go: hostVerdicts: strings.ToLower(strings.TrimSuffix(host, \".\"))":                                                          {1, whyHost},
	"internal/domains/reconcile.go: stampKey: strings.ToLower(strings.TrimSuffix(host, \".\"))":                                                              {1, whyHost},
}
