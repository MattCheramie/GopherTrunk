// Package airspyhf is a pure-Go driver for the Airspy HF+ family
// (Discovery, Dual Port, and the legacy HF+), implementing
// [sdr.Driver] and [sdr.Device].
//
// It speaks the libairspyhf USB vendor protocol directly over the
// shared pure-Go USB transport at internal/sdr/rtlsdr/usb — the same
// transport the RTL-SDR, HackRF, and Airspy R2/Mini drivers use — so
// no CGO and no libairspyhf are pulled into the build. Real-hardware
// validation against an attached HF+ is a documented follow-up; the
// in-package tests exercise the wire protocol against a
// usb.MockTransport.
//
// Coverage: 9 kHz–31 MHz HF + 60 MHz–260 MHz VHF. All three known
// variants (HF+, HF+ Discovery, HF+ Dual Port) enumerate on the same
// VID:PID (0x03eb:0x800c); the USB Product string distinguishes them.
//
// Sample format: the HF+ delivers interleaved int16 IQ pairs (4 bytes
// per sample) on bulk endpoint 0x81 once RECEIVER_MODE has been
// flipped to receive. Each pair is decoded to a complex64 with
// components in [-1, 1].
package airspyhf

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/sdr"
	"github.com/MattCheramie/GopherTrunk/internal/sdr/rtlsdr/usb"
)

// USB IDs. The HF+ family shares one VID:PID across Discovery, Dual
// Port, and the legacy unit — the descriptor's Product string is the
// only observable model identifier.
const (
	vidAirspyHF uint16 = 0x03eb
	pidAirspyHF uint16 = 0x800c
)

// libairspyhf vendor request opcodes (subset — only the calls this
// driver actually issues; matches libairspyhf/src/airspyhf_commands.h).
// Note that these are NOT the same opcodes as the R2/Mini's
// libairspy protocol — sibling devices, sibling protocols.
const (
	reqReceiverMode      uint8 = 1
	reqSetFreq           uint8 = 2
	reqGetSamplerates    uint8 = 3
	reqSetSamplerate     uint8 = 4
	reqGetSerialBoardID  uint8 = 7
	reqGetVersionString  uint8 = 9
	reqSetHFAGC          uint8 = 10
	reqSetHFAGCThreshold uint8 = 11
	reqSetHFATT          uint8 = 12
	reqSetHFLNA          uint8 = 13
	reqSetBiasTee        uint8 = 17
)

const (
	receiverModeOff uint16 = 0
	receiverModeOn  uint16 = 1

	bulkInEP   byte = 0x81
	driverName      = "airspyhf"

	// HF_ATT covers 0..48 dB in 6 dB steps (step 0..8).
	hfATTStepTenthDB = 60
	hfATTMaxStep     = 8

	// HF_LNA adds a fixed +6 dB preamp when enabled.
	hfLNAGainTenthDB = 60

	controlTimeoutMs = 1000
)

// Driver implements sdr.Driver for the Airspy HF+ family.
type Driver struct {
	enum usb.Enumerator

	mu     sync.Mutex
	cached []usb.Descriptor
}

// New returns a Driver backed by enum (nil → platform default).
func New(enum usb.Enumerator) *Driver {
	if enum == nil {
		enum = usb.DefaultEnumerator()
	}
	return &Driver{enum: enum}
}

// Name implements sdr.Driver.
func (d *Driver) Name() string { return driverName }

// Enumerate finds every Airspy HF+ on the bus and caches the
// descriptor list so a subsequent Open reuses the same ordering.
func (d *Driver) Enumerate() ([]sdr.Info, error) {
	descs, err := d.enum.List(vidAirspyHF, pidAirspyHF)
	if err != nil {
		return nil, fmt.Errorf("airspyhf: enumerate: %w", err)
	}
	d.mu.Lock()
	d.cached = descs
	d.mu.Unlock()

	out := make([]sdr.Info, len(descs))
	for i, desc := range descs {
		serial := desc.Serial
		if serial == "" {
			serial = fmt.Sprintf("airspyhf-%02d", i)
		}
		variant := variantName(desc.Product)
		out[i] = sdr.Info{
			Driver:       driverName,
			Index:        i,
			Serial:       serial,
			Manufacturer: desc.Manufacturer,
			Product:      variant,
			TunerName:    variant,
			// 0–48 dB attenuation in 6 dB steps, plus an optional
			// +6 dB LNA preamp on top.
			Gains: []int{0, 60, 120, 180, 240, 300, 360, 420, 480, 540},
		}
	}
	return out, nil
}

// variantName returns the canonical HF+ product label for the USB
// descriptor's Product string. Unrecognised strings fall back to
// "Airspy HF+" — that's also what the legacy (pre-Discovery) units
// report.
func variantName(product string) string {
	p := strings.ToUpper(product)
	switch {
	case strings.Contains(p, "DISCOVERY"):
		return "Airspy HF+ Discovery"
	case strings.Contains(p, "DUAL"):
		return "Airspy HF+ Dual Port"
	default:
		return "Airspy HF+"
	}
}

// Open claims the device at idx and returns an sdr.Device. The
// returned device has its firmware-advertised sample-rate table
// pre-loaded so SetSampleRate can match an index. Failures reading
// the table are non-fatal — SetSampleRate falls back to index 0.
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
		return nil, fmt.Errorf("airspyhf: index %d out of range", idx)
	}
	desc := cached[idx]
	t, err := d.enum.Open(desc)
	if err != nil {
		return nil, fmt.Errorf("airspyhf: open %s: %w", desc.Path, err)
	}
	if err := t.ClaimInterface(0); err != nil {
		_ = t.Close()
		return nil, fmt.Errorf("airspyhf: claim interface 0: %w", err)
	}
	variant := variantName(desc.Product)
	dev := &Device{
		t: t,
		info: sdr.Info{
			Driver:       driverName,
			Index:        idx,
			Serial:       fallbackSerial(desc.Serial, idx),
			Manufacturer: desc.Manufacturer,
			Product:      variant,
			TunerName:    variant,
		},
	}
	// Best-effort: read firmware version and append it to TunerName.
	// HF+ firmware older than v1.5 has the opcode but may NAK on some
	// shipments — ignore failures.
	if version, vErr := fetchVersionString(t); vErr == nil && version != "" {
		dev.info.TunerName = fmt.Sprintf("%s (fw %s)", variant, version)
	}
	// Read the firmware's supported-samplerate table so SetSampleRate
	// can pick an index. Discovery exposes 192k/256k/384k/768k;
	// Dual Port typically just 768k. Non-fatal on error.
	if rates, rErr := fetchSampleRates(t); rErr == nil {
		dev.rates = rates
	}
	return dev, nil
}

func fallbackSerial(s string, idx int) string {
	if s != "" {
		return s
	}
	return fmt.Sprintf("airspyhf-%02d", idx)
}

// Device is one opened Airspy HF+.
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
	rates      []uint32 // supported sample rates, Hz
	rateHz     uint32   // the table rate the last SetSampleRate selected
}

// Info implements sdr.Device.
func (d *Device) Info() sdr.Info { return d.info }

// FreqRange reports the Airspy HF+'s documented coverage as a single
// 9 kHz .. 260 MHz span (sdr.FreqRanger). The HF+ actually serves
// 9 kHz–31 MHz and 60–260 MHz with a gap between; the conservative outer
// envelope is reported here and out-of-band tunes still fail at the driver.
func (d *Device) FreqRange() (minHz, maxHz uint32) { return 9_000, 260_000_000 }

// SetCenterFreq programs the synthesizer to hz Hz. libairspyhf carries
// the value as a 4-byte little-endian uint32 in the control transfer
// data stage; wValue and wIndex are unused. The firmware accepts
// frequencies outside the device's coverage windows (it just won't
// lock), so the driver forwards verbatim — matching libairspyhf.
func (d *Device) SetCenterFreq(hz uint32) error {
	if d.isClosed() {
		return usb.ErrClosed
	}
	payload := make([]byte, 4)
	binary.LittleEndian.PutUint32(payload, hz)
	return d.t.ControlOut(reqSetFreq, 0, 0, payload, controlTimeoutMs)
}

// SetSampleRate selects the firmware-advertised rate closest to hz.
// If the supported-rate table is unavailable, index 0 is used (which
// is always the highest rate the unit supports).
func (d *Device) SetSampleRate(hz uint32) error {
	if d.isClosed() {
		return usb.ErrClosed
	}
	idx := d.closestRateIndex(hz)
	if err := d.t.ControlOut(reqSetSamplerate, uint16(idx), 0, nil, controlTimeoutMs); err != nil {
		return err
	}
	d.mu.Lock()
	if idx < len(d.rates) {
		d.rateHz = d.rates[idx]
	}
	d.mu.Unlock()
	return nil
}

// ActualSampleRate reports the rate the device is really running at: the
// firmware-table entry SetSampleRate snapped the request to. The HF+ only
// runs its advertised rates (e.g. 912/768/456/384/256/192 kS/s), so a
// request between them lands on the nearest one, and a caller that sized its
// DSP for the request needs to know (issue #1260). Errors before a rate is
// set or when the firmware table could not be read.
func (d *Device) ActualSampleRate() (uint32, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.rateHz == 0 {
		return 0, errors.New("airspyhf: sample rate unknown (not set, or no firmware rate table)")
	}
	return d.rateHz, nil
}

func (d *Device) closestRateIndex(hz uint32) int {
	d.mu.Lock()
	rates := d.rates
	d.mu.Unlock()
	if len(rates) == 0 {
		return 0
	}
	best, bestDiff := 0, ^uint32(0)
	for i, r := range rates {
		var diff uint32
		if hz > r {
			diff = hz - r
		} else {
			diff = r - hz
		}
		if diff < bestDiff {
			best, bestDiff = i, diff
		}
	}
	return best
}

// SetGain accepts a single tenth-dB target and distributes it across
// the HF+'s gain chain: HF_AGC (LNA + mixer AGC managed by firmware),
// HF_ATT (0..48 dB attenuator, 6 dB steps), and HF_LNA (+0 or +6 dB
// preamp). A negative value enables HF_AGC and zeros out the
// attenuator + LNA — that matches libairspyhf's default.
//
// For positive values the driver disables HF_AGC, computes the
// attenuator step, and turns on the LNA when the requested gain has
// not yet been satisfied by attenuator reduction alone.
//
// Note: "gain" on the HF+ is mostly *attenuation reduction* — the
// front-end has a fixed conversion stage and what the operator
// controls is how much signal to push into the ADC. tenthDB here is
// interpreted as "headroom to reduce", consistent with libairspyhf.
func (d *Device) SetGain(tenthDB int) error {
	if d.isClosed() {
		return usb.ErrClosed
	}
	if tenthDB < 0 {
		if err := d.setHFAGC(true); err != nil {
			return err
		}
		if err := d.setHFLNA(false); err != nil {
			return err
		}
		return d.setHFATT(0)
	}
	if err := d.setHFAGC(false); err != nil {
		return err
	}
	att := tenthDB / hfATTStepTenthDB
	if att > hfATTMaxStep {
		att = hfATTMaxStep
	}
	remaining := tenthDB - att*hfATTStepTenthDB
	lnaOn := remaining >= hfLNAGainTenthDB
	if err := d.setHFATT(att); err != nil {
		return err
	}
	return d.setHFLNA(lnaOn)
}

// SetPPM is a no-op for the HF+ — the device's TCXO is factory-trimmed
// and the libairspyhf wire protocol carries no PPM register.
func (d *Device) SetPPM(int) error { return nil }

// SetBiasTee toggles the bias-T on the antenna SMA. Dual Port units
// only expose this on the SMA-1 / HF port; SMA-2 (VHF) is unaffected.
func (d *Device) SetBiasTee(enable bool) error {
	if d.isClosed() {
		return usb.ErrClosed
	}
	v := uint16(0)
	if enable {
		v = 1
	}
	return d.t.ControlOut(reqSetBiasTee, v, 0, nil, controlTimeoutMs)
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
	rate := d.rateHz
	d.mu.Unlock()

	if err := d.setReceiver(receiverModeOn); err != nil {
		d.mu.Lock()
		d.streaming = false
		d.mu.Unlock()
		close(done)
		return nil, fmt.Errorf("airspyhf: receiver on: %w", err)
	}

	// Sized by time at the stream's rate (#1375): a 16 KiB URB is 4096 IQ
	// samples (int16 I and Q), so the fixed 8-deep channel held 43 ms at
	// 768 kS/s.
	out := make(chan []complex64, streamDepthFor(rate, usb.DefaultBufferLen/4))
	// onPacket must not block: the transport posts its next read only after
	// it returns, so a blocked send stops the device being read (on macOS
	// every reaper blocks at once and the stream wedges with no error, the
	// Airspy freeze), and nothing counts the IQ lost meanwhile. A consumer
	// that has fallen behind loses the chunk instead, counted by
	// sdr.NotifyIQDrop: iq_underruns_total, the host-can't-keep-up WARN and
	// the partial-recording marking (#1288, #1363) all read it (#1375).
	onPacket := func(buf []byte) {
		samples := decodeInt16IQ(buf)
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
		_ = d.setReceiver(receiverModeOff)
		d.mu.Lock()
		d.streaming = false
		d.mu.Unlock()
		close(done)
		return nil, fmt.Errorf("airspyhf: start bulk-in: %w", err)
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
		_ = d.setReceiver(receiverModeOff)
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

func (d *Device) setReceiver(mode uint16) error {
	return d.t.ControlOut(reqReceiverMode, mode, 0, nil, controlTimeoutMs)
}

func (d *Device) setHFAGC(on bool) error {
	v := uint16(0)
	if on {
		v = 1
	}
	return d.t.ControlOut(reqSetHFAGC, v, 0, nil, controlTimeoutMs)
}

func (d *Device) setHFLNA(on bool) error {
	v := uint16(0)
	if on {
		v = 1
	}
	return d.t.ControlOut(reqSetHFLNA, v, 0, nil, controlTimeoutMs)
}

func (d *Device) setHFATT(step int) error {
	if step < 0 {
		step = 0
	}
	if step > hfATTMaxStep {
		step = hfATTMaxStep
	}
	return d.t.ControlOut(reqSetHFATT, uint16(step), 0, nil, controlTimeoutMs)
}

// fetchSampleRates reads the firmware's supported-rate table. The
// libairspyhf protocol mirrors libairspy here: GET_SAMPLERATES with
// wIndex=0 returns a u32 count; GET_SAMPLERATES with wIndex=count
// returns count×u32 rates.
func fetchSampleRates(t usb.Transport) ([]uint32, error) {
	cntBytes, err := t.ControlIn(reqGetSamplerates, 0, 0, 4, controlTimeoutMs)
	if err != nil {
		return nil, err
	}
	if len(cntBytes) < 4 {
		return nil, fmt.Errorf("airspyhf: short samplerate count (%d bytes)", len(cntBytes))
	}
	count := binary.LittleEndian.Uint32(cntBytes)
	if count == 0 || count > 32 {
		return nil, fmt.Errorf("airspyhf: implausible samplerate count %d", count)
	}
	listBytes, err := t.ControlIn(reqGetSamplerates, 0, uint16(count), int(count*4), controlTimeoutMs)
	if err != nil {
		return nil, err
	}
	if len(listBytes) < int(count*4) {
		return nil, fmt.Errorf("airspyhf: short samplerate list (%d/%d bytes)", len(listBytes), count*4)
	}
	rates := make([]uint32, count)
	for i := range rates {
		rates[i] = binary.LittleEndian.Uint32(listBytes[4*i:])
	}
	return rates, nil
}

// fetchVersionString reads the firmware's ASCII version string. Padding
// NULs and any non-printable bytes are stripped.
func fetchVersionString(t usb.Transport) (string, error) {
	reply, err := t.ControlIn(reqGetVersionString, 0, 0, 255, controlTimeoutMs)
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

// decodeInt16IQ converts an HF+ bulk-IN payload (interleaved
// little-endian signed 16-bit I,Q) into normalised complex64.
func decodeInt16IQ(buf []byte) []complex64 {
	n := len(buf) / 4
	out := make([]complex64, n)
	for i := 0; i < n; i++ {
		iv := int16(binary.LittleEndian.Uint16(buf[4*i:]))
		qv := int16(binary.LittleEndian.Uint16(buf[4*i+2:]))
		out[i] = complex(float32(iv)/32768, float32(qv)/32768)
	}
	return out
}
