package espsdr

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"math/bits"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/serialport"
)

// DriverName is the sdr.Driver name registered with the pool.
const DriverName = "espsdr"

// Spec names one board.
type Spec struct {
	// Port is the board's serial port: /dev/ttyACM0, /dev/cu.usbmodem1101,
	// COM5.
	Port string
	// Host is instead the network address of an ESP32-S31 running the
	// esp32s31-stream firmware: an IPv4 address with an optional HTTP port
	// (192.168.1.50, 192.168.1.50:8080), or "http://" and a host name
	// (http://esp-sdr.local). Only one of Port and Host is set.
	Host string
	// BoardRate pins the rate an ESP32-S31 streams at (4, 8, 16, 20 or
	// 40 MS/s); the delivered rate is then any whole fraction of it,
	// filtered and decimated on the host. 0 follows the rate asked for.
	BoardRate uint32
	// Serial is the pool serial; empty derives one from Port.
	Serial string
	// Role is the pool role hint.
	Role string
	// Baud is the UART rate for a board behind a USB-UART bridge; 0 is
	// DefaultBaud. A native USB port ignores it.
	Baud int
	// Reset is what to do with the control lines on open; "" is ResetAuto.
	Reset Reset
	// BurstSamples is each capture's length; 0 is the largest power of two
	// the board takes (8192 on most chips), so that power-of-two FFT frames
	// never straddle two bursts.
	BurstSamples int
	// Bits is the precision per I/Q component, 8 (CAP16) or 10 (CAP20); 0
	// takes 10 when the board offers it.
	Bits int
	// BandwidthMHz pins the analog bandwidth; 0 sets the narrowest the
	// board offers at or above the sample rate.
	BandwidthMHz int
	// AllowOldFirmware opens a board whose firmware predates MinimumBuild
	// (for probing it); without it such a board is refused.
	AllowOldFirmware bool
	// BurstSpectraOnly keeps the board's on-chip spectra unused, so a
	// spectrum is always computed from IQ bursts (sdr.esp_sdr spectrum:
	// bursts).
	BurstSpectraOnly bool
	// PPM is the board crystal's error, applied at open; unlike SetPPM it
	// takes a fraction (a board measured at -1.07 ppm).
	PPM float64
	// GPIO drives the burst firmware's spare outputs at open (an antenna
	// switch), in order. A board that resets when its port opens comes
	// up with every pin at Z, so these are sent on every open.
	GPIO []sdr.GPIOPin
	// DCCorrection, when set, switches an ESP32-S31's analog DC
	// calibration on or off (the board's default is on; it runs only under
	// a manual gain). nil leaves the board's setting.
	DCCorrection *bool
}

// Driver implements sdr.Driver over configured boards.
type Driver struct {
	specs []Spec
	log   *slog.Logger
	open  func(Spec, *slog.Logger) (*Device, error)
}

// New builds a Driver over the given boards.
func New(specs []Spec, log *slog.Logger) *Driver {
	if log == nil {
		log = slog.Default()
	}
	return &Driver{specs: specs, log: log, open: Open}
}

// WithOpener has the driver open its boards through open instead of Open: a
// caller's own seam (a test board) for every board the pool opens.
func (d *Driver) WithOpener(open func(Spec, *slog.Logger) (*Device, error)) *Driver {
	if open != nil {
		d.open = open
	}
	return d
}

// Name implements sdr.Driver.
func (d *Driver) Name() string { return DriverName }

// Enumerate lists every configured board without opening it; Open reports
// errors.
func (d *Driver) Enumerate() ([]sdr.Info, error) {
	out := make([]sdr.Info, 0, len(d.specs))
	for i, s := range d.specs {
		switch {
		case s.Host != "":
			out = append(out, sdr.Info{Driver: DriverName, Index: i, Serial: serialFor(s), Product: "ESP32-S31 (Ethernet)"})
		case s.Port != "":
			out = append(out, sdr.Info{Driver: DriverName, Index: i, Serial: serialFor(s), Product: "ESP-SDR board"})
		}
	}
	return out, nil
}

// Open implements sdr.Driver.
func (d *Driver) Open(idx int) (sdr.Device, error) {
	if idx < 0 || idx >= len(d.specs) {
		return nil, fmt.Errorf("espsdr: index %d out of range", idx)
	}
	if d.specs[idx].Host != "" {
		nd, err := OpenNet(d.specs[idx], d.log)
		if err != nil {
			return nil, err
		}
		return nd, nil
	}
	return d.open(d.specs[idx], d.log)
}

func serialFor(s Spec) string {
	if s.Serial != "" {
		return s.Serial
	}
	if s.Host != "" {
		return s31Serial(s.Host)
	}
	return "espsdr:" + filepath.Base(s.Port)
}

// Device is an open board. It implements sdr.Device, sdr.FreqRanger and
// sdr.StreamEnder. At one of the chip's burst rates its StreamIQ delivers
// one burst per chunk (and it is an sdr.BurstDevice); at a stream rate
// (StreamRates, an ESP32-S3 on native USB) it delivers continuous IQ.
type Device struct {
	spec  Spec
	log   *slog.Logger
	info  sdr.Info
	board Board

	mu     sync.Mutex // the conversation with the board
	port   Port
	c      *client
	closed bool

	rate     uint32
	rateCode int
	bits     int
	samples  int
	bwMHz    int // last BANDWIDTH sent; -1 none
	warnedBW bool

	centerHz uint64
	outside  bool // tuned outside the chip's expected reception (warned)
	tuned    bool
	tunedMHz int     // last FREQ sent; 0 none
	cycles   float64 // residual mix, cycles per sample
	ppm      float64
	gain     int // manual index, or -1 for the AGC

	// streamMode is set at a stream rate: StreamIQ runs IQS, not bursts.
	streamMode atomic.Bool
	// fofs is the PLL offset in kHz last sent with FOFS (ESP32-S3 only);
	// fofsKnown is false until it has been sent once, since the firmware
	// keeps it from an earlier program until the chip restarts.
	fofs      int
	fofsKnown bool
	spurNote  string // the last spur warning given

	// The continuous stream (iqstream_run.go): its session under mu, its
	// counters atomic.
	iqsSess                             *iqsSession
	iqsSamples, iqsLost, iqsGaps        atomic.Uint64
	iqsHostDropped, iqsCRC, iqsRestarts atomic.Uint64
	iqsGain                             atomic.Uint32

	// changed is closed, and replaced, by every setting that changes what
	// a burst holds (under mu), so a burst captured before the change is
	// never delivered after it.
	changed    chan struct{}
	streaming  atomic.Bool
	stopStream context.CancelFunc
	streamDone chan struct{}
	streamErr  atomic.Pointer[error]

	bursts, damagedBursts atomic.Uint64
	lastClip              atomic.Uint64 // math.Float64bits

	// gpio is the firmware's spare outputs as last read or set (GPIO?);
	// nil when it has none. Under mu.
	gpio []sdr.GPIOPin
	// frameGain is the gain index the last stream or on-chip spectrum
	// frame carried (bits 20-27 of its first sample word: what the AGC
	// chose), plus one; 0 until a frame has arrived.
	frameGain atomic.Uint32

	// On-chip spectra (spectrum_stream.go), under mu.
	specInfo *SpectrumInfo // SPECINFO? reply; nil until asked
	specSess *specSession  // the spectrum stream; nil none
	// broken is set when the line to the board could not be brought back
	// to a known state after a spectrum run: the board must be reopened.
	broken error
}

// Open connects to the board in spec, checks its firmware, and sets it to
// its default rate under the AGC.
func Open(spec Spec, log *slog.Logger) (*Device, error) {
	if spec.Port == "" {
		return nil, errors.New("espsdr: no serial port given")
	}
	if log == nil {
		log = slog.Default()
	}
	logf := func(f string, a ...any) { log.Warn(fmt.Sprintf(f, a...)) }
	port, c, board, err := connect(spec.Port, spec.Baud, spec.Reset, defaultTiming, logf)
	if err != nil {
		return nil, err
	}
	d, err := openOn(port, c, board, spec, log)
	if err != nil {
		_ = port.Close()
		return nil, err
	}
	return d, nil
}

// OpenPort is Open over a connection the caller already holds: a serial
// port opened some other way, or a test board. It sends no reset and tries
// no other baud rate; the board must already answer SYNC. Close closes the
// connection.
func OpenPort(p Port, spec Spec, log *slog.Logger) (*Device, error) {
	if p == nil {
		return nil, errors.New("espsdr: no connection given")
	}
	if log == nil {
		log = slog.Default()
	}
	logf := func(f string, a ...any) { log.Warn(fmt.Sprintf(f, a...)) }
	c := newClient(p)
	if err := start(p, c, ResetNone, defaultTiming, logf); err != nil {
		return nil, fmt.Errorf("espsdr: %s: the board did not answer: %w", spec.Port, err)
	}
	board, err := negotiate(c)
	if err != nil {
		return nil, err
	}
	board.Port, board.Reset, board.Baud = spec.Port, ResetNone, spec.Baud
	return openOn(p, c, board, spec, log)
}

func openOn(port Port, c *client, board Board, spec Spec, log *slog.Logger) (*Device, error) {
	if ok, why := board.FirmwareCurrent(); !ok && !spec.AllowOldFirmware {
		return nil, fmt.Errorf("espsdr: %s on %s: %s; this driver needs a build from %s or later (capture defects were fixed up to then): update it with the ESP-SDR browser installer",
			board.Identity.Chip(), board.Port, why, MinimumBuild.Format(time.DateOnly))
	}
	d := &Device{spec: spec, log: log, board: board, port: port, c: c, bwMHz: -1, gain: board.Gain.Index, changed: make(chan struct{}),
		ppm: spec.PPM, fofsKnown: board.Identity.Family != "S3"}
	if !board.Caps.Has("GAIN") {
		d.gain = -1
	}
	l := board.Limits
	switch {
	case spec.Bits != 0 && !l.HasBits(spec.Bits):
		return nil, fmt.Errorf("espsdr: %s captures at %v bits, not %d", board.Identity.Chip(), l.Bits, spec.Bits)
	case spec.Bits != 0:
		d.bits = spec.Bits
	case l.HasBits(10):
		d.bits = 10
	default:
		d.bits = 8
	}
	switch n := spec.BurstSamples; {
	case n == 0:
		d.samples = 1 << (bits.Len(uint(board.Identity.MaxSamples)) - 1)
	case n < MinBurstSamples || n > board.Identity.MaxSamples:
		return nil, fmt.Errorf("espsdr: burst of %d samples: %s takes %d to %d", n, board.Identity.Chip(), MinBurstSamples, board.Identity.MaxSamples)
	default:
		d.samples = n
	}
	if board.Caps.Has("GPIO") {
		if err := d.readGPIOLocked(); err != nil {
			if len(spec.GPIO) > 0 {
				return nil, err
			}
			log.Warn("espsdr: cannot read the board's GPIO pins; carrying on", "port", board.Port, "err", err)
		}
	}
	if err := d.applyGPIOLocked(spec.GPIO); err != nil {
		return nil, err
	}
	d.info = sdr.Info{
		Driver:    DriverName,
		Serial:    serialFor(spec),
		Product:   board.Identity.Chip() + " ESP-SDR (" + d.transportName() + ")",
		TunerName: board.Identity.Chip(),
		Gains:     gainLadder(l),
	}
	if err := d.SetSampleRate(DefaultRate(l.Rates)); err != nil {
		return nil, err
	}
	return d, nil
}

func (d *Device) transportName() string {
	if d.board.HasTransport {
		return d.board.Transport.String()
	}
	return d.board.PortKind.String()
}

// gainLadder lists the manual gain indices in tenths, the unit SetGain takes
// (index 40 is 400).
func gainLadder(l Limits) []int {
	if l.GainStep <= 0 {
		return nil
	}
	var out []int
	for g := l.GainMin; g <= l.GainMax; g += l.GainStep {
		out = append(out, g*10)
	}
	return out
}

// DefaultRate is the rate a board starts at: the lowest of its rates at or
// above 16 MS/s (16 on the chips that have it, 20 on the C5, C61 and S31),
// else its highest. Lower rates drop samples without a filter on most chips.
func DefaultRate(rates []uint32) uint32 {
	var best, top uint32
	for _, r := range rates {
		top = max(top, r)
		if r >= 16_000_000 && (best == 0 || r < best) {
			best = r
		}
	}
	if best == 0 {
		return top
	}
	return best
}

// Board is what the board reported when it was opened.
func (d *Device) Board() Board { return d.board }

// BurstSamples is the length of each burst StreamIQ delivers: 0 at a
// stream rate, where the IQ is continuous (sdr.IsBurstDevice).
func (d *Device) BurstSamples() int {
	if d.streamMode.Load() {
		return 0
	}
	return d.samples
}

// CanStream reports whether the board sends continuous IQ on this
// connection: an ESP32-S3 on its native USB port.
func (d *Device) CanStream() bool { return streamCapable(d.board) }

// Streaming reports whether the board is set to a stream rate.
func (d *Device) Streaming() bool { return d.streamMode.Load() }

// Bits is the precision per I/Q component of the captures.
func (d *Device) Bits() int { return d.bits }

// Stats counts bursts delivered and transfers that arrived damaged (each
// recovered by resynchronizing and capturing again).
func (d *Device) Stats() (bursts, damaged uint64) {
	return d.bursts.Load(), d.damagedBursts.Load()
}

// LastClipFraction is the share of the last burst's samples at the
// converter's rail.
func (d *Device) LastClipFraction() float64 {
	return math.Float64frombits(d.lastClip.Load())
}

// Info implements sdr.Device.
func (d *Device) Info() sdr.Info { return d.info }

// FreqRange implements sdr.FreqRanger: the frequencies FREQ accepts, cut at
// what a uint32 holds. The radio receives over a much narrower range (about
// 1.85–2.95 GHz depending on the chip); accepting a frequency does not mean
// receiving there.
func (d *Device) FreqRange() (minHz, maxHz uint32) {
	lo, hi := d.FreqRangeHz()
	return uint32(min(lo, sdr.MaxNarrowTuneHz)), uint32(min(hi, sdr.MaxNarrowTuneHz))
}

// FreqRangeHz is the range the firmware accepts tuning commands for
// (sdr.WideFreqRanger), not where the chip receives: see ExpectedReception.
func (d *Device) FreqRangeHz() (minHz, maxHz uint64) {
	return uint64(d.board.RangeLoMHz) * 1e6, uint64(d.board.RangeHiMHz) * 1e6
}

// ActualSampleRate is the rate set, which the firmware runs exactly.
func (d *Device) ActualSampleRate() (uint32, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.rate, nil
}

// SetSampleRate implements sdr.Device. The burst rates are the ones the
// board lists (LIMITS?); an ESP32-S3 on native USB also takes the stream
// rates (StreamRates: 15.625 to 250 kS/s), which switch StreamIQ to the
// continuous stream. The analog bandwidth follows the rate the board
// samples at (16 MS/s under the stream). Switching between bursts and the
// stream while StreamIQ runs is refused.
func (d *Device) SetSampleRate(hz uint32) error {
	l := d.board.Limits
	stream := false
	code, _ := RateCode(hz)
	switch {
	case l.HasRate(hz):
	case isStreamRate(hz) && d.CanStream():
		stream, code = true, streamRingCode
	case isStreamRate(hz) && d.board.Identity.Family == "S3":
		return fmt.Errorf("espsdr: %s streams continuous IQ (%s) only over its native USB port, and this one is %s", d.board.Identity.Chip(), formatRate(hz), d.transportName())
	default:
		also := ""
		if d.CanStream() {
			also = "; it streams continuous IQ at " + formatRates(StreamRates())
		}
		return fmt.Errorf("espsdr: %s has no %s sample rate; it captures at %s%s", d.board.Identity.Chip(), formatRate(hz), formatRates(l.Rates), also)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.usable(); err != nil {
		return err
	}
	if d.streaming.Load() && stream != d.streamMode.Load() {
		return errors.New("espsdr: switching between bursts and the continuous stream needs the stream stopped first")
	}
	if err := d.haltWireLocked(); err != nil {
		return err
	}
	defer d.resumeWireLocked()
	d.rate, d.rateCode = hz, code
	d.streamMode.Store(stream)
	if err := d.applyBandwidthLocked(); err != nil {
		return err
	}
	if d.tuned {
		if err := d.tuneLocked(d.centerHz); err != nil {
			return err
		}
	}
	d.settingChanged()
	return nil
}

// bandwidthFor is the BANDWIDTH value for a rate: the narrowest the board
// offers at or above the rate in MHz, or 0 (the widest) when the rate is
// above them all. 0 is also what is sent when spec pins nothing and the
// board has no characterized bandwidth (then nothing is sent at all).
func bandwidthFor(l Limits, rate uint32) int {
	need := int((uint64(rate) + 999_999) / 1_000_000)
	if need > l.BandwidthMax {
		return 0
	}
	b := l.BandwidthMin
	if need > b {
		steps := (need - b + l.BandwidthStep - 1) / l.BandwidthStep
		b += steps * l.BandwidthStep
	}
	if b > l.BandwidthMax {
		return 0
	}
	return b
}

func (d *Device) applyBandwidthLocked() error {
	l := d.board.Limits
	if !l.HasBandwidth {
		d.warnAliasing(0)
		return nil
	}
	bw := d.spec.BandwidthMHz
	if bw == 0 {
		bw = bandwidthFor(l, d.ringRate())
	}
	if bw != d.bwMHz {
		if err := d.c.expect(fmt.Sprintf("BANDWIDTH %d", bw), "OK"); err != nil {
			return fmt.Errorf("espsdr: set analog bandwidth %d MHz: %w", bw, err)
		}
		d.bwMHz = bw
	}
	d.warnAliasing(bw)
	return nil
}

// warnAliasing says once when the rate is below about 16 MS/s, or below the
// analog bandwidth: on most chips a reduced rate keeps every n-th sample with
// no digital filter, so whatever the analog filter passes outside ±rate/2
// folds into the band.
func (d *Device) warnAliasing(bwMHz int) {
	if d.warnedBW || d.streamMode.Load() {
		// The stream's own filter decimates the 16 MS/s ring.
		return
	}
	wide := bwMHz == 0 || uint64(bwMHz)*1_000_000 > uint64(d.rate)
	if d.rate >= 16_000_000 && !wide {
		return
	}
	if d.rate >= 80_000_000 {
		return
	}
	d.warnedBW = true
	filter := "the widest analog filter"
	if bwMHz > 0 {
		filter = fmt.Sprintf("a %d MHz analog filter", bwMHz)
	}
	d.log.Warn(fmt.Sprintf("espsdr: %s at %s behind %s: signals the filter passes outside ±%s fold into the band (the firmware drops samples without a digital filter on most chips)",
		d.board.Identity.Chip(), formatRate(d.rate), filter, formatRate(d.rate/2)))
}

// ringRate is the rate the board samples at: the burst rate, or the 16 MS/s
// ring the stream decimates.
func (d *Device) ringRate() uint32 {
	if d.streamMode.Load() {
		return streamRingHz
	}
	return d.rate
}

// SetCenterFreq implements sdr.Device. The board tunes in whole megahertz
// (and, under the stream, a kilohertz offset); the remainder, and the
// crystal error SetPPM names, are taken out by a mix on the host. Accepting
// a frequency does not mean the radio receives there.
func (d *Device) SetCenterFreq(hz uint32) error { return d.SetCenterFreqHz(uint64(hz)) }

// SetCenterFreqHz tunes to hz anywhere in the firmware's accepted range,
// 100 to 6000 MHz on the stock firmware (sdr.WideTuner): the ESP32-C5's
// 5 GHz band is above what SetCenterFreq can carry. Accepted is not
// received: outside the chip's expected reception it tunes all the same and
// logs a warning once each time the tuning leaves that range.
func (d *Device) SetCenterFreqHz(hz uint64) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.usable(); err != nil {
		return err
	}
	if err := d.haltWireLocked(); err != nil {
		return err
	}
	defer d.resumeWireLocked()
	if err := d.tuneLocked(hz); err != nil {
		return err
	}
	d.settingChanged()
	return nil
}

// tuning works out the FREQ value and the residual mix for hz. ppm is the
// board crystal's error (positive = fast): it moves the LO to
// MHz·(1+ppm·10⁻⁶) and the sample clock to rate·(1+ppm·10⁻⁶).
func tuning(hz uint64, rate uint32, ppm float64, loMHz, hiMHz int) (mhz int, cyclesPerSample float64, err error) {
	scale := 1 + ppm*1e-6
	mhz = int(math.Round(float64(hz) / (1e6 * scale)))
	mhz = max(loMHz, min(hiMHz, mhz))
	resid := float64(hz) - float64(mhz)*1e6*scale
	if math.Abs(resid) > 0.45*float64(rate) {
		return 0, 0, fmt.Errorf("espsdr: %.6f MHz is outside the frequencies the board tunes (%d–%d MHz)", float64(hz)/1e6, loMHz, hiMHz)
	}
	return mhz, resid / (float64(rate) * scale), nil
}

func (d *Device) tuneLocked(hz uint64) error {
	var mhz, khz int
	var cycles float64
	var err error
	if d.streamMode.Load() {
		mhz, khz, cycles, err = streamTuning(hz, d.rate, d.ppm, d.board.RangeLoMHz, d.board.RangeHiMHz)
	} else {
		mhz, cycles, err = tuning(hz, d.rate, d.ppm, d.board.RangeLoMHz, d.board.RangeHiMHz)
	}
	if err != nil {
		return err
	}
	if !d.fofsKnown || khz != d.fofs {
		// The offset applies from the next tune, so FREQ follows it.
		if err := d.c.expect(fmt.Sprintf("FOFS %d", khz), "OK"); err != nil {
			d.fofsKnown = false
			return fmt.Errorf("espsdr: set the PLL offset to %d kHz: %w", khz, err)
		}
		d.fofs, d.fofsKnown, d.tunedMHz = khz, true, 0
	}
	if mhz != d.tunedMHz {
		if err := d.c.expect(fmt.Sprintf("FREQ %d", mhz), "OK"); err != nil {
			d.tunedMHz = 0
			return fmt.Errorf("espsdr: tune %d MHz: %w", mhz, err)
		}
		d.tunedMHz = mhz
	}
	d.centerHz, d.tuned, d.cycles = hz, true, cycles
	d.checkExpected(hz)
	d.checkSpurs(mhz, khz, hz)
	return nil
}

// checkSpurs warns, under the stream, when the tuning puts a known spur in
// the band (streamSpurNote): once each time the note changes.
func (d *Device) checkSpurs(mhz, khz int, hz uint64) {
	note := ""
	if d.streamMode.Load() {
		note = streamSpurNote(mhz, khz, hz, d.rate)
	}
	if note != "" && note != d.spurNote {
		d.log.Warn(fmt.Sprintf("espsdr: %s streaming at %.6f MHz: %s", d.board.Identity.Chip(), float64(hz)/1e6, note))
	}
	d.spurNote = note
}

// checkExpected warns when the tuning moves outside where the chip has been
// measured to receive: the firmware takes the tune and reports no lock, so
// nothing else would say that the samples may hold no signal.
func (d *Device) checkExpected(hz uint64) {
	bands := ExpectedReception(d.board.Identity.Family)
	if len(bands) == 0 {
		return
	}
	out := !InBands(bands, hz)
	if out && !d.outside {
		d.log.Warn(fmt.Sprintf("espsdr: %s tuned to %.3f MHz, outside %s, where this chip was measured to receive (upstream, one board per chip, October 2026): "+
			"the firmware accepts the tune and reports no lock, so the samples may hold no signal; gophertrunk espsdr survey maps where a board receives",
			d.board.Identity.Chip(), float64(hz)/1e6, FormatBands(bands)))
	}
	d.outside = out
}

// SetPPM implements sdr.Device: the board crystal's frequency error. The
// firmware has no correction of its own, so it is applied to the tuning
// here; the chips' crystals are specified to ±10 ppm.
func (d *Device) SetPPM(ppm int) error { return d.SetPPMFloat(float64(ppm)) }

// SetPPMFloat is SetPPM with a fraction: at 2.4 GHz one ppm is 2.4 kHz.
func (d *Device) SetPPMFloat(ppm float64) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.usable(); err != nil {
		return err
	}
	if err := d.haltWireLocked(); err != nil {
		return err
	}
	defer d.resumeWireLocked()
	d.ppm = ppm
	if d.tuned {
		if err := d.tuneLocked(d.centerHz); err != nil {
			return err
		}
	}
	d.settingChanged()
	return nil
}

// SetGain implements sdr.Device. -1 hands the gain to the chip's AGC. Any
// other value selects a manual gain index of value/10 (400 is index 40): the
// index is an entry in the chip's PHY gain table, not decibels.
func (d *Device) SetGain(tenthDB int) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.usable(); err != nil {
		return err
	}
	if err := d.haltWireLocked(); err != nil {
		return err
	}
	defer d.resumeWireLocked()
	if !d.board.Caps.Has("GAIN") {
		if tenthDB < 0 {
			return nil
		}
		return fmt.Errorf("espsdr: %s firmware has no gain control", d.board.Identity.Chip())
	}
	idx := -1
	if tenthDB >= 0 {
		idx = int(math.Round(float64(tenthDB) / 10))
		l := d.board.Limits
		if idx < l.GainMin || idx > l.GainMax || (idx-l.GainMin)%l.GainStep != 0 {
			return fmt.Errorf("espsdr: gain index %d (%d): %s takes indices %d to %d (write them ×10: %d to %d)",
				idx, tenthDB, d.board.Identity.Chip(), l.GainMin, l.GainMax, l.GainMin*10, l.GainMax*10)
		}
	} else if !d.board.Caps.Has("HWAGC") {
		return fmt.Errorf("espsdr: %s firmware has no hardware AGC; give a manual gain index", d.board.Identity.Chip())
	}
	if err := d.applyGainLocked(idx); err != nil {
		return err
	}
	d.settingChanged()
	return nil
}

func (d *Device) applyGainLocked(idx int) error {
	cmd := "GAIN HARDWARE"
	if idx >= 0 {
		cmd = fmt.Sprintf("GAIN MANUAL %d", idx)
	}
	if err := d.c.expect(cmd, "OK"); err != nil {
		return fmt.Errorf("espsdr: set gain: %w", err)
	}
	d.gain = idx
	return nil
}

// SetBiasTee implements sdr.Device. The boards have no bias tee.
func (d *Device) SetBiasTee(enable bool) error {
	if enable {
		return errors.New("espsdr: the board has no bias tee")
	}
	return nil
}

func (d *Device) usable() error {
	if d.closed {
		return errors.New("espsdr: device closed")
	}
	return d.broken
}

// StreamErr implements sdr.StreamEnder: why the last stream ended on its
// own.
func (d *Device) StreamErr() error {
	if p := d.streamErr.Load(); p != nil {
		return *p
	}
	return nil
}

// burstDepth is how many bursts wait for the consumer. A full queue makes
// the next capture wait, which loses nothing: the board only captures when
// asked, and the gap between bursts is there anyway.
const burstDepth = 4

// maxCaptureAttempts bounds the retries of one burst.
const maxCaptureAttempts = 4

// StreamIQ implements sdr.Device. At a burst rate it captures burst after
// burst until ctx ends; each chunk is one burst of BurstSamples samples,
// tuned and scaled to ±1, and the chunks are NOT contiguous: the board is
// not capturing while it sends a burst to the host. A burst captured before
// a setting changed is dropped rather than delivered. At a stream rate the
// chunks are continuous IQ (about 20 ms each); samples the board lost, a
// frame damaged on the line, or a chunk the consumer was too slow for, are
// counted (StreamStats) and reported as IQ drops, and every setting change
// stops the stream and starts it again, which costs a gap.
func (d *Device) StreamIQ(ctx context.Context) (<-chan []complex64, error) {
	if d.streamMode.Load() {
		return d.streamIQS(ctx)
	}
	d.mu.Lock()
	if err := d.usable(); err != nil {
		d.mu.Unlock()
		return nil, err
	}
	d.mu.Unlock()
	if !d.streaming.CompareAndSwap(false, true) {
		return nil, errors.New("espsdr: stream already active")
	}
	sctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	d.mu.Lock()
	// On-chip spectra pause while IQ streams: the board does one or the
	// other. They resume when the IQ stream ends.
	if err := d.haltSpectrumLocked(); err != nil {
		d.mu.Unlock()
		d.streaming.Store(false)
		cancel()
		return nil, err
	}
	d.stopStream, d.streamDone = cancel, done
	d.mu.Unlock()
	d.streamErr.Store(nil)
	out := make(chan []complex64, burstDepth)
	go func() {
		defer func() {
			d.mu.Lock()
			d.resumeSpectrumLocked()
			d.mu.Unlock()
		}()
		defer close(done)
		defer d.streaming.Store(false)
		defer close(out)
		for sctx.Err() == nil {
			iq, changed, err := d.burst()
			if err != nil {
				if sctx.Err() == nil {
					d.streamErr.Store(&err)
					d.log.Warn("espsdr: stream ended", "port", d.board.Port, "err", err)
				}
				return
			}
			// Deliver unless a setting changes first: a burst from before
			// a retune is not one of the new frequency's. A change is
			// looked for before each try, so a consumer that retunes and
			// then reads never gets the burst that was waiting for it.
			select {
			case <-changed:
				continue
			default:
			}
			select {
			case out <- iq:
				d.bursts.Add(1)
			case <-changed:
			case <-sctx.Done():
				return
			}
		}
	}()
	return out, nil
}

// settingChanged marks a change to what a burst holds; mu is held.
func (d *Device) settingChanged() {
	close(d.changed)
	d.changed = make(chan struct{})
}

// burst captures, checks, decodes and tunes one burst, retrying a damaged
// transfer after resynchronizing.
func (d *Device) burst() ([]complex64, <-chan struct{}, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.usable(); err != nil {
		return nil, nil, err
	}
	changed := d.changed
	var last error
	for range maxCaptureAttempts {
		payload, _, err := d.c.capture(d.samples, d.rateCode, d.bits)
		if err == nil {
			iq, err := Decode(payload, d.samples, d.bits, make([]complex64, 0, d.samples))
			if err != nil {
				return nil, nil, err
			}
			d.lastClip.Store(math.Float64bits(clippedFraction(iq, d.bits)))
			removeDC(iq)
			mix(iq, d.cycles)
			return iq, changed, nil
		}
		last = err
		var re *ReplyError
		switch {
		case errors.Is(err, serialport.ErrGone):
			return nil, nil, err
		case errors.As(err, &re) && re.Code() == "gain":
			// The manual gain did not take: set it again.
			if gerr := d.applyGainLocked(d.gain); gerr != nil {
				return nil, nil, gerr
			}
		case errors.As(err, &re) && strings.HasPrefix(re.Code(), "capture"):
			// capture_timeout / _incomplete / _overrun: capture again.
		case errors.As(err, &re):
			return nil, nil, err
		case errors.Is(err, errDamaged):
			d.damagedBursts.Add(1)
			if serr := d.c.sync(nonce(), syncTimeout); serr != nil {
				return nil, nil, fmt.Errorf("%w; resynchronizing failed: %w", err, serr)
			}
		default:
			return nil, nil, err
		}
	}
	return nil, nil, fmt.Errorf("espsdr: no good burst in %d attempts: %w", maxCaptureAttempts, last)
}

// Close implements sdr.Device: it ends a stream, gives the board's lease
// back and closes the port.
func (d *Device) Close() error {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil
	}
	stop, done := d.stopStream, d.streamDone
	d.mu.Unlock()
	if stop != nil {
		stop()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil
	}
	_ = d.haltWireLocked()
	// The spectrum session first: ending the stream lets spectra back on.
	if s := d.specSess; s != nil {
		d.endSpectrumLocked(s)
	}
	if s := d.iqsSess; s != nil {
		d.endIQSLocked(s, nil)
	}
	d.closed = true
	if d.board.Caps.Has("SERIALLEASE") || d.board.Caps.Has("DUALSERIAL") {
		_ = d.c.expect("RELEASE", "OK")
	}
	return d.port.Close()
}

func formatRate(hz uint32) string {
	if hz < 1_000_000 {
		return fmt.Sprintf("%g kS/s", float64(hz)/1e3)
	}
	return fmt.Sprintf("%g MS/s", math.Round(float64(hz)/1e3)/1e3)
}

func formatRates(rates []uint32) string {
	s := make([]string, len(rates))
	for i, r := range rates {
		s[i] = formatRate(r)
	}
	return strings.Join(s, ", ")
}
