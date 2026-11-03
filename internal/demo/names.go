package demo

// These benign words are part of the public name format. Keep each at eight
// letters or fewer so the internal name fits the existing app-name limit.
var adjectives = [...]string{
	"able", "active", "airy", "amber", "ample", "apricot", "aqua", "arctic",
	"autumn", "azure", "balmy", "beaming", "blissful", "blue", "bouncy", "brave",
	"breezy", "bright", "brisk", "bubbly", "calm", "candid", "careful", "cheery",
	"cherry", "chilly", "clear", "clever", "cloudy", "coastal", "comfy", "cool",
	"coral", "cosmic", "cozy", "crisp", "curious", "dainty", "dapper", "dawn",
	"decent", "dewy", "downy", "dreamy", "eager", "early", "earthy", "easy",
	"emerald", "even", "fair", "fancy", "fern", "fine", "floral", "fluffy",
	"foamy", "fond", "fresh", "friendly", "frosty", "gentle", "glad", "gleaming",
	"golden", "graceful", "grand", "grassy", "green", "happy", "hazy", "hearty",
	"helpful", "honey", "humble", "icy", "indigo", "ivory", "jade", "jaunty",
	"jolly", "joyful", "keen", "kind", "leafy", "light", "lilac", "lively",
	"lovely", "lucky", "lunar", "mellow", "merry", "mild", "minty", "misty",
	"modest", "mossy", "neat", "nimble", "noble", "opal", "orange", "pastel",
	"peachy", "pearly", "placid", "playful", "plucky", "polite", "proud", "quiet",
	"rosy", "round", "sandy", "serene", "shiny", "silver", "snowy", "soft",
	"solar", "spring", "steady", "sunny", "tidy", "vivid", "warm", "witty",
}
var nouns = [...]string{
	"acorn", "alpaca", "apple", "aspen", "badger", "bamboo", "barley", "bay",
	"beacon", "bean", "bear", "beaver", "beech", "berry", "birch", "bird",
	"blossom", "bluebell", "boat", "bobcat", "brook", "bubble", "bud", "bunny",
	"butter", "button", "cactus", "camel", "candle", "canoe", "carrot", "cedar",
	"chick", "clover", "cloud", "cocoa", "comet", "cookie", "coral", "cosmos",
	"crane", "creek", "cricket", "daisy", "deer", "dolphin", "dove", "drake",
	"duck", "dune", "elm", "falcon", "fawn", "feather", "fern", "finch",
	"fir", "firefly", "flower", "forest", "fox", "frog", "garden", "gecko",
	"glade", "goat", "goose", "grove", "gull", "harbor", "hare", "hazel",
	"hedgehog", "heron", "hill", "honey", "iris", "island", "ivy", "jasmine",
	"juniper", "kiwi", "koala", "lake", "lamb", "lark", "leaf", "lemon",
	"lily", "lotus", "lynx", "maple", "meadow", "melon", "mint", "moon",
	"moss", "mouse", "nest", "oak", "ocean", "olive", "orchid", "otter",
	"owl", "panda", "peach", "pearl", "pebble", "penguin", "petal", "pine",
	"plum", "pond", "poppy", "puffin", "quail", "rabbit", "reed", "robin",
	"shell", "sparrow", "spruce", "star", "swan", "turtle", "whale", "willow",
}
