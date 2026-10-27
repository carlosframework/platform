I could not launch the copy-review server because this workspace is read-only. Here is the proposed review output.

| ID | current | new | why |
|---|---|---|---|
| OPS-16 | Pick a page from the list. | Choose a page. | Shorter |
| OPS-20 | Who is using \<brand>, what they are doing, and whether everything is running. | Who uses \<brand>, what they do, and whether everything is running. | Plain and shorter |
| OPS-25 | The fleet summary is \<age> old, so box readings may be out of date. | The fleet summary is \<age> old. Box readings may be out of date. | Clearer |
| OPS-26 | The fleet summary could not be read. | Could not read the fleet summary. | Direct |
| OPS-28 | \<rule> is firing on \<box>. | Alert \<rule> is firing on \<box>. | Clearer |
| OPS-37 | +\<n> on last week | +\<n> from last week | Natural phrasing |
| OPS-38 | −\<n> on last week | −\<n> from last week | Natural phrasing |
| OPS-47 | New people per day, last 30 days | New people each day, last 30 days | Plain |
| OPS-57 | Nobody has signed up yet. | No one has signed up yet. | Plain |
| OPS-83 | Console report | Host reports | Says what it reports |
| OPS-84 | Alerts | Alert checks | Says what the job does |
| OPS-85 | Location database | Location data | Plain |
| OPS-86 | Moves record | Move records | Natural phrasing |
| OPS-89 | Architecture inventory | Architecture | Shorter |
| OPS-91 | Virus scan queue | Scan queue | Shorter |
| OPS-92 | Temporary app expiry | Expired apps | Plain |
| OPS-94 | Plan grace periods | Plan grace | Shorter |
| OPS-95 | Plans marker | Plan status | Plain |
| OPS-96 | Run cleanup | Cleanup | Shorter |
| OPS-98 | Relay | Message relay | Clearer |
| OPS-99 | Email event delivery | Email events | Shorter |
| OPS-100 | Door key renewal | Door keys | Shorter |
| OPS-101 | Apex name check | Apex names | Shorter |
| OPS-102 | Placement check | Placement | Shorter |
| OPS-103 | Everyone who has signed in, and every account. | Everyone who has signed in and every account. | Remove unnecessary comma |
| OPS-107 | Search accounts by name or id | Search accounts by name or ID | Standard capitalization |
| OPS-117 | Nobody matches that search. | No people match that search. | More specific |
| OPS-118 | No account matches that search. | No accounts match that search. | Natural plural |
| OPS-119 | Everything people have done, across every account, newest first. | All activity across every account, newest first. | Shorter |
| OPS-126 | Showing \<account> only. | Showing only \<account>. | Natural phrasing |
| OPS-127 | Show every account | Show all accounts | Plain |
| OPS-130 | Nothing matches these filters. | No activity matches these filters. | More specific |
| OPS-134 | Joined \<account> from an invitation | Joined \<account> by invitation | Shorter |
| OPS-137 | Every box, the apps on them, and the platform's background jobs. | Every box, its apps, and the platform's background jobs. | Natural phrasing |
| OPS-138 | Object storage applications waiting for a decision. | Object storage requests waiting for a decision. | Matches page purpose |
| OPS-139 | How each box is doing, and how fast this console answers. | How each box is doing and how quickly this console responds. | Plain |
| OPS-140 | What the platform costs and earns. | Platform costs and revenue. | Shorter |
| OPS-144 | Filter by free tier position: \<position> | Filter by free-tier position: \<position> | Standard compound adjective |
| OPS-145 | The deployment's parts and how they connect. | The deployment's parts and connections. | Shorter |
| OPS-150 | Lifetimes switch-over check | Lifetime switch check | Shorter |
| OPS-153 | Egress report | Data transfer report | Plainer term |

Flagged rows:

- OPS-56 | `none` is a data value rather than human-facing explanatory text.
- OPS-76 | `unknown` is a data value rather than human-facing explanatory text.

Facts kept:

- OPS-20 | facts kept: yes
- OPS-25 | facts kept: yes
- OPS-28 | facts kept: yes
- OPS-37 | facts kept: yes
- OPS-38 | facts kept: yes
- OPS-47 | facts kept: yes
- OPS-103 | facts kept: yes
- OPS-119 | facts kept: yes
- OPS-126 | facts kept: yes
- OPS-127 | facts kept: yes
- OPS-130 | facts kept: yes
- OPS-134 | facts kept: yes
- OPS-137 | facts kept: yes
- OPS-138 | facts kept: yes
- OPS-144 | facts kept: yes

Changed: 42. Flagged: 2. Left alone: 109.