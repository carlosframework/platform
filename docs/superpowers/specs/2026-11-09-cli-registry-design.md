# The CLI command registry (slice 4, project 1 of 3)

Status: rev 5, 2026-11-09. Astra round 3 of 3 (`CODEX-FINDINGS-cli-registry-R3.md`):
READY AFTER FIXES, no P1; its three P2s are applied in rev 5, marked
**(R3b-N)**. Review closed. Rev 2
applied the builder check (fresh Sonnet reading spec and code; points
marked **(builder N)**). Astra round 1 (`CODEX-FINDINGS-cli-registry.md`,
NOT READY: two P1s in the CLI enumeration family, three P2s) hit stopping
rule 2, since R3 of the earlier design had a P1 in the same family. Paul
chose option A, refuse up front (the rule in A0), and ruled on production
changes (C5). Rev 3 applied that and every round-1 finding, marked
**(R1-N)**. Astra round 2 (`CODEX-FINDINGS-cli-registry-R2.md`, NOT READY:
three P1s, one P2) hit rule 2 again on the tripwire; Paul cut the
tripwire. Rev 4 applies that and the other round-2 fixes, marked
**(R2-N)**. Slice 4 is the Carloku MCP
connector for Claude, approved by Paul 2026-11-09 in three projects: (1)
this registry, (2) the connector (OAuth sign-in, read tools generated from
the registry, deploy-from-files), (3) change tools and the confirmation
model. Design only; no product code in this branch.

Round history (the count follows the design, AGENTS.md "Stopping rules"):
this registry was section A of the slice 3 spec, reviewed by Astra three
times (`CODEX-FINDINGS-parity-guard.md`, `-R2.md`, `-R3.md`). Round 3 left
one P1 (R3-1: no argument model) and three P2s against it (R3-2 legacy
leaves, R3-3 legacy conformance, R3-4 mode qualifiers, the last already
applied in slice 3). Paul cut the registry to slice 4. This rev is a new
design that answers R3-1 to R3-3 by construction (section "Earlier
findings" at the end); its own review budget is three rounds.

Inputs: rev 3 section A (`2ad9b6e4`), the R3 findings, slice 3 as merged
(`fd68e4ee`: `parity/parity.tsv`, `internal/parity`, `docs/parity.md`,
`TestParityCLITopLevel` over `docsite.TopLevelCommands`), and a read-only
audit of every dispatcher, checked in beside this spec:
`docs/superpowers/notes/2026-11-09-cli-dispatch-audit.md` (cited below as
"audit A" and "audit B", with its file:line references).

## Why

Project 2 generates connector tools from the CLI, and the parity guard
should see every CLI command, not only the top-level word. Both need one
declaration of every command that the CLI really dispatches from. Rev 3
had that tree but let dispatch consume positional values, so handlers lost
them and commands whose deciding word follows flags (`steering --app a
--host h latency`) had no home (R3-1).

## What

1. `internal/clireg`: a tree of command nodes and the one dispatcher the
   `carlos` binary runs. Words that choose code are nodes. Everything after
   the last word goes to the leaf unchanged, exactly as today's
   `runX(args[1:])` hands it on.
2. An argument model on each leaf: the leaf's own flag registration,
   moved (not rewritten) into the node, so the flag set the leaf parses
   with is the flag set the schema is read from; its parse strategy named;
   and annotations for what a flag set cannot say (positionals, enums,
   required, secret).
3. Metadata for the connector on every leaf: effect (read, change,
   risky), scope (none, account, app, instance, fleet, deployment, box),
   audience, auth, locality, and whether it may become a tool.
4. The parity guard's CLI side read from the registry: every leaf path has
   a row, every row's CLI member is a real path, flag qualifiers name real
   flags, and the MCP column is filled from the registry.
5. A compatibility proof: a golden corpus recorded from the binary before
   the change and replayed after it, plus the rule that no leaf dispatches
   on a word (A0), held by an AGENTS.md rule and review.

## Goals

- Every existing invocation behaves exactly as today: stdout, stderr and
  exit code, including flags before positionals, interspersed flags, bare
  commands, `-h`, unknown words and their exit codes (audit A section 2,
  audit B "Hard cases").
- Project 2 can generate a tool schema for a leaf with no hand-written
  second description: name, summary, typed arguments, required or not,
  effect, and the flag that carries the account and app.
- A new command or subcommand cannot land without its parity row, now as
  a test rather than an AGENTS.md rule.

## Non-goals

- Changing any command's syntax, exit code or help text. The CLI's
  inconsistencies (exit 1 vs 2 for an unknown word, `-h` as an unknown
  word in some dispatchers, stray positionals silently ignored) are
  recorded, not fixed. A later tidy can change them, one listed behaviour
  at a time.
- Generating `usage()` or per-command help from the registry. The help
  text is reviewed copy and stays as written.
- The connector itself, how a tool call executes, and the confirmation
  model (projects 2 and 3). This project only declares what they read.
- The console binary's own command line (`cmd/console`). It is not the
  `carlos` CLI and has no parity rows.

## Anti-goals

- A second hand-kept list of commands, flags or arguments that can drift
  from what the CLI parses.
- Dispatch that consumes or rewrites arguments a handler later needs.

## Constraints

- Census: `internal/clireg` and every dispatcher it replaces are in the
  root binary (package main, `internal/cgroup`, `internal/host`,
  `internal/hostenv`, `internal/ops`, `internal/edge`, `internal/vet`,
  `internal/instanceexec`, `internal/dbreads`). Every build step that
  touches them runs `make census-card`, writes CLAIMS (class: argument
  routing; no root-read unit added) and needs the independent reviewer's
  approval before merge (AGENTS.md "The census"). The reviewer is Astra.
- `internal/clireg` imports only the standard library and
  `internal/cliflag`.
- Tests local to touched packages; CI runs the full suite.
- Secrets are never entered through the connector (Paul, 2026-11-09).
  The registry must make that checkable (C4).

## Design

### A. The tree and the walk

0. **The rule: no leaf dispatches on a word (Paul, 2026-11-09, option A;
   R1-1, R1-2).** A word that selects code is a node, everywhere, raw
   parsers included. A leaf may compare an argument only against the
   declared enum values of one of its positionals (a value, A4) or
   against flag spellings it parses itself (`raw`, B6); never against a
   word that picks a different behaviour. Every word-first descendant of
   a hand parser therefore becomes a node (B6 lists them), and only flag
   and value parsing stays raw. What holds the rule: the walk for every
   word it dispatches; `Validate` and the projection for the tree; and,
   for code inside handlers, the AGENTS.md rule (step 1 adds it: "a word
   that selects code is a `clireg` node; a leaf compares arguments only to
   its declared enum values, flag spellings or ordinary value checks")
   with branch and census review. There is no lint: Paul cut it after
   round 2 **(R2-1)**, since it kept failing on correct code, and this
   spec claims no mechanical proof for words inside handlers. Words the
   walk dispatches are fully enumerated by construction.

   **The one exception: box plumbing dispatchers (R2-2, R3b-2).** A
   dispatcher that runs on a box as root (`Auth: box-root`) or as the
   `carlos` service user (`Auth: box-service`) and does shared work before
   it reads its word, or reads its word together with its arguments,
   stays one `raw` leaf, and its word is an enum positional (A4) rather
   than a set of nodes, so its order of checks and every error it prints
   stay as they are, and the census sees no change to root-side code.
   These are `system guard-exec` (today `floorDisk`, the policy load and
   its checks run before the unknown-word arm, `guardexec.go:27-70`;
   enum `apply|recover|console|edge`), `system group-maintenance`
   (`maintenanceArguments` validates word and arity together and prints
   its help with exit 2, `group_maintenance_verbs.go:54`), `system files`
   (`Auth: box-service`: it refuses root and requires the `carlos` user,
   `claimfilesseed_command.go:79`; signal context and cleanup budget set
   before the word, `claimfilesseed_command.go:49`), `system host-env` (the `--group`
   pre-scan, `internal/hostenv/cli.go:38`) and `system named-units`
   (word and arity in one check, `unitops.go:96`). Their parity rows name
   the leaf (`system guard-exec`, as `parity.tsv:225` does today) and may
   qualify by value (`[apply]`). The args step for area 6 checks every
   other `box-root` dispatcher against this test and adds any it finds.

1. **Node.** `clireg.Node` has `Name`, `Aliases`, `Summary` (one line),
   `Children []*Node`, `Default` (below), `DefaultOn`, `Fallback`, `Run`,
   `Args` (section B), `Meta` (section C), `Transparent`, `When` and
   `NoUpdateHint bool`. A node is a *branch* (has children) or a *leaf*
   (has `Run`), never both and never neither. A node's ID is its path
   joined with single spaces (`config destinations add`); aliases never
   appear in IDs.
2. **The walk.** `clireg.Dispatch(root, args)` looks at `args[0]` at each
   branch:
   - a child's name or alias (and its `When` true): descend, drop that one
     word, repeat;
   - otherwise, if the branch has a `Default` and its `DefaultOn` admits
     this case (`absent`, `flag` for a word starting with `-`, `word` for
     any other word), run the default leaf with **all of the remaining
     arguments, unchanged** (the word that did not match included);
   - otherwise call `Fallback(args, consumed)`: the dispatcher's existing
     `default:` arm, moved verbatim (its usage text, stream, exit code,
     its message naming the word, and its handling of `help`, `-h`,
     `--help`, which may print and return normally with exit 0, as
     `system`'s does). `consumed` is every word the walk dropped,
     transparent words included, so a fallback can tell `system router`
     from bare `system` **(builder 3)**.
   At a leaf, `Run` receives every remaining argument unchanged. The walk
   never consumes a flag, a flag value or a positional. This is the whole
   difference from rev 3 and answers R3-1: no value is taken from the
   handler, and a word after flags is not a node (A4).

   **Default leaves** **(builder 9).** `Default` is either the name of a
   child (`canary`'s `deploy`, reachable as a word too) or an *unnamed*
   leaf reachable only as the default, whose ID is the branch's own ID
   (`instances`, `channels`, `releases`, `version`). An unnamed default is
   needed where naming the default would change parsing: a child named
   `registry` under `instances` would make `instances registry
   --registry x` parse a flag that today is never reached.
3. **What `Default` covers, from the audit.** `canary` (any non-verb,
   including a path, to `deploy`: audit A canary), `instances`, `channels`,
   `releases`, `pipeline` (`show`), `move` (`request`), `version` (bare
   print, all three cases), `config destinations` (`list`, on `absent` and
   `flag` only; an unknown word goes to the fallback's error),
   `email events` (on `flag`/`absent`/`word` to the non-`push` leaf),
   `skills` (a leaf with a `name` positional, no children). Each node's
   `DefaultOn` set is copied from the audit row, and the golden corpus (E)
   proves it.
4. **Words after flags are values, not nodes.** A word a leaf reads after
   parsing its flags (`steering ... latency|off`, `env exec-delivery file|off|inherit`, `instances set-assets
   <host> on|off`, `instance-exec <role> <iid>`, `store scan enforce
   on|off`, the post-flag `switch verb` in `system antivirus` and `system
   layout`) is an enum positional of that leaf (B3). The leaf's code is
   unchanged. Parity rows that need a row per value use a qualifier
   (`steering [latency]`), which the guard checks against the declared
   enum (D3).
   **`channels digests` (R3b-1)** is the opposite shape: its `on|off`
   counts only as the first argument, and only those two words are
   removed before flags are parsed (`channels_digests.go:160`); a
   trailing `on` is a stray positional and refused. It is a `raw` leaf
   with `on|off` as an enum positional, its parser unchanged (not
   `leading`, which lifts any non-flag word). The corpus pins
   `channels digests on -h`, `channels digests --account-id x on` and an
   unknown leading word followed by a bad flag.
5. **Word-first verbs whose handler is shared** (`system antivirus
   status|enable|disable|rotate-webhook-key`, `system layout
   status|migrate|revert`) become one child per word, each `Run` a closure
   passing the word the shared handler already takes. Two spellings of one
   handler are one child with an alias (`canary ls` alias `list`, `canary
   rm` alias `delete`, `config destinations ls`/`rm` likewise), since the
   handler's flag set name is the same for both **(builder 13)**.
   **Whole-function dispatchers** **(builder 1).** `billing`
   (`billing_cli.go:44`, inline cases after registering `--console`),
   `move` (`parseMoveArgs`/`moveMain`, `move.go:138`, which tests call with
   the verb inside `args`) and `devbox` (`c.run`, word switch plus its
   exit-code table) cannot hand each word a separate handler without
   splitting a function. In step 1 each of their leaves is a closure that
   re-prepends its word and calls the old function unchanged; the old
   function's word switch is split in that area's args step (until then
   the switch only ever sees the word the walk already chose).
   **Thin wrappers stay** **(builder 14).** `RunFleets`, `runDomains`,
   `RunApps`, `runDB`, `runSystem`, `runCanary` and any other dispatcher a
   test calls become one-line wrappers, `clireg.Dispatch(subtree, args)`,
   so the tests keep their entry points.
6. **Shapes the audit found, and their declaration (marked calls):**
   - `system router <verb>`: `router` is a *transparent* child
     (`Transparent: true`): the walk drops it once and continues at the
     parent's children; `system router` alone and `system router router`
     reach `system`'s fallback with the same message as today
     (`systemUnknownVerbMessage`). Transparent nodes have no ID and no
     row. **Call A6a.**
   - `ops host` exists only when `CARLOS_HOST_CLAIM` is set: the child has
     `When func() bool`; when false the walk treats the word as unmatched.
     `ops`'s other children are `boxops.Run`'s verbs (`litestream`,
     `restore-verify`, `hibernate-verify`, exported by `internal/ops`), and
     its fallback is `boxops.Run`'s unknown-verb arm, so `ops host` with
     the variable unset still prints `unknown verb host` and exits 2.
     Coverage includes the node regardless. **Call A6b.**
   - `move offline <verb>`: `offlineVerbs` (`move.go:1005`) is deleted;
     the eight verbs are `move offline`'s children, and the code that
     consulted the slice reads the registry's child list.
   - `system`'s two word lists (`systemVerb`'s case list and
     `runSystem`'s arms, audit B) become one child list.
   - `version target`, `releases retention|authorize`, `channels
     resign|digests` (dispatched inline in main's switch today) become
     children.
   - `help`, `-h`, `--help` at the top level: one leaf `help` with aliases
     `-h`, `--help`, `Audience: customer`, no `Args`, `Tool: never`. It
     keeps its parity row (`parity/parity.tsv:184`) and its heading
     (`docs/site/cli.md`, `### carlos help`) **(builder 7)**. Below the top
     level, help words stay inside each fallback, as today.
7. **The update hint** **(builder 2).** `noHintVerbs` (`update.go:67`)
   is deleted. `Dispatch` returns the path it ran, and `main` calls
   `maybeUpdateHint` unless some node on that path has `NoUpdateHint`.
   It is set on today's `noHintVerbs` top-level words; on `channels
   resign`, `channels digests`, `releases retention` and `releases
   authorize` (today they `return` from `main()` before the hint); and on
   `__demo-snapshot` and `__registry-child` (same). Handlers that exit
   still skip it. `canary_test.go:307` (reads `noHintVerbs`) and
   `update_test.go:83` (calls `maybeUpdateHint("ship")`) move to the path
   form.
8. **Refused by `clireg.Validate`** (one negative fixture each): branch
   and leaf at once, or neither; duplicate name or alias among siblings
   (counting a transparent child's lifted children); `Default` naming no
   child; `DefaultOn` empty with `Default` set; a branch with neither
   `Default` nor `Fallback`; `Audience: internal` on a word that is not
   `__`-prefixed; a leaf with `Args` but incomplete `Meta` (C1);
   annotations naming a flag the leaf's flag set does not register (B4).
   **When it runs** **(builder 6):** in a package-main test
   (`TestCommandTreeIsValid`), not at `init` and not at dispatch.
   Building every leaf's flag set reads defaults from the environment and
   files (`defaultRegistry()`, `cli.go:58`), which must not happen before
   the shim and the scrub, and costs every invocation. The root is built
   by `commandRoot()` (a function, `sync.Once`), first called after
   `ScrubEnvironment`; no package-level `var root`, so code that reads
   the tree (`move`'s offline verbs) cannot make an initialization cycle.
9. **The early phase.** `internal/cgroup` replaces its `switch os.Args[1]`
   with a map `Shims map[string]func([]string) int` (`ShimVerb: runShim`,
   `ProbeVerb`: a wrapper over `runProbe()`, **builder 15**), built from
   the existing constants; `RunShimIfRequested` keeps its name, its
   first-statement position in `main` and its `shimHooked` store, and
   dispatches from that map. The registry declares the early words from
   the same map's keys (`internal` leaves whose `Run` panics, since they
   can never be reached after the early phase). One source, so the
   enumeration cannot miss a shim word. `__demo-snapshot`,
   `__registry-child` and `__rootfs-check-*` become ordinary `internal`
   leaves; they keep running after the environment scrub and error
   writer, as today.
10. **Where subtrees live.** Packages outside main export their subtree
    (`host.SystemCommands() []*clireg.Node`, `vet.Command()`, and so on);
    package main assembles the root in one file, `commands.go`. `main()`
    becomes: early phase, `ScrubEnvironment`, error writer, bare-`carlos`
    check (unchanged), `clireg.Dispatch`, update hint.

### B. The argument model

1. **Moved, not rewritten** **(builder 5).** A leaf's `Args` is:
   - `Name` (the flag set's name, as today: `"canary ls"`),
     `ErrorHandling` (`ExitOnError` or `ContinueOnError`), `Output`
     (`stdout`, `stderr`, or `inv.Out` for leaves whose writer is
     injected, as `destinationsFlagSet(out, ...)` is) and `Usage` (the
     header passed to `flagUsage`, or none for leaves with Go's stock
     usage, such as `system seeds-floor`);
   - `New func() (bind func(*flag.FlagSet), run func(*Invocation) error)`:
     called once per dispatch, and once per schema read, it makes the
     leaf's state fresh (a local struct or closure variables, never
     package-level, so the projection, the corpus and `t.Parallel` tests
     cannot share it). `bind` is the leaf's existing registration code
     moved verbatim (`fs.String`, `appFlag`, `consoleOption`, shared
     registrars such as `gateFlags`, `ratelimitFlags`,
     `pipelineFlagSet`'s body), storing the returned pointers in that
     state; `run` is the rest of today's handler, reading them back.
   `clireg` creates the flag set with `Name`, `ErrorHandling` and
   `Output`, sets `fs.Usage` from `Usage`, calls `bind`, parses with the
   leaf's strategy and calls `run`. `Invocation` carries `FS` (the parsed
   set, for `flagWasSet`, `fs.Visit`, `applyDestinationFlags`), `Pos`
   (`fs.Args()`, or the strategy's positionals), `Lead` (the `leading`
   strategy's lifted word), `Raw`, `Out` and `Err`. Registrars that
   create their own flag set (`destinationsFlagSet`, `pipelineFlagSet`)
   split into a set-free `bind` part and the declared `Name`/`Usage`.
   Side effects of registration stay (`consoleOption` still points `-d`
   at the package-level `destinationFlag`), and since only the dispatched
   leaf's `bind` runs in production, nothing else is registered.

   **Errors** **(builder 4).** Today some parents map their children's
   errors: `RunAuth` prints `carlos auth <word>: <err>` and exits 1, `-h`
   included (`auth.go:90-109`); `RunConfig` maps `flag.ErrHelp` to 0, a
   flag error to 2 and others to 1; `billing` maps `ErrHelp` to 0 and
   others to `log.Fatalf`; `devbox` has its own table
   (`devbox_cli.go:310-328`); `accounts plan` maps `ErrHelp` to 0. A
   branch keeps that mapping as `OnError func(path []string, err error)`,
   moved verbatim, and `clireg` calls the nearest one on the path when
   `run` (or a `ContinueOnError` parse) returns an error. A branch with no
   `OnError` and a leaf returning a non-nil error is refused by
   `Validate`; leaves that exit by themselves (`log.Fatal`) keep doing so.
   In step 1, before `Args` exist, the same mapping sits in the leaf's
   `Run` closure (the parent's helper wrapping the old handler).
2. **Parse strategies are the existing helpers, moved verbatim:** `std`
   (`fs.Parse`, stops at the first non-flag: the majority, and positionals
   before flags keep failing as today, audit B (6)); `interspersed`
   (`parseInterspersed` from `config_cli.go:182`, including its handling
   of `--`); `leading` (`leadingArg`, `apps_swap.go:91`); `iplast`
   (`ipLast`, `geo_cmd.go:95`); `raw` (the leaf parses `inv.Raw` itself).
   The two hand-copied loops in `instances_assets.go` and
   `instances_pages.go` become `interspersed` only if the builder shows
   them identical, including `--`; otherwise `raw`. **Call B2.**
3. **Positionals are annotations:** `Positionals []Positional{Name,
   Summary, Enum []string, Required, Variadic}`. The leaf still reads
   `fs.Args()` itself. Free text where meaning depends on other input
   (`channels resign [<app>] <channel>`, `releases authorize`, `auth
   default [<url>]`) goes in the positional's `Summary`; such a leaf sets
   `Meta.Tool` to a refusal unless project 2 writes an explicit mapping.
4. **Flag annotations** for what a flag set cannot say: `Required
   []string`, `Enum map[string][]string`, `Secret []string` (C4), `Scope`
   bindings (C2). Each name must be registered by the leaf's `bind` (A8), so an
   annotation cannot name a flag that does not exist. Types come from the
   flag set: `IsBoolFlag`, and `flag.Getter`'s value type for string, int,
   duration and so on; a custom `flag.Value` without `Getter` is a string.
   Aliases (`-a`) come from `cliflag.Aliases` and are not separate
   schema entries. **Repeatable flags (R1-5):** a value type that
   accumulates (`multiFlag` in `logs.go:48`, used by `logs --field`)
   implements `clireg.Repeatable` (`Repeatable() bool`); the projection
   shows it as a list of its element type, and a generated call passes one
   occurrence per element, none when the list is empty. A test sets such
   a flag twice through the leaf's own flag set and checks both values
   survive, so the interface cannot be claimed by a value that overwrites.
   A custom value that is neither a `Getter` nor `Repeatable` is a single
   string.
5. **What the annotations do not promise.** The handler still enforces
   required and enum rules itself, with today's messages and exit codes.
   An annotation that is wrong makes a generated tool call fail with the
   handler's own error; it cannot make the CLI accept or run anything new.
   The one annotation with a safety role, `Secret`, is checked from the
   other side (C4). Enum annotations on payload values are schema only;
   the code that reads them is held by A0's rule and review.
6. **Raw leaves: flags and values only (A0, R1-1).** A `raw` leaf parses
   its own flags and values, unchanged, including today's bugs (`store
   scan enforce -a on`, audit B (1)). It never chooses between
   subcommands: every word a hand parser used to dispatch on is a node,
   and the raw leaf is what runs at the end of that path. The hand
   parsers and the nodes their words become (audit B lines cited):
   - `system demos` (`system_demos.go:19`): children `status`,
     `serving`, `takedown`, `takedown-status`, and `reports` (a branch:
     child `resolve`, and an unnamed default on `absent`/`flag`/`word`
     for the list). Each leaf runs today's manual flag loop and its
     after-loop checks, unchanged; `serving`'s `on|off` is an enum
     positional. Today every error, an unknown verb included, prints
     `systemDemosInvalid` and exits 2, and `help`/`-h`/`--help` as the
     only argument prints to stdout and exits 0: `demos`'s fallback does
     exactly that, and so does each leaf for its own errors, so the order
     in which a bad verb and a bad flag are noticed cannot show
     (every case prints the same text and code). The corpus has cases for
     a bad verb with a bad flag, both orders.
   - `system box`: children `role` (raw leaf: `roleArgs`, `<box> <role>`
     then optional `--console V`) and `publish-record` (std leaf);
     `system group`: child `role`. Fallback: `systemUsage`, exit 2.
   - `system guard-exec`, `system group-maintenance`, `system files`,
     `system host-env`, `system named-units`: not split; one raw leaf
     each with an enum positional (A0's root-run exception, R2-2). The
     corpus pins `guard-exec` with an unknown word under both
     configurations (`CARLOS_RELEASE_PUBKEY` unset, and a test key), and
     the spellings it re-execs (`system apply [--recover]`, `agent`).
   - `ops host`: child `resolve` (raw leaf, `hostclaim_cli.go:52`).
   Raw leaves keep ordinary value checks (`args[1] == ""` at
   `system_demos.go:184`, `instance-stop`'s empty pid at
   `stop_linux.go:52`): A0 allows them **(R2-1)**.
   Raw leaves with no words to lift: `system floor-allows-prev`,
   `instance-control`, `instance-exec` and `instance-exit` (the role is
   an enum positional), `instance-stop`, `agent`, `edge`, `adopt`
   (startup work before `fs.Parse`, `agent.go:5643-5671`, **builder
   12**), `run` (`--` split), `store scan enforce` (`on|off` is an enum
   positional), and any other leaf the args step finds doing work before
   its parse. Raw leaves carry positional and flag annotations as text
   only and can never become tools (C3). All but `run` and `store scan
   enforce` are box-local, operator or internal. **Call B6.**

### C. Metadata for the connector

1. **Required on every leaf with `Args`:** `Effect` (`read` | `change` |
   `risky`), `Scope` (`none` | `account` | `app` | `instance` | `fleet` |
   `deployment` | `box`), `Audience` (`customer` | `operator` |
   `box-local` | `internal`), `Auth` (`none` | `console-login` |
   `operator` | `box-root` | `box-service`, the `carlos` service user on
   a box), `Locality` (`api`: the command's effect is a
   console API call; `local`: it reads or writes this machine, such as
   `config`, `update`, `devbox`, `auth login`; `box`: it runs on a host),
   `Tool` (C3). Before a leaf's args step (F), only `Audience` is required.
2. **Scope binding (R2-4).** `Scope` names what carries each part:
   `account` binds `--account`/`--account-id` (`accountFlags`); `app`,
   `instance` and `fleet` each bind either a flag (`--app`, `--host`,
   `--fleet`) or a declared positional, the leading one included (`apps
   delete <app>` registers no `--app`, `apps.go:243`; `instances set
   <host>` takes the leading positional, `instances_updates.go:96`).
   Where a leaf accepts both (`apps set` takes `<app>` or `--app` and
   refuses two different names, `apps_swap.go:100-114`), the binding names
   the one form project 2 fills, and the other is listed so the connector
   never sets both. `Validate` checks each binding names a flag the leaf's
   `bind` registers or a positional it declares. Project 2 uses the
   bindings to fill these from the connection's picked accounts and
   refuse any other.
3. **`Tool`:** `eligible`, or `never` with a reason. `eligible` requires
   `Audience: customer`, `Locality: api`, a strategy other than `raw`, no
   positional whose meaning depends on other input (B3), no required
   `Secret` flag, and no `Sensitive` mark (C4); `Validate` refuses
   anything else. Optional `Secret`
   flags are dropped from the generated schema. The tool name is the ID
   with spaces as underscores (`apps_set`, `apps_build-probe`), within
   MCP's 64-character name limit (checked).
4. **Secrets, at the leaf (R1-4).** `Meta.Sensitive` marks a leaf that
   reads a secret by any route (`flag`, `positional`, `stdin`, `prompt`)
   or prints a credential (`prints`), each with a one-line reason. Either
   makes `Tool: eligible` invalid (C3), whatever its flags say. A
   regression test names the leaves that must carry it and must be
   `never`, at least: `secrets set`, `secrets genkey`, `gate set`
   (password on stdin, `gate_cli.go:119`), `services create` and
   `services rotate` (print a token, `services.go:284`), `fleets
   create`, `fleets add-box` and `fleets rotate-token` (box tokens print
   once), `email credentials create`, `release-keygen`, `proof keygen`,
   `relay keygen`; the args step for each area adds any others it finds.
   As a supplementary check, a test lists every leaf whose flag set
   registers a flag whose name contains `password`, `secret`, `token` or
   `key` and requires `Secret` on that flag or an explicit `NotSecret`
   with a reason.
5. **Effect classification rule.** `read` changes nothing; `risky` is
   irreversible or loses data (delete, purge, restore over, revoke),
   changes who can reach or administer something (roles, tokens, gate,
   protection off, domains detach), moves money (billing, packs) or
   touches a whole account; `change` is every other write. **Paul,
   2026-11-09:** deploying, promoting, rolling back and restarting an
   app's production are `change` (Claude acts and reports); deletions
   stay `risky`. A flag or enum value can raise a leaf
   (`RiskyWhen: {"--yes": ..., "off": ...}`); nothing lowers one.

### D. The parity guard, from the registry

1. **A projection file.** `parity/cli.tsv` holds one line per node that
   runs (every leaf, named or unnamed default), with ID, audience, effect,
   scope, tool name, and declared flags and enum values. Nothing outside
   package main can import the tree **(builder 10)**, so the writer is a
   package-main test: `TestCLIProjection` fails if the file is stale and
   rewrites it under `-update`; `make parity-doc` runs `go test -run
   '^TestCLIProjection$' -update .` before its existing generator. It is
   the only bridge: `internal/parity` and `internal/docsite` read this
   file and never import package main. No hidden CLI word writes it.
2. **Coverage, replacing `TestParityCLITopLevel`:** every non-internal
   projected ID is some row's CLI member (with or without qualifier);
   every row's CLI member is a projected ID or an `internal` early word.
   Below the top level nothing is hand-kept any more. Fixtures: removing a
   leaf's row fails while its parent's row remains (the R3-2 case);
   a row naming `apps source delete` fails (the R3-3 case).
3. **Qualifiers (R3b-3).** A qualifier is split on commas and each
   component trimmed. A component starting with `-` must name a flag the
   leaf declares (`[--swap,--swap-concurrency]`); other components are
   free text, so mixed qualifiers keep working (`env set [--environment,
   existing bundle]` and `[--environment, new bundle]`,
   `parity.tsv:51`, stay positive fixtures; a mixed qualifier naming an
   undeclared flag is the negative one). Flags are checked only once the
   leaf has `Args`; a single-word qualifier that matches one
   of the leaf's enum values is checked as that value; other word
   qualifiers stay free text (slice 3 C2, R3-4).
4. **The MCP column** is filled from `parity/cli.tsv`: the tool names of
   the row's eligible CLI members, comma-separated, or empty. The guard
   fails when it differs. Until project 2 ships, `docs/parity.md` heads
   the column "MCP tool (planned)".
5. **Audience and status (R2-3).** The guard checks one line, customer
   versus outside: a leaf with `Audience: customer` must appear in at
   least one row with a customer status, and a leaf with an outside
   audience (`operator`, `box-local`, `internal`) may appear only in rows
   with outside statuses, any of them. Which outside status a row carries
   is the row's call, since one leaf's flag-selected modes can differ
   (`status [--instances,--layout]` and `status [--live]` are `operator`,
   `parity.tsv:191-192`; `status [--dry-run]` is `box-local`,
   `parity.tsv:226`; the leaf is `operator`). Those three rows are the
   positive fixture; a `customer` leaf in only an `operator` row, and an
   `operator` leaf in a `both` row, are the negative ones. Today's
   statuses are unchanged.

### E. Compatibility proof

1. **The golden corpus** **(builder 11).** A package-main test,
   `TestCLIGolden`, derives argv lists from the tree (only package main
   can read it): for every branch, bare, `help`, `-h`, `--help`, an
   unknown word and an unknown flag; for every leaf, `-h` and an unknown
   flag; and for each leaf with `Args`, its own `GoldenArgs` (written by
   hand in the args step, since only the leaf's author knows which values
   fail before any I/O): the positional-first, flags-first, interspersed
   and `--` forms its strategy accepts. Nodes marked `Golden: skip` with a
   reason (daemons such as `edge`, `agent`, `relay serve`; anything that
   would touch a box or the terminal) are listed in the file as skipped.
   Also, for every alias, the same cases spelled with the alias; for
   every transparent word, the cases with it (`system router ...`,
   `system router` alone, `system router router`); and for every node
   with `When`, its cases with the condition true and false (`ops host`
   with `CARLOS_HOST_CLAIM` set and unset) **(R1-3)**.
   **Environment (R1-3).** Each case starts from an empty environment and
   gets exactly: `PATH` (the test's own), `HOME` and the working
   directory (an empty directory under `$TMPDIR`), `TMPDIR`, `LANG=C`,
   `HTTP_PROXY`/`HTTPS_PROXY` pointed at a closed local port (any
   network attempt fails at once and the same way), and the case's own
   variables (a `When` case's switch). Nothing inherited reaches the
   binary, so `rootaws`'s scrub alert (`environment.go:59`) and any
   `CARLOS_*` or `AWS_*` setting cannot change stderr. A case has a
   10-second limit, and running past it **fails** the test. The only
   skips are nodes marked `Golden: skip` with a reason, listed in the
   file and reviewed with the branch. It records stdout, stderr
   and exit code, with `log`'s date-time prefix (`^\d{4}/\d\d/\d\d
   \d\d:\d\d:\d\d `) and the temporary paths normalised, on record and
   on replay alike.
2. **Record once, replay always.** `go test -run '^TestCLIGolden$'
   -record -base <sha> .` extracts the base commit with `git archive`
   into a directory under `$TMPDIR`, builds it there, runs the cases, and
   writes `testdata/clireg-golden.tsv`; it removes the directory after.
   Without `-record` the test replays the file against the current binary
   (`sharedCarlos`, already built by `main_test.go`). Step 1 records
   from its merge base; each args step adds its leaves' `GoldenArgs` cases
   recorded from its own merge base. A step that changes behaviour on
   purpose re-records and lists each changed line in its PR; project 1
   itself changes none.
3. **No word-dispatch lint.** Rev 3's tripwire (E3) is cut (Paul,
   after round 2; A0).

### F. Migration

The guard covers every path the walk dispatches once the words are in the
registry (with A0 holding the words inside handlers), so the words go
in one branch and the arguments follow by area. **Call F0:** no legacy
adapter, no opaque nodes; this removes R3-2 and R3-3 rather than patching
them.

- **Step 1, words (one branch, one census card).** The AGENTS.md rule
  (A0), `internal/clireg`
  (walk, `Validate`, `Invocation`, strategies, `OnError`), every
  dispatcher's `switch` turned into nodes (about 50 dispatchers and their
  nested ones, audit A and B), `Run` on each leaf as
  `clireg.RawArgs(...)` over the old handler (unchanged, receiving its
  args, wrapped in the parent's error mapping where one exists), the
  early phase (A9), `commandRoot()` in `commands.go`, `NoUpdateHint`
  (A7), the corpus recorded from the merge base and replayed (E1-E2), the
  raw parsers' words lifted into nodes (B6), `parity/cli.tsv` and the new coverage
  guard (D2, D5), the docsite move (G), and the parity rows the full
  coverage newly demands. Built as one task per area so each commit is
  reviewable; merged once so the guard never has a half state. Only
  `Audience` is required on leaves here.
- **Steps 2 to 6, arguments by area** (each one branch and census card):
  (2) apps, appconfig, env, secrets, features, assets, domains, routes;
  (3) instances, sidecars, schedule, db, logs, errors, availability,
  analytics, geo, explain; (4) ship, deploy, canary, promote, rollback,
  channels, pipeline, releases, version, skills, gate, ratelimit,
  protection, steering; (5) store, email, relay, services, fleets,
  accounts, auth, billing, ledger, devbox, config, update; (6) system,
  ops, move, economics, proof, status, the host, edge, vet and
  instanceexec subtrees. Each moves registration into `Args.New` (B1),
  names the strategy, writes annotations, metadata and `GoldenArgs`,
  splits its area's whole-function dispatchers, and replays the corpus. Customer areas go first because
  project 2 needs them.
- **Step 7:** `RawArgs` is allowed only on `raw`-strategy leaves (B6);
  `Validate` refuses it elsewhere.

### G. Docsite

`docsite.TopLevelCommands` and `cliscan.go` are deleted. Their three
callers (`internal/docsite/cli_test.go`, `fences_test.go`,
`internal/parity/repo_test.go`) read the top-level projection from
`parity/cli.tsv` (non-internal, non-alias top-level names). Step 1's
corpus of the projection is pinned against today's scanner output in a
one-off assertion, so the move changes no doc check; the scanner's
non-vacuity test becomes one on the file (at least 20 commands; `ship`,
`deploy`, `fleets` present; no `-h`). `canary_test.go`'s string search of
`main.go` becomes a registry lookup that `canary` is a branch with a
`deploy` default.

## Calls made (the builder may question any of these)

- **A2/F0:** dispatch consumes words only; no legacy adapter; words
  migrate in one branch.
- **A3:** branches with a default keep today's absorbing behaviour exactly,
  per-case (`DefaultOn`).
- **A4:** words after flags are enum positionals, not nodes.
- **A6a, A6b:** `system router` is transparent; `ops host` is conditional.
- **A9:** shim words enumerated from cgroup's own map.
- **B1:** registration moves into the node (`Args.New`) rather than being redeclared
  in a schema DSL, so help output and parsing cannot change.
- **B2, B6:** hand loops and hand parsers keep their flag and value
  parsing (`raw`) unless proven identical; their words become nodes (A0).
- **A0 (R2-2):** root-run dispatchers with shared pre-dispatch work stay
  one raw leaf with an enum positional; the area-6 args step finds any
  others.
- **D5 (R2-3):** the guard checks customer versus outside only; the
  outside status is the row's call.
- **C2 (R2-4):** a binding names one flag or positional; where a leaf
  takes both, the other is listed so the connector never sets both.
- **C4:** `Sensitive` is a leaf-level mark covering stdin, prompts and
  printed credentials, with a named regression list.
- **C3:** tool eligibility is decided in the registry, refused for raw,
  local, secret-taking and ambiguous-positional leaves.
- **D1:** one generated projection file is the bridge to `internal/parity`
  and `internal/docsite`.
- **E2:** byte-for-byte is checked by replay against the base binary, not
  argued.
- Help text, exit-code inconsistencies and silent stray positionals are
  preserved (Non-goals).
- From the builder check: `Fallback(args, consumed)` (A2); unnamed
  default leaves (A2); whole-function dispatchers wrapped in step 1 and
  split in their args step (A5); the update hint skipped per path (A7);
  `Validate` in a test and the root built lazily after the scrub (A8);
  `Args.New` with fresh per-dispatch state and `OnError` per branch
  (B1); the projection written by a package-main test (D1); hand-written
  `GoldenArgs` and a closed proxy for the corpus (E1); `help` stays a
  customer row (A6).

## Paul's rulings (2026-11-09)

1. **Option A after round 1 (stopping rule 2):** refuse up front. No leaf
   dispatches on a word; every word-first descendant of a raw parser is a
   node; raw parsing only for flags and values; the AGENTS.md rule and
   branch and census review hold dispatch inside handlers (A0, B6).
3. **Option A after round 2 (stopping rule 2 again):** cut the tripwire.
   Walk-dispatched words stay fully enumerated; payload enums keep their
   schema annotations (A0, E3). Root-run dispatchers with shared
   pre-dispatch work stay one raw leaf with an enum positional; audience
   is checked customer versus outside, per row; scope bindings name a
   flag or a positional.
2. **Production changes are `change`:** deploy, promote, rollback and
   restart of an app's production act and report; deletions stay `risky`
   (C5).

## Earlier findings, where they went

- **R3-1 (no argument model; P1):** A2 (walk consumes words only; leaf
  gets all arguments), A4 (post-flag words are enum positionals), B1-B2
  (values arrive through the leaf's own flag set and strategy), E1
  (positional-first, flags-first and interspersed fixtures).
- **R3-2 (legacy leaves without `Run`):** no legacy adapter (F0); every
  leaf has `Run`; D2's fixture covers a leaf row removed under a kept
  parent.
- **R3-3 (string presence is not path conformance):** no declared legacy
  trees; paths are what the walk dispatches; D2's `apps source delete`
  fixture.
- **R3-4 (mode qualifiers):** already in slice 3; D3 adds checking where
  a qualifier names a flag or enum value.
- **R3-5 (console scanners):** slice 3, unaffected.
- **R1-1 (raw leaves dispatch words; P1):** A0 and B6: every word of a
  hand parser is a node; raw parsing for flags and values only.
- **R1-2 (lint misses forms, flags manual flag parsers; P1):** the lint
  is cut (A0, Paul after round 2); the rule is held by AGENTS.md and
  review.
- **R1-3 (corpus):** E1: alias, transparent and `When` cases; empty
  environment plus an explicit list; timeouts fail; reviewed skips only.
- **R1-4 (secrets):** C3 and C4: leaf-level `Sensitive`, named
  regression list.
- **R1-5 (repeatable flags):** B4: `clireg.Repeatable`, checked by
  setting twice.
- **R2-1 (tripwire rejects kept value checks; P1):** tripwire cut (A0,
  E3); B6 notes value checks are allowed.
- **R2-2 (guard-exec fallback reorders root checks; P1):** A0's root-run
  exception; B6; corpus cases under both configurations.
- **R2-3 (one audience vs the status rows; P1):** D5, with today's three
  status rows as the positive fixture.
- **R2-4 (positional scope targets):** C2.
- **Round 3 (READY AFTER FIXES):** R3b-1 `channels digests` kept raw
  with its leading-only parser (A4); R3b-2 `system files` is
  `box-service`, not `box-root` (A0, C1); R3b-3 mixed qualifiers checked
  per component (D3).
