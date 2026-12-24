// GopherTrunk config types. The daemon marshals config.Config to JSON
// using Go field names (the config structs carry yaml tags, not json
// tags), so these keys are the Go exported field names, NOT snake_case.
// Sections without a bespoke editor are typed as unknown and round-trip
// untouched (seeded from GET /api/v1/config/defaults).

export interface MessageLogConfig {
  Enabled: boolean;
  Path: string;
  MaxSizeMB: number;
}

export interface PowerLogConfig {
  Enabled: boolean;
  Path: string;
  MaxSizeMB: number;
  AllWindows: boolean;
}

export interface EventLogConfig {
  Enabled: boolean;
  Path: string;
  MaxSizeMB: number;
}

export interface LogFileConfig {
  Enabled: boolean;
  Path: string;
  MaxSizeMB: number;
}

export interface LogConfig {
  Level: string;
  Format: string;
  MessageLog: MessageLogConfig;
  PowerLog: PowerLogConfig;
  EventLog: EventLogConfig;
  File: LogFileConfig;
  VoiceDiagnostics?: boolean;
}

export interface DiagnosticsConfig {
  VerboseErrors: boolean;
  MemoryLimitMB: number;
  HeartbeatSeconds: number;
}

export interface RadioReferenceConfig {
  APIKey: string;
  Username: string;
  Password: string;
}

export interface APIAuthConfig {
  Mode: string;
  Token: string;
  TokenFile: string;
  TrustedNetworks: string[] | null;
}

export interface APICORSConfig {
  AllowedOrigins: string[] | null;
}

export interface APIConfig {
  HTTPAddr: string;
  GRPCAddr: string;
  AllowMutations: boolean;
  Rigctld: string;
  Auth: APIAuthConfig;
  CORS: APICORSConfig;
  TLSCert: string;
  TLSKey: string;
}

export interface DeviceChannelConfig {
  FrequencyHz: number;
  System: string;
  // Optional per-site P25 Phase 1 demod override for this tap (issue #935):
  // "" inherits the system's p25_phase1_demod_mode, else "c4fm"/"fm" or
  // "cqpsk"/"lsm"/"linear". Ignored for non-P25-Phase-1 channels.
  P25Phase1DemodMode?: string;
}

// One system's own retunable control tap on a wideband device (#1467).
export interface ControlHuntConfig {
  System: string;
  // Per-candidate dwell in ms; 0 = 5000.
  DwellMs?: number;
}

export interface DeviceConfig {
  Serial: string;
  Role: string;
  PPM: number;
  Gain: string;
  // Per-stage tuner gain (issue #1431), e.g. { VGA: 5 } on an Airspy.
  // Edited through the device's AdvancedJSON block.
  GainElements?: Record<string, number> | null;
  BiasTee: boolean;
  CenterFreqHz: number;
  Channels?: DeviceChannelConfig[] | null;
  // Continuous analog FM channels on a wideband dongle (issue #1288): each
  // has its own tap, squelch and calls. Mode fm / nfm; no gain or device.
  Conventional?: ConvChannelConfig[] | null;
  // "" (auto) | "ddc" | "polyphase" | "ols" (overlap-save).
  TunerStrategy?: string;
  VoiceTaps?: number;
  SignallingTaps?: number;
  // One retunable control tap walking a P25 system's control channels (#1412).
  ControlHunt?: boolean;
  ControlSystem?: string;
  ControlDwellMs?: number;
  // One retunable control tap PER listed P25 system (#1467). Not together
  // with ControlHunt / ControlSystem / ControlDwellMs.
  ControlHunts?: ControlHuntConfig[] | null;
  // Member of the named sdr.groups entry: the group supplies channels, taps
  // and strategy and plans CenterFreqHz unless it is set (a pin).
  Group?: string;
  // Per-device IQ rate (issue #1260): only on a role: voice SDR that
  // scanner.conventional channels name with `device:`, or on an SDR a
  // single-channel decoder section pins by serial (#1316). 0 = sdr.sample_rate.
  SampleRate?: number;
  // Other device flags (BlogV4, IQCorrect, IQInvert, DCAvoid,
  // DCAvoidOffsetHz, …) round-trip via the index signature and are
  // reachable through AdvancedJSON.
  [k: string]: unknown;
}

export interface RTLTCPConfig {
  Addr: string;
  Serial: string;
  Role: string;
  PPM: number;
  Gain: string;
  BiasTee: boolean;
  ConnectTimeoutMs: number;
}

export interface SoapyRemoteConfig {
  Addr: string;
  Driver: string;
  Args: string;
  MasterClockHz: number;
  Serial: string;
  Role: string;
  Format: string;
  StreamProtocol: string;
  StreamMTU: number;
  StreamWindow: number;
  PPM: number;
  Gain: string;
  BiasTee: boolean;
  ConnectTimeoutMs: number;
  Diversity: string;
  Antenna?: string[];
  Antennas?: string[]; // legacy alias for Antenna, preserved on round-trip
  DiversityCapture: string;
  DiversityCaptureSeconds: number;
  DiversityCaptureFormat: string; // "" | "cs16" | "flac" (lossless, bit-exact twin)
  VerboseDebug: boolean;
}

export interface SidecarConfig {
  Transport: string;
  DataAddr: string;
  ControlAddr: string;
  Format: string;
  SampleRateHz: number;
  FreqMinHz: number;
  FreqMaxHz: number;
  Serial: string;
  Role: string;
  Gain: string;
  ConnectTimeoutMs: number;
}

export interface Ka9qRadioConfig {
  Addr: string;
  SSRC: number;
  Serial: string;
  Role: string;
  Data: string;
  SampleRate: number;
  Encoding: string;
  Channels: number;
  ConnectTimeoutMs: number;
}

export interface IIOConfig {
  Addr: string;
  Serial: string;
  Role: string;
  Gain: string;
  RFBandwidthHz: number;
  RFPort: string;
  ConnectTimeoutMs: number;
}

// An ESP32 board running the ESP-SDR firmware, on a serial port or (an
// ESP32-S31) on the network (sdr.esp_sdr). At a burst rate it serves the
// Spectrum view and Signal Lab only; an ESP32-S3 at a stream rate
// (15625-250000) and an ESP32-S31 also serve decoders.
export interface ESPSDRConfig {
  Port: string;
  // An ESP32-S31 on the network: "192.168.1.50", "http://esp-sdr.local".
  Host: string;
  Serial: string;
  Baud: number;
  // "" / "auto" | "none" | "bridge" | "s2" | "jtag".
  Reset: string;
  SampleRate: number;
  // Host only: the rate the board streams at, filtered down to SampleRate.
  BoardRate: number;
  CenterFreqHz: number;
  Gain: string;
  // Fractions allowed (ppm: -1.07).
  PPM: number;
  BandwidthMHz: number;
  // "" / "auto" | "bursts".
  Spectrum: string;
  // Burst firmware only: spare outputs driven at every open, "<pin>=<state>"
  // (state Z, 0 or 1): ["4=1", "14=0"].
  GPIO?: string[] | null;
  // Host only: the ESP32-S31's analog DC calibration; unset leaves the
  // board's own setting (on).
  DCCorrection?: boolean | null;
}

// A group of role: wideband SDRs tiling one span (sdr.groups).
export interface SDRGroupConfig {
  Name: string;
  LowHz: number;
  HighHz: number;
  OverlapHz: number;
  VoiceTaps: number;
  SignallingTaps: number;
  // "" (auto) | "ddc" | "polyphase" | "ols" (overlap-save).
  TunerStrategy: string;
  Channels?: DeviceChannelConfig[] | null;
  Conventional?: ConvChannelConfig[] | null;
}

export interface SDRConfig {
  SampleRate: number;
  Devices: DeviceConfig[];
  Groups?: SDRGroupConfig[] | null;
  RTLTCP?: RTLTCPConfig[] | null;
  SoapyRemote?: SoapyRemoteConfig[] | null;
  Sidecar?: SidecarConfig[] | null;
  Ka9qRadio?: Ka9qRadioConfig[] | null;
  IIO?: IIOConfig[] | null;
  ESPSDR?: ESPSDRConfig[] | null;
  [k: string]: unknown;
}

export interface StorageConfig {
  Path: string;
  CCCacheFile: string;
}

export interface EqualizerConfig {
  Enabled: boolean;
  Taps: number;
  StepSize: number;
}

export interface NormalizeConfig {
  Enabled: boolean;
  ApplyTo: string;
  TargetLUFS: number;
  TruePeakDBTP: number;
  MaxBoostDB: number;
}

export interface CompressConfig {
  Enabled: boolean;
  ThresholdDB: number;
  Ratio: number;
  AttackMs: number;
  ReleaseMs: number;
  MakeupDB: number;
}

export interface EnhanceConfig {
  Enabled: boolean;
  HPFHz: number;
  TiltHz: number;
  LPFHz: number;
  ShelfHz: number;
  ShelfDB: number;
  AGCTarget: number;
  Compress: CompressConfig;
}

export interface RecordingsConfig {
  Dir: string;
  SampleRate: number;
  Enhance: EnhanceConfig;
  WriteRaw: boolean;
  MBEFiles?: boolean;
  SkipEncrypted: boolean;
  MuteEncrypted: boolean;
  MinDurationMs?: number;
  Equalizer: EqualizerConfig;
  Normalize: NormalizeConfig;
  WarmDMRAudio?: boolean;
  SpecAmplitudeEnhance?: boolean;
  UnvoicedGain: number;
  VoiceProfile?: string;
  // Per-call recording container: "wav" (default) or "flac"
  // (recordings.format).
  Format?: string;
  WriteCallJSON?: boolean;
  VoiceTapBufferChunks?: number;
}

export interface MetricsConfig {
  Enabled: boolean;
  DetailedFEC: boolean;
}

export interface RetentionConfig {
  CallLogDays: number;
  LogDays: number;
  FilesDays: number;
  Interval: string;
}

export interface CCHuntConfig {
  Enabled: boolean;
  DwellMs: number;
  BackoffMs: number;
  MaxBackoffMs: number;
}

export interface ConvToneConfig {
  Mode: string; // "" | none | ctcss | dcs
  CTCSSHz: number;
  DCSCode: string;
  DCSPolarity: string; // "" | normal | inverted | both
}

export interface ConvChannelConfig {
  Label: string;
  FrequencyHz: number;
  Mode: string; // "" | fm | nfm | am | p25 | dmr | nxdn | nxdn48 | dstar | ysf | dpmr
  SquelchDbFS: number;
  // AM channels: carrier-to-noise open threshold in dB (#1219).
  SquelchCNDb: number;
  HangtimeMs: number;
  ActivityDebounceMs: number;
  SquelchHysteresisDb: number;
  // How long the channel must stay above squelch before a call opens;
  // 0 = at once (#1321).
  SquelchOpenMs: number;
  // fm / nfm: open only on a carrier, not on noise above the squelch level.
  // Unset or true = on; false = the level alone (#1329).
  NoiseSquelch?: boolean;
  Priority: number;
  TalkgroupID: number;
  // Per-channel tuner gain on the scanner SDR: "auto" or tenths of a dB;
  // "" = the device's gain (#1239).
  Gain?: string;
  // Gain in dB on this channel's recovered audio; 0 = unchanged (#1239).
  AudioGainDB?: number;
  // Serial of the role: voice SDR this channel scans on; "" = the shared
  // scanner SDR (#1260).
  Device?: string;
  Tone: ConvToneConfig;
  // Data decoders run on the channel's dwell: "mdc1200" | "fleetsync" (#1220),
  // "acars" on an AM channel (#1231).
  Decoders: string[] | null;
  // Decryption keys for a digital channel's calls: an NXDN channel's
  // scrambler keys (algorithm "scrambler", decimal key 1..32767) (#1261).
  EncryptionKeys?: EncryptionKey[] | null;
  // mode p25 only: NAC filter, three hex digits ("293"); "" = any NAC, P25 frames only (#1262).
  NAC?: string;
  // mode p25 only: "" | c4fm | cqpsk (#1262).
  P25Phase1DemodMode?: string;
}

export interface ScannerConfig {
  ScanMode: string;
  CCHunt: CCHuntConfig;
  Conventional: ConvChannelConfig[] | null;
  ManualTuneEnabled: boolean;
  ManualTuneDisabled: boolean;
  LOOffsetHz: number;
  PriorityInterleave: number;
}

export interface AudioConfig {
  Enabled: boolean;
  Device: string;
  SampleRate: number;
  BufferMs: number;
  Volume: number;
  Muted: boolean;
  LiveLoudness: boolean;
}

export interface WebConfig {
  Tabs: Record<string, boolean> | null;
  // "hex" (default) or "dec": base for rendering identity numbers in the web UI.
  IDBase?: string;
}

export interface DisplayConfig {
  // Timezone for displayed/logged timestamps: "Local" (default), "UTC", or an
  // IANA name like "America/New_York". Affects the decoded-message log, power
  // log and TUI only; the JSON/gRPC API stays UTC RFC3339.
  Timezone?: string;
  [k: string]: unknown;
}

export interface P25BandPlanEntry {
  ChannelID: number;
  BaseHz: number;
  SpacingHz: number;
  TxOffsetHz: number;
  BandwidthHz: number;
  SlotsPerCarrier: number;
}

export interface DMRLinearBandPlan {
  BaseHz: number;
  SpacingHz: number;
  Offset: number;
}

export interface DMRBandPlanTableEntry {
  LCN: number;
  FreqHz: number;
}

export interface DMRBandPlan {
  Linear: DMRLinearBandPlan | null;
  Table: DMRBandPlanTableEntry[] | null;
}

// NXDN grants name a traffic channel by number; the band plan maps it to a
// downlink frequency (internal/config NXDNBandPlanConfig). Exactly one of
// Linear / Table is set.
export interface NXDNLinearBandPlan {
  BaseHz: number;
  SpacingHz: number;
  Offset: number;
}

export interface NXDNBandPlanTableEntry {
  Channel: number;
  FreqHz: number;
}

export interface NXDNBandPlan {
  Linear: NXDNLinearBandPlan | null;
  Table: NXDNBandPlanTableEntry[] | null;
}

export interface EncryptionKey {
  KeyID: number;
  // Talkgroup scopes the key to one talkgroup; 0 = every talkgroup.
  Talkgroup: number;
  Algorithm: string;
  Key: string;
}

// EncryptionKeyFile is a KFDtool encrypted key container (.ekc) the daemon
// decrypts at startup (issue #1305). Leave Password and PasswordEnv empty to
// be asked for the password on the terminal.
export interface EncryptionKeyFile {
  Path: string;
  Password: string;
  PasswordEnv: string;
  Keyset: number;
}

// SiteConfig names one trunked site by its RFSS/Site IDs and, optionally,
// carries its geographic position (decimal degrees) so the console can plot it
// on a map. Coordinates are filled in automatically by RadioReference import.
export interface SiteConfig {
  RFSS: number;
  Site: number;
  Name: string;
  Latitude?: number;
  Longitude?: number;
}

export interface SystemConfig {
  Name: string;
  Protocol: string;
  ControlChannels: number[] | null;
  TalkgroupFile: string;
  RIDAliasFile?: string;
  // This system's own scan mode: "all", "list", or "" / absent to use
  // ScannerConfig.ScanMode (trunking.systems[].scan_mode, issue #1476).
  ScanMode?: string;
  Sites?: SiteConfig[] | null;
  P25BandPlan?: P25BandPlanEntry[] | null;
  DMRBandPlan?: DMRBandPlan | null;
  NXDNBandPlan?: NXDNBandPlan | null;
  EncryptionKeys?: EncryptionKey[] | null;
  EncryptionKeyFiles?: EncryptionKeyFile[] | null;
  EncryptedCalls?: EncryptedCallsConfig;
  DataCalls?: DataCallsConfig;
  // Long-tail protocol decoder knobs (TETRA*, LTR*, P25Phase1/2*, NXDN*,
  // EDACS*, MPT1327*, Motorola*, DStarFEC, DMRInterleavedVoice) round-trip
  // through this index signature and are edited via AdvancedJSON.
  [k: string]: unknown;
}

export interface DataCallsConfig {
  Mode: string;
  [k: string]: unknown;
}

export interface EncryptedCallsConfig {
  Mode: string;
  MetadataFollowMs: number;
  // How long (ms) a P25 transmission found encrypted is remembered, so the
  // control channel's repeats of its grant are not followed again. 0 = the
  // engine default (4000), -1 = off.
  RecheckMs?: number;
  [k: string]: unknown;
}

export interface TrunkingConfig {
  CallTimeoutMs: number;
  VoiceHangtimeMs: number;
  VoiceCallGrouping: string;
  Systems: SystemConfig[] | null;
  [k: string]: unknown;
}

export interface ToneOutToneConfig {
  FrequencyHz: number;
  MinDuration: string;
  MaxDuration: string;
}
export interface ToneProfileConfig {
  Name: string;
  AlphaTag: string;
  Tones: ToneOutToneConfig[] | null;
  ToleranceHz: number;
  MagnitudeThreshold: number;
  MaxGap: string;
  Cooldown: string;
  System: string;
  GroupID: number;
}
export interface ToneOutConfig {
  Profiles: ToneProfileConfig[] | null;
}

export interface AlertChannelConfig {
  Name: string;
  Type: string;
  URL: string;
  Token: string;
  User: string;
  Password: string;
  Priority: number;
  Topic: string;
  MirrorEvents: boolean;
  Command: string;
  Timeout: string;
}
export interface AlertRuleConfig {
  Name: string;
  Disabled: boolean;
  On: string[] | null;
  Systems: string[] | null;
  Talkgroups: number[] | null;
  Radios: number[] | null;
  Emergency: boolean;
  Encrypted: string;
  ToneProfiles: string[] | null;
  MinDurationMs: number;
  Cooldown: string;
  Keywords: string[] | null;
  Channels: string[] | null;
  Message: string;
  AttachAudio: boolean;
}
export interface TranscriptionConfig {
  Enabled: boolean;
  URL: string;
  APIKey: string;
  Model: string;
  Language: string;
  Prompt: string;
  Systems: string[] | null;
  Talkgroups: number[] | null;
  MinDurationMs: number;
  Workers: number;
  Timeout: string;
  UploadFormat: string;
  SkipEncrypted: boolean | null;
}
export interface AlertsConfig {
  Channels: AlertChannelConfig[] | null;
  Rules: AlertRuleConfig[] | null;
}

export interface BroadcastifyFeed {
  Enabled: boolean;
  Name: string;
  APIKey: string;
  SystemID: number;
  Systems: string[] | null;
}
export interface RdioScannerFeed {
  Enabled: boolean;
  Name: string;
  URL: string;
  APIKey: string;
  SystemID: number;
  Systems: string[] | null;
}
export interface OpenMHzFeed {
  Enabled: boolean;
  Name: string;
  APIKey: string;
  ShortName: string;
  Systems: string[] | null;
}
export interface IcecastFeed {
  Enabled: boolean;
  Name: string;
  Host: string;
  Port: number;
  Mount: string;
  Username: string;
  Password: string;
  StreamName: string;
  Systems: string[] | null;
}
export interface WebhookFeed {
  Enabled: boolean;
  Name: string;
  URL: string;
  AuthHeader: string;
  IncludeAudio: boolean;
  Systems: string[] | null;
}
export interface GrantWebhookFeed {
  Enabled: boolean;
  Name: string;
  URL: string;
  AuthHeader: string;
  Systems: string[] | null;
}
export interface BroadcastConfig {
  MinDurationMs: number;
  Workers: number;
  Broadcastify: BroadcastifyFeed[] | null;
  RdioScanner: RdioScannerFeed[] | null;
  OpenMHz: OpenMHzFeed[] | null;
  Icecast: IcecastFeed[] | null;
  Webhook: WebhookFeed[] | null;
  GrantWebhook: GrantWebhookFeed[] | null;
}

export interface BasebandRecordConfig {
  Serial: string;
  Dir: string;
  Tap: string;
  // Container: "wav" (default) or "flac" (baseband.record[].format).
  Format?: string;
}
export interface BasebandReplayConfig {
  File: string;
  Serial: string;
  Role: string;
  Loop: boolean | null;
}
export interface BasebandConfig {
  Record: BasebandRecordConfig[] | null;
  Replay: BasebandReplayConfig[] | null;
}

export interface PagingPOCSAGConfig {
  Serial: string;
  FrequencyHz: number;
  BaudHz: number;
}
export interface PagingFLEXConfig {
  Serial: string;
  FrequencyHz: number;
}
export interface PagingWidebandChannel {
  Protocol: string;
  FrequencyHz: number;
  BaudHz: number;
}
export interface PagingWidebandConfig {
  Serial: string;
  CenterFreqHz: number;
  Channels: PagingWidebandChannel[] | null;
}
export interface PagingConfig {
  POCSAG: PagingPOCSAGConfig[] | null;
  FLEX: PagingFLEXConfig[] | null;
  Wideband: PagingWidebandConfig[] | null;
}

export interface APRSChannelConfig {
  Serial: string;
  FrequencyHz: number;
  DropBadFCS: boolean;
  DropNonUI: boolean;
}
export interface APRSConfig {
  Channels: APRSChannelConfig[] | null;
}

export interface AISChannelConfig {
  Serial: string;
  FrequencyHz: number;
  DropBadFCS: boolean;
  DropNonPosition: boolean;
}
export interface AISConfig {
  Channels: AISChannelConfig[] | null;
}

export interface DSCChannelConfig {
  Serial: string;
  FrequencyHz: number;
  DropBadFCS: boolean;
}
export interface DSCConfig {
  Channels: DSCChannelConfig[] | null;
}

export interface MDC1200ChannelConfig {
  Serial: string;
  FrequencyHz: number;
  DropBadCRC: boolean;
}
export interface MDC1200Config {
  Channels: MDC1200ChannelConfig[] | null;
}

export interface FleetSyncChannelConfig {
  Serial: string;
  FrequencyHz: number;
  BaudHz: number;
  DropBadCRC: boolean;
}
export interface FleetSyncConfig {
  Channels: FleetSyncChannelConfig[] | null;
}

export interface ADSBBeastConfig {
  Addr: string;
  Name: string;
}
export interface ADSBChannelConfig {
  Serial: string;
  FrequencyHz: number;
}
export interface ADSBConfig {
  BeastUpstreams: ADSBBeastConfig[] | null;
  Channels: ADSBChannelConfig[] | null;
}

export interface M17ChannelConfig {
  Serial: string;
  FrequencyHz: number;
}
export interface M17Config {
  Channels: M17ChannelConfig[] | null;
}

export interface GTConfig {
  Log: LogConfig;
  SDR: SDRConfig;
  Trunking: TrunkingConfig;
  API: APIConfig;
  Storage: StorageConfig;
  Recordings: RecordingsConfig;
  Metrics: MetricsConfig;
  Retention: RetentionConfig;
  ToneOut: ToneOutConfig;
  Scanner: ScannerConfig;
  Audio: AudioConfig;
  Broadcast: BroadcastConfig;
  Alerts: AlertsConfig;
  Transcription: TranscriptionConfig;
  Baseband: BasebandConfig;
  Paging: PagingConfig;
  APRS: APRSConfig;
  AIS: AISConfig;
  DSC: DSCConfig;
  MDC1200: MDC1200Config;
  FleetSync: FleetSyncConfig;
  ADSB: ADSBConfig;
  M17: M17Config;
  Web: WebConfig;
  Display: DisplayConfig;
  Diagnostics: DiagnosticsConfig;
  RadioReference: RadioReferenceConfig;
  [k: string]: unknown;
}

// ---- API wire shapes -----------------------------------------------------

export interface ConfigFileInfo {
  path: string;
  dir: string;
  name: string;
  size: number;
  modified: string;
  valid: boolean;
  error?: string;
}

export interface ConfigListResponse {
  dirs: string[];
  files: ConfigFileInfo[] | null;
}

export interface ValidationError {
  section: string;
  message: string;
}

export interface ValidationResult {
  ok: boolean;
  errors: ValidationError[] | null;
}

export interface ConfigLoadResponse {
  path: string;
  config: GTConfig;
  validation: ValidationResult;
  mtime: number;
}

export interface ConfigSaveResponse {
  path: string;
  mtime: number;
  talkgroup_csvs?: string[];
}

export interface TalkgroupCSVRow {
  decimal: number;
  alpha_tag?: string;
  description?: string;
  tag?: string;
  group?: string;
  mode?: string;
}

export interface DocLink {
  title: string;
  url: string;
  description: string;
  // instructions is the shared section help text, sourced from the Go
  // configbuilder.Sections() registry so the web and terminal builders show
  // identical section help. (description mirrors it for the Docs-link tooltip.)
  instructions: string;
}

// FieldMeta is one entry of the shared per-field metadata registry served by
// GET /api/v1/config/fieldmeta, keyed "StructName.FieldName". The web feeds
// its help into the field widgets so per-field help comes from the same Go
// source the terminal builder uses.
export interface FieldMeta {
  label?: string;
  help?: string;
  options?: { value: string; label: string }[];
  hz?: boolean;
  freqList?: boolean;
}

export interface RRGeoRef {
  id: number;
  name: string;
}

export interface RRSearchHit {
  sid: number;
  name: string;
  type: string;
  county?: string;
  state?: string;
}

// RRVerifyResponse is the result of POST /config/rr/verify: whether the edited
// username/password authenticated (ok) and whether the subscription is premium.
export interface RRVerifyResponse {
  ok: boolean;
  premium: boolean;
  username?: string;
  expires?: string;
  fault?: string;
}

export interface RRSiteDetail {
  rfss?: number;
  site_number?: number;
  description?: string;
  county?: string;
  control_channels: number[] | null;
  frequencies: number[] | null;
}

export interface RRTalkgroupDetail {
  dec: number;
  alpha_tag?: string;
  description?: string;
  tag?: string;
  group?: string;
  mode?: string;
  encrypted?: boolean;
}

export interface RRFullSystem {
  sid: number;
  name: string;
  type: string;
  flavor?: string;
  protocol: string;
  system_id?: number;
  wacn?: number;
  nac?: number;
  city?: string;
  county?: string;
  state?: string;
  sites: RRSiteDetail[] | null;
  talkgroups: RRTalkgroupDetail[] | null;
  // Things to tell the operator about a system that did import: a protocol
  // that had to be guessed, or no sites / no talkgroups listed.
  notes?: string[];
}

export interface RRSystemResponse {
  system: RRFullSystem;
  config: SystemConfig;
  talkgroups: TalkgroupCSVRow[] | null;
}

export interface ParsedSystemDTO {
  name: string;
  protocol: string;
  sysid?: string;
  wacn?: string;
  system_type?: string;
  site_count: number;
  talkgroup_count: number;
  source_path?: string;
  control_channels?: number[];
  talkgroups?: RRTalkgroupDetail[];
}
