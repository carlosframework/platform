# Edge image resize rollout R0 — census verdict

Astra (codex/gpt-6.3-astra), 2026-12-20, branch `image-helper-r0` at
`79452a9af317568dbbe9805ace560ce47fa38385`. Census only, read-only.

| Scope | Verdict | Evidence |
|---|---|---|
| `internal/imagehelper` | APPROVE | `pin.go:12–14,42–47,70–78` changes only the three constants. Platform validation and digest-derived object keys remain unchanged. The independently calculated envelope fingerprint matches the overlay at `plan14-root-reads-image-helper-r0.tsv:3`. |

No units require a separate verdict. The census seal is unchanged.

Root can now install the helper on an armed, non-group box. This is precisely the published-pin behaviour already approved in `plan14-root-reads-edge-image-resize-2.tsv:54`. Directory ownership, locking, digest verification and stale-input checks remain intact (`imageensure.go:136–154,215–279`, `fetch.go:24–43`). The helper runs under `DynamicUser=yes` (`carlos-image@.service:31–35`).

No concerns. No new tenant-, app- or agent-controlled input reaches root, and no existing safeguard is weakened.

CENSUS APPROVED
