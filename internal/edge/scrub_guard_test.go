package edge

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

// The client boundary has one header list, clientScrubVocabulary, and every
// scrub iterates it (Paul's ruling "One list, every scrub"; plan R2-4, R3-5),
// with one name added, Carlos-Image, wherever the response is or may be an
// app's (appScrubVocabulary). The final headers of a backhauled response are
// the one exception: there it is the home edge's. This guard holds that two
// ways, over the longer list:
//
//   - the table below runs every client-boundary scrub against every entry
//     of the list, set as a header, as a trailer (announced and not) and on
//     a 1xx, and asserts it is gone from each surface that scrub answers
//     for;
//   - the source check fails when a non-test file in this package deletes,
//     lists or compares one of the list's names by itself, outside the few
//     request-side and fill-side sites counted in vocabularySites.
//
// A NEW CLIENT-BOUNDARY SCRUB MUST BE ADDED TO guardScrubs, and must iterate
// appScrubVocabulary (with an explicit keep set if it keeps anything) rather
// than naming headers itself.

type scrubSurface string

const (
	surfHeader        scrubSurface = "final header"
	surfAnnounced     scrubSurface = "announced trailer"
	surfUnannounced   scrubSurface = "unannounced trailer"
	surfInformational scrubSurface = "1xx header"
)

// guardScrub is one client-boundary scrub, in whichever of three shapes it
// takes: on a header map (headers), on a final *http.Response (final), or as
// a writer wrapper (writer). covers names the surfaces it is the boundary
// for; keep the names it leaves on the final header, as they came.
type guardScrub struct {
	name    string
	covers  []scrubSurface
	keep    []string
	headers func(h http.Header)
	final   func(t *testing.T, resp *http.Response)
	writer  func(w http.ResponseWriter) http.ResponseWriter
}

func guardScrubs(t *testing.T) []guardScrub {
	e, err := New(openReg(t), nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(e.probers.Stop)
	modify := e.responseModifier(registry.Route{Host: "guard.example.com", Kind: "instance"})
	return []guardScrub{
		{name: "stripAssetResponseHeaders", covers: []scrubSurface{surfHeader, surfInformational},
			headers: stripAssetResponseHeaders},
		{name: "stripAssetFillVocabulary", covers: []scrubSurface{surfHeader}, keep: []string{assetCacheHeader},
			headers: stripAssetFillVocabulary},
		{name: "assetStoredHeader", covers: []scrubSurface{surfHeader},
			headers: func(h http.Header) {
				out := assetStoredHeader(h)
				clear(h)
				maps.Copy(h, out)
			}},
		{name: "stripAssetTrailers", covers: []scrubSurface{surfAnnounced, surfUnannounced},
			final: func(_ *testing.T, resp *http.Response) { stripAssetTrailers(resp) }},
		{name: "scrubBackhaulResponse", covers: []scrubSurface{surfHeader, surfAnnounced, surfUnannounced},
			keep:  []string{imageHeader},
			final: func(_ *testing.T, resp *http.Response) { scrubBackhaulResponse(resp, false) }},
		{name: "scrubBackhaulResponse(assetFill)", covers: []scrubSurface{surfHeader, surfAnnounced, surfUnannounced},
			keep:  []string{assetAckHeader, assetExpiresHeader, imageHeader},
			final: func(_ *testing.T, resp *http.Response) { scrubBackhaulResponse(resp, true) }},
		{name: "responseModifier", covers: []scrubSurface{surfHeader, surfAnnounced, surfUnannounced},
			final: func(t *testing.T, resp *http.Response) {
				if err := modify(resp); err != nil {
					t.Fatalf("responseModifier: %v", err)
				}
			}},
		{name: "assetInformationalScrub", covers: []scrubSurface{surfInformational},
			writer: func(w http.ResponseWriter) http.ResponseWriter { return assetInformationalScrub{w} }},
		{name: "assetResultWriter", covers: []scrubSurface{surfInformational},
			writer: func(w http.ResponseWriter) http.ResponseWriter {
				return &assetResultWriter{ResponseWriter: w, result: "bypass"}
			}},
	}
}

// informationalCapture records the header block of each WriteHeader below
// 200 it is handed.
type informationalCapture struct {
	h     http.Header
	early []http.Header
}

func (c *informationalCapture) Header() http.Header         { return c.h }
func (c *informationalCapture) Write(p []byte) (int, error) { return len(p), nil }
func (c *informationalCapture) WriteHeader(code int) {
	if code < 200 {
		c.early = append(c.early, c.h.Clone())
	}
}

// trailerAtEOF stands in for the transport: it fills resp.Trailer with the
// trailer values when the body reaches EOF.
type trailerAtEOF struct {
	r     io.Reader
	atEOF func()
	done  bool
}

func (b *trailerAtEOF) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if err == io.EOF && !b.done {
		b.done = true
		b.atEOF()
	}
	return n, err
}

func (b *trailerAtEOF) Close() error { return nil }

// guardResponse is a final response carrying name as a header and as a
// trailer, announced (its key in resp.Trailer from the start) or not (it
// arrives only at EOF).
func guardResponse(name string, announced bool) *http.Response {
	req := withPageMarkHolder(httptest.NewRequest(http.MethodGet, "http://guard.example.com/", nil))
	resp := &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Trailer: http.Header{}, Request: req}
	resp.Header.Set(name, "app")
	resp.Header.Set("X-Kept", "1")
	if announced {
		resp.Trailer[http.CanonicalHeaderKey(name)] = nil
	}
	resp.Body = &trailerAtEOF{r: strings.NewReader("body"), atEOF: func() {
		resp.Trailer.Set(name, "app")
		resp.Trailer.Set("X-Kept", "1")
	}}
	return resp
}

func TestEveryScrubRemovesEveryVocabularyEntry(t *testing.T) {
	if len(clientScrubVocabulary) == 0 {
		t.Fatal("the vocabulary is empty")
	}
	if !isAppScrubVocabulary(pageCacheHeader) {
		t.Fatal("Carlos-Page-Cache is not on the client scrub list")
	}
	if !slices.Equal(appScrubVocabulary, append(slices.Clone(clientScrubVocabulary), imageHeader)) {
		t.Fatalf("the app's list is %v, want the client's and Carlos-Image", appScrubVocabulary)
	}
	for _, name := range appScrubVocabulary {
		if !isAppScrubVocabulary(name) || !isAppScrubVocabulary(" "+strings.ToLower(name)+" ") {
			t.Errorf("isAppScrubVocabulary(%q) = false", name)
		}
	}
	for _, s := range guardScrubs(t) {
		s := s
		t.Run(s.name, func(t *testing.T) {
			covers := map[scrubSurface]bool{}
			for _, c := range s.covers {
				covers[c] = true
			}
			keep := map[string]bool{}
			for _, k := range s.keep {
				if !isAppScrubVocabulary(k) {
					t.Fatalf("keep names %q, which is not on the list", k)
				}
				keep[http.CanonicalHeaderKey(k)] = true
			}
			for _, name := range appScrubVocabulary {
				canon := http.CanonicalHeaderKey(name)
				// A final response: the header and both trailer shapes.
				for _, announced := range []bool{true, false} {
					resp := guardResponse(name, announced)
					switch {
					case s.final != nil:
						s.final(t, resp)
					case s.headers != nil:
						s.headers(resp.Header)
					case s.writer != nil:
						w := s.writer(&informationalCapture{h: http.Header{}})
						maps.Copy(w.Header(), resp.Header)
						w.WriteHeader(http.StatusOK)
						resp.Header = w.Header()
					}
					surf := surfUnannounced
					if announced {
						surf = surfAnnounced
					}
					// The announced names, as the hook leaves them: the proxy
					// builds the Trailer header it sends from resp.Trailer's
					// keys right after ModifyResponse, before the body is read,
					// so a name scrubbed only at close is already announced.
					if covers[surf] && announced {
						if _, ok := resp.Trailer[canon]; ok {
							t.Errorf("%s: %s still announced after the hook: %v", s.name, name, resp.Trailer)
						}
					}
					if resp.Body != nil {
						io.Copy(io.Discard, resp.Body)
						resp.Body.Close()
					}
					if covers[surfHeader] {
						v := resp.Header.Values(name)
						if keep[canon] && !slices.Equal(v, []string{"app"}) {
							t.Errorf("%s: %s on the %s is %q, want it kept", s.name, name, surfHeader, v)
						}
						if !keep[canon] && len(v) > 0 {
							t.Errorf("%s: %s left on the %s: %q", s.name, name, surfHeader, v)
						}
					}
					// The values, announced or not, once the body is read and
					// closed.
					if covers[surf] {
						if _, ok := resp.Trailer[canon]; ok {
							t.Errorf("%s: %s left as an %s: %v", s.name, name, surf, resp.Trailer)
						}
						if resp.Trailer.Get("X-Kept") != "1" {
							t.Errorf("%s: an ordinary %s stopped flowing: %v", s.name, surf, resp.Trailer)
						}
					}
				}
				// A 1xx block.
				if covers[surfInformational] {
					capture := &informationalCapture{h: http.Header{}}
					var w http.ResponseWriter = capture
					if s.writer != nil {
						w = s.writer(capture)
					}
					w.Header().Set("Link", "</a.js>; rel=preload")
					w.Header().Set(name, "app")
					if s.headers != nil {
						s.headers(w.Header())
					}
					w.WriteHeader(http.StatusEarlyHints)
					if len(capture.early) != 1 || capture.early[0].Get("Link") == "" {
						t.Fatalf("%s: 1xx blocks %v, want one with its Link", s.name, capture.early)
					}
					if v := capture.early[0].Values(name); len(v) > 0 {
						t.Errorf("%s: %s left on the %s: %q", s.name, name, surfInformational, v)
					}
				}
			}
		})
	}

	t.Run("no scrub names the vocabulary itself", func(t *testing.T) {
		checkVocabularySites(t)
	})
}

// vocabularySites are the non-test places allowed to delete, list or
// compare a vocabulary name by itself, with how often each does. None is a
// client-boundary scrub of a response:
//
//   - ServeHTTP and serveDemoTraffic delete a client's fill, acknowledgement
//     and expiry from the inbound REQUEST before any app or home sees it;
//   - serveAssetFillForHop deletes the far edge's assertion from the inbound
//     request, and replaces (ack) or withdraws (unack) the home's own
//     acknowledgement and expiry on a fill's response, which the app's
//     response reached already scrubbed;
//   - serveImageEntry withdraws the Carlos-Image it set itself when the entry
//     turns out to be gone;
//   - backhaulFillKeep and fillVocabularyKeep are the explicit keep sets the
//     scrubs pass to stripVocabularyExcept.
var vocabularySites = map[string]map[string]int{
	"ServeHTTP":            {"assetAckHeader": 1, "assetExpiresHeader": 1, "assetFillHeader": 1},
	"serveDemoTraffic":     {"assetAckHeader": 1, "assetExpiresHeader": 1, "assetFillHeader": 1},
	"serveAssetFillForHop": {"assetAckHeader": 2, "assetExpiresHeader": 2, "assetFillHeader": 1},
	"serveImageEntry":      {"imageHeader": 1},
	"backhaulFillKeep":     {"assetAckHeader": 1, "assetExpiresHeader": 1},
	"fillVocabularyKeep":   {"assetCacheHeader": 1},
}

// checkVocabularySites parses this package's non-test sources and fails on
// a vocabulary name used by itself in a Del or delete call, a composite
// literal, an == or != comparison or a strings.EqualFold call, beyond the
// counts in vocabularySites; and on any string literal spelling a
// vocabulary value outside the constant that declares it.
func checkVocabularySites(t *testing.T) {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]bool{}
	for _, v := range appScrubVocabulary {
		values[strings.ToLower(v)] = true
	}
	isVocabLit := func(n ast.Node) bool {
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return false
		}
		s, err := strconv.Unquote(lit.Value)
		return err == nil && values[strings.ToLower(strings.TrimSpace(s))]
	}
	fset := token.NewFileSet()
	var parsed []*ast.File
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		af, err := parser.ParseFile(fset, f, src, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", f, err)
		}
		parsed = append(parsed, af)
	}
	// The vocabulary's constants: each const whose value is a vocabulary
	// string. Their declarations are the only place those strings may be
	// spelled out.
	idents := map[string]bool{}
	declared := map[*ast.BasicLit]bool{}
	for _, af := range parsed {
		for _, d := range af.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.CONST {
				continue
			}
			for _, spec := range g.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, v := range vs.Values {
					if isVocabLit(v) && i < len(vs.Names) {
						idents[vs.Names[i].Name] = true
						declared[v.(*ast.BasicLit)] = true
					}
				}
			}
		}
	}
	if len(idents) != len(appScrubVocabulary) {
		t.Fatalf("found constants %v for the %d vocabulary entries", idents, len(appScrubVocabulary))
	}
	got := map[string]map[string]int{}
	note := func(site string, e ast.Expr) {
		id, ok := ast.Unparen(e).(*ast.Ident)
		if !ok || !idents[id.Name] {
			return
		}
		if got[site] == nil {
			got[site] = map[string]int{}
		}
		got[site][id.Name]++
	}
	for _, af := range parsed {
		for _, d := range af.Decls {
			site := ""
			switch d := d.(type) {
			case *ast.FuncDecl:
				site = d.Name.Name
			case *ast.GenDecl:
				if d.Tok == token.VAR {
					for _, spec := range d.Specs {
						for _, n := range spec.(*ast.ValueSpec).Names {
							site = n.Name
						}
					}
				}
			}
			if site == "clientScrubVocabulary" {
				continue
			}
			ast.Inspect(d, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.BasicLit:
					if isVocabLit(n) && !declared[n] {
						t.Errorf("%s: %s spells out a vocabulary name: use the constant, and appScrubVocabulary to scrub it",
							fset.Position(n.Pos()), n.Value)
					}
				case *ast.CallExpr:
					switch fn := n.Fun.(type) {
					case *ast.SelectorExpr:
						if fn.Sel.Name == "Del" && len(n.Args) == 1 {
							note(site, n.Args[0])
						}
						if x, ok := fn.X.(*ast.Ident); ok && x.Name == "strings" && fn.Sel.Name == "EqualFold" {
							for _, a := range n.Args {
								note(site, a)
							}
						}
					case *ast.Ident:
						if fn.Name == "delete" && len(n.Args) == 2 {
							note(site, n.Args[1])
						}
					}
				case *ast.CompositeLit:
					for _, el := range n.Elts {
						if kv, ok := el.(*ast.KeyValueExpr); ok {
							note(site, kv.Key)
							note(site, kv.Value)
						} else {
							note(site, el)
						}
					}
				case *ast.BinaryExpr:
					if n.Op == token.EQL || n.Op == token.NEQ {
						note(site, n.X)
						note(site, n.Y)
					}
				}
				return true
			})
		}
	}
	sites := map[string]bool{}
	for s := range got {
		sites[s] = true
	}
	for s := range vocabularySites {
		sites[s] = true
	}
	var names []string
	for s := range sites {
		names = append(names, s)
	}
	sort.Strings(names)
	for _, s := range names {
		if !maps.Equal(got[s], vocabularySites[s]) {
			t.Errorf("%s names the vocabulary by itself %v, want %v: a client-boundary scrub iterates appScrubVocabulary "+
				"(with an explicit keep set) and goes in guardScrubs; a request-side site is counted in vocabularySites",
				s, got[s], vocabularySites[s])
		}
	}
}
