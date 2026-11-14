package provision

// platformMailSubmissionWriteCensusInventory is the platform mail submission
// review (plan docs/superpowers/plans/2026-11-13-platform-mail-submission.md,
// Task 1) of the record-write census, layered on
// memberBackups2bWriteCensusInventory (main, merged 2026-11-13), restacked
// on g6PoolWriteCensusInventory at the merge of main on 2026-11-14, and on
// fleetRecordLabelsM2WriteCensusInventory at the merge of ada520b6d.
//
// Four units are re-digested; no record write is added and no class or kind
// changes. Each one reads a sender's pause through EffectivePause (the new
// Pause field on the sender record, else the legacy Provisioned.Active and
// PauseKind) instead of Provisioned.Active directly, to decide whether a key
// it mints starts active (decision 8). Their writes are the same Put of the
// same app sender, as before:
//   - claimUnserializedEnable: the carried pause state of a re-walk, and a
//     first enable of a sender that is already paused, come from
//     EffectivePause. reference / id:Put, as before.
//   - claimUnserializedRotate: the new key's active state is "not paused" by
//     EffectivePause. reference / id:Put, as before.
//   - claimUnserializedCreateStandalone: likewise for a standalone's key.
//     reference / id:Put, as before.
//   - claimUnserializedEnableEnvironment: a fresh owned environment's key
//     follows the app's pause by EffectivePause. reference / id:Put, as
//     before.
func platformMailSubmissionWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), fleetRecordLabelsM2WriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/mail/walk.go", "claimUnserializedEnable", "reference", "id:Put", "d1846550f43f9150ea6205f5c2f0c9c257964796a6242736bfed0b976a9c6475"},
		{"internal/mail/walk.go", "claimUnserializedRotate", "reference", "id:Put", "77f02ea1bdece0db273af097dc73ac3713642ebbbaadd79a44c55e57b04cbb53"},
		{"internal/mail/walk.go", "claimUnserializedCreateStandalone", "reference", "id:Put", "92114b16fe724b555700d14630ed86dd5fb6e67ec6ac1f2616baeb51ffb09542"},
		{"internal/mail/walk_environment.go", "claimUnserializedEnableEnvironment", "reference", "id:Put", "6fe09f592c6a52faa7b5182eedbfd37fcc4a231490385ee6f9f41f7849b818de"},
		// Task 3: three key-sites re-digested, kinds unchanged (lit:instances,
		// the same literal path each already named). bootstrapWithGroup
		// writes sysusers.d from the new constant sysusersConf (the
		// carlos-mailer user line added); tmpfilesConf gains the two mailer
		// directory lines; claimBoundTemplate's InaccessiblePaths= line gains
		// -/run/carlos-mailer -/etc/carlos-mailer. No record write is added.
		{"internal/host/bootstrap.go", "bootstrapWithGroup", "key-site", "lit:instances", "62fa76ad0fa812a0effc7c6add43ddcf54313450c13f20fbb2fee9d004488588"},
		{"internal/host/bootstrap.go", "const tmpfilesConf", "key-site", "lit:instances", "d9849c0d887ce4c8698d67dfc9cf136f5b9922300b058fda6186d2fd4b42411a"},
		{"internal/host/claimunit_template.go", "const claimBoundTemplate", "key-site", "lit:instances", "32d04a51e5edb785d3064a12532247d4fa2149fa490fcf4bff3499b8aecf52af"},
		// Task 6: re-digested, classification and kinds unchanged.
		//   - mail walks: Enable delivers nothing while switched (a policy
		//     refresh only); Rotate and EnableEnvironment refuse
		//     ErrSubmissionOn; ReapEnvironment also unsets <P>_MAIL_FROM and
		//     runs with no environment user. The same Put of the app sender.
		//   - console serve doors: each calls submissionBuildRefusal before
		//     its existing UpdateRecord, and refuses an undeclared build for
		//     a switched app; the write itself is unchanged.
		//   - routeDecls: one row, POST .../email/submission.
		{"internal/mail/walk.go", "claimUnserializedEnable", "reference", "id:Put", "26d5d3e54d7687796e5dd1ce8c6a352cf3e82e94b3ee103a0fcc0259e7fda5df"},
		{"internal/mail/walk.go", "claimUnserializedRotate", "reference", "id:Put", "bd2a64928a86d04148e7f900d47cfc47e0223b6984d23098f6321b932543c397"},
		{"internal/mail/walk_environment.go", "claimUnserializedEnableEnvironment", "reference", "id:Put", "d1d8c205c12b4a6c6cc41c1119ca943a7944ccd581076535e0a4f94f7c5df949"},
		{"internal/mail/walk_environment.go", "claimUnserializedReapEnvironment", "reference", "id:Put", "2f7feb43bf1cf1eb37a59477af5ac0da2ef6df63269e8d51c6d47889c2fe14e4"},
		{"internal/console/channelmove.go", "Server.executePendingRouteChannel", "record-writer", "key:UpdateRecord", "90340a5205b7811e833e4c312f599cbcf39ea73db1295004aec2b9a94db51333"},
		{"internal/console/channelmove.go", "Server.handleAPIInstanceChannel", "record-writer", "key:UpdateRecord", "b4c183aee922d91289f77fa41bbde55fbe5b65bc1c017f2d1d6bdb0062fdd9db"},
		{"internal/console/updatescore.go", "Server.applyUpdates", "record-writer", "key:UpdateRecord", "9afe3dfe0f6adde778620161ac4f3926cfdaf2cf1b4ba4538d8e42cb813641e5"},
		{"internal/console/updatescore.go", "Server.requestInstall", "record-writer", "key:UpdateRecord", "52e7a48fd69c910608ee5a23e4ffa426271d1ef4dc3e9e77810e6be1d533a8c0"},
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "5e01c3e29752d228318ad4abd2778226a13cbb51a2955f8e203d240a37772a1d"},
		// Task 6 review (Fable P3s): re-digested, classification and kinds
		// unchanged, the same Put of the app sender.
		//   - Declare refuses a new prefix while switched, not only while
		//     provisioned.
		//   - Enable, while switched, delivers the declared From to the
		//     default bundle (writeMailFromIn), as a re-declare may change it.
		{"internal/mail/walk.go", "claimUnserializedDeclare", "reference", "id:Put", "0c93e8131cd554b46ba2cc6bf69689bdd766d552e72d42c3ff309d7f335be802"},
		{"internal/mail/walk.go", "claimUnserializedEnable", "reference", "id:Put", "c1bc29aebbe3d9577b2ca6cd9e6766143876a574a8273854919377dddc2b834b"},
		// Task 6 CI fix: linkedPolicies classifies the new route,
		// POST .../email/submission, as linkedRefuse (a linked app's mail
		// is managed at home). A route-pattern literal; no store access.
		{"internal/console/linkedpolicy.go", "var linkedPolicies", "key-site", "lit:instances,lit:sidecars", "2c35594af28a461ba65ef59e9943b3e710d63f458bab0ecd4de729909c1d0cd7"},
		// Ruled by Paul, 2026-11-14 (the one-working-channel family, P2-1 to
		// P2-4): re-digested, classification and kinds unchanged, the same
		// writes.
		//   - Enable and EnableEnvironment take a delivering flag: SwitchOff's
		//     "deliver although switched" path; every other caller passes
		//     false. The same Put of the app sender.
		//   - ReapEnvironment takes keepFrom: SwitchOn keeps the
		//     environment's From while it reaps the user. The same Put.
		//   - the instance update door also refuses a rebind into an owned
		//     environment that lacks a switched app's From, before its
		//     existing UpdateRecord.
		{"internal/mail/walk.go", "claimUnserializedEnable", "reference", "id:Put", "486eaaebea7d69d488fd46af7f666b16cee4bf3b577b29c6da3d7a2db2d0dd5f"},
		{"internal/mail/walk_environment.go", "claimUnserializedEnableEnvironment", "reference", "id:Put", "aa676ba9623ffa989da7ed3c7943225d23eae78fe564a9674bd272987f92ed5e"},
		{"internal/mail/walk_environment.go", "claimUnserializedReapEnvironment", "reference", "id:Put", "b2d670d8ef9c26a0847fa966559aa51530760f9a0170df3f9d95523994b2f552"},
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceUpdate", "record-writer", "key:UpdateRecord", "90385e624ddc76606423fbb6723d000c7675a5f9ec61223bd14df653c61d4803"},
		// Ruled by Paul, 2026-11-14 (Fable's review of 0655efe67, P3): the
		// lifetime recovery's replay judges (judgeServing) before its record
		// write. The same write.
		{"internal/console/lifetimes_create.go", "Server.allocRecordLocked", "record-writer", "key:RecordKey,key:WriteRecord", "c5b8d1de7f882ec2623bd2b4be97d2f49d0fd0da2fad19fd2ea3f1bf7447be7e"},
		// Ruled by Paul, 2026-11-14 (finishing the one-working-channel
		// ruling): re-digested, classification and kinds unchanged, the same
		// writes. Each door now judges through judgeServing, the one
		// judgement, under the app lock immediately before its write: the
		// create's record writers (createRecordMarkedLocked,
		// createRecordWithLifetimeLocked) judge the record they create, the
		// instance update door judges a rebind inside its record lock, and
		// the channel move and update doors call judgeServing in place of
		// the old gates. submissionServeDoors lists the rebind door.
		{"internal/console/apiinstances.go", "Server.handleAPIInstanceUpdate", "record-writer", "key:UpdateRecord", "cbb341035c7b17c743c5943743605ff57712af2de0a58301fded1be907600546"},
		{"internal/console/channelmove.go", "Server.executePendingRouteChannel", "record-writer", "key:UpdateRecord", "d0ae0c5a359bb15ee33914be869d2b7d4a3042276b8e6e1c5e5272dff734a3da"},
		{"internal/console/channelmove.go", "Server.handleAPIInstanceChannel", "record-writer", "key:UpdateRecord", "78373a66bdf7912e8e1a13174763aa04a3de3b780d91b85a11ada5769a03b272"},
		{"internal/console/hostsused.go", "Server.createRecordMarkedLocked", "record-writer", "key:CreateRecord,key:RecordKey", "5f52e93c41991d78d3f685ae7ea1eccf89a47f96dc4b32226d90d5a08669769e"},
		{"internal/console/lifetimes_create.go", "Server.createRecordWithLifetimeLocked", "key-site", "key:RecordKey", "7693b5ffa2908ee6f8856634dca0827af231679c29f83125a463901071348e99"},
		{"internal/console/updatescore.go", "Server.applyUpdates", "record-writer", "key:UpdateRecord", "be499044ac2f810182d82a7220246b12031914ebba9e4c495d114b6a4204280a"},
		{"internal/console/updatescore.go", "Server.requestInstall", "record-writer", "key:UpdateRecord", "016c60ecc2c8054c396c909d6f7c227b8bbdd1ee6868ac807919cecdf8986de4"},
		// Ruled by Paul, 2026-11-14 (switch-off checks keys; switch-on
		// removes SMTP settings before deleting the user): re-digested,
		// classification and kinds unchanged, the same Put of the app
		// sender. Enable and EnableEnvironment ask Provisioner.KeyState (a
		// read) before they skip a mint; ReapEnvironment takes the five out
		// of the bundle before it deletes the keys and the user.
		{"internal/mail/walk.go", "claimUnserializedEnable", "reference", "id:Put", "74ac715f1700b2655a9c34a2ca55afe48704ea0f07154591036cf1855d2498e1"},
		{"internal/mail/walk_environment.go", "claimUnserializedEnableEnvironment", "reference", "id:Put", "73d110a93a3b420f444ee051b6e389d874f2431f3be3372e2a68c2c0a613aa9e"},
		{"internal/mail/walk_environment.go", "claimUnserializedReapEnvironment", "reference", "id:Put", "12f50770d608d967c3514a31cc2c9520fd8089feaa9d327fd1dd77752c45f0c6"},
		// Ruled by Paul, 2026-11-14 (replace first): Enable and
		// EnableEnvironment keep the key the bundle still names until its
		// replacement is delivered and recorded, then delete it (a bundle
		// read and a DeleteKey; no new record write). The same Put.
		{"internal/mail/walk.go", "claimUnserializedEnable", "reference", "id:Put", "d99d41b7291415473e2ee908947e1510c2485f1520b61b9a42b7e903058e1717"},
		{"internal/mail/walk_environment.go", "claimUnserializedEnableEnvironment", "reference", "id:Put", "46bfa7f374d9962703b607d533b0d051f8ab53ae340323d4416d8947c3104e23"},
		// The merge of main ada520b6d (2026-11-14), restacked on
		// fleetRecordLabelsM2WriteCensusInventory: the two units both sides
		// changed, re-digested with both sides' entries. var routeDecls
		// holds main's POST .../instances/{host}/label and this branch's
		// POST .../email/submission (with its other mail routes); var
		// linkedPolicies holds both patterns as linkedRefuse. Pattern
		// literals, no record path built from them; key-site /
		// lit:instances,lit:sidecars, as on both sides.
		{"internal/console/routedecls.go", "var routeDecls", "key-site", "lit:instances,lit:sidecars", "cb574822ee09f6e909aec7f954249960d4530de38271a67c3669dad5a4dee0b6"},
		{"internal/console/linkedpolicy.go", "var linkedPolicies", "key-site", "lit:instances,lit:sidecars", "996733748dd7ff6b462797ef7947bd491c7683799c74e0f41467f1759501ffe8"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("platform-mail-submission census: classification changed for " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("platform-mail-submission census: re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	// Task 6: new sites.
	//   - SwitchOn, SwitchOff and the app-user reap write the app sender with
	//     the same Put every mail walk uses (reference / id:Put, as Enable).
	//   - the mailer_unarmed alert lists a switched app's instance records
	//     to learn its hosts; it reads, never writes (key-site, as
	//     fleetInventory.readRecords).
	//   - submissionServeDoors is a list of route patterns, one of which
	//     names .../instances/...; a literal, no store access (key-site, as
	//     routeDecls).
	// Task 6 review (Fable P2-5 and P3s) re-digested three of them, the
	// same writes and reads: SwitchOn carries the reap mark only while
	// Provisioned is nil; the reap also waits out an unrecorded day; and
	// switchedRecordHosts records each host's account, so a fleet box fires
	// only for its own account's apps.
	// Ruled by Paul, 2026-11-14 (P2-3): SwitchOn and SwitchOff are reordered
	// so every bundle keeps a working channel (switch-on: the From first,
	// the switch, then the five out; switch-off: SMTP delivered first, the
	// switch, then the From out). The same Puts of the app sender.
	entries = append(entries,
		censusEntry{"internal/mail/submission.go", "claimUnserializedSwitchOn", "reference", "id:Put", "9a51854db684923d987663cca49b0b0dafe0c52c57f809e5b1f0cab2c2cd6cc7"},
		censusEntry{"internal/mail/submission.go", "claimUnserializedSwitchOff", "reference", "id:Put", "fb3b0cf11f4846eb60aefd09130b0cf0f7e243d79178f1b80446b13d312ae0c8"},
		// Ruled by Paul, 2026-11-14 (SMTP settings out before the user is
		// deleted): the reap makes the default bundle a switched app's
		// (writeMailFromIn, a config write, not a record) before it deletes
		// the app-level user. The same Put of the app sender.
		censusEntry{"internal/mail/sweep.go", "claimUnserializedReapAppUserAfterSubmission", "reference", "id:Put", "25746696611d8f251f6f416de271aae8adc0ed23adecf21e66bb1c044470e0df"},
		censusEntry{"internal/console/alertsignals.go", "engineReads.switchedRecordHosts", "key-site", "key:RecordsPrefix", "9d474c76f8e5326bb99c79b03fd4677adbec77564172a66d1b4a625d2e33e294"},
		// Fable P3 and P2-8 (2026-11-14): the reap runs again while an
		// app-level user exists, whatever the reap mark says (the same
		// Put); and the mailer's arm probe reads one key under the
		// instance-record pattern, absent by design: a literal, a read,
		// never a write (key-site, as submissionServeDoors).
		censusEntry{"internal/mailer/send.go", "const armProbeKey", "key-site", "lit:instances", "ede492afb7ee182babb8c67b06796f803f4df54e99e3b680d368c775328f7354"},
		censusEntry{"internal/console/submissiongate.go", "var submissionServeDoors", "key-site", "lit:instances", "072f05e9822cafc73b07ad5863617b9a5db348362b2e747a3ef71b6e665d134b"},
	)
	return entries
}
