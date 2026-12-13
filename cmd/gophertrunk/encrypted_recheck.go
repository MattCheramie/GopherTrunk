package main

import (
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/config"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// encryptedRechecksBySystem collects trunking.systems[].encrypted_calls.
// recheck_ms for the engine, by system name (issue #1475). A system that
// leaves the key unset (0) is left out and uses the engine's default; -1
// is passed on as a negative duration, which turns the engine's memory of
// encrypted transmissions off for that system. nil when no system sets it.
func encryptedRechecksBySystem(systems []config.SystemConfig) map[string]time.Duration {
	var out map[string]time.Duration
	for _, s := range systems {
		ms := s.EncryptedCalls.RecheckMs
		if ms == 0 {
			continue // use the engine default
		}
		if out == nil {
			out = make(map[string]time.Duration)
		}
		out[s.Name] = time.Duration(ms) * time.Millisecond
	}
	return out
}

// encryptedRecheckLogList renders the systems whose encrypted-call policy
// turns calls away (metadata / ignore), with the recheck time each uses,
// for the start-up log line.
func encryptedRecheckLogList(systems []config.SystemConfig) []string {
	var out []string
	for _, s := range systems {
		mode := trunking.ParseEncryptedMode(s.EncryptedCalls.Mode)
		if mode == trunking.EncryptedFollow {
			continue
		}
		recheck := "4s (default)"
		switch ms := s.EncryptedCalls.RecheckMs; {
		case ms < 0:
			recheck = "off"
		case ms > 0:
			recheck = (time.Duration(ms) * time.Millisecond).String()
		}
		out = append(out, s.Name+"="+mode.String()+" recheck "+recheck)
	}
	return out
}
