package updatewords

// Plan 5's member-facing strings: carlos apps set's update flags, carlos
// instances set and update, the list's REASON cell, the console instance
// page's Updates section, and the docs and roll notes.
//
// Approved by Paul on 2026-10-13, unchanged from the drafts
// (docs/superpowers/plans/2026-10-07-instance-settings-5-copy.json).
func init() {
	add(
		// carlos apps set
		Draft{ID: "settings.cli.apps-set-usage", Text: "       carlos apps set <app> [--instance-control <settings>] [--default-updates auto|manual] [--default-channel <channel>] [--default-major <n>]\n\n  --instance-control <settings>  the settings an instance may change itself:\n                                 any of updates, channel, major and pin,\n                                 comma-separated. Empty keeps them all for\n                                 the app.\n  --default-updates auto|manual  what instances do when they have not\n                                 chosen. Empty restores auto.\n  --default-channel <channel>    the channel new instances follow.\n  --default-major <n>            hold instances on stable at this major\n                                 version. Empty clears it.",
			Context: "Printed under the existing carlos apps set usage (the swap flags), for the update policy flags. Instances cannot act for themselves until instance credentials ship, so instance-control only matters later."},
		Draft{ID: "settings.cli.apps-set-flag-control", Text: "settings an instance may change itself: any of updates, channel, major, pin, comma-separated; empty keeps them all for the app",
			Context: "Help text for carlos apps set --instance-control."},
		Draft{ID: "settings.cli.apps-set-flag-updates", Text: "auto or manual: what instances do when they have not chosen; empty restores auto",
			Context: "Help text for carlos apps set --default-updates."},
		Draft{ID: "settings.cli.apps-set-flag-channel", Text: "the channel new instances follow",
			Context: "Help text for carlos apps set --default-channel. It only reaches instances created afterwards."},
		Draft{ID: "settings.cli.apps-set-flag-major", Text: "hold instances on stable at this major version; empty clears",
			Context: "Help text for carlos apps set --default-major."},
		Draft{ID: "settings.cli.apps-set-policy-done", Text: "%s: instances may change %s; default updates %s, default channel %s, default major %s",
			Context: "Printed after carlos apps set changes the update policy. App, then the list (or none), then the three defaults (none where unset)."},
		Draft{ID: "settings.cli.none", Text: "none",
			Context: "Fills a list or a value that is empty in the lines above and below."},
		// carlos instances set / update
		Draft{ID: "settings.cli.instances-usage-lines", Text: "       carlos instances set             --app <a> <host> [--updates auto|manual]\n                                         [--channel <c>] [--major <n>] [--pin <build>]\n       carlos instances update          --app <a> <host> [--fast-track]",
			Context: "Two entries added to the list of verbs printed by carlos instances with no verb, after retry."},
		Draft{ID: "settings.cli.instances-usage-para", Text: "set changes how one instance takes new builds: --updates auto or manual,\n--channel (the app's pipeline rules apply), --major to stay on one major\nversion of stable, and --pin to run exactly one build. An empty value clears\na setting, so the app's default applies again. update asks the instance's\nbox to install the newest build it considers ready, even with manual\nupdates; --fast-track skips the safety delay and needs an account owner.",
			Context: "Paragraph added to the carlos instances usage text, after the paragraph about retry."},
		Draft{ID: "settings.cli.set-usage", Text: "usage: carlos instances set <host> [--app <a>] [--updates auto|manual] [--channel <c>] [--major <n>] [--pin <build>] [--size small|standard|large|xlarge|4g|6g|8g|12g|16g|24g|32g|48g|96g|192g|default] (an empty value clears an update setting)",
			Context: "Usage line for carlos instances set."},
		Draft{ID: "settings.cli.set-done", Text: "%s: updates %s, channel %s, major %s, pin %s",
			Context: "Printed after a change. Host, then each setting as it now stands (none where unset)."},
		Draft{ID: "settings.cli.set-unchanged", Text: "%s: nothing changed",
			Context: "Printed when the flags given matched what the instance already had."},
		Draft{ID: "settings.cli.set-not-enforced", Text: "not every box applies update settings yet, so %s may still follow its channel",
			Context: "Muted line under the result while some box runs a release from before update settings, shown only when the instance has a non-default setting. %s is the host."},
		Draft{ID: "settings.cli.update-usage", Text: "usage: carlos instances update <host> [--app <a>] [--fast-track]",
			Context: "Usage line for carlos instances update."},
		Draft{ID: "settings.cli.update-done", Text: "%s: update requested (request %d). Its box picks the build and installs it; it runs on the next start",
			Context: "Printed after Update now from the CLI. Host and request number. The box, not the console, chooses the build."},
		Draft{ID: "settings.cli.direct-mode", Text: "carlos instances %s works through a console, and this shell is in direct bucket mode (CARLOS_DEPLOYMENT_BUCKET or CARLOS_DEPLOYMENT_DIR is set). Log in instead: carlos auth login --console <url>",
			Context: "Refusal when carlos instances set or update runs with the bucket variables set. %s is set or update. Worded like the approved carlos apps set refusal."},
		Draft{ID: "settings.cli.not-enforced-reason", Text: "settings not enforced (box runs an older release)",
			Context: "REASON cell in carlos instances list for an instance with settings on a box that ignores them."},
		// the instance page
		Draft{ID: "settings.page.heading", Text: "Updates", Context: "Heading of a new section on the instance page, under the facts list."},
		Draft{ID: "settings.page.auto-label", Text: "Install new builds automatically", Context: "Checkbox. On is auto, off is manual: the instance stays on its build until someone installs or pins."},
		Draft{ID: "settings.page.channel-label", Text: "Channel", Context: "The channel the instance follows, shown read-only in the Updates section."},
		Draft{ID: "settings.page.channel-hint", Text: "Change it with carlos instances set --channel. The app's pipeline rules apply.", Context: "Small note under the channel. The console page has no channel control, because a move may need passkeys and approvals."},
		Draft{ID: "settings.page.major-label", Text: "Stay on major version", Context: "Number box, empty for no hold. Only shown for instances on stable."},
		Draft{ID: "settings.page.major-inherited", Text: "The app holds it at major %d. Leave this empty to keep the app's hold.", Context: "Small note beside the major version box when the instance has no hold of its own and the app's default holds it. %d is the major number."},
		Draft{ID: "settings.page.pin-label", Text: "Pin to build", Context: "Text box: a build name, empty for no pin. A pinned instance runs exactly that build."},
		Draft{ID: "settings.page.save", Text: "Save", Context: "Button under the settings."},
		Draft{ID: "settings.page.update-now", Text: "Update now", Context: "Button. Asks this instance's box to install the channel's newest build it considers ready."},
		Draft{ID: "settings.page.fast-track", Text: "Skip the safety delay", Context: "Checkbox beside Update now, shown only to account owners."},
		Draft{ID: "settings.page.status", Text: "Installed %s. Serving %s. Wants %s: %s", Context: "Status line. Installed, serving and desired builds, then the reason sentence from the reasons above."},
		Draft{ID: "settings.page.kept", Text: "kept by the app", Context: "Small note beside a setting the app's policy keeps for itself (it is not in the app's instance-control list). The setting is shown read-only on the page; members change it with carlos instances set."},
		Draft{ID: "settings.page.not-enforced", Text: "Settings not enforced: this instance's box runs a release that ignores them, so it follows its channel", Context: "Warning shown when the box does not apply the settings yet and the instance has a non-default setting."},
		Draft{ID: "settings.page.refused-until-boxes", Text: "Manual updates, major holds and pins can be turned on once every box runs a release that applies them", Context: "Note shown under the form while the console refuses those settings. The controls stay usable: turning auto updates back on and clearing a major hold or a pin always work; only switching these on is refused."},
		Draft{ID: "settings.page.saved", Text: "Update settings saved.", Context: "Green notice after Save."},
		Draft{ID: "settings.page.requested", Text: "Update requested. The box installs the build and it runs on the next start.", Context: "Green notice after Update now."},
		Draft{ID: "settings.page.rate-limited", Text: "Too many update requests. Try again in a minute.", Context: "Error notice on the instance page when a member saves update settings or presses Update now too often in a short time."},
		// flags and usage
		Draft{ID: "settings.cli.bad-major-flag", Text: "--major and --default-major take a whole number, 0 or more, or empty to clear", Context: "Refusal for a major flag that is not a number."},
		Draft{ID: "settings.cli.set-flag-updates", Text: "auto or manual; empty restores the app's default", Context: "Help text for carlos instances set --updates."},
		Draft{ID: "settings.cli.set-flag-channel", Text: "the channel to follow (the app's pipeline rules apply)", Context: "Help text for carlos instances set --channel."},
		Draft{ID: "settings.cli.set-flag-major", Text: "stay on this major version of stable; empty clears", Context: "Help text for carlos instances set --major."},
		Draft{ID: "settings.cli.set-flag-pin", Text: "run exactly this build; empty clears", Context: "Help text for carlos instances set --pin."},
		Draft{ID: "settings.cli.update-flag-fast-track", Text: "skip the safety delay (account owners only)", Context: "Help text for carlos instances update --fast-track."},
		Draft{ID: "settings.cli.flag-account-id", Text: "account sqid, matched as a sqid ONLY; supersedes --account", Context: "Help text for --account-id on carlos instances set and carlos instances update."},
		// docs
		Draft{ID: "settings.cli.docs-instances-set", Text: "Sets how one instance takes new builds: auto or manual updates, the channel, a major version to stay on (stable only), or an exact build to pin. An empty value clears an update setting, so the app's default applies again. System operators can also give the instance its own size with `--size`; `--size default` clears it.", Context: "The CLI docs page's carlos instances set section."},
		Draft{ID: "settings.cli.docs-instances-update", Text: "Asks the instance's box to install the newest build it considers ready, even with manual updates. The box chooses the build, and it runs on the next start. --fast-track skips the safety delay; only account owners can use it.", Context: "The CLI docs page's carlos instances update section."},
		Draft{ID: "settings.cli.docs-apps-set-lead", Text: "`carlos apps set` also controls the update settings an instance may change:", Context: "Lead-in sentence before the carlos apps set update-policy example on the CLI docs page."},
		Draft{ID: "settings.cli.docs-apps-set", Text: "--instance-control names the settings an instance may change itself once instances can act for themselves. --default-updates and --default-major apply wherever an instance has not chosen; --default-channel is the channel new instances are created on.", Context: "Added to the CLI docs page's carlos apps set section."},
		Draft{ID: "settings.cli.roll-note", Text: "**Instance update settings: the roll order.** Roll every box to the release that applies update settings before anyone turns on manual updates, a major hold or a pin: the console refuses those until every box reports it can protect the builds they name from pruning, and says how many boxes it is waiting on. Before rolling any box back below that release, turn retention off for the deployment (`carlos releases retention --off` for each app that has one), because an older housekeeper prunes builds a pin or a held instance still needs. After such a rollback the console shows *settings not enforced* for instances on the older boxes: they follow their channel until the box is rolled forward again.", Context: "The operator note added to README.md's release notes section."},
	)
}
