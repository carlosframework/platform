package main

import (
	"fmt"
	"io"
)

// printAppRegion is spec §11's one line after "created app …": nothing on
// a single-region deployment, C13a when an older console ignored --region,
// C13b when a console with the switch off did, else C9 to C12 by source.
//
// C13b is decided by the source, not by comparing codes: a console that
// applied --region answers source "chosen", so any other source after an
// explicit --region means it was ignored. Comparing codes misses --region
// <the home> against a switch-off console, which answers the home itself.
//
// An empty region_source with a region present means the console could not
// read the stored region back (it then answers the home with no source). That
// says nothing about whether --region was applied, so it prints nothing: not
// C13b, and not a C9 to C12 line that would name a source nobody knows.
//
// onFleet is true when the create named a fleet (--place fleet/<name>). The
// fleet governs where its instances run, so C13b ("--region was not applied",
// "this app's instances start in <home>") would be wrong: it prints nothing.
//
// A console that sends region_label gets RC-5 to RC-8 whenever it answered a
// region and a source, one region included (region labels 9); an older
// console keeps C9 to C12 under the two-region rule, byte for byte.
func printAppRegion(w io.Writer, res apiCreateAppResult, asked string, onFleet bool) {
	label := cleanPlace(res.RegionLabel)
	switch {
	case res.Region == "" && res.RegionSource == "":
		if asked != "" {
			fmt.Fprintln(w, regionNotRecordedOldConsole)
		}
	case res.RegionSource == "":
		// Region read-back failed on the console. Say nothing.
	case asked != "" && res.RegionSource != "chosen" && onFleet:
		// The fleet decides placement. Say nothing.
	case asked != "" && res.RegionSource != "chosen":
		fmt.Fprintln(w, regionNotAppliedSwitchOff(placeOr(label, res.RegionName)))
	case label != "":
		// A labels console: whenever it answered (region labels §5 row 18).
		fmt.Fprintln(w, regionLabelledLine(label, res.RegionSource, res.RegionsAvailable))
	case res.RegionsAvailable >= 2:
		// An older console: today's line under today's rule.
		fmt.Fprintln(w, regionCreatedLine(res.RegionName, res.RegionSource))
	}
}
