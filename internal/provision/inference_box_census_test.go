package provision

// inferenceBoxWriteCensusInventory is the record-write census after the
// inference gateway's box plan (plan 3, platform inference design §5.1),
// layered on overlapSizeRefusal892WriteCensusInventory.
//
// Three key-sites are re-digested, class and kinds unchanged
// (lit:instances, the same literal path each already named); no record
// write is added:
//   - bootstrapWithGroup stages two more directories,
//     /etc/carlos-inference (0750) and /var/lib/carlos-inference (0700),
//     and writes sysusers.d from sysusersConf, which gains the
//     carlos-inference user line;
//   - tmpfilesConf gains the two lines for those directories;
//   - claimBoundTemplate's InaccessiblePaths= line gains
//     -/etc/carlos-inference -/var/lib/carlos-inference
//     -/run/carlos-inference.
//
// Three sites are new, all nonrecord. The gateway writes one object of its
// own to the deployment bucket, its heartbeat at
// control/inference-ack/<box label>.json (§7.2): unsigned, display only,
// never a record key and never under instances/ or sidecars/.
//   - authority.Reader.writeHeartbeat Puts it (create-only, then ifMatch
//     on the ETag it last wrote; one re-read on a conflict).
//   - authority.Bucket is the interface that Put is called through.
//   - inferencebox's deployBucket.Put is the production Bucket over the
//     deployment store's own Put, mapping release.ErrCASConflict to
//     authority.ErrConflict.
func inferenceBoxWriteCensusInventory() []censusEntry {
	entries := append([]censusEntry(nil), overlapSizeRefusal892WriteCensusInventory()...)
	repins := []censusEntry{
		{"internal/host/bootstrap.go", "bootstrapWithGroup", "key-site", "lit:instances", "965c24e402fa19cb0c3e92032ffaf4eaf7b3e7a514d8c5085b8b49e2bdc9f04f"},
		{"internal/host/bootstrap.go", "const tmpfilesConf", "key-site", "lit:instances", "13b401b67e5187cccb372883f94191d40d2b13f8cb3f7ff140108c553089e703"},
		{"internal/host/claimunit_template.go", "const claimBoundTemplate", "key-site", "lit:instances", "9cdf0f63c37bea26596961b3306fa6dcb8035c67d24ea04cdc7cbd8ec5051c22"},
	}
	for _, r := range repins {
		found := false
		for i, e := range entries {
			if e.File == r.File && e.Unit == r.Unit {
				if e.Class != r.Class || e.Kinds != r.Kinds {
					panic("inference-box census: classification changed for " + r.File + ":" + r.Unit)
				}
				entries[i], found = r, true
			}
		}
		if !found {
			panic("inference-box census: re-pin of an unlisted unit " + r.File + ":" + r.Unit)
		}
	}
	entries = append(entries,
		censusEntry{"internal/inference/authority/heartbeat.go", "Reader.writeHeartbeat", "nonrecord", "sel:Put", "9705f216e36869564d749f8574dd6a310b4b4f967d1963fbdedc53e266345436"},
		censusEntry{"internal/inference/authority/reader.go", "type Bucket", "nonrecord", "id:Put", "429770dc8f0d12efea8734eae2f5711bbada51523a2b6621bc9ff3d4f2b7c774"},
		censusEntry{"internal/inferencebox/serve.go", "deployBucket.Put", "nonrecord", "def:Put,sel:Put", "7a5a17bb71827c12330ead0ac3b493e84a893cd67f2325b05d084a30d6a9b409"},
	)
	return entries
}
