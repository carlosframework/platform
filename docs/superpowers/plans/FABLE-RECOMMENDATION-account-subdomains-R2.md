**Recommendation: B**, with two additions: the instance-create door must check the host's label itself, not trust the manifest domain, and the release inventory must be a strict walk of record keys and claim keys.

Each review round has found another evidence source the scan missed (routes, then unread claims, now records and pending operations), and A continues that enumeration. B replaces it with one rule at the doors, and `firstRouteOutsideNamespace` already applies that rule to sqid-shaped labels, so B widens an existing check rather than adding a gate.

**Astra's finding 1 is real on self-hosted and operator-only on shared.**

Shared platform (`ReservePlatformDomains` on):
- The apps domain is in `reservedDomains` (`internal/console/apidomains.go:160`), so `domainHostPolicy` answers reserved (`domainpolicy.go:92`).
- Every attach door asks that policy: `domainattach.go:146`, `apidomains.go:424`, `apiplacements.go:480`, `domaincatchall.go:60`.
- Instance create only accepts one label plus the manifest domain (`apiinstances.go:1675`), and the console pins that domain to the account's own sqid (`apiinstances.go:3545`, `:3581`).
- The one hole is an operator's store-mode manifest, which takes any `-domain` (`instances_cli.go:148-181`). Instance create never calls `domainHostPolicy`, so members of that app could then write records under `<name>.<apps-domain>` with no claim (`hostsused.go:728`).

Self-hosted (`ReservePlatformDomains` off):
- `otherAccountsNamespace` only guards labels that are a held sqid (`domainpolicy.go:186-203`), so `shop.harbour.<apps-domain>` is open to any member.
- First-route attach refuses only sqid-shaped labels (`domainpolicy.go:219-229`, `domainattach.go:208`), then writes an instance record (`domainattach.go:269-282`).
- That record can outlive its claim: the code comment at `domainattach.go:284-287` describes a record whose claim was released.
- A record with no claim and no live route is invisible to a scan of claims and routes. That is Astra's scenario, and it needs no race.
- The store-mode manifest door applies here too.

I did not re-verify Astra's `fold.go:189` citation (routes exclude boxes without fresh snapshots), and I took the plan's scan scope from the two findings files rather than re-reading Task 5.

**Main risk of B:** it is a behaviour change on self-hosted, which is the deployment the spec says this feature is for. Where the apps domain is the operator's general zone, a new hand-attached host two or more labels deep (`blog.team.<apps-domain>`) is refused unless `team` is an assigned subdomain. Store-mode writes also bypass every console door, so the "no door creates anything else" rule holds only for console doors; `show` should still report anything foreign it finds.
