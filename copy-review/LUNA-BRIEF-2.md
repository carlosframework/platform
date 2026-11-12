# One more string: account subdomains

Same house rules as copy-review/LUNA-BRIEF.md (no em dashes, lower-case CLI continuation after a full stop, plain words, keep %s).

Context: someone tries to add a host (attach a domain, create an instance) at `x.<label>.<apps-domain>` where `<label>` belongs to no account AND can never be assigned as a subdomain (too short and sqid-like, or reserved such as `www`). The existing string for assignable labels is: "nothing can be added under %s until an account has that subdomain. ask a platform operator to assign it to this account". This one must not suggest assignment. %s is `<label>.<apps-domain>`. Point them at what they can use instead: the account's own app addresses or a custom domain.

Draft: "nothing can be added under %s. use an address under the account's own label, or a custom domain"

Answer with: the final text, then one line why. Do not edit files.
