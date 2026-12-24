package iio

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	gtlog "github.com/MattCheramie/GopherTrunk/internal/log"
	"github.com/MattCheramie/GopherTrunk/internal/sdr"
)

// DriverName is the sdr.Driver name registered with the pool.
const DriverName = "iio"

// DefaultConnectTimeout bounds the TCP dial and every control command.
const DefaultConnectTimeout = 5 * time.Second

// Device and channel names on Pluto firmware (SoapyPlutoSDR
// PlutoSDR_Settings.cpp / PlutoSDR_Streaming.cpp).
const (
	phyName    = "ad9361-phy"    // the transceiver: LO, rate, gain, bandwidth
	rxName     = "cf-ad9361-lpc" // the RX DMA core the samples come from
	rxLOChan   = "altvoltage0"   // output channel: RX LO
	rxChan     = "voltage0"      // input channel on both devices
	rxIChan    = "voltage0"      // cf-ad9361-lpc scan element: I
	rxQChan    = "voltage1"      // cf-ad9361-lpc scan element: Q
	attrFreq   = "frequency"
	attrRate   = "sampling_frequency"
	attrBW     = "rf_bandwidth"
	attrGainMd = "gain_control_mode"
	attrGain   = "hardwaregain"
	attrPort   = "rf_port_select"
	attrPDown  = "powerdown"
	attrFreqAv = "frequency_available"
)

// AD9361 baseband rate limits without a FIR loaded (SoapyPlutoSDR
// setSampleRate, built without libad9361): below 25 MHz/12 the PHY runs at
// 8x the rate and the HDL decimates by 8, and 8x the rate must still clear
// 25 MHz/12, so the floor is 25 MHz/96. The ceiling is the AD9361's
// 61.44 MS/s.
const (
	minPHYRateHz   = 25_000_000 / 12 // 2 083 333
	minSampleRate  = 25_000_000 / 96 // 260 416
	maxSampleRate  = 61_440_000
	decimateFactor = 8
	minRFBWHz      = 200_000
	maxRFBWHz      = 56_000_000
)

// streamBufferLatency sizes the output channel by time, not chunk count
// (the #1242 / #1321 depth-8 lesson every driver now follows).
const streamBufferLatency = 400 * time.Millisecond

// A stream that is being stopped waits for the READBUF in flight to finish
// and for the board to answer CLOSE, for as long as the board is still
// sending: streamStopGrace is how long it waits with nothing arriving, and
// streamStopMax how long it waits in all. A buffer is about 1/60 s of samples
// (bufferSamples), 63 ms at the lowest rate the AD9361 runs at, so on a link
// that keeps up the grace is several buffers; a board that sends nothing in
// that time is not going to, and the connection is dropped instead. A slow
// link (a large buffer over WLAN or USB 2) can need longer than the grace
// for one buffer, which is why the wait follows the data and not a fixed
// time; the maximum keeps a board that only trickles from holding a
// shutdown.
const (
	streamStopGrace = 300 * time.Millisecond
	streamStopMax   = 2 * time.Second
)

// Spec names one iiod endpoint.
type Spec struct {
	// Addr is the board's address: "192.168.2.1", "pluto.local:30431", or a
	// libiio URI "ip:192.168.2.1". The port defaults to 30431.
	Addr string
	// Serial is the pool serial. Empty derives one from Addr.
	Serial string
	// Role is the pool role hint (control|voice|auto|dedicated|wideband).
	Role string
	// RFBandwidthHz pins the AD9361 RX analog bandwidth. 0 follows the
	// sample rate (clamped to the chip's 200 kHz..56 MHz).
	RFBandwidthHz uint32
	// RFPort selects the RX input (rf_port_select), e.g. "A_BALANCED".
	// Empty leaves the board's setting.
	RFPort string
	// ConnectTimeout overrides DefaultConnectTimeout when non-zero.
	ConnectTimeout time.Duration
}

// Driver implements sdr.Driver.
type Driver struct {
	specs []Spec
	log   *slog.Logger
}

// New builds a Driver over the given endpoints.
func New(specs []Spec, log *slog.Logger) *Driver {
	if log == nil {
		log = slog.Default()
	}
	return &Driver{specs: specs, log: log}
}

// Name implements sdr.Driver.
func (d *Driver) Name() string { return DriverName }

// Enumerate lists every configured endpoint without dialling it, so a board
// that is briefly unreachable still has a pool slot; Open reports errors.
func (d *Driver) Enumerate() ([]sdr.Info, error) {
	out := make([]sdr.Info, 0, len(d.specs))
	for i, s := range d.specs {
		if s.Addr == "" {
			continue
		}
		out = append(out, sdr.Info{
			Driver:    DriverName,
			Index:     i,
			Serial:    serialFor(s, i),
			Product:   "AD936x over iiod",
			TunerName: "AD9361",
			Gains:     gainLadder(),
		})
	}
	return out, nil
}

// NormalizeAddr turns an operator-written address into host:port: a libiio
// "ip:" prefix is dropped and a missing port becomes 30431.
func NormalizeAddr(addr string) string {
	addr = strings.TrimSpace(addr)
	addr = strings.TrimPrefix(addr, "ip:")
	if _, _, err := net.SplitHostPort(addr); err == nil {
		return addr
	}
	return net.JoinHostPort(strings.Trim(addr, "[]"), strconv.Itoa(DefaultPort))
}

// Open connects to the board, reads its context, checks it is a Pluto-
// style AD936x, and powers the RX LO up.
func (d *Driver) Open(idx int) (sdr.Device, error) {
	if idx < 0 || idx >= len(d.specs) {
		return nil, fmt.Errorf("iio: index %d out of range", idx)
	}
	spec := d.specs[idx]
	if spec.Addr == "" {
		return nil, errors.New("iio: spec missing addr")
	}
	timeout := spec.ConnectTimeout
	if timeout <= 0 {
		timeout = DefaultConnectTimeout
	}
	addr := NormalizeAddr(spec.Addr)
	c, err := dial(addr, timeout)
	if err != nil {
		return nil, explainDialError(addr, err)
	}
	dev, err := openOn(c, addr, spec, idx, d.log)
	if err != nil {
		c.Close()
		return nil, err
	}
	return dev, nil
}

func openOn(c *client, addr string, spec Spec, idx int, log *slog.Logger) (*device, error) {
	version, err := c.Version()
	if err != nil {
		return nil, fmt.Errorf("iio: %s: %w", addr, err)
	}
	raw, err := c.PrintXML()
	if err != nil {
		return nil, fmt.Errorf("iio: %s: %w", addr, err)
	}
	ctx, err := ParseContext(raw)
	if err != nil {
		return nil, fmt.Errorf("iio: %s: %w", addr, err)
	}
	dv, err := bindDevices(ctx)
	if err != nil {
		return nil, fmt.Errorf("iio: %s: %w", addr, err)
	}
	dv.addr = addr
	dv.ctl = c
	dv.timeout = c.timeout
	dv.spec = spec
	dv.log = log
	dv.version = version
	dv.minHz, dv.maxHz = 70_000_000, math.MaxUint32
	if dv.loChan.HasAttr(attrFreqAv) {
		if v, err := c.ReadChnAttr(dv.phy.ID, true, rxLOChan, attrFreqAv); err == nil {
			if lo, hi, ok := parseRange(v); ok {
				dv.minHz, dv.maxHz = lo, hi
			}
		}
	}
	if dv.loChan.HasAttr(attrPDown) {
		// SoapyPlutoSDR rx_streamer: "Turn ON RX LO" (write_bool false).
		if err := c.WriteChnAttr(dv.phy.ID, true, rxLOChan, attrPDown, "0"); err != nil {
			return nil, fmt.Errorf("iio: %s: power up RX LO: %w", addr, err)
		}
	}
	if spec.RFPort != "" {
		if err := c.WriteChnAttr(dv.phy.ID, false, rxChan, attrPort, spec.RFPort); err != nil {
			return nil, fmt.Errorf("iio: %s: rf_port_select %q: %w", addr, spec.RFPort, err)
		}
	}
	model := ctx.Attrs["hw_model"]
	if model == "" {
		model = ctx.Description
	}
	dv.info = sdr.Info{
		Driver:       DriverName,
		Index:        idx,
		Serial:       serialFor(spec, idx),
		Manufacturer: "Analog Devices",
		Product:      strings.TrimSpace("AD936x " + model),
		TunerName:    "AD9361",
		Gains:        gainLadder(),
	}
	log.Info("iio: connected",
		"addr", addr,
		"iiod_version", version,
		"hw_model", ctx.Attrs["hw_model"],
		"fw_version", ctx.Attrs["fw_version"],
		"rx_device", dv.rx.ID,
		"sample_format", dv.iChan.Scan.Raw,
		"full_scale", dv.fullScale,
		"freq_range_hz", fmt.Sprintf("%d-%d", dv.minHz, dv.maxHz))
	return dv, nil
}

// bindDevices finds the PHY and RX devices and checks the sample format.
func bindDevices(ctx *Context) (*device, error) {
	phy := ctx.FindDevice(phyName)
	rx := ctx.FindDevice(rxName)
	if phy == nil || rx == nil {
		var names []string
		for _, d := range ctx.Devices {
			names = append(names, d.Name)
		}
		return nil, fmt.Errorf("not a Pluto-style AD936x board: need devices %s and %s, board has [%s]",
			phyName, rxName, strings.Join(names, ", "))
	}
	lo := phy.FindChannel(rxLOChan, true)
	pch := phy.FindChannel(rxChan, false)
	ich := rx.FindChannel(rxIChan, false)
	qch := rx.FindChannel(rxQChan, false)
	switch {
	case lo == nil:
		return nil, fmt.Errorf("%s has no output channel %s (RX LO)", phyName, rxLOChan)
	case pch == nil:
		return nil, fmt.Errorf("%s has no input channel %s", phyName, rxChan)
	case ich == nil || qch == nil || ich.Scan == nil || qch.Scan == nil:
		return nil, fmt.Errorf("%s has no %s/%s scan elements (I/Q)", rxName, rxIChan, rxQChan)
	}
	for _, ch := range []*Channel{ich, qch} {
		f := ch.Scan
		// Pluto RX is "le:S12/16>>0": 12-bit two's complement, LSB-aligned
		// in 16 bits, full scale 2048 (SoapyPlutoSDR getNativeStreamFormat,
		// the #1331 level fix). Refuse anything else rather than guess.
		if f.BigEndian || !f.Signed || f.Length != 16 || f.Repeat != 1 || f.Bits < 2 || f.Bits > 16 || f.Bits+f.Shift > 16 {
			return nil, fmt.Errorf("%s %s sample format %q is not the 16-bit little-endian signed form this driver reads", rxName, ch.ID, f.Raw)
		}
	}
	if ich.Scan.Bits != qch.Scan.Bits || ich.Scan.Shift != qch.Scan.Shift {
		return nil, fmt.Errorf("%s I/Q formats differ (%q vs %q)", rxName, ich.Scan.Raw, qch.Scan.Raw)
	}
	first, second := ich, qch
	if qch.Number < ich.Number {
		first, second = qch, ich
	}
	return &device{
		phy:       phy,
		rx:        rx,
		loChan:    lo,
		phyChan:   pch,
		iChan:     ich,
		qChan:     qch,
		iFirst:    first == ich,
		mask:      rx.Mask(first, second),
		maskWords: rx.MaskWords(),
		bits:      ich.Scan.Bits,
		shift:     ich.Scan.Shift,
		fullScale: float32(int(1) << uint(ich.Scan.Bits-1)),
		closing:   make(chan struct{}),
	}, nil
}

// parseRange reads an IIO "[min step max]" range.
func parseRange(s string) (lo, hi uint32, ok bool) {
	f := strings.Fields(strings.Trim(strings.TrimSpace(s), "[]"))
	if len(f) != 3 {
		return 0, 0, false
	}
	a, err1 := strconv.ParseUint(f[0], 10, 64)
	b, err2 := strconv.ParseUint(f[2], 10, 64)
	if err1 != nil || err2 != nil || a >= b {
		return 0, 0, false
	}
	if b > math.MaxUint32 {
		b = math.MaxUint32
	}
	if a > math.MaxUint32 {
		return 0, 0, false
	}
	return uint32(a), uint32(b), true
}

type device struct {
	addr    string
	spec    Spec
	info    sdr.Info
	log     *slog.Logger
	version string
	timeout time.Duration

	phy, rx        *Device
	loChan         *Channel
	phyChan        *Channel
	iChan, qChan   *Channel
	iFirst         bool
	mask           string
	maskWords      int
	bits, shift    int
	fullScale      float32
	minHz, maxHz   uint32
	ppmWarned      bool
	streamDialFunc func() (*client, error) // tests override

	mu        sync.Mutex // guards ctl, closed, rate, streamErr
	ctl       *client
	closed    bool
	rate      uint32
	streamErr error

	// closing is closed by Close: every running stream then ends the way a
	// cancelled one does. streams counts the stream goroutines, so Close can
	// wait for them to hand their buffers back.
	closing chan struct{}
	streams sync.WaitGroup
	// stopGrace and stopMax replace streamStopGrace / streamStopMax when
	// set; tests do, so that a result does not depend on the machine's speed.
	stopGrace, stopMax time.Duration

	// wantHz is the last frequency SetCenterFreq wrote (0 = never tuned),
	// and tuneGen counts those writes, so the retune watcher can tell its
	// own reading from one taken across a retune of ours. Guarded by mu.
	wantHz  uint32
	tuneGen uint64
	// watchOff turns the retune watcher off (sdr.RetuneWatcher);
	// foreignRetunes counts the retunes it found and undid. retuneCheck
	// replaces retuneCheckEvery when set (tests).
	watchOff       atomic.Bool
	foreignRetunes atomic.Uint64
	retuneCheck    time.Duration
}

// retuneCheckEvery is how often a streaming device reads its tuning back.
// One read is a short command on the control connection.
const retuneCheckEvery = 2 * time.Second

// retuneToleranceHz is how far the board's RX LO may read from the frequency
// this program wrote before the difference counts as another program's
// retune. The AD9361 reports where its synthesiser landed, a few hertz from
// the request; `power` uses 100 Hz (or half a bin) for the same comparison.
// A retune by another program moves the LO by kilohertz or megahertz, and a
// decoder is not hurt by a few hundred hertz, so this side keeps well clear
// of the synthesiser's rounding.
const retuneToleranceHz = 1000

// retuneWarnEvery limits the retune warning: the first is logged at once,
// later ones at most this often, with the count since the last.
const retuneWarnEvery = time.Minute

func (d *device) Info() sdr.Info { return d.info }

// FreqRange implements sdr.FreqRanger from the LO's frequency_available.
func (d *device) FreqRange() (minHz, maxHz uint32) { return d.minHz, d.maxHz }

// StreamErr implements sdr.StreamEnder.
func (d *device) StreamErr() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.streamErr
}

func (d *device) control(fn func(c *client) error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.ctl == nil {
		return errors.New("iio: device closed")
	}
	return fn(d.ctl)
}

// SetCenterFreq writes the RX LO frequency.
func (d *device) SetCenterFreq(hz uint32) error {
	if hz < d.minHz || hz > d.maxHz {
		return fmt.Errorf("iio: %d Hz is outside this board's RX LO range %d-%d Hz", hz, d.minHz, d.maxHz)
	}
	return d.control(func(c *client) error {
		if err := c.WriteChnAttr(d.phy.ID, true, rxLOChan, attrFreq, strconv.FormatUint(uint64(hz), 10)); err != nil {
			return err
		}
		d.wantHz = hz // d.mu is held by control
		d.tuneGen++
		return nil
	})
}

// WatchRetunes implements sdr.RetuneWatcher: on (the default) a streaming
// device reads its tuning back and undoes another program's retune.
func (d *device) WatchRetunes(on bool) { d.watchOff.Store(!on) }

// ForeignRetunes implements sdr.RetuneWatcher.
func (d *device) ForeignRetunes() uint64 { return d.foreignRetunes.Load() }

var _ sdr.RetuneWatcher = (*device)(nil)

// watchTuning runs beside a stream until it ends: every retuneCheckEvery it
// reads the RX LO back, and when it is not where this program put it, logs a
// warning, writes this program's frequency again and counts it. iiod takes a
// retune from any client and tells no other (#1230), so without this a
// daemon or a capture sharing the board with another program goes on
// decoding or recording whatever frequency that program chose, with nothing
// in the log. The IQ between the other program's retune and this one's is
// from the other frequency; the warning says so.
func (d *device) watchTuning(ctx context.Context, closing, ended <-chan struct{}) {
	every := d.retuneCheck
	if every <= 0 {
		every = retuneCheckEvery
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	var lastWarn time.Time
	var unwarned uint64
	for {
		select {
		case <-ctx.Done():
			return
		case <-closing:
			return
		case <-ended:
			return
		case <-tick.C:
		}
		if d.watchOff.Load() {
			continue
		}
		d.mu.Lock()
		want, gen := d.wantHz, d.tuneGen
		d.mu.Unlock()
		if want == 0 {
			continue
		}
		got, err := d.TunedFrequency()
		if err != nil {
			d.log.Debug("iio: could not read the tuning back", "addr", d.addr, "err", err)
			continue
		}
		if math.Abs(got-float64(want)) <= retuneToleranceHz {
			continue
		}
		restored := false
		err = d.control(func(c *client) error {
			if d.tuneGen != gen {
				// This program retuned since the reading: the reading may
				// be of the old frequency, and the new one stands.
				return nil
			}
			restored = true
			return c.WriteChnAttr(d.phy.ID, true, rxLOChan, attrFreq, strconv.FormatUint(uint64(want), 10))
		})
		if !restored {
			continue
		}
		n := d.foreignRetunes.Add(1)
		unwarned++
		now := time.Now()
		if lastWarn.IsZero() || now.Sub(lastWarn) >= retuneWarnEvery {
			attrs := []any{"addr", d.addr, "tuned_hz", want, "board_hz", int64(math.Round(got)),
				"since_last_warning", unwarned, "total", n}
			what := "tuning it back"
			if err != nil {
				what = "and tuning it back failed"
				attrs = append(attrs, "err", err)
			}
			d.log.Warn("iio: another program retuned this board; "+what+". iiod takes a retune "+
				"from any program connected to the board and tells no other, so until now this SDR was "+
				"receiving the other program's frequency. Two programs cannot share one tuner: stop the "+
				"other one, or give it a board of its own. issue #1230", attrs...)
			lastWarn = now
			unwarned = 0
		}
	}
}

// TunedFrequency reads the RX LO back from the board. iiod takes a retune
// from every client connected to the board, so this can differ from the
// last SetCenterFreq: another program moved it (#1230). The AD9361 reports
// the frequency its synthesiser landed on, a few hertz from the request.
func (d *device) TunedFrequency() (float64, error) {
	var hz float64
	err := d.control(func(c *client) error {
		v, err := c.ReadChnAttr(d.phy.ID, true, rxLOChan, attrFreq)
		if err != nil {
			return err
		}
		hz, err = strconv.ParseFloat(strings.TrimSpace(v), 64)
		if err != nil {
			return fmt.Errorf("iio: %s: unparseable frequency %q", rxLOChan, v)
		}
		return nil
	})
	return hz, err
}

var _ sdr.TuneReader = (*device)(nil)

// SampleRatePlan is how a rate maps onto the AD9361: the PHY rate and
// whether the RX core's x8 decimator runs.
func SampleRatePlan(hz uint32) (phyHz uint32, decimate bool, err error) {
	if hz < minSampleRate || hz > maxSampleRate {
		return 0, false, fmt.Errorf("iio: sample rate %d Hz is outside the AD9361's %d-%d Hz without a FIR filter loaded", hz, minSampleRate, maxSampleRate)
	}
	if hz < minPHYRateHz {
		return hz * decimateFactor, true, nil
	}
	return hz, false, nil
}

// SetSampleRate writes the PHY rate, the RX core's rate (which engages its
// x8 decimator below 25 MHz/12, as SoapyPlutoSDR does), and the RX analog
// bandwidth.
func (d *device) SetSampleRate(hz uint32) error {
	phyHz, _, err := SampleRatePlan(hz)
	if err != nil {
		return err
	}
	bw := d.spec.RFBandwidthHz
	if bw == 0 {
		bw = hz
	}
	if bw < minRFBWHz {
		bw = minRFBWHz
	}
	if bw > maxRFBWHz {
		bw = maxRFBWHz
	}
	return d.control(func(c *client) error {
		if err := c.WriteChnAttr(d.phy.ID, false, rxChan, attrRate, strconv.FormatUint(uint64(phyHz), 10)); err != nil {
			return err
		}
		if d.iChan.HasAttr(attrRate) {
			if err := c.WriteChnAttr(d.rx.ID, false, rxChan, attrRate, strconv.FormatUint(uint64(hz), 10)); err != nil {
				return err
			}
		} else if phyHz != hz {
			return fmt.Errorf("iio: %d Hz needs the RX core's x8 decimator, but %s %s has no %s attribute", hz, rxName, rxChan, attrRate)
		}
		if d.phyChan.HasAttr(attrBW) {
			if err := c.WriteChnAttr(d.phy.ID, false, rxChan, attrBW, strconv.FormatUint(uint64(bw), 10)); err != nil {
				return err
			}
		}
		d.rate = hz
		return nil
	})
}

// ActualSampleRate reads the rate the RX core delivers back from the board
// (the AD9361 driver rounds), so the pool can warn on a mismatch.
//
// A readback one hertz off the rate that was written is the written rate.
// The AD9361's clock chain lands within a fraction of a hertz of what is
// asked (its baseband PLL steps in 19 Hz, ahead of a divider of 100 or
// more), and the kernel driver reports that rate with the fraction cut
// off: 4 800 000 reads back as 4 799 999. Taken at its word, that hertz
// laid a power sweep out on bins of 9374.998 Hz, so each hop of the #1230
// PlutoSky sweep started a hertz further off (91599999, 95199999,
// 98799998 …), and every start-up noted a rate the board had "quantized".
func (d *device) ActualSampleRate() (uint32, error) {
	var out uint32
	err := d.control(func(c *client) error {
		dev, ch := d.rx.ID, rxChan
		if !d.iChan.HasAttr(attrRate) {
			dev = d.phy.ID
		}
		v, err := c.ReadChnAttr(dev, false, ch, attrRate)
		if err != nil {
			return err
		}
		n, err := strconv.ParseUint(strings.TrimSpace(v), 10, 32)
		if err != nil {
			return fmt.Errorf("iio: %s: unparseable rate %q", attrRate, v)
		}
		out = uint32(n)
		if d.rate != 0 && (out == d.rate-1 || out == d.rate+1) {
			out = d.rate
		}
		return nil
	})
	return out, err
}

// SetGain selects the AD9361 AGC (slow_attack, the SoapyPlutoSDR choice)
// for -1, otherwise manual gain in whole dB (tenths rounded).
func (d *device) SetGain(tenthDB int) error {
	return d.control(func(c *client) error {
		if tenthDB < 0 {
			return c.WriteChnAttr(d.phy.ID, false, rxChan, attrGainMd, "slow_attack")
		}
		if err := c.WriteChnAttr(d.phy.ID, false, rxChan, attrGainMd, "manual"); err != nil {
			return err
		}
		db := (tenthDB + 5) / 10
		return c.WriteChnAttr(d.phy.ID, false, rxChan, attrGain, strconv.Itoa(db))
	})
}

var _ sdr.GainHolder = (*device)(nil)

// HoldGain implements sdr.GainHolder: it reads the gain the AD9361's AGC
// has set (hardwaregain reads back the live value in an AGC mode, as
// "71.000000 dB") and switches to manual at that gain, so it stays where
// the AGC put it. The AD9361 steps its manual gain in whole dB, which is
// also what the AGC uses.
func (d *device) HoldGain() (int, error) {
	var tenths int
	err := d.control(func(c *client) error {
		v, err := c.ReadChnAttr(d.phy.ID, false, rxChan, attrGain)
		if err != nil {
			return err
		}
		db, err := parseHardwareGain(v)
		if err != nil {
			return err
		}
		if err := c.WriteChnAttr(d.phy.ID, false, rxChan, attrGainMd, "manual"); err != nil {
			return err
		}
		whole := int(math.Round(db))
		if err := c.WriteChnAttr(d.phy.ID, false, rxChan, attrGain, strconv.Itoa(whole)); err != nil {
			return err
		}
		tenths = whole * 10
		return nil
	})
	return tenths, err
}

// parseHardwareGain reads an AD9361 hardwaregain value ("71.000000 dB",
// possibly NUL-terminated) in dB.
func parseHardwareGain(v string) (float64, error) {
	f := strings.Fields(strings.TrimRight(v, "\x00"))
	if len(f) == 0 {
		return 0, fmt.Errorf("iio: %s: empty value", attrGain)
	}
	db, err := strconv.ParseFloat(f[0], 64)
	if err != nil {
		return 0, fmt.Errorf("iio: %s: unparseable gain %q", attrGain, v)
	}
	return db, nil
}

// SetPPM is a no-op: the AD9361 exposes no ppm trim through the attributes
// this driver drives (xo_correction is board-specific). The carrier-offset
// estimator reports the error as on any SDR.
func (d *device) SetPPM(ppm int) error {
	if ppm != 0 && !d.ppmWarned {
		d.ppmWarned = true
		d.log.Warn("iio: ppm is not applied on AD936x boards; use the decoder's measured carrier offset instead",
			"serial", d.info.Serial, "ppm", ppm)
	}
	return nil
}

// SetBiasTee is a no-op: Pluto-style boards have no bias-tee.
func (d *device) SetBiasTee(bool) error { return nil }

// Close ends any running stream and closes the control connection. It
// returns once each stream has handed its buffer back to the board (or
// given up: streamStopGrace with nothing arriving, streamStopMax in all): a
// tool that exits right after Close would otherwise take the stream's
// connection down with the process, in the middle of a transfer (see
// endStream).
func (d *device) Close() error {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil
	}
	d.closed = true
	if d.closing != nil {
		close(d.closing)
	}
	ctl := d.ctl
	d.mu.Unlock()

	_, stopMax := d.stopTimes()
	done := make(chan struct{})
	go func() {
		d.streams.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(stopMax + 200*time.Millisecond):
	}
	if ctl != nil {
		return ctl.Close()
	}
	return nil
}

// stopTimes returns how long a stopping stream waits with nothing arriving
// and how long it waits in all. The fields are zero outside tests.
func (d *device) stopTimes() (grace, max time.Duration) {
	grace, max = d.stopGrace, d.stopMax
	if grace <= 0 {
		grace = streamStopGrace
	}
	if max <= 0 {
		max = streamStopMax
	}
	return grace, max
}

// bufferSamples picks the iiod buffer size: about 1/60 s rounded up to a
// power of two, as SoapyPlutoSDR's set_buffer_size_by_samplerate does.
func bufferSamples(rate uint32) int {
	target := int(math.Round(float64(rate) / 60))
	n := 1
	for n < target {
		n <<= 1
	}
	if n < 4096 {
		n = 4096
	}
	if n > 1<<20 {
		n = 1 << 20
	}
	return n
}

func streamDepth(rate uint32, samples int) int {
	if rate == 0 || samples <= 0 {
		return 8
	}
	n := int(math.Ceil(streamBufferLatency.Seconds() * float64(rate) / float64(samples)))
	if n < 4 {
		n = 4
	}
	return n
}

// StreamIQ opens the RX core on a second connection (libiio's network
// backend also streams on a socket of its own, so control writes such as a
// retune never queue behind sample data) and loops READBUF.
func (d *device) StreamIQ(ctx context.Context) (<-chan []complex64, error) {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil, errors.New("iio: device closed")
	}
	rate := d.rate
	d.streamErr = nil
	d.mu.Unlock()
	if rate == 0 {
		rate = 2_400_000
	}

	dialStream := d.streamDialFunc
	if dialStream == nil {
		dialStream = func() (*client, error) { return dial(d.addr, d.timeout) }
	}
	sc, err := dialStream()
	if err != nil {
		return nil, fmt.Errorf("iio: stream dial %s: %w", d.addr, err)
	}
	samples := bufferSamples(rate)
	if err := sc.Open(d.rx.ID, samples, d.mask); err != nil {
		sc.Close()
		return nil, explainOpenError(d.addr, sc.timeout, err)
	}
	// Streaming has no per-command deadline: READBUF blocks until the board
	// fills a buffer, and a stop sets a deadline of its own (below).
	sc.timeout = 0
	_ = sc.conn.SetDeadline(time.Time{})
	stopGrace, stopMax := d.stopTimes()

	d.mu.Lock()
	if d.closed {
		// Closed while the buffer was being opened: hand it straight back.
		d.mu.Unlock()
		_ = sc.conn.SetDeadline(time.Now().Add(stopGrace))
		_ = sc.CloseDev(d.rx.ID)
		sc.Close()
		return nil, errors.New("iio: device closed")
	}
	d.streams.Add(1)
	closing := d.closing
	d.mu.Unlock()

	// out is closed by whoever stops the stream first, under outMu, so the
	// consumer sees the end at once while the buffer is handed back behind
	// it. The mutex only guards "send or close": every send is non-blocking.
	out := make(chan []complex64, streamDepth(rate, samples))
	var (
		outMu     sync.Mutex
		outClosed bool
		stopping  atomic.Bool
	)
	closeOut := func() {
		outMu.Lock()
		if !outClosed {
			outClosed = true
			close(out)
		}
		outMu.Unlock()
	}

	go func() {
		defer d.streams.Done()
		defer closeOut()
		defer gtlog.Recover(d.log, "iio-stream", nil)
		defer sc.Close()

		// A stop does not drop the connection: it lets the READBUF in flight
		// finish, so the buffer can be closed on a command boundary. The
		// connection's deadline moves stopGrace ahead each time data arrives
		// and never past stopMax after the stop, so a board that is still
		// sending is waited for however slow the link, and a READBUF parked
		// on a quiet board is unblocked (never wait out a long read on ctx
		// cancel).
		var stopLimit atomic.Int64 // UnixNano; set before stopping
		extend := func() {
			until := time.Now().Add(stopGrace)
			if ns := stopLimit.Load(); ns != 0 {
				if limit := time.Unix(0, ns); until.After(limit) {
					until = limit
				}
			}
			_ = sc.conn.SetDeadline(until)
		}
		ended := make(chan struct{})
		defer close(ended)
		go d.watchTuning(ctx, closing, ended)
		go func() {
			select {
			case <-ctx.Done():
			case <-closing:
			case <-ended:
				return
			}
			stopLimit.Store(time.Now().Add(stopMax).UnixNano())
			stopping.Store(true)
			sc.onData.Store(&extend)
			extend()
			closeOut()
		}()

		started := time.Now()
		var total int64
		meter := throughputMeter{rate: float64(rate), window: throughputWindow}
		emit := func(b []byte) error {
			if stopping.Load() {
				// Read to the end of this READBUF and keep nothing: nobody
				// is listening, and these are not drops.
				return nil
			}
			total += int64(len(b))
			if delivered, short := meter.observe(time.Now(), len(b)/4); short {
				d.log.Warn(throughputWarning(d.addr, float64(rate), delivered),
					"addr", d.addr, "rate_hz", rate, "delivered_hz", int64(delivered))
			}
			iq := d.convert(b)
			outMu.Lock()
			if !outClosed {
				select {
				case out <- iq:
				default:
					sdr.NotifyIQDrop(d.info)
				}
			}
			outMu.Unlock()
			return nil
		}
		for !stopping.Load() {
			err := sc.ReadBuf(d.rx.ID, samples*4, d.maskWords, emit)
			if err == nil || errors.Is(err, errReadbufShort) {
				continue
			}
			if stopping.Load() {
				// The transfer in flight did not finish: the board sent
				// nothing for stopGrace (quiet or unreachable), or was still
				// sending after stopMax. Its reply is still owed on this
				// connection, so no CLOSE can be sent: drop it.
				return
			}
			why := fmt.Errorf("iio %s: stream ended after %.1f s and %d bytes of IQ: %w",
				d.addr, time.Since(started).Seconds(), total, err)
			d.mu.Lock()
			d.streamErr = why
			d.mu.Unlock()
			d.log.Warn("iio: IQ stream ended", "addr", d.addr, "err", why)
			return
		}
		extend() // the CLOSE and its answer get a grace of their own
		d.endStream(sc)
	}()
	return out, nil
}

// endStream hands the RX buffer back to the board; the caller then closes
// the stream's connection. It is called on a command boundary, with the
// stop's deadline set on the connection (StreamIQ).
//
// Why not just drop the connection, as this driver did at first: iiod sends
// a READBUF's samples with the device's client-list lock held, and waits for
// the socket to take them with no timeout (libiio v0.25 iiod/ops.c: rw_thd →
// send_data → write_all). A connection dropped in the middle of a transfer
// is reset, a reset is sent once and never repeated, and a board that does
// not hear it goes on waiting for the dead client, holding the lock every
// OPEN needs (open_dev_helper), until its TCP gives up. CLOSE is what
// libiio's own client sends (iiod_client_close_unlocked): the board answers
// it, so the buffer is known to be released, and nothing is in flight when
// the connection then closes.
func (d *device) endStream(sc *client) {
	if err := sc.CloseDev(d.rx.ID); err != nil {
		d.log.Debug("iio: the board did not confirm CLOSE; dropping the stream's connection",
			"addr", d.addr, "err", err)
	}
}

// convert maps interleaved 16-bit little-endian sample words to complex64
// in [-1, 1): shift, keep the significant bits, sign-extend (what libiio's
// iio_channel_convert does for an "S12/16" channel), divide by full scale.
func (d *device) convert(b []byte) []complex64 {
	n := len(b) / 4
	out := make([]complex64, n)
	sh := uint(d.shift)
	ext := uint(32 - d.bits)
	scale := 1 / d.fullScale
	for i := 0; i < n; i++ {
		w0 := uint32(uint16(b[4*i]) | uint16(b[4*i+1])<<8)
		w1 := uint32(uint16(b[4*i+2]) | uint16(b[4*i+3])<<8)
		a := float32(int32((w0>>sh)<<ext)>>ext) * scale
		c := float32(int32((w1>>sh)<<ext)>>ext) * scale
		if d.iFirst {
			out[i] = complex(a, c)
		} else {
			out[i] = complex(c, a)
		}
	}
	return out
}

func gainLadder() []int {
	g := make([]int, 0, 74)
	for db := 0; db <= 73; db++ {
		g = append(g, db*10)
	}
	return g
}

func serialFor(s Spec, idx int) string {
	if s.Serial != "" {
		return s.Serial
	}
	addr := NormalizeAddr(s.Addr)
	b := make([]byte, 0, len(addr))
	for i := 0; i < len(addr); i++ {
		c := addr[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
			b = append(b, c)
		default:
			b = append(b, '_')
		}
	}
	return fmt.Sprintf("iio-%s-%02d", b, idx)
}
