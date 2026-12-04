# Luna copy result, delta 1: passkey approval for interactive sessions

Approved by delegation (Luna). Model gpt-5.6-luna via codex, reasoning high, read-only, run 2026-12-03 against docs/superpowers/specs/LUNA-COPY-BRIEF-INTERACTIVE-PASSKEY-DELTA1.md. Applied verbatim to the nine keys only. Luna flagged nothing. Unedited below.

| key | new | why |
|---|---|---|
| `appsSetApprovalApprovedFirst` | the change to %s's interactive settings was approved before the cancel reached the console. it has been applied | Already clear and compliant |
| `appsSetApprovalCancelUnknown` | could not confirm whether the change to %s's interactive settings was cancelled. carlos apps interactive %s shows the settings now in force | Makes the current state clearer |
| `auditPolicyExpired` | nobody approved the request for %s on %s in time | Already clear and compliant |
| `auditSessionCancelGoneApproved` | the terminal went away after approval | Removes the unclear pronoun |
| `copyIxRevokedTrashed` | %s was trashed while the session waited for approval. no terminal was opened | Makes the result specific; removes the final full stop |
| `copyIxRevokedRenamed` | %s was renamed while the session waited for approval. no terminal was opened | Makes the result specific; removes the final full stop |
| `copyIxRevokedMoved` | %s was moved to another account while the session waited for approval. no terminal was opened | Makes the result specific; removes the final full stop |
| `copyIxRevokedRemoved` | %s was removed while the session waited for approval. no terminal was opened | Makes the result specific; removes the final full stop |
| `copyIxRevokedRestart` | the console restarted while the session waited for approval. no terminal was opened. run the command again | Makes the result specific; removes the final full stop |

### Flags

None. No files were edited.