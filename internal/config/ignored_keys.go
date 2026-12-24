package config

import (
	"fmt"
	"strings"
)

// IgnoredP25Phase2Keys returns the YAML names of the
// p25_phase2_{trellis,rs,interleave,scrambler}_mode keys this system sets,
// in that order. Those keys switched the stages of the old P25 Phase 2
// working-model framing, which has been removed: the air format's channel
// coding is fixed and no decoder reads them. A value of only whitespace
// counts as unset.
func (s SystemConfig) IgnoredP25Phase2Keys() []string {
	var out []string
	for _, k := range []struct{ name, value string }{
		{"p25_phase2_trellis_mode", s.P25Phase2TrellisMode},
		{"p25_phase2_rs_mode", s.P25Phase2RSMode},
		{"p25_phase2_interleave_mode", s.P25Phase2InterleaveMode},
		{"p25_phase2_scrambler_mode", s.P25Phase2ScramblerMode},
	} {
		if strings.TrimSpace(k.value) != "" {
			out = append(out, k.name)
		}
	}
	return out
}

// IgnoredSettingWarnings returns one operator-facing sentence, without a
// "config" prefix, for each trunking system that sets a key the config
// still accepts but no decoder reads. Unlike an unknown key (UnknownKeys)
// such a key loads cleanly, so nothing else would tell the operator that
// changing it does nothing. Empty when no system sets one.
func IgnoredSettingWarnings(cfg Config) []string {
	var out []string
	for i, sys := range cfg.Trunking.Systems {
		keys := sys.IgnoredP25Phase2Keys()
		if len(keys) == 0 {
			continue
		}
		where := fmt.Sprintf("trunking system %q", sys.Name)
		if sys.Name == "" {
			where = fmt.Sprintf("trunking.systems[%d]", i)
		}
		verb, pronoun := "is", "it"
		if len(keys) > 1 {
			verb, pronoun = "are", "them"
		}
		out = append(out, fmt.Sprintf(
			"%s: %s %s ignored (no decoder reads %s: the old P25 Phase 2 framing these switched was removed, and the air format's channel coding is fixed) and can be removed",
			where, strings.Join(keys, ", "), verb, pronoun))
	}
	return out
}
