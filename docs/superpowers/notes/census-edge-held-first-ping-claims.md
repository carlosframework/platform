# CLAIMS for the root-read census, branch edge-held-first-ping-432 (first held-stream heartbeat at one tick, #432).
# Format (AGENTS.md "The census"): <file>:<unit><TAB><what changed>. Lines starting with # are ignored.
# Envelopes re-pinned without a unit row: internal/edge (heldstream.go heldTask.run, the tick case; test file). The agent's edge: heartbeat timing only; no read added. Due-ness of the ": ping" is judged against time.Now() and the next tick is armed from the write just made; inputs are the in-memory lastWrite and the config.
