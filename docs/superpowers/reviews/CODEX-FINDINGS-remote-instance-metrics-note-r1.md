Round 1 of 3, reviewed at `98caa5f4ded08f0c5082311853275ae2633362e0`.

1. **P1 — The box’s tag does not cover the previous CPU-counter reading.**  
   **Fault family: tenant identity of samples.**

   The tick rule in [remote-instance-metrics.md:98](/home/paulca/amadan.net/carlos/platform-remote-metrics/docs/superpowers/notes/remote-instance-metrics.md:98) checks ownership only around the current cgroup read. However, [metrics_loop.go:94](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/host/metrics_loop.go:94) retrieves the previous counter by unit name alone and uses it to calculate `CPUFrac`. [parse.go:168](/home/paulca/amadan.net/carlos/platform-remote-metrics/internal/metrics/parse.go:168) rejects decreasing counters, but cannot detect a replacement cgroup whose counter already exceeds its predecessor’s.

   **Failure scenario:** tick N records tenant A’s counter as 5 million microseconds. A stops completely; tenant B acquires the hostname and starts in a fresh cgroup. At tick N+1, 60 seconds later, B’s counter is 20 million. Both ownership checks now agree on B and its new entry number, so the proposed rule tags the calculated CPU fraction `(20−5)/60 = 0.25` as B’s. That value incorporates A’s counter. Its timestamp is after B’s creation, so the console accepts it into B’s reading and graph. No surviving predecessor process or race within the current tick is necessary.

   **Fix:** retain the vouched tenant and entry number alongside each previous counter. Require matching proof for both counter observations before tagging a sample containing a CPU delta. Otherwise leave that sample untagged and establish a new baseline; this preserves local readings. Add a two-tick test with different tenants, stable ownership during each tick, and a replacement counter greater than its predecessor’s. Also cover an untagged previous observation.

No additional P2 or P3 findings. No files edited or test suites run.

**NOT READY**