# Luna copy brief: a restore refused over a replica that mixes two page sizes (#1786, #1787)

You are the copy-review gate itself for this set. Paul delegated copy review of platform operator
copy to you; your verdict IS the review. Do NOT run the copy-review skill, do NOT start any server,
and do not edit any file. Write your answer as your final message only.

House rules: plain words, short sentences, no em dashes, say what happened and what to do. The
reader is a platform operator reading a failed wake or a failed `carlos db pull` in a log or
terminal. The text is followed by ": " and the low-level error ("input files have mismatched page
sizes: 4096 != 8192").

Background: an instance's SQLite database file was replaced, while nothing replicated, by a database
with a different page size. The replica now holds files of both page sizes, and a restore that reaches
the point of the swap refuses. Nothing was restored or overwritten, and no wrong data is returned.
Points before the swap still restore (`carlos db pull --at <time>`). There is no tool to repair the
replica yet; the operator should not delete replica files and should report it on discussion #1787.

## The string

Draft:

    the replica mixes two page sizes, because the database file was replaced by one with another page size while nothing replicated. Nothing was restored or overwritten. Do not delete replica files. Points before the swap still restore with carlos db pull --at; report this on discussion #1787

## Answer format

A table: key | final text | why (only if changed). Then `FLAGS: none` or the flags.
