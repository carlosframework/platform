# Census approval: rootfs-apps-1

Ruling `census-ruling-rootfs-apps-1`. Every change below keeps the disposition it already has, so it needs an approval, not a decision.

| unit | change | read sites | what changed |
|---|---|---|---|
| `cli.go` `runShipAPI` | body | unchanged (2) | rootfs Plan 1 Task 9: the success lines moved into printAPIShipped, which ship_rootfs.go shares; the same result returned; no read added |
| `internal/console/apicli.go` `Server.handleAPIShip` | body | unchanged (1) | rootfs Plan 1 Task 8: takes kind rootfs (meta via shipMeta, the body bound lowered once the kind is known through shipBody), refuses a release of the wrong kind or hibernation before any part is read (release.CheckShipKind), hands a rootfs body to shipRootfsParts and gives its ship slot back once that holds its scratch; a kind refused at publication answers as at the door; refusal sentences named as constants; the same read, no read added |
| `internal/hostops/mutation_boundary_putfrom.go` `conditionalRecordStore.PutFrom` | body | unchanged (1) | rootfs Plan 1 Task 3: the same rootfs image key streams past the record checks beside the GeoIP blob key (a rootfs image is never a record body); the same read, no read added |
| `internal/hostops/mutation_boundary_putfrom.go` `mutationBoundary.PutFrom` | body | unchanged (1) | rootfs Plan 1 Task 3: a create-only put of an exact release rootfs image key (release.IsRootfsArtifactKey) now streams to the raw store after the boundary decides it, bounded by release.MaxRootfsBytes (streamLimit), as a GeoIP blob already did; the same read, no read added |
| `cli.go` `runShip` | sites | -file:ReadFile | rootfs Plan 1 Task 9: takes --rootfs, --processes, --hibernate, --jit and --check and hands a rootfs ship to runShipRootfs (ship_rootfs.go) before the binary path; the --notes-file ReadFile moved into shipNoteText (its own row, the same read of the file the person named) and the direct-mode version mint into mintDirectVersion; one read site fewer, none added; Task 12: the --hibernate flag help is RFS-1-C32's new text, the same reads |

Envelopes re-pinned: `.`, `internal/console`, `internal/hostops`, `internal/release`, `internal/rootfsimage`.

Seal: `bd1e86c9dc0a0d33ea9b9b66483c58f79d71cfec62b45841d616124ae75d402f` → `9cf49b684449c9b4c8b2356afa1ec0a7bb6403011de005f12e4877101bb74ddc`.

Overlay: `internal/provision/testdata/plan14-root-reads-rootfs-apps-1.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.

## Decisions (hand-written, not by census-propose)

census-propose refuses new units, so these 49 rows are in a second overlay, `internal/provision/testdata/plan14-root-reads-rootfs-apps-1-new.tsv`, written by hand following the chain's overlays and loaded just before the approvals above (seal `d62eabd3…` → `bd1e86c9…`, chained after plans-3b-never-sleep, main's last overlay at the merge of origin/main). Each is `legacy accepted-legacy` at J4 with `rev3=census-ruling-rootfs-apps-1` from the start. None is a box unit. The per-unit basis is in the overlay; in short:

| where | units | runs as | what it reads |
|---|---|---|---|
| `cli.go` | `shipNoteText` | the carlos CLI, as the person | the `--notes-file` the person named (moved out of `runShip`) |
| `ship_rootfs.go` | `readProcessesFile`, `buildRootfs` | the CLI, as the person | the `--processes` file the person named; creates `rootfs.squashfs` in its own scratch under the system temp dir |
| `ship_runtime.go` | `execRunner`, `openRootfsSource` | the CLI, as the person | runs the docker or podman CLI; stats the source the person named, or exports a local image name into its own scratch |
| `ship_check.go` | `const#2`, `rootfsCheck.runArgs`, `runRootfsCheck` | the CLI, as the person | nothing: paths inside the check container, a `Command` field, `crypto/rand.Read` |
| `ship_check_probe.go` | `cachedCheckProbe`, `fileSHA256`, `writeFileAtomic`, `checkProbeBinary`, `staticELF` | the CLI, as the person | the probe it caches under the user cache dir, and the running carlos executable |
| `ship_check_probe.go` | `listeningPorts` | the in-container probe (`__rootfs-check-probe`, uid 65534 inside the `--check` container) | `/proc/net/tcp` and `/proc/net/tcp6` inside that container |
| `internal/rootfsimage` (29 units in `archive.go`, `dir.go`, `errors.go`, `flatten.go`, `framework.go`, `oci.go`, `processes.go`, `progarch.go`, `squashfs.go`, `tar.go`, `tree.go`) | | the CLI, as the person (imported only by the files above) | the image or directory the person named, and the spool in the CLI's own scratch; about half read no file (a `Command` field, an `io.Reader`'s `Read`, an in-memory tree lookup) |
| `internal/console/apiship_rootfs.go` | `shipBody.Read`, `spoolRootfsPart` | the console (`console.service`, user carlos-console) | the request body; creates its spool in its own directory under the seed scratch |
| `internal/release/rootfs_ship.go` | `hashSpooledFile`, `putImmutableFrom` | the console, and the CLI in direct mode, via `ShipSpooled` only | the image file the caller spooled itself |
| `internal/release/rootfs.go` | `type Process`, `validateProcess` | every carlos binary | nothing: matched on the field name `Command` |

After the final review (Astra, 2026-10-25), six of these rows were regenerated by hand, their dispositions unchanged and no read added: `internal/rootfsimage/dir.go` `readDir` (refuses on the entry budget; digest), `internal/rootfsimage/processes.go` `ApplyImageConfig` (keeps `..` in the working dir; digest and `Command` offsets), `ship_check_probe.go` `cachedCheckProbe` and `writeFileAtomic` (the stop lifecycle holds the atomic write; digests, one `CreateTemp` offset), `ship_runtime.go` `execRunner` (holds the lifecycle while the runtime child runs; digest and the `CommandContext` offset), and `internal/console/apiship_rootfs.go` `spoolRootfsPart` (wording only: it reads the incoming multipart part and writes an `O_WRONLY` spool; the same `OpenFile`, the same digest). The `-new` seal moved from `975d70da…` to `3feee5d9…`, and the approvals overlay above was re-run on top of it.

At the merge of origin/main (2026-10-25) all 49 rows stood as they were: the same kinds and digests against the merged code. Only the overlay's header and its seal moved (`3feee5d9…` became `bd1e86c9…`, since the chain before it now ends at plans-3b-never-sleep's `d62eabd3…`). The approvals overlay above was re-run on top with the same five claims. Its units and classes are unchanged. `Server.handleAPIShip`'s digest moved again because main's plans 3b added the daemon check to the door (the same `ReadAll`, at a later offset), and the `.`, `internal/console` and `internal/release` envelopes were re-pinned against the merged code.

## Record-write census (hand-written, `internal/provision/rootfs_apps_1_census_test.go`)

Layered on `plans3bWriteCensusInventory` (main's newest at the merge of origin/main); the entries below are unchanged by the merge.

- New, `nonrecord`: `rootfs_ship.go` `putImmutableFrom` (the create-only streamed put of a release artifact) and `establishShipKind` (the create-only put of `apps/<acct>/<app>/kind.json`, once per app; Task 8 wrapped its errors, the same put).
- New, `key-site`: `ship_check.go` `const#2`, the instance's paths inside a `--check` container (`/data/instances/check`, `/run/carlos/instances/check`) on volumes the check made on the person's machine. It writes no record and names no bucket key.
- Re-pinned, class and kinds unchanged: `mutationBoundary.PutFrom` and `conditionalRecordStore.PutFrom` (a rootfs image key streams, as a GeoIP blob does; never a record body), and `main.go` `main` (dispatches `__rootfs-check-probe` before the command switch).

## go.mod

One new direct module, `github.com/KarpelesLab/squashfs v1.2.0` (the pure-Go squashfs writer and reader, used only by `internal/rootfsimage`), with two indirect lines it brings: `github.com/hanwen/go-fuse/v2 v2.1.0` and `github.com/ulikunitz/xz v0.5.10`. The `.` envelope above covers `go.mod` and `go.sum`.
