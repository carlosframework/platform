package lease

import "testing"

func TestStagingObjectURL(t *testing.T) {
	cases := []struct {
		name, endpoint, bucket, key, want string
	}{
		{"virtual-hosted", "", "data-uk", "moves/h/op/a b+c", "https://data-uk.s3.eu-west-2.amazonaws.com/moves/h/op/a%20b%2Bc"},
		{"dotted bucket goes path-style", "", "data.uk", "k", "https://s3.eu-west-2.amazonaws.com/data.uk/k"},
		{"endpoint override is path-style", "https://store.example:9000", "data-uk", "a/é", "https://store.example:9000/data-uk/a/%C3%A9"},
	}
	for _, c := range cases {
		m := &StagingMirror{endpoint: c.endpoint, region: "eu-west-2"}
		u, err := m.objectURL(c.bucket, c.key)
		if err != nil || u.String() != c.want {
			t.Errorf("%s: got %v %v, want %s", c.name, u, err, c.want)
		}
	}
}
