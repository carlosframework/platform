# Rootfs apps: copy deck (approved)

Every user-facing string of the rootfs apps series (#366), assembled verbatim
from the string tables of plans 1 to 6 (`2026-10-24-rootfs-apps-[1-6]-*.md`).
Paul reviews it with the `copy-review` skill before any task writes a string:
Plan 1 Task 1 stops for that review. The gate is `approved_rootfs_copy_test.go`
(Plan 1 Task 1), which reads the run deck's format: columns id, file, text,
status. Ids are canonical: `RFS-<plan>-C01` to `C99`, then `C100` onward
(Plan 4 runs to C138).

Approved 2026-10-24 by delegation: Paul asked for a Luna copy pass instead of a string-by-string review (LUNA-COPY-REVIEW-ROOTFS.md); RFS-4-C127 was edited by Claude.

Added 2026-10-30 by the Plan 6 preflight: RFS-6-C47, revised to keep `--egress-allow` and `--size`, and RFS-6-C65, new. Paul approved both unchanged in his copy review the same day. The gate's inventory (`rootfsCopyIDs`) gained RFS-6-C65 in the same commit.

Added 2026-10-31: RFS-6-C66 to C69, the copy gaps Plan 6 Tasks 4, 9 and 12 left. Paul approved all four unchanged in his copy review on 2026-10-31. RFS-6-C66 supersedes the first line of the approved `zdd.apps-set.usage` and `GAP-2`; those records now hold its text and say so. The gate's inventory (`rootfsCopyIDs`) and built list (`rootfsCopyBuilt`) gained all four in the same commit.

Added 2026-10-31: RFS-6-C70 to C74, the copy gaps Plan 6 Task 13 left (Astra's P2 4 and the concerns of its report): the console line of carlos help, three reasons for RFS-6-C21 and the line for a signal after a session started. Paul approved all five unchanged in his copy review on 2026-10-31. The gate's inventory (`rootfsCopyIDs`) and built list (`rootfsCopyBuilt`) gained all five in the same commit.

Added 2026-10-31: RFS-6-C75, the line for a terminal a session could not restore (Task 13 fix round 1, Astra's re-review). Paul approved it unchanged in his copy review on 2026-10-31. The gate's inventory and built list gained it in the same commit.

Added 2026-11-01: RFS-6-C76 to C84, the Activity sentences for terminal session rows (they read "Recorded interactive-start" before), found when Paul checked the session audit rows after Plan 6's dev checklist. Paul approved all nine unchanged in his copy review on 2026-11-01.

Amended 2026-12-03: RFS-4-C151, RFS-6-C58, RFS-6-C60 and RFS-6-C61 now hold the docs passages as the interactive passkey gate rewrote them (feat/interactive-approve). Approved by delegation in the Luna copy pass for that change (docs/superpowers/specs/LUNA-COPY-RESULT-INTERACTIVE-PASSKEY.md, rows DOC-rootfs-1, DOC-cli-10, DOC-cli-1 and DOC-cli-14), applied verbatim in dd884ea8d.

Amended 2026-12-22: RFS-6-C58 now says that a deploy or restart leaves an open session on its build (#2090, console sessions survive deploys). Approved by delegation in the Luna copy pass for that change (docs/superpowers/specs/LUNA-COPY-RESULT-CONSOLE-SURVIVES-DEPLOYS.md, row DOC-cli-1), applied verbatim. Paul then approved the paragraph as it now stands, unedited, in copy review ghud36ecft62cgz2cv6e7x2qw4 (2026-12-22).

The rules:

- A row is `pending` until Paul approves it in the copy review. His edits are
  applied to the text here verbatim and the row becomes `approved`.
- A row marked `struck` was superseded. It is kept here for history, and it
  is never reviewed, never built and never checked as applied. A row a later
  plan supersedes stays live (and is reviewed) until that plan's task removes
  the string; that task sets it `struck` and takes it out of
  `rootfsCopyBuilt`. RFS-1-C15 (Plan 5 Task 2a) is such a row, and is
  live now; RFS-3-C28 was one until Plan 6 Task 16 struck it (it was never
  built). The gate reads `struck` for this
  deck only (Plan 1 Task 1, `parseCopyTableStatuses`).
- The file cell is the plan's "where it appears" cell. A note in parentheses
  after it is the context note the plan gives (or, on a row a later plan
  supersedes, that plan). Plan 4's tables that have no file column take the file from
  their sub-heading.
- Rows are in id order within each plan. The text cell is the plan's text,
  unedited. Where a plan wrote a whole cell as one code span, the surrounding
  backticks are dropped. A `\n` in a text is a line break inside one literal.
- Placeholders are as each plan writes them: `<name>` (Plans 1, 2 and 4) or the
  Go verb the code formats, `%s`, `%d`, `%q` (Plans 3, 5 and 6). Each plan's own
  key is quoted above its table.
- No em dashes.

## Plan 1: ship (`2026-10-24-rootfs-apps-1-ship.md`)

From the plan: Placeholders: `<app>` an app name; `<name>` a process name; `<var>` an environment variable name; `<n>`, `<max>`, `<code>`, `<status>` numbers; `<kind>` `binary` or `static`; `<version>` a release version; `<dir>`, `<path>`, `<target>` paths; `<file>` a file path; `<flag>` a flag name without dashes; `<command>` a command as typed; `<framework>` Rails, Laravel or Django; `<size>`, `<memory>` a size such as `612.4MB`; `<platform>` such as `linux/amd64`; `<platforms>` a comma-separated list; `<type>` file or symlink; `<source>` what the person passed to `--rootfs`; `<image>` an image name; `<runtime>` docker or podman; `<reason>` the underlying error; `<duration>` such as `3.2s`; `<seconds>` a whole number; `<ports>` port numbers, comma-separated; `<arch>` such as `amd64`; `<program>` a program name such as `node`. A row's `\n` is a line break inside one literal.

| id | file | text | status |
|---|---|---|---|
| RFS-1-C01 | internal/release/rootfs.go | the processes declare no web process. a rootfs release needs exactly one, named web | approved |
| RFS-1-C02 | internal/release/rootfs.go | <name> is not a process name. use web, release, console, or a worker name: lower-case letters, digits and hyphens, up to 16 characters, starting with a letter | approved |
| RFS-1-C03 | internal/release/rootfs.go | <name> is reserved, so no process can use that name | approved |
| RFS-1-C04 | internal/release/rootfs.go | a rootfs release can declare at most 4 worker processes, and this one declares <n> | approved |
| RFS-1-C05 | internal/release/rootfs.go | the <name> process needs a command: a list of words whose first word is not empty | approved |
| RFS-1-C06 | internal/release/rootfs.go | the <name> process sets <var> in env, which is not a variable name | approved |
| RFS-1-C07 | internal/release/rootfs.go | the <name> process sets <var> in env. names that start with CARLOS_ belong to the platform | approved |
| RFS-1-C08 | internal/release/rootfs.go | the <name> process's working_dir must be an absolute path, and <dir> is not | approved |
| RFS-1-C09 | internal/release/rootfs.go | only the release process takes timeout_sec | approved |
| RFS-1-C10 | internal/release/rootfs.go | the release process's timeout_sec must be between 1 and <max> seconds | approved |
| RFS-1-C11 | internal/release/rootfs.go | the <name> process contains a NUL byte, which no command or variable can hold | approved |
| RFS-1-C12 | internal/release/rootfs.go | the processes are <n> bytes, over the limit of <max> | approved |
| RFS-1-C13 | internal/release/rootfs.go (struck 2026-12-15 by binary jit #405 Task 2: jit is no longer rootfs-only, and BJ-C2 replaces it) | processes, hibernate and jit belong to rootfs releases only | struck |
| RFS-1-C14 | internal/release/rootfs.go | a rootfs release carries one artifact, rootfs-linux-arm64, and nothing else | approved |
| RFS-1-C15 | internal/release/rootfs.go (live until Plan 5 Task 2a strikes it, replaced by RFS-5-C43) | a rootfs release cannot declare capabilities | approved |
| RFS-1-C16 | internal/release/rootfs.go | malformed processes block. want the processes object: web, any workers, release and console | approved |
| RFS-1-C17 | internal/release/rootfs.go | processes: null. a rootfs release needs its processes, starting with web | approved |
| RFS-1-C18 | internal/release/rootfs_ship.go | <app> ships <kind> releases (<version> is one), so it cannot take a rootfs release. ship rootfs releases to an app of their own, made with carlos apps create | approved |
| RFS-1-C19 | internal/release/rootfs_ship.go | <app> ships rootfs releases (<version> is one), so it cannot take a <kind> release. ship that release to another app | approved |
| RFS-1-C20 | internal/release/rootfs_ship.go | <app>'s rootfs releases are always on (<version> is one), so this release cannot opt into hibernation. ship it without --hibernate, or use a new app | approved |
| RFS-1-C21 | internal/release/rootfs_ship.go | <app>'s rootfs releases hibernate (<version> is one), so this release must too. ship it with --hibernate, or use a new app | approved |
| RFS-1-C22 | internal/console/apicli.go | invalid kind (want "binary", "static" or "rootfs") | approved |
| RFS-1-C23 | internal/console/apicli.go (a fragment of the temporary-app refusal) | ship a rootfs release to it | approved |
| RFS-1-C24 | internal/console/apiship_rootfs.go | <app> is a control-plane app, so its releases are binaries only | approved |
| RFS-1-C25 | internal/console/apiship_rootfs.go | the request does not say how large the rootfs image is, so nothing was read. update carlos and ship again | approved |
| RFS-1-C26 | internal/console/apiship_rootfs.go | the rootfs image is over 2 GiB, the most one release can carry. make the image smaller and ship again | approved |
| RFS-1-C27 | internal/console/apiship_rootfs.go | a rootfs release ships exactly one file part, named "rootfs-linux-arm64" | approved |
| RFS-1-C28 | internal/console/apiship_rootfs.go | the rootfs part does not match the size the request declared, so nothing was shipped | approved |
| RFS-1-C29 | internal/console/apiship_rootfs.go | version <version> was already shipped with different processes, hibernation or jit. versions are immutable, so ship under a new version | approved |
| RFS-1-C30 | cli.go | an OCI image (a layout directory, a docker save archive or a local image name) or a directory, shipped as a rootfs release | approved |
| RFS-1-C31 | cli.go | JSON file holding the rootfs release's processes: web, any workers, release and console | approved |
| RFS-1-C32 | cli.go | let this rootfs app hibernate when idle. rootfs apps are always on unless their first release opts in | approved |
| RFS-1-C33 | cli.go | run the rootfs image here with Docker or Podman, the way a box would, and ship nothing | approved |
| RFS-1-C34 | ship_rootfs.go | usage: carlos ship --app <a> --rootfs <image-or-dir> --processes <file.json> [--hibernate] [--jit] [--version <sha>] [--label <one line>] [--notes <text> \| --notes-file <file>] [--swap hold] [--account <sqid-or-name>] [--account-id <sqid>] [--console <origin>]\n       carlos ship --rootfs <image-or-dir> --processes <file.json> [--hibernate] [--jit] --check [--env KEY=VALUE ...] | approved |
| RFS-1-C35 | ship_rootfs.go | --rootfs cannot be combined with --<flag> | approved |
| RFS-1-C36 | ship_rootfs.go | --rootfs takes the image or directory as its value, so leave the other arguments off | approved |
| RFS-1-C37 | ship_rootfs.go | --rootfs needs --processes, a JSON file holding the release's processes | approved |
| RFS-1-C38 | ship_rootfs.go | --<flag> works only with --rootfs | approved |
| RFS-1-C39 | ship_rootfs.go | --processes <file>: <reason> | approved |
| RFS-1-C40 | ship_rootfs.go | filled in console: <command>, because this looks like a <framework> app. declare console in --processes to choose another | approved |
| RFS-1-C41 | ship_rootfs.go | left out <n> device files, sockets and pipes: a rootfs image cannot carry them | approved |
| RFS-1-C42 | ship_rootfs.go | built the rootfs image: <size>, <n> files. | approved |
| RFS-1-C43 | ship_rootfs.go | the rootfs image is <size>, over the 2 GiB one release can carry. make the image smaller and ship again | approved |
| RFS-1-C44 | apimode_rootfs.go | this console does not take rootfs releases yet. update the console, then ship again | approved |
| RFS-1-C45 | internal/rootfsimage/errors.go | this image is built for <platform>, and boxes run linux/arm64. rebuild it for linux/arm64, for example with docker buildx build --platform linux/arm64 | approved |
| RFS-1-C46 | internal/rootfsimage/errors.go | this image has no linux/arm64 variant (it has <platforms>). rebuild it for linux/arm64, for example with docker buildx build --platform linux/arm64 | approved |
| RFS-1-C47 | internal/rootfsimage/errors.go | <path> is a program built for <platform>, and boxes run linux/arm64. build the directory's programs for linux/arm64 | approved |
| RFS-1-C48 | internal/rootfsimage/errors.go | the <name> process runs <command>, which the image does not have. commands are looked up in the process's PATH, or from its working_dir when they contain a slash | approved |
| RFS-1-C49 | ship_runtime.go | <source> is not a file, a directory or a local image | approved |
| RFS-1-C50 | internal/rootfsimage/errors.go | <source> is not an OCI image, a docker save archive or a directory | approved |
| RFS-1-C51 | internal/rootfsimage/errors.go | the image has an entry outside its root (<path>), so it was not shipped | approved |
| RFS-1-C52 | internal/rootfsimage/errors.go | the image has <path> as a <type>, and boxes mount a directory there. remove it from the image | approved |
| RFS-1-C53 | internal/rootfsimage/errors.go | the image links <path> to <target>, which is not a file in the image | approved |
| RFS-1-C54 | internal/rootfsimage/errors.go | the image sets <var> in its environment. names that start with CARLOS_ belong to the platform, so remove it from the image | approved |
| RFS-1-C55 | internal/rootfsimage/errors.go | the source holds <n> images. keep one image and ship that | approved |
| RFS-1-C56 | internal/rootfsimage/dir_other.go | a directory can be shipped as a rootfs only from Linux or macOS, which keep file modes. ship an OCI image instead | approved |
| RFS-1-C57 | ship_runtime.go | --check runs the image with Docker or Podman, and neither is installed here | approved |
| RFS-1-C58 | ship_runtime.go | <source> is not a file or a directory, and there is no Docker or Podman here to export it as an image | approved |
| RFS-1-C59 | ship_runtime.go | could not export <image> with <runtime>: <reason> | approved |
| RFS-1-C60 | ship_check.go | checking the image with <runtime>: read-only root, <memory> of memory, <seconds> s for web to answer | approved |
| RFS-1-C61 | ship_check.go | this machine is <arch>, so the arm64 image runs under emulation and starts slower than on a box | approved |
| RFS-1-C62 | ship_check.go | the arm64 image cannot run here. install emulation for arm64 (qemu and binfmt), or run the check on an arm64 machine | approved |
| RFS-1-C63 | ship_check.go | release finished in <duration> | approved |
| RFS-1-C64 | ship_check.go | release exited with status <code>. its last lines: | approved |
| RFS-1-C65 | ship_check.go | release did not finish within <duration> | approved |
| RFS-1-C66 | ship_check.go | web answered GET / with <status> after <duration> | approved |
| RFS-1-C67 | ship_check.go | web did not answer GET / on CARLOS_SOCKET within <duration> | approved |
| RFS-1-C68 | ship_check.go | web listens on port <ports> instead of the socket. serve HTTP on the unix socket at CARLOS_SOCKET | approved |
| RFS-1-C69 | ship_check.go | web answered GET / with <status>. health needs an answer below 500 | approved |
| RFS-1-C70 | ship_check.go | <name> exited with status <code>. its last lines: | approved |
| RFS-1-C71 | ship_check.go | <name> ran out of memory. a rootfs instance's tier allows <memory> | approved |
| RFS-1-C72 | ship_check.go | <name> tried to write outside its instance directory. the root is read-only, so write under <dir> or /tmp | approved |
| RFS-1-C73 | ship_check.go | <name> is still running after <duration> | approved |
| RFS-1-C74 | ship_check.go | the image passed the local check. a box also applies its egress fence and its own limits, so this is a convenience, not a guarantee | approved |
| RFS-1-C75 | ship_check.go | the image failed the local check | approved |
| RFS-1-C76 | ship_check_probe.go | --check needs a linux build of carlos to probe the socket from inside the container, and this one is a development build. use a released carlos, or set CARLOS_CHECK_PROBE to a linux carlos binary | approved |
| RFS-1-C77 | ship_check_probe.go | could not fetch the linux build of carlos for the check: <reason> | approved |
| RFS-1-C78 | internal/rootfsimage/errors.go | the image data <digest> does not match its digest, so it was not shipped | approved |
| RFS-1-C79 | internal/console/apicli.go | could not check this app's releases. nothing was shipped. try again | approved |
| RFS-1-C80 | internal/release/rootfs_ship.go | <app>'s first ship, <version>, made it an app for <kind> releases, so it cannot take a rootfs release. ship rootfs releases to an app of their own, made with carlos apps create | approved |
| RFS-1-C81 | internal/release/rootfs_ship.go | <app>'s first ship, <version>, made it an app for rootfs releases, so it cannot take a <kind> release. ship that release to another app | approved |
| RFS-1-C82 | internal/release/rootfs_ship.go | <app>'s first ship, <version>, made its rootfs releases always on, so this release cannot opt into hibernation. ship it without --hibernate, or use a new app | approved |
| RFS-1-C83 | internal/release/rootfs_ship.go | <app>'s first ship, <version>, made its rootfs releases hibernate, so this release must too. ship it with --hibernate, or use a new app | approved |
| RFS-1-C84 | cli.go (struck 2026-12-15 by binary jit #405 Task 2: --jit also takes binary releases, and BJ-C1 replaces it) | let this rootfs release's processes run a JIT compiler, as Node, Bun, Deno, the JVM and Ruby's YJIT need. without it a box never lets memory be writable and executable at once | struck |
| RFS-1-C85 | ship_check.go | the <name> process runs <program>, which needs a JIT, and this release does not declare one. it passes here but stops at start on a box. ship it with --jit | approved |
| RFS-1-C86 | internal/rootfsimage/errors.go | the rootfs image is over 2 GiB, the most one release can carry. make the image smaller and ship again | approved |
| RFS-1-C87 | internal/rootfsimage/errors.go | <path> is over 2 GiB, the largest file a rootfs image can hold. make it smaller and ship again | approved |
| RFS-1-C88 | ship_runtime.go | the CARLOS_CONTAINER_RUNTIME value must be docker or podman | approved |
| RFS-1-C89 | ship_rootfs.go | --check ships nothing, so it cannot be combined with --<flag> | approved |
| RFS-1-C90 | internal/rootfsimage/errors.go | the image path <path> follows more than 40 symlinks, so it was not shipped | approved |
| RFS-1-C91 | internal/rootfsimage/errors.go | the image has more than <n> entries, so it was not shipped | approved |
| RFS-1-C92 | internal/rootfsimage/errors.go | the image's layers are too large, so it was not shipped | approved |
| RFS-1-C93 | internal/rootfsimage/errors.go | the image's files are over <n> bytes, so it was not shipped | approved |
| RFS-1-C94 | internal/rootfsimage/errors.go | the image lists more than <n> index entries, so it was not shipped | approved |
| RFS-1-C95 | internal/rootfsimage/errors.go | the image data <digest> is <size> bytes, over the <max>-byte limit | approved |
| RFS-1-C96 | internal/rootfsimage/errors.go | the image file <name> is <size> bytes, over the <max>-byte limit | approved |
| RFS-1-C97 | internal/rootfsimage/errors.go | the archive has more than <n> entries, so it was not shipped | approved |
| RFS-1-C98 | internal/rootfsimage/archive.go | the archive is missing <name> | approved |
| RFS-1-C99 | internal/console/seedscratch.go | another copy or upload is running in this account. try again when it finishes | approved |

From the plan: RFS-1-C78's `<digest>` is a `sha256:<hex>` digest. RFS-1-C80 to C83 are the first-ship forms of C18 to C21: the app has no other release, and its kind marker (deviation 10) names the ship that fixed its kind, which may not have published, so they never say "is one". RFS-1-C85 is a warning: it does not fail the check. Kept out of the table on purpose (diagnostics, not human text): the probe's one-line JSON on stdout, `validateManifest`'s existing terse messages, store errors wrapped for logs. RFS-1-C86 and C87 were added in the build (Task 6, the controller ruling on strings found in the build), for the Luna pass at the end of Plan 1: C86 is the writer's refusal when the image passes 2 GiB while it is written (the text of C26), C87 its refusal of a single file over 2 GiB before anything is written. RFS-1-C88 was added in the build (Task 10, the controller ruling on strings found in the build): the refusal of a CARLOS_CONTAINER_RUNTIME that names neither runtime. RFS-1-C89 was added in the build (Task 11, the controller ruling on strings found in the build): --check refuses a flag only a ship uses (--app, --version, --label, --notes, --notes-file, --swap, --console, --destination, --account, --account-id, --registry, --message, --no-prompt) rather than ignore it. RFS-1-C90 to C98 were added by the Luna pass on the Plan 1 build strings (docs/superpowers/plans/LUNA-COPY-REVIEW-ROOTFS-PLAN1-BUILD.md), which also changed C32, C55, C78 and C88: C90 is the refusal of a path past 40 symlinks (C53 keeps the hardlink refusal), C91 to C97 are the refusals of a source past the tree's bounds (errTooLarge), C98 is an archive missing a file its index or manifest names. RFS-1-C99 was added after the Plan 1 final review: the per-account refusal of the scratch pool names no app, so an app-scoped credential is not told that a sibling app exists (the apiAccountAppSaying rule); the per-app refusal (SD-N28) is unchanged.

## Plan 2: box isolation (`2026-10-24-rootfs-apps-2-box-isolation.md`)

From the plan: Human-readable text this plan introduces, for the series copy deck. Diagnostics, log fragments, JSON keys and probe check names are not listed (copy review covers human text only).

| id | file | text | status |
|---|---|---|---|
| RFS-2-C01 | internal/host/rootfsplacement.go (RootfsPlacementAllowed, flat or not nested-ready; the activator's flat-row refusal in internal/activator/rootfs.go carries the same text) | rootfs instances need nested isolation, and this box does not have it yet | approved |
| RFS-2-C02 | internal/host/rootfsplacement.go (RootfsPlacementAllowed, probe not passed; the control service's 503 in internal/instancectl/rootfs.go carries the same text) | this box has not passed the rootfs isolation probe on this boot (<check>) | approved |
| RFS-2-C03 | internal/host/rootfsplacement.go (RootfsPlacementAllowed, platform box) | rootfs instances run only on a customer's own boxes. this box is shared: it is not a fleet box and the deployment is not single-tenant | approved |
| RFS-2-C04 | internal/host/rootfsplacement.go (RootfsPlacementAllowed, fleet owner unknown or unreadable) | this fleet box cannot confirm which account owns its fleet, so it will not start a rootfs instance | approved |
| RFS-2-C05 | internal/host/rootfsplacement.go (RootfsPlacementAllowed, another account) | this instance belongs to an account that does not own this fleet | approved |
| RFS-2-C06 | internal/host/rootfsplacement.go (RootfsPlacementAllowed, claim armed) | rootfs instances are not started under host lifecycle claim control yet, and this box has it armed | approved |
| RFS-2-C07 | internal/instancectl/rootfs.go (control service, manifest not rootfs; the agent's form for a binary staged under a rootfs row in internal/activator/rootfs.go carries the same text) | the staged release for this instance is a binary, not a rootfs image | approved |
| RFS-2-C08 | internal/instancectl/rootfs.go (control service, undeclared process) | <process> is not a process this release declares | approved |
| RFS-2-C09 | internal/activator/rootfs.go (activator, health bound) | the web process did not answer on its socket within 120 s | approved |
| RFS-2-C10 | internal/instancectl/rootfs.go (control service, mount setup failed) | the image has no <path>, which the instance needs; rebuild it with carlos ship | approved |
| RFS-2-C11 | internal/host/rootfsplacement.go (RootfsBoxReady, overlap swaps not configured) | rootfs instances need overlap deploys, and this box does not run them: set CARLOS_SWAP=overlap in its host.env | approved |
| RFS-2-C12 | internal/host/rootfsplacement.go (RootfsPlacementAllowed, platform box serving a pool) | rootfs instances run only on a customer's own boxes. a dedicated pool (<pool>) does not make this box one customer's | approved |

Plan 2's file cells were set on 2026-10-25 (Plan 2 pre-flight, row 3.6) to the one Go file that holds each literal, with the old where-it-appears text kept as the note, so the gate's applied-text check can read them. C01, C02 and C07 appear in a second file too, named in the note. The texts are unchanged.

## Plan 3: lifecycle (`2026-10-24-rootfs-apps-3-lifecycle.md`)

From the plan: Every row goes to the deck in Task 1 and reaches code only once approved. `%s` and `%d` are the placeholders the code formats.

| id | file | text | status |
|---|---|---|---|
| RFS-3-C01 | internal/rolloutwords/words.go (reasons["release"], read after "because") | its release command failed | approved |
| RFS-3-C02 | internal/rolloutwords/words.go (reasons["release-timeout"]) | its release command did not finish in time | approved |
| RFS-3-C03 | internal/rolloutwords/words.go (EventReleaseStarted) | running the release command of build %s | approved |
| RFS-3-C04 | internal/rolloutwords/words.go (EventReleaseDone) | the release command of build %s finished in %s | approved |
| RFS-3-C05 | internal/rolloutwords/words.go (EventReleaseFailed; also ReleaseError.Error) | the release command of build %s exited with status %d | approved |
| RFS-3-C06 | internal/rolloutwords/words.go (EventReleaseSignal; also ReleaseError.Error) | the release command of build %s was ended by signal %s | approved |
| RFS-3-C07 | internal/rolloutwords/words.go (EventReleaseTimedOut; also ReleaseError.Error) | the release command of build %s did not finish within %s, so it was stopped | approved |
| RFS-3-C08 | internal/rolloutwords/words.go (EventWorkerStarted) | worker %s started | approved |
| RFS-3-C09 | internal/rolloutwords/words.go (EventWorkerExited) | worker %s exited with status %d. starting it again in %s | approved |
| RFS-3-C10 | internal/rolloutwords/words.go (EventWorkerCrashLoop) | worker %s keeps exiting. it is started again once a minute | approved |
| RFS-3-C11 | internal/rolloutwords/words.go (EventResidentExited) | instance exited. starting it again in %s | approved |
| RFS-3-C12 | internal/rolloutwords/words.go (EventRootfsRefused) | this box cannot run the instance: %s | approved |
| RFS-3-C13 | internal/rolloutwords/words.go (RootfsRefusedClaims, fills C12; struck 2026-10-26 by the Plan 3 pre-flight, row 3.1: host lifecycle claims are shelved and Plan 3 reads no claim switch) | host claims are armed here | struck |
| RFS-3-C14 | internal/rolloutwords/words.go (RootfsRefusedUnarmed, fills C12) | overlap swaps are not armed here | approved |
| RFS-3-C15 | internal/activator/rootfs_service.go (errRootfsReplicaMissing, the member's wake reason) | the instance has served before and its database replica is missing, so it was not started with an empty database | approved |
| RFS-3-C16 | internal/activator/activator.go (serveWakeError, the 503 body for errResidentBackoff) | instance is restarting; retry shortly | approved |
| RFS-3-C17 | run.go (the --version flag's help) | a build of the app to run instead of the one the instance serves | approved |
| RFS-3-C18 | run.go (runUsageRun, replacing today's approved line at :30, RUN-C47, which Plan 3 Task 12 marks superseded in the run gate) | usage: carlos run --app <app> --instance <host> [--file <path>]... [--timeout 30m] [--version <build>] -- <arg>... | approved |
| RFS-3-C19 | internal/console/apiruns.go (400) | %s is not a build name | approved |
| RFS-3-C20 | internal/console/apiruns.go (409) | %s has no build %s | approved |
| RFS-3-C21 | run.go (runExit, refused version) | %s: build %s is not on the instance's box, so the run did not start | approved |
| RFS-3-C22 | internal/host/runevents.go (runRefusedWords, version) | the build is not on the box | approved |
| RFS-3-C23 | internal/console/seedmove.go (refuseRootfsMove, 409) | %s is a rootfs instance, and a rootfs instance does not move. create a new instance where you want it | approved |
| RFS-3-C24 | internal/console/seedmove.go (rootfsMoveConflict, carlos apps place) | this app's instances are rootfs instances, which do not move. create new instances where you want them | approved |
| RFS-3-C25 | internal/host/systemapply.go (systemApplyRootfsRefusal; struck 2026-10-26 by Paul's Task 15 round 3 ruling: the floor refuses by the box's version, not its rows, and RFS-3-C30 replaces it) | %s cannot run rootfs instances, and this box still has: %s. delete those instances before installing it | struck |
| RFS-3-C26 | docs/site/cli.md (carlos run, a paragraph) | --version runs another build of the app against the instance, for example the build a deploy is about to bring in. The build must already be on the instance's box. The command still gets the environment the instance serves with. | approved |
| RFS-3-C27 | docs/site/cli.md (carlos run, a paragraph; built by Plan 6 Task 7a) | For a rootfs app the command after -- runs inside the instance's image and is found on the image's PATH. | approved |
| RFS-3-C28 | docs/site/cli.md (carlos run, the same paragraph; struck 2026-10-31 by Plan 6 Task 16: runs reach fleet boxes over the console's run door, ruling R7, and RFS-6-C62 says so; never built) | carlos run does not reach instances on a customer fleet yet. | struck |
| RFS-3-C29 | internal/rolloutwords/words.go (EventReleaseLeaseLost) | the release command of build %s was stopped because this box no longer holds the instance. it runs again on the next attempt | approved |
| RFS-3-C30 | internal/console/rootfsfloor.go (consoleRootfsFloorRefusal, carlos system update and rollback refused at a channel on the rootfs floor: the channel, its release, the floor, the target) | %s runs %s, so it takes only %s or later, the releases that run rootfs instances. %s is not one. to move it there anyway, pass --allow-below-rootfs-floor | approved |
| RFS-3-C31 | internal/console/rootfsfloor.go (consoleRootfsFloorOverride, the console log warning when the override moves a channel below the floor: the target, the floor, the channel, the target) | moving to %s below %s on %s with --allow-below-rootfs-floor: boxes on it may have rootfs instances that %s cannot run | approved |
| RFS-3-C32 | internal/release/layoutintent.go (RootfsFloorOverrideUsage, the --allow-below-rootfs-floor help on carlos system update, rollback and apply) | allow a release below v0.29.0 where v0.29.0 or later runs now. boxes may have rootfs instances that release cannot run | approved |
| RFS-3-C33 | internal/host/systemapply.go (systemApplyRootfsFloorRefusal, a hand-run carlos system apply refused on a box on the rootfs floor: the installed release, the floor, the candidate) | this box runs %s, so carlos system apply installs only %s or later here, the releases that run rootfs instances. %s is not one. to install it anyway, pass --allow-below-rootfs-floor | approved |
| RFS-3-C34 | internal/host/systemapply.go (systemApplyRootfsFloorOverride, the hand-run apply's log warning when the override lets a release below the floor through: the candidate, the floor, the candidate) | installing %s below %s with --allow-below-rootfs-floor: this box may have rootfs instances that %s cannot run | approved |
| RFS-3-C35 | internal/rolloutwords/words.go (EventWorkerExitedUnknown, RFS-3-C09 for a worker exit with no status to tell: the worker, the delay; approved by Paul 2026-10-30 after the Task 11 end-to-end run) | worker %s exited. starting it again in %s | approved |

From the plan: Count: 29 rows, 28 live, 1 struck (RFS-3-C13). Since then (Task 15 rounds 3 and 4, 2026-10-26/27): 34 rows, 32 live, 2 struck (RFS-3-C13, RFS-3-C25); RFS-3-C30 to C34 were approved by Paul in the copy pass of 2026-10-27, which also revised RFS-4-C01, C05 and C06. The floor moved to the console in round 4, so C30 and C31 are the console's and C33 and C34 the hand-run apply's. (RFS-3-C28 was live until Plan 6 Task 16 marked it struck on 2026-10-31, when runs reached fleet boxes, R7.) RFS-3-C35 was approved by Paul on 2026-10-30, after the Task 11 end-to-end run: the member's line for a worker exit with no status to tell, where only an operator line was written before. 35 rows, 33 live, 2 struck.

Plan 3's file cells were set on 2026-10-26 (Plan 3 pre-flight, row 8.3) to the one file that holds each literal, with the old where-it-appears text kept as the note, so the gate's applied-text check can read them. C05 to C07 also format through `ReleaseError.Error`, named in the note. RFS-3-C13 was struck the same day (pre-flight row 3.1): host lifecycle claims are shelved, and Plan 3 adds no reader of the claim switch. The texts are unchanged.

## Plan 4: console and docs (`2026-10-24-rootfs-apps-4-console-and-docs.md`)

From the plan: Placeholders: `<app>` an app; `<fleet>` a fleet name; `<region>` a region's name; `<n>`, `<done>`, `<total>`, `<running>` numbers; `<host>` an instance host; `<name>` a worker's name; `<time>` a time; `<note>` a text. "fact" marks a row that depends on Plans 1 to 3 (Global Constraints). Status of every row: pending.

### Console refusals (internal/console/rootfs.go)

| id | file | text | status |
|---|---|---|---|
| RFS-4-C01 | internal/console/rootfs.go | <app> is a rootfs app, and a rootfs app runs only on boxes your account owns. a rootfs app is placed when it is made: create a new app with carlos apps create <name> --place fleet/<fleet> and ship to it | approved |
| RFS-4-C02 | internal/console/rootfs.go | <app> is a rootfs app, and a rootfs app does not run in a dedicated pool yet. create the instance without a pool | approved |
| RFS-4-C03 | internal/console/rootfs.go (struck 2026-10-28: Paul's Plan 3 Task 13 ruling refuses carlos apps place for every rootfs app with RFS-3-C24) | <app> is a rootfs app, so it cannot move to the shared boxes. a rootfs app runs only on boxes your account owns | struck |
| RFS-4-C04 | internal/console/rootfs.go (struck 2026-10-28: Paul's Plan 3 Task 13 ruling refuses carlos apps place for every rootfs app with RFS-3-C24) | <app> is a rootfs app with instances, and a rootfs app's instances cannot move to other boxes yet. delete its instances first, or create a new app where you want it to run | struck |
| RFS-4-C05 | internal/console/rootfs.go | none of fleet <fleet>'s boxes can run a rootfs app yet. a box can once it runs a platform release with rootfs support, on the nested layout, with overlap deploys on, and has passed its rootfs check | approved |
| RFS-4-C06 | internal/console/rootfs.go | no box in <region> can run a rootfs app yet. a box can once it runs a platform release with rootfs support, on the nested layout, with overlap deploys on, and has passed its rootfs check | approved |
| RFS-4-C07 | internal/console/rootfs.go | could not check which boxes can run a rootfs app. try again | approved |
| RFS-4-C08 | internal/console/rootfs.go | could not read this app's releases. try again | approved |
| RFS-4-C09 | internal/console/rootfs.go | <app> is a rootfs app, and a new rootfs instance cannot start from a copy of another database yet. create it empty, then load the data from your app | approved |
| RFS-4-C10 | internal/console/rootfs.go | <app> is a rootfs app, and a rootfs app has no replicas yet | approved |
| RFS-4-C11 | internal/console/rootfs.go | <app> already has <n> instances made before its first release, such as <host>. an app's first release decides its kind, and those instances were made for a binary app. delete them, ship again, then create them again | approved |

### CLI (instances_rootfs.go, instances_cli.go)

| id | file | text | status |
|---|---|---|---|
| RFS-4-C12 | instances_rootfs.go | RUNTIME | approved |
| RFS-4-C13 | instances_rootfs.go | WORKERS | approved |
| RFS-4-C14 | instances_rootfs.go | binary | approved |
| RFS-4-C15 | instances_rootfs.go | rootfs | approved |
| RFS-4-C16 | instances_rootfs.go | rootfs, hibernates | approved |
| RFS-4-C17 | instances_rootfs.go | <running>/<total>, <name> restarting | approved |
| RFS-4-C18 | instances_rootfs.go | rootfs, always on. it starts as soon as its box picks it up, and does not wait for a request | approved |
| RFS-4-C19 | instances_rootfs.go | rootfs, hibernates when idle | approved |

### The sample app (examples/rails-shop)

| id | file | text | status |
|---|---|---|---|
| RFS-4-C20 | examples/rails-shop/app/views/pages/show.html.erb | Tables in its database: <tables>. Cable messages: <n>. | approved |
| RFS-4-C21 | examples/rails-shop/app/views/layouts/application.html.erb | shop | approved |
| RFS-4-C22 | examples/rails-shop/app/views/pages/show.html.erb | Enqueue a job | approved |
| RFS-4-C23 | examples/rails-shop/app/views/pages/show.html.erb | Jobs done: <done> of <total> | approved |
| RFS-4-C24 | examples/rails-shop/app/views/pages/show.html.erb | Heartbeats in the last hour: <n> | approved |
| RFS-4-C25 | examples/rails-shop/app/views/pages/show.html.erb | Upload a file | approved |
| RFS-4-C26 | examples/rails-shop/app/views/pages/show.html.erb | This page was cached at <time>. | approved |
| RFS-4-C27 | examples/rails-shop/v2.patch | Latest note: <note> | approved |
| RFS-4-C28 | examples/rails-shop/README.md | A small Rails 8 app that runs on CARLOS as a rootfs app. The guide Run a Rails app on your own boxes is built from it. | approved |
| RFS-4-C29 | examples/rails-shop/README.md | Build it with docker buildx for linux/arm64, check it with carlos ship --check, and ship it with carlos ship --rootfs. The guide has every step. | approved |

### docs/site/rootfs.md

| id | file | text | status |
|---|---|---|---|
| RFS-4-C30 | docs/site/rootfs.md | Rootfs apps | approved |
| RFS-4-C31 | docs/site/rootfs.md (fact) | A rootfs app is an app shipped as a read-only Linux image instead of a single binary. You build the image on your own machine, from a Dockerfile or anything else that makes an OCI image or a directory, and carlos ship --rootfs uploads it. The platform never builds anything and never pulls from a registry. | approved |
| RFS-4-C32 | docs/site/rootfs.md | A rootfs app runs only on boxes your account owns: a fleet of yours on a deployment that runs apps for other people, or any box of a deployment run for one customer. The box must be on the nested layout, must run overlap deploys and must have passed its rootfs check. The console refuses anywhere else, and so does the box. | approved |
| RFS-4-C33 | docs/site/rootfs.md | What fixes an app's kind | approved |
| RFS-4-C34 | docs/site/rootfs.md | An app's first release makes it a binary app or a rootfs app, and it stays that kind. A release of the other kind is refused when you ship it. To change kinds, create a new app. | approved |
| RFS-4-C35 | docs/site/rootfs.md (fact, D4) | Each instance takes its hibernation setting from the release it is created with, and keeps it. A rootfs app is always on unless that release was shipped with carlos ship --hibernate. A later release that asks for the other setting is refused when you ship it. | approved |
| RFS-4-C36 | docs/site/rootfs.md | Processes | approved |
| RFS-4-C37 | docs/site/rootfs.md (fact) | The JSON file you pass to carlos ship --processes names the commands the image runs. Each is an argv array, either an absolute path or a name found on the image's PATH, with an optional env of plain values (never secrets) and an optional working_dir. | approved |
| RFS-4-C38 | docs/site/rootfs.md | web is required, exactly one. It serves HTTP on CARLOS_SOCKET. | approved |
| RFS-4-C39 | docs/site/rootfs.md (fact) | release is optional, at most one. It runs on every deploy, the first included, before the new web starts. It may run for ten minutes unless it sets timeout_sec. | approved |
| RFS-4-C40 | docs/site/rootfs.md | console is optional, at most one. It is the command an interactive session starts. The platform never starts it on its own. | approved |
| RFS-4-C41 | docs/site/rootfs.md | Any other name is a worker, up to four of them. A name is lowercase letters, digits and hyphens, starts with a letter, and is at most 16 characters long. | approved |
| RFS-4-C42 | docs/site/rootfs.md | Commands are not run through a shell, so a $CARLOS_SOCKET written in a command is passed as it is. Read the variable in your server's config file instead, or run the command with sh -c if your image has a shell. | approved |
| RFS-4-C43 | docs/site/rootfs.md | What every process gets | approved |
| RFS-4-C44 | docs/site/rootfs.md (fact) | Every process of the instance gets the same environment: web, the workers and release alike. That is the app's config bundle, the instance's own variables and secrets, its store's coordinates, and these: | approved |
| RFS-4-C45 | docs/site/rootfs.md | CARLOS_SOCKET is the unix socket web serves HTTP on. | approved |
| RFS-4-C46 | docs/site/rootfs.md | CARLOS_DB is the instance's SQLite database, the one file the platform replicates. An app that keeps its data somewhere else can ignore it. | approved |
| RFS-4-C47 | docs/site/rootfs.md (fact) | CARLOS_HOST, CARLOS_REGION, CARLOS_CONTROL_SOCKET and CARLOS_PURGE mean what they mean for a binary instance, as [What an instance is started with](/docs/cli#what-an-instance-is-started-with) says. | approved |
| RFS-4-C147 | docs/site/rootfs.md (fact, rootfs-default-home) | HOME is /tmp unless the image or the app sets it. | approved |
| RFS-4-C155 | docs/site/rootfs.md (fact, rootfs-etc-hosts-1349) | /etc/hosts contains 127.0.0.1 localhost and ::1 localhost ip6-localhost ip6-loopback unless the image has a non-empty regular file there, or a link to one. carlos ship adds it when needed because Docker and Kubernetes write /etc/hosts when a container starts, and the read-only image prevents the app from creating it. | approved |
| RFS-4-C48 | docs/site/rootfs.md | Health | approved |
| RFS-4-C49 | docs/site/rootfs.md | web must answer GET / on CARLOS_SOCKET with a status below 500 within 120 seconds of starting. Until it does, the instance does not serve and its workers do not start. | approved |
| RFS-4-C50 | docs/site/rootfs.md | What it can write | approved |
| RFS-4-C51 | docs/site/rootfs.md | The image is the instance's root filesystem, and it is read-only. An instance writes in two places: the directory CARLOS_DB is in, which is kept across restarts and deploys, and /tmp, which is empty at every start. /tmp is held in memory, so what is in it counts against the instance's memory. | approved |
| RFS-4-C52 | docs/site/rootfs.md | Memory and CPU | approved |
| RFS-4-C53 | docs/site/rootfs.md (fact, D10) | All of an instance's processes share one memory and CPU limit, the same tiers a binary instance gets, 1 GB by default. A process that goes over it is stopped and started again. | approved |
| RFS-4-C54 | docs/site/rootfs.md | JIT compilers | approved |
| RFS-4-C55 | docs/site/rootfs.md (fact, R11) | Memory is never writable and executable at once, unless the release is shipped with carlos ship --jit. A JIT compiler needs that: Node, Bun and Deno, the JVM, Ruby's YJIT and PHP's opcache JIT. Ruby, PHP and Python run well without one. | approved |
| RFS-4-C56 | docs/site/rootfs.md | Network | approved |
| RFS-4-C57 | docs/site/rootfs.md | An instance can reach public addresses, such as an object store or a managed database's public endpoint. It cannot reach a private address unless a system operator allows it for the app with carlos apps set --egress-allow, and it never reaches the box it runs on or the cloud's metadata service. | approved |
| RFS-4-C156 | docs/site/rootfs.md (fact, rootfs-netlink-route-1419) | A process can read the box's network setup, such as its interfaces, addresses and routes, but cannot change it. So getifaddrs works, and with it Ruby's Socket.ip_address_list and Resolv and Node's os.networkInterfaces. Go's net.Interfaces works too. Other netlink sockets are refused. | approved |
| RFS-4-C148 | docs/site/rootfs.md (rails-guide-run-console) | Commands and consoles | approved |
| RFS-4-C149 | docs/site/rootfs.md (rails-guide-run-console) | carlos run runs a one-off command on an instance: a data fix, a rake task, an artisan or manage.py command. It runs inside the instance's image, in web's working_dir, with web's environment and the same database. Its output comes back to your terminal, and carlos exits with the command's own status. | approved |
| RFS-4-C150 | docs/site/rootfs.md (rails-guide-run-console) | A command with a slash in it, like bin/rails, is found from web's working_dir. A bare name, like php, is found along the image's PATH. Commands are not run through a shell, so for a pipe or a variable, run sh -c with the line in quotes. | approved |
| RFS-4-C151 | docs/site/rootfs.md (rails-guide-run-console; text amended 2026-12-03 to the passkey gate copy pass, LUNA-COPY-RESULT-INTERACTIVE-PASSKEY.md, applied in dd884ea8d) | A console runs the same way, in a terminal session. Sessions are off until an owner turns them on for the app, and each one needs a passkey approval in the console ([interactive sessions](/docs/cli#interactive-sessions)). Then `carlos console` starts the app's console process, and `carlos run -it` starts any other command, such as a shell. | approved |
| RFS-4-C152 | docs/site/rootfs.md (rails-guide-run-console) | carlos ship fills in console when a release declares none: bin/rails console for Rails, php artisan tinker for Laravel and python manage.py shell for Django. Any other app declares its own in processes.json. | approved |
| RFS-4-C153 | docs/site/rootfs.md (rails-guide-run-console) | A session can read and change everything the instance can. It ends after 30 minutes without a keystroke, and a deploy or a restart ends it too. [carlos run](/docs/cli#carlos-run) has the limits, the exit statuses and how to run commands from CI. | approved |
| RFS-4-C58 | docs/site/rootfs.md | Deployments run for one customer | approved |
| RFS-4-C59 | docs/site/rootfs.md | A deployment whose boxes all belong to one customer says so with CARLOS_DEPLOYMENT_SINGLE_TENANT=1, in the console's environment and in every box's host.env. A rootfs app can then run on any of its boxes, not only on a fleet. Leave it unset on a deployment that runs apps for other people. The console does not start if the value is anything but 0 or 1. | approved |
| RFS-4-C60 | docs/site/rootfs.md | Dedicated pools do not count as a customer's own boxes yet, because nothing ties a pool to one account. On a deployment that runs apps for other people, a rootfs app cannot run in one. | approved |
| RFS-4-C61 | docs/site/rootfs.md | Not in this version | approved |
| RFS-4-C62 | docs/site/rootfs.md | More than one copy of an app across boxes, more than one SQLite database per instance, moving a rootfs instance to another fleet or region, and starting a new rootfs instance from a copy of another database. | approved |

### docs/site/rails.md

| id | file | text | status |
|---|---|---|---|
| RFS-4-C63 | docs/site/rails.md | Run a Rails app on your own boxes | approved |
| RFS-4-C64 | docs/site/rails.md | This guide takes a Rails 8 app from a Dockerfile to a running instance on boxes your account owns. The app runs from a read-only image you build on your own machine. Its web process and its job worker share one SQLite database, which the platform replicates, and uploads go to the app's own bucket. | approved |
| RFS-4-C65 | docs/site/rails.md | You need Docker with buildx, the carlos CLI signed in to your console, and a fleet with at least one box. On a deployment that runs apps for other people, a rootfs app runs only on a fleet your account owns. [carlos fleets](/docs/cli#carlos-fleets) sets one up, and [Rootfs apps](/docs/rootfs) has the full contract. | approved |
| RFS-4-C66 | docs/site/rails.md | The finished app is in the platform repository under examples/rails-shop. Every file this guide shows is taken from it. | approved |
| RFS-4-C67 | docs/site/rails.md | The app | approved |
| RFS-4-C68 | docs/site/rails.md | Start from rails new with SQLite. Rails 8 gives you Solid Queue, Solid Cache and Solid Cable, each with a database of its own. On CARLOS an instance has one database, so all three share it. | approved |
| RFS-4-C69 | docs/site/rails.md | Puma | approved |
| RFS-4-C70 | docs/site/rails.md | The platform gives the web process a unix socket to serve on, in CARLOS_SOCKET. Bind Puma to it and to nothing else. A process that listens on a TCP port instead never answers its health check. | approved |
| RFS-4-C71 | docs/site/rails.md | puma.rb reads the socket from the environment because commands are not run through a shell. Without CARLOS_SOCKET, on your laptop, it listens on port 3000 as usual. | approved |
| RFS-4-C72 | docs/site/rails.md | One database | approved |
| RFS-4-C73 | docs/site/rails.md | CARLOS_DB is the path of the instance's database. It is the one file the platform replicates, and it is kept across restarts and deploys. | approved |
| RFS-4-C74 | docs/site/rails.md | Point Solid Queue, Solid Cache and Solid Cable at the same database. Remove config.solid_queue.connects_to from config/environments/production.rb, remove database: from the production section of config/cache.yml, and remove connects_to from the production section of config/cable.yml. Each then uses the primary connection. | approved |
| RFS-4-C75 | docs/site/rails.md | Their tables then need migrations of their own. Copy the table definitions from db/queue_schema.rb, db/cache_schema.rb and db/cable_schema.rb into three migrations, and delete the three schema files. | approved |
| RFS-4-C76 | docs/site/rails.md | SQLite runs in WAL mode, so the web process and the worker can both write to the file. | approved |
| RFS-4-C77 | docs/site/rails.md | Uploads | approved |
| RFS-4-C78 | docs/site/rails.md | Keep uploads out of the image and out of the database. carlos store create gives the app a bucket and puts its coordinates in the app's environment. Point Active Storage at them: | approved |
| RFS-4-C79 | docs/site/rails.md | Then set config.active_storage.service = :carlos in production.rb, and add the aws-sdk-s3 gem. | approved |
| RFS-4-C80 | docs/site/rails.md | YJIT | approved |
| RFS-4-C81 | docs/site/rails.md (fact, R11) | Instances run with memory that cannot be written and executed at once, unless the release is shipped with carlos ship --jit, so YJIT cannot start without it. Rails 7.2 and later turn YJIT on by default. This app turns it off in production.rb with config.yjit = false. To keep YJIT, ship with --jit instead. | approved |
| RFS-4-C82 | docs/site/rails.md | The image | approved |
| RFS-4-C83 | docs/site/rails.md | Build the image for arm64, which is what the boxes run. buildx does that on any machine, an Intel laptop included. When the image runs, its root filesystem is read-only, and only /tmp and the directory CARLOS_DB is in can be written. | approved |
| RFS-4-C84 | docs/site/rails.md | tmp is a link to /tmp, because Rails writes pid and cache files there. | approved |
| RFS-4-C85 | docs/site/rails.md | Bootsnap's cache is built into the image, and BOOTSNAP_READONLY keeps it from writing at run time. | approved |
| RFS-4-C86 | docs/site/rails.md | Every file is readable by any user, because an instance does not run as root. | approved |
| RFS-4-C87 | docs/site/rails.md (fact, D4) | There is no ENTRYPOINT or CMD. The platform runs the commands processes.json names, and nothing else. | approved |
| RFS-4-C88 | docs/site/rails.md | The processes | approved |
| RFS-4-C89 | docs/site/rails.md (fact, D4) | processes.json, beside the Dockerfile, names the processes. carlos ship --processes reads it when it makes the release: | approved |
| RFS-4-C90 | docs/site/rails.md | web serves requests. worker runs beside it, from the same image, with the same environment and the same database. | approved |
| RFS-4-C91 | docs/site/rails.md | release runs on every deploy, before the new web starts. Here it runs the migrations. | approved |
| RFS-4-C92 | docs/site/rails.md | console is the command an interactive session starts. The platform never starts it on its own. | approved |
| RFS-4-C93 | docs/site/rails.md (fact, D4) | A rootfs app is always on. To let an instance sleep when nobody uses it, ship the app's first release with carlos ship --hibernate. An instance keeps the setting it was created with. | approved |
| RFS-4-C94 | docs/site/rails.md | Check it on your machine | approved |
| RFS-4-C95 | docs/site/rails.md (fact) | carlos ship --check runs the image the way a box would: a read-only root, a private /tmp, a socket, a database, and the default memory limit. It needs Docker or Podman, and says what went wrong, such as a process that listened on a port, a write outside the instance's directory, or an image built for amd64. | approved |
| RFS-4-C96 | docs/site/rails.md | Ship it | approved |
| RFS-4-C97 | docs/site/rails.md | Create the app on your fleet, give it instances, a bucket and a secret key base. Then ship the image, promote it, and create the instance. | approved |
| RFS-4-C98 | docs/site/rails.md | Ship before you create the instance. An app's first release makes it a rootfs app, and an instance takes that, and whether it hibernates, from the release when it is created. | approved |
| RFS-4-C99 | docs/site/rails.md | The first start runs release, which migrates the empty database, then starts web, then the worker once web answers. carlos instances list shows the instance's runtime and its workers, and carlos logs shows all three processes. | approved |
| RFS-4-C100 | docs/site/rails.md (fact, D8; struck 2026-11-06: Plan 6 brought carlos run and sessions to rootfs instances, and RFS-4-C154 replaces it) | carlos run does not reach rootfs instances yet. | struck |
| RFS-4-C154 | docs/site/rails.md (rails-guide-run-console) | To run a rake task or open a Rails console on an instance, see [Commands and consoles](/docs/rootfs#commands-and-consoles). | approved |
| RFS-4-C101 | docs/site/rails.md | Deploys and migrations | approved |
| RFS-4-C102 | docs/site/rails.md | A deploy starts the new web beside the old one and moves traffic once the new one answers. release runs first, from the new image, while the old version is still serving. So a migration has to work with the code that is already running: add a column, deploy, use it, and remove the old one in a later deploy. | approved |
| RFS-4-C103 | docs/site/rails.md | When a migration cannot work that way, ship that release with --swap hold. The old version stops, release runs, and the new version starts. Requests wait for a few seconds while that happens. | approved |
| RFS-4-C104 | docs/site/rails.md (fact) | If release fails or runs past its time limit, the deploy stops for that instance and carlos instances list says so. In a normal deploy the old version keeps serving. With --swap hold the old version has already stopped, so the instance is down until a release passes. The next deploy tries again. | approved |
| RFS-4-C105 | docs/site/rails.md | Rolling back a release does not roll back the database. carlos rollback brings the previous image back, and it runs against the schema the newer release left. This is the other reason a migration should work with the code before it. | approved |
| RFS-4-C106 | docs/site/rails.md | During a deploy the old worker stops once the new web is healthy, and then the new worker starts. Two workers never run at once. | approved |
| RFS-4-C107 | docs/site/rails.md | When something crashes | approved |
| RFS-4-C108 | docs/site/rails.md (fact) | The platform starts the app when its box starts, starts web or a worker again when it crashes, and never waits for a visitor to do it. A worker that keeps crashing is started again with a growing delay, and never takes web down with it. | approved |
| RFS-4-C109 | docs/site/rails.md | Limits | approved |
| RFS-4-C110 | docs/site/rails.md | [Rootfs apps](/docs/rootfs) lists the limits. The ones a Rails app meets first: one memory limit for all its processes together, 120 seconds for web to answer after it starts, and at most four workers. | approved |

### docs/site/laravel-and-django.md

| id | file | text | status |
|---|---|---|---|
| RFS-4-C111 | docs/site/laravel-and-django.md | Laravel and Django | approved |
| RFS-4-C112 | docs/site/laravel-and-django.md | The Rails guide's shape works for any framework that runs on Linux. These notes cover what is different for Laravel and for Django. Read [the Rails guide](/docs/rails) first. | approved |
| RFS-4-C113 | docs/site/laravel-and-django.md | Laravel | approved |
| RFS-4-C114 | docs/site/laravel-and-django.md | Serve Laravel with FrankenPHP, which is one HTTP server process. php-fpm speaks FastCGI, not HTTP, so it cannot be web on its own. Bind FrankenPHP to the socket in its Caddyfile: | approved |
| RFS-4-C115 | docs/site/laravel-and-django.md | Point the sqlite connection at the instance's database in config/database.php, and set DB_CONNECTION=sqlite with carlos env set: | approved |
| RFS-4-C116 | docs/site/laravel-and-django.md | The processes: web runs FrankenPHP, a worker runs the queue, release runs the migrations, and console runs tinker. With the database queue driver the jobs live in the same database. | approved |
| RFS-4-C117 | docs/site/laravel-and-django.md | Caddy keeps state in its data and config directories. Point them at /tmp with XDG_DATA_HOME and XDG_CONFIG_HOME in web's env, and turn Caddy's admin endpoint off. | approved |
| RFS-4-C118 | docs/site/laravel-and-django.md | For uploads, Laravel's s3 disk takes the bucket, region and keys from CARLOS_STORE_BUCKET, CARLOS_STORE_REGION, CARLOS_STORE_ACCESS_KEY and CARLOS_STORE_SECRET_KEY in config/filesystems.php. | approved |
| RFS-4-C119 | docs/site/laravel-and-django.md | Leave the opcache JIT off, as it is by default. opcache itself is fine. | approved |
| RFS-4-C120 | docs/site/laravel-and-django.md | Django | approved |
| RFS-4-C121 | docs/site/laravel-and-django.md | Serve Django with Gunicorn, which binds a unix socket itself. Give it the path in gunicorn.conf.py, since commands are not run through a shell: | approved |
| RFS-4-C122 | docs/site/laravel-and-django.md | In settings.py, use the sqlite3 engine with NAME set to os.environ["CARLOS_DB"]. | approved |
| RFS-4-C123 | docs/site/laravel-and-django.md | The processes: web runs gunicorn -c gunicorn.conf.py with your WSGI module, release runs python manage.py migrate --noinput, and console runs python manage.py shell. A worker is whatever your task queue runs. Pick one that keeps its jobs in the database, so it shares the instance's database. | approved |
| RFS-4-C124 | docs/site/laravel-and-django.md | Collect static files when you build the image, and serve them with WhiteNoise. They only need to be read, so the read-only image is fine. | approved |
| RFS-4-C125 | docs/site/laravel-and-django.md | For uploads, django-storages' S3 backend takes the bucket, region and keys from CARLOS_STORE_BUCKET, CARLOS_STORE_REGION, CARLOS_STORE_ACCESS_KEY and CARLOS_STORE_SECRET_KEY in settings.py. | approved |
| RFS-4-C126 | docs/site/laravel-and-django.md | Python's own JIT is off unless you build Python with it. Leave it off. | approved |

### docs/site/cli.md and docs/site/nav.json

| id | file | text | status |
|---|---|---|---|
| RFS-4-C127 | docs/site/cli.md (carlos instances) | For a rootfs app, RUNTIME says `rootfs`, or `rootfs, hibernates` for an instance that sleeps when idle. WORKERS counts the instance's running workers out of the ones it declares, and names a worker that keeps crashing. A binary instance shows `binary` and a dash. | approved |
| RFS-4-C128 | docs/site/cli.md (carlos apps) | carlos apps place refuses a rootfs app, whatever the target, because a rootfs app's instances do not move. Give a rootfs app its fleet with --place fleet/<name> when you create it, before its first ship. [Rootfs apps](/docs/rootfs) says why. | approved |
| RFS-4-C129 | docs/site/nav.json (label) | Rootfs apps | approved |
| RFS-4-C130 | docs/site/nav.json (blurb) | What a rootfs app's image is started with, what it can write, and where it may run. | approved |
| RFS-4-C131 | docs/site/nav.json (label) | Run a Rails app | approved |
| RFS-4-C132 | docs/site/nav.json (blurb) | Build a Rails 8 app into an image, ship it, and run it with a worker on your own boxes. | approved |
| RFS-4-C133 | docs/site/nav.json (label) | Laravel and Django | approved |
| RFS-4-C134 | docs/site/nav.json (blurb) | What changes from the Rails guide for a Laravel or a Django app. | approved |
| RFS-4-C135 | docs/site/nav.json (section) | Guides | approved |

### docs/site/rootfs.md, JIT rows

| id | file | text | status |
|---|---|---|---|
| RFS-4-C136 | docs/site/rootfs.md (fact, R11) | A release shipped with --jit has jit set in its manifest, and every process of its instances runs with that protection off: web, the workers and release. Nothing else about the instance changes. The setting belongs to the release, so a later release can turn it on or off. | approved |
| RFS-4-C137 | docs/site/rootfs.md (fact, R11) | Node stops at start without --jit. node --jitless does run, but only as an interpreter and without WebAssembly, which makes most apps much slower. Ship a Node app with --jit instead. | approved |
| RFS-4-C138 | docs/site/rootfs.md (fact, R11) | carlos ship --check warns when a process runs Node, Bun or Deno and the release is not shipped with --jit, because the check passes on your machine and the box then stops the process at start. | approved |

### Instance create, mixed versions (whole-branch review round 2)

| id | file | text | status |
|---|---|---|---|
| RFS-4-C139 | internal/console/rootfs.go | fleet <fleet> has a box on a platform release older than v0.29.0 (<box> runs <release>). every box of the fleet needs v0.29.0 or later before it can run a rootfs app | approved |
| RFS-4-C140 | internal/console/rootfs.go | <region> has a box on a platform release older than v0.29.0 (<box> runs <release>). every box in <region> needs v0.29.0 or later before it can run a rootfs app | approved |

### carlos ship --check --env (Task 8b, Paul 2026-10-28)

| id | file | text | status |
|---|---|---|---|
| RFS-4-C141 | ship_rootfs.go | with --check, give every process a variable as KEY=VALUE, such as a placeholder secret. repeat it for more than one | approved |
| RFS-4-C142 | ship_rootfs.go | --env takes KEY=VALUE, and <arg> has no = | approved |
| RFS-4-C143 | ship_rootfs.go | --env cannot set <name>: the check sets it, as a box would | approved |
| RFS-4-C144 | ship_rootfs.go | --env works only with --check | approved |
| RFS-4-C145 | docs/site/rails.md | The check runs without your app's config and secrets, so give it placeholders for anything the app reads at boot. The sample needs a secret key and its store's coordinates: | approved |
| RFS-4-C146 | docs/site/cli.md | --env KEY=VALUE gives every process in the check a variable, such as a placeholder secret or a store setting. The check never reads the app's real config or secrets. It sets CARLOS_SOCKET, CARLOS_DB, CARLOS_HOST and CARLOS_REGION itself, so --env cannot set those. | approved |

From the plan: (The WORKERS count `<running>/<total>` alone is a number, not copy, so it has no row. RFS-4-C20, unused in the first draft, is the sample page's database line.)

## Plan 5: egress allow (`2026-10-24-rootfs-apps-5-egress-allow.md`)

From the plan: Human text only. `%s`/`%q`/`%d` are filled by the code. No em dashes. These go into `2026-10-24-rootfs-apps-copy.md` for review before Task 2 writes any of them.

| id | file | text | status |
|---|---|---|---|
| RFS-5-C01 | ship and grant refusal (the grant door and CLI drop the `capabilities: egress: ` prefix) | capabilities: egress: %q is not an address range or a hostname. use a range such as 10.0.0.0/16, a single address, or a name such as db.example.com | approved |
| RFS-5-C02 | ship and grant refusal | capabilities: egress: %q has host bits set. write it as %s | approved |
| RFS-5-C03 | ship and grant refusal | capabilities: egress: %q includes %s, which is %s. egress never opens it | approved |
| RFS-5-C04 | class names in C03 and show | `this host` · `loopback` · `link-local addresses, where the cloud metadata service lives` · `the cloud metadata service` · `multicast` · `reserved addresses` · `an address translation range` | approved |
| RFS-5-C05 | ship and grant refusal | capabilities: egress: %q is wider than /%d. grant the database's own subnet, not a whole network | approved |
| RFS-5-C06 | ship and grant refusal | capabilities: egress: %d destinations, at most %d | approved |
| RFS-5-C07 | ship and grant refusal | capabilities: egress: %q is listed twice | approved |
| RFS-5-C08 | ship refusal | capabilities: egress and doc_engine contradict. doc_engine fences a conversion engine away from private networks, and egress opens them. drop one | approved |
| RFS-5-C09 | grant door 409 | this app already has %d egress destinations. revoke one before you grant another | approved |
| RFS-5-C10 | grant and revoke door 502 | could not publish the egress grant. try again | approved |
| RFS-5-C11 | grant and revoke door 500 | could not save the egress grant. try again | approved |
| RFS-5-C12 | grant door 400 | name at least one destination to grant | approved |
| RFS-5-C13 | revoke door 400, CLI | name the destinations to revoke, or use --all | approved |
| RFS-5-C14 | CLI after grant | granted %s to %s/%s. it applies on the app's own boxes within a minute, to destinations its live build also declares | approved |
| RFS-5-C15 | CLI after revoke | revoked %s from %s/%s. boxes close it within a minute | approved |
| RFS-5-C16 | CLI, revoke of nothing granted | %s/%s had none of those destinations. nothing to revoke | approved |
| RFS-5-C17 | CLI show | granted: %s | approved |
| RFS-5-C18 | CLI show | nothing granted | approved |
| RFS-5-C19 | CLI show | applied: %s (%d address ranges on this instance) | approved |
| RFS-5-C20 | CLI show | not applied: %s | approved |
| RFS-5-C21 | reason `not-own-box`, `box` | egress applies only on the customer's own boxes, and this box is not one | approved |
| RFS-5-C22 | reason `not-nested` | the instance is not nested on this box | approved |
| RFS-5-C23 | reason `manifest-unreadable` | the box could not read the live build's manifest | approved |
| RFS-5-C24 | reason `not-declared` | the live build does not declare egress | approved |
| RFS-5-C25 | reason `not-granted` | nothing it declares is granted | approved |
| RFS-5-C26 | reason `record-unreadable` | the box has not read the grant yet | approved |
| RFS-5-C27 | reason `record-expired` | the grant on this box has expired. the console renews it, so check that the console is running | approved |
| RFS-5-C28 | reason `local-addrs` | the box could not list its own addresses, so it opened nothing | approved |
| RFS-5-C29 | reason `forbidden` | a destination named an address egress never opens | approved |
| RFS-5-C30 | reason `too-many` | more than %d address ranges after resolution | approved |
| RFS-5-C31 | reason `malformed` | a destination was not a valid range | approved |
| RFS-5-C32 | reason `systemctl`, `control-unreachable` | the box's instance control service did not apply it. it retries within seconds | approved |
| RFS-5-C33 | CLI show, per name | %s did not resolve | approved |
| RFS-5-C34 | CLI show, stale box | this box has not reported since %s | approved |
| RFS-5-C35 | CLI show, operator | box %s | approved |
| RFS-5-C36 | CLI usage | `usage: carlos egress grant  --app <a> <destination>...` / `       carlos egress revoke --app <a> (<destination>... \| --all)` / `       carlos egress show   --app <a>` / flags `--account`, `--account-id`, `--console` as in door-key usage / `a destination is an address range such as 10.0.0.0/16, a single address, or a hostname such as db.example.com` / `on a deployment that runs apps for other people, only an owner of the app's account can grant, for an app on one of the account's own fleets, and anyone in the account can revoke. on a deployment run for one customer, only its operators can grant or revoke. anyone in the account can run show` | approved |
| RFS-5-C37 | CLI usage | an app reaches a destination only when its live build declares it too, and only on the customer's own boxes: a fleet box, or any box of a single-tenant deployment | approved |
| RFS-5-C38 | CLI usage | egress opens addresses, not ports. a granted address is reachable on every port, so keep the database's own firewall in place | approved |
| RFS-5-C39 | CLI usage | hostnames are looked up every few seconds, and an address stays open for ten minutes after the name stops returning it. for endpoints that return a different address on each lookup, grant the subnet instead | approved |
| RFS-5-C40 | README, App capabilities | egress lets a nested instance reach private addresses its build names: a database or cache in the customer's own network. The build declares the destinations as "egress": ["10.0.0.0/16", "db.example.com"], and an owner of the account that owns the fleet grants them to the app with carlos egress grant (on a deployment run for one customer, its operator does). A box opens only what the build names and the account grants, only for nested instances, and only on the customer's own boxes. On a box shared with other customers it opens nothing, because a private range there is the platform's own network. Whatever the list says, egress never opens the cloud metadata service, the box's loopback or the box's own addresses. It opens addresses, not ports: a granted address is reachable on every port, so the database's own firewall stays the port fence. | approved |
| RFS-5-C41 | docs/site/cli.md, `### carlos egress` | `Lets an app's nested instances reach private destinations, such as a managed database in your own network. Your app's build declares the destinations, and an owner of your account grants them to the app for its own fleets (on a deployment run for one customer, the deployment's operator grants them). An instance gets only destinations both the build names and the account grants, and only on your own boxes: a fleet box or any box of a single-tenant deployment.` / `Egress opens addresses, not ports. A granted address is reachable on every port, so keep the database's own firewall in place.` / `Hostnames are looked up every few seconds, and an address stays open for ten minutes after the name stops returning it. For endpoints that return a different address on each lookup, grant the subnet instead.` / `Show lists what is granted and, for each instance, whether its box applied it and why not.` | approved |
| RFS-5-C42 | grant door 409 (shared deployment; revoke needs no placement, R8) | %s/%s does not run on a fleet your account owns, so egress cannot be granted to it. place it on one of your fleets first with carlos apps place | approved |
| RFS-5-C43 | ship refusal (rootfs release), replaces RFS-1-C15 | a rootfs release can declare only the egress capability | approved |
| RFS-5-C44 | grant door 403 (shared deployment, a member who is not an owner; R8), printed by the CLI | only an owner of the account can grant egress. anyone in the account can revoke it | approved |

From the plan: String count: **44 IDs** (C04 carries seven class names; C36 and C41 are multi-line blocks). Changed in the Astra R1 round for R8: C36, C40 and C41 (text) and C42 (where it is used); added: C44.

## Plan 6: interactive (`2026-10-24-rootfs-apps-6-interactive.md`)

From the plan: Every string is human text the plan introduces. Existing approved strings it reuses are not listed: run's not-an-instance, `runClassRefusal`, `runMovingMsg`, `runImportMsg`, `runTooManyMsg`, `runDirectModeMsg`, the argv refusals, and the activator stop reasons.

| id | file | text | status |
|---|---|---|---|
| RFS-6-C01 | run.go (usage, runUsageInteractive, built by Plan 6 Task 13) | carlos run --app <app> --instance <host> -it -- <arg>... | approved |
| RFS-6-C02 | run.go (the flags -it and --interactive, runInteractiveFlagUsage, built by Plan 6 Task 13) | run the command in a terminal session. what you type goes to it, and its screen comes back | approved |
| RFS-6-C03 | run.go | -it takes no --file. a session reads from your keyboard instead | approved |
| RFS-6-C04 | run.go | -it takes no --timeout. a session ends after 30 minutes without a keystroke, and after 6 hours at most | approved |
| RFS-6-C05 | run.go | -it takes no --follow. a session cannot be picked up again once its connection is gone | approved |
| RFS-6-C06 | interactive_cli.go | carlos run -it needs a terminal. run it from an interactive shell, or leave out -it to run the command without one | approved |
| RFS-6-C07 | interactive_term_other.go | terminal sessions do not work on Windows yet. use carlos run without -it, or a macOS or Linux terminal | approved |
| RFS-6-C08 | interactive_cli.go (carlos console usage, consoleUsage, built by Plan 6 Task 13) | usage: carlos console --app <app> --instance <host> | approved |
| RFS-6-C09 | interactive_cli.go (carlos console flag --app, built by Plan 6 Task 13) | the app whose console to open | approved |
| RFS-6-C10 | interactive_cli.go (carlos console flag --instance, built by Plan 6 Task 13) | the instance to open it on | approved |
| RFS-6-C11 | interactive_cli.go | carlos console takes no command. it opens the console process the app's manifest declares. to run another command: carlos run -it --app <app> --instance <host> -- <command> | approved |
| RFS-6-C12 | interactive_cli.go | carlos console works only through a signed-in console, and this shell is in direct bucket mode. unset CARLOS_DEPLOYMENT_BUCKET and CARLOS_DEPLOYMENT_DIR, then run carlos auth login --console <url> | approved |
| RFS-6-C13 | interactive_cli.go (a Status line, built by Plan 6 Task 13) | %s: waiting for its box to open the session | approved |
| RFS-6-C14 | interactive_cli.go (a Status line, built by Plan 6 Task 13) | %s: starting the session. a sleeping instance wakes first | approved |
| RFS-6-C15 | interactive_cli.go (a Status line, built by Plan 6 Task 13) | %s: connected. the session ends when the command exits | approved |
| RFS-6-C16 | interactive_cli.go | could not open a session connection to %s: %v | approved |
| RFS-6-C17 | interactive_cli.go | lost the connection to %s. the box closes the session within two minutes | approved |
| RFS-6-C18 | interactive_cli.go (sessionExit, built by Plan 6 Task 13) | %s: no box opened the session within 60 seconds. its box may be running an older release, or may not reach the console | approved |
| RFS-6-C19 | interactive_cli.go (sessionExit, built by Plan 6 Task 13) | %s: the session ended after 30 minutes without a keystroke | approved |
| RFS-6-C20 | interactive_cli.go (sessionExit, built by Plan 6 Task 13) | %s: the session ended at its 6 hour limit | approved |
| RFS-6-C21 | interactive_cli.go (sessionExit, built by Plan 6 Task 13) | %s: the session was interrupted: %s | approved |
| RFS-6-C22 | interactive_cli.go (sessionExit, built by Plan 6 Task 13) | %s: the connection to its box dropped, so the session was closed | approved |
| RFS-6-C23 | interactive_cli.go (sessionExit, built by Plan 6 Task 13) | %s: the session was cancelled before it started | approved |
| RFS-6-C24 | interactive_cli.go (sessionExit, built by Plan 6 Task 13) | %s: the box is not on the nested layout yet, so it cannot open a session | approved |
| RFS-6-C25 | interactive_cli.go (sessionExit, built by Plan 6 Task 13) | %s: the box has host claims armed. it cannot open a session yet | approved |
| RFS-6-C26 | interactive_cli.go (sessionExit, built by Plan 6 Task 13) | %s: the instance did not wake. %s | approved |
| RFS-6-C27 | internal/console/apiinteractive.go (console door, built by Plan 6 Task 10; `sessionExit` is Task 13's) | interactive sessions are off for %s. an owner can turn them on with carlos apps set %s --interactive on | approved |
| RFS-6-C28 | interactive_cli.go (sessionExit, built by Plan 6 Task 13) | %s was deleted and created again after this session was requested. the session did not start | approved |
| RFS-6-C29 | interactive_cli.go (sessionExit, built by Plan 6 Task 13) | %s is an import that is not committed yet. the session did not start | approved |
| RFS-6-C30 | interactive_cli.go (sessionExit, built by Plan 6 Task 13) | %s: its box is still closing the last session. try again in a minute | approved |
| RFS-6-C31 | interactive_cli.go (sessionExit, built by Plan 6 Task 13) | carlos run: the box did not open the session: %s | approved |
| RFS-6-C32 | internal/console/apiinteractive.go (console door, built by Plan 6 Task 10) | %s already has an interactive session open, started by %s | approved |
| RFS-6-C33 | internal/console/apiinteractive.go (console door, built by Plan 6 Task 10) | %s runs a release that declares no console process. add a console entry to processes in the app's manifest, or name the command: carlos run -it --app %s --instance %s -- <command> | approved |
| RFS-6-C34 | internal/console/apiinteractive.go (console door, built by Plan 6 Task 10) | interactive sessions need this console to hold the release signing key | approved |
| RFS-6-C35 | internal/console/apiinteractive.go (console doors on a host-claim console, built by Plan 6 Task 10; the box door is Task 11's) | interactive sessions are not available on this console yet. they need the host-claim launch protocol | approved |
| RFS-6-C36 | internal/console/apiinteractive.go (console door, built by Plan 6 Task 10) | the session request is malformed | approved |
| RFS-6-C37 | internal/console/apiinteractive.go (console door, built by Plan 6 Task 10) | could not open the session. try again | approved |
| RFS-6-C38 | internal/console/apiinteractivesetting.go (setting door) | only an owner of the account can turn interactive sessions on | approved |
| RFS-6-C39 | internal/console/apiinteractivesetting.go (setting door) | say whether interactive sessions are on or off | approved |
| RFS-6-C40 | internal/console/apiinteractivesetting.go (setting door audit detail) | turned interactive sessions %s for %s (%s) | approved |
| RFS-6-C41 | apps_swap.go (usage) |   --interactive on\|off    whether members may open a terminal session on the app's instances, with carlos run -it or carlos console. it is off until an owner turns it on. a session can read and change everything the instance can | approved |
| RFS-6-C42 | apps_swap.go (flag `--interactive`) | on or off: whether members may open terminal sessions on the app's instances | approved |
| RFS-6-C43 | apps_swap.go | apps set: --interactive is on or off, not %q | approved |
| RFS-6-C44 | apps_swap.go | %s: interactive sessions are on. any member can open a terminal on its instances with carlos run -it | approved |
| RFS-6-C45 | apps_swap.go | %s: interactive sessions are off | approved |
| RFS-6-C46 | apps_swap.go | apps set: the change did not stick (the console stored interactive %s). run it again | approved |
| RFS-6-C47 | apps_swap.go (superseded verbatim by SR-2-C17 for Plan 2 slice 1a; appsSetNothing, replacing today's IP1-57 `apps set: nothing to set. Pass --swap, --swap-concurrency, --egress-allow or --size`, also held by the zero-downtime record zdd.apps-set.nothing and the instance-policy record IP1-57, which change with it; revised 2026-10-30 by the Plan 6 preflight, PF-10, to keep --egress-allow and --size; the first draft read `apps set: nothing to set. Pass --swap, --swap-concurrency, --interactive or one of the update settings`) | apps set: nothing to set. pass --copies, --swap, --swap-concurrency, --egress-allow, --size or --interactive | approved |
| RFS-6-C48 | internal/host/interactive.go (`carlos logs`, sessionStartedLine, built by Plan 6 Task 12) | interactive session %s opened by %s | approved |
| RFS-6-C49 | internal/host/interactive.go (`carlos logs`, sessionEndedLine, built by Plan 6 Task 12) | interactive session %s ended with exit %d after %s | approved |
| RFS-6-C50 | internal/host/interactive.go (`carlos logs`, sessionEndedLine, built by Plan 6 Task 12) | interactive session %s ended after %s: %s | approved |
| RFS-6-C51 | internal/host/interactive.go (`carlos logs` reason, sessionEndWords, built by Plan 6 Task 12) | 30 minutes passed without a keystroke | approved |
| RFS-6-C52 | internal/host/interactive.go (`carlos logs` reason, sessionEndWords, built by Plan 6 Task 12) | it reached its 6 hour limit | approved |
| RFS-6-C53 | internal/host/interactive.go (`carlos logs` reason, sessionEndWords, built by Plan 6 Task 12) | the person's connection closed | approved |
| RFS-6-C54 | internal/host/interactive.go (`carlos logs` reason, sessionEndWords, built by Plan 6 Task 12) | the box lost its connection to the console | approved |
| RFS-6-C55 | internal/host/interactive.go (`carlos logs`, sessionEndedLine, built by Plan 6 Task 12) | interactive session %s did not start: %s | approved |
| RFS-6-C56 | internal/host/interactive.go (`carlos logs` refusal, sessionRefusedWords, built by Plan 6 Task 12) | interactive sessions are off for this app | approved |
| RFS-6-C57 | internal/host/interactive.go (`carlos logs` refusal, sessionRefusedWords, built by Plan 6 Task 12) | the box was still closing the last session | approved |
| RFS-6-C58 | docs/site/cli.md (carlos run, a paragraph; was `cli.md`, `### carlos run`; built by Plan 6 Task 14; text amended 2026-12-03 to the passkey gate copy pass, LUNA-COPY-RESULT-INTERACTIVE-PASSKEY.md, applied in dd884ea8d; amended 2026-12-22 for #2090, LUNA-COPY-RESULT-CONSOLE-SURVIVES-DEPLOYS.md row DOC-cli-1) | With `-it`, the command runs in a terminal session instead: what you type goes to it and its screen comes back, so a REPL or a shell works. The app must allow it first, with `carlos apps set <app> --interactive on`, which only an owner can do. A session ends when the command exits, after 30 minutes without a keystroke, at 6 hours or at the app's shorter limit, or soon after your connection drops. A deploy or a restart of the app leaves an open session running the build it started on until it ends. The deploy does not wait, and carlos prints a line naming the build that is now live. A deploy or restart that has to stop the instance before it starts it again, a move of the instance and a restart of its box end the session. `Ctrl-C` and `Ctrl-D` go to the command. One session at a time per instance, beside any run. Who opened it, where, when it ended and how are in the audit log. What you type and what it prints are not kept. | approved |
| RFS-6-C59 | docs/site/cli.md (carlos console, a section; was `cli.md`, `### carlos console`; built by Plan 6 Task 14) | Opens the console process your app's manifest declares, in a terminal session, as carlos run -it would. carlos ship fills one in for Rails, Laravel and Django apps when the manifest has none. An app without one is refused, and the message says how to name a command instead. | approved |
| RFS-6-C60 | docs/site/cli.md (carlos apps set, a paragraph; was `cli.md`, `carlos apps set`; built by Plan 6 Task 14; text amended 2026-12-03 to the passkey gate copy pass, LUNA-COPY-RESULT-INTERACTIVE-PASSKEY.md, applied in dd884ea8d) | `--interactive on` lets any member open a terminal session on the app's instances with `carlos run -it` or `carlos console`. A session can read and change everything the instance can, so it is off until an owner turns it on. Any member can turn it off. Each session also needs a passkey approval. [Interactive sessions](#interactive-sessions) below explains how that works and how to change it. | approved |
| RFS-6-C61 | docs/site/cli.md (carlos run, exit codes, a paragraph; was `cli.md`, exit codes; built by Plan 6 Task 14; text amended 2026-12-03 to the passkey gate copy pass, LUNA-COPY-RESULT-INTERACTIVE-PASSKEY.md, applied in dd884ea8d) | A session exits with the command's own status, 124 when it ended for lack of keystrokes or at its time limit, 125 when it was interrupted or its box's connection dropped, 130 when you cancelled it before it started, 3 when the box refused it or none opened it within 60 seconds, 2 when the console refused it, and 1 when `carlos` lost its connection to the console. | approved |
| RFS-6-C62 | docs/site/cli.md (carlos run, a paragraph after RFS-3-C27's; was `cli.md`, `### carlos run`, replaces RFS-3-C28; built by Plan 6 Task 16) | On a customer fleet, the instance's box reaches the console for the run itself, so carlos run works there as it does on any other box. | approved |
| RFS-6-C63 | internal/host/runrelay.go (`carlos logs`, runGrantUnverifiedLine: box, a run grant that did not verify; built by Plan 6 Task 16) | run %s was not started on this box: its grant could not be verified | approved |
| RFS-6-C64 | internal/host/runrelay.go (`carlos logs`, runRelayLostLine: box, the relay dropped mid-run; built by Plan 6 Task 16) | run %s lost its connection to the console, so it was stopped | approved |
| RFS-6-C65 | run.go (parseRunArgs: `carlos run -it` or `--interactive` given with `--idempotency-key`; printed to stderr before the usage text, exit 2; added 2026-10-30 by the Plan 6 preflight, PF-11) | -it takes no --idempotency-key. a session is never repeated by a retry | approved |
| RFS-6-C66 | apps_swap.go (a fragment: superseded verbatim by SR-2-C13 for Plan 2 slice 1a; the first line of appsSetUsage, adding the --interactive flag; supersedes the approved first line of the zero-downtime record zdd.apps-set.usage and the instance-policy record GAP-2, which change with it and are marked superseded by RFS-6-C66; added 2026-10-31, the Task 4 report's concern 2) | usage: carlos apps set <app> [--copies <n>] [--swap overlap\|hold] [--swap-concurrency <n>] [--interactive on\|off] [--account <sqid\|name>] [--account-id <sqid>] [--console <origin>] [--egress-allow <ip|range|name,...>] [--size <size>] | approved |
| RFS-6-C67 | apps_swap.go (appsSetInteractiveNotFound: `carlos apps set <app> --interactive` when the console answers 404 with no JSON error; added 2026-10-31, the Task 4 report's concern 3) | not found: either %s is not an app in this account, or this console predates --interactive (update the console, then run this again) | approved |
| RFS-6-C68 | internal/console/apiinstanceimport.go (handleAPIImportAbort: an import's abort while an interactive session is open, provision.ErrInteractiveOpen, HTTP 409, beside the open-run refusal; added 2026-10-31) | An interactive session is open on %s. Wait for it to end, then abort. | approved |
| RFS-6-C69 | internal/host/interactive.go (`carlos logs` reason, sessionEndWords, interactive.EndReplaced; added 2026-10-31) | a newer session on the same instance replaced it | approved |
| RFS-6-C70 | main.go (a fragment: the console line of carlos help's usage, after the run line; added 2026-10-31, approved unchanged by Paul in his copy review 2026-10-31) |   console         open the console process your app's manifest declares, on one instance, in a terminal session | approved |
| RFS-6-C71 | interactive_cli.go (sessionExit: RFS-6-C21's reason for EndHangup; added 2026-10-31, approved unchanged by Paul in his copy review 2026-10-31) | your connection to the console closed | approved |
| RFS-6-C72 | interactive_cli.go (sessionExit: RFS-6-C21's reason for an interrupted End with no Detail; added 2026-10-31, approved unchanged by Paul in his copy review 2026-10-31) | the box ended it without saying why | approved |
| RFS-6-C73 | interactive_cli.go (sessionExit: RFS-6-C21's reason for an end code this CLI does not know, the code; added 2026-10-31, approved unchanged by Paul in his copy review 2026-10-31) | the box gave a reason this version of carlos does not know (%s) | approved |
| RFS-6-C74 | interactive_cli.go (session: carlos got SIGTERM, SIGHUP or an outside SIGINT after the session started; the host, then the signal's name; exit 128+n; added 2026-10-31, approved unchanged by Paul in his copy review 2026-10-31) | %s: the session ended because carlos received %s | approved |
| RFS-6-C75 | interactive_cli.go (restoreFailedMsg: printed to stderr when a session's terminal could not be restored, after the retry; the error; added 2026-10-31, approved unchanged by Paul in his copy review 2026-10-31) | carlos could not put your terminal back to normal: %v. run reset to fix it | approved |
| RFS-6-C76 | internal/console/auditdetail.go (auditSessionSentence: interactive-start row's Activity sentence: the command, then the release; added 2026-11-01, approved unchanged by Paul in his copy review 2026-11-01) | Opened a terminal running %s (%s) | approved |
| RFS-6-C77 | internal/console/auditdetail.go (auditSessionSentence: interactive-start row with no release recorded; added 2026-11-01, approved unchanged by Paul in his copy review 2026-11-01) | Opened a terminal running %s | approved |
| RFS-6-C78 | internal/console/auditdetail.go (auditSessionSentence: interactive-end row for a command that exited; the run rows' after/on tails follow; added 2026-11-01, approved unchanged by Paul in his copy review 2026-11-01) | Terminal session ended with exit code %d | approved |
| RFS-6-C79 | internal/console/auditdetail.go (auditSessionSentence: interactive-end row ended for a reason: RFS-6-C51 to C54, C69, or the box's own words; added 2026-11-01, approved unchanged by Paul in his copy review 2026-11-01) | Terminal session ended: %s | approved |
| RFS-6-C80 | internal/console/auditdetail.go (auditSessionSentence: interactive-end row interrupted with no words recorded; added 2026-11-01, approved unchanged by Paul in his copy review 2026-11-01) | Terminal session was interrupted | approved |
| RFS-6-C81 | internal/console/auditdetail.go (auditSessionSentence: interactive-end row no box opened; added 2026-11-01, approved unchanged by Paul in his copy review 2026-11-01) | No box opened the terminal session | approved |
| RFS-6-C82 | internal/console/auditdetail.go (auditSessionSentence: interactive-end row cancelled before it started; added 2026-11-01, approved unchanged by Paul in his copy review 2026-11-01) | Terminal session was cancelled before it started | approved |
| RFS-6-C83 | internal/console/auditdetail.go (auditSessionSentence: interactive-refused row (the console's sentence) and an interactive-end row the box refused (its code); added 2026-11-01, approved unchanged by Paul in his copy review 2026-11-01) | Terminal session was refused (%s) | approved |
| RFS-6-C84 | internal/console/auditdetail.go (auditSessionSentence: interactive-end row with an end it does not know; added 2026-11-01, approved unchanged by Paul in his copy review 2026-11-01) | Terminal session ended | approved |

## Conflicts

No id is listed by two plans, and no id repeats inside a plan. No row's text
differs from the plan's own task steps. (RFS-2-C08 was the one that did; Plan 2
Task 5's test now uses the table text.)

Not a conflict, noted for the gate: RFS-1-C02, C03, C06 and C08 render their
`<name>`, `<var>` and `<dir>` with `%q` (quoted), as Plan 1 Task 2 says; the
other Plan 1 rows use `%s` or `%d`.

## Referenced but not in a table

Checked in every plan and in the index: each full `RFS-<n>-C<nn>` id, and each bare `C<nn>` in the plan's own task steps. Every one is in the deck except these, none of which is a string:

- `RFS-0-C01`, `RFS-1-C1`, `RFS-1-C00`, `RFS-1-C001`, `RFS-4-C0100`, `RFS-4-C1000`, `RFS-7-C01`: the bad-id examples in Plan 1 Task 1's id-pattern test (they must be refused).
- `RFS-6-C99`: a good-id example in the same test (the others, RFS-1-C01, RFS-4-C100 and RFS-4-C138, are deck rows).
- `RFS-2-C03a`: the index's note that Plan 2's first-draft id is now `RFS-2-C12`.

## Counts

Live rows are `pending` (or `approved`); struck rows are kept for history.
RFS-3-C13 was struck on 2026-10-26 by the Plan 3 pre-flight (row 3.1), and
RFS-3-C25 the same day by Paul's Task 15 round 3 ruling. RFS-4-C03 and C04
were struck by the Plan 4 pre-flight (row 4.4).
RFS-1-C15 is live until Plan 5 Task 2a strikes it (Astra R2 finding 5).
RFS-3-C28 was struck on 2026-10-31 by Plan 6 Task 16 (runs reach fleet
boxes, ruling R7); it was never built.
RFS-4-C100 was struck on 2026-11-06 (rails-guide-run-console): Plan 6
brought carlos run and terminal sessions to rootfs instances, so the line
was wrong. RFS-4-C148 to C154 replace it with a Commands and consoles
section on the Rootfs page and a pointer in the Rails guide; Paul approved
all seven unchanged in his copy review on 2026-11-06.
RFS-4-C155 (2026-11-22, #1349: carlos ship adds /etc/hosts) was approved
by a Luna copy pass under Paul's delegation; its revision was applied,
then ", or a link to one" added when Astra R1 kept a symlinked hosts
file's target.
RFS-4-C156 (2026-11-25, #1419: rootfs processes may read NETLINK_ROUTE)
was reviewed by a Luna pass under Paul's delegation; its revision was
applied with two facts corrected (getifaddrs lists interfaces and
addresses, not routes; Go's net.Interfaces does not use getifaddrs).

Recounted from the rows on 2026-10-30 (Plan 6 amendment, Astra R1 P2-7);
the earlier counts had not followed Plans 1 and 4's later rows.

- Plan 1: 99 live, 0 struck, 99 rows
- Plan 2: 12 live, 0 struck, 12 rows
- Plan 3: 32 live, 3 struck, 35 rows
- Plan 4: 152 live, 3 struck, 155 rows (RFS-4-C100 struck and RFS-4-C148 to C154 added on 2026-11-06; RFS-4-C155 added on 2026-11-22; RFS-4-C156 on 2026-11-25)
- Plan 5: 44 live, 0 struck, 44 rows
- Plan 6: 75 live, 0 struck, 75 rows (RFS-6-C47 revised and RFS-6-C65 added and approved on 2026-10-30; RFS-6-C66 to C75 added and approved on 2026-10-31)
- Total: 414 live, 6 struck, 420 rows
