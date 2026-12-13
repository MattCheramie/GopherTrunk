package tuner

import (
	"math"
	"math/cmplx"
	"math/rand"
	"testing"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/demod"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/fft"
	"github.com/MattCheramie/GopherTrunk/internal/dsp/window"
)

func noiseIQ(r *rand.Rand, n int, sigma float64) []complex64 {
	x := make([]complex64, n)
	for i := range x {
		x[i] = complex(float32(sigma*r.NormFloat64()), float32(sigma*r.NormFloat64()))
	}
	return x
}

func collect(dst *[]complex64) SinkFunc {
	return func(o []complex64) { *dst = append(*dst, o...) }
}

// toneFreqAmp fits the phase of y (a single tone) with a line and returns its
// frequency (Hz), mean amplitude (dB re 1), and the largest deviation of any
// sample-to-sample phase step from the fitted step (radians): a wrong block
// phase correction shows up as a step at every block boundary.
func toneFreqAmp(y []complex64, rate float64) (freq, ampDB, worstStep float64) {
	n := len(y)
	ph := make([]float64, n)
	var amp float64
	prev := 0.0
	for i, s := range y {
		p := cmplx.Phase(complex128(s))
		if i > 0 {
			for p-prev > math.Pi {
				p -= 2 * math.Pi
			}
			for p-prev < -math.Pi {
				p += 2 * math.Pi
			}
		}
		ph[i] = p
		prev = p
		amp += cmplx.Abs(complex128(s))
	}
	// Least-squares slope.
	var sx, sy, sxx, sxy float64
	for i, p := range ph {
		x := float64(i)
		sx += x
		sy += p
		sxx += x * x
		sxy += x * p
	}
	fn := float64(n)
	slope := (fn*sxy - sx*sy) / (fn*sxx - sx*sx)
	for i := 1; i < n; i++ {
		worstStep = math.Max(worstStep, math.Abs(ph[i]-ph[i-1]-slope))
	}
	return slope * rate / (2 * math.Pi), 20 * math.Log10(amp/fn), worstStep
}

// runOLS pushes in through a fresh single-tap bank and returns the output.
func runOLSTap(t testing.TB, inRate, outRate, offset float64, in []complex64, chunk int) []complex64 {
	t.Helper()
	b, err := NewOverlapSaveBank(inRate, outRate, 0.05)
	if err != nil {
		t.Fatal(err)
	}
	var out []complex64
	if _, err := b.AddTapAtRate(offset, outRate, collect(&out)); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < len(in); i += chunk {
		b.Process(in[i:min(i+chunk, len(in))])
	}
	return out
}

func TestOverlapSaveRejectsBadRates(t *testing.T) {
	for _, r := range []float64{2_400_100, 1_000_001, 7 * 200 * 1000, 0} {
		if _, err := NewOverlapSaveBank(r, 48000, 0.05); err == nil {
			t.Errorf("NewOverlapSaveBank(%.0f) accepted a rate the geometry cannot use", r)
		}
	}
	b, err := NewOverlapSaveBank(2_400_000, 48000, 0.05)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []float64{44100, 48100, 2_400_200, 4_800_000, 28000} {
		if _, err := b.AddTapAtRate(0, r, func([]complex64) {}); err == nil {
			t.Errorf("AddTapAtRate(rate %.0f) accepted", r)
		}
	}
	for _, r := range []float64{48000, 144000, 25000, 18000, 2_400_000} {
		if _, err := b.AddTapAtRate(0, r, func([]complex64) {}); err != nil {
			t.Errorf("AddTapAtRate(rate %.0f): %v", r, err)
		}
	}
	if _, err := b.AddTapFiltered(0, 48000, 24000, func([]complex64) {}); err == nil {
		t.Error("AddTapFiltered accepted a half bandwidth with no room for the transition band")
	}
	if err := b.AddTap(1.2e6, func([]complex64) {}); err != ErrOffsetOutOfBand {
		t.Errorf("AddTap at the band edge: %v, want ErrOffsetOutOfBand", err)
	}
}

// (a) Output must not depend on how the input is chunked.
func TestOverlapSaveChunkInvariance(t *testing.T) {
	const inRate = 2_400_000
	r := rand.New(rand.NewSource(3))
	in := noiseIQ(r, inRate*3/10, 0.3)
	run := func(chunk int) [][]complex64 {
		b, err := NewOverlapSaveBank(inRate, 48000, 0.05)
		if err != nil {
			t.Fatal(err)
		}
		outs := make([][]complex64, 3)
		b.AddTap(37_500, collect(&outs[0]))
		b.AddTapAtRate(-512_345, 144000, collect(&outs[1]))
		b.AddTapFiltered(637_520, 48000, 6250, collect(&outs[2]))
		for i := 0; i < len(in); i += chunk {
			b.Process(in[i:min(i+chunk, len(in))])
		}
		return outs
	}
	ref := run(len(in))
	// The history starts as ovl zeros, so 0.3 s of input completes 15 blocks.
	if len(ref[0]) != 15*960 || len(ref[1]) != 15*2880 {
		t.Fatalf("whole-input output lengths %d / %d, want %d / %d", len(ref[0]), len(ref[1]), 15*960, 15*2880)
	}
	for _, c := range []int{1, 360, 4096, 16384, 65536} {
		got := run(c)
		for k := range ref {
			if len(got[k]) != len(ref[k]) {
				t.Fatalf("chunk %d tap %d: %d samples, whole-input run gave %d", c, k, len(got[k]), len(ref[k]))
			}
			for i := range ref[k] {
				if got[k][i] != ref[k][i] {
					t.Fatalf("chunk %d tap %d: sample %d differs", c, k, i)
				}
			}
		}
	}
}

// (b) Tone accuracy across the band: exact bin centres, half-bin offsets, the
// old polyphase bank's bin edges and arbitrary offsets, at 2.4 and 3 MS/s,
// 48 and 144 kHz taps. The phase step must also be the same at every block
// boundary as inside a block.
func TestOverlapSaveToneAccuracy(t *testing.T) {
	type cfg struct{ in, out float64 }
	worstF, worstA, worstS := 0.0, 0.0, 0.0
	for _, c := range []cfg{{2_400_000, 48000}, {2_400_000, 144000}, {3_000_000, 48000}, {3_000_000, 144000}} {
		var offs []float64
		lim := 0.45 * c.in
		for _, f := range []float64{-0.45, -0.31, -0.123456, 0, 0.0789, 0.25, 0.4499} {
			o := math.Round(f*c.in/40) * 40 // exact bin centre
			offs = append(offs, o, o+20, o+7.3)
		}
		polyBin := c.in / 32 // ChannelizerBank bin spacing at 32 bins
		for _, e := range []float64{-5.5, -2.5, 0.5, 3.5} {
			if o := e * polyBin; math.Abs(o) <= lim {
				offs = append(offs, o)
			}
		}
		// Tone inside the passband relative to the tap: low and near the
		// top of the flat region.
		for _, o := range offs {
			for _, d := range []float64{1234.5, -0.35 * c.out} {
				in := newToneGen(c.in, 0.5, o+d).Next(int(c.in * 0.2))
				out := runOLSTap(t, c.in, c.out, o, in, 16384)
				f, a, s := toneFreqAmp(out[len(out)/4:], c.out)
				ferr, aerr := math.Abs(f-d), math.Abs(a-20*math.Log10(0.5))
				worstF, worstA, worstS = math.Max(worstF, ferr), math.Max(worstA, aerr), math.Max(worstS, s)
				if ferr > 0.01 || aerr > 0.05 || s > 1e-3 {
					t.Errorf("in %.0f out %.0f offset %.1f tone %+.1f: freq err %.4f Hz, amp err %.4f dB, worst phase-step deviation %.2e rad",
						c.in, c.out, o, d, ferr, aerr, s)
				}
			}
		}
	}
	t.Logf("worst: freq error %.5f Hz, amplitude error %.5f dB, phase-step deviation %.2e rad", worstF, worstA, worstS)
}

// spectrumDB returns |X|² in dB of y windowed with a Kaiser(β=16) window
// (sidelobes ≈ −120 dB), length a power of two from the tail of y.
func spectrumDB(y []complex64) []float64 {
	n := 1
	for n*2 <= len(y) {
		n *= 2
	}
	y = y[len(y)-n:]
	w := window.Kaiser(n, 16)
	x := make([]complex128, n)
	for i := range x {
		x[i] = complex128(y[i]) * complex(w[i], 0)
	}
	X := fft.New(n).Forward(nil, x)
	db := make([]float64, n)
	for i, v := range X {
		db[i] = 10 * math.Log10(real(v)*real(v)+imag(v)*imag(v)+1e-300)
	}
	return db
}

// worstSpurDB is the strongest bin more than guard bins from the peak,
// relative to the peak.
func worstSpurDB(db []float64, guard int) (spur float64, at int) {
	peak := 0
	for i := range db {
		if db[i] > db[peak] {
			peak = i
		}
	}
	n := len(db)
	spur = -1e9
	for i := range db {
		d := (i - peak + n) % n
		if d <= guard || d >= n-guard {
			continue
		}
		if db[i]-db[peak] > spur {
			spur, at = db[i]-db[peak], i
		}
	}
	return spur, at
}

// (c) One clean tone in, nothing else out: block-rate spurs (multiples of
// 50 Hz) are the signature of a wrong phase correction or too long a filter.
func TestOverlapSaveSpurs(t *testing.T) {
	for _, c := range []struct{ in, out, off, tone float64 }{
		{2_400_000, 48000, 37_500, 3_210.7},
		{2_400_000, 48000, -611_111, -7_777.7},
		{3_000_000, 144000, 412_345, 21_000.3},
	} {
		in := newToneGen(c.in, 0.5, c.off+c.tone).Next(int(c.in * 1.6))
		out := runOLSTap(t, c.in, c.out, c.off, in, 16384)
		spur, at := worstSpurDB(spectrumDB(out[len(out)/8:]), 24)
		n := 1
		for n*2 <= len(out[len(out)/8:]) {
			n *= 2
		}
		f := float64(at) * c.out / float64(n)
		if f > c.out/2 {
			f -= c.out
		}
		t.Logf("in %.0f out %.0f offset %.0f tone %+.1f: strongest other component %.1f dB at %+.0f Hz", c.in, c.out, c.off, c.tone, spur, f)
		if spur > -80 {
			t.Errorf("spur %.1f dB at %+.0f Hz, want ≤ −80 dB", spur, f)
		}
	}
}

func meanPowerDB(y []complex64) float64 {
	var p float64
	for _, s := range y {
		p += float64(real(s))*float64(real(s)) + float64(imag(s))*float64(imag(s))
	}
	return 10 * math.Log10(p/float64(len(y)))
}

// (d) Adjacent-channel rejection with the ±6250 Hz mask: a tone 12.5 kHz off
// the tap centre, against DDCBank on the same input (whose 48 kHz tap passes
// ±22 kHz, so it does not reject it at all; its receivers filter later).
func TestOverlapSaveAdjacentChannelRejection(t *testing.T) {
	const inRate, off = 2_400_000, 137_500.0
	measure := func(tone float64) (ols, ddc float64) {
		in := newToneGen(inRate, 0.5, off+tone).Next(inRate / 2)
		b, _ := NewOverlapSaveBank(inRate, 48000, 0.05)
		var o []complex64
		if _, err := b.AddTapFiltered(off, 48000, 6250, collect(&o)); err != nil {
			t.Fatal(err)
		}
		d := NewDDCBank(inRate, 48000, 0.05)
		var dd []complex64
		d.AddTap(off, collect(&dd))
		for i := 0; i < len(in); i += 16384 {
			b.Process(in[i:min(i+16384, len(in))])
			d.Process(in[i:min(i+16384, len(in))])
		}
		return meanPowerDB(o[len(o)/2:]), meanPowerDB(dd[len(dd)/2:])
	}
	o0, d0 := measure(1000)
	for _, adj := range []float64{12_500, -12_500, 7_500} {
		o1, d1 := measure(adj)
		t.Logf("tone %+.0f Hz off a ±6250 Hz tap: OLS %.1f dB, DDCBank (48 kHz tap, no channel filter) %.1f dB", adj, o1-o0, d1-d0)
		if math.Abs(adj) >= 12_500 && o1-o0 > -80 {
			t.Errorf("adjacent channel at %+.0f Hz only %.1f dB down", adj, o1-o0)
		}
	}
}

// (e) Retune: the new tone appears from the first block after RetuneTap with
// the right frequency and level (no garbage block), and the output phase is
// continuous across the change.
func TestOverlapSaveRetune(t *testing.T) {
	const inRate, outRate = 2_400_000.0, 48000.0
	const o1, o2 = 100_000.0, 103_017.0 // k changes by 75, residual changes
	const tone = o1 + 2_000.0           // 2 kHz in tap 1, −1017 Hz after the retune
	in := newToneGen(inRate, 0.5, tone).Next(int(inRate * 0.6))
	b, _ := NewOverlapSaveBank(inRate, outRate, 0.05)
	var out []complex64
	b.AddTap(o1, collect(&out))
	split := int(inRate * 0.3) // retune between Process calls
	for i := 0; i < split; i += 16384 {
		b.Process(in[i:min(i+16384, split)])
	}
	boundary := 0 // first output of the first post-retune block
	b.Process(nil)
	boundary = int(b.next) * int(outRate/olsBlocksPerSecond)
	if err := b.RetuneTap(0, o2); err != nil {
		t.Fatal(err)
	}
	for i := split; i < len(in); i += 16384 {
		b.Process(in[i:min(i+16384, len(in))])
	}
	before := out[boundary-4800 : boundary]
	after := out[boundary : boundary+960] // the very first block after the retune
	fb, ab, _ := toneFreqAmp(before, outRate)
	fa, aa, sa := toneFreqAmp(after, outRate)
	t.Logf("before: %.4f Hz %.4f dB; first block after: %.4f Hz %.4f dB (phase-step dev %.1e)", fb, ab, fa, aa, sa)
	if math.Abs(fb-2000) > 0.01 || math.Abs(fa-(tone-o2)) > 0.05 || math.Abs(aa-ab) > 0.05 || sa > 1e-3 {
		t.Errorf("retune: before %.4f Hz, first block after %.4f Hz (want %.1f), level change %.3f dB", fb, fa, tone-o2, aa-ab)
	}
	// Phase continuity: extrapolate each side's phase line to the boundary.
	phAt := func(y []complex64, f float64, idx0 int, at int) float64 {
		// mean of (phase − 2πf·n/rate) over y, then evaluated at `at`.
		var sr, si float64
		for i, s := range y {
			p := -2 * math.Pi * f * float64(idx0+i) / outRate
			v := complex128(s) * cmplx.Exp(complex(0, p))
			sr += real(v)
			si += imag(v)
		}
		return math.Atan2(si, sr) + 2*math.Pi*f*float64(at)/outRate
	}
	pb := phAt(before, 2000, boundary-4800, boundary)
	pa := phAt(after, tone-o2, boundary, boundary)
	jump := math.Remainder(pa-pb, 2*math.Pi)
	t.Logf("phase jump at the retune: %.4f rad", jump)
	if math.Abs(jump) > 0.01 {
		t.Errorf("output phase jumps %.4f rad at the retune", jump)
	}
}

// crossCorrPeak returns the lag (b relative to a) maximizing the normalized
// cross-correlation magnitude over ±maxLag, and its value.
func crossCorrPeak(a, b []complex64, maxLag int) (lag int, rho float64) {
	best := -1.0
	for l := -maxLag; l <= maxLag; l++ {
		var s complex128
		var pa, pb float64
		for i := maxLag; i < len(a)-maxLag; i++ {
			j := i + l
			if j < 0 || j >= len(b) {
				continue
			}
			x, y := complex128(a[i]), complex128(b[j])
			s += x * cmplx.Conj(y)
			pa += real(x)*real(x) + imag(x)*imag(x)
			pb += real(y)*real(y) + imag(y)*imag(y)
		}
		if r := cmplx.Abs(s) / math.Sqrt(pa*pb); r > best {
			best, lag = r, l
		}
	}
	return lag, best
}

// (f) Same signal through DDCBank and the OLS bank: after delay alignment the
// outputs must agree. Reports each bank's group delay.
func TestOverlapSaveMatchesDDCBank(t *testing.T) {
	const inRate, outRate, off = 2_400_000.0, 48000.0, -287_340.0
	r := rand.New(rand.NewSource(5))
	dib := make([]uint8, 4800) // 1 s of P25 C4FM
	for i := range dib {
		dib[i] = uint8(r.Intn(4))
	}
	sig := demod.ModulateP25C4FM(dib, inRate, 1800)
	nz := noiseIQ(r, len(sig), 0.01) // ≈ 24 dB in-channel SNR at 48 kHz
	for i := range sig {
		s, c := math.Sincos(2 * math.Pi * off * float64(i) / inRate)
		sig[i] = sig[i]*complex(float32(c), float32(s)) + nz[i]
	}
	ols := runOLSTap(t, inRate, outRate, off, sig, 16384)
	var ddc []complex64
	d := NewDDCBank(inRate, outRate, 0.05)
	d.AddTap(off, collect(&ddc))
	for i := 0; i < len(sig); i += 16384 {
		d.Process(sig[i:min(i+16384, len(sig))])
	}
	n := min(len(ols), len(ddc)) - 4000
	lag, rho := crossCorrPeak(ddc[2000:n], ols[2000:n+400], 300)
	b, _ := NewOverlapSaveBank(inRate, outRate, 0.05)
	t.Logf("OLS output lags DDCBank by %d samples; normalized cross-correlation %.5f", lag, rho)
	t.Logf("group delay: OLS %.1f output samples (ovl/2 input samples), DDCBank %.1f (resampler (taps−1)/2 = 300 input samples)",
		b.GroupDelayOutputSamples(outRate), 300*outRate/inRate)
	if rho < 0.999 {
		t.Errorf("cross-correlation %.5f, want > 0.999", rho)
	}
	// Narrowed to the C4FM signal's own band (±6 kHz), the comparison
	// excludes the noise the two filters shape differently near ±22 kHz.
	nb := func(x []complex64) []complex64 {
		var y []complex64
		bb, _ := NewOverlapSaveBank(outRate, outRate, 0)
		bb.AddTapFiltered(0, outRate, 6000, collect(&y))
		bb.Process(x)
		return y
	}
	_, rho2 := crossCorrPeak(nb(ddc[:n]), nb(ols[:n+400]), 300)
	t.Logf("cross-correlation inside ±6 kHz: %.5f", rho2)
}

// (g) The impulse response lands where the group delay says, with nothing
// wrapped around the block.
func TestOverlapSaveImpulse(t *testing.T) {
	const inRate, outRate = 2_400_000.0, 48000.0
	b, _ := NewOverlapSaveBank(inRate, outRate, 0.05)
	var out []complex64
	b.AddTap(0, collect(&out))
	in := make([]complex64, int(inRate*0.2))
	const n0 = 70_000 // inside the second block's kept span, not aligned
	in[n0] = 1
	b.Process(in)
	peak := 0
	for i := range out {
		if cmplx.Abs(complex128(out[i])) > cmplx.Abs(complex128(out[peak])) {
			peak = i
		}
	}
	want := float64(n0+b.ovl/2) * outRate / inRate
	if math.Abs(float64(peak)-want) > 0.5 {
		t.Errorf("impulse peak at output %d, want %.1f", peak, want)
	}
	// Energy more than the filter's own half-length (ovl/2 input = 120
	// output samples) from the peak is wrap-around or aliasing.
	var near, far float64
	for i, s := range out {
		p := real(s)*real(s) + imag(s)*imag(s)
		if math.Abs(float64(i-peak)) <= float64(b.ovl/2)*outRate/inRate+2 {
			near += float64(p)
		} else {
			far += float64(p)
		}
	}
	t.Logf("impulse peak at output sample %d (expected %.1f); energy outside the filter span %.1f dB", peak, want, 10*math.Log10(far/near))
	if 10*math.Log10(far/near) > -80 {
		t.Errorf("energy outside the filter span %.1f dB", 10*math.Log10(far/near))
	}
}

// Reset leaves the bank exactly as freshly built.
func TestOverlapSaveReset(t *testing.T) {
	const inRate = 3_000_000
	r := rand.New(rand.NewSource(9))
	a := noiseIQ(r, inRate/5, 0.2)
	c := noiseIQ(r, inRate/5, 0.2)
	build := func(out *[]complex64) *OverlapSaveBank {
		b, _ := NewOverlapSaveBank(inRate, 48000, 0.05)
		b.AddTap(123_457, collect(out))
		return b
	}
	var o1, o2 []complex64
	b1 := build(&o1)
	b1.Process(a[:123_456])
	b1.Reset()
	o1 = o1[:0]
	b1.Process(c)
	b2 := build(&o2)
	b2.Process(c)
	if len(o1) != len(o2) {
		t.Fatalf("after Reset %d samples, fresh bank %d", len(o1), len(o2))
	}
	for i := range o1 {
		if o1[i] != o2[i] {
			t.Fatalf("after Reset sample %d differs from a fresh bank", i)
		}
	}
}

// The wide mask's −3 dB width, compared with DDCBank's (measured 22.2 kHz at
// 48 kHz, 66.4 kHz at 144 kHz).
func TestOverlapSaveWideMaskWidth(t *testing.T) {
	const inRate = 2_400_000.0
	for _, rate := range []float64{48000, 144000} {
		var f3 float64
		for f := 0.40 * rate; f < 0.5*rate; f += 25 {
			in := newToneGen(inRate, 1, f).Next(int(inRate * 0.06))
			out := runOLSTap(t, inRate, rate, 0, in, len(in))
			if meanPowerDB(out[len(out)/2:]) < -3 {
				f3 = f
				break
			}
		}
		b, _ := NewOverlapSaveBank(inRate, rate, 0.05)
		t.Logf("rate %.0f: wide mask cutoff %.0f Hz, −3 dB at %.0f Hz (DDCBank %.0f), transition %.0f Hz", rate, b.WideCutoffHz(rate), f3, 0.4625*rate, b.TransitionHz())
		if math.Abs(f3-0.4625*rate) > 400 {
			t.Errorf("rate %.0f: −3 dB at %.0f Hz, DDCBank's is %.0f", rate, f3, 0.4625*rate)
		}
	}
}
