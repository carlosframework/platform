package console

import (
	"github.com/aws/aws-sdk-go-v2/service/iam"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/carlosframework/platform/internal/perf"
	"github.com/carlosframework/platform/internal/release"
)

// TimeS3Store makes every HTTP request s's S3 client sends one "s3"
// span and one count on the console request whose context it carries,
// or one background count in rec when no measured request owns it.
// s is changed in place and returned.
//
// The timing sits on the client's HTTP doer, not around the Store, on
// purpose: callers type-assert the store for optional interfaces
// (release.AppMutationRunner, ModLister, SizeLister, the stamp check in
// release.VersionCandidates), and a wrapper would change those answers.
// Swapping the client changes no method set and sends no request.
func TimeS3Store(s *release.S3Store, rec *perf.Recorder) *release.S3Store {
	s.Client = TimeS3Client(s.Client, rec)
	return s
}

// TimeS3Client is c with its HTTP doer timed and counted as TimeS3Store's
// is: each request is one "s3" span and count on the console request whose
// context it carries, else on the job run's (jobs.go), else one background
// count in rec. It is for the S3 clients the console builds outside the
// deployment store: the tenant-bucket sizer and lister (economics and
// scan passes) and the store provisioner. c is not changed.
func TimeS3Client(c *awss3.Client, rec *perf.Recorder) *awss3.Client {
	return awss3.New(c.Options(), func(o *awss3.Options) { o.HTTPClient = TimeS3HTTP(rec)(o.HTTPClient) })
}

// TimeS3HTTP wraps an S3 client's HTTP doer the same way, for a constructor
// that takes the wrap rather than the client (objstore.NewAWSProvisionerWith).
func TimeS3HTTP(rec *perf.Recorder) func(awss3.HTTPClient) awss3.HTTPClient {
	return func(d awss3.HTTPClient) awss3.HTTPClient { return perf.TimeDoer(d, "s3", rec) }
}

// TimeIAMHTTP is TimeS3HTTP for the store provisioner's IAM client
// (objstore.NewAWSProvisionerTimed): each request is one "iam" span and
// count, so a private-storage create's IAM calls are in the speed table and
// the over-budget warning beside its S3 ones (#1653 Step 0).
func TimeIAMHTTP(rec *perf.Recorder) func(iam.HTTPClient) iam.HTTPClient {
	return func(d iam.HTTPClient) iam.HTTPClient { return perf.TimeDoer(d, "iam", rec) }
}
