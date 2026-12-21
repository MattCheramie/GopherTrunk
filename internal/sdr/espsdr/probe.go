package espsdr

import (
	"fmt"
	"log/slog"
	"math"
	"strings"
	"time"
)

// ProbeReport is what Probe found.
type ProbeReport struct {
	Board Board
	// FirmwareCurrent is false, with Why, for a build older than
	// MinimumBuild; such a board is refused everywhere but here.
	FirmwareCurrent bool
	FirmwareWhy     string
	// Burst is the test capture; nil when none was asked for.
	Burst *ProbeBurst
}

// ProbeBurst is one test capture.
type ProbeBurst struct {
	FreqHz    uint64
	RateHz    uint32
	Bits      int
	Samples   int
	Bandwidth int // MHz sent with BANDWIDTH, 0 = the widest, -1 = none sent
	Gain      int // manual index, -1 under the AGC
	// Took is the time from the command to the last byte of the burst,
	// and Bytes what crossed the link in that time.
	Took  time.Duration
	Bytes int
	// LevelDBFS is the burst's mean power (DC removed) relative to a
	// full-scale complex tone, and Clipped its share of samples at the rail.
	LevelDBFS float64
	Clipped   float64
	// Damaged counts transfers that had to be repeated.
	Damaged uint64
}

// Probe connects to the board in spec, reports what it says about itself,
// and when freqHz is not zero takes one burst there at rateHz (0: the
// board's default rate) under gainTenth (-1: the AGC). It does not refuse
// old firmware: it reports it.
func Probe(spec Spec, freqHz uint64, rateHz uint32, gainTenth int, log *slog.Logger) (*ProbeReport, error) {
	spec.AllowOldFirmware = true
	d, err := Open(spec, log)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	rep := &ProbeReport{Board: d.Board()}
	rep.FirmwareCurrent, rep.FirmwareWhy = d.Board().FirmwareCurrent()
	if freqHz == 0 {
		return rep, nil
	}
	if rateHz != 0 {
		if err := d.SetSampleRate(rateHz); err != nil {
			return rep, err
		}
	}
	if err := d.SetGain(gainTenth); err != nil {
		return rep, err
	}
	if err := d.SetCenterFreqHz(freqHz); err != nil {
		return rep, err
	}
	start := time.Now()
	iq, _, err := d.burst()
	if err != nil {
		return rep, err
	}
	d.mu.Lock()
	b := &ProbeBurst{
		FreqHz: freqHz, RateHz: d.rate, Bits: d.bits, Samples: d.samples, Bandwidth: d.bwMHz, Gain: d.gain,
		Took: time.Since(start), Bytes: PayloadBytes(d.samples, d.bits),
		Clipped: d.LastClipFraction(),
	}
	d.mu.Unlock()
	var p float64
	for _, s := range iq {
		p += float64(real(s))*float64(real(s)) + float64(imag(s))*float64(imag(s))
	}
	b.LevelDBFS = 10 * math.Log10(p/float64(len(iq))+1e-20)
	_, b.Damaged = d.Stats()
	rep.Burst = b
	return rep, nil
}

// String formats the report for the terminal.
func (r *ProbeReport) String() string {
	var s strings.Builder
	b := r.Board
	fmt.Fprintf(&s, "board:      %s (INFO: %sSDR %d %s %d)\n", b.Identity.Chip(), b.Identity.Family, b.Identity.Protocol, b.Identity.Mode, b.Identity.MaxSamples)
	link := b.PortKind.String()
	if b.HasTransport {
		link = b.Transport.String() + ", " + link + " port"
	}
	fmt.Fprintf(&s, "port:       %s (%s; opened at %d baud, reset %s)\n", b.Port, link, b.Baud, b.Reset)
	if b.HasVersion {
		fmt.Fprintf(&s, "firmware:   %s, built %s, profile %s\n", b.Version.Revision, b.Version.BuildTimestamp, b.Version.Profile)
	} else {
		s.WriteString("firmware:   does not report its version\n")
	}
	if r.FirmwareCurrent {
		s.WriteString("            current enough for GopherTrunk\n")
	} else {
		fmt.Fprintf(&s, "            TOO OLD for GopherTrunk: %s; update it with the ESP-SDR browser installer\n", r.FirmwareWhy)
	}
	fmt.Fprintf(&s, "capabilities: %s\n", b.Caps)
	fmt.Fprintf(&s, "tuning:     FREQ accepts %d–%d MHz in whole MHz (accepted is not received: the firmware reports no PLL lock)\n", b.RangeLoMHz, b.RangeHiMHz)
	if bands := ExpectedReception(b.Identity.Family); bands != nil {
		fmt.Fprintf(&s, "reception:  about %s on this chip (upstream's measurement, one board, October 2026); gophertrunk espsdr survey measures yours\n", FormatBands(bands))
	}
	l := b.Limits
	fmt.Fprintf(&s, "rates:      %s at %v bits per component; bursts of 256 to %d samples\n", formatRates(l.Rates), l.Bits, b.Identity.MaxSamples)
	if l.HasBandwidth {
		fmt.Fprintf(&s, "bandwidth:  %d–%d MHz in %d MHz steps (0 = the widest)\n", l.BandwidthMin, l.BandwidthMax, l.BandwidthStep)
	} else {
		s.WriteString("bandwidth:  not adjustable on this firmware\n")
	}
	if b.Caps.Has("GAIN") {
		mode := "chip AGC"
		if !b.Gain.Hardware {
			mode = fmt.Sprintf("manual index %d", b.Gain.Index)
		}
		fmt.Fprintf(&s, "gain:       %s; manual indices %d–%d (PHY table entries, not dB)\n", mode, l.GainMin, l.GainMax)
	}
	if t := r.Burst; t != nil {
		bw := "none set"
		switch {
		case t.Bandwidth == 0:
			bw = "widest"
		case t.Bandwidth > 0:
			bw = fmt.Sprintf("%d MHz", t.Bandwidth)
		}
		gain := "AGC"
		if t.Gain >= 0 {
			gain = fmt.Sprintf("index %d", t.Gain)
		}
		rate := float64(t.Bytes) / t.Took.Seconds()
		fmt.Fprintf(&s, "test burst: %d samples at %.4f MHz, %s, %d-bit, bandwidth %s, gain %s\n",
			t.Samples, float64(t.FreqHz)/1e6, formatRate(t.RateHz), t.Bits, bw, gain)
		fmt.Fprintf(&s, "            %d bytes in %v (%.0f kB/s over the link), CRC good", t.Bytes, t.Took.Round(time.Millisecond), rate/1e3)
		if t.Damaged > 0 {
			fmt.Fprintf(&s, " after %d damaged transfer(s)", t.Damaged)
		}
		fmt.Fprintf(&s, "\n            level %.1f dBFS, %.2f %% of samples at the converter's rail\n", t.LevelDBFS, 100*t.Clipped)
		if t.Clipped > 0.001 {
			s.WriteString("            the converter clips: lower the gain (a manual index) — the chips' AGC does not protect it from a strong continuous signal\n")
		}
	}
	return s.String()
}
