# Luna copy review

| key | new | why |
| --- | --- | --- |
| MSF-C6 | `Promotion into a canary is allowed from any rung, unless email submission is on and the build lacks --mail submit. A canary costs no rung: a build that has been on one still enters the pipeline as a fresh build, so canarying and then promoting to edge is the ordinary path, not a bypass.` | States the canary rule and its email-submission exception without contradicting the promotion gate. Keeps the existing no-rung-cost explanation and the `--mail submit` flag unchanged. |
| MSF-C7 | `Promotion into a canary is allowed from any rung, unless email submission is on and the build lacks \`--mail submit\`. A canary does not cost you a rung: canary channels sit outside every pipeline, so a build that has been on one still enters the pipeline as a fresh build. You can canary a build, then promote it to your entry channel, without changing the ladder.` | States the canary rule and its email-submission exception in the same sentence. Keeps the existing no-rung-cost fact, while making the final instruction a complete sentence. |

## Flags

none
