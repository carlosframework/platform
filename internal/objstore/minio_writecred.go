package objstore

// minioObjectDenies are the object actions MinIO's rendering of a write
// scope denies by name, everywhere: every read, delete, tag, retention,
// legal hold, restore and replication action on an object, as action
// families. MinIO's STS refuses a session policy with NotAction (it cannot
// marshal the empty action set that leaves), refuses an action name it does
// not know, and accepts a wildcard only when it matches one it does, so the
// AWS rendering cannot be used there and each family here is one MinIO
// accepts.
//
// What this leaves undenied by name is what MinIO has no action for, so a
// MinIO server cannot be asked for it: the AWS-only object actions
// (s3:PutObjectAcl, s3:PutObjectAnnotation, s3:ListObjectAnnotations,
// s3:UpdateObjectEncryption, s3:ObjectOwnerOverrideToBucketOwner,
// s3:InitiateReplication and any S3 adds). That is why this is MinIO's
// rendering and never AWS's: AWS gets awsWriteSessionPolicy's NotAction.
var minioObjectDenies = []string{
	"s3:Get*", "s3:Delete*", "s3:Replicate*", "s3:Restore*", "s3:Bypass*",
	"s3:PutObjectV*", "s3:PutObjectR*", "s3:PutObjectL*", "s3:PutObjectT*",
}

// minioWriteSessionPolicy is MinIO's rendering of a write credential's
// scope (spec §3, §6): scopeStatements, with minioObjectDenies denied on
// every object. MinIO's AssumeRole, signed with a MinIO user's key, takes
// it as the session policy and grants the intersection of the user's
// policy and it, as GetFederationToken does on AWS. The MinIO contract
// (TestWriteCredentialContractMinio) runs this document on a real MinIO;
// a MinIO provisioner's MintSession would send it. This build has none:
// a store at an S3-compatible endpoint is refused write credentials
// (ErrWriteCredentialsUnsupported).
func minioWriteSessionPolicy(w WriteScope) string {
	return marshalSessionDocument(w.scopeStatements(
		sessionStatement{Effect: "Deny", Action: minioObjectDenies, Resource: "arn:aws:s3:::*"},
	)...)
}
