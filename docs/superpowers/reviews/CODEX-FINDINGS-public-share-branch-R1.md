1. **P1 — Task 5: operator stop can revoke the wrong share.**  
   [shares.go:409](/Users/paulcampbell/github.com/carlosframework/platform-share/internal/console/shares.go:409) matches a hostname against mint-time names without checking publication ownership. The mint permits multiple live grants with the same name. If unpublished grant A sorts before serving grant B, stopping that hostname revokes A and reports success while B continues serving. The operator test also stops unpublished grants ([shares_test.go:553](/Users/paulcampbell/github.com/carlosframework/platform-share/internal/console/shares_test.go:553)), masking this failure.  
   **Fix:** resolve the hostname’s published app to its owning share link; test duplicate-name grants with the later grant serving, plus a non-share app with a matching unpublished grant.  
   **Fault family:** operator takedown must terminate the publication actually serving the requested hostname.

2. **P1 — Task 7: new command cases are absent from the CLI golden.**  
   The registrations at [commands.go:180](/Users/paulcampbell/github.com/carlosframework/platform-share/commands.go:180) and [system.go:75](/Users/paulcampbell/github.com/carlosframework/platform-share/system.go:75) generate new cases, but `testdata/clireg-golden.jsonl` contains none for `share` or `system shares`. [clireg_golden_test.go:744](/Users/paulcampbell/github.com/carlosframework/platform-share/clireg_golden_test.go:744) explicitly fails missing generated cases.  
   **Fix:** record and inspect the new cases, preserving unrelated existing expectations, then run `TestCLIGolden`.  
   **Fault family:** command-tree/golden completeness.

3. **P1 — Task 9: required census updates are missing.**  
   The branch changes root-package source and imports the new package at [share_cli.go:25](/Users/paulcampbell/github.com/carlosframework/platform-share/share_cli.go:25), but supplies no census overlay or chain update. The inventory contains no `internal/share` envelope. [plan14_root_reads_test.go:677](/Users/paulcampbell/github.com/carlosframework/platform-share/internal/provision/plan14_root_reads_test.go:677) rejects changed or missing envelope fingerprints, so this commit cannot pass the census.  
   **Fix:** generate the card and claims, propose the complete overlay, obtain independent approval, and record the verdict as required.  
   **Fault family:** root-binary source must match the reviewed census.

4. **P1 — Tasks 2/10: the Config addition exceeds the code-health allowance.**  
   [server.go:744](/Users/paulcampbell/github.com/carlosframework/platform-share/internal/console/server.go:744) raises the file from 4,207 to 4,208 code lines; [.amadan/code-health.tsv:2225](/Users/paulcampbell/github.com/carlosframework/platform-share/.amadan/code-health.tsv:2225) still permits 4,207. The gate rejects this increase.  
   **Fix:** apply the plan’s documented allowance adjustment for the single Config field, with its required `# raised:` explanation, and run `make code-health`.  
   **Fault family:** code-health ratchet accounting.

5. **P2 — Task 6, spec §4.2: ticker checks bypass the shared rate limit.**  
   [share.go:298](/Users/paulcampbell/github.com/carlosframework/platform-share/internal/share/share.go:298) checks elapsed time only when `force` is false; the ticker calls `check(true)` at line 310. When a reconnect event and timer tick are both ready after a minute, processing the reconnect first can issue a status request immediately followed by another from the ticker. [share_test.go:283](/Users/paulcampbell/github.com/carlosframework/platform-share/internal/share/share_test.go:283) explicitly allows that extra check.  
   **Fix:** apply one elapsed-time guard to both triggers and test their simultaneous arrival with a controlled clock.  
   **Fault family:** status requests must remain at most one per minute across all triggers.

No files changed or full suites run. The targeted Go check could not start because the read-only sandbox denied its temporary build directory; gate failures above were established from source and checked-in records.

**NOT READY**