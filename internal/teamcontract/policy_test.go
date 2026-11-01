package teamcontract

import (
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/team"
)

func finitePolicy() team.Policy {
	return team.DefaultPolicy(1_000_000_000, team.Rates{Version: 1, InputMicrosPer: 1, OutputMicrosPer: 1})
}

func TestPolicyConsumesExactlyOneJSONValue(t *testing.T) {
	wire, err := json.Marshal(finitePolicy())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := team.ParsePolicy(append(append([]byte(nil), wire...), []byte(" \n\t")...)); err != nil {
		t.Fatalf("valid policy with whitespace: %v", err)
	}
	for _, suffix := range []string{"}", "]", " {}", " null", " invalid"} {
		t.Run(suffix, func(t *testing.T) {
			input := append(append([]byte(nil), wire...), []byte(suffix)...)
			if _, err := team.ParsePolicy(input); err == nil {
				t.Fatalf("accepted bytes after policy object: %q", suffix)
			}
		})
	}
}

func TestPolicyCannotOverflowDuration(t *testing.T) {
	seconds := int64(math.MaxInt64)/int64(time.Second) + 1
	if int64(int(seconds)) != seconds {
		t.Skip("duration-overflow value does not fit this platform's int")
	}
	for name, set := range map[string]func(*team.Policy){
		"lease":   func(p *team.Policy) { p.LeaseSeconds = int(seconds) },
		"job":     func(p *team.Policy) { p.JobSeconds = int(seconds) },
		"attempt": func(p *team.Policy) { p.AttemptSeconds = int(seconds) },
	} {
		t.Run(name, func(t *testing.T) {
			p := finitePolicy()
			set(&p)
			if err := p.Validate(); err == nil {
				t.Fatal("accepted seconds that overflow time.Duration")
			}
		})
	}
}
