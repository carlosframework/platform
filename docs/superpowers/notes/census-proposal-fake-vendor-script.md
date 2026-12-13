# Census approval: fake-vendor-script

Ruling `census-ruling-fake-vendor-script`. The independent reviewer approves or rejects every change below, 1 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/inference/fakevendor/fakevendor.go` `Handler.ServeHTTP` | body | unchanged (1) | One call added: wait(r, s.FirstByteDelay) before the status line, which returns when the timer fires or the client goes away. The read is unchanged: io.ReadAll of the request body under http.MaxBytesReader (16 MiB), on the loopback listener. |

Envelopes re-pinned: `.`, `internal/inference/fakevendor`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/inference/fakevendor/fakevendor.go` `Handler.ServeHTTP`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-inference-console;basis=New, dev-only (carlos inference fake-vendor; Paul 2026-12-08). The file:ReadAll site is io.ReadAll over http.MaxBytesReader(r.Body, 16 MiB): the HTTP request body of a client on the loopback listener the command binds (Listen refuses any non-loopback IP before binding). It reads no file, store or path; the answer is a fixed script (DefaultChunks, DefaultUsage). vendortest wraps the same handler for tests. A body over the bound answers 413 (Astra r1 P2-3); the read itself is unchanged.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/inference/fakevendor/script.go:readFile`: reads +file:Open, +file:ReadAll; written legacy, accepted-legacy, frozen

Seal: `5cbb09239253bd263b293f1ff7fdf7a5c21447f12a01428d75e00d2ad0b4b20b` → `76d63cfd00777f8c0f083357db8e3c4fd66021d1c4da6d33be717f3932b843e3`.

Overlay: `internal/provision/testdata/plan14-root-reads-fake-vendor-script.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
