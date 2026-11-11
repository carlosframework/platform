# Guidance brief for Fable: backups owners can see and check (rev 3)

Paul asked: "How do we give members/owners/operators confidence that their
data is being backed up and that it's available in the event of a
disaster? Should we also offer very easy offsite / nightly backups?"

The answer so far is the spec
`docs/superpowers/specs/2026-11-11-member-backups-design.md` (rev 3, commit
88490881, branch `design-member-backups`), built on
`docs/superpowers/specs/2026-10-23-durability-design.md`. Astra (GPT-6)
has reviewed it twice for correctness and security, and is running its
third and last round now. Its findings are in this directory. Paul's
rulings D1-D5 are in spec §11.

You are not a fourth correctness round. We want **guidance** from a
reader who steps back:

1. **Does this answer Paul's question?** Would an owner, a member and an
   operator actually feel, and be right to feel, more confident after
   slices 1-3? What would they still worry about? Is anything that would
   matter more to them missing, or anything here that doesn't earn its
   place?
2. **Has review pressure distorted the product?** Three review rounds
   cut the files line, the off-account line and other-region instances
   from the owner panel. Is what remains still worth shipping as slice 1,
   or has it become too thin to build confidence? Should anything cut
   come back in a simpler, honest form?
3. **Scope and order.** Is the slice order right? Is anything too big for
   its value (the identity bracket, the per-box verdict machinery, the
   export's guarded client), or too small? What would you cut, merge or
   move?
4. **The export.** Is "a nightly copy to your own S3-compatible bucket"
   the right shape for "very easy offsite backups"? Are there simpler
   shapes owners would prefer (e.g. a scheduled download link, a
   different destination type), and what would they cost us?
5. **Risks we're not seeing**: product, operational or trust risks, not
   line-level bugs.

Verify any claim about the code before relying on it (file:line). Answer
in under 900 words: a verdict line (PROCEED, PROCEED WITH CHANGES, or
RETHINK), then numbered recommendations, most important first, each with
its reason. Read-only: change no files. Do not spawn other models.
