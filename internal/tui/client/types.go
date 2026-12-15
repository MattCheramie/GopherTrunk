// Package client is the TUI's network layer. It wraps the daemon's
// HTTP REST + SSE surfaces in typed methods so the bubbletea model
// can stay focused on rendering.
//
// DTO shapes mirror internal/api/types.go and internal/storage's
// CallRow, copied by value rather than imported so that the TUI
// stays a pure client of the wire protocol — `internal/tui` doesn't
// pull in the server-side packages.
package client

import (
	"encoding/json"
	"time"
)

// Health is the response shape of GET /api/v1/health.
type Health struct {
	Status string    `json:"status"`
	Now    time.Time `json:"now"`
}

// Version is the response shape of GET /api/v1/version.
type Version struct {
	Version string `json:"version"`
}

// SystemDTO mirrors api.SystemDTO.
type SystemDTO struct {
	Name            string   `json:"name"`
	Protocol        string   `json:"protocol"`
	ControlChannels []uint32 `json:"control_channels"`
	WACN            uint32   `json:"wacn,omitempty"`
	SystemID        uint16   `json:"system_id,omitempty"`
	RFSS            uint8    `json:"rfss,omitempty"`
	Site            uint8    `json:"site,omitempty"`

	// Per-protocol FEC opt-out surface (mirrors api.SystemDTO).
	// The TUI Settings panel renders these.
	TETRAColourCode        uint32  `json:"tetra_colour_code,omitempty"`
	TETRAChannel           string  `json:"tetra_channel,omitempty"`
	TETRAChannelCoding     string  `json:"tetra_channel_coding,omitempty"`
	TETRATrafficLMS        string  `json:"tetra_traffic_lms,omitempty"`
	LTRFCSMode             string  `json:"ltr_fcs_mode,omitempty"`
	LTRManchesterMode      string  `json:"ltr_manchester_mode,omitempty"`
	P25Phase1DemodMode     string  `json:"p25_phase1_demod_mode,omitempty"`
	P25Phase1SoftDecision  string  `json:"p25_phase1_soft_decision,omitempty"`
	P25Phase2TrellisMode   string  `json:"p25_phase2_trellis_mode,omitempty"`
	P25Phase2RSMode        string  `json:"p25_phase2_rs_mode,omitempty"`
	P25Phase2ScramblerMode string  `json:"p25_phase2_scrambler_mode,omitempty"`
	P25Phase2SoftDecision  string  `json:"p25_phase2_soft_decision,omitempty"`
	P25Phase2Equalizer     string  `json:"p25_phase2_equalizer,omitempty"`
	P25Phase2DCBlock       string  `json:"p25_phase2_dc_block,omitempty"`
	NXDNViterbiMode        string  `json:"nxdn_viterbi_mode,omitempty"`
	NXDNSoftDecision       string  `json:"nxdn_soft_decision,omitempty"`
	NXDNAFC                string  `json:"nxdn_afc,omitempty"`
	NXDNDeviationHz        float64 `json:"nxdn_deviation_hz,omitempty"`
	EDACSBCHMode           string  `json:"edacs_bch_mode,omitempty"`
	MPT1327BCHMode         string  `json:"mpt1327_bch_mode,omitempty"`
	MPT1327CWSCTolerance   string  `json:"mpt1327_cwsc_tolerance,omitempty"`
	MotorolaBCHMode        string  `json:"motorola_bch_mode,omitempty"`

	// Neighbors are the live adjacent (neighbour) sites the control channel
	// advertised (mirrors api.SystemDTO). The Systems panel shows the count;
	// the drill-in modal already lists them via the network report.
	Neighbors []NeighborDTO `json:"neighbors,omitempty"`
}

// NeighborDTO mirrors api.NeighborDTO — one adjacent site with resolved
// downlink/uplink frequencies.
type NeighborDTO struct {
	RFSS          uint8  `json:"rfss"`
	Site          uint8  `json:"site"`
	ChannelID     uint8  `json:"channel_id,omitempty"`
	ChannelNumber uint16 `json:"channel_number,omitempty"`
	DownlinkHz    uint32 `json:"downlink_hz,omitempty"`
	UplinkHz      uint32 `json:"uplink_hz,omitempty"`
	RFSSHex       string `json:"rfss_hex,omitempty"`
	SiteHex       string `json:"site_hex,omitempty"`
}

// TalkgroupDTO mirrors api.TalkgroupDTO.
type TalkgroupDTO struct {
	ID uint32 `json:"id"`
	// System is the trunking system whose talkgroup this is; "" = a record
	// that applies to every system (issue #1510).
	System      string `json:"system,omitempty"`
	AlphaTag    string `json:"alpha_tag"`
	Description string `json:"description,omitempty"`
	Tag         string `json:"tag,omitempty"`
	Group       string `json:"group,omitempty"`
	Mode        string `json:"mode,omitempty"`
	Priority    int    `json:"priority,omitempty"`
	Lockout     bool   `json:"lockout,omitempty"`
	Scan        bool   `json:"scan"`
}

// GrantDTO mirrors api.GrantDTO.
type GrantDTO struct {
	System        string `json:"system"`
	Protocol      string `json:"protocol"`
	GroupID       uint32 `json:"group_id"`
	SourceID      uint32 `json:"source_id"`
	FrequencyHz   uint32 `json:"frequency_hz"`
	ChannelID     uint8  `json:"channel_id,omitempty"`
	ChannelNumber uint16 `json:"channel_number,omitempty"`
	Timeslot      uint8  `json:"timeslot,omitempty"`
	Encrypted     bool   `json:"encrypted,omitempty"`
	Emergency     bool   `json:"emergency,omitempty"`
	DataCall      bool   `json:"data_call,omitempty"`
	AlgorithmID   uint8  `json:"algorithm_id,omitempty"`
	KeyID         uint16 `json:"key_id,omitempty"`
}

// ActiveCallDTO mirrors api.ActiveCallDTO.
type ActiveCallDTO struct {
	Grant        GrantDTO      `json:"grant"`
	Talkgroup    *TalkgroupDTO `json:"talkgroup,omitempty"`
	DeviceSerial string        `json:"device_serial"`
	StartedAt    time.Time     `json:"started_at"`
	LastHeardAt  time.Time     `json:"last_heard_at"`
	// Following is true when a voice tuner is decoding this call; false for a
	// call the control channel announced but no tuner is following.
	Following bool `json:"following"`
}

// CallRow mirrors storage.CallRow — the shape returned by GET
// /api/v1/calls/history.
type CallRow struct {
	ID             int64     `json:"id"`
	System         string    `json:"system"`
	Protocol       string    `json:"protocol"`
	GroupID        uint32    `json:"group_id"`
	SourceID       uint32    `json:"source_id"`
	FrequencyHz    uint32    `json:"frequency_hz"`
	Encrypted      bool      `json:"encrypted"`
	AlgorithmID    uint8     `json:"algorithm_id,omitempty"`
	KeyID          uint16    `json:"key_id,omitempty"`
	Emergency      bool      `json:"emergency"`
	DataCall       bool      `json:"data_call"`
	DeviceSerial   string    `json:"device_serial"`
	StartedAt      time.Time `json:"started_at"`
	EndedAt        time.Time `json:"ended_at,omitempty"`
	DurationMs     int64     `json:"duration_ms,omitempty"`
	EndReason      string    `json:"end_reason,omitempty"`
	TalkgroupAlpha string    `json:"talkgroup_alpha,omitempty"`
}

// HistoryFilter is the query-parameter shape for GET
// /api/v1/calls/history. Zero-valued fields are omitted from the
// outgoing query string.
type HistoryFilter struct {
	System    string
	GroupID   uint32
	Since     time.Time
	Until     time.Time
	Limit     int // 0 → server default (100)
	OnlyEnded bool
}

// Event is one decoded SSE event. Kind matches the events.Kind
// constants ("cc.locked", "grant", "call.start", …); Time is the
// envelope timestamp; Raw is the un-decoded JSON of the kind-
// specific payload, which the caller can decode into a typed
// payload as needed (Grant, Active, Tone, …).
type Event struct {
	Kind string
	Time time.Time
	Raw  json.RawMessage
}

// HuntStatusDTO mirrors the scalar fields of api.HuntStatus — the live
// system-discovery run snapshot from GET /api/v1/hunt. The full discovered
// system map is omitted here; the panel renders the summary counts.
type HuntStatusDTO struct {
	RunID      int    `json:"run_id"`
	State      string `json:"state"`
	Running    bool   `json:"running"`
	Mode       string `json:"mode"` // "hunt" | "survey"
	Phase      string `json:"phase"`
	Detail     string `json:"detail"`
	Sites      int    `json:"sites"`
	Talkgroups int    `json:"talkgroups"`
	SystemName string `json:"system_name"`
	// Signals is the survey inventory (empty for a plain hunt). Only the
	// fields the panel renders are decoded.
	Signals []HuntSignalDTO `json:"signals"`
	Error   string          `json:"error"`
}

// HuntSignalDTO mirrors the scalar fields of hunt.DetectedSignal the panel
// renders — one classified carrier from a survey run.
type HuntSignalDTO struct {
	FreqHz       uint32  `json:"freq_hz"`
	SNRDb        float32 `json:"snr_db"`
	OccupiedBwHz uint32  `json:"occupied_bw_hz"`
	Class        string  `json:"class"`
	Name         string  `json:"name,omitempty"`
	Service      string  `json:"service,omitempty"`
	Encrypted    bool    `json:"encrypted,omitempty"`
	EncType      string  `json:"enc_type,omitempty"`
	Wideband     bool    `json:"wideband,omitempty"`
}

// ScannerStatusDTO mirrors api.ScannerStatus — the unified scanner
// snapshot returned by GET /api/v1/scanner. Fields are zero-valued
// when the underlying subsystem isn't wired (e.g. no CC hunter →
// empty Systems list).
type ScannerStatusDTO struct {
	ScanMode string `json:"scan_mode"`
	// SystemScanModes lists the systems that set their own scan mode in
	// the config (trunking.systems[].scan_mode), name -> "all" / "list".
	// A flip of the global ScanMode does not change them.
	SystemScanModes     map[string]string     `json:"system_scan_modes,omitempty"`
	Systems             []SystemHuntStatusDTO `json:"systems"`
	Conventional        ConvScannerStatusDTO  `json:"conventional"`
	TalkgroupScanCount  int                   `json:"tg_scan_count"`
	TalkgroupTotalCount int                   `json:"tg_total"`
	// Hold is the active talkgroup hold (nil = scanning normally);
	// Avoids the live timed lockouts. Mirrors trunking.HoldState / Avoid.
	Hold   *TalkgroupHoldDTO   `json:"hold,omitempty"`
	Avoids []TalkgroupAvoidDTO `json:"avoids"`
}

// TalkgroupHoldDTO mirrors trunking.HoldState.
type TalkgroupHoldDTO struct {
	System    string    `json:"system,omitempty"`
	Talkgroup uint32    `json:"talkgroup"`
	Since     time.Time `json:"since"`
}

// TalkgroupAvoidDTO mirrors trunking.Avoid.
type TalkgroupAvoidDTO struct {
	System    string    `json:"system,omitempty"`
	Talkgroup uint32    `json:"talkgroup"`
	Until     time.Time `json:"until"`
}

// SystemHuntStatusDTO mirrors api.SystemHuntStatusDTO.
type SystemHuntStatusDTO struct {
	Name            string    `json:"name"`
	Protocol        string    `json:"protocol"`
	State           string    `json:"state"`
	AttemptedFreqHz uint32    `json:"attempted_freq_hz,omitempty"`
	AttemptIndex    int       `json:"attempt_index,omitempty"`
	TotalCandidates int       `json:"total_candidates,omitempty"`
	LockedFreqHz    uint32    `json:"locked_freq_hz,omitempty"`
	LockedAt        time.Time `json:"locked_at,omitempty"`
	NAC             uint16    `json:"nac,omitempty"`
	LastFailedAt    time.Time `json:"last_failed_at,omitempty"`
	BackoffMs       int       `json:"backoff_ms,omitempty"`
	LastGrantAt     time.Time `json:"last_grant_at,omitempty"`
	// WidebandSerial is set on a system a role: wideband dongle decodes:
	// it is never hunted, so the hold / retune keys skip it.
	WidebandSerial string `json:"wideband_serial,omitempty"`
	// WidebandGroup is the sdr.groups entry that dongle belongs to.
	WidebandGroup string `json:"wideband_group,omitempty"`
}

// ConvScannerStatusDTO mirrors api.ConvScannerStatusDTO.
type ConvScannerStatusDTO struct {
	Enabled      bool                   `json:"enabled"`
	State        string                 `json:"state,omitempty"`
	DeviceSerial string                 `json:"device_serial,omitempty"`
	CursorIndex  int                    `json:"cursor_index,omitempty"`
	Channels     []ConvChannelStatusDTO `json:"channels"`
	// WidebandChannels are the continuous sdr.devices[].conventional
	// channels (issue #1288), outside the scan list.
	WidebandChannels []WidebandConvChannelDTO `json:"wideband_channels"`
}

// WidebandConvChannelDTO mirrors api.WidebandConvChannelDTO.
type WidebandConvChannelDTO struct {
	Label          string    `json:"label"`
	FrequencyHz    uint32    `json:"frequency_hz"`
	Mode           string    `json:"mode"`
	Active         bool      `json:"active"`
	LastBreakAt    time.Time `json:"last_break_at,omitempty"`
	WidebandSerial string    `json:"wideband_serial"`
	CallSerial     string    `json:"call_serial"`
	TalkgroupID    uint32    `json:"talkgroup_id,omitempty"`
	Tone           string    `json:"tone,omitempty"`
	NAC            string    `json:"nac,omitempty"`
	Decoders       []string  `json:"decoders,omitempty"`
	Health         string    `json:"health,omitempty"`
	LastIQAt       time.Time `json:"last_iq_at,omitempty"`
	IQDrops        uint64    `json:"iq_drops,omitempty"`
}

// ConvChannelStatusDTO mirrors api.ConvChannelStatusDTO.
type ConvChannelStatusDTO struct {
	Index       int       `json:"index"`
	TalkgroupID uint32    `json:"talkgroup_id,omitempty"` // absent from a daemon older than #1479
	Label       string    `json:"label"`
	FrequencyHz uint32    `json:"frequency_hz"`
	Mode        string    `json:"mode"`
	Active      bool      `json:"active"`
	LockedOut   bool      `json:"locked_out,omitempty"`
	LastBreakAt time.Time `json:"last_break_at,omitempty"`
}

// SDRStatus mirrors api.sdr.SDRStatus — the per-device payload
// returned by GET /api/v1/devices and embedded in sdr.attached /
// sdr.detached SSE events.
type SDRStatus struct {
	Driver       string `json:"driver"`
	Serial       string `json:"serial"`
	Manufacturer string `json:"manufacturer,omitempty"`
	Product      string `json:"product,omitempty"`
	TunerName    string `json:"tuner_name,omitempty"`
	Role         string `json:"role"`
	Attached     bool   `json:"attached"`
	SampleRateHz uint32 `json:"sample_rate_hz,omitempty"`
	GainTenthDB  int    `json:"gain_tenth_db"`
	GainAuto     bool   `json:"gain_auto"`
	PPM          int    `json:"ppm"`
	BiasTee      bool   `json:"bias_tee"`
	Gains        []int  `json:"gains,omitempty"`
}

// Tone is the payload shape of a `tone.alert` event.
type Tone struct {
	Profile       string    `json:"profile"`
	AlphaTag      string    `json:"alpha_tag,omitempty"`
	System        string    `json:"system,omitempty"`
	GroupID       uint32    `json:"group_id,omitempty"`
	DeviceSerial  string    `json:"device_serial"`
	MatchedAt     time.Time `json:"matched_at"`
	FrequenciesHz []float64 `json:"frequencies_hz"`
}

// LockState is the payload of cc.locked / cc.lost events.
// FrequencyHz is always present; the other fields are protocol-
// specific.
type LockState struct {
	FrequencyHz uint32 `json:"FrequencyHz"`
	NAC         uint16 `json:"NAC,omitempty"`
	SystemID    uint32 `json:"SystemID,omitempty"`
	Repeater    string `json:"Repeater,omitempty"`
	MCC         uint16 `json:"MCC,omitempty"`
	MNC         uint16 `json:"MNC,omitempty"`
}

// HTTPError is returned by the REST methods on a non-2xx response.
// Status carries the HTTP code; Body carries up to a few hundred
// bytes of the response for the toast UI to show.
// RuntimeDTO mirrors api.RuntimeDTO. Consumed by the TUI's tabbed
// Settings inspector to render every configured feature, output,
// protocol surface, etc. — the touch-point inventory the operator
// expects to see in one place.
type RuntimeDTO struct {
	HTTPAddr       string `json:"http_addr,omitempty"`
	GRPCAddr       string `json:"grpc_addr,omitempty"`
	WSPath         string `json:"ws_path,omitempty"`
	SSEPath        string `json:"sse_path,omitempty"`
	MetricsPath    string `json:"metrics_path,omitempty"`
	AllowMutations bool   `json:"allow_mutations"`

	LogLevel  string `json:"log_level"`
	LogFormat string `json:"log_format"`
	Version   string `json:"version,omitempty"`

	StorageDBPath  string `json:"storage_db_path,omitempty"`
	StorageCCCache string `json:"storage_cc_cache,omitempty"`

	RetentionCallLogDays int           `json:"retention_call_log_days"`
	RetentionFilesDays   int           `json:"retention_files_days"`
	RetentionInterval    time.Duration `json:"retention_interval_ns"`

	RecordingDir           string `json:"recording_dir,omitempty"`
	RecordingSampleRate    int    `json:"recording_sample_rate"`
	RecordingWriteRaw      bool   `json:"recording_write_raw"`
	RecordingSkipEncrypted bool   `json:"recording_skip_encrypted"`
	RecordingEQEnabled     bool   `json:"recording_eq_enabled"`
	RecordingEQTaps        int    `json:"recording_eq_taps,omitempty"`
	RecordingEQStepSize    string `json:"recording_eq_step_size,omitempty"`

	AudioEnabled       bool     `json:"audio_enabled"`
	AudioDevice        string   `json:"audio_device,omitempty"`
	AudioSampleRate    int      `json:"audio_sample_rate"`
	AudioBufferMs      int      `json:"audio_buffer_ms"`
	AudioBackends      []string `json:"audio_backends"`
	AudioDisableFallbk bool     `json:"audio_disable_fallback"`

	SDRSampleRate int      `json:"sdr_sample_rate"`
	SDRBackends   []string `json:"sdr_backends"`

	ScannerScanMode          string `json:"scanner_scan_mode"`
	ScannerCCHuntEnabled     bool   `json:"scanner_cc_hunt_enabled"`
	ScannerCCHuntDwellMs     int    `json:"scanner_cc_hunt_dwell_ms"`
	ScannerCCHuntBackoffMs   int    `json:"scanner_cc_hunt_backoff_ms"`
	ScannerCCMaxBackoffMs    int    `json:"scanner_cc_max_backoff_ms"`
	ScannerManualTuneEnabled bool   `json:"scanner_manual_tune_enabled"`

	ToneProfiles []ToneProfileDTO `json:"tone_profiles,omitempty"`

	VocoderMap     map[string]string `json:"vocoder_map"`
	MetricsEnabled bool              `json:"metrics_enabled"`

	// ConfigPath is the path of the config.yaml backing the daemon,
	// or empty when the daemon was started without -config. The TUI
	// uses it to render the Settings panel as read-only when empty.
	ConfigPath string `json:"config_path,omitempty"`
	// StartupWarnings are the non-fatal observations the daemon
	// collected during NewDaemon. The Dashboard pins them as a
	// one-shot banner.
	StartupWarnings []string `json:"startup_warnings,omitempty"`

	// HiddenTabs lists the navigation tab keys the operator switched
	// off via web.tabs in config. The TUI filters these out of its tab
	// bar. Empty means every tab is shown.
	HiddenTabs []string `json:"hidden_tabs,omitempty"`
}

// ToneProfileDTO mirrors api.ToneProfileDTO.
type ToneProfileDTO struct {
	Name      string        `json:"name"`
	AlphaTag  string        `json:"alpha_tag,omitempty"`
	Cooldown  time.Duration `json:"cooldown_ns"`
	ToneCount int           `json:"tone_count"`
}

type HTTPError struct {
	Status int
	Method string
	URL    string
	Body   string
}

func (e *HTTPError) Error() string {
	return e.Method + " " + e.URL + ": " + httpCodeText(e.Status) + " — " + e.Body
}

func httpCodeText(code int) string {
	switch code {
	case 400:
		return "400 Bad Request"
	case 401:
		return "401 Unauthorized"
	case 404:
		return "404 Not Found"
	case 500:
		return "500 Internal Server Error"
	case 502:
		return "502 Bad Gateway"
	case 503:
		return "503 Service Unavailable"
	}
	return shortInt(code)
}

func shortInt(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [11]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
