# Agent login by link

Status: rev 3.1 for Paul, 2026-11-07. Astra rounds 1-3:
`CODEX-FINDINGS-agent-login-link.md`, `-R2.md`, `-R3.md`; round 3 READY
AFTER FIXES, its one P2 applied (R3-1). Accepted findings are
marked **(codex N)** for round 1 and **(codex R2-N)** for round 2; none
declined. Round 2's two P1s and round 1's three P1s were all in the
any-browser code, which Paul cut (R2 below). First slice of "agent-first onboarding
and console parity"; the later slices are listed under Non-goals.

## Why

On 2026-11-07 a new Carloku user drove a Claude Code cloud session from a
phone. Getting that session logged in took him through the console's
front page, two email round trips, a "Link expired" (fixed in v0.34.21),
an email code that only works in the browser that asked for it, and
finally a page titled "Approve a terminal" asking him to type a code he
had to read out of the chat. He was using Claude, not a terminal, and
afterwards the console gave him no idea what to do next.

Paul's goal: a person gets a deployed app with as little friction as
possible. Simplifying login is the first step.

Paul's rulings (2026-11-07, in this session):

- R1. An agent may be approved by following a link that carries its code,
  after the person checks the code matches the one the agent shows. This
  deliberately reverses "nothing is approved by following a link"
  (authcli.go handleCLIApprovePage, auth.go's bare-URI print). GitHub and
  Google accept the same risk.
- R2. An emailed sign-in code works in any browser, entered with its
  address, keeping the per-address guess limits. **Withdrawn by Paul,
  2026-11-07, after Astra rounds 1-2** found five holes in one family
  (address-wide code matching: search widening, link burning, login CSRF,
  local challenges blocking, challenge-state oracle). The emailed LINK
  already works in any browser and carries the pending approval with it,
  so the code stays same-browser and the link is the cross-browser path.
- R3. Secrets are the person's choice: through the agent, or entered on
  Carloku themselves. (Later slice; recorded here so this slice doesn't
  close it off.)

## Goals

1. From an agent session, logging in takes taps, not typing: one link,
   one sign-in if not already signed in, one Approve.
2. It works when the link, the email and the approval open in different
   browsers on one phone (the Claude app's in-app browser, Safari, a mail
   app's viewer), by following links: the emailed sign-in link works in
   any browser and lands that browser on the approval page.
3. It works for agents that only see a command's output when the command
   ends (Claude Code's Bash tool returns output at exit; default timeout
   2 minutes, the login lasts 10).
4. No dead end: after approving, the page says the agent is connected and
   to go back to it, and offers the next useful place in the console.
5. The words fit an agent as well as a terminal.

## Non-goals (later slices, separate designs)

- A Carloku MCP connector for Claude chat users.
- Setting secrets in the console (R3), a first-run "what next" page beyond
  the approval page's pointer, and the CLI / console / MCP parity table
  and its guard test.
- Loopback-redirect login for a CLI on the same machine as the browser.
- Changing token lifetime, scopes or the revoke page.

## Anti-goals

- A link that approves with no human checking anything. The person still
  sees the code and what is asking, and still presses Approve.
- Losing detection: the issuance notice (notifyCLIIssued) and "That wasn't
  me" stay exactly as they are.
- Making approval cheaper than a fresh sign-in: the step-up on Approve
  stays (requireFreshAuth). An email sign-in minutes ago already counts.
- Codes or tokens in logs, or in any URL other than the user code that
  `verification_uri_complete` already carries.

## Design

### 1. The CLI prints the link

`carlos auth login` prints `verification_uri_complete` (the console
already returns it) as the thing to open, and the code as the thing to
check, not to type:

    Open this link to approve this login:

        https://console.carloku.com/auth/cli?code=WXYZ-4823

    The page will show the code WXYZ-4823. Approve only if it matches.

The comment block in auth.go explaining why the bare URI is printed is
replaced with the reason for R1 and the controls that remain.

Default label: when the environment shows the CLI is running under an
agent (Claude Code sets `CLAUDECODE=1`; others can be added), the default
label names it, e.g. "Claude Code on <host>". `--label` still wins. The
label stays self-reported and the page keeps saying so.

### 2. A login an agent can relay

Two flags make the wait optional:

- `carlos auth login --no-wait` starts the login, prints the link and
  code, stores the pending device code beside the credentials file (mode
  0600, expires with the login), and exits 0 at once.
- `carlos auth login --wait` collects a pending login: it polls until
  approved, denied or expired, then stores the token as today. With no
  pending login it says so and exits non-zero.

Plain `carlos auth login` keeps today's behaviour (print, then wait).
`carlos auth login --help` and the docs page for agents say: agents use
`--no-wait`, show the person the link, then run `--wait`.

Each attempt gets its own pending file, in a directory beside the
credentials file (`login-pending.d/`, 0700; files 0600, written with the
credential store's atomic pattern). A file records the console origin, the
device code, its expiry and the label, so `--wait` polls the console that
started it whatever `--console` or default is in force later.

**Paul's ruling, 2026-11-08 (after branch review rounds 1-2 found the same
race twice):** a process never deletes another attempt's file. A file is
removed only by its own `--wait` (approved, denied, unknown, expired,
including an approved login whose token could not be saved), or by anyone
once it has expired. `--wait` picks the newest unexpired attempt. Several
unexpired attempts can sit side by side for up to the 10-minute login
lifetime; that is the accepted cost. A transient network failure keeps the
file. A plain `carlos auth login` never touches the directory.

### 3. The approval page acts on the code in the link

`GET /auth/cli?code=X`, signed in:

- The code is resolved (it is no longer only echoed). A live, pending
  request renders the description that today appears only after typing:
  the code, large; the label with its "supplied by the machine asking"
  caveat; where it dialled from (IP, plus country and subdivision from the
  platform GeoIP answer, as handleAPIGeo gives them; the answer has no
  city; IP alone when there is no answer) **(codex 8)**, with the
  attribution credit from the same lookup snapshot whenever AttributionFor
  returns one **(codex R2-5)**; how long ago it started; when it expires.
  Then: Approve, and "That wasn't me".
- The question on the page is the check R1 depends on, in plain words:
  "Does your agent show this code?" plus "If you didn't just ask an agent
  or terminal to log in, press That wasn't me."
- Unknown, expired or already-decided codes say so and show the typed-code
  box as today (it stays as the fallback for a code read off a screen).
- Resolving on GET writes nothing but its own lookup budget, and Approve
  and Deny stay POSTs with the session's CSRF token.
- Guess budgets are checked BEFORE any resolution **(codex 4)**. Today
  handleCLIApprove resolves first and counts only failures (authcli.go
  ~1666, ~1688), so a caller past the limit still learns whether a code is
  live. Two separate, concurrency-safe budgets, each per signed-in address
  and per IP, are consulted first:
  - the GET budget, spent by GET lookups that find nothing. A top-level
    navigation carries the Lax session cookie without any CSRF token, so
    it must never touch the decision budget **(codex R2-3)**;
  - the decision budget, spent by POST continue, approve and deny that
    find nothing, behind the CSRF check as today.
  Past a budget, every answer on that path is the same 429 whatever the
  code. Tests prove a VALID code is refused once its path's budget is
  spent, and that forced GETs to bad codes leave a valid Approve working.

`GET /auth/cli?code=X`, signed out: unchanged. The front page asks the
person to sign in with next=/auth/cli?code=X. The email link and code
carry next on the challenge row and, since v0.34.21, land via `/?next=`,
so whichever browser opens the email link arrives on the approval page
with the code. (The emailed code works only in the browser that asked, as
today; it lands that browser on the approval page the same way.) Keymail is narrower
**(codex 6)**: its ceremony keeps next in a cookie and must finish in the
browser that started it (state and PKCE live there, server.go ~4020), and
an ordinary Keymail sign-in records no step-up, so a Keymail person gets
one passkey confirmation on Approve. Both stay as they are in this slice.

Approve stays a POST with the session's CSRF token and the step-up gate.
Deny stays ungated. A person who signed in by email just now is fresh and
is not asked again (email sign-in records a step-up at use). An older
email session gets today's step-up: a confirmation email whose link only
works in the browser that asked, but whose code can be typed on the
waiting page. Making step-up links work in any browser is out of scope
for this slice (my call); the code box is the path.

### 4. Email sign-in across browsers

No change to email sign-in itself. The cross-browser path is the emailed
link: it works in any browser (handleEmailLinkPage / handleEmailLink) and
carries next, so it lands that browser on the approval page. The code
stays bound to the browser that asked, with today's limits and burn.

Stated precisely, because round 2 caught the earlier wording out
**(codex R2-4, R3-1)**: only the newest email a browser was SENT works.
An accepted request in the same browser creates a new challenge, and that
kills the browser's earlier email, link and code alike
(CreateEmailChallenge; emailsignin_test.go asserts it). A refused resend (a
double tap, or a request inside the resend gap) creates nothing and keeps
the existing live challenge (HoldEmailChallenge), so the email already
sent keeps working. So the
"Check your email" page's advice stays as it is: use the newest email. If
an older email arrives late, its link says "Link expired" and the newest
one is the one to tap. (A gentler answer for that case belongs with the
first-run work, not here.)

### 5. Words

Drafts only; every string goes through copy review when built.

- Title: "Approve a sign-in" (not "Approve a terminal"). Lede: "{label}
  is asking to use Carloku as you."
- Front-page banner when next is /auth/cli: "Sign in to connect your agent
  or terminal."
- After Approve: "Connected. Go back to {label}; it carries on by itself."
  Then one link: the person's current account ("Open your apps").
- After Deny: unchanged meaning, new wording to match.
- Settings: "command-line access" becomes "agents and terminals".

## Constraints

- Console plus the CLI; no box, edge or root behaviour changes. The CLI's
  auth.go is in the module-root package, which is inside the census scope,
  so expect an envelope re-pin needing a cross-family approval on #280
  (`make census-card` says exactly).
- Everything works with JavaScript off.
- Release follows the v0.34.21 pattern: dev console, then flagship
  console inside a #421 window lock. The CLI change ships in the normal
  release (tap, apt).

## Test plan (for the builder)

- Approval page resolves a live code from the link and shows the
  description; Approve issues the token; Deny kills it.
- Signed-out link → sign in by email link in a second browser → lands on
  the approval page with the code → Approve works.
- Wrong or stale codes in the link count against the limiters; the page
  answers unknown and expired codes the same way the form does.
- Cross-browser by link: sign in by the emailed link in a second browser
  starting from /auth/cli?code=X; that browser lands on the approval page
  with the code.
- CLI approval: a VALID code is refused (same 429) once its path's budget
  is spent, on GET and on POST; forced GETs to bad codes leave a valid
  Approve working.
- The location line carries the GeoIP attribution when the snapshot has
  one.
- CLI pending file: an old `--wait` finishing after a newer `--no-wait`
  leaves the newer file in place.
- CLI: `--no-wait` exits at once with the link and stores the pending
  login; `--wait` completes it; plain login unchanged; labels under
  CLAUDECODE=1.
- The claim invariant probes (claim_invariant_probes_*) cover the changed
  routes.

## Left to the builder

File names, flag spellings beyond `--no-wait` and `--wait`, how the GeoIP
place is formatted, and test structure. Marked "my call" above: the
pending-login file's contents and lifecycle; step-up links stay
same-browser.
