package espsdr

import (
	"context"
	"math"
	"slices"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/sdr"
)

// Status is an open board's state as GopherTrunk sees it: what it reported
// about itself, the settings in force, its GPIO outputs, and what its
// bursts or stream delivered and lost. The daemon serves it at
// GET /api/v1/devices/{serial}/status and `gophertrunk espsdr status`
// prints it.
type Status struct {
	// Kind is "serial" for the burst firmware over a serial port, or
	// "ethernet" for an ESP32-S31 running the esp32s31-stream firmware.
	Kind string `json:"kind"`
	// Chip names the chip: "ESP32-S3".
	Chip string `json:"chip"`
	// Connection is the serial port and the link it runs over, or the
	// board's network address.
	Connection string `json:"connection"`
	// Firmware is what the burst firmware reports about its build; the
	// streaming firmware reports nothing (nil).
	Firmware *FirmwareStatus `json:"firmware,omitempty"`
	// Mode is what the board is doing for GopherTrunk: "idle", "bursts",
	// "stream" (continuous IQ) or "spectra" (on-chip spectra).
	Mode string `json:"mode"`
	// SampleRateHz is the rate delivered to GopherTrunk; BoardRateHz the
	// rate an ESP32-S31 streams at when the host filters it down.
	SampleRateHz uint32 `json:"sample_rate_hz"`
	BoardRateHz  uint32 `json:"board_rate_hz,omitempty"`
	// CenterHz is the frequency the samples are centred on (0 until the
	// board has been tuned), TunedMHz the whole MHz the board is set to.
	CenterHz uint64     `json:"center_hz"`
	TunedMHz int        `json:"tuned_mhz,omitempty"`
	PPM      float64    `json:"ppm"`
	Gain     GainStatus `json:"gain"`
	// BandwidthMHz is the analog bandwidth last set (0: the widest, or
	// none set yet on a serial board; on an ESP32-S31, what its filter is
	// at).
	BandwidthMHz float64 `json:"bandwidth_mhz"`
	// Bits is the precision per I/Q component.
	Bits int `json:"bits"`
	// GPIO lists the spare outputs and how each is driven; HasGPIO is
	// false when the firmware has none (the streaming firmware never has).
	HasGPIO bool          `json:"has_gpio"`
	GPIO    []sdr.GPIOPin `json:"gpio"`
	// Bursts counts the bursts of a serial board (nil on the S31).
	Bursts *BurstCounts `json:"bursts,omitempty"`
	// Stream counts a continuous stream's samples (nil when the board
	// never streamed).
	Stream *StreamCounts `json:"stream,omitempty"`
	// Board is an ESP32-S31's own status reply; BoardError says why it
	// could not be read.
	Board      *S31BoardStatus `json:"board,omitempty"`
	BoardError string          `json:"board_error,omitempty"`
	// StreamCheck is the verdict on an ESP32-S31 stream's first second, a
	// check for the firmware built before 8 November 2026 that misplaced
	// samples: "pending", "passed", "old firmware" or "inconclusive".
	StreamCheck string `json:"stream_check,omitempty"`
}

// FirmwareStatus is the burst firmware's build.
type FirmwareStatus struct {
	Protocol       int    `json:"protocol"`
	Revision       string `json:"revision,omitempty"`
	BuildTimestamp string `json:"build_timestamp,omitempty"`
	Profile        string `json:"profile,omitempty"`
	// Current is whether the build is new enough for GopherTrunk; Note
	// says why not.
	Current bool   `json:"current"`
	Note    string `json:"note,omitempty"`
}

// GainStatus is the gain in force.
type GainStatus struct {
	// Mode is "agc" or "manual".
	Mode string `json:"mode"`
	// Index is the manual gain index (nil under the AGC): an entry in the
	// chip's gain table, not decibels.
	Index *int `json:"index,omitempty"`
	// Max is the highest index.
	Max int `json:"max"`
	// FrameIndex is the gain index the last stream or on-chip spectrum
	// frame says was active: what the AGC chose (nil until a frame
	// carried it; bursts do not).
	FrameIndex *int `json:"frame_index,omitempty"`
}

// BurstCounts counts a serial board's bursts.
type BurstCounts struct {
	// Samples is each burst's length.
	Samples int `json:"samples"`
	// Delivered is how many bursts were delivered, Damaged how many
	// arrived damaged and were captured again.
	Delivered uint64 `json:"delivered"`
	Damaged   uint64 `json:"damaged"`
	// ClipFraction is the share of the last burst's samples at the
	// converter's limit.
	ClipFraction float64 `json:"clip_fraction"`
}

// StreamCounts counts a continuous stream.
type StreamCounts struct {
	Samples     uint64 `json:"samples"`
	LostSamples uint64 `json:"lost_samples"`
	Gaps        uint64 `json:"gaps"`
	HostDropped uint64 `json:"host_dropped"`
	Restarts    uint64 `json:"restarts"`
	// CRCErrors (an ESP32-S3) is how many frames failed their check.
	CRCErrors uint64 `json:"crc_errors,omitempty"`
	// Stale, Duplicates and Invalid (an ESP32-S31) count packets dropped:
	// of an earlier epoch, repeated, not ESR2.
	Stale      uint64 `json:"stale,omitempty"`
	Duplicates uint64 `json:"duplicates,omitempty"`
	Invalid    uint64 `json:"invalid,omitempty"`
	// RailFraction (an ESP32-S31) is the share of the board's samples
	// with I or Q at the converter's limit.
	RailFraction float64 `json:"rail_fraction,omitempty"`
}

// S31BoardStatus is what an ESP32-S31 reports about itself.
type S31BoardStatus struct {
	// Transport is who owns the stream: "ethernet", "usb" or "idle".
	Transport    string `json:"transport"`
	Epoch        uint32 `json:"epoch"`
	IP           string `json:"ip"`
	EthernetMbps int    `json:"ethernet_mbps"`
	USBConnected bool   `json:"usb_connected"`
	// The board's drop counters since it started, by reason.
	CaptureOverruns uint64 `json:"capture_overruns"`
	RingDrops       uint64 `json:"ring_drops"`
	TransportDrops  uint64 `json:"transport_drops"`
	// DCCorrection is whether the analog DC calibration runs (under a
	// manual gain); DCBefore and DCAfter the offsets (I, Q) its last run
	// measured, in 8-bit sample units, and DCSteps its steps.
	DCCorrection bool       `json:"dc_correction"`
	DCBefore     [2]float64 `json:"dc_before"`
	DCAfter      [2]float64 `json:"dc_after"`
	DCSteps      int        `json:"dc_steps"`
	// UptimeSeconds is the board's clock.
	UptimeSeconds float64 `json:"uptime_seconds"`
}

// Report reports the board's state. It sends nothing to the board, so it
// costs a running stream nothing; it waits for a burst in flight.
func (d *Device) Report() Status {
	d.mu.Lock()
	defer d.mu.Unlock()
	b := d.board
	st := Status{
		Kind:         "serial",
		Chip:         b.Identity.Chip(),
		Connection:   b.Port + " (" + d.transportName() + ")",
		SampleRateHz: d.rate,
		CenterHz:     d.centerHz,
		TunedMHz:     d.tunedMHz,
		PPM:          d.ppm,
		BandwidthMHz: float64(max(d.bwMHz, 0)),
		Bits:         d.bits,
		HasGPIO:      b.Caps.Has("GPIO"),
		GPIO:         slices.Clone(d.gpio),
		Mode:         d.modeLocked(),
		Gain:         GainStatus{Mode: "agc", Max: b.Limits.GainMax},
	}
	if !d.tuned {
		st.CenterHz = 0
	}
	if st.GPIO == nil {
		st.GPIO = []sdr.GPIOPin{}
	}
	fw := &FirmwareStatus{Protocol: b.Identity.Protocol}
	if b.HasVersion {
		fw.Revision, fw.BuildTimestamp, fw.Profile = b.Version.Revision, b.Version.BuildTimestamp, b.Version.Profile
	}
	fw.Current, fw.Note = b.FirmwareCurrent()
	st.Firmware = fw
	if d.gain >= 0 {
		g := d.gain
		st.Gain.Mode, st.Gain.Index = "manual", &g
	}
	if v := d.frameGain.Load(); v > 0 {
		g := int(v - 1)
		st.Gain.FrameIndex = &g
	}
	if d.streamMode.Load() {
		s := d.StreamStats()
		st.Stream = &StreamCounts{Samples: s.Samples, LostSamples: s.LostSamples, Gaps: s.Gaps, HostDropped: s.HostDropped, Restarts: s.Restarts, CRCErrors: s.CRCErrors}
	} else {
		bursts, damaged := d.bursts.Load(), d.damagedBursts.Load()
		st.Bursts = &BurstCounts{Samples: d.samples, Delivered: bursts, Damaged: damaged, ClipFraction: d.LastClipFraction()}
	}
	return st
}

func (d *Device) modeLocked() string {
	switch {
	case d.streaming.Load() && d.streamMode.Load():
		return "stream"
	case d.streaming.Load():
		return "bursts"
	case d.specSess != nil:
		return "spectra"
	}
	return "idle"
}

// DeviceStatus implements sdr.StatusReporter.
func (d *Device) DeviceStatus(context.Context) (any, error) { return d.Report(), nil }

// s31StatusTimeout bounds the status request Status makes.
const s31StatusTimeout = 2 * time.Second

// Report reports the board's state, asking it for its own status (a
// request the firmware serves below its stream, so a running stream does
// not notice it). When the board does not answer, BoardError says why and
// the rest is what GopherTrunk knows.
func (d *NetDevice) Report(ctx context.Context) Status {
	ctx, cancel := context.WithTimeout(ctx, s31StatusTimeout)
	defer cancel()
	bs, err := d.c.request(ctx, "status", nil)
	d.mu.Lock()
	defer d.mu.Unlock()
	st := Status{
		Kind:         "ethernet",
		Chip:         "ESP32-S31",
		Connection:   d.c.addr.String(),
		SampleRateHz: d.outRate,
		CenterHz:     d.centerHz,
		TunedMHz:     d.loMHz,
		PPM:          d.ppm,
		Bits:         8,
		GPIO:         []sdr.GPIOPin{},
		Mode:         "idle",
		Gain:         GainStatus{Mode: "agc", Max: d.gainMax},
	}
	if d.boardRate != d.outRate {
		st.BoardRateHz = d.boardRate
	}
	if d.sess != nil {
		st.Mode = "stream"
	}
	gain, agc := d.gain, d.gainSet && d.gain < 0
	if err == nil && !d.gainSet {
		gain, agc = bs.Gain, bs.HasAGC && bs.AGC
	}
	if !agc && gain >= 0 {
		st.Gain.Mode, st.Gain.Index = "manual", &gain
	}
	if d.bwSet {
		st.BandwidthMHz = float64(d.bwHz) / 1e6
	}
	s := d.StreamStats()
	if s.BoardSamples > 0 || s.Samples > 0 {
		st.Stream = &StreamCounts{Samples: s.Samples, LostSamples: s.LostSamples, Gaps: s.Gaps, HostDropped: s.HostDropped, Restarts: s.Restarts,
			Stale: s.Stale, Duplicates: s.Duplicates, Invalid: s.Invalid}
		if s.BoardSamples > 0 {
			st.Stream.RailFraction = float64(s.RailSamples) / float64(s.BoardSamples)
		}
		st.StreamCheck = d.StreamCheck().Verdict.String()
	}
	if err != nil {
		st.BoardError = err.Error()
		return st
	}
	st.BandwidthMHz = float64(bs.EffectiveBandwidthHz) / 1e6
	st.Board = &S31BoardStatus{
		Transport: bs.Transport, Epoch: bs.Epoch, IP: bs.IP, EthernetMbps: bs.EthernetMbps, USBConnected: bs.USBConnected,
		CaptureOverruns: bs.CaptureOverruns, RingDrops: bs.RingDrops, TransportDrops: bs.TransportDrops,
		DCCorrection: bs.DCCorrection, DCBefore: bs.DCBefore, DCAfter: bs.DCAfter, DCSteps: bs.DCSteps,
		UptimeSeconds: math.Round(float64(bs.TimeUS)/1e3) / 1e3,
	}
	return st
}

// DeviceStatus implements sdr.StatusReporter.
func (d *NetDevice) DeviceStatus(ctx context.Context) (any, error) { return d.Report(ctx), nil }
