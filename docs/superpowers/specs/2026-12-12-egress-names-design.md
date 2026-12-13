# Egress allows by DNS name (#1732)

Status: building on `egress-dns-1732`. Asked for by Tito (#1732, ask 2):
the Classic, Pro and Billing apps reach ElastiCache Redis through an
egress allow of node addresses and subnets, and a failover or node
replacement gives the nodes new addresses. On 2026-12-06 that cut the
apps off Redis for 8 to 20 minutes.

## What a user gets

`carlos apps set <app> --egress-allow 10.0.40.96,tito-production-red.abc123.euw1.cache.amazonaws.com`

A name is an entry beside addresses and ranges. Each box looks it up,
allows the private addresses it resolves to, and follows them as they
change. Running copies pick a change up within seconds, with no restart.

## Ask 1 (changes reach running copies)

Already true on main for the root path: a change to a row's `egress_allow`
moves the registry's snapshot fingerprint, the agent's egress nudge sends
`POST /egress?host=` within 2 s, and root's Assert rewrites every slice of
the copy (workers included) and nudges each running unit. The 2026-12-06
delay was the agent's policy cache on fleet boxes (a 30 to 33 minute
backstop at v0.49.0), fixed by #1717 (v0.52.0, 5 minutes) and #1357
(v0.56.0, `app_policy_rev` on the serial: seconds). Names do not go
through the policy cache at all after the first converge.

## Design

1. **Entry.** A name is lowercase LDH, at least two labels, at most 253
   characters, last label not all digits, no wildcard, no port (egress is
   systemd `IPAddressAllow`, a cgroup BPF filter: addresses, never ports).
   It counts toward the 8-entry limit (`egressaddr.NormalizeEntries`).
2. **Policy wire.** A new additive field `egress_names` (sorted, stored
   form). An older box decodes it away and keeps its address entries; a
   name inside `egress_allow` would fail an older Validate and close the
   whole policy (sizes included). The console refuses a grant that adds a
   name while any fresh box runs below `release.EgressNamesFloor`
   (v0.59.0), as #1357 did for ranges, so a name is never silently ignored.
   Only a system operator may add a name (section 5, ruling A3).
   The audit detail lists names with the addresses.
3. **Row column.** The policy converge writes each name into the row's
   existing `egress_allow` column as a token `<name>=`, after the address
   entries. No schema change. `egressaddr.MergeNameAddrs` keeps the
   addresses a row's token already holds, so the converge never undoes a
   resolution; a name the policy drops loses its token.
4. **Resolution is the agent's, never root's.** The names loop
   (`internal/host/egress_names.go`) lists the registry when its snapshot
   moves, a name is due, or every 30 s. It resolves each name rows use with
   a stub client (`internal/egressname`: `x/net/dns/dnsmessage` to the
   resolv.conf nameservers, A and AAAA, CNAME chain followed, TTL = the
   smallest on the chain), and rewrites a row's tokens with
   `registry.SetEgressAllowIf` (compare-and-swap on the column, so a
   converge landing in between wins and the loop retries).
   - Re-asked at the TTL, clamped to 15 s .. 5 min.
   - Any failure (timeout, SERVFAIL, NXDOMAIN, no addresses, or an answer
     whose every address is refused) keeps the last good addresses and
     retries after 15 s, doubling to 5 min.
   - An incomplete answer (one of A and AAAA failed) never removes a held
     address (ruling B, stopping rule 2 on review round 2). It keeps every
     address the name holds, adds the answer's new ones only while there
     is room under the 8 per name, lingers nothing out, and counts as a
     failure: reported with the failed query's error and retried on the
     failure backoff. The rule is kept in one place,
     `egressname.Cache.applyIncompleteLocked`. Every failure that reaches
     the address list (an incomplete answer, an answer whose every address
     is refused) keeps what the name holds through one helper,
     `keptHeld`, less only addresses now refused, and never rebuilds the
     list from what lingers, so the 8 per name always holds (review
     round 3).
   - An address that drops out of an answer stays for 5 minutes from the
     first good answer that left it out (rotating answers, in-flight
     connections). Additions are immediate. An address the rules or the
     fleet check refuse now is dropped at the next good answer.
   - Only addresses inside the instance fence that `egressaddr.Allowed`
     accepts are kept; a public answer is left out (already reachable);
     an address a box of this fleet publishes (control/edges/ addrs, the
     console grant check's inventory) is left out. At most 8 per name.
   - The fleet's addresses are read at most every 2 minutes. A read that
     fails, or names a file it cannot read or a box that publishes no
     addresses, cannot vouch for every box: the last whole read stands in,
     and with none the loop resolves nothing (tokens stay). A store that
     refuses the read (a fleet box: its door lists only app policies)
     cannot check at all, the same position as the console's
     `not_checked` boxes. For that case the console also resolves each
     name a grant adds and checks its answer against every published box
     address, refusing the grant as it would that address (a name that
     does not resolve from the console is granted; its boxes check it
     where they can). Root still refuses the box's own addresses
     everywhere.
   - The rows' token addresses seed the cache before a name's first
     lookup, so an agent restart keeps them, and lets them linger, and a
     name not resolved since the restart keeps its token. A name is seeded
     from the union of every row's addresses for it, whatever the rows'
     order (ruling B), within the 8 per name.
   - The converge's own write keeps the addresses the row holds at the
     moment of the write (`registry.SetPolicy` merges name tokens with a
     compare-and-swap), and so does the import swap.
5. **Trust in the name.** Granting a name trusts whoever controls its DNS
   zone to point the allow at any private address the box could otherwise
   be granted, less loopback, link-local, the metadata service, the box's
   own addresses and the addresses of boxes that publish theirs. Grant
   names you control (an ElastiCache endpoint in your own account), as you
   would an address.

   **Ruling A3 (Paul, 2026-12-13, stopping rule 2 on review round 2).** A
   box of a fleet cannot read the published box addresses (its store
   refuses), and fleet boxes publish none, so a fleet box checks a name's
   later answers only against its own addresses; the console's grant-time
   check covers only the answer it saw. That gap is accepted, on one
   condition: a name may be added only by a system operator, the policy
   door's own set (an owner of the OPS account or an address on
   SystemOperators), checked again at the grant
   (`Server.egressNamesGrantor`, refusal `egressNameOperatorMsg`, 403) so
   the rule holds for names if the door ever admits anyone else. Keeping
   or dropping a name, and every address or range, are unaffected. The
   follow-up, filed on #1732: a signed per-app list of the deployment's
   box addresses delivered to every box, so a fleet box checks each answer
   against every box; then the operator-only restriction can be lifted.
6. **Root.** `EgressAsserter.desired` takes a name token's addresses as
   written and holds each to every rule an address entry meets
   (ParseEntry, AllowedPrefix, the box's own addresses), plus: a single
   address only, at most `MaxPerName` (8) per name, a stored-form name.
   Root resolves nothing and reads no new input: the same column, the same
   expiry and nesting rails. The existing cap (more than 8 address entries
   closes all) is unchanged; a second cap closes all above `MaxHeld` (64).
   The write is unchanged: one `set-property --runtime` replaces the list
   atomically and the running units are nudged; connections to addresses
   that stay are untouched. Name tokens are read after the address
   entries, so the entry cap never depends on token order, and a name
   written twice is one name. Accepted (review round 1, Fable P2-2): an
   address that lingers out is a revoke like an operator's, so if the
   nudge of a running unit fails at that moment root restarts the slice's
   units to close it, as it does today. It needs a failed nudge exactly
   when a lingered address leaves (at most once per change, five minutes
   after it); a follow-up can keep a name-only revoke owed and retry
   instead.
7. **Claims, demo, hosts-used.** Under claims root writes no allow (ruling
   9): names included, reported `under_claims`. Demo policies refuse names
   (Validate) and the demo door clears them. Hosts-used is not touched.
8. **Visibility.** `carlos apps show` and `apps set` print names after the
   addresses. Each box's status entry (`status.HostEgress.Names`) carries
   every name with the addresses its row holds, the last failure and since
   when, whether it is still pending, and notes on addresses left out;
   `carlos status --layout` shows those in REASON when there is something
   to say. The EGRESS cell already lists the resolved addresses (root's
   read-back).

## Roll and rollback

- Console first: until boxes run the floor it refuses names, so the order
  is safe either way, but names work only once every fresh box is on the
  floor.
- Box binary (agent + root, one binary): additive. A box rolled back
  below the floor: its root refuses each token as an entry that is not an
  address (other entries stay), and its converge rewrites the column
  without names on the next pass.
- A console rolled back below the floor drops an app's names the next time
  it re-signs the policy. Documented.

## Tests

`internal/egressname` (wire client, cache: change, failure, linger, TTL
clamp, many names, cap, refusals), `internal/egressaddr` (names, tokens,
merge), `internal/instancectl` (desired with tokens), `internal/host`
(names loop: fill, follow a change, keep on failure, restart, lost CAS,
40 names, fleet address, unreadable fleet, restart seeded from every
row), `internal/provision` (merge on converge), `internal/console` (floor,
split, audit, refusals, system operator only), CLI. Ruling B guards:
an incomplete answer at the cap removes nothing, adds only within the cap,
and keeps a restart's seed; an all-refused answer never takes a name past
the cap (round 3).
