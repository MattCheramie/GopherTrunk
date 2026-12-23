package main

import (
	"fmt"
	"math"
	"os"
	"sort"
	"strconv"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/fft"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/filter"
	dspsync "github.com/MattCheramie/GopherTrunk/internal/dsp/sync"
	"github.com/MattCheramie/GopherTrunk/internal/radio/ysf"
	ysfrx "github.com/MattCheramie/GopherTrunk/internal/radio/ysf/receiver"
	"github.com/MattCheramie/GopherTrunk/internal/scanner/ccdecoder"
)

// TestYSFReplay is the System Fusion real-air diagnostic harness (issue
// #1261). Skip unless GT_YSF_IQ points at an IQ capture (cs16 by default,
// GT_DMR_IQ_FORMAT=f32 for a cfile, or a wav/flac container); GT_YSF_RATE
// gives a raw file's sample rate (default 2400000, the voice_iq_debug tap's).
//
//	GT_YSF_IQ=<capture> go test ./cmd/gophertrunk -run 'TestYSFReplay$' -v
//
// It mirrors the voice chain: downconvert to the 48 kHz C4FM channel rate,
// run the production YSF receiver (carrier correction + channel filter +
// feed-forward timing acquisition), cut frames at each FSW and decode the
// FICH. Then it says what the capture IS when nothing framed: the share of
// samples at the ADC rail, the carrier offset, the symbol levels, and whether
// the discriminator output is a single tone — the reporter's first "YSF"
// capture was an analog FM carrier with a 1 kHz test tone, every sample at
// the rail, and no frame sync anywhere in it.
func TestYSFReplay(t *testing.T) {
	path := os.Getenv("GT_YSF_IQ")
	if path == "" {
		t.Skip("set GT_YSF_IQ (+ GT_YSF_RATE) to replay a System Fusion capture")
	}
	inRate := 2400000.0
	if v := os.Getenv("GT_YSF_RATE"); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			t.Fatal(err)
		}
		inRate = f
	}
	iq, inRate := readDMRCaptureIQ(t, path, inRate)
	t.Logf("capture: %d samples at %.0f Hz = %.2f s", len(iq), inRate, float64(len(iq))/inRate)

	// ADC rail share on the raw capture: an RTL-SDR's u8 rails scale to
	// ±1.0, a cs16's to ±0.99997.
	rail := 0
	for _, s := range iq {
		re, im := real(s), imag(s)
		if re >= 0.99 || re <= -0.99 || im >= 0.99 || im <= -0.99 {
			rail++
		}
	}
	railPct := 100 * float64(rail) / float64(len(iq))
	t.Logf("samples with I or Q at the ADC rail: %.1f%%", railPct)

	ddc := ccdecoder.NewDownconverter(inRate, 48000)
	outRate := ddc.OutRateHz()
	var nb []complex64
	for i := 0; i < len(iq); i += 8192 {
		nb = append(nb, ddc.Process(nil, iq[i:min(i+8192, len(iq))])...)
	}

	// Production chain.
	framer := ysf.NewAirFramer(2)
	var dibits, frames, fichOK, vd2, voiceFrames int
	fichs := map[string]int{}
	rx := ysfrx.New(ysfrx.Options{
		SampleRateHz: outRate, DeviationHz: 1800, EnableAFC: true, EnableChannelFilter: true,
		DibitSink: func(d []uint8, base int) {
			dibits += len(d)
			for _, af := range framer.Process(d, base) {
				frames++
				if !af.FICHOK {
					continue
				}
				fichOK++
				f := af.FICH
				fichs[fmt.Sprintf("FI=%d DT=%d CM=%d FN=%d/%d DGID=%d", f.FI, f.DT, f.CM, f.FN, f.FT, f.DGID)]++
				if f.FI == ysf.AirFIComms && f.DT == ysf.AirDTVDMode2 {
					vd2++
					voiceFrames += len(ysf.DecodeVD2Voice(af.Payload))
				}
			}
		},
	})
	rx.ArmTimingAcquisition()
	for i := 0; i < len(nb); i += 1024 {
		rx.Process(nb[i:min(i+1024, len(nb))])
	}
	t.Logf("production chain: dibits=%d frame_syncs=%d fich_ok=%d vd2_frames=%d ambe_frames=%d timing_seeds=%d",
		dibits, frames, fichOK, vd2, voiceFrames, rx.TimingSeeds())
	keys := make([]string, 0, len(fichs))
	for k := range fichs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		t.Logf("  FICH %s x%d", k, fichs[k])
	}

	// Diagnostic chain: the same stages with the discriminator and the
	// symbols exposed.
	sps := outRate / 4800
	cf := filter.NewFIR(filter.LowpassKaiser(2*9*int(sps+0.5)+1, 6250/outRate, 8.6))
	disc := demod.NewFM().Process(nil, cf.Process(nil, nb))
	var mean float64
	for _, v := range disc {
		mean += float64(v)
	}
	mean /= float64(len(disc))
	offsetHz := mean * outRate / (2 * math.Pi)
	t.Logf("carrier offset: %.0f Hz", offsetHz)

	// Dominant discriminator tone: a C4FM data signal has a continuous
	// spectrum; an analog test tone is one line far above everything else.
	const n = 4800
	acc := make([]float64, n/2+1)
	blocks := 0
	for i := 0; i+n <= len(disc); i += n {
		blocks++
		for k := range acc {
			var re, im float64
			for j := 0; j < n; j++ {
				w := 0.5 - 0.5*math.Cos(2*math.Pi*float64(j)/n)
				x := (float64(disc[i+j]) - mean) * w
				a := 2 * math.Pi * float64(k) * float64(j) / n
				re += x * math.Cos(a)
				im -= x * math.Sin(a)
			}
			acc[k] += re*re + im*im
		}
		if blocks == 4 {
			break
		}
	}
	if blocks > 0 {
		db := make([]float64, len(acc))
		for k, p := range acc {
			db[k] = 10 * math.Log10(p/float64(blocks)+1e-12)
		}
		best := 1
		for k := 2; k < len(db); k++ {
			if db[k] > db[best] {
				best = k
			}
		}
		sorted := append([]float64(nil), db[1:]...)
		sort.Float64s(sorted)
		median := sorted[len(sorted)/2]
		toneHz := float64(best) * outRate / n
		t.Logf("discriminator spectrum: strongest line %.0f Hz, %.0f dB over the median bin", toneHz, db[best]-median)
		if db[best]-median > 40 && frames == 0 {
			t.Logf("VERDICT: not a System Fusion transmission — the discriminator is a single %.0f Hz tone (analog FM test tone / voice), with no YSF frame sync in %.2f s", toneHz, float64(len(nb))/outRate)
		}
	}

	// The transmitter's symbol levels, in hertz of deviation, over the
	// stretches where something transmitted (10 ms blocks within 10 dB of the
	// strongest): |x| split into two clusters, inner and outer. The receiver's
	// AGC makes the slicer independent of the deviation (the #1261 radio sent
	// ±2.8 kHz where the receiver used to assume 1800 Hz and had no AGC), but
	// C4FM's outer symbols sit at three times its inner ones, so a ratio far
	// from 3 is not C4FM. The matched filter is unit-energy, so its output is
	// divided by its DC gain to read in hertz.
	afc := demod.NewCoarseAFC(sps)
	afc.Process(disc)
	taps := filter.RootRaisedCosine(int(sps+0.5), 8, 0.2)
	var dcGain float64
	for _, h := range taps {
		dcGain += float64(h)
	}
	syms := dspsync.NewMuellerMuller(sps, 0.05).Process(nil, demod.NewC4FMWithTaps(taps, 1).MatchedFilter(nil, disc))
	blk := int(outRate / 100)
	var blkPow []float64
	maxPow := 0.0
	for i := 0; i+blk <= len(nb); i += blk {
		var p float64
		for _, v := range nb[i : i+blk] {
			p += float64(real(v)*real(v) + imag(v)*imag(v))
		}
		blkPow = append(blkPow, p)
		maxPow = math.Max(maxPow, p)
	}
	var mags []float64
	for i, v := range syms {
		b := int(float64(i) * sps / float64(blk))
		if b < len(blkPow) && blkPow[b] > maxPow/10 {
			mags = append(mags, math.Abs(float64(v))/dcGain*outRate/(2*math.Pi))
		}
	}
	if len(mags) > 100 {
		sort.Float64s(mags)
		inner, outer := mags[len(mags)/4], mags[3*len(mags)/4]
		for it := 0; it < 10; it++ {
			thr := (inner + outer) / 2
			var si, so float64
			var ni, no int
			for _, m := range mags {
				if m < thr {
					si += m
					ni++
				} else {
					so += m
					no++
				}
			}
			if ni == 0 || no == 0 {
				break
			}
			inner, outer = si/float64(ni), so/float64(no)
		}
		t.Logf("symbol levels while transmitting: inner ±%.0f Hz, outer ±%.0f Hz (ratio %.2f; C4FM is 3)", inner, outer, outer/inner)
	}

	// Is there a carrier in this file at all? The #1261 capture of 19 Dec
	// rose 19 dB while the radio transmitted, flat across the whole 48 kHz
	// slice, with no carrier in it: the transmission was elsewhere in the
	// SDR's span (or splatter from an overloaded front end). A C4FM carrier
	// puts its power within ±6.25 kHz of the channel; compare the active
	// stretch's in-channel and out-of-channel rise over the quiet stretch.
	inRise, outRise, active := sliceCarrierRise(nb, outRate)
	if active {
		t.Logf("while active the slice rose %.1f dB within ±6.25 kHz of centre and %.1f dB beyond ±9 kHz", inRise, outRise)
	}
	noCarrier := active && inRise-outRise < 6

	switch {
	case noCarrier && frames == 0:
		t.Logf("VERDICT: no carrier in this file — while something transmitted, the whole slice rose evenly (%.1f dB in the channel, %.1f dB outside it). The transmitter was not on this frequency, or a front end it overloaded spread its energy across the span; capture the whole span (no -center / -bandwidth) to see where it was", inRise, outRise)
	case railPct > 50:
		t.Logf("VERDICT: the front end is overloaded — %.0f%% of samples sit at the ADC rail; lower the gain or move the antenna away from the radio", railPct)
	case frames == 0:
		t.Logf("VERDICT: no YSF frame sync in the capture")
	case vd2 == 0:
		t.Logf("VERDICT: YSF frames decode but none is V/D mode 2 (DN); the radio is in another mode (VW / DN mode 1 / data)")
	default:
		t.Logf("VERDICT: %d V/D mode 2 frames (%d AMBE+2 frames) decoded", vd2, voiceFrames)
	}
}

// sliceCarrierRise splits iq into 50 ms blocks, takes the blocks at least
// 10 dB over the quietest as active, and returns how far the active blocks'
// power rose over the quiet ones within ±6.25 kHz of centre (inRise) and
// beyond ±9 kHz (outRise), in dB. active is false when nothing rose.
func sliceCarrierRise(iq []complex64, rate float64) (inRise, outRise float64, active bool) {
	const n = 1024
	blk := int(rate * 0.05)
	if blk < n || len(iq) < 4*blk {
		return 0, 0, false
	}
	var pw []float64
	for i := 0; i+blk <= len(iq); i += blk {
		var p float64
		for _, s := range iq[i : i+blk] {
			p += float64(real(s))*float64(real(s)) + float64(imag(s))*float64(imag(s))
		}
		pw = append(pw, p/float64(blk))
	}
	lo := pw[0]
	for _, p := range pw {
		lo = min(lo, p)
	}
	if lo <= 0 {
		return 0, 0, false
	}
	plan := fft.New32(n)
	win := make([]float32, n)
	for i := range win {
		win[i] = float32(0.5 - 0.5*math.Cos(2*math.Pi*float64(i)/n))
	}
	spec := make([]complex64, n)
	band := func(sel func(p float64) bool) (in, out float64, ok bool) {
		var cnt int
		for b, p := range pw {
			if !sel(p) {
				continue
			}
			for j := b * blk; j+n <= (b+1)*blk; j += n {
				plan.ForwardWindowed(spec, iq[j:j+n], win)
				for k, v := range spec {
					f := float64(k) * rate / n
					if k >= n/2 {
						f -= rate
					}
					e := float64(real(v))*float64(real(v)) + float64(imag(v))*float64(imag(v))
					switch {
					case math.Abs(f) <= 6250:
						in += e
					case math.Abs(f) >= 9000:
						out += e
					}
				}
				cnt++
			}
		}
		return in, out, cnt > 0
	}
	hotIn, hotOut, okHot := band(func(p float64) bool { return p >= 10*lo })
	coldIn, coldOut, okCold := band(func(p float64) bool { return p <= 2*lo })
	if !okHot || !okCold || coldIn <= 0 || coldOut <= 0 {
		return 0, 0, false
	}
	nHot, nCold := 0, 0
	for _, p := range pw {
		if p >= 10*lo {
			nHot++
		}
		if p <= 2*lo {
			nCold++
		}
	}
	scale := float64(nCold) / float64(nHot)
	return 10 * math.Log10(hotIn*scale/coldIn), 10 * math.Log10(hotOut*scale/coldOut), true
}
