| key | new | why |
| --- | --- | --- |
| DEMO-EXPIRED-CLEANUP | cleanup failed. its place stays reserved until cleanup succeeds | Operator log style: lower case and no final full stop. |
| DEMO-EXPIRED-WAITING | cleanup is waiting for its box. if the box is offline, cleanup resumes when it reconnects. its place stays reserved | Operator log style: lower case and no final full stop. |
| DEMO-EXPIRED-PURGED | The expired demo has been permanently removed. | unchanged |
| DEMO-EXPIRED-AGENT | agent: DEMO-EXPIRED: cleanup failed demo=%s host=%s box=%s retry=%s: %v | unchanged |
| DEMO-EXPIRED-DANGLING | instance-control: demo purge: skipping dangling live link %s | unchanged |
| DEMO-EXPIRED-CLEANUP-LOG | console: DEMO-EXPIRED: %s demo=%s host=%s box=%s: %v | unchanged |
| DEMO-EXPIRED-WAITING-LOG | console: DEMO-EXPIRED: %s demo=%s host=%s box=%s | unchanged |
| DEMO-EXPIRED | This demo has expired and will be removed permanently. | unchanged. Reuses the approved retirement-audit text. |

**Flags**

- None.
