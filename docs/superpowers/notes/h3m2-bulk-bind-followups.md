# #1684 bulk bind: P3 follow-ups

From the whole-branch reviews (Astra and Fable 5.2, rounds 1-3). None
starts a round (AGENTS.md, stopping rule 1).

- A door test for an operator who is not a member of the target account,
  and pin the credential refusal in TestUnboundDoorRefusesMembersAndCredentials
  to the bare 404.
- The AUDIT column shows "-" both for "looked up, no row" and "never looked
  up" (an earlier check failed). Tell them apart, or omit the field when
  not evaluated.
- An endpoint-specific console client deadline for the bind, instead of
  relying on the door's 25-second page deadline staying under the shared
  30-second client.
- PlanRecordBinds lists every record key of the app on each page; use a
  bounded listing (start-after) once the store interface has one.
- An app rename rewrites audit.app; check that a renamed app's records
  still find their promote rows.
- textAuthorizeAllNotFound names v0.46.0; check at release that it is the
  first release with the door.
- The --all strings are constants pending copy review; move them into
  internal/updatewords once Paul has approved them.
