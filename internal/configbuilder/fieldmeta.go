package configbuilder

// SelectOption is one choice in a select / dropdown field (stored value +
// display label).
type SelectOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

// FieldMeta is the shared, per-field metadata BOTH Config Builders consume:
// the terminal builder (internal/configtui) reads it directly; the web builder
// reads it over GET /api/v1/config/fieldmeta. It is keyed "StructName.FieldName"
// in the registry below.
//
//   - Label    overrides the humanized Go field name (empty ⇒ humanize).
//   - Help     is the comprehensive per-field help shown under the focused row
//     (TUI) / beside the widget (web). Every config leaf has one; the
//     fieldmeta coverage test fails if a new field lands without it, so a
//     schema change can't ship without updating the shared help (and thus
//     both editors).
//   - Options  turns a string/number into a select with these choices.
//   - Hz       renders a uint/int as an MHz/Hz frequency widget.
//   - FreqList renders a []uint32 as a frequency-list widget.
type FieldMeta struct {
	Label    string         `json:"label,omitempty"`
	Help     string         `json:"help,omitempty"`
	Options  []SelectOption `json:"options,omitempty"`
	Hz       bool           `json:"hz,omitempty"`
	FreqList bool           `json:"freqList,omitempty"`
}

func opts(pairs ...string) []SelectOption {
	out := make([]SelectOption, 0, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		out = append(out, SelectOption{Value: pairs[i], Label: pairs[i+1]})
	}
	return out
}

// roleOpts is the control/voice/auto role selector shared by the remote SDR
// sources and baseband replay (no "wideband" — only physical devices fan out).
func roleOpts() []SelectOption {
	return opts("", "(auto)", "control", "control", "voice", "voice", "auto", "auto", "dedicated", "dedicated")
}

// protocolOpts is the trunking protocol selector (mirrors the web SystemForm).
func protocolOpts() []SelectOption {
	ps := []string{"p25", "p25-phase2", "dmr", "dmr-tier2", "dmr-tier1", "nxdn", "dpmr",
		"edacs", "motorola", "ltr", "mpt1327", "tetra", "ysf", "dstar"}
	out := make([]SelectOption, len(ps))
	for i, p := range ps {
		out[i] = SelectOption{Value: p, Label: p}
	}
	return out
}

func baudOpts() []SelectOption {
	return opts("512", "512", "1200", "1200", "2400", "2400")
}

// fieldMetas is the canonical per-field registry, keyed "StructName.FieldName".
// Every exported leaf of config.Config has an entry with non-empty Help; the
// container fields (lists / nested structs / maps) carry help too so the form
// header explains what the operator is about to drill into.
var fieldMetas = map[string]FieldMeta{
	// ---- Logging -----------------------------------------------------------
	"LogConfig.Level":            {Help: "Daemon log verbosity. Default info.", Options: opts("", "(default: info)", "debug", "debug", "info", "info", "warn", "warn", "error", "error")},
	"LogConfig.Format":           {Help: "Log line format: human text or structured JSON. Default text.", Options: opts("", "(default: text)", "text", "text", "json", "json")},
	"LogConfig.MessageLog":       {Help: "Optional human-readable per-event log of trunking activity (grants, lock/loss, affiliations, patches)."},
	"MessageLogConfig.Enabled":   {Help: "Turn the decoded-message log on. Needs a Path to write to."},
	"MessageLogConfig.Path":      {Help: "File the decoded-message log is written to. Empty disables it."},
	"MessageLogConfig.MaxSizeMB": {Help: "Rotate the message log at this size in MB. Default 16."},
	"LogConfig.File":             {Help: "Copy the daemon's diagnostic log (what it prints to stderr: decode-quality, recorder and WARN lines) to a file too. Useful on Windows and under the TUI, where stderr is easy to lose."},
	"LogFileConfig.Enabled":      {Help: "Turn the diagnostic log file on. Needs a Path to write to."},
	"LogFileConfig.Path":         {Help: "File the diagnostic log is copied to. Empty disables it."},
	"LogFileConfig.MaxSizeMB":    {Help: "Rotate the diagnostic log file at this size in MB (the old file is kept as <path>.1). Default 16."},
	"LogConfig.PowerLog":         {Help: "Optional per-channel IQ-power log, gated on decode activity. By default records only low-power (weak-signal) windows on channels that are actually decoding."},
	"PowerLogConfig.Enabled":     {Help: "Turn the power log on. Needs a Path to write to."},
	"PowerLogConfig.Path":        {Help: "File the power log is written to. Empty disables it."},
	"PowerLogConfig.MaxSizeMB":   {Help: "Rotate the power log at this size in MB. Default 16."},
	"PowerLogConfig.AllWindows":  {Help: "Log every decode-active window instead of only low-power windows. Off by default."},
	"LogConfig.VoiceDiagnostics": {Help: "End every voice call with one diagnostic line: the grant, what the IQ source delivered to the voice chain (chunks, level, dropped chunks, the tap's offset and rates), the decode counters and how the call ended. Also served by GET /api/v1/diag/voice. Off by default; a config reload switches it."},
	"LogConfig.EventLog":         {Help: "Optional full event log: every bus event written as one JSON line (JSONL/NDJSON), in the same envelope the web UI consumes. Records a whole session for offline inspection."},
	"EventLogConfig.Enabled":     {Help: "Turn the JSONL event log on. Needs a Path to write to."},
	"EventLogConfig.Path":        {Help: "File the JSONL event log is written to. Empty disables it."},
	"EventLogConfig.MaxSizeMB":   {Help: "Rotate the event log at this size in MB. Default 16."},

	// ---- Diagnostics -------------------------------------------------------
	"DiagnosticsConfig.VerboseErrors":    {Help: "Print full error chains + stack traces and expand API error envelopes (exposes host/dongle info). Enable only on trusted networks."},
	"DiagnosticsConfig.MemoryLimitMB":    {Help: "Soft heap limit (MiB) so the GC keeps the resident footprint bounded, guarding against an OS memory-pressure kill (Linux OOM / macOS jetsam). 0 auto-derives ~70% of physical RAM when known, else unbounded. GOMEMLIMIT always wins."},
	"DiagnosticsConfig.HeartbeatSeconds": {Help: "Period (seconds) of the runtime health log: uptime, goroutine count, and heap/sys bytes — turns a silent stop into a timeline. 0 uses the 60 s default; negative disables it."},

	// ---- RadioReference ----------------------------------------------------
	"RadioReferenceConfig.APIKey":   {Label: "API key", Help: "RadioReference.com SOAP app key. Optional — GopherTrunk ships with a built-in app key, so leave this blank unless you want to use your own (or set GOPHERTRUNK_RR_KEY)."},
	"RadioReferenceConfig.Username": {Help: "Your RadioReference.com account username. This and the password are what browse/import and 'Verify subscription' use to confirm your premium membership. Can come from GOPHERTRUNK_RR_USER instead."},
	"RadioReferenceConfig.Password": {Help: "Your RadioReference.com account password (required with username for premium browse/import/verify). Can come from GOPHERTRUNK_RR_PASS instead — prefer the env var to keeping the secret in config.yaml."},

	// ---- SDR ---------------------------------------------------------------
	"SDRConfig.SampleRate":          {Label: "Sample rate", Hz: true, Help: "IQ rate every tuner is programmed to (200 kHz–20 MHz). RTL dongles enforce their own ~225 kHz floor and cap ~3.2 MHz; higher needs a wideband soapy_remote source. Primary CPU-load lever."},
	"SDRConfig.InputSampleRate":     {Label: "Input sample rate", Hz: true, Help: "Native tuner rate (Hz) integer-decimated down to Sample rate before any decode/record — a systemwide pre-decimation stage for a front end that must run faster than you decode (e.g. an Airspy pinned to 10 MS/s). Must be an exact multiple of Sample rate. 0 or = Sample rate disables it."},
	"SDRConfig.Devices":             {Help: "Locally-attached USB SDR dongles, selected by serial."},
	"SDRConfig.RTLTCP":              {Label: "rtl_tcp sources", Help: "Remote rtl_tcp endpoints mounted as virtual tuners. Plaintext — trusted networks / tunnels only."},
	"SDRConfig.SoapyRemote":         {Label: "SoapyRemote sources", Help: "Remote SoapySDRServer endpoints (USRP, Lime, bladeRF, HackRF, Airspy, RTL) mounted as virtual tuners. Plaintext — trusted networks / tunnels only."},
	"SDRConfig.IIO":                 {Label: "Pluto / AD936x (iiod) sources", Help: "ADALM-Pluto, PlutoSky and other Pluto-firmware boards reached through the iiod daemon on the board (TCP 30431). Needs no SoapySDR or libiio on the host. Plaintext — trusted networks only."},
	"SDRConfig.ESPSDR":              {Label: "ESP-SDR boards", Help: "ESP32 boards running the ESP-SDR firmware, on a serial port or (an ESP32-S31 with the esp32s31-stream firmware) on the network. At a burst rate IQ arrives in bursts with gaps between them, so a board serves the Spectrum view and Signal Lab only; an ESP32-S3 on its native USB port set to a stream rate (15625-250000) streams continuous IQ, and so does an ESP32-S31 at 4-20 MS/s, which a single-channel decoder section can use too. No scanner or hunt takes a board. Not tested on hardware yet."},
	"SDRConfig.Ka9qRadio":           {Label: "ka9q-radio sources", Help: "Channels from remote ka9q-radio radiod instances mounted as virtual tuners over IP multicast. Plaintext — trusted LANs only."},
	"SDRConfig.WatchdogIntervalMs":  {Help: "USB-disconnect watchdog poll interval (ms). 0 = default 30 s; negative disables it."},
	"SDRConfig.Autotune":            {Label: "Autotune", Help: "Track each dongle's carrier-frequency error on locked P25 Phase 1 control + voice and apply a digital correction so the demod's AFC starts near lock. Never rewrites hardware ppm — logs a suggested value. Off by default; safe to leave on."},
	"SDRConfig.CarrierOffsetWarnHz": {Label: "Carrier-offset warning (Hz)", Help: "Warn when the locked control carrier sits this far (Hz) from the configured frequency — a sign GT may be decoding a stronger adjacent site bleeding through, not the site you tuned. 0 = built-in default (4000 Hz); raise it for a high-drift dongle. Advisory only — never changes tuning or decode."},
	"SDRConfig.ClockCorrection":     {Label: "Clock correction", Help: "Lets a wideband SDR's voice and signalling taps follow the clock error its own control channel has measured (issue #1438). An SDR whose reference is a few ppm off receives every channel off frequency by the same ppm: the control channel still locks, but a voice chain has to find the carrier afresh at every key-up, and P25 Phase 2 voice gives out about 3.4 kHz off (4.4 ppm at 770 MHz). The correction is established only when the control channel's carrier AND its received symbol rate are off by the same ppm, which a mistyped frequency would not do; it needs a P25 control channel on the same SDR. Each tap is then moved by its channel's frequency times that error. No hardware setting changes, and nothing but those taps is moved, so calibrating the SDR is still the real fix. Unset = on; set false to keep every tap on its nominal frequency."},

	"DeviceConfig.Serial":           {Help: "USB serial that selects this dongle. Run `gophertrunk sdr list` to see attached serials."},
	"DeviceConfig.Role":             {Help: "Pool role hint. control/voice pin a P25-trunking dongle; wideband fans several channels off one stick; auto lets the pool decide; dedicated reserves the stick for the single-channel decoder (APRS, ADS-B, AIS, paging, ...) that names its serial — set automatically for such serials.", Options: opts("", "(auto)", "control", "control", "voice", "voice", "auto", "auto", "wideband", "wideband", "dedicated", "dedicated")},
	"DeviceConfig.PPM":              {Label: "PPM", Help: "Frequency-correction in parts-per-million. 0 suits any TCXO dongle."},
	"DeviceConfig.Gain":             {Help: "Tuner gain. 'auto' (or empty) is AGC; otherwise tenths of a dB (e.g. 496 → 49.6 dB). `gophertrunk sdr list` shows supported steps."},
	"DeviceConfig.GainElements":     {Label: "Per-stage gain", Help: "Set named tuner gain stages after gain is applied. Airspy R2 / Mini / HydraSDR: LNA, MIX and VGA, each 0-15 (the names SoapyAirspy uses), e.g. VGA=5. A stage left out keeps what gain set, and gain still picks AGC (auto) or manual. Other drivers ignore it with a startup warning."},
	"DeviceConfig.BiasTee":          {Label: "Bias-tee", Help: "Enable the dongle's 5 V bias-tee to power an external LNA through the antenna SMA."},
	"DeviceConfig.SampleRate":       {Label: "Own sample rate", Help: "Run this SDR at its own IQ rate (Hz) instead of sdr.sample_rate, for a radio that cannot reach the shared rate, e.g. an AirspyHF (768000, the rate its firmware advertises) beside 2.4 MS/s RTL-SDRs. Allowed on a role: control SDR, a role: wideband SDR (not an sdr.groups member), a role: voice SDR that scanner.conventional channels name with device: (the scanner owns it), or an SDR a single-channel decoder section (aprs, ais, dsc, adsb, paging, m17, mdc1200, fleetsync, lora) pins by serial; rejected elsewhere and with sdr.input_sample_rate. Lets a narrow control SDR (e.g. an Airspy Mini at 2500000) run beside a 10 MS/s wideband voice SDR. The radio must support the exact rate, or it is not used. 0 = sdr.sample_rate."},
	"DeviceConfig.RFAmp":            {Label: "RF amp", Help: "Engage the front-end RF amplifier on the 'auto' gain preset (the HackRF's ~14 dB amp). Lowers the noise figure for weak signals but can overload a front end near a strong transmitter, so it is off by default. Manual gain values are unaffected; ignored on devices without a switchable amp."},
	"DeviceConfig.NarrowbandFilter": {Label: "Narrowband filter", Help: "HackRF Pro only: engage the Pro's switchable narrowband anti-alias filter for tighter adjacent-channel rejection on narrowband voice (e.g. 12.5 kHz P25), trading usable bandwidth. Ignored, with a warning, on other boards."},
	"DeviceConfig.FPGADCBlock":      {Label: "FPGA DC block", Help: "HackRF Pro only: strip the zero-IF DC-offset spike in the FPGA before samples leave the device — a hardware alternative to the P25 voice path's software DC-block that also cleans the control channel. Ignored, with a warning, on other boards."},
	"DeviceConfig.BlogV4":           {Label: "Blog V4 mode", Help: "Force RTL-SDR Blog V4 mode (28.8 MHz ref + per-band routing) when EEPROM strings are blank so auto-detect misses it."},
	"DeviceConfig.BlogV4Lite":       {Label: "Blog V4 Lite", Help: "Select the two-band Blog V4 'Lite' variant. Set only on a V4L."},
	"DeviceConfig.Group":            {Help: "Makes this role: wideband SDR a member of the named sdr.groups entry. The group supplies the channel plan, voice/signalling taps and tuner strategy and plans this SDR's centre frequency (set center_freq_hz to pin it instead); the member keeps its own gain, ppm and bias tee."},
	"SDRConfig.Groups":              {Help: "Gang several role: wideband SDRs into one logical wideband receiver covering more spectrum than one can. Members tile the group's span with overlap; each channel and each voice grant is decoded by the member whose window covers it (their IQ is never combined, so ordinary RTL-SDRs with independent clocks work)."},
	"SDRGroupConfig.Name":           {Help: "Group name. Members set sdr.devices[].group to it; the spectrum view lists it as group:<name>. No spaces, ':' or '/'."},
	"SDRGroupConfig.LowHz":          {Label: "Span low", Hz: true, Help: "Optional low edge of the span the members must cover. Leave low and high at 0 to cover just the channel list; set them to a trunked system's whole voice band so grants anywhere in it are followed."},
	"SDRGroupConfig.HighHz":         {Label: "Span high", Hz: true, Help: "Optional high edge of the span the members must cover (see low)."},
	"SDRGroupConfig.OverlapHz":      {Label: "Overlap", Hz: true, Help: "How far adjacent members' windows overlap. 0 = auto: the widest channel tap (48 kHz, 144 kHz for TETRA) plus 25 kHz, so a carrier near a seam sits wholly inside one member."},
	"SDRGroupConfig.VoiceTaps":      {Help: "Virtual voice tuners allocated on EVERY member (see sdr.devices voice_taps). 0 = auto when no role: voice SDR exists."},
	"SDRGroupConfig.SignallingTaps": {Help: "P25 Phase 2 talker-alias harvesters allocated on every member (see sdr.devices signalling_taps)."},
	"SDRGroupConfig.TunerStrategy":  {Help: "DSP layout used on every member. auto picks by channel count (ddc up to 6, polyphase above). ols (overlap-save: one shared FFT per 20 ms block, each channel a small inverse FFT) is opt-in, adds 20 ms blocks plus a 2.5 ms filter delay, and needs sample_rate/40 to have only factors 2, 3 and 5 (else ddc).", Options: opts("", "(auto)", "ddc", "ddc", "polyphase", "polyphase", "ols", "ols (overlap-save)")},
	"SDRGroupConfig.Channels":       {Help: "Trunked control channels / Tier II carriers for the group, same entries as a wideband device's channels. Each is decoded by the member whose window covers it."},
	"SDRGroupConfig.Conventional":   {Help: "Continuous conventional channels for the group, same entries as a wideband device's conventional list. Each runs on the member whose window covers it."},
	"DeviceConfig.CenterFreqHz":     {Label: "Center frequency", Hz: true, Help: "Centre of the IQ band a wideband dongle covers. Every channel must fall within ± sample_rate/2 (5 % guard). Wideband only."},
	"DeviceConfig.TunerStrategy":    {Help: "DSP layout that extracts each narrow channel from the wide IQ. auto picks by channel count (ddc up to 6, polyphase above). ols (overlap-save: one shared FFT per 20 ms block, each channel a small inverse FFT) helps with several channels or voice taps on one SDR; it is opt-in, adds 20 ms blocks plus a 2.5 ms filter delay, and needs sample_rate/40 to have only factors 2, 3 and 5 (else ddc). Wideband only.", Options: opts("", "(auto)", "ddc", "ddc", "polyphase", "polyphase", "ols", "ols (overlap-save)")},
	"DeviceConfig.Channels":         {Help: "Repeater carriers a wideband dongle monitors; each binds a frequency to a trunking system name."},
	"DeviceConfig.Conventional":     {Label: "Conventional channels", Help: "Conventional channels a wideband dongle monitors continuously, each on its own tap with its own squelch, tone / NAC gate and calls, so overlapping transmissions record separately (no scanning). Same fields and modes as scanner.conventional (fm, nfm, am, p25, dmr, nxdn, nxdn48, dstar, ysf, dpmr; an AM channel squelches on squelch_cn_db, not squelch_dbfs); gain and device do not apply. Several channels may share one frequency when each has a distinct CTCSS / DCS tone (analog) or NAC (p25) that tells its transmissions apart. Issue #1288."},
	"DeviceConfig.VoiceTaps":        {Help: "Per-grant DDC voice tuners carved from a wideband dongle so one SDR covers CC + voice. 0 = auto: a couple of taps are enabled automatically when this wideband dongle serves a trunking system and no role: voice SDR is present; set a value to control concurrency. No hard cap (CPU scales per tap)."},
	"DeviceConfig.ControlHunt":      {Label: "Control hunt", Help: "Wideband only: ONE retunable control tap walks a P25 system's control_channels (like a role: control SDR's hunter) instead of a channels: tap per candidate, so CPU scales with one control tap, not the number of candidates. Every candidate must be inside this device's IQ window; leave the system out of channels:. Voice taps keep running."},
	"DeviceConfig.ControlHunts":     {Label: "Control hunts", Help: "For two or more P25 systems on this one wideband device: each listed system gets its own retunable control tap that walks only that system's control_channels, and each parks, loses its channel and moves on by itself. Use it instead of control_hunt / control_system / control_dwell_ms (both together is refused). Every candidate must be inside this device's IQ window. Each hunt is one always-on tap; the voice taps are shared."},
	"ControlHuntConfig.System":      {Help: "The trunking system this tap follows, by its name under trunking.systems. P25 only. It must have no channels: entry on this device, and may not share a control channel frequency with another hunted system."},
	"ControlHuntConfig.DwellMs":     {Label: "Dwell (ms)", Help: "How long this hunt tries each candidate before moving on. 0 = 5000 ms."},
	"DeviceConfig.ControlSystem":    {Label: "Control hunt system", Help: "The trunking system the control hunt follows. Required when more than one system is configured."},
	"DeviceConfig.ControlDwellMs":   {Label: "Control hunt dwell (ms)", Help: "How long the control hunt tries each candidate before moving on. 0 = 5000. The tap parks on the first candidate that decodes and moves on after 10 s without a decoded frame."},
	"DeviceConfig.SignallingTaps":   {Help: "P25 Phase 2 talker-alias harvesters: signalling-only DDC taps that decode FACCH-S aliases off granted traffic channels independent of the voice pool. 0 disables; 2-4 suits a busy Phase 2 system."},
	"DeviceConfig.IQCorrect":        {Label: "I/Q correct", Help: "Blind I/Q-imbalance correction before decimation. Validate with `gophertrunk replay -iq-correct -diag` before enabling."},
	"DeviceConfig.IQInvert":         {Label: "I/Q invert", Help: "Conjugate raw IQ (negate Q) to undo a spectrum-inverted front end (needed by some Soapy/USRP chains; critical for π/4-DQPSK like TETRA)."},

	"DeviceConfig.DCAvoid":         {Label: "DC-spike avoid", Help: "Tune a control SDR's LO off-channel and mix the channel back to baseband, off the front-end DC spur and its I/Q-image (the offset tuning SDRTrunk/OP25 use). Helps marginal sites; off by default (issue #402)."},
	"DeviceConfig.DCAvoidOffsetHz": {Label: "DC-avoid offset", Hz: true, Help: "LO offset in Hz when DC-spike avoid is on. 0 = auto (sample_rate/4). Must be < sample_rate/2."},

	"DeviceChannelConfig.FrequencyHz":        {Label: "Frequency", Hz: true, Help: "Repeater carrier frequency. Must lie inside the dongle's IQ band."},
	"DeviceChannelConfig.System":             {Help: "Name of the trunking.systems entry this carrier belongs to."},
	"DeviceChannelConfig.P25Phase1DemodMode": {Label: "P25 Ph1 demod mode", Help: "Per-site override of the system's demod path for this tap: blank inherits, or c4fm/fm vs cqpsk/lsm. Use when one P25 system mixes genuinely CQPSK/LSM sites with C4FM sites. Note: simulcast does NOT imply CQPSK — most simulcast systems are C4FM; pick cqpsk only where a strong signal won't lock in C4FM. P25 Phase 1 only."},

	"RTLTCPConfig.Addr":             {Label: "Address", Help: "host:port the rtl_tcp server listens on, e.g. 192.168.1.50:1234. Required."},
	"RTLTCPConfig.Serial":           {Help: "Virtual device serial reported by the pool. Empty derives one from the address."},
	"RTLTCPConfig.Role":             {Help: "Pool role hint: control / voice / auto. For role: wideband, dc_avoid and the other sdr.devices settings, add an sdr.devices entry with the same serial: it becomes this radio's plan, and the role goes there.", Options: roleOpts()},
	"RTLTCPConfig.PPM":              {Label: "PPM", Help: "Frequency-correction sent to the remote on open. 0 suits any TCXO dongle."},
	"RTLTCPConfig.Gain":             {Help: "Tuner gain: 'auto'/empty for AGC, else tenths of a dB."},
	"RTLTCPConfig.BiasTee":          {Label: "Bias-tee", Help: "Toggle the remote dongle's 5 V bias-tee (librtlsdr ≥ 0.7)."},
	"RTLTCPConfig.ConnectTimeoutMs": {Help: "TCP dial timeout in ms. 0 = driver default (3000)."},

	"SoapyRemoteConfig.Addr":                    {Label: "Address", Help: "SoapySDRServer host:port, e.g. 192.168.1.60:55132 (bare host gets :55132). Required."},
	"SoapyRemoteConfig.Driver":                  {Help: "SoapySDR device key on the server (uhd, lime, bladerf, hackrf, airspy, rtlsdr). Empty picks the server's first device."},
	"SoapyRemoteConfig.Args":                    {Help: "Extra SoapySDR kwargs as key=value,key2=value2 (server-side device selection)."},
	"SoapyRemoteConfig.MasterClockHz":           {Label: "Master clock", Hz: true, Help: "USRP master/reference clock in Hz. A USRP only streams integer decimations of it, so set it to make sample_rate an exact divisor (e.g. 61.44 MHz on a B210 → 6.144 MS/s). 0 = device default. Shorthand for master_clock_rate in args."},
	"SoapyRemoteConfig.Serial":                  {Help: "Virtual device serial reported by the pool. Empty derives one from the address."},
	"SoapyRemoteConfig.Role":                    {Help: "Pool role hint: control / voice / auto. For role: wideband, dc_avoid and the other sdr.devices settings, add an sdr.devices entry with the same serial: it becomes this radio's plan, and the role goes there.", Options: roleOpts()},
	"SoapyRemoteConfig.Format":                  {Help: "Wire sample format: CS16 (16-bit, default) or CF32 (32-bit float).", Options: opts("", "(default)", "CS16", "CS16", "CF32", "CF32")},
	"SoapyRemoteConfig.StreamProtocol":          {Help: "Stream transport. Only tcp is implemented.", Options: opts("", "(default)", "tcp", "tcp")},
	"SoapyRemoteConfig.StreamMTU":               {Label: "Stream MTU", Help: "Stream endpoint MTU in bytes (sent as the remote:mtu stream arg). 0 = SoapyRemote default 1500. Raise for jumbo-frame / high-throughput links. This is a stream arg, so it cannot go in Args."},
	"SoapyRemoteConfig.StreamWindow":            {Label: "Stream window", Help: "Stream flow-control window in bytes (sent as the remote:window stream arg). 0 = client default 8 MiB. Raise on high-latency / high-bandwidth links to keep the pipe full. Must be >= stream MTU. This is a stream arg, so it cannot go in Args."},
	"SoapyRemoteConfig.PPM":                     {Label: "PPM", Help: "Frequency-correction applied on open (best-effort)."},
	"SoapyRemoteConfig.Gain":                    {Help: "Tuner gain: 'auto'/empty for AGC, else tenths of a dB."},
	"SoapyRemoteConfig.BiasTee":                 {Label: "Bias-tee", Help: "Toggle the remote device's bias-tee (best-effort)."},
	"SoapyRemoteConfig.ConnectTimeoutMs":        {Help: "TCP dial timeout in ms. 0 = driver default (3000)."},
	"SoapyRemoteConfig.Diversity":               {Help: "Spatial diversity combiner. Empty = single channel. 'mrc' opens RX0+RX1 and phase-coherently combines them, tracking the branch gain so it suits both shared-LO front-ends (B210) and separate daughterboards with independent PLLs (X310 + TwinRX). 'mrc-static' freezes the gain after one estimate (the pre-tracking behaviour), for A/B. Experimental.", Options: opts("", "(none)", "mrc", "mrc", "mrc-static", "mrc-static")},
	"SoapyRemoteConfig.Antenna":                 {Help: "RX antenna port per channel, in channel order. [RX1] pins a single (non-diversity) receiver's port; [RX1, RX2] assigns RX1->channel 0, RX2->channel 1 for an X310 under diversity: mrc. Empty leaves the device default. Use this, NOT antenna= in args — an antenna= there only reaches make() and never selects the per-channel port (it is rejected)."},
	"SoapyRemoteConfig.Antennas":                {Help: "Legacy alias for Antenna (RX antenna port per channel). Still honoured for existing configs; prefer antenna:. Setting both is an error."},
	"SoapyRemoteConfig.DiversityCapture":        {Label: "Diversity capture", Help: "Path PREFIX for a one-shot dump of the PRE-COMBINE per-branch IQ (<prefix>.br0.cs16, .br1.cs16, .diversity.json). Every other IQ tap is post-combine, so this is the only capture that can be replayed through a different combiner. Needs diversity: mrc. Empty disables."},
	"SoapyRemoteConfig.DiversityCaptureSeconds": {Label: "Diversity capture seconds", Help: "Length of that dump, 1..1200 (0 = 5 s). Two CS16 branches run to tens of MB/s at high rates, and a 1 GiB per-branch cap applies regardless."},
	"SoapyRemoteConfig.DiversityCaptureFormat":  {Label: "Diversity capture format", Help: "Branch container: cs16 (default, headerless int16 pairs) or flac (lossless, typically 30-50% smaller, bit-exact — decodes to the same samples). flac needs a capture rate <= 1 MS/s; above that the dump falls back to cs16 with a warning.", Options: opts("", "cs16 (default)", "cs16", "cs16", "flac", "flac")},
	"SoapyRemoteConfig.VerboseDebug":            {Label: "Verbose RPC debug", Help: "Log every control-channel RPC to this server — decoded call name and arguments plus a hex dump — at DEBUG. The SoapyRemote wire carries no schema, so a server-side 'Unconsumed payload bytes N' never says which call was mis-shaped; this is the other half of that conversation. Needs log level debug. Diagnostic only; leave off for normal operation."},

	"SDRConfig.Sidecar":              {Help: "External IQ producers mounted as virtual tuners. A sidecar is any process that owns a radio and streams raw IQ to GopherTrunk over a pipe or socket — a UHD/RFNoC program, a GNU Radio flowgraph, a vendor tool with no SoapySDR support — steered by a 5-byte UDP command protocol."},
	"SidecarConfig.Transport":        {Help: "How the IQ arrives: unix_pipe (a FIFO path), tcp (GopherTrunk dials the sidecar) or udp (GopherTrunk binds and the sidecar sends). Default tcp. unix_pipe is not available on Windows.", Options: opts("", "(default: tcp)", "unix_pipe", "unix_pipe", "tcp", "tcp", "udp", "udp")},
	"SidecarConfig.DataAddr":         {Label: "Data address", Help: "FIFO path for unix_pipe, or host:port for tcp/udp. Required."},
	"SidecarConfig.ControlAddr":      {Label: "Control address", Help: "The sidecar's UDP command socket, host:port. Empty means the sidecar owns tuning and GopherTrunk's frequency/rate/gain setters do nothing — fine for a fixed feed, but a trunked system that must follow voice grants will not work."},
	"SidecarConfig.Format":           {Help: "Wire sample format: cs16 (16-bit signed I/Q, default) or complex64 (32-bit float I/Q — no conversion cost locally, twice the bytes over a network).", Options: opts("", "(default: cs16)", "cs16", "cs16", "complex64", "complex64")},
	"SidecarConfig.SampleRateHz":     {Label: "Sample rate", Hz: true, Help: "The rate the sidecar delivers, in Hz. Required: the stream carries no metadata, so a wrong value mis-sizes every downstream filter and mis-tunes every channel."},
	"SidecarConfig.FreqMinHz":        {Label: "Min frequency", Hz: true, Help: "Lowest tunable centre frequency, for the whole-device hunt sweep. 0 with max leaves the range unknown."},
	"SidecarConfig.FreqMaxHz":        {Label: "Max frequency", Hz: true, Help: "Highest tunable centre frequency. Must be above the minimum when both are set."},
	"SidecarConfig.Serial":           {Help: "Virtual device serial reported by the pool. Empty derives one from the data address."},
	"SidecarConfig.Role":             {Help: "Pool role hint: control / voice / auto. For role: wideband, dc_avoid and the other sdr.devices settings, add an sdr.devices entry with the same serial: it becomes this radio's plan, and the role goes there.", Options: roleOpts()},
	"SidecarConfig.Gain":             {Help: "Gain sent to the sidecar on open: 'auto'/empty for AGC, else tenths of a dB. What it means is the sidecar's business."},
	"SidecarConfig.ConnectTimeoutMs": {Help: "TCP dial / FIFO open timeout in ms. 0 = driver default (3000). A FIFO open blocks until a writer attaches, so this is what stops a sidecar that never starts from hanging the daemon."},

	"IIOConfig.Addr":                   {Label: "Address", Help: "The board's address: 192.168.2.1 (USB-network default), a hostname, host:port, or a libiio URI like ip:192.168.2.1. Port defaults to 30431. Required."},
	"IIOConfig.Serial":                 {Help: "Virtual device serial reported by the pool. Empty derives one from the address."},
	"IIOConfig.Role":                   {Help: "Pool role hint: control / voice / auto. For role: wideband, dc_avoid and the other sdr.devices settings, add an sdr.devices entry with the same serial: it becomes this radio's plan, and the role goes there.", Options: roleOpts()},
	"IIOConfig.Gain":                   {Help: "'auto'/empty for the AD9361 AGC (slow_attack), else tenths of a dB (400 = 40 dB; RX range about 0-73 dB)."},
	"IIOConfig.RFBandwidthHz":          {Label: "RF bandwidth", Hz: true, Help: "AD9361 RX analog bandwidth in Hz. 0 follows sdr.sample_rate (clamped to 200 kHz-56 MHz)."},
	"IIOConfig.RFPort":                 {Label: "RF port", Help: "AD9361 RX input (rf_port_select), e.g. A_BALANCED. Empty leaves the board's setting."},
	"IIOConfig.ConnectTimeoutMs":       {Help: "TCP dial and per-command timeout in ms. 0 = driver default (5000)."},
	"ESPSDRConfig.Port":                {Help: "The board's serial port: /dev/ttyACM0 (native USB), /dev/ttyUSB0 (USB-UART bridge), /dev/cu.usbmodem1101, COM5. `gophertrunk espsdr list` names the candidates. Give this or Host."},
	"ESPSDRConfig.Host":                {Help: "Instead of a port: the network address of an ESP32-S31 running the esp32s31-stream firmware, which streams continuous 8-bit IQ over Ethernet (JSON control over HTTP, ESR2 packets over UDP): an IPv4 address with an optional HTTP port (192.168.1.50, 192.168.1.50:8080) or http:// and a host name (http://esp-sdr.local). It tunes 2150-2800 MHz. Not tested on hardware yet."},
	"ESPSDRConfig.Serial":              {Help: "Device serial reported by the pool. Empty derives one from the port (espsdr:ttyACM0) or the host (espsdr:192.168.1.50). It may not be an sdr.devices serial or, for a burst board, a decoder section's SDR."},
	"ESPSDRConfig.Baud":                {Help: "UART rate for a board behind a USB-UART bridge. 0 = 2000000 (1000000 is tried as well). A native USB port ignores it. Not for a board on the network."},
	"ESPSDRConfig.Reset":               {Help: "What to do with DTR/RTS on open: auto (default, by port type), none, bridge (USB-UART auto-reset circuit), s2 (USB OTG) or jtag (USB Serial/JTAG). Not for a board on the network.", Options: opts("", "(auto)", "none", "none", "bridge", "bridge", "s2", "s2", "jtag", "jtag")},
	"ESPSDRConfig.SampleRate":          {Label: "Sample rate", Help: "Rate in S/s. A burst rate the chip offers (16, 40 or 80 MS/s on most chips; `gophertrunk espsdr probe` lists them) captures bursts with gaps between them. On an ESP32-S3 over its native USB port 15625, 31250, 62500, 125000 or 250000 streams continuous IQ (8-bit at 250000, 16-bit below), which a decoder section can use; another chip or connection refuses it and the board does not open. 0 = the lowest burst rate of 16 MS/s or more. On a board with a Host: 16000000 or 20000000, or a whole fraction of either from 1250000 up (4000000, 2000000, 2500000 …), which GopherTrunk filters down from the board streaming 16 or 20 MS/s when its Ethernet link carries that; on a slower link 4000000 and 8000000 stream as the board makes them, unfiltered, so neighbouring signals alias in. With a board rate: any whole fraction of it from 1250000 to 20000000. 0 keeps the board's own rate (20 MS/s from a board at 40). sdr.sample_rate does not apply."},
	"ESPSDRConfig.BoardRate":           {Label: "Board rate", Help: "Host only: pins the rate the ESP32-S31 streams at (4000000, 8000000, 16000000, 20000000 or 40000000), filtered and decimated by GopherTrunk to the sample rate. The board takes every n-th sample at 4 and 8 MS/s with no filter, so their neighbours alias in; 40000000 with a sample rate of 20000000 gives 20 MS/s with a sharper band edge than the board's own 20 and needs Gigabit Ethernet end to end (about 687 Mbit/s). 0 lets GopherTrunk choose from the sample rate."},
	"ESPSDRConfig.CenterFreqHz":        {Label: "Centre frequency", Help: "Tunes the board at start-up, in Hz (100-6000 MHz accepted; the chips receive about 1850-2950 MHz, plus 5180-5800 MHz on the ESP32-C5). 0 leaves it untuned until the Spectrum view tunes it. On an ESP32-S31 on the network: 2150-2800 MHz."},
	"ESPSDRConfig.Gain":                {Help: "Empty leaves the board's own setting; 'auto' for the chip's AGC; otherwise a gain-table index ×10 (200 = index 20). Indices are not decibels."},
	"ESPSDRConfig.PPM":                 {Help: "The board crystal's error in ppm, fractions allowed (one ppm is 2.4 kHz at 2.4 GHz). The firmware has no correction of its own, so GopherTrunk applies it to the tuning. `gophertrunk espsdr ppm` measures it against a known carrier."},
	"ESPSDRConfig.BandwidthMHz":        {Label: "Bandwidth (MHz)", Help: "Pins the analog filter in MHz. 0 = the narrowest the chip offers at or above the sample rate. On an ESP32-S31 on the network: 0 follows the rate (at least 13 MHz), otherwise 13-54."},
	"ESPSDRConfig.Spectrum":            {Help: "Where the Spectrum view's spectra come from: auto (default) uses the board's on-chip FFT when it offers the view's FFT size at the current rate, otherwise the IQ bursts; bursts always computes them from the bursts.", Options: opts("", "(auto)", "bursts", "bursts")},
	"ESPSDRConfig.GPIO":                {Label: "GPIO outputs", Help: "Drives the burst firmware's spare GPIO outputs (an antenna switch) each time the board opens: entries of <pin>=<state>, a silicon GPIO number and Z (off, high impedance), 0 (low) or 1 (high), e.g. 4=1, 14=0. `gophertrunk espsdr gpio` lists the pins a board offers (the firmware leaves out flash, USB and UART pins). A board that resets when its port opens (behind a USB-UART bridge, an ESP32-S2) comes up with every pin at Z, so the settings are sent on every open; the Devices page can change them while the daemon runs, until the board is next opened. Not for a board on the network: the ESP32-S31's streaming firmware has no GPIO outputs. Not tested on hardware yet."},
	"ESPSDRConfig.DCCorrection":        {Label: "DC correction", Help: "Host only: switches the ESP32-S31's analog DC calibration on (the board's default) or off. It runs whenever reception starts under a manual gain, measuring the residual offset and trimming it at the receiver; under the AGC the chip's own calibration is used instead. GopherTrunk puts the setting back if another client changes it. Unset leaves the board's own setting. The Devices page shows what the last calibration measured. Not tested on hardware yet."},
	"Ka9qRadioConfig.Addr":             {Label: "Address", Help: "ka9q-radio status+command multicast group: an mDNS name like hf.local (or hf.local:5006), or a literal 239.x.x.x:5006. Missing port defaults to 5006. Required. Not for a board on the network, whose spectra always come from its stream."},
	"Ka9qRadioConfig.SSRC":             {Label: "SSRC", Help: "Channel's RTP SSRC within the radiod instance (e.g. 162550). Required, non-zero."},
	"Ka9qRadioConfig.Serial":           {Help: "Virtual device serial reported by the pool. Empty derives one from the address + SSRC."},
	"Ka9qRadioConfig.Role":             {Help: "Pool role hint: control / voice / auto. For role: wideband, dc_avoid and the other sdr.devices settings, add an sdr.devices entry with the same serial: it becomes this radio's plan, and the role goes there.", Options: roleOpts()},
	"Ka9qRadioConfig.Data":             {Label: "Data group", Help: "Optional: pin the IQ multicast group (239.x.x.x:5004), skipping status-poll discovery. Missing port defaults to 5004."},
	"Ka9qRadioConfig.SampleRate":       {Label: "Sample rate", Hz: true, Help: "Optional: pin the channel IQ rate in Hz, skipping OUTPUT_SAMPRATE discovery."},
	"Ka9qRadioConfig.Encoding":         {Help: "Optional: pin the wire sample encoding, skipping OUTPUT_ENCODING discovery.", Options: opts("", "(auto-discover)", "s16be", "s16be", "s16le", "s16le", "f32le", "f32le", "f32be", "f32be")},
	"Ka9qRadioConfig.Channels":         {Help: "Optional: pin the output channel count (2 for raw IQ)."},
	"Ka9qRadioConfig.ConnectTimeoutMs": {Help: "mDNS resolution / status-poll timeout in ms. 0 = driver default (3000)."},

	// ---- Trunking ----------------------------------------------------------
	"TrunkingConfig.Systems":           {Help: "Trunked radio networks to follow. Add by hand, by RadioReference browse, or by PDF/CSV import. Each system (and each site of a network) needs its own control-channel SDR; the wideband path can share one SDR across DMR/P25/TETRA control channels (TETRA voice still follows on a role: voice SDR). Cross-site duplicates are collapsed by recordings.dedup."},
	"TrunkingConfig.CallTimeoutMs":     {Help: "Inactivity window before the watchdog ends a call and frees its voice SDR. 0 = 30 s."},
	"TrunkingConfig.VoiceHangtimeMs":   {Help: "End-of-transmission window for every voice protocol — ends a call this long after the last voice frame. 0 = 3.5 s."},
	"TrunkingConfig.VoiceCallGrouping": {Help: "How recordings split: transmission (one file per over) or conversation (group same-TG overs). Empty = transmission.", Options: opts("", "(default: transmission)", "transmission", "transmission", "conversation", "conversation")},

	"EncryptedCallsConfig.Mode":             {Help: "Encrypted-call handling. follow (default) holds a voice SDR for the whole call; metadata follows briefly to capture talker alias / RID then releases (as soon as the alias completes, or after the follow window); ignore never ties up a voice SDR. Calls you have a matching encryption key for are always followed.", Options: opts("", "(default: follow)", "follow", "follow", "metadata", "metadata", "ignore", "ignore")},
	"DataCallsConfig.Mode":                  {Help: "Data-call handling (P25 SNDCP data grants). follow (default) takes a voice SDR for the data call like a voice grant; metadata never takes one and logs each data grant once at INFO; ignore never takes one and logs at DEBUG only. The grant still appears on the events stream and grant webhook. Emergency grants are always followed.", Options: opts("", "(default: follow)", "follow", "follow", "metadata", "metadata", "ignore", "ignore")},
	"EncryptedCallsConfig.MetadataFollowMs": {Help: "Metadata mode only: how long (ms) to follow an encrypted call after it is known encrypted before releasing the voice SDR. 0 = engine default (1500 ms)."},
	"EncryptedCallsConfig.RecheckMs":        {Help: "Metadata / ignore modes, P25: how long (ms) a transmission found encrypted is remembered, so the control channel's repeats of its grant are not followed again. When the time is up the next grant is followed (that picks up a clear reply nothing announced). 0 = engine default (4000 ms); -1 = off, follow every repeat again."},

	"SystemConfig.Name":            {Help: "Unique label for this system. Used in the UI and to name its talkgroup sidecar."},
	"SystemConfig.Protocol":        {Help: "Trunking protocol this system uses.", Options: protocolOpts()},
	"SystemConfig.ControlChannels": {Label: "Control channels", FreqList: true, Help: "One or more control-channel frequencies. The hunter tries each until one locks."},
	"SystemConfig.TalkgroupFile":   {Help: "Path to this system's talkgroup CSV sidecar (edit it with [t] / the talkgroup editor)."},
	"SystemConfig.RIDAliasFile":    {Label: "RID alias file", Help: "Optional CSV/JSON catalogue of radio-ID (subscriber) aliases for this system."},
	"SystemConfig.ScanMode":        {Help: "This system's own scan mode: all (follow every grant on it) or list (only its talkgroups flagged Scan). Empty = use the Scanner section's scan mode. A value here is not changed by the runtime scan-mode toggle.", Options: opts("", "(use scanner.scan_mode)", "all", "all", "list", "list")},
	"SystemConfig.P25BandPlan":     {Label: "P25 band plan", Help: "Static IDEN_UP slot seeds for P25 Phase 1 sites that route grants through an unannounced channel ID. P25 Phase 1 only."},
	"SystemConfig.DMRBandPlan":     {Label: "DMR band plan", Help: "LCN→frequency map REQUIRED for DMR Tier III voice grants. Pick linear (grid) or table (explicit list). DMR only."},
	"SystemConfig.NXDNBandPlan":    {Label: "NXDN band plan", Help: "Channel→frequency map REQUIRED for NXDN voice grants (VCALL_ASSGN references a channel number). Pick linear (grid) or table (explicit list). NXDN only."},
	"SystemConfig.EncryptionKeys":  {Help: "Operator-held decryption keys: DMR RC4 'Enhanced Privacy', P25 ADP / DES / AES, the NXDN 15-bit scrambler. No key recovery is performed."},
	"SystemConfig.DataCalls":       {Help: "Whether data (non-voice) grants on this system take a voice SDR. Data calls carry no audio, so metadata / ignore keep the voice pool for voice (issue #1429)."},
	"SystemConfig.EncryptedCalls":  {Help: "How scarce voice SDRs are allocated to encrypted calls on this system, so encrypted traffic can't starve clear calls (issue #711)."},
	// SystemConfig advanced protocol knobs (edited under the Advanced group).
	"SystemConfig.TETRAColourCode":         {Label: "TETRA colour code", Help: "30-bit extended colour code seeding the TETRA descrambler. Set to the cell's colour code. TETRA only."},
	"SystemConfig.TETRAMCC":                {Label: "TETRA MCC", Help: "Mobile Country Code (0..1023) — the MNI half of the extended colour code. Set for DMO so the traffic descramble/colour recovery uses the right network MNI. TETRA DMO only."},
	"SystemConfig.TETRAMNC":                {Label: "TETRA MNC", Help: "Mobile Network Code (0..16383) — the MNI half of the extended colour code. Set for DMO so the traffic descramble/colour recovery uses the right network MNI. TETRA DMO only."},
	"SystemConfig.TETRAChannel":            {Label: "TETRA channel", Help: "Which TETRA logical channel each burst carries (sch/hd, sch/f, sch/hu, bsch, aach). Empty = sch/hd. TETRA only."},
	"SystemConfig.TETRAChannelCoding":      {Label: "TETRA channel coding", Help: "Gate the full ETSI channel-coding chain. on (default, live captures) or off (raw-dibit fixtures). TETRA only."},
	"SystemConfig.TETRATrafficLMS":         {Label: "TETRA traffic LMS", Help: "Midamble-trained LMS equalizer on the traffic-burst soft path: trains on each burst's known training sequence, freezes the taps, and re-derives the soft TCH/S LLRs from the equalized symbols. off (default) or on — opt-in until an on-air capture A/B (GT_TETRA_LMS) confirms the gain. TETRA only."},
	"SystemConfig.TETRAClockMode":          {Label: "TETRA clock mode", Help: "Symbol-timing recovery: gardner (default, live SDR) or naive (sample-aligned fixtures). TETRA only."},
	"SystemConfig.TETRAStatusIntervalSecs": {Label: "TETRA status interval (s)", Help: "How often the debug 'tetra: decode status' line is emitted, and the window its counters accumulate over. 0 = 5 s default. Debug diagnostics only. TETRA only."},
	"SystemConfig.LTRFCSMode":              {Label: "LTR FCS mode", Help: "CRC-7 FCS check on LTR Status words. on (default) or off (un-populated fixtures). LTR only."},
	"SystemConfig.LTRManchesterMode":       {Label: "LTR Manchester mode", Help: "LTR sub-audible decode: soft (default), strict, or off/nrz. LTR only."},
	"SystemConfig.P25Phase1DemodMode":      {Label: "P25 Ph1 demod mode", Help: "Phase 1 symbol recovery: c4fm/fm (default, correct for most systems including most simulcast) or cqpsk/lsm (only for systems that actually transmit linear/LSM modulation). Simulcast alone does not require cqpsk. P25 Phase 1 only."},
	"SystemConfig.P25Phase2TrellisMode":    {Label: "P25 Ph2 trellis", Help: "Ignored: Phase 2 signalling now decodes on the real TDMA air format, whose channel coding is fixed. Still accepted so existing configs load; the daemon warns at start-up and reload that it can be removed."},
	"SystemConfig.P25Phase2RSMode":         {Label: "P25 Ph2 RS", Help: "Ignored: Phase 2 signalling now decodes on the real TDMA air format, whose channel coding is fixed. Still accepted so existing configs load; the daemon warns at start-up and reload that it can be removed."},
	"SystemConfig.P25Phase2InterleaveMode": {Label: "P25 Ph2 interleave", Help: "Ignored: Phase 2 signalling now decodes on the real TDMA air format, whose channel coding is fixed. Still accepted so existing configs load; the daemon warns at start-up and reload that it can be removed."},
	"SystemConfig.P25Phase2ScramblerMode":  {Label: "P25 Ph2 scrambler", Help: "Ignored: Phase 2 signalling now decodes on the real TDMA air format, whose channel coding is fixed. Still accepted so existing configs load; the daemon warns at start-up and reload that it can be removed."},
	"SystemConfig.P25Phase2SoftDecision":   {Label: "P25 Ph2 soft decision", Help: "Soft-decision demod on the traffic-channel MAC trellis (~1.5-2 dB gain on weak signals; recovers clear-MAC source RIDs). off (default) or on. P25 Phase 2 only."},
	"SystemConfig.P25Phase2Equalizer":      {Label: "P25 Ph2 equalizer", Help: "Blind CMA adaptive equalizer on the traffic-channel symbol stream; removes residual inter-symbol interference (multipath / timing / RRC mismatch) ahead of the differential decode. off (default) or on. Helps ISI-limited channels; neutral on purely AWGN-limited ones. P25 Phase 2 only."},
	"SystemConfig.P25Phase2DCBlock":        {Label: "P25 Ph2 DC block", Help: "DC-removal high-pass on the traffic-channel receiver; strips a zero-IF front end's LO-leakage spur from an on-channel voice DDC (the same stage the P25 Phase 1 and TETRA voice receivers run). off (default) or on. P25 Phase 2 only."},
	"SystemConfig.P25Phase1SoftDecision":   {Label: "P25 Ph1 soft decision", Help: "Per-bit soft Viterbi on the control channel's TSBK trellis, driven by the C4FM 4-level soft symbols; recovers coding gain the hard slicer discards on marginal signals (CRC still corroborates every block). off (default) or on. C4FM sites only — CQPSK/LSM decodes hard regardless. P25 Phase 1 only."},
	"SystemConfig.P25Phase1ChannelFilter":  {Label: "P25 Ph1 channel filter", Help: "Channel-select filter (±6.25 kHz, following the carrier) ahead of the control-channel receiver's FM discriminator. on (default): decodes the tuned channel, not the strongest carrier nearby, and gains several dB on a weak signal; tolerates about ±6 kHz of tuner error. off: the unfiltered receiver, which locks with the tuner up to about ±18 kHz off but may decode a neighbour channel. Prefer setting ppm. C4FM, P25 Phase 1 only."},
	"SystemConfig.P25QuietNonControlDUID":  {Label: "P25 quiet non-control DUID", Help: "Silence the per-frame 'non-control DUID' debug log line (TDU spam on a busy control channel). Log hygiene only — decode behaviour is unchanged. P25 Phase 1 only."},
	"SystemConfig.P25Phase2ClockMode":      {Label: "P25 Ph2 clock", Help: "Symbol-timing recovery: gardner (default, live SDR) or naive (fixtures). P25 Phase 2 only."},
	"SystemConfig.DMRInterleavedVoice":     {Label: "DMR interleaved voice", Help: "Override the 2-slot interleaved DMR voice decoder. Unset = on for DMR Tier II conventional & Tier III (single-slot only for Tier I direct-mode); set true/false to force. DMR only."},
	"SystemConfig.DMRColorCode":            {Label: "DMR colour code", Help: "Pin a conventional DMR (IPSC / linked-repeater) system to one colour code (0-15). Bursts on any other colour code are dropped, keeping a co-channel system off the call log. Unset = accept every colour code (read off air). Conventional DMR (dmr-tier2 / dmr-tier1) only."},
	"SystemConfig.NXDNViterbiMode":         {Label: "NXDN Viterbi mode", Help: "K=5 Viterbi FEC on the NXDN CAC. spec (default), on (older fixtures), or off. NXDN only."},
	"SystemConfig.NXDNSoftDecision":        {Label: "NXDN soft decision", Help: "Per-bit soft Viterbi on the spec CAC decode, driven by the 4-level soft symbols; recovers coding gain the hard slicer discards on marginal signals. off (default) or on. NXDN only."},
	"SystemConfig.NXDNAFC":                 {Label: "NXDN carrier AFC", Help: "Post-clock coarse carrier-offset correction for a rig with a real tuner ppm error. off (default) or on. Off by default because NXDN's unwhitened CAC runs make the coarse tracker drift on a clean, centred signal. NXDN only."},
	"SystemConfig.NXDNDeviationHz":         {Label: "NXDN deviation", Help: "Peak FM deviation (Hz) the NXDN slicer is calibrated to. 0 = spec 1800 Hz; try 2400 for bimodal captures. NXDN only."},
	"SystemConfig.EDACSBCHMode":            {Label: "EDACS BCH mode", Help: "BCH(40,28,2) FEC on the EDACS CCW. on (default) or off (pre-stripped fixtures). EDACS only."},
	"SystemConfig.MPT1327BCHMode":          {Label: "MPT1327 BCH mode", Help: "BCH(63,38) FEC on the MPT1327 codeword. on (default) or off (pre-stripped fixtures). MPT1327 only."},
	"SystemConfig.MPT1327CWSCTolerance":    {Label: "MPT1327 CWSC tolerance", Help: "Hamming-distance threshold for the MPT1327 sync code. Empty = 2; 0/exact, or 0–15. MPT1327 only."},
	"SystemConfig.MotorolaBCHMode":         {Label: "Motorola BCH mode", Help: "Obsolete and ignored (issue #1143): the real SmartNet OSW FEC (interleave + parity ECC + CRC-10) always runs. Safe to delete."},
	"SystemConfig.MotorolaBandPlan":        {Label: "Motorola band plan", Help: "SmartNet channel-number → frequency table: 800_standard (default), 800_rebanded, 800_splinter, 900, or custom for VHF/UHF (OBT) — the custom plan needs the fields below. Motorola only."},
	"SystemConfig.MotorolaCustomBandPlan":  {Label: "Motorola custom VHF/UHF band plan", Help: "Base/spacing/offset for a VHF or UHF (OBT) SmartNet system. Required when the band plan is custom; ignored otherwise."},
	"SystemConfig.DStarFECMode":            {Label: "D-STAR FEC mode", Help: "How the D-STAR header is read. on (default): the on-air FEC section every radio sends. off: unencoded header bits, for input de-FEC'd elsewhere. D-STAR only."},

	"MotorolaCustomBandPlanConfig.BaseHz":    {Label: "Base frequency", Hz: true, Help: "Downlink frequency of the base channel (the channel numbered by offset)."},
	"MotorolaCustomBandPlanConfig.HighHz":    {Label: "Highest frequency", Hz: true, Help: "Downlink frequency of the highest channel, inclusive. Bounds which command values read as channels."},
	"MotorolaCustomBandPlanConfig.SpacingHz": {Label: "Spacing", Hz: true, Help: "Channel step, commonly 12500 or 25000."},
	"MotorolaCustomBandPlanConfig.Offset":    {Label: "Base channel offset", Help: "Channel number that maps to the base frequency (OBT systems often start at 380, not 0)."},

	"P25BandPlanEntryConfig.ChannelID":       {Help: "4-bit IDEN_UP slot index (0–15)."},
	"P25BandPlanEntryConfig.BaseHz":          {Label: "Base frequency", Hz: true, Help: "IDEN_UP base frequency for this slot."},
	"P25BandPlanEntryConfig.SpacingHz":       {Label: "Spacing", Hz: true, Help: "Channel spacing for this slot."},
	"P25BandPlanEntryConfig.TxOffsetHz":      {Label: "TX offset (Hz)", Help: "Transmit offset per the on-air IDEN_UP field (signed Hz)."},
	"P25BandPlanEntryConfig.BandwidthHz":     {Label: "Bandwidth", Hz: true, Help: "Channel bandwidth (informational; not used to resolve frequencies)."},
	"P25BandPlanEntryConfig.SlotsPerCarrier": {Label: "TDMA slots per carrier", Help: "0 or 1 for an FDMA (Phase 1 voice) channel ID; 2 or 4 for a TDMA (Phase 2 voice) channel ID, whose grant channel numbers count timeslots (carrier = number / slots). Use the slot count the site's IDEN_UP_TDMA would announce."},

	"DMRBandPlanConfig.Linear":           {Help: "Regular base+spacing grid: freq = base + (lcn − offset) × spacing."},
	"DMRBandPlanConfig.Table":            {Help: "Explicit LCN→frequency list for sites that don't fall on a regular grid."},
	"DMRLinearBandPlanConfig.BaseHz":     {Label: "Base frequency", Hz: true, Help: "Downlink frequency of the first LCN."},
	"DMRLinearBandPlanConfig.SpacingHz":  {Label: "Spacing", Hz: true, Help: "Frequency step between consecutive LCNs."},
	"DMRLinearBandPlanConfig.Offset":     {Help: "LCN the grid starts numbering from. Set 1 for sites that number LCNs from 1."},
	"DMRBandPlanTableEntryConfig.LCN":    {Label: "LCN", Help: "12-bit Logical (Physical) Channel Number from the grant CSBK."},
	"DMRBandPlanTableEntryConfig.FreqHz": {Label: "Frequency", Hz: true, Help: "Downlink frequency this LCN maps to."},

	"NXDNBandPlanConfig.Linear":            {Help: "Regular base+spacing grid: freq = base + (channel − offset) × spacing."},
	"NXDNBandPlanConfig.Table":             {Help: "Explicit channel→frequency list for sites that don't fall on a regular grid."},
	"NXDNLinearBandPlanConfig.BaseHz":      {Label: "Base frequency", Hz: true, Help: "Downlink frequency of the first channel."},
	"NXDNLinearBandPlanConfig.SpacingHz":   {Label: "Spacing", Hz: true, Help: "Frequency step between consecutive channels."},
	"NXDNLinearBandPlanConfig.Offset":      {Help: "Channel the grid starts numbering from. Set 1 for sites that number channels from 1."},
	"NXDNBandPlanTableEntryConfig.Channel": {Label: "Channel", Help: "Traffic-channel number from the VCALL_ASSGN message."},
	"NXDNBandPlanTableEntryConfig.FreqHz":  {Label: "Frequency", Hz: true, Help: "Downlink frequency this channel maps to."},

	"EncryptionKeyConfig.KeyID":     {Label: "Key ID", Help: "Key identifier the radios carry in the privacy header, so a system that rotates keys still resolves."},
	"EncryptionKeyConfig.Talkgroup": {Help: "Optional: use this key only for calls on this talkgroup, for systems that give every talkgroup the same key ID but a different key. Wins over an entry without a talkgroup for the same key ID; 0 = every talkgroup. Issue #1261."},
	"EncryptionKeyConfig.Algorithm": {Help: "Decryption algorithm: rc4 covers DMR Enhanced Privacy and P25 ADP (40-bit key); des = P25 DES-OFB (64-bit); tdes = P25 Triple-DES (128/192-bit); aes = P25 AES-128/256 (the key length picks the variant); scrambler = the NXDN 15-bit voice scrambler (Kenwood / Icom privacy, decimal key 1..32767, key_id 0..63 as the SACCH VCALL names it).", Options: opts("rc4", "rc4 (DMR Enhanced Privacy / P25 ADP)", "des", "des (P25 DES-OFB)", "tdes", "tdes (P25 Triple-DES)", "aes", "aes (P25 AES-128 / AES-256)", "scrambler", "scrambler (NXDN 15-bit scrambler)")},
	"EncryptionKeyConfig.Key":       {Help: "Raw key, hex-encoded (spaces and a 0x prefix are tolerated) — except algorithm scrambler, whose key is the radio's decimal 15-bit key, 1..32767."},

	"SystemConfig.EncryptionKeyFiles":     {Help: "KFDtool encrypted key containers (.ekc). The daemon decrypts each at startup and adds its traffic keys (TEKs) to this system's keys, so they stay encrypted at rest; an encryption_keys entry with the same key ID wins. Decrypted keys are held in memory only. Create and edit containers with `gophertrunk ekc` (create, add, remove, passwd, import moves encryption_keys into one)."},
	"EncryptionKeyFileConfig.Path":        {Help: "Path to the .ekc file exported by KFDtool."},
	"EncryptionKeyFileConfig.Password":    {Help: "Container password, stored here in clear. Prefer password_env, or leave both empty to be asked on the terminal at startup."},
	"EncryptionKeyFileConfig.PasswordEnv": {Label: "Password env var", Help: "Name of an environment variable that holds the container password."},
	"EncryptionKeyFileConfig.Keyset":      {Help: "Load only this KFD keyset ID; 0 loads every keyset, and where two keysets share a key ID the active one wins."},

	"AlertsConfig.Channels": {Label: "Channels", Help: "Notification destinations alert rules deliver to (Discord, Slack, ntfy, Pushover, Telegram, Gotify, generic webhook, local command, MQTT)."},
	"AlertsConfig.Rules":    {Label: "Rules", Help: "Alert rules: which events, under what conditions, to which channels."},

	"AlertChannelConfig.Name":         {Help: "Identifier rules reference in their channels list."},
	"AlertChannelConfig.Type":         {Help: "Transport: discord | slack | ntfy | pushover | telegram | gotify | webhook | exec | mqtt.", Options: opts("discord", "Discord webhook", "slack", "Slack webhook", "ntfy", "ntfy", "pushover", "Pushover", "telegram", "Telegram bot", "gotify", "Gotify", "webhook", "Generic JSON webhook", "exec", "Run a command", "mqtt", "MQTT broker")},
	"AlertChannelConfig.URL":          {Label: "URL", Help: "Discord/Slack webhook URL, ntfy topic URL, Gotify server URL, generic webhook endpoint, or MQTT broker (tcp://host:1883, ssl://host:8883)."},
	"AlertChannelConfig.Token":        {Help: "Pushover application token, Telegram bot token, Gotify application token, ntfy access token, or the bearer token a generic webhook sends."},
	"AlertChannelConfig.User":         {Help: "Pushover user key, Telegram chat id, or the MQTT / ntfy user name."},
	"AlertChannelConfig.Password":     {Help: "MQTT / ntfy password."},
	"AlertChannelConfig.Priority":     {Help: "ntfy 1-5, Pushover -2..2, Gotify 0-10. 0 = service default."},
	"AlertChannelConfig.Topic":        {Help: "MQTT topic prefix (default gophertrunk): alerts go to <prefix>/alerts/<rule>, mirrored events to <prefix>/events/<kind>."},
	"AlertChannelConfig.MirrorEvents": {Label: "Mirror events", Help: "MQTT only: also publish every bus event as JSON to <prefix>/events/<kind> (the trunk-recorder MQTT plugin shape)."},
	"AlertChannelConfig.Command":      {Help: "exec only: program to run per alert; receives the alert JSON on stdin and GT_ALERT_* environment variables. Split on whitespace, no shell."},
	"AlertChannelConfig.Timeout":      {Help: "Per-delivery timeout, e.g. 10s (default)."},

	"AlertRuleConfig.Name":          {Help: "Rule label (logs, API, delivered message)."},
	"AlertRuleConfig.Disabled":      {Help: "Keep the rule but never fire it."},
	"AlertRuleConfig.On":            {Label: "On events", Help: "Event kinds watched: call.start (default), call.end, call.complete, grant, tone.alert, cc.locked, cc.lost, affiliation, registration, patch, call.encryption, talker.alias, location, traffic.start, traffic.end (TETRA traffic with no decoded grant)."},
	"AlertRuleConfig.Systems":       {Help: "Restrict to these system names (empty = any)."},
	"AlertRuleConfig.Talkgroups":    {Help: "Restrict to these talkgroup IDs (empty = any); a patched supergroup matches when any member is listed."},
	"AlertRuleConfig.Radios":        {Help: "Restrict to these source radio IDs (empty = any)."},
	"AlertRuleConfig.Emergency":     {Help: "Fire only for emergency-flagged calls / grants."},
	"AlertRuleConfig.Encrypted":     {Help: "Empty = any; only = encrypted calls only; exclude = clear calls only.", Options: opts("", "any", "only", "encrypted only", "exclude", "clear only")},
	"AlertRuleConfig.ToneProfiles":  {Label: "Tone profiles", Help: "tone.alert only: restrict to these tone-out profile names."},
	"AlertRuleConfig.MinDurationMs": {Label: "Min duration (ms)", Help: "call.end / call.complete / traffic.end: ignore calls shorter than this."},
	"AlertRuleConfig.Cooldown":      {Help: "Suppress repeat firings for the same system + talkgroup (or tone profile) within this window, e.g. 30s, 5m."},
	"AlertRuleConfig.Keywords":      {Help: "Fire only when the event's text (a transcript, talker alias or deny reason) contains one of these words, case-insensitive. Pair with on: [call.transcript]."},
	"AlertRuleConfig.Channels":      {Help: "Channel names to deliver to (required)."},

	"TranscriptionConfig.Enabled":       {Help: "Send each finished recording to the speech-to-text server and keep the text with the call."},
	"TranscriptionConfig.URL":           {Label: "URL", Help: "OpenAI-compatible endpoint: https://api.openai.com/v1/audio/transcriptions, a whisper.cpp server's http://host:8080/inference, faster-whisper / Speaches / LocalAI."},
	"TranscriptionConfig.APIKey":        {Label: "API key", Help: "Sent as Authorization: Bearer. Leave empty for a local server."},
	"TranscriptionConfig.Model":         {Help: "The model form field (OpenAI: whisper-1; local servers ignore it). Default whisper-1."},
	"TranscriptionConfig.Language":      {Help: "ISO-639-1 language hint (en, de, …); empty = auto-detect."},
	"TranscriptionConfig.Prompt":        {Help: "Vocabulary hint the model biases toward: unit names, street names, ten-codes."},
	"TranscriptionConfig.Systems":       {Help: "Only transcribe these systems (empty = all)."},
	"TranscriptionConfig.Talkgroups":    {Help: "Only transcribe these talkgroup IDs (empty = all)."},
	"TranscriptionConfig.MinDurationMs": {Label: "Min duration (ms)", Help: "Skip recordings shorter than this (default 1000)."},
	"TranscriptionConfig.Workers":       {Help: "Concurrent requests (default 1)."},
	"TranscriptionConfig.Timeout":       {Help: "Per-request timeout, e.g. 60s (default)."},
	"TranscriptionConfig.UploadFormat":  {Label: "Upload format", Help: "wav16k (default) converts to 16 kHz mono WAV, the input every Whisper server accepts; original uploads the recording as recorded.", Options: opts("wav16k", "16 kHz WAV (default)", "original", "original file")},
	"TranscriptionConfig.SkipEncrypted": {Label: "Skip encrypted", Help: "Don't transcribe encrypted calls (default on — ciphertext transcribes to nonsense)."},
	"AlertRuleConfig.Message":           {Help: "Optional Go text/template; fields: {{.System}} {{.Talkgroup}} {{.TalkgroupAlpha}} {{.Source}} {{.SourceAlpha}} {{.FrequencyMHz}} {{.Emergency}} {{.Encrypted}} {{.Algorithm}} {{.DurationSeconds}} {{.ToneProfile}}. Empty = built-in message."},
	"AlertRuleConfig.AttachAudio":       {Label: "Attach audio", Help: "call.complete rules: attach the finished recording on Discord / Telegram / webhook channels."},

	"SystemConfig.Sites":   {Label: "Sites", Help: "Optional human-readable names for the P25 sites of this system, keyed by RFSS/Site. Presentation metadata only — surfaced via GET /api/v1/sites. P25 only."},
	"SiteConfig.RFSS":      {Label: "RFSS ID", Help: "RF Sub-System ID of the site (from the control channel's RFSS Status Broadcast)."},
	"SiteConfig.Site":      {Label: "Site ID", Help: "Site ID within the RFSS (from the control channel's RFSS Status Broadcast)."},
	"SiteConfig.Name":      {Label: "Name", Help: "Human-readable site name shown in GET /api/v1/sites, e.g. \"Mt Anakie\"."},
	"SiteConfig.Latitude":  {Label: "Latitude", Help: "Site latitude in decimal degrees (WGS84), e.g. -37.85. Filled in automatically by RadioReference import; set by hand to plot a site RR doesn't geolocate. Leave 0 for no map position."},
	"SiteConfig.Longitude": {Label: "Longitude", Help: "Site longitude in decimal degrees (WGS84), e.g. 144.20. Filled in automatically by RadioReference import; set by hand to plot a site RR doesn't geolocate. Leave 0 for no map position."},

	// ---- API & Web ---------------------------------------------------------
	"APIConfig.HTTPAddr":            {Label: "HTTP address", Help: "TCP listen address for REST/SSE/WebSocket, e.g. 127.0.0.1:8080. Empty disables it."},
	"APIConfig.GRPCAddr":            {Label: "gRPC address", Help: "TCP listen address for the gRPC server. Empty disables it."},
	"APIConfig.AllowMutations":      {Help: "Legacy wide-open gate. true logs a deprecation warning and maps to auth.mode: disabled. Prefer auth.mode."},
	"APIConfig.Auth":                {Help: "Bearer-token policy gating the write endpoints."},
	"APIConfig.Rigctld":             {Label: "rigctld address", Help: "Expose the control SDR's tuning over the Hamlib rigctld protocol, e.g. 127.0.0.1:4532. No auth — bind loopback."},
	"APIConfig.CORS":                {Label: "CORS", Help: "Cross-origin browser access. Off by default; enable to serve the web UI from a different origin."},
	"APIConfig.TLSCert":             {Label: "TLS cert", Help: "PEM certificate path. With TLSKey, switches HTTP+gRPC to TLS (restart to rotate)."},
	"APIConfig.TLSKey":              {Label: "TLS key", Help: "PEM private-key path. Set together with TLSCert to enable TLS."},
	"APICORSConfig.AllowedOrigins":  {Help: "Exact origins echoed in Access-Control-Allow-Origin. Use 'null' for file://, '*' for any (don't combine with credentials)."},
	"APIAuthConfig.Mode":            {Help: "Auth policy: auto (token off loopback, on otherwise), required, or disabled.", Options: opts("", "(auto)", "auto", "auto", "required", "required", "disabled", "disabled")},
	"APIAuthConfig.Token":           {Help: "Inline bearer token. Prefer TokenFile so the secret stays out of config.yaml."},
	"APIAuthConfig.TokenFile":       {Help: "Path to a file holding the bearer token (re-read per request, so rotation needs no restart)."},
	"APIAuthConfig.TrustedNetworks": {Help: "CIDRs whose source addresses bypass the token under auto mode. Loopback is always trusted."},

	"WebConfig.Tabs":   {Help: "Show/hide navigation tabs in the operator console. Hidden tabs stay reachable by URL."},
	"WebConfig.IDBase": {Help: "Render identity numbers (WACN, System ID, NAC, RFSS, Site) in the web UI as hex (default) or dec. The JSON API always carries decimal plus *_hex values."},

	"DisplayConfig.Timezone": {Label: "Timezone", Help: "Timezone for displayed/logged timestamps: \"Local\" (default, the host's zone), \"UTC\", or an IANA name like \"America/New_York\". Affects the decoded-message log, power log and TUI only; the API/webhooks stay UTC."},

	// ---- Storage -----------------------------------------------------------
	"StorageConfig.Path":        {Help: "SQLite call-log database file. Empty disables call history (the daemon still runs)."},
	"StorageConfig.CCCacheFile": {Label: "CC cache file", Help: "JSON cache the control-channel hunter uses to skip dead frequencies. Empty disables it."},

	// ---- Recordings --------------------------------------------------------
	"RecordingsConfig.Dir":                  {Label: "Directory", Help: "Output directory for per-call voice recordings."},
	"RecordingsConfig.Format":               {Label: "Format", Help: "Recording container: wav (16-bit mono PCM) or flac (lossless, ~half the size for speech; browsers play it natively, and normalization/MP3 uploads read it the same).", Options: opts("", "wav (default)", "flac", "flac")},
	"RecordingsConfig.SampleRate":           {Label: "Sample rate", Help: "Rate of analog (FM/AM) recordings, 4000–48000 Hz; 0 = 8000. Digital voice (P25, DMR, NXDN, …) is always recorded at the vocoder's 8 kHz whatever this says."},
	"RecordingsConfig.WriteRaw":             {Help: "Also write a .raw sidecar of each digital call's vocoder frames (IMBE / AMBE+2 / TETRA TCH/S) next to its audio file. Applies to every protocol with a built-in vocoder; EDACS ProVoice, which has none, always gets one."},
	"RecordingsConfig.MBEFiles":             {Label: "dsd-fme MBE files", Help: "Also write a dsd-fme-playable MBE sidecar per call — .imb for P25 Phase 1 IMBE, .amb for DMR/NXDN/P25 Phase 2 AMBE+2 — so recordings decode offline with `dsd-fme -r <file>`. Protocols dsd-fme can't play (TETRA, ProVoice, analog) produce no file."},
	"RecordingsConfig.SkipEncrypted":        {Label: "Skip encrypted", Help: "Don't record calls flagged encrypted that no configured key decrypts (calls a key covers record as usual). Aborts and deletes the file if encryption is only detected mid-call."},
	"RecordingsConfig.MinDurationMs":        {Label: "Minimum length (ms)", Help: "Discard a recording whose decoded audio is shorter than this (files deleted, no history row or upload). Measured on the audio, not the call span. 0 keeps every recording."},
	"RecordingsConfig.MuteEncrypted":        {Label: "Mute encrypted", Help: "Record and stream silence for an encrypted call no configured key decrypts, instead of vocoder noise. Sidecars keep the ciphertext; the call is still logged and uploaded."},
	"RecordingsConfig.CryptoCapturePath":    {Label: "Crypto capture path", Help: "Research/offline: append each encrypted P25 Phase 1 superframe's Message Indicator + encrypted voice frames as JSONL for `gophertrunk cryptolab assess`, the security-test harness that attempts decryption by every applicable method and grades the cipher's resistance. Empty disables."},
	"RecordingsConfig.Equalizer":            {Help: "Per-call CMA blind equalizer in the FM voice chain — useful on simulcast systems."},
	"RecordingsConfig.WarmDMRAudio":         {Label: "Warm DMR audio", Help: "Use the opt-in warmer DMR vocoder: a gentle high-shelf trims ~2 dB above 1.5 kHz to soften the bright/thin timbre of software AMBE+2 decode. Tone preference only, not a quality fix; DMR only."},
	"RecordingsConfig.VoiceProfile":         {Label: "Voice profile", Help: "Reference-decoder audio balance preset. Empty / mbelib = the default mbelib / dsd-neo / DSD-FME calibration (unvoiced gain 5.49, radio tilt 450 Hz). op25 (alias trunk-recorder) = the OP25 / trunk-recorder balance: unvoiced gain 1 (equal-power) and, with enhance on, the radio tilt off and the rumble high-pass at 100 Hz — measured on the 10 Sep P25 A/B (log-spectral distance to OP25 3.6 → 2.7 dB). Only fills knobs left at their default; an explicit unvoiced_gain / tilt_hz / hpf_hz wins."},
	"RecordingsConfig.UnvoicedGain":         {Label: "Unvoiced band gain", Help: "Vocoder unvoiced (fricative / noise-band) level relative to a voiced harmonic of the same amplitude. 0 = default 5.49, the level mbelib / DSD synthesise (GopherTrunk's old scaling sat 6–15 dB below it, which read as muffled speech with no consonants); 1 = equal-power spec reading; negative = legacy scaling."},
	"RecordingsConfig.SpecAmplitudeEnhance": {Label: "Spec-faithful amplitude enhancement", Help: "Restore the π/ω₀ factor and the sqrt(M_l) amplitude weight in the §6.2 spectral-amplitude enhancement (per TIA-102.BABA / mbelib) that the legacy form dropped, lifting high-band harmonics off the attenuate clamp — clearer DMR and P25 voice, most audible on higher-pitched speakers. Unset defaults ON; set false to A/B against the legacy formula. Codec-correctness fix, not a tone preference."},
	"RecordingsConfig.WriteCallJSON":        {Label: "Write call JSON", Help: "Write a trunk-recorder-compatible <name>.json metadata sidecar next to each recording (talkgroup, source, timing, per-talker srcList / freqList). On by default; set false to disable."},
	"RecordingsConfig.VoiceTapBufferChunks": {Label: "Voice tap buffer chunks", Help: "Per-consumer buffer depth on the same-carrier voice tap (post-DDC IQ chunks queued before a lagging voice consumer drops, issue #402). 0 uses the default (128); range 1–1024. Deeper absorbs more scheduling jitter at a small memory cost."},
	"RecordingsConfig.FMDeEmphasis":         {Label: "FM de-emphasis", Help: "Post-demod de-emphasis for analog-FM voice (conventional scanner + analog SmartNet/Type II). FM transmitters pre-emphasize treble for SNR, so without it recordings are harsh and hissy (issue #1184). us/75µs = North America (default), eu/50µs = Europe, off = flat (only for capturing sub-audible signalling). Digital-voice protocols are unaffected.", Options: opts("", "us — 75µs (default, North America)", "eu", "eu — 50µs (Europe)", "off", "off — flat")},
	"RecordingsConfig.FMAudioLowpassHz":     {Label: "FM audio low-pass (Hz)", Help: "Post-demod audio low-pass corner for analog-FM voice — band-limits the voice and anti-aliases the decimation to the PCM rate; without it, high-frequency FM noise folds into the voice band (issue #1184). 0 = default 3400 Hz; negative disables (flat, aliased — diagnostic only)."},
	"RecordingsConfig.FMAudioHighpassHz":    {Label: "FM audio high-pass (Hz)", Help: "Post-demod audio high-pass corner for analog-FM voice — removes the DC bias a carrier-tuning offset leaves and the sub-audible CTCSS/DCS squelch tones (67–250 Hz) that ride under the voice as a low hum, the stage rtl_tcp/SDR#/openwebrx apply. Companion to de-emphasis, which otherwise boosts that hum (issue #1184). 0 = default 300 Hz; negative disables."},
	"RecordingsConfig.FMChannelBandwidthHz": {Label: "FM channel bandwidth (Hz)", Help: "Analog-FM IF channel filter TOTAL width — the 'bandwidth' SDR#/SDR++ expose for NFM (issue #1184); the front-end complex low-pass is sized to ±half of it. 12500 = a 12.5 kHz NFM channel (±6.25 kHz, rejects adjacent-channel energy/noise on a tightly-deviated radio), 25000 = a 25 kHz wideband channel. Too narrow clips a normally-deviated signal. 0 = the legacy 25 kHz front end; range 2500–50000. Digital-voice protocols size their own channel-select filter and are unaffected."},
	"RecordingsConfig.FMTrunkSquelch":       {Label: "Trunked analog squelch", Help: "Carrier squelch on trunked analog voice calls (Motorola Type II / SmartNet, LTR, MPT 1327, analog EDACS). Nothing on the control channel says when the transmitter unkeys, so the voice chain watches its own channel: a carrier quiets the FM discriminator and receiver noise never does, at any gain. Only audio a carrier covers is recorded and streamed, and the call ends voice_hangtime_ms after the carrier drops, instead of every recording closing with seconds of the open channel at full volume (issue #1408). It needs no setting. Unset = on; set false to record everything on the frequency for as long as the call lasts, as before. Scan-list channels have their own noise squelch."},
	"RecordingsConfig.FilenameTemplate":     {Label: "Filename template", Help: "Recording basename (no extension) using {token}s: date, time, datetime, year, month, day, tg, alpha, freq, src, ts, proto, system, callid. Empty uses the default {date}_{time}_{tg} (e.g. 20260810_230041_1005479) — no timezone, source, or timeslot (they stay in the .json). Same-second, same-talkgroup collisions get a -2 suffix automatically."},
	"RecordingsConfig.PathTemplate":         {Label: "Path template", Help: "Per-call directory tree under the recordings dir, same tokens plus / — e.g. {system}/{year}/{month}/{day} for a date tree. Empty keeps <system>/<talkgroup>/ (and <system>/individual/<id>/ for private calls)."},
	"EqualizerConfig.Enabled":               {Help: "Turn the blind equalizer on."},
	"EqualizerConfig.Taps":                  {Help: "Equalizer FIR length. Default 8 when enabled."},
	"EqualizerConfig.StepSize":              {Help: "CMA adaptation step size. Default 1e-4 when enabled."},
	"RecordingsConfig.Normalize":            {Help: "Per-call EBU R128 loudness normalization — rewrites each finished WAV to a consistent perceptual level (pure Go, no ffmpeg)."},
	"NormalizeConfig.Enabled":               {Help: "Turn loudness normalization on."},
	"NormalizeConfig.ApplyTo":               {Label: "Apply to", Help: "Which audio to normalize: recording (rewrite WAV), distributed (outbound MP3 only), or both. Default recording.", Options: opts("", "(default: recording)", "recording", "recording", "distributed", "distributed", "both", "both")},
	"NormalizeConfig.TargetLUFS":            {Label: "Target LUFS", Help: "Integrated-loudness target. Default -16 when enabled."},
	"NormalizeConfig.TruePeakDBTP":          {Label: "True peak (dBTP)", Help: "True-peak ceiling in dBTP. Default -1.5 when enabled."},
	"NormalizeConfig.MaxBoostDB":            {Label: "Max gain (dB)", Help: "Cap on applied gain in either direction so quiet calls don't amplify hiss. Default 12 when enabled."},

	"RecordingsConfig.Dedup":    {Help: "Cross-site duplicate suppression — when monitoring networked/simulcast sites that share talkgroups, save a call once instead of once per site."},
	"DedupConfig.Enabled":       {Help: "Skip recording a call already being recorded from another monitored system (same talkgroup + source)."},
	"DedupConfig.WindowSeconds": {Label: "Window (seconds)", Help: "How long a recorded call suppresses another system's copy of it. Default 60 when enabled."},

	// ---- Recordings ▸ Voice enhancement (sound-good chain) -----------------
	"RecordingsConfig.Enhance":   {Label: "Voice enhancement", Help: "Opt-in \"sound-good\" chain for decoded digital voice: band-limits to the telephone band, warms the bright software-AMBE+2 timbre, runs the AGC to a louder target, and (optionally) compresses. Shapes BOTH recordings and live monitoring. Trades a little faithfulness for a cleaner/louder sound like OP25 / Trunk Recorder / DSDPlus. Off by default."},
	"EnhanceConfig.Enabled":      {Help: "Turn the voice enhancement chain on. When off, decoded audio is byte-identical to the faithful path."},
	"EnhanceConfig.HPFHz":        {Label: "High-pass (Hz)", Help: "Rumble high-pass corner. Default 250 Hz when enabled; set negative to disable just this stage.", Hz: true},
	"EnhanceConfig.TiltHz":       {Label: "Radio tilt (Hz)", Help: "Corner of the first-order high-pass that matches the low-frequency shaping measured on dsd-neo / handset audio (GopherTrunk's decode is otherwise +4 dB at 500 Hz and +16 dB at 125 Hz). Default 450 Hz when enabled; set negative to disable just this stage.", Hz: true},
	"EnhanceConfig.LPFHz":        {Label: "Low-pass (Hz)", Help: "Band-limit low-pass corner (telephone band). Default 3400 Hz when enabled, matching OP25; set negative to disable just this stage.", Hz: true},
	"EnhanceConfig.ShelfHz":      {Label: "Warmth corner (Hz)", Help: "Frequency above which the warmth high-shelf cuts. Default 1500 Hz when enabled.", Hz: true},
	"EnhanceConfig.ShelfDB":      {Label: "Warmth cut (dB)", Help: "Decibels of high-shelf cut above the warmth corner, softening the bright/thin timbre. Default 2 dB when enabled; 0 disables the shelf."},
	"EnhanceConfig.AGCTarget":    {Label: "Loudness target", Help: "AGC output peak target in int16 units (max 32767). Default 22000 (~-3.5 dBFS), louder than the faithful 18000. This is the single biggest \"sounds better\" lever."},
	"EnhanceConfig.Compress":     {Label: "Compressor", Help: "Optional gentle soft-knee compression for intelligibility. Off by default — the louder AGC target already carries most of the perceived loudness."},
	"CompressConfig.Enabled":     {Help: "Turn the output compressor on."},
	"CompressConfig.ThresholdDB": {Label: "Threshold (dBFS)", Help: "Level above which gain reduction begins. Default -18 when enabled."},
	"CompressConfig.Ratio":       {Help: "Compression ratio above the threshold (e.g. 2 = 2:1). Default 2 when enabled; values ≤ 1 disable compression."},
	"CompressConfig.AttackMs":    {Label: "Attack (ms)", Help: "Envelope attack time. Default 5 ms when enabled."},
	"CompressConfig.ReleaseMs":   {Label: "Release (ms)", Help: "Envelope release time. Default 80 ms when enabled."},
	"CompressConfig.MakeupDB":    {Label: "Make-up gain (dB)", Help: "Fixed post-compression gain. Default 0 (the louder AGC target carries make-up loudness)."},

	// ---- Metrics -----------------------------------------------------------
	"MetricsConfig.Enabled":     {Help: "Mount a Prometheus /metrics endpoint on the API HTTP server."},
	"MetricsConfig.DetailedFEC": {Help: "Opt into per-protocol FEC correction-depth histograms (gophertrunk_tetra_viterbi_corrections). Off by default — the buckets only make sense when profiling on-air recovery margins."},

	// ---- Retention ---------------------------------------------------------
	"RetentionConfig.CallLogDays": {Help: "Delete call-log rows older than this many days. 0 disables the call-log sweep."},
	"RetentionConfig.LogDays":     {Help: "Delete decoder-log rows (pager, aprs, vessel, dsc, aircraft, mdc1200, fleetsync, acars, m17) older than this. 0 disables."},
	"RetentionConfig.FilesDays":   {Help: "Delete recorded WAV files older than this many days. 0 disables the file sweep."},
	"RetentionConfig.Interval":    {Help: "How often the sweeper runs (Go duration string, e.g. 1h). Default 1h."},

	// ---- Tone-out ----------------------------------------------------------
	"ToneOutConfig.Profiles":               {Help: "Paging-tone alarms to monitor. Two tones (A then B) for sequential paging, one for single-tone supervision."},
	"ToneProfileConfig.Name":               {Help: "Profile name (used in alerts and logs)."},
	"ToneProfileConfig.AlphaTag":           {Help: "Short display tag shown when this profile fires."},
	"ToneProfileConfig.Tones":              {Help: "Tone sequence: A-tone then B-tone for two-tone paging, or a single tone."},
	"ToneProfileConfig.ToleranceHz":        {Label: "Tolerance (Hz)", Help: "Frequency match window around each tone, in Hz."},
	"ToneProfileConfig.MagnitudeThreshold": {Help: "Minimum tone magnitude to count as present (squelches noise)."},
	"ToneProfileConfig.MaxGap":             {Help: "Largest gap allowed between A and B tones (Go duration, e.g. 250ms)."},
	"ToneProfileConfig.Cooldown":           {Help: "Minimum time between repeat alerts for this profile (Go duration)."},
	"ToneProfileConfig.System":             {Help: "Optional system name this profile is associated with."},
	"ToneProfileConfig.GroupID":            {Label: "Group ID", Help: "Optional talkgroup ID to tag the detection with."},
	"ToneProfileToneConfig.FrequencyHz":    {Label: "Frequency (Hz)", Help: "Tone frequency in Hz (e.g. 1122.5)."},
	"ToneProfileToneConfig.MinDuration":    {Help: "Minimum on-time to accept the tone (Go duration, e.g. 250ms)."},
	"ToneProfileToneConfig.MaxDuration":    {Help: "Maximum on-time before the tone is rejected. 0 disables the upper bound."},

	// ---- Scanner -----------------------------------------------------------
	"ScannerConfig.ScanMode":                {Help: "Trunking scan mode: all (follow every grant) or list (only TGs flagged Scan). Empty = all.", Options: opts("", "(default: all)", "all", "all", "list", "list")},
	"ScannerConfig.CCHunt":                  {Label: "CC hunt", Help: "Multi-system control-channel hunter dwell + backoff tuning."},
	"ScannerConfig.Conventional":            {Help: "Fixed-frequency analog FM scan list."},
	"ScannerConfig.ManualTuneEnabled":       {Help: "Force-build the conventional scanner so the TUI 'f' key / manual_tune works even with no static channels (steals one voice SDR)."},
	"ScannerConfig.ManualTuneDisabled":      {Help: "Veto the auto-detect rule — build the conventional scanner only when channels are listed or ManualTuneEnabled is set."},
	"ScannerConfig.PriorityInterleave":      {Label: "Priority interleave", Help: "Priority scan for the conventional list: after this many ordinary channels the rotation visits the next channel with a priority set, so priority channels are sampled several times per lap. 0 = plain round robin."},
	"ScannerConfig.LOOffsetHz":              {Label: "LO offset (Hz)", Help: "Conventional scanner LO offset tuning: the SDR is tuned this far below each channel and mixed back, keeping the DC spur, I/Q image and ADC-clipping products out of the analog FM audio. 0 = automatic (clip-safe for the sample rate), >0 = pin (Hz), <0 = off (on-channel tuning)."},
	"CCHuntConfig.Enabled":                  {Help: "Run the control-channel hunter. Defaults on when any trunked system is configured."},
	"CCHuntConfig.DwellMs":                  {Help: "Per-frequency wait before declaring no lock. Default 3000 ms."},
	"CCHuntConfig.BackoffMs":                {Help: "Initial sleep after exhausting a system's CC list. Default 5000 ms; doubles per failure."},
	"CCHuntConfig.MaxBackoffMs":             {Help: "Cap on the exponential backoff. Default 60000 ms."},
	"ConvChannelConfig.Label":               {Help: "Display name for this conventional channel."},
	"ConvChannelConfig.FrequencyHz":         {Label: "Frequency", Hz: true, Help: "Channel center frequency."},
	"ConvChannelConfig.Mode":                {Help: "Demodulation: fm (wide), nfm (narrow), am (the VHF air band — envelope detection with a carrier-to-noise squelch), p25 (P25 Phase 1 conventional digital voice, e.g. the interoperability channels — in-channel power squelch, IMBE decode), or dmr / nxdn / nxdn48 / dstar / ysf / dpmr (a conventional DMR repeater or direct-mode channel, NXDN, D-STAR, System Fusion — V/D mode 2 (DN) voice only — or dPMR on a 6.25 kHz channel, e.g. dPMR446 handhelds, decoded by that protocol's voice chain; nxdn is the 12.5 kHz NXDN96 mode and nxdn48 the 6.25 kHz NXDN48 mode; D-STAR, YSF and dPMR voice decode is experimental, not yet verified on air). Digital modes take no tone gate or data decoders.", Options: opts("", "(fm)", "fm", "fm", "nfm", "nfm", "am", "am", "p25", "p25", "dmr", "dmr", "nxdn", "nxdn", "nxdn48", "nxdn48", "dstar", "dstar", "ysf", "ysf", "dpmr", "dpmr")},
	"ConvChannelConfig.Gain":                {Label: "Gain", Help: "Tuner gain for this channel on the scanner SDR: \"auto\" or tenths of a dB (\"280\" = 28 dB), like sdr.devices gain. Empty uses the device's gain; if no channel sets one, the scanner never changes the gain."},
	"ConvChannelConfig.Device":              {Label: "Device (SDR serial)", Help: "Run this channel on its own SDR: the serial of a role: voice SDR. Channels naming the same device form that SDR's scan list, and each SDR scans in parallel with the others, so air-band AM, VHF FM and UHF can each have their own dongle, antenna and gain. A named SDR is taken out of the trunking voice pool. Empty = the shared scanner SDR (the last voice SDR no channel names)."},
	"ConvChannelConfig.AudioGainDB":         {Label: "Audio gain (dB)", Help: "Gain in dB applied to this channel's recovered audio (recording, live stream and uploads), so a mixed list of AM, NFM and P25 channels can be balanced. 0 leaves the audio unchanged; range ±30 dB. Output clamps at full scale, so a big boost on a loud channel clips."},
	"ConvChannelConfig.SquelchDbFS":         {Label: "Squelch (dBFS)", Help: "Squelch threshold in dBFS, measured on the channel itself (±8 kHz), not the SDR's whole span. Default -50. Ignored for mode am. An fm / nfm channel must also show a carrier (the noise squelch), so a threshold under the noise floor does not open calls on an empty channel."},
	"ConvChannelConfig.SquelchCNDb":         {Label: "AM squelch C/N (dB)", Help: "AM channels only: open when the carrier stands this many dB over the channel's own noise floor (in a ~188 Hz bin). Independent of gain. Default 12; noise alone reads ~3–7."},
	"ConvChannelConfig.HangtimeMs":          {Help: "Hold time after carrier drop before the channel is released. Default 1500 ms."},
	"ConvChannelConfig.ActivityDebounceMs":  {Label: "Activity debounce (ms)", Help: "Minimum sustained above-squelch time that resets the hangtime countdown, so a brief blip can't hold the channel open. Default 50 ms."},
	"ConvChannelConfig.SquelchOpenMs":       {Label: "Squelch open delay (ms)", Help: "How long the channel must stay above its squelch before a call opens, so a click above the threshold doesn't become a call and a noisy channel can run a lower squelch. 0 (default) opens at once; at most 1000."},
	"ConvChannelConfig.SquelchHysteresisDb": {Label: "Squelch hysteresis (dB)", Help: "Level margin below the squelch threshold before a signal counts as gone while a call is active. Default 3 dB."},
	"ConvChannelConfig.NoiseSquelch":        {Label: "Noise squelch", Help: "fm / nfm only: the channel opens, and a call stays open, only while a carrier quiets the FM discriminator, as well as clearing the squelch level. Receiver noise never does, at any gain, so a squelch set below the noise floor or a tuner on automatic gain no longer opens calls on an empty channel. It needs no setting. Unset = on; set false to leave the squelch level as the only test, for a channel listed as fm to record something that is not FM."},
	"ConvChannelConfig.Priority":            {Help: "Scan priority 1–10 (higher wins). 0 = unset."},
	"ConvChannelConfig.TalkgroupID":         {Label: "Talkgroup ID", Help: "Fixed talkgroup ID this channel surfaces under (API, call log, Rdio Scanner / OpenMHz / Broadcastify uploads). 0 = positional default (0x80000000 | list index), which shifts when the channel list is edited — pin an ID to keep talkgroup_file roster rows durable."},
	"ConvChannelConfig.Tone":                {Help: "Optional CTCSS/DCS sub-audible squelch gate."},
	"ConvChannelConfig.NAC":                 {Label: "P25 NAC filter", Help: "mode p25 only: three hex digits (e.g. 293). The channel opens and holds only while P25 frames carrying this NAC are heard, so another system's P25 traffic on the frequency is skipped, like a CTCSS gate. F7E accepts any NAC (but only P25). Empty is the same as F7E: the channel opens only on decoded P25 frames, never on a carrier alone (an analog or other digital signal above the squelch is skipped)."},
	"ConvChannelConfig.P25Phase1DemodMode":  {Label: "P25 demod", Help: "mode p25 only: c4fm (default) or cqpsk for a transmitter using linear simulcast modulation (LSM). Pick cqpsk only when a strong, clean signal will not decode in c4fm.", Options: opts("", "(c4fm)", "c4fm", "c4fm", "cqpsk", "cqpsk")},
	"ConvChannelConfig.EncryptionKeys":      {Help: "Decryption keys for this channel's calls (digital modes), the same entries as a trunking system's encryption_keys: an NXDN channel's scrambler keys (algorithm scrambler, decimal key 1..32767, key_id as the radios' VCALL names it). The voice chain descrambles in-process when a call's key ID matches. Issue #1261."},
	"ConvChannelConfig.Decoders":            {Help: "Data decoders to run on this channel while the scanner is on it: mdc1200 and/or fleetsync on an FM channel; acars (VHF air-band aircraft data link) on an AM channel. Decoded messages land in the MDC1200 / FleetSync / ACARS logs and panels with this channel's frequency — no dedicated SDR needed. Empty = none."},
	"ConvToneConfig.Mode":                   {Help: "Sub-audible gate: none, ctcss, or dcs.", Options: opts("", "none", "none", "none", "ctcss", "ctcss", "dcs", "dcs")},
	"ConvToneConfig.CTCSSHz":                {Label: "CTCSS (Hz)", Help: "Target CTCSS frequency (50–300 Hz). Required when mode is ctcss."},
	"ConvToneConfig.DCSCode":                {Label: "DCS code", Help: "3-digit octal DCS code. Required when mode is dcs."},
	"ConvToneConfig.DCSPolarity":            {Label: "DCS polarity", Help: "Which DCS sense opens the gate: normal (the radio's N setting, e.g. D023N — default), inverted (I, e.g. D023I) or both.", Options: opts("", "normal (default)", "normal", "normal", "inverted", "inverted", "both", "both")},

	// ---- Audio -------------------------------------------------------------
	"AudioConfig.Enabled":      {Help: "Enable live speaker playback of decoded voice. Off by default (headless-safe). Recordings are unaffected."},
	"AudioConfig.Device":       {Help: "Backend output device. Empty/default = system sink; 'null' forces the no-op backend."},
	"AudioConfig.SampleRate":   {Label: "Sample rate", Help: "Host speaker and live-stream rate, 4000–48000 Hz; 0 = recordings.sample_rate. Live audio is resampled into it, so it need not match."},
	"AudioConfig.BufferMs":     {Help: "Playback queue depth in ms. Default 80."},
	"AudioConfig.Volume":       {Help: "Initial software gain, 0–1. Default 0.8."},
	"AudioConfig.Muted":        {Help: "Start muted."},
	"AudioConfig.LiveLoudness": {Label: "Live loudness", Help: "Real-time AGC on the live network stream (WebUI/gRPC) so its loudness tracks the normalized recordings. Digital live audio only; the on-disk WAV keeps its own normalization. Off by default."},

	// ---- Broadcast ---------------------------------------------------------
	"BroadcastConfig.MinDurationMs":   {Help: "Drop calls shorter than this from every feed. 0 streams any length."},
	"BroadcastConfig.Workers":         {Help: "Concurrent upload goroutines. 0 uses the package default."},
	"BroadcastConfig.Broadcastify":    {Help: "Broadcastify Calls upload feeds."},
	"BroadcastConfig.RdioScanner":     {Help: "RdioScanner call-upload feeds."},
	"BroadcastConfig.OpenMHz":         {Label: "OpenMHz", Help: "OpenMHz upload feeds."},
	"BroadcastConfig.Icecast":         {Help: "Live Icecast/ShoutCast mountpoint feeds."},
	"BroadcastConfig.Webhook":         {Help: "Generic JSON-webhook call sinks: POST one JSON object per completed call."},
	"BroadcastConfig.GrantWebhook":    {Help: "Push grant-webhook sinks: POST one JSON object per control-channel grant as it is decoded (the push form of GET /api/v1/grants)."},
	"BroadcastifyFeedConfig.Enabled":  {Help: "Enable this feed. false keeps it configured but skipped."},
	"BroadcastifyFeedConfig.Name":     {Help: "Feed label for logs/metrics."},
	"BroadcastifyFeedConfig.APIKey":   {Label: "API key", Help: "Broadcastify Calls API key."},
	"BroadcastifyFeedConfig.SystemID": {Label: "System ID", Help: "Broadcastify system ID to upload under."},
	"BroadcastifyFeedConfig.Systems":  {Help: "GopherTrunk system names to stream. Empty = every system."},
	"RdioScannerFeedConfig.Enabled":   {Help: "Enable this feed. false keeps it configured but skipped."},
	"RdioScannerFeedConfig.Name":      {Help: "Feed label for logs/metrics."},
	"RdioScannerFeedConfig.URL":       {Label: "URL", Help: "RdioScanner ingest URL."},
	"RdioScannerFeedConfig.APIKey":    {Label: "API key", Help: "RdioScanner API key."},
	"RdioScannerFeedConfig.SystemID":  {Label: "System ID", Help: "RdioScanner system ID to upload under."},
	"RdioScannerFeedConfig.Systems":   {Help: "GopherTrunk system names to stream. Empty = every system."},
	"OpenMHzFeedConfig.Enabled":       {Help: "Enable this feed. false keeps it configured but skipped."},
	"OpenMHzFeedConfig.Name":          {Help: "Feed label for logs/metrics."},
	"OpenMHzFeedConfig.APIKey":        {Label: "API key", Help: "OpenMHz API key."},
	"OpenMHzFeedConfig.ShortName":     {Help: "OpenMHz system short name."},
	"OpenMHzFeedConfig.Systems":       {Help: "GopherTrunk system names to stream. Empty = every system."},
	"IcecastFeedConfig.Enabled":       {Help: "Enable this feed. false keeps it configured but skipped."},
	"IcecastFeedConfig.Name":          {Help: "Feed label for logs/metrics."},
	"IcecastFeedConfig.Host":          {Help: "Icecast/ShoutCast server hostname."},
	"IcecastFeedConfig.Port":          {Help: "Icecast/ShoutCast server port."},
	"IcecastFeedConfig.Mount":         {Help: "Mountpoint path, e.g. /stream.mp3."},
	"IcecastFeedConfig.Username":      {Help: "Source username (often 'source')."},
	"IcecastFeedConfig.Password":      {Help: "Source password for the mountpoint."},
	"IcecastFeedConfig.StreamName":    {Help: "Public stream name listeners see."},
	"IcecastFeedConfig.Systems":       {Help: "GopherTrunk system names to stream. Empty = every system."},
	"WebhookFeedConfig.Enabled":       {Help: "Enable this feed. false keeps it configured but skipped."},
	"WebhookFeedConfig.Name":          {Help: "Feed label for logs/metrics."},
	"WebhookFeedConfig.URL":           {Label: "URL", Help: "Endpoint each completed call is POSTed to as JSON."},
	"WebhookFeedConfig.AuthHeader":    {Label: "Auth header", Help: "Sent verbatim as the Authorization header (e.g. 'Bearer <token>'). Empty omits it."},
	"WebhookFeedConfig.IncludeAudio":  {Help: "Embed the base64 MP3 in the payload. Off keeps the webhook a lightweight metadata feed."},
	"WebhookFeedConfig.Systems":       {Help: "GopherTrunk system names to stream. Empty = every system."},

	"GrantWebhookFeedConfig.Enabled":    {Help: "Enable this feed. false keeps it configured but skipped."},
	"GrantWebhookFeedConfig.Name":       {Help: "Feed label for logs/metrics."},
	"GrantWebhookFeedConfig.URL":        {Label: "URL", Help: "Endpoint each decoded control-channel grant is POSTed to as JSON."},
	"GrantWebhookFeedConfig.AuthHeader": {Label: "Auth header", Help: "Sent verbatim as the Authorization header (e.g. 'Bearer <token>'). Empty omits it."},
	"GrantWebhookFeedConfig.Systems":    {Help: "GopherTrunk system names to stream. Empty = every system."},

	// ---- Baseband ----------------------------------------------------------
	"BasebandConfig.Record":       {Help: "Tap tuners and write their IQ to WAV (wideband or narrowband DDC output)."},
	"BasebandConfig.Replay":       {Help: "Mount recorded WAVs as virtual tuners for offline decode."},
	"BasebandRecordConfig.Serial": {Help: "SDR serial whose IQ stream is recorded."},
	"BasebandRecordConfig.Dir":    {Label: "Directory", Help: "Directory the IQ recordings are written into."},
	"BasebandRecordConfig.Tap":    {Help: "What to record: wideband (raw SDR IQ) or ddc (narrowband channel the decoder sees).", Options: opts("", "wideband (default)", "ddc", "ddc")},
	"BasebandRecordConfig.Format": {Help: "Recording container: wav (canonical two-channel 16-bit RIFF/WAVE, SDRtrunk-compatible) or flac (lossless, ~30–50% smaller; replays and mounts back identically).", Options: opts("", "wav (default)", "flac", "flac")},
	"BasebandReplayConfig.File":   {Help: "Path to the baseband WAV recording to replay."},
	"BasebandReplayConfig.Serial": {Help: "Virtual device serial the pool reports. Empty generates one."},
	"BasebandReplayConfig.Role":   {Help: "Pool role: control / voice / auto.", Options: roleOpts()},
	"BasebandReplayConfig.Loop":   {Help: "Restart the recording on EOF for a continuous source. Default true."},

	"BasebandConfig.AutoRecord":                  {Label: "Auto-record", Help: "Event-driven raw-IQ capture of the control SDR (concurrent calls, unserved grant, encrypted/emergency, or manual API trigger)."},
	"BasebandAutoRecordConfig.Enabled":           {Help: "Turn event-driven IQ auto-recording on. When off, every trigger is a no-op."},
	"BasebandAutoRecordConfig.Dir":               {Label: "Directory", Help: "Directory triggered captures (and their .metadata.json sidecars) are written into."},
	"BasebandAutoRecordConfig.Format":            {Help: "On-disk format for triggered captures. wav/flac wrap the 16-bit body (flac is lossless and ~30–50% smaller).", Options: opts("", "cs16 (default)", "f32", "f32", "u8", "u8", "wav", "wav", "flac", "flac")},
	"BasebandAutoRecordConfig.Seconds":           {Help: "Length in seconds of each triggered capture."},
	"BasebandAutoRecordConfig.Cooldown":          {Help: "Minimum gap between automatic triggers (Go duration, e.g. 10s). The manual API trigger bypasses it."},
	"BasebandAutoRecordConfig.OnConcurrentCalls": {Label: "On concurrent calls", Help: "Fire when this many voice calls are active at once. 0 disables this trigger."},
	"BasebandAutoRecordConfig.OnNoVoiceDevice":   {Label: "On no voice device", Help: "Fire when a grant arrives but every voice tuner is busy."},
	"BasebandAutoRecordConfig.OnEncrypted":       {Label: "On encrypted", Help: "Fire on a grant flagged encrypted."},
	"BasebandAutoRecordConfig.OnEmergency":       {Label: "On emergency", Help: "Fire on an emergency-flagged grant."},
	"BasebandAutoRecordConfig.OnCCSyncLoss":      {Label: "On CC sync loss", Help: "Fire when a locked control channel suddenly loses sync — captures the re-acquisition IQ, ideal for debugging sync-loss / slow warm-up lock. Pair with the ddc tap for small files."},
	"BasebandAutoRecordConfig.OnVoiceGrant":      {Label: "On voice grant", Help: "Fire a control-channel context capture on every voice grant (rate-limited by the cooldown) — the CC half of the per-call diagnostic container; pair with baseband.voice_iq_debug for the voice-channel half."},
	"BasebandAutoRecordConfig.Tap":               {Help: "What IQ to capture: wideband (default, full-rate SDR — large files) or ddc (narrowband channelised stream at the pipeline rate, e.g. 144 kHz for TETRA — far smaller and directly replayable).", Options: opts("", "wideband (default)", "ddc", "ddc")},
	"BasebandAutoRecordConfig.Decimate":          {Help: "Software-decimation factor for the wideband tap: record at SDR-rate / N (anti-aliased), shrinking the file by N. 0/1 = full rate. The fix for a radio (e.g. USRP B210) whose hardware sample-rate floor is far above the bandwidth a channel needs. Only valid with tap: wideband."},

	"BasebandConfig.VoiceIQDebug": {Label: "Voice IQ debug", Help: "Per-call voice-channel IQ debug captures: each voice call's exact channelised IQ stream plus a metadata sidecar, written to per-call files — the voice half of the diagnostic-container workflow (pair with auto_record's on_voice_grant)."},
	"VoiceIQDebugConfig.Enabled":  {Help: "Turn per-call voice-channel IQ captures on. Off costs nothing."},
	"VoiceIQDebugConfig.Dir":      {Help: "Directory per-call captures (and their .metadata.json sidecars) are written into."},
	"VoiceIQDebugConfig.Format":   {Help: "On-disk container: cs16 (default raw), wav (opens in Audacity/analysis tools), or flac (lossless ~30–50% smaller). All stay replayable. FLAC cannot carry a sample rate above 1048575 Hz, so a voice tap at a full SDR rate (a physical voice tuner at 2.4 MS/s) is captured as cs16 instead, with one warning.", Options: opts("", "cs16 (default)", "wav", "wav", "flac", "flac")},
	"VoiceIQDebugConfig.MaxMB":    {Label: "Max MB", Help: "Per-call capture size cap in megabytes; the sidecar notes truncation when hit. 0 = default 512 MB."},

	// ---- Paging ------------------------------------------------------------
	"PagingConfig.POCSAG":               {Label: "POCSAG", Help: "POCSAG channels, each pinning one SDR to a paging frequency."},
	"PagingConfig.FLEX":                 {Label: "FLEX", Help: "FLEX channels, each pinning one SDR to a paging frequency (1600 / 3200 / 6400 bps, detected per frame)."},
	"PagingConfig.Wideband":             {Help: "Wideband groups fanning several paging channels off one SDR via a DDC bank."},
	"PagingPOCSAGConfig.Serial":         {Help: "SDR serial to pin to this POCSAG channel."},
	"PagingPOCSAGConfig.FrequencyHz":    {Label: "Frequency", Hz: true, Help: "POCSAG channel frequency."},
	"PagingPOCSAGConfig.BaudHz":         {Label: "Baud", Help: "POCSAG bit rate. 1200 is most common; 512 legacy, 2400 high-throughput (DAPNET).", Options: baudOpts()},
	"PagingFLEXConfig.Serial":           {Help: "SDR serial to pin to this FLEX channel."},
	"PagingFLEXConfig.FrequencyHz":      {Label: "Frequency", Hz: true, Help: "FLEX channel frequency."},
	"PagingWidebandConfig.Serial":       {Help: "SDR serial for this wideband paging group."},
	"PagingWidebandConfig.CenterFreqHz": {Label: "Center frequency", Hz: true, Help: "Dongle centre frequency. 0 picks one near the midpoint of the channels that keeps every channel at least 30 kHz from it (the tuner's DC spike sits at the centre)."},
	"PagingWidebandConfig.Channels":     {Help: "Paging channels carved from this dongle's IQ band (any mix of POCSAG/FLEX)."},
	"PagingWidebandChannel.Protocol":    {Help: "Decoder for this channel.", Options: opts("pocsag", "POCSAG", "flex", "FLEX")},
	"PagingWidebandChannel.FrequencyHz": {Label: "Frequency", Hz: true, Help: "Channel frequency (must fall inside the group's IQ window)."},
	"PagingWidebandChannel.BaudHz":      {Label: "Baud", Help: "POCSAG bit rate (FLEX detects 1600 / 3200 / 6400 bps per frame and ignores it).", Options: baudOpts()},

	// ---- APRS --------------------------------------------------------------
	"APRSConfig.Channels":           {Help: "APRS/AX.25 AFSK channels. 144.39 MHz is the North-America primary."},
	"APRSChannelConfig.Serial":      {Help: "SDR serial to pin to this APRS channel."},
	"APRSChannelConfig.FrequencyHz": {Label: "Frequency", Hz: true, Help: "APRS channel frequency (144.39 MHz NA primary)."},
	"APRSChannelConfig.DropBadFCS":  {Label: "Drop bad FCS", Help: "Discard frames that fail the CRC instead of showing them flagged."},
	"APRSChannelConfig.DropNonUI":   {Label: "Drop non-UI", Help: "Discard non-UI (connected-mode) AX.25 frames."},

	// ---- AIS ---------------------------------------------------------------
	"AISConfig.Channels":               {Help: "Marine AIS GMSK channels. Pin 161.975 (87B) and 162.025 (88B) to catch class-A alternation."},
	"AISChannelConfig.Serial":          {Help: "SDR serial to pin to this AIS channel."},
	"AISChannelConfig.FrequencyHz":     {Label: "Frequency", Hz: true, Help: "AIS channel frequency (161.975 / 162.025 MHz)."},
	"AISChannelConfig.DropBadFCS":      {Label: "Drop bad FCS", Help: "Discard frames that fail the CRC instead of showing them flagged."},
	"AISChannelConfig.DropNonPosition": {Help: "Keep only position reports, dropping other AIS message types."},

	// ---- DSC ---------------------------------------------------------------
	"DSCConfig.Channels":           {Help: "Marine DSC FFSK channels. VHF ch 70 = 156.525 MHz carries distress/safety alerts."},
	"DSCChannelConfig.Serial":      {Help: "SDR serial to pin to this DSC channel."},
	"DSCChannelConfig.FrequencyHz": {Label: "Frequency", Hz: true, Help: "DSC channel frequency (156.525 MHz = VHF ch 70)."},
	"DSCChannelConfig.DropBadFCS":  {Label: "Drop bad FCS", Help: "Discard BCH-marginal sequences instead of showing them flagged."},

	// ---- MDC1200 -----------------------------------------------------------
	"MDC1200Config.Channels":           {Help: "Motorola MDC1200 FFSK channels. Target the conventional analog voice channels you monitor."},
	"MDC1200ChannelConfig.Serial":      {Help: "SDR serial to pin to this MDC1200 channel."},
	"MDC1200ChannelConfig.FrequencyHz": {Label: "Frequency", Hz: true, Help: "Analog voice channel frequency to watch for MDC1200 bursts."},
	"MDC1200ChannelConfig.DropBadCRC":  {Label: "Drop bad CRC", Help: "Discard CRC-failed bursts instead of showing them flagged."},

	// ---- FleetSync ---------------------------------------------------------
	"FleetSyncConfig.Channels":           {Help: "Kenwood FleetSync FFSK channels. Target the conventional analog voice channels your Kenwood fleet uses; the ANI burst rides at the head of each transmission."},
	"FleetSyncChannelConfig.Serial":      {Help: "SDR serial to pin to this FleetSync channel."},
	"FleetSyncChannelConfig.FrequencyHz": {Label: "Frequency", Hz: true, Help: "Analog voice channel frequency to watch for FleetSync ANI bursts."},
	"FleetSyncChannelConfig.BaudHz":      {Label: "Baud", Help: "Signalling rate. 0 = 1200 baud (FleetSync); 2400 is also accepted."},
	"FleetSyncChannelConfig.DropBadCRC":  {Label: "Drop bad CRC", Help: "Discard block-check-failed bursts instead of showing them flagged."},

	// ---- ADS-B -------------------------------------------------------------
	"ADSBConfig.BeastUpstreams":     {Help: "BEAST Mode-S upstreams (dump1090 / readsb), typically host:30005."},
	"ADSBConfig.Channels":           {Help: "SDRs pinned to 1090 MHz for the native PPM Mode-S receiver."},
	"ADSBBeastConfig.Addr":          {Label: "Address", Help: "BEAST upstream host:port (e.g. 127.0.0.1:30005)."},
	"ADSBBeastConfig.Name":          {Help: "Label for logs/metrics."},
	"ADSBChannelConfig.Serial":      {Help: "SDR serial to pin to 1090 MHz."},
	"ADSBChannelConfig.FrequencyHz": {Label: "Frequency", Hz: true, Help: "Receiver frequency. 0 defaults to 1090 MHz. SDR must sample ≥ 2 Msps."},

	// ---- M17 ---------------------------------------------------------------
	"M17Config.Channels":           {Help: "M17 channels. Simplex calling is commonly 144.975 (2 m) / 433.475 MHz (70 cm)."},
	"M17ChannelConfig.Serial":      {Help: "SDR serial to pin to this M17 channel."},
	"M17ChannelConfig.FrequencyHz": {Label: "Frequency", Hz: true, Help: "M17 channel frequency."},

	// ---- LoRa --------------------------------------------------------------
	"LoRaConfig.Channels":                      {Help: "LoRa SDR captures. Each pins one SDR and fans its IQ band into one or more LoRa sub-channels."},
	"LoRaChannelConfig.Serial":                 {Help: "SDR serial to pin to this LoRa capture."},
	"LoRaChannelConfig.CenterHz":               {Label: "Center", Hz: true, Help: "Dongle centre frequency for the wide-band capture (e.g. 915 MHz US / 868 MHz EU ISM)."},
	"LoRaChannelConfig.Bandwidth":              {Label: "Bandwidth", Hz: true, Help: "LoRa channel bandwidth for every sub-channel, in Hz: 125000, 250000 or 500000 (sub-GHz), or the SX1280's 2.4 GHz 203125, 406250, 812500 or 1625000. A 2.4 GHz value written rounded (812000) is decoded at the exact one with a warning."},
	"LoRaChannelConfig.Oversample":             {Help: "Samples per chip the demodulator runs at. 0 defaults to 2."},
	"LoRaChannelConfig.SubChannels":            {Help: "LoRa carriers within the dongle's IQ band, each decoded in parallel."},
	"LoRaChannelConfig.LoRaWANKeys":            {Help: "Optional LoRaWAN device session keys; enable MIC verification and payload decryption."},
	"LoRaSubChannelConfig.OffsetHz":            {Label: "Offset", Hz: true, Help: "Carrier offset from the capture centre frequency."},
	"LoRaSubChannelConfig.SpreadingFactor":     {Help: "Spreading factor 7..12. 0 auto-detects across SF7..12."},
	"LoRaSubChannelConfig.SyncWord":            {Help: "LoRa sync word: 0x12 (18) private networks, 0x34 (52) LoRaWAN."},
	"LoRaSubChannelConfig.Label":               {Help: "Display label for this sub-channel."},
	"LoRaSubChannelConfig.LowDataRateOptimize": {Help: "Low Data Rate Optimize: auto (default; on for SF11/12 at 125 kHz, SF12 at 250 kHz, and SF11/12 at any 2.4 GHz bandwidth, as the SX1280 does), on, or off."},
	"LoRaWANKeyConfig.DevAddr":                 {Help: "LoRaWAN device address (8 hex digits) the keys belong to."},
	"LoRaWANKeyConfig.NwkSKey":                 {Help: "Network session key (32 hex digits) — verifies the message integrity code."},
	"LoRaWANKeyConfig.AppSKey":                 {Help: "Application session key (32 hex digits) — decrypts the frame payload."},
}

// FieldMetaFor returns the shared metadata for structName.field. An absent
// entry yields the zero FieldMeta (humanized label, plain widget).
func FieldMetaFor(structName, field string) FieldMeta {
	return fieldMetas[structName+"."+field]
}

// FieldMetas returns the whole registry (the web builder serves it over
// /api/v1/config/fieldmeta). The returned map is the live registry; callers
// must not mutate it.
func FieldMetas() map[string]FieldMeta {
	return fieldMetas
}
