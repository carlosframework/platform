# Luna copy review

| key | new | why |
| --- | --- | --- |
| MSF-C3 | `--mail submit` declares that the build can send mail through Carlos's submission socket. It has the same meaning as [carlos ship](/docs/cli#carlos-ship). Once email submission is on for the app, deploy every build with it. A build without it is shipped but not promoted. | Separates the declaration from the cross-reference, so the sentence does not make `carlos ship` sound like the transport. Keeps the existing behavior and refusal clear. |
| MSF-C4 | `--mail submit` declares that the build can send mail through Carlos's submission socket. It has the same meaning as [carlos deploy](/docs/cli#carlos-deploy). | Reuses the defined “submission socket” wording and removes the undefined term “mail transport.” |

## Flags

none
