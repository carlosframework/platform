package media

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

// How far a video conversion has got. The codec overwrites one small
// object, at ProgressKey(execution), as the encode goes; the console reads
// it when an app asks after a running job. It is a hint and nothing else:
// no state, charge or cleanup is decided from it, and a job converts the
// same when it cannot be written or read.
//
// Its transfer does not travel in the Payload, which the codec decodes
// strictly: an engine image from before it would refuse every job. It has
// an environment variable of its own (ProgressEnv), which such an image
// ignores, so console and image can be updated in either order. The
// variable holds only the presigned query's own part, since the overrides
// are limited to MaxOverrideBytes: the rest follows from the result's
// transfer (ProgressTransfer).

// MaxProgressBytes is the largest progress object the console reads.
const MaxProgressBytes = 64

// Progress is the progress object.
type Progress struct {
	// Percent is how much of the video has been encoded, 0 to 99. 100 is
	// never written: the outputs are still to be uploaded, and the job's
	// state says when it is done.
	Percent int `json:"percent"`
}

// ParseProgress decodes a progress object strictly.
func ParseProgress(b []byte) (Progress, error) {
	if len(b) > MaxProgressBytes {
		return Progress{}, errors.New("progress is too large")
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	var p *Progress
	if err := dec.Decode(&p); err != nil || p == nil {
		return Progress{}, errors.New("progress does not decode")
	}
	if _, err := dec.Token(); err != io.EOF {
		return Progress{}, errors.New("progress has data after the object")
	}
	if p.Percent < 0 || p.Percent > 99 {
		return Progress{}, errors.New("progress is out of range")
	}
	return *p, nil
}

// ProgressTransfer is the progress object's PUT, whose own query
// parameters are query: beside the result, with the shared parameters.
// Unlike every other PUT of an execution it is not create-only.
func (t Transfers) ProgressTransfer(query string) Transfer {
	return Transfer{
		URL:    strings.TrimSuffix(t.Result.URL, ".json") + ".progress.json",
		Method: "PUT",
		Query:  query,
		Header: map[string]string{"Content-Type": "application/json"},
	}
}
