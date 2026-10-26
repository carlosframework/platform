package console

import (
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
	s.Client = awss3.New(s.Client.Options(), func(o *awss3.Options) {
		o.HTTPClient = perf.TimeDoer(o.HTTPClient, "s3", rec)
	})
	return s
}
