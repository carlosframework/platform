| id | current | new | why |
|---|---|---|---|
| UA-1 | `(platform)` | `(unattributed)` | Distinguishes unknown ownership from platform services. |
| UA-2 | `(accounts are joined against the console's own box's route registry; an instance on another box in a fleet can land under (platform))` | `(unattributed: no instance record or box report identifies its owner, so its usage counts against no account)` | Explains the actual condition briefly. |
| UA-3 | `could not read the route registry — try again` | `could not read the instance records. try again.` | Names the failed read and follows CLI sentence style. |
| UA-4 | None | `instance records: %v. No instance's usage is attributed to an account this sweep.` | States the warning and its effect clearly. |
| UA-5 | Existing paragraph about sleeping instances and the console box's route registry | A sleeping instance has no process or reading, so it does not appear. A note under the table explains this. Each reading belongs to the account and app named by its instance record, wherever the instance runs. An instance with no record or box report showing its owner appears as `(unattributed)`. Its usage counts against no account, including the platform. | Removes obsolete behavior and uses shorter, clearer sentences. |

Flagged rows:

None.

changed: 5, flagged: 0, left alone: 0