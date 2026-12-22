package espsdr

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"time"
)

// NetProbeOptions is what ProbeNet does besides reading the board's
// status.
type NetProbeOptions struct {
	// FreqHz tunes the test stream; 0 keeps the board's frequency.
	FreqHz uint64
	// RateHz is the test stream's rate; 0 picks 16 MS/s on a Gigabit link
	// (the old-firmware check needs 16 MS/s or more) and 4 MS/s on a
	// slower one.
	RateHz uint32
	// GainTenth is the test gain: -1 the PHY's AGC, else an index ×10; a
	// value below -1 leaves the board's own.
	GainTenth int
	// StreamFor is how long the test stream runs; 0 runs none.
	StreamFor time.Duration
}

// NetProbeReport is what ProbeNet found.
type NetProbeReport struct {
	Address string
	Status  S31Status
	// Stream is the test stream's outcome; nil when none ran.
	Stream *NetStreamTest
}

// NetStreamTest is a test stream's outcome.
type NetStreamTest struct {
	FreqHz uint64
	RateHz uint32
	// BoardRateHz is what the board streamed at: RateHz, or more when
	// GopherTrunk filtered it down.
	BoardRateHz uint32
	Ran         time.Duration
	Stats       S31StreamStats
	Check       StreamCheckResult
	MeanPower   float64 // of the delivered samples, full scale 1
	// After is the board's status at the end: its own drop counters.
	After S31Status
	Err   error
}

// ProbeNet checks an ESP32-S31 on the network: its status, and with
// StreamFor a test stream with the count of what arrived and what was
// lost, its level, and the check for firmware built before 8 November
// 2026. Not tested on hardware yet.
func ProbeNet(spec Spec, o NetProbeOptions, log *slog.Logger) (*NetProbeReport, error) {
	if log == nil {
		log = slog.Default()
	}
	d, err := OpenNet(spec, log)
	if err != nil {
		return nil, err
	}
	defer d.Close()
	ctx := context.Background()
	st, err := d.Status(ctx)
	if err != nil {
		return nil, err
	}
	rep := &NetProbeReport{Address: d.Address(), Status: st}
	if o.StreamFor <= 0 {
		return rep, nil
	}
	rate := o.RateHz
	if rate == 0 {
		rate = 16_000_000
		if st.EthernetMbps > 0 && st.EthernetMbps < 1000 {
			rate = 4_000_000
		}
	}
	t := &NetStreamTest{RateHz: rate}
	rep.Stream = t
	if t.Err = d.SetSampleRate(rate); t.Err != nil {
		return rep, nil
	}
	if o.FreqHz != 0 {
		if t.Err = d.SetCenterFreqHz(o.FreqHz); t.Err != nil {
			return rep, nil
		}
	}
	if o.GainTenth >= -1 {
		if t.Err = d.SetGain(o.GainTenth); t.Err != nil {
			return rep, nil
		}
	}
	t.FreqHz = d.centerHz
	sctx, cancel := context.WithTimeout(ctx, o.StreamFor)
	defer cancel()
	ch, err := d.StreamIQ(sctx)
	if err != nil {
		t.Err = err
		return rep, nil
	}
	start := time.Now()
	var sum float64
	var n uint64
	for chunk := range ch {
		for _, v := range chunk {
			sum += float64(real(v))*float64(real(v)) + float64(imag(v))*float64(imag(v))
		}
		n += uint64(len(chunk))
	}
	t.Ran = time.Since(start)
	if n > 0 {
		t.MeanPower = sum / float64(n)
	}
	t.BoardRateHz = d.BoardRate()
	t.Stats = d.StreamStats()
	t.Check = d.StreamCheck()
	t.Err = d.StreamErr()
	if after, err := d.Status(ctx); err == nil {
		t.After = after
	}
	return rep, nil
}

// String is the report as `gophertrunk espsdr probe -host` prints it.
func (r *NetProbeReport) String() string {
	var s strings.Builder
	st := r.Status
	fmt.Fprintf(&s, "board:      %s, RX protocol %d, at %s (the esp32s31-stream firmware)\n", st.Product, st.Protocol, r.Address)
	s.WriteString("firmware:   reports no version; builds before 8 November 2026 misplace samples at 20 and 40 MS/s without counting them (ESP-SDR issue #21): the test stream checks for them\n")
	switch {
	case st.EthernetMbps > 0:
		fmt.Fprintf(&s, "link:       Ethernet at %d Mbit/s, which carries about %.1f MS/s (the board's address %s)\n",
			st.EthernetMbps, math.Min(S31MaxRateOnLink(float64(st.EthernetMbps)), 40e6)/1e6, st.IP)
	default:
		s.WriteString("link:       the board reports no Ethernet link speed\n")
	}
	owner := st.Transport
	switch owner {
	case "idle":
		owner = "idle (nothing streams)"
	case "ethernet":
		owner = "streaming over Ethernet (to this host or another)"
	case "usb":
		owner = "streaming over USB to another program"
	}
	fmt.Fprintf(&s, "stream:     %s, epoch %d\n", owner, st.Epoch)
	fmt.Fprintf(&s, "tuning:     %.0f MHz now; the firmware tunes %d–%d MHz in whole MHz, GopherTrunk mixes the rest\n",
		float64(st.FrequencyHz)/1e6, S31LoMHz, S31HiMHz)
	fmt.Fprintf(&s, "rate:       %s now; the board streams at %s (4 and 8 MS/s take every n-th sample with no filter, so GopherTrunk filters a rate below 16 MS/s down from 16 or 20 when the link carries it)\n", formatRate(st.Rate), formatRates(S31Rates))
	gain := fmt.Sprintf("manual index %d", st.Gain)
	if st.AGC {
		gain = "the PHY's AGC"
	}
	fmt.Fprintf(&s, "gain:       %s; manual indices 0–%d (PHY table entries, not dB)\n", gain, st.GainMax)
	bw := "follows the rate"
	if st.BandwidthHz != 0 {
		bw = fmt.Sprintf("%.0f MHz", float64(st.BandwidthHz)/1e6)
	}
	fmt.Fprintf(&s, "bandwidth:  %s (%.0f MHz in effect)\n", bw, float64(st.EffectiveBandwidthHz)/1e6)
	dc := "off"
	if st.DCCorrection {
		dc = "on (in manual gain, at each start)"
	}
	fmt.Fprintf(&s, "DC calibration: %s; GopherTrunk also removes what is left on the host\n", dc)
	fmt.Fprintf(&s, "board drops: %d DMA overrun, %d ring, %d transport samples since it started\n", st.CaptureOverruns, st.RingDrops, st.TransportDrops)
	t := r.Stream
	if t == nil {
		return s.String()
	}
	if t.Err != nil && t.Stats.Samples == 0 {
		fmt.Fprintf(&s, "test stream: failed: %v\n", t.Err)
		return s.String()
	}
	how := ""
	switch {
	case t.BoardRateHz > t.RateHz:
		how = fmt.Sprintf(" (the board at %s, filtered down on this host)", formatRate(t.BoardRateHz))
	case s31Aliases(t.BoardRateHz, 1):
		how = " (the board's own, unfiltered: signals beyond the band alias in)"
	}
	fmt.Fprintf(&s, "test stream: %v at %.4f MHz, %s%s\n", t.Ran.Round(time.Millisecond), float64(t.FreqHz)/1e6, formatRate(t.RateHz), how)
	st2 := t.Stats
	want := uint64(t.Ran.Seconds() * float64(t.RateHz))
	fmt.Fprintf(&s, "            %d samples delivered (%.1f %% of real time), %d lost in %d gaps, %d dropped on this host\n",
		st2.Samples, 100*float64(st2.Samples)/float64(max(1, want)), st2.LostSamples, st2.Gaps, st2.HostDropped)
	if st2.Duplicates+st2.Stale+st2.Invalid+st2.Restarts > 0 {
		fmt.Fprintf(&s, "            %d duplicate, %d stale and %d invalid packets; %d restarts\n", st2.Duplicates, st2.Stale, st2.Invalid, st2.Restarts)
	}
	if t.MeanPower > 0 {
		fmt.Fprintf(&s, "            level %.1f dBFS", 10*math.Log10(t.MeanPower))
		if st2.BoardSamples > 0 {
			fmt.Fprintf(&s, ", %.2f %% of samples at the converter's limit", 100*float64(st2.RailSamples)/float64(st2.BoardSamples))
		}
		s.WriteString("\n")
	}
	if t.After.Product != "" {
		fmt.Fprintf(&s, "            board drops now: %d DMA overrun, %d ring, %d transport\n", t.After.CaptureOverruns, t.After.RingDrops, t.After.TransportDrops)
	}
	if t.Check.Verdict == StreamCheckPending {
		fmt.Fprintf(&s, "firmware check: not judged: it needs %.0f s of stream\n", s31CheckSeconds)
	} else {
		fmt.Fprintf(&s, "firmware check: %s: %s\n", t.Check.Verdict, t.Check.Why)
	}
	if t.Check.Verdict == StreamCheckOldFirmware {
		s.WriteString("            update the board's esp32s31-stream firmware\n")
	}
	if t.Err != nil {
		fmt.Fprintf(&s, "            the stream ended early: %v\n", t.Err)
	}
	return s.String()
}
