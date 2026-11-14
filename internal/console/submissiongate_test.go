package console

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/tools/go/packages"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/mail"
	"github.com/carlosframework/platform/internal/mailwire"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// submissionServeWriters is every write that changes which build a route
// serves (platform mail submission, decision 10 / test 8.12): a channel
// pointer, an instance's channel, its update pin, updates mode, major hold
// or install request, and the app's update policy and default channel. A
// new writer is added here, in one place, and the second-door guard then
// finds every route that reaches it.
//
// A function is named "pkg.Func" or "pkg.Type.Method"; a field write
// "pkg.Type.Field=" (an assignment to the field, or the field keyed in a
// composite literal of the type).
var submissionServeWriters = []string{
	// Channel pointers.
	"release.Promote",
	"release.PromoteOnLadder",
	"release.Rollback",
	"release.FastTrack",
	"release.Signer.Promote",
	"release.Signer.PromoteOnLadder",
	"release.Signer.Rollback",
	"release.Signer.RollbackAuthorized",
	// An instance's channel and update settings.
	"provision.Record.Channel=",
	"provision.Record.Pin=",
	"provision.Record.Updates=",
	"provision.Record.Major=",
	"provision.Record.InstallRequest=",
	// The environment an instance binds, whose bundle must hold a switched
	// app's From (ruled 2026-11-14).
	"provision.Record.Environment=",
	// The app's update policy and the channel its instances are created on.
	"provision.Manifest.Channel=",
	"provision.Manifest.Updates=",
	"provision.UpdatePolicy.DefaultUpdates=",
	"provision.UpdatePolicy.DefaultMajor=",
	"provision.UpdatePolicy.InstanceControl=",
}

var submissionGuardPkg = sync.OnceValues(func() (*packages.Package, error) {
	cfg := &packages.Config{Dir: ".",
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedCompiledGoFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports}
	pkgs, err := packages.Load(cfg, ".")
	if err != nil {
		return nil, err
	}
	if len(pkgs) != 1 || len(pkgs[0].Errors) > 0 {
		var msgs []string
		for _, p := range pkgs {
			for _, e := range p.Errors {
				msgs = append(msgs, e.Error())
			}
		}
		return nil, fmt.Errorf("loaded %d packages, want this one without errors: %s", len(pkgs), strings.Join(msgs, "; "))
	}
	return pkgs[0], nil
})

// serveWriterReach maps each route pattern in routeDecls to the serve
// writers its handler reaches, directly or through same-package functions,
// methods and package variables, transitively. A reference counts as a
// reach, not only a call, so a handler that hands a method value to a
// dispatch table is followed into it.
func serveWriterReach(t *testing.T) map[string][]string {
	t.Helper()
	pkg, err := submissionGuardPkg()
	if err != nil {
		t.Fatalf("load the console package with types: %v", err)
	}
	info := pkg.TypesInfo
	writers := map[string]bool{}
	for _, w := range submissionServeWriters {
		writers[w] = true
	}
	for _, g := range submissionGates {
		writers[g] = true
	}
	funcs := map[*types.Func]*ast.FuncDecl{}
	vars := map[*types.Var]ast.Expr{}
	var decls *ast.CompositeLit
	for _, f := range pkg.Syntax {
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if fn, ok := info.Defs[d.Name].(*types.Func); ok && d.Body != nil {
					funcs[fn] = d
				}
			case *ast.GenDecl:
				if d.Tok != token.VAR {
					continue
				}
				for _, spec := range d.Specs {
					vs := spec.(*ast.ValueSpec)
					for i, name := range vs.Names {
						if i >= len(vs.Values) {
							continue
						}
						if v, ok := info.Defs[name].(*types.Var); ok {
							vars[v] = vs.Values[i]
						}
						if name.Name == "routeDecls" {
							decls, _ = vs.Values[i].(*ast.CompositeLit)
						}
					}
				}
			}
		}
	}
	if decls == nil {
		t.Fatal("no routeDecls literal found")
	}

	memo := map[types.Object]map[string]bool{}
	var reach func(root ast.Node, seen map[types.Object]bool) map[string]bool
	follow := func(obj types.Object, seen map[types.Object]bool) map[string]bool {
		if got, ok := memo[obj]; ok {
			return got
		}
		if seen[obj] {
			return nil
		}
		seen[obj] = true
		var out map[string]bool
		switch o := obj.(type) {
		case *types.Func:
			if fd, ok := funcs[o.Origin()]; ok {
				out = reach(fd.Body, seen)
			}
		case *types.Var:
			if e, ok := vars[o]; ok {
				out = reach(e, seen)
			}
		}
		memo[obj] = out
		return out
	}
	reach = func(root ast.Node, seen map[types.Object]bool) map[string]bool {
		out := map[string]bool{}
		add := func(name string) {
			if writers[name] {
				out[name] = true
			}
		}
		fieldWrite := func(e ast.Expr) {
			sel, ok := ast.Unparen(e).(*ast.SelectorExpr)
			if !ok {
				return
			}
			s := info.Selections[sel]
			if s == nil || s.Kind() != types.FieldVal {
				return
			}
			if name := namedOf(s.Recv()); name != "" {
				add(name + "." + sel.Sel.Name + "=")
			}
		}
		ast.Inspect(root, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.AssignStmt:
				for _, lhs := range n.Lhs {
					fieldWrite(lhs)
				}
			case *ast.CompositeLit:
				tv, ok := info.Types[n]
				if !ok {
					return true
				}
				name := namedOf(tv.Type)
				if name == "" {
					return true
				}
				for _, el := range n.Elts {
					if kv, ok := el.(*ast.KeyValueExpr); ok {
						if id, ok := kv.Key.(*ast.Ident); ok {
							add(name + "." + id.Name + "=")
						}
					}
				}
			case *ast.Ident:
				obj := info.Uses[n]
				if obj == nil || obj.Pkg() == nil {
					return true
				}
				if obj.Pkg() != pkg.Types {
					if fn, ok := obj.(*types.Func); ok {
						add(funcName(fn))
					}
					return true
				}
				switch o := obj.(type) {
				case *types.Func:
					add(funcName(o.Origin()))
					for w := range follow(o.Origin(), seen) {
						out[w] = true
					}
				case *types.Var:
					if o.Parent() == pkg.Types.Scope() {
						for w := range follow(o, seen) {
							out[w] = true
						}
					}
				}
			}
			return true
		})
		return out
	}

	got := map[string][]string{}
	for _, el := range decls.Elts {
		cl, ok := el.(*ast.CompositeLit)
		if !ok {
			t.Fatalf("routeDecls element at %s is not a literal", pkg.Fset.Position(el.Pos()))
		}
		var pattern string
		var roots []ast.Node
		for _, e := range cl.Elts {
			kv := e.(*ast.KeyValueExpr)
			switch kv.Key.(*ast.Ident).Name {
			case "Pattern":
				lit, ok := kv.Value.(*ast.BasicLit)
				if !ok {
					t.Fatalf("routeDecls pattern at %s is not a literal", pkg.Fset.Position(kv.Pos()))
				}
				pattern, _ = strconv.Unquote(lit.Value)
			case "Handler", "Build":
				roots = append(roots, kv.Value)
			}
		}
		found := map[string]bool{}
		for _, r := range roots {
			for w := range reach(r, map[types.Object]bool{}) {
				found[w] = true
			}
		}
		if len(found) == 0 {
			continue
		}
		var ws []string
		for w := range found {
			ws = append(ws, w)
		}
		sort.Strings(ws)
		got[pattern] = ws
	}
	return got
}

// namedOf is "pkg.Type" for a named type or a pointer to one, else "".
func namedOf(t types.Type) string {
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	n, ok := types.Unalias(t).(*types.Named)
	if !ok || n.Obj().Pkg() == nil {
		return ""
	}
	return n.Obj().Pkg().Name() + "." + n.Obj().Name()
}

// funcName is "pkg.Func" or "pkg.Type.Method".
func funcName(fn *types.Func) string {
	sig, _ := fn.Type().(*types.Signature)
	if sig != nil && sig.Recv() != nil {
		if r := namedOf(sig.Recv().Type()); r != "" {
			return r + "." + fn.Name()
		}
	}
	return fn.Pkg().Name() + "." + fn.Name()
}

// submissionGates is the gate function a serve door calls; the guard
// reports them beside the writers so a listed door that reaches no gate at
// all fails statically too, not only when driven.
var submissionGates = []string{
	// The one judgement (ruled by Paul, 2026-11-14): every serve, create
	// and rebind door reaches it.
	"console.Server.judgeServing",
}

// TestSubmissionGateCoversEveryServeDoor is test 8.12's door half (spec
// decision 10). (a) Every listed door, driven against a switched app with an
// undeclared target build, refuses with "switch submission off first" and
// moves nothing; a declared build passes the gate. (b) The second-door
// guard (AGENTS.md, "a rule stated as an absence"): every route whose
// handler reaches a serve writer is listed, gated or deliberately not.
func TestSubmissionGateCoversEveryServeDoor(t *testing.T) {
	t.Run("every route that reaches a serve writer is decided", func(t *testing.T) {
		reach := serveWriterReach(t)
		listed := map[string]bool{}
		for _, p := range submissionServeDoors {
			if listed[p] {
				t.Errorf("%s is listed twice in submissionServeDoors", p)
			}
			listed[p] = true
			if _, ok := submissionUngatedServeDoors[p]; ok {
				t.Errorf("%s is both gated and ungated", p)
			}
		}
		gates := map[string]bool{}
		for _, g := range submissionGates {
			gates[g] = true
		}
		var patterns []string
		for p := range reach {
			patterns = append(patterns, p)
		}
		sort.Strings(patterns)
		for _, p := range patterns {
			var writes, gated []string
			for _, w := range reach[p] {
				if gates[w] {
					gated = append(gated, w)
				} else {
					writes = append(writes, w)
				}
			}
			if len(writes) == 0 {
				continue
			}
			_, ungated := submissionUngatedServeDoors[p]
			switch {
			case listed[p] && len(gated) == 0:
				t.Errorf("%s is a listed serve door but reaches no submission gate (it reaches %s)", p, strings.Join(writes, ", "))
			case !listed[p] && !ungated:
				t.Errorf("%s reaches %s, which changes the build a route serves, and is in neither submissionServeDoors nor submissionUngatedServeDoors: judge it with judgeServing under the app lock and list it, or say why not", p, strings.Join(writes, ", "))
			}
		}
		// The lists name only routes that exist and still reach a writer, so
		// neither can go stale behind a renamed or rerouted door.
		for _, p := range submissionServeDoors {
			if !reachesWriter(reach[p], gates) {
				t.Errorf("submissionServeDoors lists %s, which no longer reaches a serve writer (or is not a route)", p)
			}
		}
		for p := range submissionUngatedServeDoors {
			if !reachesWriter(reach[p], gates) {
				t.Errorf("submissionUngatedServeDoors lists %s, which no longer reaches a serve writer (or is not a route)", p)
			}
		}
	})

	for _, door := range submissionGateDoors {
		t.Run(door.pattern, func(t *testing.T) {
			w := newSubmissionGateWorld(t)
			if door.setup != nil {
				door.setup(t, w)
			}
			before := w.snapshot(t)
			out := door.drive(t, w)
			want := door.want
			if want == "" {
				want = "Switch submission off first"
			}
			if !strings.Contains(out, want) {
				t.Fatalf("%s against an undeclared build: %s, want the refusal %q", door.pattern, out, want)
			}
			if after := w.snapshot(t); after != before {
				t.Fatalf("%s refused but changed what is served:\nbefore %s\nafter  %s", door.pattern, before, after)
			}
		})
	}
	// Every listed door is driven above, and nothing else is.
	driven := map[string]bool{}
	for _, d := range submissionGateDoors {
		driven[d.pattern] = true
	}
	for _, p := range submissionServeDoors {
		if !driven[p] {
			t.Errorf("%s is a listed serve door that no case drives", p)
		}
	}
	for p := range driven {
		if !slices.Contains(submissionServeDoors, p) {
			t.Errorf("a case drives %s, which is not in submissionServeDoors", p)
		}
	}

	t.Run("a declared build passes", func(t *testing.T) {
		w := newSubmissionGateWorld(t)
		st, out := w.cli(t, http.MethodPost, "/promote", `{"channel":"canary/new","version":"good"}`)
		if st != http.StatusOK {
			t.Fatalf("CLI promote of a declared build: %d %s, want 200", st, out)
		}
		if got := w.channelVersion(t, "km", "canary/new"); got.Version != "good" {
			t.Fatalf("canary/new = %s, want good", got.Version)
		}
		st, out = w.cli(t, http.MethodPost, "/instances/a.example.com/channel", `{"channel":"canary/good"}`)
		if st != http.StatusOK {
			t.Fatalf("channel move onto a declared head: %d %s, want 200", st, out)
		}
	})

	t.Run("switched off, an undeclared build passes", func(t *testing.T) {
		w := newSubmissionGateWorld(t)
		w.setSwitch(t, false)
		if st, out := w.cli(t, http.MethodPost, "/promote", `{"channel":"canary/new","version":"bad"}`); st != http.StatusOK {
			t.Fatalf("CLI promote with submission off: %d %s, want 200", st, out)
		}
	})
}

func reachesWriter(ws []string, gates map[string]bool) bool {
	for _, w := range ws {
		if !gates[w] {
			return true
		}
	}
	return false
}

// submissionGateWorld is updatesFixture's app km, switched to email
// submission, with two more builds: good (declares --mail submit) and bad
// (does not). Channels: stable v1 (the fixture's, undeclared); edge bad then
// good, so a rollback lands on bad; beta and canary/bad on bad; canary/good
// on good. Instance a.example.com follows beta. Every box applies update
// settings.
type submissionGateWorld struct {
	*updatesFx
}

func newSubmissionGateWorld(t *testing.T) *submissionGateWorld {
	t.Helper()
	fx := updatesFixture(t)
	w := &submissionGateWorld{fx}
	ctx := context.Background()
	for _, v := range []struct{ version, mail string }{{"good", "submit"}, {"bad", ""}} {
		m := release.Manifest{Schema: 1, App: "km", Version: v.version, Kind: "binary", Mail: v.mail,
			BuiltAt: "2026-11-13T10:00:00Z", Artifacts: map[string]release.Artifact{"linux-amd64": {File: "km"}}}
		if err := release.Ship(ctx, fx.rel, release.OpsAccount, m, map[string][]byte{"linux-amd64": []byte("binary " + v.version)}); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range [][2]string{{"edge", "bad"}, {"edge", "good"}, {"beta", "bad"}, {"canary/bad", "bad"}, {"canary/good", "good"}} {
		seedChannel(t, fx.consoleFixture, "km", c[0], c[1])
	}
	rec := fx.record("a.example.com")
	rec.Channel = "beta"
	fx.putRecord(rec)
	fx.boxesEnforce(true)
	if _, err := mail.Declare(ctx, fx.rel, release.OpsAccount, "km", "KM_SMTP", "noreply@km.example.com", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	w.setSwitch(t, true)
	fx.setUser("paul@keymail.dev")
	return w
}

// setSwitch writes the app sender's submission switch straight into its
// record, as mail.SwitchOn would leave it.
func (w *submissionGateWorld) setSwitch(t *testing.T, on bool) {
	t.Helper()
	ctx := context.Background()
	key := mailwire.SenderKey(release.OpsAccount, "km", mailwire.SenderAppID)
	raw, etag, err := w.rel.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	var sn map[string]any
	if err := json.Unmarshal(raw, &sn); err != nil {
		t.Fatal(err)
	}
	sn["submission"] = mailwire.Submission{On: on, At: time.Now().UTC(), By: "paul@keymail.dev"}
	out, err := json.Marshal(sn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.rel.Put(ctx, key, out, etag); err != nil {
		t.Fatal(err)
	}
	got, _, err := mail.GetSender(ctx, w.rel, release.OpsAccount, "km", mail.SenderAppID)
	if err != nil || mail.Switched(got) != on {
		t.Fatalf("switch = %v (%v), want %v", mail.Switched(got), err, on)
	}
}

func (w *submissionGateWorld) cli(t *testing.T, method, path, body string) (int, string) {
	t.Helper()
	st, _, out := rawReq(t, method, w.ts.URL+"/api/cli/apps/bab/km"+path, w.owner, body)
	return st, out
}

// browser posts form to the app's browser door and answers the page the
// redirect lands on, which carries the refusal's flash.
func (w *submissionGateWorld) browser(t *testing.T, path string, form url.Values) string {
	t.Helper()
	c := signInPaul(t, w.consoleFixture)
	form.Set("csrf", sessionToken(t, w.consoleFixture, c))
	form.Set("confirmed", "1")
	st, loc, body := postGated(t, w.consoleFixture, c, w.u("/apps/km"+path), form)
	if st != http.StatusSeeOther {
		return fmt.Sprintf("%d %s", st, body)
	}
	if !strings.HasPrefix(loc, "http") {
		loc = w.ts.URL + loc
	}
	_, _, page := get(t, c, loc)
	return page
}

// snapshot is everything a serve door could move: every channel pointer
// (version and fast-track), the instance record's selection fields, and
// the instances manifest's channel and policy.
func (w *submissionGateWorld) snapshot(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	var b strings.Builder
	keys, err := w.rel.List(ctx, release.ChannelsPrefix(release.OpsAccount, "km"))
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(keys)
	for _, k := range keys {
		channel := strings.TrimSuffix(strings.TrimPrefix(k, release.ChannelsPrefix(release.OpsAccount, "km")), ".json")
		p := w.channelVersion(t, "km", channel)
		fmt.Fprintf(&b, "%s=%s ft=%v; ", channel, p.Version, p.FastTrack)
	}
	recs, _, err := provision.ListRecords(ctx, w.rel, release.OpsAccount, "km", 100)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recs {
		fmt.Fprintf(&b, "%s ch=%s pin=%s upd=%s major=%v install=%v; ", r.Host, r.Channel, r.Pin, r.Updates, r.Major, r.InstallRequest != nil)
	}
	m := w.manifest()
	pol, _ := json.Marshal(m.Updates)
	fmt.Fprintf(&b, "manifest ch=%s policy=%s", m.Channel, pol)
	return b.String()
}

type submissionGateDoor struct {
	pattern string
	// want is the refusal the drive must see, "Switch submission off first"
	// (the build refusal) when empty.
	want  string
	setup func(t *testing.T, w *submissionGateWorld)
	// drive calls the door with an undeclared target and answers what it
	// said: the CLI's status and body, or the browser's landing page.
	drive func(t *testing.T, w *submissionGateWorld) string
}

func cliDrive(method, path, body string) func(*testing.T, *submissionGateWorld) string {
	return func(t *testing.T, w *submissionGateWorld) string {
		st, out := w.cli(t, method, path, body)
		if st != http.StatusConflict {
			return fmt.Sprintf("status %d (want 409): %s", st, out)
		}
		return out
	}
}

func browserDrive(path string, form url.Values) func(*testing.T, *submissionGateWorld) string {
	return func(t *testing.T, w *submissionGateWorld) string {
		return w.browser(t, path, form)
	}
}

var submissionGateDoors = []submissionGateDoor{
	{pattern: "POST /api/cli/apps/{account}/{app}/promote",
		drive: cliDrive(http.MethodPost, "/promote", `{"channel":"canary/new","version":"bad"}`)},
	{pattern: "POST /a/{sqid}/apps/{app}/promote",
		drive: browserDrive("/promote", url.Values{"channel": {"canary/new"}, "version": {"bad"}})},
	{pattern: "POST /a/{sqid}/apps/{app}/canary",
		drive: browserDrive("/canary", url.Values{"name": {"new"}, "version": {"bad"}})},
	{pattern: "POST /api/cli/apps/{account}/{app}/rollback",
		drive: cliDrive(http.MethodPost, "/rollback", `{"channel":"edge"}`)},
	{pattern: "POST /a/{sqid}/apps/{app}/rollback",
		drive: browserDrive("/rollback", url.Values{"channel": {"edge"}})},
	{pattern: "POST /a/{sqid}/apps/{app}/fasttrack",
		drive: browserDrive("/fasttrack", url.Values{"channel": {"beta"}})},
	// The confirm door's writes are its executors; each is driven as the
	// door calls it once a quorum is counted (the copies gate's precedent,
	// TestCopiesPendingPromoteAndChannel).
	{pattern: "POST /a/{sqid}/apps/{app}/pending/{id}/confirm",
		setup: func(t *testing.T, w *submissionGateWorld) {
			setPipeline(t, w.consoleFixture, "km", release.PipelineChannel{Name: "edge"}, release.PipelineChannel{Name: "beta"})
		},
		drive: func(t *testing.T, w *submissionGateWorld) string {
			ctx := context.Background()
			acct, err := w.st.AccountBySqid(w.sqid)
			if err != nil {
				t.Fatal(err)
			}
			var outs []string
			promote := &PendingChange{}
			promote.Payload, _ = json.Marshal(promotePayload{Channel: "edge", Version: "bad", Hotfix: true})
			_, err = w.srv.executePendingPromote(ctx, acct, "km", "paul@keymail.dev", promote)
			outs = append(outs, fmt.Sprint(err))
			fast := &PendingChange{}
			fast.Payload, _ = json.Marshal(fastTrackPayload{Channel: "beta", Version: "bad"})
			_, err = w.srv.executePendingFastTrack(ctx, acct, "km", "paul@keymail.dev", fast)
			outs = append(outs, fmt.Sprint(err))
			rec, etag, err := provision.GetRecordETag(ctx, w.rel, release.OpsAccount, "km", "a.example.com")
			if err != nil {
				t.Fatal(err)
			}
			move := &PendingChange{}
			move.Payload, _ = json.Marshal(channelMovePayload{Host: rec.Host, From: rec.Channel, To: "canary/bad", ETag: etag})
			_, err = w.srv.executePendingRouteChannel(ctx, acct, "km", "paul@keymail.dev", move)
			outs = append(outs, fmt.Sprint(err))
			for _, o := range outs {
				if !strings.Contains(o, "Switch submission off first") {
					return "an executor did not refuse: " + strings.Join(outs, " | ")
				}
			}
			return outs[0]
		}},
	{pattern: "POST /api/cli/apps/{account}/{app}/instances/{host}/channel",
		drive: cliDrive(http.MethodPost, "/instances/a.example.com/channel", `{"channel":"canary/bad"}`)},
	{pattern: "PUT /api/cli/apps/{account}/{app}/instances/{host}/updates",
		drive: cliDrive(http.MethodPut, "/instances/a.example.com/updates", `{"pin":"bad"}`)},
	{pattern: "POST /a/{sqid}/apps/{app}/instances/{host}/updates",
		drive: browserDrive("/instances/a.example.com/updates", url.Values{"form": {"updates"}, "pin": {"bad"}, "was_pin": {""}})},
	{pattern: "POST /api/cli/apps/{account}/{app}/instances/{host}/updates/install",
		drive: cliDrive(http.MethodPost, "/instances/a.example.com/updates/install", `{}`)},
	{pattern: "POST /a/{sqid}/apps/{app}/instances/{host}/updates/install",
		drive: browserDrive("/instances/a.example.com/updates/install", url.Values{})},
	{pattern: "PUT /api/cli/apps/{account}/{app}/updates",
		setup: func(t *testing.T, w *submissionGateWorld) {
			m := w.manifest()
			m.Updates = &provision.UpdatePolicy{DefaultUpdates: release.UpdatesManual}
			w.setManifest(m)
		},
		// Releasing the app-wide manual hold lets a.example.com adopt beta's
		// head, bad; a new default channel is judged by its own head.
		drive: func(t *testing.T, w *submissionGateWorld) string {
			released := cliDrive(http.MethodPut, "/updates", `{"default_updates":null}`)(t, w)
			channel := cliDrive(http.MethodPut, "/updates", `{"default_channel":"canary/bad"}`)(t, w)
			if !strings.Contains(channel, "Switch submission off first") {
				return "default_channel: " + channel
			}
			return released
		}},
	{pattern: "PUT /api/cli/apps/{account}/{app}/instances-manifest",
		setup: func(t *testing.T, w *submissionGateWorld) {
			w.srv.cfg.AppsDomain = "oncarlos.com"
			m := w.manifest()
			m.Domain = w.sqid + ".oncarlos.com"
			w.setManifest(m)
		},
		drive: cliDrive(http.MethodPut, "/instances-manifest", `{"channel":"canary/bad"}`)},
	{pattern: "POST /api/cli/apps/{account}/{app}/instances",
		drive: cliDrive(http.MethodPost, "/instances", `{"host":"new.example.com","channel":"canary/bad"}`)},
	// A rebind into an owned environment without the switched app's From
	// (ruled 2026-11-14).
	{pattern: "PATCH /api/cli/apps/{account}/{app}/instances/{host}",
		want: "has no From address",
		setup: func(t *testing.T, w *submissionGateWorld) {
			if _, err := appconfig.ApplyEnvironmentOwned(context.Background(), w.rel, release.OpsAccount, "km", "teamx", "alta",
				map[string]appconfig.Var{"X": {Kind: "env", Value: "1"}}, nil); err != nil {
				t.Fatal(err)
			}
			// The team floor: every box on a release that binds owned
			// environments.
			seedSettingsBox(t, w.consoleFixture, "ie-1", time.Now(),
				&status.BoxMetrics{UpdateSettings: status.UpdateSettingsProtocol, Release: "v0.40.0"})
		},
		drive: cliDrive(http.MethodPatch, "/instances/a.example.com", `{"environment":"teamx","scope":"alta"}`)},
}

// servingGuardStore records each write a serve, create or rebind door makes
// to what a route serves (a record, a channel pointer, the instances
// manifest) and whether, at that moment, the serving judgement had been
// made under the app lock and the lock was still held.
type servingGuardStore struct {
	release.Store
	srv      *Server
	acct     string
	app      string
	mu       sync.Mutex
	judged   bool
	writes   int
	unjudged []string
}

func (g *servingGuardStore) guarded(key string) bool {
	return strings.HasPrefix(key, provision.RecordsPrefix(g.acct, g.app)) ||
		strings.HasPrefix(key, release.ChannelsPrefix(g.acct, g.app)) ||
		key == provision.ManifestKey(g.acct, g.app)
}

func (g *servingGuardStore) note(key string) {
	if !g.guarded(key) {
		return
	}
	held := g.srv.appLocks.held(g.acct + "/" + g.app)
	g.mu.Lock()
	defer g.mu.Unlock()
	g.writes++
	if !g.judged || !held {
		g.unjudged = append(g.unjudged, fmt.Sprintf("%s (judged %v, app lock held %v)", key, g.judged, held))
	}
}

func (g *servingGuardStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	g.note(key)
	return g.Store.Put(ctx, key, body, ifMatch)
}

func (g *servingGuardStore) Delete(ctx context.Context, key string) error {
	g.note(key)
	return g.Store.Delete(ctx, key)
}

// TestServingJudgedUnderTheLockBeforeEveryWrite is the guard of the one
// judgement (ruled by Paul, 2026-11-14): every listed serve, create and
// rebind door, driven with the switch off (so it writes), writes a record,
// a channel pointer or the instances manifest only after judgeServing ran
// under the app lock, in the same hold: releasing the lock clears the mark. judgeServing refuses a
// caller without the lock, so a door that judged outside it fails here too.
func TestServingJudgedUnderTheLockBeforeEveryWrite(t *testing.T) {
	for _, door := range submissionGateDoors {
		t.Run(door.pattern, func(t *testing.T) {
			w := newSubmissionGateWorld(t)
			if door.setup != nil {
				door.setup(t, w)
			}
			w.setSwitch(t, false)
			g := &servingGuardStore{Store: w.srv.cfg.Releases, srv: w.srv, acct: release.OpsAccount, app: "km"}
			w.srv.cfg.Releases = g
			w.srv.servingJudged = func(acct, app string) {
				if acct == g.acct && app == g.app {
					g.mu.Lock()
					g.judged = true
					g.mu.Unlock()
				}
			}
			// The judgement and the write must share one hold: releasing
			// this server's app lock clears the mark (Fable P2-B,
			// 2026-11-14).
			w.srv.appLocks.released = func(key string) {
				if key == g.acct+"/"+g.app {
					g.mu.Lock()
					g.judged = false
					g.mu.Unlock()
				}
			}
			out := door.drive(t, w)
			g.mu.Lock()
			defer g.mu.Unlock()
			if g.writes == 0 {
				t.Fatalf("%s wrote nothing with the switch off, so the guard saw nothing: %s", door.pattern, out)
			}
			if len(g.unjudged) > 0 {
				t.Fatalf("%s wrote what a route serves without the serving judgement under the app lock:\n  %s", door.pattern, strings.Join(g.unjudged, "\n  "))
			}
		})
	}
}
