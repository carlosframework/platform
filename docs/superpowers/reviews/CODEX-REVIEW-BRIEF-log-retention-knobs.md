Review commit fddc42f1 on branch log-retention-knobs in the carlos/platform repo (your working directory). `git show fddc42f1` is the whole change. Read-only review: do not edit files. Leave GOCACHE unset if you run go; run only targeted tests (go test ./internal/host/ -run 'TestLogRetention|TestPrune|TestLogship|TestErrship' -count=1).

Context: boxes ship app logs (and errors) as gzipped chunks into the bucket at apps/<sqid>/<app>/{logs,errors}/<box>/<hour>/<seq>-<size>... Each box prunes only its own subtree hourly. Retention was hard-coded 7 days / 50 MiB per app per box. This commit:
1. Adds host.env settings CARLOS_LOG_RETENTION_DAYS and CARLOS_LOG_RETENTION_MB (or off), defaults unchanged, refused values logged and defaulted (internal/host/logretention.go).
2. Replaces chunkPrune (which LISTed every hour dir every pass) with pruneLedger: walks once per process and once per 24 h, adds the flush's own writes via ledger.wrote, LISTs only hours it deletes.

Look for correctness bugs, specifically:
- Can the ledger under-count so the byte cap is exceeded beyond a day's drift, or over-count so it deletes hours it should keep? Consider: chunks whose hour (HourOf(recs[0].TS)) is an old hour after a bucket outage; a Put that fails but lands; process restarts; the hour dir key derivation in wrote (key[:LastIndexByte('/')+1]) vs what ListDirs returns for S3Store, DirStore, a PrefixStore and the edge store-door store a fleet box uses; ListDirs pagination/ordering.
- Behaviour equivalence with the old chunkPrune at default settings (age floor, byte-cap ordering, current hour, other boxes' subtrees untouched).
- Any path where a refused setting or a bad value could stop the agent or silently change behaviour.
- Whether the tests would catch a broken implementation.
- Request cost: is the steady state really one ListDirs per app per hour plus one List per deleted hour?

Output: a numbered list of findings, each with severity (P1 bug / P2 risk / P3 nit), file:line, a concrete failure scenario, and a suggested fix. Say plainly if you find nothing material. Keep it under 600 words.
