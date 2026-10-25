# Regional box display names

Status: revision 2, awaiting Paul's approval. Branch
`design-regional-box-labels`. Revision 1 renamed the box label itself.
Astra's builder check showed that the label is now the box's operational
identity, and Paul ruled (2026-10-25) that the regional name is a display
name. Making it the identity for new boxes is a later step.

## Intent

Every box in the shared fleet has an identity label. It's either the
hashed pseudonym `status.Label(machineID)` (`dennis-stenciling`,
`internal/status/snapshot.go`) or, for a box a region group launched, a
group reference (`g-` plus 20 hex digits, `internal/host/boxreference.go`).
That label says nothing about where the box is, and a `g-` reference isn't
something a person can remember.

Paul wants a name that says where the box is and sounds like it belongs
there:

    seamus-ploughing-ie
    martin-queueing-uk

Three asks, all his:

1. The region goes in the name, as a suffix.
2. The first name is a typical name for that region.
3. The verb is both a host's job (minding, carrying, serving, routing,
   holding, watching) and a typical activity in that region.

Why: an operator reading the status page or the console can tell at a
glance which region a box is in, group boxes get a name a person can say
out loud, and the names are more fun.

## Goals

- A `name-verb-region` display name on every shared-fleet box whose
  operator opts in, hashed-label boxes and group boxes alike.
- Themed word lists for every region the flagship runs today: `ie`, `uk`,
  `us`, `au`.
- A region code with no themed lists still gets a name, from today's
  global lists plus the suffix.
- The public status page and the console's hosts table show the display
  name, with the identity label still visible next to it.

## Non-goals

- **Changing any box's identity.** The identity label keys the status
  report (`status/boxes/<label>.json`), enrollment records
  (`internal/host/boxrecord.go`), join invitations
  (`internal/host/joinroot.go`), the host actor check that holds a box
  whose label doesn't match its enrollment (`internal/host/joinmode.go`),
  layout intents (`internal/host/layoutleg.go`), and the `Box` field of
  log, error and analytics records. None of that changes.
- **Regional identities for new boxes.** Paul said new boxes can pick up
  the new naming later. That's a separate design. This one shouldn't make
  it harder, but it doesn't do it.
- **Fleet boxes.** Their operators already pick their names
  (`internal/host/fleetidentity.go`), and their reports never reach the
  public `fleet.json`.
- **Different verbs for different kinds of box** (edge, scanner, app
  host). That would publish each box's role.
- **Every place a label appears.** Logs, alerts, the roles page and the
  CLI keep showing the identity label. Only the status page and the
  console's hosts table are in scope.

## Anti-goals

These would make it a failure even if it worked:

- **Anything keyed on the display name.** It's for people to read. Code
  that looks a box up, writes an object or compares boxes uses the
  identity label, always.
- **A change on upgrade.** A box without the new setting publishes a
  report byte-for-byte the same as today's.
- **Anything new about the machine on a public page.** See Privacy.
- **Names that read as a caricature of a place.** "Typical" means names
  people there actually have, across ages, not a joke accent. The lists go
  through copy review before they ship.
- **Tenant names, team names or famous people.** No `tito`, `paul` or
  `bill`. Neutral common names only.

## Constraints found in the code

- **The report's label is settled late.** `CollectBox` stamps
  `status.Label(p.MachineID)`. Then `statusTick`
  (`internal/host/agent.go`, `labelOverride`) replaces it with the fleet
  label, and `groupStatusTick` (`internal/host/boxreference.go`) with the
  group reference. The display name has to come from the label the report
  is finally published under, so it must be computed after those
  overrides.
- **There is no region code on the home box.** `CARLOS_REGION` is the
  placement code (`us`, `uk`, `au`), but the flagship's IE box leaves it
  unset on purpose: unset means "serves ""-scoped records". The name
  can't borrow it.
- **`STATUS_BOX_REGION` is free text** (`"UK · London"`). It's for
  display, and parsing a code out of it would be fragile.
- **The platform is general-purpose.** carloku.com is one deployment.
  Which box is in which region is deployment configuration
  (`carloku-infrastructure`, and `platform-infrastructure` for dev). The
  platform can ship themed lists keyed by region code, as long as any
  deployment can use them and nothing assumes carloku's regions.
- **Old reports stay readable.** Readers of `status/boxes/*.json` and
  `fleet.json` must treat a missing name as "show the label", because
  boxes on older releases never write one.

## Design

### The input: `STATUS_NAME_REGION`

There's a new agent environment variable, `STATUS_NAME_REGION`. It sits
next to `STATUS_BOX_REGION` because it's a status-page setting, not a
placement setting. Group boxes get it the same way they get the rest of
`host.env`.

- Unset or empty: no display name. The report has no `name` field, and
  everything looks as it does today.
- A valid code: the report carries `name`.
- Something invalid: log once at startup, naming the variable and the
  value, and carry no name. That follows the agent's existing
  degrade-don't-disable rule for status.

A valid code is 2 to 8 lowercase ASCII letters, `^[a-z]{2,8}$`, which
covers every CARLOS placement code in use. If `registry` already has a
placement-code validator with the same or a tighter grammar, use that one.

### Derivation

    name = names[r][i] + "-" + verbs[r][j] + "-" + code

`r` is the code's themed lists, or today's global `labelNames` and
`labelActions` if the code has none. `i` and `j` are `uint32 % 40` of
bytes 0-3 and 4-7 of `sha256("carlos-box-name/v1\x00" + label)`, where
`label` is the identity label the report is published under.

- It's derived from the identity label, not the machine id. The label is
  already public, so the name reveals nothing the page didn't already
  show, and group boxes, which have no hash label, are covered by the
  same rule.
- The domain prefix keeps the indexes independent of `status.Label`'s own
  hash. Otherwise a hashed-label box under an unthemed code would just get
  its own label back with a suffix, and the name would be predictable in
  a confusing way.
- A box keeps its name for as long as it keeps its label and its code.

The function lives in `internal/status`, next to `Label`, so the label
space stays easy to audit. `statusTick` calls it once the label is final
and puts the result on `Box.Name` (`json:"name,omitempty"`). `BuildFleet`
copies it to `FleetBox.Name` (`json:"name,omitempty"`), and the console's
`HostRow` (`internal/console/view.go`) gets it too.

### Word lists

Each themed region gets a name list and a verb list. Both are fixed-size Go
arrays in `internal/status`, next to today's `labelNames` and
`labelActions`.

Rules for every list:

- Exactly 40 entries, the same space as today's lists, so the existing
  uint32 index-bias reasoning carries over.
- Lowercase ASCII letters only, no hyphens or spaces. Irish fadas are
  dropped (`siobhan`, `padraig`). Compound activities run together
  (`narrowboating`, `lockkeeping`).
- No duplicates within a list. The same word can appear in two regions,
  because the suffix tells them apart.
- Verbs are gerunds. Each one should work as a host's job and as something
  people do in that region. Where a word can't manage both, the regional
  pastime wins.
- Local spelling: `signalling` in uk and au, `barbecuing` in us.

Lookup is a map from code to lists. Adding a region later is one map entry
and two arrays, with no other code change.

### Showing it

- **Status page** (`internal/status/assets/index.html`): the box column
  shows the name and puts the label beneath it in smaller, muted text. A
  box without a name shows the label exactly as today. Both go through
  the page's existing text-only path (`asText`, never `innerHTML`).
- **Console hosts table**: the same arrangement.

Exact layout is the builder's call within that.

### Clashes

Two boxes in one region can end up with the same display name, a 1-in-1,600
chance for each pair. That's cosmetic. Nothing is keyed on the name, and the
label is shown next to it. Nothing is done about it.

### Privacy

- The name is a hash of the identity label, which `fleet.json` already
  publishes, plus an operator-set code.
- On the flagship, every box's `STATUS_BOX_REGION` already says its region
  in words, so the code adds nothing.
- An operator who sets `STATUS_NAME_REGION` but not `STATUS_BOX_REGION`
  publishes a region they weren't publishing before. That's their choice,
  and the README entry says so.

### Rollout

Nothing gets renamed, so there's no migration. Per deployment:

1. Add the setting to each box's `host.env`. For the flagship that goes
   through `scripts/bootstrap-box.sh` in `carloku-infrastructure`, which
   gains an argument the way `STATUS_BOX_REGION` did, plus the dev root in
   `platform-infrastructure`. Those are separate changes in those repos.
   Don't hand-edit user_data, because a user_data change restarts the
   instance.
2. Restart the agent through the normal path.
3. The usual roll order: dev boxes, dev console, check, flagship boxes,
   flagship console. The console needs the release that knows about `name`
   before the hosts table shows it, but nothing breaks either way.

## Approved word lists

From a Luna copy pass (`COPY-FINDINGS-REGIONAL-BOX-NAMES.md`), applied
unedited. Paul kept all four taste flags (discussion 395) and swapped
uk `tidying` for his own `bridlepathing`.

### ie

Names: seamus, siobhan, niamh, aoife, ciaran, padraig, maeve, sinead, eoin, orla,
declan, grainne, cian, roisin, fionn, saoirse, colm, brid, oisin, aisling,
darragh, caoimhe, ronan, deirdre, cathal, una, tadhg, eimear, donal,
clodagh, fiachra, muireann, lorcan, sorcha, eamon, nuala, diarmuid, ailbhe,
cormac, mairead.

Verbs: minding, herding, shepherding, droving, ploughing, thatching, baling,
foddering, ferrying, footing, milking, churning, stacking, carting,
rambling, welcoming, pouring, brewing, distilling, baking, knitting,
weaving, walling, fencing, hurling, busking, fiddling, storytelling,
angling, trawling, rowing, shopkeeping, gathering, haymaking, turfcutting,
harvesting, penning, shearing, grazing, lambing.

### uk

Names: martin, nigel, gareth, gemma, ian, claire, derek, colin, julie, trevor,
alison, graham, keith, wendy, barry, sharon, gavin, kirsty, neil, lorraine,
stuart, hayley, darren, joanne, craig, nicola, malcolm, fiona, rhys,
bethan, alastair, morag, hamish, ellie, hugh, rosie, alfie, imogen, tom,
dave.

Verbs: queueing, brewing, narrowboating, punting, lockkeeping, signalling,
shunting, portering, marshalling, trainspotting, bellringing, allotmenting,
rambling, pottering, fettling, mending, darning, letterboxing, hedgelaying,
wassailing, carolling, twitching, bowling, batting, quizzing, caravanning,
baking, pickling, jamming, hoovering, bridlepathing, stewarding, rowing,
fellrunning, morrisdancing, busking, tinkering, crocheting, beachcombing,
gardening.

### us

Names: hank, betty, earl, peggy, chuck, dolores, andrew, tammy, dwayne, shelby,
cody, travis, wade, loretta, dale, bonnie, gus, rhonda, bud, patsy, mike,
jennifer, chris, ashley, brian, amanda, kevin, heather, jason, melissa,
josh, brittany, tyler, kayla, jake, megan, dylan, madison, cole, savannah.

Verbs: tailgating, grilling, barbecuing, wrangling, ranching, lassoing,
corralling, trucking, hauling, railroading, carpooling, roadtripping,
bussing, carhopping, potlucking, babysitting, lifeguarding, ushering,
bellhopping, dispatching, shuttling, logging, homesteading, prospecting,
panning, canning, whittling, squaredancing, linedancing, bowling, pitching,
umpiring, coaching, flyfishing, rafting, camping, surfing, skateboarding,
carving, guiding.

### au

Names: bruce, sheila, shane, kylie, brett, tracey, wayne, narelle, craig, leanne,
scott, kerry, glenn, raelene, troy, bronwyn, mick, nathan, chloe, lachlan,
matilda, isla, kane, jacinta, hamish, angus, tahlia, cooper, ruby, brodie,
belinda, dean, darcy, mitchell, harley, tegan, clancy, lily, mackenzie,
ella.

Verbs: mustering, droving, shearing, jackarooing, boundaryriding, fencing,
lifesaving, patrolling, announcing, barbecuing, roadbuilding, ferrying,
surfing, bodyboarding, snorkelling, sailing, paddling, crabbing,
rockpooling, fossicking, prospecting, bushwalking, camping, caravanning,
stargazing, beachcombing, skimboarding, guiding, bowling, brewing, pouring,
busking, yachting, rowing, diving, birdwatching, swimming, fishing,
kayaking, gardening.

The au lists stay away from Aboriginal and Torres Strait Islander cultural
practices on purpose. They aren't ours to make into hostnames.

## Tests the builder owes

- With `STATUS_NAME_REGION` unset, the published report and `fleet.json`
  are byte-identical to today's, and there's no `name` key.
- For each themed region: the name is stable for a given label, has the
  shape `^[a-z]+-[a-z]+-<code>$`, and uses that region's lists.
- An unthemed valid code: global lists plus the suffix.
- An invalid code (`UK`, `u-k`, `ireland1`, nine letters): no name, one
  log line.
- List hygiene, checked in a test rather than by eye: each list has 40
  entries, all `^[a-z]+$`, none duplicated within the list.
- Production-wired witnesses: drive the real status tick for a
  hashed-label box and for a group box (`CARLOS_BOX_REFERENCE=group`, with
  the group identity seam stubbed). Show that `name` is derived from the
  label the report is published under, not from `status.Label(machineID)`.
- `BuildFleet` copies `name`, and a report without it still loads.
- Status page: with a name, the name and the label both render as text;
  without one, the row is unchanged.
- Fleet boxes: with `CARLOS_FLEET` set, no name is published.

## Docs the builder owes

- README: a `STATUS_NAME_REGION` entry next to `STATUS_BOX_REGION`. It
  says what the variable does, that the name is for display only and that
  the code is public.

## Left to the builder

- Function names and where exactly the call sits in the status tick.
- Whether to reuse a `registry` placement-code validator.
- The status page and hosts table layout, within "name, then the label
  beneath it".
- The exact log line for an invalid code. It goes through copy review with
  the word lists.
