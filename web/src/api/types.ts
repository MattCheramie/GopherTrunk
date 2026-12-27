// DTOs that mirror internal/tui/client/types.go. Only the shapes the
// SPA currently consumes are typed here; the daemon emits richer
// objects that we forward through `unknown` until a panel needs them.

export interface Health {
  status: string;
  version?: string;
  now: string;
  active_calls?: number;
  pool_attached_count?: number;
  pool_total_count?: number;
}

export interface Version {
  version: string;
}

export interface Mutations {
  allow_mutations: boolean;
}

export interface SystemDTO {
  name: string;
  protocol: string;
  control_channels?: number[];
  wacn?: number;
  system_id?: number;
  rfss?: number;
  site?: number;
  // NAC and LRA of the camped site, decoded live (P25). Absent until heard.
  nac?: number;
  lra?: number;
  // The camped site's advertised control channels (primary + secondaries),
  // decoded live from RFSS/Network Status and Secondary Control Channel
  // broadcasts. Absent until decoded.
  primary_control_channel?: SiteChannelDTO;
  secondary_control_channels?: SiteChannelDTO[];
  // TETRA network identity decoded live from the control channel (MLE-SYSINFO /
  // D-NWRK-BROADCAST). TETRA has no WACN/RFSS/Site, so the P25 fields above stay
  // zero and the UI shows these instead. MCC+MNC form the Mobile Network Identity
  // (MNI). has_tetra_identity distinguishes decoded from "not yet".
  tetra_mcc?: number;
  tetra_mnc?: number;
  tetra_location_area?: number;
  tetra_decoded_colour_code?: number;
  has_tetra_identity?: boolean;
  // Active DMR Tier III LCN→frequency band plan (configured or learned),
  // surfaced so the Systems panel can show how voice grants resolve. (#638)
  dmr_band_plan?: DMRBandPlanDTO;
  // Live adjacent (neighbour) sites decoded from the control channel (P25
  // Adjacent Site Status Broadcast). Empty/absent until one is heard.
  neighbors?: NeighborDTO[];
  // Decoded P25 IDEN_UP frequency-band table (channel id → base/spacing/offset),
  // overlaid live from the same topology snapshot as neighbors. Empty/absent
  // until an IDEN_UP is heard. (#814)
  frequency_bands?: BandPlanSlotDTO[];
}

// NeighborDTO mirrors api.NeighborDTO — one adjacent site with resolved
// downlink/uplink frequencies (zero when the band plan was not yet known).
export interface NeighborDTO {
  rfss: number;
  site: number;
  lra?: number;
  channel_id?: number;
  channel_number?: number;
  downlink_hz?: number;
  uplink_hz?: number;
  rfss_hex?: string;
  site_hex?: string;
  // Human-readable CFVA flag summary from the adjacent-status broadcast
  // (e.g. "valid,active"); absent when never observed.
  status?: string;
}

// SiteChannelDTO mirrors api.SiteChannelDTO — one advertised control channel
// of the camped site with band-plan-resolved frequencies.
export interface SiteChannelDTO {
  channel_id?: number;
  channel_number?: number;
  downlink_hz?: number;
  uplink_hz?: number;
}

// BandPlanSlotDTO mirrors api.BandPlanSlotDTO — one P25 IDEN_UP frequency-band
// entry (channel id → downlink base, spacing, and signed transmit offset).
export interface BandPlanSlotDTO {
  channel_id: number;
  base_hz: number;
  spacing_hz: number;
  bandwidth_hz?: number;
  tx_offset_hz?: number;
  access_tdma?: boolean;
}

// DMRBandPlanDTO mirrors api.DMRBandPlanDTO — exactly one of linear/table.
export interface DMRBandPlanDTO {
  linear?: { base_hz: number; spacing_hz: number; offset?: number };
  table?: { lcn: number; freq_hz: number }[];
}

export interface TalkgroupDTO {
  id: number;
  // system is the trunking system this talkgroup belongs to: two systems
  // can use one number for two talkgroups, so (system, id) names a row
  // (issue #1510). Absent: the record applies to every system.
  system?: string;
  alpha_tag?: string;
  description?: string;
  tag?: string;
  group?: string;
  mode?: string;
  priority?: number;
  lockout?: boolean;
  scan?: boolean;
  // discovered marks an auto-learned entry (Tag == "Discovered"). The UI badges
  // these and offers a "hide auto-discovered" filter to collapse the phantom
  // radio-ID entries the operator doesn't want cluttering the list.
  discovered?: boolean;
}

// RIDDTO mirrors api.RIDDTO. `configured` distinguishes a row backed
// by the operator's rid_alias_file (where alias / tag / owner are
// authoritative) from a row that only exists because the affiliation
// tracker observed it over the air. Live fields (last_seen,
// last_talkgroup, talker_alias, call_count) are zero/empty when the
// radio has not been seen since the daemon started.
export interface RIDDTO {
  id: number;
  alias?: string;
  description?: string;
  tag?: string;
  group?: string;
  owner?: string;
  priority?: number;
  lockout?: boolean;
  watch?: boolean;
  icon?: string;
  configured?: boolean;
  system?: string;
  protocol?: string;
  last_talkgroup?: number;
  talker_alias?: string;
  talker_alias_at?: string;
  talker_alias_unreliable?: boolean;
  call_count?: number;
  first_seen?: string;
  last_seen?: string;
}

export interface GrantDTO {
  system: string;
  protocol: string;
  group_id: number;
  source_id?: number;
  frequency_hz: number;
  channel_id?: number;
  channel_number?: number;
  // TDMA timeslot, 1-based: 1 = TS1, 2 = TS2 (DMR Tier III). Absent /
  // 0 for non-slotted protocols, where frequency alone identifies the
  // call.
  timeslot?: number;
  encrypted?: boolean;
  emergency?: boolean;
  data_call?: boolean;
  // P25 encryption metadata recovered from the in-call signalling.
  // Meaningful only when encrypted is true; on Phase 1 they arrive
  // after the grant via a `call.encryption` SSE event.
  algorithm_id?: number;
  key_id?: number;
}

export interface ActiveCallDTO {
  grant: GrantDTO;
  talkgroup?: TalkgroupDTO;
  device_serial: string;
  started_at: string;
  ended_at?: string;
  // Wall-clock of the most recent voice/grant activity on this call. It stops
  // advancing when the call goes quiet, so it is the freeze point for a "call
  // duration" that stops on end (vs an elapsed timer that keeps ticking from
  // started_at). Emitted by GET /api/v1/calls/active.
  last_heard_at?: string;
  // true when a voice tuner is decoding this call; false for a call the
  // control channel announced but no tuner is following (every voice device
  // busy). An unfollowed call has an empty device_serial.
  following?: boolean;
}

// One SDR in the pool, as GET /api/v1/devices (sdr.SDRStatus) sends it.
export interface DeviceDTO {
  serial: string;
  driver: string;
  product?: string;
  tuner_name?: string;
  role?: string;
  attached?: boolean;
  sample_rate_hz?: number;
  // The configured gain: tenths of a dB (an ESP-SDR board's gain index
  // ×10), or the AGC when gain_auto is set.
  gain_tenth_db?: number;
  gain_auto?: boolean;
  ppm?: number;
  bias_tee?: boolean;
}

// GET /api/v1/devices/{serial}/status: what a device's driver reports about
// it. Only the ESP-SDR driver reports one (espsdr.Status).
export interface DeviceStatusResponse {
  serial: string;
  driver: string;
  status: BoardStatusDTO;
}

export interface GPIOPinDTO {
  pin: number;
  // "Z" (off, high impedance), "0" (low) or "1" (high).
  state: string;
}

// An ESP-SDR board's status (internal/sdr/espsdr/status.go).
export interface BoardStatusDTO {
  // "serial": the burst firmware over a serial port; "ethernet": an
  // ESP32-S31 running the esp32s31-stream firmware.
  kind: "serial" | "ethernet";
  chip: string;
  connection: string;
  firmware?: {
    protocol: number;
    revision?: string;
    build_timestamp?: string;
    profile?: string;
    current: boolean;
    note?: string;
  };
  // "idle" | "bursts" | "stream" | "spectra"
  mode: string;
  sample_rate_hz: number;
  board_rate_hz?: number;
  center_hz: number;
  tuned_mhz?: number;
  ppm: number;
  gain: {
    mode: "agc" | "manual";
    index?: number;
    max: number;
    // The gain index the last stream / on-chip spectrum frame was taken at.
    frame_index?: number;
  };
  bandwidth_mhz: number;
  bits: number;
  has_gpio: boolean;
  gpio: GPIOPinDTO[];
  bursts?: { samples: number; delivered: number; damaged: number; clip_fraction: number };
  stream?: {
    samples: number;
    lost_samples: number;
    gaps: number;
    host_dropped: number;
    restarts: number;
    crc_errors?: number;
    stale?: number;
    duplicates?: number;
    invalid?: number;
    rail_fraction?: number;
  };
  board?: {
    transport: string;
    epoch: number;
    ip: string;
    ethernet_mbps: number;
    usb_connected: boolean;
    capture_overruns: number;
    ring_drops: number;
    transport_drops: number;
    dc_correction: boolean;
    dc_before: [number, number];
    dc_after: [number, number];
    dc_steps: number;
    uptime_seconds: number;
  };
  board_error?: string;
  stream_check?: string;
}

export interface AudioStatusDTO {
  backend_enabled: boolean;
  // Why the host-speaker backend failed to open, when audio.enabled was
  // set and it did; absent when healthy or intentionally off.
  backend_error?: string;
  sample_rate: number;
  volume: number;
  muted: boolean;
  recording_enabled: boolean;
  drops_total: number;
  // Live-stream publisher health (older daemons omit these).
  stream_subscribers?: number;
  stream_drops_total?: number;
  stream_tracked_grants?: number;
  // Decoded PCM samples the daemon's live path has received since it
  // started, counted whether or not anything was listening. 0 means no
  // voice has been decoded at all: nothing to play, nothing to record
  // (#1351). Absent on daemons older than this field.
  stream_samples_total?: number;
  // RFC 3339 time of the most recent decoded PCM; absent until the first.
  last_audio_at?: string;
}

// HuntStatus mirrors api.HuntStatus — the live system-discovery run snapshot
// from GET /api/v1/hunt. `system` carries the full discovered map when ready.
export interface HuntStatus {
  run_id: number;
  state: string;
  running: boolean;
  mode?: string; // "hunt" | "survey"
  phase?: string;
  detail?: string;
  sites: number;
  talkgroups: number;
  system_name?: string;
  signals?: DetectedSignal[];
  error?: string;
  system?: DiscoveredSystem;
  // Per-capture decode results from the live run, so the Hunt panel can
  // show what each surveyed candidate decoded to (or why it was skipped).
  reports?: CaptureReport[];
  gain_recommendations?: GainRecommendation[];
  gain_note?: string;
}

// GainRecommendation mirrors hunt.GainRecommendation — the best front-end gain
// found for one control channel by an auto-gain sweep.
export interface GainRecommendation {
  freq_hz: number;
  best_gain_tenth_db: number;
  best_error_rate: number;
  locked: boolean;
}

// CaptureReport mirrors hunt.CaptureReport — one candidate's decode outcome
// during a live hunt run.
export interface CaptureReport {
  path?: string;
  protocol?: string;
  confidence?: number;
  locked?: boolean;
  control_hz?: number;
  talkgroups?: number;
  skipped?: boolean;
  skip_reason?: string;
  error?: string;
  // identity_note explains a locked P25 capture whose WACN/System ID are still
  // blank (e.g. the Network Status Broadcast never decoded in the dwell).
  identity_note?: string;
}

// DiscoveredSystem mirrors hunt.DiscoveredSystem — the map a completed hunt
// produced. Only the fields the Hunt panel renders are typed.
export interface DiscoveredSystem {
  name?: string;
  protocol?: string;
  state?: string;
  county?: string;
  confidence?: number;
  // P25 / generic identity decoded live from the control channel. Zero/absent
  // ⇒ not yet observed.
  wacn?: number;
  system_id?: number;
  nac?: number;
  sites?: DiscoveredSite[];
  // Talkgroups and the IDEN_UP band plan accumulate as the control channel is
  // decoded — the human-readable map an operator uses to program a radio.
  talkgroups?: DiscoveredTalkgroup[];
  band_plan?: BandPlanEntry[];
}

// DiscoveredTalkgroup mirrors hunt.DiscoveredTalkgroup — one talkgroup observed
// on the control channel, with its activity counter.
export interface DiscoveredTalkgroup {
  dec: number;
  hex: string;
  encrypted?: boolean;
  count: number;
}

// BandPlanEntry mirrors hunt.BandPlanEntry — one P25 IDEN_UP band-plan slot:
// the base/spacing math that turns a (channel id, channel number) into a
// downlink frequency. These are the "voice-channel bands" of the system.
export interface BandPlanEntry {
  channel_id: number;
  base_hz: number;
  spacing_hz: number;
  bandwidth_hz?: number;
  tx_offset_hz?: number;
}

export interface DiscoveredSite {
  rfss?: number;
  site_id?: number;
  site_name?: string;
  county?: string;
  control_channels?: { frequency_hz: number; is_control?: boolean; confidence?: number }[];
  secondary?: number[];
  neighbors?: NeighborRef[];
  // Distinct voice/traffic-channel frequencies (Hz) granted on this site.
  voice_channels?: number[];
}

// HuntRRReport mirrors api.HuntRRReport — the RadioReference cross-reference of
// a discovered system: duplicate-system hints + a frequency/talkgroup diff.
export interface HuntRRReport {
  hints?: DuplicateHint[];
  diff?: RRDiff;
  compared: number;
}

export interface DuplicateHint {
  sid: number;
  name: string;
  reason: string;
  confidence: number;
}

export interface RRDiff {
  sid: number;
  name: string;
  freq_offsets?: { discovered_hz: number; rr_hz: number; delta_hz: number }[];
  freqs_not_in_rr?: number[];
  talkgroups_not_in_rr?: number[];
}

// NeighborRef mirrors hunt.NeighborRef — an adjacent site advertised by the
// control channel. frequency_hz is set once the band plan / LCN resolver maps
// the channel to a downlink frequency.
export interface NeighborRef {
  rfss?: number;
  site?: number;
  channel_id?: number;
  channel_number?: number;
  frequency_hz?: number;
}

// DMRGrantObservedDTO mirrors api.DMRGrantObservedDTO — a raw DMR Tier III
// voice grant the control channel decoded (pre LCN resolution). (#638)
export interface DMRGrantObservedDTO {
  system: string;
  color_code: number;
  lcn: number;
  timeslot: number;
  group_id: number;
  source_id: number;
  cc_freq_hz: number;
  at: string;
}

// DMRBandPlanLearnedDTO mirrors api.DMRBandPlanLearnedDTO — the autoconfig
// learner's fitted band plan for a system. (#638)
export interface DMRBandPlanLearnedDTO {
  system: string;
  base_hz?: number;
  spacing_hz?: number;
  offset?: number;
  table?: { lcn: number; freq_hz: number }[];
  num_pairs: number;
  confidence: number;
  residual_hz?: number;
}

// DetectedSignal mirrors hunt.DetectedSignal — one classified carrier in a
// survey run.
export interface DetectedSignal {
  freq_hz: number;
  snr_db: number;
  occupied_bw_hz: number;
  class: string;
  confidence: number;
  baud_hz?: number;
  // Consolidated inventory naming (full-spectrum survey).
  name?: string;
  service?: string;
  purpose?: string;
  encrypted?: boolean;
  enc_type?: string;
  wideband?: boolean;
  trunking?: { protocol: string; locked: boolean; control_hz?: number; encrypted?: boolean; enc_type?: string };
  analog?: { active: boolean; ctcss_hz?: number; dcs_code?: string };
  pages?: { protocol: string; capcode: number; text: string }[];
}

// HuntCaptureRequest / HuntCaptureResult mirror the api types for the
// list-driven capture (POST /api/v1/hunt/capture).
export interface HuntCaptureRequest {
  freq_hz: number;
  seconds?: number;
  target?: "siglab" | "cryptolab";
}

export interface HuntCaptureResult {
  path: string;
  metadata_path?: string;
  sample_rate_hz: number;
  center_hz: number;
  samples: number;
  identify?: string;
  frames_path?: string;
  note?: string;
}

// HuntStartRequest mirrors api.HuntStartRequest (frequencies in MHz).
export interface HuntStartRequest {
  serial?: string;
  bands?: string[];
  candidates?: number[];
  no_sweep?: boolean;
  survey?: boolean;
  classify_only?: boolean;
  detect_wideband?: boolean;
  detect_encryption?: boolean;
  persist_survey?: boolean;
  resume?: boolean;
  auto_gain?: boolean;
  auto_gain_set?: string;
  max_dwell_seconds?: number;
  monitor_seconds?: number;
  protocol?: string;
  dwell_seconds?: number;
  name?: string;
  state?: string;
  county?: string;
  location?: string;
}

export interface HoldStateDTO {
  system?: string;
  talkgroup: number;
  since: string;
}

export interface AvoidDTO {
  system?: string;
  talkgroup: number;
  until: string;
}

export interface ScannerStatusDTO {
  // The global scan mode: the one the cockpit's toggle flips.
  scan_mode: string;
  // Systems that set their own scan mode in the config
  // (trunking.systems[].scan_mode), name -> "all" | "list". They keep it
  // when scan_mode is flipped. Absent when no system has one.
  system_scan_modes?: Record<string, string>;
  systems: SystemHuntStatusDTO[];
  conventional: ConvScannerStatusDTO;
  tg_scan_count: number;
  tg_total: number;
  // Active talkgroup hold (scanner "Hold" key) and live timed avoids.
  hold?: HoldStateDTO | null;
  avoids?: AvoidDTO[];
}

export interface SystemHuntStatusDTO {
  name: string;
  protocol: string;
  state: string;
  attempted_freq_hz?: number;
  attempt_index?: number;
  total_candidates?: number;
  locked_freq_hz?: number;
  locked_at?: string;
  nac?: number;
  last_failed_at?: string;
  backoff_ms?: number;
  last_grant_at?: string;
  // Live control-channel signal quality (clean/fair/marginal/poor), carrier offset
  // (Hz), and the numeric frame-error rate behind that bucket for the locked
  // CC. has_decode_health distinguishes a real 0 offset / 0.0% from "no data
  // yet"; decode_quality, decode_error_rate_pct and decode_error_attempts are
  // absent until enough frames have been attempted. The rate is P25 TSBK
  // (Viterbi+CRC) or TETRA BSCH frame errors, not RF SNR or pre-FEC BER.
  // A single-tuner reading is cumulative since the decoder tuned this control
  // channel (it carries across resyncs and relocks on the same frequency); a
  // wideband reading covers the engine's rolling ~30 s health span.
  decode_quality?: string;
  carrier_offset_hz?: number;
  has_decode_health?: boolean;
  decode_error_rate_pct?: number;
  decode_error_attempts?: number;
  // Locked carrier's mean channel power in dBFS — the raw front-end level for
  // antenna/LNA aiming, a different axis from decode_quality. has_signal
  // distinguishes a real reading from "no data" (0 is ambiguous since a genuine
  // level is negative). Present as soon as the CC locks.
  signal_dbfs?: number;
  has_signal?: boolean;
  // Set on a system a role: wideband dongle decodes (no hunter): the dongle's
  // serial. Hold / resume / retune do not apply to it, and its state is
  // "locked" while a control channel decodes, otherwise "listening" (or
  // "camped" for a conventional / direct-mode protocol).
  wideband_serial?: string;
  // sdr.groups entry the wideband dongle belongs to, when it is a member.
  wideband_group?: string;
  // The /diag/symbols receiver this system's channels are demodulated with
  // ("p25-c4fm", "p25-cqpsk", "tetra", ...), from the system's own
  // configuration. "" = the protocol has no symbol receiver; absent = a daemon
  // too old to say. A per-system meter reads this rather than the SDR's
  // symbol_proto: an SDR's row names one receiver, and one wideband SDR can
  // carry a C4FM and a CQPSK system (#1495).
  symbol_proto?: string;
}

export interface ConvScannerStatusDTO {
  enabled: boolean;
  state?: string;
  device_serial?: string;
  // Every SDR the scanner runs on, one scanner per SDR (#1260).
  device_serials?: string[];
  cursor_index?: number;
  channels: ConvChannelStatusDTO[];
  // The continuous sdr.devices[].conventional channels (#1288): each on its
  // own tap of a wideband dongle, never scanned. A separate list, so the scan
  // list's indexes (which dwell/lockout take) are unchanged. Absent from an
  // older daemon.
  wideband_channels?: WidebandConvChannelDTO[];
}

export interface WidebandConvChannelDTO {
  label: string;
  frequency_hz: number;
  mode: string;
  active: boolean;
  last_break_at?: string;
  // The wideband dongle the channel's tap is on.
  wideband_serial: string;
  // The virtual serial the channel's calls run under in active calls/history.
  call_serial: string;
  talkgroup_id?: number;
  // The channel's CTCSS/DCS gate ("CTCSS 123.0 Hz", "DCS 023N"); logical
  // channels sharing one frequency are told apart by it.
  tone?: string;
  // A p25 channel's NAC filter ("293"; "F7E" receives any); p25 channels
  // sharing one frequency are told apart by it.
  nac?: string;
  decoders?: string[];
  // The tap's IQ flow, independent of RF activity: "ok", "suspended" (SDR
  // lent to a control-channel hunt), "stalled" (no IQ for 3 s) or "no_iq".
  health?: string;
  last_iq_at?: string;
  // Chunks the channel's consumers missed because they fell behind.
  iq_drops?: number;
}

export interface ConvChannelStatusDTO {
  // The channel's place in this list: the handle the dwell and lockout
  // endpoints take. Not its place in scanner.conventional when the scan
  // list is split across SDRs.
  index: number;
  // The synthetic talkgroup ID the channel's calls carry (#1479): what
  // /api/v1/audio/stream?talkgroup=, call history and events name it by.
  // Absent from a daemon older than the field.
  talkgroup_id?: number;
  label: string;
  frequency_hz: number;
  mode: string;
  active: boolean;
  locked_out?: boolean;
  last_break_at?: string;
  // The SDR this channel scans on (#1260).
  device_serial?: string;
}

export interface CallRow {
  id: number;
  system: string;
  protocol: string;
  // Speech-to-text of the recording when the transcription backend ran.
  transcript?: string;
  group_id: number;
  source_id?: number;
  frequency_hz: number;
  encrypted?: boolean;
  algorithm_id?: number;
  key_id?: number;
  emergency?: boolean;
  data_call?: boolean;
  // Individual (unit-to-unit / private) call: group_id is a target radio's
  // SSI, not a talkgroup. Rendered as an individual call, not a talkgroup.
  individual?: boolean;
  // TDMA timeslot, 1-based (1 = TS1, 2 = TS2; absent for non-slotted).
  timeslot?: number;
  device_serial?: string;
  started_at: string;
  ended_at?: string;
  duration_ms?: number;
  end_reason?: string;
  talkgroup_alpha?: string;
  // Resolved alias/name of the source radio (RID), from the operator RID
  // catalogue + live-decoded talker aliases; absent when unresolved.
  source_alpha?: string;
  // Every radio heard in the call, in the order each first spoke, when there
  // was more than one. source_id is only the call's LAST talker, so a reply
  // inside the hangtime hid the radio that opened the call (#1379).
  talkers?: number[];
  // Mean received channel power in dBFS (front-end level, not calibrated
  // RSSI/SNR); absent when unmeasured.
  signal_dbfs?: number;
  // Demod quality: RMS error-vector magnitude (%) and estimated symbol SNR
  // (dB). Absent when unmeasured (only P25 Phase 1 chains measure them).
  // These are the true decode-quality figures, unlike signal_dbfs.
  evm_pct?: number;
  snr_db?: number;
  // True when a finished recording exists for this call. Play it via
  // GET /api/v1/calls/{id}/audio — the filesystem path is never exposed.
  has_recording?: boolean;
}

// CallEncryptionEvent is the SSE payload published as `call.encryption`
// when the daemon recovers an Encryption Sync on an active call (P25
// Phase 1 — Phase 2 carries the values on the original grant). The
// SPA matches device_serial to the active-call row and patches its
// algorithm_id / key_id in flight.
export interface CallEncryptionEvent {
  device_serial: string;
  system?: string;
  protocol?: string;
  group_id?: number;
  algorithm_id: number;
  key_id: number;
  at: string;
}

export interface RuntimeDTO {
  version?: string;
  api?: {
    http_addr?: string;
    grpc_addr?: string;
    auth_mode?: string;
    cors_allowed_origins?: string[];
  };
  audio?: AudioStatusDTO;
  log_level?: string;
  log_format?: string;
  metrics_enabled?: boolean;
  // ConfigPath is non-empty when the daemon was started with a
  // -config file. The SPA renders the Settings panel as editable
  // only when this is set; an empty value means PATCH /api/v1/settings
  // returns 503 and edits would be lost.
  config_path?: string;
  // StartupWarnings are the non-fatal observations the daemon
  // collected during NewDaemon. The Dashboard pins them until the
  // operator dismisses them.
  startup_warnings?: string[];
  // HiddenTabs lists the navigation tab keys switched off via
  // web.tabs in config. The App filters them out of the nav strip.
  hidden_tabs?: string[];
  // IDBase selects how identity numbers (WACN, System ID, NAC, RFSS,
  // Site) are rendered: "hex" (default) or "dec". From web.id_base config.
  id_base?: "hex" | "dec";
  // CryptolabConsole is true when the daemon serves the Crypto Lab SPA at
  // /cryptolab/ (a -tags cryptolab build). Gates the Crypto Lab nav link.
  cryptolab_console?: boolean;
  // SiglabConsole is true when the daemon serves the Signal Lab SPA at
  // /siglab/. Gates the Signal Lab nav link.
  siglab_console?: boolean;
  // RFScopeConsole is true when the daemon serves the RF Scope SPA at
  // /rfscope/. Gates the RF Scope nav link.
  rfscope_console?: boolean;
  // RuntimeDTO is large and changes shape as the daemon grows. Read
  // unknown fields lazily.
  [key: string]: unknown;
}

// SettingsPatch mirrors the daemon's PATCH /api/v1/settings body.
// Every field is optional; the daemon leaves unspecified fields
// alone. Use snake_case keys to match the wire format directly.
export interface SettingsPatch {
  log_level?: string;
  log_format?: string;
  api_http_addr?: string;
  api_grpc_addr?: string;
  api_auth_mode?: string;
  audio_enabled?: boolean;
  audio_device?: string;
  audio_volume?: number;
  audio_muted?: boolean;
  audio_buffer_ms?: number;
  recordings_dir?: string;
  recordings_sample_rate?: number;
  recordings_write_raw?: boolean;
  recordings_skip_encrypted?: boolean;
  retention_call_log_days?: number;
  retention_files_days?: number;
  retention_interval?: string;
  sdr_sample_rate?: number;
  scanner_scan_mode?: string;
  scanner_manual_tune_enabled?: boolean;
  scanner_cc_hunt_enabled?: boolean;
  scanner_cc_hunt_dwell_ms?: number;
  scanner_cc_hunt_backoff_ms?: number;
  scanner_cc_hunt_max_backoff_ms?: number;
  storage_path?: string;
  storage_cc_cache_file?: string;
  metrics_enabled?: boolean;
}

export interface SettingsResponse {
  applied: string[];
  restart_required: string[];
  config_path?: string;
  runtime: RuntimeDTO;
}

// ConfigFileInfo describes one discovered config file (GET
// /api/v1/config/files), used by the Settings config-file picker.
export interface ConfigFileInfo {
  path: string;
  dir: string;
  name: string;
  size: number;
  modified: string; // RFC3339
  valid: boolean;
  error?: string;
}

export interface ConfigListResponse {
  dirs: string[];
  files: ConfigFileInfo[];
}

// ConfigActivateResponse is the outcome of loading/hot-swapping the active
// config file (POST /api/v1/config/activate).
export interface ConfigActivateResponse {
  path: string;
  mode: "reload" | "restart";
  applied?: string[];
  restart_required?: string[];
  restarting?: boolean;
}

// ParsedSystemDTO is one row in an import preview.
export interface ParsedSystemDTO {
  name: string;
  protocol: string;
  site_count: number;
  talkgroup_count: number;
  source_path?: string;
  location?: string;
  county?: string;
  sysid?: string;
  wacn?: string;
  system_type?: string;
}

export interface ImportPreview {
  id: string;
  systems: ParsedSystemDTO[];
}

export interface ImportResult {
  systems_added: string[];
  systems_replaced?: string[];
  csv_paths?: string[];
  config_path?: string;
}

export interface EventDTO {
  kind: string;
  timestamp: string;
  payload?: unknown;
}

// SiteDTO is one trunked-system site from GET /api/v1/sites — a fixed RF site
// (not a moving radio). latitude/longitude are the operator-configured or
// RadioReference-imported position; absent when the site has no known location
// (the console maps only the ones that do).
export interface SiteDTO {
  system: string;
  rfss_id: number;
  site_id: number;
  name?: string;
  control_channel_hz?: number;
  latitude?: number;
  longitude?: number;
}

// LocationFix is one over-the-air position report from a subscriber radio
// (DMR LRRP / Motorola Unit GPS / L3Harris Talker GPS), returned by
// GET /api/v1/locations. This is a moving radio's own position — the LRRP
// map layer — not a fixed trunked-site location.
export interface LocationFix {
  system: string;
  protocol: string;
  radio_id: number;
  talkgroup: number;
  latitude: number;
  longitude: number;
  speed_knots: number;
  heading_deg: number;
  reported_at: string;
}

export interface ToneAlertDTO {
  profile: string;
  alpha_tag?: string;
  system?: string;
  group_id?: number;
  device_serial: string;
  matched_at: string;
  frequencies_hz: number[];
}

// GET /api/v1/alerts — the alert-rule / notification subsystem's live state.
// `configured: false` when the daemon has no `alerts:` section; the lists
// are then empty.
export interface AlertChannelStatusDTO {
  name: string;
  type: string;
  sent: number;
  failed: number;
  last_error?: string;
  last_sent?: string;
  mirrors_events?: boolean;
}

export interface AlertRuleStatusDTO {
  name: string;
  channels: string[];
  fired: number;
  cooldown_suppressed: number;
}

export interface AlertFiringDTO {
  rule: string;
  at: string;
  title: string;
  text: string;
  channels: string[];
}

export interface AlertsStatusDTO {
  configured: boolean;
  channels: AlertChannelStatusDTO[];
  rules: AlertRuleStatusDTO[];
  matched?: number;
  queued?: number;
  dropped?: number;
  recent: AlertFiringDTO[];
}

// GET /api/v1/transcription — the speech-to-text backend's counters, or
// `configured: false` when the daemon has no `transcription:` section.
export interface TranscriptionStatusDTO {
  configured: boolean;
  url?: string;
  model?: string;
  language?: string;
  queued?: number;
  dropped?: number;
  sent?: number;
  failed?: number;
  skipped?: number;
  last_error?: string;
  last_text?: string;
  last_at?: string;
  audio_seconds?: number;
  mean_latency_ms?: number;
}
