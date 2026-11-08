| ID | surface/state | approved text | note |
|---|---|---|---|
| KEEP-01 | Done page, heading | Keep going | Keep the heading. |
| KEEP-02 | Done page, path (i) heading | Still in the chat where you built it? |  |
| KEEP-03 | Done page, path (i) instruction | Tell your agent: “I kept {app}. It now lives at {address} in my account {account}.” | Paste or say the sentence to the agent. |
| KEEP-04 | Done page, path (ii) heading | Starting fresh, in a new chat or with another agent? |  |
| KEEP-05 | Done page, path (ii) explanation | Give your agent this prompt so it can help you sign in, fetch the source, and deploy changes to this app. |  |
| KEEP-06 | Done page, copyable agent prompt | Continue app {app} in account {account} (ID {sqid}) on console {console}. Follow https://carlosframework.com/start#after-you-keep-it to help me sign in, fetch its claimed source, then build and deploy my changes to that existing app. | The prompt is also visible to the person. |
| KEEP-07 | Done page, prompt button | Copy | Reuse shipped “Copy.” |
| KEEP-08 | CLI disclosure summary | Prefer the command line? | Reuse current wording. |
| KEEP-09 | CLI step 1 label | Sign in |  |
| KEEP-10 | CLI step 1 instruction | Sign in to the console with the CLI. |  |
| KEEP-11 | CLI step 2 label | Fetch the source |  |
| KEEP-12 | CLI step 2 instruction | Download the saved source and unpack it into a new folder. |  |
| KEEP-13 | CLI step 3 label | Deploy changes |  |
| KEEP-14 | CLI step 3 instruction | Inspect and edit the source, then build and deploy changes to this app. |  |
| KEEP-15 | Done page, source note | Source was saved when you kept this app. Later deployments do not update it. | The snapshot is the source from when the app was kept. |
| KEEP-16 | Console app page, button | Download source |  |
| KEEP-17 | Console app page, description | Download the source saved when you kept this app. Later deployments do not update it. |  |
| KEEP-18 | CLI, saved-file confirmation | Saved claimed-at source to {path} ({timestamp}) |  |
| KEEP-19 | CLI, sign-in refusal | Sign in with `carlos auth login --console {origin}`. |  |
| KEEP-20 | CLI, missing source refusal | No saved source for this app. | Show only after account and app authorization. |
| KEEP-21 | CLI, temporary refusal | Source download is temporarily unavailable. Try again. |  |
| KEEP-22 | CLI, integrity or size refusal | Source failed integrity or size checks. Nothing was saved. |  |
| KEEP-23 | CLI, existing output refusal | Output already exists. Choose another `--output` path. |  |
| KEEP-24 | CLI, rate-limit refusal | Too many source downloads. Try again in a minute. |  |
| KEEP-25 | CLI, account move refusal | This app has saved source. Moving it between accounts is not supported yet. |  |

Choices:

- Keep “Keep going” as the heading.
- Use the exact short sentence in KEEP-03 for the in-chat handoff.
- Use a plain URL in the prompt so it is easy to copy and follow.