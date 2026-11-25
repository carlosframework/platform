# Census approval: release-copy-across-consoles

Ruling `census-ruling-release-copy-across-consoles`. The independent reviewer approves or rejects every change below, 7 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `cli.go` `runShip` | body | unchanged (2) | takes --from-release <dir> and, after the environment refusal and before the file-argument checks, hands the ship to runShipFromRelease (ship_from_release.go). a person's ship command run from their own machine against a console; no root read, no box state; read sites unchanged (2). |

Envelopes re-pinned: `.`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `cli.go` `runShip`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input;rev3=census-ruling-rootfs-apps-1;basis=rootfs Plan 1 Task 9: takes --rootfs, --processes, --hibernate, --jit and --check and hands a rootfs ship to runShipRootfs (ship_rootfs.go) before the binary path; the --notes-file ReadFile moved into shipNoteText (its own row, the same read of the file the person named) and the direct-mode version mint into mintDirectVersion; one read site fewer, none added; Task 12: the --hibernate flag help is RFS-1-C32's new text, the same reads;rev3=census-ruling-edge-asset-cache-1;basis=takes --assets (repeatable), checks the folders with checkShipAssets (release.ValidAssetPaths; refused on a static site) before the mode split, carries them into the API meta (sess.shipAssets) and the direct-mode manifest (shipAssetsBlock), and passes them to runShipRootfs (rootfsShipOpts.assets), which runs the same check and carries them the same two ways; after a direct-mode ship has stored a release declaring folders, directShipAssetGens runs the console ship door's backfill (provision.MintMissingAssetGens: lists the app's record keys and gives each record without an asset generation one, a CAS write in the deployment bucket as the person running the CLI) and fails naming any record it could not mint; read sites unchanged (2), none added;rev3=census-ruling-rootfs-apps-4;basis=adds the repeatable --env flag and refuses it before anything else unless --check is given (shipEnvRefusal, parseShipCheckEnv); the parsed values go into rootfsShipOpts.checkEnv. --env values reach the check's local container runtime as -e argv only, never root, never a box. No read added; read sites unchanged (2).;rev3=census-ruling-stateless-replicas-1;basis=Carry --stateless into binary/API and rootfs ship options; same two read sites, no new read.;rev3=census-ruling-platform-mail-submission;basis=Task 6: a --mail flag (only "submit" accepted, refused with one line otherwise, and refused with --rootfs), set on the manifest in direct-bucket mode and sent to the console in API mode, where a console that does not echo it is refused (ship_mail.go, apimode.go), as --stateless is. A person's ship command; no root read, no box state.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `release_pull.go:apiSession.pullArtifact`: reads +file:CreateTemp, +file:ReadAll; written legacy, accepted-legacy, frozen
- new `release_pull.go:apiSession.releaseManifestRaw`: reads +file:ReadAll; written legacy, accepted-legacy, frozen
- new `release_pull.go:lockPullDir`: reads +file:OpenFile; written legacy, accepted-legacy, frozen
- new `release_pull.go:publishManifest`: reads +file:CreateTemp; written legacy, accepted-legacy, frozen
- new `release_pull.go:pullRelease`: reads +file:Lstat; written legacy, accepted-legacy, frozen
- new `ship_from_release.go:hashReleaseFile`: reads +file:Open; written legacy, accepted-legacy, frozen
- new `ship_from_release.go:loadReleaseDir`: reads +file:ReadFile; written legacy, accepted-legacy, frozen

Seal: `6921575b59564ed947e30c02e314dd429016c6c11a85db9b8af50b2f31d5a5db` → `892cf87db700600490e3ec9e944f9dbe7151e43bc5471090634f1735bcb9a7bd`.

Overlay: `internal/provision/testdata/plan14-root-reads-release-copy-across-consoles.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
