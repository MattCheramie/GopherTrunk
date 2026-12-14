package config

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// recordings.fm_trunk_squelch (issue #1408) reads as a tri-state: absent
// stays unset (the carrier squelch is on), both values survive a round trip,
// and the strict decode knows the key.
func TestRecordingsFMTrunkSquelchYAML(t *testing.T) {
	for _, tc := range []struct {
		yaml string
		want *bool
	}{
		{"recordings:\n  dir: rec\n", nil},
		{"recordings:\n  dir: rec\n  fm_trunk_squelch: true\n", ptrBool(true)},
		{"recordings:\n  dir: rec\n  fm_trunk_squelch: false\n", ptrBool(false)},
	} {
		if unknown := UnknownKeys([]byte(tc.yaml)); len(unknown) != 0 {
			t.Errorf("%q: strict decode reports unknown keys: %+v", tc.yaml, unknown)
		}
		var cfg Config
		if err := yaml.Unmarshal([]byte(tc.yaml), &cfg); err != nil {
			t.Fatalf("%q: %v", tc.yaml, err)
		}
		got := cfg.Recordings.FMTrunkSquelch
		switch {
		case tc.want == nil && got != nil:
			t.Errorf("%q: fm_trunk_squelch = %v, want unset", tc.yaml, *got)
		case tc.want != nil && (got == nil || *got != *tc.want):
			t.Errorf("%q: fm_trunk_squelch = %v, want %v", tc.yaml, got, *tc.want)
		}
		out, err := yaml.Marshal(cfg.Recordings)
		if err != nil {
			t.Fatal(err)
		}
		if has := strings.Contains(string(out), "fm_trunk_squelch"); has != (tc.want != nil) {
			t.Errorf("%q: marshalled recordings mention fm_trunk_squelch = %v, want %v", tc.yaml, has, tc.want != nil)
		}
	}
}
