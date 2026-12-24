package configbuilder

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/config"
)

// webRoundTripAllow lists config fields the web builder intentionally does NOT
// declare in web/configbuilder/src/api/types.ts; they round-trip via the
// TypeScript index signatures (`[k: string]: unknown`) on those interfaces and
// are reachable in the TUI's generic editor. Keyed by Go struct name. The
// AdvancedFields set (protocol knobs / device flags) is folded in too.
//
// Adding a field to a config struct WITHOUT giving it a typed entry in types.ts
// (a bespoke web editor) must be a deliberate choice recorded here.
var webRoundTripAllow = map[string][]string{
	// Rarely-tuned SDR watchdog interval + the autotune enable flag; the web
	// SDR section doesn't render a bespoke editor for either (they round-trip
	// via the SDRConfig index signature). Editable in the TUI and raw YAML.
	// ClockCorrection (issue #1438) is the same kind of switch: on unless
	// set false, and there is nothing to tune.
	"SDRConfig": {"WatchdogIntervalMs", "Autotune", "CarrierOffsetWarnHz", "InputSampleRate", "ClockCorrection"},

	// The LoRa section round-trips through the web Config Builder's generic
	// index-signature editor; a bespoke typed editor in types.ts is a
	// follow-up. The fields remain fully editable in the TUI and via raw YAML.
	// Every field under Config.LoRa round-trips with it, so the LoRa structs
	// list all their fields (Serial, Channels and Label used to pass only on
	// namesakes in other interfaces).
	"Config":               {"LoRa"},
	"LoRaConfig":           {"Channels"},
	"LoRaChannelConfig":    {"Serial", "CenterHz", "Bandwidth", "Oversample", "SubChannels", "LoRaWANKeys"},
	"LoRaSubChannelConfig": {"Label", "OffsetHz", "SpreadingFactor", "SyncWord", "LowDataRateOptimize"},
	"LoRaWANKeyConfig":     {"DevAddr", "NwkSKey", "AppSKey"},

	// Per-system P25 site name catalogue (issue #698). Optional
	// presentation metadata surfaced via GET /api/v1/sites; it round-trips
	// through the SystemConfig index signature and the whole Sites array
	// (each a SiteConfig) is preserved as unknown JSON. Editable in the TUI
	// and raw YAML; a bespoke web editor is a follow-up.
	"SystemConfig": {"Sites", "MotorolaCustomBandPlan"},
	"SiteConfig":   {"RFSS", "Site", "Name"},

	// VHF/UHF (OBT) SmartNet custom band plan: base/spacing/offset for a
	// system whose channel→frequency mapping is not a fixed 800/900 formula.
	// Round-trips through the SystemConfig index signature alongside the
	// MotorolaBandPlan string (both edited via Advanced JSON / the TUI);
	// the FieldMeta registry supplies labels/help. A bespoke web editor is a
	// follow-up.
	"MotorolaCustomBandPlanConfig": {"BaseHz", "HighHz", "SpacingHz", "Offset"},

	// Research/offline cryptolab crypto-frame capture path, and cross-site
	// duplicate-recording suppression (recordings.dedup) — both round-trip via
	// the RecordingsConfig index signature; editable in the TUI, raw YAML, and
	// the web builder's generic editor. A bespoke web editor is a follow-up.
	// Analog-FM voice audio knobs (recordings.fm_deemphasis /
	// fm_audio_lowpass_hz / fm_audio_highpass_hz / fm_channel_bandwidth_hz,
	// issue #1184, and fm_trunk_squelch, issue #1408) round-trip through the
	// RecordingsConfig index signature; the
	// FieldMeta registry supplies their label/help/options to the TUI and the
	// web builder's generic editor. A bespoke typed web editor is a follow-up.
	"RecordingsConfig": {"CryptoCapturePath", "Dedup", "FilenameTemplate", "PathTemplate", "FMDeEmphasis", "FMAudioLowpassHz", "FMAudioHighpassHz", "FMChannelBandwidthHz", "FMTrunkSquelch"},
	"DedupConfig":      {"Enabled", "WindowSeconds"},

	// Event-driven raw-IQ auto-record (baseband.auto_record) — a debug/research
	// capture hook. Round-trips through the BasebandConfig index signature;
	// editable in the TUI and raw YAML. A bespoke web editor is a follow-up.
	"BasebandConfig": {"AutoRecord", "VoiceIQDebug"},
	"BasebandAutoRecordConfig": {
		"Enabled", "Dir", "Format", "Seconds", "Cooldown",
		"OnConcurrentCalls", "OnNoVoiceDevice", "OnEncrypted", "OnEmergency",
		"OnCCSyncLoss", "OnVoiceGrant", "Decimate", "Tap",
	},
	// Per-call voice-channel IQ debug captures (baseband.voice_iq_debug) —
	// same debug/research posture as auto_record: round-trips through the
	// BasebandConfig index signature; editable in the TUI and raw YAML.
	"VoiceIQDebugConfig": {"Enabled", "Dir", "Format", "MaxMB"},
}

// TestConfigSchemaCoveredByWebBuilder fails when a config.Config field has no
// counterpart in the web builder's TypeScript schema (types.ts) and is not on
// the round-trip allow-list — i.e. a config change that the web Config Builder
// would silently drop on save/load.
func TestConfigSchemaCoveredByWebBuilder(t *testing.T) {
	ifaces := webInterfaces(readWebTypes(t))

	allow := mergedWebAllow()
	fields := collectConfigStructFields()

	var missing []string
	for structName, fnames := range fields {
		body, haveIface := ifaces[webInterfaceName(structName, ifaces)]
		for fname := range fnames {
			if allow[structName] != nil && allow[structName][fname] {
				continue
			}
			// The field must be declared in ITS OWN struct's interface. A
			// match anywhere in the file let a field pass on a namesake in
			// another interface: SystemConfig.ScanMode passed on
			// ScannerConfig.ScanMode before the web builder declared it
			// (issue #1476), and RecordingsConfig.Format and
			// BasebandRecordConfig.Format passed on the SDR interfaces' Format.
			if !haveIface {
				missing = append(missing, structName+"."+fname+" (no interface "+structName+" in types.ts)")
				continue
			}
			if !typesDeclaresField(body, fname) {
				missing = append(missing, structName+"."+fname)
			}
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("config fields missing from web builder types.ts (add a typed field + editor, or allow-list as index-signature round-trip):\n  %s",
			strings.Join(missing, "\n  "))
	}
}

// mergedWebAllow folds AdvancedFields into webRoundTripAllow.
func mergedWebAllow() map[string]map[string]bool {
	out := map[string]map[string]bool{}
	add := func(s, f string) {
		if out[s] == nil {
			out[s] = map[string]bool{}
		}
		out[s][f] = true
	}
	for s, fs := range AdvancedFields {
		for _, f := range fs {
			add(s, f)
		}
	}
	for s, fs := range webRoundTripAllow {
		for _, f := range fs {
			add(s, f)
		}
	}
	return out
}

// collectConfigStructFields walks every config-package struct reachable from
// config.Config and returns structName -> set of exported field names.
func collectConfigStructFields() map[string]map[string]bool {
	out := map[string]map[string]bool{}
	seen := map[reflect.Type]bool{}
	var walk func(t reflect.Type)
	walk = func(t reflect.Type) {
		for t.Kind() == reflect.Ptr || t.Kind() == reflect.Slice ||
			t.Kind() == reflect.Array || t.Kind() == reflect.Map {
			t = t.Elem()
		}
		if t.Kind() != reflect.Struct {
			return
		}
		// Only descend into config-package structs (skip stdlib/foreign types).
		if !strings.HasSuffix(t.PkgPath(), "internal/config") {
			return
		}
		if seen[t] {
			return
		}
		seen[t] = true
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			if out[t.Name()] == nil {
				out[t.Name()] = map[string]bool{}
			}
			out[t.Name()][f.Name] = true
			walk(f.Type)
		}
	}
	walk(reflect.TypeOf(config.Config{}))
	return out
}

var fieldDeclCache = map[string]*regexp.Regexp{}

// typesDeclaresField reports whether types.ts declares a property with the
// given Go field name (e.g. `Foo:` or `Foo?:` at the start of an indented
// line). Config field names are unique enough that presence anywhere is a
// sufficient coverage signal.
// webInterfaceAlias names the types.ts interface of a Go config struct whose
// interface is not called the same, with or without its "Config" suffix.
var webInterfaceAlias = map[string]string{
	"Config":                "GTConfig",
	"ToneProfileToneConfig": "ToneOutToneConfig",
}

// webInterfaceName is the types.ts interface a Go config struct maps to: an
// alias, the same name, or the name without its "Config" suffix
// (EncryptionKeyConfig -> EncryptionKey). It returns the struct's own name
// when none of those exists, which the caller then reports as missing.
func webInterfaceName(structName string, ifaces map[string]string) string {
	if a, ok := webInterfaceAlias[structName]; ok {
		return a
	}
	if _, ok := ifaces[structName]; ok {
		return structName
	}
	if trimmed := strings.TrimSuffix(structName, "Config"); trimmed != structName {
		if _, ok := ifaces[trimmed]; ok {
			return trimmed
		}
	}
	return structName
}

var webInterfaceDecl = regexp.MustCompile(`(?m)^export interface (\w+) \{`)

// webInterfaces splits types.ts into its exported interfaces: name -> body
// (the text between the opening brace and the closing brace at the start of
// a line).
func webInterfaces(src string) map[string]string {
	out := map[string]string{}
	for _, m := range webInterfaceDecl.FindAllStringSubmatchIndex(src, -1) {
		rest := src[m[1]:]
		end := strings.Index(rest, "\n}")
		if end < 0 {
			end = len(rest)
		}
		out[src[m[2]:m[3]]] = rest[:end]
	}
	return out
}

func typesDeclaresField(src, field string) bool {
	re := fieldDeclCache[field]
	if re == nil {
		re = regexp.MustCompile(`(?m)^\s*` + regexp.QuoteMeta(field) + `\??:`)
		fieldDeclCache[field] = re
	}
	return re.MatchString(src)
}

func readWebTypes(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	// internal/configbuilder/ -> repo root is ../../
	p := filepath.Join(filepath.Dir(thisFile), "..", "..",
		"web", "configbuilder", "src", "api", "types.ts")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read web types.ts (%s): %v", p, err)
	}
	return string(b)
}
