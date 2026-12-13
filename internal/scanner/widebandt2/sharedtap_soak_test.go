package widebandt2

import (
	"context"
	"errors"
	"math/rand"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MattCheramie/GopherTrunk/internal/dsp/tuner"
)

// TestEngineSharedTapSoak is an instrument, skipped unless
// GT_WB_SOAK_SECONDS names a stream length: six callers open, read and close
// shared taps on a running overlap-save engine for that many seconds of
// 2.4 MS/s noise (one caller in ten never reads, so its tap drops). When the
// stream ends the bank must hold only the engine's own taps, and goroutines
// and heap must be back near where they started.
//
//	GT_WB_SOAK_SECONDS=7200 go test ./internal/scanner/widebandt2 -run TestEngineSharedTapSoak -v -timeout 30m
func TestEngineSharedTapSoak(t *testing.T) {
	secs := atoiOr(os.Getenv("GT_WB_SOAK_SECONDS"), 0)
	if secs == 0 {
		t.Skip("set GT_WB_SOAK_SECONDS (seconds of stream) to run the shared-tap soak")
	}
	const rate, chunk = 2_400_000, 16384
	rng := rand.New(rand.NewSource(7))
	bufs := make([][]complex64, 61)
	for i := range bufs {
		b := make([]complex64, chunk)
		for j := range b {
			b[j] = complex(float32(rng.NormFloat64()*0.05), float32(rng.NormFloat64()*0.05))
		}
		bufs[i] = b
	}
	n := secs * rate / chunk
	chunks := make([][]complex64, n)
	for i := range chunks {
		chunks[i] = bufs[i%len(bufs)]
	}
	eng, _ := newSharedTestEngine(t, "ols", chunks, []ChannelConfig{{FrequencyHz: 453_125_000, SystemName: "x"}})
	bank := eng.bank.(*tuner.OverlapSaveBank)
	base := bank.TapCount()
	runtime.GC()
	var m0 runtime.MemStats
	runtime.ReadMemStats(&m0)
	g0 := runtime.NumGoroutine()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan error, 1)
	go func() { runDone <- eng.Run(ctx) }()

	var calls, stalled, blocks, dropped, openErr atomic.Int64
	var maxTaps atomic.Int64
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for w := 0; w < 6; w++ {
		wg.Add(1)
		go func(seed int64) {
			defer wg.Done()
			r := rand.New(rand.NewSource(seed))
			for {
				select {
				case <-stop:
					return
				default:
				}
				off := float64(r.Intn(1_800_000)-900_000) + float64(r.Intn(40))
				tap, err := eng.OpenSharedTap(off, 48000)
				if err != nil {
					openErr.Add(1)
					time.Sleep(time.Millisecond)
					continue
				}
				if c := int64(bank.TapCount()); c > maxTaps.Load() {
					maxTaps.Store(c)
				}
				calls.Add(1)
				if r.Intn(10) == 0 {
					// A consumer that never reads: the tap must drop, not block.
					stalled.Add(1)
					time.Sleep(time.Duration(1+r.Intn(5)) * time.Millisecond)
				} else {
					want := 1 + r.Intn(12)
					timeout := time.After(2 * time.Second)
				read:
					for got := 0; got < want; {
						select {
						case b, ok := <-tap.C():
							if !ok {
								break read
							}
							got += len(b) / 960
							blocks.Add(int64(len(b) / 960))
						case <-timeout:
							break read
						case <-stop:
							break read
						}
					}
				}
				dropped.Add(int64(tap.Dropped()))
				tap.Close()
			}
		}(int64(100 + w))
	}
	err := <-runDone
	close(stop)
	wg.Wait()
	if err != nil && !errors.Is(err, ErrIQStreamClosed) {
		t.Fatal(err)
	}
	// A removal is staged and applied by the pump at its next block: run
	// one more block so the last closes are counted.
	bank.Process(bufs[0])
	bank.Process(bufs[1])
	bank.Process(bufs[2])
	time.Sleep(200 * time.Millisecond)
	runtime.GC()
	var m1 runtime.MemStats
	runtime.ReadMemStats(&m1)
	g1 := runtime.NumGoroutine()
	t.Logf("stream %d s; calls %d (stalled %d), blocks read %d, blocks dropped %d, open errors %d, most taps at once %d", secs, calls.Load(), stalled.Load(), blocks.Load(), dropped.Load(), openErr.Load(), maxTaps.Load())
	t.Logf("taps %d -> %d; goroutines %d -> %d; heap in use %.1f -> %.1f MB", base, bank.TapCount(), g0, g1, float64(m0.HeapInuse)/1e6, float64(m1.HeapInuse)/1e6)
	if bank.TapCount() != base {
		t.Errorf("bank holds %d taps after every call closed, want %d", bank.TapCount(), base)
	}
	if g1 > g0+2 {
		t.Errorf("goroutines grew from %d to %d", g0, g1)
	}
	if m1.HeapInuse > m0.HeapInuse+64<<20 {
		t.Errorf("heap grew from %d to %d", m0.HeapInuse, m1.HeapInuse)
	}
}
