// Package airspy is a pure-Go driver for the Airspy R2 / Airspy Mini
// software-defined radios, implementing [sdr.Driver] and [sdr.Device].
//
// It speaks the libairspy USB vendor protocol directly over the shared
// pure-Go USB transport at internal/sdr/rtlsdr/usb — the same transport
// the RTL-SDR driver uses — so no CGO and no libairspy are pulled into
// the build. Real-hardware validation against an attached Airspy is a
// documented follow-up; the in-package tests exercise the wire
// protocol against a usb.MockTransport.
//
// Sample format: the Airspy R2 / Mini are real-sampling receivers — the
// firmware streams bare ADC samples (unpacked little-endian uint16, 12-bit,
// DC at 2048) at twice the configured IQ rate. This driver converts that real
// stream to complex64 baseband on the host via the [iqConverter] (an Fs/4
// translation plus a half-band Hilbert pair, decimating by two), matching what
// libairspy does in its IQ sample modes.
package airspy

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/rtlsdr/usb"
)

// USB IDs. Airspy R2 and Airspy Mini both enumerate on this pair.
const (
	vidAirspy uint16 = 0x1d50
	pidAirspy uint16 = 0x60a1
)

// libairspy vendor request opcodes (subset).
const (
	reqReceiverMode   uint8 = 1
	reqSetSamplerate  uint8 = 12
	reqSetFreq        uint8 = 13
	reqSetLNAGain     uint8 = 14
	reqSetMixerGain   uint8 = 15
	reqSetVGAGain     uint8 = 16
	reqSetLNAAGC      uint8 = 17
	reqSetMixerAGC    uint8 = 18
	reqGPIOWrite      uint8 = 21
	reqGetSamplerates uint8 = 25
	reqSetPacking     uint8 = 26 // AIRSPY_SET_PACKING (HYDRASDR_SET_PACKING)
)

const (
	receiverModeOff uint16 = 0
	receiverModeOn  uint16 = 1
	biasTeeGPIOPort uint16 = 1
	biasTeeGPIOPin  uint16 = 13

	bulkInEP   byte = 0x81
	driverName      = "airspy"

	defaultVGAGain   = 10
	controlTimeoutMs = 1000
	minSamplerateHz  = 1_000_000
)

var openRetryBackoff = 250 * time.Millisecond

// gainPresetsTenthDB are indicative tenth-dB gain values surfaced in
// sdr.Info.Gains so `sdr list --probe` and the web UI can offer the
// operator a ladder to pick from (0–50 dB). SetGain also accepts any
// free-form tenth-dB value between these rungs. Shared by Enumerate
// and openDevice so a probed (opened) device reports the same ladder
// an enumerated one does — otherwise `--probe` shows an empty list
// (issue: airspy/hackrf probe gains came back []).
var gainPresetsTenthDB = []int{0, 100, 200, 300, 400, 500}

// Driver implements sdr.Driver for Airspy.
type Driver struct {
	enum usb.Enumerator
	// hydra selects the HydraSDR RFOne variant of the protocol (see
	// hydrasdr.go). The Airspy and HydraSDR drivers are the same code with
	// this one switch: the RFOne firmware descends from the Airspy's and
	// keeps its vendor-request numbering.
	hydra bool

	mu     sync.Mutex
	cached []usb.Descriptor
	// models caches each device's board label by serial once the firmware
	// banner or rate table settled it; openKeys counts the devices this
	// process holds open, which Enumerate must not open again (model.go).
	models   map[string]string
	openKeys map[string]int
}

// New returns a Driver backed by enum (nil → platform default).
func New(enum usb.Enumerator) *Driver {
	if enum == nil {
		enum = usb.DefaultEnumerator()
	}
	return &Driver{enum: enum}
}

// Name implements sdr.Driver.
func (d *Driver) Name() string { return d.driverName() }

// Enumerate finds every Airspy on the bus and caches the descriptor
// list so a subsequent Open reuses the same ordering.
func (d *Driver) Enumerate() ([]sdr.Info, error) {
	descs, err := d.listDescriptors()
	if err != nil {
		return nil, fmt.Errorf("%s: enumerate: %w", d.driverName(), err)
	}
	d.mu.Lock()
	d.cached = descs
	d.mu.Unlock()

	out := make([]sdr.Info, len(descs))
	for i, desc := range descs {
		out[i] = sdr.Info{
			Driver:       d.driverName(),
			Index:        i,
			Serial:       d.fallbackSerial(desc.Serial, i),
			Manufacturer: desc.Manufacturer,
			Product:      desc.Product,
			TunerName:    d.enumeratedTunerName(desc),
			Gains:        gainPresetsTenthDB,
		}
	}
	return out, nil
}

// tunerNameFor is the label from the USB Product string alone: the fallback
// when neither the firmware banner nor the rate table could be read
// (model.go). Real boards all say "AIRSPY" there (#1428), so it can only
// recognise a descriptor that names the Mini; anything else reads as the R2,
// the older and more common board.
func tunerNameFor(product string) string {
	if strings.Contains(strings.ToUpper(product), "MINI") {
		return "R820T (Airspy Mini)"
	}
	return "R820T (Airspy R2)"
}

// Open claims the device at idx and returns an sdr.Device. The
// returned device defaults to INT16_IQ sample mode and the highest
// rate the firmware advertises.
func (d *Driver) Open(idx int) (sdr.Device, error) {
	d.mu.Lock()
	cached := d.cached
	d.mu.Unlock()
	if cached == nil {
		if _, err := d.Enumerate(); err != nil {
			return nil, err
		}
		d.mu.Lock()
		cached = d.cached
		d.mu.Unlock()
	}
	if idx < 0 || idx >= len(cached) {
		return nil, fmt.Errorf("%s: index %d out of range", d.driverName(), idx)
	}
	desc := cached[idx]
	serial := d.fallbackSerial(desc.Serial, idx)

	// Windows hosts occasionally surface a transient ErrDeviceGone on early
	// post-open control transfers even though enumeration + WinUsb_Initialize
	// just succeeded. Retry with a fresh open (and descriptor refresh by
	// serial/path) before failing daemon startup.
	const maxOpenAttempts = 5
	var lastErr error
	for attempt := 1; attempt <= maxOpenAttempts; attempt++ {
		dev, err := d.openDevice(desc, idx, serial)
		if err == nil {
			return dev, nil
		}
		lastErr = err
		if !errors.Is(err, usb.ErrDeviceGone) || attempt == maxOpenAttempts {
			break
		}
		if refreshed, ok := d.refreshDescriptor(desc); ok {
			desc = refreshed
		}
		if openRetryBackoff > 0 {
			time.Sleep(openRetryBackoff)
		}
	}
	return nil, lastErr
}

func (d *Driver) openDevice(desc usb.Descriptor, idx int, serial string) (*Device, error) {
	t, err := d.enum.Open(desc)
	if err != nil {
		return nil, fmt.Errorf("%s: open %s: %w", d.driverName(), desc.Path, err)
	}
	// When RTLSDR_DEBUG_USB is set, trace every vendor control transfer
	// (SET_SAMPLERATE / SET_FREQ / RECEIVER_MODE / gain). The RTL-SDR driver
	// already wraps its transport this way; the Airspy shares the same USB
	// transport but never wrapped it, so its control setup was invisible even
	// with debugging on. No-op when the env var is unset. (Bulk-IN is left
	// untouched — the stall watchdog + telemetry live inside the transport.)
	t = usb.MaybeWrapDebug(t, desc)
	if err := t.ClaimInterface(0); err != nil {
		_ = t.Close()
		return nil, fmt.Errorf("%s: claim interface 0: %w", d.driverName(), err)
	}
	dev := &Device{
		t:     t,
		hydra: d.hydra,
		info: sdr.Info{
			Driver:       d.driverName(),
			Index:        idx,
			Serial:       serial,
			Manufacturer: desc.Manufacturer,
			Product:      desc.Product,
			TunerName:    d.tunerName(desc.Product),
			// Carry the gain ladder onto the opened device so
			// dev.Info() (used by `sdr list --probe`) reports it
			// instead of an empty list.
			Gains: gainPresetsTenthDB,
		},
	}
	_ = t.ControlOut(reqReceiverMode, receiverModeOff, 0, nil, controlTimeoutMs)
	// Read the supported-samplerate table so SetSampleRate can match
	// the requested rate against an index.
	rates, err := dev.fetchSampleRates()
	if err != nil {
		// Non-fatal: keep the device usable; SetSampleRate will fall
		// back to index 0.
		dev.rates = nil
	} else {
		dev.rates = rates
	}
	if dev.hydra {
		// Per-rate ADC width and the bandwidth table (see hydraOpenInit;
		// best effort, as libhydrasdr's old-firmware defaults apply
		// without them).
		dev.hydraOpenInit()
	}
	// Packing off, so the stream is the unpacked uint16 this driver
	// converts. The firmware keeps packing while it is powered, whatever
	// the last application left it in; packed samples read as uint16 come
	// out near full scale on every sample, which looks like front-end
	// overload. Best effort, like the rest of open.
	_, _ = t.ControlIn(reqSetPacking, 0, 0, 1, controlTimeoutMs)
	// The descriptor cannot tell an R2 from a Mini (#1428): settle the
	// label from the firmware banner and the rate table just read.
	dev.info.TunerName = d.openedTunerName(desc, t, dev.rates)
	key := modelKey(desc)
	d.markOpen(key, 1)
	dev.onClose = func() { d.markOpen(key, -1) }
	return dev, nil
}

func (d *Driver) refreshDescriptor(current usb.Descriptor) (usb.Descriptor, bool) {
	list, err := d.listDescriptors()
	if err != nil || len(list) == 0 {
		return current, false
	}
	if current.Serial != "" {
		for _, cand := range list {
			if cand.Serial == current.Serial {
				return cand, true
			}
		}
	}
	if current.Path != "" {
		for _, cand := range list {
			if cand.Path == current.Path {
				return cand, true
			}
		}
	}
	return list[0], true
}

func (d *Driver) fallbackSerial(s string, idx int) string {
	if s != "" {
		return s
	}
	return fmt.Sprintf("%s-%02d", d.driverName(), idx)
}

// Device is one opened Airspy.
type Device struct {
	t    usb.Transport
	info sdr.Info
	// hydra marks a HydraSDR RFOne (see hydrasdr.go for what differs).
	hydra bool
	// onClose tells the driver the device is no longer held (model.go).
	onClose func()
	// rateADCBits holds the ADC width the firmware reports per entry of
	// rates (HydraSDR extended sample-rate info; nil = 12-bit for every
	// rate). adcBits is the width for the rate last programmed, which
	// sizes the next stream's real-to-IQ converter. Both guarded by mu.
	rateADCBits []uint8
	adcBits     uint8
	// bandwidths is the HydraSDR firmware's IF filter bandwidth table
	// (Hz; nil on old firmware and on the Airspy). Guarded by mu.
	bandwidths []uint32

	mu        sync.Mutex
	closed    bool
	streaming bool
	// streamDone is closed when the current stream's teardown goroutine
	// finishes (after `streaming` is cleared). A new StreamIQ waits on it
	// so a fast retune can't race the previous stream's async cleanup
	// (#686). Non-nil whenever streaming is true.
	streamDone chan struct{}
	// streamStop is closed by Close to end the current stream through the
	// stream's own teardown, so the consumer's channel closes (#1613). Made
	// with streamDone; closed at most once, since only the Close that set
	// `closed` reaches it.
	streamStop chan struct{}
	rates      []uint32     // supported sample rates, Hz, descending order
	cnv        *iqConverter // real-to-IQ converter, fresh per stream
	// lastReqRate is the IQ rate (Hz) from the most recent SetSampleRate,
	// remembered so ActualSampleRate can report the rate the device will
	// actually deliver after snapping to the firmware's fixed rate table.
	lastReqRate uint32
	// dropped counts IQ chunks the reaper discarded because the primary
	// consumer fell behind (see StreamIQ's onPacket). Mirrors the RTL-SDR
	// purego driver's Device.dropped so a live overrun is visible rather
	// than silently wedging the USB reaper.
	dropped atomic.Uint64
	// streamDeadErr holds the USB error that killed the most recent bulk-IN
	// stream — the error the transport hands to onStreamDead (usb.ErrStreamStalled
	// when the stall watchdog aborted a frozen endpoint, usb.ErrDeviceGone on a
	// disconnect, or a wrapped per-URB error). It was previously discarded, so an
	// operator only ever saw the generic "IQ stream closed unexpectedly" with no
	// cause; StreamDeadCause surfaces it so widebandt2/ccdecoder can name the real
	// reason in the daemon's "IQ stream died" log. Reset to nil at the start of
	// each StreamIQ so a prior death never leaks into a later clean shutdown.
	streamDeadErr atomic.Pointer[error]
}

// StreamDeadCause reports the USB error that terminated the most recent bulk-IN
// stream, or nil if the stream ended cleanly (ctx cancel / Close) or has not
// died. The daemon's IQ-stream retry loop (via widebandt2 / ccdecoder) wraps it
// into ErrIQStreamClosed so the "IQ stream died" log line names the concrete
// cause instead of a generic message. Satisfies the optional
// interface{ StreamDeadCause() error } those consumers probe for.
func (d *Device) StreamDeadCause() error {
	if p := d.streamDeadErr.Load(); p != nil {
		return *p
	}
	return nil
}

// Info implements sdr.Device.
func (d *Device) Info() sdr.Info { return d.info }

// FreqRange reports the Airspy R2/Mini's documented 24 MHz .. 1.8 GHz
// tuning span (sdr.FreqRanger), so a whole-device hunt can sweep it.
func (d *Device) FreqRange() (minHz, maxHz uint32) { return 24_000_000, 1_800_000_000 }

// SetCenterFreq programs the R820T to hz Hz.
func (d *Device) SetCenterFreq(hz uint32) error {
	if d.isClosed() {
		return usb.ErrClosed
	}
	if d.hydra {
		return d.t.ControlOut(reqSetFreq, 0, 0, hydraFreqPayload(hz), controlTimeoutMs)
	}
	payload := make([]byte, 4)
	binary.LittleEndian.PutUint32(payload, hz)
	return d.t.ControlOut(reqSetFreq, 0, 0, payload, controlTimeoutMs)
}

// SetSampleRate programs the firmware so the host-side IQ stream comes
// out at the requested IQ rate (hz).
//
// The Airspy is a real-sampling receiver: the host converter (iqconverter.go)
// translates by Fs/4 and decimates by two. The firmware's rate table
// (fetchSampleRates, i.e. libairspy GET_SAMPLERATES) is in *IQ output* rates —
// what the device delivers after that decimation: an Airspy R2 advertises
// {10 MSPS, 2.5 MSPS}, a Mini {6 MSPS, 3 MSPS}. Selecting a table entry makes
// the firmware stream the real ADC at 2× that rate, which the converter
// decimates back down, so the delivered IQ rate equals the table entry. We
// therefore match the requested IQ rate against the table directly.
//
// The prior code treated the table as 2× "device" rates and multiplied hz by
// two before matching, so ActualSampleRate reported half the rate the hardware
// truly delivered. The daemon (effectiveStreamRate, issue #402) then built its
// down-converters at half rate, the symbol clock ran 2× off, and nothing
// decoded — exactly the Airspy R2-at-10-MS/s no-decode report.
func (d *Device) SetSampleRate(hz uint32) error {
	if d.isClosed() {
		return usb.ErrClosed
	}
	param := d.sampleRateCommandParam(hz)
	_, err := d.t.ControlIn(reqSetSamplerate, 0, param, d.setSamplerateReplyLen(), controlTimeoutMs)
	if err == nil {
		d.mu.Lock()
		d.lastReqRate = hz
		d.adcBits = d.adcBitsForRateLocked(hz)
		d.mu.Unlock()
	}
	return err
}

// ActualSampleRate reports the IQ rate the device will actually deliver for the
// most recent SetSampleRate. The Airspy only streams the discrete rates its
// firmware advertises, so a requested rate the table can't honour (e.g. 6 MS/s
// on an R2 that does 2.5/10) is snapped to the nearest one by
// sampleRateCommandParam — silently changing the delivered rate. Implementing
// this optional sdr.Device extension lets the daemon (effectiveStreamRate) warn
// on the mismatch and build its down-converters from the rate that actually
// arrives, keeping the symbol clock aligned (issue #402). Returns the requested
// rate unchanged when it maps exactly, so correctly-configured rates stay quiet.
func (d *Device) ActualSampleRate() (uint32, error) {
	d.mu.Lock()
	last := d.lastReqRate
	d.mu.Unlock()
	if last == 0 {
		// SetSampleRate hasn't run yet; let the caller fall back to its
		// requested value rather than inventing one.
		return 0, nil
	}
	return d.resolvedIQRate(last), nil
}

// resolvedIQRate returns the IQ rate the firmware delivers for a requested IQ
// rate, mirroring the index decision in sampleRateCommandParam: the advertised
// table holds IQ output rates, so it returns the requested rate when it matches
// a table entry exactly, otherwise the nearest advertised rate. With no rate
// table or a sub-MHz request it returns iqHz unchanged (best effort).
func (d *Device) resolvedIQRate(iqHz uint32) uint32 {
	d.mu.Lock()
	rates := d.rates
	d.mu.Unlock()
	if iqHz < minSamplerateHz || len(rates) == 0 {
		return iqHz
	}
	for _, r := range rates {
		if iqHz == r {
			return iqHz
		}
	}
	return rates[d.closestRateIndex(iqHz)]
}

// sampleRateCommandParam maps a requested IQ rate to the wIndex the firmware
// expects: the index of the advertised IQ rate that matches exactly, the
// nearest table index when it doesn't, or a by-value encoding (iqHz/1000) when
// no table was read.
func (d *Device) sampleRateCommandParam(iqHz uint32) uint16 {
	d.mu.Lock()
	rates := d.rates
	d.mu.Unlock()

	if iqHz >= minSamplerateHz {
		for i, r := range rates {
			if iqHz == r {
				return uint16(i)
			}
		}
		if len(rates) > 0 {
			// Snap to the nearest advertised IQ rate rather than emitting a
			// by-value encoding the firmware may reject.
			return uint16(d.closestRateIndex(iqHz))
		}
		if d.hydra {
			// libhydrasdr's by-value encoding is the REAL ADC rate in kHz
			// (twice the IQ rate) for its IQ sample types.
			return uint16(iqHz * 2 / 1000)
		}
		return uint16(iqHz / 1000)
	}
	return uint16(iqHz)
}

// closestRateIndex returns the index of the advertised IQ sample rate nearest
// iqHz. The Airspy's GET_SAMPLERATES table holds IQ output rates directly (the
// firmware streams the real ADC at twice that rate and the host converter
// decimates by two; see SetSampleRate). If no table is known, it returns 0.
func (d *Device) closestRateIndex(iqHz uint32) int {
	d.mu.Lock()
	rates := d.rates
	d.mu.Unlock()
	if len(rates) == 0 {
		return 0
	}
	best, bestDiff := 0, ^uint32(0)
	for i, r := range rates {
		var diff uint32
		if iqHz > r {
			diff = iqHz - r
		} else {
			diff = r - iqHz
		}
		if diff < bestDiff {
			best, bestDiff = i, diff
		}
	}
	return best
}

// SetGain accepts a single tenth-dB target and distributes it across
// the Airspy's three R820T stages (LNA, mixer, VGA), each 0–15. A
// negative value enables LNA + mixer AGC, matching libairspy's
// "auto" behaviour, and fixes the VGA at a sensible mid-band value.
func (d *Device) SetGain(tenthDB int) error {
	if d.isClosed() {
		return usb.ErrClosed
	}
	if tenthDB < 0 {
		if err := d.setLNAAGC(true); err != nil {
			return err
		}
		if err := d.setMixerAGC(true); err != nil {
			return err
		}
		return d.setVGAGain(defaultVGAGain)
	}
	if err := d.setLNAAGC(false); err != nil {
		return err
	}
	if err := d.setMixerAGC(false); err != nil {
		return err
	}
	lna, mixer, vga := splitAirspyGain(tenthDB)
	if d.hydra && lna > hydraLNAMaxGain {
		lna = hydraLNAMaxGain
	}
	if err := d.setLNAGain(lna); err != nil {
		return err
	}
	if err := d.setMixerGain(mixer); err != nil {
		return err
	}
	return d.setVGAGain(vga)
}

// Documented usable range of a fixed Airspy gain (docs/hardware.md, #1321):
// below it the mixer and VGA sit at or near 0 and the IF can starve.
const (
	gainDocumentedMin = 1200
	gainDocumentedMax = 1350
)

// SetGainElements writes named tuner stages, the per-stage control
// SoapyAirspy offers (issue #1431). Names are LNA, MIX (or MIXER) and VGA,
// any case; each value clamps to 0-15 (the HydraSDR's LNA to 14). Stages
// not named keep what SetGain wrote. It does not touch the AGC switches,
// so `gain: auto` plus a VGA value is AGC on the LNA / mixer with that VGA
// (a mid value under plain auto), and a numeric gain keeps manual mode. An
// unknown name fails before anything is written.
func (d *Device) SetGainElements(elements map[string]int) error {
	if d.isClosed() {
		return usb.ErrClosed
	}
	lna, mix, vga := -1, -1, -1
	for name, value := range elements {
		switch strings.ToUpper(strings.TrimSpace(name)) {
		case "LNA":
			lna = clamp15(value)
		case "MIX", "MIXER":
			mix = clamp15(value)
		case "VGA":
			vga = clamp15(value)
		default:
			return fmt.Errorf("airspy: unknown gain element %q (want LNA, MIX or VGA)", name)
		}
	}
	if d.hydra && lna > hydraLNAMaxGain {
		lna = hydraLNAMaxGain
	}
	if lna >= 0 {
		if err := d.setLNAGain(lna); err != nil {
			return err
		}
	}
	if mix >= 0 {
		if err := d.setMixerGain(mix); err != nil {
			return err
		}
	}
	if vga >= 0 {
		return d.setVGAGain(vga)
	}
	return nil
}

// GainWarning names a fixed gain outside the documented 1200-1350 range,
// with the stage split it produces (issue #1431). The value is still
// applied; this is the startup diagnostic for a receiver that opens,
// accepts its gain and never locks.
func (d *Device) GainWarning(tenthDB int) (string, bool) {
	if tenthDB < 0 {
		return "", false
	}
	lna, mixer, vga := splitAirspyGain(tenthDB)
	if d.hydra && lna > hydraLNAMaxGain {
		lna = hydraLNAMaxGain
	}
	switch {
	case tenthDB < gainDocumentedMin:
		return fmt.Sprintf("fixed gain %d is below the documented %d-%d range: it sets LNA %d / MIX %d / VGA %d, "+
			"which can starve the mixer and IF so nothing locks. Raise gain toward %d-%d, or set gain_elements for per-stage control",
			tenthDB, gainDocumentedMin, gainDocumentedMax, lna, mixer, vga, gainDocumentedMin, gainDocumentedMax), true
	case tenthDB > gainDocumentedMax:
		return fmt.Sprintf("fixed gain %d is above the maximum %d: it is clamped to LNA %d / MIX %d / VGA %d",
			tenthDB, gainDocumentedMax, lna, mixer, vga), true
	}
	return "", false
}

// splitAirspyGain distributes a tenth-dB target across the three R820T
// gain stages. Each step covers roughly 3 dB; remaining gain rolls
// from LNA → mixer → VGA. Values clamp to 0–15 per stage.
func splitAirspyGain(tenthDB int) (lna, mixer, vga int) {
	const step = 30 // tenths of dB per stage unit
	lna = clamp15(tenthDB / step)
	mixer = clamp15((tenthDB - lna*step) / step)
	vga = clamp15((tenthDB - lna*step - mixer*step) / step)
	return
}

func clamp15(v int) int {
	if v < 0 {
		return 0
	}
	if v > 15 {
		return 15
	}
	return v
}

func (d *Device) setLNAGain(v int) error {
	_, err := d.t.ControlIn(reqSetLNAGain, 0, uint16(v), 1, controlTimeoutMs)
	return err
}
func (d *Device) setMixerGain(v int) error {
	_, err := d.t.ControlIn(reqSetMixerGain, 0, uint16(v), 1, controlTimeoutMs)
	return err
}
func (d *Device) setVGAGain(v int) error {
	_, err := d.t.ControlIn(reqSetVGAGain, 0, uint16(v), 1, controlTimeoutMs)
	return err
}
func (d *Device) setLNAAGC(on bool) error {
	v := uint16(0)
	if on {
		v = 1
	}
	_, err := d.t.ControlIn(reqSetLNAAGC, 0, v, 1, controlTimeoutMs)
	return err
}
func (d *Device) setMixerAGC(on bool) error {
	v := uint16(0)
	if on {
		v = 1
	}
	_, err := d.t.ControlIn(reqSetMixerAGC, 0, v, 1, controlTimeoutMs)
	return err
}

// SetPPM is a no-op for Airspy — the Si5351C reference clock is
// internally trimmed and the libairspy protocol carries no PPM.
func (d *Device) SetPPM(int) error { return nil }

// SetBiasTee toggles the bias-T on the antenna SMA.
func (d *Device) SetBiasTee(enable bool) error {
	if d.isClosed() {
		return usb.ErrClosed
	}
	v := uint16(0)
	if enable {
		v = 1
	}
	if d.hydra {
		return d.t.ControlOut(reqSetRFBias, 0, v, nil, controlTimeoutMs)
	}
	portPin := (biasTeeGPIOPort << 5) | biasTeeGPIOPin
	return d.t.ControlOut(reqGPIOWrite, v, portPin, nil, controlTimeoutMs)
}

// streamBufferLatency is how much IQ the stream channels are sized to hold at
// the stream's rate (#1321). Same value as the RTL-SDR driver's, soapyremote's
// streamBufferLatency and iqtap's SubBufferLatency (#1242: size buffers by
// time, not by chunk count).
const streamBufferLatency = 400 * time.Millisecond

// minStreamChanDepth is the floor for the output channel, and the depth when
// the rate is unknown (SetSampleRate not yet called).
const minStreamChanDepth = 8

// streamDepthFor sizes a stream channel to hold streamBufferLatency of IQ at
// iqRateHz in chunks of iqPerChunk samples, never fewer than
// minStreamChanDepth.
func streamDepthFor(iqRateHz uint32, iqPerChunk int) int {
	if iqRateHz == 0 || iqPerChunk <= 0 {
		return minStreamChanDepth
	}
	depth := int(math.Ceil(streamBufferLatency.Seconds() * float64(iqRateHz) / float64(iqPerChunk)))
	return max(depth, minStreamChanDepth)
}

// lastRequestedRate returns the IQ rate from the most recent SetSampleRate
// (0 before one).
func (d *Device) lastRequestedRate() uint32 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.lastReqRate
}

// StreamIQ flips the receiver on and starts the bulk-IN reaper,
// delivering one complex64 chunk per URB.
func (d *Device) StreamIQ(ctx context.Context) (<-chan []complex64, error) {
	d.mu.Lock()
	for {
		if d.closed {
			d.mu.Unlock()
			return nil, usb.ErrClosed
		}
		if !d.streaming {
			break
		}
		// A previous stream is still tearing down (its ctx was cancelled
		// by a retune). Wait it out instead of failing fast with
		// "stream already active" (#686). The hardware is single-stream
		// and the prior teardown completes promptly; the wait is bounded
		// by this call's ctx so shutdown can't hang here.
		done := d.streamDone
		d.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		d.mu.Lock()
	}
	d.streaming = true
	done := make(chan struct{})
	d.streamDone = done
	stop := make(chan struct{})
	d.streamStop = stop
	d.mu.Unlock()

	// Clear any cause recorded by a previous stream's death so it can't be
	// misattributed to this session (e.g. a later clean ctx-cancel shutdown).
	d.streamDeadErr.Store(nil)

	// Fresh real-to-IQ converter per stream so filter memory never carries
	// over from a previous session. The device streams bare real samples;
	// the converter turns them into complex baseband (see iqconverter.go).
	d.mu.Lock()
	adcBits := d.adcBits
	d.mu.Unlock()
	d.cnv = newIQConverterADC(adcBits)

	if err := d.setReceiver(receiverModeOn); err != nil {
		d.mu.Lock()
		d.streaming = false
		d.mu.Unlock()
		close(done)
		return nil, fmt.Errorf("%s: receiver on: %w", d.info.Driver, err)
	}
	if d.hydra {
		// The firmware picks its own IF bandwidth when RX starts; set the
		// one that fits the sample rate, as libhydrasdr's start_rx does.
		d.applyHydraBandwidth()
	}

	// Capture the fresh converter as a local so the converter goroutine never
	// reads the d.cnv field: a fast retune (#686) may reassign d.cnv for the
	// next stream while this one is still draining.
	cnv := d.cnv

	// Decouple USB reaping from the (heavy, sequential) real→IQ conversion. On
	// macOS the transport delivers each bulk-IN payload from one of
	// usb.DefaultRingBuffers (32) concurrent reaper goroutines, each of which
	// re-posts its next ReadPipe only after onPacket returns. When onPacket ran
	// the FIR conversion inline (as it used to), the reapers serialised on the
	// converter's mutex and stopped re-posting reads; at 10 MS/s (~40 MB/s) the
	// host controller's outstanding-transfer queue then collapsed and macOS
	// aborted the pipe with kIOReturnAborted (surfaced as
	// "usb: ReadPipe: 0xe00002eb"). So onPacket now only copies the raw payload
	// and hands it to a single converter goroutine, returning immediately so the
	// reaper re-posts at once and the queue stays full. Linux uses one in-order
	// reaper so it never hit this, but the split is harmless there.
	//
	// Both channels are sized by TIME at the stream's rate (#1321), not by a
	// fixed chunk count: a URB is only usb.DefaultBufferLen (16 KiB) = 4096 IQ
	// samples, so the old 8-deep `out` held ~11 ms at 3 MS/s (~3 ms at 10 MS/s)
	// and any consumer pause longer than that (a GC cycle, a TETRA resync, the
	// Pi's scheduler) shed live IQ even with the CPU mostly idle.
	depth := streamDepthFor(d.resolvedIQRate(d.lastRequestedRate()), cnv.iqSamplesPerChunk(usb.DefaultBufferLen))
	out := make(chan []complex64, depth)
	// rawCh carries copied raw payloads to the converter. Never shallower than
	// the in-flight URB count (DefaultRingBuffers) so a whole ring completing at
	// once enqueues without shedding; time-sized like `out` so a converter
	// pause is absorbed too.
	rawCh := make(chan *[]byte, max(depth, usb.DefaultRingBuffers))
	// Per-stream pool of raw byte buffers so a copied payload can outlive the
	// reaper's slot buffer (reused on the next ReadPipe) without per-URB GC
	// churn. Per-stream so it is collected with the stream and never aliases a
	// previous session's buffers.
	pool := &sync.Pool{New: func() any { b := make([]byte, usb.DefaultBufferLen); return &b }}
	converterDone := make(chan struct{})

	onPacket := func(buf []byte) {
		// Runs on up to 32 concurrent reaper threads (macOS); it MUST NOT block —
		// a blocked reaper stops re-posting ReadPipe (see above). Copy the payload
		// (darwin overwrites the reaper's slot buffer on the next read) and hand
		// it off; shed on a full rawCh rather than block.
		bp := pool.Get().(*[]byte)
		b := *bp
		if cap(b) < len(buf) {
			b = make([]byte, len(buf))
		}
		b = b[:len(buf)]
		copy(b, buf)
		*bp = b
		select {
		case rawCh <- bp:
		default:
			// Converter fell behind. Return the buffer, drop the chunk, and
			// surface it: the daemon's IQ-drop observer bumps iq_underruns_total
			// and emits a rate-limited "host can't keep up — lower
			// sdr.sample_rate" WARN.
			pool.Put(bp)
			d.dropped.Add(1)
			sdr.NotifyIQDrop(d.info)
		}
	}

	// Single converter goroutine: it owns processRaw (so conversion runs in
	// packet order, uncontended) and is the sole sender to — and closer of —
	// `out`, so there is no send-on-closed or double-close.
	go func() {
		defer close(converterDone)
		defer close(out)
		for bp := range rawCh {
			samples := cnv.processRaw(*bp)
			pool.Put(bp)
			select {
			case out <- samples:
			default:
				d.dropped.Add(1)
				sdr.NotifyIQDrop(d.info)
			}
		}
	}()

	// streamDead fires (exactly once, via streamDeadOnce) when the USB reaper
	// exits without StopBulkIn being called — every URB died of an unrecoverable
	// error. The cleanup goroutine below treats it just like a ctx-cancel: tear
	// the stream down so the IQ consumer sees a real EOF instead of hanging
	// forever (issue #345).
	streamDead := make(chan struct{})
	var streamDeadOnce sync.Once
	onStreamDead := func(cause error) {
		streamDeadOnce.Do(func() {
			// Record the killing error before closing streamDead so it is visible
			// by the time the converter closes `out` and the IQ consumer observes
			// EOF. StreamDeadCause exposes it so the daemon log names the real
			// cause instead of a generic message.
			if cause != nil {
				d.streamDeadErr.Store(&cause)
			}
			close(streamDead)
		})
	}
	if err := d.t.StartBulkIn(bulkInEP, usb.DefaultRingBuffers, usb.DefaultBufferLen, onPacket, onStreamDead); err != nil {
		_ = d.setReceiver(receiverModeOff)
		// Unwind the converter goroutine started above.
		close(rawCh)
		<-converterDone
		d.mu.Lock()
		d.streaming = false
		d.mu.Unlock()
		close(done)
		return nil, fmt.Errorf("%s: start bulk-in: %w", d.info.Driver, err)
	}

	go func() {
		defer close(done)
		select {
		case <-ctx.Done():
		case <-streamDead:
		case <-stop:
			// Close, under a stream whose consumer is still reading: the
			// pool reopening the SDR (#1613). Name it, so the consumer's
			// "IQ stream died" line has a reason; a stream whose own
			// context has ended as well is an ordinary shutdown.
			if ctx.Err() == nil {
				cause := fmt.Errorf("%s: device closed while streaming", d.info.Driver)
				d.streamDeadErr.CompareAndSwap(nil, &cause)
			}
		}
		// StopBulkIn is the barrier: after it returns, no reaper onPacket is
		// running or will run again, so closing rawCh cannot race a send.
		_ = d.t.StopBulkIn()
		_ = d.setReceiver(receiverModeOff)
		close(rawCh)
		<-converterDone // converter drains rawCh, closes out, then exits
		d.mu.Lock()
		d.streaming = false
		d.mu.Unlock()
	}()
	return out, nil
}

// Close stops any active stream and releases the USB handle.
//
// A stream that is running is ended through its own teardown (StreamIQ's
// goroutine), which stops the bulk-IN ring, turns the receiver off and closes
// the consumer's channel; Close waits for that before the transport goes. It
// used to stop the ring itself. That keeps the transport from reporting the
// stream dead, and the teardown waited only for that report or for the
// caller's context, so a consumer whose context outlives the device (the
// wideband engine, when the pool reopened its SDR under it) was left on a
// channel that never closed and never delivered again (#1613).
func (d *Device) Close() error {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return nil
	}
	d.closed = true
	var stop, done chan struct{}
	if d.streaming {
		stop, done = d.streamStop, d.streamDone
	}
	d.mu.Unlock()
	if d.onClose != nil {
		d.onClose()
	}
	if stop != nil {
		close(stop)
		<-done
	}
	_ = d.t.ReleaseInterface(0)
	return d.t.Close()
}

func (d *Device) isClosed() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.closed
}

func (d *Device) setReceiver(mode uint16) error {
	return d.t.ControlOut(reqReceiverMode, mode, 0, nil, controlTimeoutMs)
}

// fetchSampleRates reads the firmware's supported-rate table. libairspy's
// protocol: GET_SAMPLERATES with wIndex=0 returns a u32 count;
// GET_SAMPLERATES with wIndex=count returns count×u32 rates.
func (d *Device) fetchSampleRates() ([]uint32, error) {
	cntBytes, err := d.t.ControlIn(reqGetSamplerates, 0, 0, 4, controlTimeoutMs)
	if err != nil {
		return nil, err
	}
	if len(cntBytes) < 4 {
		return nil, fmt.Errorf("airspy: short samplerate count (%d bytes)", len(cntBytes))
	}
	count := binary.LittleEndian.Uint32(cntBytes)
	if count == 0 || count > 32 {
		return nil, fmt.Errorf("airspy: implausible samplerate count %d", count)
	}
	listBytes, err := d.t.ControlIn(reqGetSamplerates, 0, uint16(count), int(count*4), controlTimeoutMs)
	if err != nil {
		return nil, err
	}
	if len(listBytes) < int(count*4) {
		return nil, fmt.Errorf("airspy: short samplerate list (%d/%d bytes)", len(listBytes), count*4)
	}
	rates := make([]uint32, count)
	for i := range rates {
		rates[i] = binary.LittleEndian.Uint32(listBytes[4*i:])
	}
	return rates, nil
}
