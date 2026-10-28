One P2 finding; no P1 findings. Reviewed `origin/main...d0b4af5c3d9953715ec3ec47a3a15250b1d6e43d`, round 1.

- **P2 — The 443 follow-up requires a forwarding-protocol change.** [Spec:500](docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md#L500) says the NLB target forwards cross-region backhaul to the holder. But §6.4, lines 258–264, forbids forwarding an already-forwarded request; §6.5 permits only a limited retry by the original box. If a cross-region POST reaches an NLB target other than the holder, that target returns 503 and the original box cannot retry the POST. **Fault family:** bounded forwarding and loop prevention. State that closing 443 also depends on a separately designed change to this protocol; implementing §6 alone is insufficient.

The bootstrap call runs after credential repair and before unit arming. Its directory rules have matching ownership and modes across bind aliases; they do not remove existing sockets. The probe fixtures use `f`, which preserves existing contents. Failure stops bootstrap before arming, appropriately refusing incomplete setup. Staging prints the same relative command order, although its test does not execute the live branch. These file-operation semantics match [https://www.freedesktop.org/software/systemd/man/latest/tmpfiles.d.html](https://www.freedesktop.org/software/systemd/man/latest/tmpfiles.d.html).

All production `RouteFor` callers were checked. Existing owned rows retain their paths; flat HA rows receive the shape warning, and adoption refuses their mismatch. Legacy records retain their previous derivation. Seed swap, relocation and root updates already request nested paths. Held mints and root landing registration retain their hold and authority checks.

`git diff --check` passed. Targeted tests could not start: the read-only sandbox prevented Go from creating its work directory. Network restrictions prevented reading #446 or recording the census verdict on #280. No files were changed.

**READY AFTER FIXES**

Census verdict for `census-ruling-fresh-box-446` at the reviewed tip:

| Unit or envelope | Verdict | Evidence and basis |
|---|---|---|
| `bootstrapWith` | **Approve** | `internal/host/bootstrap.go:550–619`: fixed command and freshly written configuration; credential repair remains first; errors prevent arming. |
| `RouteFor` | **Approve** | `internal/provision/reconcile.go:522–577`: paths remain derived from the record’s host; no new input source or weakened validation. Drift/adoption checks remain at lines 1890–1923. |
| `internal/host` envelope | **Approve** | Reviewed the new command at `bootstrap.go:297`, both call sites, configuration at lines 64–113, and the added staging test at `host_test.go:1992`. Existing root caller checks remain intact. |
| `internal/provision` envelope | **Approve** | Reviewed the complete `RouteFor` change, every production caller, and `reconcile_test.go:3788`. The change neither rewrites existing paths nor changes legacy derivation. |