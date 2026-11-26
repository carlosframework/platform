# Census re-check and P2-fix check: cert-import-1429 (within round 3's budget)

Repo carlos/platform, branch `cert-import-1429`, commit named in your prompt. This is NOT a fourth review round. Paul chose option 1 after round 3 (8a3d302, 2026-11-26): the import door refuses names covered by a CARLOS wildcard, plus a guard so a later wildcard steps aside for an exact name with an import, covered by a deterministic test; merge after CI and this census re-check. AGENTS.md rule 1: P2 fixes are checked by the census and by review of newly changed security behaviour, inside the same budget.

Read your round-3 findings (ASTRA-FINDINGS-R3.md in this directory) and the delta `git diff 8c5bdfd48d1916c5588a7edf2beabfc55e26c4c5 HEAD -- . ':!docs/superpowers/reviews'`.

1. **Census (the main job):** give a verdict for every unit and re-pinned envelope on docs/superpowers/notes/census-proposal-cert-import-1429.md per AGENTS.md "The census: the reviewer decides", including the units you REJECTED in round 3 (edgesFileWriteClaims, UsableImportedCert, reconcileLocalImport, importBoundTo, envelopes internal/domains, internal/edge, internal/host) and the new ones (ReadImportedCert, openImportEntry, openImportEntryPortable), and on the record-write re-pins in internal/provision/cert_import_1429_census_test.go. Then one overall census verdict: APPROVED / REJECTED.
2. **Fix check:** one line each for your round-3 P1 and P2-2..P2-5: resolved / partly / not, with file:line. Report a NEW issue only if a fix introduced it and it is unsafe (P1) or wrong (P2) in newly changed security behaviour (the wildcard guard and door refusal, WriteImport's confirm/withdraw, the single no-follow read, reconcileLocalImport's remove-and-rewrite, the reconcile cursor). No P3s.

Output: the census tables, the fix-check lines, any new P1/P2 with evidence, and one line: FIXES CONFIRMED or FIXES NOT CONFIRMED. Do not edit files; do not spawn subagents; targeted go tests only.
