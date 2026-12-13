**Verdict: READY** (no P1, no P2; four P3s for the follow-up list).

## What I verified

- **MAC input, truncation, encoding (check 1).** `sigMAC` at `internal/imageurl/sign.go:124-128` writes the formula's bytes exactly, takes `[:16]`, and `Sign` encodes with `RawURLEncoding`. I recomputed all 8 vectors with my own Python (`hmac`/`base64`): all match. The vectors cover every case the brief lists: `v=3&path=a%2Fb`, empty query, `/media/gallery/`, `h=120` alone, and `w=800,q=90,f=png`. The commit body records the command and the script's lines.
- **Verify (check 2).** It uses `hmac.Equal` on the 16-byte tags (`sign.go:156`). The kid compare is not constant-time, but the kid is public. It refuses:
  - an unknown kid;
  - a malformed `s`: padding, wrong length, whitespace, non-canonical trailing bits, uppercase kid;
  - a newline in any of the three fields;
  - a secret that is not 32 bytes.
  
  A nil or empty key list and a zero-value `Key` cannot verify, because `""` never equals a kid that passed `ValidKid`. Duplicate kids are each tried under their own secret, so there is no cross-key acceptance.
- **Field boundaries (check 3).** The prefix is fixed and there are exactly three separators. `Verify` refuses `\n` in options, source and raw query (`sign.go:145`), so the encoding is injective over what it accepts.
- **Keys (check 4).** `NewKey` draws 5 and 32 bytes from `crypto/rand` and the alphabet is correct. `ParseKeyValue` accepts only the one spelling. No input can panic: every index is length-guarded.
- **`parseSig` in `options.go` (check 5).** The new `sigShape` is the same predicate as the old one (kid length and alphabet, 22 characters, strict decode to 16 bytes). Nothing is loosened.
- **Tests (check 6).** `go test ./internal/imageurl/ -count=1` passes and `go vet` is clean. I did not re-run the implementer's mutation checks (no edits allowed), but by reading, the newline guard, secret-length guard and kid check are each pinned by a test that would fail without them.

## P3 findings

1. **The secret still prints through some paths.**
   - Evidence: `sign.go:53-54` covers only `String` and `GoString`. `fmt` calls `String` only for `%v %s %x %X %q`, so `%d` of a `Key` prints the `Secret` bytes. `json.Marshal(key)`, and so `slog`'s JSON handler, emits `Secret` as base64.
   - Scenario: a later task logs a struct holding a `Key` with a JSON logger.
   - Fix: add `LogValue() slog.Value` and `MarshalJSON` returning the kid only, or make the field unexported. I did not run this; it rests on `fmt`'s and `encoding/json`'s documented behaviour.
   - Family: secret confidentiality at the log boundary.

2. **The alphabet loop in `decodeCanonical` is redundant and unpinned.**
   - Evidence: `sign.go:96-100`. Any string of the exact length holding `\r` or `\n` already fails, because the decoder strips them and the result is short or not strict. Deleting the loop changes no behaviour and fails no test.
   - The table's "inner newline" cases (`sign_test.go:359-360`) are 44 and 42 characters, so the length check refuses them before the loop.
   - Fix: keep the loop as defence, but correct the comment, and make the test inputs 43 characters (replace a character with `\n`) so they reach it.
   - Family: canonical-encoding guard.

3. **The non-canonical-mac check can silently skip.**
   - Evidence: `sign_test.go:194-201` runs only under `if alt >= 0`.
   - Scenario: a `Sign` that emitted a non-canonical last character would skip the assertion instead of failing.
   - Fix: `t.Fatalf` when `alt < 0`.
   - Family: test that can pass vacuously.

4. **`Sign` accepts anything.**
   - Evidence: `sign.go:136-138`. A zero `Key`, a short secret or a field with `\n` yields a signature that `Verify` refuses. This is documented and fails closed.
   - Fix: Task 14's CLI should take its key only from `ParseKeyValue` and refuse newline fields before printing a URL. Worth a line in that task's brief.
   - Family: signer/verifier symmetry.

## Process note

The session was in plan mode, which asks for a plan file. I wrote none, since your brief says not to edit files. Nothing was edited or left running.
