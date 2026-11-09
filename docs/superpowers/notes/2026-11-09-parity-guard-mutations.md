# Parity guard, Task 2: mutation checks

Each mutation was applied by hand to the tree at 90c76253 (plus the scan
fix in e9d1a97b for mutation 8 and its rerun of 6), the named tests were
run with `go test ./internal/console/ -count=1 -run '<tests>'`, and the
file was restored with `git checkout` before the next one. None of them is
in the committed tree.

| # | Mutation | Failing test | Message |
|---|----------|--------------|---------|
| 1 | `GET /api/cli/apps` declared `Kind: kindPlain` | TestAuthCLIFamilyResolvesOnlyPersons (any test that scans) | `GET /api/cli/apps at routedecls.go:428:2: declared kindPlain, bypassing the role gate` (and `a plain declaration with Allow, Target or Refused, which only cli kinds read`) |
| 2 | `s.mux.HandleFunc("GET /x", s.handleHome)` added in NewServer | TestClaimConsoleMuxHasOneRegistrar | `mux registration outside registerRoute: server.go:1945:2` |
| 3 | `s.registerRoute(routeDecl{Pattern: "GET /y", Handler: (*Server).handleHome}, s.handleHome)` added in NewServer | TestClaimConsoleMuxHasOneRegistrar; TestRouteDeclsMatchRegistrations | `registerRoute outside registerDecls and the helpers forwarding to registerRoute: server.go:1945:2`; `configuration 0: GET /y is registered but no declaration whose gate holds names it` (one line per configuration). Every scanner test (checked with TestAuthCLIFamilyResolvesOnlyPersons) also reports `a routeDecl literal outside routeDecls at server.go:1945:18; every route is declared in routeDecls`. |
| 4 | `GET /api/cli/apps` given `Allow: svcrole.Set{}` | TestEveryCLIDoorNamesItsRoles (all six subtests) | `doors registered with an empty role set: got [... "GET /api/cli/apps" ...], want [...]` |
| 5 | `Gate: gateHostClaim` dropped from `POST /api/cli/ops/hosts/{host}/resolve` | TestEveryCLIDoorNamesItsRoles | `POST /api/cli/ops/hosts/{host}/resolve: declared with gate "", want gateHostClaim` (and the per-configuration presence checks) |
| 6 | `handleCLIWhoami` calls `s.store.CLIPrincipal(bearer(r), time.Now())` | TestAuthCLIFamilyResolvesOnlyPersons | `GET /auth/cli/whoami: resolves a bearer through CLIPrincipal at authcli.go:1365:17 — the /auth/cli/ family must go through cliUser, which answers only for a person` |
| 7 | `GET /auth/cli/whoami` declared `Build: func(s *Server) http.HandlerFunc { return s.handleCLIWhoami }` | TestAuthCLIFamilyResolvesOnlyPersons | `GET /auth/cli/whoami: handler is neither a (*Server) method expression nor a Build returning a function literal; this test cannot see inside it` |
| 8 | `_, _ = principalFrom(r.Context())` in the `GET /healthz` Build literal's inner body | TestAuthCLIFamilyResolvesOnlyPersons | `GET /healthz: resolves a bearer through principalFrom at routedecls.go:367:11 — ...` |
| 9 | `POST /auth/cli/revoke` declaration removed | TestAuthCLIFamilyResolvesOnlyPersons | `POST /auth/cli/revoke: not found as a plain declaration; either it moved or the walker is broken` |
| 10 | `gateDemo.holds` returns false | TestRouteDeclsMatchRegistrations | `GET /api/box/demo-builds: no configuration registers it (gate "demo" never holds)` (one per demo declaration) and `gate "demo" is never on in the configuration matrix` |
| 11 | `mux := s.mux; mux.HandleFunc("GET /api/cli/unlisted", s.handleHome)` added in NewServer (Task 2 review R1 P1) | TestClaimConsoleMuxHasOneRegistrar; every scanner test (checked with TestAuthCLIFamilyResolvesOnlyPersons) | `mux registration outside registerRoute: server.go:1946:2`. Before the fix this passed: the scan only recognised a receiver field named `mux`. |
| 12 | `instanceupdates.Mount(s.mux, "unlisted", nil, nil)` added in NewServer (Task 2 review R2) | TestClaimConsoleMuxHasOneRegistrar; every scanner test (checked with TestAuthCLIFamilyResolvesOnlyPersons) | `mux referenced at server.go:1946:24: the console's mux is reached only through registerRoute`. Before the fix this passed: Mount calls HandleFunc in another package. |
| 13 | In NewServer, `m := http.NewServeMux()`, `instanceupdates.Mount(m, "probe", ...)`, and the Server literal's `mux: m` (Task 2 review R3) | TestClaimConsoleMuxHasOneRegistrar; every scanner test (checked with TestAuthCLIFamilyResolvesOnlyPersons) | `mux set at server.go:1862:3 to something other than a fresh http.NewServeMux(): the console's mux is reached only through registerRoute` |
| 14 | After registerDecls in NewServer, `next := s.handler` and a second `s.handler = http.HandlerFunc(...)` wrapping it (Task 2 review R3) | TestClaimConsoleMuxHasOneRegistrar; every scanner test (checked with TestAuthCLIFamilyResolvesOnlyPersons) | `the served handler is assigned 2 times; it is assigned exactly once, in NewServer` |

## What the mutations found

Mutation 8 first PASSED. `assertBodyResolvesOnlyPersons` matched only
selector expressions, and `principalFrom` is a package function, so a call
of it is a bare identifier the scan never saw. That gap predates this
branch (the old scanner had the same match). e9d1a97b makes the scan match
identifiers, which covers selector names too; mutation 8 then failed as
shown, and mutation 6 was rerun and still fails.

Mutation 11 comes from the Task 2 review (round 1, P1). The registrar scan
now rejects every selector named Handle or HandleFunc outside registerRoute,
whatever the receiver and whether it is called or taken as a value, and
TestRegistrarViolationsRefusesAliases plants the alias, a method value of
HandleFunc, http's default mux (call and package-level var), a helper method
value and a mux registration in another Server method.

Mutation 12 comes from the Task 2 review (round 2). Rather than another
registration pattern, the registrar scan now holds one boundary: in
non-test console code a selector named mux appears only inside
registerRoute and in NewServer's perf.Middleware(...)(s.mux) wrap, and the
field is set only in NewServer's literal. TestClaimConsoleMuxHasOneRegistrar
also checks Server's only *http.ServeMux field is the unexported mux.
TestRegistrarViolationsRefusesAliases adds an external Mount, an alias, a
reassignment, a function argument, a getter and a literal outside NewServer.

Mutations 13 and 14 come from the Task 2 review (round 3). The scan now
also requires the mux field to be set to exactly `http.NewServeMux()`, the
middleware wrap to be the one assignment of s.handler in NewServer through
the imported perf package (no identifier perf is declared in the
package), s.handler to be assigned exactly once, and Server to embed no
routing field. Its stated scope: routes added by ordinary means; code
written inside the package to evade it (shadowing it does not model,
reflection, unsafe) is left to code review.
