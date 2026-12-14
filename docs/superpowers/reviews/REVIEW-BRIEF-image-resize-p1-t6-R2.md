# Review brief: edge image resize plan 1, Task 6, round 2 of 3

Repo carlos/platform, branch `edge-image-resize-1`, tip 0753a8473.
Under review: the round 1 fixes, `git diff 03ce5c10d..811ee9289`, and one resolution in the merge after it: `deploy.go` and `deploy_version.go` (image sizes join a content-named deploy's version).

Round history: round 1, Astra NOT READY (five P1s, `REVIEW-FINDINGS-image-resize-p1-t6-astra-R1.md`), Fable READY AFTER FIXES (no P1, `...-fable-R1.md`). Authorities, severity, output format and the "Fixed: do not re-argue" list are those of `REVIEW-BRIEF-image-resize-p1-t6-R1.md`.

Read only: do not build, test or edit anything.

## How each round 1 finding was answered

1, 2 and 4 (claim creates, the claim first route, the private-storage tests): a host-claim console now refuses the three key doors (409, `msgImageKeysClaimUnsupported`, in the `claimUnsupported` list) and skips the ship's convergence. The unpermitted hook and the two blocked tests are gone. Whether v1 may leave host claims out, and the sentence's wording, are with Paul: do not raise either. Do check that no key state can be created on such a console.
3: the unset is skipped when the bundle does not hold the var.
5: `withAppAdmission` and `appSettingMutationAs`.
6: `imageKeyState.valid`, on read and before write; delete removes an invalid state at its etag.
7, 9, 11: the tests were rewritten. 8: the witness requires an apply after every create, on a hook from the apply itself, and has a negative test.
10: ships with no asset folders converge. Clearing records after a partial delete was declined, with the reason in `FOLLOWUPS-image-resize-p1.md`.
12: the comment names the ensure door as the retry.
Also, from CI: the sealer comes from `sealKeyFor` alone; a fresh create with no key state stops after one read (`publishedImageKeysLocked`), while a record an earlier attempt landed takes the full apply (`convergeLandedImageKeysLocked`).

## What to check

1. Each P1 is closed in the code, not only in its test.
2. The fixes are safe themselves: the `fresh` shortcut, applying before the allocation commit, deleting an invalid state, `deploymentSealer`'s fingerprint test, ensure's refusal after a placement on a fleet.
3. The rewritten tests would fail with the code they cover removed.

End with exactly one verdict: READY, READY AFTER FIXES or NOT READY.
