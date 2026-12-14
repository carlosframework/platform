# Fable R1, Task 7: READY (no P1, no P2)

Recorded from the reviewer's final message. P3s, and what was done:

1. `TestDeletedKeyStopsWithinTheFreshnessBound` pins only `For`'s hour, not that keys are taken behind it. Comment says so; the request-level test is written into Task 10.
2. `TestEdgesFileUnchangedBySizes` compared one host entry. Now compares the whole file.
3. No once-only assertion for an opener error. Added.
4. The mismatch log line printed the opened value's kid. Removed.
5. `keys` shares the cache's secret slices. Documented read only.
6. An undecodable column is refused silently. On the follow-up list.
7. Shape notes (nil opener, call `keys` only when signed, `retain` after a failed routes read). Documented, and written into Tasks 10 and 13.
