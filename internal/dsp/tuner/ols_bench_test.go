package tuner

import (
	"fmt"
	"math/rand"
	"os"
	"sort"
	"testing"
	"time"
)

// benchBins mirrors widebandt2.channelizerBinsFor (bins of ≥ 150 kHz).
func benchBins(rate float64) int {
	bins := 16
	for rate/float64(bins*2) >= 150_000 {
		bins *= 2
	}
	return bins
}

// benchLayout returns n tap offsets: "spread" evenly over ±0.4·rate, or
// "clustered" within ±100 kHz (where the DDC bank can pre-decimate). Offsets
// are nudged off any exact bin grid.
func benchLayout(layout string, rate float64, n int) []float64 {
	span := 0.4 * rate
	if layout == "clustered" {
		span = 100_000
	}
	offs := make([]float64, n)
	for i := range offs {
		offs[i] = -span + 2*span*(float64(i)+0.5)/float64(n) + 1234.5
	}
	return offs
}

func maxAbs(offs []float64) float64 {
	m := 0.0
	for _, o := range offs {
		if o < 0 {
			o = -o
		}
		if o > m {
			m = o
		}
	}
	return m
}

type benchBank interface {
	Process([]complex64)
	Close()
}

// buildBenchBank builds the named bank the way the wideband engine would for
// this plan: DDCBank via NewDDCBankForPlan, the polyphase channelizer with the
// engine's bin count, the OLS bank with wide masks.
func buildBenchBank(tb testing.TB, kind string, rate, tapRate float64, offs []float64, workers bool) benchBank {
	sink := func([]complex64) {}
	switch kind {
	case "ddc":
		b := NewDDCBankForPlan(rate, 48000, 0.05, maxAbs(offs), tapRate)
		for _, o := range offs {
			if _, err := b.AddTapAtRate(o, tapRate, sink); err != nil {
				tb.Fatal(err)
			}
		}
		if workers {
			b.EnableWorkers(DefaultTapWorkers())
		}
		return b
	case "poly":
		b := NewChannelizerBank(rate, tapRate, 0.05, benchBins(rate), 16, 9.0)
		for _, o := range offs {
			if err := b.AddTap(o, sink); err != nil {
				tb.Fatal(err)
			}
		}
		if workers {
			b.EnableWorkers(DefaultTapWorkers())
		}
		return closerBank{b}
	case "ols":
		b, err := NewOverlapSaveBank(rate, 48000, 0.05)
		if err != nil {
			tb.Fatal(err)
		}
		for _, o := range offs {
			if _, err := b.AddTapAtRate(o, tapRate, sink); err != nil {
				tb.Fatal(err)
			}
		}
		if workers {
			b.EnableWorkers(DefaultTapWorkers())
		}
		return b
	}
	tb.Fatalf("unknown bank %q", kind)
	return nil
}

type closerBank struct{ *ChannelizerBank }

func (c closerBank) Close() {}

const benchChunk = 16384

// BenchmarkBanks is table A of the overlap-save comparison: ns per input
// sample (ns/op ÷ 16384) and the fraction of one core real time needs
// ("rt" metric = seconds of CPU per second of stream).
func BenchmarkBanks(b *testing.B) {
	r := rand.New(rand.NewSource(1))
	chunk := noiseIQ(r, benchChunk, 0.3)
	for _, rate := range []float64{2_400_000, 3_000_000, 6_250_000, 10_000_000} {
		for _, layout := range []string{"spread", "clustered"} {
			for _, n := range []int{1, 2, 4, 8, 16, 32, 71} {
				offs := benchLayout(layout, rate, n)
				for _, kind := range []string{"ddc", "poly", "ols"} {
					for _, w := range []bool{false, true} {
						mode := "serial"
						if w {
							mode = "workers"
						}
						name := fmt.Sprintf("r=%.2fM/%s/n=%d/%s/%s", rate/1e6, layout, n, kind, mode)
						b.Run(name, func(b *testing.B) { runBankBench(b, kind, rate, 48000, offs, w, chunk) })
					}
				}
			}
		}
	}
	// TETRA: 3 MS/s, 144 kHz taps spread over ±1 MHz.
	for _, n := range []int{2, 4, 5} {
		offs := make([]float64, n)
		for i := range offs {
			offs[i] = -1e6 + 2e6*(float64(i)+0.5)/float64(n) + 1234.5
		}
		for _, kind := range []string{"ddc", "ols"} {
			for _, w := range []bool{false, true} {
				mode := "serial"
				if w {
					mode = "workers"
				}
				b.Run(fmt.Sprintf("tetra/r=3.00M/n=%d/%s/%s", n, kind, mode), func(b *testing.B) {
					runBankBench(b, kind, 3_000_000, 144000, offs, w, chunk)
				})
			}
		}
	}
}

func runBankBench(b *testing.B, kind string, rate, tapRate float64, offs []float64, workers bool, chunk []complex64) {
	bank := buildBenchBank(b, kind, rate, tapRate, offs, workers)
	defer bank.Close()
	// Warm up across at least one OLS block so masks / buffers exist.
	for i := 0; i < 8; i++ {
		bank.Process(chunk)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		bank.Process(chunk)
	}
	sec := b.Elapsed().Seconds() / float64(b.N)
	b.ReportMetric(sec*1e9/float64(len(chunk)), "ns/sample")
	b.ReportMetric(sec*rate/float64(len(chunk)), "rt")
}

// TestBankBurstiness is table C: the distribution of time per Process call
// for 16384-sample chunks at 3 MS/s with five 144 kHz taps, serial. The OLS
// bank does all its work on the call that completes a 20 ms (60000-sample)
// block, so its calls are bimodal. Skipped unless GT_OLS_BURST=1.
func TestBankBurstiness(t *testing.T) {
	if testing.Short() || os.Getenv("GT_OLS_BURST") == "" {
		t.Skip("set GT_OLS_BURST=1")
	}
	r := rand.New(rand.NewSource(2))
	chunk := noiseIQ(r, benchChunk, 0.3)
	offs := make([]float64, 5)
	for i := range offs {
		offs[i] = -1e6 + 2e6*(float64(i)+0.5)/5 + 1234.5
	}
	for _, kind := range []string{"ddc", "ols"} {
		bank := buildBenchBank(t, kind, 3_000_000, 144000, offs, false)
		for i := 0; i < 50; i++ {
			bank.Process(chunk)
		}
		const calls = 4000 // ≈ 22 s of stream
		d := make([]time.Duration, calls)
		var total time.Duration
		for i := range d {
			t0 := time.Now()
			bank.Process(chunk)
			d[i] = time.Since(t0)
			total += d[i]
		}
		sort.Slice(d, func(i, j int) bool { return d[i] < d[j] })
		budget := time.Duration(benchChunk) * time.Second / 3_000_000
		t.Logf("%s: per call p50 %v p90 %v p99 %v max %v mean %v (chunk is %v of stream)",
			kind, d[calls/2], d[calls*9/10], d[calls*99/100], d[calls-1], total/calls, budget)
		bank.Close()
	}
}
