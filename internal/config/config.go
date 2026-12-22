package config

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/pathutil"
	"gopkg.in/yaml.v3"
)

type Config struct {
	Log            LogConfig            `yaml:"log"`
	SDR            SDRConfig            `yaml:"sdr"`
	Trunking       TrunkingConfig       `yaml:"trunking"`
	API            APIConfig            `yaml:"api"`
	Storage        StorageConfig        `yaml:"storage"`
	Recordings     RecordingsConfig     `yaml:"recordings"`
	Metrics        MetricsConfig        `yaml:"metrics"`
	Retention      RetentionConfig      `yaml:"retention"`
	ToneOut        ToneOutConfig        `yaml:"tone_out"`
	Scanner        ScannerConfig        `yaml:"scanner"`
	Audio          AudioConfig          `yaml:"audio"`
	Broadcast      BroadcastConfig      `yaml:"broadcast"`
	Alerts         AlertsConfig         `yaml:"alerts"`
	Transcription  TranscriptionConfig  `yaml:"transcription"`
	Baseband       BasebandConfig       `yaml:"baseband"`
	Paging         PagingConfig         `yaml:"paging"`
	APRS           APRSConfig           `yaml:"aprs"`
	AIS            AISConfig            `yaml:"ais"`
	DSC            DSCConfig            `yaml:"dsc"`
	MDC1200        MDC1200Config        `yaml:"mdc1200"`
	FleetSync      FleetSyncConfig      `yaml:"fleetsync"`
	ADSB           ADSBConfig           `yaml:"adsb"`
	M17            M17Config            `yaml:"m17"`
	LoRa           LoRaConfig           `yaml:"lora"`
	Web            WebConfig            `yaml:"web"`
	Display        DisplayConfig        `yaml:"display"`
	Diagnostics    DiagnosticsConfig    `yaml:"diagnostics"`
	RadioReference RadioReferenceConfig `yaml:"radioreference"`
}

// DisplayConfig controls how the daemon renders timestamps for humans. By
// default GopherTrunk historically forced UTC ("…Z") in the decoded-message
// log, the power log and the TUI, which surprises operators expecting their
// own wall-clock time. Timezone selects the location those displayed/logged
// timestamps are rendered in:
//
//   - "" or "Local" → the host's local timezone (the default)
//   - "UTC"         → UTC (the historical behaviour)
//   - any IANA name → that zone, e.g. "America/New_York", "Europe/Paris"
//
// Machine-interchange surfaces (the JSON/gRPC API, webhooks, rdioscanner
// uploads) are intentionally NOT affected — they stay UTC RFC3339 so external
// consumers parse an unambiguous instant. This only changes human-facing
// display, mirroring how SDRtrunk shows local time.
type DisplayConfig struct {
	Timezone string `yaml:"timezone"`
}

// Location resolves Timezone to a *time.Location for formatting displayed
// timestamps. An empty value or "Local" yields time.Local; "UTC" yields
// time.UTC; any other value is looked up as an IANA name. An unparseable name
// falls back to time.Local so a typo degrades to a sensible default rather than
// crashing the daemon — callers that want to warn can use LocationStrict.
func (d DisplayConfig) Location() *time.Location {
	loc, _ := d.LocationStrict()
	return loc
}

// LocationStrict is Location plus the lookup error (nil on success). On error it
// still returns time.Local so the result is always usable; the daemon logs the
// error once at startup.
func (d DisplayConfig) LocationStrict() (*time.Location, error) {
	switch strings.TrimSpace(d.Timezone) {
	case "", "Local", "local":
		return time.Local, nil
	case "UTC", "utc":
		return time.UTC, nil
	default:
		loc, err := time.LoadLocation(strings.TrimSpace(d.Timezone))
		if err != nil {
			return time.Local, err
		}
		return loc, nil
	}
}

// RadioReferenceConfig holds credentials for RadioReference.com's read-only
// SOAP web service. It is consumed by `gophertrunk hunt` to check whether a
// discovered system already exists in RadioReference before producing a
// submission package (RadioReference has no public write API, so nothing is
// ever posted — this is a read-only duplicate check). All fields are optional;
// when APIKey is empty the duplicate check is skipped and the hunt still
// exports its files. The values are also overridable by the GOPHERTRUNK_RR_KEY
// / GOPHERTRUNK_RR_USER / GOPHERTRUNK_RR_PASS environment variables and the
// hunt -rr-key flag, so the secret need not live in config.yaml.
type RadioReferenceConfig struct {
	APIKey   string `yaml:"api_key"`
	Username string `yaml:"username"`
	Password string `yaml:"password"`
}

// DiagnosticsConfig controls error-reporting verbosity. When
// VerboseErrors is true, every error surface (CLI, daemon log,
// HTTP/gRPC API) prints the full wrapped error chain plus a goroutine
// stack dump under the diagnostics banner, with no interactive prompt;
// the API also expands its error envelopes to include the banner +
// trace (which exposes host/dongle info — enable only on trusted
// networks). When false (the default) the CLI instead offers the trace
// interactively on a TTY. Overridable at runtime by the -verbose-errors
// flag and the GOPHERTRUNK_VERBOSE_ERRORS env var.
type DiagnosticsConfig struct {
	VerboseErrors bool `yaml:"verbose_errors"`

	// MemoryLimitMB sets a soft heap limit (Go runtime/debug.SetMemoryLimit)
	// so the GC keeps the resident footprint bounded instead of letting it
	// balloon under sustained high-allocation load — the mitigation for a
	// daemon being SIGKILLed by the OS memory-pressure killer / macOS jetsam
	// after a few minutes with no in-process trace (issue #492). 0 (the
	// default) auto-derives ~70% of physical RAM when that is known, or
	// leaves the runtime unbounded when it is not. The GOMEMLIMIT env var,
	// if set, always wins (the runtime applies it before this).
	MemoryLimitMB int `yaml:"memory_limit_mb"`

	// HeartbeatSeconds controls a periodic runtime health log (uptime,
	// goroutine count, heap/sys bytes). It turns a silent stop into a
	// timeline: a climbing goroutine/heap curve points at a leak, a frozen
	// heartbeat on a live process points at a hang, and the last line before
	// a cut pins the pre-kill footprint (issue #492). 0 uses the 60 s
	// default; negative disables it.
	HeartbeatSeconds int `yaml:"heartbeat_seconds"`
}

// WebConfig configures the bundled user interfaces (the embedded web SPA
// and the terminal TUI). Tabs maps a tab key (e.g. "pagers", "metrics")
// to whether it is shown in the navigation. Absent keys default to
// visible, so an empty/omitted section shows everything. Set a key to
// false to turn that tab off — operators running GopherTrunk for a single
// task can declutter the UI to just the panels they care about. Hiding a
// tab only removes it from the nav strip; the route/panel is still
// reachable directly.
type WebConfig struct {
	Tabs map[string]bool `yaml:"tabs"`
	// IDBase selects how P25/identity numbers (WACN, System ID, NAC, RFSS,
	// Site) are shown in the bundled web SPA: "hex" (the P25 field
	// convention, default) or "dec". The raw decimal values are always
	// present in the JSON API and event payloads (with *_hex strings
	// alongside); this only changes the web display. Empty/unset means "hex".
	IDBase string `yaml:"id_base"`
}

// IDBaseOrDefault returns the configured identity number base ("hex" or
// "dec"), defaulting to "hex" when unset or unrecognised. Feeds
// /api/v1/runtime so both UIs render identity numbers from one source.
func (w WebConfig) IDBaseOrDefault() string {
	if w.IDBase == "dec" {
		return "dec"
	}
	return "hex"
}

// KnownUITabs is the canonical set of navigation tab keys both UIs
// understand. The key is the web route path minus its leading slash; the
// TUI maps the same keys onto its panels via state.PanelKind.Key(). The
// web SPA owns the full set; the TUI owns only the core subset, so hiding
// a web-only tab (pagers/aprs/…) is simply a no-op there. Keep this in
// sync with web/src/App.tsx (TABS + EXTRA_TABS).
var KnownUITabs = map[string]bool{
	"dashboard":     true,
	"active":        true,
	"scanner":       true,
	"hunt":          true,
	"settings":      true,
	"systems":       true,
	"talkgroups":    true,
	"rids":          true,
	"history":       true,
	"events":        true,
	"cc":            true,
	"tones":         true,
	"pagers":        true,
	"aprs":          true,
	"ais":           true,
	"dsc":           true,
	"adsb":          true,
	"mdc1200":       true,
	"fleetsync":     true,
	"acars":         true,
	"spectrum":      true,
	"constellation": true,
	"bookmarks":     true,
	"metrics":       true,
	"devices":       true,
	"import":        true,
}

// HiddenTabs returns the sorted list of tab keys explicitly switched off
// (mapped to false). The result feeds /api/v1/runtime so both UIs can
// filter their navigation from a single source of truth.
func (w WebConfig) HiddenTabs() []string {
	var hidden []string
	for key, visible := range w.Tabs {
		if !visible {
			hidden = append(hidden, key)
		}
	}
	sort.Strings(hidden)
	return hidden
}

// BasebandConfig configures wideband IQ recording and offline replay.
// Empty == disabled. `record` taps live tuners and writes their IQ to
// WAV; `replay` mounts recorded WAVs as virtual tuners so a capture can
// be decoded offline. Replay recordings should have been made at the
// same rate as sdr.sample_rate for real-time-correct playback.
type BasebandConfig struct {
	Record []BasebandRecordConfig `yaml:"record"`
	Replay []BasebandReplayConfig `yaml:"replay"`
	// AutoRecord grabs a short slice of the control SDR's raw IQ whenever a
	// classified event fires (concurrent calls, an unserved grant, an
	// encrypted/emergency grant, or a manual API trigger). The captures are
	// self-describing (`.metadata.json` sidecar) so they drop straight into
	// `replay`/siglab — the event-driven debugging hook the operator asked for.
	AutoRecord BasebandAutoRecordConfig `yaml:"auto_record"`
	// VoiceIQDebug writes each voice call's channelised IQ (exactly the
	// stream the voice chain decodes) plus a self-describing metadata
	// sidecar to per-call files — the voice half of the "diagnostic
	// container" workflow (pair with auto_record.on_voice_grant for the
	// control-channel half). Off by default; heavy on disk when the voice
	// taps run at a full SDR rate rather than a channelised 48 kHz.
	VoiceIQDebug VoiceIQDebugConfig `yaml:"voice_iq_debug"`
}

// VoiceIQDebugConfig configures per-call voice-channel IQ debug captures.
type VoiceIQDebugConfig struct {
	// Enabled turns the per-call voice IQ tee on. When false: zero cost.
	Enabled bool `yaml:"enabled"`
	// Dir is the directory per-call captures (and their metadata sidecars)
	// are written into. Required when Enabled.
	Dir string `yaml:"dir"`
	// Format is the on-disk container: "cs16" (default, headerless raw IQ),
	// "wav" (RIFF/WAVE wrapper — opens directly in Audacity/analysis tools),
	// or "flac" (lossless ~30–50% smaller). All wrap the same 16-bit I/Q body,
	// so the capture stays replayable. Parsed by siglab.ParseSampleFormat.
	Format string `yaml:"format"`
	// MaxMB caps one call's capture size in megabytes; the capture stops
	// (and the sidecar notes truncation) when reached, so a stuck call or a
	// full-SDR-rate tap cannot fill the disk. 0 defaults to 512 MB.
	MaxMB int `yaml:"max_mb"`
}

// BasebandAutoRecordConfig configures event-triggered raw-IQ capture of the
// control SDR. Empty/disabled == off (zero cost). Files land in Dir named
// `<system>_<UTC>_<reason>_<freqHz>_<rateHz>.<ext>` so the capture time and
// trigger are obvious from the filename alone.
type BasebandAutoRecordConfig struct {
	// Enabled turns the whole feature on. When false every trigger is a no-op.
	Enabled bool `yaml:"enabled"`
	// Dir is the directory triggered captures (and their metadata sidecars)
	// are written into. Required when Enabled.
	Dir string `yaml:"dir"`
	// Format is the on-disk sample format / container: "cs16" (default), "f32"
	// (GNU Radio cfile), "u8" (rtl_sdr native), "wav" (RIFF/WAVE wrapper over
	// the 16-bit body — opens directly in Audacity/analysis tools), or "flac"
	// (lossless ~30–50% smaller). Parsed by siglab.ParseSampleFormat.
	Format string `yaml:"format"`
	// Seconds is the length of each triggered capture. Required when Enabled.
	Seconds int `yaml:"seconds"`
	// Cooldown is a Go duration string ("10s") — the minimum gap between two
	// automatic triggers, so a burst of grants doesn't spawn a capture storm.
	// Empty defaults to 10s. The manual API trigger bypasses the cooldown.
	Cooldown string `yaml:"cooldown"`
	// OnConcurrentCalls fires a capture when this many voice calls (or more)
	// are active on the system at once. 0 disables this trigger. This is the
	// operator's headline "record when more than one grant at the same time".
	OnConcurrentCalls int `yaml:"on_concurrent_calls"`
	// OnNoVoiceDevice fires when a grant arrives but every voice tuner is busy
	// (the "no voice device available for grant" overload moment).
	OnNoVoiceDevice bool `yaml:"on_no_voice_device"`
	// OnEncrypted fires on a grant flagged encrypted (TEA/AES/DES).
	OnEncrypted bool `yaml:"on_encrypted"`
	// OnEmergency fires on an emergency-flagged grant.
	OnEmergency bool `yaml:"on_emergency"`
	// OnVoiceGrant fires a control-channel capture on EVERY voice grant, so a
	// per-call voice-IQ debug capture (baseband.voice_iq_debug) has a paired
	// control-channel context capture — the "diagnostic container" workflow:
	// grant metadata + CC IQ + voice-channel IQ per call. Rate-limited by the
	// shared Cooldown, so a burst of grants shares one CC capture (the CC
	// context overlaps anyway).
	OnVoiceGrant bool `yaml:"on_voice_grant"`
	// OnCCSyncLoss fires when a locked control channel suddenly loses sync
	// (events.KindCCLost, which only fires after a genuine lock — never for a
	// hunt that never locked). It captures the seconds AFTER the loss, i.e. the
	// re-acquisition attempt, which is exactly the raw IQ needed to debug
	// sync-loss and slow warm-up-lock episodes. Most useful with the "ddc" tap.
	OnCCSyncLoss bool `yaml:"on_cc_sync_loss"`
	// Tap selects what IQ is captured, mirroring BasebandRecordConfig.Tap:
	//   "wideband" (default) — the control SDR's full-rate raw IQ (the historical
	//     behaviour; large files, e.g. ~50 MB per 30 s at 2.5 MS/s).
	//   "ddc" — the control decoder's narrowband digital-down-converter output
	//     (the channelised stream at the pipeline rate: 144 kHz for TETRA, ~48 kHz
	//     for the C4FM family). Orders of magnitude smaller and directly replayable
	//     with `replay -format wav` / siglab. For a same-carrier TETRA site the DDC
	//     tap holds all four voice timeslots of the control carrier — exactly the
	//     channel worth sharing when a hard-to-decode call fires a trigger.
	Tap string `yaml:"tap"`
	// Decimate is the integer software-decimation factor applied to the
	// wideband tap: the capture is anti-alias filtered and written at
	// SDR-rate / Decimate, cutting the file size (and effective bandwidth) by
	// the same factor while the metadata sidecar records the reduced rate so
	// it still replays. 0 or 1 records the full SDR rate (the default). This
	// is the remedy for a source like the USRP B210 whose hardware
	// sample-rate floor (~1 MS/s) is far above the bandwidth a single
	// narrowband channel needs — run the radio at the floor and decimate in
	// software to a manageable long capture. Only valid with the wideband tap
	// (the ddc tap is already narrowband); a value > 1 with tap: ddc is
	// rejected at config load.
	Decimate int `yaml:"decimate"`
}

// TapDDC reports whether triggered captures tap the narrowband DDC output rather
// than the wideband SDR stream. Mirrors BasebandRecordConfig.TapDDC.
func (a BasebandAutoRecordConfig) TapDDC() bool {
	return strings.EqualFold(strings.TrimSpace(a.Tap), "ddc")
}

// autoRecordDefaultCooldown is used when Cooldown is empty.
const autoRecordDefaultCooldown = 10 * time.Second

// CooldownDuration parses Cooldown, falling back to autoRecordDefaultCooldown
// on an empty string. Validate rejects a malformed value, so callers may
// ignore the error at runtime.
func (a BasebandAutoRecordConfig) CooldownDuration() (time.Duration, error) {
	s := strings.TrimSpace(a.Cooldown)
	if s == "" {
		return autoRecordDefaultCooldown, nil
	}
	return time.ParseDuration(s)
}

// BasebandRecordConfig taps one tuner's IQ to WAV recordings.
type BasebandRecordConfig struct {
	// Serial is the SDR serial whose IQ stream is recorded. It may name an
	// sdr.groups entry instead: every member then records its own file (the
	// serial is in each file name) and the group's plan is written beside
	// them so the files can be lined up by frequency.
	Serial string `yaml:"serial"`
	// Dir is the directory recordings are written into.
	Dir string `yaml:"dir"`
	// Tap selects what is recorded:
	//   "wideband" (default) — the full-rate raw SDR IQ (large files; the
	//     historical behaviour), useful for re-channelizing or wideband work.
	//   "ddc" — the narrowband digital-down-converter output (the channelized
	//     stream the decoder actually sees, at the pipeline rate: 144 kHz for
	//     TETRA, ~48 kHz for the C4FM family). Orders of magnitude smaller than
	//     wideband, and directly replayable with `replay -format wav`. This is
	//     the "record the DDC output" tap for sharing a hard-to-decode channel.
	Tap string `yaml:"tap"`
	// Format selects the recording container: "wav" (default — the canonical
	// two-channel 16-bit RIFF/WAVE, SDRtrunk-compatible) or "flac" (the
	// lossless compressed twin, typically 30–50% smaller; replays and mounts
	// back as a virtual tuner exactly like wav).
	Format string `yaml:"format"`
}

// RecordFormat returns the normalised recording container ("wav" or "flac").
func (b BasebandRecordConfig) RecordFormat() string {
	f := strings.ToLower(strings.TrimSpace(b.Format))
	if f == "" {
		return "wav"
	}
	return f
}

// TapDDC reports whether this record entry taps the narrowband DDC output
// rather than the wideband SDR stream.
func (b BasebandRecordConfig) TapDDC() bool {
	return strings.EqualFold(strings.TrimSpace(b.Tap), "ddc")
}

// BasebandReplayConfig mounts one recorded WAV as a virtual tuner.
type BasebandReplayConfig struct {
	// File is the path to the baseband WAV recording.
	File string `yaml:"file"`
	// Serial is the virtual device serial the pool reports. Empty
	// generates one.
	Serial string `yaml:"serial"`
	// Role is the pool role: control|voice|auto (empty = auto).
	Role string `yaml:"role"`
	// Loop restarts the recording on EOF so the offline tuner is a
	// continuous source. nil defaults to true.
	Loop *bool `yaml:"loop"`
}

// BroadcastConfig configures the outbound call-streaming subsystem
// (internal/broadcast): completed calls are encoded to MP3 and uploaded
// to call aggregators or pushed to a live Icecast/ShoutCast mountpoint.
// Empty == disabled; the daemon runs no broadcast manager when no feed
// is configured.
type BroadcastConfig struct {
	// MinDurationMs drops calls shorter than this from every feed
	// (squelch crackle, failed decodes). 0 streams calls of any
	// length.
	MinDurationMs int `yaml:"min_duration_ms"`
	// Workers is the number of concurrent upload goroutines. 0 uses
	// the broadcast package default.
	Workers int `yaml:"workers"`
	// Broadcastify, RdioScanner, OpenMHz, Icecast and Webhook each list
	// zero or more feeds. A feed with enabled=false is parsed but skipped.
	Broadcastify []BroadcastifyFeedConfig `yaml:"broadcastify"`
	RdioScanner  []RdioScannerFeedConfig  `yaml:"rdioscanner"`
	OpenMHz      []OpenMHzFeedConfig      `yaml:"openmhz"`
	Icecast      []IcecastFeedConfig      `yaml:"icecast"`
	Webhook      []WebhookFeedConfig      `yaml:"webhook"`
	// GrantWebhook lists zero or more push grant-webhook sinks. Each POSTs
	// one JSON object per control-channel grant as it is decoded — the push
	// form of GET /api/v1/grants (issue #915 / #268). A feed with
	// enabled=false is parsed but skipped.
	GrantWebhook []GrantWebhookFeedConfig `yaml:"grant_webhook"`
}

// BroadcastifyFeedConfig is one Broadcastify Calls upload feed.
type BroadcastifyFeedConfig struct {
	Enabled  bool     `yaml:"enabled"`
	Name     string   `yaml:"name"`
	APIKey   string   `yaml:"api_key"`
	SystemID int      `yaml:"system_id"`
	Systems  []string `yaml:"systems"` // empty = every system
}

// RdioScannerFeedConfig is one RdioScanner call-upload feed.
type RdioScannerFeedConfig struct {
	Enabled  bool     `yaml:"enabled"`
	Name     string   `yaml:"name"`
	URL      string   `yaml:"url"`
	APIKey   string   `yaml:"api_key"`
	SystemID int      `yaml:"system_id"`
	Systems  []string `yaml:"systems"`
}

// OpenMHzFeedConfig is one OpenMHz upload feed.
type OpenMHzFeedConfig struct {
	Enabled   bool     `yaml:"enabled"`
	Name      string   `yaml:"name"`
	APIKey    string   `yaml:"api_key"`
	ShortName string   `yaml:"short_name"`
	Systems   []string `yaml:"systems"`
}

// WebhookFeedConfig is one generic JSON-webhook call sink: each
// completed call is POSTed as one JSON object to URL (issue #404 / #268).
type WebhookFeedConfig struct {
	Enabled bool   `yaml:"enabled"`
	Name    string `yaml:"name"`
	URL     string `yaml:"url"`
	// AuthHeader is sent verbatim as the Authorization header (e.g.
	// "Bearer <token>"). Empty omits the header.
	AuthHeader string `yaml:"auth_header"`
	// IncludeAudio embeds the base64 MP3 in the payload. Off by default
	// keeps the webhook a lightweight metadata feed.
	IncludeAudio bool     `yaml:"include_audio"`
	Systems      []string `yaml:"systems"`
}

// GrantWebhookFeedConfig is one push grant-webhook sink: each control-channel
// grant is POSTed as one JSON object to URL as it is decoded (issue #915 /
// #268). The payload is the same GrantDTO schema GET /api/v1/grants and the
// KindGrant SSE stream publish, so a consumer reads one schema across all
// three. Unlike the per-call webhook it carries no audio — a grant is a
// control-channel event, not a recording.
type GrantWebhookFeedConfig struct {
	Enabled bool   `yaml:"enabled"`
	Name    string `yaml:"name"`
	URL     string `yaml:"url"`
	// AuthHeader is sent verbatim as the Authorization header (e.g.
	// "Bearer <token>"). Empty omits the header.
	AuthHeader string   `yaml:"auth_header"`
	Systems    []string `yaml:"systems"`
}

// IcecastFeedConfig is one live Icecast/ShoutCast feed.
type IcecastFeedConfig struct {
	Enabled    bool     `yaml:"enabled"`
	Name       string   `yaml:"name"`
	Host       string   `yaml:"host"`
	Port       int      `yaml:"port"`
	Mount      string   `yaml:"mount"`
	Username   string   `yaml:"username"`
	Password   string   `yaml:"password"`
	StreamName string   `yaml:"stream_name"`
	Systems    []string `yaml:"systems"`
}

// AudioConfig controls live audio playback to the host's speakers.
// The daemon mixes decoded PCM from the per-call composer and the
// conventional scanner into a single output stream, applied with
// software gain so volume / mute changes are instant.
//
// Disabled by default — headless servers stay silent unless
// audio.enabled is set true. Backend init failure (e.g. no audio
// device, no PulseAudio / ALSA on the host) falls back to the null
// player automatically.
type AudioConfig struct {
	// Enabled gates live playback. Default false. The recorder
	// path is unaffected: WAVs land on disk whether audio is on
	// or off.
	Enabled bool `yaml:"enabled"`
	// Device is the backend-specific output device name. Empty
	// (or "default") routes to the system default sink. "null"
	// forces the no-op backend even when Enabled=true.
	Device string `yaml:"device"`
	// SampleRate is the host playback and live-stream rate in Hz.
	// Default: recordings.sample_rate, else 8000. Live PCM is resampled
	// into it (decoded digital voice is 8 kHz, analog FM runs at
	// recordings.sample_rate), so any value plays at the right speed.
	SampleRate uint32 `yaml:"sample_rate"`
	// BufferMs is the depth of the playback queue. Default 80.
	BufferMs int `yaml:"buffer_ms"`
	// Volume is the initial software gain (0..1). Default 0.8.
	Volume float32 `yaml:"volume"`
	// Muted is the initial mute state. Default false.
	Muted bool `yaml:"muted"`
	// LiveLoudness applies a real-time envelope-follower AGC to the
	// decoded digital-voice PCM fed to the live network stream
	// (WebUI / gRPC), so live loudness tracks the loudness-normalized
	// recordings instead of arriving raw and quieter/inconsistent.
	// Default false. Note: this only touches the live stream — the
	// on-disk WAV keeps its own per-call EBU R128 normalization
	// (recordings.normalize) and is never double-processed. It is a
	// real-time approximation, not bit-exact R128 (which needs the
	// whole call), and only affects digital decoded audio; analog FM
	// loudness is shaped by the composer's own optional audio AGC.
	LiveLoudness bool `yaml:"live_loudness"`
}

// ScannerConfig controls the police-scanner subsystems: the CC hunter,
// the talkgroup scan-list mode, and the conventional FM scanner.
// Empty == defaults; the daemon stays backwards compatible with
// pre-scanner configs.
type ScannerConfig struct {
	// ScanMode is "all" (every non-locked-out grant is followed,
	// the original behavior) or "list" (only TGs with Scan=true).
	// Empty string defaults to "all". Operators can flip this at
	// runtime from the TUI via PATCH /api/v1/scanner.
	ScanMode string `yaml:"scan_mode"`
	// CCHunt configures the multi-system control-channel hunter.
	CCHunt CCHuntConfig `yaml:"cc_hunt"`
	// Conventional is the fixed-frequency analog scan list.
	Conventional []ConvChannelConfig `yaml:"conventional"`
	// ManualTuneEnabled forces construction of the conventional
	// scanner so the TUI's `f` key (or POST
	// /api/v1/scanner/manual_tune) can VFO-tune at runtime even
	// when no static channels are configured. With this set the
	// scanner steals one Voice SDR from the trunking pool
	// regardless of how many Voice SDRs are available.
	//
	// Default false; the daemon auto-detects when at least two
	// Voice SDRs are present (sum >= 2) and constructs the
	// scanner from the spare without requiring this flag. To
	// keep all Voice SDRs reserved for trunking even with a
	// spare, leave this false and the auto-detect rule still
	// holds — set ManualTuneDisabled to opt out entirely.
	ManualTuneEnabled bool `yaml:"manual_tune_enabled"`
	// ManualTuneDisabled vetoes the auto-detect rule. When true,
	// the conventional scanner is constructed only when
	// `conventional` channels are explicitly listed or
	// ManualTuneEnabled is set true.
	ManualTuneDisabled bool `yaml:"manual_tune_disabled"`
	// LOOffsetHz controls the conventional scanner's LO offset tuning
	// (issue #1184). The scanner tunes its SDR this far BELOW each channel
	// and digitally mixes the channel back to baseband, so the front end's
	// DC spur, I/Q image and (on an overloaded ADC) per-axis clipping
	// products fall outside the analog FM channel instead of whistling in
	// the audio. 0 (default) picks a clip-safe offset for the sample rate
	// automatically; > 0 pins it (Hz, at most 35% of sdr.sample_rate);
	// < 0 disables it (legacy on-channel tuning).
	LOOffsetHz int `yaml:"lo_offset_hz"`
	// PriorityInterleave enables priority scan on the conventional list:
	// after this many ordinary channels the rotation visits the next
	// channel with a `priority` set, so priority channels are sampled
	// several times per lap (a hardware scanner's priority check). 0
	// (default) = plain round robin.
	PriorityInterleave int `yaml:"priority_interleave"`
}

// CCHuntConfig tunes the hunter's dwell + exponential backoff.
type CCHuntConfig struct {
	// Enabled defaults to true when any trunked system is configured.
	// Set explicitly to false to ship without the hunter.
	Enabled bool `yaml:"enabled"`
	// DwellMs is the per-frequency wait window before declaring no
	// lock. Defaults to 3000.
	DwellMs int `yaml:"dwell_ms"`
	// BackoffMs is the initial sleep after exhausting a system's CC
	// list. Defaults to 5000. Doubles per failure up to MaxBackoffMs.
	BackoffMs int `yaml:"backoff_ms"`
	// MaxBackoffMs caps the exponential backoff. Defaults to 60000.
	MaxBackoffMs int `yaml:"max_backoff_ms"`
}

// ConvChannelConfig is one entry in the conventional scan list.
type ConvChannelConfig struct {
	Label       string  `yaml:"label"`
	FrequencyHz uint32  `yaml:"frequency_hz"`
	Mode        string  `yaml:"mode"`         // "fm" | "nfm" | "am" (#1219) | "p25" (#1239)
	SquelchDbFS float64 `yaml:"squelch_dbfs"` // in-channel power (±8 kHz); default -50; ignored for mode am; fm/nfm also need a carrier (noise_squelch)
	// SquelchCNDb is an AM channel's squelch: the carrier's
	// carrier-to-noise ratio (dB, in a ~188 Hz bin) measured from the
	// channel's own spectrum, so it does not move with gain the way a
	// dBFS threshold does. Default 12; 0 = default. Ignored for fm/nfm.
	// Issue #1219.
	SquelchCNDb float64 `yaml:"squelch_cn_db"`
	HangtimeMs  int     `yaml:"hangtime_ms"` // default 1500
	// ActivityDebounceMs is the minimum sustained above-threshold time
	// that counts as renewed activity resetting the hangtime countdown.
	// De-bounces the trailing edge so a brief blip can't hold squelch
	// open indefinitely (issue #1090). Default 50 ms; 0 = default.
	ActivityDebounceMs int `yaml:"activity_debounce_ms"`
	// SquelchHysteresisDb is the close-side level margin below
	// squelch_dbfs before a chunk counts as inactive during a call.
	// Default 3 dB; 0 = default.
	SquelchHysteresisDb float64 `yaml:"squelch_hysteresis_db"`
	// SquelchOpenMs is how long the channel must stay above its squelch
	// threshold before a call opens: activity_debounce_ms for the leading
	// edge, so a click above squelch_dbfs does not open a hangtime-length
	// call and a channel with impulsive noise can run a lower squelch.
	// 0 (default) opens on the first chunk above the threshold; at most
	// 1000. Issue #1321 follow-up.
	SquelchOpenMs int `yaml:"squelch_open_ms"`
	// NoiseSquelch is an fm / nfm channel's noise squelch: the channel
	// opens, and a call stays open, only while a carrier quiets the FM
	// discriminator, as well as clearing squelch_dbfs. Receiver noise
	// never does at any level, so a squelch_dbfs set below the noise
	// floor, or a tuner on automatic gain, no longer opens calls on an
	// empty channel. It measures a ratio, not a level, so it needs no
	// setting. Unset (default) and true turn it on; false leaves
	// squelch_dbfs as the only carrier test, for a channel listed as fm
	// to record something that is not FM. fm / nfm only. Issue #1329.
	NoiseSquelch *bool `yaml:"noise_squelch,omitempty"`
	Priority     int   `yaml:"priority"` // 1..10, 0 = unset
	// TalkgroupID pins the synthetic talkgroup ID this channel surfaces
	// under (API, call log, scan-type upload consumers such as Rdio
	// Scanner / OpenMHz / Broadcastify Calls). Unset (0) keeps the
	// positional default `0x80000000 | list-index`, which silently shifts
	// when channels are reordered/inserted/removed — set an explicit ID
	// to make talkgroup_file roster rows durable across list edits.
	// Issue #1105.
	TalkgroupID uint32 `yaml:"talkgroup_id"`
	// Gain is this channel's tuner gain on the scanner SDR, in the same
	// form as sdr.devices[].gain: "auto", or tenths of a dB ("280" = 28.0
	// dB; "28.0" also reads as 28.0 dB). Written before the channel is
	// tuned, so a mixed scan list (VHF FM, air-band AM, UHF) can give each
	// channel the gain it needs. Empty (default) runs the channel at the
	// device's own gain — and if no channel sets one, the scanner never
	// touches the gain. Issue #1239.
	Gain string `yaml:"gain"`
	// Device pins this channel to one SDR, by serial (an sdr.devices entry
	// with role: voice). Channels naming the same device form one scan list
	// on that SDR, and each SDR scans its list in parallel with the others
	// — so air-band AM, VHF FM and UHF can each have their own dongle,
	// antenna and gain. An SDR named here is taken out of the trunking
	// voice pool. Empty (default) runs the channel on the shared scanner
	// SDR, as before: the last role: voice SDR no channel names. Issue
	// #1260.
	Device string `yaml:"device"`
	// AudioGainDB is a gain in dB applied to this channel's recovered audio
	// (the recording, the live stream and broadcast uploads alike), so a
	// mixed scan list can be balanced: an air-band AM channel, an NFM
	// repeater and a P25 channel otherwise each arrive at their own level.
	// 0 (default) leaves the audio unchanged; range ±30 dB. Output is
	// clamped at full scale, so a large boost on a loud channel clips.
	// Issue #1239.
	AudioGainDB float64 `yaml:"audio_gain_db"`
	// Tone is the optional CTCSS / DCS sub-audible squelch gate.
	// Zero / "none" disables tone gating (default).
	Tone ConvToneConfig `yaml:"tone"`
	// Decoders names the data decoders to run on this channel's IQ while
	// the scanner is on it: "mdc1200" and/or "fleetsync" on an FM channel,
	// "acars" on an AM air-band channel (#1231). Decoded bursts
	// land in the same log / REST endpoint / web panel as the
	// mdc1200.channels / fleetsync.channels receivers, stamped with this
	// channel's frequency — no dedicated SDR needed. A decoder that is
	// mid-burst holds the channel so the burst is not cut off. Empty (the
	// default) runs none. Issue #1220.
	Decoders []string `yaml:"decoders"`
	// EncryptionKeys are this channel's decryption keys, the same entries
	// as trunking.systems[].encryption_keys: today an NXDN channel's
	// 15-bit scrambler keys (algorithm "scrambler", decimal key 1..32767,
	// key_id as the radios' SACCH VCALL names it). The NXDN voice chain
	// descrambles a call in-process when the VCALL's key ID matches an
	// entry. Digital modes only. Issue #1261.
	EncryptionKeys []EncryptionKeyConfig `yaml:"encryption_keys"`
	// NAC is a mode p25 channel's NAC filter, three hex digits ("293",
	// "0x293"): the scanner opens and holds the channel only while it
	// decodes a NID carrying this NAC, so another system's P25 traffic on
	// the same frequency is skipped, the P25 analogue of a CTCSS gate.
	// "F7E" / "F7F" accept any NAC but still only P25. Empty (default):
	// any carrier above the squelch opens the channel. Issue #1262.
	NAC string `yaml:"nac"`
	// P25Phase1DemodMode is a mode p25 channel's demod: "" / "c4fm"
	// (default) or "cqpsk" (aliases "lsm", "linear") for a transmitter
	// using linear simulcast modulation, as on a trunked system's
	// p25_phase1_demod_mode. Issue #1262.
	P25Phase1DemodMode string `yaml:"p25_phase1_demod_mode"`
}

// ConvToneConfig configures CTCSS / DCS gating for one conventional
// channel.
type ConvToneConfig struct {
	// Mode is "ctcss", "dcs", or "" / "none".
	Mode string `yaml:"mode"`
	// CTCSSHz is the target CTCSS frequency (50..300 Hz).
	// Required when Mode is "ctcss".
	CTCSSHz float64 `yaml:"ctcss_hz"`
	// DCSCode is the 3-digit octal DCS code. Required when
	// Mode is "dcs".
	DCSCode string `yaml:"dcs_code"`
	// DCSPolarity is the NRZ sense that opens a DCS gate: "normal"
	// (default; a radio's D023N), "inverted" (D023I) or "both"
	// (either sense; note 023 "both" also opens on 047N).
	DCSPolarity string `yaml:"dcs_polarity"`
}

type LogConfig struct {
	Level  string `yaml:"level"`
	Format string `yaml:"format"`
	// MessageLog configures the optional decoded-message log — a
	// human-readable, per-event text log of trunking activity
	// (grants, lock/loss, affiliations, patches, …), the analogue
	// of SDRtrunk's per-channel decoded message log.
	MessageLog MessageLogConfig `yaml:"message_log"`
	// PowerLog configures the optional per-channel IQ-power log. It
	// records each wideband channel's signal level, gated on decode
	// activity (so only channels actually carrying traffic appear) and,
	// by default, only when that level is below the low-power threshold —
	// the "decoding but weak signal" diagnostic.
	PowerLog PowerLogConfig `yaml:"power_log"`
	// EventLog configures the optional full event log — every bus event
	// written as one JSON line (JSONL/NDJSON), in the same envelope the
	// SSE/WS streams emit. Unlike MessageLog it captures all event kinds,
	// so a session can be recorded and replayed/inspected offline.
	EventLog EventLogConfig `yaml:"event_log"`
	// File copies the daemon's own diagnostic log (the slog lines that go
	// to stderr: composer/recorder/decoder quality and WARN lines) to a
	// rotating file as well. Those lines never reach message_log or
	// event_log, and on Windows or under the TUI stderr is easy to lose,
	// so this is the one place a support request can point to (#1242).
	File LogFileConfig `yaml:"file"`
	// VoiceDiagnostics ends every voice call with one "composer: voice call
	// diagnostics" line: the grant, what the IQ source delivered to the
	// voice chain (chunks, level, dropped chunks, the DDC tap's offset and
	// rates), the chain's decode counters and how the call ended. The last
	// 256 records are also served by GET /api/v1/diag/voice. Off by default;
	// a config reload switches it (issue #1438).
	VoiceDiagnostics bool `yaml:"voice_diagnostics"`
}

// LogFileConfig copies the daemon's diagnostic log to a file. Empty Path
// (or Enabled false) disables it. The file receives exactly what stderr
// receives, at the same level and format, and keeps receiving it while
// the in-process TUI owns the terminal.
type LogFileConfig struct {
	Enabled   bool   `yaml:"enabled"`
	Path      string `yaml:"path"`
	MaxSizeMB int    `yaml:"max_size_mb"` // default 16
}

// MessageLogConfig configures the decoded-message log. Empty Path (or
// Enabled false) disables it.
type MessageLogConfig struct {
	Enabled   bool   `yaml:"enabled"`
	Path      string `yaml:"path"`
	MaxSizeMB int    `yaml:"max_size_mb"` // default 16
}

// EventLogConfig configures the full JSONL event log. Empty Path (or
// Enabled false) disables it.
type EventLogConfig struct {
	Enabled   bool   `yaml:"enabled"`
	Path      string `yaml:"path"`
	MaxSizeMB int    `yaml:"max_size_mb"` // default 16
}

// PowerLogConfig configures the decode-activity-gated IQ-power log. Empty
// Path (or Enabled false) disables it.
type PowerLogConfig struct {
	Enabled   bool   `yaml:"enabled"`
	Path      string `yaml:"path"`
	MaxSizeMB int    `yaml:"max_size_mb"` // default 16
	// AllWindows logs every decode-active window. When false (default)
	// only low-power windows are written.
	AllWindows bool `yaml:"all_windows"`
}

type SDRConfig struct {
	// SampleRate is the IQ rate (Hz) every tuner is programmed to.
	// Default 2_400_000 (2.4 MS/s). Valid range 200_000..20_000_000; the
	// RTL2832U quantizes to its 28.4 fixed-point divisor so the streamed
	// rate may differ slightly (see Device.ActualSampleRate). Note that
	// RTL2832U hardware still caps at 3.2 MHz at the device level (the
	// resampler produces garbage above that), so rates beyond 3.2 MHz are
	// only usable with wideband sources such as soapy_remote (USRP, Lime,
	// bladeRF, …) that can stream them — an RTL dongle handed a higher
	// rate is rejected at open and skipped. This is
	// also the primary load lever on CPU-bound hosts: convert + resample
	// cost scales with it, so if the daemon logs "sdr: dropping live IQ
	// chunks; consumer can't keep up" (iq_underruns_total climbing),
	// lowering it — e.g. to 1_024_000 — roughly halves per-chunk decode
	// work. Running fewer simultaneous dongles on a weak CPU has the same
	// effect.
	SampleRate uint32 `yaml:"sample_rate"`
	// InputSampleRate, when non-zero, is the NATIVE rate (Hz) each tuner is
	// programmed to, and the daemon integer-decimates that wideband stream
	// down to SampleRate with an anti-alias filter BEFORE it reaches any
	// down-converter, demodulator, recording tap, or auto-IQ capture — a
	// systemwide pre-decimation stage. Use it when the front end must run
	// faster than you want to decode/record at: an Airspy pinned to 10 MS/s,
	// or any SDR whose useful signal is a narrow slice of a wide capture.
	// SampleRate then stays the rate everything downstream sees (the DDC bank,
	// the symbol clocks, auto_record/iqtap files, spectrum), so those files
	// are the decode rate and not multi-gigabyte native-rate captures.
	//
	// Must be an exact integer multiple of SampleRate (the decimation factor
	// M = InputSampleRate / SampleRate); a non-integer ratio is rejected at
	// config load. Zero (the default) or a value equal to SampleRate disables
	// the stage — the hardware runs at SampleRate exactly as before. The
	// anti-alias FIR is a real per-chunk cost at the native rate, so this is a
	// trade: cheaper downstream decode/recording for one wideband filter pass.
	// Applies to every source that streams complex IQ (RTL, soapy_remote,
	// ka9q, replay); the pre-combine diversity_capture tap sits below it and
	// still records the native branches.
	InputSampleRate uint32 `yaml:"input_sample_rate"`
	// Autotune enables per-dongle carrier-error tracking and digital
	// frequency correction (ported from trunk-recorder's autotune). When
	// on, the daemon watches each source's locked carrier offset (P25
	// Phase-1 control + voice), keeps a running average per device serial,
	// and shifts the channel's digital down-converter so the demodulator's
	// AFC starts close to lock. It never rewrites the dongle's hardware
	// ppm — it only logs a suggested ppm/error value you can bake into the
	// device block by hand. Off by default; harmless to leave on for
	// TCXO-equipped units (the correction simply stays near zero).
	Autotune bool `yaml:"autotune"`
	// CarrierOffsetWarnHz is the magnitude of the locked control-channel carrier
	// offset (Hz) above which the decoder logs a WARN that GT may be decoding an
	// adjacent site's stronger carrier rather than the configured frequency
	// (issue #815). Zero selects the built-in default (4000 Hz); raise it for a
	// high-drift dongle whose legitimate crystal error would otherwise trip the
	// warning. Advisory only — it never changes tuning or decode.
	CarrierOffsetWarnHz uint32 `yaml:"carrier_offset_warn_hz"`
	// ClockCorrection lets a wideband SDR's voice and signalling taps
	// follow the clock error its own control channel has measured (issue
	// #1438). An SDR whose reference is off receives every channel off
	// frequency by the same parts per million; the control channel's
	// receiver tolerates that and measures it, while a voice chain has to
	// find the carrier afresh at every key-up and gives out a few kHz off.
	// The correction is established only when the control channel's
	// carrier AND its symbol rate are off by the same ppm (a wrong
	// frequency moves the carrier alone), which needs a P25 control
	// channel on the same SDR; each tap is then moved by its channel's
	// frequency times that error. It changes no hardware setting and
	// nothing but those taps. Unset = on; set false to keep every tap on
	// its nominal frequency.
	ClockCorrection *bool          `yaml:"clock_correction,omitempty"`
	Devices         []DeviceConfig `yaml:"devices"`
	// Groups gang several role: wideband SDRs into one logical wideband
	// receiver covering more spectrum than one of them can (see
	// SDRGroupConfig and docs/sdr-groups.md). Members name their group
	// with sdr.devices[].group.
	Groups []SDRGroupConfig `yaml:"groups"`
	// RTLTCP lists remote rtl_tcp endpoints (host:port + optional
	// per-endpoint metadata) to mount as virtual tuners. Each entry
	// becomes a pool device alongside any locally-attached USB
	// dongles. Useful when the SDR hardware lives on a different
	// host from the daemon (e.g. a Raspberry Pi by the antenna +
	// a beefier machine for decode). rtl_tcp is plaintext — use it
	// on trusted networks only or through an SSH/wireguard tunnel.
	RTLTCP []RTLTCPConfig `yaml:"rtl_tcp"`
	// SoapyRemote lists remote SoapySDRServer endpoints to mount as
	// virtual tuners. SoapySDRServer (from pothosware/SoapyRemote)
	// exposes any SoapySDR-supported radio — USRP, LimeSDR, bladeRF,
	// HackRF, Airspy, RTL-SDR, SDRplay — over the network with a real
	// control plane and high bit depth (16-bit CS16 / 32-bit CF32),
	// unlike rtl_tcp's hardcoded 8-bit stream. Each entry becomes one
	// pool device. Plaintext like rtl_tcp — use on trusted networks
	// only or through an SSH/wireguard tunnel.
	SoapyRemote []SoapyRemoteConfig `yaml:"soapy_remote"`
	// Ka9qRadio lists channels from remote ka9q-radio `radiod` instances to
	// mount as virtual tuners. radiod runs fast-convolution downconverters on
	// a front end and multicasts each channel as RTP over IP; a channel in raw
	// "linear" IQ mode (output_channels=2) streams interleaved complex samples
	// GopherTrunk can demodulate directly. Each entry becomes one pool device
	// addressed by the channel's RTP SSRC. The driver discovers the channel's
	// IQ multicast group / sample rate / encoding by polling radiod's status
	// group, and resolves `.local` instance names via mDNS. Plaintext
	// multicast like rtl_tcp / soapy_remote — use on trusted LANs (issue #765).
	Ka9qRadio []Ka9qRadioConfig `yaml:"ka9q_radio"`
	// IIO lists Pluto-firmware AD936x boards (ADALM-Pluto, PlutoSky and
	// compatibles) reached through iiod, the libiio daemon running on the
	// board itself, over TCP port 30431. GopherTrunk speaks iiod's protocol
	// directly, so the host needs no SoapySDR, SoapyPlutoSDR or libiio
	// (issue #1329). Each entry becomes one pool device. Plaintext like
	// rtl_tcp — use on trusted networks only.
	IIO []IIOConfig `yaml:"iio"`
	// ESPSDR lists ESP32-family boards running ESPARGOS's ESP-SDR firmware,
	// reached over the board's USB serial port. Each becomes a pool device
	// reserved for the live views (Spectrum / waterfall, Signal Lab
	// capture): a board captures short bursts with gaps between them, so no
	// decoder, scanner or hunt takes it. The radios receive about
	// 1.85-2.95 GHz depending on the chip, plus 5.18-5.8 GHz on the
	// ESP32-C5. Not tested on hardware yet. See
	// docs/design/esp-sdr-driver.md.
	ESPSDR []ESPSDRConfig `yaml:"esp_sdr"`
	// Sidecar lists external IQ producers to mount as virtual tuners. A
	// sidecar is any process that owns a radio and writes raw IQ to a pipe or
	// socket — a UHD/RFNoC program, a GNU Radio flowgraph, a hardware-specific
	// tool with no SoapySDR support — steered by a small datagram control
	// channel. It keeps hardware and DSP that would need CGO out of
	// GopherTrunk's process while still giving it a real tuner. See
	// docs/reference/sdr-sidecar.md for the wire format.
	Sidecar []SidecarConfig `yaml:"sidecar"`
	// WatchdogIntervalMs governs the periodic USB-disconnect
	// watchdog that the SDR pool runs while the daemon is up. It
	// polls the registered drivers, surfaces serials that vanish
	// from the bus, and calls Pool.Reacquire on serials that
	// reappear so the next consumer touches a live handle instead
	// of the stale one. Zero (default) selects
	// sdr.DefaultWatchdogInterval (30 s). Negative disables the
	// watchdog entirely — useful when a host with intentionally
	// slow USB enumeration sees the periodic enumerate as a tax.
	// In-stream IQ-death recovery (ccdecoder retry loop, voice
	// Bind reacquire) is unaffected by this knob.
	WatchdogIntervalMs int `yaml:"watchdog_interval_ms"`
}

// RTLTCPConfig describes one remote rtl_tcp endpoint to expose as
// a virtual tuner. Addr is required; Serial / Role follow the same
// semantics as the local SDR devices block.
type RTLTCPConfig struct {
	// Addr is the host:port pair the rtl_tcp server is listening
	// on, e.g. "192.168.1.50:1234". Required.
	Addr string `yaml:"addr"`
	// Serial is the virtual device serial reported on the pool's
	// /api/v1/devices snapshot. Empty generates one from Addr.
	Serial string `yaml:"serial"`
	// Role hints the pool's role assignment: control|voice|auto.
	Role string `yaml:"role"`
	// PPM is the frequency-correction tuning sent to the remote on
	// open (the remote's local rtlsdr layer applies it). Optional;
	// zero matches every TCXO-equipped dongle.
	PPM int `yaml:"ppm"`
	// Gain follows the same rule as DeviceConfig.Gain — "auto" /
	// "" selects AGC, any other value parses as tenths of dB.
	Gain string `yaml:"gain"`
	// BiasTee toggles the remote dongle's 5 V bias-tee output.
	// Honoured only by servers running librtlsdr ≥ 0.7; older
	// servers silently ignore the command.
	BiasTee bool `yaml:"bias_tee"`
	// ConnectTimeoutMs caps the TCP dial in milliseconds. Zero
	// picks the driver default (3000).
	ConnectTimeoutMs int `yaml:"connect_timeout_ms"`
}

// SoapyRemoteConfig describes one remote SoapySDRServer endpoint to expose
// as a virtual tuner. Addr is required; Serial / Role / PPM / Gain / BiasTee
// follow the same semantics as the local SDR devices and rtl_tcp blocks.
type SoapyRemoteConfig struct {
	// Addr is the SoapySDRServer host:port, e.g. "192.168.1.60:55132".
	// A bare host gets the default port (55132) appended. Required.
	Addr string `yaml:"addr"`
	// Driver is the SoapySDR device key used to select the radio on the
	// server (e.g. "uhd", "lime", "bladerf", "hackrf", "airspy",
	// "rtlsdr"). Empty selects the server's first/only device.
	Driver string `yaml:"driver"`
	// Args are extra SoapySDR device kwargs passed to the remote make(),
	// as a "key=value,key2=value2" string (e.g.
	// "rx_subdev_spec=A:0,antenna=RX1" for a USRP TwinRX). They are merged
	// with Driver; an explicit "driver=" here wins over the Driver field.
	// This is server-side device selection/configuration and is distinct
	// from the top-level Serial, which is the local virtual pool name.
	Args string `yaml:"args"`
	// MasterClockHz sets the radio's master/reference clock in Hz via the
	// SoapySDR make() arg master_clock_rate. A USRP can only deliver rates
	// that are integer decimations of this clock, so setting it lets the
	// device hit an exact-divisor sample_rate instead of having UHD coerce
	// the request to the nearest achievable rate — e.g. a B210 needs
	// master_clock_rate 61_440_000 to stream 6_144_000 (÷10) cleanly, while
	// an X310's default 200 MHz clock already divides evenly into 6_250_000
	// (÷32). Zero leaves the device default. This is a convenience shorthand
	// for putting "master_clock_rate=..." in Args; an explicit value in Args
	// wins.
	MasterClockHz uint32 `yaml:"master_clock_rate"`
	// Serial is the virtual device serial reported on the pool's
	// /api/v1/devices snapshot. Empty generates one from Addr.
	Serial string `yaml:"serial"`
	// Role hints the pool's role assignment: control|voice|auto.
	Role string `yaml:"role"`
	// Format is the requested wire sample format: "CS16" (16-bit, the
	// default) or "CF32" (32-bit float). The server converts from the
	// device's native format as needed.
	Format string `yaml:"format"`
	// StreamProtocol selects the stream transport. Only "tcp" (the
	// default) is currently implemented.
	StreamProtocol string `yaml:"stream_protocol"`
	// StreamMTU sets the SoapyRemote stream endpoint MTU in bytes. It is
	// forwarded to the server's setupStream as the "remote:mtu" stream arg
	// and used to size the client's flow-control window so both ends agree.
	// This is a stream argument, distinct from the device make() kwargs in
	// Args, so it cannot be expressed there. Zero leaves SoapyRemote's
	// default (1500); raise it (e.g. 8192) on jumbo-frame / high-throughput
	// links.
	StreamMTU int `yaml:"stream_mtu"`
	// StreamWindow sets the SoapyRemote stream flow-control window in bytes.
	// It is forwarded to the server's setupStream as the "remote:window"
	// stream arg (sizing its socket buffers) and used as the client's
	// in-flight credit ceiling, advertised as window/stream_mtu sequences, so
	// both ends agree. Like StreamMTU this is a stream argument and cannot be
	// expressed in Args. Zero uses the client default (8 MiB); raise it on
	// high-latency / high-bandwidth links where a larger in-flight window
	// keeps the pipe full.
	StreamWindow int `yaml:"stream_window"`
	// PPM is the frequency-correction tuning applied on open (best-effort;
	// ignored by SoapySDR drivers without frequency-correction support).
	PPM int `yaml:"ppm"`
	// Gain follows the same rule as DeviceConfig.Gain — "auto"/"" selects
	// AGC, any other value parses as tenths of dB.
	Gain string `yaml:"gain"`
	// BiasTee toggles the remote device's bias-tee (best-effort; mapped to
	// a SoapySDR writeSetting and ignored by drivers without the knob).
	BiasTee bool `yaml:"bias_tee"`
	// ConnectTimeoutMs caps the TCP dial in milliseconds. Zero picks the
	// driver default (3000).
	ConnectTimeoutMs int `yaml:"connect_timeout_ms"`
	// Diversity selects a spatial-diversity combiner over a multi-channel RX
	// stream. "" / "none" (default) streams a single channel. "mrc" opens RX
	// channels 0 and 1 and phase-coherently combines them into one maximised-SNR
	// stream, re-estimating the branch gain from the stream and smoothing it, so
	// it suits both a shared-LO front-end (USRP B210 / AD9361, where the branch
	// phase really is a constant) and two receivers on separate daughterboards
	// with independent PLLs (a USRP X310 with two TwinRX cards), whose relative
	// phase is random at each lock and walks afterwards.
	//
	// "mrc-static" is the escape hatch: the same combine with a ONE-SHOT frozen
	// gain, for comparing against the pre-tracking behaviour on hardware where
	// the constant is genuinely constant.
	//
	// Whether the combine helps at all is reported as "coherence" in the
	// periodic MRC log line — |rho| between the branches. The calibration gate
	// scales with the estimation window, so nobody should ever need to raise a
	// gain or narrow a bandwidth just to make diversity engage; if the WARN
	// says the branches are not coherent, believe it and check the antennas —
	// or a branch whose branch_dbfs sits far below the other, which may be
	// buried under its own front-end noise floor (there, raising THAT branch's
	// gain genuinely helps). EXPERIMENTAL (issue #1062).
	Diversity string `yaml:"diversity"`
	// Antenna selects the RX antenna port per channel (SoapySDR setAntenna),
	// applied in channel order after the device opens — antenna[0] to RX
	// channel 0, antenna[1] to channel 1. This is the port selector for BOTH
	// cases: antenna: [RX1] pins a single (non-diversity) receiver's port, and
	// antenna: [RX1, RX2] assigns RX1 to channel 0 and RX2 to channel 1 under
	// diversity: mrc.
	//
	// Use this list, NOT antenna= in the args string: an antenna= there only
	// reaches the device make() and does not select the per-RX-channel antenna
	// (on e.g. SoapyUHD `antenna` is a per-channel runtime setting, so a make
	// kwarg is silently dropped, and a comma-separated multi-value can't live
	// in the flat args string anyway). Empty leaves the device default. More
	// than one entry requires diversity: mrc (only one RX channel is opened
	// otherwise).
	//
	// Antennas (plural) is the legacy spelling of this field, kept working for
	// existing configs; setting both is an error. Read the effective value via
	// EffectiveAntennas().
	Antenna  []string `yaml:"antenna"`
	Antennas []string `yaml:"antennas"`
	// DiversityCapture, when non-empty, is a path PREFIX under which the driver
	// writes a one-shot raw dump of the PRE-COMBINE per-branch IQ streams:
	// <prefix>.br0.cs16, <prefix>.br1.cs16 and a <prefix>.diversity.json
	// sidecar. Every other IQ tap in GopherTrunk sits downstream of the
	// combiner, so a capture taken anywhere else has already had one particular
	// combiner applied and cannot be replayed through a different one — this is
	// the only tap that can answer "would a different combiner have done
	// better on this signal?" offline. Requires diversity: mrc or mrc-static.
	DiversityCapture string `yaml:"diversity_capture"`
	// DiversityCaptureSeconds bounds the dump; 0 selects 5 s, max 1200. Two CS16
	// branches at 6.25 MS/s is roughly 50 MB/s, so this is deliberately short at
	// high rates — but at narrowband rates (200 kS/s is ~0.8 MB/s per branch) a
	// long capture is cheap and is what the offline combiner A/B needs. A 1 GiB
	// per-branch cap applies regardless of the configured seconds.
	DiversityCaptureSeconds int `yaml:"diversity_capture_seconds"`
	// DiversityCaptureFormat selects the per-branch container: "cs16" (default —
	// headerless int16 pairs, playable by anything) or "flac" (lossless
	// two-channel 16-bit FLAC via the shared baseband encode core, typically
	// 30-50% smaller; each branch is still independently replayable because the
	// replay FileDriver content-sniffs the fLaC marker, and the offline
	// diversity harness reads either). FLAC is bit-exact — the decoded int16
	// samples equal what the cs16 file would carry — so the branch ALIGNMENT
	// invariant is unaffected. The FLAC encode runs on the stream goroutine, so
	// it is limited to capture rates ≤ 1 MS/s (also FLAC's STREAMINFO ceiling);
	// above that the capture falls back to cs16 with a warning rather than
	// risking the very overruns it exists to diagnose.
	DiversityCaptureFormat string `yaml:"diversity_capture_format"`
	// VerboseDebug logs every control-channel RPC exchanged with this
	// SoapySDRServer — decoded call name and arguments plus a hex dump of the
	// frame — at DEBUG level. The SoapyRemote wire carries no schema, so when
	// the server reports "~SoapyRPCUnpacker: Unconsumed payload bytes N" it
	// does not say which call was mis-shaped; this trace is the other half of
	// that conversation. Off by default, and per endpoint so a multi-radio
	// config can follow one server. Needs log.level: debug to be visible.
	VerboseDebug bool `yaml:"verbose_debug"`
}

// SidecarConfig describes one external IQ producer mounted as a virtual tuner.
//
// The contract is deliberately small: the sidecar streams raw interleaved IQ
// one way, and GopherTrunk sends 5-byte tuning commands the other way. Both
// halves are documented in docs/reference/sdr-sidecar.md, and the control
// opcodes match rtl_tcp's so an existing rtl_tcp-shaped tool works unmodified.
type SidecarConfig struct {
	// Transport selects how the IQ arrives: "unix_pipe" (a FIFO path),
	// "tcp" (GopherTrunk dials the sidecar) or "udp" (GopherTrunk binds and
	// the sidecar sends datagrams). Defaults to "tcp".
	Transport string `yaml:"transport"`
	// DataAddr is the FIFO path for unix_pipe, or host:port for tcp/udp.
	// Required.
	DataAddr string `yaml:"data_addr"`
	// ControlAddr is the sidecar's UDP command socket, host:port. Empty means
	// the sidecar owns tuning: GopherTrunk's setters become no-ops, which is
	// correct for a fixed-frequency feed but means it cannot follow a
	// trunked system's voice grants.
	ControlAddr string `yaml:"control_addr"`
	// Format is the wire sample format: "cs16" (16-bit signed I/Q, default) or
	// "complex64" (32-bit float I/Q, native Go layout, no conversion cost
	// locally but twice the bytes over a network).
	Format string `yaml:"format"`
	// SampleRateHz is the rate the sidecar delivers. GopherTrunk cannot probe
	// for it, and every downstream filter is sized from it, so a wrong value
	// mis-tunes every channel. Required.
	SampleRateHz uint32 `yaml:"sample_rate_hz"`
	// FreqMinHz / FreqMaxHz declare the tuning range for the whole-device hunt
	// sweep. Both zero leaves the range unknown, and a sweep that needs one
	// must be given an explicit band.
	FreqMinHz uint32 `yaml:"freq_min_hz"`
	FreqMaxHz uint32 `yaml:"freq_max_hz"`
	// Serial is the virtual device serial the pool reports. Empty derives one
	// from the data address.
	Serial string `yaml:"serial"`
	// Role hints the pool's role assignment: "control" | "voice" | "auto".
	Role string `yaml:"role"`
	// Gain is passed to the sidecar on open: "auto"/empty for AGC, else tenths
	// of a dB. What it means is the sidecar's business.
	Gain string `yaml:"gain"`
	// ConnectTimeoutMs bounds the TCP dial and the FIFO open. Zero uses the
	// driver default (3000). A FIFO open blocks until a writer attaches, so
	// this is what keeps a sidecar that never starts from hanging the daemon.
	ConnectTimeoutMs int `yaml:"connect_timeout_ms"`
}

// parseDeviceArgs parses a SoapySDR-style "key=value,key2=value2" argument
// string into a map. Empty input yields an empty map. Whitespace around keys
// and values is trimmed and empty segments are skipped. A segment with no "="
// or an empty key is an error.
func parseDeviceArgs(s string) (map[string]string, error) {
	out := map[string]string{}
	for _, seg := range strings.Split(s, ",") {
		seg = strings.TrimSpace(seg)
		if seg == "" {
			continue
		}
		k, v, ok := strings.Cut(seg, "=")
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if !ok || k == "" {
			return nil, fmt.Errorf("invalid arg %q (want key=value)", seg)
		}
		out[k] = v
	}
	return out, nil
}

// reservedStreamArgs maps SoapyRemote stream-setup keys that GopherTrunk owns
// (it constructs the SETUP_STREAM frame itself) to the config key that actually
// applies them. Left in the free-form args string they reach the remote make()
// call and are silently dropped for streaming, so config load rejects them.
var reservedStreamArgs = map[string]string{
	"remote:mtu":    "stream_mtu",
	"remote:window": "stream_window",
	"remote:prot":   "stream_protocol",
}

// reservedStreamArg reports the first reserved SoapyRemote stream key present
// in the free-form args string, along with the config key that supersedes it.
// It returns "", "" when args carries no reserved stream key (or is malformed,
// which DeviceArgs reports separately).
func reservedStreamArg(argsStr string) (key, dest string) {
	args, err := parseDeviceArgs(argsStr)
	if err != nil {
		return "", ""
	}
	// Iterate in a stable order so the reported key is deterministic when args
	// names more than one.
	for _, k := range []string{"remote:mtu", "remote:window", "remote:prot"} {
		if _, ok := args[k]; ok {
			return k, reservedStreamArgs[k]
		}
	}
	return "", ""
}

// DeviceArgs returns the SoapySDR make() kwargs for this endpoint: any
// key=value pairs from Args, merged with the Driver shorthand. An explicit
// "driver=" in Args wins over the Driver field. It returns nil when no args
// apply (matching the driver's "select the server's first device" default),
// or an error when Args is malformed.
func (s SoapyRemoteConfig) DeviceArgs() (map[string]string, error) {
	args, err := parseDeviceArgs(s.Args)
	if err != nil {
		return nil, err
	}
	if s.Driver != "" {
		if _, ok := args["driver"]; !ok {
			args["driver"] = s.Driver
		}
	}
	if s.MasterClockHz != 0 {
		if _, ok := args["master_clock_rate"]; !ok {
			args["master_clock_rate"] = strconv.FormatUint(uint64(s.MasterClockHz), 10)
		}
	}
	if len(args) == 0 {
		return nil, nil
	}
	return args, nil
}

// EffectiveAntennas returns the per-RX-channel antenna list, preferring the
// primary antenna: field over the legacy antennas: alias. Validation rejects
// setting both, so at most one is non-empty and this simply picks whichever
// the operator wrote.
func (s SoapyRemoteConfig) EffectiveAntennas() []string {
	if len(s.Antenna) > 0 {
		return s.Antenna
	}
	return s.Antennas
}

// Ka9qRadioConfig describes one ka9q-radio `radiod` channel to expose as a
// virtual tuner. Addr (the status multicast group) and SSRC are required;
// Serial / Role follow the same semantics as the local SDR devices block. The
// optional Data / SampleRate / Encoding / Channels fields pin the channel
// parameters and skip the status-group poll that otherwise discovers them.
type Ka9qRadioConfig struct {
	// Addr is the status+command multicast group: an mDNS name like
	// "hf.local" / "hf.local:5006", or a literal "239.1.2.3:5006". A missing
	// port defaults to 5006. Required.
	Addr string `yaml:"addr"`
	// SSRC selects the channel within the radiod instance (the channel's RTP
	// SSRC, e.g. 162550 for 162.550 MHz). Required, non-zero.
	SSRC uint32 `yaml:"ssrc"`
	// Serial is the virtual device serial reported on the pool's
	// /api/v1/devices snapshot. Empty generates one from Addr+SSRC.
	Serial string `yaml:"serial"`
	// Role hints the pool's role assignment: control|voice|auto.
	Role string `yaml:"role"`
	// Data optionally pins the IQ multicast group ("239.4.5.6:5004"),
	// skipping discovery of the data socket from the status poll. A missing
	// port defaults to 5004.
	Data string `yaml:"data"`
	// SampleRate optionally pins the channel's IQ rate (Hz), skipping
	// OUTPUT_SAMPRATE discovery.
	SampleRate uint32 `yaml:"sample_rate"`
	// Encoding optionally pins the wire sample encoding: s16be|s16le|f32le|
	// f32be (raw IQ encodings), skipping OUTPUT_ENCODING discovery.
	Encoding string `yaml:"encoding"`
	// Channels optionally pins the output channel count (2 for raw IQ).
	Channels int `yaml:"channels"`
	// ConnectTimeoutMs caps mDNS resolution and the status poll in
	// milliseconds. Zero picks the driver default (3000).
	ConnectTimeoutMs int `yaml:"connect_timeout_ms"`
}

// IIOConfig describes one Pluto-style AD936x board reached through its iiod
// daemon. Addr is required; Serial / Role / Gain follow the local devices
// block.
type IIOConfig struct {
	// Addr is the board's address: "192.168.2.1" (the USB-network default),
	// "pluto.local", "host:port", or a libiio URI "ip:192.168.2.1". The port
	// defaults to 30431. Required.
	Addr string `yaml:"addr"`
	// Serial is the virtual device serial reported by the pool. Empty
	// generates one from Addr.
	Serial string `yaml:"serial"`
	// Role hints the pool's role assignment: control|voice|auto|dedicated.
	Role string `yaml:"role"`
	// Gain is "auto" / "" for the AD9361 AGC (slow_attack), otherwise
	// tenths of a dB ("400" = 40 dB; the RX range is about 0-73 dB).
	Gain string `yaml:"gain"`
	// RFBandwidthHz pins the AD9361 RX analog bandwidth. Zero follows
	// sdr.sample_rate (clamped to 200 kHz..56 MHz).
	RFBandwidthHz uint32 `yaml:"rf_bandwidth_hz"`
	// RFPort selects the RX input (the AD9361 rf_port_select attribute,
	// e.g. "A_BALANCED"). Empty leaves the board's setting.
	RFPort string `yaml:"rf_port"`
	// ConnectTimeoutMs caps the TCP dial and each control command in
	// milliseconds. Zero picks the driver default (5000).
	ConnectTimeoutMs int `yaml:"connect_timeout_ms"`
}

// ESPSDRConfig describes one ESP-SDR board: one on a serial port, or an
// ESP32-S31 running the esp32s31-stream firmware on the network. Exactly
// one of Port and Host is required.
type ESPSDRConfig struct {
	// Port is the board's serial port: /dev/ttyACM0 (native USB),
	// /dev/ttyUSB0 (a USB-UART bridge), /dev/cu.usbmodem1101, COM5.
	// `gophertrunk espsdr list` names the candidates.
	Port string `yaml:"port"`
	// Host is instead the network address of an ESP32-S31 running the
	// esp32s31-stream firmware, which streams continuous 8-bit IQ over
	// Ethernet: an IPv4 address with an optional HTTP port (192.168.1.50,
	// 192.168.1.50:8080), or http:// and a host name
	// (http://esp-sdr.local). Not tested on hardware yet.
	Host string `yaml:"host"`
	// Serial is the device serial reported by the pool. Empty derives one
	// from the port ("espsdr:ttyACM0") or the host ("espsdr:192.168.1.50").
	Serial string `yaml:"serial"`
	// Baud is the UART rate for a board behind a USB-UART bridge; 0 is
	// 2000000 (1000000 is tried as well). A native USB port ignores it.
	Baud int `yaml:"baud"`
	// Reset is what to do with the DTR/RTS lines on open: auto (default),
	// none, bridge, s2 or jtag.
	Reset string `yaml:"reset"`
	// SampleRate is the rate in S/s. A burst rate the chip offers (16, 40
	// or 80 MS/s on most chips; `gophertrunk espsdr probe` lists them)
	// captures bursts with gaps between them, for the Spectrum view and
	// Signal Lab. On an ESP32-S3 over its native USB port 15625, 31250,
	// 62500, 125000 or 250000 streams continuous IQ instead, which a
	// single-channel decoder section can use too. 0 is the board's lowest
	// burst rate of 16 MS/s or more. On a board with a Host: 16000000 or
	// 20000000, or a whole fraction of either from 1250000 up (4000000,
	// 2000000, 2500000 …), which GopherTrunk filters down from the board
	// streaming 16 or 20 MS/s when its link carries that; on a slower link
	// 4000000 and 8000000 stream as the board makes them, unfiltered (its
	// neighbours alias in). With a BoardRate: any whole fraction of it from
	// 1250000 to 20000000. 0 keeps the board's own rate (20 MS/s from a
	// board at 40).
	SampleRate uint32 `yaml:"sample_rate"`
	// BoardRate, on a board with a Host, pins the rate the board streams at
	// (4000000, 8000000, 16000000, 20000000 or 40000000); GopherTrunk
	// filters and decimates it to SampleRate. The board takes every n-th
	// sample at 4 and 8 MS/s with no filter, so their neighbours alias in;
	// 40000000 with a sample_rate of 20000000 gives 20 MS/s with a sharper
	// band edge than the board's own 20 (Gigabit Ethernet only, about 687
	// Mbit/s). 0 lets GopherTrunk choose from SampleRate.
	BoardRate uint32 `yaml:"board_rate"`
	// CenterFreqHz tunes the board at start-up. 0 leaves it untuned until
	// the Spectrum view tunes it. Above 4294967295 reaches the ESP32-C5's
	// 5 GHz band.
	CenterFreqHz uint64 `yaml:"center_freq_hz"`
	// Gain is "auto" / "" for the chip's AGC, otherwise a manual gain index
	// ×10 ("200" = index 20). Indices are not decibels.
	Gain string `yaml:"gain"`
	// PPM is the board crystal's error, fractions allowed (one ppm is
	// 2.4 kHz at 2.4 GHz); the firmware has no correction of its own, so
	// GopherTrunk applies it to the tuning. `gophertrunk espsdr ppm`
	// measures it against a known carrier.
	PPM float64 `yaml:"ppm"`
	// BandwidthMHz pins the analog filter; 0 takes the narrowest the chip
	// offers at or above the sample rate.
	BandwidthMHz int `yaml:"bandwidth_mhz"`
	// Spectrum is where the Spectrum view's spectra come from: "auto"
	// (default) uses the board's own on-chip FFT when it offers the view's
	// FFT size at the current rate, and the IQ bursts otherwise; "bursts"
	// always computes them from the bursts.
	Spectrum string `yaml:"spectrum"`
	// GPIO drives the burst firmware's spare outputs (an antenna switch)
	// each time the board opens: "<pin>=<state>", a silicon GPIO number
	// and Z (off, high impedance), 0 (low) or 1 (high), e.g. ["4=1",
	// "14=0"]. `gophertrunk espsdr gpio` lists the pins a board offers. A
	// board that resets when its port opens (behind a USB-UART bridge, an
	// ESP32-S2) comes up with every pin at Z, so the settings are sent on
	// every open. Not on a board with a Host: the streaming firmware has
	// no GPIO outputs.
	GPIO []string `yaml:"gpio"`
	// DCCorrection, on a board with a Host, switches the ESP32-S31's
	// analog DC calibration on (true, the board's default) or off. It runs
	// whenever reception starts under a manual gain, and GopherTrunk puts
	// the setting back if another client changes it. Unset leaves the
	// board's own setting.
	DCCorrection *bool `yaml:"dc_correction,omitempty"`
}

type DeviceConfig struct {
	Serial string `yaml:"serial"`
	Role   string `yaml:"role"`
	PPM    int    `yaml:"ppm"`
	// Gain is the tuner gain setting. "auto" (or empty) selects
	// the dongle's automatic gain control; any other value is
	// parsed as a tenths-of-dB integer matching librtlsdr's
	// gain table (e.g. "496" → 49.6 dB). Use `gophertrunk sdr
	// list` to see the supported values per device.
	Gain string `yaml:"gain"`
	// GainElements sets named gain stages after Gain is applied (issue
	// #1431). On an Airspy R2 / Mini / HydraSDR the stages are LNA, MIX and
	// VGA, each 0-15 (the names SoapyAirspy uses); a stage left out keeps
	// what Gain set, and the AGC mode is Gain's (`auto` keeps LNA / mixer
	// AGC on). Other drivers ignore it with a startup warning. Example:
	//
	//   gain: "1200"
	//   gain_elements: {LNA: 15, MIX: 15, VGA: 5}
	GainElements map[string]int `yaml:"gain_elements"`
	// BiasTee enables the dongle's 5V bias-tee output, used to
	// power external LNAs through the antenna SMA. Off by
	// default. Most modern RTL-SDR clones (e.g. NooElec NESDR
	// Smart v5) wire this through; older units may toggle a
	// GPIO bit that goes nowhere — librtlsdr accepts the call
	// either way.
	BiasTee bool `yaml:"bias_tee"`

	// SampleRate, when non-zero, runs THIS device at its own IQ rate
	// instead of sdr.sample_rate (issue #1260) — for a radio that cannot
	// reach the shared rate, e.g. an AirspyHF (≤ 912 kS/s) beside 2.4 MS/s
	// RTL-SDRs. Supported on a role: voice SDR that a
	// scanner.conventional channel names with `device:` (the scanner then
	// owns it outright), on an SDR a single-channel decoder section
	// (aprs / ais / dsc / adsb / paging / m17 / mdc1200 / fleetsync / lora)
	// pins by serial (#1316: the decoder is built for the pool's rate for
	// that device), on a role: control SDR and on a standalone role:
	// wideband SDR (#1411: a narrow control SDR at 2.5 MS/s beside a 10 MS/s
	// voice-only wideband SDR; every consumer of those devices is built from
	// the device's own rate). A shared voice SDR, role: auto and an
	// sdr.groups member still assume the shared rate, so config validation
	// rejects it there, and alongside sdr.input_sample_rate.
	SampleRate uint32 `yaml:"sample_rate"`

	// NarrowbandFilter engages the HackRF Pro's switchable narrowband
	// anti-alias filter. It tightens adjacent-channel rejection for
	// narrowband voice channels (e.g. 12.5 kHz P25) at the cost of
	// usable RF bandwidth, which can lift a marginal decode on a crowded
	// band. HackRF Pro only — ignored, with a startup warning, on any
	// other device (including the original HackRF One). Off by default.
	NarrowbandFilter bool `yaml:"narrowband_filter"`

	// FPGADCBlock engages the HackRF Pro's FPGA-side DC-offset blocker,
	// which strips the zero-IF DC spike in the gateware before the
	// samples leave the device. It's a hardware alternative to the P25
	// voice path's software DC-block and, unlike that block, also cleans
	// the control channel. HackRF Pro only — ignored, with a startup
	// warning, on any other device. Off by default.
	FPGADCBlock bool `yaml:"fpga_dc_block"`

	// RFAmp engages the front-end RF amplifier on the "auto" gain preset
	// (the HackRF's ~14 dB amp). It lowers the noise figure for weak
	// signals but adds gain ahead of everything, so a front end near a
	// strong transmitter can overload — leave it off unless a weak-signal
	// site needs it. Applies to devices with a switchable amp (the HackRF);
	// ignored, with a startup warning, on devices without one. Off by
	// default. Manual (positive) `gain:` targets are unaffected.
	RFAmp bool `yaml:"rf_amp"`

	// BlogV4 forces RTL-SDR Blog V4 mode (28.8 MHz reference crystal +
	// per-band HF/VHF/UHF input routing) regardless of the dongle's USB
	// iManufacturer/iProduct strings. Use it when a V4's EEPROM strings
	// are blank or non-standard so auto-detection misses it and the
	// R828D mistunes every frequency by ~1.8× (issue #264). Off by
	// default; leave false for any non-V4 dongle. BlogV4Lite selects the
	// two-band "Lite" variant — set it only on a V4L. When set, the
	// config value wins over auto-detection (it is applied after open).
	BlogV4     bool `yaml:"blog_v4"`
	BlogV4Lite bool `yaml:"blog_v4_lite"`

	// Group makes this role: wideband SDR a member of the named
	// sdr.groups entry. A member takes its channel plan, voice/signalling
	// taps and tuner strategy from the group and its centre frequency from
	// the group planner (unless center_freq_hz pins it); it keeps its own
	// gain, ppm and bias_tee.
	Group string `yaml:"group"`

	// CenterFreqHz pins a `role: wideband` dongle to the centre of
	// the IQ band it should cover. Every Channels[].FrequencyHz must
	// fall within ±sample_rate/2 of this value, with a 5 % guard.
	// Required for wideband; ignored for other roles.
	CenterFreqHz uint32 `yaml:"center_freq_hz"`

	// TunerStrategy picks the DSP layout that extracts each per-
	// repeater narrow-band stream from the dongle's wide IQ stream:
	//   - ""        / "auto"      — auto-pick by Channel count
	//                                (≤ 6 channels: ddc; otherwise
	//                                polyphase)
	//   - "ddc"                   — independent NCO mixer + rational
	//                                resampler per channel.
	//   - "polyphase"             — shared M-channel polyphase
	//                                channelizer + fine-tune DDC.
	//   - "ols"                   — overlap-save: one shared FFT per
	//                                20 ms block, each channel a small
	//                                inverse FFT. Opt-in only (auto
	//                                never picks it); output comes in
	//                                20 ms blocks plus a 2.5 ms filter
	//                                delay. Needs sample_rate/40 to be
	//                                a whole number with only factors
	//                                2, 3 and 5, else the engine warns
	//                                and uses ddc.
	// Ignored for non-wideband roles. See internal/dsp/tuner for the
	// trade-offs.
	TunerStrategy string `yaml:"tuner_strategy"`

	// Channels is the list of repeater carriers a wideband dongle
	// should monitor inside its IQ band. Each entry binds a
	// frequency to a configured trunking.systems[].name. Ignored
	// for non-wideband roles.
	Channels []DeviceChannelConfig `yaml:"channels"`

	// Conventional lists analog FM / NFM channels a wideband dongle
	// monitors CONTINUOUSLY, each on its own channelizer tap: every
	// channel has its own squelch, tone gate, hangtime and call, so
	// overlapping transmissions on several channels record as separate
	// simultaneous calls instead of one scanner dwelling on one channel
	// at a time (issue #1288). Entries take the scanner.conventional
	// channel fields; mode must be fm or nfm, and gain, device, nac and
	// p25_phase1_demod_mode do not apply (the dongle is never retuned).
	// Every frequency must sit inside the dongle's IQ band like
	// channels. Ignored for non-wideband roles.
	Conventional []ConvChannelConfig `yaml:"conventional"`

	// VoiceTaps is the number of per-grant DDC tuners the daemon
	// allocates from this wideband dongle's IQ stream so trunked
	// voice grants can be followed without retuning a separate
	// `role: voice` SDR. Each tap subscribes to the dongle's
	// iqtap broker on demand and emits 48 kHz IQ centred on the
	// grant frequency.
	//
	// Defaults to 0 (no virtual voice taps; voice grants route to
	// the physical voice pool). Set to 2-4 on a wideband dongle
	// hosting a trunked CC tap (DMR T3, P25 Phase 1, P25 Phase 2)
	// so one SDR can cover the full system end-to-end. Out-of-
	// window grants surface ErrOutOfBand and fall back to a
	// physical voice SDR when one is configured. No hard upper
	// bound, but each tap runs an independent DDC so CPU scales
	// roughly linearly per tap — the daemon logs a warning above
	// 16 so a typo doesn't silently peg a core.
	VoiceTaps int `yaml:"voice_taps"`

	// SignallingTaps is the number of per-grant DDC tuners the daemon
	// allocates from this wideband dongle's IQ stream for
	// signalling-only follows that harvest P25 Phase 2 talker aliases
	// off the traffic channel's FACCH-S signalling, independent of the
	// voice pool (issue #376). Unlike VoiceTaps these never record
	// audio — they decode the MAC signalling and publish the alias —
	// so the alias surfaces even when no voice tuner is free or the
	// call is encrypted and torn down before hangtime.
	//
	// Defaults to 0 (no signalling follows). Set to 2-4 on a busy
	// multi-site Phase 2 system where most grants never get a voice
	// tuner. Each tap runs an independent DDC, so CPU scales roughly
	// linearly per tap; the daemon warns above 16. Out-of-window grants
	// are skipped silently.
	SignallingTaps int `yaml:"signalling_taps"`

	// ControlHunt gives a wideband device ONE retunable control tap that
	// walks a P25 system's control_channels (#1412), the way a role:
	// control SDR's hunter does, instead of one fixed `channels:` tap per
	// candidate: it dwells control_dwell_ms on each, parks on the first
	// that decodes, and moves on when the parked one stops decoding. CPU
	// scales with one control tap, not with the number of candidates. Every
	// candidate must sit inside this device's IQ window; the system must
	// not also have a fixed `channels:` entry. P25 Phase 1 / Phase 2 only,
	// tuner_strategy auto or ddc.
	ControlHunt bool `yaml:"control_hunt"`
	// ControlSystem names the trunking.systems entry ControlHunt follows;
	// required when more than one system is configured.
	ControlSystem string `yaml:"control_system"`
	// ControlDwellMs is how long ControlHunt tries each candidate, in
	// milliseconds of signal. 0 = 5000.
	ControlDwellMs int `yaml:"control_dwell_ms"`

	// ControlHunts is the multi-system form of ControlHunt: one
	// independent retunable control tap per listed trunking system on
	// this same wideband device. Each entry walks only that system's
	// control_channels, so two systems on one dongle each get their own
	// hunt instead of one hunting and the other needing a fixed tap.
	// Every system must be P25 Phase 1 / Phase 2, every candidate must
	// sit inside this device's IQ window, and no listed system may also
	// have a fixed channels: entry. Mutually exclusive with
	// control_hunt/control_system/control_dwell_ms.
	ControlHunts []ControlHuntConfig `yaml:"control_hunts"`

	// IQCorrect enables blind I/Q-imbalance correction on this device's
	// raw IQ before decimation (issue #402). Off by default. An
	// uncorrected RTL-SDR I/Q imbalance distorts the demodulated symbol
	// eye (worst at the on-channel DC the control decoder's DDC sits on);
	// validate the benefit with `gophertrunk replay -iq-correct -diag`
	// on a capture from this device before enabling it here.
	IQCorrect bool `yaml:"iq_correct"`

	// IQInvert conjugates this device's raw IQ (negates Q) before
	// channelization, undoing a spectrum-inverted / I-Q-swapped front
	// end. Some SoapySDR / soapy_remote front-ends (and a few USRP /
	// upconverter chains) deliver an inverted spectrum; on a π/4-DQPSK
	// protocol like TETRA an inverted spectrum reverses every phase
	// transition, so the constellation collapses and nothing locks even
	// though the signal looks clean. Off by default. Confirm against a
	// capture with `gophertrunk replay -conjugate -diag` before enabling.
	// Equivalent to the replay subcommand's -conjugate flag (issue #264).
	IQInvert bool `yaml:"iq_invert"`

	// DCAvoid enables live LO-offset (DC-spike-avoidance) tuning (issue #402):
	// the hardware LO is tuned below the target frequency and the channel is
	// mixed back to baseband, off the front-end DC spur, 1/f noise and the
	// channel's own I/Q-imbalance image (all of which corrupt a C4FM channel
	// sitting at zero-IF on a HackRF / RTL-SDR). This is the same offset tuning
	// SDRTrunk/OP25 apply by channelising every carrier off-DC.
	//
	// Applies to BOTH roles:
	//   - control: the ccdecoder down-converter mixes the control channel back.
	//   - voice: each granted call is offset-tuned and mixed back per-call (the
	//     composer sees an on-channel stream). On a zero-IF dongle a granted
	//     voice carrier tuned exactly on-channel sits on the DC spike, which
	//     leaves a good average EVM but corrupts frame-sync so voice decodes
	//     zero LDUs — this is the fix. Strongly recommended for a role:voice
	//     HackRF/RTL following a simulcast/marginal system.
	//
	// Off by default; enable per device and confirm the tsbk-crc / nid-bch
	// rates drop (control) or voice grants start decoding LDUs (voice).
	DCAvoid bool `yaml:"dc_avoid"`

	// DCAvoidOffsetHz pins the LO offset in Hz used when DCAvoid is set.
	// 0 (the default) auto-selects sample_rate/4. Must be < sample_rate/2;
	// ignored when DCAvoid is false or when the delivered sample rate is
	// at/below the channel rate (no room to offset). Applies to control and
	// voice roles alike.
	DCAvoidOffsetHz int `yaml:"dc_avoid_offset_hz"`
}

// ControlHuntConfig is one system's independent control hunt on a
// multi-hunt wideband device. DwellMs is per-hunt; 0 means 5000 ms. The
// list form has no separate global control_dwell_ms.
type ControlHuntConfig struct {
	System  string `yaml:"system"`
	DwellMs int    `yaml:"dwell_ms,omitempty"`
}

// DeviceChannelConfig is one repeater carrier carried by a
// `role: wideband` dongle. FrequencyHz must lie inside the dongle's
// IQ band (CenterFreqHz ± sample_rate/2 minus a guard); System must
// match an existing trunking.systems[].name with a supported
// per-channel protocol.
type DeviceChannelConfig struct {
	FrequencyHz uint32 `yaml:"frequency_hz"`
	System      string `yaml:"system"`

	// P25Phase1DemodMode optionally overrides the parent system's
	// p25_phase1_demod_mode for this one control-channel tap. Within a
	// single P25 system, individual sites can transmit different
	// modulation — e.g. a site that genuinely transmits linear/CQPSK
	// (Linear Simulcast Modulation, LSM) alongside sites on straight
	// C4FM (issue #935). Because a wideband dongle decodes every site's
	// control channel in parallel and the correct demod path must be
	// chosen before the CC locks (it is what lets it lock), the override
	// is keyed here per control-channel frequency — the one place a
	// site's identity is known at config time — rather than by the
	// RFSS/Site the CC only reveals after it decodes.
	//
	// Do NOT set this to cqpsk merely because a site is simulcast:
	// simulcast is a transmitter-coordination technique, not a
	// modulation, and most simulcast systems transmit C4FM (Victoria's
	// MMR, all sites, is the worked example in #935 — forcing CQPSK
	// there kills the decode). Override to cqpsk only for sites that a
	// strong, clean signal proves won't lock in C4FM.
	//
	// Recognised values match the system-level key (case-insensitive):
	// "" (inherit the system's p25_phase1_demod_mode) / "c4fm" / "fm"
	// (FM discriminator + 4-level slicer) or "cqpsk" / "lsm" / "linear"
	// (the linear path — complex RRC + Gardner + differential QPSK).
	// Applies to both the control-channel decoder and the voice grants
	// this tap issues, so a granted voice call on a CQPSK site is decoded
	// on the linear path too. Ignored for non-P25-Phase-1 channels.
	P25Phase1DemodMode string `yaml:"p25_phase1_demod_mode"`
}

type TrunkingConfig struct {
	Systems []SystemConfig `yaml:"systems"`

	// CallTimeoutMs is the inactivity window after which the engine's
	// watchdog ends a call (publishes CallEnd with EndReasonTimeout
	// and releases the bound voice SDR). The watchdog only fires when
	// no voice frames have been decoded for this long — see
	// internal/voice/composer for the per-protocol activity gate.
	// Defaults to 30 000 (30 s) when zero. Negative values are
	// rejected by Validate; setting it explicitly lets operators tune
	// teardown on systems whose signaling is consistently clean
	// (lower) or chatty with long pauses (higher). Issue #356. The daemon
	// raises it to VoiceHangtimeMs + 5 s when it is shorter, so a long
	// hangtime is not cut off by the watchdog (#1242).
	CallTimeoutMs int `yaml:"call_timeout_ms"`

	// VoiceHangtimeMs is the universal "end of transmission" window
	// applied to EVERY voice protocol (FM, DMR, P25 Phase 1 / 2, TETRA):
	// once a call has been decoding voice, the composer ends it this long
	// after the last decoded voice frame, instead of waiting out the much
	// longer CallTimeoutMs watchdog. Keeps recordings tightly bounded to
	// the actual transmission. Defaults to 3500 (3.5 s) when zero;
	// negative values are rejected by Validate.
	//
	// Note this governs when the SDR/voice chain is released, NOT the audio
	// length. For digital protocols the recording is exactly the decoded
	// voice frames, so raising this cannot lengthen a recording that ends
	// early — that is a decode-completeness matter (e.g. CRC-failed tail
	// bursts), not a hangtime one.
	VoiceHangtimeMs int `yaml:"voice_hangtime_ms"`

	// VoiceCallGrouping controls how voice recordings are split, for
	// EVERY voice protocol. "transmission" (default) writes one file per
	// over/PTT — the recording rolls to a fresh file at each
	// end-of-transmission boundary. "conversation" keeps consecutive
	// overs of the same talkgroup in one file, splitting only when a
	// different talkgroup takes the (shared) frequency or the channel
	// goes idle past VoiceHangtimeMs. Empty defaults to "transmission";
	// any other value is rejected by Validate.
	VoiceCallGrouping string `yaml:"voice_call_grouping"`
}

// EncryptedCallsConfig configures handling of calls discovered to be
// encrypted, so encrypted traffic can't monopolize a limited pool of
// voice SDRs and starve clear calls. Set per system under
// trunking.systems[].encrypted_calls so an operator can run "metadata" on
// one system and "follow" / "ignore" on another. Issue #711.
type EncryptedCallsConfig struct {
	// Mode selects the policy:
	//   "follow" (default / empty) — hold a voice SDR for the full call,
	//     exactly like a clear call (backwards-compatible behaviour).
	//   "metadata" — follow the call briefly so traffic-channel metadata
	//     (P25 Phase 2 talker alias, source RID, encryption sync) is
	//     captured, then release the voice SDR MetadataFollowMs after the
	//     call is first known to be encrypted, or as soon as the talker
	//     alias completes — whichever comes first.
	//   "ignore" — never tie up a voice SDR on an encrypted call.
	// Any other value is rejected by Validate. A call whose KeyID matches
	// a configured trunking.systems[].encryption_keys entry is exempt and
	// always followed regardless of mode.
	Mode string `yaml:"mode"`

	// MetadataFollowMs is how long (milliseconds) an encrypted call is
	// followed under mode "metadata" before its voice SDR is released,
	// measured from when the call is first known to be encrypted. 0 uses
	// the engine default (1500 ms). Negative values are rejected by
	// Validate. Ignored in "follow" / "ignore" modes.
	MetadataFollowMs int `yaml:"metadata_follow_ms"`

	// RecheckMs is how long (milliseconds) a P25 transmission that
	// "metadata" or "ignore" turned away as encrypted is remembered. The
	// control channel repeats a call's grant for as long as the call is up,
	// mostly in a form that does not say whether it is encrypted; while the
	// transmission is remembered those repeats are not followed again. When
	// the time is up the next grant is followed, which is how a clear reply
	// that nothing announced is picked up. A grant that names another radio,
	// or says the call is clear, is followed at once whatever is remembered.
	// 0 uses the engine default (4000 ms); -1 turns the memory off, so every
	// repeat is followed again as before issue #1475. Any other negative
	// value is rejected by Validate. Ignored in "follow" mode.
	RecheckMs int `yaml:"recheck_ms"`
}

// DataCallsConfig configures how data (non-voice) grants are handled on a
// system (issue #1429). A data grant carries no voice, but under "follow" it
// binds a voice SDR / wideband tap for the whole call like a voice grant, so
// on a busy system data sessions crowd clear voice out of a small pool. The
// only decoder that flags data grants today is P25 Phase 1 (SNDCP data
// channel grants).
type DataCallsConfig struct {
	// Mode selects the policy:
	//   "follow" (default / empty) — allocate a voice SDR to a data grant,
	//     exactly like a voice grant.
	//   "metadata" — never allocate one; log each distinct data grant at
	//     INFO (once while the control channel repeats it). The grant event
	//     stays on the events bus (SSE, grant webhook).
	//   "ignore" — never allocate one; log at DEBUG only.
	// Emergency grants are always followed. Any other value is rejected.
	Mode string `yaml:"mode"`
}

// SiteConfig names one P25 site by its RFSS and Site IDs. It is pure
// presentation metadata: GT discovers a site's identity from the
// control channel and merges the Name into GET /api/v1/sites so the
// site reads as a place rather than a pair of integers (issue #698).
type SiteConfig struct {
	RFSS uint8  `yaml:"rfss"`
	Site uint8  `yaml:"site"`
	Name string `yaml:"name"`
	// Latitude / Longitude are the site's optional geographic position
	// (decimal degrees, WGS84). When set they are merged into
	// GET /api/v1/sites so the web console can plot the site on a map.
	// Both zero means "no position" (the console hides such sites from the
	// map). RadioReference import fills these in automatically; operators can
	// also set them by hand for a site RR doesn't geolocate.
	Latitude  float64 `yaml:"latitude"`
	Longitude float64 `yaml:"longitude"`
}

type SystemConfig struct {
	Name            string   `yaml:"name"`
	Protocol        string   `yaml:"protocol"`
	ControlChannels []uint32 `yaml:"control_channels"`
	TalkgroupFile   string   `yaml:"talkgroup_file"`
	// ScanMode is this system's own scan mode (issue #1476): "all"
	// follows every grant on the system that is not locked out, "list"
	// follows only talkgroups whose Scan flag is set. Empty (the default)
	// uses scanner.scan_mode. A value set here is not changed by a
	// runtime flip of the global mode (TUI / web / PATCH /api/v1/scanner
	// / scanner_scan_mode); it changes with the config file, and a
	// reload applies it without a restart.
	ScanMode string `yaml:"scan_mode"`
	// RIDAliasFile is the optional path to a per-system CSV or JSON
	// catalogue of radio-ID (subscriber unit) aliases — the per-RID
	// equivalent of TalkgroupFile. CSV format: a Decimal/DEC/ID column
	// plus optional Alias/AlphaTag, Description, Tag, Group, Owner,
	// Priority, Lockout, Watch, Icon columns. JSON format: an array
	// of {id, alias, description, ...} objects. Empty leaves the RID
	// catalogue blank for this system (live observations still
	// surface via the affiliation tracker).
	RIDAliasFile string `yaml:"rid_alias_file"`

	// Sites is the optional catalogue of human-readable names for the
	// P25 sites of this system, keyed by their RFSS and Site IDs
	// (issue #698). GT discovers a site's RFSS/Site from the control
	// channel; these names are pure presentation metadata merged into
	// GET /api/v1/sites so a discovered site reads as e.g.
	// "Mt Anakie" instead of "rfss 1 / site 1". Ignored for non-P25
	// protocols. Leave empty to surface discovered sites without names.
	Sites []SiteConfig `yaml:"sites"`

	// TETRAColourCode is the 30-bit extended colour code the TETRA
	// scrambler uses to seed its LFSR (ETSI EN 300 392-2 §8.2.5).
	// Set this to the per-cell colour code of the TETRA TMO system
	// being decoded so the descrambler can recover the type-3
	// stream. Bits 30..31 are silently ignored. Zero is valid only
	// for BSCH (§8.2.5.2); non-BSCH channels need the per-cell
	// colour code or descrambling produces garbage. Ignored for
	// non-TETRA protocols.
	TETRAColourCode uint32 `yaml:"tetra_colour_code"`
	// TETRAMCC / TETRAMNC give the network's Mobile Country Code
	// (10-bit, 0..1023) and Mobile Network Code (14-bit, 0..16383) —
	// the MNI half of the 30-bit extended colour code that seeds the
	// TETRA scrambler (ExtendedColourCode(MCC, MNC, colour)). They exist
	// for TETRA DMO (Direct Mode): the sync burst is always colour-0
	// scrambled and carries no MNI on air, but the voice traffic (TCH/S)
	// is scrambled with the FULL extended code, so on a network with a
	// non-zero MNI the traffic seed is ExtendedColourCode(MCC, MNC,
	// colour) and DMO decode fails unless the MNI is known. Set these to
	// the network's MNI (e.g. a Motorola DMO codeplug's MCC 250 / MNC 1)
	// so the DMO colour recovery folds it into every candidate; the
	// colour code itself is still auto-recovered. Zero (the default) is a
	// radio-to-radio DMO with MNI 0. Ignored for non-DMO / non-TETRA.
	TETRAMCC uint16 `yaml:"tetra_mcc"`
	TETRAMNC uint16 `yaml:"tetra_mnc"`
	// TETRAChannel selects which TETRA logical channel lives in
	// each burst window under ChannelCodingOn. Recognised values:
	// "sch/hd" | "sch/f" | "sch/hu" | "bsch" | "aach". Empty
	// defaults to "sch/hd" — the standard signaling channel for
	// cc.locked / Grant events. Ignored for non-TETRA protocols.
	TETRAChannel string `yaml:"tetra_channel"`
	// TETRAChannelCoding gates the full ETSI EN 300 392-2 §8.3.1
	// channel-coding chain (descramble + deinterleave + depuncture
	// + Viterbi + CRC-16 verify + tail strip). Recognised values:
	// "" / "on" / "true" / "1" (the new default — full chain;
	// required for live on-air captures) or "off" / "false" / "0"
	// (legacy raw-dibit path, opt-out for operators feeding pre-
	// stripped DSD-FME / OP25 fixtures). Ignored for non-TETRA
	// protocols.
	TETRAChannelCoding string `yaml:"tetra_channel_coding"`

	// TETRAStatusIntervalSecs sets how often (seconds) the throttled
	// "tetra: decode status" DEBUG line is emitted, and therefore the
	// window its per-interval counters (sb_bursts, bsch_ok/fail,
	// sysinfo, sch_pdus/sch_pdus_fail, grants) accumulate over. 0 or
	// unset ⇒ the 5 s default. Debug-only diagnostics; has no effect
	// unless the log level is debug. Ignored for non-TETRA protocols.
	TETRAStatusIntervalSecs float64 `yaml:"tetra_status_interval_secs"`

	// LTRFCSMode enables the CRC-7 FCS check on the LTR Status
	// Ingest path. Recognised values: "" / "on" / "true" / "1"
	// (the new default — drop Status words whose FCS trailer
	// doesn't match) or "off" / "false" / "0" (no verification —
	// opt-out for synthesized fixtures whose FCS trailer isn't
	// populated). Ignored for non-LTR protocols.
	LTRFCSMode string `yaml:"ltr_fcs_mode"`
	// LTRManchesterMode controls Manchester decoding of the
	// sub-audible LTR bit stream. Recognised values: "" / "on" /
	// "soft" (the new default — majority-decode + tolerate noise
	// bursts; matches the dominant on-air encoding), "strict"
	// (require a mid-bit transition per pair, drop transition-less
	// pairs), "off" / "nrz" (raw NRZ — opt-out for synthesized NRZ
	// fixtures). Ignored for non-LTR protocols.
	LTRManchesterMode string `yaml:"ltr_manchester_mode"`

	// P25Phase1DemodMode selects the symbol-recovery path for the
	// P25 Phase 1 receiver. Recognised values: "" / "c4fm" / "fm"
	// (the default — FM discriminator + 4-level slicer; matches every
	// previously shipping config and is correct for the large majority
	// of P25 systems, including most simulcast systems, which transmit
	// C4FM) or "cqpsk" / "lsm" / "linear" (the linear / LSM path —
	// complex RRC + Gardner + differential QPSK; for the minority of
	// systems that transmit Linear Simulcast Modulation, a linear
	// π/4-DQPSK waveform, rather than C4FM — see issue #275 and
	// TIA-102.BAAA). The modulation is NOT implied by a system being
	// simulcast, nor readable from emission-designator/licensing data;
	// determine it empirically and set cqpsk only when a strong, clean
	// signal will not lock in C4FM (issue #935). Applies to both the
	// control channel decoder and the per-call voice chain — without
	// the voice-chain side a CQPSK site would lock the CC fine but
	// never decode an LDU on a granted voice call (issue #356
	// follow-up). Ignored for non-P25-Phase-1 protocols.
	P25Phase1DemodMode string `yaml:"p25_phase1_demod_mode"`
	// P25Phase1SoftDecision enables the soft-decision TSBK path on the
	// P25 Phase 1 C4FM control-channel receiver (the p25_phase2_soft_decision
	// lever ported for parity). Recognised values: "" / "off" / "false" /
	// "0" (the default — the hard trellis, byte-for-byte the historical
	// behaviour) or "on" / "true" / "1" (the receiver emits per-bit LLRs
	// from the 4-level soft symbols and the control channel's TSBK trellis
	// runs a true per-bit soft Viterbi, recovering the coding gain the hard
	// slicer discards on marginal signals; the TSBK CRC still corroborates
	// every block). C4FM only — CQPSK/LSM sites decode hard regardless.
	// Ignored for non-P25-Phase-1 protocols.
	P25Phase1SoftDecision string `yaml:"p25_phase1_soft_decision"`
	// P25Phase1ChannelFilter switches the channel-select filter of the P25
	// Phase 1 C4FM control-channel receiver: a ±6.25 kHz low-pass ahead of
	// the FM discriminator that follows the carrier. "" / "on" (the
	// default): the receiver decodes the channel it is tuned to and gains
	// several dB on a weak signal, and tolerates a tuner error of about
	// ±6 kHz. "off": the receiver before the filter, which locks a strong
	// control channel with the tuner up to about ±18 kHz off but decodes
	// whichever carrier is strongest within ±24 kHz, the tuned one or not.
	// For an SDR whose frequency error cannot be corrected; setting `ppm`
	// is the better remedy. Ignored for CQPSK and for other protocols.
	P25Phase1ChannelFilter string `yaml:"p25_phase1_channel_filter"`
	// P25QuietNonControlDUID silences the per-frame "non-control DUID"
	// debug log line on this system's P25 Phase 1 control channel. The
	// line fires for every TDU (and other non-TSDU) frame the CC decodes —
	// many times per second on a busy system — and buries a debug log an
	// operator is using to chase something else. Default false keeps the
	// line (it is genuinely useful when first identifying an unknown
	// carrier); set true to quiet it. Diagnostic-log hygiene only: decode
	// behaviour is unchanged either way.
	P25QuietNonControlDUID bool `yaml:"p25_quiet_noncontrol_duid"`
	// DMRInterleavedVoice overrides the 2-slot interleaved voice decoder.
	// A DMR carrier is 2-slot TDMA, so the demodulated stream interleaves
	// both timeslots' bursts; the interleaved decoder pulls each call's own
	// timeslot out (auto-detecting the on-air same-slot cadence, with or
	// without inter-burst CACH) and routes it by embedded-LC talkgroup,
	// where the single-slot decoder would splice the two slots together
	// into garbled audio (issue #644).
	//
	// It is a tri-state: nil (unset) uses the per-protocol default —
	// interleaved ON for DMR Tier III, single-slot for everything else.
	// An explicit true/false forces interleaved on or off for that system.
	// Ignored for non-DMR systems.
	DMRInterleavedVoice *bool `yaml:"dmr_interleaved_voice,omitempty"`
	// DMRColorCode pins a conventional DMR (Tier II / Tier I) system to a
	// single colour code (0..15). When set, any burst whose decoded colour
	// code differs is dropped before it can grant, lock, or raise a decode
	// error — the "list of frequencies for one Colour Code" IPSC /
	// linked-repeater profile, which keeps a co-channel system on a different
	// colour code (bleeding into the shared wideband passband) out of the call
	// log. It is a tri-state: nil (unset) accepts every colour code (the
	// historical default — GT reports whatever it reads off air). Ignored for
	// non-conventional-DMR protocols.
	DMRColorCode *uint8 `yaml:"color_code,omitempty"`
	// P25Phase2TrellisMode enables the 4-state ½-rate trellis FEC
	// decoder on the P25 Phase 2 MAC PDU window. Recognised values:
	// "" / "on" / "true" / "1" (the new default — 146 channel
	// dibits via the TIA-102.AABF trellis decoder) or "off" /
	// "false" / "0" (legacy 72-dibit raw-MAC-PDU path, opt-out for
	// pre-stripped fixtures). Ignored for non-P25-Phase-2 protocols.
	P25Phase2TrellisMode string `yaml:"p25_phase2_trellis_mode"`
	// P25Phase2RSMode enables the outer Reed-Solomon RS(24, 16, 9)
	// layer on top of the trellis-decoded MAC PDU. Recognised values:
	// "" / "off" / "false" / "0" (the default — no outer RS; matches
	// historical decoder behaviour); "on" / "true" / "1" (verify RS
	// syndromes per TIA-102.BAAA-A §5.9 and drop MAC PDUs whose
	// syndromes are non-zero — detection only); or "correct" / "fix" /
	// "ecc" (bounded-distance error *correction* of up to t=4 symbol
	// errors before parsing, instead of dropping the PDU — the
	// weak-frame recovery path for issue #915 that lets marginal-SNR
	// traffic-channel MAC PDUs still yield a source RID). "correct"
	// strictly supersets "on"; a corrected PDU is additionally gated on
	// a recognised opcode so a wrong-phase window cannot be miscorrected
	// into a bogus PDU. Ignored for non-P25-Phase-2 protocols.
	P25Phase2RSMode string `yaml:"p25_phase2_rs_mode"`
	// P25Phase2InterleaveMode enables the TIA-102.BBAC per-burst block
	// deinterleaver applied to the MAC-burst dibits before trellis
	// decoding. Recognised values: "" / "off" / "false" / "0" (the
	// default — no deinterleave; matches synthesized-fixture
	// expectations) or "on" / "true" / "1". Ignored for
	// non-P25-Phase-2 protocols.
	P25Phase2InterleaveMode string `yaml:"p25_phase2_interleave_mode"`
	// P25Phase2ScramblerMode enables the PN44 descrambling layer
	// per TIA-102.BBAC-1 §7.2.5 on top of the trellis-decoded MAC
	// PDU. Recognised values: "" / "on" / "true" / "1" (the
	// default — every on-air P25 Phase 2 MAC PDU is PN44 scrambled,
	// so descrambling is required for live decode; XOR the
	// trellis-decoded 144-bit MAC PDU with the leading 144 bits of
	// the PN44 sequence) or "off" / "false" / "0" (no PN44
	// descrambling; the opt-out for synthesized, unscrambled
	// fixtures). The scrambler seed is derived from (WACN, SystemID,
	// Color Code = NAC) per spec equation (5); the zero-seed edge
	// case maps to (2^44 - 1). Ignored for non-P25-Phase-2 protocols.
	P25Phase2ScramblerMode string `yaml:"p25_phase2_scrambler_mode"`
	// P25Phase2SoftDecision enables the soft-decision demod path on the
	// P25 Phase 2 traffic-channel receiver (issue #915). Recognised
	// values: "" / "off" / "false" / "0" (the default — the hard
	// slicer, byte-for-byte the historical behaviour) or "on" / "true"
	// / "1" (feed the demodulator's soft symbol differentials into a
	// per-bit soft Viterbi on the MAC trellis, recovering the ~1.5-2 dB
	// of coding gain the hard slicer discards). Helps recover the
	// clear-MAC source RID on weak signals; neutral on strong ones.
	// Ignored for non-P25-Phase-2 protocols.
	P25Phase2SoftDecision string `yaml:"p25_phase2_soft_decision"`
	// P25Phase2Equalizer enables a blind constant-modulus (CMA) adaptive
	// equalizer on the P25 Phase 2 traffic-channel receiver (issue #915).
	// Recognised values: "" / "off" / "false" / "0" (the default — no
	// equalization, the symbol stream is untouched) or "on" / "true" / "1" /
	// "cma" (remove residual inter-symbol interference — RRC mismatch, a
	// fractional timing error, mild multipath — on the symbol stream ahead of
	// the differential decode, so a burst the ISI would otherwise corrupt still
	// satisfies the outer RS). Helps ISI-limited channels; neutral-to-slightly-
	// noisy on a purely AWGN-limited one, so it is opt-in. Ignored for
	// non-P25-Phase-2 protocols.
	P25Phase2Equalizer string `yaml:"p25_phase2_equalizer"`
	// P25Phase2DCBlock enables a first-order DC-removal high-pass on the
	// P25 Phase 2 traffic-channel receiver — the same zero-IF LO-spur
	// stage the P25 Phase 1 and TETRA voice receivers run. Recognised
	// values: "" / "off" / "false" / "0" (the default — the IQ stream is
	// untouched) or "on" / "true" / "1" (strip the static DC spur a
	// zero-IF front end leaves on an on-channel voice DDC before the
	// demod; the ~1 Hz corner leaves the 6000-baud modulation untouched).
	// Ignored for non-P25-Phase-2 protocols.
	P25Phase2DCBlock string `yaml:"p25_phase2_dc_block"`
	// P25Phase2ClockMode selects the symbol-timing-recovery strategy
	// for the P25 Phase 2 receiver. Recognised values: "" /
	// "gardner" / "on" (the new default — non-data-aided Gardner
	// loop; recommended for live SDR captures) or "naive" / "off"
	// (decimate every sps-th sample; works on sample-aligned
	// synthesized IQ). Ignored for non-P25-Phase-2 protocols.
	P25Phase2ClockMode string `yaml:"p25_phase2_clock_mode"`
	// TETRAClockMode mirrors P25Phase2ClockMode for the TETRA
	// receiver. Recognised values: "" / "gardner" / "on" (the new
	// default) or "naive" / "off". Ignored for non-TETRA protocols.
	TETRAClockMode string `yaml:"tetra_clock_mode"`
	// TETRATrafficLMS enables the midamble-trained SnapshotLMS equalizer
	// on the TETRA traffic-burst soft path (the #1001 follow-up lever;
	// the voice composer trains on the known NTS1/NTS2 midamble per burst,
	// freezes the taps, and re-derives the soft TCH/S LLRs from the
	// equalized symbols). Recognised values: "" / "off" / "false" / "0"
	// (the default — byte-for-byte the historical soft path) or "on" /
	// "true" / "1". Opt-in: per CLAUDE.md the GT_TETRA_LMS capture A/B is
	// the gate for ever defaulting it on. Ignored for non-TETRA protocols.
	TETRATrafficLMS string `yaml:"tetra_traffic_lms"`
	// NXDNViterbiMode enables the K=5 ½-rate Viterbi FEC decoder
	// on the NXDN CAC region. Recognised values: "" / "spec" (the
	// new default — full NXDN-TS-1-A §4.5.1.1 outbound CAC chain),
	// "on" / "true" / "1" (intermediate 92-dibit K=5 Viterbi path
	// for older MMDVMHost / DSDcc fixtures), or "off" / "false" /
	// "0" (legacy 44-dibit raw-CAC path, opt-out for pre-stripped
	// fixtures). Ignored for non-NXDN protocols.
	NXDNViterbiMode string `yaml:"nxdn_viterbi_mode"`
	// NXDNSoftDecision enables the soft-decision demod path on the NXDN
	// receiver (feature-parity port of p25_phase2_soft_decision).
	// Recognised values: "" / "off" / "false" / "0" (the default — the
	// hard slicer, byte-for-byte the historical behaviour) or "on" /
	// "true" / "1" (derive per-bit LLRs from the 4-level soft symbols and
	// run the spec CAC decode through a true per-bit soft Viterbi,
	// recovering the coding gain the hard slicer discards on marginal
	// signals). Effective with the default nxdn_viterbi_mode ("spec");
	// the legacy off/on fixture modes always decode hard. Ignored for
	// non-NXDN protocols.
	NXDNSoftDecision string `yaml:"nxdn_soft_decision"`
	// NXDNAFC enables the post-clock coarse carrier-offset correction on
	// the NXDN receiver (the DMR issue #836 CoarseAFC, ported opt-in).
	// Recognised values: "" / "off" / "false" / "0" (the default — no
	// carrier correction, byte-for-byte the historical behaviour) or
	// "on" / "true" / "1" (track and subtract the tuner-ppm DC bias from
	// the recovered symbols, recentring the 4-level eye). Off by default
	// — unlike DMR/P25 — because NXDN's CAC carries no air-interface
	// whitening, and its long constant-dibit runs make the plain coarse
	// tracker drift onto the data mean (the issue #402 mode), collapsing
	// CAC CRC yield on a clean, centred signal. Turn on only for a rig
	// with a real tuner frequency error. Ignored for non-NXDN protocols.
	NXDNAFC string `yaml:"nxdn_afc"`
	// NXDNDeviationHz overrides the peak frequency deviation (Hz)
	// the NXDN receiver's slicer is calibrated against. The Common
	// Air Interface spec value is 1800 Hz (matched against the
	// FM-discriminator output level so live captures slice
	// correctly). Some on-air transmitters deviate from spec —
	// captures whose dibit distribution is bimodal (outer ±3 levels
	// dominate, inner ±1 underrepresented) usually want a higher
	// value (e.g., 2400 Hz). Zero / unset uses the spec default.
	// Ignored for non-NXDN protocols.
	NXDNDeviationHz float64 `yaml:"nxdn_deviation_hz,omitempty"`
	// EDACSBCHMode enables the BCH(40, 28, 2) FEC layer on the
	// EDACS CCW. Recognised values: "" / "on" / "true" / "1" (the
	// new default — 40-bit on-wire BCH decode with single/double-
	// bit correction) or "off" / "false" / "0" (legacy pre-stripped
	// 40-bit CCW, opt-out for pre-stripped fixtures). Ignored for
	// non-EDACS protocols.
	EDACSBCHMode string `yaml:"edacs_bch_mode"`
	// MPT1327BCHMode enables the BCH(63, 38) FEC layer on the MPT
	// 1327 codeword. Recognised values: "" / "on" / "true" / "1"
	// (the new default — 64-bit on-wire BCH decode) or "off" /
	// "false" / "0" (legacy 38-bit pre-stripped codeword, opt-out
	// for pre-stripped fixtures). Ignored for non-MPT-1327
	// protocols.
	MPT1327BCHMode string `yaml:"mpt1327_bch_mode"`
	// MPT1327CWSCTolerance sets the Hamming-distance threshold the
	// Process adapter uses when scanning for the 16-bit Codeword
	// Synchronisation Code that precedes every MPT 1327 message.
	// Recognised values: "" → default 2-bit tolerance (matches
	// commercial MPT 1327 receivers on noisy on-air captures);
	// "0" / "exact" / "off" → exact match (use for pre-stripped
	// synthesized fixtures); a decimal integer in [0, 15] for
	// custom thresholds. Ignored for non-MPT-1327 protocols.
	MPT1327CWSCTolerance string `yaml:"mpt1327_cwsc_tolerance"`
	// MotorolaBCHMode is OBSOLETE and ignored: it gated a
	// BCH(64,16,11) layer the real SmartNet air interface never had
	// (issue #1143). The key is still accepted so existing configs
	// keep loading; the real OSW FEC (interleave + parity ECC +
	// CRC-10) always runs.
	MotorolaBCHMode string `yaml:"motorola_bch_mode"`
	// MotorolaBandPlan selects the SmartNet channel-number →
	// frequency table for Motorola Type II systems. Recognised
	// values (case-insensitive): "" / "800" / "800_standard" (the
	// default — the domestic 800 MHz plan), "800_rebanded" /
	// "800_reband", "800_splinter", "900", and the custom VHF/UHF plan
	// ("custom" / "obt" / "400" / "400_custom" / "vhf" / "uhf" — all
	// aliases). The custom plan requires MotorolaCustomBandPlan. Ignored
	// for non-Motorola protocols.
	MotorolaBandPlan string `yaml:"motorola_band_plan"`
	// MotorolaCustomBandPlan supplies the base frequency, spacing and
	// base-channel offset for a VHF/UHF (OBT) SmartNet / SmartZone system,
	// whose channel-number → frequency mapping is not a fixed formula.
	// REQUIRED when MotorolaBandPlan selects the custom plan; ignored
	// otherwise. See MotorolaCustomBandPlanConfig.
	MotorolaCustomBandPlan *MotorolaCustomBandPlanConfig `yaml:"motorola_custom_band_plan"`
	// DStarFECMode selects how the D-STAR header after each frame
	// sync is read. "" / "on" / "true" / "1" (the default since
	// #1261): the 660-bit on-air FEC section (K=3 rate-1/2 code,
	// 24-column interleave, x^7+x^4+1 scrambler), which is what every
	// D-STAR radio sends. "off" / "false" / "0": 328 unencoded header
	// bits, for input de-FEC'd elsewhere. Ignored for non-D-STAR
	// protocols.
	DStarFECMode string `yaml:"dstar_fec_mode"`

	// P25BandPlan seeds the Phase 1 receiver's BandPlan with static
	// IdentifierUpdate slot entries — the operator's escape hatch for
	// sites that route grants through a channel ID they never
	// broadcast an IDEN_UP TSBK for (issue #345). Over-the-air
	// IDEN_UPs take precedence; entries here are the startup floor.
	// Ignored for non-P25-Phase-1 protocols.
	P25BandPlan []P25BandPlanEntryConfig `yaml:"p25_band_plan"`

	// DMRBandPlan maps the 12-bit Logical (Physical) Channel Number (LCN)
	// carried in each DMR Tier III voice-grant CSBK to a downlink frequency.
	// REQUIRED for T3 voice — T3 grants reference a channel by LCN, not
	// an absolute frequency, so without this plan every grant is
	// dropped with decode.error stage=no-bandplan. Provide exactly one
	// of `linear` (regular base+spacing grid) or `table` (explicit
	// LCN→Hz list). Ignored for non-dmr protocols.
	DMRBandPlan *DMRBandPlanConfig `yaml:"dmr_band_plan"`

	// NXDNBandPlan maps the traffic-channel number carried in each NXDN
	// VCALL_ASSGN message to a downlink frequency. Required for NXDN
	// voice follow — NXDN grants reference a channel by number, not an
	// absolute frequency, so without this plan every voice grant is
	// dropped. Provide exactly one of `linear` (regular base+spacing
	// grid) or `table` (explicit channel→Hz list). Ignored for non-nxdn
	// protocols.
	NXDNBandPlan *NXDNBandPlanConfig `yaml:"nxdn_band_plan"`

	// EncryptionKeys lists operator-supplied decryption keys for this
	// system. GopherTrunk decrypts only with keys the operator
	// already holds and is authorized to use — it performs no key
	// recovery. Today only DMR ARC4/RC4 ("Enhanced Privacy") is
	// recognised; the per-key `algorithm` field keeps the schema open
	// so AES can be added later without a config break. Ignored for
	// protocols without an encryption decoder. See issue #276.
	EncryptionKeys []EncryptionKeyConfig `yaml:"encryption_keys"`

	// EncryptionKeyFiles loads more decryption keys from KFDtool encrypted
	// key containers (.ekc), so the keys stay encrypted at rest instead of
	// sitting in this file (issue #1305). The daemon decrypts each at
	// startup and adds its traffic keys (TEKs) to EncryptionKeys; an
	// encryption_keys entry with the same key_id wins. The decrypted keys
	// are held in memory only, never written back to the config.
	EncryptionKeyFiles []EncryptionKeyFileConfig `yaml:"encryption_key_files"`

	// EncryptedCalls controls how the engine allocates scarce voice SDRs
	// to encrypted calls on this system, so a few long encrypted calls
	// can't monopolize a limited voice pool and starve clear traffic.
	// Per-system so an operator can run "metadata" on one system and
	// "follow" / "ignore" on another. Empty mode = "follow" (the
	// pre-issue-711 behaviour). Issue #711.
	EncryptedCalls EncryptedCallsConfig `yaml:"encrypted_calls"`

	// DataCalls controls whether data (non-voice) grants on this system
	// take a voice SDR. Empty mode = "follow" (the behaviour before issue
	// #1429).
	DataCalls DataCallsConfig `yaml:"data_calls"`
}

// P25BandPlanEntryConfig is one operator-supplied IDEN_UP slot seed
// for the Phase 1 receiver. ChannelID is the 4-bit IDEN_UP slot index
// (0..15). BaseHz / SpacingHz / TxOffsetHz / BandwidthHz mirror the
// on-air IDEN_UP fields per TIA-102.AABF — see
// internal/radio/p25/phase1/identifier.go for the bit layout. Most
// operators only need to populate ChannelID + BaseHz + SpacingHz +
// TxOffsetHz; BandwidthHz is informational and BandPlan.Frequency
// does not consult it. SlotsPerCarrier marks a TDMA (Phase 2 voice)
// channel ID: 2 or 4 logical channels per carrier, so a grant's channel
// number is divided by it (the IDEN_UP_TDMA channel type, issue #1273);
// 0 or 1 is FDMA.
type P25BandPlanEntryConfig struct {
	ChannelID       uint8  `yaml:"channel_id"`
	BaseHz          uint64 `yaml:"base_hz"`
	SpacingHz       uint32 `yaml:"spacing_hz"`
	TxOffsetHz      int64  `yaml:"tx_offset_hz"`
	BandwidthHz     uint32 `yaml:"bandwidth_hz"`
	SlotsPerCarrier uint8  `yaml:"slots_per_carrier"`
}

// MotorolaCustomBandPlanConfig is the operator-supplied VHF/UHF (OBT —
// "Other Band Trunking") SmartNet / SmartZone band plan. On 800/900 MHz the
// channel-number → frequency mapping is a fixed formula, but VHF (136–174 MHz)
// and UHF (380–512 MHz) SmartNet systems each define their own, so the operator
// supplies the base frequency, channel spacing and base-channel offset — the
// same four values RadioReference publishes and trunk-recorder's SmartnetParser
// consumes. A channel number ch resolves to base_hz + spacing_hz × (ch − offset).
// REQUIRED when motorola_band_plan selects the custom plan.
type MotorolaCustomBandPlanConfig struct {
	// BaseHz is the downlink frequency of the base channel (the channel
	// numbered Offset).
	BaseHz uint32 `yaml:"base_hz"`
	// HighHz is the downlink frequency of the highest channel in the plan,
	// inclusive. It bounds which command values read as channel numbers — a
	// SmartNet grant is "group + channel" with no opcode, so too wide a range
	// makes control commands decode as bogus grants.
	HighHz uint32 `yaml:"high_hz"`
	// SpacingHz is the channel step, commonly 12500 or 25000.
	SpacingHz uint32 `yaml:"spacing_hz"`
	// Offset is the channel number that maps to BaseHz. OBT systems rarely
	// number from 0; 380 is a common base offset.
	Offset uint16 `yaml:"offset"`
}

// DMRBandPlanConfig is the operator-supplied DMR Tier III LCN→frequency
// band plan for a system. Exactly one of Linear or Table must be set
// (enforced by Config.Validate). See internal/radio/dmr/tier3/bandplan.go
// for the resolution math.
type DMRBandPlanConfig struct {
	Linear *DMRLinearBandPlanConfig      `yaml:"linear"`
	Table  []DMRBandPlanTableEntryConfig `yaml:"table"`
}

// DMRLinearBandPlanConfig lays channels out on a regular grid:
// freq = base_hz + (lcn - offset) × spacing_hz. Set offset=1 for the
// common case of sites that number LCNs from 1.
type DMRLinearBandPlanConfig struct {
	BaseHz    uint32 `yaml:"base_hz"`
	SpacingHz uint32 `yaml:"spacing_hz"`
	Offset    int8   `yaml:"offset"`
}

// DMRBandPlanTableEntryConfig is one explicit LCN→downlink-frequency
// mapping for sites whose channels don't fall on a regular grid.
type DMRBandPlanTableEntryConfig struct {
	LCN    uint16 `yaml:"lcn"`
	FreqHz uint32 `yaml:"freq_hz"`
}

// NXDNBandPlanConfig is the operator-supplied NXDN traffic-channel →
// frequency band plan for a system. Exactly one of Linear or Table
// must be set (enforced by Config.Validate). See
// internal/radio/nxdn/bandplan.go for the resolution math.
type NXDNBandPlanConfig struct {
	Linear *NXDNLinearBandPlanConfig      `yaml:"linear"`
	Table  []NXDNBandPlanTableEntryConfig `yaml:"table"`
}

// NXDNLinearBandPlanConfig lays channels out on a regular grid:
// freq = base_hz + (channel - offset) × spacing_hz. Set offset=1 for
// sites that number channels from 1.
type NXDNLinearBandPlanConfig struct {
	BaseHz    uint32 `yaml:"base_hz"`
	SpacingHz uint32 `yaml:"spacing_hz"`
	Offset    int8   `yaml:"offset"`
}

// NXDNBandPlanTableEntryConfig is one explicit channel→downlink-frequency
// mapping for sites whose channels don't fall on a regular grid.
type NXDNBandPlanTableEntryConfig struct {
	Channel uint16 `yaml:"channel"`
	FreqHz  uint32 `yaml:"freq_hz"`
}

// EncryptionKeyConfig is one operator-supplied decryption key for a
// trunking system (or a conventional scan-list channel). KeyID matches
// the key identifier the radios carry in the protocol's privacy header,
// so a system that rotates between several keys still resolves to the
// right one. Key is the raw key hex-encoded; surrounding whitespace,
// internal spaces, and an optional "0x" prefix are tolerated. For the
// NXDN scrambler (algorithm "scrambler") Key is the radio's 15-bit key
// as a decimal number 1..32767, the way the codeplug shows it ("0x" hex
// is accepted too); KeyBytes returns it as two big-endian bytes.
//
// Talkgroup, when non-zero, scopes the entry to calls on that talkgroup:
// systems that program every talkgroup with the same key ID but a
// different key (issue #1261 — an NXDN site where TG 21 and TG 10 both
// carry key ID 0 with different scrambler keys) list one entry per
// talkgroup. A talkgroup entry wins over an unscoped entry with the same
// key ID; 0 (the default) matches every talkgroup, as before.
type EncryptionKeyConfig struct {
	KeyID     uint16 `yaml:"key_id"`
	Talkgroup uint32 `yaml:"talkgroup,omitempty"`
	Algorithm string `yaml:"algorithm"`
	Key       string `yaml:"key"`
}

// EncryptionKeyScope identifies one encryption_keys entry for duplicate
// detection: a key ID, optionally scoped to one talkgroup (0 = any).
type EncryptionKeyScope struct {
	KeyID     uint16
	Talkgroup uint32
}

// Scope is k's (key ID, talkgroup) identity.
func (k EncryptionKeyConfig) Scope() EncryptionKeyScope {
	return EncryptionKeyScope{KeyID: k.KeyID, Talkgroup: k.Talkgroup}
}

// String renders the scope for error messages: "key_id 3" or
// "key_id 0 / talkgroup 21".
func (s EncryptionKeyScope) String() string {
	if s.Talkgroup == 0 {
		return fmt.Sprintf("key_id %d", s.KeyID)
	}
	return fmt.Sprintf("key_id %d / talkgroup %d", s.KeyID, s.Talkgroup)
}

// EncryptionKeyFileConfig is one KFDtool key container to load keys from.
type EncryptionKeyFileConfig struct {
	// Path is the .ekc file.
	Path string `yaml:"path"`
	// Password unlocks the container. Leave it (and PasswordEnv) empty to
	// be asked for it on the terminal at startup.
	Password string `yaml:"password"`
	// PasswordEnv names an environment variable holding the password.
	PasswordEnv string `yaml:"password_env"`
	// Keyset loads only the keys of this KFD keyset ID; 0 loads every
	// keyset, and where two keysets share a key ID the active one wins.
	Keyset int `yaml:"keyset"`
}

// Validate checks one key file entry on its own.
func (f EncryptionKeyFileConfig) Validate() error {
	if strings.TrimSpace(f.Path) == "" {
		return fmt.Errorf("path is required")
	}
	if f.Password != "" && f.PasswordEnv != "" {
		return fmt.Errorf("password and password_env are mutually exclusive")
	}
	if f.Keyset < 0 {
		return fmt.Errorf("keyset %d must be 0 (all keysets) or a keyset ID", f.Keyset)
	}
	return nil
}

// KeyBytes decodes Key: hex, with surrounding whitespace, internal spaces
// and an optional 0x prefix tolerated (the same rule validation applies).
func (k EncryptionKeyConfig) KeyBytes() ([]byte, error) {
	if k.NormalizedAlgorithm() == "scrambler" {
		v, err := parseScramblerKey(k.Key)
		if err != nil {
			return nil, err
		}
		return []byte{byte(v >> 8), byte(v)}, nil
	}
	return decodeHexKey(k.Key)
}

// parseScramblerKey reads an NXDN scrambler key: decimal 1..32767 (the
// codeplug's representation), or hex with a 0x prefix.
func parseScramblerKey(s string) (uint16, error) {
	t := strings.TrimSpace(s)
	if t == "" {
		return 0, fmt.Errorf("key is empty")
	}
	v, err := strconv.ParseUint(t, 0, 32)
	if err != nil {
		return 0, fmt.Errorf("a scrambler key is a decimal number 1..32767 (the radio's 15-bit key), got %q", s)
	}
	if v < 1 || v > 32767 {
		return 0, fmt.Errorf("scrambler key %d outside 1..32767", v)
	}
	return uint16(v), nil
}

// Validate checks one key on its own: a supported algorithm and a hex key
// of a length the algorithm's decoder accepts (DES 8 bytes, TDES 16 or 24,
// AES 16 or 32, the RC4 family 1..32). Duplicate key IDs are a property of
// the whole list and are checked by the caller (system validation,
// `replay -key`).
func (k EncryptionKeyConfig) Validate() error {
	alg := k.NormalizedAlgorithm()
	switch alg {
	case "rc4", "des", "tdes", "aes":
		// supported: the RC4 family (DMR Enhanced Privacy / P25 ADP) and
		// the P25 OFB family (DES-OFB, two-/three-key TDES, AES-128/256)
	case "scrambler":
		// the NXDN 15-bit scrambler: a decimal key, not hex
		if k.KeyID > 63 {
			return fmt.Errorf("an NXDN scrambler key_id is 0..63 (the VCALL's 6-bit key ID), got %d", k.KeyID)
		}
		_, err := parseScramblerKey(k.Key)
		return err
	case "hytera-bp":
		// Hytera DMR "Basic Privacy": a 40-bit (5-byte) static-keystream key.
		b, err := decodeHexKey(k.Key)
		if err != nil {
			return err
		}
		if len(b) == 0 || len(b) > 5 {
			return fmt.Errorf("a hytera-bp key is 1..5 bytes (40-bit Basic Privacy; 2..10 hex digits), got %d bytes", len(b))
		}
		return nil
	case "":
		return fmt.Errorf("algorithm is required (use \"rc4\", \"adp\", \"des\", \"tdes\", \"aes\", \"scrambler\" or \"hytera-bp\")")
	default:
		return fmt.Errorf("unknown algorithm %q (use \"rc4\", \"adp\", \"des\", \"tdes\", \"aes\", \"scrambler\" or \"hytera-bp\")", k.Algorithm)
	}
	b, err := decodeHexKey(k.Key)
	if err != nil {
		return err
	}
	if want := EncryptionKeyLengths(alg); len(want) > 0 {
		okLen := false
		for _, w := range want {
			if len(b) == w {
				okLen = true
			}
		}
		if !okLen {
			return fmt.Errorf("a %s key is %s bytes (%s hex digits), got %d bytes", alg, joinInts(want), joinInts(scale(want, 2)), len(b))
		}
	}
	if len(b) > 32 {
		return fmt.Errorf("key is %d bytes, must be 1..32", len(b))
	}
	return nil
}

// NormalizedAlgorithm is the canonical lower-case algorithm name the
// decoders match on:
//   - "rc4" for every spelling of the RC4 family — "rc4" / "arc4" (DMR
//     Enhanced Privacy) and "adp" (P25 Advanced Digital Privacy, ALGID
//     0xAA, the same cipher keyed the same way);
//   - "des" for P25 DES-OFB (ALGID 0x81; "des", "des-ofb", "desofb");
//   - "tdes" for P25 Triple-DES (ALGID 0x83 two-key / 0x86 three-key;
//     "tdes", "3des", "triple-des" — the key length picks the variant);
//   - "aes" for P25 AES (ALGID 0x85 AES-128, 0x84 / 0x89 AES-256; "aes",
//     "aes-128", "aes-256", "aes128", "aes256" — the key length picks the
//     variant);
//   - "scrambler" for the NXDN 15-bit voice scrambler (SACCH VCALL cipher
//     type 1; "scrambler", "nxdn", "nxdn-scrambler", "type1");
//   - "hytera-bp" for Hytera DMR "Basic Privacy" — a 40-bit static-keystream
//     voice scramble ("hytera-bp", "hytera-basic-privacy", "hytera-basic").
func (k EncryptionKeyConfig) NormalizedAlgorithm() string {
	a := strings.ToLower(strings.TrimSpace(k.Algorithm))
	a = strings.NewReplacer("-", "", "_", "", " ", "").Replace(a)
	switch a {
	case "rc4", "arc4", "adp":
		return "rc4"
	case "des", "desofb":
		return "des"
	case "tdes", "3des", "tripledes", "des3":
		return "tdes"
	case "aes", "aes128", "aes256", "aesofb", "aes256ofb", "aes128ofb":
		return "aes"
	case "scrambler", "nxdn", "nxdnscrambler", "type1", "nxdntype1", "scramble":
		return "scrambler"
	case "hyterabp", "hyterabasicprivacy", "hyterabasic", "hyterabpdmr":
		return "hytera-bp"
	default:
		return a
	}
}

// APIConfig controls the HTTP REST + SSE + WebSocket and gRPC servers.
// Both addresses are TCP listen specifiers (":8080", "127.0.0.1:9000",
// etc.). An empty value disables that surface.
//
// Auth gates the write endpoints (end call, set talkgroup
// priority/lockout, retention sweep, tone-detector reset, scanner
// cockpit, audio cockpit). See APIAuthConfig for the policy modes;
// the default `auto` mode bypasses auth on loopback binds and
// requires a bearer token on public binds.
//
// AllowMutations is the legacy gate. Setting it to true logs a
// deprecation warning and maps to `auth.mode: disabled` so the
// daemon's existing wide-open behaviour is preserved.
type APIConfig struct {
	HTTPAddr       string        `yaml:"http_addr"`
	GRPCAddr       string        `yaml:"grpc_addr"`
	AllowMutations bool          `yaml:"allow_mutations"`
	Auth           APIAuthConfig `yaml:"auth"`
	// Rigctld, when non-empty, exposes the control SDR's tuning over
	// the Hamlib rigctld TCP wire protocol on this address. Lets
	// external amateur-radio tooling (Cloudlog, logging programs,
	// satellite trackers) read and set the daemon's frequency
	// without learning the GopherTrunk REST API. Defaults to empty
	// (off). Typical value: "127.0.0.1:4532" (the rigctld default
	// port). The server is read-only beyond SetFreq; PTT is
	// always reported as 0. Bind to loopback unless the network
	// is trusted — the protocol has no authentication.
	Rigctld string `yaml:"rigctld"`
	// CORS gates cross-origin browser requests. Off by default
	// (no Access-Control-* headers emitted). Enable when serving
	// the bundled web UI from a different origin than the daemon
	// (e.g. opening web/index.html via file:// → Origin: null, or
	// hosting the SPA on a separate static server).
	CORS APICORSConfig `yaml:"cors"`
	// TLSCert / TLSKey, when both set, switch both the HTTP and
	// gRPC servers to TLS. Paths point at PEM-encoded files on
	// disk that the daemon reads at start-up (rotation requires a
	// restart). Leave both empty for plain TCP (the default;
	// appropriate for loopback / private-network deployments).
	// See docs/hardening.md §"Transport encryption (TLS)".
	TLSCert string `yaml:"tls_cert"`
	TLSKey  string `yaml:"tls_key"`
}

// APICORSConfig configures cross-origin browser access to the HTTP
// API + WebSocket upgrade. Off by default; the daemon emits no
// Access-Control-* headers and rejects WS upgrades whose Origin
// header is not in AllowedOrigins.
//
// Common values:
//
//	["null"]                       allow web UI opened via file://
//	["http://laptop.local:8000"]   allow a specific static host
//	["*"]                          allow any origin (use with auth)
type APICORSConfig struct {
	// AllowedOrigins is the exact origin string the daemon
	// echoes back in Access-Control-Allow-Origin. Browsers send
	// the literal "null" for file:// loads. Use "*" to allow
	// any origin (must not be combined with credentials).
	AllowedOrigins []string `yaml:"allowed_origins"`
}

// APIAuthConfig configures bearer-token authentication on the HTTP
// API's mutation endpoints. See internal/api/AuthMode for the policy
// modes.
type APIAuthConfig struct {
	// Mode picks the auth policy. Recognised values:
	//   "" / "auto"     → auto (the default — require a token on
	//                     non-loopback binds, bypass on loopback)
	//   "required" / "on" → require a token on every mutation
	//   "disabled" / "off" → no auth, mutations wide open (the
	//                       legacy `allow_mutations: true` behaviour)
	Mode string `yaml:"mode"`
	// Token is the inline bearer token (compared via crypto/subtle).
	// Prefer TokenFile so the token doesn't live in config.yaml.
	Token string `yaml:"token"`
	// TokenFile is a path to a file containing the bearer token
	// (whitespace stripped). The daemon re-reads it on every
	// request so operators can rotate without a restart.
	TokenFile string `yaml:"token_file"`
	// TrustedNetworks is a list of CIDRs whose source addresses
	// bypass the token check under `auto` mode. Loopback
	// (127.0.0.1/32 and ::1/128) is implicitly trusted under
	// `auto` and does not need to be listed here.
	TrustedNetworks []string `yaml:"trusted_networks"`
}

// StorageConfig configures the SQLite call log. An empty Path disables
// persistence (the daemon still runs, just without a call history).
type StorageConfig struct {
	Path string `yaml:"path"`
	// CCCacheFile is the JSON cache used by the CC hunter. Empty disables.
	CCCacheFile string `yaml:"cc_cache_file"`
}

// RecordingsConfig configures the per-call voice recorder.
type RecordingsConfig struct {
	Dir        string `yaml:"dir"`
	SampleRate uint32 `yaml:"sample_rate"`
	// Format selects the per-call recording container: "wav" (default —
	// 16-bit mono PCM RIFF/WAVE) or "flac" (lossless FLAC, typically about
	// half the size for speech; plays natively in browsers and feeds the
	// same normalization / MP3-upload / web-playback paths).
	Format string `yaml:"format"`
	// Enhance is the opt-in "sound-good" voice enhancement chain. When
	// enabled it band-limits decoded digital voice to the telephone band,
	// warms the bright software-AMBE+2 timbre, runs the AGC to a louder
	// target, and (optionally) compresses — shaping BOTH the recorded WAV
	// and live monitoring. It deliberately trades a little faithfulness
	// for the cleaner/louder sound the rival decoders (OP25, Trunk
	// Recorder, DSDPlus) produce. Off by default; the faithful path is
	// byte-identical when disabled. Listed high so it's easy to find.
	Enhance  EnhanceConfig `yaml:"enhance"`
	WriteRaw bool          `yaml:"write_raw"`
	// MBEFiles additionally writes a dsd-fme-playable MBE sidecar per call
	// for protocols dsd-fme can play offline: <basename>.imb (P25 Phase 1
	// IMBE) / <basename>.amb (DMR / NXDN / P25 Phase 2 AMBE+2), in dsd-fme's
	// own cookie-headed container so `dsd-fme -r <file>` decodes it directly.
	// Unlike the flat .raw (write_raw), these need no external knowledge of
	// the frame size or protocol. TETRA ACELP / ProVoice / analog calls
	// produce no MBE file (dsd-fme has no playback mode for them).
	MBEFiles bool `yaml:"mbe_files"`
	// SkipEncrypted, when true, suppresses recording of calls flagged
	// encrypted that no encryption_keys entry decrypts (a call a configured
	// key covers is decrypted in-process and records as usual, #1261).
	// A call whose grant already signals encryption is never
	// opened; a call whose encryption is only discovered mid-stream has
	// its in-progress WAV/raw files closed and deleted. Live follow /
	// playback is unaffected. Default false (record everything).
	//
	// Note it also suppresses the completed-call broadcast backends
	// (webhook, rdioscanner, …) for encrypted calls: because the recorder
	// discards the call without publishing a CallComplete, no completed-call
	// event reaches those backends. Set skip_encrypted: false to deliver
	// encrypted calls (with their backfilled encryption / alg / key
	// metadata) to them. See issue #897.
	SkipEncrypted bool `yaml:"skip_encrypted"`
	// MuteEncrypted, when true, records and streams SILENCE for an encrypted
	// call that no configured encryption_keys entry decrypts, instead of the
	// vocoder's random-parameter rendering of the ciphertext — the behaviour
	// of every hardware scanner and of SDRTrunk / trunk-recorder / DSD-FME.
	// The .raw / .imb / .amb sidecars still hold the ciphertext frames and
	// the call is logged, uploaded and shown exactly as before; only the
	// PCM is silent. A call decrypted in-process (key configured for its key
	// id) is never muted. Default false (legacy: ciphertext through the
	// vocoder).
	MuteEncrypted bool `yaml:"mute_encrypted"`
	// MinDurationMs discards a finished recording whose decoded AUDIO is
	// shorter than this many milliseconds (issue #1288 §5): the files are
	// deleted and no CallComplete is published, so a sub-second key-up or a
	// one-frame false grant never reaches History, the uploaders or the
	// transcriber. Measured on the written audio, not the call's wall-clock
	// span (which includes hangtime). Applied per transmission segment.
	// 0 (default) keeps every non-empty recording, as before.
	MinDurationMs int `yaml:"min_duration_ms"`
	// CryptoCapturePath, when set, opts into the cryptolab crypto-frame
	// bridge: for each encrypted P25 Phase 1 superframe — and each
	// encrypted DMR voice superframe (issue #1187) — the voice composer
	// appends a JSON line {label, iv (Message Indicator), ct (encrypted
	// voice frames), algid, keyid, …} to this file. The artifact feeds
	// `gophertrunk cryptolab assess`, the security-test harness that attempts
	// decryption by every applicable method (keystream reuse, known plaintext,
	// default/weak keys, keystream-LFSR) and grades the deployment's
	// resistance. Empty (default) disables the capture entirely — no
	// extraction work runs on the voice path. Research/offline use.
	CryptoCapturePath string `yaml:"crypto_capture_path"`
	// Equalizer enables the per-call CMA blind equalizer that the FM
	// composer chain runs between the front-end LPF and the FM demod.
	// Off by default; useful when receiving simulcast systems with
	// multiple transmitters at slightly different arrival delays.
	Equalizer EqualizerConfig `yaml:"equalizer"`
	// Normalize enables per-call EBU R128 / BS.1770 loudness
	// normalization. When enabled, each finished recording is measured and
	// rewritten in place to a perceptual loudness target (true-peak
	// limited), so calls from different talkgroups/sources play back at a
	// consistent level. Off by default. This is post-processing of the
	// recorded WAV only; live monitoring/playback is unaffected.
	Normalize NormalizeConfig `yaml:"normalize"`
	// Dedup suppresses near-simultaneous duplicate recordings of the same call
	// heard on more than one monitored system — networked / simulcast sites
	// where the same talkgroup carries the same traffic, so a call is saved once
	// instead of once per site. Off by default. See DedupConfig.
	Dedup DedupConfig `yaml:"dedup"`
	// WarmDMRAudio selects the opt-in "ambe2-dmr-warm" vocoder for DMR
	// voice instead of the default "ambe2-dmr". It applies a gentle
	// output high-shelf that trims ~2 dB above ~1.5 kHz, softening the
	// bright/thin "digital" timbre of software AMBE+2 decode (issue #644).
	// It is a listener tone preference, not a codec-quality fix — the
	// residual synthetic character of low-bitrate AMBE+2 is intrinsic to
	// software decoding (only a DVSI hardware vocoder removes it). Off by
	// default; affects DMR only.
	WarmDMRAudio bool `yaml:"warm_dmr_audio"`
	// SpecAmplitudeEnhance toggles the spec-faithful §6.2 spectral-amplitude
	// enhancement for the software MBE-family vocoders (DMR AMBE+2 + P25 IMBE).
	// The spec-faithful form restores the π/ω₀ factor from TIA-102.BABA §6.2 /
	// mbelib's mbe_spectralAmpEnhance that the legacy form dropped, lifting the
	// high-band harmonic weights off the attenuate clamp (worst on small-L /
	// higher-pitched voices). Tri-state pointer: nil (unset) defaults ON, so
	// recorded + live audio gets the corrected envelope out of the box; set to
	// false to fall back to the legacy formula for an A/B comparison. Unlike
	// warm_dmr_audio this is a codec-correctness fix, not a tone preference, and
	// it affects DMR and P25 alike. On-air quality sign-off is still owed via
	// internal/voice/calibrate once reference WAVs are supplied.
	SpecAmplitudeEnhance *bool `yaml:"spec_amplitude_enhance"`
	// UnvoicedGain calibrates the vocoder's unvoiced (fricative / breath /
	// noise-band) level relative to a voiced harmonic of the same decoded
	// amplitude. 0 selects the default (5.49, the level mbelib synthesises
	// and every DSD-family decoder plays — measured 6–15 dB above the old
	// GopherTrunk scaling on the 10 Sep calibration pairs); 1 is the
	// equal-power spec reading; a negative value keeps the legacy scaling.
	UnvoicedGain float64 `yaml:"unvoiced_gain"`
	// VoiceProfile is an opt-in preset for the vocoder / enhancement
	// calibration knobs, so an operator picks a reference decoder's balance
	// by name instead of assembling the individual settings:
	//
	//   ""/"mbelib"  — the default: the mbelib / dsd-neo / DSD-FME calibration
	//                  (unvoiced_gain 5.49, enhance tilt 450 Hz).
	//   "op25"       — the OP25 / trunk-recorder balance (aliases
	//                  "trunk-recorder"): unvoiced_gain 1 (the spec's
	//                  equal-power reading, where OP25's imbe_vocoder sits)
	//                  and, when recordings.enhance is enabled, the
	//                  dsd-neo-matched radio tilt off and the rumble
	//                  high-pass at 100 Hz. Measured on the 10 Sep P25 A/B
	//                  (same 7-reply conversation decoded by both): long-term
	//                  log-spectral distance to OP25 3.6 dB → 2.7 dB from the
	//                  unvoiced level alone.
	//
	// The preset only fills knobs left at their zero/default value — an
	// explicit unvoiced_gain / enhance.tilt_hz / enhance.hpf_hz still wins.
	VoiceProfile string `yaml:"voice_profile"`
	// WriteCallJSON writes a trunk-recorder-compatible <basename>.json metadata
	// sidecar next to each recording (per WAV / per-transmission segment). It
	// carries the call's talkgroup, source, frequency, timing, flags, and the
	// per-talker srcList / freqList so the existing trunk-recorder parsers work
	// unchanged. Tri-state: unset (nil) defaults ON; set false to disable.
	WriteCallJSON *bool `yaml:"write_call_json,omitempty"`
	// FilenameTemplate customises the recording basename (no extension). Tokens
	// in braces are substituted per call: {date} (YYYYMMDD), {time} (HHMMSS),
	// {datetime} (YYYYMMDDTHHMMSS), {year} {month} {day}, {tg} (talkgroup/dest
	// id), {alpha} (talkgroup alpha tag, else id), {freq} (Hz), {src} (source
	// radio id), {ts} (timeslot), {proto}, {system}, {callid} (per-run serial).
	// All rendered in the display timezone. Empty selects the default
	// "{date}_{time}_{tg}" — e.g. 20260810_230041_1005479 — which drops the
	// timezone offset, source, and timeslot the older scheme put in every name
	// (they remain in the .json sidecar). Two calls that resolve to the same
	// basename (concurrent DMR TS1/TS2 on one talkgroup and second) are made
	// unique with a -2/-3 suffix, so a template need not include a disambiguator.
	FilenameTemplate string `yaml:"filename_template"`
	// PathTemplate customises the per-call directory tree under `dir`, using the
	// same tokens as FilenameTemplate plus "/" as the separator — e.g.
	// "{system}/{year}/{month}/{day}" for a trunk-recorder-style date tree.
	// Empty keeps the default layout: <system>/<talkgroup>/ for group calls and
	// <system>/individual/<dest-id>/ for individual calls. When set, the template
	// is used verbatim for every call (group and individual alike), so include
	// whatever grouping you want; the individual/group flag is still in the .json.
	PathTemplate string `yaml:"path_template"`
	// VoiceTapBufferChunks sizes the per-consumer buffer on the same-carrier
	// voice tap — the queue of post-DDC IQ chunks the control decoder fans to
	// each followed TETRA call. A deeper buffer absorbs more scheduling jitter
	// before a lagging voice consumer starts dropping IQ (the issue #402
	// "dropped IQ to a lagging voice consumer" starvation), at a small memory
	// cost: roughly depth × (post-DDC chunk length) × 8 bytes per active carrier
	// (concurrent same-carrier calls share one tap consumer, so the multiplier
	// is one, not one-per-call) — order tens to low-hundreds of KB. It is
	// headroom for bursty stalls, not a cure for sustained CPU starvation.
	// 0 selects the built-in default (128); the accepted range is 1..1024.
	VoiceTapBufferChunks int `yaml:"voice_tap_buffer_chunks"`
	// FMDeEmphasis selects the post-demod de-emphasis applied to analog-FM
	// voice recordings (the conventional scanner and analog SmartNet/Type II
	// voice channels — the composer's FM chain). Analog FM transmitters
	// pre-emphasize treble for SNR, so without the matching single-pole
	// low-pass the audio is harsh and hissy (issue #1184). Tokens: ""/"us"/
	// "75us" = 75 µs (North America, the default — matches the survey analog
	// path), "eu"/"50us" = 50 µs (Europe / most regions), "off"/"none"/"flat"
	// = disabled (flat response; only for capturing sub-audible signalling).
	// Digital-voice protocols decode through their vocoders and are unaffected.
	FMDeEmphasis string `yaml:"fm_deemphasis"`
	// FMAudioLowpassHz sets the post-demod audio low-pass corner (Hz) for
	// analog-FM voice. It band-limits the recovered audio to the voice band
	// AND acts as the anti-alias filter ahead of the decimation to the 8 kHz
	// PCM rate — without it, high-frequency FM noise folds back into the voice
	// band and the recording is broadband-noisy at full quieting (issue #1184).
	// 0 selects the default 3400 Hz; a negative value disables the filter.
	FMAudioLowpassHz int `yaml:"fm_audio_lowpass_hz"`
	// FMAudioHighpassHz sets the post-demod audio high-pass corner (Hz) for
	// analog-FM voice. It removes the DC bias a residual carrier-frequency
	// offset leaves after the FM discriminator AND the sub-audible CTCSS/DCS
	// squelch tones (67–250 Hz) that ride under the voice as a low hum — the
	// stage rtl_tcp / SDR# / openwebrx apply. It is the companion to
	// de-emphasis: de-emphasis boosts the low end, so without a high-pass it
	// makes that DC/tone louder, not softer (issue #1184). 0 selects the
	// default 300 Hz; a negative value disables the filter.
	FMAudioHighpassHz int `yaml:"fm_audio_highpass_hz"`
	// FMChannelBandwidthHz sets the analog-FM front-end channel bandwidth (Hz)
	// — the TOTAL width of the IF channel filter the composer's FM chain
	// applies to the IQ before the discriminator, the "bandwidth" SDR# / SDR++
	// expose for NFM (issue #1184). The complex low-pass is sized to ±half this
	// value, so 12500 selects a 12.5 kHz NFM channel (±6.25 kHz) and 25000 a
	// 25 kHz wideband channel (±12.5 kHz). A filter matched to a narrow channel
	// rejects the adjacent-channel energy and FM noise a wide filter passes
	// (cleaner audio on a tightly-deviated NFM radio); too narrow clips a
	// normally-deviated signal. 0 keeps the legacy front end (a 25 kHz channel,
	// ±12.5 kHz), so existing analog recordings are unchanged; the accepted
	// range is 2500..50000. Digital-voice protocols set their own channel-select
	// width and are unaffected.
	FMChannelBandwidthHz int `yaml:"fm_channel_bandwidth_hz"`
	// FMTrunkSquelch is the carrier squelch on trunked analog voice calls
	// (Motorola Type II / SmartNet, LTR, MPT 1327, analog EDACS; issue
	// #1408). The control channel says when such a call starts but nothing
	// says when the transmitter unkeys, so the voice chain watches its own
	// channel for a carrier, the way the scan list's noise squelch does: a
	// carrier quiets the FM discriminator and receiver noise never does, at
	// any gain. Only audio a carrier covers is recorded and streamed, and
	// only that counts as voice, so the call ends voice_hangtime_ms after
	// the carrier drops instead of recording the open channel until the
	// control channel gives the call up. It needs no setting. Unset = on;
	// false records everything on the frequency for as long as the call
	// lasts, as before (the A/B, and for a channel that carries something
	// that is not FM). Scan-list channels have their own noise_squelch.
	FMTrunkSquelch *bool `yaml:"fm_trunk_squelch,omitempty"`
}

// FM de-emphasis time constants for RecordingsConfig.FMDeEmphasis; the values
// mirror internal/dsp/filter's DeEmphasis75us / DeEmphasis50us but are declared
// here so the config package need not import the DSP layer.
const (
	FMDeEmphasis75us = 75 * time.Microsecond // North America (default)
	FMDeEmphasis50us = 50 * time.Microsecond // Europe / most other regions
)

// ParseFMDeEmphasis maps a recordings.fm_deemphasis token to its de-emphasis
// time constant. enabled is false for the "off" family; ok is false for an
// unrecognised token (the caller reports a config error). An empty string
// selects the North-America 75 µs default, matching the survey analog path.
func ParseFMDeEmphasis(s string) (tau time.Duration, enabled, ok bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "us", "75us", "75", "na":
		return FMDeEmphasis75us, true, true
	case "eu", "50us", "50":
		return FMDeEmphasis50us, true, true
	case "off", "none", "flat", "false":
		return 0, false, true
	default:
		return 0, false, false
	}
}

// EqualizerConfig is the YAML shape of the optional CMA equalizer in
// the per-call FM voice chain.
type EqualizerConfig struct {
	Enabled  bool    `yaml:"enabled"`
	Taps     int     `yaml:"taps"`      // default 8 when enabled
	StepSize float32 `yaml:"step_size"` // default 1e-4 when enabled
}

// NormalizeConfig is the YAML shape of the optional per-call loudness
// normalization. Defaults (applied when enabled and a field is zero):
// target -16 LUFS, true peak -1.5 dBTP, max gain ±12 dB.
type NormalizeConfig struct {
	Enabled      bool    `yaml:"enabled"`
	TargetLUFS   float64 `yaml:"target_lufs"`    // default -16.0 when enabled
	TruePeakDBTP float64 `yaml:"true_peak_dbtp"` // default -1.5 when enabled
	MaxBoostDB   float64 `yaml:"max_boost_db"`   // default 12.0 when enabled
	// ApplyTo selects which artifacts are normalized:
	//   "" / "recording" → rewrite the on-disk WAV (the distributed MP3,
	//                       encoded from that WAV, inherits the result)
	//   "distributed"    → leave the WAV pristine; normalize only the
	//                       outbound broadcast/stream MP3 copy
	//   "both"           → normalize the WAV and the distributed copy
	ApplyTo string `yaml:"apply_to"`
}

// AppliesToRecording reports whether the on-disk WAV should be normalized.
func (n NormalizeConfig) AppliesToRecording() bool {
	return n.Enabled && (n.ApplyTo == "" || n.ApplyTo == "recording" || n.ApplyTo == "both")
}

// AppliesToDistributed reports whether the outbound broadcast/stream MP3
// copy should be normalized in the broadcast subsystem.
func (n NormalizeConfig) AppliesToDistributed() bool {
	return n.Enabled && (n.ApplyTo == "distributed" || n.ApplyTo == "both")
}

// DedupConfig is the YAML shape of cross-site duplicate-recording suppression.
// When enabled, a call whose (talkgroup, source) was already recorded from a
// DIFFERENT monitored system within the window is skipped — so a call heard on
// several networked / simulcast sites is saved once instead of once per site. A
// re-key on the SAME system is always recorded. Keying on the source RID (which
// is globally unique in a network) means two genuinely different calls that
// happen to share a talkgroup number across systems still both record whenever
// their sources are known and differ.
type DedupConfig struct {
	Enabled bool `yaml:"enabled"`
	// WindowSeconds is how long a recorded call suppresses another system's copy
	// of the same (talkgroup, source); it should cover a typical over plus
	// inter-site skew. Default 60 when enabled.
	WindowSeconds int `yaml:"window_seconds"`
}

// Window returns the dedup suppression window, applying the 60 s default when
// enabled with an unset/invalid WindowSeconds.
func (d DedupConfig) Window() time.Duration {
	if d.WindowSeconds <= 0 {
		return 60 * time.Second
	}
	return time.Duration(d.WindowSeconds) * time.Second
}

// EnhanceConfig is the YAML shape of the opt-in voice enhancement chain
// (recordings.enhance). When Enabled, the recorder installs a
// post-vocoder chain — rumble high-pass, presence/warmth high-shelf,
// telephone-band low-pass, a louder AGC target, and an optional
// compressor — on the decoder it builds for each digital-voice call, so
// the chain shapes BOTH the recorded WAV and live monitoring. It trades
// strict faithfulness for the cleaner/louder subjective sound the rival
// decoders produce. Off by default; zero-value numeric fields backfill
// from the runtime defaults (see internal/voice/mbe.DefaultEnhancerConfig:
// HPF 250 Hz, LPF 3400 Hz, shelf 1.5 kHz/-2 dB, AGC target 22000).
type EnhanceConfig struct {
	Enabled bool `yaml:"enabled"`
	// HPFHz / LPFHz bound the output band (Hz). 0 ⇒ default; negative ⇒
	// that stage disabled.
	HPFHz float64 `yaml:"hpf_hz"`
	LPFHz float64 `yaml:"lpf_hz"`
	// TiltHz is the corner of the first-order "radio tilt" high-pass that
	// matches the measured dsd-neo / handset low-frequency shaping (see
	// mbe.EnhancerConfig.TiltHz). 0 ⇒ default 450; negative ⇒ disable.
	TiltHz float64 `yaml:"tilt_hz"`
	// ShelfHz / ShelfDB define the warmth high-shelf: ShelfDB dB of cut
	// above ShelfHz. ShelfDB ≤ 0 disables the shelf.
	ShelfHz float64 `yaml:"shelf_hz"`
	ShelfDB float64 `yaml:"shelf_db"`
	// AGCTarget overrides the decoder AGC peak target (int16 units, e.g.
	// 22000) so calls play back louder. 0 ⇒ default.
	AGCTarget float64 `yaml:"agc_target"`
	// Compress is the optional soft-knee compressor (default off).
	Compress CompressConfig `yaml:"compress"`
}

// CompressConfig is the YAML shape of the optional output compressor in
// the voice enhancement chain. Off by default.
type CompressConfig struct {
	Enabled     bool    `yaml:"enabled"`
	ThresholdDB float64 `yaml:"threshold_db"` // default -18 when enabled
	Ratio       float64 `yaml:"ratio"`        // default 2 when enabled
	AttackMs    float64 `yaml:"attack_ms"`    // default 5 when enabled
	ReleaseMs   float64 `yaml:"release_ms"`   // default 80 when enabled
	MakeupDB    float64 `yaml:"makeup_db"`    // default 0
}

// MetricsConfig toggles the Prometheus collector. The /metrics endpoint
// is mounted on the API HTTP server when both Enabled is true and the
// API HTTP address is configured.
type MetricsConfig struct {
	Enabled bool `yaml:"enabled"`
	// DetailedFEC opts into the per-protocol FEC correction-depth
	// histograms (today: gophertrunk_tetra_viterbi_corrections). Off by
	// default — the buckets only make sense to an operator profiling
	// on-air recovery margins against a known capture. See
	// docs/opt-in-features.md §5.
	DetailedFEC bool `yaml:"detailed_fec"`
}

// RetentionConfig configures the background sweeper that ages out call
// log rows and recorded files. Zero values disable the corresponding
// sweep; both can be active independently.
type RetentionConfig struct {
	CallLogDays int `yaml:"call_log_days"`
	// LogDays sweeps the decoder log tables (pager_log, aprs_log,
	// vessel_log, dsc_log, aircraft_log, mdc1200_log, fleetsync_log,
	// m17_log, location_log): rows older than this many days are deleted. Zero
	// (the default) disables the decoder-log sweep.
	LogDays   int    `yaml:"log_days"`
	FilesDays int    `yaml:"files_days"`
	Interval  string `yaml:"interval"` // Go duration string; default 1h
}

// ToneOutConfig describes paging-tone profiles to monitor. Empty
// Profiles disables the detector. Each ToneProfileConfig maps to one
// internal/voice/toneout.Profile.
type ToneOutConfig struct {
	Profiles []ToneProfileConfig `yaml:"profiles"`
}

// ToneProfileConfig is the YAML shape of one tone-out alarm.
//
//   - For two-tone sequential paging (most US fire/EMS) supply two
//     entries in `tones`: A-tone first, then B-tone.
//   - For single-tone supervision pages supply one tone.
//
// Durations are Go duration strings ("250ms", "1.5s"). MaxDuration
// of 0 disables the upper bound.
type ToneProfileConfig struct {
	Name               string                  `yaml:"name"`
	AlphaTag           string                  `yaml:"alpha_tag"`
	Tones              []ToneProfileToneConfig `yaml:"tones"`
	ToleranceHz        float64                 `yaml:"tolerance_hz"`
	MagnitudeThreshold float64                 `yaml:"magnitude_threshold"`
	MaxGap             string                  `yaml:"max_gap"`
	Cooldown           string                  `yaml:"cooldown"`
	System             string                  `yaml:"system"`
	GroupID            uint32                  `yaml:"group_id"`
}

// ToneProfileToneConfig is one tone within a profile sequence.
type ToneProfileToneConfig struct {
	FrequencyHz float64 `yaml:"frequency_hz"`
	MinDuration string  `yaml:"min_duration"`
	MaxDuration string  `yaml:"max_duration"`
}

func Default() Config {
	return Config{
		Log: LogConfig{Level: "info", Format: "text"},
		SDR: SDRConfig{SampleRate: 2_400_000},
		// HTTP API on by default so the bundled launcher's TUI /
		// web paths have something to attach to without an explicit
		// config edit. Loopback bind keeps the auth-disabled default
		// (see api.ParseAuthMode) safe out-of-the-box; operators on
		// a closed LAN flip this to ":8080" or a LAN IP.
		API: APIConfig{HTTPAddr: "127.0.0.1:8080"},
	}
}

func Load(path string) (Config, error) {
	cfg := Default()
	if path == "" {
		return cfg, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, fmt.Errorf("config %s: %w", path, err)
	}
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("config %s: %w\n  hint: check YAML syntax (indentation must be spaces, keys end with ':'). Run `gophertrunk config` to build/repair a config interactively.", path, err)
	}
	// Resolve every filesystem path the config carries against the
	// directory holding config.yaml, so a portable config can ship with
	// config-relative defaults (../recordings, ../data/calls.db, …) that
	// land under the operator's chosen data root regardless of platform
	// or current working directory. Absolute and env-expanded-to-absolute
	// paths pass through untouched (see resolvePaths).
	//
	// The base itself must be absolutized first: a relative -config path
	// (`gophertrunk -config config.yaml`) makes filepath.Dir relative, and
	// resolving against a relative base leaves every field relative — the
	// recorder then stores relative recording_path rows, which the audio
	// endpoint's absolute-path guard rejects (the "recording is unavailable
	// while the file exists" UI bug).
	base := filepath.Dir(path)
	if abs, err := filepath.Abs(base); err == nil {
		base = abs
	}
	cfg.resolvePaths(base)
	if err := cfg.Validate(); err != nil {
		return cfg, fmt.Errorf("config %s: %w", path, err)
	}
	return cfg, nil
}

// resolvePaths expands ~/$VAR/%VAR% references in every filesystem-path
// field and, when the result is still relative, anchors it to base (the
// directory containing the loaded config.yaml). Empty fields are left
// empty — they are "feature disabled" sentinels (storage.path,
// cc_cache_file, token_file, message_log.path) — and already-absolute
// paths are preserved, so existing absolute-path configs are unaffected.
func (c *Config) resolvePaths(base string) {
	resolve := func(p string) string {
		if p == "" {
			return ""
		}
		// Expand first, THEN test IsAbs: an expanded ${HOME}/x or
		// %USERPROFILE%\x is absolute and must not be re-anchored.
		p = pathutil.Expand(p)
		if p == "" || filepath.IsAbs(p) {
			return p
		}
		return filepath.Join(base, p)
	}

	c.Storage.Path = resolve(c.Storage.Path)
	c.Storage.CCCacheFile = resolve(c.Storage.CCCacheFile)
	c.Recordings.Dir = resolve(c.Recordings.Dir)
	c.Log.MessageLog.Path = resolve(c.Log.MessageLog.Path)
	c.Log.PowerLog.Path = resolve(c.Log.PowerLog.Path)
	c.Log.EventLog.Path = resolve(c.Log.EventLog.Path)
	c.Log.File.Path = resolve(c.Log.File.Path)
	c.API.Auth.TokenFile = resolve(c.API.Auth.TokenFile)
	if c.Baseband.AutoRecord.Dir != "" {
		c.Baseband.AutoRecord.Dir = resolve(c.Baseband.AutoRecord.Dir)
	}
	for i := range c.Baseband.Record {
		c.Baseband.Record[i].Dir = resolve(c.Baseband.Record[i].Dir)
	}
	for i := range c.Baseband.Replay {
		c.Baseband.Replay[i].File = resolve(c.Baseband.Replay[i].File)
	}
	for i := range c.Trunking.Systems {
		c.Trunking.Systems[i].TalkgroupFile = resolve(c.Trunking.Systems[i].TalkgroupFile)
		c.Trunking.Systems[i].RIDAliasFile = resolve(c.Trunking.Systems[i].RIDAliasFile)
	}
	for i := range c.SDR.SoapyRemote {
		p := c.SDR.SoapyRemote[i].DiversityCapture
		if p == "" {
			continue
		}
		r := resolve(p)
		// filepath.Join strips a trailing separator, but the branch recorder
		// uses it to tell "directory to drop timestamped captures into" from
		// "filename prefix" — keep the operator's intent visible.
		if strings.HasSuffix(p, "/") || strings.HasSuffix(p, string(os.PathSeparator)) {
			r += string(os.PathSeparator)
		}
		c.SDR.SoapyRemote[i].DiversityCapture = r
	}
}
