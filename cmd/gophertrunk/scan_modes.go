package main

import (
	"sort"

	"github.com/MattCheramie/GopherTrunk/internal/config"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// scanModesBySystem collects the systems that set their own scan mode
// (trunking.systems[].scan_mode, issue #1476) for the engine, by system
// name. A system with no value is left out and uses scanner.scan_mode;
// nil when no system has one.
func scanModesBySystem(systems []config.SystemConfig) map[string]trunking.ScanMode {
	var out map[string]trunking.ScanMode
	for _, s := range systems {
		if s.ScanMode == "" {
			continue // uses scanner.scan_mode
		}
		if out == nil {
			out = make(map[string]trunking.ScanMode)
		}
		out[s.Name] = trunking.ParseScanMode(s.ScanMode)
	}
	return out
}

// sameScanModes reports whether two per-system scan mode maps hold the
// same systems with the same modes.
func sameScanModes(a, b map[string]trunking.ScanMode) bool {
	if len(a) != len(b) {
		return false
	}
	for name, m := range a {
		if other, ok := b[name]; !ok || other != m {
			return false
		}
	}
	return true
}

// scanModeStrings renders a per-system scan mode map for the API and the
// log ("all" / "list" by system name); nil for an empty map.
func scanModeStrings(modes map[string]trunking.ScanMode) map[string]string {
	if len(modes) == 0 {
		return nil
	}
	out := make(map[string]string, len(modes))
	for name, m := range modes {
		out[name] = m.String()
	}
	return out
}

// scanModeLogList renders the map as "name=mode" pairs in name order, so
// the startup line reads the same on every run.
func scanModeLogList(modes map[string]trunking.ScanMode) []string {
	names := make([]string, 0, len(modes))
	for name := range modes {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]string, 0, len(names))
	for _, name := range names {
		out = append(out, name+"="+modes[name].String())
	}
	return out
}
