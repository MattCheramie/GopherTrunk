// Package hackrf is a pure-Go driver for the Great Scott Gadgets HackRF
// One software-defined radio, implementing the [sdr.Driver] and
// [sdr.Device] interfaces.
//
// It speaks the libhackrf USB vendor protocol directly over the shared
// pure-Go USB transport at internal/sdr/rtlsdr/usb — the same transport
// that backs the RTL-SDR driver — so no CGO and no libhackrf are
// pulled into the build. Real-hardware validation against an attached
// HackRF One is a documented follow-up; the in-package tests exercise
// the wire protocol against a usb.MockTransport.
//
// Sample format: HackRF delivers signed 8-bit interleaved IQ
// (I,Q,I,Q,…) on bulk endpoint 0x81 once SET_TRANSCEIVER_MODE has been
// flipped to receive. Each pair is converted to a complex64 sample
// with components in roughly [-1, 1].
package hackrf

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/rtlsdr/usb"
)

// USB VIDs/PIDs. The HackRF firmware enumerates the device on this VID
// across several PID variants — One, Jawbreaker prototype, Rad1o.
const (
	vidHackRF       uint16 = 0x1d50
	pidHackRFOne    uint16 = 0x6089
	pidHackRFJawbrk uint16 = 0x604b
	pidHackRFRad1o  uint16 = 0xcc15
)

// libhackrf vendor request opcodes (subset — only the calls this
// driver actually issues; matches host/libhackrf/src/hackrf.h).
const (
	reqSetTransceiverMode  uint8 = 1
	reqSampleRateSet       uint8 = 6
	reqBasebandFilterBwSet uint8 = 7
	reqBoardIDRead         uint8 = 14
	reqVersionStringRead   uint8 = 15
	reqSetFreq             uint8 = 16
	reqAmpEnable           uint8 = 17
	reqSetLNAGain          uint8 = 19
	reqSetVGAGain          uint8 = 20
	reqAntennaEnable       uint8 = 23
	// reqFPGAWriteReg / reqFPGAReadReg access the HackRF Pro gateware's
	// registers over the FPGA SPI interface (libhackrf
	// HACKRF_VENDOR_REQUEST_FPGA_WRITE_REG / _READ_REG). Write carries
	// the value in wValue and the register number in wIndex; read
	// carries the register in wIndex and returns one byte. Pro-only.
	reqFPGAWriteReg uint8 = 49
	reqFPGAReadReg  uint8 = 50
	// reqSetNarrowbandFilter toggles the HackRF Pro's switchable
	// narrowband anti-alias filter (libhackrf
	// HACKRF_VENDOR_REQUEST_SET_NARROWBAND_FILTER). Pro-only: older
	// boards stall the request, so callers must gate it behind isPro.
	reqSetNarrowbandFilter uint8 = 53
)

// boardIDPraline is the hackrf_board_id value the HackRF Pro ("Praline")
// firmware reports via reqBoardIDRead. It gates the Pro-only vendor
// requests (e.g. the narrowband filter).
const boardIDPraline uint8 = 5

// HackRF Pro gateware control register. The Pro's default (8-bit) RX
// gateware exposes a control register at index 1 whose bit 0 enables an
// FPGA-side DC-offset blocker — the zero-IF LO self-mixing spike that
// otherwise sits dead-centre in the passband and corrupts an on-channel-
// tuned C4FM eye. Confirmed on hardware: enabling it drops the measured
// |DC| of the raw IQ stream from several counts to zero. Other bits in
// the register (e.g. a TX trigger enable) are left untouched via a
// read-modify-write.
const (
	gatewareRegControl     uint8 = 1
	gatewareCtrlDCBlockBit uint8 = 1 << 0
)

// pidProductNames maps each known HackRF USB PID to the canonical
// product label we surface in sdr.Info. USB descriptor strings vary
// across vendors and firmware builds; the PID is the stable identity.
var pidProductNames = map[uint16]string{
	pidHackRFOne:    "HackRF One",
	pidHackRFJawbrk: "HackRF Jawbreaker",
	pidHackRFRad1o:  "Rad1o",
}

// boardIDNames mirrors libhackrf's enum hackrf_board_id values. Read
// from the firmware via reqBoardIDRead at open-time; takes precedence
// over the PID-based lookup so a flashed-with-the-wrong-firmware unit
// still reports what's actually running on the board.
var boardIDNames = map[uint8]string{
	0:   "Jellybean",
	1:   "HackRF Jawbreaker",
	2:   "HackRF One",
	3:   "Rad1o",
	4:   "HackRF One R9",
	5:   "HackRF Pro",
	255: "Invalid",
}

const (
	transceiverModeOff     uint16 = 0
	transceiverModeReceive uint16 = 1

	bulkInEP   byte = 0x81
	driverName      = "hackrf"

	defaultSampleRateHz uint32 = 8_000_000
	defaultLNAGainDB           = 16
	defaultVGAGainDB           = 20
	controlTimeoutMs           = 1000
)

// gainPresetsTenthDB are indicative tenth-dB gain values surfaced in
// sdr.Info.Gains so `sdr list --probe` and the web UI can offer the
// operator a ladder to pick from (0–56 dB). SetGain also accepts any
// free-form tenth-dB value. Shared by Enumerate and Open so a probed
// (opened) device reports the same ladder an enumerated one does —
// otherwise `--probe` showed an empty list.
var gainPresetsTenthDB = []int{0, 80, 160, 240, 320, 400, 480, 560}

// Driver implements sdr.Driver for HackRF.
type Driver struct {
	enum usb.Enumerator

	mu     sync.Mutex
	cached []usb.Descriptor
}

// New returns a Driver that enumerates through the supplied USB
// backend. Pass nil to use the platform default enumerator.
func New(enum usb.Enumerator) *Driver {
	if enum == nil {
		enum = usb.DefaultEnumerator()
	}
	return &Driver{enum: enum}
}

// Name implements sdr.Driver.
func (d *Driver) Name() string { return driverName }

// Enumerate scans every HackRF PID variant and returns an sdr.Info per
// detected device. The descriptor list is cached so a subsequent Open
// reuses the same ordering.
func (d *Driver) Enumerate() ([]sdr.Info, error) {
	descs := make([]usb.Descriptor, 0)
	for _, pid := range []uint16{pidHackRFOne, pidHackRFJawbrk, pidHackRFRad1o} {
		found, err := d.enum.List(vidHackRF, pid)
		if err != nil {
			return nil, fmt.Errorf("hackrf: enumerate pid=%04x: %w", pid, err)
		}
		descs = append(descs, found...)
	}
	d.mu.Lock()
	d.cached = descs
	d.mu.Unlock()

	out := make([]sdr.Info, len(descs))
	for i, desc := range descs {
		serial := desc.Serial
		if serial == "" {
			serial = fmt.Sprintf("hackrf-%02d", i)
		}
		out[i] = sdr.Info{
			Driver:       driverName,
			Index:        i,
			Serial:       serial,
			Manufacturer: desc.Manufacturer,
			Product:      productForPID(desc.PID, desc.Product),
			TunerName:    "MAX2839+MAX5864",
			Gains:        gainPresetsTenthDB,
		}
	}
	return out, nil
}

// productForPID returns the canonical HackRF product label for pid,
// falling back to the USB descriptor's Product string when the PID
// isn't in our table (defensive against future firmware revisions
// that ship under a new PID).
func productForPID(pid uint16, fallback string) string {
	if name, ok := pidProductNames[pid]; ok {
		return name
	}
	if fallback != "" {
		return fallback
	}
	return "HackRF"
}

// VIDPID is one USB identity the HackRF driver matches, exposed so
// `gophertrunk sdr doctor` can include HackRF in its driver-binding
// diagnostics. Mirrors the shape of purego.VIDPID so the doctor command
// can aggregate every pure-Go USB SDR into one report.
type VIDPID struct {
	VID  uint16
	PID  uint16
	Name string
}

// KnownVIDPIDs returns the HackRF USB VID/PID variants this driver
// matches, in the same order Enumerate scans them. Used by `sdr doctor`
// to report which Windows function driver (WinUSB vs other) is bound to
// a connected HackRF — the in-box default is usually WinUSB via the
// device's WCID descriptor, but a wrong binding shows up here.
func KnownVIDPIDs() []VIDPID {
	return []VIDPID{
		{vidHackRF, pidHackRFOne, pidProductNames[pidHackRFOne]},
		{vidHackRF, pidHackRFJawbrk, pidProductNames[pidHackRFJawbrk]},
		{vidHackRF, pidHackRFRad1o, pidProductNames[pidHackRFRad1o]},
	}
}

// Open claims the device at idx and returns an sdr.Device. The caller
// is responsible for calling Close.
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
		return nil, fmt.Errorf("hackrf: index %d out of range", idx)
	}
	desc := cached[idx]
	t, err := d.enum.Open(desc)
	if err != nil {
		return nil, fmt.Errorf("hackrf: open %s: %w", desc.Path, err)
	}
	if err := t.ClaimInterface(0); err != nil {
		_ = t.Close()
		return nil, fmt.Errorf("hackrf: claim interface 0: %w", err)
	}
	serial := desc.Serial
	if serial == "" {
		serial = fmt.Sprintf("hackrf-%02d", idx)
	}
	// Best-effort: ask the firmware which board it actually is and
	// what version it's running. Either readback may fail on older
	// firmware — fall through to the PID-derived product name and a
	// plain TunerName when that happens.
	product := productForPID(desc.PID, desc.Product)
	isPro := false
	if bid, err := readBoardID(t); err == nil {
		if name, ok := boardIDNames[bid]; ok && name != "" {
			product = name
		}
		isPro = bid == boardIDPraline
	}
	tuner := "MAX2839+MAX5864"
	if version, err := readVersionString(t); err == nil && version != "" {
		if isPortaPack(version) {
			product += " + PortaPack"
		}
		tuner = fmt.Sprintf("MAX2839+MAX5864 (fw %s)", version)
	}
	return &Device{
		t:     t,
		isPro: isPro,
		info: sdr.Info{
			Driver:       driverName,
			Index:        idx,
			Serial:       serial,
			Manufacturer: desc.Manufacturer,
			Product:      product,
			TunerName:    tuner,
			// Carry the gain ladder onto the opened device so dev.Info()
			// (used by `sdr list --probe`) reports it, not an empty list.
			Gains: gainPresetsTenthDB,
		},
	}, nil
}

// readBoardID issues a BOARD_ID_READ vendor request and returns the
// firmware's self-reported board enum value. A single byte is enough
// — we tolerate longer replies for forward compatibility.
func readBoardID(t usb.Transport) (uint8, error) {
	reply, err := t.ControlIn(reqBoardIDRead, 0, 0, 1, controlTimeoutMs)
	if err != nil {
		return 0, err
	}
	if len(reply) == 0 {
		return 0, fmt.Errorf("hackrf: empty board-id reply")
	}
	return reply[0], nil
}

// readVersionString fetches the firmware's printable version string
// (typically a git describe like "git-2024.02.1" or, on Mayhem builds,
// something containing "portapack"/"mayhem"). Trailing NUL padding
// and non-printable bytes are stripped.
func readVersionString(t usb.Transport) (string, error) {
	reply, err := t.ControlIn(reqVersionStringRead, 0, 0, 255, controlTimeoutMs)
	if err != nil {
		return "", err
	}
	return cleanVersionString(reply), nil
}

func cleanVersionString(buf []byte) string {
	end := len(buf)
	for i, b := range buf {
		if b == 0 {
			end = i
			break
		}
	}
	out := make([]byte, 0, end)
	for _, b := range buf[:end] {
		if b >= 0x20 && b < 0x7f {
			out = append(out, b)
		}
	}
	return strings.TrimSpace(string(out))
}

// isPortaPack reports whether v looks like a PortaPack/Mayhem firmware
// string. Both spellings appear in the wild — official PortaPack
// builds tag themselves, and the community Mayhem fork keeps its own
// name. We match either.
func isPortaPack(v string) bool {
	lv := strings.ToLower(v)
	return strings.Contains(lv, "portapack") || strings.Contains(lv, "mayhem")
}

// Device is one opened HackRF.
type Device struct {
	t    usb.Transport
	info sdr.Info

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
	sampleRate uint32
	// isPro is set when the firmware reports board ID 5 (Praline /
	// HackRF Pro). It gates Pro-only vendor requests such as the
	// narrowband filter, which older boards would stall.
	isPro bool
	// rfAmp records the opt-in rf_amp device option (sdr.RFAmper). When set,
	// the "auto" gain preset enables the front-end RF amp; default off so a
	// front end near a strong transmitter is not overloaded. Applied
	// immediately by SetRFAmp and re-asserted by SetGain's auto path.
	rfAmp bool
}

// Info implements sdr.Device.
func (d *Device) Info() sdr.Info { return d.info }

// hackRFMaxTuneHz is the top of the HackRF's documented tuning range.
const hackRFMaxTuneHz = 6_000_000_000

// FreqRangeHz reports the HackRF's documented tuning span, 1 MHz to 6 GHz
// (sdr.WideFreqRanger).
func (d *Device) FreqRangeHz() (minHz, maxHz uint64) { return 1_000_000, hackRFMaxTuneHz }

// FreqRange is FreqRangeHz clamped to what SetCenterFreq can carry
// (sdr.FreqRanger), for callers that tune only through SetCenterFreq.
func (d *Device) FreqRange() (minHz, maxHz uint32) { return 1_000_000, sdr.MaxNarrowTuneHz }

// SetCenterFreq programs the synthesizer to the requested frequency, in Hz.
func (d *Device) SetCenterFreq(hz uint32) error { return d.SetCenterFreqHz(uint64(hz)) }

// SetCenterFreqHz programs the synthesizer to a frequency in Hz up to 6 GHz
// (sdr.WideTuner). libhackrf's SET_FREQ carries the MHz and the
// Hz remainder as two 32-bit words, so the wire has no 4.29 GHz limit.
func (d *Device) SetCenterFreqHz(hz uint64) error {
	if d.isClosed() {
		return usb.ErrClosed
	}
	if hz > hackRFMaxTuneHz {
		return fmt.Errorf("hackrf: %.6f MHz is above the HackRF's 6000 MHz", float64(hz)/1e6)
	}
	payload := make([]byte, 8)
	binary.LittleEndian.PutUint32(payload[0:4], uint32(hz/1_000_000))
	binary.LittleEndian.PutUint32(payload[4:8], uint32(hz%1_000_000))
	return d.t.ControlOut(reqSetFreq, 0, 0, payload, controlTimeoutMs)
}

// SetSampleRate programs the baseband sampler. libhackrf encodes the
// rate as a numerator/divider pair; this driver always uses a divider
// of 1 so the host sees exactly the requested rate.
func (d *Device) SetSampleRate(hz uint32) error {
	if d.isClosed() {
		return usb.ErrClosed
	}
	if hz == 0 {
		hz = defaultSampleRateHz
	}
	payload := make([]byte, 8)
	binary.LittleEndian.PutUint32(payload[0:4], hz)
	binary.LittleEndian.PutUint32(payload[4:8], 1)
	if err := d.t.ControlOut(reqSampleRateSet, 0, 0, payload, controlTimeoutMs); err != nil {
		return err
	}
	// The baseband-filter cutoff tracks the sample rate; matching it
	// to ~75 % of the rate avoids aliasing.
	bw := uint32(float64(hz) * 0.75)
	bwBytes := make([]byte, 4)
	binary.LittleEndian.PutUint32(bwBytes, bw)
	_ = d.t.ControlOut(reqBasebandFilterBwSet,
		uint16(bw&0xFFFF), uint16(bw>>16), nil, controlTimeoutMs)
	d.mu.Lock()
	d.sampleRate = hz
	d.mu.Unlock()
	return nil
}

// SetGain accepts a single tenth-dB target and distributes it across
// the HackRF's three gain stages (RF amp on/off, LNA 0–40 dB in 8 dB
// steps, VGA 0–62 dB in 2 dB steps). A negative value selects a
// hardware-friendly preset (amp off, LNA 16 dB, VGA 20 dB) — the
// HackRF has no true AGC, so "auto" maps to a sane fixed split.
func (d *Device) SetGain(tenthDB int) error {
	if d.isClosed() {
		return usb.ErrClosed
	}
	lna, vga, amp := splitGain(tenthDB)
	// On the "auto" preset the front-end RF amp follows the opt-in rf_amp
	// device option (default off). The amp lowers the noise figure for weak
	// signals but adds ~14 dB ahead of everything, so it is off by default to
	// avoid overloading a front end near a strong transmitter (the SDRTrunk
	// default is amp-on, but it is toggleable there too). Manual (positive)
	// gain targets keep the amp off, matching the pre-rf_amp behaviour.
	if tenthDB < 0 && d.rfAmp {
		amp = true
	}
	if err := d.amp(amp); err != nil {
		return err
	}
	if err := d.setLNAGain(lna); err != nil {
		return err
	}
	return d.setVGAGain(vga)
}

// splitGain maps an SDR-interface tenth-dB target to the HackRF's
// (LNA, VGA, AMP-on) triple. LNA must be a multiple of 8; VGA a
// multiple of 2.
func splitGain(tenthDB int) (lna, vga int, amp bool) {
	if tenthDB < 0 {
		return defaultLNAGainDB, defaultVGAGainDB, false
	}
	target := tenthDB / 10
	lna = (target / 8) * 8
	if lna > 40 {
		lna = 40
	}
	rem := target - lna
	vga = (rem / 2) * 2
	if vga > 62 {
		vga = 62
	}
	return lna, vga, false
}

func (d *Device) setLNAGain(db int) error {
	if db < 0 {
		db = 0
	}
	if db > 40 {
		db = 40
	}
	// libhackrf returns 1 byte of status (0=fail, 1=ok). We don't
	// fail on a missing status byte — the request itself succeeding
	// means the gain landed.
	_, err := d.t.ControlIn(reqSetLNAGain, 0, uint16(db), 1, controlTimeoutMs)
	return err
}

func (d *Device) setVGAGain(db int) error {
	if db < 0 {
		db = 0
	}
	if db > 62 {
		db = 62
	}
	_, err := d.t.ControlIn(reqSetVGAGain, 0, uint16(db), 1, controlTimeoutMs)
	return err
}

func (d *Device) amp(on bool) error {
	v := uint16(0)
	if on {
		v = 1
	}
	return d.t.ControlOut(reqAmpEnable, v, 0, nil, controlTimeoutMs)
}

// SetRFAmp toggles the HackRF's front-end RF amplifier and records the
// choice (sdr.RFAmper) so the "auto" gain preset re-asserts it on a later
// retune. It applies the state immediately, independent of SetGain
// ordering at pool setup. The amp lowers the noise figure for weak signals
// at the cost of ~14 dB of gain ahead of everything, so it is opt-in via
// the rf_amp device option and off by default.
func (d *Device) SetRFAmp(enable bool) error {
	if d.isClosed() {
		return usb.ErrClosed
	}
	d.rfAmp = enable
	return d.amp(enable)
}

// SetPPM is a no-op for HackRF — the Si5351C reference clock is
// internally trimmed and the protocol carries no PPM correction.
func (d *Device) SetPPM(int) error { return nil }

// SetBiasTee toggles the +3.3 V antenna-port bias for external LNAs.
func (d *Device) SetBiasTee(enable bool) error {
	if d.isClosed() {
		return usb.ErrClosed
	}
	v := uint16(0)
	if enable {
		v = 1
	}
	return d.t.ControlOut(reqAntennaEnable, v, 0, nil, controlTimeoutMs)
}

// SetNarrowbandFilter toggles the HackRF Pro's switchable narrowband
// anti-alias filter (sdr.NarrowbandFilterer). Engaging it tightens
// adjacent-channel rejection for narrowband signals — e.g. 12.5 kHz P25
// voice channels — at the cost of usable RF bandwidth. It is Pro-only:
// on any other board the request would stall the control endpoint, so
// this returns an error there rather than sending it, letting the pool
// warn that the operator asked for a filter the hardware doesn't have.
func (d *Device) SetNarrowbandFilter(enable bool) error {
	if d.isClosed() {
		return usb.ErrClosed
	}
	if !d.isPro {
		return fmt.Errorf("hackrf: narrowband filter requires a HackRF Pro (board ID %d); this device is %q", boardIDPraline, d.info.Product)
	}
	v := uint16(0)
	if enable {
		v = 1
	}
	return d.t.ControlOut(reqSetNarrowbandFilter, v, 0, nil, controlTimeoutMs)
}

// fpgaReadRegister reads one HackRF Pro gateware register over the FPGA
// SPI interface (vendor request 50: register in wIndex, one byte back).
func (d *Device) fpgaReadRegister(reg uint8) (uint8, error) {
	buf, err := d.t.ControlIn(reqFPGAReadReg, 0, uint16(reg), 1, controlTimeoutMs)
	if err != nil {
		return 0, err
	}
	if len(buf) < 1 {
		return 0, fmt.Errorf("hackrf: FPGA read reg %d: short read (%d bytes)", reg, len(buf))
	}
	return buf[0], nil
}

// fpgaWriteRegister writes one HackRF Pro gateware register over the FPGA
// SPI interface (vendor request 49: value in wValue, register in wIndex).
func (d *Device) fpgaWriteRegister(reg, value uint8) error {
	return d.t.ControlOut(reqFPGAWriteReg, uint16(value), uint16(reg), nil, controlTimeoutMs)
}

// SetFPGADCBlock toggles the HackRF Pro's FPGA-side DC-offset blocker
// (sdr.FPGADCBlocker) — the gateware control register's bit 0. It
// removes the zero-IF DC spike in hardware, before the sample stream
// even leaves the device, which clears an on-channel-tuned C4FM eye that
// the centre spur would otherwise corrupt. A read-modify-write preserves
// the register's other bits. It is Pro-only: the gateware register space
// doesn't exist on other boards, so this errors there rather than
// writing to a register that isn't the one it names.
func (d *Device) SetFPGADCBlock(enable bool) error {
	if d.isClosed() {
		return usb.ErrClosed
	}
	if !d.isPro {
		return fmt.Errorf("hackrf: FPGA DC blocker requires a HackRF Pro (board ID %d); this device is %q", boardIDPraline, d.info.Product)
	}
	cur, err := d.fpgaReadRegister(gatewareRegControl)
	if err != nil {
		return fmt.Errorf("hackrf: read gateware control register: %w", err)
	}
	next := cur
	if enable {
		next |= gatewareCtrlDCBlockBit
	} else {
		next &^= gatewareCtrlDCBlockBit
	}
	if next == cur {
		return nil
	}
	return d.fpgaWriteRegister(gatewareRegControl, next)
}

// streamBufferLatency is how much IQ the stream channel holds at the stream's
// rate (#1375): the value the Airspy (#1321), RTL-SDR, soapyremote and iio
// drivers use, and iqtap's SubBufferLatency (#1242: size buffers by time, not
// by chunk count).
const streamBufferLatency = 400 * time.Millisecond

// minStreamChanDepth is the floor for the stream channel, and its depth while
// the rate is unknown.
const minStreamChanDepth = 8

// streamDepthFor sizes the stream channel to hold streamBufferLatency of IQ at
// rateHz in chunks of samplesPerChunk, never fewer than minStreamChanDepth.
func streamDepthFor(rateHz uint32, samplesPerChunk int) int {
	if rateHz == 0 || samplesPerChunk <= 0 {
		return minStreamChanDepth
	}
	depth := int(math.Ceil(streamBufferLatency.Seconds() * float64(rateHz) / float64(samplesPerChunk)))
	return max(depth, minStreamChanDepth)
}

// StreamIQ flips the HackRF into receive mode and reaps bulk-IN URBs,
// converting each int8 IQ pair into a complex64 sample on the returned
// channel. Close (or ctx cancellation) stops the stream and returns
// the device to off-mode.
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
	rate := d.sampleRate
	d.mu.Unlock()

	if err := d.setMode(transceiverModeReceive); err != nil {
		d.mu.Lock()
		d.streaming = false
		d.mu.Unlock()
		close(done)
		return nil, fmt.Errorf("hackrf: set receive mode: %w", err)
	}

	// Sized by time at the stream's rate (#1375): a 16 KiB URB is 8192 int8
	// IQ samples, so the fixed 8-deep channel held 6.6 ms at 10 MS/s.
	out := make(chan []complex64, streamDepthFor(rate, usb.DefaultBufferLen/2))

	// onPacket must not block: the transport posts its next read only after
	// it returns, so a blocked send stops the device being read (on macOS
	// every reaper blocks at once and the stream wedges with no error, the
	// Airspy freeze), and nothing counts the IQ lost meanwhile. A consumer
	// that has fallen behind loses the chunk instead, counted by
	// sdr.NotifyIQDrop: iq_underruns_total, the host-can't-keep-up WARN and
	// the partial-recording marking (#1288, #1363) all read it (#1375).
	onPacket := func(buf []byte) {
		samples := decodeInt8IQ(buf)
		select {
		case out <- samples:
		default:
			sdr.NotifyIQDrop(d.info)
		}
	}
	// streamDead fires (exactly once, via streamDeadOnce) when the USB
	// reaper exits without StopBulkIn being called — every URB died of
	// an unrecoverable error. The cleanup goroutine below treats it
	// just like a ctx-cancel: tear the stream down and close `out`
	// so the IQ consumer sees a real EOF instead of hanging forever
	// (issue #345).
	streamDead := make(chan struct{})
	var streamDeadOnce sync.Once
	onStreamDead := func(error) {
		streamDeadOnce.Do(func() { close(streamDead) })
	}
	if err := d.t.StartBulkIn(bulkInEP, usb.DefaultRingBuffers, usb.DefaultBufferLen, onPacket, onStreamDead); err != nil {
		_ = d.setMode(transceiverModeOff)
		d.mu.Lock()
		d.streaming = false
		d.mu.Unlock()
		close(done)
		return nil, fmt.Errorf("hackrf: start bulk-in: %w", err)
	}

	go func() {
		defer close(out)
		defer close(done)
		select {
		case <-ctx.Done():
		case <-streamDead:
		case <-stop: // Close, under a stream whose consumer is still reading (#1613)
		}
		_ = d.t.StopBulkIn()
		_ = d.setMode(transceiverModeOff)
		d.mu.Lock()
		d.streaming = false
		d.mu.Unlock()
	}()
	return out, nil
}

// Close stops any active stream and releases the USB handle.
//
// A stream that is running is ended through its own teardown (StreamIQ's
// goroutine), which stops the bulk-IN ring, leaves receive mode and closes the
// consumer's channel; Close waits for that before the transport goes. It used
// to stop the ring itself. That keeps the transport from reporting the stream
// dead, and the teardown waited only for that report or for the caller's
// context, so a consumer whose context outlives the device was left on a
// channel that never closed and never delivered again (#1613, found on an
// Airspy, whose driver had the same shape).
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

func (d *Device) setMode(mode uint16) error {
	return d.t.ControlOut(reqSetTransceiverMode, mode, 0, nil, controlTimeoutMs)
}

// decodeInt8IQ converts a HackRF bulk-IN payload (signed 8-bit
// interleaved IQ) into normalised complex64 samples in [-1, 1].
func decodeInt8IQ(buf []byte) []complex64 {
	n := len(buf) / 2
	out := make([]complex64, n)
	for i := 0; i < n; i++ {
		iv := float32(int8(buf[2*i])) / 128
		qv := float32(int8(buf[2*i+1])) / 128
		out[i] = complex(iv, qv)
	}
	return out
}
