package status

import (
	"crypto/sha256"
	"encoding/binary"
)

// DisplayName is a box's regional display name, "name-verb-region" — the
// shape of seamus-minding-ie (spec 2026-10-25-regional-box-names-design.md).
// It is for people to read on the status page and the console, and nothing
// may key on it: object keys, enrollment, the roster, invitations, layout
// intents and every feed's Box field use the identity label, always.
//
// It is derived from label, the identity label the report is published
// under (the hashed pseudonym, a group box's g- reference). That label is
// already public, so the name tells a reader nothing the page didn't, and a
// group box, which has no hashed pseudonym, is covered by the same rule.
// The hash carries its own domain prefix so the indexes don't echo Label's:
// without it, a hashed-label box under an unthemed region would just get
// its own label back with a suffix.
//
// Two boxes in one region can share a display name (1 in 1,600 for a pair).
// That is cosmetic: the label is shown beside it.
//
// region is an operator-set code; "" (or anything ValidNameRegion refuses)
// means no display name, and so does an empty label. A code with no themed
// lists uses Label's own lists plus the suffix.
func DisplayName(label, region string) string {
	if label == "" || !ValidNameRegion(region) {
		return ""
	}
	names, verbs := labelNames, labelActions
	if theme, ok := nameThemes[region]; ok {
		names, verbs = theme.names, theme.verbs
	}
	n, v := nameIndexes(label)
	return names[n] + "-" + verbs[v] + "-" + region
}

// ValidNameRegion reports whether code is a display-name region code: 2 to
// 8 lowercase ASCII letters, which covers every CARLOS placement code and
// can never contain "-", the name's separator. Callers trim first; this
// does not.
func ValidNameRegion(code string) bool {
	if len(code) < 2 || len(code) > 8 {
		return false
	}
	for i := 0; i < len(code); i++ {
		if code[i] < 'a' || code[i] > 'z' {
			return false
		}
	}
	return true
}

// nameIndexes is the name and verb index for label, each a uint32 % 40 of
// its own 4-byte chunk, the same bias reasoning as Label's.
func nameIndexes(label string) (name, verb uint32) {
	sum := sha256.Sum256([]byte("carlos-box-name/v1\x00" + label))
	return binary.BigEndian.Uint32(sum[0:4]) % 40, binary.BigEndian.Uint32(sum[4:8]) % 40
}

// nameTheme is one region's word lists: first names people there actually
// have, and gerunds that read as both a host's job and something people do
// there. Fixed-size, like labelNames, so the space stays auditable at a
// glance. The lists passed a copy review
// (docs/superpowers/specs/COPY-FINDINGS-REGIONAL-BOX-NAMES.md).
type nameTheme struct {
	names, verbs [40]string
}

// nameThemes holds the themed regions. Adding one is an entry here and
// nothing else.
var nameThemes = map[string]nameTheme{
	"ie": {
		names: [40]string{
			"seamus", "siobhan", "niamh", "aoife", "ciaran", "padraig", "maeve",
			"sinead", "eoin", "orla", "declan", "grainne", "cian", "roisin", "fionn",
			"saoirse", "colm", "brid", "oisin", "aisling", "darragh", "caoimhe",
			"ronan", "deirdre", "cathal", "una", "tadhg", "eimear", "donal",
			"clodagh", "fiachra", "muireann", "lorcan", "sorcha", "eamon", "nuala",
			"diarmuid", "ailbhe", "cormac", "mairead",
		},
		verbs: [40]string{
			"minding", "herding", "shepherding", "droving", "ploughing", "thatching",
			"baling", "foddering", "ferrying", "footing", "milking", "churning",
			"stacking", "carting", "rambling", "welcoming", "pouring", "brewing",
			"distilling", "baking", "knitting", "weaving", "walling", "fencing",
			"hurling", "busking", "fiddling", "storytelling", "angling", "trawling",
			"rowing", "shopkeeping", "gathering", "haymaking", "turfcutting",
			"harvesting", "penning", "shearing", "grazing", "lambing",
		},
	},
	"uk": {
		names: [40]string{
			"martin", "nigel", "gareth", "gemma", "ian", "claire", "derek", "colin",
			"julie", "trevor", "alison", "graham", "keith", "wendy", "barry",
			"sharon", "gavin", "kirsty", "neil", "lorraine", "stuart", "hayley",
			"darren", "joanne", "craig", "nicola", "malcolm", "fiona", "rhys",
			"bethan", "alastair", "morag", "hamish", "ellie", "hugh", "rosie",
			"alfie", "imogen", "tom", "dave",
		},
		verbs: [40]string{
			"queueing", "brewing", "narrowboating", "punting", "lockkeeping",
			"signalling", "shunting", "portering", "marshalling", "trainspotting",
			"bellringing", "allotmenting", "rambling", "pottering", "fettling",
			"mending", "darning", "letterboxing", "hedgelaying", "wassailing",
			"carolling", "twitching", "bowling", "batting", "quizzing", "caravanning",
			"baking", "pickling", "jamming", "hoovering", "bridlepathing", "stewarding",
			"rowing", "fellrunning", "morrisdancing", "busking", "tinkering",
			"crocheting", "beachcombing", "gardening",
		},
	},
	"us": {
		names: [40]string{
			"hank", "betty", "earl", "peggy", "chuck", "dolores", "andrew", "tammy",
			"dwayne", "shelby", "cody", "travis", "wade", "loretta", "dale", "bonnie",
			"gus", "rhonda", "bud", "patsy", "mike", "jennifer", "chris", "ashley",
			"brian", "amanda", "kevin", "heather", "jason", "melissa", "josh",
			"brittany", "tyler", "kayla", "jake", "megan", "dylan", "madison", "cole",
			"savannah",
		},
		verbs: [40]string{
			"tailgating", "grilling", "barbecuing", "wrangling", "ranching",
			"lassoing", "corralling", "trucking", "hauling", "railroading",
			"carpooling", "roadtripping", "bussing", "carhopping", "potlucking",
			"babysitting", "lifeguarding", "ushering", "bellhopping", "dispatching",
			"shuttling", "logging", "homesteading", "prospecting", "panning",
			"canning", "whittling", "squaredancing", "linedancing", "bowling",
			"pitching", "umpiring", "coaching", "flyfishing", "rafting", "camping",
			"surfing", "skateboarding", "carving", "guiding",
		},
	},
	"au": {
		names: [40]string{
			"bruce", "sheila", "shane", "kylie", "brett", "tracey", "wayne",
			"narelle", "craig", "leanne", "scott", "kerry", "glenn", "raelene",
			"troy", "bronwyn", "mick", "nathan", "chloe", "lachlan", "matilda",
			"isla", "kane", "jacinta", "hamish", "angus", "tahlia", "cooper", "ruby",
			"brodie", "belinda", "dean", "darcy", "mitchell", "harley", "tegan",
			"clancy", "lily", "mackenzie", "ella",
		},
		verbs: [40]string{
			"mustering", "droving", "shearing", "jackarooing", "boundaryriding",
			"fencing", "lifesaving", "patrolling", "announcing", "barbecuing",
			"roadbuilding", "ferrying", "surfing", "bodyboarding", "snorkelling",
			"sailing", "paddling", "crabbing", "rockpooling", "fossicking",
			"prospecting", "bushwalking", "camping", "caravanning", "stargazing",
			"beachcombing", "skimboarding", "guiding", "bowling", "brewing",
			"pouring", "busking", "yachting", "rowing", "diving", "birdwatching",
			"swimming", "fishing", "kayaking", "gardening",
		},
	},
}
