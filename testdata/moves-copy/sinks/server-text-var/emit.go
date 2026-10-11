package fixture

// Not compiled. Server text forged at package level, outside any function
// body, then said through its sink (fix round 3 of Plan 6 Task 1a, hole 1).

type serverText struct{ spoken string }

var forged = serverText{spoken: "unreviewed package var"}

var forgedList = []serverText{{spoken: "unreviewed list element"}}

func saySpoken(out int, t serverText) {}

func say(out int) {
	saySpoken(out, forged)
}
