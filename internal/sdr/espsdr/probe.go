package espsdr

import (
	"context"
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
	// StreamOK says whether the board can send the continuous stream on
	// this connection, and StreamWhy why not.
	StreamOK  bool
	StreamWhy string
	// Stream is the test run of the continuous stream; nil when none was
	// asked for or the board cannot stream.
	Stream *ProbeStream
}

// ProbeStream is a short run of the continuous stream.
type ProbeStream struct {
	FreqHz uint64
	RateHz uint32
	Bits   int
	// Asked is how long the run was asked to last, and Took how long it
	// lasted from the start command to the last chunk.
	Asked, Took time.Duration
	// Stats are the driver's counters at the end of the run.
	Stats StreamStats
	// LevelDBFS is the run's mean power (DC removed) relative to a
	// full-scale complex tone.
	LevelDBFS float64
}

// ProbeOptions says what Probe tests besides asking the board about itself.
type ProbeOptions struct {
	// FreqHz is where the test burst and the stream run are tuned; 0 takes
	// no burst and runs no stream.
	FreqHz uint64
	// RateHz is the test burst's sample rate; 0 is the board's default.
	RateHz uint32
	// GainTenth is the gain for both: -1 for the AGC, else a manual
	// index ×10.
	GainTenth int
	// StreamFor runs the continuous stream this long after the burst, on
	// a board that can send it; 0 runs none.
	StreamFor time.Duration
	// StreamRateHz is the stream run's rate; 0 is 250 kS/s.
	StreamRateHz uint32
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
	return ProbeWith(spec, ProbeOptions{FreqHz: freqHz, RateHz: rateHz, GainTenth: gainTenth}, log)
}

// ProbeWith is Probe with a run of the continuous stream as well.
func ProbeWith(spec Spec, o ProbeOptions, log *slog.Logger) (*ProbeReport, error) {
	spec.AllowOldFirmware = true
	d, err := Open(spec, log)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	rep := &ProbeReport{Board: d.Board()}
	rep.FirmwareCurrent, rep.FirmwareWhy = d.Board().FirmwareCurrent()
	rep.StreamOK, rep.StreamWhy = StreamSupport(d.Board())
	if o.FreqHz == 0 {
		return rep, nil
	}
	if o.RateHz != 0 {
		if err := d.SetSampleRate(o.RateHz); err != nil {
			return rep, err
		}
	}
	if err := d.SetGain(o.GainTenth); err != nil {
		return rep, err
	}
	if err := d.SetCenterFreqHz(o.FreqHz); err != nil {
		return rep, err
	}
	start := time.Now()
	iq, _, err := d.burst()
	if err != nil {
		return rep, err
	}
	d.mu.Lock()
	b := &ProbeBurst{
		FreqHz: o.FreqHz, RateHz: d.rate, Bits: d.bits, Samples: d.samples, Bandwidth: d.bwMHz, Gain: d.gain,
		Took: time.Since(start), Bytes: PayloadBytes(d.samples, d.bits),
		Clipped: d.LastClipFraction(),
	}
	d.mu.Unlock()
	b.LevelDBFS = levelDBFS(iq)
	_, b.Damaged = d.Stats()
	rep.Burst = b
	if o.StreamFor <= 0 || !rep.StreamOK {
		return rep, nil
	}
	rep.Stream, err = probeStream(d, o)
	return rep, err
}

// probeStream runs the continuous stream for o.StreamFor at o.FreqHz.
func probeStream(d *Device, o ProbeOptions) (*ProbeStream, error) {
	rate := o.StreamRateHz
	if rate == 0 {
		rate = StreamRates()[len(StreamRates())-1]
	}
	if !isStreamRate(rate) {
		return nil, fmt.Errorf("espsdr: %s is not a stream rate (%s)", formatRate(rate), formatRates(StreamRates()))
	}
	if err := d.SetSampleRate(rate); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), o.StreamFor)
	defer cancel()
	start := time.Now()
	ch, err := d.StreamIQ(ctx)
	if err != nil {
		return nil, err
	}
	var (
		sum   complex128
		power float64
		n     int
		last  time.Time
	)
	for chunk := range ch {
		for _, v := range chunk {
			c := complex128(v)
			sum += c
			power += real(c)*real(c) + imag(c)*imag(c)
		}
		n += len(chunk)
		last = time.Now()
	}
	if last.IsZero() {
		last = time.Now()
	}
	p := &ProbeStream{
		FreqHz: o.FreqHz, RateHz: rate, Bits: streamBits(rate),
		Asked: o.StreamFor, Took: last.Sub(start), Stats: d.StreamStats(),
		LevelDBFS: math.Inf(-1),
	}
	if n > 0 {
		mean := sum / complex(float64(n), 0)
		ac := power/float64(n) - (real(mean)*real(mean) + imag(mean)*imag(mean))
		p.LevelDBFS = 10 * math.Log10(max(ac, 0)+1e-20)
	}
	if err := d.StreamErr(); err != nil && n == 0 {
		return p, err
	}
	return p, nil
}

// levelDBFS is the mean power of iq relative to a full-scale complex tone.
func levelDBFS(iq []complex64) float64 {
	var p float64
	for _, s := range iq {
		p += float64(real(s))*float64(real(s)) + float64(imag(s))*float64(imag(s))
	}
	return 10 * math.Log10(p/float64(max(len(iq), 1))+1e-20)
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
	if r.StreamOK {
		fmt.Fprintf(&s, "stream:     continuous IQ at %s over this port (the IQS stream; the board does not list it in CAPS)\n", formatRates(StreamRates()))
	} else {
		fmt.Fprintf(&s, "stream:     no continuous IQ: %s\n", r.StreamWhy)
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
	if t := r.Stream; t != nil {
		st := t.Stats
		fmt.Fprintf(&s, "test stream: %v at %.4f MHz, %s, %d-bit\n", t.Asked, float64(t.FreqHz)/1e6, formatRate(t.RateHz), t.Bits)
		got := float64(st.Samples) / float64(t.RateHz)
		fmt.Fprintf(&s, "            %d samples (%.2f s of IQ) in %v", st.Samples, got, t.Took.Round(time.Millisecond))
		if want := st.Samples + st.LostSamples + st.HostDropped; want > 0 {
			fmt.Fprintf(&s, ", %.2f %% of what the board produced", 100*float64(st.Samples)/float64(want))
		}
		fmt.Fprintf(&s, "\n            lost: %d samples in %d gaps on the board or the line, %d dropped here, %d damaged frames, %d restarts\n",
			st.LostSamples, st.Gaps, st.HostDropped, st.CRCErrors, st.Restarts)
		fmt.Fprintf(&s, "            level %.1f dBFS (DC removed), gain byte 0x%02x\n", t.LevelDBFS, st.Gain)
		if st.LostSamples > 0 || st.CRCErrors > 0 {
			s.WriteString("            the stream lost IQ: a lower rate (16-bit at 125 kS/s was measured gapless upstream), a shorter cable or another USB port may help\n")
		}
	}
	return s.String()
}
