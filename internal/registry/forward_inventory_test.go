package registry

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// routeWriteSQL matches a statement that writes the routes table.
var routeWriteSQL = regexp.MustCompile(`(?i)\b(insert(\s+or\s+\w+)?\s+into|replace\s+into|update|delete\s+from)\s+routes\b`)

// forwardRowWriters are the writer rule's five exceptions (spec §4.2): the
// only functions whose routes statements may touch a forward row.
var forwardRowWriters = map[string]bool{
	"PutForward": true, "DeleteForward": true, "SetFleetBoxIf": true, "SetDNSStatus": true, "SetCertExpiresAt": true,
}

// linkRowWriters are linked deployments' writers of link-placed forward
// rows (Region "link/<id>"), beside the five exceptions: they delete forward
// rows by design, so the writer table (which asks a writer to leave a forward
// row alone) cannot hold them. Each routes statement in one of them must be a
// constant (so the scan reads it), one statement with no OR, carrying
// kind = 'forward' and a WHERE or AND term region = 'link/' || ? bound to
// the writer's link ID expression (id), or region = ? bound to
// LinkPlacementPrefix + id: so it never touches an ordinary row nor a row
// placed anywhere but its own link. links_writers_test.go holds the rest by
// behaviour: run against one link, each writer leaves every other link's
// rows, fleet rows and ordinary rows byte-identical.
var linkRowWriters = map[string]linkRowWriter{
	"PutLinkChannel":    {"c.LinkID", "prunes the link's forward rows whose account no longer holds the active channel, in the transaction that applied a newer generation (pruneLinkForwardsSQL)"},
	"RevokeLinkChannel": {"linkID", "deletes every forward row placed on the link, in the transaction that marks its channel revoked"},
	"DeleteLinkForward": {"linkID", "deletes one host's row while it is a forward row placed exactly on the link (unpublish); DeleteForward refuses link rows"},
}

type linkRowWriter struct {
	id  string // the writer's link ID, as source (types.ExprString)
	why string
}

// linkRegionTerm is a link-row writer's region constraint: a WHERE or AND
// term region = 'link/' || ? (group 2 set) or region = ? on the outer table.
var linkRegionTerm = regexp.MustCompile(`(?i)\b(where|and)\s+region\s*=\s*('link/'\s*\|\|\s*)?\?`)

// checkLinkRowWrite is "" when s, a link-row writer's routes statement,
// carries kind = 'forward' and a region term bound to w.id, and otherwise
// says what it lacks.
func checkLinkRowWrite(s routeSQLSite, w linkRowWriter) string {
	text := strings.TrimSpace(s.text)
	switch {
	case !regexp.MustCompile(`(?i)\bkind\s*=\s*'forward'`).MatchString(text):
		return "does not carry kind = 'forward'"
	case regexp.MustCompile(`(?i)\bor\b`).MatchString(text):
		return "holds an OR, so its kind and region terms may not bind every row it writes"
	case strings.Contains(strings.TrimSuffix(text, ";"), ";"):
		return "holds more than one statement"
	}
	m := linkRegionTerm.FindStringSubmatchIndex(text)
	if m == nil {
		return "carries no WHERE or AND term region = 'link/' || ? or region = ?"
	}
	arg := strings.Count(text[:m[1]], "?") - 1
	if arg >= len(s.args) {
		return fmt.Sprintf("binds region to placeholder %d of %d arguments", arg+1, len(s.args))
	}
	want := "LinkPlacementPrefix + " + w.id
	if m[4] >= 0 {
		want = w.id
	}
	if s.args[arg] != want {
		return fmt.Sprintf("binds region to %s; want %s, the writer's own link", s.args[arg], want)
	}
	return ""
}

// unresolvedSQL classifies one SQL argument with no constant value.
// writesRoutes marks a call that executes a routes write the scan cannot
// read (a statement built at run time, a prepared statement's Exec, a
// package variable): its enclosing function must be reached by the writer
// table, or be one of the five exceptions or a link-row writer, exactly as
// a resolved write's.
type unresolvedSQL struct {
	writesRoutes bool
	why          string
}

// unresolvedRouteSQL classifies every SQL argument in internal/registry that
// has no constant value and whose constant fragments do not name a routes
// write, keyed "<file>:<enclosing function>". A new one fails the inventory
// until it is read and classified here; a key that no longer matches a call
// fails too.
var unresolvedRouteSQL = map[string]unresolvedSQL{
	"claimtransaction.go:ExecContext":        {false, "claimTransaction's pass-through to its connection; the SQL is its caller's, inventoried at the caller"},
	"claimtransaction.go:QueryRowContext":    {false, "claimTransaction's pass-through to its connection; the SQL is its caller's, inventoried at the caller"},
	"claimtransaction.go:Exec":               {false, "claimTransaction's pass-through (txer); the SQL is its caller's, inventoried at the caller"},
	"claimtransaction.go:QueryRow":           {false, "claimTransaction's pass-through (queryer); the SQL is its caller's, inventoried at the caller"},
	"claimrows.go:migrateClaimOwnership":     {false, "ALTER TABLE routes|timers ADD COLUMN: a schema migration, writes no row"},
	"fleets.go:migrateFleets":                {false, "ALTER TABLE fleets ADD COLUMN: a schema migration of the fleets table"},
	"registry.go:changedDurably":             {false, "runs its caller's one statement in a synced transaction; the SQL is inventoried at the caller (sqlMethods)"},
	"registry.go:Get":                        {false, "SELECT <readCols> FROM routes WHERE host = ?: a read"},
	"registry.go:List":                       {false, "SELECT <readCols> FROM routes ORDER BY host: a read"},
	"registry.go:Fingerprint":                {false, "SELECT ... <fingerprintForwardInert> FROM routes ORDER BY rowid: the edge's change poll, a read"},
	"claimrows.go:RetireClaimRows":           {true, "DELETE FROM routes|timers built at run time; the routes arm carries kind <> 'forward', and the forward check runs before archive"},
	"registry.go:applyRegistryPragmas":       {false, "the connection pragmas (registryPragmas): busy_timeout, journal_mode, synchronous"},
	"registry.go:migrate":                    {false, "ALTER TABLE routes ADD COLUMN from routeAddedColumns: a schema migration, writes no row"},
	"registry.go:SetChannels":                {true, "stmt.Exec(channel, host): the prepared UPDATE above it in SetChannels, which is inventoried"},
	"registry.go:SetEnvironments":            {true, "stmt.Exec(env, host): the prepared UPDATE above it in SetEnvironments, which is inventoried"},
	"registry.go:SetChannelsAndEnvironments": {true, "stmt.Exec(channel, env, host): the prepared UPDATE above it, which is inventoried"},
	"timers.go:queryTimers":                  {false, "a SELECT over timers, built by its callers"},
	"timers.go:PruneTimers":                  {false, "DELETE FROM timers built at run time, with a read of routes; deletes timers only"},
	"timers.go:DeleteTimersExcept":           {false, "DELETE FROM timers built at run time; timers only"},
	"forward.go:PutForward":                  {true, "putForwardSQL, the forward row's own writer (an exception), built once from ForwardForbidden"},
	"homelink.go:migrateHomeLink":            {false, "ALTER TABLE home_link ADD COLUMN unlink_pending|rotate_pending: a schema migration of the home_link table, writes no row"},
	"links.go:activeLinkMap":                 {false, "SELECT link_id, token_hash|account FROM link_channels WHERE status = 'active', from LinkChannelAuth and LinkOwners: a read of link_channels"},
	"pathsgen.go:ApplyPaths":                 {false, "INSERT INTO route_paths ... ON CONFLICT(host, prefix) DO UPDATE and DELETE FROM route_paths WHERE (host, prefix) IN (VALUES ...), each with groupPlaceholders rows per chunk in one transaction: writes route_paths only, never routes"},
}

// sqlMethods are the database calls whose argument at the index is SQL, and
// changedDurably, which runs its caller's statement.
var sqlMethods = map[string]int{
	"Exec": 0, "Query": 0, "QueryRow": 0, "Prepare": 0,
	"ExecContext": 1, "QueryContext": 1, "QueryRowContext": 1, "PrepareContext": 1,
	"changedDurably": 1,
}

type routeSQLSite struct {
	file, fn, text string
	args           []string // the SQL's bound arguments, as source
	pos            token.Position
}

// sqlText is e's SQL with every constant fragment resolved (go/types folds
// "UPDATE " + "routes SET x = ?" into one constant) and every other piece
// as \x00. whole reports that the whole argument was a constant.
func sqlText(info *types.Info, e ast.Expr) (text string, whole bool) {
	if tv, ok := info.Types[e]; ok && tv.Value != nil {
		if tv.Value.Kind() == constant.String {
			return constant.StringVal(tv.Value), true
		}
		return "\x00", false
	}
	switch x := e.(type) {
	case *ast.ParenExpr:
		return sqlText(info, x.X)
	case *ast.BinaryExpr:
		if x.Op == token.ADD {
			l, _ := sqlText(info, x.X)
			r, _ := sqlText(info, x.Y)
			return l + r, false
		}
	}
	return "\x00", false
}

// routeSQLSites loads internal/registry's non-test files with go/parser and
// go/types and returns every SQL argument that writes routes, and the
// "<file>:<func>" keys of every argument it cannot resolve.
func routeSQLSites(t *testing.T) (sites []routeSQLSite, unresolved map[string][]token.Position) {
	t.Helper()
	paths, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, p := range paths {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	if len(files) < 10 {
		t.Fatalf("parsed %d files; the walk is broken", len(files))
	}
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}}
	conf := types.Config{Importer: importer.ForCompiler(fset, "source", nil)}
	if _, err := conf.Check("github.com/carlosframework/platform/internal/registry", fset, files, info); err != nil {
		t.Fatalf("type-check internal/registry: %v", err)
	}
	unresolved = map[string][]token.Position{}
	for _, f := range files {
		file := filepath.Base(fset.Position(f.Pos()).Filename)
		for _, decl := range f.Decls {
			fn := ""
			switch d := decl.(type) {
			case *ast.FuncDecl:
				fn = d.Name.Name
			case *ast.GenDecl:
				fn = "<package " + d.Tok.String() + ">"
			}
			ast.Inspect(decl, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				idx, ok := sqlMethods[sel.Sel.Name]
				if !ok || len(call.Args) <= idx {
					return true
				}
				arg := call.Args[idx]
				text, whole := sqlText(info, arg)
				pos := fset.Position(arg.Pos())
				switch {
				case routeWriteSQL.MatchString(text):
					var args []string
					for _, a := range call.Args[idx+1:] {
						args = append(args, types.ExprString(a))
					}
					sites = append(sites, routeSQLSite{file: file, fn: fn, text: text, args: args, pos: pos})
				case !whole:
					key := file + ":" + fn
					unresolved[key] = append(unresolved[key], pos)
				}
				return true
			})
		}
	}
	return sites, unresolved
}

// TestRouteWriterInventoryIsComplete keeps TestEveryRouteWriterRefusesAForwardRow's
// table whole: every statement in internal/registry that writes routes sits in
// a function that some entry of the table reaches (its encloses list), or in
// one of the five exceptions, or in a link-row writer whose statements carry
// kind = 'forward' and a region term bound to its own link (checkLinkRowWrite). Every other UPDATE, DELETE and upsert on routes carries
// kind <> 'forward' in its text. A SQL argument with no constant value is
// classified in unresolvedRouteSQL.
func TestRouteWriterInventoryIsComplete(t *testing.T) {
	sites, unresolved := routeSQLSites(t)
	if len(sites) < 60 {
		t.Fatalf("found only %d routes writes; the walk is broken", len(sites))
	}

	reached := map[string][]string{}
	for _, c := range routeWriterCases() {
		for _, fn := range c.encloses {
			reached[fn] = append(reached[fn], c.name)
		}
	}
	// A routes write the scan cannot read (classified writesRoutes in
	// unresolvedRouteSQL: RetireClaimRows' DELETE FROM <table>, PutForward's
	// putForwardSQL, the bulk setters' prepared Exec) needs the same
	// coverage as a resolved one: its function is reached by the writer
	// table or is an exception.
	seen := map[string]bool{}
	for k := range unresolved {
		c, ok := unresolvedRouteSQL[k]
		if !ok || !c.writesRoutes {
			continue
		}
		fn := k[strings.Index(k, ":")+1:]
		seen[fn] = true
		if _, ok := linkRowWriters[fn]; ok {
			t.Errorf("%s (%v): link-row writer %s holds a routes write the scan cannot read; it must be a constant so its region term is checked", k, unresolved[k], fn)
			continue
		}
		if !forwardRowWriters[fn] && len(reached[fn]) == 0 {
			t.Errorf("%s (%v): a routes write classified in unresolvedRouteSQL, and no entry of the writer table reaches %s (nor is it one of the five exceptions)", k, unresolved[k], fn)
		}
	}
	guard := regexp.MustCompile(`(?i)\bkind\s*<>\s*'forward'`)
	for _, s := range sites {
		seen[s.fn] = true
		if forwardRowWriters[s.fn] {
			continue
		}
		if w, ok := linkRowWriters[s.fn]; ok {
			if why := checkLinkRowWrite(s, w); why != "" {
				t.Errorf("%s: %s is a link-row writer and its routes statement %s:\n   %q", s.pos, s.fn, why, s.text)
			}
			continue
		}
		if len(reached[s.fn]) == 0 {
			t.Errorf("%s: %s writes routes and no entry of the writer table reaches it (nor is it one of the five exceptions):\n   %q", s.pos, s.fn, s.text)
			continue
		}
		verb := strings.ToLower(routeWriteSQL.FindStringSubmatch(s.text)[1])
		upsert := regexp.MustCompile(`(?is)on\s+conflict.*do\s+update`).MatchString(s.text)
		if (strings.HasPrefix(verb, "update") || strings.HasPrefix(verb, "delete") || upsert) && !guard.MatchString(s.text) {
			t.Errorf("%s: %s's routes statement does not carry kind <> 'forward':\n   %q", s.pos, s.fn, s.text)
		}
	}
	for fn, names := range reached {
		if !seen[fn] {
			t.Errorf("writer table entries %v name %s, which holds no routes write", names, fn)
		}
	}
	for fn := range forwardRowWriters {
		if !seen[fn] {
			t.Errorf("exception %s holds no routes write", fn)
		}
	}
	for fn := range linkRowWriters {
		if !seen[fn] {
			t.Errorf("link-row writer %s holds no routes write", fn)
		}
	}

	var keys []string
	for k := range unresolved {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if _, ok := unresolvedRouteSQL[k]; !ok {
			t.Errorf("unclassified SQL argument with no constant value at %s (%v): read it and add it to unresolvedRouteSQL", k, unresolved[k])
		}
	}
	for k := range unresolvedRouteSQL {
		if _, ok := unresolved[k]; !ok {
			t.Errorf("unresolvedRouteSQL key %s matches no call: remove it", k)
		}
	}
	fns := map[string]bool{}
	for _, s := range sites {
		fns[s.fn] = true
	}
	t.Logf("%d routes writes in %d functions; %d unresolved SQL arguments classified", len(sites), len(fns), len(unresolved))
}
