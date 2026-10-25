# Copy brief: regional box display names

You are reviewing copy for the CARLOS platform. Read
docs/superpowers/specs/2026-10-25-regional-box-names-design.md for context.
A box on the status page gets a display name `name-verb-region`, for
example `seamus-minding-ie` or `martin-queueing-uk`. The words come from
fixed lists, one name list and one verb list per region.

## What to review

1. The eight word lists below (ie, uk, us, au; names and verbs).
2. One log line.
3. One README entry.

## Rules for the word lists

- Exactly 40 entries per list. If you remove a word, give a replacement so
  the list stays at 40.
- Lowercase ASCII letters only. No hyphens, spaces, accents or apostrophes.
  Irish fadas are dropped (siobhan, padraig). Compound activities run
  together (narrowboating, lockkeeping).
- No duplicates within a list. The same word in two regions is fine.
- Names: typical first names people in that country actually have, across
  ages. Not a caricature or a joke accent. No famous people as the obvious
  reading of the name. None of these: tito, paul, bill (team and tenant
  names).
- Verbs: gerunds. Each should read as a host's job (minding, carrying,
  serving, routing, holding, watching) and as a typical activity in that
  region. When one word can't do both, the regional activity wins.
- Nothing that reads as rude, violent, sexual, political or mocking in any
  of the four countries, and nothing awkward next to a person's name (for
  example "harrowing", "kettling", "shooting").
- The au lists stay away from Aboriginal and Torres Strait Islander
  cultural practices and words on purpose.
- Local spelling: signalling in uk and au, barbecuing in us.

## House voice rules for the two strings

- No em dashes. Use a full stop and continue in lower case.
- Plain words, short sentences. Go log lines start lower case.
- Keep the `%q` placeholder and the variable name exactly.

Log line draft:

    agent: STATUS_NAME_REGION=%q is not a region code (2 to 8 lowercase letters), so this box shows no display name

README entry draft:

    - `STATUS_NAME_REGION`: a region code (2 to 8 lowercase letters, `ie`,
      `uk`) that gives this box a display name such as `seamus-minding-ie`
      on the status page and the console. The name is for people to read.
      Nothing is keyed on it, and the box's label is unchanged. The code is
      public once set. Unset shows the label alone, as before. Fleet boxes
      never get a display name.

## The word lists

### ie

Names: seamus, siobhan, niamh, aoife, ciaran, padraig, maeve, sinead, eoin,
orla, declan, grainne, cian, roisin, fionn, saoirse, colm, brid, oisin,
aisling, darragh, caoimhe, ronan, deirdre, cathal, una, tadhg, eimear,
donal, clodagh, fiachra, muireann, lorcan, sorcha, eamon, nuala, diarmuid,
ailbhe, cormac, mairead.

Verbs: minding, herding, shepherding, droving, ploughing, thatching,
baling, foddering, ferrying, footing, milking, churning, stacking, carting,
rambling, welcoming, pouring, brewing, distilling, baking, knitting,
weaving, walling, fencing, hurling, busking, fiddling, storytelling,
angling, trawling, rowing, shopkeeping, gathering, haymaking, turfcutting,
harvesting, penning, shearing, grazing, lambing.

### uk

Names: martin, nigel, gareth, gemma, ian, claire, derek, colin, julie,
trevor, alison, graham, keith, wendy, barry, sharon, gavin, kirsty, neil,
lorraine, stuart, hayley, darren, joanne, craig, nicola, malcolm, fiona,
rhys, bethan, alastair, morag, hamish, ellie, hugh, rosie, alfie, imogen,
tom, dave.

Verbs: queueing, brewing, narrowboating, punting, lockkeeping, signalling,
shunting, portering, marshalling, trainspotting, bellringing,
allotmenting, rambling, pottering, fettling, mending, darning,
letterboxing, hedgelaying, wassailing, carolling, twitching, bowling,
batting, quizzing, caravanning, baking, pickling, jamming, hoovering,
tidying, stewarding, rowing, fellrunning, morrisdancing, busking,
tinkering, crocheting, beachcombing, gardening.

### us

Names: hank, betty, earl, peggy, chuck, dolores, randy, tammy, dwayne,
shelby, cody, travis, wade, loretta, dale, bonnie, gus, rhonda, bud, patsy,
mike, jennifer, chris, ashley, brian, amanda, kevin, heather, jason,
melissa, josh, brittany, tyler, kayla, jake, megan, dylan, madison, cole,
savannah.

Verbs: tailgating, grilling, barbecuing, wrangling, ranching, lassoing,
corralling, trucking, hauling, railroading, carpooling, roadtripping,
bussing, carhopping, potlucking, babysitting, lifeguarding, ushering,
bellhopping, dispatching, shuttling, logging, homesteading, prospecting,
panning, canning, whittling, squaredancing, linedancing, bowling,
pitching, quarterbacking, cheerleading, flyfishing, rafting, camping,
surfing, skateboarding, carving, trailblazing.

### au

Names: bruce, sheila, shane, kylie, brett, tracey, wayne, narelle, craig,
leanne, scott, kerry, glenn, raelene, troy, bronwyn, mick, nathan, chloe,
lachlan, matilda, isla, kane, jacinta, jarrah, banjo, tahlia, cooper,
ruby, brodie, belinda, dean, darcy, mitchell, harley, tegan, clancy, lily,
mackenzie, ella.

Verbs: mustering, droving, shearing, jackarooing, boundaryriding, fencing,
lifesaving, patrolling, shouting, barbecuing, roadtraining, ferrying,
surfing, bodyboarding, snorkelling, sailing, yabbying, crabbing,
rockpooling, fossicking, prospecting, bushwalking, camping, caravanning,
stargazing, beachcombing, skimboarding, tipping, bowling, brewing,
pouring, busking, yachting, rowing, diving, birdwatching, swimming,
fishing, kayaking, gardening.

The au lists stay away from Aboriginal and Torres Strait Islander cultural
practices on purpose. They aren't ours to make into hostnames.


## How to answer

1. A table: `list | old | new | why` for every change. One row per word.
2. The two strings: the new text in full, or "unchanged", each with a why.
3. Flags: anything that is a judgement call for the product owner rather
   than a rule breach, one line each.
4. The final eight lists in full, comma-separated, after your changes.
