package managedboot

import (
	"bytes"
	"encoding/json"
	"io"
)

// EncodeScrubbedBootInput is BootInputPath's bytes once the trade has
// committed: the same canonical LaunchInput with the token removed. Every
// later boot reads this form; nothing after the commit needs the token.
func EncodeScrubbedBootInput(in LaunchInput) ([]byte, error) {
	in.Token = ""
	if err := validScrubbed(in); err != nil {
		return nil, err
	}
	b, err := encodeLaunchInput(in)
	if err != nil {
		return nil, errInvalid
	}
	return append(b, '\n'), nil
}

// DecodeBootInput reads BootInputPath on any boot: the rendered input
// (DecodeLaunchInput's rules) or its scrubbed form, which is the same
// canonical encoding with an empty token. scrubbed reports the latter.
func DecodeBootInput(b []byte) (in LaunchInput, scrubbed bool, err error) {
	if in, err = DecodeLaunchInput(b); err == nil {
		return in, false, nil
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if dec.Decode(&in) != nil {
		return LaunchInput{}, false, errInvalid
	}
	var extra any
	if dec.Decode(&extra) != io.EOF {
		return LaunchInput{}, false, errInvalid
	}
	if in.Token != "" {
		return LaunchInput{}, false, errInvalid
	}
	if err = validScrubbed(in); err != nil {
		return LaunchInput{}, false, err
	}
	canonical, err := encodeLaunchInput(in)
	if err != nil || !bytes.Equal(canonical, bytes.TrimSuffix(b, []byte("\n"))) {
		return LaunchInput{}, false, errInvalid
	}
	return in, true, nil
}

// validScrubbed is LaunchInput.Validate for an input whose token is gone.
func validScrubbed(in LaunchInput) error {
	if in.Token != "" {
		return errInvalid
	}
	in.Token = "0000000000000000000000000000000000000000000000000000000000000000"
	return in.Validate()
}
