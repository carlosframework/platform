# Log chunks keep to their hour, and are written once

Discussion #1830, slice B1 (Paul's ruling, 2026-12-09: "#1830 B1"). The
first half of the box log-error summaries design
(`2026-12-09-box-log-error-summaries-design.md`, on branch
`feat/box-log-error-summaries`), landed on its own because readers can
use it before any summary exists. It changes only the log shipper
(`internal/host/logship.go`); the chunk format, keys and families are
unchanged.

## 1. I1: a chunk's records lie within its directory's hour

A log chunk is keyed by its first record: its sequence number, and the
UTC hour of its time, which names its directory
(`apps/<sqid>/<app>/logs/<box>/<hour>/`). Until now the shipper cut a
batch only at `WriteChunkBytes` and `WriteChunkLines`, so a chunk could
carry lines past the hour its directory names: a flush that straddled
the turn, or, after a bucket outage, records held for many minutes or
hours, filed under the hour of the first of them. A reader of a window
could therefore not tell from the directories which chunks might hold
its lines, and could not say "everything from here on was read".

Now `logshipFlush` cuts each app's batch at every change of the UTC
hour of its records' times (`logshipHourRuns`), and then at the byte and
line bounds as before. Every record of a chunk lies in its directory's
hour. The cut is made afresh from the held batch on every flush, so it
holds for records held across failed flushes too. A clock stepped back
across a turn makes a run of its own: a second chunk in the earlier
hour, under its own seq.

## 2. A chunk is stored once

A chunk's key holds its first seq and its body's size, and its PUT is
create-only. When a PUT fails without saying whether it landed (a
timeout, a lost acknowledgement), the records used to stay pending and
be encoded again at the next flush, together with lines gathered since.
The new body has another size, so another key: if the first PUT had
landed, the same lines were stored twice, and every reader counted them
twice.

The freeze rule:

- A chunk is **frozen** after any write that is not a confirmed delivery:
  a PUT that failed without saying, a create conflict whose read-back
  failed, or a create conflict with other content. Its key and body are
  kept and its records stay at the head of the app's pending records.
- Every flush settles the frozen chunk, exactly as it was, before
  encoding anything newer of that app. Nothing newer ships while it is
  unsettled.
- `shipChunk` says what it established: **created** (this PUT made the
  object), **found** (the key holds this very body: an earlier write
  landed), **collided** (the key holds other content), or **unknown** (the
  PUT failed without saying, or the read-back failed). The read-back
  reads at most one byte more than the body (streamed where the store
  can), so an object larger than a chunk this shipper wrote is other
  content and is never read whole into memory.
- Created or found: the records are delivered. A found chunk may already
  have been counted by an hourly prune that walked the bucket after the
  lost acknowledgement, so the prune ledger forgets the app instead of
  adding its size again; the next prune sizes what is stored.
- Unknown: it stays frozen.
- Collided: every record of the frozen chunk is shipped again, in a
  re-keyed form: the same JSONL in a gzip stream whose header comment
  is as many bytes as the attempt number. Readers only gunzip, so it
  reads the same, but its size, and so its key, strictly grows with each
  attempt: no attempt reuses an earlier one's key. The attempt number is
  kept with the frozen chunk, a re-keyed form whose write is ambiguous is
  frozen exactly as it was, and a few attempts are made per flush.
  Without this, a record the hour cut isolates (the last of a closed
  hour) would encode to the same body and the same taken key on every
  flush and stall the app for good.
- **Delivery on a confirmed collision is at least once.** Nothing is
  inferred from the other content: no line is dropped because the other
  object seems to hold it. Only this box's shipper writes this box's
  chunk keys, so other content there means another box of the same
  account wrote into this box's folder (the store door lets a
  same-account box write there). If that content holds our lines, they
  read twice; that is the only way a line is read twice.

**Pending cap.** An app holds at most its frozen chunk's records plus
`logshipMaxPending` (4,096) more. The frozen records are never trimmed;
past the cap, the oldest of the others go, so what survives a long
outage is the freshest tail.

## 3. What readers may assume

For chunks written by a box running this release or later:

- every record lies in the hour its directory names;
- no record is in two chunks, unless another box of the account wrote
  into this box's folder (§2: delivery on a confirmed collision is at
  least once).

Chunks written before this release keep the old shape until retention
removes them (seven days by default): their lines can lie past their
directory's hour, and a lost acknowledgement can have stored some twice.
A reader that wants a complete window still has to allow for them; the
summaries design (§5 there) states how, and that its one-hour allowance
is a temporary limitation.

## 4. Not in this slice

The errors/ shipper (`errship.go`) uses the same `shipChunk`, so it gets
the clearer read-back error and log line, but its flush is a separate
loop and keeps its old behaviour: it does not cut at hour turns and does
not freeze. Its records are coalesced per flush by its own sink, and its
readers already widen their listing by an hour (`apperr.ReadWindow`).
Bringing it under the same rules is a follow-up if a reader needs them.

## Read-back and re-key bounds (census re-check after H1)

- A conflict's read-back reads at most one byte more than our body. A
  chunk key names its body's size, so no shipper's object at our key is
  shorter than our body: a read that ends short is inconclusive and the
  chunk stays frozen, so a stream that broke partway never causes a
  second copy. Stated limit: an object at our key that really is
  shorter (only a forged one) holds that app's records, logged, until an
  operator clears it.
- Re-key attempts stop at 500: the attempt's bytes go in a gzip header
  comment, which Go's reader must find the end of inside 512 bytes. Past
  500 the records are held and logged until an operator clears the keys;
  only forged objects can take 500 keys in a row.
