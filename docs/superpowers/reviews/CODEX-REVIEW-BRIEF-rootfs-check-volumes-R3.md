# Review brief: rootfs-check-volumes, round 3 of 3 (LAST)

Same branch, authorities and "what to check" as docs/superpowers/reviews/CODEX-REVIEW-BRIEF-rootfs-check-volumes.md. Review the fix diff from the R2 tip d57b4bf0 to <this brief's parent>, and the whole branch 1fa2a99b..HEAD for anything it broke.

Earlier rounds: R1 (CODEX-FINDINGS-rootfs-check-volumes-R1.md) and R2 (CODEX-FINDINGS-rootfs-check-volumes-R2.md). R2's P1 (Docker/Podman copy-up of an empty named volume resets the prepared owner) is answered by d203093b: every data and run volume mount goes through rootfsCheck.volumeMount and ends in `:nocopy` (prepare helper, release, web, workers); TestRootfsCheckVolumesNeverCopyUp. Box witness on r10r (rootful podman): shop.tar and a variant image with an empty 0:0 755 /data/instances/check both pass; no leftovers. Docker was not available to run; the Docker side rests on Docker's documented -v nocopy option.

First give one line per R1 and R2 P1/P2: resolved, partly, or not. Then new findings. Then census verdicts for every unit and envelope on the current card (docs/superpowers/notes/census-proposal-rootfs-check-volumes.md: prepareCheckDir unchanged; rootfsCheck.runArgs body change, `:nocopy` only; envelope `.`) and the main.go main re-pin.

This is round 3: a NOT READY must say whether its P1s share one cause, and whether refusing the case up front or cutting the feature would remove them.

Severity, output and rules as in round 1. End with exactly one verdict: READY, READY AFTER FIXES, or NOT READY.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
