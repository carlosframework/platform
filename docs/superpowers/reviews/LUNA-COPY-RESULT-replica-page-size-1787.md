| key | final text | why |
|---|---|---|
| replica-page-size | The replica contains files with two page sizes. The database file changed while no changes were replicated, so the restore was refused. Nothing was restored or overwritten, and no wrong data was returned. Do not delete replica files. Points before the swap still restore with `carlos db pull --at <time>`. Report this in discussion #1787. | Clarifies the cause, outcome, command argument, and reporting action in plain words. |

FLAGS: none
Applied verbatim. The low-level error follows as " Details: <error>".
