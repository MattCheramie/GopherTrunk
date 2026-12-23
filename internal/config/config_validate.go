// Configuration validation: the per-section validator framework and every
// validateX helper. Split out of config.go, which now holds only the config
// schema (the YAML-mapped DTOs) plus loading/path resolution.
package config

import (
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net"
	"net/netip"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/scanner/conventional/tonecode"
	"github.com/MattCheramie/GopherTrunk/internal/trunking"
)

// sectionValidator pairs a config section's logical name (matching the
// keys the web Config Builder uses) with the helper that validates it.
// Each helper returns every error it finds in its section (one per failing
// list item plus any section-level checks) so the builder can surface them
// all at once.
type sectionValidator struct {
	name string
	fn   func(Config) []error
}

// sectionValidators returns the per-section validators in the same order
// the monolithic Validate() used to run them, so the first error reported
// by Validate() is unchanged. Sections with no rules (log, api, storage,
// metrics, …) are intentionally absent — ValidateSection treats an unknown
// or rule-free section as valid.
func sectionValidators() []sectionValidator {
	return []sectionValidator{
		{"sdr", Config.validateSDR},
		{"trunking", Config.validateTrunking},
		{"recordings", Config.validateRecordings},
		{"retention", Config.validateRetention},
		{"scanner", Config.validateScanner},
		{"audio", Config.validateAudio},
		{"broadcast", Config.validateBroadcast},
		{"alerts", Config.validateAlerts},
		{"transcription", Config.validateTranscription},
		{"baseband", Config.validateBaseband},
		{"web", Config.validateWeb},
		{"lora", Config.validateLoRa},
	}
}

// Validate reports the first configuration error, keyed by section path
// (e.g. "trunking.systems[0]: name required"). It is the authoritative
// gate run by Load and the config Writer. The checks are organised into
// per-section helpers so the web Config Builder can validate one section
// at a time (ValidateSection) or collect every error (ValidateAll);
// Validate preserves the original first-error contract.
func (c Config) Validate() error {
	for _, v := range sectionValidators() {
		if errs := v.fn(c); len(errs) > 0 {
			return errs[0]
		}
	}
	return nil
}

// ValidateAll runs every section validator and returns every error found
// across the whole config. An empty slice means the config is valid. The
// web Config Builder uses this to light up every problem in one pass.
func (c Config) ValidateAll() []error {
	var errs []error
	for _, v := range sectionValidators() {
		errs = append(errs, v.fn(c)...)
	}
	return errs
}

// ValidateSection validates a single section by name (the keys returned by
// sectionValidators / used by the web Config Builder) and returns all of
// that section's errors. An unknown or rule-free section name yields nil
// (treated as valid). Cross-section checks (e.g. wideband channels
// referencing trunking.systems) run against the whole Config, so the
// caller should pass a fully-populated draft.
func (c Config) ValidateSection(section string) []error {
	for _, v := range sectionValidators() {
		if v.name == section {
			return v.fn(c)
		}
	}
	return nil
}

func (c Config) validateSDR() []error {
	var errs []error
	// The 200 kHz floor is for the config layer only — narrow single-channel
	// captures from wideband sources (USRP/Lime/…, e.g. 200 MHz/1000 exact
	// decimation) are legitimate. RTL dongles still enforce their own
	// hardware floor (225 001 Hz, rtl2832u.MinSampleRateHz) at open. For
	// TETRA note 240/256/288/300 kHz hit the 144 kHz DDC target exactly,
	// while 250 kHz lands on the approximate 53/92 ratio (144 021.7 Hz,
	// +0.015% — proven fine on air).
	if c.SDR.SampleRate != 0 && (c.SDR.SampleRate < 200_000 || c.SDR.SampleRate > 20_000_000) {
		errs = append(errs, errors.New("sdr.sample_rate must be between 200 kHz and 20 MHz"))
	}
	// InputSampleRate (native rate) must be an exact integer multiple of the
	// decode SampleRate — the pre-decimation stage is integer-only. A value of 0
	// or == SampleRate means no decimation.
	if c.SDR.InputSampleRate != 0 {
		decodeRate := c.SDR.SampleRate
		if decodeRate == 0 {
			decodeRate = 2_048_000 // sdr.DefaultSampleRateHz; repeated to avoid an import cycle
		}
		switch {
		case c.SDR.InputSampleRate < decodeRate:
			errs = append(errs, fmt.Errorf("sdr.input_sample_rate %d must be >= sdr.sample_rate %d (it is the higher native rate decimated down to sample_rate)",
				c.SDR.InputSampleRate, decodeRate))
		case c.SDR.InputSampleRate%decodeRate != 0:
			errs = append(errs, fmt.Errorf("sdr.input_sample_rate %d must be an exact integer multiple of sdr.sample_rate %d (decimation is integer-only)",
				c.SDR.InputSampleRate, decodeRate))
		case c.SDR.InputSampleRate > 20_000_000:
			errs = append(errs, errors.New("sdr.input_sample_rate must be <= 20 MHz"))
		}
	}
	// Serials are compared as the pool binds them (SerialKey: trimmed,
	// case-folded), so a trailing space cannot slip a collision past
	// validation (#1404). seenSerials maps a key to the entry that took it.
	seenSerials := make(map[string]string, len(c.SDR.Devices))
	for i, d := range c.SDR.Devices {
		switch d.Role {
		case "", "control", "voice", "auto", "wideband", "dedicated":
		default:
			errs = append(errs, fmt.Errorf("sdr.devices[%d]: role must be control|voice|auto|wideband|dedicated", i))
			continue
		}
		if err := validateDedicatedRole(fmt.Sprintf("sdr.devices[%d]", i), d.Serial, d.Role, c); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := validateGainElements(i, d.GainElements); err != nil {
			errs = append(errs, err)
			continue
		}
		if (d.ControlHunt || d.ControlSystem != "" || d.ControlDwellMs != 0 || len(d.ControlHunts) > 0) && d.Role != "wideband" {
			errs = append(errs, fmt.Errorf("sdr.devices[%d]: control_hunt / control_hunts / control_system / control_dwell_ms apply only to role: wideband (a role: control SDR already hunts its system's control channels)", i))
			continue
		}
		if d.Role == "wideband" && strings.TrimSpace(d.Group) == "" {
			// Group members are validated by validateSDRGroups, on their
			// expanded (planned) form.
			// The channel plan is checked against the window this device
			// actually streams: its own sample_rate when set (#1411).
			planRate := c.SDR.SampleRate
			if d.SampleRate != 0 {
				planRate = d.SampleRate
			}
			if err := validateWidebandDevice(i, d, planRate, c.Trunking.Systems); err != nil {
				errs = append(errs, err)
				continue
			}
		}
		if err := validateDeviceSampleRate(i, d, c); err != nil {
			errs = append(errs, err)
		}
		devRate := c.SDR.SampleRate
		if d.SampleRate != 0 {
			devRate = d.SampleRate
		}
		if d.DCAvoidOffsetHz != 0 {
			if d.DCAvoidOffsetHz < 0 {
				errs = append(errs, fmt.Errorf("sdr.devices[%d]: dc_avoid_offset_hz must be >= 0 (0 = auto)", i))
			} else if devRate != 0 && d.DCAvoidOffsetHz >= int(devRate)/2 {
				errs = append(errs, fmt.Errorf(
					"sdr.devices[%d]: dc_avoid_offset_hz (%d) must be < sample_rate/2 (%d)",
					i, d.DCAvoidOffsetHz, int(devRate)/2))
			}
		}
		if d.Serial == "" {
			continue
		}
		if prev, dup := seenSerials[SerialKey(d.Serial)]; dup {
			errs = append(errs, fmt.Errorf(
				"sdr.devices[%d]: duplicate serial %q (also at %s) — "+
					"one physical SDR cannot serve multiple roles; P25 trunking needs "+
					"separate dongles for control and voice",
				i, d.Serial, prev))
			continue
		}
		seenSerials[SerialKey(d.Serial)] = fmt.Sprintf("sdr.devices[%d]", i)
		// An sdr.devices entry may be the plan of a network source (#1404).
		if r, plan := c.RemotePlan(d); plan {
			if err := validateRemotePlan(i, d, r); err != nil {
				errs = append(errs, err)
			}
		}
	}
	// claimRemote registers a network source's serial. Sharing one with an
	// sdr.devices entry is that entry being the source's plan (checked
	// above); sharing one with another network source is a collision.
	// Network sources are checked against each other in their own map, so
	// two of them sharing a serial collide even when an sdr.devices entry
	// claimed it first.
	seenRemote := make(map[string]string)
	claimRemote := func(path, serial string) error {
		key := SerialKey(serial)
		if prev, dup := seenRemote[key]; dup {
			return fmt.Errorf("%s: serial %q collides with %s", path, serial, prev)
		}
		seenRemote[key] = path
		return nil
	}
	errs = append(errs, c.validateSDRGroups()...)
	// Validate rtl_tcp endpoints. Addr is required; role must match
	// the standard set; serial collisions with local devices are
	// rejected for the same reason serial dedup runs above.
	for i, r := range c.SDR.RTLTCP {
		if err := validateRTLTCPFields(i, r); err != nil {
			errs = append(errs, err)
			continue
		}
		if r.Serial == "" {
			continue
		}
		if err := claimRemote(fmt.Sprintf("sdr.rtl_tcp[%d]", i), r.Serial); err != nil {
			errs = append(errs, err)
		}
	}
	// Validate SoapySDRServer endpoints. Same rules as rtl_tcp, plus the
	// stream protocol and sample format must be ones the driver supports.
	for i, s := range c.SDR.SoapyRemote {
		if err := validateSoapyFields(i, s); err != nil {
			errs = append(errs, err)
			continue
		}
		if s.Serial == "" {
			continue
		}
		if err := claimRemote(fmt.Sprintf("sdr.soapy_remote[%d]", i), s.Serial); err != nil {
			errs = append(errs, err)
		}
	}
	// Validate ka9q-radio channels. Addr + SSRC are required; role, encoding
	// and serial collisions follow the same rules as the blocks above.
	for i, k := range c.SDR.Ka9qRadio {
		if err := validateKa9qFields(i, k); err != nil {
			errs = append(errs, err)
			continue
		}
		if k.Serial == "" {
			continue
		}
		if err := claimRemote(fmt.Sprintf("sdr.ka9q_radio[%d]", i), k.Serial); err != nil {
			errs = append(errs, err)
		}
	}
	// Validate iiod (Pluto) boards. Addr is required, the decode rate has
	// to fit the AD9361 without a FIR, and serials follow the same
	// collision rule as every other source.
	for i, b := range c.SDR.IIO {
		if err := validateIIOFields(i, b, c.planSampleRate(b.Serial)); err != nil {
			errs = append(errs, err)
			continue
		}
		if b.Serial == "" {
			continue
		}
		if err := claimRemote(fmt.Sprintf("sdr.iio[%d]", i), b.Serial); err != nil {
			errs = append(errs, err)
		}
	}
	// Validate ESP-SDR boards. An ESP-SDR serial shared with an sdr.devices
	// entry is refused: a board is reserved for the live views, and an
	// sdr.devices entry would give it a role a decoder takes.
	for i, b := range c.SDR.ESPSDR {
		if err := validateESPSDRFields(i, b); err != nil {
			errs = append(errs, err)
			continue
		}
		serial := b.Serial
		if serial == "" {
			serial = ESPSDRSerial(b)
		}
		if prev, dup := seenSerials[SerialKey(serial)]; dup {
			errs = append(errs, fmt.Errorf("sdr.esp_sdr[%d]: serial %q is also %s: an ESP-SDR board is reserved for the live views and takes no sdr.devices entry", i, serial, prev))
			continue
		}
		if err := claimRemote(fmt.Sprintf("sdr.esp_sdr[%d]", i), serial); err != nil {
			errs = append(errs, err)
		}
		// A single-channel decoder (APRS, POCSAG, ADS-B, …) needs a
		// continuous stream; bursts would reach it with a gap between every
		// two of them. Only an ESP32-S3 at one of its stream rates and an
		// ESP32-S31 on the network send one.
		if decoders := c.SingleChannelDecoderSerials(); (decoders[serial] || decoders[b.Serial]) && strings.TrimSpace(b.Host) == "" && !slices.Contains(ESPSDRStreamRates, b.SampleRate) {
			errs = append(errs, fmt.Errorf("sdr.esp_sdr[%d]: serial %q is named by a decoder section; at a burst rate an ESP-SDR board delivers IQ in bursts with gaps between them, which no decoder can use: "+
				"set sample_rate to one of the ESP32-S3's stream rates (15625, 31250, 62500, 125000 or 250000) for continuous IQ over its native USB port", i, serial))
		}
	}
	// Validate sidecar endpoints. Same serial-collision rule; the transport
	// and format must be ones the driver implements, and the sample rate is
	// required because nothing can probe an opaque external producer for it.
	for i, sc := range c.SDR.Sidecar {
		if err := validateSidecarFields(i, sc); err != nil {
			errs = append(errs, err)
			continue
		}
		if sc.Serial == "" {
			continue
		}
		if err := claimRemote(fmt.Sprintf("sdr.sidecar[%d]", i), sc.Serial); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

func validateSidecarFields(i int, sc SidecarConfig) error {
	if sc.DataAddr == "" {
		return fmt.Errorf("sdr.sidecar[%d]: data_addr is required "+
			"(a FIFO path for unix_pipe, or host:port for tcp/udp)", i)
	}
	switch sc.Transport {
	case "", "tcp", "udp":
	case "unix_pipe":
		if runtime.GOOS == "windows" {
			return fmt.Errorf("sdr.sidecar[%d]: transport unix_pipe is not supported on "+
				"Windows (its named pipes are a different namespace) — use tcp", i)
		}
	default:
		return fmt.Errorf("sdr.sidecar[%d]: transport %q must be unix_pipe, tcp or udp",
			i, sc.Transport)
	}
	switch sc.Format {
	case "", "cs16", "CS16", "complex64", "cf32", "CF32":
	default:
		return fmt.Errorf("sdr.sidecar[%d]: format %q must be cs16 or complex64",
			i, sc.Format)
	}
	switch sc.Role {
	case "", "auto", "control", "voice", "dedicated":
	default:
		return fmt.Errorf("sdr.sidecar[%d]: role %q must be control, voice, auto or dedicated",
			i, sc.Role)
	}
	// A sidecar's stream carries no metadata, so a wrong or missing rate
	// mis-sizes every downstream filter and silently mis-tunes every channel.
	if sc.SampleRateHz == 0 {
		return fmt.Errorf("sdr.sidecar[%d]: sample_rate_hz is required — the stream "+
			"carries no metadata, so GopherTrunk cannot discover the rate", i)
	}
	if sc.FreqMinHz != 0 && sc.FreqMaxHz != 0 && sc.FreqMinHz >= sc.FreqMaxHz {
		return fmt.Errorf("sdr.sidecar[%d]: freq_min_hz (%d) must be below freq_max_hz (%d)",
			i, sc.FreqMinHz, sc.FreqMaxHz)
	}
	if sc.ConnectTimeoutMs < 0 {
		return fmt.Errorf("sdr.sidecar[%d]: connect_timeout_ms must not be negative", i)
	}
	return nil
}

func validateKa9qFields(i int, k Ka9qRadioConfig) error {
	if k.Addr == "" {
		return fmt.Errorf("sdr.ka9q_radio[%d]: addr is required (mDNS name or host:port)", i)
	}
	if k.SSRC == 0 {
		return fmt.Errorf("sdr.ka9q_radio[%d]: ssrc is required (non-zero)", i)
	}
	switch k.Role {
	case "", "control", "voice", "auto", "dedicated":
	default:
		return fmt.Errorf("sdr.ka9q_radio[%d]: role must be control|voice|auto|dedicated (for role: wideband, add an sdr.devices entry with the same serial and put the role, center_freq_hz, channels and voice_taps there)", i)
	}
	switch k.Encoding {
	case "", "s16be", "s16le", "f32le", "f32be":
	default:
		return fmt.Errorf("sdr.ka9q_radio[%d]: encoding must be s16be|s16le|f32le|f32be", i)
	}
	if k.Channels != 0 && k.Channels != 1 && k.Channels != 2 {
		return fmt.Errorf("sdr.ka9q_radio[%d]: channels must be 1 or 2", i)
	}
	return nil
}

// iioMinSampleRate is the AD9361's lowest RX rate without a FIR filter
// loaded: 25 MHz/96 (the PHY at 8x through the RX core's decimator), as in
// internal/sdr/iio.SampleRatePlan.
const iioMinSampleRate = 25_000_000 / 96

func validateIIOFields(i int, b IIOConfig, sampleRate uint32) error {
	if b.Addr == "" {
		return fmt.Errorf("sdr.iio[%d]: addr is required (the board's address, e.g. 192.168.2.1)", i)
	}
	switch b.Role {
	case "", "control", "voice", "auto", "dedicated":
	default:
		return fmt.Errorf("sdr.iio[%d]: role must be control|voice|auto|dedicated (for role: wideband, add an sdr.devices entry with the same serial and put the role, center_freq_hz, channels and voice_taps there)", i)
	}
	if sampleRate != 0 && sampleRate < iioMinSampleRate {
		return fmt.Errorf("sdr.iio[%d]: sdr.sample_rate %d is below the AD9361's %d Hz floor without a FIR filter", i, sampleRate, iioMinSampleRate)
	}
	if b.RFBandwidthHz != 0 && (b.RFBandwidthHz < 200_000 || b.RFBandwidthHz > 56_000_000) {
		return fmt.Errorf("sdr.iio[%d]: rf_bandwidth_hz must be 200000-56000000 (or 0 to follow sample_rate)", i)
	}
	if b.ConnectTimeoutMs < 0 {
		return fmt.Errorf("sdr.iio[%d]: connect_timeout_ms must not be negative", i)
	}
	return nil
}

// espSDRRates are the burst rates the ESP-SDR firmware has codes for, across
// every chip (each chip offers some of them).
var espSDRRates = []uint32{80_000_000, 40_000_000, 32_000_000, 20_000_000, 16_000_000, 10_666_667, 10_000_000, 8_000_000, 6_400_000, 4_000_000}

// ESPSDRStreamRates are the ESP32-S3's continuous-stream rates: 16 MS/s
// decimated by 64 to 1024 (espsdr.StreamRates).
var ESPSDRStreamRates = []uint32{15_625, 31_250, 62_500, 125_000, 250_000}

// ESPSDRNetRates are the ESP32-S31 streaming firmware's rates
// (espsdr.S31Rates); a stream at 40 MS/s is delivered at 20 MS/s at most.
var ESPSDRNetRates = []uint32{4_000_000, 8_000_000, 16_000_000, 20_000_000, 40_000_000}

// ESPSDRHost splits an sdr.esp_sdr host as the driver does
// (espsdr.S31Address): "http://" and a host name, or an IPv4 address,
// with an optional port (80 when none).
func ESPSDRHost(s string) (host string, port int, ok bool) {
	s = strings.TrimSpace(s)
	explicit := false
	if rest, found := strings.CutPrefix(strings.ToLower(s), "http://"); found {
		s, explicit = s[len(s)-len(rest):], true
	}
	s = strings.TrimRight(s, "/")
	if s == "" {
		return "", 0, false
	}
	host, port = s, 80
	if h, p, err := net.SplitHostPort(s); err == nil {
		n, err := strconv.Atoi(p)
		if err != nil || n <= 0 || n > 65535 {
			return "", 0, false
		}
		host, port = h, n
	}
	if explicit {
		return host, port, host != ""
	}
	a, err := netip.ParseAddr(host)
	if err != nil {
		return "", 0, false
	}
	return a.String(), port, true
}

// ESPSDRSerial is the pool serial an sdr.esp_sdr entry gets: its serial, else
// "espsdr:" and the port's last path element, or "espsdr:" and the host
// with every character but letters, digits, '.', '-' and '_' made '-' (the
// driver's own rule).
func ESPSDRSerial(b ESPSDRConfig) string {
	if b.Serial != "" {
		return b.Serial
	}
	if strings.TrimSpace(b.Host) != "" {
		h, port, ok := ESPSDRHost(b.Host)
		if !ok {
			h, port = strings.TrimSpace(b.Host), 80
		}
		if port != 80 {
			h = fmt.Sprintf("%s:%d", h, port)
		}
		out := []byte(h)
		for i, c := range out {
			switch {
			case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '-', c == '_':
			default:
				out[i] = '-'
			}
		}
		return "espsdr:" + string(out)
	}
	p := strings.TrimRight(strings.ReplaceAll(b.Port, "\\", "/"), "/")
	if i := strings.LastIndex(p, "/"); i >= 0 {
		p = p[i+1:]
	}
	return "espsdr:" + p
}

func validateESPSDRFields(i int, b ESPSDRConfig) error {
	port, host := strings.TrimSpace(b.Port), strings.TrimSpace(b.Host)
	switch {
	case port != "" && host != "":
		return fmt.Errorf("sdr.esp_sdr[%d]: give port or host, not both (port is a board on a serial port, host an ESP32-S31 on the network)", i)
	case host != "":
		return validateESPSDRNet(i, b)
	case port == "":
		return fmt.Errorf("sdr.esp_sdr[%d]: port is required (the board's serial port, e.g. /dev/ttyACM0; gophertrunk espsdr list names them), or host for an ESP32-S31 on the network", i)
	}
	if b.BoardRate != 0 {
		return fmt.Errorf("sdr.esp_sdr[%d]: board_rate applies to an ESP32-S31 on the network (host), not a board on a serial port", i)
	}
	switch strings.ToLower(strings.TrimSpace(b.Reset)) {
	case "", "auto", "none", "bridge", "s2", "jtag":
	default:
		return fmt.Errorf("sdr.esp_sdr[%d]: reset must be auto, none, bridge, s2 or jtag", i)
	}
	if b.Baud < 0 {
		return fmt.Errorf("sdr.esp_sdr[%d]: baud must not be negative", i)
	}
	if b.SampleRate != 0 && !slices.Contains(espSDRRates, b.SampleRate) && !slices.Contains(ESPSDRStreamRates, b.SampleRate) {
		return fmt.Errorf("sdr.esp_sdr[%d]: sample_rate %d is not a rate the firmware has (bursts at 80000000, 40000000, 32000000, 20000000, 16000000, 10666667, 10000000, 8000000, 6400000 or 4000000, each chip offering some of them; "+
			"or the ESP32-S3's continuous stream at 15625, 31250, 62500, 125000 or 250000; gophertrunk espsdr probe lists a board's)", i, b.SampleRate)
	}
	if math.IsNaN(b.PPM) || math.Abs(b.PPM) > 200 {
		return fmt.Errorf("sdr.esp_sdr[%d]: ppm must be within ±200 (the chips' crystals are specified to ±10; gophertrunk espsdr ppm measures a board's)", i)
	}
	if b.CenterFreqHz != 0 && (b.CenterFreqHz < 100_000_000 || b.CenterFreqHz > 6_000_000_000) {
		return fmt.Errorf("sdr.esp_sdr[%d]: center_freq_hz must be 100-6000 MHz, the range the firmware takes (the chips receive about 1850-2950 MHz, plus 5180-5800 MHz on the ESP32-C5)", i)
	}
	if b.BandwidthMHz < 0 {
		return fmt.Errorf("sdr.esp_sdr[%d]: bandwidth_mhz must not be negative", i)
	}
	switch strings.ToLower(strings.TrimSpace(b.Spectrum)) {
	case "", "auto", "bursts":
	default:
		return fmt.Errorf("sdr.esp_sdr[%d]: spectrum must be auto or bursts", i)
	}
	if b.DCCorrection != nil {
		return fmt.Errorf("sdr.esp_sdr[%d]: dc_correction applies to an ESP32-S31 on the network (host); the burst firmware has no DC setting", i)
	}
	seen := map[int]bool{}
	for _, item := range b.GPIO {
		for _, e := range strings.Split(item, ",") {
			if strings.TrimSpace(e) == "" {
				continue
			}
			pin, err := ESPSDRGPIOSetting(e)
			if err != nil {
				return fmt.Errorf("sdr.esp_sdr[%d]: gpio: %w", i, err)
			}
			if seen[pin] {
				return fmt.Errorf("sdr.esp_sdr[%d]: gpio: pin %d is set twice", i, pin)
			}
			seen[pin] = true
		}
	}
	return nil
}

// ESPSDRGPIOSetting checks one sdr.esp_sdr gpio entry as the driver reads
// it (espsdr.ParseGPIOSettings, held to this by a test in cmd/gophertrunk):
// "<pin>=<state>", a GPIO number 0 to 63 and Z / off, 0 / low or 1 / high.
func ESPSDRGPIOSetting(e string) (pin int, err error) {
	e = strings.TrimSpace(e)
	p, st, ok := strings.Cut(e, "=")
	n, perr := strconv.Atoi(strings.TrimSpace(p))
	if !ok || perr != nil || n < 0 || n > 63 {
		return 0, fmt.Errorf("%q: write it as <pin>=<state>, a GPIO number 0 to 63 and Z, 0 or 1 (4=1)", e)
	}
	switch strings.ToLower(strings.TrimSpace(st)) {
	case "z", "off", "0", "low", "1", "high":
		return n, nil
	}
	return 0, fmt.Errorf("%q: the state is Z (off, high impedance), 0 (low) or 1 (high)", e)
}

// validateESPSDRNet checks an ESP32-S31 on the network.
func validateESPSDRNet(i int, b ESPSDRConfig) error {
	if _, _, ok := ESPSDRHost(b.Host); !ok {
		return fmt.Errorf("sdr.esp_sdr[%d]: host %q is not an IPv4 address (192.168.1.50, 192.168.1.50:8080) or http:// and a host name (http://esp-sdr.local)", i, b.Host)
	}
	switch strings.ToLower(strings.TrimSpace(b.Reset)) {
	case "", "auto":
	default:
		return fmt.Errorf("sdr.esp_sdr[%d]: reset applies to a board on a serial port, not one on the network", i)
	}
	if b.Baud != 0 {
		return fmt.Errorf("sdr.esp_sdr[%d]: baud applies to a board on a serial port, not one on the network", i)
	}
	if len(b.GPIO) > 0 {
		return fmt.Errorf("sdr.esp_sdr[%d]: gpio applies to a board on a serial port: the ESP32-S31's streaming firmware has no GPIO outputs", i)
	}
	if s := strings.ToLower(strings.TrimSpace(b.Spectrum)); s != "" && s != "auto" {
		return fmt.Errorf("sdr.esp_sdr[%d]: spectrum applies to a board on a serial port: the ESP32-S31's spectra are always computed from its stream", i)
	}
	const most = 20_000_000
	if b.BoardRate != 0 && !slices.Contains(ESPSDRNetRates, b.BoardRate) {
		return fmt.Errorf("sdr.esp_sdr[%d]: board_rate %d is not a rate the ESP32-S31 streams at (4000000, 8000000, 16000000, 20000000 or 40000000)", i, b.BoardRate)
	}
	switch r := b.SampleRate; {
	case r == 0:
	case r > most:
		return fmt.Errorf("sdr.esp_sdr[%d]: sample_rate %d is above 20000000, the most GopherTrunk takes from an SDR: for the board's 40 MS/s give board_rate: 40000000 and sample_rate: 20000000, which GopherTrunk filters down", i, r)
	case b.BoardRate == 0 && !slices.Contains(ESPSDRNetRates, r) && (r < 1_250_000 || (16_000_000%r != 0 && 20_000_000%r != 0)):
		// The driver filters a rate below 16 MS/s down from 16 or 20
		// (espsdr's s31RatePlan): the firmware's own 4 and 8 MS/s alias.
		return fmt.Errorf("sdr.esp_sdr[%d]: sample_rate %d is not a rate the ESP32-S31 streams at (4000000, 8000000, 16000000 or 20000000) nor a whole fraction of 16000000 or 20000000 from 1250000 up, which GopherTrunk filters down from them", i, r)
	case b.BoardRate != 0 && (b.BoardRate%r != 0 || r < 1_250_000):
		return fmt.Errorf("sdr.esp_sdr[%d]: sample_rate %d is not a whole fraction of board_rate %d from 1250000 up", i, r, b.BoardRate)
	}
	if math.IsNaN(b.PPM) || math.Abs(b.PPM) > 200 {
		return fmt.Errorf("sdr.esp_sdr[%d]: ppm must be within ±200 (the chips' crystals are specified to ±10)", i)
	}
	if b.CenterFreqHz != 0 && (b.CenterFreqHz < 2_150_000_000 || b.CenterFreqHz > 2_800_000_000) {
		return fmt.Errorf("sdr.esp_sdr[%d]: center_freq_hz must be 2150-2800 MHz, the range the ESP32-S31 streaming firmware tunes", i)
	}
	if b.BandwidthMHz != 0 && (b.BandwidthMHz < 13 || b.BandwidthMHz > 54) {
		return fmt.Errorf("sdr.esp_sdr[%d]: bandwidth_mhz must be 0 (follow the rate) or 13-54 on an ESP32-S31", i)
	}
	return nil
}

func validateRTLTCPFields(i int, r RTLTCPConfig) error {
	if r.Addr == "" {
		return fmt.Errorf("sdr.rtl_tcp[%d]: addr is required (host:port)", i)
	}
	switch r.Role {
	case "", "control", "voice", "auto", "dedicated":
	default:
		return fmt.Errorf("sdr.rtl_tcp[%d]: role must be control|voice|auto|dedicated (for role: wideband, add an sdr.devices entry with the same serial and put the role, center_freq_hz, channels and voice_taps there)", i)
	}
	return nil
}

func validateSoapyFields(i int, s SoapyRemoteConfig) error {
	if s.Addr == "" {
		return fmt.Errorf("sdr.soapy_remote[%d]: addr is required (host:port)", i)
	}
	switch s.Role {
	case "", "control", "voice", "auto", "dedicated":
	default:
		return fmt.Errorf("sdr.soapy_remote[%d]: role must be control|voice|auto|dedicated (for role: wideband, add an sdr.devices entry with the same serial and put the role, center_freq_hz, channels and voice_taps there)", i)
	}
	switch s.Format {
	case "", "CS16", "cs16", "CF32", "cf32":
	default:
		return fmt.Errorf("sdr.soapy_remote[%d]: format must be CS16 or CF32", i)
	}
	switch s.StreamProtocol {
	case "", "tcp":
	default:
		return fmt.Errorf("sdr.soapy_remote[%d]: stream_protocol must be tcp", i)
	}
	diversityMRC := false
	switch strings.ToLower(strings.TrimSpace(s.Diversity)) {
	case "", "none", "off":
	case "mrc", "mrc-static", "mrc_static":
		diversityMRC = true
	default:
		return fmt.Errorf("sdr.soapy_remote[%d]: diversity must be mrc, mrc-static or empty", i)
	}
	// antenna: (with the legacy antennas: alias) selects an RX antenna per
	// channel. Setting both spellings is ambiguous. At most two (RX0, RX1), and
	// more than one only makes sense under mrc (a single-channel stream opens
	// only channel 0). No empty entries — an empty string is a silent no-op that
	// reads like an intentional default and hides a typo.
	if len(s.Antenna) > 0 && len(s.Antennas) > 0 {
		return fmt.Errorf("sdr.soapy_remote[%d]: set the RX antenna via antenna: OR the legacy antennas:, not both", i)
	}
	ant := s.EffectiveAntennas()
	if len(ant) > 2 {
		return fmt.Errorf("sdr.soapy_remote[%d]: antenna has %d entries (max 2: RX channel 0 and 1)", i, len(ant))
	}
	if len(ant) > 1 && !diversityMRC {
		return fmt.Errorf("sdr.soapy_remote[%d]: antenna has %d entries but only one RX channel is opened without diversity: mrc", i, len(ant))
	}
	for j, a := range ant {
		if strings.TrimSpace(a) == "" {
			return fmt.Errorf("sdr.soapy_remote[%d]: antenna[%d] is empty", i, j)
		}
	}
	// An antenna= in the flat args string reaches make() but does NOT set a
	// per-channel antenna the way antenna: does — on e.g. SoapyUHD `antenna` is
	// a per-channel runtime setting, so the make kwarg is silently dropped and
	// the port never changes (the exact "antenna=RX1 in args does nothing" trap).
	// Point the operator at the field that actually applies per channel.
	if args, err := s.DeviceArgs(); err == nil {
		if _, ok := args["antenna"]; ok {
			return fmt.Errorf("sdr.soapy_remote[%d]: set the RX antenna via the antenna: list (e.g. antenna: [RX1]), not antenna= in args — the args value only reaches make() and does not select the per-RX-channel antenna", i)
		}
	}
	// diversity_capture taps the pre-combine branches, which only exist under a
	// multi-channel (MRC) stream.
	if s.DiversityCapture != "" && !diversityMRC {
		return fmt.Errorf("sdr.soapy_remote[%d]: diversity_capture needs diversity: mrc (there are no separate branches to capture on a single-channel stream)", i)
	}
	if s.DiversityCaptureSeconds != 0 {
		if s.DiversityCapture == "" {
			return fmt.Errorf("sdr.soapy_remote[%d]: diversity_capture_seconds set without diversity_capture", i)
		}
		if s.DiversityCaptureSeconds < 1 || s.DiversityCaptureSeconds > maxDiversityCaptureSeconds {
			return fmt.Errorf("sdr.soapy_remote[%d]: diversity_capture_seconds is %d (want 1..%d; two CS16 branches are tens of MB/s at high rates, and a 1 GiB per-branch cap applies regardless)", i, s.DiversityCaptureSeconds, maxDiversityCaptureSeconds)
		}
	}
	switch s.DiversityCaptureFormat {
	case "", "cs16", "flac":
	default:
		return fmt.Errorf("sdr.soapy_remote[%d]: diversity_capture_format %q unknown (want cs16 or flac)", i, s.DiversityCaptureFormat)
	}
	if s.DiversityCaptureFormat != "" && s.DiversityCapture == "" {
		return fmt.Errorf("sdr.soapy_remote[%d]: diversity_capture_format set without diversity_capture", i)
	}
	// diversity_capture's directory is auto-created (preflight up front, and
	// the branch recorder lazily for non-daemon entrypoints) like every other
	// output directory in the config, so a missing directory is not an error
	// here. Validation must stay side-effect free, so no MkdirAll either.
	// stream_mtu is in bytes; 0 means SoapyRemote's default (1500). Reject
	// values that can't be a real endpoint MTU — too small to hold a useful
	// frame, or above the driver's 4 MiB per-transfer read guard.
	if s.StreamMTU != 0 && (s.StreamMTU < 64 || s.StreamMTU > 1<<20) {
		return fmt.Errorf("sdr.soapy_remote[%d]: stream_mtu %d out of range (64..1048576 bytes, 0 = default 1500)", i, s.StreamMTU)
	}
	// stream_window is in bytes; 0 means the client default (8 MiB). Bound it
	// to a sane socket-buffer range, and require it to hold at least one MTU so
	// the advertised credit (window/mtu) is never zero (which would starve the
	// server's sender).
	if s.StreamWindow != 0 {
		if s.StreamWindow < 1<<16 || s.StreamWindow > 256<<20 {
			return fmt.Errorf("sdr.soapy_remote[%d]: stream_window %d out of range (65536..268435456 bytes, 0 = default 8 MiB)", i, s.StreamWindow)
		}
		mtu := s.StreamMTU
		if mtu == 0 {
			mtu = 1500
		}
		if s.StreamWindow < mtu {
			return fmt.Errorf("sdr.soapy_remote[%d]: stream_window %d must be >= stream_mtu %d", i, s.StreamWindow, mtu)
		}
	}
	if _, err := s.DeviceArgs(); err != nil {
		return fmt.Errorf("sdr.soapy_remote[%d]: args: %w", i, err)
	}
	// SoapyRemote stream arguments must not be smuggled through args.
	// Everything in args goes to the remote make() call, but GopherTrunk
	// builds the SETUP_STREAM frame itself, so a remote:* stream knob left in
	// args is silently ignored for streaming (issue #876: a user set
	// remote:mtu=8000 in args and stayed on the 1500-byte default). Reject the
	// reserved keys and point at the dedicated field that actually takes effect.
	if reserved, dest := reservedStreamArg(s.Args); reserved != "" {
		return fmt.Errorf("sdr.soapy_remote[%d]: args contains stream argument %q, which is ignored in make() args; set the %q config key instead", i, reserved, dest)
	}
	// master_clock_rate is in Hz; a non-zero value below 1 MHz is almost
	// certainly a units slip (e.g. "61" meaning 61 MHz) — catch it early.
	if s.MasterClockHz != 0 && s.MasterClockHz < 1_000_000 {
		return fmt.Errorf("sdr.soapy_remote[%d]: master_clock_rate %d looks too low; it is in Hz (e.g. 61440000 for a B210)", i, s.MasterClockHz)
	}
	return nil
}

func (c Config) validateTrunking() []error {
	var errs []error
	if c.Trunking.CallTimeoutMs < 0 {
		errs = append(errs, fmt.Errorf("trunking.call_timeout_ms: %d ms must be ≥ 0", c.Trunking.CallTimeoutMs))
	}
	if c.Trunking.VoiceHangtimeMs < 0 {
		errs = append(errs, fmt.Errorf("trunking.voice_hangtime_ms: %d ms must be ≥ 0", c.Trunking.VoiceHangtimeMs))
	}
	switch c.Trunking.VoiceCallGrouping {
	case "", "transmission", "conversation":
	default:
		errs = append(errs, fmt.Errorf("trunking.voice_call_grouping: %q must be \"transmission\" or \"conversation\"", c.Trunking.VoiceCallGrouping))
	}
	for i, s := range c.Trunking.Systems {
		if err := validateSystem(i, s); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := validateSystemControlChannels(i, s, c.WidebandDevices()); err != nil {
			errs = append(errs, err)
		}
	}
	return errs
}

// validateSystemControlChannels rejects a system the daemon would refuse to
// start on. The daemon checks every system with trunking.System.Validate,
// which needs at least one control channel within 25–1300 MHz, after
// filling an empty list for conventional DMR from the wideband channels
// (EffectiveControlChannels). Without this check `config validate`,
// `doctor` and the web config builder passed such a config and the daemon
// then failed at start-up. It runs after validateSystem so a system with
// several problems reports its other field errors first.
func validateSystemControlChannels(i int, s SystemConfig, devices []DeviceConfig) error {
	ccs := s.EffectiveControlChannels(devices)
	if len(ccs) == 0 {
		return fmt.Errorf("trunking.systems[%d].control_channels: at least one control channel frequency is required "+
			"(a conventional DMR system may instead list its carriers as channels of a role: wideband device; "+
			"to scan single channels with no control channel, use scanner.conventional)", i)
	}
	for k, f := range ccs {
		if f < 25_000_000 || f > 1_300_000_000 {
			if len(s.ControlChannels) == 0 {
				return fmt.Errorf("trunking.systems[%d]: wideband channel %d Hz outside 25-1300 MHz", i, f)
			}
			return fmt.Errorf("trunking.systems[%d].control_channels[%d]: %d Hz outside 25-1300 MHz", i, k, f)
		}
	}
	return nil
}

// validateSystem returns the first error in one trunking system (the
// builder reports one error per system; fix-and-revalidate surfaces the
// next).
func validateSystem(i int, s SystemConfig) error {
	if s.Name == "" {
		return fmt.Errorf("trunking.systems[%d]: name required", i)
	}
	proto, err := trunking.ParseProtocol(s.Protocol)
	if err != nil {
		return fmt.Errorf("trunking.systems[%d]: %w", i, err)
	}
	// The system's own scan mode (issue #1476): the two values of
	// scanner.scan_mode, or empty to use that one.
	switch s.ScanMode {
	case "", "all", "list":
	default:
		return fmt.Errorf("trunking.systems[%d].scan_mode: %q is not \"all\" or \"list\" (leave it out to use scanner.scan_mode)", i, s.ScanMode)
	}
	if s.DMRColorCode != nil {
		if *s.DMRColorCode > 15 {
			return fmt.Errorf("trunking.systems[%d].color_code: %d outside 0..15", i, *s.DMRColorCode)
		}
		if proto != trunking.ProtocolDMRTier2 && proto != trunking.ProtocolDMRTier1 {
			return fmt.Errorf("trunking.systems[%d].color_code: only valid for conventional DMR "+
				"(protocol dmr-tier2 or dmr-tier1), not %q", i, s.Protocol)
		}
	}
	seenBandPlanIDs := make(map[uint8]int, len(s.P25BandPlan))
	for k, e := range s.P25BandPlan {
		if e.ChannelID > 15 {
			return fmt.Errorf("trunking.systems[%d].p25_band_plan[%d]: channel_id %d outside 0..15", i, k, e.ChannelID)
		}
		if prev, dup := seenBandPlanIDs[e.ChannelID]; dup {
			return fmt.Errorf("trunking.systems[%d].p25_band_plan[%d]: duplicate channel_id %d (also at p25_band_plan[%d])", i, k, e.ChannelID, prev)
		}
		seenBandPlanIDs[e.ChannelID] = k
		if e.SpacingHz == 0 {
			return fmt.Errorf("trunking.systems[%d].p25_band_plan[%d]: spacing_hz required (nonzero)", i, k)
		}
		if e.BaseHz == 0 {
			return fmt.Errorf("trunking.systems[%d].p25_band_plan[%d]: base_hz required (nonzero)", i, k)
		}
		switch e.SlotsPerCarrier {
		case 0, 1, 2, 4: // FDMA, or a 2- / 4-slot TDMA carrier (the IDEN_UP_TDMA channel types)
		default:
			return fmt.Errorf("trunking.systems[%d].p25_band_plan[%d]: slots_per_carrier %d must be 0 or 1 (FDMA), 2 or 4 (TDMA)", i, k, e.SlotsPerCarrier)
		}
	}
	customMotoPlan := motorolaBandPlanIsCustom(s.MotorolaBandPlan)
	if cbp := s.MotorolaCustomBandPlan; cbp != nil {
		if !customMotoPlan {
			return fmt.Errorf("trunking.systems[%d].motorola_custom_band_plan is set but motorola_band_plan (%q) does not select the custom VHF/UHF plan (use \"custom\", \"obt\", \"400\", \"vhf\" or \"uhf\")", i, s.MotorolaBandPlan)
		}
		if cbp.SpacingHz == 0 {
			return fmt.Errorf("trunking.systems[%d].motorola_custom_band_plan: spacing_hz required (nonzero)", i)
		}
		if cbp.BaseHz == 0 {
			return fmt.Errorf("trunking.systems[%d].motorola_custom_band_plan: base_hz required (nonzero)", i)
		}
		if cbp.HighHz < cbp.BaseHz {
			return fmt.Errorf("trunking.systems[%d].motorola_custom_band_plan: high_hz (%d) must be ≥ base_hz (%d)", i, cbp.HighHz, cbp.BaseHz)
		}
		if span := (cbp.HighHz - cbp.BaseHz) / cbp.SpacingHz; uint32(cbp.Offset)+span > 0x3FF {
			return fmt.Errorf("trunking.systems[%d].motorola_custom_band_plan: offset %d + %d channels exceeds the 10-bit SmartNet channel space (0x3FF); check spacing_hz/high_hz", i, cbp.Offset, span)
		}
	} else if customMotoPlan {
		return fmt.Errorf("trunking.systems[%d].motorola_band_plan selects the custom VHF/UHF plan but motorola_custom_band_plan is missing (needs base_hz, high_hz, spacing_hz, offset)", i)
	}
	if bp := s.DMRBandPlan; bp != nil {
		hasLinear := bp.Linear != nil
		hasTable := len(bp.Table) > 0
		switch {
		case hasLinear && hasTable:
			return fmt.Errorf("trunking.systems[%d].dmr_band_plan: set either linear or table, not both", i)
		case !hasLinear && !hasTable:
			return fmt.Errorf("trunking.systems[%d].dmr_band_plan: one of linear or table is required", i)
		}
		if hasLinear {
			if bp.Linear.SpacingHz == 0 {
				return fmt.Errorf("trunking.systems[%d].dmr_band_plan.linear: spacing_hz required (nonzero)", i)
			}
			if bp.Linear.BaseHz == 0 {
				return fmt.Errorf("trunking.systems[%d].dmr_band_plan.linear: base_hz required (nonzero)", i)
			}
		}
		if hasTable {
			seenLCN := make(map[uint16]int, len(bp.Table))
			for k, e := range bp.Table {
				if e.FreqHz == 0 {
					return fmt.Errorf("trunking.systems[%d].dmr_band_plan.table[%d]: freq_hz required (nonzero)", i, k)
				}
				if prev, dup := seenLCN[e.LCN]; dup {
					return fmt.Errorf("trunking.systems[%d].dmr_band_plan.table[%d]: duplicate lcn %d (also at table[%d])", i, k, e.LCN, prev)
				}
				seenLCN[e.LCN] = k
			}
		}
	}
	if bp := s.NXDNBandPlan; bp != nil {
		hasLinear := bp.Linear != nil
		hasTable := len(bp.Table) > 0
		switch {
		case hasLinear && hasTable:
			return fmt.Errorf("trunking.systems[%d].nxdn_band_plan: set either linear or table, not both", i)
		case !hasLinear && !hasTable:
			return fmt.Errorf("trunking.systems[%d].nxdn_band_plan: one of linear or table is required", i)
		}
		if hasLinear {
			if bp.Linear.SpacingHz == 0 {
				return fmt.Errorf("trunking.systems[%d].nxdn_band_plan.linear: spacing_hz required (nonzero)", i)
			}
			if bp.Linear.BaseHz == 0 {
				return fmt.Errorf("trunking.systems[%d].nxdn_band_plan.linear: base_hz required (nonzero)", i)
			}
		}
		if hasTable {
			seenCh := make(map[uint16]int, len(bp.Table))
			for k, e := range bp.Table {
				if e.FreqHz == 0 {
					return fmt.Errorf("trunking.systems[%d].nxdn_band_plan.table[%d]: freq_hz required (nonzero)", i, k)
				}
				if prev, dup := seenCh[e.Channel]; dup {
					return fmt.Errorf("trunking.systems[%d].nxdn_band_plan.table[%d]: duplicate channel %d (also at table[%d])", i, k, e.Channel, prev)
				}
				seenCh[e.Channel] = k
			}
		}
	}
	seenKeyIDs := make(map[EncryptionKeyScope]struct{}, len(s.EncryptionKeys))
	for k, ek := range s.EncryptionKeys {
		if err := ek.Validate(); err != nil {
			return fmt.Errorf("trunking.systems[%d].encryption_keys[%d]: %w", i, k, err)
		}
		if _, dup := seenKeyIDs[ek.Scope()]; dup {
			return fmt.Errorf("trunking.systems[%d].encryption_keys[%d]: duplicate %s", i, k, ek.Scope())
		}
		seenKeyIDs[ek.Scope()] = struct{}{}
	}
	for k, kf := range s.EncryptionKeyFiles {
		if err := kf.Validate(); err != nil {
			return fmt.Errorf("trunking.systems[%d].encryption_key_files[%d]: %w", i, k, err)
		}
	}
	type rfssSite struct{ rfss, site uint8 }
	seenSites := make(map[rfssSite]int, len(s.Sites))
	for k, st := range s.Sites {
		if strings.TrimSpace(st.Name) == "" {
			return fmt.Errorf("trunking.systems[%d].sites[%d]: name required", i, k)
		}
		key := rfssSite{st.RFSS, st.Site}
		if prev, dup := seenSites[key]; dup {
			return fmt.Errorf("trunking.systems[%d].sites[%d]: duplicate rfss %d / site %d (also at sites[%d])", i, k, st.RFSS, st.Site, prev)
		}
		seenSites[key] = k
		if st.Latitude < -90 || st.Latitude > 90 {
			return fmt.Errorf("trunking.systems[%d].sites[%d].latitude: %g outside -90..90", i, k, st.Latitude)
		}
		if st.Longitude < -180 || st.Longitude > 180 {
			return fmt.Errorf("trunking.systems[%d].sites[%d].longitude: %g outside -180..180", i, k, st.Longitude)
		}
	}
	switch s.EncryptedCalls.Mode {
	case "", "follow", "metadata", "ignore":
	default:
		return fmt.Errorf("trunking.systems[%d].encrypted_calls.mode: %q must be \"follow\", \"metadata\", or \"ignore\"", i, s.EncryptedCalls.Mode)
	}
	if s.EncryptedCalls.MetadataFollowMs < 0 {
		return fmt.Errorf("trunking.systems[%d].encrypted_calls.metadata_follow_ms: %d ms must be ≥ 0", i, s.EncryptedCalls.MetadataFollowMs)
	}
	if s.EncryptedCalls.RecheckMs < -1 {
		return fmt.Errorf("trunking.systems[%d].encrypted_calls.recheck_ms: %d must be ≥ 0, or -1 to follow every repeated grant again", i, s.EncryptedCalls.RecheckMs)
	}
	switch s.DataCalls.Mode {
	case "", "follow", "metadata", "ignore":
	default:
		return fmt.Errorf("trunking.systems[%d].data_calls.mode: %q must be \"follow\", \"metadata\", or \"ignore\"", i, s.DataCalls.Mode)
	}
	return nil
}

func (c Config) validateRecordings() []error {
	if c.Recordings.SampleRate != 0 && (c.Recordings.SampleRate < 4000 || c.Recordings.SampleRate > 48_000) {
		return []error{fmt.Errorf("recordings.sample_rate %d outside 4000..48000", c.Recordings.SampleRate)}
	}
	switch strings.ToLower(strings.TrimSpace(c.Recordings.Format)) {
	case "", "wav", "flac":
	default:
		return []error{fmt.Errorf("recordings.format must be wav|flac, got %q", c.Recordings.Format)}
	}
	if _, ok := ParseVoiceProfile(c.Recordings.VoiceProfile); !ok {
		return []error{fmt.Errorf("recordings.voice_profile must be mbelib|op25 (or empty), got %q", c.Recordings.VoiceProfile)}
	}
	if _, _, ok := ParseFMDeEmphasis(c.Recordings.FMDeEmphasis); !ok {
		return []error{fmt.Errorf("recordings.fm_deemphasis must be us|75us|eu|50us|off (or empty), got %q", c.Recordings.FMDeEmphasis)}
	}
	if c.Recordings.FMChannelBandwidthHz != 0 && (c.Recordings.FMChannelBandwidthHz < 2500 || c.Recordings.FMChannelBandwidthHz > 50_000) {
		return []error{fmt.Errorf("recordings.fm_channel_bandwidth_hz %d outside 2500..50000 (0 = default 25 kHz channel)", c.Recordings.FMChannelBandwidthHz)}
	}
	if c.Recordings.MinDurationMs < 0 || c.Recordings.MinDurationMs > 600_000 {
		return []error{fmt.Errorf("recordings.min_duration_ms %d outside 0..600000 (0 = keep every recording)", c.Recordings.MinDurationMs)}
	}
	if c.Recordings.VoiceTapBufferChunks != 0 && (c.Recordings.VoiceTapBufferChunks < 1 || c.Recordings.VoiceTapBufferChunks > 1024) {
		return []error{fmt.Errorf("recordings.voice_tap_buffer_chunks %d outside 1..1024", c.Recordings.VoiceTapBufferChunks)}
	}
	if err := validateNamingTemplate("recordings.filename_template", c.Recordings.FilenameTemplate, false); err != nil {
		return []error{err}
	}
	if err := validateNamingTemplate("recordings.path_template", c.Recordings.PathTemplate, true); err != nil {
		return []error{err}
	}
	switch c.Recordings.Normalize.ApplyTo {
	case "", "recording", "distributed", "both":
	default:
		return []error{fmt.Errorf("recordings.normalize.apply_to %q invalid (use recording, distributed, or both)", c.Recordings.Normalize.ApplyTo)}
	}
	return nil
}

// namingTemplateTokens are the substitutions recognised in
// recordings.filename_template / path_template. Mirrored in
// internal/voice/recorder.go's expandNameTemplate — keep the two in sync.
var namingTemplateTokens = map[string]struct{}{
	"date": {}, "time": {}, "datetime": {}, "year": {}, "month": {}, "day": {},
	"tg": {}, "alpha": {}, "freq": {}, "src": {}, "ts": {}, "proto": {},
	"system": {}, "callid": {},
}

// validateNamingTemplate rejects a recording naming template that uses an
// unknown {token} (a typo that would otherwise render literally), a path
// separator in a filename template, or an absolute path template.
func validateNamingTemplate(field, tmpl string, allowSep bool) error {
	if tmpl == "" {
		return nil
	}
	if allowSep {
		if strings.HasPrefix(tmpl, "/") || filepath.IsAbs(tmpl) {
			return fmt.Errorf("%s: must be a relative path, got %q", field, tmpl)
		}
	} else if strings.ContainsAny(tmpl, `/\`) {
		return fmt.Errorf("%s: is a filename, not a path — remove the separator in %q", field, tmpl)
	}
	for i := 0; i < len(tmpl); {
		open := strings.IndexByte(tmpl[i:], '{')
		if open < 0 {
			break
		}
		open += i
		end := strings.IndexByte(tmpl[open:], '}')
		if end < 0 {
			return fmt.Errorf("%s: unterminated '{' in %q", field, tmpl)
		}
		end += open
		tok := tmpl[open+1 : end]
		if _, ok := namingTemplateTokens[tok]; !ok {
			return fmt.Errorf("%s: unknown token {%s} in %q (valid: date, time, datetime, year, month, day, tg, alpha, freq, src, ts, proto, system, callid)", field, tok, tmpl)
		}
		i = end + 1
	}
	return nil
}

func (c Config) validateRetention() []error {
	if c.Retention.Interval != "" {
		if _, err := parseDurationFlexible(c.Retention.Interval); err != nil {
			return []error{fmt.Errorf("retention.interval: %w", err)}
		}
	}
	return nil
}

func (c Config) validateAudio() []error {
	var errs []error
	if c.Audio.SampleRate != 0 && (c.Audio.SampleRate < 4000 || c.Audio.SampleRate > 48_000) {
		errs = append(errs, fmt.Errorf("audio.sample_rate %d outside 4000..48000", c.Audio.SampleRate))
	}
	if c.Audio.Volume != 0 && (c.Audio.Volume < 0 || c.Audio.Volume > 1) {
		errs = append(errs, fmt.Errorf("audio.volume %f outside 0..1", c.Audio.Volume))
	}
	return errs
}

func (c Config) validateScanner() []error {
	var errs []error
	switch c.Scanner.ScanMode {
	case "", "all", "list":
	default:
		errs = append(errs, fmt.Errorf("scanner.scan_mode must be \"all\" or \"list\""))
	}
	if c.Scanner.PriorityInterleave < 0 {
		errs = append(errs, fmt.Errorf("scanner.priority_interleave must be >= 0 (0 = off), got %d", c.Scanner.PriorityInterleave))
	}
	for i, ch := range c.Scanner.Conventional {
		if err := validateConvChannel(i, ch); err != nil {
			errs = append(errs, err)
		}
	}
	// A scanner device is a voice SDR the scanner retunes channel by
	// channel: naming a control or wideband dongle would retune the CC
	// decoder's (or the channelizer's) radio out from under it (#1260).
	sdrRoles := map[string]string{}
	for _, d := range c.SDR.Devices {
		sdrRoles[strings.TrimSpace(d.Serial)] = d.Role
	}
	for i, ch := range c.Scanner.Conventional {
		dev := strings.TrimSpace(ch.Device)
		if dev == "" {
			continue
		}
		switch role := sdrRoles[dev]; role {
		case "control", "wideband":
			errs = append(errs, fmt.Errorf(
				"scanner.conventional[%d].device: %q is a role: %s SDR; a scanner channel needs a role: voice SDR",
				i, dev, role))
		}
	}
	// Two channels resolving to the same effective talkgroup ID would fold
	// into one synthetic call at the engine, which keys on (system, GroupID)
	// — reject the collision loudly instead. The effective ID is the explicit
	// talkgroup_id override, or the positional 0x80000000|index default, so
	// this also catches an override colliding with another channel's default.
	// Issue #1105.
	seen := map[uint32]int{}
	seenWB := map[uint32]string{}
	for i, ch := range c.Scanner.Conventional {
		gid := ch.TalkgroupID
		if gid == 0 {
			gid = 0x80000000 | uint32(i)
		}
		if j, dup := seen[gid]; dup {
			errs = append(errs, fmt.Errorf(
				"scanner.conventional[%d]: effective talkgroup id %d collides with scanner.conventional[%d] — set distinct talkgroup_id values",
				i, gid, j))
			continue
		}
		seen[gid] = i
	}
	// Wideband conventional channels share the engine's (system, GroupID)
	// keying with the scan list (issue #1288).
	k := 0
	for di, d := range c.WidebandDevices() {
		if d.Role != "wideband" {
			continue
		}
		for j, ch := range d.Conventional {
			gid := ch.TalkgroupID
			if gid == 0 {
				gid = WidebandConvPositionalBase | uint32(k)
			}
			k++
			if prev, dup := seen[gid]; dup {
				errs = append(errs, fmt.Errorf(
					"sdr.devices[%d].conventional[%d]: effective talkgroup id %d collides with scanner.conventional[%d] — set distinct talkgroup_id values",
					di, j, gid, prev))
				continue
			}
			if prev, dup := seenWB[gid]; dup {
				errs = append(errs, fmt.Errorf(
					"sdr.devices[%d].conventional[%d]: effective talkgroup id %d collides with %s — set distinct talkgroup_id values",
					di, j, gid, prev))
				continue
			}
			seenWB[gid] = fmt.Sprintf("sdr.devices[%d].conventional[%d]", di, j)
		}
	}
	return errs
}

// maxConvAudioGainDB bounds scanner.conventional[].audio_gain_db: past
// ±30 dB a boost only clips and a cut only mutes.
const maxConvAudioGainDB = 30.0

func validateConvChannel(i int, ch ConvChannelConfig) error {
	return validateConvChannelAt(fmt.Sprintf("scanner.conventional[%d]", i), ch)
}

// validateConvChannelAt checks one conventional channel, naming it by path
// (scanner.conventional[i], or sdr.devices[i].conventional[j] on a wideband
// dongle, issue #1288) in its errors.
func validateConvChannelAt(path string, ch ConvChannelConfig) error {
	if ch.FrequencyHz == 0 {
		return fmt.Errorf("%s: frequency_hz required", path)
	}
	switch ch.Mode {
	case "", "fm", "nfm", "am", "p25", "dmr", "nxdn", "nxdn48", "dstar", "ysf", "dpmr":
	default:
		return fmt.Errorf("%s: mode must be fm|nfm|am|p25|dmr|nxdn|nxdn48|dstar|ysf|dpmr", path)
	}
	switch ch.Mode {
	case "p25", "dmr", "nxdn", "nxdn48", "dstar", "ysf", "dpmr":
		// A digital channel carries digital voice: a sub-audible tone gate
		// and the analog FFSK/MSK data decoders have nothing to listen to.
		if ch.Tone.Mode != "" && ch.Tone.Mode != "none" {
			return fmt.Errorf("%s.tone: CTCSS/DCS gating applies to analog channels, not mode: %s", path, ch.Mode)
		}
		if len(ch.Decoders) > 0 {
			return fmt.Errorf("%s.decoders: data decoders run on analog channels, not mode: %s", path, ch.Mode)
		}
	}
	if len(ch.EncryptionKeys) > 0 {
		switch ch.Mode {
		case "nxdn", "nxdn48", "dmr", "p25":
		default:
			return fmt.Errorf("%s.encryption_keys: decryption keys apply to digital channels (mode nxdn / nxdn48 / dmr / p25), not mode: %s", path, ch.Mode)
		}
		ids := make(map[EncryptionKeyScope]bool, len(ch.EncryptionKeys))
		for j, k := range ch.EncryptionKeys {
			if err := k.Validate(); err != nil {
				return fmt.Errorf("%s.encryption_keys[%d]: %w", path, j, err)
			}
			if ids[k.Scope()] {
				return fmt.Errorf("%s.encryption_keys: duplicate %s", path, k.Scope())
			}
			ids[k.Scope()] = true
		}
	}
	if ch.Mode == "p25" {
		if nac := strings.TrimSpace(ch.NAC); nac != "" {
			t := strings.TrimPrefix(strings.TrimPrefix(nac, "0x"), "0X")
			if v, err := strconv.ParseUint(t, 16, 16); t == "" || err != nil || v > 0xFFF {
				return fmt.Errorf("%s: nac %q must be three hex digits, 000..FFF (e.g. \"293\")", path, ch.NAC)
			}
		}
		switch strings.ToLower(strings.TrimSpace(ch.P25Phase1DemodMode)) {
		case "", "c4fm", "fm", "cqpsk", "lsm", "linear":
		default:
			return fmt.Errorf("%s: p25_phase1_demod_mode %q must be c4fm|cqpsk", path, ch.P25Phase1DemodMode)
		}
	} else if strings.TrimSpace(ch.NAC) != "" || strings.TrimSpace(ch.P25Phase1DemodMode) != "" {
		return fmt.Errorf("%s: nac and p25_phase1_demod_mode apply to mode: p25 only", path)
	}
	if ch.SquelchCNDb < 0 {
		return fmt.Errorf("%s: squelch_cn_db must be ≥ 0", path)
	}
	if ch.ActivityDebounceMs < 0 {
		return fmt.Errorf("%s: activity_debounce_ms must be ≥ 0", path)
	}
	if ch.SquelchHysteresisDb < 0 {
		return fmt.Errorf("%s: squelch_hysteresis_db must be ≥ 0", path)
	}
	if ch.SquelchOpenMs < 0 || ch.SquelchOpenMs > 1000 {
		return fmt.Errorf("%s: squelch_open_ms must be 0..1000", path)
	}
	if ch.NoiseSquelch != nil {
		switch ch.Mode {
		case "", "fm", "nfm":
		default:
			return fmt.Errorf("%s: noise_squelch applies to mode fm / nfm, not mode: %s (am squelches on carrier-to-noise, digital modes on their own frames)", path, ch.Mode)
		}
	}
	if g := strings.TrimSpace(ch.Gain); g != "" && !strings.EqualFold(g, "auto") {
		if _, err := strconv.ParseFloat(strings.ReplaceAll(g, ",", "."), 64); err != nil {
			return fmt.Errorf("%s: gain %q must be \"auto\" or tenths of a dB (e.g. \"280\")", path, ch.Gain)
		}
	}
	if ch.AudioGainDB < -maxConvAudioGainDB || ch.AudioGainDB > maxConvAudioGainDB {
		return fmt.Errorf("%s: audio_gain_db %.1f must be within ±%.0f dB", path, ch.AudioGainDB, maxConvAudioGainDB)
	}
	switch ch.Tone.Mode {
	case "", "none":
	case "ctcss":
		if ch.Tone.CTCSSHz < 50 || ch.Tone.CTCSSHz > 300 {
			return fmt.Errorf("%s.tone.ctcss_hz %v outside 50..300 Hz",
				path, ch.Tone.CTCSSHz)
		}
	case "dcs":
		if len(ch.Tone.DCSCode) != 3 {
			return fmt.Errorf("%s.tone.dcs_code must be 3 octal digits", path)
		}
		for _, r := range ch.Tone.DCSCode {
			if r < '0' || r > '7' {
				return fmt.Errorf("%s.tone.dcs_code %q must be octal 0..7",
					path, ch.Tone.DCSCode)
			}
		}
		switch strings.ToLower(strings.TrimSpace(ch.Tone.DCSPolarity)) {
		case "", "normal", "n", "inverted", "i", "both":
		default:
			return fmt.Errorf("%s.tone.dcs_polarity %q must be normal|inverted|both",
				path, ch.Tone.DCSPolarity)
		}
	default:
		return fmt.Errorf("%s.tone.mode must be ctcss|dcs|none", path)
	}
	seen := map[string]bool{}
	for _, d := range ch.Decoders {
		switch d {
		case "mdc1200", "fleetsync":
		case "acars":
			// ACARS is MSK on an AM carrier: the decoder envelope-detects
			// the channel itself, and an FM channel's dBFS squelch and FM
			// voice chain are the wrong tools for an air-band data channel.
			if ch.Mode != "am" {
				return fmt.Errorf("%s.decoders: acars needs mode: am (ACARS is AM; got mode %q)", path, ch.Mode)
			}
		default:
			return fmt.Errorf("%s.decoders: %q must be mdc1200|fleetsync|acars", path, d)
		}
		if seen[d] {
			return fmt.Errorf("%s.decoders: %q listed twice", path, d)
		}
		seen[d] = true
	}
	return nil
}

func (c Config) validateBroadcast() []error {
	if err := c.Broadcast.validate(); err != nil {
		return []error{err}
	}
	return nil
}

func (c Config) validateBaseband() []error {
	var errs []error
	for i, r := range c.Baseband.Record {
		if r.Serial == "" {
			errs = append(errs, fmt.Errorf("baseband.record[%d]: serial required", i))
			continue
		}
		if r.Dir == "" {
			errs = append(errs, fmt.Errorf("baseband.record[%d]: dir required", i))
		}
		switch strings.ToLower(strings.TrimSpace(r.Tap)) {
		case "", "wideband", "ddc":
		default:
			errs = append(errs, fmt.Errorf("baseband.record[%d]: tap must be wideband|ddc", i))
		}
		if c.sdrGroupNamed(r.Serial) && r.TapDDC() {
			errs = append(errs, fmt.Errorf("baseband.record[%d]: serial %q is an sdr.groups entry; a group records its members' wideband IQ (tap: wideband), it has no single DDC stream", i, r.Serial))
		}
		switch strings.ToLower(strings.TrimSpace(r.Format)) {
		case "", "wav", "flac":
		default:
			errs = append(errs, fmt.Errorf("baseband.record[%d]: format must be wav|flac, got %q", i, r.Format))
		}
	}
	for i, r := range c.Baseband.Replay {
		if r.File == "" {
			errs = append(errs, fmt.Errorf("baseband.replay[%d]: file required", i))
			continue
		}
		switch r.Role {
		case "", "control", "voice", "auto", "dedicated":
		default:
			errs = append(errs, fmt.Errorf("baseband.replay[%d]: role must be control|voice|auto", i))
		}
	}
	if a := c.Baseband.AutoRecord; a.Enabled {
		if a.Dir == "" {
			errs = append(errs, fmt.Errorf("baseband.auto_record: dir required when enabled"))
		}
		if a.Seconds <= 0 {
			errs = append(errs, fmt.Errorf("baseband.auto_record: seconds must be a positive integer"))
		}
		// Format is validated against the siglab sample-format set inline (the
		// widely-imported config package deliberately does not import siglab).
		// Keep this list in sync with siglab.ParseSampleFormat.
		switch strings.ToLower(strings.TrimSpace(a.Format)) {
		case "", "cs16", "f32", "u8", "wav", "flac":
		default:
			errs = append(errs, fmt.Errorf("baseband.auto_record: format must be cs16|f32|u8|wav|flac, got %q", a.Format))
		}
		if a.OnConcurrentCalls < 0 {
			errs = append(errs, fmt.Errorf("baseband.auto_record: on_concurrent_calls must not be negative"))
		}
		switch strings.ToLower(strings.TrimSpace(a.Tap)) {
		case "", "wideband", "ddc":
		default:
			errs = append(errs, fmt.Errorf("baseband.auto_record: tap must be wideband|ddc, got %q", a.Tap))
		}
		if a.Decimate < 0 {
			errs = append(errs, fmt.Errorf("baseband.auto_record: decimate must not be negative"))
		}
		if a.Decimate > 1 && a.TapDDC() {
			// The ddc tap is already channelised to the pipeline rate
			// (48/144 kHz); decimating it further would break the recorded
			// channel's samples-per-symbol. Decimation is a wideband-tap lever.
			errs = append(errs, fmt.Errorf("baseband.auto_record: decimate is only valid with tap: wideband (the ddc tap is already narrowband)"))
		}
		if _, err := a.CooldownDuration(); err != nil {
			errs = append(errs, fmt.Errorf("baseband.auto_record: cooldown %q: %w", a.Cooldown, err))
		}
		// No automatic trigger set is allowed: it leaves the feature armed for
		// the manual API trigger only (still a valid, useful configuration).
	}
	if v := c.Baseband.VoiceIQDebug; v.Enabled {
		if v.Dir == "" {
			errs = append(errs, fmt.Errorf("baseband.voice_iq_debug: dir required when enabled"))
		}
		if v.MaxMB < 0 {
			errs = append(errs, fmt.Errorf("baseband.voice_iq_debug: max_mb must not be negative"))
		}
		// Container format. The per-call voice IQ is a narrowband 16-bit stream,
		// so only the 16-bit containers make sense (u8/f32 would throw away ADC
		// resolution or bloat the file). Default (empty) is cs16.
		switch strings.ToLower(strings.TrimSpace(v.Format)) {
		case "", "cs16", "wav", "flac":
		default:
			errs = append(errs, fmt.Errorf("baseband.voice_iq_debug: format must be cs16|wav|flac, got %q", v.Format))
		}
	}
	return errs
}

func (c Config) validateWeb() []error {
	for key := range c.Web.Tabs {
		if !KnownUITabs[key] {
			valid := make([]string, 0, len(KnownUITabs))
			for k := range KnownUITabs {
				valid = append(valid, k)
			}
			sort.Strings(valid)
			return []error{fmt.Errorf("web.tabs: unknown tab %q (valid: %s)", key, strings.Join(valid, ", "))}
		}
	}
	switch c.Web.IDBase {
	case "", "hex", "dec":
	default:
		return []error{fmt.Errorf("web.id_base: must be hex or dec, got %q", c.Web.IDBase)}
	}
	return nil
}

// maxDiversityCaptureSeconds bounds sdr.soapy_remote[].diversity_capture_seconds.
// Raised 120 → 1200 (10 Sep operator request): with diversity_capture_format:
// flac two 200 kS/s branches are ~1.6 MB/s total, so a 20 min pre-combine
// capture is a few hundred MB, and the branch recorder's 1 GiB per-branch cap
// still bounds high rates regardless of this ceiling.
const maxDiversityCaptureSeconds = 1200

// widebandGuardFrac reserves this fraction of the dongle's IQ band at
// each edge as a guard against alias roll-off. Channel frequencies
// outside the resulting usable interval are rejected at config load.
// Mirrors the default passed to internal/dsp/tuner.NewDDCBank.
const widebandGuardFrac = 0.05

// validateWidebandDevice checks a wideband SDR entry's centre-freq,
// strategy, and channel list. sampleRateHz may be zero — Validate has
// already accepted that as "fall back to the pool default" — in which
// case the in-band check uses sdr.DefaultSampleRateHz so a missing
// rate doesn't bypass the per-channel sanity check.
//
// Each channel must reference a system whose protocol is either:
//   - "dmr-tier2" — Tier II conventional; the channel frequency is one
//     repeater carrier.
//   - "dmr"       — Tier III trunked; the channel frequency must match
//     one of the system's control_channels (the wideband dongle is
//     hosting that CC).
func validateWidebandDevice(idx int, d DeviceConfig, sampleRateHz uint32, systems []SystemConfig) error {
	if d.Serial == "" {
		return fmt.Errorf("sdr.devices[%d]: role: wideband requires serial (the daemon binds the channel list to the device by USB serial)", idx)
	}
	if d.VoiceTaps < 0 {
		return fmt.Errorf("sdr.devices[%d]: voice_taps %d out of range; 0 disables, a positive value allocates that many virtual voice DDC taps on the dongle",
			idx, d.VoiceTaps)
	}
	if d.SignallingTaps < 0 {
		return fmt.Errorf("sdr.devices[%d]: signalling_taps %d out of range; 0 disables, a positive value allocates that many P25 Phase 2 alias-harvesting DDC taps on the dongle",
			idx, d.SignallingTaps)
	}
	if d.CenterFreqHz == 0 {
		return fmt.Errorf("sdr.devices[%d]: role: wideband requires center_freq_hz", idx)
	}
	// A group member may carry no channel: the planner tiles the group's
	// span, and a member there only for voice-grant coverage (its virtual
	// voice taps) or the stitched spectrum view has nothing to decode.
	member := strings.TrimSpace(d.Group) != ""
	switch d.TunerStrategy {
	case "", "auto", "ddc", "polyphase", "ols":
	default:
		return fmt.Errorf("sdr.devices[%d]: tuner_strategy must be auto|ddc|polyphase|ols, got %q", idx, d.TunerStrategy)
	}
	// A voice-only wideband device (voice_taps > 0, no channels) records the
	// grants a separate control SDR decodes (#1411): its engine streams the
	// dongle so the virtual voice taps have IQ, and decodes nothing itself.
	if len(d.Channels) == 0 && len(d.Conventional) == 0 && !member && d.VoiceTaps == 0 && !d.ControlHunt && len(d.ControlHunts) == 0 {
		return fmt.Errorf("sdr.devices[%d]: role: wideband requires at least one channel (channels: or conventional:), voice_taps > 0 for a voice-only device beside a separate control SDR, or a control hunt (control_hunt: true, or control_hunts:)", idx)
	}
	rate := sampleRateHz
	if rate == 0 {
		rate = 2_048_000 // sdr.DefaultSampleRateHz; avoid an import cycle by repeating it
	}
	usableHalfBand := float64(rate) * (0.5 - widebandGuardFrac)
	systemsByName := make(map[string]SystemConfig, len(systems))
	for _, s := range systems {
		systemsByName[s.Name] = s
	}
	if err := validateControlHunt(idx, d, usableHalfBand, rate, systems); err != nil {
		return err
	}
	seenFreq := make(map[uint32]int, len(d.Channels))
	for j, ch := range d.Channels {
		if ch.FrequencyHz == 0 {
			return fmt.Errorf("sdr.devices[%d].channels[%d]: frequency_hz required", idx, j)
		}
		if ch.System == "" {
			return fmt.Errorf("sdr.devices[%d].channels[%d]: system required", idx, j)
		}
		sys, ok := systemsByName[ch.System]
		if !ok {
			return fmt.Errorf("sdr.devices[%d].channels[%d]: system %q is not declared in trunking.systems", idx, j, ch.System)
		}
		switch sys.Protocol {
		case "dmr-tier2", "dmr_tier2", "dmr-t2", "dmrtier2",
			"dmr-tier1", "dmr_tier1", "dmr-t1", "dmrtier1":
			// Tier II conventional / Tier I direct-mode — channel freq is a
			// repeater or simplex carrier, no relationship to
			// system.ControlChannels required.
		case "dmr", "p25", "p25-phase2", "p25_phase2", "p25p2", "tetra", "nxdn":
			// Trunked control-channel protocols — the wideband channel
			// MUST be one of the system's declared control channels.
			// Tier III DMR's CSBK chain, P25 Phase 1's TSBK chain, P25
			// Phase 2's H-DQPSK MAC chain, NXDN's RCCH CAC chain, and
			// TETRA's MAC/CMCE chain all
			// run on a frequency the system advertises in control_channels;
			// voice grants hop elsewhere (TETRA voice follows on a
			// role: voice SDR — the wideband path multiplexes control
			// channels, not the 144 kHz TETRA voice slots).
			matched := false
			for _, cc := range sys.ControlChannels {
				if cc == ch.FrequencyHz {
					matched = true
					break
				}
			}
			if !matched {
				return fmt.Errorf(
					"sdr.devices[%d].channels[%d]: frequency_hz %d does not match any of system %q's "+
						"control_channels %v (wideband %s channels must sit on a declared control channel)",
					idx, j, ch.FrequencyHz, ch.System, sys.ControlChannels, sys.Protocol)
			}
		default:
			return fmt.Errorf(
				"sdr.devices[%d].channels[%d]: system %q has protocol %q; wideband currently supports "+
					"dmr-tier2 (Tier II conventional), dmr (Tier III trunked control channel), "+
					"p25 (Phase 1 trunked control channel), p25-phase2 (Phase 2 trunked control channel), "+
					"nxdn (trunked control channel), and tetra (trunked control channel)",
				idx, j, ch.System, sys.Protocol)
		}
		offset := float64(ch.FrequencyHz) - float64(d.CenterFreqHz)
		if offset > usableHalfBand || offset < -usableHalfBand {
			return fmt.Errorf(
				"sdr.devices[%d].channels[%d]: frequency_hz %d is %.1f kHz from center; usable band is ±%.1f kHz "+
					"(sample_rate %d Hz minus %.0f%% guard)",
				idx, j, ch.FrequencyHz, offset/1000, usableHalfBand/1000, rate, widebandGuardFrac*100)
		}
		if prev, dup := seenFreq[ch.FrequencyHz]; dup {
			return fmt.Errorf("sdr.devices[%d].channels[%d]: duplicate frequency_hz %d (also at channels[%d])", idx, j, ch.FrequencyHz, prev)
		}
		seenFreq[ch.FrequencyHz] = j
	}
	// seenConv groups the conventional entries by frequency: several may
	// share one when their tone gates tell them apart (see
	// validateSharedConvFrequency).
	seenConv := make(map[uint32][]int, len(d.Conventional))
	for j, ch := range d.Conventional {
		path := fmt.Sprintf("sdr.devices[%d].conventional[%d]", idx, j)
		if err := validateConvChannelAt(path, ch); err != nil {
			return err
		}
		// Every scan-list mode runs on a wideband tap (issue #1288): the
		// scanner's per-mode gates (P25 NAC, DMR call detector) and the
		// composer's voice chains take the tap's 48 kHz IQ as they take a
		// scanner SDR's.
		// The dongle is never retuned and its gain is shared by every tap.
		if strings.TrimSpace(ch.Gain) != "" {
			return fmt.Errorf("%s: gain does not apply on a wideband dongle (every channel shares sdr.devices[%d].gain)", path, idx)
		}
		if strings.TrimSpace(ch.Device) != "" {
			return fmt.Errorf("%s: device does not apply; the channel runs on this wideband dongle", path)
		}
		offset := float64(ch.FrequencyHz) - float64(d.CenterFreqHz)
		if offset > usableHalfBand || offset < -usableHalfBand {
			return fmt.Errorf(
				"%s: frequency_hz %d is %.1f kHz from center; usable band is ±%.1f kHz "+
					"(sample_rate %d Hz minus %.0f%% guard)",
				path, ch.FrequencyHz, offset/1000, usableHalfBand/1000, rate, widebandGuardFrac*100)
		}
		if prev, dup := seenFreq[ch.FrequencyHz]; dup {
			return fmt.Errorf("%s: frequency_hz %d is also sdr.devices[%d].channels[%d]", path, ch.FrequencyHz, idx, prev)
		}
		seenConv[ch.FrequencyHz] = append(seenConv[ch.FrequencyHz], j)
	}
	for _, ch := range d.Conventional { // config order, so the first bad group is reported
		if err := validateSharedConvFrequency(idx, d.Conventional, seenConv[ch.FrequencyHz]); err != nil {
			return err
		}
	}
	return nil
}

// validateSharedConvFrequency checks the sdr.devices[idx].conventional
// entries at indexes js, which share one frequency. Several logical channels
// may share a carrier when their CTCSS / DCS gates tell each transmission
// apart (issue #1288 §5): the engine extracts the carrier once and each
// channel's own tone gate decides which one records it. So every entry must
// have a tone gate, no two gates may open on the same transmission
// (tonecode.Overlap: the same tone, CTCSS tones the detector cannot separate,
// a DCS alias), they must agree on the mode, and at most one may run data
// decoders (they ignore the tone gate, so two would decode every burst twice).
func validateSharedConvFrequency(idx int, chans []ConvChannelConfig, js []int) error {
	if len(js) < 2 {
		return nil
	}
	path := func(j int) string { return fmt.Sprintf("sdr.devices[%d].conventional[%d]", idx, j) }
	mode := func(ch ConvChannelConfig) string {
		if m := strings.ToLower(strings.TrimSpace(ch.Mode)); m != "" {
			return m
		}
		return "fm"
	}
	for _, j := range js[1:] {
		if mode(chans[j]) != mode(chans[js[0]]) {
			return fmt.Errorf("%s: mode %q differs from conventional[%d] (%q) on the same frequency_hz %d",
				path(j), mode(chans[j]), js[0], mode(chans[js[0]]), chans[j].FrequencyHz)
		}
	}
	if m := mode(chans[js[0]]); m == "p25" {
		return validateSharedP25Frequency(path, chans, js)
	} else if isDigitalConvMode(m) {
		return fmt.Errorf("%s: frequency_hz %d is also conventional[%d]; a mode: %s channel has no tone or NAC to tell "+
			"transmissions apart, so it cannot share a frequency", path(js[1]), chans[js[1]].FrequencyHz, js[0], m)
	}
	decoders := -1
	for a, ja := range js {
		ca := chans[ja]
		ga := convToneGate(ca.Tone)
		if !ga.Toned() {
			return fmt.Errorf("%s: frequency_hz %d is also conventional[%d]; channels sharing a frequency each need a "+
				"tone (ctcss or dcs) to tell their transmissions apart, and this one has none", path(ja), ca.FrequencyHz, js[(a+1)%len(js)])
		}
		if len(ca.Decoders) > 0 {
			if decoders >= 0 {
				return fmt.Errorf("%s: decoders are also set on conventional[%d], which shares frequency_hz %d; "+
					"data decoders ignore the tone gate, so set them on one of the two", path(ja), decoders, ca.FrequencyHz)
			}
			decoders = ja
		}
		for _, jb := range js[a+1:] {
			cb := chans[jb]
			if mode(ca) != mode(cb) {
				return fmt.Errorf("%s: mode %q differs from conventional[%d] (%q) on the same frequency_hz %d",
					path(jb), mode(cb), ja, mode(ca), cb.FrequencyHz)
			}
			gb := convToneGate(cb.Tone)
			if !gb.Toned() {
				continue // reported when the loop reaches it
			}
			overlap, err := tonecode.Overlap(ga, gb)
			if err != nil {
				return fmt.Errorf("%s.tone: %w", path(jb), err)
			}
			if overlap {
				return fmt.Errorf("%s: tone %s cannot be told apart from conventional[%d]'s %s on the same frequency_hz %d "+
					"(the same tone, CTCSS tones under %.1f Hz apart, or a DCS alias such as 023N = 047I)",
					path(jb), gb, ja, ga, cb.FrequencyHz, tonecode.MinSeparableCTCSSHz)
			}
		}
	}
	return nil
}

// validateSharedP25Frequency checks mode: p25 entries sharing a frequency:
// the NAC gate tells their transmissions apart as a tone gate does an analog
// channel's (issue #1262's case: an operator's own units and another
// agency's on one frequency), so each needs a specific nac (not the F7E /
// F7F receive-any values) that no other entry uses. The caller has checked
// that every entry is mode: p25.
func validateSharedP25Frequency(path func(int) string, chans []ConvChannelConfig, js []int) error {
	seen := map[uint64]int{}
	for _, j := range js {
		ch := chans[j]
		nac, ok := convSpecificNAC(ch.NAC)
		if !ok {
			return fmt.Errorf("%s: p25 channels sharing frequency_hz %d each need their own nac (not F7E/F7F) to tell "+
				"their transmissions apart", path(j), ch.FrequencyHz)
		}
		if prev, dup := seen[nac]; dup {
			return fmt.Errorf("%s: nac %03X is also conventional[%d] on the same frequency_hz %d", path(j), nac, prev, ch.FrequencyHz)
		}
		seen[nac] = j
	}
	return nil
}

// convSpecificNAC parses a channel's nac and reports whether it names one
// system: set, valid, and not one of the receive-any values F7E / F7F.
func convSpecificNAC(s string) (uint64, bool) {
	t := strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(s), "0x"), "0X")
	if t == "" {
		return 0, false
	}
	n, err := strconv.ParseUint(t, 16, 16)
	if err != nil || n > 0xFFF || n == 0xF7E || n == 0xF7F {
		return 0, false
	}
	return n, true
}

// isDigitalConvMode reports whether a conventional mode carries digital
// voice.
func isDigitalConvMode(m string) bool {
	switch m {
	case "p25", "dmr", "nxdn", "nxdn48", "dstar", "ysf", "dpmr":
		return true
	}
	return false
}

// convToneGate is a channel's tone squelch in tonecode's terms.
func convToneGate(t ConvToneConfig) tonecode.Gate {
	return tonecode.Gate{Mode: t.Mode, CTCSSHz: t.CTCSSHz, DCSCode: t.DCSCode, DCSPolarity: t.DCSPolarity}
}

// WidebandConvPositionalBase is the positional talkgroup ID base of
// sdr.devices[].conventional channels without a talkgroup_id: the k-th such
// channel (counted across every wideband device, in config order) surfaces
// under WidebandConvPositionalBase | k. It sits above the scan list's
// 0x80000000 | index range, which manual-tune temporary channels extend past
// the configured list, so the two can never meet. Issue #1288.
const WidebandConvPositionalBase = 0x80100000

// validate checks that every enabled broadcast feed carries the fields
// its backend requires. Disabled feeds are left unchecked so operators
// can pre-stage credentials.
func (b BroadcastConfig) validate() error {
	if b.MinDurationMs < 0 {
		return errors.New("broadcast.min_duration_ms must not be negative")
	}
	for i, f := range b.Broadcastify {
		if !f.Enabled {
			continue
		}
		if f.APIKey == "" {
			return fmt.Errorf("broadcast.broadcastify[%d]: api_key required", i)
		}
		if f.SystemID == 0 {
			return fmt.Errorf("broadcast.broadcastify[%d]: system_id required", i)
		}
	}
	for i, f := range b.RdioScanner {
		if !f.Enabled {
			continue
		}
		if f.URL == "" {
			return fmt.Errorf("broadcast.rdioscanner[%d]: url required", i)
		}
		if f.APIKey == "" {
			return fmt.Errorf("broadcast.rdioscanner[%d]: api_key required", i)
		}
		if f.SystemID == 0 {
			return fmt.Errorf("broadcast.rdioscanner[%d]: system_id required", i)
		}
	}
	for i, f := range b.OpenMHz {
		if !f.Enabled {
			continue
		}
		if f.APIKey == "" {
			return fmt.Errorf("broadcast.openmhz[%d]: api_key required", i)
		}
		if f.ShortName == "" {
			return fmt.Errorf("broadcast.openmhz[%d]: short_name required", i)
		}
	}
	for i, f := range b.Icecast {
		if !f.Enabled {
			continue
		}
		if f.Host == "" {
			return fmt.Errorf("broadcast.icecast[%d]: host required", i)
		}
		if f.Port == 0 {
			return fmt.Errorf("broadcast.icecast[%d]: port required", i)
		}
		if f.Password == "" {
			return fmt.Errorf("broadcast.icecast[%d]: password required", i)
		}
	}
	for i, f := range b.Webhook {
		if !f.Enabled {
			continue
		}
		if f.URL == "" {
			return fmt.Errorf("broadcast.webhook[%d]: url required", i)
		}
	}
	for i, f := range b.GrantWebhook {
		if !f.Enabled {
			continue
		}
		if f.URL == "" {
			return fmt.Errorf("broadcast.grant_webhook[%d]: url required", i)
		}
	}
	return nil
}

// parseDurationFlexible accepts a Go duration string. Wrapped here so
// the dependency lives in one place and tests can lean on it.
func parseDurationFlexible(s string) (time.Duration, error) {
	return time.ParseDuration(s)
}

// decodeHexKey parses a hex-encoded encryption key. Surrounding and
// internal whitespace plus an optional "0x"/"0X" prefix are stripped
// so operators can paste keys in whatever form their radio-programming
// software displays them.
func decodeHexKey(s string) ([]byte, error) {
	clean := strings.Map(func(r rune) rune {
		switch r {
		case ' ', '\t', '\n', '\r':
			return -1
		default:
			return r
		}
	}, s)
	clean = strings.TrimPrefix(clean, "0x")
	clean = strings.TrimPrefix(clean, "0X")
	if clean == "" {
		return nil, errors.New("key is empty")
	}
	b, err := hex.DecodeString(clean)
	if err != nil {
		return nil, fmt.Errorf("key is not valid hex: %w", err)
	}
	return b, nil
}

// EncryptionKeyLengths returns the key sizes (bytes) the decoders accept
// for a normalised algorithm name: DES-OFB 8, TDES 16 (two-key) or 24,
// AES 16 (AES-128) or 32 (AES-256). The RC4 family is left unconstrained
// here (DMR Enhanced Privacy and P25 ADP both use 40-bit keys, but the
// voice chains check the exact length against the header they decode).
func EncryptionKeyLengths(alg string) []int {
	switch alg {
	case "des":
		return []int{8}
	case "tdes":
		return []int{16, 24}
	case "aes":
		return []int{16, 32}
	case "scrambler":
		return []int{2}
	}
	return nil
}

func joinInts(v []int) string {
	parts := make([]string, len(v))
	for i, x := range v {
		parts[i] = strconv.Itoa(x)
	}
	return strings.Join(parts, " or ")
}

func scale(v []int, k int) []int {
	out := make([]int, len(v))
	for i, x := range v {
		out[i] = x * k
	}
	return out
}

// validateDeviceSampleRate checks a per-device sample_rate override (issue
// #1260, extended to control and wideband SDRs by #1411). It is accepted only
// where every reader of the device's IQ is built from the rate the pool
// programmed on that device (PoolEntry.SampleRateHz):
//   - a role: voice SDR that a scanner.conventional channel names with
//     `device:` — the scanner's alone, never serving trunking grants;
//   - an SDR pinned to a single-channel decoder (#1316);
//   - a role: control SDR — the control-channel hunter and decoder, their
//     DC-avoid offset, same-carrier voice taps and recorders all read it;
//   - a standalone role: wideband SDR — its engine, channel plan, virtual
//     voice and signalling taps and recorders all read it.
//
// Everywhere else it is rejected rather than half-honoured, because a
// silently mismatched rate decodes nothing: a shared voice SDR (the voice pool
// and composer assume sdr.sample_rate), role: auto (it may become a voice
// SDR), and an sdr.groups member (the group planner tiles every member at
// sdr.sample_rate).
func validateDeviceSampleRate(i int, d DeviceConfig, c Config) error {
	if d.SampleRate == 0 {
		return nil
	}
	if d.SampleRate < 200_000 || d.SampleRate > 20_000_000 {
		return fmt.Errorf("sdr.devices[%d]: sample_rate %d outside 200 kHz..20 MHz", i, d.SampleRate)
	}
	if c.SDR.InputSampleRate != 0 {
		return fmt.Errorf("sdr.devices[%d]: sample_rate cannot be combined with sdr.input_sample_rate (the pre-decimation stage assumes one shared rate)", i)
	}
	// A dongle pinned to a single-channel decoder (aprs / ais / dsc / adsb /
	// paging / m17 / mdc1200 / fleetsync / lora) is that decoder's for the
	// daemon's lifetime and nothing else reads its rate (#1316): the decoder
	// is built for the rate the pool reports for the device, so it may run
	// at its own sample_rate whatever its role. A 240 kS/s dongle dedicated
	// to APRS admits a tenth of the noise bandwidth of one at 2.4 MS/s and
	// costs a tenth of the CPU. ADS-B needs at least 2 MS/s (the PPM slicer
	// resamples anything faster), which its receiver enforces at start-up.
	if d.Serial != "" && c.SingleChannelDecoderSerials()[d.Serial] {
		return nil
	}
	switch d.Role {
	case "control":
		return nil
	case "wideband":
		if strings.TrimSpace(d.Group) != "" {
			return fmt.Errorf("sdr.devices[%d]: sample_rate cannot be set on an sdr.groups member (group %q): the group planner tiles every member at sdr.sample_rate", i, d.Group)
		}
		return nil
	}
	if d.Role != "voice" {
		return fmt.Errorf("sdr.devices[%d]: sample_rate is supported only on a role: control SDR, a role: wideband SDR, a role: voice SDR used by scanner.conventional channels (`device:`) or an SDR pinned to a single-channel decoder (aprs/ais/dsc/adsb/paging/m17/mdc1200/fleetsync/lora channels naming serial %q); role %q shares sdr.sample_rate", i, d.Serial, d.Role)
	}
	if d.Serial != "" {
		for _, ch := range c.Scanner.Conventional {
			if strings.TrimSpace(ch.Device) == d.Serial {
				return nil
			}
		}
	}
	return fmt.Errorf("sdr.devices[%d]: sample_rate needs a scanner.conventional channel that names this SDR with `device: %q` (or a single-channel decoder section pinned to it) — a voice SDR shared with trunking must run at sdr.sample_rate", i, d.Serial)
}

// validateDedicatedRole rejects an explicit `role: dedicated` on an SDR no
// single-channel decoder section pins (#1316): the role exists so the pool
// never hands a decoder's dongle to another consumer, and a dedicated dongle
// nobody decodes on would sit idle for the daemon's lifetime, which is
// almost certainly a typo in the decoder section's serial.
func validateDedicatedRole(path, serial, role string, c Config) error {
	if role != "dedicated" {
		return nil
	}
	if serial == "" {
		return fmt.Errorf("%s: role: dedicated needs a serial so a decoder section can name it", path)
	}
	if !c.SingleChannelDecoderSerials()[strings.TrimSpace(serial)] {
		return fmt.Errorf("%s: role: dedicated but no aprs/ais/dsc/adsb/paging/m17/mdc1200/fleetsync/lora channel names serial %q — the dongle would never be used; pin a decoder to it or pick another role", path, serial)
	}
	return nil
}

// validateControlHunt checks a wideband device's control_hunt (#1412): one
// retunable tap walking a P25 system's control channels. Every candidate must
// fit the device's IQ window (the tap is retuned digitally, never the SDR), and
// the system must not also have a fixed tap here — the hunt owns its control
// channels.
func validateControlHunt(idx int, d DeviceConfig, usableHalfBand float64, rate uint32, systems []SystemConfig) error {
	if len(d.ControlHunts) > 0 {
		if d.ControlHunt || d.ControlSystem != "" || d.ControlDwellMs != 0 {
			return fmt.Errorf("sdr.devices[%d]: control_hunts is mutually exclusive with control_hunt / control_system / control_dwell_ms", idx)
		}
		if strings.TrimSpace(d.Group) != "" {
			return fmt.Errorf("sdr.devices[%d]: control_hunts cannot be used on an sdr.groups member", idx)
		}
		if d.TunerStrategy == "polyphase" {
			return fmt.Errorf("sdr.devices[%d]: control_hunts needs tuner_strategy auto, ddc or ols (it retunes one tap per hunt), not polyphase", idx)
		}
		seen := make(map[string]bool, len(d.ControlHunts))
		for j, h := range d.ControlHunts {
			name := strings.TrimSpace(h.System)
			if name == "" {
				return fmt.Errorf("sdr.devices[%d].control_hunts[%d]: system is required", idx, j)
			}
			if seen[name] {
				return fmt.Errorf("sdr.devices[%d].control_hunts[%d]: system %q is listed more than once", idx, j, name)
			}
			seen[name] = true
			if h.DwellMs < 0 {
				return fmt.Errorf("sdr.devices[%d].control_hunts[%d].dwell_ms must be >= 0 (0 = 5000)", idx, j)
			}
			if err := validateOneControlHunt(idx, fmt.Sprintf("control_hunts[%d]", j), name, d.CenterFreqHz, usableHalfBand, rate, systems, d.Channels); err != nil {
				return err
			}
		}
		return validateControlHuntFrequencies(idx, d, systems)
	}
	if !d.ControlHunt {
		if d.ControlSystem != "" || d.ControlDwellMs != 0 {
			return fmt.Errorf("sdr.devices[%d]: control_system / control_dwell_ms need control_hunt: true", idx)
		}
		return nil
	}
	if strings.TrimSpace(d.Group) != "" {
		return fmt.Errorf("sdr.devices[%d]: control_hunt cannot be used on an sdr.groups member", idx)
	}
	if d.TunerStrategy == "polyphase" {
		return fmt.Errorf("sdr.devices[%d]: control_hunt needs tuner_strategy auto, ddc or ols (it retunes one tap), not polyphase", idx)
	}
	if d.ControlDwellMs < 0 {
		return fmt.Errorf("sdr.devices[%d]: control_dwell_ms must be >= 0 (0 = 5000)", idx)
	}
	name := strings.TrimSpace(d.ControlSystem)
	if name == "" {
		if len(systems) != 1 {
			return fmt.Errorf("sdr.devices[%d]: control_hunt needs control_system when trunking.systems has %d entries", idx, len(systems))
		}
		name = systems[0].Name
	}
	var sys *SystemConfig
	for i := range systems {
		if systems[i].Name == name {
			sys = &systems[i]
			break
		}
	}
	if sys == nil {
		return fmt.Errorf("sdr.devices[%d]: control_system %q is not declared in trunking.systems", idx, name)
	}
	switch sys.Protocol {
	case "p25", "p25-phase2", "p25_phase2", "p25p2":
	default:
		return fmt.Errorf("sdr.devices[%d]: control_hunt supports P25 Phase 1 / Phase 2 systems; %q is %q", idx, name, sys.Protocol)
	}
	if len(sys.ControlChannels) == 0 {
		return fmt.Errorf("sdr.devices[%d]: control_hunt system %q has no control_channels", idx, name)
	}
	for _, cc := range sys.ControlChannels {
		off := math.Abs(float64(cc) - float64(d.CenterFreqHz))
		if off > usableHalfBand {
			return fmt.Errorf("sdr.devices[%d]: control_hunt candidate %d Hz of %q is %.1f kHz from center_freq_hz, outside this device's usable ±%.1f kHz at %d S/s",
				idx, cc, name, off/1000, usableHalfBand/1000, rate)
		}
	}
	for j, ch := range d.Channels {
		if ch.System == name {
			return fmt.Errorf("sdr.devices[%d].channels[%d]: %q is hunted by control_hunt on this device; remove its fixed channel", idx, j, name)
		}
	}
	return nil
}

// validateOneControlHunt checks one per-system hunt entry on a multi-hunt
// wideband device. label names the entry (control_hunts[j]) for errors.
func validateOneControlHunt(idx int, label, name string, centerHz uint32, usableHalfBand float64, rate uint32, systems []SystemConfig, channels []DeviceChannelConfig) error {
	var sys *SystemConfig
	for i := range systems {
		if systems[i].Name == name {
			sys = &systems[i]
			break
		}
	}
	if sys == nil {
		return fmt.Errorf("sdr.devices[%d]: %s %q is not declared in trunking.systems", idx, label, name)
	}
	switch sys.Protocol {
	case "p25", "p25-phase2", "p25_phase2", "p25p2":
	default:
		return fmt.Errorf("sdr.devices[%d]: %s supports P25 Phase 1 / Phase 2 systems; %q is %q", idx, label, name, sys.Protocol)
	}
	if len(sys.ControlChannels) == 0 {
		return fmt.Errorf("sdr.devices[%d]: %s %q has no control_channels", idx, label, name)
	}
	for _, cc := range sys.ControlChannels {
		off := math.Abs(float64(cc) - float64(centerHz))
		if off > usableHalfBand {
			return fmt.Errorf("sdr.devices[%d]: %s candidate %d Hz of %q is %.1f kHz from center_freq_hz, outside this device's usable ±%.1f kHz at %d S/s",
				idx, label, cc, name, off/1000, usableHalfBand/1000, rate)
		}
	}
	for j, ch := range channels {
		if ch.System == name {
			return fmt.Errorf("sdr.devices[%d].channels[%d]: %q is hunted by control_hunt/control_hunts on this device; remove its fixed channel", idx, j, name)
		}
	}
	return nil
}

// validateControlHuntFrequencies rejects a carrier that two control taps of
// one device would share. A P25 control tap parks on any control channel that
// decodes at its frequency and files what it hears under its own system, so a
// frequency two hunted systems both list, or one a hunted system shares with
// another system's fixed tap, would publish one site's grants under two names.
// Every entry has passed validateOneControlHunt, so each system exists.
func validateControlHuntFrequencies(idx int, d DeviceConfig, systems []SystemConfig) error {
	owner := make(map[uint32]string)
	for _, h := range d.ControlHunts {
		name := strings.TrimSpace(h.System)
		for i := range systems {
			if systems[i].Name != name {
				continue
			}
			for _, cc := range systems[i].ControlChannels {
				if other, taken := owner[cc]; taken && other != name {
					return fmt.Errorf("sdr.devices[%d]: control_hunts: %d Hz is a control channel of both %q and %q; two hunt taps on one carrier cannot tell the systems apart — remove it from one system's control_channels", idx, cc, other, name)
				}
				owner[cc] = name
			}
			break
		}
	}
	for j, ch := range d.Channels {
		if name, taken := owner[ch.FrequencyHz]; taken {
			return fmt.Errorf("sdr.devices[%d].channels[%d]: %d Hz is a control_hunts candidate of %q; a fixed tap for %q on the same carrier would decode it under both names", idx, j, ch.FrequencyHz, name, ch.System)
		}
	}
	return nil
}

// planSampleRate is the rate a network source runs at: its sdr.devices plan's
// own sample_rate when it has one (#1404), else sdr.sample_rate.
func (c Config) planSampleRate(serial string) uint32 {
	if key := SerialKey(serial); key != "" {
		for _, d := range c.SDR.Devices {
			if SerialKey(d.Serial) == key && d.SampleRate != 0 {
				return d.SampleRate
			}
		}
	}
	return c.SDR.SampleRate
}

// validateGainElements checks sdr.devices[i].gain_elements (issue #1431):
// stage names are not blank and values are 0-15, the tuner's step range on
// the radios that have per-stage gain. Which names a radio accepts is the
// driver's business (an Airspy takes LNA / MIX / VGA and rejects others at
// open with a warning); validation only rules out what no radio takes.
func validateGainElements(i int, elements map[string]int) error {
	names := make([]string, 0, len(elements))
	for name := range elements {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if strings.TrimSpace(name) == "" {
			return fmt.Errorf("sdr.devices[%d].gain_elements: a stage name is empty", i)
		}
		if v := elements[name]; v < 0 || v > 15 {
			return fmt.Errorf("sdr.devices[%d].gain_elements.%s: %d is outside 0-15", i, name, v)
		}
	}
	return nil
}

// motorolaBandPlanIsCustom reports whether a motorola_band_plan value selects
// the operator-supplied VHF/UHF (OBT) custom plan. It mirrors
// motorola.IsCustomBandPlan; the alias set is duplicated here (rather than
// importing the radio package into config) the same way the DMR / NXDN band
// plan math is duplicated between config validation and the radio packages.
func motorolaBandPlanIsCustom(s string) bool {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "custom", "obt", "400", "400_custom", "vhf", "uhf", "vhf_uhf", "vhfuhf", "vhf/uhf":
		return true
	}
	return false
}
