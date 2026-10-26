- **P1 — Task 2 / check 4: kind immutability uses different decoding rules from record readers.**  
  **Fault family:** an exempt record must never become a live data-kind record in place.

  [`kindOfFields`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-a-review/internal/provision/hostsused.go:213) reads only lowercase `"kind"`. [`DecodeRecord`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-a-review/internal/provision/maintenance.go:73) uses Go’s case-insensitive field matching, where later matching fields overwrite earlier ones.

  **Failure scenario:** a stored record containing `"kind":"instance","Kind":"static"` is read as **static**. Lifetime migration calls [`MarkMigrating`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-a-review/internal/provision/lifetime_migration.go:87), which marshals the fields in sorted order: `"Kind":"static"` now precedes `"kind":"instance"`. The resulting record reads as **instance**. The new guard sees lowercase `"kind":"instance"` on both sides and permits the change through [`migrationMarkLocked`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/nearest-region-a-review/internal/console/lifetimes_migrate.go:273). An exempt record therefore becomes a data-kind record without passing through creation and marking.

  The same mismatch also rejects legitimate same-kind updates when an existing record uses only `"Kind":"static"` and a typed updater writes canonical `"kind":"static"`.

  **Fix:** decode the effective kind from the original JSON using the same rules as `DecodeRecord`. Check the final bytes after sequence re-encoding, which can also reorder aliases. Add regression coverage for mixed spellings, migration, sequence advancement, and same-kind typed updates.

No separate P2 or P3 findings.

Targeted tests could not start because the read-only sandbox refused Go’s temporary build directory. This finding is source-verified. `GOCACHE` remained unset; no files were edited.

**NOT READY**