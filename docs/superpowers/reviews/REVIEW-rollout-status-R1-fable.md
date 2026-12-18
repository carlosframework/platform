# Fable, rollout-status round 1 (fe64d8434): READY AFTER FIXES

- P2-1: `rollout_incomplete` was dropped, so a service with no report read as `untracked`, final, when the console had said its read was partial.
- P2-2: the docs said `final` lasts until someone deploys (an asleep instance's first wake can fail), and listed under `untracked` a box that never reports (that is `unknown`).
- P3: multi-line `rollout status --json`; `not_current` decided before a wrong `--host`; JSON `host` was the public host, which `--host` does not take; the docs paragraph sat under "Staging tests X"; test gaps.
