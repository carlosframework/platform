package host

import "github.com/carlosframework/platform/internal/hostfiles"

type zzEmbeddedPublisher struct{ *hostfiles.Publisher }
type zzEmbeddedPrepared struct{ *hostfiles.Prepared }

func zzEmbeddedLocal() {
	_ = struct{ *hostfiles.Publisher }{}
}

func zzEmbeddedSignature(in struct {
	*hostfiles.Publisher
}) (out struct {
	*hostfiles.Prepared
}) {
	return
}
