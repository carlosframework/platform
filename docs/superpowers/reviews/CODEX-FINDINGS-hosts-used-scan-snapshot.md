No P1 findings.

- **P2 — Brief §3, cleanup: a completed snapshot can lose its cleanup owner.** The remote command disables its removal trap before returning the first page ([scripts/hosts-used-scan-aws.sh:225](scripts/hosts-used-scan-aws.sh#L225)). The caller records `pending` only after receiving and validating the filename ([line 314](scripts/hosts-used-scan-aws.sh#L314)); an initial SSM failure returns before that ([line 304](scripts/hosts-used-scan-aws.sh#L304)).

  **Failure scenario:** the snapshot completes, but polling fails, times out, or the operator interrupts before its header is processed. Neither side removes the file. A truncated or invalid first header also loses the filename. These paths leave roughly 500 KB of root-only tmpfs data per attempt; they do not compromise listing integrity, but repeated attempts accumulate files. Explicit cleanup failures also leave files, although those produce a warning.

  **Fix:** give each snapshot bounded remote expiry that removes only its exact path independently of successful response delivery, while retaining immediate cleanup. Add coverage for lost initial responses and interruption before filename registration.

  **Fault family:** every remote scratch file retains a cleanup owner throughout creation, transfer and termination.

The remaining scoped checks look sound: pages retain header, length, checksum and line-count validation; the filename and scratch-directory constraints prevent shell injection; both `find` calls place `-ignore_readdir_race` correctly and check failure status. The new growing-directory test distinguishes snapshot paging from the old implementation, and the previous failure expectations remain except for the deliberately removed changing-directory refusal.

The prescribed test command could not start: Go’s work-directory creation was denied by the read-only sandbox. Runtime verification, including the reported old-script failure, therefore remains unconfirmed. No files were changed.

**READY AFTER FIXES**