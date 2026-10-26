# Copy review brief: analytics on-ramp, AN-C42 alone (delegated by Paul, 2026-10-26)

Paul delegated copy review for plan copy to you. You are the copy editor; your
edit will be applied as approved copy. This is a one-row pass: the rest of the
deck was reviewed in round 1 (`LUNA-COPY-REVIEW-ANALYTICS-ONRAMP.md`).

Read `docs/superpowers/plans/LUNA-COPY-BRIEF-ANALYTICS-ONRAMP.md` for what the
change is and the house rules; all of them bind here. Then read row AN-C42 in
`docs/superpowers/plans/2026-10-26-analytics-onramp-copy.md`, and the text
around it in `analytics_cmd.go` (`analyticsUsage`, the `carlos analytics
--help` text).

AN-C42 replaces "Off until you turn it on." in that help text, which is no
longer true now that new accounts start with analytics on. The drafted text is
AN-C40's approved first sentence. It must stay true for existing accounts too
(they keep whatever they had, which for most is off). It may say how to turn
analytics on or off with this command (`--set-count edge` or `--set-count off`)
if that helps; keep the flag exactly.

## Output

1. If you change it: a one-row table `ID | current | new | why`. If not, the
   line "AN-C42: KEEP".
2. Flags: `AN-C42 | problem`, or "Flagged rows: none."
