package conventional

import (
	"context"
	"testing"
	"time"
)

// newFMWindowScanner is a one-channel analog FM scanner at 2.4 MS/s with a
// 30 ms scan window, for tests that call scanWindow directly.
func newFMWindowScanner(t *testing.T) *Scanner {
	t.Helper()
	tuner := &fakeTuner{}
	s, err := New(Options{
		Tuner: tuner, IQ: &fakeIQ{chunks: map[uint32][][]complex64{}, tuner: tuner},
		Engine: &fakeEngine{}, Recorder: fakeRecorder{},
		DeviceSerial:       "CONV-FM-WINDOW",
		Channels:           []Channel{{Label: "A", FrequencyHz: 462_562_500, SquelchDbFS: -10}},
		MinDwellPerChannel: 30 * time.Millisecond,
		SampleRateHz:       2_400_000,
	})
	if err != nil {
		t.Fatal(err)
	}
	if s.noiseSquelchFor(0) == nil {
		t.Fatal("the FM channel has no noise squelch; this test is about its first reading")
	}
	return s
}

// The noise squelch's first reading takes signal, fmNoiseLatency (25 ms) of
// it, and the scan window used to wait for it on the wall clock: one
// fmNoiseSettle (60 ms) past the window. A scanner that gets or processes
// its IQ slower than real time (a Pi under load, -race on CI) reached the
// end of that with the meter still short of samples, and passed over a
// carrier that had been there the whole window. This is how CI lost
// TestDataDecoderSeesSquelchBreakingChunk. The window now waits for the
// reading for as long as samples keep arriving.
func TestFMNoiseWindowCountsSignalTimeNotWallTime(t *testing.T) {
	s := newFMWindowScanner(t)
	// A carrier at about a sixth of real time: 4096 samples (1.7 ms of
	// signal) every 10 ms. The meter's 25 ms of signal takes about 150 ms
	// of wall clock; the old window ended at 30 + 60 ms, by which time at
	// most ten chunks (17 ms of signal) had been sent.
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	stream := make(chan []complex64)
	sent := make(chan int, 1)
	go func() {
		n := 0
		defer func() { sent <- n }()
		for ; n < 400; n++ {
			select {
			case stream <- loudChunk(4096):
			case <-ctx.Done():
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	opened := s.scanWindow(ctx, 0, s.channels[0], stream, nil)
	cancel()
	n := <-sent
	if !opened {
		t.Fatalf("a carrier delivered slower than real time never opened the squelch (%d chunks, %.0f ms of signal, were sent): the scan window closed on the wall clock before the noise squelch had its %v of signal",
			n, float64(n)*4096/2.4e3, fmNoiseLatency)
	}
	// It opens on the meter's first reading, not later: about 15 chunks.
	if n < 10 || n > 25 {
		t.Errorf("the squelch opened after %d chunks (%.0f ms of signal), want about the noise squelch's %v", n, float64(n)*4096/2.4e3, fmNoiseLatency)
	}
}

// The wait for the first reading must not hold the scanner on a channel
// whose stream has stopped: with no new samples since the last extension the
// window ends, as before.
func TestFMNoiseWindowEndsWhenTheStreamStalls(t *testing.T) {
	s := newFMWindowScanner(t)
	stream := make(chan []complex64, 3)
	for i := 0; i < 3; i++ {
		stream <- loudChunk(4096) // 5 ms of signal: no reading yet
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	start := time.Now()
	if s.scanWindow(ctx, 0, s.channels[0], stream, nil) {
		t.Fatal("the squelch opened on 5 ms of signal, before the noise squelch's first reading")
	}
	// The window (30 ms) and one extension (60 ms); the bound is generous
	// for a loaded machine, and far under the context's 20 s.
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("the window took %v to end on a stalled stream; it must end one fmNoiseSettle after the samples stop", took)
	}
	if ctx.Err() != nil {
		t.Fatal("the window only ended with the context: it waited for a reading the stalled stream could never give")
	}
}

// The window stops waiting once the meter has been fed fmNoiseSettle of
// signal (so a meter that never reads cannot park the scanner). That bound
// must be well over what a first reading takes, or the wait would give up
// just before the reading arrived.
func TestFMNoiseSettleCoversTheMetersLatency(t *testing.T) {
	if fmNoiseSettle < 2*fmNoiseLatency {
		t.Fatalf("fmNoiseSettle (%v) is the most signal the scan window waits for a first reading; it must be at least twice fmNoiseLatency (%v)", fmNoiseSettle, fmNoiseLatency)
	}
}
