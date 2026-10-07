| Round 2 finding | Rev 3 sufficient? | Why |
|---|---|---|
| 6. Agent cannot read updated proof policy | Yes | §4.5 specifies a separate root-owned `0644` file, reread by both processes each pass. |
| 7. D2 prevents rollback across program changes | Yes | §3.2 now records and seeds program history for every route kind. |
| 9. Rehearsal encounters ship-side D2 | Yes | §6 explicitly selects an older client in direct-bucket mode. |
| 10. Rollback affects unrelated processes | No | [§2.3](/home/paulca/amadan.net/carlos/platform-design-console-release-defences/docs/superpowers/specs/2026-10-06-console-release-defences-design.md:170) still groups equal empty `Addr` values, including unrelated routes with distinct [Unix sockets](/home/paulca/amadan.net/carlos/platform-design-console-release-defences/internal/registry/registry.go:40). |
| 11. Shared-host stamps and refusal coverage | No | [§2.3](/home/paulca/amadan.net/carlos/platform-design-console-release-defences/docs/superpowers/specs/2026-10-06-console-release-defences-design.md:175) restores only routes moved **this pass**; a sibling advanced by an interrupted earlier pass remains incorrectly stamped when the bound host subsequently fails. |
| 12. Binding fallback suppresses restart errors | Yes | §2.2 explicitly preserves the command’s error and existing rollback behavior. |

New finding at `aa05924e`:

13. **P2 — Re-promoting the rejected version does not trigger the promised retry.** [§2.5](/home/paulca/amadan.net/carlos/platform-design-console-release-defences/docs/superpowers/specs/2026-10-06-console-release-defences-design.md:210) says re-promoting the same version changes `PromotedAt`, clears the refusal, and “needs nothing new.” However, [`PromoteOnLadder`](/home/paulca/amadan.net/carlos/platform-design-console-release-defences/internal/release/release.go:910) returns a successful no-op when the channel already names that version, without rewriting the pointer. Both the [direct CLI](/home/paulca/amadan.net/carlos/platform-design-console-release-defences/cli.go:2417) and [console API](/home/paulca/amadan.net/carlos/platform-design-console-release-defences/internal/console/apicli.go:899) use this path. D1 rolls back local state while leaving the channel on the rejected version, so following the refusal’s retry instruction leaves its timestamp unchanged and adoption blocked. Specify an explicit retry operation that renews the promotion identity through both interfaces, and test it against the existing no-op behavior.

Verdict: reject.